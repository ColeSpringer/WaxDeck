package connect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// fakeDriver records calls and lets tests push events.
type fakeDriver struct {
	mu       sync.Mutex
	loads    []fakeLoad
	verbs    []string
	seeks    []int64
	vols     []float64
	events   chan DriverEvent
	closed   bool
	failLoad bool
	failSeek bool
	// onLoad runs as a load reaches the device, before it lands.
	onLoad func()
}

type fakeLoad struct {
	items      []MediaItem
	index      int
	positionMS int64
	play       bool
}

// formatDriver is a fakeDriver that also declares what its endpoint
// plays, the way the DLNA driver does after reading ProtocolInfo.
type formatDriver struct {
	*fakeDriver
	accepts []string
}

func (d *formatDriver) AcceptedFormats() []string { return d.accepts }

func newFakeDriver() *fakeDriver {
	return &fakeDriver{events: make(chan DriverEvent, 32)}
}

func (d *fakeDriver) Load(_ context.Context, items []MediaItem, index int, positionMS int64, play bool) error {
	d.mu.Lock()
	onLoad := d.onLoad
	d.mu.Unlock()
	if onLoad != nil {
		onLoad()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failLoad {
		return errors.New("device refused the load")
	}
	d.loads = append(d.loads, fakeLoad{items: items, index: index, positionMS: positionMS, play: play})
	return nil
}
func (d *fakeDriver) Play(context.Context) error  { return d.verb("play") }
func (d *fakeDriver) Pause(context.Context) error { return d.verb("pause") }
func (d *fakeDriver) Stop(context.Context) error  { return d.verb("stop") }
func (d *fakeDriver) SeekTo(_ context.Context, positionMS int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failSeek {
		return errors.New("transition not available")
	}
	d.seeks = append(d.seeks, positionMS)
	return nil
}
func (d *fakeDriver) SetVolume(_ context.Context, v float64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.vols = append(d.vols, v)
	return nil
}
func (d *fakeDriver) SetRate(context.Context, float64) error { return errors.New("no rate") }
func (d *fakeDriver) Events() <-chan DriverEvent             { return d.events }
func (d *fakeDriver) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	return nil
}
func (d *fakeDriver) isClosed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closed
}
func (d *fakeDriver) verb(v string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		// Nothing left to carry it, as with a real driver.
		return errors.New("driver closed")
	}
	d.verbs = append(d.verbs, v)
	return nil
}
func (d *fakeDriver) lastLoad(t *testing.T) fakeLoad {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.loads) == 0 {
		t.Fatal("no load recorded")
	}
	return d.loads[len(d.loads)-1]
}

// fakeResolver serves a fixed catalog of entries and records the
// endpoint target each load resolved against.
type fakeResolver struct {
	entries map[string]QueueEntry
	// books holds part durations for the multi-file audiobooks in the
	// catalog, which render the way the real resolver renders them: one
	// media item per part, every one naming the entry it belongs to.
	books map[string][]int64
	// refuses holds why the device plays one of them not at all.
	refuses map[string]error
	// trims holds where in its file each trimmed track starts, for a device
	// sent the files whole.
	trims map[string]int64

	mu      sync.Mutex
	targets []EndpointTarget
}

func (r *fakeResolver) Entries(_ context.Context, _ string, pids []string) ([]QueueEntry, error) {
	out := make([]QueueEntry, 0, len(pids))
	for _, pid := range pids {
		e, ok := r.entries[pid]
		if !ok {
			return nil, ErrNotFound
		}
		out = append(out, e)
	}
	return out, nil
}

func (r *fakeResolver) StreamItems(_ context.Context, _ string, entries []QueueEntry, target EndpointTarget, base string, _ time.Duration) ([]MediaItem, error) {
	r.mu.Lock()
	r.targets = append(r.targets, target)
	r.mu.Unlock()
	out := make([]MediaItem, 0, len(entries))
	for i, e := range entries {
		parts := r.books[e.PID]
		if len(parts) == 0 {
			start, trimmed := r.trims[e.PID]
			out = append(out, MediaItem{PID: e.PID, URL: base + "/media/" + e.PID, MimeType: "audio/flac", Title: e.Title, DurationMS: e.DurationMS, Entry: i,
				PartStartMS: -start, Trimmed: trimmed, Refusal: r.refuses[e.PID]})
			continue
		}
		var start int64
		for p, dur := range parts {
			out = append(out, MediaItem{
				PID:         e.PID,
				URL:         fmt.Sprintf("%s/media/%s?f=%d", base, e.PID, p),
				MimeType:    "audio/flac",
				Title:       e.Title,
				DurationMS:  dur,
				Entry:       i,
				PartStartMS: start,
			})
			start += dur
		}
	}
	return out, nil
}

// lastTarget reports the target the most recent load resolved against.
func (r *fakeResolver) lastTarget() (EndpointTarget, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.targets) == 0 {
		return EndpointTarget{}, false
	}
	return r.targets[len(r.targets)-1], true
}

func (r *fakeResolver) Timeline(context.Context, string, []QueueEntry, int, int64, string) (*TimelineMedia, error) {
	return nil, nil
}

// fakeSink records write-through calls.
type fakeSink struct {
	mu          sync.Mutex
	checkpoints []string
	queues      [][]string
	listens     []string
	placeLog
}

func (s *fakeSink) Progress(_, pid string, positionMS int64, takenUp time.Time) {
	s.wrote(pid, positionMS, takenUp)
}
func (s *fakeSink) Checkpoint(_ context.Context, _, pid string, positionMS int64, takenUp time.Time) {
	s.wrote(pid, positionMS, takenUp)
	s.mu.Lock()
	s.checkpoints = append(s.checkpoints, pid)
	s.mu.Unlock()
}
func (s *fakeSink) SetQueue(_ context.Context, _ string, pids []string) {
	s.mu.Lock()
	s.queues = append(s.queues, pids)
	s.mu.Unlock()
}
func (s *fakeSink) Listen(_ context.Context, _, pid string, msPlayed int64, _ time.Time) {
	s.mu.Lock()
	s.heard = append(s.heard, heardListen{pid, msPlayed})
	s.listens = append(s.listens, pid)
	s.mu.Unlock()
}

// newTestService builds a service over a fresh store, with a shared cast
// device online; opts adjust the config before it is built.
func newTestService(t *testing.T, opts ...func(*Config)) (*Service, *fakeSink, *fakeDriver) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "waxdeck.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	// The db package requires user rows for the sessions foreign key.
	seedUser(t, store, "us-alice", "alice")
	seedUser(t, store, "us-bob", "bob")

	sink := &fakeSink{}
	resolver := &fakeResolver{
		entries: map[string]QueueEntry{
			"tr-one":   {PID: "tr-one", Title: "One", DurationMS: 60000},
			"tr-two":   {PID: "tr-two", Title: "Two", DurationMS: 90000},
			"tr-three": {PID: "tr-three", Title: "Three", DurationMS: 30000},
			// A three-part book carries its whole duration as one
			// entry, which is what a queue and every position on it
			// speak in.
			"bk-one": {PID: "bk-one", Title: "A Book", DurationMS: 15000},
		},
		books: map[string][]int64{"bk-one": {4000, 5000, 6000}},
	}
	group := supervise.NewGroup(nil)
	cfg := Config{
		Store:    store,
		Group:    group,
		Resolver: resolver,
		Sink:     sink,
		Bases:    Bases{Public: "http://public.example", LAN: "http://192.0.2.10:4420", Loopback: "http://127.0.0.1:4420"},
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	svc, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	driver := newFakeDriver()
	if _, err := svc.EndpointOnline(ctx, KindCast, "cast-dev-1", "Kitchen speaker", "192.0.2.50:8009", true, false,
		func(context.Context) (Driver, error) { return driver, nil }); err != nil {
		t.Fatal(err)
	}
	return svc, sink, driver
}

func seedUser(t *testing.T, store *db.DB, id, name string) {
	t.Helper()
	if _, err := store.Writer().Exec(`
		INSERT INTO users (id, username, username_ci, roles, library_access, waxbin_user_pid, created_at_ns, updated_at_ns)
		VALUES (?, ?, ?, 'user', 'all', ?, 1, 1)`, id, name, name, "wb-"+name); err != nil {
		t.Fatal(err)
	}
}

func deviceEndpointID(t *testing.T, svc *Service, userID string) string {
	t.Helper()
	for _, ep := range svc.Endpoints(userID) {
		if ep.Kind == KindCast {
			return ep.ID
		}
	}
	t.Fatal("no cast endpoint registered")
	return ""
}

func TestCreateSessionOnDevice(t *testing.T) {
	svc, sink, driver := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one", "tr-two"}, Index: 1, PositionMS: 5000, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	if snap.EndpointID != epID || snap.Index != 1 || !snap.Playing {
		t.Fatalf("unexpected snapshot %+v", snap)
	}
	if len(snap.Entries) != 2 || snap.Entries[0].Title != "One" {
		t.Fatalf("entries not hydrated: %+v", snap.Entries)
	}
	load := driver.lastLoad(t)
	if load.index != 1 || load.positionMS != 5000 || !load.play || len(load.items) != 2 {
		t.Fatalf("driver load %+v", load)
	}
	// The public base is preferred for cast endpoints.
	if got := load.items[0].URL; got != "http://public.example/media/tr-one" {
		t.Fatalf("media URL %q", got)
	}
	sink.mu.Lock()
	queues := len(sink.queues)
	sink.mu.Unlock()
	if queues != 1 {
		t.Fatalf("queue mirror writes = %d, want 1", queues)
	}

	// The session lists for its owner and for another user (shared
	// endpoint), and the endpoint reports it active.
	if got := len(svc.Sessions("us-alice")); got != 1 {
		t.Fatalf("owner sees %d sessions", got)
	}
	if got := len(svc.Sessions("us-bob")); got != 1 {
		t.Fatalf("second user sees %d sessions on the shared endpoint", got)
	}
	if id := svc.ActiveSessionID("us-bob", epID); id != snap.ID {
		t.Fatalf("active session id %q, want %q", id, snap.ID)
	}
}

// TestEndpointTargetCarriesDeclaredFormats covers the plumbing D2 needs:
// what a driver says its endpoint plays has to survive the trip to the
// resolver, which is the only place that can act on it. A driver that
// declares nothing must leave the target's format list empty rather than
// inventing a constraint.
func TestEndpointTargetCarriesDeclaredFormats(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "waxdeck.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	seedUser(t, store, "us-alice", "alice")
	resolver := &fakeResolver{entries: map[string]QueueEntry{
		"tr-one": {PID: "tr-one", Title: "One", DurationMS: 60000},
	}}
	svc, err := New(ctx, Config{
		Store:    store,
		Group:    supervise.NewGroup(nil),
		Resolver: resolver,
		Sink:     &fakeSink{},
		Bases:    Bases{LAN: "http://192.0.2.10:4420"},
	})
	if err != nil {
		t.Fatal(err)
	}
	talkative := &formatDriver{fakeDriver: newFakeDriver(), accepts: []string{"audio/x-flac", "audio/mpeg"}}
	if _, err := svc.EndpointOnline(ctx, KindDLNA, "dlna-1", "Talkative renderer", "192.0.2.60:8080", true, false,
		func(context.Context) (Driver, error) { return talkative, nil }); err != nil {
		t.Fatal(err)
	}
	silent := newFakeDriver()
	if _, err := svc.EndpointOnline(ctx, KindDLNA, "dlna-2", "Silent renderer", "192.0.2.61:8080", true, false,
		func(context.Context) (Driver, error) { return silent, nil }); err != nil {
		t.Fatal(err)
	}
	byName := map[string]string{}
	for _, ep := range svc.Endpoints("us-alice") {
		byName[ep.Name] = ep.ID
	}

	if _, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: byName["Talkative renderer"], PIDs: []string{"tr-one"}, Play: true}); err != nil {
		t.Fatal(err)
	}
	target, ok := resolver.lastTarget()
	if !ok {
		t.Fatal("no target recorded")
	}
	if target.Kind != KindDLNA {
		t.Fatalf("target kind = %q, want %q", target.Kind, KindDLNA)
	}
	if len(target.Formats) != 2 || target.Formats[0] != "audio/x-flac" {
		t.Fatalf("declared formats did not reach the resolver: %v", target.Formats)
	}

	if _, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: byName["Silent renderer"], PIDs: []string{"tr-one"}, Play: true}); err != nil {
		t.Fatal(err)
	}
	target, _ = resolver.lastTarget()
	if len(target.Formats) != 0 {
		t.Fatalf("a driver that declares nothing must constrain nothing, got %v", target.Formats)
	}
}

func TestCreateSessionValidation(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	if _, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: nil, Play: true}); err == nil {
		t.Fatal("empty queue accepted")
	}
	if _, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one"}, Index: 3, Play: true}); err == nil {
		t.Fatal("out-of-range index accepted")
	}
	if _, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: "pe-missing", PIDs: []string{"tr-one"}, Play: true}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing endpoint error %v", err)
	}
	if _, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-unknown"}, Play: true}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invisible item error %v", err)
	}
}

func TestSessionReplacesOnSameEndpoint(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	first, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.CreateSession(ctx, "us-bob", "Bob", SessionRequest{EndpointID: epID, PIDs: []string{"tr-two"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Session("us-alice", first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replaced session still resolves: %v", err)
	}
	sessions := svc.Sessions("us-alice")
	if len(sessions) != 1 || sessions[0].ID != second.ID {
		t.Fatalf("sessions after replace: %+v", sessions)
	}
}

func TestDriverEventsAdvanceSession(t *testing.T) {
	svc, sink, driver := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one", "tr-two"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}

	// Position advances within the first entry.
	driver.events <- DriverEvent{At: time.Now(), Playing: true, Index: 0, PositionMS: 30000}
	waitFor(t, func() bool {
		s, err := svc.Session("us-alice", snap.ID)
		return err == nil && s.PositionMS >= 30000
	})

	// The device advances to the second entry: index moves and the
	// first entry is left.
	driver.events <- DriverEvent{At: time.Now(), Playing: true, Index: 1, PositionMS: 0}
	waitFor(t, func() bool {
		s, err := svc.Session("us-alice", snap.ID)
		return err == nil && s.Index == 1
	})
	waitFor(t, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.leaves) == 1 && sink.leaves[0].PID == "tr-one"
	})

	// A fatal event ends the session.
	driver.events <- DriverEvent{At: time.Now(), Fatal: true, Err: errors.New("device gone")}
	waitFor(t, func() bool {
		_, err := svc.Session("us-alice", snap.ID)
		return errors.Is(err, ErrNotFound)
	})
}

// TestShutdownReleasesDevices: a driven device's workers run under the
// group a shutdown waits out, and a device that stays connected never
// ends them itself, so shutting down waited for as long as anything was
// playing. The end of Run's context lets every device go, the way the
// device going offline would, and keeps the listener's place.
func TestShutdownReleasesDevices(t *testing.T) {
	svc, sink, driver := newTestService(t)
	group := svc.cfg.Group
	ctx, cancel := context.WithCancel(context.Background())
	group.Go(ctx, "connect", svc.Run)
	bg := context.Background()
	snap, err := svc.CreateSession(bg, "us-alice", "Alice", SessionRequest{EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-one"}, PositionMS: 20000, Play: true})
	if err != nil {
		t.Fatal(err)
	}

	cancel()
	waitDrained(t, group)
	if !driver.isClosed() {
		t.Fatal("shutdown left the device's driver open")
	}
	driver.mu.Lock()
	stopped := slices.Contains(driver.verbs, "stop")
	driver.mu.Unlock()
	if stopped {
		t.Fatal("shutdown stopped the device rather than letting it go")
	}
	history, err := svc.SessionHistory(bg, "us-alice", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].ID != snap.ID || history[0].PositionMS < 20000 {
		t.Fatalf("history %+v, want the session ended where it was", history)
	}
	sink.mu.Lock()
	checkpointed := slices.Contains(sink.checkpoints, "tr-one")
	sink.mu.Unlock()
	if !checkpointed {
		t.Fatal("shutdown lost the listener's place")
	}

	// Nothing starts on a device afterwards: nothing would let it go.
	late := newFakeDriver()
	lateEp := deviceOnline(t, svc, "cast-dev-2", late)
	if _, err := svc.CreateSession(bg, "us-alice", "Alice", SessionRequest{EndpointID: lateEp, PIDs: []string{"tr-two"}, Play: true}); !errors.Is(err, ErrEndpointOffline) {
		t.Fatalf("a session start after shutdown answered %v, want endpoint offline", err)
	}
	late.mu.Lock()
	loads := len(late.loads)
	late.mu.Unlock()
	if loads != 0 {
		t.Fatal("a session start after shutdown loaded the device")
	}
}

// TestShutdownBeforeRunStillReleasesDevices: a shutdown landing before
// Run's first statement still lets the devices go; Run releases them
// itself when the group will not start a worker under an ended context.
func TestShutdownBeforeRunStillReleasesDevices(t *testing.T) {
	svc, _, driver := newTestService(t)
	if _, err := svc.CreateSession(context.Background(), "us-alice", "Alice", SessionRequest{EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-one"}, Play: true}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := svc.Run(ctx); err != nil {
		t.Fatal(err)
	}
	waitDrained(t, svc.cfg.Group)
	if !driver.isClosed() {
		t.Fatal("a shutdown before Run started left the device's driver open")
	}
}

// TestShutdownWaitsOutSessionStart: a session start a shutdown lands
// in the middle of finishes first, and its session ends like any other.
// Torn down halfway, it would be recorded active with its device let go.
func TestShutdownWaitsOutSessionStart(t *testing.T) {
	svc, _, _ := newTestService(t)
	group := svc.cfg.Group
	ctx, cancel := context.WithCancel(context.Background())
	group.Go(ctx, "connect", svc.Run)
	gate := newLoadGate()
	epID := deviceOnline(t, svc, "cast-dev-2", gate)
	started := make(chan error, 1)
	go func() {
		_, err := svc.CreateSession(context.Background(), "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-two"}, Play: true})
		started <- err
	}()
	gate.waitReached(t)

	cancel()
	waitStopping(t, svc)
	close(gate.proceed)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	waitDrained(t, group)
	if !gate.isClosed() {
		t.Fatal("the started session's driver outlived the shutdown")
	}
	history, err := svc.SessionHistory(context.Background(), "us-alice", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].EndpointID != epID {
		t.Fatalf("history %+v, want the started session ended", history)
	}
}

// TestShutdownWaitsOutTransfer: a transfer a shutdown lands in the
// middle of finishes first, stopping its source, and the session ends
// on the target. Torn down halfway, the source would be let go unstopped
// and play on beside the target.
func TestShutdownWaitsOutTransfer(t *testing.T) {
	svc, _, source := newTestService(t)
	group := svc.cfg.Group
	ctx, cancel := context.WithCancel(context.Background())
	group.Go(ctx, "connect", svc.Run)
	bg := context.Background()
	moving, err := svc.CreateSession(bg, "us-alice", "Alice", SessionRequest{EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-one"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	target := newLoadGate()
	targetEp := deviceOnline(t, svc, "cast-dev-2", target)
	moved := make(chan error, 1)
	go func() {
		_, err := svc.Transfer(bg, "us-alice", moving.ID, targetEp)
		moved <- err
	}()
	target.waitReached(t)

	cancel()
	waitStopping(t, svc)
	close(target.proceed)
	if err := <-moved; err != nil {
		t.Fatal(err)
	}
	waitDrained(t, group)
	source.mu.Lock()
	stopped := slices.Contains(source.verbs, "stop")
	source.mu.Unlock()
	if !stopped {
		t.Fatal("the transfer's source was let go without being stopped")
	}
	if !source.isClosed() || !target.isClosed() {
		t.Fatal("a device driver outlived the shutdown")
	}
	history, err := svc.SessionHistory(bg, "us-alice", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].ID != moving.ID || history[0].EndpointID != targetEp {
		t.Fatalf("history %+v, want the session ended on its target", history)
	}
}

// TestASessionEndedMidTransferBindsNothing: a session that ends while
// its transfer loads the target - an End, its device going offline, that
// device's fatal report - is not brought back by the load landing. The
// transfer answers not-found, and the target is stopped and let go
// rather than left playing a session nothing can reach.
func TestASessionEndedMidTransferBindsNothing(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, svc *Service, sessionID, sourceEp string, source *fakeDriver){
		"ended": func(t *testing.T, svc *Service, sessionID, _ string, _ *fakeDriver) {
			if err := svc.End(context.Background(), "us-alice", sessionID); err != nil {
				t.Fatal(err)
			}
		},
		"source offline": func(_ *testing.T, svc *Service, _, sourceEp string, _ *fakeDriver) {
			svc.EndpointOffline(context.Background(), sourceEp)
		},
		"source died": func(t *testing.T, svc *Service, sessionID, _ string, source *fakeDriver) {
			source.events <- DriverEvent{Fatal: true, Err: errors.New("the device went away")}
			waitFor(t, func() bool {
				_, err := svc.Session("us-alice", sessionID)
				return errors.Is(err, ErrNotFound)
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, _, source := newTestService(t)
			bg := context.Background()
			sourceEp := deviceEndpointID(t, svc, "us-alice")
			moving, err := svc.CreateSession(bg, "us-alice", "Alice", SessionRequest{EndpointID: sourceEp, PIDs: []string{"tr-one"}, Play: true})
			if err != nil {
				t.Fatal(err)
			}
			target := newLoadGate()
			targetEp := deviceOnline(t, svc, "cast-dev-2", target)
			moved := make(chan error, 1)
			go func() {
				_, err := svc.Transfer(bg, "us-alice", moving.ID, targetEp)
				moved <- err
			}()
			target.waitReached(t)
			end(t, svc, moving.ID, sourceEp, source)
			close(target.proceed)

			if err := <-moved; !errors.Is(err, ErrNotFound) {
				t.Fatalf("transfer = %v, want not-found for a session that ended under it", err)
			}
			waitFor(t, func() bool { return target.isClosed() && source.isClosed() })
			target.mu.Lock()
			stopped := slices.Contains(target.verbs, "stop")
			target.mu.Unlock()
			if !stopped {
				t.Fatal("the target was let go still playing the ended session")
			}
			svc.mu.Lock()
			_, bound := svc.byEndpoint[targetEp]
			_, fenced := svc.driverGen[moving.ID]
			svc.mu.Unlock()
			if bound || fenced {
				t.Fatalf("the ended session holds the target (bound %v, driver generation %v)", bound, fenced)
			}
		})
	}
}

// TestASessionEndedMidTransferStopsTheClient: an end landing while a
// client loads the transferred queue leaves the client told to stop,
// rather than playing on a session the server let go.
func TestASessionEndedMidTransferStopsTheClient(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	moving, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-one"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var sent []string
	link := NewClientLink("us-alice", "Alice", "se-us-alice", "Phone", func(v any) bool {
		cmd, ok := v.(wireEndpointCommand)
		if !ok {
			return true
		}
		mu.Lock()
		sent = append(sent, cmd.Verb)
		mu.Unlock()
		if cmd.Verb == "load" {
			if err := svc.End(context.Background(), "us-alice", moving.ID); err != nil {
				t.Error(err)
			}
		}
		svc.HandleCommandResult(cmd.ID, true, "", "")
		return true
	})
	svc.HandleRegister(link, "Phone", true, true)
	phone := clientEndpointID(link.SessionID)

	if _, err := svc.Transfer(ctx, "us-alice", moving.ID, phone); !errors.Is(err, ErrNotFound) {
		t.Fatalf("transfer = %v, want not-found for a session that ended under it", err)
	}
	mu.Lock()
	got := slices.Clone(sent)
	mu.Unlock()
	if !slices.Equal(got, []string{"load", "stop"}) {
		t.Fatalf("the client was sent %v, want its load and then a stop", got)
	}
	svc.mu.Lock()
	_, bound := svc.byEndpoint[phone]
	_, pending := svc.pendingLoads[phone]
	svc.mu.Unlock()
	if bound || pending {
		t.Fatalf("the ended session holds the client (bound %v, load pending %v)", bound, pending)
	}
}

// TestShutdownReleasesDevicesWhileRunRestarts: the release hangs off
// Run's context rather than Run's loop, so a Run that panicked and is
// waiting out its restart when the server stops still lets devices go.
func TestShutdownReleasesDevicesWhileRunRestarts(t *testing.T) {
	svc, _, driver := newTestService(t)
	var trip atomic.Bool
	svc.cfg.Now = func() time.Time {
		if trip.CompareAndSwap(true, false) {
			panic("housekeeping tripped")
		}
		return time.Now()
	}
	group := svc.cfg.Group
	ctx, cancel := context.WithCancel(context.Background())
	group.Go(ctx, "connect", svc.Run)
	if _, err := svc.CreateSession(context.Background(), "us-alice", "Alice", SessionRequest{EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-one"}, Play: true}); err != nil {
		t.Fatal(err)
	}

	// Run's next tick panics, and the group waits a second before
	// restarting it.
	trip.Store(true)
	waitFor(t, func() bool { return !trip.Load() })
	cancel()
	waitDrained(t, group)
	if !driver.isClosed() {
		t.Fatal("shutdown during Run's restart left the device's driver open")
	}
}

// waitStopping waits for the release to begin.
func waitStopping(t *testing.T, svc *Service) {
	t.Helper()
	waitFor(t, func() bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return svc.stopped
	})
}

// deviceOnline registers a cast endpoint driven by d.
func deviceOnline(t *testing.T, svc *Service, key string, d Driver) string {
	t.Helper()
	ep, err := svc.EndpointOnline(context.Background(), KindCast, key, key, "192.0.2.51:8009", true, false,
		func(context.Context) (Driver, error) { return d, nil })
	if err != nil {
		t.Fatal(err)
	}
	return ep.ID
}

// loadGate holds Load until the test lets it land: a device load in
// flight.
type loadGate struct {
	*fakeDriver
	reached, proceed chan struct{}
}

func newLoadGate() *loadGate {
	return &loadGate{fakeDriver: newFakeDriver(), reached: make(chan struct{}, 1), proceed: make(chan struct{})}
}

func (d *loadGate) Load(ctx context.Context, items []MediaItem, index int, positionMS int64, play bool) error {
	select {
	case d.reached <- struct{}{}:
	default:
	}
	<-d.proceed
	return d.fakeDriver.Load(ctx, items, index, positionMS, play)
}

func (d *loadGate) waitReached(t *testing.T) {
	t.Helper()
	select {
	case <-d.reached:
	case <-time.After(3 * time.Second):
		t.Fatal("the load never reached the device")
	}
}

func TestRemoteCommands(t *testing.T) {
	svc, _, driver := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one", "tr-two"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	link := NewClientLink("us-alice", "Alice", "se-controller", "Phone", func(any) bool { return true })

	if _, err := svc.HandleCommand(ctx, link, snap.ID, "pause", CommandArgs{}); err != nil {
		t.Fatal(err)
	}
	pos := int64(42000)
	if _, err := svc.HandleCommand(ctx, link, snap.ID, "seek", CommandArgs{PositionMS: &pos}); err != nil {
		t.Fatal(err)
	}
	vol := 0.5
	if _, err := svc.HandleCommand(ctx, link, snap.ID, "set-volume", CommandArgs{Volume: &vol}); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Session("us-alice", snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Playing {
		t.Fatal("still playing after pause")
	}
	if got.PositionMS != 42000 {
		t.Fatalf("position %d after seek", got.PositionMS)
	}
	if got.Volume == nil || *got.Volume != 0.5 {
		t.Fatalf("volume %+v", got.Volume)
	}
	driver.mu.Lock()
	verbs := append([]string(nil), driver.verbs...)
	seeks := append([]int64(nil), driver.seeks...)
	vols := append([]float64(nil), driver.vols...)
	driver.mu.Unlock()
	if len(verbs) == 0 || verbs[0] != "pause" || len(seeks) != 1 || seeks[0] != 42000 || len(vols) != 1 {
		t.Fatalf("driver calls verbs=%v seeks=%v vols=%v", verbs, seeks, vols)
	}

	// Rate control is flagged off for this endpoint.
	rate := 1.5
	if _, err := svc.HandleCommand(ctx, link, snap.ID, "set-rate", CommandArgs{Rate: &rate}); err == nil {
		t.Fatal("set-rate accepted on a rateControl=false endpoint")
	}

	// next moves to the second entry via a reload.
	if _, err := svc.HandleCommand(ctx, link, snap.ID, "next", CommandArgs{}); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.Session("us-alice", snap.ID)
	if got.Index != 1 {
		t.Fatalf("index %d after next", got.Index)
	}
	// next past the end refuses with repeat off, by the code a controller
	// words in its own language.
	_, err = svc.HandleCommand(ctx, link, snap.ID, "next", CommandArgs{})
	var refused InvalidError
	if !errors.As(err, &refused) || refused.Code != "queue-end" {
		t.Fatalf("next past the end answered %#v, want an InvalidError coded queue-end", err)
	}
}

func TestRepeatReloadFailureSettlesStopped(t *testing.T) {
	svc, _, driver := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one", "tr-two"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	link := NewClientLink("us-alice", "Alice", "se-x", "Phone", func(any) bool { return true })
	repeat := "all"
	if _, err := svc.HandleCommand(ctx, link, snap.ID, "set-repeat", CommandArgs{Repeat: repeat}); err != nil {
		t.Fatal(err)
	}

	// The whole load runs out while the device refuses the repeat
	// reload: the session must settle stopped, never read playing.
	driver.mu.Lock()
	driver.failLoad = true
	driver.mu.Unlock()
	driver.events <- DriverEvent{At: time.Now(), Playing: false, Index: 1, PositionMS: 0, Finished: true}
	waitFor(t, func() bool {
		s, err := svc.Session("us-alice", snap.ID)
		return err == nil && !s.Playing
	})
}

func TestCommandVisibility(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	// Bob can control the session on the shared endpoint.
	bob := NewClientLink("us-bob", "Bob", "se-bob", "Tablet", func(any) bool { return true })
	if _, err := svc.HandleCommand(ctx, bob, snap.ID, "pause", CommandArgs{}); err != nil {
		t.Fatalf("shared-endpoint control refused: %v", err)
	}
	// The other-user snapshot names the owner.
	s, err := svc.Session("us-bob", snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s.OwnerName != "Alice" {
		t.Fatalf("owner name %q", s.OwnerName)
	}
}

// Casting from a device that is playing is a handoff, and the client
// that cannot name its own mirror session - bus down, first report
// unanswered, server restarted - names itself instead.
func TestCreateSessionHandsOffSource(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	link := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(any) bool { return true })
	phone := svc.HandleRegister(link, "Alice's phone", true, true)
	mirror, answer := svc.HandleSessionReport(ctx, link, SessionReport{
		Playing: true, PositionMS: 1000, Index: 0, ItemPids: []string{"tr-one", "tr-two"},
	})
	if !answer || mirror == nil {
		t.Fatal("creating report unanswered")
	}

	speaker := deviceEndpointID(t, svc, "us-alice")
	started, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
		EndpointID:  speaker,
		PIDs:        []string{"tr-one", "tr-two"},
		Index:       1,
		PositionMS:  4000,
		Play:        true,
		Rate:        new(1.5),
		Repeat:      "all",
		Shuffle:     true,
		HandoffFrom: phone,
	})
	if err != nil {
		t.Fatal(err)
	}
	if started.Repeat != "all" || !started.Shuffle {
		t.Fatalf("modes not carried: %+v", started)
	}
	// The rate is not, because this speaker cannot change it. Recording
	// it anyway would run every watcher's scrubber half again too fast:
	// the published position is extrapolated with this number.
	if started.Rate != 1 {
		t.Fatalf("rate recorded on an endpoint that cannot play at it: %v", started.Rate)
	}
	// And the source's session is gone, though nobody could name it.
	if _, err := svc.Session("us-alice", mirror.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("source session survived the handoff: %v", err)
	}
}

// A source with nothing playing is the ordinary case for a controller
// that names itself out of habit: the create succeeds and ends nothing.
func TestCreateHandoffWithoutSession(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	link := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(any) bool { return true })
	phone := svc.HandleRegister(link, "Alice's phone", true, true)

	speaker := deviceEndpointID(t, svc, "us-alice")
	started, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
		EndpointID:  speaker,
		PIDs:        []string{"tr-one"},
		Play:        true,
		HandoffFrom: phone,
	})
	if err != nil {
		t.Fatal(err)
	}
	if started.Rate != 1 || started.Repeat != "off" {
		t.Fatalf("defaults not applied: %+v", started)
	}
	if got := len(svc.Sessions("us-alice")); got != 1 {
		t.Fatalf("sessions after handoff = %d", got)
	}
}

// Naming somebody else's device as the source must not end their
// playback, and naming one the server has forgotten must not refuse the
// music.
func TestHandoffFromSourcesThatAreNotTheCallers(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	bobLink := NewClientLink("us-bob", "Bob", "se-bob", "Bob's phone", func(any) bool { return true })
	bobPhone := svc.HandleRegister(bobLink, "Bob's phone", true, true)
	bobSession, answered := svc.HandleSessionReport(ctx, bobLink, SessionReport{
		Playing: true, Index: 0, ItemPids: []string{"tr-one"},
	})
	if !answered || bobSession == nil {
		t.Fatal("Bob's creating report unanswered")
	}

	speaker := deviceEndpointID(t, svc, "us-alice")
	if _, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
		EndpointID:  speaker,
		PIDs:        []string{"tr-one"},
		Play:        true,
		HandoffFrom: bobPhone,
	}); err != nil {
		t.Fatal(err)
	}
	// Bob's private client endpoint is invisible to Alice, so naming it
	// says nothing to the server about a session it holds - and above
	// all does not end it.
	if _, err := svc.Session("us-bob", bobSession.ID); err != nil {
		t.Fatalf("Alice's handoff ended Bob's session: %v", err)
	}

	// A device endpoint is not a handoff source: only a client can be
	// playing something this call is taking over from, and a shared
	// speaker is a room rather than one person's connection.
	if _, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
		EndpointID:  speaker,
		PIDs:        []string{"tr-one"},
		Play:        true,
		HandoffFrom: speaker,
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("device endpoint accepted as a handoff source: %v", err)
	}
}

// The field exists for the client whose command bus is down - and a
// client whose bus is down is one the server has already dropped, which
// unregisters its endpoint. Refusing the create over that would refuse
// the music in the room in exactly the case the field was added for.
func TestHandoffFromForgottenEndpointStillStarts(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	link := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(any) bool { return true })
	phone := svc.HandleRegister(link, "Alice's phone", true, true)
	svc.OnDisconnect(ctx, link)

	speaker := deviceEndpointID(t, svc, "us-alice")
	started, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
		EndpointID:  speaker,
		PIDs:        []string{"tr-one"},
		Play:        true,
		HandoffFrom: phone,
	})
	if err != nil {
		t.Fatalf("handoff from a dropped endpoint refused the create: %v", err)
	}
	if started.EndpointID != speaker {
		t.Fatalf("unexpected session %+v", started)
	}
}

// The common handoff is phone to laptop, and a client target takes its
// queue over the command bus rather than through a driver: the modes
// have to ride that frame or they are recorded and forgotten.
func TestHandoffToClientCarriesTheModes(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	var loaded wireEndpointCommand
	var target *ClientLink
	target = NewClientLink("us-alice", "Alice", "se-laptop", "Laptop", func(v any) bool {
		cmd, ok := v.(wireEndpointCommand)
		if !ok || cmd.Verb != "load" {
			return true
		}
		loaded = cmd
		svc.HandleCommandResult(cmd.ID, true, "", "")
		return true
	})
	laptop := svc.HandleRegister(target, "Laptop", true, true)

	if _, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
		EndpointID: laptop,
		PIDs:       []string{"tr-one"},
		Play:       true,
		Rate:       new(1.5),
		Repeat:     "all",
	}); err != nil {
		t.Fatal(err)
	}
	if loaded.Rate == nil || *loaded.Rate != 1.5 {
		t.Fatalf("rate not on the load frame: %+v", loaded.Rate)
	}
	if loaded.Repeat != "all" {
		t.Fatalf("repeat not on the load frame: %q", loaded.Repeat)
	}
}

// A routed stop is the end of a mirror session: the client clears its
// queue and forgets the id, so a row left standing here keeps the
// endpoint looking busy and answers every later verb `no-session`.
func TestRoutedStopEndsTheMirrorSession(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	var link *ClientLink
	link = NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(v any) bool {
		if cmd, ok := v.(wireEndpointCommand); ok {
			svc.HandleCommandResult(cmd.ID, true, "", "")
		}
		return true
	})
	svc.HandleRegister(link, "Phone", true, true)
	mirror, _ := svc.HandleSessionReport(ctx, link, SessionReport{
		Playing: true, Index: 0, ItemPids: []string{"tr-one"},
	})
	if mirror == nil {
		t.Fatal("creating report unanswered")
	}

	controller := NewClientLink("us-alice", "Alice", "se-tablet", "Tablet", func(any) bool { return true })
	if _, err := svc.HandleCommand(ctx, controller, mirror.ID, "stop", CommandArgs{}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Session("us-alice", mirror.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the session survived a routed stop: %v", err)
	}
	// And the client can introduce itself again: a report carrying the
	// queue creates a fresh session and is answered with its id.
	svc.cfg.Now = func() time.Time { return time.Now().Add(2 * reportGrace) }
	next, answered := svc.HandleSessionReport(ctx, link, SessionReport{
		Playing: true, Index: 0, ItemPids: []string{"tr-one"},
	})
	if !answered || next == nil || next.ID == mirror.ID {
		t.Fatalf("the client could not re-introduce itself: %+v", next)
	}
}

func TestMirrorSessionLifecycle(t *testing.T) {
	svc, sink, _ := newTestService(t)
	ctx := context.Background()

	var sent []any
	link := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(v any) bool {
		sent = append(sent, v)
		return true
	})
	svc.HandleRegister(link, "Alice's phone", true, true)

	// A creating report without a queue creates nothing, and is told so.
	if snap, answer := svc.HandleSessionReport(ctx, link, SessionReport{Playing: true, PositionMS: 1000, Index: 0}); !answer || !snap.Ended {
		t.Fatalf("queueless creating report answered %+v", snap)
	}
	if got := len(svc.Sessions("us-alice")); got != 0 {
		t.Fatalf("it created %d sessions", got)
	}

	// A creating report with the queue creates the mirror session and
	// answers with the assigned id.
	snap, answer := svc.HandleSessionReport(ctx, link, SessionReport{
		Playing: true, PositionMS: 1000, Index: 0, ItemPids: []string{"tr-one", "tr-two"},
	})
	if !answer || snap == nil {
		t.Fatal("creating report unanswered")
	}
	if snap.Authority != AuthorityMirror || len(snap.Entries) != 2 {
		t.Fatalf("mirror snapshot %+v", snap)
	}
	if snap.QueueVersion == 0 {
		t.Fatal("server queue version not bumped")
	}

	// Steady reports update position without answering.
	if _, answer := svc.HandleSessionReport(ctx, link, SessionReport{Playing: true, PositionMS: 9000, Index: 0}); answer {
		t.Fatal("steady report answered")
	}
	got, err := svc.Session("us-alice", snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PositionMS < 9000 {
		t.Fatalf("position %d", got.PositionMS)
	}

	// The mirror session is invisible to other users (private client
	// endpoint), and its queue mirrors into the sink.
	if got := len(svc.Sessions("us-bob")); got != 0 {
		t.Fatalf("second user sees %d private sessions", got)
	}
	sink.mu.Lock()
	queues := len(sink.queues)
	sink.mu.Unlock()
	if queues != 1 {
		t.Fatalf("queue mirror writes = %d", queues)
	}

	// Disconnect ends the session.
	svc.OnDisconnect(ctx, link)
	if _, err := svc.Session("us-alice", snap.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("mirror session survived disconnect")
	}
}

// A mirror session's row has to keep up with what the client is
// playing, because a crash or a restart never runs the teardown that
// would otherwise write the final position. Without a checkpoint, the
// history entry says whatever the last queue change said - the first
// track at zero - and resuming it starts the album over.
func TestMirrorSessionsCheckpointWhilePlaying(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	link := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(any) bool { return true })
	svc.HandleRegister(link, "Alice's phone", true, true)
	snap, _ := svc.HandleSessionReport(ctx, link, SessionReport{
		Playing: true, Index: 0, ItemPids: []string{"tr-one", "tr-two"},
	})
	if snap == nil {
		t.Fatal("creating report unanswered")
	}

	// Two tracks in, well past what the creating report persisted. A
	// steady report carries no itemPids, so nothing writes the row.
	svc.HandleSessionReport(ctx, link, SessionReport{Playing: true, PositionMS: 42000, Index: 1})

	// The session is live, so its row is active and history is empty;
	// read the checkpoint straight out of the table.
	position := func() (int64, int) {
		t.Helper()
		var state string
		if err := svc.cfg.Store.Reader().QueryRow(
			`SELECT state FROM playback_sessions WHERE id = ?`, snap.ID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		var ps persistedState
		if err := json.Unmarshal([]byte(state), &ps); err != nil {
			t.Fatal(err)
		}
		return ps.PositionMS, ps.Index
	}

	if pos, idx := position(); pos != 0 || idx != 0 {
		t.Fatalf("before a checkpoint the row is the creating report's, got %d/%d", pos, idx)
	}

	svc.checkpointPlaying(ctx)

	if pos, idx := position(); pos != 42000 || idx != 1 {
		t.Errorf("checkpointed position %d/%d, want 42000/1", pos, idx)
	}

	// A paused session is not checkpointed: nothing is moving, and its
	// row was written by whatever stopped it.
	svc.HandleSessionReport(ctx, link, SessionReport{Playing: false, PositionMS: 51000, Index: 1})
	svc.checkpointPlaying(ctx)
	if pos, _ := position(); pos != 42000 {
		t.Errorf("a paused session was checkpointed: %d", pos)
	}
}

func TestReportGraceAfterServerEnd(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	link := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(any) bool { return true })
	svc.HandleRegister(link, "Phone", true, true)
	snap, _ := svc.HandleSessionReport(ctx, link, SessionReport{
		Playing: true, PositionMS: 0, Index: 0, ItemPids: []string{"tr-one"},
	})
	if err := svc.End(ctx, "us-alice", snap.ID); err != nil {
		t.Fatal(err)
	}
	// A stale report inside the grace answers the ended id instead of
	// spawning a ghost.
	got, answer := svc.HandleSessionReport(ctx, link, SessionReport{Playing: true, PositionMS: 500, Index: 0, ItemPids: []string{"tr-one"}})
	if !answer || got == nil || !got.Ended || got.ID != snap.ID {
		t.Fatalf("grace answer %+v answer=%v", got, answer)
	}
	if got := len(svc.Sessions("us-alice")); got != 0 {
		t.Fatalf("%d ghost sessions", got)
	}
}

func TestTransferDeviceKeepsPosition(t *testing.T) {
	svc, _, driver := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	// A second device endpoint to transfer to.
	driver2 := newFakeDriver()
	ep2, err := svc.EndpointOnline(ctx, KindCast, "cast-dev-2", "Bedroom", "192.0.2.51:8009", true, false,
		func(context.Context) (Driver, error) { return driver2, nil })
	if err != nil {
		t.Fatal(err)
	}

	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one", "tr-two"}, PositionMS: 10000, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	moved, err := svc.Transfer(ctx, "us-alice", snap.ID, ep2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if moved.ID != snap.ID {
		t.Fatal("transfer changed the session id")
	}
	if moved.EndpointID != ep2.ID {
		t.Fatalf("endpoint after transfer %s", moved.EndpointID)
	}
	if moved.PositionMS < 10000 {
		t.Fatalf("position lost in transfer: %d", moved.PositionMS)
	}
	load := driver2.lastLoad(t)
	if load.positionMS < 10000 || load.index != 0 {
		t.Fatalf("target load %+v", load)
	}
	// The source device was stopped.
	waitFor(t, func() bool {
		driver.mu.Lock()
		defer driver.mu.Unlock()
		return slices.Contains(driver.verbs, "stop")
	})
	// Transfer to the same endpoint is a no-op.
	again, err := svc.Transfer(ctx, "us-alice", snap.ID, ep2.ID)
	if err != nil || again.EndpointID != ep2.ID {
		t.Fatalf("same-endpoint transfer: %+v err=%v", again, err)
	}
}

func TestTransferAuthTightening(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	// Bob registers a private client endpoint.
	bobLink := NewClientLink("us-bob", "Bob", "se-bob", "Tablet", func(any) bool { return true })
	svc.HandleRegister(bobLink, "Bob's tablet", true, true)
	bobEndpoint := clientEndpointID("se-bob")

	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	// Bob may not move Alice's session onto his private endpoint.
	if _, err := svc.Transfer(ctx, "us-bob", snap.ID, bobEndpoint); !errors.Is(err, ErrForbidden) {
		t.Fatalf("queue steal allowed: %v", err)
	}
}

func TestWatchSemantics(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	var frames sessionFrames
	link := NewClientLink("us-bob", "Bob", "se-bob", "Tablet", frames.send)

	if found, sent := svc.HandleWatch(link, snap.ID); !found || !sent {
		t.Fatalf("watch failed: found=%v sent=%v", found, sent)
	}
	if got := frames.all(); len(got) != 1 || got[0].ID != snap.ID || !slices.Equal(titles(got[0]), []string{"One"}) {
		t.Fatalf("the watch sent %+v, want the session with its queue", got)
	}
	if found, _ := svc.HandleWatch(link, "ps-01BX5ZZKBKACTAV9WEVGEMMVS0"); found {
		t.Fatal("watch of unknown session succeeded")
	}
	if found, sent := svc.HandleWatch(link, ""); !found || !sent {
		t.Fatal("stop watch misbehaved")
	}
	svc.pushPlayingToWatchers()
	if got := frames.all(); len(got) != 1 {
		t.Fatalf("an ended watch still gets frames: %v", describe(got[1:]))
	}

	// A first frame the connection cannot take leaves it unwatched.
	full := NewClientLink("us-bob", "Bob", "se-bob-2", "Phone", func(any) bool { return false })
	if found, sent := svc.HandleWatch(full, snap.ID); !found || sent {
		t.Fatalf("a watch whose frame was refused answers found=%v sent=%v, want found and unsent", found, sent)
	}
	svc.mu.Lock()
	_, watching := svc.watchers[full]
	svc.mu.Unlock()
	if watching {
		t.Fatal("a watch whose first frame never went out is registered")
	}
}

// watch follows sessionID for link and reports whether the watch took.
func watch(svc *Service, link *ClientLink, sessionID string) bool {
	found, sent := svc.HandleWatch(link, sessionID)
	return found && sent
}

// sessionFrames records the session frames a link is sent, in order.
type sessionFrames struct {
	mu  sync.Mutex
	got []wireSession
}

func (f *sessionFrames) send(v any) bool {
	if frame, ok := v.(wireSessionFrame); ok {
		f.mu.Lock()
		f.got = append(f.got, frame.Session)
		f.mu.Unlock()
	}
	return true
}

func (f *sessionFrames) all() []wireSession {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

// titles reads the queue a frame carries, "" for a withheld slot, and
// nil for a frame without one.
func titles(frame wireSession) []string {
	if frame.Entries == nil {
		return nil
	}
	out := make([]string, len(frame.Entries))
	for i, e := range frame.Entries {
		out[i] = e.Title
	}
	return out
}

// describe names each frame's queue, for a failure message.
func describe(frames []wireSession) []string {
	out := make([]string, len(frames))
	for i, frame := range frames {
		out[i] = "no queue"
		if frame.Entries != nil {
			out[i] = fmt.Sprintf("%q", titles(frame))
		}
	}
	return out
}

// lastQueue is the queue the latest frame carrying one names.
func lastQueue(frames []wireSession) []string {
	for _, frame := range slices.Backward(frames) {
		if frame.Entries != nil {
			return titles(frame)
		}
	}
	return nil
}

// stall holds the first call through wait once armed: reached closes as
// that call arrives, and it returns when release is closed. Every other
// call passes straight through.
type stall struct {
	armed            atomic.Bool
	reached, release chan struct{}
}

func newStall(armed bool) *stall {
	s := &stall{reached: make(chan struct{}), release: make(chan struct{})}
	s.armed.Store(armed)
	return s
}

func (s *stall) wait() {
	if s.armed.CompareAndSwap(true, false) {
		close(s.reached)
		<-s.release
	}
}

// hookedResolver is the fake catalog with a hook in front of every
// title read.
type hookedResolver struct {
	*fakeResolver
	before func()
}

func (r hookedResolver) Entries(ctx context.Context, userID string, pids []string) ([]QueueEntry, error) {
	r.before()
	return r.fakeResolver.Entries(ctx, userID, pids)
}

// withholdingTwo is a service whose receivers may not see tr-two, and
// whose first such read waits on st.
func withholdingTwo(st *stall) func(*Config) {
	return func(cfg *Config) {
		cfg.EntriesVisible = func(_ string, pids []string) map[string]bool {
			st.wait()
			out := map[string]bool{}
			for _, pid := range pids {
				out[pid] = pid != "tr-two"
			}
			return out
		}
	}
}

// A watch's first frame is the first one its watcher gets, and it carries
// the queue, as the contract promises. The receiver's view is read off
// the lock, and a tick landing in that read used to reach the link first
// with no queue on it.
func TestAWatchsFirstFrameComesBeforeAnyPush(t *testing.T) {
	st := newStall(true)
	svc, _, _ := newTestService(t, withholdingTwo(st))
	ctx := context.Background()
	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
		EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-one", "tr-two"}, Play: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var frames sessionFrames
	bob := NewClientLink("us-bob", "Bob", "se-bob", "Tablet", frames.send)
	watched := make(chan bool)
	go func() { watched <- watch(svc, bob, snap.ID) }()
	<-st.reached
	svc.pushPlayingToWatchers()
	close(st.release)
	if !<-watched {
		t.Fatal("the watch was refused")
	}
	svc.pushPlayingToWatchers()

	got := frames.all()
	if len(got) == 0 || got[0].Entries == nil {
		t.Fatalf("bob's first frame carries no queue; his frames: %v", describe(got))
	}
	if q := titles(got[0]); !slices.Equal(q, []string{"One", ""}) {
		t.Errorf("the watch's frame reads %q, want One and a withheld slot", q)
	}
	if len(got) != 2 || got[1].Entries != nil {
		t.Errorf("after the watch's frame bob got %v, want one tick without the queue", describe(got[1:]))
	}
}

// A queue replaced while a watch reads the receiver's view still reaches
// the watcher: the watch's frame carries the queue the read covered, and
// a push follows with the current one, to that watcher alone. The read's
// answer used to land last, leaving the watcher on the old queue while
// the server counted the new one delivered.
func TestAWatchCatchesUpWithAQueueReplacedDuringItsRead(t *testing.T) {
	st := newStall(true)
	svc, _, _ := newTestService(t, withholdingTwo(st))
	ctx := context.Background()
	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
		EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-one", "tr-two"}, Play: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var tabletFrames sessionFrames
	tablet := NewClientLink("us-alice", "Alice", "se-tablet", "Tablet", tabletFrames.send)
	if !watch(svc, tablet, snap.ID) {
		t.Fatal("the tablet's watch was refused")
	}
	var frames sessionFrames
	bob := NewClientLink("us-bob", "Bob", "se-bob", "Tablet", frames.send)
	watched := make(chan bool)
	go func() { watched <- watch(svc, bob, snap.ID) }()
	<-st.reached
	alice := NewClientLink("us-alice", "Alice", "se-alice", "Phone", func(any) bool { return true })
	if _, err := svc.HandleCommand(ctx, alice, snap.ID, "set-queue", CommandArgs{ItemPids: []string{"tr-three", "tr-two"}}); err != nil {
		t.Fatal(err)
	}
	close(st.release)
	if !<-watched {
		t.Fatal("the watch was refused")
	}

	got := frames.all()
	if len(got) == 0 || got[0].Entries == nil {
		t.Fatalf("bob's first frame carries no queue; his frames: %v", describe(got))
	}
	if q := lastQueue(got); !slices.Equal(q, []string{"Three", ""}) {
		t.Errorf("bob ends on %q, want the replaced queue: Three and a withheld slot", q)
	}
	if got := tabletFrames.all(); len(got) != 2 {
		t.Errorf("the tablet got %v, want its watch's frame and the queue change's", describe(got))
	}
}

// Two queues set in quick succession reach a watcher in order. Each push
// reads the receiver's view off the lock, and one that finished its read
// after a newer push had gone out used to land last, leaving the watcher
// on the older queue.
func TestAWatcherEndsOnTheNewerOfTwoRacingQueues(t *testing.T) {
	st := newStall(false)
	svc, _, _ := newTestService(t, withholdingTwo(st))
	ctx := context.Background()
	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
		EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-one", "tr-two"}, Play: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var frames sessionFrames
	bob := NewClientLink("us-bob", "Bob", "se-bob", "Tablet", frames.send)
	if !watch(svc, bob, snap.ID) {
		t.Fatal("the watch was refused")
	}

	phone := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(any) bool { return true })
	laptop := NewClientLink("us-alice", "Alice", "se-laptop", "Laptop", func(any) bool { return true })
	st.armed.Store(true)
	first := make(chan error, 1)
	go func() {
		_, err := svc.HandleCommand(ctx, phone, snap.ID, "set-queue", CommandArgs{ItemPids: []string{"tr-three", "tr-two"}})
		first <- err
	}()
	<-st.reached
	if _, err := svc.HandleCommand(ctx, laptop, snap.ID, "set-queue", CommandArgs{ItemPids: []string{"tr-one"}}); err != nil {
		t.Fatal(err)
	}
	close(st.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}

	if q := lastQueue(frames.all()); !slices.Equal(q, []string{"One"}) {
		t.Errorf("bob ends on %q, want the newer queue", q)
	}
}

// A mirror client's new queue goes live with its version, in one step.
// Its titles used to be read after the version had moved, so a tick
// landing in that read published the new version over the old entries,
// and the push that followed left the queue out as unchanged: the watcher
// kept the old one.
func TestAMirrorQueueGoesLiveWithItsVersion(t *testing.T) {
	st := newStall(false)
	svc, _, _ := newTestService(t, func(cfg *Config) {
		cfg.Resolver = hookedResolver{fakeResolver: cfg.Resolver.(*fakeResolver), before: st.wait}
	})
	ctx := context.Background()
	phone := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(any) bool { return true })
	svc.HandleRegister(phone, "Phone", true, true)
	mirror, _ := svc.HandleSessionReport(ctx, phone, SessionReport{Playing: true, ItemPids: []string{"tr-one"}})
	if mirror == nil {
		t.Fatal("the creating report was not answered")
	}
	var frames sessionFrames
	tablet := NewClientLink("us-alice", "Alice", "se-tablet", "Tablet", frames.send)
	if !watch(svc, tablet, mirror.ID) {
		t.Fatal("the watch was refused")
	}

	st.armed.Store(true)
	reported := make(chan struct{})
	go func() {
		defer close(reported)
		svc.HandleSessionReport(ctx, phone, SessionReport{Playing: true, ItemPids: []string{"tr-two", "tr-three"}})
	}()
	<-st.reached
	svc.pushPlayingToWatchers()
	close(st.release)
	<-reported

	if q := lastQueue(frames.all()); !slices.Equal(q, []string{"Two", "Three"}) {
		t.Errorf("the tablet ends on %q, want the reported queue", q)
	}
}

// Pushes reach a watcher in the order they were owed. A push carrying the
// queue reads the receiver's view first, and one owed after it that needed
// no read used to go out ahead of it: the older state landed last, and a
// paused session read as playing until something else changed.
func TestAPushNeverLandsBehindANewerOne(t *testing.T) {
	st := newStall(false)
	svc, _, _ := newTestService(t, withholdingTwo(st))
	ctx := context.Background()
	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
		EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-one", "tr-two"}, Play: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var frames sessionFrames
	bob := NewClientLink("us-bob", "Bob", "se-bob", "Tablet", frames.send)
	if !watch(svc, bob, snap.ID) {
		t.Fatal("the watch was refused")
	}

	phone := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(any) bool { return true })
	laptop := NewClientLink("us-alice", "Alice", "se-laptop", "Laptop", func(any) bool { return true })
	st.armed.Store(true)
	queued := make(chan error, 1)
	go func() {
		_, err := svc.HandleCommand(ctx, phone, snap.ID, "set-queue", CommandArgs{ItemPids: []string{"tr-three", "tr-two"}})
		queued <- err
	}()
	<-st.reached
	if _, err := svc.HandleCommand(ctx, laptop, snap.ID, "pause", CommandArgs{}); err != nil {
		t.Fatal(err)
	}
	close(st.release)
	if err := <-queued; err != nil {
		t.Fatal(err)
	}

	got := frames.all()
	if got[len(got)-1].Playing {
		t.Error("bob's last frame reads playing; the session was paused")
	}
	if q := lastQueue(got); !slices.Equal(q, []string{"Three", ""}) {
		t.Errorf("bob ends on %q, want Three and a withheld slot", q)
	}
}

// A frame the connection could not take is owed again, so the next push
// carries the queue it had. It used to count as delivered: every later
// frame left the queue out, and the watcher kept the old one.
func TestAQueueFrameTheConnectionRefusedIsSentAgain(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
		EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-one"}, Play: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var frames sessionFrames
	var refusing atomic.Bool
	bob := NewClientLink("us-bob", "Bob", "se-bob", "Tablet", func(v any) bool {
		return !refusing.Load() && frames.send(v)
	})
	if !watch(svc, bob, snap.ID) {
		t.Fatal("the watch was refused")
	}

	phone := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(any) bool { return true })
	refusing.Store(true)
	if _, err := svc.HandleCommand(ctx, phone, snap.ID, "set-queue", CommandArgs{ItemPids: []string{"tr-two"}}); err != nil {
		t.Fatal(err)
	}
	refusing.Store(false)
	svc.pushPlayingToWatchers()

	if q := lastQueue(frames.all()); !slices.Equal(q, []string{"Two"}) {
		t.Errorf("bob ends on %q, want the queue of the frame his connection refused", q)
	}
}

// A slow read of one receiver's view holds back that receiver's frame
// alone. Every push in a batch used to wait for every read in it, so one
// slow read delayed frames that need none, the owner's among them.
func TestASlowReadHoldsBackOnlyItsOwnFrame(t *testing.T) {
	st := newStall(false)
	svc, _, _ := newTestService(t, withholdingTwo(st))
	ctx := context.Background()
	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
		EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-one", "tr-two"}, Play: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var bobFrames, tabletFrames sessionFrames
	bob := NewClientLink("us-bob", "Bob", "se-bob", "Tablet", bobFrames.send)
	tablet := NewClientLink("us-alice", "Alice", "se-tablet", "Tablet", tabletFrames.send)
	if !watch(svc, bob, snap.ID) || !watch(svc, tablet, snap.ID) {
		t.Fatal("a watch was refused")
	}

	phone := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(any) bool { return true })
	st.armed.Store(true)
	queued := make(chan error, 1)
	go func() {
		_, err := svc.HandleCommand(ctx, phone, snap.ID, "set-queue", CommandArgs{ItemPids: []string{"tr-three"}})
		queued <- err
	}()
	<-st.reached
	held := lastQueue(tabletFrames.all())
	close(st.release)
	if err := <-queued; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(held, []string{"Three"}) {
		t.Errorf("while bob's view was read the tablet held %q, want the new queue", held)
	}
	if q := lastQueue(bobFrames.all()); !slices.Equal(q, []string{"Three"}) {
		t.Errorf("bob ends on %q, want the new queue", q)
	}
}

// A mirror queue whose titles cannot be read still goes live, as its pids
// without titles. The version used to move over the old entries, so the
// watchers kept the old queue and a transfer would have loaded it.
func TestAMirrorQueueKeepsItsPidsWhenItsTitlesCannotBeRead(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	phone := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(any) bool { return true })
	svc.HandleRegister(phone, "Phone", true, true)
	mirror, _ := svc.HandleSessionReport(ctx, phone, SessionReport{Playing: true, ItemPids: []string{"tr-one"}})
	if mirror == nil {
		t.Fatal("the creating report was not answered")
	}
	// The fake catalog has no tr-gone, so reading this queue's titles fails.
	svc.HandleSessionReport(ctx, phone, SessionReport{Playing: true, ItemPids: []string{"tr-two", "tr-gone"}})

	got, err := svc.Session("us-alice", mirror.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pids := entryPIDs(got.Entries); !slices.Equal(pids, []string{"tr-two", "tr-gone"}) {
		t.Errorf("the session holds %q, want the reported queue", pids)
	}
	if got.QueueVersion == mirror.QueueVersion {
		t.Errorf("the queue version stayed at %d", got.QueueVersion)
	}
}

// A report the checks drop costs no catalog read: titles are read only
// for a report that is kept. A client's first report, racing the routed
// load that installs its session, used to pay for the read and then be
// thrown away.
func TestADroppedReportReadsNoTitles(t *testing.T) {
	var reads atomic.Int32
	svc, _, _ := newTestService(t, func(cfg *Config) {
		cfg.Resolver = hookedResolver{fakeResolver: cfg.Resolver.(*fakeResolver), before: func() { reads.Add(1) }}
	})
	ctx := context.Background()
	during := int32(-1)
	var link *ClientLink
	link = NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(v any) bool {
		cmd, ok := v.(wireEndpointCommand)
		if !ok || cmd.Verb != "load" {
			return true
		}
		before := reads.Load()
		if snap, answer := svc.HandleSessionReport(ctx, link, SessionReport{Playing: true, ItemPids: cmd.ItemPids}); answer || snap != nil {
			t.Error("the report racing the load was answered")
		}
		during = reads.Load() - before
		svc.HandleCommandResult(cmd.ID, true, "", "")
		return true
	})
	phone := svc.HandleRegister(link, "Phone", true, true)
	if _, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: phone, PIDs: []string{"tr-one"}, Play: true}); err != nil {
		t.Fatal(err)
	}
	if during != 0 {
		t.Errorf("the dropped report read the catalog %d times, want none", during)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition never held")
}

// waitDrained fails unless every worker in the group ends promptly.
func waitDrained(t *testing.T, group *supervise.Group) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		group.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the group never drained")
	}
}

// clientLinkAnsweringLoads builds a link that behaves like a real
// player client answering routed loads, optionally firing a racing
// session-report before the command result (the exact interleaving a
// fast client produces).
func clientLinkAnsweringLoads(svc *Service, userID string, raceReport bool) *ClientLink {
	var link *ClientLink
	link = NewClientLink(userID, "User", "se-"+userID, "Phone", func(v any) bool {
		cmd, ok := v.(wireEndpointCommand)
		if !ok || cmd.Verb != "load" {
			return true
		}
		if raceReport {
			svc.HandleSessionReport(context.Background(), link, SessionReport{
				Playing: true, PositionMS: 0, Index: 0, ItemPids: cmd.ItemPids,
			})
		}
		svc.HandleCommandResult(cmd.ID, true, "", "")
		return true
	})
	return link
}

func TestCreateOnClientEndpointNoGhost(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	link := clientLinkAnsweringLoads(svc, "us-alice", true)
	svc.HandleRegister(link, "Phone", true, true)
	epID := clientEndpointID(link.SessionID)

	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	// The racing first report must not have minted a second session:
	// exactly one exists and it is the one the create returned.
	sessions := svc.Sessions("us-alice")
	if len(sessions) != 1 || sessions[0].ID != snap.ID {
		t.Fatalf("ghost session: %+v (created %s)", sessions, snap.ID)
	}
}

func TestTransferToClientFencesStaleDeviceEvents(t *testing.T) {
	svc, _, driver := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one", "tr-two"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	link := clientLinkAnsweringLoads(svc, "us-alice", false)
	svc.HandleRegister(link, "Phone", true, true)
	phone := clientEndpointID(link.SessionID)

	moved, err := svc.Transfer(ctx, "us-alice", snap.ID, phone)
	if err != nil {
		t.Fatal(err)
	}
	// A buffered trailing status from the old cast pump must not
	// clobber the transferred session.
	driver.events <- DriverEvent{At: time.Now(), Playing: true, Index: 1, PositionMS: 55000}
	time.Sleep(150 * time.Millisecond)
	got, err := svc.Session("us-alice", snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Index != moved.Index || got.Authority != AuthorityMirror {
		t.Fatalf("stale device event clobbered the transfer: %+v", got)
	}
	if got.PositionMS >= 55000 {
		t.Fatalf("stale position applied: %d", got.PositionMS)
	}
}

func TestPersistedEndpointsRestoreAtBoot(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	// A second service over the same store (a restart) lists the
	// device immediately, offline and undialable.
	svc2, err := New(ctx, Config{
		Store:    svc.cfg.Store,
		Group:    supervise.NewGroup(nil),
		Resolver: svc.cfg.Resolver,
		Sink:     svc.cfg.Sink,
		Bases:    svc.cfg.Bases,
	})
	if err != nil {
		t.Fatal(err)
	}
	restored := svc2.Endpoints("us-alice")
	found := false
	for _, ep := range restored {
		if ep.ID == epID {
			found = true
			if ep.Online || ep.Kind != KindCast || ep.Name != "Kitchen speaker" {
				t.Fatalf("restored endpoint shape %+v", ep)
			}
		}
	}
	if !found {
		t.Fatalf("persisted endpoint missing after restart: %+v", restored)
	}
	if _, err := svc2.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one"}, Play: true}); !errors.Is(err, ErrEndpointOffline) {
		t.Fatalf("undialable restored endpoint accepted a session: %v", err)
	}
}

// TestBookPartsPlayAsOneEntry is the multi-file audiobook on a device
// endpoint: the device is handed one file per part and steps through
// them itself, and every position that leaves this package is on the
// book's own timeline. Crossing a part is not crossing a track, so
// nothing checkpoints, nothing flushes a listen, and the queue index
// does not move.
func TestBookPartsPlayAsOneEntry(t *testing.T) {
	svc, sink, driver := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"bk-one", "tr-one"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Entries) != 2 {
		t.Fatalf("a book is one entry however many files it has: %+v", snap.Entries)
	}
	load := driver.lastLoad(t)
	if len(load.items) != 4 {
		t.Fatalf("device got %d items, want three book parts plus the track", len(load.items))
	}
	if load.index != 0 || load.positionMS != 0 {
		t.Fatalf("load started at media %d/%dms", load.index, load.positionMS)
	}
	if load.items[3].PID != "tr-one" {
		t.Fatalf("the track follows the parts: %+v", load.items)
	}

	// The device is a second into part two. That is 5s on the book's
	// timeline, and it is still entry zero.
	driver.events <- DriverEvent{At: time.Now(), Playing: true, Index: 1, PositionMS: 1000}
	waitFor(t, func() bool {
		s, err := svc.Session("us-alice", snap.ID)
		return err == nil && s.PositionMS >= 5000
	})
	got, err := svc.Session("us-alice", snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Extrapolated forward from the observation, so a band rather than
	// the instant: what is being pinned is the part offset, not the
	// clock.
	if got.Index != 0 || got.PositionMS < 5000 || got.PositionMS > 5500 {
		t.Fatalf("part two of the book reads as entry %d at %dms, want entry 0 just past 5000", got.Index, got.PositionMS)
	}
	// Still inside part two, far enough along to have a listen worth
	// flushing when the book is finally left.
	driver.events <- DriverEvent{At: time.Now(), Playing: true, Index: 1, PositionMS: 3500}
	waitFor(t, func() bool {
		s, err := svc.Session("us-alice", snap.ID)
		return err == nil && s.PositionMS >= 8500
	})
	sink.mu.Lock()
	checkpoints, listens := len(sink.checkpoints), len(sink.listens)
	sink.mu.Unlock()
	if checkpoints != 0 || listens != 0 {
		t.Fatalf("stepping a part checkpointed %d and flushed %d listens; it is not a track change", checkpoints, listens)
	}

	// A seek inside the loaded part is a seek; a seek into another part
	// is a different file, so the device is reloaded at it.
	link := NewClientLink("us-alice", "Alice", "se-controller", "Phone", func(any) bool { return true })
	inPart := int64(6000)
	if _, err := svc.HandleCommand(ctx, link, snap.ID, "seek", CommandArgs{PositionMS: &inPart}); err != nil {
		t.Fatal(err)
	}
	driver.mu.Lock()
	seeks := append([]int64(nil), driver.seeks...)
	loads := len(driver.loads)
	driver.mu.Unlock()
	if len(seeks) != 1 || seeks[0] != 2000 {
		t.Fatalf("a seek inside the loaded part = %v, want one seek to 2000 within it", seeks)
	}
	if loads != 1 {
		t.Fatalf("a seek inside the loaded part reloaded the device (%d loads)", loads)
	}

	crossPart := int64(10000)
	if _, err := svc.HandleCommand(ctx, link, snap.ID, "seek", CommandArgs{PositionMS: &crossPart}); err != nil {
		t.Fatal(err)
	}
	load = driver.lastLoad(t)
	if load.index != 2 || load.positionMS != 1000 {
		t.Fatalf("seek to 10s of the book loaded media %d at %dms, want part three at 1000", load.index, load.positionMS)
	}
	if got, _ := svc.Session("us-alice", snap.ID); got.PositionMS < crossPart || got.PositionMS > crossPart+500 {
		t.Fatalf("the session reads %dms after a chapter jump, want the book position %d", got.PositionMS, crossPart)
	}

	// next leaves the book for the track, which is the entry change the
	// parts were not.
	if _, err := svc.HandleCommand(ctx, link, snap.ID, "next", CommandArgs{}); err != nil {
		t.Fatal(err)
	}
	load = driver.lastLoad(t)
	if load.index != 3 || load.positionMS != 0 {
		t.Fatalf("next loaded media %d at %dms, want the track at 0", load.index, load.positionMS)
	}
	got, _ = svc.Session("us-alice", snap.ID)
	if got.Index != 1 {
		t.Fatalf("index %d after next, want the track", got.Index)
	}
	sink.mu.Lock()
	flushed := append([]string(nil), sink.listens...)
	sink.mu.Unlock()
	// One listen for the whole book, accumulated across its parts,
	// rather than one per file.
	if len(flushed) != 1 || flushed[0] != "bk-one" {
		t.Fatalf("listens after leaving the book = %v, want one for bk-one", flushed)
	}
}

// TestBookFinishesOnItsOwnTimeline covers the end of the load: the
// device runs out after the last part, and what is written down is the
// book at the book's end rather than a part at a part's end.
func TestBookFinishesOnItsOwnTimeline(t *testing.T) {
	svc, sink, driver := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")

	snap, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"bk-one"}, Play: true})
	if err != nil {
		t.Fatal(err)
	}
	driver.events <- DriverEvent{At: time.Now(), Playing: false, Index: 2, PositionMS: 6000, Finished: true}
	waitFor(t, func() bool {
		s, err := svc.Session("us-alice", snap.ID)
		return err == nil && !s.Playing
	})
	got, err := svc.Session("us-alice", snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PositionMS != 15000 {
		t.Fatalf("the finished book reads %dms, want the whole book's 15000", got.PositionMS)
	}
	waitFor(t, func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return len(sink.leaves) == 1 && sink.leaves[0].PID == "bk-one" && sink.leaves[0].StoodMS == 15000 && sink.leaves[0].Ended
	})
}

// TestProbeRefusesWhatItWouldInterrupt: a probe replaces what a device
// is playing, so the ones it must not run against refuse before
// anything is loaded.
func TestProbeRefusesWhatItWouldInterrupt(t *testing.T) {
	svc, _, driver := newTestService(t)
	ctx := context.Background()
	epID := deviceEndpointID(t, svc, "us-alice")
	media := ProbeMedia{
		Item: func(_ EndpointTarget, base string) MediaItem {
			return MediaItem{PID: "probe", URL: base + "/media/probe.wav", MimeType: "audio/wav"}
		},
	}

	// A live session is somebody listening.
	if _, err := svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one"}, Play: true}); err != nil {
		t.Fatal(err)
	}
	loadsBefore := func() int {
		driver.mu.Lock()
		defer driver.mu.Unlock()
		return len(driver.loads)
	}()
	if _, err := svc.Probe(ctx, "us-alice", epID, media); !errors.Is(err, ErrEndpointBusy) {
		t.Fatalf("probing an endpoint mid-session = %v, want endpoint busy", err)
	}
	if got := func() int {
		driver.mu.Lock()
		defer driver.mu.Unlock()
		return len(driver.loads)
	}(); got != loadsBefore {
		t.Fatal("the refused probe still loaded media over the session")
	}

	// An endpoint that has left the network cannot be dialed.
	if err := svc.End(ctx, "us-alice", svc.Sessions("us-alice")[0].ID); err != nil {
		t.Fatal(err)
	}
	svc.EndpointOffline(ctx, epID)
	if _, err := svc.Probe(ctx, "us-alice", epID, media); !errors.Is(err, ErrEndpointOffline) {
		t.Fatalf("probing an offline endpoint = %v, want endpoint offline", err)
	}
}

// TestProbeOnlyDrivesFetchingEndpoints: a probe measures whether a
// device can fetch this server, so the endpoints that fetch nothing
// are not probe targets at all rather than ones that always pass.
func TestProbeOnlyDrivesFetchingEndpoints(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	link := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(any) bool { return true })
	clientEP := svc.HandleRegister(link, "Phone", true, true)

	_, err := svc.Probe(ctx, "us-alice", clientEP, ProbeMedia{})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("probing a client endpoint = %v, want not found", err)
	}
	if _, err := svc.Probe(ctx, "us-alice", "pe-nothing", ProbeMedia{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("probing an unknown endpoint = %v, want not found", err)
	}
}
