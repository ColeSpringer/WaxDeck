package api

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oklog/ulid/v2"

	"github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/providers"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// subsonicJSON fetches one /rest view with token auth and decodes the
// JSON envelope into out, for shapes the shared subsonicEnv omits.
func subsonicJSON(t *testing.T, h *harness, view, secret, extra string, out any) {
	t.Helper()
	salt := "radiosalt"
	sum := md5.Sum([]byte(secret + salt))
	q := "?u=admin&t=" + hex.EncodeToString(sum[:]) + "&s=" + salt + "&v=1.16.1&c=test&f=json" + extra
	resp, err := http.Get(h.ts.URL + "/rest/" + view + q)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(body, &wrapper); err != nil {
		t.Fatalf("%s: %v (body %s)", view, err, body)
	}
	env, ok := wrapper["subsonic-response"]
	if !ok {
		t.Fatalf("%s: no subsonic-response key in %s", view, body)
	}
	if err := json.Unmarshal(env, out); err != nil {
		t.Fatalf("%s: %v (envelope %s)", view, err, env)
	}
}

func TestRadioStationCrud(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := h.postJSON(t, "/api/v1/radio/stations", map[string]any{
		"name": "Deck FM", "streamUrl": "http://198.51.100.7/stream", "homepageUrl": "https://deck.example",
	})
	if resp.StatusCode != 201 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("create status = %d (%s)", resp.StatusCode, body)
	}
	st := decode[RadioStation](t, resp)
	if !strings.HasPrefix(st.Pid, "rs-") || st.Name != "Deck FM" || st.StreamUrl != "http://198.51.100.7/stream" {
		t.Fatalf("created station = %+v", st)
	}
	if st.HomepageUrl == nil || *st.HomepageUrl != "https://deck.example" {
		t.Fatalf("homepage = %v", st.HomepageUrl)
	}

	lst := decode[RadioStationList](t, get(t, h.ts, "/api/v1/radio/stations", h.token))
	if len(lst.Stations) != 1 || lst.Stations[0].Pid != st.Pid {
		t.Fatalf("listing = %+v", lst.Stations)
	}
	got := decode[RadioStation](t, get(t, h.ts, "/api/v1/radio/stations/"+st.Pid, h.token))
	if got.Pid != st.Pid || got.Name != st.Name {
		t.Fatalf("detail = %+v", got)
	}

	// Update replaces the fields.
	resp = h.putJSON(t, "/api/v1/radio/stations/"+st.Pid, map[string]any{
		"name": "Deck FM HQ", "streamUrl": "https://198.51.100.7/hq",
	})
	if resp.StatusCode != 200 {
		t.Fatalf("update status = %d", resp.StatusCode)
	}
	if upd := decode[RadioStation](t, resp); upd.Name != "Deck FM HQ" || upd.StreamUrl != "https://198.51.100.7/hq" {
		t.Fatalf("updated station = %+v", upd)
	}

	// A second station with the same stream URL conflicts.
	resp = h.postJSON(t, "/api/v1/radio/stations", map[string]any{
		"name": "Copycat", "streamUrl": "https://198.51.100.7/hq",
	})
	if resp.StatusCode != 409 {
		t.Fatalf("duplicate create status = %d, want 409", resp.StatusCode)
	}
	if e := decode[Error](t, resp); e.Code != "conflict" {
		t.Fatalf("duplicate create code = %q, want conflict", e.Code)
	}

	// Scheme policy: http passes (above), ftp is refused.
	resp = h.postJSON(t, "/api/v1/radio/stations", map[string]any{
		"name": "Old School", "streamUrl": "ftp://198.51.100.9/stream",
	})
	if resp.StatusCode != 400 {
		t.Fatalf("ftp create status = %d, want 400", resp.StatusCode)
	}
	if e := decode[Error](t, resp); e.Code != "invalid-request" {
		t.Fatalf("ftp create code = %q, want invalid-request", e.Code)
	}

	// Private-range destinations are refused by default.
	resp = h.postJSON(t, "/api/v1/radio/stations", map[string]any{
		"name": "Local Loop", "streamUrl": "http://127.0.0.1:9/stream",
	})
	if resp.StatusCode != 400 {
		t.Fatalf("loopback create status = %d, want 400", resp.StatusCode)
	}
	if e := decode[Error](t, resp); e.Code != "invalid-request" {
		t.Fatalf("loopback create code = %q, want invalid-request", e.Code)
	}

	resp = h.deleteReq(t, "/api/v1/radio/stations/"+st.Pid)
	if resp.StatusCode != 204 {
		t.Fatalf("delete status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = get(t, h.ts, "/api/v1/radio/stations/"+st.Pid, h.token)
	if resp.StatusCode != 404 {
		t.Fatalf("deleted station status = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()
	resp = h.deleteReq(t, "/api/v1/radio/stations/"+st.Pid)
	if resp.StatusCode != 404 {
		t.Fatalf("second delete status = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()
}

// A station saved before the server stopped allowing LAN stations is
// refused when it plays, in the words its save would now meet: the
// proxy's client refuses the private address as it dials, and nothing
// reaches the station.
func TestAStationThatPredatesThePolicyIsRefusedAtItsDial(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var reached atomic.Bool
	station := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Store(true)
		w.Header().Set("Content-Type", "audio/mpeg")
	}))
	t.Cleanup(station.Close)
	id := ulid.Make().String()
	if err := h.store.CreateRadioStation(context.Background(), db.RadioStation{
		ID: id, Name: "Old Loop", StreamURL: station.URL + "/stream", CreatedAtNS: time.Now().UnixNano(),
	}); err != nil {
		t.Fatal(err)
	}
	pi := decode[RadioPlayInfo](t, get(t, h.ts, "/api/v1/radio/stations/rs-"+id+"/play-info", h.token))
	resp, err := http.Get(h.ts.URL + pi.Url)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		resp.Body.Close()
		t.Fatalf("stream status = %d, want 400", resp.StatusCode)
	}
	if e := decode[Error](t, resp); e.Code != "invalid-request" || !strings.Contains(e.Message, "private address") {
		t.Fatalf("stream refusal = %+v, want the private-address sentence", e)
	}
	if reached.Load() {
		t.Fatal("the proxy reached a private station")
	}
}

// The relay is where radio listening is measured: nothing on the other
// end of the socket knows it is playing something stats can name, so the
// row is written here or nowhere.
func TestRadioRelayRecordsTheListen(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(cfg *service.Config) {
		cfg.AllowPrivateRadioHosts = true
		// The real floor is half a minute of listening, which is not a
		// thing to wait for per relay.
		cfg.RadioListenMinListen = time.Millisecond
	})

	// Sent in two halves with a pause between them, so the relay lasts
	// long enough to measure: a station that answers in one write is
	// over inside a millisecond and would record a listen of zero.
	//
	// The pause starts only once the listener holds the first half, so it
	// falls inside the relay's clock. That clock starts when the station
	// has answered, which on a loaded runner can trail the flush: a pause
	// timed from the flush once measured 17ms of its 30.
	payload := bytes.Repeat([]byte("waxdeck-radio-bytes."), 512)
	heard := make(chan struct{})
	var heardOnce sync.Once
	hear := func() { heardOnce.Do(func() { close(heard) }) }
	station := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write(payload[:len(payload)/2])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// Every path lands here, the logo warm-up's /favicon.ico
		// included; that caller hangs up at the audio type and leaves
		// through Done, so only the relay waits on heard.
		select {
		case <-heard:
		case <-r.Context().Done():
			return
		}
		time.Sleep(30 * time.Millisecond)
		w.Write(payload[len(payload)/2:])
	}))
	t.Cleanup(station.Close)
	// Registered after Close so it runs first: a test that fails before
	// hearing anything must not leave Close waiting on the handler.
	t.Cleanup(hear)

	resp := h.postJSON(t, "/api/v1/radio/stations", map[string]any{
		"name": "Measured FM", "streamUrl": station.URL + "/stream",
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	st := decode[RadioStation](t, resp)

	resp = get(t, h.ts, "/api/v1/radio/stations/"+st.Pid+"/play-info", h.token)
	pi := decode[RadioPlayInfo](t, resp)
	mint := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server", h.token))
	streamResp, err := http.Get(h.ts.URL + pi.Url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(streamResp.Body, make([]byte, len(payload)/2)); err != nil {
		t.Fatalf("reading the first half: %v", err)
	}
	hear()
	io.Copy(io.Discard, streamResp.Body)
	streamResp.Body.Close()

	// The close checkpoint is a queued write on a supervised worker, so
	// the row appears shortly after the body ends rather than with it.
	var top TopList
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp = get(t, h.ts, "/api/v1/stats/top?kind=stations&range=30d", h.token)
		if resp.StatusCode != 200 {
			t.Fatalf("top stations status = %d", resp.StatusCode)
		}
		top = decode[TopList](t, resp)
		if len(top.Entries) > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(top.Entries) != 1 {
		t.Fatalf("a relayed stream left no listen: %+v", top.Entries)
	}
	e := top.Entries[0]
	if e.Name != "Measured FM" || e.Pid == nil || *e.Pid != st.Pid {
		t.Fatalf("top station entry: %+v", e)
	}
	// The station's picture comes from the logo proxy; the item art
	// route would answer 404 for every entry in this list.
	if e.ArtUrl == nil || *e.ArtUrl != "/api/v1/radio/stations/"+st.Pid+"/logo" {
		t.Fatalf("top station artUrl: %+v", e.ArtUrl)
	}

	// And the same listen is in the totals, under its own media type.
	resp = get(t, h.ts, "/api/v1/stats/listening?range=30d", h.token)
	stats := decode[ListeningStats](t, resp)
	if stats.TotalMs < 20 || stats.Sessions != 1 {
		t.Fatalf("radio is missing from the totals: %+v", stats)
	}
	found := false
	for _, m := range stats.ByMediaType {
		if m.MediaType == StatsMediaTypeRadio {
			found = true
		}
	}
	if !found {
		t.Fatalf("no radio slice: %+v", stats.ByMediaType)
	}

	// The tune-in's one checkpoint is both its first and its closing one,
	// and tells the listener's devices once. The marker follows the row's
	// write, so it can trail the totals by a moment.
	var page ServerSyncPage
	n := 0
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		page = decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server?since="+mint.NextSince, h.token))
		n = 0
		for _, ev := range page.Events {
			if ev.Kind == "listens" {
				n++
				if ev.Pid != nil {
					t.Errorf("listens marker carries a pid: %+v", ev)
				}
			}
		}
		if n > 0 || time.Now().After(deadline) {
			break
		}
	}
	if n != 1 {
		t.Fatalf("listens markers = %d in %+v, want 1", n, page.Events)
	}
}

func TestRadioPlayInfoAndProxy(t *testing.T) {
	t.Parallel()
	// The proxy's guarded client refuses loopback by default, so the
	// loopback test station needs the LAN-stations escape hatch.
	h := newHarnessWith(t, func(cfg *service.Config) {
		cfg.AllowPrivateRadioHosts = true
	})

	payload := bytes.Repeat([]byte("waxdeck-radio-bytes."), 512)
	station := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("icy-name", "Fixture FM")
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Write(payload)
	}))
	t.Cleanup(station.Close)

	resp := h.postJSON(t, "/api/v1/radio/stations", map[string]any{
		"name": "Loopback FM", "streamUrl": station.URL + "/stream",
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	st := decode[RadioStation](t, resp)

	resp = get(t, h.ts, "/api/v1/radio/stations/"+st.Pid+"/play-info", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("play-info status = %d", resp.StatusCode)
	}
	pi := decode[RadioPlayInfo](t, resp)
	if !strings.HasPrefix(pi.Url, "/media/radio/"+st.Pid+"?mt=") {
		t.Fatalf("play-info url = %q", pi.Url)
	}

	// The proxied stream is worthless without its token.
	bare, err := http.Get(h.ts.URL + "/media/radio/" + st.Pid)
	if err != nil {
		t.Fatal(err)
	}
	bare.Body.Close()
	if bare.StatusCode != 401 {
		t.Fatalf("tokenless proxy status = %d, want 401", bare.StatusCode)
	}

	// With the token the bytes stream through and the ICY station
	// header survives the proxy.
	streamResp, err := http.Get(h.ts.URL + pi.Url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(streamResp.Body)
	streamResp.Body.Close()
	if streamResp.StatusCode != 200 {
		t.Fatalf("proxied stream status = %d", streamResp.StatusCode)
	}
	if !bytes.Equal(body, payload) {
		t.Fatalf("proxied %d bytes, want the %d byte station payload", len(body), len(payload))
	}
	if got := streamResp.Header.Get("Icy-Name"); got != "Fixture FM" {
		t.Fatalf("Icy-Name = %q, want Fixture FM", got)
	}
	if cc := streamResp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	if got := streamResp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}

	// Each open re-checks the token: a station deleted since the mint is
	// not found, and a URL whose session signed out is refused.
	other := loginAs(t, h.ts, "admin", testPassword).Token
	minted := decode[RadioPlayInfo](t, get(t, h.ts, "/api/v1/radio/stations/"+st.Pid+"/play-info", other)).Url
	wantStatus(t, reqAs(t, h, "POST", "/api/v1/auth/logout", other, nil), 204, "signing that session out")
	wantStatus(t, get(t, h.ts, minted, ""), 401, "a station URL after its session signed out")
	wantStatus(t, h.deleteReq(t, "/api/v1/radio/stations/"+st.Pid), 204, "deleting the station")
	wantStatus(t, get(t, h.ts, pi.Url, ""), 404, "a station URL after the station was deleted")
}

// A one-pixel PNG, so the sniff sees real image bytes rather than a
// string that happens to be long enough.
var pngPixel = []byte{
	0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
	0x89, 0x00, 0x00, 0x00, 0x0a, 'I', 'D', 'A', 'T',
	0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05,
	0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00,
	0x00, 0x00, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82,
}

func TestRadioStationLogoProxy(t *testing.T) {
	t.Parallel()
	var fetches, misses int
	logoHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/logo.png":
			fetches++
			// Labelled the way a good many hosts label favicons: the
			// bytes decide the served type, not this.
			w.Header().Set("Content-Type", "image/x-icon")
			w.Write(pngPixel)
		case "/nameless":
			// No Content-Type at all, which is ordinary for a favicon on a
			// static host. Saying nothing is not a claim of anything, so the
			// bytes get to decide as they do everywhere else here.
			fetches++
			w.Write(pngPixel)
		case "/notanimage":
			misses++
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html>gone</html>")
		case "/huge":
			w.Header().Set("Content-Type", "image/png")
			w.Write(bytes.Repeat([]byte{0x89}, (512<<10)+1))
		case "/logo.svg":
			// The XSS attempt: a station's logo URL is attacker-supplied
			// and this endpoint serves from WaxDeck's own origin, so an
			// SVG proxied here would run its script under the caller's
			// session. Labelled honestly, because the point is that an
			// honest label is not enough to get it served.
			w.Header().Set("Content-Type", "image/svg+xml")
			fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
		case "/logo.html":
			// The same attempt wearing an image's label: the served type
			// is decided by the bytes, so claiming image/png buys nothing.
			w.Header().Set("Content-Type", "image/png")
			fmt.Fprint(w, `<html><script>alert(1)</script></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(logoHost.Close)

	// The logo fetch rides the stream proxy's guarded client, so a
	// loopback fake needs the LAN escape hatch.
	h := newHarnessWith(t, func(cfg *service.Config) {
		cfg.AllowPrivateRadioHosts = true
	})

	create := func(name, logo string) RadioStation {
		t.Helper()
		body := map[string]any{"name": name, "streamUrl": "http://198.51.100.7/" + name}
		if logo != "" {
			body["logoUrl"] = logo
		}
		resp := h.postJSON(t, "/api/v1/radio/stations", body)
		if resp.StatusCode != 201 {
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			t.Fatalf("create %s status = %d (%s)", name, resp.StatusCode, raw)
		}
		return decode[RadioStation](t, resp)
	}

	withLogo := create("logo-fm", logoHost.URL+"/logo.png")

	// The bytes come back as what they are rather than as what the host
	// called them, with a validator and the day of freshness.
	resp := get(t, h.ts, "/api/v1/radio/stations/"+withLogo.Pid+"/logo", h.token)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("logo status = %d (%s)", resp.StatusCode, body)
	}
	if !bytes.Equal(body, pngPixel) {
		t.Fatalf("logo served %d bytes, want the %d byte fixture", len(body), len(pngPixel))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png (sniffed, not the host's image/x-icon)", ct)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("logo carried no ETag")
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "private") || !strings.Contains(cc, "max-age=86400") {
		t.Fatalf("Cache-Control = %q", cc)
	}
	// Nothing varies by credential: the station library is shared.
	if v := resp.Header.Get("Vary"); v != "" {
		t.Fatalf("Vary = %q, want none", v)
	}
	// The hardening pair. These bytes came from a host any account can
	// name and they are served from this origin, so a browser must not be
	// free to re-decide the body, and a document opened straight from this
	// URL must not be able to run anything.
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") ||
		!strings.Contains(csp, "sandbox") {
		t.Fatalf("Content-Security-Policy = %q", csp)
	}

	// A `size` is still accepted and still changes nothing, which is what
	// the contract says. Today's client no longer sends one - one identical
	// body behind a URL per rung is a fetch per rung for nothing - but a
	// hand-typed URL and an older build both still land here.
	resp = get(t, h.ts, "/api/v1/radio/stations/"+withLogo.Pid+"/logo?size=256", h.token)
	sized, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(sized, pngPixel) {
		t.Fatalf("sized logo status = %d, %d bytes", resp.StatusCode, len(sized))
	}

	// Both of those were served from one upstream fetch: the cache is
	// what keeps a household browsing the dial off the station's host.
	if fetches != 1 {
		t.Fatalf("upstream fetches = %d, want 1 (the second read is cached)", fetches)
	}

	// A host that named no type is served on the strength of its bytes.
	// The declared type is a filter against downloading a page to learn it
	// is a page; it was never the authority on what a body is, and a
	// silent host has claimed nothing to disagree with.
	nameless := create("nameless-fm", logoHost.URL+"/nameless")
	resp = get(t, h.ts, "/api/v1/radio/stations/"+nameless.Pid+"/logo", h.token)
	namelessBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(namelessBody, pngPixel) {
		t.Fatalf("Content-Type-less logo status = %d, %d bytes", resp.StatusCode, len(namelessBody))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want the sniffed image/png", ct)
	}

	// A matching validator answers 304 with the same freshness, so a
	// revalidation refreshes the cached copy instead of leaving it stale.
	req, _ := http.NewRequest("GET", h.ts.URL+"/api/v1/radio/stations/"+withLogo.Pid+"/logo", nil)
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("If-None-Match", etag)
	fresh, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	fresh.Body.Close()
	if fresh.StatusCode != 304 {
		t.Fatalf("If-None-Match status = %d, want 304", fresh.StatusCode)
	}
	if fresh.Header.Get("ETag") != etag || fresh.Header.Get("Cache-Control") == "" {
		t.Fatalf("304 headers = %v", fresh.Header)
	}

	// Every way there is nothing to draw is the same 404, because a
	// client draws a monogram for all of them - and two of these are the
	// stored-XSS attempt rather than a broken station: anything that could
	// execute in this origin is refused rather than sanitized, because a
	// decorative favicon is not worth an SVG sanitizer's bypasses.
	for _, station := range []struct {
		name string
		logo string
	}{
		{"nologo-fm", ""},
		{"html-fm", logoHost.URL + "/notanimage"},
		{"huge-fm", logoHost.URL + "/huge"},
		{"missing-fm", logoHost.URL + "/gone.png"},
		{"svg-fm", logoHost.URL + "/logo.svg"},
		{"markup-as-png-fm", logoHost.URL + "/logo.html"},
	} {
		st := create(station.name, station.logo)
		resp := get(t, h.ts, "/api/v1/radio/stations/"+st.Pid+"/logo", h.token)
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("%s logo status = %d, want 404 (%s)", station.name, resp.StatusCode, raw)
		}
	}

	// A failure is remembered too, and that is the point of the shorter
	// miss TTL rather than an oversight: a grid of thirty stations behind
	// one dead host would otherwise cost thirty upstream fetches per paint,
	// per device, forever. From zero: the cache is keyed by pid rather
	// than by URL, so the sweep's html-fm fetched this same path once
	// already, and correctly so - two stations naming one dead host are
	// two stations. The one fetch is now the create's own warm; every
	// paint joins it or reads the remembered miss.
	misses = 0
	htmlStation := create("cached-miss-fm", logoHost.URL+"/notanimage")
	for range 3 {
		resp := get(t, h.ts, "/api/v1/radio/stations/"+htmlStation.Pid+"/logo", h.token)
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("repeat miss status = %d, want 404", resp.StatusCode)
		}
	}
	if misses != 1 {
		t.Fatalf("upstream fetches for a failing host = %d, want 1", misses)
	}

	// A station nobody is signed in to see nothing of: the read needs a
	// session like every other.
	anon := get(t, h.ts, "/api/v1/radio/stations/"+withLogo.Pid+"/logo", "")
	anon.Body.Close()
	if anon.StatusCode != 401 {
		t.Fatalf("tokenless logo status = %d, want 401", anon.StatusCode)
	}

	// Changing the URL drops the cached copy, so the new logo is drawn
	// rather than a day-old copy of the old one.
	resp = h.putJSON(t, "/api/v1/radio/stations/"+withLogo.Pid, map[string]any{
		"name": "logo-fm", "streamUrl": "http://198.51.100.7/logo-fm",
		"logoUrl": logoHost.URL + "/gone.png",
	})
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("update status = %d", resp.StatusCode)
	}
	resp = get(t, h.ts, "/api/v1/radio/stations/"+withLogo.Pid+"/logo", h.token)
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("logo after re-pointing = %d, want 404 from the new URL", resp.StatusCode)
	}
}

// A logo URL aimed at a private address is refused for the reason a
// stream URL is: the row is attacker-supplied, and the proxy would
// otherwise read internal services on the caller's behalf.
func TestRadioStationLogoRefusesPrivateHosts(t *testing.T) {
	t.Parallel()
	logoHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngPixel)
	}))
	t.Cleanup(logoHost.Close)

	// No escape hatch this time, so the dial-time guard is live. The
	// station's own stream URL is a public address the write-time check
	// accepts; the logo is the loopback one.
	h := newHarness(t)
	resp := h.postJSON(t, "/api/v1/radio/stations", map[string]any{
		"name": "sneaky-fm", "streamUrl": "http://198.51.100.7/stream",
		"logoUrl": logoHost.URL + "/logo.png",
	})
	if resp.StatusCode != 201 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("create status = %d (%s)", resp.StatusCode, body)
	}
	st := decode[RadioStation](t, resp)

	resp = get(t, h.ts, "/api/v1/radio/stations/"+st.Pid+"/logo", h.token)
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("private-host logo status = %d, want 404", resp.StatusCode)
	}
}

func TestRadioDirectorySearch(t *testing.T) {
	t.Parallel()
	directory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/json/stations/search" {
			http.NotFound(w, r)
			return
		}
		if got := r.URL.Query().Get("name"); got != "jazz" {
			t.Errorf("directory name query = %q, want jazz", got)
		}
		if got := r.URL.Query().Get("hidebroken"); got != "true" {
			t.Errorf("directory hidebroken = %q, want true", got)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[
			{"name":"Jazz24","url":"http://jazz.example/low","url_resolved":"http://jazz.example/stream",
			 "homepage":"https://jazz.example","favicon":"https://jazz.example/logo.png",
			 "tags":"jazz,smooth","country":"The Netherlands","codec":"MP3","bitrate":192},
			{"name":"","url":"http://nameless.example/stream"},
			{"name":"Silent FM","url":""}
		]`)
	}))
	t.Cleanup(directory.Close)

	// The directory fetch rides the same guarded client as the proxy;
	// reaching a loopback fake needs the LAN escape hatch here too.
	h := newHarnessWith(t, func(cfg *service.Config) {
		cfg.AllowPrivateRadioHosts = true
		cfg.RadioDirectoryBase = directory.URL
	})

	resp := get(t, h.ts, "/api/v1/radio/directory?query=jazz", h.token)
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("directory status = %d (%s)", resp.StatusCode, body)
	}
	res := decode[RadioDirectoryResults](t, resp)
	if len(res.Entries) != 1 {
		t.Fatalf("directory entries = %d, want 1 (rows without a name or URL are dropped)", len(res.Entries))
	}
	e := res.Entries[0]
	if e.Name != "Jazz24" || e.StreamUrl != "http://jazz.example/stream" {
		t.Fatalf("entry = %+v, want the resolved stream URL", e)
	}
	if e.HomepageUrl == nil || *e.HomepageUrl != "https://jazz.example" ||
		e.LogoUrl == nil || *e.LogoUrl != "https://jazz.example/logo.png" {
		t.Fatalf("entry links = %+v", e)
	}
	if e.Tags == nil || *e.Tags != "jazz,smooth" || e.Country == nil || *e.Country != "The Netherlands" {
		t.Fatalf("entry metadata = %+v", e)
	}
	if e.Codec == nil || *e.Codec != "MP3" || e.BitrateKbps == nil || *e.BitrateKbps != 192 {
		t.Fatalf("entry codec = %+v", e)
	}
}

func TestRadioDirectoryUnreachableIsTyped(t *testing.T) {
	t.Parallel()
	// Port 1, as a parallel test's server can be handed a port just closed.
	h := newHarnessWith(t, func(cfg *service.Config) {
		cfg.AllowPrivateRadioHosts = true
		cfg.RadioDirectoryBase = "http://127.0.0.1:1"
	})

	resp := get(t, h.ts, "/api/v1/radio/directory?query=jazz", h.token)
	if resp.StatusCode != 502 {
		t.Fatalf("unreachable directory status = %d, want 502", resp.StatusCode)
	}
	if e := decode[Error](t, resp); e.Code != "directory-unavailable" {
		t.Fatalf("unreachable directory code = %q, want directory-unavailable", e.Code)
	}
}

// sickRadioMirror answers every search the way the volunteer pool does
// on a bad afternoon, counting what it was asked.
func sickRadioMirror(t *testing.T, hits *atomic.Int64) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// One sick mirror used to be the whole feature failing: the pooled
// connection pinned it and the retry landed back on it. A search now
// moves on, and the healthy mirror answers whichever position the
// shuffle put it in.
func TestRadioDirectoryMirrorRotation(t *testing.T) {
	t.Parallel()
	var hits atomic.Int64
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"name":"Jazz24","url":"http://jazz.example/stream"}]`)
	}))
	t.Cleanup(healthy.Close)

	h := newHarnessWith(t, func(cfg *service.Config) {
		cfg.AllowPrivateRadioHosts = true
		cfg.RadioDirectoryMirrors = []string{
			sickRadioMirror(t, &hits), sickRadioMirror(t, &hits), healthy.URL,
		}
	})

	resp := get(t, h.ts, "/api/v1/radio/directory?query=jazz", h.token)
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("directory status = %d (%s), want the healthy mirror's answer", resp.StatusCode, body)
	}
	res := decode[RadioDirectoryResults](t, resp)
	if len(res.Entries) != 1 || res.Entries[0].Name != "Jazz24" {
		t.Fatalf("entries = %+v, want the healthy mirror's one station", res.Entries)
	}
}

// When every mirror says it is busy, that is a different thing from the
// directory being broken, and the listener is told the difference. The
// hop count is the rotation bound: four mirrors, three attempts.
func TestRadioDirectoryAllMirrorsBusy(t *testing.T) {
	t.Parallel()
	var hits atomic.Int64
	h := newHarnessWith(t, func(cfg *service.Config) {
		cfg.AllowPrivateRadioHosts = true
		cfg.RadioDirectoryMirrors = []string{
			sickRadioMirror(t, &hits), sickRadioMirror(t, &hits),
			sickRadioMirror(t, &hits), sickRadioMirror(t, &hits),
		}
	})

	resp := get(t, h.ts, "/api/v1/radio/directory?query=jazz", h.token)
	if resp.StatusCode != 502 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("all-busy status = %d (%s), want 502", resp.StatusCode, body)
	}
	e := decode[Error](t, resp)
	if e.Code != "directory-unavailable" {
		t.Fatalf("all-busy code = %q, want directory-unavailable", e.Code)
	}
	if !strings.Contains(e.Message, "busy") {
		t.Fatalf("all-busy message = %q, want the busy wording rather than a raw status", e.Message)
	}
	if got := hits.Load(); got != 3 {
		t.Fatalf("mirror requests = %d, want 3 (rotate, but bounded)", got)
	}
}

func TestSubsonicRadioParity(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	secret := newSubsonicSecret(t, h)

	resp := h.postJSON(t, "/api/v1/radio/stations", map[string]any{
		"name": "Deck FM", "streamUrl": "http://198.51.100.7/stream", "homepageUrl": "https://deck.example",
	})
	first := decode[RadioStation](t, resp)

	var env struct {
		Status                string `json:"status"`
		InternetRadioStations *struct {
			Stations []struct {
				ID          string `json:"id"`
				Name        string `json:"name"`
				StreamURL   string `json:"streamUrl"`
				HomepageURL string `json:"homePageUrl"`
			} `json:"internetRadioStation"`
		} `json:"internetRadioStations"`
	}
	subsonicJSON(t, h, "getInternetRadioStations", secret, "", &env)
	if env.Status != "ok" || env.InternetRadioStations == nil || len(env.InternetRadioStations.Stations) != 1 {
		t.Fatalf("getInternetRadioStations = %+v", env)
	}
	got := env.InternetRadioStations.Stations[0]
	if got.ID != first.Pid || got.Name != "Deck FM" || got.StreamURL != first.StreamUrl || got.HomepageURL != "https://deck.example" {
		t.Fatalf("station row = %+v, want %+v", got, first)
	}

	// The protocol's create lands in the same shared library.
	var createEnv struct {
		Status string `json:"status"`
	}
	subsonicJSON(t, h, "createInternetRadioStation", secret,
		"&name=Second+FM&streamUrl="+"http%3A%2F%2F198.51.100.8%2Fstream", &createEnv)
	if createEnv.Status != "ok" {
		t.Fatalf("createInternetRadioStation = %+v", createEnv)
	}
	lst := decode[RadioStationList](t, get(t, h.ts, "/api/v1/radio/stations", h.token))
	if len(lst.Stations) != 2 {
		t.Fatalf("stations after subsonic create = %d, want 2", len(lst.Stations))
	}

	// And the protocol's delete removes it.
	var delEnv struct {
		Status string `json:"status"`
		Error  *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	subsonicJSON(t, h, "deleteInternetRadioStation", secret, "&id="+first.Pid, &delEnv)
	if delEnv.Status != "ok" {
		t.Fatalf("deleteInternetRadioStation = %+v", delEnv)
	}
	lst = decode[RadioStationList](t, get(t, h.ts, "/api/v1/radio/stations", h.token))
	if len(lst.Stations) != 1 || lst.Stations[0].Name != "Second FM" {
		t.Fatalf("stations after subsonic delete = %+v", lst.Stations)
	}

	// An unknown station answers the protocol's not-found code.
	subsonicJSON(t, h, "deleteInternetRadioStation", secret, "&id="+first.Pid, &delEnv)
	if delEnv.Status != "failed" || delEnv.Error == nil || delEnv.Error.Code != 70 {
		t.Fatalf("delete of a missing station = %+v, want error 70", delEnv)
	}
}

// The wiring main() does, end to end. The service half and the hub half
// have unit tests; neither fails if the line joining them is deleted.
func TestRadioArtworkWakesAListeningSocket(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(cfg *service.Config) {
		cfg.AllowPrivateRadioHosts = true
	})
	art := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...))
	}))
	t.Cleanup(art.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.ts.URL, "http")+"/api/v1/ws",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + h.token}}})
	if err != nil {
		t.Fatalf("dialing event channel: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"topics":["radio"]}`)); err != nil {
		t.Fatalf("subscribing: %v", err)
	}
	// The wake is addressed, so a socket that has not named a station
	// hears nothing. This is the other half of the line under test.
	station := "rs-01JZX5N8QW3F4V9T2B7KDSTATN1"
	if err := conn.Write(ctx, websocket.MessageText,
		[]byte(`{"type":"tune","station":"`+station+`"}`)); err != nil {
		t.Fatalf("tuning: %v", err)
	}
	// The tune is never acked, and the landing below must not race it.
	// Frames are dispatched in order on one goroutine, so a ping's
	// answer - a pong, or an error frame where there is no command bus -
	// is proof the tune was applied first.
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"ping","t":1}`)); err != nil {
		t.Fatalf("pinging: %v", err)
	}
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatalf("waiting for the ping's answer: %v", err)
	}

	// Subscribed to radio alone, so nothing else can answer for it.
	h.svc.Radio.EnsureRadioAnnouncedArt(station, art.URL+"/nowplaying.png", "Charlie Parker - Ornithology")

	deadline := time.Now().Add(10 * time.Second)
	rctx, rcancel := context.WithDeadline(ctx, deadline)
	defer rcancel()
	_, data, err := conn.Read(rctx)
	if err != nil {
		t.Fatalf("waiting for the radio invalidation: %v", err)
	}
	var frame struct{ Type, Topic string }
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("frame %s: %v", data, err)
	}
	if frame.Type != "invalidate" || frame.Topic != "radio" {
		t.Fatalf("frame = %+v, want an invalidate on the radio topic", frame)
	}
}

// titleCoverFake answers one cover for every title, as the external
// rung's resolver would for a song it found.
type titleCoverFake struct{ data []byte }

func (f titleCoverFake) FrontCover(context.Context, string, string) (providers.TitleCoverResult, error) {
	return providers.TitleCoverResult{Data: f.data, MIME: "image/png", Provider: "deezer"}, nil
}

// A station naming its logo on every song drew no cover for the first
// one: there the picture cannot be told from the mark, so the lookup
// runs beside it and play-info ends up answering the lookup's cover.
func TestRadioFirstTitleEndsWithTheLookupsCoverWhenTheStationImageRepeats(t *testing.T) {
	t.Parallel()
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)
	h := newHarnessWith(t, func(cfg *service.Config) {
		cfg.AllowPrivateRadioHosts = true
		cfg.RadioArtResolver = titleCoverFake{data: png}
	})
	logo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(png)
	}))
	t.Cleanup(logo.Close)

	resp := h.postJSON(t, "/api/v1/radio/stations", map[string]any{
		"name": "Loopback FM", "streamUrl": "http://198.51.100.20/stream",
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	st := decode[RadioStation](t, resp)
	h.svc.Radio.NoteRadioMeta(st.Pid, "Charlie Parker - Ornithology", logo.URL+"/station.png")

	deadline := time.Now().Add(10 * time.Second)
	for {
		resp := get(t, h.ts, "/api/v1/radio/stations/"+st.Pid+"/play-info", h.token)
		pi := decode[RadioPlayInfo](t, resp)
		if pi.NowPlayingArtKey != nil && pi.NowPlayingArtSource != nil &&
			pi.NowPlayingArtSource.Source == "enrichment" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("play-info never answered the lookup's cover: key %v source %+v",
				pi.NowPlayingArtKey, pi.NowPlayingArtSource)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A refusal the client can act on says what it is: a second station on
// a stream URL the library already holds is a conflict, and the protocol
// error carries the service's sentence instead of "the operation failed".
func TestSubsonicDuplicateStationSaysWhy(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	secret := newSubsonicSecret(t, h)
	create := "&name=Deck+FM&streamUrl=" + "http%3A%2F%2F198.51.100.9%2Fstream"
	var env struct {
		Status string `json:"status"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	subsonicJSON(t, h, "createInternetRadioStation", secret, create, &env)
	if env.Status != "ok" {
		t.Fatalf("first create = %+v", env)
	}
	subsonicJSON(t, h, "createInternetRadioStation", secret, create, &env)
	if env.Status != "failed" || env.Error == nil {
		t.Fatalf("duplicate create = %+v, want a refusal", env)
	}
	if !strings.Contains(env.Error.Message, "already exists") {
		t.Fatalf("duplicate create says %q, want the conflict's own sentence", env.Error.Message)
	}
}
