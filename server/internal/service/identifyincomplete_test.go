package service

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/testfpcalc"
)

// errShed is MusicBrainz refusing a request while it sheds load.
var errShed = errors.New("providers: musicbrainz.org: throttled")

// sheddingSource answers an album's lookups the way a loaded MusicBrainz
// does, some refused: the tagged release lookup (refuseTagged) and the
// release-group browse a fingerprint names (refuseBrowse). The release
// search answers another edition of the same tracklist.
type sheddingSource struct {
	tagged, other              *match.Release
	refuseTagged, refuseBrowse bool
	browsed                    int
}

func (s *sheddingSource) ReleaseByMBID(_ context.Context, mbid string) (*match.Release, error) {
	if mbid != s.tagged.MBID {
		return nil, nil
	}
	if s.refuseTagged {
		return nil, errShed
	}
	return s.tagged, nil
}

func (s *sheddingSource) ReleasesByGroup(_ context.Context, rg string) ([]*match.Release, error) {
	s.browsed++
	if s.refuseBrowse {
		return nil, errShed
	}
	if rg == s.tagged.ReleaseGroupMBID {
		return []*match.Release{s.tagged}, nil
	}
	return nil, nil
}

func (s *sheddingSource) LookupFingerprint(context.Context, match.Fingerprint) ([]match.FingerprintHit, error) {
	return []match.FingerprintHit{{RecordingMBID: "00000000-0000-4000-8000-0000000000e1",
		ReleaseGroupMBIDs: []string{s.tagged.ReleaseGroupMBID}, Score: 1}}, nil
}

func (s *sheddingSource) SearchReleases(context.Context, string, string, int) ([]*match.Release, error) {
	return []*match.Release{s.other}, nil
}

func (s *sheddingSource) SearchRecordings(context.Context, string, string, string, string) (match.RecordingSearch, error) {
	return match.RecordingSearch{Releases: []*match.Release{s.other}}, nil
}

// newSheddingSource is a sheddingSource over two editions of "Tide Album".
func newSheddingSource() *sheddingSource {
	edition := func(mbid, group string) *match.Release {
		return &match.Release{MBID: mbid, ReleaseGroupMBID: group, Title: "Tide Album", Artist: "Unit Band",
			Year: 2015, Media: 1, Tracks: []match.ReleaseTrack{
				{RecordingMBID: "00000000-0000-4000-8000-0000000000e1", Title: "Tide One", Position: 1, DurationSec: 2},
				{RecordingMBID: "00000000-0000-4000-8000-0000000000e2", Title: "Tide Two", Position: 2, DurationSec: 2},
			}}
	}
	return &sheddingSource{tagged: edition("rel-tagged", "rg-tagged"), other: edition("rel-other-edition", "rg-other")}
}

// sendTideAlbum uploads "Tide Album" as one album that asks to be
// identified and to take its best match, tagged with releaseID when set,
// and answers its entry.
func sendTideAlbum(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, releaseID string) string {
	t.Helper()
	dir := t.TempDir()
	var paths []string
	for i, title := range []string{"Tide One", "Tide Two"} {
		tags := map[string]string{"TITLE": title, "ARTIST": "Unit Band", "ALBUMARTIST": "Unit Band",
			"ALBUM": "Tide Album", "TRACKNUMBER": strconv.Itoa(i + 1), "DATE": "2015"}
		if releaseID != "" {
			tags["MUSICBRAINZ_ALBUMID"] = releaseID
		}
		got, err := fixtures.Generate(dir, fixtures.Spec{
			Name: "tide" + strconv.Itoa(i+1), Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: tags,
		})
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, got[0])
	}
	yes := true
	b, err := svc.Ingest.CreateUploadBatch(ctx, uc, UploadBatchCreateParams{Grouping: groupingAlbum, MediaType: "music",
		Identify: &yes, AcceptBest: &yes})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		uploadPathIn(t, ctx, svc, uc, p, "music", true, b.ID, "")
	}
	done, err := svc.Ingest.CompleteUploadBatch(ctx, uc, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(done.ReviewEntryIDs) != 1 {
		t.Fatalf("the album opened %d entries, want one", len(done.ReviewEntryIDs))
	}
	return done.ReviewEntryIDs[0]
}

// drainDue makes the entry's identify job due now and runs it once.
func drainDue(t *testing.T, ctx context.Context, svc *Library, id string) {
	t.Helper()
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE match_queue SET next_at_ns = 0 WHERE entry_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if !svc.Ingest.DrainMatchQueue(ctx) {
		t.Fatal("no identify job ran")
	}
}

// wantRetrying checks that an attempt a refused lookup left incomplete
// failed: the entry waits to retry with nothing stored or applied.
func wantRetrying(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string, attempt int) {
	t.Helper()
	if n, ok := identifyJob(t, ctx, svc, id); !ok || n != attempt {
		t.Fatalf("after attempt %d the job holds %d attempts (queued %v)", attempt, n, ok)
	}
	detail := identifyStateOf(t, ctx, svc, uc, id)
	if !detail.Identifying || detail.IdentifyState != "retrying" {
		t.Fatalf("attempt %d: identifying %v, state %q; want it retrying", attempt, detail.Identifying, detail.IdentifyState)
	}
	status, p := decidedEntry(t, ctx, svc, id)
	if status != reviewPending || len(p.Candidates) != 0 {
		t.Fatalf("attempt %d: entry %s with candidates %v, want it pending with none stored", attempt, status, candidateMBIDs(t, ctx, svc, id))
	}
}

// wantStoredForReview checks the last attempt of an incomplete gather: the
// candidates found are stored for a person, nothing applied, and accept-best
// withheld.
func wantStoredForReview(t *testing.T, ctx context.Context, svc *Library, id string) {
	t.Helper()
	if _, ok := identifyJob(t, ctx, svc, id); ok {
		t.Fatal("the job is still queued after its last attempt")
	}
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	status, p := decidedEntry(t, ctx, svc, id)
	if status != reviewPending || e.AppliedMBID != "" || e.Identifying {
		t.Fatalf("entry %s, applied %q, identifying %v; want it pending for a person", status, e.AppliedMBID, e.Identifying)
	}
	if got := candidateMBIDs(t, ctx, svc, id); !slices.Equal(got, []string{"rel-other-edition"}) {
		t.Fatalf("candidates %v, want the edition the search found", got)
	}
	if p.AcceptBestWithheld != match.BestAmbiguous.String() || e.IdentifyFailure != "" {
		t.Fatalf("accept-best withheld %q, failure %q; want ambiguous and no failure", p.AcceptBestWithheld, e.IdentifyFailure)
	}
}

// An album Picard tagged with its release id, whose lookup MusicBrainz
// refuses while the release search answers another edition of the same
// tracklist, is neither applied nor settled: each attempt fails and waits
// to retry, and the last stores what was found for a person.
func TestARefusedTaggedLookupRetriesThenWaitsForAPerson(t *testing.T) {
	t.Parallel()
	src := newSheddingSource()
	src.refuseTagged = true
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) { cfg.MatchSource = src })
	id := sendTideAlbum(t, ctx, svc, uc, "rel-tagged")
	for attempt := 1; attempt < maxIdentifyAttempts; attempt++ {
		drainDue(t, ctx, svc, id)
		wantRetrying(t, ctx, svc, uc, id, attempt)
	}
	drainDue(t, ctx, svc, id)
	wantStoredForReview(t, ctx, svc, id)
}

// A refusal on one attempt costs that attempt only: the next, answered in
// full, applies the tagged release as a complete gather does at once.
func TestARefusedTaggedLookupAnsweredOnRetryApplies(t *testing.T) {
	t.Parallel()
	src := newSheddingSource()
	src.refuseTagged = true
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) { cfg.MatchSource = src })
	id := sendTideAlbum(t, ctx, svc, uc, "rel-tagged")
	drainDue(t, ctx, svc, id)
	wantRetrying(t, ctx, svc, uc, id, 1)
	src.refuseTagged = false
	drainDue(t, ctx, svc, id)
	wantApplied(t, ctx, svc, id, "rel-tagged")
}

// A complete gather decides on its first attempt as before.
func TestACompleteGatherAppliesAtOnce(t *testing.T) {
	t.Parallel()
	src := newSheddingSource()
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) { cfg.MatchSource = src })
	id := sendTideAlbum(t, ctx, svc, uc, "rel-tagged")
	drainDue(t, ctx, svc, id)
	wantApplied(t, ctx, svc, id, "rel-tagged")
}

// A fresh rip whose fingerprints name a release group whose browse is
// refused is not settled by the edition the release search found.
func TestARefusedGroupBrowseAfterAFingerprintHitRetries(t *testing.T) {
	t.Parallel()
	src := newSheddingSource()
	src.refuseBrowse = true
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) { cfg.MatchSource = src })
	svc.Ingest.fpcalcPath = testfpcalc.Write(t, testfpcalc.Raw(2, 16), "", 0)
	id := sendTideAlbum(t, ctx, svc, uc, "")
	for attempt := 1; attempt < maxIdentifyAttempts; attempt++ {
		drainDue(t, ctx, svc, id)
		wantRetrying(t, ctx, svc, uc, id, attempt)
	}
	if src.browsed == 0 {
		t.Fatal("no release group was browsed")
	}
	drainDue(t, ctx, svc, id)
	wantStoredForReview(t, ctx, svc, id)
}

// wantApplied checks the matcher applied mbid itself.
func wantApplied(t *testing.T, ctx context.Context, svc *Library, id, mbid string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		e, err := svc.db.ReviewEntryByID(ctx, id)
		if err == nil && e.Status == reviewAutoApplied && e.AppliedMBID == mbid {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("entry %s applied %q, want it auto-applied %s", e.Status, e.AppliedMBID, mbid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, ok := identifyJob(t, ctx, svc, id); ok {
		t.Fatal("the job is still queued after it applied")
	}
}
