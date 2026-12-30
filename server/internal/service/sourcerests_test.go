package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin/enrich"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

// restingSources is a SourceRests a test sets.
type restingSources struct{ rests []providers.Rest }

func (r *restingSources) Now(time.Time) []providers.Rest { return r.rests }

// down rests MusicBrainz until until, or a rest run out there leaves it.
func (r *restingSources) down(until time.Time) {
	r.rests = []providers.Rest{
		{Source: "deezer", Until: time.Now().Add(time.Hour), Reason: "timed out"},
		{Source: "musicbrainz", Since: time.Now().Add(-time.Minute), Until: until, Reason: "answered 503"},
	}
}

// outageSource is a sheddingSource that runs searching as it is searched.
type outageSource struct {
	*sheddingSource
	searching func()
}

func (s *outageSource) SearchReleases(ctx context.Context, artist, album string, tracks int) ([]*match.Release, error) {
	if s.searching != nil {
		s.searching()
	}
	return s.sheddingSource.SearchReleases(ctx, artist, album, tracks)
}

// An outage charges an identification nothing, not even its last attempt,
// and nothing is leased while it lasts. A lookup that fails with
// MusicBrainz answering the rest is charged as ever.
func TestIdentificationSpendsNoAttemptWhileMusicBrainzRests(t *testing.T) {
	t.Parallel()
	src, rests := &outageSource{sheddingSource: newSheddingSource()}, &restingSources{}
	src.refuseTagged = true
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) { cfg.MatchSource, cfg.SourceRests = src, rests })
	id := sendTideAlbum(t, ctx, svc, uc, "rel-tagged")
	due := func() (at time.Time) {
		t.Helper()
		var ns int64
		if err := svc.db.Reader().QueryRowContext(ctx, `SELECT next_at_ns FROM match_queue WHERE entry_id = ?`, id).Scan(&ns); err != nil {
			t.Fatal(err)
		}
		return time.Unix(0, ns)
	}
	for attempt := 1; attempt < maxIdentifyAttempts; attempt++ {
		drainDue(t, ctx, svc, id)
		wantRetrying(t, ctx, svc, uc, id, attempt)
	}

	// The last attempt meets the outage: it begins to rest as the run asks.
	until := time.Unix(0, time.Now().Add(20*time.Minute).UnixNano())
	src.searching = func() { rests.down(until) }
	drainDue(t, ctx, svc, id)
	wantRetrying(t, ctx, svc, uc, id, maxIdentifyAttempts-1)
	if got := due(); !got.Equal(until) {
		t.Fatalf("the job is due at %v, want as the rest ends, %v", got, until)
	}
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE match_queue SET next_at_ns = 0`); err != nil {
		t.Fatal(err)
	}
	if svc.Ingest.DrainMatchQueue(ctx) {
		t.Fatal("a job ran while MusicBrainz rests")
	}
	if n, ok := identifyJob(t, ctx, svc, id); !ok || n != maxIdentifyAttempts-1 {
		t.Fatalf("resting charged the job: %d attempts (queued %v)", n, ok)
	}
	if got := identifyStateOf(t, ctx, svc, uc, id); !got.Identifying || got.IdentifyState != identifyQueued {
		t.Fatalf("the due job reads %v, %q; want it queued", got.Identifying, got.IdentifyState)
	}

	// The rest has run out, though nothing has asked since: this run does.
	src.searching = nil
	rests.down(time.Now().Add(-time.Second))
	drainDue(t, ctx, svc, id)
	wantStoredForReview(t, ctx, svc, id)
}

// The release's own lookup failing five times still closes its entry.
func TestALookupFailingWithMusicBrainzUpStillExhausts(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.MatchSource = lookupSource{search: func(context.Context) error { return errors.New("refused") }}
		cfg.SourceRests = &restingSources{rests: []providers.Rest{{Source: "deezer", Until: time.Now().Add(time.Hour)}}}
	})
	id := openDownloaded(t, ctx, svc, admin.ID)
	for range maxIdentifyAttempts {
		drainDue(t, ctx, svc, id)
	}
	if got := identifyStateOf(t, ctx, svc, admin, id); got.Identifying || got.IdentifyFailure != wdb.IdentifyExhausted {
		t.Fatalf("identifying %v, failure %q; want it exhausted", got.Identifying, got.IdentifyFailure)
	}
}

// A release MusicBrainz never answers for, alone in the queue, rests it each
// time as an outage does, and a server that cannot reach MusicBrainz at all
// has it rest for good. Past identifyOutageMax jobs run again, rest or no
// rest, and their tries count.
func TestAnIdentificationEndsWhereMusicBrainzStaysAway(t *testing.T) {
	t.Parallel()
	rests := &restingSources{}
	since := time.Now()
	ctx, svc, admin, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.SourceRests = rests
		cfg.MatchSource = lookupSource{search: func(context.Context) error {
			rests.rests = []providers.Rest{{Source: "musicbrainz", Since: since, Until: time.Now().Add(time.Hour)}}
			return errors.New("timed out")
		}}
	})
	id := openDownloaded(t, ctx, svc, admin.ID)
	run := func() {
		rests.rests = nil
		drainDue(t, ctx, svc, id)
	}
	for range maxIdentifyAttempts {
		run()
	}
	wantRetrying(t, ctx, svc, admin, id, 0)
	since = time.Now().Add(-identifyOutageMax - time.Minute)
	run()
	for range maxIdentifyAttempts - 1 {
		drainDue(t, ctx, svc, id)
	}
	if got := identifyStateOf(t, ctx, svc, admin, id); got.Identifying || got.IdentifyFailure != wdb.IdentifyExhausted {
		t.Fatalf("identifying %v, failure %q; want it exhausted", got.Identifying, got.IdentifyFailure)
	}
}

// So do the lookups a fill makes for the credits, its release answered from the
// client's cache, and those made for an entry somebody opened.
func TestAFillsCreditsGoPastARest(t *testing.T) {
	t.Parallel()
	var known, sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("inc"), "isrcs") && strings.HasSuffix(r.URL.Path, approvedRelease) {
			known.Add(1)
			_, _ = w.Write([]byte(`{"id":"` + approvedRelease + `","title":"Filled","media":[]}`))
			return
		}
		sent.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	mb := providers.NewMusicBrainz(providers.MusicBrainzConfig{BaseURL: srv.URL, HTTPClient: srv.Client(), MinInterval: time.Nanosecond})
	f := openApprovalTracksWith(t, nil, func(c *Config) {
		c.MatchSource, c.ReleaseCredits = &providers.Source{MB: mb}, mb.ReleaseCredits
	}, approvalTrack{title: "One", album: "Filled", tags: map[string]string{"MUSICBRAINZ_ALBUMID": approvedRelease}})
	if _, err := mb.ReleaseByMBID(f.ctx, approvedRelease); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		_, _ = mb.ReleaseCredits(f.ctx, approvedRelease)
	}
	if _, err := mb.ReleaseCredits(f.ctx, approvedRelease); !errors.Is(err, providers.ErrThrottled) || sent.Load() != 3 {
		t.Fatalf("a background ask = %v after %d requests, want the source resting", err, sent.Load())
	}
	if out, err := f.svc.Ingest.FillAlbum(f.ctx, apiPID(PrefixAlbum, f.items[0].AlbumPID), false); err != nil || known.Load() != 1 || !out.CreditsUnanswered {
		t.Fatalf("the fill = %+v, %v with %d lookups of the release", out, err, known.Load())
	}
	if sent.Load() != 4 {
		t.Errorf("%d requests, want the fill to ask for the credits past the rest", sent.Load())
	}
	f.svc.Ingest.lookUpHeld(f.ctx, []string{rematchRelease}, time.Minute)
	if sent.Load() != 5 {
		t.Errorf("%d requests, want the release the library holds asked for past the rest", sent.Load())
	}
}

// What a person waits on goes out while its source rests: Fetch metadata,
// its preview, and an album's fill.
func TestWhatAPersonWaitsOnGoesPastARest(t *testing.T) {
	t.Parallel()
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sent.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	mb := providers.NewMusicBrainz(providers.MusicBrainzConfig{BaseURL: srv.URL, HTTPClient: srv.Client(), MinInterval: time.Nanosecond})
	deezer := providers.NewDeezer(providers.DeezerConfig{BaseURL: srv.URL, HTTPClient: srv.Client(), MinInterval: time.Nanosecond})
	f := openApprovalTracksWith(t, nil, func(c *Config) {
		c.MatchSource, c.EnrichmentProviders = &providers.Source{MB: mb}, []enrich.Provider{deezer}
	}, approvalTrack{title: "One", album: "Filled", tags: map[string]string{"MUSICBRAINZ_ALBUMID": approvedRelease}})
	item := apiPID(PrefixTrack, f.items[0].PID)
	cover := []string{enrichWantCover}
	for name, c := range map[string]struct{ background, person func() error }{
		"the preview": {
			func() error {
				_, err := deezer.Enrich(f.ctx, enrich.Request{Type: enrich.TargetReleaseGroup, Title: "Filled", Want: enrich.CapCover})
				return err
			},
			func() error { _, err := f.svc.Enrichment.EnrichPreviewFor(f.ctx, f.uc, item, cover); return err },
		},
		"the fetch": {
			func() error {
				_, err := deezer.Enrich(f.ctx, enrich.Request{Type: enrich.TargetReleaseGroup, Title: "Filled", Want: enrich.CapCover})
				return err
			},
			func() error { _, err := f.svc.Enrichment.EnrichItemFor(f.ctx, f.uc, item, cover, nil); return err },
		},
		"the fill": {
			func() error { _, err := mb.ReleaseByMBID(f.ctx, approvedRelease); return err },
			func() error {
				_, err := f.svc.Ingest.FillAlbum(f.ctx, apiPID(PrefixAlbum, f.items[0].AlbumPID), false)
				return err
			},
		},
	} {
		for range 3 {
			_ = c.background()
		}
		if err := c.background(); !errors.Is(err, providers.ErrThrottled) {
			t.Fatalf("%s: a fourth background ask = %v, want its source resting", name, err)
		}
		before := sent.Load()
		if err := c.person(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if sent.Load() == before {
			t.Errorf("%s did not ask the resting source", name)
		}
	}
}
