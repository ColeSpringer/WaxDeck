package service

import (
	"context"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"

	"github.com/colespringer/waxdeck/fixtures"
)

// excludeTracks are the fixture's music tracks: the first is always
// official, the second and third are the ones a test marks.
var excludeTracks = []struct{ title, artist string }{
	{"Amber Waves", "Test Ensemble"},
	{"Cedar Lines", "Test Ensemble"},
	{"Dune Hymn", "Hidden Band"},
}

// openExcludeFixture is a catalog of the three tracks, each a scanned
// file under a lyrics provider, with the pids of all in track order.
func openExcludeFixture(t *testing.T, withBook bool) (context.Context, *Library, *UserCtx, []model.PID) {
	t.Helper()
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) {
		c.EnrichmentProviders = []enrich.Provider{&lyricist{name: "words"}}
		for _, tr := range excludeTracks {
			if _, err := fixtures.Generate(c.Roots[0].Path, fixtures.Spec{
				Name: tr.title, Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
				Tags: map[string]string{"TITLE": tr.title, "ARTIST": tr.artist, "ALBUM": "Signal Garden"},
			}); err != nil {
				t.Fatal(err)
			}
		}
		if withBook {
			if _, err := fixtures.GenerateBook(c.Roots[0].Path); err != nil {
				t.Fatal(err)
			}
		}
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	var pids []model.PID
	for _, tr := range excludeTracks {
		_, pid := fixtureTrackPID(t, ctx, svc, uc, tr.title)
		pids = append(pids, pid)
	}
	return ctx, svc, uc, pids
}

// markWith writes value as the item's release status the way a tagger
// would, whatever its case.
func markWith(t *testing.T, ctx context.Context, svc *Library, pid model.PID, value string) {
	t.Helper()
	edit := model.TagEdit{Key: releaseStatusKey, Values: []string{value}}
	if _, err := svc.lib.SetItemTags(ctx, pid, []model.TagEdit{edit}, waxbinTagOpts(false, false)); err != nil {
		t.Fatal(err)
	}
}

// waitForEnrichJobs waits out every enrichment job the catalog lists.
func waitForEnrichJobs(t *testing.T, ctx context.Context, svc *Library) {
	t.Helper()
	jobs, err := svc.lib.Jobs(ctx, enrichJobWindow)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if j.Kind == "enrich" {
			waitForJob(t, ctx, svc, j.PID)
		}
	}
}

func hasLyrics(ctx context.Context, svc *Library, pid model.PID) bool {
	_, err := svc.lib.Lyrics(ctx, pid)
	return err == nil
}

// A whole pass, the nightly's or an administrator's, leaves out the
// downloads marked unofficial or bootleg, in any case, and asks no source
// about them.
func TestAWholePassLeavesUnofficialItemsOut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mark string
		left       bool
		adminRun   bool
	}{
		{"unofficial", "unofficial", true, false},
		{"bootleg", "bootleg", true, false},
		{"Bootleg", "Bootleg", true, false},
		{"Unofficial", "Unofficial", true, false},
		{"an administrator's run", "Bootleg", true, true},
		{"official", "official", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc, pids := openExcludeFixture(t, false)
			markWith(t, ctx, svc, pids[1], tc.mark)
			if tc.adminRun {
				api, err := svc.Enrichment.RunEnrichment(ctx, uc, false, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				_, pid, _ := parseAPIPID(api)
				waitForJob(t, ctx, svc, pid)
			} else {
				if err := svc.Enrichment.RunScheduledEnrichment(ctx); err != nil {
					t.Fatal(err)
				}
				waitForEnrichJobs(t, ctx, svc)
			}
			if !hasLyrics(ctx, svc, pids[0]) || !hasLyrics(ctx, svc, pids[2]) {
				t.Error("an unmarked track got no lyrics")
			}
			if got := hasLyrics(ctx, svc, pids[1]); got == tc.left {
				t.Errorf("track marked %q has lyrics = %v, want %v", tc.mark, got, !tc.left)
			}
		})
	}
}

// The coverage keeps adding up under the exclusion: the lyrics tile says
// how many tracks it left out, and the artist and book totals leave out
// what only marked items hold. A track with no release status at all
// stays counted.
func TestAnExclusionKeepsTheCoverageHonest(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, pids := openExcludeFixture(t, true)
	books, err := svc.lib.Query(ctx, query.New(query.EntityItems).Where("kind", query.OpIs, string(model.KindBook)).Build(), "")
	if err != nil || len(books) != 1 {
		t.Fatalf("books = %d (%v), want 1", len(books), err)
	}
	before, err := svc.Enrichment.StatusFor(ctx, uc)
	if err != nil {
		t.Fatal(err)
	}
	if c := before.Coverage; c.Artists.Total != 3 || c.Books.Total != 1 || c.LyricsExcluded != 0 {
		t.Fatalf("before marking: artists %d, books %d, excluded %d; want 3, 1, 0",
			c.Artists.Total, c.Books.Total, c.LyricsExcluded)
	}

	// Cedar Lines shares its artist with the official track, Dune Hymn's
	// artist and the book's author are held by marked items only.
	markWith(t, ctx, svc, pids[1], "Bootleg")
	markWith(t, ctx, svc, pids[2], "unofficial")
	markWith(t, ctx, svc, books[0].PID, "Unofficial")
	st, err := svc.Enrichment.StatusFor(ctx, uc)
	if err != nil {
		t.Fatal(err)
	}
	c := st.Coverage
	if c.Lyrics.Total != 1 || c.LyricsExcluded != 2 {
		t.Errorf("lyrics total %d, excluded %d; want 1, 2", c.Lyrics.Total, c.LyricsExcluded)
	}
	if c.Artists.Total != 1 {
		t.Errorf("artists total %d, want only the artist an official track credits", c.Artists.Total)
	}
	if c.Books.Total != 0 {
		t.Errorf("books total %d, want the marked book left out", c.Books.Total)
	}

	// An approval clears the mark: the book is counted again.
	markWith(t, ctx, svc, books[0].PID, "official")
	if st, err = svc.Enrichment.StatusFor(ctx, uc); err != nil || st.Coverage.Books.Total != 1 {
		t.Errorf("after the mark is cleared: books %d (%v), want 1", st.Coverage.Books.Total, err)
	}
}

// The library's rule, the health sweep's and the item fetch's each decide
// "marked unofficial" by their own code: they must agree on every
// spelling a tagger writes.
func TestTheUnofficialTestsAgree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mark string
		want bool
	}{
		{"unofficial", true}, {"Unofficial", true}, {"UNOFFICIAL", true},
		{"bootleg", true}, {"Bootleg", true}, {"BOOTLEG", true},
		{"official", false}, {"Promotion", false}, {"", false},
	} {
		name := tc.mark
		if name == "" {
			name = "no status"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, _, pids := openExcludeFixture(t, false)
			if tc.mark != "" {
				markWith(t, ctx, svc, pids[1], tc.mark)
			}
			swept, err := svc.Health.unofficialItems(ctx)
			if err != nil {
				t.Fatal(err)
			}
			fetched, err := svc.Enrichment.markedUnofficial(ctx, pids[1])
			if err != nil {
				t.Fatal(err)
			}
			cov, err := svc.lib.EnrichmentCoverage(ctx)
			if err != nil {
				t.Fatal(err)
			}
			byLibrary := cov.TracksExcluded == 1
			if swept[pids[1]] != tc.want || fetched != tc.want || byLibrary != tc.want ||
				marksUnofficial([]string{tc.mark}) != tc.want {
				t.Errorf("%q: sweep %v, fetch %v, library %v, review %v; want all %v",
					tc.mark, swept[pids[1]], fetched, byLibrary, marksUnofficial([]string{tc.mark}), tc.want)
			}
		})
	}
}
