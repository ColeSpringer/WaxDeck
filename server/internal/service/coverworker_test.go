package service

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"

	"github.com/colespringer/waxdeck/fixtures"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

// coverStub is a Cover Art Archive over httptest. Each path answers as
// set, a 404 when unset, and counts its requests. A gated path holds its
// answer until the gate closes.
type coverStub struct {
	srv     *httptest.Server
	mu      sync.Mutex
	replies map[string]coverReply
	hits    map[string]int
	order   []string
	arrived chan string
}

type coverReply struct {
	status int
	body   []byte
	gate   chan struct{}
}

func newCoverStub(t *testing.T) *coverStub {
	t.Helper()
	s := &coverStub{replies: map[string]coverReply{}, hits: map[string]int{}, arrived: make(chan string, 1024)}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		rep, ok := s.replies[r.URL.Path]
		s.hits[r.URL.Path]++
		s.order = append(s.order, r.URL.Path)
		s.mu.Unlock()
		s.arrived <- r.URL.Path
		if rep.gate != nil {
			select {
			case <-rep.gate:
			case <-r.Context().Done():
				return
			}
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(cmp.Or(rep.status, http.StatusOK))
		_, _ = w.Write(rep.body)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func releasePath(mbid string) string { return "/release/" + mbid + "/front-500" }
func groupPath(mbid string) string   { return "/release-group/" + mbid + "/front-500" }

func (s *coverStub) set(path string, rep coverReply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replies[path] = rep
}

func (s *coverStub) hitsOf(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

func (s *coverStub) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.order)
}

// client is the archive client WaxDeck runs, against the stub, paced at
// interval.
func (s *coverStub) client(interval time.Duration) *providers.CoverArt {
	return providers.NewCoverArt(providers.CoverArtConfig{BaseURL: s.srv.URL, MinInterval: interval, UserAgent: "waxdeck-test"})
}

// waitArrival waits for the stub to receive a request for path.
func (s *coverStub) waitArrival(t *testing.T, path string) {
	t.Helper()
	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case p := <-s.arrived:
			if p == path {
				return
			}
		case <-timeout.C:
			t.Fatalf("the archive never saw %s", path)
		}
	}
}

// archiveCall is one FrontCover or GroupFrontCover a test archive was
// asked, with what it answered.
type archiveCall struct {
	what string
	err  error
}

// enteredArchive is an archive client that says when each ask enters it
// and records what each ask came to.
type enteredArchive struct {
	ReleaseCovers
	entered chan string
	mu      sync.Mutex
	calls   []archiveCall
}

func (a *enteredArchive) record(what string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, archiveCall{what, err})
}

func (a *enteredArchive) answered() []archiveCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

func (a *enteredArchive) FrontCover(ctx context.Context, mbid string) ([]byte, string, error) {
	a.entered <- "release/" + mbid
	data, mime, err := a.ReleaseCovers.FrontCover(ctx, mbid)
	a.record("release/"+mbid, err)
	return data, mime, err
}

func (a *enteredArchive) GroupFrontCover(ctx context.Context, mbid string) ([]byte, string, error) {
	a.entered <- "release-group/" + mbid
	data, mime, err := a.ReleaseCovers.GroupFrontCover(ctx, mbid)
	a.record("release-group/"+mbid, err)
	return data, mime, err
}

// forget clears what the archive was asked so far.
func (f *fakeReleaseCovers) forget() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked, f.spent = nil, 0
}

// coverWorkFixture is a service whose candidate covers come from archive,
// the store and the worker on a test clock.
type coverWorkFixture struct {
	ctx   context.Context
	svc   *Library
	uc    *UserCtx
	s     *candidateCoverStore
	clock *coverClock
}

func openCoverWorkFixture(t *testing.T, archive ReleaseCovers) coverWorkFixture {
	t.Helper()
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) { c.ReleaseCovers = archive })
	clock := newCoverClock()
	svc.Ingest.candidateCovers.now = clock.now
	return coverWorkFixture{ctx: ctx, svc: svc, uc: uc, s: svc.Ingest.candidateCovers, clock: clock}
}

// pendingCovers stores a pending entry offering cands, created at
// created and sent by uploadedBy.
func pendingCovers(t *testing.T, ctx context.Context, svc *Library, id, uploadedBy string, created int64, cands ...reviewCandidateDoc) {
	t.Helper()
	if err := svc.db.InsertReviewEntry(ctx, wdb.ReviewEntry{
		ID: id, Kind: reviewKindMatch, Status: reviewPending, MediaType: "music", Origin: reviewOriginRematch,
		UploadedBy: uploadedBy, Payload: marshalJSON(reviewPayload{Candidates: cands}), CreatedAtNS: created,
	}); err != nil {
		t.Fatal(err)
	}
}

func coverCand(release, group string) reviewCandidateDoc {
	return reviewCandidateDoc{MBID: release, ReleaseGroupMBID: group, Title: "Candidate " + release[:8]}
}

// drainCovers runs the cover worker until it goes idle and answers how
// many steps did work.
func drainCovers(t *testing.T, ctx context.Context, svc *Library) int {
	t.Helper()
	n := 0
	for svc.Ingest.drainCandidateCovers(ctx) {
		if n++; n > 1000 {
			t.Fatal("the cover worker never went idle")
		}
	}
	return n
}

// backlogRelease is the n-th release id of a test's backlog.
func backlogRelease(n int) string { return fmt.Sprintf("%08x-0000-4000-8000-%012x", n, n) }

// The worker takes an entry a person opened first, then the rest newest
// first, one archive ask at a time.
func TestTheCoverWorkerTakesAnOpenedEntryFirstThenTheNewest(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{
		coverRelease1: thumbnailPNG(t, 10), coverRelease2: thumbnailPNG(t, 20), coverRelease3: thumbnailPNG(t, 30),
	}}
	f := openCoverWorkFixture(t, covers)
	base := time.Now().UnixNano()
	pendingCovers(t, f.ctx, f.svc, "rv-01OLD", "", base, coverCand(coverRelease1, ""))
	pendingCovers(t, f.ctx, f.svc, "rv-02MID", "", base+1, coverCand(coverRelease2, ""))
	pendingCovers(t, f.ctx, f.svc, "rv-03NEW", "", base+2, coverCand(coverRelease3, ""))
	if _, err := f.svc.Ingest.GetReviewEntry(f.ctx, f.uc, "rv-01OLD"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if !f.svc.Ingest.drainCandidateCovers(f.ctx) {
			t.Fatal("the worker went idle with covers left to fetch")
		}
	}
	_, asked := covers.spentAsking()
	if want := []string{"release/" + coverRelease1, "release/" + coverRelease3, "release/" + coverRelease2}; !slices.Equal(asked, want) {
		t.Errorf("asked %v, want %v: the opened entry, then the newest", asked, want)
	}
	if f.svc.Ingest.drainCandidateCovers(f.ctx) {
		t.Error("the worker found work once every cover was held")
	}
	if n := markers(t, f.ctx, f.svc, f.uc.ID, eventReviewCovers, "rv-01OLD"); n != 1 {
		t.Errorf("the opened entry heard %d covers markers, want 1", n)
	}
}

// A release MusicBrainz says has no front is recorded as a miss without
// asking the archive, and its release group's front is asked instead.
func TestAReleaseWithNoFrontCostsNoArchiveRequest(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{group: map[string][]byte{coverGroup1: thumbnailPNG(t, 40)}}
	f := openCoverWorkFixture(t, covers)
	no := false
	cand := coverCand(coverRelease1, coverGroup1)
	cand.Front = &no
	pendingCovers(t, f.ctx, f.svc, "rv-01BARE", "", time.Now().UnixNano(), cand)
	drainCovers(t, f.ctx, f.svc)
	_, asked := covers.spentAsking()
	if want := []string{"release-group/" + coverGroup1}; !slices.Equal(asked, want) {
		t.Errorf("asked %v, want only the group's front %v", asked, want)
	}
	if st := f.s.state(mustKey(releaseCoverKey(coverRelease1))); !st.miss {
		t.Errorf("the release without a front reads %+v, want a miss", st)
	}
	if st := f.s.state(mustKey(groupCoverKey(coverGroup1))); !st.stored {
		t.Errorf("the group's front reads %+v, want it stored", st)
	}
}

// The marker fires once for each entry the worker settled, to the
// entry's uploader and the administrators, and never for an entry it had
// nothing to fetch for.
func TestTheCoversMarkerFiresOncePerEntryTheWorkerSettled(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{
		coverRelease1: thumbnailPNG(t, 10), coverRelease2: thumbnailPNG(t, 20), coverRelease3: thumbnailPNG(t, 30),
	}}
	f := openCoverWorkFixture(t, covers)
	member, err := f.svc.Identity.CreateAccount(f.ctx, AccountCreate{Username: "sender", Password: "correct-horse"})
	if err != nil {
		t.Fatal(err)
	}
	putCoverOK(t, f.s, mustKey(releaseCoverKey(coverRelease3)), thumbnailPNG(t, 30), coverBackground)
	base := time.Now().UnixNano()
	pendingCovers(t, f.ctx, f.svc, "rv-01HELD", "", base, coverCand(coverRelease3, ""))
	pendingCovers(t, f.ctx, f.svc, "rv-02SHARED", "", base+1, coverCand(coverRelease1, ""))
	pendingCovers(t, f.ctx, f.svc, "rv-03FETCHED", member.User.ID, base+2,
		coverCand(coverRelease1, ""), coverCand(coverRelease2, ""))
	drainCovers(t, f.ctx, f.svc)
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); len(asked) != 2 {
		t.Errorf("asked %v, want the two covers no entry held", asked)
	}
	for _, c := range []struct {
		user, entry string
		want        int
	}{
		{f.uc.ID, "rv-03FETCHED", 1},
		{member.User.ID, "rv-03FETCHED", 1},
		{f.uc.ID, "rv-02SHARED", 0},
		{f.uc.ID, "rv-01HELD", 0},
	} {
		if n := markers(t, f.ctx, f.svc, c.user, eventReviewCovers, c.entry); n != c.want {
			t.Errorf("%s heard %d covers markers for %s, want %d", c.user, n, c.entry, c.want)
		}
	}
}

// An archive answering a failure, a 500 or its HTML page with a 200, is
// asked once and then left alone for a back-off that grows. A release
// that fails three times is passed over and its group asked in its place,
// which settles the entry: its marker fires.
func TestAnUnwellArchiveIsAskedOnceThenLeftAloneForTheBackOff(t *testing.T) {
	t.Parallel()
	for name, reply := range map[string]coverReply{
		"500":  {status: http.StatusInternalServerError},
		"html": {body: []byte("<!DOCTYPE html><html><body>The archive is busy.</body></html>")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stub := newCoverStub(t)
			stub.set(releasePath(coverRelease1), reply)
			f := openCoverWorkFixture(t, stub.client(time.Millisecond))
			pendingCovers(t, f.ctx, f.svc, "rv-01UNWELL", "", time.Now().UnixNano(), coverCand(coverRelease1, coverGroup1))
			asked := func(want int, when string) {
				t.Helper()
				if n := stub.hitsOf(releasePath(coverRelease1)); n != want {
					t.Fatalf("%s: the archive was asked %d times, want %d", when, n, want)
				}
			}
			marked := func(want int, when string) {
				t.Helper()
				if n := markers(t, f.ctx, f.svc, f.uc.ID, eventReviewCovers, "rv-01UNWELL"); n != want {
					t.Fatalf("%s: %d covers markers, want %d", when, n, want)
				}
			}
			// A pass, and the one the tick starts after it.
			pass := func() {
				drainCovers(t, f.ctx, f.svc)
				drainCovers(t, f.ctx, f.svc)
			}

			pass()
			asked(1, "the first pass")
			pass()
			f.clock.advance(coverBackoffFirst - time.Second)
			pass()
			asked(1, "inside the first back-off")
			f.clock.advance(time.Second)
			pass()
			asked(2, "past the first back-off")
			f.clock.advance(2*coverBackoffFirst - time.Second)
			pass()
			asked(2, "inside the second back-off, twice the first")
			marked(0, "two failures in")
			groupAsked := func(want int, when string) {
				t.Helper()
				if n := stub.hitsOf(groupPath(coverGroup1)); n != want {
					t.Fatalf("%s: the group was asked %d times, want %d", when, n, want)
				}
			}
			f.clock.advance(time.Second)
			pass()
			asked(3, "past the second back-off")
			groupAsked(0, "inside the third back-off")
			marked(0, "the third failure, the group still to ask")
			f.clock.advance(4 * coverBackoffFirst)
			pass()
			groupAsked(1, "past the third back-off")
			marked(1, "the group's miss")
			f.clock.advance(24 * time.Hour)
			pass()
			asked(3, "a day on, the key passed over")
			groupAsked(1, "a day on")
			marked(1, "a day on")
		})
	}
}

// At the cap the worker fetches nothing in the background and evicts
// nothing for it. An entry a person opens is still fetched, as theirs,
// and what that displaced is not fetched straight back: background
// fetching waits for a sweep to make room, as decisions do a day on.
func TestAtTheCapTheWorkerFetchesNothingInTheBackground(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{
		coverRelease1: thumbnailPNG(t, 10), coverRelease2: thumbnailPNG(t, 20), coverRelease3: thumbnailPNG(t, 30),
	}}
	f := openCoverWorkFixture(t, covers)
	base := time.Now().UnixNano()
	pendingCovers(t, f.ctx, f.svc, "rv-01FULL", "", base, coverCand(coverRelease1, ""), coverCand(coverRelease2, ""))
	held := []coverKey{mustKey(releaseCoverKey(coverRelease1)), mustKey(releaseCoverKey(coverRelease2))}
	for i, k := range held {
		putCoverOK(t, f.s, k, thumbnailPNG(t, uint8(10*(i+1))), coverBackground)
	}
	f.s.mu.Lock()
	f.s.capBytes = f.s.used
	f.s.mu.Unlock()
	pendingCovers(t, f.ctx, f.svc, "rv-02WAITS", "", base+1, coverCand(coverRelease3, ""))

	if n := drainCovers(t, f.ctx, f.svc); n != 0 {
		t.Errorf("the worker did %d steps at the cap", n)
	}
	if _, asked := covers.spentAsking(); len(asked) != 0 {
		t.Errorf("at the cap the archive was asked %v", asked)
	}
	for _, k := range held {
		if !f.s.state(k).stored {
			t.Errorf("%s, named by a pending entry, was evicted", k.stem())
		}
	}

	if _, err := f.svc.Ingest.GetReviewEntry(f.ctx, f.uc, "rv-02WAITS"); err != nil {
		t.Fatal(err)
	}
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); !slices.Equal(asked, []string{"release/" + coverRelease3}) {
		t.Errorf("an opened entry at the cap asked %v, want its own cover", asked)
	}
	if !f.s.state(mustKey(releaseCoverKey(coverRelease3))).stored {
		t.Error("an opened entry's cover was not stored at the cap")
	}

	covers.forget()
	covers.front[coverRelease4] = thumbnailPNG(t, 40)
	pendingCovers(t, f.ctx, f.svc, "rv-03LATER", "", base+2, coverCand(coverRelease4, ""))
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); len(asked) != 0 {
		t.Errorf("before a sweep made room the worker asked %v", asked)
	}
	e, err := f.svc.db.ReviewEntryByID(f.ctx, "rv-01FULL")
	if err != nil {
		t.Fatal(err)
	}
	markDecided(&e, reviewApplied, f.uc.ID)
	if err := f.svc.db.UpdateReviewEntry(f.ctx, e); err != nil {
		t.Fatal(err)
	}
	f.clock.advance(coverNamedTTL + time.Hour)
	drainCovers(t, f.ctx, f.svc)
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); !slices.Equal(asked, []string{"release/" + coverRelease4}) {
		t.Errorf("once a sweep made room the worker asked %v, want the waiting cover", asked)
	}
}

// A miss is asked again only once an identification names its key and
// the miss is more than a day old.
func TestAMissIsAskedAgainOnlyWhenAnIdentificationNamesItADayOn(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{}
	f := openCoverWorkFixture(t, covers)
	cand := coverCand(coverRelease1, coverGroup1)
	pendingCovers(t, f.ctx, f.svc, "rv-01MISS", "", time.Now().UnixNano(), cand)
	both := []string{"release/" + coverRelease1, "release-group/" + coverGroup1}
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); !slices.Equal(asked, both) {
		t.Fatalf("asked %v, want %v", asked, both)
	}
	covers.forget()

	f.clock.advance(coverMissTTL - time.Minute)
	f.svc.Ingest.coversNamed("rv-01MISS", []reviewCandidateDoc{cand})
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); len(asked) != 0 {
		t.Errorf("misses under a day old were asked again: %v", asked)
	}
	f.clock.advance(time.Hour)
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); len(asked) != 0 {
		t.Errorf("misses no identification named again were asked again: %v", asked)
	}
	f.svc.Ingest.coversNamed("rv-01MISS", []reviewCandidateDoc{cand})
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); !slices.Equal(asked, both) {
		t.Errorf("asked %v once an identification named day-old misses, want %v", asked, both)
	}
}

// coverSource is a match source answering one release with MusicBrainz
// ids.
type coverSource struct{ rel *match.Release }

func (s coverSource) ReleaseByMBID(_ context.Context, mbid string) (*match.Release, error) {
	if mbid == s.rel.MBID {
		return s.rel, nil
	}
	return nil, nil
}
func (coverSource) ReleasesByGroup(context.Context, string) ([]*match.Release, error) {
	return nil, nil
}
func (coverSource) LookupFingerprint(context.Context, match.Fingerprint) ([]match.FingerprintHit, error) {
	return nil, nil
}
func (s coverSource) SearchReleases(context.Context, string, string, int) ([]*match.Release, error) {
	return []*match.Release{s.rel}, nil
}
func (s coverSource) SearchRecordings(context.Context, string, string, string, string) (match.RecordingSearch, error) {
	return match.RecordingSearch{Releases: []*match.Release{s.rel}}, nil
}

// A search again is an identification: it has misses a day old asked
// again, and younger ones kept.
func TestASearchAgainAsksDayOldMissesAgain(t *testing.T) {
	t.Parallel()
	rel := &match.Release{MBID: coverRelease1, ReleaseGroupMBID: coverGroup1, Title: "Harbor Lights",
		Artist: "The Cardinal Waves", Year: 2014, Media: 1, Tracks: []match.ReleaseTrack{{
			RecordingMBID: "00000000-0000-4000-8000-0000000000c1", Title: "Harbor Lights", Position: 1, DurationSec: 3,
		}}}
	covers := &fakeReleaseCovers{}
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) {
		cfg.MatchSource = coverSource{rel: rel}
		cfg.ReleaseCovers = covers
	})
	clock := newCoverClock()
	svc.Ingest.candidateCovers.now = clock.now
	paths, err := fixtures.Generate(t.TempDir(), fixtures.Spec{
		Name: "harbor", Codec: fixtures.CodecFLAC, Duration: 3 * time.Second,
		Tags: map[string]string{"TITLE": "Harbor Lights", "ARTIST": "The Cardinal Waves", "ALBUM": "Harbor Lights"},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := pendingUnitOf(t, ctx, svc, uc, "music", paths...)
	identify := func() {
		t.Helper()
		for n := 0; n < 10 && svc.Ingest.DrainMatchQueue(ctx); n++ {
		}
		if e, err := svc.db.ReviewEntryByID(ctx, id); err != nil || e.Status != reviewPending || e.Identifying {
			t.Fatalf("entry = %s identifying %v (%v), want it pending and identified", e.Status, e.Identifying, err)
		}
	}
	identify()
	both := []string{"release/" + coverRelease1, "release-group/" + coverGroup1}
	drainCovers(t, ctx, svc)
	if _, asked := covers.spentAsking(); !slices.Equal(asked, both) {
		t.Fatalf("asked %v, want %v", asked, both)
	}
	covers.forget()

	clock.advance(coverMissTTL - time.Hour)
	if _, err := svc.Ingest.ReidentifyEntry(ctx, uc, id, ReviewOverrideDTO{Title: "Harbor Lights"}); err != nil {
		t.Fatal(err)
	}
	identify()
	drainCovers(t, ctx, svc)
	if _, asked := covers.spentAsking(); len(asked) != 0 {
		t.Errorf("a search again under a day on asked %v", asked)
	}
	clock.advance(2 * time.Hour)
	if _, err := svc.Ingest.ReidentifyEntry(ctx, uc, id, ReviewOverrideDTO{Title: "Harbor Lights"}); err != nil {
		t.Fatal(err)
	}
	identify()
	drainCovers(t, ctx, svc)
	if _, asked := covers.spentAsking(); !slices.Equal(asked, both) {
		t.Errorf("a search again a day on asked %v, want %v", asked, both)
	}
}

// A restart resumes from the store and the database alone: covers and
// misses fetched before it are not asked again.
func TestTheCoverWorkerResumesAfterARestartWithoutAskingAgain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first := &fakeReleaseCovers{front: map[string][]byte{coverRelease1: thumbnailPNG(t, 10)}}
	ctx, svc, _, stop := openServiceAt(t, dir, func(c *Config) { c.ReleaseCovers = first })
	base := time.Now().UnixNano()
	pendingCovers(t, ctx, svc, "rv-01COVER", "", base, coverCand(coverRelease1, coverGroup1))
	pendingCovers(t, ctx, svc, "rv-02NONE", "", base+1, coverCand(coverRelease2, backlogRelease(2)))
	drainCovers(t, ctx, svc)
	if _, asked := first.spentAsking(); len(asked) != 3 {
		t.Fatalf("asked %v before the restart, want the two releases and the bare one's group", asked)
	}
	stop()

	again := &fakeReleaseCovers{}
	ctx, svc, _, _ = openServiceAt(t, dir, func(c *Config) { c.ReleaseCovers = again })
	drainCovers(t, ctx, svc)
	if _, asked := again.spentAsking(); len(asked) != 0 {
		t.Errorf("after the restart the worker asked %v", asked)
	}
	s := svc.Ingest.candidateCovers
	if !s.state(mustKey(releaseCoverKey(coverRelease1))).stored ||
		!s.state(mustKey(releaseCoverKey(coverRelease2))).miss || !s.state(mustKey(groupCoverKey(backlogRelease(2)))).miss {
		t.Error("the restart lost a cover or a miss")
	}
}

// An approval of a candidate whose cover the worker fetched asks the
// archive nothing, and takes the stored cover as the release's.
func TestAnApprovalOfAFetchedCandidateAsksTheArchiveNothing(t *testing.T) {
	t.Parallel()
	release := thumbnailPNG(t, 30)
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: release}},
	})
	e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.it)
	drainCovers(t, f.ctx, f.svc)
	if _, asked := f.covers.spentAsking(); !slices.Equal(asked, []string{"release/" + approvedRelease}) {
		t.Fatalf("the worker asked %v", asked)
	}
	f.covers.forget()
	_, said, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, asked := f.covers.spentAsking(); len(asked) != 0 {
		t.Errorf("the approval asked the archive %v", asked)
	}
	if hasWarning(said.Warnings, "cover") {
		t.Errorf("warnings = %v, want none about the cover", said.Warnings)
	}
	if prov := f.front(t); prov == nil || prov.Provider != enrich.ProviderCoverArt ||
		prov.SourceURL != fakeArchive+"/release/"+approvedRelease+"/front-500" {
		t.Errorf("front = %+v, want the release's, attributed to the archive", prov)
	}
	if !bytes.Equal(filePicture(t, f.path), release) {
		t.Error("the file's picture is not the release's front")
	}
}

// A bulk approval of downloads whose covers the worker fetched covers
// every one of them from the store: an archive slow enough to spend the
// bulk bound on three asks is asked nothing.
func TestABulkApprovalOfFetchedDownloadsCoversThemAll(t *testing.T) {
	t.Parallel()
	const n = 6
	covers := &fakeReleaseCovers{front: map[string][]byte{}}
	var tracks []approvalTrack
	var cands []reviewCandidateDoc
	for i := range n {
		title := fmt.Sprintf("Fetched Cut %02d", i)
		tracks = append(tracks, approvalTrack{title: title, album: fmt.Sprintf("Fetched Album %02d", i), picture: thumbnailPNG(t, 200)})
		c := candidateOver(backlogRelease(100+i), backlogRelease(200+i), title)
		c.Title = fmt.Sprintf("The Fetched Release %02d", i)
		covers.front[c.MBID] = thumbnailPNG(t, uint8(30+i))
		cands = append(cands, c)
	}
	f := openApprovalTracksWith(t, covers, func(c *Config) {
		c.SourceProviders = []source.Provider{registeredSource{typ: model.SourceYouTube}}
	}, tracks...)
	var ids []string
	for i, it := range f.items {
		if err := f.svc.lib.SetAcquisition(f.ctx, it.PID, model.AcquisitionInput{
			SourceType: model.SourceYouTube, SourceURL: fmt.Sprintf("https://www.youtube.test/watch?v=fetched%02d", i),
		}, waxbin.AcquisitionEditOptions{Lock: model.LockOff}); err != nil {
			t.Fatal(err)
		}
		markThumbnail(t, f.ctx, f.svc, it.PID)
		if got := rankOf(f.ctx, f.svc, it.PID); got != artRankDownload {
			t.Fatalf("download %d ranks %d, want a download's thumbnail", i, got)
		}
		ids = append(ids, pendingMatch(t, f.ctx, f.svc, cands[i], f.item(t, i)).ID)
	}
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); len(asked) != n {
		t.Fatalf("the worker asked %v, want each release once", asked)
	}
	covers.forget()
	covers.delay = 3 * time.Second
	out := f.svc.Ingest.DecideReviewBulk(f.ctx, f.uc, ids, "approve")
	for i, o := range out {
		if !o.OK {
			t.Fatalf("entry %d: %s %s", i, o.Code, o.Error)
		}
		if hasWarning(o.Warnings, "cover") {
			t.Errorf("entry %d warnings = %v, want its stored cover taken", i, o.Warnings)
		}
		if prov := f.front(t, i); prov == nil || prov.Provider != enrich.ProviderCoverArt ||
			prov.SourceURL != fakeArchive+"/release/"+cands[i].MBID+"/front-500" {
			t.Errorf("entry %d front = %+v, want its release's", i, prov)
		}
	}
	if _, asked := covers.spentAsking(); len(asked) != 0 {
		t.Errorf("the bulk approval asked the archive %v", asked)
	}
}

// An approval made while the worker fetches a large backlog takes the
// archive's next slot ahead of it, for each cover it asks, and gets its
// cover inside one decision's bound. The approval starts just as the
// worker has taken a slot, so its first ask waits nearly a whole interval
// and two asks at the worker's pace would not fit.
func TestAnApprovalDuringABacklogGetsItsCoverInTime(t *testing.T) {
	t.Parallel()
	const interval = 2 * time.Second
	stub := newCoverStub(t)
	group := thumbnailPNG(t, 70)
	stub.set(groupPath(approvedGroup), coverReply{body: group})
	for i := range 100 {
		stub.set(releasePath(backlogRelease(i)), coverReply{body: thumbnailPNG(t, uint8(i))})
	}
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200), archive: stub.client(interval),
	})
	// Older than the backlog, so the worker would come to it last.
	e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.it)
	base := time.Now().UnixNano()
	for i := range 100 {
		pendingCovers(t, f.ctx, f.svc, fmt.Sprintf("rv-BACKLOG%03d", i), "", base+int64(i), coverCand(backlogRelease(i), ""))
	}

	wctx, cancel := context.WithCancel(f.ctx)
	worker := make(chan struct{})
	go func() {
		defer close(worker)
		for f.svc.Ingest.drainCandidateCovers(wctx) {
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-worker
	})
	stub.waitArrival(t, releasePath(backlogRelease(99)))
	stub.waitArrival(t, releasePath(backlogRelease(98)))

	_, said, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if hasWarning(said.Warnings, "cover") {
		t.Errorf("warnings = %v, want the cover fetched inside the bound; the archive saw %v", said.Warnings, stub.requests())
	}
	if prov := f.front(t); prov == nil || prov.SourceURL != f.svc.Ingest.releaseCovers.GroupFrontCoverURL(approvedGroup) {
		t.Errorf("front = %+v, want the group's from the archive", prov)
	}
	if n := stub.hitsOf(releasePath(approvedRelease)) + stub.hitsOf(groupPath(approvedGroup)); n != 2 {
		t.Errorf("the approval's covers were asked %d times, want once each", n)
	}
}

// A cover an approval fetched while the worker waited for the archive's
// next slot is not asked again: past its wait the worker finds it held.
func TestTheWorkerChecksTheStoreAfterItsWait(t *testing.T) {
	t.Parallel()
	const interval = time.Second
	stub := newCoverStub(t)
	stub.set(releasePath(coverRelease1), coverReply{body: thumbnailPNG(t, 10)})
	stub.set(releasePath(coverRelease2), coverReply{body: thumbnailPNG(t, 20)})
	archive := &enteredArchive{ReleaseCovers: stub.client(interval), entered: make(chan string, 16)}
	f := openCoverWorkFixture(t, archive)
	pendingCovers(t, f.ctx, f.svc, "rv-01WAITS", "", time.Now().UnixNano(),
		coverCand(coverRelease1, ""), coverCand(coverRelease2, ""))
	if !f.svc.Ingest.drainCandidateCovers(f.ctx) {
		t.Fatal("the worker did not fetch the first cover")
	}
	if got := <-archive.entered; got != "release/"+coverRelease1 {
		t.Fatalf("the worker asked for %s first", got)
	}

	step := make(chan bool)
	go func() { step <- f.svc.Ingest.drainCandidateCovers(f.ctx) }()
	if got := <-archive.entered; got != "release/"+coverRelease2 {
		t.Fatalf("the worker asked for %s second", got)
	}
	// The worker now waits for the slot after the first cover's. The
	// approval's urgent ask takes that slot.
	ctx, cancel := context.WithTimeout(f.ctx, decideCoverBudget)
	defer cancel()
	data, _, err := f.svc.Ingest.releaseCovers.FrontCover(ctx, coverRelease2)
	if err != nil || len(data) == 0 {
		t.Fatalf("the approval's ask: %d bytes, %v", len(data), err)
	}
	<-archive.entered
	if !<-step {
		t.Error("the worker's step did no work")
	}
	if n := stub.hitsOf(releasePath(coverRelease2)); n != 1 {
		t.Errorf("the cover was requested %d times, want once", n)
	}
	calls := archive.answered()
	if len(calls) != 3 || !errors.Is(calls[2].err, errCoverHeld) || calls[1].err != nil {
		t.Errorf("asks came to %+v, want the approval's answered and then the worker's refused as held", calls)
	}
	if !f.s.state(mustKey(releaseCoverKey(coverRelease2))).stored {
		t.Error("the approval's cover was not kept")
	}
}

// An approval asking for a cover the worker is requesting joins that
// request rather than asking again.
func TestAnApprovalJoinsAFetchUnderWay(t *testing.T) {
	t.Parallel()
	stub := newCoverStub(t)
	gate := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(open)
	cover := thumbnailPNG(t, 10)
	stub.set(releasePath(coverRelease1), coverReply{body: cover, gate: gate})
	f := openCoverWorkFixture(t, stub.client(time.Millisecond))
	f.svc.Ingest.coverArchive.joinHook = func(coverKey) { open() }
	pendingCovers(t, f.ctx, f.svc, "rv-01JOIN", "", time.Now().UnixNano(), coverCand(coverRelease1, ""))
	step := make(chan bool)
	go func() { step <- f.svc.Ingest.drainCandidateCovers(f.ctx) }()
	stub.waitArrival(t, releasePath(coverRelease1))

	ctx, cancel := context.WithTimeout(f.ctx, decideCoverBudget)
	defer cancel()
	data, mime, err := f.svc.Ingest.releaseCovers.FrontCover(ctx, coverRelease1)
	if err != nil || !bytes.Equal(data, cover) || mime != "image/png" {
		t.Fatalf("the approval's ask: %d bytes of %q, %v; want the worker's cover", len(data), mime, err)
	}
	if !<-step {
		t.Error("the worker's step did no work")
	}
	if n := stub.hitsOf(releasePath(coverRelease1)); n != 1 {
		t.Errorf("the cover was requested %d times, want once", n)
	}
}

// The worker returns on its context: idle, inside a request, or paused
// by a back-off.
func TestTheCoverWorkerStopsOnItsContext(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, reply coverReply, cands ...reviewCandidateDoc) {
		t.Helper()
		stub := newCoverStub(t)
		if reply.gate != nil {
			t.Cleanup(func() { close(reply.gate) })
		}
		stub.set(releasePath(coverRelease1), reply)
		f := openCoverWorkFixture(t, stub.client(time.Millisecond))
		if len(cands) > 0 {
			pendingCovers(t, f.ctx, f.svc, "rv-01STOPS", "", time.Now().UnixNano(), cands...)
		}
		ctx, cancel := context.WithCancel(f.ctx)
		done := make(chan error)
		go func() { done <- f.svc.Ingest.RunCandidateCovers(ctx) }()
		if len(cands) > 0 {
			stub.waitArrival(t, releasePath(coverRelease1))
		}
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("the worker ended with %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the worker did not return on its context")
		}
	}
	t.Run("idle", func(t *testing.T) {
		t.Parallel()
		run(t, coverReply{})
	})
	t.Run("requesting", func(t *testing.T) {
		t.Parallel()
		run(t, coverReply{body: thumbnailPNG(t, 10), gate: make(chan struct{})}, coverCand(coverRelease1, ""))
	})
	t.Run("backing off", func(t *testing.T) {
		t.Parallel()
		run(t, coverReply{status: http.StatusServiceUnavailable}, coverCand(coverRelease1, ""))
	})
}

// countListReads counts the worker's reads of the pending entries. The
// tests using it drive the worker on their own goroutine.
func countListReads(f coverWorkFixture) *int {
	n := new(int)
	f.svc.Ingest.coverWork.listHook = func() { *n++ }
	return n
}

// decideCovers marks entries decided, as a bulk decision leaves them.
func decideCovers(t *testing.T, f coverWorkFixture, status string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		e, err := f.svc.db.ReviewEntryByID(f.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		markDecided(&e, status, f.uc.ID)
		if err := f.svc.db.UpdateReviewEntry(f.ctx, e); err != nil {
			t.Fatal(err)
		}
	}
}

// At the cap nothing runs in the background, so no wake reads the pending
// entries: neither an identification's nor a person's, whose cover is
// still fetched as theirs. The hourly sweep still runs, and once decisions
// leave room background fetching resumes with the entry the
// identification named.
func TestAtTheCapAWakeReadsNoPendingEntries(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{
		coverRelease2: thumbnailPNG(t, 20), coverRelease3: thumbnailPNG(t, 30),
	}}
	f := openCoverWorkFixture(t, covers)
	reads := countListReads(f)
	base := time.Now().UnixNano()
	fillers := []string{backlogRelease(901), backlogRelease(902), backlogRelease(903)}
	var cands []reviewCandidateDoc
	for i, mbid := range fillers {
		cands = append(cands, coverCand(mbid, ""))
		putCoverOK(t, f.s, mustKey(releaseCoverKey(mbid)), thumbnailPNG(t, uint8(90+i)), coverBackground)
	}
	pendingCovers(t, f.ctx, f.svc, "rv-01FULL", "", base, cands...)
	f.s.mu.Lock()
	f.s.capBytes = f.s.used
	f.s.mu.Unlock()

	drainCovers(t, f.ctx, f.svc)
	named := coverCand(coverRelease2, "")
	pendingCovers(t, f.ctx, f.svc, "rv-02NAMED", "", base+1, named)
	f.clock.advance(coverRelistEvery)
	f.svc.Ingest.coversNamed("rv-02NAMED", []reviewCandidateDoc{named})
	drainCovers(t, f.ctx, f.svc)
	if *reads != 0 {
		t.Errorf("at the cap an identification's wake read the pending entries %d times", *reads)
	}

	pendingCovers(t, f.ctx, f.svc, "rv-03OPENED", "", base+2, coverCand(coverRelease3, ""))
	f.clock.advance(coverRelistEvery)
	if _, err := f.svc.Ingest.GetReviewEntry(f.ctx, f.uc, "rv-03OPENED"); err != nil {
		t.Fatal(err)
	}
	drainCovers(t, f.ctx, f.svc)
	if *reads != 0 {
		t.Errorf("at the cap a person's wake read the pending entries %d times", *reads)
	}
	if _, asked := covers.spentAsking(); !slices.Equal(asked, []string{"release/" + coverRelease3}) {
		t.Errorf("at the cap the archive was asked %v, want only the opened entry's cover", asked)
	}

	covers.forget()
	decideCovers(t, f, reviewApplied, "rv-01FULL")
	f.clock.advance(coverNamedTTL + time.Hour)
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); !slices.Equal(asked, []string{"release/" + coverRelease2}) {
		t.Errorf("once the sweep made room the worker asked %v, want the identified entry's cover", asked)
	}
	if *reads != 1 {
		t.Errorf("once the sweep made room the pending entries were read %d times, want once", *reads)
	}
}

// An identification hands the worker the entry it named, so an idle
// worker fetches that entry's covers without reading every pending entry
// again.
func TestAnIdentificationHandsTheWorkerItsEntry(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{
		coverRelease1: thumbnailPNG(t, 10), coverRelease2: thumbnailPNG(t, 20),
	}}
	f := openCoverWorkFixture(t, covers)
	reads := countListReads(f)
	base := time.Now().UnixNano()
	pendingCovers(t, f.ctx, f.svc, "rv-01IDLE", "", base, coverCand(coverRelease1, ""))
	drainCovers(t, f.ctx, f.svc)
	if *reads != 1 {
		t.Fatalf("the first pass read the pending entries %d times", *reads)
	}
	covers.forget()

	named := coverCand(coverRelease2, "")
	pendingCovers(t, f.ctx, f.svc, "rv-02NAMED", "", base+1, named)
	f.clock.advance(10 * time.Second)
	f.svc.Ingest.coversNamed("rv-02NAMED", []reviewCandidateDoc{named})
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); !slices.Equal(asked, []string{"release/" + coverRelease2}) {
		t.Errorf("the identification's wake asked %v, want the named entry's cover", asked)
	}
	if *reads != 1 {
		t.Errorf("the identification's wake read the pending entries again (%d reads)", *reads)
	}
	if n := markers(t, f.ctx, f.svc, f.uc.ID, eventReviewCovers, "rv-02NAMED"); n != 1 {
		t.Errorf("the named entry heard %d covers markers, want 1", n)
	}
}

// However often identifications wake the worker, it reads the pending
// entries at most once a minute, and each named entry's cover is still
// fetched on its own wake.
func TestTheWorkerReadsThePendingEntriesAtMostOnceAMinute(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{}}
	f := openCoverWorkFixture(t, covers)
	reads := countListReads(f)
	base := time.Now().UnixNano()
	for i := range 13 {
		if i > 0 {
			f.clock.advance(10 * time.Second)
		}
		id, mbid := fmt.Sprintf("rv-%02dBURST", i), backlogRelease(i)
		covers.front[mbid] = thumbnailPNG(t, uint8(i))
		cand := coverCand(mbid, "")
		pendingCovers(t, f.ctx, f.svc, id, "", base+int64(i), cand)
		f.svc.Ingest.coversNamed(id, []reviewCandidateDoc{cand})
		drainCovers(t, f.ctx, f.svc)
		if !f.s.state(mustKey(releaseCoverKey(mbid))).stored {
			t.Errorf("%s's cover was not fetched on its wake", id)
		}
	}
	if *reads != 3 {
		t.Errorf("two minutes of wakes ten seconds apart read the pending entries %d times, want 3", *reads)
	}
}

// Entries decided while a pass is under way, as a bulk skip or approve
// leaves them, cost no request and get no marker: the pass reads each
// entry back before it asks for it.
func TestAPassAsksNothingForEntriesDecidedSinceItsList(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{
		coverRelease1: thumbnailPNG(t, 10), coverRelease2: thumbnailPNG(t, 20), coverRelease3: thumbnailPNG(t, 30),
	}}
	f := openCoverWorkFixture(t, covers)
	base := time.Now().UnixNano()
	pendingCovers(t, f.ctx, f.svc, "rv-01SKIPPED", "", base, coverCand(coverRelease1, ""))
	pendingCovers(t, f.ctx, f.svc, "rv-02APPROVED", "", base+1, coverCand(coverRelease2, ""))
	pendingCovers(t, f.ctx, f.svc, "rv-03WAITS", "", base+2, coverCand(coverRelease3, ""))
	if !f.svc.Ingest.drainCandidateCovers(f.ctx) {
		t.Fatal("the worker did not fetch the newest entry's cover")
	}
	decideCovers(t, f, reviewSkipped, "rv-01SKIPPED")
	decideCovers(t, f, reviewApplied, "rv-02APPROVED")
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); !slices.Equal(asked, []string{"release/" + coverRelease3}) {
		t.Errorf("asked %v, want only the entry still waiting", asked)
	}
	for id, want := range map[string]int{"rv-01SKIPPED": 0, "rv-02APPROVED": 0, "rv-03WAITS": 1} {
		if n := markers(t, f.ctx, f.svc, f.uc.ID, eventReviewCovers, id); n != want {
			t.Errorf("%s heard %d covers markers, want %d", id, n, want)
		}
	}
}

// An entry a person opened while the cover it still lacked was being
// fetched for another entry hears its marker once that cover lands.
func TestAnEntryOpenedWhileItsCoverIsFetchedForAnotherGetsItsMarker(t *testing.T) {
	t.Parallel()
	stub := newCoverStub(t)
	gate := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(open)
	stub.set(releasePath(coverRelease2), coverReply{body: thumbnailPNG(t, 20), gate: gate})
	f := openCoverWorkFixture(t, stub.client(time.Millisecond))
	putCoverOK(t, f.s, mustKey(releaseCoverKey(coverRelease1)), thumbnailPNG(t, 10), coverBackground)
	base := time.Now().UnixNano()
	pendingCovers(t, f.ctx, f.svc, "rv-01OPENED", "", base, coverCand(coverRelease1, ""), coverCand(coverRelease2, ""))
	pendingCovers(t, f.ctx, f.svc, "rv-02FETCHES", "", base+1, coverCand(coverRelease2, ""))
	step := make(chan bool)
	go func() { step <- f.svc.Ingest.drainCandidateCovers(f.ctx) }()
	stub.waitArrival(t, releasePath(coverRelease2))

	detail, err := f.svc.Ingest.GetReviewEntry(f.ctx, f.uc, "rv-01OPENED")
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.CandidateArt) != 2 || detail.CandidateArt[1] != "" {
		t.Fatalf("candidate art = %q, want the second cover still missing as the person reads it", detail.CandidateArt)
	}
	open()
	if !<-step {
		t.Error("the worker's step did no work")
	}
	drainCovers(t, f.ctx, f.svc)
	for _, id := range []string{"rv-01OPENED", "rv-02FETCHES"} {
		if n := markers(t, f.ctx, f.svc, f.uc.ID, eventReviewCovers, id); n != 1 {
			t.Errorf("%s heard %d covers markers, want 1", id, n)
		}
	}
	if n := stub.hitsOf(releasePath(coverRelease2)); n != 1 {
		t.Errorf("the shared cover was requested %d times, want once", n)
	}
}

// An entry an identification named and a person then opened before the
// worker reached it, as a search again on the entry in view or a new
// inbox entry opened during a backlog, sits on both queues owed a marker
// and hears it once.
func TestAnEntryNamedThenOpenedHearsOneCoversMarker(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{coverRelease1: thumbnailPNG(t, 10)}}
	f := openCoverWorkFixture(t, covers)
	cand := coverCand(coverRelease1, "")
	pendingCovers(t, f.ctx, f.svc, "rv-01BOTH", "", time.Now().UnixNano(), cand)
	f.svc.Ingest.coversNamed("rv-01BOTH", []reviewCandidateDoc{cand})
	if _, err := f.svc.Ingest.GetReviewEntry(f.ctx, f.uc, "rv-01BOTH"); err != nil {
		t.Fatal(err)
	}
	drainCovers(t, f.ctx, f.svc)
	if n := markers(t, f.ctx, f.svc, f.uc.ID, eventReviewCovers, "rv-01BOTH"); n != 1 {
		t.Errorf("rv-01BOTH heard %d covers markers, want 1", n)
	}
}

// A later identification of an entry already marked, a search again that
// names a candidate whose cover is still to settle, owes it a new marker
// once that cover settles.
func TestALaterIdentificationOwesANewCoversMarker(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{
		coverRelease1: thumbnailPNG(t, 10), coverRelease2: thumbnailPNG(t, 20),
	}}
	f := openCoverWorkFixture(t, covers)
	first := coverCand(coverRelease1, "")
	pendingCovers(t, f.ctx, f.svc, "rv-01AGAIN", "", time.Now().UnixNano(), first)
	f.svc.Ingest.coversNamed("rv-01AGAIN", []reviewCandidateDoc{first})
	drainCovers(t, f.ctx, f.svc)
	if n := markers(t, f.ctx, f.svc, f.uc.ID, eventReviewCovers, "rv-01AGAIN"); n != 1 {
		t.Fatalf("rv-01AGAIN heard %d covers markers after its first identification, want 1", n)
	}

	again := []reviewCandidateDoc{first, coverCand(coverRelease2, "")}
	e, err := f.svc.db.ReviewEntryByID(f.ctx, "rv-01AGAIN")
	if err != nil {
		t.Fatal(err)
	}
	e.Payload = marshalJSON(reviewPayload{Candidates: again})
	if err := f.svc.db.UpdateReviewEntry(f.ctx, e); err != nil {
		t.Fatal(err)
	}
	f.svc.Ingest.coversNamed("rv-01AGAIN", again)
	drainCovers(t, f.ctx, f.svc)
	if n := markers(t, f.ctx, f.svc, f.uc.ID, eventReviewCovers, "rv-01AGAIN"); n != 2 {
		t.Errorf("rv-01AGAIN heard %d covers markers after its second identification, want 2", n)
	}
}

// An approval takes a stored miss as the archive's answer only while it
// is under a day old: past that it asks the archive again and keeps the
// cover it gets.
func TestAnApprovalAsksAgainPastADayOldMiss(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		age   time.Duration
		asked []string
	}{
		"a day old":   {coverMissTTL + time.Hour, []string{"release/" + approvedRelease}},
		"an hour old": {time.Hour, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			release := thumbnailPNG(t, 30)
			f := openApprovalFixture(t, approvalSetup{
				origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
				covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: release}},
			})
			clock := newCoverClock()
			s := f.svc.Ingest.candidateCovers
			s.now = clock.now
			rk := mustKey(releaseCoverKey(approvedRelease))
			for _, k := range []coverKey{rk, mustKey(groupCoverKey(approvedGroup))} {
				if err := s.putMiss(k); err != nil {
					t.Fatal(err)
				}
			}
			clock.advance(c.age)
			f.approve(t)
			if _, asked := f.covers.spentAsking(); !slices.Equal(asked, c.asked) {
				t.Errorf("the approval asked %v, want %v", asked, c.asked)
			}
			if c.asked == nil {
				return
			}
			if st := s.state(rk); !st.stored {
				t.Errorf("the release reads %+v, want the cover the archive answered kept", st)
			}
			if !bytes.Equal(filePicture(t, f.path), release) {
				t.Error("the file's picture is not the release's front")
			}
		})
	}
}

// panickingArchive is the archive client WaxDeck runs, which panics the
// first time its post-wait check lets a request go, once the archive has
// answered.
type panickingArchive struct {
	ReleaseCovers
	armed atomic.Bool
}

func (p *panickingArchive) FrontCover(ctx context.Context, mbid string) ([]byte, string, error) {
	data, mime, err := p.ReleaseCovers.FrontCover(ctx, mbid)
	if p.armed.CompareAndSwap(true, false) {
		panic("the archive client broke")
	}
	return data, mime, err
}

// A request that panics leaves no cover in flight: once supervise has the
// worker back, a later ask of that cover, the worker's or an approval's,
// asks the archive rather than waiting on the request for good.
func TestARequestThatPanicsLeavesNoCoverInFlight(t *testing.T) {
	t.Parallel()
	for _, later := range []string{"worker", "approval"} {
		t.Run(later, func(t *testing.T) {
			t.Parallel()
			stub := newCoverStub(t)
			cover := thumbnailPNG(t, 10)
			stub.set(releasePath(coverRelease1), coverReply{body: cover})
			archive := &panickingArchive{ReleaseCovers: stub.client(time.Millisecond)}
			archive.armed.Store(true)
			f := openCoverWorkFixture(t, archive)
			pendingCovers(t, f.ctx, f.svc, "rv-01PANICS", "", time.Now().UnixNano(), coverCand(coverRelease1, ""))
			func() {
				defer func() {
					if recover() == nil {
						t.Fatal("the worker's step did not panic")
					}
				}()
				f.svc.Ingest.drainCandidateCovers(f.ctx)
			}()

			ctx, cancel := context.WithTimeout(f.ctx, decideCoverBudget)
			defer cancel()
			switch later {
			case "worker":
				f.svc.Ingest.drainCandidateCovers(ctx)
				if !f.s.state(mustKey(releaseCoverKey(coverRelease1))).stored {
					t.Errorf("the worker's next ask did not fetch the cover (%v)", ctx.Err())
				}
			case "approval":
				data, _, err := f.svc.Ingest.releaseCovers.FrontCover(ctx, coverRelease1)
				if err != nil || !bytes.Equal(data, cover) {
					t.Errorf("the approval's ask: %d bytes, %v; want the cover", len(data), err)
				}
			}
			if n := stub.hitsOf(releasePath(coverRelease1)); n != 2 {
				t.Errorf("the cover was requested %d times, want twice: the request that panicked and the later ask", n)
			}
		})
	}
}

// An entry decided while the pass works its keys, as a person approves
// the entry in view, costs no further request and hears no marker: the
// pass reads the entry back before each ask.
func TestAnEntryDecidedPartWayThroughItsCoversCostsNothingMore(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{
		coverRelease1: thumbnailPNG(t, 10), coverRelease2: thumbnailPNG(t, 20), coverRelease3: thumbnailPNG(t, 30),
	}}
	f := openCoverWorkFixture(t, covers)
	pendingCovers(t, f.ctx, f.svc, "rv-01DECIDED", "", time.Now().UnixNano(),
		coverCand(coverRelease1, ""), coverCand(coverRelease2, ""), coverCand(coverRelease3, ""))
	if !f.svc.Ingest.drainCandidateCovers(f.ctx) {
		t.Fatal("the worker did not fetch the entry's first cover")
	}
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, "rv-01DECIDED", "skip", "", "", nil); err != nil {
		t.Fatal(err)
	}
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); !slices.Equal(asked, []string{"release/" + coverRelease1}) {
		t.Errorf("asked %v, want only the cover fetched before the decision", asked)
	}
	if n := markers(t, f.ctx, f.svc, f.uc.ID, eventReviewCovers, "rv-01DECIDED"); n != 0 {
		t.Errorf("the decided entry heard %d covers markers, want none", n)
	}
}

// An entry opened while the worker fetches its last missing cover hears
// one marker once that cover lands: the marker answers the sighting.
func TestAnEntryOpenedWhileItsLastCoverIsFetchedHearsOneMarker(t *testing.T) {
	t.Parallel()
	stub := newCoverStub(t)
	gate := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(open)
	stub.set(releasePath(coverRelease2), coverReply{body: thumbnailPNG(t, 20), gate: gate})
	f := openCoverWorkFixture(t, stub.client(time.Millisecond))
	putCoverOK(t, f.s, mustKey(releaseCoverKey(coverRelease1)), thumbnailPNG(t, 10), coverBackground)
	pendingCovers(t, f.ctx, f.svc, "rv-01LAST", "", time.Now().UnixNano(), coverCand(coverRelease1, ""), coverCand(coverRelease2, ""))
	step := make(chan bool)
	go func() { step <- f.svc.Ingest.drainCandidateCovers(f.ctx) }()
	stub.waitArrival(t, releasePath(coverRelease2))

	if _, err := f.svc.Ingest.GetReviewEntry(f.ctx, f.uc, "rv-01LAST"); err != nil {
		t.Fatal(err)
	}
	open()
	if !<-step {
		t.Error("the worker's step did no work")
	}
	drainCovers(t, f.ctx, f.svc)
	if n := markers(t, f.ctx, f.svc, f.uc.ID, eventReviewCovers, "rv-01LAST"); n != 1 {
		t.Errorf("rv-01LAST heard %d covers markers, want 1", n)
	}
	if n := stub.hitsOf(releasePath(coverRelease2)); n != 1 {
		t.Errorf("the last cover was requested %d times, want once", n)
	}
}

// A release the worker passes over, after three failures such as a darked
// item's 403 or for a picture no rendition comes from, counts as a miss
// for its candidate: the release group's front is fetched and shown.
func TestAPassedOverReleaseFallsBackToItsGroupsCover(t *testing.T) {
	t.Parallel()
	whole := coverImage(t, 200, 200, 5, true)
	for name, c := range map[string]struct {
		archive func(t *testing.T) (ReleaseCovers, func() int)
		asks    int
	}{
		"403": {func(t *testing.T) (ReleaseCovers, func() int) {
			stub := newCoverStub(t)
			stub.set(releasePath(coverRelease1), coverReply{status: http.StatusForbidden})
			stub.set(groupPath(coverGroup1), coverReply{body: thumbnailPNG(t, 40)})
			return stub.client(time.Millisecond), func() int { return stub.hitsOf(groupPath(coverGroup1)) }
		}, coverFailLimit},
		"unusable": {func(t *testing.T) (ReleaseCovers, func() int) {
			covers := &fakeReleaseCovers{
				front: map[string][]byte{coverRelease1: whole[:len(whole)/3]},
				group: map[string][]byte{coverGroup1: thumbnailPNG(t, 40)},
			}
			return covers, func() int {
				_, asked := covers.spentAsking()
				return len(slices.DeleteFunc(asked, func(a string) bool { return a != "release-group/"+coverGroup1 }))
			}
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			archive, groupAsks := c.archive(t)
			f := openCoverWorkFixture(t, archive)
			pendingCovers(t, f.ctx, f.svc, "rv-01DARK", "", time.Now().UnixNano(), coverCand(coverRelease1, coverGroup1))
			// A pass per round, each past the back-off the last left.
			for range c.asks + 1 {
				drainCovers(t, f.ctx, f.svc)
				drainCovers(t, f.ctx, f.svc)
				f.clock.advance(coverBackoffMax)
			}
			if n := groupAsks(); n != 1 {
				t.Errorf("the group was asked %d times, want once", n)
			}
			k, _, ok := f.s.candidateCover(coverRelease1, coverGroup1)
			if gk := mustKey(groupCoverKey(coverGroup1)); !ok || k != gk {
				t.Errorf("the candidate shows %s (%v), want its group's front", k.stem(), ok)
			}
			if n := markers(t, f.ctx, f.svc, f.uc.ID, eventReviewCovers, "rv-01DARK"); n != 1 {
				t.Errorf("rv-01DARK heard %d covers markers, want 1", n)
			}
		})
	}
}
