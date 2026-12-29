package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

// scriptedSearch answers every text search with releases and err, as they
// stand when it is asked.
type scriptedSearch struct {
	lookupSource
	releases []*match.Release
	err      error
}

func (s *scriptedSearch) SearchReleases(context.Context, string, string, int) ([]*match.Release, error) {
	return s.releases, s.err
}

func (s *scriptedSearch) SearchRecordings(context.Context, string, string, string, string) (match.RecordingSearch, error) {
	return match.RecordingSearch{Releases: s.releases}, s.err
}

func sevenOn(mbid string) *match.Release {
	return &match.Release{MBID: mbid, Title: "Numbers", Artist: "Band", Media: 1,
		Tracks: []match.ReleaseTrack{{Title: "Seven", Position: 1, DurationSec: 180}}}
}

// lastSearchOf is the entry's last search as its detail tells it.
func lastSearchOf(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) *ReviewSearchDTO {
	t.Helper()
	detail, err := svc.Ingest.GetReviewEntry(ctx, uc, id)
	if err != nil {
		t.Fatal(err)
	}
	return detail.LastSearch
}

// wantSearch fails unless the entry's last search is want but for its time,
// which ended since began.
func wantSearch(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string, began time.Time, want ReviewSearchDTO) {
	t.Helper()
	got := lastSearchOf(t, ctx, svc, uc, id)
	if got == nil {
		t.Fatalf("the entry tells of no search, want %+v", want)
	}
	if got.EndedAt.Before(began.Truncate(time.Second)) || got.EndedAt.After(time.Now().Add(time.Second)) {
		t.Errorf("the search ended at %v, want since %v", got.EndedAt, began)
	}
	said := *got
	said.EndedAt = time.Time{}
	if said != want {
		t.Fatalf("last search = %+v\nwant          %+v", said, want)
	}
}

func searchAgain(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string, o ReviewOverrideDTO) {
	t.Helper()
	if _, err := svc.Ingest.ReidentifyEntry(ctx, uc, id, o); err != nil {
		t.Fatal(err)
	}
	if s := lastSearchOf(t, ctx, svc, uc, id); s != nil {
		t.Fatalf("while the new search waits the entry tells of %+v, want none", s)
	}
	drainBounded(t, ctx, svc)
}

// What a finished search asked and found is read off the entry, for a typed
// search and a plain one, and stands through a decision taken back.
func TestASearchAgainRecordsWhatItAsked(t *testing.T) {
	t.Parallel()
	src := &scriptedSearch{}
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) { cfg.MatchSource = src })
	mb := ReviewSearchDTO{Provider: "musicbrainz", ProviderName: "MusicBrainz"}
	with := func(change func(*ReviewSearchDTO)) ReviewSearchDTO {
		s := mb
		change(&s)
		return s
	}
	album := func(t *testing.T) string {
		t.Helper()
		var tracks []reviewTrackDoc
		for i, title := range []string{"Six", "Seven"} {
			n := fmt.Sprint(i + 1)
			tracks = append(tracks, reviewTrackDoc{Path: "numbers/" + n + ".flac", Title: title, DurationMS: 180_000,
				Tags: map[string]string{"TITLE": title, "ARTIST": "Band", "ALBUM": "Numbers", "ALBUMARTIST": "The Band", "TRACKNUMBER": n}})
		}
		id, err := svc.Ingest.openReviewEntry(ctx, wdb.ReviewEntry{Kind: reviewKindImport, MediaType: "music",
			Origin: reviewOriginUpload, UploadedBy: admin.ID, Title: "Numbers", Artist: "The Band"},
			reviewPayload{Tracks: tracks}, true)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	t.Run("a video's title, then typed", func(t *testing.T) {
		began := time.Now()
		src.releases = nil
		id := openDownloaded(t, ctx, svc, admin.ID)
		drainBounded(t, ctx, svc)
		derived := with(func(s *ReviewSearchDTO) { s.Artist, s.Title, s.Outcome = "Playlist", "Seven", "none" })
		wantSearch(t, ctx, svc, admin, id, began, derived)

		// Nothing found twice is no list to call the same.
		searchAgain(t, ctx, svc, admin, id, ReviewOverrideDTO{})
		wantSearch(t, ctx, svc, admin, id, began, derived)

		src.releases = []*match.Release{sevenOn("rel-a"), sevenOn("rel-b")}
		typed := ReviewOverrideDTO{Artist: "Band", Title: "Seven (Official Video)"}
		found := with(func(s *ReviewSearchDTO) { s.Artist, s.Title, s.Outcome, s.Count = "Band", "Seven", "found", 2 })
		searchAgain(t, ctx, svc, admin, id, typed)
		wantSearch(t, ctx, svc, admin, id, began, found)

		// The same releases in another order are the same list.
		src.releases = []*match.Release{sevenOn("rel-b"), sevenOn("rel-a")}
		searchAgain(t, ctx, svc, admin, id, typed)
		same := found
		same.Unchanged = true
		wantSearch(t, ctx, svc, admin, id, began, same)

		// As many, one of them another.
		src.releases = []*match.Release{sevenOn("rel-b"), sevenOn("rel-c")}
		searchAgain(t, ctx, svc, admin, id, ReviewOverrideDTO{Artist: "Band", Title: "Seven", Album: "Numbers"})
		named := found
		named.Album = "Numbers"
		wantSearch(t, ctx, svc, admin, id, began, named)

		if _, _, err := svc.Ingest.DecideReviewEntry(ctx, admin, id, "skip", "", "", nil); err != nil {
			t.Fatal(err)
		}
		wantSearch(t, ctx, svc, admin, id, began, named)
		if _, _, err := svc.Ingest.RevertReviewEntry(ctx, admin, id); err != nil {
			t.Fatal(err)
		}
		wantSearch(t, ctx, svc, admin, id, began, named)
	})

	t.Run("an album", func(t *testing.T) {
		began := time.Now()
		src.releases = nil
		id := album(t)
		drainBounded(t, ctx, svc)
		wantSearch(t, ctx, svc, admin, id, began, with(func(s *ReviewSearchDTO) {
			s.Artist, s.Album, s.Outcome = "The Band", "Numbers", "none"
		}))
		src.releases = []*match.Release{sevenOn("rel-a")}
		searchAgain(t, ctx, svc, admin, id, ReviewOverrideDTO{Album: "Figures"})
		wantSearch(t, ctx, svc, admin, id, began, with(func(s *ReviewSearchDTO) {
			s.Artist, s.Album, s.Outcome, s.Count = "The Band", "Figures", "found", 1
		}))
	})

	t.Run("a book", func(t *testing.T) {
		began := time.Now()
		id, err := svc.Ingest.openReviewEntry(ctx, wdb.ReviewEntry{Kind: reviewKindImport, MediaType: "audiobook",
			Origin: reviewOriginUpload, UploadedBy: admin.ID, Title: "Dune", Artist: "Frank Herbert"},
			reviewPayload{Tracks: []reviewTrackDoc{{Path: "dune.m4b", Title: "Dune", Tags: map[string]string{"TITLE": "Dune"}}}}, false)
		if err != nil {
			t.Fatal(err)
		}
		searchAgain(t, ctx, svc, admin, id, ReviewOverrideDTO{Title: "Dune"})
		wantSearch(t, ctx, svc, admin, id, began, ReviewSearchDTO{Outcome: "off"})
	})

	// Last: it turns matching off for every entry after it.
	t.Run("matching off", func(t *testing.T) {
		began := time.Now()
		src.releases = []*match.Release{sevenOn("rel-a")}
		id := openDownloaded(t, ctx, svc, admin.ID)
		drainBounded(t, ctx, svc)
		libs, err := svc.Roots.Libraries(ctx)
		if err != nil || len(libs) == 0 {
			t.Fatalf("listing libraries: %v (%d)", err, len(libs))
		}
		for _, lib := range libs {
			if err := svc.Ingest.SetLibraryMatching(ctx, admin, lib.PID, LibraryMatching{Mode: matchingOff}); err != nil {
				t.Fatal(err)
			}
		}
		searchAgain(t, ctx, svc, admin, id, ReviewOverrideDTO{Title: "Seven"})
		wantSearch(t, ctx, svc, admin, id, began, ReviewSearchDTO{Outcome: "off"})
	})
}

// A failed search leaves no result, nor an older one's in its place, and one
// whose last attempt found candidates beside a failed lookup says what it found.
func TestAFailedSearchShowsNoResult(t *testing.T) {
	t.Parallel()
	src := &scriptedSearch{releases: []*match.Release{sevenOn("rel-a")}}
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) { cfg.MatchSource = src })
	id := openDownloaded(t, ctx, svc, admin.ID)
	drainBounded(t, ctx, svc)
	if s := lastSearchOf(t, ctx, svc, admin, id); s == nil || s.Outcome != "found" {
		t.Fatalf("the first search reads %+v, want it found", s)
	}
	lastAttempt := func() {
		t.Helper()
		if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE match_queue SET attempts = 4, next_at_ns = 0 WHERE entry_id = ?`, id); err != nil {
			t.Fatal(err)
		}
		drainBounded(t, ctx, svc)
	}

	src.releases, src.err = nil, errors.New("refused")
	searchAgain(t, ctx, svc, admin, id, ReviewOverrideDTO{Title: "Seven"})
	if d := identifyStateOf(t, ctx, svc, admin, id); d.IdentifyState != identifyRetrying || d.LastSearch != nil {
		t.Fatalf("between attempts the entry reads %q with the search %+v, want retrying with none", d.IdentifyState, d.LastSearch)
	}
	lastAttempt()
	if d := identifyStateOf(t, ctx, svc, admin, id); d.IdentifyFailure != wdb.IdentifyExhausted || d.LastSearch != nil {
		t.Fatalf("after the last attempt the entry reads %q with the search %+v, want exhausted with none", d.IdentifyFailure, d.LastSearch)
	}

	src.releases = []*match.Release{sevenOn("rel-b")}
	searchAgain(t, ctx, svc, admin, id, ReviewOverrideDTO{Title: "Seven"})
	lastAttempt()
	if s := lastSearchOf(t, ctx, svc, admin, id); s == nil || s.Outcome != "found" || s.Count != 1 || s.Unchanged {
		t.Fatalf("an incomplete last attempt reads %+v, want its one candidate found", s)
	}
}

// musicBrainzServing is the real client over a server that lists rel-a for
// every recording search, counting searches and release lookups. The first
// failing searches answer an error.
func musicBrainzServing(t *testing.T, searches, lookups, failing *atomic.Int64) match.CandidateSource {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Path, "/release/") {
			lookups.Add(1)
			fmt.Fprint(w, `{"id": "rel-a", "title": "Numbers", "media": [{"tracks": [{"position": 1, "title": "Seven", "length": 180000, "recording": {"id": "rec-a"}}]}]}`)
			return
		}
		searches.Add(1)
		if failing.Add(-1) >= 0 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, `{"count": 1, "recordings": [{"id": "rec-a", "score": 100, "title": "Seven", "releases": [{"id": "rel-a", "title": "Numbers"}]}]}`)
	}))
	t.Cleanup(srv.Close)
	return &providers.Source{MB: providers.NewMusicBrainz(providers.MusicBrainzConfig{
		BaseURL: srv.URL, HTTPClient: srv.Client(), MinInterval: time.Nanosecond,
	})}
}

// A search somebody pressed for asks the service anew, across a restart and a
// failed attempt between the press and its answer, and only that search does.
func TestAPressedSearchAsksTheServiceAnew(t *testing.T) {
	t.Parallel()
	var searches, lookups, failing atomic.Int64
	src := musicBrainzServing(t, &searches, &lookups, &failing)
	dataDir := t.TempDir()
	setup := func(cfg *Config) { cfg.MatchSource = src }
	ctx, svc, admin, stop := openServiceAt(t, dataDir, setup)
	id := openDownloaded(t, ctx, svc, admin.ID)
	drainBounded(t, ctx, svc)
	if searches.Load() != 1 || lookups.Load() != 1 {
		t.Fatalf("the first identification asked %d searches and %d releases, want one each", searches.Load(), lookups.Load())
	}
	if _, err := svc.Ingest.ReidentifyEntry(ctx, admin, id, ReviewOverrideDTO{}); err != nil {
		t.Fatal(err)
	}
	stop()

	// The client outlives the restart here, so its kept answers do too.
	ctx, svc, admin, _ = openServiceAt(t, dataDir, setup)
	failing.Store(1)
	drainBounded(t, ctx, svc)
	if searches.Load() != 2 {
		t.Fatalf("after the press %d searches were asked, want a second", searches.Load())
	}
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE match_queue SET next_at_ns = 0 WHERE entry_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	drainBounded(t, ctx, svc)
	if searches.Load() != 3 {
		t.Fatalf("after the retry %d searches were asked, want a third", searches.Load())
	}
	if lookups.Load() != 1 {
		t.Fatalf("the release was looked up %d times, want its kept answer used", lookups.Load())
	}
	if s := lastSearchOf(t, ctx, svc, admin, id); s == nil || s.Outcome != "found" || !s.Unchanged {
		t.Fatalf("the search reads %+v, want the same release found", s)
	}
	if _, p := decidedEntry(t, ctx, svc, id); p.SearchAnew {
		t.Fatal("the ended search still asks to be asked anew")
	}
	openDownloaded(t, ctx, svc, admin.ID)
	drainBounded(t, ctx, svc)
	if searches.Load() != 3 {
		t.Fatalf("another entry's identification asked the search again: %d", searches.Load())
	}
}

// A press while an identification answered from kept answers runs is a search
// of its own, though it asks for the same words.
func TestAPressDuringARunIsAskedAnew(t *testing.T) {
	t.Parallel()
	reached, release := make(chan struct{}, 1), make(chan struct{})
	var runs atomic.Int64
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.MatchSource = lookupSource{search: func(context.Context) error {
			if runs.Add(1) == 1 {
				reached <- struct{}{}
				<-release
			}
			return nil
		}}
	})
	id := openDownloaded(t, ctx, svc, admin.ID)
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Ingest.DrainMatchQueue(ctx)
	}()
	<-reached
	_, err := svc.Ingest.ReidentifyEntry(ctx, admin, id, ReviewOverrideDTO{})
	close(release)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if d := identifyStateOf(t, ctx, svc, admin, id); !d.Identifying || d.LastSearch != nil {
		t.Fatalf("as the older run ended the entry reads identifying %v with the search %+v, want the press still to run", d.Identifying, d.LastSearch)
	}
	drainBounded(t, ctx, svc)
	if runs.Load() != 2 || lastSearchOf(t, ctx, svc, admin, id) == nil {
		t.Fatalf("%d searches ran, want the pressed one after the first", runs.Load())
	}
}

// A search that ends while a decision runs, which then stops, is the entry's
// last one with all it found.
func TestAStoppedDecisionKeepsTheSearchThatEndedMeanwhile(t *testing.T) {
	t.Parallel()
	for what, found := range map[string][]*match.Release{
		"found another": {sevenOn("00000002-0000-4000-8000-000000000001")},
		"found nothing": nil,
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			src := &scriptedSearch{releases: []*match.Release{sevenOn("00000001-0000-4000-8000-000000000001")}}
			ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) { cfg.MatchSource = src })
			id := openDownloaded(t, ctx, svc, admin.ID)
			drainBounded(t, ctx, svc)
			if _, err := svc.Ingest.ReidentifyEntry(ctx, admin, id, ReviewOverrideDTO{}); err != nil {
				t.Fatal(err)
			}
			read := func() (e wdb.ReviewEntry, p reviewPayload) {
				t.Helper()
				e, err := svc.db.ReviewEntryByID(ctx, id)
				if err == nil {
					err = json.Unmarshal([]byte(e.Payload), &p)
				}
				if err != nil {
					t.Fatal(err)
				}
				return e, p
			}
			deciding, held := read()
			held.LandedWarnings = []string{"landed"}
			src.releases = found
			drainBounded(t, ctx, svc)
			_, want := read()
			want.LandedWarnings = held.LandedWarnings

			svc.Ingest.persistDecideProgress(ctx, &deciding, &held)
			if _, got := read(); marshalJSON(got) != marshalJSON(want) {
				t.Errorf("the entry holds\n%s\nwant\n%s", marshalJSON(got), marshalJSON(want))
			}
			if lastSearchOf(t, ctx, svc, admin, id) == nil {
				t.Error("the entry tells of no search")
			}
		})
	}
}
