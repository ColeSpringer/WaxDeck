package service

// Which of the catalog's jobs run now, and the follower that announces
// them. The newest-jobs window loses a job that a burst of others (an
// upload's imports) came after, so the change feed's job rows are kept and
// read back by pid.

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/analyze"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/organize"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxbin/scan"
	"github.com/colespringer/waxbin/waxerr"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// Jobs is the catalog's jobs: reading and listing them, following them
// and announcing how they ended.
type Jobs struct {
	*core
	// jobs follows the catalog's jobs off the feed; jobWake is the feed's
	// lossy nudge to the follower when a job row changes.
	jobs    jobWatch
	jobWake chan struct{}
	// jobFinishedHook runs as a job's end is taken in (false) and once it
	// has been (true), in a test; nothing in the server sets it.
	jobFinishedHook atomic.Pointer[func(j *model.Job, done bool)]
	// startReadHook fails the read a start makes of its job, in a test;
	// nothing in the server sets it.
	startReadHook atomic.Pointer[func(pid model.PID) error]
	// openedAtNS is when this process opened the library: a job that
	// ended earlier ended under another process.
	openedAtNS int64
}

func newJobs(c *core, _ Config) *Jobs { return &Jobs{core: c, jobWake: make(chan struct{}, 1)} }

// jobFollowInterval is how often the follower reads the running jobs,
// whose heartbeats never reach the feed.
const jobFollowInterval = 2 * time.Second

// The job list reads past the jobs it leaves out: this many times a page
// at first, widening by the same factor while a page is short, and never
// more than this many rows.
const (
	jobsOverfetch = 4
	jobsFetchCap  = 800
)

// jobProgressKinds are the jobs whose progress is announced; the rest (a
// delete, a restore, an upload's imports) announce only their end.
var jobProgressKinds = map[string]bool{
	"scan": true, "enrich": true, "organize": true, "analyze": true, "empty-trash": true,
	"organize-undo": true, "remove-root": true,
}

// jobWatch holds the jobs the feed saw change since they were last read,
// the kind of each last read running, and what reads found until the
// follower takes it. mu guards the maps only, so the feed never waits on
// a read of the catalog; refresh keeps one read at a time, so reads land
// in the order they were made.
type jobWatch struct {
	refresh sync.Mutex
	mu      sync.Mutex
	changed map[model.PID]struct{}
	running map[model.PID]string
	read    map[model.PID]model.Job
	// held is each job this process started and may cancel, or asked the
	// catalog to cancel, until a read finds it ended and lets go of it.
	held map[model.PID]*heldJob
	// bound is the context of each job started under one of its own whose
	// kind runs to its end, or whose kind its start could not read:
	// released at its end, and canceled only by a cancel that reads a kind
	// that stops.
	bound map[model.PID]context.CancelFunc
	// toEnd is the context of each job its start restricted to run to its
	// end: released at its end, and never canceled.
	toEnd map[model.PID]context.CancelFunc
	// inline counts the calls of each kind the server runs inside other
	// work right now; each kind runs under an exclusive lease, so a running
	// job of a kind counted here may be one of them.
	inline map[string]int
}

// heldJob is the cancel of the context a job runs under, and whether a
// cancel was asked for.
type heldJob struct {
	cancel    context.CancelFunc
	requested bool
}

func (w *jobWatch) hold(pid model.PID, cancel context.CancelFunc) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.held == nil {
		w.held = map[model.PID]*heldJob{}
	}
	w.held[pid] = &heldJob{cancel: cancel}
}

func (w *jobWatch) bind(pid model.PID, release context.CancelFunc) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.bound == nil {
		w.bound = map[model.PID]context.CancelFunc{}
	}
	w.bound[pid] = release
}

func (w *jobWatch) pinToEnd(pid model.PID, release context.CancelFunc) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.toEnd == nil {
		w.toEnd = map[model.PID]context.CancelFunc{}
	}
	w.toEnd[pid] = release
}

// runsToEnd answers whether a job's start restricted it to run to its end.
func (w *jobWatch) runsToEnd(pid model.PID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.toEnd[pid]
	return ok
}

// letGoLocked releases the context of a job read ended or gone; w.mu is
// held.
func (w *jobWatch) letGoLocked(pid model.PID) {
	if release, ok := w.bound[pid]; ok {
		release()
		delete(w.bound, pid)
	}
	if release, ok := w.toEnd[pid]; ok {
		release()
		delete(w.toEnd, pid)
	}
	if h, ok := w.held[pid]; ok {
		h.cancel()
		delete(w.held, pid)
	}
}

// askCancel cancels the context of a held job, or of a bound one whose
// kind (as read now) stops, which is held from then on; it answers
// whether the job was asked to stop.
func (w *jobWatch) askCancel(pid model.PID, kind string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	h, ok := w.held[pid]
	if !ok {
		release, bound := w.bound[pid]
		if !bound || !cancelableJobKinds[kind] {
			return false
		}
		delete(w.bound, pid)
		h = &heldJob{cancel: release}
		if w.held == nil {
			w.held = map[model.PID]*heldJob{}
		}
		w.held[pid] = h
	}
	h.requested = true
	h.cancel()
	return true
}

// askedThroughCatalog marks a job the catalog was asked to cancel, which
// this process holds no context for, as held with its cancel asked for.
func (w *jobWatch) askedThroughCatalog(pid model.PID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.held == nil {
		w.held = map[model.PID]*heldJob{}
	}
	w.held[pid] = &heldJob{cancel: func() {}, requested: true}
}

// cancelState answers whether a cancel would stop a running job of kind
// now, and whether a cancel was asked of it. One this process holds no
// context for stops through the catalog unless its start restricted it to
// run to its end or it may be a call the server runs inside other work.
func (w *jobWatch) cancelState(pid model.PID, kind string) (cancelable, requested bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if h, ok := w.held[pid]; ok {
		return !h.requested, h.requested
	}
	if _, bound := w.bound[pid]; bound {
		return cancelableJobKinds[kind], false
	}
	_, toEnd := w.toEnd[pid]
	return !toEnd && cancelableJobKinds[kind] && w.inline[kind] == 0, false
}

// inlineCall counts a catalog call of kind the server makes inside other
// work until the returned func is called.
func (l *Jobs) inlineCall(kind string) func() {
	w := &l.jobs
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.inline == nil {
		w.inline = map[string]int{}
	}
	w.inline[kind]++
	return sync.OnceFunc(func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.inline[kind]--
	})
}

func (w *jobWatch) saw(pid model.PID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.changed == nil {
		w.changed = map[model.PID]struct{}{}
	}
	w.changed[pid] = struct{}{}
}

// forget drops every job followed, which a replaced catalog does not
// hold, but for the held ones: read again, each the new catalog ended or
// does not hold is let go.
func (w *jobWatch) forget() {
	w.mu.Lock()
	defer w.mu.Unlock()
	clear(w.changed)
	clear(w.running)
	clear(w.read)
	if w.changed == nil {
		w.changed = map[model.PID]struct{}{}
	}
	for pid := range w.held {
		w.changed[pid] = struct{}{}
	}
	for pid := range w.bound {
		w.changed[pid] = struct{}{}
	}
	for pid := range w.toEnd {
		w.changed[pid] = struct{}{}
	}
}

// followJob hands a job to the follower, which reads it at once.
func (l *Jobs) followJob(pid model.PID) {
	l.jobs.saw(pid)
	select {
	case l.jobWake <- struct{}{}:
	default:
	}
}

// pending reports whether a read is owed: the feed saw a job change, a job
// ran at the last read, or a read found something the follower has not
// taken.
func (w *jobWatch) pending() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.changed) > 0 || len(w.running) > 0 || len(w.read) > 0
}

// idle reports whether no job ran at the last read.
func (w *jobWatch) idle() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.running) == 0
}

// takeRead hands the follower what reads found since it last asked.
func (w *jobWatch) takeRead() []model.Job {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]model.Job, 0, len(w.read))
	for _, j := range w.read {
		out = append(out, j)
	}
	clear(w.read)
	return out
}

// refreshFollowed reads again the jobs the feed saw change and the ones
// last read running, so a finish the feed dropped still lands, and keeps
// each read for the follower.
func (l *Jobs) refreshFollowed(ctx context.Context) error {
	w := &l.jobs
	w.refresh.Lock()
	defer w.refresh.Unlock()
	w.mu.Lock()
	if w.running == nil {
		w.running = map[model.PID]string{}
	}
	if w.read == nil {
		w.read = map[model.PID]model.Job{}
	}
	pids := make([]model.PID, 0, len(w.changed)+len(w.running))
	for pid := range w.changed {
		pids = append(pids, pid)
	}
	for pid := range w.running {
		if _, ok := w.changed[pid]; !ok {
			pids = append(pids, pid)
		}
	}
	clear(w.changed)
	w.mu.Unlock()

	reads := make(map[model.PID]*model.Job, len(pids))
	for i, pid := range pids {
		j, err := l.lib.Job(ctx, pid)
		switch {
		case waxerr.CodeOf(err) == waxerr.CodeNotFound:
			reads[pid] = nil
		case err != nil:
			// What was not read is owed to the next refresh.
			for _, left := range pids[i:] {
				w.saw(left)
			}
			l.applyReads(reads)
			return classify(err)
		default:
			reads[pid] = j
		}
	}
	l.applyReads(reads)
	return nil
}

// applyReads records what a refresh found; a job gone from the catalog,
// as a restore replaces its jobs, lets go of its origin, or a fix it held
// would read as running until the next start.
func (l *Jobs) applyReads(reads map[model.PID]*model.Job) {
	w := &l.jobs
	var gone []model.PID
	w.mu.Lock()
	for pid, j := range reads {
		switch {
		case j == nil:
			delete(w.running, pid)
			w.letGoLocked(pid)
			gone = append(gone, pid)
		case j.State == model.JobRunning:
			w.running[pid] = j.Kind
			w.read[pid] = *j
		default:
			delete(w.running, pid)
			w.letGoLocked(pid)
			w.read[pid] = *j
		}
	}
	w.mu.Unlock()
	for _, pid := range gone {
		l.releaseLostOrigin(context.WithoutCancel(l.procCtx), pid)
	}
}

// followedJob names a running job of kind ("" for any) the feed saw.
func (l *Jobs) followedJob(ctx context.Context, kind string) (model.PID, bool, error) {
	if err := l.refreshFollowed(ctx); err != nil {
		return "", false, err
	}
	w := &l.jobs
	w.mu.Lock()
	defer w.mu.Unlock()
	for pid, k := range w.running {
		if kind == "" || k == kind {
			return pid, true, nil
		}
	}
	return "", false, nil
}

// newJobsWindow is how many of the newest jobs are read for one too new
// for the feed to have passed on.
const newJobsWindow = 20

// followedRunning lists the running jobs the feed saw.
func (l *Jobs) followedRunning(ctx context.Context) ([]model.PID, error) {
	if err := l.refreshFollowed(ctx); err != nil {
		return nil, err
	}
	w := &l.jobs
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]model.PID, 0, len(w.running))
	for pid := range w.running {
		out = append(out, pid)
	}
	return out, nil
}

// runningJob names a running job of kind ("" for any): one the feed
// followed, or among the newest window jobs one too new for the feed to
// have passed on yet.
func (l *Jobs) runningJob(ctx context.Context, kind string, window int) (model.PID, bool, error) {
	if pid, ok, err := l.followedJob(ctx, kind); err != nil || ok {
		return pid, ok, err
	}
	jobs, err := l.lib.Jobs(ctx, window)
	if err != nil {
		return "", false, classify(err)
	}
	for _, j := range jobs {
		if j.State == model.JobRunning && (kind == "" || j.Kind == kind) {
			return j.PID, true, nil
		}
	}
	return "", false, nil
}

// runningCount counts the running jobs List shows: the followed ones, and
// among the newest any too new to be followed yet.
func (l *Jobs) runningCount(ctx context.Context) (int, error) {
	followed, err := l.followedRunning(ctx)
	if err != nil {
		l.log.Warn("jobs: reading the followed jobs", "err", err)
	}
	newest, err := l.lib.Jobs(ctx, newJobsWindow)
	if err != nil {
		return 0, classify(err)
	}
	running := make(map[model.PID]bool, len(followed))
	for _, pid := range followed {
		running[pid] = true
	}
	for _, j := range newest {
		if j.State == model.JobRunning {
			running[j.PID] = true
		}
	}
	return len(running), nil
}

// catalogJobRunning reports whether a scan or another catalog job is in
// flight. It reads the facade rather than the service's own listing,
// which is role-gated; a job that starts just after this answers only
// means the pass runs one tick early, and the next one covers what it
// wrote.
func (l *Jobs) catalogJobRunning(ctx context.Context) (bool, error) {
	_, running, err := l.runningJob(ctx, "", newJobsWindow)
	return running, err
}

// jobSeen is what the follower last announced of a job, and when.
type jobSeen struct {
	state   model.JobState
	bucket  int
	message string
	at      time.Time
}

// jobMessageEvery spaces the announcements of a job whose message alone
// moved: the catalog rewrites a scan's every fifty files and an
// enrichment's every target, and a scan's is its only sign of life.
const jobMessageEvery = 15 * time.Second

// jobSeenCap bounds the follower's memory of announced jobs; past it the
// ended ones are forgotten.
const jobSeenCap = 1024

// progressBucket is a fraction in five percent steps.
func progressBucket(p float64) int { return int(p * 20) }

// jobNews reports whether a read of j at now is worth announcing after
// prev (nil when never announced). A job this process never saw that
// ended before it opened is old news: the feed replays rows written
// since its last saved place.
func jobNews(prev *jobSeen, j model.Job, now time.Time, openedAtNS int64) bool {
	if prev != nil && prev.state != model.JobRunning {
		return false
	}
	if prev == nil && j.State != model.JobRunning && j.FinishedAt < openedAtNS {
		return false
	}
	if !jobProgressKinds[j.Kind] {
		return j.State != model.JobRunning
	}
	if prev == nil || prev.state != j.State || prev.bucket != progressBucket(j.Progress) {
		return true
	}
	return prev.message != j.Message && now.Sub(prev.at) >= jobMessageEvery
}

// runJobFollower announces the catalog's jobs to administrators as they
// move and settles each one that ends. A job row on the feed wakes it;
// while a job runs it also reads on a ticker.
func (l *Jobs) runJobFollower(ctx context.Context) error {
	l.settleOrigins(ctx)
	l.Ingest.loadWaitingImports(ctx)
	tick := time.NewTicker(jobFollowInterval)
	defer tick.Stop()
	seen := map[model.PID]jobSeen{}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-l.jobWake:
		case <-tick.C:
			if !l.jobs.pending() && !l.Ingest.waitingImports() {
				continue
			}
		}
		if l.library.Maintenance() {
			continue
		}
		if err := l.refreshFollowed(ctx); err != nil {
			l.log.Warn("following catalog jobs", "err", err)
			continue
		}
		reads := l.jobs.takeRead()
		l.announceJobs(ctx, seen, reads)
		// A declined import a busy catalog held back goes again when any
		// job ends, or when none runs: the one that held it may have
		// ended before the import began to wait.
		if l.jobs.idle() || slices.ContainsFunc(reads, func(j model.Job) bool { return j.State != model.JobRunning }) {
			l.Ingest.retryWaitingImports()
		}
		if len(seen) > jobSeenCap {
			for pid, s := range seen {
				if s.state != model.JobRunning {
					delete(seen, pid)
				}
			}
		}
	}
}

// announceJobs tells administrators which jobs moved, reading who they
// are once, and settles each that ended.
func (l *Jobs) announceJobs(ctx context.Context, seen map[model.PID]jobSeen, jobs []model.Job) {
	now := time.Now()
	var news []model.Job
	for _, j := range jobs {
		var prev *jobSeen
		if s, ok := seen[j.PID]; ok {
			prev = &s
		}
		if !jobNews(prev, j, now, l.openedAtNS) {
			continue
		}
		seen[j.PID] = jobSeen{state: j.State, bucket: progressBucket(j.Progress), message: j.Message, at: now}
		news = append(news, j)
	}
	if len(news) == 0 {
		return
	}
	admins, err := l.db.EnabledAdminIDs(ctx)
	if err != nil {
		l.log.Warn("listing administrators for job news", "err", err)
	}
	for _, j := range news {
		for _, id := range l.audience(ctx, j, admins) {
			l.emitUserEvent(ctx, id, eventJob, apiPID(PrefixJob, j.PID))
		}
		if j.State == model.JobRunning {
			continue
		}
		l.Roots.noteScanReach(ctx, &j)
		l.Roots.noteRefusedMoves(&j)
		// Most jobs have no one to tell: an upload's imports, deletes,
		// the scheduler's own runs. Only a pass's pictures matter then,
		// the pids a kind change or a scan changed, which WaxDeck's own
		// rows follow, and a removed library, whose name and grants
		// WaxDeck keeps.
		if j.Kind == "enrich" || j.Kind == "set-kind" || j.Kind == "scan" || j.Kind == "remove-root" || l.hasOrigin(ctx, j.PID) {
			l.settleLater(func(ctx context.Context) { l.onJobFinished(ctx, &j) })
		}
	}
}

// audience is who hears of a job: every administrator of a whole
// pass; of a targeted one, its starter while it runs, and every
// administrator too at its end, which retires it from a list showing it.
func (l *Jobs) audience(ctx context.Context, j model.Job, admins []string) []string {
	if j.TargetType == "" {
		return admins
	}
	var out []string
	if starter, err := l.starter(ctx, j.PID); err != nil {
		l.log.Warn("reading a targeted job's origin", "job", string(j.PID), "err", err)
	} else if starter != "" {
		out = append(out, starter)
	}
	if j.State != model.JobRunning {
		for _, id := range admins {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out
}

// starter is the account a targeted job answers to besides the
// administrators: its starter, while the origin row holds them. A whole
// pass has none, since administrators alone hear of passes, which its
// callers apply. Both the audience a job's news reaches and who may read
// it are this rule.
func (l *Jobs) starter(ctx context.Context, pid model.PID) (string, error) {
	o, err := l.db.JobOriginGet(ctx, string(pid))
	if errors.Is(err, wdb.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return o.UserID, nil
}

// hasOrigin reports whether someone waits to hear a job ended.
func (l *Jobs) hasOrigin(ctx context.Context, pid model.PID) bool {
	has, err := l.db.HasJobOrigin(ctx, string(pid))
	if err != nil {
		l.log.Warn("reading a job's origin", "job", string(pid), "err", err)
		return true
	}
	return has
}

// settleLater runs a job's end off the caller: a fix's re-check reads
// every item failing its rule, and neither the follower, which would hold
// every other job's news behind it, nor a request should wait on that.
func (l *Jobs) settleLater(settle func(context.Context)) {
	l.workers.GoOnce(l.procCtx, "job-settle", func(ctx context.Context) error {
		settle(ctx)
		return nil
	})
}

// emitEveryoneEvent puts a pid-less marker on every account's stream.
func (l *Jobs) emitEveryoneEvent(ctx context.Context, kind string) {
	ids, err := l.db.EnabledUserIDs(ctx)
	if err != nil {
		l.log.Warn("listing accounts for an event", "kind", kind, "err", err)
		return
	}
	for _, id := range ids {
		l.emitUserEvent(ctx, id, kind, "")
	}
}

// onJobFinished is a job's end: whoever started the job hears of it.
func (l *Jobs) onJobFinished(ctx context.Context, j *model.Job) {
	if hook := l.jobFinishedHook.Load(); hook != nil {
		(*hook)(j, false)
		defer (*hook)(j, true)
	}
	// A kind change or scan WaxDeck started is followed up when its
	// origin settles, which a restart repeats; one started elsewhere has
	// no origin, so a follow-up that fails leaves one of no one's for the
	// next start to repeat, and nothing else of the job is to settle.
	if (j.Kind == "set-kind" || j.Kind == "scan") && !l.hasOrigin(ctx, j.PID) {
		if l.Reads.followIdentities(ctx, j) != nil {
			if err := l.db.InsertJobOrigin(context.WithoutCancel(ctx), wdb.JobOrigin{
				PID: string(j.PID), CreatedAtNS: time.Now().UnixNano(),
			}); err != nil {
				l.log.Warn("keeping a job's follow-up for a repeat", "job", string(j.PID), "err", err)
			}
		}
		return
	}
	// A removal no origin records, the CLI's, has no one to tell either.
	if j.Kind == "remove-root" && !l.hasOrigin(ctx, j.PID) {
		l.Roots.settleUnrecordedRemoval(ctx, j)
		return
	}
	l.settleJobOrigin(ctx, j)
}

// adoptJob records who started a job, so its end reaches them, and
// follows it from here, since the feed may have dropped its rows; one
// whose record failed is followed all the same. A job that ended before
// the record landed is settled here: the follower found no one to tell.
func (l *Jobs) adoptJob(ctx context.Context, pid model.PID, userID, rule string) {
	_ = l.adoptJobWith(ctx, wdb.JobOrigin{PID: string(pid), UserID: userID, Rule: rule})
}

// adoptJobWith is adoptJob for an origin carrying more, answering whether
// it was recorded.
func (l *Jobs) adoptJobWith(ctx context.Context, o wdb.JobOrigin) error {
	err := l.recordOrigin(ctx, o)
	pid := model.PID(o.PID)
	l.followJob(pid)
	if err != nil {
		return err
	}
	if j, err := l.lib.Job(context.WithoutCancel(ctx), pid); err == nil && j.State != model.JobRunning {
		l.settleLater(func(ctx context.Context) { l.settleJobOrigin(ctx, j) })
	}
	return nil
}

// recordOrigin records who started a job.
func (l *Jobs) recordOrigin(ctx context.Context, o wdb.JobOrigin) error {
	o.CreatedAtNS = time.Now().UnixNano()
	err := l.db.InsertJobOrigin(context.WithoutCancel(ctx), o)
	if err != nil {
		l.log.Warn("recording who started a job", "job", o.PID, "err", err)
	}
	return err
}

// settleJobOrigin tells whoever started an ended job about it, once: the
// follower and the starter may both get here, and one claims the origin.
// The origin goes once the end is told, so a stop in between leaves it
// for the next start, and an organize run's audit row goes in with that
// drop, so a settle repeated then records the run once.
func (l *Jobs) settleJobOrigin(ctx context.Context, j *model.Job) {
	o, err := l.db.ClaimJobOrigin(context.WithoutCancel(ctx), string(j.PID), time.Now().UnixNano())
	if err != nil {
		if !errors.Is(err, wdb.ErrNotFound) {
			l.log.Warn("claiming a job's origin", "job", string(j.PID), "err", err)
		}
		return
	}
	// A cancel somebody asked for files nothing, as a canceled task's
	// does: only a stop nobody asked for is told. A health fix is the
	// exception: its notice, worded as canceled, says what its re-check
	// found. The ask is on the origin, so a repeat after a restart reads
	// it too.
	asked := o.CancelAsked && j.State == model.JobCanceled
	// Its rows follow before anyone is told: the reader opens what the
	// change made. A follow-up that failed keeps the origin, so the next
	// start's settle repeats it.
	if l.Reads.followIdentities(ctx, j) != nil {
		return
	}
	removed, err := l.Roots.followRootRemoval(ctx, j, o)
	if err != nil {
		l.log.Warn("following up a library's removal; the next start repeats it", "job", string(j.PID), "err", err)
		return
	}
	if o.Rule != "" {
		l.Health.finishHealthFixJob(ctx, o, jobDTO(j), asked)
		return
	}
	ctx = context.WithoutCancel(ctx)
	audit := l.Health.finishOrganizeJob(ctx, o, j)
	// An origin of no one's only kept a follow-up; there is nobody to tell.
	if o.UserID != "" && !asked {
		ended := []Job{jobDTO(j)}
		l.nameJobTargets(ctx, ended)
		if removed {
			// The library went, however its job ended.
			ended[0].State = string(model.JobDone)
		}
		l.notifyJobEnd(ctx, o.UserID, ended[0])
	}
	if err := l.db.SettleJobOrigin(ctx, o.PID, audit); err != nil && !errors.Is(err, wdb.ErrNotFound) {
		l.log.Warn("dropping a told job's origin", "job", o.PID, "err", err)
	}
}

// dropJobOrigin forgets an origin whose job's end has been told.
func (l *Jobs) dropJobOrigin(ctx context.Context, pid string) {
	if _, err := l.db.DeleteJobOrigin(ctx, pid); err != nil && !errors.Is(err, wdb.ErrNotFound) {
		l.log.Warn("dropping a told job's origin", "job", pid, "err", err)
	}
}

// releaseLostOrigin forgets the origin of a job the catalog no longer
// has, telling every account when it held a fix.
func (l *Jobs) releaseLostOrigin(ctx context.Context, pid model.PID) {
	rule, err := l.db.DeleteJobOrigin(ctx, string(pid))
	switch {
	case errors.Is(err, wdb.ErrNotFound):
	case err != nil:
		l.log.Warn("dropping a lost job's origin", "job", string(pid), "err", err)
	case rule != "":
		l.emitEveryoneEvent(ctx, eventHealth)
	}
}

// settleOrigins settles the origins whose job ended while no follower ran,
// or whose settle a stop cut short, and follows the ones still running.
func (l *Jobs) settleOrigins(ctx context.Context) {
	origins, err := l.db.JobOrigins(ctx)
	if err != nil {
		l.log.Warn("listing job origins", "err", err)
		return
	}
	for _, o := range origins {
		j, err := l.lib.Job(ctx, model.PID(o.PID))
		switch {
		case waxerr.CodeOf(err) == waxerr.CodeNotFound:
			l.releaseLostOrigin(ctx, model.PID(o.PID))
		case err != nil:
			l.log.Warn("reading a started job", "job", o.PID, "err", err)
		case j.State == model.JobRunning:
			l.followJob(j.PID)
		default:
			l.settleLater(func(ctx context.Context) { l.settleJobOrigin(ctx, j) })
		}
	}
}

// jobDTO maps a catalog job, with what a finished one did.
func jobDTO(j *model.Job) Job {
	out := Job{
		PID:      apiPID(PrefixJob, j.PID),
		Kind:     j.Kind,
		State:    string(j.State),
		Progress: j.Progress,
		Message:  j.Message,
		Error:    j.Error,
	}
	out.ErrorCode, out.ErrorReason = string(j.ErrorCode), string(j.ErrorReason)
	if j.StartedAt > 0 {
		out.StartedAt = time.Unix(0, j.StartedAt).UTC()
	}
	if j.FinishedAt > 0 {
		out.FinishedAt = time.Unix(0, j.FinishedAt).UTC()
	}
	if j.TargetType != "" && j.TargetPID != "" {
		out.Target = &JobTargetDTO{Type: j.TargetType, PID: string(j.TargetPID)}
		if prefix, ok := jobTargetPrefixes[j.TargetType]; ok {
			out.Target.PID = apiPID(prefix, j.TargetPID)
		}
	}
	// A running job's result is a checkpoint, not what it did.
	if j.State != model.JobRunning {
		out.readResult(j.Result)
	}
	return out
}

// jobTargetPrefixes are the API prefixes of the targets a job names; an
// item's is its kind's, which nameJobTargets reads.
var jobTargetPrefixes = map[string]string{
	"item": PrefixTrack, "artist": PrefixArtist, "release_group": PrefixReleaseGroup,
	"album": PrefixAlbum, "library": PrefixLibrary, "trash": PrefixTrash,
	"job": PrefixJob,
}

// nameJobTargets names the jobs' targets and a scan's runs, and gives an
// item its kind's prefix, best effort. The items every job names are read
// at once: a list refreshes on every job's news and keeps every kind
// change.
func (l *Jobs) nameJobTargets(ctx context.Context, jobs []Job) {
	var pids []model.PID
	for i := range jobs {
		if k := jobs[i].SetKind; k != nil {
			pids = append(pids, kindTallyPIDs(k)...)
		}
		if t := jobs[i].Target; t != nil && t.Type == "item" {
			if _, bare, ok := parseAPIPID(t.PID); ok {
				pids = append(pids, bare)
			}
		}
	}
	items, err := l.Reads.readItems(ctx, pids)
	if err != nil {
		l.log.Warn("reading the items jobs name", "err", err)
	}
	var trashed map[model.PID]string
	for i := range jobs {
		if s := jobs[i].Scan; s != nil {
			l.nameScanRuns(s)
		}
		if k := jobs[i].SetKind; k != nil {
			shapeKindTally(k, items)
		}
		t := jobs[i].Target
		if t == nil {
			continue
		}
		_, bare, ok := parseAPIPID(t.PID)
		if !ok {
			continue
		}
		switch t.Type {
		case "item":
			if it := items[bare]; it != nil {
				t.PID, t.Name = itemAPIPID(it), it.Title
			}
		case "artist", "release_group", "album":
			if info, err := l.lib.EntityByPID(ctx, read.EntityKind(t.Type), bare); err == nil {
				t.Name = info.Name
			}
		case "library":
			for _, r := range l.Roots.libraryRoots() {
				if r.PID == string(bare) {
					t.Name = r.Name
				}
			}
			if t.Name == "" {
				t.Name = l.Roots.removals.name(bare)
			}
			if t.Name == "" {
				t.Name = l.Roots.removedLibraryName(ctx, t.PID)
			}
		case "trash":
			if trashed == nil {
				trashed = map[model.PID]string{}
				if entries, err := l.lib.Trash(ctx, true, 0); err == nil {
					for _, e := range entries {
						trashed[e.PID] = l.Tools.trashEntryName(e)
					}
				}
			}
			t.Name = trashed[bare]
		}
	}
}

// nameScanRuns names each library a scan walked from the root table, and
// the ones whose folder it could not reach: WaxBin names a run by its
// root's path, which is not every reader's to see.
func (l *Jobs) nameScanRuns(s *ScanTallyDTO) {
	roots := l.Roots.libraryRoots()
	s.RootsUnreachable = nil
	for i := range s.Runs {
		run := &s.Runs[i]
		_, bare, ok := parseAPIPID(run.LibraryPID)
		if !ok {
			continue
		}
		for _, r := range roots {
			if r.PID == string(bare) {
				run.Library = r.Name
			}
		}
		if run.RootUnreachable && run.Library != "" {
			s.RootsUnreachable = append(s.RootsUnreachable, run.Library)
		}
	}
}

// sortJobsNewestFirst orders jobs by start, newest first.
func sortJobsNewestFirst(jobs []Job) {
	sort.SliceStable(jobs, func(a, b int) bool { return jobs[a].StartedAt.After(jobs[b].StartedAt) })
}

// organizeTally is what an organize run did, in files: skipped is what
// did not move, in place or held back, and held the second of those.
func organizeTally(profile string, r *organize.Report) *OrganizeTallyDTO {
	return &OrganizeTallyDTO{
		Profile: profile, Moved: r.Moved, Skipped: r.Skipped + r.Held, Held: r.Held,
		Errored: r.Errored, SidecarsMoved: r.SidecarsMoved, DirsPruned: r.DirsPruned,
	}
}

// scanTally is what a scan did, in files.
func scanTally(r scan.Result) ScanTallyDTO {
	return ScanTallyDTO{
		FilesSeen: r.FilesSeen, AudioFiles: r.AudioFiles, Created: r.ItemsCreated,
		Updated: r.ItemsUpdated, SidecarsUpdated: r.SidecarsUpdated, Copies: r.Copies,
		Unchanged: r.Unchanged, Errored: r.Errored, Relinked: r.Relinked, Reread: r.Reread,
		Missing: r.Missing, Promoted: r.Promoted, Dropped: r.Dropped, Skipped: r.Skipped,
		WalkErrors: r.WalkErrors, Links: r.Links, RootUnreachable: r.RootUnreachable, SubPathGone: r.SubPathGone,
		RootReason: string(r.RootReason), MissingHeld: r.MissingHeld,
	}
}

// readResult reads the summary a finished job recorded, by kind; a kind
// that records none, or a summary that does not parse, leaves it unset.
func (j *Job) readResult(raw string) {
	if raw == "" {
		return
	}
	switch j.Kind {
	case "scan":
		// The total over every library, with each library's run beside
		// it; nameJobTargets names the runs.
		var r struct {
			scan.Result
			Runs []scan.Result
		}
		if json.Unmarshal([]byte(raw), &r) == nil {
			total := scanTally(r.Result)
			for _, run := range r.Runs {
				total.Runs = append(total.Runs, ScanRunDTO{
					LibraryPID: entityAPIPID(PrefixLibrary, run.LibraryPID), ScanTallyDTO: scanTally(run),
				})
			}
			j.Scan = &total
		}
	case "analyze":
		var r analyze.Result
		if json.Unmarshal([]byte(raw), &r) == nil {
			j.Analyze = &AnalyzeTallyDTO{
				Analyzed: r.Analyzed, LoudnessMeasured: r.LoudnessMeasured,
				MeasureFailed: r.MeasureFailed, Skipped: r.Skipped, Errored: r.Errored,
				FingerprintFallbacks: r.FingerprintFallbacks, FingerprintPartialReads: r.FingerprintPartialReads,
			}
		}
	case "enrich":
		var r enrich.Result
		if json.Unmarshal([]byte(raw), &r) == nil {
			j.Enrich = lastRunFrom(r, 0)
		}
	case "organize", "organize-undo":
		var r organize.RunResult
		if json.Unmarshal([]byte(raw), &r) == nil {
			j.Organize = organizeTally(r.Profile, &r.Report)
		}
	case "set-kind":
		// Bare pids; nameJobTargets gives each its current prefix.
		j.SetKind = kindTally(raw)
	case "unfold":
		var r waxbin.UnfoldReport
		if json.Unmarshal([]byte(raw), &r) == nil {
			j.Unfold = &UnfoldTallyDTO{Folds: r.Folds, Reread: len(r.Reread), Skipped: len(r.Skipped)}
		}
	case "remove-root":
		var r model.RemoveRootReport
		if json.Unmarshal([]byte(raw), &r) == nil {
			j.RemoveRoot = &RemoveRootTallyDTO{
				FilesDetached: r.FilesDetached, ItemsArchived: r.ItemsArchived, TrashRowsDropped: r.TrashRowsDropped,
			}
		}
	}
}

// followStarted hands a job this server started to the follower, which
// the feed alone may never tell of it, recording who asked when a person
// did (userID, empty for the server's own).
func (l *Jobs) followStarted(ctx context.Context, pid model.PID, userID string) {
	if userID != "" {
		l.adoptJob(ctx, pid, userID, "")
		return
	}
	l.followJob(pid)
}

// startCancelable starts a job under a context of its own below parent,
// records o (who started it; none without a UserID), and holds its
// cancel while it runs when WaxBin gives it a kind cancelableJobKinds
// names; any other kind's context, or one whose kind could not be read,
// is bound, which a cancel rules by the kind it reads then. The
// origin goes in before the job is held or followed, so no cancel or end
// can be settled without it; an end that came first is settled here.
func (l *Jobs) startCancelable(parent context.Context, o wdb.JobOrigin, start func(context.Context) (model.PID, error)) (model.PID, error) {
	return l.startJob(parent, o, false, false, start)
}

// startRunToEnd is startCancelable for a job that must run to its end
// whatever its kind: its context is only released at its end.
func (l *Jobs) startRunToEnd(parent context.Context, o wdb.JobOrigin, start func(context.Context) (model.PID, error)) (model.PID, error) {
	return l.startJob(parent, o, true, false, start)
}

// startScan starts a scan as startCancelable, or startRunToEnd, does,
// recording its origin whoever asked: a stop ends the follower before the
// catalog's close cuts the scan short, and the folds it records then are
// followed from the origin at the next start.
func (l *Jobs) startScan(parent context.Context, o wdb.JobOrigin, toEnd bool, req waxbin.ScanRequest) (model.PID, error) {
	return l.startJob(parent, o, toEnd, true, func(ctx context.Context) (model.PID, error) {
		return l.lib.StartScan(ctx, req)
	})
}

// keepScanFollowUp records an origin of no one's for an inline scan that
// changed items' identities, which a stop may have ended after the
// follower: the next start then follows it, if nothing here has.
func (l *Jobs) keepScanFollowUp(ctx context.Context, res *waxbin.ScanResult) {
	if res == nil || res.JobPID == "" {
		return
	}
	if t := res.Total; len(t.Converted) == 0 && len(t.Absorbed) == 0 && len(t.Created) == 0 {
		return
	}
	_ = l.adoptJobWith(ctx, wdb.JobOrigin{PID: string(res.JobPID)})
}

func (l *Jobs) startJob(parent context.Context, o wdb.JobOrigin, toEnd, keep bool, start func(context.Context) (model.PID, error)) (model.PID, error) {
	ctx, cancel := context.WithCancel(parent)
	pid, err := start(ctx)
	if err != nil {
		cancel()
		return pid, err
	}
	o.PID = string(pid)
	recorded := (o.UserID != "" || keep) && l.recordOrigin(parent, o) == nil
	j, err := l.readStarted(context.WithoutCancel(parent), pid)
	switch {
	case err != nil:
		l.log.Warn("reading a started job", "job", string(pid), "err", err)
		if toEnd {
			l.jobs.pinToEnd(pid, cancel)
		} else {
			l.jobs.bind(pid, cancel)
		}
	case j.State != model.JobRunning:
		cancel()
		if recorded {
			l.settleLater(func(ctx context.Context) { l.settleJobOrigin(ctx, j) })
		}
	case toEnd:
		l.jobs.pinToEnd(pid, cancel)
	case cancelableJobKinds[j.Kind]:
		l.jobs.hold(pid, cancel)
	default:
		l.jobs.bind(pid, cancel)
	}
	// Read again once held, so an end a read took in first still lets go.
	l.followJob(pid)
	return pid, nil
}

// readStarted reads a job just started.
func (l *Jobs) readStarted(ctx context.Context, pid model.PID) (*model.Job, error) {
	if hook := l.startReadHook.Load(); hook != nil {
		if err := (*hook)(pid); err != nil {
			return nil, err
		}
	}
	return l.lib.Job(ctx, pid)
}

// cancelableJobKinds are the kinds a cancel stops: stopped part way, each
// keeps what it did, and an ordinary run's next pass carries on (a forced
// one is not resumed). Every other kind runs to its end.
var cancelableJobKinds = map[string]bool{"scan": true, "analyze": true, "enrich": true}

const (
	refusalJobRunsToEnd = "job-runs-to-end"
	refusalJobNotHeld   = "job-not-held"
)

// uncancelable is the refusal of a cancel of a running job of kind that
// nothing stops: one its start restricted to run to its end (toEnd), or
// one a request or a worker runs inline.
func uncancelable(kind string, toEnd bool) *Error {
	if toEnd {
		return &Error{Kind: KindConflict, Msg: "this job runs to its end and cannot be canceled",
			Params: map[string]string{"reason": refusalJobRunsToEnd}}
	}
	if !cancelableJobKinds[kind] {
		return &Error{Kind: KindConflict, Msg: "this kind of job runs to its end and cannot be canceled",
			Params: map[string]string{"reason": refusalJobRunsToEnd}}
	}
	return &Error{Kind: KindConflict, Msg: "this job runs inside a request or another task and ends with it",
		Params: map[string]string{"reason": refusalJobNotHeld}}
}

// jobOut maps a job as read now, with what a cancel would do to it.
func (l *Jobs) jobOut(j *model.Job) Job {
	out := jobDTO(j)
	if j.State == model.JobRunning {
		out.Cancelable, out.CancelRequested = l.jobs.cancelState(j.PID, j.Kind)
	}
	return out
}

// CancelFor asks a running job to stop, and answers it as it then stands:
// running with the cancel asked for, or unchanged once ended.
// Administrators only: anyone else gets what reading the job gives them,
// or forbidden where they may read it.
func (l *Jobs) CancelFor(ctx context.Context, uc *UserCtx, apiJobPID string) (Job, error) {
	if !uc.Admin {
		if _, err := l.StatusFor(ctx, uc, apiJobPID); err != nil {
			return Job{}, err
		}
		return Job{}, &Error{Kind: KindForbidden, Msg: "only administrators may cancel a job"}
	}
	prefix, pid, ok := parseAPIPID(apiJobPID)
	if !ok || prefix != PrefixJob {
		return Job{}, errNotFound("no job with pid " + apiJobPID)
	}
	j, err := l.lib.Job(ctx, pid)
	if err != nil {
		if KindOf(err) == KindNotFound {
			return Job{}, errNotFound("no job with pid " + apiJobPID)
		}
		return Job{}, classify(err)
	}
	if j.State == model.JobRunning {
		// Read before an end lets go of it, which the refusal would miss.
		toEnd := l.jobs.runsToEnd(pid)
		// The ask goes on the origin before the job's context ends, so its
		// end, settled here or after a restart, files nothing.
		if cancelable, _ := l.jobs.cancelState(pid, j.Kind); cancelable {
			if err := l.db.AskJobOriginCancel(ctx, string(pid)); err != nil {
				return Job{}, &Error{Kind: KindInternal, Err: err}
			}
		}
		asked := l.jobs.askCancel(pid, j.Kind)
		if !asked {
			if asked, err = l.cancelUnheld(ctx, pid, j.Kind); err != nil {
				return Job{}, err
			}
		}
		if !asked {
			// One that ended since is answered as it stands.
			again, err := l.lib.Job(ctx, pid)
			if err != nil {
				return Job{}, classify(err)
			}
			if again.State == model.JobRunning {
				return Job{}, uncancelable(j.Kind, toEnd)
			}
		} else {
			l.announceCancel(ctx, j)
		}
	}
	return l.Status(ctx, apiJobPID)
}

// cancelUnheld cancels through the catalog a running job this process
// holds no context for, as one the command line submitted, when
// cancelState says a cancel stops it.
func (l *Jobs) cancelUnheld(ctx context.Context, pid model.PID, kind string) (bool, error) {
	if cancelable, _ := l.jobs.cancelState(pid, kind); !cancelable {
		return false, nil
	}
	switch err := l.lib.CancelJob(ctx, pid); {
	case err == nil:
		l.jobs.askedThroughCatalog(pid)
		l.followJob(pid)
		return true, nil
	case waxerr.Is(err, waxerr.CodeConflict):
		// Another process runs it.
		return false, nil
	default:
		return false, classify(err)
	}
}

// announceCancel tells the administrators, who list every running job,
// and a targeted job's starter that it is winding down: the audience of
// its end.
func (l *Jobs) announceCancel(ctx context.Context, j *model.Job) {
	admins, err := l.db.EnabledAdminIDs(ctx)
	if err != nil {
		l.log.Warn("listing administrators for a job's cancel", "err", err)
	}
	ended := *j
	ended.State = model.JobCanceled
	for _, id := range l.audience(ctx, ended, admins) {
		l.emitUserEvent(ctx, id, eventJob, apiPID(PrefixJob, j.PID))
	}
}

// catalogJob reads the job apiJobPID names.
func (l *Jobs) catalogJob(ctx context.Context, apiJobPID string) (*model.Job, error) {
	prefix, pid, ok := parseAPIPID(apiJobPID)
	if !ok || prefix != PrefixJob {
		return nil, errNotFound("no job with pid " + apiJobPID)
	}
	job, err := l.lib.Job(ctx, pid)
	if err != nil {
		if KindOf(err) == KindNotFound {
			return nil, errNotFound("no job with pid " + apiJobPID)
		}
		return nil, classify(err)
	}
	return job, nil
}

// Status reports one catalog job.
func (l *Jobs) Status(ctx context.Context, apiJobPID string) (Job, error) {
	job, err := l.catalogJob(ctx, apiJobPID)
	if err != nil {
		return Job{}, err
	}
	out := []Job{l.jobOut(job)}
	l.nameJobTargets(ctx, out)
	return out[0], nil
}

// StatusFor reads one job for a caller in its audience (the one
// Jobs.audience tells of it): an administrator, or the account that
// started a targeted job while its origin row still holds them. Anyone
// else is refused.
func (l *Jobs) StatusFor(ctx context.Context, uc *UserCtx, apiJobPID string) (Job, error) {
	if uc.Admin {
		return l.Status(ctx, apiJobPID)
	}
	// Who started it is read before the job: one that ends in between
	// is told and its origin dropped, which read the other way round
	// finds neither the starter nor an ended job.
	_, pid, _ := parseAPIPID(apiJobPID)
	origin, err := l.starter(ctx, pid)
	if err != nil {
		return Job{}, &Error{Kind: KindInternal, Err: err}
	}
	job, err := l.Status(ctx, apiJobPID)
	if err != nil {
		return job, err
	}
	starter := ""
	if job.Target != nil {
		starter = origin
	}
	// The starter, or, once a job on an item has ended and its origin is
	// told, anyone who may edit that item: a kind change's starter reads
	// the result their screen follows after the origin has gone.
	if (starter != "" && starter == uc.ID) || l.mayReadEndedItemJob(ctx, uc, job) {
		l.narrowJob(ctx, uc, &job)
		return job, nil
	}
	return Job{}, &Error{Kind: KindForbidden, Msg: "only administrators and the job's starter may read it"}
}

// narrowJob leaves a job with what a reader who is not an administrator
// may read of it: a scan's per-library runs and the server's paths are
// the administrators', and a kind change's report keeps what is in the
// reader's sight.
func (l *Jobs) narrowJob(ctx context.Context, uc *UserCtx, job *Job) {
	job.Cancelable = false
	if job.Scan != nil {
		job.Scan.Runs, job.Scan.RootsUnreachable = nil, nil
	}
	job.Error = l.failureWordsFor(uc, job.Error)
	if k := job.SetKind; k != nil {
		l.narrowKindTally(ctx, uc, k)
	}
}

// failureWordsFor is failureWords for a reader who may not be granted
// every library: a failure naming a file in one they are not says only
// that.
func (l *Jobs) failureWordsFor(uc *UserCtx, s string) string {
	if !uc.AllLibraries {
		for _, r := range l.Roots.libraryRoots() {
			p := cleanRootPath(r.Path)
			if p != "" && p != "." && !libraryGranted(uc, model.PID(r.PID)) && strings.Contains(s, p+string(filepath.Separator)) {
				return "it failed on a file in a library you are not granted"
			}
		}
	}
	return l.Ingest.failureWords(s)
}

// narrowKindTally leaves a kind change's report with what a reader who is
// not an administrator may see: an administrator's change can run over
// libraries they are not granted, so items out of their sight go, and so
// do write-back failures of files there. An item of the reader's own
// that folded into one out of their sight, as a book's key reaches
// across libraries, stays with the other withheld.
func (l *Jobs) narrowKindTally(ctx context.Context, uc *UserCtx, k *KindTallyDTO) {
	seen := map[string]bool{}
	visible := func(pid string) bool {
		if v, ok := seen[pid]; ok {
			return v
		}
		_, err := l.Grants.getVisibleItem(ctx, uc, pid)
		seen[pid] = err == nil
		return seen[pid]
	}
	k.Converted = slices.DeleteFunc(k.Converted, func(pid string) bool { return !visible(pid) })
	k.Created = slices.DeleteFunc(k.Created, func(pid string) bool { return !visible(pid) })
	for from, to := range k.Absorbed {
		switch {
		case visible(to):
		case l.Ingest.CanCurateItem(ctx, uc, from):
			k.Absorbed[from] = ""
		default:
			delete(k.Absorbed, from)
		}
	}
	k.WriteBackFailures = l.Editor.WriteBackFailuresFor(ctx, uc, k.WriteBackFailures)
}

// mayReadEndedItemJob reports whether a job that ran on an item has ended
// and the caller may edit that item now.
func (l *Jobs) mayReadEndedItemJob(ctx context.Context, uc *UserCtx, job Job) bool {
	if job.Target == nil || job.Target.Type != "item" || job.State == string(model.JobRunning) {
		return false
	}
	may, err := l.Ingest.MayCurateItem(ctx, uc, job.Target.PID)
	return err == nil && may
}

// listedOnceEnded are the targeted jobs the list keeps once they end:
// someone's deliberate act whose result is worth a row, not a burst.
var listedOnceEnded = map[string]bool{"set-kind": true, "organize-undo": true, "remove-root": true}

// requestJobKinds are the jobs each answered to the request that started
// it: an upload's import, its undo, a delete (one for a whole request, up to
// 500 items), a trash restore or purge. Ended, a burst of them would bury the
// passes, so the list keeps them only while they run.
var requestJobKinds = map[string]bool{"import": true, "take-back": true, "delete": true, "restore": true, "purge-trash": true}

// listableJobs reads the newest fetch catalog jobs and keeps those the list
// shows the caller (listedJob). It answers too how many the catalog read
// held, which falls short of fetch once there are no older jobs.
func (l *Jobs) listableJobs(ctx context.Context, uc *UserCtx, fetch int) ([]*model.Job, int, error) {
	jobs, err := l.lib.Jobs(ctx, fetch)
	if err != nil {
		return nil, 0, classify(err)
	}
	clearedAt, err := l.db.JobsClearedAt(ctx, uc.ID)
	if err != nil {
		return nil, 0, err
	}
	hidden, err := l.db.HiddenJobs(ctx, uc.ID)
	if err != nil {
		return nil, 0, err
	}
	read := len(jobs)
	return slices.DeleteFunc(jobs, func(j *model.Job) bool {
		return !listedJob(j, clearedAt, hidden)
	}), read, nil
}

// listedJob reports whether the list shows j to a caller who cleared what
// ended by clearedAt, and the hidden jobs one at a time: every running job,
// and an ended one unless it is targeted (listedOnceEnded aside), of a
// request kind, or cleared either way.
func listedJob(j *model.Job, clearedAt int64, hidden map[string]bool) bool {
	if j.State == model.JobRunning {
		return true
	}
	if requestJobKinds[j.Kind] || (j.TargetType != "" && !listedOnceEnded[j.Kind]) {
		return false
	}
	return jobEndedAt(j) > clearedAt && !hidden[string(j.PID)]
}

// jobEndedAt is when a job ended, from the first time it recorded.
func jobEndedAt(j *model.Job) int64 {
	switch {
	case j.FinishedAt != 0:
		return j.FinishedAt
	case j.HeartbeatAt != 0:
		return j.HeartbeatAt
	}
	return j.StartedAt
}

// ClearFinishedJobs hides the caller's listed ended jobs from their list
// and answers how many there were. The cut is the newest end among them,
// not the clock, so a job that ends during the call is neither counted nor
// hidden. Administrators only.
func (l *Jobs) ClearFinishedJobs(ctx context.Context, uc *UserCtx) (int, error) {
	if !uc.Admin {
		return 0, &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	jobs, _, err := l.listableJobs(ctx, uc, jobsFetchCap)
	if err != nil {
		return 0, err
	}
	var n int
	var newest int64
	for _, j := range jobs {
		if j.State != model.JobRunning {
			n++
			newest = max(newest, jobEndedAt(j))
		}
	}
	if n == 0 {
		return 0, nil
	}
	return n, l.db.SetJobsClearedAt(ctx, uc.ID, newest)
}

// ClearJob hides one ended job from the caller's list; the job itself stays.
// Repeating it, or clearing one already cleared with the rest, changes
// nothing they see. Administrators only.
func (l *Jobs) ClearJob(ctx context.Context, uc *UserCtx, apiJobPID string) error {
	if !uc.Admin {
		return &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	job, err := l.catalogJob(ctx, apiJobPID)
	if err != nil {
		return err
	}
	if job.State == model.JobRunning {
		return &Error{Kind: KindConflict, Msg: "this job is still running"}
	}
	return l.db.HideJob(ctx, uc.ID, string(job.PID), jobEndedAt(job))
}

// List lists recent catalog jobs, newest first, after any still running
// that newer ones pushed out. A finished targeted job is left out (read by
// pid): a burst of them would push the passes out. A kind change, an
// organize undo and a library removal are the exceptions
// (listedOnceEnded). A finished job of a per-item kind is left out too, and
// so are jobs the caller cleared, before the limit applies: the read widens
// past them until the page is full, the catalog has no older jobs, or it
// reaches jobsFetchCap. Administrators only.
func (l *Jobs) List(ctx context.Context, uc *UserCtx, limit int) ([]Job, error) {
	if !uc.Admin {
		return nil, &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	var jobs []*model.Job
	for fetch := min(limit*jobsOverfetch, jobsFetchCap); ; fetch = min(fetch*jobsOverfetch, jobsFetchCap) {
		listable, read, err := l.listableJobs(ctx, uc, fetch)
		if err != nil {
			return nil, err
		}
		jobs = listable
		if len(jobs) >= limit || read < fetch || fetch == jobsFetchCap {
			break
		}
	}
	jobs = jobs[:min(len(jobs), limit)]
	listed := make(map[model.PID]bool, len(jobs))
	for _, job := range jobs {
		listed[job.PID] = true
	}
	var out []Job
	running, err := l.followedRunning(ctx)
	if err != nil {
		l.log.Warn("jobs: reading the followed jobs", "err", err)
	}
	for _, pid := range running {
		if listed[pid] {
			continue
		}
		if job, err := l.lib.Job(ctx, pid); err == nil && job.State == model.JobRunning {
			out = append(out, l.jobOut(job))
		}
	}
	sortJobsNewestFirst(out)
	for _, job := range jobs {
		out = append(out, l.jobOut(job))
	}
	l.nameJobTargets(ctx, out)
	return out, nil
}
