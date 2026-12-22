package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// newTenSecondTrack is the catalog fixture with one track long enough to
// be left a few seconds in, "Long Tail".
func newTenSecondTrack(t *testing.T) (context.Context, *Library, *UserCtx, string) {
	t.Helper()
	ctx, svc, uc := newCatalogFixtureWith(t, catalogFixtureOptions{extra: func(t *testing.T, dir string) {
		if _, err := fixtures.Generate(dir, fixtures.Spec{Name: "tail", Codec: fixtures.CodecFLAC, Duration: 10 * time.Second,
			Tags: map[string]string{"TITLE": "Long Tail", "ARTIST": "Test Ensemble", "ALBUM": "Signal Garden", "GENRE": "Ambient"}}); err != nil {
			t.Fatal(err)
		}
	}})
	pid, _ := fixtureTrackPID(t, ctx, svc, uc, "Long Tail")
	return ctx, svc, uc, pid
}

// countedRows reads every recorded session of the user as id to counted.
func countedRows(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) map[string]bool {
	t.Helper()
	rows, err := svc.db.Reader().QueryContext(ctx, `SELECT session_id, counted FROM listen_sessions WHERE user_id = ?`, uc.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		var counted bool
		if err := rows.Scan(&id, &counted); err != nil {
			t.Fatal(err)
		}
		out[id] = counted
	}
	return out
}

// A music session is a play by how much of it was heard. One skipped to
// its end is recorded with its minutes and is no play anywhere: no mark,
// no scrobble, no listen. A history moved in keeps its source's word.
func TestAMusicListenCountsByTimeHeard(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, pid := newTenSecondTrack(t)
	if err := svc.db.UpsertScrobbleConnection(ctx, wdb.ScrobbleConnection{UserID: uc.ID, Service: "listenbrainz", SealedSecret: []byte("sealed"), Username: "ada", CreatedAtNS: 1}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Hour)
	report := func(id string, ms int64, finished bool, source string) {
		t.Helper()
		res, err := svc.Playback.IngestListens(ctx, uc, []ListenSession{{
			SessionID: id, PID: pid, StartedAt: at, MsPlayed: ms, Finished: finished, Source: source,
		}})
		if err != nil || res.Accepted != 1 {
			t.Fatalf("%s: ingest = %+v (%v), want it accepted", id, res, err)
		}
	}
	scrobbles := func() int {
		t.Helper()
		var n int
		if err := svc.db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM scrobble_outbox`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	report("skipped-to-the-end", 2000, true, "live")
	report("measured-short", 2000, false, "import")
	st, err := svc.Playback.PlayState(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	if st.Played || st.Finished || st.PlayCount != 0 || scrobbles() != 0 {
		t.Fatalf("two seconds of ten left %+v and %d scrobbles, want no play at all", st, scrobbles())
	}
	report("half-heard", 5000, false, "live")
	report("called-finished", 2000, true, "import")
	if st, err = svc.Playback.PlayState(ctx, uc, pid); err != nil {
		t.Fatal(err)
	}
	if !st.Played || st.PlayCount != 2 || scrobbles() != 1 {
		t.Fatalf("after two plays: %+v and %d scrobbles, want 2 plays and the live one scrobbled", st, scrobbles())
	}

	want := map[string]bool{"skipped-to-the-end": false, "measured-short": false, "half-heard": true, "called-finished": true}
	if got := countedRows(t, ctx, svc, uc); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("counted = %v, want %v", got, want)
	}
}

// Spoken word is a listen from thirty seconds heard, or by its source's
// word in a history moved in.
func TestASpokenListenCountsFromThirtySeconds(t *testing.T) {
	ctx, svc, uc, _ := openPodcastFixture(t)
	feed, _ := timedFeed(t)
	ep := followedEpisode(t, ctx, svc, uc, feed)
	at := time.Now().UTC().Add(-time.Hour)
	res, err := svc.Playback.IngestListens(ctx, uc, []ListenSession{
		{SessionID: "under", PID: ep, StartedAt: at, MsPlayed: 29_999},
		{SessionID: "at", PID: ep, StartedAt: at, MsPlayed: 30_000},
		{SessionID: "imported", PID: ep, StartedAt: at, MsPlayed: 5000, Source: "import"},
		{SessionID: "imported-finished", PID: ep, StartedAt: at, MsPlayed: 5000, Finished: true, Source: "import"},
	})
	if err != nil || res.Accepted != 4 {
		t.Fatalf("ingest = %+v (%v), want all four accepted", res, err)
	}
	want := map[string]bool{"under": false, "at": true, "imported": false, "imported-finished": true}
	if got := countedRows(t, ctx, svc, uc); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("counted = %v, want %v", got, want)
	}
}

// What did not count keeps its time, its day and its streak, and is no
// listen, no play, no ranked entry and no distinct item anywhere.
func TestAnUncountedListenKeepsOnlyItsTime(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	_, heard := fixtureTrackPID(t, ctx, svc, uc, "Amber Waves")
	_, skipped := fixtureTrackPID(t, ctx, svc, uc, "Delta Groove")
	// Mid-June of a past year: two days in a row, one with nothing counted.
	year := time.Now().UTC().Year() - 1
	day := time.Date(year, 6, 15, 12, 0, 0, 0, time.UTC)
	row := func(id, pid, media string, at time.Time, ms int64, counted bool) wdb.ListenSession {
		return wdb.ListenSession{UserID: uc.ID, SessionID: id, ItemPID: pid, MediaType: media, StartedAt: at,
			MsPlayed: ms, SkippedMs: 10, Client: "test", Source: "live", Counted: counted}
	}
	if _, err := svc.db.InsertListens(ctx, []wdb.ListenSession{
		row("heard", string(heard), "music", day, 1000, true),
		row("heard-again-short", string(heard), "music", day, 200, false),
		row("skipped", string(skipped), "music", day.AddDate(0, 0, 1), 3000, false),
		row("episode-short", "01GONE", "podcast", day, 400, false),
	}); err != nil {
		t.Fatal(err)
	}

	stats, err := svc.Reads.ListeningStats(ctx, uc, "all", "day", "")
	if err != nil {
		t.Fatal(err)
	}
	if stats.TotalMs != 4600 || stats.TimeSavedMs != 40 || stats.Sessions != 1 {
		t.Errorf("stats = %d ms, %d saved, %d sessions; want 4600, 40 and 1", stats.TotalMs, stats.TimeSavedMs, stats.Sessions)
	}
	if len(stats.Buckets) != 2 || stats.Buckets[0].Ms != 1600 || stats.Buckets[0].Sessions != 1 ||
		stats.Buckets[1].Ms != 3000 || stats.Buckets[1].Sessions != 0 {
		t.Errorf("buckets = %+v, want both days' time and the first day's one listen", stats.Buckets)
	}
	media := map[string]MediaTypeListening{}
	for _, m := range stats.ByMediaType {
		media[m.MediaType] = m
	}
	if m := media["music"]; m.Ms != 4200 || m.Sessions != 1 {
		t.Errorf("music = %+v, want 4200 ms over one listen", m)
	}
	if m := media["podcast"]; m.Ms != 400 || m.Sessions != 0 {
		t.Errorf("podcast = %+v, want 400 ms over none", m)
	}

	heat, err := svc.Reads.ListeningHeatmap(ctx, uc, year, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(heat.Days) != 2 || heat.LongestStreakDays != 2 || heat.Days[0].Sessions != 1 ||
		heat.Days[1].Ms != 3000 || heat.Days[1].Sessions != 0 {
		t.Errorf("heatmap = %+v, want both days, the second with time and no listen, and a two-day streak", heat)
	}

	for kind, want := range map[string]int{"tracks": 1, "artists": 1, "genres": 1, "episodes": 0} {
		top, err := svc.Reads.TopListFor(ctx, uc, kind, "all", 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(top.Entries) != want {
			t.Errorf("top %s = %+v, want %d", kind, top.Entries, want)
			continue
		}
		if want == 1 && (top.Entries[0].Ms != 1000 || top.Entries[0].Plays != 1) {
			t.Errorf("top %s = %+v, want the counted listen's own time and one play", kind, top.Entries[0])
		}
	}

	log, err := svc.Reads.ListenLog(ctx, uc, "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(log.Sessions) != 1 || log.Sessions[0].SessionID != "heard" {
		t.Errorf("log = %+v, want the one listen", log.Sessions)
	}

	recap, err := svc.Reads.UserYearInReview(ctx, uc, year)
	if err != nil {
		t.Fatal(err)
	}
	if recap.TotalMs != 4600 || recap.TimeSavedMs != 40 || recap.Sessions != 1 || recap.DistinctItems != 1 ||
		recap.LongestStreakDays != 2 || recap.ByMonth[5].Ms != 4600 || recap.ByMonth[5].Sessions != 1 {
		t.Errorf("recap = %+v, want all the time, one listen of one item and a two-day streak", recap)
	}
	if len(recap.TopTracks) != 1 || recap.TopTracks[0].Ms != 1000 || recap.TopTracks[0].Plays != 1 || len(recap.TopShows) != 0 {
		t.Errorf("recap tops = %+v / %+v, want the counted track alone", recap.TopTracks, recap.TopShows)
	}

	server, err := svc.Reads.ServerWideYearInReview(ctx, uc, year)
	if err != nil {
		t.Fatal(err)
	}
	if server.TotalMs != 4600 || server.Sessions != 1 || server.Participants != 1 ||
		len(server.TopTracks) != 1 || server.TopTracks[0].Ms != 1000 {
		t.Errorf("server recap = %+v, want all the time and one listen", server)
	}
}

// Someone whose whole year is time that never counted still took part.
func TestAnUncountedListenerStillTakesPart(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	_, pid := fixtureTrackPID(t, ctx, svc, uc, "Amber Waves")
	at := time.Now().UTC()
	if _, err := svc.db.InsertListens(ctx, []wdb.ListenSession{{UserID: uc.ID, SessionID: "short", ItemPID: string(pid),
		MediaType: "music", StartedAt: at, MsPlayed: 300}}); err != nil {
		t.Fatal(err)
	}
	server, err := svc.Reads.ServerWideYearInReview(ctx, uc, at.Year())
	if err != nil {
		t.Fatal(err)
	}
	if server.Participants != 1 || server.Sessions != 0 || server.TotalMs != 300 || len(server.TopTracks) != 0 {
		t.Fatalf("server recap = %+v, want one participant, 300 ms and no listen", server)
	}
}
