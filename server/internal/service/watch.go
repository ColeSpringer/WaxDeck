package service

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/jobs"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/scan"
	"github.com/colespringer/waxbin/watch"
)

// The library watcher notices files placed into the roots by hand - not
// through a client - and catalogs them without waiting for a manual
// rescan or the scan schedule. WaxBin's watcher holds the live events, a
// unit per root, and waits out a settle window per folder, so a
// multi-file album copy lands as one scoped incremental scan of a
// finished folder: this file is its engine. A settled folder joins
// WaxDeck's own scan queue, which a worker drains off the watcher's loop,
// so a long scan never holds events back.
//
// WaxBin also asks for whole scans: a root's catch-up once its watch is
// armed (at the start, when it is added, when its folder is back, after
// lost events), and every library at each timed rescan. A whole ask
// waits in the queue through a person's hold, a running catalog job, a
// held lease or a catalog hand-off. It is dropped when its library left
// the table, when its scan fails for another reason, or, as the first
// ask of a library the process starts with, when the start's own scan
// stands for it (startScanCovered). Every scan the watcher runs steps
// aside for a person's change to a library's files (holdWatcher).

const (
	// watchSettleDefault is how long a folder must stay event-quiet before
	// its rescan fires: long enough for a slow album copy to finish, short
	// enough that a dropped file appears while the person who dropped it
	// is still looking.
	watchSettleDefault = 10 * time.Second
	// watchSweepEvery paces the queue's look for requeued folders.
	watchSweepEvery = time.Second
	// watchLibraryDirCap collapses a flood of pending folders under one
	// library (a deep tree move) into a single whole-library scan.
	watchLibraryDirCap = 8
	// watchYieldWait bounds a person's change's wait for the watcher's scan
	// in flight to stop; past it the change meets the catalog's lease as it
	// would have.
	watchYieldWait = 5 * time.Second
	// bootLookWait bounds the look at a start library's folder when the
	// start scan is off (noteFolderReach): a mount that does not answer in
	// time is noted nothing of.
	bootLookWait = 5 * time.Second
	// watchNoSchedule is WaxBin's timed rescan interval when the timed
	// rescan is off: a century, since WaxBin reads no interval as its
	// default.
	watchNoSchedule = 100 * 365 * 24 * time.Hour
)

// watchPending is the watcher's scan queue, taken by the scan worker:
// folders WaxBin settled, and the libraries it asked to scan whole, each
// kept until it scans. boot holds the libraries the process started with
// whose first whole ask has not come yet.
type watchPending struct {
	settle time.Duration
	wake   chan struct{}
	mu     sync.Mutex
	dirs   map[string]time.Time // folder -> when it is due
	whole  map[string]wholeAsk  // library pid -> its whole ask
	boot   map[string]bool
	booted bool
}

// wholeAsk is a library's whole scan asked for: when it is due, and
// whether it is the library's first since the process started.
type wholeAsk struct {
	at   time.Time
	boot bool
}

func newWatchPending(settle time.Duration) *watchPending {
	return &watchPending{
		settle: cmp.Or(settle, watchSettleDefault), wake: make(chan struct{}, 1),
		dirs: map[string]time.Time{}, whole: map[string]wholeAsk{}, boot: map[string]bool{},
	}
}

// note queues a settled folder, due now.
func (p *watchPending) note(dir string, now time.Time) {
	p.mu.Lock()
	p.dirs[dir] = now
	p.mu.Unlock()
	p.signal()
}

// ask queues a whole scan of the library pid, due now. Only a library's
// first ask is a boot ask, and one joining an ask already queued is not.
func (p *watchPending) ask(pid string, now time.Time) {
	p.mu.Lock()
	boot := p.boot[pid]
	delete(p.boot, pid)
	_, queued := p.whole[pid]
	p.whole[pid] = wholeAsk{at: now, boot: boot && !queued}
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

// reask puts back whole asks taken but not scanned (pid -> boot ask), each
// a settle window out as renote does. One asked again meanwhile stays as
// it was asked, and is no boot ask unless both are.
func (p *watchPending) reask(asks map[string]bool, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for pid, boot := range asks {
		if cur, ok := p.whole[pid]; ok {
			cur.boot = cur.boot && boot
			p.whole[pid] = cur
			continue
		}
		p.whole[pid] = wholeAsk{at: now.Add(p.settle), boot: boot}
	}
}

// due removes and returns every folder due by now, in a stable order, and
// every whole ask due by now (pid -> boot ask).
func (p *watchPending) due(now time.Time) (dirs []string, whole map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for dir, at := range p.dirs {
		if !at.After(now) {
			dirs = append(dirs, dir)
			delete(p.dirs, dir)
		}
	}
	slices.Sort(dirs)
	for pid, a := range p.whole {
		if !a.at.After(now) {
			if whole == nil {
				whole = map[string]bool{}
			}
			whole[pid] = a.boot
			delete(p.whole, pid)
		}
	}
	return dirs, whole
}

// startBoot marks the libraries the process starts with, once: the first
// whole ask of each is a boot ask.
func (p *watchPending) startBoot(roots []Root) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.booted {
		return
	}
	p.booted = true
	for _, r := range roots {
		p.boot[r.PID] = true
	}
}

// endBoot forgets the libraries whose first ask has not come: a watcher
// started again scans every library once it is armed.
func (p *watchPending) endBoot() {
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.boot)
}

// startLaunch is how this start's own scan of every library launched:
// settled once the launch returned, job its job, "" when it could not
// launch.
type startLaunch struct {
	mu      sync.Mutex
	settled bool
	job     model.PID
}

// startupScanLaunched records how the startup scan's launch settled: its
// job, or "" when it could not launch.
func (l *Roots) startupScanLaunched(job model.PID) {
	s := &l.startLaunch
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settled, s.job = true, job
}

func (s *startLaunch) read() (model.PID, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.job, s.settled
}

// startScanCovered reports whether this start stands for the first whole
// ask of the library pid, and whether that is known yet. With the startup
// scan turned off by the operator it stands for every one. Otherwise only
// a startup scan that ended done and reached the library's folder does:
// none launched (no configured root), one that could not launch (another
// catalog job held the catalog), was canceled or failed, or found the
// folder out of reach covers nothing. It is not known while the launch has
// not settled or its job runs.
func (l *Roots) startScanCovered(ctx context.Context, pid string) (covered, known bool) {
	if l.startScanOff {
		return true, true
	}
	if !l.startupScan {
		return false, true
	}
	job, settled := l.startLaunch.read()
	switch {
	case !settled:
		return false, false
	case job == "":
		return false, true
	}
	j, err := l.lib.Job(ctx, job)
	switch {
	case err != nil:
		return false, true
	case j.State == model.JobRunning:
		return false, false
	case j.State != model.JobDone:
		return false, true
	}
	var r struct{ Runs []scan.Result }
	if json.Unmarshal([]byte(j.Result), &r) != nil {
		return false, true
	}
	return reachedFolder(r.Runs, pid), true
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
// arms one that is out of reach once it finds it back.
func (e watchEngine) Roots(context.Context) ([]watch.Root, error) {
	roots := e.l.libraryRoots()
	out := make([]watch.Root, 0, len(roots))
	for _, r := range roots {
		out = append(out, watch.Root{LibraryPID: model.PID(r.PID), Path: r.Path})
	}
	return out, nil
}

// Rescan queues a settled folder, or with none, a whole ask.
func (e watchEngine) Rescan(_ context.Context, pid model.PID, dir string, _ bool) (bool, error) {
	if hook := e.l.watchRescanHook.Load(); hook != nil {
		(*hook)(pid, dir)
	}
	if dir == "" {
		e.l.watchQueue.ask(string(pid), time.Now())
	} else {
		e.l.watchQueue.note(dir, time.Now())
	}
	return false, nil
}

// Analyze and SyncSources stay off: WaxDeck's own schedules own them.
func (watchEngine) Analyze(context.Context) error     { return nil }
func (watchEngine) SyncSources(context.Context) error { return nil }

// watchOptions is how WaxDeck runs WaxBin's watcher: live events, the
// timed rescan every watchRescan (none when it is zero), the root table
// followed every watchTick (zero leaves WaxBin's default), and the write
// probe's file ignored.
func (l *Roots) watchOptions() watch.Options {
	return watch.Options{
		Live:         true,
		Interval:     cmp.Or(l.watchRescan, watchNoSchedule),
		RootInterval: l.watchTick,
		WriteSettle:  l.watchQueue.settle,
		Ignore:       isWriteProbe,
	}
}

// watchLibraries runs the live watcher until ctx ends. Spawned by Open
// under the supervised group, even with no library yet: the watcher idles
// until the first one. An error return (a panic in the watcher) restarts
// it with backoff, as a new watcher.
func (l *Roots) watchLibraries(ctx context.Context) error {
	w := watch.New(watchEngine{l}, l.watchOptions(), l.log)
	l.watchQueue.startBoot(l.libraryRoots())
	defer l.watchQueue.endBoot()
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
		if dirs, whole := l.watchQueue.due(time.Now()); len(dirs) > 0 || len(whole) > 0 {
			l.runWatchScans(ctx, dirs, whole)
		}
	}
}

// runWatchScans scans one batch: settled folders, and the libraries asked
// to scan whole (pid -> boot ask). It defers the batch whole while a
// catalog job runs, the way SweepDiscoveries does: a scan mid-import would
// only lose the shared filesystem lease. A person's change holding the
// watcher, or a hand-off cutting a scan short, defers the rest of the
// batch the same way. A whole ask is dropped only when its library left
// the table, as a boot ask the start's own scan stands for, or when its
// scan fails for a reason other than a person's hold, a held lease or a
// hand-off.
func (l *Roots) runWatchScans(ctx context.Context, due []string, asks map[string]bool) {
	// pending are the asks this batch scans: what goes back puts them back.
	pending := maps.Clone(asks)
	putBack := func(dirs []string, pids ...string) {
		l.watchQueue.renote(dirs, time.Now())
		back := map[string]bool{}
		for _, pid := range pids {
			if boot, ok := pending[pid]; ok {
				back[pid] = boot
			}
		}
		l.watchQueue.reask(back, time.Now())
	}
	if l.watchYield.held() {
		putBack(due, slices.Collect(maps.Keys(pending))...)
		return
	}
	if running, err := l.Jobs.catalogJobRunning(ctx); err != nil || running {
		putBack(due, slices.Collect(maps.Keys(pending))...)
		return
	}
	roots := l.libraryRoots()
	byLib := map[string][]string{}
	whole := map[string]bool{}
	for _, dir := range due {
		pid, err := l.Grants.libraryForPath(ctx, dir)
		if err != nil {
			putBack([]string{dir})
			continue
		}
		if pid == "" {
			continue // outside every root by the time it settled, as a renamed root's parent is
		}
		// The root's own folder, where a file event in it lands, is the
		// whole library.
		if root, ok := rootOfPID(roots, pid); ok && filepath.Clean(dir) == filepath.Clean(root.Path) {
			whole[pid] = true
		}
		byLib[pid] = append(byLib[pid], dir)
	}
	for _, pid := range slices.Sorted(maps.Keys(asks)) {
		if _, ok := rootOfPID(roots, pid); !ok {
			delete(pending, pid) // left the table since it was asked
			continue
		}
		if asks[pid] {
			covered, known := l.startScanCovered(ctx, pid)
			if !known {
				putBack(nil, pid)
				delete(pending, pid)
				continue
			}
			if covered {
				if l.startScanOff {
					l.noteFolderReach(ctx, pid, roots)
				}
				delete(pending, pid)
				continue
			}
		}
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
			// What has not scanned goes back: this library's folders from
			// this one on and its whole ask.
			unscanned := func() {
				if dir == "" {
					putBack(dirs, pid)
				} else {
					putBack(dirs[i:], pid)
				}
			}
			// A person's change holds the watcher, or the catalog is handed
			// off: every later library's goes back too.
			deferRest := func() {
				unscanned()
				for _, later := range pids[n+1:] {
					putBack(byLib[later], later)
				}
			}
			scanCtx, end, ok := l.watchYield.begin(ctx)
			if !ok {
				deferRest()
				return
			}
			inline := l.Jobs.inlineCall("scan")
			res, err := l.lib.Scan(scanCtx, waxbin.ScanRequest{LibraryPID: model.PID(pid), SubPath: dir})
			inline()
			yielded := end()
			ended := time.Now().UnixNano()
			l.Jobs.keepScanFollowUp(ctx, res)
			if err != nil {
				// A hand-off's scan may answer canceled rather than closed:
				// the flag says it cut this one. The next batch waits it out.
				if yielded || KindOf(err) == KindMaintenance || l.library.Maintenance() {
					deferRest()
					return
				}
				if jobs.IsLeaseHeld(err) {
					// Another filesystem mutator took the lease since the
					// check above; what has not scanned waits it out.
					unscanned()
					break
				}
				l.log.Warn("library watch scan", "library", pid, "dir", dir, "err", classify(err))
				continue
			}
			// No job keeps this scan's runs, and a folder back from an
			// outage is first scanned here.
			l.noteReach(ctx, res.Runs, ended)
			if hook := l.watchScanHook.Load(); hook != nil {
				(*hook)(pid, dir)
			}
		}
	}
}

// noteFolderReach looks once at the folder of the library pid, whose first
// whole ask the start scan being off dropped, and notes what a scan would
// find: unreachable when it is missing, reached when it lists. Nothing
// else says so at this start, and the reach seeded from the last run's
// scans may be stale. The look is the console create's, bounded, and any
// other answer notes nothing.
func (l *Roots) noteFolderReach(ctx context.Context, pid string, roots []Root) {
	root, ok := rootOfPID(roots, pid)
	if !ok {
		return
	}
	look, err := l.folderLookAt(root.Path)
	if err != nil {
		return
	}
	t := time.NewTimer(bootLookWait)
	defer t.Stop()
	select {
	case <-look.done:
	case <-t.C:
		return
	case <-ctx.Done():
		return
	}
	switch look.answer {
	case folderMissing, folderListed:
		run := scan.Result{LibraryPID: model.PID(pid), RootUnreachable: look.answer == folderMissing}
		l.noteReach(ctx, []scan.Result{run}, time.Now().UnixNano())
	}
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
