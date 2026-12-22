package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxdeck/server/internal/match"
)

// A downloaded or uploaded file whose audio was an item deleted from the
// library brings that item back. Where the person deciding may edit it,
// it is the entry's own item again and the decision writes it; where they
// may not, it joins it and keeps its details.

// revivedWarning is how a decision names a file that brought back an
// item it leaves as it was.
const revivedWarning = "brought back an item whose file was gone, which this decision leaves as it was"

// revivedFields are the fields a returning item is compared on.
var revivedFields = []string{"title", "artist", "album", "album_artist", "year", "track_no"}

// stillmaticRelease is the release the official video's song is on.
func stillmaticRelease() *match.Release {
	return &match.Release{
		MBID: "rel-stillmatic", ReleaseGroupMBID: "rg-stillmatic",
		Title: "Stillmatic", Artist: "Nas", Year: 2001, Media: 1,
		Tracks: []match.ReleaseTrack{
			{RecordingMBID: "00000000-0000-4000-8000-0000000000b1", Title: "Ether", Position: 1, DurationSec: 4},
			{RecordingMBID: "00000000-0000-4000-8000-0000000000b2", Title: "How Ya Livin'", Position: 2, DurationSec: 3},
		},
	}
}

// livinURL is the official video a person downloads, files under its
// suggested name, deletes and downloads again.
const livinURL = "https://tube.example/watch?v=livin"

// fileLivin downloads the official video and keeps it as is under its
// suggested name, Nas and How Ya Livin', which locks both. It answers the
// entry, the item and what it reads.
func fileLivin(t *testing.T, h *harness, src *fakeAcquireSource) (string, string, ItemMetadata) {
	t.Helper()
	first := acquireVideo(t, h, src, "livin", "Blue Room Records - Topic", "Nas - How Ya Livin' (Official Video)", nil)
	decideAs(t, h, h.token, first.Id, map[string]any{"action": "as-is", "useSuggested": true})
	pid := h.itemTitled(t, h.token, "How Ya Livin'").Pid
	md := h.itemMeta(t, pid)
	if md.Fields["artist"] != "Nas" || !slices.Contains(md.LockedFields, "title") || !slices.Contains(md.LockedFields, "artist") {
		t.Fatalf("filed download = %q by %q locked %v, want the suggested name locked", md.Fields["title"], md.Fields["artist"], md.LockedFields)
	}
	return first.Id, pid, md
}

// deleteItem deletes an item's files as an administrator, to the trash
// or for good.
func deleteItem(t *testing.T, h *harness, pid, mode string) {
	t.Helper()
	wantStatus(t, h.postJSON(t, "/api/v1/library/items/delete", map[string]any{"pids": []string{pid}, "mode": mode}),
		200, "delete "+mode)
}

// wantNoJoin checks a decision said nothing of joining what the library
// held.
func wantNoJoin(t *testing.T, res ReviewDecideResult) {
	t.Helper()
	if res.Warnings == nil {
		return
	}
	for _, w := range *res.Warnings {
		if strings.Contains(w, "already in the library") || strings.Contains(w, "brought back") {
			t.Errorf("decision warning %q, want the file to land as the entry's own", w)
		}
	}
}

// wantOwnTrack checks a decided entry's one track landed as its own item,
// pid.
func wantOwnTrack(t *testing.T, h *harness, entryID, pid string) {
	t.Helper()
	tracks := getReview(t, h, entryID).Tracks
	if len(tracks) != 1 || tracks[0].Joined != nil || deref(tracks[0].Pid) != pid {
		t.Errorf("decided tracks = %+v, want %s as the entry's own", tracks, pid)
	}
}

// wantAsReturned checks an item reads, and locks, the fields it returned
// with.
func wantAsReturned(t *testing.T, h *harness, pid string, returned ItemMetadata) {
	t.Helper()
	md := h.itemMeta(t, pid)
	for _, f := range revivedFields {
		if md.Fields[f] != returned.Fields[f] {
			t.Errorf("%s after the revert = %q, want %q as the item returned", f, md.Fields[f], returned.Fields[f])
		}
		if locked, was := slices.Contains(md.LockedFields, f), slices.Contains(returned.LockedFields, f); locked != was {
			t.Errorf("%s locked after the revert = %v, want %v as the item returned", f, locked, was)
		}
	}
}

// releaseStatus is an item's RELEASESTATUS tag, "" when it has none.
func releaseStatus(md ItemMetadata) string {
	for _, c := range md.CustomTags {
		if c.Key == "RELEASESTATUS" && len(c.Values) > 0 {
			return c.Values[0]
		}
	}
	return ""
}

// A download filed, deleted and downloaded again to file it right lands
// as the entry's own item again: the approval writes the release over
// the locks its first filing left, the item keeps its pid, and a revert
// brings it back as it returned, locks included. The trash and a
// permanent delete alike.
func TestADeletedDownloadFetchedAgainTakesTheApproval(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"permanent", "trash"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			h, src := acceptBestHarness(t, stillmaticRelease())
			_, pid, returned := fileLivin(t, h, src)
			deleteItem(t, h, pid, mode)

			again := acquireOneAs(t, h, h.token, map[string]any{"url": livinURL, "mediaType": "music"})
			res := decideAs(t, h, h.token, again, map[string]any{"action": "approve", "candidateMbid": "rel-stillmatic"})
			wantNoJoin(t, res)
			if got := h.itemTitled(t, h.token, "How Ya Livin'").Pid; got != pid {
				t.Fatalf("the file landed on %s, want the item it brought back, %s", got, pid)
			}
			if md := h.itemMeta(t, pid); md.Fields["album"] != "Stillmatic" || md.Fields["year"] != "2001" || md.Fields["track_no"] != "2" {
				t.Errorf("after the approval album %q year %q track %q, want the release's", md.Fields["album"], md.Fields["year"], md.Fields["track_no"])
			}
			wantOwnTrack(t, h, again, pid)

			wantStatus(t, h.postJSON(t, "/api/v1/review/queue/"+again+"/revert", nil), 200, "revert")
			wantAsReturned(t, h, pid, returned)
		})
	}
}

// The same with the unofficial release, where the second download is
// searched for by the title the person types: the entry files the item
// under that name, over the title the first filing locked, records the
// name it filed, and marks it; a revert puts the title back, locked as it
// returned, and takes the mark off.
func TestADeletedDownloadFetchedAgainFilesItUnofficial(t *testing.T) {
	t.Parallel()
	h, src := acceptBestHarness(t, stillmaticRelease())
	_, pid, returned := fileLivin(t, h, src)
	deleteItem(t, h, pid, "permanent")

	again := acquireOneAs(t, h, h.token, map[string]any{"url": livinURL, "mediaType": "music"})
	wantStatus(t, postJSONAs(t, h, h.token, "/api/v1/review/queue/"+again+"/identify",
		map[string]any{"artist": "Nas", "title": "How Ya Livin' (Clean)"}), 200, "re-identify")
	drainMatches(t, h)
	res := decideAs(t, h, h.token, again, map[string]any{"action": "unofficial"})
	wantNoJoin(t, res)
	if res.Entry.Status != "unofficial" || !derefBool(res.Entry.Revertible) {
		t.Errorf("decided entry = %s (revertible %v), want unofficial and revertible", res.Entry.Status, derefBool(res.Entry.Revertible))
	}
	if n := getReview(t, h, again).FiledName; n == nil || deref(n.Artist) != "Nas" || deref(n.Title) != "How Ya Livin' (Clean)" {
		t.Errorf("filed name = %+v, want Nas and How Ya Livin' (Clean)", n)
	}
	md := h.itemMeta(t, pid)
	if md.Fields["title"] != "How Ya Livin' (Clean)" || releaseStatus(md) != "unofficial" {
		t.Errorf("item reads %q marked %q, want the typed title marked unofficial", md.Fields["title"], releaseStatus(md))
	}
	wantOwnTrack(t, h, again, pid)

	wantStatus(t, h.postJSON(t, "/api/v1/review/queue/"+again+"/revert", nil), 200, "revert")
	wantAsReturned(t, h, pid, returned)
	if s := releaseStatus(h.itemMeta(t, pid)); s != "" {
		t.Errorf("release status after the revert = %q, want none", s)
	}
}

// An upload that brings back another account's item, deleted since,
// joins it: the uploader's approval leaves it as it was, the warning says
// the file brought it back, and the uploader gains no right over it.
func TestAnUploadBringingBackAnotherAccountsItemJoinsIt(t *testing.T) {
	t.Parallel()
	h, bob := joinHarness(t, obviousRelease()...)
	path := quietTrack(t, "Quiet Wire")
	first := uploadFile(t, h, h.token, path, "music", "")
	decideAs(t, h, h.token, *first.ReviewEntryId, map[string]any{"action": "as-is"})
	pid := h.itemTitled(t, h.token, "Quiet Wire").Pid
	returned := h.itemMeta(t, pid)
	deleteItem(t, h, pid, "permanent")

	again := uploadFile(t, h, bob, path, "music", "")
	drainMatches(t, h)
	res := decideAs(t, h, bob, *again.ReviewEntryId, map[string]any{"action": "approve", "candidateMbid": "rel-obvious"})
	warnings := []string{}
	if res.Warnings != nil {
		warnings = *res.Warnings
	}
	if !slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, revivedWarning) }) {
		t.Errorf("decide warnings = %q, want the file named as bringing back an item left as it was", warnings)
	}
	if slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, "already in the library") }) {
		t.Errorf("decide warnings = %q, want none saying the file was already in the library", warnings)
	}
	md := h.itemMeta(t, pid)
	if md.Fields["album"] != returned.Fields["album"] || md.Fields["title"] != "Quiet Wire" || len(md.LockedFields) > 0 {
		t.Errorf("item after the approval = %q / %q locked %v, want it as it returned", md.Fields["title"], md.Fields["album"], md.LockedFields)
	}
	if mayCurateAs(t, h, bob, pid) {
		t.Error("the uploader may edit the item their upload brought back")
	}
	if tr := reviewAs(t, h, bob, *again.ReviewEntryId).Tracks; len(tr) != 1 || tr[0].Joined == nil || !*tr[0].Joined {
		t.Errorf("decided tracks = %+v, want the file marked joined", tr)
	}
}

// A decision nobody makes decides as the account whose download it is: a
// download kept as it arrived, or taking its best match, by someone who
// may not edit the item it brings back joins it, and its notice says the
// file brought it back. One taking its best match by the administrator
// takes the item back and writes the match.
func TestAnAcceptBestDownloadTakesBackOnlyAnItemItsUploaderMayEdit(t *testing.T) {
	t.Parallel()
	h, src := acceptBestHarness(t, obviousRelease()...)
	wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "bob", "password": testPassword, "uploadEnabled": true,
	}), 201, "an uploader")
	bob := loginAs(t, h.ts, "bob", testPassword).Token
	const url = "https://tube.example/watch?v=quiet"
	if e := acquireVideo(t, h, src, "quiet", "Hold Steady State", "Quiet Wire", map[string]any{"identify": false}); e.Status != "as-is" {
		t.Fatalf("declined download = %s, want as-is", e.Status)
	}
	pid := h.itemTitled(t, h.token, "Quiet Wire").Pid
	single := h.itemMeta(t, pid).Fields["album"]
	if single != "Quiet Wire - Single" {
		t.Fatalf("declined download's album = %q, want the single's", single)
	}
	ask := map[string]any{"url": url, "mediaType": "music", "acceptBestMatch": true}

	deleteItem(t, h, pid, "permanent")
	kept := acquireOneAs(t, h, bob, map[string]any{"url": url, "mediaType": "music", "identify": false})
	if e := reviewAs(t, h, bob, kept); e.Status != "as-is" || len(e.Tracks) != 1 || e.Tracks[0].Joined == nil || !*e.Tracks[0].Joined {
		t.Errorf("the uploader's declined download = %s tracks %+v, want it imported with the file joined", e.Status, e.Tracks)
	}
	notice := ""
	for _, n := range decode[NotificationPage](t, reqAs(t, h, "GET", "/api/v1/users/me/notifications?limit=100", bob, nil)).Notifications {
		if n.Event == "import-completed" {
			notice = n.Body
		}
	}
	if !strings.Contains(notice, "brought back an item whose file was gone, which keeps its details") || strings.Contains(notice, "already in the library") {
		t.Errorf("import notice = %q, want the file said to bring back an item that keeps its details", notice)
	}

	deleteItem(t, h, pid, "permanent")
	bobs := acquireOneAs(t, h, bob, ask)
	if e := reviewAs(t, h, bob, bobs); e.Status != "auto-applied" || len(e.Tracks) != 1 || e.Tracks[0].Joined == nil || !*e.Tracks[0].Joined {
		t.Errorf("the uploader's download = %s tracks %+v, want it applied with the file joined", e.Status, e.Tracks)
	}
	if got := h.itemMeta(t, pid).Fields["album"]; got != single {
		t.Errorf("album after the uploader's apply = %q, want %q as the item returned", got, single)
	}
	if mayCurateAs(t, h, bob, pid) {
		t.Error("the uploader may edit the item their download brought back")
	}

	deleteItem(t, h, pid, "permanent")
	mine := acquireOneAs(t, h, h.token, ask)
	if e := getReview(t, h, mine); e.Status != "auto-applied" {
		t.Fatalf("the administrator's download = %s, want auto-applied", e.Status)
	}
	wantOwnTrack(t, h, mine, pid)
	if got := h.itemMeta(t, pid).Fields["album"]; got != "Quiet Wire" {
		t.Errorf("album after the administrator's apply = %q, want the release's", got)
	}
}

// decidedRows reads the decided entries as the administrator lists them,
// by id.
func decidedRows(t *testing.T, h *harness) map[string]ReviewEntry {
	t.Helper()
	page := decodeStatus[ReviewEntryPage](t, reqAs(t, h, "GET", "/api/v1/review/queue?status=decided", h.token, nil), 200, "decided queue")
	rows := map[string]ReviewEntry{}
	for _, e := range page.Entries {
		rows[e.Id] = e
	}
	return rows
}

// reviewEvents counts the review events the administrator's stream holds
// for an entry, which tell an open queue to read it again.
func reviewEvents(t *testing.T, h *harness, entryID string) int {
	t.Helper()
	ctx := context.Background()
	admins, err := h.store.EnabledAdminIDs(ctx)
	if err != nil || len(admins) == 0 {
		t.Fatalf("listing admins: %v", err)
	}
	events, _, err := h.store.EventsSince(ctx, admins[0], 0, 1000)
	if err != nil {
		t.Fatalf("reading user events: %v", err)
	}
	n := 0
	for _, e := range events {
		if e.Kind == "review" && e.ItemPID == entryID {
			n++
		}
	}
	return n
}

// An item a later entry took back is that entry's alone. A download filed
// under its suggested name, deleted, downloaded again and approved leaves
// the first entry nothing to revert: an open queue is told, listed or
// opened it no longer offers to, a revert of it is refused and leaves the
// approval standing, and the approval still reverts to what the item read
// as it came back, which gives the first entry nothing back.
func TestAnOlderEntryLetsGoOfAnItemALaterOneTookBack(t *testing.T) {
	t.Parallel()
	h, src := acceptBestHarness(t, stillmaticRelease())
	filed, pid, returned := fileLivin(t, h, src)
	if !derefBool(getReview(t, h, filed).Revertible) {
		t.Fatal("the filed download does not revert before anything took its item back")
	}
	deleteItem(t, h, pid, "trash")
	again := acquireOneAs(t, h, h.token, map[string]any{"url": livinURL, "mediaType": "music"})
	told := reviewEvents(t, h, filed)
	wantNoJoin(t, decideAs(t, h, h.token, again, map[string]any{"action": "approve", "candidateMbid": "rel-stillmatic"}))
	approved := h.itemMeta(t, pid)
	if approved.Fields["album"] != "Stillmatic" {
		t.Fatalf("album after the approval = %q, want Stillmatic", approved.Fields["album"])
	}
	if reviewEvents(t, h, filed) == told {
		t.Error("no review event told an open queue the filed download changed")
	}

	rows := decidedRows(t, h)
	if listed, opened := derefBool(rows[filed].Revertible), derefBool(getReview(t, h, filed).Revertible); listed || opened {
		t.Errorf("the filed download reverts (listed %v, opened %v), want neither once a later entry took its item back", listed, opened)
	}
	if !derefBool(rows[again].Revertible) {
		t.Error("the approval does not revert, listed")
	}
	resp := h.postJSON(t, "/api/v1/review/queue/"+filed+"/revert", nil)
	if resp.StatusCode != 409 {
		t.Errorf("reverting the filed download status = %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()
	md := h.itemMeta(t, pid)
	for _, f := range revivedFields {
		if md.Fields[f] != approved.Fields[f] {
			t.Errorf("%s after reverting the filed download = %q, want %q as approved", f, md.Fields[f], approved.Fields[f])
		}
	}
	if e := getReview(t, h, again); e.Status != "applied" || !derefBool(e.Revertible) {
		t.Errorf("the approval = %s (revertible %v), want applied and revertible", e.Status, derefBool(e.Revertible))
	}

	wantStatus(t, h.postJSON(t, "/api/v1/review/queue/"+again+"/revert", nil), 200, "revert the approval")
	wantAsReturned(t, h, pid, returned)
	if derefBool(getReview(t, h, filed).Revertible) {
		t.Error("the filed download reverts again once the approval is reverted")
	}
}

// Where the later download only joins the item, an uploader's who may not
// edit it, the item stays the first entry's: it still reverts, listed and
// opened, and its revert puts back the name the download landed with.
func TestAnOlderEntryKeepsAnItemALaterOneOnlyJoined(t *testing.T) {
	t.Parallel()
	h, src := acceptBestHarness(t, stillmaticRelease())
	wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "bob", "password": testPassword, "uploadEnabled": true,
	}), 201, "an uploader")
	bob := loginAs(t, h.ts, "bob", testPassword).Token
	filed, pid, returned := fileLivin(t, h, src)
	deleteItem(t, h, pid, "trash")
	theirs := acquireOneAs(t, h, bob, map[string]any{"url": livinURL, "mediaType": "music"})
	res := decideAs(t, h, bob, theirs, map[string]any{"action": "approve", "candidateMbid": "rel-stillmatic"})
	if res.Warnings == nil || !slices.ContainsFunc(*res.Warnings, func(w string) bool { return strings.Contains(w, revivedWarning) }) {
		t.Fatalf("the uploader's approval warnings = %v, want the file to join the item it brought back", res.Warnings)
	}
	if md := h.itemMeta(t, pid); md.Fields["title"] != returned.Fields["title"] || md.Fields["album"] != returned.Fields["album"] {
		t.Fatalf("item after the uploader's approval = %q on %q, want it as it returned", md.Fields["title"], md.Fields["album"])
	}

	if listed, opened := derefBool(decidedRows(t, h)[filed].Revertible), derefBool(getReview(t, h, filed).Revertible); !listed || !opened {
		t.Errorf("the filed download reverts listed %v, opened %v, want both after a download that only joined its item", listed, opened)
	}
	wantStatus(t, h.postJSON(t, "/api/v1/review/queue/"+filed+"/revert", nil), 200, "revert the filed download")
	// As the download landed: the video's title without its suffix, by
	// its channel.
	if md := h.itemMeta(t, pid); md.Fields["title"] != "Nas - How Ya Livin'" || md.Fields["artist"] != "Blue Room Records" || len(md.LockedFields) > 0 {
		t.Errorf("after the revert %q by %q locked %v, want the name the download landed with, unlocked", md.Fields["title"], md.Fields["artist"], md.LockedFields)
	}
}

// An as-is decision, or a download that declined identification, writes
// nothing over the item it brings back: the item keeps the name the
// earlier decision filed it under, locked, and that decision still
// reverts, putting back the name the download landed with. The declined
// download's notice says the file brought the item back.
func TestAnItemBroughtBackAsItCameStaysTheEarlierEntrys(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		declined bool
	}{{"kept as is", false}, {"declined", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, src := acceptBestHarness(t, stillmaticRelease())
			filed, pid, returned := fileLivin(t, h, src)
			deleteItem(t, h, pid, "trash")
			ask := map[string]any{"url": livinURL, "mediaType": "music"}
			if tc.declined {
				ask["identify"] = false
			}
			again := acquireOneAs(t, h, h.token, ask)
			if !tc.declined {
				wantNoJoin(t, decideAs(t, h, h.token, again, map[string]any{"action": "as-is"}))
			}
			if e := getReview(t, h, again); e.Status != "as-is" || derefBool(e.Revertible) {
				t.Fatalf("the second download = %s (revertible %v), want as-is with nothing to revert", e.Status, derefBool(e.Revertible))
			}
			wantOwnTrack(t, h, again, pid)
			md := h.itemMeta(t, pid)
			for _, f := range revivedFields {
				if md.Fields[f] != returned.Fields[f] {
					t.Errorf("%s after the second download = %q, want %q as the earlier decision filed it", f, md.Fields[f], returned.Fields[f])
				}
			}
			if !slices.Contains(md.LockedFields, "title") || !slices.Contains(md.LockedFields, "artist") {
				t.Errorf("locked after the second download = %v, want the filed title and artist", md.LockedFields)
			}
			if tc.declined {
				notice := ""
				for _, n := range decode[NotificationPage](t, get(t, h.ts, "/api/v1/users/me/notifications?limit=100", h.token)).Notifications {
					if n.Event == "import-completed" {
						notice = n.Body
					}
				}
				if !strings.Contains(notice, "brought back an item whose file was gone, which keeps its details") || strings.Contains(notice, "tags it arrived with") {
					t.Errorf("import notice = %q, want the file said to bring back an item that keeps its details", notice)
				}
			}

			if listed, opened := derefBool(decidedRows(t, h)[filed].Revertible), derefBool(getReview(t, h, filed).Revertible); !listed || !opened {
				t.Errorf("the filed download reverts listed %v, opened %v, want both: the second download wrote nothing over its item", listed, opened)
			}
			wantStatus(t, h.postJSON(t, "/api/v1/review/queue/"+filed+"/revert", nil), 200, "revert the filed download")
			// As the download landed: the video's title without its
			// suffix, by its channel.
			if md := h.itemMeta(t, pid); md.Fields["title"] != "Nas - How Ya Livin'" || md.Fields["artist"] != "Blue Room Records" || len(md.LockedFields) > 0 {
				t.Errorf("after the revert %q by %q locked %v, want the name the download landed with, unlocked", md.Fields["title"], md.Fields["artist"], md.LockedFields)
			}
		})
	}
}

// A later decision that files the item it brought back under a name of
// its own, the suggested one or as an unofficial release, writes the
// item and so takes it from the earlier entry, as an approval does.
func TestAnOlderEntryLetsGoOfAnItemALaterNameFiles(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"as-is", "unofficial"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			h, src := acceptBestHarness(t, stillmaticRelease())
			filed, pid, _ := fileLivin(t, h, src)
			deleteItem(t, h, pid, "trash")
			again := acquireOneAs(t, h, h.token, map[string]any{"url": livinURL, "mediaType": "music"})
			wantStatus(t, postJSONAs(t, h, h.token, "/api/v1/review/queue/"+again+"/identify",
				map[string]any{"artist": "Nas", "title": "How Ya Livin' (Clean)"}), 200, "re-identify")
			drainMatches(t, h)
			decision := map[string]any{"action": action}
			if action == "as-is" {
				decision["useSuggested"] = true
			}
			wantNoJoin(t, decideAs(t, h, h.token, again, decision))
			if got := h.itemMeta(t, pid).Fields["title"]; got != "How Ya Livin' (Clean)" {
				t.Fatalf("title after the second decision = %q, want the name it filed", got)
			}
			if listed, opened := derefBool(decidedRows(t, h)[filed].Revertible), derefBool(getReview(t, h, filed).Revertible); listed || opened {
				t.Errorf("the filed download reverts (listed %v, opened %v), want neither once a later name took its item", listed, opened)
			}
			resp := h.postJSON(t, "/api/v1/review/queue/"+filed+"/revert", nil)
			if resp.StatusCode != 409 {
				t.Errorf("reverting the filed download status = %d, want 409", resp.StatusCode)
			}
			resp.Body.Close()
			if got := h.itemMeta(t, pid).Fields["title"]; got != "How Ya Livin' (Clean)" {
				t.Errorf("title after reverting the filed download = %q, want the later name to stand", got)
			}
		})
	}
}
