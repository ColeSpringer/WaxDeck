package api

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// A download asked to make a playlist answers with it in its summary, says
// in the end what it held already and what the source would not deliver,
// and the playlist fills in the source's order.
func TestAnAcquisitionMakesAPlaylist(t *testing.T) {
	t.Parallel()
	src := &fakeSyncSource{playlistURL: "https://tube.example/playlist?list=PLsync", title: "Sync Tapes"}
	entries := syncFixtureEntries(t, t.TempDir(), 3)
	entries[1].unavailable = true
	src.setEntries(entries[0])
	h := syncHarness(t, src)
	acquire := func(body map[string]any) ToolTask {
		t.Helper()
		body["url"], body["mediaType"] = src.playlistURL, "music"
		queued := decodeStatus[ToolTask](t, h.postJSON(t, "/api/v1/acquisitions", body), 202, "acquire")
		drainTools(t, h)
		done := decode[ToolTask](t, get(t, h.ts, "/api/v1/tools/tasks/"+queued.Id, h.token))
		if done.State != "done" || queued.Summary == nil || done.Summary == nil {
			t.Fatalf("task = %+v, want it done with a summary", done)
		}
		if (*queued.Summary)["playlistPid"] != (*done.Summary)["playlistPid"] {
			t.Errorf("queued with %v, done with %v", *queued.Summary, *done.Summary)
		}
		return done
	}
	plain := *acquire(map[string]any{}).Summary
	for _, key := range []string{"playlistPid", "known", "skipped"} {
		if v, there := plain[key]; there {
			t.Errorf("a plain download's summary carries %s = %v", key, v)
		}
	}

	src.setEntries(entries...)
	sum := *acquire(map[string]any{"playlistCopy": map[string]any{"name": "My Tapes", "sync": false}}).Summary
	pid, _ := sum["playlistPid"].(string)
	skipped, _ := sum["skipped"].([]any)
	if !strings.HasPrefix(pid, "pl-") || sum["known"] != float64(1) || !slices.Equal(skipped, []any{entries[1].title}) {
		t.Fatalf("summary = %v, want the playlist, one held and one skipped", sum)
	}
	h.svc.Playlists.FillDuePlaylistCopies(context.Background())
	pl := decodeStatus[Playlist](t, get(t, h.ts, "/api/v1/playlists/"+pid, h.token), 200, "read playlist")
	if pl.Name != "My Tapes" || pl.ItemCount == nil || *pl.ItemCount != 2 {
		t.Errorf("playlist = %+v, want both tracks under the name given", pl)
	}
	wantStatus(t, get(t, h.ts, "/api/v1/playlists/"+pid+"/source", h.token), 404, "a copy's source")

	synced := *acquire(map[string]any{"playlistCopy": map[string]any{"sync": true}}).Summary
	pid, _ = synced["playlistPid"].(string)
	b := getSource(t, h, pid)
	if b.Mode != "mirror" || b.IntervalHours == nil || *b.IntervalHours != 6 || b.Url == nil || *b.Url != src.playlistURL {
		t.Errorf("binding = %+v, want a mirror of the link every six hours", b)
	}
}

// A playlist that cannot be made is the request's fault, and nothing is
// left of it.
func TestAnAcquisitionRefusesAPlaylistItCannotMake(t *testing.T) {
	t.Parallel()
	src := &fakeSyncSource{playlistURL: "https://tube.example/playlist?list=PLsync", videoCount: 1500}
	h := syncHarness(t, src)
	for name, tc := range map[string]struct {
		body   map[string]any
		reason string
	}{
		"an audiobook":     {map[string]any{"url": src.playlistURL, "mediaType": "audiobook", "playlistCopy": map[string]any{"name": "Mine", "sync": false}}, ""},
		"a video":          {map[string]any{"url": "https://tube.example/watch?v=one", "mediaType": "music", "playlistCopy": map[string]any{"name": "Mine", "sync": false}}, ""},
		"no name anywhere": {map[string]any{"url": src.playlistURL, "mediaType": "music", "playlistCopy": map[string]any{"sync": false}}, ""},
		"a sync too long":  {map[string]any{"url": src.playlistURL, "mediaType": "music", "playlistCopy": map[string]any{"name": "Mine", "sync": true}}, "list-too-long"},
	} {
		e := decodeStatus[Error](t, h.postJSON(t, "/api/v1/acquisitions", tc.body), 400, name)
		reason := ""
		if e.Params != nil {
			reason = (*e.Params)["reason"]
		}
		if e.Code != "invalid-request" || reason != tc.reason || e.Message == "" {
			t.Errorf("%s answered %+v, want invalid-request for %q", name, e, tc.reason)
		}
	}
	page := decodeStatus[PlaylistPage](t, get(t, h.ts, "/api/v1/playlists", h.token), 200, "list playlists")
	for _, pl := range page.Playlists {
		if pl.Name == "Mine" {
			t.Errorf("a refused request left %+v", pl)
		}
	}
}
