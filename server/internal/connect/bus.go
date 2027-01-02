package connect

import (
	"context"
	"errors"
	"time"
)

// Client-to-server frame payloads, decoded by the transport layer and
// handed here. Shapes mirror the spec components (WsCommandFrame,
// WsRegisterEndpointFrame, WsCommandResultFrame, WsSessionReportFrame,
// WsWatchFrame).

// CommandArgs carries a controller command's arguments.
type CommandArgs struct {
	PositionMS *int64
	Volume     *float64
	Rate       *float64
	ItemPids   []string
	Index      *int
	Repeat     string
	Shuffle    *bool
}

// SessionReport is one state report from a playing client. The steady
// fields carry current truth on every report; ItemPids rides only
// queue changes (and the creating report): nil says nothing of the queue,
// and empty says it is cleared. The reported queue version
// is an edge signal only; the server publishes its own counter.
type SessionReport struct {
	Playing    bool
	PositionMS int64
	Index      int
	Rate       *float64
	Volume     *float64
	ItemPids   []string
	Repeat     string
	Shuffle    *bool
	// Source is what the queue in ItemPids was built from, read only
	// with it: nil then is a queue put together by hand.
	Source *QueueSource
}

// HandleRegister registers the connection as a controllable client
// endpoint and returns its endpoint id. An endpoint with a session on it,
// or one being loaded, goes on answering to the connection that has it: a
// second tab opening is no reason to stop hearing the one that plays.
func (s *Service) HandleRegister(link *ClientLink, name string, volumeControl, rateControl bool) string {
	endpointID := clientEndpointID(link.SessionID)
	s.mu.Lock()
	_, held := s.byEndpoint[endpointID]
	if !held {
		_, held = s.pendingLoads[endpointID]
	}
	ep := s.reg.RegisterClient(link, name, volumeControl, rateControl, held)
	s.mu.Unlock()
	link.setRegistered(true)
	for _, other := range s.reg.others(link) {
		// Another tab of the browser, or what an app that was killed or
		// changed networks left behind: that one keeps the endpoint and its
		// session until it is found gone.
		if other.probe != nil {
			other.probe()
		}
	}
	s.cfg.InvalidatePlayer()
	return ep.ID
}

// HandleCommand executes a controller command against a session. The
// returned snapshot (when non-nil) rides the ack.
func (s *Service) HandleCommand(ctx context.Context, link *ClientLink, sessionID, verb string, args CommandArgs) (*Session, error) {
	s.mu.Lock()
	sess, ok := s.sessions[sessionID]
	if !ok || !s.visibleSessionLocked(link.UserID, sess) {
		s.mu.Unlock()
		return nil, ErrNotFound
	}
	authority := sess.authority
	endpointID := sess.endpointID
	driver := sess.driver
	tm := sess.timeline
	owner := sess.ownerID
	s.mu.Unlock()

	if err := validateCommand(verb, args); err != nil {
		return nil, err
	}
	if ep, ok := s.reg.Lookup(owner, endpointID); ok {
		if ep.Shared && !s.sharedAllowed(link.UserID) {
			return nil, ErrForbidden
		}
		if verb == "set-volume" && !ep.VolumeControl {
			return nil, InvalidError{Msg: "this endpoint has no volume control"}
		}
		if verb == "set-rate" && !ep.RateControl {
			return nil, InvalidError{Msg: "this endpoint has no rate control"}
		}
	}
	if verb == "set-queue" && link.UserID != owner {
		// The sender's own reach first: the queue resolves for the owner,
		// which would put on the device, and name in the ack, a track the
		// sender cannot see.
		if _, err := s.cfg.Resolver.Entries(ctx, link.UserID, args.ItemPids); err != nil {
			return nil, err
		}
	}

	if authority == AuthorityMirror || driver == nil {
		if target, ok := s.reg.link(endpointID); ok && target == link {
			// The caller drives this session locally; routing the
			// command back to it over its own read loop would wait on
			// a result that loop cannot produce until the wait ends.
			return nil, InvalidError{Msg: "this client drives the session locally; apply it to the local player"}
		}
		if err := s.routeCommandToClient(ctx, sess.id, endpointID, verb, args); err != nil {
			return nil, err
		}
		if verb == "stop" {
			// A stop is the end of a mirror session, because that is
			// what it is on the client: it clears the queue as well as
			// silencing the engine, and forgets the session it was
			// reporting under. Left standing here, the row would keep
			// the endpoint looking busy in every picker while its
			// client reported into a session it could no longer be
			// told about - and every later routed verb would come back
			// `no-session`. Not another routed stop: the client has
			// already done it.
			snap, err := s.Session(link.UserID, sessionID)
			if err != nil {
				return nil, err
			}
			s.mu.Lock()
			if live, ok := s.sessions[sessionID]; ok {
				s.endSessionLocked(live, false)
			}
			s.mu.Unlock()
			s.cfg.InvalidatePlayer()
			snap.Playing = false
			return &snap, nil
		}
		// The client's own report updates the mirror; ack with the
		// current snapshot (slightly stale is honest here).
		snap, err := s.Session(link.UserID, sessionID)
		if err != nil {
			return nil, err
		}
		return &snap, nil
	}
	if err := s.applyRemoteCommand(ctx, sess, driver, tm, verb, args); err != nil {
		return nil, err
	}
	snap, err := s.Session(link.UserID, sessionID)
	if err != nil {
		return nil, err
	}
	s.notifyWatchers(sessionID)
	return &snap, nil
}

func validateCommand(verb string, args CommandArgs) error {
	switch verb {
	case "play", "pause", "stop", "next", "previous":
		return nil
	case "seek":
		if args.PositionMS == nil || *args.PositionMS < 0 {
			return InvalidError{Msg: "seek needs a non-negative positionMs"}
		}
	case "set-volume":
		if args.Volume == nil || *args.Volume < 0 || *args.Volume > 1 {
			return InvalidError{Msg: "set-volume needs volume between 0 and 1"}
		}
	case "set-rate":
		if args.Rate == nil || *args.Rate < minRate || *args.Rate > maxRate {
			return InvalidError{Msg: "set-rate needs a rate between 0.25 and 5"}
		}
	case "set-queue":
		if len(args.ItemPids) == 0 || len(args.ItemPids) > maxQueueItems {
			return InvalidError{Msg: "set-queue needs 1 to 500 itemPids"}
		}
		if args.Index != nil && (*args.Index < 0 || *args.Index >= len(args.ItemPids)) {
			return InvalidError{Msg: "set-queue index is outside the queue"}
		}
	case "set-repeat":
		switch args.Repeat {
		case "off", "all", "one":
		default:
			return InvalidError{Msg: "set-repeat needs repeat off, all, or one"}
		}
	case "set-shuffle":
		if args.Shuffle == nil {
			return InvalidError{Msg: "set-shuffle needs shuffle"}
		}
	default:
		return InvalidError{Msg: "unknown verb " + verb}
	}
	return nil
}

// routeCommandToClient forwards a verb to the client driving the
// session.
func (s *Service) routeCommandToClient(ctx context.Context, sessionID, endpointID, verb string, args CommandArgs) error {
	link, ok := s.reg.link(endpointID)
	if !ok {
		return ErrEndpointOffline
	}
	cmd := wireEndpointCommand{
		Type:       "endpoint-cmd",
		SessionID:  sessionID,
		Verb:       verb,
		ItemPids:   args.ItemPids,
		Index:      args.Index,
		PositionMS: args.PositionMS,
		Volume:     args.Volume,
		Rate:       args.Rate,
		Repeat:     args.Repeat,
		Shuffle:    args.Shuffle,
	}
	res, err := s.routeToLink(ctx, link, cmd)
	if err != nil {
		return err
	}
	if !res.ok {
		msg := res.message
		if msg == "" {
			msg = "the client rejected the command"
		}
		// The client's own code travels with its message; the
		// transport whitelists it before it reaches the wire.
		return InvalidError{Msg: msg, Code: res.code}
	}
	return nil
}

// applyRemoteCommand drives the endpoint for a server-authoritative
// session and updates the session's observed state optimistically
// (driver events refine it).
func (s *Service) applyRemoteCommand(ctx context.Context, sess *session, driver Driver, tm *TimelineMedia, verb string, args CommandArgs) error {
	now := s.cfg.Now()
	// here settles where the session stands before mutate changes how it
	// plays on.
	here := func(mutate func()) {
		s.updateSession(sess, func() {
			sess.q.PositionMS = sess.q.extrapolate(now)
			sess.q.PositionAt = now
			s.hearLocked(sess, sess.q.PositionMS, now)
			mutate()
		})
	}
	switch verb {
	case "play":
		s.mu.Lock()
		idle := sess.idle
		s.mu.Unlock()
		if idle {
			return s.playIdle(ctx, sess)
		}
		if err := driver.Play(ctx); err != nil {
			return commandFailed(err)
		}
		here(func() { sess.q.Playing = true })
	case "pause":
		if err := driver.Pause(ctx); err != nil {
			return commandFailed(err)
		}
		here(func() { sess.q.Playing = false })
		s.checkpointRemote(ctx, sess)
	case "stop":
		if err := driver.Stop(ctx); err != nil {
			return commandFailed(err)
		}
		here(func() { sess.q.Playing, sess.idle = false, true })
		s.checkpointRemote(ctx, sess)
	case "seek":
		return s.remoteSeek(ctx, sess, driver, tm, *args.PositionMS, true)
	case "next", "previous":
		return s.remoteSkip(ctx, sess, driver, tm, verb == "next")
	case "set-volume":
		if err := driver.SetVolume(ctx, *args.Volume); err != nil {
			return commandFailed(err)
		}
		v := *args.Volume
		s.updateSession(sess, func() { sess.q.Volume = &v })
	case "set-rate":
		if err := driver.SetRate(ctx, *args.Rate); err != nil {
			return commandFailed(err)
		}
		here(func() { sess.q.Rate = *args.Rate })
	case "set-queue":
		return s.remoteSetQueue(ctx, sess, args)
	case "set-repeat":
		return s.remoteSetRepeat(ctx, sess, args.Repeat)
	case "set-shuffle":
		return s.remoteSetShuffle(ctx, sess, *args.Shuffle)
	}
	return nil
}

// remoteSeek moves within the entry the session is on. A queue loaded
// as one timeline seeks that stream, or is loaded again from the entry
// where the one before it would still be heard there; a queue loaded per
// item seeks inside the loaded item, unless the target lies in another
// part of a multi-file audiobook - a different file, so the device is
// reloaded at it and the chapter jump costs a brief gap. An idle device
// has nothing to seek in: the session moves alone, and the next play
// starts there. chosen says the listener picked the target, which takes
// the entry up anew and is written at once.
func (s *Service) remoteSeek(ctx context.Context, sess *session, driver Driver, tm *TimelineMedia, target int64, chosen bool) error {
	s.mu.Lock()
	index := sess.q.Index
	s.hearLocked(sess, sess.q.extrapolate(s.cfg.Now()), s.cfg.Now())
	mediaIdx, inMediaMS := place(sess.slots, index, target)
	playing, idle := sess.q.Playing, sess.idle
	version, entries := sess.q.QueueVersion, sess.q.Entries
	loads := !idle && mediaIdx != sess.mediaIndex
	if tm != nil {
		loads, inMediaMS = !idle && !tm.plays(index, target), timelineAbsoluteMS(tm, index, target)
	}
	if loads {
		// What the device says meanwhile is of the new media.
		sess.moving++
	}
	s.mu.Unlock()

	var err error
	if loads {
		err = s.reloadRemote(ctx, sess, entries, index, target, playing)
	} else if !idle {
		if err = driver.SeekTo(ctx, inMediaMS); err != nil {
			err = commandFailed(err)
		}
	}
	now := s.cfg.Now()
	s.updateSession(sess, func() {
		if loads {
			sess.moving--
		}
		if err != nil || !sess.on(index, version) {
			return
		}
		sess.q.PositionMS = target
		sess.q.PositionAt = now
		s.jumpLocked(sess, target, now)
		if chosen && sess.entry != nil {
			sess.entry.takenUp, sess.entry.ended = now, false
		}
	})
	if err == nil && chosen {
		s.checkpointRemote(ctx, sess)
	}
	return err
}

func commandFailed(err error) error {
	return InvalidError{Msg: "the endpoint rejected the command: " + err.Error()}
}

// updateSession runs mutate in one hold, and announces a session that
// starts or stops playing by it.
func (s *Service) updateSession(sess *session, mutate func()) {
	s.mu.Lock()
	played := sess.q.Playing
	mutate()
	if !sess.ended {
		sess.updatedAt = s.cfg.Now()
	}
	turned := sess.q.Playing != played
	s.mu.Unlock()
	if turned {
		s.cfg.InvalidatePlayer()
	}
}

// playIdle plays on where the session stands on a device that holds
// nothing to resume: a load. An entry that ended there starts over.
func (s *Service) playIdle(ctx context.Context, sess *session) error {
	s.mu.Lock()
	index, version, entries := sess.q.Index, sess.q.QueueVersion, sess.q.Entries
	startMS := sess.q.PositionMS
	over := sess.entry != nil && sess.entry.ended
	if over {
		startMS = 0
	}
	sess.moving++
	s.mu.Unlock()
	err := s.reloadRemote(ctx, sess, entries, index, startMS, true)
	s.updateSession(sess, func() {
		sess.moving--
		if err != nil || !sess.on(index, version) {
			return
		}
		s.landLocked(sess, index, startMS, true)
		if over {
			sess.entry.takenUp, sess.entry.ended = s.cfg.Now(), false
		}
	})
	if err != nil {
		return err
	}
	s.persist(ctx, sess, true)
	return nil
}

// remoteSkip moves to the adjacent queue entry, which starts at the
// listener's own place on it. Nothing is written for that entry here: the
// place it starts at is the one already kept.
func (s *Service) remoteSkip(ctx context.Context, sess *session, driver Driver, tm *TimelineMedia, forward bool) error {
	s.mu.Lock()
	from := sess.q.Index
	index := from - 1
	if forward {
		index = from + 1
	}
	if index < 0 {
		index = 0
	}
	if index >= len(sess.q.Entries) {
		if sess.q.Repeat == "all" {
			index = 0
		} else {
			s.mu.Unlock()
			// The code a client endpoint answers the same refusal with, so
			// a controller words it in its own language either way.
			return InvalidError{Msg: "already at the end of the queue", Code: "queue-end"}
		}
	}
	// Where it stands now, before the time the device takes to load.
	now := s.cfg.Now()
	stood := sess.q.extrapolate(now)
	version, entries := sess.q.QueueVersion, sess.q.Entries
	// Nothing loaded to be moved in, or a load running on past an entry that
	// is to repeat (remoteSetRepeat).
	stale := sess.idle || sess.q.Repeat == "one" && sess.loadEnd() > index
	playing, repeat := sess.q.Playing, sess.q.Repeat
	sess.moving++
	s.mu.Unlock()

	var moves, starts bool
	var entry *entryPlace
	var startMS int64
	start := func(index int) error {
		// A skip that stays on the entry (previous on the first, next round a
		// queue of one) restarts it.
		moves, entry, startMS = index != from, nil, 0
		if moves {
			entry = s.placeOf(ctx, sess.ownerID, entries[index].PID)
			startMS = entry.hadMS
		}
		loads := tm == nil || stale || !tm.plays(index, startMS)
		starts = loads || !playing
		if loads {
			return s.reloadRemote(ctx, sess, entries, index, startMS, true)
		}
		if err := driver.SeekTo(ctx, timelineAbsoluteMS(tm, index, startMS)); err != nil {
			return commandFailed(err)
		}
		if starts {
			// A seek leaves a paused device paused.
			if err := driver.Play(ctx); err != nil {
				return commandFailed(err)
			}
		}
		return nil
	}
	index, err := startPlayable(index, start, func(no entryRefused) int {
		switch {
		case forward:
			return no.next(repeat)
		case no.before < 0:
			return from
		}
		return no.before
	})
	var left *departure
	s.updateSession(sess, func() {
		sess.moving--
		// Ended, or moved by another command meanwhile: what this one left
		// is settled already.
		if err != nil || !sess.on(from, version) {
			return
		}
		left = s.departLocked(sess, stood, reachedEnd(stood, sess.q.currentDurationMS(), 0), now)
		if moves {
			sess.entry = entry
			entry.takenUp = s.cfg.Now()
		} else if sess.entry != nil {
			sess.entry.takenUp, sess.entry.ended = s.cfg.Now(), false
		}
		s.landLocked(sess, index, startMS, sess.q.Playing || starts)
	})
	switch {
	case err != nil || left == nil:
		return err
	case moves:
		s.settleDeparture(ctx, left)
	default:
		s.flushListen(ctx, left.ownerID, left.listen)
	}
	s.persist(ctx, sess, true)
	return nil
}

// startPlayable has start begin at index, and past an entry the device cannot
// play, at the one beside it that past names (-1 for none). It answers the one
// it began at. Three tries reach any that can be played: the one asked for,
// the queue's first, and the first after that.
func startPlayable(index int, start func(index int) error, past func(entryRefused) int) (int, error) {
	err := start(index)
	var no entryRefused
	for tries := 1; tries < 3 && errors.As(err, &no); tries++ {
		to := past(no)
		if to < 0 {
			break
		}
		index = to
		err = start(index)
	}
	return index, err
}

// remoteSetQueue replaces a remote session's queue and reloads.
func (s *Service) remoteSetQueue(ctx context.Context, sess *session, args CommandArgs) error {
	entries, err := s.cfg.Resolver.Entries(ctx, sess.ownerID, args.ItemPids)
	if err != nil {
		return err
	}
	index := 0
	if args.Index != nil {
		index = *args.Index
	}
	var positionMS int64
	if args.PositionMS != nil {
		positionMS = *args.PositionMS
	}
	if err := s.loadQueue(ctx, sess, entries, index, positionMS, true); err != nil {
		return err
	}
	s.cfg.Sink.SetQueue(ctx, sess.ownerID, args.ItemPids)
	s.cfg.InvalidatePlayer()
	return nil
}

// remoteSetShuffle reorders the remaining queue and reloads.
func (s *Service) remoteSetShuffle(ctx context.Context, sess *session, on bool) error {
	s.mu.Lock()
	entries := sess.q.Entries
	if on {
		entries = shuffledEntries(entries, sess.q.Index)
	}
	positionMS, playing := sess.q.extrapolate(s.cfg.Now()), sess.q.Playing
	s.mu.Unlock()
	if on {
		if err := s.loadQueue(ctx, sess, entries, 0, positionMS, playing); err != nil {
			return err
		}
	}
	// Turning shuffle off keeps the current order by contract (the spec
	// states it; there is no original order to restore once the remainder
	// was reshuffled). Only the flag changes.
	s.updateSession(sess, func() { sess.q.Shuffle = on })
	s.persist(ctx, sess, true)
	if on {
		s.cfg.InvalidatePlayer()
	}
	return nil
}

// remoteSetRepeat keeps a device that is to repeat one entry from running on
// into the next, by loading that entry alone (renderQueue). Taken back,
// nothing changes at the device: the queue goes on once the entry has ended
// (onLoadFinished).
func (s *Service) remoteSetRepeat(ctx context.Context, sess *session, repeat string) error {
	var runsOn, playing bool
	var entries []QueueEntry
	var index int
	var stood int64
	var before string
	s.updateSession(sess, func() {
		before = sess.q.Repeat
		sess.q.Repeat = repeat
		runsOn = repeat == "one" && !sess.idle && sess.loadEnd() > sess.q.Index
		entries, index, playing = sess.q.Entries, sess.q.Index, sess.q.Playing
		stood = sess.q.extrapolate(s.cfg.Now())
	})
	if runsOn {
		err := s.loadQueue(ctx, sess, entries, index, stood, playing)
		if err != nil {
			s.updateSession(sess, func() {
				if sess.q.Repeat == repeat {
					sess.q.Repeat = before
				}
			})
		}
		return err
	}
	s.persist(ctx, sess, true)
	return nil
}

// loadQueue puts another queue on the session's device, and moves the
// session onto it once the device has taken it. The entry the session was
// on is left, unless the new queue goes on with it: an edit of what comes
// after sends the whole queue too.
func (s *Service) loadQueue(ctx context.Context, sess *session, entries []QueueEntry, index int, positionMS int64, play bool) error {
	now := s.cfg.Now()
	s.mu.Lock()
	from, version := sess.q.Index, sess.q.QueueVersion
	stood := sess.q.extrapolate(now)
	sess.moving++
	s.mu.Unlock()
	entry := s.placeAtStart(ctx, sess.ownerID, entries[index].PID, positionMS)
	err := s.reloadRemote(ctx, sess, entries, index, positionMS, play)
	var left *departure
	s.updateSession(sess, func() {
		sess.moving--
		if err != nil || sess.ended {
			return
		}
		if !sess.on(from, version) {
			// Another command moved it meanwhile, and this queue still
			// replaces what that left it on.
			now = s.cfg.Now()
			stood = sess.q.extrapolate(now)
		}
		if sess.q.currentPID() == entries[index].PID {
			s.hearLocked(sess, stood, now)
		} else {
			left = s.departLocked(sess, stood, reachedEnd(stood, sess.q.currentDurationMS(), 0), now)
			sess.entry = entry
			entry.takenUp = s.cfg.Now()
		}
		sess.q.Entries = entries
		sess.q.QueueVersion++
		s.landLocked(sess, index, positionMS, play)
	})
	if err != nil {
		return err
	}
	s.settleDeparture(ctx, left)
	s.persist(ctx, sess, true)
	return nil
}

// reloadRemote renders entries, the session's queue or the one to replace
// it, onto the session's endpoint.
func (s *Service) reloadRemote(ctx context.Context, sess *session, entries []QueueEntry, index int, positionMS int64, play bool) error {
	s.mu.Lock()
	ep, ok := s.reg.Lookup(sess.ownerID, sess.endpointID)
	driver := sess.driver
	ownerID := sess.ownerID
	alone := sess.q.Repeat == "one"
	s.mu.Unlock()
	if !ok || driver == nil {
		return ErrEndpointOffline
	}
	bases := s.cfg.Bases.forKind(ep.Kind)
	ttl := mediaTTL(entries)
	var lastErr error
	for _, base := range bases {
		rendered, err := s.renderQueue(ctx, ownerID, ep, driver, entries, index, positionMS, alone, base, ttl)
		if err != nil {
			if lastErr != nil {
				s.forgetLoad(sess)
			}
			return err
		}
		if err := s.driveLoad(ctx, sess, driver, rendered, index, positionMS, play); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	// Nothing loaded, so nothing on the device answers to the mapping
	// the session was holding. Reports stop being read as positions
	// until a load lands, and the queue carries on from where it was
	// rather than adopting a number in units it no longer knows.
	s.forgetLoad(sess)
	return commandFailed(lastErr)
}

// forgetLoad drops the mapping a failed load leaves behind.
func (s *Service) forgetLoad(sess *session) {
	s.mu.Lock()
	sess.timeline = nil
	sess.slots = nil
	sess.mediaIndex = 0
	s.mu.Unlock()
}

// HandleCommandResult resolves a routed command's waiter.
func (s *Service) HandleCommandResult(id string, ok bool, code, message string) {
	s.mu.Lock()
	r, found := s.routes[id]
	s.mu.Unlock()
	if !found {
		return
	}
	select {
	case r.done <- routeResult{ok: ok, code: code, message: message}:
	default:
	}
}

// HandleSessionReport mirrors a playing client's state. The bool
// result says whether a session frame should be sent back (identity
// assigned, or the terminal one of reportTargetLocked).
//
// The session, and the endpoint with it, belongs to the connection that
// last reported it. Another one takes both over by reporting its own
// queue, and the one before it is told.
func (s *Service) HandleSessionReport(ctx context.Context, link *ClientLink, rep SessionReport) (*Session, bool) {
	endpointID := clientEndpointID(link.SessionID)
	if rep.ItemPids != nil && len(rep.ItemPids) == 0 {
		s.queueCleared(ctx, endpointID, link, rep)
		return nil, false
	}
	if !link.isRegistered() {
		// An unregistered connection reporting playback implicitly
		// registers with defaults: reports are what make Connect see
		// local playback at all.
		s.HandleRegister(link, "", true, true)
	}

	s.mu.Lock()
	sess, answer, keep := s.reportTargetLocked(endpointID, link, rep)
	var entries []QueueEntry
	if keep && len(rep.ItemPids) > 0 {
		// The queue's titles are a catalog read, taken off the lock for a
		// report the checks keep, which then run again. The entries go
		// live in the same hold as the queue's version: a push between
		// the two would pair the new version with the old entries, and
		// every later one would leave the queue out as unchanged.
		s.mu.Unlock()
		entries = s.reportedEntries(ctx, link.UserID, rep.ItemPids)
		s.mu.Lock()
		sess, answer, keep = s.reportTargetLocked(endpointID, link, rep)
	}
	if !keep {
		s.mu.Unlock()
		return answer, answer != nil
	}
	created, taken := false, false
	if before, ok := s.reg.link(endpointID); ok && before != link {
		if sess != nil {
			taken = true
			before.Send(WireSessionFrame(s.endedAnswer(sess.id, endpointID, before.UserID), before.UserID, false))
		}
		s.reg.AnswerThrough(link)
	}
	if sess == nil {
		sess = &session{
			id:         newSessionID(),
			ownerID:    link.UserID,
			ownerName:  link.UserName,
			endpointID: endpointID,
			authority:  AuthorityMirror,
			q:          queueState{Rate: 1, Repeat: "off"},
			createdAt:  s.cfg.Now(),
		}
		s.sessions[sess.id] = sess
		s.byEndpoint[endpointID] = sess.id
		created = true
		if mark := s.recentEnds[endpointID]; mark.key == queueKey(rep.Source, entries) {
			// The queue its last session ended on: where that was paused,
			// this one has been since.
			sess.still, sess.heardOutAt = mark.still, mark.heardOutAt
		}
	}

	now := s.cfg.Now()
	queueChanged := len(rep.ItemPids) > 0
	turned := !created && sess.q.Playing != rep.Playing
	if sess.q.Playing {
		sess.heard += sess.q.heardUntil(now).Sub(sess.q.PositionAt)
	}
	// The queue this one replaces, saved before the row it shared is
	// written over, or the key of one that is over.
	var left *session
	over, overAt := "", time.Time{}
	if queueChanged && !created {
		left, over, overAt = s.supersedeLocked(sess, rep.Source, entries, now)
	}
	sess.authority = AuthorityMirror
	sess.q.Playing = rep.Playing
	sess.q.PositionMS = rep.PositionMS
	sess.q.PositionAt = now
	if rep.Rate != nil {
		sess.q.Rate = *rep.Rate
	}
	if rep.Volume != nil {
		sess.q.Volume = rep.Volume
	}
	if rep.Repeat != "" {
		sess.q.Repeat = rep.Repeat
	}
	if rep.Shuffle != nil {
		sess.q.Shuffle = *rep.Shuffle
	}
	if queueChanged {
		// The published queue version is the server's own monotone
		// counter; the client's number is only the change signal.
		sess.q.QueueVersion++
		sess.q.Entries = entries
		sess.q.Source = rep.Source
	}
	sess.q.Index = sess.q.nearest(rep.Index)
	sess.settle()
	sess.updatedAt = now
	snap := s.snapshotLocked(sess)
	s.mu.Unlock()

	if left != nil {
		s.persist(ctx, left, false)
	}
	if over != "" {
		s.dropPlaces(ctx, link.UserID, over, overAt)
	}
	if queueChanged {
		s.cfg.Sink.SetQueue(ctx, link.UserID, rep.ItemPids)
		s.persist(ctx, sess, true)
		s.cfg.InvalidatePlayer()
	} else if turned {
		// A queue paused here is one to carry on elsewhere, until it plays.
		s.cfg.InvalidatePlayer()
	}
	if created {
		s.persist(ctx, sess, true)
		s.cfg.InvalidatePlayer()
	}
	s.notifyWatchers(sess.id)
	if created || taken {
		return &snap, true
	}
	return nil, false
}

// queueCleared ends the session of a client that emptied its queue, where
// the report says it stood. Another connection's session is not its to
// end.
func (s *Service) queueCleared(ctx context.Context, endpointID string, link *ClientLink, rep SessionReport) {
	s.mu.Lock()
	sess := s.drivenByLocked(endpointID, link)
	if sess == nil {
		s.mu.Unlock()
		return
	}
	sess.q.Playing = false
	sess.q.Index = sess.q.nearest(rep.Index)
	sess.q.PositionMS = rep.PositionMS
	sess.q.PositionAt = s.cfg.Now()
	s.endLastReportedLocked(sess)
	s.mu.Unlock()
	// Ahead of the teardown's own write, as End does it.
	s.persist(ctx, sess, false)
	s.cfg.InvalidatePlayer()
}

// drivenByLocked is the mirror session on an endpoint that answers to this
// connection, or nil. The caller holds s.mu.
func (s *Service) drivenByLocked(endpointID string, link *ClientLink) *session {
	if held, ok := s.reg.link(endpointID); !ok || held != link {
		return nil
	}
	if sess := s.sessions[s.byEndpoint[endpointID]]; sess != nil && sess.authority == AuthorityMirror {
		return sess
	}
	return nil
}

// endLastReportedLocked ends a mirror session its client has said the last
// of. No stale report of it can follow, so the next one from its endpoint
// is a queue of its own and not one to refuse. The caller holds s.mu.
func (s *Service) endLastReportedLocked(sess *session) {
	s.endSessionLocked(sess, false)
	mark := s.recentEnds[sess.endpointID]
	mark.at = time.Time{}
	s.recentEnds[sess.endpointID] = mark
}

// reportTargetLocked finds the session a report applies to, nil for one
// it would create. keep is false for a report that is not applied, and
// answer is then the terminal frame it is owed: for a session the server
// just ended, or for a report without a queue that needs one, there being
// no session or another connection having put its own queue on it. The
// client sends its queue again by that. The caller holds s.mu.
func (s *Service) reportTargetLocked(endpointID string, link *ClientLink, rep SessionReport) (sess *session, answer *Session, keep bool) {
	queued := len(rep.ItemPids) > 0
	ended := func(id string) *Session {
		snap := s.endedAnswer(id, endpointID, link.UserID)
		return &snap
	}
	if id, ok := s.byEndpoint[endpointID]; ok {
		sess = s.sessions[id]
	}
	if sess != nil {
		// An endpoint id collision across users cannot happen (ids
		// derive from the device session), but stay fail-closed.
		if sess.ownerID != link.UserID {
			return nil, nil, false
		}
		if held, ok := s.reg.link(endpointID); ok && held != link && !queued {
			return nil, ended(sess.id), false
		}
		return sess, nil, true
	}
	if _, pending := s.pendingLoads[endpointID]; pending {
		// A routed load is installing this endpoint's session; the
		// racing first report is dropped rather than allowed to
		// mint a ghost id the client would then hold stale.
		return nil, nil, false
	}
	// A recently server-ended session on this endpoint answers
	// terminally instead of spawning a ghost from a stale report.
	mark, ok := s.recentEnds[endpointID]
	if ok && s.cfg.Now().Sub(mark.at) < reportGrace {
		return nil, ended(mark.sessionID), false
	}
	if queued {
		return nil, nil, true
	}
	// A creating report must carry the queue: a session without one is
	// unrenderable.
	if !ok {
		mark.sessionID = newSessionID() // nothing of this endpoint's to name
	}
	return nil, ended(mark.sessionID), false
}

// endedAnswer is the terminal frame that tells a client the session it
// reports under is not its own any more.
func (s *Service) endedAnswer(id, endpointID, userID string) Session {
	now := s.cfg.Now()
	return Session{ID: id, EndpointID: endpointID, OwnerUserID: userID, Authority: AuthorityMirror, Ended: true, UpdatedAt: now, PositionAt: now, Rate: 1}
}

// reportedEntries is a reported queue hydrated for display. A read that
// fails leaves the titles out, not the queue: its pids are what the
// client plays, and a transfer loads them, resolving each for the owner
// again. An item deleted since, or withheld, is left bare alone.
func (s *Service) reportedEntries(ctx context.Context, userID string, pids []string) []QueueEntry {
	entries, err := s.cfg.Resolver.Entries(ctx, userID, pids)
	if err == nil {
		return entries
	}
	if errors.Is(err, ErrNotFound) {
		if len(pids) == 1 {
			return []QueueEntry{{PID: pids[0]}}
		}
		// The refusal does not say which, so the queue is halved down to it.
		half := len(pids) / 2
		return append(s.reportedEntries(ctx, userID, pids[:half]), s.reportedEntries(ctx, userID, pids[half:])...)
	}
	s.cfg.Logger.Warn("reading a mirrored queue's titles", "err", err)
	bare := make([]QueueEntry, len(pids))
	for i, pid := range pids {
		bare[i] = QueueEntry{PID: pid}
	}
	return bare
}

// HandleWatch follows one session's live state for the connection and
// sends the watch's first frame: the session as the connection's user
// may read it, entries included. The watch state remembers the queue
// version that frame delivered, so later pushes omit an unchanged
// queue. An empty sessionID stops watching.
//
// found is false for an unknown or invisible session (the transport
// answers an error frame). sent is false when the first frame could not
// be queued, which leaves the connection unwatched (the transport closes
// it, as for any answer it cannot deliver).
func (s *Service) HandleWatch(link *ClientLink, sessionID string) (found, sent bool) {
	s.mu.Lock()
	// The previous watch ends here, and the new one gets no push before
	// its first frame.
	delete(s.watchers, link)
	if sessionID == "" {
		s.mu.Unlock()
		return true, true
	}
	sess, ok := s.sessions[sessionID]
	if !ok || !s.visibleSessionLocked(link.UserID, sess) {
		s.mu.Unlock()
		return false, true
	}
	read := s.snapshotLocked(sess)
	s.mu.Unlock()
	// What the receiver may see is a catalog read, so it is taken off the
	// lock. The watch registers afterwards, in the hold that sends the
	// first frame: pushes collect their watchers under the lock too, so
	// none can reach the link ahead of that frame.
	visible := s.entriesVisible(read, link.UserID)

	s.mu.Lock()
	sess, ok = s.sessions[sessionID]
	if !ok || !s.visibleSessionLocked(link.UserID, sess) {
		s.mu.Unlock()
		return false, true
	}
	snap := s.snapshotLocked(sess)
	first := snap
	// A queue replaced during the read is one the read does not cover:
	// the first frame carries the queue it does, and a push owed in this
	// hold follows with the current one, to this watcher alone.
	behind := visible != nil && snap.QueueVersion != read.QueueVersion
	if behind {
		first = read
	}
	if !link.Send(WireSessionFrame(onlyVisible(first, visible), link.UserID, true)) {
		s.mu.Unlock()
		return true, false
	}
	ws := &watchState{sessionID: sessionID, queueVersion: first.QueueVersion}
	s.watchers[link] = ws
	var catchUp []watchPush
	if behind {
		catchUp = []watchPush{ws.owe(link, snap)}
	}
	s.mu.Unlock()
	s.deliver(catchUp)
	return true, true
}

// OnDisconnect tears down a connection's registrations: its hold on its
// endpoint, its watch, and the mirror session it was driving, if the
// endpoint still answered to it.
func (s *Service) OnDisconnect(ctx context.Context, link *ClientLink) {
	endpointID := clientEndpointID(link.SessionID)
	s.mu.Lock()
	delete(s.watchers, link)
	if sess := s.drivenByLocked(endpointID, link); sess != nil {
		s.endLastReportedLocked(sess)
	}
	s.reg.UnregisterClient(link)
	s.mu.Unlock()
	if link.isRegistered() {
		s.cfg.InvalidatePlayer()
	}
}

// notifyWatchers pushes the session's current state to its watchers,
// including entries only when the queue changed since that watcher
// last saw it.
func (s *Service) notifyWatchers(sessionID string) {
	s.mu.Lock()
	sess, ok := s.sessions[sessionID]
	if !ok {
		s.mu.Unlock()
		return
	}
	snap := s.snapshotLocked(sess)
	var pushes []watchPush
	for link, ws := range s.watchers {
		if ws.sessionID == sessionID {
			pushes = append(pushes, ws.owe(link, snap))
		}
	}
	s.mu.Unlock()
	s.deliver(pushes)
}

// watchPush is one frame a watcher is owed: its place in the order they
// were owed, the state it carries, and whether the queue rides along.
type watchPush struct {
	link        *ClientLink
	ws          *watchState
	seq         uint64
	snap        Session
	withEntries bool
}

// owe numbers the next push the watcher is owed, which carries the queue
// until a frame with its version has been sent. The caller holds s.mu.
func (ws *watchState) owe(link *ClientLink, snap Session) watchPush {
	ws.owed++
	return watchPush{link: link, ws: ws, seq: ws.owed, snap: snap, withEntries: snap.QueueVersion != ws.queueVersion}
}

// deliver sends the pushes. One that needs no catalog read goes out at
// once; each of the others right after its own read, which is taken off
// the lock, so a slow read holds back only the reads behind it.
func (s *Service) deliver(pushes []watchPush) {
	if len(pushes) == 0 {
		return
	}
	var reads []watchPush
	s.mu.Lock()
	for _, p := range pushes {
		if p.withEntries && len(p.snap.Entries) > 0 && s.filtersEntries(p.snap, p.link.UserID) {
			reads = append(reads, p)
			continue
		}
		s.sendLocked(p, p.snap)
	}
	s.mu.Unlock()
	for _, p := range reads {
		view := s.receiverView(p.snap, p.link.UserID)
		s.mu.Lock()
		s.sendLocked(p, view)
		s.mu.Unlock()
	}
}

// sendLocked sends a push unless it is stale: its watch has ended or
// been replaced, or a push owed after it has gone out already. A frame
// the connection does not take is owed again by the next push, queue and
// all. The caller holds s.mu.
func (s *Service) sendLocked(p watchPush, view Session) {
	ws := p.ws
	if s.watchers[p.link] != ws || p.seq <= ws.sent {
		return
	}
	if !p.link.Send(WireSessionFrame(view, p.link.UserID, p.withEntries)) {
		return
	}
	ws.sent = p.seq
	if p.withEntries {
		ws.queueVersion = p.snap.QueueVersion
	}
}

// notifyEnded pushes a terminal frame to the ended session's watchers
// and unwatches them. It goes out under the lock, as every watch frame
// does.
func (s *Service) notifyEnded(snap Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for link, ws := range s.watchers {
		if ws.sessionID == snap.ID {
			delete(s.watchers, link)
			link.Send(WireSessionFrame(snap, link.UserID, false))
		}
	}
}

// pushPlayingToWatchers refreshes every watched, playing session about
// once per second, leaving the queue out for a watcher already sent it.
func (s *Service) pushPlayingToWatchers() {
	s.mu.Lock()
	var pushes []watchPush
	for link, ws := range s.watchers {
		if sess, ok := s.sessions[ws.sessionID]; ok && sess.q.Playing {
			pushes = append(pushes, ws.owe(link, s.snapshotLocked(sess)))
		}
	}
	s.mu.Unlock()
	s.deliver(pushes)
}

// checkpointPlaying persists every playing session, and writes the
// positions of the ones the server drives through to per-user playback
// state.
//
// The two halves have different scopes on purpose. Progress accounting
// stays remote-only, as it always has: a mirror session's position
// arrives in reports the playing client sends, and the server counting
// it as well would count it twice. The checkpoint covers both, because
// a session only ever ends gracefully through endSessionLocked, and
// nothing writes a mirror session's row between queue changes - so a
// crash or restart mid-album used to leave its history entry at
// whatever the last queue change said, which is usually the first
// track at zero.
//
// No position is written for an entry whose place has not been read yet,
// or while the session is moving and its index is not settled.
func (s *Service) checkpointPlaying(ctx context.Context) {
	s.mu.Lock()
	type cp struct {
		sess    *session
		pid     string
		pos     int64
		takenUp time.Time
	}
	var cps []cp
	for _, sess := range s.sessions {
		if !sess.q.Playing {
			sess.settle()
			continue
		}
		c := cp{sess: sess}
		if sess.authority == AuthorityRemote && sess.moving == 0 && sess.entry != nil {
			c.pid = sess.q.currentPID()
			c.pos = sess.q.extrapolate(sess.q.heardUntil(s.cfg.Now()))
			c.takenUp = sess.entry.takenUp
		}
		cps = append(cps, c)
	}
	s.mu.Unlock()
	for _, c := range cps {
		if c.pid != "" {
			s.cfg.Sink.Progress(c.sess.ownerID, c.pid, c.pos, c.takenUp)
		}
		s.persist(ctx, c.sess, true)
	}
}

// checkpointRemote writes one remote session's position through
// immediately (pause, stop, a listener's seek).
func (s *Service) checkpointRemote(ctx context.Context, sess *session) {
	s.mu.Lock()
	remote := sess.authority == AuthorityRemote
	kept := sess.keepLocked()
	s.mu.Unlock()
	if !remote {
		return
	}
	s.checkpoint(ctx, sess.ownerID, kept)
	s.persist(ctx, sess, true)
}

// onDriverEvent folds a driver observation into the session.
func (s *Service) onDriverEvent(sessionID string, gen int, ev DriverEvent) {
	ctx := context.Background()
	s.mu.Lock()
	sess, ok := s.sessions[sessionID]
	if !ok || s.driverGen[sessionID] != gen {
		s.mu.Unlock()
		return
	}
	if ev.Fatal {
		s.cfg.Logger.Warn("endpoint died mid-session", "session", sessionID, "err", ev.Err)
		s.endSessionLocked(sess, false)
		s.mu.Unlock()
		s.cfg.InvalidatePlayer()
		return
	}
	lc, counts := sess.driver.(LoadCounter)
	if sess.moving > 0 || counts && ev.Load < lc.CurrentLoad() {
		// The next report comes within seconds, and the volume a renderer
		// reports only as it changes.
		if ev.Volume != nil {
			sess.q.Volume = ev.Volume
		}
		s.mu.Unlock()
		return
	}

	now := ev.At
	if now.IsZero() {
		now = s.cfg.Now()
	}
	// The driver reports where it is in what it was handed, which is
	// one stream for a timeline and one item per slot otherwise; both
	// map back to a queue entry and a position on that entry's own
	// timeline, so a book's parts read as one book.
	//
	// The default carries on from where the session was rather than
	// adopting the report: an observation the load's mapping cannot
	// explain is in units this session does not know - a part-relative
	// position where the table is gone, an index into a render the
	// queue has since replaced - and publishing it moves a listener's
	// place in a book by hours.
	stood, durationMS := sess.q.extrapolate(now), sess.q.currentDurationMS()
	index, posMS := sess.q.Index, stood
	early := false
	switch {
	case sess.timeline != nil && ev.Unplaced:
		// One stream has nothing but its position to say which entry plays.
	case sess.timeline != nil:
		index, posMS = timelineLocate(sess.timeline, ev.PositionMS)
	case ev.Index >= 0 && ev.Index < len(sess.slots):
		sess.mediaIndex = ev.Index
		index, posMS = locate(sess.slots, ev.Index, ev.PositionMS)
		if sess.slots[ev.Index].Trimmed && index < len(sess.q.Entries) {
			// A trimmed track's whole file plays on past the track's ends.
			early = posMS < 0
			posMS = min(max(posMS, 0), sess.q.Entries[index].DurationMS)
		}
	case len(sess.slots) == 0 && ev.Index >= 0 && ev.Index < len(sess.q.Entries):
		// No table, which means a reload failed and the device is
		// playing something this session can no longer describe. One
		// item per entry is what it was before books could split, and
		// reading it that way keeps a queue of whole tracks tracking
		// until a load lands.
		index, posMS = ev.Index, ev.PositionMS
	}
	// Bounded against the queue as it is now, not as the render saw it.
	if index < 0 || index >= len(sess.q.Entries) {
		index, posMS = sess.q.Index, stood
	}
	// A device that was paused and then says its load ran out gave the
	// load up, and one that says so again has said it before.
	finished := ev.Finished && sess.q.Playing
	idle := ev.Idle || ev.Finished
	if idle {
		// It has no position. Out of things to play it may still name the
		// end it came to, which counts where that is further.
		if finished && index == sess.q.Index {
			posMS = max(posMS, stood)
		} else {
			posMS = stood
		}
		index = sess.q.Index
	}
	if !sess.q.Playing && !ev.Playing && index == sess.q.Index && max(posMS-stood, stood-posMS) < listenSlackMS {
		// Paused, the session stands where the pause put it: the device
		// says the same place in whole seconds, and is not moving it.
		posMS = stood
	}

	// Play on the stopped device's own remote starts its file from the
	// top. An entry that ended starts over by it. Otherwise, where the
	// device says the file is this load's, the session carries on at its
	// place instead.
	replayed := false
	if !idle && index == sess.q.Index {
		switch e := sess.entry; {
		case ev.Playing && e != nil && e.ended:
			e.takenUp, e.ended = s.cfg.Now(), false
		case sess.idle && ev.Playing && ev.Own && stood-posMS >= listenSlackMS:
			replayed = true
			posMS = stood
		case ev.Unplaced:
			posMS = stood
		}
	}

	// Entry indices, so stepping from one part of a book to the next is
	// not a track change: no listen flushed, no checkpoint, and the
	// listen accumulator's delta across the seam is the ordinary
	// forward motion it looks like.
	indexChanged := index != sess.q.Index
	turned := sess.q.Playing != ev.Playing

	var left *departure
	switch {
	case indexChanged:
		ended := reachedEnd(stood, durationMS, entryEndSlackMS)
		if ended {
			stood = durationMS
		}
		left = s.departLocked(sess, stood, ended, now)
		sess.entry = nil
	case finished:
		if reachedEnd(posMS, durationMS, loadEndSlackMS) {
			posMS = durationMS
		}
		s.hearLocked(sess, posMS, now)
	default:
		s.hearLocked(sess, posMS, now)
	}

	sess.q.Index = index
	sess.q.PositionMS = posMS
	sess.q.PositionAt = now
	sess.idle = idle
	if finished {
		// Whether it stops is onLoadFinished's to say: a repeat plays on.
		turned = false
	} else {
		sess.q.Playing = ev.Playing
	}
	if ev.Volume != nil {
		sess.q.Volume = ev.Volume
	}
	if pid := sess.q.currentPID(); pid != "" && ev.Playing && s.listen[sessionID] == nil {
		s.listen[sessionID] = newListenTrack(pid, posMS, now)
	}
	sess.updatedAt = s.cfg.Now()

	owner, pid := sess.ownerID, sess.q.currentPID()
	driver, tm := sess.driver, sess.timeline
	var kept *keep
	var takenUp time.Time
	switch {
	case finished || sess.entry == nil:
	case turned && !ev.Playing:
		kept = sess.keepLocked()
	case ev.Playing:
		takenUp = sess.entry.takenUp
	}
	s.mu.Unlock()

	if turned {
		s.cfg.InvalidatePlayer()
	}
	switch {
	case finished:
		s.onLoadFinished(ctx, sess)
		return
	case indexChanged:
		// Nothing is written for the entry it moved onto: the place it
		// has is where it carries on, and what leaving it soon puts back.
		s.settleDeparture(ctx, left)
		s.carryOn(ctx, sess, pid, early)
	case replayed:
		if err := s.remoteSeek(ctx, sess, driver, tm, posMS, false); err != nil {
			s.cfg.Logger.Warn("carrying on at the session's place", "pid", pid, "err", err)
		}
	case !takenUp.IsZero():
		s.cfg.Sink.Progress(owner, pid, posMS, takenUp)
	default:
		s.checkpoint(ctx, owner, kept)
	}
	s.notifyWatchers(sessionID)
}

// onLoadFinished applies repeat policy when the whole load ran out: the
// queue or the one entry plays again, or the queue goes on where only that
// entry was loaded and it is to repeat no more. Whatever a session moves
// onto carries on at its own place. A failed reload falls through to the
// stopped shape: the physical output is silent, and the session must say so.
func (s *Service) onLoadFinished(ctx context.Context, sess *session) {
	s.entryRanOut(ctx, sess)
	s.mu.Lock()
	repeat, ran, version, entries := sess.q.Repeat, sess.q.Index, sess.q.QueueVersion, sess.q.Entries
	index, plays := ran, ran < len(entries)
	switch {
	case repeat == "one":
	case ran == sess.loadEnd() && ran+1 < len(entries):
		index = ran + 1
	case repeat == "all":
		index = 0
	default:
		plays = false
	}
	if plays {
		sess.moving++
	}
	s.mu.Unlock()
	if !plays {
		s.settleFinished(ctx, sess)
		return
	}
	var entry *entryPlace
	var startMS int64
	index, err := startPlayable(index, func(index int) error {
		entry, startMS = s.placeOf(ctx, sess.ownerID, entries[index].PID), 0
		if index != ran {
			startMS = entry.hadMS
		}
		return s.reloadRemote(ctx, sess, entries, index, startMS, true)
	}, func(no entryRefused) int {
		if repeat == "one" {
			return -1 // another entry is not what repeats
		}
		return no.next(repeat)
	})
	s.updateSession(sess, func() {
		sess.moving--
		if err != nil || !sess.on(ran, version) {
			return
		}
		sess.entry = entry
		entry.takenUp = s.cfg.Now()
		s.landLocked(sess, index, startMS, true)
	})
	if err != nil {
		s.cfg.Logger.Warn("reloading a queue to play on", "repeat", repeat, "err", err)
		s.settleFinished(ctx, sess)
		return
	}
	s.notifyWatchers(sess.id)
}

// settleFinished parks a session whose load ran out (or whose repeat
// reload failed): stopped, kept, watchers told. The entry it stopped on
// is settled already (entryRanOut).
func (s *Service) settleFinished(ctx context.Context, sess *session) {
	s.updateSession(sess, func() {
		sess.q.Playing = false
	})
	s.persist(ctx, sess, true)
	s.notifyWatchers(sess.id)
}

// EndpointOnline is called by discovery when a device (re)appears.
func (s *Service) EndpointOnline(ctx context.Context, kind, deviceKey, name, address string, volumeControl, rateControl bool, dial DialFunc) (Endpoint, error) {
	ep, err := s.reg.UpsertDevice(ctx, kind, deviceKey, name, address, volumeControl, rateControl, dial)
	if err != nil {
		return Endpoint{}, err
	}
	s.cfg.InvalidatePlayer()
	return ep, nil
}

// EndpointOffline is called by discovery when a device stops
// answering. Any active session on it ends.
func (s *Service) EndpointOffline(ctx context.Context, endpointID string) {
	s.reg.MarkDeviceOffline(endpointID)
	s.mu.Lock()
	if id, ok := s.byEndpoint[endpointID]; ok {
		if sess, ok := s.sessions[id]; ok {
			s.endSessionLocked(sess, false)
		}
	}
	s.mu.Unlock()
	s.cfg.InvalidatePlayer()
}

// RouteDeadline exposes the routing deadline for transports and tests.
func RouteDeadline() time.Duration { return routeDeadline }
