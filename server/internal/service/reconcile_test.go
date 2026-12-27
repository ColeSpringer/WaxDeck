package service

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"

	"github.com/colespringer/waxdeck/fixtures"
)

// itemsIn counts the library's items in state.
func itemsIn(t *testing.T, ctx context.Context, svc *Library, apiLibraryPID string, state model.ItemState) int {
	t.Helper()
	_, pid, ok := parseAPIPID(apiLibraryPID)
	if !ok {
		t.Fatalf("library pid %q", apiLibraryPID)
	}
	q := query.New(query.EntityItems).Where("library", query.OpIs, string(pid)).
		Where("state", query.OpIs, string(state)).Build()
	n, err := svc.lib.Count(ctx, q, "")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// reconcileAndSettle reconciles the library and waits until the follower
// has taken the job's end in hand.
func reconcileAndSettle(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, apiLibraryPID string) Job {
	t.Helper()
	waitFor(t, func() bool {
		running, err := svc.Jobs.catalogJobRunning(ctx)
		return err == nil && !running
	}, "no catalog job running before the reconcile")
	job, err := svc.Roots.ReconcileLibrary(ctx, uc, apiLibraryPID)
	if err != nil {
		t.Fatal(err)
	}
	if job.Kind != "scan" || job.Target == nil || job.Target.PID != apiLibraryPID {
		t.Fatalf("the reconcile's job = %+v, want a scan of %s", job, apiLibraryPID)
	}
	return awaitJobEnd(t, ctx, svc, job)
}

// reconcileAudit is the library.reconcile entry for the library, nil while
// there is none.
func reconcileAudit(t *testing.T, ctx context.Context, svc *Library, apiLibraryPID string) *AuditEventDTO {
	t.Helper()
	page, err := svc.Audit.Events(ctx, AuditFilter{Action: "library.reconcile", TargetPID: apiLibraryPID}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) == 0 {
		return nil
	}
	return &page.Events[0]
}

// A reconcile marks missing the files the survival gate held, keeps the
// one still there, clears the held count and is audited with what the
// listing said at the ask.
func TestReconcileMarksWhatTheGateHeld(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir := onlyLibraryDir(t, ctx, svc)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 4 {
		t.Fatalf("library folder = %v (%v), want the fixture's four tracks", entries, err)
	}
	for _, e := range entries[:3] {
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	scanAndSettle(t, ctx, svc, uc)
	waitFor(t, func() bool { return libraryAt(t, ctx, svc, dir).MissingHeld == 3 }, "the listing to count the held files")
	lib := libraryAt(t, ctx, svc, dir)

	job := reconcileAndSettle(t, ctx, svc, uc, lib.PID)
	if job.State != string(model.JobDone) || job.Scan == nil || job.Scan.Missing != 3 || job.Scan.MissingHeld != 0 {
		t.Errorf("the reconcile = %+v %+v, want it done with 3 missing and none held", job, job.Scan)
	}
	if n := itemsIn(t, ctx, svc, lib.PID, model.StateMissing); n != 3 {
		t.Errorf("%d items missing, want 3", n)
	}
	if n := itemsIn(t, ctx, svc, lib.PID, model.StatePresent); n != 1 {
		t.Errorf("%d items present, want the one whose file is there", n)
	}
	waitFor(t, func() bool { return libraryAt(t, ctx, svc, dir).MissingHeld == 0 }, "the held count to clear")
	e := reconcileAudit(t, ctx, svc, lib.PID)
	if e == nil {
		t.Fatal("no library.reconcile audit entry")
	}
	if e.ActorID != uc.ID || e.Detail["missingHeld"] != float64(3) || e.Detail["reason"] != "" {
		t.Errorf("audit = %+v, want the admin's ask with 3 held and no reason", e)
	}
}

// A library emptied on purpose, found empty by a scan, has every item
// marked missing by a reconcile and lists reachable after it. While it
// stood empty the log named the reconcile on the libraries screen, not
// only WaxBin's command line, and the container restart a volume mounted
// late needs under Docker.
func TestReconcileOfAnEmptiedLibraryMarksEverythingAndListsItReachable(t *testing.T) {
	t.Parallel()
	var logged lockedBuffer
	ctx, svc, uc := newCatalogFixtureWith(t, catalogFixtureOptions{logs: &logged})
	dir := onlyLibraryDir(t, ctx, svc)
	held := emptyFolder(t, dir)
	scanAndSettle(t, ctx, svc, uc)
	waitFor(t, func() bool { return libraryAt(t, ctx, svc, dir).UnreachableReason == "empty" }, "the library to list empty")
	// The line is written after the listing changes.
	own := func(line string) bool {
		return strings.Contains(line, "library root is not reachable") && strings.Contains(line, "library=lib")
	}
	waitFor(t, func() bool { return slices.ContainsFunc(strings.Split(logged.String(), "\n"), own) }, "the server's own warning for the empty library")
	said := false
	for line := range strings.SplitSeq(logged.String(), "\n") {
		if own(line) {
			said = strings.Contains(line, "Mark gone files missing") && strings.Contains(line, "libraries screen") &&
				strings.Contains(line, "restart the container")
		}
	}
	if !said {
		t.Errorf("no warning for the empty library names the reconcile in its menu:\n%s", logged.String())
	}
	lib := libraryAt(t, ctx, svc, dir)

	job := reconcileAndSettle(t, ctx, svc, uc, lib.PID)
	if job.State != string(model.JobDone) || job.Scan == nil || job.Scan.Missing != len(held) || job.Scan.RootUnreachable {
		t.Errorf("the reconcile = %+v %+v, want it done with %d missing and the folder reached", job, job.Scan, len(held))
	}
	if n := itemsIn(t, ctx, svc, lib.PID, model.StateMissing); n != len(held) {
		t.Errorf("%d items missing, want all %d", n, len(held))
	}
	waitFor(t, func() bool { return !libraryAt(t, ctx, svc, dir).Unreachable }, "the library to list reachable")
	if lib := libraryAt(t, ctx, svc, dir); lib.UnreachableReason != "" || lib.MissingHeld != 0 {
		t.Errorf("listing = %+v, want no reason and nothing held", lib)
	}
	e := reconcileAudit(t, ctx, svc, lib.PID)
	if e == nil || e.Detail["reason"] != "empty" || e.Detail["missingHeld"] != float64(len(held)) {
		t.Errorf("audit = %+v, want reason empty and %d held", e, len(held))
	}
}

// Only an administrator reconciles, only a library the catalog has that
// is not the podcast one, and not while another catalog job runs.
func TestReconcileRefusals(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixtureWith(t, catalogFixtureOptions{podcasts: true})
	dir := onlyMusicDir(t, ctx, svc)
	lib := libraryAt(t, ctx, svc, dir)
	member := memberCtx(t, ctx, svc, "listener", lib.PID)
	if _, err := svc.Roots.ReconcileLibrary(ctx, member, lib.PID); KindOf(err) != KindForbidden {
		t.Errorf("a member's reconcile = %v, want forbidden", err)
	}
	libs, err := svc.Roots.Libraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	podcast := ""
	for _, l := range libs {
		if l.Media == "podcast" {
			podcast = l.PID
		}
	}
	if podcast == "" {
		t.Fatalf("libraries = %+v, want the podcast library", libs)
	}
	if _, err := svc.Roots.ReconcileLibrary(ctx, uc, podcast); KindOf(err) != KindInvalid {
		t.Errorf("reconciling the podcast library = %v, want invalid", err)
	}
	for _, pid := range []string{apiPID(PrefixLibrary, model.NewPID()), "not-a-pid", apiPID(PrefixTrack, model.NewPID())} {
		if _, err := svc.Roots.ReconcileLibrary(ctx, uc, pid); KindOf(err) != KindNotFound {
			t.Errorf("reconciling %s = %v, want not found", pid, err)
		}
	}

	// New files keep the scan running long enough to meet the ask.
	writeBulk(t, filepath.Join(dir, "Bulk"))
	if _, err := svc.Rescan(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Roots.ReconcileLibrary(ctx, uc, lib.PID); KindOf(err) != KindConflict {
		t.Errorf("a reconcile beside a running scan = %v, want conflict", err)
	}
	waitForWatchWithin(t, watchBulkWait, func() bool {
		running, err := svc.Jobs.catalogJobRunning(ctx)
		return err == nil && !running
	}, "the scan to end")
	if e := reconcileAudit(t, ctx, svc, lib.PID); e != nil {
		t.Errorf("a refused reconcile was audited: %+v", e)
	}
}

// onlyMusicDir is the folder of the fixture's one library of music, beside
// its podcast library.
func onlyMusicDir(t *testing.T, ctx context.Context, svc *Library) string {
	t.Helper()
	libs, err := svc.Roots.Libraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range libs {
		if lib.Media != "podcast" {
			return lib.Path
		}
	}
	t.Fatalf("libraries = %+v, want one that is not the podcast library", libs)
	return ""
}

// A reconcile walks the library asked for alone: another standing empty,
// as a drive unplugged from its mount point leaves it, keeps its items.
func TestReconcileTouchesOneLibrary(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	first := onlyLibraryDir(t, ctx, svc)
	second := t.TempDir()
	for _, name := range []string{"echo", "foxtrot"} {
		if _, err := fixtures.Generate(second, fixtures.Spec{Name: name, Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
			Tags: map[string]string{"TITLE": name, "ARTIST": "Unplugged Band", "ALBUM": "Mount Point"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "second", Path: second}); err != nil {
		t.Fatal(err)
	}
	scanAndSettle(t, ctx, svc, uc)
	other := libraryAt(t, ctx, svc, second)
	if n := itemsIn(t, ctx, svc, other.PID, model.StatePresent); n != 2 {
		t.Fatalf("%d items in the second library, want 2", n)
	}
	emptyFolder(t, first)
	emptyFolder(t, second)
	scanAndSettle(t, ctx, svc, uc)
	waitFor(t, func() bool {
		return libraryAt(t, ctx, svc, first).UnreachableReason == "empty" &&
			libraryAt(t, ctx, svc, second).UnreachableReason == "empty"
	}, "both libraries to list empty")

	reconcileAndSettle(t, ctx, svc, uc, libraryAt(t, ctx, svc, first).PID)
	if n := itemsIn(t, ctx, svc, other.PID, model.StatePresent); n != 2 {
		t.Errorf("%d items present in the library not asked for, want both kept", n)
	}
	if lib := libraryAt(t, ctx, svc, second); lib.UnreachableReason != "empty" || lib.MissingHeld != 2 {
		t.Errorf("the library not asked for lists %+v, want it still empty with 2 held", lib)
	}
	waitFor(t, func() bool { return !libraryAt(t, ctx, svc, first).Unreachable }, "the reconciled library to list reachable")
}
