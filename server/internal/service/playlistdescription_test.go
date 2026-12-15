package service

import (
	"testing"
)

// A shared list over a member's stars goes over as a fixed list when the
// member is deleted, and keeps the member's note on it.
func TestAHandedOverFixedListKeepsItsDescription(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newCatalogFixture(t)
	pids := fixtureItemPIDs(t, ctx, svc, admin)
	sam, samCtx := playlistMember(t, ctx, svc, "sam")
	if _, err := svc.Playback.SetStar(ctx, samCtx, pids[0], true, nil); err != nil {
		t.Fatal(err)
	}
	rule := SmartRule{Root: RuleNode{Type: "condition", Field: "starred", Op: "is", Value: "true"}}
	if _, err := svc.Playlists.CreatePlaylist(ctx, samCtx, PlaylistCreate{
		Name: "Sam's favourites", Description: "What sam kept coming back to.", Kind: "smart", Visibility: "shared", Rule: &rule,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Identity.DeleteAccount(ctx, admin, sam.User.ID, AccountDeletion{}); err != nil {
		t.Fatal(err)
	}
	kept := ownedNamed(t, ctx, svc, admin.CatalogPID, "Sam's favourites")
	if kept.Description != "What sam kept coming back to." {
		t.Errorf("handed-over description = %q, want the owner's", kept.Description)
	}
}
