package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/podcast"
	"github.com/colespringer/waxbin/source"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// A credentialed show is fetched with one follower's address and login,
// its holder's, on everyone's behalf; a public show has no holder.
// Members-only feeds give each member their own, so when the holder's
// stops working, or the holder leaves, the show moves to another
// follower's pair.

// feedPair is a follower's own address and login for a show.
type feedPair struct {
	userID, url, user, pass string
	// unread is a stored login whose password could not be read.
	unread bool
}

// same reports whether two pairs would fetch the feed alike.
func (p feedPair) same(o feedPair) bool {
	return sameFeedAddress(p.url, o.url) && p.user == o.user && p.pass == o.pass
}

// sameFeedAddress compares two feed addresses as normalizeFeedURL folds
// them, an http address at the default port and its https form counting
// as one: an upgrade redirect leaves the show at the https one.
func sameFeedAddress(a, b string) bool {
	na, nb := normalizeFeedURL(a), normalizeFeedURL(b)
	if na == "" || nb == "" {
		return strings.TrimSpace(a) == strings.TrimSpace(b)
	}
	return upgradedFeedURL(na) == upgradedFeedURL(nb)
}

// upgradedFeedURL is a normalized address in its https form when it is
// http at the default port.
func upgradedFeedURL(normalized string) string {
	u, err := url.Parse(normalized)
	if err != nil || u.Scheme != "http" || u.Port() != "" {
		return normalized
	}
	u.Scheme = "https"
	return u.String()
}

// errNoSealer refuses keeping a follower's login on a server with no
// sealing key.
func errNoSealer() error {
	return &Error{Kind: KindInternal, Msg: "no sealing key is configured"}
}

type sealedLogin struct {
	User string `json:"u"`
	Pass string `json:"p"`
}

// followerLoginAAD binds a sealed login to its follower and show.
func followerLoginAAD(userID, show string) []byte {
	return []byte("podcast-follower-login\x00" + userID + "\x00" + show)
}

func (l *Podcasts) sealFollowerLogin(userID, show, user, pass string) ([]byte, error) {
	if l.loginSealer == nil {
		return nil, errNoSealer()
	}
	pt, err := json.Marshal(sealedLogin{User: user, Pass: pass})
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	sealed, err := l.loginSealer.Seal(followerLoginAAD(userID, show), pt)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	return sealed, nil
}

// openFollowerLogin reads a follower's sealed login; none stored reads as
// no login.
func (l *Podcasts) openFollowerLogin(userID, show string, sealed []byte) (user, pass string, err error) {
	if len(sealed) == 0 {
		return "", "", nil
	}
	if l.loginSealer == nil {
		return "", "", errNoSealer()
	}
	pt, err := l.loginSealer.Open(followerLoginAAD(userID, show), sealed)
	if err != nil {
		return "", "", err
	}
	var login sealedLogin
	if err := json.Unmarshal(pt, &login); err != nil {
		return "", "", err
	}
	return login.User, login.Pass, nil
}

// feedFollowers answers the pairs of a show's followers who hear it now,
// in account order, and who holds it: any follower, one disabled for a
// while or without the podcast library's grant included, since they are
// back as they were. A follower with no address of its own follows by the
// show's.
func (l *Podcasts) feedFollowers(ctx context.Context, pod *model.Podcast) (pairs []feedPair, holder string, err error) {
	subs, err := l.db.SubscribersByShow(ctx, string(pod.PID))
	if err != nil {
		return nil, "", err
	}
	for _, s := range subs {
		if s.FeedHolder {
			holder = s.UserID
		}
	}
	subs, _ = l.listeners(ctx, subs)
	for _, s := range subs {
		user, pass, err := l.openFollowerLogin(s.UserID, s.ShowPID, s.FeedLogin)
		if err != nil {
			l.log.Warn("opening a follower's feed login", "show", string(pod.PID), "user", s.UserID, "err", err)
			continue
		}
		url := s.FeedURL
		if url == "" {
			url = pod.FeedURL
		}
		pairs = append(pairs, feedPair{userID: s.UserID, url: url, user: user, pass: pass})
	}
	return pairs, holder, nil
}

// storedPair is the address and login the show is fetched with now.
func (l *Podcasts) storedPair(ctx context.Context, pod *model.Podcast) feedPair {
	p := feedPair{url: pod.FeedURL, user: pod.AuthUser}
	if pod.AuthUser != "" {
		pass, err := l.feedSecret(ctx, pod.PID)
		p.pass, p.unread = pass, err != nil
	}
	return p
}

// storedAccessLapsed reports whether the show's last refreshes failed as
// a member's lapsed access does and no success has cleared them since.
func (l *Podcasts) storedAccessLapsed(ctx context.Context, show model.PID) bool {
	st, err := l.db.FeedStateFor(ctx, string(show))
	if err != nil {
		l.log.Warn("reading feed state", "show", string(show), "err", err)
		return false
	}
	return st.ConsecutiveFailures > 0 && lapsedReason(st.LastReason)
}

// takeLoginBehindChallenge puts a login on a public show whose feed went
// behind one at its address: only when the stored address, asked as
// stored, answers the challenge a login wall answers (401) now, and the
// show then syncs with the login. A show that answers as it is is synced;
// any other answer, or a login the sync refuses, leaves it as it was.
func (l *Podcasts) takeLoginBehindChallenge(ctx context.Context, pod *model.Podcast, user, pass string) (*model.Podcast, bool) {
	started := time.Now().UnixNano()
	res, err := l.lib.Podcasts().Sync(ctx, pod.PID)
	if err == nil {
		l.recordSyncSuccess(ctx, pod, started, res.EpisodesAdded)
		return pod, false
	}
	if !feedAtFault(ctx, err) || feedStatus(err) != http.StatusUnauthorized {
		return pod, false
	}
	to, added, err := l.moveShow(ctx, pod, feedPair{url: pod.FeedURL, user: user, pass: pass}, l.storedPair(ctx, pod), true)
	if err != nil {
		l.log.Info("putting a subscriber's login on a show failed", "show", string(pod.PID), "err", feedCause(err))
		return pod, false
	}
	l.markShowCredentialed(context.WithoutCancel(ctx), string(pod.PID))
	l.settleMove(ctx, to, started, added)
	return to, true
}

// feedStatus is the HTTP status a feed's fetch failed with, 0 for none.
func feedStatus(err error) int {
	if pe, ok := errors.AsType[*source.ProviderError](err); ok && pe.Status != 0 {
		return pe.Status
	}
	if m := httpStatusFragment.FindStringSubmatch(err.Error()); m != nil {
		code, _ := strconv.Atoi(m[1])
		return code
	}
	return 0
}

// storedAccessRefused reports whether the show's last refresh was refused
// and no success has cleared it since.
func (l *Podcasts) storedAccessRefused(ctx context.Context, show model.PID) bool {
	st, err := l.db.FeedStateFor(ctx, string(show))
	if err != nil {
		l.log.Warn("reading feed state", "show", string(show), "err", err)
		return false
	}
	return st.ConsecutiveFailures > 0 && st.LastReason == reasonHostRefused
}

// errOtherShow is a move whose feed answered as another show.
var errOtherShow = errors.New("the address answered as another show")

// moveShow fetches the show with pair: at its own address by putting the
// pair's login on it and syncing, put back to the stored one on failure
// when restore says so, and at another by moving it there with the pair's
// login. It answers the show as moved and how many episodes the fetch
// added. One fetch either way.
func (l *Podcasts) moveShow(ctx context.Context, pod *model.Podcast, pair, stored feedPair, restore bool) (*model.Podcast, int, error) {
	pc := l.lib.Podcasts()
	if sameFeedAddress(pair.url, pod.FeedURL) {
		relogin := pair.user != stored.user || pair.pass != stored.pass
		if relogin {
			if err := pc.SetAuth(ctx, pod.PID, pair.user, pair.pass); err != nil {
				return nil, 0, err
			}
		}
		res, err := pc.Sync(ctx, pod.PID)
		if err != nil {
			if relogin && restore && !stored.unread {
				if rerr := pc.SetAuth(context.WithoutCancel(ctx), pod.PID, stored.user, stored.pass); rerr != nil {
					l.log.Warn("restoring a show's feed login", "show", string(pod.PID), "err", rerr)
				}
			}
			return nil, 0, err
		}
		moved, err := pc.Get(ctx, pod.PID)
		if err != nil {
			moved = pod
		}
		return moved, res.EpisodesAdded, nil
	}
	started := time.Now().UnixNano()
	st := pod.SourceType
	if st == "" {
		st = model.SourceRSS
	}
	added, err := pc.AddSource(ctx, pair.url, st, podcast.AddOptions{User: pair.user, Pass: pair.pass, ReplaceAddress: true})
	if err != nil {
		return nil, 0, err
	}
	if added.PID != pod.PID {
		return nil, 0, errOtherShow
	}
	return added.Podcast, l.arrivedSince(ctx, pod.PID, started), nil
}

// arrivedSince counts the show's episodes the catalog created at or after
// since.
func (l *Podcasts) arrivedSince(ctx context.Context, show model.PID, since int64) int {
	eps, err := l.lib.Podcasts().Episodes(ctx, show, 0)
	if err != nil {
		l.log.Warn("listing episodes after a move", "show", string(show), "err", err)
		return 0
	}
	n := 0
	for _, ep := range eps {
		if ep.CreatedAt >= since {
			n++
		}
	}
	return n
}

// settleMove does what a move implies once it landed: the show, private
// as only a credentialed show moves, stays so whatever login it is left
// with, a login or secret address it took is marked, its failures are
// cleared as a successful sync clears them, the podping index forgets its
// old address, and what the move brought is handled as a sync's arrivals
// are.
func (l *Podcasts) settleMove(ctx context.Context, pod *model.Podcast, started int64, added int) {
	ctx = context.WithoutCancel(ctx)
	l.markShowPrivate(ctx, string(pod.PID))
	if pod.AuthUser != "" || addressCarriesSecret(pod.FeedURL) {
		l.markShowCredentialed(ctx, string(pod.PID))
	}
	now := time.Now().UnixNano()
	if err := l.db.RecordFeedSuccess(ctx, string(pod.PID), now); err != nil {
		l.log.Warn("recording feed success", "show", string(pod.PID), "err", err)
	}
	l.InvalidatePodpingFeeds()
	if added > 0 {
		l.handleArrivals(ctx, pod, started, added)
		if err := l.db.EnqueueRetention(ctx, string(pod.PID), now); err != nil {
			l.log.Warn("queuing retention", "show", string(pod.PID), "err", err)
		}
	}
}

// accessLapsed reports whether a feed's failure is what a member's lapsed
// or revoked access answers: a refusal, an address gone, or a page that is
// no feed, as a sign-in page is.
func accessLapsed(err error) bool {
	return lapsedReason(feedReason(err))
}

// lapsedReason is accessLapsed for a failure's reason code.
func lapsedReason(reason string) bool {
	switch reason {
	case reasonHostRefused, reasonHostMissing, reasonNotAFeed:
		return true
	}
	return false
}

// handOver tries the candidates in order, each once, until one fetches the
// show, which becomes its holder. It answers what that fetch added and the
// candidates it asked; a candidate answering as another show is passed
// over, and a failure that is no lapsed access, the host's trouble or this
// server's, stops it.
func (l *Podcasts) handOver(ctx context.Context, pod *model.Podcast, candidates []feedPair, stored feedPair, restore bool, started int64) (n int, moved bool, asked []feedPair) {
	for i, c := range candidates {
		asked = candidates[:i+1]
		to, added, merr := l.moveShow(ctx, pod, c, stored, restore)
		if errors.Is(merr, errOtherShow) {
			l.log.Warn("a follower's feed address answered as another show", "show", string(pod.PID), "user", c.userID)
			continue
		}
		if merr != nil {
			if !feedAtFault(ctx, merr) || !accessLapsed(merr) {
				return 0, false, asked
			}
			l.log.Info("handing a show to a follower's feed failed", "show", string(pod.PID), "user", c.userID,
				"reason", feedReason(merr), "cause", feedCause(merr))
			continue
		}
		// A candidate who left meanwhile holds nothing: the show is
		// unheld, and the next refresh hands it on.
		if ok, herr := l.db.SetFeedHolder(context.WithoutCancel(ctx), string(pod.PID), c.userID); herr != nil || !ok {
			l.log.Warn("recording a show's feed holder", "show", string(pod.PID), "user", c.userID, "err", herr)
		}
		l.log.Info("show handed to a follower's feed", "show", string(pod.PID), "user", c.userID)
		l.settleMove(ctx, to, started, added)
		return added, true, asked
	}
	return 0, false, asked
}

// sameFeedOrigin reports whether two addresses share an origin, an http
// address and its https form at the default ports counting as one, the
// rule a show's login goes by.
func sameFeedOrigin(a, b string) bool {
	ua, err := url.Parse(a)
	if err != nil {
		return false
	}
	ub, err := url.Parse(b)
	if err != nil {
		return false
	}
	if SameOrigin(ua, ub) {
		return true
	}
	// The https form of an http origin at the default port, either way.
	upgrade := func(u *url.URL) *url.URL {
		if strings.EqualFold(u.Scheme, "http") && originPort(u) == "80" {
			return &url.URL{Scheme: "https", Host: u.Hostname()}
		}
		return u
	}
	return SameOrigin(upgrade(ua), upgrade(ub))
}

// candidatePairs keeps the pairs at the stored address's origin, dropping
// those that would fetch as one before them, or as one of skip does: a
// show never moves to another host, which could serve any feed under its
// guid.
func candidatePairs(pairs []feedPair, storedURL string, skip ...feedPair) []feedPair {
	var out []feedPair
	for _, p := range pairs {
		if sameFeedOrigin(p.url, storedURL) && !slices.ContainsFunc(skip, p.same) && !slices.ContainsFunc(out, p.same) {
			out = append(out, p)
		}
	}
	return out
}

// takeOver decides what a subscribe that landed on a show already
// cataloged does with the caller's address and login. Only a credentialed
// show moves, and only on its host: onto the caller's pair at once when
// its stored access has lapsed, nobody following holds it, or the caller
// holds it and brings a new address (a member's reset link). The holder
// of a credentialed show giving a new login at its address puts it on
// the show (setLogin); a public show whose refresh was refused takes a
// login at its address as takeLoginBehindChallenge says, its giver holding
// it; anything else leaves the show as it is. holds says the caller holds it after; only a credentialed show
// has a holder.
func (l *Podcasts) takeOver(ctx context.Context, uc *UserCtx, rawURL string, st model.SourceType, opts podcast.AddOptions, pod *model.Podcast) (out *model.Podcast, setLogin, holds bool) {
	loginGiven := opts.User != "" || opts.Pass != ""
	sameAddr := sameFeedAddress(rawURL, pod.FeedURL)
	_, holder, err := l.feedFollowers(ctx, pod)
	if err != nil {
		l.log.Warn("listing subscribers", "show", string(pod.PID), "err", err)
		return pod, false, false
	}
	unheld, mine := holder == "", holder == uc.ID
	if pod.SourceType == model.SourceYouTube {
		// No member's access to hand over, so no holder.
		return pod, false, false
	}
	if sameAddr && !loginGiven {
		// The caller brings nothing the show lacks; it claims a show
		// nobody holds only by the secret in its stored address, which
		// the caller brought, and never while the show has a login, which
		// would be another's. A public show has no holder.
		return pod, false, unheld && pod.AuthUser == "" && addressCarriesSecret(pod.FeedURL)
	}
	credentialed := l.showCredentialed(ctx, pod)
	if sameFeedOrigin(rawURL, pod.FeedURL) && credentialed &&
		(unheld || (mine && !sameAddr) || l.storedAccessLapsed(ctx, pod.PID)) {
		started := time.Now().UnixNano()
		added, err := l.lib.Podcasts().AddSource(ctx, rawURL, st,
			podcast.AddOptions{User: opts.User, Pass: opts.Pass, ReplaceAddress: true})
		switch {
		case err != nil:
			l.log.Info("taking a show over at a subscriber's feed failed", "show", string(pod.PID), "err", feedCause(err))
		case added.PID != pod.PID:
			l.log.Warn("a subscriber's feed address answered as another show", "show", string(pod.PID))
		default:
			l.settleMove(ctx, added.Podcast, started, l.arrivedSince(ctx, pod.PID, started))
			return added.Podcast, false, true
		}
	}
	if sameAddr && loginGiven && !credentialed && l.storedAccessRefused(ctx, pod.PID) {
		if to, ok := l.takeLoginBehindChallenge(ctx, pod, opts.User, opts.Pass); ok {
			return to, false, true
		}
		return pod, false, false
	}
	// Otherwise a login lands by rotation only on a credentialed show its
	// holder gives it to.
	return pod, mine && sameAddr && loginGiven && credentialed, false
}

// handOverIfUnheld moves a credentialed show nobody following holds onto a
// follower's pair before it is synced, so a departed holder's address and
// login are not used again: their login is dropped first, and the address
// stays while no follower on the show's host can take it. A follower whose
// pair is the stored one, as it is then, is its heir instead: no move, and
// a sync that works makes them the holder. asked are the candidates
// fetched.
func (l *Podcasts) handOverIfUnheld(ctx context.Context, pod *model.Podcast, started int64) (n int, moved bool, asked []feedPair, heir string) {
	if pod.SourceType == model.SourceYouTube || !l.showCredentialed(ctx, pod) {
		return 0, false, nil, ""
	}
	pairs, holder, err := l.feedFollowers(ctx, pod)
	if err != nil {
		l.log.Warn("listing subscribers", "show", string(pod.PID), "err", err)
		return 0, false, nil, ""
	}
	if holder != "" {
		return 0, false, nil, ""
	}
	stored := l.storedPair(ctx, pod)
	if pod.AuthUser != "" && l.dropDepartedLogin(ctx, pod.PID) {
		stored.user, stored.pass, stored.unread = "", "", false
	}
	for _, p := range pairs {
		if p.same(stored) {
			return 0, false, nil, p.userID
		}
	}
	n, moved, asked = l.handOver(ctx, pod, candidatePairs(pairs, pod.FeedURL), stored, true, started)
	return n, moved, asked, ""
}

// dropDepartedLogin drops the show's stored login, which went with a holder
// who left, and reports whether it is gone.
func (l *Podcasts) dropDepartedLogin(ctx context.Context, show model.PID) bool {
	pc := l.lib.Podcasts()
	pod, err := pc.Get(ctx, show)
	if err == nil && pod.AuthUser == "" {
		return true
	}
	if err == nil {
		err = pc.SetAuth(ctx, show, "", "")
	}
	if err != nil {
		l.log.Warn("dropping a departed holder's feed login", "show", string(show), "err", err)
		return false
	}
	return true
}

// leaveHeldShow is a follower leaving a show, under the show's lock: leave
// removes their row (nil when it goes later, with their account) and says
// whether it was there, and a holder's stored login is dropped so no sync
// of any origin sends it again. The address stays for the next own
// refresh to hand on.
func (l *Podcasts) leaveHeldShow(ctx context.Context, show model.PID, userID string, leave func() (bool, error)) error {
	unlock, err := l.lockShow(ctx, show)
	if err != nil {
		return classify(err)
	}
	defer unlock()
	sub, err := l.db.SubscriptionFor(ctx, userID, string(show))
	if err != nil && !errors.Is(err, wdb.ErrNotFound) {
		return &Error{Kind: KindInternal, Err: err}
	}
	left, err := err == nil, nil
	if leave != nil {
		left, err = leave()
	}
	if left && sub.FeedHolder {
		l.dropDepartedLogin(context.WithoutCancel(ctx), show)
	}
	return err
}

// dropHeldLogins drops the stored login of every show the account holds,
// each under its show's lock, before an account deletion takes its rows.
func (l *Podcasts) dropHeldLogins(ctx context.Context, userID string) error {
	subs, err := l.db.SubscriptionsByUser(ctx, userID)
	if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	for _, s := range subs {
		if !s.FeedHolder {
			continue
		}
		if err := l.leaveHeldShow(ctx, model.PID(s.ShowPID), userID, nil); err != nil {
			return err
		}
	}
	return nil
}

// handOverOnFailure tries the followers' pairs once a sync with the
// stored one failed as lapsed access does, but for the stored pair itself,
// in either scheme, and those asked earlier in the refresh. The holder's
// own pair is tried when it is no longer the stored one: their new
// address, or their own login after the show's was dropped.
func (l *Podcasts) handOverOnFailure(ctx context.Context, pod *model.Podcast, started int64, failure error, asked []feedPair) (int, bool) {
	if pod.SourceType == model.SourceYouTube || !accessLapsed(failure) || !l.showCredentialed(ctx, pod) {
		return 0, false
	}
	// The pair the sync failed with, a departed holder's login dropped.
	if cur, err := l.lib.Podcasts().Get(ctx, pod.PID); err == nil {
		pod = cur
	}
	pairs, _, err := l.feedFollowers(ctx, pod)
	if err != nil {
		l.log.Warn("listing subscribers", "show", string(pod.PID), "err", err)
		return 0, false
	}
	stored := l.storedPair(ctx, pod)
	candidates := candidatePairs(pairs, pod.FeedURL, append([]feedPair{stored}, asked...)...)
	if len(candidates) == 0 {
		return 0, false
	}
	n, moved, _ := l.handOver(ctx, pod, candidates, stored, true, started)
	return n, moved
}

// showMoves serializes what can move a show, its refreshes and a
// subscribe that may take it over, per show.
type showMoves struct {
	mu    sync.Mutex
	shows map[model.PID]*showMove
}

type showMove struct {
	held chan struct{}
	// refs counts holders and waiters; the last one out drops the entry.
	refs int
}

// lockShow holds the show against other moves until the answered func
// runs, or answers ctx's error while it waits.
func (l *Podcasts) lockShow(ctx context.Context, show model.PID) (func(), error) {
	m := &l.moves
	m.mu.Lock()
	if m.shows == nil {
		m.shows = map[model.PID]*showMove{}
	}
	sm := m.shows[show]
	if sm == nil {
		sm = &showMove{held: make(chan struct{}, 1)}
		m.shows[show] = sm
	}
	sm.refs++
	m.mu.Unlock()
	leave := func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if sm.refs--; sm.refs == 0 {
			delete(m.shows, show)
		}
	}
	select {
	case sm.held <- struct{}{}:
	default:
		if testHookShowMoveWait != nil {
			testHookShowMoveWait(show)
		}
		select {
		case sm.held <- struct{}{}:
		case <-ctx.Done():
			leave()
			return nil, ctx.Err()
		}
	}
	return func() {
		<-sm.held
		leave()
	}, nil
}

// testHookShowMoveWait, nil outside tests, runs when a show's move has to
// wait for another.
var testHookShowMoveWait func(show model.PID)
