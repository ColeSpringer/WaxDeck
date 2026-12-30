package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
)

const demoRelease = "5f0c1e7a-8a53-4c0b-9a55-6f2f3f1f7b10"

// demoTrack writes a tagged track of the album "Bob's Demos" into dir and
// answers its path. The release id in it is what makes one album of files
// in different folders. Each title has a length of its own, so no two are the
// same audio.
func demoTrack(t *testing.T, dir, title, number string, length time.Duration) string {
	t.Helper()
	paths, err := fixtures.Generate(dir, fixtures.Spec{
		Name: "demo" + number, Codec: fixtures.CodecFLAC, Duration: length,
		Tags: map[string]string{
			"TITLE": title, "ARTIST": "Bob Demo", "ALBUMARTIST": "Bob Demo",
			"ALBUM": "Bob's Demos", "TRACKNUMBER": number,
			"MUSICBRAINZ_ALBUMID": demoRelease,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths[0]
}

// demoUpload brings a track of the demo album in as token's own upload
// and answers its album.
func demoUpload(t *testing.T, h *harness, token, title, number string, length time.Duration) string {
	t.Helper()
	up := uploadFile(t, h, token, demoTrack(t, t.TempDir(), title, number, length), "music", "")
	drainMatches(t, h)
	decideAs(t, h, token, *up.ReviewEntryId, map[string]any{"action": "as-is"})
	return demoAlbum(t, h, title)
}

func demoAlbum(t *testing.T, h *harness, title string) string {
	t.Helper()
	album := deref(h.itemTitled(t, h.token, title).AlbumPid)
	if album == "" {
		t.Fatalf("%q is on no album", title)
	}
	return album
}

func albumAs(t *testing.T, h *harness, token, album string) AlbumDetail {
	t.Helper()
	return decodeStatus[AlbumDetail](t, reqAs(t, h, "GET", "/api/v1/albums/"+album, token, nil), 200, "the album's read")
}

// wantAlbumCurator holds an album's read and its edit to one answer.
func wantAlbumCurator(t *testing.T, h *harness, token, album, what string, want bool) {
	t.Helper()
	may := albumAs(t, h, token, album).MayCurate
	if want && (may == nil || !*may) {
		t.Errorf("%s: no mayCurate on the album's read, want true", what)
	} else if !want && may != nil {
		t.Errorf("%s: mayCurate = %v on the album's read, want it absent", what, *may)
	}
	edit := reqAs(t, h, "PATCH", "/api/v1/entities/album/"+album, token, map[string]any{
		"edits": map[string]string{"label": "Label " + what}, "force": true,
	})
	genres := reqAs(t, h, "PATCH", "/api/v1/albums/"+album+"/genres", token, map[string]any{
		"add": []string{"Genre " + what}, "force": true,
	})
	if want {
		wantStatus(t, edit, 200, what+": the label's edit")
		wantStatus(t, genres, 200, what+": the genres' edit")
		return
	}
	refusedAs(t, edit, 403, "forbidden", what+": the label's edit")
	refusedAs(t, genres, 403, "forbidden", what+": the genres' edit")
}

// An uploader changes the facts of an album their uploads brought in
// whole, and no more of it. Somebody else's track on it, in a library they
// cannot see too, ends that.
func TestAnUploaderEditsAnAlbumOnlyWhenEveryTrackIsTheirs(t *testing.T) {
	t.Parallel()
	h, _ := joinHarness(t)
	home := decode[Libraries](t, get(t, h.ts, "/api/v1/libraries", h.token)).Libraries[0].Pid
	hidden := t.TempDir()
	elsewhere := decodeStatus[LibraryCreated](t, h.postJSON(t, "/api/v1/libraries", map[string]any{
		"name": "elsewhere", "path": hidden,
	}), 201, "a second library")
	account := func(name, lib string) string {
		wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{
			"username": name, "password": testPassword, "uploadEnabled": true,
			"libraryAccess": map[string]any{"mode": "granted", "libraryPids": []string{lib}},
		}), 201, "create "+name)
		return loginAs(t, h.ts, name, testPassword).Token
	}
	dana, erin, away := account("dana", home), account("erin", home), account("away", elsewhere.Pid)

	album := demoUpload(t, h, dana, "Demo One", "1", 2*time.Second)
	if again := demoUpload(t, h, dana, "Demo Two", "2", 3*time.Second); again != album {
		t.Fatalf("the second demo is on %s, want %s", again, album)
	}
	wantAlbumCurator(t, h, dana, album, "the uploader of all of it", true)
	wantAlbumCurator(t, h, h.token, album, "an administrator", true)
	wantAlbumCurator(t, h, erin, album, "another uploader", false)

	path := "/api/v1/entities/album/" + album
	for field, value := range map[string]string{
		"barcode": "0724384260958", "label": "Basement", "catalog_number": "BSMT 1", "media": "CD", "country": "GB",
	} {
		res := decodeStatus[MetadataEditResult](t, reqAs(t, h, "PATCH", path, dana, map[string]any{
			"edits": map[string]string{field: value}, "writeBack": true, "force": true,
		}), 200, "the uploader's "+field)
		if res.WriteBackFailures != nil {
			t.Errorf("%s: write-back failures = %+v", field, *res.WriteBackFailures)
		}
	}
	before := albumAs(t, h, dana, album)
	if deref(before.Barcode) != "0724384260958" || deref(before.Label) != "Basement" ||
		deref(before.CatalogNumber) != "BSMT 1" || deref(before.Media) != "CD" || deref(before.Country) != "GB" {
		t.Errorf("the album after the edits = %+v, want the five values", before)
	}

	for what, edits := range map[string]map[string]string{
		"the release id": {"mbid": "0b7a4b5e-1f3c-4b52-9d0e-3c1f7a6d2e11"},
		"the sort name":  {"sort": "Aaa"},
		"a mixed edit":   {"label": "Mixed", "mbid": "0b7a4b5e-1f3c-4b52-9d0e-3c1f7a6d2e11"},
	} {
		e := refusedAs(t, reqAs(t, h, "PATCH", path, dana, map[string]any{"edits": edits}), 403, "forbidden", what)
		if !strings.Contains(e.Message, "barcode, label, catalog number, media and country") {
			t.Errorf("%s: refusal = %q, want it to say which fields are theirs", what, e.Message)
		}
	}
	after := albumAs(t, h, dana, album)
	if deref(after.Label) != "Basement" || deref(after.Mbid) != demoRelease || deref(after.SortKey) != deref(before.SortKey) {
		t.Errorf("the album after the refusals = %+v, want it as it was", after)
	}
	wantStatus(t, reqAs(t, h, "POST", path+"/rename", dana, map[string]any{
		"fields": map[string]string{"album": "Renamed"},
	}), 403, "the uploader's rename")
	group := deref(before.ReleaseGroupPid)
	wantStatus(t, reqAs(t, h, "PATCH", "/api/v1/entities/release-group/"+group, dana, map[string]any{
		"edits": map[string]string{"type": "ep"},
	}), 403, "the uploader's edit of the group")

	// Out of sight it is not there, whatever the edit names.
	gone := refusedAs(t, reqAs(t, h, "GET", "/api/v1/albums/"+album, away, nil), 404, "not-found", "the read out of reach")
	for _, field := range []string{"label", "sort"} {
		e := refusedAs(t, reqAs(t, h, "PATCH", path, away, map[string]any{"edits": map[string]string{field: "x"}}),
			404, "not-found", field+" out of reach")
		if e.Message != gone.Message {
			t.Errorf("%s out of reach = %q, want the read's %q", field, e.Message, gone.Message)
		}
	}

	demoTrack(t, hidden, "Demo Three", "3", 4*time.Second)
	h.rescanAndWait(t)
	if joined := demoAlbum(t, h, "Demo Three"); joined != album {
		t.Fatalf("the third demo is on %s, want %s", joined, album)
	}
	wantStatus(t, reqAs(t, h, "GET", "/api/v1/items/"+h.itemTitled(t, h.token, "Demo Three").Pid, dana, nil), 404,
		"the third demo, read by the uploader")
	wantAlbumCurator(t, h, dana, album, "a track they cannot see on it", false)
	wantAlbumCurator(t, h, h.token, album, "an administrator still", true)
}

// Somebody else's track in the trash is off the album, and one whose file
// is missing is still on it.
func TestATrashedTrackLeavesAnAlbumItsUploaders(t *testing.T) {
	t.Parallel()
	h, bob := joinHarness(t)
	album := demoUpload(t, h, bob, "Demo One", "1", 2*time.Second)
	theirs := demoTrack(t, h.library, "Demo Two", "2", 3*time.Second)
	h.rescanAndWait(t)
	if joined := demoAlbum(t, h, "Demo Two"); joined != album {
		t.Fatalf("the second demo is on %s, want %s", joined, album)
	}
	wantAlbumCurator(t, h, bob, album, "somebody else's track on it", false)

	wantStatus(t, h.postJSON(t, "/api/v1/library/items/delete", map[string]any{
		"pids": []string{h.itemTitled(t, h.token, "Demo Two").Pid}, "mode": "trash",
	}), 200, "trash it")
	if _, err := os.Stat(theirs); !os.IsNotExist(err) {
		t.Fatalf("the trashed track's file: %v, want it gone from the library", err)
	}
	wantAlbumCurator(t, h, bob, album, "that track in the trash", true)

	demoTrack(t, h.library, "Demo Three", "3", 4*time.Second)
	h.rescanAndWait(t)
	if err := os.Remove(filepath.Join(h.library, "demo3.flac")); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	if joined := demoAlbum(t, h, "Demo Three"); joined != album {
		t.Fatalf("the missing demo is on %s, want %s", joined, album)
	}
	wantAlbumCurator(t, h, bob, album, "a missing track of somebody else's", false)
}

// An album's read says what kind of release its group is, and nothing for
// a group whose type was cleared or is the one a scan files every group
// under.
func TestAnAlbumNamesItsGroupsType(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	album := deref(h.items(t, "").Items[0].AlbumPid)
	group := deref(albumAs(t, h, h.token, album).ReleaseGroupPid)
	if got := albumAs(t, h, h.token, album).ReleaseType; got != nil {
		t.Errorf("releaseType = %q for a group nobody typed, want it absent", *got)
	}
	for _, want := range []string{"ep", "album", ""} {
		wantStatus(t, h.patchJSON(t, "/api/v1/entities/release-group/"+group, map[string]any{
			"edits": map[string]string{"type": want}, "force": true,
		}), 200, "type the group")
		if got := albumAs(t, h, h.token, album).ReleaseType; deref(got) != want || got != nil && want == "" {
			t.Errorf("releaseType = %q, want %q, absent for none", deref(got), want)
		}
	}
}
