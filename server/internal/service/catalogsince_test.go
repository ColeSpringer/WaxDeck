package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/colespringer/waxbin/model"
	"github.com/oklog/ulid/v2"
)

// catalogCursorNow is the cursor a client's pull is handed once the feed
// holds still: where a returning client stands.
func catalogCursorNow(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) string {
	t.Helper()
	quietChanges(t, svc)
	feedCaughtUp(t, ctx, svc)
	page, err := svc.SyncCatalogSnapshot(ctx, uc, "", 1)
	if err != nil || page.NextSince == "" {
		t.Fatalf("the snapshot handed no cursor: %+v (%v)", page, err)
	}
	return page.NextSince
}

// changesSince is what a subscribe presenting the cursor is told: whether
// nothing changed after it, and the cursor it is handed to present next.
func changesSince(t *testing.T, svc *Library, userID, cursor string) (unchanged bool, since string) {
	t.Helper()
	unchanged, _, pos := svc.CatalogChangesSince(userID, cursor)
	return unchanged, svc.CatalogFrameFor(userID, pos)
}

// historyRow is a change row of the type for a fresh entity.
func historyRow(entityType string, op model.ChangeOp) model.Change {
	return model.Change{EntityType: entityType, EntityPID: model.PID(ulid.Make().String()), Op: op}
}

// A client that subscribes behind a cover change is told something
// changed, a track's and an album's alike; one at the head is told
// nothing did, and so is one presenting the cursor an answer handed on.
func TestASubscribeBehindACoverChangeIsToldSomethingChanged(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	track, _ := fixtureTrackPID(t, ctx, svc, uc, "Amber Waves")
	album, _ := fixtureEntityPIDs(t, ctx, svc, uc)

	before := catalogCursorNow(t, ctx, svc, uc)
	if unchanged, _ := changesSince(t, svc, uc.ID, before); !unchanged {
		t.Fatal("at the head: told something changed")
	}
	if _, err := svc.Editor.SetItemArtwork(ctx, uc, track, "front", coverPNG(t, 40), false, false); err != nil {
		t.Fatal(err)
	}
	feedCaughtUp(t, ctx, svc)
	unchanged, after := changesSince(t, svc, uc.ID, before)
	if unchanged {
		t.Fatal("behind a track's cover: told nothing changed")
	}
	if unchanged, _ := changesSince(t, svc, uc.ID, after); !unchanged {
		t.Fatal("presenting the cursor that answer handed on: told something changed")
	}

	before = catalogCursorNow(t, ctx, svc, uc)
	if _, err := svc.Editor.SetEntityArtwork(ctx, uc, "album", album, "front", coverPNG(t, 60), false); err != nil {
		t.Fatal(err)
	}
	feedCaughtUp(t, ctx, svc)
	if unchanged, _ := changesSince(t, svc, uc.ID, before); unchanged {
		t.Fatal("behind an album's cover: told nothing changed")
	}
}

// A client behind a show's cover set through the API is told something
// changed; one presenting the position of the live frame that told it is
// not, and the delta serves that position.
func TestASubscribeBehindAShowsCoverIsToldSomethingChanged(t *testing.T) {
	t.Parallel()
	f := openStubFeeds(t, &stubFeed{kind: model.SourceRSS, n: 3, prefix: "Episode"})
	show := f.subscribe(t, "https://feeds.example/small", "rss").Show.PID
	before := catalogCursorNow(t, f.ctx, f.svc, f.uc)
	if _, err := f.svc.Editor.SetEntityArtwork(f.ctx, f.uc, "podcast", show, "front", coverPNG(t, 40), false); err != nil {
		t.Fatal(err)
	}
	feedCaughtUp(t, f.ctx, f.svc)
	if unchanged, _ := changesSince(t, f.svc, f.uc.ID, before); unchanged {
		t.Fatal("behind the show's cover: told nothing changed")
	}
	_, pos := f.svc.CatalogPosition()
	since := f.svc.CatalogFrameFor(f.uc.ID, pos)
	if unchanged, _ := changesSince(t, f.svc, f.uc.ID, since); !unchanged {
		t.Fatal("presenting the live frame's position: told something changed")
	}
	if _, err := f.svc.SyncCatalogDelta(f.ctx, f.uc, since, 10); err != nil {
		t.Fatalf("the delta from the frame's position: %v", err)
	}
}

// standInLog is a change log of rows after a cursor's own, read a page
// at a time as the facade reads it, counting the rows it handed out.
type standInLog struct {
	rows   []model.Change
	page   int
	handed int
}

func (s *standInLog) changes(_ context.Context, since int64) ([]model.Change, error) {
	var out []model.Change
	for _, ch := range s.rows {
		if ch.Seq > since && len(out) < s.page {
			out = append(out, ch)
		}
	}
	s.handed += len(out)
	return out, nil
}

// standInBehind builds a log that stands on a row the cursor names and
// then holds the rows given, numbered after it.
func standInBehind(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, rows []model.Change) (*standInLog, string) {
	t.Helper()
	epoch, err := svc.Grants.grantEpoch(ctx, uc.ID)
	if err != nil {
		t.Fatal(err)
	}
	const at, ts = 1 << 30, 1_000
	log := &standInLog{page: 10, rows: []model.Change{{Seq: at, TS: ts, EntityType: "genre"}}}
	for i, ch := range rows {
		ch.Seq, ch.TS = at+int64(i)+1, ts+int64(i)+1
		log.rows = append(log.rows, ch)
	}
	return log, encodeCatalogCursor(feedGen(svc), epoch, at, ts)
}

// A client back from a long time away, a scan's worth of changes behind
// it, is answered at the first row that moved the catalog: the walk
// reads no more of the log.
func TestASubscribeBehindManyChangesStopsAtTheFirst(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	quietChanges(t, svc)
	rows := make([]model.Change, 200)
	for i := range rows {
		rows[i] = historyRow("item", model.OpUpdate)
	}
	log, cursor := standInBehind(t, ctx, svc, uc, rows)
	if unchanged, _, _ := svc.catalogChangesSince(uc.ID, cursor, log.changes); unchanged {
		t.Fatal("behind 200 items: told nothing changed")
	}
	// The cursor's own row and the first page after it.
	if want := 1 + 10; log.handed > want {
		t.Fatalf("the walk read %d rows, want it to stop by the first page (%d rows)", log.handed, want)
	}
}

// A subscribe is told nothing changed only when no row after its cursor
// wakes the catalog: rows of a user's own state move the cursor and
// nothing else. A genre's row, an item's, one with no pid, a cursor the
// stream cannot serve and a log read that failed are not told so.
func TestASubscribeIsToldNothingChangedOnlyWhenNoRowWakesTheCatalog(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	quietChanges(t, svc)
	answer := func(log *standInLog, cursor string) bool {
		t.Helper()
		unchanged, _, _ := svc.catalogChangesSince(uc.ID, cursor, log.changes)
		return unchanged
	}
	userState := []model.Change{
		historyRow("play_state", model.OpUpdate), historyRow("bookmark", model.OpCreate),
		historyRow("entity_play_state", model.OpUpdate), historyRow("playlist", model.OpUpdate),
	}

	if !answer(standInBehind(t, ctx, svc, uc, nil)) {
		t.Fatal("at the head: told something changed")
	}
	if !answer(standInBehind(t, ctx, svc, uc, userState)) {
		t.Fatal("behind user state alone: told something changed")
	}
	for _, tc := range []struct {
		name string
		row  model.Change
	}{
		{"a genre's row", historyRow("genre", model.OpUpdate)},
		{"an item's row", historyRow("item", model.OpUpdate)},
		{"an item row with no pid", model.Change{EntityType: "item", Op: model.OpUpdate}},
		{"a show's row", historyRow("podcast", model.OpUpdate)},
	} {
		if answer(standInBehind(t, ctx, svc, uc, append(slices.Clone(userState), tc.row))) {
			t.Errorf("behind %s: told nothing changed", tc.name)
		}
	}
	if answer(&standInLog{page: 10}, "not-a-cursor") {
		t.Error("an unservable cursor: told nothing changed")
	}
	_, cursor := standInBehind(t, ctx, svc, uc, nil)
	failed, _, _ := svc.catalogChangesSince(uc.ID, cursor, func(context.Context, int64) ([]model.Change, error) {
		return nil, errors.New("catalog away")
	})
	if failed {
		t.Error("a log read that failed: told nothing changed")
	}
}

// A cursor the catalog stream cannot serve is the one a mirror's pull is
// sent back to a snapshot for: one from another generation, one older
// than the log, and one that is not a cursor. Its subscribe is told
// something changed and is handed a cursor it can present next.
func TestAnUnservableCursorIsToldSomethingChangedAndHandedOn(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	track, _ := fixtureTrackPID(t, ctx, svc, uc, "Amber Waves")
	unservable := func(what, cursor string, reset bool) {
		t.Helper()
		if _, err := svc.SyncCatalogDelta(ctx, uc, cursor, 10); err == nil || reset != errors.Is(err, ErrSyncReset) {
			t.Fatalf("%s: the mirror's pull answered %v, want it refused (sync-reset %v)", what, err, reset)
		}
		unchanged, next := changesSince(t, svc, uc.ID, cursor)
		if unchanged {
			t.Fatalf("%s: told nothing changed", what)
		}
		if next == "" {
			t.Fatalf("%s: no cursor was handed on", what)
		}
		if unchanged, _ := changesSince(t, svc, uc.ID, next); !unchanged {
			t.Fatalf("%s: presenting the cursor handed on: told something changed", what)
		}
	}

	unservable("not a cursor", "not-a-cursor", false)

	old := catalogCursorNow(t, ctx, svc, uc)
	svc.mintCatalogGeneration(ctx)
	unservable("another generation", old, true)

	old = catalogCursorNow(t, ctx, svc, uc)
	for shade := range uint8(3) {
		if _, err := svc.Editor.SetItemArtwork(ctx, uc, track, "front", coverPNG(t, 40+shade), false, false); err != nil {
			t.Fatal(err)
		}
	}
	feedCaughtUp(t, ctx, svc)
	if _, err := svc.PruneCatalogChanges(ctx, 1); err != nil {
		t.Fatal(err)
	}
	unservable("older than the log", old, true)
}

// A live frame's position is a cursor the account can present: right
// after the frame it is told nothing changed, and the delta serves it.
func TestALiveFramesPositionIsACursorAtItsChanges(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	track, _ := fixtureTrackPID(t, ctx, svc, uc, "Amber Waves")
	quietChanges(t, svc)
	startOrder, _ := svc.CatalogPosition()

	if _, err := svc.Editor.SetItemArtwork(ctx, uc, track, "front", coverPNG(t, 40), false, false); err != nil {
		t.Fatal(err)
	}
	feedCaughtUp(t, ctx, svc)
	order, pos := svc.CatalogPosition()
	if order <= startOrder {
		t.Fatalf("the position did not move past the change: %d, then %d", startOrder, order)
	}
	since := svc.CatalogFrameFor(uc.ID, pos)
	if since == "" {
		t.Fatal("the frame for the account carries no cursor")
	}
	if unchanged, _ := changesSince(t, svc, uc.ID, since); !unchanged {
		t.Fatal("presenting the frame's position: told something changed")
	}
	if _, err := svc.SyncCatalogDelta(ctx, uc, since, 10); err != nil {
		t.Fatalf("the delta from the frame's position: %v", err)
	}
}
