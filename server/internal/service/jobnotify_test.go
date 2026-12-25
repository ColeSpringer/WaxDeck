package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/jobs"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/waxerr"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// addAdmin makes a second administrator.
func addAdmin(t *testing.T, ctx context.Context, svc *Library, name string) *UserCtx {
	t.Helper()
	acct, err := svc.Identity.CreateAccount(ctx, AccountCreate{
		Username: name, Password: "correct-horse", Roles: []string{"admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	uc, err := svc.Grants.UserCtxFor(ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	return uc
}

// What a notice calls a size is what the app's screens call it
// (formatBytes): GB here must not be another GB there.
func TestSizesReadAsTheAppWritesThem(t *testing.T) {
	t.Parallel()
	for n, want := range map[int64]string{
		0: "0 B", 1: "1 B", 1023: "1023 B", 1024: "1 KB", 640 << 10: "640 KB", 1 << 20: "1.0 MB", 12<<20 + 419431: "12.4 MB",
		1 << 30: "1.0 GB", 16 << 30: "16.0 GB", 100 << 30: "100.0 GB", 1 << 40: "1.0 TB", 1843 << 30: "1.8 TB",
	} {
		if got := sizeWords(n); got != want {
			t.Errorf("%d bytes read %q, want %q", n, got, want)
		}
	}
}

// inboxOf is every row in one account's inbox with an event among events.
func inboxOf(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, events ...string) []InboxNotification {
	t.Helper()
	page, err := svc.Integrations.Notifications(ctx, uc, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []InboxNotification
	for _, n := range page.Notifications {
		for _, e := range events {
			if n.Event == e {
				out = append(out, n)
			}
		}
	}
	return out
}

// waitForInbox waits for an account's inbox to hold a row for event.
func waitForInbox(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, event string) InboxNotification {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if rows := inboxOf(t, ctx, svc, uc, event); len(rows) > 0 {
			return rows[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s row reached the inbox", event)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A scan an administrator starts tells them when it ends, and nobody else.
func TestAScanTellsTheAdministratorWhoStartedIt(t *testing.T) {
	t.Parallel()
	ctx, svc, a := openEnrichFixture(t, func(*Config) {})
	b := addAdmin(t, ctx, svc, "second")

	job, err := svc.RescanFor(ctx, a, false)
	if err != nil {
		t.Fatal(err)
	}
	row := waitForInbox(t, ctx, svc, a, "job-finished")
	if row.TargetPID != job.PID || row.Title != "Scan finished" || !strings.Contains(row.Body, "0 added") {
		t.Fatalf("row = %+v, want the scan's end naming %s", row, job.PID)
	}
	if rows := inboxOf(t, ctx, svc, b, "job-finished", "job-failed"); len(rows) > 0 {
		t.Fatalf("the other administrator heard of it: %+v", rows)
	}
}

// A finished scan's line counts its copies, and says when the walk could
// not read entries, left links unfollowed or could not reach a library's
// folder: those are not errored files, so the errored count alone would
// read clean.
func TestAScanBodySaysWhatItCouldNotRead(t *testing.T) {
	t.Parallel()
	clean := Job{Kind: "scan", Scan: &ScanTallyDTO{Created: 3, Updated: 1, Copies: 2, Missing: 1}}
	if got, want := jobBody(clean), "Scan: 3 added, 1 updated, 2 copies, 1 missing, 0 errored"; got != want {
		t.Errorf("clean body = %q, want %q", got, want)
	}
	one := Job{Kind: "scan", Scan: &ScanTallyDTO{WalkErrors: 1, RootUnreachable: true,
		Runs: []ScanRunDTO{{Library: "Music", ScanTallyDTO: ScanTallyDTO{WalkErrors: 1, RootUnreachable: true}}}}}
	if got, want := jobBody(one), "Scan: 0 added, 0 updated, 0 copies, 0 missing, 0 errored, 1 unreadable; the library folder is not reachable"; got != want {
		t.Errorf("one-library body = %q, want %q", got, want)
	}
	several := Job{Kind: "scan", Scan: &ScanTallyDTO{Created: 2, WalkErrors: 1, RootUnreachable: true,
		Runs: []ScanRunDTO{
			{Library: "Music", ScanTallyDTO: ScanTallyDTO{Created: 2}},
			{Library: "Archive", ScanTallyDTO: ScanTallyDTO{WalkErrors: 1, RootUnreachable: true}},
		}}}
	if got, want := jobBody(several), "Scan: 2 added, 0 updated, 0 copies, 0 missing, 0 errored, 1 unreadable; the folder of Archive is not reachable"; got != want {
		t.Errorf("several-library body = %q, want %q", got, want)
	}
	linked := Job{Kind: "scan", Scan: &ScanTallyDTO{Created: 1, WalkErrors: 1, Links: 2}}
	if got, want := jobBody(linked), "Scan: 1 added, 0 updated, 0 copies, 0 missing, 0 errored, 1 unreadable, 2 links not followed"; got != want {
		t.Errorf("linked body = %q, want %q", got, want)
	}
}

// A scan of a folder that stands empty says so and asks after its drive,
// and a scan that kept files it did not find says how many: the first is
// what an unmounted share looks like, the second a library culled by
// hand. A run that held its files out of reach does not say it twice.
func TestAScanNoticeSaysAnEmptyFolderAndTheHeldCount(t *testing.T) {
	t.Parallel()
	empty := Job{Kind: "scan", Scan: &ScanTallyDTO{RootUnreachable: true, MissingHeld: 4,
		Runs: []ScanRunDTO{{Library: "Music", ScanTallyDTO: ScanTallyDTO{RootUnreachable: true, RootReason: "empty", MissingHeld: 4}}}}}
	if got, want := jobBody(empty), "Scan: 0 added, 0 updated, 0 copies, 0 missing, 0 errored; the library folder is empty (is its drive mounted?)"; got != want {
		t.Errorf("empty body = %q, want %q", got, want)
	}
	held := Job{Kind: "scan", Scan: &ScanTallyDTO{MissingHeld: 3,
		Runs: []ScanRunDTO{{Library: "Music", ScanTallyDTO: ScanTallyDTO{MissingHeld: 3}}}}}
	if got, want := jobBody(held), "Scan: 0 added, 0 updated, 0 copies, 0 missing, 0 errored, 3 kept though not found"; got != want {
		t.Errorf("held body = %q, want %q", got, want)
	}
	several := Job{Kind: "scan", Scan: &ScanTallyDTO{RootUnreachable: true, MissingHeld: 7,
		Runs: []ScanRunDTO{
			{Library: "Music", ScanTallyDTO: ScanTallyDTO{MissingHeld: 3}},
			{Library: "Archive", ScanTallyDTO: ScanTallyDTO{RootUnreachable: true, RootReason: "empty", MissingHeld: 4}},
			{Library: "Books", ScanTallyDTO: ScanTallyDTO{RootUnreachable: true, RootReason: "gone"}},
		}}}
	if got, want := jobBody(several), "Scan: 0 added, 0 updated, 0 copies, 0 missing, 0 errored, 3 kept though not found; the folder of Books is not reachable and the folder of Archive is empty (is its drive mounted?)"; got != want {
		t.Errorf("several-library body = %q, want %q", got, want)
	}
}

// An analysis line says when fingerprints fell back to the pure-Go form,
// which groups apart from fpcalc's.
func TestAnAnalyzeNoticeCountsFallbacks(t *testing.T) {
	t.Parallel()
	clean := Job{Kind: "analyze", Analyze: &AnalyzeTallyDTO{Analyzed: 60, LoudnessMeasured: 60}}
	if got, want := jobBody(clean), "Analysis: 60 analyzed, 60 measured, 0 errored"; got != want {
		t.Errorf("clean body = %q, want %q", got, want)
	}
	fell := Job{Kind: "analyze", Analyze: &AnalyzeTallyDTO{Analyzed: 60, LoudnessMeasured: 60,
		FingerprintFallbacks: 58, FingerprintPartialReads: 2}}
	if got, want := jobBody(fell), "Analysis: 60 analyzed, 60 measured, 0 errored, 58 fingerprints without fpcalc, 2 read past an error"; got != want {
		t.Errorf("fallback body = %q, want %q", got, want)
	}
}

// A scan nobody started, the scheduler's or a new library's, tells
// nobody: its origin, kept for its follow-up, names no one.
func TestAScanNobodyStartedTellsNobody(t *testing.T) {
	t.Parallel()
	ctx, svc, a := openEnrichFixture(t, func(*Config) {})
	job, err := svc.Rescan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if origins, err := svc.db.JobOrigins(ctx); err != nil || slices.ContainsFunc(origins, func(o wdb.JobOrigin) bool { return o.UserID != "" }) {
		t.Fatalf("origins = %+v (%v), want none naming anyone", origins, err)
	}
	_, pid, _ := parseAPIPID(job.PID)
	waitForJob(t, ctx, svc, pid)
	waitFor(t, func() bool {
		origins, err := svc.db.JobOrigins(ctx)
		return err == nil && len(origins) == 0
	}, "the scan's end should be settled")

	mine, err := svc.RescanFor(ctx, a, false)
	if err != nil {
		t.Fatal(err)
	}
	waitForInbox(t, ctx, svc, a, "job-finished")
	rows := inboxOf(t, ctx, svc, a, "job-finished", "job-failed")
	if len(rows) != 1 || rows[0].TargetPID != mine.PID {
		t.Fatalf("rows = %+v, want only the scan the administrator started", rows)
	}
}

// A job that ends before its starter is recorded still reaches them: the
// follower found nobody to tell, so the starter does.
func TestAJobThatEndsBeforeItsStarterIsRecordedStillTellsThem(t *testing.T) {
	t.Parallel()
	ctx, svc, a := openEnrichFixture(t, func(*Config) {})
	res, err := svc.lib.Scan(ctx, waxbin.ScanRequest{})
	if err != nil {
		t.Fatal(err)
	}
	svc.Jobs.adoptJob(ctx, res.JobPID, a.ID, "")
	waitForInbox(t, ctx, svc, a, "job-finished")
	rows := inboxOf(t, ctx, svc, a, "job-finished")
	if len(rows) != 1 || rows[0].TargetPID != apiPID(PrefixJob, res.JobPID) {
		t.Fatalf("rows = %+v, want the finished scan's", rows)
	}
	waitFor(t, func() bool {
		origins, err := svc.db.JobOrigins(ctx)
		return err == nil && len(origins) == 0
	}, "the settled origin should be gone")
}

// A job that failed says why, one cut off by the server stopping says
// that instead of the catalog's words for it, and one a cancel through
// the catalog ended (the command line's) says it was canceled.
func TestAFailedJobSaysWhy(t *testing.T) {
	t.Parallel()
	ctx, svc, a := openEnrichFixture(t, func(*Config) {})
	want := map[model.PID]string{}
	for _, tc := range []struct {
		state  model.JobState
		reason string
		code   waxerr.Code
		why    waxerr.Reason
		body   string
	}{
		{model.JobFailed, "the disk went away", waxerr.CodeIO, "", "Analysis: the disk went away"},
		{model.JobFailed, "analyze: canceled: context canceled", waxerr.CodeCanceled, "", "Analysis: the server stopped before it finished"},
		{model.JobCrashed, "reclaimed: owner not live", "", "", "Analysis: the server stopped before it finished"},
		{model.JobCanceled, "interrupted before it finished", waxerr.CodeCanceled, "", "Analysis: the server stopped before it finished"},
		{model.JobCanceled, "canceled on request", waxerr.CodeCanceled, jobs.ReasonCancelRequested, "Analysis: it was canceled"},
	} {
		pid := model.NewPID()
		if err := svc.db.InsertJobOrigin(ctx, wdb.JobOrigin{PID: string(pid), UserID: a.ID, CreatedAtNS: 1}); err != nil {
			t.Fatal(err)
		}
		svc.Jobs.settleJobOrigin(ctx, &model.Job{PID: pid, Kind: "analyze", State: tc.state, Error: tc.reason, ErrorCode: tc.code, ErrorReason: tc.why})
		want[pid] = tc.body
	}
	rows := inboxOf(t, ctx, svc, a, "job-finished", "job-failed")
	if len(rows) != len(want) {
		t.Fatalf("rows = %+v, want one per failure", rows)
	}
	for _, r := range rows {
		_, pid, _ := parseAPIPID(r.TargetPID)
		if r.Event != "job-failed" || r.Title != "Analysis failed" || r.Body != want[pid] {
			t.Errorf("row = %+v, want the failure worded %q", r, want[pid])
		}
	}
	if origins, err := svc.db.JobOrigins(ctx); err != nil || len(origins) > 0 {
		t.Fatalf("origins = %+v (%v), want every one settled", origins, err)
	}
}

// A sweep an administrator asks for runs once: it shows as sweeping
// until it lands, and the request goes with it.
func TestHealthSweepRequestClears(t *testing.T) {
	t.Parallel()
	ctx, svc, a := openEnrichFixture(t, func(*Config) {})
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	if svc.Health.SweepDue(ctx) {
		t.Fatal("a sweep is due right after one ran")
	}
	if err := svc.Health.QueueHealthSweep(ctx, a); err != nil {
		t.Fatal(err)
	}
	if sum, err := svc.Health.SummaryFor(ctx, a); err != nil || !sum.Sweeping || !svc.Health.SweepDue(ctx) {
		t.Fatalf("after the request: sweeping %v, due %v (%v); want both", sum.Sweeping, svc.Health.SweepDue(ctx), err)
	}
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	if sum, err := svc.Health.SummaryFor(ctx, a); err != nil || sum.Sweeping || svc.Health.SweepDue(ctx) {
		t.Fatalf("after the sweep: sweeping %v, due %v (%v); want neither", sum.Sweeping, svc.Health.SweepDue(ctx), err)
	}
}

// Work that runs inside its own request, emptying the trash or applying
// an organize plan, files its end the same way a background job does.
func TestSynchronousWorkTellsTheAdministratorToo(t *testing.T) {
	t.Parallel()
	ctx, svc, a := openEnrichFixture(t, func(c *Config) { c.Roots[0].Managed = true })
	if _, err := svc.Tools.EmptyTrash(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Health.ApplyOrganize(ctx, a, "waxbin-native", nil); err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for _, r := range inboxOf(t, ctx, svc, a, "job-finished") {
		titles[r.Title] = r.Body
	}
	if !strings.HasPrefix(titles["Trash emptied"], "Trash: 0 files purged") ||
		!strings.HasPrefix(titles["Organize finished"], "Organize: 0 moved") {
		t.Fatalf("rows = %v, want the trash and the organize run", titles)
	}
}

// markers counts the kind's markers on an account's stream, those naming
// pid when one is given.
func markers(t *testing.T, ctx context.Context, svc *Library, userID, kind, pid string) int {
	t.Helper()
	evs, _, err := svc.db.EventsSince(ctx, userID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range evs {
		if e.Kind == kind && (pid == "" || e.ItemPID == pid) {
			n++
		}
	}
	return n
}

// A sweep that fails answers its request, so it neither runs again every
// minute nor reads as sweeping for good, and the summary says it failed.
// A run of failures is told once, and the next sweep that lands clears it.
func TestAFailedSweepAnswersItsRequestAndSaysSo(t *testing.T) {
	t.Parallel()
	ctx, svc, a := openEnrichFixture(t, func(*Config) {})
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.Health.QueueHealthSweep(ctx, a); err != nil {
		t.Fatal(err)
	}
	seen := markers(t, ctx, svc, a.ID, eventHealth, "")
	req := svc.Health.sweepRequest(ctx)
	svc.Health.sweeping.Store(true)
	svc.Health.sweepEnded(ctx, req, errors.New("the disk went away"))
	sum, err := svc.Health.SummaryFor(ctx, a)
	if err != nil || sum.Sweeping || !sum.SweepFailed || svc.Health.SweepDue(ctx) {
		t.Fatalf("after a failed sweep: sweeping %v, failed %v, due %v (%v); want failed alone",
			sum.Sweeping, sum.SweepFailed, svc.Health.SweepDue(ctx), err)
	}
	if n := markers(t, ctx, svc, a.ID, eventHealth, ""); n != seen+1 {
		t.Fatalf("markers = %d, want the failure told once (%d)", n, seen+1)
	}
	svc.Health.sweepEnded(ctx, "", errors.New("the disk is still gone"))
	if n := markers(t, ctx, svc, a.ID, eventHealth, ""); n != seen+1 {
		t.Fatalf("markers = %d after a second failure, want no more (%d)", n, seen+1)
	}
	// A request that fails in the same run still ends, and clients
	// reading it as sweeping have to hear so.
	if err := svc.Health.QueueHealthSweep(ctx, a); err != nil {
		t.Fatal(err)
	}
	seen = markers(t, ctx, svc, a.ID, eventHealth, "")
	svc.Health.sweeping.Store(true)
	svc.Health.sweepEnded(ctx, svc.Health.sweepRequest(ctx), errors.New("the disk is gone for good"))
	if n := markers(t, ctx, svc, a.ID, eventHealth, ""); n != seen+1 {
		t.Fatalf("markers = %d after a requested sweep failed again, want its end told (%d)", n, seen+1)
	}
	seen = markers(t, ctx, svc, a.ID, eventHealth, "")
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	if sum, err := svc.Health.SummaryFor(ctx, a); err != nil || sum.SweepFailed {
		t.Fatalf("after a sweep that landed: failed %v (%v), want cleared", sum.SweepFailed, err)
	}
	if n := markers(t, ctx, svc, a.ID, eventHealth, ""); n != seen+1 {
		t.Fatalf("markers = %d, want the landing told (%d)", n, seen+1)
	}
}

// A kind change's notice names what ran and on what, and counts what
// changed, what folded and what was not written.
func TestAKindChangeNoticeSaysWhatChanged(t *testing.T) {
	t.Parallel()
	j := Job{Kind: "set-kind", Target: &JobTargetDTO{Type: "item", PID: "bk-1", Name: "The Loose Chapters"},
		SetKind: &KindTallyDTO{Converted: []string{"bk-1"}, Absorbed: map[string]string{"tr-2": "bk-1"},
			WriteBackFailures: []WriteBackFailureDTO{{FilePID: "f", Reason: "read-only"}}}}
	if got, want := jobBody(j), "Kind change of The Loose Chapters: 1 changed, 1 folded into another item, 1 not written"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

// An unfold's notice counts what it read again and, when it could not
// read some files, points at the forced rescan that files them.
func TestAnUnfoldNoticeSaysWhatToRescan(t *testing.T) {
	t.Parallel()
	j := Job{Kind: "unfold", Unfold: &UnfoldTallyDTO{Folds: 1, Reread: 4, Skipped: 2}}
	want := "Unfold: 4 read again, 2 not reached; rescan with Re-read unchanged files to read those it can reach and mark gone ones missing"
	if got := jobBody(j); got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}
