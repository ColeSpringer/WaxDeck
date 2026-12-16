package service

import (
	"context"
	"testing"
	"time"
)

// snapshotSince is the change cursor a fresh mirror of the catalog takes
// its deltas from.
func snapshotSince(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) string {
	t.Helper()
	page, err := svc.SyncCatalogSnapshot(ctx, uc, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	return page.NextSince
}

// retired reports whether a catalog cursor answers sync-reset.
func retired(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, since string) bool {
	t.Helper()
	_, err := svc.SyncCatalogDelta(ctx, uc, since, 10)
	if err != nil && KindOf(err) != KindGone {
		t.Fatal(err)
	}
	return err != nil
}

// plantArtistKey leaves one artist's sort key stale, so a repair's rollups
// step moves it.
func plantArtistKey(t *testing.T, svc *Library) {
	t.Helper()
	plant(t, catalogDB(t, svc), 1, "UPDATE artist SET sort_key = 'zzzz ' || sort_key WHERE id = (SELECT MIN(id) FROM artist)")
}

// The album, release-group and artist keys a repair moves order lists the
// delta does not carry, so a repair that moved one sends every mirror back
// to a snapshot once it ends: a cursor handed out before it, or while it
// ran, answers sync-reset, and one handed out after it does not.
func TestARepairRetiresEveryCatalogCursor(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	plantArtistKey(t, svc)
	before := snapshotSince(t, ctx, svc, uc)
	var during string
	svc.catalogRepairHook = func(step string) error {
		if step == catalogRepairSearch {
			during = snapshotSince(t, ctx, svc, uc)
		}
		return nil
	}
	task, err := svc.StartCatalogRepair(ctx, uc)
	if err != nil {
		t.Fatal(err)
	}
	repairSummary(t, ctx, svc, uc, task.ID)
	if !retired(t, ctx, svc, uc, before) {
		t.Error("a cursor from before the repair still serves")
	}
	if !retired(t, ctx, svc, uc, during) {
		t.Error("a cursor handed out while the repair ran still serves")
	}
	if retired(t, ctx, svc, uc, snapshotSince(t, ctx, svc, uc)) {
		t.Error("a cursor handed out after the repair answers sync-reset")
	}
}

// bookLength is the length a catalog snapshot gives a book.
func bookLength(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, pid string) int64 {
	t.Helper()
	cursor := ""
	for {
		page, err := svc.SyncCatalogSnapshot(ctx, uc, cursor, 500)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entries {
			if e.Item != nil && e.Item.PID == pid {
				return e.Item.DurationMS
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	t.Fatalf("the snapshot holds no item %s", pid)
	return 0
}

// A book's length reaches mirrors on its item, and the repair that rewrites
// a drifted one logs an update for it, so a mirror takes the new length
// from the delta feed and no cursor is retired.
func TestARepairThatRewroteABookLengthReachesMirrorsAsAnItemDelta(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, book, _, _ := bookToolFixture(t, false)
	pid := "bk-" + string(book)
	want := bookLength(t, ctx, svc, uc, pid)
	plant(t, catalogDB(t, svc), 1, "UPDATE book SET total_duration_ms = total_duration_ms + 60000")
	if got := bookLength(t, ctx, svc, uc, pid); got != want+60000 {
		t.Fatalf("the planted length = %d, want %d", got, want+60000)
	}
	before := snapshotSince(t, ctx, svc, uc)
	task, err := svc.StartCatalogRepair(ctx, uc)
	if err != nil {
		t.Fatal(err)
	}
	repairSummary(t, ctx, svc, uc, task.ID)
	delta, err := svc.SyncCatalogDelta(ctx, uc, before, 500)
	if err != nil {
		t.Fatalf("a cursor from before a repair that rewrote a book's length = %v, want it served", err)
	}
	var got *ItemSummary
	for _, e := range delta.Entries {
		if e.Op == syncOpUpsert && e.Item != nil && e.Item.PID == pid {
			got = e.Item
		}
	}
	if got == nil {
		t.Fatalf("the delta carries no update of book %s: %+v", pid, delta.Entries)
	}
	if got.DurationMS != want {
		t.Errorf("the delta's length = %d, want the rewritten %d", got.DurationMS, want)
	}
	if owed, err := svc.db.SyncStateGet(ctx, syncKeyCatalogResyncOwed); err != nil || owed != "" {
		t.Errorf("owed reset = %q (%v), want none", owed, err)
	}
}

// A repair of a catalog whose keys all stand moves no list, so every
// mirror keeps its cursor.
func TestARepairThatMovedNoKeyRetiresNoCursor(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	before := snapshotSince(t, ctx, svc, uc)
	task, err := svc.StartCatalogRepair(ctx, uc)
	if err != nil {
		t.Fatal(err)
	}
	repairSummary(t, ctx, svc, uc, task.ID)
	if retired(t, ctx, svc, uc, before) {
		t.Error("a repair that moved no key retired the cursors")
	}
	if owed, err := svc.db.SyncStateGet(ctx, syncKeyCatalogResyncOwed); err != nil || owed != "" {
		t.Errorf("owed reset = %q (%v), want none", owed, err)
	}
}

// A repair refused at its first step changed nothing, and one a hand-off
// cut short is followed by a run that starts over: neither retires a
// cursor, and the run that finishes after the hand-off does.
func TestARepairRetiresCursorsOnlyOnceItHasRun(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	plantArtistKey(t, svc)
	before := snapshotSince(t, ctx, svc, uc)
	svc.catalogRepairHook = func(step string) error {
		if step == catalogRepairRollups {
			return &Error{Kind: KindInvalid, Msg: "refused"}
		}
		return nil
	}
	refused, err := svc.StartCatalogRepair(ctx, uc)
	if err != nil {
		t.Fatal(err)
	}
	for svc.Tools.DrainLongToolTasks(ctx) {
	}
	if row, err := svc.db.ToolTaskByID(ctx, refused.ID); err != nil || row.State != taskStateFailed {
		t.Fatalf("the repair refused at its first step = %+v (%v), want it failed", row, err)
	}
	if retired(t, ctx, svc, uc, before) {
		t.Fatal("a repair refused at its first step retired the cursors")
	}

	handedOff := false
	svc.catalogRepairHook = func(step string) error {
		if step == catalogRepairSortKeys && !handedOff {
			handedOff = true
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
	if err := svc.lib.EndMaintenance(ctx); err != nil {
		t.Fatal(err)
	}
	if retired(t, ctx, svc, uc, before) {
		t.Fatal("a repair a hand-off cut short retired the cursors")
	}
	if !svc.Tools.drainToolTasksAt(ctx, longDrain, time.Now().Add(time.Hour).UnixNano()) {
		t.Fatal("the waiting repair did not run again")
	}
	repairSummary(t, ctx, svc, uc, task.ID)
	if !retired(t, ctx, svc, uc, before) {
		t.Error("the run that finished after the hand-off left the cursors serving")
	}
}
