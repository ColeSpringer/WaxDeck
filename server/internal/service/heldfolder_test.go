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

const idsOut = ": the release's MusicBrainz ids are not in the files of what was approved: "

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
// first perhaps the day it came. While some wait none of their files is written.
// Where the first came alone it has the release, which each of the others takes as it
// is approved. Else the decisions say what is not done, and the last brings the
// release to all of
// them, in every file. Moved into place they are one album, which a song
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
			waits := []string{"Album: the album has songs that were not approved here, so the release is not recorded on it. Rematch the album to match them all"}
			if first {
				waits = nil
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
				want := waits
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
						r.inSync(when, rest...)
					} else {
						r.inSync(when, order...)
					}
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

// A rip Picard tagged, one file of it away while a channel's song is approved: the
// song's file has the ids all the same, with nothing to say, and the next one's too.
// The rip is what it was.
func TestAFileOfTheRipThatIsAwayKeepsNoIDsOut(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.owned("CDs/Band/Album", releaseIDs, "One", "Bonus")
	songs := []string{"Two", "Three"}
	for _, n := range songs {
		r.put(n+" Channel", n, delivered(n+" Channel", "", n))
	}
	r.scan(true)
	album, files := r.album("One"), r.bytes("One", "Bonus")
	came, before := r.allTags(songs...), r.whole(album)
	away := string(r.item("Bonus").Path)
	r.must(os.Rename(away, away+".away"))
	r.scan(false)
	two := r.approve(r.release("Two"), "Two")
	r.quiet("a file away, the approval", two.warnings)
	r.filed("a file away", "One", "Two")
	r.must(os.Rename(away+".away", away))
	r.scan(true)
	three := r.approve(r.release("Three"), "Three")
	r.quiet("the next", three.warnings)
	r.move(songs...)
	r.scan(true)
	r.filed("moved into place, read again", "One", "Bonus", "Two", "Three")
	r.untouched("approved", files)
	for _, d := range []decided{two, three} {
		r.quiet("an undo", r.undo(d))
	}
	r.scan(true)
	r.same("undone", came, album, before)
	r.untouched("undone", files)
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

// One of a folder's songs is never approved, a live version say. The other joins a
// rip that names nothing without it, and stays there matched again and moved into
// place.
func TestASongJoinsWithoutItsFolder(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.owned("CDs/Band/Album", nil, "One")
	for _, n := range []string{"Two", "Late"} {
		r.put("Band Topic/Album", n, delivered("Band", "Album", n))
	}
	r.scan(true)
	album, want := r.known("One"), map[string]bool{"One": true, "Two": true, "Late": false}
	r.approve(r.release("Two"), "Two")
	r.on("approved", album, want)
	r.approve(r.release("Two"), "Two")
	r.on("matched again", album, want)
	r.move("Two")
	r.on("moved into place", album, want)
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
// one of them before the others came: each joins the rip's album by itself, and
// taken back in any order leaves it by itself. A person's own merge into the album
// stays.
func TestAFoldersSongsLeaveARipThatNamesNothingOneByOne(t *testing.T) {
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
			on := map[string]bool{"One": true, "Bonus": true, "Two": true, "Three": false, "Four": false}
			for _, n := range []string{"Three", "Four"} {
				r.on(n+" waits", album, on)
				came[n] = r.tags(n)
				approvals[n] = r.approve(r.release(n), n)
				on[n] = true
			}
			r.on("approved", album, on)
			for _, n := range order {
				r.quiet("undoing "+n, r.undo(approvals[n]))
				on[n] = false
				r.on(n+" undone", album, on)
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
