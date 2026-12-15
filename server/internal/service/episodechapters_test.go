package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"
	"github.com/colespringer/waxbin/waxerr"
)

// withOpenShows reads every show as an open feed, so a made-up episode has
// a show for the fetch to read its terms from.
func withOpenShows(svc *Library) *Library {
	svc.Podcasts.showReadHook = func(_ context.Context, pid model.PID) (*model.Podcast, error) {
		return &model.Podcast{PID: pid, FeedURL: "https://feeds.example/feed.xml"}, nil
	}
	return svc
}

func chaptersEpisode(pid, rawURL string) *model.Episode {
	return &model.Episode{PID: model.PID(pid), ChaptersURL: rawURL, DurationMS: 60_000}
}

// chaptersLibrary is a service whose catalog chapters fetch is fetch, and
// whose guard reads the clock now.
func chaptersLibrary(t *testing.T, now func() time.Time, fetch func(context.Context, model.PID) error) (*Library, *atomic.Int32) {
	t.Helper()
	_, svc, _ := newCatalogFixture(t)
	var calls atomic.Int32
	svc.Podcasts.chaptersFetchHook = func(ctx context.Context, pid model.PID) error {
		calls.Add(1)
		return fetch(ctx, pid)
	}
	svc.Podcasts.chapterDocs.now = now
	return withOpenShows(svc), &calls
}

// providerFailure is a chapters fetch the host failed, for reason.
func providerFailure(reason waxerr.Reason) error {
	return source.NewProviderError(model.SourceRSS, "fetch",
		waxerr.New(waxerr.CodeIO, "netsafe.Do", "failed").WithReason(reason))
}

// A document that is missing, bad or lists no chapters is not asked for
// again on every read of its episode, and is asked again once the miss
// expires, so chapters a feed adds later are seen.
func TestChaptersAMissIsRememberedForAWhile(t *testing.T) {
	t.Parallel()
	clock := time.Unix(1_700_000_000, 0)
	svc, calls := chaptersLibrary(t, func() time.Time { return clock }, func(context.Context, model.PID) error {
		return providerFailure(source.ReasonHTTPStatus)
	})
	ctx := context.Background()
	ep := chaptersEpisode("ep-1", "https://cdn.example/ep-1.json")
	other := chaptersEpisode("ep-2", "https://cdn.example/ep-2.json")

	for range 2 {
		svc.Podcasts.fetchedChapters(ctx, "", ep)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("fetches = %d, want one while the miss is kept", n)
	}
	svc.Podcasts.fetchedChapters(ctx, "", other)
	if n := calls.Load(); n != 2 {
		t.Fatalf("fetches = %d, want another episode on the same host asked", n)
	}
	clock = clock.Add(chaptersMissTTL)
	svc.Podcasts.fetchedChapters(ctx, "", ep)
	if n := calls.Load(); n != 3 {
		t.Errorf("fetches = %d, want the episode asked again once its miss expired", n)
	}
}

// A host that gives no answer, or not within the budget, costs its wait
// once for all of its documents, not once per episode; another host's
// documents are still asked for.
func TestChaptersAHostThatDoesNotAnswerCostsOneWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fetch func(context.Context, model.PID) error
	}{
		{"transport", func(context.Context, model.PID) error { return providerFailure(source.ReasonTransport) }},
		{"timeout", func(ctx context.Context, _ model.PID) error {
			<-ctx.Done()
			return waxerr.Classify(waxerr.CodeCanceled, "podcast.FetchChapters", ctx.Err())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, calls := chaptersLibrary(t, nil, tc.fetch)
			svc.Podcasts.chapterDocs.timeout = 20 * time.Millisecond
			ctx := context.Background()
			svc.Podcasts.fetchedChapters(ctx, "", chaptersEpisode("ep-1", "https://dead.example/ep-1.json"))
			svc.Podcasts.fetchedChapters(ctx, "", chaptersEpisode("ep-2", "https://DEAD.example/ep-2.json"))
			if n := calls.Load(); n != 1 {
				t.Fatalf("fetches = %d, want the dead host asked once", n)
			}
			svc.Podcasts.fetchedChapters(ctx, "", chaptersEpisode("ep-3", "https://live.example/ep-3.json"))
			if n := calls.Load(); n != 2 {
				t.Errorf("fetches = %d, want another host still asked", n)
			}
		})
	}
}

// A reader who left before the fetch ended, and a catalog away for a
// hand-off, judged no document: the next read asks again.
func TestChaptersAnUnjudgedFetchIsNoMiss(t *testing.T) {
	t.Parallel()
	ep := chaptersEpisode("ep-1", "https://cdn.example/ep-1.json")

	svc, calls := chaptersLibrary(t, nil, func(ctx context.Context, _ model.PID) error {
		<-ctx.Done()
		return waxerr.Classify(waxerr.CodeCanceled, "podcast.FetchChapters", ctx.Err())
	})
	left, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	svc.Podcasts.fetchedChapters(left, "", ep)
	<-left.Done()
	svc.Podcasts.chaptersFetchHook = func(context.Context, model.PID) error {
		calls.Add(1)
		return nil
	}
	svc.Podcasts.fetchedChapters(context.Background(), "", ep)
	if n := calls.Load(); n != 2 {
		t.Errorf("fetches = %d, want a read after a reader left to ask again", n)
	}

	away, awayCalls := chaptersLibrary(t, nil, func(context.Context, model.PID) error {
		return waxerr.New(waxerr.CodeIO, "store.PutEpisodeChapters", "store is closed")
	})
	for range 2 {
		away.Podcasts.fetchedChapters(context.Background(), "", ep)
	}
	if n := awayCalls.Load(); n != 2 {
		t.Errorf("fetches = %d, want a read after maintenance to ask again", n)
	}
}

// Readers of one episode share its fetch: one that comes while it runs
// waits for it rather than asking the host again, and one that leaves
// meanwhile answers without chapters.
func TestChaptersReadersOfOneEpisodeShareItsFetch(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	svc, calls := chaptersLibrary(t, nil, func(context.Context, model.PID) error {
		close(entered)
		<-release
		return nil
	})
	ep := chaptersEpisode("ep-1", "https://cdn.example/ep-1.json")
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Podcasts.fetchedChapters(context.Background(), "", ep)
	}()
	<-entered

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if got := svc.Podcasts.fetchedChapters(ctx, "", ep); len(got) != 0 {
		t.Errorf("a reader who left while the fetch ran got %+v", got)
	}
	close(release)
	<-done
	if n := calls.Load(); n != 1 {
		t.Errorf("fetches = %d, want one for both readers", n)
	}

	var g chaptersGuard
	if missed, wait, lead := g.claim("ep-1", "cdn.example"); missed || wait != nil || !lead {
		t.Fatalf("first claim = %v, %v, %v; want to lead", missed, wait, lead)
	}
	_, wait, lead := g.claim("ep-1", "cdn.example")
	if wait == nil || lead {
		t.Fatalf("second claim = %v, %v; want to wait", wait, lead)
	}
	g.release("ep-1")
	select {
	case <-wait:
	default:
		t.Error("the waiter was not let go when the fetch ended")
	}
}

// Whether a document may be fetched, and for whom, is the show's to say. A
// non-subscriber of a private show gets no fetch and a read without
// chapters; a show that cannot be read gives none and is no miss, so
// chapters come once it reads again.
func TestChaptersOfAShowThatCannotBeReadAreNone(t *testing.T) {
	t.Parallel()
	svc, calls := chaptersLibrary(t, nil, func(context.Context, model.PID) error { return nil })
	ctx := context.Background()
	ep := chaptersEpisode("ep-1", "https://cdn.example/ep-1.json")

	svc.Podcasts.showReadHook = func(_ context.Context, pid model.PID) (*model.Podcast, error) {
		return &model.Podcast{PID: pid, FeedURL: "https://feeds.example/feed.xml", AuthUser: "member"}, nil
	}
	if got := svc.Podcasts.fetchedChapters(ctx, "not-a-subscriber", ep); len(got) != 0 {
		t.Errorf("a non-subscriber of a private show got %+v", got)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("fetches = %d for a non-subscriber of a private show, want none", n)
	}

	svc.Podcasts.showReadHook = func(context.Context, model.PID) (*model.Podcast, error) {
		return nil, errors.New("store is closed")
	}
	svc.Podcasts.fetchedChapters(ctx, "", ep)
	if n := calls.Load(); n != 0 {
		t.Fatalf("fetches = %d for a show that cannot be read, want none", n)
	}
	withOpenShows(svc)
	svc.Podcasts.fetchedChapters(ctx, "", ep)
	if n := calls.Load(); n != 1 {
		t.Errorf("fetches = %d once the show reads, want one", n)
	}
}

// streamedChapters is a subscribed show whose one episode is only streamed
// and points at a chapters document on the feed's host.
type streamedChapters struct {
	ctx     context.Context
	svc     *Library
	uc      *UserCtx
	episode string // API pid
	host    *httptest.Server
	asks    atomic.Int32
	// entered and gate, when gate is set, hold the document's answer
	// until gate closes, saying on entered that it was asked.
	entered chan struct{}
	gate    chan struct{}
}

func newStreamedChapters(t *testing.T, gated bool) *streamedChapters {
	t.Helper()
	dir := t.TempDir()
	f := &streamedChapters{}
	if gated {
		f.entered, f.gate = make(chan struct{}), make(chan struct{})
	}
	f.ctx, f.svc, f.uc, _ = openServiceAt(t, dir, func(cfg *Config) {
		cfg.PodcastDir = filepath.Join(dir, "podcasts")
		cfg.PodcastRootName = "podcasts"
		cfg.AllowPrivateFeedHosts = true
	})
	f.host = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chapters.json") {
			if f.asks.Add(1) == 1 && f.gate != nil {
				close(f.entered)
				<-f.gate
			}
			w.Header().Set("Content-Type", "application/json+chapters")
			fmt.Fprint(w, `{"version":"1.2.0","chapters":[{"startTime":0,"title":"One"},{"startTime":30,"title":"Two"}]}`)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0" xmlns:podcast="https://podcastindex.org/namespace/1.0"><channel><title>Chapter Show</title>
<item><title>One</title><guid>chapters-1</guid><enclosure url="http://%[1]s/one.mp3" type="audio/mpeg" length="100"/>
<podcast:chapters url="http://%[1]s/chapters.json" type="application/json+chapters"/></item>
</channel></rss>`, r.Host)
	}))
	t.Cleanup(f.host.Close)
	sub, _, err := f.svc.Podcasts.Subscribe(f.ctx, f.uc, SubscribeRequest{URL: f.host.URL + "/feed.xml"})
	if err != nil {
		t.Fatal(err)
	}
	eps, _, err := f.svc.Podcasts.Episodes(f.ctx, f.uc, sub.Show.PID, "", 10)
	if err != nil || len(eps) != 1 {
		t.Fatalf("episodes = %+v (%v), want one", eps, err)
	}
	f.episode = eps[0].PID
	return f
}

func (f *streamedChapters) titles(t *testing.T) []string {
	t.Helper()
	det, err := f.svc.Podcasts.EpisodeDetailFor(f.ctx, f.uc, f.episode)
	if err != nil {
		t.Fatal(err)
	}
	return markTitles(det.Chapters)
}

func markTitles(marks []ChapterMark) []string {
	var out []string
	for _, m := range marks {
		out = append(out, m.Title)
	}
	return out
}

// The first open stores the episode's chapters in the catalog: the
// catalog's own episode read carries them, and later opens answer them with
// the host gone.
func TestStreamedEpisodeChaptersAreStoredInTheCatalog(t *testing.T) {
	t.Parallel()
	f := newStreamedChapters(t, false)
	want := []string{"One", "Two"}
	if got := f.titles(t); !slices.Equal(got, want) {
		t.Fatalf("chapters on first open = %v, want %v", got, want)
	}
	f.host.Close()

	_, bare, _ := parseAPIPID(f.episode)
	det, err := f.svc.lib.Podcasts().Episode(f.ctx, bare)
	if err != nil {
		t.Fatal(err)
	}
	var stored []string
	for _, c := range det.Chapters {
		stored = append(stored, c.Title)
	}
	if !slices.Equal(stored, want) {
		t.Fatalf("the catalog holds chapters %v, want %v", stored, want)
	}
	if got := f.titles(t); !slices.Equal(got, want) {
		t.Errorf("chapters with the host gone = %v, want the stored %v", got, want)
	}
	if n := f.asks.Load(); n != 1 {
		t.Errorf("the host was asked %d times, want once", n)
	}
}

// A reader who opens the episode while its first fetch runs waits for it
// and answers what it stored, with no second request to the host.
func TestChaptersAReaderWhoComesDuringTheFetchGetsWhatItStored(t *testing.T) {
	t.Parallel()
	f := newStreamedChapters(t, true)
	want := []string{"One", "Two"}
	answers := make(chan []string, 2)
	open := func() {
		det, err := f.svc.Podcasts.EpisodeDetailFor(f.ctx, f.uc, f.episode)
		if err != nil {
			t.Error(err)
		}
		answers <- markTitles(det.Chapters)
	}
	go open()
	<-f.entered
	go open()
	select {
	case got := <-answers:
		t.Fatalf("a reader answered %v while the fetch ran, want it to wait", got)
	case <-time.After(100 * time.Millisecond):
	}
	close(f.gate)
	for range 2 {
		if got := <-answers; !slices.Equal(got, want) {
			t.Errorf("a reader answered %v, want %v", got, want)
		}
	}
	if n := f.asks.Load(); n != 1 {
		t.Errorf("the host was asked %d times, want once", n)
	}
}
