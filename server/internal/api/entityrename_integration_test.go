package api

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxlabel/tag"
)

// The explicit rename is the entity-rung answer to the bulk edit these
// tests sit beside: where a bulk edit moves the members it covers and
// leaves the rest behind, this moves the whole entity and keeps the
// row. These probes pin the three outcomes upstream reports and the
// lock refusal, because the album pane's rewrite section is built
// against exactly them.
func TestRenameEntityKeepsThePid(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	page := h.items(t, "")
	if len(page.Items) != 4 {
		t.Fatalf("fixture library has %d items, want 4", len(page.Items))
	}
	if page.Items[0].AlbumPid == nil {
		t.Fatal("fixture track carries no album pid")
	}
	album := *page.Items[0].AlbumPid

	resp := h.postJSON(t, "/api/v1/entities/album/"+album+"/rename", map[string]any{
		"fields": map[string]string{"album": "Renamed In Place"},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("rename status = %d", resp.StatusCode)
	}
	out := decode[EntityRenameResult](t, resp)
	if out.Outcome != EntityRenameResultOutcomeRenamed {
		t.Fatalf("outcome = %q, want renamed", out.Outcome)
	}
	if out.EntityPid != album {
		t.Fatalf("entityPid = %s, want the album kept in place (%s)", out.EntityPid, album)
	}
	if out.Members != 4 {
		t.Fatalf("members = %d, want every member carried", out.Members)
	}
	if out.MergedInto != nil {
		t.Fatalf("mergedInto = %q on a plain rename", *out.MergedInto)
	}

	fresh := decode[AlbumDetail](t, get(t, h.ts, "/api/v1/albums/"+album, h.token))
	if fresh.Title != "Renamed In Place" {
		t.Fatalf("album title = %q, want the renamed identity", fresh.Title)
	}
	if fresh.ItemCount == nil || *fresh.ItemCount != 4 {
		t.Fatalf("album itemCount = %v, want 4", fresh.ItemCount)
	}

	// The rename locked album on every member, so a second one refuses
	// until it forces.
	resp = h.postJSON(t, "/api/v1/entities/album/"+album+"/rename", map[string]any{
		"fields": map[string]string{"album": "RENAMED IN PLACE"},
	})
	wantStatus(t, resp, 409, "rename over a locked keying field")

	// Case-only: the match key folds case, so the key does not move and
	// only the display columns do.
	resp = h.postJSON(t, "/api/v1/entities/album/"+album+"/rename", map[string]any{
		"fields": map[string]string{"album": "RENAMED IN PLACE"}, "force": true,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("case-only rename status = %d", resp.StatusCode)
	}
	cased := decode[EntityRenameResult](t, resp)
	if cased.Outcome != EntityRenameResultOutcomeRefreshed {
		t.Fatalf("case-only outcome = %q, want refreshed", cased.Outcome)
	}
	if cased.EntityPid != album {
		t.Fatalf("case-only entityPid = %s, want %s", cased.EntityPid, album)
	}
	fresh = decode[AlbumDetail](t, get(t, h.ts, "/api/v1/albums/"+album, h.token))
	if fresh.Title != "RENAMED IN PLACE" {
		t.Fatalf("album title after a case-only rename = %q", fresh.Title)
	}
}

// Names an edit changed in the catalog alone go into the files later, by a
// rename that names no field: each track's own, spelled as it holds it, and
// into the files that lack them alone.
func TestARenameWithoutFieldsWritesTheNamesOwed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tracks := h.items(t, "").Items
	album := *tracks[0].AlbumPid
	title := decode[AlbumDetail](t, get(t, h.ts, "/api/v1/albums/"+album, h.token)).Title
	edit := func(fields map[string]string, writeBack bool) {
		t.Helper()
		decodeStatus[MetadataEditResult](t, h.patchJSON(t, "/api/v1/items/"+tracks[2].Pid+"/metadata", map[string]any{
			"fields": fields, "writeBack": writeBack, "force": true,
		}), 200, "editing a track")
	}
	owed := func(want int) {
		t.Helper()
		got := decode[EntityCuration](t, get(t, h.ts, "/api/v1/entities/album/"+album+"/curation", h.token)).NamesOwed
		switch {
		case got == nil && want > 0:
			t.Errorf("no names read as owed, want %d tracks'", want)
		case got != nil && (*got != want || want == 0):
			t.Errorf("%d tracks' names read as owed, want %d", *got, want)
		}
	}
	files := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, it := range tracks {
			raw, err := os.ReadFile(h.filePath(t, it.Pid))
			if err != nil {
				t.Fatal(err)
			}
			out[it.Pid] = string(raw)
		}
		return out
	}
	// write asks for the names and says which tracks' files it changed.
	write := func(wantMembers int) (changed []string) {
		t.Helper()
		before := files()
		out := decodeStatus[EntityRenameResult](t, h.postJSON(t, "/api/v1/entities/album/"+album+"/rename", map[string]any{
			"fields": map[string]string{}, "writeBack": true,
		}), 200, "writing the names")
		if out.Outcome != EntityRenameResultOutcomeRefreshed || out.EntityPid != album || out.Members != wantMembers || out.Failures != nil {
			t.Errorf("writing the names = %+v, want %d refreshed on the same album with no failure", out, wantMembers)
		}
		for pid, raw := range files() {
			if raw != before[pid] {
				changed = append(changed, pid)
			}
			if on := h.itemMeta(t, pid).AlbumPid; on == nil || *on != album {
				t.Errorf("writing the names left %s on %q, want the album it was on", pid, deref(on))
			}
		}
		return changed
	}

	// A track an edit brought back to the album has a file that says
	// otherwise, and the others' have the name.
	edit(map[string]string{"album": "Elsewhere"}, true)
	edit(map[string]string{"album": title}, false)
	if got := h.itemMeta(t, tracks[2].Pid).AlbumPid; got == nil || *got != album {
		t.Fatalf("the edited track is on %v, want the album back (%s)", deref(got), album)
	}
	owed(1)
	decodeStatus[User](t, h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "reader", "password": testPassword,
	}), 201, "creating a member")
	member := loginAs(t, h.ts, "reader", testPassword).Token
	if got := decode[EntityCuration](t, get(t, h.ts, "/api/v1/entities/album/"+album+"/curation", member)); got.NamesOwed != nil {
		t.Errorf("a member reads %d names owed, want none said", *got.NamesOwed)
	}
	if changed := write(1); !slices.Equal(changed, []string{tracks[2].Pid}) {
		t.Errorf("writing one track's name changed the files of %v, want its own alone", changed)
	}
	if got := fileTagsOf(t, h, tracks[2].Pid)[tag.Album]; got != title {
		t.Errorf("the file's album is %q, want %q", got, title)
	}
	owed(0)

	// The whole of it renamed, to a credit two artists share.
	const renamed, credit = "Its Own Name", "Alpha feat. Beta"
	decodeStatus[EntityRenameResult](t, h.postJSON(t, "/api/v1/entities/album/"+album+"/rename", map[string]any{
		"fields": map[string]string{"album": renamed, "album_artist": credit}, "force": true,
	}), 200, "renaming in the catalog alone")
	owed(4)
	if changed := write(4); len(changed) != 4 {
		t.Errorf("writing the names changed the files of %v, want all four", changed)
	}
	for _, it := range tracks {
		if tags := fileTagsOf(t, h, it.Pid); tags[tag.Album] != renamed || tags[tag.AlbumArtist] != credit {
			t.Errorf("%s's file says %q by %q, want %q by %q", it.Title, tags[tag.Album], tags[tag.AlbumArtist], renamed, credit)
		}
	}
	owed(0)
	if changed := write(0); changed != nil {
		t.Errorf("with nothing owed the files of %v changed", changed)
	}
}

// The tracks of a release one MusicBrainz id holds together can each have a
// title of their own for it, and each file gets its own.
func TestARenameWithoutFieldsWritesEachTrackItsOwnName(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	specs := mbidTwinSpecs()
	specs[1].Tags["MUSICBRAINZ_ALBUMID"] = specs[0].Tags["MUSICBRAINZ_ALBUMID"]
	specs[1].Tags["ALBUM"] = "Twin Harbour (dark side)"
	if _, err := fixtures.Generate(filepath.Join(h.library, "twin"), specs...); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	pids := map[string]string{}
	for _, it := range h.items(t, "?limit=50").Items {
		pids[it.Title] = it.Pid
	}
	light, dark := pids["Pier Light"], pids["Pier Dark"]
	album := *h.itemMeta(t, light).AlbumPid
	const own = "Twin Harbour (Dark Side)"
	decodeStatus[MetadataEditResult](t, h.patchJSON(t, "/api/v1/items/"+dark+"/metadata", map[string]any{
		"fields": map[string]string{"album": own},
	}), 200, "editing a track in the catalog alone")

	out := decodeStatus[EntityRenameResult](t, h.postJSON(t, "/api/v1/entities/album/"+album+"/rename", map[string]any{
		"fields": map[string]string{}, "writeBack": true,
	}), 200, "writing the names")
	if out.Members != 1 || out.Failures != nil {
		t.Errorf("writing the names = %+v, want the one edited", out)
	}
	for pid, want := range map[string]string{light: "Twin Harbour", dark: own} {
		if got := fileTagsOf(t, h, pid)[tag.Album]; got != want {
			t.Errorf("a file's album is %q, want its own %q", got, want)
		}
		if on := h.itemMeta(t, pid).AlbumPid; on == nil || *on != album {
			t.Errorf("%s is on %q, want the release still", pid, deref(on))
		}
	}
}

// An artist's new name stands where the old one did in a credit they share,
// in the catalog and in the file. A name a credit reads as two artists is
// refused with both named.
func TestARenamedArtistKeepsTheRestOfASharedCredit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := fixtures.Generate(filepath.Join(h.library, "duet"), fixtures.Spec{
		Name: "duet", Codec: fixtures.CodecFLAC, Duration: 5 * time.Second,
		Tags: map[string]string{"TITLE": "Duet", "ARTIST": "Alpha feat. Beta", "ALBUMARTIST": "Alpha", "ALBUM": "Pairs"},
	}); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	duet := h.itemTitled(t, h.token, "Duet")
	rename := func(name string) *http.Response {
		return h.postJSON(t, "/api/v1/entities/artist/"+*duet.ArtistPid+"/rename", map[string]any{
			"fields": map[string]string{"name": name}, "writeBack": true,
		})
	}
	wantNames := func(artist, albumArtist string) {
		t.Helper()
		if got := h.itemMeta(t, duet.Pid).Fields["artist"]; got != artist {
			t.Errorf("the catalog says %q, want %q", got, artist)
		}
		if tags := fileTagsOf(t, h, duet.Pid); tags[tag.Artist] != artist || tags[tag.AlbumArtist] != albumArtist {
			t.Errorf("the file says %q by %q, want %q by %q", tags[tag.Artist], tags[tag.AlbumArtist], artist, albumArtist)
		}
	}
	e := decodeStatus[Error](t, rename("Gamma feat. Delta"), 400, "a name of two artists")
	if e.Code != "invalid-request" || !strings.Contains(e.Message, `"Gamma", "Delta"`) {
		t.Errorf("refusal = %+v, want invalid-request naming both artists", e)
	}
	wantNames("Alpha feat. Beta", "Alpha")
	decodeStatus[EntityRenameResult](t, rename("Gamma"), 200, "renaming the artist")
	wantNames("Gamma feat. Beta", "Gamma")
}

// A file that takes no write leaves its names owed, and says so.
func TestARenameWithoutFieldsReportsTheFilesItCannotWrite(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	album := *h.items(t, "").Items[0].AlbumPid
	rename := func(fields map[string]string, writeBack bool) EntityRenameResult {
		t.Helper()
		return decodeStatus[EntityRenameResult](t, h.postJSON(t, "/api/v1/entities/album/"+album+"/rename", map[string]any{
			"fields": fields, "writeBack": writeBack,
		}), 200, "rename")
	}
	rename(map[string]string{"album": "Not Written Yet"}, false)
	dir := filepath.Dir(h.filePath(t, h.items(t, "").Items[0].Pid))
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if out := rename(map[string]string{}, true); out.Members != 0 || out.Failures == nil || len(*out.Failures) != 4 {
		t.Errorf("writing to a folder that refuses = %+v, want no track written and four failures", out)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if out := rename(map[string]string{}, true); out.Members != 4 || out.Failures != nil {
		t.Errorf("writing once it takes them = %+v, want all four", out)
	}
}

// TestRenameEntityMergesOntoATakenName is the branch a client has to
// follow: the new name is already an album's, so the renamed row folds
// into the incumbent and the caller's pid is gone.
func TestRenameEntityMergesOntoATakenName(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	page := h.items(t, "")
	if len(page.Items) != 4 {
		t.Fatalf("fixture library has %d items, want 4", len(page.Items))
	}
	pids := make([]string, 0, 4)
	for _, it := range page.Items {
		pids = append(pids, it.Pid)
	}
	if page.Items[0].AlbumPid == nil {
		t.Fatal("fixture track carries no album pid")
	}
	album := *page.Items[0].AlbumPid

	// Fork two members onto an album of their own. Partial coverage is
	// what makes a second album exist to collide with, and the bulk
	// edit locks album on the two it moved.
	resp := h.postJSON(t, "/api/v1/items/bulk-edit", map[string]any{
		"itemPids": []string{pids[0], pids[1]}, "fields": map[string]string{"album": "Split Off Album"},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("fork bulk edit status = %d", resp.StatusCode)
	}
	forked := decode[BulkEditResult](t, resp)
	if forked.ResultingAlbumPid == nil || *forked.ResultingAlbumPid == album {
		t.Fatalf("fork did not produce a second album: %+v", forked)
	}
	split := *forked.ResultingAlbumPid

	resp = h.postJSON(t, "/api/v1/entities/album/"+split+"/rename", map[string]any{
		"fields": map[string]string{"album": "Fixture Album"}, "force": true,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("merging rename status = %d", resp.StatusCode)
	}
	out := decode[EntityRenameResult](t, resp)
	if out.Outcome != EntityRenameResultOutcomeMerged {
		t.Fatalf("outcome = %q, want merged", out.Outcome)
	}
	if out.MergedInto == nil || *out.MergedInto != album {
		t.Fatalf("mergedInto = %v, want the incumbent %s", out.MergedInto, album)
	}

	// The row the caller named is gone and every track sits on the
	// survivor.
	wantStatus(t, get(t, h.ts, "/api/v1/albums/"+split, h.token), 404, "the merged-away album")
	after := h.items(t, "")
	for _, it := range after.Items {
		if it.AlbumPid == nil || *it.AlbumPid != album {
			t.Fatalf("item %s sits on album %v, want the survivor %s", it.Pid, it.AlbumPid, album)
		}
	}
}

// TestRenameEntityRefusesWhatCannotBeRenamed pins the two doors the
// service holds itself: an entity type with no keying fields, and an
// empty body.
func TestRenameEntityRefusesWhatCannotBeRenamed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	page := h.items(t, "")
	if page.Items[0].AlbumPid == nil {
		t.Fatal("fixture track carries no album pid")
	}
	album := *page.Items[0].AlbumPid

	resp := h.postJSON(t, "/api/v1/entities/genre/"+album+"/rename", map[string]any{
		"fields": map[string]string{"album": "Nope"},
	})
	wantStatus(t, resp, 400, "renaming a genre")

	resp = h.postJSON(t, "/api/v1/entities/album/"+album+"/rename", map[string]any{
		"fields": map[string]string{},
	})
	wantStatus(t, resp, 400, "an empty rename")

	// Without a field only an album's names can go into the files: a
	// group's releases and an artist's credits each have their own.
	group := decode[AlbumDetail](t, get(t, h.ts, "/api/v1/albums/"+album, h.token)).ReleaseGroupPid
	for _, entity := range []string{"release-group/" + *group, "artist/" + *page.Items[0].ArtistPid} {
		resp = h.postJSON(t, "/api/v1/entities/"+entity+"/rename", map[string]any{
			"fields": map[string]string{}, "writeBack": true,
		})
		wantStatus(t, resp, 400, "an empty rename of "+entity)
	}

	// The vocabulary is upstream's, and a field outside the rung's
	// keying set is a refusal with a sentence rather than a silent
	// no-op.
	resp = h.postJSON(t, "/api/v1/entities/album/"+album+"/rename", map[string]any{
		"fields": map[string]string{"barcode": "0123456789012"},
	})
	wantStatus(t, resp, 400, "renaming a non-keying field")

	resp = h.postJSON(t, "/api/v1/entities/album/"+album+"/rename", map[string]any{
		"fields": map[string]string{"album": "   "},
	})
	wantStatus(t, resp, 400, "renaming to nothing")

	// A year keys no album: it follows the tracks, and the refusal says
	// where to edit it instead.
	resp = h.postJSON(t, "/api/v1/entities/album/"+album+"/rename", map[string]any{
		"fields": map[string]string{"album": "Renamed", "year": "1999"},
	})
	if resp.StatusCode != 400 {
		t.Fatalf("renaming an album's year status = %d, want 400", resp.StatusCode)
	}
	if e := decode[Error](t, resp); !strings.Contains(e.Message, "tracks") {
		t.Fatalf("renaming an album's year says %q, want it pointed at the tracks", e.Message)
	}
}

// mbidTwinSpecs are two members of one album in one folder, alike in
// every heuristic key segment, where only the first carries a release
// id. The scan therefore keys them onto two album rows: one on the id,
// one on the heuristic key. Clearing the first's id drops it onto the
// key the second already holds.
func mbidTwinSpecs() []fixtures.Spec {
	mk := func(name, title, mbid string, sec int) fixtures.Spec {
		tags := map[string]string{
			"TITLE":       title,
			"ARTIST":      "Harbor Twins",
			"ALBUMARTIST": "Harbor Twins",
			"ALBUM":       "Twin Harbour",
			"DATE":        "2004",
		}
		if mbid != "" {
			tags["MUSICBRAINZ_ALBUMID"] = mbid
		}
		return fixtures.Spec{
			Name: name, Codec: fixtures.CodecFLAC,
			Duration: time.Duration(sec) * time.Second, Tags: tags,
		}
	}
	return []fixtures.Spec{
		mk("twin-one", "Pier Light", "33333333-3333-3333-3333-333333333333", 6),
		mk("twin-two", "Pier Dark", "", 7),
	}
}

// TestEditEntityClearingAnMBIDReportsTheSurvivor pins the one entity
// edit that can leave the caller's pid gone. The editor screen follows
// mergedInto to keep talking about the release; without it the page
// sits on a 404.
func TestEditEntityClearingAnMBIDReportsTheSurvivor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := fixtures.Generate(filepath.Join(h.library, "twin"), mbidTwinSpecs()...); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)

	page := h.items(t, "?limit=100")
	var identified, twin string
	for _, it := range page.Items {
		switch it.Title {
		case "Pier Light":
			if it.AlbumPid == nil {
				t.Fatal("the identified member carries no album pid")
			}
			identified = *it.AlbumPid
		case "Pier Dark":
			if it.AlbumPid == nil {
				t.Fatal("the heuristic member carries no album pid")
			}
			twin = *it.AlbumPid
		}
	}
	if identified == "" || twin == "" {
		t.Fatalf("twin fixture did not scan: %+v", page.Items)
	}
	if identified == twin {
		t.Fatalf("both members landed on album %s; the release id did not fork them", identified)
	}

	resp := h.patchJSON(t, "/api/v1/entities/album/"+identified, map[string]any{
		"edits": map[string]string{"mbid": ""},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("mbid clear status = %d", resp.StatusCode)
	}
	out := decode[MetadataEditResult](t, resp)
	if out.MergedInto == nil || *out.MergedInto != twin {
		t.Fatalf("mergedInto = %v, want the heuristic twin %s", out.MergedInto, twin)
	}

	wantStatus(t, get(t, h.ts, "/api/v1/albums/"+identified, h.token), 404, "the merged-away album")
	survivor := decode[AlbumDetail](t, get(t, h.ts, "/api/v1/albums/"+twin, h.token))
	if survivor.ItemCount == nil || *survivor.ItemCount != 2 {
		t.Fatalf("survivor itemCount = %v, want both members", survivor.ItemCount)
	}
}

// An artist renamed onto another's name merges into it, and the release
// group of a title the survivor already has folds into the survivor's:
// the answer names it, so a client following the artist follows it too.
func TestRenameEntityNamesTheReleaseGroupAnArtistMergeFolded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := fixtures.Generate(filepath.Join(h.library, "other"), fixtures.Spec{
		Name: "other", Codec: fixtures.CodecFLAC, Duration: 5 * time.Second,
		Tags: map[string]string{"TITLE": "Other Song", "ARTIST": "Other Artist", "ALBUM": "Fixture Album"},
	}); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	var other string
	for _, it := range h.items(t, "?limit=100").Items {
		if it.Title == "Other Song" && it.ArtistPid != nil {
			other = *it.ArtistPid
		}
	}
	if other == "" {
		t.Fatal("the other artist's track did not scan")
	}

	resp := h.postJSON(t, "/api/v1/entities/artist/"+other+"/rename", map[string]any{
		"fields": map[string]string{"name": "Fixture Artist"},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("merging rename status = %d", resp.StatusCode)
	}
	out := decode[EntityRenameResult](t, resp)
	if out.Outcome != EntityRenameResultOutcomeMerged {
		t.Fatalf("outcome = %q, want merged", out.Outcome)
	}
	if out.Folded == nil || len(*out.Folded) != 1 {
		t.Fatalf("folded = %+v, want the one release group", out.Folded)
	}
	f := (*out.Folded)[0]
	if !strings.HasPrefix(f.Pid, "rg-") || !strings.HasPrefix(f.Into, "rg-") || f.Pid == f.Into {
		t.Fatalf("folded = %+v, want one release group into another", f)
	}
}
