package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/config"
	"github.com/colespringer/waxbin/jobs"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/watch"
	"github.com/colespringer/waxdeck/fixtures"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// watchWait bounds a wait on the watcher: settles and ticks run many
// times slower on a loaded runner than here.
const watchWait = 60 * time.Second

// watchBulkWait bounds a wait that grows with a library's bulk, such as a
// rescan walking a hundred files, which takes minutes on a slow runner
// under the race detector.
const watchBulkWait = 5 * time.Minute

// waitForWatch is waitFor with watchWait.
func waitForWatch(t *testing.T, cond func() bool, what string) {
	t.Helper()
	waitForWatchWithin(t, watchWait, cond, what)
}

// waitForWatchWithin is waitFor with the bound d.
func waitForWatchWithin(t *testing.T, d time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// openWatched opens a service watching roots, with a short settle window
// and tick, its log written to logs (nil for none), and its watcher
// recorded from the start.
func openWatched(t *testing.T, roots []Root, logs io.Writer) (context.Context, *Library, *watchRecord) {
	t.Helper()
	return openWatchedWith(t, roots, logs, nil)
}

// openWatchedWith is openWatched with the configuration changed by mutate.
func openWatchedWith(t *testing.T, roots []Root, logs io.Writer, mutate func(*Config)) (context.Context, *Library, *watchRecord) {
	t.Helper()
	ctx, svc, rec, _ := openWatchedAt(t, t.TempDir(), roots, logs, mutate)
	return ctx, svc, rec
}

// openWatchedAt is openWatchedWith over the data in dataDir, answering
// too what stops the service before the test ends. The watcher is the one
// Open spawns, started once its record is in place, so the record misses
// nothing the watcher does.
func openWatchedAt(t *testing.T, dataDir string, roots []Root, logs io.Writer, mutate func(*Config)) (context.Context, *Library, *watchRecord, func()) {
	t.Helper()
	if logs == nil {
		logs = io.Discard
	}
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	store, err := wdb.Open(ctx, filepath.Join(dataDir, "waxdeck.db"))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	cfg := Config{
		DataDir: dataDir, Roots: roots, WatchLibraries: true,
		WatchSettle: 50 * time.Millisecond, WatchTick: 100 * time.Millisecond, Logger: log,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	watching := cfg.WatchLibraries
	cfg.WatchLibraries = false
	group := supervise.NewGroup(log)
	svc, err := Open(ctx, cfg, store, group)
	if err != nil {
		cancel()
		group.Wait()
		store.Close()
		t.Fatal(err)
	}
	rec := recordWatch(svc)
	if watching {
		group.Go(ctx, "library-watch", svc.Roots.watchLibraries)
	}
	stop := sync.OnceFunc(func() {
		cancel()
		group.Wait()
		svc.Close()
		store.Close()
	})
	t.Cleanup(stop)
	return ctx, svc, rec, stop
}

// watchRecord is what the watcher asked of its engine (a folder, or ""
// for a whole ask, with what it was for) and what the engine scanned (""
// for a whole library), by library.
type watchRecord struct {
	mu      sync.Mutex
	handed  []watchStep
	scanned []watchStep
}

type watchStep struct {
	pid, dir string
	trigger  watch.Trigger
	at       time.Time
}

// recordWatch records svc's watcher from now on.
func recordWatch(svc *Library) *watchRecord {
	r := &watchRecord{}
	handed := func(req watch.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.handed = append(r.handed, watchStep{pid: string(req.LibraryPID), dir: req.SubPath, trigger: req.Trigger, at: time.Now()})
	}
	scanned := func(pid, dir string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.scanned = append(r.scanned, watchStep{pid: pid, dir: dir, at: time.Now()})
	}
	svc.Roots.watchRescanHook.Store(&handed)
	svc.Roots.watchScanHook.Store(&scanned)
	return r
}

// handedWhere answers the folders handed over that match.
func (r *watchRecord) handedWhere(match func(dir string) bool) []watchStep {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []watchStep
	for _, s := range r.handed {
		if s.dir != "" && match(s.dir) {
			out = append(out, s)
		}
	}
	return out
}

// asks counts the whole asks handed over for pid.
func (r *watchRecord) asks(pid string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, s := range r.handed {
		if s.pid == pid && s.dir == "" {
			n++
		}
	}
	return n
}

// asksFor counts the whole asks of pid made for trigger.
func (r *watchRecord) asksFor(pid string, trigger watch.Trigger) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, s := range r.handed {
		if s.pid == pid && s.dir == "" && s.trigger == trigger {
			n++
		}
	}
	return n
}

// scans answers the scans of pid at dir ("" for whole).
func (r *watchRecord) scans(pid, dir string) []watchStep {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []watchStep
	for _, s := range r.scanned {
		if s.pid == pid && s.dir == dir {
			out = append(out, s)
		}
	}
	return out
}

// scanCount is how many scans the engine ran.
func (r *watchRecord) scanCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.scanned)
}

// wholeScanned answers the libraries scanned whole, in order.
func (r *watchRecord) wholeScanned() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, s := range r.scanned {
		if s.dir == "" {
			out = append(out, s.pid)
		}
	}
	return out
}

// awaitCaughtUp waits for the whole scan WaxBin asks of the library pid
// once its watch is armed, the start's catch-up.
func (r *watchRecord) awaitCaughtUp(t *testing.T, pid string) {
	t.Helper()
	waitForWatch(t, func() bool { return len(r.scans(pid, "")) > 0 }, "the library's catch-up scan")
}

// awaitAsked waits for the watcher to have asked n whole scans of pid.
func (r *watchRecord) awaitAsked(t *testing.T, pid string, n int) {
	t.Helper()
	waitForWatch(t, func() bool { return r.asks(pid) >= n }, "the watcher's whole asks")
}

// awaitWatched waits until an event in dir reaches the watcher: it makes
// a fresh folder there at each try until the watcher hands one over.
func awaitWatched(t *testing.T, r *watchRecord, dir string) {
	t.Helper()
	deadline := time.Now().Add(watchWait)
	for {
		probe, err := os.MkdirTemp(dir, "watch-check-")
		if err != nil {
			t.Fatal(err)
		}
		try := time.Now().Add(2 * time.Second)
		for time.Now().Before(try) {
			if len(r.handedWhere(func(d string) bool { return d == probe })) > 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no event in %s reached the watcher", dir)
		}
	}
}

// awaitFolderScanned drops a track into a new folder of the library root
// at pid and waits until the watcher has scanned it: the watcher asks one
// scan at a time, so whatever it asked before is answered by then.
func awaitFolderScanned(t *testing.T, ctx context.Context, svc *Library, rec *watchRecord, root, pid, title string) {
	t.Helper()
	album := filepath.Join(root, title)
	if err := os.Mkdir(album, 0o755); err != nil {
		t.Fatal(err)
	}
	dropTrack(t, album, title)
	waitForTitle(t, ctx, svc, title)
	waitForWatch(t, func() bool { return len(rec.scans(pid, album)) > 0 || len(rec.scans(pid, "")) > 0 },
		"the scan that cataloged "+title+" to end")
}

// tablePID is the library pid the root table holds for the root at path.
func tablePID(t *testing.T, svc *Library, path string) string {
	t.Helper()
	waitForWatch(t, func() bool { _, ok := rootAt(svc, path); return ok }, "the root table to hold "+path)
	r, _ := rootAt(svc, path)
	return r.PID
}

// waitForTitle waits until the catalog holds an item titled title.
func waitForTitle(t *testing.T, ctx context.Context, svc *Library, title string) {
	t.Helper()
	waitForWatch(t, func() bool { return len(itemsTitled(t, ctx, svc, title)) > 0 }, "the watcher cataloging "+title)
}

// itemsTitled answers the catalog's items titled title.
func itemsTitled(t *testing.T, ctx context.Context, svc *Library, title string) []*model.ItemView {
	t.Helper()
	items, err := svc.lib.Query(ctx, query.New(query.EntityItems).Where("title", query.OpIs, title).Build(), "")
	if err != nil {
		return nil
	}
	return items
}

func dropTrack(t *testing.T, dir, title string) {
	t.Helper()
	if _, err := fixtures.Generate(dir, fixtures.Spec{
		Name: strings.ReplaceAll(strings.ToLower(title), " ", "-"), Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": title, "ARTIST": "Watch Ensemble"},
	}); err != nil {
		t.Fatal(err)
	}
}

// watchAdmin is an administrator of a watched service.
func watchAdmin(t *testing.T, ctx context.Context, svc *Library) *UserCtx {
	t.Helper()
	acct, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: "admin", Password: "correct-horse", Roles: []string{"admin"}})
	if err != nil {
		t.Fatal(err)
	}
	uc, err := svc.Grants.UserCtxFor(ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	return uc
}

// testEngine is the engine of the process's first watcher run over r,
// with the start scan on.
func testEngine(r *Roots) watchEngine { return watchEngine{l: r, deferred: &watchDeferred{}} }

// rescanWith asks eng for a rescan of the library pid at dir ("" for
// whole) for trigger, as WaxBin's loop does.
func rescanWith(ctx context.Context, eng watchEngine, pid, dir string, trigger watch.Trigger) (watch.Outcome, error) {
	return eng.Rescan(ctx, watch.Request{LibraryPID: model.PID(pid), SubPath: dir, Trigger: trigger, Triggers: []watch.Trigger{trigger}})
}

// awaitCatalogIdle waits until no catalog job runs.
func awaitCatalogIdle(t *testing.T, ctx context.Context, svc *Library) {
	t.Helper()
	waitForWatch(t, func() bool {
		running, err := svc.Jobs.catalogJobRunning(ctx)
		return err == nil && !running
	}, "the catalog's jobs to end")
}

// gate is a channel a test closes once; its cleanup closes it before the
// service stops, so a failure cannot leave a worker parked on it.
type gate struct {
	ch   chan struct{}
	once sync.Once
}

func newGate(t *testing.T) *gate {
	g := &gate{ch: make(chan struct{})}
	t.Cleanup(g.release)
	return g
}

func (g *gate) release() { g.once.Do(func() { close(g.ch) }) }

func (g *gate) wait() { <-g.ch }

// An album copied into a library root by hand is cataloged by the watcher
// alone, as one scan of its folder once the folder has been quiet for
// the settle window, with no whole scan beyond the start's catch-up.
func TestAnAlbumDroppedInIsCatalogedAsOneScanOfItsFolder(t *testing.T) {
	t.Parallel()
	const settle = time.Second
	lib, staging := t.TempDir(), t.TempDir()
	titles := []string{"Dropped One", "Dropped Two", "Dropped Three"}
	for _, title := range titles {
		dropTrack(t, staging, title)
	}
	ctx, svc, rec := openWatchedWith(t, []Root{{Name: "lib", Path: lib}}, nil, func(c *Config) { c.WatchSettle = settle })
	pid := tablePID(t, svc, lib)
	rec.awaitCaughtUp(t, pid)
	awaitWatched(t, rec, lib)

	album := filepath.Join(lib, "Album")
	if err := os.Mkdir(album, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(staging)
	if err != nil {
		t.Fatal(err)
	}
	var last time.Time
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(staging, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		last = time.Now()
		if err := os.WriteFile(filepath.Join(album, e.Name()), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, title := range titles {
		waitForTitle(t, ctx, svc, title)
	}
	// A scan's items show before it returns, its record only after.
	waitForWatch(t, func() bool { return len(rec.scans(pid, album)) > 0 }, "the album's scan to end")
	scans := rec.scans(pid, album)
	if len(scans) != 1 {
		t.Fatalf("the album's folder was scanned %d times, want once", len(scans))
	}
	if whole := rec.scans(pid, ""); len(whole) != 1 {
		t.Errorf("the library was scanned whole %d times, want only its catch-up", len(whole))
	}
	handed := rec.handedWhere(func(d string) bool { return d == album })
	if len(handed) != 1 {
		t.Fatalf("the album was handed over %d times, want once", len(handed))
	}
	if after := handed[0].at.Sub(last); after < settle {
		t.Errorf("the album was handed over %v after its last write began, want the %v settle out", after, settle)
	}
}

// A folder moved into a root from outside it is cataloged: its files
// raise no event of their own, only the move does.
func TestAFolderMovedInIsCataloged(t *testing.T) {
	t.Parallel()
	lib, outside := t.TempDir(), t.TempDir()
	album := filepath.Join(outside, "Moved Album")
	if err := os.Mkdir(album, 0o755); err != nil {
		t.Fatal(err)
	}
	dropTrack(t, album, "Moved In")
	ctx, svc, rec := openWatched(t, []Root{{Name: "lib", Path: lib}}, nil)
	rec.awaitCaughtUp(t, tablePID(t, svc, lib))
	awaitWatched(t, rec, lib)
	if err := os.Rename(album, filepath.Join(lib, "Moved Album")); err != nil {
		t.Fatal(err)
	}
	waitForTitle(t, ctx, svc, "Moved In")
}

// A root whose folder is not there at the start, a drive mounted later,
// is watched once it is there, without a restart, while the others are
// watched all along.
func TestARootWhoseFolderAppearsLaterIsWatched(t *testing.T) {
	t.Parallel()
	present := t.TempDir()
	later := filepath.Join(t.TempDir(), "later")
	ctx, svc, rec := openWatched(t, []Root{{Name: "lib", Path: present}, {Name: "later", Path: later}}, nil)
	awaitWatched(t, rec, present)
	dropTrack(t, present, "Watched Beside A Gap")
	waitForTitle(t, ctx, svc, "Watched Beside A Gap")

	if err := os.Mkdir(later, 0o755); err != nil {
		t.Fatal(err)
	}
	awaitWatched(t, rec, later)
	dropTrack(t, later, "Dropped Once Mounted")
	waitForTitle(t, ctx, svc, "Dropped Once Mounted")
}

// A library added while the server runs is watched and caught up once its
// watch is armed: one created in the console, after the create's scan,
// and a root the waxbin command line adds with files already in it, which
// only its catch-up scans.
func TestALibraryAddedWhileRunningIsWatched(t *testing.T) {
	t.Parallel()
	ctx, svc, rec := openWatched(t, []Root{{Name: "lib", Path: t.TempDir()}}, nil)
	uc := watchAdmin(t, ctx, svc)

	added := t.TempDir()
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "added", Path: added}); err != nil {
		t.Fatal(err)
	}
	rec.awaitCaughtUp(t, tablePID(t, svc, added))
	awaitWatched(t, rec, added)
	album := filepath.Join(added, "Album")
	if err := os.Mkdir(album, 0o755); err != nil {
		t.Fatal(err)
	}
	dropTrack(t, album, "Dropped Into The New One")
	waitForTitle(t, ctx, svc, "Dropped Into The New One")

	cli := t.TempDir()
	dropTrack(t, cli, "Already There")
	if _, err := svc.lib.AddRoot(ctx, config.Root{Path: cli}); err != nil {
		t.Fatal(err)
	}
	waitForTitle(t, ctx, svc, "Already There")
	awaitWatched(t, rec, cli)
	dropTrack(t, cli, "Dropped After The Command Line")
	waitForTitle(t, ctx, svc, "Dropped After The Command Line")
}

// A file dropped into a root's own folder settles as that folder, which
// is one whole scan of the library, not a folder scan of its root.
func TestAFileInARootsOwnFolderScansTheLibraryWhole(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	ctx, svc, rec := openWatched(t, []Root{{Name: "lib", Path: lib}}, nil)
	pid := tablePID(t, svc, lib)
	rec.awaitCaughtUp(t, pid)
	awaitWatched(t, rec, lib)
	dropTrack(t, lib, "Dropped At The Root")
	waitForTitle(t, ctx, svc, "Dropped At The Root")
	waitForWatch(t, func() bool { return len(rec.scans(pid, "")) >= 2 }, "a whole scan after the catch-up")
	if scoped := rec.scans(pid, lib); len(scoped) != 0 {
		t.Errorf("the root folder was scanned as a folder %d times", len(scoped))
	}
}

// A server started with no library starts its watcher on the first one
// added, having waited for it rather than failed.
func TestAServerStartedWithNoLibraryWatchesItsFirst(t *testing.T) {
	t.Parallel()
	var logged lockedBuffer
	ctx, svc, rec := openWatched(t, nil, &logged)
	uc := watchAdmin(t, ctx, svc)
	first := t.TempDir()
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "first", Path: first}); err != nil {
		t.Fatal(err)
	}
	awaitWatched(t, rec, first)
	dropTrack(t, first, "First Light")
	waitForTitle(t, ctx, svc, "First Light")
	if strings.Contains(logged.String(), "worker failed") {
		t.Fatalf("the watcher failed while it had no library:\n%s", logged.String())
	}
}

// rootHandedOver answers the hand-overs of root's own folder.
func rootHandedOver(rec *watchRecord, root string) []watchStep {
	return rec.handedWhere(func(d string) bool { return filepath.Clean(d) == filepath.Clean(root) })
}

// The managed roots' write probe writes in the root's own folder every
// half hour: it must not wake a scan, which for the root's own folder is
// a whole scan of the library, and it leaves nothing behind.
func TestTheWriteProbeSchedulesNothing(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	ctx, svc, rec := openWatched(t, []Root{{Name: "lib", Path: lib, Managed: true}}, nil)
	awaitWatched(t, rec, lib)
	svc.Roots.probeRoots()
	waitForWatch(t, svc.Roots.rootProbe.idle, "the probe pass to end")
	if w := libraryAt(t, ctx, svc, lib).Writable; w == nil || !*w {
		t.Fatalf("the managed root lists writable %s, want true", said(w))
	}
	// A folder made after the probe settles after anything the probe
	// raised would have; the second one a settle window later still.
	awaitWatched(t, rec, lib)
	awaitWatched(t, rec, lib)
	if handed := rootHandedOver(rec, lib); len(handed) != 0 {
		t.Fatalf("the probe scheduled the root folder %d times", len(handed))
	}
	entries, err := os.ReadDir(lib)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "watch-check-") {
			t.Errorf("the probe left %s in the root", e.Name())
		}
	}
}

// The timed rescan scans every library whole an interval after its last
// whole scan while the watcher runs, and with the interval at zero there
// is none.
func TestTheTimedRescanScansEveryLibraryEachInterval(t *testing.T) {
	t.Parallel()
	t.Run("every interval", func(t *testing.T) {
		t.Parallel()
		one, two := t.TempDir(), t.TempDir()
		_, svc, rec := openWatchedWith(t, []Root{{Name: "one", Path: one}, {Name: "two", Path: two}}, nil,
			func(c *Config) { c.WatchRescan = 300 * time.Millisecond })
		for _, pid := range []string{tablePID(t, svc, one), tablePID(t, svc, two)} {
			waitForWatch(t, func() bool { return len(rec.scans(pid, "")) >= 3 }, "the catch-up and two timed rescans of each library")
			if n := rec.asksFor(pid, watch.TriggerScheduled); n < 2 {
				t.Errorf("%d whole asks made for the schedule, want the two timed rescans", n)
			}
		}
	})
	t.Run("none at zero", func(t *testing.T) {
		t.Parallel()
		if got := (&Roots{}).watchOptions().Interval; got != 0 {
			t.Fatalf("with the rescan at zero WaxBin's interval is %v, want none", got)
		}
		lib := t.TempDir()
		ctx, svc, rec := openWatched(t, []Root{{Name: "lib", Path: lib}}, nil)
		pid := tablePID(t, svc, lib)
		rec.awaitCaughtUp(t, pid)
		for _, title := range []string{"Later One", "Later Two", "Later Three"} {
			awaitFolderScanned(t, ctx, svc, rec, lib, pid, title)
		}
		if n, whole := rec.asks(pid), len(rec.scans(pid, "")); n != 1 || whole != 1 {
			t.Fatalf("%d whole asks and %d whole scans, want only the catch-up", n, whole)
		}
	})
}

// A watcher scan that meets a running scan job (a manual rescan, the
// start's own) answers a held lease, which WaxBin keeps and asks again,
// and scans once the job ends.
func TestAWatcherScanThatMeetsAScanJobAnswersAHeldLease(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	root := filepath.Join(dataDir, "configured")
	writeBulk(t, filepath.Join(root, "Bulk"))
	pid := tablePID(t, svc, root)
	rec := recordWatch(svc)
	eng := testEngine(svc.Roots)
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := rescanWith(ctx, eng, pid, "", watch.TriggerScheduled); !jobs.IsLeaseHeld(err) {
		t.Fatalf("a whole scan beside the scan job = %v, want a held lease", err)
	}
	if n := rec.scanCount(); n != 0 {
		t.Fatalf("%d scans ran beside the scan job", n)
	}
	awaitCatalogIdle(t, ctx, svc)
	if _, err := rescanWith(ctx, eng, pid, "", watch.TriggerScheduled); err != nil {
		t.Fatal(err)
	}
	if got := rec.wholeScanned(); !slices.Equal(got, []string{pid}) {
		t.Fatalf("scanned whole %v, want the library once the job ended", got)
	}
}

// A start whose own scan reached a library hands the watcher no second
// scan of it, while a library that scan found out of reach is asked
// nothing while its folder is missing, and is caught up once it is back.
func TestAStartWhoseScanReachedALibraryHandsTheWatcherNoSecondScan(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	dropTrack(t, lib, "Scanned At The Start")
	away := filepath.Join(t.TempDir(), "away")
	ctx, svc, rec := openWatchedWith(t, []Root{{Name: "lib", Path: lib}, {Name: "away", Path: away}}, nil,
		func(c *Config) { c.ScanOnStart = true })
	pid, awayPID := tablePID(t, svc, lib), tablePID(t, svc, away)
	waitForTitle(t, ctx, svc, "Scanned At The Start")
	waitForWatch(t, func() bool { return libraryAt(t, ctx, svc, away).Unreachable }, "the start's scan listing the missing library unreachable")
	waitForWatch(t, func() bool { return rec.asksFor(pid, watch.TriggerInitial) > 0 }, "the library's catch-up")
	awaitCatalogIdle(t, ctx, svc)
	awaitFolderScanned(t, ctx, svc, rec, lib, pid, "Dropped After The Start")
	if whole := rec.scans(pid, ""); len(whole) != 0 {
		t.Fatalf("the watcher scanned a library the start's scan reached %d times", len(whole))
	}
	if n := rec.asks(awayPID); n != 0 {
		t.Fatalf("the missing library was asked %d whole scans while missing", n)
	}

	staged := filepath.Join(filepath.Dir(away), "staged")
	dropTrack(t, staged, "Back With Its Folder")
	if err := os.Rename(staged, away); err != nil {
		t.Fatal(err)
	}
	waitForTitle(t, ctx, svc, "Back With Its Folder")
	waitForWatch(t, func() bool { return len(rec.scans(awayPID, "")) > 0 }, "the returning library's whole scan to end")
	waitForWatch(t, func() bool { return !libraryAt(t, ctx, svc, away).Unreachable }, "the returning library listed reachable")
	if n := rec.asksFor(awayPID, watch.TriggerFollow); n == 0 {
		t.Errorf("the returning library was caught up by no follow ask")
	}
}

// A start whose own scan covered nothing of a library leaves its catch-up
// to scan: a start scan that could not launch (another catalog job held
// the catalog) or was canceled reached no library.
func TestAStartScanThatCoveredNothingLeavesTheFirstAskToScan(t *testing.T) {
	t.Parallel()
	// open opens a service whose library holds files its start scanned
	// none of.
	open := func(t *testing.T) (context.Context, *Library, *UserCtx, string, *watchRecord) {
		dataDir := t.TempDir()
		ctx, svc, uc, _ := openServiceAt(t, dataDir, nil)
		root := filepath.Join(dataDir, "configured")
		writeBulk(t, filepath.Join(root, "Bulk"))
		return ctx, svc, uc, tablePID(t, svc, root), recordWatch(svc)
	}

	t.Run("could not launch", func(t *testing.T) {
		t.Parallel()
		ctx, svc, _, pid, rec := open(t)
		if _, err := rescanWith(ctx, testEngine(svc.Roots), pid, "", watch.TriggerInitial); err != nil {
			t.Fatal(err)
		}
		if got := rec.wholeScanned(); !slices.Equal(got, []string{pid}) {
			t.Fatalf("scanned whole %v, want the library its start could not scan", got)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc, pid, rec := open(t)
		job, err := svc.Rescan(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		_, jobPID, _ := parseAPIPID(job.PID)
		if _, err := svc.Jobs.CancelFor(ctx, uc, job.PID); err != nil {
			t.Fatal(err)
		}
		waitForWatch(t, func() bool {
			j, err := svc.lib.Job(ctx, jobPID)
			return err == nil && j.State != model.JobRunning
		}, "the start's scan to end")
		if j, err := svc.lib.Job(ctx, jobPID); err != nil || j.State != model.JobCanceled {
			t.Fatalf("the start's scan = %+v (%v), want it canceled", j, err)
		}
		if _, err := rescanWith(ctx, testEngine(svc.Roots), pid, "", watch.TriggerInitial); err != nil {
			t.Fatal(err)
		}
		if got := rec.wholeScanned(); !slices.Equal(got, []string{pid}) {
			t.Fatalf("scanned whole %v, want the library its canceled start left", got)
		}
	})
}

// A catch-up asked just as the start's scan ends is answered by that scan:
// an ask that still found the library unscanned does not scan it again
// once the scan lets go of the catalog.
func TestACatchUpAskedAsTheStartScanEndsRunsNoSecondScan(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	pid := tablePID(t, svc, filepath.Join(dataDir, "configured"))
	rec := recordWatch(svc)
	// Asked without a pause, one ask in a few straddles a scan's end.
	for range 30 {
		eng := watchEngine{l: svc.Roots, since: time.Now(), deferred: &watchDeferred{}}
		if _, err := svc.Rescan(ctx, false); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(watchWait)
		for {
			_, err := rescanWith(ctx, eng, pid, "", watch.TriggerInitial)
			if err == nil {
				break
			}
			if !jobs.IsLeaseHeld(err) || time.Now().After(deadline) {
				t.Fatalf("the catch-up beside the start's scan = %v", err)
			}
		}
		if n := rec.scanCount(); n != 0 {
			t.Fatal("the catch-up scanned a library the start's scan had just reached")
		}
		awaitCatalogIdle(t, ctx, svc)
	}
}

// A start with no startup scan, as on a console-managed install with no
// configured root, scans each library once after its watch is armed.
func TestAConsoleManagedStartScansEachLibraryOnceAfterItsArm(t *testing.T) {
	t.Parallel()
	dataDir, books := t.TempDir(), t.TempDir()
	ctx, svc, _, stop := openWatchedAt(t, dataDir, nil, nil, nil)
	uc := watchAdmin(t, ctx, svc)
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "books", Path: books}); err != nil {
		t.Fatal(err)
	}
	awaitCatalogIdle(t, ctx, svc)
	stop()
	dropTrack(t, books, "Added While Stopped")

	ctx, svc, rec, _ := openWatchedAt(t, dataDir, nil, nil, nil)
	pid := tablePID(t, svc, books)
	waitForTitle(t, ctx, svc, "Added While Stopped")
	rec.awaitCaughtUp(t, pid)
	awaitFolderScanned(t, ctx, svc, rec, books, pid, "Dropped After The Start")
	if whole := rec.scans(pid, ""); len(whole) != 1 {
		t.Fatalf("the library was scanned whole %d times, want once", len(whole))
	}
}

// With the startup scan turned off, the watcher scans no library the
// catalog held before at the start: the operator left them to the scan
// schedule.
func TestTheStartScanTurnedOffScansNothingAtBoot(t *testing.T) {
	t.Parallel()
	dataDir, lib := t.TempDir(), t.TempDir()
	dropTrack(t, lib, "Left To The Schedule")
	roots := []Root{{Name: "lib", Path: lib}}
	registerLibraries(t, dataDir, roots)
	ctx, svc, rec, _ := openWatchedAt(t, dataDir, roots, nil, func(c *Config) { c.ScanOnStartOff = true })
	pid := tablePID(t, svc, lib)
	waitForWatch(t, func() bool { return rec.asksFor(pid, watch.TriggerInitial) > 0 }, "the library's catch-up")
	awaitFolderScanned(t, ctx, svc, rec, lib, pid, "Dropped After The Start")
	if whole := rec.scans(pid, ""); len(whole) != 0 || len(itemsTitled(t, ctx, svc, "Left To The Schedule")) != 0 {
		t.Fatalf("the start's library was scanned whole %d times", len(whole))
	}
}

// With the startup scan turned off, a library first registered at that
// start is scanned by its catch-up: a folder newly added to the configured
// roots, or every library of a catalog a reset made fresh. One the catalog
// held before is left to the schedule.
func TestAStartWithTheScanOffScansALibraryNewAtThatStart(t *testing.T) {
	t.Parallel()

	t.Run("a root added to the configuration", func(t *testing.T) {
		t.Parallel()
		dataDir, old, added := t.TempDir(), t.TempDir(), t.TempDir()
		dropTrack(t, old, "In The Old Library")
		dropTrack(t, added, "In The Added Library")
		registerLibraries(t, dataDir, []Root{{Name: "old", Path: old}})
		ctx, svc, rec, _ := openWatchedAt(t, dataDir, []Root{{Name: "old", Path: old}, {Name: "added", Path: added}}, nil,
			func(c *Config) { c.ScanOnStartOff = true })
		oldPID, addedPID := tablePID(t, svc, old), tablePID(t, svc, added)
		rec.awaitCaughtUp(t, addedPID)
		waitForTitle(t, ctx, svc, "In The Added Library")
		waitForWatch(t, func() bool { return rec.asksFor(oldPID, watch.TriggerInitial) > 0 }, "the old library's catch-up")
		awaitFolderScanned(t, ctx, svc, rec, old, oldPID, "Dropped After The Start")
		if whole := rec.scans(oldPID, ""); len(whole) != 0 || len(itemsTitled(t, ctx, svc, "In The Old Library")) != 0 {
			t.Fatalf("the library the catalog held before was scanned whole %d times", len(whole))
		}
	})

	t.Run("a catalog reset", func(t *testing.T) {
		t.Parallel()
		dataDir, lib := newStaleCatalog(t)
		ctx, svc, rec, _ := openWatchedAt(t, dataDir, []Root{{Name: "lib", Path: lib}}, nil,
			func(c *Config) { c.ScanOnStartOff, c.ResetStaleCatalog = true, true })
		pid := tablePID(t, svc, lib)
		rec.awaitCaughtUp(t, pid)
		waitForTitle(t, ctx, svc, "Amber Waves")
	})
}

// registerLibraries starts and stops a service over dataDir with roots
// configured and nothing scanned, so the next start finds the libraries
// in the catalog already.
func registerLibraries(t *testing.T, dataDir string, roots []Root) {
	t.Helper()
	_, svc, _, stop := openWatchedAt(t, dataDir, roots, nil, func(c *Config) { c.WatchLibraries = false })
	for _, r := range roots {
		tablePID(t, svc, r.Path)
	}
	stop()
}

// With the startup scan turned off, a library whose drive was unplugged
// while the server was down lists unreachable from the start, though no
// scan runs: the watcher's first word of it says so. A library whose
// folder is there lists reachable.
func TestAStartScanTurnedOffListsAMissingLibraryUnreachable(t *testing.T) {
	t.Parallel()
	dataDir, lib, away := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "away")
	roots := []Root{{Name: "lib", Path: lib}, {Name: "away", Path: away}}
	registerLibraries(t, dataDir, roots)
	ctx, svc, rec, _ := openWatchedAt(t, dataDir, roots, nil, func(c *Config) { c.ScanOnStartOff = true })
	pid, awayPID := tablePID(t, svc, lib), tablePID(t, svc, away)
	waitForWatch(t, func() bool { return libraryAt(t, ctx, svc, away).Unreachable }, "the missing library listed unreachable")
	waitForWatch(t, func() bool { return rec.asksFor(pid, watch.TriggerInitial) > 0 }, "the library's catch-up")
	awaitFolderScanned(t, ctx, svc, rec, lib, pid, "Dropped After The Start")
	if libraryAt(t, ctx, svc, lib).Unreachable {
		t.Error("the library whose folder is there lists unreachable")
	}
	if n, m := len(rec.scans(pid, "")), len(rec.scans(awayPID, "")); n != 0 || m != 0 {
		t.Errorf("the libraries were scanned whole %d and %d times, want none", n, m)
	}
	if n := rec.asks(awayPID); n != 0 {
		t.Errorf("the missing library was asked %d whole scans, want none", n)
	}
}

// With the startup scan turned off, a library whose last scan found its
// drive unplugged starts listed unreachable from that scan, and once the
// watcher's first word finds it back (plugged in while the server was
// down) it lists reachable, though no scan runs: a stat is not wrong about
// a folder that was not there.
func TestAStartScanTurnedOffListsALibraryBackAcrossARestartReachable(t *testing.T) {
	t.Parallel()
	dataDir, away := t.TempDir(), filepath.Join(t.TempDir(), "away")
	roots := []Root{{Name: "away", Path: away}}
	ctx, svc, _, stop := openWatchedAt(t, dataDir, roots, nil, func(c *Config) { c.WatchLibraries = false })
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool { return libraryAt(t, ctx, svc, away).Unreachable }, "the rescan listing the missing library unreachable")
	stop()

	// A start reads the last run's scans: the library starts unreachable.
	ctx, svc, _, stop = openWatchedAt(t, dataDir, roots, nil, func(c *Config) { c.WatchLibraries = false })
	if !libraryAt(t, ctx, svc, away).Unreachable {
		t.Fatal("a start did not list the library its last scan found missing unreachable")
	}
	stop()

	if err := os.Mkdir(away, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, svc, rec, _ := openWatchedAt(t, dataDir, roots, nil, func(c *Config) { c.ScanOnStartOff = true })
	pid := tablePID(t, svc, away)
	waitForWatch(t, func() bool { return rec.asksFor(pid, watch.TriggerInitial) > 0 }, "the library's catch-up")
	waitForWatch(t, func() bool { return !libraryAt(t, ctx, svc, away).Unreachable }, "the library back across the restart listed reachable")
	if n := len(rec.scans(pid, "")); n != 0 {
		t.Errorf("the library was scanned whole %d times, want none", n)
	}
}

// A folder that goes away while the server runs lists unreachable at the
// scan that finds it gone, and back from the outage lists reachable and
// is caught up within a tick of its drive coming back.
func TestARootBackFromAnOutageListsReachable(t *testing.T) {
	t.Parallel()
	lib, later := t.TempDir(), filepath.Join(t.TempDir(), "later")
	if err := os.Mkdir(later, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, svc, rec := openWatched(t, []Root{{Name: "lib", Path: lib}, {Name: "later", Path: later}}, nil)
	rec.awaitCaughtUp(t, tablePID(t, svc, lib))
	rec.awaitCaughtUp(t, tablePID(t, svc, later))
	unplugged := filepath.Join(filepath.Dir(later), "unplugged")
	if err := os.Rename(later, unplugged); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool {
		_, err := svc.Rescan(ctx, false)
		return err == nil
	}, "a rescan to start")
	waitForWatch(t, func() bool { return libraryAt(t, ctx, svc, later).Unreachable }, "the scan to find later gone")
	dropTrack(t, unplugged, "Back With The Drive")
	if err := os.Rename(unplugged, later); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool { return !libraryAt(t, ctx, svc, later).Unreachable }, "later listed reachable")
	waitForTitle(t, ctx, svc, "Back With The Drive")
}

// A folder renamed inside a watched library while the watcher runs is
// followed: its files keep their items, at the new path. On Windows this
// is also the rename of a folder above a watched one, which a watch held
// open on every folder would refuse.
func TestAFolderRenamedWhileWatchedIsFollowed(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	album := filepath.Join(lib, "Artist", "Album")
	if err := os.MkdirAll(album, 0o755); err != nil {
		t.Fatal(err)
	}
	dropTrack(t, album, "Kept Through A Rename")
	ctx, svc, rec := openWatched(t, []Root{{Name: "lib", Path: lib}}, nil)
	rec.awaitCaughtUp(t, tablePID(t, svc, lib))
	awaitWatched(t, rec, album)
	before := itemsTitled(t, ctx, svc, "Kept Through A Rename")
	if len(before) != 1 {
		t.Fatalf("%d items before the rename, want one", len(before))
	}
	renamed := filepath.Join(lib, "Renamed")
	if err := os.Rename(filepath.Join(lib, "Artist"), renamed); err != nil {
		t.Fatalf("renaming a folder above a watched one: %v", err)
	}
	waitForWatch(t, func() bool {
		items := itemsTitled(t, ctx, svc, "Kept Through A Rename")
		return len(items) == 1 && items[0].PID == before[0].PID && items[0].State == model.StatePresent &&
			strings.HasPrefix(items[0].DisplayPath, renamed+string(filepath.Separator))
	}, "the item followed to the renamed folder")
	awaitWatched(t, rec, filepath.Join(renamed, "Album"))
	dropTrack(t, filepath.Join(renamed, "Album"), "Dropped After The Rename")
	waitForTitle(t, ctx, svc, "Dropped After The Rename")
}

// scanJobsOf answers the catalog's scan jobs of the library pid, newest
// first.
func scanJobsOf(t *testing.T, ctx context.Context, svc *Library, pid string) []*model.Job {
	t.Helper()
	jobs, err := svc.lib.Jobs(ctx, reachSeedWindow)
	if err != nil {
		t.Fatal(err)
	}
	var out []*model.Job
	for _, j := range jobs {
		if j.Kind == "scan" && string(j.TargetPID) == pid {
			out = append(out, j)
		}
	}
	return out
}

// bulkCount tracks are enough that a first scan of them is still running
// when a test acts.
const bulkCount = 150

// writeBulk writes bulkCount tracks into dir.
func writeBulk(t *testing.T, dir string) {
	t.Helper()
	for _, spec := range bulkTracks("Bulk", 0, bulkCount) {
		if _, err := fixtures.Generate(dir, spec); err != nil {
			t.Fatal(err)
		}
	}
}

// awaitTimedRescan asks the timed rescan of the library pid of eng on a
// goroutine, as WaxBin's loop does at each interval, of a service whose
// start scan is off over a library the catalog held before, once the
// start's own ask (which that answers with no scan) came, and waits
// until the rescan runs, answering its job and the call's answer: the job
// is the running scan job the library did not already have, so a scan of
// a folder a test started first is not taken for it. The library's files
// are new to the catalog, so the rescan runs long enough to meet a
// person's change.
func awaitTimedRescan(t *testing.T, ctx context.Context, svc *Library, rec *watchRecord, eng watchEngine, pid string) (model.PID, <-chan error) {
	t.Helper()
	rec.awaitAsked(t, pid, 1)
	earlier := map[model.PID]bool{}
	for _, j := range scanJobsOf(t, ctx, svc, pid) {
		earlier[j.PID] = true
	}
	answer, done := make(chan error, 1), make(chan struct{})
	t.Cleanup(func() { <-done })
	go func() {
		defer close(done)
		_, err := rescanWith(ctx, eng, pid, "", watch.TriggerScheduled)
		answer <- err
	}()
	var rescan model.PID
	waitForWatch(t, func() bool {
		for _, j := range scanJobsOf(t, ctx, svc, pid) {
			if !earlier[j.PID] && j.State == model.JobRunning {
				rescan = j.PID
				break
			}
		}
		return rescan != ""
	}, "the timed rescan to start")
	return rescan, answer
}

// A person's delete while the timed rescan runs goes ahead: the rescan
// steps aside as a held lease, which WaxBin keeps and asks again, is not
// logged as a failure, and scans once asked again.
func TestADeleteWhileTheTimedRescanRunsGoesAhead(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	doomedDir := filepath.Join(lib, "Doomed")
	dropTrack(t, doomedDir, "Deleted Mid Rescan")
	writeBulk(t, filepath.Join(lib, "Bulk"))
	dataDir, roots := t.TempDir(), []Root{{Name: "lib", Path: lib, Managed: true}}
	registerLibraries(t, dataDir, roots)
	var logged lockedBuffer
	ctx, svc, rec, _ := openWatchedAt(t, dataDir, roots, &logged,
		func(c *Config) { c.WatchRescan, c.ScanOnStartOff = time.Hour, true })
	pid := tablePID(t, svc, lib)
	uc := watchAdmin(t, ctx, svc)
	eng := testEngine(svc.Roots)
	if _, err := rescanWith(ctx, eng, pid, doomedDir, watch.TriggerLive); err != nil {
		t.Fatal(err)
	}
	doomed := itemsTitled(t, ctx, svc, "Deleted Mid Rescan")
	if len(doomed) != 1 {
		t.Fatalf("%d items from the doomed folder's scan, want one", len(doomed))
	}
	rescan, answer := awaitTimedRescan(t, ctx, svc, rec, eng, pid)
	began := time.Now()
	if _, err := svc.Tools.DeleteItems(ctx, uc, []string{apiPID(PrefixTrack, doomed[0].PID)}, "trash", false); err != nil {
		t.Fatalf("delete during the timed rescan = %v (kind %q), want it done", err, KindOf(err))
	}
	t.Logf("the delete went ahead %v after the rescan started", time.Since(began))
	if _, err := os.Stat(string(doomed[0].Path)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the deleted track is still in its folder (%v)", err)
	}
	if err := <-answer; !jobs.IsLeaseHeld(err) {
		t.Fatalf("the rescan the delete met answered %v, want a held lease", err)
	}
	if j, err := svc.lib.Job(ctx, rescan); err != nil || j.State != model.JobCanceled {
		t.Fatalf("the rescan the delete met = %+v (%v), want it canceled", j, err)
	}
	if _, err := rescanWith(ctx, eng, pid, "", watch.TriggerScheduled); err != nil {
		t.Fatalf("the rescan asked again = %v", err)
	}
	if len(rec.wholeScanned()) == 0 || len(itemsTitled(t, ctx, svc, fmt.Sprintf("Bulk %04d", bulkCount-1))) != 1 {
		t.Fatal("the rescan asked again did not scan the library to its end")
	}
	for line := range strings.Lines(logged.String()) {
		// WaxBin warns of an index load the cancel cut short.
		known := strings.Contains(line, "could not preload file index") && strings.Contains(line, "context canceled")
		if strings.Contains(line, "level=WARN") && !known {
			t.Fatalf("the canceled rescan was warned of:\n%s", logged.String())
		}
	}
	listed, err := svc.Jobs.List(ctx, uc, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range listed {
		if j.Kind == "scan" && (j.State == string(model.JobCanceled) || j.State == string(model.JobFailed)) {
			t.Fatalf("the jobs list shows a scan %s", j.State)
		}
	}
}

// While a person's change holds the watcher, a folder's scan and a whole
// scan each answer a held lease and scan nothing, and each scans once the
// hold is let go.
func TestTheWatcherStartsNoScanWhileAChangeHoldsIt(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	r := svc.Roots
	root := filepath.Join(dataDir, "configured")
	pid := tablePID(t, svc, root)
	album := filepath.Join(root, "Album")
	dropTrack(t, album, "Held Back")
	rec := recordWatch(svc)
	eng := testEngine(r)
	release := r.holdWatcher()
	for _, dir := range []string{album, ""} {
		if _, err := rescanWith(ctx, eng, pid, dir, watch.TriggerLive); !jobs.IsLeaseHeld(err) {
			t.Fatalf("a scan of %q while held = %v, want a held lease", dir, err)
		}
	}
	if n := rec.scanCount(); n != 0 || len(itemsTitled(t, ctx, svc, "Held Back")) != 0 {
		t.Fatalf("%d scans ran while a change held the watcher", n)
	}
	release()
	if _, err := rescanWith(ctx, eng, pid, album, watch.TriggerLive); err != nil {
		t.Fatal(err)
	}
	if _, err := rescanWith(ctx, eng, pid, "", watch.TriggerLive); err != nil {
		t.Fatal(err)
	}
	if len(itemsTitled(t, ctx, svc, "Held Back")) != 1 || len(rec.scans(pid, album)) != 1 || !slices.Equal(rec.wholeScanned(), []string{pid}) {
		t.Fatal("what was held back was not scanned once the hold was let go")
	}
}

// A book tool's check of a book loose at an in-place library's root
// probes the root's own folder under the name the watcher ignores: it
// hands the watcher no scan of the root folder, which is a whole scan of
// the library, and makes no trash folder. A root that will not take a
// file still refuses the tool.
func TestABookToolsProbeOfALibraryRootSchedulesNothing(t *testing.T) {
	t.Parallel()
	skipWithoutUnwritablePaths(t)
	lib := t.TempDir()
	if _, err := fixtures.GenerateChapteredBook(lib); err != nil {
		t.Fatal(err)
	}
	ctx, svc, rec := openWatched(t, []Root{{Name: "books", Path: lib}}, nil)
	uc := watchAdmin(t, ctx, svc)
	rec.awaitCaughtUp(t, tablePID(t, svc, lib))
	book, _ := theToolBook(t, svc)
	svc.Tools.SetFlowJobs(newFakeBookEngine(t))
	// The run stops after its check before the trash, which would take the
	// source out of the root.
	errStop := errors.New("stopped before the trash")
	svc.Tools.toolStepHook = func(step string) error {
		if step == "trashing" {
			return errStop
		}
		return nil
	}
	awaitWatched(t, rec, lib)
	trash := filepath.Join(lib, model.TrashDirName)
	if _, err := os.Stat(trash); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the library holds a trash folder before any tool ran (%v)", err)
	}

	if err := os.Chmod(lib, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lib, 0o755) })
	if _, err := svc.Tools.StartBookSplit(ctx, uc, apiPID(PrefixBook, book), false); KindOf(err) != KindStorageUnwritable {
		t.Fatalf("split in a root that takes no file = %v, want storage-unwritable", err)
	}
	if err := os.Chmod(lib, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Tools.StartBookSplit(ctx, uc, apiPID(PrefixBook, book), false); err != nil {
		t.Fatal(err)
	}
	if err := attempt(t, ctx, svc, 1); !errors.Is(err, errStop) {
		t.Fatalf("the split's run = %v, want it past its own checks", err)
	}
	// A folder made after the run's check settles after anything its probe
	// raised would have; the second one a settle window later still.
	awaitWatched(t, rec, lib)
	awaitWatched(t, rec, lib)
	if handed := rootHandedOver(rec, lib); len(handed) != 0 {
		t.Fatalf("the tool's probes scheduled the root folder %d times", len(handed))
	}
	if _, err := os.Stat(trash); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the tool's probes made a trash folder (%v)", err)
	}
}

// With no startup scan (a console-managed install), a library whose drive
// was unplugged across a restart lists unreachable from the watcher's
// first word of it, and once its folder is back with a track it is
// scanned whole and listed reachable within a tick.
func TestALibraryMissingAtTheStartListsUnreachable(t *testing.T) {
	t.Parallel()
	later := filepath.Join(t.TempDir(), "later")
	ctx, svc, rec := openWatched(t, []Root{{Name: "lib", Path: t.TempDir()}, {Name: "later", Path: later}}, nil)
	pid := tablePID(t, svc, later)
	waitForWatch(t, func() bool { return libraryAt(t, ctx, svc, later).Unreachable }, "the missing library listed unreachable")
	missing := len(rec.scans(pid, ""))
	staged := filepath.Join(filepath.Dir(later), "staged")
	dropTrack(t, staged, "Back After A Restart")
	if err := os.Rename(staged, later); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool { return !libraryAt(t, ctx, svc, later).Unreachable }, "later listed reachable")
	waitForTitle(t, ctx, svc, "Back After A Restart")
	waitForWatch(t, func() bool { return len(rec.scans(pid, "")) > missing }, "the returning library's whole scan")
}

// A library's type changed while its timed rescan runs starts its own
// scan: a change away from Books needs that forced read, which the timed
// rescan is not.
func TestAMediaChangeWhileTheTimedRescanRunsStartsItsScan(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	writeBulk(t, lib)
	dataDir, roots := t.TempDir(), []Root{{Name: "lib", Path: lib}}
	registerLibraries(t, dataDir, roots)
	ctx, svc, rec, _ := openWatchedAt(t, dataDir, roots, nil,
		func(c *Config) { c.WatchRescan, c.ScanOnStartOff = time.Hour, true })
	pid := tablePID(t, svc, lib)
	uc := watchAdmin(t, ctx, svc)
	rescan, answer := awaitTimedRescan(t, ctx, svc, rec, testEngine(svc.Roots), pid)
	info, err := svc.Roots.SetLibraryMedia(ctx, uc, apiPID(PrefixLibrary, model.PID(pid)), "music")
	if err != nil || !info.ScanStarted {
		t.Fatalf("media change during the timed rescan = scan started %v (%v), want its scan started", info.ScanStarted, err)
	}
	if err := <-answer; !jobs.IsLeaseHeld(err) {
		t.Fatalf("the rescan the change met answered %v, want a held lease", err)
	}
	if j, err := svc.lib.Job(ctx, rescan); err != nil || j.State != model.JobCanceled {
		t.Fatalf("the rescan the change met = %+v (%v), want it canceled", j, err)
	}
}

// A hold taken while a watcher scan runs cancels it, and the scan answers
// a held lease, which WaxBin keeps: asked again once the hold is let go,
// it scans the folder to its end.
func TestAHoldMidScanAnswersAHeldLease(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	r := svc.Roots
	root := filepath.Join(dataDir, "configured")
	pid := tablePID(t, svc, root)
	slow := filepath.Join(root, "Bulk")
	writeBulk(t, slow)
	rec := recordWatch(svc)
	eng := testEngine(r)
	answer := make(chan error, 1)
	go func() {
		_, err := rescanWith(ctx, eng, pid, slow, watch.TriggerLive)
		answer <- err
	}()
	var job model.PID
	waitForWatch(t, func() bool {
		jobs := scanJobsOf(t, ctx, svc, pid)
		if len(jobs) > 0 && jobs[0].State == model.JobRunning {
			job = jobs[0].PID
		}
		return job != ""
	}, "the folder's scan to start")
	began := time.Now()
	release := r.holdWatcher()
	if waited := time.Since(began); waited >= watchYieldWait {
		t.Fatalf("the hold waited %v for the scan to stop, want it under %v", waited, watchYieldWait)
	}
	if err := <-answer; !jobs.IsLeaseHeld(err) {
		t.Fatalf("the scan the hold met answered %v, want a held lease", err)
	}
	if j, err := svc.lib.Job(ctx, job); err != nil || j.State != model.JobCanceled {
		t.Fatalf("the scan the hold met = %+v (%v), want it canceled", j, err)
	}
	if n := rec.scanCount(); n != 0 {
		t.Fatalf("%d scans finished after the hold, want none", n)
	}
	release()
	if _, err := rescanWith(ctx, eng, pid, slow, watch.TriggerLive); err != nil {
		t.Fatal(err)
	}
	if len(itemsTitled(t, ctx, svc, fmt.Sprintf("Bulk %04d", bulkCount-1))) != 1 {
		t.Fatal("the folder was not scanned to its end once the hold was let go")
	}
}

// A hand-off landing while the watcher scans (a live restore while a
// returning drive is caught up) turns the next whole scan away as a held
// lease, which WaxBin keeps: asked again once the hand-off ended, it
// scans.
func TestAWholeAskAHandOffCutsShortScansOnceItEnds(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	second := filepath.Join(dataDir, "second")
	if err := os.Mkdir(second, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, svc, _, _ := openServiceAt(t, dataDir, func(c *Config) {
		c.Roots = append(c.Roots, Root{Name: "second", Path: second})
	})
	r := svc.Roots
	one, two := tablePID(t, svc, filepath.Join(dataDir, "configured")), tablePID(t, svc, second)
	dropTrack(t, second, "Behind The Hand-Off")
	awaitCatalogIdle(t, ctx, svc)
	var once sync.Once
	handOff := func(string, string) {
		once.Do(func() {
			if err := svc.lib.BeginMaintenance(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	r.watchScanHook.Store(&handOff)
	eng := testEngine(r)
	if _, err := rescanWith(ctx, eng, one, "", watch.TriggerFollow); err != nil {
		t.Fatal(err)
	}
	if _, err := rescanWith(ctx, eng, two, "", watch.TriggerFollow); !jobs.IsLeaseHeld(err) {
		t.Fatalf("a whole scan during the hand-off = %v, want a held lease", err)
	}
	if err := svc.lib.EndMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	if len(itemsTitled(t, ctx, svc, "Behind The Hand-Off")) != 0 {
		t.Fatal("the library the hand-off cut was scanned during it")
	}
	waitForWatch(t, func() bool { return !svc.Maintenance() }, "the hand-off to end")
	awaitCatalogIdle(t, ctx, svc)
	if _, err := rescanWith(ctx, eng, two, "", watch.TriggerFollow); err != nil {
		t.Fatal(err)
	}
	if len(itemsTitled(t, ctx, svc, "Behind The Hand-Off")) != 1 {
		t.Fatal("the library the hand-off cut was not scanned once it ended")
	}
}

// The start's catch-up of a library a whole scan already covered still
// scans while an ask of it was turned away this run, a folder not scanned
// since or a whole ask, since WaxBin forgets the asks it kept for a
// library once its whole ask is answered. With nothing turned away, or a
// folder turned away and scanned since, the same catch-up is answered with
// no scan.
func TestACatchUpScansWhenItsLibraryHasADeferredAsk(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	root := filepath.Join(dataDir, "configured")
	writeBulk(t, filepath.Join(root, "Bulk"))
	album := filepath.Join(root, "Album")
	dropTrack(t, album, "Dropped During The Start")
	pid := tablePID(t, svc, root)
	rec := recordWatch(svc)
	eng := testEngine(svc.Roots)
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := rescanWith(ctx, eng, pid, album, watch.TriggerLive); !jobs.IsLeaseHeld(err) {
		t.Fatalf("a folder's scan beside the scan job = %v, want a held lease", err)
	}
	awaitCatalogIdle(t, ctx, svc)
	if _, ended := svc.lib.Scanned(model.PID(pid)); ended.IsZero() {
		t.Fatal("the scan job did not cover the library")
	}
	if _, err := rescanWith(ctx, eng, pid, "", watch.TriggerInitial); err != nil {
		t.Fatal(err)
	}
	if got := rec.wholeScanned(); !slices.Equal(got, []string{pid}) {
		t.Fatalf("scanned whole %v, want the catch-up of a library with a folder turned away", got)
	}
	if eng.deferred.any(model.PID(pid)) {
		t.Fatal("the whole scan left what was turned away recorded")
	}
	if _, err := rescanWith(ctx, eng, pid, "", watch.TriggerInitial); err != nil {
		t.Fatal(err)
	}
	if got := rec.wholeScanned(); len(got) != 1 {
		t.Fatalf("scanned whole %v, want a covered catch-up with nothing turned away answered with no scan", got)
	}

	// A folder turned away and scanned since leaves nothing for the
	// catch-up: WaxBin's retry answered it. Forced, as the next is, so that
	// a job over files it knows is still running when it is asked beside.
	if _, err := svc.Rescan(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err := rescanWith(ctx, eng, pid, album, watch.TriggerLive); !jobs.IsLeaseHeld(err) {
		t.Fatalf("a folder's scan beside the second scan job = %v, want a held lease", err)
	}
	awaitCatalogIdle(t, ctx, svc)
	if _, err := rescanWith(ctx, eng, pid, album, watch.TriggerLive); err != nil {
		t.Fatal(err)
	}
	if _, err := rescanWith(ctx, eng, pid, "", watch.TriggerInitial); err != nil {
		t.Fatal(err)
	}
	if got := rec.wholeScanned(); len(got) != 1 {
		t.Fatalf("scanned whole %v, want a catch-up whose turned-away folder scanned since answered with no scan", got)
	}

	// A whole ask turned away, other than a catch-up, has the catch-up scan.
	eng = testEngine(svc.Roots)
	if _, err := svc.Rescan(ctx, true); err != nil {
		t.Fatal(err)
	}
	if _, err := rescanWith(ctx, eng, pid, "", watch.TriggerFollow); !jobs.IsLeaseHeld(err) {
		t.Fatalf("a follow ask beside the third scan job = %v, want a held lease", err)
	}
	awaitCatalogIdle(t, ctx, svc)
	if _, err := rescanWith(ctx, eng, pid, "", watch.TriggerInitial); err != nil {
		t.Fatal(err)
	}
	if got := rec.wholeScanned(); len(got) != 2 {
		t.Fatalf("scanned whole %v, want the catch-up of a library whose follow ask was turned away", got)
	}
}

// WaxBin folds a catch-up it kept into the next whole ask it makes, a
// scheduled one or the whole ask its kept folders collapse into, which
// then asks for the catch-up: one made after folders were turned away
// scans, so none of them is lost.
func TestAScheduledAskCarryingAKeptCatchUpStillScansDeferredFolders(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (context.Context, *Library, string, string, *watchRecord, watchEngine) {
		dataDir := t.TempDir()
		ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
		root := filepath.Join(dataDir, "configured")
		writeBulk(t, filepath.Join(root, "Bulk"))
		pid := tablePID(t, svc, root)
		return ctx, svc, root, pid, recordWatch(svc), testEngine(svc.Roots)
	}

	t.Run("a folder turned away", func(t *testing.T) {
		t.Parallel()
		ctx, svc, root, pid, rec, eng := open(t)
		album := filepath.Join(root, "Album")
		dropTrack(t, album, "Dropped During The Start")
		if _, err := svc.Rescan(ctx, false); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{"", album} {
			trigger := watch.TriggerInitial
			if dir != "" {
				trigger = watch.TriggerLive
			}
			if _, err := rescanWith(ctx, eng, pid, dir, trigger); !jobs.IsLeaseHeld(err) {
				t.Fatalf("an ask of %q beside the scan job = %v, want a held lease", dir, err)
			}
		}
		awaitCatalogIdle(t, ctx, svc)
		if _, err := rescanWith(ctx, eng, pid, "", watch.TriggerInitial); err != nil {
			t.Fatal(err)
		}
		if got := rec.wholeScanned(); !slices.Equal(got, []string{pid}) {
			t.Fatalf("scanned whole %v, want the scheduled ask carrying the catch-up to scan", got)
		}
	})

	t.Run("more folders than WaxBin keeps", func(t *testing.T) {
		t.Parallel()
		ctx, svc, root, pid, rec, eng := open(t)
		release := svc.Roots.holdWatcher()
		if _, err := rescanWith(ctx, eng, pid, "", watch.TriggerInitial); !jobs.IsLeaseHeld(err) {
			t.Fatalf("the catch-up while held = %v, want a held lease", err)
		}
		// WaxBin keeps 128 folders of a root, and past that the root whole.
		for i := range 129 {
			dir := filepath.Join(root, fmt.Sprintf("Folder %03d", i))
			if _, err := rescanWith(ctx, eng, pid, dir, watch.TriggerLive); !jobs.IsLeaseHeld(err) {
				t.Fatalf("a folder's scan while held = %v, want a held lease", err)
			}
		}
		release()
		if _, err := svc.Rescan(ctx, false); err != nil {
			t.Fatal(err)
		}
		awaitCatalogIdle(t, ctx, svc)
		if _, err := rescanWith(ctx, eng, pid, "", watch.TriggerInitial); err != nil {
			t.Fatal(err)
		}
		if got := rec.wholeScanned(); !slices.Equal(got, []string{pid}) {
			t.Fatalf("scanned whole %v, want the whole ask the kept folders collapsed into to scan", got)
		}
	})
}

// The start's catch-up is answered with no scan when a whole scan reached
// the library since the watcher run began (the process's first run counts
// any), or with the start scan turned off. A run started again, and every
// other ask, scans.
func TestTheStartCatchUpIsAnsweredByAWholeScanSinceTheRunBegan(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	r := svc.Roots
	root := filepath.Join(dataDir, "configured")
	album := filepath.Join(root, "Album")
	dropTrack(t, album, "Caught Up")
	pid := tablePID(t, svc, root)
	rec := recordWatch(svc)
	// scansOf answers how many scans one ask of eng ran.
	scansOf := func(eng watchEngine, dir string, trigger watch.Trigger) int {
		t.Helper()
		before := rec.scanCount()
		if _, err := rescanWith(ctx, eng, pid, dir, trigger); err != nil {
			t.Fatal(err)
		}
		return rec.scanCount() - before
	}
	first := testEngine(r)
	if n := scansOf(first, "", watch.TriggerInitial); n != 1 {
		t.Fatalf("the catch-up of a library no whole scan reached ran %d scans, want one", n)
	}
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	awaitCatalogIdle(t, ctx, svc)
	if n := scansOf(first, "", watch.TriggerInitial); n != 0 {
		t.Fatalf("the first run's catch-up after a whole scan ran %d scans, want none", n)
	}
	again := watchEngine{l: r, since: time.Now(), deferred: &watchDeferred{}}
	if n := scansOf(again, "", watch.TriggerInitial); n != 1 {
		t.Fatalf("the catch-up of a run started after the last whole scan ran %d scans, want one", n)
	}
	off := watchEngine{l: r, skipInitial: true, deferred: &watchDeferred{}}
	if n := scansOf(off, "", watch.TriggerInitial); n != 0 {
		t.Fatalf("the catch-up with the start scan turned off ran %d scans, want none", n)
	}
	for name, eng := range map[string]watchEngine{"first": first, "off": off} {
		for _, trigger := range []watch.Trigger{watch.TriggerFollow, watch.TriggerScheduled} {
			if n := scansOf(eng, "", trigger); n != 1 {
				t.Errorf("%s: a whole ask for %s ran %d scans, want one", name, trigger, n)
			}
		}
		if n := scansOf(eng, album, watch.TriggerLive); n != 1 {
			t.Errorf("%s: a folder's ask ran %d scans, want one", name, n)
		}
	}
}

// A watcher scan of a library whose folder stands empty where the catalog
// knows files (a NAS mount point whose volume did not mount) tells WaxBin
// the root is out of reach, which holds it from further asks until it
// holds something. Nothing is marked missing and the library lists
// unreachable.
func TestAWatcherScanTellsWaxBinItsRootStandsEmpty(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	root := filepath.Join(dataDir, "configured")
	album := filepath.Join(root, "Album")
	dropTrack(t, album, "On The Volume")
	pid := tablePID(t, svc, root)
	eng := testEngine(svc.Roots)
	if out, err := rescanWith(ctx, eng, pid, "", watch.TriggerFollow); err != nil || out.OutOfReach != nil {
		t.Fatalf("the scan of the mounted volume = %+v (%v), want it reached", out, err)
	}
	if err := os.RemoveAll(album); err != nil {
		t.Fatal(err)
	}
	out, err := rescanWith(ctx, eng, pid, "", watch.TriggerScheduled)
	if err != nil {
		t.Fatal(err)
	}
	if out.OutOfReach == nil {
		t.Fatal("the scan of the empty mount point told WaxBin it reached the root")
	}
	if items := itemsTitled(t, ctx, svc, "On The Volume"); len(items) != 1 || items[0].State != model.StatePresent {
		t.Fatalf("the empty mount point's track = %+v, want it kept present", items)
	}
	if !libraryAt(t, ctx, svc, root).Unreachable {
		t.Fatal("the library whose folder stands empty lists reachable")
	}
}

// The engine answers WaxBin's schedule with every whole scan that reached
// a library, whatever ran it: a scan job's, the watcher's own. A folder's
// scan is no whole scan.
func TestTheEngineSeesEveryWholeScanAsScanned(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	root := filepath.Join(dataDir, "configured")
	album := filepath.Join(root, "Album")
	dropTrack(t, album, "Stamped")
	pid := model.PID(tablePID(t, svc, root))
	eng := testEngine(svc.Roots)
	began := time.Now()
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	awaitCatalogIdle(t, ctx, svc)
	scanBegan, at := eng.Scanned(pid)
	if !scanBegan.After(began) || !at.After(scanBegan) {
		t.Fatalf("the scan job's whole scan is seen from %v to %v, want both after %v", scanBegan, at, began)
	}
	if _, err := rescanWith(ctx, eng, string(pid), album, watch.TriggerLive); err != nil {
		t.Fatal(err)
	}
	if _, got := eng.Scanned(pid); !got.Equal(at) {
		t.Fatalf("a folder's scan moved the last whole scan to %v from %v", got, at)
	}
	if _, err := rescanWith(ctx, eng, string(pid), "", watch.TriggerScheduled); err != nil {
		t.Fatal(err)
	}
	if _, got := eng.Scanned(pid); !got.After(at) {
		t.Fatalf("the watcher's whole scan is seen at %v, want after %v", got, at)
	}
}

// The process's first watcher run waits for the start scan's launch, so
// its catch-ups meet that scan's lease rather than take the catalog from
// it.
func TestTheFirstWatcherWaitsForTheStartScansLaunch(t *testing.T) {
	t.Parallel()
	ctx, svc, _, _ := openServiceAt(t, t.TempDir(), func(c *Config) { c.WatchSettle, c.WatchTick = 50*time.Millisecond, 100*time.Millisecond })
	r := svc.Roots
	r.startLaunched = make(chan struct{})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = r.watchLibraries(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	time.Sleep(300 * time.Millisecond)
	if r.watcher.Load() != nil {
		t.Fatal("the watcher started before the start scan's launch settled")
	}
	r.startupScanLaunched()
	waitForWatch(t, func() bool { return r.watcher.Load() != nil }, "the watcher to start once the launch settled")
}

// A watcher started again (the supervisor restarting it after a panic)
// catches every library up, though the start scan covered them for the
// first run.
func TestAWatcherStartedAgainCatchesEveryLibraryUp(t *testing.T) {
	t.Parallel()
	one, two := t.TempDir(), t.TempDir()
	dropTrack(t, one, "On One")
	dropTrack(t, two, "On Two")
	ctx, svc, rec := openWatchedWith(t, []Root{{Name: "one", Path: one}, {Name: "two", Path: two}}, nil,
		func(c *Config) { c.ScanOnStart, c.WatchLibraries = true, false })
	r := svc.Roots
	pids := []string{tablePID(t, svc, one), tablePID(t, svc, two)}
	run := func() (stop func()) {
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = r.watchLibraries(runCtx)
		}()
		stop = sync.OnceFunc(func() {
			cancel()
			<-done
		})
		t.Cleanup(stop)
		return stop
	}

	stop := run()
	for _, pid := range pids {
		waitForWatch(t, func() bool { return rec.asksFor(pid, watch.TriggerInitial) > 0 }, "the first run's catch-up of each library")
	}
	awaitCatalogIdle(t, ctx, svc)
	awaitFolderScanned(t, ctx, svc, rec, one, pids[0], "Dropped In The First Run")
	if got := rec.wholeScanned(); len(got) != 0 {
		t.Fatalf("the first run scanned %v whole, want none: the start scan covered them", got)
	}
	stop()

	run()
	for _, pid := range pids {
		waitForWatch(t, func() bool { return len(rec.scans(pid, "")) > 0 }, "the second run's catch-up of each library")
	}
	awaitFolderScanned(t, ctx, svc, rec, two, pids[1], "Dropped In The Second Run")
	for _, pid := range pids {
		if n := len(rec.scans(pid, "")); n != 1 {
			t.Errorf("the second run scanned %s whole %d times, want once", pid, n)
		}
	}
}

// An analyze pass takes no part of the catalog's file lease, so a folder
// dropped while it runs is scanned at once, not when it ends: a library's
// first enrichment or the nightly analyze can run for hours.
func TestAnAnalyzePassDoesNotHoldTheWatcherBack(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	root := filepath.Join(dataDir, "configured")
	writeBulk(t, filepath.Join(root, "Bulk"))
	pid := tablePID(t, svc, root)
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	awaitCatalogIdle(t, ctx, svc)
	album := filepath.Join(root, "Album")
	dropTrack(t, album, "Dropped During Analysis")
	pass, err := svc.lib.StartAnalyze(ctx, waxbin.AnalyzeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rescanWith(ctx, testEngine(svc.Roots), pid, album, watch.TriggerLive); err != nil {
		t.Fatalf("a folder's scan during the analyze pass = %v", err)
	}
	if len(itemsTitled(t, ctx, svc, "Dropped During Analysis")) != 1 {
		t.Fatal("the folder dropped during the analyze pass was not cataloged")
	}
	if j, err := svc.lib.Job(ctx, pass); err != nil || j.State != model.JobRunning {
		t.Fatalf("the analyze pass = %+v (%v) by the folder's scan's end, want it still running", j, err)
	}
}

// reachOf is the reach record of the library pid.
func reachOf(svc *Library, pid string) reachAt {
	r := &svc.Roots.rootReach
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byLib[model.PID(pid)]
}

// startWatchWith starts the watcher of a service opened with
// WatchLibraries off, running onAsk at each of its asks after the record
// rec holds it.
func startWatchWith(ctx context.Context, svc *Library, onAsk func(watch.Request)) {
	prev := svc.Roots.watchRescanHook.Load()
	hook := func(req watch.Request) {
		(*prev)(req)
		onAsk(req)
	}
	svc.Roots.watchRescanHook.Store(&hook)
	svc.Roots.workers.Go(ctx, "library-watch", svc.Roots.watchLibraries)
}

// seedEmptyLibrary leaves in dataDir a catalog whose library at lib knows
// a track and whose last scan found its folder empty, as a mount point
// looks whose volume did not mount.
func seedEmptyLibrary(t *testing.T, dataDir, lib string) {
	t.Helper()
	album := filepath.Join(lib, "Album")
	dropTrack(t, album, "On The Volume")
	ctx, svc, _, stop := openWatchedAt(t, dataDir, []Root{{Name: "volume", Path: lib}}, nil, func(c *Config) { c.WatchLibraries = false })
	pid := tablePID(t, svc, lib)
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	waitForTitle(t, ctx, svc, "On The Volume")
	awaitCatalogIdle(t, ctx, svc)
	if err := os.RemoveAll(album); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool { return reachOf(svc, pid).reason == model.RootEmpty }, "the rescan finding the folder empty")
	stop()
}

// A watched library whose folder goes away lists unreachable as gone from
// the watcher's look alone, with no scan asked, and lists reachable once
// the folder is back. Every account hears of each.
func TestAReachWordListsALibraryWithoutAScan(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	lib := filepath.Join(parent, "lib")
	if err := os.Mkdir(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, svc, rec := openWatched(t, []Root{{Name: "lib", Path: lib}}, nil)
	uc := watchAdmin(t, ctx, svc)
	pid := tablePID(t, svc, lib)
	rec.awaitCaughtUp(t, pid)
	asked := rec.asks(pid)
	before := markers(t, ctx, svc, uc.ID, eventLibraries, "")
	unplugged := filepath.Join(parent, "unplugged")
	if err := os.Rename(lib, unplugged); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool { return libraryAt(t, ctx, svc, lib).Unreachable }, "the library whose folder went listed unreachable")
	if n := rec.asks(pid); n != asked {
		t.Fatalf("the watcher asked %d whole scans of the library whose folder went", n-asked)
	}
	if got := reachOf(svc, pid).reason; got != model.RootGone {
		t.Errorf("the library whose folder went is out of reach as %q, want gone", got)
	}
	waitForWatch(t, func() bool { return markers(t, ctx, svc, uc.ID, eventLibraries, "") > before }, "every account hearing the library went")
	gone := markers(t, ctx, svc, uc.ID, eventLibraries, "")
	if err := os.Rename(unplugged, lib); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool { return !libraryAt(t, ctx, svc, lib).Unreachable }, "the library whose folder is back listed reachable")
	waitForWatch(t, func() bool { return markers(t, ctx, svc, uc.ID, eventLibraries, "") > gone }, "every account hearing the library is back")
}

// A library whose drive is unplugged during a rescan of every library,
// after the rescan walked it, stays listed unreachable once the rescan
// ends: the rescan's word of it dates from the rescan's start, so it never
// lands over the watcher's later look, and while the drive stays away
// nothing tells the record again.
func TestALibraryUnpluggedDuringARescanOfEveryLibraryStaysUnreachable(t *testing.T) {
	parent := t.TempDir()
	a, b := filepath.Join(parent, "a"), filepath.Join(parent, "b")
	dropTrack(t, filepath.Join(a, "Album"), "On The Drive")
	// Enough tracks for the rescan to still be walking b when the watcher's
	// next tick lists a unreachable, with a wide margin.
	// The test runs alone since it depends on that window.
	for _, spec := range bulkTracks("Slow", 0, 100) {
		if _, err := fixtures.Generate(filepath.Join(b, "Bulk"), spec); err != nil {
			t.Fatal(err)
		}
	}
	// With the start scan off the start's catch-ups of libraries the
	// catalog held before scan nothing, so b's files are new to the
	// rescan, which takes a while over them.
	dataDir, roots := t.TempDir(), []Root{{Name: "a", Path: a}, {Name: "b", Path: b}}
	registerLibraries(t, dataDir, roots)
	ctx, svc, rec, _ := openWatchedAt(t, dataDir, roots, nil, func(c *Config) { c.ScanOnStartOff = true })
	pidA, pidB := tablePID(t, svc, a), tablePID(t, svc, b)
	rec.awaitAsked(t, pidA, 1)
	rec.awaitAsked(t, pidB, 1)
	waitForWatch(t, func() bool { return reachOf(svc, pidA).atNS != 0 }, "the watcher's first word of a")
	_, beforeA := svc.lib.Scanned(model.PID(pidA))
	_, beforeB := svc.lib.Scanned(model.PID(pidB))
	// The feed notes a scan's reach before it hands the job to this hook.
	var settledMu sync.Mutex
	settled := map[model.PID]bool{}
	hook := func(j *model.Job, done bool) {
		settledMu.Lock()
		defer settledMu.Unlock()
		settled[j.PID] = true
	}
	svc.Jobs.jobFinishedHook.Store(&hook)
	t.Cleanup(func() { svc.Jobs.jobFinishedHook.Store(nil) })

	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	var job *model.Job
	waitForWatch(t, func() bool {
		jobs, err := svc.lib.Jobs(ctx, reachSeedWindow)
		if err != nil {
			return false
		}
		for _, j := range jobs {
			if j.Kind == "scan" && j.TargetPID == "" {
				job = j
				return true
			}
		}
		return false
	}, "the rescan of every library to start")
	waitForWatch(t, func() bool {
		_, ended := svc.lib.Scanned(model.PID(pidA))
		return ended.After(beforeA)
	}, "the rescan walking a")
	if _, ended := svc.lib.Scanned(model.PID(pidB)); ended.After(beforeB) {
		t.Fatal("setup: the rescan walked b before a")
	}

	if err := os.Rename(a, filepath.Join(parent, "unplugged")); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool { return libraryAt(t, ctx, svc, a).Unreachable }, "the watcher's look listing a unreachable")
	if j, err := svc.lib.Job(ctx, job.PID); err != nil || j.State != model.JobRunning {
		t.Fatalf("setup: the rescan ended before the look (%+v, %v)", j, err)
	}
	waitForWatchWithin(t, watchBulkWait, func() bool {
		j, err := svc.lib.Job(ctx, job.PID)
		return err == nil && j.State != model.JobRunning
	}, "the rescan to end")
	waitForWatchWithin(t, watchBulkWait, func() bool {
		settledMu.Lock()
		defer settledMu.Unlock()
		return settled[job.PID]
	}, "the job feed reading the rescan")

	// A second of the watcher's ticks, which tell the record nothing new.
	time.Sleep(time.Second)
	if _, err := os.Stat(a); err == nil {
		t.Fatal("setup: a is back")
	}
	if got := reachOf(svc, pidA); !libraryAt(t, ctx, svc, a).Unreachable {
		t.Fatalf("a, unplugged, lists reachable once the rescan of every library ended: record %+v", got)
	}
}

// A library whose last scan found its folder empty starts the next run
// with the startup scan off still listed empty: the watcher's first look,
// a stat an empty mount point passes, does not lift it, and the catch-up
// that scans it finds it empty again.
func TestAnEmptyLibraryStaysEmptyAcrossARestartWithTheStartScanOff(t *testing.T) {
	t.Parallel()
	dataDir, lib := t.TempDir(), filepath.Join(t.TempDir(), "volume")
	seedEmptyLibrary(t, dataDir, lib)

	ctx, svc, rec, _ := openWatchedAt(t, dataDir, []Root{{Name: "volume", Path: lib}}, nil,
		func(c *Config) { c.ScanOnStartOff, c.WatchLibraries = true, false })
	pid := tablePID(t, svc, lib)
	var mu sync.Mutex
	var atCatchUp []reachAt
	startWatchWith(ctx, svc, func(req watch.Request) {
		if req.LibraryPID == model.PID(pid) && req.SubPath == "" && req.Trigger == watch.TriggerInitial {
			mu.Lock()
			atCatchUp = append(atCatchUp, reachOf(svc, pid))
			mu.Unlock()
		}
	})
	rec.awaitCaughtUp(t, pid)
	mu.Lock()
	seen := slices.Clone(atCatchUp)
	mu.Unlock()
	if len(seen) == 0 || !seen[0].unreachable || seen[0].reason != model.RootEmpty {
		t.Fatalf("the library at its catch-up = %+v, want it still listed empty past the first look", seen)
	}
	if got := reachOf(svc, pid); !got.unreachable || got.reason != model.RootEmpty {
		t.Fatalf("the library after its catch-up = %+v, want it listed empty", got)
	}
	if !libraryAt(t, ctx, svc, lib).Unreachable {
		t.Fatal("the library whose folder stands empty lists reachable")
	}
}

// With the startup scan off, a library whose last scan found its folder
// empty is still scanned at the start: a folder that is still empty
// stays listed empty and is asked nothing more while it stays so, and
// one filled while the server was down lists reachable.
func TestAStartWithTheScanOffScansALibrarySeededEmpty(t *testing.T) {
	t.Parallel()
	const interval = 200 * time.Millisecond
	// restart starts again over dataDir with the startup scan off and the
	// timed rescan every rescan, and answers once the library's catch-up
	// scanned it.
	restart := func(t *testing.T, dataDir, lib string, rescan time.Duration) (context.Context, *Library, *watchRecord, string) {
		ctx, svc, rec, _ := openWatchedAt(t, dataDir, []Root{{Name: "volume", Path: lib}}, nil,
			func(c *Config) { c.ScanOnStartOff, c.WatchRescan = true, rescan })
		pid := tablePID(t, svc, lib)
		rec.awaitCaughtUp(t, pid)
		if n := rec.asks(pid); n != 1 || rec.asksFor(pid, watch.TriggerInitial) != 1 {
			t.Fatalf("the library was scanned whole after %d asks, want its catch-up's alone", n)
		}
		return ctx, svc, rec, pid
	}

	t.Run("still empty", func(t *testing.T) {
		t.Parallel()
		dataDir, lib := t.TempDir(), filepath.Join(t.TempDir(), "volume")
		seedEmptyLibrary(t, dataDir, lib)
		ctx, svc, rec, pid := restart(t, dataDir, lib, interval)
		asked := rec.asks(pid)
		for range 6 {
			time.Sleep(interval)
			if got := reachOf(svc, pid); !got.unreachable || got.reason != model.RootEmpty {
				t.Fatalf("the empty library = %+v, want it listed empty", got)
			}
		}
		if n := rec.asks(pid); n != asked {
			t.Fatalf("the empty library was asked %d more whole scans while it stayed empty", n-asked)
		}
		if !libraryAt(t, ctx, svc, lib).Unreachable {
			t.Fatal("the library whose folder stands empty lists reachable")
		}
	})

	t.Run("filled while down", func(t *testing.T) {
		t.Parallel()
		dataDir, lib := t.TempDir(), filepath.Join(t.TempDir(), "volume")
		seedEmptyLibrary(t, dataDir, lib)
		dropTrack(t, filepath.Join(lib, "Mounted"), "On The Mounted Volume")
		ctx, svc, _, _ := restart(t, dataDir, lib, 0)
		waitForWatch(t, func() bool { return !libraryAt(t, ctx, svc, lib).Unreachable }, "the filled library listed reachable")
		waitForTitle(t, ctx, svc, "On The Mounted Volume")
	})
}

// A NAS share whose volume did not mount at the start (an fstab nofail
// mount point standing empty) lists unreachable as empty from the start's
// scan, is asked no whole scan while it stays empty, and once the volume
// is mounted is caught up and lists reachable. It never flaps between the
// watcher's looks and the scans' words.
func TestAnEmptyMountPointIsAskedNothingUntilItHoldsSomething(t *testing.T) {
	t.Parallel()
	const interval = 200 * time.Millisecond
	dataDir, lib := t.TempDir(), filepath.Join(t.TempDir(), "volume")
	album := filepath.Join(lib, "Album")
	dropTrack(t, album, "On The Volume")
	roots := []Root{{Name: "volume", Path: lib}}
	ctx, svc, _, stop := openWatchedAt(t, dataDir, roots, nil, func(c *Config) { c.WatchLibraries = false })
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	waitForTitle(t, ctx, svc, "On The Volume")
	awaitCatalogIdle(t, ctx, svc)
	stop()
	if err := os.RemoveAll(album); err != nil {
		t.Fatal(err)
	}

	// The watcher starts once the start's scan is noted, as it does where
	// that scan of an empty mount point ends before the watch is armed.
	ctx, svc, rec, _ := openWatchedAt(t, dataDir, roots, nil,
		func(c *Config) { c.ScanOnStart, c.WatchRescan, c.WatchLibraries = true, interval, false })
	pid := tablePID(t, svc, lib)
	listedEmpty, flapped := false, false
	watchFlaps := func() {
		got := reachOf(svc, pid)
		switch {
		case got.unreachable && got.reason == model.RootEmpty:
			listedEmpty = true
		case listedEmpty:
			flapped = true
		}
	}
	waitForWatch(t, func() bool { watchFlaps(); return listedEmpty }, "the start's scan listing the empty mount point empty")
	var mu sync.Mutex
	var atCatchUp []reachAt
	startWatchWith(ctx, svc, func(req watch.Request) {
		if req.LibraryPID == model.PID(pid) && req.SubPath == "" && req.Trigger == watch.TriggerInitial {
			mu.Lock()
			atCatchUp = append(atCatchUp, reachOf(svc, pid))
			mu.Unlock()
		}
	})
	waitForWatch(t, func() bool { watchFlaps(); return len(rec.scans(pid, "")) > 0 }, "the catch-up of the empty mount point")
	mu.Lock()
	for _, got := range atCatchUp {
		if !got.unreachable || got.reason != model.RootEmpty {
			flapped = true
		}
	}
	mu.Unlock()
	asked := rec.asks(pid)
	for range 30 {
		time.Sleep(interval / 5)
		watchFlaps()
	}
	if n := rec.asks(pid); n != asked {
		t.Fatalf("the empty mount point was asked %d more whole scans while it stayed empty", n-asked)
	}
	if flapped {
		t.Fatal("the empty mount point listed reachable while it stayed empty")
	}

	dropTrack(t, filepath.Join(lib, "Mounted"), "On The Mounted Volume")
	waitForTitle(t, ctx, svc, "On The Mounted Volume")
	waitForWatch(t, func() bool { return !libraryAt(t, ctx, svc, lib).Unreachable }, "the mounted volume listed reachable")
	if n := rec.asksFor(pid, watch.TriggerFollow); n == 0 {
		t.Error("the mounted volume was caught up by no follow ask")
	}
}

// The watcher's reach hook runs under the watcher's lock: it notes the
// word and returns at once, and what the word tells every account follows
// from a worker of its own.
func TestTheReachHookNeverBlocksTheWatcher(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, uc, _ := openServiceAt(t, dataDir, nil)
	root := filepath.Join(dataDir, "configured")
	pid := tablePID(t, svc, root)
	stall := newGate(t)
	tell := &svc.Roots.reachTell
	tell.mu.Lock()
	tell.step = func(step string) {
		if step == "pass" {
			stall.wait()
		}
	}
	tell.mu.Unlock()
	before := markers(t, ctx, svc, uc.ID, eventLibraries, "")
	word := func(reachable bool, reason model.RootReason, err error) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			svc.Roots.noteWatchReach(watch.Reach{Root: watch.Root{LibraryPID: model.PID(pid), Path: root}, Reachable: reachable, Reason: reason, Err: err})
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the reach hook waited on its news")
		}
	}
	word(false, model.RootGone, &fs.PathError{Op: "stat", Path: root, Err: fs.ErrNotExist})
	if !reachOf(svc, pid).unreachable {
		t.Fatal("the hook did not note the word before it returned")
	}
	word(true, "", nil)
	if n := markers(t, ctx, svc, uc.ID, eventLibraries, ""); n != before {
		t.Fatalf("the hook told the accounts itself (%d events)", n-before)
	}
	stall.release()
	waitForWatch(t, func() bool { return markers(t, ctx, svc, uc.ID, eventLibraries, "") > before }, "every account hearing the words")
	if reachOf(svc, pid).unreachable {
		t.Fatal("the library whose folder is back is not reachable")
	}
}

// A word the watcher says of a library's old path, read before it
// followed the library's move, is dropped: the library is elsewhere now.
func TestAReachWordForAnOldPathIsDropped(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	_, svc, _, _ := openServiceAt(t, dataDir, nil)
	root := filepath.Join(dataDir, "configured")
	pid := tablePID(t, svc, root)
	gone := &fs.PathError{Op: "stat", Err: fs.ErrNotExist}
	svc.Roots.noteWatchReach(watch.Reach{Root: watch.Root{LibraryPID: model.PID(pid), Path: filepath.Join(dataDir, "old")}, Reason: model.RootGone, Err: gone})
	svc.Roots.noteWatchReach(watch.Reach{Root: watch.Root{LibraryPID: "not-a-library", Path: root}, Reason: model.RootGone, Err: gone})
	if got := reachOf(svc, pid); got.unreachable {
		t.Fatalf("a word for the library's old path landed: %+v", got)
	}
	if got := reachOf(svc, "not-a-library"); got != (reachAt{}) {
		t.Fatalf("a word for a library the table does not hold landed: %+v", got)
	}
	svc.Roots.noteWatchReach(watch.Reach{Root: watch.Root{LibraryPID: model.PID(pid), Path: root}, Reason: model.RootGone, Err: gone})
	if got := reachOf(svc, pid); !got.unreachable || got.reason != model.RootGone {
		t.Fatalf("a word for the library's own path = %+v, want it gone", got)
	}
}

// A library most of whose files were deleted by hand keeps them held at
// each whole scan. A scan of one folder reaches the root but counts only
// that folder, so it leaves the library's held count, the watcher's
// folder scan and a tool's scan of its output alike, the latter read only
// from the job feed. The next whole scan's count stands.
func TestAFolderScanLeavesTheLibrarysHeldCount(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	root := filepath.Join(dataDir, "configured")
	var albums []string
	for i := range 4 {
		album := filepath.Join(root, fmt.Sprintf("Album %d", i))
		dropTrack(t, album, fmt.Sprintf("Kept %d", i))
		albums = append(albums, album)
	}
	pid := tablePID(t, svc, root)
	wholeScan := func(held int, what string) {
		t.Helper()
		if _, err := svc.Rescan(ctx, false); err != nil {
			t.Fatal(err)
		}
		awaitCatalogIdle(t, ctx, svc)
		waitForWatch(t, func() bool { return reachOf(svc, pid).missingHeld == held }, what)
	}
	wholeScan(0, "the first scan")
	for _, album := range albums[1:] {
		if err := os.RemoveAll(album); err != nil {
			t.Fatal(err)
		}
	}
	wholeScan(3, "the whole scan holding the three files deleted by hand")

	var mu sync.Mutex
	var noted []model.PID
	hook := func(j *model.Job, done bool) {
		if j.Kind == "scan" && !done {
			mu.Lock()
			noted = append(noted, j.PID)
			mu.Unlock()
		}
	}
	svc.Jobs.jobFinishedHook.Store(&hook)
	t.Cleanup(func() { svc.Jobs.jobFinishedHook.Store(nil) })
	watched, tooled := filepath.Join(root, "Dropped"), filepath.Join(root, "Tooled")
	dropTrack(t, watched, "Dropped In")
	if _, err := rescanWith(ctx, testEngine(svc.Roots), pid, watched, watch.TriggerLive); err != nil {
		t.Fatal(err)
	}
	if got := reachOf(svc, pid).missingHeld; got != 3 {
		t.Fatalf("the watcher's folder scan left the held count at %d, want 3", got)
	}
	dropTrack(t, tooled, "Made By A Tool")
	if err := svc.Tools.scan(ctx, waxbin.ScanRequest{LibraryPID: model.PID(pid), SubPath: tooled}); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(noted) >= 2
	}, "the job feed reading both folder scans")
	if got := reachOf(svc, pid).missingHeld; got != 3 {
		t.Fatalf("the folder scans read from the job feed left the held count at %d, want 3", got)
	}

	for _, album := range []string{watched, tooled} {
		if err := os.RemoveAll(album); err != nil {
			t.Fatal(err)
		}
	}
	wholeScan(5, "the next whole scan's held count")
}

// The reach hook reads the root table without its lock, so a change that
// holds the table, as a console create of a folder that does not answer
// does, never holds the watcher's looks.
func TestTheReachHookDoesNotWaitOnTheRootTable(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	_, svc, _, _ := openServiceAt(t, dataDir, nil)
	root := filepath.Join(dataDir, "configured")
	pid := tablePID(t, svc, root)
	svc.Roots.rootsMu.Lock()
	unlock := sync.OnceFunc(svc.Roots.rootsMu.Unlock)
	t.Cleanup(unlock)
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Roots.noteWatchReach(watch.Reach{Root: watch.Root{LibraryPID: model.PID(pid), Path: root},
			Reason: model.RootGone, Err: &fs.PathError{Op: "stat", Path: root, Err: fs.ErrNotExist}})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		unlock()
		t.Fatal("the reach hook waited on the root table's lock")
	}
	unlock()
	if got := reachOf(svc, pid); !got.unreachable || got.reason != model.RootGone {
		t.Fatalf("the hook's word = %+v, want the library gone", got)
	}
}
