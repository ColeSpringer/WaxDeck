package service

import (
	"fmt"
	"slices"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"
)

// passFinds gives the album of song i the release id, as by matches it, and what the
// nightly pass finds by that, as it leaves them: unlocked, and owed by no file.
func (f tracksFixture) passFinds(t *testing.T, i int, by string, facts model.ReleaseFacts) {
	t.Helper()
	album := f.item(t, i).AlbumPID
	for _, e := range unowedEdits(map[string]entityFact{"mbid": {Value: facts.MBID, Source: model.SourceEnrichment, Provider: by}}) {
		if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, album, e.fields, e.opts); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.svc.lib.ApplyAlbumFacts(f.ctx, album, facts); err != nil {
		t.Fatal(err)
	}
}

// Two songs whose files name two labels, on one album or each on its own, approved
// together and taken back: each file has its own again with nothing in the catalog
// over them, so the album follows the next retag.
func TestARetagAfterAnUndoReachesTheAlbum(t *testing.T) {
	t.Parallel()
	for _, albums := range [][]string{{"Before", "Before"}, {"One", "Two"}, {"The Release", "Two"}} {
		t.Run(fmt.Sprint(albums), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{},
				approvalTrack{title: "One", album: albums[0], tags: map[string]string{"LABEL": "First Label", "BARCODE": fileBarcode}},
				approvalTrack{title: "Two", album: albums[1], tags: map[string]string{"LABEL": "Second Label", "BARCODE": fileBarcode}})
			before := []string{f.carried(t, 0), f.carried(t, 1)}
			id, _ := f.approve(t, approvedFacts("One", "Two"), 0, 1)
			f.revert(t, id)
			for i := range f.items {
				if got := f.carried(t, i); got != before[i] {
					t.Errorf("undone, song %d's file:\n%s\nwant:\n%s", i, got, before[i])
				}
				it := f.item(t, i)
				if drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, it); err != nil || drift.any() {
					t.Errorf("undone, song %d's file owes %v (%v)", i, drift.owed, err)
				}
				for _, field := range []string{"label", "barcode", "catalog_number", "country"} {
					if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, it.AlbumPID, field); row != nil && row.Value != "" {
						t.Errorf("undone, the %s of song %d's album is %+v, want it left to the files", field, i, row)
					}
				}
			}
			f.retag(t, map[tag.Key]string{tag.Label: "Third Label", tag.Barcode: "4006381333931"})
			for i := range f.items {
				if got, want := edition(albumFacts(t, f.ctx, f.svc, f.item(t, i).AlbumPID)), "4006381333931 | Third Label |  |  | "; got != want {
					t.Errorf("retagged, song %d's album = %s, want %s", i, got, want)
				}
			}
		})
	}
}

// What the nightly pass had found of an album's release goes with that at an
// approval of another and is there again after its undo, found still: no file
// owes it, and it goes once the release does.
func TestAnUndoGivesBackWhatTheNightlyPassFound(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ title, by string }{
		{"Before", reviewMatchProvider}, {"The Release", reviewMatchProvider}, {"The Release", model.EnrichProviderMBEdition},
	} {
		t.Run(fmt.Sprintf("approved as %s, known by %s", c.title, c.by), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before", tags: map[string]string{"CATALOGNUMBER": "OWN 1"}})
			f.passFinds(t, 0, c.by, model.ReleaseFacts{MBID: priorRelease, Labels: []string{"Found Label", "Another"}, Country: "GB", Media: "CD"})
			file := f.carried(t, 0)
			cand := approvedFacts("One")
			cand.Title = c.title
			id, _ := f.approve(t, cand, 0)
			if got := edition(albumFacts(t, f.ctx, f.svc, f.item(t, 0).AlbumPID)); got != approvedCD {
				t.Errorf("approved, the album = %s, want %s", got, approvedCD)
			}
			f.revert(t, id)
			one := f.item(t, 0)
			if got, want := edition(albumFacts(t, f.ctx, f.svc, one.AlbumPID)), " | Found Label; Another | OWN 1 | CD | GB"; got != want || one.AlbumMBID != priorRelease {
				t.Errorf("undone, the album = %s of %q, want %s of its own release", got, one.AlbumMBID, want)
			}
			for _, field := range []string{"mbid", "label", "country", "media"} {
				if row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, one.AlbumPID, field); row == nil || row.Provider != c.by || row.Locked {
					t.Errorf("undone, the album's %s = %+v, want it found by %s", field, row, c.by)
				}
			}
			if got := f.carried(t, 0); got != file {
				t.Errorf("undone, the file:\n%s\nwant:\n%s", got, file)
			}
			if drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, one); err != nil || drift.any() {
				t.Errorf("undone, the file owes %v (%v)", drift.owed, err)
			}
			if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, one.AlbumPID, map[string]string{"mbid": ""}, waxbin.EntityEditOptions{}); err != nil {
				t.Fatal(err)
			}
			if got, want := edition(albumFacts(t, f.ctx, f.svc, one.AlbumPID)), " |  | OWN 1 |  | "; got != want {
				t.Errorf("without its release, the album = %s, want %s", got, want)
			}
		})
	}
}

// An album whose release and label the nightly pass knew already, approved to
// that: the label is the approval's, locked and in the file. Undone, the pass's
// again and out of it.
func TestAnApprovalWritesWhatTheNightlyPassHadFound(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "The Release"})
	f.passFinds(t, 0, reviewMatchProvider, model.ReleaseFacts{MBID: approvedRelease, Labels: []string{"Tidal Works", "Breakwater"}})
	label := func(when, file string, locked bool) {
		t.Helper()
		if got := fileTags(t, f.paths[0], tag.Label); fmt.Sprint(got) != file {
			t.Errorf("%s: the file's labels = %q, want %s", when, got, file)
		}
		row := curationOf(t, f.ctx, f.svc, model.MergeAlbum, f.item(t, 0).AlbumPID, "label")
		if row == nil || row.Locked != locked || row.Provider != reviewMatchProvider || row.Value != "Tidal Works; Breakwater" {
			t.Errorf("%s: the label = %+v, want MusicBrainz's, locked %t", when, row, locked)
		}
	}
	id, _ := f.approve(t, approvedFacts("One"), 0)
	label("approved", "[Tidal Works Breakwater]", true)
	f.revert(t, id)
	label("undone", "[]", false)
}

// An album and its group whose ids the nightly pass knew already, matched or only
// guessed, approved to that release: the ids are the approval's, locked and in the
// files, for a catalog built anew from those. Undone, the pass's again and out of them.
func TestAnApprovalWritesTheIDsTheNightlyPassHadFound(t *testing.T) {
	t.Parallel()
	for _, by := range []string{reviewMatchProvider, model.EnrichProviderMBEdition} {
		for _, title := range []string{"The Release", "Before"} {
			t.Run(by+" "+title, func(t *testing.T) {
				t.Parallel()
				f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: title}, approvalTrack{title: "Two", album: title})
				f.passFinds(t, 0, by, model.ReleaseFacts{MBID: approvedRelease, Labels: []string{"Found"}})
				for _, e := range unowedEdits(map[string]entityFact{"mbid": {Value: approvedGroup, Source: model.SourceEnrichment, Provider: reviewMatchProvider}}) {
					if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeReleaseGroup, f.item(t, 0).ReleaseGroupPID, e.fields, e.opts); err != nil {
						t.Fatal(err)
					}
				}
				before, state, was := []string{f.carried(t, 0), f.carried(t, 1)}, f.releaseState(t, 0), f.item(t, 0)
				id, _ := f.approve(t, approvedFacts("One", "Two"), 0, 1)
				it := f.item(t, 0)
				for _, e := range []struct {
					et   model.MergeEntity
					pid  model.PID
					key  tag.Key
					want string
				}{{model.MergeAlbum, it.AlbumPID, tag.MBReleaseID, approvedRelease}, {model.MergeReleaseGroup, it.ReleaseGroupPID, tag.MBReleaseGroupID, approvedGroup}} {
					if row := curationOf(t, f.ctx, f.svc, e.et, e.pid, "mbid"); row == nil || !row.Locked || row.Provider != reviewMatchProvider {
						t.Errorf("approved, the %s's id = %+v, want the approval's, locked", e.et, row)
					}
					for i := range f.paths {
						if got := fileTags(t, f.paths[i], e.key); !slices.Equal(got, []string{e.want}) {
							t.Errorf("approved, file %d names %s %q, want %s", i, e.key, got, e.want)
						}
					}
				}
				f.revert(t, id)
				for i := range before {
					if got := f.carried(t, i); got != before[i] {
						t.Errorf("undone, file %d:\n%s\nwant:\n%s", i, got, before[i])
					}
				}
				if got := f.releaseState(t, 0); got != state {
					t.Errorf("undone:\n%s\nwant:\n%s", got, state)
				}
				if it := f.item(t, 0); it.AlbumPID != was.AlbumPID || it.ReleaseGroupPID != was.ReleaseGroupPID {
					t.Error("undone, the album or its group is another")
				}
			})
		}
	}
}

// A wrong approval put right by one of a release that is silent on a barcode
// leaves the album without one and free: a later pass can give it one.
func TestARematchLeavesASilentFieldFree(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
	f.approve(t, approvedFacts("One"), 0)
	f.approve(t, candidateOver(rematchRelease, rematchGroup, "One"), 0)
	album := f.item(t, 0).AlbumPID
	if got := edition(albumFacts(t, f.ctx, f.svc, album)); got != " |  |  |  | " {
		t.Errorf("the album = %s, want nothing of the wrong release", got)
	}
	rep, err := f.svc.lib.ApplyAlbumFacts(f.ctx, album, model.ReleaseFacts{MBID: rematchRelease, Barcode: fileBarcode})
	if err != nil || !slices.Equal(rep.Filled, []string{"barcode"}) {
		t.Errorf("a pass filled %v (%v), want the barcode", rep.Filled, err)
	}
}

// The medium an album that other songs share takes of a release is the one format all
// of its discs have.
func TestASharedAlbumsMediumIsThatOfEveryDisc(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		format string
		discs  int
		want   string
	}{
		{"CD", 1, "CD"}, {"2xCD", 2, "CD"}, {"CD + DVD-Video", 2, ""}, {"2xCD + DVD-Video", 3, ""}, {"CD", 2, ""}, {"", 1, ""}, {"12xDigital Media", 12, "Digital Media"},
	} {
		if got := sharedFacts(&reviewCandidateDoc{Format: c.format, MediaCount: c.discs}).Media; got != c.want {
			t.Errorf("%q of %d discs = %q, want %q", c.format, c.discs, got, c.want)
		}
	}
}
