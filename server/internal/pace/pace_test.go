package pace

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// sink is a client that takes bytes as fast as they come.
type sink struct {
	mu    sync.Mutex
	sent  int64
	last  time.Time
	stood time.Duration // the longest it went without a byte
}

func (s *sink) Header() http.Header { return http.Header{} }
func (s *sink) WriteHeader(int)     {}

func (s *sink) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent += int64(len(b))
	now := time.Now()
	s.stood = max(s.stood, now.Sub(s.last))
	s.last = now
	return len(b), nil
}

func (s *sink) total() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent
}

// zeros is a body of n bytes, as a file under one limit is handed over.
func zeros(n int64) io.Reader { return io.LimitReader(endless{}, n) }

type endless struct{}

func (endless) Read(b []byte) (int, error) { return len(b), nil }

// download sends n bytes to a sink of its own under who's limits and answers
// how long it took.
func download(t *testing.T, p *Pacer, who Download, n int64) time.Duration {
	t.Helper()
	began := time.Now()
	w, done := p.Download(t.Context(), &sink{}, who)
	defer done()
	if sent, err := io.Copy(w, zeros(n)); err != nil || sent != n {
		t.Errorf("sent %d of %d bytes: %v", sent, n, err)
	}
	return time.Since(began)
}

// about fails unless got is want to within a twentieth and the credit an
// idle line gives.
func about(t *testing.T, what string, got, want time.Duration) {
	t.Helper()
	near(t, what, got, want, want/20)
}

func near(t *testing.T, what string, got, want, slack time.Duration) {
	t.Helper()
	if off := math.Abs(float64(got - want)); off > float64(slack+idleCredit) {
		t.Errorf("%s took %v, want about %v", what, got, want)
	}
}

const mbit = 1000 // kbit/s

// megabytes in bytes, as a rate counts them.
const mb = 1_000_000

func TestADownloadGoesOutAtTheLimit(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]struct {
		limits Limits
		who    Download
	}{
		"the server's":           {limits: Limits{Serve: 2 * mbit}},
		"each account's":         {limits: Limits{ServePerUser: 2 * mbit}, who: Download{Account: Account{ID: "ana"}}},
		"the account's own":      {limits: Limits{ServePerUser: 9 * mbit}, who: Download{Account: Account{ID: "ana", Kbps: 2 * mbit}}},
		"the device's":           {who: Download{Device: "phone", DeviceKbps: 2 * mbit}},
		"the least of all three": {limits: Limits{Serve: 8 * mbit, ServePerUser: 2 * mbit}, who: Download{Account: Account{ID: "ana"}, Device: "phone", DeviceKbps: 5 * mbit}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := New()
				p.SetLimits(set.limits)
				about(t, "10 MB at 2 Mbit/s", download(t, p, set.who, 10*mb), 40*time.Second)
			})
		})
	}
}

func TestNoLimitNeverWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var none *Pacer
		for name, p := range map[string]*Pacer{"none set": New(), "no pacer": none} {
			if took := download(t, p, Download{Account: Account{ID: "ana"}, Device: "phone"}, 100*mb); took != 0 {
				t.Errorf("%s: a download with nothing to hold it took %v", name, took)
			}
		}
		// An administrator's downloads count toward the server's limit alone.
		p := New()
		p.SetLimits(Limits{ServePerUser: 1})
		if took := download(t, p, Download{Account: Account{ID: "root", Kbps: 1, Exempt: true}}, 100*mb); took != 0 {
			t.Errorf("an administrator's download was held for %v by the per-listener limit", took)
		}
		p.SetLimits(Limits{Serve: 8 * mbit, ServePerUser: 1})
		about(t, "an administrator's 10 MB at 8 Mbit/s", download(t, p, Download{Account: Account{ID: "root", Exempt: true}}, 10*mb), 10*time.Second)
	})
}

// Downloads over one line share it, and those over different ones do not.
func TestDownloadsShareWhatHoldsThem(t *testing.T) {
	t.Parallel()
	ana, ben := Account{ID: "ana"}, Account{ID: "ben"}
	for name, c := range map[string]struct {
		limits Limits
		who    []Download
		each   time.Duration
	}{
		"three files of one phone":        {who: []Download{{Device: "phone", DeviceKbps: 2 * mbit}, {Device: "phone", DeviceKbps: 2 * mbit}, {Device: "phone", DeviceKbps: 2 * mbit}}, each: 12 * time.Second},
		"two phones":                      {who: []Download{{Device: "phone", DeviceKbps: 2 * mbit}, {Device: "tablet", DeviceKbps: 2 * mbit}}, each: 4 * time.Second},
		"one account's two devices":       {limits: Limits{ServePerUser: 2 * mbit}, who: []Download{{Account: ana, Device: "phone"}, {Account: ana, Device: "tablet"}}, each: 8 * time.Second},
		"two accounts":                    {limits: Limits{ServePerUser: 2 * mbit}, who: []Download{{Account: ana}, {Account: ben}}, each: 4 * time.Second},
		"two accounts over a full server": {limits: Limits{Serve: 2 * mbit, ServePerUser: 2 * mbit}, who: []Download{{Account: ana}, {Account: ben}}, each: 8 * time.Second},
		"three files over a slow line":    {limits: Limits{Serve: 64}, who: []Download{{}, {}, {}}, each: 375 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := New()
				p.SetLimits(c.limits)
				began := time.Now()
				var all sync.WaitGroup
				for _, who := range c.who {
					// The first to start takes the line's credit and ends a few pieces ahead.
					all.Go(func() { near(t, "1 MB each", download(t, p, who, mb), c.each, c.each/10) })
				}
				all.Wait()
				about(t, "all of them", time.Since(began), c.each)
				if len(p.accounts) != 0 || len(p.devices) != 0 {
					t.Errorf("%d accounts and %d devices are kept with nothing running", len(p.accounts), len(p.devices))
				}
			})
		})
	}
}

// A slow account does not hold back what the server has left for the others.
func TestAHeldAccountLeavesTheRestToTheOthers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.SetLimits(Limits{Serve: 10 * mbit})
		var all sync.WaitGroup
		all.Go(func() {
			about(t, "2.5 MB held to 2 Mbit/s", download(t, p, Download{Account: Account{ID: "ana", Kbps: 2 * mbit}}, 2.5*mb), 10*time.Second)
		})
		all.Go(func() {
			about(t, "10 MB over the other 8", download(t, p, Download{Account: Account{ID: "ben"}}, 10*mb), 10*time.Second)
		})
		all.Wait()
	})
}

// Playback goes out at once whatever the limit, and downloads get what it
// leaves, down to a trickle where it leaves nothing.
func TestPlaybackIsNeverHeldAndDownloadsMakeRoom(t *testing.T) {
	t.Parallel()
	const limit = 4 * mbit
	for name, streams := range map[string][]int{ // kbit/s each
		"a quarter of the line":                 {mbit},
		"two listeners taking half of it":       {mbit, mbit},
		"nine tenths of it":                     {limit * 9 / 10},
		"all of it":                             {limit},
		"two listeners taking half again of it": {limit, limit / 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := New()
				p.SetLimits(Limits{Serve: limit})
				ctx, cancel := context.WithCancel(t.Context())
				const during = 5 * time.Minute
				var all sync.WaitGroup
				listened := 0
				for _, kbps := range streams {
					listened += kbps
					all.Go(func() {
						// Four-second segments, as the engine cuts them, every
						// listener's at the same moment.
						const segment = 4 * time.Second
						w := p.Playback(&sink{})
						for next := time.Now(); ctx.Err() == nil; next = next.Add(segment) {
							time.Sleep(time.Until(next))
							began := time.Now()
							io.Copy(w, zeros(int64(kbps)*125*int64(segment/time.Second)))
							if held := time.Since(began); held != 0 {
								t.Errorf("a segment waited %v", held)
							}
						}
					})
				}
				client := &sink{}
				all.Go(func() {
					w, done := p.Download(ctx, client, Download{})
					defer done()
					io.Copy(w, zeros(1<<40))
				})
				time.Sleep(during)
				got := int(client.total() * 8 / 1000 / int64(during/time.Second))
				cancel()
				all.Wait()
				left := max(0, limit-listened)
				if got < left*95/100 || got > left*105/100+limit/40 {
					t.Errorf("a download got %d kbit/s beside %d of %d, want about %d", got, listened, limit, left)
				}
			})
		})
	}
}

// What playback sends past the limit holds downloads back while it lasts and
// a moment after, never for as long as it would take to pay for.
func TestDownloadsAreBackSoonAfterABurst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.SetLimits(Limits{Serve: mbit})
		// A player buffering a whole album at line speed: 40 minutes' worth.
		if _, err := io.Copy(p.Playback(&sink{}), zeros(300*mb)); err != nil {
			t.Fatal(err)
		}
		about(t, "1 MB after the burst", download(t, p, Download{}, mb), 8*time.Second+maxOwed)
	})
}

// However low the limit and however much is played, no download stands still
// for as long as a client waits for a byte.
func TestNoDownloadStandsStillForLong(t *testing.T) {
	t.Parallel()
	const patience = 8 * time.Second
	for name, c := range map[string]struct {
		limits  Limits
		played  int // kbit/s
		running int
	}{
		"three files at 64 kbit/s":             {limits: Limits{Serve: 64}, running: 3},
		"three files under more than the line": {limits: Limits{Serve: mbit}, played: 3 * mbit, running: 3},
		"twenty files under a full line":       {limits: Limits{Serve: 2 * mbit}, played: 2 * mbit, running: 20},
		"a hundred files":                      {limits: Limits{Serve: 2 * mbit}, running: 100},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := New()
				p.SetLimits(c.limits)
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
				defer cancel()
				var all sync.WaitGroup
				all.Go(func() {
					w := p.Playback(&sink{})
					for c.played > 0 && ctx.Err() == nil {
						w.Write(make([]byte, c.played*125/10))
						time.Sleep(100 * time.Millisecond)
					}
				})
				for range c.running {
					all.Go(func() {
						client := &sink{last: time.Now()}
						w, done := p.Download(ctx, client, Download{})
						defer done()
						io.Copy(w, zeros(100*mb))
						if client.stood > patience {
							t.Errorf("a download stood still for %v", client.stood)
						}
					})
				}
				all.Wait()
			})
		})
	}
}

// A client that hesitates now and then still gets its whole speed.
func TestALateTurnIsMadeUpFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.SetLimits(Limits{Serve: 2 * mbit})
		began := time.Now()
		w, done := p.Download(t.Context(), &hesitant{sink: &sink{}}, Download{})
		defer done()
		io.Copy(w, zeros(10*mb))
		about(t, "10 MB to a client that stops for a fifth of a second each second", time.Since(began), 40*time.Second)
	})
}

type hesitant struct {
	*sink
	next time.Time
}

func (h *hesitant) Write(b []byte) (int, error) {
	if now := time.Now(); now.After(h.next) {
		h.next = now.Add(time.Second)
		time.Sleep(200 * time.Millisecond)
	}
	return h.sink.Write(b)
}

// A limit set, changed or lifted reaches a download that is running, on
// whichever line it is.
func TestAChangedLimitReachesARunningDownload(t *testing.T) {
	t.Parallel()
	ana := Download{Account: Account{ID: "ana"}, Device: "phone"}
	for name, set := range map[string]func(p *Pacer, kbps int){
		"the server's":      func(p *Pacer, kbps int) { p.SetLimits(Limits{Serve: kbps}) },
		"each account's":    func(p *Pacer, kbps int) { p.SetLimits(Limits{ServePerUser: kbps}) },
		"the account's own": func(p *Pacer, kbps int) { p.SetAccount(Account{ID: "ana", Kbps: kbps}) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				p := New()
				client := &sink{}
				ctx, cancel := context.WithCancel(t.Context())
				// The client's own line, 100 Mbit/s, is what holds it with no limit.
				slow := &slowly{sink: client, rate: 100 * mbit}
				w, done := p.Download(ctx, slow, ana)
				var running sync.WaitGroup
				running.Go(func() {
					defer done()
					io.Copy(w, zeros(1<<40))
				})
				rate := func() int64 {
					time.Sleep(5 * time.Second) // for the change to take
					before := client.total()
					time.Sleep(10 * time.Second)
					return (client.total() - before) * 8 / 10 / 1000
				}
				for _, step := range []struct{ kbps, want int64 }{{0, 100 * mbit}, {8 * mbit, 8 * mbit}, {mbit, mbit}, {20 * mbit, 20 * mbit}, {0, 100 * mbit}} {
					set(p, int(step.kbps))
					if got := rate(); got < step.want*9/10 || got > step.want*11/10 {
						t.Errorf("at %d kbit/s it goes at %d", step.kbps, got)
					}
				}
				cancel()
				slow.close()
				running.Wait()
			})
		})
	}
}

// slowly is a client on a line of its own.
type slowly struct {
	*sink
	rate   int
	mu     sync.Mutex
	closed bool
}

func (s *slowly) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}

func (s *slowly) Write(b []byte) (int, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return 0, errors.New("gone")
	}
	time.Sleep(time.Duration(len(b)) * 8 * time.Millisecond / time.Duration(s.rate))
	return s.sink.Write(b)
}

// flushed notes when the answer's head went out.
type flushed struct {
	*sink
	head time.Time
}

func (f *flushed) Flush() { f.head = time.Now() }

// A client learns what it is getting at once, though the first of it waits.
func TestTheHeadOfAnAnswerDoesNotWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.SetLimits(Limits{Serve: mbit})
		io.Copy(p.Playback(&sink{}), zeros(300*mb))
		began := time.Now()
		client := &flushed{sink: &sink{}}
		w, done := p.Download(t.Context(), client, Download{})
		defer done()
		w.WriteHeader(http.StatusOK)
		w.Write(make([]byte, 1000))
		if client.head != began || client.last != began.Add(maxWait) {
			t.Errorf("the head went out after %v and the first piece after %v, want 0 and %v", client.head.Sub(began), client.last.Sub(began), maxWait)
		}
	})
}

func TestAClientThatLeavesEndsTheWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.SetLimits(Limits{Serve: 1})
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
		defer cancel()
		began := time.Now()
		w, done := p.Download(ctx, &sink{}, Download{})
		defer done()
		if _, err := io.Copy(w, zeros(mb)); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the copy ended with %v", err)
		}
		if took := time.Since(began); took != 100*time.Second {
			t.Errorf("it ended after %v, want as the client left", took)
		}
	})
}

// handed notes what the writer below is handed.
type handed struct {
	*httptest.ResponseRecorder
	files, other int
	longest      int64
}

func (h *handed) ReadFrom(src io.Reader) (int64, error) {
	if lr, ok := src.(*io.LimitedReader); ok {
		h.longest = max(h.longest, lr.N)
		if _, ok := lr.R.(*os.File); ok {
			h.files++
			return io.Copy(h.ResponseRecorder, src)
		}
	}
	h.other++
	return io.Copy(h.ResponseRecorder, src)
}

// A file reaches the socket as a file, which is what sendfile needs, a piece
// at a time so a limit set meanwhile is met, and whole.
func TestAFileStaysAFileToTheSocket(t *testing.T) {
	t.Parallel()
	body := make([]byte, 3*freePiece+77)
	for i := range body {
		body[i] = byte(i * 7)
	}
	path := filepath.Join(t.TempDir(), "a.flac")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	limited := New()
	limited.SetLimits(Limits{Serve: 1000 * mbit})
	for name, c := range map[string]struct {
		p       *Pacer
		wrap    func(p *Pacer, w http.ResponseWriter) http.ResponseWriter
		longest int64
	}{
		"a download":              {New(), asDownload, freePiece},
		"a download with a limit": {limited, asDownload, piece},
		"playback":                {New(), asPlayback, freePiece},
		"playback with a limit":   {limited, asPlayback, piece},
	} {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		below := &handed{ResponseRecorder: httptest.NewRecorder()}
		r := httptest.NewRequest(http.MethodGet, "/a.flac", nil)
		http.ServeContent(c.wrap(c.p, below), r, "a.flac", time.Time{}, f)
		f.Close()
		if below.files == 0 || below.other != 0 || below.longest > c.longest {
			t.Errorf("%s: %d file pieces, %d others, the longest %d (want at most %d)", name, below.files, below.other, below.longest, c.longest)
		}
		if !bytes.Equal(below.Body.Bytes(), body) {
			t.Errorf("%s: %d bytes arrived of %d, or others", name, below.Body.Len(), len(body))
		}
	}
}

func asDownload(p *Pacer, w http.ResponseWriter) http.ResponseWriter {
	out, _ := p.Download(context.Background(), w, Download{})
	return out
}

func asPlayback(p *Pacer, w http.ResponseWriter) http.ResponseWriter { return p.Playback(w) }

// bodies answers every request with n bytes of silence.
type bodies struct{ n int64 }

func (b bodies) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Request: r, Body: io.NopCloser(zeros(b.n))}, nil
}

func TestTheServersOwnDownloadsComeInAtTheLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.SetLimits(Limits{Serve: 1, ServePerUser: 1, Fetch: 2 * mbit})
		client := &http.Client{Transport: p.Transport(bodies{n: mb}, func(r *http.Request) bool { return r.URL.Host == "audio.example" })}
		get := func(ctx context.Context, url string) time.Duration {
			began := time.Now()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			resp, err := client.Do(req)
			if err != nil {
				t.Error(err)
				return 0
			}
			defer resp.Body.Close()
			if n, err := io.Copy(io.Discard, resp.Body); err != nil || n != mb {
				t.Errorf("read %d bytes: %v", n, err)
			}
			return time.Since(began)
		}
		if took := get(t.Context(), "https://pages.example/watch"); took != 0 {
			t.Errorf("a page waited %v", took)
		}
		// Four pieces of one video at once, as a downloader asks for them.
		var held time.Duration
		ctx := OnWait(t.Context(), func(d time.Duration) { held += d })
		began := time.Now()
		var all sync.WaitGroup
		for range 4 {
			all.Go(func() { get(ctx, "https://audio.example/video") })
		}
		all.Wait()
		about(t, "4 MB at 2 Mbit/s", time.Since(began), 16*time.Second)
		// The time that went by, not the sum of what each piece waited.
		about(t, "the wait it was told of", held, 16*time.Second)
	})
}

// WaxTap gives a host up that is silent for half a minute, and reads four
// pieces of a video at once: a low limit holds for them together, and none of
// their reads takes long.
func TestALowLimitHoldsWithNoReadTakingLong(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.SetLimits(Limits{Fetch: 24})
		paced := p.Transport(bodies{n: mb / 4}, func(*http.Request) bool { return true })
		started := time.Now()
		var all sync.WaitGroup
		for range 4 {
			all.Go(func() {
				resp, err := paced.RoundTrip(httptest.NewRequest(http.MethodGet, "https://audio.example/video", nil))
				if err != nil {
					t.Error(err)
					return
				}
				buf := make([]byte, 32<<10)
				for err == nil {
					began := time.Now()
					_, err = resp.Body.Read(buf)
					if took := time.Since(began); took > 5*time.Second {
						t.Errorf("one read took %v", took)
						return
					}
				}
			})
		}
		all.Wait()
		about(t, "1 MB at 24 kbit/s", time.Since(started), 8*mb/24*time.Millisecond)
	})
}

func TestAFetchThatIsCalledOffEndsItsWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.SetLimits(Limits{Fetch: 1})
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://audio.example/video", nil)
		resp, err := p.Transport(bodies{n: mb}, func(*http.Request) bool { return true }).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		if _, err := io.Copy(io.Discard, resp.Body); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the read ended with %v", err)
		}
		if took := time.Since(began); took != 100*time.Second {
			t.Errorf("it ended after %v, want as it was called off", took)
		}
	})
}
