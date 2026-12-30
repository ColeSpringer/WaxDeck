package providers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin/art"
)

// A refusal without a readable Retry-After pushes its host a millisecond
// here, so a test need not wait out the real push on each retry.
func TestMain(m *testing.M) {
	throttleFallback = time.Millisecond
	os.Exit(m.Run())
}

func TestCoreThrottledSentinel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	mb := NewMusicBrainz(MusicBrainzConfig{
		BaseURL:     srv.URL,
		HTTPClient:  srv.Client(),
		MinInterval: time.Nanosecond,
	})
	_, err := mb.ReleaseByMBID(context.Background(), "rel-1")
	if !errors.Is(err, ErrThrottled) {
		t.Fatalf("want ErrThrottled, got %v", err)
	}
}

func TestCoreServiceUnavailableThrottled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	_, _, err := c.get(context.Background(), srv.URL+"/x", 0)
	if !errors.Is(err, ErrThrottled) {
		t.Fatalf("want ErrThrottled, got %v", err)
	}
}

func TestCoreUserAgent(t *testing.T) {
	var got atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("User-Agent"))
		w.Write([]byte("{}"))
	}))
	defer srv.Close()

	c := newCore("musicbrainz", srv.Client(), "test-agent/1.0", time.Nanosecond)
	if _, _, err := c.get(context.Background(), srv.URL+"/x", 0); err != nil {
		t.Fatal(err)
	}
	if ua, _ := got.Load().(string); ua != "test-agent/1.0" {
		t.Fatalf("User-Agent = %q, want test-agent/1.0", ua)
	}
}

func TestCorePaceRespectsContext(t *testing.T) {
	c := newCore("musicbrainz", nil, "test-agent", time.Hour)
	if err := c.paceFor(context.Background(), "h", false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := c.paceFor(ctx, "h", false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want DeadlineExceeded, got %v", err)
	}
}

// urgentWaiting waits until host has n urgent waiters and reports whether
// that happened before the host's slot freed, which is what makes the
// orderings below hold by construction rather than by timing.
func urgentWaiting(t *testing.T, c *core, host string, n int) {
	t.Helper()
	for {
		c.mu.Lock()
		h := c.hosts[host]
		got, beforeSlot := 0, false
		if h != nil {
			got, beforeSlot = h.urgent, time.Now().Before(h.next)
		}
		c.mu.Unlock()
		if got == n {
			if !beforeSlot {
				t.Fatal("the slot freed before the urgent waiter arrived: interval too short for this machine")
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// An approval must not lose the archive's next slot to a background
// fetch that was already waiting for it.
func TestCorePaceUrgentTakesTheNextSlot(t *testing.T) {
	const interval = 300 * time.Millisecond
	c := newCore("musicbrainz", nil, "test-agent", interval)
	if err := c.paceFor(context.Background(), "h", false); err != nil {
		t.Fatal(err)
	}
	order := make(chan string, 2)
	go func() {
		if err := c.paceFor(context.Background(), "h", false); err != nil {
			t.Error(err)
		}
		order <- "background"
	}()
	time.Sleep(20 * time.Millisecond)
	go func() {
		if err := c.paceFor(context.Background(), "h", true); err != nil {
			t.Error(err)
		}
		order <- "urgent"
	}()
	urgentWaiting(t, c, "h", 1)
	if first := <-order; first != "urgent" {
		t.Fatalf("%s took the next slot, want the urgent waiter", first)
	}
	<-order
}

// An urgent waiter that gives up leaves nothing behind: the waiter it
// held back takes the slot it would have had.
func TestCorePaceUrgentGivingUpReleasesTheSlot(t *testing.T) {
	const interval = 300 * time.Millisecond
	c := newCore("musicbrainz", nil, "test-agent", interval)
	if err := c.paceFor(context.Background(), "h", false); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	slot := c.hosts["h"].next
	c.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gaveUp := make(chan error, 1)
	go func() { gaveUp <- c.paceFor(ctx, "h", true) }()
	urgentWaiting(t, c, "h", 1)

	took := make(chan time.Time, 1)
	go func() {
		if err := c.paceFor(context.Background(), "h", false); err != nil {
			t.Error(err)
		}
		took <- time.Now()
	}()
	cancel()
	if err := <-gaveUp; !errors.Is(err, context.Canceled) {
		t.Fatalf("the urgent waiter = %v, want Canceled", err)
	}
	c.mu.Lock()
	left, beforeSlot := c.hosts["h"].urgent, time.Now().Before(slot)
	c.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d urgent waiters left behind", left)
	}
	if !beforeSlot {
		t.Fatal("the urgent waiter gave up after the slot freed: interval too short for this machine")
	}
	select {
	case at := <-took:
		if !at.Before(slot.Add(interval)) {
			t.Fatalf("the background waiter took a slot %v after the one it was owed", at.Sub(slot))
		}
	case <-time.After(10 * interval):
		t.Fatal("the background waiter is still held back")
	}
}

func TestFetchImageRequiresHTTPS(t *testing.T) {
	c := newCore("musicbrainz", nil, "test-agent", time.Nanosecond)
	_, _, err := fetchImage(context.Background(), c, "http://example.com/cover.jpg")
	if err == nil || !strings.Contains(err.Error(), "https required") {
		t.Fatalf("want https-required error, got %v", err)
	}
}

func TestFetchImageContentType(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cover.webp":
			w.Header().Set("Content-Type", "image/webp; charset=binary")
			w.Write([]byte("RIFFxxxxWEBP"))
		case "/cover.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script/></svg>`))
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html>not an image</html>"))
		}
	}))
	defer srv.Close()

	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	data, mediaType, err := fetchImage(context.Background(), c, srv.URL+"/cover.webp")
	if err != nil {
		t.Fatal(err)
	}
	if mediaType != "image/webp" {
		t.Fatalf("media type = %q, want image/webp", mediaType)
	}
	if !bytes.Equal(data, []byte("RIFFxxxxWEBP")) {
		t.Fatalf("unexpected image bytes %q", data)
	}
	if got := art.NormalizeFormat(mediaType); got != "webp" {
		t.Fatalf("NormalizeFormat = %q, want webp", got)
	}

	if _, _, err := fetchImage(context.Background(), c, srv.URL+"/page.html"); err == nil ||
		!strings.Contains(err.Error(), "not an image") {
		t.Fatalf("want non-image content type error, got %v", err)
	}

	// An image type by the letter and a document in fact. Nothing here
	// decodes one, and it would be stored under the remote's own word for
	// it and served back from WaxDeck's origin, so it stops at the door.
	if _, _, err := fetchImage(context.Background(), c, srv.URL+"/cover.svg"); err == nil ||
		!strings.Contains(err.Error(), "is markup") {
		t.Fatalf("want markup content type error, got %v", err)
	}
}

// A picture lies wherever the source's answer says, which is not whom its
// token is for.
func TestAPictureIsFetchedWithoutTheToken(t *testing.T) {
	t.Parallel()
	sent := map[string]string{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent[r.URL.Path] = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes())
	}))
	defer srv.Close()
	c := newCore("discogs", srv.Client(), "test-agent", time.Nanosecond)
	c.authorization = "Discogs token=secret"
	if _, _, err := c.get(t.Context(), srv.URL+"/api", 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fetchImage(t.Context(), c, srv.URL+"/cover.png"); err != nil {
		t.Fatal(err)
	}
	if sent["/api"] != c.authorization || sent["/cover.png"] != "" {
		t.Fatalf("the api was sent %q, the picture %q; want the token and nothing", sent["/api"], sent["/cover.png"])
	}
}

func TestFetchImageSizeCap(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(make([]byte, maxImageBytes+1))
	}))
	defer srv.Close()

	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	// Too large now is too large next pass: a miss, not a failure.
	if _, _, err := fetchImage(context.Background(), c, srv.URL+"/big.jpg"); err == nil ||
		!strings.Contains(err.Error(), "exceeds") || !errors.Is(err, errImageGone) {
		t.Fatalf("want size cap error, got %v", err)
	}
}

// A URL that does not parse keeps its parse error for the log, and is a
// miss: it comes back the same.
func TestFetchImageKeepsTheParseError(t *testing.T) {
	c := newCore("musicbrainz", http.DefaultClient, "test-agent", time.Nanosecond)
	_, _, err := fetchImage(context.Background(), c, "https://bad host/cover.jpg")
	if err == nil || !errors.Is(err, errImageGone) || !strings.Contains(err.Error(), "invalid character") {
		t.Fatalf("want the parse error kept beside the miss, got %v", err)
	}
}

func TestFetchImageRefusesNonHTTPSRedirect(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://insecure.example/cover.jpg", http.StatusFound)
	}))
	defer srv.Close()

	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	// The same redirect comes back next pass: a miss, not a failure.
	if _, _, err := fetchImage(context.Background(), c, srv.URL+"/redir"); err == nil ||
		!strings.Contains(err.Error(), "non-https") || !errors.Is(err, errImageGone) {
		t.Fatalf("want non-https redirect error, got %v", err)
	}
}

// The response cache is bounded by what it holds as well as by how many: a
// few large bodies must not sit in memory for the days a provider keeps them.
func TestCoreCacheIsBoundedByBytes(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 1000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/huge" {
			w.Write(bytes.Repeat([]byte("y"), 5000))
			return
		}
		w.Write(body)
	}))
	defer srv.Close()

	c := newCore("musicbrainz", srv.Client(), "test", time.Nanosecond)
	c.maxBytes = 4000
	get := func(path string) {
		t.Helper()
		if _, status, err := c.get(context.Background(), srv.URL+path, time.Hour); err != nil || status != 200 {
			t.Fatalf("get %s: status %d, %v", path, status, err)
		}
	}
	held := func() (n, size int) {
		for k, e := range c.cache {
			n, size = n+1, size+len(k)+len(e.body)
		}
		return n, size
	}
	for i := range 10 {
		get(fmt.Sprintf("/%d", i))
		if _, size := held(); size > c.maxBytes || size != c.cacheBytes {
			t.Fatalf("after %d bodies the cache holds %d bytes (counted %d), over its bound of %d", i+1, size, c.cacheBytes, c.maxBytes)
		}
	}
	// The newest stay, the oldest went.
	n, _ := held()
	if _, ok := c.cached(srv.URL+"/9", time.Hour); !ok || n != 3 {
		t.Fatalf("cache holds %d entries (newest kept %v), want the three newest that fit", n, ok)
	}
	if _, ok := c.cached(srv.URL+"/0", time.Hour); ok {
		t.Fatal("the oldest body is still cached")
	}
	// A body larger than the whole bound is answered and not kept.
	get("/huge")
	if _, ok := c.cached(srv.URL+"/huge", time.Hour); ok {
		t.Fatal("a body larger than the bound was cached")
	}
	// Forgetting gives the bytes back.
	c.forgetPrefix(srv.URL)
	if n, size := held(); n != 0 || size != 0 || c.cacheBytes != 0 {
		t.Fatalf("after forgetting: %d entries, %d bytes, counted %d", n, size, c.cacheBytes)
	}
}

// throttledServer answers every request with status and, when set, a
// Retry-After header.
func throttledServer(t *testing.T, status int, retryAfter string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// hostAhead is how far past now the host's next slot sits.
func hostAhead(c *core, srv *httptest.Server) time.Duration {
	host := strings.TrimPrefix(srv.URL, "http://")
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.hosts[host]
	if h == nil {
		return -1
	}
	return time.Until(h.next)
}

func TestCoreThrottledAnswerPushesTheHost(t *testing.T) {
	inTwenty := time.Now().Add(20 * time.Second).UTC().Format(http.TimeFormat)
	for _, tc := range []struct {
		name       string
		status     int
		retryAfter string
		want       time.Duration
	}{
		{"seconds", http.StatusServiceUnavailable, "30", 30 * time.Second},
		{"http date", http.StatusServiceUnavailable, inTwenty, 20 * time.Second},
		{"clamped to the cap", http.StatusServiceUnavailable, "86400", 60 * time.Second},
		{"clamped to the floor", http.StatusServiceUnavailable, "0", 1 * time.Second},
		{"absent", http.StatusServiceUnavailable, "", throttleFallback},
		{"unreadable", http.StatusServiceUnavailable, "soon", throttleFallback},
		{"too many requests", http.StatusTooManyRequests, "30", 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := throttledServer(t, tc.status, tc.retryAfter)
			c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
			// A budget too short for the push is not waited out.
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			if _, _, err := c.get(ctx, srv.URL+"/x", 0); !errors.Is(err, ErrThrottled) {
				t.Fatalf("err = %v, want ErrThrottled", err)
			}
			got := hostAhead(c, srv)
			if got > tc.want || got < tc.want-1500*time.Millisecond {
				t.Fatalf("next is %v ahead, want about %v", got, tc.want)
			}
		})
	}
}

func TestCorePushedHostMakesTheNextRequestWait(t *testing.T) {
	var sent atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sent.Add(1) == 1 {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	first, cancelFirst := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelFirst()
	if _, _, err := c.get(first, srv.URL+"/x", 0); !errors.Is(err, ErrThrottled) {
		t.Fatalf("err = %v, want ErrThrottled", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := c.get(ctx, srv.URL+"/x", 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the context's deadline", err)
	}
	if n := sent.Load(); n != 1 {
		t.Fatalf("%d requests sent, want the second held back", n)
	}
}

func TestCoreSmallerRetryAfterNeverPullsNextIn(t *testing.T) {
	srv := throttledServer(t, http.StatusServiceUnavailable, "2")
	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	host := strings.TrimPrefix(srv.URL, "http://")
	if err := c.paceFor(context.Background(), host, false); err != nil {
		t.Fatal(err)
	}
	c.pushHost(host, 30*time.Second)
	c.pushHost(host, 2*time.Second)
	if got := hostAhead(c, srv); got < 28*time.Second {
		t.Fatalf("next is %v ahead after a smaller push, want it kept near 30s", got)
	}
}

func TestCoreLogsNetworkAnswersWithoutTheQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	var logged bytes.Buffer
	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	c.log = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for range 2 {
		if _, _, err := c.get(context.Background(), srv.URL+"/ws/2/release?apikey=SECRET", time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	out := logged.String()
	if n := strings.Count(out, "level=DEBUG"); n != 1 {
		t.Fatalf("%d debug lines, want one (the second answer came from the cache):\n%s", n, out)
	}
	for _, want := range []string{"path=/ws/2/release", "status=200", "ms="} {
		if !strings.Contains(out, want) {
			t.Fatalf("log %q lacks %q", out, want)
		}
	}
	if strings.Contains(out, "SECRET") || strings.Contains(out, "apikey") {
		t.Fatalf("log %q carries the query", out)
	}
	srv.Close()
	logged.Reset()
	if _, _, err := c.get(context.Background(), srv.URL+"/gone?api_key=secret", 0); err == nil {
		t.Fatal("want a transport error")
	}
	if out := logged.String(); !strings.Contains(out, "level=DEBUG") || !strings.Contains(out, "err=") || strings.Contains(out, "status=") {
		t.Fatalf("log %q, want one debug line with the error and no status", out)
	}
	if out := logged.String(); strings.Contains(out, "secret") || strings.Contains(out, "api_key") {
		t.Fatalf("log %q carries the query", out)
	}
}

func TestCoreLogsWhatATrafficLimitSaysAboutItself(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.Header().Set("X-RateLimit-Limit", "1")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", "1700000000")
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("Your requests are\nbeing throttled\t" + strings.Repeat("x", 400)))
	}))
	defer srv.Close()
	var logged bytes.Buffer
	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	c.log = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := c.get(ctx, srv.URL+"/x?key=secret", 0); !errors.Is(err, ErrThrottled) {
		t.Fatalf("err = %v, want ErrThrottled", err)
	}
	out := logged.String()
	if n := strings.Count(out, "\n"); n != 1 {
		t.Fatalf("log has %d lines, want one:\n%s", n, out)
	}
	for _, want := range []string{"status=503", "retry_after=30", "push=30s", "x-ratelimit-limit=1", "x-ratelimit-remaining=0", "x-ratelimit-reset=1700000000", "Your requests are being throttled"} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q lacks %q", out, want)
		}
	}
	if strings.Contains(out, strings.Repeat("x", 201)) || strings.Contains(out, "secret") {
		t.Errorf("log %q has more than 200 body bytes or the query", out)
	}
}

// refusingServer answers the first refusals requests with 503 and no
// Retry-After, then 200, counting what it was sent.
func refusingServer(t *testing.T, refusals int64, sent *atomic.Int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sent.Add(1) <= refusals {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("The MusicBrainz web server is currently busy. Please try again later."))
			return
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A host shedding load refuses some requests and answers the rest, so a
// refused one is asked again after the host's push rather than failing.
func TestCoreRetriesARefusalInPlace(t *testing.T) {
	var sent atomic.Int64
	srv := refusingServer(t, 1, &sent)
	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	body, status, err := c.get(context.Background(), srv.URL+"/x", 0)
	if err != nil || status != http.StatusOK || string(body) != `{"ok":true}` {
		t.Fatalf("got %q, %d, %v; want the second answer", body, status, err)
	}
	if n := sent.Load(); n != 2 {
		t.Fatalf("%d requests sent, want 2", n)
	}
}

func TestCoreGivesUpAfterFourRetries(t *testing.T) {
	var sent atomic.Int64
	srv := refusingServer(t, 100, &sent)
	var logged bytes.Buffer
	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	c.log = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if _, _, err := c.get(context.Background(), srv.URL+"/x", 0); !errors.Is(err, ErrThrottled) {
		t.Fatalf("err = %v, want ErrThrottled", err)
	}
	if n := sent.Load(); n != 5 {
		t.Fatalf("%d requests sent, want the first and four retries", n)
	}
	if n := strings.Count(logged.String(), "provider throttled"); n != 5 {
		t.Fatalf("%d throttle lines, want one per refusal:\n%s", n, logged.String())
	}
}

// refusedFor answers every request 503 with the given Retry-After,
// counting what it was sent.
func refusedFor(t *testing.T, retryAfter string, sent *atomic.Int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		w.Header().Set("Retry-After", retryAfter)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A budget that ends before a refused retry could be pushed again (the
// podcast directory's ten seconds against a five-second push) answers the
// throttle at once rather than spending itself in the wait.
func TestCoreShortBudgetAnswersTheThrottleAtOnce(t *testing.T) {
	var sent atomic.Int64
	srv := refusedFor(t, "5", &sent)
	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	began := time.Now()
	_, _, err := c.get(ctx, srv.URL+"/x", 0)
	if !errors.Is(err, ErrThrottled) || ctx.Err() != nil {
		t.Fatalf("err = %v, ctx %v, want ErrThrottled with the budget left", err, ctx.Err())
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("returned after %v, want at once", took)
	}
	if n := sent.Load(); n != 1 {
		t.Fatalf("%d requests sent, want no retry", n)
	}
}

// A context that ends while a refusal is waited out stops at once, and its
// error still reads as the throttle.
func TestCoreRetryWaitEndsWithTheContext(t *testing.T) {
	var sent atomic.Int64
	srv := refusedFor(t, "30", &sent)
	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel)
	began := time.Now()
	_, _, err := c.get(ctx, srv.URL+"/x", 0)
	if !errors.Is(err, ErrThrottled) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want both the throttle and the context's end", err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("returned after %v, want as the context ended", took)
	}
	if n := sent.Load(); n != 1 {
		t.Fatalf("%d requests sent, want the retry held back", n)
	}
}
