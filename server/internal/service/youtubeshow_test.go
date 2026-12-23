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
	pictures string
	down     bool // the picture host is
	held     syncsource.HeldEpisodes
}

func (c *channelSource) AskCatalog(held syncsource.HeldEpisodes) { c.held = held }

func (c *channelSource) SourceType() model.SourceType { return model.SourceYouTube }

func (c *channelSource) Resolve(context.Context, source.Request) (*source.Resolved, error) {
	return &source.Resolved{IdentityKey: "youtube:UUchannel", SourceID: "UUchannel", SourceType: model.SourceYouTube, Title: "Channel"}, nil
}

func (c *channelSource) Enumerate(_ context.Context, req source.Request) (*source.Enumeration, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	feed := &model.Feed{Title: "Channel"}
	for i, id := range c.uploads {
		if id == req.ETag {
			break
		}
		ep := model.FeedEpisode{GUID: id, Title: id, EnclosureURL: "https://www.youtube.com/watch?v=" + id, EnclosureType: "audio/mp4"}
		if !c.refused && i == 0 {
			ep.Description, ep.ImageURL = "About "+id, c.pictures+"/"+id+".png"
			ep.PubDateNS = time.Date(2026, 1, len(c.uploads)-i, 0, 0, 0, 0, time.UTC).UnixNano()
			if feed.ImageURL == "" {
				feed.ImageURL = ep.ImageURL
			}
		}
		feed.Episodes = append(feed.Episodes, ep)
	}
	if req.ETag != "" && len(feed.Episodes) == 0 {
		return &source.Enumeration{NotModified: true, ETag: req.ETag, IdentityKey: "youtube:UUchannel"}, nil
	}
	return &source.Enumeration{Feed: feed, ETag: c.uploads[0], IdentityKey: "youtube:UUchannel"}, nil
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

// A source that asks is told what the catalog holds of a show, by its
// identity.
func TestASourceIsToldWhatTheCatalogHolds(t *testing.T) {
	t.Parallel()
	f, src := openChannel(t)
	for identity, want := range map[string][]string{"youtube:UUchannel": {"one", "three", "two"}, "youtube:UUother": nil} {
		held, err := src.held(f.ctx, identity)
		if got := slices.Sorted(maps.Keys(held)); err != nil || !slices.Equal(got, want) {
			t.Errorf("of %s the catalog holds %v, %v; want %v", identity, got, err, want)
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
