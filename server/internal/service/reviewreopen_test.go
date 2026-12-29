package service

import (
	"context"
	"slices"
	"testing"

	"github.com/colespringer/waxdeck/server/internal/match"
)

// searchedArtist is the artist a person types to search again, which
// cutSearch answers with its own release.
const searchedArtist = "Searched Band"

// cutSearch answers every search with rel, or searched where the query
// names searchedArtist, and runs during inside the first search of a run
// once, as a person's click landing while the engine works.
type cutSearch struct {
	rel, searched *match.Release
	during        func()
	asked         []string
}

func (s *cutSearch) answer(args ...string) *match.Release {
	s.asked = append(s.asked, args...)
	if f := s.during; f != nil {
		s.during = nil
		f()
	}
	if slices.Contains(args, searchedArtist) {
		return s.searched
	}
	return s.rel
}

func (s *cutSearch) ReleaseByMBID(_ context.Context, mbid string) (*match.Release, error) {
	for _, r := range []*match.Release{s.rel, s.searched} {
		if r.MBID == mbid {
			return r, nil
		}
	}
	return nil, nil
}

func (s *cutSearch) ReleasesByGroup(context.Context, string) ([]*match.Release, error) {
	return nil, nil
}

func (s *cutSearch) LookupFingerprint(context.Context, match.Fingerprint) ([]match.FingerprintHit, error) {
	return nil, nil
}

func (s *cutSearch) SearchReleases(_ context.Context, artist, album string, _ int) ([]*match.Release, error) {
	return []*match.Release{s.answer(artist, album)}, nil
}

func (s *cutSearch) SearchRecordings(_ context.Context, artist, title, _, _ string) (match.RecordingSearch, error) {
	return match.RecordingSearch{Releases: []*match.Release{s.answer(artist, title)}}, nil
}

// newCutSearch is a cutSearch over one-track releases of "Cut Short".
func newCutSearch() *cutSearch {
	rel := func(mbid, group string) *match.Release {
		return &match.Release{MBID: mbid, ReleaseGroupMBID: group, Title: "Unit Album",
			Artist: "Unit Band", Year: 2015, Media: 1, Tracks: []match.ReleaseTrack{{
				RecordingMBID: "00000000-0000-4000-8000-0000000000d1", Title: "Cut Short", Position: 1, DurationSec: 2,
			}}}
	}
	return &cutSearch{rel: rel("rel-cut", "rg-cut"), searched: rel("rel-searched", "rg-searched")}
}

// reopenFixture opens a music upload entry identified through src.
func reopenFixture(t *testing.T, src *cutSearch) (context.Context, *Library, *UserCtx, string) {
	t.Helper()
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) { cfg.MatchSource = src })
	id := pendingUnit(t, ctx, svc, uc, unitTrack(t, t.TempDir(), "cut", "Cut Short", "1"))
	return ctx, svc, uc, id
}

// candidateMBIDs is the stored entry's candidates by release id.
func candidateMBIDs(t *testing.T, ctx context.Context, svc *Library, id string) []string {
	t.Helper()
	_, p := decidedEntry(t, ctx, svc, id)
	var out []string
	for _, c := range p.Candidates {
		out = append(out, c.MBID)
	}
	return out
}

// reopenQueued reopens a skipped entry and checks it comes back pending
// and identifying with one job queued.
func reopenQueued(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) {
	t.Helper()
	if status, _ := decidedEntry(t, ctx, svc, id); status != reviewSkipped {
		t.Fatalf("entry = %s, want it skipped", status)
	}
	got, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got.Status != reviewPending || !got.Identifying {
		t.Errorf("reopened = %s, identifying %v; want pending and identifying", got.Status, got.Identifying)
	}
	if n := queuedMatches(t, ctx, svc); n != 1 {
		t.Errorf("identify jobs after the reopen = %d, want one", n)
	}
}

// A search again skipped while it runs runs once the entry is reopened:
// the entry comes back identifying, and the candidates it then shows are
// the typed search's, not the ones from before it.
func TestAReopenRunsTheSearchASkipCutShort(t *testing.T) {
	t.Parallel()
	src := newCutSearch()
	ctx, svc, uc, id := reopenFixture(t, src)
	drainIdentify(t, ctx, svc)
	if got := candidateMBIDs(t, ctx, svc, id); !slices.Contains(got, "rel-cut") {
		t.Fatalf("first candidates = %v, want rel-cut", got)
	}
	if _, err := svc.Ingest.ReidentifyEntry(ctx, uc, id, ReviewOverrideDTO{Artist: searchedArtist, Title: "Cut Short"}); err != nil {
		t.Fatal(err)
	}
	src.during = func() {
		if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "skip", "", "", nil); err != nil {
			t.Errorf("skip while searching: %v", err)
		}
	}
	drainIdentify(t, ctx, svc)
	if n := queuedMatches(t, ctx, svc); n != 0 {
		t.Fatalf("identify jobs after the skip = %d, want none", n)
	}

	reopenQueued(t, ctx, svc, uc, id)
	src.asked = nil
	drainIdentify(t, ctx, svc)
	if !slices.Contains(src.asked, searchedArtist) {
		t.Errorf("searched %q after the reopen, want the typed search", src.asked)
	}
	row, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateMBIDs(t, ctx, svc, id); row.Identifying || !slices.Contains(got, "rel-searched") {
		t.Errorf("after the run: identifying %v, candidates %v; want rel-searched found and done", row.Identifying, got)
	}
	if n := queuedMatches(t, ctx, svc); n != 0 {
		t.Errorf("identify jobs left = %d, want none", n)
	}
}

// An entry skipped by a bulk skip during its first identification gets
// its candidates once reopened.
func TestAReopenIdentifiesAnEntrySkippedBeforeItsFirstRunEnded(t *testing.T) {
	t.Parallel()
	src := newCutSearch()
	ctx, svc, uc, id := reopenFixture(t, src)
	src.during = func() {
		for _, o := range svc.Ingest.DecideReviewBulk(ctx, uc, []string{id}, "skip") {
			if !o.OK {
				t.Errorf("bulk skip while identifying: %s", o.Error)
			}
		}
	}
	drainIdentify(t, ctx, svc)
	if got := candidateMBIDs(t, ctx, svc, id); len(got) != 0 {
		t.Fatalf("candidates after the cut run = %v, want none", got)
	}

	reopenQueued(t, ctx, svc, uc, id)
	drainIdentify(t, ctx, svc)
	if got := candidateMBIDs(t, ctx, svc, id); !slices.Contains(got, "rel-cut") {
		t.Errorf("candidates after the reopen = %v, want rel-cut", got)
	}
}

// An entry skipped and reopened while its run still works keeps that
// run's result: it is the search the entry asks for, and no job is left.
func TestASkipUndoneWhileTheSearchRunsKeepsItsResult(t *testing.T) {
	t.Parallel()
	src := newCutSearch()
	ctx, svc, uc, id := reopenFixture(t, src)
	src.during = func() {
		if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "skip", "", "", nil); err != nil {
			t.Errorf("skip while identifying: %v", err)
		}
		if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); err != nil {
			t.Errorf("undo while identifying: %v", err)
		}
	}
	drainIdentify(t, ctx, svc)
	row, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateMBIDs(t, ctx, svc, id); row.Status != reviewPending || row.Identifying || !slices.Contains(got, "rel-cut") {
		t.Errorf("entry = %s, identifying %v, candidates %v; want pending with rel-cut", row.Status, row.Identifying, got)
	}
	if n := queuedMatches(t, ctx, svc); n != 0 {
		t.Errorf("identify jobs left = %d, want none", n)
	}
}

// An entry skipped while nothing searched reopens as it was: nothing is
// queued and it keeps its candidates.
func TestAReopenAfterAQuietSkipSearchesNothing(t *testing.T) {
	t.Parallel()
	src := newCutSearch()
	ctx, svc, uc, id := reopenFixture(t, src)
	drainIdentify(t, ctx, svc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "skip", "", "", nil); err != nil {
		t.Fatal(err)
	}
	got, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != reviewPending || got.Identifying {
		t.Errorf("reopened = %s, identifying %v; want pending, not identifying", got.Status, got.Identifying)
	}
	if n := queuedMatches(t, ctx, svc); n != 0 {
		t.Errorf("identify jobs = %d, want none", n)
	}
	if c := candidateMBIDs(t, ctx, svc, id); !slices.Contains(c, "rel-cut") {
		t.Errorf("candidates = %v, want rel-cut kept", c)
	}
}
