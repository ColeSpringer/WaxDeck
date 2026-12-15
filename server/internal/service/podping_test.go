package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/colespringer/waxbin/model"
)

// TestNormalizeFeedURL pins what the podping index folds and what it
// leaves alone. Folding too little means a host that pings
// `HTTPS://Example.com/feed.xml` never matches the subscription stored
// as `https://example.com/feed.xml`; folding too much collapses two real
// feeds - a tokenized member feed and its free one differ only in a
// query string - onto one row and syncs the wrong show.
func TestNormalizeFeedURL(t *testing.T) {
	t.Parallel()
	same := [][2]string{
		{"https://example.com/feed.xml", "HTTPS://Example.COM/feed.xml"},
		{"https://example.com/feed.xml", "  https://example.com/feed.xml  "},
		{"https://example.com/feed.xml", "https://example.com:443/feed.xml"},
		{"http://example.com/feed.xml", "http://example.com:80/feed.xml"},
		{"https://example.com", "https://example.com/"},
	}
	for _, pair := range same {
		a, b := normalizeFeedURL(pair[0]), normalizeFeedURL(pair[1])
		if a == "" || a != b {
			t.Errorf("normalize(%q)=%q and normalize(%q)=%q, want one key", pair[0], a, pair[1], b)
		}
	}

	distinct := [][2]string{
		// A path's case is the host's business, not this function's.
		{"https://example.com/Feed.xml", "https://example.com/feed.xml"},
		// The member feed and the free one.
		{"https://example.com/feed.xml?token=abc", "https://example.com/feed.xml"},
		// A trailing slash below the root is a different path, and some
		// hosts serve both.
		{"https://example.com/show/", "https://example.com/show"},
		{"https://example.com/feed.xml", "https://other.example.com/feed.xml"},
	}
	for _, pair := range distinct {
		a, b := normalizeFeedURL(pair[0]), normalizeFeedURL(pair[1])
		if a == b {
			t.Errorf("normalize collapsed %q and %q onto %q", pair[0], pair[1], a)
		}
	}

	// Anything that is not an http(s) URL is not a feed this catalog can
	// hold, and an empty key is what keeps a private show's blank feed
	// URL out of the index - where it would otherwise match every
	// unparseable iri on the chain.
	for _, raw := range []string{
		"", "   ", "mailto:someone@example.com", "ipns://example",
		"example.com/feed.xml", "https://", "://nonsense",
	} {
		if got := normalizeFeedURL(raw); got != "" {
			t.Errorf("normalize(%q) = %q, want no key", raw, got)
		}
	}
}

// TestPodpingSyncFloor covers the per-show minimum interval. A busy
// network puts several notifications on the chain for one publish - a
// writer retrying, a host pinging its live and update states together -
// and without a floor each one is a request to the host for the same
// episode.
func TestPodpingSyncFloor(t *testing.T) {
	t.Parallel()
	l := bareLibrary(&core{})
	const show = "pc-01JZX5N8QW3F4V9T2B7KD3M9R6"
	if !l.Podcasts.claimPodpingSync(show) {
		t.Fatal("the first ping for a show was refused")
	}
	if l.Podcasts.claimPodpingSync(show) {
		t.Error("a second ping inside the floor claimed a sync")
	}
	// The floor is per show: one busy feed must not mute another.
	if !l.Podcasts.claimPodpingSync("pc-01JZX5N8QW3F4V9T2B7KD3M9R7") {
		t.Error("a different show was held behind the first one's floor")
	}
}

// TestPodpingIndexInvalidationSurvivesARebuild covers the race the
// generation counter exists for.
//
// The index is built outside the lock, because building it is a catalog
// read and holding the mutex across one would stall every notification
// behind it. That leaves a window: a subscription landing mid-build
// invalidates an index that is about to be replaced by a snapshot taken
// before it. Committing that snapshot unconditionally would hide the
// new show and mark the result fresh for a full TTL, so its first ping
// - and every ping for five minutes - would find nothing, which is
// exactly what invalidating on subscribe was added to prevent.
func TestPodpingIndexInvalidationSurvivesARebuild(t *testing.T) {
	t.Parallel()
	l := bareLibrary(&core{})
	const feed = "https://example.com/feed.xml"

	// A build begins and reads the generation it started from.
	l.Podcasts.podping.mu.Lock()
	gen := l.Podcasts.podping.gen
	l.Podcasts.podping.mu.Unlock()

	// A subscription lands while that build is still reading.
	l.Podcasts.InvalidatePodpingFeeds()

	// The build finishes and offers its pre-subscription snapshot.
	stale := map[string]model.PID{feed: "pc-01JZX5N8QW3F4V9T2B7KD3M9R6"}
	if got := l.Podcasts.commitPodpingIndex(stale, gen); len(got) != 1 {
		t.Fatalf("the caller was not given an index to answer with: %v", got)
	}
	l.Podcasts.podping.mu.Lock()
	cached, built := l.Podcasts.podping.byFeed, l.Podcasts.podping.built
	l.Podcasts.podping.mu.Unlock()
	if cached != nil || !built.IsZero() {
		t.Fatal("a snapshot taken before an invalidation was cached as fresh")
	}

	// A build that started after the invalidation commits normally.
	l.Podcasts.podping.mu.Lock()
	gen = l.Podcasts.podping.gen
	l.Podcasts.podping.mu.Unlock()
	l.Podcasts.commitPodpingIndex(stale, gen)
	l.Podcasts.podping.mu.Lock()
	cached, built = l.Podcasts.podping.byFeed, l.Podcasts.podping.built
	l.Podcasts.podping.mu.Unlock()
	if cached == nil || built.IsZero() {
		t.Fatal("an uncontested rebuild did not cache")
	}
}

// A feed its host moves for good is stored at its new address by the
// next sync, and a ping naming that address finds the show at once.
func TestASyncThatMovesAFeedRebuildsThePodpingIndex(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx, svc, uc, _ := openServiceAt(t, dir, func(cfg *Config) {
		cfg.PodcastDir = filepath.Join(dir, "podcasts")
		cfg.PodcastRootName = "podcasts"
		cfg.AllowPrivateFeedHosts = true
	})
	var moved atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old.xml" && moved.Load() {
			http.Redirect(w, r, "/new.xml", http.StatusMovedPermanently)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		fmt.Fprint(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>Moving</title>`+
			`<item><title>One</title><guid>mv-1</guid></item></channel></rss>`)
	}))
	t.Cleanup(ts.Close)
	sub, _, err := svc.Podcasts.Subscribe(ctx, uc, SubscribeRequest{URL: ts.URL + "/old.xml"})
	if err != nil {
		t.Fatal(err)
	}
	_, show, _ := parseAPIPID(sub.Show.PID)
	if index, err := svc.Podcasts.podpingFeeds(ctx); err != nil || index[normalizeFeedURL(ts.URL+"/old.xml")] != show {
		t.Fatalf("index = %v (%v), want the show at its first address", index, err)
	}
	moved.Store(true)
	if _, err := svc.Podcasts.syncShow(ctx, show, syncOwn); err != nil {
		t.Fatal(err)
	}
	if pod, err := svc.lib.Podcasts().Get(ctx, show); err != nil || pod.FeedURL != ts.URL+"/new.xml" {
		t.Fatalf("stored address = %+v (%v), want the moved one", pod, err)
	}
	index, err := svc.Podcasts.podpingFeeds(ctx)
	if err != nil || index[normalizeFeedURL(ts.URL+"/new.xml")] != show {
		t.Errorf("index = %v (%v), want the show at its moved address", index, err)
	}
}
