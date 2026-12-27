package waxtapsource

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	waxbin "github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/config"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/podcast"
	"github.com/colespringer/waxbin/source"
	"github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
	waxtap "github.com/colespringer/waxtap/v3"
)

// followed is a list the provider feeds into a real catalog as a show,
// polled as its uploads change.
type followed struct {
	t    *testing.T
	f    *fakeTap
	p    *Provider
	lib  *waxbin.Library
	show model.PID

	store *db.DB
	clock *time.Time
	held  syncsource.HeldEpisodes
	// older is what the last poll told of as older than the show's follow.
	older []string
}

const followedURL = "https://www.youtube.com/@example"

func follow(t *testing.T, f *fakeTap) *followed { return followUpTo(t, f, syncsource.MaxListed) }

// followUpTo is follow by a server whose listings go maxItems far.
func followUpTo(t *testing.T, f *fakeTap, maxItems int) *followed {
	t.Helper()
	return followWith(t, f, maxItems, true)
}

// followAt is follow with the clock at at.
func followAt(t *testing.T, f *fakeTap, at time.Time) *followed {
	f.followedAt = at
	return follow(t, f)
}

func followWith(t *testing.T, f *fakeTap, maxItems int, asks bool) *followed {
	t.Helper()
	// No pictures, so the catalog has none to fetch.
	for _, v := range f.infos {
		v.Thumbnails = nil
	}
	p, store, clock := pendingProvider(t, f, nil)
	p.cfg.MaxItems = maxItems
	if at := f.followedAt; !at.IsZero() {
		*clock = at
	}
	if f.ages != nil {
		f.ages.youtube, f.ages.server = func() time.Time { return *clock }, func() time.Time { return p.now() }
	}
	dir := t.TempDir()
	lib, err := waxbin.Open(context.Background(), waxbin.Options{
		DBPath:          filepath.Join(dir, "waxbin.db"),
		Podcasts:        config.PodcastConfig{Dir: filepath.Join(dir, "podcasts")},
		SourceProviders: []source.Provider{p},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.Close() })
	s := &followed{t: t, f: f, p: p, lib: lib, store: store, clock: clock}
	s.held = func(ctx context.Context, identityKey string) (*syncsource.HeldShow, error) {
		shows, err := lib.Podcasts().List(ctx)
		if err != nil || len(shows) == 0 {
			return nil, err
		}
		if shows[0].IdentityKey != identityKey {
			t.Errorf("asked about %s, want %s", identityKey, shows[0].IdentityKey)
		}
		held := map[string]syncsource.HeldEpisode{}
		for _, ep := range s.episodes() {
			h := syncsource.HeldEpisode{
				Title:       ep.Title,
				Description: ep.Description,
				ImageURL:    ep.ImageURL,
				Duration:    time.Duration(ep.DurationMS) * time.Millisecond,
			}
			if ep.PubDateNS != 0 {
				h.Published = time.Unix(0, ep.PubDateNS)
			}
			held[ep.GUID] = h
		}
		return &syncsource.HeldShow{Episodes: held, LastModified: shows[0].LastModified}, nil
	}
	if asks {
		p.AskCatalog(s.held)
	}
	s.add(followedURL)
	return s
}

// followBefore is follow by a server from before listings went past 200 and
// said how far they had gone, upgraded since.
func followBefore(t *testing.T, f *fakeTap) *followed {
	t.Helper()
	s := followWith(t, f, 200, false)
	s.p.cfg.MaxItems = syncsource.MaxListed
	s.p.AskCatalog(s.held)
	return s
}

// restart forgets what the provider only keeps for as long as the server runs.
func (s *followed) restart() {
	s.p.asked.Clear()
	s.p.ageless.Clear()
}

func (s *followed) add(url string) {
	s.t.Helper()
	added, err := s.lib.Podcasts().AddSource(context.Background(), url, model.SourceYouTube, podcast.AddOptions{})
	if err != nil {
		s.t.Fatal(err)
	}
	s.show = added.PID
}

// poll syncs the show, an hour after what came before.
func (s *followed) poll() {
	s.t.Helper()
	s.older = nil
	*s.clock = s.clock.Add(time.Hour)
	ctx := syncsource.WithBacklog(context.Background(), func(guid string) { s.older = append(s.older, guid) })
	if _, err := s.lib.Podcasts().Sync(ctx, s.show); err != nil {
		s.t.Fatal(err)
	}
}

// pollInVain is a poll whose sync fails once the source has answered, with
// what it answered.
func (s *followed) pollInVain() *source.Enumeration {
	s.t.Helper()
	*s.clock = s.clock.Add(time.Hour)
	enum, err := s.p.Enumerate(context.Background(), s.nextRequest())
	if err != nil {
		s.t.Fatal(err)
	}
	return enum
}

// nextRequest is what the catalog asks the source at the next poll.
func (s *followed) nextRequest() source.Request {
	s.t.Helper()
	shows, err := s.lib.Podcasts().List(context.Background())
	if err != nil {
		s.t.Fatal(err)
	}
	return source.Request{URL: followedURL, ETag: shows[0].ETag, LastModified: shows[0].LastModified}
}

func (s *followed) episodes() []*model.Episode {
	s.t.Helper()
	eps, err := s.lib.Podcasts().Episodes(context.Background(), s.show, 0)
	if err != nil {
		s.t.Fatal(err)
	}
	return eps
}

// guids lists the show's episodes, sorted.
func (s *followed) guids() []string {
	s.t.Helper()
	var out []string
	for _, ep := range s.episodes() {
		out = append(out, ep.GUID)
	}
	slices.Sort(out)
	return out
}

// check says the show has the episodes numbered want, all looked up.
func (s *followed) check(when string, want ...int) {
	s.t.Helper()
	var got, ids []string
	for _, ep := range s.episodes() {
		got = append(got, ep.GUID)
		if ep.Description != "description "+ep.GUID || ep.PubDateNS == 0 {
			s.t.Errorf("%s: %s reads %q, dated %d; want what its lookup said", when, ep.GUID, ep.Description, ep.PubDateNS)
		}
	}
	for _, n := range want {
		ids = append(ids, vid(n))
	}
	slices.Sort(got)
	slices.Sort(ids)
	if !slices.Equal(got, ids) {
		s.t.Errorf("%s: episodes %v, want %v", when, got, ids)
	}
}

// numbers is from to to, without.
func numbers(from, to int, without ...int) []int {
	var out []int
	for n := from; n <= to; n++ {
		if !slices.Contains(without, n) {
			out = append(out, n)
		}
	}
	return out
}

// descending is numbers from the last to the first.
func descending(from, to int, without ...int) []int {
	out := numbers(to, from, without...)
	slices.Reverse(out)
	return out
}

// Listed from the top again, a channel looks up its newest uploads alone.
// What the catalog holds of the rest stays as it is, and what an earlier
// poll passed over stays out.
func TestAChannelListedAgainKeepsItsEpisodes(t *testing.T) {
	const membersOnly = 3
	f := channelFake(40)
	f.infoErrs = map[string]error{vid(membersOnly): waxtap.ErrMembersOnly}
	all := f.playlist.Entries
	f.playlist.Entries = all[20:]
	s := follow(t, f)
	f.playlist.Entries = all
	s.poll()
	s.check("polled", numbers(1, 40, membersOnly)...)

	for _, address := range []string{"https://www.youtube.com/channel/UCexample0123456789abcd", followedURL} {
		s.add(address)
		s.check("followed again at "+address, numbers(1, 40, membersOnly)...)
		s.poll()
		s.check("polled after that", numbers(1, 40, membersOnly)...)
	}

	f.playlist.Entries = all[1:]
	s.poll()
	s.check("polled with its newest taken down", numbers(1, 40, membersOnly)...)
}

// More uploads than one listing looks up are cataloged all the same.
func TestAChannelsBusyWeekIsCatalogedWhole(t *testing.T) {
	f := channelFake(40)
	all := f.playlist.Entries
	f.playlist.Entries = all[35:]
	s := follow(t, f)
	f.playlist.Entries = all
	s.poll()
	if n := len(s.episodes()); n != 40 {
		t.Errorf("after 35 uploads the show has %d episodes, want 40", n)
	}
}

// playlistFake is channelFake as a playlist, holding the videos numbered
// in arrange's order.
func playlistFake(n int, order ...int) (f *fakeTap, arrange func(order ...int)) {
	f = channelFake(n)
	f.playlist.ID = "PLexample0123456789abcd"
	uploads := f.playlist.Entries
	arrange = func(order ...int) {
		f.playlist.Entries = nil
		for i, v := range order {
			e := uploads[n-v]
			e.Index = i
			f.playlist.Entries = append(f.playlist.Entries, e)
		}
	}
	arrange(order...)
	return f, arrange
}

// A playlist grows at its end, where its new videos are found, as many a
// poll as a listing looks up; one that will not download is passed over.
func TestAPlaylistIsFollowedAtItsEnd(t *testing.T) {
	f, arrange := playlistFake(47, numbers(1, 3)...)
	s := follow(t, f)
	s.check("followed", numbers(1, 3)...)
	s.poll()
	s.check("polled unchanged", numbers(1, 3)...)

	arrange(numbers(1, 4)...)
	s.poll()
	s.check("one more", numbers(1, 4)...)

	f.infoErrs = map[string]error{vid(5): waxtap.ErrMembersOnly}
	arrange(numbers(1, 45)...)
	s.poll()
	s.check("41 more", numbers(1, 4+enrichLimit, 5)...)
	s.poll()
	s.check("41 more, polled again", numbers(1, 45, 5)...)

	// One refused at the very end is not asked about again.
	f.infoErrs[vid(46)] = waxtap.ErrMembersOnly
	arrange(numbers(1, 46)...)
	s.poll()
	asked := len(f.infoCalls)
	s.poll()
	if n := len(f.infoCalls) - asked; n != 0 {
		t.Errorf("a poll with nothing new cost %d lookups", n)
	}
	arrange(numbers(1, 47)...)
	s.poll()
	s.check("one more past the refused one", numbers(1, 47, 5, 46)...)
	if s.older != nil {
		t.Errorf("a new video was told of as older: %v", s.older)
	}
}

// A playlist's owner moves videos about, and the new ones among them are
// found wherever they are, looked up.
func TestAPlaylistIsFollowedInAnyOrder(t *testing.T) {
	for _, c := range []struct {
		name  string
		of    int
		first []int
		then  [][]int
	}{
		{"an old one moved to the end, past a new one", 12, numbers(1, 10),
			[][]int{append(numbers(1, 11, 5), 5), append(append(numbers(1, 11, 5), 5), 12)}},
		{"an old one moved to the top, above more new ones than a listing looks up", 40, descending(10, 1),
			[][]int{append([]int{5}, descending(40, 1, 5)...)}},
		{"one added in the middle", 30, numbers(1, 29),
			[][]int{append(append(numbers(1, 9), 30), numbers(10, 29)...)}},
		{"more new ones at its top than a listing looks up", 40, descending(5, 1),
			[][]int{descending(40, 1)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, arrange := playlistFake(c.of, c.first...)
			// Followed a video at a time, so each is looked up.
			arrange(c.first[0])
			s := follow(t, f)
			arrange(c.first...)
			for range len(c.first)/enrichLimit + 1 {
				s.poll()
			}
			s.check("followed", c.first...)
			for _, order := range c.then {
				arrange(order...)
				s.poll()
				s.check("moved about", order...)
			}
		})
	}
}

// One video twice in a playlist is one episode, as its first lookup says,
// and two entries to a read that downloads the list.
func TestAVideoTwiceInAPlaylistKeepsItsDetails(t *testing.T) {
	order := append(numbers(1, enrichLimit), 3)
	f, _ := playlistFake(30, order...)
	follow(t, f).check("followed", numbers(1, enrichLimit)...)

	once, err := testProvider(t, f, nil).EnumerateOnce(t.Context(), source.Request{URL: followedURL}, syncsource.EnumerateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(once.Feed.Episodes); n != len(order) {
		t.Errorf("read once the playlist has %d entries, want %d", n, len(order))
	}
}

// A playlist none of whose first videos would download is followed all the
// same.
func TestAPlaylistOfRefusedVideosIsFollowed(t *testing.T) {
	f, arrange := playlistFake(4, 1)
	f.infoErrs = map[string]error{vid(1): waxtap.ErrMembersOnly}
	s := follow(t, f)
	s.check("followed")
	arrange(numbers(1, 4)...)
	s.poll()
	s.check("three more", numbers(2, 4)...)
}

// Of the videos a poll finds in a playlist the newest lends the show its
// picture, and none that is older than what the show has.
func TestAPlaylistsPictureIsItsNewestVideos(t *testing.T) {
	f, arrange := playlistFake(9, numbers(1, 3)...)
	p, _, _ := pendingProvider(t, f, nil)
	held := map[string]syncsource.HeldEpisode{}
	p.AskCatalog(func(context.Context, string) (*syncsource.HeldShow, error) {
		return &syncsource.HeldShow{Episodes: held, LastModified: strconv.Itoa(syncsource.MaxListed)}, nil
	})
	last := source.Request{URL: followedURL, ETag: vid(1), LastModified: strconv.Itoa(syncsource.MaxListed)}
	poll := func() *model.Feed {
		t.Helper()
		enum, err := p.Enumerate(t.Context(), last)
		if err != nil {
			t.Fatal(err)
		}
		last.ETag, last.LastModified = enum.ETag, enum.LastModified
		if enum.Feed == nil {
			t.Fatal("the poll found nothing")
		}
		for _, ep := range enum.Feed.Episodes {
			held[ep.GUID] = syncsource.HeldEpisode{Published: time.Unix(0, ep.PubDateNS)}
		}
		return enum.Feed
	}
	for n := range 3 {
		held[vid(n+1)] = syncsource.HeldEpisode{Published: f.infos[vid(n+1)].PublishDate}
	}
	arrange(numbers(1, 8)...)
	if got := poll(); len(got.Episodes) != 5 || got.ImageURL != coverOf(vid(8)) {
		t.Errorf("five new ones lend %q, %d episodes; want the newest's, %q", got.ImageURL, len(got.Episodes), coverOf(vid(8)))
	}
	f.infos[vid(9)].PublishDate = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	arrange(numbers(1, 9)...)
	if got := poll(); len(got.Episodes) != 1 || got.ImageURL != "" {
		t.Errorf("an old video added lends %q, %d episodes; want no picture", got.ImageURL, len(got.Episodes))
	}
}

// A page of the playlist that does not read costs the poll nothing else.
func TestAPlaylistWhoseEndDoesNotReadIsPolled(t *testing.T) {
	f, arrange := playlistFake(4, numbers(1, 3)...)
	s := follow(t, f)
	arrange(numbers(1, 4)...)
	f.pageErr, f.pageAt = errors.New("a page that does not parse"), 2
	s.poll()
	s.check("with a page unread", numbers(1, 3)...)
	f.pageErr = nil
	s.poll()
	s.check("read again", numbers(1, 4)...)
}

// A channel is newest first: its poll lists it once.
func TestAChannelsPollListsItOnce(t *testing.T) {
	f := channelFake(3)
	s := follow(t, f)
	listed := len(f.enumURLs)
	s.poll()
	if n := len(f.enumURLs) - listed; n != 1 {
		t.Errorf("a poll listed the channel %d times, want once", n)
	}
}

// A show followed when a listing went less far gets the rest of its list
// once, by title and length, told of as older; what is new in the same poll
// is not.
func TestAShowGetsTheRestOfItsListOnce(t *testing.T) {
	const cap = 12
	channel := func() (*fakeTap, func(...int)) {
		f, arrange := playlistFake(60)
		f.playlist.ID = examplePlaylist
		return f, arrange
	}
	playlist := func() (*fakeTap, func(...int)) { return playlistFake(60) }
	for _, c := range []struct {
		name  string
		list  func() (*fakeTap, func(...int))
		reads int   // listings of a poll once it has the rest
		first []int // as followed
		then  []int // as polled
		new   []int // of those, the new ones
		out   []int // refused, and passed over still
	}{
		{"a channel", channel, 1, descending(50, 1), descending(52, 1), []int{51, 52}, []int{45}},
		{"a playlist newest first", playlist, 2, descending(50, 1), descending(52, 1), []int{51, 52}, []int{45}},
		{"a playlist oldest first", playlist, 2, numbers(1, 50), numbers(1, 50), nil, []int{5}},
		{"a playlist with a video it holds moved to the end", playlist, 2, numbers(1, 50), append(numbers(1, 50, 3), 3), nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, arrange := c.list()
			f.infoErrs = map[string]error{}
			for _, n := range c.out {
				f.infoErrs[vid(n)] = waxtap.ErrMembersOnly
			}
			arrange(c.first...)
			s := followUpTo(t, f, cap)
			held := s.guids()
			if len(held) != cap-len(c.out) {
				t.Fatalf("followed with %d episodes, want %d", len(held), cap-len(c.out))
			}

			s.p.cfg.MaxItems = syncsource.MaxListed
			arrange(c.then...)
			s.poll()
			var want, older []string
			for _, n := range c.then {
				if slices.Contains(c.out, n) {
					continue
				}
				want = append(want, vid(n))
				if !slices.Contains(held, vid(n)) && !slices.Contains(c.new, n) {
					older = append(older, vid(n))
				}
			}
			slices.Sort(want)
			if got := s.guids(); !slices.Equal(got, want) {
				t.Errorf("polled the show has %v, want %v", got, want)
			}
			slices.Sort(older)
			slices.Sort(s.older)
			if !slices.Equal(s.older, older) {
				t.Errorf("told of as older: %v, want %v", s.older, older)
			}
			for _, ep := range s.episodes() {
				if bare := ep.Description == ""; bare != slices.Contains(older, ep.GUID) || ep.Title == "" || ep.DurationMS == 0 {
					t.Errorf("%s reads %q, titled %q, %d ms", ep.GUID, ep.Description, ep.Title, ep.DurationMS)
				}
			}

			asked, read := len(f.infoCalls), len(f.enumURLs)
			s.poll()
			if n := len(f.infoCalls) - asked; n != 0 || s.older != nil || len(s.guids()) != len(want) {
				t.Errorf("polled again: %d lookups, older %v, %d episodes; want none, none and %d", n, s.older, len(s.guids()), len(want))
			}
			if n := len(f.enumURLs) - read; n != c.reads {
				t.Errorf("polled again the list was read %d times, want %d", n, c.reads)
			}
		})
	}
}

// Uploads a channel's polls passed over stay out as it gets the rest of its
// list, more of them than a listing looks up included.
func TestAChannelsPassedOverUploadsStayOut(t *testing.T) {
	f, arrange := playlistFake(60)
	f.playlist.ID = examplePlaylist
	f.infoErrs = map[string]error{}
	arrange(descending(30, 1)...)
	s := followUpTo(t, f, 20)
	// Two weeks of fifteen uploads, all but one for members.
	for _, top := range []int{45, 60} {
		for n := top - 13; n <= top; n++ {
			f.infoErrs[vid(n)] = waxtap.ErrMembersOnly
		}
		arrange(descending(top, 1)...)
		s.poll()
	}
	s.p.cfg.MaxItems = syncsource.MaxListed
	s.poll()
	var want []string
	for _, n := range append(numbers(1, 31), 46) {
		want = append(want, vid(n))
	}
	if got := s.guids(); !slices.Equal(got, want) {
		t.Errorf("the show has %v, want %v", got, want)
	}
}

// The rest of a list that does not read is asked for again, and costs the
// poll nothing else.
func TestAListThatDoesNotReadToItsEndIsReadLater(t *testing.T) {
	f, arrange := playlistFake(40)
	f.playlist.ID = examplePlaylist
	arrange(descending(39, 1)...)
	s := followUpTo(t, f, 10)
	s.p.cfg.MaxItems = syncsource.MaxListed
	arrange(descending(40, 1)...)
	f.pageErr, f.pageAt = errors.New("a page that does not parse"), 20
	s.poll()
	if n := len(s.guids()); n != 11 {
		t.Errorf("with a page unread the show has %d episodes, want the 10 it had and the new one", n)
	}
	f.pageErr = nil
	s.poll()
	if n := len(s.guids()); n != 40 || len(s.older) != 29 {
		t.Errorf("read again the show has %d episodes, %d told of as older; want 40 and 29", n, len(s.older))
	}
}

// A second follower's add reads the list from its top without telling what
// is older, and leaves that to the next poll.
func TestASecondFollowLeavesTheRestToThePoll(t *testing.T) {
	f, arrange := playlistFake(40)
	f.playlist.ID = examplePlaylist
	arrange(descending(40, 1)...)
	s := followUpTo(t, f, 10)
	s.p.cfg.MaxItems = syncsource.MaxListed
	s.add(followedURL)
	s.poll()
	if n := len(s.guids()); n != 40 || len(s.older) != 30-(enrichLimit-10) {
		t.Errorf("the show has %d episodes, %d told of as older; want 40 and those the add did not look up", n, len(s.older))
	}
}

// What comes into view at the end of a playlist its last listing cut, as
// videos before it are taken out, was there all along and is no news, whether
// the list is cut still or not. What is added to one read whole is news, as
// far as a listing goes.
func TestThePartOfAPlaylistPastTheCapIsNoNews(t *testing.T) {
	const cap = 20
	for _, c := range []struct {
		name  string
		first []int
		polls []struct {
			list       []int
			new, older []int
		}
	}{
		{"cut as it was followed", descending(30, 1), []struct {
			list       []int
			new, older []int
		}{
			{list: descending(30, 1, 25, 26), older: []int{9, 10}},
			{list: descending(30, 1, numbers(15, 28)...), older: numbers(1, 8)},
			{list: append(descending(30, 1, numbers(15, 28)...), 31, 32), new: []int{31, 32}},
		}},
		{"cut later, at what it had", numbers(1, 20), []struct {
			list       []int
			new, older []int
		}{
			{list: numbers(1, 23)},
			{list: numbers(1, 23, 5, 6, 7), older: []int{21, 22, 23}},
		}},
		{"cut later", numbers(1, 18), []struct {
			list       []int
			new, older []int
		}{
			{list: numbers(1, 23), new: []int{19, 20}},
			{list: numbers(1, 23, 5, 6, 7), older: []int{21, 22, 23}},
			{list: numbers(1, 24, 5, 6, 7, 8), new: []int{24}},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, arrange := playlistFake(40)
			arrange(c.first...)
			s := followUpTo(t, f, cap)
			has := s.guids()
			for i, poll := range c.polls {
				arrange(poll.list...)
				s.poll()
				var older []string
				for _, n := range poll.older {
					older = append(older, vid(n))
				}
				slices.Sort(s.older)
				if !slices.Equal(s.older, older) {
					t.Errorf("poll %d told %v as older, want %v", i+1, s.older, older)
				}
				for _, n := range append(poll.new, poll.older...) {
					has = append(has, vid(n))
				}
				slices.Sort(has)
				if got := s.guids(); !slices.Equal(got, has) {
					t.Errorf("poll %d left the show with %v, want %v", i+1, got, has)
				}
			}
		})
	}
}

// An owner can put a playlist in another order, which has what was past the cap
// come into view anywhere in it. That was in the list all along, however few
// or many they are.
func TestAPlaylistPutInAnotherOrderIsNoNews(t *testing.T) {
	const cap = 60
	for _, n := range []int{61, 70, 100, 113, 200} {
		f, arrange := playlistFake(n + 2)
		arrange(descending(n, 1)...)
		s := followUpTo(t, f, cap)
		has := s.guids()
		poll := func(when string, news ...int) {
			t.Helper()
			before := s.guids()
			s.poll()
			var got []string
			for _, id := range s.guids() {
				if !slices.Contains(before, id) && !slices.Contains(s.older, id) {
					got = append(got, id)
				}
			}
			var want []string
			for _, v := range news {
				want = append(want, vid(v))
			}
			if !slices.Equal(got, want) {
				t.Errorf("%d videos, %s: %v came as new, want %v", n, when, got, want)
			}
		}
		arrange(numbers(1, n)...)
		poll("turned round")
		for v := 1; v <= cap; v++ {
			if !slices.Contains(has, vid(v)) {
				has = append(has, vid(v))
			}
		}
		slices.Sort(has)
		if got := s.guids(); !slices.Equal(got, has) {
			t.Errorf("%d videos, turned round: the show has %d, want what it had and all in view, %d", n, len(got), len(has))
		}
		poll("polled again")
		arrange(append([]int{n + 1}, numbers(1, n)...)...)
		poll("one added on top", n+1)
		// One moved by hand is no other order.
		arrange(append([]int{n + 2, 54, n + 1}, numbers(1, n, 54)...)...)
		poll("one moved and one added", n+2)
	}
}

// The same where the poll that finds it cannot read the list a second time,
// be the list so long that its first is out of view or just at its end.
func TestAPlaylistPutInAnotherOrderAsAReadFailsIsNoNews(t *testing.T) {
	for _, n := range []int{101, 300} {
		f, arrange := playlistFake(n)
		arrange(numbers(1, n)...)
		s := followUpTo(t, f, 100)
		arrange(descending(n, 1)...)
		for _, failed := range []error{errors.New("connection reset"), nil} {
			f.listErr = failed
			has := s.guids()
			s.poll()
			for _, id := range s.guids() {
				if !slices.Contains(has, id) && !slices.Contains(s.older, id) {
					t.Errorf("%d videos, the read failing (%v): %s came as new", n, failed, id)
				}
			}
		}
		if got := len(s.guids()); got != min(n, 200) {
			t.Errorf("%d videos: the show has %d episodes, want what it had and all in view, %d", n, got, min(n, 200))
		}
	}
}

// Put in another order, a playlist can have videos past the cap that the show
// has from before. One that comes into view makes no news of those over it.
// What a long playlist's last listing had tells where that ended, and an order
// its owner has changed from one or two videos moved, added or taken out.
func TestAListingIsComparedWithTheLast(t *testing.T) {
	const reach = 100
	shuffled := numbers(1, 150)
	rand.New(rand.NewPCG(1, 1)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	for _, c := range []struct {
		name   string
		now    []int
		end    int // the video
		turned bool
	}{
		{"as it was", numbers(1, 100), 100, false},
		{"some taken out", append(numbers(11, 100), numbers(101, 110)...), 100, false},
		{"its last ones taken out", append(numbers(1, 80), numbers(101, 120)...), 80, false},
		{"40 added on top", append(numbers(201, 240), numbers(1, 60)...), 60, false},
		{"the last moved to the top", append([]int{100}, append(numbers(1, 98), 101)...), 98, false},
		{"the first moved to the end", append(numbers(2, 100), 1), 100, false},
		{"the last one's first place taken out, its second come into view", append(append(numbers(31, 99), numbers(101, 130)...), 100), 99, false},
		{"and two such", append(append(append(numbers(31, 98), numbers(101, 115)...), 99), append(numbers(116, 130), 100)...), 98, false},
		{"turned round", descending(150, 51), 0, true},
		{"turned round, none of it left", descending(300, 201), 0, true},
		{"in no order", shuffled[:reach], 0, true},
		{"two added, the poll listing no more", []int{201, 202}, 0, false},
		{"a few left, turned round", []int{50, 40, 30, 20, 10, 5}, 0, true},
	} {
		entries := func(videos []int) (out []waxtap.PlaylistEntry) {
			for _, v := range videos {
				out = append(out, waxtap.PlaylistEntry{VideoID: vid(v)})
			}
			return out
		}
		m := mark{reach: reach}
		for _, e := range entries(numbers(1, reach)) {
			m.videos = append(m.videos, e.VideoID)
		}
		end, turned := markOf(m.String()).since(entries(c.now))
		if turned != c.turned {
			t.Errorf("%s: in another order is %v, want %v", c.name, turned, c.turned)
		}
		if !c.turned && c.end > 0 && (end < 0 || c.now[end] != c.end) {
			t.Errorf("%s: the last listing ended at %d of %v, want at %d", c.name, end, c.now, c.end)
		}
	}
}

// An owner who has a long list sorted another way has put it in another order,
// though most videos keep theirs: here from newest published to newest added,
// some having been added long after they came out.
func TestAPlaylistSortedAnotherWayIsNoNews(t *testing.T) {
	for _, late := range []int{5, 30} { // in a hundred
		const n = 1500
		r := rand.New(rand.NewPCG(3, uint64(late)))
		f, arrange := playlistFake(n)
		added := make([]float64, n+1) // numbered as published
		for v := 1; v <= n; v++ {
			added[v] = float64(v)
			if r.IntN(100) < late {
				added[v] += r.Float64() * float64(n-v)
			}
		}
		byAdded := numbers(1, n)
		slices.SortFunc(byAdded, func(a, b int) int { return cmp.Compare(added[b], added[a]) })
		arrange(descending(n, 1)...)
		s := followUpTo(t, f, syncsource.MaxListed)
		arrange(byAdded...)
		for range 4 {
			before := s.guids()
			s.poll()
			for _, id := range s.guids() {
				if !slices.Contains(before, id) && !slices.Contains(s.older, id) {
					t.Fatalf("with %d in a hundred added late %s came as new", late, id)
				}
			}
		}
	}
}

// A read that fails as a few are moved to the top says nothing of the order:
// the poll's own listing ends at the last video it saw.
func TestAFewMovedToTheTopAsAReadFailsLeaveNewsNews(t *testing.T) {
	f, arrange := playlistFake(161)
	arrange(numbers(1, 160)...)
	s := followUpTo(t, f, 100)
	arrange(append([]int{161, 90, 60, 30}, numbers(1, 160, 30, 60, 90)...)...)
	f.listErr = errors.New("connection reset")
	s.poll()
	if !slices.Contains(s.guids(), vid(161)) || len(s.older) != 0 {
		t.Errorf("the added one in the show: %v, told as older: %v; want it there as news", slices.Contains(s.guids(), vid(161)), s.older)
	}
}

// A new video a throttled poll left for the next one is news then, wherever
// the list has it by then: the last listing saw it.
func TestOneThatWaitedIsNewsUnderTheEndToo(t *testing.T) {
	f, arrange := playlistFake(162)
	arrange(numbers(1, 160)...)
	s := followUpTo(t, f, 100)
	arrange(slices.Concat(numbers(1, 50), []int{161}, numbers(51, 160))...)
	f.infoErrs = map[string]error{vid(161): waxtap.ErrTemporarilyUnavailable}
	s.poll()
	if slices.Contains(s.guids(), vid(161)) {
		t.Fatal("put off, the added one is in the show already")
	}
	// All under it taken out, and one more added over it.
	f.infoErrs = nil
	arrange(slices.Concat(numbers(1, 50), []int{162, 161})...)
	s.poll()
	if !slices.Contains(s.guids(), vid(161)) || slices.Contains(s.older, vid(161)) {
		t.Errorf("the one that waited: in the show %v, told as older %v; want it as news", slices.Contains(s.guids(), vid(161)), slices.Contains(s.older, vid(161)))
	}
}

func TestWhatComesIntoViewOverOneTheShowHasIsNoNews(t *testing.T) {
	f, arrange := playlistFake(140)
	arrange(numbers(1, 130)...)
	s := followUpTo(t, f, 100)
	list := slices.Concat(descending(100, 21), numbers(101, 120), []int{121, 122, 1, 2, 123}, numbers(3, 20), numbers(124, 130))
	arrange(list...)
	s.poll()
	for _, v := range numbers(101, 120) {
		if !slices.Contains(s.guids(), vid(v)) || !slices.Contains(s.older, vid(v)) {
			t.Fatalf("in another order %d of the show's %d is not told as older", v, len(s.guids()))
		}
	}
	arrange(slices.Concat([]int{131}, slices.DeleteFunc(slices.Clone(list), func(v int) bool { return v >= 30 && v < 35 }))...)
	s.poll()
	slices.Sort(s.older)
	if want := []string{vid(121), vid(122)}; !slices.Equal(s.older, want) || !slices.Contains(s.guids(), vid(131)) {
		t.Errorf("with five taken out %v came as older, want %v, and the one added as new", s.older, want)
	}
}

// Long lists hold some videos twice. The second place of one the show has,
// come into view, does not make news of the old ones over it.
func TestAVideoTwiceInACutPlaylistMakesNoNews(t *testing.T) {
	f, arrange := playlistFake(160)
	arrange(slices.Concat(numbers(1, 103), []int{50}, numbers(104, 160))...)
	s := followUpTo(t, f, 100)
	arrange(slices.Concat(numbers(5, 103), []int{50}, numbers(104, 160))...)
	s.poll()
	slices.Sort(s.older)
	if want := []string{vid(101), vid(102), vid(103)}; !slices.Equal(s.older, want) || len(s.guids()) != 103 {
		t.Errorf("the show has %d episodes, told %v as older; want 103 and %v", len(s.guids()), s.older, want)
	}
}

// A new one the owner lists twice at once is new by its first place, and takes
// no other's lookup.
func TestANewVideoTwiceIsNewByItsFirstPlace(t *testing.T) {
	f, arrange := playlistFake(40)
	arrange(numbers(1, 30)...)
	s := followUpTo(t, f, 20)
	arrange(slices.Concat([]int{1, 40}, numbers(2, 21, 5, 6, 7, 8), []int{40}, numbers(22, 30))...)
	s.poll()
	slices.Sort(s.older)
	if want := []string{vid(21), vid(22)}; !slices.Equal(s.older, want) {
		t.Errorf("told %v as older, want %v", s.older, want)
	}
	s.check("polled", append(numbers(1, 22), 40)...)
}

// An old one YouTube gives no date stays without one, and lends the show no
// picture, where a new one would take the poll's.
func TestAnOldVideoWithoutADateIsNotTheNewest(t *testing.T) {
	f, arrange := playlistFake(130)
	arrange(numbers(1, 130)...)
	s := followUpTo(t, f, 100)
	f.infos[vid(101)].PublishDate = time.Time{}
	f.infos[vid(101)].Thumbnails = webLadder(vid(101))
	arrange(numbers(1, 130, 2)...)
	enum := s.pollInVain()
	if len(enum.Feed.Episodes) != 1 || enum.Feed.Episodes[0].GUID != vid(101) || enum.Feed.Episodes[0].PubDateNS != 0 || enum.Feed.ImageURL != "" {
		t.Errorf("the poll brings %+v with the picture %q, want 101 undated and none", enum.Feed.Episodes, enum.Feed.ImageURL)
	}
}

// Upgraded with a new video's lookup put off, a cut playlist is known for one
// all the same.
func TestACutPlaylistIsKnownForOneFromTheUpgradeOn(t *testing.T) {
	f, arrange := playlistFake(1300)
	arrange(numbers(1, 1200)...)
	s := followBefore(t, f)
	list := slices.Insert(numbers(1, 1200), 50, 1300)
	arrange(list...)
	f.infoErrs = map[string]error{vid(1300): waxtap.ErrTemporarilyUnavailable}
	s.poll()
	f.infoErrs = nil
	arrange(slices.Delete(list, 100, 105)...)
	s.poll()
	if len(s.older) != 5 || !slices.Contains(s.guids(), vid(1300)) || slices.Contains(s.older, vid(1300)) {
		t.Errorf("told %v as older, want the five that came into view and not the one added", s.older)
	}
}

// Nor do videos listed twice have a list read as put in another order.
func TestAPlaylistWithVideosTwiceTakesNewOnes(t *testing.T) {
	f, arrange := playlistFake(80)
	list := append(append(numbers(1, 40), descending(20, 1)...), numbers(41, 70)...)
	arrange(list...)
	s := followUpTo(t, f, 60)
	for _, added := range []int{79, 80} {
		list = append([]int{added}, list...)
		arrange(list...)
		s.poll()
		if s.older != nil || !slices.Contains(s.guids(), vid(added)) {
			t.Errorf("with %d added on top %v came as older, want it as new", added, s.older)
		}
	}
}

// Nor is one cleared out but for a few in another order: what is added to those
// is new.
func TestAPlaylistClearedOutTakesNewVideos(t *testing.T) {
	f, arrange := playlistFake(71)
	arrange(numbers(1, 70)...)
	s := followUpTo(t, f, 60)
	arrange(71, 2, 3, 4)
	s.poll()
	if got := s.guids(); len(got) != 61 || s.older != nil {
		t.Errorf("the show has %d episodes, %v told as older; want 61, the added one as new", len(got), s.older)
	}
}

// Turned round as the server is upgraded to one that reads further, a playlist
// brings no news either.
func TestAPlaylistTurnedRoundAtAnUpgradeIsNoNews(t *testing.T) {
	f, arrange := playlistFake(400)
	arrange(numbers(1, 400)...)
	s := followBefore(t, f)
	arrange(descending(400, 1)...)
	s.poll()
	if n := len(s.guids()); n != 400 || len(s.older) != 200 {
		t.Errorf("the show has %d episodes, %d told as older; want 400 and the 200 it was followed without", n, len(s.older))
	}
}

// What comes into view at the end of a cut playlist is looked up as a new
// video is, so that one YouTube refuses stays out, after a restart too. It is
// not held for later, which would bring it as news.
func TestTheEndOfACutPlaylistIsLookedUp(t *testing.T) {
	f, arrange := playlistFake(40)
	arrange(numbers(1, 30)...)
	s := followUpTo(t, f, 20)
	f.infoErrs = map[string]error{vid(21): waxtap.ErrMembersOnly, vid(22): waxtap.ErrLoginRequired}
	arrange(numbers(1, 30, 2, 3, 4, 5)...)
	want := append(numbers(1, 20), 23, 24)
	s.poll()
	s.check("polled", want...)
	if held, err := s.store.YouTubePending(t.Context(), f.playlist.ID, s.clock.UnixNano()); err != nil || len(held) != 0 {
		t.Errorf("held for later: %v (%v), want none", held, err)
	}
	asked := len(f.infoCalls)
	s.poll()
	if n := len(f.infoCalls) - asked; n != 0 {
		t.Errorf("polled again it looked up %d, want none", n)
	}
	s.p.asked.Clear()
	s.poll()
	s.check("after a restart", want...)
}

// A bot check at such a lookup is about the server's address and says
// nothing of the video, so that one is not passed over: it comes as it is
// listed, as one a throttled lookup put off does.
func TestTheEndOfACutPlaylistOutlastsABotCheck(t *testing.T) {
	f, arrange := playlistFake(40)
	arrange(numbers(1, 30)...)
	s := followUpTo(t, f, 20)
	f.infoErrs = map[string]error{vid(22): &waxtap.PlayabilityError{
		Status: "LOGIN_REQUIRED", Reason: "Sign in to confirm you\u2019re not a bot", Sentinel: waxtap.ErrLoginRequired}}
	arrange(numbers(1, 30, 2, 3, 4, 5)...)
	s.poll()
	var want []string
	for _, n := range numbers(1, 24) {
		want = append(want, vid(n))
	}
	got := s.guids()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("episodes %v, want %v with the bot-checked one among them", got, want)
	}
}

// What comes into view of a cut playlist comes at once, looked up or not, so
// that what is added next is new.
func TestTheEndOfACutPlaylistComesAtOnce(t *testing.T) {
	broken := errors.New("connection reset")
	for name, tc := range map[string]struct {
		putOff error
		top    []int // put off on top, which has the poll look up no more
		looked int
	}{
		"more than a poll looks up": {looked: enrichLimit},
		"lookups put off":           {putOff: waxtap.ErrTemporarilyUnavailable},
		"lookups put off on top":    {putOff: waxtap.ErrTemporarilyUnavailable, top: []int{140}},
		"lookups that fail":         {putOff: broken},
	} {
		t.Run(name, func(t *testing.T) {
			f, arrange := playlistFake(140)
			arrange(numbers(1, 130)...)
			s := followUpTo(t, f, 100)
			f.infoErrs = map[string]error{}
			for n := 101; n <= 140 && tc.putOff != nil; n++ {
				f.infoErrs[vid(n)] = tc.putOff
			}
			list := append(append(tc.top, 1), numbers(42, 130)...)
			arrange(list...)
			s.poll()
			described := 0
			for _, ep := range s.episodes() {
				if slices.Contains(s.older, ep.GUID) && ep.Description != "" {
					described++
				}
			}
			if len(s.older) != 30 || described != tc.looked {
				t.Errorf("%d came as older, %d of them looked up; want 30 and %d", len(s.older), described, tc.looked)
			}
			f.infoErrs = nil
			arrange(append(list, 131, 132)...)
			s.poll()
			if n := len(s.guids()); n != 132+len(tc.top) || s.older != nil {
				t.Errorf("with two added the show has %d, told %v as older; want all %d and none", n, s.older, 132+len(tc.top))
			}
		})
	}
}

// A channel that goes on past the cap is polled from its top alone, as any is.
func TestALongChannelIsPolledFromItsTop(t *testing.T) {
	f, arrange := playlistFake(31)
	f.playlist.ID = examplePlaylist
	arrange(descending(30, 1)...)
	s := followUpTo(t, f, 20)
	for _, top := range []int{30, 31} {
		arrange(descending(top, 1)...)
		lists := len(f.enumURLs)
		s.poll()
		if n := len(f.enumURLs) - lists; n != 1 {
			t.Errorf("a poll with %d on top read the list %d times, want once", top, n)
		}
	}
}

// New videos at the end of a playlist as it grows past the cap are new still
// to the poll that gets to them, after one that looks up others first or has
// its lookups put off.
func TestANewEndOfAPlaylistPastTheCapStaysNew(t *testing.T) {
	for name, tc := range map[string]struct {
		added  int
		onTop  bool  // one more is added on top
		putOff error // what the first poll's lookups say
		first  int   // of those added, in the show after that poll
	}{
		"more than a poll looks up": {added: 30, first: enrichLimit},
		"lookups put off":           {added: 5, putOff: waxtap.ErrTemporarilyUnavailable},
		"lookups put off on top":    {added: 5, onTop: true, putOff: waxtap.ErrTemporarilyUnavailable},
		"lookups that fail":         {added: 5, putOff: errors.New("connection reset")},
	} {
		t.Run(name, func(t *testing.T) {
			const had = 10
			f, arrange := playlistFake(60, numbers(1, had)...)
			var top []int
			if tc.onTop {
				top = []int{60}
			}
			s := followUpTo(t, f, len(top)+had+tc.added)
			arrange(append(top, numbers(1, had+tc.added+5)...)...)
			if tc.putOff != nil {
				f.infoErrs = map[string]error{}
				for n := had + 1; n <= 60; n++ {
					f.infoErrs[vid(n)] = tc.putOff
				}
			}
			s.poll()
			if n := len(s.guids()); n != had+tc.first || s.older != nil {
				t.Errorf("the first poll left %d episodes, told %v as older; want %d and none", n, s.older, had+tc.first)
			}
			f.infoErrs = nil
			s.poll()
			s.check("polled again", append(top, numbers(1, had+tc.added)...)...)
			if s.older != nil {
				t.Errorf("polled again it told %v as older, want none", s.older)
			}
			// The rest of the list was past the cap all along.
			arrange(append(top, numbers(1, had+tc.added+5, 2, 3, 4)...)...)
			s.poll()
			if len(s.older) != 3 {
				t.Errorf("with three taken out it told %v as older, want the three that came into view", s.older)
			}
		})
	}
}

// A channel's upload an earlier listing passed over stays out when it is the
// channel's oldest, as any other does.
func TestAChannelsOldestPassedOverUploadStaysOut(t *testing.T) {
	f := channelFake(6)
	f.infoErrs = map[string]error{vid(1): waxtap.ErrMembersOnly, vid(3): waxtap.ErrMembersOnly}
	s := followBefore(t, f)
	f.infoErrs = nil
	s.poll()
	s.check("polled", 2, 4, 5, 6)
}

// New videos of a playlist refused one and all are left out, and the log does
// not have the pass that asked about them kept.
func TestAPlaylistsRefusedVideosAreNotSaidToBeKept(t *testing.T) {
	f, arrange := playlistFake(8, numbers(1, 3)...)
	s := follow(t, f)
	var logs bytes.Buffer
	s.p.log = slog.New(slog.NewTextHandler(&logs, nil))
	f.infoErrs = map[string]error{}
	for n := 4; n < 4+wholesaleFloor; n++ {
		f.infoErrs[vid(n)] = waxtap.ErrMembersOnly
	}
	arrange(numbers(1, 8)...)
	s.poll()
	s.check("all refused", 1, 2, 3)
	if strings.Contains(logs.String(), "every youtube entry") {
		t.Errorf("the log says of what was left out:\n%s", logs.String())
	}
}

// A listing that fails on the server's own catalog, or on its own store,
// says that it did, which is nothing against the source.
func TestAFailureOfTheServersOwnIsSaidToBe(t *testing.T) {
	broken := errors.New("database is locked")
	local := func(t *testing.T, s *followed) error {
		t.Helper()
		_, err := s.p.Enumerate(t.Context(), s.nextRequest())
		if _, ok := errors.AsType[*syncsource.LocalError](err); !ok {
			t.Errorf("the listing failed with %v, want that it is the server's own", err)
		}
		return err
	}
	t.Run("the catalog's read", func(t *testing.T) {
		f, arrange := playlistFake(4, descending(3, 1)...)
		s := follow(t, f)
		s.p.AskCatalog(func(context.Context, string) (*syncsource.HeldShow, error) { return nil, broken })
		arrange(descending(4, 1)...)
		if err := local(t, s); !errors.Is(err, broken) {
			t.Errorf("the listing failed with %v, want the catalog's error in it", err)
		}
	})
	t.Run("the catalog's read for a held upload", func(t *testing.T) {
		f, arrange := playlistFake(4)
		f.playlist.ID = examplePlaylist
		arrange(descending(3, 1)...)
		s := follow(t, f)
		if err := s.store.RememberYouTubePending(t.Context(), examplePlaylist, []string{vid(4)}, s.clock.UnixNano()); err != nil {
			t.Fatal(err)
		}
		s.p.AskCatalog(func(context.Context, string) (*syncsource.HeldShow, error) { return nil, broken })
		local(t, s)
	})
	t.Run("the store of held uploads", func(t *testing.T) {
		f, arrange := playlistFake(45)
		f.playlist.ID = examplePlaylist
		arrange(descending(10, 1)...)
		s := follow(t, f)
		f.infoErrs = map[string]error{vid(21): waxtap.ErrLoginRequired}
		arrange(descending(45, 1)...)
		s.poll()
		// It answers now, and is held on for want of the list to place it in.
		f.infoErrs, f.listErr = nil, errors.New("connection reset")
		s.p.cfg.Pending = unwritablePending{s.store}
		local(t, s)
	})
}

// unwritablePending is a store of held uploads on a full disk.
type unwritablePending struct{ PendingLive }

func (unwritablePending) MarkYouTubePendingProbed(context.Context, string, string, int64) error {
	return errors.New("database or disk is full")
}

// One new video whose lookup fails for no reason of its own is asked about
// again, and the others come.
func TestAPlaylistVideoThatFailsInPassingIsAskedAgain(t *testing.T) {
	f, arrange := playlistFake(5, numbers(1, 3)...)
	s := follow(t, f)
	f.infoErrs = map[string]error{vid(4): errors.New("connection reset")}
	arrange(numbers(1, 5)...)
	s.poll()
	s.check("with one failing", 1, 2, 3, 5)
	f.infoErrs = nil
	s.poll()
	s.check("polled again", numbers(1, 5)...)
}

// A premiere anywhere in a playlist is an episode once it has aired.
func TestAPlaylistsPremiereArrivesOnceItAirs(t *testing.T) {
	f, arrange := playlistFake(4, numbers(1, 3)...)
	s := follow(t, f)
	arrange(numbers(1, 4)...)
	f.playlist.Entries[3].LiveStatus = waxtap.LiveUpcoming
	f.infoErrs = map[string]error{vid(4): waxtap.ErrLiveNotStarted}
	s.poll()
	s.check("upcoming", numbers(1, 3)...)
	f.playlist.Entries[3].LiveStatus = waxtap.LiveNone
	f.infoErrs, f.infoCalls = nil, nil
	s.poll()
	s.check("aired", numbers(1, 4)...)
	if !slices.Equal(f.infoCalls, []string{vid(4)}) {
		t.Errorf("lookups once it has aired: %v, want it once", f.infoCalls)
	}
	if got := heldFor(t, s); got != nil {
		s.poll()
		if got := heldFor(t, s); got != nil {
			t.Errorf("held still once it is an episode: %v", got)
		}
	}
}

// One that turns out to be for members is asked about once, and let go.
func TestAPlaylistsPremiereForMembersIsLetGo(t *testing.T) {
	f, arrange := playlistFake(4, numbers(1, 3)...)
	s := follow(t, f)
	arrange(numbers(1, 4)...)
	f.playlist.Entries[3].LiveStatus = waxtap.LiveUpcoming
	s.poll()
	f.playlist.Entries[3].LiveStatus = waxtap.LiveNone
	f.infoErrs, f.infoCalls = map[string]error{vid(4): waxtap.ErrMembersOnly}, nil
	s.poll()
	if !slices.Equal(f.infoCalls, []string{vid(4)}) {
		t.Errorf("lookups once it has aired: %v, want it once", f.infoCalls)
	}
	if got := heldFor(t, s); got != nil {
		t.Errorf("held still: %v", got)
	}
}

// A second follower's add reads a playlist from its top and says nothing of
// how far it was read before, which stands: what is added next is new.
func TestAPlaylistFollowedAgainKeepsGettingNewVideos(t *testing.T) {
	f, arrange := playlistFake(32, numbers(1, 30)...)
	s := follow(t, f)
	s.poll()
	arrange(numbers(1, 31)...)
	s.add(followedURL)
	s.poll()
	arrange(numbers(1, 32)...)
	s.poll()
	s.checkNew("followed again", 31, 32)
}

// A list no longer than the server read before it said how far was read
// whole, so what is added as the server is upgraded is new.
func TestAShortPlaylistHasNoBacklogAtTheUpgrade(t *testing.T) {
	f, arrange := playlistFake(40, numbers(1, 30)...)
	s := followBefore(t, f)
	// Five of them were being looked at by the version before.
	s.hold(31, 32, 33, 34, 35)
	arrange(numbers(1, 40)...)
	s.poll()
	s.checkNew("upgraded", numbers(31, 40)...)
}

// What the second look answers as a long list gets its rest keeps what its
// lookup said.
func TestAHeldVideoOfTheBacklogKeepsItsDetails(t *testing.T) {
	f, arrange := playlistFake(230)
	arrange(numbers(1, 230)...)
	s := followBefore(t, f)
	s.hold(210, 211)
	s.poll()
	if n := len(s.guids()); n != 230 {
		t.Fatalf("the show has %d episodes, want 230", n)
	}
	s.checkDetails("upgraded", 210, 211)
}

// Videos that will never download are asked about once, however many, and
// ones YouTube would not answer for keep none waiting that it would.
func TestAPlaylistsRefusedVideosAreAskedAboutOnce(t *testing.T) {
	f, arrange := playlistFake(60, numbers(1, 20)...)
	f.infoErrs = map[string]error{}
	for n := 1; n <= 8; n++ {
		f.infoErrs[vid(n)] = waxtap.ErrMembersOnly
	}
	s := follow(t, f)
	asked := len(f.infoCalls)
	s.poll()
	if n := len(f.infoCalls) - asked; n != 0 {
		t.Errorf("a poll asked about %d refused videos again", n)
	}
	// As many more, which a poll of its own is all refused.
	for n := 51; n <= 58; n++ {
		f.infoErrs[vid(n)] = waxtap.ErrMembersOnly
	}
	arrange(append(numbers(1, 20), numbers(51, 58)...)...)
	s.poll()
	asked = len(f.infoCalls)
	s.poll()
	if n := len(f.infoCalls) - asked; n != 0 {
		t.Errorf("a poll asked about %d videos again that were all it had to ask about", n)
	}

	for n := 21; n <= 50; n++ {
		f.infoErrs[vid(n)] = waxtap.ErrVideoUnavailable
	}
	arrange(numbers(1, 60)...)
	for range 3 {
		s.poll()
	}
	s.check("thirty unanswered before two good ones", append(numbers(9, 20), 59, 60)...)
}

// A stream still live has no place in the rest of a list. It is held, and
// comes once it has ended.
func TestALiveStreamIsNoBacklog(t *testing.T) {
	f, arrange := playlistFake(40)
	f.playlist.ID = examplePlaylist
	arrange(descending(40, 1)...)
	const stream = 5
	f.playlist.Entries[40-stream].LiveStatus = waxtap.LiveNow
	s := followUpTo(t, f, 10)
	s.p.cfg.MaxItems = syncsource.MaxListed
	s.poll()
	if got := s.guids(); len(got) != 39 || slices.Contains(got, vid(stream)) {
		t.Errorf("the show has %d episodes, the stream among them %v; want 39 without it", len(got), slices.Contains(got, vid(stream)))
	}
	if got := heldIDs(t, s.store, s.clock); !slices.Equal(got, []string{vid(stream)}) {
		t.Errorf("held for the second look: %v, want the stream", got)
	}
}

// A poll YouTube answers with "try again later" asks once.
func TestAThrottledPollAsksOnce(t *testing.T) {
	f, arrange := playlistFake(13, descending(10, 1)...)
	s := follow(t, f)
	s.poll()
	f.infoErrs = map[string]error{}
	for n := 11; n <= 13; n++ {
		f.infoErrs[vid(n)] = waxtap.ErrTemporarilyUnavailable
	}
	arrange(descending(13, 1)...)
	asked := len(f.infoCalls)
	s.poll()
	if n := len(f.infoCalls) - asked; n != 3 {
		t.Errorf("a throttled poll cost %d lookups for 3 videos", n)
	}
	f.infoErrs = nil
	s.poll()
	s.check("answered", numbers(1, 13)...)
}

// An upload a poll lists past its lookups, or whose lookup was put off, is
// dated by the ones around it, so a channel weeks unread comes in the order it
// was made in, whatever YouTube answered of it and whenever it answers the
// rest.
func TestAChannelsNewUploadsKeepTheirOrder(t *testing.T) {
	throttled, walled, live := waxtap.ErrTemporarilyUnavailable, waxtap.ErrLoginRequired, waxtap.ErrLiveContent
	for name, tc := range map[string]struct {
		err     error
		refused []int
		more    int // uploads made by the next poll
	}{
		"all answered":                           {},
		"a stream on past the lookups":           {nil, []int{20}, 0},
		"a stream on that its lookup finds":      {live, []int{21}, 0},
		"the newest put off":                     {throttled, []int{45}, 0},
		"the last lookups put off":               {throttled, numbers(21, 35), 0},
		"all put off":                            {throttled, numbers(11, 45), 0},
		"all put off, then two more":             {throttled, numbers(11, 45), 2},
		"the last put off, then two more":        {throttled, numbers(21, 35), 2},
		"the last lookups meeting a wall":        {walled, numbers(21, 35), 0},
		"two in the middle meeting a wall":       {walled, []int{30, 31}, 0},
		"the newest meeting a wall, two more":    {walled, []int{45}, 2},
		"every other one put off, then one more": {throttled, []int{45, 43, 41, 39, 37, 35, 33, 31, 29, 27, 25, 23, 21}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, arrange := playlistFake(47)
			f.playlist.ID = examplePlaylist
			arrange(descending(10, 1)...)
			s := follow(t, f)
			f.infoErrs = map[string]error{}
			arrange(descending(45, 1)...)
			for _, n := range tc.refused {
				if tc.err == nil {
					f.playlist.Entries[45-n].LiveStatus = waxtap.LiveNow
					continue
				}
				f.infoErrs[vid(n)] = tc.err
			}
			s.poll()
			var waiting []int
			if tc.err != throttled {
				waiting = tc.refused
			}
			s.checkOrder("polled", descending(45, 1, waiting...)...)
			f.infoErrs = nil
			newest := 45 + tc.more
			arrange(descending(newest, 1)...)
			for range 3 {
				s.poll()
			}
			s.checkOrder("answered since", descending(newest, 1)...)
			s.checkDetails("answered since", numbers(newest-enrichLimit+1, newest)...)
			for n := 11; n <= newest; n++ {
				// Between the last upload before the server went away and now.
				if at := s.published(n); !at.After(s.f.infos[vid(10)].PublishDate) || at.After(*s.clock) {
					t.Errorf("%s is dated %v", vid(n), at)
				}
			}
		})
	}
}

// An upload dated by its place keeps to it as the ones around it get dates of
// their own, whenever YouTube answers for those.
func TestAnUploadDatedByItsPlaceKeepsIt(t *testing.T) {
	throttled, walled, live := waxtap.ErrTemporarilyUnavailable, waxtap.ErrLoginRequired, waxtap.ErrLiveContent
	all := func(err error, videos ...int) map[int]error {
		out := map[int]error{}
		for _, n := range videos {
			out[n] = err
		}
		return out
	}
	type poll struct {
		newest  int
		refused map[int]error // by video, live for one that is on
		fails   bool          // the catalog stores nothing of it
	}
	for name, tc := range map[string]struct {
		polls []poll
		never int // one for members, which no poll answers
	}{
		"below it one refused a poll before": {polls: []poll{
			{newest: 11, refused: all(walled, 11)}, {newest: 50, refused: all(walled, numbers(26, 35)...)}}},
		"put off above one refused, then past the lookups": {polls: []poll{
			{newest: 13, refused: map[int]error{13: throttled, 12: walled}}, {newest: 45}}},
		"below it a stream still on": {polls: []poll{
			{newest: 45, refused: map[int]error{15: live, 21: walled, 22: walled}}}},
		"above it one refused in a poll that failed": {polls: []poll{
			{newest: 15, refused: all(walled, 14), fails: true}, {newest: 45}}},
		"one for members, in a poll refused whole": {never: 16, polls: []poll{
			{newest: 18, refused: all(walled, numbers(11, 18)...)}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, arrange := playlistFake(50)
			f.playlist.ID = examplePlaylist
			arrange(descending(10, 1)...)
			s := follow(t, f)
			list := func(newest int, refused map[int]error) {
				arrange(descending(newest, 1)...)
				f.infoErrs = map[string]error{vid(tc.never): waxtap.ErrMembersOnly}
				for n, err := range refused {
					if err == live {
						f.playlist.Entries[newest-n].LiveStatus = waxtap.LiveNow
					}
					f.infoErrs[vid(n)] = err
				}
			}
			for i, p := range tc.polls {
				list(p.newest, p.refused)
				if p.fails {
					s.pollInVain()
				} else {
					s.poll()
				}
				s.checkPlaces(fmt.Sprintf("poll %d", i+1))
			}
			newest := tc.polls[len(tc.polls)-1].newest
			list(newest, nil)
			for i := range 5 {
				s.poll()
				s.checkPlaces(fmt.Sprintf("answered, poll %d", i+1))
			}
			s.checkOrder("answered", descending(newest, 1)...)
		})
	}
}

// A date given by place stands while it is in its place, and one that is not
// moves with all else the catalog holds of the episode.
func TestADateByPlaceMovesOnlyOutOfIt(t *testing.T) {
	f, arrange := playlistFake(17)
	f.playlist.ID = examplePlaylist
	f.infos[vid(12)].PublishDate = time.Time{}
	arrange(descending(10, 1)...)
	s := follow(t, f)
	f.infoErrs = map[string]error{vid(13): waxtap.ErrLoginRequired, vid(15): waxtap.ErrTemporarilyUnavailable}
	arrange(descending(15, 1)...)
	s.poll()
	found, guess := s.published(15), s.published(12)
	if !found.Before(*s.clock) || !guess.Before(f.infos[vid(14)].PublishDate) {
		t.Fatalf("the newest is dated %v and one without a date %v", found, guess)
	}
	f.infos[vid(16)].PublishDate = s.clock.Add(time.Minute)
	f.infos[vid(17)].PublishDate = s.clock.Add(2 * time.Minute)
	arrange(descending(17, 1)...)
	lists := len(f.enumURLs)
	s.poll()
	if n := len(f.enumURLs) - lists; n != 1 {
		t.Errorf("a poll that lists all there is to place listed %d times", n)
	}
	if at := s.published(15); !at.Equal(found) {
		t.Errorf("put off again under newer ones it is dated %v, want %v still", at, found)
	}
	for _, ep := range s.pollInVain().Feed.Episodes {
		if ep.GUID == vid(15) {
			t.Error("in its place, it is in the feed again")
		}
	}
	delete(f.infoErrs, vid(15))
	s.poll()
	f.infoErrs = nil // and the list is read past them all by now
	s.p.AskCatalog(func(ctx context.Context, identityKey string) (*syncsource.HeldShow, error) {
		show, err := s.held(ctx, identityKey)
		for id, ep := range show.Episodes {
			ep.ImageURL, ep.Duration = coverOf(id), time.Second // its file's, cut
			show.Episodes[id] = ep
		}
		return show, err
	})
	if feed := s.pollInVain().Feed; !slices.ContainsFunc(feed.Episodes, func(ep model.FeedEpisode) bool {
		return ep.GUID == vid(12) && ep.ImageURL == coverOf(vid(12)) && ep.DurationMS == (12*time.Minute).Milliseconds()
	}) {
		t.Errorf("out of its place, it is not in the feed with its picture and the length listed: %+v", feed.Episodes)
	}
	s.p.AskCatalog(s.held)
	f.playlist.Entries[17-12].Duration = 0 // as a stream that just ended has it
	s.poll()
	s.checkOrder("answered", descending(17, 1)...)
	if at := s.published(12); !at.Before(guess) {
		t.Errorf("under one from the day before it is dated %v still", at)
	}
	for _, ep := range s.episodes() {
		if v := f.infos[ep.GUID]; ep.Title != v.Title || ep.Description != v.Description || ep.DurationMS != v.Duration.Milliseconds() {
			t.Errorf("%s reads %q, %q, %d ms; want what its lookup said", ep.GUID, ep.Title, ep.Description, ep.DurationMS)
		}
	}
}

// Uploads over all the show has are in their place as they come, whatever the
// rest of the list does.
func TestNewUploadsNeedNoMoreOfTheList(t *testing.T) {
	t.Run("a held one of a show with all its dates", func(t *testing.T) {
		f, arrange := playlistFake(12)
		f.playlist.ID = examplePlaylist
		arrange(descending(10, 1)...)
		s := follow(t, f)
		f.infoErrs = map[string]error{vid(11): waxtap.ErrLoginRequired}
		arrange(descending(12, 1)...)
		s.poll()
		f.infoErrs, f.listErr = nil, errors.New("connection reset")
		s.poll()
		s.checkOrder("answered", descending(12, 1)...)
	})
	f, arrange := playlistFake(36)
	f.playlist.ID = examplePlaylist
	f.infos[vid(11)].PublishDate = time.Time{}
	arrange(descending(10, 1)...)
	s := follow(t, f)
	arrange(descending(11, 1)...)
	s.poll()
	for n := 12; n <= 36; n++ {
		f.infos[vid(n)].PublishDate = s.clock.Add(time.Duration(n) * time.Minute)
	}
	f.infos[vid(30)].PublishDate = time.Time{}
	arrange(descending(36, 1)...)
	f.listErr = errors.New("connection reset")
	s.poll()
	s.checkOrder("polled", descending(36, 1)...)
}

// An upload that has to be placed in the list comes once that can be read that
// far, and no further, so the show is in order all the while.
func TestAHeldUploadComesOnceItsPlaceIsRead(t *testing.T) {
	broken := errors.New("connection reset")
	for name, tc := range map[string]struct {
		fail   func(f *fakeTap)
		placed bool
	}{
		"the list does not read":       {func(f *fakeTap) { f.listErr = broken }, false},
		"a page over it does not":      {func(f *fakeTap) { f.pageErr, f.pageAt = broken, 5 }, false},
		"a page far under it does not": {func(f *fakeTap) { f.pageErr, f.pageAt = broken, 40 }, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, arrange := playlistFake(46)
			f.playlist.ID = examplePlaylist
			arrange(descending(10, 1)...)
			s := follow(t, f)
			f.infoErrs = map[string]error{vid(21): waxtap.ErrLoginRequired}
			arrange(descending(45, 1)...)
			s.poll()
			f.infoErrs = nil
			arrange(descending(46, 1)...)
			tc.fail(f)
			s.poll()
			if !tc.placed {
				s.checkOrder("not read", descending(46, 1, 21)...)
				f.listErr, f.pageErr = nil, nil
				s.poll()
			}
			s.checkOrder("read", descending(46, 1)...)
			s.checkDetails("read", 21, 46)
			s.poll()
			lists := len(f.enumURLs)
			s.poll()
			if n := len(f.enumURLs) - lists; n != 1 {
				t.Errorf("a poll with all in place listed %d times", n)
			}
		})
	}
}

// A video taken down leaves the rest in the channel's order: one dated by its
// place, and a held one, which without a date waits for that.
func TestAVideoTakenDownKeepsTheOrder(t *testing.T) {
	channel := func(undated ...int) (*fakeTap, func(...int), *followed) {
		f, arrange := playlistFake(16)
		f.playlist.ID = examplePlaylist
		for _, n := range undated {
			f.infos[vid(n)].PublishDate = time.Time{}
		}
		arrange(descending(10, 1)...)
		return f, arrange, follow(t, f)
	}
	t.Run("one dated by its place", func(t *testing.T) {
		f, arrange, s := channel(11, 13)
		throttled, walled := waxtap.ErrTemporarilyUnavailable, waxtap.ErrLoginRequired
		f.infoErrs = map[string]error{vid(12): walled}
		arrange(descending(12, 1)...)
		s.poll()
		for n, minutes := range map[int]int{14: -30, 15: -20, 16: 30} {
			f.infos[vid(n)].PublishDate = s.clock.Add(time.Duration(minutes) * time.Minute)
		}
		arrange(descending(16, 1, 11)...)
		f.infoErrs = map[string]error{vid(12): walled, vid(13): walled, vid(15): walled, vid(16): throttled}
		s.poll()
		s.checkPlaces("one there")
		// 15 is older than 11 was said to be, 14 in the show and 13 under that.
		f.infoErrs = map[string]error{vid(12): walled, vid(14): throttled, vid(16): throttled}
		s.poll()
		s.checkPlaces("three there")
		if n := len(s.guids()); n != 15 {
			t.Errorf("the show has %d uploads, want 15", n)
		}
	})
	t.Run("the one others were dated by", func(t *testing.T) {
		f, arrange := playlistFake(12)
		f.playlist.ID = examplePlaylist
		for _, n := range []int{10, 8} {
			f.infos[vid(n)].PublishDate = time.Time{}
		}
		f.infoErrs = map[string]error{vid(8): waxtap.ErrLoginRequired}
		arrange(descending(10, 1)...)
		s := follow(t, f)
		f.infoErrs = nil
		arrange(descending(11, 1, 9)...)
		s.poll()
		s.checkPlaces("answered")
		if at := s.published(8); !approximate(at) {
			t.Errorf("one without a date is dated %v, which reads as YouTube's", at)
		}
	})
	t.Run("one held that answers with its date", func(t *testing.T) {
		f, arrange, s := channel(12)
		f.infoErrs = map[string]error{vid(11): waxtap.ErrLoginRequired}
		f.infos[vid(11)].PublishDate = s.clock.Add(30 * time.Minute)
		arrange(descending(12, 1)...)
		s.poll()
		f.infoErrs = nil
		arrange(descending(12, 1, 11)...)
		s.poll()
		s.checkOrder("answered", descending(12, 1)...)
		s.checkDetails("answered", 11)
	})
	t.Run("one held that answers with its date, then the next", func(t *testing.T) {
		f, arrange, s := channel(11, 12, 13, 14)
		dates := map[int]time.Time{12: s.clock.Add(20 * time.Minute), 13: s.clock.Add(40 * time.Minute)}
		walled := waxtap.ErrLoginRequired
		f.infoErrs = map[string]error{vid(12): walled, vid(13): walled}
		arrange(descending(14, 1)...)
		s.poll()
		// 13 has a date but no place by then, and what is under it none to go by.
		arrange(descending(14, 1, 13)...)
		f.infos[vid(13)].PublishDate = dates[13]
		f.infoErrs = map[string]error{vid(12): walled}
		s.poll()
		f.infos[vid(12)].PublishDate = dates[12]
		f.infoErrs = nil
		s.poll()
		s.checkPlaces("answered")
		s.checkDetails("answered", 12, 13)
	})
	t.Run("one held that answers without a date", func(t *testing.T) {
		f, arrange, s := channel(11)
		f.infoErrs = map[string]error{vid(11): waxtap.ErrLoginRequired}
		f.infos[vid(12)].PublishDate = s.clock.Add(30 * time.Minute)
		arrange(descending(12, 1)...)
		s.poll()
		f.infoErrs = nil
		arrange(descending(12, 1, 11)...)
		s.poll()
		s.checkOrder("not in the list", descending(12, 1, 11)...)
		f.infos[vid(11)].PublishDate = s.f.infos[vid(12)].PublishDate.Add(-10 * time.Minute)
		s.poll()
		s.checkOrder("answered with its date", descending(12, 1)...)
	})
}

// Videos taken down that answer without a date wait for one behind the others
// held, and no longer than those.
func TestVideosTheListLacksKeepNoOtherWaiting(t *testing.T) {
	f, arrange := playlistFake(18)
	f.playlist.ID = examplePlaylist
	arrange(descending(10, 1)...)
	s := follow(t, f)
	f.infoErrs = map[string]error{}
	gone := numbers(11, 16)
	for _, n := range append(gone, 17) {
		f.infoErrs[vid(n)] = waxtap.ErrLoginRequired
	}
	arrange(descending(18, 1)...)
	s.poll()
	for _, n := range gone {
		delete(f.infoErrs, vid(n))
		f.infos[vid(n)].PublishDate = time.Time{}
	}
	arrange(descending(18, 1, gone...)...)
	for range 3 {
		s.poll()
	}
	f.infoErrs = nil
	for range 3 {
		s.poll()
	}
	s.checkOrder("answered", descending(18, 1, gone...)...)
	s.poll()
	asked := infoCallsFor(f, vid(17))
	for range 3 {
		s.poll()
	}
	if n := infoCallsFor(f, vid(17)) - asked; n != 0 {
		t.Errorf("one the show has by now is looked up %d times more", n)
	}
	for range 2 {
		*s.clock = s.clock.AddDate(0, 0, 46)
		s.poll()
	}
	if ids := heldFor(t, s); ids != nil {
		t.Errorf("held 92 days after a listing last had them: %v", ids)
	}
}

// A server whose clock is behind keeps a channel's order all the same.
func TestAClockBehindKeepsTheOrder(t *testing.T) {
	type poll struct{ newest, putOff, held int } // those from putOff up are put off, held is refused
	for name, tc := range map[string]struct {
		undated []int // answered without a date
		apart   int   // minutes between the uploads
		right   int   // polls before the clock is behind
		polls   []poll
	}{
		"over what the show has":                       {[]int{12, 13}, 25, 0, []poll{{11, 0, 0}, {13, 0, 0}}},
		"over one that comes in the same poll":         {[]int{13}, 25, 0, []poll{{12, 0, 12}, {13, 0, 0}}},
		"over one that comes as it is looked up again": {[]int{13}, 25, 0, []poll{{12, 0, 12}, {13, 13, 12}, {13, 0, 0}}},
		"over one that comes later":                    {[]int{13}, 25, 0, []poll{{13, 13, 12}, {14, 13, 12}, {14, 0, 12}, {14, 0, 0}}},
		"over one that comes as two are put off":       {[]int{13}, 25, 0, []poll{{13, 13, 12}, {14, 13, 0}, {14, 0, 0}}},
		"over one dated before, another still to come": {[]int{11, 13}, 40, 1, []poll{{11, 0, 0}, {13, 0, 12}, {13, 0, 0}}},
		"over ones of which none has a date":           {[]int{11, 12, 13, 14}, 25, 1, []poll{{11, 0, 0}, {13, 0, 12}, {13, 0, 0}, {14, 0, 0}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, arrange := playlistFake(14)
			f.playlist.ID = examplePlaylist
			arrange(descending(10, 1)...)
			s := follow(t, f)
			start := *s.clock
			for n := 11; n <= 14; n++ {
				f.infos[vid(n)].PublishDate = start.Add(time.Duration((n-10)*tc.apart) * time.Minute)
				if slices.Contains(tc.undated, n) {
					f.infos[vid(n)].PublishDate = time.Time{}
				}
			}
			for i, p := range tc.polls {
				if i == tc.right {
					s.p.now = func() time.Time { return s.clock.Add(-5 * time.Hour) }
				}
				f.infoErrs = map[string]error{vid(p.held): waxtap.ErrLoginRequired}
				for n := p.putOff; n > 0 && n <= p.newest; n++ {
					f.infoErrs[vid(n)] = waxtap.ErrTemporarilyUnavailable
				}
				arrange(descending(p.newest, 1)...)
				s.poll()
				s.checkOrder(fmt.Sprintf("poll %d", i+1), descending(p.newest, 1, p.held)...)
				for _, n := range tc.undated {
					if at := s.published(n); !at.IsZero() && !approximate(at) {
						t.Errorf("poll %d: %s is dated %v, which reads as YouTube's", i+1, vid(n), at)
					}
				}
			}
		})
	}
}

// Whatever YouTube answers of a channel's uploads, and whenever, its show has
// them in the channel's order after every poll, and all of them in the end.
func TestAChannelsShowKeepsItsOrderThroughTrouble(t *testing.T) {
	refusals := []error{waxtap.ErrTemporarilyUnavailable, waxtap.ErrLoginRequired, waxtap.ErrNoAudioFormats, deadErr()}
	for seed := range uint64(12) {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(seed, 0))
			f, arrange := playlistFake(250)
			f.playlist.ID = examplePlaylist
			newest, on := 20, map[int]bool{}
			list := func(refuse bool) {
				arrange(descending(newest, 1)...)
				f.infoErrs = map[string]error{}
				of := r.IntN(4) // none, a third of them or all, up to a place
				from := r.IntN(newest)
				for i := range f.playlist.Entries {
					n := newest - i
					if refuse && (of == 1 && r.IntN(3) == 0 || of == 2 && n < from || of == 3) {
						f.infoErrs[vid(n)] = refusals[r.IntN(len(refusals))]
					}
					if on[n] {
						f.playlist.Entries[i].LiveStatus = waxtap.LiveNow
						f.infoErrs[vid(n)] = waxtap.ErrLiveContent
					}
				}
			}
			list(true)
			s := follow(t, f)
			for i := range 6 {
				for made := range []int{0, 1, 4, 30, 38}[r.IntN(5)] {
					newest++
					f.infos[vid(newest)].PublishDate = s.clock.Add(time.Duration(made+1) * time.Minute)
					on[newest] = r.IntN(12) == 0
				}
				list(true)
				if r.IntN(6) == 0 {
					s.pollInVain()
				}
				s.poll()
				s.checkPlaces(fmt.Sprintf("poll %d", i+1))
				maps.DeleteFunc(on, func(int, bool) bool { return r.IntN(3) == 0 })
			}
			clear(on)
			list(false)
			for i := 0; i < 45 && len(s.guids()) < newest; i++ {
				s.poll()
				s.checkPlaces(fmt.Sprintf("answered, poll %d", i+1))
			}
			if n := len(s.guids()); n != newest {
				t.Errorf("the show has %d of %d uploads", n, newest)
			}
		})
	}
}

// With the lookups answered, one past them is dated as the one above it, and
// the newest, its own date still to come, as the poll that found it.
func TestAnUploadWithoutADateIsDatedCloseToIt(t *testing.T) {
	f, arrange := playlistFake(45)
	f.playlist.ID = examplePlaylist
	arrange(descending(10, 1)...)
	s := follow(t, f)
	f.infoErrs = map[string]error{vid(45): waxtap.ErrTemporarilyUnavailable}
	arrange(descending(45, 1)...)
	s.poll()
	near := func(n int, want time.Time) {
		t.Helper()
		if at := s.published(n); at.After(want) || at.Before(want.Add(-time.Second)) {
			t.Errorf("%s is dated %v, want just before %v", vid(n), at, want)
		}
	}
	near(45, *s.clock)
	near(20, s.f.infos[vid(21)].PublishDate)
}

// A show followed while YouTube puts its lookups off has no dates. Uploads
// past the lookups of the first poll it answers go under those it answered.
func TestAShowWithNoDatesKeepsItsOrder(t *testing.T) {
	f, arrange := playlistFake(45)
	f.playlist.ID = examplePlaylist
	f.infoErrs = map[string]error{}
	for n := 1; n <= 10; n++ {
		f.infoErrs[vid(n)] = waxtap.ErrTemporarilyUnavailable
	}
	arrange(descending(10, 1)...)
	s := follow(t, f)
	f.infoErrs = map[string]error{vid(21): waxtap.ErrLoginRequired}
	arrange(descending(45, 1)...)
	s.poll()
	s.checkOrder("polled", append(descending(45, 11, 21), descending(10, 1)...)...)
}

// Two of a show with no dates that answer at one poll, without a date either,
// go by it in the channel's order.
func TestHeldUploadsOfAShowWithNoDatesKeepTheirOrder(t *testing.T) {
	f, arrange := playlistFake(12)
	f.playlist.ID = examplePlaylist
	for n := 1; n <= 12; n++ {
		f.infos[vid(n)].PublishDate = time.Time{}
	}
	f.infoErrs = map[string]error{vid(8): waxtap.ErrLoginRequired, vid(3): waxtap.ErrLoginRequired}
	arrange(descending(12, 1)...)
	s := follow(t, f)
	f.infoErrs = nil
	s.poll()
	s.checkPlaces("answered")
	if a, b := s.published(8), s.published(3); !a.After(b) || b.IsZero() || !a.Before(*s.clock) {
		t.Errorf("they are dated %v and %v, want just before the poll, %v", a, b, *s.clock)
	}
}

// A show none of whose videos has a date yet, polled while YouTube puts its
// lookups off, gets its new ones by the poll, in order.
func TestAShowWithNoDatesIsDatedByItsPoll(t *testing.T) {
	f, arrange := playlistFake(40)
	f.playlist.ID = examplePlaylist
	f.infoErrs = map[string]error{}
	for n := 1; n <= 40; n++ {
		f.infoErrs[vid(n)] = waxtap.ErrTemporarilyUnavailable
	}
	arrange(descending(10, 1)...)
	s := follow(t, f)
	arrange(descending(40, 1)...)
	// As if a follow that was answered had moved the cursor.
	enum, err := s.p.Enumerate(t.Context(), source.Request{URL: followedURL, ETag: vid(10), LastModified: strconv.Itoa(syncsource.MaxListed)})
	if err != nil {
		t.Fatal(err)
	}
	at := s.clock.UnixNano() + 1
	for i, ep := range enum.Feed.Episodes {
		if ep.GUID != vid(40-i) || ep.PubDateNS >= at || ep.PubDateNS < s.clock.Add(-time.Second).UnixNano() {
			t.Errorf("entry %d is %s dated %v, want %s by the poll, %v", i, ep.GUID, time.Unix(0, ep.PubDateNS), vid(40-i), *s.clock)
		}
		at = ep.PubDateNS
	}
}

// YouTube can answer a lookup without the date. What came since the last
// poll is dated by it all the same, wherever it was found.
func TestANewVideoIsDatedWhenItsLookupIsNot(t *testing.T) {
	undated := func(f *fakeTap, videos ...int) {
		for _, n := range videos {
			f.infos[vid(n)].PublishDate = time.Time{}
		}
	}
	channel := func() (*fakeTap, func(...int)) {
		f, arrange := playlistFake(60, descending(10, 1)...)
		f.playlist.ID = examplePlaylist
		return f, arrange
	}

	t.Run("a channel's", func(t *testing.T) {
		t.Parallel()
		f, arrange := channel()
		undated(f, 11, 13)
		s := follow(t, f)
		arrange(descending(13, 1)...)
		s.poll()
		s.checkOrder("polled", descending(13, 1)...)
		if at := s.published(13); at.After(*s.clock) || at.Before(s.clock.Add(-time.Second)) {
			t.Errorf("the newest is dated %v, want by its poll, %v", at, *s.clock)
		}
	})
	t.Run("a channel's premiere that aired", func(t *testing.T) {
		t.Parallel()
		f, arrange := channel()
		undated(f, 11)
		s := follow(t, f)
		arrange(descending(12, 1)...)
		f.playlist.Entries[1].LiveStatus = waxtap.LiveUpcoming
		s.poll()
		f.playlist.Entries[1].LiveStatus = waxtap.LiveNone
		s.poll()
		s.checkOrder("aired", descending(12, 1)...)
	})
	for name, tc := range map[string]struct {
		stream, broken bool
		more           int
	}{
		"a channel's under a stream that ends":                     {stream: true},
		"a channel's under one YouTube lists late":                 {},
		"a channel's under one, the rest of its list not read yet": {broken: true},
		"and more uploads by the time it reads":                    {broken: true, more: 30},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, arrange := channel()
			undated(f, 11)
			s := follow(t, f)
			// Out before the poll that dates the one under it.
			f.infos[vid(12)].PublishDate = s.clock.Add(20 * time.Minute)
			arrange(descending(11, 1)...)
			if tc.stream {
				arrange(descending(12, 1)...)
				f.playlist.Entries[0].LiveStatus = waxtap.LiveNow
			}
			s.poll()
			arrange(descending(12, 1)...)
			if tc.broken {
				f.listErr = errors.New("connection reset")
				s.poll()
				s.checkOrder("not read", descending(11, 1)...)
				f.listErr = nil
			}
			for n := 13; n <= 12+tc.more; n++ {
				f.infos[vid(n)].PublishDate = s.clock.Add(time.Duration(n) * time.Minute)
			}
			arrange(descending(12+tc.more, 1)...)
			s.poll()
			s.checkOrder("listed", descending(12+tc.more, 1)...)
		})
	}
	t.Run("a playlist's", func(t *testing.T) {
		t.Parallel()
		f, arrange := playlistFake(12, numbers(1, 10)...)
		undated(f, 11)
		s := follow(t, f)
		arrange(numbers(1, 12)...)
		s.poll()
		s.checkOrder("polled", append([]int{11, 12}, descending(10, 1)...)...)
	})
	t.Run("a channel's, listed as someone else follows it", func(t *testing.T) {
		t.Parallel()
		f, arrange := channel()
		undated(f, 11, 40)
		s := follow(t, f)
		arrange(descending(40, 1)...)
		s.add(followedURL)
		s.checkOrder("followed again", descending(40, 1)...)
		if at := s.published(11); at.IsZero() {
			t.Error("one past the lookups has no date")
		}
	})
	t.Run("a playlist's at its end, listed as someone else follows it", func(t *testing.T) {
		t.Parallel()
		f, arrange := playlistFake(12, numbers(1, 10)...)
		undated(f, 11)
		s := follow(t, f)
		arrange(numbers(1, 12)...)
		s.add(followedURL)
		s.checkOrder("followed again", append([]int{11, 12}, descending(10, 1)...)...)
	})
	t.Run("one the show has already", func(t *testing.T) {
		t.Parallel()
		f, _ := channel()
		s := follow(t, f)
		before := s.published(9)
		undated(f, 9)
		s.add(followedURL)
		if at := s.published(9); !at.Equal(before) {
			t.Errorf("listed again it is dated %v, want %v still", at, before)
		}
	})
	for name, c := range map[string]struct{ undated, want []int }{
		"a channel's as it is followed":               {[]int{8}, descending(10, 1)},
		"a channel's newest three as it is followed":  {[]int{10, 9, 8}, descending(10, 1)},
		"a playlist's as it is followed, in no order": {[]int{10}, append(descending(9, 1), 10)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := channel()
			if c.want[0] != 10 {
				f.playlist.ID = "PLexample0123456789abcd"
			}
			undated(f, c.undated...)
			s := follow(t, f)
			s.checkOrder("followed", c.want...)
			if at := s.published(c.undated[0]); at.After(s.f.infos[vid(1)].PublishDate.AddDate(0, 1, 0)) {
				t.Errorf("one from January is dated %v", at)
			}
		})
	}
	for name, tc := range map[string]struct {
		again   error
		undated []int
	}{
		"a channel's, under one the show has that is put off":  {waxtap.ErrTemporarilyUnavailable, []int{11, 12, 13}},
		"a channel's, under one the show has, for members now": {waxtap.ErrMembersOnly, []int{11, 12, 13}},
		"a channel's, under one in a show with no other date":  {waxtap.ErrMembersOnly, numbers(1, 13)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, arrange := channel()
			undated(f, tc.undated...)
			s := follow(t, f)
			f.infos[vid(14)].PublishDate = s.clock.Add(40 * time.Minute)
			f.infos[vid(15)].PublishDate = s.clock.Add(90 * time.Minute)
			arrange(descending(11, 1)...)
			s.poll()
			// 14 lands late and puts 11 under it, with room for the two between.
			arrange(descending(15, 1)...)
			f.infoErrs = map[string]error{
				vid(12): waxtap.ErrLoginRequired, vid(13): waxtap.ErrLoginRequired, vid(15): waxtap.ErrTemporarilyUnavailable,
			}
			s.poll()
			s.checkOrder("one lands late", descending(15, 1, 12, 13)...)
			f.infoErrs = map[string]error{vid(14): tc.again}
			s.poll()
			s.checkOrder("two more answered", descending(15, 1)...)
		})
	}
	for name, videos := range map[string][]int{
		"a channel's newest as it is followed, over one that is held": {10},
		"and over one that has no date either":                        {10, 9},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := channel()
			undated(f, videos...)
			f.infoErrs = map[string]error{vid(9): waxtap.ErrLoginRequired}
			s := follow(t, f)
			f.infoErrs = nil
			s.poll()
			s.checkOrder("answered", descending(10, 1)...)
		})
	}
	t.Run("a playlist's at its top, below an old video added with it", func(t *testing.T) {
		t.Parallel()
		f, arrange := playlistFake(12, descending(10, 1)...)
		undated(f, 11)
		s := follow(t, f)
		arrange(descending(12, 1)...)
		s.poll()
		s.checkOrder("polled", append([]int{11, 12}, descending(10, 1)...)...)
	})
	t.Run("but none past the lookups as a channel is followed", func(t *testing.T) {
		t.Parallel()
		f, arrange := channel()
		arrange(descending(40, 1)...)
		s := follow(t, f)
		for range 2 {
			for n := 1; n <= 40; n++ {
				if at := s.published(n); at.IsZero() != (n <= 40-enrichLimit) {
					t.Errorf("%s is dated %v", vid(n), at)
				}
			}
			s.add(followedURL)
		}
	})
	t.Run("nor any of a channel's as it is followed, where none has a date", func(t *testing.T) {
		t.Parallel()
		f, _ := channel()
		undated(f, numbers(1, 10)...)
		s := follow(t, f)
		s.add(followedURL)
		for n := 1; n <= 10; n++ {
			if at := s.published(n); !at.IsZero() {
				t.Errorf("%s is dated %v, want no date", vid(n), at)
			}
		}
	})
	t.Run("nor one downloaded from a link", func(t *testing.T) {
		t.Parallel()
		f, _ := channel()
		undated(f, 10)
		once, err := testProvider(t, f, nil).EnumerateOnce(t.Context(), source.Request{URL: followedURL}, syncsource.EnumerateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if at := once.Feed.Episodes[0].PubDateNS; at != 0 {
			t.Errorf("it is dated %v, want no date", time.Unix(0, at))
		}
	})
}

// More new videos than a listing looks up, listed as someone else follows
// their playlist, wait for the polls to look them up.
func TestAPlaylistFollowedAgainLeavesItsNewVideosToThePolls(t *testing.T) {
	f, arrange := playlistFake(40, descending(5, 1)...)
	s := follow(t, f)
	arrange(descending(40, 1)...)
	s.add(followedURL)
	s.check("followed again", append(numbers(1, 5), numbers(16, 40)...)...)
	s.poll()
	s.checkNew("polled", numbers(1, 40)...)
}

// What YouTube refuses in words a passing trouble has too, a recording still
// processing or a bot check, comes once it answers.
func TestAVideoRefusedForNowComesLater(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"no audio yet", waxtap.ErrNoAudioFormats},
		{"a sign-in wall", waxtap.ErrLoginRequired},
		{"removed-shaped", deadErr()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, arrange := playlistFake(5, numbers(1, 3)...)
			f.infoErrs = map[string]error{vid(2): tc.err}
			s := follow(t, f)
			s.check("followed", 1, 3)
			f.infoErrs[vid(4)] = tc.err
			arrange(numbers(1, 5)...)
			s.poll()
			s.check("polled", 1, 3, 5)
			s.poll()
			s.check("polled again", 1, 3, 5)
			f.infoErrs = nil
			s.poll()
			s.checkNew("answered", numbers(1, 5)...)
		})
	}
	t.Run("a channel's new upload", func(t *testing.T) {
		f, arrange := playlistFake(5, descending(3, 1)...)
		f.playlist.ID = examplePlaylist
		s := follow(t, f)
		f.infoErrs = map[string]error{vid(4): waxtap.ErrLoginRequired}
		arrange(descending(5, 1)...)
		s.poll()
		s.check("polled", 1, 2, 3, 5)
		f.infoErrs = nil
		s.poll()
		s.checkNew("answered", numbers(1, 5)...)
	})
}

// A link downloaded once settles nothing for the show followed from it.
func TestADownloadOfALinkLeavesItsShowsVideos(t *testing.T) {
	f, arrange := playlistFake(4, numbers(1, 3)...)
	s := follow(t, f)
	f.infoErrs = map[string]error{vid(4): waxtap.ErrMembersOnly}
	arrange(numbers(1, 4)...)
	if _, err := s.p.EnumerateOnce(t.Context(), source.Request{URL: followedURL}, syncsource.EnumerateOptions{}); err != nil {
		t.Fatal(err)
	}
	f.infoErrs = nil
	s.poll()
	s.checkNew("polled", numbers(1, 4)...)
}

// hold puts videos where the version before this one put a playlist's new
// ones, for the second look to take up.
func (s *followed) hold(videos ...int) {
	s.t.Helper()
	var ids []string
	for _, n := range videos {
		ids = append(ids, vid(n))
	}
	if err := s.store.RememberYouTubePending(s.t.Context(), s.f.playlist.ID, ids, s.clock.UnixNano()); err != nil {
		s.t.Fatal(err)
	}
}

// heldFor lists what the second look holds of the show.
func heldFor(t *testing.T, s *followed) []string {
	t.Helper()
	ids, err := s.store.YouTubePending(t.Context(), s.f.playlist.ID, s.clock.UnixNano())
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// published is when the show says the video numbered came out, zero for no
// date.
func (s *followed) published(video int) time.Time {
	s.t.Helper()
	for _, ep := range s.episodes() {
		if ep.GUID == vid(video) && ep.PubDateNS != 0 {
			return time.Unix(0, ep.PubDateNS)
		}
	}
	return time.Time{}
}

// checkOrder says the show lists the videos numbered, newest first.
func (s *followed) checkOrder(when string, want ...int) {
	s.t.Helper()
	var got, ids []string
	for _, ep := range s.episodes() {
		got = append(got, ep.GUID)
	}
	for _, n := range want {
		ids = append(ids, vid(n))
	}
	if !slices.Equal(got, ids) {
		s.t.Errorf("%s: newest first the show has %v, want %v", when, got, ids)
	}
}

// checkPlaces says what the show has with a date runs as the channel's list
// does, newest first, leaving out what is no longer in that.
func (s *followed) checkPlaces(when string) {
	s.t.Helper()
	var list, got []string
	for _, e := range s.f.playlist.Entries {
		list = append(list, e.VideoID)
	}
	for _, ep := range s.episodes() {
		if ep.PubDateNS != 0 && slices.Contains(list, ep.GUID) {
			got = append(got, ep.GUID)
		}
	}
	want := slices.DeleteFunc(list, func(id string) bool { return !slices.Contains(got, id) })
	if !slices.Equal(got, want) {
		s.t.Errorf("%s: newest first the show has %v, the channel %v", when, got, want)
	}
}

// checkNew says the videos numbered came looked up, none told of as older.
func (s *followed) checkNew(when string, videos ...int) {
	s.t.Helper()
	if s.older != nil {
		s.t.Errorf("%s: told of as older: %v", when, s.older)
	}
	s.checkDetails(when, videos...)
}

// checkDetails says the show has the videos numbered, as their lookups said.
func (s *followed) checkDetails(when string, videos ...int) {
	s.t.Helper()
	have := map[string]*model.Episode{}
	for _, ep := range s.episodes() {
		have[ep.GUID] = ep
	}
	for _, n := range videos {
		ep := have[vid(n)]
		if ep == nil || ep.Description != "description "+vid(n) || ep.PubDateNS != s.f.infos[vid(n)].PublishDate.UnixNano() {
			s.t.Errorf("%s: %s is %+v, want what its lookup said", when, vid(n), ep)
		}
	}
}

// New videos all refused at once, by a flagged address say or dead for good,
// come as they answer, and cost each poll a few lookups at most.
func TestAPlaylistsVideosRefusedTogetherAreHeld(t *testing.T) {
	f, arrange := playlistFake(23, numbers(1, 11)...)
	f.infoErrs = map[string]error{}
	for _, n := range append(numbers(4, 8), numbers(12, 23)...) {
		f.infoErrs[vid(n)] = waxtap.ErrLoginRequired
	}
	s := follow(t, f)
	arrange(numbers(1, 23)...)
	s.poll()
	s.check("refused", append(numbers(1, 3), numbers(9, 11)...)...)
	for range 3 {
		asked := len(f.infoCalls)
		s.poll()
		if n := len(f.infoCalls) - asked; n > probeLimit {
			t.Errorf("a poll cost %d lookups with nothing new, want %d at most", n, probeLimit)
		}
	}
	for n := 9; n <= 23; n++ {
		delete(f.infoErrs, vid(n))
	}
	for range 4 {
		s.poll()
	}
	s.checkNew("answered", append(numbers(1, 3), numbers(9, 23)...)...)
}

// New videos whose lookups YouTube puts off, in the words of a removed one,
// are asked about again together, not as refused ones are.
func TestAPlaylistsVideosPutOffAreAskedAgainTogether(t *testing.T) {
	f, arrange := playlistFake(15, numbers(1, 3)...)
	s := follow(t, f)
	f.infoErrs = map[string]error{}
	for n := 4; n <= 15; n++ {
		f.infoErrs[vid(n)] = deferredErr()
	}
	arrange(numbers(1, 15)...)
	s.poll()
	s.check("put off", numbers(1, 3)...)
	if got := heldFor(t, s); got != nil {
		t.Errorf("held: %v, want none", got)
	}
	f.infoErrs = nil
	s.poll()
	s.checkNew("answered", numbers(1, 15)...)
}

// A channel followed as its lookups start to be refused, or as its newest is
// still being processed, gets those once they answer.
func TestAChannelFollowedAsLookupsAreRefusedGetsThemLater(t *testing.T) {
	for name, refused := range map[string][]int{"some of its newest": numbers(10, 20), "its newest": {30}} {
		t.Run(name, func(t *testing.T) {
			f, arrange := playlistFake(31)
			f.playlist.ID = examplePlaylist
			f.infoErrs = map[string]error{}
			for _, n := range refused {
				f.infoErrs[vid(n)] = waxtap.ErrNoAudioFormats
			}
			arrange(descending(30, 1)...)
			s := follow(t, f)
			f.infoErrs = nil
			arrange(descending(31, 1)...)
			for range 3 {
				s.poll()
			}
			s.checkOrder("polled", descending(31, 1)...)
			s.checkDetails("polled", refused...)
		})
	}
}
