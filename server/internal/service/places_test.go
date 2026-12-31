package service

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/connect"
)

// placesFixture is a library with one item of each length the place
// rules tell apart, by API pid.
type placesFixture struct {
	ctx context.Context
	svc *Library
	uc  *UserCtx

	song    string // ten seconds
	set     string // forty minutes
	book    string // forty minutes, one file
	episode string // ten minutes, never fetched
	feed    string
	media   string // the episode's enclosure
}

const (
	placeMinute = int64(60_000)
	setLength   = 40 * placeMinute
	episodeLen  = 10 * placeMinute
)

func newPlacesFixture(t *testing.T) placesFixture {
	t.Helper()
	music, books, dir := t.TempDir(), t.TempDir(), t.TempDir()
	if _, err := fixtures.GenerateLong(music, "The Long Set", 40*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.GenerateLong(books, "The Long Book", 40*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Generate(music, fixtures.Spec{Name: "song", Codec: fixtures.CodecFLAC, Duration: 10 * time.Second,
		Tags: map[string]string{"TITLE": "The Song", "ARTIST": "Test Ensemble", "ALBUM": "Places"}}); err != nil {
		t.Fatal(err)
	}
	ctx, svc, uc, _ := openServiceAt(t, dir, func(cfg *Config) {
		cfg.Roots = []Root{{Name: "music", Path: music}, {Name: "books", Path: books, Media: "audiobook"}}
		cfg.PodcastDir = filepath.Join(dir, "podcasts")
		cfg.PodcastRootName = "podcasts"
		cfg.AllowPrivateFeedHosts = true
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	f := &migrateFixture{svc: svc, uc: uc}
	p := placesFixture{ctx: ctx, svc: svc, uc: uc,
		song: f.itemPID(t, ctx, model.KindTrack, "The Song"),
		set:  f.itemPID(t, ctx, model.KindTrack, "The Long Set"),
		book: f.itemPID(t, ctx, model.KindBook, "The Long Book"),
	}
	p.feed, p.media = timedFeed(t)
	sub, _, err := p.svc.Podcasts.Subscribe(ctx, p.uc, SubscribeRequest{URL: p.feed})
	if err != nil {
		t.Fatal(err)
	}
	eps, _, err := p.svc.Podcasts.Episodes(ctx, p.uc, sub.Show.PID, EpisodesNewest, "", 10)
	if err != nil || len(eps) != 1 {
		t.Fatalf("episodes = %+v (%v), want the feed's one", eps, err)
	}
	p.episode = eps[0].PID
	for pid, want := range map[string]int64{p.song: 10_000, p.set: setLength, p.book: setLength, p.episode: episodeLen} {
		if d, err := p.svc.Reads.ItemDuration(ctx, p.uc, pid); err != nil || d != want {
			t.Fatalf("%s runs %d ms (%v), want %d", pid, d, err, want)
		}
	}
	return p
}

func (p placesFixture) state(t *testing.T, pid string) PlayState {
	t.Helper()
	st, err := p.svc.Playback.PlayState(p.ctx, p.uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (p placesFixture) checkpoint(t *testing.T, pid string, ms int64, recorded *time.Time) {
	t.Helper()
	if _, err := p.svc.Playback.Checkpoint(p.ctx, p.uc, pid, ms, recorded); err != nil {
		t.Fatalf("checkpointing %s at %d: %v", pid, ms, err)
	}
}

// finish marks the item played and finished by hand.
func (p placesFixture) finish(t *testing.T, pid string) {
	t.Helper()
	if _, err := p.svc.Playback.SetPlayed(p.ctx, p.uc, pid, true, true, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// finishAt is finish on a device that was offline at the time.
func (p placesFixture) finishAt(t *testing.T, pid string, at time.Time) {
	t.Helper()
	if _, err := p.svc.Playback.SetPlayed(p.ctx, p.uc, pid, true, true, nil, nil, &at); err != nil {
		t.Fatal(err)
	}
}

// continued lists what the caller is part way through.
func (p placesFixture) continued(t *testing.T) map[string]bool {
	t.Helper()
	page, err := p.svc.Reads.Browse(p.ctx, p.uc, "in-progress", ItemFilter{}, 0, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, it := range page.Items {
		out[it.PID] = true
	}
	return out
}

// Listening finishes no track: the play is counted, the listen keeps its
// own word that the end was reached, and the item has no finished state.
func TestAHeardTrackIsNotFinished(t *testing.T) {
	t.Parallel()
	p := newPlacesFixture(t)
	res, err := p.svc.Playback.IngestListens(p.ctx, p.uc, []ListenSession{{
		SessionID: "whole", PID: p.song, StartedAt: time.Now().UTC().Add(-time.Minute), MsPlayed: 10_000, Finished: true,
	}})
	if err != nil || res.Accepted != 1 {
		t.Fatalf("ingest = %+v (%v)", res, err)
	}
	if st := p.state(t, p.song); !st.Played || st.PlayCount != 1 || st.Finished {
		t.Errorf("after the whole song: %+v, want one play and not finished", st)
	}
	log, err := p.svc.Reads.ListenLog(p.ctx, p.uc, "", "", 5)
	if err != nil || len(log.Sessions) != 1 || !log.Sessions[0].Finished {
		t.Errorf("log = %+v (%v), want the session with its finished flag", log.Sessions, err)
	}
}

// A track has no place in its last three seconds, or its last tenth when
// that is less: it was heard to its end, and starts over.
func TestATracksEndIsNoPlace(t *testing.T) {
	t.Parallel()
	p := newPlacesFixture(t)
	for _, c := range []struct {
		name     string
		pid      string
		at, want int64
	}{
		{"a song before its last tenth", p.song, 8999, 8999},
		{"a song in its last tenth", p.song, 9000, 0},
		{"a song past its end", p.song, 12_000, 0},
		{"a long set before its last three seconds", p.set, setLength - 3001, setLength - 3001},
		{"a long set in its last three seconds", p.set, setLength - 3000, 0},
		{"a long set at its end", p.set, setLength, 0},
	} {
		p.checkpoint(t, c.pid, c.at, nil)
		if st := p.state(t, c.pid); st.PositionMS != c.want || st.Finished {
			t.Errorf("%s: %+v, want position %d and not finished", c.name, st, c.want)
		}
		if on := p.continued(t)[c.pid]; on != (c.pid == p.set && c.want > 0) {
			t.Errorf("%s: on Continue listening = %v", c.name, on)
		}
	}
}

// Playing a finished item again puts it back in progress and keeps its
// play; what says nothing about playing it again leaves it finished.
func TestPlayingAFinishedItemAgain(t *testing.T) {
	t.Parallel()
	p := newPlacesFixture(t)
	live := func(ms int64) func(t *testing.T, pid string) {
		return func(t *testing.T, pid string) { p.checkpoint(t, pid, ms, nil) }
	}
	recorded := func(ms int64, ago time.Duration) func(t *testing.T, pid string) {
		return func(t *testing.T, pid string) {
			at := time.Now().Add(-ago)
			p.checkpoint(t, pid, ms, &at)
		}
	}
	gpodder := func(t *testing.T, _ string) {
		position := int64(120)
		if err := p.svc.Podcasts.GpodderRecordActions(p.ctx, p.uc, []GpodderAction{{
			PodcastURL: p.feed, EpisodeURL: p.media, DeviceID: "phone", Action: "play",
			ActionTS: time.Now().UTC().Add(time.Second).Format(gpodderTimeLayout), PositionSec: &position,
		}}); err != nil {
			t.Fatal(err)
		}
		if st := p.state(t, p.episode); st.PositionMS != 120_000 {
			t.Fatalf("the action left %+v, want its position taken", st)
		}
	}
	bookmark := func(t *testing.T, pid string) {
		if err := p.svc.Playback.SaveSubsonicBookmark(p.ctx, p.uc, pid, 120_000, ""); err != nil {
			t.Fatal(err)
		}
	}
	// In order: what reopens an item changes its flags now, so an item's
	// last case is the one that does.
	for _, c := range []struct {
		name     string
		pid      string
		play     func(t *testing.T, pid string)
		finished bool
	}{
		{"an episode just short of 30 seconds", p.episode, live(29_999), true},
		{"an episode in its last hundredth", p.episode, live(episodeLen * 99 / 100), true},
		{"a Subsonic bookmark", p.episode, bookmark, true},
		{"a gpodder action", p.episode, gpodder, true},
		{"an episode at 30 seconds", p.episode, live(30_000), false},
		{"a book at ten seconds", p.book, live(10_000), true},
		{"a book at its end", p.book, live(setLength), true},
		{"a Subsonic bookmark on a book", p.book, bookmark, true},
		{"a book at 30 seconds", p.book, live(30_000), false},
		{"a song in its tail", p.song, live(9900), true},
		{"a song at any place", p.song, live(500), false},
		// Taken offline and sent now. A session's last checkpoint and its
		// finished listen are sent together and land in either order.
		{"a checkpoint recorded before the flags changed", p.set, recorded(120_000, 2*time.Hour), true},
		{"a checkpoint recorded just after the flags changed", p.set, recorded(121_000, time.Hour-9*time.Second), true},
		{"a checkpoint recorded ten seconds after the flags changed", p.set, recorded(122_000, time.Hour-11*time.Second), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p.finishAt(t, c.pid, time.Now().Add(-time.Hour))
			before := p.state(t, c.pid)
			c.play(t, c.pid)
			st := p.state(t, c.pid)
			if !before.Finished || st.Finished != c.finished || !st.Played || st.PlayCount != before.PlayCount {
				t.Errorf("finished = %v, played = %v, count %d; want finished %v, played, and the count still %d",
					st.Finished, st.Played, st.PlayCount, c.finished, before.PlayCount)
			}
		})
	}
	t.Run("a live checkpoint just after the flags changed", func(t *testing.T) {
		p.finish(t, p.episode)
		p.checkpoint(t, p.episode, episodeLen*98/100, nil)
		if st := p.state(t, p.episode); !st.Finished {
			t.Errorf("state = %+v, want it finished still", st)
		}
	})
}

// An episode checkpointed on its way to its end is played at 90 percent
// and finished at 99, with one play counted, and leaves Continue
// listening. Heard again to the end, it is finished again and the play
// is still the one.
func TestAnEpisodeHeardToItsEndIsFinished(t *testing.T) {
	t.Parallel()
	p := newPlacesFixture(t)
	hear := func(t *testing.T, at func(pct int64) *time.Time) {
		t.Helper()
		for _, pct := range []int64{91, 95} {
			p.checkpoint(t, p.episode, episodeLen*pct/100, at(pct))
			if st := p.state(t, p.episode); !st.Played || st.Finished || st.PlayCount != 1 {
				t.Fatalf("at %d percent: %+v, want played once and not finished", pct, st)
			}
			if !p.continued(t)[p.episode] {
				t.Fatalf("at %d percent the episode is off Continue listening", pct)
			}
		}
		for range 2 {
			p.checkpoint(t, p.episode, episodeLen, at(100))
			if st := p.state(t, p.episode); !st.Finished || !st.Played || st.PlayCount != 1 {
				t.Fatalf("at the end: %+v, want finished with one play", st)
			}
		}
		if p.continued(t)[p.episode] {
			t.Fatal("a finished episode is still on Continue listening")
		}
	}
	// As an offline outbox sends it, each at the time it was taken.
	start := time.Now().Add(-time.Hour)
	hear(t, func(pct int64) *time.Time {
		at := start.Add(time.Duration(pct) * time.Second)
		return &at
	})
	hear(t, func(int64) *time.Time { return nil })
}

// PlayerLeft is where a speaker's session leaves an entry it moved off.
func TestWhereAPlayerLeavesAnItem(t *testing.T) {
	t.Parallel()
	p := newPlacesFixture(t)
	for _, c := range []struct {
		name     string
		left     connect.LeftEntry
		want     int64
		finished bool
	}{
		{name: "a song", left: connect.LeftEntry{PID: p.song, StoodMS: 6000, HeardMS: 6000}},
		{name: "a song that ended", left: connect.LeftEntry{PID: p.song, StoodMS: 10_000, HeardMS: 10_000, Ended: true}},
		{name: "a long set after a glance", left: connect.LeftEntry{PID: p.set, StoodMS: 5000, HeardMS: 5000, HadMS: 900_000}, want: 900_000},
		{name: "a long set after 30 seconds", left: connect.LeftEntry{PID: p.set, StoodMS: 930_000, HeardMS: 30_000, HadMS: 900_000}, want: 930_000},
		{name: "a long set that ended", left: connect.LeftEntry{PID: p.set, StoodMS: setLength, HeardMS: 60_000, Ended: true}},
		{name: "a book after a glance", left: connect.LeftEntry{PID: p.book, StoodMS: 605_000, HeardMS: 5000, HadMS: 600_000}, want: 605_000},
		{name: "an episode after a glance", left: connect.LeftEntry{PID: p.episode, StoodMS: 5000, HeardMS: 5000, HadMS: 240_000}, want: 240_000},
		{name: "an episode just short of 30 seconds", left: connect.LeftEntry{PID: p.episode, StoodMS: 29_999, HeardMS: 29_999}},
		{name: "an episode after 30 seconds", left: connect.LeftEntry{PID: p.episode, StoodMS: 30_000, HeardMS: 30_000, HadMS: 240_000}, want: 30_000},
		{name: "an episode whose last seconds were heard", left: connect.LeftEntry{PID: p.episode, StoodMS: episodeLen, HeardMS: 9000, HadMS: 591_000, Ended: true}, want: episodeLen, finished: true},
		{name: "a book that ended", left: connect.LeftEntry{PID: p.book, StoodMS: setLength, HeardMS: 9000, Ended: true}, want: setLength, finished: true},
	} {
		p.svc.Playback.PlayerLeft(p.ctx, p.uc.ID, c.left)
		if st := p.state(t, c.left.PID); st.PositionMS != c.want || st.Finished != c.finished {
			t.Errorf("%s: position %d, finished %v; want %d and %v", c.name, st.PositionMS, st.Finished, c.want, c.finished)
		}
	}
}

// PlayerPlace is where a skip onto an item starts it: its own place,
// which a short track and a finished item have none of.
func TestThePlaceAPlayerStartsAt(t *testing.T) {
	t.Parallel()
	p := newPlacesFixture(t)
	place := func(pid string) int64 { return p.svc.Playback.PlayerPlace(p.ctx, p.uc.ID, pid) }
	for _, pid := range []string{p.song, p.set, p.book, p.episode} {
		if got := place(pid); got != 0 {
			t.Errorf("an untouched %s starts at %d, want 0", pid, got)
		}
		p.checkpoint(t, pid, 8000, nil)
	}
	for pid, want := range map[string]int64{p.song: 0, p.set: 8000, p.book: 8000, p.episode: 8000} {
		if got := place(pid); got != want {
			t.Errorf("%s left at 8000 starts at %d, want %d", pid, got, want)
		}
	}
	// A buffered tick is the newest place there is.
	p.svc.Playback.PlayerProgress(p.uc.ID, p.episode, 77_000, time.Now())
	if got := place(p.episode); got != 77_000 {
		t.Errorf("an episode ticked to 77000 starts at %d", got)
	}
	for _, pid := range []string{p.book, p.episode} {
		p.checkpoint(t, pid, setLength, nil)
		if got := place(pid); got != 0 {
			t.Errorf("a finished %s starts at %d, want 0", pid, got)
		}
	}
}

// A speaker's buffered tick follows the same tail as a checkpoint: a
// long set whose session dies in its last seconds keeps no place there.
func TestAPlayersTickInATracksTailIsNoPlace(t *testing.T) {
	t.Parallel()
	p := newPlacesFixture(t)
	p.svc.Playback.PlayerProgress(p.uc.ID, p.set, setLength-1000, time.Now())
	if st := p.state(t, p.set); st.PositionMS != 0 {
		t.Fatalf("position = %d, want 0", st.PositionMS)
	}
}

// A speaker says when it took an item up, and an item finished since then
// was finished somewhere else: its place and its mark are that device's.
func TestASpeakerLeavesAnItemFinishedElsewhereAlone(t *testing.T) {
	t.Parallel()
	p := newPlacesFixture(t)
	for _, pid := range []string{p.episode, p.book} {
		took := time.Now()
		time.Sleep(2 * time.Millisecond)
		p.checkpoint(t, pid, setLength, nil)
		finished := p.state(t, pid)
		if !finished.Finished {
			t.Fatalf("%s at its end: %+v", pid, finished)
		}
		for name, write := range map[string]func(){
			"a tick":       func() { p.svc.Playback.PlayerProgress(p.uc.ID, pid, 200_000, took) },
			"a checkpoint": func() { p.svc.Playback.PlayerCheckpoint(p.ctx, p.uc.ID, pid, 200_000, took) },
			"a skip": func() {
				p.svc.Playback.PlayerLeft(p.ctx, p.uc.ID, connect.LeftEntry{PID: pid, StoodMS: 200_000, HeardMS: 60_000, TakenUp: took})
			},
			"a skip after a glance": func() {
				p.svc.Playback.PlayerLeft(p.ctx, p.uc.ID, connect.LeftEntry{PID: pid, StoodMS: 200_000, HeardMS: 1000, HadMS: 100_000, TakenUp: took})
			},
		} {
			write()
			if st := p.state(t, pid); !st.Finished || st.PositionMS != finished.PositionMS {
				t.Errorf("%s of a session older than the finish left %s at %d, finished %v; want %d and finished",
					name, pid, st.PositionMS, st.Finished, finished.PositionMS)
			}
		}
	}
	// Taken up after the finish, it is played again.
	p.finishAt(t, p.set, time.Now().Add(-time.Minute))
	p.svc.Playback.PlayerCheckpoint(p.ctx, p.uc.ID, p.set, 200_000, time.Now().Add(-30*time.Second))
	if st := p.state(t, p.set); st.Finished || st.PositionMS != 200_000 {
		t.Errorf("a set taken up after its finish = %+v, want it at 200000 and not finished", st)
	}
}

// A session that has written its place already only ever gives one back,
// and only where the place is still the one it wrote.
func TestASpeakerGivesBackOnlyItsOwnPlace(t *testing.T) {
	t.Parallel()
	p := newPlacesFixture(t)
	glance := connect.LeftEntry{PID: p.episode, StoodMS: 245_000, HeardMS: 5000, HadMS: 240_000, TakenUp: time.Now(), Kept: true}
	long := glance
	long.HeardMS = 60_000
	for _, c := range []struct {
		name     string
		left     connect.LeftEntry
		at, want int64
	}{
		{"a glance paused on", glance, 245_000, 240_000},
		{"a glance paused on, heard on elsewhere", glance, 400_000, 400_000},
		{"a pause after a while, heard on elsewhere", long, 400_000, 400_000},
		{"a song paused on", connect.LeftEntry{PID: p.song, StoodMS: 5000, HeardMS: 5000, TakenUp: time.Now(), Kept: true}, 5000, 0},
		{"a song paused on, played on elsewhere", connect.LeftEntry{PID: p.song, StoodMS: 5000, HeardMS: 5000, TakenUp: time.Now(), Kept: true}, 7000, 7000},
	} {
		p.checkpoint(t, c.left.PID, c.at, nil)
		p.svc.Playback.PlayerLeft(p.ctx, p.uc.ID, c.left)
		if st := p.state(t, c.left.PID); st.PositionMS != c.want {
			t.Errorf("%s: position %d, want %d", c.name, st.PositionMS, c.want)
		}
	}
}

// A streamed episode is measured by its feed's length, and with ads
// spliced out the file is often shorter: its last position never reaches
// the last hundredth. The listen that says it was heard to its end
// finishes it, whichever of the two lands first, and counts it once.
func TestAFinishedListenFinishesAnEpisode(t *testing.T) {
	t.Parallel()
	const fileEnd = episodeLen * 96 / 100
	for _, c := range []struct {
		name        string
		before      int64 // checkpointed on the way
		listenFirst bool
	}{
		{"its last checkpoint first", episodeLen * 91 / 100, false},
		{"its listen first", episodeLen * 91 / 100, true},
		{"its listen first, short of the played mark", episodeLen * 80 / 100, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := newPlacesFixture(t)
			p.checkpoint(t, p.episode, c.before, nil)
			listen := func() {
				t.Helper()
				from := eventTail(t, p.ctx, p.svc, p.uc)
				// Paused for a while on the way, so the time heard ends well
				// before the clock's.
				res, err := p.svc.Playback.IngestListens(p.ctx, p.uc, []ListenSession{{
					SessionID: "to-the-end", PID: p.episode, StartedAt: time.Now().Add(-time.Hour), MsPlayed: fileEnd, Finished: true,
				}})
				if err != nil || res.Accepted != 1 {
					t.Fatalf("ingest = %+v (%v)", res, err)
				}
				told := false
				for _, e := range eventsAfter(t, p.ctx, p.svc, p.uc, from) {
					told = told || e.Kind == eventPlayState
				}
				if !told {
					t.Error("the listener's other devices were not told")
				}
			}
			if c.listenFirst {
				listen()
				p.checkpoint(t, p.episode, fileEnd, nil)
			} else {
				p.checkpoint(t, p.episode, fileEnd, nil)
				listen()
			}
			if st := p.state(t, p.episode); !st.Finished || !st.Played || st.PlayCount != 1 {
				t.Errorf("state = %+v, want it finished with one play", st)
			}
			if p.continued(t)[p.episode] {
				t.Error("a finished episode is still on Continue listening")
			}
		})
	}
	// An episode marked unplayed after the listen stays that way.
	p := newPlacesFixture(t)
	p.finish(t, p.episode)
	if _, err := p.svc.Playback.SetPlayed(p.ctx, p.uc, p.episode, false, false, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := p.svc.Playback.IngestListens(p.ctx, p.uc, []ListenSession{{
		SessionID: "late", PID: p.episode, StartedAt: time.Now().Add(-24 * time.Hour), MsPlayed: episodeLen, Finished: true,
	}}); err != nil {
		t.Fatal(err)
	}
	if st := p.state(t, p.episode); st.Finished || st.Played {
		t.Errorf("a listen from before the un-mark left %+v, want it unplayed", st)
	}
}

// A listen that ended before the episode was taken up again elsewhere says
// nothing of that: a phone heard it out offline, a laptop is part way
// through it since, and then the phone is back.
func TestALateFinishedListenLeavesAReopenedEpisode(t *testing.T) {
	t.Parallel()
	p := newPlacesFixture(t)
	lastWeek := time.Now().Add(-7 * 24 * time.Hour)
	p.checkpoint(t, p.episode, episodeLen, &lastWeek)
	p.checkpoint(t, p.episode, 240_000, nil)
	if st := p.state(t, p.episode); st.Finished || !st.Played {
		t.Fatalf("taken up again: %+v, want it in progress", st)
	}
	res, err := p.svc.Playback.IngestListens(p.ctx, p.uc, []ListenSession{{
		SessionID: "on-the-plane", PID: p.episode, StartedAt: time.Now().Add(-3 * time.Hour), MsPlayed: episodeLen, Finished: true,
	}})
	if err != nil || res.Accepted != 1 {
		t.Fatalf("ingest = %+v (%v)", res, err)
	}
	if st := p.state(t, p.episode); st.Finished || st.PositionMS != 240_000 || !p.continued(t)[p.episode] {
		t.Errorf("after the late listen: %+v, want it in progress at four minutes", st)
	}
	// Heard to its end from there, it is finished again.
	if _, err := p.svc.Playback.IngestListens(p.ctx, p.uc, []ListenSession{{
		SessionID: "the-rest", PID: p.episode, StartedAt: time.Now(), MsPlayed: episodeLen - 240_000, Finished: true,
	}}); err != nil {
		t.Fatal(err)
	}
	if st := p.state(t, p.episode); !st.Finished || st.PlayCount != 1 {
		t.Errorf("after the rest of it: %+v, want it finished", st)
	}
}

// A history moved in says an episode was heard to its end with no place of
// its own: that finishes it at the play's own time, and an un-mark since
// stands.
func TestAnImportedFinishedListenFinishesAnEpisode(t *testing.T) {
	t.Parallel()
	p := newPlacesFixture(t)
	report := func(id string, ago time.Duration) {
		t.Helper()
		res, err := p.svc.Playback.IngestListens(p.ctx, p.uc, []ListenSession{{
			SessionID: id, PID: p.episode, StartedAt: time.Now().Add(-ago), MsPlayed: episodeLen, Finished: true, Source: "import",
		}})
		if err != nil || res.Accepted != 1 {
			t.Fatalf("ingest = %+v (%v)", res, err)
		}
	}
	report("last-week", 7*24*time.Hour)
	st := p.state(t, p.episode)
	if !st.Finished || !st.Played || st.PlayCount != 1 {
		t.Fatalf("after the import: %+v, want finished with one play", st)
	}
	if time.Since(st.LastPlayedAt) < 6*24*time.Hour {
		t.Errorf("last played %v, want the play's own time", st.LastPlayedAt)
	}
	if _, err := p.svc.Playback.SetPlayed(p.ctx, p.uc, p.episode, false, false, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	report("yesterday", 24*time.Hour)
	if st := p.state(t, p.episode); st.Finished || st.Played {
		t.Errorf("an import from before the un-mark left %+v, want it unplayed", st)
	}
}

// A gpodder client says the length it measured beside the position. One
// that reached it is at the end, whatever length the feed declared.
func TestAGpodderPlayAtItsOwnEndFinishes(t *testing.T) {
	t.Parallel()
	p := newPlacesFixture(t)
	total := int64(570) // of the feed's 600 seconds
	play := func(position int64, at time.Time) PlayState {
		t.Helper()
		started := int64(0)
		if err := p.svc.Podcasts.GpodderRecordActions(p.ctx, p.uc, []GpodderAction{{
			PodcastURL: p.feed, EpisodeURL: p.media, DeviceID: "phone", Action: "play",
			ActionTS: at.UTC().Format(gpodderTimeLayout), StartedSec: &started, PositionSec: &position, TotalSec: &total,
		}}); err != nil {
			t.Fatal(err)
		}
		return p.state(t, p.episode)
	}
	if st := play(560, time.Now().Add(-time.Minute)); !st.Played || st.Finished || st.PlayCount != 1 {
		t.Errorf("ten seconds short of its end: %+v, want played and not finished", st)
	}
	if st := play(570, time.Now().Add(-40*time.Second)); !st.Finished || st.PlayCount != 1 || st.PositionMS != 570_000 {
		t.Errorf("at its own end: %+v, want finished with the one play", st)
	}
}
