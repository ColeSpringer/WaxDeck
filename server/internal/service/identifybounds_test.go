package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/testfpcalc"
)

// lookupSource answers every search through search, and every other
// lookup with nothing.
type lookupSource struct{ search func(context.Context) error }

func (lookupSource) ReleaseByMBID(context.Context, string) (*match.Release, error) { return nil, nil }

func (lookupSource) ReleasesByGroup(context.Context, string) ([]*match.Release, error) {
	return nil, nil
}

func (lookupSource) LookupFingerprint(context.Context, match.Fingerprint) ([]match.FingerprintHit, error) {
	return nil, nil
}

func (s lookupSource) SearchReleases(ctx context.Context, _, _ string, _ int) ([]*match.Release, error) {
	return nil, s.search(ctx)
}

func (s lookupSource) SearchRecordings(ctx context.Context, _, _, _, _ string) (match.RecordingSearch, error) {
	return match.RecordingSearch{}, s.search(ctx)
}

// openDownloaded opens one downloaded track's entry as an acquisition
// does, queued to identify by a recording search.
func openDownloaded(t *testing.T, ctx context.Context, svc *Library, uploader string) string {
	t.Helper()
	id, err := svc.Ingest.openReviewEntry(ctx, wdb.ReviewEntry{
		Kind: reviewKindImport, MediaType: "music", Origin: reviewOriginAcquire,
		UploadedBy: uploader, Title: "Seven", Artist: "Channel",
	}, reviewPayload{Tracks: []reviewTrackDoc{{
		Path: "seven.opus", Title: "Playlist - Seven", DurationMS: 180_000,
		Tags: map[string]string{"TITLE": "Playlist - Seven", "ARTIST": "Channel"},
	}}}, true)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// identifyJob reads the entry's identify job, ok false when it has none.
func identifyJob(t *testing.T, ctx context.Context, svc *Library, entryID string) (attempts int, ok bool) {
	t.Helper()
	err := svc.db.Reader().QueryRowContext(ctx, `SELECT attempts FROM match_queue WHERE entry_id = ?`, entryID).Scan(&attempts)
	if err != nil {
		return 0, false
	}
	return attempts, true
}

// identifyStateOf is the entry's identify state as its detail and the
// queue listing read it, failing when the two disagree.
func identifyStateOf(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) ReviewDetailDTO {
	t.Helper()
	detail, err := svc.Ingest.GetReviewEntry(ctx, uc, id)
	if err != nil {
		t.Fatal(err)
	}
	page, _, err := svc.Ingest.ListReviewQueue(ctx, uc, "", "", 50)
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, e := range page {
		if e.ID == id {
			listed = true
			if e.IdentifyState != detail.IdentifyState || e.IdentifyFailure != detail.IdentifyFailure {
				t.Fatalf("listed as %q/%q, detail reads %q/%q", e.IdentifyState, e.IdentifyFailure,
					detail.IdentifyState, detail.IdentifyFailure)
			}
		}
	}
	if !listed {
		t.Fatal("the entry is not listed")
	}
	return detail
}

// drainBounded runs one identify job, failing when it outlasts the
// test's patience.
func drainBounded(t *testing.T, ctx context.Context, svc *Library) {
	t.Helper()
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Ingest.DrainMatchQueue(runCtx)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		stop()
		<-done
		t.Fatal("the identify job ran past its deadline")
	}
}

// A job whose lookup panics never reports back, yet each lease charges
// it, so the fifth ends it: the entry stops identifying and says why.
func TestAPanickingIdentifyJobEndsExhausted(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.MatchSource = lookupSource{search: func(context.Context) error { panic("lookup broke") }}
	})
	id := openDownloaded(t, ctx, svc, admin.ID)
	for attempt := 1; attempt <= 5; attempt++ {
		panicked := false
		func() {
			// The worker's supervisor recovers the panic.
			defer func() { panicked = recover() != nil }()
			svc.Ingest.DrainMatchQueue(ctx)
		}()
		if !panicked {
			t.Fatalf("attempt %d ended without the lookup's panic", attempt)
		}
		if n, ok := identifyJob(t, ctx, svc, id); !ok || n != attempt {
			t.Fatalf("after attempt %d the job holds %d attempts (queued %v), want %d", attempt, n, ok, attempt)
		}
		// The lease lapses as it would once the panic left it.
		if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE match_queue SET lease_until_ns = 0 WHERE entry_id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	svc.Ingest.DrainMatchQueue(ctx)
	if _, ok := identifyJob(t, ctx, svc, id); ok {
		t.Fatal("the exhausted job is still queued")
	}
	detail := identifyStateOf(t, ctx, svc, admin, id)
	if detail.Identifying || detail.IdentifyState != "" || detail.IdentifyFailure != wdb.IdentifyExhausted || len(detail.Candidates) != 0 {
		t.Fatalf("entry identifying %v, state %q, failure %q, %d candidates; want it done, exhausted, with none",
			detail.Identifying, detail.IdentifyState, detail.IdentifyFailure, len(detail.Candidates))
	}
}

// A lookup that never answers is cut at the job's deadline: the attempt
// counts and the entry waits out its retry, which its screens hear of.
func TestAnIdentifyJobPastItsDeadlineRetries(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.MatchSource = lookupSource{search: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}}
	})
	svc.Ingest.identifyJobBound = 50 * time.Millisecond
	id := openDownloaded(t, ctx, svc, admin.ID)
	tail := eventTail(t, ctx, svc, admin)
	drainBounded(t, ctx, svc)
	if n, ok := identifyJob(t, ctx, svc, id); !ok || n != 1 {
		t.Fatalf("the job holds %d attempts (queued %v), want 1", n, ok)
	}
	detail := identifyStateOf(t, ctx, svc, admin, id)
	if !detail.Identifying || detail.IdentifyState != "retrying" || detail.IdentifyFailure != "" {
		t.Fatalf("entry identifying %v, state %q, failure %q; want it retrying", detail.Identifying, detail.IdentifyState, detail.IdentifyFailure)
	}
	markers := 0
	for _, e := range eventsAfter(t, ctx, svc, admin, tail) {
		if e.Kind == eventReview && e.ItemPID == id {
			markers++
		}
	}
	if markers != 2 {
		t.Errorf("%d review markers went, want one as the job ran and one as it waited to retry", markers)
	}
}

// An entry waiting its turn reads queued, and running while its job
// holds the lease.
func TestAnIdentifyingEntryReadsQueuedThenRunning(t *testing.T) {
	t.Parallel()
	reached, release := make(chan struct{}, 1), make(chan struct{})
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.MatchSource = lookupSource{search: func(ctx context.Context) error {
			select {
			case reached <- struct{}{}:
			default:
			}
			<-release
			return errors.New("refused")
		}}
	})
	id := openDownloaded(t, ctx, svc, admin.ID)
	if got := identifyStateOf(t, ctx, svc, admin, id).IdentifyState; got != "queued" {
		t.Fatalf("before its lease the entry reads %q, want queued", got)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Ingest.DrainMatchQueue(ctx)
	}()
	<-reached
	got := identifyStateOf(t, ctx, svc, admin, id).IdentifyState
	close(release)
	<-done
	if got != "running" {
		t.Fatalf("during its lease the entry reads %q, want running", got)
	}
}

// A job's lease and its failure reach the screens of an entry somebody
// sent in or asked to rematch; a scan's entry, which nobody waits on,
// stays quiet until it ends.
func TestOnlyASentEntrysJobMarksItsReview(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.MatchSource = lookupSource{search: func(context.Context) error { return errors.New("refused") }}
	})
	markers := func(id string, after int64) int {
		t.Helper()
		n := 0
		for _, e := range eventsAfter(t, ctx, svc, admin, after) {
			if e.Kind == eventReview && e.ItemPID == id {
				n++
			}
		}
		return n
	}
	scan, err := svc.Ingest.openReviewEntry(ctx, wdb.ReviewEntry{
		Kind: reviewKindMatch, MediaType: "music", Origin: reviewOriginScan, Title: "Seven", Artist: "Channel",
	}, reviewPayload{Tracks: []reviewTrackDoc{{
		Path: "seven.opus", Title: "Seven", DurationMS: 180_000,
		Tags: map[string]string{"TITLE": "Seven", "ARTIST": "Channel"},
	}}}, true)
	if err != nil {
		t.Fatal(err)
	}
	tail := eventTail(t, ctx, svc, admin)
	drainBounded(t, ctx, svc)
	if n, ok := identifyJob(t, ctx, svc, scan); !ok || n != 1 {
		t.Fatalf("the scan entry's job holds %d attempts (queued %v), want its failed attempt", n, ok)
	}
	if n := markers(scan, tail); n != 0 {
		t.Errorf("the scan entry's lease and failure sent %d review markers, want none", n)
	}
	sent := openDownloaded(t, ctx, svc, admin.ID)
	tail = eventTail(t, ctx, svc, admin)
	drainBounded(t, ctx, svc)
	if n := markers(sent, tail); n != 2 {
		t.Errorf("the downloaded entry's lease and failure sent %d review markers, want 2", n)
	}
	rematch, err := svc.Ingest.openReviewEntry(ctx, wdb.ReviewEntry{
		Kind: reviewKindMatch, MediaType: "music", Origin: reviewOriginRematch, Title: "Seven", Artist: "Channel",
	}, reviewPayload{Tracks: []reviewTrackDoc{{
		Path: "seven.opus", Title: "Seven", DurationMS: 180_000,
		Tags: map[string]string{"TITLE": "Seven", "ARTIST": "Channel"},
	}}}, true)
	if err != nil {
		t.Fatal(err)
	}
	tail = eventTail(t, ctx, svc, admin)
	drainBounded(t, ctx, svc)
	if n := markers(rematch, tail); n != 2 {
		t.Errorf("the rematch entry's lease and failure sent %d review markers, want 2", n)
	}
}

// A search typed while the job's last attempt runs is due at once when
// that attempt fails: the old run's failure holds back nothing the new
// search queued, and the screen hears the job left running.
func TestANewSearchDuringAFailingRunIsDueAtOnce(t *testing.T) {
	t.Parallel()
	reached, release := make(chan struct{}, 1), make(chan struct{})
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.MatchSource = lookupSource{search: func(context.Context) error {
			select {
			case reached <- struct{}{}:
			default:
			}
			<-release
			return errors.New("refused")
		}}
	})
	id := openDownloaded(t, ctx, svc, admin.ID)
	// The run below is the job's fifth attempt.
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE match_queue SET attempts = 4 WHERE entry_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Ingest.DrainMatchQueue(ctx)
	}()
	<-reached
	if _, err := svc.Ingest.ReidentifyEntry(ctx, admin, id, ReviewOverrideDTO{Artist: "Band", Title: "Seven"}); err != nil {
		close(release)
		<-done
		t.Fatal(err)
	}
	tail := eventTail(t, ctx, svc, admin)
	close(release)
	<-done
	if n, ok := identifyJob(t, ctx, svc, id); !ok || n != 0 {
		t.Fatalf("the new search's job holds %d attempts (queued %v), want the re-queue's 0", n, ok)
	}
	detail := identifyStateOf(t, ctx, svc, admin, id)
	if !detail.Identifying || detail.IdentifyState != "queued" || detail.IdentifyFailure != "" {
		t.Fatalf("entry identifying %v, state %q, failure %q; want the new search queued", detail.Identifying, detail.IdentifyState, detail.IdentifyFailure)
	}
	markers := 0
	for _, e := range eventsAfter(t, ctx, svc, admin, tail) {
		if e.Kind == eventReview && e.ItemPID == id {
			markers++
		}
	}
	if markers != 1 {
		t.Errorf("%d review markers went as the old run ended, want 1", markers)
	}
}

// A run a restart cut holds its lease; the worker's start releases it,
// so the entry reads queued again and its job goes on the first tick.
func TestReleaseMatchLeasesShowsACutRunQueued(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.MatchSource = lookupSource{search: func(context.Context) error { return nil }}
	})
	id := openDownloaded(t, ctx, svc, admin.ID)
	if _, err := svc.db.LeaseMatch(ctx, time.Now().UnixNano(), int64(identifyLease), maxIdentifyAttempts, wdb.MatchBackground); err != nil {
		t.Fatal(err)
	}
	if got := identifyStateOf(t, ctx, svc, admin, id).IdentifyState; got != "running" {
		t.Fatalf("the cut run's entry reads %q, want running before the release", got)
	}
	svc.Ingest.ReleaseMatchLeases(ctx)
	if got := identifyStateOf(t, ctx, svc, admin, id).IdentifyState; got != "queued" {
		t.Fatalf("after the release the entry reads %q, want queued", got)
	}
	if n, ok := identifyJob(t, ctx, svc, id); !ok || n != 1 {
		t.Fatalf("the job holds %d attempts (queued %v), want the cut attempt still charged", n, ok)
	}
	drainIdentify(t, ctx, svc)
	if e, err := svc.db.ReviewEntryByID(ctx, id); err != nil || e.Identifying {
		t.Fatalf("entry = identifying %v, %v; want it identified on the next drain", e.Identifying, err)
	}
}

// Fingerprinting a large unit on slow hardware is not the lookups'
// time: a pass that outlasts the job's deadline still identifies, and the
// lease is taken afresh as the lookups start.
func TestALongFingerprintPassStillIdentifies(t *testing.T) {
	t.Parallel()
	var svc *Library
	var leaseAtLookup int64
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.MatchSource = lookupSource{search: func(ctx context.Context) error {
			if leaseAtLookup == 0 {
				if err := svc.db.Reader().QueryRowContext(ctx, `SELECT lease_until_ns FROM match_queue`).Scan(&leaseAtLookup); err != nil {
					return err
				}
			}
			return nil
		}}
	})
	const pass = 400 * time.Millisecond
	svc.Ingest.fpcalcPath = testfpcalc.WriteSlow(t, testfpcalc.Raw(180, 948), pass)
	svc.Ingest.identifyJobBound = 100 * time.Millisecond
	id, err := svc.Ingest.openReviewEntry(ctx, wdb.ReviewEntry{
		Kind: reviewKindImport, MediaType: "music", Origin: reviewOriginAcquire,
		UploadedBy: admin.ID, Title: "Seven", Artist: "Channel",
	}, reviewPayload{Tracks: []reviewTrackDoc{{
		Path: filepath.Join(t.TempDir(), "seven.flac"), Title: "Playlist - Seven", DurationMS: 180_000,
		Tags: map[string]string{"TITLE": "Playlist - Seven", "ARTIST": "Channel"},
	}}}, true)
	if err != nil {
		t.Fatal(err)
	}
	leased := time.Now()
	drainBounded(t, ctx, svc)
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if e.Identifying {
		state := identifyStateOf(t, ctx, svc, admin, id).IdentifyState
		t.Fatalf("the entry is still identifying (%s) after a fingerprint pass longer than the job's deadline", state)
	}
	if !strings.Contains(e.Payload, `"fingerprint"`) {
		t.Errorf("the stored tracks carry no fingerprint: %s", e.Payload)
	}
	if want := leased.Add(identifyLease + pass/2).UnixNano(); leaseAtLookup < want {
		t.Errorf("the lease at the lookups ends %v after the job was leased, want at least %v",
			time.Duration(leaseAtLookup-leased.UnixNano()), identifyLease+pass/2)
	}
}

// fingerprintedSource names one release through a fingerprint hit and its
// group browse, and its recording search never answers before the job's
// deadline, as when MusicBrainz sheds load midway through a gather.
type fingerprintedSource struct{ release *match.Release }

func (fingerprintedSource) ReleaseByMBID(context.Context, string) (*match.Release, error) {
	return nil, nil
}

func (s fingerprintedSource) ReleasesByGroup(_ context.Context, rg string) ([]*match.Release, error) {
	if rg == s.release.ReleaseGroupMBID {
		return []*match.Release{s.release}, nil
	}
	return nil, nil
}

func (s fingerprintedSource) LookupFingerprint(context.Context, match.Fingerprint) ([]match.FingerprintHit, error) {
	return []match.FingerprintHit{{RecordingMBID: s.release.Tracks[0].RecordingMBID,
		ReleaseGroupMBIDs: []string{s.release.ReleaseGroupMBID}, Score: 1}}, nil
}

func (fingerprintedSource) SearchReleases(context.Context, string, string, int) ([]*match.Release, error) {
	return nil, nil
}

func (fingerprintedSource) SearchRecordings(ctx context.Context, _, _, _, _ string) (match.RecordingSearch, error) {
	<-ctx.Done()
	return match.RecordingSearch{}, ctx.Err()
}

// A last attempt whose fingerprint found a release and whose recording
// search then ran into the job's deadline stores what it found for a
// person, rather than closing the entry with nothing.
func TestALastAttemptCutByItsDeadlineStoresWhatItFound(t *testing.T) {
	t.Parallel()
	src := fingerprintedSource{release: &match.Release{MBID: "rel-seven", ReleaseGroupMBID: "rg-seven",
		Title: "Seven", Artist: "Band", Year: 2020, Media: 1, Tracks: []match.ReleaseTrack{
			{RecordingMBID: "00000000-0000-4000-8000-0000000000f1", Title: "Seven", Position: 1, DurationSec: 180},
		}}}
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) { cfg.MatchSource = src })
	svc.Ingest.identifyJobBound = 50 * time.Millisecond
	id, err := svc.Ingest.openReviewEntry(ctx, wdb.ReviewEntry{
		Kind: reviewKindImport, MediaType: "music", Origin: reviewOriginAcquire,
		UploadedBy: admin.ID, Title: "Seven", Artist: "Channel",
	}, reviewPayload{AcceptBest: true, Tracks: []reviewTrackDoc{{
		Path: "seven.opus", Title: "Playlist - Seven", DurationMS: 180_000, Fingerprint: "AQAAfingerprint",
		Tags: map[string]string{"TITLE": "Playlist - Seven", "ARTIST": "Channel"},
	}}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE match_queue SET attempts = 4 WHERE entry_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	drainBounded(t, ctx, svc)
	if _, ok := identifyJob(t, ctx, svc, id); ok {
		t.Fatal("the job is still queued after its last attempt")
	}
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	status, p := decidedEntry(t, ctx, svc, id)
	if status != reviewPending || e.Identifying || e.IdentifyFailure != "" || e.AppliedMBID != "" {
		t.Fatalf("entry %s, identifying %v, failure %q, applied %q; want it pending for a person",
			status, e.Identifying, e.IdentifyFailure, e.AppliedMBID)
	}
	if got := candidateMBIDs(t, ctx, svc, id); !slices.Equal(got, []string{"rel-seven"}) {
		t.Fatalf("candidates %v, want the release the fingerprint found", got)
	}
	if p.AcceptBestWithheld != match.BestAmbiguous.String() {
		t.Fatalf("accept-best withheld %q, want %q", p.AcceptBestWithheld, match.BestAmbiguous)
	}
}

// Fingerprints are kept when the attempt that computed them fails, so a
// retry runs no fpcalc for the same files.
func TestAFailedAttemptKeepsItsFingerprints(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.MatchSource = lookupSource{search: func(context.Context) error { return errors.New("refused") }}
	})
	bin, calls := testfpcalc.WriteLogging(t, testfpcalc.Raw(180, 948), "", 0)
	svc.Ingest.fpcalcPath = bin
	id, err := svc.Ingest.openReviewEntry(ctx, wdb.ReviewEntry{
		Kind: reviewKindImport, MediaType: "music", Origin: reviewOriginAcquire,
		UploadedBy: admin.ID, Title: "Seven", Artist: "Channel",
	}, reviewPayload{Tracks: []reviewTrackDoc{{
		Path: filepath.Join(t.TempDir(), "seven.flac"), Title: "Playlist - Seven", DurationMS: 180_000,
		Tags: map[string]string{"TITLE": "Playlist - Seven", "ARTIST": "Channel"},
	}}}, true)
	if err != nil {
		t.Fatal(err)
	}
	runs := func() int {
		t.Helper()
		b, err := os.ReadFile(calls)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return strings.Count(string(b), "\n")
	}
	drainBounded(t, ctx, svc)
	if n, ok := identifyJob(t, ctx, svc, id); !ok || n != 1 {
		t.Fatalf("the job holds %d attempts (queued %v), want one failed attempt", n, ok)
	}
	if n := runs(); n != 1 {
		t.Fatalf("the first attempt ran fpcalc %d times, want once", n)
	}
	_, p := decidedEntry(t, ctx, svc, id)
	if p.Tracks[0].Fingerprint == "" {
		t.Fatal("the failed attempt stored no fingerprint")
	}
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE match_queue SET next_at_ns = 0 WHERE entry_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	drainBounded(t, ctx, svc)
	if n, ok := identifyJob(t, ctx, svc, id); !ok || n != 2 {
		t.Fatalf("the job holds %d attempts (queued %v), want the retry charged", n, ok)
	}
	if n := runs(); n != 1 {
		t.Fatalf("fpcalc ran %d times over two attempts, want the stored fingerprint read on the retry", n)
	}
}

// A give-up announcement says the entry could not be identified and why,
// where a finished identification says it waits for a decision.
func TestAnExhaustedEntrysAnnouncementSaysItCouldNotBeIdentified(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.MatchSource = lookupSource{search: func(context.Context) error { return errors.New("refused") }}
	})
	id := openDownloaded(t, ctx, svc, admin.ID)
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE match_queue SET attempts = 4 WHERE entry_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	drainBounded(t, ctx, svc)
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if e.IdentifyFailure != wdb.IdentifyExhausted {
		t.Fatalf("failure %q, want the entry exhausted", e.IdentifyFailure)
	}
	const gaveUp = "Channel: Seven could not be identified because the lookup services did not answer. " +
		"A new search can be started from the review queue."
	if row := reviewRow(t, ctx, svc, admin); row.Body != gaveUp {
		t.Fatalf("the review row reads %q, want %q", row.Body, gaveUp)
	}
	e.IdentifyFailure = ""
	if got, want := svc.Ingest.reviewReadyBody(ctx, &e), "Channel: Seven finished identification and waits for a decision."; got != want {
		t.Fatalf("an identified entry's body reads %q, want %q", got, want)
	}
}
