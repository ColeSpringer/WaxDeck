package service

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxlabel/tag"
)

const idsOut = ": the release's MusicBrainz ids are not in the files of what was approved, so a song moved to another folder can leave the album: "

// bulk approves songs to a release, each an entry of its own, in one bulk
// decision.
func (r *joinRig) bulk(release func(...string) reviewCandidateDoc, songs ...string) []decided {
	r.t.Helper()
	ids := make([]string, len(songs))
	for i, n := range songs {
		ids[i] = r.entry(release(n), n)
	}
	out := make([]decided, len(songs))
	for i, o := range r.svc.Ingest.DecideReviewBulk(r.ctx, r.uc, ids, "approve") {
		if !o.OK {
			r.t.Fatalf("approving %s in a bulk: %s", songs[i], o.Error)
		}
		out[i] = decided{id: ids[i], warnings: o.Warnings}
	}
	return out
}

// told is what a decision said, but of covers.
func told(warnings []string) []string {
	return slices.DeleteFunc(slices.Clone(warnings), func(w string) bool { return strings.Contains(w, "cover") })
}

// filed fails unless songs are on one album recorded as the release, each file
// naming it.
func (r *joinRig) filed(when string, songs ...string) {
	r.t.Helper()
	r.recorded(when, approvedRelease, songs...)
	for _, n := range songs {
		if got := r.file(n, tag.MBReleaseID) + " " + r.file(n, tag.MBReleaseGroupID); got != approvedRelease+" "+approvedGroup {
			r.t.Errorf("%s, %s's file names %q", when, n, got)
		}
	}
}

// A Topic channel's songs of one album, delivered under its names into one
// folder, with no copy in the library: approved one by one or in a bulk, the
// first perhaps the day it came. While some wait none of their files is written,
// and the decisions say what is not done. The last brings the release to all of
// them, in every file, so that moved into place they are one album, which a song
// of another channel joins. Each taken back, in any order, has its own file
// again, and when none is approved any more the album is of no release.
func TestTheLastOfAFoldersSongsBringsTheReleaseToAll(t *testing.T) {
	t.Parallel()
	all := []string{"One", "Two", "Three", "Four"}
	for i := range 8 {
		first, bulk, backwards := i%2 == 1, i/2%2 == 1, i > 3
		t.Run(fmt.Sprintf("the first by itself %t, in a bulk %t, undone backwards %t", first, bulk, backwards), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			put := func(songs ...string) {
				for _, n := range songs {
					tags := delivered("Band", "Album", n)
					if n != "Three" {
						tags["LABEL"] = n + " Label"
					}
					r.put("Band Topic/Album", n, tags)
				}
				r.scan(true)
			}
			approvals, left := map[string]decided{}, all
			came := map[string]string{}
			if first {
				put("One")
				came["One"] = r.tags("One")
				approvals["One"] = r.approve(r.facted("One"), "One")
				r.quiet("the first", approvals["One"].warnings)
				left = all[1:]
			}
			put(left...)
			for _, n := range left {
				came[n] = r.tags(n)
			}
			waits := "Album: the album has songs that were not approved here, so the release is not recorded on it. Rematch the album to match them all"
			if first {
				waits = "Album" + idsOut + "not all of the album's other files name them"
			}
			if bulk {
				for i, d := range r.bulk(r.facted, left...) {
					approvals[left[i]] = d
				}
			} else {
				for i, n := range left {
					files := r.bytes(left[i+1:]...)
					approvals[n] = r.approve(r.facted(n), n)
					r.untouched(n+" approved", files)
				}
			}
			for i, n := range left {
				want := []string{waits}
				if i == len(left)-1 {
					want = nil
				}
				if got := told(approvals[n].warnings); !slices.Equal(got, want) {
					t.Errorf("approving %s said %q, want %q", n, got, want)
				}
			}
			r.filed("approved", all...)
			r.inSync("approved", all...)
			r.scan(true)
			r.filed("read again", all...)
			r.move(all...)
			r.scan(true)
			r.filed("moved into place", all...)
			r.put("Other Channel", "Bonus", delivered("Other Channel", "", "Bonus"))
			r.scan(true)
			bonus := r.approve(r.facted("Bonus"), "Bonus")
			r.quiet("the fifth", bonus.warnings)
			r.filed("a fifth approved", append([]string{"Bonus"}, all...)...)
			r.quiet("the undo of the fifth", r.undo(bonus))

			order := slices.Clone(all)
			if backwards {
				slices.Reverse(order)
			}
			for i, n := range order {
				rest := order[i+1:]
				files := r.bytes(rest...)
				r.undo(approvals[n])
				for _, when := range []string{n + " undone", n + " undone, read again"} {
					r.same(when, map[string]string{n: came[n]}, "", "")
					r.untouched(when, files)
					if len(rest) > 0 {
						r.filed(when, rest...)
					}
					r.inSync(when, order...)
					r.scan(true)
				}
			}
			r.recorded("all undone", "", all...)
			if it := r.item("One"); it.ReleaseGroupMBID != "" {
				t.Errorf("all undone, their release group is recorded as %q", it.ReleaseGroupMBID)
			}
			r.same("all undone", came, "", "")
		})
	}
}

// A rip Picard tagged, one file of it away while a channel's song is approved, or
// the server stopped between the join and the ids: the song's file names nothing,
// which is said. The next song approved brings the ids into both, and the rip is
// what it was.
func TestIDsLeftOutOfOneSongComeWithTheNext(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"a file away", "a stop"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			r.owned("CDs/Band/Album", releaseIDs, "One", "Bonus")
			songs := []string{"Two", "Three", "Four"}
			for _, n := range songs {
				r.put(n+" Channel", n, delivered(n+" Channel", "", n))
			}
			r.scan(true)
			album, files := r.album("One"), r.bytes("One", "Bonus")
			came, before := r.allTags(songs...), r.whole(album)
			away := string(r.item("Bonus").Path)
			two := r.entry(r.release("Two"), "Two")
			if how == "a file away" {
				r.must(os.Rename(away, away+".away"))
				r.scan(false)
				d, err := r.tryApprove(two)
				r.must(err)
				if got := told(d.warnings); len(got) != 1 || !strings.HasPrefix(got[0], "Album"+idsOut) {
					t.Errorf("a file away, the approval said %q", got)
				}
				r.must(os.Rename(away+".away", away))
				r.scan(true)
			} else {
				r.svc.Ingest.joinStepHook = func(what string) error {
					if what == "ids" {
						return fmt.Errorf("the server stopped")
					}
					return nil
				}
				if _, err := r.tryApprove(two); err == nil {
					t.Fatal("nothing stopped")
				}
				r.goOn()
			}
			if got := r.file("Two", tag.MBReleaseID); got != "" {
				t.Fatalf("Two's file names %q already", got)
			}
			three := r.approve(r.release("Three"), "Three")
			if how == "a stop" {
				// Two is nobody's decision yet.
				if got, want := told(three.warnings), []string{"Album" + idsOut + "not all of the album's other files name them"}; !slices.Equal(got, want) {
					t.Errorf("beside a stopped one, the approval said %q, want %q", got, want)
				}
				_, err := r.tryApprove(two)
				r.must(err)
			} else {
				r.quiet("the next", three.warnings)
			}
			r.filed("two approved", "One", "Bonus", "Two", "Three")
			four := r.approve(r.release("Four"), "Four")
			r.quiet("the last", four.warnings)
			all := []string{"One", "Bonus", "Two", "Three", "Four"}
			r.move(songs...)
			r.scan(true)
			r.filed("moved into place, read again", all...)
			r.untouched("approved", files)
			for _, d := range []decided{{id: two}, four, three} {
				r.quiet("an undo", r.undo(d))
			}
			r.scan(true)
			r.same("undone", came, album, before)
			r.untouched("undone", files)
		})
	}
}

// What an account that is no administrator can do nothing about it is not told to
// do: its rematch holds its own songs, and it moves no file.
func TestOnlyAnAdministratorIsToldWhatOnlyOneCanDo(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		library func(r *joinRig)
		words   string
		advice  string
	}{
		"songs nobody approved": {func(r *joinRig) {}, "Album: the album has songs that were not approved here, so the release is not recorded on it", ". Rematch the album to match them all"},
		"beside a rip that names nothing": {func(r *joinRig) {
			r.owned("CDs/Band/Album", nil, "One")
			r.scan(true)
			r.known("One")
		}, "Album: it stays beside the library's album of this release while other songs of its folder have its names. It joins once they are approved too",
			", or once you move it into place and rematch it"},
		"a second copy": {func(r *joinRig) { r.owned("CDs/Band/Album", releaseIDs, "M Two") },
			`Album: the library's album of this release already has "Two", so what was approved stays beside it`,
			". Delete the copies you do not want, then rematch to put the rest together"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			for _, n := range []string{"Two", "Three"} {
				r.put("Band Topic/Album", n, delivered("Band", "Album", n))
			}
			c.library(r)
			r.scan(true)
			acct, err := r.svc.Identity.CreateAccount(r.ctx, AccountCreate{Username: "sam", Password: "correct-horse", UploadEnabled: true})
			r.must(err)
			sam, err := r.svc.Grants.UserCtxFor(r.ctx, acct.User)
			r.must(err)
			e, _ := r.row(r.entry(r.release("Two"), "Two"))
			sentInBy(t, r.ctx, r.svc, &e, sam)
			d, err := r.tryApprove(e.ID)
			r.must(err)
			if got := told(d.warnings); !slices.Contains(got, c.words+c.advice) {
				t.Errorf("the administrator was told %q, want %q", got, c.words+c.advice)
			}
			if got := told(detailOf(t, r.ctx, r.svc, sam, e.ID).Warnings); !slices.Contains(got, c.words) {
				t.Errorf("the uploader was told %q, want %q", got, c.words)
			}
		})
	}
}

// One of a folder's songs is never approved, a live version say, so the other
// waits beside a rip that names nothing. Moved into place and matched again, as
// the decision says, it joins.
func TestASongMovedIntoPlaceJoinsWithoutItsFolder(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.owned("CDs/Band/Album", nil, "One")
	for _, n := range []string{"Two", "Late"} {
		r.put("Band Topic/Album", n, delivered("Band", "Album", n))
	}
	r.scan(true)
	album := r.known("One")
	r.approve(r.release("Two"), "Two")
	r.on("approved", album, map[string]bool{"One": true, "Two": false, "Late": false})
	r.move("Two")
	r.scan(true)
	r.approve(r.release("Two"), "Two")
	r.on("moved into place and matched again", album, map[string]bool{"One": true, "Two": true, "Late": false})
}

// A rip with one song gone from disk, approved: no id goes into its files, which
// is one thing to say, once.
func TestAMissingFileIsSaidOnce(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	songs := []string{"One", "Two", "Three", "Four"}
	r.owned("CDs/Band/Album", nil, append([]string{"Bonus"}, songs...)...)
	r.scan(true)
	r.must(os.Remove(string(r.item("Bonus").Path)))
	r.scan(false)
	got := told(r.approve(r.facted(songs...), songs...).warnings)
	if len(got) != 1 || !strings.HasPrefix(got[0], "Album"+idsOut) || !strings.Contains(got[0], "Bonus.flac is not on disk") {
		t.Errorf("the approval said %q, want the missing file named once", got)
	}
	r.recorded("approved", approvedRelease, songs...)
	for _, n := range songs {
		if r.file(n, tag.Barcode) == "" {
			t.Errorf("%s's file has no barcode", n)
		}
	}
}

// An upload of an album the library has two songs of, its files in the album's
// own folder and in another: each sentence names the songs it is true of.
func TestCopiesInTwoFoldersAreEachSaidRightly(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.owned("Band/Album (2001)", nil, "M One", "M Two")
	r.scan(true)
	album := r.known("M One")
	songs := []string{"One", "Two", "Three", "Four"}
	for i, n := range songs {
		r.put([]string{"Band/Album (2001)", "Upload/Album"}[i%2], n, delivered("Channel", "Hits", n))
	}
	r.scan(true)
	d := r.approve(r.facted(songs...), songs...)
	r.on("approved", album, map[string]bool{"One": true, "Three": true, "Two": false, "Four": false})
	want := []string{
		`Album: the library's album of this release already has "Two", so "Two" and "Four" stay beside it. Delete the copies you do not want, then rematch to put the rest together`,
		`Album: the library's album of this release already has "One", and what was approved is on it too, as its names and folder are the album's. So the album has the song twice until you delete one of the copies`,
	}
	got := slices.DeleteFunc(told(d.warnings), func(w string) bool {
		return strings.HasPrefix(w, "Album"+idsOut) || strings.Contains(w, "release group")
	})
	if !slices.Equal(got, want) {
		t.Errorf("the approval said\n%q\nwant\n%q", got, want)
	}
}

// A rip somebody approved, one file of it gone, which a channel's song joined
// since: taken back, its songs are on the album of the release still, by their
// own names, and the undo says so.
func TestAnUndoSaysThatAnAlbumStaysTheReleases(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	songs := []string{"One", "Two", "Three"}
	r.owned("CDs/Band/Album", nil, append([]string{"Four"}, songs...)...)
	r.put("Channel", "Bonus", delivered("Channel", "", "Bonus"))
	r.scan(true)
	r.must(os.Remove(string(r.item("Four").Path)))
	r.scan(true)
	came := r.allTags(append([]string{"Bonus"}, songs...)...)
	d := r.approve(r.facted(songs...), songs...)
	bonus := r.approve(r.facted("Bonus"), "Bonus")
	want := "Album: 3 of the songs stay on the album, where their own names and folder put them"
	if got := r.undo(d); !slices.Equal(got, []string{want}) {
		t.Errorf("the undo said %q, want %q", got, want)
	}
	r.recorded("undone", approvedRelease, append([]string{"Bonus"}, songs...)...)
	r.undo(bonus)
	r.scan(true)
	r.recorded("both undone", "", songs...)
	r.same("both undone", came, "", "")
}

// One of a folder's songs approved twice to one release that has no label, its
// own file naming one, or another's that waits: neither approval takes the label
// out of the file or, once both are undone, leaves the other's in it.
func TestASongApprovedTwiceKeepsWhatItsFileSaid(t *testing.T) {
	t.Parallel()
	for _, whose := range []string{"Two", "Three"} {
		t.Run(whose+" names a label", func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			put := func(n string) {
				tags := delivered("Band", "Album", n)
				if n == whose {
					tags["LABEL"] = "Own Label"
				}
				if whose == "Two" {
					// The album is the first approval's, which found no label.
					delete(tags, "ALBUM")
				}
				r.put("Band Topic/Album", n, tags)
			}
			put("Two")
			r.scan(false)
			came := r.allTags("Two")
			first := r.approve(r.release("Two"), "Two")
			put("Three")
			r.scan(whose == "Three")
			second := r.approve(r.release("Two"), "Two")
			if got := r.file("Two", tag.Label); whose == "Two" && got != "Own Label" {
				t.Errorf("approved twice, its file has the label %q", got)
			}
			r.quiet("the second undone", r.undo(second))
			r.filed("the second undone", "Two")
			r.undo(first)
			r.scan(true)
			r.same("undone", came, "", "")
		})
	}
}

// A folder's songs approved one by one beside a rip whose files name nothing,
// one of them before the others came: a fold of the folder is all that holds
// them on the rip's album, and led the later ones there by itself. Taken back in
// any order they stay while one that is approved rests on it, which is said of
// one that was not there before its approval, and leave together with the last. A
// person's own fold into the album stays.
func TestAFoldersSongsLeaveARipThatNamesNothingTogether(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{{"Two", "Three", "Four"}, {"Four", "Three", "Two"}, {"Three", "Two", "Four"}} {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			r.owned("CDs/Band/Album", nil, "One")
			r.owned("CDs/Band/Disc", tagSet{"ALBUM": "Album, Disc 2"}, "Bonus")
			r.scan(true)
			_, err := r.svc.Health.MergeDuplicates(r.ctx, r.uc, "album", string(r.album("One")), []string{string(r.album("Bonus"))})
			r.must(err)
			album := r.known("One")
			approvals := map[string]decided{}
			r.put("Band Topic/Album", "Two", delivered("Band", "Album", "Two"))
			r.scan(true)
			came := r.allTags("Two")
			before, files := r.whole(album), r.bytes("One", "Bonus")
			approvals["Two"] = r.approve(r.release("Two"), "Two")
			for _, n := range []string{"Three", "Four"} {
				r.put("Band Topic/Album", n, delivered("Band", "Album", n))
			}
			r.scan(true)
			for _, n := range []string{"Three", "Four"} {
				came[n] = r.tags(n)
				approvals[n] = r.approve(r.release(n), n)
			}
			all := map[string]bool{"One": true, "Bonus": true, "Two": true, "Three": true, "Four": true}
			r.on("approved", album, all)
			for i, n := range order {
				var want []string
				if i < 2 && n == "Two" {
					want = []string{r.name(n) + ": it stays on the album, where its own names and folder put it"}
				} else if i == 2 {
					all = map[string]bool{"One": true, "Bonus": true, "Two": false, "Three": false, "Four": false}
				}
				if said := r.undo(approvals[n]); !slices.Equal(said, want) {
					t.Errorf("undoing %s said %q, want %q", n, said, want)
				}
				r.on(n+" undone", album, all)
				r.same(n+" undone", map[string]string{n: came[n]}, "", "")
			}
			r.recorded("all undone", "", order...)
			r.untouched("all undone", files)
			if got := r.whole(album); got != before {
				t.Errorf("all undone, the rip's album reads\n%swant\n%s", got, before)
			}
		})
	}
}

// name is a song's file name.
func (r *joinRig) name(song string) string { return filepath.Base(string(r.item(song).Path)) }

// Somebody set a cover on a delivered album, one of whose two songs is approved.
// Another channel's song makes the release's album meanwhile, so the second
// brings both there. Taken back, the two have their album again with its cover.
func TestAFoldersAlbumThatWentHasItsCoverAgain(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	songs := []string{"Two", "Three"}
	for _, n := range songs {
		r.put("Band Topic/Album", n, delivered("Band", "Album", n))
	}
	r.put("Other Channel", "Bonus", delivered("Other Channel", "", "Bonus"))
	r.scan(true)
	came := r.allTags(songs...)
	_, err := r.svc.Editor.SetEntityArtwork(r.ctx, r.uc, "album", apiPID(PrefixAlbum, r.album("Two")), "front", coverImage(t, 700, 700, 90, true), false)
	r.must(err)
	own, err := r.svc.Ingest.albumFront(r.ctx, r.album("Two"))
	r.must(err)
	two := r.approve(r.release("Two"), "Two")
	r.approve(r.release("Bonus"), "Bonus")
	three := r.approve(r.release("Three"), "Three")
	r.quiet("the last", three.warnings)
	r.filed("all approved", "Two", "Three", "Bonus")
	r.undo(three)
	r.undo(two)
	r.scan(true)
	r.same("undone", came, "", "")
	if r.album("Two") != r.album("Three") {
		t.Fatal("one album came back as two")
	}
	if got, err := r.svc.Ingest.albumFront(r.ctx, r.album("Two")); err != nil || got.Applied != own.Applied {
		t.Errorf("undone, the album's cover is %+v (%v), want %+v", got, err, own)
	}
	r.filed("the other channel's", "Bonus")
}
