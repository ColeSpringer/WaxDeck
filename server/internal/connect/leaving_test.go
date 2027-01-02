package connect

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

// placeLog is what a fakeSink was told of places: every entry left, every
// position written, every listen with its length, and the places it
// answers for the entries a session moves onto.
type placeLog struct {
	leaves []LeftEntry // TakenUp and Kept apart, in claims
	claims []claim
	writes []string    // "pid@position", ticks and checkpoints
	takes  []time.Time // when each write's item was taken up
	heard  []heardListen
	places map[string]int64
}

type heardListen struct {
	pid string
	ms  int64
}

// claim is what an entry left says of the place it stood at.
type claim struct {
	takenUp time.Time
	kept    bool
}

func (s *fakeSink) wrote(pid string, positionMS int64, takenUp time.Time) {
	s.mu.Lock()
	s.writes = append(s.writes, fmt.Sprintf("%s@%d", pid, positionMS))
	s.takes = append(s.takes, takenUp)
	s.mu.Unlock()
}

func (s *fakeSink) Left(_ context.Context, _ string, e LeftEntry) {
	s.mu.Lock()
	s.claims = append(s.claims, claim{e.TakenUp, e.Kept})
	e.TakenUp, e.Kept = time.Time{}, false
	s.leaves = append(s.leaves, e)
	s.mu.Unlock()
}

// Place answers the place the test gave the entry.
func (s *fakeSink) Place(_ context.Context, _, pid string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.places[pid]
}

// speaker is a session on a device whose clock the test turns.
type speaker struct {
	t      *testing.T
	svc    *Service
	sink   *fakeSink
	driver *fakeDriver
	link   *ClientLink
	id     string
	clock  *turnedClock

	reported int
}

type turnedClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *turnedClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

const (
	testMinute  = int64(60_000)
	testEpisode = 60 * testMinute
	testSet     = 120 * testMinute
	testBook    = 600 * testMinute
)

// newSpeaker starts pids on the kitchen speaker at positionMS, the
// listener's own places being places. Entries: tr-one (a minute), tr-two
// (ninety seconds), ep-one and ep-two (an hour each), tr-set (two hours)
// and bk-long (ten hours).
func newSpeaker(t *testing.T, places map[string]int64, positionMS int64, pids ...string) *speaker {
	t.Helper()
	return newSpeakerWith(t, func(*Config) {}, places, positionMS, pids...)
}

func newSpeakerWith(t *testing.T, opt func(*Config), places map[string]int64, positionMS int64, pids ...string) *speaker {
	t.Helper()
	clock := &turnedClock{at: time.Now()}
	svc, sink, driver := newTestService(t, func(cfg *Config) {
		defer opt(cfg)
		cfg.Now = clock.now
		entries := cfg.Resolver.(*fakeResolver).entries
		for pid, ms := range map[string]int64{"ep-one": testEpisode, "ep-two": testEpisode, "tr-set": testSet, "bk-long": testBook} {
			entries[pid] = QueueEntry{PID: pid, Title: pid, DurationMS: ms}
		}
	})
	sink.places = places
	snap, err := svc.CreateSession(context.Background(), "us-alice", "Alice", SessionRequest{
		EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: pids, PositionMS: positionMS, Play: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &speaker{t: t, svc: svc, sink: sink, driver: driver, id: snap.ID, clock: clock,
		link: NewClientLink("us-alice", "Alice", "se-controller", "Phone", func(any) bool { return true })}
}

// after turns the clock.
func (sp *speaker) after(d time.Duration) *speaker {
	sp.clock.mu.Lock()
	sp.clock.at = sp.clock.at.Add(d)
	sp.clock.mu.Unlock()
	return sp
}

// reports has the device report, and waits for the session to take it.
func (sp *speaker) reports(ev DriverEvent) *speaker {
	sp.t.Helper()
	ev.At = sp.clock.now()
	// A volume of its own marks the report as the one taken.
	sp.reported++
	volume := float64(sp.reported) / 1000
	ev.Volume = &volume
	sp.driver.events <- ev
	waitFor(sp.t, func() bool {
		s, err := sp.svc.Session("us-alice", sp.id)
		return err == nil && s.Volume != nil && *s.Volume == volume
	})
	return sp
}

// plays reports the device playing on to positionMS of entry index.
func (sp *speaker) plays(index int, positionMS int64) *speaker {
	sp.t.Helper()
	return sp.reports(DriverEvent{Playing: true, Index: index, PositionMS: positionMS})
}

// ownPlays is plays by a device that names the load's own item.
func (sp *speaker) ownPlays(index int, positionMS int64) *speaker {
	sp.t.Helper()
	return sp.reports(DriverEvent{Playing: true, Own: true, Index: index, PositionMS: positionMS})
}

func (sp *speaker) does(verb string, args CommandArgs) *speaker {
	sp.t.Helper()
	if _, err := sp.svc.HandleCommand(context.Background(), sp.link, sp.id, verb, args); err != nil {
		sp.t.Fatalf("%s: %v", verb, err)
	}
	return sp
}

// left waits for n entries left and answers them.
func (sp *speaker) left(n int) []LeftEntry {
	sp.t.Helper()
	var got []LeftEntry
	waitFor(sp.t, func() bool {
		sp.sink.mu.Lock()
		defer sp.sink.mu.Unlock()
		got = slices.Clone(sp.sink.leaves)
		return len(got) >= n
	})
	if len(got) != n {
		sp.t.Fatalf("left %+v, want %d entries", got, n)
	}
	return got
}

func (sp *speaker) writes() []string {
	sp.sink.mu.Lock()
	defer sp.sink.mu.Unlock()
	return slices.Clone(sp.sink.writes)
}

func (sp *speaker) heard() []heardListen {
	sp.sink.mu.Lock()
	defer sp.sink.mu.Unlock()
	return slices.Clone(sp.sink.heard)
}

// Next and Previous say what they left: where it stood, how much of it
// was heard, and the place it had before the session touched it.
func TestASkipLeavesTheEntryItWasOn(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, map[string]int64{"ep-one": 20 * testMinute}, 0, "ep-one", "tr-one", "tr-set")
	sp.plays(0, 0).after(3*time.Second).plays(0, 3000).after(2 * time.Second)
	sp.does("next", CommandArgs{})
	if got, want := sp.left(1)[0], (LeftEntry{PID: "ep-one", StoodMS: 5000, HeardMS: 5000, HadMS: 20 * testMinute}); got != want {
		t.Errorf("next left %+v, want %+v", got, want)
	}
	sp.plays(1, 0).after(10 * time.Second)
	sp.does("previous", CommandArgs{})
	if got, want := sp.left(2)[1], (LeftEntry{PID: "tr-one", StoodMS: 10_000, HeardMS: 10_000}); got != want {
		t.Errorf("previous left %+v, want %+v", got, want)
	}
	// Previous on the first entry starts it over, which leaves nothing.
	sp.plays(0, 20*testMinute).does("previous", CommandArgs{})
	if s, err := sp.svc.Session("us-alice", sp.id); err != nil || s.Index != 0 || s.PositionMS != 0 {
		t.Errorf("previous on the first entry = %+v (%v), want its start", s, err)
	}
	sp.left(2)
}

// The place an entry had is the one the session was started at, where
// it was started at one.
func TestTheStartingPositionIsThePlaceItHad(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, map[string]int64{"ep-one": 20 * testMinute}, 30*testMinute, "ep-one", "tr-one")
	sp.plays(0, 30*testMinute).after(5 * time.Second)
	sp.does("next", CommandArgs{})
	if got := sp.left(1)[0]; got.HadMS != 30*testMinute || got.StoodMS != 30*testMinute+5000 {
		t.Errorf("left %+v, want it to have been at half an hour", got)
	}
}

// A skip starts the entry it lands on at the listener's own place, and
// writes nothing for it on the way.
func TestASkipStartsAtTheEntrysOwnPlace(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, map[string]int64{"ep-one": 25 * testMinute}, 0, "tr-one", "ep-one", "tr-two")
	sp.plays(0, 0).after(4 * time.Second)
	sp.does("next", CommandArgs{})
	if load := sp.driver.lastLoad(t); load.index != 1 || load.positionMS != 25*testMinute || !load.play {
		t.Errorf("the skip loaded %+v, want the episode at 25 minutes", load)
	}
	if s, err := sp.svc.Session("us-alice", sp.id); err != nil || s.Index != 1 || s.PositionMS != 25*testMinute {
		t.Errorf("session = %+v (%v), want the episode at its place", s, err)
	}
	if w := sp.writes(); slices.ContainsFunc(w, func(s string) bool { return s[:6] == "ep-one" }) {
		t.Errorf("positions written = %v, want none for the episode", w)
	}
	// Left again at once, it still has the place it had.
	sp.after(time.Second).does("next", CommandArgs{})
	if got := sp.left(2)[1]; got.PID != "ep-one" || got.HadMS != 25*testMinute || got.HeardMS >= 2000 {
		t.Errorf("left %+v, want the episode with its 25 minutes", got)
	}
}

// A device that moves on by itself leaves the entry too: ended where it
// had played to its end, left where a button on the device skipped it.
func TestADeviceMovingOnLeavesTheEntry(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, map[string]int64{"ep-one": 25 * testMinute, "ep-two": 7 * testMinute}, testEpisode-8000, "ep-one", "ep-two", "tr-one")
	sp.plays(0, testEpisode-8000).after(5*time.Second).plays(0, testEpisode-3000).after(3 * time.Second)
	sp.plays(1, 0)
	if got, want := sp.left(1)[0], (LeftEntry{PID: "ep-one", StoodMS: testEpisode, HeardMS: 8000, HadMS: testEpisode - 8000, Ended: true}); got != want {
		t.Errorf("the device moving on left %+v, want %+v", got, want)
	}
	if w := sp.writes(); slices.ContainsFunc(w, func(s string) bool { return s == "ep-two@0" }) {
		t.Errorf("positions written = %v, want no start over the episode's place", w)
	}
	sp.after(5*time.Second).plays(1, 7*testMinute+5000).after(time.Second).plays(2, 0)
	if got, want := sp.left(2)[1], (LeftEntry{PID: "ep-two", StoodMS: 7*testMinute + 6000, HeardMS: 6000, HadMS: 7 * testMinute}); got != want {
		t.Errorf("a skip at the device left %+v, want %+v", got, want)
	}
}

// A queue that ran out ended its last entry, whatever position the
// device reports having nothing to play.
func TestAQueueThatRanOutEndsItsLastEntry(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, nil, testEpisode-40_000, "ep-one")
	sp.plays(0, testEpisode-40_000)
	for range 8 {
		sp.after(5 * time.Second)
		if s, _ := sp.svc.Session("us-alice", sp.id); s.PositionMS < testEpisode {
			sp.plays(0, s.PositionMS)
		}
	}
	sp.reports(DriverEvent{Index: 0, PositionMS: 0, Finished: true})
	got := sp.left(1)[0]
	if got.PID != "ep-one" || !got.Ended || got.StoodMS != testEpisode || got.HeardMS != 40_000 {
		t.Errorf("left %+v, want the episode ended with its last 40 seconds heard", got)
	}
	s, err := sp.svc.Session("us-alice", sp.id)
	if err != nil || s.Playing || s.PositionMS != testEpisode {
		t.Errorf("session = %+v (%v), want it stopped at the episode's end", s, err)
	}
	if w := sp.writes(); slices.Contains(w, "ep-one@0") {
		t.Errorf("positions written = %v, want no zero", w)
	}
	// Skipping on the stopped session does not take the end back.
	sp.does("set-queue", CommandArgs{ItemPids: []string{"tr-one"}})
	if again := sp.left(2)[1]; !again.Ended || again.StoodMS != testEpisode {
		t.Errorf("a new queue after the end left %+v, want it still ended", again)
	}
}

// A renderer stopped at the device reports a finished load as well. Far
// from the end, that is a stop, which keeps the place it stopped at.
func TestAStopAtTheDeviceKeepsThePlace(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, nil, 0, "bk-long")
	sp.plays(0, 0).after(50*time.Second).plays(0, 50_000).after(time.Second)
	sp.reports(DriverEvent{Index: 0, PositionMS: 0, Finished: true})
	waitFor(t, func() bool { return slices.Contains(sp.writes(), "bk-long@51000") })
	sp.left(0)
	if h := sp.heard(); len(h) != 1 || h[0] != (heardListen{"bk-long", 51_000}) {
		t.Errorf("listens = %+v, want the 51 seconds", h)
	}
}

// Repeating a queue ends its last entry before the first starts over, so
// neither play is counted on the other.
func TestARepeatedQueueEndsItsLastEntry(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, nil, 0, "tr-one", "tr-two")
	sp.does("set-repeat", CommandArgs{Repeat: "all"})
	sp.plays(0, 50_000).after(5*time.Second).plays(1, 85_000).after(5 * time.Second)
	sp.reports(DriverEvent{Index: 1, PositionMS: 0, Finished: true})
	got := sp.left(2)
	if got[1].PID != "tr-two" || !got[1].Ended {
		t.Fatalf("left %+v, want the last track ended", got)
	}
	waitFor(t, func() bool {
		s, err := sp.svc.Session("us-alice", sp.id)
		return err == nil && s.Playing && s.Index == 0
	})
	sp.plays(0, 0).after(4*time.Second).does("next", CommandArgs{})
	sp.left(3)
	want := []heardListen{{"tr-one", 5000}, {"tr-two", 5000}, {"tr-one", 4000}}
	if h := sp.heard(); !slices.Equal(h, want) {
		t.Errorf("listens = %+v, want %+v", h, want)
	}
}

// A replaced queue leaves the entry it was on, unless the new one goes on
// with it: adding to a queue sends the whole of it.
func TestAReplacedQueueLeavesItsEntry(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, map[string]int64{"ep-one": testMinute}, 0, "ep-one", "tr-one")
	sp.plays(0, 0).after(20*time.Second).plays(0, 20_000)
	index, at := 1, int64(20_000)
	sp.does("set-queue", CommandArgs{ItemPids: []string{"tr-two", "ep-one", "tr-one"}, Index: &index, PositionMS: &at})
	sp.left(0)
	if h := sp.heard(); len(h) != 0 {
		t.Errorf("listens after adding to the queue = %+v, want the one still going", h)
	}
	sp.plays(1, 20_000).after(15*time.Second).plays(1, 35_000)
	sp.does("set-queue", CommandArgs{ItemPids: []string{"tr-two"}})
	if got, want := sp.left(1)[0], (LeftEntry{PID: "ep-one", StoodMS: 35_000, HeardMS: 35_000, HadMS: testMinute}); got != want {
		t.Errorf("a new queue left %+v, want %+v", got, want)
	}
	if h := sp.heard(); len(h) != 1 || h[0] != (heardListen{"ep-one", 35_000}) {
		t.Errorf("listens = %+v, want one of 35 seconds", h)
	}
}

// What the device reports while a queue loads is about the old one.
func TestReportsWhileAQueueLoadsAreNotRead(t *testing.T) {
	t.Parallel()
	on := true
	for _, c := range []struct {
		verb string
		args CommandArgs
		left []string
	}{
		{"set-queue", CommandArgs{ItemPids: []string{"tr-three", "tr-two"}}, []string{"tr-one"}},
		{"set-shuffle", CommandArgs{Shuffle: &on}, nil},
	} {
		t.Run(c.verb, func(t *testing.T) {
			t.Parallel()
			svc, sink, _ := newTestService(t)
			gate := newLoadGate()
			close(gate.proceed)
			epID := deviceOnline(t, svc, "cast-gated", gate)
			snap, err := svc.CreateSession(context.Background(), "us-alice", "Alice", SessionRequest{EndpointID: epID, PIDs: []string{"tr-one", "tr-two"}, Play: true})
			if err != nil {
				t.Fatal(err)
			}
			<-gate.reached
			gate.proceed = make(chan struct{})
			link := NewClientLink("us-alice", "Alice", "se-controller", "Phone", func(any) bool { return true })
			done := make(chan error, 1)
			go func() {
				_, err := svc.HandleCommand(context.Background(), link, snap.ID, c.verb, c.args)
				done <- err
			}()
			gate.waitReached(t)
			volume := 0.25
			gate.events <- DriverEvent{At: time.Now(), Playing: true, Index: 1, PositionMS: 44_000, Volume: &volume}
			waitFor(t, func() bool {
				s, err := svc.Session("us-alice", snap.ID)
				return err == nil && s.Volume != nil && *s.Volume == volume
			})
			close(gate.proceed)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			s, err := svc.Session("us-alice", snap.ID)
			if err != nil || s.Index != 0 || s.PositionMS >= 44_000 {
				t.Errorf("session = %+v (%v), want the new queue's first entry", s, err)
			}
			sink.mu.Lock()
			defer sink.mu.Unlock()
			var left []string
			for _, e := range sink.leaves {
				left = append(left, e.PID)
			}
			if !slices.Equal(left, c.left) || len(sink.writes) != 0 {
				t.Errorf("left %v and wrote %v, want %v left and nothing written", left, sink.writes, c.left)
			}
		})
	}
}

// A pause, a stop, the session's end and a transfer keep the place where
// it is: nothing is left.
func TestStoppingKeepsThePlaceWithoutLeaving(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"pause", "stop", "end", "transfer"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			sp := newSpeaker(t, nil, 0, "tr-one", "tr-two")
			sp.plays(0, 5000).after(2 * time.Second)
			switch how {
			case "end":
				if err := sp.svc.End(context.Background(), "us-alice", sp.id); err != nil {
					t.Fatal(err)
				}
			case "transfer":
				other := deviceOnline(t, sp.svc, "cast-dev-2", newFakeDriver())
				if _, err := sp.svc.Transfer(context.Background(), "us-alice", sp.id, other); err != nil {
					t.Fatal(err)
				}
			default:
				sp.does(how, CommandArgs{})
			}
			waitFor(t, func() bool { return slices.Contains(sp.writes(), "tr-one@7000") })
			sp.left(0)
		})
	}
}

// Handing the entry to a client ends the speaker's part of the listen:
// the client reports its own.
func TestATransferToAClientKeepsWhatWasHeard(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, nil, 0, "tr-one", "tr-two")
	sp.plays(0, 0).after(20*time.Second).plays(0, 20_000)
	phone := clientLinkAnsweringLoads(sp.svc, "us-alice", false)
	sp.svc.HandleRegister(phone, "Phone", true, true)
	if _, err := sp.svc.Transfer(context.Background(), "us-alice", sp.id, clientEndpointID(phone.SessionID)); err != nil {
		t.Fatal(err)
	}
	if h := sp.heard(); len(h) != 1 || h[0] != (heardListen{"tr-one", 20_000}) {
		t.Errorf("listens = %+v, want the speaker's 20 seconds", h)
	}
}

// What a listen counts is bounded by the time that passed: a skip-ahead
// button plays nothing, a slow report catches up, and a rate counts.
func TestAListenNeverOutrunsTheClock(t *testing.T) {
	t.Parallel()
	at := time.Now()
	type step struct {
		after time.Duration
		posMS int64
	}
	steady := func(n int, every time.Duration, moveMS int64) (out []step) {
		for i := range n {
			out = append(out, step{every, int64(i+1) * moveMS})
		}
		return out
	}
	for _, c := range []struct {
		name  string
		rate  float64
		steps []step
		want  int64
	}{
		{"a cast device polled every five seconds", 1, steady(12, 5*time.Second, 5000), 60_000},
		{"whole seconds, reported unevenly", 1, []step{{900 * time.Millisecond, 1000}, {1100 * time.Millisecond, 2000}, {950 * time.Millisecond, 3000}, {1050 * time.Millisecond, 4000}}, 4000},
		{"a renderer whose clock moves every five seconds", 1, func() (out []step) {
			for i := range 30 {
				out = append(out, step{time.Second, int64((i+1)/5) * 5000})
			}
			return out
		}(), 30_000},
		{"half again as fast", 1.5, steady(10, 2*time.Second, 3000), 30_000},
		// Six skips of 25 seconds, one a second.
		{"a skip-ahead button", 1, steady(6, time.Second, 25_000), 8000},
		{"a seek back and on again", 1, []step{{10 * time.Second, 10_000}, {time.Second, 1000}, {10 * time.Second, 11_000}}, 20_000},
	} {
		t.Run(c.name, func(t *testing.T) {
			now := at
			lt := newListenTrack("tr-one", 0, now)
			for _, s := range c.steps {
				now = now.Add(s.after)
				lt.advance(s.posMS, now, c.rate, true)
			}
			if lt.playedMS != c.want {
				t.Errorf("heard %d ms, want %d", lt.playedMS, c.want)
			}
		})
	}
}

// A seek or a pause sent through the server moves the listen without
// playing what lies between.
func TestASeekIsNotHeard(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, nil, 0, "ep-one", "tr-one")
	sp.plays(0, 0)
	for i := range 5 {
		sp.after(2 * time.Second)
		target := int64(i+1) * 25_000
		sp.does("seek", CommandArgs{PositionMS: &target})
	}
	sp.after(time.Second).does("pause", CommandArgs{}).after(time.Hour)
	sp.does("play", CommandArgs{}).plays(0, 126_000).after(3 * time.Second)
	sp.does("next", CommandArgs{})
	sp.left(1)
	if h := sp.heard(); len(h) != 1 || h[0] != (heardListen{"ep-one", 14_000}) {
		t.Errorf("listens = %+v, want the 14 seconds that played", h)
	}
}

// trimmedTwo has the device sent tr-two's file whole, which starts thirty
// seconds before the track does and ends after it.
func trimmedTwo(cfg *Config) {
	cfg.Resolver.(*fakeResolver).trims = map[string]int64{"tr-two": 30_000}
}

// A device sent a trimmed track's whole file starts it where the track
// starts, and is read on the track's own clock, which stands at the track's
// end while the device plays the rest of the file.
func TestATrimmedTrackSentWholePlaysFromItsStart(t *testing.T) {
	t.Parallel()
	sp := newSpeakerWith(t, trimmedTwo, nil, 0, "tr-two", "tr-one")
	if got := sp.driver.lastLoad(t); got.index != 0 || got.positionMS != 30_000 {
		t.Fatalf("loaded at %d ms of item %d, want the track's start, 30000 of the first", got.positionMS, got.index)
	}
	sp.plays(0, 30_000).after(40*time.Second).plays(0, 70_000)
	if s := sp.session(); s.PositionMS != 40_000 {
		t.Errorf("forty seconds in the session stands at %d", s.PositionMS)
	}
	sp.does("seek", CommandArgs{PositionMS: new(int64(80_000))})
	if got := sp.seeks(); !slices.Equal(got, []int64{110_000}) {
		t.Errorf("the device was sent to %v, want 110000 of its file", got)
	}
	// Past the track's end, in what was cut off.
	sp.after(10*time.Second).plays(0, 120_000).after(20*time.Second).plays(0, 140_000)
	if s := sp.session(); s.Index != 0 || s.PositionMS != 90_000 {
		t.Errorf("past its end the session stands at %d of entry %d, want the end, 90000", s.PositionMS, s.Index)
	}
	sp.does("pause", CommandArgs{}).reports(DriverEvent{Index: 0, PositionMS: 141_000})
	if s := sp.session(); s.PositionMS != 90_000 {
		t.Errorf("paused there it stands at %d, want the end", s.PositionMS)
	}
	sp.does("play", CommandArgs{}).plays(0, 141_000).after(time.Second).plays(1, 0)
	if left := sp.left(1); left[0].PID != "tr-two" || !left[0].Ended || left[0].StoodMS != 90_000 {
		t.Errorf("left %+v, want the trimmed track at its end", left[0])
	}
	if h := sp.heard(); len(h) != 1 || h[0].ms != 50_000 {
		t.Errorf("heard %+v, want the fifty seconds of the track", h)
	}
}

// One that only its end is cut off starts where its file does, and its clock
// stands at its end all the same.
func TestATrimmedEndHoldsTheClockWithNoStart(t *testing.T) {
	t.Parallel()
	sp := newSpeakerWith(t, func(cfg *Config) {
		cfg.Resolver.(*fakeResolver).trims = map[string]int64{"tr-two": 0}
	}, nil, 0, "tr-two", "tr-one")
	sp.plays(0, 0).after(90*time.Second).plays(0, 90_000).after(30*time.Second).plays(0, 120_000)
	if s := sp.session(); s.Index != 0 || s.PositionMS != 90_000 {
		t.Errorf("in the cut-off part the session stands at %d of entry %d, want the end, 90000", s.PositionMS, s.Index)
	}
	sp.plays(1, 0)
	if h := sp.heard(); len(h) != 1 || h[0].ms != 90_000 {
		t.Errorf("heard %+v, want the track's ninety seconds", h)
	}
}

// A device that moves on to a trimmed track by itself starts its file from
// the top, and is sent to where the track starts.
func TestADeviceMovingOnToATrimmedTrackIsSentToItsStart(t *testing.T) {
	t.Parallel()
	sp := newSpeakerWith(t, trimmedTwo, nil, 0, "tr-one", "tr-two")
	sp.plays(0, 0).after(60*time.Second).plays(1, 0)
	waitFor(t, func() bool { return slices.Equal(sp.seeks(), []int64{30_000}) })
	if s := sp.session(); s.Index != 1 || s.PositionMS != 0 {
		t.Errorf("the session stands at %d of entry %d, want the track's start", s.PositionMS, s.Index)
	}
	sp.after(5*time.Second).plays(1, 35_000)
	if s := sp.session(); s.PositionMS != 5_000 {
		t.Errorf("five seconds on it stands at %d", s.PositionMS)
	}

	// One that will not seek plays what comes before, at no place of the track.
	deaf := newSpeakerWith(t, trimmedTwo, nil, 0, "tr-one", "tr-two")
	deaf.driver.failSeek = true
	deaf.plays(0, 0).after(60*time.Second).plays(1, 0).after(5*time.Second).plays(1, 5_000)
	if s := deaf.session(); s.Index != 1 || s.PositionMS != 0 {
		t.Errorf("before the track's start the session stands at %d of entry %d", s.PositionMS, s.Index)
	}
}

// The last of a queue runs out where its file does, which ends it.
func TestATrimmedTrackSentWholeEndsWithItsFile(t *testing.T) {
	t.Parallel()
	sp := newSpeakerWith(t, trimmedTwo, nil, 0, "tr-two")
	sp.plays(0, 30_000).after(90*time.Second).plays(0, 120_000).after(30 * time.Second)
	sp.reports(DriverEvent{Index: 0, PositionMS: 150_000, Finished: true})
	if left := sp.left(1); !left[0].Ended || left[0].StoodMS != 90_000 {
		t.Errorf("left %+v, want the track ended", left[0])
	}
	if s := sp.session(); s.Playing || s.PositionMS != 90_000 {
		t.Errorf("session = playing %v at %d, want it stopped at the track's end", s.Playing, s.PositionMS)
	}
}
