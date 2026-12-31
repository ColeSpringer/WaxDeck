package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// playlistShow is a followed show of two episodes whose host answers a
// playlist for both: "Declared" says so in its feed, "Disguised" is
// declared as mp3.
type playlistShow struct {
	ctx      context.Context
	svc      *Library
	admin    *UserCtx
	show     string
	episodes map[string]string // api pid by title
}

func newPlaylistShow(t *testing.T) playlistShow {
	t.Helper()
	dir := t.TempDir()
	ctx, svc, admin, _ := openServiceAt(t, dir, func(cfg *Config) {
		cfg.PodcastDir = filepath.Join(dir, "podcasts")
		cfg.PodcastRootName = "podcasts"
		cfg.AllowPrivateFeedHosts = true
	})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".xml") {
			w.Header().Set("Content-Type", "application/rss+xml")
			fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>Playlist Show</title>`+
				`<item><title>Declared</title><guid>pl-1</guid><pubDate>%s</pubDate>`+
				`<enclosure url="http://%s/list.m3u" type="audio/x-mpegurl" length="1"/></item>`+
				`<item><title>Disguised</title><guid>pl-2</guid><pubDate>%s</pubDate>`+
				`<enclosure url="http://%s/ep.mp3" type="audio/mpeg" length="1"/></item>`+
				`</channel></rss>`,
				time.Date(2026, 6, 2, 8, 0, 0, 0, time.UTC).Format(time.RFC1123Z), r.Host,
				time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC).Format(time.RFC1123Z), r.Host)
			return
		}
		w.Header().Set("Content-Type", "audio/x-mpegurl")
		fmt.Fprint(w, "#EXTM3U\nhttp://stream.example/live.mp3\n")
	}))
	t.Cleanup(ts.Close)
	s := playlistShow{ctx: ctx, svc: svc, admin: admin, episodes: map[string]string{}}
	sub, _, err := svc.Podcasts.Subscribe(ctx, admin, SubscribeRequest{URL: ts.URL + "/feed.xml"})
	if err != nil {
		t.Fatal(err)
	}
	s.show = sub.Show.PID
	eps, _, err := svc.Podcasts.Episodes(ctx, admin, s.show, EpisodesNewest, "", 10)
	if err != nil || len(eps) != 2 {
		t.Fatalf("episodes = %+v (%v), want two", eps, err)
	}
	for _, ep := range eps {
		s.episodes[ep.Title] = ep.PID
	}
	return s
}

// queued reports whether a fetch of the episode is queued.
func (s playlistShow) queued(t *testing.T, title string) bool {
	t.Helper()
	_, bare, _ := parseAPIPID(s.episodes[title])
	rows, err := s.svc.db.FetchQueueRows(s.ctx, []string{string(bare)})
	if err != nil {
		t.Fatal(err)
	}
	_, ok := rows[string(bare)]
	return ok
}

// An episode whose feed calls its enclosure a playlist has no audio to
// fetch: asking for it queues nothing, as the relay plays nothing.
func TestAPlaylistTheFeedDeclaresIsNeverQueued(t *testing.T) {
	s := newPlaylistShow(t)
	if err := s.svc.Podcasts.QueueEpisodeFetch(s.ctx, s.admin, s.episodes["Declared"]); KindOf(err) != KindNotFound {
		t.Errorf("queuing a declared playlist = %v, want not-found", err)
	}
	if s.queued(t, "Declared") {
		t.Error("a declared playlist sits in the fetch queue")
	}
}

// One whose feed calls it audio but whose host answers a playlist is
// refused by the download: the fetch reads failed with the not-audio
// sentence at once, rather than retrying, and nothing is stored.
func TestAPlaylistTheHostAnswersFailsTheFetchAtOnce(t *testing.T) {
	s := newPlaylistShow(t)
	if err := s.svc.Podcasts.QueueEpisodeFetch(s.ctx, s.admin, s.episodes["Disguised"]); err != nil {
		t.Fatalf("queuing an episode its feed calls audio = %v", err)
	}
	if !s.svc.Podcasts.DrainFetchQueue(s.ctx) {
		t.Fatal("the queued fetch did not run")
	}
	eps, _, err := s.svc.Podcasts.Episodes(s.ctx, s.admin, s.show, EpisodesNewest, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range eps {
		if ep.Title != "Disguised" {
			continue
		}
		if ep.Downloaded {
			t.Error("the playlist was stored as the episode")
		}
		if ep.FetchState != "failed" || ep.FetchError != downloadSentences[reasonNotAFeed] {
			t.Errorf("the refused fetch reads %q (%q), want failed with the not-audio sentence", ep.FetchState, ep.FetchError)
		}
	}
}
