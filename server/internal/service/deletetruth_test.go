package service

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/trash"
)

// A delete the request's own cancellation reaches mid-run still finishes
// and is recorded: a started delete is not cut short with what moved
// left out of the record.
func TestACanceledDeleteFinishesAndIsRecorded(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _, tracks := newTrashFixture(t, "Gone")
	tr := tracks["Gone"]
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	svc.Tools.deleteApplyHook = func(context.Context) { cancel() }
	res, err := svc.Tools.DeleteItems(request, admin, []string{tr.pid}, "trash", false)
	if err != nil || res.Trashed != 1 {
		t.Fatalf("a delete whose request ended mid-run = %+v, %v; want it finished", res, err)
	}
	if _, err := os.Stat(tr.path); !os.IsNotExist(err) {
		t.Fatalf("the file is still in place: %v", err)
	}
	if got := auditDetails(t, ctx, svc, "items.delete"); len(got) != 1 || got[0]["trashed"] != float64(1) {
		t.Fatalf("items.delete audits = %v, want the delete recorded with what moved", got)
	}
}

// A delete whose every file the catalog skipped as it ran, its library
// flagged read-only after the plan, moved nothing, so it is refused and
// recorded as refused rather than answered as done.
func TestADeleteSkippedWholeAsItRanIsRefused(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _, tracks := newTrashFixture(t, "Flagged")
	tr := tracks["Flagged"]
	svc.Tools.deleteApplyHook = func(ctx context.Context) {
		libs, err := svc.lib.Libraries(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		for _, lib := range libs {
			if _, err := svc.lib.SetLibraryReadOnly(ctx, lib.PID, true); err != nil {
				t.Error(err)
			}
		}
	}
	if _, err := svc.Tools.DeleteItems(ctx, admin, []string{tr.pid}, "trash", false); KindOf(err) != KindReadOnly {
		t.Fatalf("delete = %v (kind %q), want read-only", err, KindOf(err))
	}
	trashFileStillThere(t, tr.path, "the skipped track")
	if got := auditDetails(t, ctx, svc, "items.delete"); len(got) != 0 {
		t.Errorf("items.delete audits = %v, want none for a delete that moved nothing", got)
	}
	if got := auditDetails(t, ctx, svc, "items.delete.refused"); len(got) != 1 {
		t.Errorf("items.delete.refused audits = %v, want the refusal recorded", got)
	}
}

// A permanent delete whose file left the disk before the catalog's write
// failed (a full data volume, a database busy past its timeout) changed
// something, so it answers what happened rather than a refusal.
func TestAPermanentDeleteWhoseCatalogWriteFailedSaysTheFileWent(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _, tracks := newTrashFixture(t, "Doomed")
	tr := tracks["Doomed"]
	execCatalog(t, svc.catalogPath, `CREATE TRIGGER refuse_detach BEFORE DELETE ON file
		BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	res, err := svc.Tools.DeleteItems(ctx, admin, []string{tr.pid}, "permanent", false)
	if err != nil {
		t.Fatalf("a delete whose file left the disk = %v, want its result", err)
	}
	if res.Failed != 1 || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "was deleted, but the catalog still lists it") {
		t.Errorf("result = %+v, want the one file said deleted though the catalog still lists it", res)
	}
	if _, err := os.Stat(tr.path); !os.IsNotExist(err) {
		t.Fatalf("the file is still in place: %v", err)
	}
	if got := auditDetails(t, ctx, svc, "items.delete.refused"); len(got) != 0 {
		t.Errorf("items.delete.refused audits = %v, want none", got)
	}
	if got := auditDetails(t, ctx, svc, "items.delete"); len(got) != 1 {
		t.Errorf("items.delete audits = %v, want the delete recorded", got)
	}
}

// A resolve whose every move failed for a reason other than a refused
// write is recorded as refused, as the same failure through a delete is.
func TestAnUpgradeThatMovedNothingIsAuditedAsRefused(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, paths, pids := twoTrackFixture(t)
	svc.Tools.deleteApplyHook = func(context.Context) {
		if err := os.Remove(paths[1]); err != nil {
			t.Error(err)
		}
	}
	if _, err := svc.Health.ResolveUpgrade(ctx, uc, UpgradeResolveDTO{KeepItemPID: pids[0], RemoveItemPIDs: []string{pids[1]}}); KindOf(err) != KindInternal {
		t.Fatalf("resolve of a vanished file = %v (kind %q), want internal", err, KindOf(err))
	}
	if got := auditDetails(t, ctx, svc, "items.delete.refused"); len(got) != 1 || got[0]["reason"] != "quality-upgrade" {
		t.Fatalf("items.delete.refused audits = %v, want the refused resolve recorded", got)
	}
}

// A trashed file whose library the server no longer holds is named by
// its file alone, never by the server's folders.
func TestATrashedFileOfAGoneLibraryIsNamedByItsFile(t *testing.T) {
	t.Parallel()
	_, svc, _ := openEnrichFixture(t, func(*Config) {})
	gone := filepath.Join(string(filepath.Separator), "srv", "gone", "Album", "song.flac")
	if got := svc.Tools.trashEntryName(model.TrashEntry{OrigDisplay: gone, LibraryPID: "01ARZ3NDEKTSV4RRFFQ69G5FAV"}); got != "song.flac" {
		t.Fatalf("name = %q, want the file's own name", got)
	}
}

// A failed delete says where it left the file: in place, gone from the
// disk though the catalog still lists it (a permanent delete whose
// catalog write failed), or in the trash with no record yet (a trash
// move whose catalog write and move back both failed).
func TestAFailedDeleteSaysWhereItLeftTheFile(t *testing.T) {
	t.Parallel()
	root := filepath.Join(string(filepath.Separator), "srv", "music")
	a := trash.Action{Src: filepath.Join(root, "Album", "song.flac"), Root: root}
	failed := func(disk trash.DiskState, trashPath string) stayedFile {
		return stayedFile{why: "database is locked", failure: trash.Failure{Src: a.Src, Disk: disk, TrashPath: trashPath}}
	}
	if got := stayedWarning(a, failed(trash.DiskInPlace, "")); got != "song.flac stayed: database is locked" {
		t.Errorf("a file in place = %q", got)
	}
	if got := stayedWarning(a, failed(trash.DiskRemoved, "")); got != "song.flac was deleted, but the catalog still lists it: database is locked" {
		t.Errorf("a removed file = %q", got)
	}
	stranded := filepath.Join(root, model.TrashDirName, "01JZX5N8QW3F4V9T2B7KDENTRY0", "song.flac")
	got := stayedWarning(a, failed(trash.DiskStranded, stranded))
	if !strings.Contains(got, "song.flac went to the trash") || !strings.Contains(got, model.TrashDirName+"/01JZX5N8QW3F4V9T2B7KDENTRY0/song.flac") ||
		strings.Contains(got, root) {
		t.Errorf("a stranded file = %q, want it said in the trash, by its place in the library", got)
	}
	if got := stayedWarning(a, stayedFile{why: "library is read-only", code: trash.SkipReadOnly}); got != "song.flac stayed: library is read-only" {
		t.Errorf("a skipped file = %q", got)
	}
}

// A failed file's audit record says where the delete left it, as its
// warning does: a permanent delete's file gone from the disk is not one
// that stayed.
func TestAFailedFileIsAuditedWithWhereItLeftIt(t *testing.T) {
	t.Parallel()
	const file, item = model.PID("01JZX5N8QW3F4V9T2B7KDFILEA0"), model.PID("01JZX5N8QW3F4V9T2B7KDITEMA0")
	a := trash.Action{ItemPID: item, FilePID: file, Src: "/srv/music/Album/song.flac", Root: "/srv/music"}
	plan := &trash.Plan{Mode: model.DeletePermanent, Actions: []trash.Action{a}}
	f := trash.Failure{FilePID: file, Src: a.Src, Disk: trash.DiskRemoved, Err: "database is locked"}
	rep := &trash.Report{Errored: 1, Failures: []trash.Failure{f}}
	stayed := map[model.PID]stayedFile{file: {why: "database is locked", failure: f}}
	d := newDeletion(nil)
	d.apiPIDs[item] = "tr-1"
	want := map[string]string{"pid": "tr-1", "file": "song.flac", "reason": "database is locked", "disk": "removed"}
	got, _ := d.auditDetail(map[string]any{}, plan, rep, stayed)["failures"].([]map[string]string)
	if len(got) != 1 || !maps.Equal(got[0], want) {
		t.Errorf("delete audit failures = %v, want %v", got, want)
	}
	run := upgradeRun{plan: plan, rep: rep, stayed: stayed}
	got, _ = run.record(map[string]any{}, func(model.PID) string { return "tr-1" })["failures"].([]map[string]string)
	if len(got) != 1 || !maps.Equal(got[0], want) {
		t.Errorf("upgrade audit failures = %v, want %v", got, want)
	}
}

// An upgrade whose file a failed catalog write left in the trash says
// so, rather than that the file could not be moved.
func TestAnUpgradeSaysWhereAFailedWriteLeftItsFile(t *testing.T) {
	t.Parallel()
	root := filepath.Join(string(filepath.Separator), "srv", "music")
	a := trash.Action{Src: filepath.Join(root, "Album", "song.mp3"), Root: root}
	stranded := stayedFile{why: "database is locked", failure: trash.Failure{Src: a.Src, Disk: trash.DiskStranded,
		TrashPath: filepath.Join(root, model.TrashDirName, "01JZX5N8QW3F4V9T2B7KDENTRY0", "song.mp3")}}
	if got := upgradeLeftError(1, a, stranded).Msg; !strings.Contains(got, "song.mp3 went to the trash") || strings.Contains(got, "could not be moved") {
		t.Errorf("a stranded file = %q, want it said in the trash", got)
	}
	inPlace := stayedFile{why: "permission denied", failure: trash.Failure{Src: a.Src, Disk: trash.DiskInPlace}}
	if got := upgradeLeftError(1, a, inPlace).Msg; got != "1 of the files could not be moved to the trash: permission denied" {
		t.Errorf("a file in place = %q", got)
	}
}

// A resolve naming every track of a CUE rip moves the rip's file once,
// under the first of them: when the rip's folder refuses it, none of its
// tracks is recorded as removed, though another item's file went.
func TestAPartlyAppliedResolveKeepsEveryTrackOfARipThatStayed(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCueFixture(t)
	one, two, _ := carvedTracks(t, ctx, svc, uc)
	var whole []string
	for _, pid := range fixtureItemPIDs(t, ctx, svc, uc) {
		if pid != one && pid != two {
			whole = append(whole, pid)
		}
	}
	it, err := svc.Grants.getVisibleItem(ctx, uc, one)
	if err != nil {
		t.Fatal(err)
	}
	ripDir := filepath.Dir(string(it.Path))
	if err := os.Chmod(ripDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ripDir, 0o755) })
	if _, err := svc.Health.ResolveUpgrade(ctx, uc, UpgradeResolveDTO{
		KeepItemPID: whole[0], RemoveItemPIDs: []string{one, two, whole[1]},
	}); err == nil || !strings.Contains(err.Error(), "1 of the files") {
		t.Fatalf("a resolve whose rip stayed answered %v, want the one file that stayed", err)
	}
	got := auditDetails(t, ctx, svc, "items.delete")
	if len(got) != 1 {
		t.Fatalf("records = %v, want one", got)
	}
	if removed, _ := got[0]["removed"].([]any); !slices.Equal(removed, []any{whole[1]}) {
		t.Errorf("removed = %v, want only %s (the rip's tracks %s and %s stayed)", removed, whole[1], one, two)
	}
}
