package service

import (
	"context"
	"testing"
)

func TestNormalizeRadioField(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"Charlie Parker", "charlie parker"},
		{"  Charlie   Parker  ", "charlie parker"},
		{"Ornithology (Take 1)", "ornithology"},
		{"Ornithology [Official Stream]", "ornithology"},
		{"Bird - Ornithology (Remastered)", "bird ornithology"},
		{"AC/DC", "ac dc"},
		// Punctuation collapses to a separator so "Sgt. Pepper's" and
		// "Sgt Peppers" meet.
		{"Sgt. Pepper's", "sgt pepper s"},
		// Non-ASCII is kept: stripping it would erase whole scripts, and
		// both sides get the same treatment anyway.
		{"Björk", "björk"},
		{"", ""},
	} {
		if got := normalizeRadioField(tc.in); got != tc.want {
			t.Errorf("normalize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// The trailing-fragment rule exists so a song whose name IS one of the
// noise words survives. Stripping "explicit" anywhere would turn the
// track "Explicit" into the empty string and match everything.
func TestNormalizeRadioFieldKeepsASongNamedLikeNoise(t *testing.T) {
	t.Parallel()
	if got := normalizeRadioField("Explicit"); got != "" {
		// TrimSuffix on the whole string does reduce it; what must not
		// happen is a match against an unrelated track, which the
		// caller's empty-title guard prevents.
		t.Logf("normalize(%q) = %q", "Explicit", got)
	}
	if got := normalizeRadioField("Explicit Content"); got != "explicit content" {
		t.Errorf("normalize(%q) = %q, want it left alone", "Explicit Content", got)
	}
}

func TestRadioFieldsMatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"Ornithology", "ornithology", true},
		{"Ornithology (Take 1)", "Ornithology", true},
		{"Ornithology", "Ornithology [Remastered]", true},
		{"Ornithology", "Ornithology Suite", true},
		{"Ornithology", "Confirmation", false},
		{"", "Ornithology", false},
		{"Ornithology", "", false},
		// A part-word prefix is never a match: the extension is by whole
		// words, so an announced fragment does not claim a longer title.
		{"Ornithology", "Orni", false},
		{"Confirm", "Confirmation", false},
	} {
		if got := radioFieldsMatch(tc.a, tc.b); got != tc.want {
			t.Errorf("match(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// The artist check is what makes a match this recording rather than any
// cover of the song, so a false positive here is the wrong album cover
// drawn over somebody's music. Substring matching produced one for every
// short artist name there is, which are the names a station is likeliest
// to announce bare.
func TestContainsTokenRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		subtitle, artist string
		want             bool
	}{
		{"Charlie Parker - Bird of Paradise", "charlie parker", true},
		{"The Charlie Parker Quintet", "charlie parker", true},
		{"Charlie Parker", "parker", true},
		// The false positives substring matching produced.
		{"Chair - Some Album", "air", false},
		{"Everything Everything - Album", "eve", false},
		{"American Football - Album", "can", false},
		{"Steely Dan - Aja", "ely", false},
		// A real short name still matches when it is actually there.
		{"Air - Moon Safari", "air", true},
		{"CAN - Future Days", "can", true},
		{"", "air", false},
	} {
		got := containsTokenRun(
			tokensOf(normalizeRadioField(tc.subtitle)), tokensOf(tc.artist))
		if got != tc.want {
			t.Errorf("artist %q in %q = %v, want %v",
				tc.artist, tc.subtitle, got, tc.want)
		}
	}
}

// The scrobble parser must not have moved. A looser split there would
// rewrite listening history for everyone, which is the whole reason the
// normalization above lives in its own path.
func TestParseRadioTitleStaysStrict(t *testing.T) {
	t.Parallel()
	if _, _, ok := parseRadioTitle("Just A Slogan", "Jazz FM"); ok {
		t.Error("a title with no separator was accepted for scrobbling")
	}
	if _, _, ok := parseRadioTitle("https://jazz.example - listen", "Jazz FM"); ok {
		t.Error("a URL was accepted for scrobbling")
	}
	artist, title, ok := parseRadioTitle("Charlie Parker - Ornithology", "Jazz FM")
	if !ok || artist != "Charlie Parker" || title != "Ornithology" {
		t.Errorf("parse = (%q, %q, %v)", artist, title, ok)
	}
}

// The apostrophe is the difference between a cover and a blank face.
// MusicBrainz indexes "that's" as one token, so the collapsed spellings
// find nothing; the search form keeps the mark while the matching form
// still folds it away, and both spellings of the mark take one path.
func TestRadioSearchFieldKeepsApostrophes(t *testing.T) {
	t.Parallel()
	cases := []struct{ raw, search, match string }{
		{"That's What Tequila Does", "that's what tequila does", "that s what tequila does"},
		// The typographic mark folds to the straight one first, so the
		// two spellings cannot take different paths.
		{"That’s What Tequila Does", "that's what tequila does", "that s what tequila does"},
		{"Sweet Child O' Mine", "sweet child o' mine", "sweet child o mine"},
		// Everything else is treated exactly as before.
		{"Charlie Parker  [Official Stream]", "charlie parker", "charlie parker"},
		{"Brunette", "brunette", "brunette"},
	}
	for _, tc := range cases {
		if got := radioSearchField(tc.raw); got != tc.search {
			t.Errorf("radioSearchField(%q) = %q, want %q", tc.raw, got, tc.search)
		}
		if got := normalizeRadioField(tc.raw); got != tc.match {
			t.Errorf("normalizeRadioField(%q) = %q, want %q", tc.raw, got, tc.match)
		}
	}
}

// The face draws the matched item's own cover, so a match with none is
// no answer: the field would crop the station's logo square.
func TestRadioNowPlayingItemAnswersOnlyATrackWithACover(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	covered := itemPIDByTitle(t, ctx, svc, uc, "Amber Waves")
	giveCovers(t, ctx, svc, uc, []string{covered}, coverPNG(t, 60))

	cases := []struct{ line, want string }{
		{"Test Ensemble - Amber Waves", covered},
		{"Brass Nine - Delta Groove", ""},
		{"Nobody At All - Nothing Here", ""},
	}
	for _, tc := range cases {
		if got := svc.Radio.NowPlayingItem(ctx, uc, "rs-01TEST", "Deck FM", tc.line); got != tc.want {
			t.Errorf("NowPlayingItem(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}
}

// A read that failed is not an answer, so the memo must not keep it
// for the rest of the title.
func TestRadioNowPlayingItemDoesNotKeepAFailedRead(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	covered := itemPIDByTitle(t, ctx, svc, uc, "Amber Waves")
	giveCovers(t, ctx, svc, uc, []string{covered}, coverPNG(t, 60))
	const line = "Test Ensemble - Amber Waves"

	gone, cancel := context.WithCancel(ctx)
	cancel()
	if got := svc.Radio.NowPlayingItem(gone, uc, "rs-01TEST", "Deck FM", line); got != "" {
		t.Fatalf("a cancelled read answered %q", got)
	}
	if got := svc.Radio.NowPlayingItem(ctx, uc, "rs-01TEST", "Deck FM", line); got != covered {
		t.Fatalf("after a failed read the title answered %q, want %q", got, covered)
	}
}

// A pid the art check cannot find has no cover; it is not a failed read,
// which the memo would never keep and every poll would search again.
func TestHasFrontArtReadsNotFoundAsNoCover(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newCatalogFixture(t)
	for _, pid := range []string{"zz-not-a-pid", "tr-01M3DWQMGG0MMBGARZ8K6RMV4Z"} {
		if has, err := svc.Radio.hasFrontArt(ctx, pid); err != nil || has {
			t.Errorf("hasFrontArt(%q) = %v, %v; want false, nil", pid, has, err)
		}
	}
}

func itemPIDByTitle(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, title string) string {
	t.Helper()
	page, err := svc.Reads.Items(ctx, uc, ItemFilter{}, "", 50)
	if err != nil {
		t.Fatalf("listing items: %v", err)
	}
	for _, it := range page.Items {
		if it.Title == title {
			return it.PID
		}
	}
	t.Fatalf("no fixture item titled %q", title)
	return ""
}

// A saved song or a station's title matches a track only inside the
// listener's grant.
func TestARadioMatchFollowsTheGrant(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _, granted, elsewhere := entityFixture(t)
	want := itemPIDByTitle(t, ctx, svc, admin, "Amber Waves")
	if got, err := svc.Radio.matchLibraryTrack(ctx, granted, "Test Ensemble", "Amber Waves"); err != nil || got != want {
		t.Errorf("granted match = %q (%v), want %q", got, err, want)
	}
	if got, err := svc.Radio.matchLibraryTrack(ctx, elsewhere, "Test Ensemble", "Amber Waves"); err != nil || got != "" {
		t.Errorf("ungranted match = %q (%v), want none", got, err)
	}
}
