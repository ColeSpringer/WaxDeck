package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
)

// What a person typed on the album that the match agrees with reaches the
// files that lack it, still theirs, and an undo leaves it there. Files of
// tracks nobody approved are left alone.
func TestAnAgreedAlbumValueReachesTheFilesThatLackIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		album string
		on    []int
	}{
		{"onto a release of another name", "Release 0", []int{0, 1}},
		{"onto one of the album's name", "Before", []int{0, 1}},
		{"with a track left out", "Before", []int{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(2, true, false)...)
			cand := numbered(0, tc.album, tc.on...)
			cand.Artist = "Test Ensemble"
			cand.Credits = nil
			typed := map[string]string{"label": cand.Label, "country": cand.Country, "mbid": cand.MBID}
			if len(tc.on) < len(f.items) {
				// With the release's id it would be this release's already.
				delete(typed, "mbid")
			}
			album := f.items[0].AlbumPID
			if _, err := f.svc.Editor.EditEntity(f.ctx, "album", apiPID(PrefixAlbum, album), typed, MetadataEditParams{Lock: true}); err != nil {
				t.Fatal(err)
			}
			before := []string{f.carried(t, 0), f.carried(t, 1)}
			id, _ := f.approve(t, cand, tc.on...)
			for _, when := range []string{"approved", "undone"} {
				if when == "undone" {
					f.revert(t, id)
				}
				facts, err := f.svc.Ingest.entityFacts(f.ctx, model.MergeAlbum, f.item(t, 0).AlbumPID)
				if err != nil {
					t.Fatal(err)
				}
				for field, value := range typed {
					if fact := facts[field]; fact.Value != value || fact.Source != model.SourceUser || !fact.Locked {
						t.Errorf("%s: the album's %s is %+v, want %q still the person's", when, field, fact, value)
					}
				}
				for i := range f.items {
					if len(tc.on) < len(f.items) {
						if i == 1 && f.carried(t, i) != before[i] {
							t.Errorf("%s: the file of the track left out changed", when)
						}
						continue
					}
					got := []string{fileTag(t, f.paths[i], tag.Label), fileTag(t, f.paths[i], tag.ReleaseCountry), fileTag(t, f.paths[i], tag.MBReleaseID)}
					if !slices.Equal(got, []string{cand.Label, cand.Country, cand.MBID}) {
						t.Errorf("%s: track %d carries %q, want what was typed", when, i, got)
					}
					if drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, f.item(t, i)); err != nil || drift.any() {
						t.Errorf("%s: track %d is owed %v (%v), want nothing", when, i, drift.owed, err)
					}
				}
			}
		})
	}
}

// A field locked with the button again since the approval is the person's, as
// one locked by typing is, whatever was locked before. Until then its lock is
// the approval's, which the next match and edit pass.
func TestTheLockButtonPressedAgainKeepsTheValue(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (tracksFixture, func(bool)) {
		f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(2, true, false)...)
		return f, func(lock bool) {
			if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, itemAPIPID(f.items[0]), []string{"title", "artist"}, lock); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, how := range []string{"unlocked, then locked", "locked"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			f, press := open(t)
			press(true)
			id, _ := f.approve(t, numbered(0, "Release 0", 0, 1), 0, 1)
			if how != "locked" {
				press(false)
			}
			press(true)
			f.revert(t, id)
			it := f.item(t, 0)
			if it.Title != "Title 0.0" || it.Artist != "Band 0" || fileTag(t, f.paths[0], tag.Title) != "Title 0.0" || it.Album != "Before" {
				t.Errorf("undone: %q by %q on %q, want the title and artist locked since on the album before", it.Title, it.Artist, it.Album)
			}
			if held := f.heldFields(t, 0); !slices.Equal(held, []string{"title", "artist"}) {
				t.Errorf("held by a person = %q, want the title and the artist", held)
			}
		})
	}
	t.Run("not pressed again", func(t *testing.T) {
		t.Parallel()
		f, press := open(t)
		press(true)
		before := f.states(t)
		first, _ := f.approve(t, numbered(0, "Release 0", 0, 1), 0, 1)
		if held := f.heldFields(t, 0); len(held) != 0 {
			t.Errorf("held by a person under the approval = %q, want nothing", held)
		}
		status, payload := f.autoApply(t, numbered(1, "Release 1", 0, 1), false, 0, 1)
		if it := f.item(t, 0); status != reviewAutoApplied || it.Title != "Title 1.0" {
			t.Fatalf("the next match is %s (%q), the title %q, want it applied", status, payload.ApplyFailed, it.Title)
		}
		wantUnderLater(t, f.ctx, f.svc, f.uc, first)
		entries, _, err := f.svc.Ingest.ListReviewQueue(f.ctx, f.uc, reviewAutoApplied, "", 1)
		if err != nil || len(entries) != 1 {
			t.Fatalf("applied entries = %d (%v)", len(entries), err)
		}
		f.revert(t, entries[0].ID)
		f.revert(t, first)
		f.wantStates(t, "both undone", before)
	})
}

// One song each of two albums others stay on, approved as one release and
// undone: each has its own album's facts in its file again, and no file or
// album nobody approved changes.
func TestSongsOfTwoAlbumsGoBackEachToItsOwn(t *testing.T) {
	t.Parallel()
	const right, wrong = "First Label", "Second Label"
	open := func(t *testing.T, kind string) tracksFixture {
		var tracks []approvalTrack
		for i := range 5 {
			tr := approvalTrack{title: fmt.Sprintf("Song %d", i), album: "First", tags: map[string]string{
				"ALBUMARTIST": "Test Ensemble", "LABEL": right, "BARCODE": fileBarcode, "TRACKNUMBER": fmt.Sprint(i + 7)}}
			if i > 1 {
				tr.album, tr.tags["LABEL"], tr.tags["BARCODE"] = "Second", wrong, "4006381333931"
			}
			if kind == "one title, two artists" {
				tr.album = "Greatest Hits"
				if i > 1 {
					tr.tags["ALBUMARTIST"] = "Other Ensemble"
				}
			}
			if kind == "the first without a label" && i < 2 {
				delete(tr.tags, "LABEL")
			}
			tracks = append(tracks, tr)
		}
		f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
		if f.items[0].AlbumPID != f.items[1].AlbumPID || f.items[1].AlbumPID == f.items[2].AlbumPID || f.items[2].AlbumPID != f.items[4].AlbumPID {
			t.Fatal("the songs are not on the two albums")
		}
		return f
	}
	for _, kind := range []string{"two titles", "one title, two artists", "the first without a label"} {
		for _, on := range [][]int{{0, 2}, {2, 0}, {0, 2, 3}} {
			for _, stops := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %v, stopped %v", kind, on, stops), func(t *testing.T) {
					t.Parallel()
					f := open(t, kind)
					before := f.states(t)
					albums := []model.PID{f.items[1].AlbumPID, f.items[4].AlbumPID}
					id, _ := f.approve(t, numbered(0, "Release 0", on...), on...)
					others := func(when string) {
						t.Helper()
						for _, i := range []int{1, 4} {
							if got := f.state(t, i); got != before[i] {
								t.Errorf("%s: track %d, which nobody approved:\n%s\nwant it as it was:\n%s", when, i, got, before[i])
							}
						}
					}
					others("approved")
					if stops {
						f.stopUndo(t, id)
						others("stopped")
					}
					f.revert(t, id)
					f.wantStates(t, "undone", before)
					if now := []model.PID{f.item(t, 1).AlbumPID, f.item(t, 4).AlbumPID}; !slices.Equal(now, albums) || f.item(t, 0).AlbumPID != albums[0] || f.item(t, 2).AlbumPID != albums[1] {
						t.Errorf("the songs that stayed are on %v, want the albums they were on, %v, with the others back", now, albums)
					}
				})
			}
		}
	}
}

// So does a song that was approved with one album's, and then with another's,
// the two album's groups with them.
func TestSongsOfAnApprovedAlbumAndAnotherGoBackInTurn(t *testing.T) {
	t.Parallel()
	tracks := numberedTracks(4, true, false)
	for i := 1; i < 4; i++ {
		tracks[i].album, tracks[i].tags["LABEL"] = "Second", "Second Label"
	}
	f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
	var ids []string
	var before [][]string
	for n, on := range [][]int{{0, 2}, {0, 1}} {
		before = append(before, f.states(t))
		id, _ := f.approve(t, numbered(n, fmt.Sprintf("Release %d", n), on...), on...)
		ids = append(ids, id)
	}
	for n, id := range slices.Backward(ids) {
		f.revert(t, id)
		f.wantStates(t, fmt.Sprint("undone ", n), before[n])
	}
}

// Singles approved as one album that somebody then renamed stay on it once
// undone, with nothing of a release on it: one song's earlier approval is
// undone after, and nobody would be left to take that off.
func TestSinglesNamedAsOneAlbumKeepNoRelease(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(3, true, true)...)
	first, _ := f.approve(t, numbered(0, "Release", 0), 0)
	all, _ := f.approve(t, numbered(1, "Release", 0, 1, 2), 0, 1, 2)
	pids := []string{itemAPIPID(f.items[0]), itemAPIPID(f.items[1]), itemAPIPID(f.items[2])}
	if _, err := f.svc.Editor.BulkEditMetadata(f.ctx, f.uc, pids, BulkEditParams{Fields: map[string]string{"album": "Right Name"}, WriteBack: true}); err != nil {
		t.Fatal(err)
	}
	f.revert(t, all)
	f.revert(t, first)
	for i := range f.items {
		it := f.item(t, i)
		info := albumFacts(t, f.ctx, f.svc, it.AlbumPID)
		if it.Album != "Right Name" || info.MBID != "" || edition(info) != " | File Label |  |  | " || fileTag(t, f.paths[i], tag.Label) != "File Label" || fileTag(t, f.paths[i], tag.Barcode) != "" {
			t.Errorf("track %d is on %q with %q and %s, %q in its file, want the name given and its own label", i, it.Album, info.MBID, edition(info), fileTag(t, f.paths[i], tag.Label))
		}
	}
}

// A server stopped while an approval writes its files, a restart included, has
// the values locked with the button in no danger: skipped, or tried again and
// undone, the person has them back.
func TestAStoppedApprovalGivesBackWhatTheButtonLocked(t *testing.T) {
	t.Parallel()
	for _, then := range []string{"skip", "approve"} {
		t.Run(then, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(2, true, false)...)
			f.press(t, "title", "artist")
			before, held := f.states(t), f.heldFields(t, 0)
			e := pendingMatch(t, f.ctx, f.svc, numbered(0, "Release 0", 0, 1), f.items...)
			up := f.svc.Ingest.procCtx
			off, down := context.WithCancel(up)
			f.svc.Ingest.procCtx = off
			f.svc.Ingest.editFieldsHook = func(ctx context.Context, edits []model.ItemFieldEdit, opts waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
				res, err := f.svc.lib.EditItemsFields(ctx, edits, opts)
				down()
				return res, errors.Join(err, ctx.Err())
			}
			if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
				t.Fatal("the approval was not stopped")
			}
			f.svc.Ingest.editFieldsHook, f.svc.Ingest.procCtx = nil, up
			f.decide(t, e.ID, then)
			if then == "approve" {
				f.revert(t, e.ID)
			}
			f.wantStates(t, then, before)
			if got := f.heldFields(t, 0); !slices.Equal(got, held) {
				t.Errorf("held by a person = %q, want %q as before", got, held)
			}
		})
	}
}

// An approval the catalog refuses wrote nothing: the lock pressed on a value
// a provider gave is a person's still.
func TestARefusedApprovalLeavesTheButtonsLock(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(1, true, false)...)
	f.approve(t, numbered(0, "Release 0", 0), 0)
	f.press(t, "title", "artist")
	held := f.heldFields(t, 0)
	if !slices.Equal(held, []string{"title", "artist"}) {
		t.Fatalf("held by a person = %q, want the title and the artist", held)
	}
	e := pendingMatch(t, f.ctx, f.svc, numbered(1, "Release 1", 0), f.items...)
	f.svc.Ingest.editFieldsHook = func(context.Context, []model.ItemFieldEdit, waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
		return nil, errors.New("the catalog is away")
	}
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err == nil {
		t.Fatal("the approval was not refused")
	}
	f.svc.Ingest.editFieldsHook = nil
	if got := f.heldFields(t, 0); !slices.Equal(got, held) {
		t.Errorf("held by a person = %q, want %q as before", got, held)
	}
}

// press locks fields of the first track with the lock button.
func (f tracksFixture) press(t *testing.T, fields ...string) {
	t.Helper()
	if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, itemAPIPID(f.items[0]), fields, true); err != nil {
		t.Fatal(err)
	}
}

// An album its files name in two spellings is one, for a track that goes back
// to it as well.
func TestATrackGoesBackToAnAlbumInAnotherSpelling(t *testing.T) {
	t.Parallel()
	for _, names := range [][2]string{{"Before", "before"}, {"Beyonc\u00e9", "Beyonce"}, {"AC/DC Live", "AC-DC Live!"}} {
		for _, over := range [][][]int{{{0}, {0, 2}}, {{2}, {1, 2}, {0, 1, 2}}} {
			t.Run(fmt.Sprint(names, over), func(t *testing.T) {
				t.Parallel()
				tracks := numberedTracks(3, true, false)
				tracks[0].album, tracks[1].album, tracks[2].album = names[1], names[0], names[1]
				f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
				if f.items[0].AlbumPID != f.items[1].AlbumPID {
					t.Fatal("the catalog has the two spellings as two albums")
				}
				var ids []string
				var before [][]string
				for n, on := range over {
					before = append(before, f.states(t))
					id, _ := f.approve(t, numbered(n, fmt.Sprintf("Release %d", n), on...), on...)
					ids = append(ids, id)
				}
				for n, id := range slices.Backward(ids) {
					f.revert(t, id)
					f.wantStates(t, fmt.Sprint("undone ", n), before[n])
				}
			})
		}
	}
}

// A decision that marks tracks, or files them under the suggested name, waits
// for nobody: while another entry's undo is on them it answers busy, writes
// nothing, and goes through when asked again.
func TestADecisionHoldsItsTracks(t *testing.T) {
	t.Parallel()
	t.Run("over an undo", func(t *testing.T) {
		t.Parallel()
		f := openApprovalTracks(t, &fakeReleaseCovers{}, numberedTracks(2, true, false)...)
		before := f.states(t)
		id, _ := f.approve(t, numbered(0, "Release 0", 0, 1), 0, 1)
		e := pendingMatch(t, f.ctx, f.svc, numbered(1, "Release 1", 0), f.items[0])
		var during error
		f.svc.Ingest.undoFieldsHook = func(ctx context.Context, edits []model.ItemFieldEdit, opts waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
			_, _, during = f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "unofficial", "", "", nil)
			return f.svc.lib.EditItemsFields(ctx, edits, opts)
		}
		f.revert(t, id)
		f.svc.Ingest.undoFieldsHook = nil
		wantBusy(t, during)
		f.wantStates(t, "undone", before)
		f.decide(t, e.ID, "unofficial")
		if got := customTag(t, f.ctx, f.svc, f.items[0].PID, releaseStatusKey); !marksUnofficial(got) {
			t.Errorf("the mark = %q, want it on once decided", got)
		}
	})
	t.Run("on what landed", func(t *testing.T) {
		t.Parallel()
		const raw = "Nas - How Ya Livin' (Official Video)"
		ctx, svc, uc := managedUploadFixture(t)
		staged := func() string {
			return stagedSingle(t, ctx, svc, uc, raw, []string{"Blue Room Records"}, &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
		}
		first := staged()
		if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, first, "as-is", "", "", nil); err != nil {
			t.Fatal(err)
		}
		it := entryItem(t, ctx, svc, first)
		if _, err := svc.Tools.DeleteItems(ctx, uc, []string{itemAPIPID(it)}, "permanent", false); err != nil {
			t.Fatal(err)
		}
		// Its file brings the item back, which another entry holds.
		again := staged()
		release, ok := svc.Ingest.claimEntry(string(it.PID))
		if !ok {
			t.Fatal("the item is held already")
		}
		_, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, again, "unofficial", "", "", nil)
		wantBusy(t, err)
		if now := entryItem(t, ctx, svc, again); now.PID != it.PID || now.Title != raw {
			t.Errorf("landed as %s, %q, want it landed on the item it brought back and not renamed", now.PID, now.Title)
		}
		release()
		if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, again, "unofficial", "", "", nil); err != nil {
			t.Fatalf("asked again: %v", err)
		}
		if now := entryItem(t, ctx, svc, again); now.PID != it.PID || now.Title != "How Ya Livin'" {
			t.Errorf("asked again: %s, %q, want the same item under the suggested name", now.PID, now.Title)
		}
	})
	t.Run("an approval, on what landed", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) { cfg.MatchSource = bestReleases{} })
		it, copied := goneBest(t, ctx, svc, uc, "")
		again := searchedAgain(t, ctx, svc, uc, copied)
		release, ok := svc.Ingest.claimEntry(string(it.PID))
		if !ok {
			t.Fatal("the item is held already")
		}
		_, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, again, "approve", "rel-other", "", nil)
		wantBusy(t, err)
		if now := entryItem(t, ctx, svc, again); now.PID != it.PID || now.Title != "Quiet Wire" {
			t.Errorf("landed as %s, %q, want it landed on the item it brought back and nothing written", now.PID, now.Title)
		}
		release()
		if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, again, "approve", "rel-other", "", nil); err != nil {
			t.Fatalf("asked again: %v", err)
		}
		if now := entryItem(t, ctx, svc, again); now.PID != it.PID || now.Title != "Loud Copper" {
			t.Errorf("asked again: %s, %q, want the same item approved", now.PID, now.Title)
		}
	})
}

// searchedAgain is data uploaded and identified, its best left for a person.
func searchedAgain(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, data []byte) string {
	t.Helper()
	libs, err := svc.Roots.Libraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range libs {
		if err := svc.Ingest.SetLibraryMatching(ctx, uc, lib.PID, LibraryMatching{Mode: matchingReview}); err != nil {
			t.Fatal(err)
		}
	}
	id := sendAsking(t, ctx, svc, uc, data, false)
	waitFor(t, func() bool {
		svc.Ingest.DrainMatchQueue(ctx)
		status, p := decidedEntry(t, ctx, svc, id)
		return status == reviewPending && len(p.Candidates) > 0
	}, "the file sent again should be identified")
	return id
}

func wantBusy(t *testing.T, err error) {
	t.Helper()
	if e, ok := err.(*Error); !ok || e.Kind != KindConflict || e.Params["reason"] != "busy" {
		t.Errorf("the decision while the tracks are held = %v, want busy", err)
	}
}
