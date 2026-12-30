package connect

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// MediaResolver turns queue pids into playable media for endpoints.
// Implementations enforce the user's library visibility on every call.
type MediaResolver interface {
	// Entries hydrates queue entries for the pids, in order. An
	// invisible or unknown pid fails the whole call with ErrNotFound
	// (a queue is one decision, never a partial load).
	Entries(ctx context.Context, userID string, pids []string) ([]QueueEntry, error)
	// StreamItems builds device-fetchable media items against the
	// given base URL, minting tokens that live at least ttl. target
	// describes the endpoint the items are for: its kind picks the
	// format floor, and the media types it declared narrow that floor
	// upward where the engine can meet them.
	StreamItems(ctx context.Context, userID string, entries []QueueEntry, target EndpointTarget, base string, ttl time.Duration) ([]MediaItem, error)
	// Timeline renders the whole queue as one gapless stream when the
	// streaming engine supports it and every entry is eligible. A nil
	// result without error means "not available; use StreamItems".
	// The stream is to be started at positionMS into entry index, and may
	// begin at that entry (TimelineMedia.First) rather than have the one
	// before it heard there.
	//
	// How the render sounds - crossfade, leveling - is the resolver's to
	// look up from the session owner's preferences, deliberately not a
	// parameter here. This package re-renders a session on every queue
	// edit, shuffle, and repeat reload, and those arrive over the
	// control socket with nobody's preferences attached; a parameter
	// would be passed correctly on the first load and as a zero on every
	// reload after it, which is a queue that changes how it sounds
	// halfway through.
	Timeline(ctx context.Context, userID string, entries []QueueEntry, index int, positionMS int64, base string) (*TimelineMedia, error)
}

// ProgressSink is the write-through to per-user playback state. Only
// remote sessions write through it: a mirror session's owning client
// checkpoints itself over REST, and double-writing would fight it.
//
// A position carries when its session took the item up: as the entry
// became current, or the listener's last seek on it. An item finished
// since then was finished somewhere else, and the sink writes nothing
// over that.
type ProgressSink interface {
	Progress(userID, pid string, positionMS int64, takenUp time.Time)
	Checkpoint(ctx context.Context, userID, pid string, positionMS int64, takenUp time.Time)
	SetQueue(ctx context.Context, userID string, pids []string)
	Listen(ctx context.Context, userID, pid string, msPlayed int64, startedAt time.Time)
	// Left keeps the place of an entry a session moved off: a skip, the
	// device moving on, a replaced queue, a queue that ran out. A pause,
	// a stop, the session's end and a transfer checkpoint in place.
	Left(ctx context.Context, userID string, e LeftEntry)
	// Place answers where an entry the session moves onto starts: the
	// listener's place on it, zero for one that keeps none.
	Place(ctx context.Context, userID, pid string) int64
}

// Bases are the URL prefixes endpoints fetch media from, in the order
// sessions try them per endpoint kind.
type Bases struct {
	// Public is the configured externally reachable base (may be
	// HTTPS; cast devices need a publicly trusted certificate for it).
	Public string
	// LAN is the auto-detected plain-HTTP LAN base; the zero-TLS cast
	// path and the DLNA default.
	LAN string
	// Loopback serves the jukebox on the server's own interface.
	Loopback string
}

// forKind returns the candidate bases for an endpoint kind, first
// preference first.
func (b Bases) forKind(kind string) []string {
	var out []string
	add := func(s string) {
		if s == "" {
			return
		}
		if slices.Contains(out, s) {
			return
		}
		out = append(out, s)
	}
	switch kind {
	case KindDLNA:
		// Most renderers speak no TLS at all: plain HTTP always.
		add(b.LAN)
		add(b.Loopback)
	case KindJukebox:
		add(b.Loopback)
		add(b.LAN)
	default:
		add(b.Public)
		add(b.LAN)
	}
	return out
}

// Config wires the service.
type Config struct {
	Store    *db.DB
	Group    *supervise.Group
	Resolver MediaResolver
	Sink     ProgressSink
	Bases    Bases
	// InvalidatePlayer fans a player-topic invalidation out to every
	// connected client: a session or an endpoint came or went, or a
	// session the server drives started or stopped playing.
	InvalidatePlayer func()
	// SharedOutputsAllowed gates control of shared device endpoints
	// (cast targets, DLNA renderers, the jukebox) per user; nil allows
	// everyone. A caller's own client endpoints are never gated.
	SharedOutputsAllowed func(userID string) bool
	// EntriesVisible answers which of a queue's pids a user may see. A
	// session's owner reads its whole queue; anyone else watching it on
	// a shared endpoint reads every other entry as an empty slot (see
	// receiverView). Nil shows every receiver every entry.
	EntriesVisible func(userID string, pids []string) map[string]bool
	Logger         logger
	Now            func() time.Time
}

type logger interface {
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
}

type nopLogger struct{}

func (nopLogger) Info(string, ...any) {}
func (nopLogger) Warn(string, ...any) {}

// Timings. The routing deadline bounds a routed command waiting on a
// client; the report grace keeps a just-ended session's stale reports
// from spawning a ghost; checkpoints bound how stale a crash-recovered
// row can be.
const (
	routeDeadline      = 10 * time.Second
	reportGrace        = 3 * time.Second
	checkpointInterval = 5 * time.Second
	watcherTick        = time.Second
	sessionKeepPerKind = 5 // of music, and of the rest
	maxQueueItems      = 500
)

// Service is the connect core: registry + sessions + command routing.
type Service struct {
	cfg Config
	reg *Registry
	// releaseOnce starts the release worker once, however often the
	// group restarts Run.
	releaseOnce sync.Once

	// saving is held from reading a session to writing its row, so rows
	// land in the order they were read: the database's pool picks among
	// its waiters at random. Taken before mu, never under it.
	saving sync.Mutex

	mu         sync.Mutex
	sessions   map[string]*session
	byEndpoint map[string]string // endpoint id -> active session id
	watchers   map[*ClientLink]*watchState
	routes     map[string]*route  // routed endpoint-cmd id -> waiter
	recentEnds map[string]endMark // endpoint id -> last server-ended session
	// pendingLoads marks endpoints with a routed load in flight whose
	// session is not installed yet; reports for them are dropped (the
	// client re-reports within seconds) instead of creating ghosts.
	pendingLoads map[string]string // endpoint id -> session id
	// probing marks endpoints a device probe is driving. A probe loads
	// media, which replaces whatever the device has, so it holds the
	// endpoint for its run: a queue started onto it midway would be
	// loaded over by the next base and silenced when the probe tidied
	// up, while the session went on reporting that it was playing.
	probing   map[string]bool
	driverGen map[string]int // session id -> driver generation
	listen    map[string]*listenTrack
	routeSeq  uint64
	// driving counts the session starts and transfers in flight
	// (beginDriving), which release waits out on drained; stopped
	// refuses new ones once it has begun.
	driving int
	drained *sync.Cond
	stopped bool
}

// watchState tracks one connection's watch. Its pushes are numbered as
// they are owed and go out only in that order, a stale one dropped, and
// the queue rides along until a frame carrying its version has gone out.
type watchState struct {
	sessionID string
	// owed numbers the pushes owed this watch; sent is the number of the
	// newest one that went out.
	owed, sent uint64
	// queueVersion is the version of the last queue the watcher was sent.
	queueVersion int64
}

type route struct {
	done chan routeResult
}

type routeResult struct {
	ok      bool
	code    string
	message string
}

type endMark struct {
	sessionID string
	at        time.Time
	// key names the queue it ended on, with where that stood and when it
	// was last heard out elsewhere, for the client that comes back with it.
	// Empty for one that moved to another endpoint.
	key        string
	still      stillness
	heardOutAt time.Time
}

// New builds the service and boots crash recovery (active rows from a
// previous process flip inactive; their state stays as history).
func New(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.Logger == nil {
		cfg.Logger = nopLogger{}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.InvalidatePlayer == nil {
		cfg.InvalidatePlayer = func() {}
	}
	if err := cfg.Store.DeactivatePlaybackSessions(ctx); err != nil {
		return nil, err
	}
	reg := NewRegistry(cfg.Store, cfg.Now)
	if err := reg.RestorePersisted(ctx); err != nil {
		return nil, err
	}
	s := &Service{
		cfg:          cfg,
		reg:          reg,
		sessions:     make(map[string]*session),
		byEndpoint:   make(map[string]string),
		watchers:     make(map[*ClientLink]*watchState),
		routes:       make(map[string]*route),
		recentEnds:   make(map[string]endMark),
		pendingLoads: make(map[string]string),
		probing:      make(map[string]bool),
		driverGen:    make(map[string]int),
		listen:       make(map[string]*listenTrack),
	}
	s.drained = sync.NewCond(&s.mu)
	return s, nil
}

// Registry exposes the endpoint registry for discovery packages.
func (s *Service) Registry() *Registry { return s.reg }

// Run is the service's supervised housekeeping loop: watcher pushes
// and periodic checkpoints for playing sessions, and session-history
// pruning. Returns nil on context cancel. The context's end also
// releases every device the service drives, from a worker of its own:
// a Run waiting out a restart when the context ends would never get
// to it.
func (s *Service) Run(ctx context.Context) error {
	s.releaseOnce.Do(func() {
		started := s.cfg.Group.GoOnce(ctx, "connect-release", func(ctx context.Context) error {
			<-ctx.Done()
			s.release()
			return nil
		})
		// The group starts no worker under a context already ended, so
		// a shutdown that beat this line is released here.
		if !started {
			s.release()
		}
	})
	tick := time.NewTicker(watcherTick)
	defer tick.Stop()
	lastCheckpoint := s.cfg.Now()
	lastPrune := s.cfg.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			now := s.cfg.Now()
			s.pushPlayingToWatchers()
			if now.Sub(lastCheckpoint) >= checkpointInterval {
				lastCheckpoint = now
				s.checkpointPlaying(ctx)
			}
			if now.Sub(lastPrune) >= time.Hour {
				lastPrune = now
				if err := s.cfg.Store.PrunePlaybackSessions(ctx, sessionKeepPerKind); err != nil {
					s.cfg.Logger.Warn("pruning playback sessions", "err", err)
				}
			}
		}
	}
}

// release ends every device session the way the device going offline
// would: a driver's workers run under the group a shutdown waits out,
// and a device that stays connected never ends them itself. Session
// starts and transfers in flight finish first - halfway through, a
// transfer's source would be let go unstopped, playing beside its
// target - and later ones are refused.
func (s *Service) release() {
	s.mu.Lock()
	s.stopped = true
	for s.driving > 0 {
		s.drained.Wait()
	}
	for _, sess := range s.sessions {
		if sess.driver != nil {
			s.endSessionLocked(sess, false)
		}
	}
	s.mu.Unlock()
	s.cfg.InvalidatePlayer()
}

// beginDriving registers a session start or transfer, which can hand a
// session a device, for release to wait out; endDriving ends it.
func (s *Service) beginDriving() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return fmt.Errorf("%w: the server is shutting down", ErrEndpointOffline)
	}
	s.driving++
	return nil
}

func (s *Service) endDriving() {
	s.mu.Lock()
	s.driving--
	if s.driving == 0 {
		s.drained.Broadcast()
	}
	s.mu.Unlock()
}

// sharedAllowed consults the shared-outputs permission gate.
func (s *Service) sharedAllowed(userID string) bool {
	if s.cfg.SharedOutputsAllowed == nil {
		return true
	}
	return s.cfg.SharedOutputsAllowed(userID)
}

func newSessionID() string {
	return "ps-" + ulid.MustNew(ulid.Timestamp(time.Now()), rand.Reader).String()
}

// visibleSession reports whether the user may see (and so control) the
// session: their own always, others' exactly on shared endpoints.
func (s *Service) visibleSessionLocked(userID string, sess *session) bool {
	if sess.ownerID == userID {
		return true
	}
	ep, ok := s.reg.Lookup(userID, sess.endpointID)
	return ok && ep.Shared
}

// receiverView is a snapshot as one receiver may read it: on a session
// somebody else owns, an entry for an item the receiver cannot see keeps
// its slot, so the index still lines up, and loses all that names it.
// It reads the catalog, so never under s.mu.
func (s *Service) receiverView(snap Session, userID string) Session {
	return onlyVisible(snap, s.entriesVisible(snap, userID))
}

// filtersEntries reports whether userID's view of snap withholds what it
// may not see: a session somebody else owns, with a check configured.
func (s *Service) filtersEntries(snap Session, userID string) bool {
	return snap.OwnerUserID != userID && s.cfg.EntriesVisible != nil
}

// entriesVisible answers which of snap's entries userID may read, or nil
// when it reads them all (filtersEntries is false). It reads the
// catalog, so never under s.mu.
func (s *Service) entriesVisible(snap Session, userID string) map[string]bool {
	if !s.filtersEntries(snap, userID) {
		return nil
	}
	if len(snap.Entries) == 0 {
		return map[string]bool{}
	}
	pids := make([]string, len(snap.Entries))
	for i, e := range snap.Entries {
		pids[i] = e.PID
	}
	if visible := s.cfg.EntriesVisible(userID, pids); visible != nil {
		return visible
	}
	// No answer withholds every entry; nil would show them all.
	return map[string]bool{}
}

// onlyVisible empties the slot of every entry visible does not name; a
// nil visible keeps them all.
func onlyVisible(snap Session, visible map[string]bool) Session {
	if visible == nil || len(snap.Entries) == 0 {
		return snap
	}
	// A copy: the snapshot shares its entries with the live session.
	entries := make([]QueueEntry, len(snap.Entries))
	for i, e := range snap.Entries {
		if visible[e.PID] {
			entries[i] = e
		}
	}
	snap.Entries = entries
	return snap
}

// snapshotLocked builds a public snapshot with the position
// extrapolated to now.
func (s *Service) snapshotLocked(sess *session) Session {
	now := s.cfg.Now()
	endpointName := ""
	if ep, ok := s.reg.Lookup(sess.ownerID, sess.endpointID); ok {
		endpointName = ep.Name
	}
	return Session{
		ID:           sess.id,
		EndpointID:   sess.endpointID,
		EndpointName: endpointName,
		OwnerUserID:  sess.ownerID,
		OwnerName:    sess.ownerName,
		Authority:    sess.authority,
		Playing:      sess.q.Playing,
		Index:        sess.q.Index,
		PositionMS:   sess.q.extrapolate(now),
		PositionAt:   now,
		Rate:         sess.q.Rate,
		Volume:       sess.q.Volume,
		Repeat:       sess.q.Repeat,
		Shuffle:      sess.q.Shuffle,
		QueueVersion: sess.q.QueueVersion,
		Entries:      sess.q.Entries,
		Ended:        sess.ended,
		UpdatedAt:    sess.updatedAt,
	}
}

// Endpoints lists the endpoints visible to the user, with active
// session ids attached.
func (s *Service) Endpoints(userID string) []Endpoint {
	return s.reg.Visible(userID)
}

// ActiveSessionID returns the visible active session on an endpoint.
func (s *Service) ActiveSessionID(userID, endpointID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byEndpoint[endpointID]
	if !ok {
		return ""
	}
	sess, ok := s.sessions[id]
	if !ok || !s.visibleSessionLocked(userID, sess) {
		return ""
	}
	return id
}

// Sessions lists the sessions visible to the user, most recent
// activity first, each as the user may read it (receiverView).
func (s *Service) Sessions(userID string) []Session {
	s.mu.Lock()
	var out []Session
	for _, sess := range s.sessions {
		if s.visibleSessionLocked(userID, sess) {
			out = append(out, s.snapshotLocked(sess))
		}
	}
	s.mu.Unlock()
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].UpdatedAt.After(out[j-1].UpdatedAt); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	for i := range out {
		out[i] = s.receiverView(out[i], userID)
	}
	return out
}

// SessionHistory reads back the caller's stopped queues, newest first, as
// the state each stopped in: those of ended sessions, and those of live
// ones paused on any endpoint but that of the device session asking, which
// is empty for a caller that is no device.
//
// Each queue appears once, as it last stood, and not at all while one of
// the caller's sessions plays it or the asking device holds it. The newest
// few that stand on music and the newest few others are answered.
//
// Scoped by user id alone: the shared-endpoint visibility that lets
// housemates see each other's live sessions has no counterpart here,
// and reusing it would hand someone else's finished queue to whoever
// happens to be near the speaker.
func (s *Service) SessionHistory(ctx context.Context, userID, deviceSession string) ([]EndedSession, error) {
	asking := ""
	if deviceSession != "" {
		asking = clientEndpointID(deviceSession)
	}
	type stopped struct {
		EndedSession
		key   string
		music bool
	}
	var all []stopped
	var held []string
	s.mu.Lock()
	for _, sess := range s.sessions {
		if sess.ownerID != userID {
			continue
		}
		key := queueKey(sess.q.Source, sess.q.Entries)
		if sess.q.Playing || sess.endpointID == asking {
			held = append(held, key)
			continue
		}
		if sess.behind() {
			continue
		}
		all = append(all, stopped{EndedSession{
			ID:         sess.id,
			EndpointID: sess.endpointID,
			Authority:  sess.authority,
			Index:      sess.q.Index,
			PositionMS: sess.q.PositionMS,
			PositionAt: sess.still.since,
			Rate:       sess.q.Rate,
			Repeat:     sess.q.Repeat,
			Shuffle:    sess.q.Shuffle,
			Entries:    sess.q.Entries,
			Source:     sess.q.Source,
		}, key, sess.q.onMusic()})
	}
	s.mu.Unlock()
	rows, err := s.cfg.Store.EndedPlaybackSessions(ctx, userID, held, sessionKeepPerKind)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		var ps persistedState
		if err := json.Unmarshal([]byte(row.State), &ps); err != nil {
			// One undecodable checkpoint is one lost resume, not a
			// reason to answer nothing for the other four.
			s.cfg.Logger.Warn("decoding ended playback session", "session", row.ID, "err", err)
			continue
		}
		e := EndedSession{
			ID:         row.ID,
			EndpointID: row.EndpointID,
			Authority:  row.Authority,
			Index:      ps.Index,
			PositionMS: ps.PositionMS,
			// persist stamps a row that is not playing with when its
			// position was reached. persistedState carries no timestamp
			// of its own.
			PositionAt: time.Unix(0, row.UpdatedAtNS),
			Rate:       ps.Rate,
			Repeat:     ps.Repeat,
			Shuffle:    ps.Shuffle,
			Source:     ps.Source,
		}
		for _, pe := range ps.Entries {
			e.Entries = append(e.Entries, QueueEntry(pe))
		}
		all = append(all, stopped{e, row.SourceKey, row.Music})
	}
	slices.SortStableFunc(all, func(a, b stopped) int { return b.PositionAt.Compare(a.PositionAt) })
	out := []EndedSession{}
	seen := map[string]bool{}
	kept := map[bool]int{}
	for _, key := range held {
		seen[key] = true
	}
	for _, e := range all {
		if seen[e.key] || kept[e.music] == sessionKeepPerKind {
			continue
		}
		seen[e.key] = true
		kept[e.music]++
		if e.Rate <= 0 {
			e.Rate = 1
		}
		// The endpoint may be long gone - a client endpoint goes with
		// its connection - so the name is absent rather than an error.
		if ep, ok := s.reg.Lookup(userID, e.EndpointID); ok {
			e.EndpointName = ep.Name
		}
		out = append(out, e.EndedSession)
	}
	return out, nil
}

// Session returns one visible session as the user may read it.
func (s *Service) Session(userID, sessionID string) (Session, error) {
	s.mu.Lock()
	sess, ok := s.sessions[sessionID]
	if !ok || !s.visibleSessionLocked(userID, sess) {
		s.mu.Unlock()
		return Session{}, ErrNotFound
	}
	snap := s.snapshotLocked(sess)
	s.mu.Unlock()
	return s.receiverView(snap, userID), nil
}

// The rate range the contract states, shared by the create path and
// the routed set-rate so the two cannot drift.
const (
	minRate = 0.25
	maxRate = 5
)

// SessionRequest is what starting a session asks for, beyond who is
// asking for it.
//
// A struct rather than a dozen positional arguments: the modes a
// handoff carries (rate, repeat, shuffle) are all optional, all the
// same shape, and reading `false, 1, "", ""` at a call site says
// nothing about which is which.
type SessionRequest struct {
	EndpointID string
	PIDs       []string
	Index      int
	PositionMS int64
	Play       bool

	// Rate to start at. Nil is the ordinary 1.0; an explicit value is
	// held to the contract's range rather than quietly corrected, which
	// is why this is a pointer and not a zero-means-default double.
	Rate *float64

	// Repeat mode to start in; empty means "off".
	Repeat  string
	Shuffle bool

	// Source is what the queue was built from, nil for one put together
	// by hand.
	Source *QueueSource

	// HandoffFrom names a client endpoint of the caller's whose
	// session this create replaces.
	//
	// The ordinary handoff is a transfer, which needs the mirror
	// session's id. A client that never learned one - bus down, first
	// report unanswered, server restarted - creates the session here
	// and names itself, so the server can end the session it holds for
	// that endpoint even though nobody can name it.
	HandoffFrom string
}

// CreateSession loads a queue onto an endpoint and starts a session
// there ("play on the kitchen speaker").
func (s *Service) CreateSession(ctx context.Context, userID, userName string, req SessionRequest) (Session, error) {
	pids := req.PIDs
	if len(pids) == 0 || len(pids) > maxQueueItems {
		return Session{}, InvalidError{Msg: fmt.Sprintf("queue must hold 1 to %d items", maxQueueItems)}
	}
	if req.Index < 0 || req.Index >= len(pids) {
		return Session{}, InvalidError{Msg: "index is outside the queue"}
	}
	if req.PositionMS < 0 {
		return Session{}, InvalidError{Msg: "positionMs must not be negative"}
	}
	rate := 1.0
	if req.Rate != nil {
		rate = *req.Rate
	}
	if rate < minRate || rate > maxRate {
		return Session{}, InvalidError{Msg: "rate must be between 0.25 and 5"}
	}
	repeat := req.Repeat
	if repeat == "" {
		repeat = "off"
	}
	switch repeat {
	case "off", "all", "one":
	default:
		return Session{}, InvalidError{Msg: "repeat must be off, all, or one"}
	}
	ep, ok := s.reg.Lookup(userID, req.EndpointID)
	if !ok {
		return Session{}, ErrNotFound
	}
	if ep.Shared && !s.sharedAllowed(userID) {
		return Session{}, ErrForbidden
	}
	// Checked before anything is loaded: naming somebody else's device
	// as the source would end their playback from here. A client
	// endpoint is one connection of one person's, which is what makes
	// it safe to silence; a shared speaker is a room, and the caller
	// saying "I am handing this over" is not a claim on it.
	//
	// A source that resolves to nothing is not a refusal. The field
	// exists for the client that could not transfer because its command
	// bus was down - and a bus that is down is a connection the server
	// has already dropped, which unregisters the endpoint and ends its
	// session. There is then nothing to end, which is the request
	// satisfied; answering `not-found` would refuse to start the music
	// in the room over a precondition that already holds.
	handoffSource := ""
	if req.HandoffFrom != "" {
		if src, ok := s.reg.Lookup(userID, req.HandoffFrom); ok {
			if src.Kind != KindClient || src.Shared {
				return Session{}, ErrForbidden
			}
			handoffSource = req.HandoffFrom
		}
	}
	// Recorded only where the target can actually play at it. The
	// published position is extrapolated with this rate, so a 1.5x book
	// handed to a renderer that plays everything at 1.0 would run every
	// watcher's scrubber half again too fast and "finish" the entry a
	// third early. A routed set-rate refuses outright here, which is
	// right for a direct instruction and wrong for a handoff: the queue
	// should still start in the room.
	if !ep.RateControl {
		rate = 1
	}
	entries, err := s.cfg.Resolver.Entries(ctx, userID, pids)
	if err != nil {
		return Session{}, err
	}

	sess := &session{
		id:         newSessionID(),
		ownerID:    userID,
		ownerName:  userName,
		endpointID: req.EndpointID,
		authority:  AuthorityRemote,
		q: queueState{
			Entries:      entries,
			Index:        req.Index,
			PositionMS:   req.PositionMS,
			PositionAt:   s.cfg.Now(),
			Playing:      req.Play,
			Rate:         rate,
			Repeat:       repeat,
			Shuffle:      req.Shuffle,
			QueueVersion: 1,
			Source:       req.Source,
		},
		createdAt: s.cfg.Now(),
		updatedAt: s.cfg.Now(),
	}

	if ep.Kind == KindClient {
		sess.authority = AuthorityMirror
		s.markLoadPending(req.EndpointID, sess.id)
		err := s.loadOnClient(ctx, sess.id, pids, req.EndpointID, req.Index, req.PositionMS, req.Play, sess.q.Rate, sess.q.Repeat, req.Source)
		if err != nil {
			s.clearLoadPending(req.EndpointID)
			return Session{}, err
		}
		snap := s.adoptSession(ctx, sess)
		s.clearLoadPending(req.EndpointID)
		s.endHandoffSource(ctx, userID, handoffSource, sess.id)
		return snap, nil
	}
	if err := s.beginDriving(); err != nil {
		return Session{}, err
	}
	defer s.endDriving()
	loaded, err := s.loadOnDevice(ctx, sess.ownerID, ep, entries, req.Index, req.PositionMS, sess.q.Repeat == "one", req.Play)
	if err != nil {
		return Session{}, err
	}
	s.mu.Lock()
	pumpCtx, gen := s.bindDeviceLocked(sess, loaded)
	s.mu.Unlock()
	// The rate is the driver's own setting rather than part of a load.
	if rate != 1 {
		if err := loaded.driver.SetRate(ctx, rate); err != nil {
			s.cfg.Logger.Warn("applying handoff rate", "err", err)
		}
	}
	snap := s.adoptSession(ctx, sess)
	// Not before: a report finds no session until it is adopted, and a
	// device may say its level once, as it is connected to.
	s.startPump(pumpCtx, sess.id, gen, loaded.driver)
	s.endHandoffSource(ctx, userID, handoffSource, sess.id)
	return snap, nil
}

// endHandoffSource ends whatever session the named client endpoint
// holds, once the target has taken the queue.
//
// After the load, not before: a create that fails leaves the source
// playing rather than silencing a device on the way to nowhere. The
// routed stop this sends is the one the source is entitled to ignore -
// it has already forgotten the session and stopped itself, which is
// what a client with no working bus must do.
func (s *Service) endHandoffSource(ctx context.Context, userID, endpointID, keep string) {
	if endpointID == "" {
		return
	}
	s.mu.Lock()
	oldID, ok := s.byEndpoint[endpointID]
	if !ok || oldID == keep {
		s.mu.Unlock()
		return
	}
	old, ok := s.sessions[oldID]
	// Owner-checked as well as endpoint-checked. The caller resolved
	// this endpoint as a client endpoint of their own, so the session
	// on it is theirs; ending somebody's playback is worth the second
	// look anyway.
	if !ok || old.ownerID != userID {
		s.mu.Unlock()
		return
	}
	s.endSessionLocked(old, true)
	s.mu.Unlock()
	// The same two the deliberate end does, and for the same reasons:
	// the row leaves the live map synchronously while the teardown's
	// own write is off on a supervised goroutine, and nothing else
	// tells a picker standing open somewhere else that the session it
	// is listing is gone. Without them a laptop went on offering the
	// phone's queue as something to pull, and tapping it opened a
	// remote for a session that no longer existed.
	s.persist(ctx, old, false)
	s.cfg.InvalidatePlayer()
}

// adoptSession installs a successfully loaded session as its
// endpoint's active one, ending any predecessor.
func (s *Service) adoptSession(ctx context.Context, sess *session) Session {
	if sess.authority == AuthorityRemote {
		// Before the session is live, so before anything writes for it.
		sess.entry = s.placeAtStart(ctx, sess.ownerID, sess.q.currentPID(), sess.q.PositionMS)
		if sess.q.Playing && sess.q.PositionMS > 0 {
			sess.entry.keptMS = -1 // the caller's position, not written yet
		}
	}
	s.mu.Lock()
	if oldID, ok := s.byEndpoint[sess.endpointID]; ok && oldID != sess.id {
		if old, ok := s.sessions[oldID]; ok {
			s.endSessionLocked(old, false)
		}
	}
	s.sessions[sess.id] = sess
	s.byEndpoint[sess.endpointID] = sess.id
	snap := s.snapshotLocked(sess)
	s.mu.Unlock()

	s.persist(ctx, sess, true)
	s.cfg.Sink.SetQueue(ctx, sess.ownerID, entryPIDs(snap.Entries))
	s.cfg.InvalidatePlayer()
	return snap
}

func entryPIDs(entries []QueueEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.PID
	}
	return out
}

// loadedDevice is a device a queue was just loaded onto, bound to no
// session yet: its driver, and the mapping that reads its reports back
// as queue positions.
type loadedDevice struct {
	driver     Driver
	load       deviceLoad
	mediaIndex int
}

// loadOnDevice dials the endpoint's driver and loads media, trying
// the advertise bases in order (the first base the device actually
// accepts wins; a cast device that cannot fetch HTTPS falls to the
// LAN base). The device comes back unbound: binding it is the
// caller's, under the lock that decides the session is still there.
func (s *Service) loadOnDevice(ctx context.Context, ownerID string, ep Endpoint, entries []QueueEntry, index int, positionMS int64, alone, play bool) (loadedDevice, error) {
	// A probe already has the device and is about to load over
	// anything put there now, then silence it. Both paths that reach
	// here - a fresh session and a transfer - are refused for the few
	// seconds it lasts rather than colliding with it.
	s.mu.Lock()
	probing := s.probing[ep.ID]
	s.mu.Unlock()
	if probing {
		return loadedDevice{}, fmt.Errorf("%w: a connection check is running on %s", ErrEndpointBusy, ep.Name)
	}
	dial, ok := s.reg.dialer(ep.ID)
	if !ok {
		return loadedDevice{}, ErrEndpointOffline
	}
	driver, err := dial(ctx)
	if err != nil {
		s.reg.MarkDeviceOffline(ep.ID)
		return loadedDevice{}, fmt.Errorf("%w: %v", ErrEndpointOffline, err)
	}

	bases := s.cfg.Bases.forKind(ep.Kind)
	if len(bases) == 0 {
		driver.Close()
		return loadedDevice{}, InvalidError{Msg: "no advertise base is configured for casting"}
	}
	ttl := mediaTTL(entries)
	// refused lets go of a device that took nothing. The session vacated
	// for it is over, so what still plays has nothing else to stop it.
	vacated, playsOn := false, false
	refused := func(err error) (loadedDevice, error) {
		if playsOn {
			stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := driver.Stop(stopCtx); err != nil {
				s.cfg.Logger.Warn("stopping a device that refused a queue", "endpoint", ep.ID, "err", err)
			}
			cancel()
		}
		driver.Close()
		return loadedDevice{}, err
	}
	var lastErr error
	for _, base := range bases {
		rendered, err := s.renderQueue(ctx, ownerID, ep, driver, entries, index, positionMS, alone, base, ttl)
		if err != nil {
			// The queue itself is unplayable here, which no other base
			// would change.
			return refused(err)
		}
		if !vacated {
			vacated = true
			playsOn = s.vacate(ep.ID)
		}
		mediaIndex, err := loadRendering(ctx, driver, rendered, index, positionMS, play)
		if err != nil {
			lastErr = err
			continue
		}
		return loadedDevice{driver: driver, load: rendered, mediaIndex: mediaIndex}, nil
	}
	return refused(fmt.Errorf("%w: %v", ErrEndpointOffline, lastErr))
}

// vacate ends the session on a device another queue is about to load
// onto, where it stands, and closes its driver before it returns: left
// open, that would read the new queue as its own and drive the device on
// to its own next item. It reports whether the device still holds that
// session's playback, which the caller stops where the load is refused.
func (s *Service) vacate(endpointID string) (playsOn bool) {
	s.mu.Lock()
	old := s.sessions[s.byEndpoint[endpointID]]
	if old == nil {
		s.mu.Unlock()
		return false
	}
	playsOn = !old.idle
	driver, cancel := old.driver, old.driverCancel
	old.driver, old.driverCancel = nil, nil
	s.endSessionLocked(old, false)
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if driver != nil {
		driver.Close()
	}
	return playsOn
}

// deviceLoad is one advertise base's rendering of a queue: either the
// whole queue as one gapless stream, or the media items the device
// fetches one by one with the table that maps them back to entries.
type deviceLoad struct {
	items []MediaItem
	slots []mediaSlot
	tm    *TimelineMedia
}

// renderQueue renders the queue for one base, to be started at positionMS
// into entry index: a gapless timeline where the endpoint and the queue
// both allow one, per-item media otherwise. alone renders that entry and
// nothing after it. What the endpoint cannot play is refused in that entry
// and left out of the rest, which the device passes over.
// An error is the queue's, not the base's - the caller stops rather
// than trying the next address.
func (s *Service) renderQueue(ctx context.Context, ownerID string, ep Endpoint, driver Driver, entries []QueueEntry, index int, positionMS int64, alone bool, base string, ttl time.Duration) (deviceLoad, error) {
	queue := entries
	if alone {
		entries = entries[index : index+1]
	}
	if ep.Kind == KindCast && len(entries) > 1 {
		tm, err := s.cfg.Resolver.Timeline(ctx, ownerID, entries, index, positionMS, base)
		if err != nil {
			s.cfg.Logger.Warn("timeline mint failed; loading per item", "err", err)
		} else if tm != nil {
			return deviceLoad{tm: tm}, nil
		}
	}
	items, err := s.cfg.Resolver.StreamItems(ctx, ownerID, entries, TargetFor(ep.Kind, driver), base, ttl)
	if err != nil {
		return deviceLoad{}, err
	}
	if alone {
		for i := range items {
			items[i].Entry = index
		}
	}
	no := refusals(items)
	if no[index] != nil {
		if alone {
			// What else there is to play, for a caller that goes past it.
			if items, err = s.cfg.Resolver.StreamItems(ctx, ownerID, queue, TargetFor(ep.Kind, driver), base, ttl); err != nil {
				return deviceLoad{}, err
			}
			no = refusals(items)
		}
		return deviceLoad{}, refusedAt(index, items, no)
	}
	items = slices.DeleteFunc(items, func(item MediaItem) bool { return no[item.Entry] != nil })
	return deviceLoad{items: items, slots: slotsFor(items)}, nil
}

// refusals is why the endpoint cannot play an entry, for each it cannot: a
// book with a part it cannot is one.
func refusals(items []MediaItem) map[int]error {
	no := map[int]error{}
	for _, item := range items {
		if item.Refusal != nil && no[item.Entry] == nil {
			no[item.Entry] = item.Refusal
		}
	}
	return no
}

// entryRefused is a start on an entry the endpoint cannot play: why, and the
// closest it can play before it and after it, -1 for none.
type entryRefused struct {
	error
	before, after int
}

func (e entryRefused) Unwrap() error { return e.error }

// next is the entry a queue goes on with instead, from its first again where
// it goes round.
func (e entryRefused) next(repeat string) int {
	if e.after < 0 && repeat == "all" {
		return 0
	}
	return e.after
}

func refusedAt(index int, items []MediaItem, no map[int]error) error {
	out := entryRefused{error: no[index], before: -1, after: -1}
	for _, item := range items {
		switch {
		case no[item.Entry] != nil:
		case item.Entry < index:
			out.before = item.Entry
		case out.after < 0:
			out.after = item.Entry
		}
	}
	return out
}

// driveLoad hands a rendering to the device at a queue position and,
// when the device takes it, records how to read that device's reports
// back as queue positions.
func (s *Service) driveLoad(ctx context.Context, sess *session, driver Driver, d deviceLoad, index int, positionMS int64, play bool) error {
	mediaIdx, err := loadRendering(ctx, driver, d, index, positionMS, play)
	if err != nil {
		return err
	}
	s.mu.Lock()
	sess.timeline = d.tm
	sess.slots = d.slots
	sess.mediaIndex = mediaIdx
	sess.idle = false
	s.mu.Unlock()
	return nil
}

// loadRendering hands a rendering to the device at a queue position and
// answers which of its items that position falls in.
func loadRendering(ctx context.Context, driver Driver, d deviceLoad, index int, positionMS int64, play bool) (int, error) {
	items, mediaIdx, inMediaMS := d.at(index, positionMS)
	if err := driver.Load(ctx, items, mediaIdx, inMediaMS, play); err != nil {
		return 0, err
	}
	return mediaIdx, nil
}

// at resolves the driver arguments for a position in queue terms: what
// to load, which item of it, and how far into that item.
func (d deviceLoad) at(index int, positionMS int64) ([]MediaItem, int, int64) {
	if d.tm != nil {
		return []MediaItem{d.tm.Item}, 0, timelineAbsoluteMS(d.tm, index, positionMS)
	}
	mediaIdx, inMediaMS := place(d.slots, index, positionMS)
	return d.items, mediaIdx, inMediaMS
}

// markLoadPending and clearLoadPending bracket a routed load: while
// set, session reports from that endpoint are dropped rather than
// allowed to create a session the load is about to install anyway.
func (s *Service) markLoadPending(endpointID, sessionID string) {
	s.mu.Lock()
	s.pendingLoads[endpointID] = sessionID
	s.mu.Unlock()
}

func (s *Service) clearLoadPending(endpointID string) {
	s.mu.Lock()
	delete(s.pendingLoads, endpointID)
	s.mu.Unlock()
}

// mediaTTL sizes token lifetimes so a queue can play through without
// its URLs expiring mid-listen.
func mediaTTL(entries []QueueEntry) time.Duration {
	var totalMS int64
	for _, e := range entries {
		totalMS += e.DurationMS
	}
	return max(time.Duration(totalMS)*time.Millisecond+15*time.Minute, 30*time.Minute)
}

// timelineAbsoluteMS maps (index, in-entry position) to the absolute
// timeline position.
func timelineAbsoluteMS(tm *TimelineMedia, index int, positionMS int64) int64 {
	index -= tm.First
	if index < 0 || index >= len(tm.Boundaries) || tm.EnvelopeRate <= 0 {
		return positionMS
	}
	offsetMS := tm.Boundaries[index].OffsetSamples * 1000 / int64(tm.EnvelopeRate)
	return offsetMS + positionMS
}

// timelineLocate maps an absolute timeline position back to (index,
// in-entry position).
func timelineLocate(tm *TimelineMedia, absMS int64) (int, int64) {
	if tm.EnvelopeRate <= 0 || len(tm.Boundaries) == 0 {
		return tm.First, absMS
	}
	idx := 0
	for i, b := range tm.Boundaries {
		offsetMS := b.OffsetSamples * 1000 / int64(tm.EnvelopeRate)
		if absMS >= offsetMS {
			idx = i
		} else {
			break
		}
	}
	offsetMS := tm.Boundaries[idx].OffsetSamples * 1000 / int64(tm.EnvelopeRate)
	return tm.First + idx, absMS - offsetMS
}

// bindDeviceLocked makes a loaded device the session's driver, its
// reports read through the load's mapping under a new generation that
// fences the previous driver's pump. Callers hold s.mu, and start the
// pump once they let it go.
func (s *Service) bindDeviceLocked(sess *session, loaded loadedDevice) (context.Context, int) {
	pumpCtx, cancel := context.WithCancel(context.Background())
	sess.driver = loaded.driver
	sess.driverCancel = cancel
	sess.timeline = loaded.load.tm
	sess.slots = loaded.load.slots
	sess.mediaIndex = loaded.mediaIndex
	sess.idle = false
	s.driverGen[sess.id]++
	return pumpCtx, s.driverGen[sess.id]
}

// startPump feeds a bound driver's events to its session under
// supervision, until the driver closes or the session lets it go.
func (s *Service) startPump(ctx context.Context, sessionID string, gen int, driver Driver) {
	name := fmt.Sprintf("session-pump-%s-%d", sessionID, gen)
	s.cfg.Group.GoOnce(ctx, name, func(ctx context.Context) error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case ev, ok := <-driver.Events():
				if !ok {
					return nil
				}
				s.onDriverEvent(sessionID, gen, ev)
			}
		}
	})
}

// loadOnClient routes a load command to the owning client endpoint.
func (s *Service) loadOnClient(ctx context.Context, sessionID string, pids []string, endpointID string, index int, positionMS int64, play bool, rate float64, repeat string, source *QueueSource) error {
	link, ok := s.reg.link(endpointID)
	if !ok {
		return ErrEndpointOffline
	}
	cmd := wireEndpointCommand{
		Type:       "endpoint-cmd",
		SessionID:  sessionID,
		Verb:       "load",
		ItemPids:   pids,
		Index:      &index,
		PositionMS: &positionMS,
		Play:       &play,
		Source:     source,
	}
	// The modes ride the load rather than being recorded and forgotten.
	// A book handed over at 1.5x and repeat-all otherwise arrives at
	// 1.0 and off, and the target's first report writes those back over
	// the server's own record - so the handoff loses them twice.
	// Shuffle is not among them: `itemPids` is already the play order,
	// and turning the target's toggle on would reorder the tail it was
	// just handed.
	if rate != 1 {
		cmd.Rate = &rate
	}
	if repeat != "" && repeat != "off" {
		cmd.Repeat = repeat
	}
	res, err := s.routeToLink(ctx, link, cmd)
	if err != nil {
		return err
	}
	if !res.ok {
		return InvalidError{
			Msg:  fmt.Sprintf("client endpoint refused the load: %s", res.message),
			Code: res.code,
		}
	}
	return nil
}

// routeToLink sends an endpoint command and waits for its cmd-result
// within the routing deadline.
func (s *Service) routeToLink(ctx context.Context, link *ClientLink, cmd wireEndpointCommand) (routeResult, error) {
	s.mu.Lock()
	s.routeSeq++
	cmd.ID = fmt.Sprintf("e%d", s.routeSeq)
	r := &route{done: make(chan routeResult, 1)}
	s.routes[cmd.ID] = r
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.routes, cmd.ID)
		s.mu.Unlock()
	}()

	if !link.Send(cmd) {
		return routeResult{}, ErrEndpointOffline
	}
	timer := time.NewTimer(routeDeadline)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return routeResult{}, ctx.Err()
	case <-timer.C:
		return routeResult{}, ErrTimeout
	case res := <-r.done:
		return res, nil
	}
}

// jitterlessShuffle returns a shuffled copy of the queue keeping the
// current entry first (crypto/rand keeps the lint honest; quality is
// irrelevant here).
func shuffledEntries(entries []QueueEntry, currentIndex int) []QueueEntry {
	out := make([]QueueEntry, 0, len(entries))
	if currentIndex >= 0 && currentIndex < len(entries) {
		out = append(out, entries[currentIndex])
	}
	rest := make([]QueueEntry, 0, len(entries))
	for i, e := range entries {
		if i != currentIndex {
			rest = append(rest, e)
		}
	}
	for len(rest) > 0 {
		nBig, err := rand.Int(rand.Reader, big.NewInt(int64(len(rest))))
		n := 0
		if err == nil {
			n = int(nBig.Int64())
		}
		out = append(out, rest[n])
		rest = append(rest[:n], rest[n+1:]...)
	}
	return out
}

// Transfer moves a session's live playback to another endpoint.
func (s *Service) Transfer(ctx context.Context, userID, sessionID, targetEndpointID string) (Session, error) {
	if err := s.beginDriving(); err != nil {
		return Session{}, err
	}
	defer s.endDriving()
	s.mu.Lock()
	sess, ok := s.sessions[sessionID]
	if !ok || !s.visibleSessionLocked(userID, sess) {
		s.mu.Unlock()
		return Session{}, ErrNotFound
	}
	target, ok := s.reg.Lookup(sess.ownerID, targetEndpointID)
	if !ok {
		// The controller may also see the target under their own
		// visibility (a shared device); resolve against the caller too.
		target, ok = s.reg.Lookup(userID, targetEndpointID)
	}
	if !ok {
		s.mu.Unlock()
		return Session{}, ErrNotFound
	}
	if userID != sess.ownerID && !target.Shared {
		// Moving someone else's queue onto a private endpoint would
		// take it out of their sight.
		s.mu.Unlock()
		return Session{}, ErrForbidden
	}
	if target.Shared && !s.sharedAllowed(userID) {
		s.mu.Unlock()
		return Session{}, ErrForbidden
	}
	if target.ID == sess.endpointID {
		snap := s.snapshotLocked(sess)
		s.mu.Unlock()
		return s.receiverView(snap, userID), nil
	}
	now := s.cfg.Now()
	index := sess.q.Index
	positionMS := sess.q.extrapolate(now)
	play := sess.q.Playing
	entries := sess.q.Entries
	rate := sess.q.Rate
	if !target.RateControl {
		// It plays at 1.0, and the session says so, as one started there.
		rate = 1
	}
	repeat := sess.q.Repeat
	source := sess.q.Source
	oldEndpoint := sess.endpointID
	oldDriver := sess.driver
	oldCancel := sess.driverCancel
	oldAuthority := sess.authority
	s.mu.Unlock()

	var loaded loadedDevice
	var entry *entryPlace
	if target.Kind == KindClient {
		s.markLoadPending(target.ID, sessionID)
		if err := s.loadOnClient(ctx, sessionID, entryPIDs(entries), target.ID, index, positionMS, play, rate, repeat, source); err != nil {
			s.clearLoadPending(target.ID)
			return Session{}, err
		}
	} else {
		var err error
		if loaded, err = s.loadOnDevice(ctx, sess.ownerID, target, entries, index, positionMS, repeat == "one", play); err != nil {
			return Session{}, err
		}
		if index >= 0 && index < len(entries) {
			entry = s.placeAtStart(ctx, sess.ownerID, entries[index].PID, positionMS)
		}
	}

	// Rebind the session to the target BEFORE quieting the source: a
	// mirror source answers its stop with one last report, and that
	// report must fall into the ended-endpoint grace, never back onto
	// the session it would clobber.
	s.mu.Lock()
	if sess.ended {
		// It ended while the target loaded - an End, its device going
		// offline, that device's fatal report - and the end let the
		// source go. Bound now, the target would play on under a session
		// nothing can reach.
		delete(s.pendingLoads, target.ID)
		s.mu.Unlock()
		s.releaseTransferTarget(ctx, sessionID, target, loaded.driver)
		return Session{}, ErrNotFound
	}
	if s.byEndpoint[oldEndpoint] == sess.id {
		delete(s.byEndpoint, oldEndpoint)
	}
	s.recentEnds[oldEndpoint] = endMark{sessionID: sess.id, at: s.cfg.Now()}
	if oldID, ok := s.byEndpoint[target.ID]; ok && oldID != sess.id {
		if old, ok := s.sessions[oldID]; ok {
			s.endSessionLocked(old, false)
		}
	}
	sess.endpointID = target.ID
	s.byEndpoint[target.ID] = sess.id
	// The listen goes on with the entry on another device. A client
	// reports its own, so what was heard up to here is a listen by itself.
	s.hearLocked(sess, positionMS, now)
	var heard *listenTrack
	var kept *keep
	if sess.q.Index == index {
		sess.q.PositionMS = positionMS
		kept = sess.keepLocked()
	}
	sess.entry = entry
	var pumpCtx context.Context
	var gen int
	if target.Kind == KindClient {
		heard = s.listen[sess.id]
		delete(s.listen, sess.id)
		sess.authority = AuthorityMirror
		sess.driver = nil
		sess.driverCancel = nil
		// The mapping described media on the device this queue just
		// left; the client reports in queue terms of its own.
		sess.timeline = nil
		sess.slots = nil
		sess.mediaIndex = 0
		// Fence the old device driver: a buffered trailing status from
		// its pump must not clobber the position the transfer carried.
		s.driverGen[sess.id]++
	} else {
		sess.authority = AuthorityRemote
		pumpCtx, gen = s.bindDeviceLocked(sess, loaded)
	}
	sess.q.Index = index
	sess.q.PositionMS = positionMS
	sess.q.PositionAt = s.cfg.Now()
	sess.q.Playing = play
	sess.q.Rate = rate
	// The old endpoint's level. The new one says its own.
	sess.q.Volume = nil
	s.jumpLocked(sess, positionMS, s.cfg.Now())
	sess.updatedAt = s.cfg.Now()
	snap := s.snapshotLocked(sess)
	delete(s.pendingLoads, target.ID)
	s.mu.Unlock()
	if loaded.driver != nil {
		s.startPump(pumpCtx, sess.id, gen, loaded.driver)
	}

	// The target is playing and owns the session; quiesce the source.
	if oldDriver != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := oldDriver.Stop(stopCtx); err != nil {
			s.cfg.Logger.Warn("stopping transfer source", "err", err)
		}
		cancel()
		if oldCancel != nil {
			oldCancel()
		}
		oldDriver.Close()
	} else if oldAuthority == AuthorityMirror {
		if link, ok := s.reg.link(oldEndpoint); ok {
			stop := wireEndpointCommand{Type: "endpoint-cmd", SessionID: sessionID, Verb: "stop"}
			if _, err := s.routeToLink(ctx, link, stop); err != nil {
				s.cfg.Logger.Warn("stopping transfer source client", "err", err)
			}
		}
	}

	s.checkpoint(ctx, sess.ownerID, kept)
	s.flushListen(ctx, sess.ownerID, heard)
	s.persist(ctx, sess, true)
	s.notifyWatchers(sess.id)
	s.cfg.InvalidatePlayer()
	return s.receiverView(snap, userID), nil
}

// releaseTransferTarget lets go of the target a transfer loaded for a
// session that ended meanwhile: a device is stopped and its driver
// closed, a client is told to stop.
func (s *Service) releaseTransferTarget(ctx context.Context, sessionID string, target Endpoint, driver Driver) {
	if driver != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := driver.Stop(stopCtx); err != nil {
			s.cfg.Logger.Warn("stopping an ended session's transfer target", "err", err)
		}
		cancel()
		driver.Close()
		return
	}
	if link, ok := s.reg.link(target.ID); ok {
		stop := wireEndpointCommand{Type: "endpoint-cmd", SessionID: sessionID, Verb: "stop"}
		if _, err := s.routeToLink(ctx, link, stop); err != nil {
			s.cfg.Logger.Warn("stopping an ended session's transfer target client", "err", err)
		}
	}
}

func currentPID(snap Session) string {
	if snap.Index >= 0 && snap.Index < len(snap.Entries) {
		return snap.Entries[snap.Index].PID
	}
	return ""
}

// End stops and removes a session (REST DELETE).
func (s *Service) End(ctx context.Context, userID, sessionID string) error {
	s.mu.Lock()
	sess, ok := s.sessions[sessionID]
	if !ok || !s.visibleSessionLocked(userID, sess) {
		s.mu.Unlock()
		return ErrNotFound
	}
	s.endSessionLocked(sess, true)
	s.mu.Unlock()
	// The teardown persists too, but from a supervised goroutine, and
	// the session leaves the live map synchronously - so between the
	// two it is in neither list. A caller that ends a session and reads
	// history back would race that window, and a process stopping
	// inside it would leave the row active with a stale position.
	// Writing here is what makes this call's own answer true; the
	// teardown's write lands on top with the same state.
	s.persist(ctx, sess, false)
	s.cfg.InvalidatePlayer()
	return nil
}

// endSessionLocked tears a session down: stops remote playback (async
// where it can block), notifies watchers terminally, and keeps the
// final row as history. A session stands where it was last heard to be,
// so one whose connection died ends then and not when that was noticed,
// and one that went while paused at its pause. Callers hold s.mu.
func (s *Service) endSessionLocked(sess *session, stopPlayback bool) {
	if sess.ended {
		return
	}
	sess.ended = true
	at := s.cfg.Now()
	if sess.q.Playing || !stopPlayback {
		at = sess.stoodAt(at)
	}
	sess.q.PositionMS = sess.q.extrapolate(at)
	s.hearLocked(sess, sess.q.PositionMS, at)
	kept := sess.keepLocked()
	sess.q.PositionAt = at
	sess.q.Playing = false
	sess.still = stillness{pid: sess.q.currentPID(), positionMS: sess.q.PositionMS, since: at}
	sess.updatedAt = at
	delete(s.sessions, sess.id)
	if s.byEndpoint[sess.endpointID] == sess.id {
		delete(s.byEndpoint, sess.endpointID)
	}
	s.recentEnds[sess.endpointID] = endMark{
		sessionID: sess.id, at: s.cfg.Now(),
		key: queueKey(sess.q.Source, sess.q.Entries), still: sess.still, heardOutAt: sess.heardOutAt,
	}
	driver := sess.driver
	cancel := sess.driverCancel
	sess.driver = nil
	sess.driverCancel = nil
	snap := s.snapshotLocked(sess)
	authority := sess.authority
	ownerID := sess.ownerID
	sessionID := sess.id
	lt := s.listen[sess.id]
	delete(s.listen, sess.id)
	delete(s.driverGen, sess.id)

	// Watcher notification and driver teardown must not hold the lock;
	// hand them to the supervised group.
	s.cfg.Group.GoOnce(context.Background(), "session-teardown-"+sessionID, func(bg context.Context) error {
		if driver != nil {
			if stopPlayback {
				stopCtx, c := context.WithTimeout(bg, 5*time.Second)
				if err := driver.Stop(stopCtx); err != nil {
					s.cfg.Logger.Warn("stopping ended session", "err", err)
				}
				c()
			}
			if cancel != nil {
				cancel()
			}
			driver.Close()
		} else if stopPlayback && authority == AuthorityMirror {
			if link, ok := s.reg.link(snap.EndpointID); ok {
				stop := wireEndpointCommand{Type: "endpoint-cmd", SessionID: sessionID, Verb: "stop"}
				if _, err := s.routeToLink(bg, link, stop); err != nil {
					s.cfg.Logger.Warn("stopping mirror session client", "err", err)
				}
			}
		}
		if authority == AuthorityRemote {
			s.checkpoint(bg, ownerID, kept)
			s.flushListen(bg, ownerID, lt)
		}
		s.persist(bg, sess, false)
		s.notifyEnded(snap)
		// Whoever ended the session has announced that already, before
		// this row could be read back.
		s.cfg.InvalidatePlayer()
		return nil
	})
}

// flushListen reports an accumulated listen when it is worth counting.
func (s *Service) flushListen(ctx context.Context, userID string, lt *listenTrack) {
	if lt == nil || lt.playedMS < 2000 || lt.pid == "" {
		return
	}
	s.cfg.Sink.Listen(ctx, userID, lt.pid, lt.playedMS, lt.startedAt)
}

// persist checkpoints the session row. One that ended behind a place its
// queue was heard out from leaves none.
func (s *Service) persist(ctx context.Context, sess *session, active bool) {
	s.saving.Lock()
	defer s.saving.Unlock()
	s.mu.Lock()
	at := sess.updatedAt
	behind := sess.behind()
	if !sess.q.Playing {
		at = sess.still.since
	}
	row := db.PlaybackSessionRow{
		ID:          sess.id,
		UserID:      sess.ownerID,
		EndpointID:  sess.endpointID,
		Authority:   sess.authority,
		State:       sess.persisted(),
		Active:      active && !sess.ended,
		CreatedAtNS: sess.createdAt.UnixNano(),
		UpdatedAtNS: at.UnixNano(),
		SourceKey:   queueKey(sess.q.Source, sess.q.Entries),
		Music:       sess.q.onMusic(),
	}
	s.mu.Unlock()
	if behind && !row.Active {
		s.dropPlacesSaving(ctx, row.UserID, row.SourceKey, at)
		return
	}
	if err := s.cfg.Store.SavePlaybackSession(ctx, row); err != nil {
		s.cfg.Logger.Warn("checkpointing playback session", "err", err)
	}
}

// dropPlaces forgets every place of a queue up to at.
func (s *Service) dropPlaces(ctx context.Context, userID, key string, at time.Time) {
	s.saving.Lock()
	defer s.saving.Unlock()
	s.dropPlacesSaving(ctx, userID, key, at)
}

// dropPlacesSaving is dropPlaces for a caller that holds s.saving.
func (s *Service) dropPlacesSaving(ctx context.Context, userID, key string, at time.Time) {
	if err := s.cfg.Store.DropPlaybackSessions(ctx, userID, key, at.UnixNano()); err != nil {
		s.cfg.Logger.Warn("dropping a queue's older places", "err", err)
	}
}
