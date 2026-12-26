package flow

import (
	"testing"

	"github.com/colespringer/waxflow/client"
)

// track is a source on an album, by its number and its disc.
func track(no int, on ...func(*Source)) Source {
	src := Source{AlbumPID: "ALBUM1", TrackNo: no, DurationMS: 214_000}
	for _, set := range on {
		set(&src)
	}
	return src
}

func disc(n int) func(*Source)       { return func(s *Source) { s.DiscNo = n } }
func album(pid string) func(*Source) { return func(s *Source) { s.AlbumPID = pid } }
func lasts(ms int64) func(*Source)   { return func(s *Source) { s.DurationMS = ms } }
func fadingCaps(takes bool) *client.Caps {
	return &client.Caps{Delivery: client.CapsDelivery{TimelineMemberCrossfades: takes}}
}

// The app's own table (seam_policy_test.dart) holds the same cases: a queue
// sounds alike whoever plays it.
func TestACrossfadeJoinsTheTracksOfAnAlbum(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		from, into Source
		joins      bool
	}{
		{"the next track of the album", track(3), track(4), true},
		{"the same on a later disc", track(3, disc(2)), track(4, disc(2)), true},
		{"disc two after a disc unnumbered", track(9), track(1, disc(2)), true},
		{"disc one named on one side", track(3), track(4, disc(1)), true},
		{"the next disc from its second", track(9), track(2, disc(2)), false},
		{"two discs on", track(9, disc(1)), track(1, disc(3)), false},
		{"a track further on", track(3), track(5), false},
		{"the track before", track(4), track(3), false},
		{"the first again, the album over", track(9), track(1), false},
		{"the same number of another album", track(3), track(4, album("ALBUM2")), false},
		{"a track with no number", track(3), track(0), false},
		{"one after a track with no number", track(0), track(1), false},
		{"two tracks of no album", track(1, album("")), track(2, album("")), false},
	} {
		want := 6.0
		if c.joins {
			want = 0
		}
		if got := seamFade(fadingCaps(true), c.from, c.into, 6); got != want {
			t.Errorf("%s: fades for %v s, want %v", c.name, got, want)
		}
	}
}

func TestAFadeIsAtMostAThirdOfEitherTrack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		from, into int64
		asked      float64
		want       float64
	}{
		{"room for it in both", 180_000, 36_000, 12, 12},
		{"into an interlude", 180_000, 10_000, 12, 3.333},
		{"out of one", 10_000, 180_000, 12, 3.333},
		{"a length nobody knows", 180_000, 0, 6, 6},
		{"no fade asked for", 180_000, 10_000, 0, 0},
		{"a length no millisecond names", 180_000, 180_000, 4.56789, 4.568},
	} {
		got := seamFade(fadingCaps(true), track(1, lasts(c.from)), track(5, lasts(c.into)), c.asked)
		if got != c.want {
			t.Errorf("%s: fades for %v s, want %v", c.name, got, c.want)
		}
	}
	if got := seamFade(fadingCaps(false), track(1), track(5), 6); got != 0 {
		t.Errorf("an engine that takes no fade per member is asked for %v s", got)
	}
}
