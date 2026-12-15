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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/auth"
)

// partSpec is one part of a test book: what the catalog says of it.
type partSpec struct {
	name        string
	d           time.Duration
	codec       string
	bitrateKbps int
	rate, ch    int
	lufs        *float64
}

// book is a multi-file book on disk, its catalog layout and its parts'
// stored loudness (read as the service reads it, apart from the layout),
// and the engine's side of minting it: every mint's members in order, and
// how the next mint answers ("" mints, "pending" leaves it measuring,
// "measured" measures it within a poll, "drop" loses the engine
// mid-request, anything else is the engine refusing it under that code).
type book struct {
	dir      string
	parts    []Part
	loudness map[string]*float64
	mu       sync.Mutex
	mints    [][]string
	mint     string
	// measure is how long a "measured" mint's job runs before it is done.
	measure  time.Duration
	mintedAt time.Time
}

func newBook(t *testing.T, specs ...partSpec) *book {
	t.Helper()
	bk := &book{dir: t.TempDir(), loudness: map[string]*float64{}}
	for _, s := range specs {
		path := filepath.Join(bk.dir, s.name+".mp3")
		if err := os.WriteFile(path, []byte(s.name), 0o644); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		bk.parts = append(bk.parts, Part{
			FilePID: "fi-" + s.name,
			Src: Source{
				Path: path, Size: fi.Size(), MTimeNS: fi.ModTime().UnixNano(),
				Codec: s.codec, Container: s.codec, BitrateKbps: s.bitrateKbps,
				DurationMS: s.d.Milliseconds(), SpokenWord: true,
			},
			Rate: s.rate, Channels: s.ch,
		})
		bk.loudness[path] = s.lufs
	}
	return bk
}

// FillLoudness reads a part's stored loudness, which StreamParts leaves
// out.
func (bk *book) FillLoudness(_ context.Context, src *Source) {
	src.IntegratedLUFS = bk.loudness[src.Path]
}

func (bk *book) StreamSource(_ context.Context, _, filePID string) (Source, error) {
	for _, p := range bk.parts {
		if filePID == "" || p.FilePID == filePID {
			return p.Src, nil
		}
	}
	return Source{}, errors.New("no such part")
}

func (bk *book) StreamParts(context.Context, string) ([]Part, error) { return bk.parts, nil }

func (bk *book) minted() [][]string {
	bk.mu.Lock()
	defer bk.mu.Unlock()
	return slices.Clone(bk.mints)
}

// mintTimeline answers POST /hls/timeline as the engine does: the same
// digest for the same members.
func (bk *book) mintTimeline(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Srcs []struct {
			Src string `json:"src"`
		} `json:"srcs"`
		CrossfadeSeconds float64 `json:"crossfadeSeconds"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	var srcs []string
	for _, s := range req.Srcs {
		srcs = append(srcs, s.Src)
	}
	bk.mu.Lock()
	bk.mints = append(bk.mints, srcs)
	bk.mintedAt = time.Now()
	mint := bk.mint
	bk.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case req.CrossfadeSeconds != 0:
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"code":"invalid-request","error":"a book has no crossfade"}`)
	case mint == "pending" || mint == "measured":
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"schemaVersion":2,"id":"measure1","state":"queued"}`)
	case mint == "drop":
		conn, _, _ := http.NewResponseController(w).Hijack()
		conn.Close()
	case mint == "root-unavailable":
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, `{"code":%q,"error":"root lib is not mounted"}`, mint)
	case mint != "":
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprintf(w, `{"code":%q,"error":"will not render lib/one.mp3"}`, mint)
	default:
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(timelineOf(srcs))
	}
}

// timelineOf is the engine's timeline of srcs.
func timelineOf(srcs []string) map[string]any {
	return map[string]any{
		"schemaVersion": 1, "tl": "tl-" + strings.Join(srcs, "+"), "members": len(srcs),
		"durationSeconds": 15.0, "envelopeRate": 44100,
	}
}

// job answers the measuring job's state: done with the last mint's
// timeline once it has measured for bk.measure, else running on.
func (bk *book) job(w http.ResponseWriter) {
	bk.mu.Lock()
	mint := bk.mint
	measuring := time.Since(bk.mintedAt) < bk.measure
	var srcs []string
	if len(bk.mints) > 0 {
		srcs = bk.mints[len(bk.mints)-1]
	}
	bk.mu.Unlock()
	if mint != "measured" || measuring {
		fmt.Fprint(w, `{"schemaVersion":2,"id":"measure1","state":"running"}`)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{
		"schemaVersion": 2, "id": "measure1", "type": "timeline", "state": "done", "timeline": timelineOf(srcs),
	})
}

// joinedCapsJSON is capsJSON from an engine that streams a timeline
// progressively.
func joinedCapsJSON() string {
	return strings.Replace(capsJSON(), `"progressive":true`, `"progressive":true,"timelines":true,"timelineStream":true`, 1)
}

// newJoinedBridge is newTestBridge over a book, the engine stand-in
// minting its timelines and engine answering every other request.
func newJoinedBridge(t *testing.T, engine http.HandlerFunc, bk *book) (*Bridge, *fakeGate) {
	t.Helper()
	return newJoinedBridgeWith(t, joinedCapsJSON(), engine, bk)
}

func newJoinedBridgeWith(t *testing.T, caps string, engine http.HandlerFunc, bk *book) (*Bridge, *fakeGate) {
	t.Helper()
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/caps":
			fmt.Fprint(w, caps)
		case "/hls/timeline":
			bk.mintTimeline(w, r)
		case "/jobs/measure1":
			bk.job(w)
		default:
			engine(w, r)
		}
	}))
	t.Cleanup(fake.Close)
	b, err := New(context.Background(), Config{
		BaseURL:            fake.URL,
		APIKey:             "key",
		Roots:              []Root{{Name: "lib", Path: bk.dir}},
		Tokens:             auth.NewMediaTokens([]byte("test-secret-test-secret-test-sec"), 0),
		Resolver:           bk,
		TimelineInlineWait: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Past the inline wait, as a book's is past a queue's; no test waits a
	// real one out.
	b.joinedWait = 500 * time.Millisecond
	connect(t, b)
	gate := &fakeGate{}
	b.SetTranscodeGate(gate)
	return b, gate
}

// mintJoined mints the book as one stream and answers the info and the
// parameters its URL carries.
func mintJoined(t *testing.T, b *Bridge, opts PlayOptions) (PlayInfo, url.Values) {
	t.Helper()
	info, err := b.JoinedPlayInfo(context.Background(), "us-1", "bk-X", opts)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(info.URL)
	if err != nil {
		t.Fatal(err)
	}
	return info, u.Query()
}

// threeParts is the book most tests play: 4, 5 and 6 s of 64 kbps AAC.
func threeParts(t *testing.T) *book {
	return newBook(t,
		partSpec{name: "one", d: 4 * time.Second, codec: "aac", bitrateKbps: 64},
		partSpec{name: "two", d: 5 * time.Second, codec: "aac", bitrateKbps: 64},
		partSpec{name: "three", d: 6 * time.Second, codec: "aac", bitrateKbps: 64})
}

// threeRefs is threeParts' members as the engine knows them, in order.
var threeRefs = []string{"lib/one.mp3", "lib/two.mp3", "lib/three.mp3"}

// A book in parts mints as one stream over the whole book, started on
// the book's own clock to the millisecond, all of it MP3.
func TestJoinedPlayInfoMintsTheWholeBookAsOneStream(t *testing.T) {
	b, _ := newJoinedBridge(t, http.NotFound, threeParts(t))
	info, q := mintJoined(t, b, PlayOptions{StartMS: 6500})
	if q.Has("f") || q.Get("join") != "1" || q.Get("fmt") != "mp3" || q.Get("t") != "6.5" {
		t.Fatalf("minted %s, want the book joined as mp3 from 6.5 s", info.URL)
	}
	if info.MimeType != "audio/mpeg" || info.Seekable || info.StartOffsetMS != 6500 || info.DurationMS != 15_000 {
		t.Fatalf("info = %+v, want unseekable audio/mpeg of the 15 s book, from 6.5 s in", info)
	}
	// Past the end, the book's last millisecond.
	for start, want := range map[int64]string{630: "0.63", 999_999: "14.999"} {
		info, q := mintJoined(t, b, PlayOptions{StartMS: start})
		if wantMS, _ := strconv.ParseFloat(want, 64); q.Get("t") != want || info.StartOffsetMS != int64(wantMS*1000+0.5) {
			t.Errorf("a start %d ms in = t %q, offset %d; want %s", start, q.Get("t"), info.StartOffsetMS, want)
		}
	}

	info, q = mintJoined(t, b, PlayOptions{})
	if q.Get("join") != "1" || q.Has("t") || info.DurationMS != 15_000 || info.StartOffsetMS != 0 {
		t.Fatalf("from the top: %s (%+v), want the whole book uncut", info.URL, info)
	}
}

// The rate is the book's own, lowered and never raised by a client cap
// and the account's ceiling. A lossless or unmeasured part holds the book
// at the top rate.
func TestJoinedPlayInfoTakesTheBooksOwnRate(t *testing.T) {
	lossy := newBook(t,
		partSpec{name: "a", d: time.Second, codec: "mp3", bitrateKbps: 64},
		partSpec{name: "b", d: time.Second, codec: "mp3", bitrateKbps: 96})
	lossless := newBook(t,
		partSpec{name: "a", d: time.Second, codec: "mp3", bitrateKbps: 64},
		partSpec{name: "b", d: time.Second, codec: "flac", bitrateKbps: 900})
	unmeasured := newBook(t,
		partSpec{name: "a", d: time.Second, codec: "mp3", bitrateKbps: 64},
		partSpec{name: "b", d: time.Second, codec: "mp3"})
	for _, c := range []struct {
		name    string
		bk      *book
		cap     int
		ceiling int
		want    string
	}{
		{"the highest part's own", lossy, 0, 0, "96"},
		{"a cap above it", lossy, 128, 0, "96"},
		{"a cap below it", lossy, 48, 0, "48"},
		{"a cap below any codec's floor", lossy, 8, 0, "32"},
		{"the account's ceiling", lossy, 0, 40, "40"},
		{"a lossless part", lossless, 0, 0, "320"},
		{"a lossless part under a huge cap", lossless, 9999, 0, "320"},
		{"an unmeasured part", unmeasured, 0, 0, "320"},
	} {
		b, gate := newJoinedBridge(t, http.NotFound, c.bk)
		gate.ceiling = c.ceiling
		_, q := mintJoined(t, b, PlayOptions{MaxBitrateKbps: c.cap})
		if q.Get("br") != c.want {
			t.Errorf("%s: br = %q, want %s", c.name, q.Get("br"), c.want)
		}
	}
}

// An engine that streams no timeline cannot join a book: the mint says
// so as an engine away does, and so does a fetch.
func TestJoinedStreamNeedsAnEngineThatStreamsTimelines(t *testing.T) {
	bk := threeParts(t)
	var asked atomic.Int32
	b, _ := newJoinedBridgeWith(t, capsJSON(), func(http.ResponseWriter, *http.Request) { asked.Add(1) }, bk)
	if _, err := b.JoinedPlayInfo(context.Background(), "us-1", "bk-X", PlayOptions{}); !errors.Is(err, ErrEngineDown) {
		t.Fatalf("JoinedPlayInfo = %v, want ErrEngineDown", err)
	}
	rec := httptest.NewRecorder()
	b.ServeStream(rec, httptest.NewRequest("GET", shapedURL(t, b, "bk-X", url.Values{"join": {"1"}, "fmt": {"mp3"}, "br": {"64"}}), nil))
	decodeEngineDown(t, rec)
	if asked.Load() != 0 || len(bk.minted()) != 0 {
		t.Fatalf("the engine was asked %d times and minted %d timelines", asked.Load(), len(bk.minted()))
	}
}

// engine stands in for the sidecar's /stream under joined fetches: it
// serves a timeline's rendering and records every request in order.
type engine struct {
	mu  sync.Mutex
	got []engineReq
	// fail refuses every stream with this status in the engine's
	// envelope, under its own code for it.
	fail int
}

type engineReq struct {
	method, apiKey string
	q              url.Values
}

// rendering is what the stand-in sends for a timeline.
func rendering(tl string) string { return "mp3 of " + tl }

func (e *engine) requests() []engineReq {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]engineReq(nil), e.got...)
}

func (e *engine) serve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	e.mu.Lock()
	e.got = append(e.got, engineReq{r.Method, r.Header.Get("X-API-Key"), q})
	status := e.fail
	e.mu.Unlock()
	if rng := r.Header.Get("Range"); status == 0 && rng != "" && rng != "bytes=0-" {
		// A live encode's own rule: only the whole stream from its start.
		w.Header().Set("Content-Range", "bytes */*")
		status = http.StatusRequestedRangeNotSatisfiable
	}
	if status != 0 {
		code := map[int]string{404: "not-found", 410: "source-changed", 416: "invalid-request", 503: "overloaded"}[status]
		w.Header().Set("Content-Type", "application/json")
		if status == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "3")
		}
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"schemaVersion":1,"code":%q,"error":"refused lib/one.mp3"}`, code)
		return
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Accept-Ranges", "none")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		io.WriteString(w, rendering(q.Get("tl")))
	}
}

// fetchJoined serves req through ServeStream.
func fetchJoined(t *testing.T, b *Bridge, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	b.ServeStream(rec, req)
	return rec
}

// The book plays as the engine's one encode of its parts as a timeline:
// minted from every part in reading order, then asked for once as MP3 at
// the book's envelope and rate, gain stated, from the start the URL
// carries, and proxied as any stream.
func TestServeStreamPlaysTheBookAsOneTimelineEncode(t *testing.T) {
	bk := threeParts(t)
	e := &engine{}
	b, gate := newJoinedBridge(t, e.serve, bk)
	info, _ := mintJoined(t, b, PlayOptions{StartMS: 6500})

	rec := fetchJoined(t, b, httptest.NewRequest("GET", info.URL, nil))
	tl := "tl-" + strings.Join(threeRefs, "+")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "audio/mpeg" || rec.Body.String() != rendering(tl) {
		t.Fatalf("joined fetch = %d %v: %q, want the engine's rendering of the timeline", rec.Code, rec.Header(), rec.Body.String())
	}
	if mints := bk.minted(); len(mints) != 1 || !slices.Equal(mints[0], threeRefs) {
		t.Fatalf("minted %v, want one timeline of every part in order", mints)
	}
	got := e.requests()
	if len(got) != 1 {
		t.Fatalf("the engine streamed %d times, want once for the whole book", len(got))
	}
	q := got[0].q
	want := url.Values{
		"tl": {tl}, "format": {"mp3"}, "bitrate": {"64"}, "rate": {"44100"}, "ch": {"2"}, "gain": {"off"}, "t": {"6.5"},
	}
	if got[0].method != "GET" || got[0].apiKey != "key" || q.Encode() != want.Encode() {
		t.Fatalf("the engine was asked %s %v, want GET %v", got[0].method, q, want)
	}
	if gate.acquired != 1 || gate.held != 0 || gate.kinds[0] != TranscodeStream {
		t.Fatalf("slots taken %d (%v), still held %d; want one stream slot for the whole book, given back", gate.acquired, gate.kinds, gate.held)
	}

	// Fetched again, the same parts mint the same timeline.
	if rec := fetchJoined(t, b, httptest.NewRequest("GET", info.URL, nil)); rec.Code != 200 {
		t.Fatalf("a second fetch = %d", rec.Code)
	}
	if got := e.requests(); len(got) != 2 || got[1].q.Get("tl") != tl {
		t.Fatalf("a second fetch asked for %v, want the same timeline", got[1:])
	}
}

// A timeline has one gain, never a tag's: the parts' stored loudness
// levels the book as it levels a queue, and a book nothing measured
// plays as it is.
func TestJoinedStreamLevelsTheBookByItsStoredLoudness(t *testing.T) {
	lufs := -24.0
	bk := newBook(t,
		partSpec{name: "one", d: 4 * time.Second, codec: "aac", bitrateKbps: 64, lufs: &lufs},
		partSpec{name: "two", d: 5 * time.Second, codec: "aac", bitrateKbps: 64})
	e := &engine{}
	b, _ := newJoinedBridge(t, e.serve, bk)
	info, _ := mintJoined(t, b, PlayOptions{})
	if rec := fetchJoined(t, b, httptest.NewRequest("GET", info.URL, nil)); rec.Code != 200 {
		t.Fatalf("fetch = %d", rec.Code)
	}
	if got := e.requests(); len(got) != 1 || got[0].q.Get("gain") != "6" {
		t.Fatalf("the engine was asked %v, want the book lifted 6 dB to the target", got)
	}
}

// One session slot covers the whole book, and a refused one neither
// mints nor streams.
func TestJoinedStreamIsOneTranscodeSession(t *testing.T) {
	bk := threeParts(t)
	e := &engine{}
	b, gate := newJoinedBridge(t, e.serve, bk)
	info, _ := mintJoined(t, b, PlayOptions{})

	gate.refuse = true
	rec := fetchJoined(t, b, httptest.NewRequest("GET", info.URL, nil))
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "transcode-limited") {
		t.Fatalf("a full server = %d %s, want 429 transcode-limited", rec.Code, rec.Body.String())
	}
	if n, m := len(e.requests()), len(bk.minted()); n != 0 || m != 0 {
		t.Fatalf("a refused stream minted %d timelines and asked the engine %d times", m, n)
	}

	gate.refuse = false
	rec = fetchJoined(t, b, httptest.NewRequest("GET", info.URL, nil))
	if rec.Code != 200 || len(e.requests()) != 1 {
		t.Fatalf("the whole book = %d over %d engine requests, want 200 over one", rec.Code, len(e.requests()))
	}
	if gate.acquired != 1 || gate.held != 0 || len(gate.kinds) != 1 || gate.kinds[0] != TranscodeStream {
		t.Fatalf("slots: %d taken (%v), %d held; want one stream slot, given back", gate.acquired, gate.kinds, gate.held)
	}
}

// The engine's refusal of the stream is the response, in the API's own
// words, as for any stream: a busy engine is transcode-limited, a changed
// file stale; anything else keeps the engine's status.
func TestJoinedStreamAnswersTheEnginesRefusal(t *testing.T) {
	for _, c := range []struct {
		status     int
		want       int
		code       string
		retryAfter string
	}{
		{http.StatusServiceUnavailable, http.StatusTooManyRequests, "transcode-limited", "3"},
		{http.StatusGone, http.StatusGone, "stream-stale", ""},
		{http.StatusNotFound, http.StatusNotFound, "not-found", ""},
	} {
		bk := threeParts(t)
		e := &engine{fail: c.status}
		b, gate := newJoinedBridge(t, e.serve, bk)
		info, _ := mintJoined(t, b, PlayOptions{})
		rec := fetchJoined(t, b, httptest.NewRequest("GET", info.URL, nil))
		var env struct{ Code string }
		json.Unmarshal(rec.Body.Bytes(), &env)
		if rec.Code != c.want || env.Code != c.code || rec.Header().Get("Retry-After") != c.retryAfter ||
			strings.Contains(rec.Body.String(), "lib/") {
			t.Errorf("engine %d = %d %s (Retry-After %q), want %d %q", c.status, rec.Code, rec.Body.String(),
				rec.Header().Get("Retry-After"), c.want, c.code)
		}
		if gate.held != 0 {
			t.Errorf("engine %d: %d slots held", c.status, gate.held)
		}
	}
}

// A mint the engine is still measuring past the inline wait answers busy
// with when to come back, as its job runs on; one it refuses answers that
// the book will not play as one. Neither streams anything, nor keeps the
// slot.
func TestJoinedStreamAnswersAMintItCannotStream(t *testing.T) {
	for _, c := range []struct {
		mint       string
		want       int
		code       string
		retryAfter bool
	}{
		{"pending", http.StatusServiceUnavailable, "internal", true},
		{"unsupported-source", http.StatusUnprocessableEntity, "invalid-request", false},
		{"drop", http.StatusServiceUnavailable, "feature-unavailable", true},
	} {
		bk := threeParts(t)
		bk.mint = c.mint
		e := &engine{}
		b, gate := newJoinedBridge(t, e.serve, bk)
		info, _ := mintJoined(t, b, PlayOptions{})
		rec := fetchJoined(t, b, httptest.NewRequest("GET", info.URL, nil))
		var env struct{ Code string }
		json.Unmarshal(rec.Body.Bytes(), &env)
		if rec.Code != c.want || env.Code != c.code || (rec.Header().Get("Retry-After") != "") != c.retryAfter ||
			strings.Contains(rec.Body.String(), "lib/") {
			t.Errorf("a %s mint = %d %s (Retry-After %q), want %d %q", c.mint, rec.Code, rec.Body.String(),
				rec.Header().Get("Retry-After"), c.want, c.code)
		}
		if len(e.requests()) != 0 || gate.held != 0 {
			t.Errorf("a %s mint: %d streams asked, %d slots held; want none", c.mint, len(e.requests()), gate.held)
		}
	}
}

// A book whose library folder is unmounted (a drive or share that is
// off) answers what a single item there does: the folder is away, ask
// again shortly. It is not a server fault, so it is not logged as one.
func TestJoinedStreamOfABookOnAnUnmountedFolderSaysSo(t *testing.T) {
	bk := threeParts(t)
	bk.mint = "root-unavailable"
	b, gate := newJoinedBridge(t, (&engine{}).serve, bk)
	var logged strings.Builder
	b.log = slog.New(slog.NewTextHandler(&logged, nil))
	info, _ := mintJoined(t, b, PlayOptions{})
	rec := fetchJoined(t, b, httptest.NewRequest("GET", info.URL, nil))
	var env struct{ Code, Message string }
	json.Unmarshal(rec.Body.Bytes(), &env)
	if rec.Code != http.StatusServiceUnavailable || env.Code != "internal" || rec.Header().Get("Retry-After") == "" ||
		env.Message != "this library's folder is not available to the streaming engine right now" {
		t.Fatalf("an unmounted book = %d %s (Retry-After %q), want 503 saying its folder is away",
			rec.Code, rec.Body.String(), rec.Header().Get("Retry-After"))
	}
	if strings.Contains(logged.String(), "level=ERROR") {
		t.Errorf("an unmounted folder logged as a fault: %s", logged.String())
	}
	if gate.held != 0 {
		t.Errorf("%d slots held", gate.held)
	}
}

// A first mint the engine measures briefly (every MP3 part's length,
// once per engine run) plays as soon as the measurement ends, not a
// second later.
func TestJoinedStreamPlaysOnceTheMeasurementEnds(t *testing.T) {
	bk := threeParts(t)
	bk.mint = "measured"
	e := &engine{}
	b, _ := newJoinedBridge(t, e.serve, bk)
	b.joinedWait = joinedInlineWait
	info, _ := mintJoined(t, b, PlayOptions{})
	start := time.Now()
	rec := fetchJoined(t, b, httptest.NewRequest("GET", info.URL, nil))
	if took := time.Since(start); rec.Code != 200 || took >= 500*time.Millisecond {
		t.Fatalf("a book measured within a poll = %d after %v, want 200 well under a second", rec.Code, took)
	}
}

// A first measurement longer than a queue's inline wait still plays the
// book (a long book of advisory-length parts on a slow share), since a
// client that does not retry a busy answer never plays it otherwise.
func TestJoinedStreamWaitsOutALongerMeasurement(t *testing.T) {
	bk := threeParts(t)
	bk.mint = "measured"
	bk.measure = 200 * time.Millisecond
	e := &engine{}
	b, _ := newJoinedBridge(t, e.serve, bk)
	info, _ := mintJoined(t, b, PlayOptions{})
	if rec := fetchJoined(t, b, httptest.NewRequest("GET", info.URL, nil)); rec.Code != 200 || len(e.requests()) != 1 {
		t.Fatalf("a book measured past the queue's wait = %d (%s) over %d streams, want 200 over one",
			rec.Code, rec.Body.String(), len(e.requests()))
	}
}

// A fetch whose request ends while the book is measured (a server
// restarting cancels every request) answers the engine away, never an
// empty 200 a client could read as the book's end, and logs nothing.
func TestJoinedStreamCanceledDuringTheMintAnswersTheEngineAway(t *testing.T) {
	bk := threeParts(t)
	bk.mint = "pending"
	b, gate := newJoinedBridge(t, (&engine{}).serve, bk)
	var logged strings.Builder
	b.log = slog.New(slog.NewTextHandler(&logged, nil))
	info, _ := mintJoined(t, b, PlayOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(20*time.Millisecond, cancel)
	rec := fetchJoined(t, b, httptest.NewRequestWithContext(ctx, "GET", info.URL, nil))
	decodeEngineDown(t, rec)
	if logged.Len() != 0 || gate.held != 0 {
		t.Fatalf("logged %q, %d slots held; want nothing", logged.String(), gate.held)
	}
}

// A book in a library the engine does not map plays as it does while the
// engine is away: its originals, directly.
func TestJoinedPlayInfoOfABookUnderNoEngineRootIsTheEngineAway(t *testing.T) {
	bk := threeParts(t)
	b, _ := newJoinedBridge(t, http.NotFound, bk)
	elsewhere := t.TempDir()
	for i := range bk.parts {
		bk.parts[i].Src.Path = filepath.Join(elsewhere, filepath.Base(bk.parts[i].Src.Path))
	}
	if _, err := b.JoinedPlayInfo(context.Background(), "us-1", "bk-X", PlayOptions{}); !errors.Is(err, ErrEngineDown) {
		t.Fatalf("JoinedPlayInfo = %v, want ErrEngineDown", err)
	}
	if len(bk.minted()) != 0 {
		t.Fatalf("minted %v, want nothing", bk.minted())
	}
}

// Ranges and HEAD pass to the engine as for any stream: a range from the
// start is the whole stream, its refusal of any other is the answer, and
// HEAD asks it for the timeline's headers alone.
func TestJoinedStreamRangesAndHead(t *testing.T) {
	bk := threeParts(t)
	e := &engine{}
	b, _ := newJoinedBridge(t, e.serve, bk)
	info, _ := mintJoined(t, b, PlayOptions{})
	tl := "tl-" + strings.Join(threeRefs, "+")

	req := httptest.NewRequest("GET", info.URL, nil)
	req.Header.Set("Range", "bytes=100-")
	rec := fetchJoined(t, b, req)
	if rec.Code != http.StatusRequestedRangeNotSatisfiable || rec.Header().Get("Content-Range") != "bytes */*" {
		t.Fatalf("a mid-stream range = %d (Content-Range %q), want the engine's 416", rec.Code, rec.Header().Get("Content-Range"))
	}

	req = httptest.NewRequest("GET", info.URL, nil)
	req.Header.Set("Range", "bytes=0-")
	if rec := fetchJoined(t, b, req); rec.Code != 200 || rec.Body.String() != rendering(tl) {
		t.Fatalf("a range from the start = %d %q, want 200 and the whole book", rec.Code, rec.Body.String())
	}

	before := len(e.requests())
	rec = fetchJoined(t, b, httptest.NewRequest("HEAD", info.URL, nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "audio/mpeg" || rec.Header().Get("Accept-Ranges") != "none" || rec.Body.Len() != 0 {
		t.Fatalf("HEAD = %d %v with %d bytes, want 200 audio/mpeg, no ranges, no body", rec.Code, rec.Header(), rec.Body.Len())
	}
	if got := e.requests()[before:]; len(got) != 1 || got[0].method != "HEAD" || got[0].q.Get("tl") != tl {
		t.Fatalf("HEAD asked the engine %v, want one HEAD of the timeline", got)
	}
}

// The start is the client's to move, as on any cut stream, on the book's
// clock; past the end it is the book's last millisecond, and a bad one is
// refused before anything is minted or a slot taken.
func TestJoinedStreamStartsOnTheBooksClock(t *testing.T) {
	bk := threeParts(t)
	e := &engine{}
	b, gate := newJoinedBridge(t, e.serve, bk)
	info, _ := mintJoined(t, b, PlayOptions{StartMS: 6500})

	for i, c := range []struct{ raw, want string }{{"7.25", "7.25"}, {"99", "14.999"}} {
		rec := fetchJoined(t, b, httptest.NewRequest("GET", withT(t, info.URL, c.raw), nil))
		if got := e.requests(); rec.Code != 200 || len(got) != i+1 || got[i].q.Get("t") != c.want {
			t.Fatalf("t=%s = %d, asking %v; want the book from %s", c.raw, rec.Code, got, c.want)
		}
	}
	rec := fetchJoined(t, b, httptest.NewRequest("GET", withT(t, info.URL, "abc"), nil))
	if rec.Code != http.StatusBadRequest || len(e.requests()) != 2 || len(bk.minted()) != 2 || gate.acquired != 2 {
		t.Fatalf("a bad start = %d, with %d streams, %d mints and %d slots; want 400 with nothing more",
			rec.Code, len(e.requests()), len(bk.minted()), gate.acquired)
	}
}

// The account's ceiling is read again at fetch, as for any lossy encode,
// and the token binds the join: without it the URL is not the one minted.
func TestJoinedStreamFetchChecks(t *testing.T) {
	bk := threeParts(t)
	e := &engine{}
	b, gate := newJoinedBridge(t, e.serve, bk)
	info, _ := mintJoined(t, b, PlayOptions{})

	gate.ceiling = 48
	if rec := fetchJoined(t, b, httptest.NewRequest("GET", info.URL, nil)); rec.Code != 200 {
		t.Fatalf("fetch = %d", rec.Code)
	}
	if got := e.requests(); len(got) != 1 || got[0].q.Get("bitrate") != "48" {
		t.Fatalf("the engine was asked %v under a 48 kbps ceiling", got)
	}

	u, _ := url.Parse(info.URL)
	q := u.Query()
	q.Del("join")
	u.RawQuery = q.Encode()
	if rec := fetchJoined(t, b, httptest.NewRequest("GET", u.String(), nil)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the URL without its join = %d, want 401", rec.Code)
	}
}

// The book is encoded to one envelope a frame can carry, where the engine
// would take the members' own highest rate: the highest part rate, rounded
// up, and the most channels, two at most; CD stereo where nothing is
// known.
func TestJoinedEnvelope(t *testing.T) {
	for _, c := range []struct {
		name           string
		parts          []Part
		rate, channels int
	}{
		{"one shape", []Part{{Rate: 22050, Channels: 1}, {Rate: 22050, Channels: 1}}, 22050, 1},
		{"mixed", []Part{{Rate: 22050, Channels: 1}, {Rate: 44100, Channels: 2}}, 44100, 2},
		{"unknown", []Part{{}, {}}, 44100, 2},
		{"above any frame's rate", []Part{{Rate: 96000, Channels: 6}}, 48000, 2},
		{"between rates", []Part{{Rate: 11000, Channels: 1}}, 11025, 1},
	} {
		if rate, channels := joinedEnvelope(c.parts); rate != c.rate || channels != c.channels {
			t.Errorf("%s: %d Hz x %d, want %d Hz x %d", c.name, rate, channels, c.rate, c.channels)
		}
	}
}
