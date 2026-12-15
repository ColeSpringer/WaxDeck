package events

import (
	"reflect"
	"sync"
	"testing"
	"time"
)

// framesAre reports whether got is exactly the frames wanted, in order.
func framesAre(got []Frame, want ...Frame) bool {
	return reflect.DeepEqual(got, want)
}

// The frames a test compares against.
var (
	resyncAll   = Frame{Type: TypeResync}
	bareCatalog = Frame{Type: TypeInvalidate, Topic: TopicCatalog}
	radioMoved  = Frame{Type: TypeInvalidate, Topic: TopicRadio}
)

// The subscribe-frame topic list is client input: unknown names are
// ignored, and a list left with no recognized names falls back to every
// topic rather than silently subscribing to nothing.
func TestRegisterTopicFiltering(t *testing.T) {
	h := New(nil)
	cases := []struct {
		name          string
		topics        []string
		catalog, user bool
	}{
		{"empty list means everything", nil, true, true},
		{"catalog only", []string{TopicCatalog}, true, false},
		{"unknown names are dropped", []string{TopicUser, "bogus"}, false, true},
		{"only unknown names fall back to everything", []string{"bogus", "custom"}, true, true},
	}
	for _, tc := range cases {
		c := h.Register("u1", "se-u1", tc.topics)
		if got := c.wants(TopicCatalog); got != tc.catalog {
			t.Errorf("%s: wants(catalog) = %v, want %v", tc.name, got, tc.catalog)
		}
		if got := c.wants(TopicUser); got != tc.user {
			t.Errorf("%s: wants(user) = %v, want %v", tc.name, got, tc.user)
		}
		h.Unregister(c)
	}
}

// Invalidations for unsubscribed topics are dropped at Mark time; a
// resync always queues.
func TestMarkRespectsSubscription(t *testing.T) {
	h := New(nil)
	c := h.Register("u1", "se-u1", []string{TopicCatalog})
	c.Mark(TypeInvalidate, TopicUser)
	if frames := c.TakePending(); len(frames) != 0 {
		t.Fatalf("unsubscribed invalidate queued: %+v", frames)
	}
	c.Mark(TypeInvalidate, TopicCatalog)
	c.Mark(TypeResync, "")
	frames := c.TakePending()
	if !framesAre(frames, resyncAll, bareCatalog) {
		t.Fatalf("frames = %+v, want resync then catalog invalidate", frames)
	}
}

// A replaced catalog asks every connection to re-mirror both streams,
// ahead of its invalidations: what the user stream hydrates moved too.
func TestMarkCatalogReplacedReachesEveryConnection(t *testing.T) {
	h := New(nil)
	a := h.Register("u1", "se-u1", nil)
	b := h.Register("u2", "se-u2", []string{TopicUser})
	a.Mark(TypeInvalidate, TopicCatalog)
	h.MarkCatalogReplaced()
	frames := a.TakePending()
	if !framesAre(frames, resyncAll, bareCatalog) {
		t.Fatalf("frames = %+v, want the resync of every stream then the invalidate", frames)
	}
	if frames := b.TakePending(); !framesAre(frames, resyncAll) {
		t.Fatalf("frames = %+v, want the resync of every stream", frames)
	}
	b.Mark(TypeResync, TopicCatalog)
	b.Mark(TypeResync, "")
	if frames := b.TakePending(); !framesAre(frames, resyncAll) {
		t.Fatalf("frames = %+v, want the one resync of every stream", frames)
	}
}

// idleSource is a wakeSource that never wakes, so a test can run the
// coalescer without catalog or user traffic crossing it.
type idleSource struct{}

func (idleSource) CatalogWakeups() <-chan struct{}    { return nil }
func (idleSource) UserEventWakeups() <-chan string    { return nil }
func (idleSource) CatalogPosition() (int64, string)   { return 0, "" }
func (idleSource) CatalogFrameFor(_, _ string) string { return "" }
func (idleSource) CatalogChangesSince(string, string) (bool, int64, string) {
	return false, 0, ""
}

// waitForFrames drains the connection until it has something, so a test
// asserts on the coalescer's tick rather than racing it.
func waitForFrames(t *testing.T, c *Conn) []Frame {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if frames := c.TakePending(); len(frames) > 0 {
			return frames
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("no frames arrived before the deadline")
	return nil
}

// The radio topic rides the same registry as the rest - subscribable by
// name, filtered when a connection asked for other topics only - and the
// same coalescer, so a burst of covers landing is one frame per socket.
func TestHubFansRadioOutAndRespectsTheSubscription(t *testing.T) {
	t.Parallel()
	h := New(idleSource{})
	all := h.Register("u1", "se-u1", nil)
	radioOnly := h.Register("u1", "se-u1", []string{TopicRadio})
	catalogOnly := h.Register("u2", "se-u2", []string{TopicCatalog})

	ctx := t.Context()
	go h.Run(ctx)

	// Three covers landing inside one window, which is what a household
	// on three stations does after a restart. Nobody here has tuned, so
	// every one of them keeps the topic's older contract and hears all
	// three as one frame.
	h.MarkRadio("rs-jazz")
	h.MarkRadio("rs-talk")
	h.MarkRadio("rs-jazz")

	for _, tc := range []struct {
		name string
		conn *Conn
	}{
		{"subscribed to everything", all},
		{"subscribed to radio", radioOnly},
	} {
		if got := waitForFrames(t, tc.conn); !framesAre(got, radioMoved) {
			t.Fatalf("%s: frames = %v, want %v", tc.name, got, radioMoved)
		}
	}
	if got := catalogOnly.TakePending(); got != nil {
		t.Fatalf("subscribed elsewhere: frames = %v, want none", got)
	}
	// Taken once: the flag clears with the frame, so a listener does not
	// re-poll on every later wake.
	if got := all.TakePending(); got != nil {
		t.Fatalf("frames after taking = %v, want none", got)
	}
}

// A cover lands for one station, and only the sockets listening to that
// station hear about it: the frame names no station, so a broadcast was
// harmless but told every connection in the house to re-read a
// play-info endpoint for a station it is not on.
func TestHubMarksOnlyTheTunedConnections(t *testing.T) {
	t.Parallel()
	h := New(idleSource{})
	tuned := h.Register("u1", "se-u1", []string{TopicRadio})
	tuned.Tune("rs-jazz")
	elsewhere := h.Register("u1", "se-u1", []string{TopicRadio})
	elsewhere.Tune("rs-talk")
	// Tuned to nothing, deliberately: a client that walked away from the
	// dial and said so.
	untuned := h.Register("u2", "se-u2", nil)
	untuned.Tune("")
	// Never tuned: a client from before the frame, or one that does not
	// send it, which the topic still owes every landing.
	legacy := h.Register("u3", "se-u3", nil)

	ctx := t.Context()
	go h.Run(ctx)

	h.MarkRadio("rs-jazz")

	want := radioMoved
	if got := waitForFrames(t, tuned); !framesAre(got, want) {
		t.Fatalf("tuned connection: frames = %v, want %v", got, want)
	}
	if got := elsewhere.TakePending(); got != nil {
		t.Fatalf("a connection on another station: frames = %v, want none", got)
	}
	// Tuned to nothing is a statement: there is no station to re-read.
	if got := untuned.TakePending(); got != nil {
		t.Fatalf("a connection tuned to nothing: frames = %v, want none", got)
	}
	// Never tuned is not: the subscription it made asked for the topic,
	// and a landing it cannot be told apart from is still its business.
	if got := waitForFrames(t, legacy); !framesAre(got, want) {
		t.Fatalf("a connection that never tuned: frames = %v, want %v", got, want)
	}

	// Retuning replaces, so the old station stops reaching it and the
	// new one starts.
	tuned.Tune("rs-talk")
	h.MarkRadio("rs-talk")
	if got := waitForFrames(t, tuned); !framesAre(got, want) {
		t.Fatalf("after retuning: frames = %v, want %v", got, want)
	}
	if got := waitForFrames(t, elsewhere); !framesAre(got, want) {
		t.Fatalf("the station's other listener: frames = %v, want %v", got, want)
	}

	// And tuning to nothing stops it.
	tuned.Tune("")
	h.MarkRadio("rs-talk")
	waitForFrames(t, elsewhere)
	if got := tuned.TakePending(); got != nil {
		t.Fatalf("after tuning to nothing: frames = %v, want none", got)
	}
}

// ended reports whether the connection has been told to end.
func ended(c *Conn) bool {
	select {
	case <-c.Ended():
		return true
	default:
		return false
	}
}

// Ending sessions reaches the connections those sessions opened and no
// others, whoever they belong to.
func TestEndSessionsClosesOnlyThoseConnections(t *testing.T) {
	h := New(nil)
	a := h.Register("u1", "se-a", nil)
	b := h.Register("u1", "se-b", nil)
	c := h.Register("u2", "se-c", nil)
	h.EndSessions("se-a", "se-c")
	if !ended(a) || !ended(c) {
		t.Errorf("the named sessions' connections are still open: a=%v c=%v", ended(a), ended(c))
	}
	if ended(b) {
		t.Error("a connection of another session ended")
	}
}

// Signing out everywhere else keeps the session that asked.
func TestEndUserKeepsTheNamedSession(t *testing.T) {
	h := New(nil)
	kept := h.Register("u1", "se-keep", nil)
	other := h.Register("u1", "se-other", nil)
	stranger := h.Register("u2", "se-stranger", nil)
	h.EndUser("u1", "se-keep")
	if ended(kept) || ended(stranger) {
		t.Errorf("kept=%v stranger=%v, want both open", ended(kept), ended(stranger))
	}
	if !ended(other) {
		t.Error("the account's other session is still open")
	}
	h.EndUser("u1", "")
	if !ended(kept) {
		t.Error("ending every session of the account left one open")
	}
}

// A connection ended twice (a revoke racing the disable that caused it)
// is ended once, not a panic on a closed channel.
func TestEndIsIdempotent(t *testing.T) {
	h := New(nil)
	c := h.Register("u1", "se-a", nil)
	h.EndSessions("se-a")
	h.EndSessions("se-a")
	h.EndUser("u1", "")
	if !ended(c) {
		t.Fatal("the connection did not end")
	}
}

// movingSource is a wakeSource whose catalog wakes a test sends, at a
// position the test moves.
type movingSource struct {
	wake chan struct{}

	mu sync.Mutex
	// order and pos are where the stream stands; unreadable accounts
	// answer no cursor.
	order      int64
	pos        string
	unreadable map[string]bool
	// since answers a subscribing cursor; asked records who asked.
	since sinceAnswer
	asked []string
}

// sinceAnswer is what the source tells a subscribe presenting a cursor.
type sinceAnswer struct {
	unchanged bool
	order     int64
	pos       string
}

func newMovingSource() *movingSource {
	return &movingSource{wake: make(chan struct{}, 1), unreadable: map[string]bool{}}
}

func (s *movingSource) CatalogWakeups() <-chan struct{} { return s.wake }
func (s *movingSource) UserEventWakeups() <-chan string { return nil }

func (s *movingSource) CatalogPosition() (int64, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.order, s.pos
}

// CatalogFrameFor answers the cursor as the account and position joined.
func (s *movingSource) CatalogFrameFor(userID, pos string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unreadable[userID] || pos == "" {
		return ""
	}
	return userID + "@" + pos
}

func (s *movingSource) CatalogChangesSince(userID, cursor string) (bool, int64, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, userID+"@"+cursor)
	a := s.since
	return a.unchanged, a.order, a.pos
}

// at moves the stream's position.
func (s *movingSource) at(order int64, pos string) {
	s.mu.Lock()
	s.order, s.pos = order, pos
	s.mu.Unlock()
}

// wakeHub wakes the hub, as the feed does for a row that moves the
// catalog.
func (s *movingSource) wakeHub() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// tick is the coalescer's tick for a dirty catalog, without the wait.
func tick(h *Hub) {
	h.flush(true, h.catalogMoved(), nil, nil)
}

// sinceCatalog is the frame f carrying the cursor since.
func sinceCatalog(f Frame, since string) Frame {
	f.Since = since
	return f
}

// A catalog wake reaches every connection subscribed to the catalog as
// one frame, with the account's cursor at where the stream stands.
func TestACatalogWakeReachesTheCatalogsConnections(t *testing.T) {
	t.Parallel()
	src := newMovingSource()
	src.at(1, "p1")
	h := New(src)
	c := h.Register("u1", "se-u1", nil)
	elsewhere := h.Register("u1", "se-u1", []string{TopicUser})

	ctx := t.Context()
	go h.Run(ctx)

	src.wakeHub()
	if got := waitForFrames(t, c); !framesAre(got, sinceCatalog(bareCatalog, "u1@p1")) {
		t.Fatalf("frames = %+v, want the catalog invalidation at the position", got)
	}
	if got := c.TakePending(); got != nil {
		t.Fatalf("frames after taking = %+v, want none", got)
	}
	if got := elsewhere.TakePending(); got != nil {
		t.Fatalf("subscribed elsewhere: frames = %+v, want none", got)
	}
}

// A wake still waiting when the hub reads the position stands for a row
// the position covers, so it is spent with it: left waiting, it would
// send a second frame for nothing. A wake that lands after is kept.
func TestThePositionReadSpendsAWakeAlreadyWaiting(t *testing.T) {
	src := newMovingSource()
	h := New(src)

	src.at(1, "p1")
	src.wakeHub()
	if got := h.catalogMoved(); !reflect.DeepEqual(got, catalogMove{order: 1, pos: "p1"}) {
		t.Fatalf("moved = %+v, want the position the waiting wake stood for", got)
	}
	if len(src.wake) != 0 {
		t.Fatal("the wake the position covered is still waiting")
	}

	src.wakeHub()
	select {
	case <-src.CatalogWakeups():
	default:
		t.Fatal("a wake sent after the read was lost")
	}
}

// A catalog invalidation carries the position it covers up to, as the
// account's cursor, read as the frame is built: the newest of the moves
// a slow connection holds, whichever order they were queued in, and of
// two at one position the one queued later. An account that could not
// be read is sent none, and a move with no position leaves the one held.
func TestACatalogFrameCarriesTheNewestPositionItCovers(t *testing.T) {
	src := newMovingSource()
	h := New(src)
	whole := h.Register("u1", "se-u1", nil)
	unread := h.Register("u3", "se-u3", nil)
	src.unreadable["u3"] = true

	src.at(1, "p1")
	src.wakeHub()
	tick(h)
	src.at(2, "p2")
	src.wakeHub()
	tick(h)
	src.at(0, "")
	src.wakeHub()
	tick(h)
	if got := whole.TakePending(); !framesAre(got, sinceCatalog(bareCatalog, "u1@p2")) {
		t.Fatalf("a slow connection: frames = %+v, want one frame at the newest position", got)
	}
	if got := unread.TakePending(); !framesAre(got, bareCatalog) {
		t.Fatalf("an account that could not be read: frames = %+v, want no cursor", got)
	}

	whole.markCatalog(catalogMove{order: 5, pos: "p5"})
	whole.markCatalog(catalogMove{order: 4, pos: "p4"})
	if got := whole.TakePending(); !framesAre(got, sinceCatalog(bareCatalog, "u1@p5")) {
		t.Fatalf("an older position queued after a newer one: frames = %+v, want the newer", got)
	}
	whole.markCatalog(catalogMove{order: 6, pos: "p6a"})
	whole.markCatalog(catalogMove{order: 6, pos: "p6b"})
	if got := whole.TakePending(); !framesAre(got, sinceCatalog(bareCatalog, "u1@p6b")) {
		t.Fatalf("two moves at one position: frames = %+v, want the later's", got)
	}
	whole.Mark(TypeInvalidate, TopicCatalog)
	if got := whole.TakePending(); !framesAre(got, bareCatalog) {
		t.Fatalf("after a take, a frame with no position: frames = %+v, want no cursor", got)
	}
}

// A subscribe that presents a catalog cursor is answered on the caller's
// goroutine, before it returns, with the position the source's answer
// covers, joined to what the connection is owed by the rules every
// catalog move follows. A connection not subscribed to the catalog asks
// nothing.
func TestASubscribingCursorIsAnsweredAsAMove(t *testing.T) {
	src := newMovingSource()
	h := New(src)
	c := h.Register("u1", "se-u1", nil)

	src.since = sinceAnswer{order: 3, pos: "p3"}
	c.MarkCatalogSince("cur")
	if len(src.asked) != 1 || src.asked[0] != "u1@cur" {
		t.Fatalf("the source was asked %v, want the account's cursor once, before the call returned", src.asked)
	}
	if got := c.TakePending(); !framesAre(got, sinceCatalog(bareCatalog, "u1@p3")) {
		t.Fatalf("behind changes: frames = %+v, want the frame at the answer's position", got)
	}

	c.markCatalog(catalogMove{order: 4, pos: "p4"})
	c.MarkCatalogSince("stale")
	if got := c.TakePending(); !framesAre(got, sinceCatalog(bareCatalog, "u1@p4")) {
		t.Fatalf("an answer beside a newer live move: frames = %+v, want the live position", got)
	}

	other := h.Register("u2", "se-u2", []string{TopicUser})
	src.asked = nil
	other.MarkCatalogSince("cur")
	if len(src.asked) != 0 || other.TakePending() != nil {
		t.Fatalf("a connection not subscribed to the catalog asked %v or was sent a frame", src.asked)
	}

	bare := New(nil).Register("u1", "se-u1", nil)
	bare.MarkCatalogSince("cur")
	if got := bare.TakePending(); !framesAre(got, bareCatalog) {
		t.Fatalf("a hub with no source: frames = %+v, want the bare frame", got)
	}
}

// unchangedCatalog is the answer to a subscribing cursor nothing in the
// catalog moved after, at the account's cursor for p3.
var unchangedCatalog = Frame{Type: TypeInvalidate, Topic: TopicCatalog, Unchanged: true, Since: "u1@p3"}

// The frame says nothing changed only when all it holds is answers that
// each said so. Anything else coalesced with one, in either order, takes
// that away and leaves the frame as it would be without the answer: a
// live move, a plain mark, or a resync.
func TestOnlyAnswersThatSayNothingChangedMakeAnUnchangedFrame(t *testing.T) {
	src := newMovingSource()
	h := New(src)
	c := h.Register("u1", "se-u1", nil)
	src.since = sinceAnswer{unchanged: true, order: 3, pos: "p3"}
	answered := sinceCatalog(bareCatalog, "u1@p3")

	c.MarkCatalogSince("cur")
	if got := c.TakePending(); !framesAre(got, unchangedCatalog) {
		t.Fatalf("the answer alone: frames = %+v, want it unchanged", got)
	}
	c.MarkCatalogSince("cur")
	c.MarkCatalogSince("cur")
	if got := c.TakePending(); !framesAre(got, unchangedCatalog) {
		t.Fatalf("two answers: frames = %+v, want them unchanged", got)
	}

	for _, tc := range []struct {
		name  string
		other func()
		want  []Frame
	}{
		{"a live move", func() { src.wakeHub(); tick(h) }, []Frame{answered}},
		{"a plain mark", func() { c.Mark(TypeInvalidate, TopicCatalog) }, []Frame{answered}},
		{"a resync of the catalog", func() { c.Mark(TypeResync, TopicCatalog) }, []Frame{{Type: TypeResync, Topic: TopicCatalog}, answered}},
		{"a resync of every stream", func() { h.MarkCatalogReplaced() }, []Frame{resyncAll, answered}},
	} {
		tc.other()
		c.MarkCatalogSince("cur")
		if got := c.TakePending(); !framesAre(got, tc.want...) {
			t.Errorf("%s, then the answer: frames = %+v, want %+v", tc.name, got, tc.want)
		}
		c.MarkCatalogSince("cur")
		tc.other()
		if got := c.TakePending(); !framesAre(got, tc.want...) {
			t.Errorf("the answer, then %s: frames = %+v, want %+v", tc.name, got, tc.want)
		}
	}

	c.Mark(TypeInvalidate, TopicUser)
	c.MarkCatalogSince("cur")
	if got := c.TakePending(); !framesAre(got, unchangedCatalog, Frame{Type: TypeInvalidate, Topic: TopicUser}) {
		t.Fatalf("beside another topic: frames = %+v, want the catalog's unchanged", got)
	}
	c.MarkCatalogSince("cur")
	c.TakePending()
	c.Mark(TypeInvalidate, TopicCatalog)
	if got := c.TakePending(); !framesAre(got, bareCatalog) {
		t.Fatalf("a mark after the answer was taken: frames = %+v, want the bare frame", got)
	}
}
