package service

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// joinRig is a library of tagged files under a server that approves matches
// and takes them back, each song by the name its file was put under.
type joinRig struct {
	t      *testing.T
	ctx    context.Context
	svc    *Library
	uc     *UserCtx
	root   string
	covers *fakeReleaseCovers
	pid    map[string]model.PID
}

type tagSet = map[string]string

func newJoinRig(t *testing.T) *joinRig {
	t.Helper()
	r := &joinRig{t: t, pid: map[string]model.PID{}, covers: &fakeReleaseCovers{}}
	r.ctx, r.svc, r.uc = openEnrichFixture(t, func(c *Config) {
		c.ReleaseCovers = r.covers
		c.Roots[0].Managed = true
		r.root = c.Roots[0].Path
	})
	return r
}

func (r *joinRig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *joinRig) put(dir, name string, tags tagSet) {
	r.t.Helper()
	src := flacTagged(r.t, name, tags)
	r.must(os.MkdirAll(filepath.Join(r.root, dir), 0o755))
	r.must(os.Rename(src, filepath.Join(r.root, dir, name+".flac")))
}

// scan reads the library, with again every file anew, as "Re-read unchanged
// files" does.
func (r *joinRig) scan(again bool) {
	r.t.Helper()
	_, err := r.svc.lib.Scan(r.ctx, waxbin.ScanRequest{Force: again, ReResolve: again})
	r.must(err)
	items, err := r.svc.lib.Query(r.ctx, query.New(query.EntityItems).Build(), "")
	r.must(err)
	for _, it := range items {
		if name := strings.TrimSuffix(filepath.Base(string(it.Path)), ".flac"); r.pid[name] == "" {
			r.pid[name] = it.PID
		}
	}
}

func (r *joinRig) item(name string) *model.ItemView {
	r.t.Helper()
	it, err := r.svc.lib.Get(r.ctx, r.pid[name])
	r.must(err)
	return it
}

func (r *joinRig) album(name string) model.PID { return r.item(name).AlbumPID }

// file is a tag of a song's file, its values joined.
func (r *joinRig) file(name string, key tag.Key) string {
	r.t.Helper()
	return strings.Join(fileTags(r.t, string(r.item(name).Path), key), "|")
}

var (
	joinedNames = []tag.Key{tag.Title, tag.Artist, tag.Album, tag.AlbumArtist, tag.RecordingDate, "TRACKNUMBER", "DISCNUMBER"}
	joinedFacts = []tag.Key{tag.MBReleaseID, tag.MBReleaseGroupID, tag.Barcode, tag.Label, tag.CatalogNumber, "RELEASECOUNTRY"}
)

// tags is what a song's file says of itself and its album.
func (r *joinRig) tags(name string) string {
	r.t.Helper()
	return r.said(name, joinedNames) + r.facts(name)
}

// facts is what a song's file says of the release.
func (r *joinRig) facts(name string) string { return r.said(name, joinedFacts) }

func (r *joinRig) said(name string, keys []tag.Key) string {
	var out strings.Builder
	for _, k := range keys {
		if v := r.file(name, k); v != "" {
			fmt.Fprintf(&out, "%s=%s\n", k, v)
		}
	}
	return out.String()
}

// whole is an album and its group as a person sees them, with where each value
// came from.
func (r *joinRig) whole(album model.PID) string {
	r.t.Helper()
	al, err := r.svc.lib.EntityByPID(r.ctx, read.EntityAlbum, album)
	r.must(err)
	rg, err := r.svc.lib.EntityByPID(r.ctx, read.EntityReleaseGroup, al.ReleaseGroupPID)
	r.must(err)
	out := fmt.Sprintf("%s %s of %d by %s\n in group %s %s by %s\n", al.PID, al.Name, al.Year, al.ArtistPID, rg.PID, rg.Name, rg.ArtistPID)
	for _, e := range []struct {
		et  model.MergeEntity
		pid model.PID
	}{{model.MergeAlbum, al.PID}, {model.MergeReleaseGroup, rg.PID}} {
		facts, err := r.svc.Ingest.entityFacts(r.ctx, e.et, e.pid)
		r.must(err)
		for _, f := range slices.Sorted(maps.Keys(facts)) {
			out += fmt.Sprintf(" %s.%s %q %s %s locked %t\n", e.et, f, facts[f].Value, facts[f].Source, facts[f].Provider, facts[f].Locked)
		}
	}
	return out
}

// trackNumbers is where the release has each song.
var trackNumbers = map[string]int{"One": 1, "Two": 2, "Three": 3, "Four": 4, "Gone": 5, "Bonus": 6, "Late": 7, "Five": 9}

// release is "Album" by "Band" of 2001, with the songs named on it.
func (r *joinRig) release(songs ...string) reviewCandidateDoc {
	c := reviewCandidateDoc{
		MBID: approvedRelease, ReleaseGroupMBID: approvedGroup, Title: "Album", Artist: "Band", Year: 2001,
		MediaCount: 1, TrackCount: len(songs), SimilarityPct: 97,
	}
	for i, s := range songs {
		c.Pairings = append(c.Pairings, reviewPairingDoc{TrackIndex: i, Position: trackNumbers[s], Disc: 1, Title: s})
	}
	return c
}

// decided is an approval's entry and what it said.
type decided struct {
	id       string
	warnings []string
}

// entry opens an entry over songs, offering cand.
func (r *joinRig) entry(cand reviewCandidateDoc, songs ...string) string {
	r.t.Helper()
	items := make([]*model.ItemView, len(songs))
	for i, s := range songs {
		items[i] = r.item(s)
	}
	return pendingMatch(r.t, r.ctx, r.svc, cand, items...).ID
}

func (r *joinRig) approve(cand reviewCandidateDoc, songs ...string) decided {
	r.t.Helper()
	d, err := r.tryApprove(r.entry(cand, songs...))
	r.must(err)
	return d
}

func (r *joinRig) tryApprove(id string) (decided, error) {
	r.t.Helper()
	_, said, err := r.svc.Ingest.DecideReviewEntry(r.ctx, r.uc, id, "approve", "", "", nil)
	return decided{id: id, warnings: said.Warnings}, err
}

func (r *joinRig) undo(d decided) []string {
	r.t.Helper()
	warnings, err := r.tryUndo(d)
	r.must(err)
	return warnings
}

func (r *joinRig) tryUndo(d decided) ([]string, error) {
	r.t.Helper()
	_, said, err := r.svc.Ingest.RevertReviewEntry(r.ctx, r.uc, d.id)
	return said.Warnings, err
}

// quiet fails where a decision or its undo had anything to say but of a cover.
func (r *joinRig) quiet(what string, warnings []string) {
	r.t.Helper()
	for _, w := range warnings {
		if !strings.Contains(w, "cover") {
			r.t.Errorf("%s said %q", what, w)
		}
	}
}

// move is "Move into place" of songs.
func (r *joinRig) move(names ...string) {
	r.t.Helper()
	pids := make([]string, 0, len(names))
	for _, n := range names {
		pids = append(pids, string(r.pid[n]))
	}
	_, err := r.svc.lib.Organize(r.ctx, query.New(query.EntityItems).WhereNode(inSet("pid", pids)).Build(), waxbin.OrganizeOptions{})
	r.must(err)
}

// on fails unless each of songs is on album, or is not, once every file was
// read again.
func (r *joinRig) on(step string, album model.PID, want map[string]bool) {
	r.t.Helper()
	check := func(when string) {
		r.t.Helper()
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if got := r.album(name) == album; got != want[name] {
				r.t.Fatalf("%s%s: %s is on the album = %t, want %t", step, when, name, got, want[name])
			}
		}
	}
	check("")
	r.scan(true)
	check(", read again")
}

// delivered is a song as its channel's download has it.
func delivered(artist, album, song string) tagSet {
	tags := tagSet{"TITLE": "Band - " + song + " (Video)", "ARTIST": artist, "ALBUMARTIST": artist}
	if album != "" {
		tags["ALBUM"] = album
	}
	return tags
}

// ripped is a song of the release as the library's own copy has it.
func ripped(song string) tagSet {
	return tagSet{"TITLE": song, "ARTIST": "Band", "ALBUMARTIST": "Band", "ALBUM": "Album", "DATE": "2001",
		"TRACKNUMBER": fmt.Sprint(trackNumbers[song]), "DISCNUMBER": "1"}
}

// heldHow is where the album the library has lies, and what holds its ids.
type heldHow struct {
	place  string // "in place", "elsewhere", or in place and "by id", as Picard writes both into its files
	byPass bool   // its ids are the nightly pass's, which locks none
}

// held puts "One" on an album recorded as the release.
func (r *joinRig) held(how heldHow, more ...tagSet) model.PID {
	r.t.Helper()
	dir, tags := "Band/Album (2001)", ripped("One")
	if how.place == "elsewhere" {
		dir = "First Channel/Album"
	}
	if how.place == "by id" {
		tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"] = approvedRelease, approvedGroup
	}
	for _, m := range more {
		maps.Copy(tags, m)
	}
	r.put(dir, "One", tags)
	r.scan(false)
	if how.place != "by id" {
		r.identify(model.MergeAlbum, r.album("One"), approvedRelease, how.byPass)
		r.identify(model.MergeReleaseGroup, r.item("One").ReleaseGroupPID, approvedGroup, how.byPass)
	}
	return r.album("One")
}

// identify records an id as an approval does, or as the nightly pass does.
func (r *joinRig) identify(et model.MergeEntity, pid model.PID, id string, byPass bool) {
	r.t.Helper()
	r.setFacts(et, pid, tagSet{"mbid": id}, !byPass, model.SourceEnrichment)
}

func (r *joinRig) setFacts(et model.MergeEntity, pid model.PID, facts tagSet, locked bool, by model.ProvenanceSource) {
	r.t.Helper()
	opts := waxbin.EntityEditOptions{Lock: model.LockOf(locked), Force: true, Source: by, WriteBack: true}
	if by == model.SourceEnrichment {
		opts.Provider = reviewMatchProvider
	}
	_, err := r.svc.lib.EditEntity(r.ctx, et, pid, facts, opts)
	r.must(err)
}

var joinPlaces = []string{"in place", "elsewhere", "by id"}

// eachHeld runs do over where the library's own copy lies and what holds its
// ids.
func eachHeld(t *testing.T, do func(t *testing.T, how heldHow)) {
	for _, place := range joinPlaces {
		for _, byPass := range []bool{false, true} {
			if place == "by id" && byPass {
				continue
			}
			t.Run(fmt.Sprintf("%s, by the pass %t", place, byPass), func(t *testing.T) {
				t.Parallel()
				do(t, heldHow{place: place, byPass: byPass})
			})
		}
	}
}

// Two channels' downloads of one album, approved minutes apart: one album, with
// the release's ids in both files, wherever "Move into place" then puts them.
func TestTwoSongsApprovedToOneReleaseShareAnAlbum(t *testing.T) {
	t.Parallel()
	for _, album := range []string{"", "Channel Hits"} {
		t.Run("delivered on "+cmp.Or(album, "no album"), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			r.put("First Channel/Uploads", "One", delivered("First Channel", album, "One"))
			r.put("Second Channel/Uploads", "Two", delivered("Second Channel", album, "Two"))
			r.scan(false)
			r.quiet("the first approval", r.approve(r.release("One"), "One").warnings)
			first := r.album("One")
			before := r.whole(first)
			r.quiet("the second approval", r.approve(r.release("Two"), "Two").warnings)
			both := map[string]bool{"One": true, "Two": true}
			r.on("approved", first, both)
			for _, n := range []string{"One", "Two"} {
				if got, want := r.facts(n), fmt.Sprintf("%s=%s\n%s=%s\n", tag.MBReleaseID, approvedRelease, tag.MBReleaseGroupID, approvedGroup); got != want {
					t.Errorf("%s's file names %q, want the two ids", n, got)
				}
				if it := r.item(n); it.Title != n || it.Album != "Album" || it.AlbumArtist != "Band" {
					t.Errorf("%s reads %q on %q by %q", n, it.Title, it.Album, it.AlbumArtist)
				}
			}
			if got := r.whole(first); got != before {
				t.Errorf("the album reads\n%swant\n%s", got, before)
			}
			r.move("Two")
			r.on("moved into place", first, both)
		})
	}
}

// A song from a channel joins the library's own copy of its release and is
// taken off it again: the song and its file as they were, and the album too.
func TestRevertTakesATrackOffTheAlbumItJoined(t *testing.T) {
	t.Parallel()
	eachHeld(t, func(t *testing.T, how heldHow) {
		for _, old := range []tagSet{delivered("Channel", "Channel Hits", "Two"), delivered("Channel", "", "Two"), delivered("Band", "Album", "Two")} {
			for _, moved := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s by %s, moved %t", cmp.Or(old["ALBUM"], "no album"), old["ARTIST"], moved), func(t *testing.T) {
					r := newJoinRig(t)
					album := r.held(how)
					r.put("Channel/Two", "Two", old)
					r.scan(true)
					before, tags := r.whole(album), r.tags("Two")
					d := r.approve(r.release("Two"), "Two")
					r.quiet("the approval", d.warnings)
					r.on("approved", album, map[string]bool{"One": true, "Two": true})
					if moved {
						r.move("Two")
						r.on("moved into place", album, map[string]bool{"One": true, "Two": true})
					}
					said := r.undo(d)
					// By its own names and folder it is the album's then.
					stays := how.place == "in place" && moved && old["ALBUM"] == "Album"
					if stays {
						if want := ": it stays on the album, where its own names and folder put it"; len(said) != 1 || !strings.HasSuffix(said[0], want) {
							t.Errorf("the undo said %q, want its file and %q", said, want)
						}
					} else {
						r.quiet("the undo", said)
						r.on("undone", album, map[string]bool{"One": true, "Two": false})
						if got := r.tags("Two"); got != tags {
							t.Errorf("its file says\n%swant\n%s", got, tags)
						}
						if it := r.item("Two"); it.AlbumMBID != "" {
							t.Errorf("its own album is recorded as %q", it.AlbumMBID)
						}
					}
					if got := r.whole(album); got != before {
						t.Errorf("the album reads\n%swant\n%s", got, before)
					}
				})
			}
		}
	})
}

// The library's files name two album artists, one tag each, as some taggers
// write them. A song that joins takes the first, which files it alike, and the two
// stay the artists they are: no third is made of both their names.
func TestASongThatJoinsAnAlbumOfTwoArtistsMakesNoThird(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.put("Nina/Album (2001)", "One", ripped("One"))
	path := filepath.Join(r.root, "Nina/Album (2001)", "One.flac")
	doc, err := waxlabel.ParseFile(r.ctx, path)
	r.must(err)
	plan, err := doc.Edit().Set(tag.AlbumArtist, "Nina", "Hal").Prepare()
	r.must(err)
	_, _, err = plan.Execute(r.ctx, waxlabel.SaveBack())
	r.must(err)
	r.put("Channel/Two", "Two", delivered("Channel", "", "Two"))
	r.scan(false)
	r.identify(model.MergeAlbum, r.album("One"), approvedRelease, false)
	r.approve(r.release("Two"), "Two")
	r.on("approved", r.album("One"), map[string]bool{"One": true, "Two": true})
	credits, err := r.svc.lib.Credits(r.ctx, r.pid["Two"])
	r.must(err)
	if got := creditNames(credits, model.RoleAlbumArtist); !slices.Equal(got, []string{"Nina"}) {
		t.Errorf("the song's album artists = %q, want the album's first", got)
	}
}

// Three channels' songs of one album approved in one go.
func TestBulkApprovalKeepsOneAlbum(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	songs := []string{"One", "Two", "Three"}
	for _, n := range songs {
		r.put(n+" Channel", n, delivered(n+" Channel", "", n))
	}
	r.scan(false)
	var ids []string
	for _, n := range songs {
		ids = append(ids, r.entry(r.release(n), n))
	}
	for i, o := range r.svc.Ingest.DecideReviewBulk(r.ctx, r.uc, ids, "approve") {
		if !o.OK {
			t.Fatalf("entry %d: %s %s", i, o.Code, o.Error)
		}
		r.quiet("the approval", o.Warnings)
	}
	r.on("approved", r.album("One"), map[string]bool{"One": true, "Two": true, "Three": true})
}

// Two songs of one channel's folder, approved one after the other to a release
// the library has elsewhere: the second gets there through the first one's
// fold, and its file has the ids too. Undoing either leaves the other.
func TestASecondSongFromOneFolderJoinsToo(t *testing.T) {
	t.Parallel()
	for _, delivery := range []string{"", "Channel Hits"} {
		for _, undone := range []string{"Two", "Three"} {
			t.Run(fmt.Sprintf("on %q, %s undone", delivery, undone), func(t *testing.T) {
				t.Parallel()
				r := newJoinRig(t)
				album := r.held(heldHow{place: "elsewhere"})
				approvals, tags := map[string]decided{}, map[string]string{}
				for _, n := range []string{"Two", "Three"} {
					r.put("Channel/Uploads", n, delivered("Channel", delivery, n))
				}
				r.scan(true)
				before := r.whole(album)
				for _, n := range []string{"Two", "Three"} {
					tags[n] = r.tags(n)
					approvals[n] = r.approve(r.release(n), n)
					r.quiet("the approval of "+n, approvals[n].warnings)
					if got := r.file(n, tag.MBReleaseID); got != approvedRelease {
						t.Errorf("%s's file names the release %q", n, got)
					}
				}
				want := map[string]bool{"One": true, "Two": true, "Three": true}
				r.on("approved", album, want)
				r.quiet("the undo", r.undo(approvals[undone]))
				want[undone] = false
				r.on("undone", album, want)
				if got := r.tags(undone); got != tags[undone] {
					t.Errorf("its file says\n%swant\n%s", got, tags[undone])
				}
				if got := r.whole(album); got != before {
					t.Errorf("the album reads\n%swant\n%s", got, before)
				}
			})
		}
	}
}

// A Topic channel's songs of one album, each an entry of its own and delivered
// under the release's names, with the owner's copy in another folder: each
// joins it alone, and comes back alone, in either order.
func TestTwoEntriesOfOneDeliveredAlbumBothJoin(t *testing.T) {
	t.Parallel()
	eachHeld(t, func(t *testing.T, how heldHow) {
		for _, first := range []string{"Two", "Three"} {
			t.Run(first+" undone first", func(t *testing.T) {
				r := newJoinRig(t)
				album := r.held(how)
				for _, n := range []string{"Two", "Three"} {
					r.put("Band Topic/Album", n, delivered("Band", "Album", n))
				}
				r.scan(true)
				if r.album("Two") != r.album("Three") || r.album("Two") == album {
					t.Fatal("they did not begin on one album of their own")
				}
				before, tags, approvals := r.whole(album), map[string]string{}, map[string]decided{}
				want := map[string]bool{"One": true, "Two": false, "Three": false}
				for _, n := range []string{"Two", "Three"} {
					tags[n] = r.tags(n)
					approvals[n] = r.approve(r.release(n), n)
					r.quiet("the approval of "+n, approvals[n].warnings)
					want[n] = true
					r.on(n+" approved", album, want)
					if it := r.item(n); it.Album != "Album" {
						t.Errorf("%s is on %q", n, it.Album)
					}
				}
				if got := r.whole(album); got != before {
					t.Errorf("joined, the album reads\n%swant\n%s", got, before)
				}
				second := map[string]string{"Two": "Three", "Three": "Two"}[first]
				for _, n := range []string{first, second} {
					r.quiet("the undo of "+n, r.undo(approvals[n]))
					want[n] = false
					r.on(n+" undone", album, want)
					// Their group is the album's, so approving the first wrote its
					// id into the second one's file too, which goes with the first.
					bare := strings.ReplaceAll(tags[n], fmt.Sprintf("%s=%s\n", tag.MBReleaseGroupID, approvedGroup), "")
					if got := r.tags(n); got != tags[n] && got != bare {
						t.Errorf("%s's file says\n%swant\n%s", n, got, tags[n])
					}
				}
				if r.album("Two") != r.album("Three") {
					t.Error("one album came back as two")
				}
				if got := r.whole(album); got != before {
					t.Errorf("undone, the album reads\n%swant\n%s", got, before)
				}
			})
		}
	})
}

// Two songs of one release approved at once: the second finds the album the
// first made.
func TestTwoApprovalsAtOnceShareAnAlbum(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.put("First Channel", "One", delivered("First Channel", "", "One"))
	r.put("Second Channel", "Two", delivered("Second Channel", "", "Two"))
	r.scan(false)
	var wg sync.WaitGroup
	for _, n := range []string{"One", "Two"} {
		id := r.entry(r.release(n), n)
		wg.Go(func() {
			if _, err := r.tryApprove(id); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	r.on("approved", r.album("One"), map[string]bool{"One": true, "Two": true})
}

// One song from YouTube, then the whole album uploaded: the album has the song,
// and a second copy would be listed twice. The approval says which it has. With
// that copy deleted, a rematch puts the rest together.
func TestAnAlbumWithASongAlreadyIsNotJoinedAndSaysSo(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.put("Channel", "One", delivered("Channel", "", "One"))
	r.scan(false)
	r.approve(r.release("One"), "One")
	album := r.album("One")
	for _, n := range []string{"Other One", "Two"} {
		tags := ripped(strings.TrimPrefix(n, "Other "))
		tags["ALBUMARTIST"] = "The Band"
		r.put("Upload/Album", n, tags)
	}
	r.scan(true)
	cand := r.release("One", "Two")
	d := r.approve(cand, "Other One", "Two")
	want := `Album: the library's album of this release already has "One", so what was approved stays beside it. ` +
		"Delete the copies you do not want, then rematch to put the rest together"
	if n := slices.Index(d.warnings, want); n < 0 {
		t.Errorf("the approval said %q, want %q", d.warnings, want)
	}
	r.on("approved", album, map[string]bool{"One": true, "Other One": false, "Two": false})
	if it := r.item("Two"); it.AlbumMBID != "" || it.AlbumPID != r.album("Other One") {
		t.Errorf("the upload is on %s recorded as %q, want one album recorded as none", it.AlbumPID, it.AlbumMBID)
	}
	plan, err := r.svc.lib.PlanDeletePIDs(r.ctx, []model.PID{r.pid["One"]}, model.DeletePermanent)
	r.must(err)
	_, err = r.svc.lib.ApplyDelete(r.ctx, plan)
	r.must(err)
	r.quiet("the rematch", r.approve(cand, "Other One", "Two").warnings)
	if a, b := r.item("Other One"), r.item("Two"); a.AlbumPID != b.AlbumPID || a.AlbumMBID != approvedRelease {
		t.Errorf("rematched, they are on %s and %s, recorded as %q", a.AlbumPID, b.AlbumPID, a.AlbumMBID)
	}
}

// The matcher looked before a person approved the other copy of the song, and
// applies after: it leaves the entry to somebody, with nothing written.
func TestAnUnseenApprovalOfASongTheAlbumHasWaits(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.put("First Channel", "One", delivered("First Channel", "", "One"))
	r.put("Second Channel", "Again", delivered("Second Channel", "", "One"))
	r.scan(false)
	id := r.entry(r.release("One"), "Again")
	r.approve(r.release("One"), "One")
	tags := r.tags("Again")
	e, payload := r.row(id)
	r.svc.Ingest.applyClaimed(r.ctx, &e, &payload, approvedRelease, false)
	if e, _ = r.row(id); e.Status != reviewPending || e.Snapshot != "" {
		t.Errorf("the entry is %s with snapshot %q, want it waiting", e.Status, e.Snapshot)
	}
	if got := r.tags("Again"); got != tags {
		t.Errorf("its file says\n%swant\n%s", got, tags)
	}
	if _, err := r.tryApprove(id); err != nil {
		t.Errorf("a person's own approval: %v", err)
	}
}

// An album uploaded under the release's own names with a bonus track the match
// pairs with nothing: it goes along with the rest, and comes back with them.
func TestUndoCoversTheSongsTheMatchLeftOut(t *testing.T) {
	t.Parallel()
	eachHeld(t, func(t *testing.T, how heldHow) {
		for _, title := range []string{"Album", "Album (Bonus Edition)"} {
			t.Run(title, func(t *testing.T) {
				r := newJoinRig(t)
				album := r.held(how)
				songs := []string{"Two", "Three", "Bonus"}
				for _, n := range songs {
					r.put("Upload/Album", n, delivered("Band", title, n))
				}
				r.scan(true)
				before, tags := r.whole(album), map[string]string{}
				for _, n := range songs {
					tags[n] = r.tags(n)
				}
				cand := r.release("Two", "Three")
				d := r.approve(cand, songs...)
				r.quiet("the approval", d.warnings)
				r.on("approved", album, map[string]bool{"One": true, "Two": true, "Three": true, "Bonus": title == "Album"})
				r.quiet("the undo", r.undo(d))
				r.on("undone", album, map[string]bool{"One": true, "Two": false, "Three": false, "Bonus": false})
				for _, n := range songs {
					if got := r.tags(n); got != tags[n] {
						t.Errorf("%s's file says\n%swant\n%s", n, got, tags[n])
					}
				}
				if r.album("Two") != r.album("Bonus") || r.album("Two") != r.album("Three") {
					t.Error("the upload came back in pieces")
				}
				if got := r.whole(album); got != before {
					t.Errorf("the album reads\n%swant\n%s", got, before)
				}
			})
		}
	})
}

// An upload of one album whose files came with albums of their own, so each lies
// in a folder of its own: approved together they are one album, and undone each
// is back on its own with its own label.
func TestSongsOfSeveralFoldersShareTheirRelease(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	songs := []string{"One", "Two", "Three"}
	for i, n := range songs {
		tags := delivered("Band", "Hits "+n, n)
		tags["LABEL"] = []string{"X", "Y", ""}[i]
		if tags["LABEL"] == "" {
			delete(tags, "LABEL")
		}
		r.put("Band/Hits "+n, n, tags)
	}
	r.scan(false)
	tags, before := map[string]string{}, map[string]string{}
	for _, n := range songs {
		tags[n], before[n] = r.tags(n), r.whole(r.album(n))
	}
	d := r.approve(r.release(songs...), songs...)
	r.quiet("the approval", d.warnings)
	r.on("approved", r.album("One"), map[string]bool{"One": true, "Two": true, "Three": true})
	for _, n := range songs {
		if got := r.file(n, tag.MBReleaseID); got != approvedRelease {
			t.Errorf("%s's file names the release %q", n, got)
		}
	}
	r.quiet("the undo", r.undo(d))
	for _, when := range []string{"undone", "read again"} {
		for _, n := range songs {
			if got := r.tags(n); got != tags[n] {
				t.Errorf("%s: %s's file says\n%swant\n%s", when, n, got, tags[n])
			}
			// Which row stands for which of them may differ.
			_, facts, _ := strings.Cut(r.whole(r.album(n)), " album.")
			if _, want, _ := strings.Cut(before[n], " album."); facts != want {
				t.Errorf("%s: %s's album reads\n%swant\n%s", when, n, facts, want)
			}
		}
		r.scan(true)
	}
}

// The library's own files name different labels, of which the album shows one. A
// song that joins it changes none of them.
func TestAJoinLeavesTheAlbumsOwnFilesAsTheyAre(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	gone := ripped("Gone")
	gone["LABEL"], gone["CATALOGNUMBER"] = "Its Own Label", "CAT 1"
	r.put("Band/Album (2001)", "Gone", gone)
	album := r.held(heldHow{place: "in place"}, tagSet{"LABEL": "Another Label"})
	r.put("Channel/Two", "Two", delivered("Channel", "", "Two"))
	r.scan(true)
	tags := r.allTags("One", "Gone")
	r.quiet("the approval", r.approve(r.release("Two"), "Two").warnings)
	r.on("approved", album, map[string]bool{"One": true, "Gone": true, "Two": true})
	r.same("approved", tags, "", "")
}

// row is an entry as it is stored, with its payload.
func (r *joinRig) row(id string) (wdb.ReviewEntry, reviewPayload) {
	r.t.Helper()
	e, err := r.svc.db.ReviewEntryByID(r.ctx, id)
	r.must(err)
	var p reviewPayload
	r.must(json.Unmarshal([]byte(e.Payload), &p))
	return e, p
}

// uploaded sends a song in for identification and offers its entry cand.
func (r *joinRig) uploaded(cand reviewCandidateDoc, name string, tags tagSet) (upload, entry string) {
	r.t.Helper()
	up := uploadPathAsking(r.t, r.ctx, r.svc, r.uc, flacTagged(r.t, name, tags), true, "")
	row, err := r.svc.db.UploadByID(r.ctx, up.ID)
	r.must(err)
	e, p := r.row(row.ReviewEntryID)
	p.Candidates = []reviewCandidateDoc{cand}
	if ok, err := r.svc.db.SwapReviewPayload(r.ctx, e.ID, e.Payload, marshalJSON(p)); err != nil || !ok {
		r.t.Fatalf("offering the upload a release: %t, %v", ok, err)
	}
	return up.ID, e.ID
}

// An upload joins the album as its files land, and comes off it again. One
// nobody looks at whose song the album has stays where it was sent.
func TestAnUploadJoinsTheAlbumAsItLands(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	album := r.held(heldHow{place: "elsewhere"})
	before := r.whole(album)
	_, id := r.uploaded(r.release("Two"), "Two", delivered("Channel", "Hits", "Two"))
	d, err := r.tryApprove(id)
	r.must(err)
	r.quiet("the approval", d.warnings)
	_, p := r.row(id)
	r.pid["Two"] = model.PID(p.Tracks[0].PID)
	r.on("approved", album, map[string]bool{"One": true, "Two": true})
	if got := r.file("Two", tag.MBReleaseID); got != approvedRelease {
		t.Errorf("its file names the release %q", got)
	}

	upload, id := r.uploaded(r.release("Two"), "Again", delivered("Other Channel", "Hits", "Two"))
	e, p := r.row(id)
	r.svc.Ingest.applyClaimed(r.ctx, &e, &p, approvedRelease, false)
	stagedStill(t, r.ctx, r.svc, upload)

	r.quiet("the undo", r.undo(d))
	r.on("undone", album, map[string]bool{"One": true, "Two": false})
	staged := wantStagedAgain(t, r.ctx, r.svc, d.id)[0]
	if on := fileTag(t, staged, tag.Album); on != "Hits" {
		t.Errorf("undone, the file says it is on %q, want the album it was sent in with", on)
	}
	for _, key := range joinedFacts {
		if said := fileTag(t, staged, key); said != "" {
			t.Errorf("undone, the file says %s=%s still", key, said)
		}
	}
	if got := r.whole(album); got != before {
		t.Errorf("undone, the album reads\n%swant\n%s", got, before)
	}
}
