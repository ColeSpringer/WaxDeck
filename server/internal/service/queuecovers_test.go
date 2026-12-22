package service

import (
	"testing"
)

// A stopped queue is drawn by what it was built from where that has a
// cover the caller can open, else by the entry it stopped on.
func TestAStoppedQueueIsDrawnByWhatItCameFrom(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newShelfFixture(t)
	items := map[string]ItemSummary{}
	page, err := svc.Reads.Items(ctx, uc, ItemFilter{}, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range page.Items {
		items[it.Title] = it
	}
	wide, close, grain := items["Wide Angle"].PID, items["Close Focus"].PID, items["Grain"].PID
	long := bucketPID(t, ctx, svc, uc, "album", "Long Exposure")
	contact := bucketPID(t, ctx, svc, uc, "album", "Contact Sheet")
	if _, err := svc.Editor.SetEntityArtwork(ctx, uc, "album", long, "front", coverPNG(t, 40), false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Editor.SetItemArtwork(ctx, uc, wide, "front", coverPNG(t, 80), false, false); err != nil {
		t.Fatal(err)
	}
	covered := playlistWith(t, ctx, svc, uc, "Covered", []string{wide})
	bare := playlistWith(t, ctx, svc, uc, "Bare", []string{grain})
	other, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: "neighbour", Password: "pw-neighbour-1"})
	if err != nil {
		t.Fatal(err)
	}
	otherCtx, err := svc.Grants.UserCtxFor(ctx, other.User)
	if err != nil {
		t.Fatal(err)
	}
	theirs := playlistWith(t, ctx, svc, otherCtx, "Theirs", []string{wide})

	queues := []QueueArt{
		{Source: long, Entry: wide},
		{Source: covered, Entry: grain},
		{Source: contact, Entry: grain},
		{Source: contact, Entry: wide},
		{Source: bare, Entry: wide},
		{Source: theirs, Entry: wide},
		{Source: "rock", Entry: wide},
		{Entry: wide},
		{Source: "al-01JZX5N8QW3F4V9T2B7KD3M9R6", Entry: "tr-01JZX5N8QW3F4V9T2B7KD3M9R6"},
		{},
	}
	// Close Focus has no cover of its own and shows its album's.
	queues = append(queues, QueueArt{Entry: close})
	want := []string{long, covered, "", wide, wide, wide, wide, wide, "", "", close}
	got, err := svc.Reads.QueueCovers(ctx, uc, queues)
	if err != nil {
		t.Fatal(err)
	}
	for i, w := range want {
		if got[i].PID != w || (got[i].Hash == "") != (w == "") {
			t.Errorf("%+v is drawn by %+v, want %q", queues[i], got[i], w)
		}
	}

	// A caller who can open neither is shown neither.
	outside := &UserCtx{ID: uc.ID, CatalogPID: uc.CatalogPID, Libraries: map[string]bool{"lb-nothing": true}}
	if got, err := svc.Reads.QueueCovers(ctx, outside, queues[:1]); err != nil || got[0] != (QueueCover{}) {
		t.Errorf("outside the grant = %+v (%v), want none", got, err)
	}
}
