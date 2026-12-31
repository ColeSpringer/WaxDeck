package waxtapsource

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/syncsource"
	waxtap "github.com/colespringer/waxtap/v3"
)

// ages is what a real listing says of when its videos came out: how long ago
// by YouTube's clock, rounded down in one calendar unit, which WaxTap counts
// back from this server's.
type ages struct{ youtube, server func() time.Time }

// of is the age of a video made at made as the listing has it at place, its
// hundreds each a page read a second after the last.
func (a *ages) of(made time.Time, place int) (time.Time, waxtap.DatePrecision) {
	if made.IsZero() {
		return time.Time{}, waxtap.PrecisionUnknown
	}
	read := time.Duration(place/100) * time.Second
	now, here := a.youtube().UTC().Add(read), a.server().UTC().Add(read)
	days := func(per int) func(time.Time, int) time.Time {
		return func(t time.Time, n int) time.Time { return t.AddDate(0, 0, -n*per) }
	}
	for _, u := range []struct {
		precision waxtap.DatePrecision
		least     int
		back      func(from time.Time, n int) time.Time
	}{
		{waxtap.PrecisionYear, 1, func(t time.Time, n int) time.Time { return t.AddDate(-n, 0, 0) }},
		{waxtap.PrecisionMonth, 1, func(t time.Time, n int) time.Time { return t.AddDate(0, -n, 0) }},
		{waxtap.PrecisionWeek, 2, days(7)},
		{waxtap.PrecisionDay, 1, days(1)},
		{waxtap.PrecisionHour, 1, func(t time.Time, n int) time.Time { return t.Add(-time.Duration(n) * time.Hour) }},
		{waxtap.PrecisionMinute, 1, func(t time.Time, n int) time.Time { return t.Add(-time.Duration(n) * time.Minute) }},
	} {
		n := 0
		for !made.After(u.back(now, n+1)) {
			n++
		}
		if n >= u.least {
			return u.back(here, n).Truncate(time.Second), u.precision
		}
	}
	return here.Truncate(time.Second), waxtap.PrecisionSecond
}

// madeAt is when a video came out, zero where the fake does not say.
func (f *fakeTap) madeAt(id string) time.Time {
	if at, ok := f.made[id]; ok {
		return at
	}
	if v, ok := f.infos[id]; ok {
		return v.PublishDate
	}
	return time.Time{}
}

// agedList is playlistFake whose listings say how old each video is, video n
// made at made(n). pendingProvider's clock is YouTube's and the server's.
func agedList(n int, made func(n int) time.Time, order ...int) (*fakeTap, func(order ...int)) {
	f, arrange := playlistFake(n, order...)
	f.ages, f.made = &ages{}, map[string]time.Time{}
	for v := 1; v <= n; v++ {
		at := made(v).Truncate(time.Second)
		f.made[vid(v)], f.infos[vid(v)].PublishDate = at, at
	}
	return f, arrange
}

// start is when pendingProvider's clock starts.
var start = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// every is video n of newest made so long before start, days apart.
func every(newest int, days float64) func(n int) time.Time {
	return func(n int) time.Time {
		return start.Add(-time.Duration((float64(newest-n)*days + 0.3) * 24 * float64(time.Hour)))
	}
}

// checkDates says each video numbered has a date, exact where it was looked
// up, and otherwise known to within the unit its list said, or closer.
func (s *followed) checkDates(when string, lookedUp, listed []int) {
	s.t.Helper()
	dates := s.dates()
	for _, n := range lookedUp {
		if at := dates[vid(n)]; !at.Equal(s.f.infos[vid(n)].PublishDate) {
			s.t.Errorf("%s: %s is dated %v, want YouTube's %v", when, vid(n), at, s.f.infos[vid(n)].PublishDate)
		}
	}
	for _, n := range listed {
		at, made := dates[vid(n)], s.f.madeAt(vid(n))
		p := syncsource.PrecisionOf(at)
		if at.IsZero() || p == syncsource.DateExact {
			s.t.Errorf("%s: %s is dated %v, to within %q; want its age's", when, vid(n), at, p)
			continue
		}
		if off := at.Sub(made).Abs(); off > within(p) {
			s.t.Errorf("%s: %s is dated %v to within a %s, made %v", when, vid(n), at, p, made)
		}
	}
}

// dates is when the show says each of its videos came out, but for those it
// has no date for.
func (s *followed) dates() map[string]time.Time {
	s.t.Helper()
	out := map[string]time.Time{}
	for _, ep := range s.episodes() {
		if ep.PubDateNS != 0 {
			out[ep.GUID] = time.Unix(0, ep.PubDateNS)
		}
	}
	return out
}

// within is the most a date of a precision is off by.
func within(p syncsource.DatePrecision) time.Duration {
	const day = 24 * time.Hour
	return map[syncsource.DatePrecision]time.Duration{
		syncsource.DateToDay: day, syncsource.DateToWeek: 7 * day,
		syncsource.DateToMonth: 31 * day, syncsource.DateToYear: 366 * day,
	}[p]
}

// A channel followed with more uploads than are looked up has a date for each,
// and runs in the channel's order: hundreds say "1 year ago" alike, and each
// page of the list is read a little later than the one over it.
func TestAFollowedChannelsUploadsAreDatedByTheirAge(t *testing.T) {
	t.Parallel()
	f, arrange := agedList(400, every(400, 2.5))
	f.playlist.ID = examplePlaylist
	arrange(descending(400, 1)...)
	s := follow(t, f)
	s.checkOrder("followed", descending(400, 1)...)
	s.checkDates("followed", numbers(376, 400), numbers(1, 375))
	// Made two or three days apart, those of an age are spread over it, so a
	// year of them is not dated alike.
	dates := s.dates()
	for n := 100; n <= 375; n++ {
		if off := dates[vid(n)].Sub(f.made[vid(n)]).Abs(); off > 40*24*time.Hour {
			t.Errorf("%s is dated %v, made %v", vid(n), dates[vid(n)], f.made[vid(n)])
		}
	}
	s.poll()
	s.checkOrder("polled", descending(400, 1)...)
	if s.older != nil {
		t.Errorf("a quiet poll told of older ones: %v", s.older)
	}
}

// The year a video's age gives is the one it was made in as a rule, whatever
// the time of the year: "1 year ago" in January is the year before last.
func TestAnAgeOfAYearInJanuaryIsOfTheYearBefore(t *testing.T) {
	t.Parallel()
	january := time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)
	f, arrange := agedList(40, func(n int) time.Time {
		if n <= 2 {
			return time.Date(2025, time.Month(4+4*n), 10, 0, 0, 0, 0, time.UTC)
		}
		return january.AddDate(0, 0, n-41)
	})
	f.playlist.ID = examplePlaylist
	arrange(descending(40, 1)...)
	s := followAt(t, f, january)
	for n := 1; n <= 2; n++ {
		if at := s.published(n); at.Year() != 2025 || syncsource.PrecisionOf(at) != syncsource.DateToYear {
			t.Errorf("%s is dated %v to within a %s, want some time in 2025, to within a year", vid(n), at, syncsource.PrecisionOf(at))
		}
	}
}

// A playlist's videos are dated by their age wherever its owner put them, and
// those of one age run the way the list does.
func TestAPlaylistsVideosAreDatedByTheirAge(t *testing.T) {
	t.Parallel()
	shuffled := numbers(1, 200)
	rand.New(rand.NewPCG(7, 0)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	for name, tc := range map[string]struct {
		order  []int
		sorted bool
	}{
		"newest first": {descending(200, 1), true},
		"oldest first": {numbers(1, 200), true},
		"in no order":  {shuffled, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, arrange := agedList(200, every(200, 9))
			arrange(tc.order...)
			s := follow(t, f)
			s.checkDates("followed", tc.order[:enrichLimit], tc.order[enrichLimit:])
			if tc.sorted {
				s.checkOrder("followed", descending(200, 1)...)
			}
			s.poll()
			s.checkDates("polled", tc.order[:enrichLimit], tc.order[enrichLimit:])
		})
	}
}

// What a playlist brings that was there before, more than is looked up, comes
// with a date too, and is still no news.
func TestThePartOfAPlaylistThatComesIntoViewIsDated(t *testing.T) {
	t.Parallel()
	f, arrange := agedList(180, every(180, 3))
	arrange(descending(180, 1)...)
	s := followUpTo(t, f, 100)
	arrange(descending(140, 1)...)
	s.poll()
	s.checkDates("polled", numbers(56, 80), numbers(41, 55))
	if len(s.older) != 40 {
		t.Errorf("told of as older: %v, want the forty that came into view", s.older)
	}
}

// Uploads past a poll's lookups, or whose lookup YouTube put off or answered
// without a date, are dated by their age and come over all the show has.
func TestNewUploadsAreDatedByTheirAge(t *testing.T) {
	t.Parallel()
	for name, refuse := range map[string]func(f *fakeTap){
		"past the lookups": func(*fakeTap) {},
		"put off": func(f *fakeTap) {
			for n := 21; n <= 60; n++ {
				f.infoErrs[vid(n)] = waxtap.ErrTemporarilyUnavailable
			}
		},
		"answered without a date": func(f *fakeTap) {
			for n := 21; n <= 60; n++ {
				f.infos[vid(n)].PublishDate = time.Time{}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Forty in the three days the server was off, one just after the
			// last poll.
			f, arrange := agedList(60, func(n int) time.Time {
				if n <= 20 {
					return start.AddDate(0, 0, 2*(n-20)).Add(-time.Hour)
				}
				return start.Add(time.Duration(n-20)*100*time.Minute - 98*time.Minute)
			})
			f.playlist.ID = examplePlaylist
			f.infoErrs = map[string]error{}
			arrange(descending(20, 1)...)
			s := follow(t, f)
			refuse(f)
			arrange(descending(60, 1)...)
			*s.clock = s.clock.AddDate(0, 0, 3)
			s.poll()
			s.checkOrder("polled", descending(60, 1)...)
			dates := s.dates()
			for n := 21; n <= 60; n++ {
				if off := dates[vid(n)].Sub(f.made[vid(n)]).Abs(); off > 24*time.Hour {
					t.Errorf("%s is dated %v, made %v", vid(n), dates[vid(n)], f.made[vid(n)])
				}
			}
			f.infoErrs = nil
			s.poll()
			s.checkOrder("polled again", descending(60, 1)...)
		})
	}
}

// A show followed while its list said no ages, as after YouTube words them
// anew, gets its dates once the list says them again, all of it older.
func TestAShowWithoutDatesGetsThemOnceItsListSaysThem(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		id    string
		first []int
		then  []int
	}{
		"a channel":  {examplePlaylist, descending(120, 1), descending(121, 1)},
		"a playlist": {"PLexample0123456789abcd", numbers(1, 120), numbers(1, 121)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, arrange := agedList(121, every(120, 5))
			f.playlist.ID = tc.id
			f.made[vid(121)] = start.Add(20 * time.Minute)
			f.infos[vid(121)].PublishDate = f.made[vid(121)]
			said := f.ages
			f.ages = nil
			arrange(tc.first...)
			s := follow(t, f)
			bare := tc.first[enrichLimit:]
			for _, n := range bare {
				if at := s.published(n); !at.IsZero() {
					t.Fatalf("with no age to go by %s is dated %v", vid(n), at)
				}
			}
			f.ages = said
			said.youtube, said.server = func() time.Time { return *s.clock }, func() time.Time { return s.p.now() }
			arrange(tc.then...)
			s.poll()
			s.checkDates("said again", append([]int{121}, tc.first[:enrichLimit]...), bare)
			s.checkOrder("said again", descending(121, 1)...)
			if s.older != nil {
				t.Errorf("told of as older: %v", s.older)
			}
			listed := len(f.enumURLs)
			s.poll()
			s.poll()
			if n := len(f.enumURLs) - listed; tc.id == examplePlaylist && n != 2 {
				t.Errorf("two quiet polls listed the channel %d times", n)
			}
		})
	}
}

// A channel that uploads nothing more has its videos dated at the next poll
// all the same, and the quiet ones after that read no more than its top.
func TestAQuietChannelsVideosAreDatedToo(t *testing.T) {
	t.Parallel()
	f, arrange := agedList(120, every(120, 5))
	f.playlist.ID = examplePlaylist
	said := f.ages
	f.ages = nil
	arrange(descending(120, 1)...)
	s := follow(t, f)
	f.ages = said
	said.youtube, said.server = func() time.Time { return *s.clock }, func() time.Time { return s.p.now() }
	s.poll()
	s.checkDates("polled", numbers(96, 120), numbers(1, 95))
	s.checkOrder("polled", descending(120, 1)...)
	if s.older != nil {
		t.Errorf("told of as older: %v", s.older)
	}
	listed := len(f.enumURLs)
	s.poll()
	s.poll()
	if n := len(f.enumURLs) - listed; n != 2 {
		t.Errorf("two quiet polls listed the channel %d times", n)
	}
}

// A date given by an age that a late arrival puts out of its place moves no
// further than that takes, and is known as closely as before, though the list
// has said "2 months ago" of it by then. So does one that says no unit.
func TestADatePutOutOfPlaceMovesNoFurtherThanItHasTo(t *testing.T) {
	t.Parallel()
	t.Run("by its age", func(t *testing.T) { t.Parallel(); datePutOutOfPlace(t, 0) })
	t.Run("without a unit", func(t *testing.T) { t.Parallel(); datePutOutOfPlace(t, 250*time.Millisecond) })
}

// datePutOutOfPlace is that of a date the catalog holds so far past what it
// was given.
func datePutOutOfPlace(t *testing.T, past time.Duration) {
	const day = 24 * time.Hour
	f, arrange := agedList(34, func(n int) time.Time {
		if n <= 4 {
			return start.AddDate(0, 0, -30*(5-n))
		}
		return start.Add(time.Duration(n) * time.Hour) // all in the two days before the next poll
	})
	f.playlist.ID = examplePlaylist
	arrange(descending(4, 1)...)
	s := follow(t, f)
	// 6 is past the lookups, and 7, over it, a stream still on.
	arrange(descending(34, 1)...)
	f.playlist.Entries[34-7].LiveStatus = waxtap.LiveNow
	*s.clock = s.clock.Add(47 * time.Hour)
	s.poll()
	given := s.published(6)
	if syncsource.PrecisionOf(given) != syncsource.DateToDay {
		t.Fatalf("6 is dated %v to within a %s, want a day", given, syncsource.PrecisionOf(given))
	}
	if past > 0 {
		given = given.Truncate(time.Second).Add(past)
		s.p.AskCatalog(func(ctx context.Context, id string) (*syncsource.HeldShow, error) {
			show, err := s.held(ctx, id)
			if err == nil && show.Episodes[vid(6)].Published.Equal(s.published(6)) {
				h := show.Episodes[vid(6)]
				h.Published = given
				show.Episodes[vid(6)] = h
			}
			return show, err
		})
	}
	// It ends two months later, with a date under the one given to 6.
	arrange(descending(34, 1)...)
	f.infos[vid(7)].PublishDate = given.Add(-time.Hour).Truncate(time.Second)
	f.made[vid(7)] = f.infos[vid(7)].PublishDate
	f.made[vid(6)] = f.made[vid(7)].Add(-time.Minute)
	*s.clock = s.clock.AddDate(0, 2, 0)
	s.poll()
	s.checkPlaces("answered")
	s.checkDetails("answered", 7)
	at := s.published(6)
	if syncsource.PrecisionOf(at) != syncsource.DateToDay || given.Sub(at) > day {
		t.Errorf("6 is dated %v to within a %s, want just under 7, %v, to within a day", at, syncsource.PrecisionOf(at), s.published(7))
	}
}

// A video taken down while YouTube puts lookups off, which keeps a poll at
// the last video it looked up, says nothing of where the ones listed below it
// belong: they keep the dates their ages gave them.
func TestAVideoTakenDownMovesNoOthersDate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answered  int  // of the newest, a poll
		unwatched bool // the last one looked up is for the channel's members, which no show has
	}{
		"every lookup put off":             {},
		"the newest looked up":             {answered: 5},
		"over one that is not in the show": {unwatched: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Two a day, ten of them since the show was followed.
			f, arrange := agedList(62, func(n int) time.Time { return start.Add(time.Duration(n-50)*12*time.Hour - time.Hour) })
			f.playlist.ID = examplePlaylist
			f.infoErrs = map[string]error{}
			if tc.unwatched {
				f.infoErrs[vid(50)] = waxtap.ErrMembersOnly
			}
			putOff := func(to int) {
				for n := 51; n <= to; n++ {
					f.infoErrs[vid(n)] = waxtap.ErrTemporarilyUnavailable
				}
				for n := to - tc.answered + 1; n <= to; n++ {
					delete(f.infoErrs, vid(n))
				}
			}
			arrange(descending(50, 1)...)
			s := follow(t, f)
			putOff(60)
			arrange(descending(60, 1)...)
			*s.clock = start.Add(5 * 24 * time.Hour)
			s.poll()
			was := s.dates()
			putOff(62)
			arrange(descending(62, 1, 59)...)
			*s.clock = start.Add(6 * 24 * time.Hour)
			s.poll()
			for n := 51; n <= 60; n++ {
				if at := s.published(n); !at.Equal(was[vid(n)]) && !at.Equal(f.made[vid(n)]) {
					t.Errorf("%s was dated %v and is %v, made %v", vid(n), was[vid(n)], at, f.made[vid(n)])
				}
			}
			for n := 61; n <= 62; n++ {
				if off := s.published(n).Sub(f.made[vid(n)]).Abs(); off > 24*time.Hour {
					t.Errorf("%s is dated %v, made %v", vid(n), s.published(n), f.made[vid(n)])
				}
			}
		})
	}
}

// A channel whose videos have no date is read whole for them again where that
// failed, and in a while where its list said nothing: YouTube words an age
// anew for a time.
func TestAChannelWithoutDatesIsReadForThemAgain(t *testing.T) {
	t.Parallel()
	// Polls, a day apart.
	for name, tc := range map[string]struct{ unread, failing, dated int }{
		"after more than a week unread": {unread: 9, dated: 7},
		"after a failed read":           {failing: 1, dated: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, arrange := agedList(60, func(n int) time.Time { return start.Add(time.Duration(n-40)*24*time.Hour - time.Hour) })
			f.playlist.ID = examplePlaylist
			said := f.ages
			f.ages = nil
			newest := 40
			arrange(descending(newest, 1)...)
			s := follow(t, f)
			said.youtube, said.server = func() time.Time { return *s.clock }, func() time.Time { return s.p.now() }
			day := func() {
				newest++
				*s.clock = s.clock.AddDate(0, 0, 1)
				arrange(descending(newest, 1)...)
				s.poll()
			}
			for range tc.unread {
				day()
			}
			f.ages = said
			f.listErr = errors.New("connection reset by peer")
			for range tc.failing {
				day()
			}
			f.listErr = nil
			listed := len(f.enumURLs)
			for range tc.dated {
				day()
			}
			for n := 1; n <= 40; n++ {
				if s.published(n).IsZero() {
					t.Fatalf("%s still has no date", vid(n))
				}
			}
			s.checkOrder("dated", descending(newest, 1)...)
			if n := len(f.enumURLs) - listed; n != tc.dated+1 {
				t.Errorf("%d polls listed the channel %d times, want it read whole once", tc.dated, n)
			}
		})
	}
}

// A channel followed before its videos were dated by their ages is read whole
// for those once and for all, though there be nothing in it to date.
func TestAChannelIsReadWholeForItsAgesOnce(t *testing.T) {
	t.Parallel()
	for _, videos := range []int{20, 60} {
		t.Run(strconv.Itoa(videos), func(t *testing.T) {
			t.Parallel()
			f, arrange := agedList(videos, every(videos, 5))
			f.playlist.ID = examplePlaylist
			arrange(descending(videos, 1)...)
			s := followBefore(t, f)
			var listed []int
			for range 3 {
				before := len(f.enumURLs)
				s.poll()
				listed = append(listed, len(f.enumURLs)-before)
			}
			if !slices.Equal(listed, []int{2, 1, 1}) {
				t.Errorf("three polls listed the channel %v times, want it read whole at the first alone", listed)
			}
			s.checkDates("polled", numbers(max(videos-24, 1), videos), numbers(1, videos-25))
		})
	}
}

// A show with a video that has no date and is no longer listed reads its list
// whole for it once: not at every upload, nor as the server starts again, nor
// in a while.
func TestAVideoThatStaysWithoutADateCostsOneReading(t *testing.T) {
	t.Parallel()
	f, arrange := agedList(64, every(60, 5))
	f.playlist.ID = examplePlaylist
	said := f.ages
	f.ages = nil
	arrange(descending(60, 1)...)
	s := follow(t, f)
	f.ages = said
	said.youtube, said.server = func() time.Time { return *s.clock }, func() time.Time { return s.p.now() }
	var listed []int
	for n := 61; n <= 64; n++ {
		switch n {
		case 63:
			s.restart()
		case 64:
			*s.clock = s.clock.AddDate(0, 0, 30)
		}
		at := s.clock.Add(time.Minute)
		f.made[vid(n)], f.infos[vid(n)].PublishDate = at, at
		arrange(descending(n, 1, 20)...) // taken down
		before := len(f.enumURLs)
		s.poll()
		listed = append(listed, len(f.enumURLs)-before)
	}
	if !slices.Equal(listed, []int{2, 1, 1, 1}) {
		t.Errorf("four polls listed the channel %v times, want it read whole at the first alone", listed)
	}
	if at := s.published(20); !at.IsZero() {
		t.Errorf("one no longer listed is dated %v", at)
	}
	s.checkDates("polled", nil, numbers(1, 35, 20))
}

// Whatever YouTube answers of a channel, its clock and the server's apart or
// not, the show has the channel's order after every poll and no video without
// a date, each about when it was made.
func TestADatedChannelKeepsItsOrderThroughTrouble(t *testing.T) {
	t.Parallel()
	refusals := []error{waxtap.ErrTemporarilyUnavailable, waxtap.ErrLoginRequired, waxtap.ErrNoAudioFormats, deadErr()}
	for seed := range uint64(12) {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(seed, 1))
			apart := []float64{0.2, 1, 4, 30}[r.IntN(4)]
			const had = 60
			f, arrange := agedList(300, every(had, apart))
			f.playlist.ID = examplePlaylist
			newest, on, gone := had, map[int]bool{}, map[int]bool{}
			list := func(refuse bool) {
				arrange(slices.DeleteFunc(descending(newest, 1), func(n int) bool { return gone[n] })...)
				f.infoErrs = map[string]error{}
				of, from := r.IntN(4), r.IntN(newest) // none, a third of them or all, up to a place
				for i := range f.playlist.Entries {
					e := &f.playlist.Entries[i]
					n, _ := strconv.Atoi(e.VideoID[3:])
					if refuse && (of == 1 && r.IntN(3) == 0 || of == 2 && n < from || of == 3) {
						f.infoErrs[e.VideoID] = refusals[r.IntN(len(refusals))]
					}
					if on[n] {
						e.LiveStatus, f.infoErrs[e.VideoID] = waxtap.LiveNow, waxtap.ErrLiveContent
					}
				}
			}
			list(true)
			s := follow(t, f)
			if off := time.Duration(r.IntN(3)-1) * 5 * time.Hour; seed%4 == 3 && off != 0 {
				s.p.now = func() time.Time { return s.clock.Add(off) }
			}
			check := func(when string) {
				t.Helper()
				s.checkPlaces(when)
				dates := s.dates()
				for _, id := range s.guids() {
					at := dates[id]
					if at.IsZero() {
						t.Errorf("%s: %s has no date", when, id)
					} else if off := at.Sub(f.made[id]).Abs(); off > within(syncsource.PrecisionOf(at))+6*time.Hour {
						t.Errorf("%s: %s is dated %v, made %v", when, id, at, f.made[id])
					}
				}
			}
			check("followed")
			for i := range 6 {
				last, uploads := *s.clock, []int{0, 1, 4, 30, 38}[r.IntN(5)]
				if r.IntN(3) == 0 {
					*s.clock = s.clock.AddDate(0, 0, r.IntN(20)) // the server was off
				}
				between := max(s.clock.Sub(last)/time.Duration(uploads+1), time.Minute)
				for made := range uploads {
					newest++
					at := last.Add(time.Duration(made+1) * between).Truncate(time.Second)
					f.made[vid(newest)], f.infos[vid(newest)].PublishDate = at, at
					if r.IntN(8) == 0 {
						f.infos[vid(newest)].PublishDate = time.Time{} // its lookup does not say
					}
					on[newest] = r.IntN(12) == 0
				}
				if r.IntN(4) == 0 {
					gone[newest-r.IntN(6)] = true
				}
				list(true)
				if r.IntN(6) == 0 {
					s.pollInVain()
				}
				if r.IntN(6) == 0 {
					f.listErr = errors.New("connection reset")
				}
				s.poll()
				f.listErr = nil
				check(fmt.Sprintf("poll %d", i+1))
				for _, n := range slices.Sorted(maps.Keys(on)) {
					if r.IntN(3) == 0 {
						delete(on, n)
					}
				}
			}
			clear(on)
			list(false)
			// All the channel lists come, and what the show has by then stays.
			waits := func() bool {
				have := s.guids()
				return slices.ContainsFunc(f.playlist.Entries, func(e waxtap.PlaylistEntry) bool { return !slices.Contains(have, e.VideoID) })
			}
			for i := 0; i < 40 && waits(); i++ {
				s.poll()
				check(fmt.Sprintf("answered, poll %d", i+1))
			}
			if waits() {
				t.Errorf("the show has %d uploads, the channel %d", len(s.guids()), len(f.playlist.Entries))
			}
		})
	}
}

// Every episode carries the year of its date, whether its lookup, its
// list's age or the poll that found it gave that.
func TestEveryDatedEpisodeHasTheYearOfItsDate(t *testing.T) {
	t.Parallel()
	check := func(s *followed, when string, want int) {
		t.Helper()
		dated, years := 0, map[int]bool{}
		for _, ep := range s.episodes() {
			if ep.PubDateNS == 0 {
				continue
			}
			dated++
			year := time.Unix(0, ep.PubDateNS).UTC().Year()
			years[year] = true
			if ep.Year != year {
				t.Errorf("%s: %s of %v has the year %d", when, ep.GUID, time.Unix(0, ep.PubDateNS).UTC(), ep.Year)
				return
			}
		}
		if dated != want || len(years) < 2 {
			t.Errorf("%s: %d dated over %d years, want %d over two or more", when, dated, len(years), want)
		}
	}

	f, arrange := agedList(120, every(120, 5))
	f.playlist.ID = examplePlaylist
	arrange(descending(120, 1)...)
	check(follow(t, f), "looked up and by age", 120)

	// With neither a lookup's date nor an age, the poll that finds one dates it.
	f, arrange = agedList(enrichLimit+1, every(enrichLimit, 40))
	f.playlist.ID, f.ages = examplePlaylist, nil
	arrange(descending(enrichLimit, 1)...)
	s := follow(t, f)
	f.infos[vid(enrichLimit+1)].PublishDate = time.Time{}
	arrange(descending(enrichLimit+1, 1)...)
	s.poll()
	check(s, "by the poll", enrichLimit+1)
}
