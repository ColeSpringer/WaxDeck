package service

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"
)

const thirdRelease = "d1000000-0000-4000-8000-000000000001"

var pids = regexp.MustCompile(`01[0-9A-Z]{24}`)

// recorded fails unless songs are on one album that is recorded as release, or
// each on one recorded as none with "".
func (r *joinRig) recorded(when, release string, songs ...string) {
	r.t.Helper()
	for _, n := range songs {
		it := r.item(n)
		if it.AlbumMBID != release || release != "" && it.AlbumPID != r.album(songs[0]) {
			r.t.Errorf("%s: %s is on %q %s recorded as %q, want one album recorded as %q", when, n, it.Album, it.AlbumPID, it.AlbumMBID, release)
		}
	}
}

// Two channels' songs approved to one release, which lie in two folders still,
// and the album matched again as a whole to another pressing: that undone, they
// are the one album of the first release again, and that undone too, two
// downloads with their own labels.
func TestAnUndoneRematchLeavesAnAlbumOfTwoFoldersWhole(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} { // the library has the other pressing
		for _, together := range []bool{false, true} {
			for _, moved := range []bool{false, true} {
				t.Run(fmt.Sprintf("the other pressing in the library %t, approved together %t, moved %t", held, together, moved), func(t *testing.T) {
					t.Parallel()
					r := newJoinRig(t)
					if held {
						r.owned("CDs/Band/Album", tagSet{"MUSICBRAINZ_ALBUMID": rematchRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}, "One")
					}
					songs := []string{"Two", "Three"}
					for _, n := range songs {
						tags := delivered(n+" Channel", "", n)
						tags["LABEL"] = n + " Label"
						r.put(n+" Channel/Uploads", n, tags)
					}
					r.scan(true)
					first := r.allTags(songs...)
					var approvals []decided
					if together {
						approvals = append(approvals, r.approve(r.facted(songs...), songs...))
					} else {
						for _, n := range songs {
							approvals = append(approvals, r.approve(r.facted(n), n))
						}
					}
					if moved {
						r.move(songs...)
					}
					r.scan(true)
					r.recorded("approved", approvedRelease, songs...)
					second := r.allTags(songs...)
					rematch := r.edition(rematchRelease, approvedGroup, "Album (Remastered)", songs...)
					rematch.Label, rematch.Barcode = "Another Label", "075678164125"
					d := r.approve(rematch, songs...)
					r.quiet("the rematch", d.warnings)
					r.scan(true)
					r.recorded("matched again", rematchRelease, songs...)
					r.quiet("the undo of the rematch", r.undo(d))
					for _, when := range []string{"the rematch undone", "read again"} {
						r.recorded(when, approvedRelease, songs...)
						r.same(when, second, "", "")
						r.scan(true)
					}
					slices.Reverse(approvals)
					for _, a := range approvals {
						r.quiet("the undo of an approval", r.undo(a))
					}
					for _, when := range []string{"all undone", "read again"} {
						r.recorded(when, "", songs...)
						r.same(when, first, "", "")
						r.scan(true)
					}
				})
			}
		}
	}
}

// Two channels' songs approved to a pressing, moved into place, matched again to
// the pressing the library has, and all of it undone or not: the channel's folder
// leads nowhere, and its next song goes by its own approval.
func TestNoFoldOutlivesARematch(t *testing.T) {
	t.Parallel()
	for i := range 4 {
		moved, undone := i%2 == 0, i > 1
		t.Run(fmt.Sprintf("moved %t, undone %t", moved, undone), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			r.owned("CDs/Band/Album", tagSet{"MUSICBRAINZ_ALBUMID": rematchRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}, "One")
			songs := []string{"Two", "Three"}
			r.put("First Channel", "Two", delivered("First Channel", "", "Two"))
			r.put("Channel/Hits", "Three", delivered("Channel", "", "Three"))
			r.scan(true)
			pressing := r.album("One")
			var approvals []decided
			for _, n := range songs {
				approvals = append(approvals, r.approve(r.release(n), n))
			}
			if moved {
				r.move(songs...)
			}
			r.scan(true)
			approvals = append(approvals, r.approve(r.edition(rematchRelease, approvedGroup, "Album", songs...), songs...))
			r.on("matched again", pressing, map[string]bool{"One": true, "Two": true, "Three": true})
			slices.Reverse(approvals)
			for _, a := range approvals {
				if undone {
					r.undo(a)
					r.scan(true)
				}
			}
			folds, err := r.svc.Reads.allEntityFolds(r.ctx, model.MergeAlbum)
			r.must(err)
			for _, f := range folds {
				t.Errorf("a fold is left: %q in %q leads to %s", f.Name, f.Folder, f.EntityName)
			}
			r.put("Channel/Hits", "Four", delivered("Channel", "", "Four"))
			r.scan(true)
			r.approve(r.release("Four"), "Four")
			r.scan(true)
			r.recorded("the channel's next song", approvedRelease, "Four")
			if r.album("Four") == pressing {
				t.Error("the channel's next song is on the other pressing's album")
			}
		})
	}
}

// Somebody merged the approved album into a copy of it nobody had identified:
// the undone song leaves that with its own label, and nothing of the release in
// its file.
func TestAnUndoneSongLeavesAnAlbumItWasMergedInto(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.owned("CDs/Band/Album", nil, "One")
	tags := delivered("Channel", "Hits", "Two")
	tags["LABEL"] = "Own Label"
	r.put("Channel/Two", "Two", tags)
	r.scan(true)
	was, files := r.allTags("Two"), r.bytes("One")
	d := r.approve(r.facted("Two"), "Two")
	_, err := r.svc.Health.MergeDuplicates(r.ctx, r.uc, "album", apiPID(PrefixAlbum, r.album("One")), []string{apiPID(PrefixAlbum, r.album("Two"))})
	r.must(err)
	r.scan(true)
	if r.album("One") != r.album("Two") {
		t.Fatal("the two were not merged")
	}
	r.quiet("the undo", r.undo(d))
	r.on("undone", r.album("One"), map[string]bool{"Two": false})
	r.same("undone", was, "", "")
	r.untouched("undone", files)
}

// An entry of songs of several albums, one of them of a rip somebody tagged, the
// rest of which is not in it: undone, that one is back on the rip, its release
// in its file, and the others on theirs.
func TestAnUndoneSongIsBackOnTheRipItCameFrom(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("the release in the library %t", held), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			if held {
				r.owned("Shelf/Album", releaseIDs, "One")
			}
			deluxe := tagSet{"ALBUM": "Album (Deluxe)", "MUSICBRAINZ_ALBUMID": rematchRelease, "MUSICBRAINZ_RELEASEGROUPID": rematchGroup, "LABEL": "Deluxe Label"}
			r.owned("CDs/Band/Deluxe", deluxe, "Two", "Three")
			hits := delivered("Channel", "Hits", "Four")
			hits["LABEL"] = "Hits Label"
			r.put("Up", "Four", hits)
			r.put("Up", "Bonus", delivered("Channel", "", "Bonus"))
			r.scan(true)
			songs := []string{"Two", "Four", "Bonus"}
			rip, tags, files := r.album("Three"), r.allTags(songs...), r.bytes("Three")
			before := r.whole(rip)
			d := r.approve(r.facted(songs...), songs...)
			r.scan(true)
			r.recorded("approved", approvedRelease, songs...)
			r.quiet("the undo", r.undo(d))
			r.on("undone", rip, map[string]bool{"Two": true, "Three": true, "Four": false, "Bonus": false})
			r.same("undone", tags, rip, before)
			r.untouched("undone", files)
		})
	}
}

// Two pressings of one album in one folder, as "Move into place" lays them, and
// an edit of one's artist, or its names saved as they are: it keeps its release.
func TestAnEditThatRenamesNothingLeavesTheReleaseStanding(t *testing.T) {
	t.Parallel()
	for what, fields := range map[string]tagSet{
		"the artist": {"artist": "Band feat. Guest"}, "the same names": {"album": "Album", "album_artist": "Band"}, "the same names spelled otherwise": {"album": "ALBUM"},
	} {
		for _, songs := range [][]string{{"Two"}, {"Two", "Four"}} {
			t.Run(fmt.Sprintf("%s, %d songs", what, len(songs)), func(t *testing.T) {
				t.Parallel()
				r := newJoinRig(t)
				r.owned("CDs/Band/Album", tagSet{"MUSICBRAINZ_ALBUMID": rematchRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}, "One", "Three")
				var api []string
				for _, n := range songs {
					r.put("Channel/"+n, n, delivered("Channel", "", n))
				}
				r.scan(true)
				r.approve(r.facted(songs...), songs...)
				r.move(append([]string{"One", "Three"}, songs...)...)
				r.scan(true)
				facts := map[string]string{}
				for _, n := range songs {
					facts[n], api = r.facts(n), append(api, itemAPIPID(r.item(n)))
				}
				var err error
				if len(songs) == 1 {
					_, err = r.svc.Editor.EditItemMetadata(r.ctx, r.uc, api[0], fields, MetadataEditParams{WriteBack: true, Lock: true, Force: true})
				} else {
					_, err = r.svc.Editor.BulkEditMetadata(r.ctx, r.uc, api, BulkEditParams{Fields: fields, WriteBack: true, Force: true})
				}
				r.must(err)
				for _, when := range []string{"edited", "read again"} {
					r.recorded(when, approvedRelease, songs...)
					for _, n := range songs {
						if got := r.facts(n); got != facts[n] {
							t.Errorf("%s, %s's file says\n%swant\n%s", when, n, got, facts[n])
						}
					}
					r.scan(true)
				}
			})
		}
	}
}

// One song of a download approved, then all of it matched to the same release in
// one entry, and that undone: the two that joined have their own again.
func TestSongsThatJoinedTheirEntrysOwnAlbumGetTheirWordsBack(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	songs := []string{"Two", "Three", "Four"}
	for _, n := range songs {
		tags := delivered("Channel", "Hits", n)
		if n != "Two" {
			tags["LABEL"] = n + " Label"
		}
		r.put("Channel/Up", n, tags)
	}
	r.scan(true)
	first := r.allTags(songs...)
	a := r.approve(r.facted("Two"), "Two")
	r.scan(true)
	album, second := r.album("Two"), r.allTags(songs...)
	before := r.whole(album)
	b := r.approve(r.facted(songs...), songs...)
	r.scan(true)
	r.recorded("all approved", approvedRelease, songs...)
	r.quiet("the undo", r.undo(b))
	r.on("undone", album, map[string]bool{"Two": true, "Three": false, "Four": false})
	r.same("undone", second, album, before)
	r.quiet("the undo of the first", r.undo(a))
	r.scan(true)
	r.same("both undone", first, "", "")
}

// An album of two songs, one file naming its label and the other none or another,
// approved as one, and something becomes of one of them since: the undo writes
// neither's label into the other's file.
func TestAnUndoWritesNoSongsLabelIntoAnothersFile(t *testing.T) {
	t.Parallel()
	for what, do := range map[string]func(r *joinRig, song string){
		"given another album": func(r *joinRig, song string) {
			_, err := r.svc.Editor.EditItemMetadata(r.ctx, r.uc, itemAPIPID(r.item(song)), tagSet{"album": "My Mix"}, MetadataEditParams{WriteBack: true, Lock: true})
			r.must(err)
		},
		"given another album artist": func(r *joinRig, song string) {
			_, err := r.svc.Editor.EditItemMetadata(r.ctx, r.uc, itemAPIPID(r.item(song)), tagSet{"album_artist": "Me"}, MetadataEditParams{WriteBack: true, Lock: true})
			r.must(err)
		},
		"locked": func(r *joinRig, song string) {
			r.must(r.svc.lib.Lock(r.ctx, r.pid[song], waxbin.LockOptions{}, "album"))
		},
		"moved": func(r *joinRig, song string) { r.move(song) },
		"deleted": func(r *joinRig, song string) {
			plan, err := r.svc.lib.PlanDeletePIDs(r.ctx, []model.PID{r.pid[song]}, model.DeleteTrash)
			r.must(err)
			_, err = r.svc.lib.ApplyDelete(r.ctx, plan)
			r.must(err)
		},
		"its album renamed": func(r *joinRig, song string) {
			_, err := r.svc.Editor.RenameEntity(r.ctx, "album", apiPID(PrefixAlbum, r.album(song)), tagSet{"album": "Album (Mine)"}, MetadataEditParams{WriteBack: true, Lock: true})
			r.must(err)
		},
	} {
		for i := range 4 {
			other, label := []string{"Two", "Three"}[i%2], []string{"", "Y"}[i/2]
			t.Run(fmt.Sprintf("%s, %s, the label %q", what, other, label), func(t *testing.T) {
				t.Parallel()
				r := newJoinRig(t)
				labels := map[string]string{"Two": label, "Three": "X"}
				for _, n := range []string{"Two", "Three"} {
					tags := delivered("Channel", "Hits", n)
					if labels[n] != "" {
						tags["LABEL"] = labels[n]
					}
					r.put("Channel/Up", n, tags)
				}
				r.scan(false)
				d := r.approve(r.facted("Two", "Three"), "Two", "Three")
				r.scan(true)
				do(r, other)
				r.scan(true)
				r.undo(d)
				r.scan(true)
				for n, want := range labels {
					if what == "deleted" && n == other {
						continue
					}
					if got := r.file(n, tag.Label); got != want {
						t.Errorf("%s's file has the label %q, want %q", n, got, want)
					}
					if got := r.file(n, tag.MBReleaseID) + r.file(n, tag.Barcode); got != "" {
						t.Errorf("%s's file says\n%s", n, r.facts(n))
					}
				}
			})
		}
	}
}

// An album with a cover somebody set, its songs approved one by one, and undone
// in either order: it has that cover again.
func TestAnAlbumUndoneSongBySongHasItsCoverAgain(t *testing.T) {
	t.Parallel()
	for i := range 4 {
		oldest, inFiles := i%2 == 0, i > 1
		t.Run(fmt.Sprintf("oldest first %t, in the files %t", oldest, inFiles), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			r.held(heldHow{place: "elsewhere"})
			songs := []string{"Two", "Three"}
			for _, n := range songs {
				r.put("Channel/Up", n, delivered("Channel", "Hits", n))
			}
			r.scan(true)
			_, err := r.svc.Editor.SetEntityArtwork(r.ctx, r.uc, "album", apiPID(PrefixAlbum, r.album("Two")), "front", coverImage(t, 700, 700, 90, true), inFiles)
			r.must(err)
			own, err := r.svc.Ingest.albumFront(r.ctx, r.album("Two"))
			r.must(err)
			var approvals []decided
			for _, n := range songs {
				approvals = append(approvals, r.approve(r.release(n), n))
			}
			first, last := songs[0], songs[1]
			if !oldest {
				slices.Reverse(approvals)
				first, last = last, first
			}
			r.quiet("the undo", r.undo(approvals[0]))
			r.scan(true)
			files := r.bytes(first)
			r.quiet("the undo of "+last, r.undo(approvals[1]))
			r.untouched(last+" undone", files)
			r.scan(true)
			if r.album("Two") != r.album("Three") {
				t.Fatal("one album came back as two")
			}
			if got, err := r.svc.Ingest.albumFront(r.ctx, r.album("Two")); err != nil || got != own {
				t.Errorf("undone, the album's cover is %+v (%v), want %+v", got, err, own)
			}
			if inFiles {
				r.inSync("undone", songs...)
			}
		})
	}
}

// Two halves of an album in two folders, which somebody made one in Health, or
// the pass knows as one in the catalog alone, identified as a release and that
// undone: it is one album still, read again too, with nothing of the release's
// names.
func TestAnUndoneMatchLeavesWhatSomebodyMergedOne(t *testing.T) {
	t.Parallel()
	for _, known := range []bool{false, true} {
		for _, title := range []string{"Album", "Album (Deluxe)"} {
			for _, held := range []bool{false, true} {
				t.Run(fmt.Sprintf("known %t, as %s, the release in the library %t", known, title, held), func(t *testing.T) {
					t.Parallel()
					r := newJoinRig(t)
					r.put("Band/Album A", "One", ripped("One"))
					r.put("Band/Album B", "Two", ripped("Two"))
					if held {
						r.owned("CDs/Band/Album", tagSet{"ALBUM": title, "MUSICBRAINZ_ALBUMID": rematchRelease, "MUSICBRAINZ_RELEASEGROUPID": rematchGroup}, "Four")
					}
					r.scan(true)
					_, err := r.svc.Health.MergeDuplicates(r.ctx, r.uc, "album", string(r.album("One")), []string{string(r.album("Two"))})
					r.must(err)
					if known {
						r.known("One")
					}
					r.scan(true)
					songs := []string{"One", "Two"}
					if r.album("One") != r.album("Two") {
						t.Fatal("the two were not made one")
					}
					tags, was := r.allTags(songs...), r.whole(r.album("One"))
					d := r.approve(r.edition(rematchRelease, rematchGroup, title, songs...), songs...)
					r.scan(true)
					r.recorded("approved", rematchRelease, songs...)
					r.quiet("the undo", r.undo(d))
					for _, when := range []string{"undone", "read again"} {
						if r.album("One") != r.album("Two") {
							t.Fatalf("%s, the album is two", when)
						}
						if got := r.whole(r.album("One")); pids.ReplaceAllString(got, "") != pids.ReplaceAllString(was, "") {
							t.Errorf("%s, the album reads\n%swant\n%s", when, got, was)
						}
						r.same(when, tags, "", "")
						r.scan(true)
					}
				})
			}
		}
	}
}

// A download that came with no album begins one as it is approved, and two other
// songs come onto that by a merge in Health or by "Move into place". Taken back, it
// is on no album again, and the two stay on the one they were on, under its title and
// with its star.
func TestAnUndoneSongLeavesItsAlbumToThoseMergedIntoIt(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"merged", "moved"} {
		for _, label := range []string{"", "Own Label"} {
			t.Run(fmt.Sprintf("%s, a label of its own %q", how, label), func(t *testing.T) {
				t.Parallel()
				r := newJoinRig(t)
				tags := delivered("Channel", "", "One")
				if label != "" {
					tags["LABEL"] = label
				}
				r.put("Channel/One", "One", tags)
				r.put("Band/Album", "Two", ripped("Two"))
				r.put("Band/Album", "Three", ripped("Three"))
				r.scan(true)
				was := r.allTags("One", "Two", "Three")
				d := r.approve(r.facted("One"), "One")
				album := r.album("One")
				if how == "merged" {
					_, err := r.svc.Health.MergeDuplicates(r.ctx, r.uc, "album", string(album), []string{string(r.album("Two"))})
					r.must(err)
				} else {
					r.move("One", "Two", "Three")
				}
				r.scan(true)
				if album = r.album("One"); r.album("Two") != album || r.album("Three") != album {
					t.Fatal("the three are not on one album")
				}
				_, err := r.svc.Identity.SetEntityStar(r.ctx, r.uc, apiPID(PrefixAlbum, album), true, nil)
				r.must(err)
				r.quiet("the undo", r.undo(d))
				for _, when := range []string{"undone", "read again"} {
					if got := r.album("One"); got != "" {
						t.Errorf("%s, One is on %s, want no album", when, got)
					}
					for _, song := range []string{"Two", "Three"} {
						if it := r.item(song); it.AlbumPID != album || it.Album != "Album" {
							t.Errorf("%s, %s is on %s as %q, want %s as %q", when, song, it.AlbumPID, it.Album, album, "Album")
						}
					}
					if name := r.svc.Ingest.entityName(r.ctx, model.MergeAlbum, album); name != "Album" {
						t.Errorf("%s, the album is called %q", when, name)
					}
					r.same(when, was, "", "")
					r.inSync(when, "One", "Two", "Three")
					r.scan(true)
				}
			})
		}
	}
}

// Songs that joined the library's album by mistake, matched again to a release
// it does not have: they leave the album for one of that release, and back on
// it once that is undone. The album and its own file are what they were.
func TestSongsMatchedToAReleaseNobodyHasLeaveTheAlbum(t *testing.T) {
	t.Parallel()
	for _, place := range joinPlaces {
		for _, songs := range [][]string{{"Two"}, {"Two", "Three"}} {
			for _, moved := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %d songs, moved %t", place, len(songs), moved), func(t *testing.T) {
					t.Parallel()
					r := newJoinRig(t)
					album := r.held(heldHow{place: place})
					for _, n := range append([]string{"Four"}, songs...) {
						r.put(n+" Channel/Uploads", n, delivered(n+" Channel", "", n))
					}
					r.scan(true)
					for _, n := range append([]string{"Four"}, songs...) {
						r.approve(r.release(n), n)
					}
					if moved {
						r.move(append([]string{"Four"}, songs...)...)
					}
					r.scan(true)
					stay := map[string]bool{"One": true, "Four": true}
					before, tags, files := r.whole(album), r.allTags(songs...), r.bytes("One", "Four")
					d := r.approve(r.edition(rematchRelease, rematchGroup, "Other", songs...), songs...)
					r.quiet("the rematch", d.warnings)
					for _, n := range songs {
						stay[n] = false
					}
					r.on("matched again", album, stay)
					r.recorded("matched again", rematchRelease, songs...)
					for _, n := range songs {
						if got := r.file(n, tag.MBReleaseID); got != rematchRelease {
							t.Errorf("matched again, %s's file names %q", n, got)
						}
					}
					if got := r.whole(album); got != before {
						t.Errorf("matched again, the album reads\n%swant\n%s", got, before)
					}
					r.quiet("the undo", r.undo(d))
					for _, n := range songs {
						stay[n] = true
					}
					r.on("undone", album, stay)
					r.same("undone", tags, album, before)
					r.untouched("undone", files)
				})
			}
		}
	}
}

// give puts a song on another album by hand.
func (r *joinRig) give(song, album, by string) {
	r.t.Helper()
	_, err := r.svc.Editor.EditItemMetadata(r.ctx, r.uc, itemAPIPID(r.item(song)), tagSet{"album": album, "album_artist": by}, MetadataEditParams{WriteBack: true, Lock: true, Force: true})
	r.must(err)
}

// names is the album a song is on, as its file and the catalog have it.
func (r *joinRig) names(when, song, album, by string) {
	r.t.Helper()
	if it := r.item(song); it.Album != album || it.AlbumArtist != by || r.file(song, tag.Album) != album || r.file(song, tag.AlbumArtist) != by {
		r.t.Errorf("%s, %s is on %q by %q and its file says\n%swant %q by %q", when, song, it.Album, it.AlbumArtist, r.tags(song), album, by)
	}
}

// A song approved onto the library's album, then put by hand on an album with
// another song on it: undone, it is on that still, the other's file as it was,
// and says nothing of the release but what it did as it came.
func TestAnUndoneSongOnASharedAlbumOfItsOwnGivesUpTheRelease(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"approved once", "matched again and that undone", "the same, a release nobody has"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			if r.owned("CDs/Else", tagSet{"ALBUM": "Else"}, "One"); how != "the same, a release nobody has" {
				r.held(heldHow{place: "elsewhere"})
			}
			tags := delivered("Channel", "Hits", "Two")
			tags["LABEL"] = "Own Label"
			r.put("Channel/Two", "Two", tags)
			r.put("Channel/Two", "Late", tagSet{"TITLE": "Late", "ARTIST": "Band", "ALBUMARTIST": "Band", "ALBUM": "Singles", "LABEL": "Another"})
			r.scan(true)
			facts, files := r.facts("Two"), r.bytes("Late", "One")
			d := r.approve(r.facted("Two"), "Two")
			r.scan(true)
			if how != "approved once" {
				again := r.facted("Two")
				again.MBID, again.ReleaseGroupMBID, again.Title, again.Label = rematchRelease, rematchGroup, "Other", "Another Label"
				e := r.approve(again, "Two")
				r.give("Two", "Singles", "Band")
				r.undo(e)
			} else {
				r.give("Two", "Singles", "Band")
			}
			r.scan(true)
			r.undo(d)
			for _, when := range []string{"undone", "read again"} {
				r.names(when, "Two", "Singles", "Band")
				if got := r.facts("Two"); got != facts {
					t.Errorf("%s, its file says\n%swant\n%s", when, got, facts)
				}
				if r.album("Two") != r.album("Late") {
					t.Errorf("%s, the song is not on the album it was given", when)
				}
				r.untouched(when, files)
				r.scan(true)
			}
		})
	}
}

// A song on the library's album that somebody gave another title, which takes it to
// the album of that, matched together with the song there to another release: that
// undone, both are where they were.
func TestUndoneSongsOfOneTypedNameGoBackToTheirAlbum(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("the other release in the library %t", held), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			album := r.held(heldHow{place: "elsewhere"})
			if held {
				r.owned("CDs/Other", tagSet{"ALBUM": "Other", "MUSICBRAINZ_ALBUMID": rematchRelease, "MUSICBRAINZ_RELEASEGROUPID": rematchGroup}, "Bonus")
			}
			r.put("Channel/Uploads", "Two", delivered("Channel", "", "Two"))
			r.put("Channel/Uploads", "Three", tagSet{"TITLE": "Three", "ARTIST": "Band", "ALBUMARTIST": "Band", "ALBUM": "Singles"})
			r.scan(true)
			r.approve(r.release("Two"), "Two")
			singles := r.album("Three")
			r.give("Two", "Singles", "Band")
			r.on("titled otherwise", singles, map[string]bool{"Two": true, "Three": true})
			songs := []string{"Two", "Three"}
			tags, before := r.allTags(songs...), r.whole(album)
			d := r.approve(r.edition(rematchRelease, rematchGroup, "Other", songs...), songs...)
			r.recorded("matched again", rematchRelease, songs...)
			r.quiet("the undo", r.undo(d))
			r.on("undone", singles, map[string]bool{"Two": true, "Three": true})
			r.same("undone", tags, album, before)
			r.inSync("undone", songs...)
		})
	}
}

// Two songs approved to a release, whose album each left since and came back to:
// its id is there by their files' word alone, and is the approval's still, so
// that undone it is gone.
func TestAnIDReadBackFromTheFilesGoesWithItsApproval(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	songs := []string{"Two", "Three"}
	for _, n := range songs {
		r.put("Channel/Uploads", n, delivered("Channel", "", n))
	}
	r.scan(true)
	came := r.allTags(songs...)
	approvals := []decided{r.approve(r.facted(songs...), songs...)}
	r.scan(true)
	r.give("Three", "Singles", "Band")
	other := func(id, title string, song string) {
		c := r.facted(song)
		c.MBID, c.ReleaseGroupMBID, c.Title, c.Label = id, rematchGroup, title, "Another Label"
		approvals = append(approvals, r.approve(c, song))
		r.scan(true)
	}
	other(rematchRelease, "Deluxe", "Two")
	other(thirdRelease, "Other", "Three")
	slices.Reverse(approvals)
	for _, a := range approvals {
		r.undo(a)
		r.scan(true)
	}
	r.recorded("undone", "", songs...)
	r.names("undone", "Three", "Singles", "Band")
	came["Three"] = r.said("Three", joinedNames)
	r.same("undone", came, "", "")
}

// Two songs of one folder and two pressings of one title, one of them the
// library's, matched together to another release: that undone, each is on its
// own pressing again.
func TestUndoneSongsOfTwoPressingsGoBackToTheirOwn(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	album := r.held(heldHow{place: "elsewhere"})
	songs := []string{"Two", "Three"}
	for _, n := range songs {
		r.put("Channel/Uploads", n, delivered("Channel", "", n))
	}
	r.scan(true)
	r.approve(r.edition(rematchRelease, approvedGroup, "Album", "Two"), "Two")
	r.approve(r.release("Three"), "Three")
	r.scan(true)
	tags := r.allTags(songs...)
	d := r.approve(r.edition(thirdRelease, rematchGroup, "Other", songs...), songs...)
	r.recorded("matched again", thirdRelease, songs...)
	r.undo(d)
	for _, when := range []string{"undone", "read again"} {
		r.recorded(when, rematchRelease, "Two")
		r.recorded(when, approvedRelease, "Three")
		if r.album("Three") != album {
			t.Errorf("%s, the song is not on the library's album", when)
		}
		r.same(when, tags, "", "")
		r.scan(true)
	}
}

// What is left of a release group in a file once its approval is undone, where
// another album is in the group still: a song somebody titled otherwise since,
// beside another of that title in its own folder, and two songs of two folders
// that were one album.
func TestAnUndoneSongsFileLeavesTheReleaseGroup(t *testing.T) {
	t.Parallel()
	t.Run("a typed title", func(t *testing.T) {
		t.Parallel()
		r := newJoinRig(t)
		r.put("Channel/Two", "Two", delivered("Channel", "", "Two"))
		r.put("Elsewhere", "Late", tagSet{"TITLE": "Late", "ARTIST": "Band", "ALBUMARTIST": "Band", "ALBUM": "Singles"})
		r.scan(true)
		was := r.facts("Two")
		d := r.approve(r.facted("Two"), "Two")
		r.give("Two", "Singles", "Band")
		r.give("Late", "Singles", "Band")
		r.scan(true)
		r.undo(d)
		r.scan(true)
		r.names("undone", "Two", "Singles", "Band")
		if got := r.facts("Two"); got != was {
			t.Errorf("undone, its file says\n%swant\n%s", got, was)
		}
	})
	t.Run("two folders", func(t *testing.T) {
		t.Parallel()
		r := newJoinRig(t)
		r.owned("CDs/Deluxe", tagSet{"ALBUM": "Album (Deluxe)", "MUSICBRAINZ_ALBUMID": rematchRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}, "One")
		songs := []string{"Two", "Three"}
		for _, n := range songs {
			r.put(n+" Channel/Hits", n, delivered("Channel", "Hits", n))
		}
		r.scan(true)
		was := r.allTags(songs...)
		d := r.approve(r.facted(songs...), songs...)
		r.recorded("approved", approvedRelease, songs...)
		r.undo(d)
		r.scan(true)
		r.same("undone", was, "", "")
	})
}

// Two songs of two folders, one file naming a label, approved as one, and the
// undo stops ahead of any of its writes: the next try gives neither the other's
// label.
func TestAStoppedUndoLeavesNoLabelInAnothersFile(t *testing.T) {
	t.Parallel()
	for stop := range 8 {
		t.Run(fmt.Sprint("ahead of write ", stop), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			songs := []string{"Two", "Three"}
			for _, n := range songs {
				tags := delivered("Channel", "Hits", n)
				if n == "Three" {
					tags["LABEL"] = "Own Label"
				}
				r.put(n+"/Hits", n, tags)
			}
			r.scan(true)
			was := r.allTags(songs...)
			d := r.approve(r.facted(songs...), songs...)
			r.scan(true)
			r.stopAfter(stop)
			_, err := r.tryUndo(d)
			r.goOn()
			r.scan(true)
			if err != nil {
				r.undo(d)
				r.scan(true)
			}
			r.recorded("undone", "", songs...)
			r.same("undone", was, "", "")
		})
	}
}

// A song on the library's album whose title a clean-up of the library changed
// since to one another song has: undone, it has that title from the clean-up, not
// from a person.
func TestAnUndoneSongsTitleIsFromWhomItWas(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.held(heldHow{place: "elsewhere"})
	r.put("Channel/Two", "Two", delivered("Band", "Hits", "Two"))
	r.put("Channel/Two", "Late", tagSet{"TITLE": "Late", "ARTIST": "Band", "ALBUMARTIST": "Band", "ALBUM": "Singles"})
	r.scan(true)
	d := r.approve(r.facted("Two"), "Two")
	r.must(r.svc.lib.EditFields(r.ctx, r.pid["Two"], map[string]string{"album": "Singles"},
		waxbin.EditOptions{Source: model.SourceNormalize, Force: true, WriteBack: true}))
	r.undo(d)
	rows, err := r.svc.Ingest.itemRowsOf(r.ctx, r.pid["Two"])
	r.must(err)
	if got := rows.rows["album"]; r.item("Two").Album != "Singles" || got.Source != model.SourceNormalize {
		t.Errorf("undone, the song is on %q by %+v", r.item("Two").Album, got)
	}
}

// A song tagged for a release of its own beside an untagged one of its album's
// name, approved to another release. The owner's rip of its own is found
// meanwhile, by the nightly pass. Taken back it cannot have its ids, which is said
// of the song and not of the title it had for a while.
func TestNoSentenceNamesATitleOfTheUndosOwn(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	tags := delivered("Band", "Album", "Two")
	tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"] = rematchRelease, rematchGroup
	r.put("Up", "Two", tags)
	r.put("Up", "Five", delivered("Band", "Album", "Five"))
	r.scan(true)
	d := r.approve(r.facted("Two"), "Two")
	r.owned("CDs/Other", tagSet{"ALBUM": "Other"}, "Bonus")
	r.scan(true)
	r.knownAs("Bonus", rematchRelease, rematchGroup)
	said := r.undo(d)
	if len(said) == 0 {
		t.Error("nothing is said of the ids the song lost")
	}
	for _, w := range said {
		if strings.Contains(w, " - Single ") {
			t.Errorf("the undo said %q", w)
		}
	}
}

// A song tagged for one pressing of an album is approved to another by mistake,
// taken back, and approved to the right one. The owner's rip of the first, known to
// the nightly pass alone, had it: once the undo had put it back there no file of it
// named its ids, and its names alone led it. The next approval has it off again.
func TestASongPutBackByItsNamesCanBeApprovedAgain(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.owned("CDs/Album", nil, "One")
	r.scan(true)
	r.known("One")
	tags := delivered("Band", "Album", "Two")
	tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"] = approvedRelease, approvedGroup
	r.put("Up", "Two", tags)
	r.scan(true)
	album := r.album("One")
	if r.album("Two") != album {
		t.Fatal("the tagged song is not on the album of its release")
	}
	other := r.edition(rematchRelease, rematchGroup, "Album", "Two")
	r.undo(r.approve(other, "Two"))
	r.on("undone", album, map[string]bool{"One": true, "Two": true})
	r.approve(other, "Two")
	r.on("approved again", album, map[string]bool{"One": true, "Two": false})
	if it := r.item("Two"); it.AlbumMBID != rematchRelease || r.file("Two", "MUSICBRAINZ_ALBUMID") != rematchRelease {
		t.Errorf("approved again, it is on %q recorded as %q, its file names %q", it.Album, it.AlbumMBID, r.file("Two", "MUSICBRAINZ_ALBUMID"))
	}
}

// An album a song left with a retag stays in the catalog, empty, and goes along
// where the group it is in is given another's name. A song approved under the same
// names later is on it again, and in the group of its own release, not that other.
func TestAnApprovedAlbumIsInTheGroupOfItsRelease(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	other := ripped("One")
	other["ALBUM"] = "Other"
	r.put("CDs/Other", "One", other)
	r.put("Up/Five", "Five", delivered("Band", "Album", "Five"))
	r.put("Up/Four", "Four", delivered("Band", "Album", "Four"))
	r.scan(true)
	r.knownAs("One", rematchRelease, rematchGroup)
	tagged := delivered("Channel", "Hits", "Five")
	tagged["MUSICBRAINZ_ALBUMID"], tagged["MUSICBRAINZ_RELEASEGROUPID"] = "d2000000-0000-4000-8000-000000000002", "ae5b8062-cf71-4293-be4f-000000000004"
	r.must(os.Remove(string(r.item("Five").Path)))
	r.put("Up/Five", "Five", tagged)
	r.scan(true)
	_, err := r.svc.Editor.EditItemMetadata(r.ctx, r.uc, itemAPIPID(r.item("Four")), tagSet{"album": "Other"}, MetadataEditParams{WriteBack: true, Lock: true})
	r.must(err)
	if r.item("Four").ReleaseGroupPID != r.item("One").ReleaseGroupPID {
		t.Fatal("the renamed album is not in the other's group")
	}
	r.approve(r.release("Five"), "Five")
	it := r.item("Five")
	if it.ReleaseGroupMBID != approvedGroup || it.ReleaseGroupPID == r.item("One").ReleaseGroupPID || r.file("Five", tag.MBReleaseGroupID) != approvedGroup {
		t.Errorf("approved, the song's group is recorded as %q, its file names %q, and the other's is %t its own", it.ReleaseGroupMBID, r.file("Five", tag.MBReleaseGroupID), it.ReleaseGroupPID == r.item("One").ReleaseGroupPID)
	}
	r.inSync("approved", "Five")
	if got := r.item("One").ReleaseGroupMBID; got != rematchGroup {
		t.Errorf("the other's group is recorded as %q", got)
	}
}
