package api

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// quietArtistArt serves artist pictures and has none, or fails.
type quietArtistArt struct{ failing atomic.Bool }

func (q *quietArtistArt) Name() string                    { return "quietface" }
func (q *quietArtistArt) Capabilities() enrich.Capability { return enrich.CapArtistArt }
func (q *quietArtistArt) Enrich(context.Context, enrich.Request) (*enrich.Candidate, error) {
	if q.failing.Load() {
		return nil, errors.New("the source is down")
	}
	return nil, nil
}

// refusedAs checks a refusal's status and code, answering its body.
func refusedAs(t *testing.T, resp *http.Response, status int, code, what string) Error {
	t.Helper()
	out := decodeStatus[Error](t, resp, status, what)
	if string(out.Code) != code {
		t.Errorf("%s: code = %q, want %q", what, out.Code, code)
	}
	return out
}

// Fetching an artist's picture is an administrator's, answers what the
// sources said, and refuses the shapes the contract names.
func TestRefreshArtistArtworkOnTheWire(t *testing.T) {
	t.Parallel()
	source := &quietArtistArt{}
	h := newPodcastHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{source}
		c.EnrichmentContact = ""
	})
	artist := demoArtistPID(t, h)
	base := "/api/v1/entities/artist/" + artist + "/artwork"
	refresh := func(token string, body any) *http.Response {
		t.Helper()
		return reqAs(t, h, "POST", base+"/refresh", token, body)
	}
	refusedAs(t, refresh(podcastAccount(t, h, "art-member", false), nil), 403, "forbidden", "a member")
	refusedAs(t, refresh(podcastAccount(t, h, "art-manager", true), nil), 403, "forbidden", "a podcast manager")

	// No body is a fill.
	if got := decodeStatus[ArtworkRefresh](t, refresh(h.token, nil), 200, "fill"); got.Outcome != "none" {
		t.Errorf("fill = %q, want none", got.Outcome)
	}
	source.failing.Store(true)
	if got := decodeStatus[ArtworkRefresh](t, refresh(h.token, map[string]any{"replace": true}), 200, "replace"); got.Outcome != "unanswered" {
		t.Errorf("replace with the source down = %q, want unanswered", got.Outcome)
	}
	wantStatus(t, reqAs(t, h, "PUT", base+"/lock", h.token, map[string]any{"locked": true}), 200, "keep it empty")
	refusedAs(t, refresh(h.token, nil), 409, "field-locked", "filling a slot kept empty")
	wantStatus(t, metadataPutBytes(t, h.ts, base, h.token, tinyPNG(t)), 200, "set one by hand")
	if got := decodeStatus[ArtworkRefresh](t, refresh(h.token, nil), 200, "fill a full slot"); got.Outcome != "found" {
		t.Errorf("fill of a full slot = %q, want found", got.Outcome)
	}

	group := "rg-01JZX5N8QW3F4V9T2B7KD3M9R6"
	refusedAs(t, reqAs(t, h, "POST", "/api/v1/entities/release-group/"+group+"/artwork/refresh", h.token, nil), 400, "invalid-request", "a release group")
}

// albumCover serves the cover it holds for every release, or none.
type albumCover struct {
	held atomic.Pointer[model.ArtImage]
}

func (*albumCover) Name() string                    { return "deezer" }
func (*albumCover) Capabilities() enrich.Capability { return enrich.CapCover }
func (a *albumCover) Enrich(context.Context, enrich.Request) (*enrich.Candidate, error) {
	return &enrich.Candidate{Cover: a.held.Load()}, nil
}

// Fetching an album's cover is an administrator's, and the answer names who
// gave the picture or did not answer, by id and by name.
func TestRefreshAlbumArtworkOnTheWire(t *testing.T) {
	t.Parallel()
	source := &albumCover{}
	h := newPodcastHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{source}
		c.ReleaseCovers = &countingCovers{}
		demoTrack(t, c.Roots[0].Path, "Demo One", "1", 1400*time.Millisecond)
	})
	refresh := func(token, album string) *http.Response {
		t.Helper()
		return reqAs(t, h, "POST", "/api/v1/entities/album/"+album+"/artwork/refresh", token, map[string]any{"replace": true, "writeBack": true})
	}
	album := demoAlbum(t, h, "Demo One")
	refusedAs(t, refresh(podcastAccount(t, h, "cover-manager", true), album), 403, "forbidden", "a podcast manager")
	said := func(what, outcome, provider, name string) {
		t.Helper()
		got := decodeStatus[ArtworkRefresh](t, refresh(h.token, album), 200, what)
		if got.Outcome != outcome || deref(got.Provider) != provider || deref(got.ProviderName) != name {
			t.Errorf("%s = %q by %q (%q), want %q by %q (%q)", what, got.Outcome, deref(got.Provider), deref(got.ProviderName), outcome, provider, name)
		}
	}
	said("with the archive down", "unanswered", "coverartarchive", "Cover Art Archive")
	source.held.Store(&model.ArtImage{Data: tinyPNG(t), Format: "png"})
	said("with a provider's cover", "found", "deezer", "Deezer")
	refusedAs(t, refresh(h.token, "al-01JZX5N8QW3F4V9T2B7KD3M9R6"), 404, "not-found", "an album that is not there")
}

// With no source of artist pictures on, the ask is a 501 and the picture
// there stays.
func TestRefreshArtistArtworkWithoutASource(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = nil
		c.EnrichmentContact = ""
	})
	artist := demoArtistPID(t, h)
	base := "/api/v1/entities/artist/" + artist + "/artwork"
	wantStatus(t, metadataPutBytes(t, h.ts, base, h.token, tinyPNG(t)), 200, "set one by hand")
	refusedAs(t, reqAs(t, h, "POST", base+"/refresh", h.token, map[string]any{"replace": true}), 501, "source-unavailable", "no source")
	wantStatus(t, get(t, h.ts, "/api/v1/items/"+artist+"/art", h.token), 200, "the picture that was there")
}

// A show's picture is fetched by whoever may manage podcasts.
func TestRefreshShowArtworkOnTheWire(t *testing.T) {
	t.Parallel()
	h := newPodcastHarness(t)
	fs := newCoverFeedServer(t)
	show := decodeStatus[Subscription](t, h.postJSON(t, "/api/v1/podcasts", map[string]any{"url": fs.feedURL()}), 201, "subscribe").Show
	base := "/api/v1/entities/podcast/" + show.Pid + "/artwork"
	bystander, manager := podcastAccount(t, h, "show-member", false), podcastAccount(t, h, "show-manager", true)
	episode := decode[EpisodePage](t, get(t, h.ts, "/api/v1/podcasts/"+show.Pid+"/episodes", h.token)).Items[0]
	if got := h.itemMeta(t, episode.Pid).SourceType; got == nil || *got != "rss" {
		t.Errorf("an episode's sourceType = %v, want its show's, rss", got)
	}
	refusedAs(t, reqAs(t, h, "POST", base+"/refresh", bystander, nil), 403, "forbidden", "a member")

	// Shaded, since the same bytes would keep the credit they came with.
	wantStatus(t, metadataPutBytes(t, h.ts, base, manager, coverBytes(t, 90)), 200, "set one by hand")
	source := func() string {
		t.Helper()
		detail := decode[PodcastDetail](t, get(t, h.ts, "/api/v1/podcasts/"+show.Pid, h.token)).Show
		if detail.ArtSource == nil {
			return ""
		}
		return string(detail.ArtSource.Source)
	}
	replace := func(want string) {
		t.Helper()
		got := decodeStatus[ArtworkRefresh](t, reqAs(t, h, "POST", base+"/refresh", manager, map[string]any{"replace": true}), 200, "replace")
		if got.Outcome != want {
			t.Errorf("replace = %q, want %q", got.Outcome, want)
		}
	}
	fs.noImage.Store(true)
	replace("unanswered")
	if got := source(); got != "user" {
		t.Errorf("with the image not loading the cover is from %q, want the hand-set one", got)
	}
	fs.noImage.Store(false)
	replace("found")
	if got := source(); got != "feed" {
		t.Errorf("after the fetch the cover is from %q, want the feed", got)
	}
}

// Removing a picture can pin the slot it empties. A playlist's cover has
// no pin.
func TestClearEntityArtworkPins(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	artist := demoArtistPID(t, h)
	base := "/api/v1/entities/artist/" + artist + "/artwork"
	set := func() {
		t.Helper()
		wantStatus(t, metadataPutBytes(t, h.ts, base, h.token, tinyPNG(t)), 200, "set one by hand")
		wantStatus(t, reqAs(t, h, "PUT", base+"/lock", h.token, map[string]any{"locked": false}), 200, "unpin it")
	}
	set()
	wantStatus(t, reqAs(t, h, "DELETE", base, h.token, nil), 204, "remove it")
	if entityPinned(t, h, base+"/lock") {
		t.Error("a plain removal pinned the slot")
	}
	set()
	wantStatus(t, reqAs(t, h, "DELETE", base+"?lock=true", h.token, nil), 204, "remove it for good")
	if !entityPinned(t, h, base+"/lock") {
		t.Error("a removal that asked for the pin did not set it")
	}
	list := decodeStatus[Playlist](t, h.postJSON(t, "/api/v1/playlists", map[string]any{"name": "Pinless", "kind": "static"}), 201, "make a playlist")
	refusedAs(t, reqAs(t, h, "DELETE", "/api/v1/entities/playlist/"+list.Pid+"/artwork?lock=true", h.token, nil), 400, "invalid-request", "a playlist's cover")
}
