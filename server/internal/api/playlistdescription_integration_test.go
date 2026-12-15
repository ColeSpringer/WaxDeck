package api

import (
	"strings"
	"testing"
)

// A playlist's description is the owner's note: stored trimmed with line
// feeds, kept by an edit that does not name it, cleared by an empty one,
// and bounded at 1,000 characters.
func TestAPlaylistKeepsItsDescription(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	made := decodeStatus[Playlist](t, h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Road trip", "kind": "static", "description": "  For the drive north.\r\nLoud.  ",
	}), 201, "create with a description")
	if made.Description == nil || *made.Description != "For the drive north.\nLoud." {
		t.Fatalf("stored description = %v, want it trimmed with a line feed", made.Description)
	}
	smart := decodeStatus[Playlist](t, h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Everything", "kind": "smart", "description": "All of it.",
		"rule": map[string]any{"root": map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"}},
	}), 201, "smart create with a description")
	if smart.Description == nil || *smart.Description != "All of it." {
		t.Fatalf("smart description = %v", smart.Description)
	}

	path := "/api/v1/playlists/" + made.Pid
	renamed := decodeStatus[Playlist](t, h.patchJSON(t, path, map[string]any{"name": "Road trip north"}), 200, "rename")
	if renamed.Description == nil || *renamed.Description != "For the drive north.\nLoud." {
		t.Fatalf("a rename changed the description to %v", renamed.Description)
	}
	edited := decodeStatus[Playlist](t, h.patchJSON(t, path, map[string]any{"description": "Quieter now."}), 200, "edit")
	if edited.Description == nil || *edited.Description != "Quieter now." || edited.Name != "Road trip north" {
		t.Fatalf("edited = %q / %v", edited.Name, edited.Description)
	}

	// Two bytes a character, so a count of bytes would refuse it.
	atBound := strings.Repeat(string(rune(0xe9)), 1000)
	if got := decodeStatus[Playlist](t, h.patchJSON(t, path, map[string]any{"description": atBound}), 200, "at the bound"); got.Description == nil || *got.Description != atBound {
		t.Fatalf("a description at the bound did not stick")
	}
	for what, text := range map[string]string{
		"past the bound": strings.Repeat("n", 1001),
		"a tab":          "one\ttwo",
		"an override":    "abc\u202edef",
	} {
		e := decodeStatus[Error](t, h.patchJSON(t, path, map[string]any{"description": text}), 400, what)
		if e.Code != "invalid-request" {
			t.Errorf("%s = %+v, want invalid-request", what, e)
		}
	}
	if got := decode[Playlist](t, get(t, h.ts, path, h.token)); got.Description == nil || *got.Description != atBound {
		t.Fatalf("a refused edit changed the description to %v", got.Description)
	}

	cleared := decodeStatus[Playlist](t, h.patchJSON(t, path, map[string]any{"description": ""}), 200, "clear")
	if cleared.Description != nil {
		t.Fatalf("cleared description = %q, want none", *cleared.Description)
	}
}

// An NSP document's comment is the description it imports with, and an
// export writes the description back as the comment.
func TestAnNSPCommentIsTheDescription(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	pl := decodeStatus[Playlist](t, h.postJSON(t, "/api/v1/playlists/nsp", map[string]any{
		"name": "Rock", "comment": "Rock, newest first",
		"all": []any{map[string]any{"contains": map[string]any{"genre": "Rock"}}},
	}), 201, "nsp import")
	if pl.Description == nil || *pl.Description != "Rock, newest first" {
		t.Fatalf("imported description = %v, want the comment", pl.Description)
	}
	doc := decode[map[string]any](t, get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp", h.token))
	if doc["comment"] != "Rock, newest first" {
		t.Fatalf("exported comment = %v, want the description", doc["comment"])
	}

	bare := decodeStatus[Playlist](t, h.postJSON(t, "/api/v1/playlists/nsp", map[string]any{
		"name": "Bare", "all": []any{map[string]any{"contains": map[string]any{"genre": "Rock"}}},
	}), 201, "nsp import without a comment")
	doc = decode[map[string]any](t, get(t, h.ts, "/api/v1/playlists/"+bare.Pid+"/nsp", h.token))
	if _, ok := doc["comment"]; ok {
		t.Fatalf("a list with no description exported a comment: %v", doc["comment"])
	}
}

// Moving a playlist between two servers through the portable export
// carries its description, which the import takes for the new list.
func TestAPortableExportCarriesTheDescription(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	track := h.items(t, "?mediaType=music").Items[0]
	src := decodeStatus[Playlist](t, h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Source", "kind": "static", "description": "Carried over.", "itemPids": []string{track.Pid},
	}), 201, "create")
	exported := decode[PortablePlaylist](t, get(t, h.ts, "/api/v1/playlists/"+src.Pid+"/portable", h.token))
	if exported.Description == nil || *exported.Description != "Carried over." {
		t.Fatalf("exported description = %v", exported.Description)
	}

	res := decodeStatus[PlaylistImportResult](t, h.postJSON(t, "/api/v1/playlists/import", map[string]any{
		"source": "portable", "name": exported.Name, "description": *exported.Description, "refs": exported.Refs,
	}), 200, "portable import")
	if res.PlaylistPid == nil {
		t.Fatalf("import = %+v, want a playlist", res)
	}
	got := decode[Playlist](t, get(t, h.ts, "/api/v1/playlists/"+*res.PlaylistPid, h.token))
	if got.Description == nil || *got.Description != "Carried over." {
		t.Fatalf("imported description = %v", got.Description)
	}

	e := decodeStatus[Error](t, h.postJSON(t, "/api/v1/playlists/import", map[string]any{
		"source": "text", "description": "Not here.", "payload": deref(track.Artist) + " - " + track.Title,
	}), 400, "a text import with a description")
	if e.Code != "invalid-request" {
		t.Errorf("text import with a description = %+v, want invalid-request", e)
	}
}
