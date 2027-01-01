package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/fixtures"
)

// openingAnalyzer opens each track's file, as the real analyzer does
// first, so a file out of reach fails with the path error the real one
// returns.
type openingAnalyzer struct {
	windowAnalyzer
	opened []string
}

func (a *openingAnalyzer) AnalyzeFileWindow(ctx context.Context, path string, from, to int64) ([]float32, error) {
	a.opened = append(a.opened, filepath.Base(path))
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	f.Close()
	return a.windowAnalyzer.AnalyzeFileWindow(ctx, path, from, to)
}

// sonicLibraryFixture is sonicQueueFixture with the service's log and the
// one library's folder.
func sonicLibraryFixture(t *testing.T) (context.Context, *Library, *UserCtx, *syncBuffer, string, int) {
	t.Helper()
	logs := &syncBuffer{}
	ctx, svc, uc := newCatalogFixtureWith(t, catalogFixtureOptions{logs: logs})
	enableSonicAnalysis(t, ctx, svc, uc)
	if _, err := svc.Similarity.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	queued := queueDepth(t, ctx, svc)
	if queued == 0 || queued > embeddedAnalysisBatch {
		t.Fatalf("%d rows queued, want one embedded batch of %d to lease them all", queued, embeddedAnalysisBatch)
	}
	libs, err := svc.Roots.Libraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(libs) != 1 {
		t.Fatalf("%d libraries, want the fixture's one", len(libs))
	}
	return ctx, svc, uc, logs, libs[0].Path, queued
}

// drainEmbedded drains the embedded analysis until it attempts nothing.
func drainEmbedded(t *testing.T, ctx context.Context, svc *Library, an SonicAnalyzer) {
	t.Helper()
	for range 10 {
		worked, err := svc.Similarity.DrainEmbeddedAnalysis(ctx, an)
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			return
		}
	}
	t.Fatal("the drain never ran out of work")
}

// takeAway renames the library's folder away, as a share that dropped or
// a drive unplugged leaves it, and has a scan list it out of reach. It
// returns where the folder went.
func takeAway(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, logs *syncBuffer, dir string) string {
	t.Helper()
	away := dir + "-away"
	if err := os.Rename(dir, away); err != nil {
		t.Fatal(err)
	}
	scanAndSettle(t, ctx, svc, uc)
	// The job follower files the scan's word after the job ends.
	waitFor(t, func() bool { return libraryAt(t, ctx, svc, dir).Unreachable }, "the scan listing the library unreachable")
	// Said only after it is listed so, and no part of what a test reads next. The
	// catalog says it too, in other words.
	waitFor(t, func() bool {
		return strings.Contains(logs.String(), "library root is not reachable; its items stay listed and play once it is back")
	}, "the library said to be unreachable")
	return away
}

// While a library's folder is out of reach (a NAS share down, a drive
// unplugged) its queued tracks are left for later unread: no decode, no
// warning per track, and no attempt spent, so a long outage does not stop
// the library's analysis for a week. The drain rests once, not once per
// track, so the worker loop takes a batch per pace. Back in reach, the
// tracks are analyzed. Not parallel: it times the drain.
func TestEmbeddedAnalysisWaitsOutALibraryOutOfReach(t *testing.T) {
	ctx, svc, uc, logs, dir, queued := sonicLibraryFixture(t)
	away := takeAway(t, ctx, svc, uc, logs, dir)

	mark := len(logs.String())
	an := &openingAnalyzer{}
	began := time.Now()
	if worked, err := svc.Similarity.DrainEmbeddedAnalysis(ctx, an); !worked || err != nil {
		t.Fatalf("drain = %v, %v; want work attempted", worked, err)
	}
	// A rest per track would take at least queued paces: the bound sits
	// at that, leaving three paces of room for a slow box.
	if queued < 4 {
		t.Fatalf("%d rows queued, want at least 4 for the timing to tell", queued)
	}
	if took := time.Since(began); took < embeddedAnalysisPace || took >= 4*embeddedAnalysisPace {
		t.Errorf("a drain of %d tracks out of reach took %v, want one rest of %v", queued, took, embeddedAnalysisPace)
	}
	if len(an.opened) != 0 {
		t.Errorf("the drain opened %v in a library out of reach, want none", an.opened)
	}
	if said := logs.String()[mark:]; strings.Contains(said, "level=WARN") {
		t.Errorf("the drain warned of a library out of reach:\n%s", said)
	}
	states, err := svc.db.SimilarityQueueStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != queued {
		t.Errorf("%d rows queued after the drain, want all %d kept", len(states), queued)
	}
	for key := range states {
		if n := attemptsOf(t, ctx, svc, key); n != 0 {
			t.Errorf("%s spent %d attempts while its library was out of reach", key, n)
		}
	}
	if got := unleased(t, ctx, svc); got != 0 {
		t.Errorf("%d rows free to lease, want them held until their lease lapses", got)
	}

	if err := os.Rename(away, dir); err != nil {
		t.Fatal(err)
	}
	scanAndSettle(t, ctx, svc, uc)
	waitFor(t, func() bool { return !libraryAt(t, ctx, svc, dir).Unreachable }, "the scan listing the library back in reach")
	// unleased leased every row again: lapse those leases too.
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE similarity_queue SET lease_until_ns = 0`); err != nil {
		t.Fatal(err)
	}
	mark, an = len(logs.String()), &openingAnalyzer{}
	drainEmbedded(t, ctx, svc, an)
	if len(an.opened) != queued {
		t.Errorf("the drain opened %v back in reach, want all %d tracks", an.opened, queued)
	}
	if got := embeddingCount(t, ctx, svc); got != queued {
		t.Errorf("%d vectors stored back in reach, want %d", got, queued)
	}
	if said := logs.String()[mark:]; strings.Contains(said, "level=WARN") {
		t.Errorf("the drain back in reach warned:\n%s", said)
	}
}

// A file gone from a library in reach (deleted by hand) is no outage: its
// track warns and spends its attempt, and the rest are analyzed.
func TestEmbeddedAnalysisWarnsOfAFileGoneFromALibraryInReach(t *testing.T) {
	t.Parallel()
	ctx, svc, _, logs, dir, queued := sonicLibraryFixture(t)
	if err := os.Remove(filepath.Join(dir, "amber.flac")); err != nil {
		t.Fatal(err)
	}

	an := &openingAnalyzer{}
	drainEmbedded(t, ctx, svc, an)
	if got := strings.Count(logs.String(), "embedded analysis could not read a track; it will retry"); got != 1 {
		t.Errorf("the drain warned %d times of the gone file, want once:\n%s", got, logs)
	}
	if got := embeddingCount(t, ctx, svc); got != queued-1 {
		t.Errorf("%d vectors stored, want %d", got, queued-1)
	}
	states, err := svc.db.SimilarityQueueStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 1 {
		t.Fatalf("%d rows left queued, want only the gone file's", len(states))
	}
	for key := range states {
		if n := attemptsOf(t, ctx, svc, key); n != 1 {
			t.Errorf("the gone file's row spent %d attempts, want 1", n)
		}
	}
}

// A hand-off or a shutdown that ends a drain or a remote lease midway,
// after it left some rows for a library out of reach, gives each row back
// exactly the attempt its lease charged: none is left spent, and none given
// back twice. The remote lease takes a row at a time, so the stop falls in
// a later round than the rows it left.
func TestAnInterruptedDrainOutOfReachGivesBackEachAttemptOnce(t *testing.T) {
	t.Parallel()
	runs := []struct {
		name string
		run  func(ctx context.Context, svc *Library)
	}{
		{"embedded", func(ctx context.Context, svc *Library) {
			svc.Similarity.DrainEmbeddedAnalysis(ctx, &openingAnalyzer{})
		}},
		{"leased", func(ctx context.Context, svc *Library) {
			svc.Similarity.LeaseSimilarityWork(ctx, 1, true)
		}},
	}
	for _, tc := range []struct {
		name string
		stop func(ctx context.Context, cancel context.CancelFunc) error
	}{
		{"a hand-off", func(context.Context, context.CancelFunc) error { return errors.New("database is closed") }},
		{"a shutdown", func(ctx context.Context, cancel context.CancelFunc) error {
			cancel()
			return ctx.Err()
		}},
	} {
		for _, r := range runs {
			t.Run(r.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				ctx, svc, uc, logs, dir, queued := sonicLibraryFixture(t)
				if queued < 3 {
					t.Fatalf("%d rows queued, want rows on both sides of the stop", queued)
				}
				takeAway(t, ctx, svc, uc, logs, dir)
				// Attempts spent before: a second give-back would show below them.
				const before = 3
				if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE similarity_queue SET attempts = ?`, before); err != nil {
					t.Fatal(err)
				}
				drainCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				read, reads := svc.catalogItem, 0
				svc.catalogItem = func(rctx context.Context, pid model.PID) (*model.ItemView, error) {
					if reads++; reads == 3 {
						return nil, tc.stop(drainCtx, cancel)
					}
					return read(rctx, pid)
				}

				r.run(drainCtx, svc)
				if reads != 3 {
					t.Fatalf("%d reads, want the stop at the third", reads)
				}
				states, err := svc.db.SimilarityQueueStates(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if len(states) != queued {
					t.Errorf("%d rows queued after the drain, want all %d kept", len(states), queued)
				}
				for key := range states {
					if n := attemptsOf(t, ctx, svc, key); n != before {
						t.Errorf("%s has %d attempts after the stop, want the %d it had before its lease", key, n, before)
					}
				}
			})
		}
	}
}

// leaseOf is when key's lease lapses, in unix nanoseconds.
func leaseOf(t *testing.T, ctx context.Context, svc *Library, key string) int64 {
	t.Helper()
	var ns int64
	if err := svc.db.Writer().QueryRowContext(ctx,
		`SELECT lease_until_ns FROM similarity_queue WHERE essence = ?`, key).Scan(&ns); err != nil {
		t.Fatal(err)
	}
	return ns
}

// A library queued behind another whose folder is out of reach is analyzed
// during the outage: the rows left for the outage wait an hour, with
// their attempts given back, rather than coming back with every lease and
// holding the queue's head (a large NAS library added first, a local one
// after, the share down for hours).
func TestALibraryQueuedBehindAnOutageIsAnalyzedDuringIt(t *testing.T) {
	t.Parallel()
	// More tracks than one drain leases, so later drains must get past the
	// ones left for the outage.
	more := func(t *testing.T, libDir string) {
		var specs []fixtures.Spec
		for i, d := range []time.Duration{4 * time.Second, 4500 * time.Millisecond, 5 * time.Second, 5500 * time.Millisecond} {
			specs = append(specs, fixtures.Spec{Name: fmt.Sprintf("more%d", i), Codec: fixtures.CodecFLAC, Duration: d,
				Tags: map[string]string{"TITLE": fmt.Sprintf("More %d", i), "ARTIST": "Test Ensemble", "ALBUM": "More"}})
		}
		if _, err := fixtures.Generate(libDir, specs...); err != nil {
			t.Fatal(err)
		}
	}
	logs := &syncBuffer{}
	ctx, svc, uc := newCatalogFixtureWith(t, catalogFixtureOptions{extra: more, logs: logs})
	enableSonicAnalysis(t, ctx, svc, uc)
	if _, err := svc.Similarity.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	libs, err := svc.Roots.Libraries(ctx)
	if err != nil || len(libs) != 1 {
		t.Fatalf("libraries = %+v (%v), want the fixture's one", libs, err)
	}
	dir, nas := libs[0].Path, queueDepth(t, ctx, svc)
	if nas <= embeddedAnalysisBatch {
		t.Fatalf("%d rows queued, want more than one drain's %d", nas, embeddedAnalysisBatch)
	}

	local := t.TempDir()
	if _, err := fixtures.Generate(local, fixtures.Spec{Name: "local", Codec: fixtures.CodecFLAC, Duration: 6 * time.Second,
		Tags: map[string]string{"TITLE": "Local", "ARTIST": "Near Band", "ALBUM": "Near"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "local", Path: local}); err != nil {
		t.Fatal(err)
	}
	scanAndSettle(t, ctx, svc, uc)
	forgetSweep(svc)
	if _, err := svc.Similarity.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got := queueDepth(t, ctx, svc); got != nas+1 {
		t.Fatalf("%d rows queued, want the %d ahead and the local track behind them", got, nas)
	}
	takeAway(t, ctx, svc, uc, logs, dir)

	an := &openingAnalyzer{}
	began := time.Now()
	drainEmbedded(t, ctx, svc, an)
	if len(an.opened) != 1 || an.opened[0] != "local.flac" {
		t.Errorf("the drains opened %v during the outage, want the local track alone", an.opened)
	}
	if got := embeddingCount(t, ctx, svc); got != 1 {
		t.Errorf("%d vectors stored during the outage, want the local track's", got)
	}
	states, err := svc.db.SimilarityQueueStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != nas {
		t.Errorf("%d rows queued after the drains, want the %d left for the outage", len(states), nas)
	}
	from, to := began.Add(awayDeferral).UnixNano(), time.Now().Add(awayDeferral).UnixNano()
	for key := range states {
		if n := attemptsOf(t, ctx, svc, key); n != 0 {
			t.Errorf("%s spent %d attempts while its library was out of reach", key, n)
		}
		if at := leaseOf(t, ctx, svc, key); at < from || at > to {
			t.Errorf("%s held until %v, want %v after its drain", key, time.Unix(0, at), awayDeferral)
		}
	}
}

// heldAway checks that every queued row but those in reached kept its
// attempts unspent and is held for awayDeferral from a lease taken between
// began and now.
func heldAway(t *testing.T, ctx context.Context, svc *Library, began time.Time, reached map[string]bool) {
	t.Helper()
	states, err := svc.db.SimilarityQueueStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	from, to := began.Add(awayDeferral).UnixNano(), time.Now().Add(awayDeferral).UnixNano()
	for key := range states {
		if reached[key] {
			continue
		}
		if n := attemptsOf(t, ctx, svc, key); n != 0 {
			t.Errorf("%s spent %d attempts while its library was out of reach", key, n)
		}
		if at := leaseOf(t, ctx, svc, key); at < from || at > to {
			t.Errorf("%s held until %v, want %v after its lease", key, time.Unix(0, at), awayDeferral)
		}
	}
}

// A remote worker's lease hands out no track of a library out of reach (a
// NAS share down): the worker could not fetch it, and every lapsed lease
// would spend an attempt, so a long outage would stop the library's
// analysis for a week. Each row gets its attempt back and waits an hour.
func TestARemoteLeaseLeavesALibraryOutOfReach(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, logs, dir, queued := sonicLibraryFixture(t)
	takeAway(t, ctx, svc, uc, logs, dir)

	mark, began := len(logs.String()), time.Now()
	work, err := svc.Similarity.LeaseSimilarityWork(ctx, 50, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(work) != 0 {
		t.Errorf("the lease handed out %d tracks of a library out of reach, want none", len(work))
	}
	if got := queueDepth(t, ctx, svc); got != queued {
		t.Errorf("%d rows queued after the lease, want all %d kept", got, queued)
	}
	heldAway(t, ctx, svc, began, nil)
	if said := logs.String()[mark:]; strings.Contains(said, "level=WARN") {
		t.Errorf("the lease warned of a library out of reach:\n%s", said)
	}
}

// A library queued behind an outage reaches the worker in the same
// request, however many rows of the library out of reach sit ahead of it,
// and its lease is the usual one (a NAS library added first, a local one
// after, the share down). A row the request leased past its full batch is
// freed with its attempt back.
func TestARemoteLeaseReachesALibraryQueuedBehindAnOutage(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, logs, dir, nas := sonicLibraryFixture(t)
	const limit = 1
	if nas <= limit {
		t.Fatalf("%d rows queued, want more than one lease's %d ahead of the local tracks", nas, limit)
	}
	ahead, err := svc.db.SimilarityQueueStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	var specs []fixtures.Spec
	for i, d := range []time.Duration{6 * time.Second, 6500 * time.Millisecond} {
		specs = append(specs, fixtures.Spec{Name: fmt.Sprintf("local%d", i), Codec: fixtures.CodecFLAC, Duration: d,
			Tags: map[string]string{"TITLE": fmt.Sprintf("Local %d", i), "ARTIST": "Near Band", "ALBUM": "Near"}})
	}
	if _, err := fixtures.Generate(local, specs...); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "local", Path: local}); err != nil {
		t.Fatal(err)
	}
	scanAndSettle(t, ctx, svc, uc)
	forgetSweep(svc)
	if _, err := svc.Similarity.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got := queueDepth(t, ctx, svc); got != nas+2 {
		t.Fatalf("%d rows queued, want the %d ahead and the two local tracks behind them", got, nas)
	}
	takeAway(t, ctx, svc, uc, logs, dir)

	began := time.Now()
	work, err := svc.Similarity.LeaseSimilarityWork(ctx, limit, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(work) != 1 {
		t.Fatalf("the lease handed out %d tracks, want a local track alone", len(work))
	}
	key := work[0].Essence
	if _, isAhead := ahead[key]; isAhead {
		t.Fatalf("the lease handed out %s of the library out of reach", key)
	}
	if n := attemptsOf(t, ctx, svc, key); n != 1 {
		t.Errorf("the local track's lease charged %d attempts, want 1", n)
	}
	from, to := began.Add(workLease).UnixNano(), time.Now().Add(workLease).UnixNano()
	if at := leaseOf(t, ctx, svc, key); at < from || at > to {
		t.Errorf("the local track is leased until %v, want %v after its lease", time.Unix(0, at), workLease)
	}
	states, err := svc.db.SimilarityQueueStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reached := map[string]bool{key: true}
	for other := range states {
		if _, isAhead := ahead[other]; isAhead || other == key {
			continue
		}
		reached[other] = true
		if n := attemptsOf(t, ctx, svc, other); n != 0 {
			t.Errorf("the local track left out of the full batch spent %d attempts, want none", n)
		}
		if at := leaseOf(t, ctx, svc, other); at > time.Now().UnixNano() {
			t.Errorf("the local track left out of the full batch is held until %v, want it free to lease", time.Unix(0, at))
		}
	}
	if len(reached) != 2 {
		t.Errorf("%d local rows queued, want both", len(reached))
	}
	heldAway(t, ctx, svc, began, reached)
}

// A catalog read failing on every row (a locked database) is no outage: a
// remote lease reads one round, the batch it asked for, so a worker's
// polls do not lease and warn of the whole queue.
func TestALastingReadFailureLeasesOneRoundPerRequest(t *testing.T) {
	t.Parallel()
	ctx, svc, _, _, _, queued := sonicLibraryFixture(t)
	const limit = 1
	if queued <= limit {
		t.Fatalf("%d rows queued, want more than one lease's %d", queued, limit)
	}
	reads := 0
	svc.catalogItem = func(context.Context, model.PID) (*model.ItemView, error) {
		reads++
		return nil, errors.New("database is locked")
	}

	work, err := svc.Similarity.LeaseSimilarityWork(ctx, limit, true)
	if err != nil || len(work) != 0 {
		t.Fatalf("lease = %v, %v; want nothing handed out and no error", work, err)
	}
	if reads != limit {
		t.Errorf("%d rows read, want the %d one round leases", reads, limit)
	}
	if got := unleased(t, ctx, svc); got != queued-limit {
		t.Errorf("%d rows free to lease, want the %d the request did not lease", got, queued-limit)
	}
}
