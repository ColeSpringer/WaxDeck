package service

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/jobs"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/watch"
	"github.com/colespringer/waxbin/waxerr"
)

// The library watcher notices files placed into the roots by hand, not
// through a client, and catalogs them without waiting for a manual rescan
// or the scan schedule. WaxBin's watcher holds the live events, a unit per
// root, and waits out a settle window per folder, so a multi-file album
// copy lands as one scoped incremental scan of a finished folder. It also
// asks for whole scans: a root's catch-up once its watch is armed or once
// it is back in reach, and each library an interval after its last whole
// scan. This file is its engine, whose scans run on the watcher's loop and
// return when they end.
//
// A person's change to a library's files (holdWatcher), a catalog
// hand-off, or another job holding the catalog's file lease turns a scan
// away as a held lease, and WaxBin keeps the ask and makes it again. The
// start's catch-up of a library is answered with no scan when a whole scan
// reached it since the watcher run began, the start's own included, no ask
// of it was turned away this run (watchDeferred), and no scan found its
// folder standing empty or unreadable since one last reached it. With the
// start scan turned off, the first run counts every library as reached but
// one first registered at this start.

const (
	// watchSettleDefault is how long a folder must stay event-quiet before
	// its rescan fires: long enough for a slow album copy to finish, short
	// enough that a dropped file appears while the person who dropped it
	// is still looking.
	watchSettleDefault = 10 * time.Second
	// watchYieldWait bounds a person's change's wait for the watcher's scan
	// in flight to stop; past it the change meets the catalog's lease as it
	// would have.
	watchYieldWait = 5 * time.Second
)

// errWatchDeferred is a watcher scan held back by a person's change to the
// library's files, a catalog hand-off, or a running scan that may answer
// the start's catch-up. WaxBin reads it as a held lease and asks again a
// RootInterval later.
var errWatchDeferred = waxerr.New(waxerr.CodeConflict, "service.watch", "the library's files are held").WithReason(jobs.ReasonLeaseHeld)

// startupScanLaunched says the startup scan's launch settled, however it
// ended. The first watcher run waits for it.
func (l *Roots) startupScanLaunched() {
	l.launchOnce.Do(func() { close(l.startLaunched) })
}

// watchYield lets a person's file change go ahead of the watcher's scans,
// which hold the catalog's file lease and would turn the change away as
// busy. stopped closes as the scan in flight returns; yielded is whether a
// hold canceled it.
type watchYield struct {
	mu      sync.Mutex
	holds   int
	cancel  context.CancelFunc
	stopped chan struct{}
	yielded bool
}

// holdWatcher yields the watcher to a person's file change until release
// runs: its scan in flight is canceled and waited for, bounded, and no scan
// starts while a hold lasts.
func (l *Roots) holdWatcher() (release func()) {
	y := &l.watchYield
	y.mu.Lock()
	y.holds++
	stopped := y.stopped
	if y.cancel != nil {
		y.yielded = true
		y.cancel()
	}
	y.mu.Unlock()
	if stopped != nil {
		t := time.NewTimer(watchYieldWait)
		select {
		case <-stopped:
		case <-t.C:
		}
		t.Stop()
	}
	return sync.OnceFunc(func() {
		y.mu.Lock()
		y.holds--
		y.mu.Unlock()
	})
}

// begin starts one of the watcher's scans unless a hold lasts, answering
// its context and its end, which reports whether a hold canceled it.
func (y *watchYield) begin(ctx context.Context) (context.Context, func() bool, bool) {
	y.mu.Lock()
	defer y.mu.Unlock()
	if y.holds > 0 {
		return nil, nil, false
	}
	scanCtx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	y.cancel, y.stopped, y.yielded = cancel, stopped, false
	return scanCtx, func() bool {
		y.mu.Lock()
		defer y.mu.Unlock()
		yielded := y.yielded
		y.cancel, y.stopped, y.yielded = nil, nil, false
		cancel()
		close(stopped)
		return yielded
	}, true
}

// watchEngine is the watch.Engine of one watcher run. A rescan runs on
// WaxBin's loop and returns when it ends. since is when the run began,
// zero for the process's first, and skipInitial says the first run's start
// scan was turned off. deferred is what the run answered as a held lease.
type watchEngine struct {
	l           *Roots
	since       time.Time
	skipInitial bool
	deferred    *watchDeferred
}

// watchDeferred is what one watcher run answered as a held lease, by
// library: the folders not scanned since, and whether a whole ask other
// than the start's catch-up was. It mirrors what WaxBin keeps for its
// retry, which it forgets once it takes any answer to a whole ask as a
// scan, so a catch-up is answered with no scan only while it is empty.
type watchDeferred struct {
	mu    sync.Mutex
	byLib map[model.PID]*deferredAsks
}

type deferredAsks struct {
	dirs  map[string]bool
	whole bool
}

// held records an ask of the library pid answered as a held lease: a
// folder by its path, a whole ask unless it is the start's catch-up, which
// WaxBin asks again as such.
func (d *watchDeferred) held(pid model.PID, req watch.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if req.SubPath == "" && req.Trigger == watch.TriggerInitial {
		return
	}
	if d.byLib == nil {
		d.byLib = map[model.PID]*deferredAsks{}
	}
	a := d.byLib[pid]
	if a == nil {
		a = &deferredAsks{dirs: map[string]bool{}}
		d.byLib[pid] = a
	}
	if req.SubPath != "" {
		a.dirs[filepath.Clean(req.SubPath)] = true
	} else {
		a.whole = true
	}
}

// answered records an ask of the library pid answered otherwise: a folder
// leaves the record, and a whole ask, whatever it was for, clears the
// library's.
func (d *watchDeferred) answered(pid model.PID, req watch.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	a := d.byLib[pid]
	if a == nil {
		return
	}
	if req.SubPath != "" {
		delete(a.dirs, filepath.Clean(req.SubPath))
		if len(a.dirs) > 0 || a.whole {
			return
		}
	}
	delete(d.byLib, pid)
}

// any reports whether an ask of the library pid is recorded.
func (d *watchDeferred) any(pid model.PID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	a := d.byLib[pid]
	return a != nil && (a.whole || len(a.dirs) > 0)
}

// Roots answers every root of the table, present or not: the live layer
// arms one that is out of reach once it finds it back.
func (e watchEngine) Roots(context.Context) ([]watch.Root, error) {
	roots := e.l.libraryRoots()
	out := make([]watch.Root, 0, len(roots))
	for _, r := range roots {
		out = append(out, watch.Root{LibraryPID: model.PID(r.PID), Path: r.Path})
	}
	return out, nil
}

// Rescan scans a settled folder, or with none the whole library, and says
// what it changed and whether it reached the root. What holds the scan
// back answers a held lease, which WaxBin keeps and asks again.
func (e watchEngine) Rescan(ctx context.Context, req watch.Request) (watch.Outcome, error) {
	out, err := e.rescan(ctx, req)
	if jobs.IsLeaseHeld(err) {
		e.deferred.held(req.LibraryPID, req)
	} else {
		e.deferred.answered(req.LibraryPID, req)
	}
	return out, err
}

func (e watchEngine) rescan(ctx context.Context, req watch.Request) (watch.Outcome, error) {
	l := e.l
	if hook := l.watchRescanHook.Load(); hook != nil {
		(*hook)(req)
	}
	pid := req.LibraryPID
	root, ok := rootOfPID(l.libraryRoots(), string(pid))
	if !ok {
		return watch.Outcome{}, nil // left the table since the watcher read it
	}
	if req.SubPath == "" && req.Trigger == watch.TriggerInitial && !e.deferred.any(pid) && !l.rootReach.held(pid) {
		// Read before covered: a scan stamps a library before its job ends,
		// so one that ends between the two reads is not missed by both. A
		// read that fails leaves the ask to the catalog's lease.
		_, scanning, _ := l.Jobs.runningJob(ctx, "scan", newJobsWindow)
		if e.covered(ctx, pid) {
			return watch.Outcome{}, nil
		}
		if scanning {
			return watch.Outcome{}, errWatchDeferred
		}
	}
	dir := req.SubPath
	if dir != "" && filepath.Clean(dir) == filepath.Clean(root.Path) {
		dir = "" // the root's own folder, where a file event in it lands, is the whole library
	}
	if l.library.Maintenance() {
		return watch.Outcome{}, errWatchDeferred
	}
	scanCtx, end, ok := l.watchYield.begin(ctx)
	if !ok {
		return watch.Outcome{}, errWatchDeferred
	}
	inline := l.Jobs.inlineCall("scan")
	scoped := func(model.PID) {}
	if dir != "" {
		scoped = l.scopedScans.begin()
	}
	res, err := l.lib.Scan(scanCtx, waxbin.ScanRequest{LibraryPID: pid, SubPath: dir, Force: req.Force})
	scoped(scanJob(res))
	inline()
	yielded := end()
	ended := time.Now().UnixNano()
	l.Jobs.keepScanFollowUp(ctx, res)
	if err != nil {
		// A hand-off's scan may answer canceled rather than closed: the
		// flag says it cut this one.
		if yielded || KindOf(err) == KindMaintenance || l.library.Maintenance() {
			return watch.Outcome{}, errWatchDeferred
		}
		return watch.Outcome{}, err // another job's held lease, the watch's end, or a failure WaxBin warns of
	}
	// No job keeps this scan's runs, and a folder back from an outage is
	// first scanned here.
	l.noteReach(ctx, l.rootReach.note(res.Runs, ended, ended, dir == ""))
	if hook := l.watchScanHook.Load(); hook != nil {
		(*hook)(string(pid), dir)
	}
	return watch.Outcome{Changed: res.Total.Changed(), OutOfReach: res.Total.OutOfReach()}, nil
}

// covered reports whether the start's catch-up of the library pid is
// answered already: by a whole scan that reached it since the run began
// (any, for the process's first run, which the start scan's own stamps),
// or with the start scan turned off, by nothing unless the library was
// first registered at this start.
func (e watchEngine) covered(ctx context.Context, pid model.PID) bool {
	if _, ended := e.l.lib.Scanned(pid); ended.After(e.since) {
		return true
	}
	return e.skipInitial && !e.l.registeredThisStart(ctx, pid)
}

// registeredThisStart reports whether the catalog first registered the
// library pid since this process opened it: a root newly configured, or
// any after a catalog reset.
func (l *Roots) registeredThisStart(ctx context.Context, pid model.PID) bool {
	libs, err := l.lib.Libraries(ctx)
	if err != nil {
		return false
	}
	i := slices.IndexFunc(libs, func(lib *model.Library) bool { return lib.PID == pid })
	return i >= 0 && libs[i].CreatedAt >= l.Jobs.openedAtNS
}

// Scanned is when a library's last whole scan that reached its root began
// and ended, whatever ran it.
func (e watchEngine) Scanned(pid model.PID) (began, ended time.Time) { return e.l.lib.Scanned(pid) }

// Analyze and SyncSources stay off: WaxDeck's own schedules own them.
func (watchEngine) Analyze(context.Context) error     { return nil }
func (watchEngine) SyncSources(context.Context) error { return nil }

// watchOptions is how WaxDeck runs WaxBin's watcher: live events, each
// library rescanned whole watchRescan after its last whole scan (none when
// it is zero), the root table followed every watchTick (zero leaves
// WaxBin's default), the write probe's file ignored, and each root's reach
// told to the libraries' records.
func (l *Roots) watchOptions() watch.Options {
	return watch.Options{
		Live:         true,
		Interval:     l.watchRescan,
		RootInterval: l.watchTick,
		WriteSettle:  l.watchSettle,
		Ignore:       isWriteProbe,
		Reach:        l.noteWatchReach,
	}
}

// watchLibraries runs the live watcher until ctx ends. Spawned by Open
// under the supervised group, even with no library yet: the watcher idles
// until the first one. An error return (a panic in the watcher) restarts
// it with backoff, as a new run that catches every library up.
func (l *Roots) watchLibraries(ctx context.Context) error {
	// The first run waits for the start scan's launch, so its catch-ups
	// meet that scan's lease rather than take the catalog from it.
	select {
	case <-l.startLaunched:
	case <-ctx.Done():
		return nil
	}
	eng := watchEngine{l: l, deferred: &watchDeferred{}}
	if l.watchRuns.Add(1) > 1 {
		eng.since = time.Now() // started again: what the process scanned before covers nothing
	} else {
		eng.skipInitial = l.startScanOff
	}
	w := watch.New(eng, l.watchOptions(), l.log)
	l.watcher.Store(w)
	defer l.watcher.CompareAndSwap(w, nil)
	err := w.Run(ctx)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// refreshWatcher has the running watcher follow the root table now rather
// than at its next look. With none running, the next one reads the table
// as it starts.
func (l *Roots) refreshWatcher() {
	if w := l.watcher.Load(); w != nil {
		w.Refresh()
	}
}

// noteWatchReach takes the watcher's word of a root's reach. It runs
// under the watcher's lock, so it reads the table's snapshot, notes the
// word and leaves the telling to a worker. A word of a path the library
// no longer has, which the watcher can say before it follows the table,
// is dropped.
func (l *Roots) noteWatchReach(r watch.Reach) {
	root, ok := rootOfPID(l.rootsSnapshot(), string(r.Root.LibraryPID))
	if !ok || !samePath(rootKey(root.Path), rootKey(r.Root.Path)) {
		return
	}
	var reason model.RootReason
	switch {
	case r.Reachable:
	case errors.Is(r.Err, fs.ErrNotExist):
		reason = model.RootGone
	case errors.Is(r.Err, fs.ErrPermission):
		reason = model.RootUnreadable
	}
	l.tellReach(l.rootReach.noteWord(r.Root.LibraryPID, r.Reachable, reason, time.Now().UnixNano()))
}

// rootOfPID is the root table's entry for the library pid.
func rootOfPID(roots []Root, pid string) (Root, bool) {
	i := slices.IndexFunc(roots, func(r Root) bool { return r.PID == pid })
	if i < 0 {
		return Root{}, false
	}
	return roots[i], true
}
