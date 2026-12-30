package service

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

// The candidate cover worker's pace and bounds.
const (
	// coverWorkerTick backs up a lost wake, and starts the pass that asks
	// again for the keys that failed in the last one.
	coverWorkerTick = 5 * time.Minute
	// coverRelistEvery is how often at most the worker reads the pending
	// entries: a pass starts once it has gone by since the last read, and
	// a wake inside it works the entries people opened and the ones
	// identifications named only.
	coverRelistEvery = time.Minute
	// coverFailLimit is how many failures pass a key over until an
	// identification names it again.
	coverFailLimit = 3
	// coverOpenedMax is how many entries people opened go ahead of the
	// rest.
	coverOpenedMax = 8
	// coverIdentifiedMax is how many entries identifications named wait
	// ahead of the pass, the latest kept: about a minute of
	// identifications at MusicBrainz's pace. Past it the worker is that
	// far behind, and the pass reads the pending entries again to find
	// the ones that fell off.
	coverIdentifiedMax = 32
	// coverSweepEvery spaces the cover store sweeps an idle worker runs.
	coverSweepEvery = time.Hour
)

// coverWork is the cover worker's state, all of it in memory: a restart
// derives the work again from the pending entries, the store's listing and
// what approvals owe.
type coverWork struct {
	wake chan struct{}

	// mu guards opened, identified, fails and relist, which requests and
	// the identify worker change beside the worker.
	mu sync.Mutex
	// opened are the entries people opened lately, the latest first.
	opened []queuedCover
	// identified are the entries identifications named while a cover
	// they show was still to settle, the latest first.
	identified []queuedCover
	// fails counts each key's failures. At coverFailLimit the key is
	// passed over until an identification names it again.
	fails map[coverKey]int
	// relist says identified overflowed since the pending entries were
	// read.
	relist bool

	// The worker's own, touched by nothing else.
	// list is what is left of a pass, newest entry first, and listed is
	// when the pending entries were last read.
	list   []wdb.PendingCandidates
	listed time.Time
	// failed are the keys that failed and when, asked again in a pass that
	// starts coverRelistEvery on or later.
	failed map[coverKey]time.Time
	// touched are the entries owed a marker once their covers settle:
	// the worker asked for one of their covers, or a person or an
	// identification saw one still to settle. Both queues' owed flags move
	// here together at the top of each step, so an entry on both is owed
	// one marker, and its marker clears them on both.
	touched map[string]bool
	// resumeAt is when the archive, left alone for now, is asked again for
	// what nobody waits on, and owedAt when the next cover an approval owes
	// is due, zero for none.
	resumeAt, owedAt time.Time
	swept            time.Time
	// full says background fetching met the cap. It stays off until a
	// sweep leaves the store below the cap, so a cover a person's write
	// displaced is not fetched straight back.
	full bool
	// listHook runs as the worker reads the pending entries, in a test.
	// Nothing in the server sets it.
	listHook func()
}

// queuedCover is an entry waiting ahead of the pass. owed says a person
// or an identification saw a cover it shows still to settle since the
// worker's last step began, so its marker is owed.
type queuedCover struct {
	id   string
	owed bool
}

// coverJob is the key a worker step settles, mbid as the candidate names
// it. unasked is a release MusicBrainz says has no front, which is
// recorded as a miss without asking.
type coverJob struct {
	key     coverKey
	mbid    string
	unasked bool
}

// coverStep is where an entry's candidates stand for the worker.
type coverStep uint8

const (
	// coverSettled: every key it needs is stored, a miss, or passed over.
	coverSettled coverStep = iota
	// coverAsk: the job names a key still to settle.
	coverAsk
	// coverLater: what is left failed in this pass.
	coverLater
)

// coverWakeup is the candidate cover worker's lossy wake.
func (l *Ingest) coverWakeup() {
	select {
	case l.coverWork.wake <- struct{}{}:
	default:
	}
}

// RunCandidateCovers is the cover worker: it fetches the covers review
// candidates show into the cover store and those approvals owe onto their
// tracks, one at a time at the archive's pace, on each wake, on a slow tick,
// when the archive's rest ends, and when the next one owed is due. Without an
// archive client there is nothing to run.
func (l *Ingest) RunCandidateCovers(ctx context.Context) error {
	if l.releaseCovers == nil {
		return nil
	}
	tick := time.NewTicker(coverWorkerTick)
	defer tick.Stop()
	for {
		for l.drainCandidateCovers(ctx) {
		}
		var resume <-chan time.Time
		var timer *time.Timer
		now, next := l.candidateCovers.now(), time.Time{}
		for _, at := range []time.Time{l.coverWork.resumeAt, l.coverWork.owedAt} {
			if at.After(now) && (next.IsZero() || at.Before(next)) {
				next = at
			}
		}
		if !next.IsZero() {
			timer = time.NewTimer(next.Sub(now))
			resume = timer.C
		}
		select {
		case <-ctx.Done():
		case <-l.coverWork.wake:
		case <-tick.C:
		case <-resume:
		}
		if timer != nil {
			timer.Stop()
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}

// drainCandidateCovers runs one step of the cover worker, one cover, and
// answers whether to go on. Entries people opened go first, as their writes,
// then what approvals owe and is due, then as background writes the entries
// identifications named and a pass over the pending entries, newest first.
// While the archive rests, and at the store's cap, nothing runs in the
// background, so nothing is listed. An idle worker sweeps the store.
func (l *Ingest) drainCandidateCovers(ctx context.Context) bool {
	w := &l.coverWork
	if l.releaseCovers == nil || ctx.Err() != nil {
		return false
	}
	now := l.candidateCovers.now()
	if w.failed == nil {
		w.failed = map[coverKey]time.Time{}
		w.touched = map[string]bool{}
	}
	w.takeUpOwed()
	if l.coversQueued(ctx, &w.opened, coverPerson) || l.payOwedCovers(ctx, now) {
		return true
	}
	if now.Before(w.resumeAt) {
		return false
	}
	if !l.roomForBackground() {
		// No pass runs at the cap. Each wake starts afresh, so what failed
		// is asked again for the entries people open.
		w.list = nil
		clear(w.failed)
		l.idleCoverSweep(ctx, now)
		if w.full {
			return false
		}
	}
	if l.coversQueued(ctx, &w.identified, coverBackground) || l.coversListed(ctx, now) {
		return true
	}
	l.idleCoverSweep(ctx, now)
	return false
}

// takeUpOwed moves both queues' owed flags into touched, so an entry
// queued as owed its marker gets it whoever fetches its covers, and an
// entry on both queues gets it once.
func (w *coverWork) takeUpOwed() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, q := range []*[]queuedCover{&w.opened, &w.identified} {
		for i := range *q {
			if (*q)[i].owed {
				(*q)[i].owed = false
				w.touched[(*q)[i].id] = true
			}
		}
	}
}

// coversQueued works a queue of entries in order, each read back by id,
// until one asks the archive, written as by says. An entry no longer
// waiting, or settled, leaves the queue. An entry whose keys left failed
// stays on a person's queue, and leaves the identifications' to the next
// pass, which lists it.
func (l *Ingest) coversQueued(ctx context.Context, q *[]queuedCover, by coverWriter) bool {
	w := &l.coverWork
	w.mu.Lock()
	ids := make([]string, len(*q))
	for i := range *q {
		ids[i] = (*q)[i].id
	}
	w.mu.Unlock()
	for _, id := range ids {
		e, ok := l.readCoverEntry(ctx, id)
		if !ok {
			w.unqueue(q, id)
			continue
		}
		job, step := l.nextCoverJob(ctx, &e)
		switch {
		case step == coverAsk && by == coverBackground && !l.roomForBackground():
			return false
		case step == coverAsk:
			l.runCoverJob(ctx, &e, job, by)
			return true
		case step == coverSettled:
			w.unqueue(q, id)
			l.coversSettled(ctx, id)
		case by == coverBackground:
			w.unqueue(q, id)
		}
	}
	return false
}

// coversListed works the pass over the pending entries and answers
// whether it asked the archive. The entries are read when no pass is
// under way, or when identified overflowed, once coverRelistEvery has
// gone by since the last read.
func (l *Ingest) coversListed(ctx context.Context, now time.Time) bool {
	w := &l.coverWork
	if !l.roomForBackground() {
		w.list = nil
		return false
	}
	w.mu.Lock()
	relist := w.relist
	w.mu.Unlock()
	if (w.list == nil || relist) && now.Sub(w.listed) >= coverRelistEvery {
		if w.list == nil {
			// A pass starts: what failed in the last is asked again, and what
			// failed a moment ago in the next.
			maps.DeleteFunc(w.failed, func(_ coverKey, at time.Time) bool { return now.Sub(at) >= coverRelistEvery })
		}
		if !l.listCoverWork(ctx, now) {
			return false
		}
	}
	for len(w.list) > 0 {
		e := &w.list[0]
		if _, step := l.coverWant(e.Candidates, w.failed); step == coverLater || step == coverSettled && !w.touched[e.ID] {
			w.list = w.list[1:]
			continue
		}
		// Read back before each ask: an entry decided or identifying again
		// since the list was read, or since its last cover came, costs
		// nothing more.
		fresh, ok := l.readCoverEntry(ctx, e.ID)
		if !ok {
			w.list = w.list[1:]
			continue
		}
		*e = fresh
		job, step := l.nextCoverJob(ctx, e)
		if step == coverAsk {
			if !l.roomForBackground() {
				w.list = nil
				return false
			}
			l.runCoverJob(ctx, e, job, coverBackground)
			return true
		}
		if step == coverSettled {
			l.coversSettled(ctx, e.ID)
		}
		w.list = w.list[1:]
	}
	w.list = nil
	return false
}

// roomForBackground reports whether a background fetch may run, and turns
// background fetching off once the store meets its cap.
func (l *Ingest) roomForBackground() bool {
	w := &l.coverWork
	if !w.full && l.candidateCovers.atCap() {
		w.full = true
	}
	return !w.full
}

// idleCoverSweep sweeps the cover store when the last sweep was an hour
// or more ago, and turns background fetching back on when that leaves the
// store below its cap.
func (l *Ingest) idleCoverSweep(ctx context.Context, now time.Time) {
	w := &l.coverWork
	if now.Sub(w.swept) < coverSweepEvery {
		return
	}
	w.swept = now
	l.sweepCandidateCovers(ctx)
	w.full = w.full && l.candidateCovers.atCap()
}

// listCoverWork reads the pending entries not being identified, newest
// first, as the pass's list. What it holds for entries no longer pending
// goes.
func (l *Ingest) listCoverWork(ctx context.Context, now time.Time) bool {
	w := &l.coverWork
	w.mu.Lock()
	w.relist = false
	w.mu.Unlock()
	if w.listHook != nil {
		w.listHook()
	}
	w.listed = now
	var list []wdb.PendingCandidates
	named := map[coverKey]bool{}
	err := l.eachPendingCandidates(ctx, func(e wdb.PendingCandidates) bool {
		if !e.Identifying {
			list = append(list, e)
		}
		for _, c := range e.Candidates {
			for _, k := range candidateCoverKeys(c) {
				named[k] = true
			}
		}
		return true
	})
	if err != nil {
		if ctx.Err() == nil {
			l.log.Warn("listing candidate covers to fetch", "err", err)
		}
		w.list = nil
		return false
	}
	w.list = list
	pending := map[string]bool{}
	for _, e := range list {
		pending[e.ID] = true
	}
	w.mu.Lock()
	for _, qe := range slices.Concat(w.opened, w.identified) {
		pending[qe.id] = true
	}
	for k := range w.fails {
		if !named[k] {
			delete(w.fails, k)
		}
	}
	w.mu.Unlock()
	for id := range w.touched {
		if !pending[id] {
			delete(w.touched, id)
		}
	}
	return true
}

// candidateCoverKeys are the keys a candidate names, release and group,
// UUIDs only.
func candidateCoverKeys(c wdb.CandidateRef) []coverKey {
	var out []coverKey
	if k, ok := releaseCoverKey(c.MBID); ok {
		out = append(out, k)
	}
	if k, ok := groupCoverKey(c.ReleaseGroupMBID); ok {
		out = append(out, k)
	}
	return out
}

// candidateRefs are the payload's candidates as the worker reads them.
func candidateRefs(cands []reviewCandidateDoc) []wdb.CandidateRef {
	out := make([]wdb.CandidateRef, len(cands))
	for i, c := range cands {
		out[i] = wdb.CandidateRef{MBID: c.MBID, ReleaseGroupMBID: c.ReleaseGroupMBID, Front: c.Front}
	}
	return out
}

// readCoverEntry reads an entry back by id, while it waits for a decision
// and is not being identified.
func (l *Ingest) readCoverEntry(ctx context.Context, id string) (wdb.PendingCandidates, bool) {
	e, err := l.db.ReviewEntryByID(ctx, id)
	if err != nil || e.Status != reviewPending || e.Identifying {
		return wdb.PendingCandidates{}, false
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
		return wdb.PendingCandidates{}, false
	}
	return wdb.PendingCandidates{
		ID: e.ID, UploadedBy: e.UploadedBy, CreatedAtNS: e.CreatedAtNS, Candidates: candidateRefs(payload.Candidates),
	}, true
}

// unqueue takes id off q, one of the queues mu guards.
func (w *coverWork) unqueue(q *[]queuedCover, id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	*q = slices.DeleteFunc(*q, func(o queuedCover) bool { return o.id == id })
}

// enqueueLocked puts id first on q, one of the queues mu guards, owed its
// marker, keeps at most limit, and reports whether one fell off the end.
// mu is held.
func (w *coverWork) enqueueLocked(q *[]queuedCover, id string, limit int) bool {
	*q = slices.Insert(slices.DeleteFunc(*q, func(o queuedCover) bool { return o.id == id }), 0, queuedCover{id: id, owed: true})
	if len(*q) <= limit {
		return false
	}
	*q = (*q)[:limit]
	return true
}

// coverWant walks an entry's candidates in order for the first key still
// to settle: a release's front, unless MusicBrainz says it has none, and
// its release group's once the release is a miss or passed over. A key
// passed over, and one in skip, settle nothing.
func (l *Ingest) coverWant(cands []wdb.CandidateRef, skip map[coverKey]time.Time) (coverJob, coverStep) {
	w, s := &l.coverWork, l.candidateCovers
	passedOver := func(k coverKey) bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.fails[k] >= coverFailLimit
	}
	later := false
	for _, c := range cands {
		rk, ok := releaseCoverKey(c.MBID)
		if !ok {
			continue
		}
		switch st := s.state(rk); {
		case st.stored:
			continue
		case st.miss, passedOver(rk):
			// The group's front may stand in for the release's.
		case !skip[rk].IsZero():
			later = true
			continue
		case c.Front != nil && !*c.Front:
			return coverJob{key: rk, mbid: c.MBID, unasked: true}, coverAsk
		default:
			return coverJob{key: rk, mbid: c.MBID}, coverAsk
		}
		gk, ok := groupCoverKey(c.ReleaseGroupMBID)
		if !ok {
			continue
		}
		switch gs := s.state(gk); {
		case gs.stored, gs.miss, passedOver(gk):
		case !skip[gk].IsZero():
			later = true
		default:
			return coverJob{key: gk, mbid: c.ReleaseGroupMBID}, coverAsk
		}
	}
	if later {
		return coverJob{}, coverLater
	}
	return coverJob{}, coverSettled
}

// nextCoverJob is coverWant for the worker, which records on the way each
// release MusicBrainz says has no front as a miss, unasked.
func (l *Ingest) nextCoverJob(ctx context.Context, e *wdb.PendingCandidates) (coverJob, coverStep) {
	w := &l.coverWork
	for {
		job, step := l.coverWant(e.Candidates, w.failed)
		if step != coverAsk || !job.unasked {
			return job, step
		}
		w.touched[e.ID] = true
		if err := l.candidateCovers.putMiss(job.key); err != nil {
			if ctx.Err() == nil {
				l.log.Warn("recording a release with no front", "key", job.key.stem(), "err", err)
			}
			w.failed[job.key] = l.candidateCovers.now()
		}
	}
}

// fetchCandidateCover asks the archive for one key's front and keeps the
// answer as by writes it: a cover, or a miss. err is the archive's failure, and
// kept the store's. One somebody waits on is asked urgently, past a rest.
func (l *Ingest) fetchCandidateCover(ctx context.Context, job coverJob, by coverWriter) (err, kept error) {
	if by == coverPerson {
		ctx = providers.WithUrgency(ctx)
	}
	fetch := l.releaseCovers.FrontCover
	if job.key.kind == coverGroup {
		fetch = l.releaseCovers.GroupFrontCover
	}
	data, _, err := fetch(ctx, job.mbid)
	switch {
	case err == nil:
		_, kept = l.candidateCovers.putCover(job.key, data, by)
	case errors.Is(err, providers.ErrNoCover):
		err, kept = nil, l.candidateCovers.putMiss(job.key)
	}
	return err, kept
}

// runCoverJob fetches one key of e. A failure passes the key over for this
// pass and counts against it. An archive left alone for now is no failure, nor
// is a store that takes nothing: what nobody waits on sleeps until the one is
// asked again, and for a while over the other. An entry it leaves settled is
// marked at once.
func (l *Ingest) runCoverJob(ctx context.Context, e *wdb.PendingCandidates, job coverJob, by coverWriter) {
	w := &l.coverWork
	w.touched[e.ID] = true
	err, kept := l.fetchCandidateCover(ctx, job, by)
	resting, rests := errors.AsType[*providers.RestingError](err)
	switch {
	case ctx.Err() != nil:
		return
	case rests:
		w.resumeAt = resting.Until
		if by == coverPerson {
			w.failed[job.key] = l.candidateCovers.now()
		}
	case err == nil && kept == nil:
	case errors.Is(kept, errCoverStoreFull):
		w.full = true
	case errors.Is(kept, errCoverUnusable):
		// No row could draw it, and asking again would fetch the same
		// picture.
		l.log.Info("passing over a candidate cover no rendition comes from", "key", job.key.stem(), "err", kept)
		w.mu.Lock()
		w.fails[job.key] = coverFailLimit
		w.mu.Unlock()
	case kept != nil:
		// The store takes nothing, a full disk say, which is no failure of the
		// cover: fetching on would only throw more away.
		w.failed[job.key] = l.candidateCovers.now()
		w.resumeAt = l.candidateCovers.now().Add(coverWorkerTick)
		l.log.Warn("keeping a candidate cover", "key", job.key.stem(), "pause", coverWorkerTick, "err", kept)
	default:
		w.failed[job.key] = l.candidateCovers.now()
		w.mu.Lock()
		w.fails[job.key]++
		n := w.fails[job.key]
		w.mu.Unlock()
		l.log.Warn("fetching a candidate cover", "key", job.key.stem(), "failures", n, "err", err)
	}
	if _, step := l.coverWant(e.Candidates, w.failed); step == coverSettled {
		l.coversSettled(ctx, e.ID)
	}
}

// coversSettled sends entry id's review-covers marker, to whoever its
// review markers reach, when it is owed one and, read back, still waits
// for a decision and is not being identified. The marker answers every
// sighting so far, so the entry's owed flags on both queues clear with it.
func (l *Ingest) coversSettled(ctx context.Context, id string) {
	w := &l.coverWork
	if !w.touched[id] {
		return
	}
	delete(w.touched, id)
	e, ok := l.readCoverEntry(ctx, id)
	if !ok {
		return
	}
	w.mu.Lock()
	for _, q := range []*[]queuedCover{&w.opened, &w.identified} {
		for i := range *q {
			if (*q)[i].id == id {
				(*q)[i].owed = false
			}
		}
	}
	w.mu.Unlock()
	for _, to := range distinctIDs(l.reviewRecipients(ctx, e.UploadedBy)) {
		l.emitUserEvent(ctx, to, eventReviewCovers, id)
	}
}

// coversOpened puts an entry a person opened ahead of the worker's other
// work when a cover it shows is still to settle, and wakes the worker.
func (l *Ingest) coversOpened(e *wdb.ReviewEntry, cands []reviewCandidateDoc) {
	if l.releaseCovers == nil || e.Status != reviewPending || e.Identifying {
		return
	}
	if _, step := l.coverWant(candidateRefs(cands), nil); step != coverAsk {
		return
	}
	w := &l.coverWork
	w.mu.Lock()
	w.enqueueLocked(&w.opened, e.ID, coverOpenedMax)
	w.mu.Unlock()
	l.coverWakeup()
}

// coversNamed tells the worker an identification of entry id named
// cands: a miss asked a day or more ago is forgotten, so the archive is
// asked again, and a key passed over is tried again. When a cover they
// show is still to settle the entry goes ahead of the pass and the worker
// wakes.
func (l *Ingest) coversNamed(id string, cands []reviewCandidateDoc) {
	if l.releaseCovers == nil {
		return
	}
	w := &l.coverWork
	refs := candidateRefs(cands)
	for _, c := range refs {
		for _, k := range candidateCoverKeys(c) {
			l.candidateCovers.forgetMiss(k, coverMissTTL)
			w.mu.Lock()
			delete(w.fails, k)
			w.mu.Unlock()
		}
	}
	if _, step := l.coverWant(refs, nil); step != coverAsk {
		return
	}
	w.mu.Lock()
	if w.enqueueLocked(&w.identified, id, coverIdentifiedMax) {
		w.relist = true
	}
	w.mu.Unlock()
	l.coverWakeup()
}
