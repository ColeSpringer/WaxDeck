package providers

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/match"
)

func matchFingerprint() match.Fingerprint {
	return match.Fingerprint{Value: "AQAAfingerprint", DurationSec: 215}
}

const acoustOKJSON = `{
  "status": "ok",
  "results": [
    {"score": 0.97,
     "recordings": [
       {"id": "rec-1", "releasegroups": [{"id": "rg-1"}, {"id": "rg-2"}]},
       {"id": "rec-2", "releasegroups": [{"id": "rg-3"}]}
     ]}
  ]
}`

func testAcoust(srv *httptest.Server, key string) *AcoustID {
	return NewAcoustID(AcoustIDConfig{
		BaseURL:     srv.URL,
		APIKey:      key,
		HTTPClient:  srv.Client(),
		MinInterval: time.Nanosecond,
	})
}

func TestAcoustIDLookup(t *testing.T) {
	var gotBody, gotCT atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/lookup" {
			t.Errorf("got %s %s, want POST /lookup", r.Method, r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		gotBody.Store(string(b))
		gotCT.Store(r.Header.Get("Content-Type"))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(acoustOKJSON))
	}))
	defer srv.Close()

	hits, err := testAcoust(srv, "key123").LookupFingerprint(context.Background(), matchFingerprint())
	if err != nil {
		t.Fatal(err)
	}
	if ct, _ := gotCT.Load().(string); ct != "application/x-www-form-urlencoded" {
		t.Fatalf("Content-Type = %q, want application/x-www-form-urlencoded", ct)
	}
	body, _ := gotBody.Load().(string)
	for _, want := range []string{
		"client=key123",
		"duration=215",
		"fingerprint=AQAAfingerprint",
		"meta=recordingids+releasegroupids",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("form body %q missing %q", body, want)
		}
	}
	if len(hits) != 2 {
		t.Fatalf("len(hits) = %d, want 2 (one per recording)", len(hits))
	}
	h0 := hits[0]
	if h0.RecordingMBID != "rec-1" || h0.Score != 0.97 {
		t.Fatalf("hit 0 wrong: %+v", h0)
	}
	if len(h0.ReleaseGroupMBIDs) != 2 || h0.ReleaseGroupMBIDs[0] != "rg-1" || h0.ReleaseGroupMBIDs[1] != "rg-2" {
		t.Fatalf("hit 0 release groups wrong: %+v", h0.ReleaseGroupMBIDs)
	}
	if hits[1].RecordingMBID != "rec-2" || len(hits[1].ReleaseGroupMBIDs) != 1 {
		t.Fatalf("hit 1 wrong: %+v", hits[1])
	}
}

func TestAcoustIDEmptyKeyShortCircuits(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer srv.Close()

	hits, err := testAcoust(srv, "").LookupFingerprint(context.Background(), matchFingerprint())
	if err != nil {
		t.Fatal(err)
	}
	if hits != nil {
		t.Fatalf("want nil hits, got %+v", hits)
	}
	if requests.Load() != 0 {
		t.Fatalf("server requests = %d, want 0", requests.Load())
	}
}

// acoustRejectedKeyJSON is AcoustID's answer to a key it does not take,
// such as a user key set where an application key belongs.
const acoustRejectedKeyJSON = `{"status": "error", "error": {"code": 4, "message": "invalid API key"}}`

// A lookup AcoustID refuses for the request itself (the key, the
// fingerprint) is a clean miss no later attempt can change, warned about
// once rather than on every lookup.
func TestAcoustIDRefusedRequestIsACleanMiss(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"rejected with 400", http.StatusBadRequest},
		{"error status in a 200", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				w.Write([]byte(acoustRejectedKeyJSON))
			}))
			defer srv.Close()
			var logged bytes.Buffer
			a := NewAcoustID(AcoustIDConfig{
				BaseURL: srv.URL, APIKey: "user-key-secret", HTTPClient: srv.Client(), MinInterval: time.Nanosecond,
				Log: slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn})),
			})
			for range 3 {
				hits, err := a.LookupFingerprint(context.Background(), matchFingerprint())
				if err != nil || hits != nil {
					t.Fatalf("hits %+v, err %v, want a clean miss", hits, err)
				}
			}
			out := logged.String()
			if n := strings.Count(out, "level=WARN"); n != 1 || !strings.Contains(out, "invalid API key") {
				t.Fatalf("log %q, want one warning naming the refusal", out)
			}
			if strings.Contains(out, "user-key-secret") {
				t.Fatalf("log %q carries the key", out)
			}
		})
	}
}

// A failing service is an error a later attempt can cure.
func TestAcoustIDServerErrorFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	if _, err := testAcoust(srv, "key123").LookupFingerprint(context.Background(), matchFingerprint()); err == nil {
		t.Fatal("want the failure, got a clean miss")
	}
}

// gatherRelease is a three-track album as MusicBrainz answers its lookup.
const gatherRelease = `{
  "id": "rel-album", "title": "Album", "date": "2001-05-01",
  "artist-credit": [{"name": "Band", "joinphrase": ""}],
  "release-group": {"id": "rg-album", "first-release-date": "2001-05-01", "primary-type": "Album", "secondary-types": []},
  "status": "Official",
  "media": [{"tracks": [
    {"position": 1, "title": "One", "length": 180000, "recording": {"id": "rec-one", "length": 180000}, "artist-credit": [{"name": "Band"}]},
    {"position": 2, "title": "Two", "length": 181000, "recording": {"id": "rec-two", "length": 181000}, "artist-credit": [{"name": "Band"}]},
    {"position": 3, "title": "Three", "length": 182000, "recording": {"id": "rec-three", "length": 182000}, "artist-credit": [{"name": "Band"}]}
  ]}]
}`

// gatherUnit is that album as tagged files, fingerprinted or not.
func gatherUnit(prints bool) match.Unit {
	var u match.Unit
	for i, title := range []string{"One", "Two", "Three"} {
		tr := match.Track{
			PID:  "t" + title,
			Path: "/lib/Band/Album/" + title + ".flac",
			Tags: map[string]string{
				"ARTIST": "Band", "ALBUMARTIST": "Band", "ALBUM": "Album", "TITLE": title,
				"TRACKNUMBER": strconv.Itoa(i + 1),
			},
			DurationSec: float64(180 + i),
		}
		if prints {
			tr.Fingerprint = "AQAA" + title
		}
		u.Tracks = append(u.Tracks, tr)
	}
	return u
}

// Only a fingerprint lookup a later attempt can cure leaves the gather
// incomplete. A key AcoustID rejects costs the album its fingerprint
// evidence, not its tags and search: it applies as it does without
// fingerprints.
func TestFingerprintFailuresAndTheGather(t *testing.T) {
	mbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/release":
			w.Write([]byte(`{"releases": [{"id": "rel-album"}]}`))
		case "/release/rel-album":
			w.Write([]byte(gatherRelease))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mbSrv.Close()

	for _, tc := range []struct {
		name     string
		prints   bool
		status   int
		body     string
		complete bool
	}{
		{"no fingerprints", false, 0, "", true},
		{"key rejected", true, http.StatusBadRequest, acoustRejectedKeyJSON, true},
		{"throttled", true, http.StatusTooManyRequests, "", false},
		{"service failing", true, http.StatusInternalServerError, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			}))
			defer acSrv.Close()
			src := &Source{MB: testMB(mbSrv, time.Nanosecond), Acoust: testAcoust(acSrv, "key123")}

			p, err := match.NewEngine(src, match.Config{}).Identify(context.Background(), gatherUnit(tc.prints))
			if err != nil {
				t.Fatal(err)
			}
			if best := p.Best(); best == nil || best.Release.MBID != "rel-album" {
				t.Fatalf("best %+v, want the album", best)
			}
			if !tc.complete {
				if p.Incomplete() == nil || p.Decision != match.DecisionReview {
					t.Fatalf("incomplete %v, decision %v, want an incomplete gather waiting", p.Incomplete(), p.Decision)
				}
				return
			}
			if p.Incomplete() != nil || p.Decision != match.DecisionAutoApply {
				t.Fatalf("incomplete %v, decision %v, want a complete gather applying", p.Incomplete(), p.Decision)
			}
		})
	}
}

func TestSourceDelegation(t *testing.T) {
	var lookups, searches atomic.Int64
	mbSrv := newMBServer(t, `{"releases": [{"id": "rel-1"}]}`, &lookups, &searches)
	defer mbSrv.Close()
	acSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(acoustOKJSON))
	}))
	defer acSrv.Close()

	src := &Source{MB: testMB(mbSrv, time.Nanosecond), Acoust: testAcoust(acSrv, "key123")}
	var _ match.CandidateSource = src

	rel, err := src.ReleaseByMBID(context.Background(), "rel-1")
	if err != nil || rel == nil || rel.Title != "Homework" {
		t.Fatalf("ReleaseByMBID via Source: rel=%+v err=%v", rel, err)
	}
	rels, err := src.SearchReleases(context.Background(), "Daft Punk", "Homework", 16)
	if err != nil || len(rels) != 1 {
		t.Fatalf("SearchReleases via Source: len=%d err=%v", len(rels), err)
	}
	hits, err := src.LookupFingerprint(context.Background(), matchFingerprint())
	if err != nil || len(hits) != 2 {
		t.Fatalf("LookupFingerprint via Source: len=%d err=%v", len(hits), err)
	}
}

func TestSourceFingerprintWithoutAcoustID(t *testing.T) {
	src := &Source{MB: NewMusicBrainz(MusicBrainzConfig{})}
	hits, err := src.LookupFingerprint(context.Background(), matchFingerprint())
	if err != nil || hits != nil {
		t.Fatalf("nil Acoust must be a clean miss, got hits=%+v err=%v", hits, err)
	}

	src.Acoust = NewAcoustID(AcoustIDConfig{})
	hits, err = src.LookupFingerprint(context.Background(), matchFingerprint())
	if err != nil || hits != nil {
		t.Fatalf("empty key must be a clean miss, got hits=%+v err=%v", hits, err)
	}
}
