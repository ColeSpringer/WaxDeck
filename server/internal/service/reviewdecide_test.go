package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/inbox"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/scan"
	"github.com/colespringer/waxdeck/fixtures"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxflow"
	"github.com/colespringer/waxflow/container"
)

// decidedEntry reads an entry and its payload back.
func decidedEntry(t *testing.T, ctx context.Context, svc *Library, id string) (string, reviewPayload) {
	t.Helper()
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var p reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &p); err != nil {
		t.Fatal(err)
	}
	return e.Status, p
}

// Two decisions of one entry never run at once: the second hears the
// first is still at it, and the first's record stands. Without that
// the second moved the files first, and the first, failing on files no
// longer staged, wrote its stale record over the second's.
func TestASecondDecisionOfAnEntryWaitsForTheFirst(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	_, id := pendingUploadEntry(t, ctx, svc, uc)
	planning, release := make(chan struct{}), make(chan struct{})
	var plans atomic.Int32
	svc.Ingest.planUnitHook = func(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error) {
		if plans.Add(1) == 1 {
			close(planning)
			<-release
		}
		return svc.lib.ImportAcquiredUnit(ctx, files, kind, meta)
	}
	first := make(chan error, 1)
	go func() {
		_, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
		first <- err
	}()
	<-planning
	_, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	close(release)
	if KindOf(err) != KindConflict {
		t.Errorf("a second decision while the first runs = %v, want a conflict", err)
	}
	if err := <-first; err != nil {
		t.Fatalf("the first decision: %v", err)
	}
	status, p := decidedEntry(t, ctx, svc, id)
	if status != reviewAsIs || p.Tracks[0].PID == "" {
		t.Fatalf("entry after both = %s with track pid %q, want it as-is with its item", status, p.Tracks[0].PID)
	}
}

// Nothing else changes an entry while a decision of it runs: not a
// revert, a new search, or discarding its upload, whose staged file the
// decision is moving.
func TestAnEntryBeingDecidedTakesNoOtherChange(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	up, id := pendingUploadEntry(t, ctx, svc, uc)
	svc.Ingest.deciding.Store(id, struct{}{})
	busy := func(what string, err error) {
		t.Helper()
		if KindOf(err) != KindConflict || !strings.Contains(err.Error(), "being decided") {
			t.Errorf("%s while the entry is being decided = %v, want a conflict saying so", what, err)
		}
	}
	_, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "skip", "", "", nil)
	busy("a decision", err)
	_, _, err = svc.Ingest.RevertReviewEntry(ctx, uc, id)
	busy("a revert", err)
	_, err = svc.Ingest.ReidentifyEntry(ctx, uc, id, ReviewOverrideDTO{Title: "Other"})
	busy("a new search", err)
	busy("discarding the upload", svc.Ingest.DeleteUpload(ctx, uc, up.ID))

	if status, _ := decidedEntry(t, ctx, svc, id); status != reviewPending {
		t.Fatalf("entry status = %s, want it still pending", status)
	}
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatalf("the upload is gone: %v", err)
	}
	if _, err := os.Stat(svc.Ingest.uploadFinalPath(row)); err != nil {
		t.Fatalf("the staged file is gone: %v", err)
	}
}

// A decision the client walks away from midway still finishes: its
// files are moved and recorded, rather than left landed under an entry
// that says they never did.
func TestADecisionOutlivesTheClientThatAskedForIt(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	up, id := pendingUploadEntry(t, ctx, svc, uc)
	request, hangUp := context.WithCancel(ctx)
	defer hangUp()
	svc.Ingest.planUnitHook = func(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error) {
		hangUp()
		return svc.lib.ImportAcquiredUnit(ctx, files, kind, meta)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(request, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatalf("decision whose client went away: %v", err)
	}
	status, p := decidedEntry(t, ctx, svc, id)
	if status != reviewAsIs || p.Tracks[0].PID == "" {
		t.Fatalf("entry = %s with track pid %q, want it as-is with its item", status, p.Tracks[0].PID)
	}
	if row, err := svc.db.UploadByID(ctx, up.ID); err != nil || row.State != uploadImported {
		t.Fatalf("upload after the decision = %+v, %v; want it imported", row, err)
	}
}

// unitTrack is a FLAC of one album, "Unit Album" by Unit Band.
func unitTrack(t *testing.T, dir, name, title, track string) string {
	t.Helper()
	paths, err := fixtures.Generate(dir, fixtures.Spec{
		Name: name, Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": title, "ARTIST": "Unit Band", "ALBUMARTIST": "Unit Band",
			"ALBUM": "Unit Album", "TRACKNUMBER": track},
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths[0]
}

// uploadPathAsking sends a music file whole and completes it, in a
// batch when batchID is set.
func uploadPathAsking(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, path string, identify bool, batchID string) UploadDTO {
	t.Helper()
	return uploadPathAs(t, ctx, svc, uc, path, "music", identify, batchID)
}

// uploadPathAs is uploadPathAsking for a file of the given media type.
func uploadPathAs(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, path, media string, identify bool, batchID string) UploadDTO {
	t.Helper()
	return uploadPathIn(t, ctx, svc, uc, path, media, identify, batchID, "")
}

// uploadPathIn is uploadPathAs for a batch member sent from a folder.
func uploadPathIn(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, path, media string, identify bool, batchID, batchPath string) UploadDTO {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	up, err := svc.Ingest.CreateUpload(ctx, uc, UploadCreateParams{
		FileName: filepath.Base(path), SizeBytes: int64(len(data)), MediaType: media,
		Identify: &identify, BatchID: batchID, BatchPath: batchPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ingest.AppendUploadData(ctx, uc, up.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	done, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	return done
}

// pendingUnit uploads files as one album that asks to be identified, so
// they wait in one entry for a decision, and answers the entry's id.
func pendingUnit(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, paths ...string) string {
	t.Helper()
	return pendingUnitOf(t, ctx, svc, uc, "music", paths...)
}

// pendingUnitOf is pendingUnit for files of the given media type.
func pendingUnitOf(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, media string, paths ...string) string {
	t.Helper()
	return pendingUnitIn(t, ctx, svc, uc, media, "", paths...)
}

// pendingUnitIn is pendingUnitOf for files sent from one folder. The
// entry's picture is read before it answers.
func pendingUnitIn(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, media, folder string, paths ...string) string {
	t.Helper()
	done := completedBatch(t, ctx, svc, uc, groupingAlbum, media, folder, paths...)
	if len(done.ReviewEntryIDs) != 1 {
		t.Fatalf("the album opened %d entries, want one", len(done.ReviewEntryIDs))
	}
	svc.Ingest.fillEntryPictures(ctx, done.ReviewEntryIDs)
	return done.ReviewEntryIDs[0]
}

// completedBatch sends files from one folder as a batch grouped as
// grouping that asks to be identified, and completes it. The entries'
// pictures are read off the call.
func completedBatch(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, grouping, media, folder string, paths ...string) UploadBatchDTO {
	t.Helper()
	yes := true
	b, err := svc.Ingest.CreateUploadBatch(ctx, uc, UploadBatchCreateParams{Grouping: grouping, MediaType: media, Identify: &yes})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		uploadPathIn(t, ctx, svc, uc, p, media, true, b.ID, folder)
	}
	done, err := svc.Ingest.CompleteUploadBatch(ctx, uc, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	return done
}

// failingPlan makes an import's plan fail.
func failingPlan(svc *Library) {
	svc.Ingest.planUnitHook = func(context.Context, []waxbin.AcquiredFile, model.Kind, waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error) {
		return nil, errors.New("the library went away")
	}
}

// failingApply makes an import's move fail before any file lands.
func failingApply(svc *Library) {
	svc.Ingest.applyImportHook = func(context.Context, *inbox.Plan) (*inbox.Report, error) {
		return &inbox.Report{}, errors.New("the library went away")
	}
}

// landingFirstOnly makes an import's move fail once the first file it
// lands is in.
func landingFirstOnly(svc *Library) {
	svc.Ingest.applyImportHook = func(ctx context.Context, plan *inbox.Plan) (*inbox.Report, error) {
		first := *plan
		first.Actions = nil
		for _, a := range plan.Actions {
			if a.Outcome == inbox.OutcomeImport {
				first.Actions = []inbox.Action{a}
				break
			}
		}
		rep, err := svc.lib.ApplyImport(ctx, &first)
		if err != nil {
			return rep, err
		}
		return rep, errors.New("the library went away")
	}
}

// A bulk decision reports an entry's warnings only beside a decision
// that stood, as a single decide does: a file that landed before a
// later one failed says nothing about a decision there was not.
func TestABulkOutcomeThatFailedCarriesNoWarnings(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	held := unitTrack(t, dir, "held", "Held One", "1")
	uploadPathAsking(t, ctx, svc, uc, held, false, "")
	id := pendingUnit(t, ctx, svc, uc, held, unitTrack(t, dir, "other", "Other Two", "2"))
	// The held file found held, then the move fails.
	failingApply(svc)
	out := svc.Ingest.DecideReviewBulk(ctx, uc, []string{id}, "as-is")
	if len(out) != 1 || out[0].OK {
		t.Fatalf("bulk outcome = %+v, want the entry failed", out)
	}
	if len(out[0].Warnings) > 0 {
		t.Fatalf("failed outcome warnings = %q, want none", out[0].Warnings)
	}
}

// flacTagged is a FLAC whose audio is name's, under the given tags: two
// calls with one name and other tags make one recording labelled twice.
func flacTagged(t *testing.T, name string, tags map[string]string) string {
	t.Helper()
	paths, err := fixtures.Generate(t.TempDir(), fixtures.Spec{
		Name: name, Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: tags,
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths[0]
}

// stagedStill fails unless an upload's session is still staged with its
// file on disk.
func stagedStill(t *testing.T, ctx context.Context, svc *Library, uploadID string) {
	t.Helper()
	row, err := svc.db.UploadByID(ctx, uploadID)
	if err != nil {
		t.Fatalf("the upload is gone: %v", err)
	}
	if row.State != uploadStaged {
		t.Fatalf("upload state = %q, want it still staged", row.State)
	}
	if _, err := os.Stat(svc.Ingest.uploadFinalPath(row)); err != nil {
		t.Fatalf("the staged file is gone: %v", err)
	}
}

// The library's copy of a recording does not make a file of it "held"
// when the file's tags send it to another item's place: that place is
// taken by someone else, so the decision is refused and the bytes kept.
func TestAFileWhosePlaceAnotherItemTakesIsNotHeld(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	held := map[string]string{"TITLE": "Ten Held", "ARTIST": "Ten Band", "ALBUM": "Ten Album", "TRACKNUMBER": "1"}
	taken := map[string]string{"TITLE": "Ten Taken", "ARTIST": "Ten Band", "ALBUM": "Ten Album", "TRACKNUMBER": "2"}
	uploadPathAsking(t, ctx, svc, uc, flacTagged(t, "tenaudio", held), false, "")
	uploadPathAsking(t, ctx, svc, uc, flacTagged(t, "tenother", taken), false, "")

	up := uploadPathAsking(t, ctx, svc, uc, flacTagged(t, "tenaudio", taken), true, "")
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.DuplicatePID == "" {
		t.Fatal("the relabelled recording arrived as no duplicate")
	}
	_, _, err = svc.Ingest.DecideReviewEntry(ctx, uc, row.ReviewEntryID, "as-is", "", "", nil)
	if KindOf(err) != KindConflict || !strings.Contains(err.Error(), `"Ten Taken"`) {
		t.Fatalf("decision = %v, want a conflict naming the item that takes the place", err)
	}
	stagedStill(t, ctx, svc, up.ID)
}

// A refusal names the item holding a place only to an uploader who may
// see it: one granted another library alone hears that the place is
// taken, never by what.
func TestATakenPlaceNamesItsItemOnlyToWhoMaySeeIt(t *testing.T) {
	ctx, svc, admin := managedUploadFixture(t, Root{Name: "other", Path: t.TempDir()})
	tags := map[string]string{"TITLE": "Eleven Taken", "ARTIST": "Eleven Band", "ALBUM": "Eleven Album", "TRACKNUMBER": "1"}
	uploadPathAsking(t, ctx, svc, admin, flacTagged(t, "elevenother", tags), false, "")
	for _, c := range []struct {
		lib   string
		named bool
	}{{"lib", true}, {"other", false}} {
		uc := grantedUploader(t, ctx, svc, "granted-"+c.lib, c.lib)
		up := uploadPathAsking(t, ctx, svc, uc, flacTagged(t, "elevenaudio", tags), true, "")
		row, err := svc.db.UploadByID(ctx, up.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = svc.Ingest.DecideReviewEntry(ctx, uc, row.ReviewEntryID, "as-is", "", "", nil)
		if KindOf(err) != KindConflict || strings.Contains(err.Error(), `"Eleven Taken"`) != c.named {
			t.Errorf("granted %s: decision = %v, want a conflict naming the holder %v", c.lib, err, c.named)
		}
		stagedStill(t, ctx, svc, up.ID)
	}
}

// Two files of one unit that would take one place are refused before
// either lands, each named, and both stay staged for another try.
func TestTwoFilesOfAUnitForOnePlaceAreRefusedBeforeEitherLands(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnit(t, ctx, svc, uc, unitTrack(t, dir, "twin-a", "Twin", "1"), unitTrack(t, dir, "twin-b", "Twin", "1"))
	_, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if KindOf(err) != KindConflict || !strings.Contains(err.Error(), "twin-a.flac") || !strings.Contains(err.Error(), "twin-b.flac") {
		t.Fatalf("decision = %v, want a conflict naming both files", err)
	}
	if status, p := decidedEntry(t, ctx, svc, id); status != reviewPending || anyLanded(p.Tracks) {
		t.Fatalf("entry = %s with %+v, want it pending with nothing landed", status, p.Tracks)
	}
}

// The holder counts only in the library the file would enter: one whose
// copy of the recording plays from another library leaves a taken place
// a refusal, and the bytes staged.
func TestAHolderInAnotherLibraryDoesNotHoldAFile(t *testing.T) {
	other := t.TempDir()
	ctx, svc, uc := managedUploadFixture(t, Root{Name: "other", Path: other})
	tags := map[string]string{"TITLE": "Seventy", "ARTIST": "Seventy Band", "ALBUM": "Seventy Album", "TRACKNUMBER": "1"}
	// Another recording under these tags takes their place in the
	// managed library.
	uploadPathAsking(t, ctx, svc, uc, flacTagged(t, "seventy-other", tags), false, "")
	// The recording itself plays from the other library.
	recording := flacTagged(t, "seventy", tags)
	raw, err := os.ReadFile(recording)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "seventy.flac"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	root, _ := rootAt(svc, other)
	scanPID, err := svc.lib.StartScan(ctx, waxbin.ScanRequest{LibraryPID: model.PID(root.PID)})
	if err != nil {
		t.Fatal(err)
	}
	waitForJob(t, ctx, svc, scanPID)

	up := uploadPathAsking(t, ctx, svc, uc, recording, true, "")
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.DuplicatePID == "" {
		t.Fatal("the recording arrived as no duplicate of the other library's")
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, row.ReviewEntryID, "as-is", "", "", nil); KindOf(err) != KindConflict {
		t.Fatalf("decision = %v, want a conflict over the taken place", err)
	}
	stagedStill(t, ctx, svc, up.ID)
}

// Only a place a cataloged file takes can mean the library already has
// a file where it would go; a file with no place, one a failed check
// stopped, or a place an uncataloged file takes is refused whatever the
// library holds.
func TestOnlyATakenPlaceCanHoldAFile(t *testing.T) {
	cataloged := &inbox.Occupant{Path: "/lib/a.flac", FilePID: "01JZX5N8QW3F4V9T2B7KDFILE00", ItemPID: "01JZX5N8QW3F4V9T2B7KDITEM00"}
	for _, c := range []struct {
		code     inbox.HoldCode
		occupant *inbox.Occupant
		want     bool
	}{
		{inbox.HoldExists, cataloged, true},
		{inbox.HoldOccupiedCase, cataloged, true},
		{inbox.HoldExists, &inbox.Occupant{Path: "/lib/a.flac"}, false},
		{inbox.HoldNoDestination, nil, false},
		{inbox.HoldDedupFailed, nil, false},
		{inbox.HoldCollisionCheck, &inbox.Occupant{Path: "/lib/a.flac"}, false},
		{inbox.HoldBook, &inbox.Occupant{StagedSrc: "/staging/2.flac"}, false},
		{inbox.HoldUnreadable, nil, false},
	} {
		a := &inbox.Action{Outcome: inbox.OutcomeQuarantine, Code: c.code, Occupant: c.occupant}
		if got := takenPlace(a) != nil; got != c.want {
			t.Errorf("takenPlace(%s, %+v) = %v, want %v", c.code, c.occupant, got, c.want)
		}
	}
}

// An upload is a duplicate only of what the library still holds: once
// the item an earlier copy of these bytes joined is deleted, the same
// bytes arrive as no one's, before the transfer and after it.
func TestAnUploadDuplicatesNothingTheLibraryNoLongerHolds(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	path := flacTagged(t, "eleven", map[string]string{"TITLE": "Eleven", "ARTIST": "Eleven Band", "ALBUM": "Eleven Album"})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	send := func() UploadDTO {
		t.Helper()
		no := false
		up, err := svc.Ingest.CreateUpload(ctx, uc, UploadCreateParams{
			FileName: "eleven.flac", SizeBytes: int64(len(data)), MediaType: "music",
			SHA256: hex.EncodeToString(sum[:]), Identify: &no,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Ingest.AppendUploadData(ctx, uc, up.ID, 0, bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		done, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID)
		if err != nil {
			t.Fatal(err)
		}
		return done
	}
	first := send()
	row, err := svc.db.UploadByID(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	holder := row.ItemPID
	// The same bytes again: flagged, so held for a decision, and added.
	second := send()
	if second.Duplicate == nil {
		t.Fatal("the second copy arrived as no duplicate")
	}
	row, err = svc.db.UploadByID(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, row.ReviewEntryID, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	it, err := svc.lib.Get(ctx, model.PID(holder))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Tools.DeleteItems(ctx, uc, []string{itemAPIPID(it)}, "permanent", false); err != nil {
		t.Fatal(err)
	}

	third, err := svc.Ingest.CreateUpload(ctx, uc, UploadCreateParams{
		FileName: "eleven.flac", SizeBytes: int64(len(data)), MediaType: "music", SHA256: hex.EncodeToString(sum[:]),
	})
	if err != nil {
		t.Fatal(err)
	}
	if third.Duplicate != nil {
		t.Fatalf("a copy of deleted bytes arrives as a duplicate: %+v", third.Duplicate)
	}
	again := send()
	if again.Duplicate != nil || again.State != uploadImported {
		t.Fatalf("after the transfer = %s with duplicate %+v, want it imported as no one's copy", again.State, again.Duplicate)
	}
}

// wantPlainRefusal fails unless a decision's refusal names neither where
// the server keeps files nor a library's operations.
func wantPlainRefusal(t *testing.T, svc *Library, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("the decision stood, want it refused")
	}
	msg := err.Error()
	if strings.Contains(msg, svc.Ingest.stagingDir) || strings.Contains(msg, "meta.") || strings.Contains(msg, "inbox.") {
		t.Fatalf("refusal %q names the server's paths or operations", msg)
	}
}

// A unit whose staged file went missing is refused in plain words: the
// file's name and what is wrong, not the reading operation that found it.
func TestARefusalForAMissingStagedFileReadsPlainly(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	up, id := pendingUploadEntry(t, ctx, svc, uc)
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(svc.Ingest.uploadFinalPath(row)); err != nil {
		t.Fatal(err)
	}
	_, _, err = svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if KindOf(err) != KindConflict {
		t.Fatalf("decision = %v, want a conflict", err)
	}
	wantPlainRefusal(t, svc, err)
}

// A file the importer cannot take at all - a format an operator allowed
// for uploads that the catalog does not import - is refused without the
// staging path the planner named it by.
func TestARefusalForAFileTheCatalogCannotImportNamesNoStagingPath(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	svc.Ingest.setUploadFormats([]string{"flac", "webm"})
	data, err := os.ReadFile(flacTagged(t, "odd", map[string]string{"TITLE": "Odd", "ARTIST": "Odd Band"}))
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	up, err := svc.Ingest.CreateUpload(ctx, uc, UploadCreateParams{
		FileName: "odd.webm", SizeBytes: int64(len(data)), MediaType: "music", Identify: &yes,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ingest.AppendUploadData(ctx, uc, up.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID); err != nil {
		t.Fatal(err)
	}
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = svc.Ingest.DecideReviewEntry(ctx, uc, row.ReviewEntryID, "as-is", "", "", nil)
	wantPlainRefusal(t, svc, err)
}

// A write-back failure that names no file is worded without a name,
// rather than as the base name of nothing.
func TestAWriteBackWarningWithoutAFileNamesNone(t *testing.T) {
	l := bareLibrary(&core{})
	if got := l.Ingest.writeBackWarning(nil, waxbin.WriteBackFailure{Reason: "no backing files present to write"}); got != "tags not written: no backing files present to write" {
		t.Fatalf("warning = %q", got)
	}
	if got := l.Ingest.writeBackWarning(nil, waxbin.WriteBackFailure{Path: "/srv/music/a.flac", Reason: "meta.Writer.Apply: permission denied"}); got != "a.flac: tags not written: permission denied" {
		t.Fatalf("warning = %q", got)
	}
}

// An import that held a file says nothing was added for it, rather than
// that it joined what the library holds: a held file adds nothing.
func TestAnImportNoticeSaysAHeldFileAddedNothing(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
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
	b, err := svc.Ingest.CreateUploadBatch(ctx, uc, UploadBatchCreateParams{Grouping: groupingAlbum, MediaType: "music", Identify: &no})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, again} {
		uploadPathAsking(t, ctx, svc, uc, p, false, b.ID)
	}
	if _, err := svc.Ingest.CompleteUploadBatch(ctx, uc, b.ID); err != nil {
		t.Fatal(err)
	}
	page, err := svc.Integrations.Notifications(ctx, uc, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range page.Notifications {
		if n.Event != "import-completed" {
			continue
		}
		if strings.Contains(n.Body, "added to what it holds") || !strings.Contains(n.Body, "nothing was added") {
			t.Fatalf("import notice = %q, want the held file said to add nothing", n.Body)
		}
		return
	}
	t.Fatalf("no import notice among %+v", page.Notifications)
}

// A declined import's notice words each file as it landed: added with
// the tags it arrived with only where a file made a new item, and a file
// that brought back a deleted item, joined or taken back, as bringing it
// back with its details, since a declined import writes nothing to
// either. A unit all brought back reads so in one sentence.
func TestAnImportNoticeWordsEachFileAsItLanded(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newAdminFixture(t)
	const (
		takenBack = "brought back an item whose file was gone, which keeps its details"
		arrived   = "was added to the library with the tags it arrived with"
	)
	for i, tc := range []struct {
		name   string
		tracks []reviewTrackDoc
		want   []string
		not    []string
	}{{
		name:   "one taken back",
		tracks: []reviewTrackDoc{{PID: "a", Revived: true}},
		want:   []string{"Quiet Wire " + takenBack + "."},
		not:    []string{arrived},
	}, {
		name:   "all brought back",
		tracks: []reviewTrackDoc{{PID: "a", Revived: true}, {PID: "b", Revived: true}, {PID: "c", Revived: true, Joined: true}},
		want:   []string{"Quiet Wire brought back items whose files were gone, which keep their details."},
		not:    []string{arrived, "already in the library"},
	}, {
		name:   "held, joined and brought back",
		tracks: []reviewTrackDoc{{Held: true}, {PID: "b", Joined: true}, {PID: "c", Revived: true}},
		want: []string{
			"Quiet Wire added no new item to the library.",
			"One of its files was already in the library, so nothing was added for it.",
			"One of its files was already in the library and was added to what it holds.",
			"One of its files " + takenBack + ".",
		},
		not: []string{arrived},
	}, {
		name:   "new and taken back",
		tracks: []reviewTrackDoc{{PID: "a"}, {PID: "b", Revived: true}},
		want:   []string{"Quiet Wire " + arrived + ".", "One of its files " + takenBack + "."},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			user := otherAccount(t, ctx, svc, fmt.Sprintf("uploader%d", i))
			e := wdb.ReviewEntry{
				ID: newReviewID(), Kind: reviewKindImport, Status: reviewAsIs, MediaType: "music",
				Origin: reviewOriginUpload, UploadedBy: user.ID, Title: "Quiet Wire", TrackCount: len(tc.tracks),
				Payload: marshalJSON(reviewPayload{Tracks: tc.tracks}), CreatedAtNS: time.Now().UnixNano(),
			}
			if err := svc.db.InsertReviewEntry(ctx, e); err != nil {
				t.Fatal(err)
			}
			svc.Ingest.notifyImported(ctx, &e)
			rows := eventRows(t, ctx, svc, user, "import-completed")
			if len(rows) != 1 {
				t.Fatalf("import notices = %+v, want one", rows)
			}
			for _, w := range tc.want {
				if !strings.Contains(rows[0].Body, w) {
					t.Errorf("notice = %q, want it to say %q", rows[0].Body, w)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(rows[0].Body, w) {
					t.Errorf("notice = %q, want nothing saying %q", rows[0].Body, w)
				}
			}
		})
	}
}

// An entry stopped part-way says how many of its files landed, not that
// it could not be imported: the move fails once the first file is in.
func TestAReviewNoticeCountsTheFilesThatLanded(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	twins := []string{unitTrack(t, dir, "part-a", "Part A", "1"), unitTrack(t, dir, "part-b", "Part B", "2")}
	landingFirstOnly(svc)
	no := false
	b, err := svc.Ingest.CreateUploadBatch(ctx, uc, UploadBatchCreateParams{Grouping: groupingAlbum, MediaType: "music", Identify: &no})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range twins {
		uploadPathAsking(t, ctx, svc, uc, p, false, b.ID)
	}
	if _, err := svc.Ingest.CompleteUploadBatch(ctx, uc, b.ID); err != nil {
		t.Fatal(err)
	}
	page, err := svc.Integrations.Notifications(ctx, uc, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range page.Notifications {
		if n.Event != "review-ready" {
			continue
		}
		if !strings.Contains(n.Body, "1 of its 2 files was added to the library; the other waits for a decision") {
			t.Fatalf("review notice = %q, want the file that landed counted", n.Body)
		}
		return
	}
	t.Fatalf("no review notice among %+v", page.Notifications)
}

// A unit stopped once its first file landed keeps the rest staged for a
// retry, against a session delete and the expiry sweep. Discarding it
// drops the staged rest, keeps what landed and says so, and what landed
// stays its uploader's to edit.
func TestADiscardAfterAPartialLandingKeepsWhatLanded(t *testing.T) {
	ctx, svc, _ := managedUploadFixture(t)
	_, uc := memberAs(t, ctx, svc, AccountCreate{Username: "uploader", UploadEnabled: true})
	dir := t.TempDir()
	yes := true
	b, err := svc.Ingest.CreateUploadBatch(ctx, uc, UploadBatchCreateParams{Grouping: groupingAlbum, MediaType: "music", Identify: &yes})
	if err != nil {
		t.Fatal(err)
	}
	uploadPathIn(t, ctx, svc, uc, unitTrack(t, dir, "part-a", "Part A", "1"), "music", true, b.ID, "")
	second := uploadPathIn(t, ctx, svc, uc, unitTrack(t, dir, "part-b", "Part B", "2"), "music", true, b.ID, "")
	done, err := svc.Ingest.CompleteUploadBatch(ctx, uc, b.ID)
	if err != nil || len(done.ReviewEntryIDs) != 1 {
		t.Fatalf("the album opened %v (%v), want one entry", done.ReviewEntryIDs, err)
	}
	id := done.ReviewEntryIDs[0]
	landingFirstOnly(svc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err == nil {
		t.Fatal("the first attempt stood, want it stopped by the failing move")
	}
	svc.Ingest.applyImportHook = nil
	partLanded(t, ctx, svc, id)
	_, p := decidedEntry(t, ctx, svc, id)
	landed := p.Tracks[0].PID

	if err := svc.Ingest.DeleteUpload(ctx, uc, second.ID); KindOf(err) != KindConflict {
		t.Fatalf("deleting the staged half = %v (%s), want a conflict", err, KindOf(err))
	}
	row, err := svc.db.UploadByID(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	row.ExpiresAtNS = 1
	if err := svc.db.UpdateUpload(ctx, row); err != nil {
		t.Fatal(err)
	}
	svc.Ingest.DrainExpiredUploads(ctx)
	if row, err = svc.db.UploadByID(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	if row.State != uploadStaged || row.ExpiresAtNS <= time.Now().UnixNano() {
		t.Fatalf("expired staged half = %s expiring %d, want staged and re-armed", row.State, row.ExpiresAtNS)
	}
	if _, err := os.Stat(svc.Ingest.uploadFinalPath(row)); err != nil {
		t.Fatalf("the staged half's bytes are gone: %v", err)
	}

	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "discard", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(said.Warnings) != 1 || !strings.Contains(said.Warnings[0], "1 of the files already entered the library") {
		t.Fatalf("discard warnings = %q, want the landed file counted", said.Warnings)
	}
	if status, _ := decidedEntry(t, ctx, svc, id); status != reviewDiscarded {
		t.Errorf("entry = %s, want discarded", status)
	}
	if row, err := svc.db.UploadByID(ctx, second.ID); err != nil || row.State != uploadDiscarded {
		t.Errorf("staged half = %+v (%v), want discarded", row, err)
	}
	if _, err := svc.lib.Get(ctx, model.PID(landed)); err != nil {
		t.Fatalf("the landed item is gone after the discard: %v", err)
	}
	if owns, err := svc.db.UploadOwnsItem(ctx, uc.ID, landed); err != nil || !owns {
		t.Errorf("uploader owns the landed item after the discard = %v (%v), want it kept", owns, err)
	}
}

// Once the song a stopped decision landed is deleted, nothing of the unit
// is in the library: a discard says nothing stays, and the staged rest can
// be deleted as any upload.
func TestAPartialLandingSinceDeletedCountsAsNothingLanded(t *testing.T) {
	stopped := func(t *testing.T) (context.Context, *Library, *UserCtx, string, string) {
		t.Helper()
		ctx, svc, uc := managedUploadFixture(t)
		dir := t.TempDir()
		id := pendingUnit(t, ctx, svc, uc, unitTrack(t, dir, "part-a", "Part A", "1"), unitTrack(t, dir, "part-b", "Part B", "2"))
		landingFirstOnly(svc)
		if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err == nil {
			t.Fatal("the decision stood, want it stopped by the failing move")
		}
		svc.Ingest.applyImportHook = nil
		partLanded(t, ctx, svc, id)
		_, p := decidedEntry(t, ctx, svc, id)
		landed := apiPID(PrefixTrack, model.PID(p.Tracks[0].PID))
		if _, err := svc.Tools.DeleteItems(ctx, uc, []string{landed}, "permanent", false); err != nil {
			t.Fatal(err)
		}
		rows, err := svc.db.ListUploadsByReviewEntry(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range rows {
			if u.State == uploadStaged {
				return ctx, svc, uc, id, u.ID
			}
		}
		t.Fatalf("uploads = %+v, want one still staged", rows)
		return nil, nil, nil, "", ""
	}
	t.Run("discard", func(t *testing.T) {
		ctx, svc, uc, id, upload := stopped(t)
		_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "discard", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(said.Warnings) > 0 {
			t.Errorf("discard warnings = %q, want none", said.Warnings)
		}
		if row, err := svc.db.UploadByID(ctx, upload); err != nil || row.State != uploadDiscarded {
			t.Errorf("staged half = %+v (%v), want discarded", row, err)
		}
	})
	t.Run("delete the upload", func(t *testing.T) {
		ctx, svc, uc, id, upload := stopped(t)
		if err := svc.Ingest.DeleteUpload(ctx, uc, upload); err != nil {
			t.Fatalf("deleting the staged half = %v, want it gone", err)
		}
		if status, _ := decidedEntry(t, ctx, svc, id); status != reviewDiscarded {
			t.Errorf("entry = %s, want discarded", status)
		}
	})
}

// Marking an entry unofficial says which of its files it left unmarked
// because the library held them before, as an approval says which it
// left alone, even when an earlier attempt is what found them held.
func TestAnUnofficialMarkNamesTheFilesItLeftAlone(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	held := unitTrack(t, dir, "held", "Held One", "1")
	uploadPathAsking(t, ctx, svc, uc, held, false, "")
	id := pendingUnit(t, ctx, svc, uc, held, unitTrack(t, dir, "other", "Other Two", "2"))
	failingApply(svc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "unofficial", "", "", nil); err == nil {
		t.Fatal("the first attempt stood, want it stopped by the failing move")
	}
	svc.Ingest.applyImportHook = nil
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "unofficial", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(said.Warnings, func(w string) bool { return strings.HasPrefix(w, "held.flac:") }) {
		t.Fatalf("warnings = %q, want the held file named", said.Warnings)
	}
}

// An uploaded file is named alone for everyone, administrators too, once
// it has landed: the staging path it arrived under is gone.
func TestALandedUploadsTrackIsNamedNotByItsStagingPath(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	_, id := pendingUploadEntry(t, ctx, svc, uc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	detail, err := svc.Ingest.GetReviewEntry(ctx, uc, id)
	if err != nil {
		t.Fatal(err)
	}
	if tr := detail.Tracks[0]; tr.PID == "" || tr.Path != "kept.flac" {
		t.Fatalf("landed track = pid %q path %q, want it named alone", tr.PID, tr.Path)
	}
}

// A library flagged read-only between a decision's plan and its move is
// answered as read-only, the reason the catalog stopped the file, rather
// than as an import that produced nothing.
func TestALibraryTurnedReadOnlyMidDecisionIsSaidSo(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	up, id := pendingUploadEntry(t, ctx, svc, uc)
	var lib Root
	for _, r := range svc.Roots.libraryRoots() {
		if r.Name == "lib" {
			lib = r
		}
	}
	svc.Ingest.planUnitHook = func(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error) {
		res, err := svc.lib.ImportAcquiredUnit(ctx, files, kind, meta)
		if ferr := svc.Settings.LibraryReadOnlySet(ctx, uc, apiPID(PrefixLibrary, model.PID(lib.PID)), true); ferr != nil {
			t.Error(ferr)
		}
		return res, err
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); KindOf(err) != KindReadOnly {
		t.Fatalf("decision = %v (%s), want read-only", err, KindOf(err))
	}
	stagedStill(t, ctx, svc, up.ID)
}

// bookPart is one part of "Unit Book" by Ann Author.
func bookPart(t *testing.T, dir, name, title, part string) string {
	t.Helper()
	paths, err := fixtures.Generate(dir, fixtures.Spec{
		Name: name, Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": title, "ARTIST": "Ann Author", "ALBUMARTIST": "Ann Author",
			"ALBUM": "Unit Book", "TRACKNUMBER": part},
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths[0]
}

// wantPartsOfOneBook fails unless every file of a decided book entry
// landed on one item the entry made, none of them joined to something
// the library held, each session carrying it.
func wantPartsOfOneBook(t *testing.T, ctx context.Context, svc *Library, id string, said DecisionWords) {
	t.Helper()
	if len(said.Notes) > 0 || hasWarning(said.Warnings, "already in the library") {
		t.Errorf("the decision said %+v: the book's own part read as something the library held", said)
	}
	_, p := decidedEntry(t, ctx, svc, id)
	for _, doc := range p.Tracks {
		if doc.PID == "" || doc.PID != p.Tracks[0].PID || doc.heldBefore() {
			t.Errorf("track %s = pid %q joined %v held %v, want it a part of the book the entry made",
				filepath.Base(doc.Path), doc.PID, doc.Joined, doc.Held)
		}
	}
	rows, err := svc.db.ListUploadsByReviewEntry(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ItemPID == "" {
			t.Errorf("session %s carries no item", r.FileName)
		}
	}
}

// A book decided in one call lands every part on the book its first part
// made: the later parts are the entry's own, not copies joined to what
// the library held.
func TestABooksLaterPartsAreItsOwnNotJoined(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnitOf(t, ctx, svc, uc, "audiobook",
		bookPart(t, dir, "part-1", "Chapter One", "1"), bookPart(t, dir, "part-2", "Chapter Two", "2"),
		bookPart(t, dir, "part-3", "Chapter Three", "3"))
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantPartsOfOneBook(t, ctx, svc, id, said)
}

// A book refused for one part says why that part was refused, whichever
// part it is: the parts held with it only wait for it.
func TestABookRefusedForOnePartSaysThatPartsReason(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnitOf(t, ctx, svc, uc, "audiobook",
		bookPart(t, dir, "part-1", "Chapter One", "1"), bookPart(t, dir, "part-2", "Chapter Two", "2"),
		bookPart(t, dir, "part-3", "Chapter Three", "3"))
	// A file the catalog does not know stands where the second part goes.
	svc.Ingest.planUnitHook = func(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error) {
		res, err := svc.lib.ImportAcquiredUnit(ctx, files, kind, meta)
		if err != nil {
			return res, err
		}
		for _, a := range res.Plan.Actions {
			if filepath.Base(a.Src) != "part-2.flac" {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(a.Dst), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(a.Dst, []byte("not this part"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return svc.lib.ImportAcquiredUnit(ctx, files, kind, meta)
	}
	_, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if want := "part-2.flac: destination already exists in the library"; KindOf(err) != KindConflict || err.Error() != want {
		t.Fatalf("decision = %v, want a conflict saying %q", err, want)
	}
}

// A decide a server stop cuts short records the parts that landed, whose
// staged copies are gone, whether the stop came between parts or as the
// last one landed: the retry lands the rest onto their book.
func TestADecideAStopCutsShortKeepsWhatLanded(t *testing.T) {
	for _, landing := range []int{1, 3} {
		ctx, svc, uc := managedUploadFixture(t)
		dir := t.TempDir()
		id := pendingUnitOf(t, ctx, svc, uc, "audiobook",
			bookPart(t, dir, "part-1", "Chapter One", "1"), bookPart(t, dir, "part-2", "Chapter Two", "2"),
			bookPart(t, dir, "part-3", "Chapter Three", "3"))
		entry, err := svc.db.ReviewEntryByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		_, payload := decidedEntry(t, ctx, svc, id)
		// The stop ends the decide's context while the import moves the
		// parts; the import stops between files, as WaxBin's does.
		decide, stop := context.WithCancel(ctx)
		svc.Ingest.applyImportHook = func(_ context.Context, plan *inbox.Plan) (*inbox.Report, error) {
			moved := *plan
			moved.Actions = nil
			for _, a := range plan.Actions {
				if a.Outcome == inbox.OutcomeImport && len(moved.Actions) < landing {
					moved.Actions = append(moved.Actions, a)
				}
			}
			rep, err := svc.lib.ApplyImport(ctx, &moved)
			stop()
			if err == nil && landing < len(payload.Tracks) {
				err = context.Canceled
			}
			return rep, err
		}
		// The caller's record of the decision is what the stop cuts short.
		svc.Ingest.importEntryFiles(decide, decisionReaders{decider: uc, uploader: uc, one: true}, &entry, &payload, nil)
		svc.Ingest.applyImportHook = nil

		_, kept := decidedEntry(t, ctx, svc, id)
		recorded := 0
		for _, doc := range kept.Tracks {
			if doc.Imported && doc.PID != "" {
				recorded++
			}
		}
		if recorded != landing {
			t.Fatalf("%d of 3 landing: the entry records %d landed, want them all", landing, recorded)
		}
		_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
		if err != nil {
			t.Fatalf("%d of 3 landing: the retry = %v", landing, err)
		}
		wantPartsOfOneBook(t, ctx, svc, id, said)
	}
}

// downloadedEntry stages downloaded music files as an acquisition's
// review entry, each file with its own address, and answers the entry
// and its payload.
func downloadedEntry(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string, files map[string]string) (wdb.ReviewEntry, reviewPayload) {
	t.Helper()
	entry := wdb.ReviewEntry{ID: id, Kind: reviewKindImport, Status: reviewPending, MediaType: "music",
		Origin: reviewOriginAcquire, UploadedBy: uc.ID, CreatedAtNS: time.Now().UnixNano()}
	var payload reviewPayload
	for _, path := range slices.Sorted(maps.Keys(files)) {
		name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		staged := filepath.Join(svc.Ingest.stagingDir, "up-"+id+"-"+name, filepath.Base(path))
		if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path, staged); err != nil {
			t.Fatal(err)
		}
		payload.Tracks = append(payload.Tracks, reviewTrackDoc{Path: staged, Title: name,
			SourceType: model.SourceYouTube, SourceURL: files[path]})
	}
	entry.Payload = marshalJSON(payload)
	if err := svc.db.InsertReviewEntry(ctx, entry); err != nil {
		t.Fatal(err)
	}
	return entry, payload
}

// wantOrigin fails unless the item records a download from url, and its
// files owe no tag write for it: the origin came with the file.
func wantOrigin(t *testing.T, ctx context.Context, svc *Library, pid, url string) {
	t.Helper()
	acq, err := svc.lib.Acquisition(ctx, model.PID(pid))
	if err != nil {
		t.Fatalf("item %q: %v", pid, err)
	}
	if acq.SourceType != model.SourceYouTube || acq.SourceURL != url {
		t.Errorf("item %q origin = %s %q, want %s %q", pid, acq.SourceType, acq.SourceURL, model.SourceYouTube, url)
	}
	owed, err := svc.lib.FileDiagnostics(ctx, model.DiagnosticFilter{Code: model.DiagTagWriteOwed, ItemPID: model.PID(pid)})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range owed {
		if d.TagKey == model.OwedAcquisition {
			t.Errorf("item %q file %s owes its origin's tags: %s", pid, d.DisplayPath, d.Detail)
		}
	}
}

// Tracks downloaded together as music each keep the address they were
// downloaded from, though their unit lands in one import, and none owes
// a tag write for it.
func TestDownloadedTracksEachKeepTheirAddress(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	entry, payload := downloadedEntry(t, ctx, svc, uc, "re-list", map[string]string{
		unitTrack(t, dir, "one", "Listed one", "1"): "https://tube.example/watch?v=one",
		unitTrack(t, dir, "two", "Listed two", "2"): "https://tube.example/watch?v=two",
	})
	applies := 0
	svc.Ingest.applyImportHook = func(ctx context.Context, plan *inbox.Plan) (*inbox.Report, error) {
		applies++
		return svc.lib.ApplyImport(ctx, plan)
	}
	if _, err := svc.Ingest.importEntryFiles(ctx, decisionReaders{decider: uc, uploader: uc, one: true}, &entry, &payload, nil); err != nil {
		t.Fatal(err)
	}
	if applies != 1 {
		t.Errorf("the album landed in %d imports, want one", applies)
	}
	for _, doc := range payload.Tracks {
		if doc.PID == "" || doc.Joined {
			t.Fatalf("%s = pid %q joined %v, want a track the download made", doc.Title, doc.PID, doc.Joined)
		}
		wantOrigin(t, ctx, svc, doc.PID, doc.SourceURL)
	}
}

// A song downloaded again after its library file went missing brings
// its item back recording the address it came from, though the item had
// no origin of its own.
func TestARedownloadedSongRecordsItsAddressOnTheItemItBringsBack(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	var root Root
	for _, r := range svc.Roots.libraryRoots() {
		if r.Managed {
			root = r
		}
	}
	scanned := unitTrack(t, filepath.Join(root.Path, "Unit Band"), "lost", "Lost Song", "1")
	scan := func() {
		pid, err := svc.lib.StartScan(ctx, waxbin.ScanRequest{LibraryPID: model.PID(root.PID)})
		if err != nil {
			t.Fatal(err)
		}
		waitForJob(t, ctx, svc, pid)
	}
	scan()
	page, err := svc.Reads.Items(ctx, uc, ItemFilter{MediaType: "music"}, "", 10)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("library = %+v, %v; want the one scanned song", page.Items, err)
	}
	_, standing, _ := parseAPIPID(page.Items[0].PID)
	if err := os.Remove(scanned); err != nil {
		t.Fatal(err)
	}
	scan()

	const url = "https://tube.example/watch?v=lost"
	entry, payload := downloadedEntry(t, ctx, svc, uc, "re-lost", map[string]string{
		unitTrack(t, t.TempDir(), "lost", "Lost Song", "1"): url,
	})
	if _, err := svc.Ingest.importEntryFiles(ctx, decisionReaders{decider: uc, uploader: uc, one: true}, &entry, &payload, nil); err != nil {
		t.Fatal(err)
	}
	if got := payload.Tracks[0].PID; got != string(standing) {
		t.Fatalf("download landed on %q, want the missing song %q back", got, standing)
	}
	wantOrigin(t, ctx, svc, string(standing), url)
}

// chapterPart writes one part of a book that names only its chapter.
func chapterPart(t *testing.T, dir, name, title string) string {
	t.Helper()
	return chapterPartOf(t, dir, name, title, 2*time.Second)
}

// chapterPartOf is chapterPart running for length.
func chapterPartOf(t *testing.T, dir, name, title string, length time.Duration) string {
	t.Helper()
	paths, err := fixtures.Generate(dir, fixtures.Spec{
		Name: name, Codec: fixtures.CodecFLAC, Duration: length,
		Tags: map[string]string{"TITLE": title, "ARTIST": "Ann Author"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths[0]
}

// A book whose parts name only their chapters still lands as one book,
// named from the folder it was sent from rather than after a chapter.
func TestABookWithNoAlbumLandsAsOneBookNamedFromItsFolder(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book",
		chapterPart(t, dir, "chapter-1", "Chapter One"), chapterPart(t, dir, "chapter-2", "Chapter Two"))
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantPartsOfOneBook(t, ctx, svc, id, said)
	_, p := decidedEntry(t, ctx, svc, id)
	it, err := svc.lib.Get(ctx, model.PID(p.Tracks[0].PID))
	if err != nil {
		t.Fatal(err)
	}
	if it.Title != "Unit Book" || it.Artist != "Ann Author" {
		t.Errorf("book = %q by %q, want %q by %q", it.Title, it.Artist, "Unit Book", "Ann Author")
	}
}

// The rest of a book sent later, its parts numbered by name alone, lands
// in the book the library holds after the parts it already has, also
// when the folder's title carries a marker the catalog drops.
func TestABooksLaterPartsLandAfterThePartsItHolds(t *testing.T) {
	for _, folder := range []string{"Ann Author/Unit Book", "Ann Author/Unit Book (Unabridged)"} {
		t.Run(folder, func(t *testing.T) {
			ctx, svc, uc := managedUploadFixture(t)
			dir := t.TempDir()
			// Chapters run their own lengths, so none reads as a resend of the
			// part at its place.
			first := pendingUnitIn(t, ctx, svc, uc, "audiobook", folder,
				chapterPartOf(t, dir, "chapter-01", "Chapter 01", 2*time.Second),
				chapterPartOf(t, dir, "chapter-02", "Chapter 02", 3*time.Second))
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, first, "as-is", "", "", nil); err != nil {
				t.Fatal(err)
			}
			later := pendingUnitIn(t, ctx, svc, uc, "audiobook", folder,
				chapterPartOf(t, dir, "chapter-03", "Chapter 03", 4*time.Second),
				chapterPartOf(t, dir, "chapter-04", "Chapter 04", 5*time.Second))
			_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, later, "as-is", "", "", nil)
			if err != nil {
				t.Fatalf("deciding the later parts: %v", err)
			}
			book := landedBook(t, ctx, svc, first)
			if got := landedBook(t, ctx, svc, later).PID; got != book.PID {
				t.Fatalf("the later parts landed on %s, want the book %s", got, book.PID)
			}
			want := []string{`chapter-03.flac: added to "` + book.Title + `" as part 3`, `chapter-04.flac: added to "` + book.Title + `" as part 4`}
			if !slices.Equal(said.Notes, want) {
				t.Errorf("notes = %q, want %q", said.Notes, want)
			}
			wantCatalogPlaces(t, ctx, svc, first, map[string]int{"Chapter 01": 1, "Chapter 02": 2, "Chapter 03": 3, "Chapter 04": 4})
		})
	}
}

// An epilogue sent later with the book's last chapter sorts after it,
// but is told and stamped as no part number, not its sort place.
func TestABooksLaterEpilogueTakesNoPartNumber(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	first := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book",
		chapterPartOf(t, dir, "chapter-01", "Chapter 01", 2*time.Second),
		chapterPartOf(t, dir, "chapter-02", "Chapter 02", 3*time.Second))
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, first, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	later := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book",
		chapterPartOf(t, dir, "chapter-03", "Chapter 03", 4*time.Second),
		chapterPartOf(t, dir, "epilogue", "Epilogue", 5*time.Second))
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, later, "as-is", "", "", nil)
	if err != nil {
		t.Fatalf("deciding the later parts: %v", err)
	}
	book := landedBook(t, ctx, svc, first)
	want := []string{`chapter-03.flac: added to "` + book.Title + `" as part 3`, `epilogue.flac: added to "` + book.Title + `"`}
	if !slices.Equal(said.Notes, want) {
		t.Errorf("notes = %q, want %q", said.Notes, want)
	}
	refs, err := svc.lib.ItemFiles(ctx, book.PID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range refs {
		tags, _, err := parseFileTags(ctx, string(r.Path))
		if err != nil {
			t.Fatal(err)
		}
		if tags["TITLE"] != "Epilogue" {
			continue
		}
		if tags["TRACKNUMBER"] != "" || r.Position <= 3 {
			t.Errorf("the epilogue is stamped track %q at place %d, want none and after chapter 3", tags["TRACKNUMBER"], r.Position)
		}
	}
}

// A book whose parts number nothing, sent again in a better encoding,
// keeps its parts: each new file is its part's other encoding.
func TestABookSentAgainInAnotherEncodingPairsEachPart(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	parts := []struct {
		name, title string
		length      time.Duration
	}{{"harbour", "The Harbour", 2 * time.Second}, {"storm", "The Storm", 3 * time.Second}, {"return", "The Return", 4 * time.Second}}
	send := func(codec fixtures.Codec) (string, []string) {
		dir := t.TempDir()
		var paths []string
		for _, p := range parts {
			got, err := fixtures.Generate(dir, fixtures.Spec{
				Name: p.name, Codec: codec, Duration: p.length,
				Tags: map[string]string{"TITLE": p.title, "ARTIST": "Ann Author"},
			})
			if err != nil {
				t.Fatal(err)
			}
			paths = append(paths, got[0])
		}
		id := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book", paths...)
		_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
		if err != nil {
			t.Fatalf("deciding the %s parts: %v", codec, err)
		}
		return id, said.Notes
	}
	first, _ := send(fixtures.CodecVorbis)
	again, notes := send(fixtures.CodecFLAC)

	book := landedBook(t, ctx, svc, first).PID
	if got := landedBook(t, ctx, svc, again).PID; got != book {
		t.Fatalf("the other encoding landed on %s, want the book %s", got, book)
	}
	refs, err := svc.lib.ItemFiles(ctx, book)
	if err != nil {
		t.Fatal(err)
	}
	type file struct {
		title     string
		alternate bool
	}
	byPlace := map[int][]file{}
	for _, r := range refs {
		tags, _, err := parseFileTags(ctx, string(r.Path))
		if err != nil {
			t.Fatal(err)
		}
		byPlace[r.Position] = append(byPlace[r.Position], file{tags["TITLE"], r.Role == fileRoleAlternate})
	}
	if len(byPlace) != len(parts) {
		t.Fatalf("the book holds parts at %v, want %d places", byPlace, len(parts))
	}
	for place, files := range byPlace {
		if len(files) != 2 || files[0].title != files[1].title || files[0].alternate == files[1].alternate {
			t.Errorf("place %d holds %v, want one part and its other encoding", place, files)
		}
	}
	wantNotes(t, notes, "plays", 1, 2, 3)
}

// unitChapters are a book's three chapters in the order their names
// sort, each running a length no other comes within a second of.
var unitChapters = []struct {
	name, title string
	length      time.Duration
}{{"harbour", "The Harbour", 2 * time.Second}, {"island", "The Island", 4 * time.Second}, {"jetty", "The Jetty", 6 * time.Second}}

// sendBookMP3s uploads the first n of unitChapters as one audiobook at
// bitrate, each part tagged with extra and, when numbered, its own
// TRACKNUMBER, decides it as-is and answers the entry with the decide's
// notes, and it has no warnings.
func sendBookMP3s(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, n, bitrate int, numbered bool) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	var paths []string
	for i, c := range unitChapters[:n] {
		var extra map[string]string
		if numbered {
			extra = map[string]string{"TRACKNUMBER": strconv.Itoa(i + 1)}
		}
		paths = append(paths, bookMP3(t, dir, c.name, c.title, c.length, bitrate, extra))
	}
	id := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book", paths...)
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatalf("deciding the %d kb/s parts: %v", bitrate/1000, err)
	}
	if len(said.Warnings) > 0 {
		t.Errorf("warnings = %q, want none: each part landed", said.Warnings)
	}
	return id, said.Notes
}

// bookRates reads a book's files by place, each as "plays" or
// "alternate" with its bit rate in kb/s, the playing file first.
func bookRates(t *testing.T, ctx context.Context, svc *Library, book model.PID) map[int][]string {
	t.Helper()
	refs, err := svc.lib.ItemFiles(ctx, book)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int][]string{}
	for _, r := range refs {
		role := "plays"
		if r.Role == fileRoleAlternate {
			role = "alternate"
		}
		out[r.Position] = append(out[r.Position], fmt.Sprintf("%s %d", role, r.Bitrate))
	}
	for _, files := range out {
		slices.SortFunc(files, func(a, b string) int { return strings.Compare(b, a) })
	}
	return out
}

// wantRates compares a book's files by place with want.
func wantRates(t *testing.T, ctx context.Context, svc *Library, book model.PID, want map[int][]string) {
	t.Helper()
	got := bookRates(t, ctx, svc, book)
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("the book holds %v, want %v", got, want)
	}
}

// wantNotes checks one note per file, each naming its part of the
// book and saying what it does there.
func wantNotes(t *testing.T, notes []string, says string, parts ...int) {
	t.Helper()
	if len(notes) != len(parts) {
		t.Fatalf("notes = %q, want one for each of parts %v", notes, parts)
	}
	for i, part := range parts {
		name := fmt.Sprintf("part %d of \"Unit Book\"", part)
		if !strings.Contains(notes[i], name) || !strings.Contains(notes[i], says) ||
			!strings.Contains(notes[i], "book's details") || strings.Contains(notes[i], ";") {
			t.Errorf("note %q, want it to name %s, say %q and point at the book's details", notes[i], name, says)
		}
	}
}

// A book whose parts number nothing, sent again in its own codec at a
// better bit rate, pairs each part with its new encoding: the better
// file plays at each place and the old one stays beside it.
func TestABookSentAgainInItsCodecAtAnotherRatePairsEachPart(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 3, 64000, false)
	again, notes := sendBookMP3s(t, ctx, svc, uc, 3, 128000, false)
	book := landedBook(t, ctx, svc, first).PID
	if got := landedBook(t, ctx, svc, again).PID; got != book {
		t.Fatalf("the 128 kb/s parts landed on %s, want the book %s", got, book)
	}
	wantRates(t, ctx, svc, book, map[int][]string{
		1: {"plays 128", "alternate 64"}, 2: {"plays 128", "alternate 64"}, 3: {"plays 128", "alternate 64"}})
	wantNotes(t, notes, "plays", 1, 2, 3)
}

// A better download that brings the part the old one lacked pairs the
// parts the book holds and adds the one it did not.
func TestABookSentAgainWithAPartItLackedPairsAndAddsIt(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 2, 64000, false)
	again, notes := sendBookMP3s(t, ctx, svc, uc, 3, 128000, false)
	book := landedBook(t, ctx, svc, first).PID
	if got := landedBook(t, ctx, svc, again).PID; got != book {
		t.Fatalf("the 128 kb/s parts landed on %s, want the book %s", got, book)
	}
	wantRates(t, ctx, svc, book, map[int][]string{
		1: {"plays 128", "alternate 64"}, 2: {"plays 128", "alternate 64"}, 3: {"plays 128"}})
	if len(notes) != 3 {
		t.Fatalf("notes = %q, want one for each part", notes)
	}
	wantNotes(t, notes[:2], "plays", 1, 2)
	if want := `jetty.mp3: added to "Unit Book" as part 3`; notes[2] != want {
		t.Errorf("the new part's note = %q, want %q", notes[2], want)
	}
}

// Some of a book's parts sent again in a better encoding name the count
// of parts the book holds, not how many were sent.
func TestABooksFirstPartsSentAgainNameTheBooksCount(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 3, 64000, false)
	sendBookMP3s(t, ctx, svc, uc, 2, 128000, false)
	refs, err := svc.lib.ItemFiles(ctx, landedBook(t, ctx, svc, first).PID)
	if err != nil {
		t.Fatal(err)
	}
	playing := 0
	for _, r := range refs {
		if r.Role == fileRoleAlternate || r.Bitrate != 128 {
			continue
		}
		playing++
		tags, _, err := parseFileTags(ctx, string(r.Path))
		if err != nil {
			t.Fatal(err)
		}
		if tags["TRACKTOTAL"] != "3" {
			t.Errorf("part %d's new file names %q parts, want the book's 3", r.Position, tags["TRACKTOTAL"])
		}
	}
	if playing != 2 {
		t.Fatalf("the book plays %d of the new files, want 2", playing)
	}
}

// A book sent again at a lower bit rate keeps its own files playing: the
// new ones wait beside them.
func TestABookSentAgainAtALowerRateKeepsItsPartsPlaying(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 3, 128000, false)
	_, notes := sendBookMP3s(t, ctx, svc, uc, 3, 64000, false)
	wantRates(t, ctx, svc, landedBook(t, ctx, svc, first).PID, map[int][]string{
		1: {"plays 128", "alternate 64"}, 2: {"plays 128", "alternate 64"}, 3: {"plays 128", "alternate 64"}})
	wantNotes(t, notes, "kept beside", 1, 2, 3)
}

// A book cut at fixed times runs every part as long, so new chapters
// sent later at the book's own rate run as long as the parts at the
// places their batch gives them: they are refused for those places,
// never paired with the parts as other encodings.
func TestABooksLaterChaptersAsLongAsItsPartsAreRefused(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 3, 64000, false)
	dir := t.TempDir()
	var paths []string
	for i, name := range []string{"kelp", "lagoon", "marsh"} {
		// Other audio, within the length a re-encode may drift by.
		paths = append(paths, bookMP3(t, dir, name, "Chapter "+name, unitChapters[i].length+300*time.Millisecond, 64000, nil))
	}
	id := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book", paths...)
	_, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err == nil || !strings.Contains(err.Error(), "its assigned place is held by part") || !strings.Contains(err.Error(), `"Unit Book"`) {
		t.Fatalf("deciding the later chapters: %v, want them refused for the places \"Unit Book\" holds", err)
	}
	wantRates(t, ctx, svc, landedBook(t, ctx, svc, first).PID, map[int][]string{1: {"plays 64"}, 2: {"plays 64"}, 3: {"plays 64"}})
}

// Two average rates are two encodings at the steps a re-encode takes,
// not at the few percent chapters cut from one VBR file differ by.
func TestRatesApartAtAReEncodesStepsOnly(t *testing.T) {
	for _, c := range []struct {
		a, b int
		want bool
	}{{64, 128, true}, {128, 96, true}, {128, 160, true}, {160, 192, true},
		{64, 64, false}, {61, 66, false}, {58, 64, false}, {0, 128, false}, {128, 0, false}} {
		if got := ratesApart(c.a, c.b); got != c.want {
			t.Errorf("ratesApart(%d, %d) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// A book whose parts number themselves, as an MP3 audiobook's tags do,
// sent again at a better bit rate is held for the places its parts stand
// at and pairs each part with its new encoding.
func TestANumberedBookSentAgainInItsCodecPairsEachPart(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 3, 64000, true)
	again, notes := sendBookMP3s(t, ctx, svc, uc, 3, 128000, true)
	book := landedBook(t, ctx, svc, first).PID
	if got := landedBook(t, ctx, svc, again).PID; got != book {
		t.Fatalf("the 128 kb/s parts landed on %s, want the book %s", got, book)
	}
	wantRates(t, ctx, svc, book, map[int][]string{
		1: {"plays 128", "alternate 64"}, 2: {"plays 128", "alternate 64"}, 3: {"plays 128", "alternate 64"}})
	wantNotes(t, notes, "plays", 1, 2, 3)
}

// oneFileBookPlays is the note for a one-file book's file sent again
// at a better bit rate, which names the book, titled by its one file,
// and no part.
const oneFileBookPlays = `harbour.mp3: plays as "The Harbour", and the file it was sent again for stays beside it as another encoding, which can be deleted from the book's details`

// resendOneFileBook sends a one-file book's chapter again at 128 kb/s,
// tagged with extra, decides it as-is and answers the decide's
// notes, and it has no warnings.
func resendOneFileBook(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, extra map[string]string) []string {
	t.Helper()
	c := unitChapters[0]
	id := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book",
		bookMP3(t, t.TempDir(), c.name, c.title, c.length, 128000, extra))
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatalf("deciding the 128 kb/s file: %v", err)
	}
	if len(said.Warnings) > 0 {
		t.Errorf("warnings = %q, want none: the file landed", said.Warnings)
	}
	return said.Notes
}

// A one-file MP3 book with no track number, as a single M4B or MP3
// download is, sent again at a better bit rate pairs with its file: the
// better file plays and the old one stays beside it.
func TestAOneFileBookSentAgainInItsCodecPairs(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 1, 64000, false)
	notes := resendOneFileBook(t, ctx, svc, uc, nil)
	wantRates(t, ctx, svc, landedBook(t, ctx, svc, first).PID, map[int][]string{0: {"plays 128", "alternate 64"}})
	if len(notes) != 1 || notes[0] != oneFileBookPlays {
		t.Errorf("notes = %q, want %q", notes, oneFileBookPlays)
	}
}

// A one-file book sent again by a tagger that stamps track 1 of 1 pairs
// with its file as one sent with no track number does, never landing as
// a second part.
func TestAOneFileBookSentAgainAsItsOnlyPartOfOnePairs(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 1, 64000, false)
	notes := resendOneFileBook(t, ctx, svc, uc, map[string]string{"TRACKNUMBER": "1", "TRACKTOTAL": "1"})
	wantRates(t, ctx, svc, landedBook(t, ctx, svc, first).PID, map[int][]string{0: {"plays 128", "alternate 64"}})
	if len(notes) != 1 || notes[0] != oneFileBookPlays {
		t.Errorf("notes = %q, want %q", notes, oneFileBookPlays)
	}
}

// A one-file MP3 book replaced by its M4B at about the MP3's rate, as an
// Audible book moved to M4B for its chapters is, pairs with its file
// whether or not the M4B is tagged track 1 of 1: the codec tells it from
// another chapter as long, where the rate cannot.
func TestAOneFileBookSentAgainAsM4BAtItsRatePairsTaggedOrNot(t *testing.T) {
	for _, extra := range []map[string]string{nil, {"TRACKNUMBER": "1", "TRACKTOTAL": "1"}} {
		t.Run(fmt.Sprint("tagged=", extra != nil), func(t *testing.T) {
			ctx, svc, uc := managedUploadFixture(t)
			first, _ := sendBookMP3s(t, ctx, svc, uc, 1, 64000, false)
			c := unitChapters[0]
			// Asked 88 kb/s, the AAC reads about 61, beside the MP3's 64.
			id := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book",
				bookM4B(t, t.TempDir(), c.name, c.title, c.length, 88000, extra))
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
				t.Fatalf("deciding the M4B: %v", err)
			}
			if got := bookRates(t, ctx, svc, landedBook(t, ctx, svc, first).PID); len(got) != 1 || len(got[0]) != 2 {
				t.Errorf("the book holds %v, want the M4B and the MP3 at its one place", got)
			}
		})
	}
}

// unitBookRoot is managedUploadFixture with a managed audiobook root, and
// the folder there that "Unit Book" by Ann Author stands in.
func unitBookRoot(t *testing.T) (context.Context, *Library, *UserCtx, string) {
	t.Helper()
	books := t.TempDir()
	ctx, svc, uc := managedUploadFixture(t, Root{Name: "books", Path: books, Media: "audiobook", Managed: true})
	dir := filepath.Join(books, "Ann Author", "Unit Book")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return ctx, svc, uc, dir
}

// bookMP3Named is bookMP3 written to file in dir, so the audio of one
// chapter can stand under another name.
func bookMP3Named(t *testing.T, dir, file, name, title string, length time.Duration, bitrate int, extra map[string]string) {
	t.Helper()
	if err := os.Rename(bookMP3(t, t.TempDir(), name, title, length, bitrate, extra), filepath.Join(dir, file)); err != nil {
		t.Fatal(err)
	}
}

// scanLibraries catalogs what the roots hold.
func scanLibraries(t *testing.T, ctx context.Context, svc *Library) {
	t.Helper()
	job, err := svc.lib.StartScan(ctx, waxbin.ScanRequest{})
	if err != nil {
		t.Fatal(err)
	}
	waitForJob(t, ctx, svc, job)
}

// numberedBookAtNamesOfItsOwn writes unitChapters at 64 kb/s into dir as
// harbour.mp3 to jetty.mp3, numbered by their tags.
func numberedBookAtNamesOfItsOwn(t *testing.T, dir string) {
	t.Helper()
	for i, c := range unitChapters {
		bookMP3(t, dir, c.name, c.title, c.length, 64000, map[string]string{"TRACKNUMBER": strconv.Itoa(i + 1), "ALBUM": "Unit Book"})
	}
}

// An MP3 book whose parts carry track numbers and stand in the library at
// names of their own, downloaded again at a better bit rate, pairs each
// part with its new encoding.
func TestANumberedBookAtNamesOfItsOwnSentAgainPairsEachPart(t *testing.T) {
	ctx, svc, uc, dir := unitBookRoot(t)
	numberedBookAtNamesOfItsOwn(t, dir)
	scanLibraries(t, ctx, svc)
	_, book, _ := parseAPIPID(itemPIDByTitle(t, ctx, svc, uc, "Unit Book"))
	again, notes := sendBookMP3s(t, ctx, svc, uc, 3, 128000, true)
	if got := landedBook(t, ctx, svc, again).PID; got != book {
		t.Fatalf("the 128 kb/s parts landed on %s, want the book %s", got, book)
	}
	wantRates(t, ctx, svc, book, map[int][]string{
		1: {"plays 128", "alternate 64"}, 2: {"plays 128", "alternate 64"}, 3: {"plays 128", "alternate 64"}})
	wantNotes(t, notes, "plays", 1, 2, 3)
}

// Another encode of a numbered book at its own rate, running as long and
// under the same titles as its parts, as another edition keyed the same
// book does, is refused for the places the book holds, naming it.
func TestABookPartAtItsPlaceAtTheSameRateIsRefused(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 3, 64000, true)
	dir := t.TempDir()
	var paths []string
	for i, c := range unitChapters {
		// Other audio under the chapter's own title and length.
		paths = append(paths, bookMP3(t, dir, "other-"+c.name, c.title, c.length, 64000, map[string]string{"TRACKNUMBER": strconv.Itoa(i + 1)}))
	}
	id := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book", paths...)
	_, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if KindOf(err) != KindConflict || !strings.Contains(err.Error(), "its place is held by part") || !strings.Contains(err.Error(), `"Unit Book"`) {
		t.Fatalf("deciding the other encode: %v, want a conflict naming \"Unit Book\"", err)
	}
	wantRates(t, ctx, svc, landedBook(t, ctx, svc, first).PID, map[int][]string{1: {"plays 64"}, 2: {"plays 64"}, 3: {"plays 64"}})
}

// A book sent again with its own audio under new tags, as a tagger's
// fix makes it, lands as copies of its parts, not as other encodings.
func TestABookSentAgainWithItsOwnAudioIsACopyOfEachPart(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 3, 64000, false)
	dir := t.TempDir()
	var paths []string
	for _, c := range unitChapters {
		paths = append(paths, bookMP3(t, dir, c.name, c.title, c.length, 64000, map[string]string{"GENRE": "Audiobook"}))
	}
	id := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book", paths...)
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantRates(t, ctx, svc, landedBook(t, ctx, svc, first).PID, map[int][]string{
		1: {"plays 64", "alternate 64"}, 2: {"plays 64", "alternate 64"}, 3: {"plays 64", "alternate 64"}})
	want := []string{
		"harbour.mp3: already in the library; added to the item that holds it, which keeps its details",
		"island.mp3: already in the library; added to the item that holds it, which keeps its details",
		"jetty.mp3: already in the library; added to the item that holds it, which keeps its details",
	}
	if !slices.Equal(said.Notes, want) {
		t.Errorf("notes = %q, want %q", said.Notes, want)
	}
}

// A one-file book, whose file stands at no part number, sent again with
// its own audio under new tags is a copy, and its note names no part.
func TestAOneFileBookSentAgainWithItsOwnAudioNamesNoPart(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 1, 64000, false)
	c := unitChapters[0]
	id := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book",
		bookMP3(t, t.TempDir(), c.name, c.title, c.length, 64000, map[string]string{"GENRE": "Audiobook"}))
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantRates(t, ctx, svc, landedBook(t, ctx, svc, first).PID, map[int][]string{0: {"plays 64", "alternate 64"}})
	want := "harbour.mp3: already in the library; added to the item that holds it, which keeps its details"
	if len(said.Notes) != 1 || said.Notes[0] != want {
		t.Errorf("notes = %q, want %q", said.Notes, want)
	}
}

// Another encoding of a book's file at no part number names the book
// alone.
func TestAnEncodingAtNoPartNamesTheBookAlone(t *testing.T) {
	ctx, svc, _ := managedUploadFixture(t)
	for _, v := range []scan.Verdict{scan.VerdictCopy, scan.VerdictJoined} {
		got := svc.Ingest.encodingWords(ctx, nil, "book.m4b", v, 0, "")
		if strings.Contains(got, "part 0") || !strings.Contains(got, "the book") {
			t.Errorf("%v: %q, want it to name the book and no part", v, got)
		}
	}
}

// A book's title is named in an import's words only to someone who may
// see the book: anyone else, and an import nobody decides, reads "the
// book".
func TestAnImportNamesABookOnlyToWhoMaySeeIt(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 2, 64000, false)
	book := landedBook(t, ctx, svc, first).PID
	if title, at := svc.Ingest.bookPlaceWords(ctx, uc, 2, book); title != `"Unit Book"` || at != "part 2" {
		t.Errorf("to the uploader: %s, %s, want \"Unit Book\", part 2", title, at)
	}
	ungranted := &UserCtx{ID: uc.ID, CatalogPID: uc.CatalogPID, Libraries: map[string]bool{}, Explicit: true}
	for name, who := range map[string]*UserCtx{"no grant": ungranted, "nobody": nil} {
		if title, _ := svc.Ingest.bookPlaceWords(ctx, who, 2, book); title != "the book" {
			t.Errorf("to %s: %s, want the book", name, title)
		}
		if got := svc.Ingest.encodingWords(ctx, who, "harbour.mp3", scan.VerdictCopy, 1, book); strings.Contains(got, "Unit Book") {
			t.Errorf("to %s: %q names the book", name, got)
		}
	}
}

// bookMP3 is a book part as an MP3 at bitrate (bits per second), naming
// its chapter and any extra tags.
func bookMP3(t *testing.T, dir, name, title string, length time.Duration, bitrate int, extra map[string]string) string {
	t.Helper()
	return encodedBookPart(t, dir, name+".mp3", "mp3", title, length, bitrate, extra)
}

// encodedBookPart is a book part written to file in dir, encoded to format.
func encodedBookPart(t *testing.T, dir, file, format, title string, length time.Duration, bitrate int, extra map[string]string) string {
	t.Helper()
	data, err := os.ReadFile(chapterPartOf(t, t.TempDir(), strings.TrimSuffix(file, filepath.Ext(file)), title, length))
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, file)
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tags := []container.Tag{{Key: "ARTIST", Value: "Ann Author"}, {Key: "TITLE", Value: title}}
	for _, k := range slices.Sorted(maps.Keys(extra)) {
		tags = append(tags, container.Tag{Key: k, Value: extra[k]})
	}
	if _, err := waxflow.New().Transcode(context.Background(), container.BytesSource(data), "flac", f,
		waxflow.TranscodeOptions{Format: format, Bitrate: bitrate}, waxflow.WithTags(tags)); err != nil {
		t.Fatal(err)
	}
	return out
}

// bookM4B is bookMP3 as a one-file M4B, AAC in MP4.
func bookM4B(t *testing.T, dir, name, title string, length time.Duration, bitrate int, extra map[string]string) string {
	t.Helper()
	return encodedBookPart(t, dir, name+".m4b", "aac", title, length, bitrate, extra)
}

// A unit opened as music and decided as a book is titled as a book: its
// entry's title came from its first part, so the folder names it.
func TestAUnitOpenedAsMusicLandsAsOneBookNamedFromItsFolder(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnitIn(t, ctx, svc, uc, "music", "Ann Author/Unit Book/Disc 1",
		chapterPart(t, dir, "switched-1", "Chapter One"), chapterPart(t, dir, "switched-2", "Chapter Two"))
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if e.Title != "Chapter One" {
		t.Fatalf("music entry titled %q, want its first part's title", e.Title)
	}
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "audiobook", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantPartsOfOneBook(t, ctx, svc, id, said)
	_, p := decidedEntry(t, ctx, svc, id)
	it, err := svc.lib.Get(ctx, model.PID(p.Tracks[0].PID))
	if err != nil {
		t.Fatal(err)
	}
	if it.Title != "Unit Book" {
		t.Errorf("book = %q, want %q", it.Title, "Unit Book")
	}
}

// bookFile writes one FLAC part of a book with the given tags.
func bookFile(t *testing.T, dir, name string, tags map[string]string) string {
	t.Helper()
	paths, err := fixtures.Generate(dir, fixtures.Spec{
		Name: name, Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: tags,
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths[0]
}

// landedBook reads the item a decided entry's first file landed on.
func landedBook(t *testing.T, ctx context.Context, svc *Library, id string) *model.ItemView {
	t.Helper()
	_, p := decidedEntry(t, ctx, svc, id)
	it, err := svc.lib.Get(ctx, model.PID(p.Tracks[0].PID))
	if err != nil {
		t.Fatal(err)
	}
	return it
}

// A title typed for a book wins over the album its parts share.
func TestATypedTitleWinsOverTheAlbumABooksPartsShare(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnitOf(t, ctx, svc, uc, "audiobook",
		bookPart(t, dir, "typed-1", "Chapter One", "1"), bookPart(t, dir, "typed-2", "Chapter Two", "2"))
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var p reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &p); err != nil {
		t.Fatal(err)
	}
	p.Override = &reviewOverride{Album: "Typed Book"}
	e.Payload = marshalJSON(p)
	if err := svc.db.UpdateReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantPartsOfOneBook(t, ctx, svc, id, said)
	if it := landedBook(t, ctx, svc, id); it.Title != "Typed Book" {
		t.Errorf("book = %q, want the typed title", it.Title)
	}
}

// A book across disc folders that number their tracks per disc, with no
// disc number, takes its places folder by folder, in the discs' order.
func TestABookAcrossDiscFoldersIsNumberedFolderByFolder(t *testing.T) {
	for _, discs := range [][2]string{{"CD1", "CD2"}, {"CD2", "CD10"}} {
		t.Run(discs[0]+" and "+discs[1], func(t *testing.T) {
			ctx, svc, uc := managedUploadFixture(t)
			dir := t.TempDir()
			yes := true
			b, err := svc.Ingest.CreateUploadBatch(ctx, uc, UploadBatchCreateParams{Grouping: groupingAlbum, MediaType: "audiobook", Identify: &yes})
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range []struct{ name, track, folder string }{
				{"later-01", "1", "Ann Author/Disc Book/" + discs[1]},
				{"first-02", "2", "Ann Author/Disc Book/" + discs[0]},
				{"first-01", "1", "Ann Author/Disc Book/" + discs[0]},
			} {
				path := bookFile(t, dir, f.name, map[string]string{"TITLE": "Part " + f.name, "ARTIST": "Ann Author", "TRACKNUMBER": f.track})
				uploadPathIn(t, ctx, svc, uc, path, "audiobook", true, b.ID, f.folder)
			}
			done, err := svc.Ingest.CompleteUploadBatch(ctx, uc, b.ID)
			if err != nil || len(done.ReviewEntryIDs) != 1 {
				t.Fatalf("batch = %v (%v), want one entry", done.ReviewEntryIDs, err)
			}
			id := done.ReviewEntryIDs[0]
			_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			wantPartsOfOneBook(t, ctx, svc, id, said)
			wantCatalogPlaces(t, ctx, svc, id, map[string]int{"Part first-01": 1, "Part first-02": 2, "Part later-01": 3})
			if it := landedBook(t, ctx, svc, id); it.Title != "Disc Book" {
				t.Errorf("book = %q, want %q", it.Title, "Disc Book")
			}
		})
	}
}

// A book sent as auto from part folders that number their tracks from 1
// in each, with no disc number, is one book numbered folder by folder,
// the folders in the order of their numbers.
func TestABookInPartFoldersIsNumberedFolderByFolder(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	yes := true
	b, err := svc.Ingest.CreateUploadBatch(ctx, uc, UploadBatchCreateParams{Grouping: groupingAuto, MediaType: "audiobook", Identify: &yes})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct{ name, track, folder string }{
		{"p10-01", "1", "Part 10"},
		{"p2-02", "2", "Part 2"},
		{"p1-01", "1", "Part 1"},
		{"p2-01", "1", "Part 2"},
		{"p1-02", "2", "Part 1"},
	} {
		path := bookFile(t, dir, f.name, map[string]string{"TITLE": "Section " + f.name, "ARTIST": "Ann Author",
			"ALBUM": "Split Book", "TRACKNUMBER": f.track})
		uploadPathIn(t, ctx, svc, uc, path, "audiobook", true, b.ID, "Ann Author/Split Book/"+f.folder)
	}
	done, err := svc.Ingest.CompleteUploadBatch(ctx, uc, b.ID)
	if err != nil || len(done.ReviewEntryIDs) != 1 {
		t.Fatalf("batch = %v (%v), want one entry", done.ReviewEntryIDs, err)
	}
	id := done.ReviewEntryIDs[0]
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantPartsOfOneBook(t, ctx, svc, id, said)
	wantCatalogPlaces(t, ctx, svc, id, map[string]int{"Section p1-01": 1, "Section p1-02": 2, "Section p2-01": 3,
		"Section p2-02": 4, "Section p10-01": 5})
	if it := landedBook(t, ctx, svc, id); it.Title != "Split Book" {
		t.Errorf("book = %q, want %q", it.Title, "Split Book")
	}
}

// sentFile is one batch member: its name, track number and the folder
// it was sent from.
type sentFile struct{ name, track, folder string }

// batchUnit uploads files naming one album as a batch and answers the
// single entry it opened.
func batchUnit(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, grouping, media string, files []sentFile) string {
	t.Helper()
	dir := t.TempDir()
	yes := true
	b, err := svc.Ingest.CreateUploadBatch(ctx, uc, UploadBatchCreateParams{Grouping: grouping, MediaType: media, Identify: &yes})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		path := bookFile(t, dir, f.name, map[string]string{"TITLE": "Piece " + f.name, "ARTIST": "Ann Artist",
			"ALBUM": "Sent Whole", "TRACKNUMBER": f.track})
		uploadPathIn(t, ctx, svc, uc, path, media, true, b.ID, f.folder)
	}
	done, err := svc.Ingest.CompleteUploadBatch(ctx, uc, b.ID)
	if err != nil || len(done.ReviewEntryIDs) != 1 {
		t.Fatalf("batch = %v (%v), want one entry", done.ReviewEntryIDs, err)
	}
	return done.ReviewEntryIDs[0]
}

// unitOrder is an entry's files by name, in the order it holds them.
func unitOrder(t *testing.T, ctx context.Context, svc *Library, id string) string {
	t.Helper()
	_, p := decidedEntry(t, ctx, svc, id)
	names := make([]string, 0, len(p.Tracks))
	for _, doc := range p.Tracks {
		base := filepath.Base(doc.Path)
		names = append(names, strings.TrimSuffix(base, filepath.Ext(base)))
	}
	return strings.Join(names, ",")
}

// wantPlaces fails unless a decided book holds its parts, titled prefix
// and their names, at 1..n in the given order of their names.
func wantPlaces(t *testing.T, ctx context.Context, svc *Library, id, prefix string, order []string) {
	t.Helper()
	want := make(map[string]int, len(order))
	for i, name := range order {
		want[prefix+name] = i + 1
	}
	wantCatalogPlaces(t, ctx, svc, id, want)
}

// wantCatalogPlaces fails unless the book a decided entry landed on holds
// each part, known by its title, at the given place.
func wantCatalogPlaces(t *testing.T, ctx context.Context, svc *Library, id string, want map[string]int) {
	t.Helper()
	refs, err := svc.lib.ItemFiles(ctx, landedBook(t, ctx, svc, id).PID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, r := range refs {
		tags, _, err := parseFileTags(ctx, string(r.Path))
		if err != nil {
			t.Fatal(err)
		}
		got[tags["TITLE"]] = r.Position
	}
	if !maps.Equal(got, want) {
		t.Errorf("places = %v, want %v", got, want)
	}
}

// Music sent from plain folders, numbered from 1 in each, comes out
// folder by folder under either grouping, not interleaved by number.
func TestMusicFromSideFoldersKeepsFolderOrder(t *testing.T) {
	files := []sentFile{
		{"b-01", "1", "Band/Record/Side B"},
		{"a-02", "2", "Band/Record/Side A"},
		{"b-02", "2", "Band/Record/Side B"},
		{"a-01", "1", "Band/Record/Side A"},
	}
	for _, grouping := range []string{groupingAlbum, groupingAuto} {
		t.Run(grouping, func(t *testing.T) {
			ctx, svc, uc := managedUploadFixture(t)
			id := batchUnit(t, ctx, svc, uc, grouping, "music", files)
			if got, want := unitOrder(t, ctx, svc, id), "a-01,a-02,b-01,b-02"; got != want {
				t.Errorf("order = %s, want %s", got, want)
			}
		})
	}
}

// Disc and track numbers that carry their totals ("3/12", "3 of 12") order
// by the number before the total under either grouping.
func TestNumbersWithTotalsOrderByTheNumber(t *testing.T) {
	files := []struct{ name, disc, track string }{
		{"a", "1/2", "2/12"},
		{"b", "1/2", "1/12"},
		{"d", "2 of 2", "2 of 12"},
		{"c", "2/2", "1/12"},
	}
	for _, grouping := range []string{groupingAlbum, groupingAuto} {
		t.Run(grouping, func(t *testing.T) {
			ctx, svc, uc := managedUploadFixture(t)
			dir := t.TempDir()
			yes := true
			b, err := svc.Ingest.CreateUploadBatch(ctx, uc, UploadBatchCreateParams{Grouping: grouping, MediaType: "music", Identify: &yes})
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range files {
				path := bookFile(t, dir, f.name, map[string]string{"TITLE": "Piece " + f.name, "ARTIST": "Ann Artist",
					"ALBUM": "Sent Whole", "DISCNUMBER": f.disc, "TRACKNUMBER": f.track})
				uploadPathIn(t, ctx, svc, uc, path, "music", true, b.ID, "Ann Artist/Sent Whole")
			}
			done, err := svc.Ingest.CompleteUploadBatch(ctx, uc, b.ID)
			if err != nil || len(done.ReviewEntryIDs) != 1 {
				t.Fatalf("batch = %v (%v), want one entry", done.ReviewEntryIDs, err)
			}
			if got, want := unitOrder(t, ctx, svc, done.ReviewEntryIDs[0]), "b,a,c,d"; got != want {
				t.Errorf("order = %s, want %s", got, want)
			}
		})
	}
}

// A book in numbered part folders holding disc folders is numbered part
// by part and disc by disc, each level by the number its name carries.
func TestABookInNestedPartAndDiscFoldersIsNumberedInOrder(t *testing.T) {
	files := []sentFile{
		{"p10c1-01", "1", "Ann Author/Long Book/Part 10/CD1"},
		{"p2c10-01", "1", "Ann Author/Long Book/Part 2/CD10"},
		{"p1c1-02", "2", "Ann Author/Long Book/Part 1/CD1"},
		{"p2c2-01", "1", "Ann Author/Long Book/Part 2/CD2"},
		{"p2c1-01", "1", "Ann Author/Long Book/Part 2/CD1"},
		{"p1c1-01", "1", "Ann Author/Long Book/Part 1/CD1"},
	}
	order := []string{"p1c1-01", "p1c1-02", "p2c1-01", "p2c2-01", "p2c10-01", "p10c1-01"}
	for _, grouping := range []string{groupingAlbum, groupingAuto} {
		t.Run(grouping, func(t *testing.T) {
			ctx, svc, uc := managedUploadFixture(t)
			id := batchUnit(t, ctx, svc, uc, grouping, "audiobook", files)
			_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			wantPartsOfOneBook(t, ctx, svc, id, said)
			wantPlaces(t, ctx, svc, id, "Piece ", order)
		})
	}
}

// Music sent from part folders and decided as an audiobook is numbered
// in the order it held as music, folder by folder.
func TestMusicDecidedAsABookKeepsItsFolderOrder(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	id := batchUnit(t, ctx, svc, uc, groupingAlbum, "music", []sentFile{
		{"p2-01", "1", "Ann Artist/Sent Whole/Part 2"},
		{"p1-02", "2", "Ann Artist/Sent Whole/Part 1"},
		{"p2-02", "2", "Ann Artist/Sent Whole/Part 2"},
		{"p1-01", "1", "Ann Artist/Sent Whole/Part 1"},
	})
	order := []string{"p1-01", "p1-02", "p2-01", "p2-02"}
	if got := unitOrder(t, ctx, svc, id); got != strings.Join(order, ",") {
		t.Errorf("music order = %s, want %s", got, strings.Join(order, ","))
	}
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "audiobook", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantPartsOfOneBook(t, ctx, svc, id, said)
	wantPlaces(t, ctx, svc, id, "Piece ", order)
}

// A book whose stamped parts began landing finishes as one book when
// the decision is retried.
func TestAStampedBookRetriedAfterItsFirstPartFinishesOneBook(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book",
		chapterPart(t, dir, "retried-1", "Chapter One"), chapterPart(t, dir, "retried-2", "Chapter Two"))
	landingFirstOnly(svc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err == nil {
		t.Fatal("the first attempt stood, want it stopped by the failing move")
	}
	if _, p := decidedEntry(t, ctx, svc, id); p.Tracks[0].PID == "" || p.Tracks[1].PID != "" {
		t.Fatalf("after the first attempt: pids %q / %q, want the first part landed alone", p.Tracks[0].PID, p.Tracks[1].PID)
	}
	svc.Ingest.applyImportHook = nil
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantPartsOfOneBook(t, ctx, svc, id, said)
	if it := landedBook(t, ctx, svc, id); it.Title != "Unit Book" {
		t.Errorf("book = %q, want %q", it.Title, "Unit Book")
	}
}

// fragmentedPart is a book part as a list download often arrives: AAC in
// a fragmented MP4, whose tags cannot be rewritten.
func fragmentedPart(t *testing.T, dir, name, title string) string {
	t.Helper()
	data, err := os.ReadFile(chapterPart(t, t.TempDir(), name, title))
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, name+".m4a")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := waxflow.New().Transcode(context.Background(), container.BytesSource(data), "flac", f,
		waxflow.TranscodeOptions{Format: "aac", Container: waxflow.ContainerFragmented},
		waxflow.WithTags([]container.Tag{{Key: "ARTIST", Value: "Ann Author"}, {Key: "TITLE", Value: title}})); err != nil {
		t.Fatal(err)
	}
	return out
}

// A part whose file will not take the book's details still lands in its
// book at its place: the import files it there, whatever its tags say.
func TestAPartWhoseFileWillNotTakeAWriteLandsInItsBook(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Ann Author/Unit Book",
		chapterPart(t, dir, "frag-1", "Chapter One"), fragmentedPart(t, dir, "frag-2", "Chapter Two"))
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantPartsOfOneBook(t, ctx, svc, id, said)
	if it := landedBook(t, ctx, svc, id); it.Title != "Unit Book" {
		t.Errorf("book = %q, want %q", it.Title, "Unit Book")
	}
	wantCatalogPlaces(t, ctx, svc, id, map[string]int{"Chapter One": 1, "Chapter Two": 2})
}

// With no album and no folder, or a generic one, a book is titled by
// what its file names share, less numbering and part words, and when
// that leaves no word by an untitled title its entry's id tells apart.
func TestABookFromNoFolderIsTitledByItsFileNames(t *testing.T) {
	for _, tc := range []struct {
		names []string
		want  string
	}{
		{[]string{"The Quiet Year - Part 01.mp3", "The Quiet Year - Part 02.mp3"}, "The Quiet Year"},
		{[]string{"Dune_CD1_Track01.flac", "Dune_CD1_Track02.flac", "Dune_CD2_Track01.flac"}, "Dune"},
		{[]string{"Moby Dick (Unabridged) 001.mp3", "Moby Dick (Unabridged) 002.mp3"}, "Moby Dick (Unabridged)"},
		{[]string{"Beowulf Prologue.mp3", "Beowulf Part 1.mp3"}, "Beowulf"},
		{[]string{"Interstellar.mp3", "Interstate.mp3"}, ""},
		{[]string{"01 - Chapter 1.mp3", "02 - Chapter 2.mp3"}, ""},
		{[]string{"Chapter 01.mp3", "Chapter 02.mp3"}, ""},
		{[]string{"Part 1 - Side A.mp3", "Part 1 - Side B.mp3"}, ""},
	} {
		if got := sharedNameTitle(tc.names); got != tc.want {
			t.Errorf("sharedNameTitle(%q) = %q, want %q", tc.names, got, tc.want)
		}
	}
	docs := []reviewTrackDoc{{Path: "/s/a/01 - Chapter 1.mp3", Title: "Chapter 1"}, {Path: "/s/b/02 - Chapter 2.mp3", Title: "Chapter 2"}}
	first, second := newReviewID(), newReviewID()
	for _, folder := range []string{"", "Audiobooks", "MP3", "new folder", " Untitled "} {
		got := bookUnitTitle(nil, docs, folder, first)
		if !strings.HasPrefix(got, untitledAudiobook+" (") || got != bookUnitTitle(nil, docs, folder, first) {
			t.Errorf("a book nothing names, from %q = %q, want a stable untitled title", folder, got)
		}
		if other := bookUnitTitle(nil, docs, folder, second); other == got {
			t.Errorf("two books nothing names are both %q, want them told apart", got)
		}
	}
	named := []reviewTrackDoc{{Path: "/s/a/The Quiet Year - Part 01.mp3"}, {Path: "/s/b/The Quiet Year - Part 02.mp3"}}
	if got := bookUnitTitle(nil, named, "Downloads", first); got != "The Quiet Year" {
		t.Errorf("a book from a generic folder = %q, want its file names' title", got)
	}
	if got := bookUnitTitle(nil, named, "Audio Diaries", first); got != "Audio Diaries" {
		t.Errorf("a book from a folder naming it = %q, want the folder", got)
	}
	if got := bookUnitTitle(&reviewOverride{Album: "Typed"}, docs, "Folder", first); got != "Typed" {
		t.Errorf("a typed title = %q, want it to win", got)
	}
	// A typed track title is ignored on a unit of several files.
	if got := bookUnitTitle(&reviewOverride{Title: "Chapter 1"}, docs, "Folder", first); got != "Folder" {
		t.Errorf("a typed track title = %q, want the folder", got)
	}
}

// untitledPart writes one MP3 part of a rip that names nothing: no
// album, no artist, no title.
func untitledPart(t *testing.T, dir, name string) string {
	t.Helper()
	paths, err := fixtures.Generate(dir, fixtures.Spec{
		Name: name, Codec: fixtures.CodecMP3, Duration: 2 * time.Second, Tags: map[string]string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths[0]
}

// Two rips that name nothing, sent as audiobooks one after the other,
// are two books each holding its own parts once: a book nothing names
// is titled for its own entry, so the two never share the catalog's key.
func TestTwoBooksNothingNamesStayTwoBooks(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	var ids []string
	for range 2 {
		dir := t.TempDir()
		ids = append(ids, pendingUnitOf(t, ctx, svc, uc, "audiobook",
			untitledPart(t, dir, "Track 01"), untitledPart(t, dir, "Track 02")))
	}
	books := map[model.PID]string{}
	for _, id := range ids {
		_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		wantPartsOfOneBook(t, ctx, svc, id, said)
		it := landedBook(t, ctx, svc, id)
		books[it.PID] = it.Title
		if !strings.HasPrefix(it.Title, untitledAudiobook) {
			t.Errorf("book = %q, want it titled as untitled", it.Title)
		}
		if names := bookFileNames(t, ctx, svc, it.PID); len(names) != 2 {
			t.Errorf("book %q holds %q, want its two parts once each", it.Title, names)
		}
		e, err := svc.db.ReviewEntryByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if e.Title != it.Title {
			t.Errorf("entry titled %q, book %q: want the title the entry opened with", e.Title, it.Title)
		}
	}
	if len(books) != 2 {
		t.Fatalf("books = %v, want two", books)
	}
}

// A folder named for a format or a container names no book: its parts
// are titled by what their file names share.
func TestABookFromAGenericFolderIsTitledByItsFileNames(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnitIn(t, ctx, svc, uc, "audiobook", "Downloads/MP3",
		chapterPart(t, dir, "The Quiet Year - Part 01", "Chapter One"),
		chapterPart(t, dir, "The Quiet Year - Part 02", "Chapter Two"))
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	wantPartsOfOneBook(t, ctx, svc, id, said)
	if it := landedBook(t, ctx, svc, id); it.Title != "The Quiet Year" {
		t.Errorf("book = %q, want %q", it.Title, "The Quiet Year")
	}
}

// mp3Part writes one MP3 part of a book with the given tags.
func mp3Part(t *testing.T, dir, name string, tags map[string]string) string {
	t.Helper()
	paths, err := fixtures.Generate(dir, fixtures.Spec{
		Name: name, Codec: fixtures.CodecMP3, Duration: 2 * time.Second, Tags: tags,
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths[0]
}

// creditedFile is one batch member naming its album, artist and album
// artist.
type creditedFile struct{ name, track, folder, artist, albumArtist string }

// creditedBatch sends files naming the album "The Book" as an auto batch
// of the medium and answers the entries it opened.
func creditedBatch(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, media string, files []creditedFile) []string {
	t.Helper()
	dir := t.TempDir()
	yes := true
	b, err := svc.Ingest.CreateUploadBatch(ctx, uc, UploadBatchCreateParams{Grouping: groupingAuto, MediaType: media, Identify: &yes})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		tags := map[string]string{"TITLE": "Section " + f.name, "ARTIST": f.artist, "ALBUM": "The Book", "TRACKNUMBER": f.track}
		if f.albumArtist != "" {
			tags["ALBUMARTIST"] = f.albumArtist
		}
		uploadPathIn(t, ctx, svc, uc, mp3Part(t, dir, f.name, tags), media, true, b.ID, f.folder)
	}
	done, err := svc.Ingest.CompleteUploadBatch(ctx, uc, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	return done.ReviewEntryIDs
}

// A book's parts in part folders that share an album, a narrator
// credited beside the author on some, are one book in folder then track
// order, filed under the name every part credits, whichever part
// credits the narrator: in an audiobook batch the album groups them, and
// the stamp keys the book through its album artist, leaving each part's
// artist as it was sent. Sent as music they stay apart, as music
// clusters by artist.
func TestABooksPartsCreditingANarratorAreOneBook(t *testing.T) {
	for _, tc := range []struct{ name, first, second string }{
		{"author first", "Author", "Author; Narrator"},
		{"narrator first", "Author; Narrator", "Author"},
	} {
		files := []creditedFile{
			{name: "p2-01", track: "1", folder: "Book/Part 2", artist: tc.second},
			{name: "p1-02", track: "2", folder: "Book/Part 1", artist: tc.first},
			{name: "p2-02", track: "2", folder: "Book/Part 2", artist: tc.second},
			{name: "p1-01", track: "1", folder: "Book/Part 1", artist: tc.first},
		}
		sent := map[string]string{}
		for _, f := range files {
			sent["Section "+f.name] = f.artist
		}
		t.Run(tc.name+"/audiobook", func(t *testing.T) {
			ctx, svc, uc := managedUploadFixture(t)
			ids := creditedBatch(t, ctx, svc, uc, "audiobook", files)
			if len(ids) != 1 {
				t.Fatalf("the batch opened %d entries, want one", len(ids))
			}
			_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, ids[0], "as-is", "", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			wantPartsOfOneBook(t, ctx, svc, ids[0], said)
			wantPlaces(t, ctx, svc, ids[0], "Section ", []string{"p1-01", "p1-02", "p2-01", "p2-02"})
			it := landedBook(t, ctx, svc, ids[0])
			if it.Title != "The Book" || it.Artist != "Author" {
				t.Errorf("book = %q by %q, want %q by %q", it.Title, it.Artist, "The Book", "Author")
			}
			bd, err := svc.lib.Book(ctx, it.PID)
			if err != nil {
				t.Fatal(err)
			}
			if len(bd.Files) != 4 {
				t.Errorf("book holds %d files, want its four parts", len(bd.Files))
			}
			for _, f := range bd.Files {
				file, err := svc.lib.File(ctx, f.FilePID)
				if err != nil {
					t.Fatal(err)
				}
				tags, _, err := parseFileTags(ctx, string(file.Path))
				if err != nil {
					t.Fatal(err)
				}
				if want := sent[tags["TITLE"]]; tags["ARTIST"] != want || tags["ALBUMARTIST"] != "Author" {
					t.Errorf("%s ARTIST %q ALBUMARTIST %q, want the artist sent (%q) and the author", tags["TITLE"], tags["ARTIST"], tags["ALBUMARTIST"], want)
				}
			}
			_, p := decidedEntry(t, ctx, svc, ids[0])
			for _, doc := range p.Tracks {
				if want := sent[doc.Tags["TITLE"]]; doc.Tags["ARTIST"] != want {
					t.Errorf("%s recorded ARTIST %q, want %q", doc.Tags["TITLE"], doc.Tags["ARTIST"], want)
				}
			}
		})
		t.Run(tc.name+"/music", func(t *testing.T) {
			ctx, svc, uc := managedUploadFixture(t)
			if ids := creditedBatch(t, ctx, svc, uc, "music", files); len(ids) != 2 {
				t.Errorf("the music batch opened %d entries, want one per artist", len(ids))
			}
		})
	}
}

// One album by two album artists, sent together from one folder as an
// audiobook batch, is two books: an album artist is the book's author.
func TestOneAlbumByTwoAuthorsIsTwoBooks(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	ids := creditedBatch(t, ctx, svc, uc, "audiobook", []creditedFile{
		{name: "a-01", track: "1", folder: "Stories", artist: "Ann Author", albumArtist: "Ann Author"},
		{name: "b-01", track: "1", folder: "Stories", artist: "Bea Writer", albumArtist: "Bea Writer"},
		{name: "a-02", track: "2", folder: "Stories", artist: "Ann Author", albumArtist: "Ann Author"},
		{name: "b-02", track: "2", folder: "Stories", artist: "Bea Writer", albumArtist: "Bea Writer"},
	})
	if len(ids) != 2 {
		t.Fatalf("the batch opened %d entries, want one per author", len(ids))
	}
	books := map[model.PID]bool{}
	for _, id := range ids {
		_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		wantPartsOfOneBook(t, ctx, svc, id, said)
		books[landedBook(t, ctx, svc, id).PID] = true
	}
	if len(books) != 2 {
		t.Errorf("books = %v, want two", books)
	}
}

// A book is named for the folder its parts were sent from, a disc or
// part subfolder read as its parent. Batch paths are slash paths on
// every server, Windows included.
func TestABookIsNamedForTheFolderItsPartsWereSentFrom(t *testing.T) {
	for _, tc := range []struct {
		dirs []string
		want string
	}{
		{[]string{"Wren Hollis/The Hours/CD1", "Wren Hollis/The Hours/CD2"}, "The Hours"},
		{[]string{"Wren Hollis/The Hours/Part 1", "Wren Hollis/The Hours/Part 2"}, "The Hours"},
		{[]string{"Wren Hollis/The Hours", "Wren Hollis/The Hours/Disc 2"}, "The Hours"},
		{[]string{"Wren Hollis/The Hours/CD1"}, "The Hours"},
		{[]string{"Wren Hollis/The Hours/Part 1", "Wren Hollis/The Hours/Part 1"}, "The Hours"},
		{[]string{"Wren Hollis/The Hours"}, "The Hours"},
		{[]string{"Shelf/First", "Shelf/Second"}, "Shelf"},
		{[]string{"First", "Second"}, ""},
		{[]string{"", ""}, ""},
	} {
		if got := unitFolderName(tc.dirs); got != tc.want {
			t.Errorf("unitFolderName(%q) = %q, want %q", tc.dirs, got, tc.want)
		}
	}
}

// A decision retried after part of a book landed lands the rest on the
// book the first attempt made, and does not move the landed part again.
func TestARetriedBookDecisionFinishesTheBookItStarted(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnitOf(t, ctx, svc, uc, "audiobook",
		bookPart(t, dir, "part-1", "Chapter One", "1"), bookPart(t, dir, "part-2", "Chapter Two", "2"))
	landingFirstOnly(svc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err == nil {
		t.Fatal("the first attempt stood, want it stopped by the failing move")
	}
	svc.Ingest.applyImportHook = nil
	_, p := decidedEntry(t, ctx, svc, id)
	if p.Tracks[0].PID == "" || p.Tracks[1].PID != "" {
		t.Fatalf("after the first attempt: pids %q / %q, want the first part landed alone", p.Tracks[0].PID, p.Tracks[1].PID)
	}
	var planned []int
	svc.Ingest.planUnitHook = func(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error) {
		planned = append(planned, len(files))
		return svc.lib.ImportAcquiredUnit(ctx, files, kind, meta)
	}
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(planned, []int{1}) {
		t.Errorf("the retry planned %v files, want the one still staged alone", planned)
	}
	wantPartsOfOneBook(t, ctx, svc, id, said)
}

// A completion whose duplicate check could not run keeps the warning the
// session opened with: only a check that ran answers for the bytes.
func TestACompletionThatCouldNotCheckKeepsTheOpeningWarning(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	path := flacTagged(t, "twelve", map[string]string{"TITLE": "Twelve", "ARTIST": "Twelve Band", "ALBUM": "Twelve Album"})
	uploadPathAsking(t, ctx, svc, uc, path, false, "")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	no := false
	up, err := svc.Ingest.CreateUpload(ctx, uc, UploadCreateParams{
		FileName: "twelve.flac", SizeBytes: int64(len(data)), MediaType: "music",
		SHA256: hex.EncodeToString(sum[:]), Identify: &no,
	})
	if err != nil {
		t.Fatal(err)
	}
	if up.Duplicate == nil {
		t.Fatal("the same bytes opened with no warning")
	}
	if _, err := svc.Ingest.AppendUploadData(ctx, uc, up.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	svc.Ingest.planUnitHook = func(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error) {
		if meta.Copy {
			return nil, errors.New("the catalog could not be read")
		}
		return svc.lib.ImportAcquiredUnit(ctx, files, kind, meta)
	}
	done, err := svc.Ingest.CompleteUpload(ctx, uc, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.Duplicate == nil || done.Duplicate.Kind != "content" || done.State != uploadStaged {
		t.Fatalf("after a check that could not run = %s with duplicate %+v, want the content warning kept and the copy waiting", done.State, done.Duplicate)
	}
}

// With no library named and several that could hold an entry, the
// strictest mode among them governs, and singles apply themselves only
// where every one lets them.
func TestAnUntargetedEntryFollowsTheStrictestOfItsLibraries(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixtureWith(t, nil, Root{Name: "second", Path: t.TempDir(), Managed: true})
	libs, err := svc.lib.Libraries(ctx)
	if err != nil || len(libs) != 2 {
		t.Fatalf("libraries = %d (%v), want 2", len(libs), err)
	}
	entry := &wdb.ReviewEntry{MediaType: "music"}
	for _, tc := range []struct {
		modes   [2]string
		singles [2]bool
		mode    string
		single  bool
	}{
		{[2]string{matchingReview, matchingReview}, [2]bool{true, true}, matchingReview, true},
		{[2]string{matchingReview, matchingAuto}, [2]bool{true, false}, matchingReview, false},
		{[2]string{matchingOff, matchingReview}, [2]bool{false, true}, matchingReview, false},
		{[2]string{matchingAuto, matchingOff}, [2]bool{true, true}, matchingAuto, true},
		{[2]string{matchingAuto, matchingAuto}, [2]bool{false, false}, matchingAuto, false},
		{[2]string{matchingOff, matchingOff}, [2]bool{true, true}, matchingOff, true},
	} {
		for i, lib := range libs {
			pid := apiPID(PrefixLibrary, lib.PID)
			if err := svc.Ingest.SetLibraryMatching(ctx, uc, pid, LibraryMatching{Mode: tc.modes[i], SinglesAutoApply: tc.singles[i]}); err != nil {
				t.Fatal(err)
			}
		}
		if got := svc.Ingest.matchingModeFor(ctx, entry); got != tc.mode {
			t.Errorf("modes %v: mode = %q, want %q", tc.modes, got, tc.mode)
		}
		if got := svc.Ingest.singlesAutoApplyFor(ctx, entry); got != tc.single {
			t.Errorf("singles %v: singles apply themselves = %v, want %v", tc.singles, got, tc.single)
		}
	}
}

// queuedMatches counts the identify jobs queued, leased or not.
func queuedMatches(t *testing.T, ctx context.Context, svc *Library) int {
	t.Helper()
	var n int
	if err := svc.db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM match_queue`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A decision taken while the entry's identification runs leaves it
// decided and no longer identifying, and the run's job leaves the queue:
// a decided row marked identifying spins on its queue row for good.
func TestADecisionWhileIdentifyingLeavesNoSpinner(t *testing.T) {
	for _, action := range []string{"skip", "as-is"} {
		t.Run(action, func(t *testing.T) {
			rel := &match.Release{MBID: "rel-spin", ReleaseGroupMBID: "rg-spin", Title: "Unit Album",
				Artist: "Unit Band", Year: 2015, Media: 1, Tracks: []match.ReleaseTrack{{
					RecordingMBID: "00000000-0000-4000-8000-0000000000c1", Title: "Spin Down", Position: 1, DurationSec: 2,
				}}}
			src := &heldRelease{rel: rel, entered: make(chan struct{}), release: make(chan struct{})}
			ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) { cfg.MatchSource = src })
			id := pendingUnit(t, ctx, svc, uc, unitTrack(t, t.TempDir(), "spin", "Spin Down", "1"))

			drained := make(chan struct{})
			go func() {
				defer close(drained)
				for n := 0; n < 10 && svc.Ingest.DrainMatchQueue(ctx); n++ {
				}
			}()
			select {
			case <-src.entered:
			case <-time.After(20 * time.Second):
				t.Fatal("identification never reached the source")
			}
			_, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, action, "", "", nil)
			close(src.release)
			if err != nil {
				t.Fatalf("%s while identifying: %v", action, err)
			}
			select {
			case <-drained:
			case <-time.After(30 * time.Second):
				t.Fatal("identification did not finish")
			}
			row, err := svc.db.ReviewEntryByID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if row.Status == reviewPending || row.Identifying {
				t.Errorf("entry = %s, identifying %v; want it decided and not identifying", row.Status, row.Identifying)
			}
			if n := queuedMatches(t, ctx, svc); n != 0 {
				t.Errorf("identify jobs left = %d, want none", n)
			}
		})
	}
}

// A search again landing after a run wrote its result and before its job
// completed keeps the job, so the new search runs and the entry stops
// identifying.
func TestASearchAgainAsARunCompletesStillRuns(t *testing.T) {
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) { cfg.MatchSource = bestReleases{} })
	id := pendingUnit(t, ctx, svc, uc, unitTrack(t, t.TempDir(), "again", "Quiet Wire", "1"))
	runs := 0
	svc.Ingest.identifiedHook = func(entry string) {
		if entry != id {
			return
		}
		if runs++; runs > 1 {
			return
		}
		if _, err := svc.Ingest.ReidentifyEntry(ctx, uc, id, ReviewOverrideDTO{Title: "Quiet Wire"}); err != nil {
			t.Errorf("search again: %v", err)
		}
	}
	drainIdentify(t, ctx, svc)
	if runs != 2 {
		t.Errorf("identify runs completed = %d, want the first and the new search", runs)
	}
	row, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	_, p := decidedEntry(t, ctx, svc, id)
	if row.Identifying || p.Override == nil || len(p.Candidates) == 0 {
		t.Errorf("entry identifying %v, override %+v, %d candidates; want the new search run and done",
			row.Identifying, p.Override, len(p.Candidates))
	}
	if n := queuedMatches(t, ctx, svc); n != 0 {
		t.Errorf("identify jobs left = %d, want none", n)
	}
}

// An administrator, the person who decided, and the uploader of an entry
// that applied itself may revert it. The uploader of an entry somebody
// else decided may not.
func TestWhoMayRevertAnEntry(t *testing.T) {
	f := openApprovalFixture(t, approvalSetup{})
	member := memberCtx(t, f.ctx, f.svc, "uploader")
	for _, tc := range []struct {
		name      string
		decidedBy string
		caller    *UserCtx
		ok        bool
	}{
		{"the uploader of an auto-apply", "", member, true},
		{"the uploader of an administrator's approval", f.uc.ID, member, false},
		{"the decider", member.ID, member, true},
		{"an administrator", member.ID, f.uc, true},
	} {
		id, _ := f.approve(t)
		row, err := f.svc.db.ReviewEntryByID(f.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		row.UploadedBy, row.DecidedBy = member.ID, tc.decidedBy
		if tc.decidedBy == "" {
			row.Status, row.Auto = reviewAutoApplied, true
		}
		if err := f.svc.db.UpdateReviewEntry(f.ctx, row); err != nil {
			t.Fatal(err)
		}
		_, _, err = f.svc.Ingest.RevertReviewEntry(f.ctx, tc.caller, id)
		switch {
		case tc.ok && err != nil:
			t.Errorf("%s reverting: %v, want it reverted", tc.name, err)
		case !tc.ok && KindOf(err) != KindForbidden:
			t.Errorf("%s reverting: %v, want forbidden", tc.name, err)
		}
		if !tc.ok {
			// Cleared for the next approval of the same item.
			if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
				t.Fatal(err)
			}
		}
	}
}
