package service

// What the console says of each root beyond the catalog's own policy:
// whether its folder is in reach, by the scans and the watcher's looks,
// and whether the server can write a managed one.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"sync"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/scan"
)

// reachSeedWindow is how many of the catalog's newest jobs a start reads
// for each library's last scan.
const reachSeedWindow = 64

// rootReach is each library's reach, by library pid: whether its folder
// was out of reach at the newest word of a scan or of the watcher's
// looks, why, and the known files the last whole scan held, each with its
// own time, so an older word or count read late never lands over a newer
// one.
type rootReach struct {
	mu    sync.Mutex
	byLib map[model.PID]reachAt
}

// reachAt is one library's record. held says a scan found the folder out
// of reach for a reason a stat cannot see (standing empty, unreadable),
// which only a later scan that reaches it lifts. atNS dates the reach
// word, heldAtNS the held count.
type reachAt struct {
	unreachable bool
	reason      model.RootReason
	missingHeld int
	held        bool
	atNS        int64
	heldAtNS    int64
}

func (r *rootReach) unreachable(pid model.PID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byLib[pid].unreachable
}

// listing is what the console shows of the library pid's reach: whether
// the folder is out of reach, why when it is and the word named a reason,
// and the known files the last whole scan kept though it did not find them.
func (r *rootReach) listing(pid model.PID) (unreachable bool, reason string, missingHeld int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := r.byLib[pid]
	if at.unreachable {
		reason = string(at.reason)
	}
	return at.unreachable, reason, at.missingHeld
}

// outOfReach reports whether the library pid's folder was out of reach at
// the newest word of a scan or of the watcher's looks.
func (l *Roots) outOfReach(pid model.PID) bool {
	return l.rootReach.unreachable(pid)
}

// held reports whether a scan, this run's or the last run's, found the
// library's folder standing empty or unreadable, and nothing reached it
// since.
func (r *rootReach) held(pid model.PID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byLib[pid].held
}

// reachNews is what words changed: the libraries that went out of reach,
// those that came back, those found reachable the first time this process
// saw one, and whether any library's record moved as the console shows it.
type reachNews struct {
	gone, back, first []reachChange
	moved             bool
}

// reachChange names a library whose reach moved: its pid, what the word
// called it (a scan's display root, a look's path), and why it is out of
// reach.
type reachChange struct {
	pid    model.PID
	name   string
	reason model.RootReason
}

func (n *reachNews) add(o reachNews) {
	n.gone = append(n.gone, o.gone...)
	n.back = append(n.back, o.back...)
	n.first = append(n.first, o.first...)
	n.moved = n.moved || o.moved
}

func (n reachNews) empty() bool {
	return !n.moved && len(n.gone)+len(n.back)+len(n.first) == 0
}

// note takes one scan's runs, which began at startNS and ended at endNS.
// A run lands at startNS, so a look made while a scan of several
// libraries walked others wins over it. A run that found the folder
// standing empty or unreadable, which no look sees, lands at endNS. A
// whole scan's held count dates from endNS and lands when it is the
// newest count, whether or not the run's reach does. A scan of one folder
// (not whole) counts the files it held under that folder alone, so the
// library's held count stays the last whole scan's.
func (r *rootReach) note(runs []scan.Result, startNS, endNS int64, whole bool) reachNews {
	r.mu.Lock()
	defer r.mu.Unlock()
	var news reachNews
	for _, run := range runs {
		if run.LibraryPID == "" {
			continue
		}
		prev := r.byLib[run.LibraryPID]
		next := reachAt{unreachable: run.RootUnreachable, missingHeld: prev.missingHeld, atNS: startNS, heldAtNS: prev.heldAtNS}
		if whole {
			next.missingHeld, next.heldAtNS = run.MissingHeld, endNS
		}
		if run.RootUnreachable {
			next.reason = run.RootReason
			next.held = run.RootReason == model.RootEmpty || run.RootReason == model.RootUnreadable
		}
		if next.held {
			next.atNS = endNS
		}
		r.land(&news, run.LibraryPID, run.LibraryName, next)
	}
	return news
}

// noteWord takes a word of the watcher's looks at the library pid, found
// at atNS. A word that the folder is there does not lift what a scan
// held, since an empty mount point passes a stat. A word that agrees with
// the record and names no other reason adds nothing, so a scan read late
// that ended before it still lands. The held count is the scans' alone.
func (r *rootReach) noteWord(pid model.PID, reachable bool, reason model.RootReason, atNS int64) reachNews {
	r.mu.Lock()
	defer r.mu.Unlock()
	var news reachNews
	prev, seen := r.byLib[pid]
	switch {
	case reachable && prev.held:
		return news
	case seen && prev.unreachable != reachable && (reachable || reason == "" || reason == prev.reason):
		return news
	}
	r.land(&news, pid, "", reachAt{unreachable: !reachable, reason: reason, missingHeld: prev.missingHeld, atNS: atNS, heldAtNS: prev.heldAtNS})
	return news
}

// land puts next in the library pid's record unless a newer word is
// there, and its held count unless a newer count is, adding to news what
// it moved. Called under mu.
func (r *rootReach) land(news *reachNews, pid model.PID, name string, next reachAt) {
	if r.byLib == nil {
		r.byLib = map[model.PID]reachAt{}
	}
	prev, seen := r.byLib[pid]
	if prev.heldAtNS > next.heldAtNS {
		next.missingHeld, next.heldAtNS = prev.missingHeld, prev.heldAtNS
	}
	if seen && prev.atNS > next.atNS {
		if next.heldAtNS == prev.heldAtNS {
			return
		}
		counted := prev
		counted.missingHeld, counted.heldAtNS = next.missingHeld, next.heldAtNS
		r.byLib[pid] = counted
		news.moved = news.moved || counted.missingHeld != prev.missingHeld
		return
	}
	r.byLib[pid] = next
	change := reachChange{pid: pid, name: name, reason: next.reason}
	switch {
	case !seen && !next.unreachable:
		news.first = append(news.first, change)
	case prev.unreachable && !next.unreachable:
		news.back = append(news.back, change)
	case !prev.unreachable && next.unreachable:
		news.gone = append(news.gone, change)
	}
	if prev.unreachable != next.unreachable || prev.reason != next.reason || prev.missingHeld != next.missingHeld {
		news.moved = true
	}
}

// noteScanReach keeps what a finished scan job found of each library it
// walked. A cancel or failure cuts the last one short, before what it did
// not find is counted, so that run says no more than that the folder is
// there, and only once it read a file, or that it is out of reach. One that
// came at the next library's folder leaves no run, and the last is whole:
// its library's scan ended within the job then.
func (l *Roots) noteScanReach(ctx context.Context, j *model.Job) {
	if j.Kind != "scan" || j.State == model.JobRunning || j.Result == "" {
		return
	}
	var r struct{ Runs []scan.Result }
	if json.Unmarshal([]byte(j.Result), &r) != nil {
		return
	}
	runs, whole := r.Runs, !l.scopedScans.scoped(j)
	var news reachNews
	ended := func(run scan.Result) bool {
		_, at := l.lib.Scanned(run.LibraryPID)
		return j.StartedAt <= at.UnixNano() && at.UnixNano() <= j.FinishedAt
	}
	if last := len(runs) - 1; j.State != model.JobDone && last >= 0 && !runs[last].RootUnreachable && !ended(runs[last]) {
		if cut := runs[last]; cut.AudioFiles > cut.Errored {
			news = l.rootReach.note(runs[last:], j.StartedAt, j.FinishedAt, false)
		}
		runs = runs[:last]
	}
	news.add(l.rootReach.note(runs, j.StartedAt, j.FinishedAt, whole))
	l.noteReach(ctx, news)
}

// noteReach tells what words of the libraries' reach moved: it logs a
// library whose folder went out of reach once for the outage, offers the
// sidecar again a root whose folder is back, and tells every account when
// a library's record moved.
func (l *Roots) noteReach(ctx context.Context, news reachNews) {
	rootOf := func(c reachChange) (Root, bool) {
		return rootOfPID(l.libraryRoots(), string(c.pid))
	}
	for _, c := range news.gone {
		root, _ := rootOf(c)
		msg := "library root is not reachable; its items stay listed and play once it is back"
		if c.reason == model.RootEmpty {
			// WaxBin's own line names a CLI the image does not ship.
			msg = "library root is not reachable: its folder is empty where the catalog knows files, so its items stay listed. " +
				"Mount its volume (under Docker a volume mounted after the container started is seen once you restart the container), or if the library was emptied on purpose, use Mark gone files missing in its menu on the libraries screen"
		}
		l.log.Warn(msg, "library", root.Name, "path", cmp.Or(root.Path, c.name), "reason", c.reason)
	}
	for _, c := range news.back {
		if root, ok := rootOf(c); ok {
			l.offerFlowRootAgain(root.Name, root.Path)
		}
	}
	// First seen reachable, after a refusal no word saw the reason for.
	for _, c := range news.first {
		if root, ok := rootOf(c); ok && l.flowRefusedAt(root.Name, root.Path) {
			l.offerFlowRootAgain(root.Name, root.Path)
		}
	}
	if news.moved {
		l.Jobs.emitEveryoneEvent(ctx, eventLibraries)
	}
}

// scopedScans are the scans of one folder the server runs inline, which
// the job feed reads as any other scan job: a job's row does not say what
// it walked. Scans hold the catalog's file lease one at a time, so a scan
// job that began while such a scan was in flight is that scan.
type scopedScans struct {
	mu      sync.Mutex
	next    int
	running map[int]int64
	// ended is the jobs of the scans that returned, newest last, until the
	// feed reads them.
	ended []model.PID
}

// scopedScansKept bounds ended: a scan the feed read while it was in
// flight is never taken from it.
const scopedScansKept = 64

// begin marks a scan of one folder in flight until end, which takes the
// pid of its job ("" for none).
func (s *scopedScans) begin() (end func(job model.PID)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running == nil {
		s.running = map[int]int64{}
	}
	id := s.next
	s.next++
	s.running[id] = time.Now().UnixNano()
	return func(job model.PID) {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.running, id)
		if job != "" {
			s.ended = append(s.ended, job)
			if n := len(s.ended); n > scopedScansKept {
				s.ended = slices.Delete(s.ended, 0, n-scopedScansKept)
			}
		}
	}
}

// scoped reports whether the scan job j walked one folder, and forgets it.
func (s *scopedScans) scoped(j *model.Job) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.ended, j.PID); i >= 0 {
		s.ended = slices.Delete(s.ended, i, i+1)
		return true
	}
	for _, at := range s.running {
		if j.StartedAt >= at {
			return true
		}
	}
	return false
}

// scanJob is the job of a scan's result, "" for none.
func scanJob(res *waxbin.ScanResult) model.PID {
	if res == nil {
		return ""
	}
	return res.JobPID
}

// reachTell hands the news of the watcher's reach words to one worker at
// a time, so the hook, which runs under the watcher's lock, never waits
// on the log, the sidecar or the account table. What words bring while a
// pass runs, the next pass tells.
type reachTell struct {
	mu      sync.Mutex
	running bool
	news    reachNews
	// step runs as a pass's worker reaches each point of its life ("pass")
	// in a test. Nothing in the server sets it.
	step func(string)
}

func (t *reachTell) at(step string) {
	t.mu.Lock()
	fn := t.step
	t.mu.Unlock()
	if fn != nil {
		fn(step)
	}
}

// begin adds news for a pass and claims it, or leaves it to the pass
// running.
func (t *reachTell) begin(news reachNews) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.news.add(news)
	if t.running {
		return false
	}
	t.running = true
	return true
}

// take hands a pass what words brought.
func (t *reachTell) take() reachNews {
	t.mu.Lock()
	defer t.mu.Unlock()
	news := t.news
	t.news = reachNews{}
	return news
}

// more reports whether words brought news since the pass took it, and
// lets go when not.
func (t *reachTell) more() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.news.empty() {
		return true
	}
	t.running = false
	return false
}

func (t *reachTell) stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.running, t.news = false, reachNews{}
}

// tellReach tells news off the caller, one pass at a time.
func (l *Roots) tellReach(news reachNews) {
	t := &l.reachTell
	if news.empty() || !t.begin(news) {
		return
	}
	started := l.workers.GoOnce(l.procCtx, "reach-news", func(ctx context.Context) error {
		// Only a pass that panicked still holds the flag here.
		held := true
		defer func() {
			if held {
				t.stop()
			}
		}()
		for {
			news := t.take()
			t.at("pass")
			l.noteReach(ctx, news)
			if !t.more() {
				held = false
				return nil
			}
		}
	})
	if !started {
		t.stop()
	}
}

// flowRefusedAt reports whether the sidecar refused the root name at path.
func (l *Roots) flowRefusedAt(name, path string) bool {
	l.flowSyncMu.Lock()
	defer l.flowSyncMu.Unlock()
	return l.flowRefused[name].path == path
}

// offerFlowRootAgain forgets the sidecar refusing a root whose folder is
// back, which it refused while the folder was missing, and offers it the
// root again, off the caller. An engine that is away is offered nothing,
// so no refusal is remembered or warned of: its return offers every root.
func (l *Roots) offerFlowRootAgain(name, path string) {
	l.workers.GoOnce(l.procCtx, "flow-roots", func(ctx context.Context) error {
		flow := l.flowRootSync()
		away := flowEngineAway(flow)
		l.flowSyncMu.Lock()
		if l.flowRefused[name].path == path {
			delete(l.flowRefused, name)
		}
		l.flowSyncMu.Unlock()
		if !away {
			l.syncFlowRoot(ctx, name, path)
		}
		return nil
	})
}

// flowEngineAway reports a bridge whose engine is not reachable now, as one
// that can tell says so.
func flowEngineAway(flow FlowRootSync) bool {
	engine, ok := flow.(interface{ Up() bool })
	return ok && !engine.Up()
}

// seedRootReach reads each library's last scan from the jobs the catalog
// kept, so a start knows a folder that was missing before it.
func (l *Roots) seedRootReach(ctx context.Context) {
	jobs, err := l.lib.Jobs(ctx, reachSeedWindow)
	if err != nil {
		l.log.Warn("reading the last scans of the libraries", "err", err)
		return
	}
	for _, j := range jobs {
		l.noteScanReach(ctx, j)
	}
}

// rootProbeEvery is how often the managed roots are probed for writes
// again: what notices a folder whose ownership was changed by hand. The
// probe also runs at the start, after a write a folder refused, and for a
// root coming into the probed set (added elsewhere, a read-only flag or
// the server's lifted), and a console create probes its folder itself.
// Nothing else writes a probe, since each one can wake a sleeping disk
// and moves the folder's time.
const rootProbeEvery = 30 * time.Minute

// rootProbe tests the managed roots for writes, one pass at a time: what
// is asked for during a pass, every root (all) or the roots at some paths,
// the next pass probes. created are the folders a console create's own
// look probed, which the refresh that takes the new root in leaves alone.
// warned holds the roots warned of as unwritable, until one takes a write
// again.
type rootProbe struct {
	mu      sync.Mutex
	running bool
	all     bool
	some    map[string]bool
	created map[string]bool
	warned  map[string]bool
	// step runs as a pass's worker reaches each point of its life ("pass",
	// "let-go", "exit") in a test; nothing in the server sets it.
	step func(string)
}

// at is the worker reaching step.
func (p *rootProbe) at(step string) {
	p.mu.Lock()
	fn := p.step
	p.mu.Unlock()
	if fn != nil {
		fn(step)
	}
}

// begin asks for a pass over the roots at paths, every managed root when
// there are none, and claims it, or leaves it to the pass running.
func (p *rootProbe) begin(paths []string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(paths) == 0 {
		p.all = true
	}
	for _, path := range paths {
		if p.some == nil {
			p.some = map[string]bool{}
		}
		p.some[path] = true
	}
	if p.running {
		return false
	}
	p.running = true
	return true
}

// take hands a pass what was asked of it.
func (p *rootProbe) take() (all bool, some map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	all, some = p.all, p.some
	p.all, p.some = false, nil
	return all, some
}

// more reports whether another pass was asked for, and lets go when not.
func (p *rootProbe) more() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.all || len(p.some) > 0 {
		return true
	}
	p.running = false
	return false
}

func (p *rootProbe) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.running, p.all, p.some = false, false, nil
}

// createdAt records whether a create's own look probed the folder at path.
func (p *rootProbe) createdAt(path string, probed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !probed {
		delete(p.created, path)
		return
	}
	if p.created == nil {
		p.created = map[string]bool{}
	}
	p.created[path] = true
}

// unprobed is the roots at paths that need a probe of their own: all but
// those a create's look probed, whose record this uses up.
func (p *rootProbe) unprobed(paths []string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, path := range paths {
		if p.created[path] {
			delete(p.created, path)
			continue
		}
		out = append(out, path)
	}
	return out
}

func (p *rootProbe) idle() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.running
}

// warn reports whether an unwritable root is news, and forgets a root
// that takes writes again.
func (p *rootProbe) warn(key string, unwritable bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !unwritable {
		delete(p.warned, key)
		return false
	}
	if p.warned[key] {
		return false
	}
	if p.warned == nil {
		p.warned = map[string]bool{}
	}
	p.warned[key] = true
	return true
}

// probeRoots tests the managed roots at paths for writes, every one when
// there are none, off the caller, which can be the catalog feed: a hung
// mount never answers.
func (l *Roots) probeRoots(paths ...string) {
	p := &l.rootProbe
	if !p.begin(paths) {
		return
	}
	started := l.workers.GoOnce(l.procCtx, "root-probe", func(ctx context.Context) error {
		// A pass that ends lets go in more(), and the next can start at
		// once: only one that panicked still holds the flags here.
		held := true
		defer func() {
			if held {
				p.stop()
			}
			p.at("exit")
		}()
		for {
			all, some := p.take()
			p.at("pass")
			l.probeRootsOnce(ctx, all, some)
			if !p.more() {
				held = false
				p.at("let-go")
				return nil
			}
		}
	})
	if !started {
		p.stop()
	}
}

// probeRootsEvery probes the managed roots again on the slow timer.
func (l *Roots) probeRootsEvery(ctx context.Context) error {
	tick := time.NewTicker(cmp.Or(l.rootProbeEvery, rootProbeEvery))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			l.probeRoots()
		}
	}
}

// storageRefused is storageRefusal for a write the server just tried: a
// folder that refused it has the managed roots probed again, so the
// libraries say so without waiting for the timer.
func (l *Roots) storageRefused(msg string) string {
	cause := storageRefusal(msg)
	if cause != "" {
		l.probeRoots()
	}
	return cause
}

// noteRefusedMoves is storageRefused for an organize run or undo that
// ended with moves a folder refused.
func (l *Roots) noteRefusedMoves(j *model.Job) {
	if j.Kind != "organize" && j.Kind != "organize-undo" {
		return
	}
	res := organizeRunResult(j)
	if res == nil {
		return
	}
	for _, f := range res.Report.Failures {
		if l.storageRefused(f.Err) != "" {
			return
		}
	}
}

// probeRootsOnce is one pass over every managed root, or those at the
// paths in some: each one's flag set in the table, a root that stops
// taking writes warned of, and every account told when a flag moved. A
// folder that is not there is the scan's to report.
func (l *Roots) probeRootsOnce(ctx context.Context, all bool, some map[string]bool) {
	refused := map[string]error{}
	for _, r := range l.libraryRoots() {
		if !l.probesRoot(r.Managed, r.ReadOnly) || !all && !some[r.Path] {
			continue
		}
		err := probeWritable(r.Path)
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		refused[r.Path] = err
	}
	l.rootsMu.Lock()
	next := slices.Clone(l.roots)
	moved := false
	for i := range next {
		if err, probed := refused[next[i].Path]; probed && next[i].Unwritable != (err != nil) {
			next[i].Unwritable, moved = err != nil, true
		}
	}
	if moved {
		l.storeRoots(next)
	}
	l.rootsMu.Unlock()
	for _, r := range next {
		err, probed := refused[r.Path]
		if probed && l.rootProbe.warn(rootKey(r.Path), err != nil) {
			l.log.Warn("a managed library root is not writable by the server; uploads, organize moves and deletes into it will fail",
				"library", r.Name, "path", r.Path, "err", err)
		}
	}
	if moved {
		l.Jobs.emitEveryoneEvent(ctx, eventLibraries)
	}
}

// configuredRoot reports whether the server's configuration names the
// root at path.
func (l *Roots) configuredRoot(path string) bool {
	for _, r := range l.configRoots {
		if samePath(rootKey(r.Path), rootKey(path)) {
			return true
		}
	}
	return false
}

// probesRoot reports whether the probe writes into a root: a managed one
// the server does not treat as read-only, by its own flag or the whole
// server's. Nothing of WaxDeck's writes into the others.
func (l *Roots) probesRoot(managed, readOnly bool) bool {
	return managed && !readOnly && !l.Settings.currentToggles().readOnly
}
