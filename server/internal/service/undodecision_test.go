package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/fixtures"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// takeBack undoes an entry's decision and answers the entry and the warnings.
func takeBack(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) (ReviewEntryDTO, []string) {
	t.Helper()
	got, said, err := svc.Ingest.RevertReviewEntry(ctx, uc, id)
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	return got, said.Warnings
}

// asDownload marks a track a download whose picture is its thumbnail, which an
// approval replaces.
func (f tracksFixture) asDownload(t *testing.T, i int) {
	t.Helper()
	if err := f.svc.lib.SetAcquisition(f.ctx, f.items[i].PID, model.AcquisitionInput{
		SourceType: model.SourceYouTube, SourceURL: "https://www.youtube.test/watch?v=abc123",
	}, waxbin.AcquisitionEditOptions{Lock: model.LockOff}); err != nil {
		t.Fatal(err)
	}
	markThumbnail(t, f.ctx, f.svc, f.items[i].PID)
}

func storedEntry(t *testing.T, ctx context.Context, svc *Library, id string) wdb.ReviewEntry {
	t.Helper()
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// wantWaitingAgain checks an undone entry waits as if never decided.
func wantWaitingAgain(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) {
	t.Helper()
	d := detailOf(t, ctx, svc, uc, id)
	if d.Status != reviewPending || d.Revertible || d.AppliedMBID != "" || d.DecidedBy != "" || !d.DecidedAt.IsZero() || d.FiledName != nil || len(d.Warnings) != 0 {
		t.Errorf("undone entry = %+v, warnings %q; want it pending, undecided", d.ReviewEntryDTO, d.Warnings)
	}
	if e := storedEntry(t, ctx, svc, id); e.Snapshot != "" || e.Auto || e.AcceptedBest {
		t.Errorf("undone entry keeps snapshot %q, auto %v, accepted best %v; want none", e.Snapshot, e.Auto, e.AcceptedBest)
	}
	page, _, err := svc.Ingest.ListReviewQueue(ctx, uc, reviewPending, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(page, func(e ReviewEntryDTO) bool { return e.ID == id }) {
		t.Error("the undone entry is not in the pending queue")
	}
}

func statsOf(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) ReviewStatsDTO {
	t.Helper()
	s, err := svc.Ingest.ReviewStatsFor(ctx, uc)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A decision on songs the library held already is taken back whole: they read
// as before it, and the entry waits again with its candidates, the ranked best
// ahead of the one that had been approved. It is then decided and undone as
// any other.
func TestAnUndoneRematchWaitsAgainWithItsCandidates(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"approve", "unofficial"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			covers := &fakeReleaseCovers{front: map[string][]byte{rematchRelease: thumbnailPNG(t, 30)}}
			own := map[string]string{"LABEL": "File Label", "DATE": "1970"}
			f := openApprovalTracks(t, covers, approvalTrack{title: "One", album: "Before", tags: own, picture: thumbnailPNG(t, 200)},
				approvalTrack{title: "Two", album: "Before", tags: own})
			f.asDownload(t, 0)
			before := f.states(t)
			top, second := candidateOver(approvedRelease, approvedGroup, "One", "Two"), candidateOver(rematchRelease, rematchGroup, "First", "Second")
			top.Title, second.Title, second.Year, second.SimilarityPct = "Ranked First", "Ranked Second", 1999, 80
			e := pendingMatch(t, f.ctx, f.svc, top, f.items...)
			changeEntry(t, f.ctx, f.svc, e.ID, func(e *wdb.ReviewEntry, p *reviewPayload) {
				p.Candidates = append(p.Candidates, second)
				e.BestTitle, e.BestArtist, e.BestSimilarity = top.Title, top.Artist, top.SimilarityPct
			})
			for round := range 2 {
				if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, action, map[string]string{"approve": rematchRelease}[action], "", nil); err != nil {
					t.Fatal(err)
				}
				drainCovers(t, f.ctx, f.svc)
				if action == "approve" && f.item(t, 0).Title != "First" {
					t.Fatalf("round %d: approved = %q, want the second release's title", round, f.item(t, 0).Title)
				}
				got, warnings := takeBack(t, f.ctx, f.svc, f.uc, e.ID)
				if len(warnings) != 0 {
					t.Errorf("round %d: warnings = %q, want none", round, warnings)
				}
				wantWaitingAgain(t, f.ctx, f.svc, f.uc, e.ID)
				if b := got.Best; b == nil || b.MBID != top.MBID || b.Title != top.Title || b.Artist != top.Artist || b.Year != top.Year || b.SimilarityPct != top.SimilarityPct {
					t.Errorf("round %d: best = %+v, want the ranked first", round, b)
				}
				if c := candidateMBIDs(t, f.ctx, f.svc, e.ID); !slices.Equal(c, []string{approvedRelease, rematchRelease}) {
					t.Errorf("round %d: candidates = %v, want both", round, c)
				}
				f.wantStates(t, fmt.Sprint("undone ", round), before)
				if s := statsOf(t, f.ctx, f.svc, f.uc); s.Pending != 1 || s.Decided != 0 || s.Reverted != 1 || s.RevertedAutoApplied != 0 {
					t.Errorf("round %d: stats = %+v, want one pending and one taken back", round, s)
				}
			}
		})
	}
}

// Keeping scanned songs as they are wrote nothing, and is taken back all the
// same: the entry only waits again. One that never had a candidate has no best.
func TestAPlainKeepOfScannedSongsIsTakenBack(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
	before := f.states(t)
	e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.items...)
	changeEntry(t, f.ctx, f.svc, e.ID, func(e *wdb.ReviewEntry, p *reviewPayload) { p.Candidates, e.BestMBID = nil, "" })
	kept, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "as-is", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !kept.Revertible || !listed(t, f.ctx, f.svc, f.uc, e.ID).Revertible || !detailOf(t, f.ctx, f.svc, f.uc, e.ID).Revertible {
		t.Error("the decision reads not revertible")
	}
	got, _ := takeBack(t, f.ctx, f.svc, f.uc, e.ID)
	wantWaitingAgain(t, f.ctx, f.svc, f.uc, e.ID)
	if got.Best != nil {
		t.Errorf("best = %+v, want none", got.Best)
	}
	f.wantStates(t, "undone", before)
	if s := statsOf(t, f.ctx, f.svc, f.uc); s.Reverted != 1 {
		t.Errorf("stats = %+v, want one taken back", s)
	}
}

// An undone import stays decided, its files being in the library. What the
// undo could not do is answered and stays on the entry: a song's tags, its
// cover, an id another artist has taken, and the album a person keeps blank.
func TestAnUndoneImportSaysWhatItLeft(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}}
	ctx, svc, uc := managedUploadFixtureWith(t, func(c *Config) { c.ReleaseCovers = covers })
	id := stagedSingle(t, ctx, svc, uc, "Slow Burn", []string{"Channel"}, nil, nil)
	changeEntry(t, ctx, svc, id, func(e *wdb.ReviewEntry, p *reviewPayload) {
		cand := candidateOver(approvedRelease, approvedGroup, "Slow Burn")
		p.Candidates, e.BestMBID = []reviewCandidateDoc{cand}, cand.MBID
	})
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "approve", "", "", nil); err != nil {
		t.Fatal(err)
	}
	drainCovers(t, ctx, svc)
	it := entryItem(t, ctx, svc, id)
	if _, err := svc.Editor.EditItemMetadata(ctx, uc, itemAPIPID(it), map[string]string{"album": ""}, MetadataEditParams{WriteBack: true, Lock: true, Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Settings.LibraryReadOnlySet(ctx, uc, libraryAt(t, ctx, svc, svc.Roots.libraryRoots()[0].Path).PID, true); err != nil {
		t.Fatal(err)
	}
	got, warnings := takeBack(t, ctx, svc, uc, id)
	name := filepath.Base(string(it.Path))
	for _, want := range []string{name + ": tags not written: ", "single.flac: field is locked"} {
		if n := len(slices.DeleteFunc(slices.Clone(warnings), func(w string) bool { return !strings.Contains(w, want) })); n != 1 {
			t.Errorf("warnings = %q, want %q once", warnings, want)
		}
	}
	d := detailOf(t, ctx, svc, uc, id)
	if got.Status != reviewReverted || got.Revertible || d.Status != reviewReverted || !slices.Equal(d.Warnings, warnings) {
		t.Errorf("undone import = %s (revertible %v), keeping %q; want reverted, with what the undo said, %q", got.Status, got.Revertible, d.Warnings, warnings)
	}
	if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); KindOf(err) != KindConflict {
		t.Errorf("a second undo = %v, want a conflict", err)
	}
	if s := statsOf(t, ctx, svc, uc); s.Reverted != 1 || s.Decided != 1 {
		t.Errorf("stats = %+v, want one taken back, decided still", s)
	}
}

// A cover the undo cannot put back, and an id another artist or album has taken
// since, are each said by the name of what they are of.
func TestAnUndoSaysWhichCoverAndIDsStayedOff(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}}
	f := openApprovalTracks(t, covers, approvalTrack{title: "One", album: "Before", picture: thumbnailPNG(t, 200), tags: map[string]string{"MUSICBRAINZ_ALBUMID": rematchRelease}},
		approvalTrack{title: "Else", album: "Elsewhere", tags: map[string]string{"ARTIST": "Someone Else"}})
	f.asDownload(t, 0)
	setID := func(et model.MergeEntity, pid model.PID, id string) {
		t.Helper()
		if _, err := f.svc.lib.EditEntity(f.ctx, et, pid, map[string]string{"mbid": id},
			waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOff, Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	setID(model.MergeArtist, creditedArtist(t, f.ctx, f.svc, f.items[0].PID, "Test Ensemble"), nasID)
	e := pendingMatch(t, f.ctx, f.svc, candidateOver(approvedRelease, approvedGroup, "One"), f.items[0])
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "approve", "", "", nil); err != nil {
		t.Fatal(err)
	}
	drainCovers(t, f.ctx, f.svc)
	if err := os.Remove(f.svc.Ingest.keptCoverPath(e.ID, f.items[0].PID)); err != nil {
		t.Fatal(err)
	}
	setID(model.MergeArtist, creditedArtist(t, f.ctx, f.svc, f.items[1].PID, "Someone Else"), nasID)
	setID(model.MergeAlbum, f.item(t, 1).AlbumPID, rematchRelease)
	_, warnings := takeBack(t, f.ctx, f.svc, f.uc, e.ID)
	for _, want := range []string{
		filepath.Base(f.paths[0]) + ": the cover it had before",
		"Test Ensemble: another artist in the library",
		"Before: another album in the library",
	} {
		if n := len(slices.DeleteFunc(slices.Clone(warnings), func(w string) bool { return !strings.HasPrefix(w, want) })); n != 1 {
			t.Errorf("warnings = %q, want %q once", warnings, want)
		}
	}
	wantWaitingAgain(t, f.ctx, f.svc, f.uc, e.ID)
}

// What an undo says is worded for whoever takes the decision back, and kept as
// the entry's uploader may read it.
func TestAnUndosWarningsAreWordedForEachReader(t *testing.T) {
	t.Parallel()
	c := newCopyReach(t)
	e := pendingMatch(t, c.ctx, c.svc, candidateOver(approvedRelease, approvedGroup, "Reached"), c.item)
	changeEntry(t, c.ctx, c.svc, e.ID, func(e *wdb.ReviewEntry, _ *reviewPayload) { e.Kind = reviewKindImport })
	sentInBy(t, c.ctx, c.svc, &e, c.bob)
	_, p := decidedEntry(t, c.ctx, c.svc, e.ID)
	c.svc.Ingest.autoApplyEntry(c.ctx, new(storedEntry(t, c.ctx, c.svc, e.ID)), &p, approvedRelease, false)
	if status, _ := decidedEntry(t, c.ctx, c.svc, e.ID); status != reviewAutoApplied {
		t.Fatalf("entry = %s, want it applied", status)
	}
	if err := c.svc.Settings.LibraryReadOnlySet(c.ctx, c.admin, apiPID(PrefixLibrary, model.PID(c.other.PID)), true); err != nil {
		t.Fatal(err)
	}
	_, warnings := takeBack(t, c.ctx, c.svc, c.admin, e.ID)
	other := filepath.Base(string(c.copy.Path))
	if !hasWarning(warnings, other+": tags not written") {
		t.Errorf("the administrator was answered %q, want the copy named", warnings)
	}
	if kept := detailOf(t, c.ctx, c.svc, c.bob, e.ID).Warnings; hasWarning(kept, other) {
		t.Errorf("the uploader reads %q, want nothing of a library they are not granted", kept)
	}
	if s := statsOf(t, c.ctx, c.svc, c.bob); s.Reverted != 1 || s.RevertedAutoApplied != 1 {
		t.Errorf("stats = %+v, want the auto-apply counted as taken back", s)
	}
}

// Files that stayed as the decision wrote them are named, whether one of them
// or none could be written, and once each.
func TestARevertReportsFilesItCouldNotWrite(t *testing.T) {
	t.Parallel()
	for _, all := range []bool{false, true} {
		t.Run(fmt.Sprintf("all of them %v", all), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"}, approvalTrack{title: "Two", album: "Before", other: true})
			id, said := f.approve(t, approvedFacts("Approved One", "Approved Two"), 0, 1)
			if hasWarning(said, "tags not written") {
				t.Fatalf("the approval said %q", said)
			}
			shut := []string{f.other}
			if all {
				shut = append(shut, filepath.Dir(f.paths[0]))
			}
			for _, dir := range shut {
				if err := f.svc.Settings.LibraryReadOnlySet(f.ctx, f.uc, libraryAt(t, f.ctx, f.svc, dir).PID, true); err != nil {
					t.Fatal(err)
				}
			}
			_, warnings := takeBack(t, f.ctx, f.svc, f.uc, id)
			for i, path := range f.paths {
				n := 0
				for _, w := range warnings {
					if strings.HasPrefix(w, filepath.Base(path)+": tags not written: ") && strings.Contains(w, "read-only") {
						n++
					}
				}
				wantN, title := 0, []string{"One", "Two"}[i]
				if i == 1 || all {
					wantN, title = 1, "Approved "+title
				}
				if n != wantN || fileTag(t, path, tag.Title) != title {
					t.Errorf("%s reads %q and is named %d times in %q, want %q and %d", filepath.Base(path), fileTag(t, path, tag.Title), n, warnings, title, wantN)
				}
			}
			if f.item(t, 1).Title != "Two" {
				t.Errorf("the catalog reads %q, want the title from before", f.item(t, 1).Title)
			}
		})
	}
}

// A match applied in a read-only library never reached the files, so its undo
// leaves nothing in them and says nothing.
func TestAnUndoInAReadOnlyLibrarySaysNothingOfFilesNeverWritten(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"approve", "unofficial"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
			if err := f.svc.Settings.LibraryReadOnlySet(f.ctx, f.uc, libraryAt(t, f.ctx, f.svc, filepath.Dir(f.paths[0])).PID, true); err != nil {
				t.Fatal(err)
			}
			e := pendingMatch(t, f.ctx, f.svc, approvedFacts("Approved One"), f.items...)
			f.decide(t, e.ID, action)
			if _, warnings := takeBack(t, f.ctx, f.svc, f.uc, e.ID); len(warnings) != 0 {
				t.Errorf("warnings = %q, want none", warnings)
			}
			if got := f.item(t, 0).Title; got != "One" || fileTag(t, f.paths[0], tag.Title) != "One" {
				t.Errorf("the song reads %q, want its own title", got)
			}
		})
	}
}

// A song deleted since the decision holds back none of the others. One in the
// trash has the release's tags in its file, which a restore brings back, so it
// is named. One deleted for good has nothing left to say.
func TestAnUndoPassesOverASongDeletedSince(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"trash", "permanent"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			covers := &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}}
			f := openApprovalTracksWith(t, covers, func(c *Config) { c.Roots[0].Managed = true }, approvalTrack{title: "One", album: "Before"},
				approvalTrack{title: "Two", album: "Before", picture: thumbnailPNG(t, 200)})
			f.asDownload(t, 1)
			cand := approvedFacts("Approved One", "Approved Two")
			cand.Pairings[1].DiscSubtitle = "Remixes"
			id, _ := f.approve(t, cand, 0, 1)
			if _, err := f.svc.Tools.DeleteItems(f.ctx, f.uc, []string{itemAPIPID(f.items[1])}, mode, false); err != nil {
				t.Fatal(err)
			}
			_, warnings := takeBack(t, f.ctx, f.svc, f.uc, id)
			if it := f.item(t, 0); it.Title != "One" || it.Album != "Before" || fileTag(t, f.paths[0], tag.Title) != "One" {
				t.Errorf("the song left reads %q on %q, want it as before", it.Title, it.Album)
			}
			var want []string
			if mode == "trash" {
				want = []string{"cut01.flac: in the trash, so its file keeps the release's tags, and restoring it brings them back"}
			}
			if !slices.Equal(warnings, want) {
				t.Errorf("warnings = %q, want %q", warnings, want)
			}
			wantWaitingAgain(t, f.ctx, f.svc, f.uc, id)
		})
	}
}

// An undone import keeps what its undo says of a deleted song: that the file in
// the trash reads as the decision filed it, and nothing of one deleted for good.
func TestAnUndoneImportNamesItsSongInTheTrash(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"trash", "permanent"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, "Nas - How Ya Livin' (Official Video)", []string{"Blue Room Records"},
				&reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "unofficial", "", "", nil); err != nil {
				t.Fatal(err)
			}
			it := entryItem(t, ctx, svc, id)
			var want []string
			if mode == "trash" {
				want = []string{filepath.Base(string(it.Path)) + ": in the trash, so its file keeps the decision's tags, and restoring it brings them back"}
			}
			if _, err := svc.Tools.DeleteItems(ctx, uc, []string{itemAPIPID(it)}, mode, false); err != nil {
				t.Fatal(err)
			}
			got, warnings := takeBack(t, ctx, svc, uc, id)
			if got.Status != reviewReverted || !slices.Equal(warnings, want) || !slices.Equal(detailOf(t, ctx, svc, uc, id).Warnings, want) {
				t.Errorf("undone = %s, saying %q; want reverted, saying and keeping %q", got.Status, warnings, want)
			}
		})
	}
}

// becomesABook turns songs into one audiobook.
func (f tracksFixture) becomesABook(t *testing.T, items ...int) {
	t.Helper()
	var pids []string
	for _, i := range items {
		pids = append(pids, itemAPIPID(f.items[i]))
	}
	job, err := f.svc.Reads.SetItemsKind(f.ctx, f.uc, pids, "audiobook", false)
	if err != nil {
		t.Fatal(err)
	}
	_, pid, _ := parseAPIPID(job.PID)
	waitForJob(t, f.ctx, f.svc, pid)
}

// An audiobook matched as music, approved and then made an audiobook has no
// place for what a song has. Its undo passes over that and says so, gives back
// all the rest at once, and ends the decision.
func TestAnUndoPassesOverWhatAnAudiobookHasNoPlaceFor(t *testing.T) {
	t.Parallel()
	for name, books := range map[string][]int{"one of the songs": {0}, "all, made one book": {0, 1}} {
		for _, listed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, artists listed %v", name, listed), func(t *testing.T) {
				t.Parallel()
				covers := &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}}
				own := map[string]string{"LABEL": "File Label", "ISRC": "USRC17607839"}
				f := openApprovalTracks(t, covers, approvalTrack{title: "One", album: "Before", tags: own, picture: thumbnailPNG(t, 200)},
					approvalTrack{title: "Two", album: "Before", tags: own})
				f.asDownload(t, 0)
				song, cover := f.whole(t, 1), f.front(t, 0).SourceHash
				cand := approvedFacts("Approved One", "Approved Two")
				if listed {
					cand.Artist, cand.Credits = "Ada & Bo", []reviewCreditDoc{{Name: "Ada"}, {Name: "Bo"}}
				}
				id, _ := f.approve(t, cand, 0, 1)
				f.becomesABook(t, books...)
				got, warnings := takeBack(t, f.ctx, f.svc, f.uc, id)
				if got.Status != reviewPending {
					t.Errorf("undone = %s, want it waiting", got.Status)
				}
				book := f.item(t, 0)
				if want := []string{"cut00.flac: no longer a song, so it keeps the release's title and artist, and what only a song has was not put back"}; !slices.Equal(warnings, want) {
					t.Errorf("warnings = %q, want %q of the book %q by %q", warnings, want, book.Title, book.Artist)
				}
				if len(books) == 1 {
					if after := f.whole(t, 1); after != song {
						t.Errorf("the song left:\n%s\nwant it as it was:\n%s", after, song)
					}
					if now := f.front(t, 0); now == nil || now.SourceHash != cover {
						t.Errorf("the book's cover = %+v, want the one it had", now)
					}
				}
			})
		}
	}
}

// Marking songs that carry the mark already changes nothing, and is taken back
// all the same: the entry only waits again.
func TestAMarkThatChangedNothingIsTakenBack(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
	f.decide(t, pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.items...).ID, "unofficial")
	marked := f.states(t)
	again := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.items...)
	f.decide(t, again.ID, "unofficial")
	if !listed(t, f.ctx, f.svc, f.uc, again.ID).Revertible {
		t.Error("the decision reads not revertible")
	}
	takeBack(t, f.ctx, f.svc, f.uc, again.ID)
	wantWaitingAgain(t, f.ctx, f.svc, f.uc, again.ID)
	f.wantStates(t, "undone", marked)
}

// An entry that waits again keeps nothing of what its undo could not do, so
// the log does.
func TestWhatARematchsUndoCouldNotDoIsLogged(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	f := openApprovalTracksWith(t, &fakeReleaseCovers{}, nil, approvalTrack{title: "One", album: "Before"})
	f.svc.Ingest.log = slog.New(slog.NewTextHandler(&log, nil))
	id, _ := f.approve(t, approvedFacts("Approved One"), 0)
	if err := f.svc.Settings.LibraryReadOnlySet(f.ctx, f.uc, libraryAt(t, f.ctx, f.svc, filepath.Dir(f.paths[0])).PID, true); err != nil {
		t.Fatal(err)
	}
	_, warnings := takeBack(t, f.ctx, f.svc, f.uc, id)
	if len(warnings) != 1 || !strings.Contains(log.String(), warnings[0]) || !strings.Contains(log.String(), id) {
		t.Errorf("the log says\n%s\nwant %q of %s in it", log.String(), warnings, id)
	}
}

// autoMatch is a scanned song its library's matcher is sure of, and the entry
// the scan's sweep opens of it.
func autoMatch(t *testing.T, mode string) (tracksFixture, string) {
	t.Helper()
	f := openApprovalTracksWith(t, &fakeReleaseCovers{}, func(c *Config) {
		c.MatchSource = bestReleases{}
		_, err := fixtures.Generate(c.Roots[0].Path, fixtures.Spec{Name: "quiet", Codec: fixtures.CodecFLAC, Duration: 3 * time.Second,
			Tags: map[string]string{"TITLE": "Quiet Wire", "ARTIST": "Hold Steady State"}})
		if err != nil {
			t.Fatal(err)
		}
	})
	_, pid := fixtureTrackPID(t, f.ctx, f.svc, f.uc, "Quiet Wire")
	it, err := f.svc.lib.Get(f.ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	f.items, f.paths = append(f.items, it), append(f.paths, string(it.Path))
	if err := f.svc.Ingest.SetLibraryMatching(f.ctx, f.uc, libraryAt(t, f.ctx, f.svc, filepath.Dir(f.paths[0])).PID, LibraryMatching{Mode: mode, SinglesAutoApply: true}); err != nil {
		t.Fatal(err)
	}
	id, err := f.svc.Ingest.openReviewEntry(f.ctx, wdb.ReviewEntry{
		Kind: reviewKindMatch, MediaType: "music", Origin: reviewOriginScan, LibraryPID: string(it.LibraryPID), Title: it.Title, Artist: it.Artist,
	}, reviewPayload{Tracks: []reviewTrackDoc{itemTrackDoc(it)}}, true)
	if err != nil {
		t.Fatal(err)
	}
	return f, id
}

// Once somebody took a decision back, only a person decides the entry: a
// search again that is as sure as the first applies nothing, whether the
// matcher's own threshold or the submission's ask applied it before. How often
// the threshold was wrong is counted on, whatever the entry reads now.
func TestAnUndoneAutoApplyIsNotAppliedAgainBySearch(t *testing.T) {
	t.Parallel()
	for _, asked := range []bool{false, true} {
		t.Run(fmt.Sprintf("asked %v", asked), func(t *testing.T) {
			t.Parallel()
			mode := map[bool]string{false: matchingAuto, true: matchingReview}[asked]
			f, id := autoMatch(t, mode)
			changeEntry(t, f.ctx, f.svc, id, func(_ *wdb.ReviewEntry, p *reviewPayload) { p.AcceptBest = asked })
			drainIdentify(t, f.ctx, f.svc)
			if e := storedEntry(t, f.ctx, f.svc, id); e.Status != reviewAutoApplied || e.AcceptedBest != asked {
				t.Fatalf("entry = %s (asked %v), want it applied by the search", e.Status, e.AcceptedBest)
			}
			count := map[bool]int{false: 1, true: 0}[asked]
			takeBack(t, f.ctx, f.svc, f.uc, id)
			wantWaitingAgain(t, f.ctx, f.svc, f.uc, id)
			for range 2 {
				if _, err := f.svc.Ingest.ReidentifyEntry(f.ctx, f.uc, id, ReviewOverrideDTO{}); err != nil {
					t.Fatal(err)
				}
				drainIdentify(t, f.ctx, f.svc)
				if e := storedEntry(t, f.ctx, f.svc, id); e.Status != reviewPending || e.Identifying || e.BestMBID != "rel-obvious" {
					t.Fatalf("after a search again = %s, identifying %v, best %q; want it waiting with what was found", e.Status, e.Identifying, e.BestMBID)
				}
				if it := f.item(t, 0); it.TrackNo != 0 {
					t.Errorf("the song is track %d, want no number, as before", it.TrackNo)
				}
			}
			if s := statsOf(t, f.ctx, f.svc, f.uc); s.Reverted != 1 || s.RevertedAutoApplied != count || s.AutoApplied != 0 {
				t.Errorf("stats = %+v, want one taken back, %d of the threshold's", s, count)
			}
			f.decide(t, id, "approve")
			if s := statsOf(t, f.ctx, f.svc, f.uc); s.Applied != 1 || s.Reverted != 1 || s.RevertedAutoApplied != count {
				t.Errorf("stats once a person approved = %+v, want both counts kept", s)
			}
		})
	}
}

// A skip reopened was no decision taken back: neither count moves, and the
// matcher may still apply the entry.
func TestAReopenedSkipCountsAsNothingTakenBack(t *testing.T) {
	t.Parallel()
	f, id := autoMatch(t, matchingAuto)
	f.decide(t, id, "skip")
	takeBack(t, f.ctx, f.svc, f.uc, id)
	if s := statsOf(t, f.ctx, f.svc, f.uc); s.Reverted != 0 || s.RevertedAutoApplied != 0 {
		t.Errorf("stats = %+v, want nothing taken back", s)
	}
	drainIdentify(t, f.ctx, f.svc)
	if e := storedEntry(t, f.ctx, f.svc, id); e.Status != reviewAutoApplied {
		t.Errorf("entry = %s, want the search it was running to apply it", e.Status)
	}
}

// Whether a decision can be taken back is what it wrote, not what still stands
// of it: with both names put right since, the undo keeps them and ends the
// decision all the same.
func TestAnUndoStandsAfterBothNamesWereFixed(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	id := stagedSingle(t, ctx, svc, uc, "Nas - How Ya Livin' (Official Video)", []string{"Blue Room Records"},
		&reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", new(true)); err != nil {
		t.Fatal(err)
	}
	it := entryItem(t, ctx, svc, id)
	right := map[string]string{"title": "How Ya Livin", "artist": "Nas & AZ", "album": "Mine", "album_artist": "Nas & AZ"}
	if _, err := svc.Editor.EditItemMetadata(ctx, uc, itemAPIPID(it), right, MetadataEditParams{WriteBack: true, Lock: true, Force: true}); err != nil {
		t.Fatal(err)
	}
	if !listed(t, ctx, svc, uc, id).Revertible {
		t.Error("the decision reads not revertible once its names were changed")
	}
	got, warnings := takeBack(t, ctx, svc, uc, id)
	if got.Status != reviewReverted || len(warnings) != 0 {
		t.Errorf("undone = %s, saying %q; want reverted with nothing to say", got.Status, warnings)
	}
	now := applyFields(entryItem(t, ctx, svc, id))
	for field, want := range right {
		if now[field] != want {
			t.Errorf("%s = %q, want %q kept", field, now[field], want)
		}
	}
}

// A decision taken while a new search ran cut it short. Taken back, the entry
// runs that search: it asks what was typed, and applies nothing by itself.
func TestAnApprovalThatCutASearchShortSearchesAgainWhenUndone(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"approve", "as-is", "unofficial"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			src := newCutSearch()
			f := openApprovalTracksWith(t, &fakeReleaseCovers{}, func(c *Config) { c.MatchSource = src }, approvalTrack{title: "Cut Short", album: "Before"})
			e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.items...)
			if _, err := f.svc.Ingest.ReidentifyEntry(f.ctx, f.uc, e.ID, ReviewOverrideDTO{Artist: searchedArtist, Title: "Cut Short"}); err != nil {
				t.Fatal(err)
			}
			f.decide(t, e.ID, action)
			drainIdentify(t, f.ctx, f.svc)
			if n := queuedMatches(t, f.ctx, f.svc); n != 0 || len(src.asked) != 0 {
				t.Fatalf("after the decision %d jobs are left and %q was asked, want the search gone", n, src.asked)
			}
			got, _ := takeBack(t, f.ctx, f.svc, f.uc, e.ID)
			if got.Status != reviewPending || !got.Identifying || queuedMatches(t, f.ctx, f.svc) != 1 {
				t.Errorf("undone = %s, identifying %v with %d jobs; want it searching again", got.Status, got.Identifying, queuedMatches(t, f.ctx, f.svc))
			}
			drainIdentify(t, f.ctx, f.svc)
			if !slices.Contains(src.asked, searchedArtist) {
				t.Errorf("searched %q, want the typed search", src.asked)
			}
			wantWaitingAgain(t, f.ctx, f.svc, f.uc, e.ID)
			if c := candidateMBIDs(t, f.ctx, f.svc, e.ID); !slices.Contains(c, "rel-searched") {
				t.Errorf("candidates = %v, want the search's", c)
			}
			// Nothing was cut by a decision made once it ended.
			f.decide(t, e.ID, action)
			if got, _ := takeBack(t, f.ctx, f.svc, f.uc, e.ID); got.Identifying {
				t.Error("the second undo searches again, want nothing cut")
			}
		})
	}
}

// An undo that stops once the songs are back, or as it records itself, is
// finished by the next: the entry reads decided until then, and what somebody
// typed in between stays.
func TestAStoppedUndoOfARematchFinishes(t *testing.T) {
	t.Parallel()
	covers := &fakeReleaseCovers{front: map[string][]byte{approvedRelease: thumbnailPNG(t, 30)}}
	f := openApprovalTracks(t, covers, approvalTrack{title: "One", album: "Before", picture: thumbnailPNG(t, 200)})
	f.asDownload(t, 0)
	before := f.states(t)
	id, _ := f.approve(t, approvedFacts("Approved One"), 0)
	if _, err := f.svc.db.Writer().ExecContext(f.ctx, `CREATE TRIGGER full BEFORE UPDATE OF status ON review_entries WHEN NEW.status = 'pending' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id); err == nil {
		t.Fatal("the undo succeeded, want its last write to fail")
	}
	if d := detailOf(t, f.ctx, f.svc, f.uc, id); d.Status != reviewApplied || !d.Revertible {
		t.Errorf("the entry reads %s (revertible %v), want it to be undone still", d.Status, d.Revertible)
	}
	if _, err := f.svc.db.Writer().ExecContext(f.ctx, `DROP TRIGGER full`); err != nil {
		t.Fatal(err)
	}
	takeBack(t, f.ctx, f.svc, f.uc, id)
	wantWaitingAgain(t, f.ctx, f.svc, f.uc, id)
	f.wantStates(t, "undone in two", before)
	if _, err := os.Stat(filepath.Join(f.svc.Ingest.reviewCoverDir, id)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the entry's kept covers: %v, want them gone", err)
	}
}

// Many decisions are taken back newest first, however they are named, each on
// its own: one refused stops none, and each says what it reads now.
func TestABulkUndoGoesNewestFirst(t *testing.T) {
	t.Parallel()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"}, approvalTrack{title: "Two", album: "Else"})
	before := f.states(t)
	first, _ := f.approve(t, approvedFacts("Approved One"), 0)
	second, _ := f.approve(t, candidateOver(rematchRelease, rematchGroup, "Again One"), 0)
	skipped := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.items[1])
	waiting := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.items[1])
	f.decide(t, skipped.ID, "skip")
	ids := []string{first, "rv-none", waiting.ID, second, skipped.ID}
	out := f.svc.Ingest.RevertReviewBulk(f.ctx, f.uc, ids)
	if len(out) != len(ids) {
		t.Fatalf("%d outcomes for %d entries", len(out), len(ids))
	}
	for i, want := range []BulkOutcome{
		{OK: true, Status: reviewPending}, {Code: string(KindNotFound)}, {Code: string(KindConflict)},
		{OK: true, Status: reviewPending}, {OK: true, Status: reviewPending},
	} {
		got := out[i]
		if got.EntryID != ids[i] || got.OK != want.OK || got.Status != want.Status || got.Code != want.Code || got.Revertible || got.OK != (got.Error == "") {
			t.Errorf("outcome %d = %+v, want %+v of %s", i, got, want, ids[i])
		}
	}
	f.wantStates(t, "undone in bulk", before)

	// Somebody else's decisions and entries are refused as one alone is.
	member := memberCtx(t, f.ctx, f.svc, "uploader")
	mine, theirs := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.items[1]), pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.items[1])
	sentInBy(t, f.ctx, f.svc, &mine, member)
	f.decide(t, mine.ID, "skip")
	f.decide(t, theirs.ID, "skip")
	out = f.svc.Ingest.RevertReviewBulk(f.ctx, member, []string{mine.ID, theirs.ID})
	if out[0].Code != string(KindForbidden) || out[1].Code != string(KindNotFound) {
		t.Errorf("a member's outcomes = %+v, want forbidden and not found", out)
	}
}

// A refusal for a later decision and one for files that are gone name their
// reason in a bulk undo as alone, and an import's outcome reads reverted.
func TestABulkUndoNamesWhyItWasRefused(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	raw := "Nas - How Ya Livin' (Official Video)"
	filed := stagedSingle(t, ctx, svc, uc, raw, []string{"Blue Room Records"}, &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, filed, "as-is", "", "", new(true)); err != nil {
		t.Fatal(err)
	}
	cand := approvedFacts("How Ya Livin'")
	over := pendingMatch(t, ctx, svc, cand, entryItem(t, ctx, svc, filed))
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, over.ID, "approve", "", "", nil); err != nil {
		t.Fatal(err)
	}
	up, gone := pendingUploadEntry(t, ctx, svc, uc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, gone, "skip", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(svc.Ingest.stagingDir, up.ID)); err != nil {
		t.Fatal(err)
	}
	out := svc.Ingest.RevertReviewBulk(ctx, uc, []string{filed, gone})
	for i, reason := range []string{"later-decision", "staged-files-gone"} {
		if out[i].OK || out[i].Code != string(KindConflict) || out[i].Params["reason"] != reason {
			t.Errorf("outcome %d = %+v, want a conflict for %s", i, out[i], reason)
		}
	}
	out = svc.Ingest.RevertReviewBulk(ctx, uc, []string{filed, over.ID})
	if !out[0].OK || out[0].Status != reviewReverted || !out[1].OK || out[1].Status != reviewPending {
		t.Errorf("outcomes = %+v, want the download reverted and the rematch waiting", out)
	}
}

// A bulk decision's outcomes say what each entry reads now and whether it can
// be taken back, which is what a bulk undo is offered from.
func TestABulkDecisionSaysWhatCanBeTakenBack(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	single := stagedSingle(t, ctx, svc, uc, "Slow Burn", []string{"Nas"}, nil, nil)
	out := svc.Ingest.DecideReviewBulk(ctx, uc, []string{single, "rv-none"}, "as-is")
	if o := out[0]; !o.OK || o.Status != reviewAsIs || o.Revertible {
		t.Errorf("a kept import = %+v, want as-is with nothing to take back", o)
	}
	if o := out[1]; o.OK || o.Status != "" || o.Revertible {
		t.Errorf("a missing entry = %+v, want no status", o)
	}
	match := pendingMatch(t, ctx, svc, approvedCandidate(), entryItem(t, ctx, svc, single))
	_, staged := pendingUploadEntry(t, ctx, svc, uc)
	for _, c := range []struct{ id, action, status string }{
		{match.ID, "as-is", reviewAsIs}, {match.ID, "skip", reviewSkipped}, {match.ID, "approve", reviewApplied}, {staged, "skip", reviewSkipped},
	} {
		if o := svc.Ingest.DecideReviewBulk(ctx, uc, []string{c.id}, c.action)[0]; !o.OK || o.Status != c.status || !o.Revertible {
			t.Errorf("%s = %+v, want %s, revertible", c.action, o, c.status)
		}
		takeBack(t, ctx, svc, uc, c.id)
	}
}

// As many as one call takes are each taken back, approvals of one song among
// them, one over the other.
func TestABulkUndoTakesTwoHundred(t *testing.T) {
	t.Parallel()
	const n = 200
	f := openApprovalTracks(t, &fakeReleaseCovers{}, approvalTrack{title: "One", album: "Before"})
	before := f.states(t)
	var ids []string
	for i := range n {
		e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.items[0])
		ids = append(ids, e.ID)
		f.decide(t, e.ID, []string{"as-is", "approve"}[i/(n-10)])
	}
	start := time.Now()
	for _, o := range f.svc.Ingest.RevertReviewBulk(f.ctx, f.uc, ids) {
		if !o.OK || o.Status != reviewPending {
			t.Fatalf("outcome = %+v, want it waiting again", o)
		}
	}
	t.Logf("%d taken back in %s", n, time.Since(start))
	if s := statsOf(t, f.ctx, f.svc, f.uc); s.Pending != n || s.Reverted != n {
		t.Errorf("stats = %+v, want %d waiting again", s, n)
	}
	f.wantStates(t, "undone in bulk", before)
}

// A scan's entry that waits again covers its album as before: a file added to
// the album opens no second one.
func TestTheSweeperOpensNothingBesideAnUndoneEntry(t *testing.T) {
	t.Parallel()
	f := newDiscoveryFixture(t)
	f.sweepToQuiet(t)
	add := func(name, title string, n int) {
		t.Helper()
		if _, err := fixtures.Generate(f.libDir, discoveryTrack(name, title, "Found Later", n, 900+100*n)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	add("newa", "New One", 1)
	f.sweepToQuiet(t)
	entries := f.pendingEntries(t)
	if len(entries) != 1 {
		t.Fatalf("%d entries for one album", len(entries))
	}
	id := entries[0].ID
	changeEntry(t, f.ctx, f.svc, id, func(e *wdb.ReviewEntry, p *reviewPayload) {
		cand := candidateOver(approvedRelease, approvedGroup, "Approved One")
		e.Identifying, p.Candidates = false, []reviewCandidateDoc{cand}
	})
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, id, "approve", approvedRelease, "", nil); err != nil {
		t.Fatal(err)
	}
	takeBack(t, f.ctx, f.svc, f.uc, id)
	add("newb", "New Two", 2)
	f.sweepToQuiet(t)
	if entries = f.pendingEntries(t); len(entries) != 1 || entries[0].ID != id {
		t.Errorf("%d entries wait for the album, want the undone one alone", len(entries))
	}
}

// A download taken back is in the library still, with nothing left to review.
func TestAnUndoneDownloadCountsAsImported(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	ctx, svc, uc := mixFixture(t, src)
	id := acquireMix(t, ctx, svc, uc, "music", "", nil)
	decide(t, ctx, svc, uc, "unofficial", "one")
	_, entry := uploadOf(t, ctx, svc, "one")
	if got, _ := takeBack(t, ctx, svc, uc, entry); got.Status != reviewReverted {
		t.Fatalf("undone = %s, want reverted", got.Status)
	}
	task := storedTask(t, ctx, svc, id)
	if titles, imported := svc.Ingest.openedEntries(ctx, &task); len(titles) != 2 || imported != 1 {
		t.Errorf("the task opened %q with %d imported, want two and one", titles, imported)
	}
}
