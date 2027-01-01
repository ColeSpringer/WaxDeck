package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
)

// fieldTags is the tag each field of a track is in.
var fieldTags = map[string]tag.Key{
	"title": tag.Title, "artist": tag.Artist, "album": tag.Album, "album_artist": tag.AlbumArtist,
	"track_no": tag.TrackNumber, "track_total": tag.TrackTotal, "disc_no": tag.DiscNumber, "disc_total": tag.DiscTotal, "media": tag.Media,
	recordingIDField: tag.MBRecordingID,
}

// What a person changed on a track since the approval stays at the undo,
// value and lock, in the catalog and the file. A lock alone keeps a value too.
// All else, the other track with it, is as it was.
func TestAnUndoKeepsWhatWasPutRightOnATrackSince(t *testing.T) {
	t.Parallel()
	const ownID = "9d3f6e40-ad5f-4071-9c2d-3e4f5a6b7c8d"
	type stays struct {
		fields map[string]string
		held   []string
	}
	edit := func(lock bool, fields map[string]string) func(*testing.T, tracksFixture) {
		return func(t *testing.T, f tracksFixture) {
			if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, itemAPIPID(f.items[0]), fields, MetadataEditParams{WriteBack: true, Lock: lock}); err != nil {
				t.Fatal(err)
			}
		}
	}
	press := func(lock bool, fields ...string) func(*testing.T, tracksFixture) {
		return func(t *testing.T, f tracksFixture) {
			if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, itemAPIPID(f.items[0]), fields, lock); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*testing.T, tracksFixture)
		want   stays
	}{
		{"nothing", func(*testing.T, tracksFixture) {}, stays{}},
		{"a title typed and locked", edit(true, map[string]string{"title": "Right Title"}), stays{map[string]string{"title": "Right Title"}, []string{"title"}}},
		{"a title typed", edit(false, map[string]string{"title": "Right Title"}), stays{map[string]string{"title": "Right Title"}, nil}},
		{"the title set back and locked", edit(true, map[string]string{"title": "One"}), stays{map[string]string{"title": "One"}, []string{"title"}}},
		{"the approved title confirmed", edit(true, map[string]string{"title": "Approved One"}), stays{map[string]string{"title": "Approved One"}, []string{"title"}}},
		{"the artist and the numbers", edit(true, map[string]string{"artist": "Right Artist", "track_no": "4", "track_total": "8", "disc_no": "2", "disc_total": "3"}),
			stays{map[string]string{"artist": "Right Artist", "track_no": "4", "track_total": "8", "disc_no": "2", "disc_total": "3"}, []string{"artist", "track_no", "track_total", "disc_no", "disc_total"}}},
		{"the year and the recording", edit(true, map[string]string{"year": "1971", recordingIDField: ownID}),
			stays{map[string]string{"year": "1971", recordingIDField: ownID}, []string{"year", recordingIDField}}},
		{"the album of one", edit(true, map[string]string{"album": "Right Album"}), stays{map[string]string{"album": "Right Album"}, []string{"album"}}},
		{"approved values locked", press(true, "title", "year"), stays{map[string]string{"title": "Approved One", "year": "1999"}, []string{"title", "year"}}},
		{"approved values unlocked", press(false, "title", "year", "album"), stays{}},
		{"a tagger's title over an unlocked one", func(t *testing.T, f tracksFixture) {
			press(false, "title")(t, f)
			setFileTag(t, f.paths[0], tag.Title, "Tagger Title")
			if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
				t.Fatal(err)
			}
		}, stays{map[string]string{"title": "Tagger Title"}, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			own := func(n, recording string) map[string]string {
				return map[string]string{"TRACKNUMBER": n, "TRACKTOTAL": "9", "LABEL": "File Label", "DATE": "1970", "ALBUMARTIST": "Test Ensemble", "MUSICBRAINZ_TRACKID": recording}
			}
			f := openApprovalTracks(t, &fakeReleaseCovers{},
				approvalTrack{title: "One", album: "Before", tags: own("3", "1d3f6e40-ad5f-4071-9c2d-3e4f5a6b7c8d")},
				approvalTrack{title: "Two", album: "Before", tags: own("4", "2d3f6e40-ad5f-4071-9c2d-3e4f5a6b7c8d")})
			fields, other := applyFields(f.item(t, 0)), f.whole(t, 1)
			cand := approvedFacts("Approved One", "Approved Two")
			cand.Artist, cand.Year = "Approved Artist", 1999
			id, _ := f.approve(t, cand, 0, 1)
			tc.change(t, f)
			f.revert(t, id)
			maps.Copy(fields, tc.want.fields)
			got := applyFields(f.item(t, 0))
			for _, field := range slices.Sorted(maps.Keys(fields)) {
				if got[field] != fields[field] {
					t.Errorf("%s = %q, want %q", field, got[field], fields[field])
				}
				if key, ok := fieldTags[field]; ok && fileTag(t, f.paths[0], key) != fields[field] {
					t.Errorf("%s in the file = %q, want %q", field, fileTag(t, f.paths[0], key), fields[field])
				}
			}
			if held := f.heldFields(t, 0); !slices.Equal(held, tc.want.held) {
				t.Errorf("held by a person = %q, want %q", held, tc.want.held)
			}
			for field, locked := range lockedFields(t, f.ctx, f.svc, f.items[0].PID) {
				if locked && !slices.Contains(tc.want.held, field) {
					t.Errorf("%s is locked, want only what a person locked", field)
				}
			}
			if two := f.whole(t, 1); two != other {
				t.Errorf("the other track:\n%s\nwant it as it was:\n%s", two, other)
			}
			it := f.item(t, 0)
			if _, moved := tc.want.fields["album"]; !moved && it.AlbumPID != f.item(t, 1).AlbumPID {
				t.Error("the tracks are on two albums, want the one they came from")
			}
			if info := albumFacts(t, f.ctx, f.svc, it.AlbumPID); info.MBID != "" || info.Barcode != "" || info.Label != "File Label" {
				t.Errorf("its album: release %q, barcode %q, label %q, want nothing of the release", info.MBID, info.Barcode, info.Label)
			}
			if drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, it); err != nil || drift.any() {
				t.Errorf("the file is owed %v (%v), want nothing", drift.owed, err)
			}
		})
	}
}

// The artists of a track are its artist field and a list, and stay or go back
// as one.
func TestAnUndoKeepsTheArtistsCreditedSince(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, approved string
		credits        []reviewCreditDoc
		typed          []string
		want           []string
		locked         bool
	}{
		{"a list, unchanged", "Ada & Bo", []reviewCreditDoc{{Name: "Ada"}, {Name: "Bo"}}, nil, []string{"First", "Second"}, false},
		{"a list, credited again", "Ada & Bo", []reviewCreditDoc{{Name: "Ada"}, {Name: "Bo"}}, []string{"Ada", "Cy"}, []string{"Ada", "Cy"}, true},
		{"one name, unchanged", "Ada", nil, nil, []string{"First", "Second"}, false},
		{"one name, credited again", "Ada", nil, []string{"Cy", "Di"}, []string{"Cy", "Di"}, true},
		{"the approved list confirmed", "Ada & Bo", []reviewCreditDoc{{Name: "Ada"}, {Name: "Bo"}}, []string{"Ada", "Bo"}, []string{"Ada", "Bo"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"}, approvalTrack{title: "Two", album: "Before"})
			for i := range f.items {
				setFileTag(t, f.paths[i], tag.Artist, "First", "Second")
			}
			if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
				t.Fatal(err)
			}
			before := []string{f.whole(t, 0), f.whole(t, 1)}
			cand := approvedFacts("One", "Two")
			cand.Artist, cand.Credits = tc.approved, tc.credits
			id, _ := f.approve(t, cand, 0, 1)
			if tc.typed != nil {
				if _, err := f.svc.Editor.SetItemCredits(f.ctx, f.uc, itemAPIPID(f.items[0]), string(model.RoleArtist), tc.typed, MetadataEditParams{WriteBack: true, Lock: true}); err != nil {
					t.Fatal(err)
				}
			}
			f.revert(t, id)
			if got := artistCredits(t, f.ctx, f.svc, f.items[0].PID); !slices.Equal(got, tc.want) {
				t.Errorf("artists = %q, want %q", got, tc.want)
			}
			if got := fileTags(t, f.paths[0], tag.Artist); !slices.Equal(got, tc.want) {
				t.Errorf("artists in the file = %q, want %q", got, tc.want)
			}
			if held := slices.Contains(f.heldFields(t, 0), "artist"); held != tc.locked {
				t.Errorf("the artists are held by a person: %v, want %v", held, tc.locked)
			}
			if tc.typed == nil {
				if got := f.whole(t, 0); got != before[0] {
					t.Errorf("undone:\n%s\nwant it as it was:\n%s", got, before[0])
				}
			}
			if got := f.whole(t, 1); got != before[1] {
				t.Errorf("the other track:\n%s\nwant it as it was:\n%s", got, before[1])
			}
		})
	}
}

// An album somebody renamed since keeps the name, and loses the release and
// what came with it all the same.
func TestAnUndoKeepsAnAlbumsNewNameWithoutTheRelease(t *testing.T) {
	t.Parallel()
	own := map[string]string{"BARCODE": fileBarcode, "LABEL": "File Label", "ALBUMARTIST": "Test Ensemble"}
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: own}, approvalTrack{title: "Two", album: "Before", tags: own})
	id, _ := f.approve(t, approvedFacts("Approved One", "Two"), 0, 1)
	album := f.item(t, 0).AlbumPID
	if _, err := f.svc.Editor.RenameEntity(f.ctx, "album", apiPID(PrefixAlbum, album), map[string]string{"album": "Right Name"}, MetadataEditParams{WriteBack: true, Lock: true}); err != nil {
		t.Fatal(err)
	}
	f.revert(t, id)
	for i, title := range []string{"One", "Two"} {
		it := f.item(t, i)
		info := albumFacts(t, f.ctx, f.svc, it.AlbumPID)
		if it.Album != "Right Name" || it.AlbumPID != album || it.Title != title || fileTag(t, f.paths[i], tag.Album) != "Right Name" {
			t.Errorf("track %d is %q on %q, in the file %q, want %q on the album renamed", i, it.Title, it.Album, fileTag(t, f.paths[i], tag.Album), title)
		}
		if info.MBID != "" || edition(info) != fileBarcode+" | File Label |  |  | " || fileTag(t, f.paths[i], tag.MBReleaseID) != "" || fileTag(t, f.paths[i], tag.Barcode) != fileBarcode {
			t.Errorf("track %d: its album holds %q and %s, want its own facts and no release", i, info.MBID, edition(info))
		}
	}
	if got := f.heldFields(t, 0); !slices.Equal(got, []string{"album"}) {
		t.Errorf("held by a person = %q, want the album's name", got)
	}
}

// A title locked with the lock button before an approval wrote over it comes
// back at the undo, locked as it was: that lock is no sign of one set since.
func TestAnUndoGivesATitleLockedByTheButtonBack(t *testing.T) {
	t.Parallel()
	for _, list := range []bool{false, true} {
		t.Run(fmt.Sprintf("artists as a list %v", list), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
			if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, itemAPIPID(f.items[0]), []string{"title", "artist"}, true); err != nil {
				t.Fatal(err)
			}
			before := f.whole(t, 0)
			cand := approvedFacts("Approved One")
			cand.Artist = "Ada & Bo"
			if list {
				cand.Credits = []reviewCreditDoc{{Name: "Ada"}, {Name: "Bo"}}
			}
			id, _ := f.approve(t, cand, 0)
			if it := f.item(t, 0); it.Title != "Approved One" {
				t.Fatalf("approved title = %q", it.Title)
			}
			f.revert(t, id)
			if got := f.whole(t, 0); got != before {
				t.Errorf("undone:\n%s\nwant it as it was:\n%s", got, before)
			}
			if got := f.heldFields(t, 0); !slices.Equal(got, []string{"title", "artist"}) {
				t.Errorf("held by a person = %q, want the title and the artist", got)
			}
		})
	}
}

// A second try with another release that stops before it writes knows still
// what the first had left, and gives back what stood before both.
func TestTwoStoppedApprovalsAreTakenBack(t *testing.T) {
	t.Parallel()
	for _, then := range []string{"skip", "approve"} {
		t.Run(then, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: map[string]string{"LABEL": "File Label", "TRACKNUMBER": "7", discTitleKey: "Bonus"}})
			before := f.whole(t, 0)
			first, other := approvedFacts("Approved One"), approvedFacts("Other One")
			first.Artist, first.Credits, first.Pairings[0].DiscSubtitle = "Ada & Bo", []reviewCreditDoc{{Name: "Ada"}, {Name: "Bo"}}, "Remixes"
			other.MBID, other.ReleaseGroupMBID, other.Title, other.Artist, other.Pairings[0].DiscSubtitle = rematchRelease, rematchGroup, "Other", "Cy", "Live"
			e := pendingMatch(t, f.ctx, f.svc, first, f.items[0])
			_, payload := decidedEntry(t, f.ctx, f.svc, e.ID)
			payload.Candidates = append(payload.Candidates, other)
			e.Payload = marshalJSON(payload)
			if err := f.svc.db.UpdateReviewEntry(f.ctx, e); err != nil {
				t.Fatal(err)
			}
			stopped := errors.New("the server stopped")
			stop := func(mbid string) {
				if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", mbid, "", nil); err == nil {
					t.Fatal("the approval succeeded, want it stopped")
				}
			}
			f.svc.Ingest.appliedWriteHook = func() error { return stopped }
			stop(first.MBID)
			f.svc.Ingest.appliedWriteHook = nil
			f.svc.Ingest.editFieldsHook = func(context.Context, []model.ItemFieldEdit, waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
				return nil, stopped
			}
			stop(other.MBID)
			f.svc.Ingest.editFieldsHook = nil
			if then == "skip" {
				f.decide(t, e.ID, then)
			} else {
				if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, then, other.MBID, "", nil); err != nil {
					t.Fatal(err)
				}
				f.revert(t, e.ID)
			}
			if got := f.whole(t, 0); got != before {
				t.Errorf("%s:\n%s\nwant it as it was:\n%s", then, got, before)
			}
		})
	}
}

// An undo that stopped, asked for again, still keeps what was typed since,
// and one that finds everything changed is an undo all the same.
func TestAStoppedUndoKeepsTheTrackPutRight(t *testing.T) {
	t.Parallel()
	for _, written := range []bool{false, true} {
		t.Run(fmt.Sprintf("written %v", written), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{},
				approvalTrack{title: "One", album: "Before", tags: map[string]string{"LABEL": "File Label"}}, approvalTrack{title: "Two", album: "Before", tags: map[string]string{"LABEL": "File Label"}})
			if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, itemAPIPID(f.items[1]), []string{"title"}, true); err != nil {
				t.Fatal(err)
			}
			other := f.whole(t, 1)
			id, _ := f.approve(t, approvedFacts("Approved One", "Approved Two"), 0, 1)
			f.typeAndLock(t, 0, map[string]string{"title": "Right Title"})
			f.editAlbum(t, 0, true, map[string]string{"country": "JP"})
			stopped := errors.New("the server stopped")
			f.svc.Ingest.undoFieldsHook = func(ctx context.Context, edits []model.ItemFieldEdit, opts waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
				if written {
					if _, err := f.svc.lib.EditItemsFields(ctx, edits, opts); err != nil {
						t.Error(err)
					}
				}
				return nil, stopped
			}
			if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err == nil {
				t.Fatal("the undo succeeded, want it stopped")
			}
			f.svc.Ingest.undoFieldsHook = nil
			f.revert(t, id)
			it := f.item(t, 0)
			if it.Title != "Right Title" || it.Album != "Before" || fileTag(t, f.paths[0], tag.Title) != "Right Title" || !slices.Equal(f.heldFields(t, 0), []string{"title"}) {
				t.Errorf("%q on %q, held %q, want the title typed on the album before", it.Title, it.Album, f.heldFields(t, 0))
			}
			if info := albumFacts(t, f.ctx, f.svc, it.AlbumPID); edition(info) != " | File Label |  |  | JP" || info.MBID != "" {
				t.Errorf("album = %s of release %q, want its own label and the country typed", edition(info), info.MBID)
			}
			if two := f.item(t, 1); two.Title != "Two" || !slices.Equal(f.heldFields(t, 1), []string{"title"}) {
				t.Errorf("the other track:\n%s\nwant it as it was:\n%s", f.whole(t, 1), other)
			}
		})
	}
	t.Run("all of it changed", func(t *testing.T) {
		t.Parallel()
		f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
		id, _ := f.approve(t, approvedFacts("Approved One"), 0)
		all := applyFields(f.item(t, 0))
		delete(all, "compilation")
		for field, v := range all {
			if v == "" {
				delete(all, field)
			}
		}
		f.typeAndLock(t, 0, all)
		f.revert(t, id)
		got := applyFields(f.item(t, 0))
		for field, v := range all {
			if got[field] != v {
				t.Errorf("%s = %q, want %q kept", field, got[field], v)
			}
		}
		if status, _ := decidedEntry(t, f.ctx, f.svc, id); status != reviewPending {
			t.Errorf("the entry is %s, want it undone and waiting", status)
		}
		if it := f.item(t, 0); it.AlbumMBID != "" {
			t.Errorf("its album holds release %q, want none", it.AlbumMBID)
		}
	})
}

// A decision that files a download under the suggested name writes as a
// person's edit does. Its undo takes back what still reads so, and keeps in the
// file what was put right since.
func TestAnUndoneSuggestedNameKeepsWhatWasTypedSince(t *testing.T) {
	t.Parallel()
	const raw = "Nas - How Ya Livin' (Official Video)"
	for _, action := range []string{"unofficial", "as-is"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, raw, []string{"Blue Room Records"}, &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, action, "", "", new(true)); err != nil {
				t.Fatal(err)
			}
			it := entryItem(t, ctx, svc, id)
			if it.Title != "How Ya Livin'" || it.Artist != "Nas" {
				t.Fatalf("filed as %q by %q", it.Title, it.Artist)
			}
			if _, err := svc.Editor.EditItemMetadata(ctx, uc, itemAPIPID(it), map[string]string{"title": "How Ya Livin"}, MetadataEditParams{WriteBack: true, Lock: true, Force: true}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); err != nil {
				t.Fatalf("revert: %v", err)
			}
			staged := wantStagedAgain(t, ctx, svc, id)[0]
			if title, by, album := fileTag(t, staged, tag.Title), fileTag(t, staged, tag.Artist), fileTag(t, staged, tag.Album); title != "How Ya Livin" || by != "Blue Room Records" || album != "" {
				t.Errorf("after the undo %q by %q on %q, want the title typed by the delivered artist, on none", title, by, album)
			}
		})
	}
}

// A download filed under the suggested name, then matched, waits for the match
// to be undone, and is then filed so again. Undone too and kept as it came, it is
// as it was delivered, on the single's album an unmatched one has.
func TestADownloadFiledThenMatchedIsUndoneNewestFirst(t *testing.T) {
	t.Parallel()
	const raw = "Nas - How Ya Livin' (Official Video)"
	ctx, svc, uc := managedUploadFixture(t)
	filed := stagedSingle(t, ctx, svc, uc, raw, []string{"Blue Room Records"}, &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, filed, "as-is", "", "", new(true)); err != nil {
		t.Fatal(err)
	}
	album := entryItem(t, ctx, svc, filed).Album
	cand := approvedFacts("How Ya Livin'")
	cand.Artist = "Nas"
	e := pendingMatch(t, ctx, svc, cand, entryItem(t, ctx, svc, filed))
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, e.ID, "approve", "", "", nil); err != nil {
		t.Fatal(err)
	}
	wantUnderLater(t, ctx, svc, uc, filed)
	for _, step := range []struct{ id, title, artist, album string }{
		{e.ID, "How Ya Livin'", "Nas", album},
		{filed, raw, "Blue Room Records", raw + singleAlbumSuffix},
	} {
		if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, step.id); err != nil {
			t.Fatal(err)
		}
		if step.id == filed {
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, filed, "as-is", "", "", nil); err != nil {
				t.Fatal(err)
			}
		}
		it := entryItem(t, ctx, svc, filed)
		if it.Title != step.title || it.Artist != step.artist || it.Album != step.album || it.AlbumArtist != step.artist || it.AlbumMBID != "" {
			t.Errorf("undone: %q by %q on %q by %q, want %q by %q on %q", it.Title, it.Artist, it.Album, it.AlbumArtist, step.title, step.artist, step.album)
		}
	}
	for field, locked := range lockedFields(t, ctx, svc, entryItem(t, ctx, svc, filed).PID) {
		if locked {
			t.Errorf("%s is locked, want nothing locked", field)
		}
	}
}

// Filing a download under the suggested name stopped part way, and it was then
// approved to a release of that name: the undo gives back what was delivered,
// not what the stopped decision had typed.
func TestAnApprovalAfterAStoppedSuggestedNameIsUndone(t *testing.T) {
	t.Parallel()
	const raw = "Nas - How Ya Livin' (Official Video)"
	ctx, svc, uc := managedUploadFixture(t)
	id := stagedSingle(t, ctx, svc, uc, raw, []string{"Blue Room Records"}, &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
	svc.Ingest.decidedWriteHook = func() error { return errors.New("the server stopped") }
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", new(true)); err == nil {
		t.Fatal("the decision succeeded, want it stopped")
	}
	svc.Ingest.decidedWriteHook = nil
	if it := entryItem(t, ctx, svc, id); it.Title != "How Ya Livin'" {
		t.Fatalf("the stopped decision left %q", it.Title)
	}
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	_, payload := decidedEntry(t, ctx, svc, id)
	cand := approvedFacts("How Ya Livin'")
	cand.Artist = "Nas"
	payload.Candidates = []reviewCandidateDoc{cand}
	e.Payload = marshalJSON(payload)
	if err := svc.db.UpdateReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "approve", cand.MBID, "", nil); err != nil {
		t.Fatal(err)
	}
	held, err := svc.Editor.heldByHand(ctx, entryItem(t, ctx, svc, id).PID, "title", "artist")
	if err != nil || len(held) != 0 {
		t.Errorf("held by a person once approved = %q (%v), want nothing: nobody typed it", held, err)
	}
	if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); err != nil {
		t.Fatal(err)
	}
	staged := wantStagedAgain(t, ctx, svc, id)[0]
	if title, by, album := fileTag(t, staged, tag.Title), fileTag(t, staged, tag.Artist), fileTag(t, staged, tag.Album); title != raw || by != "Blue Room Records" || album != "" {
		t.Errorf("undone: %q by %q on %q, want it as delivered", title, by, album)
	}
}

// What filling an album in gave it after an approval came with that release,
// and goes with it at the undo, the tracks' totals too, out of the files as
// well. What a person, another provider or an earlier fill gave stays.
func TestAnUndoTakesWhatTheAlbumWasFilledInWith(t *testing.T) {
	t.Parallel()
	const earlier = "3b1f4c2e-9a55-4c0b-8a53-6f2f3f1f7b10"
	full := on(pressing(approvedRelease, approvedBarcode, "Their Label", 2), "CD")
	full.CatalogNumber, full.Country = "TW019D", "GB"
	old := pressing(earlier, "4006381333931", "Old Label", 9)
	bare := func() reviewCandidateDoc {
		c := candidateOver(approvedRelease, approvedGroup, "Approved One", "Approved Two")
		for i := range c.Pairings {
			c.Pairings[i].Disc = 1
		}
		return c
	}
	filled := []string{"barcode", "label", "catalog_number", "country", "track_total", "disc_total", "media"}
	for _, tc := range []struct {
		name   string
		tracks []approvalTrack
		first  func(*testing.T, tracksFixture)
		cand   func() reviewCandidateDoc
		fills  []string
	}{
		{"an album", []approvalTrack{{title: "One", album: "Before"}, {title: "Two", album: "Before"}}, nil, bare, filled},
		{"an album of the release's name", []approvalTrack{
			{title: "One", album: "The Release", tags: map[string]string{"ALBUMARTIST": "The Release Artist"}},
			{title: "Two", album: "The Release", tags: map[string]string{"ALBUMARTIST": "The Release Artist"}},
		}, nil, bare, filled},
		{"singles", []approvalTrack{{title: "One", album: "One"}, {title: "Two", album: "Two"}}, nil, bare, filled},
		{"one with a label of its own", []approvalTrack{{title: "One", album: "Before", tags: map[string]string{"LABEL": "File Label"}}, {title: "Two", album: "Before", tags: map[string]string{"LABEL": "File Label"}}}, nil,
			bare, slices.DeleteFunc(slices.Clone(filled), func(f string) bool { return f == "label" })},
		{"one filled in before", []approvalTrack{{title: "One", album: "Before"}, {title: "Two", album: "Before"}}, func(t *testing.T, f tracksFixture) {
			f.editAlbum(t, 0, true, map[string]string{"mbid": earlier})
			f.fill(t, apiPID(PrefixAlbum, f.items[0].AlbumPID), true, "barcode", "label", "track_total", "disc_total")
		}, bare, filled},
		{"what the approval wrote, corrected", []approvalTrack{{title: "One", album: "Before"}, {title: "Two", album: "Before"}}, nil, func() reviewCandidateDoc {
			c := bare()
			c.Barcode, c.Label = "4006381333931", "Their Labl"
			return c
		}, filled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracksWith(t, &fakeReleaseCovers{}, func(c *Config) { c.MatchSource = knownReleases(full, old) }, tc.tracks...)
			if tc.first != nil {
				tc.first(t, f)
			}
			before := []string{f.whole(t, 0), f.whole(t, 1)}
			id, _ := f.approve(t, tc.cand(), 0, 1)
			f.fill(t, apiPID(PrefixAlbum, f.item(t, 0).AlbumPID), true, tc.fills...)
			f.revert(t, id)
			for i := range f.items {
				if got := f.whole(t, i); got != before[i] {
					t.Errorf("track %d:\n%s\nwant it as it was:\n%s", i, got, before[i])
				}
			}
		})
	}
	t.Run("a song others stay on the album of", func(t *testing.T) {
		t.Parallel()
		f := openApprovalTracksWith(t, &fakeReleaseCovers{}, func(c *Config) { c.MatchSource = knownReleases(full) },
			approvalTrack{title: "One", album: "One"}, approvalTrack{title: "Two", album: "Two"})
		before := []string{f.ownTags(t, 0), f.ownTags(t, 1)}
		one, two := bare(), bare()
		one.Pairings, two.Pairings = one.Pairings[:1], two.Pairings[1:]
		two.Pairings[0].TrackIndex = 0
		first, _ := f.approve(t, one, 0)
		second, _ := f.approve(t, two, 1)
		album := f.item(t, 0).AlbumPID
		f.fill(t, apiPID(PrefixAlbum, album), true, filled...)
		f.revert(t, second)
		if got := f.ownTags(t, 1); got != before[1] || f.item(t, 1).TrackTotal != 0 {
			t.Errorf("the song that left carries %s, of %d tracks, want %s", got, f.item(t, 1).TrackTotal, before[1])
		}
		if got := edition(albumFacts(t, f.ctx, f.svc, album)); got != approvedBarcode+" | Their Label | TW019D | CD | GB" || f.item(t, 0).TrackTotal != 2 {
			t.Errorf("the album it left = %s, want it filled in still", got)
		}
		f.revert(t, first)
		if got := f.ownTags(t, 0); got != before[0] {
			t.Errorf("the first song carries %s, want %s", got, before[0])
		}
	})
	t.Run("not what others gave", func(t *testing.T) {
		t.Parallel()
		f := openApprovalTracksWith(t, &fakeReleaseCovers{}, func(c *Config) { c.MatchSource = knownReleases(full) },
			approvalTrack{title: "One", album: "Before"}, approvalTrack{title: "Two", album: "Before"})
		id, _ := f.approve(t, bare(), 0, 1)
		album := f.item(t, 0).AlbumPID
		f.editAlbum(t, 0, true, map[string]string{"country": "JP"})
		if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, album, map[string]string{"label": "Deezer Label"},
			entityEditAs(model.SourceEnrichment, "deezer", true, true)); err != nil {
			t.Fatal(err)
		}
		f.typeAndLock(t, 0, map[string]string{"track_total": "12"})
		f.fill(t, apiPID(PrefixAlbum, album), true, "barcode", "catalog_number", "track_total", "disc_total", "media")
		f.revert(t, id)
		one, two := f.item(t, 0), f.item(t, 1)
		if got := edition(albumFacts(t, f.ctx, f.svc, one.AlbumPID)); got != " | Deezer Label |  |  | JP" || one.TrackTotal != 12 || two.TrackTotal != 0 || one.DiscTotal != 0 {
			t.Errorf("album = %s, totals %d and %d of %d discs, want the country and total typed and the other provider's label", got, one.TrackTotal, two.TrackTotal, one.DiscTotal)
		}
	})
}
