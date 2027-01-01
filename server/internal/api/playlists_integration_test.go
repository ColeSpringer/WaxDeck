package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// musicRule builds the wire rule the smart playlist tests share:
// mediaType is music AND rating gte 80, sorted by title, capped.
func musicRatingRule(limit int) map[string]any {
	return map[string]any{
		"root": map[string]any{
			"type": "all",
			"nodes": []any{
				map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
				map[string]any{"type": "condition", "field": "rating", "op": "gte", "value": "80"},
			},
		},
		"sorts": []any{map[string]any{"field": "title"}},
		"limit": limit,
	}
}

// playlistItems fetches one page of a playlist's members as a token.
func playlistItems(t *testing.T, h *harness, token, pid string) []PlaylistEntry {
	t.Helper()
	resp := reqAs(t, h, "GET", "/api/v1/playlists/"+pid+"/items", token, nil)
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("playlist items status = %d (%s)", resp.StatusCode, body)
	}
	return decode[PlaylistItemsPage](t, resp).Entries
}

func entryPids(entries []PlaylistEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Item.Pid)
	}
	return out
}

func samePids(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// playlistNamed picks one playlist out of a listing by name, so a test
// about its own playlist is not written against the seeded starter's
// position beside it.
func playlistNamed(t *testing.T, playlists []Playlist, name string) Playlist {
	t.Helper()
	for _, pl := range playlists {
		if pl.Name == name {
			return pl
		}
	}
	t.Fatalf("no playlist named %q in %+v", name, playlists)
	return Playlist{}
}

func TestPlaylistStaticLifecycle(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	if len(items.Items) != 4 {
		t.Fatalf("fixture library has %d items, want 4", len(items.Items))
	}
	a, b, c, d := items.Items[0].Pid, items.Items[1].Pid, items.Items[2].Pid, items.Items[3].Pid

	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Road Trip", "kind": "static", "itemPids": []string{a, b, c},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	if !strings.HasPrefix(pl.Pid, "pl-") || pl.Kind != "static" || pl.Visibility != "private" || !pl.IsOwner {
		t.Fatalf("created playlist = %+v", pl)
	}
	if pl.ItemCount == nil || *pl.ItemCount != 3 {
		t.Fatalf("created itemCount = %v, want 3", pl.ItemCount)
	}

	// The listing carries the stored count for static playlists. Exactly
	// two rows, not one: every account is seeded with the Most played
	// starter, which is an ordinary playlist and lists as one. Counted
	// rather than searched, so a second starter would red this.
	page := decode[PlaylistPage](t, get(t, h.ts, "/api/v1/playlists", h.token))
	if len(page.Playlists) != 2 {
		t.Fatalf("listing = %+v, want the starter and Road Trip", page.Playlists)
	}
	playlistNamed(t, page.Playlists, "Most played")
	listed := playlistNamed(t, page.Playlists, "Road Trip")
	if listed.Pid != pl.Pid {
		t.Fatalf("listing = %+v", page.Playlists)
	}
	if listed.ItemCount == nil || *listed.ItemCount != 3 {
		t.Fatalf("listing itemCount = %v, want 3", listed.ItemCount)
	}

	det := decode[Playlist](t, get(t, h.ts, "/api/v1/playlists/"+pl.Pid, h.token))
	if det.ItemCount == nil || *det.ItemCount != 3 {
		t.Fatalf("detail itemCount = %v, want 3", det.ItemCount)
	}

	// Members list in stored order with stored positions.
	entries := playlistItems(t, h, h.token, pl.Pid)
	if !samePids(entryPids(entries), []string{a, b, c}) {
		t.Fatalf("member pids = %v, want %v", entryPids(entries), []string{a, b, c})
	}
	for i, e := range entries {
		if e.Position == nil || *e.Position != i {
			t.Fatalf("entry %d position = %v, want %d", i, e.Position, i)
		}
	}

	// Append.
	resp = h.postJSON(t, "/api/v1/playlists/"+pl.Pid+"/items", map[string]any{"itemPids": []string{d}})
	if resp.StatusCode != 204 {
		t.Fatalf("append status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	entries = playlistItems(t, h, h.token, pl.Pid)
	if !samePids(entryPids(entries), []string{a, b, c, d}) || *entries[3].Position != 3 {
		t.Fatalf("post-append members = %v", entryPids(entries))
	}

	// Replace is the reorder primitive.
	resp = h.putJSON(t, "/api/v1/playlists/"+pl.Pid+"/items", map[string]any{"itemPids": []string{d, c, b, a}})
	if resp.StatusCode != 204 {
		t.Fatalf("replace status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	entries = playlistItems(t, h, h.token, pl.Pid)
	if !samePids(entryPids(entries), []string{d, c, b, a}) {
		t.Fatalf("post-replace members = %v, want reversed", entryPids(entries))
	}
	for i, e := range entries {
		if e.Position == nil || *e.Position != i {
			t.Fatalf("post-replace entry %d position = %v", i, e.Position)
		}
	}

	// Remove by stored position.
	resp = h.deleteReq(t, "/api/v1/playlists/"+pl.Pid+"/items/1")
	if resp.StatusCode != 204 {
		t.Fatalf("remove-at status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	entries = playlistItems(t, h, h.token, pl.Pid)
	if !samePids(entryPids(entries), []string{d, b, a}) {
		t.Fatalf("post-remove members = %v, want %v", entryPids(entries), []string{d, b, a})
	}

	// A replace built from a stale updatedAt answers the conflict.
	det = decode[Playlist](t, get(t, h.ts, "/api/v1/playlists/"+pl.Pid, h.token))
	stale := det.UpdatedAt.Add(-time.Hour)
	resp = h.putJSON(t, "/api/v1/playlists/"+pl.Pid+"/items", map[string]any{
		"itemPids": []string{a}, "baseUpdatedAt": stale.Format(time.RFC3339Nano),
	})
	if resp.StatusCode != 409 {
		t.Fatalf("stale replace status = %d, want 409", resp.StatusCode)
	}
	if e := decode[Error](t, resp); e.Code != "conflict" {
		t.Fatalf("stale replace code = %q, want conflict", e.Code)
	}
	// And the fresh one applies.
	resp = h.putJSON(t, "/api/v1/playlists/"+pl.Pid+"/items", map[string]any{
		"itemPids": []string{a, b}, "baseUpdatedAt": det.UpdatedAt.Format(time.RFC3339Nano),
	})
	if resp.StatusCode != 204 {
		t.Fatalf("fresh replace status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	// containsItem restricts the listing to static playlists holding the
	// item; smart playlists never appear in a filtered listing.
	resp = h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Others", "kind": "static", "itemPids": []string{c},
	})
	other := decode[Playlist](t, resp)
	resp = h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Smart Too", "kind": "smart", "rule": musicRatingRule(0),
	})
	if resp.StatusCode != 201 {
		t.Fatalf("smart create status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	page = decode[PlaylistPage](t, get(t, h.ts, "/api/v1/playlists?containsItem="+url.QueryEscape(c), h.token))
	if len(page.Playlists) != 1 || page.Playlists[0].Pid != other.Pid {
		t.Fatalf("containsItem listing = %+v, want just %s", page.Playlists, other.Pid)
	}

	// Delete, then the pid stops resolving.
	resp = h.deleteReq(t, "/api/v1/playlists/"+pl.Pid)
	if resp.StatusCode != 204 {
		t.Fatalf("delete status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid, h.token)
	if resp.StatusCode != 404 {
		t.Fatalf("deleted playlist status = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestPlaylistSmartPerUserEvaluation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	first, second := items.Items[0].Pid, items.Items[1].Pid

	resp := h.postJSON(t, "/api/v1/users", map[string]any{"username": "sam", "password": testPassword})
	if resp.StatusCode != 201 {
		t.Fatalf("create user status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	sam := loginAs(t, h.ts, "sam", testPassword)

	// The admin's private smart playlist starts empty.
	resp = h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Bangers", "kind": "smart", "rule": musicRatingRule(10),
	})
	if resp.StatusCode != 201 {
		t.Fatalf("smart create status = %d", resp.StatusCode)
	}
	adminList := decode[Playlist](t, resp)
	if adminList.Rule == nil || adminList.ItemCount == nil || *adminList.ItemCount != 0 {
		t.Fatalf("fresh smart playlist = %+v, want a rule and zero members", adminList)
	}
	if len(playlistItems(t, h, h.token, adminList.Pid)) != 0 {
		t.Fatal("fresh smart playlist has members")
	}

	// The admin's rating pulls the item in for the admin.
	resp = h.putJSON(t, "/api/v1/items/"+first+"/rating", map[string]any{"rating": 90})
	if resp.StatusCode != 200 {
		t.Fatalf("rating status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	entries := playlistItems(t, h, h.token, adminList.Pid)
	if !samePids(entryPids(entries), []string{first}) {
		t.Fatalf("admin smart members = %v, want %v", entryPids(entries), []string{first})
	}
	if entries[0].Position != nil {
		t.Fatal("smart playlist entries must not carry stored positions")
	}
	det := decode[Playlist](t, get(t, h.ts, "/api/v1/playlists/"+adminList.Pid, h.token))
	if det.ItemCount == nil || *det.ItemCount != 1 {
		t.Fatalf("smart detail itemCount = %v, want 1", det.ItemCount)
	}

	// Sam's own smart playlist over the same rule follows sam's ratings.
	resp = reqAs(t, h, "PUT", "/api/v1/items/"+second+"/rating", sam.Token, map[string]any{"rating": 85})
	resp.Body.Close()
	resp = reqAs(t, h, "POST", "/api/v1/playlists", sam.Token, map[string]any{
		"name": "Sam Bangers", "kind": "smart", "rule": musicRatingRule(10),
	})
	if resp.StatusCode != 201 {
		t.Fatalf("sam smart create status = %d", resp.StatusCode)
	}
	samList := decode[Playlist](t, resp)
	if got := entryPids(playlistItems(t, h, sam.Token, samList.Pid)); !samePids(got, []string{second}) {
		t.Fatalf("sam smart members = %v, want %v", got, []string{second})
	}

	// A shared smart playlist evaluates as its OWNER for every reader.
	resp = h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Household Bangers", "kind": "smart", "visibility": "shared", "rule": musicRatingRule(10),
	})
	shared := decode[Playlist](t, resp)
	if got := entryPids(playlistItems(t, h, sam.Token, shared.Pid)); !samePids(got, []string{first}) {
		t.Fatalf("shared smart members for sam = %v, want the owner's %v", got, []string{first})
	}

	// The admin's private playlist does not exist for sam.
	resp = reqAs(t, h, "GET", "/api/v1/playlists/"+adminList.Pid, sam.Token, nil)
	if resp.StatusCode != 404 {
		t.Fatalf("private playlist status for sam = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()
	resp = reqAs(t, h, "GET", "/api/v1/playlists/"+adminList.Pid+"/items", sam.Token, nil)
	if resp.StatusCode != 404 {
		t.Fatalf("private playlist items status for sam = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()

	// The shared one is readable but never writable by a non-owner.
	resp = reqAs(t, h, "GET", "/api/v1/playlists/"+shared.Pid, sam.Token, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("shared playlist status for sam = %d, want 200", resp.StatusCode)
	}
	if got := decode[Playlist](t, resp); got.IsOwner {
		t.Fatal("shared playlist reads as owned by a non-owner")
	}
	name := "Hijacked"
	resp = reqAs(t, h, "PATCH", "/api/v1/playlists/"+shared.Pid, sam.Token, map[string]any{"name": name})
	if resp.StatusCode != 403 {
		t.Fatalf("non-owner rename status = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()
	resp = reqAs(t, h, "DELETE", "/api/v1/playlists/"+shared.Pid, sam.Token, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("non-owner delete status = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()

	// The same boundary on a shared static playlist's member writes.
	resp = h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Shared Static", "kind": "static", "visibility": "shared", "itemPids": []string{first},
	})
	sharedStatic := decode[Playlist](t, resp)
	resp = reqAs(t, h, "POST", "/api/v1/playlists/"+sharedStatic.Pid+"/items", sam.Token, map[string]any{"itemPids": []string{second}})
	if resp.StatusCode != 403 {
		t.Fatalf("non-owner append status = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()
	resp = reqAs(t, h, "PUT", "/api/v1/playlists/"+sharedStatic.Pid+"/items", sam.Token, map[string]any{"itemPids": []string{second}})
	if resp.StatusCode != 403 {
		t.Fatalf("non-owner replace status = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()
	resp = reqAs(t, h, "DELETE", "/api/v1/playlists/"+sharedStatic.Pid+"/items/0", sam.Token, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("non-owner remove-at status = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestPlaylistRuleValidation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	deepNot := map[string]any{"type": "condition", "field": "title", "op": "is", "value": "x"}
	for range 11 {
		deepNot = map[string]any{"type": "not", "node": deepNot}
	}

	cases := []struct {
		name string
		root map[string]any
	}{
		{"unknown field", map[string]any{"type": "condition", "field": "wat", "op": "is", "value": "x"}},
		{"unknown op", map[string]any{"type": "condition", "field": "title", "op": "frobs", "value": "x"}},
		{"op invalid for kind", map[string]any{"type": "condition", "field": "title", "op": "gte", "value": "5"}},
		{"inTheRange with one value", map[string]any{"type": "condition", "field": "rating", "op": "inTheRange", "values": []string{"10"}}},
		{"unknown node type", map[string]any{"type": "xor"}},
		{"nesting past the depth cap", deepNot},
	}
	for _, tc := range cases {
		resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
			"name": "Broken", "kind": "smart", "rule": map[string]any{"root": tc.root},
		})
		if resp.StatusCode != 400 {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			t.Fatalf("%s: status = %d, want 400 (%s)", tc.name, resp.StatusCode, body)
		}
		if e := decode[Error](t, resp); e.Code != "invalid-request" {
			t.Fatalf("%s: code = %q, want invalid-request", tc.name, e.Code)
		}
	}
}

func TestPlaylistRuleUpdateInPlace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Rotation", "kind": "smart", "rule": map[string]any{
			"root": map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
		},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)

	// A cursor minted before the edit observes it as one event.
	mint := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server", h.token))

	resp = h.patchJSON(t, "/api/v1/playlists/"+pl.Pid, map[string]any{"rule": musicRatingRule(5)})
	if resp.StatusCode != 200 {
		t.Fatalf("rule update status = %d", resp.StatusCode)
	}
	upd := decode[Playlist](t, resp)
	if upd.Pid != pl.Pid {
		t.Fatalf("rule update changed the pid %s -> %s; the rule now updates in place", pl.Pid, upd.Pid)
	}
	if upd.PreviousPid != nil {
		t.Fatalf("previousPid = %v, want nil (the reissue seam is retired)", *upd.PreviousPid)
	}
	if upd.Rule == nil || upd.Rule.Limit == nil || *upd.Rule.Limit != 5 {
		t.Fatalf("updated rule = %+v, want the new rule with limit 5", upd.Rule)
	}

	// The pid still resolves and carries the new rule.
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid, h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("updated pid status = %d, want 200", resp.StatusCode)
	}
	got := decode[Playlist](t, resp)
	if got.Rule == nil || got.Rule.Limit == nil || *got.Rule.Limit != 5 {
		t.Fatalf("reread rule = %+v, want limit 5", got.Rule)
	}

	// The caller's server delta carries exactly one playlist event: the
	// stable pid, hydrated with its current state, no previousPid.
	delta := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server?since="+mint.NextSince, h.token))
	var events int
	for _, ev := range delta.Events {
		if ev.Kind != "playlist" || ev.Pid == nil || *ev.Pid != pl.Pid {
			continue
		}
		events++
		if ev.Playlist == nil {
			t.Fatalf("in-place edit event carries no playlist: %+v", ev)
		}
		if ev.Playlist.PreviousPid != nil {
			t.Fatalf("in-place edit event carries previousPid %v", *ev.Playlist.PreviousPid)
		}
	}
	if events != 1 {
		t.Fatalf("playlist events for the stable pid = %d, want 1 (events %+v)", events, delta.Events)
	}
}

// TestPlaylistRelativeAndLimitModes pins the wire contract for the
// relative-date operators and limit modes the rule setter unlocked:
// each round-trips through create and detail read, and the guarded
// combinations answer invalid-request.
func TestPlaylistRelativeAndLimitModes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	// A relative-date rule with a random draw round-trips: the day
	// window comes back as the same day count, the mode as random.
	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Fresh shuffle", "kind": "smart",
		"rule": map[string]any{
			"root": map[string]any{
				"type": "condition", "field": "addedAt", "op": "inTheLast", "value": "30",
			},
			"limit": 25, "limitMode": "random",
		},
	})
	if resp.StatusCode != 201 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("create status = %d (%s)", resp.StatusCode, body)
	}
	pl := decode[Playlist](t, resp)
	got := decode[Playlist](t, get(t, h.ts, "/api/v1/playlists/"+pl.Pid, h.token))
	if got.Rule == nil {
		t.Fatal("smart playlist read back without a rule")
	}
	if got.Rule.LimitMode == nil || *got.Rule.LimitMode != "random" {
		t.Fatalf("limitMode = %v, want random", got.Rule.LimitMode)
	}
	if got.Rule.Limit == nil || *got.Rule.Limit != 25 {
		t.Fatalf("limit = %v, want 25", got.Rule.Limit)
	}
	root := got.Rule.Root
	if root.Op == nil || *root.Op != "inTheLast" || root.Value == nil || *root.Value != "30" {
		t.Fatalf("relative condition read back as op=%v value=%v, want inTheLast/30", root.Op, root.Value)
	}

	// A minutes budget round-trips its mode.
	resp = h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "An hour", "kind": "smart",
		"rule": map[string]any{
			"root":  map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
			"limit": 60, "limitMode": "minutes",
		},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("minutes create status = %d", resp.StatusCode)
	}
	mins := decode[Playlist](t, resp)
	minsGot := decode[Playlist](t, get(t, h.ts, "/api/v1/playlists/"+mins.Pid, h.token))
	if minsGot.Rule == nil || minsGot.Rule.LimitMode == nil || *minsGot.Rule.LimitMode != "minutes" {
		t.Fatalf("minutes mode did not round-trip: %+v", minsGot.Rule)
	}

	// Guarded combinations answer invalid-request, not a 500.
	bad := []map[string]any{
		{ // random cannot take a sort order
			"root":  map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
			"limit": 5, "limitMode": "random",
			"sorts": []any{map[string]any{"field": "title"}},
		},
		{ // a seed needs a non-count mode
			"root":      map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
			"limitSeed": 7,
		},
		{ // relative operators apply only to date fields
			"root": map[string]any{"type": "condition", "field": "title", "op": "inTheLast", "value": "30"},
		},
		{ // a budget mode needs a positive limit
			"root":  map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
			"limit": 0, "limitMode": "megabytes",
		},
	}
	for i, rule := range bad {
		resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
			"name": "bad", "kind": "smart", "rule": rule,
		})
		if resp.StatusCode != 400 {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("bad rule %d status = %d, want 400 (%s)", i, resp.StatusCode, body)
		}
		resp.Body.Close()
	}
}

func TestPlaylistPreviewAndRuleFields(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	// Preview honors the rule's own limit on items while the total
	// ignores it.
	resp := h.postJSON(t, "/api/v1/playlists/preview", map[string]any{
		"root":  map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
		"sorts": []any{map[string]any{"field": "title"}},
		"limit": 2,
	})
	if resp.StatusCode != 200 {
		t.Fatalf("preview status = %d", resp.StatusCode)
	}
	prev := decode[PlaylistPreview](t, resp)
	if len(prev.Items) != 2 || prev.Total != 4 {
		t.Fatalf("preview = %d items total %d, want 2 items total 4", len(prev.Items), prev.Total)
	}
	if prev.Items[0].Title != "Alpha Song" || prev.Items[1].Title != "Bravo Song" {
		t.Fatalf("preview order = %q, %q", prev.Items[0].Title, prev.Items[1].Title)
	}

	// The vocabulary drives rule editors; pin a few load-bearing rows.
	rf := decode[RuleFields](t, get(t, h.ts, "/api/v1/playlists/rule-fields", h.token))
	byName := map[string]RuleField{}
	for _, f := range rf.Fields {
		byName[f.Name] = f
	}
	rating, ok := byName["rating"]
	if !ok || rating.Kind != "number" || !rating.UserState || !rating.Sortable {
		t.Fatalf("rating field = %+v, want a sortable user-state number", rating)
	}
	hasGte := false
	for _, op := range rating.Ops {
		if op == "gte" {
			hasGte = true
		}
	}
	if !hasGte {
		t.Fatalf("rating ops = %v, want gte included", rating.Ops)
	}
	mt, ok := byName["mediaType"]
	if !ok || mt.Kind != "mediaType" || len(mt.Ops) != 2 || mt.Ops[0] != "is" || mt.Ops[1] != "isNot" {
		t.Fatalf("mediaType field = %+v, want is/isNot only", mt)
	}
	title, ok := byName["title"]
	if !ok || title.Kind != "text" || title.UserState {
		t.Fatalf("title field = %+v, want catalog text", title)
	}

	// The release-identity fields and the MusicBrainz ids: catalog text, not
	// sortable (identifiers, not orderings) but for the catalog number, by
	// which a label numbers its series, and each has to evaluate, or the
	// editor offers a rule the server refuses.
	for _, name := range []string{
		"albumBarcode", "albumLabel", "albumCatalogNumber",
		"albumMedia", "albumCountry",
		"recordingMbid", "albumMbid", "releaseGroupMbid",
	} {
		f, ok := byName[name]
		if !ok {
			t.Errorf("%s missing from the rule vocabulary", name)
			continue
		}
		if f.Kind != "text" || f.UserState || f.Sortable != (name == "albumCatalogNumber") {
			t.Errorf("%s = %+v, want catalog text, sortable for a catalog number alone", name, f)
		}
		resp := h.postJSON(t, "/api/v1/playlists/preview", map[string]any{
			"root": map[string]any{
				"type": "condition", "field": name, "op": "contains", "value": "zzz-no-match",
			},
		})
		wantStatus(t, resp, 200, "preview on "+name)
	}

	// A book's author, narrator and series: sortable catalog text, each
	// usable as a condition and as a sort.
	for _, name := range []string{"author", "narrator", "series"} {
		f, ok := byName[name]
		if !ok {
			t.Errorf("%s missing from the rule vocabulary", name)
			continue
		}
		if f.Kind != "text" || f.UserState || !f.Sortable {
			t.Errorf("%s = %+v, want sortable catalog text", name, f)
		}
		resp := h.postJSON(t, "/api/v1/playlists/preview", map[string]any{
			"root":  map[string]any{"type": "condition", "field": name, "op": "contains", "value": "zzz-no-match"},
			"sorts": []any{map[string]any{"field": name}},
		})
		wantStatus(t, resp, 200, "preview on "+name)
	}
}

func TestPlaylistM3uRoundTrip(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	var pids []string
	for _, it := range items.Items {
		pids = append(pids, it.Pid)
	}

	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Exported", "kind": "static", "itemPids": pids,
	})
	pl := decode[Playlist](t, resp)

	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/m3u", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("export status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "mpegurl") {
		t.Fatalf("export content type = %q", ct)
	}
	doc, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(doc), "alpha.flac") {
		t.Fatalf("export lacks a member path: %s", doc)
	}

	resp = h.postJSON(t, "/api/v1/playlists/m3u", map[string]any{
		"name": "Imported", "content": string(doc),
	})
	if resp.StatusCode != 201 {
		t.Fatalf("import status = %d", resp.StatusCode)
	}
	res := decode[M3uImportResult](t, resp)
	if res.Matched != len(pids) || res.Unmatched != 0 {
		t.Fatalf("import = matched %d unmatched %d, want %d/0", res.Matched, res.Unmatched, len(pids))
	}
	got := entryPids(playlistItems(t, h, h.token, res.Playlist.Pid))
	if !samePids(got, pids) {
		t.Fatalf("imported members = %v, want %v", got, pids)
	}
}

func TestPlaylistReplaceBasePrecisionTolerance(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "?mediaType=music")
	a, b := items.Items[0].Pid, items.Items[1].Pid
	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Precision", "kind": "static", "itemPids": []string{a, b},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)

	// A Dart client's DateTime keeps microseconds and JavaScript's
	// keeps milliseconds; echoing the read timestamp back through
	// either must still satisfy the lost-update guard against the
	// stored nanoseconds.
	for _, grain := range []time.Duration{time.Microsecond, time.Millisecond} {
		det := decode[Playlist](t, get(t, h.ts, "/api/v1/playlists/"+pl.Pid, h.token))
		base := det.UpdatedAt.Truncate(grain)
		resp = h.putJSON(t, "/api/v1/playlists/"+pl.Pid+"/items", map[string]any{
			"itemPids": []string{b, a}, "baseUpdatedAt": base.Format(time.RFC3339Nano),
		})
		if resp.StatusCode != 204 {
			body := decode[Error](t, resp)
			t.Fatalf("replace with %s-grain base = %d (%s), want 204", grain, resp.StatusCode, body.Message)
		}
		resp.Body.Close()
	}
}

func TestPlaylistReplaceRefusesUnsubscribedMembers(t *testing.T) {
	t.Parallel()
	h := newPodcastHarness(t)
	feed := newFeedServer(t, 2)
	resp := h.postJSON(t, "/api/v1/podcasts", map[string]any{"url": feed.feedURL()})
	if resp.StatusCode != 201 {
		t.Fatalf("subscribe status = %d", resp.StatusCode)
	}
	sub := decode[Subscription](t, resp)
	eps := decode[EpisodePage](t, get(t, h.ts, "/api/v1/podcasts/"+sub.Show.Pid+"/episodes", h.token))
	if len(eps.Items) == 0 {
		t.Fatal("no episodes cataloged")
	}
	episode := eps.Items[0].Pid
	track := h.items(t, "?mediaType=music").Items[0].Pid

	resp = h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Mixed", "kind": "static", "itemPids": []string{track, episode},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)

	// Unsubscribing hides the episode from the member listing; a
	// replace built from that filtered view must refuse rather than
	// silently drop the stored member. The caller here has full
	// library visibility, which must not skip the guard.
	resp = h.deleteReq(t, "/api/v1/podcasts/"+sub.Show.Pid)
	if resp.StatusCode != 204 {
		t.Fatalf("unsubscribe status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	visible := playlistItems(t, h, h.token, pl.Pid)
	if len(visible) != 1 {
		t.Fatalf("visible members after unsubscribe = %d, want the track only", len(visible))
	}
	resp = h.putJSON(t, "/api/v1/playlists/"+pl.Pid+"/items", map[string]any{
		"itemPids": []string{track},
	})
	if resp.StatusCode != 409 {
		t.Fatalf("replace status = %d, want 409", resp.StatusCode)
	}
	if e := decode[Error](t, resp); e.Code != "conflict" || !strings.Contains(e.Message, "subscribed") {
		t.Fatalf("replace error = %+v, want the subscription refusal", e)
	}
}

// A smart playlist drops trashed members, except when its rule asks
// about state itself. `state` is a documented rule field the
// contract exposes through /playlists/rule-fields, so the blanket
// predicate every other listing gets would quietly make `state is
// archived` answer nothing.
func TestSmartPlaylistStateRuleSeesArchivedItems(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "?mediaType=music")
	if len(items.Items) < 2 {
		t.Fatalf("need at least 2 music items, have %d", len(items.Items))
	}
	doomed := items.Items[0].Pid

	everything := map[string]any{
		"root":  map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
		"sorts": []any{map[string]any{"field": "title"}},
	}
	onlyTrashed := map[string]any{
		"root": map[string]any{
			"type": "all",
			"nodes": []any{
				map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
				map[string]any{"type": "condition", "field": "state", "op": "is", "value": "archived"},
			},
		},
		"sorts": []any{map[string]any{"field": "title"}},
	}

	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "All Music", "kind": "smart", "rule": everything,
	})
	if resp.StatusCode != 201 {
		t.Fatalf("plain smart create status = %d", resp.StatusCode)
	}
	plain := decode[Playlist](t, resp)
	resp = h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Deleted Music", "kind": "smart", "rule": onlyTrashed,
	})
	if resp.StatusCode != 201 {
		t.Fatalf("state-rule smart create status = %d", resp.StatusCode)
	}
	stateRule := decode[Playlist](t, resp)

	before := len(playlistItems(t, h, h.token, plain.Pid))
	if before == 0 {
		t.Fatal("the plain smart playlist matched nothing to begin with")
	}
	if n := len(playlistItems(t, h, h.token, stateRule.Pid)); n != 0 {
		t.Fatalf("state-rule members before any delete = %d, want 0", n)
	}

	resp = h.postJSON(t, "/api/v1/library/items/delete", map[string]any{
		"pids": []string{doomed}, "mode": "trash",
	})
	wantStatus(t, resp, 200, "delete to trash")

	deadline := time.Now().Add(30 * time.Second)
	for {
		plainPids := entryPids(playlistItems(t, h, h.token, plain.Pid))
		statePids := entryPids(playlistItems(t, h, h.token, stateRule.Pid))
		if len(plainPids) == before-1 && samePids(statePids, []string{doomed}) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("plain members = %v (want %d, without %s); state-rule members = %v (want just %s)",
				plainPids, before-1, doomed, statePids, doomed)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// The count on the playlist row agrees with the members it hands
	// back, on both rules.
	for _, pl := range []Playlist{plain, stateRule} {
		det := decode[Playlist](t, get(t, h.ts, "/api/v1/playlists/"+pl.Pid, h.token))
		want := len(playlistItems(t, h, h.token, pl.Pid))
		if det.ItemCount == nil || *det.ItemCount != want {
			t.Errorf("%s itemCount = %v, want %d", pl.Name, det.ItemCount, want)
		}
	}

	// The editor still shows what its author wrote: the predicate rides
	// the evaluation, never the stored rule.
	det := decode[Playlist](t, get(t, h.ts, "/api/v1/playlists/"+plain.Pid, h.token))
	if det.Rule == nil || det.Rule.Root.Field == nil || *det.Rule.Root.Field != "mediaType" {
		t.Fatalf("stored rule came back rewritten: %+v", det.Rule)
	}
}

func TestPlaylistNspRoundTrip(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	// A document written the way the other server writes one: a rating
	// on Navidrome's 0-5 scale, and a notContains that has no rule
	// operator of its own.
	resp := h.postJSON(t, "/api/v1/playlists/nsp", map[string]any{
		"name":   "From NSP",
		"public": true,
		"all": []any{
			map[string]any{"contains": map[string]any{"genre": "Rock"}},
			map[string]any{"gt": map[string]any{"rating": 3}},
			map[string]any{"notContains": map[string]any{"title": "Live"}},
			map[string]any{"inTheLast": map[string]any{"lastPlayed": 30}},
		},
		"sort":  "dateAdded",
		"order": "desc",
		"limit": 25,
	})
	if resp.StatusCode != 201 {
		t.Fatalf("import status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	if pl.Kind != "smart" || pl.Name != "From NSP" || pl.Visibility != "shared" {
		t.Fatalf("imported playlist = %+v", pl)
	}

	// Back out again, and the rating scale comes back down with it.
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("export status = %d", resp.StatusCode)
	}
	doc := decode[map[string]any](t, resp)
	raw, _ := json.Marshal(doc)
	// Field names come back lower-cased, which is the converter's
	// spelling and is read back by either side; the assertion is on the
	// values, and on the re-import below.
	for _, want := range []string{
		`"rating":3`, `"notContains"`, `"sort":"dateadded"`,
		`"order":"desc"`, `"limit":25`, `"name":"From NSP"`, `"public":true`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("export lacks %s: %s", want, raw)
		}
	}

	// And the document it wrote imports again unchanged, which is what
	// "round trip" has to mean for a format another server reads.
	resp = h.postJSON(t, "/api/v1/playlists/nsp?name=Round+Two", doc)
	if resp.StatusCode != 201 {
		t.Fatalf("re-import status = %d", resp.StatusCode)
	}

	// A static playlist has no rule to export.
	resp = h.postJSON(t, "/api/v1/playlists", map[string]any{"name": "Static", "kind": "static"})
	static := decode[Playlist](t, resp)
	resp = get(t, h.ts, "/api/v1/playlists/"+static.Pid+"/nsp", h.token)
	wantStatus(t, resp, 501, "NSP export of a static playlist")
	resp.Body.Close()
}

func TestPlaylistNspExportRefusesWhatItCannotSay(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	// mediaType has no NSP form at all, so the export refuses and says
	// so rather than handing back a document that means something else.
	// All-or-nothing: the genre condition beside it does not survive on
	// its own, because half a rule is a different playlist.
	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Music only", "kind": "smart",
		"rule": map[string]any{"root": map[string]any{"type": "all", "nodes": []any{
			map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
			map[string]any{"type": "condition", "field": "genre", "op": "is", "value": "Rock"},
		}}},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)

	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp", h.token)
	if resp.StatusCode != 501 {
		t.Fatalf("export status = %d, want 501", resp.StatusCode)
	}
	// The rule's own word for the field, beside the converter's sentence.
	if refusal := decode[Error](t, resp); !strings.Contains(refusal.Message, "unsupported field") ||
		!strings.Contains(refusal.Message, "mediaType") {
		t.Fatalf("refusal does not name the offender as the rule does: %q", refusal.Message)
	}
}

func TestPlaylistNspImportRefusesWhatItCannotSay(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cases := []struct {
		name string
		doc  map[string]any
		want string
	}{
		{
			"unknown field",
			map[string]any{"name": "x", "all": []any{
				map[string]any{"gt": map[string]any{"bitrate": 320}},
			}},
			"bitrate",
		},
		{
			// An unrecognised top-level key is refused rather than
			// dropped: a typo for `all` would otherwise import as a
			// rule over the whole library.
			"unknown top-level key",
			map[string]any{"name": "x", "alll": []any{}},
			"alll",
		},
		{
			"no root group",
			map[string]any{"name": "x", "limit": 10},
			"root group",
		},
		{
			"limitPercent",
			map[string]any{"name": "x", "all": []any{}, "limitPercent": 10},
			"limitPercent",
		},
		{
			// A naive local date against a stored instant has no
			// faithful reading, so the absolute date operators refuse.
			"absolute date",
			map[string]any{"name": "x", "all": []any{
				map[string]any{"before": map[string]any{"dateAdded": "2024-03-01"}},
			}},
			"dateAdded",
		},
		{
			// Refused by the field it names rather than by the
			// operator: another server's playlist identifier is not a
			// field this catalog has.
			"playlist membership",
			map[string]any{"name": "x", "all": []any{
				map[string]any{"inPlaylist": map[string]any{"id": "abc"}},
			}},
			"unsupported field",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp := h.postJSON(t, "/api/v1/playlists/nsp", tc.doc)
			if resp.StatusCode != 400 {
				t.Fatalf("import status = %d, want 400", resp.StatusCode)
			}
			if refusal := decode[Error](t, resp); !strings.Contains(refusal.Message, tc.want) {
				t.Fatalf("refusal %q does not name %q", refusal.Message, tc.want)
			}
		})
	}
}

func TestPlaylistNspImportNamesAndBounds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	// A nameless document is importable only with a name supplied.
	resp := h.postJSON(t, "/api/v1/playlists/nsp", map[string]any{"all": []any{}})
	wantStatus(t, resp, 400, "a nameless NSP document")
	resp.Body.Close()
	resp = h.postJSON(t, "/api/v1/playlists/nsp?name=Named", map[string]any{"all": []any{}})
	if resp.StatusCode != 201 {
		t.Fatalf("named import status = %d", resp.StatusCode)
	}
	if pl := decode[Playlist](t, resp); pl.Name != "Named" {
		t.Fatalf("name = %q, want the parameter to win", pl.Name)
	}

	// And the document is bounded before it is parsed: a free-form
	// object carries no maxLength for the contract to declare.
	huge := strings.Repeat("x", 1<<20)
	resp = h.postJSON(t, "/api/v1/playlists/nsp?name=Huge", map[string]any{
		"all": []any{map[string]any{"is": map[string]any{"title": huge}}},
	})
	wantStatus(t, resp, 400, "an oversized NSP document")
	resp.Body.Close()
}

// A rule may carry up to maxRuleSorts sort terms and .nsp carries one, so
// a two-sort playlist is the one shape a person can build today that used
// to export and no longer does: the converter dropped terms 2+ in silence
// and answered 200, and now refuses and names the term it would have lost.
// Refusing is the right half of that trade - a silently reordered playlist
// on the far server is worse than either answer - but it is a live change
// for anyone holding such a playlist, so it is pinned here rather than
// left to be discovered.
func TestPlaylistNspExportRefusesAMultiTermSort(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Most played, then title", "kind": "smart",
		"rule": map[string]any{
			"root": map[string]any{"type": "all", "nodes": []any{
				map[string]any{"type": "condition", "field": "genre", "op": "is", "value": "Rock"},
			}},
			"sorts": []any{
				map[string]any{"field": "playCount", "desc": true},
				map[string]any{"field": "title"},
			},
		},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)

	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp", h.token)
	if resp.StatusCode != 501 {
		t.Fatalf("export status = %d, want 501 for a two-term sort", resp.StatusCode)
	}
	refusal := decode[Error](t, resp)
	// The dropped term, not the surviving one: naming "playCount" would
	// point at the half that maps fine.
	if !strings.Contains(refusal.Message, "title") {
		t.Fatalf("refusal does not name the dropped sort term: %q", refusal.Message)
	}
}

// A composed refusal is a list of things to fix, so it dedupes and stops.
// Ten conditions on one unsupported field are one problem, not ten, and a
// maxNSPBytes document full of them would otherwise be joined into a
// multi-megabyte error body and log line.
func TestPlaylistNspImportRefusalDedupesAndBounds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	nodes := make([]any, 0, 40)
	for i := range 40 {
		nodes = append(nodes, map[string]any{"gt": map[string]any{"bitrate": 128 + i}})
	}
	resp := h.postJSON(t, "/api/v1/playlists/nsp", map[string]any{"name": "x", "all": nodes})
	if resp.StatusCode != 400 {
		resp.Body.Close()
		t.Fatalf("import status = %d, want 400", resp.StatusCode)
	}
	msg := decode[Error](t, resp).Message
	if !strings.Contains(msg, "bitrate") {
		t.Fatalf("refusal does not name the offender: %q", msg)
	}
	// Forty identical gaps collapse to the one sentence, so nothing is
	// repeated and there is no overflow tail to add.
	if n := strings.Count(msg, "bitrate"); n != 1 {
		t.Errorf("refusal names bitrate %d times, want 1: %q", n, msg)
	}
}

// The report is what makes the partial paths an informed choice rather
// than a shrug: it names every gap without refusing, and the export that
// follows drops exactly what it named.
func TestPlaylistNspExportReportThenPartial(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	// Three gaps of three kinds - a field NSP has no name for, a second
	// sort term it cannot carry, and a limit mode with no NSP spelling -
	// beside one condition that maps cleanly and has to survive.
	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Mostly exportable", "kind": "smart",
		"rule": map[string]any{
			"root": map[string]any{"type": "all", "nodes": []any{
				map[string]any{"type": "condition", "field": "genre", "op": "is", "value": "Rock"},
				map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
			}},
			"sorts": []any{
				map[string]any{"field": "playCount", "desc": true},
				map[string]any{"field": "title"},
			},
			"limitMode": "minutes",
			"limit":     60,
		},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)

	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp/report", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d, want 200 - a report never refuses on expressiveness", resp.StatusCode)
	}
	rep := decode[NspReport](t, resp)
	if rep.Direction != "export" {
		t.Errorf("report direction = %q, want export", rep.Direction)
	}
	if rep.Gaps == nil || len(*rep.Gaps) < 2 {
		t.Fatalf("report names %v gaps, want the field and the sort term", rep.Gaps)
	}
	var kinds, fields, paths []string
	for _, g := range *rep.Gaps {
		kinds = append(kinds, string(g.Kind))
		paths = append(paths, g.Path)
		if g.Field != nil {
			fields = append(fields, *g.Field)
		}
		if g.Path == "" || g.Reason == "" {
			t.Errorf("gap %+v carries no pointer or no sentence", g)
		}
	}
	for _, want := range []string{"sort", "limit", "field"} {
		if !slices.Contains(kinds, want) {
			t.Errorf("report kinds = %v, want a %s gap among them", kinds, want)
		}
	}
	// The pointer dereferences against the rule a client holds, whose
	// condition tree is `root`. The converter's own word for it is
	// `where`, which is a member `SmartRule` does not have.
	if !slices.Contains(paths, "/root/nodes/1") {
		t.Errorf("report paths = %v, want a pointer into the rule's own shape", paths)
	}
	for _, p := range paths {
		if strings.HasPrefix(p, "/where") {
			t.Errorf("report path %q points into the converter's shape, not the rule's", p)
		}
	}
	// WaxDeck's own vocabulary, not the query engine's: the rule holds a
	// `mediaType` condition, and reporting a gap on `kind` would name a
	// field the person who built the rule has never seen.
	if !slices.Contains(fields, "mediaType") {
		t.Errorf("report fields = %v, want mediaType rather than the engine spelling", fields)
	}
	if !slices.Contains(fields, "title") {
		t.Errorf("report fields = %v, want the dropped sort term named", fields)
	}
	type coded struct{ code, field, mode string }
	var codes []coded
	for _, g := range *rep.Gaps {
		codes = append(codes, coded{g.Code, deref(g.Field), deref(g.Mode)})
	}
	for _, want := range []coded{
		{"unsupported_field", "mediaType", ""},
		{"extra_sort_term", "title", ""},
		{"limit_budget", "", "minutes"},
	} {
		if !slices.Contains(codes, want) {
			t.Errorf("report gaps = %v, want %v", codes, want)
		}
	}
	if rep.RuleHash == nil || len(*rep.RuleHash) != 16 {
		t.Errorf("export report ruleHash = %v, want 16 hex characters", rep.RuleHash)
	}
	// What the partial export keeps: the genre condition alone.
	if rep.Rule == nil {
		t.Fatal("a lossy export report carries no kept rule")
	}
	kept := rep.Rule.Root
	if kept.Nodes == nil || len(*kept.Nodes) != 1 {
		t.Fatalf("kept rule root = %+v, want the one condition that maps", kept)
	}
	if c := (*kept.Nodes)[0]; c.Field == nil || *c.Field != "genre" {
		t.Errorf("kept condition = %+v, want genre", c)
	}
	// And the sort term and the minutes budget NSP cannot say are gone.
	if rep.Rule.Sorts == nil || len(*rep.Rule.Sorts) != 1 || (*rep.Rule.Sorts)[0].Field != "playCount" {
		t.Errorf("kept sorts = %+v, want playCount alone", rep.Rule.Sorts)
	}
	if rep.Rule.LimitMode != nil && *rep.Rule.LimitMode == "minutes" {
		t.Errorf("kept limit mode = %v, want the minutes budget dropped", *rep.Rule.LimitMode)
	}

	// Strict still refuses, and names more than one of them.
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp", h.token)
	if resp.StatusCode != 501 {
		t.Fatalf("strict export status = %d, want 501", resp.StatusCode)
	}
	msg := decode[Error](t, resp).Message
	if !strings.Contains(msg, ";") {
		t.Errorf("strict refusal names one gap, not every one: %q", msg)
	}

	// The partial writes what is left, keeping the condition that maps
	// and dropping the two that do not.
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp?partial=true", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("partial export status = %d, want 200", resp.StatusCode)
	}
	raw, _ := json.Marshal(decode[map[string]any](t, resp))
	if !strings.Contains(string(raw), "Rock") {
		t.Errorf("partial export dropped the condition that maps: %s", raw)
	}
	if strings.Contains(string(raw), "mediaType") {
		t.Errorf("partial export carried a condition NSP cannot say: %s", raw)
	}
}

// The import half of the same choice. The report answers 200 for a
// document the strict import refuses, and the partial import builds the
// rule that is left.
func TestPlaylistNspImportReportThenPartial(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	doc := map[string]any{
		"name": "Half of it", "all": []any{
			map[string]any{"contains": map[string]any{"genre": "Rock"}},
			map[string]any{"gt": map[string]any{"bitrate": 320}},
		},
	}

	resp := h.postJSON(t, "/api/v1/playlists/nsp/report", doc)
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d, want 200", resp.StatusCode)
	}
	rep := decode[NspReport](t, resp)
	if rep.Direction != "import" {
		t.Errorf("report direction = %q, want import", rep.Direction)
	}
	if rep.RuleHash != nil {
		t.Errorf("an import report carries a rule hash: %+v", rep)
	}
	// What the partial import keeps, as the rule it would create.
	if rep.Rule == nil || rep.Rule.Root.Nodes == nil || len(*rep.Rule.Root.Nodes) != 1 ||
		deref((*rep.Rule.Root.Nodes)[0].Field) != "genre" {
		t.Errorf("kept rule = %+v, want the genre condition alone", rep.Rule)
	}
	if rep.Gaps == nil || len(*rep.Gaps) != 1 {
		t.Fatalf("report names %v gaps, want the one unmappable field", rep.Gaps)
	}
	gap := (*rep.Gaps)[0]
	if gap.Field == nil || *gap.Field != "bitrate" {
		t.Errorf("gap does not name bitrate: %+v", gap)
	}
	if gap.Path == "" {
		t.Errorf("gap carries no JSON pointer: %+v", gap)
	}

	// Strict refuses.
	resp = h.postJSON(t, "/api/v1/playlists/nsp", doc)
	wantStatus(t, resp, 400, "a strict import of a document with a gap")
	resp.Body.Close()

	// Partial takes it, and the playlist it creates is the surviving half.
	resp = h.postJSON(t, "/api/v1/playlists/nsp?partial=true", doc)
	if resp.StatusCode != 201 {
		t.Fatalf("partial import status = %d, want 201", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	if pl.Kind != "smart" {
		t.Fatalf("partial import made a %s playlist", pl.Kind)
	}
	rule, _ := json.Marshal(pl.Rule)
	if !strings.Contains(string(rule), "genre") {
		t.Errorf("partial import dropped the condition that maps: %s", rule)
	}
	if strings.Contains(string(rule), "bitrate") {
		t.Errorf("partial import kept a condition it has no field for: %s", rule)
	}
}

// The fields .nsp brings in read back as rule fields, so an imported rule
// is one the editor can draw and save unchanged.
func TestPlaylistNspFieldsReadBackAsRuleFields(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := h.postJSON(t, "/api/v1/playlists/nsp", map[string]any{
		"name": "Carried", "all": []any{
			map[string]any{"is": map[string]any{"filepath": "alpha.flac"}},
			map[string]any{"isMissing": map[string]any{"composer": true}},
			map[string]any{"isMissing": map[string]any{"mbz_recording_id": true}},
			map[string]any{"isNot": map[string]any{"mbz_album_id": "x"}},
			map[string]any{"isNot": map[string]any{"mbz_release_group_id": "y"}},
		},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("import status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	var fields []string
	for _, n := range *pl.Rule.Root.Nodes {
		fields = append(fields, deref(n.Field))
	}
	if want := []string{"relPath", "composer", "recordingMbid", "albumMbid", "releaseGroupMbid"}; !slices.Equal(fields, want) {
		t.Fatalf("imported fields = %v, want %v", fields, want)
	}

	resp = h.patchJSON(t, "/api/v1/playlists/"+pl.Pid, map[string]any{"rule": pl.Rule})
	wantStatus(t, resp, 200, "saving the imported rule unchanged")
	resp.Body.Close()

	// The path under the library root, not the absolute one.
	resp = h.postJSON(t, "/api/v1/playlists/preview", pl.Rule)
	if resp.StatusCode != 200 {
		t.Fatalf("preview status = %d", resp.StatusCode)
	}
	if prev := decode[PlaylistPreview](t, resp); prev.Total != 1 || prev.Items[0].Title != "Alpha Song" {
		t.Errorf("preview = %d items, want Alpha Song alone", prev.Total)
	}
}

// What the converter carries but a rule's own save would refuse or rewrite
// is a gap: an operator the field does not take, a window past the rule's
// bound, a value of the wrong type, an offset the rule cannot hold.
func TestPlaylistNspImportHoldsOnlyWhatARuleSaves(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	doc := map[string]any{"name": "Held", "offset": 5, "all": []any{
		map[string]any{"contains": map[string]any{"year": 199}},
		map[string]any{"gt": map[string]any{"title": "M"}},
		map[string]any{"inTheLast": map[string]any{"dateAdded": 105000}},
		map[string]any{"gt": map[string]any{"year": "1990"}},
		map[string]any{"contains": map[string]any{"genre": "Rock"}},
	}}
	resp := h.postJSON(t, "/api/v1/playlists/nsp/report", doc)
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d, want 200", resp.StatusCode)
	}
	rep := decode[NspReport](t, resp)
	type row struct{ code, field, op, key, path string }
	var rows []row
	for _, g := range deref2(rep.Gaps) {
		rows = append(rows, row{g.Code, deref(g.Field), deref(g.Op), deref(g.Key), g.Path})
	}
	for _, want := range []row{
		{"unsupported_operator", "year", "contains", "", "/all/0"},
		{"unsupported_operator", "title", "gt", "", "/all/1"},
		{"window_too_large", "dateAdded", "inTheLast", "", "/all/2"},
		{"value_not_numeric", "year", "gt", "", "/all/3"},
		{"unsupported_key", "", "", "offset", "/offset"},
	} {
		if !slices.Contains(rows, want) {
			t.Errorf("report gaps = %v, want %v", rows, want)
		}
	}
	if len(rows) != 5 {
		t.Errorf("report gaps = %v, want the five and nothing on genre", rows)
	}

	resp = h.postJSON(t, "/api/v1/playlists/nsp", doc)
	wantStatus(t, resp, 400, "a strict import holding what a rule cannot")
	resp.Body.Close()

	resp = h.postJSON(t, "/api/v1/playlists/nsp?partial=true", doc)
	if resp.StatusCode != 201 {
		t.Fatalf("partial import status = %d, want 201", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	if nodes := deref2(pl.Rule.Root.Nodes); len(nodes) != 1 || deref(nodes[0].Field) != "genre" {
		t.Fatalf("kept rule = %+v, want the genre condition alone", pl.Rule)
	}
	resp = h.patchJSON(t, "/api/v1/playlists/"+pl.Pid, map[string]any{"rule": pl.Rule})
	wantStatus(t, resp, 200, "saving the imported rule unchanged")
	resp.Body.Close()
}

// A document from an older WaxDeck export names the star `starred`, which
// .nsp calls `loved`, so the report names it as a field it cannot read.
func TestPlaylistNspImportReportNamesStarredAsUnsupported(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := h.postJSON(t, "/api/v1/playlists/nsp/report", map[string]any{
		"name": "Old export", "all": []any{
			map[string]any{"is": map[string]any{"starred": true}},
			map[string]any{"contains": map[string]any{"genre": "Rock"}},
		},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d, want 200", resp.StatusCode)
	}
	rep := decode[NspReport](t, resp)
	if rep.Gaps == nil || len(*rep.Gaps) != 1 {
		t.Fatalf("report gaps = %v, want the one field", rep.Gaps)
	}
	gap := (*rep.Gaps)[0]
	if gap.Code != "unsupported_field" || deref(gap.Field) != "starred" || gap.Kind != "field" {
		t.Errorf("gap = %+v, want unsupported_field naming starred", gap)
	}

	// Alone, nothing survives: no kept rule, so no partial to offer.
	resp = h.postJSON(t, "/api/v1/playlists/nsp/report", map[string]any{
		"name": "Starred", "all": []any{
			map[string]any{"is": map[string]any{"starred": true}},
		},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d, want 200", resp.StatusCode)
	}
	if rep = decode[NspReport](t, resp); rep.Rule != nil || rep.Gaps == nil || len(*rep.Gaps) != 2 {
		t.Errorf("report = %+v, want the field and the emptied group, and no kept rule", rep)
	}
}

// A playlist key of the wrong type is named as such, not as broken JSON
// in the parser's own words.
func TestPlaylistNspRefusesAMistypedPlaylistKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	for key, doc := range map[string]map[string]any{
		"`name`":   {"name": 5, "all": []any{}},
		"`public`": {"name": "x", "public": "yes", "all": []any{}},
	} {
		resp := h.postJSON(t, "/api/v1/playlists/nsp/report", doc)
		if resp.StatusCode != 400 {
			t.Fatalf("report status = %d, want 400", resp.StatusCode)
		}
		msg := decode[Error](t, resp).Message
		if strings.Contains(msg, "valid JSON") || strings.Contains(msg, "Go struct") {
			t.Errorf("refusal = %q, want the key named rather than the parse", msg)
		}
		if !strings.Contains(msg, key) {
			t.Errorf("refusal = %q, want %s named", msg, key)
		}
	}
}

// A key spelled in another case is the converter's to report, and has no
// effect: a `Public` does not share the playlist it reports.
func TestPlaylistNspCaseVariantKeysDoNotTakeEffect(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	doc := map[string]any{"name": "Quiet", "Public": true, "all": []any{
		map[string]any{"contains": map[string]any{"genre": "Rock"}},
	}}
	resp := h.postJSON(t, "/api/v1/playlists/nsp/report", doc)
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d, want 200", resp.StatusCode)
	}
	if rep := decode[NspReport](t, resp); rep.Gaps == nil || deref((*rep.Gaps)[0].Key) != "Public" {
		t.Errorf("report = %+v, want Public named as a key it cannot read", rep)
	}
	resp = h.postJSON(t, "/api/v1/playlists/nsp?partial=true", doc)
	if resp.StatusCode != 201 {
		t.Fatalf("partial import status = %d, want 201", resp.StatusCode)
	}
	if pl := decode[Playlist](t, resp); pl.Visibility != "private" {
		t.Errorf("visibility = %q, want private: the key it reported took effect", pl.Visibility)
	}
}

// A gap about a top-level key names the key, not a field.
func TestPlaylistNspImportReportNamesAnUnsupportedKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := h.postJSON(t, "/api/v1/playlists/nsp/report", map[string]any{
		"name": "Ten percent", "limitPercent": 10, "all": []any{
			map[string]any{"contains": map[string]any{"genre": "Rock"}},
		},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d, want 200", resp.StatusCode)
	}
	rep := decode[NspReport](t, resp)
	if rep.Gaps == nil || len(*rep.Gaps) != 1 {
		t.Fatalf("report gaps = %v, want the one key", rep.Gaps)
	}
	if gap := (*rep.Gaps)[0]; gap.Code != "unsupported_key" || deref(gap.Key) != "limitPercent" || gap.Field != nil {
		t.Errorf("gap = %+v, want unsupported_key naming limitPercent", gap)
	}
}

// Both partial paths still refuse when nothing survives: a rule with
// every condition dropped is not a smaller version of what was asked
// for, it is the whole library.
func TestPlaylistNspPartialRefusesAnEmptyResult(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := h.postJSON(t, "/api/v1/playlists/nsp?partial=true", map[string]any{
		"name": "Nothing survives", "all": []any{
			map[string]any{"gt": map[string]any{"bitrate": 320}},
		},
	})
	wantStatus(t, resp, 400, "a partial import with nothing left")
	resp.Body.Close()

	resp = h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Music only, partial", "kind": "smart",
		"rule": map[string]any{"root": map[string]any{"type": "all", "nodes": []any{
			map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
		}}},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp?partial=true", h.token)
	wantStatus(t, resp, 501, "a partial export with nothing left")
	resp.Body.Close()

	// The report still answers, with the loss and no kept rule.
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp/report", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d, want 200", resp.StatusCode)
	}
	rep := decode[NspReport](t, resp)
	if rep.Gaps == nil || len(*rep.Gaps) == 0 {
		t.Fatalf("report = %+v, want the gap named", rep)
	}
	if rep.Rule != nil {
		t.Errorf("report keeps %+v of a rule nothing survives", *rep.Rule)
	}
}

// A static playlist has no rule, which is the one thing the export
// report can refuse for.
func TestPlaylistNspExportReportRefusesAStaticPlaylist(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{"name": "Static report", "kind": "static"})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp/report", h.token)
	wantStatus(t, resp, 501, "an NSP export report for a static playlist")
	resp.Body.Close()
}

// A lossless rule reports nothing, which is what lets a client skip the
// dialog and hand back the document.
func TestPlaylistNspExportReportIsEmptyWhenNothingIsLost(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Fully exportable", "kind": "smart",
		"rule": map[string]any{"root": map[string]any{"type": "all", "nodes": []any{
			map[string]any{"type": "condition", "field": "genre", "op": "is", "value": "Rock"},
		}}},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)

	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp/report", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d", resp.StatusCode)
	}
	rep := decode[NspReport](t, resp)
	if rep.Gaps != nil || rep.Notes != nil {
		t.Fatalf("a lossless rule reports %+v", rep)
	}
	if rep.Rule != nil {
		t.Errorf("a lossless report carries a kept rule %+v", *rep.Rule)
	}
	if rep.RuleHash == nil {
		t.Error("a lossless export report carries no ruleHash")
	}
}

// The export is refused when the rule changed after its report was read,
// so a dialog cannot accept one loss and export another.
func TestPlaylistNspExportRefusesAStaleReport(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	rule := func(genre string) map[string]any {
		return map[string]any{"root": map[string]any{"type": "all", "nodes": []any{
			map[string]any{"type": "condition", "field": "genre", "op": "is", "value": genre},
			map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
		}}}
	}
	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Edited under the dialog", "kind": "smart", "rule": rule("Rock"),
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	report := func() string {
		t.Helper()
		resp := get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp/report", h.token)
		if resp.StatusCode != 200 {
			t.Fatalf("report status = %d, want 200", resp.StatusCode)
		}
		rep := decode[NspReport](t, resp)
		if rep.RuleHash == nil {
			t.Fatal("export report carries no ruleHash")
		}
		return *rep.RuleHash
	}
	read := report()
	if again := report(); again != read {
		t.Fatalf("an unchanged rule hashed %q then %q", read, again)
	}

	resp = h.patchJSON(t, "/api/v1/playlists/"+pl.Pid, map[string]any{"rule": rule("Jazz")})
	wantStatus(t, resp, 200, "rule edit")
	resp.Body.Close()

	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp?partial=true&ruleHash="+read, h.token)
	if resp.StatusCode != 409 {
		resp.Body.Close()
		t.Fatalf("export against a stale report = %d, want 409", resp.StatusCode)
	}
	if code := decode[Error](t, resp).Code; code != "conflict" {
		t.Errorf("stale export code = %q, want conflict", code)
	}

	fresh := report()
	if fresh == read {
		t.Fatalf("an edited rule kept its hash %q", read)
	}
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp?partial=true&ruleHash="+fresh, h.token)
	wantStatus(t, resp, 200, "export against a fresh report")
	resp.Body.Close()
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp?partial=true", h.token)
	wantStatus(t, resp, 200, "export without a hash")
	resp.Body.Close()

	// A hash no report ever gave is the request's fault, not a changed rule.
	for _, bad := range []string{"NOTAHASH", strings.ToUpper(fresh)} {
		resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp?partial=true&ruleHash="+bad, h.token)
		wantStatus(t, resp, 400, "export with the hash "+bad)
	}
}

// albumArtist is a field .nsp genuinely carries, and it has to survive
// both directions. WaxDeck stores the engine spelling `album_artist`
// while the document spells it `albumartist`; the query engine accepts
// both as one field, so nothing about evaluation says which is
// canonical, and only the round trip does. The converter's reverse map
// is widened over the engine's alias table, so no spelling WaxDeck
// stores exports as a gap on a field .nsp carries perfectly well.
func TestPlaylistNspCarriesAlbumArtistBothWays(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "By album artist", "kind": "smart",
		"rule": map[string]any{
			"root": map[string]any{"type": "all", "nodes": []any{
				map[string]any{"type": "condition", "field": "albumArtist", "op": "is", "value": "Nightjar"},
			}},
			"sorts": []any{map[string]any{"field": "albumArtist"}},
		},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)

	// Nothing is lost, so the report is empty and the strict export runs.
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp/report", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d", resp.StatusCode)
	}
	if rep := decode[NspReport](t, resp); rep.Gaps != nil {
		t.Fatalf("albumArtist reported as unexportable: %+v", *rep.Gaps)
	}

	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("export status = %d, want 200", resp.StatusCode)
	}
	doc := decode[map[string]any](t, resp)
	raw, _ := json.Marshal(doc)
	if !strings.Contains(string(raw), "albumartist") {
		t.Fatalf("export dropped the album artist: %s", raw)
	}

	// And back in, as a field the rule editor can name. A rule carrying
	// the engine spelling instead is one the editor draws as
	// "Albumartist" and a later PATCH refuses.
	resp = h.postJSON(t, "/api/v1/playlists/nsp?name=Round+Trip", doc)
	if resp.StatusCode != 201 {
		t.Fatalf("re-import status = %d", resp.StatusCode)
	}
	back := decode[Playlist](t, resp)
	rule, _ := json.Marshal(back.Rule)
	if !strings.Contains(string(rule), `"albumArtist"`) {
		t.Fatalf("import named the field in the engine's spelling: %s", rule)
	}
}

// A report is a list of things to fix, so it dedupes and stops for the
// same reason the refusal beside it does: a maxNSPBytes document holding
// tens of thousands of clauses against one unsupported field is one
// problem, and a client draws a row per entry.
func TestPlaylistNspImportReportDedupesAndBounds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	nodes := make([]any, 0, 200)
	for i := range 200 {
		nodes = append(nodes, map[string]any{"gt": map[string]any{"bitrate": 128 + i}})
	}
	resp := h.postJSON(t, "/api/v1/playlists/nsp/report", map[string]any{"name": "x", "all": nodes})
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d", resp.StatusCode)
	}
	rep := decode[NspReport](t, resp)
	// One sentence per distinct problem, plus whatever the converter says
	// about the group they all sat in - never one per clause.
	if rep.Gaps == nil || len(*rep.Gaps) > 3 {
		t.Fatalf("200 clauses against one field reported as %v gaps", rep.Gaps)
	}
	if n := countGapsNaming(*rep.Gaps, "bitrate"); n != 1 {
		t.Errorf("bitrate reported %d times, want once", n)
	}

	// Distinct problems are still distinct, up to the cap. bpm rides
	// along as the control: the converter imports it now, so a document
	// mixing it with unsupported fields must leave it out of the report
	// rather than counting it as a gap.
	nodes = nodes[:0]
	for _, field := range []string{"bitrate", "size", "bpm", "channels"} {
		nodes = append(nodes, map[string]any{"gt": map[string]any{field: 1}})
	}
	resp = h.postJSON(t, "/api/v1/playlists/nsp/report", map[string]any{"name": "x", "all": nodes})
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d", resp.StatusCode)
	}
	rep = decode[NspReport](t, resp)
	for _, field := range []string{"bitrate", "size", "channels"} {
		if countGapsNaming(*rep.Gaps, field) != 1 {
			t.Errorf("%s is not reported once in %v", field, *rep.Gaps)
		}
	}
	if n := countGapsNaming(*rep.Gaps, "bpm"); n != 0 {
		t.Errorf("bpm reported as a gap %d times; it imports now", n)
	}
	if rep.Truncated != nil {
		t.Errorf("a report of %d gaps says it was truncated", len(*rep.Gaps))
	}

	// Past the cap, the report says there is more than it lists.
	nodes = nodes[:0]
	for i := range 15 {
		nodes = append(nodes, map[string]any{"is": map[string]any{fmt.Sprintf("field%d", i): 1}})
	}
	resp = h.postJSON(t, "/api/v1/playlists/nsp/report", map[string]any{"name": "x", "all": nodes})
	if resp.StatusCode != 200 {
		t.Fatalf("report status = %d", resp.StatusCode)
	}
	if rep = decode[NspReport](t, resp); len(deref2(rep.Gaps)) != 12 || rep.Truncated == nil || !*rep.Truncated {
		t.Errorf("report = %d gaps, truncated %v; want 12 and truncated", len(deref2(rep.Gaps)), rep.Truncated)
	}
}

// countGapsNaming counts the gaps naming one field, which is what a
// dedupe is about: the same problem twice is one row.
func countGapsNaming(gaps []NspGap, field string) int {
	n := 0
	for _, g := range gaps {
		if deref(g.Field) == field {
			n++
		}
	}
	return n
}

// A refusal answers WaxBin's sentence, never its error type's rendering
// of it: `waxerr.Error()` prefixes the operation, which is a package
// path and an internal name.
func TestPlaylistNspRefusalsCarryNoInternalNames(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	// The partial import's own refusal, which is the one path that does
	// not go through the composed message.
	resp := h.postJSON(t, "/api/v1/playlists/nsp?partial=true", map[string]any{
		"name": "Nothing left", "all": []any{
			map[string]any{"gt": map[string]any{"bitrate": 320}},
		},
	})
	if resp.StatusCode != 400 {
		resp.Body.Close()
		t.Fatalf("partial import status = %d, want 400", resp.StatusCode)
	}
	msg := decode[Error](t, resp).Message
	if strings.Contains(msg, "playlist.nsp:") {
		t.Errorf("refusal names the converter's package path: %q", msg)
	}
	if !strings.Contains(msg, "nothing in this document") {
		t.Errorf("refusal lost WaxBin's own sentence: %q", msg)
	}

	// And the partial export's.
	resp = h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Nothing left either", "kind": "smart",
		"rule": map[string]any{"root": map[string]any{"type": "all", "nodes": []any{
			map[string]any{"type": "condition", "field": "mediaType", "op": "is", "value": "music"},
		}}},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp?partial=true", h.token)
	if resp.StatusCode != 501 {
		resp.Body.Close()
		t.Fatalf("partial export status = %d, want 501", resp.StatusCode)
	}
	msg = decode[Error](t, resp).Message
	if strings.Contains(msg, "playlist.nsp:") {
		t.Errorf("refusal names the converter's package path: %q", msg)
	}
	if !strings.Contains(msg, "nothing in this rule") {
		t.Errorf("refusal lost WaxBin's own sentence: %q", msg)
	}
}

// `starred isNot` is the one rule shape where WaxDeck's own lowering and
// the .nsp converter's could disagree without anybody noticing. The
// converter turns the document's boolean into the 0/1 the column holds;
// WaxDeck's editor lowers "false" to the same 0 by its own route. If the
// two ever drifted, an editor-authored rule and an imported one would
// select different tracks while reading identically, so the round trip is
// what has to be asserted rather than the operator list.
func TestPlaylistNspCarriesStarredIsNot(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Not starred", "kind": "smart",
		"rule": map[string]any{
			"root": map[string]any{"type": "all", "nodes": []any{
				map[string]any{"field": "starred", "op": "isNot", "type": "condition", "value": "true"},
			}},
		},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d, want 201; the editor refuses an operator the importer accepts", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	authored, _ := json.Marshal(pl.Rule)

	// Out as a document, under the name .nsp gives the flag and with the
	// boolean .nsp spells rather than the 0/1 the column holds.
	resp = get(t, h.ts, "/api/v1/playlists/"+pl.Pid+"/nsp", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("export status = %d, want 200", resp.StatusCode)
	}
	doc := decode[map[string]any](t, resp)
	raw, _ := json.Marshal(doc)
	if !strings.Contains(string(raw), `"isNot":{"loved":true}`) {
		t.Fatalf("export did not carry starred isNot as loved, a boolean: %s", raw)
	}

	// And back, to the same rule. Not just the same shape: the same
	// lowered value, which is the half a second conversion could break.
	resp = h.postJSON(t, "/api/v1/playlists/nsp?name=Back+Again", doc)
	if resp.StatusCode != 201 {
		t.Fatalf("re-import status = %d", resp.StatusCode)
	}
	back := decode[Playlist](t, resp)
	imported, _ := json.Marshal(back.Rule)
	if string(imported) != string(authored) {
		t.Fatalf("round trip changed the rule:\n authored %s\n imported %s", authored, imported)
	}
}

// deref2 reads an optional list, empty when absent.
func deref2[T any](p *[]T) []T {
	if p == nil {
		return nil
	}
	return *p
}

// Removals by listing index take exactly the rows named, since every
// change keeps positions contiguous, and a stale itemPid is a conflict.
// The duplicate is its own entry, as a static list allows.
func TestPlaylistRemoveAtSequence(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	a, b, c, d := items.Items[0].Pid, items.Items[1].Pid, items.Items[2].Pid, items.Items[3].Pid
	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Five", "kind": "static", "itemPids": []string{a, b, c, d, a},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	base := "/api/v1/playlists/" + pl.Pid + "/items/"
	remove := func(path string) *http.Response {
		t.Helper()
		return h.deleteReq(t, base+path)
	}
	listing := func(want ...string) {
		t.Helper()
		entries := playlistItems(t, h, h.token, pl.Pid)
		if !samePids(entryPids(entries), want) {
			t.Fatalf("members = %v, want %v", entryPids(entries), want)
		}
		for i, e := range entries {
			if e.Position == nil || *e.Position != i {
				t.Fatalf("entry %d position = %v, want %d", i, e.Position, i)
			}
		}
	}

	wantStatus(t, remove("0?itemPid="+a), 204, "remove 0")
	listing(b, c, d, a)
	wantStatus(t, remove("1?itemPid="+c), 204, "remove 1")
	listing(b, d, a)
	wantStatus(t, remove("0?itemPid="+b), 204, "remove 0 again")
	listing(d, a)

	// The client's listing went stale: index 0 holds d now.
	resp = remove("0?itemPid=" + a)
	if resp.StatusCode != 409 {
		t.Fatalf("stale itemPid status = %d, want 409", resp.StatusCode)
	}
	if e := decode[Error](t, resp); e.Code != "conflict" || !strings.Contains(e.Message, "refetch") {
		t.Fatalf("stale itemPid answer = %+v", e)
	}
	listing(d, a)
	// Stale and shorter: the row the client saw is past the end now.
	resp = remove("3?itemPid=" + d)
	if resp.StatusCode != 409 {
		t.Fatalf("stale past-the-end status = %d, want 409", resp.StatusCode)
	}
	resp.Body.Close()

	resp = remove("7")
	if resp.StatusCode != 404 {
		t.Fatalf("past-the-end status = %d, want 404", resp.StatusCode)
	}
	if e := decode[Error](t, resp); !strings.Contains(e.Message, "position 7") {
		t.Fatalf("past-the-end message = %q", e.Message)
	}
	resp = remove("-1")
	if resp.StatusCode != 400 {
		t.Fatalf("negative position status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	resp = remove("0?itemPid=not-a-pid")
	if resp.StatusCode != 400 {
		t.Fatalf("malformed itemPid status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	listing(d, a)
}

// A member the caller cannot see keeps its slot, so the listing shows a
// gap and the position it shows is still the one to remove by.
func TestPlaylistRemoveAtAcrossAHiddenMember(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	a, b, c, d := items.Items[0].Pid, items.Items[1].Pid, items.Items[2].Pid, items.Items[3].Pid
	resp := h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Gap", "kind": "static", "itemPids": []string{a, b, c, d},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	pl := decode[Playlist](t, resp)
	wantStatus(t, h.postJSON(t, "/api/v1/library/items/delete", map[string]any{
		"pids": []string{b}, "mode": "trash",
	}), 200, "trash b")

	positions := func() map[string]int {
		t.Helper()
		out := map[string]int{}
		for _, e := range playlistItems(t, h, h.token, pl.Pid) {
			out[e.Item.Pid] = *e.Position
		}
		return out
	}
	shown := positions()
	if len(shown) != 3 || shown[a] != 0 || shown[c] != 2 || shown[d] != 3 {
		t.Fatalf("positions around the hidden member = %v", shown)
	}
	wantStatus(t, h.deleteReq(t, fmt.Sprintf("/api/v1/playlists/%s/items/%d?itemPid=%s", pl.Pid, shown[c], c)),
		204, "remove c by its shown position")
	shown = positions()
	if len(shown) != 2 || shown[a] != 0 || shown[d] != 2 {
		t.Fatalf("positions after the removal = %v, want a at 0 and d at 2", shown)
	}
}
