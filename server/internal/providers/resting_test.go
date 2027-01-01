package providers

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// restOf is how the host of srv rests.
func restOf(c *core, srv *httptest.Server) (rest hostRest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if h := c.hosts[srv.Listener.Addr().String()]; h != nil {
		rest = h.rest
	}
	return rest
}

// endRest moves host's rest into the past, as if it had run out.
func endRest(c *core, host string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.hosts[host]
	if h == nil {
		return
	}
	by := time.Until(h.rest.until) + time.Millisecond
	h.rest.until = h.rest.until.Add(-by)
}

func TestAHostRestsAfterThreeFailures(t *testing.T) {
	t.Parallel()
	var sent, status atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()
	rests := &Rests{}
	c := rests.watch(newCore("deezer", srv.Client(), "test-agent", time.Nanosecond))
	ask := func(answer int) error {
		status.Store(int64(answer))
		_, _, err := c.get(t.Context(), srv.URL+"/x", 0)
		return err
	}
	// A 404 is an answer, so the two failures before it are not in a row
	// with the ones after.
	for _, answer := range []int{500, 500, 404, 500, 500, 502} {
		if err := ask(answer); err != nil {
			t.Fatalf("asked with %d as the answer: %v", answer, err)
		}
	}
	err := ask(200)
	resting, ok := errors.AsType[*RestingError](err)
	if !ok || !errors.Is(err, ErrThrottled) || resting.Source != "deezer" || sent.Load() != 6 {
		t.Fatalf("after three failures in a row: %v, %d requests sent; want deezer resting and none sent", err, sent.Load())
	}
	if wait := time.Until(resting.Until); wait > time.Minute || wait < 50*time.Second {
		t.Fatalf("it rests for %v, want a minute", wait)
	}

	// Another host of its own is refused as well, and the source is still
	// one row: the longest rest. Port 1, as a parallel test's server can be
	// handed a port just closed.
	const gone = "127.0.0.1:1"
	for n := range 4 {
		if n == 3 {
			endRest(c, gone)
		}
		_, _, _ = c.get(t.Context(), "http://"+gone+"/x", 0)
	}
	now := rests.Now(time.Now())
	if len(now) != 1 || now[0].Source != "deezer" || now[0].Reason != "the connection was refused" ||
		now[0].Until.Sub(resting.Until) < 50*time.Second || now[0].Since.IsZero() || now[0].Since.After(time.Now()) {
		t.Fatalf("resting now: %+v, want deezer alone, by the refused host's two minutes", now)
	}
	c.mu.Lock()
	delete(c.hosts, gone)
	c.mu.Unlock()

	// Each failure past a rest doubles it, to half an hour.
	for _, want := range []time.Duration{2, 4, 8, 16, 30, 30} {
		endRest(c, srv.Listener.Addr().String())
		was := restOf(c, srv)
		if got := rests.Now(time.Now()); len(got) != 1 || got[0].Reason != "answered 502" {
			t.Fatalf("a rest just run out shows %+v, want it until the next request settles it", got)
		}
		if got := rests.Now(was.until.Add(was.length + time.Second)); len(got) != 0 {
			t.Fatalf("a rest long run out still shows: %+v", got)
		}
		if err := ask(502); err != nil {
			t.Fatalf("asked once the rest ran out: %v", err)
		}
		if got := restOf(c, srv).length; got != want*time.Minute {
			t.Fatalf("it rests for %v, want %v", got, want*time.Minute)
		}
	}
	endRest(c, srv.Listener.Addr().String())
	if err := ask(200); err != nil {
		t.Fatal(err)
	}
	if got := rests.Now(time.Now()); len(got) != 0 {
		t.Fatalf("an answer left %+v resting", got)
	}
	if err := ask(500); err != nil || ask(200) != nil {
		t.Fatal("one failure after an answer rested the host again")
	}
}

// One picture that cannot be had, asked for now and then on a quiet server, is
// no source that does not answer.
func TestFailuresHoursApartAreNotInARow(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()
	rests := &Rests{}
	c := rests.watch(newCore("coverartarchive", srv.Client(), "test-agent", time.Nanosecond))
	for try := range 2 * restAfter {
		if _, _, err := c.get(t.Context(), srv.URL+"/x", 0); err != nil {
			t.Fatalf("try %d: %v", try, err)
		}
		c.mu.Lock()
		r := &c.hosts[srv.Listener.Addr().String()].rest
		r.last, r.since = r.last.Add(-staleRun-time.Minute), r.since.Add(-staleRun-time.Minute)
		c.mu.Unlock()
	}
	if got := rests.Now(time.Now()); len(got) != 0 {
		t.Fatalf("resting: %+v, want nothing", got)
	}
}

func TestAnUrgentAskGoesPastARest(t *testing.T) {
	t.Parallel()
	var sent atomic.Int64
	var down atomic.Bool
	down.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		if down.Load() {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	c := newCore("musicbrainz", srv.Client(), "test-agent", time.Nanosecond)
	ask := func(ctx context.Context) error {
		_, _, err := c.get(ctx, srv.URL+"/x", 0)
		return err
	}
	for range 3 {
		if err := ask(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	urgent := WithUrgency(t.Context())
	if err := ask(urgent); err != nil || sent.Load() != 4 {
		t.Fatalf("an urgent ask past the rest: %v, %d requests sent, want it sent", err, sent.Load())
	}
	// Somebody pressing again in a short outage parks nothing for longer.
	if got := c.host(strings.TrimPrefix(srv.URL, "http://")).rest.length; got != firstRest {
		t.Fatalf("the rest is %v after an urgent ask failed in it, want %v still", got, firstRest)
	}
	if _, ok := errors.AsType[*RestingError](ask(t.Context())); !ok || sent.Load() != 4 {
		t.Fatalf("a background ask went out while the host rests: %d requests sent, want 4", sent.Load())
	}
	down.Store(false)
	if err := ask(urgent); err != nil {
		t.Fatal(err)
	}
	if err := ask(t.Context()); err != nil || sent.Load() != 6 {
		t.Fatalf("after an urgent ask was answered: %v, %d requests sent; want the rest over", err, sent.Load())
	}
}

func TestAnImageStillArrivingIsNotCut(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngBytes())
		for range 20 {
			w.(http.Flusher).Flush()
			time.Sleep(25 * time.Millisecond)
			w.Write([]byte("more"))
		}
	}))
	defer srv.Close()
	c := newCore("deezer", srv.Client(), "test-agent", time.Nanosecond)
	c.jsonBound, c.silence = 200*time.Millisecond, 200*time.Millisecond
	data, _, err := fetchImage(t.Context(), c, srv.URL+"/slow.png")
	if want := len(pngBytes()) + 80; err != nil || len(data) != want {
		t.Fatalf("%d bytes, %v; want all %d", len(data), err, want)
	}
	if _, _, err := c.get(t.Context(), srv.URL+"/slow.json", 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an API answer still arriving past its bound: %v, want it cut", err)
	}
}

func TestARefusedImageIsAskedAgain(t *testing.T) {
	t.Parallel()
	var sent atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sent.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngBytes())
	}))
	defer srv.Close()
	for name, fetch := range map[string]func() ([]byte, string, error){
		"a picture": func() ([]byte, string, error) {
			return fetchImage(t.Context(), newCore("deezer", srv.Client(), "test-agent", time.Nanosecond), srv.URL+"/x.png")
		},
		"the archive's": func() ([]byte, string, error) {
			return NewCoverArt(CoverArtConfig{BaseURL: srv.URL, HTTPClient: srv.Client(), MinInterval: time.Nanosecond}).FrontCover(t.Context(), "rel-1")
		},
	} {
		sent.Store(0)
		data, _, err := fetch()
		if err != nil || !bytes.Equal(data, pngBytes()) || sent.Load() != 2 {
			t.Errorf("%s refused once: %d bytes, %v, %d requests; want the second answer", name, len(data), err, sent.Load())
		}
	}
}

func TestASilentReadEnds(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/body") {
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngBytes())
			w.(http.Flusher).Flush()
		}
		<-release
	}))
	defer srv.Close()
	defer close(release)
	rests := &Rests{}
	c := rests.watch(newCore("deezer", srv.Client(), "test-agent", time.Nanosecond))
	c.silence = 200 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, path := range []string{"/body.png", "/headers.png", "/body.png"} {
		_, _, err := fetchImage(ctx, c, srv.URL+path+"?sig=secret")
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Fatalf("%s: %v, want it given up while the asker still waits", path, err)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Fatalf("the error carries the query: %v", err)
		}
	}
	if got := rests.Now(time.Now()); len(got) != 1 || got[0].Reason != "timed out" {
		t.Fatalf("after three silent answers: %+v, want the source resting because it timed out", got)
	}
}

func TestAnotherDeadlineIsNoFailure(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hang" {
			<-release
		}
	}))
	defer srv.Close()
	defer close(release)
	c := newCore("deezer", srv.Client(), "test-agent", time.Nanosecond)
	for i := range 4 {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		if i%2 == 0 {
			time.AfterFunc(15*time.Millisecond, cancel)
		}
		if _, _, err := c.get(ctx, srv.URL+"/hang", 0); err == nil {
			t.Error("the hanging server answered")
		}
		cancel()
	}
	if got := restOf(c, srv); got.failures != 0 {
		t.Fatalf("%d failures counted, want none", got.failures)
	}
	if _, _, err := c.get(t.Context(), srv.URL+"/x", 0); err != nil {
		t.Fatal(err)
	}
}
