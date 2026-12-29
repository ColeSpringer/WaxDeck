package match

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// library is the releases held, by group.
type library map[string][]string

func (l library) Holds(mbid string) bool {
	for _, ids := range l {
		if slices.Contains(ids, mbid) {
			return true
		}
	}
	return false
}

func (l library) OfGroup(group string) []string { return l[group] }

// inGroup files a release under a group.
func inGroup(group string, r *Release) *Release {
	r.ReleaseGroupMBID = group
	return r
}

func storedIDs(p *Proposal) []string {
	var ids []string
	for _, m := range p.Candidates {
		ids = append(ids, m.Release.MBID)
	}
	return ids
}

func TestPreferHeld(t *testing.T) {
	song := map[int]string{0: "rec"}
	album := map[int]string{0: "rec", 1: "rec2"}
	top := Contender{MBID: "top", Distance: 0.01, Recordings: song}
	held := Contender{MBID: "held", Distance: 0.02, Recordings: song, Joins: true}
	with := func(c Contender, f func(*Contender)) Contender { f(&c); return c }
	for name, c := range map[string]struct {
		ranked []Contender
		tagged string
		want   int
	}{
		"none":              {nil, "", 0},
		"near tied":         {[]Contender{top, held}, "", 1},
		"the top is held":   {[]Contender{with(top, func(c *Contender) { c.Joins = true }), held}, "", 0},
		"too far":           {[]Contender{top, with(held, func(c *Contender) { c.Distance = 0.04 })}, "", 0},
		"far from the best": {[]Contender{with(top, func(c *Contender) { c.Distance = 0.03 }), with(top, func(c *Contender) { c.Distance = 0 }), with(held, func(c *Contender) { c.Distance = 0.03 })}, "", 0},
		"another recording": {[]Contender{top, with(held, func(c *Contender) { c.Recordings = map[int]string{0: "live"} })}, "", 0},
		"a file unpaired":   {[]Contender{top, with(held, func(c *Contender) { c.Recordings = nil })}, "", 0},
		"has the track":     {[]Contender{top, with(held, func(c *Contender) { c.Joins = false })}, "", 0},
		"tagged as another": {[]Contender{top, held}, "top", 0},
		"tagged as it":      {[]Contender{top, held}, "held", 1},
		// An id speaks for the release it names, where that fits as well.
		"tagged as one not there": {[]Contender{top, held}, "gone", 1},
		"tagged as one far off":   {[]Contender{top, held, with(top, func(c *Contender) { c.MBID, c.Distance = "far", 0.3 })}, "far", 1},
		"the closest held":        {[]Contender{top, with(held, func(c *Contender) { c.Distance = 0.025 }), held}, "", 2},
		// An eight-track CD beside one bonus track of its deluxe edition.
		"a whole album":          {[]Contender{with(top, func(c *Contender) { c.Recordings, c.Whole = album, true }), with(held, func(c *Contender) { c.Recordings = album })}, "", 0},
		"some songs of an album": {[]Contender{with(top, func(c *Contender) { c.Recordings = album }), with(held, func(c *Contender) { c.Recordings = album })}, "", 1},
		"a song out as a single": {[]Contender{with(top, func(c *Contender) { c.Whole = true }), held}, "", 1},
		"whole on the held one":  {[]Contender{with(top, func(c *Contender) { c.Recordings = album }), with(held, func(c *Contender) { c.Recordings, c.Whole = album, true })}, "", 1},
	} {
		if got := PreferHeld(c.ranked, c.tagged); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

func TestWithoutMissing(t *testing.T) {
	got := WithoutMissing([]Component{{"artist", 0, 3}, {"title", 0.5, 1}, {"missing", 1, 9}})
	if got != 0.125 {
		t.Errorf("distance %v, want 0.125", got)
	}
}

// An album's second song: the lookups find other editions, or rank the one the
// library holds past the cut, and it is offered all the same.
func TestIdentifyOffersTheHeldEdition(t *testing.T) {
	song := func(mbid, group string, dur float64) *Release {
		return inGroup(group, songOn(mbid, "Band", "Song", "r1", dur))
	}
	browsed := func(n int) map[string][]*Release {
		var rs []*Release
		for i := range n {
			rs = append(rs, song("e"+itoa(i+1), "g1", 200))
		}
		return map[string][]*Release{"g1": rs}
	}
	print1 := map[string][]FingerprintHit{"fp-1": {{RecordingMBID: "r1", ReleaseGroupMBIDs: []string{"g1"}, Score: 1}}}
	for _, c := range []struct {
		name  string
		src   *fakeSource
		held  library
		want  []string
		asked []string
	}{
		{
			name: "outside the search",
			src: &fakeSource{
				recordingHits: map[string][]*Release{"": {song("a", "g1", 200)}},
				releases:      map[string]*Release{"held": song("held", "g1", 200)},
			},
			held: library{"g1": {"held"}}, want: []string{"a", "held"}, asked: []string{"held"},
		},
		{
			name: "found already",
			src:  &fakeSource{recordingHits: map[string][]*Release{"": {song("a", "g1", 200), song("held", "g1", 200)}}},
			held: library{"g1": {"held"}}, want: []string{"a", "held"},
		},
		{
			name: "past the cut",
			src:  &fakeSource{fingerprints: print1, groups: browsed(9)},
			held: library{"g1": {"e8"}}, want: []string{"e1", "e2", "e3", "e4", "e5", "e8"},
		},
		{
			name: "two past the cut, the closest",
			src:  &fakeSource{fingerprints: print1, groups: browsed(9)},
			held: library{"g1": {"e9", "e8", "e7", "e2"}}, want: []string{"e1", "e2", "e3", "e4", "e5", "e7", "e8"},
		},
		{
			name: "two fetched, the closest candidate's group first",
			src: &fakeSource{
				recordingHits: map[string][]*Release{"": {song("far", "g2", 206), song("near", "g1", 200)}},
				releases: map[string]*Release{
					"h1": song("h1", "g1", 200), "h2": song("h2", "g2", 206), "h3": song("h3", "g2", 206),
				},
			},
			held: library{"g2": {"h2", "h3"}, "g1": {"h1"}}, want: []string{"near", "h1", "far", "h2"}, asked: []string{"h1", "h2"},
		},
		{
			name: "a group the library has nothing of",
			src:  &fakeSource{recordingHits: map[string][]*Release{"": {song("a", "g1", 200)}}},
			held: library{"g9": {"held"}}, want: []string{"a"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := looseSong("Band", "Song", 200)
			u.Held = c.held
			p, err := NewEngine(c.src, Config{}).Identify(context.Background(), u)
			if err != nil {
				t.Fatal(err)
			}
			if got := storedIDs(p); !slices.Equal(got, c.want) {
				t.Errorf("stored %q, want %q", got, c.want)
			}
			if !slices.Equal(c.src.asked, c.asked) {
				t.Errorf("looked up %q, want %q", c.src.asked, c.asked)
			}
			for _, m := range p.Candidates {
				if plain := Score(looseSong("Band", "Song", 200), m.Release, Weights{}); m.Distance != plain.Distance {
					t.Errorf("%s scores %v, want %v as if nothing were held", m.Release.MBID, m.Distance, plain.Distance)
				}
			}
		})
	}

	// Two loose files of one album: what they are both on goes before what the
	// first alone is on.
	t.Run("several files, listed", func(t *testing.T) {
		u := unitFor("Artist", "", "One", "Two")
		for i := range u.Tracks {
			delete(u.Tracks[i].Tags, "ALBUM")
		}
		u.Held = library{"gh": {"hits"}, "gm": {"more"}, "gl": {"live"}, "ga": {"deluxe"}}
		both := func(mbid string) *Release {
			r := release("Artist", "Album", 0, "One", "Two")
			r.MBID = mbid
			return inGroup("g"+mbid, r)
		}
		src := &fakeSource{
			recordingHits: map[string][]*Release{"": {both("album")}},
			recordingListed: []ListedRecording{
				{MBID: "take", Title: "One", Releases: []string{"live"}},
				{MBID: "rec-One", Title: "One", Releases: []string{"album", "hits", "more", "deluxe"}},
				{MBID: "rec-Two", Title: "Two", Releases: []string{"album", "deluxe"}},
			},
			releases: map[string]*Release{"hits": both("hits"), "more": both("more"), "live": both("live"), "deluxe": both("deluxe")},
		}
		if _, err := NewEngine(src, Config{}).Identify(context.Background(), u); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(src.asked, []string{"deluxe", "hits"}) {
			t.Fatalf("looked up %q, want the deluxe, then the hits", src.asked)
		}
	})

	t.Run("an album", func(t *testing.T) {
		found, held := release("Artist", "Album", 0, "One", "Two", "Three"), release("Artist", "Album", 0, "One", "Two", "Three")
		found.MBID, held.MBID = "found", "held"
		u := engineUnit()
		u.Held = library{"g1": {"held"}}
		src := &fakeSource{searchHits: []*Release{inGroup("g1", found)}, releases: map[string]*Release{"held": inGroup("g1", held)}}
		p, err := NewEngine(src, Config{}).Identify(context.Background(), u)
		if err != nil || !slices.Equal(storedIDs(p), []string{"found", "held"}) {
			t.Fatalf("stored %q (err %v), want the held edition beside the one found", storedIDs(p), err)
		}
	})
}

// refusedOffer refuses the lookup of a release by id.
type refusedOffer struct{ fakeSource }

func (s *refusedOffer) ReleaseByMBID(ctx context.Context, mbid string) (*Release, error) {
	_, _ = s.fakeSource.ReleaseByMBID(ctx, mbid)
	return nil, errors.New("providers: musicbrainz.org: throttled")
}

// A held edition that could not be fetched is an offer lost, not evidence: the
// proposal is what it was without it.
func TestAFailedOfferLeavesTheDecision(t *testing.T) {
	src := &refusedOffer{fakeSource{recordingHits: map[string][]*Release{"": {inGroup("g1", songOn("a", "Band", "Song", "r1", 200))}}}}
	u := looseSong("Band", "Song", 200)
	u.Held = library{"g1": {"h1", "h2", "h3"}}
	p, err := NewEngine(src, Config{}).Identify(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(src.asked, []string{"h1", "h2"}) {
		t.Fatalf("looked up %q, want the two offers", src.asked)
	}
	if p.Incomplete() != nil || p.Decision != DecisionAutoApply || !slices.Equal(storedIDs(p), []string{"a"}) {
		t.Fatalf("incomplete %v, decision %v, stored %q; want the one found applied", p.Incomplete(), p.Decision, storedIDs(p))
	}
	if _, v := p.JudgeBest(Config{}); v != BestAcceptable {
		t.Fatalf("accept-best %v, want acceptable", v)
	}
}

// Nothing found is nothing to stand beside.
func TestNoOfferWithoutACandidate(t *testing.T) {
	u := looseSong("Band", "Song", 200)
	u.Held = library{"g1": {"held"}}
	src := &fakeSource{
		recordingListed: []ListedRecording{{MBID: "r1", Title: "Song", Artist: "Band", Releases: []string{"gone", "held"}}},
		releases:        map[string]*Release{"held": inGroup("g1", songOn("held", "Band", "Song", "r1", 200))},
	}
	p, err := NewEngine(src, Config{}).Identify(context.Background(), u)
	if err != nil || p.Decision != DecisionNoMatch || len(p.Candidates) != 0 {
		t.Fatalf("stored %q, %v (err %v), want no match", storedIDs(p), p.Decision, err)
	}
}

// contenders reads a proposal's candidates as the queue does, the held ones
// joinable.
func contenders(p *Proposal) []Contender {
	var out []Contender
	for i := range p.Candidates {
		m := &p.Candidates[i]
		out = append(out, Contender{
			MBID: m.Release.MBID, Distance: WithoutMissing(m.Components), Recordings: pairedRecordings(m),
			Joins: p.Unit.Held.Holds(m.Release.MBID),
		})
	}
	return out
}

// Identified, the held edition preferred, then decided on.
func TestIdentifyPrefersTheHeldEditionInANearTie(t *testing.T) {
	one := func(mbid, rec string, dur float64) *Release {
		return inGroup("g1", songOn(mbid, "Band", "Song", rec, dur))
	}
	compiled := func(r *Release) *Release { r.Compilation = true; return r }
	twice := func(r *Release) *Release {
		r.Tracks = append(r.Tracks, ReleaseTrack{RecordingMBID: "mono", Title: "Song", Disc: 1, Position: 2, DurationSec: r.Tracks[0].DurationSec})
		return r
	}
	song := looseSong("Band", "Song", 200)
	tagged := looseSong("Band", "Song", 200)
	tagged.Tracks[0].Tags["MUSICBRAINZ_ALBUMID"] = "a"
	album := func(mbid string, year int, titles ...string) *Release {
		r := release("Artist", "Album", year, titles...)
		r.MBID = mbid
		return inGroup("g1", r)
	}
	dated := engineUnit()
	for i := range dated.Tracks {
		dated.Tracks[i].Tags["DATE"] = "1997"
	}
	for _, c := range []struct {
		name       string
		unit       Unit
		found      []*Release
		pick       string
		top, taken Decision
	}{
		{"a tie", song, []*Release{one("a", "r1", 200), one("held", "r1", 200)}, "held", DecisionAutoApply, DecisionAutoApply},
		{"farther than the top", song, []*Release{one("a", "r1", 200), one("held", "r1", 203)}, "held", DecisionAutoApply, DecisionAutoApply},
		// The plain album is promoted past a closer compilation, which holds
		// the top back, never the edition chosen.
		{"a promoted top", song, []*Release{one("a", "r1", 203), compiled(one("b", "r1", 200)), compiled(one("held", "r1", 203))}, "held", DecisionReview, DecisionAutoApply},
		{"past the threshold", song, []*Release{one("a", "r1", 204), one("held", "r1", 204.8)}, "held", DecisionAutoApply, DecisionReview},
		{"another track of its title on it", song, []*Release{one("a", "r1", 200), twice(one("held", "r1", 200))}, "held", DecisionAutoApply, DecisionReview},
		{"another recording", song, []*Release{one("a", "r1", 200), one("held", "r2", 203)}, "a", DecisionReview, DecisionReview},
		{"files tagged with another release", tagged, []*Release{one("a", "r1", 200), one("held", "r1", 200)}, "a", DecisionAutoApply, DecisionAutoApply},
		{"an album", dated, []*Release{album("a", 1997, "One", "Two", "Three"), album("held", 1998, "One", "Two", "Three")}, "held", DecisionAutoApply, DecisionAutoApply},
		{"an album of a boxed set", dated, []*Release{album("a", 1997, "One", "Two", "Three"),
			album("held", 1997, "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine", "Ten")}, "held", DecisionAutoApply, DecisionReview},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := &fakeSource{releases: map[string]*Release{}, searchHits: c.found, recordingHits: map[string][]*Release{"": c.found}}
			for _, r := range c.found {
				src.releases[r.MBID] = r
			}
			c.unit.Held = library{"g1": {"held"}}
			p, err := NewEngine(src, Config{}).Identify(context.Background(), c.unit)
			if err != nil {
				t.Fatal(err)
			}
			if p.Best().Release.MBID != "a" || p.Decision != c.top {
				t.Fatalf("top %s (%v), want a (%v)", p.Best().Release.MBID, p.Decision, c.top)
			}
			picked := p.Candidates[PreferHeld(contenders(p), majorityTag(c.unit, "MUSICBRAINZ_ALBUMID"))].Release.MBID
			if picked != c.pick {
				t.Fatalf("picked %s, want %s", picked, c.pick)
			}
			if got := p.DecisionFor(picked); got != c.taken {
				t.Fatalf("decision for %s: %v, want %v", picked, got, c.taken)
			}
			if got := p.DecisionFor("elsewhere"); got != p.Decision {
				t.Fatalf("decision for a release not stored: %v, want %v", got, p.Decision)
			}
		})
	}
}

// A lookup that failed holds the chosen edition back as it does the top.
func TestDecisionForAnIncompleteGather(t *testing.T) {
	u := looseSong("Band", "Song", 200)
	u.Held = library{"g1": {"held"}}
	src := &throttledLookups{browse: true, fakeSource: fakeSource{
		fingerprints: map[string][]FingerprintHit{"fp-1": {{RecordingMBID: "r1", ReleaseGroupMBIDs: []string{"g1"}, Score: 1}}},
		recordingHits: map[string][]*Release{"": {
			inGroup("g1", songOn("a", "Band", "Song", "r1", 200)), inGroup("g1", songOn("held", "Band", "Song", "r1", 200)),
		}},
	}}
	p, err := NewEngine(src, Config{}).Identify(context.Background(), u)
	wantIncomplete(t, p, err, "a")
	if got := p.DecisionFor("held"); got != DecisionReview {
		t.Fatalf("decision for held: %v, want review", got)
	}
}

func TestOffersSong(t *testing.T) {
	demo := PairedTrack{Recording: "demo", Title: "Song (Demo)"}
	studio := PairedTrack{Recording: "studio", Title: "Song"}
	remaster := PairedTrack{Recording: "remaster", Title: "Song (2009 Remaster)"}
	for name, c := range map[string]struct {
		gathered []PairedTrack
		offer    PairedTrack
		want     bool
	}{
		"the same recording":            {[]PairedTrack{studio}, PairedTrack{Recording: "studio", Title: "Song (Album Version)"}, true},
		"the same title":                {[]PairedTrack{studio}, PairedTrack{Recording: "other", Title: "song feat. Somebody"}, true},
		"another song":                  {[]PairedTrack{demo}, PairedTrack{Recording: "other", Title: "Other"}, false},
		"the studio take for a demo":    {[]PairedTrack{demo}, studio, false},
		"found beside an edition of it": {[]PairedTrack{demo, studio}, studio, false},
		"the song under another title":  {[]PairedTrack{studio, {Recording: "remaster", Title: "Song"}}, remaster, true},
		"no recording, another title":   {[]PairedTrack{{Title: "Song"}}, PairedTrack{Title: "Other"}, false},
		"nothing paired":                {[]PairedTrack{studio}, PairedTrack{}, false},
		"nothing gathered":              {nil, studio, false},
	} {
		if got := OffersSong(c.gathered, c.offer); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// A deluxe edition's bonus track is on no standard edition: the one the
// library holds would put it in another song's place.
func TestIdentifyOffersOnlyAnEditionWithTheSong(t *testing.T) {
	edition := func(mbid string, tracks ...ReleaseTrack) *Release {
		r := &Release{MBID: mbid, ReleaseGroupMBID: "g1", Title: "Album", Artist: "Band"}
		for i, tr := range tracks {
			tr.Disc, tr.Position = 1, i+1
			r.Tracks = append(r.Tracks, tr)
		}
		return r
	}
	studio := ReleaseTrack{RecordingMBID: "studio", Title: "Song", DurationSec: 201}
	other := ReleaseTrack{RecordingMBID: "other", Title: "Other", DurationSec: 240}
	demo := ReleaseTrack{RecordingMBID: "demo", Title: "Song (Demo)", DurationSec: 200}
	again := ReleaseTrack{RecordingMBID: "again", Title: "Song (Demo)", DurationSec: 200}
	standard := func(mbid string) *Release { return edition(mbid, studio, other) }
	deluxe := func(mbid string) *Release { return edition(mbid, studio, other, demo) }
	for _, c := range []struct {
		name    string
		found   []*Release
		library map[string]*Release
		held    []string
		want    []string
	}{
		{"fetched without it", []*Release{deluxe("d1")}, map[string]*Release{"s1": standard("s1")}, []string{"s1"}, []string{"d1"}},
		{"fetched without it, beside another found", []*Release{deluxe("d1"), standard("s2")}, map[string]*Release{"s1": standard("s1")}, []string{"s1"}, []string{"d1", "s2"}},
		{"fetched with it", []*Release{deluxe("d1")}, map[string]*Release{"d2": deluxe("d2")}, []string{"d2"}, []string{"d1", "d2"}},
		{"fetched with another recording of its title", []*Release{deluxe("d1")}, map[string]*Release{"d2": edition("d2", studio, again)}, []string{"d2"}, []string{"d1", "d2"}},
		{"past the cut without it", []*Release{deluxe("d1"), deluxe("d2"), deluxe("d3"), deluxe("d4"), deluxe("d5"), deluxe("d6"), standard("s1")}, nil, []string{"d6", "s1"}, []string{"d1", "d2", "d3", "d4", "d5", "d6"}},
		{"within the cut without it", []*Release{deluxe("d1"), standard("s1")}, nil, []string{"s1"}, []string{"d1", "s1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := looseSong("Band", "Song (Demo)", 200)
			u.Held = library{"g1": c.held}
			p, err := NewEngine(&fakeSource{recordingHits: map[string][]*Release{"": c.found}, releases: c.library}, Config{}).Identify(context.Background(), u)
			if err != nil {
				t.Fatal(err)
			}
			if got := storedIDs(p); !slices.Equal(got, c.want) {
				t.Errorf("stored %q, want %q", got, c.want)
			}
		})
	}
}

// MusicBrainz answers a release merged since the album was filed under the id
// it was merged into. The library's id stands, or approving would file a
// second album.
func TestIdentifyKeepsTheLibrarysIDOfAMergedRelease(t *testing.T) {
	song := func(mbid string) *Release { return inGroup("g1", songOn(mbid, "Band", "Song", "r1", 200)) }
	many := func(n int) []*Release {
		var rs []*Release
		for i := range n {
			rs = append(rs, song("e"+itoa(i+1)))
		}
		return rs
	}
	for _, c := range []struct {
		name   string
		tagged string
		found  []*Release
		into   string
		held   library
		want   []string
	}{
		{"not found", "", []*Release{song("a")}, "new", library{"g1": {"old"}}, []string{"a", "old"}},
		{"found under its new id", "", []*Release{song("a"), song("new")}, "new", library{"g1": {"old"}}, []string{"a", "old"}},
		{"found past the cut", "", many(9), "e8", library{"g1": {"old"}}, []string{"e1", "e2", "e3", "e4", "e5", "old"}},
		{"files tagged with the new id", "new", []*Release{song("a")}, "new", library{"g1": {"old"}}, []string{"old", "a"}},
		{"files tagged with the old id", "old", []*Release{song("a")}, "new", library{"g1": {"old"}}, []string{"old", "a"}},
		{"held under both", "", []*Release{song("a")}, "new", library{"g1": {"old", "new"}}, []string{"a", "new"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := looseSong("Band", "Song", 200)
			if c.tagged != "" {
				u.Tracks[0].Tags["MUSICBRAINZ_ALBUMID"] = c.tagged
			}
			u.Held = c.held
			src := &fakeSource{
				recordingHits: map[string][]*Release{"": c.found},
				releases:      map[string]*Release{"old": song(c.into), "new": song("new")},
			}
			p, err := NewEngine(src, Config{}).Identify(context.Background(), u)
			if err != nil {
				t.Fatal(err)
			}
			if got := storedIDs(p); !slices.Equal(got, c.want) {
				t.Errorf("stored %q, want %q", got, c.want)
			}
			if p.Decision != DecisionAutoApply {
				t.Errorf("decision %v, want auto-apply", p.Decision)
			}
			if c.tagged != "" && p.Tagged != "old" {
				t.Errorf("tagged with %q, want the id it is stored under", p.Tagged)
			}
		})
	}
}

// spreadSource answers a recording search as the provider does: the releases
// SpreadReleases picks of its hits, all of them listed.
type spreadSource struct {
	fakeSource
	hits []SearchHit
}

// add lists a recording on releases.
func (s *spreadSource) add(rec string, dur float64, rs ...*Release) {
	h := SearchHit{Title: "Song"}
	for _, r := range rs {
		h.Releases = append(h.Releases, r.MBID)
		if s.releases == nil {
			s.releases = map[string]*Release{}
		}
		s.releases[r.MBID] = r
	}
	s.hits = append(s.hits, h)
	s.recordingListed = append(s.recordingListed, ListedRecording{MBID: rec, Title: "Song", Artist: "Band", Score: 100, DurationSec: dur, Releases: h.Releases})
}

func (s *spreadSource) SearchRecordings(_ context.Context, _, _, named, album string) (RecordingSearch, error) {
	res := RecordingSearch{Listed: s.recordingListed}
	ids := SpreadReleases(s.hits, named, album)
	for _, id := range ids {
		res.Releases = append(res.Releases, s.releases[id])
	}
	res.Capped = len(s.releases) > len(ids)
	return res, nil
}

// A song on its studio albums and on two compilations, beside other takes of
// it, and the library holding other albums the page lists: what is found is
// what an empty library finds, and the edition held is beside it.
func TestIdentifyFindsTheSameBesideTheAlbumsHeld(t *testing.T) {
	edition := func(mbid, group, rec string, dur float64, year int) *Release {
		r := inGroup(group, songOn(mbid, "Band", "Song", rec, dur))
		r.Year = year
		return r
	}
	compiled := func(r *Release) *Release { r.Compilation = true; return r }
	page := func(at int) *spreadSource {
		src := &spreadSource{}
		song := func() {
			src.add("song", 200, edition("s1", "gs", "song", 200, 1985), edition("s2", "gs2", "song", 200, 1985),
				compiled(edition("x1", "gx", "song", 200, 1998)), compiled(edition("x2", "gx", "song", 200, 2005)))
		}
		for i, take := range []string{"a", "b", "c"} {
			if i == at {
				song()
			}
			dur := 260 + 40*float64(i)
			src.add(take, dur, edition(take+"1", "g"+take, take, dur, 1990), edition(take+"2", "g"+take+"2", take, dur, 1990),
				edition(take+"3", "g"+take+"3", take, dur, 1990))
		}
		if at == 3 {
			song()
		}
		return src
	}
	for _, c := range []struct {
		name   string
		held   library
		offers []string
	}{
		{"a compilation", library{"gx": {"x2"}}, []string{"x2"}},
		{"two compilations", library{"gx": {"x1", "x2"}}, []string{"x1", "x2"}},
		{"the other takes' albums too", library{"ga": {"a1"}, "ga3": {"a3"}, "gb3": {"b3"}, "gx": {"x2"}}, []string{"x2"}},
	} {
		for at := range 4 {
			for _, date := range []string{"", "1985"} {
				t.Run(c.name+", song listed "+itoa(at+1)+", dated "+date, func(t *testing.T) {
					run := func(held HeldReleases) *Proposal {
						u := looseSong("Band", "Song", 200)
						if date != "" {
							u.Tracks[0].Tags["DATE"] = date
						}
						u.Held = held
						p, err := NewEngine(page(at), Config{}).Identify(context.Background(), u)
						if err != nil {
							t.Fatal(err)
						}
						return p
					}
					without, with := run(nil), run(c.held)
					if without.Best().Release.MBID != "s1" || without.Decision != DecisionAutoApply {
						t.Fatalf("without: %s (%v), want s1 applied", without.Best().Release.MBID, without.Decision)
					}
					sameAnswers(t, without, with, nil)
					for _, id := range c.offers {
						if !slices.Contains(storedIDs(with), id) {
							t.Errorf("stored %q, want %s offered", storedIDs(with), id)
						}
					}
				})
			}
		}
	}
}

// The evaluation corpus is answered alike by an empty library and by one that
// holds every release there is.
func TestIdentifyIsTheSameWhateverTheLibraryHolds(t *testing.T) {
	world := buildWorld()
	everything := library{}
	for group, rs := range world.groups {
		for _, r := range rs {
			everything[group] = append(everything[group], r.MBID)
		}
	}
	cases := acquisitionCases()
	for _, c := range corpusCases(world) {
		cases = append(cases, acceptCase{name: "corpus: " + c.name, files: c.files})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			run := func(held HeldReleases) *Proposal {
				u := Cluster(c.files)[0]
				u.Held = held
				p, err := NewEngine(&worldSource{w: world}, Config{}).Identify(context.Background(), u)
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			sameAnswers(t, run(nil), run(everything), nil)
		})
	}
}

// sameAnswers checks that a unit identified beside what the library holds
// gathered, ranked and decided as it did without, now naming the library's id
// of a release where that is another.
func sameAnswers(t *testing.T, without, with *Proposal, now func(string) string) {
	t.Helper()
	ranked := func(p *Proposal, now func(string) string) []string {
		var ids []string
		for _, m := range p.ranking() {
			ids = append(ids, now(m.Release.MBID))
		}
		return ids
	}
	as := func(id string) string { return id }
	if now == nil {
		now = as
	}
	if got, want := ranked(with, as), ranked(without, now); !slices.Equal(got, want) {
		t.Errorf("ranked %q, want %q", got, want)
	}
	if with.Decision != without.Decision || bestMBID(with) != now(bestMBID(without)) {
		t.Errorf("identified as %s (%v), want %s (%v)", bestMBID(with), with.Decision, now(bestMBID(without)), without.Decision)
	}
	_, v := without.JudgeBest(Config{})
	if _, got := with.JudgeBest(Config{}); got != v {
		t.Errorf("accept-best %v, want %v", got, v)
	}
	for _, id := range storedIDs(without) {
		if !slices.Contains(storedIDs(with), now(id)) {
			t.Errorf("stored %q, without %s", storedIDs(with), now(id))
		}
		if got, want := with.DecisionFor(now(id)), without.DecisionFor(id); got != want {
			t.Errorf("decision for %s: %v, want %v", id, got, want)
		}
	}
}

// Every answer about what the lookups gathered is the same with an offer
// beside it as without.
func TestAnOfferIsNoEvidence(t *testing.T) {
	song := func(mbid, rec string, dur float64) *Release {
		return inGroup("g1", songOn(mbid, "Band", "Song", rec, dur))
	}
	compiled := func(r *Release) *Release { r.Compilation = true; return r }
	var one []*Release
	for i := range 5 {
		one = append(one, song("d"+itoa(i+1), "r1", 200))
	}
	listed := []ListedRecording{{MBID: "r1", Title: "Song", Artist: "Band", Score: 100, DurationSec: 200}}
	album := func(mbid string, year int, titles ...string) *Release {
		r := release("Artist", "Album", year, titles...)
		r.MBID = mbid
		return inGroup("g1", r)
	}
	dated := engineUnit()
	for i := range dated.Tracks {
		dated.Tracks[i].Tags["DATE"] = "1997"
	}
	loose := looseSong("Band", "Song", 200)
	for _, c := range []struct {
		name     string
		unit     Unit
		src      fakeSource
		offer    *Release // held as "held", answered under its own id
		stored   bool
		decision Decision
		verdict  BestVerdict
	}{
		{"without the song, a capped search", loose, fakeSource{recordingHits: map[string][]*Release{"": one}, recordingListed: listed, recordingCapped: true},
			inGroup("g1", songOn("held", "Band", "Another One", "r9", 251)), false, DecisionReview, BestAmbiguous},
		{"another recording of its title, a capped search", loose, fakeSource{recordingHits: map[string][]*Release{"": one}, recordingListed: listed, recordingCapped: true},
			song("held", "r2", 260), true, DecisionReview, BestAmbiguous},
		{"another recording of its title, hits past the page", loose, fakeSource{recordingHits: map[string][]*Release{"": one}, recordingListed: listed, recordingUnlisted: true},
			song("held", "r2", 260), true, DecisionReview, BestAmbiguous},
		{"another recording as close", loose, fakeSource{recordingHits: map[string][]*Release{"": one}},
			song("held", "r2", 200), true, DecisionAutoApply, BestAcceptable},
		{"closer than the top", loose, fakeSource{recordingHits: map[string][]*Release{"": {song("a", "r1", 203)}}},
			song("held", "r1", 200), true, DecisionAutoApply, BestAcceptable},
		{"closer, but no top", loose, fakeSource{recordingHits: map[string][]*Release{"": {song("a", "r1", 203)}}},
			compiled(song("held", "r1", 200)), true, DecisionAutoApply, BestAcceptable},
		{"found under its new id, first of a tie", loose, fakeSource{recordingHits: map[string][]*Release{"": {song("a", "r1", 200), song("b", "r1", 200)}}},
			song("a", "r1", 200), true, DecisionAutoApply, BestAcceptable},
		{"an album, closer than the top", dated, fakeSource{searchHits: []*Release{album("a", 1996, "One", "Two", "Three")}},
			album("held", 1997, "One", "Two", "Three"), true, DecisionAutoApply, BestAcceptable},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := func(held HeldReleases) *Proposal {
				src := c.src
				src.releases = map[string]*Release{"held": c.offer}
				u := c.unit
				u.Held = held
				p, err := NewEngine(&src, Config{}).Identify(context.Background(), u)
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			without, with := run(nil), run(library{"g1": {"held"}})
			if _, v := without.JudgeBest(Config{}); without.Decision != c.decision || v != c.verdict {
				t.Fatalf("without: %v and %v, want %v and %v", without.Decision, v, c.decision, c.verdict)
			}
			if got := slices.Contains(storedIDs(with), "held"); got != c.stored {
				t.Fatalf("stored %q, want the held one among them: %v", storedIDs(with), c.stored)
			}
			// A gathered release found to be the library's goes by its id.
			now := func(id string) string {
				if id == c.offer.MBID {
					return "held"
				}
				return id
			}
			sameAnswers(t, without, with, now)
		})
	}
}
