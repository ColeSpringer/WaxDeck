package service

import (
	"slices"
	"testing"

	"github.com/colespringer/waxlabel/tag"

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
// stays on one album with the others, whose fields are written.
func TestAMatchOfATrackHeldWholeRecordsItsRelease(t *testing.T) {
	t.Parallel()
	whole := func(cand reviewCandidateDoc, i int) map[string]string {
		p := cand.Pairings[i]
		return map[string]string{
			"title": p.Title, "artist": cand.Artist, "album": cand.Title, "album_artist": cand.Artist,
			"track_no": zeroableInt(p.Position), "track_total": zeroableInt(p.TrackTotal), "disc_no": zeroableInt(p.Disc),
			"disc_total": zeroableInt(cand.MediaCount), recordingIDField: p.RecordingMBID,
		}
	}
	t.Run("a single", func(t *testing.T) {
		t.Parallel()
		f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
		cand := approvedFacts("One")
		f.typeAndLock(t, 0, whole(cand, 0))
		before := f.whole(t, 0)
		id, _ := f.approve(t, cand, 0)
		if it := f.item(t, 0); it.AlbumMBID != approvedRelease || edition(albumFacts(t, f.ctx, f.svc, it.AlbumPID)) != approvedEdition {
			t.Fatalf("approved: release %q, album %s", it.AlbumMBID, edition(albumFacts(t, f.ctx, f.svc, it.AlbumPID)))
		}
		f.revert(t, id)
		if got := f.whole(t, 0); got != before {
			t.Errorf("undone:\n%s\nwant it as it was:\n%s", got, before)
		}
	})
	// Its album goes by the release id in its files, so a track put right by
	// hand is on it still.
	t.Run("one of two", func(t *testing.T) {
		t.Parallel()
		tags := map[string]string{"MUSICBRAINZ_ALBUMID": priorRelease}
		f := openApprovalTracks(t, &fakeReleaseCovers{},
			approvalTrack{title: "One", album: "Before", tags: tags}, approvalTrack{title: "Two", album: "Before", tags: tags})
		cand := approvedFacts("One", "Two")
		f.typeAndLock(t, 0, whole(cand, 0))
		before := []string{f.whole(t, 0), f.whole(t, 1)}
		album := f.item(t, 1).AlbumPID
		if f.item(t, 0).AlbumPID != album {
			t.Fatal("the tracks are on two albums before the match")
		}
		id, _ := f.approve(t, cand, 0, 1)
		one, two := f.item(t, 0), f.item(t, 1)
		if one.AlbumPID != album || two.AlbumPID != album || one.AlbumMBID != approvedRelease || two.Album != cand.Title {
			t.Errorf("on %s and %s (%q) of release %q, want both on %s of the approved one", one.AlbumPID, two.AlbumPID, two.Album, one.AlbumMBID, album)
		}
		f.revert(t, id)
		for i := range f.items {
			if got := f.whole(t, i); got != before[i] {
				t.Errorf("track %d undone:\n%s\nwant it as it was:\n%s", i, got, before[i])
			}
		}
	})
}
