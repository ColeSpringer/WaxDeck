package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/art"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxdeck/fixtures"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// pictured embeds a front picture of its own shade in the file at path
// and answers the picture.
func pictured(t *testing.T, path string, shade uint8) []byte {
	t.Helper()
	pic := thumbnailPNG(t, shade)
	replacePicture(t, path, pic)
	return pic
}

// entryArtRef reads the picture reference an entry's row holds.
func entryArtRef(t *testing.T, ctx context.Context, svc *Library, id string) string {
	t.Helper()
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return e.ArtRef
}

// listedArt is the art an entry reads with, checked to be the same in
// the queue's page and in the entry's detail.
func listedArt(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) (pid, hash string) {
	t.Helper()
	page, _, err := svc.Ingest.ListReviewQueue(ctx, uc, "", "", 200)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range page {
		if e.ID == id {
			pid, hash, found = e.ArtPID, e.ArtHash, true
		}
	}
	if !found {
		t.Fatalf("entry %s is not on the queue's page", id)
	}
	d, err := svc.Ingest.GetReviewEntry(ctx, uc, id)
	if err != nil {
		t.Fatal(err)
	}
	if d.ArtPID != pid || d.ArtHash != hash {
		t.Errorf("the detail reads art %q %q, the list %q %q", d.ArtPID, d.ArtHash, pid, hash)
	}
	return pid, hash
}

// heldRendition reports whether the cover store holds the entry's own
// picture, in its index and on disk alike.
func heldRendition(t *testing.T, svc *Library, id string) bool {
	t.Helper()
	k := mustKey(entryCoverKey(id))
	indexed := svc.Ingest.candidateCovers.state(k).stored
	if onDisk := len(keyFiles(t, svc.Ingest.candidateCovers.dir, k)) > 0; onDisk != indexed {
		t.Errorf("entry %s: indexed %v, on disk %v", id, indexed, onDisk)
	}
	return indexed
}

// servesRendition checks the entry's art endpoint answers the rendition
// of picture.
func servesRendition(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string, picture []byte) {
	t.Helper()
	got, err := svc.Ingest.ReviewEntryArt(ctx, uc, id)
	if err != nil {
		t.Fatalf("the entry's picture: %v", err)
	}
	want, _, _, _, err := art.Thumbnail(picture, coverThumbSize)
	if err != nil {
		t.Fatal(err)
	}
	if got.Hash != art.Hash(picture) || got.Format != "png" || string(got.Bytes) != string(want) {
		t.Errorf("the entry's picture = %s %s (%d bytes), want the rendition of %s", got.Hash, got.Format, len(got.Bytes), art.Hash(picture))
	}
}

// catalogArt is the cover hash and answering level of an item or album
// by its API pid.
func catalogArt(t *testing.T, ctx context.Context, svc *Library, apiPIDOf string) (string, model.ArtEntity) {
	t.Helper()
	ref, ok := apiArtRef(apiPIDOf)
	if !ok {
		t.Fatalf("no art ref for %q", apiPIDOf)
	}
	prov, err := svc.lib.ArtProvenance(ctx, ref, model.ArtRoleFront)
	if err != nil {
		t.Fatalf("art provenance of %s: %v", apiPIDOf, err)
	}
	return prov.SourceHash, prov.Level
}

// An upload's entry keeps the picture its file carries from the moment
// it opens: the row names the rendition, the queue and the detail read it
// with the picture's version, and the entry's art serves it.
func TestAnUploadKeepsItsFilesPictureFromItsOpening(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	path := unitTrack(t, t.TempDir(), "own", "Own Picture", "1")
	pic := pictured(t, path, 10)
	id := uploadPathAsking(t, ctx, svc, uc, path, true, "").ReviewEntryID
	if id == "" {
		t.Fatal("the upload opened no entry")
	}
	hash := art.Hash(pic)
	if got := entryArtRef(t, ctx, svc, id); got != "entry:"+hash {
		t.Errorf("art_ref = %q, want the rendition of the file's picture", got)
	}
	if pid, got := listedArt(t, ctx, svc, uc, id); pid != "" || got != hash {
		t.Errorf("listed art = %q %q, want the entry's own at %s", pid, got, hash)
	}
	if !heldRendition(t, svc, id) {
		t.Error("the store holds no rendition for the entry")
	}
	servesRendition(t, ctx, svc, uc, id, pic)
}

// An album's entry takes the first file in plan order that carries a
// picture, passing over one that carries none.
func TestAnAlbumTakesTheFirstPictureInPlanOrder(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	first := unitTrack(t, dir, "a1", "Bare Opening", "1")
	second := unitTrack(t, dir, "a2", "Second Song", "2")
	third := unitTrack(t, dir, "a3", "Third Song", "3")
	want := pictured(t, second, 20)
	pictured(t, third, 30)
	id := pendingUnit(t, ctx, svc, uc, third, first, second)
	_, p := decidedEntry(t, ctx, svc, id)
	if len(p.Tracks) != 3 || filepath.Base(p.Tracks[0].Path) != filepath.Base(first) {
		t.Fatalf("plan order = %+v, want the bare track first", p.Tracks)
	}
	if got := entryArtRef(t, ctx, svc, id); got != "entry:"+art.Hash(want) {
		t.Errorf("art_ref = %q, want the second track's picture", got)
	}
	servesRendition(t, ctx, svc, uc, id, want)
}

// Files that carry no picture give the entry none: no reference, no URL,
// nothing served.
func TestFilesWithNoPictureGiveTheEntryNone(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	id := uploadPathAsking(t, ctx, svc, uc, unitTrack(t, t.TempDir(), "bare", "Bare", "1"), true, "").ReviewEntryID
	if got := entryArtRef(t, ctx, svc, id); got != "" {
		t.Errorf("art_ref = %q, want none", got)
	}
	if pid, hash := listedArt(t, ctx, svc, uc, id); pid != "" || hash != "" {
		t.Errorf("listed art = %q %q, want none", pid, hash)
	}
	if _, err := svc.Ingest.ReviewEntryArt(ctx, uc, id); KindOf(err) != KindNotFound {
		t.Errorf("the entry's picture = %v, want not found", err)
	}
}

// A download's entry stores the picture of the first download in plan
// order.
func TestADownloadKeepsTheFirstPictureInPlanOrder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	audio := map[string][]byte{}
	pics := map[string][]byte{}
	for i, id := range []string{"one", "two"} {
		path := bookMP3(t, dir, id, id, time.Duration(2+i)*time.Second, 64000,
			map[string]string{"ALBUM": "Pictured Album", "ALBUMARTIST": "Ann Author", "TRACKNUMBER": []string{"1", "2"}[i]})
		pics[id+".mp3"] = pictured(t, path, uint8(40+i))
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		audio[id] = data
	}
	src := &stagingSource{audio: audio, list: []string{"one", "two"}}
	ctx, svc, uc := acquireFixture(t, src)
	if _, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLthree", false, "music", "", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	entries, err := svc.db.ListReviewEntries(ctx, "", "", 0, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].TrackCount != 2 {
		t.Fatalf("entries = %+v, want the album's one", entries)
	}
	id := entries[0].ID
	_, p := decidedEntry(t, ctx, svc, id)
	want := pics[filepath.Base(p.Tracks[0].Path)]
	if want == nil {
		t.Fatalf("the first staged file %q is not a download", p.Tracks[0].Path)
	}
	if got := entryArtRef(t, ctx, svc, id); got != "entry:"+art.Hash(want) {
		t.Errorf("art_ref = %q, want the first download's picture", got)
	}
	servesRendition(t, ctx, svc, uc, id, want)
}

// offerCandidate makes cand an entry's one candidate, its search over.
func offerCandidate(t *testing.T, ctx context.Context, svc *Library, id string, cand reviewCandidateDoc) {
	t.Helper()
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var p reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &p); err != nil {
		t.Fatal(err)
	}
	p.Candidates = []reviewCandidateDoc{cand}
	e.Payload, e.BestMBID, e.Identifying = marshalJSON(p), cand.MBID, false
	if err := svc.db.UpdateReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
}

// A filed unit's picture is its first file's item, which outlives the
// album it opened in: a folder whose album tags differ track to track
// holds two albums, and approving the second as the release the first
// was approved as merges it into the first. The decided entry still
// lists and details the cover its first item shows, its album's where
// the file carries none.
func TestAFiledUnitKeepsItsPictureThroughAnAlbumMerge(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{},
		approvalTrack{title: "First Cut", album: "First Edition", picture: thumbnailPNG(t, 30)},
		approvalTrack{title: "Second Cut", album: "Second Edition"},
		approvalTrack{title: "Third Cut", album: "Second Edition", picture: thumbnailPNG(t, 50)})
	id, err := f.svc.Ingest.RematchItem(f.ctx, f.uc, apiPID(PrefixTrack, f.items[1].PID))
	if err != nil {
		t.Fatal(err)
	}
	if _, p := decidedEntry(t, f.ctx, f.svc, id); len(p.Tracks) != 2 || p.Tracks[0].PID != string(f.items[1].PID) {
		t.Fatalf("the rematch's unit = %+v, want the second edition's two cuts, the bare one first", p.Tracks)
	}
	want := apiPID(PrefixTrack, f.items[1].PID)
	if got := entryArtRef(t, f.ctx, f.svc, id); got != want {
		t.Errorf("art_ref at open = %q, want the first file's item %q", got, want)
	}
	offerCandidate(t, f.ctx, f.svc, id, candidateOver(rematchRelease, rematchGroup, "Second Cut", "Third Cut"))
	first := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "First Cut"), f.items[0])
	for _, e := range []string{first.ID, id} {
		if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e, "approve", "", "", false); err != nil {
			t.Fatal(err)
		}
	}
	if a, b := f.item(t, 0), f.item(t, 1); a.AlbumPID != b.AlbumPID || b.AlbumPID == f.items[1].AlbumPID {
		t.Fatalf("albums = %s / %s, want the second edition's merged into the first", a.AlbumPID, b.AlbumPID)
	}
	hash, level := catalogArt(t, f.ctx, f.svc, want)
	if level != model.ArtAlbum {
		t.Fatalf("the bare cut answers at %s, want its album", level)
	}
	if pid, got := listedArt(t, f.ctx, f.svc, f.uc, id); pid != want || got != hash {
		t.Errorf("listed art = %q %q, want %q %q", pid, got, want, hash)
	}
}

// A scan's entry names its first file's item, whose cover is the file's
// own or its album's: the version is the catalog's own cover, read with
// no file opened.
func TestAScanEntryNamesItsFirstItem(t *testing.T) {
	t.Parallel()
	f := newDiscoveryFixture(t)
	f.sweepToQuiet(t)
	paths, err := fixtures.Generate(f.libDir,
		discoveryTrack("pa", "Pictured One", "Pictured Album", 1, 1200),
		discoveryTrack("pb", "Pictured Two", "Pictured Album", 2, 1500),
		discoveryTrack("lone", "Lone Song", "Lone Single", 1, 1700),
	)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range paths {
		pictured(t, p, uint8(60+i))
	}
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	f.sweepToQuiet(t)
	_, onePID := fixtureTrackPID(t, f.ctx, f.svc, f.uc, "Pictured One")
	_, lonePID := fixtureTrackPID(t, f.ctx, f.svc, f.uc, "Lone Song")
	wantRefs := map[string]string{
		"Pictured Album": apiPID(PrefixTrack, onePID),
		"Lone Single":    apiPID(PrefixTrack, lonePID),
	}
	entries := f.pendingEntries(t)
	if len(entries) != 2 {
		t.Fatalf("%d entries, want the album's and the single's", len(entries))
	}
	for _, e := range entries {
		want, ok := wantRefs[e.Title]
		if !ok {
			t.Fatalf("an entry for %q", e.Title)
		}
		if e.ArtRef != want {
			t.Errorf("%s: art_ref = %q, want %q", e.Title, e.ArtRef, want)
		}
		hash, level := catalogArt(t, f.ctx, f.svc, want)
		if level != model.ArtTrack && level != model.ArtAlbum {
			t.Fatalf("%s answers at %s", e.Title, level)
		}
		if pid, got := listedArt(t, f.ctx, f.svc, f.uc, e.ID); pid != want || got != hash {
			t.Errorf("%s: listed art = %q %q, want %q %q", e.Title, pid, got, want, hash)
		}
	}

	id, err := f.svc.Ingest.RematchItem(f.ctx, f.uc, apiPID(PrefixTrack, onePID))
	if err != nil {
		t.Fatal(err)
	}
	if got := entryArtRef(t, f.ctx, f.svc, id); got != wantRefs["Pictured Album"] {
		t.Errorf("rematch art_ref = %q, want its first item", got)
	}
}

// A scanned file that carries no picture shows no art, though the
// catalog's walk answers for it with its artist's photo: that is not the
// unit's own.
func TestAnUntaggedScanShowsNoArtistPhoto(t *testing.T) {
	t.Parallel()
	f := newDiscoveryFixture(t)
	f.sweepToQuiet(t)
	if _, err := fixtures.Generate(f.libDir, discoveryTrack("bare", "Bare Rip", "Old Rip", 1, 1300)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	apiTrack, pid := fixtureTrackPID(t, f.ctx, f.svc, f.uc, "Bare Rip")
	it, err := f.svc.lib.Get(f.ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Editor.SetEntityArtwork(f.ctx, f.uc, "artist", apiPID(PrefixArtist, it.ArtistPID), "front", coverPNG(t, 40), false); err != nil {
		t.Fatal(err)
	}
	if _, level := catalogArt(t, f.ctx, f.svc, apiTrack); level != model.ArtArtist {
		t.Fatalf("the bare track answers at %s, want its artist's photo", level)
	}
	f.sweepToQuiet(t)
	entries := f.pendingEntries(t)
	if len(entries) != 1 {
		t.Fatalf("%d entries, want the rip's", len(entries))
	}
	if pid, hash := listedArt(t, f.ctx, f.svc, f.uc, entries[0].ID); pid != "" || hash != "" {
		t.Errorf("listed art = %q %q, want none", pid, hash)
	}
}

// A decision that lands an import's files moves its art to the item of
// the first of them, for one file or several, and lets the stored
// rendition go: Keep as is, Unofficial and Approve alike.
func TestALandingDecisionMovesTheArtToTheLibrary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		action string
		tracks int
	}{{"as-is", 1}, {"as-is", 2}, {"unofficial", 1}, {"approve", 1}} {
		t.Run(tc.action+"-"+string(rune('0'+tc.tracks)), func(t *testing.T) {
			t.Parallel()
			// Candidates only where the decision needs one: identified,
			// two files of the one-track release apply themselves.
			ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) {
				if tc.action == "approve" {
					cfg.MatchSource = newCutSearch()
				}
			})
			dir := t.TempDir()
			var paths []string
			for i := range tc.tracks {
				p := unitTrack(t, dir, "cut"+string(rune('a'+i)), []string{"Cut Short", "Cut Long"}[i], string(rune('1'+i)))
				pictured(t, p, uint8(80+i))
				paths = append(paths, p)
			}
			id := pendingUnit(t, ctx, svc, uc, paths...)
			drainIdentify(t, ctx, svc)
			if !heldRendition(t, svc, id) {
				t.Fatal("no rendition held before the decision")
			}
			mbid := ""
			if tc.action == "approve" {
				mbid = "rel-cut"
			}
			got, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, tc.action, mbid, "", false)
			if err != nil {
				t.Fatal(err)
			}
			want := apiPID(PrefixTrack, entryItem(t, ctx, svc, id).PID)
			if ref := entryArtRef(t, ctx, svc, id); ref != want {
				t.Errorf("art_ref = %q, want %q", ref, want)
			}
			hash, _ := catalogArt(t, ctx, svc, want)
			if got.ArtPID != want || got.ArtHash != hash {
				t.Errorf("the decision answers art %q %q, want %q %q", got.ArtPID, got.ArtHash, want, hash)
			}
			if pid, h := listedArt(t, ctx, svc, uc, id); pid != want || h != hash {
				t.Errorf("listed art = %q %q, want %q %q", pid, h, want, hash)
			}
			if heldRendition(t, svc, id) {
				t.Error("the rendition outlived the landing")
			}
			if _, err := svc.Ingest.ReviewEntryArt(ctx, uc, id); KindOf(err) != KindNotFound {
				t.Errorf("the entry's picture after landing = %v, want not found", err)
			}
		})
	}
}

// An upload that declined identification files itself as it arrives,
// and its art goes with it to the item.
func TestADeclinedImportFilesItsArtWithIt(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	path := unitTrack(t, t.TempDir(), "declined", "Declined", "1")
	pictured(t, path, 140)
	id := uploadPathAsking(t, ctx, svc, uc, path, false, "").ReviewEntryID
	if status, _ := decidedEntry(t, ctx, svc, id); status != reviewAsIs {
		t.Fatalf("entry = %s, want it filed as it is", status)
	}
	want := apiPID(PrefixTrack, entryItem(t, ctx, svc, id).PID)
	if got := entryArtRef(t, ctx, svc, id); got != want {
		t.Errorf("art_ref = %q, want the item %q", got, want)
	}
	hash, _ := catalogArt(t, ctx, svc, want)
	if pid, got := listedArt(t, ctx, svc, uc, id); pid != want || got != hash {
		t.Errorf("listed art = %q %q, want %q %q", pid, got, want, hash)
	}
	if heldRendition(t, svc, id) {
		t.Error("the rendition outlived the import")
	}
}

// A decision that lands part of the unit and fails keeps the staged
// picture: the unit is not yet in the library.
func TestAFailedLandingKeepsTheStagedPicture(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	first := unitTrack(t, dir, "p1", "Part One", "1")
	second := unitTrack(t, dir, "p2", "Part Two", "2")
	pic := pictured(t, first, 90)
	id := pendingUnit(t, ctx, svc, uc, first, second)
	landingFirstOnly(svc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", false); err == nil {
		t.Fatal("the decision stood")
	}
	if _, p := decidedEntry(t, ctx, svc, id); p.Tracks[0].PID == "" {
		t.Fatal("nothing landed")
	}
	if got := entryArtRef(t, ctx, svc, id); got != "entry:"+art.Hash(pic) {
		t.Errorf("art_ref = %q, want the staged picture's", got)
	}
	servesRendition(t, ctx, svc, uc, id, pic)
}

// A discard, the janitor's expiry and a deleted upload each clear the
// entry's art and let its rendition go.
func TestTheStagedFilesGoingClearsTheArt(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"discard", "expiry", "deleted"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			path := unitTrack(t, t.TempDir(), "gone", "Going", "1")
			pictured(t, path, 100)
			up := uploadPathAsking(t, ctx, svc, uc, path, true, "")
			id := up.ReviewEntryID
			switch how {
			case "discard":
				if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "discard", "", "", false); err != nil {
					t.Fatal(err)
				}
			case "expiry":
				row, err := svc.db.UploadByID(ctx, up.ID)
				if err != nil {
					t.Fatal(err)
				}
				row.ExpiresAtNS = 1
				if err := svc.db.UpdateUpload(ctx, row); err != nil {
					t.Fatal(err)
				}
				if !svc.Ingest.drainExpiredUpload(ctx, row) {
					t.Fatal("the janitor did not reclaim the expired session")
				}
			case "deleted":
				if err := svc.Ingest.DeleteUpload(ctx, uc, up.ID); err != nil {
					t.Fatal(err)
				}
			}
			if status, _ := decidedEntry(t, ctx, svc, id); status != reviewDiscarded {
				t.Fatalf("entry = %s, want discarded", status)
			}
			if got := entryArtRef(t, ctx, svc, id); got != "" {
				t.Errorf("art_ref = %q, want it cleared", got)
			}
			if heldRendition(t, svc, id) {
				t.Error("the rendition outlived the files")
			}
			if pid, hash := listedArt(t, ctx, svc, uc, id); pid != "" || hash != "" {
				t.Errorf("listed art = %q %q, want none", pid, hash)
			}
		})
	}
}

// A skip keeps the picture while the staged files stand, and the reopened
// entry serves it.
func TestASkipKeepsThePictureForAReopen(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	path := unitTrack(t, t.TempDir(), "skip", "Skipped", "1")
	pic := pictured(t, path, 110)
	id := uploadPathAsking(t, ctx, svc, uc, path, true, "").ReviewEntryID
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "skip", "", "", false); err != nil {
		t.Fatal(err)
	}
	if got := entryArtRef(t, ctx, svc, id); got != "entry:"+art.Hash(pic) {
		t.Errorf("art_ref after the skip = %q, want the picture's", got)
	}
	if _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); err != nil {
		t.Fatal(err)
	}
	if _, hash := listedArt(t, ctx, svc, uc, id); hash != art.Hash(pic) {
		t.Errorf("the reopened entry lists art %q, want the picture's", hash)
	}
	servesRendition(t, ctx, svc, uc, id, pic)
}

// The queue lists and serves an entry's picture from the store alone: the
// staged file gone after the opening changes nothing.
func TestTheQueueReadsNoStagedFile(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	path := unitTrack(t, t.TempDir(), "kept", "Kept Apart", "1")
	pic := pictured(t, path, 120)
	up := uploadPathAsking(t, ctx, svc, uc, path, true, "")
	row, err := svc.db.UploadByID(ctx, up.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(row.StagingPath); err != nil {
		t.Fatal(err)
	}
	if _, hash := listedArt(t, ctx, svc, uc, up.ReviewEntryID); hash != art.Hash(pic) {
		t.Errorf("listed art = %q, want the picture's", hash)
	}
	servesRendition(t, ctx, svc, uc, up.ReviewEntryID, pic)
}

// An entry whose rendition the store no longer holds lists no art, as
// after restoring a database backup, which leaves the cover store out:
// no URL names a picture the server cannot serve.
func TestARenditionTheStoreLostListsNoArt(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	path := unitTrack(t, t.TempDir(), "lost", "Lost", "1")
	pictured(t, path, 150)
	id := uploadPathAsking(t, ctx, svc, uc, path, true, "").ReviewEntryID
	svc.Ingest.candidateCovers.dropEntryPicture(id)
	if pid, hash := listedArt(t, ctx, svc, uc, id); pid != "" || hash != "" {
		t.Errorf("listed art = %q %q, want none", pid, hash)
	}
	if _, err := svc.Ingest.ReviewEntryArt(ctx, uc, id); KindOf(err) != KindNotFound {
		t.Errorf("the entry's picture = %v, want not found", err)
	}
}

// Another user's entry is not theirs to read the picture of.
func TestAnEntrysPictureIsTheEntryReadersOnly(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	path := unitTrack(t, t.TempDir(), "mine", "Mine", "1")
	pictured(t, path, 130)
	id := uploadPathAsking(t, ctx, svc, uc, path, true, "").ReviewEntryID
	other := &UserCtx{ID: "someone-else"}
	if _, err := svc.Ingest.ReviewEntryArt(ctx, other, id); KindOf(err) != KindNotFound {
		t.Errorf("another user's read = %v, want not found", err)
	}
	if !strings.HasPrefix(entryArtRef(t, ctx, svc, id), "entry:") {
		t.Error("the entry holds no picture to refuse")
	}
}

// fillWait bounds a wait on a picture fill or a completion a test holds:
// long for a loaded runner, and only a failing test waits it out.
const fillWait = 30 * time.Second

// holdFills stops every picture fill once it has stored an entry's
// picture and before it records it, until release closes or the test's
// context ends. Each entry a fill stops at is sent on reached.
func holdFills(t *testing.T, ctx context.Context, svc *Library) (reached <-chan string, release func()) {
	t.Helper()
	at, rel := make(chan string, 16), make(chan struct{})
	svc.Ingest.pictureFillHook = func(id string) {
		at <- id
		select {
		case <-rel:
		case <-ctx.Done():
		}
	}
	var once sync.Once
	release = func() { once.Do(func() { close(rel) }) }
	t.Cleanup(release)
	return at, release
}

// fillsDone waits out the picture fill holding the fill's lock, which a
// held fill keeps until it ends.
func fillsDone(svc *Library) {
	svc.Ingest.pictureFillMu.Lock()
	defer svc.Ingest.pictureFillMu.Unlock()
}

// heldAt waits for a held fill to stop at an entry and answers it.
func heldAt(t *testing.T, reached <-chan string) string {
	t.Helper()
	select {
	case id := <-reached:
		return id
	case <-time.After(fillWait):
		t.Fatal("no picture fill reached an entry")
		return ""
	}
}

// openBatch sends files as a music batch grouped as grouping that asks to
// be identified, leaving it open.
func openBatch(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, grouping string, paths ...string) UploadBatchDTO {
	t.Helper()
	yes := true
	b, err := svc.Ingest.CreateUploadBatch(ctx, uc, UploadBatchCreateParams{Grouping: grouping, MediaType: "music", Identify: &yes})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		uploadPathIn(t, ctx, svc, uc, p, "music", true, b.ID, "")
	}
	return b
}

// completeAside completes a batch off the test goroutine, failing when
// the completion does not answer while the test holds its fill.
func completeAside(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) UploadBatchDTO {
	t.Helper()
	done := make(chan UploadBatchDTO, 1)
	go func() {
		b, err := svc.Ingest.CompleteUploadBatch(ctx, uc, id)
		if err != nil {
			t.Error(err)
		}
		done <- b
	}()
	select {
	case b := <-done:
		return b
	case <-time.After(fillWait):
		t.Fatal("the batch's completion waited for a picture fill")
		return UploadBatchDTO{}
	}
}

// A batch answers with its entries' pictures still to read and reads them
// after its finalize lock: the entries list no art meanwhile, another
// batch completes while the fill is held, and once it ends the queue
// lists every picture, announced by one review marker for the batch.
func TestABatchReadsItsPicturesAfterItAnswers(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	first := unitTrack(t, dir, "b1", "Batch One", "1")
	second := unitTrack(t, dir, "b2", "Batch Two", "2")
	pics := map[string][]byte{"Batch One": pictured(t, first, 160), "Batch Two": pictured(t, second, 170)}
	reached, release := holdFills(t, ctx, svc)
	underLock := false
	hold := svc.Ingest.pictureFillHook
	svc.Ingest.pictureFillHook = func(id string) {
		if svc.Ingest.batchFinalizeMu.TryLock() {
			svc.Ingest.batchFinalizeMu.Unlock()
		} else {
			underLock = true
		}
		hold(id)
	}
	a := completeAside(t, ctx, svc, uc, openBatch(t, ctx, svc, uc, groupingTracks, first, second).ID)
	if len(a.ReviewEntryIDs) != 2 {
		t.Fatalf("the batch opened %d entries, want one per file", len(a.ReviewEntryIDs))
	}
	heldAt(t, reached)
	for _, id := range a.ReviewEntryIDs {
		if got := entryArtRef(t, ctx, svc, id); got != artRefPending {
			t.Errorf("art_ref while the fill is held = %q, want it pending", got)
		}
		if pid, hash := listedArt(t, ctx, svc, uc, id); pid != "" || hash != "" {
			t.Errorf("listed art while pending = %q %q, want none", pid, hash)
		}
		if _, err := svc.Ingest.ReviewEntryArt(ctx, uc, id); KindOf(err) != KindNotFound {
			t.Errorf("the entry's picture while pending = %v, want not found", err)
		}
	}
	other := completeAside(t, ctx, svc, uc, openBatch(t, ctx, svc, uc, groupingAlbum, unitTrack(t, dir, "b3", "Batch Three", "3")).ID)
	before := markers(t, ctx, svc, uc.ID, eventReview, "")
	release()
	fillsDone(svc)
	svc.Ingest.fillEntryPictures(ctx, other.ReviewEntryIDs)
	if underLock {
		t.Error("a picture fill ran under the batch finalize lock")
	}
	for _, id := range a.ReviewEntryIDs {
		_, p := decidedEntry(t, ctx, svc, id)
		pic := pics[p.Tracks[0].Title]
		if got := entryArtRef(t, ctx, svc, id); got != renditionRefPrefix+art.Hash(pic) {
			t.Errorf("%s: art_ref = %q, want its picture's", p.Tracks[0].Title, got)
		}
		if pid, hash := listedArt(t, ctx, svc, uc, id); pid != "" || hash != art.Hash(pic) {
			t.Errorf("%s: listed art = %q %q, want its picture's", p.Tracks[0].Title, pid, hash)
		}
		servesRendition(t, ctx, svc, uc, id, pic)
	}
	if got := entryArtRef(t, ctx, svc, other.ReviewEntryIDs[0]); got != "" {
		t.Errorf("the bare batch's art_ref = %q, want none", got)
	}
	if n := markers(t, ctx, svc, uc.ID, eventReview, "") - before; n != 1 {
		t.Errorf("the fills sent %d review markers, want one for the batch with pictures", n)
	}
}

// An overdue batch the janitor closes has its pictures read inline once
// the finalize lock is let go: they are in when the round ends, with one
// review marker.
func TestAnExpiredBatchReadsItsPicturesAfterItsLock(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	first := unitTrack(t, dir, "x1", "Expired One", "1")
	second := unitTrack(t, dir, "x2", "Expired Two", "2")
	pic := pictured(t, first, 190)
	pictured(t, second, 200)
	b := openBatch(t, ctx, svc, uc, groupingAlbum, first, second)
	if _, err := svc.db.Writer().ExecContext(ctx, "UPDATE upload_batches SET expires_at_ns = 1 WHERE id = ?", b.ID); err != nil {
		t.Fatal(err)
	}
	fills, opened := 0, 0
	svc.Ingest.pictureFillHook = func(string) {
		fills++
		if svc.Ingest.batchFinalizeMu.TryLock() {
			svc.Ingest.batchFinalizeMu.Unlock()
		} else {
			t.Error("the janitor's picture fill runs under the batch finalize lock")
		}
		opened = markers(t, ctx, svc, uc.ID, eventReview, "")
	}
	if !svc.Ingest.DrainExpiredUploadBatches(ctx) {
		t.Fatal("the janitor did not close the overdue batch")
	}
	row, err := svc.db.UploadBatchByID(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	ids := batchEntryIDs(row)
	if len(ids) != 1 || fills != 1 {
		t.Fatalf("entries %v and %d fills, want the album's one, read inline", ids, fills)
	}
	if got := entryArtRef(t, ctx, svc, ids[0]); got != renditionRefPrefix+art.Hash(pic) {
		t.Errorf("art_ref = %q, want the first file's picture", got)
	}
	servesRendition(t, ctx, svc, uc, ids[0], pic)
	if n := markers(t, ctx, svc, uc.ID, eventReview, "") - opened; n != 1 {
		t.Errorf("the fill sent %d review markers, want one", n)
	}
}

// A decision racing a batch's picture fill keeps its own reference.
// Taken while the fill holds a picture it stored and has not recorded: a
// skip keeps the picture for a reopen, a discard has none and Keep as is
// the item, the stored picture let go. Keep as is that read the entry
// before the fill recorded its picture lets the recorded picture go as
// its files land.
func TestADecisionRacingThePictureFillKeepsItsOwnReference(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, action string
		readFirst    bool
	}{{"skip", "skip", false}, {"discard", "discard", false}, {"as-is", "as-is", false}, {"as-is-read-first", "as-is", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			path := unitTrack(t, t.TempDir(), "race", "Racing", "1")
			pic := pictured(t, path, 210)
			reached, release := holdFills(t, ctx, svc)
			id := completeAside(t, ctx, svc, uc, openBatch(t, ctx, svc, uc, groupingAlbum, path).ID).ReviewEntryIDs[0]
			heldAt(t, reached)
			if tc.readFirst {
				planning, plan := make(chan struct{}), make(chan struct{})
				svc.Ingest.planUnitHook = func(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error) {
					close(planning)
					<-plan
					return svc.lib.ImportAcquiredUnit(ctx, files, kind, meta)
				}
				decided := make(chan error, 1)
				go func() {
					_, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, tc.action, "", "", false)
					decided <- err
				}()
				<-planning
				release()
				fillsDone(svc)
				if got := entryArtRef(t, ctx, svc, id); got != renditionRefPrefix+art.Hash(pic) {
					t.Fatalf("art_ref before the landing = %q, want the fill's picture", got)
				}
				close(plan)
				if err := <-decided; err != nil {
					t.Fatal(err)
				}
			} else {
				if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, tc.action, "", "", false); err != nil {
					t.Fatal(err)
				}
				release()
				fillsDone(svc)
			}
			status, _ := decidedEntry(t, ctx, svc, id)
			ref := entryArtRef(t, ctx, svc, id)
			switch tc.action {
			case "skip":
				if status != reviewSkipped || ref != renditionRefPrefix+art.Hash(pic) {
					t.Errorf("entry = %s with art_ref %q, want skipped with its picture", status, ref)
				}
				if _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); err != nil {
					t.Fatal(err)
				}
				servesRendition(t, ctx, svc, uc, id, pic)
				return
			case "discard":
				if status != reviewDiscarded || ref != "" {
					t.Errorf("entry = %s with art_ref %q, want discarded with none", status, ref)
				}
			default:
				if want := apiPID(PrefixTrack, entryItem(t, ctx, svc, id).PID); status != reviewAsIs || ref != want {
					t.Errorf("entry = %s with art_ref %q, want filed with its item %q", status, ref, want)
				}
			}
			if heldRendition(t, svc, id) {
				t.Error("the rendition outlived the decision")
			}
		})
	}
}

// The identify worker's write of the entry it leased leaves the picture a
// fill recorded after its read: with matching off it rewrites that row
// whole.
func TestTheIdentifyWorkerLeavesAPictureRecordedSinceItsRead(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	path := unitTrack(t, t.TempDir(), "leased", "Leased", "1")
	pic := pictured(t, path, 220)
	reached, release := holdFills(t, ctx, svc)
	id := completeAside(t, ctx, svc, uc, openBatch(t, ctx, svc, uc, groupingAlbum, path).ID).ReviewEntryIDs[0]
	heldAt(t, reached)
	leased, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !leased.Identifying || leased.ArtRef != artRefPending {
		t.Fatalf("the leased row is identifying %v with art_ref %q, want identifying and pending", leased.Identifying, leased.ArtRef)
	}
	release()
	fillsDone(svc)
	if _, err := svc.Ingest.identifyEntry(ctx, &leased, func() context.Context { return ctx }, false); err != nil {
		t.Fatal(err)
	}
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if e.Identifying {
		t.Fatal("the worker's write did not land")
	}
	if e.ArtRef != renditionRefPrefix+art.Hash(pic) {
		t.Errorf("art_ref after the worker's write = %q, want the fill's picture", e.ArtRef)
	}
}

// A stop that cuts a batch's picture fill short leaves the reference
// pending, and the next start reads it before any other fill.
func TestARestartReadsThePicturesAStopLeft(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	managed := func(c *Config) { c.Roots[0].Managed = true }
	ctx, svc, uc, stop := openServiceAt(t, dir, managed)
	path := unitTrack(t, t.TempDir(), "stopped", "Stopped", "1")
	pic := pictured(t, path, 230)
	reached, _ := holdFills(t, ctx, svc)
	id := completeAside(t, ctx, svc, uc, openBatch(t, ctx, svc, uc, groupingAlbum, path).ID).ReviewEntryIDs[0]
	heldAt(t, reached)
	stop()

	store, err := wdb.Open(context.Background(), filepath.Join(dir, "waxdeck.db"))
	if err != nil {
		t.Fatal(err)
	}
	e, err := store.ReviewEntryByID(context.Background(), id)
	store.Close()
	if err != nil {
		t.Fatal(err)
	}
	if e.ArtRef != artRefPending {
		t.Fatalf("art_ref after the stop = %q, want it pending", e.ArtRef)
	}

	ctx, svc, uc, _ = openServiceAt(t, dir, managed)
	// The start hands the fill's lock to its own fill.
	fillsDone(svc)
	if got := entryArtRef(t, ctx, svc, id); got != renditionRefPrefix+art.Hash(pic) {
		t.Errorf("art_ref after the start = %q, want the picture's", got)
	}
	servesRendition(t, ctx, svc, uc, id, pic)
}

// A fill whose record loses to a reference written after it read the
// entry lets go of the picture it stored: the writer looked for a stored
// picture before there was one.
func TestAFillThatLosesItsRecordLetsItsPictureGo(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	path := unitTrack(t, t.TempDir(), "lost", "Lost Record", "1")
	pictured(t, path, 240)
	reached, release := holdFills(t, ctx, svc)
	id := completeAside(t, ctx, svc, uc, openBatch(t, ctx, svc, uc, groupingAlbum, path).ID).ReviewEntryIDs[0]
	heldAt(t, reached)
	if !heldRendition(t, svc, id) {
		t.Fatal("the fill holds no picture before recording it")
	}
	row, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	row.ArtRef = ""
	if err := svc.db.UpdateReviewEntryArt(ctx, row); err != nil {
		t.Fatal(err)
	}
	release()
	fillsDone(svc)
	if got := entryArtRef(t, ctx, svc, id); got != "" {
		t.Errorf("art_ref = %q, want the writer's", got)
	}
	if heldRendition(t, svc, id) {
		t.Error("the picture outlived the lost record")
	}
}

// One page lists each entry with its own first item's cover: an album's
// entry its cover, an untagged rip's none though the catalog answers for
// it with its artist's photo, and neither takes the other's.
func TestAQueuePageAnswersEachEntrysOwnCover(t *testing.T) {
	t.Parallel()
	f := newDiscoveryFixture(t)
	f.sweepToQuiet(t)
	paths, err := fixtures.Generate(f.libDir,
		discoveryTrack("cov", "Covered Song", "Covered Album", 1, 1200),
		discoveryTrack("rip", "Bare Rip", "Old Rip", 1, 1300),
	)
	if err != nil {
		t.Fatal(err)
	}
	pictured(t, paths[0], 70)
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	apiCovered, _ := fixtureTrackPID(t, f.ctx, f.svc, f.uc, "Covered Song")
	apiRip, ripPID := fixtureTrackPID(t, f.ctx, f.svc, f.uc, "Bare Rip")
	rip, err := f.svc.lib.Get(f.ctx, ripPID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Editor.SetEntityArtwork(f.ctx, f.uc, "artist", apiPID(PrefixArtist, rip.ArtistPID), "front", coverPNG(t, 40), false); err != nil {
		t.Fatal(err)
	}
	coverHash, level := catalogArt(t, f.ctx, f.svc, apiCovered)
	if level != model.ArtTrack && level != model.ArtAlbum {
		t.Fatalf("the covered song answers at %s, want its own or its album's", level)
	}
	if _, level := catalogArt(t, f.ctx, f.svc, apiRip); level != model.ArtArtist {
		t.Fatalf("the rip answers at %s, want its artist's photo", level)
	}
	f.sweepToQuiet(t)
	entries := f.pendingEntries(t)
	if len(entries) != 2 {
		t.Fatalf("%d entries, want the album's and the rip's", len(entries))
	}
	for _, e := range entries {
		pid, hash := listedArt(t, f.ctx, f.svc, f.uc, e.ID)
		switch e.Title {
		case "Covered Album":
			if pid != apiCovered || hash != coverHash {
				t.Errorf("the album lists art %q %q, want %q %q", pid, hash, apiCovered, coverHash)
			}
		case "Old Rip":
			if pid != "" || hash != "" {
				t.Errorf("the rip lists art %q %q, want none", pid, hash)
			}
		default:
			t.Fatalf("an entry for %q", e.Title)
		}
	}
}

// A download's entry hands the catalog its files as the decision does:
// each picture standing in for a cover, each file with the address it
// came from.
func TestADownloadsEntryPassesItsPicturesAsStandIns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	audio := map[string][]byte{}
	for i, id := range []string{"one", "two"} {
		path := bookMP3(t, dir, id, id, time.Duration(2+i)*time.Second, 64000,
			map[string]string{"ALBUM": "Stand-in Album", "ALBUMARTIST": "Ann Author", "TRACKNUMBER": []string{"1", "2"}[i]})
		pictured(t, path, uint8(50+i))
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		audio[id] = data
	}
	src := &stagingSource{audio: audio, list: []string{"one", "two"}}
	ctx, svc, uc := acquireFixture(t, src)
	var mu sync.Mutex
	var opened, decided []waxbin.AcquiredFile
	svc.Ingest.acquiredFrontHook = func(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredFront, error) {
		mu.Lock()
		opened = append(opened, files...)
		mu.Unlock()
		return svc.lib.AcquiredUnitFront(ctx, files, kind, meta)
	}
	svc.Ingest.planUnitHook = func(ctx context.Context, files []waxbin.AcquiredFile, kind model.Kind, meta waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error) {
		mu.Lock()
		decided = append(decided, files...)
		mu.Unlock()
		return svc.lib.ImportAcquiredUnit(ctx, files, kind, meta)
	}
	if _, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLstand", false, "music", "", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	entries, err := svc.db.ListReviewEntries(ctx, "", "", 0, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].TrackCount != 2 {
		t.Fatalf("entries = %+v, want the album's one", entries)
	}
	id := entries[0].ID
	_, p := decidedEntry(t, ctx, svc, id)
	mu.Lock()
	got := append([]waxbin.AcquiredFile(nil), opened...)
	mu.Unlock()
	if len(got) != len(p.Tracks) {
		t.Fatalf("the opening handed over %d files, want the entry's %d", len(got), len(p.Tracks))
	}
	for i, f := range got {
		doc := p.Tracks[i]
		if f.Path != doc.Path || !f.PlaceholderCover || f.SourceURL == "" || f.SourceURL != doc.SourceURL {
			t.Errorf("file %d = %+v, want %s standing in, from %q", i, f, doc.Path, doc.SourceURL)
		}
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", false); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(decided) != len(got) {
		t.Fatalf("the decision handed over %d files, the opening %d", len(decided), len(got))
	}
	for i := range decided {
		if d, o := decided[i], got[i]; d.Path != o.Path || d.PlaceholderCover != o.PlaceholderCover || d.SourceURL != o.SourceURL {
			t.Errorf("file %d: the decision's %+v, the opening's %+v", i, d, o)
		}
	}
}

// joinedAlbum files a pictured track of "Unit Album" and answers the
// album it opened, by its API pid, with its cover's version.
func joinedAlbum(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) (album, hash string) {
	t.Helper()
	path := unitTrack(t, t.TempDir(), "held", "Held Song", "1")
	pictured(t, path, 250)
	id := uploadPathAsking(t, ctx, svc, uc, path, false, "").ReviewEntryID
	album = apiPID(PrefixAlbum, entryItem(t, ctx, svc, id).AlbumPID)
	hash, level := catalogArt(t, ctx, svc, album)
	if hash == "" || level != model.ArtAlbum {
		t.Fatalf("the filed album answers %q at %s, want its own cover", hash, level)
	}
	return album, hash
}

// A bare track sent to join an album the library holds lists the album's
// cover while it waits, and once filed its item's, which is the same.
func TestABareUploadJoiningAnAlbumShowsTheAlbumsCover(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	album, hash := joinedAlbum(t, ctx, svc, uc)
	id := uploadPathAsking(t, ctx, svc, uc, unitTrack(t, t.TempDir(), "joins", "Joining Song", "2"), true, "").ReviewEntryID
	if got := entryArtRef(t, ctx, svc, id); got != album {
		t.Errorf("art_ref = %q, want the album %q", got, album)
	}
	if pid, got := listedArt(t, ctx, svc, uc, id); pid != album || got != hash {
		t.Errorf("listed art = %q %q, want %q %q", pid, got, album, hash)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", false); err != nil {
		t.Fatal(err)
	}
	it := entryItem(t, ctx, svc, id)
	if apiPID(PrefixAlbum, it.AlbumPID) != album {
		t.Fatalf("the track landed on %s, want %s", it.AlbumPID, album)
	}
	want := apiPID(PrefixTrack, it.PID)
	if pid, got := listedArt(t, ctx, svc, uc, id); pid != want || got != hash {
		t.Errorf("listed art after filing = %q %q, want %q %q", pid, got, want, hash)
	}
}

// An uploader whose grants leave out the library the upload lands in is
// not shown the cover of the album it joins there. An administrator is.
func TestAJoinedAlbumsCoverIsShownOnlyToWhoCanOpenIt(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := managedUploadFixture(t, Root{Name: "other", Path: t.TempDir()})
	album, hash := joinedAlbum(t, ctx, svc, admin)
	uploader := grantedUploader(t, ctx, svc, "joiner", "other")
	id := uploadPathAsking(t, ctx, svc, uploader, unitTrack(t, t.TempDir(), "joins", "Joining Song", "2"), true, "").ReviewEntryID
	if got := entryArtRef(t, ctx, svc, id); got != album {
		t.Fatalf("art_ref = %q, want the album %q", got, album)
	}
	if pid, got := listedArt(t, ctx, svc, uploader, id); pid != "" || got != "" {
		t.Errorf("the uploader lists art %q %q, want none", pid, got)
	}
	if pid, got := listedArt(t, ctx, svc, admin, id); pid != album || got != hash {
		t.Errorf("the administrator lists art %q %q, want %q %q", pid, got, album, hash)
	}
}

// A bare further part of a book the library holds lists the book's cover
// while it waits, to an administrator, and to its uploader only when the
// uploader can reach the book.
func TestABarePartJoiningABookShowsItsCoverOnlyToWhoCanOpenIt(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := managedUploadFixture(t, Root{Name: "other", Path: t.TempDir()})
	first := tomePart(t, t.TempDir(), "tome-1", "Part One", "1", 2*time.Second)
	pictured(t, first, 254)
	held := pendingUnitOf(t, ctx, svc, admin, "audiobook", first)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, admin, held, "as-is", "", "", false); err != nil {
		t.Fatal(err)
	}
	book := apiPID(PrefixBook, landedBook(t, ctx, svc, held).PID)
	hash, _ := catalogArt(t, ctx, svc, book)
	if hash == "" {
		t.Fatal("the filed book shows no cover")
	}
	for _, c := range []struct {
		name         string
		uploader     *UserCtx
		uploaderSees bool
	}{
		{"administrator", admin, true},
		{"ungranted", grantedUploader(t, ctx, svc, "parts", "other"), false},
	} {
		id := pendingUnitOf(t, ctx, svc, c.uploader, "audiobook",
			tomePart(t, t.TempDir(), "tome-2-"+c.name, "Part Two", "2", 8*time.Second))
		if got := entryArtRef(t, ctx, svc, id); got != book {
			t.Fatalf("%s: art_ref = %q, want the book %q", c.name, got, book)
		}
		pid, got := listedArt(t, ctx, svc, c.uploader, id)
		if c.uploaderSees && (pid != book || got != hash) {
			t.Errorf("%s: the uploader lists art %q %q, want %q %q", c.name, pid, got, book, hash)
		}
		if !c.uploaderSees && (pid != "" || got != "") {
			t.Errorf("%s: the uploader lists art %q %q, want none", c.name, pid, got)
		}
		if pid, got := listedArt(t, ctx, svc, admin, id); pid != book || got != hash {
			t.Errorf("%s: the administrator lists art %q %q, want %q %q", c.name, pid, got, book, hash)
		}
	}
}

// A bare further part of a book the library holds keeps the book's cover
// once filed: it joined the book, which is what it showed while waiting.
func TestAFiledPartKeepsTheBooksCover(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := managedUploadFixture(t)
	first := tomePart(t, t.TempDir(), "tome-1", "Part One", "1", 2*time.Second)
	pictured(t, first, 254)
	held := pendingUnitOf(t, ctx, svc, admin, "audiobook", first)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, admin, held, "as-is", "", "", false); err != nil {
		t.Fatal(err)
	}
	book := apiPID(PrefixBook, landedBook(t, ctx, svc, held).PID)
	hash, _ := catalogArt(t, ctx, svc, book)
	if hash == "" {
		t.Fatal("the filed book shows no cover")
	}
	id := pendingUnitOf(t, ctx, svc, admin, "audiobook",
		tomePart(t, t.TempDir(), "tome-2", "Part Two", "2", 8*time.Second))
	if pid, got := listedArt(t, ctx, svc, admin, id); pid != book || got != hash {
		t.Fatalf("waiting, the part lists art %q %q, want the book's %q %q", pid, got, book, hash)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, admin, id, "as-is", "", "", false); err != nil {
		t.Fatal(err)
	}
	if got := entryArtRef(t, ctx, svc, id); got != book {
		t.Errorf("art_ref after filing = %q, want the book %q", got, book)
	}
	if pid, got := listedArt(t, ctx, svc, admin, id); pid != book || got != hash {
		t.Errorf("filed, the part lists art %q %q, want the book's %q %q", pid, got, book, hash)
	}
}

// An uploader whose grants leave out the library the upload lands in is
// not handed its art once filed either: the entry's track is in that
// library. An administrator is.
func TestAFiledEntrysCoverIsShownOnlyToWhoCanOpenIt(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := managedUploadFixture(t, Root{Name: "other", Path: t.TempDir()})
	_, hash := joinedAlbum(t, ctx, svc, admin)
	uploader := grantedUploader(t, ctx, svc, "joiner", "other")
	id := uploadPathAsking(t, ctx, svc, uploader, unitTrack(t, t.TempDir(), "joins", "Joining Song", "2"), true, "").ReviewEntryID
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, admin, id, "as-is", "", "", false); err != nil {
		t.Fatal(err)
	}
	track := apiPID(PrefixTrack, entryItem(t, ctx, svc, id).PID)
	if got := entryArtRef(t, ctx, svc, id); got != track {
		t.Fatalf("art_ref = %q, want the track %q", got, track)
	}
	if pid, got := listedArt(t, ctx, svc, uploader, id); pid != "" || got != "" {
		t.Errorf("the uploader lists art %q %q, want none", pid, got)
	}
	if pid, got := listedArt(t, ctx, svc, admin, id); pid != track || got != hash {
		t.Errorf("the administrator lists art %q %q, want %q %q", pid, got, track, hash)
	}
}

// An uploader granted the managed library sees, on one page, a waiting
// entry's joined album cover and a filed entry's track cover.
func TestAGrantedUploaderSeesAWaitingAndAFiledEntrysArt(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := managedUploadFixture(t, Root{Name: "other", Path: t.TempDir()})
	album, hash := joinedAlbum(t, ctx, svc, admin)
	uploader := grantedUploader(t, ctx, svc, "reacher", "lib")
	filed := uploadPathAsking(t, ctx, svc, uploader, unitTrack(t, t.TempDir(), "joins", "Joining Song", "2"), true, "").ReviewEntryID
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, admin, filed, "as-is", "", "", false); err != nil {
		t.Fatal(err)
	}
	waiting := uploadPathAsking(t, ctx, svc, uploader, unitTrack(t, t.TempDir(), "waits", "Waiting Song", "3"), true, "").ReviewEntryID
	track := apiPID(PrefixTrack, entryItem(t, ctx, svc, filed).PID)
	if pid, got := listedArt(t, ctx, svc, uploader, filed); pid != track || got != hash {
		t.Errorf("filed: the uploader lists %q %q, want %q %q", pid, got, track, hash)
	}
	if pid, got := listedArt(t, ctx, svc, uploader, waiting); pid != album || got != hash {
		t.Errorf("waiting: the uploader lists %q %q, want %q %q", pid, got, album, hash)
	}
}
