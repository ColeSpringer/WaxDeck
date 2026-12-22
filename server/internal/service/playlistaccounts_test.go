package service

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// household is a server with the mix as its source and two accounts, who
// see all of the library, or with apart nothing the other brought: each
// denies the mood the other's items are given (setApart).
func household(t *testing.T, src *mixSource, apart bool) (ctx context.Context, svc *Library, ann, ben *UserCtx) {
	t.Helper()
	ctx, svc, _ = mixFixture(t, src)
	account := func(name, denies string) *UserCtx {
		may := DefaultPermissions()
		may.Delete = true
		if apart {
			may.TagDeny = []TagRule{{Key: "MOOD", Value: denies}}
		}
		_, uc := memberAs(t, ctx, svc, AccountCreate{Username: name, UploadEnabled: true, Permissions: &may})
		return uc
	}
	return ctx, svc, account("ann", "Quiet"), account("ben", "Loud")
}

// decideOwn has an account decide its own newest download of each video.
func decideOwn(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, action string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		var entry string
		if err := svc.db.Reader().QueryRowContext(ctx, `
			SELECT review_entry_id FROM uploads WHERE file_name = ? AND user_id = ?
			ORDER BY created_at_ns DESC LIMIT 1`, id+".mp3", uc.ID).Scan(&entry); err != nil {
			t.Fatalf("the account's download of %s: %v", id, err)
		}
		if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, entry, action, "", "", nil); err != nil {
			t.Fatalf("%s %s: %v", action, id, err)
		}
	}
}

// tick is what the workers do in a minute: the copies that are due fill,
// and every sync that is due runs.
func tick(t *testing.T, ctx context.Context, svc *Library) {
	t.Helper()
	svc.Playlists.FillDuePlaylistCopies(ctx)
	svc.Playlists.SyncDuePlaylistSources(ctx)
	for drainShortAt(ctx, svc, time.Now().UnixNano()) {
	}
}

// eachKind runs a test for one-time copies and for playlists kept in sync.
func eachKind(t *testing.T, run func(t *testing.T, sync bool)) {
	for name, sync := range map[string]bool{"copies": false, "synced": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, sync)
		})
	}
}

// recode has the source serve every video from now on as other audio on
// another album, so that what a second account files is an item of its own:
// the same audio joins the item the library has.
func recode(t *testing.T, src *mixSource) {
	t.Helper()
	tags := map[string]map[string]string{"": nil} // shifts every length
	for id := range src.audio {
		tags[id] = map[string]string{"ALBUM": "Another " + id}
	}
	audio := taggedAudio(t, tags)
	src.set(func() { src.audio = audio })
}

// setApart gives what an account brought the mood the other denies.
func setApart(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, mood string) {
	t.Helper()
	ups, err := svc.db.ListUploads(ctx, uc.ID, 0, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, up := range ups {
		if up.ItemPID == "" {
			continue
		}
		if _, err := svc.lib.SetItemTags(ctx, model.PID(up.ItemPID), []model.TagEdit{{Key: "MOOD", Values: []string{mood}}}, waxbinTagOpts(false, false)); err != nil {
			t.Fatal(err)
		}
	}
}

// bothStart has both accounts add the list with a playlist from it, each
// download waiting in its own review.
func bothStart(t *testing.T, ctx context.Context, svc *Library, src *mixSource, ann, ben *UserCtx, sync bool) (anns, bens string) {
	t.Helper()
	_, anns = startWith(t, ctx, svc, ann, PlaylistCopyRequest{Name: "Ann's", Sync: sync}, nil)
	tick(t, ctx, svc)
	if len(ann.TagDeny) > 0 {
		recode(t, src)
	}
	_, bens = startWith(t, ctx, svc, ben, PlaylistCopyRequest{Name: "Ben's", Sync: sync}, nil)
	tick(t, ctx, svc)
	for _, id := range src.list {
		if got := src.fetched()[id]; got != 2 {
			t.Fatalf("%s was fetched %d times, want once for each account", id, got)
		}
	}
	return anns, bens
}

// Two people add the same shared playlist the same evening. Each playlist
// fills from its own owner's approvals, whoever downloaded last.
func TestTwoAccountsFillTheirPlaylistsFromTheSameList(t *testing.T) {
	t.Parallel()
	eachKind(t, func(t *testing.T, sync bool) {
		src := newMix(t, "one", "two", "three")
		ctx, svc, ann, ben := household(t, src, true)
		anns, bens := bothStart(t, ctx, svc, src, ann, ben, sync)
		decideOwn(t, ctx, svc, ann, "as-is", "three", "one")
		setApart(t, ctx, svc, ann, "Loud")
		tick(t, ctx, svc)
		wantMembers(t, ctx, svc, ann, anns, "with two of Ann's approved", "one", "three")
		wantMembers(t, ctx, svc, ben, bens, "with two of Ann's approved, which Ben cannot see,")
		decideOwn(t, ctx, svc, ben, "as-is", "two")
		setApart(t, ctx, svc, ben, "Quiet")
		tick(t, ctx, svc)
		wantMembers(t, ctx, svc, ben, bens, "with one of his own approved", "two")
		wantMembers(t, ctx, svc, ann, anns, "with one of Ben's approved, which Ann cannot see,", "one", "three")
		decideOwn(t, ctx, svc, ann, "as-is", "two")
		decideOwn(t, ctx, svc, ben, "as-is", "three", "one")
		setApart(t, ctx, svc, ann, "Loud")
		setApart(t, ctx, svc, ben, "Quiet")
		tick(t, ctx, svc)
		wantMembers(t, ctx, svc, ann, anns, "with all approved", "one", "two", "three")
		wantMembers(t, ctx, svc, ben, bens, "with all approved", "one", "two", "three")
		if _, bound := bindingOf(t, ctx, svc, anns); bound != sync {
			t.Errorf("with everything decided the playlist is bound: %v", bound)
		}
		if got, want := src.fetched(), map[string]int{"one": 2, "two": 2, "three": 2}; !maps.Equal(got, want) {
			t.Errorf("fetched %v, want %v", got, want)
		}
	})
}

// What one account's approval brings the library is in both playlists, and
// throwing the other's download away as one already there takes it from
// neither, whoever downloaded last.
func TestThrowingAwayTheOtherCopyLeavesBothPlaylistsTheTrack(t *testing.T) {
	t.Parallel()
	for name, secondLands := range map[string]bool{"the first download lands": false, "the second lands": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachKind(t, func(t *testing.T, sync bool) {
				src := newMix(t, "one", "two")
				ctx, svc, ann, ben := household(t, src, false)
				anns, bens := bothStart(t, ctx, svc, src, ann, ben, sync)
				lands, thrown := ann, ben
				if secondLands {
					lands, thrown = ben, ann
				}
				both := func(when string, want ...string) {
					t.Helper()
					tick(t, ctx, svc)
					wantMembers(t, ctx, svc, ann, anns, when, want...)
					wantMembers(t, ctx, svc, ben, bens, when, want...)
				}
				// The first is thrown away before the playlists look again.
				decideOwn(t, ctx, svc, lands, "as-is", "two")
				decideOwn(t, ctx, svc, thrown, "discard", "two")
				both("with one landed and its other copy thrown away", "two")
				decideOwn(t, ctx, svc, lands, "as-is", "one")
				both("with both landed", "one", "two")
				decideOwn(t, ctx, svc, thrown, "discard", "one")
				both("with the last copy thrown away", "one", "two")
				if sync {
					brought, given := anns, bens
					if secondLands {
						brought, given = bens, anns
					}
					if a, b := statesOf(t, ctx, svc, brought)["one"], statesOf(t, ctx, svc, given)["one"]; a != wdb.PlaylistEntryAttached || b != wdb.PlaylistEntryLinked {
						t.Errorf("the playlists hold the track as %q and %q, want it attached where it was brought and linked in the other", a, b)
					}
				}
				if got, want := src.fetched(), map[string]int{"one": 2, "two": 2}; !maps.Equal(got, want) {
					t.Errorf("fetched %v, want %v", got, want)
				}
			})
		})
	}
}

// Thrown away while the other still waits, a download is that account's
// decision: its copy leaves the video out, and the other's playlist fills.
func TestADiscardIsItsOwnAccounts(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	ctx, svc, ann, ben := household(t, src, false)
	anns, bens := bothStart(t, ctx, svc, src, ann, ben, false)
	decideOwn(t, ctx, svc, ben, "discard", "one")
	tick(t, ctx, svc)
	if got := statesOf(t, ctx, svc, anns)["one"]; got != wdb.PlaylistEntryFetching {
		t.Errorf("Ann's copy holds what Ben threw away as %q, want it waited for", got)
	}
	decideOwn(t, ctx, svc, ann, "as-is", "one", "two")
	tick(t, ctx, svc)
	wantMembers(t, ctx, svc, ann, anns, "with hers approved", "one", "two")
	wantMembers(t, ctx, svc, ben, bens, "with one thrown away before it landed", "two")
}

// A synced playlist waits for a video somebody else's download has in
// review: it takes the item when that lands, and when it was thrown away
// downloads its own.
func TestASyncWaitsForAnotherAccountsDownload(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	ctx, svc, ann, ben := household(t, src, false)
	acquireMix(t, ctx, svc, ann, "music", "", nil)
	pid := bindMix(t, ctx, svc, ben)
	if sum := syncMix(t, ctx, svc, ben, pid); sum["queued"] != 0 {
		t.Errorf("the sync reads %v, want it to wait", sum)
	}
	want := map[string]string{"one": wdb.PlaylistEntryWaiting, "two": wdb.PlaylistEntryWaiting}
	if got := statesOf(t, ctx, svc, pid); !maps.Equal(got, want) {
		t.Errorf("states = %v, want %v", got, want)
	}
	decideOwn(t, ctx, svc, ann, "as-is", "one")
	tick(t, ctx, svc)
	wantMembers(t, ctx, svc, ben, pid, "with Ann's landed", "one")

	decideOwn(t, ctx, svc, ann, "discard", "two")
	if sum := syncMix(t, ctx, svc, ben, pid); sum["queued"] != 1 {
		t.Errorf("the sync reads %v, want its own download of what Ann threw away", sum)
	}
	decideOwn(t, ctx, svc, ben, "as-is", "two")
	tick(t, ctx, svc)
	wantMembers(t, ctx, svc, ben, pid, "with his own landed", "one", "two")
	if got, want := src.fetched(), map[string]int{"one": 1, "two": 2}; !maps.Equal(got, want) {
		t.Errorf("fetched %v, want %v", got, want)
	}
}

// A sync that reads what waits as somebody else's lands is due again.
func TestAnotherAccountsLandingWhileASyncRunsIsNotLost(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one")
	ctx, svc, ann, ben := household(t, src, false)
	acquireMix(t, ctx, svc, ann, "music", "", nil)
	pid := bindMix(t, ctx, svc, ben)
	svc.Playlists.sourceHook = func(at string) {
		if at == "mapped" {
			decideOwn(t, ctx, svc, ann, "as-is", "one")
		}
	}
	syncMix(t, ctx, svc, ben, pid)
	svc.Playlists.sourceHook = nil
	tick(t, ctx, svc)
	wantMembers(t, ctx, svc, ben, pid, "at the next tick", "one")
}

// The two downloads of a video can become two items, filed apart. A
// playlist that holds one keeps it when its owner's own lands, and what
// lands later still takes its place beside it.
func TestAPlaylistKeepsTheItemItHoldsWhenItsOwnersLands(t *testing.T) {
	t.Parallel()
	eachKind(t, func(t *testing.T, sync bool) {
		src := newMix(t, "one", "two", "three")
		ctx, svc, ann, ben := household(t, src, false)
		_, anns := startWith(t, ctx, svc, ann, PlaylistCopyRequest{Sync: sync}, nil)
		tick(t, ctx, svc)
		recode(t, src)
		startWith(t, ctx, svc, ben, PlaylistCopyRequest{}, nil)
		tick(t, ctx, svc)
		decideOwn(t, ctx, svc, ben, "as-is", "two")
		tick(t, ctx, svc)
		held := func(at int) string {
			t.Helper()
			page, err := svc.Playlists.Items(ctx, ann, anns, "", 100)
			if err != nil || len(page.Entries) <= at {
				t.Fatalf("Ann's playlist holds %d (%v)", len(page.Entries), err)
			}
			return page.Entries[at].Item.PID
		}
		bens := held(0)
		decideOwn(t, ctx, svc, ann, "as-is", "one", "two")
		tick(t, ctx, svc)
		decideOwn(t, ctx, svc, ann, "as-is", "three")
		tick(t, ctx, svc)
		wantMembers(t, ctx, svc, ann, anns, "with her own landed too", "one", "two", "three")
		if got := held(1); got != bens {
			t.Errorf("the playlist swapped %s for %s", bens, got)
		}
		var items int
		if err := svc.db.Reader().QueryRowContext(ctx, `SELECT COUNT(DISTINCT item_pid) FROM playlist_source_map WHERE entry_id = 'two'`).Scan(&items); err != nil || items != 2 {
			t.Errorf("the downloads of two became %d items (%v), so this test shows nothing", items, err)
		}
	})
}

// A mirror that trashes takes only what its own owner's download brought:
// an item another account's download became as well stays.
func TestAMirrorLeavesWhatAnotherAccountBroughtOutOfTheTrash(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		bens  bool // Ben downloads the list too
		first bool // and approves before Ann
		held  bool
	}{
		"hers alone":      {},
		"his before hers": {bens: true, first: true, held: true},
		"hers before his": {bens: true, held: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two")
			ctx, svc, ann, ben := household(t, src, false)
			_, pid := startWith(t, ctx, svc, ann, PlaylistCopyRequest{Sync: true}, nil)
			if tc.bens {
				startWith(t, ctx, svc, ben, PlaylistCopyRequest{Name: "Ben's"}, nil)
			}
			tick(t, ctx, svc)
			if tc.first {
				decideOwn(t, ctx, svc, ben, "as-is", "one", "two")
			}
			decideOwn(t, ctx, svc, ann, "as-is", "one", "two")
			tick(t, ctx, svc)
			if tc.bens && !tc.first {
				decideOwn(t, ctx, svc, ben, "as-is", "one", "two")
			}
			if _, err := svc.Playlists.SetPlaylistSource(ctx, ann, pid, PlaylistSourceUpdateDTO{Mode: "mirror-trash", IntervalHours: 6}); err != nil {
				t.Fatal(err)
			}
			src.set(func() { src.list = []string{"one"} })
			sum := syncMix(t, ctx, svc, ann, pid)
			wantMembers(t, ctx, svc, ann, pid, "with two gone from the source", "one")
			if want := map[bool]int{false: 1, true: 0}[tc.held]; sum["trashed"] != want {
				t.Errorf("the sync trashed %d, want %d", sum["trashed"], want)
			}
			if got := statesOf(t, ctx, svc, pid)["two"]; got == wdb.PlaylistEntryAttached {
				t.Error("the entry that left the source is still owed a trash")
			}
		})
	}
}

// A mirror that trashes, handed over as its owner's account is deleted,
// still trashes what its downloads brought, and only that: not what a second
// account's download became too, nor what is a remaining account's alone, as
// it is once the owner's own item was deleted and the other's took its place.
func TestAHandedOverMirrorStillTrashes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		others  string // whose the rows of what Ann brought also, or only, are
		trashed int
	}{
		"hers alone":             {trashed: 1},
		"another account's too":  {others: "too"},
		"another account's only": {others: "only"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two")
			ctx, svc, admin := mixFixture(t, src)
			may := DefaultPermissions()
			may.Delete = true
			annsAccount, ann := memberAs(t, ctx, svc, AccountCreate{Username: "ann", UploadEnabled: true, Permissions: &may})
			_, carl := memberAs(t, ctx, svc, AccountCreate{Username: "carl", UploadEnabled: true, Permissions: &may})
			_, pid := startWith(t, ctx, svc, ann, PlaylistCopyRequest{Sync: true}, nil)
			tick(t, ctx, svc)
			decideOwn(t, ctx, svc, ann, "as-is", "one", "two")
			tick(t, ctx, svc)
			mode, shared := PlaylistSourceUpdateDTO{Mode: "mirror-trash", IntervalHours: 6}, "shared"
			if _, err := svc.Playlists.SetPlaylistSource(ctx, ann, pid, mode); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Playlists.UpdatePlaylist(ctx, ann, pid, PlaylistUpdate{Visibility: &shared}); err != nil {
				t.Fatal(err)
			}
			switch tc.others {
			case "too":
				if _, err := svc.db.Writer().ExecContext(ctx, `INSERT INTO playlist_source_map
					SELECT source, entry_id, ?, 'up-carls-'||entry_id, item_pid, essence, updated_at_ns FROM playlist_source_map`, carl.ID); err != nil {
					t.Fatal(err)
				}
			case "only":
				if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE playlist_source_map SET user_id = ?`, carl.ID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := svc.Identity.DeleteAccount(ctx, admin, annsAccount.User.ID, AccountDeletion{}); err != nil {
				t.Fatal(err)
			}
			src.set(func() { src.list = []string{"one"} })
			sum := syncMix(t, ctx, svc, admin, pid)
			wantMembers(t, ctx, svc, admin, pid, "with two gone from the source", "one")
			if sum["trashed"] != tc.trashed {
				t.Errorf("the sync trashed %d, want %d", sum["trashed"], tc.trashed)
			}
			if _, owed := statesOf(t, ctx, svc, pid)["two"]; owed != (tc.trashed == 0) {
				t.Errorf("the entry that left the source is still kept: %v", owed)
			}
		})
	}
}

// What an account downloaded outlives it: its items stay in the library,
// and a list downloads none of them again. Its download in review went
// with it.
func TestADeletedAccountsDownloadsAreStillHeld(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	ctx, svc, ann, ben := household(t, src, false)
	acquireMix(t, ctx, svc, ann, "music", "", nil)
	decideOwn(t, ctx, svc, ann, "as-is", "one")
	if err := svc.db.DeleteUser(ctx, ann.ID, false); err != nil {
		t.Fatal(err)
	}
	pid := bindMix(t, ctx, svc, ben)
	if sum := syncMix(t, ctx, svc, ben, pid); sum["queued"] != 1 {
		t.Errorf("the sync reads %v, want the one that was in review downloaded", sum)
	}
	wantMembers(t, ctx, svc, ben, pid, "from what Ann brought", "one")
}
