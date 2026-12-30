package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/art"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"

	"github.com/colespringer/waxdeck/fixtures"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

var errNoAnswer = errors.New("archive: 504 Gateway Timeout")

// openOwedFixture is a download with its thumbnail under covers, the worker
// on a clock of the test's.
func openOwedFixture(t *testing.T, covers *fakeReleaseCovers) (approvalFixture, *coverClock) {
	t.Helper()
	f := openApprovalFixture(t, approvalSetup{origin: model.SourceYouTube, picture: thumbnailPNG(t, 200), covers: covers})
	clock := newCoverClock()
	f.svc.Ingest.candidateCovers.now = clock.now
	return f, clock
}

// openOwedDownloads is openApprovalTracks for downloads with their thumbnails.
func openOwedDownloads(t *testing.T, covers *fakeReleaseCovers, tracks ...approvalTrack) (tracksFixture, *coverClock) {
	t.Helper()
	for i := range tracks {
		tracks[i].picture = thumbnailPNG(t, uint8(200+i))
	}
	f := openApprovalTracksWith(t, covers, func(c *Config) {
		c.SourceProviders = []source.Provider{registeredSource{typ: model.SourceYouTube}}
	}, tracks...)
	for i := range tracks {
		f.asDownload(t, i)
	}
	clock := newCoverClock()
	f.svc.Ingest.candidateCovers.now = clock.now
	return f, clock
}

// decide approves cand over the fixture's track and nothing more: what the
// approval owes waits for the worker.
func (f approvalFixture) decide(t *testing.T, cand reviewCandidateDoc) (ReviewEntryDTO, []string) {
	t.Helper()
	e := pendingMatch(t, f.ctx, f.svc, cand, f.it)
	dto, said, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	return dto, said.Warnings
}

func owedCoverRows(t *testing.T, ctx context.Context, svc *Library) []wdb.OwedLookup {
	t.Helper()
	rows, err := svc.db.OwedLookups(ctx, wdb.OwedCover)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// archiveFront is the address the test archive's large front of a release has.
func archiveFront(release string) string { return fakeArchive + "/release/" + release + "/front-1200" }

func wantFront(t *testing.T, when string, prov *model.ArtProvenance, address string) {
	t.Helper()
	if prov == nil || prov.SourceURL != address {
		t.Fatalf("%s: front = %+v, want the one from %s", when, prov, address)
	}
}

// An archive that hangs holds no approval up: it answers at once, owing the
// cover, which the worker brings once the archive is back. The entry says so.
func TestAnApprovalOwesACoverTheArchiveStalledOn(t *testing.T) {
	t.Parallel()
	release := thumbnailPNG(t, 30)
	f, clock := openOwedFixture(t, &fakeReleaseCovers{delay: time.Hour})
	thumb := f.front(t)
	dto, warnings := f.decide(t, approvedCandidate())
	if _, asked := f.covers.spentAsking(); len(asked) != 0 || hasWarning(warnings, "cover") {
		t.Fatalf("the approval asked %v and says %v, want no request and no word of a cover", asked, warnings)
	}
	if o := dto.CoverOwed; o == nil || o.Provider != "" || !o.NextTryAt.IsZero() {
		t.Errorf("the approval answers %+v of its cover, want one on its way", o)
	}
	if rows := owedCoverRows(t, f.ctx, f.svc); len(rows) != 1 || rows[0].ReleaseMBID != approvedRelease || rows[0].AlbumMBID != approvedRelease {
		t.Fatalf("owed = %+v, want the release's cover", rows)
	}

	reviews := func() int { return markers(t, f.ctx, f.svc, f.uc.ID, eventReview, dto.ID) }
	f.covers.delay, f.covers.fail = 0, errNoAnswer
	before := reviews()
	drainCovers(t, f.ctx, f.svc)
	if n := reviews() - before; n != 1 {
		t.Errorf("the first miss sent %d review markers, want 1", n)
	}
	page, _, err := f.svc.Ingest.ListReviewQueue(f.ctx, f.uc, "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for what, o := range map[string]*CoverOwedDTO{"listed": page[0].CoverOwed, "opened": detailOf(t, f.ctx, f.svc, f.uc, dto.ID).CoverOwed} {
		if o == nil || o.Provider != enrich.ProviderCoverArt || o.ProviderName != "Cover Art Archive" || !o.NextTryAt.Equal(clock.at.Add(time.Minute)) {
			t.Errorf("%s: %+v, want the archive asked again in a minute", what, o)
		}
	}
	clock.advance(time.Minute)
	drainCovers(t, f.ctx, f.svc)
	if n := reviews() - before; n != 1 {
		t.Errorf("the second miss sent a review marker of its own (%d)", n)
	}
	if rows := owedCoverRows(t, f.ctx, f.svc); len(rows) != 1 || rows[0].Attempts != 2 || rows[0].NextAtNS != clock.at.Add(2*time.Minute).UnixNano() {
		t.Fatalf("owed after two misses = %+v, want it asked again in two minutes", rows)
	}
	if now := f.front(t); now.SourceHash != thumb.SourceHash {
		t.Errorf("front with no cover found = %+v, want the thumbnail", now)
	}

	f.covers.fail, f.covers.front = nil, map[string][]byte{approvedRelease: release}
	clock.advance(2 * time.Minute)
	drainCovers(t, f.ctx, f.svc)
	wantFront(t, "once the archive is back", f.front(t), archiveFront(approvedRelease))
	if !f.locked(t) || !bytes.Equal(filePicture(t, f.path), release) {
		t.Error("the late cover is not locked and in the file")
	}
	if rows := owedCoverRows(t, f.ctx, f.svc); len(rows) != 0 {
		t.Errorf("owed after the cover came = %+v", rows)
	}
	if n := reviews() - before; n != 2 {
		t.Errorf("the end sent %d review markers, want 1", n-1)
	}
	if o := detailOf(t, f.ctx, f.svc, f.uc, dto.ID); o.CoverOwed != nil || len(o.Warnings) != 0 {
		t.Errorf("the entry reads %+v and %v in the end, want nothing owed and nothing said", o.CoverOwed, o.Warnings)
	}
}

// However many are approved in one call, each gets its release's cover, each
// asked for once.
func TestABulkApprovalCoversEveryEntryInTheEnd(t *testing.T) {
	t.Parallel()
	const n = 12
	covers := &fakeReleaseCovers{front: map[string][]byte{}, delay: 3 * time.Second}
	var tracks []approvalTrack
	var cands []reviewCandidateDoc
	for i := range n {
		title := fmt.Sprintf("Bulk Cut %02d", i)
		tracks = append(tracks, approvalTrack{title: title, album: fmt.Sprintf("Bulk Album %02d", i)})
		c := candidateOver(backlogRelease(300+i), backlogRelease(400+i), title)
		c.Title = fmt.Sprintf("The Bulk Release %02d", i)
		covers.front[c.MBID] = thumbnailPNG(t, uint8(30+i))
		cands = append(cands, c)
	}
	f, _ := openOwedDownloads(t, covers, tracks...)
	var ids []string
	for i := range f.items {
		ids = append(ids, pendingMatch(t, f.ctx, f.svc, cands[i], f.item(t, i)).ID)
	}
	for _, o := range f.svc.Ingest.DecideReviewBulk(f.ctx, f.uc, ids, "approve") {
		if !o.OK || hasWarning(o.Warnings, "cover") {
			t.Fatalf("entry %s: %s %s %v, want it approved with no word of its cover", o.EntryID, o.Code, o.Error, o.Warnings)
		}
	}
	covers.delay = 0
	drainCovers(t, f.ctx, f.svc)
	for i, c := range cands {
		wantFront(t, c.Title, f.front(t, i), archiveFront(c.MBID))
		if !bytes.Equal(filePicture(t, f.paths[i]), covers.front[c.MBID]) {
			t.Errorf("%s: its file has another picture", c.Title)
		}
	}
	if _, asked := covers.spentAsking(); len(asked) != n {
		t.Errorf("asked %v, want each release once", asked)
	}
}

// What an approval owes outlives the server that approved it.
func TestAnOwedCoverSurvivesARestart(t *testing.T) {
	t.Parallel()
	dir, release := t.TempDir(), thumbnailPNG(t, 30)
	var paths []string
	ctx, svc, uc, stop := openServiceAt(t, dir, func(c *Config) {
		c.ReleaseCovers = &fakeReleaseCovers{fail: errNoAnswer}
		var err error
		if paths, err = fixtures.Generate(c.Roots[0].Path, fixtures.Spec{
			Name: "restart", Codec: fixtures.CodecFLAC, Duration: time.Second, Tags: map[string]string{"TITLE": "Approved Cut", "ARTIST": "Test Ensemble"},
		}); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	_, pid := fixtureTrackPID(t, ctx, svc, uc, "Approved Cut")
	it, err := svc.lib.Get(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	e := pendingMatch(t, ctx, svc, approvedCandidate(), it)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, e.ID, "approve", "", "", nil); err != nil {
		t.Fatal(err)
	}
	drainCovers(t, ctx, svc)
	stop()

	ctx, svc, _, _ = openServiceAt(t, dir, func(c *Config) {
		c.ReleaseCovers = &fakeReleaseCovers{front: map[string][]byte{approvedRelease: release}}
	})
	svc.Ingest.candidateCovers.now = func() time.Time { return time.Now().Add(time.Hour) }
	drainCovers(t, ctx, svc)
	if rows := owedCoverRows(t, ctx, svc); len(rows) != 0 || !bytes.Equal(filePicture(t, paths[0]), release) {
		t.Errorf("after the restart %+v is owed and the file has the cover: %v", rows, bytes.Equal(filePicture(t, paths[0]), release))
	}
}

// Where the archive does not answer for the release, the next best shows
// meanwhile, in the catalog alone: the release's own takes its place, and the
// file is written once.
func TestAStandInGivesWayToTheReleasesCover(t *testing.T) {
	t.Parallel()
	thumb, release, group := thumbnailPNG(t, 200), thumbnailPNG(t, 30), thumbnailPNG(t, 70)
	f, clock := openOwedFixture(t, &fakeReleaseCovers{fail: errNoAnswer, group: map[string][]byte{approvedGroup: group}})
	dto, _ := f.decide(t, approvedCandidate())
	drainCovers(t, f.ctx, f.svc)
	wantFront(t, "the release unanswered", f.front(t), fakeArchive+"/release-group/"+approvedGroup+"/front-1200")
	if !bytes.Equal(filePicture(t, f.path), thumb) {
		t.Error("the stand-in went into the file")
	}
	if o := detailOf(t, f.ctx, f.svc, f.uc, dto.ID).CoverOwed; o == nil || o.Provider != enrich.ProviderCoverArt {
		t.Errorf("owed = %+v, want the archive named", o)
	}
	f.covers.forget()
	clock.advance(time.Minute)
	drainCovers(t, f.ctx, f.svc)
	if _, asked := f.covers.spentAsking(); !slices.Equal(asked, []string{"release/" + approvedRelease}) {
		t.Errorf("with a stand-in up the archive was asked %v, want the release alone", asked)
	}

	f.covers.front = map[string][]byte{approvedRelease: release}
	clock.advance(time.Hour)
	drainCovers(t, f.ctx, f.svc)
	wantFront(t, "the release answered", f.front(t), archiveFront(approvedRelease))
	if !bytes.Equal(filePicture(t, f.path), release) {
		t.Error("the release's cover is not in the file")
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, dto.ID); err != nil {
		t.Fatal(err)
	}
	if got := rankOf(f.ctx, f.svc, f.it.PID); got != artRankDownload || !bytes.Equal(filePicture(t, f.path), thumb) {
		t.Errorf("the front ranks %d after the revert, want the thumbnail (%d), not the stand-in", got, artRankDownload)
	}
}

// The cover the review rows drew shows as the decision answers, and the large
// one is what the file gets.
func TestTheRowsCoverShowsAtOnceAndTheLargeOneGoesIntoTheFile(t *testing.T) {
	t.Parallel()
	small, large, thumb := thumbnailPNG(t, 30), thumbnailPNG(t, 31), thumbnailPNG(t, 200)
	f, _ := openOwedFixture(t, &fakeReleaseCovers{large: map[string][]byte{approvedRelease: large}})
	f.storeCover(t, approvedRelease, small)
	f.decide(t, approvedCandidate())
	wantFront(t, "as the decision answers", f.front(t), fakeArchive+"/release/"+approvedRelease+"/front-500")
	if !f.locked(t) || !bytes.Equal(filePicture(t, f.path), thumb) {
		t.Error("the small cover is not locked, or went into the file")
	}
	drainCovers(t, f.ctx, f.svc)
	wantFront(t, "paid", f.front(t), archiveFront(approvedRelease))
	if !bytes.Equal(filePicture(t, f.path), large) {
		t.Error("the file does not have the large cover")
	}
	if st := f.svc.Ingest.candidateCovers.state(mustKey(releaseCoverKey(approvedRelease))); st.hash == "" || len(owedCoverRows(t, f.ctx, f.svc)) != 0 {
		t.Errorf("the store reads %+v and %v is owed, want the small one kept and nothing owed", st, owedCoverRows(t, f.ctx, f.svc))
	}
}

// Whoever sets, clears or pins the front has the last word, on the track or
// on its album. A pinned approval's cover still goes into the file.
func TestACoverSetByHandEndsTheOwedOne(t *testing.T) {
	t.Parallel()
	small, mine := thumbnailPNG(t, 30), thumbnailPNG(t, 120)
	for name, c := range map[string]struct {
		change func(t *testing.T, f approvalFixture, item string)
		file   []byte
	}{
		"set": {func(t *testing.T, f approvalFixture, item string) {
			if _, err := f.svc.Editor.SetItemArtwork(f.ctx, f.uc, item, "", mine, true, false); err != nil {
				t.Fatal(err)
			}
		}, mine},
		"cleared": {func(t *testing.T, f approvalFixture, item string) {
			if err := f.svc.Editor.ClearItemArtwork(f.ctx, f.uc, item, ""); err != nil {
				t.Fatal(err)
			}
		}, thumbnailPNG(t, 200)},
		"pinned": {func(t *testing.T, f approvalFixture, item string) {
			if _, err := f.svc.Editor.SetItemLocks(f.ctx, f.uc, item, []string{"art"}, true); err != nil {
				t.Fatal(err)
			}
		}, small},
		"on the album": {func(t *testing.T, f approvalFixture, _ string) {
			it, err := f.svc.lib.Get(f.ctx, f.it.PID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.Editor.SetEntityArtwork(f.ctx, f.uc, "album", apiPID(PrefixAlbum, it.AlbumPID), "", mine, true); err != nil {
				t.Fatal(err)
			}
		}, mine},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := openOwedFixture(t, &fakeReleaseCovers{large: map[string][]byte{approvedRelease: thumbnailPNG(t, 31)}})
			f.storeCover(t, approvedRelease, small)
			dto, _ := f.decide(t, approvedCandidate())
			if len(owedCoverRows(t, f.ctx, f.svc)) != 1 {
				t.Fatal("the approval owes no cover")
			}
			c.change(t, f, apiPID(PrefixTrack, f.it.PID))
			before := f.front(t)
			if name == "on the album" {
				// Which is the song's too, as its wait ends.
				before.SourceHash = art.Hash(mine)
			}
			if rows := owedCoverRows(t, f.ctx, f.svc); name != "on the album" && len(rows) != 0 {
				t.Errorf("owed straight after = %+v, want nothing", rows)
			}
			drainCovers(t, f.ctx, f.svc)
			if after := f.front(t); before == nil != (after == nil) || after != nil && after.SourceHash != before.SourceHash {
				t.Errorf("front %+v became %+v, want it kept", before, after)
			}
			if !bytes.Equal(filePicture(t, f.path), c.file) {
				t.Error("the file has another picture than it should")
			}
			if rows := owedCoverRows(t, f.ctx, f.svc); len(rows) != 0 {
				t.Errorf("owed in the end = %+v, want nothing", rows)
			}
			if o := detailOf(t, f.ctx, f.svc, f.uc, dto.ID).CoverOwed; o != nil {
				t.Errorf("the entry still waits for a cover: %+v", o)
			}
		})
	}
}

// Another release on the track's album, by hand or by a later approval, ends
// what the first one owed.
func TestAChangedReleaseDropsTheOwedCover(t *testing.T) {
	t.Parallel()
	other := approvedCandidate()
	other.MBID, other.ReleaseGroupMBID = rematchRelease, rematchGroup
	t.Run("by hand", func(t *testing.T) {
		t.Parallel()
		f, clock := openOwedFixture(t, &fakeReleaseCovers{fail: errNoAnswer})
		f.decide(t, approvedCandidate())
		drainCovers(t, f.ctx, f.svc)
		it, err := f.svc.lib.Get(f.ctx, f.it.PID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, it.AlbumPID, map[string]string{"mbid": rematchRelease}, waxbin.EntityEditOptions{Lock: model.LockOn, Force: true}); err != nil {
			t.Fatal(err)
		}
		f.covers.forget()
		f.covers.front = map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}
		clock.advance(time.Hour)
		drainCovers(t, f.ctx, f.svc)
		if _, asked := f.covers.spentAsking(); len(asked) != 0 || len(owedCoverRows(t, f.ctx, f.svc)) != 0 {
			t.Errorf("asked %v and owed %+v, want neither", asked, owedCoverRows(t, f.ctx, f.svc))
		}
		if got := rankOf(f.ctx, f.svc, f.it.PID); got != artRankDownload {
			t.Errorf("the front ranks %d, want the thumbnail still", got)
		}
	})
	t.Run("by a later approval", func(t *testing.T) {
		t.Parallel()
		f, clock := openOwedFixture(t, &fakeReleaseCovers{fail: errNoAnswer})
		f.decide(t, approvedCandidate())
		f.decide(t, other)
		if rows := owedCoverRows(t, f.ctx, f.svc); len(rows) != 1 || rows[0].ReleaseMBID != rematchRelease {
			t.Fatalf("owed = %+v, want the later release's cover alone", rows)
		}
		f.covers.front = map[string][]byte{approvedRelease: thumbnailPNG(t, 30), rematchRelease: thumbnailPNG(t, 60)}
		clock.advance(time.Hour)
		drainCovers(t, f.ctx, f.svc)
		wantFront(t, "paid", f.front(t), archiveFront(rematchRelease))
	})
}

// Two songs of one release approved apart are paid by one request.
func TestTwoTracksOwedOneReleaseAskOnce(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}}
	f, _ := openOwedDownloads(t, covers, approvalTrack{title: "First Cut", album: "First Album"}, approvalTrack{title: "Second Cut", album: "Second Album"})
	for i, title := range []string{"First Cut", "Second Cut"} {
		e := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, title), f.items[i])
		if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); !slices.Equal(asked, []string{"release/" + approvedRelease}) {
		t.Errorf("asked %v, want the release once", asked)
	}
	for i := range f.items {
		wantFront(t, f.items[i].Title, f.front(t, i), archiveFront(approvedRelease))
	}
}

// A download that joins an album whose cover somebody chose shows that one:
// no approval's goes over it on the track.
func TestATrackJoiningAHandCoveredAlbumTakesNoCover(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}}
	f, _ := openOwedDownloads(t, covers, approvalTrack{title: "Held Cut", album: "Held Album"}, approvalTrack{title: "New Cut", album: "New Album"})
	album := f.items[0].AlbumPID
	if _, err := f.svc.lib.EditEntity(f.ctx, model.MergeAlbum, album, map[string]string{"mbid": approvedRelease}, waxbin.EntityEditOptions{Lock: model.LockOn}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Editor.SetEntityArtwork(f.ctx, f.uc, "album", apiPID(PrefixAlbum, album), "", thumbnailPNG(t, 120), false); err != nil {
		t.Fatal(err)
	}
	putCoverOK(t, f.svc.Ingest.candidateCovers, mustKey(releaseCoverKey(approvedRelease)), thumbnailPNG(t, 30), coverBackground)
	e := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "New Cut"), f.items[1])
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if got := f.item(t, 1).AlbumPID; got != album {
		t.Fatalf("the song is on %s, want the album %s that holds the release", got, album)
	}
	drainCovers(t, f.ctx, f.svc)
	if _, asked := covers.spentAsking(); len(asked) != 0 {
		t.Errorf("asked %v for a cover nobody would take", asked)
	}
	roles, err := f.svc.lib.ArtRoles(f.ctx, model.EntityRef{Type: model.ArtTrack, PID: f.items[1].PID})
	if err != nil {
		t.Fatal(err)
	}
	if len(roles) != 1 || !roles[0].Placeholder || roles[0].Locked {
		t.Errorf("the song's own front = %+v, want its thumbnail as it was", roles)
	}
}

// A cover that came late comes off with the approval like any other.
func TestARevertAfterALateCoverRestoresTheThumbnail(t *testing.T) {
	t.Parallel()
	thumb := thumbnailPNG(t, 200)
	f, _ := openOwedFixture(t, &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}})
	before := f.front(t)
	dto, _ := f.decide(t, approvedCandidate())
	drainCovers(t, f.ctx, f.svc)
	wantFront(t, "paid", f.front(t), archiveFront(approvedRelease))
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, dto.ID); err != nil {
		t.Fatal(err)
	}
	after := f.front(t)
	if after == nil || after.SourceHash != before.SourceHash || after.Source != before.Source || !after.Placeholder || f.locked(t) {
		t.Errorf("front after the revert = %+v, want the thumbnail as it was (%+v)", after, before)
	}
	if !bytes.Equal(filePicture(t, f.path), thumb) {
		t.Error("the file's picture is not the thumbnail again")
	}
}

// A stop between what a revert needs and the late cover itself leaves a
// revert that restores the thumbnail, and a worker that finishes, whichever
// side of the write it fell on.
func TestARevertAfterAStopBeforeTheLateCoverRestoresTheThumbnail(t *testing.T) {
	t.Parallel()
	for _, stored := range []bool{false, true} {
		for _, at := range []string{"late cover", "late cover's file"} {
			for _, then := range []string{"reverted", "finished"} {
				t.Run(fmt.Sprintf("%s, stored %v, %s", at, stored, then), func(t *testing.T) {
					t.Parallel()
					thumb, large := thumbnailPNG(t, 200), thumbnailPNG(t, 31)
					f, clock := openOwedFixture(t, &fakeReleaseCovers{large: map[string][]byte{approvedRelease: large}})
					if stored {
						f.storeCover(t, approvedRelease, thumbnailPNG(t, 30))
					}
					before := f.front(t)
					dto, _ := f.decide(t, approvedCandidate())
					stopped := false
					f.svc.Ingest.joinStepHook = func(what string) error {
						if what == at {
							stopped = true
							return errors.New("the server stopped")
						}
						return nil
					}
					drainCovers(t, f.ctx, f.svc)
					if !stopped {
						t.Fatalf("the worker never reached %q", at)
					}
					f.svc.Ingest.joinStepHook = nil
					if then == "finished" {
						clock.advance(time.Hour)
						drainCovers(t, f.ctx, f.svc)
						wantFront(t, "the next run", f.front(t), archiveFront(approvedRelease))
						if !bytes.Equal(filePicture(t, f.path), large) {
							t.Error("the next run left the file without the cover")
						}
					}
					if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, dto.ID); err != nil {
						t.Fatal(err)
					}
					if after := f.front(t); after == nil || after.SourceHash != before.SourceHash || !after.Placeholder || f.locked(t) {
						t.Errorf("front after the revert = %+v, want the thumbnail as it was (%+v)", after, before)
					}
					if !bytes.Equal(filePicture(t, f.path), thumb) {
						t.Error("the file's picture is not the thumbnail again")
					}
				})
			}
		}
	}
}

// An Undo that meets the late cover being written waits for it, and one that
// meets a decision is refused at once.
func TestAnUndoWaitsForALateCover(t *testing.T) {
	t.Parallel()
	f, _ := openOwedFixture(t, &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}})
	dto, _ := f.decide(t, approvedCandidate())
	writing, goOn := make(chan struct{}), make(chan struct{})
	f.svc.Ingest.resolveArtHook = func(ctx context.Context, ref model.EntityRef, role model.ArtRole, size int) (*model.ArtBlob, error) {
		close(writing)
		<-goOn
		return f.svc.lib.ResolveArt(ctx, ref, role, size)
	}
	paid := make(chan struct{})
	go func() {
		defer close(paid)
		f.svc.Ingest.drainCandidateCovers(f.ctx)
	}()
	<-writing
	undone := make(chan BulkOutcome)
	go func() { undone <- f.svc.Ingest.RevertReviewBulk(f.ctx, f.uc, []string{dto.ID})[0] }()
	select {
	case o := <-undone:
		t.Fatalf("the undo answered %+v with the cover being written", o)
	case <-time.After(100 * time.Millisecond):
	}
	close(goOn)
	if o := <-undone; !o.OK {
		t.Fatalf("the undo was refused: %s %s", o.Code, o.Error)
	}
	<-paid
	if got := rankOf(f.ctx, f.svc, f.it.PID); got != artRankDownload {
		t.Errorf("the front ranks %d after the undo, want the thumbnail", got)
	}

	again, _ := f.decide(t, approvedCandidate())
	release, ok := f.svc.Ingest.claimEntry(again.ID)
	if !ok {
		t.Fatal("the entry is held")
	}
	defer release()
	began := time.Now()
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, again.ID); !isEntryBusy(err) || time.Since(began) > time.Second {
		t.Errorf("an undo under a decision = %v after %v, want it refused at once", err, time.Since(began))
	}
}

// Deezer has a release's own cover by its barcode, which the approval sends.
func TestAnApprovalAsksDeezerWithTheReleasesBarcode(t *testing.T) {
	t.Parallel()
	const barcode = "5099749534728"
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 200, 200))); err != nil {
		t.Fatal(err)
	}
	var searched atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/album/upc:"+barcode:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id": 7, "title": "The Release", "cover_xl": "https://%s/images/cover.png"}`, r.Host)
		case r.URL.Path == "/images/cover.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(picture.Bytes())
		default:
			searched.Add(1)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200), covers: &fakeReleaseCovers{},
		providers: []enrich.Provider{providers.NewDeezer(providers.DeezerConfig{BaseURL: srv.URL, HTTPClient: srv.Client(), MinInterval: time.Nanosecond})},
	})
	cand := approvedCandidate()
	cand.Barcode = barcode
	f.decide(t, cand)
	drainCovers(t, f.ctx, f.svc)
	if prov := f.front(t); prov == nil || prov.Provider != "deezer" || prov.SourceURL != srv.URL+"/images/cover.png" || !f.locked(t) {
		t.Errorf("front = %+v, want Deezer's cover of the barcode, locked", prov)
	}
	if !bytes.Equal(filePicture(t, f.path), picture.Bytes()) || searched.Load() != 0 {
		t.Errorf("the file has the cover: %v, and Deezer was searched by name %d times", bytes.Equal(filePicture(t, f.path), picture.Bytes()), searched.Load())
	}
}

// coverNotices is what an account's inbox says of covers nobody has, with how
// many each row counts.
func coverNotices(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) (told []string) {
	t.Helper()
	page, err := svc.Integrations.Notifications(ctx, uc, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range page.Notifications {
		if n.Event == "cover-not-found" {
			told = append(told, fmt.Sprintf("%d: %s", n.Count, n.Body))
		}
	}
	return told
}

// A release no source has a cover for is said once: on the entry, by track,
// and in one row of the inbox of whoever approved it, however many entries
// come to it.
func TestACoverNobodyHasIsSaidOnce(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{}
	f, clock := openOwedDownloads(t, covers, approvalTrack{title: "One", album: "Bare Album"}, approvalTrack{title: "Two", album: "Bare Album"},
		approvalTrack{title: "Three", album: "Barer Album"})
	e := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "One", "Two"), f.items[0], f.items[1])
	_, said, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil)
	if err != nil || hasWarning(said.Warnings, "cover") {
		t.Fatalf("the approval says %q, %v, want nothing of a cover yet", said.Warnings, err)
	}
	drainCovers(t, f.ctx, f.svc)
	third := candidateOver(rematchRelease, rematchGroup, "Three")
	third.Title = "The Other Release"
	f.approve(t, third, 2)
	var want []string
	for _, p := range f.paths[:2] {
		want = append(want, filepath.Base(p)+": no cover found for the release; it keeps the cover it had")
	}
	if got := detailOf(t, f.ctx, f.svc, f.uc, e.ID).Warnings; !slices.Equal(got, want) {
		t.Errorf("the entry keeps %q, want %q", got, want)
	}
	clock.advance(24 * time.Hour)
	drainCovers(t, f.ctx, f.svc)
	if told := coverNotices(t, f.ctx, f.svc, f.uc); len(told) != 1 || !strings.HasPrefix(told[0], "2: The Release Artist: The Other Release") {
		t.Errorf("the inbox holds %q, want one row counting both", told)
	}
}

// Seven days of no answer end the wait, and the entry says the same.
func TestAnArchiveSilentForAWeekEndsTheWait(t *testing.T) {
	t.Parallel()
	f, clock := openOwedFixture(t, &fakeReleaseCovers{fail: errNoAnswer})
	dto, _ := f.decide(t, approvedCandidate())
	for range 60 {
		drainCovers(t, f.ctx, f.svc)
		clock.advance(6 * time.Hour)
	}
	if rows := owedCoverRows(t, f.ctx, f.svc); len(rows) != 0 {
		t.Errorf("owed after two weeks = %+v", rows)
	}
	if _, asked := f.covers.spentAsking(); len(asked) != 2*29 {
		t.Errorf("the archive was asked %d times, want for the release and its group every six hours of seven days", len(asked))
	}
	if d := detailOf(t, f.ctx, f.svc, f.uc, dto.ID); !hasWarning(d.Warnings, "no cover found") || d.CoverOwed != nil {
		t.Errorf("the entry reads %q and %+v, want the missing cover named and nothing awaited", d.Warnings, d.CoverOwed)
	}
}

// An archive left alone costs what is owed no attempt: it is due as the rest
// ends. The background's own covers wait it out, and an entry somebody opens
// is asked for all the same.
func TestARestingArchiveIsAskedForWhatPeopleOpenAlone(t *testing.T) {
	t.Parallel()
	f, clock := openOwedFixture(t, &fakeReleaseCovers{})
	until := clock.at.Add(10 * time.Minute)
	f.covers.fail = &providers.RestingError{Source: enrich.ProviderCoverArt, Until: until}
	f.decide(t, approvedCandidate())
	base := time.Now().UnixNano()
	pendingCovers(t, f.ctx, f.svc, "rv-01OLD", "", base, coverCand(coverRelease1, ""))
	pendingCovers(t, f.ctx, f.svc, "rv-02NEW", "", base+1, coverCand(coverRelease2, ""))
	drainCovers(t, f.ctx, f.svc)
	if rows := owedCoverRows(t, f.ctx, f.svc); len(rows) != 1 || rows[0].Attempts != 0 || rows[0].NextAtNS != until.UnixNano() || rows[0].LastSource != enrich.ProviderCoverArt {
		t.Errorf("owed = %+v, want it due as the rest ends with no attempt spent", rows)
	}
	if _, asked := f.covers.spentAsking(); len(asked) != 3 {
		t.Errorf("asked %v, want the approval's two and one of the background's", asked)
	}
	if fails := f.svc.Ingest.coverWork.fails; len(fails) != 0 {
		t.Errorf("the rest counted as failures of %v", fails)
	}
	f.covers.forget()
	if _, err := f.svc.Ingest.GetReviewEntry(f.ctx, f.uc, "rv-01OLD"); err != nil {
		t.Fatal(err)
	}
	f.covers.fail, f.covers.front = nil, map[string][]byte{coverRelease1: thumbnailPNG(t, 10), coverRelease2: thumbnailPNG(t, 20), approvedRelease: thumbnailPNG(t, 30)}
	drainCovers(t, f.ctx, f.svc)
	if _, asked := f.covers.spentAsking(); !slices.Equal(asked, []string{"release/" + coverRelease1}) {
		t.Errorf("in the rest asked %v, want the opened entry's alone", asked)
	}
	clock.advance(10 * time.Minute)
	drainCovers(t, f.ctx, f.svc)
	if _, asked := f.covers.spentAsking(); !slices.Equal(asked[1:], []string{"release/" + approvedRelease, "release/" + coverRelease2}) {
		t.Errorf("after the rest asked %v, want what is owed and then the rest", asked[1:])
	}
}

// An entry somebody else is changing is taken up again seconds later, with no
// attempt spent.
func TestAnOwedCoverWaitsOutAnEntryBeingChanged(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}}
	f, clock := openOwedFixture(t, covers)
	dto, _ := f.decide(t, approvedCandidate())
	for _, held := range []string{dto.ID, string(f.it.PID)} {
		release, ok := f.svc.Ingest.claimEntry(held)
		if !ok {
			t.Fatalf("%s is held", held)
		}
		drainCovers(t, f.ctx, f.svc)
		if rows := owedCoverRows(t, f.ctx, f.svc); len(rows) != 1 || rows[0].Attempts != 0 || rows[0].LastSource != "" || rows[0].NextAtNS != clock.at.Add(owedBusyRetry).UnixNano() {
			t.Errorf("owed with %s held = %+v, want it due in seconds with no attempt spent", held, rows)
		}
		release()
		clock.advance(owedBusyRetry)
	}
	if _, asked := covers.spentAsking(); len(asked) != 0 {
		t.Errorf("asked for %v, which nobody could be given", asked)
	}
	// A decision shows what it owes a moment before it lets go.
	release, _ := f.svc.Ingest.claimEntry(dto.ID)
	time.AfterFunc(100*time.Millisecond, release)
	drainCovers(t, f.ctx, f.svc)
	wantFront(t, "let go", f.front(t), archiveFront(approvedRelease))
	if _, asked := covers.spentAsking(); len(asked) != 1 {
		t.Errorf("asked for %v, want the cover once", asked)
	}
}

// The worker wakes by itself when the next cover owed is due.
func TestTheCoverWorkerWakesForWhatIsDueNext(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{
		origin: model.SourceYouTube, picture: thumbnailPNG(t, 200),
		covers: &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}},
	})
	f.decide(t, approvedCandidate())
	row := owedCoverRows(t, f.ctx, f.svc)[0]
	row.NextAtNS = time.Now().Add(500 * time.Millisecond).UnixNano()
	if err := f.svc.db.PutOffOwedLookup(f.ctx, row); err != nil {
		t.Fatal(err)
	}
	// The wake the approval left.
	<-f.svc.Ingest.coverWork.wake
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan error)
	go func() { done <- f.svc.Ingest.RunCandidateCovers(ctx) }()
	for began := time.Now(); len(owedCoverRows(t, f.ctx, f.svc)) > 0; time.Sleep(20 * time.Millisecond) {
		if time.Since(began) > 30*time.Second {
			t.Error("the worker slept past what was due")
			break
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// An approval's cover and its credits come from two workers at much the same
// time: the second waits for the first, and neither for a decision for long.
func TestTwoPaymentsOfAnEntryTakeTurns(t *testing.T) {
	t.Parallel()
	l := &Ingest{core: &core{}}
	_, first, ok := l.claimToPay("rv-1")
	if !ok {
		t.Fatal("the entry was free")
	}
	time.AfterFunc(50*time.Millisecond, first)
	_, second, ok := l.claimToPay("rv-1")
	if !ok {
		t.Fatal("the second payment did not wait for the first")
	}
	second()
	decision, _ := l.claimEntry("rv-1")
	defer decision()
	began := time.Now()
	if _, _, ok := l.claimToPay("rv-1"); ok || time.Since(began) > 2*time.Second {
		t.Fatalf("beside a decision that goes on: claimed %v after %v, want refused after a moment", ok, time.Since(began))
	}
}

// An undo marks the thumbnail it puts back a stand-in, and no other picture:
// downloads beside a ripped song each get their own back, the ripped one keeps
// its cover, and approved again each file has the release's.
func TestAnUndoMarksTheThumbnailsAlone(t *testing.T) {
	t.Parallel()
	small, large, own := thumbnailPNG(t, 30), thumbnailPNG(t, 31), thumbnailPNG(t, 220)
	thumbs := [][]byte{thumbnailPNG(t, 200), thumbnailPNG(t, 201)}
	f := openApprovalTracks(t, &fakeReleaseCovers{large: map[string][]byte{approvedRelease: large}},
		approvalTrack{title: "Al One", album: "Al", picture: thumbs[0]},
		approvalTrack{title: "Al Two", album: "Al", picture: thumbs[1]},
		approvalTrack{title: "Al Three", album: "Al", picture: own})
	f.asDownload(t, 0)
	f.asDownload(t, 1)
	putCoverOK(t, f.svc.Ingest.candidateCovers, mustKey(releaseCoverKey(approvedRelease)), small, coverBackground)
	cand := candidateOver(approvedRelease, approvedGroup, "Al One", "Al Two", "Al Three")
	id, _ := f.approve(t, cand, 0, 1, 2)
	f.revert(t, id)
	for i, want := range [][]byte{thumbs[0], thumbs[1], own} {
		slot, err := f.svc.Editor.frontSlot(f.ctx, model.EntityRef{Type: model.ArtTrack, PID: f.items[i].PID})
		if err != nil || slot.Placeholder != (i < 2) || slot.Locked {
			t.Errorf("track %d undone: front %+v, %v", i, slot, err)
		}
		if !bytes.Equal(filePicture(t, f.paths[i]), want) {
			t.Errorf("track %d undone: its file has another picture than before", i)
		}
	}
	f.approve(t, cand, 0, 1, 2)
	for i, want := range [][]byte{large, large, own} {
		if !bytes.Equal(filePicture(t, f.paths[i]), want) {
			t.Errorf("track %d approved again: its file has another picture than it should", i)
		}
	}
}

// A cover somebody sets on a track while the ones before it are being paid stays.
func TestACoverSetWhileAnAlbumIsPaidStays(t *testing.T) {
	t.Parallel()
	mine := thumbnailPNG(t, 120)
	f, _ := openOwedDownloads(t, &fakeReleaseCovers{large: map[string][]byte{approvedRelease: thumbnailPNG(t, 31)}},
		approvalTrack{title: "Al One", album: "Al"}, approvalTrack{title: "Al Two", album: "Al"})
	putCoverOK(t, f.svc.Ingest.candidateCovers, mustKey(releaseCoverKey(approvedRelease)), thumbnailPNG(t, 30), coverBackground)
	e := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "Al One", "Al Two"), f.items...)
	f.decide(t, e.ID, "approve")
	// The worker pays in the order of the pids.
	last := 0
	if f.items[1].PID > f.items[0].PID {
		last = 1
	}
	set := false
	f.svc.Ingest.joinStepHook = func(what string) error {
		if what == "late cover's file" && !set {
			set = true
			if _, err := f.svc.Editor.SetItemArtwork(f.ctx, f.uc, apiPID(PrefixTrack, f.items[last].PID), "", mine, true, true); err != nil {
				t.Error(err)
			}
		}
		return nil
	}
	drainCovers(t, f.ctx, f.svc)
	if front := f.front(t, last); !set || front == nil || front.Source != model.SourceUser || !slices.Equal(filePicture(t, f.paths[last]), mine) {
		t.Errorf("front = %+v, want the cover set by hand, in the file too", front)
	}
}

// A person's cover for the album, set while its song still waits for the large
// one or once that is there, is the song's from then on: nothing is owed to
// its file, and an undo leaves it.
func TestACoverSetByHandOnTheAlbumIsTheSongs(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]bool{"while it waits": false, "once it is there": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mine := thumbnailPNG(t, 120)
			f, _ := openOwedDownloads(t, &fakeReleaseCovers{large: map[string][]byte{approvedRelease: thumbnailPNG(t, 31)}},
				approvalTrack{title: "Al One", album: "Al"})
			putCoverOK(t, f.svc.Ingest.candidateCovers, mustKey(releaseCoverKey(approvedRelease)), thumbnailPNG(t, 30), coverBackground)
			e := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "Al One"), f.items...)
			f.decide(t, e.ID, "approve")
			if late {
				drainCovers(t, f.ctx, f.svc)
			}
			it, err := f.svc.lib.Get(f.ctx, f.items[0].PID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.Editor.SetEntityArtwork(f.ctx, f.uc, "album", apiPID(PrefixAlbum, it.AlbumPID), "", mine, true); err != nil {
				t.Fatal(err)
			}
			drainCovers(t, f.ctx, f.svc)
			check := func(when string) {
				t.Helper()
				if !bytes.Equal(filePicture(t, f.paths[0]), mine) {
					t.Errorf("%s: the file has another picture than the one set by hand", when)
				}
				if drift, err := f.svc.Ingest.itemWriteDrift(f.ctx, it); err != nil || slices.Contains(drift.owed, model.OwedArt) {
					t.Errorf("%s: the file is owed %v, %v; want no picture", when, drift.owed, err)
				}
			}
			check("set by hand")
			f.revert(t, e.ID)
			check("undone")
		})
	}
}

// An album's cover a person had set before is no word on what the approval
// replaced: a song that comes back to that album has its own picture again.
func TestAnUndoToAnAlbumCoveredByHandGivesTheSongItsOwn(t *testing.T) {
	t.Parallel()
	f, _ := openOwedDownloads(t, &fakeReleaseCovers{large: map[string][]byte{approvedRelease: thumbnailPNG(t, 31)}},
		approvalTrack{title: "Al One", album: "Al"}, approvalTrack{title: "Al Two", album: "Al"})
	if _, err := f.svc.Editor.SetEntityArtwork(f.ctx, f.uc, "album", apiPID(PrefixAlbum, f.items[0].AlbumPID), "", thumbnailPNG(t, 120), false); err != nil {
		t.Fatal(err)
	}
	before := filePicture(t, f.paths[0])
	cand := candidateOver(approvedRelease, approvedGroup, "Al One")
	cand.Title = "Elsewhere"
	id, _ := f.approve(t, cand, 0)
	if bytes.Equal(filePicture(t, f.paths[0]), before) {
		t.Fatal("the approval gave the song no cover on its new album")
	}
	f.revert(t, id)
	if it, err := f.svc.lib.Get(f.ctx, f.items[0].PID); err != nil || it.AlbumPID != f.items[0].AlbumPID {
		t.Fatalf("the song is not back on its album (%v)", err)
	}
	if !bytes.Equal(filePicture(t, f.paths[0]), before) {
		t.Error("undone: the file has another picture than before")
	}
}

// A song put right onto an album whose cover a person chose takes that one, not
// the wrong release's any longer, whatever cover the right one has, and undone
// twice it has its thumbnail.
func TestASongPutRightOntoAnAlbumCoveredByHandTakesItsCover(t *testing.T) {
	t.Parallel()
	mine, wrong, right := thumbnailPNG(t, 120), thumbnailPNG(t, 31), thumbnailPNG(t, 32)
	for name, c := range map[string]struct {
		large map[string][]byte
		small []byte
	}{
		"to be fetched":     {large: map[string][]byte{approvedRelease: wrong, rematchRelease: right}},
		"small one in hand": {large: map[string][]byte{approvedRelease: wrong, rematchRelease: right}, small: thumbnailPNG(t, 33)},
		"nobody has one":    {large: map[string][]byte{approvedRelease: wrong}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := openOwedDownloads(t, &fakeReleaseCovers{large: c.large},
				approvalTrack{title: "Al One", album: "Al"},
				approvalTrack{title: "Al Two", album: "Right", tags: map[string]string{"MUSICBRAINZ_ALBUMID": rematchRelease, "MUSICBRAINZ_RELEASEGROUPID": rematchGroup}})
			thumb := filePicture(t, f.paths[0])
			if _, err := f.svc.Editor.SetEntityArtwork(f.ctx, f.uc, "album", apiPID(PrefixAlbum, f.items[1].AlbumPID), "", mine, false); err != nil {
				t.Fatal(err)
			}
			want := func(when string, picture []byte) {
				t.Helper()
				slot, err := f.svc.Editor.frontSlot(f.ctx, model.EntityRef{Type: model.ArtTrack, PID: f.items[0].PID})
				if err != nil || slot.SourceHash != art.Hash(picture) || !bytes.Equal(filePicture(t, f.paths[0]), picture) {
					t.Errorf("%s: the song's own front is %+v (%v), or its file has another", when, slot, err)
				}
			}
			first, _ := f.approve(t, candidateOver(approvedRelease, approvedGroup, "Al One"), 0)
			want("approved wrongly", wrong)
			if c.small != nil {
				putCoverOK(t, f.svc.Ingest.candidateCovers, mustKey(releaseCoverKey(rematchRelease)), c.small, coverBackground)
			}
			cand := candidateOver(rematchRelease, rematchGroup, "Al One")
			cand.Title = "Right"
			second, warnings := f.approve(t, cand, 0)
			if it, err := f.svc.lib.Get(f.ctx, f.items[0].PID); err != nil || it.AlbumPID != f.items[1].AlbumPID {
				t.Fatalf("the song did not join the album (%v)", err)
			}
			want("put right", mine)
			if hasWarning(warnings, "no cover found") {
				t.Errorf("warnings = %q, though the song has the album's cover", warnings)
			}
			f.revert(t, second)
			want("the second undone", wrong)
			f.revert(t, first)
			want("both undone", thumb)
		})
	}
}

// A song put right to a release nobody has a cover for keeps the wrong one's,
// and that is said.
func TestASongPutRightToAReleaseWithNoCoverSaysSo(t *testing.T) {
	t.Parallel()
	f, _ := openOwedDownloads(t, &fakeReleaseCovers{large: map[string][]byte{approvedRelease: thumbnailPNG(t, 31)}}, approvalTrack{title: "Al One", album: "Al"})
	f.approve(t, candidateOver(approvedRelease, approvedGroup, "Al One"), 0)
	if rows := inboxOf(t, f.ctx, f.svc, f.uc, "cover-not-found"); len(rows) != 0 {
		t.Fatalf("the first approval got its cover, yet the inbox has %+v", rows)
	}
	if _, warnings := f.approve(t, candidateOver(rematchRelease, rematchGroup, "Al One"), 0); !hasWarning(warnings, "no cover found for the release") {
		t.Errorf("warnings = %q, want the missing cover named", warnings)
	}
	if rows := inboxOf(t, f.ctx, f.svc, f.uc, "cover-not-found"); len(rows) != 1 {
		t.Errorf("the inbox has %+v, want one row", rows)
	}
}

// A database that takes no writes stops the worker until its next tick.
func TestTheCoverWorkerRestsWhereNothingIsRecorded(t *testing.T) {
	t.Parallel()
	f, _ := openOwedDownloads(t, &fakeReleaseCovers{fail: errors.New("the archive is down")}, approvalTrack{title: "Al One", album: "Al"})
	e := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "Al One"), f.items...)
	f.decide(t, e.ID, "approve")
	if _, err := f.svc.db.Writer().ExecContext(f.ctx, `CREATE TRIGGER refuse BEFORE UPDATE ON owed_lookups BEGIN SELECT RAISE(FAIL, 'read-only'); END`); err != nil {
		t.Fatal(err)
	}
	if f.svc.Ingest.payOwedCovers(f.ctx, f.svc.Ingest.candidateCovers.now()) {
		t.Fatal("the worker goes straight on though nothing was recorded")
	}
}

// One release's front can fail while the archive is well, as its pictures lie
// on many hosts. Its group's stands in though that failure was the third in a
// row, and its answer has the archive asked again as ever.
func TestAGroupsCoverStandsInPastTheRestItsReleaseBegan(t *testing.T) {
	t.Parallel()
	group := thumbnailPNG(t, 41)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/release/") {
			http.Error(w, "the item is unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(group)
	}))
	defer srv.Close()
	archive := providers.NewCoverArt(providers.CoverArtConfig{BaseURL: srv.URL, HTTPClient: srv.Client(), MinInterval: time.Nanosecond})
	f := openApprovalFixture(t, approvalSetup{origin: model.SourceYouTube, picture: thumbnailPNG(t, 200), archive: archive})
	// As the worker asked for the row's picture before.
	for range 2 {
		if _, _, err := archive.FrontCover(f.ctx, approvedRelease); err == nil {
			t.Fatal("the release's front came")
		}
	}
	f.decide(t, approvedCandidate())
	drainCovers(t, f.ctx, f.svc)
	if front := f.front(t); front == nil || !strings.Contains(front.SourceURL, "/release-group/"+approvedGroup+"/") {
		t.Errorf("front = %+v, want the group's standing in", front)
	}
	if rows := owedCoverRows(t, f.ctx, f.svc); len(rows) != 1 || rows[0].Attempts != 1 {
		t.Errorf("owed = %+v, want the release's own after one try", rows)
	}
	if _, _, err := archive.GroupFrontCover(f.ctx, coverGroup1); err != nil {
		t.Errorf("the archive is left alone though it answers: %v", err)
	}
}

// slowArchive takes a while to refuse, on the test's clock.
type slowArchive struct {
	*fakeReleaseCovers
	clock *coverClock
	takes time.Duration
}

func (a *slowArchive) LargeFront(ctx context.Context, mbid string) (providers.Front, error) {
	a.clock.advance(a.takes)
	return a.fakeReleaseCovers.LargeFront(ctx, mbid)
}

// The wait for the next try starts once this one has failed, which can be
// minutes after it began.
func TestTheWaitForACoverStartsAsTheAskEnds(t *testing.T) {
	t.Parallel()
	f, clock := openOwedFixture(t, &fakeReleaseCovers{fail: errNoAnswer})
	f.svc.Ingest.releaseCovers = &slowArchive{fakeReleaseCovers: f.covers, clock: clock, takes: 4 * time.Minute}
	f.decide(t, approvedCandidate())
	drainCovers(t, f.ctx, f.svc)
	rows := owedCoverRows(t, f.ctx, f.svc)
	if len(rows) != 1 || rows[0].Attempts != 1 || rows[0].NextAtNS != clock.now().Add(time.Minute).UnixNano() {
		t.Errorf("owed = %+v at %v, want one try spent and the next in a minute", rows, clock.now())
	}
}
