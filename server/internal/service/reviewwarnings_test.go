package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin/inbox"
	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// sentInBy makes an entry the account's own, as its upload's would be.
func sentInBy(t *testing.T, ctx context.Context, svc *Library, e *wdb.ReviewEntry, uc *UserCtx) {
	t.Helper()
	e.UploadedBy = uc.ID
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE review_entries SET uploaded_by = ? WHERE id = ?`, uc.ID, e.ID); err != nil {
		t.Fatal(err)
	}
}

func detailOf(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) ReviewDetailDTO {
	t.Helper()
	d, err := svc.Ingest.GetReviewEntry(ctx, uc, id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// uncoverable is two tracks of one album, the second in a read-only
// library, of a release nobody has a cover of, and a match for them its
// account waits on: an approval can write neither the second's tags nor
// either's cover.
func uncoverable(t *testing.T) (f tracksFixture, member *UserCtx, e wdb.ReviewEntry) {
	t.Helper()
	f = openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "Open Cut", album: "Split Album"}, approvalTrack{title: "Shut Cut", album: "Split Album", other: true})
	if err := f.svc.Settings.LibraryReadOnlySet(f.ctx, f.uc, libraryAt(t, f.ctx, f.svc, f.other).PID, true); err != nil {
		t.Fatal(err)
	}
	_, member = memberAs(t, f.ctx, f.svc, AccountCreate{Username: "sender", UploadEnabled: true})
	e = pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "Open Cut", "Shut Cut"), f.items...)
	sentInBy(t, f.ctx, f.svc, &e, member)
	return f, member, e
}

// wantUncoverable checks an entry keeps, for each of its readers, what an
// approval of uncoverable could not do.
func wantUncoverable(t *testing.T, f tracksFixture, member *UserCtx, id string) {
	t.Helper()
	open, shut := filepath.Base(f.paths[0]), filepath.Base(f.paths[1])
	for name, uc := range map[string]*UserCtx{"the uploader": member, "an administrator": f.uc} {
		got := detailOf(t, f.ctx, f.svc, uc, id).Warnings
		for _, want := range []string{shut + ": tags not written", open + ": no cover found", shut + ": no cover found"} {
			if !hasWarning(got, want) {
				t.Errorf("%s reads %q, want %q among them", name, got, want)
			}
		}
		if slices.ContainsFunc(got, func(w string) bool { return strings.Contains(w, f.other) }) {
			t.Errorf("%s reads %q, want no server path", name, got)
		}
	}
}

// What a decision could not do is read on its entry afterwards, by its
// uploader and by an administrator, until the decision is reverted.
func TestADecisionsWarningsStayOnTheEntry(t *testing.T) {
	t.Parallel()
	f, member, e := uncoverable(t)
	_, answered, err := f.svc.Ingest.DecideReviewEntry(f.ctx, member, e.ID, "approve", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if kept := detailOf(t, f.ctx, f.svc, member, e.ID).Warnings; !slices.Equal(kept, once(answered.Warnings)) {
		t.Errorf("the entry keeps %q, want what the decision answered, %q", kept, answered.Warnings)
	}
	drainCovers(t, f.ctx, f.svc)
	wantUncoverable(t, f, member, e.ID)
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, member, e.ID); err != nil {
		t.Fatal(err)
	}
	if kept := detailOf(t, f.ctx, f.svc, member, e.ID).Warnings; len(kept) != 0 {
		t.Errorf("the reverted entry keeps %q, want nothing", kept)
	}
	if _, p := decidedEntry(t, f.ctx, f.svc, e.ID); strings.Contains(marshalJSON(p), "no cover found") {
		t.Errorf("the reverted entry still stores what the approval could not do: %s", marshalJSON(p))
	}
}

// once is s with each repeated sentence left out.
func once(s []string) []string {
	var out []string
	for _, w := range s {
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// An auto-apply answers nobody, so its entry is where its warnings are.
func TestAnAutoAppliesWarningsStayOnTheEntry(t *testing.T) {
	t.Parallel()
	f, member, e := uncoverable(t)
	var payload reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	f.svc.Ingest.autoApplyEntry(f.ctx, &e, &payload, e.BestMBID, false)
	if status, _ := decidedEntry(t, f.ctx, f.svc, e.ID); status != reviewAutoApplied {
		t.Fatalf("entry = %s, want auto-applied", status)
	}
	drainCovers(t, f.ctx, f.svc)
	wantUncoverable(t, f, member, e.ID)
	if mine, admins := coverNotices(t, f.ctx, f.svc, member), coverNotices(t, f.ctx, f.svc, f.uc); len(mine) != 1 || len(admins) != 0 {
		t.Errorf("of the missing cover the uploader is told %q and the administrator %q, want the uploader alone", mine, admins)
	}
}

// A submission that declined identification imports itself, so its entry
// is where it says what it could not add.
func TestADeclinedImportsWarningsStayOnTheEntry(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := managedUploadFixture(t)
	_, member := memberAs(t, ctx, svc, AccountCreate{Username: "sender", UploadEnabled: true})
	path := unitTrack(t, t.TempDir(), "twice", "Twice", "1")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	again := filepath.Join(t.TempDir(), "twice-again.flac")
	if err := os.WriteFile(again, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	no := false
	b, err := svc.Ingest.CreateUploadBatch(ctx, member, UploadBatchCreateParams{Grouping: groupingAlbum, MediaType: "music", Identify: &no})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, again} {
		uploadPathAsking(t, ctx, svc, member, p, false, b.ID)
	}
	done, err := svc.Ingest.CompleteUploadBatch(ctx, member, b.ID)
	if err != nil || len(done.ReviewEntryIDs) != 1 {
		t.Fatalf("the album opened %v (%v), want one entry", done.ReviewEntryIDs, err)
	}
	id := done.ReviewEntryIDs[0]
	if status, _ := decidedEntry(t, ctx, svc, id); status != reviewAsIs {
		t.Fatalf("entry = %s, want it imported", status)
	}
	for name, uc := range map[string]*UserCtx{"the uploader": member, "an administrator": admin} {
		got := detailOf(t, ctx, svc, uc, id).Warnings
		if len(got) != 1 || !strings.HasSuffix(got[0], ": already in the library; nothing was added") {
			t.Errorf("%s reads %q, want the file sent twice named", name, got)
		}
	}
}

// An administrator deciding somebody's upload is answered every sentence,
// and the entry keeps the ones its uploader may read, whoever reads it.
func TestAStoredWarningLeavesOutWhatTheUploaderMayNotRead(t *testing.T) {
	t.Parallel()
	c := newCopyReach(t)
	if err := c.svc.Settings.LibraryReadOnlySet(c.ctx, c.admin, apiPID(PrefixLibrary, model.PID(c.other.PID)), true); err != nil {
		t.Fatal(err)
	}
	e := pendingMatch(t, c.ctx, c.svc, candidateOver(approvedRelease, approvedGroup, "Reach", "Twin"), c.item)
	_, p := decidedEntry(t, c.ctx, c.svc, e.ID)
	p.Tracks = append(p.Tracks, reviewTrackDoc{Path: "twin.flac", Title: "Twin", Held: true})
	if ok, err := c.svc.db.SwapReviewPayload(c.ctx, e.ID, e.Payload, marshalJSON(p)); err != nil || !ok {
		t.Fatalf("payload swap = %v, %v", ok, err)
	}
	sentInBy(t, c.ctx, c.svc, &e, c.bob)
	_, answered, err := c.svc.Ingest.DecideReviewEntry(c.ctx, c.admin, e.ID, "approve", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Base(string(c.copy.Path))
	if !hasWarning(answered.Warnings, other+": tags not written") || !hasWarning(answered.Warnings, other+" is in a read-only library") {
		t.Fatalf("the administrator was answered %q, want the copy named", answered.Warnings)
	}
	// The album's id stayed off his own file for the copy's sake.
	want := []string{
		"twin.flac: already in the library; nothing was added",
		"The Release" + idsOut + "it failed on a file in a library you are not granted",
	}
	for name, uc := range map[string]*UserCtx{"the uploader": c.bob, "an administrator": c.admin} {
		if got := detailOf(t, c.ctx, c.svc, uc, e.ID).Warnings; !slices.Equal(got, want) {
			t.Errorf("%s reads %q, want %q, the copy left out", name, got, want)
		}
	}
}

// A failure's own text is worded apart for an uploader who is not the one
// deciding, and once where they are one or the uploader is gone.
func TestAFailuresTextIsWordedForEachReader(t *testing.T) {
	t.Parallel()
	c := newCopyReach(t)
	failure := fmt.Errorf("writing %s: permission denied", c.copy.Path)
	mine := fmt.Errorf("writing %s: permission denied", c.primary.Path)
	worded := func(decider *UserCtx, uploader string, err error) decisionWarning {
		return c.svc.Ingest.errorWarning(c.svc.Ingest.decisionReadersOf(c.ctx, decider, &wdb.ReviewEntry{UploadedBy: uploader}), "a: ", err)
	}
	if w := worded(c.admin, c.bob.ID, failure); w.said != "a: "+failure.Error() || w.kept != "a: it failed on a file in a library you are not granted" {
		t.Errorf("a file the uploader may not see = %+v", w)
	}
	if w := worded(nil, c.bob.ID, mine); strings.Contains(w.kept, " /") || !strings.Contains(w.kept, filepath.Base(string(c.primary.Path))) {
		t.Errorf("the uploader's own file = %+v, want it named without the server's path", w)
	}
	// An uploader deciding their own is answered what the entry keeps.
	if w := worded(c.bob, c.bob.ID, failure); w.said != w.kept || w.kept != "a: it failed on a file in a library you are not granted" {
		t.Errorf("their own decision, over a file they may not see = %+v", w)
	}
	if w := worded(c.bob, c.bob.ID, mine); w.said != w.kept || strings.Contains(w.said, " /") || !strings.Contains(w.said, filepath.Base(string(c.primary.Path))) {
		t.Errorf("their own decision, over their own file = %+v, want it named without the server's path", w)
	}
	for name, uploader := range map[string]string{"nobody's": "", "a deleted account's": "us-gone", "the decider's own": c.admin.ID} {
		if w := worded(c.admin, uploader, failure); w.said != w.kept {
			t.Errorf("%s entry = %+v, want one text", name, w)
		}
	}
}

// A decision tried again after a failure keeps what the first try's
// landing said, which the second has nothing to say of.
func TestARetriedDecisionKeepsWhatItsLandingSaid(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	held := unitTrack(t, dir, "held", "Held One", "1")
	uploadPathAsking(t, ctx, svc, uc, held, false, "")
	id := pendingUnit(t, ctx, svc, uc, held, unitTrack(t, dir, "other", "Other Two", "2"))
	failingApply(svc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err == nil {
		t.Fatal("the first attempt stood, want it stopped by the failing move")
	}
	if got := detailOf(t, ctx, svc, uc, id).Warnings; len(got) != 0 {
		t.Errorf("the pending entry reads %q, want nothing: no decision stands", got)
	}
	svc.Ingest.applyImportHook = nil
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"held.flac: already in the library; nothing was added"}
	if got := detailOf(t, ctx, svc, uc, id).Warnings; !slices.Equal(got, want) {
		t.Errorf("the entry reads %q, want %q", got, want)
	}
}

// What a first try could not write and the second did is no warning.
func TestARetriedDecisionDropsWhatItManaged(t *testing.T) {
	t.Parallel()
	f, member, e := uncoverable(t)
	var fail atomic.Bool
	fail.Store(true)
	f.svc.Ingest.appliedWriteHook = func() error {
		if fail.Load() {
			return errors.New("the database is full")
		}
		return nil
	}
	if _, first, err := f.svc.Ingest.DecideReviewEntry(f.ctx, member, e.ID, "approve", "", "", nil); err == nil || !hasWarning(first.Warnings, "tags not written") {
		t.Fatalf("first try = %v, %q; want it to fail having missed a file's tags", err, first.Warnings)
	}
	fail.Store(false)
	if err := f.svc.Settings.LibraryReadOnlySet(f.ctx, f.uc, libraryAt(t, f.ctx, f.svc, f.other).PID, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, member, e.ID, "approve", "", "", nil); err != nil {
		t.Fatal(err)
	}
	got := paidWarnings(t, f.ctx, f.svc, e.ID)
	if hasWarning(got, "tags not written") || !hasWarning(got, "no cover found") {
		t.Errorf("the entry reads %q, want the covers alone: the tags went in", got)
	}
}

// failedBest uploads "Quiet Wire" for a member asking to take its best
// match, whose import fails on a file it names by its path, and answers
// the entry the failure leaves waiting.
func failedBest(t *testing.T) (ctx context.Context, svc *Library, member *UserCtx, id string) {
	t.Helper()
	var root string
	ctx, svc, _ = managedUploadFixtureWith(t, func(cfg *Config) {
		cfg.MatchSource = bestReleases{}
		root = cfg.Roots[0].Path
	})
	_, member = memberAs(t, ctx, svc, AccountCreate{Username: "sender", UploadEnabled: true})
	svc.Ingest.applyImportHook = func(_ context.Context, plan *inbox.Plan) (*inbox.Report, error) {
		a := plan.Actions[0]
		return &inbox.Report{Failures: []inbox.Failure{{
			Src: a.Src, Err: fmt.Sprintf("inbox.Apply: writing %s: unexpected end of file", filepath.Join(root, "Hold Steady State", "quiet.mp3")),
		}}}, nil
	}
	id = sendForBest(t, ctx, svc, member)
	waitFor(t, func() bool {
		svc.Ingest.DrainMatchQueue(ctx)
		e, err := svc.db.ReviewEntryByID(ctx, id)
		return err == nil && !e.Identifying
	}, "the upload should be identified")
	d := detailOf(t, ctx, svc, member, id)
	if d.Status != reviewPending {
		t.Fatalf("entry = %s, want it left waiting", d.Status)
	}
	if !strings.Contains(d.ApplyFailed, "unexpected end of file") || strings.Contains(d.ApplyFailed, root) || strings.Contains(d.ApplyFailed, "inbox.Apply") {
		t.Fatalf("the entry says %q, want why the match was not applied, in plain words and with no server path", d.ApplyFailed)
	}
	svc.Ingest.applyImportHook = nil
	return ctx, svc, member, id
}

// An auto-apply that failed says why on the entry it leaves waiting, until
// a new search or a decision.
func TestAnAutoApplyThatFailedSaysWhyOnTheEntry(t *testing.T) {
	t.Parallel()
	decide := func(action string) func(*testing.T, context.Context, *Library, *UserCtx, string) {
		return func(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) {
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, action, "", "", nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, clear := range map[string]func(*testing.T, context.Context, *Library, *UserCtx, string){
		"a new search": func(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) {
			if _, err := svc.Ingest.ReidentifyEntry(ctx, uc, id, ReviewOverrideDTO{Title: "Quiet Wire"}); err != nil {
				t.Fatal(err)
			}
		},
		"an approval": decide("approve"),
		"a skip reopened": func(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) {
			decide("skip")(t, ctx, svc, uc, id)
			if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc, id := failedBest(t)
			clear(t, ctx, svc, uc, id)
			if got := detailOf(t, ctx, svc, uc, id).ApplyFailed; got != "" {
				t.Errorf("after %s the entry still says %q", name, got)
			}
			if _, p := decidedEntry(t, ctx, svc, id); strings.Contains(marshalJSON(p), "unexpected end of file") {
				t.Errorf("after %s the entry still stores the failure: %s", name, marshalJSON(p))
			}
		})
	}
}

// The cause of an internal failure is for the log: the entry says only that
// there was one, as a decision somebody makes does.
func TestAnApplyAnInternalErrorStoppedDoesNotShowIt(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := managedUploadFixtureWith(t, func(cfg *Config) { cfg.MatchSource = bestReleases{} })
	_, member := memberAs(t, ctx, svc, AccountCreate{Username: "sender", UploadEnabled: true})
	svc.Ingest.appliedWriteHook = func() error { return errors.New("database is locked (5) (SQLITE_BUSY)") }
	id := sendForBest(t, ctx, svc, member)
	waitFor(t, func() bool {
		svc.Ingest.DrainMatchQueue(ctx)
		e, err := svc.db.ReviewEntryByID(ctx, id)
		return err == nil && !e.Identifying
	}, "the upload should be identified")
	if d := detailOf(t, ctx, svc, member, id); d.Status != reviewPending || d.ApplyFailed != "an internal error stopped it" {
		t.Errorf("entry = %s saying %q, want it waiting and naming no cause", d.Status, d.ApplyFailed)
	}
}

// An apply that waits for a busy catalog has not failed, and tells what it
// imported once it goes.
func TestAnApplyThatWaitedIsNoFailureAndTellsItsImport(t *testing.T) {
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) { cfg.MatchSource = bestReleases{} })
	var busy atomic.Bool
	id := waitingBest(t, ctx, svc, uc, &busy)
	if got := detailOf(t, ctx, svc, uc, id).ApplyFailed; got != "" {
		t.Errorf("the waiting entry says %q failed, want nothing", got)
	}
	retryNow(t, ctx, svc, &busy, id)
	if status, _ := decidedEntry(t, ctx, svc, id); status != reviewAutoApplied {
		t.Fatalf("entry = %s, want auto-applied", status)
	}
	if rows := eventRows(t, ctx, svc, uc, "import-completed"); len(rows) != 1 || rows[0].TargetPID != id {
		t.Errorf("import rows = %+v, want one naming the entry", rows)
	}
}

// An import that applied itself and could not do everything is an unread
// row of its own for whoever sent it in, saying how much; the
// administrators' row folds as ever.
func TestAnIncompleteImportIsUnread(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newAdminFixture(t)
	for name, tc := range map[string]struct {
		status string
		notify func(*wdb.ReviewEntry)
		says   string
	}{
		"identified": {reviewAutoApplied, func(e *wdb.ReviewEntry) { svc.Ingest.notifyIdentified(ctx, e.ID) }, "was identified and added to the library."},
		"declined":   {reviewAsIs, func(e *wdb.ReviewEntry) { svc.Ingest.notifyImported(ctx, e) }, "was added to the library with the tags it arrived with."},
	} {
		t.Run(name, func(t *testing.T) {
			user := otherAccount(t, ctx, svc, "sender-"+name)
			if err := svc.Integrations.ClearNotifications(ctx, admin); err != nil {
				t.Fatal(err)
			}
			send := func(title, payload string) string {
				e := wdb.ReviewEntry{
					ID: newReviewID(), Kind: reviewKindImport, Status: tc.status, MediaType: "music",
					Origin: reviewOriginUpload, UploadedBy: user.ID, Title: title, BestTitle: title, Payload: payload,
					TrackCount: 1, CreatedAtNS: time.Now().UnixNano(),
				}
				if err := svc.db.InsertReviewEntry(ctx, e); err != nil {
					t.Fatal(err)
				}
				tc.notify(&e)
				return e.ID
			}
			send("Whole", `{"tracks":[],"candidates":[]}`)
			two := send("Partly", `{"tracks":[],"candidates":[],"warnings":["a.flac: tags not written: permission denied","a.flac: no cover found for the release; it keeps the cover it had"]}`)
			one := send("Nearly", `{"tracks":[],"candidates":[],"warnings":["b.flac: tags not written: permission denied"]}`)
			rows := eventRows(t, ctx, svc, user, "import-completed")
			if len(rows) != 3 {
				t.Fatalf("the uploader's rows = %+v, want one for the whole import and one for each other", rows)
			}
			for _, r := range rows {
				switch r.TargetPID {
				case two, one:
					count := "2 things could not be done"
					if r.TargetPID == one {
						count = "1 thing could not be done"
					}
					if !r.ReadAt.IsZero() || r.Count != 1 || !strings.Contains(r.Body, tc.says) || !strings.Contains(r.Body, count) {
						t.Errorf("row = %+v, want it unread, saying %q and %q", r, tc.says, count)
					}
				default:
					if r.ReadAt.IsZero() || strings.Contains(r.Body, "could not be done") {
						t.Errorf("the whole import's row = %+v, want it read", r)
					}
				}
			}
			if rows := eventRows(t, ctx, svc, admin, "import-completed"); len(rows) != 1 || rows[0].Count != 3 || strings.Contains(rows[0].Body, "could not be done") {
				t.Errorf("the administrator's rows = %+v, want one counting 3", rows)
			}
		})
	}
}

// declinedBatch sends files from one folder as one album that declined
// identification, and answers its entry, which has tried to import itself.
func declinedBatch(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, media, folder string, paths ...string) string {
	t.Helper()
	no := false
	b, err := svc.Ingest.CreateUploadBatch(ctx, uc, UploadBatchCreateParams{Grouping: groupingAlbum, MediaType: media, Identify: &no})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		uploadPathIn(t, ctx, svc, uc, p, media, false, b.ID, folder)
	}
	done, err := svc.Ingest.CompleteUploadBatch(ctx, uc, b.ID)
	if err != nil || len(done.ReviewEntryIDs) != 1 {
		t.Fatalf("the album opened %v (%v), want one entry", done.ReviewEntryIDs, err)
	}
	return done.ReviewEntryIDs[0]
}

// A book's chapters sent one by one land as its parts, which is no
// shortfall: the uploader's one row of imports folds, read, and no entry
// holds a warning.
func TestADeclinedLaterChapterIsNoShortfall(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := managedUploadFixture(t)
	_, member := memberAs(t, ctx, svc, AccountCreate{Username: "sender", UploadEnabled: true})
	dir := t.TempDir()
	first := declinedBatch(t, ctx, svc, member, "audiobook", "Ann Author/Unit Book", bookPart(t, dir, "chapter-01", "Chapter 01", "1"))
	second := declinedBatch(t, ctx, svc, member, "audiobook", "Ann Author/Unit Book", bookPart(t, dir, "chapter-02", "Chapter 02", "2"))
	if a, b := landedBook(t, ctx, svc, first).PID, landedBook(t, ctx, svc, second).PID; a != b {
		t.Fatalf("the chapters landed on %s and %s, want one book", a, b)
	}
	if got := detailOf(t, ctx, svc, member, second).Warnings; len(got) != 0 {
		t.Errorf("the second chapter's entry reads %q, want nothing: it landed as it should", got)
	}
	rows := eventRows(t, ctx, svc, member, "import-completed")
	if len(rows) != 1 || rows[0].Count != 2 || rows[0].ReadAt.IsZero() || strings.Contains(rows[0].Body, "could not be done") {
		t.Errorf("the uploader's rows = %+v, want one counting 2, read", rows)
	}
}

// A file the library held already is said once, whatever else the
// decision would have done to it.
func TestAHeldFileIsSaidOnce(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	held := unitTrack(t, dir, "held", "Held One", "1")
	uploadPathAsking(t, ctx, svc, uc, held, false, "")
	id := pendingUnit(t, ctx, svc, uc, held, unitTrack(t, dir, "other", "Other Two", "2"))
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "unofficial", "", "", nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"held.flac: already in the library; nothing was added"}
	if got := detailOf(t, ctx, svc, uc, id).Warnings; !slices.Equal(got, want) {
		t.Errorf("the entry reads %q, want %q", got, want)
	}
}

// A submission that declined identification and could not import says why
// on the entry it leaves waiting, until a decision.
func TestADeclinedImportThatFailedSaysWhyOnTheEntry(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := managedUploadFixture(t)
	_, member := memberAs(t, ctx, svc, AccountCreate{Username: "sender", UploadEnabled: true})
	dir := t.TempDir()
	first := declinedBatch(t, ctx, svc, member, "music", "", unitTrack(t, dir, "one", "One", "1"))
	_, p := decidedEntry(t, ctx, svc, first)
	it, err := svc.lib.Get(ctx, model.PID(p.Tracks[0].PID))
	if err != nil {
		t.Fatal(err)
	}
	// Another file stands where the second track goes.
	place := filepath.Join(filepath.Dir(string(it.Path)), strings.NewReplacer("1", "2", "One", "Two").Replace(filepath.Base(string(it.Path))))
	if err := os.WriteFile(place, []byte("not this track"), 0o644); err != nil {
		t.Fatal(err)
	}
	id := declinedBatch(t, ctx, svc, member, "music", "", unitTrack(t, dir, "two", "Two", "2"))
	d := detailOf(t, ctx, svc, member, id)
	if want := "two.flac: destination already exists in the library"; d.Status != reviewPending || d.ApplyFailed != want {
		t.Fatalf("entry = %s saying %q, want it waiting and saying %q", d.Status, d.ApplyFailed, want)
	}
	if err := os.Remove(place); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, member, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, p := decidedEntry(t, ctx, svc, id); p.ApplyFailed != "" {
		t.Errorf("the decided entry still stores %q", p.ApplyFailed)
	}
}

// A declined submission that meets a read-only server says so. One that
// waits as a duplicate already says that beside its track.
func TestADeclinedImportNobodyTriedSaysWhatItsEntryDoesNot(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := managedUploadFixture(t)
	_, member := memberAs(t, ctx, svc, AccountCreate{Username: "sender", UploadEnabled: true})
	path := unitTrack(t, t.TempDir(), "one", "One", "1")
	declinedBatch(t, ctx, svc, member, "music", "", path)
	twice := declinedBatch(t, ctx, svc, member, "music", "", path)
	if d := detailOf(t, ctx, svc, member, twice); d.Status != reviewPending || d.DuplicateCount != 1 || d.Tracks[0].Duplicate == nil || d.ApplyFailed != "" {
		t.Errorf("the duplicate = %+v, want it waiting, its warning on its track alone", d)
	}
	shut, err := svc.Ingest.openReviewEntry(ctx, wdb.ReviewEntry{
		Kind: reviewKindImport, MediaType: "music", Origin: reviewOriginUpload, UploadedBy: member.ID, Title: "Shut Out",
	}, reviewPayload{}, false)
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := svc.Settings.AdminSettingsPut(ctx, admin, AdminSettingsChange{ReadOnly: &yes}); err != nil {
		t.Fatal(err)
	}
	svc.Ingest.importDeclinedEntry(ctx, shut)
	if d := detailOf(t, ctx, svc, member, shut); d.Status != reviewPending || d.ApplyFailed != "the server is in read-only mode" {
		t.Errorf("entry = %s saying %q, want it waiting and saying the server is read-only", d.Status, d.ApplyFailed)
	}
}
