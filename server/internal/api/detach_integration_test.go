package api

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	waxlabel "github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// detachSpecs are three members of one release pinned by a MusicBrainz
// release id. Three, because detaching an album's last member is
// refused: two must stay behind for the third to leave.
func detachSpecs() []fixtures.Spec {
	mk := func(name, title string, sec int) fixtures.Spec {
		return fixtures.Spec{
			Name: name, Codec: fixtures.CodecFLAC,
			Duration: time.Duration(sec) * time.Second,
			Tags: map[string]string{
				"TITLE": title, "ARTIST": "Pinned Trio", "ALBUMARTIST": "Pinned Trio",
				"ALBUM": "Pinned Release", "DATE": "2011",
				"MUSICBRAINZ_ALBUMID": "55555555-5555-5555-5555-555555555555",
			},
		}
	}
	return []fixtures.Spec{
		mk("pin-one", "Pin One", 5),
		mk("pin-two", "Pin Two", 6),
		mk("pin-three", "Pin Three", 7),
	}
}

// TestDetachItemLeavesThePinnedRelease covers the per-member escape
// hatch: a track a release id put on the wrong album leaves it for the
// heuristic album its own tags imply, and the album it left keeps the
// rest.
func TestDetachItemLeavesThePinnedRelease(t *testing.T) {
	t.Parallel()
	pinned := t.TempDir()
	if _, err := fixtures.Generate(pinned, detachSpecs()...); err != nil {
		t.Fatalf("generating the pinned fixtures: %v", err)
	}
	h := newHarness(t, service.Root{Name: "pinned", Path: pinned})

	var pid, album string
	for _, it := range h.items(t, "?limit=100").Items {
		if it.Title == "Pin One" && it.AlbumPid != nil {
			pid, album = it.Pid, *it.AlbumPid
		}
	}
	if pid == "" {
		t.Fatal("the pinned fixture did not scan")
	}

	resp := h.postJSON(t, "/api/v1/items/"+pid+"/detach", map[string]any{})
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("detach status = %d: %s", resp.StatusCode, body)
	}
	out := decode[DetachResult](t, resp)
	if out.ItemPid != pid {
		t.Fatalf("itemPid = %s, want %s", out.ItemPid, pid)
	}
	if out.OldAlbumPid == nil || *out.OldAlbumPid != album {
		t.Fatalf("oldAlbumPid = %v, want the release it left (%s)", out.OldAlbumPid, album)
	}
	if out.NewAlbumPid == nil || *out.NewAlbumPid == album {
		t.Fatalf("newAlbumPid = %v, want an album of its own", out.NewAlbumPid)
	}

	// The catalog agrees, and the two it left behind stayed put. Only
	// the pinned release is looked at: the harness also carries the
	// demo library, whose album is nobody's business here.
	for _, it := range h.items(t, "?limit=100").Items {
		if it.AlbumPid == nil || !strings.HasPrefix(it.Title, "Pin ") {
			continue
		}
		want := album
		if it.Pid == pid {
			want = *out.NewAlbumPid
		}
		if *it.AlbumPid != want {
			t.Fatalf("%s sits on album %s, want %s", it.Title, *it.AlbumPid, want)
		}
	}
}

// TestDetachItemRefusals pins the three cases upstream turns away, each
// with a sentence the client shows as typed.
func TestDetachItemRefusals(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	// The demo library's album carries no MusicBrainz id, so there is
	// no pin to leave.
	loose := h.items(t, "").Items[0].Pid
	wantStatus(t, h.postJSON(t, "/api/v1/items/"+loose+"/detach", map[string]any{}),
		400, "detaching from an unpinned album")

	single := t.TempDir()
	if _, err := fixtures.Generate(single, fixtures.Spec{
		Name: "solo", Codec: fixtures.CodecFLAC, Duration: 8 * time.Second,
		Tags: map[string]string{
			"TITLE": "Solo Pin", "ARTIST": "Lone Pin", "ALBUM": "Lone Release",
			"MUSICBRAINZ_ALBUMID": "66666666-6666-6666-6666-666666666666",
		},
	}); err != nil {
		t.Fatalf("generating the single fixture: %v", err)
	}
	h2 := newHarness(t, service.Root{Name: "single", Path: single})
	var solo string
	for _, it := range h2.items(t, "?limit=100").Items {
		if it.Title == "Solo Pin" {
			solo = it.Pid
		}
	}
	if solo == "" {
		t.Fatal("the single fixture did not scan")
	}
	// An album's last member has nothing to detach onto; the refusal
	// names the whole-entity clear instead.
	wantStatus(t, h2.postJSON(t, "/api/v1/items/"+solo+"/detach", map[string]any{}),
		400, "detaching an album's last member")

	wantStatus(t, h.postJSON(t, "/api/v1/items/tr-01JZX5N8QW3F4V9T2B7KD3M9R6/detach", map[string]any{}),
		404, "detaching an unknown item")
}

// pinnedHarness serves the three pinned members and answers the album
// they share, the pid of "Pin One" and the path of its file.
func pinnedHarness(t *testing.T) (*harness, string, string, string) {
	t.Helper()
	pinned := t.TempDir()
	paths, err := fixtures.Generate(pinned, detachSpecs()...)
	if err != nil {
		t.Fatalf("generating the pinned fixtures: %v", err)
	}
	h := newHarness(t, service.Root{Name: "pinned", Path: pinned})
	for _, it := range h.items(t, "?limit=100").Items {
		if it.Title == "Pin One" && it.AlbumPid != nil {
			return h, *it.AlbumPid, it.Pid, paths[0]
		}
	}
	t.Fatal("the pinned fixture did not scan")
	return nil, "", "", ""
}

// releaseIDOf reads the release id a file names, "" for none.
func releaseIDOf(t *testing.T, path string) string {
	t.Helper()
	doc, err := waxlabel.ParseFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := doc.Get(tag.MBReleaseID); ok && len(v) > 0 {
		return v[0]
	}
	return ""
}

// An album's release id cleared in the catalog alone, the album form's
// default, answers how many member files still name it.
func TestEditEntityAnswersTheStripsAClearOwes(t *testing.T) {
	t.Parallel()
	h, album, _, path := pinnedHarness(t)
	resp := h.patchJSON(t, "/api/v1/entities/album/"+album, map[string]any{"edits": map[string]string{"mbid": ""}})
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("clear status = %d: %s", resp.StatusCode, body)
	}
	out := decode[MetadataEditResult](t, resp)
	if out.StripsOwed == nil || *out.StripsOwed != 3 {
		t.Fatalf("stripsOwed = %v, want the three member files", out.StripsOwed)
	}
	if releaseIDOf(t, path) == "" {
		t.Fatal("a catalog-only clear wrote the file")
	}
	resp = h.patchJSON(t, "/api/v1/entities/album/"+album, map[string]any{
		"edits": map[string]string{"mbid": ""}, "writeBack": true, "force": true,
	})
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("repeated clear status = %d: %s", resp.StatusCode, body)
	}
	if out := decode[MetadataEditResult](t, resp); out.StripsOwed != nil {
		t.Fatalf("stripsOwed = %d after the strips were paid, want it absent", *out.StripsOwed)
	}
	if got := releaseIDOf(t, path); got != "" {
		t.Fatalf("file release id = %q, want it stripped", got)
	}
}

// A track detached in the catalog alone still names the release. Detaching
// it again is refused without write-back, and with it only strips the
// file: no album is left, and the track stays where it sits.
func TestDetachWithWriteBackStripsWhatACatalogOnlyDetachLeft(t *testing.T) {
	t.Parallel()
	h, album, pid, path := pinnedHarness(t)
	first := h.postJSON(t, "/api/v1/items/"+pid+"/detach", map[string]any{})
	if first.StatusCode != 200 {
		body, _ := io.ReadAll(first.Body)
		t.Fatalf("detach status = %d: %s", first.StatusCode, body)
	}
	moved := decode[DetachResult](t, first)
	if moved.OldAlbumPid == nil || *moved.OldAlbumPid != album || moved.NewAlbumPid == nil {
		t.Fatalf("detach = %+v, want it off %s onto an album of its own", moved, album)
	}
	if releaseIDOf(t, path) == "" {
		t.Fatal("a catalog-only detach wrote the file")
	}
	wantStatus(t, h.postJSON(t, "/api/v1/items/"+pid+"/detach", map[string]any{}),
		400, "detaching again without write-back")

	resp := h.postJSON(t, "/api/v1/items/"+pid+"/detach", map[string]any{"writeBack": true})
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("strip status = %d: %s", resp.StatusCode, body)
	}
	out := decode[DetachResult](t, resp)
	if out.OldAlbumPid != nil {
		t.Fatalf("oldAlbumPid = %s, want none for a call that only stripped", *out.OldAlbumPid)
	}
	if out.NewAlbumPid == nil || *out.NewAlbumPid != *moved.NewAlbumPid {
		t.Fatalf("newAlbumPid = %v, want the album it sits on (%s)", out.NewAlbumPid, *moved.NewAlbumPid)
	}
	if out.Failures != nil && len(*out.Failures) > 0 {
		t.Fatalf("failures = %+v, want the file written", *out.Failures)
	}
	if got := releaseIDOf(t, path); got != "" {
		t.Fatalf("file release id = %q, want it stripped", got)
	}
}

// A catalog-only detach of a member whose file names the release owes that
// file its strip, and the answer says so. Detaching again with write-back
// strips it, and the answer carries no count.
func TestADetachReportsTheStripItOwes(t *testing.T) {
	t.Parallel()
	h, _, pid, path := pinnedHarness(t)
	resp := h.postJSON(t, "/api/v1/items/"+pid+"/detach", map[string]any{})
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("detach status = %d: %s", resp.StatusCode, body)
	}
	out := decode[DetachResult](t, resp)
	if out.StripsOwed == nil || *out.StripsOwed != 1 {
		t.Fatalf("stripsOwed = %v, want the track's file", out.StripsOwed)
	}
	resp = h.postJSON(t, "/api/v1/items/"+pid+"/detach", map[string]any{"writeBack": true})
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("repeated detach status = %d: %s", resp.StatusCode, body)
	}
	if out := decode[DetachResult](t, resp); out.StripsOwed != nil {
		t.Fatalf("stripsOwed = %d after the strip was written, want it absent", *out.StripsOwed)
	}
	if got := releaseIDOf(t, path); got != "" {
		t.Fatalf("file release id = %q, want it stripped", got)
	}
}

// A catalog-only detach whose file still names the release says the file
// cannot be written when its library is read-only, so a client points at
// the health rule in place of a write the server would refuse. A writable
// library leaves readOnly absent.
func TestADetachSaysWhenItsStripCannotBeWritten(t *testing.T) {
	t.Parallel()
	detach := func(h *harness, pid string) DetachResult {
		t.Helper()
		resp := h.postJSON(t, "/api/v1/items/"+pid+"/detach", map[string]any{})
		if resp.StatusCode != 200 {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("detach status = %d: %s", resp.StatusCode, body)
		}
		return decode[DetachResult](t, resp)
	}

	writable, _, pid, _ := pinnedHarness(t)
	if out := detach(writable, pid); out.StripsOwed == nil || out.ReadOnly != nil {
		t.Fatalf("writable detach = stripsOwed %v readOnly %v, want a strip owed and readOnly absent", out.StripsOwed, out.ReadOnly)
	}

	h, _, pid, path := pinnedHarness(t)
	for _, lib := range decode[Libraries](t, get(t, h.ts, "/api/v1/libraries", h.token)).Libraries {
		if lib.Name == "pinned" {
			wantStatus(t, h.putJSON(t, "/api/v1/libraries/"+lib.Pid+"/read-only", map[string]any{"readOnly": true}),
				200, "flag the pinned library read-only")
		}
	}
	out := detach(h, pid)
	if out.StripsOwed == nil || *out.StripsOwed != 1 {
		t.Fatalf("stripsOwed = %v, want the track's file", out.StripsOwed)
	}
	if out.ReadOnly == nil || !*out.ReadOnly {
		t.Fatalf("readOnly = %v, want true for a read-only library", out.ReadOnly)
	}
	wantStatus(t, h.postJSON(t, "/api/v1/items/"+pid+"/detach", map[string]any{"writeBack": true}),
		409, "writing the strip to a read-only library")
	if releaseIDOf(t, path) == "" {
		t.Fatal("a refused write stripped the file")
	}
}

// A member of an album whose folder and tags key it, given its id in the
// catalog alone (set by hand here: the API cannot send an enrichment
// source, and WaxBin refuses both the same way), has nothing to leave:
// a detach would put it back. The refusal is upstream's sentence under
// invalid-request.
func TestDetachRefusesAMemberOfAnAlbumHoldingItsIDInItsColumn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var specs []fixtures.Spec
	for i, title := range []string{"Loose One", "Loose Two", "Loose Three"} {
		specs = append(specs, fixtures.Spec{
			Name: "loose-" + string(rune('a'+i)), Codec: fixtures.CodecFLAC,
			Duration: time.Duration(5+i) * time.Second,
			Tags: map[string]string{
				"TITLE": title, "ARTIST": "Loose Trio", "ALBUMARTIST": "Loose Trio",
				"ALBUM": "Loose Release", "DATE": "2012",
			},
		})
	}
	if _, err := fixtures.Generate(dir, specs...); err != nil {
		t.Fatalf("generating the loose fixtures: %v", err)
	}
	h := newHarness(t, service.Root{Name: "loose", Path: dir})
	var pid, album string
	for _, it := range h.items(t, "?limit=100").Items {
		if it.Title == "Loose One" && it.AlbumPid != nil {
			pid, album = it.Pid, *it.AlbumPid
		}
	}
	if pid == "" {
		t.Fatal("the loose fixture did not scan")
	}
	resp := h.patchJSON(t, "/api/v1/entities/album/"+album, map[string]any{
		"edits": map[string]string{"mbid": "77777777-7777-7777-7777-777777777777"},
	})
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("id set status = %d: %s", resp.StatusCode, body)
	}
	resp.Body.Close()

	resp = h.postJSON(t, "/api/v1/items/"+pid+"/detach", map[string]any{})
	if resp.StatusCode != 400 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("detach status = %d, want 400: %s", resp.StatusCode, body)
	}
	if e := decode[Error](t, resp); e.Code != "invalid-request" || e.Message == "" {
		t.Fatalf("refusal = %+v, want invalid-request with upstream's sentence", e)
	}
}
