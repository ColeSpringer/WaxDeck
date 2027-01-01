package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// releaseStatus reads an item's release-status tag: its values and
// whether its lock is set.
func releaseStatus(t *testing.T, ctx context.Context, svc *Library, pid model.PID) ([]string, bool) {
	t.Helper()
	tags, err := svc.lib.ItemTags(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	var values []string
	for _, tg := range tags {
		if tg.Key == releaseStatusKey {
			values = tg.Values
		}
	}
	return values, lockedFields(t, ctx, svc, pid)[model.TagLockField(releaseStatusKey)]
}

// lockedFields is the item's locked fields.
func lockedFields(t *testing.T, ctx context.Context, svc *Library, pid model.PID) map[string]bool {
	t.Helper()
	prov, err := svc.lib.Provenance(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, p := range prov {
		if p.Locked {
			out[p.Field] = true
		}
	}
	return out
}

// changeEntry changes a stored entry as change says.
func changeEntry(t *testing.T, ctx context.Context, svc *Library, id string, change func(*wdb.ReviewEntry, *reviewPayload)) {
	t.Helper()
	e, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var p reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &p); err != nil {
		t.Fatal(err)
	}
	change(&e, &p)
	e.Payload = marshalJSON(p)
	if err := svc.db.UpdateReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
}

// waitingCount is the count on the caller's open review row, zero with
// none open: a resolved row stays listed beside a new one.
func waitingCount(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) int {
	t.Helper()
	n := 0
	for _, row := range eventRows(t, ctx, svc, uc, "review-ready") {
		if row.ResolvedAt.IsZero() {
			n += row.Count
		}
	}
	return n
}

// listed is how the caller's queue listing shows the entry.
func listed(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) ReviewEntryDTO {
	t.Helper()
	page, _, err := svc.Ingest.ListReviewQueue(ctx, uc, "", "", 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range page {
		if e.ID == id {
			return e
		}
	}
	t.Fatalf("entry %s is not in the caller's queue", id)
	return ReviewEntryDTO{}
}

// A skipped upload goes back to the queue: pending with its candidates
// and its search, counted in the inbox again, its file still staged, and
// decided as any pending entry is.
func TestASkippedUploadReopens(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	up, id := pendingUploadEntry(t, ctx, svc, uc)
	drainIdentify(t, ctx, svc)
	cand := reviewCandidateDoc{MBID: approvedRelease, Title: "Kept", Artist: "Night Transit", TrackCount: 1, SimilarityPct: 71}
	changeEntry(t, ctx, svc, id, func(_ *wdb.ReviewEntry, p *reviewPayload) {
		p.Candidates = []reviewCandidateDoc{cand}
		p.Override = &reviewOverride{Artist: "Night Transit"}
	})
	if n := waitingCount(t, ctx, svc, uc); n != 1 {
		t.Fatalf("inbox before the skip counts %d, want one waiting", n)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "skip", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if e := listed(t, ctx, svc, uc, id); !e.Revertible {
		t.Error("a skipped upload with its file staged reads not reopenable")
	}
	if n := waitingCount(t, ctx, svc, uc); n != 0 {
		t.Fatalf("inbox after the skip counts %d, want none", n)
	}

	got, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got.Status != reviewPending || got.DecidedBy != "" || !got.DecidedAt.IsZero() || got.Identifying || got.Revertible {
		t.Errorf("reopened entry = %+v, want it pending, undecided, not identifying", got)
	}
	status, p := decidedEntry(t, ctx, svc, id)
	if status != reviewPending || len(p.Candidates) != 1 || p.Candidates[0].MBID != cand.MBID || p.Override == nil {
		t.Errorf("reopened entry = %s with %+v and search %+v, want pending with its candidate and search", status, p.Candidates, p.Override)
	}
	if n := waitingCount(t, ctx, svc, uc); n != 1 {
		t.Errorf("inbox after the reopen counts %d, want the entry counted again", n)
	}
	stagedStill(t, ctx, svc, up.ID)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatalf("deciding the reopened entry: %v", err)
	}
	if status, _ := decidedEntry(t, ctx, svc, id); status != reviewAsIs {
		t.Errorf("status = %s, want as-is", status)
	}
}

// Reopening takes the revert's permission: an administrator, and the
// person who skipped. The uploader of an entry somebody else skipped may
// not.
func TestWhoMayReopenASkippedEntry(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := managedUploadFixture(t)
	member := memberCtx(t, ctx, svc, "uploader")
	for _, c := range []struct {
		name      string
		skippedBy string
		caller    *UserCtx
		ok        bool
	}{
		{"the uploader who skipped it", member.ID, member, true},
		{"an administrator", member.ID, admin, true},
		{"the uploader of an administrator's skip", admin.ID, member, false},
	} {
		_, id := pendingUploadEntry(t, ctx, svc, admin)
		changeEntry(t, ctx, svc, id, func(e *wdb.ReviewEntry, _ *reviewPayload) {
			markDecided(e, reviewSkipped, c.skippedBy)
			e.UploadedBy = member.ID
		})
		if e := listed(t, ctx, svc, c.caller, id); e.Revertible != c.ok {
			t.Errorf("%s: listed revertible = %v, want %v", c.name, e.Revertible, c.ok)
		}
		if d, err := svc.Ingest.GetReviewEntry(ctx, c.caller, id); err != nil || d.Revertible != c.ok {
			t.Errorf("%s: detail revertible = %v (%v), want %v", c.name, d.Revertible, err, c.ok)
		}
		_, _, err := svc.Ingest.RevertReviewEntry(ctx, c.caller, id)
		switch {
		case c.ok && err != nil:
			t.Errorf("%s reopening: %v, want it reopened", c.name, err)
		case !c.ok && KindOf(err) != KindForbidden:
			t.Errorf("%s reopening: %v, want forbidden", c.name, err)
		}
	}
}

// A skipped upload whose staged file is gone has nothing left to decide:
// it cannot be reopened, and says so before anyone asks.
func TestASkippedUploadWithoutItsFileStaysSkipped(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	up, id := pendingUploadEntry(t, ctx, svc, uc)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "skip", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(svc.Ingest.stagingDir, up.ID)); err != nil {
		t.Fatal(err)
	}
	if e := listed(t, ctx, svc, uc, id); e.Revertible {
		t.Error("a skipped upload without its file reads reopenable in the listing")
	}
	if d, err := svc.Ingest.GetReviewEntry(ctx, uc, id); err != nil || d.Revertible {
		t.Errorf("detail revertible = %v (%v), want false", d.Revertible, err)
	}
	if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); KindOf(err) != KindConflict || RefusalParams(err)["reason"] != "staged-files-gone" {
		t.Fatalf("reopen = %v (%v), want a conflict over its files", err, RefusalParams(err))
	}
	if status, _ := decidedEntry(t, ctx, svc, id); status != reviewSkipped {
		t.Errorf("status = %s, want it still skipped", status)
	}
}

// An unofficial decision, under either name, and one that filed the
// suggested name each give the download back as it was delivered, with no
// mark. Kept as it is then, it reads as a plain as-is decision leaves one:
// the delivered artist and title, the single's album that title gives, no
// mark, nothing locked.
func TestTheNamingAndMarkingDecisionsRevertToAsIs(t *testing.T) {
	t.Parallel()
	const raw = "Nas - How Ya Livin' (Official Video)"
	suggested := &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}
	for _, c := range []struct {
		action string
		use    *bool
	}{{"unofficial", new(true)}, {"unofficial", nil}, {"unofficial", new(false)}, {"as-is", new(true)}} {
		name := c.action
		if c.use != nil {
			name += " with the flag " + strconv.FormatBool(*c.use)
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, raw, []string{"Blue Room Records"}, suggested, nil)
			got, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, c.action, "", "", c.use)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Revertible {
				t.Error("the decision reads not revertible")
			}
			title, artist := "How Ya Livin'", "Nas"
			if c.use != nil && !*c.use {
				title, artist = raw, "Blue Room Records"
			}
			if it := entryItem(t, ctx, svc, id); it.Title != title || it.Artist != artist {
				t.Errorf("decided = %q by %q, want %q by %q", it.Title, it.Artist, title, artist)
			}
			reverted, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id)
			if err != nil {
				t.Fatalf("revert: %v", err)
			}
			if reverted.Status != reviewPending || reverted.Revertible {
				t.Errorf("reverted entry = %+v, want it waiting", reverted)
			}
			staged := wantStagedAgain(t, ctx, svc, id)[0]
			for key, want := range map[tag.Key]string{tag.Title: raw, tag.Artist: "Blue Room Records", tag.Album: "", tag.AlbumArtist: "", releaseStatusKey: ""} {
				if got := fileTag(t, staged, key); got != want {
					t.Errorf("%s of the staged file = %q, want %q as delivered", key, got, want)
				}
			}
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
				t.Fatal(err)
			}
			it := entryItem(t, ctx, svc, id)
			if it.Title != raw || it.Artist != "Blue Room Records" || it.Album != raw+singleAlbumSuffix || it.AlbumArtist != "Blue Room Records" {
				t.Errorf("after the revert = %q by %q on %q by %q, want the delivered tags and their single's album",
					it.Title, it.Artist, it.Album, it.AlbumArtist)
			}
			if values, locked := releaseStatus(t, ctx, svc, it.PID); len(values) != 0 || locked {
				t.Errorf("release status after the revert = %q (locked %v), want none", values, locked)
			}
			locks := lockedFields(t, ctx, svc, it.PID)
			for _, f := range []string{"title", "artist", "album", "album_artist"} {
				if locks[f] {
					t.Errorf("%s is locked after the revert", f)
				}
			}
		})
	}
}

// A download stating its artists, as an Art Track by three does, filed
// under the release's credit a person searched for, gets every artist back
// from the revert: a file naming each, and once it lands again a credit each,
// never one artist named "A, B, C".
func TestANamingRevertGivesADownloadBackItsStatedArtists(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	stated := []string{"JAY-Z", "Kanye West", "Frank Ocean"}
	id := stagedSingle(t, ctx, svc, uc, "No Church in the Wild", stated,
		&reviewOverride{Artist: "JAY-Z", Title: "No Church in the Wild"}, &reviewOverride{Artist: "JAY-Z & Kanye West"})
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", new(true)); err != nil {
		t.Fatal(err)
	}
	it := entryItem(t, ctx, svc, id)
	if got := artistCredits(t, ctx, svc, it.PID); !slices.Equal(got, []string{"JAY-Z & Kanye West"}) {
		t.Fatalf("artists once filed = %q, want the searched name", got)
	}
	if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if got := fileTags(t, wantStagedAgain(t, ctx, svc, id)[0], tag.Artist); !slices.Equal(got, stated) {
		t.Errorf("file ARTIST after the revert = %q, want %q", got, stated)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	it = entryItem(t, ctx, svc, id)
	if got := artistCredits(t, ctx, svc, it.PID); !slices.Equal(got, stated) {
		t.Errorf("artists after the revert = %q, want %q", got, stated)
	}
	locks := lockedFields(t, ctx, svc, it.PID)
	if locks["artist"] || locks[model.CreditField(model.RoleArtist)] {
		t.Errorf("the artists are locked after the revert: %v", locks)
	}
}

// A scanned track marked unofficial reverts to what it read: its fields
// untouched, the mark gone, and its entry waiting.
func TestAnUnofficialScanEntryRevertsItsMark(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{})
	e := pendingMatch(t, f.ctx, f.svc, approvedCandidate(), f.it)
	if _, _, err := f.svc.Ingest.DecideReviewEntry(f.ctx, f.uc, e.ID, "unofficial", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if values, locked := releaseStatus(t, f.ctx, f.svc, f.it.PID); !slices.Equal(values, []string{releaseStatusUnofficial}) || !locked {
		t.Fatalf("mark = %q (locked %v), want it set and locked", values, locked)
	}
	if _, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, e.ID); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if values, locked := releaseStatus(t, f.ctx, f.svc, f.it.PID); len(values) != 0 || locked {
		t.Errorf("mark after the revert = %q (locked %v), want none", values, locked)
	}
	it, err := f.svc.lib.Get(f.ctx, f.it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if it.Title != f.it.Title || it.Artist != f.it.Artist || it.Album != f.it.Album {
		t.Errorf("fields after the revert = %q / %q / %q, want them as scanned", it.Title, it.Artist, it.Album)
	}
	if status, _ := decidedEntry(t, f.ctx, f.svc, e.ID); status != reviewPending {
		t.Errorf("status = %s, want it waiting again", status)
	}
}

// An unofficial attempt with the suggestion that failed after its writes
// is taken back by the retry where the track still holds what it wrote,
// and only there: a title somebody set since stands.
func TestARetryTakesBackOnlyWhatAFailedNamingWrote(t *testing.T) {
	t.Parallel()
	const raw = "Nas - How Ya Livin' (Official Video)"
	ctx, svc, uc := managedUploadFixture(t)
	id := stagedSingle(t, ctx, svc, uc, raw, []string{"Blue Room Records"}, &reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
	svc.Ingest.decidedWriteHook = func() error { return errors.New("the database is full") }
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "unofficial", "", "", new(true)); err == nil {
		t.Fatal("the decision stood, want its last write to fail")
	}
	svc.Ingest.decidedWriteHook = nil
	it := entryItem(t, ctx, svc, id)
	if it.Artist != "Nas" || it.Title != "How Ya Livin'" {
		t.Fatalf("after the failed attempt = %q by %q, want the suggestion written", it.Title, it.Artist)
	}
	if err := svc.lib.EditFields(ctx, it.PID, map[string]string{"title": "A Person's Title"},
		waxbin.EditOptions{Lock: model.LockOn, Force: true}); err != nil {
		t.Fatal(err)
	}
	got, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	it = entryItem(t, ctx, svc, id)
	if it.Artist != "Blue Room Records" || it.Title != "A Person's Title" || it.Album != "A Person's Title"+singleAlbumSuffix {
		t.Errorf("after the retry = %q by %q on %q, want the delivered artist, the person's title and its single's album",
			it.Title, it.Artist, it.Album)
	}
	if values, _ := releaseStatus(t, ctx, svc, it.PID); len(values) != 0 {
		t.Errorf("release status after the retry = %q, want the failed attempt's mark taken back", values)
	}
	if !got.Revertible {
		t.Error("a download kept as it is reads not revertible")
	}
}

// An as-is decision with nothing of the suggestion and no mark wrote nothing
// but the single's album, and one filing a download that already reads the
// suggested name under it no more. Each is taken back all the same, its file as
// it was delivered.
func TestAPlainKeptDownloadIsTakenBack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, title, artist string
		use                 *bool
	}{
		{"without the suggestion", "Nas - How Ya Livin' (Official Video)", "Blue Room Records", nil},
		{"reading the name already", "How Ya Livin'", "Nas", new(true)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := managedUploadFixture(t)
			id := stagedSingle(t, ctx, svc, uc, c.title, []string{c.artist},
				&reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
			got, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", c.use)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Revertible || !listed(t, ctx, svc, uc, id).Revertible {
				t.Error("the decision reads not revertible")
			}
			if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); err != nil {
				t.Fatalf("revert: %v", err)
			}
			wantWaitingAgain(t, ctx, svc, uc, id)
			if staged := wantStagedAgain(t, ctx, svc, id)[0]; fileTag(t, staged, tag.Title) != c.title || fileTag(t, staged, tag.Album) != "" {
				t.Errorf("the staged file reads %q on %q, want its delivered tags", fileTag(t, staged, tag.Title), fileTag(t, staged, tag.Album))
			}
		})
	}
}

// Undoing an unofficial decision takes off the mark and nothing else: an
// album the person filed the track on since goes along in its file.
func TestUndoingAnUnofficialDecisionKeepsAnAlbumSetSince(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := managedUploadFixture(t)
	id := stagedSingle(t, ctx, svc, uc, "Nas - How Ya Livin' (Remix)", []string{"Blue Room Records"}, nil, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "unofficial", "", "", nil); err != nil {
		t.Fatal(err)
	}
	it := entryItem(t, ctx, svc, id)
	if err := svc.lib.EditFields(ctx, it.PID, map[string]string{"album": "My Bootlegs", "album_artist": "Various"},
		waxbin.EditOptions{Lock: model.LockOn, Force: true, WriteBack: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	staged := wantStagedAgain(t, ctx, svc, id)[0]
	if album, by := fileTag(t, staged, tag.Album), fileTag(t, staged, tag.AlbumArtist); album != "My Bootlegs" || by != "Various" {
		t.Errorf("album after the revert = %q by %q, want the person's", album, by)
	}
	if status := fileTag(t, staged, releaseStatusKey); status != "" {
		t.Errorf("release status after the revert = %q, want none", status)
	}
}

// revertible says, per caller, what RevertReviewEntry would do: an
// approval with its snapshot to whoever may revert it, never a pending or
// discarded entry.
func TestRevertibleFollowsTheStatusAndTheCaller(t *testing.T) {
	t.Parallel()
	f := openApprovalFixture(t, approvalSetup{})
	member := memberCtx(t, f.ctx, f.svc, "uploader")
	id, _ := f.approve(t)
	for _, c := range []struct {
		name      string
		status    string
		decidedBy string
		caller    *UserCtx
		want      bool
	}{
		{"an administrator's approval, to the administrator", reviewApplied, f.uc.ID, f.uc, true},
		{"an administrator's approval, to its uploader", reviewApplied, f.uc.ID, member, false},
		{"the uploader's own approval", reviewApplied, member.ID, member, true},
		{"an auto-apply, to its uploader", reviewAutoApplied, "", member, true},
		{"a skip, to the person who skipped", reviewSkipped, member.ID, member, true},
		{"a pending entry", reviewPending, "", member, false},
		{"a discarded entry", reviewDiscarded, "", f.uc, false},
	} {
		changeEntry(t, f.ctx, f.svc, id, func(e *wdb.ReviewEntry, _ *reviewPayload) {
			e.Status, e.DecidedBy, e.UploadedBy = c.status, c.decidedBy, member.ID
		})
		if got := listed(t, f.ctx, f.svc, c.caller, id).Revertible; got != c.want {
			t.Errorf("%s: listed revertible = %v, want %v", c.name, got, c.want)
		}
		d, err := f.svc.Ingest.GetReviewEntry(f.ctx, c.caller, id)
		if err != nil {
			t.Fatal(err)
		}
		if d.Revertible != c.want {
			t.Errorf("%s: detail revertible = %v, want %v", c.name, d.Revertible, c.want)
		}
	}
}

// A download filed under the suggested name sits under a new artist, which
// the nightly pass identifies by that name. Undone and kept as it came, the
// download is under its channel's artist again, as the library's other
// download from that channel is, and that artist has none of the new one's
// id.
func TestUndoingANamingGivesTheChannelNoneOfTheNewArtistsID(t *testing.T) {
	t.Parallel()
	const channel = "Blue Room Records"
	ctx, svc, uc := managedUploadFixture(t)
	other := stagedRecording(t, ctx, svc, uc, "session", "Blue Room Sessions", []string{channel}, nil, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, other, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	id := stagedSingle(t, ctx, svc, uc, "Nas - How Ya Livin' (Official Video)", []string{channel},
		&reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", new(true)); err != nil {
		t.Fatal(err)
	}
	it := entryItem(t, ctx, svc, id)
	nas := creditedArtist(t, ctx, svc, it.PID, "Nas")
	// The nightly pass's answer for the new artist's name.
	if _, err := svc.lib.EditEntity(ctx, model.MergeArtist, nas, map[string]string{"mbid": nasID},
		waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOff}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	owner := creditedArtist(t, ctx, svc, entryItem(t, ctx, svc, other).PID, channel)
	if got := creditedArtist(t, ctx, svc, entryItem(t, ctx, svc, id).PID, channel); got != owner {
		t.Fatalf("the reverted download credits %s, want the channel's artist %s", got, owner)
	}
	if got, row := artistID(t, ctx, svc, owner); got != "" || (row != nil && row.Locked) {
		t.Errorf("the channel's id after the revert = %q (%+v), want none, unlocked", got, row)
	}
}

// The library's only download from a channel filed under the suggested
// name renames the channel's artist to that name, and the nightly pass
// then identifies it by that name. Undone and kept as it came, the download is
// by the channel, with none of the id the new name was given.
func TestUndoingANamingOfAChannelsOnlyDownloadLeavesItNoID(t *testing.T) {
	t.Parallel()
	const channel = "Blue Room Records"
	ctx, svc, uc := managedUploadFixture(t)
	id := stagedSingle(t, ctx, svc, uc, "Nas - How Ya Livin' (Official Video)", []string{channel},
		&reviewOverride{Artist: "Nas", Title: "How Ya Livin'"}, nil)
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", new(true)); err != nil {
		t.Fatal(err)
	}
	nas := creditedArtist(t, ctx, svc, entryItem(t, ctx, svc, id).PID, "Nas")
	if _, err := svc.lib.EditEntity(ctx, model.MergeArtist, nas, map[string]string{"mbid": nasID},
		waxbin.EntityEditOptions{Source: model.SourceEnrichment, Provider: enrich.ProviderMusicBrainz, Lock: model.LockOff}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Ingest.RevertReviewEntry(ctx, uc, id); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, id, "as-is", "", "", nil); err != nil {
		t.Fatal(err)
	}
	owner := creditedArtist(t, ctx, svc, entryItem(t, ctx, svc, id).PID, channel)
	if got, row := artistID(t, ctx, svc, owner); got != "" || (row != nil && row.Locked) {
		t.Errorf("the channel's id after the revert = %q (%+v), want none, unlocked", got, row)
	}
}

// nasID is the id the nightly pass finds for the suggested artist.
const nasID = "cfbc0924-0035-4d6c-8197-f024653af823"
