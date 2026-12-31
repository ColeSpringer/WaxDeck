package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/server/internal/match"
)

const mbHomeworkJSON = `{
  "id": "rel-1",
  "title": "Homework",
  "date": "1997-01-20",
  "country": "FR",
  "barcode": "724384260921",
  "artist-credit": [{"name": "Daft Punk", "joinphrase": ""}],
  "release-group": {"id": "rg-1", "first-release-date": "1997-01-17", "secondary-types": []},
  "label-info": [{"catalog-number": "V-42609", "label": {"name": "Virgin"}}],
  "media": [
    {"tracks": [
      {"position": 1, "title": "Daftendirekt", "length": 164000,
       "recording": {"id": "rec-1", "length": 163000},
       "artist-credit": [{"name": "Daft Punk", "joinphrase": ""}]},
      {"position": 2, "title": "WDPK 83.7 FM", "length": null,
       "recording": {"id": "rec-2", "length": 28000},
       "artist-credit": [{"name": "Daft Punk", "joinphrase": ""}]}
    ]},
    {"tracks": [
      {"position": 1, "title": "Music Sounds Better", "length": 200000,
       "recording": {"id": "rec-3", "length": 200000},
       "artist-credit": [{"name": "Stardust", "joinphrase": ""}]}
    ]}
  ]
}`

const mbCompilationJSON = `{
  "id": "rel-va",
  "title": "Big Hits 2001",
  "date": "",
  "artist-credit": [{"name": "Various Artists", "joinphrase": ""}],
  "release-group": {"id": "rg-va", "first-release-date": "2001-05-01", "secondary-types": ["Compilation"]},
  "media": [
    {"tracks": [
      {"position": 1, "title": "Song A", "length": 100000,
       "recording": {"id": "rec-a", "length": 100000},
       "artist-credit": [{"name": "Artist A", "joinphrase": ""}]}
    ]}
  ]
}`

// newMBServer routes the release lookup and search endpoints over canned
// fixtures and counts requests per path prefix.
func newMBServer(t *testing.T, searchJSON string, lookupCount, searchCount *atomic.Int64) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/release/rel-1":
			lookupCount.Add(1)
			w.Write([]byte(mbHomeworkJSON))
		case "/release/rel-va":
			lookupCount.Add(1)
			w.Write([]byte(mbCompilationJSON))
		case "/release":
			searchCount.Add(1)
			w.Write([]byte(searchJSON))
		default:
			lookupCount.Add(1)
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error": "Not Found"}`))
		}
	}))
}

func testMB(srv *httptest.Server, interval time.Duration) *MusicBrainz {
	return NewMusicBrainz(MusicBrainzConfig{
		BaseURL:     srv.URL,
		HTTPClient:  srv.Client(),
		MinInterval: interval,
	})
}

func TestMusicBrainzReleaseByMBIDMapping(t *testing.T) {
	var lookups, searches atomic.Int64
	srv := newMBServer(t, `{"releases": []}`, &lookups, &searches)
	defer srv.Close()

	rel, err := testMB(srv, time.Nanosecond).ReleaseByMBID(context.Background(), "rel-1")
	if err != nil {
		t.Fatal(err)
	}
	if rel == nil {
		t.Fatal("nil release")
	}
	if rel.MBID != "rel-1" || rel.Title != "Homework" || rel.Artist != "Daft Punk" {
		t.Fatalf("identity fields wrong: %+v", rel)
	}
	if rel.ReleaseGroupMBID != "rg-1" {
		t.Fatalf("ReleaseGroupMBID = %q, want rg-1", rel.ReleaseGroupMBID)
	}
	if rel.Year != 1997 {
		t.Fatalf("Year = %d, want 1997", rel.Year)
	}
	if rel.Media != 2 {
		t.Fatalf("Media = %d, want 2", rel.Media)
	}
	if rel.Country != "FR" || rel.Barcode != "724384260921" {
		t.Fatalf("edition fields wrong: %+v", rel)
	}
	if rel.Label != "Virgin" || rel.CatalogNumber != "V-42609" {
		t.Fatalf("label fields wrong: Label=%q CatalogNumber=%q", rel.Label, rel.CatalogNumber)
	}
	if rel.Compilation || rel.VariousArtists {
		t.Fatalf("Compilation/VariousArtists = %v/%v, want neither", rel.Compilation, rel.VariousArtists)
	}
	if len(rel.Tracks) != 3 {
		t.Fatalf("len(Tracks) = %d, want 3", len(rel.Tracks))
	}
	t0 := rel.Tracks[0]
	if t0.Disc != 1 || t0.Position != 1 || t0.Title != "Daftendirekt" || t0.RecordingMBID != "rec-1" {
		t.Fatalf("track 0 wrong: %+v", t0)
	}
	if t0.DurationSec != 164 {
		t.Fatalf("track 0 DurationSec = %v, want 164 (track length preferred)", t0.DurationSec)
	}
	if t0.Artist != "" {
		t.Fatalf("track 0 Artist = %q, want empty (same as release artist)", t0.Artist)
	}
	if rel.Tracks[1].DurationSec != 28 {
		t.Fatalf("track 1 DurationSec = %v, want 28 (recording length fallback)", rel.Tracks[1].DurationSec)
	}
	t2 := rel.Tracks[2]
	if t2.Disc != 2 || t2.Position != 1 {
		t.Fatalf("track 2 disc/position wrong: %+v", t2)
	}
	if t2.Artist != "Stardust" {
		t.Fatalf("track 2 Artist = %q, want Stardust (differs from release artist)", t2.Artist)
	}
}

func TestMusicBrainzCompilationDetection(t *testing.T) {
	var lookups, searches atomic.Int64
	srv := newMBServer(t, `{"releases": []}`, &lookups, &searches)
	defer srv.Close()

	rel, err := testMB(srv, time.Nanosecond).ReleaseByMBID(context.Background(), "rel-va")
	if err != nil {
		t.Fatal(err)
	}
	if !rel.Compilation || !rel.VariousArtists {
		t.Fatalf("Compilation/VariousArtists = %v/%v, want both", rel.Compilation, rel.VariousArtists)
	}
	if rel.Year != 2001 {
		t.Fatalf("Year = %d, want 2001 (release-group first-release-date fallback)", rel.Year)
	}
	if !rel.GroupYear {
		t.Error("GroupYear = false, want the year marked as the group's")
	}
	if rel.Tracks[0].Artist != "Artist A" {
		t.Fatalf("track Artist = %q, want Artist A", rel.Tracks[0].Artist)
	}
}

func TestMusicBrainzReleaseByMBIDNotFound(t *testing.T) {
	var lookups, searches atomic.Int64
	srv := newMBServer(t, `{"releases": []}`, &lookups, &searches)
	defer srv.Close()

	rel, err := testMB(srv, time.Nanosecond).ReleaseByMBID(context.Background(), "rel-missing")
	if err != nil {
		t.Fatalf("404 must be a clean miss, got %v", err)
	}
	if rel != nil {
		t.Fatalf("want nil release, got %+v", rel)
	}
}

func TestMusicBrainzReleasesByGroup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/release" {
			t.Errorf("path = %q, want /release", r.URL.Path)
		}
		if got := r.URL.Query().Get("release-group"); got != "rg-1" {
			t.Errorf("release-group = %q, want rg-1", got)
		}
		if inc := r.URL.Query().Get("inc"); !strings.Contains(inc, "release-groups") {
			t.Errorf("inc = %q, want release-groups included (secondary types carry Compilation)", inc)
		}
		if inc := strings.Fields(r.URL.Query().Get("inc")); !slices.Contains(inc, "isrcs") {
			t.Errorf("inc = %q, want isrcs", inc)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"releases": [` + mbHomeworkJSON + `]}`))
	}))
	defer srv.Close()

	rels, err := testMB(srv, time.Nanosecond).ReleasesByGroup(context.Background(), "rg-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 1 {
		t.Fatalf("len = %d, want 1", len(rels))
	}
	if rels[0].ReleaseGroupMBID != "rg-1" {
		t.Fatalf("ReleaseGroupMBID = %q, want rg-1 (from the requested group)", rels[0].ReleaseGroupMBID)
	}
	if len(rels[0].Tracks) != 3 {
		t.Fatalf("len(Tracks) = %d, want 3 (browse includes recordings)", len(rels[0].Tracks))
	}
}

// TestMusicBrainzBrowseMarksTypedCompilation: an artist-credited
// compilation carries no "Various Artists" credit, so only the release
// group's secondary types can mark it, and it stays the artist's own.
func TestMusicBrainzBrowseMarksTypedCompilation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"releases": [{
			"id": "rel-hits",
			"title": "The Essential",
			"artist-credit": [{"name": "Artist A"}],
			"release-group": {"id": "rg-1", "secondary-types": ["Compilation"]},
			"media": [{"tracks": [{"title": "One", "position": 1, "length": 180000, "recording": {"id": "rec-1"}}]}]
		}]}`))
	}))
	defer srv.Close()

	rels, err := testMB(srv, time.Nanosecond).ReleasesByGroup(context.Background(), "rg-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 1 || !rels[0].Compilation || rels[0].VariousArtists || rels[0].GroupType != "compilation" {
		t.Fatalf("typed compilation must browse in marked, got %+v", rels)
	}
}

func TestMusicBrainzSearchHydratesTracklists(t *testing.T) {
	var lookups, searches atomic.Int64
	// The search result carries ids only, no recordings; one id 404s and
	// must be skipped.
	srv := newMBServer(t, `{"releases": [{"id": "rel-1"}, {"id": "rel-gone"}]}`, &lookups, &searches)
	defer srv.Close()

	rels, err := testMB(srv, time.Nanosecond).SearchReleases(context.Background(), "Daft Punk", "Homework", 16)
	if err != nil {
		t.Fatal(err)
	}
	if searches.Load() != 1 {
		t.Fatalf("search requests = %d, want 1", searches.Load())
	}
	if lookups.Load() != 2 {
		t.Fatalf("lookup requests = %d, want 2 (one per search hit)", lookups.Load())
	}
	if len(rels) != 1 {
		t.Fatalf("len = %d, want 1 (404 hit skipped)", len(rels))
	}
	if len(rels[0].Tracks) != 3 {
		t.Fatalf("len(Tracks) = %d, want 3 (hydrated by release lookup)", len(rels[0].Tracks))
	}
}

func TestMusicBrainzSearchLuceneEscaping(t *testing.T) {
	var gotQuery atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery.Store(r.URL.Query().Get("query"))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"releases": []}`))
	}))
	defer srv.Close()

	_, err := testMB(srv, time.Nanosecond).SearchReleases(context.Background(), `AC/DC`, `Best "Of": Volume\1`, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := `release:"Best \"Of\": Volume\\1" AND artist:"AC/DC"`
	if got, _ := gotQuery.Load().(string); got != want {
		t.Fatalf("query = %q, want %q", got, want)
	}
}

func TestMusicBrainzSearchOmitsEmptyArtist(t *testing.T) {
	var gotQuery atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery.Store(r.URL.Query().Get("query"))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"releases": []}`))
	}))
	defer srv.Close()

	if _, err := testMB(srv, time.Nanosecond).SearchReleases(context.Background(), "", "Homework", 0); err != nil {
		t.Fatal(err)
	}
	if got, _ := gotQuery.Load().(string); got != `release:"Homework"` {
		t.Fatalf("query = %q, want release clause only", got)
	}
}

func TestMusicBrainzSearchBadRequestIsCleanMiss(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	rels, err := testMB(srv, time.Nanosecond).SearchReleases(context.Background(), "a", "b", 0)
	if err != nil {
		t.Fatalf("400 must be a clean miss, got %v", err)
	}
	if rels != nil {
		t.Fatalf("want no releases, got %d", len(rels))
	}
}

// MusicBrainz answers 400 to a release id that is no MBID (a tag edited by
// hand or holding two ids): no later lookup answers it otherwise.
func TestMusicBrainzReleaseBadRequestIsCleanMiss(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error": "Invalid mbid."}`))
	}))
	defer srv.Close()

	rel, err := testMB(srv, time.Nanosecond).ReleaseByMBID(context.Background(), "not-an-mbid")
	if err != nil || rel != nil {
		t.Fatalf("release %+v, err %v, want a clean miss", rel, err)
	}
}

func TestMusicBrainzPacing(t *testing.T) {
	var lookups, searches atomic.Int64
	srv := newMBServer(t, `{"releases": []}`, &lookups, &searches)
	defer srv.Close()

	mb := testMB(srv, 50*time.Millisecond)
	start := time.Now()
	if _, err := mb.ReleaseByMBID(context.Background(), "rel-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := mb.ReleaseByMBID(context.Background(), "rel-va"); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond {
		t.Fatalf("two paced calls took %v, want >= 50ms", elapsed)
	}
}

func TestMusicBrainzCaching(t *testing.T) {
	var lookups, searches atomic.Int64
	srv := newMBServer(t, `{"releases": []}`, &lookups, &searches)
	defer srv.Close()

	mb := testMB(srv, time.Nanosecond)
	first, err := mb.ReleaseByMBID(context.Background(), "rel-1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := mb.ReleaseByMBID(context.Background(), "rel-1")
	if err != nil {
		t.Fatal(err)
	}
	if lookups.Load() != 1 {
		t.Fatalf("server requests = %d, want 1 (second call served from cache)", lookups.Load())
	}
	if first.Title != second.Title || len(first.Tracks) != len(second.Tracks) {
		t.Fatal("cached response decoded differently")
	}
}

// A search asked anew goes past the answer kept of an earlier one and is kept
// in its place, while the releases it lists are still read from theirs.
func TestASearchAgainAsksPastTheCache(t *testing.T) {
	t.Parallel()
	var searches, lookups atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if id, ok := strings.CutPrefix(r.URL.Path, "/release/"); ok {
			lookups.Add(1)
			fmt.Fprintf(w, `{"id": %q, "title": "Numbers", "media": [{"tracks": [{"position": 1, "title": "Seven", "recording": {"id": "rec"}}]}]}`, id)
			return
		}
		// The second release was added after the first search.
		releases := `{"id": "rel-1", "title": "Numbers"}`
		if searches.Add(1) > 1 {
			releases += `, {"id": "rel-2", "title": "Numbers"}`
		}
		if r.URL.Path == "/recording" {
			fmt.Fprintf(w, `{"count": 1, "recordings": [{"id": "rec", "score": 100, "title": "Seven", "releases": [%s]}]}`, releases)
			return
		}
		fmt.Fprintf(w, `{"releases": [%s]}`, releases)
	}))
	defer srv.Close()

	for name, search := range map[string]func(context.Context, *MusicBrainz) ([]*match.Release, error){
		"releases": func(ctx context.Context, mb *MusicBrainz) ([]*match.Release, error) {
			return mb.SearchReleases(ctx, "Band", "Numbers", 1)
		},
		"recordings": func(ctx context.Context, mb *MusicBrainz) ([]*match.Release, error) {
			res, err := mb.SearchRecordings(ctx, "Band", "Seven", "", "")
			return res.Releases, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			searches.Store(0)
			lookups.Store(0)
			mb := testMB(srv, time.Nanosecond)
			for i, step := range []struct {
				ctx               context.Context
				found             int
				searches, lookups int64
			}{
				{context.Background(), 1, 1, 1},
				{context.Background(), 1, 1, 1},
				{AskSearchesAnew(context.Background()), 2, 2, 2},
				{context.Background(), 2, 2, 2},
			} {
				got, err := search(step.ctx, mb)
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != step.found || searches.Load() != step.searches || lookups.Load() != step.lookups {
					t.Fatalf("search %d found %d after %d searches and %d lookups, want %d after %d and %d", i+1,
						len(got), searches.Load(), lookups.Load(), step.found, step.searches, step.lookups)
				}
			}
		})
	}
}

// mbRecordingSearchBody is a real recording-search response, captured
// verbatim: `recording:"Take On Me" AND artist:"a-ha"`, limit 3,
// 2026-08-17. Real because the shape is the whole question - the ranking
// below is only affordable if the search index embeds each release's
// group inline, which it does, types included.
//
// It is also the reported bug in one body. The first recording's release
// list opens with two compilations, then the single, then another
// compilation; the album is fifth. Walking that order and stopping at
// four asked the archive about three greatest-hits sleeves and never
// reached "Hunting High and Low".
func mbRecordingSearchBody(t *testing.T) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "musicbrainz-recording-search.json"))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestMusicBrainzCoverReleasesPreferTheAlbum(t *testing.T) {
	t.Parallel()
	var gotQuery, gotLimit atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/recording" {
			t.Errorf("path = %q, want /recording", r.URL.Path)
		}
		gotQuery.Store(r.URL.Query().Get("query"))
		gotLimit.Store(r.URL.Query().Get("limit"))
		w.Header().Set("Content-Type", "application/json")
		w.Write(mbRecordingSearchBody(t))
	}))
	defer srv.Close()

	ids, err := testMB(srv, time.Nanosecond).
		ReleaseMBIDsForRecording(context.Background(), "a-ha", "Take On Me")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := gotQuery.Load().(string); got != `recording:"Take On Me" AND artist:"a-ha"` {
		t.Fatalf("query = %q", got)
	}
	// The four "Hunting High and Low" releases, then the two "Take On Me"
	// singles. Every compilation the index ranked ahead of them is behind
	// them, and the album the old walk never reached is asked first.
	want := []string{
		"6d617149-023d-48b7-bf31-abbec68569b0",
		"201d7200-630d-480d-b06e-fe60fa12bea5",
		"efb13cf9-7bd2-418e-be2b-b1906c77f955",
		"7278957c-d2db-45ac-8950-8f07663a79a1",
		"a26f933f-7fce-4117-aea7-b9644a3dda61",
		"13815348-ea05-49a5-8ab3-599e062d4493",
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("release order =\n %q\nwant\n %q", ids, want)
	}
}

// The ranking is by kind, and the search order breaks ties - so between
// two releases of the same kind the better-matching recording still
// wins, which is the only ordering signal the index gives.
func TestMusicBrainzCoverReleaseRanking(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rg   *mbReleaseGroup
		want int
	}{
		{"an album", &mbReleaseGroup{PrimaryType: "Album"}, 0},
		{"a single", &mbReleaseGroup{PrimaryType: "Single"}, 1},
		{"an EP ranks with the rest", &mbReleaseGroup{PrimaryType: "EP"}, 2},
		{"no group at all", nil, 2},
		{
			"a compilation album is behind every album",
			&mbReleaseGroup{PrimaryType: "Album", SecondaryTypes: []string{"Compilation"}},
			3,
		},
		{
			// Ranked, not dropped: a release with a cover is still a cover.
			"a live compilation is still reachable",
			&mbReleaseGroup{PrimaryType: "Other", SecondaryTypes: []string{"Live", "Compilation"}},
			5,
		},
		{"casing is the server's to choose", &mbReleaseGroup{PrimaryType: "album"}, 0},
	}
	for _, tc := range cases {
		if got := coverReleaseRank(tc.rg); got != tc.want {
			t.Errorf("%s: rank = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// The ranking sees the whole body, not a prefix of it. A song on dozens
// of compilations would otherwise fill any cut with them and leave the
// album behind it unranked - the original bug, dropped by exactly the
// ordering this exists to distrust.
func TestMusicBrainzCoverReleasesRankTheWholeBody(t *testing.T) {
	t.Parallel()
	var body strings.Builder
	body.WriteString(`{"recordings": [{"releases": [`)
	for i := range 60 {
		if i > 0 {
			body.WriteString(",")
		}
		fmt.Fprintf(&body, `{"id": "comp-%d", "release-group": `+
			`{"primary-type": "Album", "secondary-types": ["Compilation"]}}`, i)
	}
	body.WriteString(`,{"id": "the-album", "release-group": {"primary-type": "Album"}}`)
	body.WriteString(`]}]}`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body.String()))
	}))
	defer srv.Close()

	ids, err := testMB(srv, time.Nanosecond).
		ReleaseMBIDsForRecording(context.Background(), "Artist", "Song")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != maxCoverReleases {
		t.Fatalf("len(ids) = %d, want the walk's cap %d", len(ids), maxCoverReleases)
	}
	if ids[0] != "the-album" {
		t.Fatalf("ids[0] = %q, want the album from the far end of the body", ids[0])
	}
}

// The ranking crosses recordings on purpose. A title-and-artist search
// returns the same artist performing the same song several times over
// (every probe of the real service does), and the album is routinely on
// a later hit than the compilations - so ranking each recording's
// releases separately would leave the reported bug half fixed.
//
// The cost is the case this pins in reverse: search order breaks ties,
// so a later recording wins only against a worse *kind* of release,
// never against an equal one.
func TestMusicBrainzCoverReleasesRankAcrossRecordings(t *testing.T) {
	t.Parallel()
	body := `{"recordings": [
	  {"releases": [
	    {"id": "hit1-comp", "release-group": {"primary-type": "Album", "secondary-types": ["Compilation"]}},
	    {"id": "hit1-album", "release-group": {"primary-type": "Album"}}
	  ]},
	  {"releases": [
	    {"id": "hit2-album", "release-group": {"primary-type": "Album"}},
	    {"id": "hit2-single", "release-group": {"primary-type": "Single"}}
	  ]}
	]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body))
	}))
	defer srv.Close()

	ids, err := testMB(srv, time.Nanosecond).
		ReleaseMBIDsForRecording(context.Background(), "Artist", "Song")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"hit1-album", "hit2-album", "hit2-single", "hit1-comp"}
	if !slices.Equal(ids, want) {
		t.Fatalf("release order =\n %q\nwant\n %q", ids, want)
	}
}

func TestMusicBrainzCoverReleasesCleanMiss(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"recordings": []}`))
	}))
	defer srv.Close()

	mb := testMB(srv, time.Nanosecond)
	ids, err := mb.ReleaseMBIDsForRecording(context.Background(), "Nobody", "Nothing")
	if err != nil || len(ids) != 0 {
		t.Fatalf("empty search = (%q, %v), want no ids and no error", ids, err)
	}
	// A title with nothing in it is not worth a request at all.
	if ids, err := mb.ReleaseMBIDsForRecording(context.Background(), "Artist", "  "); err != nil || ids != nil {
		t.Fatalf("blank title = (%q, %v), want nothing", ids, err)
	}
}

func TestMusicBrainzFingerprintUnsupported(t *testing.T) {
	mb := NewMusicBrainz(MusicBrainzConfig{})
	if _, err := mb.LookupFingerprint(context.Background(), matchFingerprint()); err == nil {
		t.Fatal("want error: bare MusicBrainz must not claim fingerprint lookup")
	}
}

// A recording search keeps releases from several recordings, not the first
// five of the lead hit: a popular song's lead recording sits on dozens of
// releases, and a candidate list that never names another recording cannot
// tell the song from a near namesake. The request count stays one search plus
// one lookup per kept release.
func TestMusicBrainzRecordingSearchSpansRecordings(t *testing.T) {
	t.Parallel()
	var searches, lookups atomic.Int64
	var gotLimit atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/recording" {
			searches.Add(1)
			gotLimit.Store(r.URL.Query().Get("limit"))
			w.Write(mbRecordingSearchBody(t))
			return
		}
		lookups.Add(1)
		id := strings.TrimPrefix(r.URL.Path, "/release/")
		fmt.Fprintf(w, `{"id": %q, "title": "T", "media": [{"tracks": [{"position": 1, "title": "Take On Me", "recording": {"id": "rec"}}]}]}`, id)
	}))
	defer srv.Close()

	res, err := testMB(srv, time.Nanosecond).SearchRecordings(context.Background(), "a-ha", "Take On Me", "", "")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range res.Releases {
		ids = append(ids, r.MBID[:8])
	}
	// The lead recording's two albums (ranked past the compilations the index
	// lists first), then one release of each further recording, then the lead's
	// next album.
	want := []string{"6d617149", "201d7200", "620400bc", "9e29c374", "efb13cf9"}
	if !slices.Equal(ids, want) {
		t.Fatalf("releases = %q, want %q", ids, want)
	}
	if searches.Load() != 1 || lookups.Load() != int64(len(want)) {
		t.Fatalf("requests: %d searches, %d lookups; want 1 and %d", searches.Load(), lookups.Load(), len(want))
	}
	// Every listed recording comes back from the same body, hydrated or not,
	// and the lead's untaken releases say the search was capped.
	if !res.Capped {
		t.Fatal("capped = false, want true: the lead recording lists 34 releases")
	}
	if len(res.Listed) != 3 {
		t.Fatalf("listed = %+v, want the three recordings", res.Listed)
	}
	lead, other := res.Listed[0], res.Listed[1]
	if lead.MBID != "41a84b8b-5bc7-4266-82f5-4d2e6e0f84e6" || lead.Title != "Take On Me" || lead.DurationSec != 288.84 || lead.Artist != "a\u2010ha" {
		t.Fatalf("lead listed = %+v", lead)
	}
	if other.MBID != "2aa37a8b-e90f-4d6f-8075-46a0c2d21470" || other.Title != "Take on Me" || other.DurationSec != 0 {
		t.Fatalf("second listed = %+v, want no length", other)
	}
	// One request lists a full page, so the margin sees every recording the
	// page holds; the body was captured at a page of three of 95 hits, all
	// scoring 100, so it says more were counted than listed.
	if got, _ := gotLimit.Load().(string); got != "100" {
		t.Fatalf("limit = %q, want a page of 100", got)
	}
	for _, l := range res.Listed {
		if l.Score != 100 {
			t.Fatalf("listed %s score = %d, want 100", l.MBID, l.Score)
		}
	}
	if !res.Unlisted {
		t.Fatal("unlisted = false, want true: the search counted 95 hits and listed three")
	}
}

// mbSongPage is a recording search page shaped like a real one for a plain
// title: ten takes titled "Song", one release each, then the remix the upload
// names, scored below them.
func mbSongPage() string {
	var b strings.Builder
	b.WriteString(`{"count": 11, "recordings": [`)
	for i := range 10 {
		fmt.Fprintf(&b, `{"id": "plain-%d", "score": 100, "title": "Song", "length": 200000,
			"artist-credit": [{"name": "Band"}], "releases": [{"id": "p%d"}]},`, i, i)
	}
	b.WriteString(`{"id": "remix", "score": 90, "title": "Song (X remix)", "length": 240000,
		"artist-credit": [{"name": "Band"}], "releases": [{"id": "x1"}, {"id": "x2"}]}]}`)
	return b.String()
}

// The search asks for the song as a phrase, whatever the upload named, and
// hydrates the recording titled as the upload first: listed eleventh, the
// remix is past every hit the spread would otherwise reach.
func TestMusicBrainzRecordingSearchHydratesTheNamedRecording(t *testing.T) {
	t.Parallel()
	var query atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/recording" {
			query.Store(r.URL.Query().Get("query"))
			w.Write([]byte(mbSongPage()))
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/release/")
		fmt.Fprintf(w, `{"id": %q, "title": "T", "media": [{"tracks": [{"position": 1, "title": "Song", "recording": {"id": "rec"}}]}]}`, id)
	}))
	defer srv.Close()

	for _, c := range []struct {
		named, query string
		want         []string
	}{
		{"Song (X Remix)", `(recording:"Song" OR recording:"Song (X Remix)"^3) AND artist:"Band"`, []string{"x1", "x2", "p0", "p1", "p2"}},
		{"", `recording:"Song" AND artist:"Band"`, []string{"p0", "p1", "p2", "p3", "p4"}},
	} {
		res, err := testMB(srv, time.Nanosecond).SearchRecordings(context.Background(), "Band", "Song", c.named, "")
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := query.Load().(string); got != c.query {
			t.Fatalf("named %q: query = %s, want %s", c.named, got, c.query)
		}
		var ids []string
		for _, r := range res.Releases {
			ids = append(ids, r.MBID)
		}
		if !slices.Equal(ids, c.want) {
			t.Fatalf("named %q: hydrated %q, want %q", c.named, ids, c.want)
		}
		if len(res.Listed) != 11 || res.Listed[10].Title != "Song (X remix)" || res.Listed[10].DurationSec != 240 {
			t.Fatalf("named %q: listed %+v, want all eleven", c.named, res.Listed)
		}
	}
}

// A popular song has more plain-titled recordings than a page lists, so the
// recording an upload names by a group ("Song (X Remix)") can sit past the
// page of the song's phrase. The one search asks for the title as named as
// well, boosted, so that recording ranks on the page; a search naming nothing
// more than the song sends the phrase alone. Still one search and at most
// five lookups.
func TestMusicBrainzRecordingSearchAsksForTheNamedTitleToo(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		artist, title, named, want string
	}{
		{"Band", "Song", "Song (X Remix)", `(recording:"Song" OR recording:"Song (X Remix)"^3) AND artist:"Band"`},
		{"", "Song", "Song (Live at X)", `(recording:"Song" OR recording:"Song (Live at X)"^3)`},
		{"Band", `Say "Hi"`, `Say "Hi" (Demo)`, `(recording:"Say \"Hi\"" OR recording:"Say \"Hi\" (Demo)"^3) AND artist:"Band"`},
		{"Band", `Back\Slash`, `Back\Slash (Demo)`, `(recording:"Back\\Slash" OR recording:"Back\\Slash (Demo)"^3) AND artist:"Band"`},
		{"Band", "Song", "", `recording:"Song" AND artist:"Band"`},
		{"", "Song", "", `recording:"Song"`},
	} {
		var searches, lookups atomic.Int64
		var query atomic.Value
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/recording" {
				searches.Add(1)
				query.Store(r.URL.Query().Get("query"))
				w.Write([]byte(mbSongPage()))
				return
			}
			lookups.Add(1)
			id := strings.TrimPrefix(r.URL.Path, "/release/")
			fmt.Fprintf(w, `{"id": %q, "title": "T", "media": [{"tracks": [{"position": 1, "title": "Song", "recording": {"id": "rec"}}]}]}`, id)
		}))
		res, err := testMB(srv, time.Nanosecond).SearchRecordings(context.Background(), c.artist, c.title, c.named, "")
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := query.Load().(string); got != c.want {
			t.Errorf("(%q, %q, %q): query = %s, want %s", c.artist, c.title, c.named, got, c.want)
		}
		if searches.Load() != 1 || lookups.Load() != 5 || len(res.Releases) != 5 {
			t.Errorf("(%q, %q, %q): %d searches, %d lookups, %d releases; want 1, 5 and 5", c.artist, c.title, c.named, searches.Load(), lookups.Load(), len(res.Releases))
		}
	}
}

// A page of a hundred hits is megabytes as MusicBrainz sends it (every hit
// lists its releases in full), and the cache keeps a search for days: it
// holds the listing reduced to what is read from it, not the body.
func TestMusicBrainzRecordingSearchCachesTheReducedListing(t *testing.T) {
	t.Parallel()
	raw := mbRecordingSearchBody(t)
	var searches atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/recording" {
			searches.Add(1)
			w.Write(raw)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/release/")
		fmt.Fprintf(w, `{"id": %q, "title": "T", "media": [{"tracks": [{"position": 1, "title": "Take On Me", "recording": {"id": "rec"}}]}]}`, id)
	}))
	defer srv.Close()

	mb := testMB(srv, time.Nanosecond)
	first, err := mb.SearchRecordings(context.Background(), "a-ha", "Take On Me", "", "")
	if err != nil {
		t.Fatal(err)
	}
	var cached []byte
	for key, e := range mb.core.cache {
		if strings.Contains(key, "/recording?") {
			cached = e.body
		}
	}
	// 60 KB for three recordings on 36 releases; reduced, each recording
	// keeps its id, title, credit, length, score and release ids.
	if len(cached) == 0 || len(cached) > 2048 {
		t.Fatalf("cached search entry is %d bytes of a %d byte body, want the reduced listing (under 2 KiB)", len(cached), len(raw))
	}
	if bytes.Contains(cached, []byte("release-group")) || bytes.Contains(cached, []byte("artist-credit")) {
		t.Fatalf("cached entry still holds the body's own shape: %s", cached)
	}
	second, err := mb.SearchRecordings(context.Background(), "a-ha", "Take On Me", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if searches.Load() != 1 {
		t.Fatalf("searches = %d, want the second answered from the cache", searches.Load())
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("the cached listing answered differently:\nfirst  %+v\nsecond %+v", first, second)
	}
	if !second.Capped || !second.Unlisted || len(second.Listed) != 3 || len(second.Releases) != 5 {
		t.Fatalf("from the cache: capped %v unlisted %v listed %d releases %d", second.Capped, second.Unlisted, len(second.Listed), len(second.Releases))
	}
}

// A unit naming an album its release search found nothing for (a
// compilation, credited to Various Artists) names it to the recording
// search, which hydrates the release titled so first however far down the
// listing ranks it: compilations rank last. The listing is cached per album
// named, each keeping only what that album reads.
func TestMusicBrainzRecordingSearchHydratesTheNamedAlbumFirst(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString(`{"count": 2, "recordings": [{"id": "lead", "score": 100, "title": "Song", "length": 200000,
		"artist-credit": [{"name": "Band"}], "releases": [`)
	for i := range 8 {
		fmt.Fprintf(&b, `{"id": "comp-%d", "title": "Comp %d", "release-group": {"primary-type": "Album", "secondary-types": ["Compilation"]}},`, i, i)
	}
	b.WriteString(`{"id": "sunset", "title": "Sunset Anthems", "release-group": {"primary-type": "Album", "secondary-types": ["Compilation"]}},
		{"id": "single", "title": "Song", "release-group": {"primary-type": "Single"}},
		{"id": "album", "title": "Album", "release-group": {"primary-type": "Album"}}]},
		{"id": "live", "score": 90, "title": "Song", "length": 260000, "artist-credit": [{"name": "Band"}],
		"releases": [{"id": "live-1", "title": "Live at X", "release-group": {"primary-type": "Album", "secondary-types": ["Live"]}}]}]}`)
	page := b.String()
	var searches atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/recording" {
			searches.Add(1)
			w.Write([]byte(page))
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/release/")
		fmt.Fprintf(w, `{"id": %q, "title": "T", "media": [{"tracks": [{"position": 1, "title": "Song", "recording": {"id": "rec"}}]}]}`, id)
	}))
	defer srv.Close()

	mb := testMB(srv, time.Nanosecond)
	for _, c := range []struct {
		album string
		want  []string
	}{
		{"Sunset Anthems (Remastered)", []string{"sunset", "album", "single", "live-1", "comp-0"}},
		{"", []string{"album", "single", "live-1", "comp-0", "comp-1"}},
		{"Comp 3", []string{"comp-3", "album", "single", "live-1", "comp-0"}},
		{"Sunset Anthems", []string{"sunset", "album", "single", "live-1", "comp-0"}},
	} {
		res, err := mb.SearchRecordings(context.Background(), "Band", "Song", "", c.album)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range res.Releases {
			ids = append(ids, r.MBID)
		}
		if !slices.Equal(ids, c.want) {
			t.Errorf("album %q: hydrated %q, want %q", c.album, ids, c.want)
		}
	}
	// "Sunset Anthems" and its remaster note are one album: three searches.
	if searches.Load() != 3 {
		t.Fatalf("searches = %d, want one per album named", searches.Load())
	}
}

// The lead recording of the recorded answer is on 34 releases, of which a
// search fetches a few. The listing names them all, ranked as covers are,
// fetched or not, for the engine to find the ones the library holds among them.
func TestMusicBrainzRecordingSearchListsEveryRelease(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/recording" {
			w.Write(mbRecordingSearchBody(t))
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/release/")
		fmt.Fprintf(w, `{"id": %q, "title": "T", "media": [{"tracks": [{"position": 1, "title": "Take On Me", "recording": {"id": "rec"}}]}]}`, id)
	}))
	defer srv.Close()

	mb := testMB(srv, time.Nanosecond)
	for _, from := range []string{"the search", "the cache"} {
		res, err := mb.SearchRecordings(context.Background(), "a-ha", "Take On Me", "", "")
		if err != nil {
			t.Fatal(err)
		}
		var counts []int
		for _, l := range res.Listed {
			counts = append(counts, len(l.Releases))
		}
		if !slices.Equal(counts, []int{34, 1, 1}) {
			t.Fatalf("from %s: releases listed by recording = %v, want [34 1 1]", from, counts)
		}
		lead := res.Listed[0].Releases
		const (
			album       = "6d617149-023d-48b7-bf31-abbec68569b0"
			single      = "a26f933f-7fce-4117-aea7-b9644a3dda61"
			compilation = "dde9eb1d-5810-4f34-9bf8-521396df42ce"
		)
		if lead[0] != album || slices.Index(lead, single) < 1 || lead[33] != compilation {
			t.Fatalf("from %s: lead's releases = %q, want the album first, then the single, a compilation last", from, lead)
		}
	}
}

// mbFixture reads a recorded MusicBrainz reply from testdata.
func mbFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// TestMusicBrainzLookupEditionFacts reads the edition facts from recorded
// lookups (trimmed to a few tracks): OK Computer, EMI Uden CD
// 52709206-8816-3c12-9ff6-f957f2f1eecf, and a Random Access Memories
// bootleg c7e5cfae-3313-40d5-88c8-cea90656eb45 whose tracks credit the
// featured artists, both fetched 2026-12-17.
func TestMusicBrainzLookupEditionFacts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/release/52709206-8816-3c12-9ff6-f957f2f1eecf":
			w.Write(mbFixture(t, "musicbrainz-release-okcomputer.json"))
		case "/release/c7e5cfae-3313-40d5-88c8-cea90656eb45":
			w.Write(mbFixture(t, "musicbrainz-release-ram-bootleg.json"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	mb := testMB(srv, time.Nanosecond)
	ctx := context.Background()

	okc, err := mb.ReleaseByMBID(ctx, "52709206-8816-3c12-9ff6-f957f2f1eecf")
	if err != nil {
		t.Fatal(err)
	}
	if okc.Status != "Official" || okc.Disambiguation != "EMI UDEN, made in Italy, printed in Italy" || okc.Format != "CD" {
		t.Fatalf("status/disambiguation/format = %q/%q/%q", okc.Status, okc.Disambiguation, okc.Format)
	}
	radiohead := []match.ArtistCredit{{Name: "Radiohead", MBID: "a74b1b7f-71a5-4011-9441-d0b5e4122711"}}
	if !reflect.DeepEqual(okc.Credits, radiohead) {
		t.Fatalf("Credits = %+v, want %+v", okc.Credits, radiohead)
	}
	if okc.Front == nil || !*okc.Front {
		t.Fatalf("Front = %v, want true", okc.Front)
	}
	for _, tr := range okc.Tracks {
		if tr.Artist != "" || tr.Credits != nil {
			t.Fatalf("track %q carries %q %+v, want nothing (same credit as the release)", tr.Title, tr.Artist, tr.Credits)
		}
	}

	boot, err := mb.ReleaseByMBID(ctx, "c7e5cfae-3313-40d5-88c8-cea90656eb45")
	if err != nil {
		t.Fatal(err)
	}
	if boot.Status != "Bootleg" || boot.Disambiguation != `1/2" 15 IPS` || boot.Format != "Digital Media" {
		t.Fatalf("status/disambiguation/format = %q/%q/%q", boot.Status, boot.Disambiguation, boot.Format)
	}
	daftPunk := match.ArtistCredit{Name: "Daft Punk", MBID: "056e4f3e-d505-4dad-8ec1-d04f521cbb56"}
	nile := match.ArtistCredit{Name: "Nile Rodgers", MBID: "c6d571dd-c0ae-4ac8-9500-780b1b9b25e5"}
	pharrell := match.ArtistCredit{Name: "Pharrell Williams", MBID: "149f91ef-1287-46da-9a8e-87fee02f1471"}
	want := []struct {
		title, artist string
		credits       []match.ArtistCredit
	}{
		{"Give Life Back to Music", "Daft Punk feat. Nile Rodgers", []match.ArtistCredit{daftPunk, nile}},
		{"The Game of Love", "", nil},
		{"Get Lucky", "Daft Punk feat. Pharrell Williams & Nile Rodgers", []match.ArtistCredit{daftPunk, pharrell, nile}},
	}
	if len(boot.Tracks) != len(want) {
		t.Fatalf("len(Tracks) = %d, want %d", len(boot.Tracks), len(want))
	}
	for i, w := range want {
		tr := boot.Tracks[i]
		if tr.Title != w.title || tr.Artist != w.artist || !reflect.DeepEqual(tr.Credits, w.credits) {
			t.Fatalf("track %d = %q %q %+v, want %q %q %+v", i, tr.Title, tr.Artist, tr.Credits, w.title, w.artist, w.credits)
		}
	}
}

// TestMusicBrainzFrontUnknownWithoutTheBlock: a reply with no
// cover-art-archive block leaves Front nil, never "no front".
func TestMusicBrainzFrontUnknownWithoutTheBlock(t *testing.T) {
	var lookups, searches atomic.Int64
	srv := newMBServer(t, `{"releases": []}`, &lookups, &searches)
	defer srv.Close()
	rel, err := testMB(srv, time.Nanosecond).ReleaseByMBID(context.Background(), "rel-1")
	if err != nil {
		t.Fatal(err)
	}
	if rel.Front != nil {
		t.Fatalf("Front = %v, want nil", *rel.Front)
	}
}

// TestMusicBrainzMediaFormat: formats as MusicBrainz names them, counted
// in order of first appearance. A medium of unknown format is sent as
// "format": null and drops out.
func TestMusicBrainzMediaFormat(t *testing.T) {
	cases := []struct {
		media string
		want  string
	}{
		{`[{"format": "CD"}]`, "CD"},
		{`[{"format": "CD"}, {"format": "CD"}]`, "2xCD"},
		{`[{"format": "CD"}, {"format": "DVD-Video"}]`, "CD + DVD-Video"},
		{`[{"format": "CD"}, {"format": "DVD-Video"}, {"format": "CD"}]`, "2xCD + DVD-Video"},
		{`[{"format": "CD"}, {"format": null}]`, "CD"},
		{`[{"format": null}]`, ""},
		{`[]`, ""},
	}
	for _, c := range cases {
		var rel mbRelease
		if err := json.Unmarshal([]byte(`{"id": "r", "media": `+c.media+`}`), &rel); err != nil {
			t.Fatal(err)
		}
		if got := mapMBRelease(&rel, "").Format; got != c.want {
			t.Errorf("media %s: Format = %q, want %q", c.media, got, c.want)
		}
	}
}

// mbGroupPages serves the recorded release-group browse pages by offset:
// OK Computer (b1392450-e666-3926-a536-22c65f834433, browsed 2026-12-17),
// seven of its releases over three short pages, as the 500-track cap cuts
// a page short of the limit. It records the offsets asked.
func mbGroupPages(t *testing.T, asked *[]string, fail map[string]int) *httptest.Server {
	t.Helper()
	pages := map[string][]byte{
		"0": mbFixture(t, "musicbrainz-group-page0.json"),
		"3": mbFixture(t, "musicbrainz-group-page1.json"),
		"5": mbFixture(t, "musicbrainz-group-page2.json"),
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("limit") != "100" {
			t.Errorf("limit = %q, want 100", q.Get("limit"))
		}
		off := q.Get("offset")
		*asked = append(*asked, off)
		if code, ok := fail[off]; ok {
			w.WriteHeader(code)
			return
		}
		body, ok := pages[off]
		if !ok {
			t.Errorf("offset %q asked, past the recorded pages", off)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(body)
	}))
}

func TestMusicBrainzGroupBrowsePagesEveryEdition(t *testing.T) {
	var asked []string
	srv := mbGroupPages(t, &asked, nil)
	defer srv.Close()

	rels, err := testMB(srv, time.Nanosecond).ReleasesByGroup(context.Background(), "b1392450-e666-3926-a536-22c65f834433")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"0", "3", "5"}; !slices.Equal(asked, want) {
		t.Fatalf("offsets asked = %v, want %v (one request per page, stopping at release-count)", asked, want)
	}
	want := []struct {
		mbid, format, disambiguation string
		front                        bool
	}{
		{"52709206-8816-3c12-9ff6-f957f2f1eecf", "CD", "EMI UDEN, made in Italy, printed in Italy", true},
		{"541a0976-ca45-3c0f-89e5-26bc376f58d1", `2x12" Vinyl`, "", true},
		{"16f227a1-fa4a-4d7e-bba2-6a8ca18c33a8", "CD", "", false},
		{"7169a92a-4dc1-42bb-9a21-c1c9223b68a8", "2xCD + DVD-Video", "", true},
		{"30702389-5c67-4438-9ea0-2351c8de0f1d", "Digital Media", "", true},
		{"839966ab-7612-447c-b805-2a36b3e18aa5", `3x12" Vinyl + Cassette + 2xDownload Card`, "deluxe boxed edition", true},
		{"d4635a34-caf5-3b35-9a5b-d805f1126633", "2xCD", "special collector\u2019s edition", false},
	}
	if len(rels) != len(want) {
		t.Fatalf("len = %d, want %d", len(rels), len(want))
	}
	for i, w := range want {
		r := rels[i]
		if r.MBID != w.mbid || r.Format != w.format || r.Disambiguation != w.disambiguation || r.Status != "Official" {
			t.Fatalf("release %d = %s %q %q %q, want %s %q %q Official", i, r.MBID, r.Format, r.Disambiguation, r.Status, w.mbid, w.format, w.disambiguation)
		}
		if r.Front == nil || *r.Front != w.front {
			t.Fatalf("release %d Front = %v, want %v", i, r.Front, w.front)
		}
		if len(r.Credits) != 1 || r.Credits[0].MBID != "a74b1b7f-71a5-4011-9441-d0b5e4122711" {
			t.Fatalf("release %d Credits = %+v", i, r.Credits)
		}
		if r.ReleaseGroupMBID != "b1392450-e666-3926-a536-22c65f834433" {
			t.Fatalf("release %d group = %q", i, r.ReleaseGroupMBID)
		}
	}
}

// A browse page is up to 500 tracks as MusicBrainz sends it, in the cache
// release lookups share: it holds each page reduced to what is read from it,
// and a second browse of the group is answered from it.
func TestMusicBrainzGroupBrowseCachesReducedPages(t *testing.T) {
	// The recorded pages were trimmed to a few fields when recorded: what
	// is left of them reduces to 77%. A reply as sent carries far more
	// that no browse reads (release events, packaging, artist sort names).
	const maxReducedPageShare = 80
	var asked []string
	srv := mbGroupPages(t, &asked, nil)
	defer srv.Close()

	mb := testMB(srv, time.Nanosecond)
	first, err := mb.ReleasesByGroup(context.Background(), "b1392450-e666-3926-a536-22c65f834433")
	if err != nil {
		t.Fatal(err)
	}
	var cached, raw int
	for _, name := range []string{"musicbrainz-group-page0.json", "musicbrainz-group-page1.json", "musicbrainz-group-page2.json"} {
		var b bytes.Buffer
		if err := json.Compact(&b, mbFixture(t, name)); err != nil {
			t.Fatal(err)
		}
		raw += b.Len()
	}
	pages := 0
	for key, e := range mb.core.cache {
		if !strings.Contains(key, "/release?") {
			continue
		}
		pages++
		cached += len(e.body)
		if bytes.Contains(e.body, []byte(`"release-offset"`)) {
			t.Fatalf("cached page still holds the body's own shape: %s", e.body)
		}
	}
	if pages != 3 {
		t.Fatalf("cached pages = %d, want 3", pages)
	}
	t.Logf("cached %d bytes for %d bytes of compact pages (%.0f%%)", cached, raw, 100*float64(cached)/float64(raw))
	if cached*100 > raw*maxReducedPageShare {
		t.Fatalf("cached pages are %d bytes of %d, want at most %d%%", cached, raw, maxReducedPageShare)
	}
	second, err := mb.ReleasesByGroup(context.Background(), "b1392450-e666-3926-a536-22c65f834433")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"0", "3", "5"}; !slices.Equal(asked, want) {
		t.Fatalf("offsets asked = %v, want %v (the second browse answered from the cache)", asked, want)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("the cached pages answered differently:\nfirst  %+v\nsecond %+v", first, second)
	}
}

// A reduced page decodes to the releases the raw one does, every field
// mapMBRelease fills included: the recorded browse pages, and the recorded
// lookups (the bootleg's tracks credit featured artists) as a page holds them.
func TestMusicBrainzReducedPageReadsAsTheRaw(t *testing.T) {
	bodies := map[string][]byte{}
	for _, name := range []string{"musicbrainz-group-page0.json", "musicbrainz-group-page1.json", "musicbrainz-group-page2.json"} {
		bodies[name] = mbFixture(t, name)
	}
	var lookups [][]byte
	for _, name := range []string{"musicbrainz-release-okcomputer.json", "musicbrainz-release-ram-bootleg.json"} {
		lookups = append(lookups, mbFixture(t, name))
	}
	bodies["lookups"] = []byte(`{"release-count": 2, "release-offset": 0, "releases": [` + string(bytes.Join(lookups, []byte(","))) + `]}`)
	for name, raw := range bodies {
		reduced, err := reduceBody[mbReleasePage](raw)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		read := func(body []byte) (int, []*match.Release) {
			var page mbReleasePage
			if err := json.Unmarshal(body, &page); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			var out []*match.Release
			for i := range page.Releases {
				out = append(out, mapMBRelease(&page.Releases[i], "rg"))
			}
			return page.Count, out
		}
		rawCount, want := read(raw)
		gotCount, got := read(reduced)
		if len(want) == 0 || rawCount != gotCount || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: reduced reads %d %+v, raw %d %+v", name, gotCount, got, rawCount, want)
		}
	}
}

// TestMusicBrainzGroupBrowseStopsAtTheBound: a group larger than the bound
// is browsed for the bound's pages and no more.
func TestMusicBrainzGroupBrowseStopsAtTheBound(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"release-count": 5000, "release-offset": %s, "releases": [{"id": "rel-%d", "media": []}]}`, r.URL.Query().Get("offset"), n)
	}))
	defer srv.Close()

	rels, err := testMB(srv, time.Nanosecond).ReleasesByGroup(context.Background(), "rg-big")
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != mbBrowseMaxPages || len(rels) != mbBrowseMaxPages {
		t.Fatalf("requests = %d, releases = %d, want %d of each", requests.Load(), len(rels), mbBrowseMaxPages)
	}
}

// TestMusicBrainzGroupBrowseStopsOnAnEmptyPage: a group that shrank
// between pages (releases merged on MusicBrainz) ends at the empty page.
func TestMusicBrainzGroupBrowseStopsOnAnEmptyPage(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if requests.Add(1) == 1 {
			w.Write([]byte(`{"release-count": 40, "release-offset": 0, "releases": [{"id": "rel-1", "media": []}]}`))
			return
		}
		w.Write([]byte(`{"release-count": 1, "release-offset": 1, "releases": []}`))
	}))
	defer srv.Close()

	rels, err := testMB(srv, time.Nanosecond).ReleasesByGroup(context.Background(), "rg-1")
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 2 || len(rels) != 1 {
		t.Fatalf("requests = %d, releases = %d, want 2 and 1", requests.Load(), len(rels))
	}
}

func TestMusicBrainzGroupBrowseNotFoundIsCleanMiss(t *testing.T) {
	var asked []string
	srv := mbGroupPages(t, &asked, map[string]int{"0": http.StatusNotFound})
	defer srv.Close()

	rels, err := testMB(srv, time.Nanosecond).ReleasesByGroup(context.Background(), "rg-gone")
	if err != nil || rels != nil {
		t.Fatalf("got %v, %v, want a clean miss", rels, err)
	}
}

// TestMusicBrainzGroupBrowseLaterPageFails: MusicBrainz answers 503 when
// overloaded, so a later page's failure answers the pages read before it
// beside the error naming the group and the page.
func TestMusicBrainzGroupBrowseLaterPageFails(t *testing.T) {
	var asked []string
	srv := mbGroupPages(t, &asked, map[string]int{"3": http.StatusServiceUnavailable})
	defer srv.Close()
	rels, err := testMB(srv, time.Nanosecond).ReleasesByGroup(context.Background(), "b1392450-e666-3926-a536-22c65f834433")
	if !errors.Is(err, ErrThrottled) || !strings.Contains(err.Error(), "b1392450-e666-3926-a536-22c65f834433") || !strings.Contains(err.Error(), "offset 3") {
		t.Fatalf("503 on page 2: err %v, want the refusal naming the group and the page", err)
	}
	// The refused page is asked again four times before the browse gives up.
	if want := []string{"0", "3", "3", "3", "3", "3"}; !slices.Equal(asked, want) {
		t.Fatalf("offsets asked = %v, want %v", asked, want)
	}
	var got []string
	for _, r := range rels {
		got = append(got, r.MBID)
	}
	want := []string{"52709206-8816-3c12-9ff6-f957f2f1eecf", "541a0976-ca45-3c0f-89e5-26bc376f58d1", "16f227a1-fa4a-4d7e-bba2-6a8ca18c33a8"}
	if !slices.Equal(got, want) {
		t.Fatalf("releases = %v, want page one's %v", got, want)
	}
}

// TestMusicBrainzGroupBrowseFirstPageFails: with nothing read, the failure
// is the browse's error, which identification retries on when no other
// path found a candidate.
func TestMusicBrainzGroupBrowseFirstPageFails(t *testing.T) {
	var asked []string
	srv := mbGroupPages(t, &asked, map[string]int{"0": http.StatusServiceUnavailable})
	defer srv.Close()

	rels, err := testMB(srv, time.Nanosecond).ReleasesByGroup(context.Background(), "b1392450-e666-3926-a536-22c65f834433")
	if err == nil || rels != nil {
		t.Fatalf("503 on page 1: got %d releases, err %v, want an error and no list", len(rels), err)
	}
}

// TestMusicBrainzGroupBrowseCancelledIsAnError: a run cancelled mid-browse
// (shutdown, a cancelled task) is the browse's error, not a short list to
// rank.
func TestMusicBrainzGroupBrowseCancelledIsAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	page0 := mbFixture(t, "musicbrainz-group-page0.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(page0)
		cancel()
	}))
	defer srv.Close()

	rels, err := testMB(srv, time.Nanosecond).ReleasesByGroup(ctx, "b1392450-e666-3926-a536-22c65f834433")
	if err == nil || rels != nil {
		t.Fatalf("cancelled after page 1: got %d releases, err %v, want an error and no list", len(rels), err)
	}
}

// mbHydrationServer answers a recording and a release search listing the
// release ids and the lookups by status: an id missing from status answers
// 200 with a one-track release.
func mbHydrationServer(t *testing.T, ids []string, status map[string]int) *httptest.Server {
	t.Helper()
	var hits []string
	for _, id := range ids {
		hits = append(hits, fmt.Sprintf(`{"id": %q}`, id))
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/recording":
			fmt.Fprintf(w, `{"count": 1, "recordings": [{"id": "rec", "score": 100, "title": "Song", "length": 200000,
				"artist-credit": [{"name": "Band"}], "releases": [%s]}]}`, strings.Join(hits, ","))
		case r.URL.Path == "/release":
			fmt.Fprintf(w, `{"releases": [%s]}`, strings.Join(hits, ","))
		default:
			id := strings.TrimPrefix(r.URL.Path, "/release/")
			if code := status[id]; code != 0 {
				w.WriteHeader(code)
				return
			}
			fmt.Fprintf(w, `{"id": %q, "title": "T", "media": [{"tracks": [{"position": 1, "title": "Song", "recording": {"id": "rec"}}]}]}`, id)
		}
	}))
}

func mbLogged(srv *httptest.Server) (*MusicBrainz, *bytes.Buffer) {
	var logged bytes.Buffer
	m := NewMusicBrainz(MusicBrainzConfig{
		BaseURL: srv.URL, HTTPClient: srv.Client(), MinInterval: time.Nanosecond,
		Log: slog.New(slog.NewTextHandler(&logged, nil)),
	})
	return m, &logged
}

// A listing that answered while every release lookup behind it failed is not
// a miss: the error comes back so identification retries.
func TestMusicBrainzSearchRecordingsEveryLookupFails(t *testing.T) {
	srv := mbHydrationServer(t, []string{"r1", "r2"}, map[string]int{"r1": http.StatusServiceUnavailable, "r2": http.StatusServiceUnavailable})
	defer srv.Close()

	res, err := testMB(srv, time.Nanosecond).SearchRecordings(context.Background(), "Band", "Song", "", "")
	if err == nil || !strings.Contains(err.Error(), "recording search") || !errors.Is(err, ErrThrottled) {
		t.Fatalf("err = %v, want the first lookup's failure naming the recording search", err)
	}
	if len(res.Releases) != 0 {
		t.Fatalf("releases = %d, want none", len(res.Releases))
	}
}

func TestMusicBrainzSearchRecordingsSomeLookupsFail(t *testing.T) {
	srv := mbHydrationServer(t, []string{"r1", "r2"}, map[string]int{"r1": http.StatusServiceUnavailable})
	defer srv.Close()
	mb, logged := mbLogged(srv)

	res, err := mb.SearchRecordings(context.Background(), "Band", "Song", "", "")
	if err == nil || !strings.Contains(err.Error(), "recording search") || !strings.Contains(err.Error(), "1 of 2 lookups") || !errors.Is(err, ErrThrottled) {
		t.Fatalf("one lookup failing: err %v, want the failure counted beside the release kept", err)
	}
	if len(res.Releases) != 1 || res.Releases[0].MBID != "r2" {
		t.Fatalf("releases = %+v, want r2 alone", res.Releases)
	}
	if strings.Contains(logged.String(), "level=WARN") {
		t.Fatalf("log = %q, want the failure left to the caller", logged.String())
	}
}

func TestMusicBrainzSearchRecordingsNotFoundLookupIsASkip(t *testing.T) {
	srv := mbHydrationServer(t, []string{"r1", "r2"}, map[string]int{"r1": http.StatusNotFound})
	defer srv.Close()
	mb, logged := mbLogged(srv)

	res, err := mb.SearchRecordings(context.Background(), "Band", "Song", "", "")
	if err != nil || len(res.Releases) != 1 {
		t.Fatalf("got %d releases, err %v, want one release and no error", len(res.Releases), err)
	}
	if logged.Len() != 0 {
		t.Fatalf("log = %q, want nothing for a lookup that answered not found", logged.String())
	}
}

func TestMusicBrainzSearchRecordingsOnlyNotFoundIsAMiss(t *testing.T) {
	srv := mbHydrationServer(t, []string{"r1"}, map[string]int{"r1": http.StatusNotFound})
	defer srv.Close()

	res, err := testMB(srv, time.Nanosecond).SearchRecordings(context.Background(), "Band", "Song", "", "")
	if err != nil || len(res.Releases) != 0 {
		t.Fatalf("got %d releases, err %v, want a clean miss", len(res.Releases), err)
	}
}

func TestMusicBrainzSearchReleasesEveryLookupFails(t *testing.T) {
	srv := mbHydrationServer(t, []string{"r1", "r2"}, map[string]int{"r1": http.StatusServiceUnavailable, "r2": http.StatusServiceUnavailable})
	defer srv.Close()

	rels, err := testMB(srv, time.Nanosecond).SearchReleases(context.Background(), "Band", "Album", 3)
	if err == nil || !strings.Contains(err.Error(), "release search") || !errors.Is(err, ErrThrottled) {
		t.Fatalf("err = %v, want the first lookup's failure naming the release search", err)
	}
	if len(rels) != 0 {
		t.Fatalf("releases = %d, want none", len(rels))
	}
}

func TestMusicBrainzSearchReleasesSomeLookupsFail(t *testing.T) {
	srv := mbHydrationServer(t, []string{"r1", "r2"}, map[string]int{"r1": http.StatusServiceUnavailable})
	defer srv.Close()
	mb, logged := mbLogged(srv)

	rels, err := mb.SearchReleases(context.Background(), "Band", "Album", 3)
	if err == nil || !strings.Contains(err.Error(), "release search") || !strings.Contains(err.Error(), "1 of 2 lookups") || !errors.Is(err, ErrThrottled) {
		t.Fatalf("one lookup failing: err %v, want the failure counted beside the release kept", err)
	}
	if len(rels) != 1 || rels[0].MBID != "r2" {
		t.Fatalf("releases = %+v, want r2 alone", rels)
	}
	if strings.Contains(logged.String(), "level=WARN") {
		t.Fatalf("log = %q, want the failure left to the caller", logged.String())
	}
}

// mbTwoDiscJSON is a two-disc edition as MusicBrainz answers its lookup:
// each disc with its number, title and count, a recording's codes beside it,
// two labels issuing it, one of them twice.
const mbTwoDiscJSON = `{
  "id": "rel-2cd",
  "title": "Being There",
  "date": "1996-10-29",
  "country": "US",
  "barcode": "093624623625",
  "artist-credit": [{"name": "Wilco", "joinphrase": "", "artist": {"id": "9e53f84d-ef44-4c16-9677-5fd4d78cbd7d"}}],
  "release-group": {"id": "rg-2cd", "primary-type": "Album", "first-release-date": "1996-10-29", "secondary-types": []},
  "label-info": [
    {"catalog-number": "9 46236-2", "label": {"name": "Reprise Records"}},
    {"catalog-number": "[none]", "label": {"name": "[no label]"}},
    {"catalog-number": "9 46236-2", "label": {"name": "Sire"}},
    {"catalog-number": "", "label": {"name": "Reprise Records"}},
    {"catalog-number": "REP 46236", "label": null}
  ],
  "media": [
    {"position": 1, "title": "Party Disc", "format": "CD", "track-count": 2, "tracks": [
      {"position": 1, "title": "Misunderstood", "length": 388000,
       "recording": {"id": "rec-1", "length": 388000, "isrcs": ["USRE19600785", "USRE19601785"]},
       "artist-credit": [{"name": "Wilco", "joinphrase": ""}]},
      {"position": 2, "title": "Far, Far Away", "length": 200000,
       "recording": {"id": "rec-2", "length": 200000, "isrcs": []},
       "artist-credit": [{"name": "Wilco", "joinphrase": ""}]}
    ]},
    {"position": 3, "title": "", "format": "CD", "tracks": [
      {"position": 1, "title": "Sunken Treasure", "length": 411000,
       "recording": {"id": "rec-3", "length": 411000, "isrcs": ["USRE19600795"]},
       "artist-credit": [{"name": "Wilco", "joinphrase": ""}]}
    ]}
  ]
}`

// serveMBRelease answers every release lookup with body, noting each inc.
func serveMBRelease(t *testing.T, body string, incs *[]string) *MusicBrainz {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if incs != nil {
			*incs = append(*incs, r.URL.Query().Get("inc"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return testMB(srv, time.Nanosecond)
}

// TestMusicBrainzReleaseCountsEachDiscsTracks: a track carries its own
// disc's number, total and title and its recording's ISRCs, on a fresh
// lookup and on one the cache answers. A disc with no count takes the tracks
// it lists.
func TestMusicBrainzReleaseCountsEachDiscsTracks(t *testing.T) {
	var incs []string
	mb := serveMBRelease(t, mbTwoDiscJSON, &incs)
	for _, from := range []string{"MusicBrainz", "the cache"} {
		rel, err := mb.ReleaseByMBID(context.Background(), "rel-2cd")
		if err != nil {
			t.Fatal(err)
		}
		if len(rel.Tracks) != 3 {
			t.Fatalf("from %s: %d tracks, want 3", from, len(rel.Tracks))
		}
		for i, want := range []match.ReleaseTrack{
			{Disc: 1, Position: 1, TrackTotal: 2, DiscSubtitle: "Party Disc", ISRCs: []string{"USRE19600785", "USRE19601785"}},
			{Disc: 1, Position: 2, TrackTotal: 2, DiscSubtitle: "Party Disc"},
			{Disc: 3, Position: 1, TrackTotal: 1, ISRCs: []string{"USRE19600795"}},
		} {
			got := rel.Tracks[i]
			if got.Disc != want.Disc || got.Position != want.Position || got.TrackTotal != want.TrackTotal ||
				got.DiscSubtitle != want.DiscSubtitle || !slices.Equal(got.ISRCs, want.ISRCs) {
				t.Errorf("from %s: track %d = %+v, want %+v", from, i, got, want)
			}
		}
		if rel.Barcode != "093624623625" || rel.GroupType != "album" {
			t.Errorf("from %s: barcode/type = %q/%q", from, rel.Barcode, rel.GroupType)
		}
	}
	if len(incs) != 1 || !slices.Contains(strings.Fields(incs[0]), "isrcs") {
		t.Errorf("lookups asked for %q, want one asking for isrcs", incs)
	}
}

// TestMusicBrainzReleaseJoinsItsLabels: a release two labels issued names
// both, each once, and MusicBrainz's words for having none are no label.
func TestMusicBrainzReleaseJoinsItsLabels(t *testing.T) {
	rel, err := serveMBRelease(t, mbTwoDiscJSON, nil).ReleaseByMBID(context.Background(), "rel-2cd")
	if err != nil {
		t.Fatal(err)
	}
	if rel.Label != "Reprise Records; Sire" || rel.CatalogNumber != "9 46236-2; REP 46236" {
		t.Errorf("label/catalog number = %q/%q", rel.Label, rel.CatalogNumber)
	}
	rel, err = serveMBRelease(t, string(mbFixture(t, "musicbrainz-release-ram-bootleg.json")), nil).ReleaseByMBID(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}
	if rel.Label != "" || rel.CatalogNumber != "" {
		t.Errorf("a release with no label reads %q/%q", rel.Label, rel.CatalogNumber)
	}
}

// TestMusicBrainzGroupType: the type is WaxBin's word for the group, a
// compilation or an audiobook whatever its primary type.
func TestMusicBrainzGroupType(t *testing.T) {
	for _, c := range []struct {
		primary   string
		secondary []string
		want      string
	}{
		{"Album", nil, "album"},
		{"EP", nil, "ep"},
		{"Single", nil, "single"},
		{"Album", []string{"Live"}, "album"},
		{"Album", []string{"Live", "Compilation"}, "compilation"},
		{"Album", []string{"Audiobook"}, "audiobook"},
		{"Other", []string{"Audio drama"}, "audiobook"},
		{"Album", []string{"Spokenword"}, "audiobook"},
		{"Broadcast", nil, "album"},
		{"", nil, ""},
		{"", []string{"Compilation"}, "compilation"},
	} {
		got := groupType(&mbReleaseGroup{PrimaryType: c.primary, SecondaryTypes: c.secondary})
		if got != c.want || (got != "" && !model.ValidReleaseGroupType(got)) {
			t.Errorf("%q %q = %q, want %q", c.primary, c.secondary, got, c.want)
		}
	}
}

// TestMusicBrainzVariousArtistsUnderAnotherName: a release credited to
// MusicBrainz's Various Artists under a name its sleeve prints is one, typed
// a compilation or not. A credit beside it names somebody, so it is not.
func TestMusicBrainzVariousArtistsUnderAnotherName(t *testing.T) {
	const various = `{"name": "Varios Artistas", "joinphrase": "", "artist": {"id": "89ad4ac3-39f7-470e-963a-56509c546377"}}`
	for _, c := range []struct {
		credit string
		want   bool
	}{
		{various, true},
		{`{"name": "Fania All Stars", "joinphrase": " y "}, ` + various, false},
	} {
		rel, err := serveMBRelease(t, `{"id": "r", "title": "Salsa", "artist-credit": [`+c.credit+`],
			"release-group": {"id": "g", "primary-type": "Album"}, "media": []}`, nil).ReleaseByMBID(context.Background(), "r")
		if err != nil {
			t.Fatal(err)
		}
		if rel.VariousArtists != c.want || rel.Compilation {
			t.Errorf("%q: VariousArtists/Compilation = %v/%v, want %v/false", rel.Artist, rel.VariousArtists, rel.Compilation, c.want)
		}
	}
}
