package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/bridge/flow"
	"github.com/colespringer/waxdeck/server/internal/connect"
)

// A track shared from a library the engine does not take, for a name it
// refuses, plays on the share link as it does with the engine away: the
// original file, directly.
func TestASharedTrackFromALibraryTheEngineRefusedPlaysTheOriginal(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dir := t.TempDir()
	paths, err := fixtures.Generate(dir, fixtures.Spec{
		Name: "kids", Codec: fixtures.CodecMP3, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": "Kids Song", "ARTIST": "Kids Band"},
	})
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	decodeStatus[Library](t, h.postJSON(t, "/api/v1/libraries", map[string]any{
		"name": "Music: Kids", "path": dir,
	}), 201, "a library named with a colon")
	pid := ""
	for deadline := time.Now().Add(time.Minute); pid == ""; time.Sleep(50 * time.Millisecond) {
		for _, it := range h.items(t, "?mediaType=music").Items {
			if it.Title == "Kids Song" {
				pid = it.Pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the new library's track was never cataloged")
		}
	}
	share := shareOf(t, h, pid, nil)
	resp, body := anon(t, h, http.MethodGet, share.Url+"/stream?i=0", "")
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, original) {
		t.Fatalf("the shared track = %d with %d bytes (%.80q), want 200 with the original's %d",
			resp.StatusCode, len(body), body, len(original))
	}
}

// boxSets adds a library named with a colon, which the engine refuses,
// holding an mp3 track and a FLAC image its CUE sheet carves in two, and
// returns the track's pid and the second carved track's.
func boxSets(t *testing.T, h *harness) (track, window string) {
	t.Helper()
	return boxSetsNamed(t, h, "Classical: Box Sets")
}

// boxSetsNamed is boxSets under the given library name.
func boxSetsNamed(t *testing.T, h *harness, name string) (track, window string) {
	t.Helper()
	dir := t.TempDir()
	if _, err := fixtures.Generate(dir, fixtures.Spec{
		Name: "notes", Codec: fixtures.CodecMP3, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": "Box Notes", "ARTIST": "Box Band"},
	}); err != nil {
		t.Fatal(err)
	}
	paths, err := fixtures.Generate(dir, fixtures.Spec{
		Name: "image", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": "Box Image", "ARTIST": "Box Band"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cue := fmt.Sprintf("PERFORMER \"Box Band\"\nTITLE \"Box Set\"\nFILE %q WAVE\n"+
		"  TRACK 01 AUDIO\n    TITLE \"Box One\"\n    INDEX 01 00:00:00\n"+
		"  TRACK 02 AUDIO\n    TITLE \"Box Two\"\n    INDEX 01 00:01:00\n",
		filepath.Base(paths[0]))
	if err := os.WriteFile(filepath.Join(dir, "image.cue"), []byte(cue), 0o644); err != nil {
		t.Fatal(err)
	}
	decodeStatus[Library](t, h.postJSON(t, "/api/v1/libraries", map[string]any{
		"name": name, "path": dir,
	}), 201, "a library named "+name)
	// Offered to the bridge as the server's own wiring does (the harness
	// leaves the service unwired to it); a name it cannot take is refused.
	_ = h.bridge.SyncRoot(context.Background(), name, dir)
	for deadline := time.Now().Add(time.Minute); track == "" || window == ""; time.Sleep(50 * time.Millisecond) {
		for _, it := range h.items(t, "?mediaType=music&limit=50").Items {
			switch it.Title {
			case "Box Notes":
				track = it.Pid
			case "Box Two":
				window = it.Pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the new library's tracks were never cataloged")
		}
	}
	if !h.bridge.Up() {
		t.Fatal("the engine is not up")
	}
	return track, window
}

// A CUE-carved track in a library the engine refused for its name plays
// as it does with the engine away: the whole backing file with its span,
// directly, though the engine is up.
func TestACarvedTrackFromALibraryTheEngineRefusedPlaysItsSpanDirectly(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, window := boxSets(t, h)
	pi := decode[PlayInfo](t, get(t, h.ts, "/api/v1/items/"+window+"/play-info", h.token))
	if !strings.HasPrefix(pi.Url, "/media/download?") || pi.SpanStartMs == nil || *pi.SpanStartMs != 1000 {
		t.Fatalf("play-info = %+v, want the backing file directly with its span from 1000", pi)
	}
	if got := statusOf(t, h, pi.Url); got != http.StatusOK {
		t.Fatalf("fetching the carved track's backing file = %d, want 200", got)
	}
}

// What needs the engine for an item in such a library is refused for
// good, in words that say so rather than the outage's "right now": a
// Subsonic resume by timeOffset, the jukebox's WAV, a carved track for a
// renderer.
func TestALibraryTheEngineRefusedIsRefusedWhatNeedsTheEngineForGood(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	track, window := boxSets(t, h)
	const why = "this library's name keeps it off the streaming engine"

	secret := newSubsonicSecret(t, h)
	env := subsonicGet(t, h, "stream", secret, "&id="+track+"&timeOffset=1")
	if env.Status != "failed" || env.Error == nil ||
		!strings.Contains(env.Error.Message, why) || strings.Contains(env.Error.Message, "right now") {
		t.Fatalf("a Subsonic resume part way in = %+v, want a refusal saying %q", env.Error, why)
	}

	user := adminUserID(t, h)
	for _, tc := range []struct {
		what, pid, kind string
	}{
		{"a track for the jukebox", track, connect.KindJukebox},
		{"a window for a renderer", window, connect.KindDLNA},
	} {
		_, err := castResolver(h).StreamItems(context.Background(), user,
			[]connect.QueueEntry{{PID: tc.pid, DurationMS: 30_000}},
			connect.EndpointTarget{Kind: tc.kind}, "", time.Hour)
		var inv connect.InvalidError
		if !errors.As(err, &inv) || inv.Code != "feature-unavailable" ||
			inv.Params["feature"] == flow.FeatureStreamingEngine || inv.Params["pid"] != tc.pid ||
			!strings.Contains(inv.Msg, why) || strings.Contains(inv.Msg, "right now") {
			t.Errorf("%s: err = %#v, want a lasting refusal saying %q", tc.what, err, why)
		}
	}
}

// A carved track shared from a library the engine refused for its name
// can never play on the link, for the engine never takes that library
// and the whole image would be the wrong audio: with the engine up the
// stream says so for good, with no wait to retry, and with it away the
// outage's wait.
func TestASharedCarvedTrackFromALibraryTheEngineRefusedIsRefusedForGood(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, window := boxSets(t, h)
	share := shareOf(t, h, window, nil)

	resp, body := anon(t, h, http.MethodGet, share.Url+"/stream?i=0", "")
	if resp.StatusCode != http.StatusNotImplemented || resp.Header.Get("Retry-After") != "" ||
		!strings.Contains(string(body), flow.NameRefused) || strings.Contains(string(body), "right now") {
		t.Fatalf("the carved track with the engine up = %d, Retry-After %q (%s), want 501 saying %q",
			resp.StatusCode, resp.Header.Get("Retry-After"), body, flow.NameRefused)
	}

	takeEngineAway(t, h)
	resp, body = anon(t, h, http.MethodGet, share.Url+"/stream?i=0", "")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "15" {
		t.Fatalf("the carved track with the engine away = %d, Retry-After %q (%s), want the outage's 503 with 15",
			resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
}

// A library the engine left unmapped for another cause than its name (a
// reload it refused, which a later one may take) is refused what needs
// the engine in the outage's words, with a retry: a Subsonic resume by
// timeOffset, the jukebox's WAV, a carved track for a renderer, and a
// carved track on a share link.
func TestALibraryUnmappedForAnotherCauseIsRefusedAsAWait(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	track, window := boxSetsNamed(t, h, "Box Sets")
	// What a refused reload leaves: the root out of the bridge's table.
	if err := h.bridge.RemoveRoot(context.Background(), "Box Sets"); err != nil {
		t.Fatal(err)
	}
	const away = "right now"

	secret := newSubsonicSecret(t, h)
	env := subsonicGet(t, h, "stream", secret, "&id="+track+"&timeOffset=1")
	if env.Status != "failed" || env.Error == nil ||
		!strings.Contains(env.Error.Message, away) || strings.Contains(env.Error.Message, flow.NameRefused) {
		t.Errorf("a Subsonic resume part way in = %+v, want the outage's words", env.Error)
	}

	user := adminUserID(t, h)
	for _, tc := range []struct {
		what, pid, kind string
	}{
		{"a track for the jukebox", track, connect.KindJukebox},
		{"a window for a renderer", window, connect.KindDLNA},
	} {
		_, err := castResolver(h).StreamItems(context.Background(), user,
			[]connect.QueueEntry{{PID: tc.pid, DurationMS: 30_000}},
			connect.EndpointTarget{Kind: tc.kind}, "", time.Hour)
		var inv connect.InvalidError
		if !errors.As(err, &inv) || inv.Code != "feature-unavailable" ||
			inv.Params["feature"] != flow.FeatureStreamingEngine || inv.Params["pid"] != tc.pid ||
			!strings.Contains(inv.Msg, away) || strings.Contains(inv.Msg, flow.NameRefused) {
			t.Errorf("%s: err = %#v, want the outage's refusal", tc.what, err)
		}
	}

	share := shareOf(t, h, window, nil)
	resp, body := anon(t, h, http.MethodGet, share.Url+"/stream?i=0", "")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "15" {
		t.Errorf("the shared carved track = %d, Retry-After %q (%s), want the outage's 503 with 15",
			resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
}
