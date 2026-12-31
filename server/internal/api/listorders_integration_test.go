package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
)

// The orders the app's lists ask for, over the wire: an album says who and
// when, and an order a dimension has not got is refused.
func TestAlbumsByReleaseOverHTTP(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	page := facetPage(t, h, "?dimension=album&sort=released&facet=kind&facetKey=track")
	if len(page.Buckets) == 0 {
		t.Fatal("no albums")
	}
	for _, b := range page.Buckets {
		if b.EntityPid == nil {
			continue
		}
		album := decode[AlbumDetail](t, get(t, h.ts, "/api/v1/albums/"+*b.EntityPid, h.token))
		if deref(b.Artist) != deref(album.Artist) || derefIntOr(b.Year) != derefIntOr(album.Year) {
			t.Errorf("%s is by %q of %d on the index, %q of %d on its page", b.Label, deref(b.Artist), derefIntOr(b.Year), deref(album.Artist), derefIntOr(album.Year))
		}
	}
	for _, b := range facetPage(t, h, "?dimension=artist").Buckets {
		if b.Artist != nil || b.Year != nil {
			t.Errorf("artist %q says an album's artist or year", b.Label)
		}
	}
	wantStatus(t, get(t, h.ts, "/api/v1/library/facets?dimension=genre&sort=added", h.token), 400, "genres by arrival")
	wantStatus(t, get(t, h.ts, "/api/v1/library/browse?list=by-author&mediaType=music", h.token), 400, "music by author")
	wantStatus(t, get(t, h.ts, "/api/v1/library/browse?list=by-author&mediaType=audiobook", h.token), 200, "books by author")
}

// A list's order is kept on the account, and one the table does not hold
// costs the write nothing.
func TestListOrdersOverHTTP(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	resp := h.putJSON(t, "/api/v1/users/me/prefs", map[string]any{
		"theme": "dark", "listOrders": map[string]string{"albums": "released", "artists": "sideways"},
	})
	for what, p := range map[string]Prefs{
		"the write": decodeStatus[Prefs](t, resp, 200, "prefs"),
		"a read":    decode[Prefs](t, get(t, h.ts, "/api/v1/users/me/prefs", h.token)),
	} {
		if p.ListOrders == nil || len(*p.ListOrders) != 1 || (*p.ListOrders)["albums"] != "released" || p.Theme == nil {
			t.Errorf("%s answered %+v", what, p)
		}
	}
}

func TestEpisodeOrderOverHTTP(t *testing.T) {
	t.Parallel()
	h := newPodcastHarness(t)
	feed := newFeedServer(t, 3)
	sub := decodeStatus[Subscription](t, h.postJSON(t, "/api/v1/podcasts", map[string]any{"url": feed.feedURL()}), 201, "subscribe")
	path := "/api/v1/podcasts/" + sub.Show.Pid
	titles := func(query string) []string {
		t.Helper()
		var out []string
		for _, ep := range decodeStatus[EpisodePage](t, get(t, h.ts, path+"/episodes"+query, h.token), 200, "episodes").Items {
			out = append(out, ep.Title)
		}
		return out
	}
	newest, oldest := titles(""), titles("?sort=oldest")
	slices.Reverse(oldest)
	if len(newest) < 2 || !slices.Equal(newest, oldest) {
		t.Errorf("oldest first is %v turned round, newest first %v", oldest, newest)
	}
	wantStatus(t, get(t, h.ts, path+"/episodes?sort=sideways", h.token), http.StatusBadRequest, "an unknown order")

	saved := decodeStatus[Subscription](t, h.putJSON(t, path+"/settings", map[string]any{"episodeOrder": "oldest"}), 200, "settings")
	if saved.Settings.EpisodeOrder == nil || *saved.Settings.EpisodeOrder != EpisodeOrderOldest {
		t.Errorf("the settings answered %+v", saved.Settings)
	}
	wantStatus(t, h.putJSON(t, path+"/settings", map[string]any{"episodeOrder": "sideways"}), http.StatusBadRequest, "an unknown order kept")
}

// A show's page says how many of its episodes the server holds, which is what
// unfollowing it asks about.
func TestAShowSaysHowManyEpisodesItHolds(t *testing.T) {
	t.Parallel()
	h := newPodcastHarness(t)
	feed := newFeedServer(t, 3)
	sub := decodeStatus[Subscription](t, h.postJSON(t, "/api/v1/podcasts", map[string]any{"url": feed.feedURL()}), 201, "subscribe")
	path := "/api/v1/podcasts/" + sub.Show.Pid
	held := func() int {
		t.Helper()
		return derefIntOr(decode[PodcastDetail](t, get(t, h.ts, path, h.token)).Show.DownloadedCount)
	}
	if n := held(); n != 0 {
		t.Fatalf("a show with nothing fetched holds %d", n)
	}
	ep := decode[EpisodePage](t, get(t, h.ts, path+"/episodes?sort=oldest", h.token)).Items[0]
	wantStatus(t, h.postJSON(t, "/api/v1/episodes/"+ep.Pid+"/fetch", nil), http.StatusAccepted, "fetch")
	drainFetches(t, h)
	if n := held(); n != 1 {
		t.Errorf("a show with one episode fetched holds %d", n)
	}
	// A page showing the show takes the answer to its own write for it.
	followed := decode[Subscription](t, h.postJSON(t, "/api/v1/podcasts", map[string]any{"url": feed.feedURL()}))
	saved := decode[Subscription](t, h.putJSON(t, path+"/settings", map[string]any{"episodeOrder": "oldest"}))
	for what, show := range map[string]PodcastShow{"following it": followed.Show, "saving its settings": saved.Show} {
		if held, all := derefIntOr(show.DownloadedCount), derefIntOr(show.EpisodeCount); held != 1 || all != 3 {
			t.Errorf("%s answers %d held of %d, want 1 of 3", what, held, all)
		}
	}
}

// The follows go by title as other lists go by name, an accented one under
// its letter, on every page of them.
func TestFollowsFileUnderTheirLetter(t *testing.T) {
	t.Parallel()
	h := newPodcastHarness(t)
	feeds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		title := r.URL.Query().Get("title")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>%s</title>`+
			`<item><title>One</title><guid isPermaLink="false">%s</guid></item></channel></rss>`, title, title)
	}))
	t.Cleanup(feeds.Close)
	want := []string{"alba", "Nadie sabe nada", "Órbita Laika", "Øverst", "Zeta"}
	for _, title := range []string{"Zeta", "Øverst", "Órbita Laika", "Nadie sabe nada", "alba"} {
		resp := h.postJSON(t, "/api/v1/podcasts", map[string]any{"url": feeds.URL + "/?title=" + url.QueryEscape(title)})
		wantStatus(t, resp, http.StatusCreated, "following "+title)
	}
	for _, limit := range []int{2, 50} {
		var got []string
		for cursor := ""; ; {
			page := decode[SubscriptionPage](t, get(t, h.ts, fmt.Sprintf("/api/v1/podcasts?limit=%d&cursor=%s", limit, cursor), h.token))
			for _, sub := range page.Items {
				got = append(got, sub.Show.Title)
			}
			if page.NextCursor == nil || len(got) > len(want) {
				break
			}
			cursor = url.QueryEscape(*page.NextCursor)
		}
		if !slices.Equal(got, want) {
			t.Errorf("follows, %d a page: %q, want %q", limit, got, want)
		}
	}
}
