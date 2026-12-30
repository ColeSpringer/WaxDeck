package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"
)

// facted is release with what MusicBrainz has of the edition.
func (r *joinRig) facted(songs ...string) reviewCandidateDoc {
	c := r.release(songs...)
	c.Barcode, c.Label, c.CatalogNumber, c.Format, c.Country = "602537347377", "The Label", "CAT 1", "CD", "GB"
	return c
}

// edition is another release of the same group, or of another, under a title.
func (r *joinRig) edition(id, group, title string, songs ...string) reviewCandidateDoc {
	c := r.release(songs...)
	c.MBID, c.ReleaseGroupMBID, c.Title = id, group, title
	return c
}

// same fails unless songs' files and an album read as they did.
func (r *joinRig) same(what string, tags map[string]string, album model.PID, whole string) {
	r.t.Helper()
	for _, n := range slices.Sorted(maps.Keys(tags)) {
		if got := r.tags(n); got != tags[n] {
			r.t.Errorf("%s: %s's file says\n%swant\n%s", what, n, got, tags[n])
		}
	}
	if album == "" {
		return
	}
	if got := r.whole(album); got != whole {
		r.t.Errorf("%s: the album reads\n%swant\n%s", what, got, whole)
	}
}

func (r *joinRig) allTags(songs ...string) map[string]string {
	out := map[string]string{}
	for _, n := range songs {
		out[n] = r.tags(n)
	}
	return out
}

// Two downloads approved to one release, and the first, whose album the second
// joined, turns out wrong: undone, it is a single again with nothing of the
// release in its file, and the second stays. Undoing that one too leaves two
// plain downloads.
func TestUndoingTheFirstSongLeavesTheOneThatJoined(t *testing.T) {
	t.Parallel()
	for _, delivery := range []string{"", "Hits"} {
		for _, moved := range []bool{false, true} {
			for _, first := range []string{"One", "Two"} {
				t.Run(fmt.Sprintf("on %q, moved %t, %s undone first", delivery, moved, first), func(t *testing.T) {
					t.Parallel()
					r := newJoinRig(t)
					for _, n := range []string{"One", "Two"} {
						r.put(n+" Channel/Unknown Album", n, delivered(n+" Channel", delivery, n))
					}
					r.scan(false)
					tags, approvals := r.allTags("One", "Two"), map[string]decided{}
					for _, n := range []string{"One", "Two"} {
						approvals[n] = r.approve(r.facted(n), n)
						r.quiet("the approval of "+n, approvals[n].warnings)
					}
					album := r.album("One")
					want := map[string]bool{"One": true, "Two": true}
					r.on("approved", album, want)
					if moved {
						r.move("One", "Two")
						r.on("moved into place", album, want)
					}
					before := r.whole(album)
					second := map[string]string{"One": "Two", "Two": "One"}[first]
					r.quiet("the undo of "+first, r.undo(approvals[first]))
					want[first] = false
					r.on(first+" undone", album, want)
					r.same(first+" undone", map[string]string{first: tags[first]}, album, before)
					r.quiet("the undo of "+second, r.undo(approvals[second]))
					r.scan(true)
					r.same("both undone", tags, "", "")
					for _, n := range []string{"One", "Two"} {
						if it := r.item(n); it.AlbumMBID != "" || it.ReleaseGroupMBID != "" {
							t.Errorf("%s is recorded as %q in group %q", n, it.AlbumMBID, it.ReleaseGroupMBID)
						}
					}
					if delivery != "" && r.album("One") == r.album("Two") {
						t.Error("the two downloads are on one album")
					}
				})
			}
		}
	}
}

// The library's album has a barcode of its files, a label somebody typed and
// locked, and no catalog number. A song approved before to another edition,
// with that one's facts locked on its album, joins: nothing on the album moves,
// and its values go into the song's file.
func TestAJoinedAlbumKeepsItsOwnFactsAndLocks(t *testing.T) {
	t.Parallel()
	eachHeld(t, func(t *testing.T, how heldHow) {
		r := newJoinRig(t)
		album := r.held(how, tagSet{"BARCODE": "075678164125"})
		r.setFacts(model.MergeAlbum, album, tagSet{"label": "My Label"}, true, model.SourceUser)
		r.put("Channel/Two", "Two", delivered("Channel", "", "Two"))
		r.scan(true)
		other := r.facted("Two")
		other.MBID = rematchRelease
		r.approve(other, "Two")
		before, tags := r.whole(album), r.allTags("Two")
		d := r.approve(r.release("Two"), "Two")
		r.quiet("the rematch", d.warnings)
		r.on("joined", album, map[string]bool{"One": true, "Two": true})
		if got := r.whole(album); got != before {
			t.Errorf("joined, the album reads\n%swant\n%s", got, before)
		}
		want := fmt.Sprintf("%s=%s\n%s=%s\n%s=075678164125\n%s=My Label\n", tag.MBReleaseID, approvedRelease, tag.MBReleaseGroupID, approvedGroup, tag.Barcode, tag.Label)
		if got := r.facts("Two"); got != want {
			t.Errorf("the song's file says\n%swant\n%s", got, want)
		}
		r.quiet("the undo", r.undo(d))
		r.on("undone", album, map[string]bool{"One": true, "Two": false})
		r.same("undone", tags, album, before)
		if it := r.item("Two"); it.AlbumMBID != rematchRelease {
			t.Errorf("undone, the song's album is recorded as %q, want the first approval's", it.AlbumMBID)
		}
	})
}

// One song of the library's album is gone from the disk, which keeps the ids
// out of every file that joins it: said once, not once per file.
func TestAnIDTheAlbumCannotTakeIsSaidOnce(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.put("First Channel/Album", "Gone", ripped("Gone"))
	album := r.held(heldHow{place: "elsewhere"})
	r.must(os.Remove(string(r.item("Gone").Path)))
	r.scan(false)
	for _, n := range []string{"Two", "Three"} {
		r.put("Upload", n, delivered("Channel", "Hits", n))
	}
	r.scan(true)
	tags := r.allTags("Two", "Three")
	d := r.approve(r.release("Two", "Three"), "Two", "Three")
	var ids []string
	for _, w := range d.warnings {
		if strings.Contains(w, "MusicBrainz id") || strings.Contains(w, "every member file") {
			ids = append(ids, w)
		}
	}
	if len(ids) != 1 || !strings.HasPrefix(ids[0], "Album: ") || !strings.Contains(ids[0], "Gone.flac is not on disk") {
		t.Errorf("the approval said %q of the ids, want one sentence naming the missing file", ids)
	}
	r.on("approved", album, map[string]bool{"One": true, "Two": true, "Three": true})
	r.undo(d)
	r.on("undone", album, map[string]bool{"One": true, "Two": false, "Three": false})
	r.same("undone", tags, "", "")
}

// The library spells the artist its own way, has the reissue's title and year,
// or states no album artist at all: a song that joins takes those, and the
// album is credited to whom it was through every forced rescan.
func TestAJoiningSongTakesTheAlbumsOwnNames(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"A First/Album", "Z First/Album"} { // read before the song's folder, and after
		for _, stated := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, album artist stated %t", dir[:1], stated), func(t *testing.T) {
				t.Parallel()
				r := newJoinRig(t)
				tags := ripped("One")
				tags["ALBUM"], tags["DATE"] = "Album (Deluxe)", "1975"
				if delete(tags, "ALBUMARTIST"); stated {
					tags["ALBUMARTIST"] = "The Band & Friends"
				}
				r.put(dir, "One", tags)
				r.put("M Channel/Two", "Two", delivered("Channel", "", "Two"))
				r.scan(false)
				album := r.album("One")
				r.identify(model.MergeAlbum, album, approvedRelease, false)
				before, own := r.whole(album), r.allTags("Two")
				cand := r.release("Two")
				cand.Artist, cand.Year = "The Band", 2011
				d := r.approve(cand, "Two")
				r.quiet("the approval", d.warnings)
				r.on("approved", album, map[string]bool{"One": true, "Two": true})
				if got := r.whole(album); got != before {
					t.Errorf("joined, the album reads\n%swant\n%s", got, before)
				}
				if it := r.item("Two"); it.Album != "Album (Deluxe)" || it.Year != 1975 || it.Artist != "The Band" || it.AlbumArtist != cmpAlbumArtist(tags) {
					t.Errorf("the song reads %q by %q of %d, by %q", it.Album, it.AlbumArtist, it.Year, it.Artist)
				}
				r.quiet("the undo", r.undo(d))
				r.on("undone", album, map[string]bool{"One": true, "Two": false})
				r.same("undone", own, album, before)
			})
		}
	}
}

func cmpAlbumArtist(tags tagSet) string {
	if a := tags["ALBUMARTIST"]; a != "" {
		return a
	}
	return tags["ARTIST"]
}

// A song of the album is matched again to the release the album has, to put its
// title right. Undone, its fields go back and the album keeps its release.
func TestUndoingACorrectionKeepsTheReleaseTheAlbumHad(t *testing.T) {
	t.Parallel()
	eachHeld(t, func(t *testing.T, how heldHow) {
		for _, alone := range []bool{false, true} {
			t.Run(fmt.Sprintf("alone on it %t", alone), func(t *testing.T) {
				r := newJoinRig(t)
				name, more := "One", tagSet{"TITLE": "Won"}
				if !alone {
					name, more = "Two", nil
					tags, dir := ripped("Two"), "Band/Album (2001)"
					tags["TITLE"] = "Too"
					if how.place == "elsewhere" {
						dir = "First Channel/Album"
					}
					if how.place == "by id" {
						tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"] = approvedRelease, approvedGroup
					}
					r.put(dir, "Two", tags)
				}
				album := r.held(how, more)
				r.scan(true)
				before, tags := r.whole(album), r.allTags(name)
				d := r.approve(r.release(name), name)
				if it := r.item(name); it.Title != name || it.AlbumPID != album {
					t.Fatalf("the correction left %q on %s", it.Title, it.AlbumPID)
				}
				r.quiet("the undo", r.undo(d))
				r.on("undone", album, map[string]bool{name: true, "One": true})
				r.same("undone", tags, album, before)
			})
		}
	})
}

// A library the server may not write, so the album holds its songs by their
// folders alone: two channels' songs and a second of one folder, one of them
// undone. The others stay, and so on until the last.
func TestUndoingOneSongLeavesTheFoldsOthersRestOn(t *testing.T) {
	t.Parallel()
	for _, undone := range []string{"Two", "Four", "Three"} { // Four is of Two's folder
		t.Run(undone, func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			album := r.held(heldHow{place: "elsewhere"})
			r.put("Second/Uploads", "Two", delivered("Second", "", "Two"))
			r.put("Second/Uploads", "Four", delivered("Second", "", "Four"))
			r.put("Third/Uploads", "Three", delivered("Third", "", "Three"))
			r.scan(true)
			r.must(r.svc.Settings.LibraryReadOnlySet(r.ctx, r.uc, libraryAt(t, r.ctx, r.svc, r.root).PID, true))
			songs, approvals := []string{"Two", "Four", "Three"}, map[string]decided{}
			tags := r.allTags(songs...)
			want := map[string]bool{"One": true}
			for _, n := range songs {
				approvals[n] = r.approve(r.release(n), n)
				want[n] = true
			}
			r.on("approved", album, want)
			rest := slices.DeleteFunc(slices.Clone(songs), func(n string) bool { return n == undone })
			for _, n := range append([]string{undone}, rest...) {
				r.undo(approvals[n])
				want[n] = false
				r.on(n+" undone", album, want)
			}
			r.same("undone", tags, "", "")
			folds, err := r.svc.Reads.allEntityFolds(r.ctx, model.MergeAlbum)
			r.must(err)
			if len(folds) > 0 {
				t.Errorf("folds left that nobody rests on: %+v", folds)
			}
		})
	}
}

// A song whose file has a label and a barcode of its own, beside a single in
// its folder: approved, it takes the release's, and undone it has its own again,
// back with the song it was delivered with, and the single is what it was.
func TestAnUndoneSongGivesUpTheReleasesFacts(t *testing.T) {
	t.Parallel()
	eachHeld(t, func(t *testing.T, how heldHow) {
		for _, own := range []bool{true, false} {
			t.Run(fmt.Sprintf("with its own %t", own), func(t *testing.T) {
				r := newJoinRig(t)
				album := r.held(how)
				r.setFacts(model.MergeAlbum, album, tagSet{"barcode": "602537347377", "label": "The Label", "catalog_number": "CAT 1", "country": "GB"}, true, model.SourceEnrichment)
				for _, n := range []string{"Two", "Three"} {
					tags := delivered("Channel", "Channel Hits", n)
					if own {
						tags["LABEL"], tags["BARCODE"] = "Channel Records", "075678164125"
					}
					r.put("Channel/Hits", n, tags)
				}
				r.put("Channel/Hits", "Twin", tagSet{"TITLE": "Two", "ARTIST": "Band", "ALBUMARTIST": "Band", "ALBUM": "Two - Single"})
				r.scan(true)
				before, twin, tags := r.whole(album), r.whole(r.album("Twin")), r.allTags("Two", "Three", "Twin")
				d := r.approve(r.facted("Two"), "Two")
				r.quiet("the approval", d.warnings)
				r.on("approved", album, map[string]bool{"One": true, "Two": true, "Three": false, "Twin": false})
				if before = strings.Replace(before, `album.media "" tag  locked false`, `album.media "CD" enrichment musicbrainz locked true`, 1); r.whole(album) != before {
					t.Errorf("approved, the album reads\n%swant its medium filled in alone\n%s", r.whole(album), before)
				}
				if got := r.file("Two", tag.CatalogNumber); got != "CAT 1" {
					t.Errorf("approved, the file's catalog number is %q", got)
				}
				r.quiet("the undo", r.undo(d))
				r.on("undone", album, map[string]bool{"One": true, "Two": false, "Three": false, "Twin": false})
				r.same("undone", tags, album, before)
				if r.album("Two") != r.album("Three") {
					t.Error("the undone song is not back with the one it was delivered with")
				}
				if got := r.whole(r.album("Twin")); got != twin {
					t.Errorf("the single beside it reads\n%swant\n%s", got, twin)
				}
			})
		}
	})
}

// An album approved to one edition with a label typed and locked on it, matched
// again to the edition the library has, and undone: its release, its facts,
// their sources and locks are back.
func TestAnUndoneAlbumGetsItsOwnReleaseBack(t *testing.T) {
	t.Parallel()
	eachHeld(t, func(t *testing.T, how heldHow) {
		r := newJoinRig(t)
		album := r.held(how)
		songs := []string{"Two", "Three"}
		for _, n := range songs {
			r.put("Channel/Up", n, delivered("Channel", "Hits", n))
		}
		r.scan(true)
		cand := r.facted(songs...)
		cand.MBID, cand.Barcode = rematchRelease, "075678164125"
		r.approve(cand, songs...)
		r.setFacts(model.MergeAlbum, r.album("Two"), tagSet{"label": "My Label"}, true, model.SourceUser)
		r.scan(true)
		before, tags := r.whole(album), r.allTags(songs...)
		own := func() string { _, facts, _ := strings.Cut(r.whole(r.album("Two")), " album."); return facts }
		was := own()
		d := r.approve(r.release(songs...), songs...)
		r.quiet("the rematch", d.warnings)
		r.on("approved", album, map[string]bool{"One": true, "Two": true, "Three": true})
		r.quiet("the undo", r.undo(d))
		r.on("undone", album, map[string]bool{"One": true, "Two": false, "Three": false})
		r.same("undone", tags, album, before)
		if r.album("Two") != r.album("Three") {
			t.Error("one album came back as two")
		}
		if got := own(); got != was {
			t.Errorf("its album reads\n%swant\n%s", got, was)
		}
	})
}

// A rematch to the edition an album has already still puts its names right, and
// the undo gives the old ones back.
func TestARematchStillCorrectsAnAlbumsTitle(t *testing.T) {
	t.Parallel()
	eachHeld(t, func(t *testing.T, how heldHow) {
		r := newJoinRig(t)
		album := r.held(how)
		before, tags := r.whole(album), r.allTags("One")
		cand := r.release("One")
		cand.Title, cand.Artist = "Album (Corrected)", "The Band"
		d := r.approve(cand, "One")
		r.quiet("the rematch", d.warnings)
		r.on("approved", album, map[string]bool{"One": true})
		if it := r.item("One"); it.Album != "Album (Corrected)" || it.AlbumArtist != "The Band" || it.AlbumMBID != approvedRelease {
			t.Errorf("the album reads %q by %q, recorded as %q", it.Album, it.AlbumArtist, it.AlbumMBID)
		}
		r.quiet("the undo", r.undo(d))
		r.on("undone", album, map[string]bool{"One": true})
		r.same("undone", tags, album, before)
	})
}

// What somebody changed after the approval stays: the song's title, or an album
// they gave it. A rename of the joined album is that album's, and so is one of
// all its songs at once.
func TestUndoKeepsWhatAPersonChangedSince(t *testing.T) {
	t.Parallel()
	eachHeld(t, func(t *testing.T, how heldHow) {
		for _, what := range []string{"title", "album", "album and artist", "another album of its artist", "album renamed", "album in bulk"} {
			t.Run(what, func(t *testing.T) {
				r := newJoinRig(t)
				album := r.held(how)
				r.put("Channel/Two", "Two", delivered("Channel", "Hits", "Two"))
				r.put("Channel/Two", "Else", tagSet{"TITLE": "Else", "ARTIST": "Band", "ALBUMARTIST": "Band", "ALBUM": "Singles"})
				r.scan(true)
				d := r.approve(r.release("Two"), "Two")
				edit := func(fields tagSet, songs ...string) {
					var pids []string
					for _, n := range songs {
						pids = append(pids, itemAPIPID(r.item(n)))
					}
					_, err := r.svc.Editor.BulkEditMetadata(r.ctx, r.uc, pids, BulkEditParams{Fields: fields, WriteBack: true, Force: true})
					r.must(err)
				}
				title, on, by, one := "Band - Two (Video)", "Hits", "Channel", "Album"
				switch what {
				case "title":
					title = "Two (Mine)"
					edit(tagSet{"title": title}, "Two")
				case "album":
					on = "My Mix"
					edit(tagSet{"album": on}, "Two")
				case "album and artist":
					on, by = "My Mix", "Me"
					edit(tagSet{"album": on, "album_artist": by}, "Two")
				case "another album of its artist":
					on, by = "Singles", "Band"
					edit(tagSet{"album": on, "album_artist": by}, "Two")
				case "album renamed":
					if how.place != "by id" {
						r.move("One", "Two")
						r.scan(true)
					}
					one = "Album (Deluxe)"
					_, err := r.svc.Editor.RenameEntity(r.ctx, "album", apiPID(PrefixAlbum, album), tagSet{"album": one}, MetadataEditParams{WriteBack: true, Lock: true})
					r.must(err)
				case "album in bulk":
					one = "Album (Deluxe)"
					edit(tagSet{"album": one}, "One", "Two")
				}
				r.scan(true)
				if what == "album in bulk" && r.album("One") != r.album("Two") {
					on = one // the edit parted them, so it is the song's own by now
				}
				r.undo(d)
				r.scan(true)
				it := r.item("Two")
				if it.Title != title || it.Artist != "Channel" || it.Album != on || it.AlbumArtist != by || it.Year != 0 {
					t.Errorf("the song reads %q by %q on %q by %q of %d, want %q on %q by %q", it.Title, it.Artist, it.Album, it.AlbumArtist, it.Year, title, on, by)
				}
				if (r.album("Two") == r.album("Else")) != (on == "Singles") {
					t.Errorf("the song is on %q with the other song of it = %t", it.Album, r.album("Two") == r.album("Else"))
				}
				if o := r.item("One"); o.Album != one || o.AlbumMBID != approvedRelease || o.AlbumPID == it.AlbumPID {
					t.Errorf("the library's own song is on %q, recorded as %q", o.Album, o.AlbumMBID)
				}
				if got := r.facts("Two"); it.AlbumMBID != "" || got != "" {
					t.Errorf("the undone song is recorded as %q, its file says\n%s", it.AlbumMBID, got)
				}
			})
		}
	})
}

// A file with a country or a barcode the catalog reads and no edit takes: the
// release's still leaves it, and what it could not have back is said.
func TestUndoLeavesOutAFactAnEditRefuses(t *testing.T) {
	t.Parallel()
	for key, c := range map[string]struct{ value, said string }{
		"RELEASECOUNTRY": {"US & Europe", "Two.flac: the country it had before, US & Europe, is not one the library can write, so it has none now"},
		"BARCODE":        {"12345", "Two.flac: the barcode it had before, 12345, is not one the library can write, so it has none now"},
	} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			album := r.held(heldHow{place: "elsewhere"})
			r.setFacts(model.MergeAlbum, album, tagSet{"barcode": "602537347377", "label": "The Label", "country": "GB"}, true, model.SourceEnrichment)
			tags := delivered("Channel", "Hits", "Two")
			tags[key], tags["LABEL"] = c.value, "Own Label"
			r.put("Channel/Two", "Two", tags)
			r.scan(true)
			before := r.whole(album)
			d := r.approve(r.release("Two"), "Two")
			if said := r.undo(d); !slices.Contains(said, c.said) {
				t.Errorf("the undo said %q, want %q", said, c.said)
			}
			r.on("undone", album, map[string]bool{"One": true, "Two": false})
			if got, want := r.facts("Two"), fmt.Sprintf("%s=Own Label\n", tag.Label); got != want {
				t.Errorf("its file says\n%swant\n%s", got, want)
			}
			if got := r.whole(album); got != before {
				t.Errorf("the album reads\n%swant\n%s", got, before)
			}
		})
	}
}

// One song approved to an edition of an album whose rip the library has, and
// another that joins the rip since, whose approval writes the id of the group
// into every file of it where the server lets files be written: undone, neither the first one's file nor its album has
// anything of the group.
func TestAnUndoneSongLeavesTheGroupOfARipBesideIt(t *testing.T) {
	t.Parallel()
	eachHeld(t, func(t *testing.T, how heldHow) {
		for _, delivery := range []string{"", "Channel Hits"} {
			t.Run(fmt.Sprintf("on %q", delivery), func(t *testing.T) {
				// Without a stop, then with one ahead of each write.
				for stop, stopped := 99, true; stopped; stop = (stop + 1) % 100 {
					r := newJoinRig(t)
					rip := r.held(how)
					r.put("Channel/Two", "Two", delivered("Channel", delivery, "Two"))
					r.put("Channel/Three", "Three", delivered("Channel", "", "Three"))
					r.scan(true)
					before, tags := r.whole(rip), r.allTags("Two")
					d := r.approve(r.edition(rematchRelease, approvedGroup, "Album", "Two"), "Two")
					r.scan(true)
					if a, b := r.item("Two"), r.item("One"); a.AlbumPID == b.AlbumPID || how.place != "by id" && a.ReleaseGroupPID != b.ReleaseGroupPID {
						t.Fatal("the song is not on an edition of its own beside the rip")
					}
					r.writesTags()
					r.quiet("the other approval", r.approve(r.release("Three"), "Three").warnings)
					if how.place != "by id" && r.file("Two", tag.MBReleaseGroupID) != approvedGroup {
						t.Fatal("the song's file does not name the group")
					}
					r.stopAfter(stop)
					said, err := r.tryUndo(d)
					r.goOn()
					if stopped = err != nil || stop == 99; err != nil {
						r.scan(true)
						said = r.undo(d)
					}
					r.quiet("the undo", said)
					r.on(fmt.Sprintf("stopped after %d and undone", stop), rip, map[string]bool{"One": true, "Two": false})
					r.same(fmt.Sprintf("stopped after %d and undone", stop), tags, rip, before)
					if a, b := r.item("Two"), r.item("One"); a.ReleaseGroupPID == b.ReleaseGroupPID {
						t.Error("the undone song is in the rip's group")
					}
				}
			})
		}
	})
}

// Two editions of one release group, and one of them matched again, to the
// edition beside it or to a third: undone, it has its own two ids again.
func TestAnUndoneRematchBesideAnotherEditionKeepsItsIDs(t *testing.T) {
	t.Parallel()
	const third = "d1000000-0000-4000-8000-000000000001"
	for _, tagged := range []bool{true, false} {
		for _, to := range []string{approvedRelease, third} {
			for _, title := range []string{"Album", "Album (Deluxe)"} {
				t.Run(fmt.Sprintf("tagged %t, to %.2s, as %s", tagged, to, title), func(t *testing.T) {
					t.Parallel()
					r := newJoinRig(t)
					how := heldHow{place: "elsewhere", byPass: true}
					if tagged {
						how = heldHow{place: "by id"}
					}
					songs := []string{"Two", "Three"}
					for _, n := range songs {
						tags := delivered("Band", title, n)
						if tagged {
							tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"] = rematchRelease, approvedGroup
						}
						r.put("Band/Other", n, tags)
					}
					album := r.held(how)
					if !tagged {
						r.identify(model.MergeAlbum, r.album("Two"), rematchRelease, true)
						if r.item("Two").ReleaseGroupPID != r.item("One").ReleaseGroupPID {
							// The pass gives one group's id to one group.
							_, err := r.svc.lib.Merge(r.ctx, model.MergeReleaseGroup, r.item("One").ReleaseGroupPID, r.item("Two").ReleaseGroupPID)
							r.must(err)
						}
						r.identify(model.MergeReleaseGroup, r.item("One").ReleaseGroupPID, approvedGroup, true)
						r.scan(true)
					}
					before, tags := r.whole(album), r.allTags(songs...)
					d := r.approve(r.edition(to, approvedGroup, "Album", songs...), songs...)
					r.quiet("the rematch", d.warnings)
					joins := to == approvedRelease
					r.on("approved", album, map[string]bool{"One": true, "Two": joins, "Three": joins})
					r.quiet("the undo", r.undo(d))
					r.on("undone", album, map[string]bool{"One": true, "Two": false, "Three": false})
					r.same("undone", tags, album, before)
					for _, n := range songs {
						if it := r.item(n); it.AlbumMBID != rematchRelease || it.ReleaseGroupMBID != approvedGroup {
							t.Errorf("%s is recorded as %q of group %q, want its own", n, it.AlbumMBID, it.ReleaseGroupMBID)
						}
					}
					if r.album("Two") != r.album("Three") {
						t.Error("one album came back as two")
					}
				})
			}
		}
	}
}

// A song uploaded with the tags of one edition the library has, approved to
// another it has as well: it leaves the first, whose other song stays, and the
// undo brings it back there.
func TestASongOfAnotherEditionMovesAndComesBack(t *testing.T) {
	t.Parallel()
	eachHeld(t, func(t *testing.T, how heldHow) {
		for _, tagged := range []bool{true, false} {
			for _, title := range []string{"Album", "Album (Deluxe)"} { // in one group, and in two
				t.Run(fmt.Sprintf("tagged %t, as %s", tagged, title), func(t *testing.T) {
					r := newJoinRig(t)
					album := r.held(how)
					for _, n := range []string{"Four", "Two"} {
						tags := delivered("Band", title, n)
						if tagged {
							tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"] = rematchRelease, approvedGroup
							if title != "Album" {
								tags["MUSICBRAINZ_RELEASEGROUPID"] = rematchGroup
							}
						}
						r.put("Band/Other", n, tags)
					}
					r.scan(true)
					other := r.album("Two")
					if !tagged {
						r.identify(model.MergeAlbum, other, rematchRelease, true)
						r.scan(true)
					}
					if other == album || r.album("Four") != other {
						t.Fatal("the two editions are not two albums")
					}
					before, others, tags := r.whole(album), r.whole(other), r.allTags("Two")
					d := r.approve(r.release("Two"), "Two")
					r.quiet("the approval", d.warnings)
					r.on("approved", album, map[string]bool{"One": true, "Two": true, "Four": false})
					if got := r.whole(other); r.album("Four") != other || got != others {
						t.Errorf("approved, the other edition reads\n%swant\n%s", got, others)
					}
					r.quiet("the undo", r.undo(d))
					r.on("undone", other, map[string]bool{"One": false, "Two": true, "Four": true})
					r.same("undone", tags, album, before)
					if got := r.whole(other); got != others {
						t.Errorf("undone, the other edition reads\n%swant\n%s", got, others)
					}
				})
			}
		}
	})
}

// A download delivered with no album, approved and undone: no forced rescan
// gives its single's album the release.
func TestAnUndoneDownloadWithNoAlbumGivesUpTheReleasesIDs(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	tags := delivered("Channel", "", "Two")
	r.put("Channel", "Two", tags)
	r.scan(false)
	id := r.entry(r.facted("Two"), "Two")
	e, err := r.svc.db.ReviewEntryByID(r.ctx, id)
	r.must(err)
	d, err := r.tryApprove(id)
	r.must(err)
	e, err = r.svc.db.ReviewEntryByID(r.ctx, id)
	r.must(err)
	e.Kind, e.Origin = reviewKindImport, reviewOriginAcquire
	r.must(r.svc.db.UpdateReviewEntry(r.ctx, e))
	r.quiet("the undo", r.undo(d))
	for _, when := range []string{"undone", "read again"} {
		it := r.item("Two")
		if it.Album != "Band - Two (Video) - Single" || it.AlbumMBID != "" || r.facts("Two") != "" {
			t.Errorf("%s, the download is on %q recorded as %q, its file says\n%s", when, it.Album, it.AlbumMBID, r.facts("Two"))
		}
		r.scan(true)
	}
}

// The library's own song is deleted after another joined it: the album is still
// that one's, in the trash or gone, or gone from disk, so the undone song comes
// off it as it would beside it.
func TestUndoBesideADeletedSong(t *testing.T) {
	t.Parallel()
	for _, mode := range []model.DeleteMode{model.DeleteTrash, model.DeletePermanent, "from disk"} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			r.owned("CDs/Band/Album", nil, "One")
			r.put("Channel/Two", "Two", delivered("Channel", "Hits", "Two"))
			r.scan(true)
			r.approve(r.facted("One"), "One")
			tags, album := r.allTags("Two"), r.album("One")
			d := r.approve(r.release("Two"), "Two")
			if mode == "from disk" {
				r.must(os.Remove(string(r.item("One").Path)))
				r.scan(false)
			} else {
				plan, err := r.svc.lib.PlanDeletePIDs(r.ctx, []model.PID{r.pid["One"]}, mode)
				r.must(err)
				_, err = r.svc.lib.ApplyDelete(r.ctx, plan)
				r.must(err)
			}
			r.quiet("the undo", r.undo(d))
			r.scan(true)
			r.same("undone", tags, "", "")
			if it := r.item("Two"); it.AlbumPID == album || it.AlbumMBID != "" {
				t.Errorf("the undone song is on %s, recorded as %q", it.AlbumPID, it.AlbumMBID)
			}
			if facts, err := r.svc.Ingest.entityFacts(r.ctx, model.MergeAlbum, album); err != nil || facts["mbid"].Value != approvedRelease || facts["label"].Value != "The Label" {
				t.Errorf("the deleted song's album holds %+v (%v)", facts, err)
			}
		})
	}
}

// stopAfter has the n-th write of a join or an undo fail, and all after it.
func (r *joinRig) stopAfter(n int) (steps *int) {
	steps = new(int)
	r.svc.Ingest.joinStepHook = func(string) error {
		if *steps++; *steps > n {
			return errors.New("the server stopped")
		}
		return nil
	}
	return steps
}

func (r *joinRig) goOn() { r.svc.Ingest.joinStepHook = nil }

// The server dies ahead of any write of a join or of an undo, everything is read
// again from disk, and the same button is pressed again.
func TestAStoppedUndoGoesOn(t *testing.T) {
	t.Parallel()
	eachHeld(t, func(t *testing.T, how heldHow) {
		for _, old := range []tagSet{delivered("Channel", "", "Two"), delivered("Channel", "Channel Hits", "Two"), delivered("Band", "Album", "Two")} {
			for _, what := range []string{"join", "undo"} {
				t.Run(fmt.Sprintf("%s of one from %q", what, old["ALBUM"]), func(t *testing.T) {
					for stop := 0; ; stop++ {
						r := newJoinRig(t)
						album := r.held(how)
						r.setFacts(model.MergeAlbum, album, tagSet{"label": "The Label", "country": "GB"}, true, model.SourceEnrichment)
						r.put("Channel/Two", "Two", old)
						if old["ALBUM"] == "Album" {
							// Others share it, as a Topic channel's songs do.
							r.put("Channel/Two", "Three", delivered("Band", "Album", "Three"))
						}
						r.scan(true)
						before, tags := r.whole(album), r.allTags("Two")
						id := r.entry(r.release("Two"), "Two")
						if what == "undo" {
							_, err := r.tryApprove(id)
							r.must(err)
						}
						r.stopAfter(stop)
						var err error
						if what == "join" {
							_, err = r.tryApprove(id)
						} else {
							_, err = r.tryUndo(decided{id: id})
						}
						r.goOn()
						if err == nil {
							if stop == 0 {
								t.Fatal("nothing to stop ahead of")
							}
							return
						}
						r.scan(true)
						if what == "join" {
							d, err := r.tryApprove(id)
							r.must(err)
							r.quiet("the approval", d.warnings)
							r.on(fmt.Sprintf("stopped after %d and approved again", stop), album, map[string]bool{"One": true, "Two": true})
							r.same("approved again", nil, album, before)
							if got := r.item("Two").Album; got != "Album" {
								t.Errorf("stopped after %d: approved again, the song is on %q", stop, got)
							}
							if stop%2 == 0 {
								continue
							}
						}
						r.quiet("the undo", r.undo(decided{id: id}))
						r.on(fmt.Sprintf("stopped after %d and undone again", stop), album, map[string]bool{"One": true, "Two": false})
						r.same(fmt.Sprintf("stopped after %d and undone", stop), tags, album, before)
					}
				})
			}
		}
	})
}

// The nightly pass gives the library's album the release's id while a song is
// being approved to it: the approval joins that album after all.
func TestAnAlbumIdentifiedMeanwhileIsJoined(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.put("Band/Album (2001)", "One", ripped("One"))
	r.put("Channel/Two", "Two", delivered("Channel", "", "Two"))
	r.scan(false)
	album := r.album("One")
	edit := r.svc.lib.EditItemsFields
	r.svc.Ingest.editFieldsHook = func(ctx context.Context, edits []model.ItemFieldEdit, opts waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
		r.svc.Ingest.editFieldsHook = nil
		r.identify(model.MergeAlbum, album, approvedRelease, true)
		return edit(ctx, edits, opts)
	}
	d := r.approve(r.release("Two"), "Two")
	r.quiet("the approval", d.warnings)
	r.on("approved", album, map[string]bool{"One": true, "Two": true})
}

// An album two channels' songs joined lies in two folders, and a rename of it
// says what to do first.
func TestRenamingAnAlbumInTwoFoldersSaysToMoveItFirst(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	for _, n := range []string{"One", "Two"} {
		r.put(n+" Channel", n, delivered(n+" Channel", "", n))
	}
	r.scan(false)
	for _, n := range []string{"One", "Two"} {
		r.approve(r.release(n), n)
	}
	album := apiPID(PrefixAlbum, r.album("One"))
	rename := func() error {
		_, err := r.svc.Editor.RenameEntity(r.ctx, "album", album, tagSet{"album": "Album (Deluxe)"}, MetadataEditParams{WriteBack: true, Lock: true})
		return err
	}
	want := "the songs of this album are in different folders, so a rename would split it. Move them into place first, then rename it"
	if err := rename(); KindOf(err) != KindConflict || err.Error() != want {
		t.Errorf("the rename answered %v, want %q", err, want)
	}
	r.move("One", "Two")
	r.must(rename())
	for _, n := range []string{"One", "Two"} {
		if it := r.item(n); it.Album != "Album (Deluxe)" {
			t.Errorf("%s is on %q", n, it.Album)
		}
	}
}

// Two songs approved to a release, and one of them given another album by hand
// since: undone, its file names nothing of the release, whether the album it was
// given has other songs or not, and it is on that album still.
func TestASongGivenAnotherAlbumByHandKeepsNoneOfTheReleasesIDs(t *testing.T) {
	t.Parallel()
	for _, shared := range []bool{false, true} {
		for _, lock := range []bool{false, true} {
			t.Run(fmt.Sprintf("the album has others %t, locked %t", shared, lock), func(t *testing.T) {
				t.Parallel()
				r := newJoinRig(t)
				for _, n := range []string{"One", "Two"} {
					r.put("Channel/Up", n, delivered("Channel", "Hits", n))
				}
				r.put("Channel/Up", "Mix", tagSet{"TITLE": "Mix", "ARTIST": "Me", "ALBUMARTIST": "Me", "ALBUM": "My Mix"})
				r.scan(false)
				tags := r.allTags("One", "Mix")
				d := r.approve(r.facted("One", "Two"), "One", "Two")
				by := map[bool]string{true: "Me", false: "Somebody"}[shared]
				_, err := r.svc.Editor.EditItemMetadata(r.ctx, r.uc, itemAPIPID(r.item("Two")), tagSet{"album": "My Mix", "album_artist": by}, MetadataEditParams{WriteBack: true, Lock: lock})
				r.must(err)
				if got := r.album("Two") == r.album("Mix"); got != shared {
					t.Fatalf("the song is on the other album = %t", got)
				}
				r.stopAfter(3)
				if _, err := r.tryUndo(d); err == nil {
					t.Error("the undo did not stop where it was to")
				}
				r.goOn()
				r.quiet("the undo", r.undo(d))
				for _, when := range []string{"undone", "read again"} {
					if got := r.facts("Two"); got != "" {
						t.Errorf("%s, its file says\n%s", when, got)
					}
					it := r.item("Two")
					if it.Album != "My Mix" || it.AlbumArtist != by || it.Title != "Band - Two (Video)" || it.AlbumMBID != "" || (it.AlbumPID == r.album("Mix")) != shared {
						t.Errorf("%s, the song reads %q on %q by %q, recorded as %q", when, it.Title, it.Album, it.AlbumArtist, it.AlbumMBID)
					}
					rows, err := r.svc.Ingest.itemRowsOf(r.ctx, it.PID)
					r.must(err)
					if !rows.typed("album") || rows.held["album"] != lock {
						t.Errorf("%s, the album is somebody's = %t and locked by them = %t", when, rows.typed("album"), rows.held["album"])
					}
					r.same(when, tags, "", "")
					r.scan(true)
				}
			})
		}
	}
}

// An album one of whose files names its label and the other none, approved as a
// whole and undone: each file says what it did, and the album is the one it was.
func TestAnUndoneAlbumGivesEachFileItsOwnWordsBack(t *testing.T) {
	t.Parallel()
	for i := range 4 {
		joins, tagged := i%2 == 1, i > 1
		t.Run(fmt.Sprintf("onto the library's own album %t, tagged as another edition %t", joins, tagged), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			if joins {
				r.held(heldHow{place: "elsewhere"})
			}
			for _, n := range []string{"Two", "Three", "Four"} {
				tags := delivered("Channel", "Hits", n)
				if n == "Three" {
					tags["LABEL"], tags["BARCODE"] = "X", "075678164125"
				}
				if tagged {
					tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"] = rematchRelease, rematchGroup
				}
				r.put("Channel/Up", n, tags)
			}
			r.scan(true)
			songs := []string{"Two", "Three", "Four"}
			album, tags := r.album("Two"), r.allTags(songs...)
			before := r.whole(album)
			d := r.approve(r.facted(songs...), songs...)
			r.quiet("the approval", d.warnings)
			r.quiet("the undo", r.undo(d))
			r.same("undone", tags, "", "")
			r.scan(true)
			r.same("read again", tags, "", "")
			for _, n := range songs {
				if r.album(n) != r.album("Two") {
					t.Error("one album came back as several")
				}
			}
			if joins {
				return
			}
			if got := r.whole(r.album("Two")); got != before {
				t.Errorf("the album reads\n%swant\n%s", got, before)
			}
		})
	}
}

// One song of an album approved to a wrong release, and its old album and artist
// typed back instead of an undo: the album has nothing of that release, in the
// catalog or in a file, and the entry can still be taken back.
func TestASongTypedBackOntoItsOldAlbumLeavesTheReleaseBehind(t *testing.T) {
	t.Parallel()
	for _, bulk := range []bool{false, true} {
		t.Run(fmt.Sprintf("in bulk %t", bulk), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			songs := []string{"One", "Two", "Three"}
			for _, n := range songs {
				r.put("Channel/Up", n, delivered("Channel", "Hits", n))
			}
			r.scan(false)
			album, tags := r.album("Two"), r.allTags(songs...)
			before := r.whole(album)
			d := r.approve(r.facted("One"), "One")
			typed := tagSet{"album": "Hits", "album_artist": "Channel", "artist": "Channel", "year": ""}
			if bulk {
				_, err := r.svc.Editor.BulkEditMetadata(r.ctx, r.uc, []string{itemAPIPID(r.item("One"))}, BulkEditParams{Fields: typed, WriteBack: true})
				r.must(err)
			} else {
				_, err := r.svc.Editor.EditItemMetadata(r.ctx, r.uc, itemAPIPID(r.item("One")), typed, MetadataEditParams{WriteBack: true, Lock: true})
				r.must(err)
			}
			r.on("typed back", album, map[string]bool{"One": true, "Two": true, "Three": true})
			if got := r.whole(album); got != before {
				t.Errorf("typed back, the album reads\n%swant\n%s", got, before)
			}
			for _, n := range songs {
				if got := r.facts(n); got != "" {
					t.Errorf("%s's file says\n%s", n, got)
				}
			}
			r.quiet("the undo", r.undo(d))
			r.on("undone", album, map[string]bool{"One": true, "Two": true, "Three": true})
			r.same("undone", tags, album, before)
		})
	}
}

// A bulk edit that passes over a song somebody locked leaves the song's album,
// and so the album its release.
func TestABulkEditLeavesASkippedSongsAlbumItsRelease(t *testing.T) {
	t.Parallel()
	for _, locked := range [][]string{{"Two"}, {"One", "Two"}} {
		t.Run(strings.Join(locked, " and "), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			for _, n := range []string{"One", "Two", "Three"} {
				r.put("Channel/Up", n, delivered("Channel", "Hits", n))
			}
			r.scan(false)
			hits := r.album("Three")
			r.approve(r.facted("One", "Two"), "One", "Two")
			for _, n := range locked {
				_, err := r.svc.Editor.SetItemLocks(r.ctx, r.uc, itemAPIPID(r.item(n)), []string{"album_artist"}, true)
				r.must(err)
			}
			album, facts := r.album("Two"), r.facts("Two")
			whole := r.whole(album)
			out, err := r.svc.Editor.BulkEditMetadata(r.ctx, r.uc, []string{itemAPIPID(r.item("One")), itemAPIPID(r.item("Two"))},
				BulkEditParams{Fields: tagSet{"album": "Hits", "album_artist": "Channel"}, WriteBack: true, SkipLocked: true})
			r.must(err)
			if len(out.Skipped) != len(locked) {
				t.Fatalf("the edit passed over %v, want %v", out.Skipped, locked)
			}
			if moved := r.album("One") == hits; moved != (len(locked) == 1) {
				t.Errorf("the first song is on the album typed = %t", moved)
			}
			if got := r.whole(album); r.album("Two") != album || got != whole || r.facts("Two") != facts {
				t.Errorf("the album reads\n%swant\n%sthe song's file says\n%swant\n%s", got, whole, r.facts("Two"), facts)
			}
		})
	}
}

// endingContext ends once over answers yes, as a request does whose client went.
type endingContext struct {
	context.Context
	end  context.CancelFunc
	over func() bool
}

func (c endingContext) Done() <-chan struct{} {
	if c.over() {
		c.end()
	}
	return c.Context.Done()
}

func (c endingContext) Err() error {
	c.Done()
	return c.Context.Err()
}

// A request that ends once the release is off the album, with the song not
// renamed yet, leaves the album its release.
func TestAnEditCutShortLeavesTheAlbumItsRelease(t *testing.T) {
	t.Parallel()
	for _, bulk := range []bool{false, true} {
		t.Run(fmt.Sprintf("in bulk %t", bulk), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			for _, n := range []string{"One", "Two"} {
				r.put("Channel/Up", n, delivered("Channel", "Hits", n))
			}
			r.scan(false)
			r.approve(r.facted("One"), "One")
			it, facts := r.item("One"), r.facts("One")
			whole := r.whole(it.AlbumPID)
			inner, end := context.WithCancel(r.ctx)
			defer end()
			ctx := endingContext{inner, end, func() bool { return len(fileTags(t, string(it.Path), tag.MBReleaseID)) == 0 }}
			typed := tagSet{"album": "Hits", "album_artist": "Channel"}
			var err error
			if bulk {
				_, err = r.svc.Editor.BulkEditMetadata(ctx, r.uc, []string{itemAPIPID(it)}, BulkEditParams{Fields: typed, WriteBack: true})
			} else {
				_, err = r.svc.Editor.EditItemMetadata(ctx, r.uc, itemAPIPID(it), typed, MetadataEditParams{WriteBack: true, Lock: true})
			}
			if err == nil {
				t.Fatal("the edit went through a request that had ended")
			}
			if got := r.whole(it.AlbumPID); r.album("One") != it.AlbumPID || got != whole || r.facts("One") != facts {
				t.Errorf("the album reads\n%swant\n%sthe song's file says\n%swant\n%s", got, whole, r.facts("One"), facts)
			}
		})
	}
}

// A new name typed on an approved album is a rename of it: the release stays,
// and so it does where an edit is refused.
func TestATypedNameLeavesAnApprovedAlbumItsRelease(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.put("Channel/Up", "One", delivered("Channel", "", "One"))
	r.put("Elsewhere", "Two", delivered("Band", "Album (Deluxe)", "Two"))
	r.put("Channel/Up", "Three", delivered("Band", "Album (Bonus)", "Three"))
	r.scan(false)
	r.approve(r.facted("One"), "One")
	edit := func(album string, p MetadataEditParams) error {
		_, err := r.svc.Editor.EditItemMetadata(r.ctx, r.uc, itemAPIPID(r.item("One")), tagSet{"album": album}, p)
		return err
	}
	facts := r.facts("One")
	// The name another folder's album has, and one of its own.
	for _, name := range []string{"Album (Deluxe)", "My Mix"} {
		r.must(edit(name, MetadataEditParams{WriteBack: true, Lock: true, Force: true}))
		if it := r.item("One"); it.Album != name || it.AlbumMBID != approvedRelease || r.facts("One") != facts {
			t.Errorf("on %q the album is recorded as %q, its file says\n%s", it.Album, it.AlbumMBID, r.facts("One"))
		}
	}
	whole := r.whole(r.album("One"))
	if err := edit("Album (Bonus)", MetadataEditParams{WriteBack: true}); KindOf(err) != KindLocked {
		t.Fatalf("an edit over a locked name: %v", err)
	}
	if got := r.whole(r.album("One")); got != whole || r.facts("One") != facts {
		t.Errorf("after a refused edit the album reads\n%swant\n%sits file says\n%s", got, whole, r.facts("One"))
	}
}

// The album a song joined had a cover somebody set, or none, and so had its own.
// Each album keeps its own cover, and the undo gives the song's back.
func TestAJoinLeavesEachAlbumItsCover(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("the library's has one %t", held), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			album := r.held(heldHow{place: "elsewhere"})
			r.put("Channel/Two", "Two", delivered("Channel", "Hits", "Two"))
			r.scan(true)
			set := func(album model.PID, shade uint8) {
				_, err := r.svc.Editor.SetEntityArtwork(r.ctx, r.uc, "album", apiPID(PrefixAlbum, album), "front", coverImage(t, 700, 700, shade, true), false)
				r.must(err)
			}
			if held {
				set(album, 40)
			}
			set(r.album("Two"), 200)
			front := func(album model.PID) reviewCoverDoc {
				f, err := r.svc.Ingest.albumFront(r.ctx, album)
				r.must(err)
				return f
			}
			theirs, own := front(album), front(r.album("Two"))
			if !own.Had || theirs.Had != held {
				t.Fatal("the covers did not take")
			}
			d := r.approve(r.release("Two"), "Two")
			r.on("approved", album, map[string]bool{"One": true, "Two": true})
			if got := front(album); got != theirs {
				t.Errorf("joined, the album's cover is %+v, want %+v", got, theirs)
			}
			if !held {
				r.inSync("joined", "One")
			}
			r.quiet("the undo", r.undo(d))
			r.on("undone", album, map[string]bool{"One": true, "Two": false})
			if got := front(album); got != theirs {
				t.Errorf("undone, the album's cover is %+v, want %+v", got, theirs)
			}
			if got := front(r.album("Two")); got != own {
				t.Errorf("undone, the song's own album has the cover %+v, want %+v", got, own)
			}
		})
	}
}

// An album pinned to Home that joins another keeps its place there.
func TestAJoinTakesHomePinsAlong(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	album := r.held(heldHow{place: "elsewhere"})
	r.put("Channel/Two", "Two", delivered("Channel", "Hits", "Two"))
	r.scan(true)
	_, err := r.svc.Identity.PutPrefs(r.ctx, r.uc, Prefs{Pinned: []string{apiPID(PrefixAlbum, r.album("Two"))}})
	r.must(err)
	r.approve(r.release("Two"), "Two")
	prefs, err := r.svc.Identity.Prefs(r.ctx, r.uc)
	r.must(err)
	if want := []string{apiPID(PrefixAlbum, album)}; !slices.Equal(prefs.Pinned, want) {
		t.Errorf("pinned %v, want %v", prefs.Pinned, want)
	}
}

// The library's album has the song already, but not in what the uploader may
// see: the administrator who decides is told, and the entry says nothing of it.
func TestAnAlbumTheUploaderMayNotSeeIsNotNamed(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	tags := ripped("One")
	tags["MOOD"] = "Dark"
	r.put("First Channel/Album", "One", tags)
	r.put("Channel/Two", "Again", delivered("Channel", "Hits", "One"))
	r.scan(false)
	r.identify(model.MergeAlbum, r.album("One"), approvedRelease, false)
	perms := DefaultPermissions()
	perms.TagDeny = []TagRule{{Key: "MOOD", Value: "dark"}}
	acct, err := r.svc.Identity.CreateAccount(r.ctx, AccountCreate{Username: "sam", Password: "correct-horse", Permissions: &perms})
	r.must(err)
	sam, err := r.svc.Grants.UserCtxFor(r.ctx, acct.User)
	r.must(err)
	e, err := r.svc.db.ReviewEntryByID(r.ctx, r.entry(r.release("One"), "Again"))
	r.must(err)
	sentInBy(t, r.ctx, r.svc, &e, sam)
	d, err := r.tryApprove(e.ID)
	r.must(err)
	said := func(warnings []string) bool {
		return slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, "album of this release") })
	}
	if !said(d.warnings) {
		t.Errorf("the administrator was answered %q, want the song the album has named", d.warnings)
	}
	if kept := detailOf(t, r.ctx, r.svc, sam, e.ID).Warnings; said(kept) {
		t.Errorf("the entry says %q to its uploader", kept)
	}
}

// The server stops once a song is on the album and before its file has the
// album's values, and a rescan gives the album, which names no label, the one of
// the song's file. The next try leaves the album without one.
func TestAStoppedJoinLeavesTheAlbumNoLabelOfTheSongs(t *testing.T) {
	t.Parallel()
	filled := false
	for stop := 0; ; stop++ {
		r := newJoinRig(t)
		album := r.held(heldHow{place: "elsewhere"})
		tags := delivered("Channel", "", "Two")
		tags["LABEL"] = "Channel Records"
		r.put("Channel/Two", "Two", tags)
		r.scan(true)
		before := r.whole(album)
		id := r.entry(r.release("Two"), "Two")
		r.stopAfter(stop)
		_, err := r.tryApprove(id)
		r.goOn()
		if err == nil {
			break
		}
		r.scan(true)
		filled = filled || strings.Contains(r.whole(album), "Channel Records")
		d, err := r.tryApprove(id)
		r.must(err)
		r.quiet("the approval", d.warnings)
		r.on("approved again", album, map[string]bool{"One": true, "Two": true})
		if got := r.whole(album); got != before {
			t.Errorf("stopped after %d and approved again, the album reads\n%swant\n%s", stop, got, before)
		}
	}
	if !filled {
		t.Error("no stop left the song's label on the album")
	}
}
