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
	c.Barcode, c.Label, c.CatalogNumber, c.Country = "602537347377", "The Label", "CAT 1", "GB"
	for i := range c.Pairings {
		c.Pairings[i].Medium = "CD"
	}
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

// Two downloads approved to one release, one by one, and one of them turns out
// wrong: it is undone, taken off its release from the item's menu, or given another
// album by hand. The other keeps the release, in the catalog and in its file, and the
// album what it had, though the first is the one that began it. Undone, the wrong one,
// whichever it is, is the download it was, and with the other undone too both are.
func TestUndoingTheFirstSongLeavesTheOneThatJoined(t *testing.T) {
	t.Parallel()
	for i := range 32 {
		delivery, apart, written := []string{"", "Hits"}[i%2], i/2%2 == 1, i/4%2 == 1
		first, how := []string{"One", "One", "One", "Two"}[i/8], []string{"undone", "detached", "retitled", "undone"}[i/8]
		t.Run(fmt.Sprintf("%s %s, on %q, in folders of their own %t, written %t", first, how, delivery, apart, written), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			for _, n := range []string{"One", "Two"} {
				dir := "Channel/Unknown Album"
				if apart {
					dir = n + " " + dir
				}
				r.put(dir, n, delivered("Channel", delivery, n))
			}
			r.scan(false)
			if !written {
				r.must(r.svc.Settings.LibraryReadOnlySet(r.ctx, r.uc, libraryAt(t, r.ctx, r.svc, r.root).PID, true))
			}
			tags, began, approvals := r.allTags("One", "Two"), r.album("One") == r.album("Two"), map[string]decided{}
			for _, n := range []string{"One", "Two"} {
				approvals[n] = r.approve(r.facted(n), n)
			}
			album, want := r.album("One"), map[string]bool{"One": true, "Two": true}
			r.on("approved", album, want)
			before, second := r.whole(album), map[string]string{"One": "Two", "Two": "One"}[first]
			facts := r.facts(second)
			switch how {
			case "undone":
				r.undo(approvals[first])
			case "detached":
				_, err := r.svc.Editor.DetachItem(r.ctx, r.uc, itemAPIPID(r.item(first)), written)
				r.must(err)
			case "retitled":
				_, err := r.svc.Editor.EditItemMetadata(r.ctx, r.uc, itemAPIPID(r.item(first)), tagSet{"album": "Mine"}, MetadataEditParams{WriteBack: written, Lock: true, Force: true})
				r.must(err)
			}
			want[first] = false
			for _, when := range []string{how, how + ", read again"} {
				r.on(when, album, want)
				if got := r.whole(album); got != before {
					t.Errorf("%s, the album reads\n%swant\n%s", when, got, before)
				}
				if got := r.facts(second); got != facts || written != strings.Contains(got, approvedRelease) {
					t.Errorf("%s, the other's file says\n%swant\n%s", when, got, facts)
				}
				if it := r.item(first); it.AlbumMBID != "" || r.file(first, tag.MBReleaseID) != "" {
					t.Errorf("%s, it is on %q recorded as %q, its file says\n%s", when, it.Album, it.AlbumMBID, r.facts(first))
				}
			}
			if how != "undone" {
				return
			}
			r.same("undone", map[string]string{first: tags[first]}, "", "")
			r.undo(approvals[second])
			r.scan(true)
			r.same("both undone", tags, "", "")
			for _, n := range []string{"One", "Two"} {
				if it := r.item(n); it.AlbumMBID != "" || it.ReleaseGroupMBID != "" {
					t.Errorf("%s is recorded as %q in group %q", n, it.AlbumMBID, it.ReleaseGroupMBID)
				}
			}
			if delivery != "" && (r.album("One") == r.album("Two")) != began {
				t.Errorf("the two downloads are on one album = %t, want %t", !began, began)
			}
		})
	}
}

// The library's album has a barcode of its files, a label somebody typed and
// locked, and no catalog number. A song approved before to another edition,
// with that one's facts locked on its album, joins: nothing on the album moves,
// and the ids go into the song's file with what somebody gave the album, not what its
// files say.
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
		want := fmt.Sprintf("%s=%s\n%s=%s\n%s=My Label\n", tag.MBReleaseID, approvedRelease, tag.MBReleaseGroupID, approvedGroup, tag.Label)
		if got := r.facts("Two"); got != want {
			t.Errorf("the song's file says\n%swant\n%s", got, want)
		}
		r.quiet("the undo", r.undo(d))
		r.on("undone", album, map[string]bool{"One": true, "Two": false})
		// Its own release is of the same group, whose id its file can keep.
		group := fmt.Sprintf("%s=%s\n", tag.MBReleaseGroupID, approvedGroup)
		if got, want := strings.ReplaceAll(r.tags("Two"), group, ""), strings.ReplaceAll(tags["Two"], group, ""); got != want {
			t.Errorf("undone, the song's file says\n%swant\n%s", got, want)
		}
		r.same("undone", nil, album, before)
		if it := r.item("Two"); it.AlbumMBID != rematchRelease {
			t.Errorf("undone, the song's album is recorded as %q, want the first approval's", it.AlbumMBID)
		}
	})
}

// One song of the library's album is gone from the disk: the songs that join it have
// the ids in their files all the same, with nothing to say of it.
func TestAMissingFileOfTheAlbumKeepsNoIDsOut(t *testing.T) {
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
	r.quiet("the approval", d.warnings)
	r.on("approved", album, map[string]bool{"One": true, "Two": true, "Three": true})
	r.filed("approved", "Two", "Three")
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

// A library the server may not write: two channels' songs and a second of one folder
// join an album whose file has the ids, theirs without, and one of them is undone. The
// others stay, and so on until the last, with no fold made for any.
func TestUndoingOneSongInAReadOnlyLibraryLeavesTheOthers(t *testing.T) {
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
				t.Errorf("folds were made: %+v", folds)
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
				if got := r.whole(album); got != before {
					t.Errorf("approved, the album reads\n%swant\n%s", got, before)
				}
				if got := r.file("Two", tag.Media); got != "CD" {
					t.Errorf("approved, the file says it is on %q, want the release's CD", got)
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
// another that joins the rip since: undone, neither the first one's file nor its album
// has anything of the group.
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
					r.quiet("the other approval", r.approve(r.release("Three"), "Three").warnings)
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

// An album two channels' songs joined lies in two folders, and is renamed as
// one all the same.
func TestAnAlbumOfTwoFoldersIsRenamed(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	for _, n := range []string{"One", "Two"} {
		r.put(n+" Channel", n, delivered(n+" Channel", "", n))
	}
	r.scan(false)
	for _, n := range []string{"One", "Two"} {
		r.approve(r.release(n), n)
	}
	album := r.album("One")
	_, err := r.svc.Editor.RenameEntity(r.ctx, "album", apiPID(PrefixAlbum, album), tagSet{"album": "Album (Deluxe)"}, MetadataEditParams{WriteBack: true, Lock: true})
	r.must(err)
	for _, when := range []string{"renamed", "read again", "moved into place"} {
		for _, n := range []string{"One", "Two"} {
			if it := r.item(n); it.Album != "Album (Deluxe)" || it.AlbumPID != album || r.file(n, tag.Album) != "Album (Deluxe)" {
				t.Errorf("%s, %s is on %q (%s), its file on %q", when, n, it.Album, it.AlbumPID, r.file(n, tag.Album))
			}
		}
		if when == "renamed" {
			r.scan(true)
		} else {
			r.move("One", "Two")
		}
	}
}

// With its release id cleared in the catalog alone, the album form's default,
// nothing but its name holds an album of two folders together: a rename says
// to move it first.
func TestRenamingAnAlbumInTwoFoldersSaysToMoveItFirst(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	for _, n := range []string{"One", "Two"} {
		tags := ripped(n)
		tags["MUSICBRAINZ_ALBUMID"] = approvedRelease
		r.put(n+" Channel", n, tags)
	}
	r.scan(false)
	album := r.album("One")
	_, err := r.svc.lib.EditEntity(r.ctx, model.MergeAlbum, album, tagSet{"mbid": ""}, waxbin.EntityEditOptions{})
	r.must(err)
	rename := func() error {
		_, err := r.svc.Editor.RenameEntity(r.ctx, "album", apiPID(PrefixAlbum, album), tagSet{"album": "Album (Deluxe)"}, MetadataEditParams{WriteBack: true, Lock: true})
		return err
	}
	want := "the songs of this album are in different folders, so a rename would split it. Move them into place first, then rename it"
	if err := rename(); KindOf(err) != KindConflict || err.Error() != want {
		t.Errorf("the rename answered %v, want %q", err, want)
	}
	for _, n := range []string{"One", "Two"} {
		if it := r.item(n); it.Album != "Album" || it.AlbumPID != album {
			t.Errorf("the refused rename left %s on %q (%s)", n, it.Album, it.AlbumPID)
		}
	}
	r.move("One", "Two")
	r.must(rename())
	for _, n := range []string{"One", "Two"} {
		if it := r.item(n); it.Album != "Album (Deluxe)" || it.AlbumPID != album {
			t.Errorf("%s is on %q (%s)", n, it.Album, it.AlbumPID)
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
				r.stopAfter(1)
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

// An album pinned to Home whose song joins another keeps its place there, and has it
// back once that is undone. Who pinned the other album has that pinned throughout.
func TestAJoinTakesHomePinsAlongAndBack(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	album := r.held(heldHow{place: "elsewhere"})
	r.put("Channel/Two", "Two", delivered("Channel", "Hits", "Two"))
	r.scan(true)
	acct, err := r.svc.Identity.CreateAccount(r.ctx, AccountCreate{Username: "sam", Password: "correct-horse"})
	r.must(err)
	sam, err := r.svc.Grants.UserCtxFor(r.ctx, acct.User)
	r.must(err)
	theirs, own := apiPID(PrefixAlbum, album), apiPID(PrefixAlbum, r.album("Two"))
	for uc, pin := range map[*UserCtx]string{r.uc: own, sam: theirs} {
		_, err := r.svc.Identity.PutPrefs(r.ctx, uc, Prefs{Pinned: []string{pin}})
		r.must(err)
	}
	pinned := func(when, want string) {
		t.Helper()
		for uc, want := range map[*UserCtx]string{r.uc: want, sam: theirs} {
			prefs, err := r.svc.Identity.Prefs(r.ctx, uc)
			r.must(err)
			if !slices.Equal(prefs.Pinned, []string{want}) {
				t.Errorf("%s, pinned %v, want %s", when, prefs.Pinned, want)
			}
		}
	}
	d := r.approve(r.release("Two"), "Two")
	pinned("approved", theirs)
	r.undo(d)
	if got := apiPID(PrefixAlbum, r.album("Two")); got != own {
		t.Errorf("undone, the song is on %s, want the album it began on, %s", got, own)
	}
	pinned("undone", own)
}

// A star and a rating on the album a download came with are on the library's album
// once its song joins that, for the account that had none there, and off it again with
// the undo but where that account changed it since. The album it came with keeps its own.
func TestAJoinTakesStarsAndRatingsAlongAndBack(t *testing.T) {
	t.Parallel()
	rate := func(n int) *int { return &n }
	type marks struct {
		starred bool
		rating  int // 0 for none
	}
	for name, c := range map[string]struct {
		own, theirs marks
		since       func(r *joinRig, album string)
		joined      marks // on the library's album, approved
		undone      marks // and then undone
	}{
		"on the download's alone":   {own: marks{true, 80}, joined: marks{true, 80}},
		"a star alone":              {own: marks{true, 0}, joined: marks{true, 0}},
		"on both":                   {own: marks{true, 80}, theirs: marks{true, 20}, joined: marks{true, 20}, undone: marks{true, 20}},
		"a rating on the library's": {own: marks{true, 80}, theirs: marks{false, 20}, joined: marks{true, 20}, undone: marks{false, 20}},
		"on the library's alone":    {theirs: marks{true, 20}, joined: marks{true, 20}, undone: marks{true, 20}},
		"rated another way since": {own: marks{true, 80}, joined: marks{true, 80}, undone: marks{false, 40}, since: func(r *joinRig, album string) {
			_, err := r.svc.Identity.SetEntityRating(r.ctx, r.uc, album, rate(40), nil)
			r.must(err)
		}},
		"starred once more since": {own: marks{true, 80}, joined: marks{true, 80}, undone: marks{true, 0}, since: func(r *joinRig, album string) {
			for _, on := range []bool{false, true} {
				_, err := r.svc.Identity.SetEntityStar(r.ctx, r.uc, album, on, nil)
				r.must(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			album := r.held(heldHow{place: "elsewhere"})
			r.put("Channel/Two", "Two", delivered("Channel", "Hits", "Two"))
			r.scan(true)
			acct, err := r.svc.Identity.CreateAccount(r.ctx, AccountCreate{Username: "sam", Password: "correct-horse"})
			r.must(err)
			sam, err := r.svc.Grants.UserCtxFor(r.ctx, acct.User)
			r.must(err)
			theirs, own := apiPID(PrefixAlbum, album), apiPID(PrefixAlbum, r.album("Two"))
			for pid, m := range map[string]marks{own: c.own, theirs: c.theirs} {
				if m.starred {
					_, err := r.svc.Identity.SetEntityStar(r.ctx, r.uc, pid, true, nil)
					r.must(err)
				}
				if m.rating > 0 {
					_, err := r.svc.Identity.SetEntityRating(r.ctx, r.uc, pid, rate(m.rating), nil)
					r.must(err)
				}
			}
			check := func(when, pid string, want marks) {
				t.Helper()
				for uc, want := range map[*UserCtx]marks{r.uc: want, sam: {}} {
					st, err := r.svc.Identity.EntityPlayStateFor(r.ctx, uc, pid)
					r.must(err)
					got := marks{starred: st.Starred}
					if st.Rating != nil {
						got.rating = *st.Rating
					}
					list, err := r.svc.Identity.StarredEntities(r.ctx, uc)
					r.must(err)
					listed := slices.ContainsFunc(list.Albums, func(h SearchHit) bool { return h.PID == pid })
					if got != want || listed != want.starred {
						t.Errorf("%s, %s has %+v of sam %t, listed %t, want %+v", when, map[bool]string{true: "the library's album", false: "the download's"}[pid == theirs], got, uc == sam, listed, want)
					}
				}
			}
			cand := r.release("Two")
			for _, round := range []string{"", ", a second time"} {
				d := r.approve(cand, "Two")
				check("approved"+round, theirs, c.joined)
				if list, err := r.svc.Identity.StarredEntities(r.ctx, r.uc); err != nil || slices.ContainsFunc(list.Albums, func(h SearchHit) bool { return h.PID == own }) {
					t.Errorf("approved%s, the album with no songs is among the favourites: %+v, %v", round, list.Albums, err)
				}
				if c.since != nil {
					c.since(r, theirs)
				}
				r.undo(d)
				if got := apiPID(PrefixAlbum, r.album("Two")); got != own {
					t.Fatalf("undone%s, the song is on %s, want %s", round, got, own)
				}
				check("undone"+round, theirs, c.undone)
				check("undone"+round, own, c.own)
				if c.since != nil {
					break
				}
			}
		})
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

// A stop right after the home pin, the star and the rating of a download's own album
// went along to the library's leaves them known: the undo takes them back.
func TestAStopAfterTheMarksWentAlongTakesThemBack(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	album := r.held(heldHow{place: "elsewhere"})
	r.put("Channel/Two", "Two", delivered("Channel", "Hits", "Two"))
	r.scan(true)
	theirs, own := apiPID(PrefixAlbum, album), apiPID(PrefixAlbum, r.album("Two"))
	_, err := r.svc.Identity.PutPrefs(r.ctx, r.uc, Prefs{Pinned: []string{own}})
	r.must(err)
	_, err = r.svc.Identity.SetEntityStar(r.ctx, r.uc, own, true, nil)
	r.must(err)
	rating := 80
	_, err = r.svc.Identity.SetEntityRating(r.ctx, r.uc, own, &rating, nil)
	r.must(err)
	marked := func(when, pinned string, star bool) {
		t.Helper()
		prefs, err := r.svc.Identity.Prefs(r.ctx, r.uc)
		r.must(err)
		st, err := r.svc.Identity.EntityPlayStateFor(r.ctx, r.uc, theirs)
		r.must(err)
		if !slices.Equal(prefs.Pinned, []string{pinned}) || st.Starred != star || (st.Rating != nil) != star {
			t.Errorf("%s, %v is pinned and the library's album starred %t, rated %t, want %s and %t", when, prefs.Pinned, st.Starred, st.Rating != nil, pinned, star)
		}
	}
	id := r.entry(r.release("Two"), "Two")
	r.svc.Ingest.joinStepHook = func(what string) error {
		if what == "marks" {
			return errors.New("the server stopped")
		}
		return nil
	}
	if _, err := r.tryApprove(id); err == nil {
		t.Fatal("the approval did not stop")
	}
	marked("stopped", theirs, true)
	r.goOn()
	d, err := r.tryApprove(id)
	r.must(err)
	marked("approved", theirs, true)
	r.undo(d)
	marked("undone", own, false)
}

// Two undos at once, of two releases, one of them going on after a stop. It leaves the
// song that the other has by itself for a moment alone: given its title back, that
// one would be on the shared album again, whose files would then all take its words.
func TestAnUndoGoingOnLeavesAnothersSongAlone(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	tags := delivered("Channel", "", "Two")
	tags["LABEL"] = "Own Label"
	r.put("Channel", "One", delivered("Channel", "", "One"))
	r.put("Channel", "Two", tags)
	r.put("Elsewhere", "Five", delivered("Elsewhere", "", "Five"))
	r.scan(true)
	was := r.allTags("Two", "Five")
	r.approve(r.facted("One"), "One")
	two := r.approve(r.facted("Two"), "Two")
	five := r.approve(r.edition(rematchRelease, rematchGroup, "Other", "Five"), "Five")
	if r.album("One") != r.album("Two") {
		t.Fatal("the two are not on one album")
	}
	r.stopAfter(0)
	if _, err := r.tryUndo(five); err == nil {
		t.Fatal("the undo did not stop")
	}
	one := r.allTags("One")
	met := false
	r.svc.Ingest.joinStepHook = func(what string) error {
		if what != "words" || met {
			return nil
		}
		met = true
		title := r.item("Two").Album
		if _, err := r.tryUndo(five); err != nil {
			return err
		}
		if now := r.item("Two").Album; title == "Album" || now != title {
			t.Errorf("the other undo left the song by itself called %q, want %q", now, title)
		}
		return nil
	}
	r.quiet("the undo", r.undo(two))
	r.goOn()
	if !met {
		t.Fatal("no song was by itself")
	}
	r.same("both undone", was, "", "")
	r.same("both undone", one, "", "")
}

// The server stops at any write of a join and a rescan reads the song's file, which
// names a label. The library's album, which names none, has none then nor after the
// next try.
func TestAStoppedJoinLeavesTheAlbumNoLabelOfTheSongs(t *testing.T) {
	t.Parallel()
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
			if stop == 0 {
				t.Fatal("nothing to stop ahead of")
			}
			break
		}
		r.scan(true)
		if got := r.whole(album); got != before {
			t.Errorf("stopped after %d, the album reads\n%swant\n%s", stop, got, before)
		}
		d, err := r.tryApprove(id)
		r.must(err)
		r.quiet("the approval", d.warnings)
		r.on("approved again", album, map[string]bool{"One": true, "Two": true})
		if got := r.whole(album); got != before {
			t.Errorf("stopped after %d and approved again, the album reads\n%swant\n%s", stop, got, before)
		}
	}
}

// lockHolders is whose each lock is on a song, its album and its group.
func (r *joinRig) lockHolders(song string) map[string]string {
	r.t.Helper()
	it, out := r.item(song), map[string]string{}
	prov, err := r.svc.lib.Provenance(r.ctx, it.PID)
	r.must(err)
	for _, p := range prov {
		if p.Locked {
			out[p.Field] = fmt.Sprint(p.LockSource, " ", p.LockProvider)
		}
	}
	for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
		rows, err := r.svc.lib.EntityCuration(r.ctx, et, entityOf(it, et))
		r.must(err)
		for _, c := range rows {
			if c.Locked {
				out[string(et)+"."+c.Field] = fmt.Sprint(c.LockSource, " ", c.LockProvider)
			}
		}
	}
	return out
}

// A download approved to a release, a value of its and one of its album's locked by a
// person since, then approved to another release, the library's or one nobody has:
// that undone, each lock is whose it was, the first approval's or the person's.
func TestAnUndoGivesEachLockBackAsWhoseItWas(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("the release in the library %t", held), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			if held {
				r.held(heldHow{place: "elsewhere"})
			}
			r.put("Channel/Two", "Two", delivered("Channel", "Hits", "Two"))
			r.scan(true)
			first := r.facted("Two")
			first.MBID, first.ReleaseGroupMBID, first.Title = rematchRelease, rematchGroup, "Other"
			r.approve(first, "Two")
			_, err := r.svc.Editor.SetItemLocks(r.ctx, r.uc, itemAPIPID(r.item("Two")), []string{"title"}, true)
			r.must(err)
			r.must(r.svc.lib.LockEntity(r.ctx, model.MergeAlbum, r.album("Two"), waxbin.LockOptions{}, "label"))
			before := r.lockHolders("Two")
			if before["title"] != "user " || before["album.label"] != "user " || before["album"] != "enrichment "+reviewMatchProvider || before["album.mbid"] != "enrichment "+reviewMatchProvider {
				t.Fatalf("the locks are %v", before)
			}
			r.undo(r.approve(r.release("Two"), "Two"))
			if got := r.lockHolders("Two"); !maps.Equal(got, before) {
				t.Errorf("undone, the locks are\n%v\nwant\n%v", got, before)
			}
		})
	}
}
