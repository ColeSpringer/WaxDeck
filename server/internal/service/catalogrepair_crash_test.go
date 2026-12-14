package service

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The reset a repair owes every client survives the process stopping
// between the repair's recorded end and the reset itself: the next start
// gives it, once, and a start with nothing owed gives none.
func TestARepairsResetSurvivesACrashAtItsEnd(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, uc, stop := openServiceAt(t, dataDir, nil)
	before := snapshotSince(t, ctx, svc, uc)
	stop()
	ctx, svc, uc, stop = openServiceAt(t, dataDir, nil)
	if retired(t, ctx, svc, uc, before) {
		t.Fatal("a start with no repair behind it retired the cursors")
	}

	scannedArtist(t, ctx, svc, uc)
	plantArtistKey(t, svc)
	svc.catalogRepairEndHook = func() bool { return true }
	task, err := svc.StartCatalogRepair(ctx, uc)
	if err != nil {
		t.Fatal(err)
	}
	for svc.Tools.DrainLongToolTasks(ctx) {
	}
	if row, err := svc.db.ToolTaskByID(ctx, task.ID); err != nil || row.State != taskStateDone {
		t.Fatalf("the repair = %+v (%v), want its end on the record", row, err)
	}
	if retired(t, ctx, svc, uc, before) {
		t.Fatal("the cursors were retired before the point the process stops at")
	}
	stop()

	ctx, svc, uc, stop = openServiceAt(t, dataDir, nil)
	if !retired(t, ctx, svc, uc, before) {
		t.Fatal("after the next start, a cursor from before the repair still serves")
	}
	after := snapshotSince(t, ctx, svc, uc)
	stop()
	ctx, svc, uc, _ = openServiceAt(t, dataDir, nil)
	if retired(t, ctx, svc, uc, after) {
		t.Fatal("a second start reset the clients again")
	}
}

// A repair the process stopped partway, past a rollups step that moved a
// key, gives the reset it owes at its own end rather than at the next
// start, so clients re-mirror once, after everything it rewrites.
func TestARepairCutShortGivesItsResetAtItsEnd(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, uc, stop := openServiceAt(t, dataDir, nil)
	scannedArtist(t, ctx, svc, uc)
	plantArtistKey(t, svc)
	before := snapshotSince(t, ctx, svc, uc)
	svc.catalogRepairHook = func(step string) error {
		if step == catalogRepairSortKeys {
			return errors.New("the process stopped")
		}
		return nil
	}
	task, err := svc.StartCatalogRepair(ctx, uc)
	if err != nil {
		t.Fatal(err)
	}
	if !svc.Tools.DrainLongToolTasks(ctx) {
		t.Fatal("the repair did not run")
	}
	stop()

	ctx, svc, uc, _ = openServiceAt(t, dataDir, nil)
	if retired(t, ctx, svc, uc, before) {
		t.Fatal("the next start gave the reset of a repair still to finish")
	}
	if !svc.Tools.drainToolTasksAt(ctx, longDrain, time.Now().Add(time.Hour).UnixNano()) {
		t.Fatal("the cut repair did not run again")
	}
	if row, err := svc.db.ToolTaskByID(ctx, task.ID); err != nil || row.State != taskStateDone {
		t.Fatalf("the resumed repair = %+v (%v), want it done", row, err)
	}
	if !retired(t, ctx, svc, uc, before) {
		t.Fatal("the resumed repair's end did not give the reset")
	}
}

// A rollups step that fails changed nothing, its one transaction rolled
// back, so it leaves no reset owed: here the catalog closes under it for a
// hand-off.
func TestAFailedRollupsStepOwesNoReset(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	svc.catalogRepairHook = func(step string) error {
		if step == catalogRepairRollups {
			return svc.lib.BeginMaintenance(ctx)
		}
		return nil
	}
	task, err := svc.StartCatalogRepair(ctx, uc)
	if err != nil {
		t.Fatal(err)
	}
	if !svc.Tools.DrainLongToolTasks(ctx) {
		t.Fatal("the repair did not run")
	}
	if row, err := svc.db.ToolTaskByID(ctx, task.ID); err != nil || row.WaitReason != "catalog-maintenance" {
		t.Fatalf("the cut repair = %+v (%v), want it waiting out the hand-off", row, err)
	}
	if owed, err := svc.db.SyncStateGet(ctx, syncKeyCatalogResyncOwed); err != nil || owed != "" {
		t.Fatalf("owed reset = %q (%v), want none after a rollups step that failed", owed, err)
	}
	if err := svc.lib.EndMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
}

// scannedArtist gives an empty library a scanned track, so its catalog
// holds an artist, and waits for the scan to end, so nothing else writes
// to the catalog.
func scannedArtist(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) {
	t.Helper()
	dir := t.TempDir()
	dropTrack(t, dir, "Keyed")
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "keyed", Path: dir}); err != nil {
		t.Fatal(err)
	}
	waitForTitle(t, ctx, svc, "Keyed")
	waitFor(t, func() bool {
		running, err := svc.Jobs.catalogJobRunning(ctx)
		return err == nil && !running
	}, "the create's scan to end")
}
