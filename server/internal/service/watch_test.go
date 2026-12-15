package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/config"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/scan"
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
// and tick, its log written to logs (nil for none).
func openWatched(t *testing.T, roots []Root, logs io.Writer) (context.Context, *Library) {
	t.Helper()
	return openWatchedWith(t, roots, logs, nil)
}

// openWatchedWith is openWatched with the configuration changed by mutate.
func openWatchedWith(t *testing.T, roots []Root, logs io.Writer, mutate func(*Config)) (context.Context, *Library) {
	t.Helper()
	if logs == nil {
		logs = io.Discard
	}
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	dataDir := t.TempDir()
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
	group := supervise.NewGroup(log)
	svc, err := Open(ctx, cfg, store, group)
	if err != nil {
		cancel()
		group.Wait()
		store.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		group.Wait()
		svc.Close()
		store.Close()
	})
	return ctx, svc
}

// watchRecord is what the watcher handed over (a folder, or "" for a
// tick) and what its worker scanned ("" for a whole library), by library.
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

// ticks counts the ticks that asked about pid.
func (r *watchRecord) ticks(pid string) int {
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

// awaitTicks waits for n more ticks to ask about pid.
func (r *watchRecord) awaitTicks(t *testing.T, pid string, n int) {
	t.Helper()
	want := r.ticks(pid) + n
	waitForWatch(t, func() bool { return r.ticks(pid) >= want }, "the watcher's ticks")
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

// A settled folder is due at once, WaxBin having waited the settle out; one
// put back behind a running catalog job waits a whole settle window before
// it is tried again, rather than hammering the lease.
func TestWatchPendingRequeueWaitsAgain(t *testing.T) {
	t.Parallel()
	p := newWatchPending(10 * time.Second)
	base := time.Now()
	p.note("/lib/a", base)
	p.tick("lib-1")
	dirs, ticks := p.due(base)
	if !slices.Equal(dirs, []string{"/lib/a"}) || !slices.Equal(ticks, []string{"lib-1"}) {
		t.Fatalf("due = %v, %v; want the folder and the tick at once", dirs, ticks)
	}
	p.renote(dirs, base)
	if dirs, ticks := p.due(base.Add(5 * time.Second)); len(dirs) != 0 || len(ticks) != 0 {
		t.Fatalf("requeued folder came back early: %v, %v", dirs, ticks)
	}
	if dirs, _ := p.due(base.Add(10 * time.Second)); !slices.Equal(dirs, []string{"/lib/a"}) {
		t.Fatalf("requeued folder never came back: %v", dirs)
	}
}

// An album copied into a library root by hand is cataloged by the watcher
// alone, as one scan of its folder once the folder has been quiet for
// the settle window.
func TestAnAlbumDroppedInIsCatalogedAsOneScanOfItsFolder(t *testing.T) {
	t.Parallel()
	const settle = time.Second
	lib, staging := t.TempDir(), t.TempDir()
	titles := []string{"Dropped One", "Dropped Two", "Dropped Three"}
	for _, title := range titles {
		dropTrack(t, staging, title)
	}
	ctx, svc := openWatchedWith(t, []Root{{Name: "lib", Path: lib}}, nil, func(c *Config) { c.WatchSettle = settle })
	pid := tablePID(t, svc, lib)
	rec := recordWatch(svc)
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
	if whole := rec.scans(pid, ""); len(whole) != 0 {
		t.Errorf("the library was scanned whole %d times for an album drop", len(whole))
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
	ctx, svc := openWatched(t, []Root{{Name: "lib", Path: lib}}, nil)
	awaitWatched(t, recordWatch(svc), lib)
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
	ctx, svc := openWatched(t, []Root{{Name: "lib", Path: present}, {Name: "later", Path: later}}, nil)
	rec := recordWatch(svc)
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

// A library added while the server runs is watched from the next tick:
// one created in the console, and a root the waxbin command line adds
// with files already in it, which no create scanned and the first tick
// scans whole.
func TestALibraryAddedWhileRunningIsWatched(t *testing.T) {
	t.Parallel()
	ctx, svc := openWatchedWith(t, []Root{{Name: "lib", Path: t.TempDir()}}, nil, func(c *Config) { c.WatchRescan = time.Hour })
	rec := recordWatch(svc)
	uc := watchAdmin(t, ctx, svc)

	added := t.TempDir()
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "added", Path: added}); err != nil {
		t.Fatal(err)
	}
	awaitWatched(t, rec, added)
	waitForWatch(t, func() bool {
		running, err := svc.Jobs.catalogJobRunning(ctx)
		return err == nil && !running
	}, "the create's scan to end")
	album := filepath.Join(added, "Album")
	if err := os.Mkdir(album, 0o755); err != nil {
		t.Fatal(err)
	}
	dropTrack(t, album, "Dropped Into The New One")
	waitForTitle(t, ctx, svc, "Dropped Into The New One")
	if whole := rec.scans(tablePID(t, svc, added), ""); len(whole) != 0 {
		t.Errorf("the watcher scanned a library its create had scanned whole %d times", len(whole))
	}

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

// An overflow loses events nothing can name, and WaxBin answers it by
// scheduling every root's own folder: that is one whole scan of the
// library, not a folder scan of its root. The track is there before the
// watcher starts, as if its events were lost: one dropped in while it runs
// raises its own hand-over of the root, a second whole scan.
func TestAnOverflowScansTheLibraryWhole(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	dropTrack(t, lib, "Lost To An Overflow")
	ctx, svc := openWatched(t, []Root{{Name: "lib", Path: lib}}, nil)
	pid := tablePID(t, svc, lib)
	rec := recordWatch(svc)
	if _, err := (watchEngine{svc.Roots}).Rescan(ctx, model.PID(pid), lib, false); err != nil {
		t.Fatal(err)
	}
	waitForTitle(t, ctx, svc, "Lost To An Overflow")
	waitForWatch(t, func() bool { return len(rec.scans(pid, "")) == 1 }, "one whole scan of the library")
	if scoped := rec.scans(pid, lib); len(scoped) != 0 {
		t.Errorf("the root folder was scanned as a folder %d times", len(scoped))
	}
}

// A server started with no library starts its watcher on the first one
// added, having waited for it rather than failed.
func TestAServerStartedWithNoLibraryWatchesItsFirst(t *testing.T) {
	t.Parallel()
	var logged lockedBuffer
	ctx, svc := openWatched(t, nil, &logged)
	rec := recordWatch(svc)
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

// The managed roots' write probe writes inside the watched tree every
// half hour: it must not wake a scan, which for the root's own folder is
// a whole scan of the library.
func TestTheWriteProbeSchedulesNothing(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	ctx, svc := openWatched(t, []Root{{Name: "lib", Path: lib, Managed: true}}, nil)
	rec := recordWatch(svc)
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
}

// The catalog trashes into <root>/.waxbin-trash, inside the watched
// tree; nothing written there is scanned, or a deleted file would be
// cataloged again straight out of the trash.
func TestNothingUnderTheLibraryTrashIsScanned(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	ctx, svc := openWatched(t, []Root{{Name: "lib", Path: lib}}, nil)
	rec := recordWatch(svc)
	awaitWatched(t, rec, lib)
	trashed := filepath.Join(lib, model.TrashDirName, "tr-1")
	if err := os.MkdirAll(trashed, 0o755); err != nil {
		t.Fatal(err)
	}
	dropTrack(t, trashed, "Thrown Away")
	awaitWatched(t, rec, lib)
	awaitWatched(t, rec, lib)
	inTrash := rec.handedWhere(func(d string) bool { return strings.Contains(d, model.TrashDirName) })
	if len(inTrash) != 0 || len(rootHandedOver(rec, lib)) != 0 {
		t.Fatalf("the trash woke the watcher: %d folders under it, %d of the root", len(inTrash), len(rootHandedOver(rec, lib)))
	}
	if len(itemsTitled(t, ctx, svc, "Thrown Away")) != 0 {
		t.Fatal("a file in the trash was cataloged")
	}
}

// A tick asks for a library's whole rescan only once the interval has
// passed since a whole scan last reached its folder (the watcher's own
// folder scans are none): not for the
// libraries the process starts with, whose start stands for one; at once
// for a root the command line added, which no scan covered; and, once its
// last scan found its folder missing, only when a look finds the folder
// there again, whatever the interval.
func TestATickScansALibraryWholeOnlyWhenDue(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	away := filepath.Join(dataDir, "away")
	ctx, svc, _, _ := openServiceAt(t, dataDir, func(c *Config) {
		c.Roots = append(c.Roots, Root{Name: "away", Path: away})
		c.WatchRescan = time.Hour
	})
	r := svc.Roots
	present := tablePID(t, svc, filepath.Join(dataDir, "configured"))
	awayPID := tablePID(t, svc, away)
	start, _ := watchEngine{r}.Roots(ctx)
	r.watchQueue.seed(start, r.Jobs.openedAtNS)
	due := func(pids ...string) []string {
		return r.wholeScansDue(ctx, pids, r.libraryRoots(), time.Now())
	}
	if got := due(present, awayPID); len(got) != 0 {
		t.Fatalf("at the start %v were due, want none", got)
	}

	r.watchQueue.mu.Lock()
	r.watchQueue.covered[present] = time.Now().Add(-2 * time.Hour).UnixNano()
	r.watchQueue.mu.Unlock()
	if got := due(present); !slices.Equal(got, []string{present}) {
		t.Fatalf("an interval past its last whole scan, due = %v, want the library", got)
	}
	// The watcher's own folder scans keep job rows when they change
	// something, and stand for no whole scan.
	album := filepath.Join(dataDir, "configured", "Album")
	if err := os.Mkdir(album, 0o755); err != nil {
		t.Fatal(err)
	}
	dropTrack(t, album, "Scanned As A Folder")
	r.runWatchScans(ctx, []string{album}, nil)
	if len(itemsTitled(t, ctx, svc, "Scanned As A Folder")) != 1 {
		t.Fatal("the folder scan cataloged nothing")
	}
	if got := due(present); !slices.Equal(got, []string{present}) {
		t.Fatalf("after a folder scan, due = %v, want the library still", got)
	}
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return libraryAt(t, ctx, svc, away).Unreachable }, "the scan to find away gone")
	waitFor(t, func() bool { return len(due(present)) == 0 }, "a catalog scan to stand for the library's whole scan")

	if got := due(awayPID); len(got) != 0 {
		t.Fatalf("with its folder missing, due = %v, want none", got)
	}
	if err := os.Mkdir(away, 0o755); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return slices.Equal(due(awayPID), []string{awayPID}) }, "the folder back to make it due")

	cli := filepath.Join(dataDir, "cli")
	if err := os.Mkdir(cli, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.lib.AddRoot(ctx, config.Root{Path: cli}); err != nil {
		t.Fatal(err)
	}
	r.refreshLibraryState(ctx)
	cliPID := tablePID(t, svc, cli)
	if got := due(cliPID); !slices.Equal(got, []string{cliPID}) {
		t.Fatalf("a root the command line added, due = %v, want it", got)
	}
}

// The running watcher leaves the libraries it starts with alone, and
// scans a root whose drive is not mounted once, to learn it is missing,
// rather than at every tick.
func TestTheBackstopLeavesTheStartAndAnUnmountedRootAlone(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	dropTrack(t, lib, "Never Scanned")
	away := filepath.Join(t.TempDir(), "away")
	ctx, svc := openWatchedWith(t, []Root{{Name: "lib", Path: lib}, {Name: "away", Path: away}}, nil,
		func(c *Config) { c.WatchRescan = time.Hour })
	pid := tablePID(t, svc, lib)
	rec := recordWatch(svc)
	rec.awaitTicks(t, pid, 5)
	if whole := rec.scans(pid, ""); len(whole) != 0 || len(itemsTitled(t, ctx, svc, "Never Scanned")) != 0 {
		t.Fatalf("the start's library was scanned whole %d times", len(whole))
	}

	ctx, svc = openWatchedWith(t, []Root{{Name: "away", Path: away}}, nil,
		func(c *Config) { c.WatchRescan = time.Nanosecond })
	awayPID := tablePID(t, svc, away)
	rec = recordWatch(svc)
	waitForWatch(t, func() bool { return libraryAt(t, ctx, svc, away).Unreachable }, "a scan to find away missing")
	rec.awaitTicks(t, awayPID, 5)
	if whole := rec.scans(awayPID, ""); len(whole) > 1 {
		t.Fatalf("the unmounted root was scanned %d times, want at most the one that found it missing", len(whole))
	}
}

// A folder back from an outage lists as reachable, and is caught up,
// within a tick of its drive coming back, with no backstop interval set.
func TestARootBackFromAnOutageListsReachable(t *testing.T) {
	t.Parallel()
	later := filepath.Join(t.TempDir(), "later")
	ctx, svc := openWatched(t, []Root{{Name: "lib", Path: t.TempDir()}, {Name: "later", Path: later}}, nil)
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool { return libraryAt(t, ctx, svc, later).Unreachable }, "the scan to find later gone")
	staged := filepath.Join(filepath.Dir(later), "staged")
	if err := os.Mkdir(staged, 0o755); err != nil {
		t.Fatal(err)
	}
	dropTrack(t, staged, "Back With The Drive")
	if err := os.Rename(staged, later); err != nil {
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
	ctx, svc := openWatched(t, []Root{{Name: "lib", Path: lib}}, nil)
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	rec := recordWatch(svc)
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

// A watcher whose live layer cannot watch every folder at its start (an
// inotify budget another process spent, a library past the kernel's
// budget) is started again, at most three times; one that still cannot is
// left running as it is, said once. A start that arms cleanly is left
// running.
func TestAWatcherThatStartsDegradedIsStartedAgainUntilItArms(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("one watch covers a root whole on Windows, so no cap leaves a folder unwatched")
	}
	const restarted = "the library watcher could not watch every folder"
	const leftAsIs = "its live events stay as they are"
	const armed = "live filesystem events armed"
	// capped opens a watcher whose live layer can arm one folder, over a
	// library of two.
	capped := func(t *testing.T) (*Library, *lockedBuffer, string) {
		var logged lockedBuffer
		ctx, svc := openWatched(t, nil, &logged)
		svc.Roots.watchMaxDirs.Store(1)
		shortenDegradedChecks(svc, 300*time.Millisecond)
		lib := t.TempDir()
		if err := os.Mkdir(filepath.Join(lib, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		uc := watchAdmin(t, ctx, svc)
		if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "lib", Path: lib}); err != nil {
			t.Fatal(err)
		}
		return svc, &logged, lib
	}

	t.Run("degraded at every start", func(t *testing.T) {
		t.Parallel()
		svc, logged, lib := capped(t)
		waitForWatch(t, func() bool {
			return strings.Contains(logged.String(), leftAsIs) || strings.Count(logged.String(), restarted) > 3
		}, "the watcher left as it is")
		if n := strings.Count(logged.String(), restarted); n != 3 {
			t.Fatalf("restarted %d times, want 3", n)
		}
		rec := recordWatch(svc)
		rec.awaitTicks(t, tablePID(t, svc, lib), 10)
		if n, left := strings.Count(logged.String(), restarted), strings.Count(logged.String(), leftAsIs); n != 3 || left != 1 {
			t.Fatalf("after it was left as it is: %d restarts, said %d times; want 3 and once", n, left)
		}
		if strings.Contains(logged.String(), armed) {
			t.Fatal("a capped start armed cleanly")
		}
	})

	t.Run("until a start arms", func(t *testing.T) {
		t.Parallel()
		svc, logged, lib := capped(t)
		// The first check restarts at once; the later ones leave time to
		// lift the cap before the last gives up.
		checks := []time.Duration{300 * time.Millisecond, 3 * time.Second, 3 * time.Second, 3 * time.Second}
		svc.Roots.watchDegradedChecks.Store(&checks)
		waitForWatch(t, func() bool { return strings.Contains(logged.String(), restarted) }, "a restart while degraded")
		if strings.Contains(logged.String(), armed) {
			t.Fatal("a capped start armed cleanly")
		}
		svc.Roots.watchMaxDirs.Store(0)
		waitForWatch(t, func() bool { return strings.Contains(logged.String(), armed) }, "a start that arms cleanly")
		n := strings.Count(logged.String(), restarted)
		rec := recordWatch(svc)
		rec.awaitTicks(t, tablePID(t, svc, lib), 10)
		if again := strings.Count(logged.String(), restarted); again != n {
			t.Fatalf("a watcher that armed cleanly was restarted %d more times", again-n)
		}
		if strings.Contains(logged.String(), leftAsIs) {
			t.Fatal("a watcher that armed cleanly was said to be left as it is")
		}
	})
}

// shortenDegradedChecks makes every check of the watcher's live layer wait d.
func shortenDegradedChecks(svc *Library, d time.Duration) {
	checks := slices.Repeat([]time.Duration{d}, len(watchDegradedChecks))
	svc.Roots.watchDegradedChecks.Store(&checks)
}

// A library on a mount that stopped answering (an NFS share whose server
// is down) leaves another library whose drive comes back to be scanned
// and listed reachable within a tick; the hung look, out since an earlier
// tick, is not waited on again.
func TestAHungMountHoldsUpNoReturningLibrary(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	one, two := filepath.Join(parent, "one"), filepath.Join(parent, "two")
	ctx, svc := openWatched(t, []Root{{Name: "one", Path: one}, {Name: "two", Path: two}}, nil)
	// The hung library sorts first, so its look is the first one asked.
	hung, back := one, two
	if tablePID(t, svc, two) < tablePID(t, svc, one) {
		hung, back = two, one
	}
	stuck := newGate(t)
	c := &svc.Roots.creates
	c.mu.Lock()
	c.look = func(path string) folderAnswer {
		if path == hung {
			stuck.wait()
		}
		return lookAt(path)
	}
	c.mu.Unlock()
	rec := recordWatch(svc)
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool {
		return libraryAt(t, ctx, svc, one).Unreachable && libraryAt(t, ctx, svc, two).Unreachable
	}, "the scan to find both folders gone")
	staged := filepath.Join(parent, "staged")
	if err := os.Mkdir(staged, 0o755); err != nil {
		t.Fatal(err)
	}
	dropTrack(t, staged, "Back Beside A Hung Mount")
	if err := os.Rename(staged, back); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool { return !libraryAt(t, ctx, svc, back).Unreachable }, "the returning library listed reachable")
	waitForTitle(t, ctx, svc, "Back Beside A Hung Mount")
	backPID := tablePID(t, svc, back)
	waitForWatch(t, func() bool { return len(rec.scans(backPID, "")) > 0 }, "the returning library's whole scan")
	if !libraryAt(t, ctx, svc, hung).Unreachable {
		t.Fatal("the hung library listed reachable")
	}
	began := time.Now()
	svc.Roots.wholeScansDue(ctx, []string{tablePID(t, svc, hung)}, svc.Roots.libraryRoots(), time.Now())
	if took := time.Since(began); took >= watchLookWait {
		t.Fatalf("a look out since an earlier tick was waited on again for %v", took)
	}
}

// With the backstop off, a library no scan has covered (a root the
// command line added with files already in it) is still scanned whole at
// its first tick; the libraries the process starts with are not.
func TestALibraryNoScanCoveredIsScannedWithTheBackstopOff(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	dropTrack(t, lib, "Left To The Schedule")
	ctx, svc := openWatched(t, []Root{{Name: "lib", Path: lib}}, nil)
	pid := tablePID(t, svc, lib)
	rec := recordWatch(svc)
	cli := t.TempDir()
	dropTrack(t, cli, "Added From The Command Line")
	if _, err := svc.lib.AddRoot(ctx, config.Root{Path: cli}); err != nil {
		t.Fatal(err)
	}
	waitForTitle(t, ctx, svc, "Added From The Command Line")
	rec.awaitTicks(t, pid, 3)
	if whole := rec.scans(pid, ""); len(whole) != 0 || len(itemsTitled(t, ctx, svc, "Left To The Schedule")) != 0 {
		t.Fatalf("the start's library was scanned whole %d times", len(whole))
	}
}

// The backstop interval counts from the end of a library's last whole
// scan: one that ran longer than the interval (a big library on a slow
// share) is not followed at once by another, whether the watcher ran it
// or the catalog did.
func TestAWholeScanLongerThanTheIntervalIsNotFollowedAtOnce(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	r := svc.Roots
	root := filepath.Join(dataDir, "configured")
	pid := tablePID(t, svc, root)
	rec := recordWatch(svc)
	// shorter answers an interval the newest whole scan of pid ran longer
	// than, and the moment half that interval after the scan ended.
	shorter := func() (time.Duration, time.Time) {
		t.Helper()
		var started, ended int64
		jobs, err := svc.lib.Jobs(ctx, reachSeedWindow)
		if err != nil {
			t.Fatal(err)
		}
		for _, j := range jobs {
			var res struct{ Runs []scan.Result }
			if j.Kind != "scan" || j.State != model.JobDone || json.Unmarshal([]byte(j.Result), &res) != nil {
				continue
			}
			if reachedFolder(res.Runs, pid) && j.FinishedAt > ended {
				started, ended = j.StartedAt, j.FinishedAt
			}
		}
		if ended == 0 {
			t.Fatal("no scan job kept")
		}
		every := time.Duration(ended-started) * 9 / 10
		return every, time.Unix(0, ended).Add(every / 2)
	}
	due := func(at time.Time) []string { return r.wholeScansDue(ctx, []string{pid}, r.libraryRoots(), at) }

	r.watchRescan = time.Hour
	for i, album := range []string{"One", "Two"} {
		if err := os.Mkdir(filepath.Join(root, album), 0o755); err != nil {
			t.Fatal(err)
		}
		dropTrack(t, filepath.Join(root, album), "Scanned Long "+album)
		if i == 0 {
			r.runWatchScans(ctx, nil, []string{pid})
			if len(rec.scans(pid, "")) != 1 {
				t.Fatal("the watcher did not scan the library whole")
			}
		} else {
			r.watchQueue.mu.Lock()
			delete(r.watchQueue.covered, pid)
			r.watchQueue.mu.Unlock()
			if _, err := svc.Rescan(ctx, false); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return len(itemsTitled(t, ctx, svc, "Scanned Long Two")) == 1 }, "the catalog's scan")
			waitFor(t, func() bool {
				running, err := svc.Jobs.catalogJobRunning(ctx)
				return err == nil && !running
			}, "the catalog's scan to end")
		}
		every, at := shorter()
		r.watchRescan = every
		if got := due(at); len(got) != 0 {
			t.Fatalf("scan %d: half an interval after a scan longer than it ended, due = %v, want none", i+1, got)
		}
		if got := due(time.Now().Add(every)); !slices.Equal(got, []string{pid}) {
			t.Fatalf("scan %d: an interval after it ended, due = %v, want the library", i+1, got)
		}
		r.watchRescan = time.Hour
	}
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

// awaitTimedRescan makes the watched library pid due its timed rescan and
// waits until that scan runs, answering its job and the record it was due
// by.
func awaitTimedRescan(t *testing.T, ctx context.Context, svc *Library, pid string) (model.PID, int64) {
	t.Helper()
	old := time.Now().Add(-2 * time.Hour).UnixNano()
	svc.Roots.watchQueue.mu.Lock()
	svc.Roots.watchQueue.covered[pid] = old
	svc.Roots.watchQueue.mu.Unlock()
	var rescan model.PID
	waitForWatch(t, func() bool {
		jobs := scanJobsOf(t, ctx, svc, pid)
		if len(jobs) > 0 && jobs[0].State == model.JobRunning {
			rescan = jobs[0].PID
		}
		return rescan != ""
	}, "the timed rescan to start")
	return rescan, old
}

// A person's delete while the timed rescan runs goes ahead: the rescan
// steps aside, is neither logged as a failure nor counted as done, and a
// later tick asks for it again.
func TestADeleteWhileTheTimedRescanRunsGoesAhead(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	doomedDir := filepath.Join(lib, "Doomed")
	dropTrack(t, doomedDir, "Deleted Mid Rescan")
	writeBulk(t, filepath.Join(lib, "Bulk"))
	var logged lockedBuffer
	ctx, svc := openWatchedWith(t, []Root{{Name: "lib", Path: lib, Managed: true}}, &logged,
		func(c *Config) { c.WatchRescan = time.Hour })
	r := svc.Roots
	pid := tablePID(t, svc, lib)
	uc := watchAdmin(t, ctx, svc)
	r.runWatchScans(ctx, []string{doomedDir}, nil)
	doomed := itemsTitled(t, ctx, svc, "Deleted Mid Rescan")
	if len(doomed) != 1 {
		t.Fatalf("%d items to delete, want one", len(doomed))
	}
	rec := recordWatch(svc)
	rescan, old := awaitTimedRescan(t, ctx, svc, pid)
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
	if at, _ := r.watchQueue.coveredAt(pid); at != old {
		t.Fatal("the canceled rescan was counted as a whole scan")
	}
	waitForWatch(t, func() bool { return len(rec.wholeScanned()) > 0 }, "a later tick's rescan")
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
	ctx, svc, _, _ := openServiceAt(t, dataDir, func(c *Config) { c.WatchRescan = time.Hour })
	r := svc.Roots
	root := filepath.Join(dataDir, "configured")
	pid := tablePID(t, svc, root)
	album := filepath.Join(root, "Album")
	dropTrack(t, album, "Held Back")
	rec := recordWatch(svc)
	release := r.holdWatcher()
	r.runWatchScans(ctx, []string{album}, []string{pid})
	if n := rec.scanCount(); n != 0 || len(itemsTitled(t, ctx, svc, "Held Back")) != 0 {
		t.Fatalf("%d scans ran while a change held the watcher", n)
	}
	r.watchQueue.mu.Lock()
	_, queued := r.watchQueue.dirs[album]
	r.watchQueue.mu.Unlock()
	if !queued {
		t.Fatal("the folder due while held left the queue")
	}
	release()
	r.runWatchScans(ctx, []string{album}, nil)
	if len(itemsTitled(t, ctx, svc, "Held Back")) != 1 {
		t.Fatal("the folder was not scanned once the hold was let go")
	}
}

// Libraries due together are scanned whole a tick apart, the one due
// longest first, so a person's change meets one timed rescan, not a run
// of them.
func TestLibrariesDueTogetherAreScannedOnDifferentTicks(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	second := filepath.Join(dataDir, "second")
	if err := os.Mkdir(second, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, svc, _, _ := openServiceAt(t, dataDir, func(c *Config) {
		c.Roots = append(c.Roots, Root{Name: "second", Path: second})
		c.WatchRescan = time.Hour
	})
	r := svc.Roots
	one, two := tablePID(t, svc, filepath.Join(dataDir, "configured")), tablePID(t, svc, second)
	now := time.Now()
	r.watchQueue.mu.Lock()
	r.watchQueue.covered[one] = now.Add(-2 * time.Hour).UnixNano()
	r.watchQueue.covered[two] = now.Add(-3 * time.Hour).UnixNano()
	r.watchQueue.mu.Unlock()
	rec := recordWatch(svc)
	r.runWatchScans(ctx, nil, []string{one, two})
	if got := rec.wholeScanned(); !slices.Equal(got, []string{two}) {
		t.Fatalf("the first tick scanned %v whole, want only the one due longest", got)
	}
	r.runWatchScans(ctx, nil, []string{one, two})
	if got := rec.wholeScanned(); !slices.Equal(got, []string{two, one}) {
		t.Fatalf("after the second tick %v were scanned whole, want the other one then", got)
	}
}

// A tool's scan of the files it wrote (a merge, a split, a cue split's
// pieces) is no whole scan of their library, and neither is the watcher's
// own folder scan with the backstop off: neither puts a whole rescan back.
func TestAScopedScanDoesNotPutTheWholeRescanBack(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, func(c *Config) { c.WatchRescan = time.Hour })
	r := svc.Roots
	root := filepath.Join(dataDir, "configured")
	pid := tablePID(t, svc, root)
	r.watchQueue.mu.Lock()
	r.watchQueue.covered[pid] = time.Now().Add(-2 * time.Hour).UnixNano()
	r.watchQueue.mu.Unlock()
	due := func() []string { return r.wholeScansDue(ctx, []string{pid}, r.libraryRoots(), time.Now()) }
	if got := due(); !slices.Equal(got, []string{pid}) {
		t.Fatalf("an interval past its last whole scan, due = %v, want the library", got)
	}
	written := filepath.Join(root, "Split")
	dropTrack(t, written, "Written By A Tool")
	files, err := filepath.Glob(filepath.Join(written, "*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("written = %v (%v)", files, err)
	}
	if err := svc.Tools.scan(ctx, waxbin.ScanRequest{LibraryPID: model.PID(pid), SubPath: files[0]}); err != nil {
		t.Fatal(err)
	}
	if len(itemsTitled(t, ctx, svc, "Written By A Tool")) != 1 {
		t.Fatal("the tool's scan cataloged nothing")
	}
	if got := due(); !slices.Equal(got, []string{pid}) {
		t.Fatalf("after a tool's scan, due = %v, want the library still", got)
	}

	r.watchRescan = 0
	r.watchQueue.mu.Lock()
	delete(r.watchQueue.covered, pid)
	r.watchQueue.mu.Unlock()
	album := filepath.Join(root, "Album")
	dropTrack(t, album, "Scanned As A Folder")
	r.runWatchScans(ctx, []string{album}, nil)
	if len(itemsTitled(t, ctx, svc, "Scanned As A Folder")) != 1 {
		t.Fatal("the folder scan cataloged nothing")
	}
	if got := due(); !slices.Equal(got, []string{pid}) {
		t.Fatalf("with the backstop off, after a folder scan, due = %v, want the library no whole scan covered", got)
	}
}

// A book tool's check of a book loose at an in-place library's root, with
// nothing trashed there yet, probes inside the root's trash folder: it
// hands the watcher no scan of the root folder, which is a whole scan of
// the library. A root that will not take a file still refuses the tool.
func TestABookToolsProbeOfALibraryRootSchedulesNothing(t *testing.T) {
	t.Parallel()
	skipWithoutUnwritablePaths(t)
	lib := t.TempDir()
	if _, err := fixtures.GenerateChapteredBook(lib); err != nil {
		t.Fatal(err)
	}
	ctx, svc := openWatched(t, []Root{{Name: "books", Path: lib}}, nil)
	uc := watchAdmin(t, ctx, svc)
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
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
	rec := recordWatch(svc)
	awaitWatched(t, rec, lib)
	if _, err := os.Stat(filepath.Join(lib, model.TrashDirName)); !errors.Is(err, fs.ErrNotExist) {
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
}

// With the startup scan off, a library whose drive was unplugged across a
// restart lists unreachable from the start, and once its folder is back
// with a track it is scanned whole and listed reachable within a tick,
// with the backstop off.
func TestALibraryMissingAtTheStartListsUnreachable(t *testing.T) {
	t.Parallel()
	later := filepath.Join(t.TempDir(), "later")
	ctx, svc := openWatched(t, []Root{{Name: "lib", Path: t.TempDir()}, {Name: "later", Path: later}}, nil)
	pid := tablePID(t, svc, later)
	rec := recordWatch(svc)
	waitForWatch(t, func() bool { return libraryAt(t, ctx, svc, later).Unreachable }, "the missing library listed unreachable")
	staged := filepath.Join(filepath.Dir(later), "staged")
	dropTrack(t, staged, "Back After A Restart")
	if err := os.Rename(staged, later); err != nil {
		t.Fatal(err)
	}
	waitForWatch(t, func() bool { return !libraryAt(t, ctx, svc, later).Unreachable }, "later listed reachable")
	waitForTitle(t, ctx, svc, "Back After A Restart")
	waitForWatch(t, func() bool { return len(rec.scans(pid, "")) > 0 }, "the returning library's whole scan")
}

// A library's type changed while its timed rescan runs starts its own
// scan: a change away from Books needs that forced read, which the timed
// rescan is not.
func TestAMediaChangeWhileTheTimedRescanRunsStartsItsScan(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	writeBulk(t, lib)
	ctx, svc := openWatchedWith(t, []Root{{Name: "lib", Path: lib}}, nil, func(c *Config) { c.WatchRescan = time.Hour })
	pid := tablePID(t, svc, lib)
	uc := watchAdmin(t, ctx, svc)
	rescan, _ := awaitTimedRescan(t, ctx, svc, pid)
	info, err := svc.Roots.SetLibraryMedia(ctx, uc, apiPID(PrefixLibrary, model.PID(pid)), "music")
	if err != nil || !info.ScanStarted {
		t.Fatalf("media change during the timed rescan = scan started %v (%v), want its scan started", info.ScanStarted, err)
	}
	if j, err := svc.lib.Job(ctx, rescan); err != nil || j.State != model.JobCanceled {
		t.Fatalf("the rescan the change met = %+v (%v), want it canceled", j, err)
	}
}

// A hold taken while the queue scans the first of a batch's folders puts
// back that folder, the library's others and every later library's: none
// is lost or counted, and all are scanned once the hold is let go.
func TestAHoldMidBatchPutsBackWhatItHasNotScanned(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	second := filepath.Join(dataDir, "second")
	if err := os.Mkdir(second, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, svc, _, _ := openServiceAt(t, dataDir, func(c *Config) {
		c.Roots = append(c.Roots, Root{Name: "second", Path: second})
		c.WatchRescan = time.Hour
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
		r.runWatchScans(ctx, batch, nil)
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
	queued, _ := r.watchQueue.due(time.Now().Add(time.Hour))
	if !slices.Equal(queued, slices.Sorted(slices.Values(batch))) {
		t.Fatalf("put back %v, want %v", queued, batch)
	}
	for _, pid := range []string{one, two} {
		if _, ok := r.watchQueue.coveredAt(pid); ok {
			t.Fatalf("library %s was counted as covered", pid)
		}
	}
	release()
	r.runWatchScans(ctx, queued, nil)
	for _, title := range []string{fmt.Sprintf("Bulk %04d", bulkCount-1), "Other Folder", "Later Library"} {
		if len(itemsTitled(t, ctx, svc, title)) != 1 {
			t.Fatalf("%s was not scanned once the hold was let go", title)
		}
	}
}
