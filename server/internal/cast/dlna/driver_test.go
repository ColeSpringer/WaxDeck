package dlna

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/cast/dlna/testrenderer"
	"github.com/colespringer/waxdeck/server/internal/connect"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

func testItems(n int) []connect.MediaItem {
	items := make([]connect.MediaItem, n)
	for i := range items {
		items[i] = connect.MediaItem{
			PID:        "tr-item" + string(rune('a'+i)),
			URL:        "http://media.local/" + string(rune('a'+i)) + ".mp3",
			MimeType:   "audio/mpeg",
			Title:      "Track & Co <" + string(rune('A'+i)) + ">",
			Artist:     "Tester",
			DurationMS: 30_000,
		}
	}
	return items
}

// dialDriver dials the fake renderer and shortens the poll so tests
// observe advances in milliseconds.
func dialDriver(t *testing.T, r *testrenderer.Renderer) *driver {
	t.Helper()
	group := supervise.NewGroup(nil)
	dial := Device{Location: r.Location()}.Dial(group, nil)
	drv, err := dial(context.Background())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	d := drv.(*driver)
	d.pollInterval = 10 * time.Millisecond
	t.Cleanup(func() { d.Close() })
	return d
}

func waitEvent(t *testing.T, d *driver, what string, want func(connect.DriverEvent) bool) connect.DriverEvent {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-d.Events():
			if !ok {
				t.Fatalf("events closed waiting for %s", what)
			}
			if want(ev) {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// commandNames filters the renderer's action log down to the commands,
// dropping the Get polls that interleave freely.
func commandNames(r *testrenderer.Renderer) []string {
	var out []string
	for _, a := range r.Actions() {
		if strings.HasPrefix(a.Name, "Get") {
			continue
		}
		out = append(out, a.Name)
	}
	return out
}

func findAction(r *testrenderer.Renderer, name string) (testrenderer.Action, bool) {
	for _, a := range r.Actions() {
		if a.Name == name {
			return a, true
		}
	}
	return testrenderer.Action{}, false
}

func TestDriverLoadAndCommands(t *testing.T) {
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	ctx := context.Background()
	items := testItems(2)

	if err := d.Load(ctx, items, 0, 5000, true); err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := d.Pause(ctx); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if err := d.SetVolume(ctx, 0.3); err != nil {
		t.Fatalf("setVolume: %v", err)
	}
	if err := d.SeekTo(ctx, 65_000); err != nil {
		t.Fatalf("seekTo: %v", err)
	}

	want := []string{"SetAVTransportURI", "Play", "Seek", "SetNextAVTransportURI", "Pause", "SetVolume", "Seek"}
	got := commandNames(r)
	if len(got) != len(want) {
		t.Fatalf("commands = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("commands = %v, want %v", got, want)
		}
	}

	set, _ := findAction(r, "SetAVTransportURI")
	if set.Args["CurrentURI"] != items[0].URL {
		t.Errorf("CurrentURI = %q", set.Args["CurrentURI"])
	}
	meta := r.MetadataFor(items[0].URL)
	if !strings.Contains(meta, "Track &amp; Co &lt;A&gt;") {
		t.Errorf("metadata not escaped: %q", meta)
	}
	if !strings.Contains(meta, `protocolInfo="http-get:*:audio/mpeg:*"`) {
		t.Errorf("metadata protocolInfo missing: %q", meta)
	}
	next, _ := findAction(r, "SetNextAVTransportURI")
	if next.Args["NextURI"] != items[1].URL {
		t.Errorf("NextURI = %q", next.Args["NextURI"])
	}
	vol, _ := findAction(r, "SetVolume")
	if vol.Args["DesiredVolume"] != "30" || vol.Args["Channel"] != "Master" {
		t.Errorf("SetVolume args = %v", vol.Args)
	}
	if r.Volume() != 30 {
		t.Errorf("renderer volume = %d", r.Volume())
	}
	if r.TransportState() != "PAUSED_PLAYBACK" {
		t.Errorf("state = %q", r.TransportState())
	}
}

func TestDriverLoadWithoutPlay(t *testing.T) {
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	items := testItems(1)

	// positionMS without play is dropped: renderers refuse Seek while
	// stopped, so only the URI may be set.
	if err := d.Load(context.Background(), items, 0, 9000, false); err != nil {
		t.Fatalf("load: %v", err)
	}
	got := commandNames(r)
	if len(got) != 1 || got[0] != "SetAVTransportURI" {
		t.Fatalf("commands = %v, want SetAVTransportURI only", got)
	}
	if r.TransportState() != "STOPPED" {
		t.Errorf("state = %q, want STOPPED", r.TransportState())
	}
	ev := waitEvent(t, d, "poll tick", func(connect.DriverEvent) bool { return true })
	if ev.Playing || ev.Finished {
		t.Errorf("unexpected event %+v", ev)
	}
}

func TestDriverPositionAndVolumeEvents(t *testing.T) {
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	items := testItems(1)

	if err := d.Load(context.Background(), items, 0, 0, true); err != nil {
		t.Fatalf("load: %v", err)
	}
	// The first poll reads volume; the device's resting volume arrives
	// as the first Volume observation.
	ev := waitEvent(t, d, "initial volume", func(ev connect.DriverEvent) bool { return ev.Volume != nil })
	if *ev.Volume != 0.5 {
		t.Errorf("volume = %v, want 0.5", *ev.Volume)
	}
	waitEvent(t, d, "playing", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 0 })

	r.Advance(10 * time.Second)
	ev = waitEvent(t, d, "position", func(ev connect.DriverEvent) bool { return ev.PositionMS >= 10_000 })
	if !ev.Playing {
		t.Errorf("position event not playing: %+v", ev)
	}
}

// TestDriverStampsTheLoadEachReportDescribes: a report the poll made
// before a reload can reach the session after the reload set the
// position itself, so each report names its load and the driver says
// which load is the newest, for the session to drop the rest.
func TestDriverStampsTheLoadEachReportDescribes(t *testing.T) {
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	ctx := context.Background()
	items := testItems(2)
	lc, ok := any(d).(connect.LoadCounter)
	if !ok {
		t.Fatal("the driver does not number its loads")
	}

	if err := d.Load(ctx, items, 0, 0, true); err != nil {
		t.Fatalf("load: %v", err)
	}
	first := waitEvent(t, d, "playing the first load", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 0 })
	if err := d.Load(ctx, items, 1, 0, true); err != nil {
		t.Fatalf("reload: %v", err)
	}
	second := waitEvent(t, d, "playing the reload", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 1 })
	if first.Load == 0 || first.Load >= lc.CurrentLoad() || second.Load != lc.CurrentLoad() {
		t.Fatalf("reports name loads %d and %d with load %d current, want the first older and the second current",
			first.Load, second.Load, lc.CurrentLoad())
	}
}

// TestDriverPollFromBeforeACommandNamesTheLoadBefore: a poll that read the
// renderer before a command can report after the session wrote what the
// command made, so it must not be stamped as describing that.
func TestDriverPollFromBeforeACommandNamesTheLoadBefore(t *testing.T) {
	for name, command := range map[string]struct {
		paused bool
		send   func(context.Context, *driver) error
		before func(connect.DriverEvent) bool
	}{
		"a seek": {
			send:   func(ctx context.Context, d *driver) error { return d.SeekTo(ctx, 20_000) },
			before: func(ev connect.DriverEvent) bool { return ev.PositionMS < 20_000 },
		},
		"a pause": {
			send:   func(ctx context.Context, d *driver) error { return d.Pause(ctx) },
			before: func(ev connect.DriverEvent) bool { return ev.Playing },
		},
		"a play": {
			paused: true,
			send:   func(ctx context.Context, d *driver) error { return d.Play(ctx) },
			before: func(ev connect.DriverEvent) bool { return !ev.Playing },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := testrenderer.Start(t)
			d := dialDriver(t, r)
			ctx := context.Background()
			if err := d.Load(ctx, testItems(1), 0, 0, true); err != nil {
				t.Fatalf("load: %v", err)
			}
			waitEvent(t, d, "playing", func(ev connect.DriverEvent) bool { return ev.Playing })
			if command.paused {
				if err := d.Pause(ctx); err != nil {
					t.Fatalf("pause: %v", err)
				}
				waitEvent(t, d, "paused", func(ev connect.DriverEvent) bool { return !ev.Playing })
			}

			reached, release := r.HoldNextPositionRead()
			t.Cleanup(release)
			select {
			case <-reached:
			case <-time.After(5 * time.Second):
				t.Fatal("the poll never read the position")
			}
			for len(d.Events()) > 0 {
				<-d.Events()
			}
			if err := command.send(ctx, d); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			release()
			ev := waitEvent(t, d, "the held poll's report", func(connect.DriverEvent) bool { return true })
			if !command.before(ev) {
				t.Fatalf("the held poll reads %+v, want the renderer from before %s", ev, name)
			}
			if ev.Load >= d.CurrentLoad() {
				t.Fatalf("a poll that read the renderer before %s names load %d with %d current, want an older one",
					name, ev.Load, d.CurrentLoad())
			}
		})
	}
}

// TestDriverFailedLoadKeepsReportingWhatPlays: a renderer that refuses a
// URI plays on what it had, and the poll is what tells the session so,
// that item's end included.
func TestDriverFailedLoadKeepsReportingWhatPlays(t *testing.T) {
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	ctx := context.Background()
	items := testItems(2)
	if err := d.Load(ctx, items[:1], 0, 0, true); err != nil {
		t.Fatalf("load: %v", err)
	}
	waitEvent(t, d, "playing", func(ev connect.DriverEvent) bool { return ev.Playing })

	r.FaultNextSetURI(714, "Illegal MIME-type")
	if err := d.Load(ctx, items[1:], 0, 0, true); err == nil {
		t.Fatal("a load the renderer refused succeeded")
	}
	r.Advance(10 * time.Second)
	waitEvent(t, d, "a report on the item still playing", func(ev connect.DriverEvent) bool {
		return ev.Playing && ev.PositionMS >= 10_000
	})
	r.Advance(21 * time.Second)
	waitEvent(t, d, "the item still playing finishing", func(ev connect.DriverEvent) bool { return ev.Finished })
}

func TestDriverSelfAdvanceAndFinish(t *testing.T) {
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	items := testItems(2)

	if err := d.Load(context.Background(), items, 0, 0, true); err != nil {
		t.Fatalf("load: %v", err)
	}
	waitEvent(t, d, "playing item 0", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 0 })

	// Gapless is off: the renderer stops at the item end and the
	// driver must set and start the next item itself.
	r.Advance(31 * time.Second)
	waitEvent(t, d, "advance to item 1", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 1 })
	uris := r.URIsSet()
	if len(uris) != 2 || uris[1] != items[1].URL {
		t.Fatalf("uris set = %v", uris)
	}

	r.Advance(31 * time.Second)
	ev := waitEvent(t, d, "finished", func(ev connect.DriverEvent) bool { return ev.Finished })
	if ev.Playing || ev.Index != 1 {
		t.Errorf("finished event = %+v", ev)
	}
}

// TestDriverAdvancesAcrossParts is a multi-file audiobook on a
// renderer: one entry handed over as one item per part, of the unequal
// lengths real parts have. The driver has nothing to know about books -
// it walks whatever it was handed - and this is what says so.
func TestDriverAdvancesAcrossParts(t *testing.T) {
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	parts := []time.Duration{4 * time.Second, 5 * time.Second, 6 * time.Second}
	items := make([]connect.MediaItem, len(parts))
	var start int64
	for i, dur := range parts {
		items[i] = connect.MediaItem{
			PID:         "bk-one",
			URL:         fmt.Sprintf("http://media.local/bk-one.mp3?f=fl-%d", i),
			MimeType:    "audio/mpeg",
			Title:       "A Book",
			Artist:      "A Narrator",
			DurationMS:  dur.Milliseconds(),
			Entry:       0,
			PartStartMS: start,
		}
		start += dur.Milliseconds()
		r.SetDuration(items[i].URL, dur)
	}

	if err := d.Load(context.Background(), items, 0, 0, true); err != nil {
		t.Fatalf("load: %v", err)
	}
	waitEvent(t, d, "playing part one", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 0 })

	// Each part ends at its own length, and the driver starts the next
	// file. Positions stay part-relative on the wire; reading them as
	// one book is the session manager's job.
	r.Advance(5 * time.Second)
	waitEvent(t, d, "advance to part two", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 1 })
	r.Advance(6 * time.Second)
	waitEvent(t, d, "advance to part three", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 2 })
	if uris := r.URIsSet(); len(uris) != 3 || uris[2] != items[2].URL {
		t.Fatalf("uris set = %v, want one per part in reading order", uris)
	}

	r.Advance(7 * time.Second)
	ev := waitEvent(t, d, "finished", func(ev connect.DriverEvent) bool { return ev.Finished })
	if ev.Playing || ev.Index != 2 {
		t.Errorf("finished event = %+v", ev)
	}
}

func TestDriverRendererPromotedAdvance(t *testing.T) {
	r := testrenderer.Start(t)
	r.EnableGaplessNext()
	d := dialDriver(t, r)
	items := testItems(3)

	if err := d.Load(context.Background(), items, 0, 0, true); err != nil {
		t.Fatalf("load: %v", err)
	}
	waitEvent(t, d, "playing item 0", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 0 })

	// The renderer promotes the armed next URI itself; the driver must
	// notice through the playing URI, not re-set the transport.
	r.Advance(31 * time.Second)
	waitEvent(t, d, "promoted to item 1", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 1 })
	if uris := r.URIsSet(); len(uris) != 1 {
		t.Fatalf("driver re-set the transport uri: %v", uris)
	}

	// The next slot was re-armed with the item after the promoted one.
	var armed []string
	for _, a := range r.Actions() {
		if a.Name == "SetNextAVTransportURI" {
			armed = append(armed, a.Args["NextURI"])
		}
	}
	if len(armed) < 2 || armed[len(armed)-1] != items[2].URL {
		t.Fatalf("next slot arms = %v, want last %q", armed, items[2].URL)
	}
}

func TestDriverFatalAfterPollFailures(t *testing.T) {
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	items := testItems(1)

	if err := d.Load(context.Background(), items, 0, 0, true); err != nil {
		t.Fatalf("load: %v", err)
	}
	waitEvent(t, d, "playing", func(ev connect.DriverEvent) bool { return ev.Playing })

	r.Kill()
	ev := waitEvent(t, d, "fatal", func(ev connect.DriverEvent) bool { return ev.Fatal })
	if ev.Err == nil {
		t.Error("fatal event carries no error")
	}
}

func TestDriverSetRateUnsupported(t *testing.T) {
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	if err := d.SetRate(context.Background(), 1.5); err == nil {
		t.Fatal("SetRate succeeded; renderers play at fixed rate")
	}
}

func TestDriverLoadIndexOutOfRange(t *testing.T) {
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	if err := d.Load(context.Background(), testItems(1), 1, 0, true); err == nil {
		t.Fatal("out of range load succeeded")
	}
}

// TestDriverAStoppedRendererHoldsNoPlayback: a renderer answers zero for
// its position on every poll once stopped, whether its queue ran out or
// it was loaded and never started.
func TestDriverAStoppedRendererHoldsNoPlayback(t *testing.T) {
	t.Parallel()
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	ctx := context.Background()
	if err := d.Load(ctx, testItems(1), 0, 9000, false); err != nil {
		t.Fatalf("load: %v", err)
	}
	if ev := waitEvent(t, d, "a poll of a load not started", func(connect.DriverEvent) bool { return true }); !ev.Idle {
		t.Errorf("a load not started reads %+v, want an idle device", ev)
	}
	if err := d.Play(ctx); err != nil {
		t.Fatalf("play: %v", err)
	}
	// Refused while the renderer was stopped, the load's position is where
	// its first play starts.
	if got := r.Position(); got != 9*time.Second {
		t.Errorf("the first play started at %v, want the load's 9s", got)
	}
	waitEvent(t, d, "playing", func(ev connect.DriverEvent) bool { return ev.Playing && !ev.Idle })
	r.Advance(31 * time.Second)
	waitEvent(t, d, "finished", func(ev connect.DriverEvent) bool { return ev.Finished && ev.Idle })
	if ev := waitEvent(t, d, "a poll after the end", func(connect.DriverEvent) bool { return true }); !ev.Idle || ev.Finished || ev.Playing {
		t.Errorf("a poll after the end reads %+v, want an idle device", ev)
	}

	// Started again at the renderer itself, it comes to an end again.
	if err := d.cl.play(ctx); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, d, "playing again", func(ev connect.DriverEvent) bool { return ev.Playing && !ev.Idle })
	r.Advance(31 * time.Second)
	waitEvent(t, d, "finished again", func(ev connect.DriverEvent) bool { return ev.Finished })
}

// TestDriverAPauseGivenUpStartsNothing: a renderer that gives up a long
// pause goes to STOPPED, which is not the end of its item, so the next
// one is not started into a quiet room.
func TestDriverAPauseGivenUpStartsNothing(t *testing.T) {
	t.Parallel()
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	ctx := context.Background()
	if err := d.Load(ctx, testItems(2), 0, 0, true); err != nil {
		t.Fatalf("load: %v", err)
	}
	waitEvent(t, d, "playing", func(ev connect.DriverEvent) bool { return ev.Playing })
	if err := d.Pause(ctx); err != nil {
		t.Fatalf("pause: %v", err)
	}
	waitEvent(t, d, "paused", func(ev connect.DriverEvent) bool { return !ev.Playing })
	r.ForceState("STOPPED")
	for range 3 {
		if ev := waitEvent(t, d, "stopped", func(ev connect.DriverEvent) bool { return ev.Idle }); ev.Index != 0 || ev.Finished {
			t.Errorf("the pause given up reads %+v, want the first item, stopped", ev)
		}
	}
	if uris := r.URIsSet(); len(uris) != 1 {
		t.Errorf("uris set = %v, want nothing started", uris)
	}
}

// TestDriverAStopStartsNothing: a renderer told to stop has come to the end
// of nothing, however long it takes to say it has stopped, so the queue does
// not go on. Started again at the renderer, it does.
func TestDriverAStopStartsNothing(t *testing.T) {
	for name, takes := range map[string]time.Duration{"answered at once": 0, "answered late": 60 * time.Millisecond} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := testrenderer.Start(t)
			d := dialDriver(t, r)
			ctx := context.Background()
			items := testItems(2)
			if err := d.Load(ctx, items, 0, 0, true); err != nil {
				t.Fatalf("load: %v", err)
			}
			waitEvent(t, d, "playing", func(ev connect.DriverEvent) bool { return ev.Playing })
			r.StopTakes(takes)
			if err := d.Stop(ctx); err != nil {
				t.Fatalf("stop: %v", err)
			}
			for range 3 {
				ev := waitEvent(t, d, "a report on the stop", func(ev connect.DriverEvent) bool { return ev.Load == d.CurrentLoad() })
				if ev.Playing || !ev.Idle || ev.Finished || ev.Index != 0 {
					t.Fatalf("the stop reads %+v, want an idle device on the first item", ev)
				}
			}
			if uris := r.URIsSet(); len(uris) != 1 || r.TransportState() != "STOPPED" {
				t.Fatalf("the renderer is %s with uris %v, want it stopped and nothing started", r.TransportState(), uris)
			}

			if err := d.cl.play(ctx); err != nil {
				t.Fatal(err)
			}
			waitEvent(t, d, "playing again", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 0 })
			r.Advance(31 * time.Second)
			waitEvent(t, d, "the next item", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 1 })
		})
	}
}

// TestDriverAStopComesAfterALoadUnderWay: Next and then Stop, while the
// renderer is still opening the item. Overtaken, the load would play it with
// its session over.
func TestDriverAStopComesAfterALoadUnderWay(t *testing.T) {
	for name, slow := range map[string]struct {
		how        func(*testrenderer.Renderer)
		positionMS int64
		begun      string
	}{
		"starting to play": {how: func(r *testrenderer.Renderer) { r.PlayTakes(60 * time.Millisecond) }, begun: "Play"},
		// Which refuses the seek to the item's place for as long as it does.
		"opening its stream": {how: func(r *testrenderer.Renderer) { r.StartSlowly(1 << 20) }, positionMS: 9000, begun: "Seek"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := testrenderer.Start(t)
			d := dialDriver(t, r)
			ctx := context.Background()
			slow.how(r)
			loaded := make(chan error, 1)
			go func() { loaded <- d.Load(ctx, testItems(2), 0, slow.positionMS, true) }()
			for {
				if _, ok := findAction(r, slow.begun); ok {
					break
				}
				time.Sleep(time.Millisecond)
			}
			began := time.Now()
			if err := d.Stop(ctx); err != nil {
				t.Fatalf("stop: %v", err)
			}
			if took := time.Since(began); took > seekStartWait/2 {
				t.Errorf("the stop waited %v on the load's seek", took)
			}
			d.Close()
			if err := <-loaded; err != nil {
				t.Errorf("load: %v", err)
			}
			if got := r.TransportState(); got != "STOPPED" {
				t.Errorf("with the session over the renderer is %s, want it stopped", got)
			}
		})
	}
}

// TestDriverClosedDuringALoadPollsNoMore: a queue that takes the renderer
// over closes the driver before it whatever that was doing.
func TestDriverClosedDuringALoadPollsNoMore(t *testing.T) {
	t.Parallel()
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	r.PlayTakes(40 * time.Millisecond)
	loaded := make(chan error, 1)
	go func() { loaded <- d.Load(context.Background(), testItems(1), 0, 0, true) }()
	for len(r.URIsSet()) == 0 {
		time.Sleep(time.Millisecond)
	}
	d.Close()
	if err := <-loaded; err != nil {
		t.Fatalf("load: %v", err)
	}
	time.Sleep(5 * d.pollInterval)
	if _, polled := findAction(r, "GetTransportInfo"); polled {
		t.Error("a closed driver went on to poll the renderer")
	}
}

// TestDriverSeeksOnceTheRendererHasStarted: a renderer refuses a seek
// while it is still opening its stream, which is when a load with a
// position and a listener's place both ask for one.
func TestDriverSeeksOnceTheRendererHasStarted(t *testing.T) {
	t.Parallel()
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	ctx := context.Background()
	r.StartSlowly(3)
	if err := d.Load(ctx, testItems(2), 0, 5000, true); err != nil {
		t.Fatalf("load: %v", err)
	}
	if got := r.Position(); got != 5*time.Second {
		t.Errorf("the load started at %v, want 5s", got)
	}
	r.StartSlowly(2)
	if err := d.cl.play(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.SeekTo(ctx, 12_000); err != nil {
		t.Fatalf("seek while starting: %v", err)
	}
	if got := r.Position(); got != 12*time.Second {
		t.Errorf("the seek left it at %v, want 12s", got)
	}
	// One that is stopped refuses for good.
	r.ForceState("STOPPED")
	if err := d.SeekTo(ctx, 1000); err == nil {
		t.Error("a seek on a stopped renderer succeeded")
	}
}

// TestDriverSomebodyElsesMediaIsNotTheLoads: a phone's app takes the
// renderer over while a load plays, is paused or has stopped there. Its
// film is not this load's playback, and its end is not this load's end.
func TestDriverSomebodyElsesMediaIsNotTheLoads(t *testing.T) {
	for name, before := range map[string]func(*testing.T, *driver){
		"playing": func(*testing.T, *driver) {},
		"paused": func(t *testing.T, d *driver) {
			if err := d.Pause(context.Background()); err != nil {
				t.Fatal(err)
			}
			waitEvent(t, d, "paused", func(ev connect.DriverEvent) bool { return !ev.Playing })
		},
		"stopped": func(t *testing.T, d *driver) {
			if err := d.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			waitEvent(t, d, "stopped", func(ev connect.DriverEvent) bool { return ev.Idle })
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := testrenderer.Start(t)
			d := dialDriver(t, r)
			ctx := context.Background()
			items := testItems(2)
			if err := d.Load(ctx, items, 0, 0, true); err != nil {
				t.Fatalf("load: %v", err)
			}
			waitEvent(t, d, "playing", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Own })
			before(t, d)

			const film = "http://phone.local/film.mp4"
			r.PlayFromElsewhere(film, 20*time.Second)
			// Two polls may have begun before it.
			for range 3 {
				waitEvent(t, d, "a poll", func(connect.DriverEvent) bool { return true })
			}
			check := func(when string) {
				t.Helper()
				for range 3 {
					ev := waitEvent(t, d, when, func(connect.DriverEvent) bool { return true })
					if ev.Playing || !ev.Idle || ev.Own || ev.Finished || ev.PositionMS != 0 || ev.Index != 0 {
						t.Fatalf("%s reads %+v, want an idle device on the first item", when, ev)
					}
				}
			}
			check("somebody else's film")
			r.Advance(31 * time.Second)
			check("the end of the film")
			if uris := r.URIsSet(); len(uris) != 1 {
				t.Errorf("uris set = %v, want nothing started over the film", uris)
			}

			// The next load takes the renderer back.
			if err := d.Load(ctx, items, 0, 9000, true); err != nil {
				t.Fatalf("load: %v", err)
			}
			waitEvent(t, d, "playing again", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Own && ev.PositionMS == 9000 })
		})
	}
}

// TestDriverALoadGivenBackIsFollowedAgain: a speaker that plays an
// announcement and takes up what it interrupted plays the load again, and
// one that takes it up stopped has come to the end of nothing. While the
// announcement plays, ending the session does not stop it.
func TestDriverALoadGivenBackIsFollowedAgain(t *testing.T) {
	for _, state := range []string{"PLAYING", "STOPPED"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			r := testrenderer.Start(t)
			d := dialDriver(t, r)
			ctx := context.Background()
			items := testItems(2)
			if err := d.Load(ctx, items, 0, 0, true); err != nil {
				t.Fatalf("load: %v", err)
			}
			waitEvent(t, d, "playing", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Own })
			r.PlayFromElsewhere("http://hub.local/doorbell.mp3", time.Second)
			waitEvent(t, d, "the announcement", func(ev connect.DriverEvent) bool { return ev.Idle })
			if err := d.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			if got := r.TransportState(); got != "PLAYING" {
				t.Errorf("ending the session left the announcement %s, want it playing", got)
			}

			r.PutFromElsewhere(items[0].URL, 40*time.Second, state)
			ev := waitEvent(t, d, "the load again", func(ev connect.DriverEvent) bool { return ev.Own })
			if state == "PLAYING" {
				if !ev.Playing || ev.Idle || ev.PositionMS < 40000 {
					t.Errorf("the load given back reads %+v, want it playing at 40 seconds", ev)
				}
				return
			}
			for range 3 {
				if ev.Playing || !ev.Idle || ev.Finished || ev.Index != 0 {
					t.Fatalf("the load given back stopped reads %+v, want an idle device on its item", ev)
				}
				ev = waitEvent(t, d, "a poll", func(connect.DriverEvent) bool { return true })
			}
			if uris := r.URIsSet(); len(uris) != 1 {
				t.Errorf("uris set = %v, want nothing started", uris)
			}
		})
	}
}

// TestDriverARendererNotNamingTheLoadIsFollowed: a renderer that answers
// an address of its own, or none, says nothing about whose media it is.
func TestDriverARendererNotNamingTheLoadIsFollowed(t *testing.T) {
	for name, spell := range map[string]func(string) string{
		"its own address": func(string) string { return "http://127.0.0.1:49152/proxy/1" },
		"nothing":         func(string) string { return "" },
		"not implemented": func(string) string { return "NOT_IMPLEMENTED" },
	} {
		for _, named := range []bool{false, true} {
			if named && name == "its own address" {
				continue
			}
			t.Run(fmt.Sprintf("%s, named before %v", name, named), func(t *testing.T) {
				t.Parallel()
				r := testrenderer.Start(t)
				d := dialDriver(t, r)
				if !named {
					r.NameURIs(spell)
				}
				if err := d.Load(context.Background(), testItems(1), 0, 0, true); err != nil {
					t.Fatalf("load: %v", err)
				}
				waitEvent(t, d, "playing", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Own == named })
				r.NameURIs(spell)
				r.Advance(12 * time.Second)
				waitEvent(t, d, "playing on", func(ev connect.DriverEvent) bool {
					return ev.Playing && !ev.Own && ev.PositionMS == 12_000
				})
				r.Advance(20 * time.Second)
				waitEvent(t, d, "the end", func(ev connect.DriverEvent) bool { return ev.Finished })
			})
		}
	}
}

// TestDriverALoadStartedAtTheRendererIsStarted: a load made paused and
// started by the renderer's own Play has had its first play, so a later
// one resumes where the renderer is.
func TestDriverALoadStartedAtTheRendererIsStarted(t *testing.T) {
	t.Parallel()
	r := testrenderer.Start(t)
	d := dialDriver(t, r)
	ctx := context.Background()
	if err := d.Load(ctx, testItems(1), 0, 9000, false); err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := d.cl.play(ctx); err != nil {
		t.Fatal(err)
	}
	waitEvent(t, d, "playing", func(ev connect.DriverEvent) bool { return ev.Playing })
	r.Advance(20 * time.Second)
	waitEvent(t, d, "playing on", func(ev connect.DriverEvent) bool { return ev.PositionMS == 20_000 })
	if err := d.Pause(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.Play(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.Position(); got != 20*time.Second {
		t.Errorf("play after a pause went to %v, want 20s", got)
	}
}

// TestDriverARendererBetweenPlacesSaysNone: a renderer opening a stream
// answers zero for a position, and some never answer one.
func TestDriverARendererBetweenPlacesSaysNone(t *testing.T) {
	for name, hide := range map[string]func(*testrenderer.Renderer){
		"transitioning": func(r *testrenderer.Renderer) { r.ForceState("TRANSITIONING") },
		"no position":   func(r *testrenderer.Renderer) { r.HidePosition() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := testrenderer.Start(t)
			d := dialDriver(t, r)
			if err := d.Load(context.Background(), testItems(2), 0, 0, true); err != nil {
				t.Fatalf("load: %v", err)
			}
			waitEvent(t, d, "playing", func(ev connect.DriverEvent) bool { return ev.Playing && !ev.Unplaced })
			hide(r)
			waitEvent(t, d, "no place", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Unplaced })
			// An item this driver starts itself starts at its top.
			r.ForceState("STOPPED")
			waitEvent(t, d, "the next item", func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == 1 && !ev.Unplaced })
		})
	}
}

// TestDriverAWaitingSeekGivesUpWithItsItem: a seek waits for a renderer
// still opening its stream, and the item it was meant for can be gone by
// the time the renderer would take it.
func TestDriverAWaitingSeekGivesUpWithItsItem(t *testing.T) {
	for name, move := range map[string]func(*testing.T, *driver){
		"another load": func(t *testing.T, d *driver) {
			if err := d.Load(context.Background(), testItems(3)[2:], 0, 0, true); err != nil {
				t.Errorf("load: %v", err)
			}
		},
		// The session is over and the renderer already plays the queue
		// that took its place.
		"closed": func(_ *testing.T, d *driver) { d.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := testrenderer.Start(t)
			d := dialDriver(t, r)
			ctx := context.Background()
			r.StartSlowly(1 << 20)
			if err := d.Load(ctx, testItems(3)[:1], 0, 0, true); err != nil {
				t.Fatalf("load: %v", err)
			}
			sought := make(chan error, 1)
			go func() { sought <- d.SeekTo(ctx, 25_000) }()
			for {
				if _, ok := findAction(r, "Seek"); ok {
					break
				}
				time.Sleep(time.Millisecond)
			}
			move(t, d)
			if name == "closed" {
				r.PlayFromElsewhere("http://media.local/other.mp3", 0)
			}
			// Only now would it take the seek, so that one still asked is heard.
			r.StartSlowly(0)
			if err := <-sought; err == nil {
				t.Error("the seek was answered")
			}
			if got := r.Position(); got != 0 {
				t.Errorf("what plays now stands at %v, want its start", got)
			}
		})
	}
}

// TestDriverPlaysATrackQueuedTwiceTwice: the same track twice in a row can
// have one address, so the address that plays does not say which of the two
// it is.
func TestDriverPlaysATrackQueuedTwiceTwice(t *testing.T) {
	for _, gapless := range []bool{false, true} {
		t.Run(fmt.Sprintf("gapless %v", gapless), func(t *testing.T) {
			t.Parallel()
			r := testrenderer.Start(t)
			if gapless {
				r.EnableGaplessNext()
			}
			d := dialDriver(t, r)
			items := testItems(2)
			items = []connect.MediaItem{items[0], items[0], items[1]}
			if err := d.Load(context.Background(), items, 0, 0, true); err != nil {
				t.Fatalf("load: %v", err)
			}
			for i := range items {
				waitEvent(t, d, fmt.Sprintf("playing item %d", i), func(ev connect.DriverEvent) bool { return ev.Playing && ev.Index == i })
				for range 3 {
					if ev := waitEvent(t, d, "a poll", func(connect.DriverEvent) bool { return true }); ev.Index != i {
						t.Fatalf("item %d playing on reads %+v", i, ev)
					}
				}
				r.Advance(30 * time.Second)
			}
			waitEvent(t, d, "the end", func(ev connect.DriverEvent) bool { return ev.Finished })
			want := []string{items[0].URL, items[0].URL, items[2].URL}
			if gapless {
				want = want[:2] // it steps to the last one itself
			}
			if uris := r.URIsSet(); !slices.Equal(uris, want) {
				t.Errorf("uris set = %v, want %v", uris, want)
			}
		})
	}
}
