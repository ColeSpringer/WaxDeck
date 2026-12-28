package service

import (
	"slices"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
)

// A note goes with the lock it was made for, whichever road took that off,
// so the approval locking the field next is no person. One whose lock stands
// is kept, under either name of a shared lock, until an approval writes over
// the field.
func TestALooseNoteIsNoPersonsLock(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{})
	held := func(want ...string) {
		t.Helper()
		got, err := f.svc.Editor.heldByHand(f.ctx, f.it.PID, "title", "artist", "credit.artist", "album", "tag.MOOD")
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("held by hand = %v, %v; want %v", got, err, want)
		}
	}
	api := itemAPIPID(f.it)
	if _, err := f.svc.Editor.SetItemTag(f.ctx, f.uc, api, "MOOD", []string{"Calm"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, api, []string{"title", "artist"}, true); err != nil {
		t.Fatal(err)
	}
	held("title", "artist", "credit.artist", "tag.MOOD")
	if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, api, map[string]string{"title": "Else"}, MetadataEditParams{Force: true}); err != nil {
		t.Fatal(err)
	}
	held("artist", "credit.artist", "tag.MOOD")

	if err := f.svc.Editor.dropLooseHandLocks(f.ctx, []model.PID{f.it.PID}); err != nil {
		t.Fatal(err)
	}
	held("artist", "credit.artist", "tag.MOOD")
	if e, said := f.approve(t); e == "" {
		t.Fatalf("approve said %v", said)
	}
	held("tag.MOOD")
}

// An entity's lock is a person's unless a provider's value brought it.
func TestAnEntityLockIsAPersonsUnlessAProviderBroughtIt(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{})
	f.approve(t)
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Editor.EditEntity(f.ctx, "album", apiPID(PrefixAlbum, it.AlbumPID),
		map[string]string{"label": "Blue Note"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.Editor.entityHeldByHand(f.ctx, model.MergeAlbum, it.AlbumPID, "mbid", "label", "barcode")
	if err != nil || !slices.Equal(got, []string{"label"}) {
		t.Fatalf("held by hand = %v, %v; want the label alone", got, err)
	}
}

// A tag a provider's value locked takes a person's edit, whose own lock
// then refuses the next.
func TestAProvidersTagTakesAnEditWithoutForce(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{})
	if _, err := f.svc.lib.SetItemTags(f.ctx, f.it.PID, []model.TagEdit{{Key: "DISCSUBTITLE", Values: []string{"One"}}}, waxbin.TagEditOptions{
		Lock: model.LockOn, Source: model.SourceEnrichment, Provider: reviewMatchProvider,
	}); err != nil {
		t.Fatal(err)
	}
	set := func(v string) error {
		_, err := f.svc.Editor.SetItemTag(f.ctx, f.uc, itemAPIPID(f.it), "discsubtitle", []string{v}, MetadataEditParams{Lock: true})
		return err
	}
	if err := set("Two"); err != nil {
		t.Fatalf("over a provider's lock = %v, want it to land", err)
	}
	if err := set("Three"); KindOf(err) != KindLocked {
		t.Fatalf("over a person's lock = %v, want refused", err)
	}
}
