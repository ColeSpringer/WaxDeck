package api

import (
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

// A stopped queue answers what it was built from, however it got there,
// and the picture that draws it.
func TestPlaybackSessionHistoryNamesItsSource(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	music := decode[ItemPage](t, get(t, h.ts, "/api/v1/library/items?mediaType=music", h.token)).Items
	pids := []string{music[0].Pid, music[1].Pid}
	album := deref(music[0].AlbumPid)
	if album == "" {
		t.Fatal("the first track has no album")
	}
	wantStatus(t, metadataPutBytes(t, h.ts, "/api/v1/items/"+pids[1]+"/artwork", h.token, tinyPNG(t)), 200, "set front")

	player := dialWS(t, h, loginAs(t, h.ts, "admin", testPassword).Token)
	endpointID := player.register("Laptop")
	stopped := func() []PlaybackSessionHistoryEntry {
		t.Helper()
		var live PlaybackSessionList
		pGet(t, h, "/api/v1/player/sessions", h.token, &live)
		for _, s := range live.Sessions {
			wantStatus(t, h.deleteReq(t, "/api/v1/player/sessions/"+s.Id), 204, "end the session")
		}
		var out PlaybackSessionHistoryList
		pGet(t, h, "/api/v1/player/sessions/history", h.token, &out)
		return out.Sessions
	}

	player.send(map[string]any{
		"type": "session-report", "playing": false, "positionMs": 500, "index": 1, "itemPids": pids,
		"source": map[string]any{"kind": "album", "label": strings.Repeat("\u00e9", 300), "pid": album, "rolling": true},
	})
	player.expect("session")
	got := stopped()
	if len(got) != 1 || got[0].Source == nil {
		t.Fatalf("history = %+v, want one queue with a source", got)
	}
	src := got[0].Source
	if src.Kind != "album" || deref(src.Pid) != album || deref(src.Label) != strings.Repeat("\u00e9", 256) {
		t.Errorf("source = %s %q %q, want the album, its label cut to 256 characters", src.Kind, deref(src.Pid), deref(src.Label))
	}
	if art := deref(got[0].ArtUrl); !strings.Contains(art, "/art?v=") {
		t.Errorf("artUrl = %q, want a versioned cover", art)
	}

	st := newEndpointState()
	player.pumpEndpoint(t, st)
	pPost(t, h, "/api/v1/player/sessions", h.token, map[string]any{
		"endpointId": endpointID, "itemPids": pids, "play": false,
		"source": map[string]any{"kind": "library"},
	}, http.StatusCreated, nil)
	got = stopped()
	if len(got) != 2 || got[0].Source == nil || got[0].Source.Kind != "library" || got[0].Source.Label != nil || got[0].Source.Pid != nil {
		t.Errorf("history = %+v, want the library first, by its kind alone", got)
	}
}

func TestAQueueSourceIsBounded(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("\u97f3", 400)
	got := queueSource(&PlaybackQueueSource{Kind: long, Label: &long, Pid: &long})
	for name, c := range map[string]struct {
		got  string
		want int
	}{"kind": {got.Kind, 32}, "label": {got.Label, 256}, "pid": {got.PID, 64}} {
		if n := utf8.RuneCountInString(c.got); n != c.want || !utf8.ValidString(c.got) {
			t.Errorf("%s is %d characters, want %d", name, n, c.want)
		}
	}
	for _, none := range []*PlaybackQueueSource{nil, {}, {Label: &long}} {
		if got := queueSource(none); got != nil {
			t.Errorf("queueSource(%+v) = %+v, want none", none, got)
		}
	}
}

// A report whose queue is an empty list says the queue is gone, and one
// without a list says nothing about it.
func TestAReportOfAnEmptyQueueEndsTheSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	pid := h.items(t, "").Items[0].Pid
	token := loginAs(t, h.ts, "admin", testPassword).Token
	player := dialWS(t, h, token)
	player.register("Laptop")
	report := map[string]any{"type": "session-report", "playing": false, "positionMs": 500, "index": 0, "itemPids": []string{pid}}
	player.send(report)
	player.expect("session")
	live := func() int {
		t.Helper()
		var got PlaybackSessionList
		pGet(t, h, "/api/v1/player/sessions", token, &got)
		return len(got.Sessions)
	}
	// Each frame is handled before the next, so a pong is after it.
	handled := func() {
		player.send(map[string]any{"type": "ping", "t": 1})
		player.expect("pong")
	}
	delete(report, "itemPids")
	report["positionMs"] = 900
	player.send(report)
	handled()
	if n := live(); n != 1 {
		t.Fatalf("%d sessions after a report without a queue, want the one", n)
	}
	report["itemPids"] = []string{}
	player.send(report)
	handled()
	if n := live(); n != 0 {
		t.Errorf("%d sessions after the queue was cleared, want none", n)
	}
	var got PlaybackSessionHistoryList
	pGet(t, h, "/api/v1/player/sessions/history", token, &got)
	if len(got.Sessions) != 1 || got.Sessions[0].PositionMs != 900 {
		t.Errorf("history = %+v, want the queue where it stood", got.Sessions)
	}
}
