package service

import (
	"context"
	"errors"
	"hash/fnv"
	"sync"
	"time"

	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// Playback is playing and fetching media: play state (positions, stars,
// ratings, listens), sessions, the player, streams, downloads,
// transcoding, waveforms and the Subsonic play state.
type Playback struct {
	*core
	// playedLocks serializes the played decide-act per (user, item);
	// see lockPlayed.
	playedLocks [playedStripes]sync.Mutex
	// gate is the single transcode session gate, built on first use.
	gate     *transcodeGate
	gateOnce sync.Once
}

func newPlayback(c *core, _ Config) *Playback { return &Playback{core: c} }

// playedStripes is how many mutexes the played decide-act paths share.
// A fixed array rather than a map keyed by item: no allocation, no
// eviction question, and the only cost of a collision is that two
// unrelated items briefly serialize.
const playedStripes = 64

// lockPlayed serializes one user's played decide-act for one item and
// returns the unlock.
//
// Three paths read the stored play state, decide from it, and write:
// the checkpoint's spoken-word derive, the listen ingest's, and an
// undo that restores a position beside the flags. Interleaved, they
// produce a state neither would produce alone - the end position,
// flags cleared, the finished mark refused because `played` still
// stood when the crossing was evaluated. Serializing per (user, item)
// makes each of them atomic against the others, so every outcome is
// one of the two sequential ones.
//
// Held only around the decide-act. Event emission, scrobble enqueue
// and logging stay outside, nothing under it blocks on the network,
// and no locked region takes a second stripe.
//
// It is not free of slow work, and the comment should not pretend
// otherwise: the catalog's own checkpoint flushes every buffered
// position, so a stripe held across one covers a write per listener
// with a position pending. The alternative is a per-item flush the
// facade does not offer.
func (l *Playback) lockPlayed(userID string, itemPID model.PID) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(userID))
	_, _ = h.Write([]byte("/"))
	_, _ = h.Write([]byte(itemPID))
	m := &l.playedLocks[h.Sum32()%playedStripes]
	m.Lock()
	return m.Unlock
}

// Played thresholds per medium. Music is played by the time heard of it
// (countsAsPlay), a podcast or a book by the position reached; the rules
// differ because "played" means different things per medium (it drives
// archive and retention for podcasts, completion for books). Defaults
// follow the plan of record; configuration arrives with the settings
// surface.
const (
	musicPlayedFloor    = 4 * time.Minute // or half the track, whichever is less
	musicPlayedFraction = 0.5
	// Above this length the four-minute rule stops applying and only the
	// proportional rule counts: four minutes into a two-hour set is not a
	// play.
	musicLongTrack    = 30 * time.Minute
	podcastFraction   = 0.9
	audiobookFraction = 0.99
	// spokenFinishedFraction is the completion bar for spoken word.
	// Deliberately stricter than the podcast played threshold: played
	// at 90 percent drives archive and retention, but finished means
	// the listener actually reached the end, and a podcast at 92
	// percent is played yet unfinished. Its own constant so tuning
	// the audiobook played threshold can never move completion.
	spokenFinishedFraction = 0.99
	// spokenListenFloor is the sitting a podcast or a book needs to be a
	// listen. It decides no mark: those go by the position reached.
	spokenListenFloor = 30 * time.Second
	// playedAgainFloor is how far into a finished podcast or book a
	// checkpoint says it is being played again.
	playedAgainFloor = 30 * time.Second
	// playedAgainAfter is how long after an item's flags changed such a
	// checkpoint must have been taken. A session's last checkpoint and its
	// finished listen are sent together and land in either order.
	playedAgainAfter = 10 * time.Second
	// A track's tail is its last trackTail, or its last tenth when that is
	// less: a position in it is the end, which is no place to resume.
	trackTail        = 3 * time.Second
	trackTailDivisor = 10
)

// inTrackTail reports whether a position on a track is in its tail.
func inTrackTail(it *model.ItemView, positionMS int64) bool {
	return it.Kind == model.KindTrack && it.DurationMS > 0 && positionMS >= it.DurationMS-tailOf(it)
}

// tailOf is the length of a track's tail.
func tailOf(it *model.ItemView) int64 {
	return min(trackTail.Milliseconds(), it.DurationMS/trackTailDivisor)
}

// placeAt is the place kept for a position reached: none in a track's
// tail. A track has no finished flag from listening, so a long one left
// at its end would otherwise stand part way through for good.
func placeAt(it *model.ItemView, positionMS int64) int64 {
	if inTrackTail(it, positionMS) {
		return 0
	}
	return positionMS
}

// placeThen is placeAt for a place recorded a while ago. One well past the
// end of a trimmed track was reached before it was trimmed so, by the clock
// of then, which the catalog turns into the track's own.
func placeThen(it *model.ItemView, positionMS int64) int64 {
	if it.Trimmed && positionMS > it.DurationMS+tailOf(it) {
		whole := *it
		whole.DurationMS = it.FileDurationMS
		it = &whole
	}
	return placeAt(it, positionMS)
}

// PlayState returns the calling user's state for one item. Items never
// played return a zero state.
func (l *Playback) PlayState(ctx context.Context, uc *UserCtx, apiItemPID string) (PlayState, error) {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiItemPID)
	if err != nil {
		return PlayState{}, err
	}
	return l.playStateFor(ctx, uc, apiItemPID, it.PID)
}

// playStateFor reads the user's state for an already-authorized item.
func (l *Playback) playStateFor(ctx context.Context, uc *UserCtx, apiItemPID string, pid model.PID) (PlayState, error) {
	st, err := l.lib.Playback().State(ctx, model.PID(uc.CatalogPID), pid)
	if err != nil {
		return PlayState{}, classify(err)
	}
	return playStateDTO(apiItemPID, st), nil
}

// playStateDTO projects a catalog play state onto the API DTO. A nil
// state (the user has not touched the item) yields the zero positions,
// so batch readers can pass the missing entry straight through.
func playStateDTO(apiItemPID string, st *model.PlayState) PlayState {
	out := PlayState{PID: apiItemPID}
	if st != nil {
		out.PositionMS = st.PositionMS
		out.Played = st.Played
		out.Finished = st.Finished
		out.PlayCount = st.PlayCount
		out.Starred = st.Starred
		if st.HasRating {
			r := st.Rating
			out.Rating = &r
		}
		if st.LastPlayedAt > 0 {
			out.LastPlayedAt = time.Unix(0, st.LastPlayedAt).UTC()
		}
		if st.UpdatedAt > 0 {
			out.UpdatedAt = time.Unix(0, st.UpdatedAt).UTC()
		}
	}
	return out
}

// userPlayState picks one user's state out of the per-item batch that
// PlayStatesForItems returns (every user's state, keyed by item), or nil
// when the user has not touched the item.
func userPlayState(states []model.PlayState, userPID model.PID) *model.PlayState {
	for i := range states {
		if states[i].UserPID == userPID {
			return &states[i]
		}
	}
	return nil
}

// recencyGuard bounds how much older a replayed further position may be
// and still beat a more recent nearer one (furthest-wins media): past
// it, the nearer position was a deliberate recent rewind and wins.
const recencyGuard = 10 * time.Minute

// clampRecorded normalizes a client-reported change time: future values
// (skewed clocks) clamp to the server clock.
func clampRecorded(t time.Time) int64 {
	now := time.Now()
	// Before 1970 a nanosecond count wraps, and nothing was recorded then.
	if t.After(now) || t.Before(time.Unix(0, 0)) {
		t = now
	}
	return t.UnixNano()
}

// recencyPrimary reports whether the item's resume conflicts resolve on
// recency alone: audiobooks always, and long tracks, where a stale
// furthest position permanently losing your place is the unforgivable
// case. Episodes stay furthest-wins regardless of length.
func recencyPrimary(it *model.ItemView) bool {
	if it.Kind == model.KindBook {
		return true
	}
	return it.Kind == model.KindTrack && it.DurationMS >= musicLongTrack.Milliseconds()
}

// applyReplayedPosition is the per-medium replay decision, pure so the
// policy is testable in isolation: recency-primary media apply only
// newer-than-stamp replays; furthest-wins media additionally apply an
// older-but-further replay unless the current position is substantially
// more recent (a deliberate rewind).
func applyReplayedPosition(recencyPrim bool, positionMS, recNS, curPositionMS, stampNS int64) bool {
	if recNS > stampNS {
		return true
	}
	if recencyPrim {
		return false
	}
	return positionMS > curPositionMS && stampNS-recNS <= recencyGuard.Nanoseconds()
}

// Checkpoint persists the user's resume position for the item. WaxBin
// buffers high-frequency progress internally; Checkpoint writes
// through, which is what clients call at their coarse interval. A nil
// recordedAt is a live checkpoint and always applies; a non-nil one is
// an offline replay, reconciled per medium against the position stamp.
//
// It is what WaxDeck's own clients and players write, so one part way
// through a finished item says the item is being played again
// (progressFlags).
//
// The reported applied says whether the position moved. A skipped
// replay is a success, not an error - the winning state is already in
// the event stream - but a caller counting what it wrote (a migration
// report) must not count one, so the outcome is returned rather than
// hidden behind a nil error.
func (l *Playback) Checkpoint(ctx context.Context, uc *UserCtx, apiItemPID string, positionMS int64, recordedAt *time.Time) (applied bool, err error) {
	return l.checkpoint(ctx, uc, apiItemPID, positionMS, placeWrite{recordedAt: recordedAt, reopens: true})
}

// checkpointKeepingFinished is Checkpoint for a position that does not
// come from playing here: another protocol's bookmark, or a history moved
// in. It never takes finished off an item.
func (l *Playback) checkpointKeepingFinished(ctx context.Context, uc *UserCtx, apiItemPID string, positionMS int64, recordedAt *time.Time) (applied bool, err error) {
	return l.checkpoint(ctx, uc, apiItemPID, positionMS, placeWrite{recordedAt: recordedAt})
}

// playChange says who moved a play state: WaxDeck's own surfaces, or the
// stored gpodder action of this id, which tells the gpodder clients for as
// long as the action log keeps it.
type playChange int64

const changeFirstParty playChange = 0

// placeWrite is what a checkpoint says of itself beside its position.
type placeWrite struct {
	recordedAt *time.Time // when an offline replay was taken, nil for a live one
	by         playChange
	// reopens says a place part way through a finished item means it is
	// being played again.
	reopens bool
	// atEnd says the player measured this position as the item's end,
	// whatever length the catalog holds.
	atEnd bool
	// takenUp is when a session the server drives took the item up, zero
	// for anyone else's write. An item finished since was finished
	// somewhere else, and nothing is written over that.
	takenUp time.Time
	// from is the place the write gives back an earlier one for, nil for
	// a place reached: it applies only while that is still the stored one.
	from *int64
}

// overtaken reports whether what the item's state holds by now leaves the
// write nothing to say.
func (w placeWrite) overtaken(it *model.ItemView, st *model.PlayState) bool {
	if !w.takenUp.IsZero() && st != nil && st.Finished && st.PlayedChangedAt > w.takenUp.UnixNano() {
		return true
	}
	return w.from != nil && (st == nil || st.PositionMS != placeAt(it, *w.from))
}

// checkpoint is every checkpoint's entry.
func (l *Playback) checkpoint(ctx context.Context, uc *UserCtx, apiItemPID string, positionMS int64, w placeWrite) (applied bool, err error) {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiItemPID)
	if err != nil {
		return false, err
	}
	if positionMS < 0 {
		return false, errInvalid("positionMs must not be negative")
	}
	applied, err = l.checkpointLocked(ctx, uc, it, positionMS, w)
	if err != nil || !applied {
		return applied, err
	}
	l.emitUserEvent(ctx, uc.ID, eventPlayState, string(it.PID))
	return true, nil
}

// checkpointLocked is the checkpoint's whole read-decide-write, under
// the item's stripe.
//
// The stripe is what makes the derive sound: without it the state read
// inside the crossing can see flags a concurrent undo is about to
// clear, and the finished mark this checkpoint owes gets refused while
// the undo's clear lands last - the item ends at its final position,
// unfinished, with nothing counted.
//
// The replay reconciliation is inside it for the same reason and not
// only the write: it reads the position stamp, decides on the strength
// of it, and then rewrites it. Deciding outside would let a queued
// replay read a pre-undo stamp, block, and then land its end position,
// its older stamp, and a fresh mark on top of an undo that finished
// meanwhile - which is neither of the two sequential outcomes, since
// running second the replay would have read the undo's newer stamp and
// been dropped as stale.
//
// The state is read once, for all of it: the reconciliation's current
// position and the flags the position may change.
func (l *Playback) checkpointLocked(ctx context.Context, uc *UserCtx, it *model.ItemView, reachedMS int64, w placeWrite) (bool, error) {
	unlock := l.lockPlayed(uc.ID, it.PID)
	defer unlock()
	st, err := l.lib.Playback().State(ctx, model.PID(uc.CatalogPID), it.PID)
	if err != nil {
		return false, classify(err)
	}
	if w.overtaken(it, st) {
		return false, nil
	}
	positionMS := placeAt(it, reachedMS)
	if w.recordedAt != nil {
		positionMS = placeThen(it, reachedMS)
	}
	stampNS := time.Now().UnixNano()
	// A replay's catalog writes land at the time they were recorded,
	// not now: the catalog stamps last-progress there and never moves a
	// stamp backwards, so a checkpoint flushed from an offline outbox
	// keeps its place on the in-progress shelf instead of jumping to
	// the top. A live checkpoint passes nil and stamps the server clock.
	at := asOfNS(w.recordedAt)
	if at != nil {
		recNS := *at
		stamp, err := l.db.PlayStamp(ctx, uc.ID, string(it.PID))
		if err != nil {
			return false, &Error{Kind: KindInternal, Err: err}
		}
		var curPos int64
		if st != nil {
			curPos = st.PositionMS
		}
		if !applyReplayedPosition(recencyPrimary(it), positionMS, recNS, curPos, stamp.PositionNS) {
			// Skipped replays answer success: the winning state is
			// already in the event stream for this client to pull.
			return false, nil
		}
		// A further-but-older replay wins the position but must not
		// rewind the stamp: replays recorded between the two times
		// would then read as newer than the newest observation and
		// apply unconditionally.
		stampNS = max(recNS, stamp.PositionNS)
	}
	if err := l.writePosition(ctx, uc, it, positionMS, at); err != nil {
		return false, err
	}
	if err := l.db.StampPlayState(ctx, uc.ID, string(it.PID), stampNS, int64(w.by)); err != nil {
		l.log.Warn("stamping position", "pid", string(it.PID), "err", err)
	}
	measured := it
	if w.atEnd {
		own := *it
		own.DurationMS = reachedMS
		measured = &own
	}
	l.applyProgress(ctx, uc, it, progressFlags(measured, st, reachedMS, at, w.reopens), at, w.by)
	return true, nil
}

// writePosition persists one item's resume position through the
// catalog's checkpoint.
//
// That call flushes every buffered position, not only this one, so its
// error may belong to another user's item entirely - a tick for
// something deleted answers not-found, and passing it through would
// tell this caller their own item is gone and, worse, would look like a
// refusal they could act on. Only maintenance survives as itself; the
// rest becomes an internal failure naming what did not happen.
func (l *Playback) writePosition(ctx context.Context, uc *UserCtx, it *model.ItemView, positionMS int64, asOf *int64) error {
	err := l.lib.Playback().Checkpoint(ctx, model.PID(uc.CatalogPID), it.PID, positionMS, asOf)
	if err == nil {
		return nil
	}
	if KindOf(err) == KindMaintenance {
		return classify(err)
	}
	l.log.Warn("writing resume position", "pid", string(it.PID), "err", err)
	return &Error{Kind: KindInternal, Msg: "the resume position could not be written", Err: err}
}

// flagChange is what a position reached does to an item's flags.
type flagChange int

const (
	flagsKept     flagChange = iota
	flagsPlayed              // counts a play
	flagsFinished            // counts a play that reached the end
	flagsEnded               // finishes an item whose play is counted already
	flagsReopened            // takes finished off an item being played again
)

// progressFlags decides what a checkpoint at positionMS changes of the
// flags st holds: played and finished for a podcast or a book, by the
// position reached against its whole length, and finished taken off any
// item a listener plays again, where reopens allows it. Position, never a
// listened-milliseconds ratio, so silence trimming and speed changes
// cannot distort the thresholds; for multi-file books the position is
// already book-timeline by contract.
//
// recordedAt is the time a replayed checkpoint was taken at, nil for a
// live one. A flag change recorded after it has decided already, and one
// less than playedAgainAfter before it is not undone.
func progressFlags(it *model.ItemView, st *model.PlayState, positionMS int64, recordedAt *int64, reopens bool) flagChange {
	if crossed, finished := spokenWordCrossing(it, st, positionMS, recordedAt); crossed {
		if finished {
			return flagsFinished
		}
		return flagsPlayed
	}
	if st == nil || !st.Played || (recordedAt != nil && *recordedAt <= st.PlayedChangedAt) {
		return flagsKept
	}
	switch {
	case !st.Finished && atSpokenEnd(it, positionMS):
		return flagsEnded
	case st.Finished && reopens && playedAgain(it, positionMS):
		at := time.Now().UnixNano()
		if recordedAt != nil {
			at = *recordedAt
		}
		if at-st.PlayedChangedAt >= playedAgainAfter.Nanoseconds() {
			return flagsReopened
		}
	}
	return flagsKept
}

// atSpokenEnd reports whether a position finishes a podcast or a book.
func atSpokenEnd(it *model.ItemView, positionMS int64) bool {
	return it.Kind != model.KindTrack && it.DurationMS > 0 &&
		float64(positionMS) >= spokenFinishedFraction*float64(it.DurationMS)
}

// playedAgain reports whether a position on a finished item is part way
// through it: anywhere outside a track's tail, and from playedAgainFloor
// to the finished bar of a podcast or a book, whose length must be known
// for that.
func playedAgain(it *model.ItemView, positionMS int64) bool {
	if it.Kind == model.KindTrack {
		return !inTrackTail(it, positionMS)
	}
	return it.DurationMS > 0 && positionMS >= playedAgainFloor.Milliseconds() && !atSpokenEnd(it, positionMS)
}

// applyProgress writes the flags a checkpoint changed. Best effort on the
// checkpoint path: a missed one self-heals at the next checkpoint.
func (l *Playback) applyProgress(ctx context.Context, uc *UserCtx, it *model.ItemView, change flagChange, asOf *int64, by playChange) {
	var err error
	user := model.PID(uc.CatalogPID)
	switch change {
	case flagsKept:
		return
	case flagsPlayed, flagsFinished:
		err = l.lib.Playback().MarkPlayed(ctx, user, it.PID, change == flagsFinished, asOf)
	case flagsEnded, flagsReopened:
		// The count stays: the play was counted when the item was marked.
		_, err = l.lib.Playback().SetPlayed(ctx, user, it.PID, true, change == flagsEnded, nil, asOf)
	}
	if err != nil {
		l.log.Warn("marking progress", "pid", string(it.PID), "err", err)
		return
	}
	l.touchPlayStamp(ctx, uc, it, by)
}

// touchPlayStamp notes that the server saw an episode's played state
// change, which is what the gpodder surface reads as new unless a stored
// gpodder action made it and still tells it. Other kinds never reach it,
// so they keep no row for it.
func (l *Playback) touchPlayStamp(ctx context.Context, uc *UserCtx, it *model.ItemView, by playChange) {
	if mediaTypeForKind(it.Kind) != "podcast" {
		return
	}
	if err := l.db.TouchPlayStamp(ctx, uc.ID, string(it.PID), int64(by)); err != nil {
		l.log.Warn("touching play stamp", "pid", string(it.PID), "err", err)
	}
	l.Podcasts.requeueHeldShow(ctx, uc.ID, it.PID)
}

// spokenWordCrossing evaluates the position-derived played rules for
// podcasts and audiobooks against the state st holds: whether a play is
// due now and whether it also finishes the item. Non-spoken-word items
// never cross here.
//
// recordedAt is the time a derived crossing was taken at, for a
// replayed checkpoint; nil for a live one and for a listen session's
// own mark, which is a distinct event and counts whatever the flags
// say. See the deferral below for why the two differ.
func spokenWordCrossing(it *model.ItemView, st *model.PlayState, positionMS int64, recordedAt *int64) (crossed, finished bool) {
	mt := mediaTypeForKind(it.Kind)
	if mt != "podcast" && mt != "audiobook" {
		return false, false
	}
	// The catalog's duration already covers an episode nobody has
	// fetched: the item is fileless, and the view coalesces to the
	// length the feed declared, which is the same number every listing
	// reports. So a backlog is markable without a fetch, which is what
	// "mark older episodes as played" needs, since a fresh
	// subscription's episodes are all in exactly that state, and this
	// needs no lookup of its own.
	if it.DurationMS <= 0 {
		return false, false
	}
	frac := podcastFraction
	if mt == "audiobook" {
		frac = audiobookFraction
	}
	if float64(positionMS) < frac*float64(it.DurationMS) {
		return false, false
	}
	if st != nil && st.Played {
		// One play per listen-through: a mark counts unconditionally, so
		// a played item never marks again. A podcast crosses its played
		// bar first and its finished bar later, which finishes it without
		// a second play (progressFlags).
		return false, false
	}
	if recordedAt != nil && st != nil && st.PlayedChangedAt > *recordedAt {
		// A flag change recorded after this checkpoint - an un-mark on
		// another device - already decided the item's played state, and
		// the catalog honours it: a mark carrying an older recorded time
		// leaves the flag alone. But the count increments regardless,
		// and the dedupe above is the only thing that stops this
		// crossing repeating, so without this an outbox of checkpoints
		// past the bar would count one play each, for ever, on an item
		// that never reads played.
		//
		// A listen session passes nil here and still counts: it is a
		// play that happened, and an un-mark that keeps the count says
		// so. A crossing is derived state, not an event, so it defers.
		return false, false
	}
	return true, atSpokenEnd(it, positionMS)
}

// asOfNS projects a client-reported change time onto the catalog's
// as-of argument: nil for a live change (the catalog stamps its own
// clock), the clamped recorded time for an offline replay. The catalog
// enforces recorded-time last-writer-wins itself, so a stale replay is
// dropped there rather than guarded here.
func asOfNS(recordedAt *time.Time) *int64 {
	if recordedAt == nil {
		return nil
	}
	ns := clampRecorded(*recordedAt)
	return &ns
}

// listenMaxPlayedMS is the longest single play any reported session may
// contribute to its own end time; see listenPlayedAt.
const listenMaxPlayedMS = int64(24 * time.Hour / time.Millisecond)

// listenPlayedAt is when a reported session's play actually happened:
// the moment it stopped, which is its start plus what was played,
// clamped to the server clock like any client-reported time. It is
// what a mark derived from that session stamps in the catalog, so a
// history moved in from elsewhere leaves the recency lists reading the
// plays' own dates rather than the import instant, and a listen that
// arrives late cannot pretend to be newer than one that arrived on
// time.
func listenPlayedAt(s ListenSession) int64 {
	// Bounded before the multiplication, which is nanoseconds and
	// overflows int64 somewhere past three hundred years: a session
	// claiming a duration in the wrong unit would wrap to a negative
	// duration and date the play in the seventeenth century. The bound
	// is the one the history import already applies to a source's
	// claimed play length - past it the number is not a measurement of
	// anything, and the start alone is the honest reading.
	ms := min(max(s.MsPlayed, 0), listenMaxPlayedMS)
	return clampRecorded(s.StartedAt.Add(time.Duration(ms) * time.Millisecond))
}

// SetStar stars or unstars the item for the acting user and returns the
// resulting state. A replayed offline toggle (recordedAt set) carries
// its recorded time to the catalog, which drops it when the star
// changed more recently, so a stale replay never resurrects an undone
// state.
//
// The sync event goes out only when the write changed something: the
// delta builder is a pure projection of stored events, so an event
// carrying no change carries nothing. A stale replay still learns the
// truth from the response body below.
func (l *Playback) SetStar(ctx context.Context, uc *UserCtx, apiItemPID string, starred bool, recordedAt *time.Time) (PlayState, error) {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiItemPID)
	if err != nil {
		return PlayState{}, err
	}
	changed, err := l.lib.Playback().SetStar(ctx, model.PID(uc.CatalogPID), it.PID, starred, asOfNS(recordedAt))
	if err != nil {
		return PlayState{}, classify(err)
	}
	if changed {
		l.emitUserEvent(ctx, uc.ID, eventPlayState, string(it.PID))
	}
	return l.playStateFor(ctx, uc, apiItemPID, it.PID)
}

// SetRating sets (0..100) or clears (nil) the acting user's rating and
// returns the resulting state. Replayed offline changes carry their
// recorded time and are ordered by the catalog, and a no-op write emits
// no sync event; see SetStar.
func (l *Playback) SetRating(ctx context.Context, uc *UserCtx, apiItemPID string, rating *int, recordedAt *time.Time) (PlayState, error) {
	if rating != nil && (*rating < 0 || *rating > 100) {
		return PlayState{}, errInvalid("rating must be between 0 and 100")
	}
	it, err := l.Grants.getVisibleItem(ctx, uc, apiItemPID)
	if err != nil {
		return PlayState{}, err
	}
	changed, err := l.lib.Playback().SetRating(ctx, model.PID(uc.CatalogPID), it.PID, rating, asOfNS(recordedAt))
	if err != nil {
		return PlayState{}, classify(err)
	}
	if changed {
		l.emitUserEvent(ctx, uc.ID, eventPlayState, string(it.PID))
	}
	return l.playStateFor(ctx, uc, apiItemPID, it.PID)
}

// SetPlayed sets the acting user's played and finished flags directly
// and returns the resulting state. This is the direction the completion
// rules cannot go: a checkpoint never un-plays an item or takes a count
// back, and MarkPlayed is monotonic by construction, so undoing a
// mis-tapped "mark finished" needs its own verb rather than another
// position write.
//
// playCount is three-way and the caller means the difference: nil keeps
// the stored count, a zero clears it so an undo takes the play the
// mis-tap added with it, and a positive value sets it exactly. The
// catalog refuses a negative count, a finished-but-unplayed row, and a
// played row with an explicit zero count; those come back as
// invalid-request rather than as internal errors.
//
// A non-nil positionMS restores the resume position in the same step as
// the flags, under the item's stripe, which is what makes an undo
// atomic against a completion checkpoint from another device. The
// spoken-word derive is deliberately not run for that position: it is
// being restored, not reached, and deriving from it would re-mark
// exactly what the undo just cleared.
//
// The position also skips the per-medium replay reconciliation
// Checkpoint runs, and recordedAt does not gate it. Nothing here can
// tell a flags write dropped as a stale replay from a value-identical
// one, so gating the position on the flags is not available; the field
// is for a live write, and a replayed offline position belongs on the
// checkpoint surface that reconciles it.
func (l *Playback) SetPlayed(ctx context.Context, uc *UserCtx, apiItemPID string, played, finished bool, playCount *int, positionMS *int64, recordedAt *time.Time) (PlayState, error) {
	if positionMS != nil && *positionMS < 0 {
		return PlayState{}, errInvalid("positionMs must not be negative")
	}
	if positionMS != nil && recordedAt != nil {
		// The position applies unconditionally and stamps at
		// server-now, which is only honest for a live write. A replayed
		// offline position belongs on the checkpoint surface, which
		// reconciles it per medium instead of applying it blindly;
		// accepting both here would let a replay claim the newest
		// observation and drop a genuinely newer one.
		return PlayState{}, errInvalid("positionMs is for a live write; replay a queued position through the play-state endpoint")
	}
	it, err := l.Grants.getVisibleItem(ctx, uc, apiItemPID)
	if err != nil {
		return PlayState{}, err
	}
	changed, err := l.setPlayedLocked(ctx, uc, it, played, finished, playCount, positionMS, recordedAt)
	if err != nil {
		return PlayState{}, err
	}
	if changed {
		l.emitUserEvent(ctx, uc.ID, eventPlayState, string(it.PID))
	}
	return l.playStateFor(ctx, uc, apiItemPID, it.PID)
}

// setPlayedLocked is SetPlayed's write half, under the item's stripe.
//
// The stripe is taken whether or not a position rides along, because
// the flags alone are enough to tear: spokenWordCrossing reads them and
// decides on the strength of what it read (a played item is owed no
// second mark), so a bare flags-clear landing between that read and its
// MarkPlayed is the original bug with no position write involved. One
// uncontended mutex is the whole cost of closing it for every caller,
// including the ones that predate this field.
//
// The position goes first. A reader that catches the gap sees the
// restored position with the mark still standing, which is the state
// the checkpoint path already produces and heals from; the other order
// would show the item unplayed at its end position, which is exactly
// the state the undo exists to prevent.
func (l *Playback) setPlayedLocked(ctx context.Context, uc *UserCtx, it *model.ItemView,
	played, finished bool, playCount *int, positionMS *int64, recordedAt *time.Time,
) (bool, error) {
	unlock := l.lockPlayed(uc.ID, it.PID)
	defer unlock()
	if positionMS != nil {
		if err := l.writePosition(ctx, uc, it, *positionMS, nil); err != nil {
			return false, err
		}
		// Stamped at server-now, which is what makes this the newest
		// observation of where the listener is. Sound because a
		// position may only ride a live write: the caller that would
		// want a recorded time here is refused in SetPlayed.
		if err := l.db.StampPlayState(ctx, uc.ID, string(it.PID), time.Now().UnixNano(), int64(changeFirstParty)); err != nil {
			l.log.Warn("stamping position", "pid", string(it.PID), "err", err)
		}
	}
	changed, err := l.lib.Playback().SetPlayed(ctx, model.PID(uc.CatalogPID), it.PID,
		played, finished, playCount, asOfNS(recordedAt))
	if err != nil {
		return false, classify(err)
	}
	if changed {
		// The gpodder surface reports a finished mark as a position, so
		// it has to see the mark land, after any position stamp above.
		l.touchPlayStamp(ctx, uc, it, changeFirstParty)
	}
	// A position write is a change even when the flags were already
	// what they are asked to be, or an undo that only moves the
	// position would emit nothing for other devices to see.
	return changed || positionMS != nil, nil
}

// IngestListens records a batch of listen sessions for user userID,
// deduplicating on each session's idempotency ID. Accepted sessions
// that cross their medium's played threshold also mark the item played
// in the catalog, which feeds play counts and the play-derived browse
// lists.
//
// Per-session rejections are PERMANENT by contract: a rejected session
// can never be recorded, so clients drop it from their queues. Anything
// transient (catalog maintenance, internal failures) must instead fail
// the whole request so the client retries the batch, which the
// idempotency IDs make safe. Conflating the two here silently loses
// listens.
func (l *Playback) IngestListens(ctx context.Context, uc *UserCtx, sessions []ListenSession) (ListenIngestResult, error) {
	return l.ingestListens(ctx, uc, sessions, listenIngestOptions{})
}

// listenIngestOptions carries what the calling path knows and the
// session rows cannot say.
//
// A row's `source` is not the same thing. It describes the play - live,
// or backdated history moved in from elsewhere - and the one decision
// it still carries, whether to re-scrobble, is a property of the play
// and right for whoever reports it. Announcing is not: that depends on
// what the caller does afterwards, which the row cannot say.
type listenIngestOptions struct {
	// announcedByCaller suppresses the per-listen play-state event and
	// the per-call listens marker.
	// Only the in-process importers set it, and only because they
	// announce once per item when the run ends: a history is thousands
	// of plays of hundreds of tracks, and a row plus a device wake for
	// each would have every client re-polling the delta for as long as
	// the import runs. Nothing reachable from the API may set it - a
	// client reporting backdated sessions still needs the other devices
	// to learn, and it has no end-of-run pass to announce in.
	announcedByCaller bool
}

func (l *Playback) ingestListens(ctx context.Context, uc *UserCtx, sessions []ListenSession, opts listenIngestOptions) (ListenIngestResult, error) {
	var res ListenIngestResult
	// Resolve, then claim, then mark. Splitting the batch that way is
	// what keeps a long import off the write connection: the catalog
	// answers each distinct item once instead of once per play, and the
	// claims commit together instead of a transaction apiece.
	rows, rejected, err := l.resolveListens(ctx, uc, sessions)
	res.Rejected = rejected
	if err != nil || len(rows) == 0 {
		return res, err
	}
	claims := make([]wdb.ListenSession, len(rows))
	for i, r := range rows {
		claims[i] = wdb.ListenSession{
			UserID:    uc.ID,
			SessionID: r.s.SessionID,
			ItemPID:   string(r.it.PID),
			MediaType: r.mt,
			StartedAt: r.s.StartedAt,
			MsPlayed:  r.s.MsPlayed,
			SkippedMs: r.s.SkippedMs,
			Finished:  r.s.Finished,
			Client:    r.s.Client,
			Source:    r.source,
			Counted:   countsAsListen(r),
		}
	}
	claimed, err := l.db.InsertListens(ctx, claims)
	if err != nil {
		return res, &Error{Kind: KindInternal, Err: err}
	}
	// The outcome per claimed row, written back once the batch's marks
	// are done. A crash anywhere in between leaves claims the sweep
	// retries; that window is the batch rather than a single statement,
	// which is what the ten-minute arrival grace is sized for. Two
	// lists rather than a write apiece: the batch may be a whole
	// imported history.
	var landed, notOwed []string
	for i, r := range rows {
		if !claimed[i] {
			res.Duplicates++
			continue
		}
		res.Accepted++
		if claims[i].Counted {
			res.Counted++
		}
		out := l.markListenPlayed(ctx, uc, r.it, r.s, r.mt)
		if out.permanent != nil {
			// The mark can never apply (the item vanished mid-batch);
			// the listen itself is still valid data, so keep it.
			l.log.Warn("marking played", "pid", r.s.PID, "err", out.permanent)
		}
		switch {
		case out.marked:
			landed = append(landed, r.s.SessionID)
		case out.fatal == nil:
			// Did not cross, or can never apply: nothing is owed and
			// the sweep must not look at it again.
			notOwed = append(notOwed, r.s.SessionID)
		}
		if out.fatal != nil {
			// This row and every row behind it hold a claim their mark
			// never ran under, and a retry would read those claims as
			// duplicates and skip the mark forever, so they come back
			// out; what is already marked stays, and the retry redoes
			// exactly the rest.
			res.Accepted--
			if claims[i].Counted {
				res.Counted--
			}
			undo := unmarkedTail(rows, claimed, i)
			// Detached from the request's context on purpose: a
			// cancelled one is the likeliest reason the mark failed at
			// all, and a compensating delete that fails leaves exactly
			// the claims the retry has to skip.
			undoCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), listenUndoTimeout)
			delErr := l.db.DeleteListens(undoCtx, uc.ID, undo)
			cancel()
			if delErr != nil {
				l.log.Error("compensating listen delete", "sessions", len(undo), "err", delErr)
			}
			l.recordListenMarks(ctx, uc.ID, landed, notOwed)
			return res, out.fatal
		}
		if out.marked {
			// One event per marked listen, unless the caller announces
			// the run itself; see listenIngestOptions.
			if !opts.announcedByCaller {
				l.emitUserEvent(ctx, uc.ID, eventPlayState, string(r.it.PID))
			}
			// A crossed music listen is exactly the scrobble threshold;
			// deliveries drain from the durable outbox. Never for a
			// session the reporter calls imported, whoever reports it: a
			// household moving in has usually scrobbled that history
			// already, and re-sending years of it would be a second copy
			// on somebody else's service.
			if r.mt == "music" && r.source != "import" {
				l.Integrations.enqueueScrobbles(ctx, uc, r.it, r.s.StartedAt)
			}
		}
	}
	l.recordListenMarks(ctx, uc.ID, landed, notOwed)
	// Once per call that recorded anything, marked or not: the stats
	// reads follow the whole record, not only the plays that counted.
	if res.Accepted > 0 && !opts.announcedByCaller {
		l.emitUserEvent(ctx, uc.ID, eventListens, "")
	}
	return res, nil
}

// recordListenMarks writes back what each claimed row's mark did. Best
// effort: a failure here leaves the rows claimed, which is exactly what
// the sweep is for, and failing the ingest over it would take back
// listens whose marks already landed.
func (l *Playback) recordListenMarks(ctx context.Context, userID string, landed, notOwed []string) {
	// Detached from the request's context for the same reason the
	// compensating delete is: a cancelled one is the likeliest reason
	// the batch stopped where it did, and leaving the states unwritten
	// hands the sweep work it does not need.
	//
	// Its own bound rather than the compensating delete's five seconds.
	// Losing this write costs the sweep a re-mark of the whole batch an
	// hour later - every play counted twice - so it is worth waiting
	// out a scan or a backup holding the write connection, which the
	// tighter bound would not.
	stateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), listenMarkWriteTimeout)
	defer cancel()
	for _, w := range []struct {
		ids   []string
		state int
	}{{landed, wdb.ListenMarkLanded}, {notOwed, wdb.ListenMarkNotOwed}} {
		if err := l.db.SetListenMarkStates(stateCtx, userID, w.ids, w.state); err != nil {
			l.log.Warn("recording listen mark states", "state", w.state, "sessions", len(w.ids), "err", err)
		}
	}
}

// listenUndoTimeout bounds the compensating delete, which runs on a
// context detached from the caller's and so has none of its own.
const listenUndoTimeout = 5 * time.Second

// listenMarkWriteTimeout bounds the mark-state write-back, which runs
// detached the same way; see recordListenMarks for why it is longer.
const listenMarkWriteTimeout = 60 * time.Second

const (
	// listenMarkGrace is how long a claimed row is left alone, measured
	// from when it arrived, before the sweep calls it stranded. A batch
	// is claimed and then marked row by row, so anything younger than
	// this may simply still be in flight; ten minutes is longer than
	// any batch takes and far shorter than the hour between passes.
	listenMarkGrace = 10 * time.Minute
	// listenMarkSweepLimit bounds one pass, so a log that stranded
	// thousands of claims is worked off over hours instead of holding
	// the catalog for one long run.
	listenMarkSweepLimit = 500
)

// ListenMarkSweep is what one stranded-mark pass did.
type ListenMarkSweep struct {
	Scanned int
	Marked  int
	Settled int // rows that turned out to owe nothing
}

// SweepListenMarks re-runs the played-mark for listens that were
// claimed but whose outcome was never written back - the window
// between a mark landing and the statement that records it, which a
// crash or a lost write connection can fall into.
//
// This deliberately trades at-most-once for at-least-once. A crash in
// that window makes this pass mark the same listen a second time, and
// the catalog's play count always increments, so the play is counted
// twice; the alternative was losing it, which is what the log looked
// like before. The mark carries the session's own end time either way,
// so nothing about the catalog's recency moves.
//
// Scrobbles are deliberately not re-enqueued here. A delivery an hour
// late is worse than none, and the ingest that already marked this
// listen may well have enqueued one before it died - a second copy on
// somebody else's service is not recoverable the way a play count is.
func (l *Playback) SweepListenMarks(ctx context.Context) (ListenMarkSweep, error) {
	return l.sweepListenMarks(ctx, time.Now().Add(-listenMarkGrace).UnixNano())
}

// sweepListenMarks is the pass with its arrival cutoff supplied, so a
// test can drive it without waiting out the grace.
func (l *Playback) sweepListenMarks(ctx context.Context, cutoffNS int64) (ListenMarkSweep, error) {
	var rep ListenMarkSweep
	rows, err := l.db.PendingListenMarks(ctx, cutoffNS, listenMarkSweepLimit)
	if err != nil {
		return rep, &Error{Kind: KindInternal, Err: err}
	}
	rep.Scanned = len(rows)
	// A stranded batch is one user's, so the contexts are resolved once
	// and the outcomes batch per user exactly as ingest's do.
	ucs := map[string]sweptUser{}
	landed := map[string][]string{}
	notOwed := map[string][]string{}
	for _, r := range rows {
		who, known := ucs[r.UserID]
		if !known {
			who = l.sweptUserFor(ctx, r.UserID)
			ucs[r.UserID] = who
		}
		switch {
		case who.uc != nil:
		case who.gone:
			// The account is gone; the listen row survives it as data
			// and the mark it owed can never be made.
			rep.Settled++
			notOwed[r.UserID] = append(notOwed[r.UserID], r.SessionID)
			continue
		default:
			// The account could not be read - a busy database, a
			// cancelled context. Settling on that would drop the play
			// for good, which is the loss this sweep exists to prevent,
			// so the claim stands for the next pass.
			continue
		}
		uc := who.uc
		it, err := l.lib.Get(ctx, model.PID(r.ItemPID))
		if err != nil {
			switch KindOf(classify(err)) {
			case KindNotFound, KindInvalid:
				rep.Settled++
				notOwed[r.UserID] = append(notOwed[r.UserID], r.SessionID)
			default:
				// Transient: leave the claim standing for the next pass.
			}
			continue
		}
		out := l.markListenPlayed(ctx, uc, it, ListenSession{
			SessionID: r.SessionID,
			PID:       apiPID(prefixForKind(it.Kind), it.PID),
			StartedAt: r.StartedAt,
			MsPlayed:  r.MsPlayed,
			SkippedMs: r.SkippedMs,
			Finished:  r.Finished,
			Client:    r.Client,
			Source:    r.Source,
		}, mediaTypeForKind(it.Kind))
		switch {
		case out.fatal != nil:
			// The catalog is unavailable, not this row's problem;
			// every row behind it would fail the same way.
			l.log.Warn("sweeping stranded listen marks", "err", out.fatal)
			l.recordSweptMarks(ctx, landed, notOwed)
			return rep, out.fatal
		case out.marked:
			rep.Marked++
			landed[r.UserID] = append(landed[r.UserID], r.SessionID)
			l.emitUserEvent(ctx, r.UserID, eventPlayState, string(it.PID))
		default:
			rep.Settled++
			notOwed[r.UserID] = append(notOwed[r.UserID], r.SessionID)
		}
	}
	l.recordSweptMarks(ctx, landed, notOwed)
	return rep, nil
}

// sweptUser is what the sweep could learn about one row's account: a
// usable context, a definite absence, or neither. The three are kept
// apart because only the middle one may settle a row - collapsing a
// transient read failure into "gone" would write the row off for good.
type sweptUser struct {
	uc   *UserCtx
	gone bool
}

// sweptUserFor resolves one account for the sweep, distinguishing an
// account that is gone from one that could not be read. UserCtxByID
// does not serve: it answers a disabled account as gone, which is right
// for a caller acting for someone who has to be able to sign in and
// wrong here, where the play already happened.
func (l *Playback) sweptUserFor(ctx context.Context, userID string) sweptUser {
	u, err := l.db.UserByID(ctx, userID)
	switch {
	case errors.Is(err, wdb.ErrNotFound), err == nil && u == nil:
		return sweptUser{gone: true}
	case err != nil:
		l.log.Warn("sweeping listen marks: reading the account", "user", userID, "err", err)
		return sweptUser{}
	}
	uc, err := l.Grants.UserCtx(ctx, u)
	if err != nil {
		l.log.Warn("sweeping listen marks: building the account context", "user", userID, "err", err)
		return sweptUser{}
	}
	return sweptUser{uc: uc}
}

// recordSweptMarks writes back the sweep's outcomes per user.
func (l *Playback) recordSweptMarks(ctx context.Context, landed, notOwed map[string][]string) {
	for userID, ids := range landed {
		l.recordListenMarks(ctx, userID, ids, nil)
	}
	for userID, ids := range notOwed {
		l.recordListenMarks(ctx, userID, nil, ids)
	}
}

// unmarkedTail names the sessions a fatal mark at row `from` leaves
// claimed but unmarked - that row, whose mark failed, and every row
// behind it, which the loop never reached. Only claims this call made:
// a row that came back a duplicate belongs to an earlier ingest that
// marked it, and deleting that would let the retry count its play a
// second time.
func unmarkedTail(rows []resolvedListen, claimed []bool, from int) []string {
	undo := make([]string, 0, len(rows)-from)
	for j := from; j < len(rows); j++ {
		if claimed[j] {
			undo = append(undo, rows[j].s.SessionID)
		}
	}
	return undo
}

// resolvedListen is one well-formed session with the item it names.
type resolvedListen struct {
	s      ListenSession
	it     *model.ItemView
	mt     string
	source string
}

// resolveListens validates a batch, pairing each surviving session with
// its item and naming the permanent rejections separately.
//
// Each distinct pid resolves once. A flush of an offline queue is
// usually one item reported a handful of times, and a history import is
// hundreds of plays of the same few tracks; the resolve behind them is
// a catalog read, a library attribution and the content rules, so
// repeating it per play is the whole cost of a batch. The answer is
// remembered for the call only, misses included, which also fixes the
// visibility of an item deleted mid-batch at one value rather than
// letting half the batch land: a mark against a vanished item is
// already the permanent outcome the caller logs and keeps the listen
// for.
func (l *Playback) resolveListens(ctx context.Context, uc *UserCtx, sessions []ListenSession) ([]resolvedListen, []RejectedListen, error) {
	// answer is one pid's resolution: the item, or the rejection every
	// session naming it earns.
	type answer struct {
		it   *model.ItemView
		code string
		msg  string
	}
	seen := make(map[string]answer, len(sessions))
	rows := make([]resolvedListen, 0, len(sessions))
	var rejected []RejectedListen
	for _, s := range sessions {
		if reason := invalidSession(s); reason != "" {
			rejected = append(rejected, RejectedListen{
				SessionID: s.SessionID, Code: "invalid-request", Message: reason,
			})
			continue
		}
		a, known := seen[s.PID]
		if !known {
			it, err := l.Grants.getVisibleItem(ctx, uc, s.PID)
			switch {
			case err == nil:
				a = answer{it: it}
			case KindOf(err) == KindNotFound || KindOf(err) == KindInvalid:
				a = answer{code: string(KindOf(err)), msg: "unknown item " + s.PID}
			default:
				return nil, rejected, err
			}
			seen[s.PID] = a
		}
		if a.it == nil {
			rejected = append(rejected, RejectedListen{
				SessionID: s.SessionID, Code: a.code, Message: a.msg,
			})
			continue
		}
		source := s.Source
		if source == "" {
			source = "live"
		}
		rows = append(rows, resolvedListen{
			s: s, it: a.it, mt: mediaTypeForKind(a.it.Kind), source: source,
		})
	}
	return rows, rejected, nil
}

// listenMarkOutcome is what one accepted listen's played decide-act
// produced. The two error kinds are not interchangeable: fatal fails
// the batch and takes the listen row back out, while permanent is a
// mark that can never apply and leaves the listen standing.
type listenMarkOutcome struct {
	marked    bool
	fatal     error
	permanent error
}

// markListenPlayed evaluates whether one accepted listen crosses its
// medium's played threshold and applies the mark, under the item's
// stripe so the read it decides from and the write it makes are one
// step against a concurrent checkpoint or undo.
//
// The mark carries the session's own end time, so the catalog's
// recency follows the play rather than the report: an import of last
// year's history leaves last-played where the plays were, and the
// catalog's never-backwards rule means a late arrival cannot regress
// one that came in on time.
//
// Event emission and the scrobble enqueue are the caller's, so nothing
// under the stripe reaches past the catalog.
func (l *Playback) markListenPlayed(ctx context.Context, uc *UserCtx, it *model.ItemView, s ListenSession, mt string) listenMarkOutcome {
	unlock := l.lockPlayed(uc.ID, it.PID)
	defer unlock()
	playedAt := listenPlayedAt(s)
	// A track is never finished by hearing it: finished stays false, and
	// the listen's own row keeps the session's word for the log. ends is
	// an episode finished on the session's word, apart from its play.
	crossed, finished, ends := false, false, false
	switch mt {
	case "podcast", "audiobook":
		// Spoken word derives played from the position reached, never
		// the listened-milliseconds ratio (trimming and speed changes
		// must not distort it); the client finished flag counts for
		// single-file episodes but never finishes a multi-part book.
		// The stored position is the right input here even though a
		// session carries no position of its own: clients flush
		// checkpoints before listen reports (live and in the offline
		// outbox), and the checkpoint path evaluates the same crossing
		// independently, so an out-of-order listen can never lose a
		// mark for good.
		st, stErr := l.lib.Playback().State(ctx, model.PID(uc.CatalogPID), it.PID)
		if stErr != nil {
			return listenMarkOutcome{fatal: classify(stErr)}
		}
		var pos int64
		if st != nil {
			pos = st.PositionMS
		}
		// nil, not the session's own time: a listen is an event, and a
		// later un-mark keeps the count by contract. See the deferral
		// in spokenWordCrossing.
		crossed, finished = spokenWordCrossing(it, st, pos, nil)
		if mt == "podcast" && s.Finished && (st == nil || !st.Finished) {
			// The position may never say so: an episode is measured by its
			// feed's length, and the file it streamed can be shorter. Its
			// play may be counted already, at the played mark on the way.
			crossed = st == nil || !st.Played
			finished = false
			if crossed && s.Source == "import" {
				// The play carries the finish: set after it at the same
				// recorded time, the finish would read as a replay.
				finished = true
			} else {
				// A change since the session stands: an un-mark, or the
				// episode taken up again elsewhere. The mark on the way to
				// this end is none, though a session that was paused ends
				// before it by its own time: a play moves both stamps.
				ends = st == nil || st.PlayedChangedAt <= max(playedAt, st.LastPlayedAt)
			}
		}
	default:
		crossed = countsAsPlay(s.MsPlayed, it.DurationMS, s.Finished, s.Source == "import")
	}
	if !crossed && !ends {
		return listenMarkOutcome{}
	}
	user := model.PID(uc.CatalogPID)
	var err error
	if crossed {
		err = l.lib.Playback().MarkPlayed(ctx, user, it.PID, finished, &playedAt)
	}
	if ends && err == nil {
		// Now for a session just played, whose own time leaves out its
		// pauses: the checkpoint sent with it is told from playing again by
		// when this changed.
		asOf := &playedAt
		if s.Source != "import" {
			asOf = nil
		}
		_, err = l.lib.Playback().SetPlayed(ctx, user, it.PID, true, true, nil, asOf)
		if err != nil && crossed {
			// The play is counted, and failing the batch would count it
			// again on the retry.
			l.log.Warn("finishing an episode", "pid", string(it.PID), "err", err)
			err = nil
		}
	}
	if err != nil {
		err = classify(err)
		switch KindOf(err) {
		case KindNotFound, KindInvalid:
			return listenMarkOutcome{permanent: err}
		default:
			return listenMarkOutcome{fatal: err}
		}
	}
	l.touchPlayStamp(ctx, uc, it, changeFirstParty)
	return listenMarkOutcome{marked: true}
}

// invalidSession reports why a reported session can never be recorded,
// or "" when it is well formed. The declared body constraints are
// enforced here because the generated binding does not enforce them,
// and these values feed a permanent store.
func invalidSession(s ListenSession) string {
	switch {
	case s.SessionID == "":
		return "sessionId is required"
	case len(s.SessionID) > 64:
		return "sessionId must be at most 64 characters"
	case s.PID == "":
		return "pid is required"
	case s.MsPlayed < 0:
		return "msPlayed must not be negative"
	case s.SkippedMs < 0:
		return "skippedMs must not be negative"
	case len(s.Client) > 128:
		return "client must be at most 128 characters"
	case s.Source != "" && s.Source != "live" && s.Source != "import":
		return "source must be live or import"
	case s.StartedAt.Before(listenEpochFloor):
		// The zero time reaches the store as a nanosecond count that
		// overflowed, which reads back as a date nothing ordered by it
		// can place. A backdated import is welcome; one from before
		// there were files to play is not what any of them mean.
		return "startedAt is too far in the past"
	case s.StartedAt.After(time.Now().Add(listenFutureSkew)):
		// Ahead of the server by more than a clock is ever wrong by. A
		// play dated next year sorts above everything real in the
		// resume dock and the history feed for as long as it stands.
		return "startedAt is in the future"
	}
	return ""
}

var (
	// listenEpochFloor and listenFutureSkew bound when a reported
	// session may claim to have happened. Wide enough that a device
	// with a badly set clock still records, narrow enough that a
	// corrupt account export cannot date a play past everything real.
	listenEpochFloor = time.Unix(0, 0)
	listenFutureSkew = 24 * time.Hour
)

// countsAsPlay is the one rule for music: half the track, or four
// minutes of one no longer than musicLongTrack. Reaching the end is not
// hearing it, so finished decides only where the length is not known. A
// history moved in is taken at its source's word that a play finished:
// the source applied a rule of its own.
func countsAsPlay(msPlayed, durationMS int64, finished, imported bool) bool {
	switch {
	case finished && (imported || durationMS <= 0):
		return true
	case msPlayed <= 0 || durationMS <= 0:
		return false
	case float64(msPlayed) >= musicPlayedFraction*float64(durationMS):
		return true
	}
	return msPlayed >= musicPlayedFloor.Milliseconds() && durationMS <= musicLongTrack.Milliseconds()
}

// countsAsListen says whether a reported session is a listen, decided
// once from the item's length as the session is recorded.
func countsAsListen(r resolvedListen) bool {
	imported := r.source == "import"
	if r.mt == "music" {
		return countsAsPlay(r.s.MsPlayed, r.it.DurationMS, r.s.Finished, imported)
	}
	return r.s.MsPlayed >= spokenListenFloor.Milliseconds() || (imported && r.s.Finished)
}
