package connect

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func (sp *speaker) session() Session {
	sp.t.Helper()
	s, err := sp.svc.Session("us-alice", sp.id)
	if err != nil {
		sp.t.Fatal(err)
	}
	return s
}

func (sp *speaker) end() {
	sp.t.Helper()
	if err := sp.svc.End(context.Background(), "us-alice", sp.id); err != nil {
		sp.t.Fatal(err)
	}
	waitDrained(sp.t, sp.svc.cfg.Group)
}

func (sp *speaker) seeks() []int64 {
	sp.driver.mu.Lock()
	defer sp.driver.mu.Unlock()
	return slices.Clone(sp.driver.seeks)
}

func (sp *speaker) loads() int {
	sp.driver.mu.Lock()
	defer sp.driver.mu.Unlock()
	return len(sp.driver.loads)
}

// stops has the device report what it does once stopped: no playback, and
// zero for a position, polled again and again.
func (sp *speaker) stops(first DriverEvent) *speaker {
	sp.t.Helper()
	first.Idle = true
	sp.reports(first)
	waitFor(sp.t, func() bool { return !sp.session().Playing })
	for range 2 {
		sp.after(time.Second).reports(DriverEvent{Idle: true})
	}
	return sp
}

// A device that stopped has no position. A renderer says it finished once
// and then answers zero on every poll; a Chromecast stopped by voice or
// taken by another app goes idle at zero without ever finishing. Either
// way the session stands where it stood, and what comes after it works
// from there.
func TestAStoppedDeviceLeavesTheSessionWhereItStood(t *testing.T) {
	t.Parallel()
	const at = 20*testMinute + 51_000
	for _, stop := range []struct {
		name string
		ev   DriverEvent
	}{
		{"a renderer stopped at the device", DriverEvent{Finished: true}},
		{"a Chromecast stopped by voice", DriverEvent{}},
	} {
		for _, then := range []string{"end", "next", "set-queue", "transfer"} {
			t.Run(stop.name+", then "+then, func(t *testing.T) {
				t.Parallel()
				sp := newSpeaker(t, nil, 20*testMinute, "bk-long", "tr-one")
				sp.plays(0, 20*testMinute).after(50*time.Second).plays(0, at-1000).after(time.Second)
				sp.stops(stop.ev)
				if s := sp.session(); s.Playing || s.PositionMS != at {
					t.Fatalf("session = playing %v at %d, want it stopped at %d", s.Playing, s.PositionMS, at)
				}
				switch then {
				case "end":
					sp.end()
				case "transfer":
					other := deviceOnline(t, sp.svc, "cast-dev-2", newFakeDriver())
					if _, err := sp.svc.Transfer(context.Background(), "us-alice", sp.id, other); err != nil {
						t.Fatal(err)
					}
				case "set-queue":
					sp.does(then, CommandArgs{ItemPids: []string{"tr-two"}})
				default:
					sp.does(then, CommandArgs{})
				}
				if then == "next" || then == "set-queue" {
					if got := sp.left(1)[0]; got.PID != "bk-long" || got.StoodMS != at || got.Ended {
						t.Errorf("left %+v, want the book at %d", got, at)
					}
				}
				w := sp.writes()
				if n := slices.Index(w, "bk-long@1251000"); n < 0 || n != len(w)-1 {
					t.Errorf("positions written = %v, want the place once and last", w)
				}
				if h := sp.heard(); then != "transfer" && (len(h) != 1 || h[0] != (heardListen{"bk-long", 51_000})) {
					t.Errorf("listens = %+v, want one of 51 seconds", h)
				}
			})
		}
	}
}

// Play on a stopped device loads it again, where the session stands: the
// device would refuse, or start the item over.
func TestPlayOnAStoppedDeviceCarriesOnFromThePlace(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, nil, 0, "bk-long", "tr-one")
	sp.plays(0, 0).after(40*time.Second).plays(0, 40_000)
	sp.stops(DriverEvent{})
	sp.does("play", CommandArgs{})
	if load := sp.driver.lastLoad(t); sp.loads() != 2 || load.index != 0 || load.positionMS != 40_000 || !load.play {
		t.Errorf("play loaded %+v (load %d), want the book again at 40 seconds", load, sp.loads())
	}
	if s := sp.session(); !s.Playing || s.PositionMS != 40_000 {
		t.Errorf("session = playing %v at %d, want it playing at 40000", s.Playing, s.PositionMS)
	}
	// Playing again, the device is driven as before.
	sp.plays(0, 40_000).does("pause", CommandArgs{}).does("play", CommandArgs{})
	if sp.loads() != 2 {
		t.Errorf("play after a pause loaded the device again")
	}

	// A seek on a stopped device is where play then starts.
	sp.stops(DriverEvent{})
	target := int64(90_000)
	sp.does("seek", CommandArgs{PositionMS: &target})
	if s := sp.session(); s.PositionMS != target || len(sp.seeks()) != 0 || sp.loads() != 2 {
		t.Errorf("a seek while stopped: at %d, device seeks %v, %d loads; want 90000 and the device left alone", s.PositionMS, sp.seeks(), sp.loads())
	}
	sp.after(time.Second).reports(DriverEvent{Idle: true}).does("play", CommandArgs{})
	if load := sp.driver.lastLoad(t); load.positionMS != target {
		t.Errorf("play after the seek loaded %+v, want 90 seconds", load)
	}

	// A queue that ran out starts its last entry over.
	sp.does("next", CommandArgs{}).plays(1, 0).after(59*time.Second).plays(1, 59_000).after(time.Second)
	sp.stops(DriverEvent{Index: 1, Finished: true})
	sp.does("play", CommandArgs{})
	if load := sp.driver.lastLoad(t); load.index != 1 || load.positionMS != 0 {
		t.Errorf("play after the end loaded %+v, want the last track from its start", load)
	}
}

// countedDriver is a fakeDriver that numbers its loads and seeks, as every
// real driver does.
type countedDriver struct{ *fakeDriver }

func (d countedDriver) CurrentLoad() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return uint64(len(d.loads) + len(d.seeks))
}

// A Chromecast answers that it holds nothing as it is connected to, and the
// session can hear that after the queue has loaded. It is no word of the
// queue, which plays on and takes a seek; the volume with it is the device's
// own, and is kept.
func TestWhatADeviceSaidBeforeTheLoadIsNotOfTheQueue(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"create", "transfer"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			sp := newSpeaker(t, nil, 0, "bk-one", "tr-one")
			sp.plays(0, 0)
			d := countedDriver{newFakeDriver()}
			den := deviceOnline(t, sp.svc, "cast-dev-2", d)
			var on Session
			var err error
			if how == "create" {
				on, err = sp.svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: den, PIDs: []string{"bk-one", "tr-one"}, Play: true})
			} else {
				on, err = sp.svc.Transfer(ctx, "us-alice", sp.id, den)
			}
			if err != nil {
				t.Fatal(err)
			}
			sp.id, sp.driver = on.ID, d.fakeDriver

			sp.reports(DriverEvent{Idle: true, Unplaced: true})
			if !sp.session().Playing {
				t.Error("the queue reads as stopped by what the device said before it")
			}
			// Seven seconds into the book is its second part, another file.
			target := int64(7000)
			sp.does("seek", CommandArgs{PositionMS: &target})
			if load := d.lastLoad(t); sp.loads() != 2 || load.index != 1 || load.positionMS != 3000 {
				t.Errorf("the seek left the device on %+v (load %d), want the second part at 3 seconds", load, sp.loads())
			}
		})
	}
}

// slowPlaces is a sink that takes a while to read a place, which a session
// waits for as it starts.
type slowPlaces struct{ ProgressSink }

func (s slowPlaces) Place(ctx context.Context, ownerID, pid string) int64 {
	time.Sleep(50 * time.Millisecond)
	return s.ProgressSink.Place(ctx, ownerID, pid)
}

// A Chromecast and the server's own output say their level as they are
// connected to, and maybe never again. A session that missed it has the
// remote draw full volume over a quiet speaker.
func TestACreatedSessionKnowsTheLevelItsDeviceSaidFirst(t *testing.T) {
	t.Parallel()
	svc, _, _ := newTestService(t, func(cfg *Config) { cfg.Sink = slowPlaces{cfg.Sink} })
	d := countedDriver{newFakeDriver()}
	level := 0.3
	d.events <- DriverEvent{At: time.Now(), Idle: true, Unplaced: true, Volume: &level}
	snap, err := svc.CreateSession(context.Background(), "us-alice", "Alice", SessionRequest{
		EndpointID: deviceOnline(t, svc, "cast-dev-2", d), PIDs: []string{"tr-one"}, Play: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		s, err := svc.Session("us-alice", snap.ID)
		return err == nil && s.Volume != nil && *s.Volume == level
	})
}

// A queue moves with where it is and how it repeats. The level stays with
// the device that was at it, and so does a speed the next one cannot play
// at: positions are extrapolated with it.
func TestATransferLeavesWhatWasTheDevices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _ := newTestService(t)
	phone := func(session string) (*ClientLink, *wireEndpointCommand) {
		loaded := &wireEndpointCommand{}
		link := NewClientLink("us-alice", "Alice", session, session, func(v any) bool {
			if cmd, ok := v.(wireEndpointCommand); ok {
				if cmd.Verb == "load" {
					*loaded = cmd
				}
				svc.HandleCommandResult(cmd.ID, true, "", "")
			}
			return true
		})
		svc.HandleRegister(link, session, true, true)
		return link, loaded
	}
	first, _ := phone("se-first")
	second, loaded := phone("se-second")
	snap, _ := svc.HandleSessionReport(ctx, first, SessionReport{
		Playing: true, PositionMS: 4000, Rate: new(1.5), Volume: new(0.8), Repeat: "all", ItemPids: []string{"bk-one"},
	})
	if snap == nil || snap.Rate != 1.5 || snap.Volume == nil {
		t.Fatalf("the phone's session = %+v", snap)
	}

	moved, err := svc.Transfer(ctx, "us-alice", snap.ID, clientEndpointID(second.SessionID))
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Rate == nil || *loaded.Rate != 1.5 || moved.Rate != 1.5 || moved.Volume != nil || moved.Repeat != "all" {
		t.Errorf("on another phone the session = %+v, loaded at %v; want the speed and the repeat and no level", moved, loaded.Rate)
	}
	moved, err = svc.Transfer(ctx, "us-alice", snap.ID, deviceEndpointID(t, svc, "us-alice"))
	if err != nil {
		t.Fatal(err)
	}
	if moved.Rate != 1 || moved.Volume != nil || moved.Repeat != "all" || moved.PositionMS < 4000 {
		t.Errorf("on a speaker the session = %+v, want normal speed, the repeat and no level", moved)
	}
}

// timelineResolver renders every queue as one stream of its entries.
type timelineResolver struct{ *fakeResolver }

func (timelineResolver) Timeline(_ context.Context, _ string, entries []QueueEntry, _ int, _ int64, base string) (*TimelineMedia, error) {
	tm := &TimelineMedia{Item: MediaItem{URL: base + "/timeline"}, EnvelopeRate: 1000}
	for _, e := range entries {
		tm.Boundaries = append(tm.Boundaries, TimelineBoundary{PID: e.PID, OffsetSamples: tm.DurationMS, DurationSamples: e.DurationMS})
		tm.DurationMS += e.DurationMS
	}
	return tm, nil
}

// asStream has every queue cast as one stream.
func asStream(cfg *Config) { cfg.Resolver = timelineResolver{cfg.Resolver.(*fakeResolver)} }

// fadingResolver is timelineResolver with six seconds of fade into every entry
// but the one that follows the entry before it on an album, rendering from the
// entry a load begins in where the fade would sound there.
type fadingResolver struct {
	*fakeResolver
	follows string
}

const testFade = 6_000

func (r fadingResolver) Timeline(_ context.Context, _ string, entries []QueueEntry, index int, positionMS int64, base string) (*TimelineMedia, error) {
	tm := &TimelineMedia{EnvelopeRate: 1000}
	fade := func(i int) int64 {
		if i == 0 || i == len(entries) || entries[i].PID == r.follows {
			return 0
		}
		return testFade
	}
	if positionMS < fade(index) {
		tm.First = index
	}
	tm.Item.URL = fmt.Sprintf("%s/timeline/%d", base, tm.First)
	for i := tm.First; i < len(entries); i++ {
		tm.Boundaries = append(tm.Boundaries, TimelineBoundary{PID: entries[i].PID, OffsetSamples: tm.DurationMS, DurationSamples: entries[i].DurationMS})
		tm.DurationMS += entries[i].DurationMS - fade(i+1)
	}
	return tm, nil
}

// A skip is a cut. An entry's place in a crossfaded stream has the one
// before it fading out there, so what a listener skips to is rendered as the
// first of a stream of its own, and the device's place in that is read back
// as the queue's. Past the fade the stream holding it will do.
func TestASkipUnderACrossfadeIsRenderedFromItsEntry(t *testing.T) {
	t.Parallel()
	sp := newSpeakerWith(t, func(cfg *Config) { cfg.Resolver = fadingResolver{fakeResolver: cfg.Resolver.(*fakeResolver)} }, nil, 0, "tr-one", "tr-set", "tr-two")
	from := func(want string, positionMS int64) {
		t.Helper()
		load := sp.driver.lastLoad(t)
		if !strings.HasSuffix(load.items[0].URL, want) || load.positionMS != positionMS {
			t.Fatalf("loaded %s at %d, want %s at %d", load.items[0].URL, load.positionMS, want, positionMS)
		}
	}
	from("/timeline/0", 0)

	sp.does("next", CommandArgs{})
	from("/timeline/1", 0)
	sp.plays(0, 40_000)
	if s := sp.session(); s.Index != 1 || s.PositionMS != 40_000 {
		t.Fatalf("session on entry %d at %d, want the second at 40000", s.Index, s.PositionMS)
	}
	sp.does("seek", CommandArgs{PositionMS: new(int64(90_000))})
	if sp.loads() != 2 || !slices.Equal(sp.seeks(), []int64{90_000}) {
		t.Fatalf("a seek past the fade: %d loads, seeks %v", sp.loads(), sp.seeks())
	}

	// The stream runs on into the third by itself, and its head from there
	// is a load again.
	sp.plays(0, testSet-testFade+20_000)
	if s := sp.session(); s.Index != 2 || s.PositionMS != 20_000 {
		t.Fatalf("session on entry %d at %d, want the third at 20000", s.Index, s.PositionMS)
	}
	sp.does("seek", CommandArgs{PositionMS: new(int64(1_000))})
	from("/timeline/2", 1_000)

	// And back past where a stream begins.
	sp.does("previous", CommandArgs{})
	from("/timeline/1", 0)
	if s := sp.session(); s.Index != 1 {
		t.Fatalf("session on entry %d, want the second", s.Index)
	}
}

// The next track of the album is joined under a crossfade too, so nothing
// fades out where it begins and a skip onto it stays in the stream loaded.
func TestASkipOntoTheNextTrackOfTheAlbumSeeks(t *testing.T) {
	t.Parallel()
	sp := newSpeakerWith(t, func(cfg *Config) {
		cfg.Resolver = fadingResolver{fakeResolver: cfg.Resolver.(*fakeResolver), follows: "tr-set"}
	}, nil, 0, "tr-one", "tr-set", "tr-two")
	sp.does("next", CommandArgs{})
	if s := sp.session(); sp.loads() != 1 || !slices.Equal(sp.seeks(), []int64{60_000}) || s.Index != 1 {
		t.Fatalf("on entry %d after %d loads, seeks %v, want the second sought in the first load", s.Index, sp.loads(), sp.seeks())
	}
	// Its own next is another song, which fades in there.
	sp.does("next", CommandArgs{})
	if load := sp.driver.lastLoad(t); sp.loads() != 2 || !strings.HasSuffix(load.items[0].URL, "/timeline/2") {
		t.Fatalf("%d loads, the last %s, want the third loaded as the first of its own stream", sp.loads(), load.items[0].URL)
	}
}

// A queue cast as one stream answers zero when it is over too, which is
// the start of its first entry. The session stays on the entry it was on,
// and a skip after that loads the stream again.
func TestAStoppedStreamStaysOnItsEntry(t *testing.T) {
	t.Parallel()
	t.Run("stopped", func(t *testing.T) {
		t.Parallel()
		sp := newSpeakerWith(t, asStream, nil, 0, "tr-one", "tr-set", "tr-two")
		sp.plays(0, 60_000+40_000)
		sp.left(1)
		sp.stops(DriverEvent{})
		if s := sp.session(); s.Index != 1 || s.PositionMS != 40_000 {
			t.Errorf("session on entry %d at %d, want the set at 40000", s.Index, s.PositionMS)
		}
		sp.does("next", CommandArgs{})
		if load := sp.driver.lastLoad(t); sp.loads() != 2 || load.positionMS != 60_000+testSet {
			t.Errorf("next after the stop loaded %+v (load %d), want the stream at its third entry", load, sp.loads())
		}
	})
	t.Run("ran out", func(t *testing.T) {
		t.Parallel()
		sp := newSpeakerWith(t, asStream, nil, 0, "tr-one", "tr-two")
		sp.plays(0, 60_000+85_000).after(5 * time.Second)
		sp.stops(DriverEvent{Finished: true})
		if got := sp.left(2)[1]; got.PID != "tr-two" || !got.Ended {
			t.Errorf("left %+v, want the last track ended", got)
		}
	})
}

// What a device says of a stream as it takes it is not read by the one
// before, on which that place is another entry's.
func TestAReportWhileASeekLoadsIsNotRead(t *testing.T) {
	t.Parallel()
	sp := newSpeakerWith(t, func(cfg *Config) { cfg.Resolver = fadingResolver{fakeResolver: cfg.Resolver.(*fakeResolver)} }, nil, 0, "tr-one", "tr-set", "tr-two")
	sp.plays(0, 60_000-testFade+20_000)
	sp.driver.mu.Lock()
	sp.driver.onLoad = func() { sp.reports(DriverEvent{Playing: true, PositionMS: 2_000}) }
	sp.driver.mu.Unlock()
	sp.does("seek", CommandArgs{PositionMS: new(int64(2_000))})
	if s := sp.session(); sp.loads() != 2 || s.Index != 1 || s.PositionMS != 2_000 {
		t.Errorf("session on entry %d at %d after %d loads, want the second at 2000", s.Index, s.PositionMS, sp.loads())
	}
}

// A speaker that is to repeat one entry is handed that entry alone, which it
// cannot run on from, and the queue goes on after it once that is taken back.
func TestRepeatingOneKeepsTheSpeakerOnIt(t *testing.T) {
	t.Parallel()
	for name, opt := range map[string]func(*Config){"item by item": func(*Config) {}, "as one stream": asStream} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sp := newSpeakerWith(t, opt, nil, 0, "tr-one", "tr-two", "tr-set")
			loaded := func(n, items int, positionMS int64) {
				t.Helper()
				waitFor(t, func() bool { return sp.loads() == n })
				if load := sp.driver.lastLoad(t); len(load.items) != items || load.positionMS != positionMS || !load.play {
					t.Fatalf("load %d is %d items at %d (playing %v), want %d at %d", n, len(load.items), load.positionMS, load.play, items, positionMS)
				}
			}
			on := func(index int, positionMS int64) {
				t.Helper()
				if s := sp.session(); s.Index != index || s.PositionMS != positionMS || !s.Playing {
					t.Fatalf("session on entry %d at %d (playing %v), want %d at %d", s.Index, s.PositionMS, s.Playing, index, positionMS)
				}
			}
			sp.plays(0, 20_000).does("set-repeat", CommandArgs{Repeat: "one"})
			loaded(2, 1, 20_000)
			on(0, 20_000)
			sp.plays(0, 20_000).after(40 * time.Second).reports(DriverEvent{Finished: true})
			loaded(3, 1, 0)
			sp.plays(0, 0)
			on(0, 0)
			if got := sp.left(1)[0]; got.PID != "tr-one" || !got.Ended {
				t.Fatalf("left %+v, want the round of the first ended", got)
			}

			// A skip repeats what it lands on.
			sp.does("next", CommandArgs{})
			loaded(4, 1, 0)
			sp.plays(0, 5_000)
			on(1, 5_000)

			// Taken back, nothing is heard of it until the entry ends.
			sp.does("set-repeat", CommandArgs{Repeat: "off"})
			if sp.loads() != 4 {
				t.Fatalf("%d loads, want none for that", sp.loads())
			}
			sp.after(85 * time.Second).reports(DriverEvent{Finished: true})
			waitFor(t, func() bool { return sp.loads() == 5 })
			waitFor(t, func() bool { return sp.session().Index == 2 })

			// The last entry has nothing to run on into.
			sp.does("set-repeat", CommandArgs{Repeat: "one"})
			if sp.loads() != 5 {
				t.Fatalf("%d loads, want none for the last entry", sp.loads())
			}
		})
	}
}

// Set on the last entry there is nothing to load for, and a skip back is
// where the entries after it have to go.
func TestASkipBackFromTheLastEntryRepeatsWhereItLands(t *testing.T) {
	t.Parallel()
	for name, opt := range map[string]func(*Config){"item by item": func(*Config) {}, "as one stream": asStream} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sp := newSpeakerWith(t, opt, nil, 0, "tr-one", "tr-two")
			sp.does("next", CommandArgs{})
			if name == "as one stream" {
				sp.plays(0, 60_000+10_000)
			} else {
				sp.plays(1, 10_000)
			}
			before := sp.loads()
			sp.does("set-repeat", CommandArgs{Repeat: "one"})
			if sp.loads() != before {
				t.Fatalf("%d loads, want none for the last entry", sp.loads()-before)
			}
			sp.does("previous", CommandArgs{})
			if load := sp.driver.lastLoad(t); sp.loads() != before+1 || len(load.items) != 1 || load.positionMS != 0 {
				t.Fatalf("load %d is %d items at %d, want the one entry at its head", sp.loads(), len(load.items), load.positionMS)
			}
			sp.plays(0, 0).after(60 * time.Second).reports(DriverEvent{Finished: true})
			waitFor(t, func() bool { return sp.loads() == before+2 })
			if s := sp.session(); s.Index != 0 {
				t.Errorf("session on entry %d, want the first over again", s.Index)
			}
		})
	}
}

// A repeat the device would not take is not kept: the command failed, and
// what the listener was told has to be how it stands.
func TestARepeatTheDeviceRefusesIsNotKept(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, nil, 0, "tr-one", "tr-two")
	sp.does("set-repeat", CommandArgs{Repeat: "all"}).plays(0, 5_000)
	sp.driver.mu.Lock()
	sp.driver.failLoad = true
	sp.driver.mu.Unlock()
	if _, err := sp.svc.HandleCommand(context.Background(), sp.link, sp.id, "set-repeat", CommandArgs{Repeat: "one"}); err == nil {
		t.Fatal("the device refused the load, and the command answered")
	}
	if s := sp.session(); s.Repeat != "all" {
		t.Errorf("repeat = %q, want it as it was", s.Repeat)
	}
}

// What the device cannot play is refused where a listener starts it, the
// device playing on as it was, and passed over by a queue: as it plays, by a
// skip either way, and as it starts over.
func TestWhatTheDeviceCannotPlayIsRefusedOrPassedOver(t *testing.T) {
	t.Parallel()
	why := InvalidError{Msg: "not that one", Code: "feature-unavailable", Params: map[string]string{"feature": "cast-format"}}
	refuses := map[string]error{"tr-one": why, "tr-three": why, "bk-long": why}
	sp := newSpeakerWith(t, func(cfg *Config) {
		cfg.Resolver.(*fakeResolver).refuses = refuses
	}, nil, 0, "tr-two")
	on := func(what string, index int) {
		t.Helper()
		if s := sp.session(); s.Index != index || !s.Playing {
			t.Fatalf("%s: on entry %d, playing %v, want %d", what, s.Index, s.Playing, index)
		}
	}
	ranOut := func(loaded int, lengthMS int64) {
		t.Helper()
		before := sp.loads()
		sp.plays(loaded, lengthMS-1000).after(time.Second).reports(DriverEvent{Finished: true, Index: loaded})
		waitFor(t, func() bool { return sp.loads() == before+1 })
	}
	refused := func(what string, err error) {
		t.Helper()
		var got InvalidError
		if !errors.As(err, &got) || got.Params["feature"] != "cast-format" {
			t.Fatalf("%s: answers %v, want why", what, err)
		}
	}
	sp.plays(0, 4_000)
	queue := []string{"tr-one", "tr-two", "tr-three", "tr-set", "bk-long"}
	const first, last = 1, 3

	_, err := sp.svc.HandleCommand(context.Background(), sp.link, sp.id, "set-queue", CommandArgs{ItemPids: queue})
	refused("sent a queue to begin on it", err)
	sp.plays(0, 6_000)
	if s := sp.session(); s.PositionMS != 6_000 || !s.Playing {
		t.Fatalf("session = %+v, want the one it was on, playing on", s)
	}

	index := first
	sp.does("set-queue", CommandArgs{ItemPids: queue, Index: &index})
	var sent []string
	for _, item := range sp.driver.lastLoad(t).items {
		sent = append(sent, item.PID)
	}
	if want := []string{"tr-two", "tr-set"}; !slices.Equal(sent, want) {
		t.Fatalf("the device was sent %q, want %q", sent, want)
	}
	sp.plays(0, 5_000)
	on("begun", first)
	sp.does("next", CommandArgs{})
	on("skipped", last)
	sp.plays(1, 0)
	sp.does("previous", CommandArgs{})
	on("skipped back", first)
	sp.plays(0, 5_000)
	sp.does("previous", CommandArgs{})
	on("skipped back with none before", first)
	sp.plays(0, 0).after(25 * time.Second)
	sp.plays(1, 2_000)
	on("played on", last)
	_, err = sp.svc.HandleCommand(context.Background(), sp.link, sp.id, "next", CommandArgs{})
	refused("skipped with none after", err)
	on("which leaves it", last)

	sp.does("set-repeat", CommandArgs{Repeat: "all"})
	ranOut(1, testSet)
	on("round again", first)
	sp.plays(0, 0).after(25 * time.Second)
	sp.plays(1, 2_000)
	sp.does("next", CommandArgs{})
	on("skipped round", first)

	// One repeating alone knows of the rest only as it is to go on.
	sp.does("set-repeat", CommandArgs{Repeat: "one"})
	sp.plays(0, 5_000)
	sp.does("next", CommandArgs{})
	on("skipped from the one repeating", last)
	sp.plays(0, 0)
	sp.does("previous", CommandArgs{})
	sp.plays(0, 5_000)
	sp.does("set-repeat", CommandArgs{Repeat: "off"})
	ranOut(0, 30_000)
	on("gone on from the one repeating", last)

	// One it played until the engine went away.
	sp.does("previous", CommandArgs{})
	sp.does("set-repeat", CommandArgs{Repeat: "one"})
	refuses["tr-two"] = why
	sp.plays(0, 29_000).after(time.Second).reports(DriverEvent{Finished: true})
	waitFor(t, func() bool { return !sp.session().Playing })
	if s := sp.session(); s.Index != first {
		t.Errorf("one it can play no more: on entry %d, want where it was", s.Index)
	}
}

// A client that names an entry its queue does not have is on the nearest one
// it has, and the queue moves to a speaker like any other.
func TestAnIndexOutsideTheQueueIsBroughtIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for reported, want := range map[int]int{7: 1, -3: 0} {
		svc, _, driver := newTestService(t)
		phone := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(v any) bool {
			if cmd, ok := v.(wireEndpointCommand); ok {
				svc.HandleCommandResult(cmd.ID, true, "", "")
			}
			return true
		})
		svc.HandleRegister(phone, "Phone", true, true)
		snap, _ := svc.HandleSessionReport(ctx, phone, SessionReport{Playing: true, Index: reported, Repeat: "one", ItemPids: []string{"tr-one", "tr-two"}})
		if snap == nil || snap.Index != want {
			t.Fatalf("reported on entry %d, the session = %+v, want %d", reported, snap, want)
		}
		moved, err := svc.Transfer(ctx, "us-alice", snap.ID, deviceEndpointID(t, svc, "us-alice"))
		if err != nil {
			t.Fatal(err)
		}
		if load := driver.lastLoad(t); moved.Index != want || len(load.items) != 1 {
			t.Errorf("moved on entry %d with %d items, want entry %d alone", moved.Index, len(load.items), want)
		}
	}
}

// One that comes to a speaker repeating an entry comes with that alone too,
// begun there or moved from another device.
func TestARepeatedEntryComesToASpeakerAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, moved := range []bool{false, true} {
		svc, _, driver := newTestService(t)
		req := SessionRequest{EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-one", "tr-two"}, Index: 1, Repeat: "one", Play: true}
		if moved {
			phone := NewClientLink("us-alice", "Alice", "se-phone", "Phone", func(v any) bool {
				if cmd, ok := v.(wireEndpointCommand); ok {
					svc.HandleCommandResult(cmd.ID, true, "", "")
				}
				return true
			})
			svc.HandleRegister(phone, "Phone", true, true)
			snap, _ := svc.HandleSessionReport(ctx, phone, SessionReport{Playing: true, Index: 0, Repeat: "one", ItemPids: req.PIDs})
			if snap == nil {
				t.Fatal("the phone has no session")
			}
			if _, err := svc.Transfer(ctx, "us-alice", snap.ID, req.EndpointID); err != nil {
				t.Fatal(err)
			}
		} else if _, err := svc.CreateSession(ctx, "us-alice", "Alice", req); err != nil {
			t.Fatal(err)
		}
		if load := driver.lastLoad(t); len(load.items) != 1 || load.index != 0 {
			t.Errorf("moved %v: loaded %d items at %d, want the one", moved, len(load.items), load.index)
		}
	}
}

// Next and Previous play what they land on. A device seeking in the one
// stream it holds stays paused where it was, so it is asked to.
func TestASkipInAPausedStreamPlays(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"next", "previous"} {
		t.Run(verb, func(t *testing.T) {
			t.Parallel()
			sp := newSpeakerWith(t, asStream, nil, 0, "tr-one", "tr-set", "tr-two")
			sp.plays(0, 60_000+40_000).does("pause", CommandArgs{}).does(verb, CommandArgs{})
			want := map[string]int64{"next": 60_000 + testSet, "previous": 0}[verb]
			sp.driver.mu.Lock()
			verbs := slices.Clone(sp.driver.verbs)
			sp.driver.mu.Unlock()
			if !slices.Equal(sp.seeks(), []int64{want}) || !slices.Equal(verbs, []string{"pause", "play"}) {
				t.Errorf("the device was sent to %v and told %v, want %d and to play", sp.seeks(), verbs, want)
			}
			if !sp.session().Playing {
				t.Error("the session stands paused on the entry skipped to")
			}
		})
	}
}

// Where a listener scrubs to is written as the command is answered,
// whatever the device was doing: another device may take the item up next,
// and the session's end would write over that.
func TestAListenersSeekIsWrittenAtOnce(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"playing", "paused", "stopped"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			sp := newSpeaker(t, nil, 0, "ep-one")
			sp.plays(0, 0).after(40*time.Second).plays(0, 40_000)
			switch state {
			case "paused":
				sp.does("pause", CommandArgs{})
			case "stopped":
				sp.stops(DriverEvent{})
			}
			target := int64(90_000)
			sp.does("seek", CommandArgs{PositionMS: &target})
			wrote := sp.writes()
			if wrote[len(wrote)-1] != "ep-one@90000" {
				t.Fatalf("positions written = %v, want the seek's last", wrote)
			}
			if sp.end(); !slices.Equal(sp.writes(), wrote) {
				t.Errorf("positions written = %v, want no more than %v", sp.writes(), wrote)
			}
		})
	}
}

// A renderer that gives up a long pause and stops played nothing out:
// what it was paused on is not ended, and a repeat does not start.
func TestARendererGivingUpAPauseEndsNothing(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, nil, testEpisode-60_000, "ep-one")
	sp.does("set-repeat", CommandArgs{Repeat: "one"})
	sp.plays(0, testEpisode-60_000).after(10 * time.Second)
	sp.does("pause", CommandArgs{}).after(time.Hour)
	sp.reports(DriverEvent{Finished: true}).reports(DriverEvent{Idle: true})
	sp.left(0)
	if s := sp.session(); s.Playing || s.PositionMS != testEpisode-50_000 || sp.loads() != 1 {
		t.Errorf("session = playing %v at %d after %d loads, want it as it was paused", s.Playing, s.PositionMS, sp.loads())
	}
}

// A receiver that goes on saying it finished ended its entry once.
func TestAnEndIsSettledOnce(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, nil, testEpisode-10_000, "ep-one")
	sp.plays(0, testEpisode-10_000).after(10 * time.Second)
	for range 3 {
		sp.reports(DriverEvent{Finished: true}).after(5 * time.Second)
	}
	sp.end()
	sp.left(1)
	if w := sp.writes(); !slices.Equal(w, []string{"ep-one@3590000"}) {
		t.Errorf("positions written = %v, want the first tick's alone beside the end", w)
	}
}

// Every place a speaker writes says when it took the item up: as the
// entry became current, or the listener's last seek on it.
func TestAPlaceSaysWhenItsItemWasTakenUp(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, nil, 0, "ep-one", "ep-two", "tr-one")
	started := sp.clock.now()
	took := func(what string, want time.Time) {
		t.Helper()
		sp.sink.mu.Lock()
		defer sp.sink.mu.Unlock()
		if got := sp.sink.takes[len(sp.sink.takes)-1]; !got.Equal(want) {
			t.Errorf("%s: taken up at %v, want %v", what, got, want)
		}
	}
	sp.plays(0, 0).after(5*time.Second).plays(0, 5000)
	waitFor(t, func() bool { return len(sp.writes()) == 2 })
	took("a tick", started)
	sp.after(5 * time.Second)
	sp.svc.checkpointPlaying(context.Background())
	took("the periodic tick", started)
	sp.after(5*time.Second).does("pause", CommandArgs{})
	took("a pause", started)
	sp.does("play", CommandArgs{}).after(5 * time.Second)
	target := int64(600_000)
	sp.does("seek", CommandArgs{PositionMS: &target})
	sought := sp.clock.now()
	sp.after(5*time.Second).does("pause", CommandArgs{})
	took("a pause after a seek", sought)

	sp.after(5*time.Second).does("next", CommandArgs{})
	skipped := sp.clock.now()
	sp.plays(1, 0).after(40*time.Second).plays(2, 0)
	moved := sp.clock.now()
	sp.left(2)
	sp.after(5 * time.Second).end()
	took("the end", moved)
	sp.sink.mu.Lock()
	defer sp.sink.mu.Unlock()
	if c := sp.sink.claims; !c[0].takenUp.Equal(sought) || !c[1].takenUp.Equal(skipped) {
		t.Errorf("entries left were taken up at %v and %v, want %v and %v", c[0].takenUp, c[1].takenUp, sought, skipped)
	}
}

// A session that stands where it last wrote has nothing to write as it
// goes: the listener may have carried on elsewhere since.
func TestAPausedSessionWritesItsPlaceOnce(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"end", "transfer", "stop", "next", "offline"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			sp := newSpeaker(t, nil, 0, "ep-one", "tr-one")
			sp.plays(0, 0).after(40 * time.Second)
			sp.does("pause", CommandArgs{}).reports(DriverEvent{PositionMS: 39_000}).after(time.Hour)
			wrote := sp.writes()
			if !slices.Contains(wrote, "ep-one@40000") {
				t.Fatalf("positions written by the pause = %v", wrote)
			}
			switch how {
			case "end":
				sp.end()
			case "offline":
				sp.svc.EndpointOffline(context.Background(), deviceEndpointID(t, sp.svc, "us-alice"))
				waitDrained(t, sp.svc.cfg.Group)
			case "transfer":
				other := deviceOnline(t, sp.svc, "cast-dev-2", newFakeDriver())
				if _, err := sp.svc.Transfer(context.Background(), "us-alice", sp.id, other); err != nil {
					t.Fatal(err)
				}
				sp.end()
			default:
				sp.does(how, CommandArgs{})
			}
			if w := sp.writes(); !slices.Equal(w, wrote) {
				t.Errorf("positions written = %v, want no more than %v", w, wrote)
			}
			if how == "next" {
				sp.left(1)
				if c := sp.sink.claims[0]; !c.kept {
					t.Error("the entry left does not say its place is kept already")
				}
			}
		})
	}
	// One set down paused never moved, wherever the item's own place is.
	svc, sink, _ := newTestService(t)
	sink.places = map[string]int64{"tr-two": 40_000}
	snap, err := svc.CreateSession(context.Background(), "us-alice", "Alice", SessionRequest{
		EndpointID: deviceEndpointID(t, svc, "us-alice"), PIDs: []string{"tr-two"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.End(context.Background(), "us-alice", snap.ID); err != nil {
		t.Fatal(err)
	}
	waitDrained(t, svc.cfg.Group)
	sink.mu.Lock()
	if len(sink.writes) != 0 {
		t.Errorf("a session that never played wrote %v", sink.writes)
	}
	sink.mu.Unlock()

	// A seek moves it.
	sp := newSpeaker(t, nil, 0, "ep-one")
	sp.plays(0, 0).after(40*time.Second).does("pause", CommandArgs{})
	target := int64(90_000)
	sp.does("seek", CommandArgs{PositionMS: &target}).end()
	if w := sp.writes(); w[len(w)-1] != "ep-one@90000" {
		t.Errorf("positions written = %v, want the seek's last", w)
	}
}

// Two controllers can press Next during one slow load, and a listener can
// give up on it: the skip closes the entry it left or nothing.
func TestASkipClosesOnlyTheEntryItLeft(t *testing.T) {
	t.Parallel()
	during := func(sp *speaker, do func()) {
		sp.driver.mu.Lock()
		defer sp.driver.mu.Unlock()
		var once atomic.Bool
		sp.driver.onLoad = func() {
			if once.CompareAndSwap(false, true) {
				do()
			}
		}
	}
	t.Run("skipped twice", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, nil, 0, "ep-one", "bk-long", "tr-one")
		sp.plays(0, 0).after(44 * time.Second)
		during(sp, func() { sp.does("next", CommandArgs{}) })
		sp.does("next", CommandArgs{})
		if got := sp.left(1)[0]; got.PID != "ep-one" || got.StoodMS != 44_000 {
			t.Errorf("left %+v, want the episode alone", got)
		}
		if s := sp.session(); s.Index != 1 || s.PositionMS != 0 {
			t.Errorf("session on entry %d at %d, want the book's start", s.Index, s.PositionMS)
		}
	})
	t.Run("ended", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, nil, 0, "ep-one", "tr-one")
		sp.plays(0, 0).after(40*time.Minute).plays(0, 2_400_000)
		during(sp, sp.end)
		if _, err := sp.svc.HandleCommand(context.Background(), sp.link, sp.id, "next", CommandArgs{}); !errors.Is(err, ErrNotFound) {
			t.Errorf("a skip of a session that ended answered %v, want not-found", err)
		}
		sp.left(0)
		if w := sp.writes(); w[len(w)-1] != "ep-one@2400000" {
			t.Errorf("positions written = %v, want the end's last", w)
		}
	})
	t.Run("ended during a new queue", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, nil, 0, "ep-one", "tr-one")
		sp.plays(0, 0).after(40 * time.Minute)
		during(sp, sp.end)
		if _, err := sp.svc.HandleCommand(context.Background(), sp.link, sp.id, "set-queue", CommandArgs{ItemPids: []string{"tr-two"}}); !errors.Is(err, ErrNotFound) {
			t.Errorf("a new queue for a session that ended answered %v, want not-found", err)
		}
		sp.left(0)
	})
}

// A new queue the device refuses leaves the session on the one it had.
func TestARefusedQueueChangesNothing(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, nil, 0, "ep-one", "tr-one")
	sp.plays(0, 0).after(40 * time.Second)
	sp.driver.mu.Lock()
	sp.driver.failLoad = true
	sp.driver.mu.Unlock()
	if _, err := sp.svc.HandleCommand(context.Background(), sp.link, sp.id, "set-queue", CommandArgs{ItemPids: []string{"tr-two"}}); err == nil {
		t.Fatal("the refused queue was taken")
	}
	sp.left(0)
	if s := sp.session(); len(s.Entries) != 2 || s.Entries[s.Index].PID != "ep-one" || s.PositionMS != 40_000 {
		t.Errorf("session = %+v, want the old queue where it stood", s)
	}
}

// What plays after a skip is heard from the place the skip started it at,
// and the first report counts.
func TestASkippedOntoEntryIsHeardFromItsStart(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, map[string]int64{"ep-one": 25 * testMinute}, 0, "tr-one", "ep-one", "tr-two")
	sp.plays(0, 0).after(4 * time.Second)
	sp.does("next", CommandArgs{})
	sp.after(5*time.Second).plays(1, 25*testMinute+5000).after(25 * time.Second)
	sp.does("next", CommandArgs{})
	if got := sp.left(2)[1]; got.PID != "ep-one" || got.HeardMS != 30_000 {
		t.Errorf("left %+v, want all 30 seconds heard", got)
	}
	sp.after(5 * time.Second)
	sp.does("set-queue", CommandArgs{ItemPids: []string{"tr-one"}})
	sp.after(5*time.Second).plays(0, 5000).after(time.Second).end()
	want := []heardListen{{"tr-one", 4000}, {"ep-one", 30_000}, {"tr-two", 5000}, {"tr-one", 6000}}
	if h := sp.heard(); !slices.Equal(h, want) {
		t.Errorf("listens = %+v, want %+v", h, want)
	}
}

// A device that moves on by itself starts the next entry at its top. The
// session carries on at the listener's place there, as a skip does.
func TestADeviceMovingOnCarriesOnAtThePlace(t *testing.T) {
	t.Parallel()
	const place = 25 * testMinute
	settled := func(sp *speaker, positionMS int64) {
		sp.t.Helper()
		waitFor(sp.t, func() bool { s := sp.session(); return s.Index == 1 && s.PositionMS == positionMS })
	}
	t.Run("an episode", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, map[string]int64{"ep-one": place}, 0, "tr-one", "ep-one", "tr-two")
		sp.plays(0, 0).after(60*time.Second).plays(1, 1000)
		settled(sp, place)
		if s := sp.seeks(); !slices.Equal(s, []int64{place}) {
			t.Errorf("the device was sent to %v, want the episode's place", s)
		}
		// Left soon, it goes back to that place.
		sp.after(5*time.Second).plays(1, place+5000).does("next", CommandArgs{})
		if got, want := sp.left(2)[1], (LeftEntry{PID: "ep-one", StoodMS: place + 5000, HeardMS: 5000, HadMS: place}); got != want {
			t.Errorf("left %+v, want %+v", got, want)
		}
	})
	t.Run("a book in several files", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, map[string]int64{"bk-one": 10_000}, 0, "tr-one", "bk-one")
		sp.plays(0, 0).after(60*time.Second).plays(1, 500)
		settled(sp, 10_000)
		// The third part starts at nine seconds, and the track before the
		// book is an item too.
		if load := sp.driver.lastLoad(t); load.index != 3 || load.positionMS != 1000 {
			t.Errorf("the device was loaded %d at %d, want the third part at 1000", load.index, load.positionMS)
		}
	})
	t.Run("past the place already", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, map[string]int64{"ep-one": 2000}, 0, "tr-one", "ep-one")
		sp.plays(0, 0).after(60*time.Second).plays(1, 3000)
		sp.after(time.Second).plays(1, 4000)
		if s := sp.session(); len(sp.seeks()) != 0 || s.PositionMS != 4000 {
			t.Errorf("sent to %v and at %d, want it left to play", sp.seeks(), s.PositionMS)
		}
	})
	t.Run("a refused seek", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, map[string]int64{"ep-one": place}, 0, "tr-one", "ep-one", "tr-two")
		sp.driver.mu.Lock()
		sp.driver.failSeek = true
		sp.driver.mu.Unlock()
		sp.plays(0, 0).after(60*time.Second).plays(1, 1000)
		sp.after(5*time.Second).plays(1, 6000).does("next", CommandArgs{})
		if got, want := sp.left(2)[1], (LeftEntry{PID: "ep-one", StoodMS: 6000, HeardMS: 5000, HadMS: place}); got != want {
			t.Errorf("left %+v, want %+v", got, want)
		}
	})
	t.Run("a queue starting over", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, map[string]int64{"tr-set": place}, 0, "tr-set", "tr-one")
		sp.does("set-repeat", CommandArgs{Repeat: "all"}).plays(0, 0).after(time.Second).plays(1, 0)
		sp.after(60 * time.Second).reports(DriverEvent{Index: 1, Finished: true})
		waitFor(t, func() bool { return sp.loads() == 2 })
		if load := sp.driver.lastLoad(t); load.index != 0 || load.positionMS != place {
			t.Errorf("the repeat loaded %+v, want the set at its place", load)
		}
	})
}

// Whoever lists what plays where hears once of each start and stop.
func TestStartsAndStopsAreAnnouncedOnce(t *testing.T) {
	t.Parallel()
	var announced atomic.Int32
	sp := newSpeakerWith(t, func(cfg *Config) {
		cfg.InvalidatePlayer = func() { announced.Add(1) }
	}, nil, 0, "tr-one", "tr-two")
	seen := announced.Load()
	step := func(what string, want int32) {
		t.Helper()
		if got := announced.Load() - seen; got != want {
			t.Errorf("%s was announced %d times, want %d", what, got, want)
		}
		seen = announced.Load()
	}
	sp.plays(0, 0).after(5*time.Second).plays(0, 5000)
	step("playing on", 0)
	sp.does("pause", CommandArgs{}).reports(DriverEvent{PositionMS: 5000})
	step("a pause", 1)
	sp.does("play", CommandArgs{}).plays(0, 5000)
	step("a play", 1)
	sp.reports(DriverEvent{PositionMS: 5000}).reports(DriverEvent{PositionMS: 5000})
	waitFor(t, func() bool { return announced.Load() > seen })
	step("a pause at the device", 1)
	sp.plays(0, 5000)
	waitFor(t, func() bool { return announced.Load() > seen })
	step("a play at the device", 1)
	sp.does("set-repeat", CommandArgs{Repeat: "all"}).after(55 * time.Second)
	sp.reports(DriverEvent{Index: 0, Finished: true})
	waitFor(t, func() bool { return sp.loads() == 2 })
	sp.plays(0, 0)
	step("a queue starting over", 0)
	sp.does("set-repeat", CommandArgs{Repeat: "off"}).after(60 * time.Second)
	sp.stops(DriverEvent{Finished: true})
	step("the end of the queue", 1)
	sp.does("next", CommandArgs{})
	step("a skip that starts it again", 1)
}

// Play on a stopped renderer's own remote starts its file from the top.
// The session carries on at its place, as play in the app does.
func TestPlayAtAStoppedDeviceCarriesOnFromThePlace(t *testing.T) {
	t.Parallel()
	const at = 20*testMinute + 40_000
	stopped := func(t *testing.T, pids ...string) *speaker {
		sp := newSpeaker(t, nil, 20*testMinute, pids...)
		sp.ownPlays(0, 20*testMinute).after(40*time.Second).ownPlays(0, at)
		return sp.stops(DriverEvent{Finished: true}).after(time.Minute)
	}
	place := func(sp *speaker, positionMS int64) {
		sp.t.Helper()
		if s := sp.session(); !s.Playing || s.PositionMS != positionMS {
			sp.t.Errorf("session = playing %v at %d, want it playing at %d", s.Playing, s.PositionMS, positionMS)
		}
	}
	t.Run("from the top", func(t *testing.T) {
		t.Parallel()
		sp := stopped(t, "bk-long")
		sp.ownPlays(0, 1000)
		waitFor(t, func() bool { return len(sp.seeks()) == 1 })
		if s := sp.seeks(); s[0] != at || sp.loads() != 1 {
			t.Errorf("sent to %v after %d loads, want the book's place in the load it has", s, sp.loads())
		}
		place(sp, at)
		sp.after(5*time.Second).ownPlays(0, at+5000)
		place(sp, at+5000)
		sp.end()
		for _, w := range sp.writes() {
			if w == "bk-long@1000" {
				t.Errorf("positions written = %v, want none from the top", sp.writes())
			}
		}
		if h := sp.heard(); !slices.Equal(h, []heardListen{{"bk-long", 40_000}, {"bk-long", 5000}}) {
			t.Errorf("listens = %+v, want 40 seconds and then 5", h)
		}
	})
	t.Run("a book in several files", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, nil, 0, "bk-one")
		// The third part starts at nine seconds.
		sp.ownPlays(0, 0).after(12*time.Second).ownPlays(2, 3000)
		sp.stops(DriverEvent{Index: 2}).ownPlays(2, 0)
		waitFor(t, func() bool { return len(sp.seeks()) == 1 })
		if s := sp.seeks(); s[0] != 3000 {
			t.Errorf("sent to %v, want three seconds into the part", s)
		}
		place(sp, 12_000)
	})
	t.Run("a refused seek", func(t *testing.T) {
		t.Parallel()
		sp := stopped(t, "bk-long")
		sp.driver.mu.Lock()
		sp.driver.failSeek = true
		sp.driver.mu.Unlock()
		sp.ownPlays(0, 1000).after(time.Second).ownPlays(0, 2000)
		place(sp, 2000)
	})
	for name, ev := range map[string]DriverEvent{
		"a device that resumes":        {Playing: true, Own: true, PositionMS: at - 1000},
		"a device that names no media": {Playing: true, PositionMS: 1000},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sp := stopped(t, "bk-long").reports(ev)
			sp.after(time.Second).plays(0, ev.PositionMS+1000)
			place(sp, ev.PositionMS+1000)
			if s := sp.seeks(); len(s) != 0 {
				t.Errorf("sent to %v, want it left to play", s)
			}
		})
	}
	t.Run("after its end", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, nil, testEpisode-10_000, "ep-one")
		sp.ownPlays(0, testEpisode-10_000).after(10 * time.Second)
		sp.stops(DriverEvent{Finished: true}).after(time.Minute)
		sp.plays(0, 0).after(30*time.Second).plays(0, 30_000)
		place(sp, 30_000)
		// Played again, it is stopped short of its end like any other.
		sp.stops(DriverEvent{}).does("play", CommandArgs{})
		if load := sp.driver.lastLoad(t); len(sp.seeks()) != 0 || load.positionMS != 30_000 {
			t.Errorf("sent to %v and loaded at %d, want it left to play and then loaded at 30 seconds", sp.seeks(), load.positionMS)
		}
	})
}

// A device that plays and does not say where moves nothing: the session
// carries on from where it stands, through the end of the item too.
func TestADeviceSayingNoPlaceMovesNothing(t *testing.T) {
	t.Parallel()
	unplaced := func(index int) DriverEvent {
		return DriverEvent{Playing: true, Own: true, Unplaced: true, Index: index}
	}
	t.Run("at the end", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, nil, testEpisode-60_000, "ep-one")
		sp.ownPlays(0, testEpisode-60_000).after(30*time.Second).ownPlays(0, testEpisode-30_000)
		sp.after(30 * time.Second).reports(unplaced(0)).after(time.Second)
		sp.stops(DriverEvent{Finished: true})
		if got, want := sp.left(1)[0], (LeftEntry{PID: "ep-one", StoodMS: testEpisode, HeardMS: 60_000, HadMS: testEpisode - 60_000, Ended: true}); got != want {
			t.Errorf("left %+v, want %+v", got, want)
		}
	})
	t.Run("in the middle", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, nil, 0, "bk-long")
		sp.ownPlays(0, 0).after(40*time.Second).ownPlays(0, 40_000)
		sp.after(time.Second).reports(unplaced(0))
		if s := sp.session(); s.PositionMS != 41_000 {
			t.Errorf("session at %d, want it played on to 41000", s.PositionMS)
		}
		if w := sp.writes(); slices.Contains(w, "bk-long@0") && w[len(w)-1] == "bk-long@0" {
			t.Errorf("positions written = %v", w)
		}
	})
	t.Run("on the next entry", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, map[string]int64{"ep-one": 25 * testMinute}, 0, "tr-one", "ep-one")
		sp.ownPlays(0, 0).after(60 * time.Second).reports(unplaced(1))
		waitFor(t, func() bool { return len(sp.seeks()) == 1 })
		if got := sp.left(1)[0]; got.PID != "tr-one" || !got.Ended || sp.seeks()[0] != 25*testMinute {
			t.Errorf("left %+v and sent to %v, want the track ended and the episode at its place", got, sp.seeks())
		}
	})
	t.Run("in one stream", func(t *testing.T) {
		t.Parallel()
		sp := newSpeakerWith(t, asStream, nil, 0, "tr-one", "tr-set", "tr-two")
		sp.plays(0, 60_000+40_000).after(time.Second).reports(DriverEvent{Playing: true, Unplaced: true})
		if s := sp.session(); s.Index != 1 || s.PositionMS != 41_000 {
			t.Errorf("session on entry %d at %d, want the set played on to 41000", s.Index, s.PositionMS)
		}
	})
	t.Run("started again after a stop", func(t *testing.T) {
		t.Parallel()
		sp := newSpeaker(t, nil, 0, "bk-long")
		sp.ownPlays(0, 0).after(40*time.Second).ownPlays(0, 40_000)
		sp.stops(DriverEvent{}).reports(unplaced(0))
		waitFor(t, func() bool { return len(sp.seeks()) == 1 })
		if s := sp.session(); s.PositionMS != 40_000 || sp.seeks()[0] != 40_000 {
			t.Errorf("session at %d and the device sent to %v, want the book's place", s.PositionMS, sp.seeks())
		}
	})
}

// A speaker that is switched off has played on for no longer than its
// reports can be apart, whenever that is noticed.
func TestASpeakerSwitchedOffStandsWhereItWasHeard(t *testing.T) {
	t.Parallel()
	sp := newSpeaker(t, nil, 0, "bk-long")
	sp.plays(0, 0).after(40*time.Second).plays(0, 40_000).after(27 * time.Second)
	sp.svc.checkpointPlaying(context.Background())
	if w := sp.writes(); w[len(w)-1] != "bk-long@50000" {
		t.Errorf("the tick wrote %v, want ten seconds past the last report", w)
	}
	sp.driver.events <- DriverEvent{At: sp.clock.now(), Fatal: true, Err: errors.New("switched off")}
	waitFor(t, func() bool {
		_, err := sp.svc.Session("us-alice", sp.id)
		return errors.Is(err, ErrNotFound)
	})
	waitDrained(t, sp.svc.cfg.Group)
	if w := sp.writes(); w[len(w)-1] != "bk-long@50000" {
		t.Errorf("the end wrote %v, want ten seconds past the last report", w)
	}
	if h := sp.heard(); !slices.Equal(h, []heardListen{{"bk-long", 50_000}}) {
		t.Errorf("listens = %+v, want 50 seconds", h)
	}
}

// A queue put on a speaker that plays another ends that one before the
// device hears of the new: its driver would read the new queue as its own.
// Refused, the device is stopped, there being no session left to stop it
// by, unless it held somebody else's media by then.
func TestASecondQueueEndsTheFirstBeforeItLoads(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"create", "transfer"} {
		for _, then := range []string{"taken", "refused", "refused, not ours to stop"} {
			t.Run(how+", "+then, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				sp := newSpeaker(t, nil, 0, "bk-long")
				kitchen := deviceEndpointID(t, sp.svc, "us-alice")
				sp.plays(0, 0).after(40*time.Second).plays(0, 40_000).after(time.Second)
				refused, idle := then != "taken", then == "refused, not ours to stop"
				if idle {
					sp.stops(DriverEvent{})
				}

				next := newFakeDriver()
				next.failLoad = refused
				var closed, live bool
				next.onLoad = func() {
					closed = sp.driver.isClosed()
					_, err := sp.svc.Session("us-alice", sp.id)
					live = err == nil
				}
				deviceOnline(t, sp.svc, "cast-dev-1", next)
				var err error
				if how == "create" {
					_, err = sp.svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: kitchen, PIDs: []string{"tr-one"}, Play: true})
				} else {
					den := deviceOnline(t, sp.svc, "cast-dev-2", newFakeDriver())
					other, cerr := sp.svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: den, PIDs: []string{"tr-one"}, Play: true})
					if cerr != nil {
						t.Fatal(cerr)
					}
					_, err = sp.svc.Transfer(ctx, "us-alice", other.ID, kitchen)
				}
				if (err != nil) != refused {
					t.Fatalf("%s: %v", how, err)
				}
				if !closed || live {
					t.Errorf("as the new queue loads the old driver is closed %v and its session live %v, want it closed and gone", closed, live)
				}
				waitFor(t, func() bool { return len(sp.heard()) == 1 })
				if h := sp.heard()[0]; h != (heardListen{"bk-long", 41_000}) {
					t.Errorf("heard %+v, want 41 seconds of the book", h)
				}
				if !slices.Contains(sp.writes(), "bk-long@41000") {
					t.Errorf("positions written = %v, want the book where it stood", sp.writes())
				}
				sp.driver.mu.Lock()
				defer sp.driver.mu.Unlock()
				if slices.Contains(sp.driver.verbs, "stop") {
					t.Error("the old session stopped the device the new queue was on its way to")
				}
				next.mu.Lock()
				defer next.mu.Unlock()
				if stopped := slices.Contains(next.verbs, "stop"); stopped != (refused && !idle) {
					t.Errorf("the device was stopped = %v", stopped)
				}
			})
		}
	}
}
