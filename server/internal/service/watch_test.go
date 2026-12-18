package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxbin/config"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxdeck/fixtures"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// watchWait bounds a wait on the watcher: settles and ticks run many
// times slower on a loaded runner than here.
const watchWait = 60 * time.Second

// waitForWatch is waitFor with watchWait.
func waitForWatch(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(watchWait)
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
// too what stops the service before the test ends. The watcher's workers
// are the ones Open spawns, started once its record is in place, so the
// record misses nothing the watcher does.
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
		group.Go(ctx, "library-watch-scan", svc.Roots.watchScanWorker)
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

// watchRecord is what the watcher handed over (a folder, or "" for a
// whole ask) and what its worker scanned ("" for a whole library), by
// library.
type watchRecord struct {
	mu      sync.Mutex
	handed  []watchStep
	scanned []watchStep
}

type watchStep struct {
	pid, dir string
	at       time.Time
}

// recordWatch records svc's watcher from now on.
func recordWatch(svc *Library) *watchRecord {
	r := &watchRecord{}
	handed := func(pid model.PID, dir string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.handed = append(r.handed, watchStep{string(pid), dir, time.Now()})
	}
	scanned := func(pid, dir string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.scanned = append(r.scanned, watchStep{pid, dir, time.Now()})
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

// scanCount is how many scans the worker ran.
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
// at pid and waits until the watcher has scanned it: the worker runs one
// batch at a time, so whatever it was handed before is settled by then.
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

// awaitNoWholeAsk waits until the queue holds no whole ask of the library
// pid, a boot ask put back behind the start's scan included. Taken after
// that, a boot ask is decided in the batch that took it.
func awaitNoWholeAsk(t *testing.T, svc *Library, pid string) {
	t.Helper()
	q := svc.Roots.watchQueue
	waitForWatch(t, func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		_, queued := q.whole[pid]
		return !queued
	}, "the library's whole ask to leave the queue")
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

// A settled folder and a whole ask are due at once, WaxBin having waited
// the settle out. One put back behind a running catalog job waits a whole
// settle window before it is tried again, rather than hammering the lease.
func TestWatchPendingRequeueWaitsAgain(t *testing.T) {
	t.Parallel()
	p := newWatchPending(10 * time.Second)
	base := time.Now()
	p.note("/lib/a", base)
	p.ask("lib-1", base)
	dirs, whole := p.due(base)
	if !slices.Equal(dirs, []string{"/lib/a"}) || !maps.Equal(whole, map[string]bool{"lib-1": false}) {
		t.Fatalf("due = %v, %v; want the folder and the whole ask at once", dirs, whole)
	}
	p.renote(dirs, base)
	p.reask(whole, base)
	if dirs, whole := p.due(base.Add(5 * time.Second)); len(dirs) != 0 || len(whole) != 0 {
		t.Fatalf("what was put back came back early: %v, %v", dirs, whole)
	}
	dirs, whole = p.due(base.Add(10 * time.Second))
	if !slices.Equal(dirs, []string{"/lib/a"}) || !maps.Equal(whole, map[string]bool{"lib-1": false}) {
		t.Fatalf("what was put back never came back: %v, %v", dirs, whole)
	}
}

// Only the first whole ask of a library the process started with is a
// boot ask, which the start's own scan can stand for: a second ask, one
// joining it in the queue, a library added later, and every ask of a
// watcher started again are scanned.
func TestOnlyAStartLibrarysFirstAskIsABootAsk(t *testing.T) {
	t.Parallel()
	p := newWatchPending(time.Second)
	base := time.Now()
	p.startBoot([]Root{{PID: "one"}, {PID: "two"}})
	p.startBoot([]Root{{PID: "later"}})
	p.ask("one", base)
	p.ask("later", base)
	if _, whole := p.due(base); !maps.Equal(whole, map[string]bool{"one": true, "later": false}) {
		t.Fatalf("first asks = %v, want one a boot ask and the later library not", whole)
	}
	p.ask("one", base)
	p.ask("two", base)
	p.ask("two", base)
	if _, whole := p.due(base); !maps.Equal(whole, map[string]bool{"one": false, "two": false}) {
		t.Fatalf("asks after the first = %v, want none a boot ask", whole)
	}
	// A new ask joins a boot ask put back, and a boot ask is put back onto
	// a new ask: either way the library is scanned.
	p.reask(map[string]bool{"three": true}, base)
	p.ask("three", base)
	p.ask("four", base)
	p.reask(map[string]bool{"four": true}, base)
	if _, whole := p.due(base.Add(time.Hour)); !maps.Equal(whole, map[string]bool{"three": false, "four": false}) {
		t.Fatalf("a boot ask put back beside a new ask = %v, want no boot ask", whole)
	}
	q := newWatchPending(time.Second)
	q.startBoot([]Root{{PID: "one"}})
	q.endBoot()
	q.ask("one", base)
	if _, whole := q.due(base); !maps.Equal(whole, map[string]bool{"one": false}) {
		t.Fatalf("an ask after the first watcher ended = %v, want no boot ask", whole)
	}
}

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

// The timed rescan scans every library whole each interval while the
// watcher runs, and with the interval at zero there is none.
func TestTheTimedRescanScansEveryLibraryEachInterval(t *testing.T) {
	t.Parallel()
	t.Run("every interval", func(t *testing.T) {
		t.Parallel()
		one, two := t.TempDir(), t.TempDir()
		_, svc, rec := openWatchedWith(t, []Root{{Name: "one", Path: one}, {Name: "two", Path: two}}, nil,
			func(c *Config) { c.WatchRescan = 300 * time.Millisecond })
		for _, pid := range []string{tablePID(t, svc, one), tablePID(t, svc, two)} {
			waitForWatch(t, func() bool { return len(rec.scans(pid, "")) >= 3 }, "the catch-up and two timed rescans of each library")
		}
	})
	t.Run("none at zero", func(t *testing.T) {
		t.Parallel()
		if got := (&Roots{watchQueue: newWatchPending(0)}).watchOptions().Interval; got != watchNoSchedule {
			t.Fatalf("with the rescan at zero WaxBin's interval is %v, want %v", got, watchNoSchedule)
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

// A whole ask that meets a running catalog job (an import, a manual
// rescan) is kept, and scans once the job ends: a drive back or a library
// added during an import is caught up after it.
func TestAWholeAskWaitingOnACatalogJobIsKept(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	r := svc.Roots
	root := filepath.Join(dataDir, "configured")
	writeBulk(t, filepath.Join(root, "Bulk"))
	pid := tablePID(t, svc, root)
	rec := recordWatch(svc)
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	r.runWatchScans(ctx, nil, map[string]bool{pid: false})
	if n := rec.scanCount(); n != 0 {
		t.Fatalf("%d scans ran beside the catalog job", n)
	}
	awaitCatalogIdle(t, ctx, svc)
	dirs, whole := r.watchQueue.due(time.Now().Add(time.Hour))
	if !maps.Equal(whole, map[string]bool{pid: false}) {
		t.Fatalf("queued = %v, want the whole ask kept", whole)
	}
	r.runWatchScans(ctx, dirs, whole)
	if got := rec.wholeScanned(); !slices.Equal(got, []string{pid}) {
		t.Fatalf("scanned whole %v, want the library once the job ended", got)
	}
}

// A start whose own scan reached a library hands the watcher no second
// scan of it, while a library that scan found out of reach is scanned
// by its catch-up.
func TestAStartWhoseScanReachedALibraryHandsTheWatcherNoSecondScan(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	dropTrack(t, lib, "Scanned At The Start")
	away := filepath.Join(t.TempDir(), "away")
	ctx, svc, rec := openWatchedWith(t, []Root{{Name: "lib", Path: lib}, {Name: "away", Path: away}}, nil,
		func(c *Config) { c.ScanOnStart = true })
	pid, awayPID := tablePID(t, svc, lib), tablePID(t, svc, away)
	waitForTitle(t, ctx, svc, "Scanned At The Start")
	rec.awaitCaughtUp(t, awayPID)
	rec.awaitAsked(t, pid, 1)
	// Once the start's scan ended, an ask put back behind it is decided
	// for good when next taken.
	awaitCatalogIdle(t, ctx, svc)
	awaitNoWholeAsk(t, svc, pid)
	awaitFolderScanned(t, ctx, svc, rec, lib, pid, "Dropped After The Start")
	if whole := rec.scans(pid, ""); len(whole) != 0 {
		t.Fatalf("the watcher scanned a library the start's scan reached %d times", len(whole))
	}
}

// A start whose own scan covered nothing of a library leaves that
// library's first whole ask to scan: a scan that could not launch (another
// catalog job held the catalog) or was canceled. An ask taken before the
// launch settled goes back in the queue.
func TestAStartScanThatCoveredNothingLeavesTheFirstAskToScan(t *testing.T) {
	t.Parallel()
	// bootAsk opens a service whose start scans, with a boot ask of its
	// library queued.
	bootAsk := func(t *testing.T) (context.Context, *Library, *UserCtx, string, *watchRecord) {
		dataDir := t.TempDir()
		ctx, svc, uc, _ := openServiceAt(t, dataDir, nil)
		root := filepath.Join(dataDir, "configured")
		writeBulk(t, filepath.Join(root, "Bulk"))
		r := svc.Roots
		r.startupScan = true
		r.watchQueue.startBoot(r.libraryRoots())
		pid := tablePID(t, svc, root)
		if _, err := (watchEngine{r}).Rescan(ctx, model.PID(pid), "", false); err != nil {
			t.Fatal(err)
		}
		return ctx, svc, uc, pid, recordWatch(svc)
	}
	run := func(ctx context.Context, r *Roots) {
		dirs, whole := r.watchQueue.due(time.Now().Add(time.Hour))
		r.runWatchScans(ctx, dirs, whole)
	}

	t.Run("could not launch", func(t *testing.T) {
		t.Parallel()
		ctx, svc, _, pid, rec := bootAsk(t)
		r := svc.Roots
		run(ctx, r)
		if n := rec.scanCount(); n != 0 {
			t.Fatalf("%d scans ran before the start's launch settled", n)
		}
		r.watchQueue.mu.Lock()
		ask, queued := r.watchQueue.whole[pid]
		r.watchQueue.mu.Unlock()
		if !queued || !ask.boot {
			t.Fatalf("the boot ask left the queue (%+v, %v), want it back", ask, queued)
		}
		r.startupScanLaunched("")
		run(ctx, r)
		if got := rec.wholeScanned(); !slices.Equal(got, []string{pid}) {
			t.Fatalf("scanned whole %v, want the library its start could not scan", got)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc, pid, rec := bootAsk(t)
		r := svc.Roots
		job, err := svc.Rescan(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		_, jobPID, _ := parseAPIPID(job.PID)
		r.startupScanLaunched(jobPID)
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
		run(ctx, r)
		if got := rec.wholeScanned(); !slices.Equal(got, []string{pid}) {
			t.Fatalf("scanned whole %v, want the library its canceled start left", got)
		}
	})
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

// With the startup scan turned off, the watcher scans no library at the
// start: the operator left them to the scan schedule.
func TestTheStartScanTurnedOffScansNothingAtBoot(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	dropTrack(t, lib, "Left To The Schedule")
	ctx, svc, rec := openWatchedWith(t, []Root{{Name: "lib", Path: lib}}, nil, func(c *Config) { c.ScanOnStartOff = true })
	pid := tablePID(t, svc, lib)
	rec.awaitAsked(t, pid, 1)
	awaitNoWholeAsk(t, svc, pid)
	awaitFolderScanned(t, ctx, svc, rec, lib, pid, "Dropped After The Start")
	if whole := rec.scans(pid, ""); len(whole) != 0 || len(itemsTitled(t, ctx, svc, "Left To The Schedule")) != 0 {
		t.Fatalf("the start's library was scanned whole %d times", len(whole))
	}
}

// With the startup scan turned off, a library whose drive was unplugged
// while the server was down lists unreachable from the start, though no
// scan runs: one look at its folder says so. A library whose folder is
// there lists reachable.
func TestAStartScanTurnedOffListsAMissingLibraryUnreachable(t *testing.T) {
	t.Parallel()
	lib, away := t.TempDir(), filepath.Join(t.TempDir(), "away")
	ctx, svc, rec := openWatchedWith(t, []Root{{Name: "lib", Path: lib}, {Name: "away", Path: away}}, nil,
		func(c *Config) { c.ScanOnStartOff = true })
	pid, awayPID := tablePID(t, svc, lib), tablePID(t, svc, away)
	waitForWatch(t, func() bool { return libraryAt(t, ctx, svc, away).Unreachable }, "the missing library listed unreachable")
	rec.awaitAsked(t, pid, 1)
	awaitNoWholeAsk(t, svc, pid)
	awaitFolderScanned(t, ctx, svc, rec, lib, pid, "Dropped After The Start")
	if libraryAt(t, ctx, svc, lib).Unreachable {
		t.Error("the library whose folder is there lists unreachable")
	}
	if n, m := len(rec.scans(pid, "")), len(rec.scans(awayPID, "")); n != 0 || m != 0 {
		t.Errorf("the libraries were scanned whole %d and %d times, want none", n, m)
	}
}

// With the startup scan turned off, a library whose last scan found its
// drive unplugged starts listed unreachable from that scan, and once the
// look at its folder finds it back (plugged in while the server was down)
// it lists reachable, though no scan runs.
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
	rec.awaitAsked(t, pid, 1)
	awaitNoWholeAsk(t, svc, pid)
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

// awaitTimedRescan asks the timed rescan of the library pid, as WaxBin
// does at each interval, of a service whose start scan is off, once the
// start's own ask (which that drops) came, and waits until the rescan
// runs, answering its job: the running scan job the library did not
// already have, so a scan of a folder a test started first is not taken
// for it. The library's files are new to the catalog, so the rescan runs
// long enough to meet a person's change.
func awaitTimedRescan(t *testing.T, ctx context.Context, svc *Library, rec *watchRecord, pid string) model.PID {
	t.Helper()
	rec.awaitAsked(t, pid, 1)
	earlier := map[model.PID]bool{}
	for _, j := range scanJobsOf(t, ctx, svc, pid) {
		earlier[j.PID] = true
	}
	if _, err := (watchEngine{svc.Roots}).Rescan(ctx, model.PID(pid), "", false); err != nil {
		t.Fatal(err)
	}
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
	return rescan
}

// A person's delete while the timed rescan runs goes ahead: the rescan
// steps aside, is not logged as a failure, and scans once the delete is
// done.
func TestADeleteWhileTheTimedRescanRunsGoesAhead(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	doomedDir := filepath.Join(lib, "Doomed")
	dropTrack(t, doomedDir, "Deleted Mid Rescan")
	writeBulk(t, filepath.Join(lib, "Bulk"))
	var logged lockedBuffer
	ctx, svc, rec := openWatchedWith(t, []Root{{Name: "lib", Path: lib, Managed: true}}, &logged,
		func(c *Config) { c.WatchRescan, c.ScanOnStartOff = time.Hour, true })
	pid := tablePID(t, svc, lib)
	uc := watchAdmin(t, ctx, svc)
	if _, err := (watchEngine{svc.Roots}).Rescan(ctx, model.PID(pid), doomedDir, false); err != nil {
		t.Fatal(err)
	}
	waitForTitle(t, ctx, svc, "Deleted Mid Rescan")
	doomed := itemsTitled(t, ctx, svc, "Deleted Mid Rescan")
	rescan := awaitTimedRescan(t, ctx, svc, rec, pid)
	began := time.Now()
	if _, err := svc.Tools.DeleteItems(ctx, uc, []string{apiPID(PrefixTrack, doomed[0].PID)}, "trash", false); err != nil {
		t.Fatalf("delete during the timed rescan = %v (kind %q), want it done", err, KindOf(err))
	}
	t.Logf("the delete went ahead %v after the rescan started", time.Since(began))
	if _, err := os.Stat(string(doomed[0].Path)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the deleted track is still in its folder (%v)", err)
	}
	if j, err := svc.lib.Job(ctx, rescan); err != nil || j.State != model.JobCanceled {
		t.Fatalf("the rescan the delete met = %+v (%v), want it canceled", j, err)
	}
	waitForWatch(t, func() bool { return len(rec.wholeScanned()) > 0 }, "the rescan the delete put back")
	waitForTitle(t, ctx, svc, fmt.Sprintf("Bulk %04d", bulkCount-1))
	if strings.Contains(logged.String(), "level=WARN") {
		t.Fatalf("the canceled rescan was warned of:\n%s", logged.String())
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

// While a person's change holds the watcher its queue starts no scan:
// what was due waits, and is scanned once the hold is let go.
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
	release := r.holdWatcher()
	r.runWatchScans(ctx, []string{album}, map[string]bool{pid: false})
	if n := rec.scanCount(); n != 0 || len(itemsTitled(t, ctx, svc, "Held Back")) != 0 {
		t.Fatalf("%d scans ran while a change held the watcher", n)
	}
	release()
	dirs, whole := r.watchQueue.due(time.Now().Add(time.Hour))
	if !slices.Equal(dirs, []string{album}) || !maps.Equal(whole, map[string]bool{pid: false}) {
		t.Fatalf("queued %v and %v, want what was due while held", dirs, whole)
	}
	r.runWatchScans(ctx, dirs, whole)
	if len(itemsTitled(t, ctx, svc, "Held Back")) != 1 || !slices.Equal(rec.wholeScanned(), []string{pid}) {
		t.Fatal("what was due was not scanned once the hold was let go")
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
// was unplugged across a restart lists unreachable once its catch-up
// finds it missing, and once its folder is back with a track it is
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
	ctx, svc, rec := openWatchedWith(t, []Root{{Name: "lib", Path: lib}}, nil,
		func(c *Config) { c.WatchRescan, c.ScanOnStartOff = time.Hour, true })
	pid := tablePID(t, svc, lib)
	uc := watchAdmin(t, ctx, svc)
	rescan := awaitTimedRescan(t, ctx, svc, rec, pid)
	info, err := svc.Roots.SetLibraryMedia(ctx, uc, apiPID(PrefixLibrary, model.PID(pid)), "music")
	if err != nil || !info.ScanStarted {
		t.Fatalf("media change during the timed rescan = scan started %v (%v), want its scan started", info.ScanStarted, err)
	}
	if j, err := svc.lib.Job(ctx, rescan); err != nil || j.State != model.JobCanceled {
		t.Fatalf("the rescan the change met = %+v (%v), want it canceled", j, err)
	}
}

// A hold taken while the queue scans the first of a batch's folders puts
// back that folder, the library's others, and every later library's
// folders and whole ask: none is lost, and all are scanned once the hold
// is let go.
func TestAHoldMidBatchPutsBackWhatItHasNotScanned(t *testing.T) {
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
	first := filepath.Join(dataDir, "configured")
	one, two := tablePID(t, svc, first), tablePID(t, svc, second)
	// The batch scans the library whose pid sorts first first.
	if two < one {
		first, second = second, first
		one, two = two, one
	}
	slow, other, later := filepath.Join(first, "Bulk"), filepath.Join(first, "Other"), filepath.Join(second, "Later")
	writeBulk(t, slow)
	dropTrack(t, other, "Other Folder")
	dropTrack(t, later, "Later Library")
	rec := recordWatch(svc)
	batch := []string{slow, other, later}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.runWatchScans(ctx, batch, map[string]bool{two: false})
	}()
	waitForWatch(t, func() bool {
		jobs := scanJobsOf(t, ctx, svc, one)
		return len(jobs) > 0 && jobs[0].State == model.JobRunning
	}, "the first folder's scan to start")
	release := r.holdWatcher()
	<-done
	if n := rec.scanCount(); n != 0 {
		t.Fatalf("%d scans finished after the hold, want none", n)
	}
	queued, whole := r.watchQueue.due(time.Now().Add(time.Hour))
	if !slices.Equal(queued, slices.Sorted(slices.Values(batch))) || !maps.Equal(whole, map[string]bool{two: false}) {
		t.Fatalf("put back %v and %v, want %v and the later library's whole ask", queued, whole, batch)
	}
	release()
	r.runWatchScans(ctx, queued, whole)
	for _, title := range []string{fmt.Sprintf("Bulk %04d", bulkCount-1), "Other Folder", "Later Library"} {
		if len(itemsTitled(t, ctx, svc, title)) != 1 {
			t.Fatalf("%s was not scanned once the hold was let go", title)
		}
	}
}

// A hand-off that cuts a batch short (a live restore landing while a
// returning drive's catch-up scans) puts back the whole asks it cut, and
// they scan once the hand-off ends.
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
	// The batch scans the library whose pid sorts first first.
	if two < one {
		one, two = two, one
		second = filepath.Join(dataDir, "configured")
	}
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
	r.runWatchScans(ctx, nil, map[string]bool{one: false, two: false})
	if err := svc.lib.EndMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	_, whole := r.watchQueue.due(time.Now().Add(time.Hour))
	if !maps.Equal(whole, map[string]bool{two: false}) {
		t.Fatalf("put back %v, want the whole ask the hand-off cut", whole)
	}
	if len(itemsTitled(t, ctx, svc, "Behind The Hand-Off")) != 0 {
		t.Fatal("the library the hand-off cut was scanned during it")
	}
	waitForWatch(t, func() bool { return !svc.Maintenance() }, "the hand-off to end")
	awaitCatalogIdle(t, ctx, svc)
	r.runWatchScans(ctx, nil, whole)
	if len(itemsTitled(t, ctx, svc, "Behind The Hand-Off")) != 1 {
		t.Fatal("the library the hand-off cut was not scanned once it ended")
	}
}
