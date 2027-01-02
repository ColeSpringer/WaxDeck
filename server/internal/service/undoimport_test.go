package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/inbox"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/source"
	"github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/fixtures"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// withCandidates gives a staged entry what its search would have found.
func withCandidates(t *testing.T, ctx context.Context, svc *Library, id string, cands ...reviewCandidateDoc) {
	t.Helper()
	changeEntry(t, ctx, svc, id, func(e *wdb.ReviewEntry, p *reviewPayload) {
		e.Identifying, p.Candidates, e.BestMBID = false, cands, cands[0].MBID
	})
}

// approve approves a staged entry to one of its candidates.
func approve(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id, mbid string) DecisionWords {
	t.Helper()
	_, said, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "approve", mbid, "", nil)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	return said
}

// wantStagedAgain checks each file of an undone entry is back in staging, its
// upload waiting with it, and answers where.
func wantStagedAgain(t *testing.T, ctx context.Context, svc *Library, id string) []string {
	t.Helper()
	rows, err := svc.db.ListUploadsByReviewEntry(ctx, id)
	if err != nil || len(rows) == 0 {
		t.Fatalf("the entry's uploads = %v (%v)", rows, err)
	}
	var paths []string
	for _, r := range rows {
		if _, err := os.Stat(r.StagingPath); r.State != uploadStaged || r.ExpiresAtNS != 0 || err != nil {
			t.Errorf("upload %s is %s and expires at %d (%v), want its file staged for good", r.FileName, r.State, r.ExpiresAtNS, err)
		}
		paths = append(paths, r.StagingPath)
	}
	return paths
}

// inLibrary reports whether an item has a file in the library.
func inLibrary(t *testing.T, ctx context.Context, svc *Library, pid model.PID) bool {
	t.Helper()
	it, err := svc.lib.Get(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	return it.State != model.StateArchived && len(it.Path) > 0
}

// An approval to the wrong release taken back: the song is out of the library, its
// file waits as it was delivered, and the entry waits with its candidates. Approved
// to the right one it is the song it was, with its plays, its star and its place in a
// playlist.
func TestAnUndoneDownloadApprovedAgainIsTheSameSong(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	other := stagedRecording(t, ctx, svc, uc, "other", "Other Song", []string{"Someone"}, nil, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, other, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	id := stagedSingle(t, ctx, svc, uc, "Queen - Slow Burn (Live)", []string{"Queen Official"}, nil, nil)
	withCandidates(t, ctx, svc, id, candidateOver(approvedRelease, approvedGroup, "Wrong Song"), candidateOver(rematchRelease, rematchGroup, "Slow Burn"))
	approve(t, ctx, svc, uc, id, approvedRelease)
	song := entryItem(t, ctx, svc, id)
	pid := itemAPIPID(song)
	if _, err := svc.Playback.SetStar(ctx, uc, pid, true, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Playback.IngestListens(ctx, uc, []ListenSession{{SessionID: "heard", PID: pid, StartedAt: time.Now().Add(-time.Hour), MsPlayed: 2000, Finished: true, Source: "import"}}); err != nil {
		t.Fatal(err)
	}
	members := []string{pid, itemAPIPID(entryItem(t, ctx, svc, other))}
	list := playlistAs(t, ctx, svc, uc, "Mine", "private", members)

	if _, warnings := takeBack(t, ctx, svc, uc, id); len(warnings) != 0 {
		t.Errorf("warnings = %q, want none", warnings)
	}
	wantWaitingAgain(t, ctx, svc, uc, id)
	if c := candidateMBIDs(t, ctx, svc, id); !slices.Equal(c, []string{approvedRelease, rematchRelease}) {
		t.Errorf("candidates = %v, want both", c)
	}
	if n := waitingCount(t, ctx, svc, uc); n != 1 {
		t.Errorf("the inbox counts %d, want the entry counted again", n)
	}
	if inLibrary(t, ctx, svc, song.PID) {
		t.Error("the song is in the library still")
	}
	if got := memberPIDs(t, ctx, svc, uc, list); !slices.Equal(got, members[1:]) {
		t.Errorf("the playlist shows %v, want the other song alone", got)
	}
	staged := wantStagedAgain(t, ctx, svc, id)[0]
	if title, by := fileTag(t, staged, tag.Title), fileTag(t, staged, tag.Artist); title != "Queen - Slow Burn (Live)" || by != "Queen Official" || fileTag(t, staged, tag.Album) != "" {
		t.Errorf("the file reads %q by %q on %q, want its delivered tags", title, by, fileTag(t, staged, tag.Album))
	}

	approve(t, ctx, svc, uc, id, rematchRelease)
	if again := entryItem(t, ctx, svc, id); again.PID != song.PID || again.Title != "Slow Burn" {
		t.Errorf("approved again = %s %q, want %s with the release's title", again.PID, again.Title, song.PID)
	}
	if st, err := svc.Playback.PlayState(ctx, uc, pid); err != nil || !st.Starred || st.PlayCount != 1 {
		t.Errorf("play state = %+v (%v), want the star and the play", st, err)
	}
	if got := memberPIDs(t, ctx, svc, uc, list); !slices.Equal(got, members) {
		t.Errorf("the playlist shows %v, want %v", got, members)
	}
}

// A member's upload undone is theirs still: their second approval writes the song,
// where somebody else's that came back keeps its details.
func TestAMembersSecondApprovalWritesTheNames(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := managedUploadFixture(t)
	_, member := memberAs(t, ctx, svc, AccountCreate{Username: "member", UploadEnabled: true})
	id := stagedSingle(t, ctx, svc, member, "Slow Burn", []string{"Channel"}, nil, nil)
	withCandidates(t, ctx, svc, id, candidateOver(approvedRelease, approvedGroup, "Wrong Song"), candidateOver(rematchRelease, rematchGroup, "Right Song"))
	approve(t, ctx, svc, member, id, approvedRelease)
	pid := entryItem(t, ctx, svc, id).PID
	takeBack(t, ctx, svc, member, id)
	if said := approve(t, ctx, svc, member, id, rematchRelease); len(said.Warnings) != 0 || len(said.Notes) != 0 {
		t.Errorf("the second approval said %+v, want nothing", said)
	}
	if it := entryItem(t, ctx, svc, id); it.PID != pid || it.Title != "Right Song" {
		t.Errorf("approved again = %s %q, want %s as the release has it", it.PID, it.Title, pid)
	}
}

// The same video downloaded twice, the first approved to the wrong release and
// undone. Where the second brought the song back it is the second's, and the first
// decided again joins it. Where the second only joined it the song is the first's
// still, whose next approval writes it.
func TestAnUndoneDownloadLeavesTheSongAnotherEntryBroughtBack(t *testing.T) {
	t.Parallel()
	const keeps = "already in the library; added to the item that holds it, which keeps its details"
	open := func(t *testing.T) (context.Context, *Library, *UserCtx, func() string) {
		ctx, svc, uc := managedUploadFixture(t)
		return ctx, svc, uc, func() string {
			id := stagedSingle(t, ctx, svc, uc, "Slow Burn (Official Video)", []string{"Channel"}, nil, nil)
			withCandidates(t, ctx, svc, id, candidateOver(approvedRelease, approvedGroup, "Wrong Song"), candidateOver(rematchRelease, rematchGroup, "Right Song"))
			return id
		}
	}
	t.Run("brought back", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc, download := open(t)
		first := download()
		approve(t, ctx, svc, uc, first, approvedRelease)
		pid := entryItem(t, ctx, svc, first).PID
		takeBack(t, ctx, svc, uc, first)
		second := download()
		approve(t, ctx, svc, uc, second, rematchRelease)
		if it := entryItem(t, ctx, svc, second); it.PID != pid || it.Title != "Right Song" {
			t.Fatalf("the second download is %s %q, want it to bring %s back as the release has it", it.PID, it.Title, pid)
		}
		said := approve(t, ctx, svc, uc, first, approvedRelease)
		if it := entryItem(t, ctx, svc, first); it.PID != pid || it.Title != "Right Song" {
			t.Errorf("the song reads %q, want what the second's approval gave it", it.Title)
		}
		if len(said.Notes) != 1 || !strings.Contains(said.Notes[0], keeps) {
			t.Errorf("the first's approval noted %q, want that it joined a song that keeps its details", said.Notes)
		}
		// A start that finds the file of an import cut off says the same of it.
		e := storedEntry(t, ctx, svc, first)
		_, p := decidedEntry(t, ctx, svc, first)
		joined, revived, err := svc.Ingest.joinedItem(ctx, &e, &p, &p.Tracks[0], entryItem(t, ctx, svc, first), nil)
		if !joined || revived || err != nil {
			t.Errorf("found after a stop: joined %v, brought back %v (%v), want it joined", joined, revived, err)
		}
	})
	t.Run("only joined", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc, download := open(t)
		first, second := download(), download()
		approve(t, ctx, svc, uc, first, approvedRelease)
		if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, second, "as-is", "", "", nil); err != nil {
			t.Fatal(err)
		}
		pid := entryItem(t, ctx, svc, first).PID
		if it := entryItem(t, ctx, svc, second); it.PID != pid || it.Title != "Wrong Song" {
			t.Fatalf("the second download is %s %q, want it on %s, which keeps its details", it.PID, it.Title, pid)
		}
		takeBack(t, ctx, svc, uc, first)
		approve(t, ctx, svc, uc, first, rematchRelease)
		if it := entryItem(t, ctx, svc, first); it.PID != pid || it.Title != "Right Song" {
			t.Errorf("approved again = %s %q, want %s as the release has it", it.PID, it.Title, pid)
		}
	})
}

// A rematch waiting over a song that left the library, by an undo or a deletion,
// has nothing to write: approving or marking it is refused and the entry waits. Once
// the song is back it goes.
func TestARematchOfASongThatLeftTheLibraryIsRefused(t *testing.T) {
	t.Parallel()
	for _, undone := range []bool{true, false} {
		t.Run(map[bool]string{true: "undone", false: "deleted"}[undone], func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, "Slow Burn", []string{"Channel"}, nil, nil)
			withCandidates(t, ctx, svc, id, candidateOver(approvedRelease, approvedGroup, "Wrong Song"))
			approve(t, ctx, svc, uc, id, approvedRelease)
			song := entryItem(t, ctx, svc, id)
			again, err := svc.Ingest.RematchItem(ctx, uc, itemAPIPID(song))
			if err != nil {
				t.Fatal(err)
			}
			withCandidates(t, ctx, svc, again, candidateOver(rematchRelease, rematchGroup, "Right Song"))
			if undone {
				takeBack(t, ctx, svc, uc, id)
			} else if _, err := svc.Tools.DeleteItems(ctx, uc, []string{itemAPIPID(song)}, "trash", false); err != nil {
				t.Fatal(err)
			}
			gone, err := svc.lib.Get(ctx, song.PID)
			if err != nil {
				t.Fatal(err)
			}
			for _, action := range []string{"approve", "unofficial"} {
				if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, again, action, "", "", nil); KindOf(err) != KindConflict || RefusalParams(err)["reason"] != "songs-gone" {
					t.Errorf("%s = %v (%v), want it refused as songs-gone", action, err, RefusalParams(err))
				}
			}
			if it, err := svc.lib.Get(ctx, song.PID); err != nil || it.Title != gone.Title || storedEntry(t, ctx, svc, again).Status != reviewPending {
				t.Errorf("the song reads %q (%v), want %q and the rematch waiting", it.Title, err, gone.Title)
			}
			if !undone {
				return
			}
			approve(t, ctx, svc, uc, id, approvedRelease)
			approve(t, ctx, svc, uc, again, rematchRelease)
			if it := entryItem(t, ctx, svc, id); it.PID != song.PID || it.Title != "Right Song" {
				t.Errorf("back in the library and rematched it is %s %q, want %s as the rematch has it", it.PID, it.Title, song.PID)
			}
		})
	}
}

// An approval undone long after its upload leaves the one copy there is in staging:
// the time an upload may wait is over, and the janitor leaves it. A discard still
// removes it.
func TestAnUndoneFileOutlivesTheJanitor(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	id := stagedSingle(t, ctx, svc, uc, "Slow Burn", []string{"Channel"}, nil, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE uploads SET expires_at_ns = ?`, time.Now().Add(-time.Hour).UnixNano()); err != nil {
		t.Fatal(err)
	}
	takeBack(t, ctx, svc, uc, id)
	for range 3 {
		svc.Ingest.DrainExpiredUploads(ctx)
	}
	wantWaitingAgain(t, ctx, svc, uc, id)
	staged := wantStagedAgain(t, ctx, svc, id)[0]
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "discard", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the discarded file: %v, want it gone", err)
	}
}

// downloadsAt is openServiceAt over a managed library whose source delivers downloads.
func downloadsAt(t *testing.T, dataDir string) (context.Context, *Library, *UserCtx, func()) {
	t.Helper()
	return openServiceAt(t, dataDir, func(cfg *Config) {
		cfg.Roots[0].Managed, cfg.AllowPrivateFeedHosts = true, true
		cfg.SourceProviders = []source.Provider{&stagingSource{}}
	})
}

// A download that asked not to be identified imported itself. Taken back it waits for
// a person, and no start imports it again.
func TestAnUndoneDeclinedDownloadWaitsThroughARestart(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, uc, stop := downloadsAt(t, dataDir)
	if _, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", new(false), nil); err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	var id string
	if err := svc.db.Reader().QueryRowContext(ctx, `SELECT review_entry_id FROM uploads`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if e := listed(t, ctx, svc, uc, id); e.Status != reviewAsIs || !e.Revertible {
		t.Fatalf("the download reads %s (revertible %v), want it imported as it is", e.Status, e.Revertible)
	}
	takeBack(t, ctx, svc, uc, id)
	wantWaitingAgain(t, ctx, svc, uc, id)
	stop()

	ctx, svc, uc, stop = downloadsAt(t, dataDir)
	svc.Ingest.loadWaitingImports(ctx)
	if left, err := svc.db.ReviewEntriesDeclinedInFlight(ctx, time.Now().UnixNano(), toolTaskMaxAttempts); err != nil || len(left) != 0 {
		t.Errorf("a start would import %v (%v), want nothing", left, err)
	}
	wantWaitingAgain(t, ctx, svc, uc, id)
	wantStagedAgain(t, ctx, svc, id)
	if n := waitingCount(t, ctx, svc, uc); n != 1 {
		t.Errorf("the inbox counts %d, want the entry waiting", n)
	}
	stop()
}

// Songs imported as an audiobook by mistake had its details written into them.
// Undone they read their own again, and land as the songs they are.
func TestSongsImportedAsABookReadTheirOwnTagsOnceUndone(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	own := map[string]map[string]string{
		"one.flac":  {"TITLE": "First", "ARTIST": "Ann", "ALBUM": "Side A", "TRACKNUMBER": "7"},
		"two.flac":  {"TITLE": "Second", "ARTIST": "Bea", "ALBUMARTIST": "The Band", "ALBUM": "Side B"},
		"xtra.flac": {"TITLE": "Third", "ARTIST": "Cy", "ALBUM": "Side C"},
	}
	var paths []string
	for _, name := range slices.Sorted(maps.Keys(own)) {
		made, err := fixtures.Generate(dir, fixtures.Spec{Name: strings.TrimSuffix(name, ".flac"), Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: own[name]})
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, made...)
	}
	setArtists(t, ctx, paths[0], "Ann", "Abe")
	id := pendingUnit(t, ctx, svc, uc, paths...)
	before := listed(t, ctx, svc, uc, id)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "audiobook", nil); err != nil {
		t.Fatal(err)
	}
	_, p := decidedEntry(t, ctx, svc, id)
	for _, doc := range p.Tracks {
		if on := fileTag(t, doc.Dst, tag.Album); on == own[filepath.Base(doc.Path)]["ALBUM"] {
			t.Fatalf("%s is on %q, want it named for the book", doc.Dst, on)
		}
	}
	if _, warnings := takeBack(t, ctx, svc, uc, id); len(warnings) != 0 {
		t.Errorf("warnings = %q, want none", warnings)
	}
	wantWaitingAgain(t, ctx, svc, uc, id)
	if e := listed(t, ctx, svc, uc, id); e.MediaType != before.MediaType || e.Title != before.Title {
		t.Errorf("undone it is %s %q, want %s %q as sent in", e.MediaType, e.Title, before.MediaType, before.Title)
	}
	for _, path := range wantStagedAgain(t, ctx, svc, id) {
		name := filepath.Base(path)
		for _, key := range []tag.Key{tag.Title, tag.Album, tag.AlbumArtist, tag.TrackNumber, tag.TrackTotal} {
			if got := fileTag(t, path, key); got != own[name][string(key)] {
				t.Errorf("%s of the staged %s = %q, want %q", key, name, got, own[name][string(key)])
			}
		}
		want := []string{own[name]["ARTIST"]}
		if name == "one.flac" {
			want = append(want, "Abe")
		}
		if got := fileTags(t, path, tag.Artist); !slices.Equal(got, want) {
			t.Errorf("artists of the staged %s = %q, want %q", name, got, want)
		}
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	_, p = decidedEntry(t, ctx, svc, id)
	for _, doc := range p.Tracks {
		want := own[filepath.Base(doc.Path)]["ALBUM"]
		if it, err := svc.lib.Get(ctx, model.PID(doc.PID)); err != nil || it.Kind != model.KindTrack || it.Album != want {
			t.Errorf("imported again = %+v (%v), want a song on %q", it, err, want)
		}
	}
}

// A file that joined a song the library had goes back alone: the library's own file
// and the song stay.
func TestAnUndoneCopyGoesBackAlone(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	first := stagedSingle(t, ctx, svc, uc, "Slow Burn", []string{"Nas"}, nil, nil)
	copied := stagedSingle(t, ctx, svc, uc, "Slow Burn (Upload)", []string{"Channel"}, nil, nil)
	for _, id := range []string{first, copied} {
		if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	song := entryItem(t, ctx, svc, first)
	if _, p := decidedEntry(t, ctx, svc, copied); !p.Tracks[0].Joined || p.Tracks[0].PID != string(song.PID) {
		t.Fatalf("the copy landed as %+v, want it on the song", p.Tracks[0])
	}
	if _, warnings := takeBack(t, ctx, svc, uc, copied); len(warnings) != 0 {
		t.Errorf("warnings = %q, want none", warnings)
	}
	wantWaitingAgain(t, ctx, svc, uc, copied)
	wantStagedAgain(t, ctx, svc, copied)
	files, err := svc.lib.ItemFiles(ctx, song.PID)
	if err != nil || len(files) != 1 || string(files[0].Path) != string(song.Path) {
		t.Errorf("the song's files = %+v (%v), want the one it had", files, err)
	}
	if now := entryItem(t, ctx, svc, first); now.Title != "Slow Burn" || now.Artist != "Nas" {
		t.Errorf("the song reads %q by %q, want it as it was", now.Title, now.Artist)
	}
}

// The song of an account deleted since has no upload to go back to: an undo gives it
// back its names and leaves it where it is, for the next decision.
func TestAnUndoneImportOfADeletedAccountStays(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	_, member := memberAs(t, ctx, svc, AccountCreate{Username: "member", UploadEnabled: true})
	id := stagedSingle(t, ctx, svc, member, "Slow Burn", []string{"Channel"}, nil, nil)
	withCandidates(t, ctx, svc, id, candidateOver(approvedRelease, approvedGroup, "Approved Title"))
	approve(t, ctx, svc, uc, id, approvedRelease)
	_, p := decidedEntry(t, ctx, svc, id)
	if _, err := svc.Identity.DeleteAccount(ctx, uc, member.ID, AccountDeletion{}); err != nil {
		t.Fatal(err)
	}
	got, warnings := takeBack(t, ctx, svc, uc, id)
	if want := []string{filepath.Base(p.Tracks[0].Dst) + ": the account that sent it is gone, so it stays in the library"}; got.Status != reviewPending || !slices.Equal(warnings, want) {
		t.Errorf("undone = %s, saying %q; want it pending and %q", got.Status, warnings, want)
	}
	if it := entryItem(t, ctx, svc, id); !inLibrary(t, ctx, svc, it.PID) || it.Title != "Slow Burn" {
		t.Errorf("the song = %+v, want it in the library under its delivered title", it)
	}
	approve(t, ctx, svc, uc, id, approvedRelease)
	if it := entryItem(t, ctx, svc, id); it.Title != "Approved Title" {
		t.Errorf("approved again it reads %q, want the release's title", it.Title)
	}
}

// An undo the library or the server takes no writes for is refused ahead of any: the
// song stays as the approval has it, and the undo goes once they take writes.
func TestAReadOnlyLibraryRefusesAnUndoUntouched(t *testing.T) {
	t.Parallel()
	for _, whole := range []bool{false, true} {
		t.Run(map[bool]string{false: "the library", true: "the server"}[whole], func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, "Slow Burn", []string{"Channel"}, nil, nil)
			withCandidates(t, ctx, svc, id, candidateOver(approvedRelease, approvedGroup, "Approved Title"))
			approve(t, ctx, svc, uc, id, approvedRelease)
			readOnly := func(on bool) {
				if whole {
					setServerReadOnly(t, ctx, svc, on)
				} else if err := svc.Settings.LibraryReadOnlySet(ctx, uc, libraryAt(t, ctx, svc, svc.Roots.libraryRoots()[0].Path).PID, on); err != nil {
					t.Fatal(err)
				}
			}
			before := storedEntry(t, ctx, svc, id)
			readOnly(true)
			if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); KindOf(err) != KindReadOnly {
				t.Fatalf("undo = %v, want it refused as read-only", err)
			}
			if storedEntry(t, ctx, svc, id) != before {
				t.Error("the refused undo changed the entry")
			}
			if it := entryItem(t, ctx, svc, id); it.Title != "Approved Title" || fileTag(t, string(it.Path), tag.Title) != "Approved Title" {
				t.Errorf("the song reads %q, want the approval's title", it.Title)
			}
			readOnly(false)
			takeBack(t, ctx, svc, uc, id)
			wantWaitingAgain(t, ctx, svc, uc, id)
			wantStagedAgain(t, ctx, svc, id)
		})
	}
}

// setArtists writes a file's artists, as a tagger does.
func setArtists(t *testing.T, ctx context.Context, path string, artists ...string) {
	t.Helper()
	doc, err := waxlabel.ParseFile(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := doc.Edit().Set(tag.Artist, artists...).Prepare()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := plan.Execute(ctx, waxlabel.SaveBack()); err != nil {
		t.Fatal(err)
	}
}

// A file another program wrote to since the library read it stays where it is, and is
// named. The rest of the entry goes back, and the next decision takes the one that
// stayed as it stands. Alone, it refuses the undo.
func TestAnUndoLeavesAFileChangedOutside(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnit(t, ctx, svc, uc, unitTrack(t, dir, "u1", "Unit One", "1"), unitTrack(t, dir, "u2", "Unit Two", "2"))
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	_, p := decidedEntry(t, ctx, svc, id)
	stays, goes := p.Tracks[0], p.Tracks[1]
	setArtists(t, ctx, stays.Dst, "Retagged Elsewhere")
	got, warnings := takeBack(t, ctx, svc, uc, id)
	if want := filepath.Base(stays.Dst) + ": another program changed it since the library last read it, so it stays there"; got.Status != reviewPending || !slices.Equal(warnings, []string{want}) {
		t.Errorf("undone = %s, saying %q; want it pending and %q", got.Status, warnings, want)
	}
	if !inLibrary(t, ctx, svc, model.PID(stays.PID)) || inLibrary(t, ctx, svc, model.PID(goes.PID)) {
		t.Error("want the changed file's song in the library and the other out of it")
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatalf("deciding again: %v", err)
	}
	if _, p := decidedEntry(t, ctx, svc, id); p.Tracks[0].PID != stays.PID || p.Tracks[1].PID != goes.PID {
		t.Errorf("decided again = %+v, want both songs as they were", p.Tracks)
	}

	_, alone := pendingUploadEntry(t, ctx, svc, uc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, alone, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	setArtists(t, ctx, string(entryItem(t, ctx, svc, alone).Path), "Retagged Elsewhere")
	if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, alone); KindOf(err) != KindConflict || RefusalParams(err)["reason"] != "file-changed" {
		t.Errorf("undo of one changed file = %v (%v), want a conflict over it", err, RefusalParams(err))
	}
	wantUndoLeft(t, ctx, svc, uc, alone, reviewAsIs)
}

// wantUndoLeft checks an undo somebody was refused left the decision standing, theirs
// to take back again and no start's.
func wantUndoLeft(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id, status string) {
	t.Helper()
	if e := listed(t, ctx, svc, uc, id); e.Status != status || !e.Revertible {
		t.Errorf("the entry reads %s (revertible %v), want it %s and to be undone still", e.Status, e.Revertible, status)
	}
	if left, err := svc.db.ReviewEntriesMidUndo(ctx); err != nil || len(left) != 0 {
		t.Errorf("a start would undo %v (%v), want nothing", left, err)
	}
}

// An undo while another job moves files is refused as busy, and asked again once that
// ended it goes through.
func TestAnUndoDuringAScanIsBusyAndThenGoes(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, _ := fillerLibrary(t)
	id := stagedSingle(t, ctx, svc, uc, "Nas - How Ya Livin' (Official Video)", []string{"Blue Room Records"}, &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "unofficial", "", "", nil); err != nil {
		t.Fatal(err)
	}
	scan := startForcedRescan(t, ctx, svc)
	if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); KindOf(err) != KindCatalogBusy {
		t.Errorf("undo during the scan = %v, want catalog-busy", err)
	}
	wantUndoLeft(t, ctx, svc, uc, id, reviewUnofficial)
	waitForEnd(t, ctx, svc, scan)
	if _, warnings := takeBack(t, ctx, svc, uc, id); len(warnings) != 0 {
		t.Errorf("warnings = %q, want none", warnings)
	}
	wantWaitingAgain(t, ctx, svc, uc, id)
	if staged := wantStagedAgain(t, ctx, svc, id)[0]; fileTag(t, staged, tag.Title) != "Nas - How Ya Livin' (Official Video)" {
		t.Errorf("the file reads %q, want its delivered title", fileTag(t, staged, tag.Title))
	}
}

// dies runs what the process is killed in the middle of.
func dies(t *testing.T, run func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("it ran to its end, want it stopped")
		}
	}()
	run()
}

// An undo the server was stopped in, wherever it was, is finished by the next start:
// the song is out, its files staged, and the entry waits. Approved again the songs are
// the ones they were.
func TestAStartFinishesAnUndoAStopCutOff(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"fields", "take back", "part way", "stage"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			dataDir := t.TempDir()
			ctx, svc, uc, stop := downloadsAt(t, dataDir)
			dir := t.TempDir()
			id := pendingUnit(t, ctx, svc, uc, unitTrack(t, dir, "u1", "Unit One", "1"), unitTrack(t, dir, "u2", "Unit Two", "2"))
			withCandidates(t, ctx, svc, id, candidateOver(approvedRelease, approvedGroup, "First", "Second"))
			approve(t, ctx, svc, uc, id, approvedRelease)
			_, p := decidedEntry(t, ctx, svc, id)
			svc.Ingest.joinStepHook = func(step string) error {
				if at == "part way" && step == "take back" {
					if _, err := svc.lib.TakeBack(ctx, []inbox.TakeBackFile{{FilePID: model.PID(p.Tracks[0].FilePID), Dst: p.Tracks[0].Path}}); err != nil {
						t.Error(err)
					}
					panic("killed")
				}
				if step == at {
					panic("killed")
				}
				return nil
			}
			dies(t, func() { _, _, _ = svc.Ingest.RevertReviewEntry(ctx, uc, id) })
			if e := storedEntry(t, ctx, svc, id); e.Status != reviewApplied {
				t.Fatalf("stopped = %s, want it decided still", e.Status)
			}
			stop()

			ctx, svc, uc, _ = downloadsAt(t, dataDir)
			waitFor(t, func() bool {
				// Pending a moment before the start lets go of it.
				free, ok := svc.Ingest.claimEntry(id)
				if ok {
					free()
				}
				return ok && storedEntry(t, ctx, svc, id).Status == reviewPending
			}, "the start to finish the undo")
			wantWaitingAgain(t, ctx, svc, uc, id)
			for i, path := range wantStagedAgain(t, ctx, svc, id) {
				if want := []string{"Unit One", "Unit Two"}[i]; fileTag(t, path, tag.Title) != want || fileTag(t, path, tag.Album) != "Unit Album" {
					t.Errorf("the staged file reads %q on %q, want %q as delivered", fileTag(t, path, tag.Title), fileTag(t, path, tag.Album), want)
				}
			}
			approve(t, ctx, svc, uc, id, approvedRelease)
			if _, again := decidedEntry(t, ctx, svc, id); again.Tracks[0].PID != p.Tracks[0].PID || again.Tracks[1].PID != p.Tracks[1].PID {
				t.Errorf("approved again = %+v, want the songs they were", again.Tracks)
			}
		})
	}
}

// An import the server was stopped in after its files moved leaves an entry that
// named none of them. The next start finds them where they were going, as the entry's
// own, and the entry is decided as any that stopped part way.
func TestAStartFindsTheFilesOfAnImportAStopCutOff(t *testing.T) {
	t.Parallel()
	for _, all := range []bool{false, true} {
		t.Run(map[bool]string{false: "one of two", true: "both"}[all], func(t *testing.T) {
			t.Parallel()
			dataDir := t.TempDir()
			ctx, svc, uc, stop := downloadsAt(t, dataDir)
			dir := t.TempDir()
			id := pendingUnit(t, ctx, svc, uc, unitTrack(t, dir, "u1", "Unit One", "1"), unitTrack(t, dir, "u2", "Unit Two", "2"))
			withCandidates(t, ctx, svc, id, candidateOver(approvedRelease, approvedGroup, "First", "Second"))
			landed := map[string]model.PID{}
			svc.Ingest.applyImportHook = func(ctx context.Context, plan *inbox.Plan) (*inbox.Report, error) {
				if !all {
					plan.Actions = plan.Actions[:1]
				}
				rep, err := svc.lib.ApplyImport(ctx, plan)
				if err != nil {
					t.Error(err)
				}
				for _, f := range rep.Files {
					landed[f.Src] = f.ItemPID
				}
				panic("killed")
			}
			dies(t, func() { _, _, _ = svc.Ingest.DecideReviewEntry(ctx, uc, id, "approve", "", "", nil) })
			stop()

			ctx, svc, uc, _ = downloadsAt(t, dataDir)
			waitFor(t, func() bool {
				free, ok := svc.Ingest.claimEntry(id)
				if ok {
					free()
				}
				return ok && detailOf(t, ctx, svc, uc, id).MediumFixed
			}, "the start to find the files that landed")
			_, p := decidedEntry(t, ctx, svc, id)
			for _, doc := range p.Tracks {
				want, moved := landed[doc.Path]
				if doc.PID != string(want) || doc.Joined || moved != (doc.FilePID != "") {
					t.Errorf("%s = %+v, want it as %q, the entry's own", filepath.Base(doc.Path), doc, want)
				}
			}
			rows, err := svc.db.ListUploadsByReviewEntry(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if want, moved := landed[r.StagingPath]; (r.State == uploadImported) != moved || r.ItemPID != string(want) {
					t.Errorf("upload %s = %s naming %q, want %q", r.FileName, r.State, r.ItemPID, want)
				}
			}
			approve(t, ctx, svc, uc, id, approvedRelease)
			_, p = decidedEntry(t, ctx, svc, id)
			var titles []string
			for _, doc := range p.Tracks {
				it, err := svc.lib.Get(ctx, model.PID(doc.PID))
				if err != nil {
					t.Fatal(err)
				}
				titles = append(titles, it.Title)
			}
			if !slices.Equal(titles, []string{"First", "Second"}) {
				t.Errorf("approved = %q, want the release's titles", titles)
			}
			if pids := slices.Sorted(maps.Values(landed)); !slices.ContainsFunc(p.Tracks, func(d reviewTrackDoc) bool { return slices.Contains(pids, model.PID(d.PID)) }) {
				t.Errorf("approved %+v, want what had landed among them", p.Tracks)
			}
			takeBack(t, ctx, svc, uc, id)
			wantStagedAgain(t, ctx, svc, id)
		})
	}
}

// A song an organize moved, trashed by mistake and restored has a file row of its
// own at its new place, and its entry is undone all the same. The library's own copy
// of the same audio is never taken for it.
func TestAnUndoFindsASongMovedThenRestored(t *testing.T) {
	t.Parallel()
	for _, restored := range []bool{true, false} {
		t.Run(fmt.Sprintf("restored %t", restored), func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, "Slow Burn", []string{"Nas"}, nil, nil)
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
				t.Fatal(err)
			}
			song := entryItem(t, ctx, svc, id)
			if err := svc.lib.EditFields(ctx, song.PID, map[string]string{"album": "Moved Since"}, waxbin.EditOptions{Force: true, WriteBack: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.lib.Organize(ctx, query.New(query.EntityItems).Build(), waxbin.OrganizeOptions{}); err != nil {
				t.Fatal(err)
			}
			moved := string(entryItem(t, ctx, svc, id).Path)
			if moved == string(song.Path) {
				t.Fatalf("the organize left the song at %s", moved)
			}
			// The owner's own copy, which a scan puts on the same song.
			own := filepath.Join(filepath.Dir(filepath.Dir(moved)), "Kept", "own copy.flac")
			if err := os.MkdirAll(filepath.Dir(own), 0o755); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(moved)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(own, data, 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
				t.Fatal(err)
			}
			files, err := svc.lib.ItemFiles(ctx, song.PID)
			if err != nil || len(files) != 2 {
				t.Fatalf("the song's files = %+v (%v), want the entry's and the owner's", files, err)
			}
			for _, f := range files {
				if string(f.Path) != moved {
					continue
				}
				if _, err := svc.Tools.DeleteItemFiles(ctx, uc, itemAPIPID(song), []string{string(f.FilePID)}, "trash", false); err != nil {
					t.Fatal(err)
				}
			}
			if restored {
				entries, err := svc.Tools.TrashEntries(ctx, uc, false, 10)
				if err != nil || len(entries) != 1 {
					t.Fatalf("trash = %v (%v), want the entry's file", entries, err)
				}
				if err := svc.Tools.RestoreTrashEntry(ctx, uc, entries[0].ID); err != nil {
					t.Fatal(err)
				}
			}
			_, _, err = svc.Ingest.RevertReviewEntry(ctx, uc, id)
			if restored {
				if err != nil {
					t.Fatalf("undo = %v", err)
				}
				wantWaitingAgain(t, ctx, svc, uc, id)
				wantStagedAgain(t, ctx, svc, id)
			} else if KindOf(err) != KindConflict || RefusalParams(err)["reason"] != "songs-gone" {
				t.Errorf("undo = %v (%v), want a conflict over the song", err, RefusalParams(err))
			}
			if _, err := os.Stat(own); err != nil {
				t.Errorf("the owner's copy: %v, want it where it was", err)
			}
		})
	}
}

// A server started as it comes keeps its data in "./data", and undoes an import as
// one given a full path does.
func TestAnUndoGoesBackToARelativeDataFolder(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("data", 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, svc, uc := managedUploadFixtureWith(t, func(c *Config) { c.DataDir = "data" })
	id := stagedSingle(t, ctx, svc, uc, "Slow Burn", []string{"Nas"}, nil, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	takeBack(t, ctx, svc, uc, id)
	wantWaitingAgain(t, ctx, svc, uc, id)
	wantStagedAgain(t, ctx, svc, id)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Errorf("deciding again = %v", err)
	}
}

// What somebody keeps beside a song, a booklet or a folder's cover, goes to staging
// with the last song of its folder and comes back with it, never over what the
// folder it comes to has.
func TestWhatLiesBesideAnUndoneSongComesBackWithIt(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	id := stagedSingle(t, ctx, svc, uc, "Slow Burn", []string{"Nas"}, nil, nil)
	withCandidates(t, ctx, svc, id, candidateOver(approvedRelease, approvedGroup, "Right Song"))
	approve(t, ctx, svc, uc, id, approvedRelease)
	folder := filepath.Dir(string(entryItem(t, ctx, svc, id).Path))
	for _, name := range []string{"booklet.pdf", "album.nfo", "cover.jpg"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	takeBack(t, ctx, svc, uc, id)
	if _, err := os.Stat(folder); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the folder the song left = %v, want it gone with all it held", err)
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "album.nfo"), []byte("newer"), 0o644); err != nil {
		t.Fatal(err)
	}
	approve(t, ctx, svc, uc, id, approvedRelease)
	for name, want := range map[string]string{"booklet.pdf": "booklet.pdf", "cover.jpg": "cover.jpg", "album.nfo": "newer"} {
		if got, err := os.ReadFile(filepath.Join(folder, name)); err != nil || string(got) != want {
			t.Errorf("%s beside the song = %q (%v), want %q", name, got, err, want)
		}
	}
}

// An album's files go back to a staging folder each, and what lies beside them to one
// of those, so no folder of the wrong release is left behind without a song.
func TestWhatLiesBesideAnUndoneAlbumComesBackWithIt(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnit(t, ctx, svc, uc, unitTrack(t, dir, "u1", "One", "1"), unitTrack(t, dir, "u2", "Two", "2"), unitTrack(t, dir, "u3", "Three", "3"))
	withCandidates(t, ctx, svc, id, candidateOver(approvedRelease, approvedGroup, "One", "Two", "Three"))
	beside := []string{"booklet.pdf", "album.nfo", "cover.jpg"}
	approve(t, ctx, svc, uc, id, approvedRelease)
	folder := filepath.Dir(string(entryItem(t, ctx, svc, id).Path))
	for _, name := range beside {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, warnings := takeBack(t, ctx, svc, uc, id); len(warnings) != 0 {
		t.Errorf("warnings = %q, want none", warnings)
	}
	wantStagedAgain(t, ctx, svc, id)
	if _, err := os.Stat(folder); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the folder the album left = %v, want it gone with all it held", err)
	}
	approve(t, ctx, svc, uc, id, approvedRelease)
	folder = filepath.Dir(string(entryItem(t, ctx, svc, id).Path))
	for _, name := range beside {
		if got, err := os.ReadFile(filepath.Join(folder, name)); err != nil || string(got) != name {
			t.Errorf("%s beside the album = %q (%v), want it back", name, got, err)
		}
	}
}

// The cover and the .nfo kept in a wrong release's folder do not follow its song
// into the album the library has of the right one: there they would be that album's.
func TestAWrongReleasesCoverStaysOutOfTheRightAlbum(t *testing.T) {
	t.Parallel()
	const song = "Bohemian Rhapsody"
	r := openQueen(t, tagSet{"MUSICBRAINZ_ALBUMID": approvedRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}, "'39")
	wrong := opera(song)
	wrong.MBID, wrong.ReleaseGroupMBID, wrong.Title, wrong.Year = "6defd963-fe91-4550-b18e-82c685603c2b", "", "Greatest Hits", 1981
	id := r.downloaded(wrong, song, video(song))
	d := r.land(id, song)
	folder := filepath.Dir(string(r.item(song).Path))
	for _, name := range []string{"cover.jpg", "album.nfo", "booklet.pdf"} {
		r.must(os.WriteFile(filepath.Join(folder, name), []byte(name), 0o644))
	}
	r.undo(d)
	e, p := r.row(id)
	p.Candidates = []reviewCandidateDoc{opera(song)}
	e.BestMBID, e.Payload = approvedRelease, marshalJSON(p)
	r.must(r.svc.db.UpdateReviewEntry(r.ctx, e))
	r.land(id, song)
	album := filepath.Dir(string(r.item("'39").Path))
	if got := filepath.Dir(string(r.item(song).Path)); got != album {
		t.Fatalf("it lies in %s, want the album's %s", got, album)
	}
	for name, want := range map[string]bool{"cover.jpg": false, "album.nfo": false, "booklet.pdf": true} {
		if _, err := os.Stat(filepath.Join(album, name)); (err == nil) != want {
			t.Errorf("%s in the right album's folder = %v, want it there %v", name, err, want)
		}
	}
}

// One file of an undone album cannot be taken off the Uploads screen: that closes
// the entry, which would leave the others in staging with nothing to reach them by.
func TestAFileOfAnUndoneAlbumIsNotDeletedAlone(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	dir := t.TempDir()
	id := pendingUnit(t, ctx, svc, uc, unitTrack(t, dir, "u1", "One", "1"), unitTrack(t, dir, "u2", "Two", "2"))
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	takeBack(t, ctx, svc, uc, id)
	rows, err := svc.db.ListUploadsByReviewEntry(ctx, id)
	if err != nil || len(rows) != 2 {
		t.Fatalf("the entry's uploads = %v, %v", rows, err)
	}
	if err := svc.Ingest.DeleteUpload(ctx, uc, rows[0].ID); KindOf(err) != KindConflict || RefusalParams(err)["reason"] != "waits-together" {
		t.Errorf("deleting one of two = %v (%v), want a conflict that says it waits with others", err, RefusalParams(err))
	}
	wantWaitingAgain(t, ctx, svc, uc, id)
	wantStagedAgain(t, ctx, svc, id)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "discard", "", "", nil); err != nil {
		t.Errorf("discarding them together = %v", err)
	}
}

// A file an undo took out of the library is discarded for good, so that wants the
// permission a delete there does: its uploader can undo and decide again, and who
// may not delete leaves it waiting. What was never in the library is theirs to drop.
func TestDiscardingWhatWasInTheLibraryWantsTheDeletePermission(t *testing.T) {
	t.Parallel()
	deletes := DefaultPermissions()
	deletes.Delete = true
	for _, c := range []struct {
		name    string
		account AccountCreate
		may     bool
	}{
		{"upload alone", AccountCreate{Username: "uploads", UploadEnabled: true}, false},
		{"upload and delete", AccountCreate{Username: "deletes", UploadEnabled: true, Permissions: &deletes}, true},
	} {
		for _, by := range []string{"the entry", "the upload"} {
			t.Run(c.name+", by "+by, func(t *testing.T) {
				t.Parallel()
				ctx, svc, admin := managedUploadFixture(t)
				_, member := memberAs(t, ctx, svc, c.account)
				discard := func(uc *UserCtx, id string) error {
					if by == "the entry" {
						_, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "discard", "", "", nil)
						return err
					}
					rows, err := svc.db.ListUploadsByReviewEntry(ctx, id)
					if err != nil || len(rows) != 1 {
						t.Fatalf("the entry's uploads = %v, %v", rows, err)
					}
					return svc.Ingest.DeleteUpload(ctx, uc, rows[0].ID)
				}
				fresh := stagedSingle(t, ctx, svc, member, "Never In", []string{"Nas"}, nil, nil)
				if detailOf(t, ctx, svc, member, fresh).Returned {
					t.Error("an entry nobody decided reads as back from the library")
				}
				if err := discard(member, fresh); err != nil {
					t.Errorf("discarding what was never in the library = %v", err)
				}
				id := stagedSingle(t, ctx, svc, member, "Slow Burn", []string{"Nas"}, nil, nil)
				if _, _, err := svc.Ingest.DecideReviewEntry(ctx, member, id, "as-is", "", "", nil); err != nil {
					t.Fatal(err)
				}
				takeBack(t, ctx, svc, member, id)
				if !detailOf(t, ctx, svc, member, id).Returned {
					t.Error("the undone entry does not read as back from the library")
				}
				err := discard(member, id)
				if c.may {
					if err != nil {
						t.Errorf("discard = %v, want it done", err)
					}
					return
				}
				if KindOf(err) != KindForbidden {
					t.Errorf("discard = %v, want it forbidden", err)
				}
				wantWaitingAgain(t, ctx, svc, member, id)
				wantStagedAgain(t, ctx, svc, id)
				if err := discard(admin, id); err != nil {
					t.Errorf("an administrator's discard = %v", err)
				}
			})
		}
	}
}
