package service

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"

	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// channelSource is a YouTube channel as its provider lists it: what is
// newer than the poll's cursor, all of it for a first listing or once the
// cursor's upload is gone, the newest looked up and the rest bare. Each
// upload's picture is at pictures.
type channelSource struct {
	mu       sync.Mutex
	uploads  []string // newest first
	refused  bool     // every lookup is refused
	older    []string // the next poll brings these as the show's backlog
	pictures string
	down     bool // the picture host is
	held     syncsource.HeldEpisodes
}

func (c *channelSource) AskCatalog(held syncsource.HeldEpisodes) { c.held = held }

func (c *channelSource) SourceType() model.SourceType { return model.SourceYouTube }

func (c *channelSource) Resolve(context.Context, source.Request) (*source.Resolved, error) {
	return &source.Resolved{IdentityKey: "youtube:UUchannel", SourceID: "UUchannel", SourceType: model.SourceYouTube, Title: "Channel"}, nil
}

func (c *channelSource) Enumerate(ctx context.Context, req source.Request) (*source.Enumeration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	feed := &model.Feed{Title: "Channel"}
	for i, id := range c.uploads {
		if id == req.ETag {
			break
		}
		ep := model.FeedEpisode{GUID: id, Title: id, EnclosureURL: "https://www.youtube.com/watch?v=" + id, EnclosureType: "audio/mp4"}
		if !c.refused && i == 0 {
			ep.Description, ep.ImageURL, ep.DurationMS = "About "+id, c.pictures+"/"+id+".png", 90_000
			ep.PubDateNS = time.Date(2026, 1, len(c.uploads)-i, 0, 0, 0, 0, time.UTC).UnixNano()
			if feed.ImageURL == "" {
				feed.ImageURL = ep.ImageURL
			}
		}
		feed.Episodes = append(feed.Episodes, ep)
	}
	for _, id := range c.older {
		feed.Episodes = append(feed.Episodes, model.FeedEpisode{GUID: id, Title: id, EnclosureURL: "https://www.youtube.com/watch?v=" + id, EnclosureType: "audio/mp4"})
		syncsource.TellBacklog(ctx, id)
	}
	c.older = nil
	if req.ETag != "" && len(feed.Episodes) == 0 {
		return &source.Enumeration{NotModified: true, ETag: req.ETag, IdentityKey: "youtube:UUchannel"}, nil
	}
	return &source.Enumeration{Feed: feed, ETag: c.uploads[0], LastModified: "read to here", IdentityKey: "youtube:UUchannel"}, nil
}

func (c *channelSource) Fetch(context.Context, source.FetchRequest, io.Writer) (*source.FetchResult, error) {
	return nil, errors.New("no media")
}

func (c *channelSource) change(with func(*channelSource)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	with(c)
}

const channelURL = "https://www.youtube.com/@channel"

// openChannel follows a channel through three uploads, one poll each, so
// the catalog holds all three looked up.
func openChannel(t *testing.T) (showArtFixture, *channelSource) {
	t.Helper()
	dir := t.TempDir()
	src := &channelSource{uploads: []string{"one"}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		src.mu.Lock()
		down := src.down
		src.mu.Unlock()
		if down {
			http.Error(w, "not now", http.StatusServiceUnavailable)
			return
		}
		w.Write(channelPicture(t, filepath.Base(r.URL.Path)))
	}))
	t.Cleanup(ts.Close)
	src.pictures = ts.URL
	ctx, svc, uc, _ := openServiceAt(t, dir, func(cfg *Config) {
		cfg.PodcastDir, cfg.PodcastRootName = filepath.Join(dir, "podcasts"), "podcasts"
		cfg.AllowPrivateFeedHosts = true
		cfg.SourceProviders = []source.Provider{src}
	})
	show := apiPID(PrefixPodcast, model.PID(followShow(t, ctx, svc, uc, SubscribeRequest{URL: channelURL, SourceType: "youtube"})))
	f := showArtFixture{ctx: ctx, svc: svc, uc: uc, show: show, ref: apiRef(t, show)}
	for _, next := range []string{"two", "three"} {
		src.change(func(c *channelSource) { c.uploads = slices.Insert(c.uploads, 0, next) })
		if _, err := svc.lib.Podcasts().Sync(ctx, f.ref.PID); err != nil {
			t.Fatal(err)
		}
	}
	f.checkUploads(t, "polled")
	return f, src
}

// channelPicture is an upload's picture, each its own.
func channelPicture(t *testing.T, name string) []byte {
	return coverPNG(t, uint8(40+30*len(name)))
}

// checkUploads checks every upload keeps what its lookup said.
func (f showArtFixture) checkUploads(t *testing.T, when string) {
	t.Helper()
	eps, err := f.svc.lib.Podcasts().Episodes(f.ctx, f.ref.PID, 0)
	if err != nil || len(eps) != 3 {
		t.Fatalf("%s: %d episodes, %v; want 3", when, len(eps), err)
	}
	for _, ep := range eps {
		if ep.Description != "About "+ep.GUID || ep.PubDateNS == 0 || ep.ImageURL == "" {
			t.Errorf("%s: %s reads %q, dated %d, pictured %q; want what its lookup said", when, ep.GUID, ep.Description, ep.PubDateNS, ep.ImageURL)
		}
	}
}

// The rest of a long list, brought once a listing goes that far, is no
// news: nobody is told of it, it is not downloaded and a refresh does not
// count it. What is new in the same poll is, looked up or not.
func TestAShowsBacklogIsNoNews(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		f, src := openChannel(t)
		if _, err := f.svc.Podcasts.PutSubscriptionSettings(f.ctx, f.uc, f.show, SubscriptionSettings{AutoDownload: true}); err != nil {
			t.Fatal(err)
		}
		show := string(f.ref.PID)
		poll := func(want int) {
			t.Helper()
			if n, err := f.svc.Podcasts.syncShow(f.ctx, f.ref.PID, syncOwn); err != nil || n != want {
				t.Fatalf("polled = %d new, %v; want %d", n, err, want)
			}
		}
		told := len(arrivalRows(t, f.ctx, f.svc, f.uc))
		src.change(func(c *channelSource) { c.older = []string{"old a", "old b"} })
		poll(0)
		if n := len(arrivalRows(t, f.ctx, f.svc, f.uc)) - told; n != 0 {
			t.Errorf("the backlog alone was told of %d times", n)
		}

		src.change(func(c *channelSource) {
			c.older, c.refused = []string{"old c", "old d"}, refused
			c.uploads = slices.Insert(c.uploads, 0, "four")
		})
		poll(1)
		rows := arrivalRows(t, f.ctx, f.svc, f.uc)
		if len(rows) != told+1 || rows[0].Body != "four" {
			t.Errorf("beside the backlog the new upload was told of as %+v, want it alone", rows)
		}
		for title, want := range map[string]bool{"four": true, "old a": false, "old b": false, "old c": false, "old d": false} {
			if got := queued(t, f.ctx, f.svc, show, title); got != want {
				t.Errorf("%s queued to download = %v, want %v", title, got, want)
			}
		}
	}
}

// A source that asks is told what the catalog holds of a show, by its
// identity.
func TestASourceIsToldWhatTheCatalogHolds(t *testing.T) {
	t.Parallel()
	f, src := openChannel(t)
	for identity, want := range map[string][]string{"youtube:UUchannel": {"one", "three", "two"}, "youtube:UUother": nil} {
		held, err := src.held(f.ctx, identity)
		if err != nil {
			t.Fatal(err)
		}
		if (held == nil) != (want == nil) {
			t.Fatalf("of %s the catalog answers %+v", identity, held)
		}
		if held == nil {
			continue
		}
		if got := slices.Sorted(maps.Keys(held.Episodes)); !slices.Equal(got, want) || held.LastModified != "read to here" {
			t.Errorf("of %s the catalog holds %v, read %q; want %v", identity, got, held.LastModified, want)
		}
		three := syncsource.HeldEpisode{
			Title: "three", Description: "About three", ImageURL: src.pictures + "/three.png", Duration: 90 * time.Second,
			Published: time.Unix(0, time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC).UnixNano()),
		}
		if got := held.Episodes["three"]; got != three {
			t.Errorf("of an episode it holds %+v, want %+v", got, three)
		}
	}
}

// An episode arrived as its show does.
func TestAChannelsEpisodeSaysYouTube(t *testing.T) {
	t.Parallel()
	f, _ := openChannel(t)
	eps, err := f.svc.lib.Podcasts().Episodes(f.ctx, f.ref.PID, 1)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.Editor.ItemMetadataFor(f.ctx, f.uc, apiPID(PrefixEpisode, eps[0].PID))
	if err != nil || got.SourceType != "youtube" {
		t.Errorf("sourceType = %q, %v; want youtube", got.SourceType, err)
	}
}

// A channel's picture is its newest upload's, fetched without listing the
// channel again.
func TestAChannelsPictureIsFetchedAlone(t *testing.T) {
	t.Parallel()
	f, src := openChannel(t)
	newest := heldPicture{raw: channelPicture(t, "three.png"), attr: model.Attribution{Source: model.SourceFeed, SourceURL: src.pictures + "/three.png"}}
	mine := coverPNG(t, 240)
	f.set(t, mine)
	if got, err := f.refresh(true); err != nil || got != "found" {
		t.Fatalf("replacing = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, newest)
	f.checkUploads(t, "after the picture")

	// A poll whose lookups were all refused names no picture; the newest
	// upload that has one still does.
	src.change(func(c *channelSource) { c.uploads, c.refused = slices.Insert(c.uploads, 0, "four"), true })
	if _, err := f.svc.lib.Podcasts().Sync(f.ctx, f.ref.PID); err != nil {
		t.Fatal(err)
	}
	f.set(t, mine)
	if got, err := f.refresh(true); err != nil || got != "found" {
		t.Fatalf("after a refused poll = %q, %v; want found", got, err)
	}
	checkFront(t, f.svc, f.ref, newest)

	f.set(t, mine)
	src.change(func(c *channelSource) { c.down = true })
	if got, err := f.refresh(true); err != nil || got != "unanswered" {
		t.Fatalf("with the picture host down = %q, %v; want unanswered", got, err)
	}
	checkFront(t, f.svc, f.ref, byHand(mine))
}

// A channel none of whose uploads could be looked up yet has a picture to
// come, not none.
func TestAChannelNotLookedUpYetIsUnanswered(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := &channelSource{uploads: []string{"one"}, refused: true}
	ctx, svc, uc, _ := openServiceAt(t, dir, func(cfg *Config) {
		cfg.PodcastDir, cfg.PodcastRootName = filepath.Join(dir, "podcasts"), "podcasts"
		cfg.SourceProviders = []source.Provider{src}
	})
	show := apiPID(PrefixPodcast, model.PID(followShow(t, ctx, svc, uc, SubscribeRequest{URL: channelURL, SourceType: "youtube"})))
	if got, err := svc.Editor.RefreshEntityArtwork(ctx, uc, "podcast", show, false); err != nil || got != "unanswered" {
		t.Errorf("filling = %q, %v; want unanswered", got, err)
	}
}

// pageOf reads a show's page as the app does, a few rows at a time.
func (f showArtFixture) pageOf(t *testing.T, limit int) []EpisodeSummary {
	t.Helper()
	var all []EpisodeSummary
	for cursor := ""; ; {
		eps, next, err := f.svc.Podcasts.Episodes(f.ctx, f.uc, f.show, cursor, limit)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, eps...)
		if next == "" || len(all) > 100 {
			return all
		}
		cursor = next
	}
}

// A show's page is newest first, the videos listed without a date with it:
// below the dated ones of a list newest first, above them in one oldest
// first, and in either as the list has them. They show no date, where the
// server's own first sight of them would say today.
func TestAShowsPageKeepsUndatedVideosInTheirPlace(t *testing.T) {
	t.Parallel()
	const list = "youtube:PLlist"
	for _, c := range []struct {
		name  string
		first []string // as followed, the first two looked up
		dates []int    // of those two, in January
		older []string // brought by a later poll
		added string   // new, looked up, by the same poll
		want  []string
	}{
		{"newest first", []string{"six", "five", "four", "three"}, []int{20, 19}, []string{"two", "one"}, "seven",
			[]string{"seven", "six", "five", "four", "three", "two", "one"}},
		{"oldest first", []string{"one", "two", "three", "four"}, []int{1, 2}, []string{"five", "six"}, "seven",
			[]string{"seven", "six", "five", "four", "three", "two", "one"}},
	} {
		for _, limit := range []int{50, 2, 1} {
			f, src := openListed(t, list, c.first, c.dates)
			src.change(func(l *listedSource) { l.added, l.older = c.added, c.older })
			if _, err := f.svc.Podcasts.syncShow(f.ctx, f.ref.PID, syncOwn); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, ep := range f.pageOf(t, limit) {
				got = append(got, ep.Title)
				if dated := slices.Contains(c.first[:2], ep.Title) || ep.Title == c.added; dated != (ep.PublishedNS != 0) {
					t.Errorf("%s: %s is dated %v, want %v", c.name, ep.Title, ep.PublishedNS != 0, dated)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("%s, %d a page: %v, want %v", c.name, limit, got, c.want)
			}
		}
	}
}

// A channel's videos listed without a date are no newer than the dated one
// over them, which its listing says. A playlist's can be from any time.
func TestAChannelsUndatedVideosSayWhatTheyAreNoNewerThan(t *testing.T) {
	t.Parallel()
	const day = "Jan 2"
	first := []string{"six", "five", "four", "three"}
	for _, c := range []struct {
		name     string
		identity string
		dates    []int // of the first ones, in January
		want     map[string]string
	}{
		{"a channel", "youtube:UUlist", []int{20, 19}, map[string]string{"four": "Jan 19", "three": "Jan 19", "two": "Jan 19", "one": "Jan 19"}},
		{"a channel followed with no date", "youtube:UUlist", nil, map[string]string{"two": "Jan 30", "one": "Jan 30"}},
		{"a playlist", "youtube:PLlist", []int{20, 19}, nil},
	} {
		f, src := openListed(t, c.identity, first, c.dates)
		// Its new video, and in a later poll the rest of the list.
		src.change(func(l *listedSource) { l.added = "seven" })
		for range 2 {
			if _, err := f.svc.Podcasts.syncShow(f.ctx, f.ref.PID, syncOwn); err != nil {
				t.Fatal(err)
			}
			src.change(func(l *listedSource) { l.added, l.older = "", []string{"two", "one"} })
		}
		got := map[string]string{}
		for _, ep := range f.pageOf(t, 3) {
			if ep.PublishedBeforeNS != 0 {
				got[ep.Title] = time.Unix(0, ep.PublishedBeforeNS).UTC().Format(day)
			}
		}
		if !maps.Equal(got, c.want) {
			t.Errorf("%s says %v, want %v", c.name, got, c.want)
		}
	}
}

// listedSource is a YouTube list of which the first two entries are looked
// up. Its next poll brings one new video, looked up, and older ones, bare.
type listedSource struct {
	identity string

	mu    sync.Mutex
	first []string
	dates []int
	added string
	older []string
}

func (l *listedSource) change(with func(*listedSource)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	with(l)
}

func (l *listedSource) SourceType() model.SourceType { return model.SourceYouTube }

func (l *listedSource) Resolve(context.Context, source.Request) (*source.Resolved, error) {
	return &source.Resolved{IdentityKey: l.identity, SourceID: "list", SourceType: model.SourceYouTube, Title: "List"}, nil
}

func (l *listedSource) Enumerate(ctx context.Context, req source.Request) (*source.Enumeration, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := func(id string, day int) model.FeedEpisode {
		ep := model.FeedEpisode{GUID: id, Title: id, EnclosureURL: "https://www.youtube.com/watch?v=" + id, EnclosureType: "audio/mp4"}
		if day != 0 {
			ep.PubDateNS = time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC).UnixNano()
		}
		return ep
	}
	feed := &model.Feed{Title: "List"}
	if req.ETag == "" {
		for i, id := range l.first {
			day := 0
			if i < len(l.dates) {
				day = l.dates[i]
			}
			feed.Episodes = append(feed.Episodes, entry(id, day))
		}
		return &source.Enumeration{Feed: feed, ETag: "one", IdentityKey: l.identity}, nil
	}
	if l.added != "" {
		feed.Episodes = append(feed.Episodes, entry(l.added, 30))
	}
	for _, id := range l.older {
		feed.Episodes = append(feed.Episodes, entry(id, 0))
		syncsource.TellBacklog(ctx, id)
	}
	return &source.Enumeration{Feed: feed, ETag: "two", IdentityKey: l.identity}, nil
}

func (l *listedSource) Fetch(context.Context, source.FetchRequest, io.Writer) (*source.FetchResult, error) {
	return nil, errors.New("no media")
}

func openListed(t *testing.T, identity string, first []string, dates []int) (showArtFixture, *listedSource) {
	t.Helper()
	dir := t.TempDir()
	src := &listedSource{identity: identity, first: first, dates: dates}
	ctx, svc, uc, _ := openServiceAt(t, dir, func(cfg *Config) {
		cfg.PodcastDir, cfg.PodcastRootName = filepath.Join(dir, "podcasts"), "podcasts"
		cfg.SourceProviders = []source.Provider{src}
	})
	show := apiPID(PrefixPodcast, model.PID(followShow(t, ctx, svc, uc, SubscribeRequest{URL: "https://www.youtube.com/playlist?list=PLlist", SourceType: "youtube"})))
	return showArtFixture{ctx: ctx, svc: svc, uc: uc, show: show, ref: apiRef(t, show)}, src
}
