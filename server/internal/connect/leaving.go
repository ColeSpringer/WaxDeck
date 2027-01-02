package connect

import (
	"context"
	"time"
)

// What becomes of a queue entry a server-driven session moves off: how
// much of it was heard, and where the listener's place on it is kept.

// LeftEntry is a queue entry a session moved off.
type LeftEntry struct {
	PID string
	// StoodMS is where playback stood as the session left.
	StoodMS int64
	// HeardMS is how much of it was heard since it became current.
	HeardMS int64
	// HadMS is the place it had as it became current, before anything
	// was written for it.
	HadMS int64
	// Ended says it played to its end rather than being left.
	Ended bool
	// TakenUp is when the session took the entry up (ProgressSink).
	TakenUp time.Time
	// Kept says StoodMS is written already and nothing has moved since,
	// so there is a place to give back at most.
	Kept bool
}

// entryPlace is what a session knows of its current entry's place.
type entryPlace struct {
	// hadMS is the place it had as it became current.
	hadMS int64
	// keptMS is where the session stood as it last wrote the place, or as
	// it came to the entry: standing there, it has nothing to write.
	keptMS int64
	// takenUp is when it became current, or the listener's last seek.
	takenUp time.Time
	// ended says it played to its end and the session still stands there.
	ended bool
}

const (
	// A device that moved on by itself is seen after the fact, and a
	// crossfade starts the next entry up to twelve seconds before the
	// last one ends, so an entry this near its end reached it.
	entryEndSlackMS = 15_000
	// A load that ran out has nothing after it, so what is missing is a
	// length the catalog has wrong (a feed's declared one, before the ads
	// spliced into the file) - unless somebody stopped the renderer at
	// the device, which reads the same and is usually further away.
	loadEndSlackMS = 180_000
	// endSlackDivisor bounds both on a short entry.
	endSlackDivisor = 20
)

// reachedEnd reports whether playback that stood at stoodMS came to the
// end of an entry, within slackMS. An unknown length has no end to reach.
func reachedEnd(stoodMS, durationMS, slackMS int64) bool {
	return durationMS > 0 && stoodMS >= durationMS-min(slackMS, durationMS/endSlackDivisor)
}

const (
	// listenSlackMS is what the first steps of a listen may run ahead of
	// the clock: renderers report whole seconds, and a report's trip here
	// is not steady.
	listenSlackMS = 2_000
	// listenLagMS is the most a report that stood still may catch up in
	// one step. The cast driver polls every five seconds and the other
	// two report about once a second, though some renderers move their
	// clock only every few.
	listenLagMS = 10_000
)

// listenTrack accumulates played milliseconds for one remote session's
// current entry. What it counts can never exceed the time that passed at
// the session's rate, so a jump forward is not heard.
type listenTrack struct {
	pid       string
	startedAt time.Time
	playedMS  int64
	lastPos   int64
	lastAt    time.Time
	// spareMS is time that passed and no motion has claimed yet.
	spareMS int64
}

func newListenTrack(pid string, posMS int64, now time.Time) *listenTrack {
	return &listenTrack{pid: pid, startedAt: now, lastPos: posMS, lastAt: now, spareMS: listenSlackMS}
}

// advance moves the listen to posMS at now, counting the motion while
// playing.
func (lt *listenTrack) advance(posMS int64, now time.Time, rate float64, playing bool) {
	moved := posMS - lt.lastPos
	elapsed := max(now.Sub(lt.lastAt), 0)
	lt.lastPos = posMS
	if now.After(lt.lastAt) {
		lt.lastAt = now
	}
	if !playing {
		return
	}
	if rate <= 0 {
		rate = 1
	}
	lt.spareMS += int64(float64(elapsed.Milliseconds()) * rate)
	if heard := min(moved, lt.spareMS); heard > 0 {
		lt.playedMS += heard
		lt.spareMS -= heard
	}
	lt.spareMS = min(lt.spareMS, listenLagMS)
}

// jump moves the listen to posMS without hearing what lies between.
func (lt *listenTrack) jump(posMS int64, now time.Time) {
	lt.advance(posMS, now, 1, false)
}

// hearLocked credits the session's listen with playing on to posMS. The
// caller holds s.mu, and has not yet changed whether the session plays.
func (s *Service) hearLocked(sess *session, posMS int64, now time.Time) {
	if lt := s.listen[sess.id]; lt != nil {
		lt.advance(posMS, now, sess.q.Rate, sess.q.Playing)
	}
}

// jumpLocked is hearLocked for a seek: the listen carries on from posMS.
func (s *Service) jumpLocked(sess *session, posMS int64, now time.Time) {
	if lt := s.listen[sess.id]; lt != nil {
		lt.jump(posMS, now)
	}
}

// keep is a place on its way to the sink.
type keep struct {
	pid        string
	positionMS int64
	takenUp    time.Time
}

// keepLocked is what the session has to write of its current entry's
// place, standing at its position now: nil while the place the entry has
// is not read, and where nothing moved since it was written last. The
// caller holds s.mu and hands it to checkpoint once it has let go.
func (sess *session) keepLocked() *keep {
	e, pid := sess.entry, sess.q.currentPID()
	if e == nil || pid == "" || e.keptMS == sess.q.PositionMS {
		return nil
	}
	e.keptMS = sess.q.PositionMS
	return &keep{pid: pid, positionMS: e.keptMS, takenUp: e.takenUp}
}

// checkpoint writes a place now, where there is one to write. Never under
// s.mu.
func (s *Service) checkpoint(ctx context.Context, ownerID string, k *keep) {
	if k != nil {
		s.cfg.Sink.Checkpoint(ctx, ownerID, k.pid, k.positionMS, k.takenUp)
	}
}

// departure is an entry the session is done with, on its way to the sink.
type departure struct {
	ownerID string
	left    LeftEntry
	entry   *entryPlace // nil where its place was never read
	listen  *listenTrack
}

// departLocked closes the entry the session is on, which stood at stoodMS
// at now, and takes its listen. The session still names it: the caller,
// which holds s.mu, moves the session on in the same hold and hands the
// departure to settleDeparture once it has let go.
func (s *Service) departLocked(sess *session, stoodMS int64, ended bool, now time.Time) *departure {
	pid := sess.q.currentPID()
	if pid == "" {
		return nil
	}
	s.hearLocked(sess, stoodMS, now)
	d := &departure{
		ownerID: sess.ownerID,
		// One whose place is not read yet became current just now.
		left:   LeftEntry{PID: pid, StoodMS: stoodMS, Ended: ended, TakenUp: s.cfg.Now()},
		entry:  sess.entry,
		listen: s.listen[sess.id],
	}
	delete(s.listen, sess.id)
	if d.listen != nil {
		d.left.HeardMS = d.listen.playedMS
	}
	if e := d.entry; e != nil {
		d.left.HadMS, d.left.TakenUp, d.left.Kept = e.hadMS, e.takenUp, e.keptMS == stoodMS
	}
	return d
}

// settleDeparture reports an entry the session left: its place first, then
// its listen, whose mark reads the place. Never under s.mu.
func (s *Service) settleDeparture(ctx context.Context, d *departure) {
	if d == nil {
		return
	}
	if d.entry == nil {
		d.left.HadMS = s.cfg.Sink.Place(ctx, d.ownerID, d.left.PID)
	}
	s.cfg.Sink.Left(ctx, d.ownerID, d.left)
	s.flushListen(ctx, d.ownerID, d.listen)
}

// placeAtStart is the place an entry has as a session starts on it: the
// position it is started at, else the listener's own. It reads the
// catalog, so never under s.mu.
func (s *Service) placeAtStart(ctx context.Context, ownerID, pid string, positionMS int64) *entryPlace {
	entry := &entryPlace{hadMS: positionMS, takenUp: s.cfg.Now()}
	if positionMS == 0 {
		entry = s.placeOf(ctx, ownerID, pid)
	}
	entry.keptMS = positionMS
	return entry
}

// placeOf is the listener's own place on an entry the session comes to,
// where it starts. Never under s.mu.
func (s *Service) placeOf(ctx context.Context, ownerID, pid string) *entryPlace {
	ms := s.cfg.Sink.Place(ctx, ownerID, pid)
	return &entryPlace{hadMS: ms, keptMS: ms, takenUp: s.cfg.Now()}
}

// landLocked puts the session where a load has just put its device, and
// starts the entry's listen there. The caller holds s.mu.
func (s *Service) landLocked(sess *session, index int, positionMS int64, playing bool) {
	now := s.cfg.Now()
	sess.q.Index = index
	sess.q.PositionMS = positionMS
	sess.q.PositionAt = now
	sess.q.Playing = playing
	s.jumpLocked(sess, positionMS, now)
	if playing && s.listen[sess.id] == nil {
		s.listen[sess.id] = newListenTrack(sess.q.currentPID(), positionMS, now)
	}
}

// carryOn reads the place of an entry its device moved onto by itself,
// pid, and sends the device there, as a skip starts it. It plays on where
// it is when it is past the place already or refuses, and the place is
// what leaving it soon puts back. early says it stands before the entry's
// start, in a trimmed track's whole file.
func (s *Service) carryOn(ctx context.Context, sess *session, pid string, early bool) {
	entry := s.placeOf(ctx, sess.ownerID, pid)
	s.mu.Lock()
	if sess.ended || sess.entry != nil || sess.q.currentPID() != pid {
		s.mu.Unlock()
		return
	}
	sess.entry = entry
	behind := sess.q.Playing && sess.moving == 0 && (early || entry.hadMS > sess.q.extrapolate(s.cfg.Now()))
	driver, tm := sess.driver, sess.timeline
	s.mu.Unlock()
	if !behind {
		return
	}
	if err := s.remoteSeek(ctx, sess, driver, tm, entry.hadMS, false); err != nil {
		s.cfg.Logger.Warn("carrying on at the listener's place", "pid", pid, "err", err)
	}
}

// entryRanOut settles the last entry of a load that ran out. One that
// stopped short of its end was stopped at the device, which keeps its
// place as a pause does, and one nothing was heard of keeps the place it
// had.
func (s *Service) entryRanOut(ctx context.Context, sess *session) {
	now := s.cfg.Now()
	s.mu.Lock()
	posMS, durationMS := sess.q.PositionMS, sess.q.currentDurationMS()
	ended := durationMS <= 0 || posMS >= durationMS
	d := s.departLocked(sess, posMS, ended, now)
	if d != nil && (ended || d.listen != nil) {
		// The session stays on it, and a later skip leaves it from here.
		sess.entry = &entryPlace{hadMS: posMS, keptMS: posMS, takenUp: d.left.TakenUp, ended: ended}
	}
	s.mu.Unlock()
	switch {
	case d == nil:
	case ended:
		s.settleDeparture(ctx, d)
	case d.listen != nil:
		s.checkpoint(ctx, d.ownerID, &keep{pid: d.left.PID, positionMS: posMS, takenUp: d.left.TakenUp})
		s.flushListen(ctx, d.ownerID, d.listen)
	}
}
