package waxtapsource

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	waxbin "github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/config"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/podcast"
	"github.com/colespringer/waxbin/source"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
	waxtap "github.com/colespringer/waxtap/v3"
)

// followed is a list the provider feeds into a real catalog as a show,
// polled as its uploads change.
type followed struct {
	t    *testing.T
	f    *fakeTap
	lib  *waxbin.Library
	show model.PID
}

const followedURL = "https://www.youtube.com/@example"

func follow(t *testing.T, f *fakeTap) *followed {
	t.Helper()
	// No pictures, so the catalog has none to fetch.
	for _, v := range f.infos {
		v.Thumbnails = nil
	}
	p, _, _ := pendingProvider(t, f, nil)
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
	s := &followed{t: t, f: f, lib: lib}
	p.AskCatalog(func(ctx context.Context, identityKey string) (map[string]time.Time, error) {
		shows, err := lib.Podcasts().List(ctx)
		if err != nil || len(shows) == 0 {
			return nil, err
		}
		if shows[0].IdentityKey != identityKey {
			t.Errorf("asked about %s, want %s", identityKey, shows[0].IdentityKey)
		}
		held := map[string]time.Time{}
		for _, ep := range s.episodes() {
			held[ep.GUID] = time.Unix(0, ep.PubDateNS)
		}
		return held, nil
	})
	s.add(followedURL)
	return s
}

func (s *followed) add(url string) {
	s.t.Helper()
	added, err := s.lib.Podcasts().AddSource(context.Background(), url, model.SourceYouTube, podcast.AddOptions{})
	if err != nil {
		s.t.Fatal(err)
	}
	s.show = added.PID
}

func (s *followed) poll() {
	s.t.Helper()
	if _, err := s.lib.Podcasts().Sync(context.Background(), s.show); err != nil {
		s.t.Fatal(err)
	}
}

func (s *followed) episodes() []*model.Episode {
	s.t.Helper()
	eps, err := s.lib.Podcasts().Episodes(context.Background(), s.show, 0)
	if err != nil {
		s.t.Fatal(err)
	}
	return eps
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

	s.add("https://www.youtube.com/channel/UCexample0123456789abcd")
	s.check("followed by another address", numbers(1, 40, membersOnly)...)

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

// A playlist grows at its end, where its new videos are found, a few a
// poll; one that will not download is passed over.
func TestAPlaylistIsFollowedAtItsEnd(t *testing.T) {
	f, arrange := playlistFake(15, numbers(1, 3)...)
	s := follow(t, f)
	s.check("followed", numbers(1, 3)...)
	s.poll()
	s.check("polled unchanged", numbers(1, 3)...)

	arrange(numbers(1, 4)...)
	s.poll()
	s.check("one more", numbers(1, 4)...)

	f.infoErrs = map[string]error{vid(5): waxtap.ErrMembersOnly}
	arrange(numbers(1, 13)...)
	s.poll()
	if n := len(s.episodes()); n != 4+probeLimit-1 {
		t.Errorf("a poll brought %d episodes, want the %d it looks up less the refused one", n-4, probeLimit)
	}
	s.poll()
	s.check("nine more", numbers(1, 13, 5)...)

	// One refused at the very end is not asked about again.
	f.infoErrs[vid(14)] = waxtap.ErrMembersOnly
	arrange(numbers(1, 14)...)
	s.poll()
	asked := len(f.infoCalls)
	s.poll()
	if n := len(f.infoCalls) - asked; n != 0 {
		t.Errorf("a poll with nothing new cost %d lookups", n)
	}
	arrange(numbers(1, 15)...)
	s.poll()
	s.check("one more past the refused one", numbers(1, 15, 5, 14)...)
}

// A playlist's owner moves videos about, and the new ones among them are
// found wherever they are, looked up.
func TestAPlaylistIsFollowedInAnyOrder(t *testing.T) {
	for _, c := range []struct {
		name  string
		of    int
		first []int
		then  [][]int
		polls int
	}{
		{"an old one moved to the end, past a new one", 12, numbers(1, 10),
			[][]int{append(numbers(1, 11, 5), 5), append(append(numbers(1, 11, 5), 5), 12)}, 1},
		{"an old one moved to the top, above more new ones than a listing looks up", 40, descending(10, 1),
			[][]int{append([]int{5}, descending(40, 1, 5)...)}, 4},
		{"one added in the middle", 30, numbers(1, 29),
			[][]int{append(append(numbers(1, 9), 30), numbers(10, 29)...)}, 1},
		{"more new ones at its top than a listing looks up", 40, descending(5, 1),
			[][]int{descending(40, 1)}, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, arrange := playlistFake(c.of, c.first...)
			// Followed a video at a time, so each is looked up.
			arrange(c.first[0])
			s := follow(t, f)
			arrange(c.first...)
			for range len(c.first)/probeLimit + 1 {
				s.poll()
			}
			s.check("followed", c.first...)
			for _, order := range c.then {
				arrange(order...)
				for range c.polls {
					s.poll()
				}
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
	held := map[string]time.Time{}
	p.AskCatalog(func(context.Context, string) (map[string]time.Time, error) { return held, nil })
	etag := vid(1)
	poll := func() *model.Feed {
		t.Helper()
		enum, err := p.Enumerate(t.Context(), source.Request{URL: followedURL, ETag: etag})
		if err != nil {
			t.Fatal(err)
		}
		etag = enum.ETag
		if enum.Feed == nil {
			t.Fatal("the poll found nothing")
		}
		for _, ep := range enum.Feed.Episodes {
			held[ep.GUID] = time.Unix(0, ep.PubDateNS)
		}
		return enum.Feed
	}
	for n := range 3 {
		held[vid(n+1)] = f.infos[vid(n+1)].PublishDate
	}
	arrange(numbers(1, 8)...)
	if got := poll(); len(got.Episodes) != probeLimit || got.ImageURL != plainRung(vid(8)) {
		t.Errorf("five new ones lend %q, %d episodes; want the newest's, %q", got.ImageURL, len(got.Episodes), plainRung(vid(8)))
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
