package flow

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/colespringer/waxdeck/server/internal/auth"
	"github.com/colespringer/waxdeck/server/internal/db"
)

// fakeTimelineSidecar answers the surfaces TimelineFor and ServeHLS
// touch: caps, the timeline mint, signing, and the HLS tree.
func fakeTimelineSidecar(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(timelineSidecarMux(t))
	t.Cleanup(srv.Close)
	return srv
}

// childDescriptor is a child URL's v parameter as the sidecar writes
// it: the variant's descriptor, base64url JSON, naming its timeline.
func childDescriptor(digest string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(`{"ver":1,"tl":"` + digest + `","format":"aac"}`))
}

// fakeChildV is the descriptor every child URL of the fake's timeline
// carries.
var fakeChildV = childDescriptor("digest123")

// timelineSidecarMux is the sidecar's routing table on its own, for a
// test that wraps it rather than serving it directly.
func timelineSidecarMux(t *testing.T) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/caps", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"schemaVersion": 1,
			"delivery": map[string]any{
				"progressive": true, "hls": true, "timelines": true,
				"hlsFormats": []string{"aac", "flac"}, "jobs": true,
				"timelineMemberCrossfades": true,
			},
			"outputs": []map[string]any{{"name": "aac", "live": true}, {"name": "mp3", "live": true}, {"name": "wav", "live": true}},
		})
	})
	mux.HandleFunc("/hls/timeline", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Srcs []struct {
				Src              string  `json:"src"`
				CrossfadeSeconds float64 `json:"crossfadeSeconds"`
			} `json:"srcs"`
		}
		if !readKnown(w, r, &req) {
			return
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"schemaVersion": 1, "tl": "digest123", "members": len(req.Srcs),
			"durationSeconds": 150.0, "envelopeRate": 44100,
			"boundaries": []map[string]int64{
				{"offsetSamples": 0, "durationSamples": 2646000},
				{"offsetSamples": 2646000, "durationSamples": 3969000},
			},
		})
	})
	mux.HandleFunc("/sign", func(w http.ResponseWriter, r *http.Request) {
		var req itemSign
		if !readSign(w, r, &req) {
			return
		}
		if req.Params["tl"] != "" && req.Params["gain"] == "" {
			// The real daemon refuses tag-driven gain on timelines; the
			// fake enforces the same so the suite keeps it honest.
			http.Error(w, `{"error":"tag gain on timeline","code":"invalid-request"}`, http.StatusBadRequest)
			return
		}
		q := url.Values{}
		for k, v := range req.Params {
			q.Set(k, v)
		}
		q.Set("sig", "upstreamsig")
		json.NewEncoder(w).Encode(map[string]any{
			"schemaVersion": 1,
			"url":           req.Path + "?" + q.Encode(),
			"exp":           time.Now().Add(time.Hour).Unix(),
		})
	})
	mux.HandleFunc("/hls/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("sig") == "" {
			http.Error(w, "unsigned", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Write([]byte("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=160000,CODECS=\"mp4a.40.2\"\nmedia.m3u8?v=" + fakeChildV + "&sig=child1\n"))
	})
	mux.HandleFunc("/hls/media.m3u8", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Write([]byte("#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4?v=" + fakeChildV + "&sig=init1\"\n#EXTINF:4.0,\nseg/0.m4s?v=" + fakeChildV + "&sig=seg0\n#EXT-X-ENDLIST\n"))
	})
	mux.HandleFunc("/hls/seg/0.m4s", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "" {
			// The proxy must never attach its key to HLS fetches; the
			// upstream signature is the authorization.
			http.Error(w, "unexpected api key", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "video/iso.segment")
		// Hop-by-hop noise the relay must strip.
		w.Header().Set("Keep-Alive", "timeout=5")
		w.Header().Set("Proxy-Connection", "keep-alive")
		w.Write([]byte("segmentbytes"))
	})
	return mux
}

func newTimelineBridge(t *testing.T) (*Bridge, string) {
	t.Helper()
	sidecar := fakeTimelineSidecar(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "one.flac")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tokens := auth.NewMediaTokens([]byte("test-secret"), 0)
	b, err := New(context.Background(), Config{
		BaseURL: sidecar.URL,
		APIKey:  "key",
		Roots:   []Root{{Name: "lib", Path: dir}},
		Tokens:  tokens,
		Logger:  nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	connect(t, b)
	b.SetTranscodeGate(&fakeGate{})
	return b, path
}

func TestTimelineForMintsProxiedURL(t *testing.T) {
	b, path := newTimelineBridge(t)
	members := []TimelineMember{
		{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}},
		{PID: "tr-two", Src: Source{Path: path, DurationMS: 90000}},
	}
	res, err := b.TimelineFor(context.Background(), "us-alice", members, TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.JobPID != "" {
		t.Fatal("unexpected job")
	}
	if !strings.HasPrefix(res.URL, "/media/hls/master.m3u8?tl=digest123&rk=aac~off&mt=") {
		t.Fatalf("url %q", res.URL)
	}
	if res.Format != "aac" {
		t.Fatalf("format %q, want the ladder's first", res.Format)
	}
	if res.DurationMS != 150000 || res.EnvelopeRate != 44100 {
		t.Fatalf("duration %d rate %d", res.DurationMS, res.EnvelopeRate)
	}
	if len(res.Boundaries) != 2 || res.Boundaries[0].PID != "tr-one" || res.Boundaries[1].OffsetSamples != 2646000 {
		t.Fatalf("boundaries %+v", res.Boundaries)
	}
	// The token must outlive the queue.
	if time.Until(res.ExpiresAt) < 25*time.Minute {
		t.Fatalf("expiry too soon: %v", res.ExpiresAt)
	}
	if _, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-v", Src: Source{Path: path, Virtual: true}}}, TimelineOptions{}); err == nil {
		t.Fatal("virtual member accepted")
	}
}

// TestTimelineForHonoursRequestedFormats pins that a caller's decodable
// formats decide the rendering, that two renderings of one queue stay
// live at once, and that a preference the engine cannot produce falls
// back to the ladder rather than to silence.
func TestTimelineForHonoursRequestedFormats(t *testing.T) {
	b, path := newTimelineBridge(t)
	members := []TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}
	mint := func(formats ...string) *TimelineResult {
		t.Helper()
		res, err := b.TimelineFor(context.Background(), "us-alice", members,
			TimelineOptions{Formats: formats})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// The sidecar offers aac and flac. A browser that cannot decode aac
	// asks for flac and gets it, on its own URL.
	flac := mint("flac")
	if flac.Format != "flac" || !strings.Contains(flac.URL, "rk=flac~off") {
		t.Fatalf("flac mint: format %q url %q", flac.Format, flac.URL)
	}

	// Preferences are tried in order, and one the engine cannot produce
	// is skipped rather than refused.
	if got := mint("opus", "flac"); got.Format != "flac" {
		t.Fatalf("second preference: %q", got.Format)
	}
	if got := mint("opus"); got.Format != "aac" {
		t.Fatalf("unproducible preference did not fall back to the ladder: %q", got.Format)
	}

	// The cast mint of the same queue arrives with the same digest and
	// must not take the browser's URL away from it: both renderings
	// stay live and each serves what it was minted for.
	aac := mint()
	if aac.Format != "aac" || aac.URL == flac.URL {
		t.Fatalf("cast mint: format %q url %q", aac.Format, aac.URL)
	}
	b.tl.mu.Lock()
	stashed := len(b.tl.stash)
	b.tl.mu.Unlock()
	if stashed != 2 {
		t.Fatalf("stashed %d renderings, want both", stashed)
	}
	for _, res := range []*TimelineResult{flac, aac} {
		rec := httptest.NewRecorder()
		b.ServeHLS(rec, httptest.NewRequest(http.MethodGet, res.URL, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s master: status %d: %s", res.Format, rec.Code, rec.Body.String())
		}
	}
}

// TestTimelineForLeavesFLACDepthToTheEncoder: the sidecar's FLAC init
// segment declares the STREAMINFO depth, so a browser's FLAC asks for none.
func TestTimelineForLeavesFLACDepthToTheEncoder(t *testing.T) {
	b, path := newTimelineBridge(t)
	members := []TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}
	flac, err := b.TimelineFor(context.Background(), "us-alice", members,
		TimelineOptions{Formats: []string{"flac"}})
	if err != nil {
		t.Fatal(err)
	}
	b.tl.mu.Lock()
	for _, st := range b.tl.stash {
		if strings.Contains(st.signedMaster, "bits=") {
			t.Errorf("render signed with a depth: %s", st.signedMaster)
		}
	}
	b.tl.mu.Unlock()
	if !strings.Contains(flac.URL, "rk=flac~off&") {
		t.Fatalf("flac render key: %s", flac.URL)
	}
}

// TestTimelineSlotsRideTheLimiter pins the whole life of a listener's
// timeline slot: taken at the mint, shared by every rendering they hold
// live, given back once all of them go quiet, and taken again by the
// fragment fetch that resumes the listen.
func TestTimelineSlotsRideTheLimiter(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	members := []TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}

	first, err := b.TimelineFor(context.Background(), "us-alice", members, TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if gate.acquired != 1 || gate.held != 1 {
		t.Fatalf("acquired %d held %d, want one slot", gate.acquired, gate.held)
	}
	if len(gate.kinds) != 1 || gate.kinds[0] != TranscodeTimeline {
		t.Fatalf("kinds %v, want one timeline", gate.kinds)
	}

	// A second rendering of the same queue - which is what a browser
	// asking for a format the cast mint did not is - rides the slot the
	// listener already holds rather than taking another. Refusing it
	// would stall the music at the seam a queue edit was made in.
	if _, err := b.TimelineFor(context.Background(), "us-alice", members,
		TimelineOptions{Formats: []string{"flac"}}); err != nil {
		t.Fatal(err)
	}
	if gate.acquired != 1 || gate.held != 1 {
		t.Fatalf("acquired %d held %d, want the one slot shared", gate.acquired, gate.held)
	}

	// Quiet: a sweep with every rendering unfetched for longer than the
	// idle window gives the slot back.
	ts := b.timelines()
	ageTimelines(b, 2*timelineIdle)
	b.SweepTimelineSlots()
	if gate.held != 0 {
		t.Fatalf("held %d after the sweep, want the slot back", gate.held)
	}

	// A fetch resuming the listen takes it again. hls.js never
	// re-fetches the master, so this is the fragment path.
	rec := httptest.NewRecorder()
	b.ServeHLS(rec, httptest.NewRequest(http.MethodGet, first.URL, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("master after the sweep: %d: %s", rec.Code, rec.Body.String())
	}
	if gate.acquired != 2 || gate.held != 1 {
		t.Fatalf("acquired %d held %d, want the slot taken again", gate.acquired, gate.held)
	}

	// A rendering past its expiry is not a listener: the sweep drops the
	// row and the slot with it, however recently it was fetched.
	ts.mu.Lock()
	for key, st := range ts.stash {
		st.expires = time.Now().Add(-time.Minute)
		ts.stash[key] = st
	}
	for user, slot := range ts.slots {
		slot.taken = slot.taken.Add(-2 * timelineIdle)
		ts.slots[user] = slot
	}
	ts.mu.Unlock()
	b.SweepTimelineSlots()
	if gate.held != 0 {
		t.Fatalf("held %d after expiry, want the slot back", gate.held)
	}
	ts.mu.Lock()
	left := len(ts.stash)
	ts.mu.Unlock()
	if left != 0 {
		t.Fatalf("stash holds %d expired rows", left)
	}
}

// TestTimelineMintRefusedByTheLimiter pins that a listener over the cap
// is told before the server renders anything, and that the refusal
// carries the same error a progressive stream's does.
func TestTimelineMintRefusedByTheLimiter(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{refuse: true}
	b.SetTranscodeGate(gate)

	_, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}},
		TimelineOptions{})
	if !errors.Is(err, ErrTranscodeLimited) {
		t.Fatalf("mint error %v, want the limiter refusal", err)
	}
	if gate.acquired != 0 {
		t.Fatalf("acquired %d, want nothing spent on a refused listener", gate.acquired)
	}
}

// TestTimelineFetchRefusedByTheLimiter pins the other half: a listen
// resuming into a full server is refused on the fetch, with the code
// the web engine turns into an explanation rather than a re-mint.
func TestTimelineFetchRefusedByTheLimiter(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	res, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}},
		TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}

	ageTimelines(b, 2*timelineIdle)
	b.SweepTimelineSlots()
	gate.refuse = true

	rec := httptest.NewRecorder()
	b.ServeHLS(rec, httptest.NewRequest(http.MethodGet, res.URL, nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "transcode-limited") {
		t.Fatalf("body %q", rec.Body.String())
	}
}

// TestTimelineForVirtualMemberWindows pins that a CUE-carved virtual
// track mints into a gapless timeline as a sample window when the sidecar
// advertises member windows, instead of being refused.
func TestTimelineForVirtualMemberWindows(t *testing.T) {
	var gotSrcs []struct {
		Src  string `json:"src"`
		From int64  `json:"from"`
		To   int64  `json:"to"`
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/caps", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"schemaVersion": 1,
			"delivery": map[string]any{
				"progressive": true, "hls": true, "timelines": true,
				"hlsFormats": []string{"aac", "flac"}, "jobs": true,
				"timelineMemberWindows": true,
			},
			"outputs": []map[string]any{{"name": "aac", "live": true}},
		})
	})
	mux.HandleFunc("/hls/timeline", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Srcs []struct {
				Src  string `json:"src"`
				From int64  `json:"from"`
				To   int64  `json:"to"`
			} `json:"srcs"`
		}
		if !readKnown(w, r, &req) {
			return
		}
		gotSrcs = req.Srcs
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{
			"schemaVersion": 1, "tl": "digestwin", "members": len(req.Srcs),
			"durationSeconds": 60.0, "envelopeRate": 44100,
			"boundaries": []map[string]int64{{"offsetSamples": 0, "durationSamples": 2646000}},
		})
	})
	mux.HandleFunc("/sign", func(w http.ResponseWriter, r *http.Request) {
		var req itemSign
		if !readSign(w, r, &req) {
			return
		}
		q := url.Values{}
		for k, v := range req.Params {
			q.Set(k, v)
		}
		q.Set("sig", "upstreamsig")
		json.NewEncoder(w).Encode(map[string]any{
			"schemaVersion": 1,
			"url":           req.Path + "?" + q.Encode(),
			"exp":           time.Now().Add(time.Hour).Unix(),
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	path := filepath.Join(dir, "album.flac")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := New(context.Background(), Config{
		BaseURL: srv.URL,
		APIKey:  "key",
		Roots:   []Root{{Name: "lib", Path: dir}},
		Tokens:  auth.NewMediaTokens([]byte("test-secret"), 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	connect(t, b)
	if !b.TimelineMemberWindowsSupported() {
		t.Fatal("member windows not reported supported")
	}
	res, err := b.TimelineFor(context.Background(), "us-alice", []TimelineMember{
		{PID: "tr-whole", Src: Source{Path: path, DurationMS: 60000}},
		{PID: "tr-carved", Src: Source{Path: path, DurationMS: 30000, Virtual: true, FromSample: 100, ToSample: 200}},
		{PID: "tr-trimmed", Src: Source{Path: path, DurationMS: 30000, Trimmed: true, FromSample: 300}},
	}, TimelineOptions{})
	if err != nil {
		t.Fatalf("windowed virtual member refused: %v", err)
	}
	if res.JobPID != "" {
		t.Fatal("unexpected job")
	}
	if len(gotSrcs) != 3 {
		t.Fatalf("mint saw %d srcs, want 3", len(gotSrcs))
	}
	// The whole file carries no window; the carved track carries [100, 200)
	// and the trimmed one its start, to the file's end.
	if gotSrcs[0].From != 0 || gotSrcs[0].To != 0 {
		t.Fatalf("whole-file member windowed: %+v", gotSrcs[0])
	}
	if gotSrcs[1].From != 100 || gotSrcs[1].To != 200 {
		t.Fatalf("carved member window = [%d,%d), want [100,200)", gotSrcs[1].From, gotSrcs[1].To)
	}
	if gotSrcs[2].From != 300 || gotSrcs[2].To != 0 {
		t.Fatalf("trimmed member window = [%d,%d), want [300,0)", gotSrcs[2].From, gotSrcs[2].To)
	}
}

func TestServeHLSRewritesPlaylistsAndProxiesSegments(t *testing.T) {
	b, path := newTimelineBridge(t)
	res, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}, {PID: "tr-two", Src: Source{Path: path, DurationMS: 90000}}}, TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}

	get := func(u string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, u, nil)
		rec := httptest.NewRecorder()
		b.ServeHLS(rec, req)
		return rec
	}

	// The master fetch verifies the token and rewrites child URIs.
	rec := get(res.URL)
	if rec.Code != http.StatusOK {
		t.Fatalf("master status %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "\nmedia.m3u8?c=") || !strings.Contains(body, "&mt=") || strings.Contains(body, fakeChildV) {
		t.Fatalf("child URI not sealed under the token: %s", body)
	}

	// Extract the media playlist URI and fetch it through the proxy.
	var mediaURI string
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, "media.m3u8") {
			mediaURI = "/media/hls/" + line
		}
	}
	rec = get(mediaURI)
	if rec.Code != http.StatusOK {
		t.Fatalf("media status %d: %s", rec.Code, rec.Body.String())
	}
	mediaBody := rec.Body.String()
	if !strings.Contains(mediaBody, "\nseg/0.m4s?c=") || strings.Contains(mediaBody, fakeChildV) {
		t.Fatalf("segment URI not sealed: %s", mediaBody)
	}
	if !strings.Contains(mediaBody, `URI="init.mp4?c=`) {
		t.Fatalf("map URI not sealed: %s", mediaBody)
	}

	// Segment fetches pass the upstream signature through, minus the
	// token, and never carry the API key.
	var segURI string
	for line := range strings.SplitSeq(mediaBody, "\n") {
		if strings.HasPrefix(line, "seg/") {
			segURI = "/media/hls/" + line
		}
	}
	rec = get(segURI)
	if rec.Code != http.StatusOK || rec.Body.String() != "segmentbytes" {
		t.Fatalf("segment status %d body %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Keep-Alive") != "" || rec.Header().Get("Proxy-Connection") != "" {
		t.Fatalf("hop-by-hop headers crossed the relay: %v", rec.Header())
	}

	// A missing or foreign token is refused.
	rec = get("/media/hls/master.m3u8?tl=digest123&rk=aac~off")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("tokenless master status %d", rec.Code)
	}
	otherTokens := auth.NewMediaTokens([]byte("other-secret"), 0)
	tok, _ := otherTokens.MintFor(auth.MediaClaims{User: "us-alice", Purpose: auth.PurposeHLS, PID: "tl-digest123/aac~off"}, 0)
	rec = get("/media/hls/master.m3u8?tl=digest123&rk=aac~off&mt=" + url.QueryEscape(tok))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("forged token status %d", rec.Code)
	}
	// A stream token does not open the HLS surface, and neither does an
	// hls token that names no timeline.
	itemTok, _ := b.tokens.MintFor(auth.MediaClaims{User: "us-alice", Purpose: auth.PurposeStream, PID: "tr-one"}, 0)
	rec = get("/media/hls/master.m3u8?tl=digest123&rk=aac~off&mt=" + url.QueryEscape(itemTok))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("stream token accepted on HLS: %d", rec.Code)
	}
	itemTok, _ = b.tokens.MintFor(auth.MediaClaims{User: "us-alice", Purpose: auth.PurposeHLS, PID: "tr-one"}, 0)
	rec = get("/media/hls/master.m3u8?tl=digest123&rk=aac~off&mt=" + url.QueryEscape(itemTok))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("item token accepted on HLS: %d", rec.Code)
	}
}

// A child fetch (variant, init, segment) is bound to the timeline its
// token names: a live token for one timeline does not carry another
// timeline's signed child URLs, so a listener who lost one queue cannot
// keep playing it through a token minted for a queue they still hold.
func TestHLSChildFetchesAreBoundToTheirTimeline(t *testing.T) {
	b, path := newTimelineBridge(t)
	res, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}, {PID: "tr-two", Src: Source{Path: path, DurationMS: 90000}}}, TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(res.URL)
	mt := u.Query().Get("mt")
	get := func(u string) int {
		rec := httptest.NewRecorder()
		b.ServeHLS(rec, httptest.NewRequest(http.MethodGet, u, nil))
		return rec.Code
	}
	// A child as this server hands it out: the engine's query sealed
	// beside a token.
	sealed := func(path, query, token string) string {
		return "/media/hls/" + path + "?c=" + b.tokens.SealQuery(token, query) + "&mt=" + url.QueryEscape(token)
	}
	if got := get(sealed("seg/0.m4s", "v="+fakeChildV+"&sig=seg0", mt)); got != http.StatusOK {
		t.Fatalf("its own segment = %d, want 200", got)
	}
	other, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}, TimelineOptions{Formats: []string{"flac"}})
	if err != nil {
		t.Fatal(err)
	}
	otherMT := mustQuery(t, other.URL).Get("mt")
	for name, u := range map[string]string{
		"another timeline's segment":          sealed("seg/0.m4s", "v="+childDescriptor("digest999")+"&sig=seg0", mt),
		"a segment naming none":               sealed("seg/0.m4s", "sig=seg0", mt),
		"a garbled descriptor":                sealed("media.m3u8", "v=%%%&sig=child1", mt),
		"a child sealed beside another token": strings.Replace(sealed("seg/0.m4s", "v="+fakeChildV+"&sig=seg0", otherMT), url.QueryEscape(otherMT), url.QueryEscape(mt), 1),
		"the engine's query in the clear":     "/media/hls/seg/0.m4s?v=" + fakeChildV + "&sig=seg0&mt=" + url.QueryEscape(mt),
		"an edited seal":                      "/media/hls/seg/0.m4s?c=AAAA&mt=" + url.QueryEscape(mt),
	} {
		if got := get(u); got != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", name, got)
		}
	}
}

// TestTimelineStashSurvivesRestart mints through one bridge and serves
// the same URL through a second one built over the same store, which is
// what a restart is: the media-token key is loaded from the data
// directory and survives too, so a restored row's token still verifies.
func TestTimelineStashSurvivesRestart(t *testing.T) {
	var deadStatus atomic.Int32
	sidecar := restartableTimelineSidecar(t, &deadStatus)
	dir := t.TempDir()
	path := filepath.Join(dir, "one.flac")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(context.Background(), filepath.Join(dir, "waxdeck.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	newBridge := func() *Bridge {
		b, err := New(context.Background(), Config{
			BaseURL:   sidecar.URL,
			APIKey:    "key",
			Roots:     []Root{{Name: "lib", Path: dir}},
			Tokens:    auth.NewMediaTokens([]byte("test-secret"), 0),
			Timelines: store,
		})
		if err != nil {
			t.Fatal(err)
		}
		connect(t, b)
		b.SetTranscodeGate(&fakeGate{})
		return b
	}

	first := newBridge()
	res, err := first.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}, TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// The restart. Nothing is carried over in memory; the stash comes
	// back off disk.
	second := newBridge()
	second.tl.mu.Lock()
	restored := len(second.tl.stash)
	second.tl.mu.Unlock()
	if restored != 1 {
		t.Fatalf("restored %d stash rows, want 1", restored)
	}
	get := func(b *Bridge, u string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		b.ServeHLS(rec, httptest.NewRequest(http.MethodGet, u, nil))
		return rec
	}
	rec := get(second, res.URL)
	if rec.Code != http.StatusOK {
		t.Fatalf("master through the restarted bridge: status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "\nmedia.m3u8?c=") || strings.Contains(rec.Body.String(), fakeChildV) {
		t.Fatalf("child URI not sealed: %s", rec.Body.String())
	}

	// The id came back with the row, so a pid a client minted before the
	// restart still names something to release. Its listener did not:
	// nothing about who was on a rendering is persisted, and the fetch
	// above is what puts them back on it.
	if !second.ReleaseTimeline("us-alice", strings.TrimPrefix(res.PID, "tl-")) {
		t.Fatalf("pid %q did not survive the restart", res.PID)
	}

	// The other half of persisting: a restored row the sidecar will not
	// serve must fail the way an absent stash does, not by relaying the
	// upstream status. Every refusal counts. 403 is the one a signature
	// failure produces, which is what a sidecar whose auto-generated
	// signing secret was recreated answers for every restored row.
	// 400 is an engine updated since, which no longer reads what it signed.
	for _, dead := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusBadRequest} {
		// Each pass re-mints, since the previous one evicted the row.
		res, err := second.TimelineFor(context.Background(), "us-alice",
			[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}, TimelineOptions{})
		if err != nil {
			t.Fatal(err)
		}
		deadStatus.Store(int32(dead))
		rec = get(second, res.URL)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("upstream %d: answered %d, want 404", dead, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `"not-found"`) || !strings.Contains(rec.Body.String(), "re-request it") {
			t.Fatalf("upstream %d: body %q, want the re-request refusal", dead, rec.Body.String())
		}
		rows, err := store.LoadTimelineStash(context.Background(), time.Now().UnixNano())
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 0 {
			t.Fatalf("upstream %d: dead row still stored: %+v", dead, rows)
		}

		// And the eviction holds in memory, so the next fetch takes the
		// absent-stash path without asking the sidecar again.
		deadStatus.Store(0)
		if rec = get(second, res.URL); rec.Code != http.StatusNotFound {
			t.Fatalf("upstream %d: evicted digest answered %d, want 404", dead, rec.Code)
		}
	}
}

// restartableTimelineSidecar is the fake sidecar with a switch that
// makes the master fetch fail the way a restarted one does. The status
// is settable because there is more than one such answer: 404 for a
// digest the sidecar no longer holds, 403 for a signature its
// regenerated signing secret no longer verifies, 400 for a rendering it
// no longer reads.
func restartableTimelineSidecar(t *testing.T, deadStatus *atomic.Int32) *httptest.Server {
	t.Helper()
	inner := timelineSidecarMux(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status := int(deadStatus.Load()); status != 0 && r.URL.Path == "/hls/master.m3u8" {
			http.Error(w, `{"error":"the timeline is gone","code":"not-found"}`, status)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRewritePlaylist(t *testing.T) {
	in := "#EXTM3U\n" +
		"#EXT-X-MAP:URI=\"init.mp4?v=1\"\n" +
		"#EXTINF:4.0,\n" +
		"seg/0.m4s?v=1\n" +
		"bare.m4s\n"
	seal := func(dst, query []byte) []byte {
		return append(append(dst, "sealed-"...), bytes.ReplaceAll(query, []byte("="), []byte("~"))...)
	}
	var out strings.Builder
	if err := rewritePlaylist(&out, strings.NewReader(in), "TOK", seal); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`URI="init.mp4?c=sealed-v~1&mt=TOK"`,
		"\nseg/0.m4s?c=sealed-v~1&mt=TOK\n",
		"\nbare.m4s?mt=TOK\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %s", want, out.String())
		}
	}
	if err := rewritePlaylist(io.Discard, iotest.ErrReader(errors.New("connection reset")), "TOK", seal); err == nil {
		t.Fatal("a source that broke off read as a whole playlist")
	}
}

// The fade into the next track goes with each member of the mint, whose digest
// is what names it: the signed master says nothing of one. An engine that takes
// none is sent none, and joins them all.
func TestTimelineForSendsEachMembersFade(t *testing.T) {
	inner := timelineSidecarMux(t)
	for name, c := range map[string]struct {
		takes bool
		want  []float64
	}{
		"an engine that takes them": {true, []float64{0, 4.5, 2, 0}},
		"one too old to":            {false, []float64{0, 0, 0, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []float64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/caps" && !c.takes:
					fmt.Fprint(w, `{"schemaVersion":1,"outputs":[{"name":"aac","live":true}],
						"delivery":{"progressive":true,"hls":true,"timelines":true,"hlsFormats":["aac"],"jobs":true}}`)
				case r.URL.Path == "/hls/timeline":
					body, _ := io.ReadAll(r.Body)
					var req struct {
						Srcs []struct{ CrossfadeSeconds float64 }
					}
					json.Unmarshal(body, &req)
					for _, src := range req.Srcs {
						asked = append(asked, src.CrossfadeSeconds)
					}
					r.Body = io.NopCloser(bytes.NewReader(body))
					inner.ServeHTTP(w, r)
				default:
					inner.ServeHTTP(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			dir := t.TempDir()
			path := filepath.Join(dir, "one.flac")
			if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			b, err := New(context.Background(), Config{
				BaseURL: srv.URL, APIKey: "key", Roots: []Root{{Name: "lib", Path: dir}},
				Tokens: auth.NewMediaTokens([]byte("test-secret"), 0),
			})
			if err != nil {
				t.Fatal(err)
			}
			connect(t, b)
			_, err = b.TimelineFor(context.Background(), "us-alice", []TimelineMember{
				{PID: "tr-one", Src: Source{Path: path, DurationMS: 60_000, AlbumPID: "ALBUM1", TrackNo: 1}},
				{PID: "tr-two", Src: Source{Path: path, DurationMS: 60_000, AlbumPID: "ALBUM1", TrackNo: 2}},
				{PID: "tr-other", Src: Source{Path: path, DurationMS: 60_000, AlbumPID: "ALBUM2", TrackNo: 3}},
				{PID: "tr-short", Src: Source{Path: path, DurationMS: 6_000}},
			}, TimelineOptions{CrossfadeSeconds: 4.5})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(asked, c.want) {
				t.Errorf("asked for fades of %v, want %v", asked, c.want)
			}
		})
	}
}

// TestTimelineForCarriesGain pins the listener's leveling onto the render
// the signed master actually names: a preference that stops at the mint
// levels nothing.
func TestTimelineForCarriesGain(t *testing.T) {
	b, path := newTimelineBridge(t)
	quiet, peak := -24.0, -12.0
	members := []TimelineMember{
		{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000, IntegratedLUFS: &quiet, TruePeakDB: &peak}},
		{PID: "tr-two", Src: Source{Path: path, DurationMS: 60000, IntegratedLUFS: &quiet, TruePeakDB: &peak}},
	}

	signedFor := func(opts TimelineOptions, gain string) string {
		t.Helper()
		res, err := b.TimelineFor(context.Background(), "us-alice", members, opts)
		if err != nil {
			t.Fatal(err)
		}
		if res.JobPID != "" {
			t.Fatal("unexpected job")
		}
		b.tl.mu.Lock()
		defer b.tl.mu.Unlock()
		st, ok := b.tl.stash[timelineKey("digest123", renderKey("aac", gain, 0))]
		if !ok {
			t.Fatalf("nothing stashed for the minted rendering (%+v)", b.tl.stash)
		}
		return st.signedMaster
	}

	off := signedFor(TimelineOptions{}, "off")
	if !strings.Contains(off, "gain=off") {
		t.Fatalf("plain mint: %s", off)
	}

	// -24 LUFS against the -18 target is a 6 dB lift, and -12 dBTP has
	// room for it.
	on := signedFor(TimelineOptions{ReplayGain: true}, "6")
	if !strings.Contains(on, "gain=6") {
		t.Fatalf("levelled mint did not carry the derived gain: %s", on)
	}

	// The level a queue already has is kept, but for what would clip one of
	// these, and is nothing to a listener who levels nothing.
	for _, c := range []struct {
		opts TimelineOptions
		gain string
		says *float64
	}{
		{TimelineOptions{ReplayGain: true, GainDB: new(-3.25)}, "-3.25", new(-3.25)},
		{TimelineOptions{ReplayGain: true, GainDB: new(11.9)}, "11", new(11.0)},
		{TimelineOptions{ReplayGain: true, GainDB: new(0.0)}, "off", new(0.0)},
		{TimelineOptions{GainDB: new(-3.25)}, "off", nil},
	} {
		signedFor(c.opts, c.gain)
		res, err := b.TimelineFor(context.Background(), "us-alice", members, c.opts)
		if err != nil {
			t.Fatal(err)
		}
		if (res.GainDB == nil) != (c.says == nil) || c.says != nil && *res.GainDB != *c.says {
			t.Errorf("rendered at gain=%s and says %v", c.gain, res.GainDB)
		}
	}

	// Asking to level a queue nothing has measured is not an error and
	// not a guess: it renders as mastered.
	unmeasured := []TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}
	res, err := b.TimelineFor(context.Background(), "us-alice", unmeasured, TimelineOptions{ReplayGain: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.JobPID != "" {
		t.Fatal("unexpected job")
	}
	if res.GainDB != nil {
		t.Fatalf("says it is levelled at %v, which would be kept once it is measured", *res.GainDB)
	}
	b.tl.mu.Lock()
	st := b.tl.stash[timelineKey("digest123", renderKey("aac", "off", 0))]
	b.tl.mu.Unlock()
	if !strings.Contains(st.signedMaster, "gain=off") {
		t.Fatalf("unmeasured queue levelled anyway: %s", st.signedMaster)
	}
}

// ageTimelines backdates every listener's last fetch and every slot's
// acquire time, which is how a test reaches the state a quiet minute
// produces without waiting one.
func ageTimelines(b *Bridge, by time.Duration) {
	ts := b.timelines()
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for key, st := range ts.stash {
		for user, at := range st.listeners {
			st.listeners[user] = at.Add(-by)
		}
		ts.stash[key] = st
	}
	for user, slot := range ts.slots {
		slot.taken = slot.taken.Add(-by)
		ts.slots[user] = slot
	}
}

// TestTimelineSlotsAreHeldPerListener pins that two accounts playing the
// same queue in the same rendering share the row without sharing a
// listen: the key is a content digest, so one listener's mint used to
// take the row over and the other's fetches then counted for nobody -
// the sweep took her slot back a minute into a track she was still
// fetching.
func TestTimelineSlotsAreHeldPerListener(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	members := []TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}

	alice, err := b.TimelineFor(context.Background(), "us-alice", members, TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.TimelineFor(context.Background(), "us-bob", members, TimelineOptions{}); err != nil {
		t.Fatal(err)
	}
	if gate.held != 2 {
		t.Fatalf("held %d, want a slot each", gate.held)
	}

	// Only Alice is still fetching. Bob's went quiet, so his goes back
	// and hers does not.
	ageTimelines(b, 2*timelineIdle)
	rec := httptest.NewRecorder()
	b.ServeHLS(rec, httptest.NewRequest(http.MethodGet, alice.URL, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("alice's master: %d: %s", rec.Code, rec.Body.String())
	}
	b.SweepTimelineSlots()
	if gate.held != 1 {
		t.Fatalf("held %d, want only the listener still fetching", gate.held)
	}

	// And hers still serves, which is the thing the sweep must not have
	// broken: a released slot is re-acquired on the next fetch, so a
	// wrongly released one shows up as a second acquire rather than an
	// error.
	acquired := gate.acquired
	rec = httptest.NewRecorder()
	b.ServeHLS(rec, httptest.NewRequest(http.MethodGet, alice.URL, nil))
	if rec.Code != http.StatusOK || gate.acquired != acquired {
		t.Fatalf("status %d, acquired %d->%d: alice never lost her slot",
			rec.Code, acquired, gate.acquired)
	}
}

// TestTimelineFailedMintKeepsALiveSlot pins that a mint that fails
// beside one that worked hands back nothing. Both ride the one slot the
// listener holds, so an unconditional give-back left the good rendering
// streaming outside the cap and outside what the console reports.
func TestTimelineFailedMintKeepsALiveSlot(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)

	if _, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}},
		TimelineOptions{}); err != nil {
		t.Fatal(err)
	}
	if gate.held != 1 {
		t.Fatalf("held %d, want the one slot", gate.held)
	}

	// A member outside every root: refused, and refused as a queue the
	// engine cannot render rather than as the server being broken.
	_, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-two", Src: Source{Path: filepath.Join(t.TempDir(), "elsewhere.flac"), DurationMS: 1000}}},
		TimelineOptions{})
	if !errors.Is(err, ErrTimelineUnrenderable) {
		t.Fatalf("mint error %v, want the unrenderable refusal", err)
	}
	if gate.held != 1 {
		t.Fatalf("held %d after a failed mint, want the live one kept", gate.held)
	}
}

// TestTimelineFetchForADeadRenderingTakesNoSlot pins that a player
// looping on a URL this server no longer holds costs nothing: it used to
// take a fresh slot per retry and get its not-found anyway, so one dead
// client refused other listeners' live mints a minute at a time.
func TestTimelineFetchForADeadRenderingTakesNoSlot(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	res, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}},
		TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ageTimelines(b, 2*timelineIdle)
	ts := b.timelines()
	ts.mu.Lock()
	for key := range ts.stash {
		delete(ts.stash, key)
	}
	ts.mu.Unlock()
	b.SweepTimelineSlots()

	acquired := gate.acquired
	rec := httptest.NewRecorder()
	b.ServeHLS(rec, httptest.NewRequest(http.MethodGet, res.URL, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want the not-found that says re-request", rec.Code)
	}
	if gate.acquired != acquired || gate.held != 0 {
		t.Fatalf("acquired %d->%d held %d, want nothing spent on a dead URL",
			acquired, gate.acquired, gate.held)
	}
}

// TestTimelineFormatHonoursTheBitrateCeiling pins that an account with a
// quality ceiling is not handed a lossless rendering of a whole queue by
// the same server that caps its single tracks - including when the
// caller asked for lossless first, which says what it can decode and not
// what it is allowed.
func TestTimelineFormatHonoursTheBitrateCeiling(t *testing.T) {
	b, path := newTimelineBridge(t)
	b.SetTranscodeGate(&fakeGate{ceiling: 192})
	res, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}},
		TimelineOptions{Formats: []string{"flac", "aac"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Format != "aac" {
		t.Fatalf("format %q, want the lossy one a ceiling leaves", res.Format)
	}
}

// A ceiling holds a rendered queue to its rate as it holds a track's
// encode: the lossy rendering a ceiling leaves is signed at the ceiling
// rather than at the engine's own rate, and each ceiling is a rendering of
// its own, so two accounts under two ceilings never share one.
func TestTimelineIsHeldToTheBitrateCeiling(t *testing.T) {
	b, path := newTimelineBridge(t)
	members := []TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}
	mint := func(ceiling int) (signed string, rk string) {
		t.Helper()
		b.SetTranscodeGate(&fakeGate{ceiling: ceiling})
		res, err := b.TimelineFor(context.Background(), "us-alice", members, TimelineOptions{})
		if err != nil {
			t.Fatal(err)
		}
		rk = mustQuery(t, res.URL).Get("rk")
		b.tl.mu.Lock()
		defer b.tl.mu.Unlock()
		return b.tl.stash[timelineKey("digest123", rk)].signedMaster, rk
	}
	var keys []string
	for _, c := range []struct {
		ceiling int
		want    string
	}{{0, ""}, {96, "96"}, {128, "128"}, {9999, "320"}} {
		signed, rk := mint(c.ceiling)
		if got := mustQuery(t, signed).Get("bitrate"); got != c.want {
			t.Errorf("a ceiling of %d signed bitrate %q, want %q: %s", c.ceiling, got, c.want, signed)
		}
		if slices.Contains(keys, rk) {
			t.Errorf("a ceiling of %d shares the rendering %q", c.ceiling, rk)
		}
		keys = append(keys, rk)
	}
}

// A client that stops playing releases its rendering, and the slot goes
// back without waiting the idle window out. The rendering itself stays:
// the URL keeps working, and a fetch takes the slot again.
func TestReleaseTimelineGivesTheSlotBack(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	members := []TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}

	res, err := b.TimelineFor(context.Background(), "us-alice", members, TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.PID == "" || !strings.HasPrefix(res.PID, "tl-") {
		t.Fatalf("pid = %q, want a tl- id", res.PID)
	}
	if gate.held != 1 {
		t.Fatalf("held %d, want one slot", gate.held)
	}

	id := strings.TrimPrefix(res.PID, "tl-")
	if !b.ReleaseTimeline("us-alice", id) {
		t.Fatal("releasing a live timeline answered false")
	}
	if gate.held != 0 {
		t.Fatalf("held %d after the release, want the slot back at once", gate.held)
	}

	// The rendering is still there for anyone still on it, and resuming
	// takes a slot again the way a swept listen does.
	rec := httptest.NewRecorder()
	b.ServeHLS(rec, httptest.NewRequest(http.MethodGet, res.URL, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("master after the release: %d: %s", rec.Code, rec.Body.String())
	}
	if gate.acquired != 2 || gate.held != 1 {
		t.Fatalf("acquired %d held %d, want the slot taken again", gate.acquired, gate.held)
	}
}

// The listener with two renderings: releasing one keeps the slot the
// other is still being fetched for, and releasing a rendering they
// stopped fetching an hour ago keeps nothing.
func TestReleaseTimelineWeighsTheOtherRenderings(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	members := []TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}

	first, err := b.TimelineFor(context.Background(), "us-alice", members, TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := b.TimelineFor(context.Background(), "us-alice", members,
		TimelineOptions{Formats: []string{"flac"}})
	if err != nil {
		t.Fatal(err)
	}
	if first.PID == second.PID {
		t.Fatalf("two renderings share one pid: %s", first.PID)
	}
	if gate.acquired != 1 || gate.held != 1 {
		t.Fatalf("acquired %d held %d, want the one shared slot", gate.acquired, gate.held)
	}

	if !b.ReleaseTimeline("us-alice", strings.TrimPrefix(first.PID, "tl-")) {
		t.Fatal("releasing the first rendering answered false")
	}
	if gate.held != 1 {
		t.Fatalf("held %d, want the slot the second rendering is on", gate.held)
	}

	// Back on both, then quiet on both. Releasing one now leaves the
	// other still listing this listener, so presence alone would keep
	// the slot: what decides is that nothing of hers has been fetched
	// inside the idle window.
	if _, err := b.TimelineFor(context.Background(), "us-alice", members, TimelineOptions{}); err != nil {
		t.Fatal(err)
	}
	ageTimelines(b, 2*timelineIdle)
	if !b.ReleaseTimeline("us-alice", strings.TrimPrefix(second.PID, "tl-")) {
		t.Fatal("releasing the second rendering answered false")
	}
	if gate.held != 0 {
		t.Fatalf("held %d, want the slot back", gate.held)
	}
}

// An id that names nothing live is not a release: the handler turns
// this into a 404 rather than pretending a slot went back.
func TestReleaseTimelineRefusesUnknownIds(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	res, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}, TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if b.ReleaseTimeline("us-alice", "01JZX5N8QW3F4V9T2B7KD3M9R6") {
		t.Fatal("an id nothing minted answered true")
	}

	id := strings.TrimPrefix(res.PID, "tl-")
	ts := b.timelines()
	ts.mu.Lock()
	for key, st := range ts.stash {
		st.expires = time.Now().Add(-time.Minute)
		ts.stash[key] = st
	}
	ts.mu.Unlock()
	if b.ReleaseTimeline("us-alice", id) {
		t.Fatal("an expired rendering answered true")
	}
}

// A release that arrives while the same listener's next mint is still
// assembling its rendering. The stash says nothing about them in that
// window, so a release reading it would hand back the slot the new
// rendering is about to stream on.
func TestReleaseDuringAMintKeepsTheSlot(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	members := []TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}

	first, err := b.TimelineFor(context.Background(), "us-alice", members, TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if gate.held != 1 {
		t.Fatalf("held %d, want the mint's slot", gate.held)
	}

	// The restart: its mint has taken the slot the first one held and
	// has not stashed anything yet. The release for the rendering that
	// stopped lands in exactly that window.
	ts := b.timelines()
	ts.mu.Lock()
	ts.minting["us-alice"]++
	ts.mu.Unlock()
	if !b.ReleaseTimeline("us-alice", strings.TrimPrefix(first.PID, "tl-")) {
		t.Fatal("releasing a live timeline answered false")
	}
	if gate.held != 1 {
		t.Fatalf("held %d, want the slot the mint in flight is on", gate.held)
	}

	// And when that mint gives up, its own failure path is what hands
	// the slot back: nothing is stashed for this listener any more and
	// no mint of theirs is left in flight, which is exactly the pair of
	// questions dropTimelineSlot asks.
	ts.mu.Lock()
	delete(ts.minting, "us-alice")
	ts.mu.Unlock()
	b.dropTimelineSlot("us-alice")
	if gate.held != 0 {
		t.Fatalf("held %d, want the slot back", gate.held)
	}
}

// TestFailedMintWithNothingLiveGivesTheSlotBack pins the other side of
// the in-flight window. A failed mint spares a slot while another mint
// of the same listener's is still assembling, which means it must stop
// counting itself first: a mint that spared its own slot would leave it
// held until the idle sweep, with nothing streaming on it.
func TestFailedMintWithNothingLiveGivesTheSlotBack(t *testing.T) {
	b, _ := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)

	// A member outside every root, so the mint takes a slot and then
	// refuses, with nothing of this listener's live behind it.
	_, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: filepath.Join(t.TempDir(), "elsewhere.flac"), DurationMS: 1000}}},
		TimelineOptions{})
	if !errors.Is(err, ErrTimelineUnrenderable) {
		t.Fatalf("mint error %v, want the unrenderable refusal", err)
	}
	if gate.held != 0 {
		t.Fatalf("held %d after the only mint failed, want the slot back", gate.held)
	}
}

// A failed mint gives its fresh slot back beside a rendering its listener
// was on long ago: only one minted or fetched since the slot was taken
// rides it. An item rendering stays listed under its listener from its
// mint, so presence alone would hold a failed mint's slot for minutes.
func TestFailedMintBesideAnOldRenderingGivesTheSlotBack(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	if _, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}, TimelineOptions{}); err != nil {
		t.Fatal(err)
	}
	ageTimelines(b, 2*timelineIdle)
	b.SweepTimelineSlots()
	if gate.held != 0 {
		t.Fatalf("held %d after a quiet spell, want the slot back", gate.held)
	}
	_, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-two", Src: Source{Path: filepath.Join(t.TempDir(), "elsewhere.flac"), DurationMS: 1000}}},
		TimelineOptions{})
	if !errors.Is(err, ErrTimelineUnrenderable) {
		t.Fatalf("mint error %v, want the unrenderable refusal", err)
	}
	if gate.held != 0 {
		t.Fatalf("held %d after a failed mint beside a rendering quiet for minutes, want the slot back", gate.held)
	}
}

// perAccountGate holds each account to one slot, safe across goroutines;
// an admission takes a moment, as a gate that reads the database does.
type perAccountGate struct {
	mu       sync.Mutex
	held     map[string]int
	acquired int
}

func (g *perAccountGate) Acquire(_ context.Context, user string, _ TranscodeKind) (func(), error) {
	g.mu.Lock()
	if g.held[user] > 0 {
		g.mu.Unlock()
		return nil, ErrTranscodeLimited
	}
	g.held[user]++
	g.acquired++
	g.mu.Unlock()
	time.Sleep(50 * time.Millisecond)
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			g.held[user]--
			g.mu.Unlock()
		})
	}, nil
}

func (g *perAccountGate) MaxBitrateKbps(context.Context, string) int { return 0 }

func (g *perAccountGate) AuthorizeMedia(context.Context, auth.MediaClaims) error { return nil }

// Two first fetches of one listener at once (a playlist and a fragment, a
// mint beside a fetch) under a per-account cap of one: the slot one takes
// is the other's too, never a refusal of a listener who holds it.
func TestConcurrentFirstHoldsShareTheSlot(t *testing.T) {
	b, _ := newTimelineBridge(t)
	gate := &perAccountGate{held: map[string]int{}}
	b.SetTranscodeGate(gate)
	var wg sync.WaitGroup
	fresh, errs := make([]bool, 2), make([]error, 2)
	for i := range 2 {
		wg.Go(func() {
			fresh[i], errs[i] = b.holdTimelineSlot(context.Background(), "us-alice", TranscodeStream)
		})
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || fresh[0] == fresh[1] {
		t.Fatalf("holds answered (%v, %v), fresh (%v, %v); want both held, one of them taking the slot",
			errs[0], errs[1], fresh[0], fresh[1])
	}
	if gate.acquired != 1 {
		t.Fatalf("the gate admitted %d, want the one slot", gate.acquired)
	}
}

// A damaged member is the queue's problem, not the server being unwell.
func TestTimelineDamagedMemberIsUnrenderable(t *testing.T) {
	inner := timelineSidecarMux(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hls/timeline" {
			http.Error(w, `{"error":"flac: frame header out of sync","code":"malformed-input"}`,
				http.StatusUnprocessableEntity)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	path := filepath.Join(dir, "one.flac")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := New(context.Background(), Config{
		BaseURL: srv.URL,
		APIKey:  "key",
		Roots:   []Root{{Name: "lib", Path: dir}},
		Tokens:  auth.NewMediaTokens([]byte("test-secret"), 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	connect(t, b)
	_, err = b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}},
		TimelineOptions{})
	if !errors.Is(err, ErrTimelineUnrenderable) {
		t.Fatalf("mint error %v, want the unrenderable refusal", err)
	}
}

// The engine refusing this server's key is the server misconfigured, not
// a queue it cannot render: the mint fails as the server being unwell,
// which a caller does not read as "stop asking for this queue".
func TestATimelineMintWhoseKeyIsRefusedIsTheServersTrouble(t *testing.T) {
	inner := timelineSidecarMux(t)
	for name, refusal := range map[string]struct {
		status int
		body   string
	}{
		"a key it does not hold":   {http.StatusUnauthorized, `{"error":"missing or invalid API key","code":"unauthorized"}`},
		"a credential it rejected": {http.StatusForbidden, `{"error":"signature expired","code":"signature-expired"}`},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/hls/timeline" {
					http.Error(w, refusal.body, refusal.status)
					return
				}
				inner.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)
			dir := t.TempDir()
			path := filepath.Join(dir, "one.flac")
			if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			b, err := New(context.Background(), Config{
				BaseURL: srv.URL,
				APIKey:  "key",
				Roots:   []Root{{Name: "lib", Path: dir}},
				Tokens:  auth.NewMediaTokens([]byte("test-secret"), 0),
			})
			if err != nil {
				t.Fatal(err)
			}
			connect(t, b)
			_, err = b.TimelineFor(context.Background(), "us-alice",
				[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}},
				TimelineOptions{})
			if err == nil || errors.Is(err, ErrTimelineUnrenderable) {
				t.Fatalf("mint error %v, want the server's own failure", err)
			}
		})
	}
}

// TestReleaseRefusesARenderingTheCallerIsNotOn pins that a release is
// about the caller's own listening. Answering a pid they were never on
// makes this an oracle for whether somebody else's rendering is live,
// and hands back the caller's slot as a side effect of asking.
func TestReleaseRefusesARenderingTheCallerIsNotOn(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	members := []TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}}

	alice, err := b.TimelineFor(context.Background(), "us-alice", members, TimelineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// A different rendering, not just a different queue: the sidecar
	// keys renderings by the digest and the encoder settings, so two
	// listeners asking for the same format are on the same one.
	bob, err := b.TimelineFor(context.Background(), "us-bob", members,
		TimelineOptions{Formats: []string{"flac"}})
	if err != nil {
		t.Fatal(err)
	}
	if bob.PID == alice.PID {
		t.Fatal("both mints landed on one rendering")
	}
	if gate.held != 2 {
		t.Fatalf("held %d, want a slot each", gate.held)
	}

	if b.ReleaseTimeline("us-bob", strings.TrimPrefix(alice.PID, "tl-")) {
		t.Fatal("releasing a rendering the caller is not on answered true")
	}
	if gate.held != 2 {
		t.Fatalf("held %d, want both slots left alone", gate.held)
	}
	// Their own still works, which is what says the refusal was about
	// whose rendering it is rather than about the id.
	if !b.ReleaseTimeline("us-bob", strings.TrimPrefix(bob.PID, "tl-")) {
		t.Fatal("releasing their own rendering answered false")
	}
	if gate.held != 1 {
		t.Fatalf("held %d, want alice's alone", gate.held)
	}
}

// Every HLS fetch, a segment as much as the master, re-runs the token's
// mint-time check: hls.js never re-fetches the master, so a check there
// alone would let a timeline play on for hours after its account lost
// the right to it.
func TestServeHLSAsksTheGateOnEveryFetch(t *testing.T) {
	b, path := newTimelineBridge(t)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	res, err := b.TimelineFor(context.Background(), "us-alice",
		[]TimelineMember{{PID: "tr-one", Src: Source{Path: path, DurationMS: 60000}}},
		TimelineOptions{Cred: "re:3"})
	if err != nil {
		t.Fatal(err)
	}
	get := func(u string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		b.ServeHLS(rec, httptest.NewRequest(http.MethodGet, u, nil))
		return rec
	}
	rec := get(res.URL)
	if rec.Code != http.StatusOK {
		t.Fatalf("master status %d", rec.Code)
	}
	var mediaURI string
	for line := range strings.SplitSeq(rec.Body.String(), "\n") {
		if strings.HasPrefix(line, "media.m3u8") {
			mediaURI = "/media/hls/" + line
		}
	}
	if len(gate.authorized) != 1 || gate.authorized[0].User != "us-alice" ||
		gate.authorized[0].Cred != "re:3" || gate.authorized[0].Purpose != auth.PurposeHLS {
		t.Fatalf("the master fetch asked the gate about %+v", gate.authorized)
	}

	gate.authErr = fmt.Errorf("gone: %w", auth.ErrMediaRevoked)
	if rec := get(mediaURI); rec.Code != http.StatusUnauthorized {
		t.Errorf("a child fetch after the account's right ended = %d, want 401", rec.Code)
	}
	if rec := get(res.URL); rec.Code != http.StatusUnauthorized {
		t.Errorf("a master fetch after the account's right ended = %d, want 401", rec.Code)
	}
}

// A timeline job answers the account that minted the timeline alone:
// another account's pid reads as unknown, never as a refusal that says
// it exists.
func TestTimelineJobAnswersItsMinterAlone(t *testing.T) {
	b, _ := newTimelineBridge(t)
	ts := b.timelines()
	ts.mu.Lock()
	ts.jobs["jb-1"] = timelineJob{upstream: "up-1", user: "us-alice"}
	ts.mu.Unlock()
	if _, ok := b.TimelineJob(context.Background(), "us-alice", "jb-1"); !ok {
		t.Error("the minter cannot read its timeline job")
	}
	if _, ok := b.TimelineJob(context.Background(), "us-bob", "jb-1"); ok {
		t.Error("another account reads the minter's timeline job")
	}
}
