package service

import (
	"slices"
	"testing"

	"github.com/colespringer/waxbin/model"
)

// Search keeps episodes to the shows the caller follows inside the
// catalog's ranking, so a show another account follows, however much
// better its episodes match, never leaves the caller's group short; the
// rule binds an administrator too. A follow naming a show the catalog no
// longer holds, as a catalog restore leaves, fails nothing.
func TestASearchKeepsToTheCallersFollows(t *testing.T) {
	t.Parallel()
	feed := &stubFeed{kind: model.SourceRSS, n: 4, prefix: "Wax Wax Wax"}
	f := openStubFeeds(t, feed)
	other := f.subscribe(t, "https://feeds.example/other", "rss")
	feed.retitle("Wax")
	acct, err := f.svc.Identity.CreateAccount(f.ctx, AccountCreate{Username: "listener", Password: "correct-horse", Roles: []string{"admin"}})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := f.svc.Grants.UserCtxFor(f.ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	own, _, err := f.svc.Podcasts.Subscribe(f.ctx, listener, SubscribeRequest{URL: "https://feeds.example/own", SourceType: "rss"})
	if err != nil {
		t.Fatal(err)
	}
	f.subscribe(t, "https://feeds.example/own", "rss")
	owned := showEpisodePIDs(t, f, own.Show.PID)

	check := func(who string, uc *UserCtx) {
		t.Helper()
		res, err := f.svc.Reads.Search(f.ctx, uc, "Wax", 3)
		if err != nil {
			t.Fatalf("%s searching: %v", who, err)
		}
		if len(res.Episodes) != 3 {
			t.Errorf("%s: %d episode hits, want a full group of 3", who, len(res.Episodes))
		}
		for _, h := range res.Episodes {
			if !slices.Contains(owned, h.PID) {
				t.Errorf("%s: episode hit %+v is not of the followed show", who, h)
			}
		}
		if len(res.Podcasts) != 1 || res.Podcasts[0].PID != own.Show.PID || res.Podcasts[0].Kind != "podcast" {
			t.Errorf("%s: podcasts = %+v, want the followed show alone", who, res.Podcasts)
		}
	}
	check("the listener", listener)

	_, bare, _ := parseAPIPID(other.Show.PID)
	if err := f.svc.lib.Podcasts().Remove(f.ctx, bare); err != nil {
		t.Fatal(err)
	}
	check("a follower of a show the catalog lost", f.uc)
}

// A followed show that turns explicit is withheld from an account
// without explicit content: neither the show nor its episodes are hits,
// as neither opens for it.
func TestASearchWithholdsAShowTurnedExplicit(t *testing.T) {
	t.Parallel()
	feed := &stubFeed{kind: model.SourceRSS, n: 2, prefix: "Wax"}
	f := openStubFeeds(t, feed)
	show := f.subscribe(t, "https://feeds.example/loud", "rss")
	acct, err := f.svc.Identity.CreateAccount(f.ctx, AccountCreate{
		Username: "kid", Password: "correct-horse", AccessMode: "all",
		Permissions: &Permissions{Download: true, ManagePodcasts: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	kid, err := f.svc.Grants.UserCtxFor(f.ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Podcasts.Subscribe(f.ctx, kid, SubscribeRequest{URL: "https://feeds.example/loud", SourceType: "rss"}); err != nil {
		t.Fatal(err)
	}
	feed.mu.Lock()
	feed.explicit = true
	feed.mu.Unlock()
	if _, err := f.svc.Podcasts.RefreshPodcast(f.ctx, f.uc, show.Show.PID); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		who  string
		uc   *UserCtx
		hits int
	}{{"the admin", f.uc, 1}, {"the kid", kid, 0}} {
		res, err := f.svc.Reads.Search(f.ctx, c.uc, "Wax", 5)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Podcasts) != c.hits || (c.hits == 1 && res.Podcasts[0].PID != show.Show.PID) {
			t.Errorf("%s: podcasts = %+v, want %d", c.who, res.Podcasts, c.hits)
		}
		if c.hits == 0 && len(res.Episodes) != 0 {
			t.Errorf("%s: episodes = %+v, want none", c.who, res.Episodes)
		}
	}
}
