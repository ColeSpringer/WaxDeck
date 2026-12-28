package match

import (
	"context"
	"slices"
	"testing"
)

func release(artist, title string, year int, titles ...string) *Release {
	r := &Release{MBID: "rel-" + title, Title: title, Artist: artist, Year: year}
	for i, t := range titles {
		r.Tracks = append(r.Tracks, ReleaseTrack{
			RecordingMBID: "rec-" + t,
			Title:         t,
			Disc:          1,
			Position:      i + 1,
			DurationSec:   180 + float64(i),
		})
	}
	return r
}

func unitFor(artist, album string, titles ...string) Unit {
	var tracks []Track
	for i, title := range titles {
		tracks = append(tracks, Track{
			PID:  "t" + title,
			Path: "/lib/x/" + title + ".flac",
			Tags: map[string]string{
				"ARTIST": artist, "ALBUM": album, "TITLE": title,
				"TRACKNUMBER": itoa(i + 1),
			},
			DurationSec: 180 + float64(i),
		})
	}
	return Unit{Tracks: tracks}
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

func TestScorePerfectMatch(t *testing.T) {
	u := unitFor("Artist", "Album", "One", "Two", "Three")
	r := release("Artist", "Album", 0, "One", "Two", "Three")
	m := Score(u, r, Weights{})
	if m.Distance != 0 {
		t.Fatalf("perfect match should be zero distance, got %v (components %+v)", m.Distance, m.Components)
	}
	if len(m.Pairings) != 3 || len(m.MissingIndexes) != 0 || len(m.ExtraIndexes) != 0 {
		t.Fatalf("pairing shape wrong: %+v", m)
	}
	for i, p := range m.Pairings {
		if p.TrackIndex != i || p.ReleaseIndex != i {
			t.Fatalf("pairing %d not identity: %+v", i, p)
		}
	}
}

func TestScoreReorderedFilesStillPair(t *testing.T) {
	u := unitFor("Artist", "Album", "Three", "One", "Two")
	// Track numbers now lie (they say 1,2,3 for Three,One,Two), but the
	// titles and assignment should still pair correctly.
	r := release("Artist", "Album", 0, "One", "Two", "Three")
	m := Score(u, r, Weights{})
	byTitle := map[string]string{}
	for _, p := range m.Pairings {
		byTitle[u.Tracks[p.TrackIndex].Tags["TITLE"]] = r.Tracks[p.ReleaseIndex].Title
	}
	for _, title := range []string{"One", "Two", "Three"} {
		if byTitle[title] != title {
			t.Fatalf("title %q paired to %q", title, byTitle[title])
		}
	}
	if m.Distance >= 0.3 {
		t.Fatalf("reordered files should stay a plausible match, got %v", m.Distance)
	}
}

func TestScoreMissingTrackPenalized(t *testing.T) {
	full := unitFor("Artist", "Album", "One", "Two", "Three")
	short := Unit{Tracks: full.Tracks[:2]}
	r := release("Artist", "Album", 0, "One", "Two", "Three")
	mFull := Score(full, r, Weights{})
	mShort := Score(short, r, Weights{})
	if mShort.Distance <= mFull.Distance {
		t.Fatalf("missing track must cost something: full %v, short %v", mFull.Distance, mShort.Distance)
	}
	if len(mShort.MissingIndexes) != 1 || mShort.MissingIndexes[0] != 2 {
		t.Fatalf("missing index wrong: %v", mShort.MissingIndexes)
	}
}

func TestScoreSingleFileUnitSkipsMissing(t *testing.T) {
	full := unitFor("Artist", "Album", "One", "Two", "Three")
	single := Unit{Tracks: full.Tracks[:1]}
	r := release("Artist", "Album", 0, "One", "Two", "Three")
	m := Score(single, r, Weights{})
	// The unmatched release tracks stay recorded so the queue can show
	// the whole release; they just cost nothing.
	if len(m.MissingIndexes) != 2 {
		t.Fatalf("missing indexes = %v, want the two unmatched release tracks", m.MissingIndexes)
	}
	for _, c := range m.Components {
		if c.Name == "missing" {
			t.Fatalf("one-file unit charged the missing penalty: %+v", m.Components)
		}
	}
	if m.Distance > 0.05 {
		t.Fatalf("a clean single against its album should score close, got %v", m.Distance)
	}
	// Anything album-shaped, even two files, still pays for the gaps.
	pair := Score(Unit{Tracks: full.Tracks[:2]}, r, Weights{})
	found := false
	for _, c := range pair.Components {
		if c.Name == "missing" {
			found = true
		}
	}
	if !found || pair.Distance <= m.Distance {
		t.Fatalf("album-shaped unit must keep the penalty: %+v at %v", pair.Components, pair.Distance)
	}
}

func TestScoreExtraTrackPenalized(t *testing.T) {
	u := unitFor("Artist", "Album", "One", "Two", "Three", "Bonus Demo")
	r := release("Artist", "Album", 0, "One", "Two", "Three")
	m := Score(u, r, Weights{})
	if len(m.ExtraIndexes) != 1 {
		t.Fatalf("want one extra track, got %v", m.ExtraIndexes)
	}
	if u.Tracks[m.ExtraIndexes[0]].Tags["TITLE"] != "Bonus Demo" {
		t.Fatalf("wrong track marked extra: %v", m.ExtraIndexes)
	}
}

func TestScoreDistinguishesRightAndWrongRelease(t *testing.T) {
	u := unitFor("Artist", "Album", "One", "Two", "Three")
	right := release("Artist", "Album", 0, "One", "Two", "Three")
	wrong := release("Someone Else", "Different Record", 0, "Alpha", "Beta", "Gamma")
	dRight := Score(u, right, Weights{}).Distance
	dWrong := Score(u, wrong, Weights{}).Distance
	if dRight >= dWrong {
		t.Fatalf("right release (%v) must beat wrong release (%v)", dRight, dWrong)
	}
	if dWrong < 0.5 {
		t.Fatalf("entirely wrong release should be distant, got %v", dWrong)
	}
}

func TestScoreCompilationUsesTrackArtists(t *testing.T) {
	u := Unit{Tracks: []Track{
		{PID: "1", Path: "/c/01.mp3", Tags: map[string]string{"ARTIST": "One", "ALBUM": "Hits", "TITLE": "Song A", "TRACKNUMBER": "1"}, DurationSec: 180},
		{PID: "2", Path: "/c/02.mp3", Tags: map[string]string{"ARTIST": "Two", "ALBUM": "Hits", "TITLE": "Song B", "TRACKNUMBER": "2"}, DurationSec: 181},
	}}
	r := &Release{
		MBID: "va", Title: "Hits", Artist: "Various Artists", VariousArtists: true, Compilation: true,
		Tracks: []ReleaseTrack{
			{Title: "Song A", Artist: "One", Disc: 1, Position: 1, DurationSec: 180},
			{Title: "Song B", Artist: "Two", Disc: 1, Position: 2, DurationSec: 181},
		},
	}
	m := Score(u, r, Weights{})
	if m.Distance != 0 {
		t.Fatalf("clean compilation match should be zero, got %v (components %+v)", m.Distance, m.Components)
	}
	swapped := &Release{
		MBID: "va2", Title: "Hits", Artist: "Various Artists", VariousArtists: true, Compilation: true,
		Tracks: []ReleaseTrack{
			{Title: "Song A", Artist: "Two", Disc: 1, Position: 1, DurationSec: 180},
			{Title: "Song B", Artist: "One", Disc: 1, Position: 2, DurationSec: 181},
		},
	}
	if d := Score(u, swapped, Weights{}).Distance; d <= m.Distance {
		t.Fatalf("wrong per track artists should cost, got %v", d)
	}
}

func TestScoreUntaggedFilesUseFilenames(t *testing.T) {
	u := Unit{Tracks: []Track{
		{PID: "1", Path: "/rip/01 - One.flac", DurationSec: 180},
		{PID: "2", Path: "/rip/02 - Two.flac", DurationSec: 181},
		{PID: "3", Path: "/rip/03 - Three.flac", DurationSec: 182},
	}}
	r := release("Artist", "Album", 0, "One", "Two", "Three")
	m := Score(u, r, Weights{})
	for i, p := range m.Pairings {
		if p.TrackIndex != i || p.ReleaseIndex != i {
			t.Fatalf("filename evidence should pair in order, got %+v", m.Pairings)
		}
	}
	if m.Distance > 0.15 {
		t.Fatalf("filename and duration agreement should score well, got %v", m.Distance)
	}
}

func TestScoreYearGrading(t *testing.T) {
	u := unitFor("Artist", "Album", "One", "Two")
	for i := range u.Tracks {
		u.Tracks[i].Tags["DATE"] = "1994-06-01"
	}
	same := Score(u, release("Artist", "Album", 1994, "One", "Two"), Weights{}).Distance
	near := Score(u, release("Artist", "Album", 1995, "One", "Two"), Weights{}).Distance
	far := Score(u, release("Artist", "Album", 2015, "One", "Two"), Weights{}).Distance
	if !(same < near && near < far) {
		t.Fatalf("year grading should order same < near < far: %v %v %v", same, near, far)
	}
}

func TestScorePlaceholderAlbumAddsNoAlbumComponent(t *testing.T) {
	u := unitFor("Artist", "One - Single", "One")
	r := release("Artist", "Something Else", 0, "One")
	for _, c := range Score(u, r, Weights{}).Components {
		if c.Name == "album" {
			t.Fatalf("placeholder album must add no album component: %+v", c)
		}
	}
}

// yearComponent is the match's year component, ok false when it has none.
func yearComponent(m Match) (Component, bool) {
	for _, c := range m.Components {
		if c.Name == "year" {
			return c, true
		}
	}
	return Component{}, false
}

// A download's DATE is when it was published where it came from: the
// recording existed by then, so a release dated after it (a later reissue or
// compilation) is charged as a year that far off, and one dated then or
// earlier is not charged at all, scoring as if the file were undated.
func TestScoreUploadYearIsACeiling(t *testing.T) {
	undated := unitFor("Artist", "", "One")
	uploaded := unitFor("Artist", "", "One")
	uploaded.Tracks[0].Tags["DATE"] = "2016-03-04"
	uploaded.Tracks[0].UploadDated = true
	for _, c := range []struct {
		name    string
		year    int
		charged bool
		want    float64
	}{
		{"a release years before the upload", 1997, false, 0},
		{"a release the year of the upload", 2016, false, 0},
		{"a release the year after the upload", 2017, true, 0.2},
		{"a release a few years after the upload", 2020, true, 0.5},
		{"a release long after the upload", 2030, true, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := release("Artist", "Album", c.year, "One")
			m := Score(uploaded, r, Weights{})
			yc, ok := yearComponent(m)
			if ok != c.charged || (ok && yc.Distance != c.want) {
				t.Fatalf("year component %+v (present %v), want present %v at %v", yc, ok, c.charged, c.want)
			}
			if !c.charged {
				if base := Score(undated, r, Weights{}); m.Distance != base.Distance {
					t.Fatalf("distance %v, want the undated file's %v", m.Distance, base.Distance)
				}
			}
		})
	}
}

// A release date on a file is still compared both ways.
func TestScoreReleaseDateComparedBothWays(t *testing.T) {
	u := unitFor("Artist", "", "One")
	u.Tracks[0].Tags["DATE"] = "2016"
	for year, want := range map[int]float64{1997: 1, 2015: 0.2, 2016: 0, 2017: 0.2, 2030: 1} {
		yc, ok := yearComponent(Score(u, release("Artist", "Album", year, "One"), Weights{}))
		if !ok || yc.Distance != want {
			t.Fatalf("release %d: year component %+v (present %v), want %v", year, yc, ok, want)
		}
	}
}

// One artist's greatest hits, which MusicBrainz types a compilation, is
// scored as that artist's release: its artist is compared, and another
// artist's file pays for it.
func TestScoreComparesAGreatestHitsArtist(t *testing.T) {
	hits := release("Artist", "The Best Of", 0, "One", "Two")
	hits.Compilation = true
	for _, c := range []struct {
		artist string
		agrees bool
	}{{"Artist", true}, {"Someone Else", false}} {
		m := Score(unitFor(c.artist, "The Best Of", "One", "Two"), hits, Weights{})
		i := slices.IndexFunc(m.Components, func(c Component) bool { return c.Name == "artist" })
		if i < 0 || (m.Components[i].Distance == 0) != c.agrees {
			t.Errorf("%s: components %+v, want the artist compared, agreeing %v", c.artist, m.Components, c.agrees)
		}
	}
}

// Files naming each track's artist and no album artist are held against the
// release's own track artists where most of its tracks have one (a DJ's mix
// typed a compilation and credited to the DJ), and its header is not compared.
// "Various Artists" states no album artist. Files mostly by one artist are held
// against the header.
func TestIdentifyAMixByItsTracksArtists(t *testing.T) {
	mix := func(dj string, artists ...string) *Release {
		r := release(dj, "Night Shift", 0, "One", "Two", "Three", "Four")
		r.Compilation = true
		for i, a := range artists {
			r.Tracks[i+1].Artist = a
		}
		return r
	}
	files := func(artists ...string) Unit {
		u := unitFor("", "Night Shift", "One", "Two", "Three", "Four")
		for i, a := range artists {
			u.Tracks[i].Tags["ARTIST"] = a
		}
		return u
	}
	albumArtist := func(name string, u Unit) Unit {
		for i := range u.Tracks {
			u.Tracks[i].Tags["ALBUMARTIST"] = name
		}
		return u
	}
	named := files("Halden Creek", "Vellum", "Oru Pask", "Marl")
	stated := albumArtist("Halden Creek", files("Halden Creek", "Vellum", "Oru Pask", "Marl"))
	recital := mix("Solberg; Ines Caldera", "Solberg", "Solberg", "Solberg")
	recital.Tracks[0].Artist, recital.Compilation = "Solberg", false
	for _, c := range []struct {
		name     string
		unit     Unit
		rel      *Release
		decision Decision
		header   bool
	}{
		{"the mix", files("Zed Halden", "Vellum", "Oru Pask", "Marl"), mix("Zed Halden", "Vellum", "Oru Pask", "Marl"), DecisionAutoApply, false},
		{"another DJ's mix, the same titles by other artists", named, mix("Ostra Lind", "Corvane", "Fen Harrow", "The Ledgers"), DecisionReview, false},
		{"an album artist stated", stated, mix("Halden Creek", "Vellum", "Oru Pask", "Marl"), DecisionAutoApply, true},
		{
			"duets tagged with the singer alone",
			files("Tony Vane", "Tony Vane", "Tony Vane", "Tony Vane"),
			mix("Tony Vane", "Tony Vane & Lena Marsh", "Tony Vane & Bo Castle", "Tony Vane & The Ledgers"), DecisionAutoApply, true,
		},
		{
			"a mix tagged Various Artists",
			albumArtist("Various Artists", files("Zed Halden", "Vellum", "Oru Pask", "Marl")),
			mix("Zed Halden", "Vellum", "Oru Pask", "Marl"), DecisionAutoApply, false,
		},
		{
			"a recital tagged with its performer, its tracks credited to the composer",
			files("Ines Caldera", "Ines Caldera", "Ines Caldera", "Ines Caldera"), recital, DecisionAutoApply, true,
		},
		{
			"an album with a guest on most tracks, tagged with them",
			files("Marl", "Marl feat. Vellum", "Marl feat. Oru Pask", "Marl feat. Tin Fathom"),
			mix("Marl", "Marl feat. Vellum", "Marl feat. Oru Pask", "Marl feat. Tin Fathom"), DecisionAutoApply, true,
		},
		{
			"the same tagged with the artist alone",
			files("Marl", "Marl", "Marl", "Marl"),
			mix("Marl", "Marl feat. Vellum", "Marl feat. Oru Pask", "Marl feat. Tin Fathom"), DecisionAutoApply, true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := NewEngine(&fakeSource{searchHits: []*Release{c.rel}}, Config{}).Identify(context.Background(), c.unit)
			if err != nil {
				t.Fatal(err)
			}
			m := p.Best()
			t.Logf("distance %.3f, %v, header agreement %d", m.Distance, p.Decision, headerAgreement(*m))
			header := slices.ContainsFunc(m.Components, func(c Component) bool { return c.Name == "artist" })
			if p.Decision != c.decision || header != c.header {
				t.Errorf("%v at %.3f, artist header compared %v; want %v, %v", p.Decision, m.Distance, header, c.decision, c.header)
			}
		})
	}
}

// One song kept from a DJ's mix and tagged with the mix as its album is judged
// by its track's artist, not the DJ. Anything short of the track's own artist on
// the album the file names is held against the release's.
func TestIdentifyOneSongTaggedWithItsMix(t *testing.T) {
	const dj = "Zed Halden"
	id := func(names ...string) (out []ArtistCredit) {
		for _, n := range names {
			out = append(out, ArtistCredit{Name: n, MBID: "id-" + n})
		}
		return out
	}
	// mix is a release whose tracks are given as title and artist, an empty
	// artist being the release's.
	mix := func(mbid, artist, title string, tracks ...[2]string) *Release {
		r := &Release{MBID: mbid, Title: title, Artist: artist, Compilation: true, Credits: id(artist)}
		for i, tr := range tracks {
			rt := ReleaseTrack{RecordingMBID: mbid + itoa(i+1), Title: tr[0], Artist: tr[1], Disc: 1, Position: i + 1, DurationSec: 200}
			if tr[1] != "" {
				rt.Credits = id(tr[1])
			}
			r.Tracks = append(r.Tracks, rt)
		}
		return r
	}
	song := func(artist, album, albumArtist string) Unit {
		u := looseSong(artist, "Paper Moth", 200)
		for k, v := range map[string]string{"ALBUM": album, "ALBUMARTIST": albumArtist} {
			if v != "" {
				u.Tracks[0].Tags[k] = v
			}
		}
		return u
	}
	shift := mix("shift", dj, "Night Shift", [2]string{"Opening Hours"}, [2]string{"Paper Moth", "Vellum"}, [2]string{"Second Skin", "Oru Pask"})
	other := mix("other", "Ostra Lind", "Night Shift", [2]string{"Paper Moth", "Corvane"}, [2]string{"Velour", "Fen Harrow"})
	twice := mix("twice", dj, "Night Shift", [2]string{"Paper Moth"}, [2]string{"Paper Moth", "Vellum"})
	takes := mix("takes", dj, "Night Shift", [2]string{"Paper Moth", "Vellum"}, [2]string{"Paper Moth", "Vellum"})
	single := songOn("a-single", "Vellum", "Paper Moth", "shift2", 200)
	single.Title = "Paper Moth"
	album := songOn("b-album", "Vellum", "Paper Moth", "shift2", 200)
	near := songOn("near", "Vellum", "Paper Moth", "studio", 203)
	// The song by somebody else on the mix, and another song by its own artist.
	cover := mix("cover", dj, "Night Shift", [2]string{"Paper Moth", "Corvane"}, [2]string{"Second Skin", "Vellum"})
	// MusicBrainz credits the composer on the tracks and beside the performer on
	// the release, under whichever spelling the sleeve has.
	piano := mix("piano", "Solberg; Ines Caldera", "Night Shift", [2]string{"Paper Moth", "Frederik Solberg"})
	piano.Credits = []ArtistCredit{{Name: "Solberg", MBID: "id-Frederik Solberg"}, {Name: "Ines Caldera", MBID: "id-Ines Caldera"}}

	for _, c := range []struct {
		name     string
		unit     Unit
		rels     []*Release
		listed   []ListedRecording
		top      string
		track    int
		decision Decision
		verdict  BestVerdict
		header   bool
	}{
		{"the mix", song("Vellum", "Night Shift", ""), []*Release{shift}, nil, "shift", 1, DecisionAutoApply, BestAcceptable, false},
		{"tagged Various Artists", song("Vellum", "Night Shift", "Various Artists"), []*Release{shift}, nil, "shift", 1, DecisionAutoApply, BestAcceptable, false},
		{"beside the song's single and album", song("Vellum", "Night Shift", ""), []*Release{single, album, shift}, nil, "shift", 1, DecisionAutoApply, BestAcceptable, false},
		{"beside another mix of that title", song("Vellum", "Night Shift", ""), []*Release{other, shift}, nil, "shift", 1, DecisionAutoApply, BestAcceptable, false},
		{"the DJ's track of that title on the mix too", song("Vellum", "Night Shift", ""), []*Release{twice}, nil, "twice", 1, DecisionAutoApply, BestAcceptable, false},
		{"two takes of it on the mix", song("Vellum", "Night Shift", ""), []*Release{takes}, nil, "takes", 0, DecisionReview, BestAmbiguous, false},
		{
			"another of its recordings listed", song("Vellum", "Night Shift", ""), []*Release{shift},
			[]ListedRecording{{MBID: "session", Title: "Paper Moth", Artist: "Vellum", DurationSec: 203}}, "shift", 1, DecisionReview, BestAmbiguous, false,
		},
		{"no album named, the single and album beside it", song("Vellum", "", ""), []*Release{shift, single, album}, nil, "a-single", 0, DecisionAutoApply, BestAcceptable, true},
		{"no album named, its own album a few seconds off", song("Vellum", "", ""), []*Release{shift, near}, nil, "near", 0, DecisionAutoApply, BestAcceptable, true},
		{"another artist's cover on the mix itself", song("Vellum", "Night Shift", ""), []*Release{cover}, nil, "cover", 0, DecisionReview, BestBelowFloor, true},
		{"no album named, the mix alone", song("Vellum", "", ""), []*Release{shift}, nil, "shift", 1, DecisionReview, BestBelowFloor, true},
		{"an album artist stated", song("Vellum", "Night Shift", "Vellum"), []*Release{shift}, nil, "shift", 1, DecisionReview, BestBelowFloor, true},
		{"another artist's cover on another mix", song("Vellum", "Night Shift", ""), []*Release{other}, nil, "other", 0, DecisionReview, BestBelowFloor, true},
		{"the DJ's own track, another artist's of that title beside it", song(dj, "Night Shift", ""), []*Release{twice}, nil, "twice", 0, DecisionReview, BestAmbiguous, true},
		{"the composer on every pianist's disc", song("Frederik Solberg", "Night Shift", ""), []*Release{piano}, nil, "piano", 0, DecisionReview, BestBelowFloor, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := &fakeSource{searchHits: c.rels}
			if c.unit.Tracks[0].Tags["ALBUM"] == "" || c.listed != nil {
				src = &fakeSource{recordingHits: map[string][]*Release{"": c.rels}, recordingListed: c.listed}
			}
			p, err := NewEngine(src, Config{}).Identify(context.Background(), c.unit)
			if err != nil {
				t.Fatal(err)
			}
			m := p.Best()
			_, v := p.JudgeBest(Config{})
			for _, r := range p.Candidates {
				t.Logf("%s at %.3f, header agreement %d", r.Release.MBID, r.Distance, headerAgreement(r))
			}
			header := slices.ContainsFunc(m.Components, func(c Component) bool { return c.Name == "artist" })
			if m.Release.MBID != c.top || m.Pairings[0].ReleaseIndex != c.track || p.Decision != c.decision || v != c.verdict || header != c.header {
				t.Errorf("%s track %d at %.3f, %v, accept-best %v, header compared %v; want %s track %d, %v, %v, %v",
					m.Release.MBID, m.Pairings[0].ReleaseIndex, m.Distance, p.Decision, v, header, c.top, c.track, c.decision, c.verdict, c.header)
			}
		})
	}
}
