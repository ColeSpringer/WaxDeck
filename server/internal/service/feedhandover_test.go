package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"
	waxtap "github.com/colespringer/waxtap/v3"
)

// followShow subscribes uc to the guid host's show at path, answering the
// bare show pid.
func followShow(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, req SubscribeRequest) string {
	t.Helper()
	sub, _, err := svc.Podcasts.Subscribe(ctx, uc, req)
	if err != nil {
		t.Fatalf("subscribing by %s: %v", req.URL, err)
	}
	_, bare, _ := parseAPIPID(sub.Show.PID)
	return string(bare)
}

// memberFeeds answers two members' own addresses for the guid host's
// show, a token in each, as members-only feeds give them.
func memberFeeds(host *guidShowHost) (mine, theirs string) {
	return host.URL + "/mine.xml?token=ann", host.URL + "/theirs.xml?token=bob"
}

// holderOf answers the account the show's address and login are held for,
// "" when none is.
func holderOf(t *testing.T, ctx context.Context, svc *Library, show string) string {
	t.Helper()
	subs, err := svc.db.SubscribersByShow(ctx, show)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range subs {
		if s.FeedHolder {
			return s.UserID
		}
	}
	return ""
}

// catalogSince answers the cursor a full catalog mirror leaves uc at.
func catalogSince(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) string {
	t.Helper()
	since := ""
	for cursor := ""; ; {
		page, err := svc.SyncCatalogSnapshot(ctx, uc, cursor, 500)
		if err != nil {
			t.Fatal(err)
		}
		since = page.NextSince
		if cursor = page.NextCursor; cursor == "" {
			return since
		}
	}
}

// catalogDeltaURL answers the address the catalog delta from since gives
// uc for the show.
func catalogDeltaURL(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, since, apiShow string) string {
	t.Helper()
	delta, err := svc.SyncCatalogDelta(ctx, uc, since, 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range delta.Entries {
		if e.Show != nil && e.Show.PID == apiShow {
			return e.Show.FeedURL
		}
	}
	return ""
}

// The stored address refusing hands the show to another follower's own
// address at the next refresh, which succeeds; each follower is still
// shown its own address.
func TestARefusedAddressHandsTheShowToAnotherFollower(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine, theirs := memberFeeds(host)
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	apiShow := apiPID(PrefixPodcast, model.PID(show))
	since := map[*UserCtx]string{admin: catalogSince(t, ctx, svc, admin), bob: catalogSince(t, ctx, svc, bob)}

	host.failWith("/mine.xml", http.StatusForbidden)
	host.retitle("Guid Show Renamed")
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatalf("the refresh after the stored address refused = %v, want it handed over", err)
	}
	if got := catalogURL(t, ctx, svc, show); got != theirs {
		t.Errorf("the catalog holds the show as %s, want the other follower's %s", got, theirs)
	}
	if got := holderOf(t, ctx, svc, show); got != bob.ID {
		t.Errorf("the show is held for %q, want the other follower", got)
	}
	st, err := svc.db.FeedStateFor(ctx, show)
	if err != nil {
		t.Fatal(err)
	}
	if st.ConsecutiveFailures != 0 || st.Disabled {
		t.Errorf("the feed state after the handover = %+v, want a success", st)
	}
	for _, f := range []struct {
		who  string
		uc   *UserCtx
		want string
	}{{"the first follower", admin, mine}, {"the other follower", bob, theirs}} {
		views := followerViews(t, ctx, svc, f.uc, apiShow)
		views["the catalog delta"] = catalogDeltaURL(t, ctx, svc, f.uc, since[f.uc], apiShow)
		for _, what := range []string{"the show detail", "the subscription list", "the catalog mirror", "the catalog delta", "the server stream"} {
			if got := views[what]; got != f.want {
				t.Errorf("%s gives %s %q, want its own %s", what, f.who, got, f.want)
			}
		}
	}
}

// A follower whose address the show uses leaving hands the show to another
// follower's address at the next refresh, and the leaver's is not asked
// again.
func TestALeavingHoldersAddressIsNotFetchedAgain(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine, theirs := memberFeeds(host)
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	if err := svc.Podcasts.Unsubscribe(ctx, admin, apiPID(PrefixPodcast, model.PID(show)), false); err != nil {
		t.Fatal(err)
	}
	before := host.hitsOf("/mine.xml")
	for range 2 {
		if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
			t.Fatal(err)
		}
	}
	if got := catalogURL(t, ctx, svc, show); got != theirs {
		t.Errorf("the catalog holds the show as %s, want the remaining follower's %s", got, theirs)
	}
	if got := host.hitsOf("/mine.xml") - before; got != 0 {
		t.Errorf("the leaver's address was fetched %d times after it left, want none", got)
	}
	if got := holderOf(t, ctx, svc, show); got != bob.ID {
		t.Errorf("the show is held for %q, want the remaining follower", got)
	}
}

// A follower subscribing again by its own address takes over a show whose
// stored address is failing, at once.
func TestASubscribeAgainTakesOverAFailingShow(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine, theirs := memberFeeds(host)
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	// Both refuse at the refresh, so nothing is handed over then.
	host.failWith("/mine.xml", http.StatusForbidden)
	host.failWith("/theirs.xml", http.StatusUnauthorized)
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err == nil {
		t.Fatal("the refresh with every address refusing succeeded")
	}
	host.failWith("/theirs.xml", 0)
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	if got := catalogURL(t, ctx, svc, show); got != theirs {
		t.Errorf("the catalog holds the show as %s, want the subscriber's %s", got, theirs)
	}
	if got := holderOf(t, ctx, svc, show); got != bob.ID {
		t.Errorf("the show is held for %q, want the subscriber", got)
	}
	st, err := svc.db.FeedStateFor(ctx, show)
	if err != nil {
		t.Fatal(err)
	}
	if st.ConsecutiveFailures != 0 || st.Disabled {
		t.Errorf("the feed state after the takeover = %+v, want its failure cleared", st)
	}
}

// A healthy show whose holder still follows stays where it is when another
// follower subscribes again by its own address, and its refresh asks no
// other address.
func TestAHealthyShowStaysWithItsHolder(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine, theirs := memberFeeds(host)
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	if got := catalogURL(t, ctx, svc, show); got != mine {
		t.Errorf("the catalog holds the show as %s, want its holder's %s", got, mine)
	}
	before := host.hitsOf("/theirs.xml")
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatal(err)
	}
	if got := host.hitsOf("/theirs.xml") - before; got != 0 {
		t.Errorf("the refresh asked another follower's address %d times, want none", got)
	}
	if got := holderOf(t, ctx, svc, show); got != admin.ID {
		t.Errorf("the show is held for %q, want its first follower", got)
	}
}

// A move onto an address that carries a secret leaves the show private.
func TestAMoveOntoASecretAddressLeavesTheShowPrivate(t *testing.T) {
	ctx, svc, admin, bob, carol, host := openOwnURLFixture(t)
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: host.URL + "/mine.xml?token=ann"})
	secret := host.URL + "/theirs.xml?token=bobsecret"
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: secret})
	host.failWith("/mine.xml", http.StatusForbidden)
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatal(err)
	}
	if got := catalogURL(t, ctx, svc, show); got != secret {
		t.Fatalf("the catalog holds the show as %s, want %s", got, secret)
	}
	pod, err := svc.lib.Podcasts().Get(ctx, model.PID(show))
	if err != nil {
		t.Fatal(err)
	}
	if !svc.Podcasts.showIsPrivate(ctx, pod) {
		t.Error("the show moved onto an address carrying a secret is not private")
	}
	detail, err := svc.Podcasts.DetailFor(ctx, carol, apiPID(PrefixPodcast, model.PID(show)))
	if err != nil {
		t.Fatal(err)
	}
	if detail.Show.FeedURL != "" {
		t.Errorf("someone who does not follow the show is shown %q, want no address", detail.Show.FeedURL)
	}
}

// loginShowHost serves one show under a podcast:guid at /feed.xml to the
// logins it accepts, and at /private/<token>.rss to a token it accepts,
// counting each login's asks.
type loginShowHost struct {
	URL    string
	mu     sync.Mutex
	accept map[string]string
	tokens map[string]bool
	asks   map[string]int
	// left are the asks a login is still served, when limited.
	left map[string]int
}

func newLoginShowHost(t *testing.T, logins map[string]string) *loginShowHost {
	t.Helper()
	h := &loginShowHost{accept: logins, tokens: map[string]bool{}, asks: map[string]int{}, left: map[string]int{}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		h.mu.Lock()
		h.asks[user]++
		want, ok := h.accept[user]
		if n, limited := h.left[user]; limited && ok && want == pass {
			ok = n > 0
			h.left[user] = n - 1
		}
		token := h.tokens[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/private/"), ".rss")]
		h.mu.Unlock()
		if !token && (!ok || want != pass) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0" xmlns:podcast="https://podcastindex.org/namespace/1.0"><channel><title>Members Show</title>
<podcast:guid>2d7c1d55-91b3-5c0f-a2a8-6f4e0b1c9d21</podcast:guid>
<item><title>One</title><guid>members-1</guid><enclosure url="http://%s/one.mp3" type="audio/mpeg" length="1"/></item>
</channel></rss>`, r.Host)
	}))
	t.Cleanup(ts.Close)
	h.URL = ts.URL
	return h
}

// set makes the host accept user with pass, or refuse it when pass is "".
func (h *loginShowHost) set(user, pass string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if pass == "" {
		delete(h.accept, user)
		return
	}
	h.accept[user] = pass
}

// expire makes the host serve user's login n more times, then refuse it.
func (h *loginShowHost) expire(user string, n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.left[user] = n
}

// allowToken makes the host serve /private/<token>.rss.
func (h *loginShowHost) allowToken(token string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tokens[token] = true
}

func (h *loginShowHost) asksOf(user string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.asks[user]
}

// showLogin answers the user name the catalog sends for the show.
func showLogin(t *testing.T, ctx context.Context, svc *Library, show string) string {
	t.Helper()
	pod, err := svc.lib.Podcasts().Get(ctx, model.PID(show))
	if err != nil {
		t.Fatal(err)
	}
	return pod.AuthUser
}

// openLoginShow has the admin follow a login host's show with ann's login
// and bob follow it with his own.
func openLoginShow(t *testing.T) (context.Context, *Library, *UserCtx, *UserCtx, *loginShowHost, string) {
	t.Helper()
	ctx, svc, admin, bob, _, _ := openOwnURLFixture(t)
	host := newLoginShowHost(t, map[string]string{"ann": "ann-pass", "bob": "bob-pass"})
	feed := host.URL + "/feed.xml"
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: feed, Username: "ann", Password: "ann-pass"})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: feed, Username: "bob", Password: "bob-pass"})
	return ctx, svc, admin, bob, host, show
}

// Followers who share one address and one login never hand the show over:
// a refusal there costs the one ask.
func TestFollowersSharingOneAddressAndLoginNeverHandOver(t *testing.T) {
	ctx, svc, admin, bob, _, _ := openOwnURLFixture(t)
	host := newLoginShowHost(t, map[string]string{"member": "s3cret"})
	feed := host.URL + "/feed.xml"
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: feed, Username: "member", Password: "s3cret"})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: feed, Username: "member", Password: "s3cret"})
	host.set("member", "")
	before := host.asksOf("member")
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err == nil {
		t.Fatal("the refresh of a refused login succeeded")
	}
	if got := host.asksOf("member") - before; got != 1 {
		t.Errorf("the refused refresh asked %d times, want once", got)
	}
	if got := holderOf(t, ctx, svc, show); got != admin.ID {
		t.Errorf("the show is held for %q, want its first follower", got)
	}
}

// The holder's login being refused puts another follower's own login on
// the show at the next refresh, which succeeds, and that follower holds it.
func TestARefusedLoginHandsTheShowToAnotherFollowersLogin(t *testing.T) {
	ctx, svc, _, bob, host, show := openLoginShow(t)
	if got := showLogin(t, ctx, svc, show); got != "ann" {
		t.Fatalf("the show sends %q's login, want its first follower's", got)
	}
	host.set("ann", "")
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatalf("the refresh after the holder's login was refused = %v, want it handed over", err)
	}
	if got := showLogin(t, ctx, svc, show); got != "bob" {
		t.Errorf("the show sends %q's login, want the other follower's", got)
	}
	if got := holderOf(t, ctx, svc, show); got != bob.ID {
		t.Errorf("the show is held for %q, want the other follower", got)
	}
}

// The holder leaving puts another follower's login on the show at the next
// refresh, and the leaver's is not sent again.
func TestALeavingHoldersLoginIsNotSentAgain(t *testing.T) {
	ctx, svc, admin, bob, host, show := openLoginShow(t)
	if err := svc.Podcasts.Unsubscribe(ctx, admin, apiPID(PrefixPodcast, model.PID(show)), false); err != nil {
		t.Fatal(err)
	}
	before := host.asksOf("ann")
	for range 2 {
		if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
			t.Fatal(err)
		}
	}
	if got := host.asksOf("ann") - before; got != 0 {
		t.Errorf("the leaver's login was sent %d times after it left, want never", got)
	}
	if got := showLogin(t, ctx, svc, show); got != "bob" {
		t.Errorf("the show sends %q's login, want the remaining follower's", got)
	}
	if got := holderOf(t, ctx, svc, show); got != bob.ID {
		t.Errorf("the show is held for %q, want the remaining follower", got)
	}
}

// A follower who does not hold the show subscribing again with a new login
// keeps it as their own and leaves the show's alone.
func TestASubscribeAgainWithANewLoginLeavesTheShowsLogin(t *testing.T) {
	ctx, svc, admin, bob, host, show := openLoginShow(t)
	host.set("bob", "bob-new")
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: host.URL + "/feed.xml", Username: "bob", Password: "bob-new"})
	if got := showLogin(t, ctx, svc, show); got != "ann" {
		t.Errorf("the show sends %q's login, want its holder's", got)
	}
	if got := holderOf(t, ctx, svc, show); got != admin.ID {
		t.Errorf("the show is held for %q, want its first follower", got)
	}
	sub, err := svc.db.SubscriptionFor(ctx, bob.ID, show)
	if err != nil {
		t.Fatal(err)
	}
	user, pass, err := svc.Podcasts.openFollowerLogin(bob.ID, show, sub.FeedLogin)
	if err != nil || user != "bob" || pass != "bob-new" {
		t.Errorf("the follower's own login reads %q/%q (%v), want the one given last", user, pass, err)
	}
}

// A follower's own login is stored sealed, is in nothing the server
// answers, and goes with the subscription.
func TestAFollowersLoginIsSealedAndGoesWithTheSubscription(t *testing.T) {
	ctx, svc, admin, bob, host, show := openLoginShow(t)
	apiShow := apiPID(PrefixPodcast, model.PID(show))
	sub, err := svc.db.SubscriptionFor(ctx, bob.ID, show)
	if err != nil {
		t.Fatal(err)
	}
	if len(sub.FeedLogin) == 0 || strings.Contains(string(sub.FeedLogin), "bob-pass") {
		t.Errorf("the stored login is %q, want it sealed", sub.FeedLogin)
	}
	answers := map[string]any{}
	again, _, err := svc.Podcasts.Subscribe(ctx, bob, SubscribeRequest{URL: host.URL + "/feed.xml", Username: "bob", Password: "bob-pass"})
	if err != nil {
		t.Fatal(err)
	}
	answers["the subscribe"] = again
	if answers["the subscription list"], _, err = svc.Podcasts.Subscriptions(ctx, bob, "", 50, true); err != nil {
		t.Fatal(err)
	}
	if answers["the show detail"], err = svc.Podcasts.DetailFor(ctx, bob, apiShow); err != nil {
		t.Fatal(err)
	}
	if answers["the catalog mirror"], err = svc.SyncCatalogSnapshot(ctx, bob, "", 500); err != nil {
		t.Fatal(err)
	}
	if answers["the server stream"], err = svc.SyncServerDelta(ctx, bob, encodeServerCursor(svc.serverGen, 0, 0), 500); err != nil {
		t.Fatal(err)
	}
	opml, err := svc.Podcasts.ExportOPML(ctx, bob)
	if err != nil {
		t.Fatal(err)
	}
	answers["the export"] = string(opml)
	for what, v := range answers {
		doc, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"bob-pass", "ann-pass"} {
			if strings.Contains(string(doc), secret) {
				t.Errorf("%s carries %q", what, secret)
			}
		}
	}
	if err := svc.Podcasts.Unsubscribe(ctx, admin, apiShow, false); err != nil {
		t.Fatal(err)
	}
	subs, err := svc.db.SubscribersByShow(ctx, show)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range subs {
		if s.UserID == admin.ID {
			t.Errorf("the leaver's subscription, its login with it, is still stored: %+v", s)
		}
	}
}

// A follower's own address on another host, serving a feed under the
// show's podcast:guid, is never taken up: not when the show fails, not
// when its holder leaves, and not when that follower subscribes again.
func TestAShowNeverMovesToAnotherHost(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	other := newGuidShowHost(t)
	mine, theirs := host.URL+"/mine.xml?token=ann", other.URL+"/theirs.xml?token=bob"
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	if got := followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs}); got != show {
		t.Fatalf("the other host's feed landed as show %s, want %s", got, show)
	}
	before := other.hitsOf("/theirs.xml")
	host.failWith("/mine.xml", http.StatusForbidden)
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err == nil {
		t.Error("the refresh of the refused address succeeded")
	}
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	before++ // the subscribe's own fetch
	host.failWith("/mine.xml", 0)
	if err := svc.Podcasts.Unsubscribe(ctx, admin, apiPID(PrefixPodcast, model.PID(show)), false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatal(err)
	}
	if got := other.hitsOf("/theirs.xml") - before; got != 0 {
		t.Errorf("the other host was asked %d times on the show's behalf, want never", got)
	}
	if got := catalogURL(t, ctx, svc, show); got != mine {
		t.Errorf("the catalog holds the show as %s, want it left at %s", got, mine)
	}
	if got := holderOf(t, ctx, svc, show); got == bob.ID {
		t.Error("the follower on another host holds the show")
	}
}

// An http address and its https form are one host for a move.
func TestSameFeedOrigin(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"https://feeds.example.com/a?token=1", "https://feeds.example.com/b?token=2", true},
		{"http://feeds.example.com/a", "https://FEEDS.example.com:443/a", true},
		{"https://feeds.example.com/a", "http://feeds.example.com:80/a", true},
		{"https://feeds.example.com/a", "https://other.example.com/a", false},
		{"https://feeds.example.com/a", "https://feeds.example.com:8443/a", false},
		{"http://feeds.example.com:8080/a", "https://feeds.example.com/a", false},
	} {
		if got := sameFeedOrigin(tc.a, tc.b); got != tc.want {
			t.Errorf("sameFeedOrigin(%s, %s) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// A host's own trouble is no member's access lapsing: the show stays on its
// holder's address, and no other follower's is asked.
func TestAHostInTroubleDoesNotHandTheShowOver(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
			mine, theirs := memberFeeds(host)
			show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
			followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
			before := host.hitsOf("/theirs.xml")
			host.failWith("/mine.xml", status)
			if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err == nil {
				t.Fatal("the refresh of a failing host succeeded")
			}
			if got := host.hitsOf("/theirs.xml") - before; got != 0 {
				t.Errorf("another follower's address was asked %d times, want none", got)
			}
			if got := catalogURL(t, ctx, svc, show); got != mine {
				t.Errorf("the catalog holds the show as %s, want %s", got, mine)
			}
			if got := holderOf(t, ctx, svc, show); got != admin.ID {
				t.Errorf("the show is held for %q, want its holder", got)
			}
		})
	}
}

// The stored address and login in the other scheme, the spelling an
// http-to-https redirect leaves the holder with, is the pair that just
// failed and no candidate; the holder's own other address or login is one.
func TestTheStoredPairInEitherSchemeIsNoCandidate(t *testing.T) {
	stored := feedPair{url: "https://feeds.example.com/show?token=a", user: "ann", pass: "1"}
	for _, tc := range []struct {
		pair feedPair
		want bool
	}{
		{feedPair{userID: "a", url: "http://feeds.example.com/show?token=a", user: "ann", pass: "1"}, false},
		{feedPair{userID: "a", url: "https://feeds.example.com:443/show?token=a", user: "ann", pass: "1"}, false},
		{feedPair{userID: "a", url: "https://feeds.example.com/show?token=b", user: "ann", pass: "1"}, true},
		{feedPair{userID: "a", url: "http://feeds.example.com/show?token=a", user: "ann", pass: "2"}, true},
		{feedPair{userID: "a", url: "http://feeds.example.com/show?token=a"}, true},
	} {
		got := len(candidatePairs([]feedPair{tc.pair}, stored.url, stored)) == 1
		if got != tc.want {
			t.Errorf("%s as %q/%q is a candidate = %v, want %v", tc.pair.url, tc.pair.user, tc.pair.pass, got, tc.want)
		}
	}
}

// A YouTube show has no member's access to hand over: a refusal or its
// holder leaving never asks another follower's address.
func TestAYouTubeShowIsNeverHandedOver(t *testing.T) {
	var mu sync.Mutex
	asks, refused := map[string]int{}, map[string]bool{}
	tube := &source.Mock{Type: model.SourceYouTube, EnumerateFunc: func(_ context.Context, req source.Request) (*source.Enumeration, error) {
		mu.Lock()
		defer mu.Unlock()
		asks[req.URL]++
		if refused[req.URL] {
			return nil, waxtap.ErrLoginRequired
		}
		return &source.Enumeration{IdentityKey: "youtube:UCstub", SourceID: "UCstub", Feed: &model.Feed{Title: "Stub Channel",
			Episodes: []model.FeedEpisode{{GUID: "v1", Title: "One", EnclosureURL: "https://www.youtube.com/watch?v=v1", EnclosureType: "video/mp4"}}}}, nil
	}}
	tube.ResolveFunc = func(context.Context, source.Request) (*source.Resolved, error) {
		return &source.Resolved{IdentityKey: "youtube:UCstub", SourceID: "UCstub", SourceType: model.SourceYouTube, Title: "Stub Channel"}, nil
	}
	dir := t.TempDir()
	ctx, svc, admin, _ := openServiceAt(t, dir, func(cfg *Config) {
		cfg.PodcastDir = filepath.Join(dir, "podcasts")
		cfg.PodcastRootName = "podcasts"
		cfg.SourceProviders = []source.Provider{tube}
	})
	bob := otherAccount(t, ctx, svc, "bob")
	channel, handle := "https://www.youtube.com/channel/UCstub", "https://www.youtube.com/@stub"
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: channel, SourceType: "youtube"})
	if got := followShow(t, ctx, svc, bob, SubscribeRequest{URL: handle, SourceType: "youtube"}); got != show {
		t.Fatalf("the handle landed as show %s, want %s", got, show)
	}
	handleAsks := func() int {
		mu.Lock()
		defer mu.Unlock()
		return asks[handle]
	}
	before := handleAsks()
	mu.Lock()
	refused[channel] = true
	mu.Unlock()
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); FeedFailureReason(err) != reasonHostRefused {
		t.Fatalf("the refresh of a refused channel = %v, want it refused", err)
	}
	mu.Lock()
	refused[channel] = false
	mu.Unlock()
	if err := svc.Podcasts.Unsubscribe(ctx, admin, apiPID(PrefixPodcast, model.PID(show)), false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatal(err)
	}
	if got := handleAsks() - before; got != 0 {
		t.Errorf("the other follower's address was asked %d times, want none", got)
	}
	if got := catalogURL(t, ctx, svc, show); got != channel {
		t.Errorf("the catalog holds the show as %s, want %s", got, channel)
	}
}

// A stranger's podping never moves a show: not when its address refuses,
// and not when its holder has left.
func TestAPingNeverHandsTheShowOver(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine, theirs := memberFeeds(host)
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	before := host.hitsOf("/theirs.xml")
	host.failWith("/mine.xml", http.StatusForbidden)
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncPinged); err == nil {
		t.Error("the pinged refresh of a refused address succeeded")
	}
	if got := holderOf(t, ctx, svc, show); got != admin.ID {
		t.Errorf("after a ping the show is held for %q, want its holder", got)
	}
	host.failWith("/mine.xml", 0)
	if err := svc.Podcasts.Unsubscribe(ctx, admin, apiPID(PrefixPodcast, model.PID(show)), false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncPinged); err != nil {
		t.Fatal(err)
	}
	if got := host.hitsOf("/theirs.xml") - before; got != 0 {
		t.Errorf("a ping asked another follower's address %d times, want none", got)
	}
	if got := catalogURL(t, ctx, svc, show); got != mine {
		t.Errorf("after the pings the catalog holds the show as %s, want %s", got, mine)
	}
}

// arrivalRows answers uc's episode-arrived inbox rows.
func arrivalRows(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) []InboxNotification {
	t.Helper()
	return eventRows(t, ctx, svc, uc, "episode-arrived")
}

// queued reports whether the show's episode titled title is in the fetch
// queue.
func queued(t *testing.T, ctx context.Context, svc *Library, show, title string) bool {
	t.Helper()
	eps, err := svc.lib.Podcasts().Episodes(ctx, model.PID(show), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range eps {
		if ep.Title == title {
			rows, err := svc.db.FetchQueueRows(ctx, []string{string(ep.PID)})
			if err != nil {
				t.Fatal(err)
			}
			_, ok := rows[string(ep.PID)]
			return ok
		}
	}
	t.Fatalf("the show has no episode %q", title)
	return false
}

// openArrivalShow has the admin hold the guid show at /mine.xml and bob
// follow it at /theirs.xml, downloading automatically.
func openArrivalShow(t *testing.T) (context.Context, *Library, *UserCtx, *UserCtx, *guidShowHost, string) {
	t.Helper()
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine, theirs := memberFeeds(host)
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	if _, err := svc.Podcasts.PutSubscriptionSettings(ctx, bob, apiPID(PrefixPodcast, model.PID(show)), SubscriptionSettings{AutoDownload: true}); err != nil {
		t.Fatal(err)
	}
	return ctx, svc, admin, bob, host, show
}

// wantArrivedOnce checks that every follower was told of title once.
func wantArrivedOnce(t *testing.T, ctx context.Context, svc *Library, title string, ucs ...*UserCtx) {
	t.Helper()
	for _, uc := range ucs {
		rows := arrivalRows(t, ctx, svc, uc)
		if len(rows) != 1 || rows[0].Count != 1 || rows[0].Body != title {
			t.Errorf("%s's arrival rows = %+v, want one telling %q once", uc.ID, rows, title)
		}
	}
}

// What a handover brings reaches notifications and auto-download once.
func TestAHandoversArrivalsAreToldOnce(t *testing.T) {
	ctx, svc, admin, bob, host, show := openArrivalShow(t)
	host.addEpisode("Two")
	host.failWith("/mine.xml", http.StatusForbidden)
	for range 2 {
		if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
			t.Fatal(err)
		}
	}
	wantArrivedOnce(t, ctx, svc, "Two", admin, bob)
	if !queued(t, ctx, svc, show, "Two") {
		t.Error("the episode the handover brought is not queued for download")
	}
	if queued(t, ctx, svc, show, "One") {
		t.Error("an episode held before the handover is queued for download")
	}
}

// A refresh reaching a failing show while another refresh is moving it
// waits for that move, so the show moves once and its arrivals are told
// once.
func TestOverlappingRefreshesMoveAShowOnce(t *testing.T) {
	ctx, svc, admin, bob, host, show := openArrivalShow(t)
	waiting := make(chan struct{}, 1)
	testHookShowMoveWait = func(model.PID) { waiting <- struct{}{} }
	t.Cleanup(func() { testHookShowMoveWait = nil })
	host.addEpisode("Two")
	host.failWith("/mine.xml", http.StatusForbidden)
	before := host.hitsOf("/mine.xml")
	release := host.hold("/theirs.xml")
	defer release()
	errs := make(chan error, 2)
	refresh := func() {
		_, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn)
		errs <- err
	}
	go refresh()
	<-host.entered
	go refresh()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Error("the second refresh did not wait for the first's move")
	}
	release()
	for range 2 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if got := host.hitsOf("/mine.xml") - before; got != 1 {
		t.Errorf("the refused address was asked %d times, want once", got)
	}
	wantArrivedOnce(t, ctx, svc, "Two", admin, bob)
}

// The holder leaving with no follower left on the show's host drops their
// login, which is not sent again; the address stays.
func TestADepartedHoldersLoginIsDroppedWithNoCandidate(t *testing.T) {
	ctx, svc, admin, bob, _, _ := openOwnURLFixture(t)
	first := newLoginShowHost(t, map[string]string{"ann": "ann-pass"})
	second := newLoginShowHost(t, map[string]string{"bob": "bob-pass"})
	feed := first.URL + "/feed.xml"
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: feed, Username: "ann", Password: "ann-pass"})
	if got := followShow(t, ctx, svc, bob, SubscribeRequest{URL: second.URL + "/feed.xml", Username: "bob", Password: "bob-pass"}); got != show {
		t.Fatalf("the second host's feed landed as show %s, want %s", got, show)
	}
	if err := svc.Podcasts.Unsubscribe(ctx, admin, apiPID(PrefixPodcast, model.PID(show)), false); err != nil {
		t.Fatal(err)
	}
	before := first.asksOf("ann")
	for range 2 {
		_, _ = svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn)
	}
	if got := first.asksOf("ann") - before; got != 0 {
		t.Errorf("the leaver's login was sent %d times after it left, want never", got)
	}
	if got := showLogin(t, ctx, svc, show); got != "" {
		t.Errorf("the show sends %q's login, want none", got)
	}
	pod, err := svc.lib.Podcasts().Get(ctx, model.PID(show))
	if err != nil {
		t.Fatal(err)
	}
	if !svc.Podcasts.showIsPrivate(ctx, pod) {
		t.Error("the show whose login was dropped is no longer private")
	}
	if got := catalogURL(t, ctx, svc, show); got != feed {
		t.Errorf("the catalog holds the show as %s, want it left at %s", got, feed)
	}
}

// A follower's account deleted while the show moves onto their address
// leaves it held by nobody, not by the follower whose address it no longer
// uses. (An unsubscribe waits for the move.)
func TestAHandoverOntoALeaverLeavesTheShowUnheld(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine, theirs := memberFeeds(host)
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	host.failWith("/mine.xml", http.StatusForbidden)
	release := host.hold("/theirs.xml")
	defer release()
	done := make(chan error, 1)
	go func() {
		_, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn)
		done <- err
	}()
	<-host.entered
	if _, err := svc.Identity.DeleteAccount(ctx, admin, bob.ID, AccountDeletion{}); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := holderOf(t, ctx, svc, show); got != "" {
		t.Errorf("the show is held for %q, want nobody", got)
	}
}

// The holder's login goes when they unfollow: a ping before the next
// refresh does not send it, and that refresh hands the show on.
func TestADepartedHoldersLoginIsNotSentByAPing(t *testing.T) {
	ctx, svc, admin, bob, host, show := openLoginShow(t)
	if err := svc.Podcasts.Unsubscribe(ctx, admin, apiPID(PrefixPodcast, model.PID(show)), false); err != nil {
		t.Fatal(err)
	}
	before := host.asksOf("ann")
	_, _ = svc.Podcasts.syncShow(ctx, model.PID(show), syncPinged)
	if got := host.asksOf("ann") - before; got != 0 {
		t.Errorf("a ping sent the leaver's login %d times, want never", got)
	}
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatal(err)
	}
	if got := showLogin(t, ctx, svc, show); got != "bob" {
		t.Errorf("the show sends %q's login, want the remaining follower's", got)
	}
	if got := holderOf(t, ctx, svc, show); got != bob.ID {
		t.Errorf("the show is held for %q, want the remaining follower", got)
	}
}

// The holder's login goes with their account: a ping before the next
// refresh does not send it, and that refresh hands the show on.
func TestADeletedHoldersLoginIsNotSentByAPing(t *testing.T) {
	ctx, svc, admin, bob, carol, _ := openOwnURLFixture(t)
	host := newLoginShowHost(t, map[string]string{"carol": "carol-pass", "bob": "bob-pass"})
	feed := host.URL + "/feed.xml"
	show := followShow(t, ctx, svc, carol, SubscribeRequest{URL: feed, Username: "carol", Password: "carol-pass"})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: feed, Username: "bob", Password: "bob-pass"})
	if _, err := svc.Identity.DeleteAccount(ctx, admin, carol.ID, AccountDeletion{}); err != nil {
		t.Fatal(err)
	}
	before := host.asksOf("carol")
	_, _ = svc.Podcasts.syncShow(ctx, model.PID(show), syncPinged)
	if got := host.asksOf("carol") - before; got != 0 {
		t.Errorf("a ping sent the deleted account's login %d times, want never", got)
	}
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatal(err)
	}
	if got := showLogin(t, ctx, svc, show); got != "bob" {
		t.Errorf("the show sends %q's login, want the remaining follower's", got)
	}
	if got := holderOf(t, ctx, svc, show); got != bob.ID {
		t.Errorf("the show is held for %q, want the remaining follower", got)
	}
}

// A member who reset their private link and subscribes again with the new
// one moves the show they hold onto it at once: the old link is not asked
// again, nor another follower's.
func TestAHoldersNewAddressTakesTheShowAtOnce(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine, theirs := memberFeeds(host)
	renewed := host.URL + "/renewed.xml?token=ann2"
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	followShow(t, ctx, svc, admin, SubscribeRequest{URL: renewed})
	if got := catalogURL(t, ctx, svc, show); got != renewed {
		t.Errorf("the catalog holds the show as %s, want the holder's new %s", got, renewed)
	}
	if got := holderOf(t, ctx, svc, show); got != admin.ID {
		t.Errorf("the show is held for %q, want its holder", got)
	}
	host.failWith("/mine.xml", http.StatusForbidden)
	before, theirsBefore := host.hitsOf("/mine.xml"), host.hitsOf("/theirs.xml")
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatal(err)
	}
	if got := host.hitsOf("/mine.xml") - before; got != 0 {
		t.Errorf("the old link was asked %d times, want none", got)
	}
	if got := host.hitsOf("/theirs.xml") - theirsBefore; got != 0 {
		t.Errorf("another follower's address was asked %d times, want none", got)
	}
}

// The holder's new link, which a host's hiccup kept the show from moving
// onto when they subscribed with it, is tried once the old link is
// refused.
func TestAHoldersOwnNewAddressIsTriedWhenTheShowFails(t *testing.T) {
	ctx, svc, admin, _, _, host := openOwnURLFixture(t)
	mine, _ := memberFeeds(host)
	renewed := host.URL + "/renewed.xml?token=ann2"
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	release := host.hold("/renewed.xml")
	defer release()
	done := make(chan error, 1)
	go func() {
		_, _, err := svc.Podcasts.Subscribe(ctx, admin, SubscribeRequest{URL: renewed})
		done <- err
	}()
	<-host.entered
	// The subscribe's own fetch has its answer; the move's fetch after it
	// meets the host's hiccup.
	host.failWith("/renewed.xml", http.StatusServiceUnavailable)
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := catalogURL(t, ctx, svc, show); got != mine {
		t.Fatalf("the catalog holds the show as %s, want it still at %s", got, mine)
	}
	host.failWith("/renewed.xml", 0)
	host.failWith("/mine.xml", http.StatusForbidden)
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatalf("the refresh after the old link was refused = %v, want the holder's new one tried", err)
	}
	if got := catalogURL(t, ctx, svc, show); got != renewed {
		t.Errorf("the catalog holds the show as %s, want the holder's new %s", got, renewed)
	}
	if got := holderOf(t, ctx, svc, show); got != admin.ID {
		t.Errorf("the show is held for %q, want its holder", got)
	}
}

// A holder whose account is disabled for a while still holds the show:
// its login is kept and sent, and stays theirs once they are back.
func TestADisabledHolderKeepsTheShowsLogin(t *testing.T) {
	ctx, svc, _, bob, carol, _ := openOwnURLFixture(t)
	host := newLoginShowHost(t, map[string]string{"carol": "carol-pass", "bob": "bob-pass"})
	feed := host.URL + "/feed.xml"
	show := followShow(t, ctx, svc, carol, SubscribeRequest{URL: feed, Username: "carol", Password: "carol-pass"})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: feed, Username: "bob", Password: "bob-pass"})
	host.set("bob", "")
	if _, err := svc.Identity.UpdateAccount(ctx, carol.ID, AccountUpdate{Disabled: new(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatalf("the refresh while the holder is disabled = %v, want it fetched with their login", err)
	}
	if _, err := svc.Identity.UpdateAccount(ctx, carol.ID, AccountUpdate{Disabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatalf("the refresh once the holder is back = %v", err)
	}
	if got := showLogin(t, ctx, svc, show); got != "carol" {
		t.Errorf("the show sends %q's login, want its holder's", got)
	}
	if got := holderOf(t, ctx, svc, show); got != carol.ID {
		t.Errorf("the show is held for %q, want its holder", got)
	}
}

// A public show never moves: another account's feed under its guid on the
// same host, which a shared host's import makes, is not taken up when the
// show's address refuses, when that account subscribes again, or when the
// show's holder leaves, whatever that account brings or sets: a login, a
// token in its address, or the private setting.
func TestAPublicShowNeverMoves(t *testing.T) {
	for _, c := range []struct {
		name    string
		theirs  string
		login   bool
		private bool
	}{
		{name: "plain", theirs: "/theirs.xml"},
		{name: "a made-up login", theirs: "/theirs.xml", login: true},
		{name: "a token in their address", theirs: "/theirs.xml?token=x"},
		{name: "the private setting", theirs: "/theirs.xml", private: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
			mine := host.URL + "/mine.xml"
			theirs := SubscribeRequest{URL: host.URL + c.theirs}
			if c.login {
				theirs.Username, theirs.Password = "bob", "made-up"
			}
			show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
			followShow(t, ctx, svc, bob, theirs)
			if c.private {
				if _, err := svc.Podcasts.PutSubscriptionSettings(ctx, bob, apiPID(PrefixPodcast, model.PID(show)), SubscriptionSettings{Private: true}); err != nil {
					t.Fatal(err)
				}
			}
			before := host.hitsOf("/theirs.xml")
			host.failWith("/mine.xml", http.StatusForbidden)
			if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err == nil {
				t.Error("the refresh of the refused address succeeded")
			}
			followShow(t, ctx, svc, bob, theirs)
			before++ // the subscribe's own fetch
			host.failWith("/mine.xml", 0)
			if err := svc.Podcasts.Unsubscribe(ctx, admin, apiPID(PrefixPodcast, model.PID(show)), false); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
				t.Fatal(err)
			}
			host.failWith("/mine.xml", http.StatusNotFound)
			_, _ = svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn)
			if got := host.hitsOf("/theirs.xml") - before; got != 0 {
				t.Errorf("the other account's address was asked %d times on the show's behalf, want never", got)
			}
			if got := catalogURL(t, ctx, svc, show); got != mine {
				t.Errorf("the catalog holds the show as %s, want it left at %s", got, mine)
			}
			if got := holderOf(t, ctx, svc, show); got == bob.ID {
				t.Error("the other account holds the show")
			}
		})
	}
}

// A public show has no holder, so nobody can claim its slot: another
// account subscribing at its address once its creator left, then again
// with a login, then by its own feed under the show's guid on the same
// host, neither puts a login on it nor moves it.
func TestAPublicShowsSlotCannotBeClaimed(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine, theirs := host.URL+"/mine.xml", host.URL+"/theirs.xml"
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	if got := holderOf(t, ctx, svc, show); got != "" {
		t.Errorf("the public show is held for %q, want nobody", got)
	}
	if err := svc.Podcasts.Unsubscribe(ctx, admin, apiPID(PrefixPodcast, model.PID(show)), false); err != nil {
		t.Fatal(err)
	}
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: mine})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: mine, Username: "bob", Password: "made-up"})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	if got := showLogin(t, ctx, svc, show); got != "" {
		t.Errorf("the show sends %q's login, want none", got)
	}
	if got := catalogURL(t, ctx, svc, show); got != mine {
		t.Errorf("the catalog holds the show as %s, want it left at %s", got, mine)
	}
	if got := holderOf(t, ctx, svc, show); got != "" {
		t.Errorf("the show is held for %q, want nobody", got)
	}
	pod, err := svc.lib.Podcasts().Get(ctx, model.PID(show))
	if err != nil {
		t.Fatal(err)
	}
	if svc.Podcasts.showCredentialed(ctx, pod) {
		t.Error("the public show reads as credentialed")
	}
}

// openShowBehindALogin has the admin and bob follow a public feed that is
// then put behind a login at its address, refreshed until it is disabled.
func openShowBehindALogin(t *testing.T) (context.Context, *Library, *UserCtx, *loginShowHost, string) {
	t.Helper()
	ctx, svc, admin, bob, _, _ := openOwnURLFixture(t)
	host := newLoginShowHost(t, map[string]string{"": "", "bob": "bob-pass"})
	feed := host.URL + "/feed.xml"
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: feed})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: feed})
	host.set("", "")
	for range feedDisableAfter {
		if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err == nil {
			t.Fatal("the refresh of the feed behind a login succeeded")
		}
	}
	return ctx, svc, bob, host, show
}

// A public feed put behind a login at its address takes the login of a
// follower who subscribes again there with one that works: the show holds
// it, is enabled again and refreshes.
func TestAPublicShowPutBehindALoginTakesAFollowersLogin(t *testing.T) {
	ctx, svc, bob, host, show := openShowBehindALogin(t)
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: host.URL + "/feed.xml", Username: "bob", Password: "bob-pass"})
	if got := showLogin(t, ctx, svc, show); got != "bob" {
		t.Errorf("the show sends %q's login, want the follower's", got)
	}
	if got := holderOf(t, ctx, svc, show); got != bob.ID {
		t.Errorf("the show is held for %q, want the follower", got)
	}
	pod, err := svc.lib.Podcasts().Get(ctx, model.PID(show))
	if err != nil {
		t.Fatal(err)
	}
	if !svc.Podcasts.showCredentialed(ctx, pod) {
		t.Error("the show behind a login does not read as credentialed")
	}
	st, err := svc.db.FeedStateFor(ctx, show)
	if err != nil {
		t.Fatal(err)
	}
	if st.ConsecutiveFailures != 0 || st.Disabled {
		t.Errorf("the feed state once the login landed = %+v, want it enabled and not failing", st)
	}
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Errorf("the refresh with the follower's login = %v", err)
	}
}

// A login that stops working between the follower's own add and the
// show's sync with it leaves the show as it was.
func TestALoginThatFailsTheShowsSyncIsNotKept(t *testing.T) {
	ctx, svc, bob, host, show := openShowBehindALogin(t)
	host.expire("bob", 1)
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: host.URL + "/feed.xml", Username: "bob", Password: "bob-pass"})
	if got := showLogin(t, ctx, svc, show); got != "" {
		t.Errorf("the show sends %q's login, want none", got)
	}
	if got := holderOf(t, ctx, svc, show); got != "" {
		t.Errorf("the show is held for %q, want nobody", got)
	}
	pod, err := svc.lib.Podcasts().Get(ctx, model.PID(show))
	if err != nil {
		t.Fatal(err)
	}
	if svc.Podcasts.showCredentialed(ctx, pod) {
		t.Error("the show reads as credentialed")
	}
}

// A refusal that has passed, as a host's firewall answers now and then,
// opens nothing: another account subscribing at the show's address with a
// made-up login puts no login on it and does not hold it.
func TestAPassingRefusalOpensNoLoginOnAPublicShow(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine := host.URL + "/mine.xml"
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	host.failWith("/mine.xml", http.StatusForbidden)
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err == nil {
		t.Fatal("the refresh of the refused address succeeded")
	}
	host.failWith("/mine.xml", 0)
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: mine, Username: "bob", Password: "made-up"})
	if got := showLogin(t, ctx, svc, show); got != "" {
		t.Errorf("the show sends %q's login, want none", got)
	}
	if got := holderOf(t, ctx, svc, show); got != "" {
		t.Errorf("the show is held for %q, want nobody", got)
	}
	pod, err := svc.lib.Podcasts().Get(ctx, model.PID(show))
	if err != nil {
		t.Fatal(err)
	}
	if svc.Podcasts.showCredentialed(ctx, pod) {
		t.Error("the public show reads as credentialed")
	}
}

// A tokened show's creator holds it, and once they leave, a member
// subscribing by the same tokened address claims it.
func TestATokenedShowIsClaimedAtItsOwnAddress(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine, _ := memberFeeds(host)
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	if got := holderOf(t, ctx, svc, show); got != admin.ID {
		t.Errorf("the tokened show is held for %q, want its creator", got)
	}
	if err := svc.Podcasts.Unsubscribe(ctx, admin, apiPID(PrefixPodcast, model.PID(show)), false); err != nil {
		t.Fatal(err)
	}
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: mine})
	if got := holderOf(t, ctx, svc, show); got != bob.ID {
		t.Errorf("the show is held for %q, want the member who subscribed by its address", got)
	}
}

// A show failing for its host's own trouble is no member's access lapsing:
// another follower subscribing again does not take it over.
func TestAHostInTroubleOpensNoTakeover(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine, theirs := memberFeeds(host)
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	host.failWith("/mine.xml", http.StatusServiceUnavailable)
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err == nil {
		t.Fatal("the refresh of a failing host succeeded")
	}
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	if got := catalogURL(t, ctx, svc, show); got != mine {
		t.Errorf("the catalog holds the show as %s, want it left at %s", got, mine)
	}
	if got := holderOf(t, ctx, svc, show); got != admin.ID {
		t.Errorf("the show is held for %q, want its holder", got)
	}
}

// A show its holder left whose other followers' addresses are all refused
// is refreshed at its stored address as before; a candidate asked before
// that refresh is not asked again after it.
func TestEveryCandidateFailingStillRefreshesTheStoredAddress(t *testing.T) {
	ctx, svc, admin, bob, _, host := openOwnURLFixture(t)
	mine, theirs := memberFeeds(host)
	show := followShow(t, ctx, svc, admin, SubscribeRequest{URL: mine})
	followShow(t, ctx, svc, bob, SubscribeRequest{URL: theirs})
	if err := svc.Podcasts.Unsubscribe(ctx, admin, apiPID(PrefixPodcast, model.PID(show)), false); err != nil {
		t.Fatal(err)
	}
	host.failWith("/theirs.xml", http.StatusForbidden)
	before := host.hitsOf("/mine.xml")
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err != nil {
		t.Fatalf("the refresh = %v, want it synced at the stored address", err)
	}
	if got := host.hitsOf("/mine.xml") - before; got != 1 {
		t.Errorf("the stored address was asked %d times, want once", got)
	}
	if got := catalogURL(t, ctx, svc, show); got != mine {
		t.Errorf("the catalog holds the show as %s, want %s", got, mine)
	}
	st, err := svc.db.FeedStateFor(ctx, show)
	if err != nil {
		t.Fatal(err)
	}
	if st.ConsecutiveFailures != 0 || st.Disabled {
		t.Errorf("the feed state after the refresh = %+v, want a success", st)
	}
	host.failWith("/mine.xml", http.StatusForbidden)
	theirsBefore := host.hitsOf("/theirs.xml")
	if _, err := svc.Podcasts.syncShow(ctx, model.PID(show), syncOwn); err == nil {
		t.Fatal("the refresh with every address refusing succeeded")
	}
	if got := host.hitsOf("/theirs.xml") - theirsBefore; got != 1 {
		t.Errorf("the other follower's address was asked %d times in one refresh, want once", got)
	}
}
