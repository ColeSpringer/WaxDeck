package service

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
)

// typeAndLock types values into a track's fields and locks them, its file
// too.
func (f tracksFixture) typeAndLock(t *testing.T, i int, fields map[string]string) {
	t.Helper()
	if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, itemAPIPID(f.items[i]), fields, MetadataEditParams{WriteBack: true, Lock: true}); err != nil {
		t.Fatal(err)
	}
}

func (f tracksFixture) heldFields(t *testing.T, i int) []string {
	t.Helper()
	held, err := f.svc.Editor.heldByHand(f.ctx, f.items[i].PID, "title", "artist", "album", "album_artist", "year", "track_no", "track_total", "disc_no", "disc_total", recordingIDField)
	if err != nil {
		t.Fatal(err)
	}
	return held
}

// A value somebody typed and locked stays theirs where a match agrees with
// it, however it is approved: the next match with another one waits for
// them, and an undo has nothing of it to take back.
func TestALockAMatchAgreesWithStaysThePersons(t *testing.T) {
	t.Parallel()
	for _, auto := range []bool{true, false} {
		t.Run(map[bool]string{true: "by itself", false: "by a person"}[auto], func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracksWith(t, &fakeReleaseCovers{}, func(c *Config) { c.MatchSource = bestReleases{} },
				approvalTrack{title: "One", album: "Before"}, approvalTrack{title: "Two", album: "Before"})
			f.typeAndLock(t, 0, map[string]string{"title": "My Title", "artist": "Ada & Bo", "year": "1999"})
			if _, err := f.svc.Editor.SetItemCredits(f.ctx, f.uc, itemAPIPID(f.items[0]), string(model.RoleArtist), []string{"Ada", "Bo"}, MetadataEditParams{WriteBack: true, Lock: true, Force: true}); err != nil {
				t.Fatal(err)
			}
			cand := approvedFacts("My Title", "Two")
			cand.Artist, cand.Year, cand.Credits = "Ada & Bo", 1999, []reviewCreditDoc{{Name: "Ada"}, {Name: "Bo"}}
			var id string
			if auto {
				e := pendingMatch(t, f.ctx, f.svc, cand, f.items[0], f.items[1])
				_, payload := decidedEntry(t, f.ctx, f.svc, e.ID)
				f.svc.Ingest.autoApplyEntry(f.ctx, &e, &payload, cand.MBID, false)
				if status, payload := decidedEntry(t, f.ctx, f.svc, e.ID); status != reviewAutoApplied {
					t.Fatalf("entry = %s (%s), want it applied: nothing held changes", status, payload.ApplyFailed)
				}
				id = e.ID
			} else {
				id, _ = f.approve(t, cand, 0, 1)
			}
			typed := []string{"title", "artist", "year"}
			if got := f.heldFields(t, 0); !slices.Equal(got, typed) {
				t.Errorf("held by a person after the match = %q, want %q", got, typed)
			}
			if one, two := f.item(t, 0), f.item(t, 1); one.Album != cand.Title || one.AlbumPID != two.AlbumPID || one.AlbumPID != f.items[0].AlbumPID {
				t.Errorf("on %q %s and %s, want both on the album they were on, renamed", one.Album, one.AlbumPID, two.AlbumPID)
			}
			other := approvedFacts("Another Title", "Two")
			other.MBID, other.Artist, other.Year, other.Credits = rematchRelease, cand.Artist, 1999, cand.Credits
			status, payload := f.autoApply(t, other, false, 0, 1)
			if it := f.item(t, 0); status != reviewPending || it.Title != "My Title" {
				t.Errorf("the next match is %s (%q), the title %q, want it waiting and the title kept", status, payload.ApplyFailed, it.Title)
			}
			f.revert(t, id)
			it := f.item(t, 0)
			if it.Title != "My Title" || it.Year != 1999 || it.Album != "Before" || fileTag(t, f.paths[0], tag.Title) != "My Title" {
				t.Errorf("undone: %q of %d on %q, want what was typed on the album before", it.Title, it.Year, it.Album)
			}
			if got := artistCredits(t, f.ctx, f.svc, it.PID); !slices.Equal(got, []string{"Ada", "Bo"}) {
				t.Errorf("undone: artists %q, want the two typed", got)
			}
			if got := f.heldFields(t, 0); !slices.Equal(got, typed) {
				t.Errorf("held by a person after the undo = %q, want %q", got, typed)
			}
		})
	}
}

// A track every field of which a person holds as the release has it takes
// the release all the same, on its album, and gives it back at an undo. It
// is on one album with the others, whose fields are written.
func TestAMatchOfATrackHeldWholeRecordsItsRelease(t *testing.T) {
	t.Parallel()
	whole := func(cand reviewCandidateDoc, i int) map[string]string {
		p := cand.Pairings[i]
		return map[string]string{
			"title": p.Title, "artist": cand.Artist, "album": cand.Title, "album_artist": cand.Artist,
			"track_no": zeroableInt(p.Position), "track_total": zeroableInt(p.TrackTotal), "disc_no": zeroableInt(p.Disc),
			"disc_total": zeroableInt(cand.MediaCount), "media": p.Medium, recordingIDField: p.RecordingMBID,
		}
	}
	t.Run("a single", func(t *testing.T) {
		t.Parallel()
		f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
		cand := approvedFacts("One")
		f.typeAndLock(t, 0, whole(cand, 0))
		before := f.whole(t, 0)
		id, _ := f.approve(t, cand, 0)
		if it := f.item(t, 0); it.AlbumMBID != approvedRelease || edition(albumFacts(t, f.ctx, f.svc, it.AlbumPID)) != approvedCD {
			t.Fatalf("approved: release %q, album %s", it.AlbumMBID, edition(albumFacts(t, f.ctx, f.svc, it.AlbumPID)))
		}
		f.revert(t, id)
		if got := f.whole(t, 0); got != before {
			t.Errorf("undone:\n%s\nwant it as it was:\n%s", got, before)
		}
	})
	// The album title typed took it off the album its file's release id had it on.
	t.Run("one of two", func(t *testing.T) {
		t.Parallel()
		tags := map[string]string{"MUSICBRAINZ_ALBUMID": priorRelease}
		f := openApprovalTracks(t, &fakeReleaseCovers{},
			approvalTrack{title: "One", album: "Before", tags: tags}, approvalTrack{title: "Two", album: "Before", tags: tags})
		cand := approvedFacts("One", "Two")
		f.typeAndLock(t, 0, whole(cand, 0))
		before := []string{f.whole(t, 0), f.whole(t, 1)}
		if f.item(t, 0).AlbumPID == f.item(t, 1).AlbumPID {
			t.Fatal("the tracks are on one album before the match")
		}
		id, _ := f.approve(t, cand, 0, 1)
		one, two := f.item(t, 0), f.item(t, 1)
		if one.AlbumPID != two.AlbumPID || one.AlbumMBID != approvedRelease || two.Album != cand.Title {
			t.Errorf("on %s and %s (%q) of release %q, want both on one of the approved one", one.AlbumPID, two.AlbumPID, two.Album, one.AlbumMBID)
		}
		f.revert(t, id)
		for i := range f.items {
			if got := f.whole(t, i); got != before[i] {
				t.Errorf("track %d undone:\n%s\nwant it as it was:\n%s", i, got, before[i])
			}
		}
		if f.item(t, 0).AlbumPID == f.item(t, 1).AlbumPID {
			t.Error("undone, the tracks are on one album")
		}
	})
}

// edit types values into a track's fields as the editor does, without Force.
func (f tracksFixture) edit(i int, fields map[string]string) error {
	_, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, itemAPIPID(f.items[i]), fields, MetadataEditParams{WriteBack: true, Lock: true})
	return err
}

// editLabel is edit for the label of a track's album.
func (f tracksFixture) editLabel(t *testing.T, i int, label string) error {
	t.Helper()
	_, err := f.svc.Editor.EditEntity(f.ctx, "album", apiPID(PrefixAlbum, f.item(t, i).AlbumPID), map[string]string{"label": label}, MetadataEditParams{WriteBack: true, Lock: true})
	return err
}

// A date and its year are one field: a lock a person set on either holds both
// against an edit without Force, over a file's value and an approval's.
func TestALockOnADateHoldsItsYear(t *testing.T) {
	t.Parallel()
	for _, approved := range []bool{false, true} {
		t.Run(fmt.Sprintf("approved %t", approved), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: map[string]string{"DATE": "2011-05-03"}})
			if approved {
				cand := approvedFacts("One")
				cand.Year = 2011
				f.approve(t, cand, 0)
			}
			f.press(t, "date")
			if err := f.edit(0, map[string]string{"year": "1999"}); KindOf(err) != KindLocked || !strings.HasSuffix(err.Error(), ": year") {
				t.Errorf("an edit of the year = %v, want it refused, naming the year", err)
			}
			if got := f.item(t, 0).Year; got != 2011 {
				t.Errorf("the year = %d, want 2011 kept", got)
			}
		})
	}
}

// A duplicate merged into an approved album brings the lock somebody set on its
// label, which is theirs there too: an edit without Force and the next match both
// stop at it, and the values beside it still give way.
func TestAMergeBringsThePersonsLock(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "One"}, approvalTrack{title: "Two", album: "Two"})
	f.approve(t, approvedFacts("One"), 0)
	f.editAlbum(t, 1, true, map[string]string{"label": "My Label"})
	album := f.item(t, 0).AlbumPID
	if _, err := f.svc.Health.MergeDuplicates(f.ctx, f.uc, "album", apiPID(PrefixAlbum, album), []string{apiPID(PrefixAlbum, f.item(t, 1).AlbumPID)}); err != nil {
		t.Fatal(err)
	}
	label := albumFacts(t, f.ctx, f.svc, album).Label
	if err := f.editLabel(t, 0, "Else"); KindOf(err) != KindLocked {
		t.Errorf("an edit of the label = %v, want it refused", err)
	}
	if _, err := f.svc.Editor.EditEntity(f.ctx, "album", apiPID(PrefixAlbum, album), map[string]string{"country": "GB"}, MetadataEditParams{Lock: true}); err != nil {
		t.Errorf("an edit of the country, the approval's alone = %v, want it to land", err)
	}
	other := candidateOver(rematchRelease, rematchGroup, "One", "Two")
	other.Title, other.Label = "Other", "Other Label"
	f.approve(t, other, 0, 1)
	if got := albumFacts(t, f.ctx, f.svc, f.item(t, 0).AlbumPID).Label; got != label {
		t.Errorf("the next match left the label %q, want %q kept", got, label)
	}
}

// Two approvals, the second undone: what the first wrote takes a correction
// without Force as it did before the second, in every kind of field.
func TestAnEditPassesAfterTheSecondOfTwoApprovalsIsUndone(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"}, approvalTrack{title: "Two", album: "Before"})
	first := approvedFacts("Aproved One", "Aproved Two")
	first.Artist, first.Credits = "Ada & Bo", []reviewCreditDoc{{Name: "Ada"}, {Name: "Bo"}}
	f.approve(t, first, 0, 1)
	other := approvedFacts("Else One", "Else Two")
	other.MBID, other.ReleaseGroupMBID, other.Title, other.Label, other.Year = rematchRelease, rematchGroup, "Else", "Else Label", 1971
	other.Artist, other.Credits = "Cy x Di", []reviewCreditDoc{{Name: "Cy"}, {Name: "Di"}}
	other.Pairings[1].DiscSubtitle = "Else"
	second, _ := f.approve(t, other, 0, 1)
	f.revert(t, second)
	if got := f.item(t, 1); got.Title != "Aproved Two" {
		t.Fatalf("undone, the title is %q", got.Title)
	}
	api := itemAPIPID(f.items[1])
	for what, edit := range map[string]func() error{
		"fields": func() error {
			return f.edit(1, map[string]string{"title": "Approved Two", "year": "1999", "track_total": "9"})
		},
		"artists": func() error {
			_, err := f.svc.Editor.SetItemCredits(f.ctx, f.uc, api, string(model.RoleArtist), []string{"Ada", "Bob"}, MetadataEditParams{WriteBack: true, Lock: true})
			return err
		},
		"disc title": func() error {
			_, err := f.svc.Editor.SetItemTag(f.ctx, f.uc, api, discTitleKey, []string{"Remix"}, MetadataEditParams{WriteBack: true, Lock: true})
			return err
		},
		"label": func() error { return f.editLabel(t, 1, "Right Label") },
	} {
		if err := edit(); err != nil {
			t.Errorf("an edit of the %s = %v, want it to land", what, err)
		}
	}
}

// A value an approval wrote that a person locked is theirs: the next release,
// with nothing for it or another value, leaves the track total and the label, and
// undone, they stay with the lock while the rest goes back.
func TestALockOnAnApprovalsOwnValueIsThePersons(t *testing.T) {
	t.Parallel()
	for _, silent := range []bool{true, false} {
		t.Run(fmt.Sprintf("a silent release %t", silent), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
			cand := approvedFacts("Approved One")
			first, _ := f.approve(t, cand, 0)
			f.press(t, "track_total", "title")
			if err := f.svc.lib.LockEntity(f.ctx, model.MergeAlbum, f.item(t, 0).AlbumPID, waxbin.LockOptions{}, "label"); err != nil {
				t.Fatal(err)
			}
			other := candidateOver(rematchRelease, rematchGroup, "Approved One")
			other.Title = "Else"
			if !silent {
				other.Label = "Else Label"
			}
			second, _ := f.approve(t, other, 0)
			check := func(when string) {
				t.Helper()
				it := f.item(t, 0)
				if it.Title != "Approved One" || it.TrackTotal != cand.Pairings[0].TrackTotal {
					t.Errorf("%s: %q of %d, want both as they were locked", when, it.Title, it.TrackTotal)
				}
				row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, it.AlbumPID, "label")
				if got := albumFacts(t, f.ctx, f.svc, it.AlbumPID).Label; got != cand.Label || row == nil || row.LockSource != model.SourceUser {
					t.Errorf("%s: the label is %q (%+v), want %q under the person's lock", when, got, row, cand.Label)
				}
				if held := f.heldFields(t, 0); !slices.Equal(held, []string{"title", "track_total"}) {
					t.Errorf("%s: held by a person = %q", when, held)
				}
			}
			check("approved again")
			f.revert(t, second)
			check("the second undone")
			f.revert(t, first)
			check("both undone")
			if it := f.item(t, 0); it.Album != "Before" || it.AlbumMBID != "" {
				t.Errorf("both undone: on %q of release %q, want its own album", it.Album, it.AlbumMBID)
			}
		})
	}
}

// A cover an approval gave and a person pinned is theirs, over its lock or once
// that is off: the next release's leaves it, and so does an undo. One only
// unpinned gives way to the next release's.
func TestAPinnedApprovalsCoverIsThePersons(t *testing.T) {
	t.Parallel()
	given, next := thumbnailPNG(t, 30), thumbnailPNG(t, 60)
	for name, presses := range map[string][]bool{"pinned": {true}, "unpinned and pinned": {false, true}, "unpinned": {false}} {
		for _, then := range []string{"approved again", "undone"} {
			t.Run(name+", "+then, func(t *testing.T) {
				t.Parallel()
				thumb := thumbnailPNG(t, 200)
				f := openApprovalFixture(t, approvalSetup{origin: model.SourceYouTube, picture: thumb,
					covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: given, rematchRelease: next}}})
				id, _ := f.approve(t)
				for _, lock := range presses {
					if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, apiPID(PrefixTrack, f.it.PID), []string{"art"}, lock); err != nil {
						t.Fatal(err)
					}
				}
				want := given
				if then == "undone" {
					if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err != nil {
						t.Fatal(err)
					}
					if name == "unpinned" {
						want = thumb
					}
				} else {
					cand := approvedCandidate()
					cand.MBID, cand.ReleaseGroupMBID = rematchRelease, rematchGroup
					f.approveAs(t, cand)
					if name == "unpinned" {
						want = next
					}
				}
				if !bytes.Equal(filePicture(t, f.path), want) {
					t.Error("the file has another picture than it should")
				}
				if pinned := name != "unpinned"; f.locked(t) != (pinned || then == "approved again") {
					t.Errorf("the cover is locked = %t", f.locked(t))
				}
			})
		}
	}
}

// A title somebody typed and locked is theirs again once an approval over it is
// undone, in where it came from as in its lock.
func TestAnUndoGivesATypedValueBackAsTyped(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
	f.typeAndLock(t, 0, map[string]string{"title": "My Title", "artist": "My Band"})
	id, _ := f.approve(t, approvedFacts("Approved One"), 0)
	f.revert(t, id)
	for _, field := range []string{"title", "artist"} {
		if row := fieldRow(t, f.ctx, f.svc, f.items[0].PID, field); row.Source != model.SourceUser || row.LockSource != model.SourceUser {
			t.Errorf("undone, the %s is %+v, want it typed and locked by a person", field, row)
		}
	}
}

// A song's own recording id that another song took meanwhile comes back in the
// catalog alone, under no lock of a person's: nobody set one.
func TestAnUndoneRecordingIDIsNobodysLock(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "One", album: "Before", tags: map[string]string{"MUSICBRAINZ_TRACKID": ownRecording}}, approvalTrack{title: "Two", album: "Else"})
	id, _ := f.approve(t, approvedFacts("One"), 0)
	if err := f.edit(1, map[string]string{recordingIDField: ownRecording}); err != nil {
		t.Fatal(err)
	}
	f.revert(t, id)
	if got := f.item(t, 0).MBID; got != ownRecording || !lockedFields(t, f.ctx, f.svc, f.items[0].PID)[recordingIDField] {
		t.Fatalf("undone, the recording id is %q, want its own, kept by a lock", got)
	}
	if got := f.heldFields(t, 0); len(got) != 0 {
		t.Errorf("held by a person = %q, want nothing", got)
	}
}

// A label the files gave, locked in the album form without an edit, and a barcode
// locked while it was empty are a person's: the next approval leaves both, and
// fills in what nobody locked. A match that would apply itself waits where the
// release ID is locked so.
func TestALockOnAnAlbumsFieldHoldsAgainstTheNextApproval(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, fields ...string) (tracksFixture, string) {
		t.Helper()
		f := openApprovalTracksWith(t, &fakeReleaseCovers{}, func(c *Config) { c.MatchSource = bestReleases{} },
			approvalTrack{title: "One", album: "Held", tags: map[string]string{"LABEL": "File Label", "MUSICBRAINZ_ALBUMID": priorRelease}})
		album := apiPID(PrefixAlbum, f.items[0].AlbumPID)
		if _, err := f.svc.Editor.SetEntityLocks(f.ctx, "album", album, fields, true); err != nil {
			t.Fatal(err)
		}
		return f, album
	}
	t.Run("approved", func(t *testing.T) {
		t.Parallel()
		f, _ := setup(t, "label", "barcode")
		cand := approvedFacts("One")
		if cand.Label == "" || cand.Barcode == "" || cand.Country == "" {
			t.Fatalf("candidate = %+v, want one that has all three", cand)
		}
		id, _ := f.approve(t, cand, 0)
		info := albumFacts(t, f.ctx, f.svc, f.item(t, 0).AlbumPID)
		if info.Label != "File Label" || info.Barcode != "" || info.Country != cand.Country {
			t.Errorf("approved, the album has label %q, barcode %q, country %q; want the locked two as they were", info.Label, info.Barcode, info.Country)
		}
		f.revert(t, id)
		for _, field := range []string{"label", "barcode"} {
			if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, f.item(t, 0).AlbumPID, field); row == nil || !lockedByPerson(row.Locked, row.LockSource) {
				t.Errorf("undone, the %s's row = %+v, want it locked by a person still", field, row)
			}
		}
	})
	t.Run("applied by itself", func(t *testing.T) {
		t.Parallel()
		f, _ := setup(t, "mbid")
		cand := approvedFacts("One")
		cand.Status = "Official"
		if status, payload := f.autoApply(t, cand, false, 0); status != reviewPending || !strings.Contains(payload.ApplyFailed, "release ID") {
			t.Errorf("entry = %s, saying %q, want it to wait and name the release ID", status, payload.ApplyFailed)
		}
	})
}
