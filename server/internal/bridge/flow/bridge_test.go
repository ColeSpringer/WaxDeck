package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/auth"
)

// staticResolver serves one fixed source for any pid.
type staticResolver struct{ src Source }

func (r staticResolver) StreamSource(context.Context, string, string) (Source, error) {
	return r.src, nil
}

// capsJSON is what the fake sidecar reports. aac is an output because
// the one format whose container and codec can disagree is aac, wav
// because the jukebox forces it, and voice is a dynamics mode because a
// boosted stream is the case where forcing the source's own format is
// still a real encode.
func capsJSON() string {
	return `{"schemaVersion":1,
		"outputs":[{"name":"flac","live":true},{"name":"opus","live":true},
			{"name":"mp3","live":true},{"name":"aac","live":true},{"name":"wav","live":true}],
		"delivery":{"progressive":true,"cutFormats":["opus","aac"]},
		"dsp":{"dynamics":["off","voice"],"gainMaxVoiceDb":24}}`
}

func newTestBridge(t *testing.T, upstream http.HandlerFunc, src Source) *Bridge {
	t.Helper()
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/caps" {
			fmt.Fprint(w, capsJSON())
			return
		}
		upstream(w, r)
	}))
	t.Cleanup(fake.Close)

	b, err := New(context.Background(), Config{
		BaseURL:  fake.URL,
		APIKey:   "key",
		Roots:    []Root{{Name: "lib", Path: filepath.Dir(src.Path)}},
		Tokens:   auth.NewMediaTokens([]byte("test-secret-test-secret-test-sec"), 0),
		Resolver: staticResolver{src},
	})
	if err != nil {
		t.Fatal(err)
	}
	connect(t, b)
	// A gate that admits everything, since a bridge without one refuses
	// every token; a test about the gate wires its own.
	b.SetTranscodeGate(&fakeGate{})
	return b
}

// shapedURL mints a stream URL carrying parameters the mint would not
// choose itself, for tests of the fetch side's own handling of them: the
// token binds them, so appending one to a minted URL is an edit the
// fetch refuses.
func shapedURL(t *testing.T, b *Bridge, pid string, params url.Values) string {
	t.Helper()
	shape := streamShape(params)
	token, _ := b.tokens.MintFor(auth.MediaClaims{User: "us-1", Purpose: auth.PurposeStream, PID: pid, Shape: shape}, 0)
	return "/media/stream?pid=" + url.QueryEscape(pid) + "&mt=" + url.QueryEscape(token) + "&" + shape
}

func tokenURL(t *testing.T, b *Bridge, pid string) string {
	t.Helper()
	info, err := b.PlayInfoFor(context.Background(), "us-1", pid, PlayOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return info.URL
}

func TestStreamStaleRewrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "song.flac")
	if err := os.WriteFile(path, []byte("flacbytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := Source{Path: path, Size: 9, MTimeNS: 42, Codec: "flac", Container: "flac"}

	// The upstream answers every stream with WaxFlow's 410 envelope.
	b := newTestBridge(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGone)
		fmt.Fprint(w, `{"error":"the source changed","code":"source-changed","schemaVersion":1}`)
	}, src)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", tokenURL(t, b, "tr-X"), nil)
	b.ServeStream(rec, req)

	if rec.Code != http.StatusGone {
		t.Fatalf("status = %d, want 410", rec.Code)
	}
	var e struct{ Code, Message string }
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	if e.Code != "stream-stale" {
		t.Fatalf("code = %q, want stream-stale", e.Code)
	}
}

func TestVirtualTrackWindow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "album.flac")
	if err := os.WriteFile(path, []byte("cuerip"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := Source{
		Path: path, Size: 6, MTimeNS: 7,
		Virtual: true, FromSample: 44100, ToSample: 88200,
		Codec: "flac", Container: "flac",
	}

	var got url.Values
	b := newTestBridge(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		io.WriteString(w, "windowed")
	}, src)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", tokenURL(t, b, "tr-X"), nil)
	b.ServeStream(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	if got.Get("from") != "44100" || got.Get("to") != "88200" {
		t.Fatalf("window params = from=%s to=%s", got.Get("from"), got.Get("to"))
	}
	// A virtual span must name its format; auto would disqualify the cut.
	if got.Get("format") != "flac" {
		t.Fatalf("format = %q, want flac", got.Get("format"))
	}
	if got.Get("id") != "6-7" {
		t.Fatalf("id pin = %q, want 6-7", got.Get("id"))
	}
	if got.Get("src") != "lib/album.flac" {
		t.Fatalf("src = %q", got.Get("src"))
	}
}

// wantEnvelope asserts a refusal in WaxDeck's {code, message} envelope:
// the body a player reads to tell a refusal from a bad file.
func wantEnvelope(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d: %s", rec.Code, status, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("content type = %q, want application/json", ct)
	}
	var e struct{ Code, Message string }
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	if e.Code != code || e.Message == "" {
		t.Fatalf("envelope = %+v, want code %q and a message", e, code)
	}
}

// The stream route's own refusals carry the envelope too: the gate's
// session limit, and the proxy's answer when the engine cannot be reached.
func TestStreamRefusalBodiesCarryTheEnvelope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "song.flac")
	if err := os.WriteFile(path, []byte("flacbytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := Source{Path: path, Size: 9, MTimeNS: 1, Codec: "flac", Container: "flac", BitrateKbps: 900}
	capped := func(b *Bridge) string {
		info, err := b.PlayInfoFor(context.Background(), "us-1", "tr-X", PlayOptions{MaxBitrateKbps: 128})
		if err != nil {
			t.Fatal(err)
		}
		return info.URL
	}

	b := newTestBridge(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "audio") }, src)
	b.SetTranscodeGate(&fakeGate{refuse: true})
	rec := httptest.NewRecorder()
	b.ServeStream(rec, httptest.NewRequest("GET", capped(b), nil))
	wantEnvelope(t, rec, http.StatusTooManyRequests, "transcode-limited")

	// An engine that drops the connection without answering.
	b = newTestBridge(t, func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}, src)
	rec = httptest.NewRecorder()
	b.ServeStream(rec, httptest.NewRequest("GET", capped(b), nil))
	wantEnvelope(t, rec, http.StatusBadGateway, "internal")
}

// A stream the engine refuses answers in the API's envelope, never the
// engine's own body, which names the file it could not open; the status a
// player acts on stays, and so does what a range refusal says of the
// stream's length. A share visitor and a joined stream's first part are
// answered the same way.
func TestStreamRefusalsNameNothingOfTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "song.flac")
	if err := os.WriteFile(path, []byte("flacbytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := Source{Path: path, Size: 9, MTimeNS: 1, Codec: "flac", Container: "flac"}
	const moved = `{"error":"source: no such file: openat Artist Name/Album Title (2001)/01 Track Title.flac: no such file or directory","code":"not-found","schemaVersion":1}`
	for name, c := range map[string]struct {
		status     int
		body       string
		header     map[string]string
		wantStatus int
		wantCode   string
		wantHeader map[string]string
	}{
		"a file that moved":       {status: 404, body: moved, wantStatus: 404, wantCode: "not-found"},
		"a file it cannot decode": {status: 422, body: `{"error":"decode Artist Name/x.flac: bad frame","code":"malformed-input"}`, wantStatus: 422, wantCode: "invalid-request"},
		"a file it cannot read":   {status: 500, body: `{"error":"source: open Artist Name/x.flac: permission denied","code":"source-unreadable"}`, wantStatus: 500, wantCode: "internal"},
		"a range past the end": {status: 416, body: `{"error":"range past Artist Name/x.flac","code":"invalid-request"}`,
			header: map[string]string{"Content-Range": "bytes */9"}, wantStatus: 416, wantCode: "invalid-request",
			wantHeader: map[string]string{"Content-Range": "bytes */9"}},
		"an engine catalog away": {status: 503, body: `{"error":"catalog for Artist Name unavailable","code":"catalog-unavailable"}`,
			header: map[string]string{"Retry-After": "2"}, wantStatus: 503, wantCode: "internal",
			wantHeader: map[string]string{"Retry-After": "2"}},
	} {
		t.Run(name, func(t *testing.T) {
			refuse := func(w http.ResponseWriter, r *http.Request) {
				for k, v := range c.header {
					w.Header().Set(k, v)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				io.WriteString(w, c.body)
			}
			check := func(how string, rec *httptest.ResponseRecorder) {
				t.Helper()
				wantEnvelope(t, rec, c.wantStatus, c.wantCode)
				for _, leak := range []string{"Artist", "openat", "source", c.body} {
					if strings.Contains(rec.Body.String(), leak) {
						t.Errorf("%s: answer %q carries %q", how, rec.Body.String(), leak)
					}
				}
				for k, v := range c.wantHeader {
					if got := rec.Header().Get(k); got != v {
						t.Errorf("%s: %s = %q, want %q", how, k, got, v)
					}
				}
			}
			b := newTestBridge(t, refuse, src)
			rec := httptest.NewRecorder()
			b.ServeStream(rec, httptest.NewRequest("GET", tokenURL(t, b, "tr-X"), nil))
			check("a stream", rec)
			rec = httptest.NewRecorder()
			b.ServeShareStream(rec, httptest.NewRequest("GET", "/s/x/stream", nil), "tr-X", "us-1")
			check("a share", rec)

			bk := threeParts(t)
			jb, _ := newJoinedBridge(t, refuse, bk)
			info, _ := mintJoined(t, jb, PlayOptions{})
			check("a joined stream", fetchJoined(t, jb, httptest.NewRequest("GET", info.URL, nil)))
		})
	}
}

// A stream from a library whose folder the engine cannot open (an
// unplugged drive, a dropped NAS mount) says so, keeping the 503 and when
// to come back, so a player retries and an administrator reads why.
func TestAStreamFromAFolderTheEngineCannotOpenSaysSo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "song.flac")
	if err := os.WriteFile(path, []byte("flacbytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := Source{Path: path, Size: 9, MTimeNS: 1, Codec: "flac", Container: "flac"}
	b := newTestBridge(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "2")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"error":"root \"lib\" is unavailable: open /music: no such file or directory","code":"root-unavailable","schemaVersion":1}`)
	}, src)
	for how, serve := range map[string]func(*httptest.ResponseRecorder){
		"a stream": func(rec *httptest.ResponseRecorder) {
			b.ServeStream(rec, httptest.NewRequest("GET", tokenURL(t, b, "tr-X"), nil))
		},
		"a share": func(rec *httptest.ResponseRecorder) {
			b.ServeShareStream(rec, httptest.NewRequest("GET", "/s/x/stream", nil), "tr-X", "us-1")
		},
	} {
		rec := httptest.NewRecorder()
		serve(rec)
		wantEnvelope(t, rec, http.StatusServiceUnavailable, "internal")
		if got := rec.Header().Get("Retry-After"); got != "2" {
			t.Errorf("%s: Retry-After = %q, want the engine's 2", how, got)
		}
		if body := rec.Body.String(); !strings.Contains(body, "folder is not available to the streaming engine") || strings.Contains(body, "/music") {
			t.Errorf("%s: answer %q, want it to say the folder is not available, naming no path", how, body)
		}
	}
}

// An item under a root the bridge does not map (a library the engine
// refused) mints no engine URL, whose fetch could only fail: play-info
// answers as it does with the engine away, so the original plays directly.
func TestAnItemUnderARootTheEngineDoesNotMapPlaysDirectly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "song.flac")
	if err := os.WriteFile(path, []byte("flacbytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := Source{Path: path, Size: 9, MTimeNS: 1, Codec: "flac", Container: "flac", BitrateKbps: 900}
	b := newTestBridge(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "audio") }, src)
	b.applyRoots(nil, []string{"lib"})
	for how, opts := range map[string]PlayOptions{
		"a stream":         {},
		"a capped stream":  {MaxBitrateKbps: 128},
		"an HLS rendering": {MaxBitrateKbps: 128, HLS: true},
	} {
		if _, err := b.PlayInfoFor(context.Background(), "us-1", "tr-X", opts); !errors.Is(err, ErrEngineDown) {
			t.Errorf("%s: play-info = %v, want ErrEngineDown so the original plays directly", how, err)
		}
	}
}

// The engine refusing the key this server presents is the server's own
// trouble, which no fresh URL cures: a stream answers what it answers
// with the engine out of reach, never the expired sign-in a 401 reads as,
// and the log names the key so an administrator can find it.
func TestAnEngineRefusingThisServersKeyIsTheServersTrouble(t *testing.T) {
	path := filepath.Join(t.TempDir(), "song.flac")
	if err := os.WriteFile(path, []byte("flacbytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := Source{Path: path, Size: 9, MTimeNS: 1, Codec: "flac", Container: "flac"}
	for name, c := range map[string]struct {
		status int
		body   string
	}{
		"a key it does not hold":   {http.StatusUnauthorized, `{"error":"missing or invalid API key","code":"unauthorized","schemaVersion":1}`},
		"a credential it rejected": {http.StatusForbidden, `{"error":"signed URLs are not enabled on this daemon","code":"signature-invalid","schemaVersion":1}`},
	} {
		t.Run(name, func(t *testing.T) {
			refuse := func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				io.WriteString(w, c.body)
			}
			var logged strings.Builder
			check := func(how string, rec *httptest.ResponseRecorder) {
				t.Helper()
				wantEnvelope(t, rec, http.StatusBadGateway, "internal")
				if !strings.Contains(logged.String(), "API key") {
					t.Errorf("%s: nothing logged about the key: %q", how, logged.String())
				}
				logged.Reset()
			}
			b := newTestBridge(t, refuse, src)
			b.log = slog.New(slog.NewTextHandler(&logged, nil))
			rec := httptest.NewRecorder()
			b.ServeStream(rec, httptest.NewRequest("GET", tokenURL(t, b, "tr-X"), nil))
			check("a stream", rec)
			rec = httptest.NewRecorder()
			b.ServeShareStream(rec, httptest.NewRequest("GET", "/s/x/stream", nil), "tr-X", "us-1")
			check("a share", rec)

			jb, _ := newJoinedBridge(t, refuse, threeParts(t))
			jb.log = slog.New(slog.NewTextHandler(&logged, nil))
			info, _ := mintJoined(t, jb, PlayOptions{})
			check("a joined stream", fetchJoined(t, jb, httptest.NewRequest("GET", info.URL, nil)))
		})
	}
}

func TestStreamRejectsBadToken(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "song.mp3")
	if err := os.WriteFile(path, []byte("mp3"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := Source{Path: path, Size: 3, MTimeNS: 1, Codec: "mp3", Container: "mp3"}
	b := newTestBridge(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "never reached")
	}, src)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/media/stream?pid=tr-X&mt=bogus", nil)
	b.ServeStream(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if !json.Valid(rec.Body.Bytes()) {
		t.Fatalf("401 body is not structured JSON: %q", rec.Body.String())
	}
}

// Forcing the format the file already holds is a copy of the source,
// not a transcode: the auto shape stands, nothing is admitted, and the
// original bytes serve. Every other spelling of "force" engages the
// engine, which is what a session slot pays for.
func TestForcedFormatMatchingSourceTakesNoSlot(t *testing.T) {
	quiet := -30.0
	cases := []struct {
		name         string
		file         string
		src          Source
		format       string
		boost        bool
		encode       bool
		wantAdmitted int
		// The format the sidecar is asked for; auto is the direct play.
		wantEngine string
	}{
		{
			name:       "the source's own format is a copy",
			file:       "song.flac",
			src:        Source{Codec: "flac", Container: "flac"},
			format:     "flac",
			wantEngine: "auto",
		},
		{
			// A cut of an original, or a cap landing in the file's own
			// format: the mint's marker, not the rate, says so.
			name:         "the source's own format marked an encode",
			file:         "song.flac",
			src:          Source{Codec: "flac", Container: "flac"},
			format:       "flac",
			encode:       true,
			wantAdmitted: 1,
			wantEngine:   "flac",
		},
		{
			name:         "a real transcode admits",
			file:         "song.flac",
			src:          Source{Codec: "flac", Container: "flac"},
			format:       "mp3",
			wantAdmitted: 1,
			wantEngine:   "mp3",
		},
		{
			// Same codec, another wrapper: the engine has to reframe it.
			name:         "a remux admits",
			file:         "song.aac",
			src:          Source{Codec: "aac", Container: "aac (adts)"},
			format:       "aac",
			wantAdmitted: 1,
			wantEngine:   "aac",
		},
		{
			name:         "a virtual track has no whole file to copy",
			file:         "album.flac",
			src:          Source{Codec: "flac", Container: "flac", Virtual: true, FromSample: 44100, ToSample: 88200},
			format:       "flac",
			wantAdmitted: 1,
			wantEngine:   "flac",
		},
		{
			name:         "voice boost is a stage the stored bytes do not carry",
			file:         "episode.flac",
			src:          Source{Codec: "flac", Container: "flac", SpokenWord: true, IntegratedLUFS: &quiet},
			format:       "flac",
			boost:        true,
			wantAdmitted: 1,
			wantEngine:   "flac",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, tc.file)
			if err := os.WriteFile(path, []byte("bytes"), 0o644); err != nil {
				t.Fatal(err)
			}
			src := tc.src
			src.Path, src.Size, src.MTimeNS = path, 5, 1

			var got url.Values
			b := newTestBridge(t, func(w http.ResponseWriter, r *http.Request) {
				got = r.URL.Query()
				io.WriteString(w, "served")
			}, src)
			gate := &fakeGate{}
			b.SetTranscodeGate(gate)

			params := url.Values{"fmt": {tc.format}}
			if tc.boost {
				params.Set("vb", "1")
			}
			if tc.encode {
				params.Set("enc", "1")
			}
			u := shapedURL(t, b, "tr-X", params)
			rec := httptest.NewRecorder()
			b.ServeStream(rec, httptest.NewRequest("GET", u, nil))
			if rec.Code != 200 || rec.Body.String() != "served" {
				t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
			}
			if gate.acquired != tc.wantAdmitted {
				t.Fatalf("admissions = %d, want %d", gate.acquired, tc.wantAdmitted)
			}
			if got.Get("format") != tc.wantEngine {
				t.Fatalf("engine format = %q, want %q", got.Get("format"), tc.wantEngine)
			}
		})
	}
}

// The mint side of the same rule: a forced format naming the file's own
// never reaches the URL, so the client is told the container's real
// media type and the stream stays seekable.
func TestPlayInfoDropsForcedFormatMatchingSource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "song.flac")
	if err := os.WriteFile(path, []byte("bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := Source{Path: path, Size: 5, MTimeNS: 1, Codec: "flac", Container: "flac"}
	b := newTestBridge(t, func(http.ResponseWriter, *http.Request) {}, src)

	info, err := b.PlayInfoFor(context.Background(), "us-1", "tr-X", PlayOptions{ForceFormat: "flac"})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(info.URL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("fmt") != "" {
		t.Fatalf("URL = %s, want no format hint", info.URL)
	}
	if !info.Seekable || info.MimeType != "audio/flac" {
		t.Fatalf("info = %+v, want a seekable audio/flac direct play", info)
	}

	// The counterexample, on the same source: a format the file is not.
	info, err = b.PlayInfoFor(context.Background(), "us-1", "tr-X", PlayOptions{ForceFormat: "mp3"})
	if err != nil {
		t.Fatal(err)
	}
	u, err = url.Parse(info.URL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("fmt") != "mp3" || info.MimeType != "audio/mpeg" {
		t.Fatalf("forced mp3 = %s / %s", info.URL, info.MimeType)
	}
}

// windowQuery serves one virtual source through serve and answers the
// query the sidecar was sent.
func windowQuery(t *testing.T, from, to int64, serve func(*Bridge, *httptest.ResponseRecorder)) url.Values {
	t.Helper()
	path := filepath.Join(t.TempDir(), "album.flac")
	if err := os.WriteFile(path, []byte("cuerip"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := Source{
		Path: path, Size: 6, MTimeNS: 7,
		Virtual: true, FromSample: from, ToSample: to,
		Codec: "flac", Container: "flac",
	}
	var got url.Values
	b := newTestBridge(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		io.WriteString(w, "windowed")
	}, src)
	rec := httptest.NewRecorder()
	serve(b, rec)
	if rec.Code != 200 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	return got
}

func TestVirtualWindowBoundsReachTheSidecar(t *testing.T) {
	paths := map[string]func(*testing.T) func(*Bridge, *httptest.ResponseRecorder){
		"stream": func(t *testing.T) func(*Bridge, *httptest.ResponseRecorder) {
			return func(b *Bridge, rec *httptest.ResponseRecorder) {
				b.ServeStream(rec, httptest.NewRequest("GET", tokenURL(t, b, "tr-X"), nil))
			}
		},
		"share": func(*testing.T) func(*Bridge, *httptest.ResponseRecorder) {
			return func(b *Bridge, rec *httptest.ResponseRecorder) {
				b.ServeShareStream(rec, httptest.NewRequest("GET", "/share/stream", nil), "tr-X", "us-1")
			}
		},
		"analysis": func(*testing.T) func(*Bridge, *httptest.ResponseRecorder) {
			return func(b *Bridge, rec *httptest.ResponseRecorder) {
				b.ServeAnalysisAudio(rec, httptest.NewRequest("GET", "/media/analysis/tr-X?format=flac", nil), "tr-X")
			}
		},
	}
	for name, serve := range paths {
		t.Run(name, func(t *testing.T) {
			closed := windowQuery(t, 44100, 88200, serve(t))
			if closed.Get("from") != "44100" || closed.Get("to") != "88200" {
				t.Errorf("closed window sent from=%q to=%q", closed.Get("from"), closed.Get("to"))
			}
			// The last track of a rip runs to the end, which the sidecar
			// reads from an absent to; to=0 is the empty span it refuses.
			open := windowQuery(t, 88200, 0, serve(t))
			if open.Get("from") != "88200" || open.Has("to") {
				t.Errorf("open window sent from=%q to=%q", open.Get("from"), open.Get("to"))
			}
		})
	}
}

// The stream fetch re-runs the token's mint-time check through the gate:
// a refused account or credential is a bad token, an item the account
// may no longer have is not found, and either way nothing reaches the
// engine.
func TestServeStreamAsksTheGate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "song.flac")
	if err := os.WriteFile(path, []byte("flacbytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	reached := 0
	b := newTestBridge(t, func(w http.ResponseWriter, r *http.Request) {
		reached++
		io.WriteString(w, "served")
	}, Source{Path: path, Size: 9, MTimeNS: 1, Codec: "flac", Container: "flac"})
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	info, err := b.PlayInfoFor(context.Background(), "us-1", "tr-X", PlayOptions{Cred: "se:se-1"})
	if err != nil {
		t.Fatal(err)
	}
	fetch := func() int {
		rec := httptest.NewRecorder()
		b.ServeStream(rec, httptest.NewRequest("GET", info.URL, nil))
		return rec.Code
	}
	if got := fetch(); got != http.StatusOK || reached != 1 {
		t.Fatalf("an authorized fetch = %d (engine reached %d), want 200", got, reached)
	}
	want := auth.MediaClaims{User: "us-1", Cred: "se:se-1", Purpose: auth.PurposeStream, PID: "tr-X"}
	if len(gate.authorized) != 1 {
		t.Fatalf("the gate was asked %d times, want 1", len(gate.authorized))
	}
	got := gate.authorized[0]
	got.Exp = time.Time{}
	if got != want {
		t.Errorf("the gate was asked about %+v, want %+v", got, want)
	}

	gate.authErr = fmt.Errorf("disabled: %w", auth.ErrMediaRevoked)
	if got := fetch(); got != http.StatusUnauthorized {
		t.Errorf("a revoked account's fetch = %d, want 401", got)
	}
	gate.authErr = fmt.Errorf("out of reach: %w", ErrMediaRefused)
	if got := fetch(); got != http.StatusNotFound {
		t.Errorf("an unreachable item's fetch = %d, want 404", got)
	}
	// A check that could not be made (a database stall) is the server's
	// trouble, which a player retries, not a verdict on the item; a
	// catalog handed to maintenance says so, as the other media routes do.
	gate.authErr = errors.New("database is locked")
	if got := fetch(); got != http.StatusInternalServerError {
		t.Errorf("a fetch whose check failed = %d, want 500", got)
	}
	gate.authErr = fmt.Errorf("handed off: %w", ErrCatalogMaintenance)
	if got := fetch(); got != http.StatusServiceUnavailable {
		t.Errorf("a fetch during catalog maintenance = %d, want 503", got)
	}
	if reached != 1 {
		t.Errorf("refused fetches reached the engine %d times", reached-1)
	}
}

// A share's player asks for the cut of a trimmed track or for its file, and the
// analysis worker is sent the file, whose audio its answer is kept by.
func TestATrimmedTrackIsCutOnlyWhereItIsAskedFor(t *testing.T) {
	t.Parallel()
	var engine sidecar
	b := newTestBridge(t, engine.serve, cutSource(t, "song.mp3", Source{
		Codec: "mp3", Container: "mp3", SampleRate: 44100, FileDurationMS: 5000,
		Trimmed: true, FromSample: 44100, ToSample: 88200, StartMS: 1000, EndMS: 2000, DurationMS: 1000,
	}))
	for name, c := range map[string]struct {
		serve  func(http.ResponseWriter, *http.Request)
		url    string
		format string
		from   string
	}{
		"a share's file": {func(w http.ResponseWriter, r *http.Request) { b.ServeShareStream(w, r, "tr-X", "us-1") },
			"/s/x/stream?i=0", "auto", ""},
		"a share's cut": {func(w http.ResponseWriter, r *http.Request) { b.ServeShareStream(w, r, "tr-X", "us-1") },
			"/s/x/stream?i=0&cut=1", "opus", "44100"},
		"the worker's audio": {func(w http.ResponseWriter, r *http.Request) { b.ServeAnalysisAudio(w, r, "tr-X") },
			"/media/analysis/tr-X", "wav", ""},
	} {
		engine.got = nil
		rec := httptest.NewRecorder()
		c.serve(rec, httptest.NewRequest("GET", c.url, nil))
		if rec.Code != http.StatusOK || len(engine.got) != 1 {
			t.Fatalf("%s = %d: %s", name, rec.Code, rec.Body.String())
		}
		if got := engine.got[0]; got.Get("format") != c.format || got.Get("from") != c.from || got.Has("to") != (c.from != "") {
			t.Errorf("%s reached the engine as %v, want %s from %q", name, got, c.format, c.from)
		}
	}
}
