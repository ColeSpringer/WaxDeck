package service

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxlabel/tag"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
)

// twoPressings is a group's two pressings of the same three songs. A search
// ranks heldR1 first.
func twoPressings() *shelf {
	return &shelf{found: []*match.Release{copperEdition(heldR1, 1997, 3), copperEdition(heldR2, 1997, 3)}}
}

// presses is Rematch on a song, once the worker went by.
func (r heldRig) presses(t *testing.T, it *model.ItemView) string {
	t.Helper()
	id, err := r.svc.Ingest.RematchItem(r.ctx, r.uc, itemAPIPID(it))
	if err != nil {
		t.Fatal(err)
	}
	r.drain()
	return id
}

func (r heldRig) approves(t *testing.T, id, release string) []string {
	t.Helper()
	_, said, err := r.svc.Ingest.DecideReviewEntry(r.ctx, r.uc, id, "approve", release, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return said.Warnings
}

func (r heldRig) deletes(t *testing.T, mode string, items ...*model.ItemView) {
	t.Helper()
	var pids []string
	for _, it := range items {
		pids = append(pids, itemAPIPID(it))
	}
	if _, err := r.svc.Tools.DeleteItems(r.ctx, r.uc, pids, mode, false); err != nil {
		t.Fatal(err)
	}
}

func (r heldRig) item(t *testing.T, pid model.PID) *model.ItemView {
	t.Helper()
	it, err := r.svc.lib.Get(r.ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

// secondCopy puts another take of the album's first song beside it, approved to
// the album's release and so kept apart, and answers it.
func (r heldRig) secondCopy(t *testing.T, first *model.ItemView) *model.ItemView {
	t.Helper()
	r.put(t, filepath.Join(r.main, "video"), "video", map[string]string{"TITLE": first.Title, "ARTIST": "Band", "COMMENT": "another video"})
	r.scan(t, false)
	items, err := r.svc.lib.Query(r.ctx, visibleTracks().Where("title", query.OpIs, first.Title).Build(), "")
	if err != nil || len(items) != 2 {
		t.Fatalf("%d copies (%v), want two", len(items), err)
	}
	second := items[slices.IndexFunc(items, func(it *model.ItemView) bool { return it.PID != first.PID })]
	said := r.approves(t, r.presses(t, second), heldR2)
	if !hasWarning(said, "Delete the copies you do not want, then rematch") || r.item(t, second.PID).AlbumPID == first.AlbumPID {
		t.Fatalf("the second copy's approval said %q, want it kept apart", said)
	}
	return second
}

// over is the titles of an entry's songs.
func (r heldRig) over(t *testing.T, id string) []string {
	t.Helper()
	_, p := r.row(t, id)
	var out []string
	for _, d := range p.Tracks {
		out = append(out, d.Title)
	}
	slices.Sort(out)
	return out
}

// A second copy of a song kept apart from its album says to delete the one not
// wanted and rematch. However the other is deleted, here or in a file manager,
// the copy left then reads as itself, under the pressing the album is.
func TestDeletingTheOtherCopyAndRematchingJoinsTheAlbum(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"trash", "permanent", "on disk"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			src := twoPressings()
			r := openShelfRig(t, src)
			r.copies(t, "copper", "Copper Album", src.found[1], 1, 2, true)
			r.scan(t, false)
			first, sibling := r.titled(t, copperTitles[0]), r.titled(t, copperTitles[1])
			second := r.secondCopy(t, first)
			if mode == "on disk" {
				if err := os.Remove(string(first.Path)); err != nil {
					t.Fatal(err)
				}
				r.scan(t, false)
			} else {
				r.deletes(t, mode, first)
			}
			id := r.presses(t, second)
			e, p := r.row(t, id)
			if got := r.over(t, id); !slices.Equal(got, []string{copperTitles[0], copperTitles[1]}) ||
				!slices.ContainsFunc(p.Tracks, func(d reviewTrackDoc) bool { return d.PID == string(second.PID) }) {
				t.Errorf("the rematch is over %q, want the two songs that are there", got)
			}
			if e.Status != reviewPending || e.BestMBID != heldR2 {
				t.Errorf("it is %s with best %s, want it waiting with the pressing the album is, %s", e.Status, e.BestMBID, heldR2)
			}
			for _, w := range r.approves(t, id, "") {
				// The deleted copy still holds the recording id. One gone from
				// disk is on the album yet, which keeps the other apart.
				if mode != "on disk" && !strings.Contains(w, "cover") && !strings.Contains(w, "recording id kept out of the file") {
					t.Errorf("the rematch said %q", w)
				}
			}
			now, beside := r.item(t, second.PID), r.item(t, sibling.PID)
			if mode != "on disk" && (now.AlbumPID != beside.AlbumPID || now.AlbumMBID != heldR2) {
				t.Errorf("the songs are on %s and %s, recorded as %q", now.AlbumPID, beside.AlbumPID, now.AlbumMBID)
			}
			if now.Title != copperTitles[0] || now.TrackNo != 1 || beside.Title != copperTitles[1] || beside.TrackNo != 2 {
				t.Errorf("they read %d %q and %d %q, want each itself", now.TrackNo, now.Title, beside.TrackNo, beside.Title)
			}
			if got := fileTag(t, string(now.Path), tag.Title); got != copperTitles[0] {
				t.Errorf("the file is titled %q", got)
			}
		})
	}
}

// Somebody swaps a song's file for a better one in the album's folder: once its
// entry is through, before the sweep opened one, or ahead of a Rematch on the
// row of the file that is gone. The entry is over the songs that are there, and
// nothing gives the new file another song's name.
func TestAFileSwappedOnDiskKeepsItsSong(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"after its entry", "before the sweep", "then rematched by the old row"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			src := &shelf{found: []*match.Release{copperEdition(heldR1, 1997, 8), copperEdition(heldR2, 1997, 8)}}
			r := openShelfRig(t, src)
			sweep := func() {
				t.Helper()
				if _, err := r.svc.Similarity.SweepDiscoveries(r.ctx); err != nil {
					t.Fatal(err)
				}
				r.drain()
			}
			r.scan(t, false)
			sweep()
			// The song to go is the first the sweep reads of.
			r.copies(t, "copper", "Copper Album", src.found[1], 3, 3, true)
			r.scan(t, false)
			r.copies(t, "copper", "Copper Album", src.found[1], 1, 2, true)
			r.copies(t, "copper", "Copper Album", src.found[1], 4, 7, true)
			r.scan(t, false)
			if when != "before the sweep" {
				sweep()
			}
			gone := r.titled(t, copperTitles[2])
			if err := os.Remove(string(gone.Path)); err != nil {
				t.Fatal(err)
			}
			tags := onAlbum(copperTitles[2], "Copper Album", 3, "", "")
			tags["DISCNUMBER"] = "1"
			r.put(t, filepath.Join(r.main, "copper"), "copper-3b", tags)
			r.scan(t, false)
			id := ""
			if when == "then rematched by the old row" {
				id = r.presses(t, gone)
			} else {
				sweep()
				rows, _, err := r.svc.Ingest.ListReviewQueue(r.ctx, r.uc, "", "", 1)
				if err != nil || len(rows) != 1 {
					t.Fatalf("%d entries (%v), want one", len(rows), err)
				}
				id = rows[0].ID
			}
			_, p := r.row(t, id)
			if got := r.over(t, id); len(got) != 7 || slices.ContainsFunc(p.Tracks, func(d reviewTrackDoc) bool { return d.PID == string(gone.PID) }) {
				t.Errorf("the entry is over %q, want the seven songs that are there", got)
			}
			if e, _ := r.row(t, id); e.Status == reviewPending {
				r.approves(t, id, "")
			}
			if got := fileTag(t, filepath.Join(r.main, "copper", "copper-3b.flac"), tag.Title); got != copperTitles[2] {
				t.Errorf("the new file is titled %q, want %q", got, copperTitles[2])
			}
		})
	}
}

// An uploader's rematch is of their own songs. Where the one they press it on is
// gone from disk and its album has none of theirs besides, it is of that one.
func TestAnUploadersRematchOfASongGoneFromDiskIsOfThatSong(t *testing.T) {
	t.Parallel()
	r := openShelfRig(t, twoPressings())
	_, sender := memberAs(t, r.ctx, r.svc, AccountCreate{Username: "sender", UploadEnabled: true})
	for i := range 6 {
		r.put(t, filepath.Join(r.main, "other"), fmt.Sprint("other", i), onAlbum(fmt.Sprint("Another ", i), "Else", i+1, "", ""))
	}
	up := uploadPathAsking(t, r.ctx, r.svc, sender, flacTagged(t, "mine", onAlbum(copperTitles[0], "Copper Album", 1, "", "")), false, "")
	row, err := r.svc.db.UploadByID(r.ctx, up.ID)
	if err != nil || row.ItemPID == "" {
		t.Fatalf("the upload = %+v (%v), want it imported", row, err)
	}
	r.scan(t, false)
	mine := r.item(t, model.PID(row.ItemPID))
	if err := os.Remove(string(mine.Path)); err != nil {
		t.Fatal(err)
	}
	r.put(t, filepath.Dir(string(mine.Path)), "better", onAlbum(copperTitles[0], "Copper Album", 1, "", ""))
	r.scan(t, false)
	id, err := r.svc.Ingest.RematchItem(r.ctx, sender, itemAPIPID(mine))
	if err != nil {
		t.Fatal(err)
	}
	if _, p := r.row(t, id); len(p.Tracks) != 1 || p.Tracks[0].PID != string(mine.PID) {
		t.Errorf("the rematch is over %+v, want their own song", p.Tracks)
	}
}

// An album none of whose files is there, moved to a share that is offline, is
// one unit still.
func TestARematchOfAnAlbumOutOfReachIsWhole(t *testing.T) {
	t.Parallel()
	src := twoPressings()
	r := openShelfRig(t, src)
	r.copies(t, "copper", "Copper Album", src.found[1], 1, 3, true)
	// Enough beside it that the scan believes the files gone.
	for i := range 6 {
		r.put(t, filepath.Join(r.main, "other"), fmt.Sprint("other", i), onAlbum(fmt.Sprint("Another ", i), "Else", i+1, "", ""))
	}
	r.scan(t, false)
	for _, title := range copperTitles[:3] {
		if err := os.Remove(string(r.titled(t, title).Path)); err != nil {
			t.Fatal(err)
		}
	}
	r.scan(t, false)
	it := r.titled(t, copperTitles[0])
	if it.State != model.StateMissing {
		t.Fatalf("the song is %s, want it missing", it.State)
	}
	if got := r.over(t, r.presses(t, it)); len(got) != 3 {
		t.Errorf("the rematch is over %q, want the whole album", got)
	}
}

// Whoever presses Rematch wants an answer of their own: whatever it finds waits
// for them, with the release its songs are on ahead of any that fit as well,
// though the library applies matches by itself.
func TestARematchNeverAppliesItself(t *testing.T) {
	t.Parallel()
	waits := func(t *testing.T, r heldRig, id, best string) {
		t.Helper()
		if e, _ := r.row(t, id); e.Status != reviewPending || e.Identifying || e.BestMBID != best {
			t.Errorf("the rematch is %s (identifying %v) as %q, best %q; want it waiting with %s", e.Status, e.Identifying, e.AppliedMBID, e.BestMBID, best)
		}
	}
	album := func(t *testing.T, src *shelf, own *match.Release, matched bool) (heldRig, string) {
		t.Helper()
		r := openShelfRig(t, src)
		r.copies(t, "copper", "Copper Album", own, 1, 3, matched)
		r.scan(t, false)
		return r, r.presses(t, r.titled(t, copperTitles[0]))
	}
	t.Run("the album's own release", func(t *testing.T) {
		t.Parallel()
		src := twoPressings()
		r, id := album(t, src, src.found[1], true)
		waits(t, r, id, heldR2)
		r.wantShown(t, "the rematch", r.uc, id, heldR2, "", "")
		// Searched again it waits still, and the other pressing is a click away.
		if _, err := r.svc.Ingest.ReidentifyEntry(r.ctx, r.uc, id, ReviewOverrideDTO{}); err != nil {
			t.Fatal(err)
		}
		r.drain()
		waits(t, r, id, heldR2)
		r.approves(t, id, heldR1)
		if got := r.titled(t, copperTitles[2]).AlbumMBID; got != heldR1 {
			t.Errorf("approved as the other, the album is %q", got)
		}
	})
	t.Run("the album's own, merged into another since", func(t *testing.T) {
		t.Parallel()
		src, old := twoPressings(), heldUUID(4, 50)
		src.merged = map[string]*match.Release{old: src.found[1]}
		r, id := album(t, src, copperEdition(old, 1997, 3), true)
		waits(t, r, id, heldR2)
	})
	t.Run("another release alone", func(t *testing.T) {
		t.Parallel()
		src := twoPressings()
		own := src.found[1]
		src.found = src.found[:1]
		r, id := album(t, src, own, true)
		waits(t, r, id, heldR1)
	})
	t.Run("an album of no release", func(t *testing.T) {
		t.Parallel()
		src := twoPressings()
		r, id := album(t, src, src.found[1], false)
		waits(t, r, id, heldR1)
	})
	t.Run("after its match was taken back", func(t *testing.T) {
		t.Parallel()
		r := openShelfRig(t, &shelf{found: []*match.Release{quietWireOn(heldR1, heldG1, 3), quietWireOn(heldR2, heldG1, 3)}})
		up := r.sends(t, quietWire, false)
		r.drain()
		if e, _ := r.row(t, up); e.Status != reviewAutoApplied {
			t.Fatalf("the upload is %s, want it applied unseen", e.Status)
		}
		takeBack(t, r.ctx, r.svc, r.uc, up)
		if _, _, err := r.svc.Ingest.DecideReviewEntry(r.ctx, r.uc, up, "as-is", "", "", nil); err != nil {
			t.Fatal(err)
		}
		waits(t, r, r.presses(t, r.titled(t, quietWire)), heldR1)
	})
	t.Run("of one of two copies", func(t *testing.T) {
		t.Parallel()
		src := twoPressings()
		r := openShelfRig(t, src)
		r.copies(t, "copper", "Copper Album", src.found[1], 1, 3, true)
		r.scan(t, false)
		r.discovers(t, func() { r.copies(t, "flac", "Copper Album", src.found[1], 1, 3, false) })
		on := func() map[model.PID]model.PID {
			items, err := r.svc.lib.Query(r.ctx, visibleTracks().Build(), "")
			if err != nil || len(items) != 6 {
				t.Fatalf("%d songs (%v), want six", len(items), err)
			}
			out := map[model.PID]model.PID{}
			for _, it := range items {
				out[it.PID] = it.AlbumPID
			}
			return out
		}
		before := on()
		for pid := range before {
			r.presses(t, r.item(t, pid))
		}
		if after := on(); !maps.Equal(after, before) {
			t.Errorf("the songs are on %v, want them where they were, %v", after, before)
		}
	})
	t.Run("one that waited for the catalog", func(t *testing.T) {
		t.Parallel()
		src := twoPressings()
		r, id := album(t, src, src.found[1], false)
		e, p := r.row(t, id)
		p.WaitingApply, p.WaitingForCatalog = heldR1, true
		p.WaitingDigest = p.waitDigest()
		r.svc.Ingest.applyWaitingEntry(r.ctx, &e, &p)
		waits(t, r, id, heldR1)
	})
}

// A song filed as a wrong release, or tagged with one MusicBrainz has no more,
// goes to the pressing the library has once its own album is asked for: the id
// speaks for no candidate that fits.
func TestAReleaseIDThatFitsNothingKeepsNoAlbumFromTheChoice(t *testing.T) {
	t.Parallel()
	wrong := &match.Release{MBID: heldR9, ReleaseGroupMBID: heldG3, Title: "Road Songs", Artist: "Various", Year: 2004, Media: 1, Status: "Official",
		Tracks: []match.ReleaseTrack{{RecordingMBID: heldUUID(6, 77), Title: copperTitles[2], Disc: 1, Position: 1, DurationSec: 2}}}
	for name, known := range map[string][]*match.Release{"a wrong release": {wrong}, "a release gone from MusicBrainz": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := twoPressings()
			src.known = known
			r := openShelfRig(t, src)
			r.copies(t, "copper", "Copper Album", src.found[1], 1, 2, true)
			r.put(t, filepath.Join(r.main, "road"), "road", onAlbum(copperTitles[2], "Road Songs", 1, heldR9, heldG3))
			r.scan(t, false)
			id := r.presses(t, r.titled(t, copperTitles[2]))
			if _, err := r.svc.Ingest.ReidentifyEntry(r.ctx, r.uc, id, ReviewOverrideDTO{Album: "Copper Album", Artist: "Band"}); err != nil {
				t.Fatal(err)
			}
			r.drain()
			if _, best := r.shown(t, r.uc, id); best != heldR2 {
				t.Errorf("the best is %s, want the pressing the library has, %s", best, heldR2)
			}
			r.approves(t, id, "")
			if a, b := r.titled(t, copperTitles[2]), r.titled(t, copperTitles[0]); a.AlbumPID != b.AlbumPID {
				t.Errorf("approved, the song is on %s, want the library's album %s", a.AlbumPID, b.AlbumPID)
			}
		})
	}
}

// A scan's entry says what its files are tagged with too, and applies that by
// itself where its library does, over a pressing a search ranks first.
func TestAScannedAlbumIsTheReleaseItsFilesName(t *testing.T) {
	t.Parallel()
	old := heldUUID(4, 50)
	for name, named := range map[string]string{"by its id": heldR2, "by one merged into it since": old} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := twoPressings()
			src.merged = map[string]*match.Release{old: src.found[1]}
			r := openShelfRig(t, src)
			id := r.discovers(t, func() { r.copies(t, "copper", "Copper Album", copperEdition(named, 1997, 3), 1, 3, true) })
			if e, _ := r.row(t, id); e.Status != reviewAutoApplied || e.AppliedMBID != heldR2 {
				t.Errorf("the entry is %s as %q, want it applied as %s, as its files are tagged", e.Status, e.AppliedMBID, heldR2)
			}
		})
	}
}

// A song of a new album deleted before the sweep reads it is no part of the
// album's entry, and has none of its own.
func TestTheSweepOpensAnEntryOverTheSongsThatAreThere(t *testing.T) {
	t.Parallel()
	src := twoPressings()
	r := openShelfRig(t, src)
	r.matching(t, matchingReview)
	id := r.discovers(t, func() {
		r.copies(t, "copper", "Copper Album", src.found[1], 1, 3, false)
		r.scan(t, false)
		r.trash(t, copperTitles[0])
	})
	if songs, want := r.over(t, id), []string{copperTitles[2], copperTitles[1]}; !slices.Equal(songs, want) {
		t.Errorf("the entry is over %q, want %q", songs, want)
	}
}

// A song tagged with a pressing MusicBrainz has merged into another since goes
// to that one, as it would by its new id, though the library has another
// pressing it fits as well.
func TestAMergedReleaseIDKeepsASongFromAnotherPressing(t *testing.T) {
	t.Parallel()
	old := heldUUID(4, 50)
	for name, named := range map[string]string{"by its id": heldR2, "by the old one": old} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := twoPressings()
			src.merged = map[string]*match.Release{old: src.found[1]}
			r := openShelfRig(t, src)
			r.copies(t, "copper", "Copper Album", src.found[0], 1, 2, true)
			id := r.discovers(t, func() { r.copies(t, "later", "Copper Album (Reissue)", copperEdition(named, 1997, 3), 3, 3, true) })
			if e, _ := r.row(t, id); e.Status != reviewAutoApplied || e.AppliedMBID != heldR2 {
				t.Errorf("the song is %s as %q, want it applied as its own release, %s", e.Status, e.AppliedMBID, heldR2)
			}
		})
	}
}

// Two copies of a song, the first approved as the pressing ranked second. The
// second's best is that pressing, with the song on it already: nothing applies
// it, a bulk leaves it, and a person may approve it all the same.
func TestTheBestOfASecondCopyIsTheAlbumThatHasTheSong(t *testing.T) {
	t.Parallel()
	r := openShelfRig(t, &shelf{found: []*match.Release{quietWireOn(heldR1, heldG1, 3), quietWireOn(heldR2, heldG1, 3)}})
	r.matching(t, matchingReview)
	first := r.sends(t, quietWire, false)
	r.drain()
	r.approves(t, first, heldR2)
	ids := []string{first, r.sends(t, quietWireAgain, true)}
	r.drain()
	r.wantShown(t, "the second copy", r.uc, ids[1], heldR2, "", "release 1/1")
	if e, p := r.row(t, ids[1]); e.Status != reviewPending || p.ApplyFailed != "" {
		t.Errorf("the second copy is %s (%q), want it waiting", e.Status, p.ApplyFailed)
	}
	if o := r.svc.Ingest.DecideReviewBulk(r.ctx, r.uc, ids[1:], "approve")[0]; o.OK || o.Params["reason"] != "track-held" {
		t.Errorf("in bulk: %+v, want it left for the song", o)
	}
	r.approves(t, ids[1], "")
	if e, _ := r.row(t, ids[1]); e.AppliedMBID != heldR2 {
		t.Errorf("approved as %q, want its best", e.AppliedMBID)
	}
}

// A decided entry says which of its songs were deleted since, to the trash or
// for good. One a file only joined, that its reader may not see, is not told of.
func TestAnEntrySaysWhichSongsAreGone(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	for i, title := range []string{"First", "Second", "Third", "Fourth"} {
		r.put(t, filepath.Join(r.main, "a"), title, onAlbum(title, "Loose", i+1, "", ""))
	}
	r.scan(t, false)
	sender := r.uploader(t)
	var items []*model.ItemView
	var docs []reviewTrackDoc
	for _, title := range []string{"First", "Second", "Third", "Fourth"} {
		items = append(items, r.titled(t, title))
		docs = append(docs, itemTrackDoc(items[len(items)-1]))
	}
	docs[3].Joined = true
	docs = append(docs, reviewTrackDoc{Path: "/staging/song.flac", Title: "Fifth"})
	id := r.waitsOver(t, wdb.ReviewEntry{Kind: reviewKindImport, Origin: reviewOriginUpload, UploadedBy: sender.ID}, docs)
	gone := func(uc *UserCtx) (out []bool) {
		for _, d := range detailOf(t, r.ctx, r.svc, uc, id).Tracks {
			out = append(out, d.Gone)
		}
		return out
	}
	if got := gone(r.uc); slices.Contains(got, true) {
		t.Errorf("gone = %v, want none", got)
	}
	r.deletes(t, "trash", items[0], items[3])
	r.deletes(t, "permanent", items[1])
	if got, want := gone(r.uc), []bool{true, true, false, true, false}; !slices.Equal(got, want) {
		t.Errorf("gone = %v, want %v", got, want)
	}
	away := *sender
	away.AllLibraries, away.Libraries = false, map[string]bool{string(r.libraries(t)["other"]): true}
	if got, want := gone(&away), []bool{true, true, false, false, false}; !slices.Equal(got, want) {
		t.Errorf("gone to somebody without the library = %v, want %v", got, want)
	}
	if d := detailOf(t, r.ctx, r.svc, &away, id).Tracks[3]; d.PID != "" {
		t.Errorf("the song a file joined is named %q to somebody who may not see it", d.PID)
	}
}

// A download's song that was deleted, or that an undo took out of the library,
// has nothing to rematch: it is not found, as any song that is gone.
func TestASongThatLeftTheLibraryCannotBeRematched(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"trash", "permanent", "undone"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, "Nas - How Ya Livin' (Official Video)", []string{"Blue Room Records"},
				&reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "unofficial", "", "", nil); err != nil {
				t.Fatal(err)
			}
			pid := itemAPIPID(entryItem(t, ctx, svc, id))
			if mode == "undone" {
				takeBack(t, ctx, svc, uc, id)
			} else if _, err := svc.Tools.DeleteItems(ctx, uc, []string{pid}, mode, false); err != nil {
				t.Fatal(err)
			}
			if entry, err := svc.Ingest.RematchItem(ctx, uc, pid); KindOf(err) != KindNotFound {
				t.Errorf("a rematch = %q, %v; want not found", entry, err)
			}
			if d := detailOf(t, ctx, svc, uc, id).Tracks[0]; d.Gone == (mode == "undone") {
				t.Errorf("the entry's song = %+v, want it gone once deleted, and a file that waits once undone", d)
			}
		})
	}
}
