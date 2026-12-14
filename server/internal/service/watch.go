package service

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/jobs"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/scan"
	"github.com/colespringer/waxbin/watch"
)

// The library watcher notices files placed into the roots by hand - not
// through a client - and catalogs them without waiting for a manual
// rescan or the scan schedule. WaxBin's watcher holds the live events and
// waits out a settle window per folder, so a multi-file album copy lands
// as one scoped incremental scan of a finished folder; this file is its
// engine. A settled folder joins WaxDeck's own scan queue, which a worker
// drains off the watcher's loop, so a long scan never holds events back.
//
// Live events are an accelerator over a timed rescan: they are unreliable
// on network mounts and lost to an overflow or a spent watch budget. Each
// tick asks every library for a whole fast-path rescan, which the worker
// runs only once the backstop interval has passed since that library's
// last whole scan ended, at once for a library no whole scan has covered,
// or when a library whose folder was missing is there again, one library
// a tick. Every scan the watcher runs steps aside for a person's change
// to a library's files (holdWatcher).

const (
	// watchSettleDefault is how long a folder must stay event-quiet before
	// its rescan fires: long enough for a slow album copy to finish, short
	// enough that a dropped file appears while the person who dropped it
	// is still looking.
	watchSettleDefault = 10 * time.Second
	// watchTickDefault is how often the watcher re-reads the root table,
	// arms a root that is there again and asks whether a backstop is due.
	watchTickDefault = time.Minute
	// watchSweepEvery paces the queue's look for requeued folders.
	watchSweepEvery = time.Second
	// watchLibraryDirCap collapses a flood of pending folders under one
	// library (a deep tree move) into a single whole-library scan.
	watchLibraryDirCap = 8
	// watchLookWait bounds the wait a batch shares on its new looks at
	// folders back from an outage; a look that answers later counts at a
	// later tick.
	watchLookWait = 5 * time.Second
	// watchYieldWait bounds a person's change's wait for the watcher's scan
	// in flight to stop; past it the change meets the catalog's lease as it
	// would have.
	watchYieldWait = 5 * time.Second
)

// watchDegradedChecks are how long after each start the watcher is asked
// whether its live layer armed: one that reads degraded then is started
// again while a later check is left, and at the last is left running as it
// is until the server restarts, since a library past the kernel's watch
// budget reads degraded at every start.
var watchDegradedChecks = []time.Duration{10 * time.Minute, 10 * time.Minute, time.Hour, 6 * time.Hour}

// watchPending is the watcher's scan queue: folders WaxBin settled and
// the libraries its tick asked about, taken by the scan worker. covered
// is, by library pid, the end of the last whole scan known to have
// reached its folder; scoped the job rows of the server's scoped scans
// (the queue's folder scans, a tool's of its outputs), which a job row
// cannot tell from a whole scan; out the looks at folders
// back from an outage still out at the end of a batch.
type watchPending struct {
	settle  time.Duration
	wake    chan struct{}
	mu      sync.Mutex
	dirs    map[string]time.Time // folder -> when it is due
	ticks   map[string]bool
	covered map[string]int64
	seeded  bool
	scoped  map[model.PID]bool
	out     map[*folderLook]bool
}

func newWatchPending(settle time.Duration) *watchPending {
	return &watchPending{
		settle: cmp.Or(settle, watchSettleDefault), wake: make(chan struct{}, 1),
		dirs: map[string]time.Time{}, ticks: map[string]bool{}, covered: map[string]int64{},
		scoped: map[model.PID]bool{}, out: map[*folderLook]bool{},
	}
}

// note queues a settled folder, due now.
func (p *watchPending) note(dir string, now time.Time) {
	p.mu.Lock()
	p.dirs[dir] = now
	p.mu.Unlock()
	p.signal()
}

// tick queues a library's backstop question.
func (p *watchPending) tick(pid string) {
	p.mu.Lock()
	p.ticks[pid] = true
	p.mu.Unlock()
	p.signal()
}

func (p *watchPending) signal() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// renote puts back folders taken but not scanned: each waits a whole
// settle window out again rather than hammering a busy catalog.
func (p *watchPending) renote(dirs []string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, dir := range dirs {
		p.dirs[dir] = now.Add(p.settle)
	}
}

// due removes and returns every folder due by now, in a stable order,
// and every library a tick asked about.
func (p *watchPending) due(now time.Time) (dirs, ticks []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for dir, at := range p.dirs {
		if !at.After(now) {
			dirs = append(dirs, dir)
			delete(p.dirs, dir)
		}
	}
	slices.Sort(dirs)
	ticks = slices.Sorted(maps.Keys(p.ticks))
	clear(p.ticks)
	return dirs, ticks
}

// seed counts the libraries the process starts with as covered at its
// start, once, reporting whether this call did: the startup scan, or none
// when it is off, stands for them.
func (p *watchPending) seed(roots []watch.Root, at int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.seeded {
		return false
	}
	p.seeded = true
	for _, r := range roots {
		p.covered[string(r.LibraryPID)] = max(p.covered[string(r.LibraryPID)], at)
	}
	return true
}

// cover records a whole scan of pid that ended at.
func (p *watchPending) cover(pid string, at int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.covered[pid] = max(p.covered[pid], at)
}

// scopedJob records the job row of a scoped scan.
func (p *watchPending) scopedJob(pid model.PID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scoped[pid] = true
}

// wasScoped reports whether a job row is a scoped scan's, forgetting those
// that left the window read.
func (p *watchPending) wasScoped(window []*model.Job) func(model.PID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.scoped, func(pid model.PID, _ bool) bool {
		return !slices.ContainsFunc(window, func(j *model.Job) bool { return j.PID == pid })
	})
	scoped := maps.Clone(p.scoped)
	return func(pid model.PID) bool { return scoped[pid] }
}

// lookOut reports whether look was still out at the end of an earlier
// batch.
func (p *watchPending) lookOut(look *folderLook) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out[look]
}

// looksOut records the looks still out at the end of a batch, forgetting
// those that have answered since.
func (p *watchPending) looksOut(looks []*folderLook) {
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.out, func(look *folderLook, _ bool) bool {
		select {
		case <-look.done:
			return true
		default:
			return false
		}
	})
	for _, look := range looks {
		p.out[look] = true
	}
}

func (p *watchPending) coveredAt(pid string) (int64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, ok := p.covered[pid]
	return at, ok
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

func (y *watchYield) held() bool {
	y.mu.Lock()
	defer y.mu.Unlock()
	return y.holds > 0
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

// watchEngine is the watch.Engine WaxDeck runs WaxBin's watcher over. It
// never blocks and never touches the disk: a rescan joins the queue.
type watchEngine struct{ l *Roots }

// Roots answers every root of the table, present or not: the live layer
// arms one that is out of reach at the tick that finds it back.
func (e watchEngine) Roots(context.Context) ([]watch.Root, error) {
	roots := e.l.libraryRoots()
	out := make([]watch.Root, 0, len(roots))
	for _, r := range roots {
		out = append(out, watch.Root{LibraryPID: model.PID(r.PID), Path: r.Path})
	}
	return out, nil
}

// Rescan queues a settled folder, or with none, a tick's question.
func (e watchEngine) Rescan(_ context.Context, pid model.PID, dir string, _ bool) (bool, error) {
	if hook := e.l.watchRescanHook.Load(); hook != nil {
		(*hook)(pid, dir)
	}
	if dir == "" {
		e.l.watchQueue.tick(string(pid))
	} else {
		e.l.watchQueue.note(dir, time.Now())
	}
	return false, nil
}

// Analyze and SyncSources stay off: WaxDeck's own schedules own them.
func (watchEngine) Analyze(context.Context) error     { return nil }
func (watchEngine) SyncSources(context.Context) error { return nil }

// watchLibraries runs the live watcher until ctx ends. Spawned by Open
// under the supervised group; an error return restarts it with backoff.
// WaxBin's watcher refuses an empty root set, so a server with no library
// yet waits for the first one.
func (l *Roots) watchLibraries(ctx context.Context) error {
	start, _ := watchEngine{l}.Roots(ctx)
	if l.watchQueue.seed(start, l.Jobs.openedAtNS) {
		l.noteMissingAtStart(ctx)
	}
	for {
		roots := l.awaitWatchRoots(ctx)
		if roots == nil {
			return nil
		}
		restart, err := l.runWatcher(ctx, roots)
		if !restart {
			return err
		}
	}
}

// awaitWatchRoots answers the root set once it is not empty, nil when ctx
// ends first.
func (l *Roots) awaitWatchRoots(ctx context.Context) []watch.Root {
	for {
		if roots, _ := (watchEngine{l}).Roots(ctx); len(roots) > 0 {
			return roots
		}
		select {
		case <-ctx.Done():
			return nil
		case <-l.watchNudge:
		}
	}
}

// runWatcher runs one watcher over roots, reporting whether it is to start
// again: one whose live layer reads degraded at its check (an inotify
// budget another process had spent, say) is restarted, on the backing-off
// schedule of watchDegradedChecks. One healthy at its check runs on.
func (l *Roots) runWatcher(ctx context.Context, roots []watch.Root) (bool, error) {
	w := watch.New(watchEngine{l}, roots, watch.Options{
		Live:         true,
		Interval:     cmp.Or(l.watchTick, watchTickDefault),
		WriteSettle:  l.watchQueue.settle,
		MaxWatchDirs: int(l.watchMaxDirs.Load()),
	}, l.log)
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	checks := watchDegradedChecks
	if short := l.watchDegradedChecks.Load(); short != nil {
		checks = *short
	}
	var restart atomic.Bool
	if n := int(l.watchDegraded.Load()); n < len(checks) {
		l.workers.GoOnce(runCtx, "library-watch-check", func(ctx context.Context) error {
			t := time.NewTimer(checks[n])
			defer t.Stop()
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
			}
			if !w.Degraded() {
				return nil
			}
			if int(l.watchDegraded.Add(1)) == len(checks) {
				l.log.Warn("the library watcher still cannot watch every folder; its live events stay as they are until the server restarts, and rescans cover the rest")
				return nil
			}
			l.log.Warn("the library watcher could not watch every folder; starting it again, and rescans cover what it misses meanwhile")
			restart.Store(true)
			stop()
			return nil
		})
	}
	// Run ends canceled on shutdown and on a restart; any other end is the
	// supervisor's to retry.
	err := w.Run(runCtx)
	switch {
	case ctx.Err() != nil:
		return false, nil
	case restart.Load():
		return true, nil
	}
	return false, err
}

// watchScanWorker runs the scans the watcher queues, off its loop.
// Spawned by Open beside watchLibraries.
func (l *Roots) watchScanWorker(ctx context.Context) error {
	sweep := time.NewTicker(watchSweepEvery)
	defer sweep.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-l.watchQueue.wake:
		case <-sweep.C:
		}
		if dirs, ticks := l.watchQueue.due(time.Now()); len(dirs) > 0 || len(ticks) > 0 {
			l.runWatchScans(ctx, dirs, ticks)
		}
	}
}

// runWatchScans scans one batch: settled folders, and whole libraries a
// tick found due. It defers whole while a catalog job runs, the way
// SweepDiscoveries does: a scan mid-import would only lose the shared
// filesystem lease. A person's change holding the watcher defers the rest
// of the batch the same way. A tick's question is not kept: the next tick
// asks.
func (l *Roots) runWatchScans(ctx context.Context, due, ticks []string) {
	requeue := func(dirs []string) {
		l.watchQueue.renote(dirs, time.Now())
	}
	if l.watchYield.held() {
		requeue(due)
		return
	}
	if running, err := l.Jobs.catalogJobRunning(ctx); err != nil || running {
		requeue(due)
		return
	}
	roots := l.libraryRoots()
	byLib := map[string][]string{}
	whole := map[string]bool{}
	for _, dir := range due {
		pid, err := l.Grants.libraryForPath(ctx, dir)
		if err != nil {
			requeue([]string{dir})
			continue
		}
		if pid == "" {
			continue // outside every root by the time it settled
		}
		// The root's own folder, which an overflow schedules, is the whole
		// library.
		if root, ok := rootOfPID(roots, pid); ok && filepath.Clean(dir) == filepath.Clean(root.Path) {
			whole[pid] = true
		}
		byLib[pid] = append(byLib[pid], dir)
	}
	for _, pid := range l.wholeScansDue(ctx, ticks, roots, time.Now()) {
		whole[pid] = true
	}
	pids := slices.Sorted(maps.Keys(byLib))
	for _, pid := range slices.Sorted(maps.Keys(whole)) {
		if _, ok := byLib[pid]; !ok {
			pids = append(pids, pid)
		}
	}
	for n, pid := range pids {
		dirs := byLib[pid]
		scanDirs := dirs
		if whole[pid] || len(dirs) > watchLibraryDirCap {
			scanDirs = []string{""}
		}
		for i, dir := range scanDirs {
			if ctx.Err() != nil {
				return
			}
			// A person's change holds the watcher: what has not scanned
			// waits a settle window out, and a tick's whole scan is asked
			// again at a later tick.
			yield := func() {
				if dir == "" {
					requeue(dirs)
				} else {
					requeue(dirs[i:])
				}
				for _, later := range pids[n+1:] {
					requeue(byLib[later])
				}
			}
			scanCtx, end, ok := l.watchYield.begin(ctx)
			if !ok {
				yield()
				return
			}
			inline := l.Jobs.inlineCall("scan")
			res, err := l.lib.Scan(scanCtx, waxbin.ScanRequest{LibraryPID: model.PID(pid), SubPath: dir})
			inline()
			yielded := end()
			ended := time.Now().UnixNano()
			l.Jobs.keepScanFollowUp(ctx, res)
			if err != nil {
				if yielded {
					yield()
					return
				}
				if jobs.IsLeaseHeld(err) {
					// Another filesystem mutator took the lease since the
					// check above; what has not scanned waits it out.
					if dir == "" {
						requeue(dirs)
					} else {
						requeue(dirs[i:])
					}
					break
				}
				l.log.Warn("library watch scan", "library", pid, "dir", dir, "err", classify(err))
				continue
			}
			// No job keeps this scan's runs, and a folder back from an
			// outage is first scanned here.
			l.noteReach(ctx, res.Runs, ended)
			switch {
			case dir != "" && res.Total.Changed():
				l.watchQueue.scopedJob(res.JobPID)
			case dir == "" && reachedFolder(res.Runs, pid):
				l.watchQueue.cover(pid, ended)
			}
			if hook := l.watchScanHook.Load(); hook != nil {
				(*hook)(pid, dir)
			}
		}
	}
}

// wholeScansDue answers the library among ticks whose whole rescan is
// due at when, at most one a batch so that libraries due together are
// scanned a tick apart: first one whose last scan found its folder missing
// once a look finds it back, then one no whole scan has covered since it
// joined the table (a root the command line added), both whatever the
// interval, then the one whose interval passed longest ago since a whole
// scan that reached its folder ended. The catalog's jobs are read once,
// and only when this side's own record leaves a library due.
func (l *Roots) wholeScansDue(ctx context.Context, ticks []string, roots []Root, when time.Time) []string {
	var stale []string
	var away []Root
	every := int64(l.watchRescan)
	now := when.UnixNano()
	for _, pid := range ticks {
		root, ok := rootOfPID(roots, pid)
		switch {
		case !ok:
			// Left the table since the tick asked.
		case l.rootReach.unreachable(model.PID(pid)):
			away = append(away, root)
		default:
			if at, ok := l.watchQueue.coveredAt(pid); !ok || every > 0 && now-at >= every {
				stale = append(stale, pid)
			}
		}
	}
	if back := l.foldersBack(ctx, away); len(back) > 0 {
		return back[:1]
	}
	if len(stale) == 0 {
		return nil
	}
	last := l.lastWholeScans(ctx)
	pick, pickAt := "", int64(0)
	for _, pid := range stale {
		if at, ok := last[pid]; ok {
			l.watchQueue.cover(pid, at)
		}
		at, ok := l.watchQueue.coveredAt(pid)
		switch {
		case !ok:
			return []string{pid}
		case every <= 0 || now-at < every:
		case pick == "" || at < pickAt:
			pick, pickAt = pid, at
		}
	}
	if pick == "" {
		return nil
	}
	return []string{pick}
}

// foldersBack answers the libraries among away whose folder a look finds
// there now.
func (l *Roots) foldersBack(ctx context.Context, away []Root) []string {
	found := l.lookAtFolders(ctx, away)
	var back []string
	for _, r := range away {
		if answer, ok := found[r.PID]; ok && answer == folderListed {
			back = append(back, r.PID)
		}
	}
	return back
}

// noteMissingAtStart looks at every library's folder as the watcher first
// starts and notes each one found missing unreachable, as a scan finding
// it so would: with no startup scan nothing else says so, and the per-tick
// look then scans it once it is back.
func (l *Roots) noteMissingAtStart(ctx context.Context) {
	roots := l.libraryRoots()
	found := l.lookAtFolders(ctx, roots)
	var runs []scan.Result
	for _, r := range roots {
		if answer, ok := found[r.PID]; ok && answer == folderMissing {
			runs = append(runs, scan.Result{LibraryPID: model.PID(r.PID), RootUnreachable: true})
		}
	}
	if len(runs) > 0 {
		l.noteReach(ctx, runs, time.Now().UnixNano())
	}
}

// lookAtFolders answers, by library pid, what a look at each root's folder
// found, for the looks that answered in time. The looks are the console
// create's, one per folder however often it is asked, so a hung mount
// holds one worker; they share one bounded wait, and one still out from an
// earlier batch is not waited on again, so a mount that stays hung stalls
// no later tick.
func (l *Roots) lookAtFolders(ctx context.Context, roots []Root) map[string]folderAnswer {
	type asked struct {
		pid  string
		look *folderLook
	}
	var looks []asked
	for _, r := range roots {
		if look, err := l.folderLookAt(r.Path); err == nil {
			looks = append(looks, asked{r.PID, look})
		}
	}
	if len(looks) == 0 {
		return nil
	}
	timer := time.NewTimer(watchLookWait)
	defer timer.Stop()
wait:
	for _, a := range looks {
		if l.watchQueue.lookOut(a.look) {
			continue
		}
		select {
		case <-a.look.done:
		case <-timer.C:
			break wait
		case <-ctx.Done():
			return nil
		}
	}
	found := map[string]folderAnswer{}
	var out []*folderLook
	for _, a := range looks {
		select {
		case <-a.look.done:
			found[a.pid] = a.look.answer
		default:
			out = append(out, a.look)
		}
	}
	l.watchQueue.looksOut(out)
	return found
}

// lastWholeScans answers, by library pid, the end of the newest scan the
// catalog keeps that reached the library's folder: the startup scan, a
// manual rescan, the scheduled scan and a create's scan.
func (l *Roots) lastWholeScans(ctx context.Context) map[string]int64 {
	out := map[string]int64{}
	jobs, err := l.lib.Jobs(ctx, reachSeedWindow)
	if err != nil {
		return out
	}
	scoped := l.watchQueue.wasScoped(jobs)
	for _, j := range jobs {
		if j.Kind != "scan" || j.State != model.JobDone || scoped(j.PID) {
			continue
		}
		var r struct{ Runs []scan.Result }
		if json.Unmarshal([]byte(j.Result), &r) != nil {
			continue
		}
		for _, run := range r.Runs {
			if pid := string(run.LibraryPID); !run.RootUnreachable && j.FinishedAt > out[pid] {
				out[pid] = j.FinishedAt
			}
		}
	}
	return out
}

// reachedFolder reports whether a scan's runs found the folder of pid.
func reachedFolder(runs []scan.Result, pid string) bool {
	return slices.ContainsFunc(runs, func(run scan.Result) bool {
		return string(run.LibraryPID) == pid && !run.RootUnreachable
	})
}

// rootOfPID is the root table's entry for the library pid.
func rootOfPID(roots []Root, pid string) (Root, bool) {
	i := slices.IndexFunc(roots, func(r Root) bool { return r.PID == pid })
	if i < 0 {
		return Root{}, false
	}
	return roots[i], true
}
