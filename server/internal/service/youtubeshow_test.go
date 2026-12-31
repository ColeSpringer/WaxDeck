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
	if got, err := svc.Editor.RefreshEntityArtwork(ctx, uc, "podcast", show, false, false); err != nil || got.Outcome != "unanswered" {
		t.Errorf("filling = %q, %v; want unanswered", got, err)
	}
}

// pageOf reads a show's page as the app does, a few rows at a time.
func (f showArtFixture) pageOf(t *testing.T, limit int) []EpisodeSummary {
	t.Helper()
	var all []EpisodeSummary
	for cursor := ""; ; {
		eps, next, err := f.svc.Podcasts.Episodes(f.ctx, f.uc, f.show, EpisodesNewest, cursor, limit)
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

// A show's page is newest first by what is known of each video's date, and
// says how closely that is. One with no date at all comes last, in its list's
// order, and shows none, where the server's first sight of it would say today.
func TestAShowsPageSaysHowCloselyItsVideosAreDated(t *testing.T) {
	t.Parallel()
	at := func(year int, month time.Month, day int, p syncsource.DatePrecision) time.Time {
		return syncsource.Approximate(time.Date(year, month, day, 6, 0, 0, 0, time.UTC), p)
	}
	listed := []listedVideo{
		{"today's", at(2026, time.January, 20, syncsource.DateExact), ""},
		{"a day's", at(2026, time.January, 19, syncsource.DateToDay), "day"},
		{"undated, first", time.Time{}, ""},
		{"a week's", at(2026, time.January, 2, syncsource.DateToWeek), "week"},
		{"undated, second", time.Time{}, ""},
		{"a month's", at(2025, time.October, 9, syncsource.DateToMonth), "month"},
		{"a year's", at(2024, time.March, 3, syncsource.DateToYear), "year"},
	}
	want := []string{"today's", "a day's", "a week's", "a month's", "a year's", "undated, first", "undated, second"}
	f := openListed(t, listed)
	for _, limit := range []int{50, 2, 1} {
		var got []string
		for _, ep := range f.pageOf(t, limit) {
			got = append(got, ep.Title)
			v := listed[slices.IndexFunc(listed, func(v listedVideo) bool { return v.title == ep.Title })]
			published := time.Time{}
			if ep.PublishedNS != 0 {
				published = time.Unix(0, ep.PublishedNS)
			}
			if !published.Equal(v.at) || ep.PublishedPrecision != v.says {
				t.Errorf("%s is dated %v to within %q, want %v and %q", ep.Title, published, ep.PublishedPrecision, v.at, v.says)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%d a page: %v, want %v", limit, got, want)
		}
	}

	// The show's own latest says it too, on its page and among the shows
	// followed: here a playlist of old videos.
	old := openListed(t, []listedVideo{{"a year's", at(2024, time.March, 3, syncsource.DateToYear), "year"}, {"undated", time.Time{}, ""}})
	detail, err := old.svc.Podcasts.DetailFor(old.ctx, old.uc, old.show)
	if err != nil {
		t.Fatal(err)
	}
	subs, _, err := old.svc.Podcasts.Subscriptions(old.ctx, old.uc, "", 50, true)
	if err != nil {
		t.Fatal(err)
	}
	for name, show := range map[string]PodcastShow{"its page": detail.Show, "the list": subs[0].Show} {
		if show.LastPublishedNS == 0 || show.LastPublishedPrecision != "year" {
			t.Errorf("%s: latest %v to within %q, want one to within a year", name, time.Unix(0, show.LastPublishedNS), show.LastPublishedPrecision)
		}
	}
}

// listedVideo is a video as a provider dates it, and what its row says of how
// closely.
type listedVideo struct {
	title string
	at    time.Time
	says  string
}

// listedSource is a YouTube list of videos.
type listedSource []listedVideo

func (l listedSource) SourceType() model.SourceType { return model.SourceYouTube }

func (l listedSource) Resolve(context.Context, source.Request) (*source.Resolved, error) {
	return &source.Resolved{IdentityKey: "youtube:PLlist", SourceID: "PLlist", SourceType: model.SourceYouTube, Title: "List"}, nil
}

func (l listedSource) Enumerate(context.Context, source.Request) (*source.Enumeration, error) {
	feed := &model.Feed{Title: "List"}
	for _, v := range l {
		ep := model.FeedEpisode{GUID: v.title, Title: v.title, EnclosureURL: "https://www.youtube.com/watch?v=" + v.title, EnclosureType: "audio/mp4"}
		if !v.at.IsZero() {
			ep.PubDateNS = v.at.UnixNano()
		}
		feed.Episodes = append(feed.Episodes, ep)
	}
	return &source.Enumeration{Feed: feed, ETag: "one", IdentityKey: "youtube:PLlist"}, nil
}

func (listedSource) Fetch(context.Context, source.FetchRequest, io.Writer) (*source.FetchResult, error) {
	return nil, errors.New("no media")
}

// openListed is a show of videos, followed.
func openListed(t *testing.T, videos []listedVideo) showArtFixture {
	t.Helper()
	dir := t.TempDir()
	ctx, svc, uc, _ := openServiceAt(t, dir, func(cfg *Config) {
		cfg.PodcastDir, cfg.PodcastRootName = filepath.Join(dir, "podcasts"), "podcasts"
		cfg.SourceProviders = []source.Provider{listedSource(videos)}
	})
	show := apiPID(PrefixPodcast, model.PID(followShow(t, ctx, svc, uc, SubscribeRequest{URL: "https://www.youtube.com/playlist?list=PLlist", SourceType: "youtube"})))
	return showArtFixture{ctx: ctx, svc: svc, uc: uc, show: show, ref: apiRef(t, show)}
}
