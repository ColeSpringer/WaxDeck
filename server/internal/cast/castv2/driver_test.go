// Driver tests live in the external test package: they exercise the
// public surface against the in-process test receiver, and the
// receiver package imports castv2 for the codec, which an internal
// test file would turn into an import cycle.
package castv2_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/cast/castv2"
	"github.com/colespringer/waxdeck/server/internal/cast/castv2/testreceiver"
	"github.com/colespringer/waxdeck/server/internal/connect"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

func newTestDriver(t *testing.T) (*testreceiver.Receiver, connect.Driver) {
	t.Helper()
	r := testreceiver.Start(t)
	group := supervise.NewGroup(nil)
	dial := r.Device().Dial(group, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	drv, err := dial(ctx)
	if err != nil {
		t.Fatalf("dialing test receiver: %v", err)
	}
	t.Cleanup(func() { drv.Close() })
	return r, drv
}

// waitEvent consumes events until one satisfies ok.
func waitEvent(t *testing.T, drv connect.Driver, what string, ok func(connect.DriverEvent) bool) connect.DriverEvent {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ev := <-drv.Events():
			if ok(ev) {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func testItems(n int) []connect.MediaItem {
	items := make([]connect.MediaItem, n)
	pids := []string{"tr-01ABC", "tr-01DEF", "tr-01GHI"}
	for i := range items {
		items[i] = connect.MediaItem{
			PID:        pids[i%len(pids)],
			URL:        "http://waxdeck.local:4420/stream/" + pids[i%len(pids)] + "?tok=abc",
			MimeType:   "audio/flac",
			Title:      "Track " + pids[i%len(pids)],
			Artist:     "Artist",
			ArtURL:     "http://waxdeck.local:4420/art/" + pids[i%len(pids)],
			DurationMS: 180_000,
		}
	}
	return items
}

func TestLoadSingle(t *testing.T) {
	r, drv := newTestDriver(t)
	items := testItems(1)
	if err := drv.Load(context.Background(), items, 0, 30_000, true); err != nil {
		t.Fatalf("Load: %v", err)
	}

	if got := r.LaunchedApp(); got != castv2.DefaultMediaReceiverApp {
		t.Errorf("launched app = %q, want %q", got, castv2.DefaultMediaReceiverApp)
	}
	loads := r.Loads()
	if len(loads) != 1 || loads[0].Queue {
		t.Fatalf("loads = %+v, want one plain LOAD", loads)
	}
	if loads[0].CurrentTimeSeconds != 30 {
		t.Errorf("load currentTime = %v, want 30", loads[0].CurrentTimeSeconds)
	}
	got := r.LoadedItems()
	if len(got) != 1 {
		t.Fatalf("loaded %d items, want 1", len(got))
	}
	want := testreceiver.LoadedItem{
		ContentID:   items[0].URL,
		ContentType: "audio/flac",
		StreamType:  "BUFFERED",
		Title:       items[0].Title,
		Artist:      "Artist",
		ArtURL:      items[0].ArtURL,
		Autoplay:    true,
	}
	if got[0] != want {
		t.Errorf("loaded item mismatch:\n got %+v\nwant %+v", got[0], want)
	}

	ev := waitEvent(t, drv, "playing event", func(ev connect.DriverEvent) bool { return ev.Playing && !ev.Unplaced })
	if ev.Index != 0 {
		t.Errorf("event index = %d, want 0 for a single load", ev.Index)
	}
	if ev.PositionMS < 30_000 {
		t.Errorf("event position = %dms, want at least 30000", ev.PositionMS)
	}
}

// A receiver takes the segments of an HLS stream for MPEG-TS unless it is
// told otherwise, and plays nothing of one whose segments are not. A file is
// not asked about.
func TestLoadSaysHowAStreamIsPacked(t *testing.T) {
	r, drv := newTestDriver(t)
	items := testItems(2)
	items[0].URL, items[0].MimeType = "http://waxdeck.local:4420/media/hls/master.m3u8?it=a", "application/vnd.apple.mpegurl"
	if err := drv.Load(context.Background(), items, 0, 0, true); err != nil {
		t.Fatal(err)
	}
	if err := drv.Load(context.Background(), items[:1], 0, 0, true); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, item := range r.LoadedItems() {
		got = append(got, item.SegmentFormat)
	}
	if want := []string{"fmp4"}; !slices.Equal(got, want) {
		t.Errorf("one stream loaded as %q, want %q", got, want)
	}
	if err := drv.Load(context.Background(), items, 0, 0, true); err != nil {
		t.Fatal(err)
	}
	got = got[:0]
	for _, item := range r.LoadedItems() {
		got = append(got, item.SegmentFormat)
	}
	if want := []string{"fmp4", ""}; !slices.Equal(got, want) {
		t.Errorf("a stream and a file loaded as %q, want %q", got, want)
	}
}

func TestLoadQueue(t *testing.T) {
	r, drv := newTestDriver(t)
	items := testItems(3)
	if err := drv.Load(context.Background(), items, 1, 5_000, true); err != nil {
		t.Fatalf("Load: %v", err)
	}

	loads := r.Loads()
	if len(loads) != 1 || !loads[0].Queue {
		t.Fatalf("loads = %+v, want one QUEUE_LOAD", loads)
	}
	rec := loads[0]
	if rec.StartIndex != 1 || rec.CurrentTimeSeconds != 5 || rec.RepeatMode != "REPEAT_OFF" {
		t.Errorf("queue load startIndex/currentTime/repeatMode = %d/%v/%q", rec.StartIndex, rec.CurrentTimeSeconds, rec.RepeatMode)
	}
	if len(rec.Items) != 3 {
		t.Fatalf("queue carried %d items, want 3", len(rec.Items))
	}
	for i, item := range rec.Items {
		if !item.Autoplay {
			t.Errorf("queue item %d autoplay = false, want true", i)
		}
	}

	ev := waitEvent(t, drv, "playing event", func(ev connect.DriverEvent) bool { return ev.Playing })
	if ev.Index != 1 {
		t.Errorf("event index = %d, want 1 (currentItemId mapped into the queue)", ev.Index)
	}
}

// TestStatusCrossingAReloadIsNotTheReloads: a device reports on what it
// plays when it likes, so a status of the media session a reload
// replaces can be on the wire as the LOAD goes out, and is read after
// it. Taken as the reload's own, it moved playback back to where the
// reload had moved it from.
func TestStatusCrossingAReloadIsNotTheReloads(t *testing.T) {
	r, drv := newTestDriver(t)
	ctx := context.Background()
	items := testItems(3)
	media := func(ev connect.DriverEvent) bool { return ev.Volume == nil }
	if err := drv.Load(ctx, items, 0, 0, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	waitEvent(t, drv, "the first load's media report", media)

	r.CrossNextLoad()
	if err := drv.Load(ctx, items, 1, 4_000, true); err != nil {
		t.Fatalf("reload: %v", err)
	}
	ev := waitEvent(t, drv, "a media report after the reload", media)
	if ev.Index != 1 || ev.PositionMS != 4_000 {
		t.Fatalf("the first media report after the reload reads item %d at %dms, want item 1 at 4000", ev.Index, ev.PositionMS)
	}
}

// TestAFailedLoadLeavesWhatPlaysReporting: a load the device refuses
// leaves the media it was playing playing, and that media's reports
// are all the session will hear about it, its end included.
func TestAFailedLoadLeavesWhatPlaysReporting(t *testing.T) {
	r, drv := newTestDriver(t)
	ctx := context.Background()
	items := testItems(2)
	if err := drv.Load(ctx, items[:1], 0, 0, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	waitEvent(t, drv, "playing event", func(ev connect.DriverEvent) bool { return ev.Playing })

	r.FailNextLoad("NOT_FOUND")
	if err := drv.Load(ctx, items[1:], 0, 0, true); err == nil {
		t.Fatal("a load the device refused succeeded")
	}
	r.Advance(5)
	r.PushStatus()
	waitEvent(t, drv, "a report on the media still playing", func(ev connect.DriverEvent) bool {
		return ev.Volume == nil && ev.Playing && ev.PositionMS >= 5_000
	})
	r.FinishCurrent()
	waitEvent(t, drv, "the media still playing finishing", func(ev connect.DriverEvent) bool { return ev.Finished })
}

// TestAReceiverKeepingItsSessionIDStillFinishes: a receiver that keeps
// the media session id across loads names the replaced session in
// every report on the new load, those it sends before its reply
// included. Dropped as the replaced session's, the new media never
// counted as played and its end never finished the load.
func TestAReceiverKeepingItsSessionIDStillFinishes(t *testing.T) {
	r, drv := newTestDriver(t)
	ctx := context.Background()
	items := testItems(2)
	r.KeepSessionID()
	if err := drv.Load(ctx, items[:1], 0, 0, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	waitEvent(t, drv, "playing event", func(ev connect.DriverEvent) bool { return ev.Playing })

	r.AnnounceNextLoad()
	if err := drv.Load(ctx, items[1:], 0, 0, true); err != nil {
		t.Fatalf("reload: %v", err)
	}
	r.FinishCurrent()
	waitEvent(t, drv, "the reload finishing", func(ev connect.DriverEvent) bool { return ev.Finished })
}

// TestStatusCrossingASeekIsNotTheSeeks: a status of the playhead a seek
// moves away from can be on the wire as the SEEK goes out. Stamped as
// current, the session took it after writing the seek's position and
// the scrubber jumped back.
func TestStatusCrossingASeekIsNotTheSeeks(t *testing.T) {
	r, drv := newTestDriver(t)
	ctx := context.Background()
	lc, ok := drv.(connect.LoadCounter)
	if !ok {
		t.Fatal("the driver does not number its loads")
	}
	media := func(ev connect.DriverEvent) bool { return ev.Volume == nil }
	if err := drv.Load(ctx, testItems(1), 0, 0, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	waitEvent(t, drv, "the load's media report", media)
	for len(drv.Events()) > 0 {
		<-drv.Events()
	}

	r.Advance(7)
	r.CrossNextSeek()
	if err := drv.SeekTo(ctx, 90_000); err != nil {
		t.Fatalf("SeekTo: %v", err)
	}
	ev := waitEvent(t, drv, "a current media report after the seek", func(ev connect.DriverEvent) bool {
		return media(ev) && ev.Load == lc.CurrentLoad()
	})
	if ev.PositionMS < 90_000 {
		t.Fatalf("the first current media report after the seek reads %dms, want the seek's 90000", ev.PositionMS)
	}
}

// waitCurrent waits, well inside the status poll's interval, for a media
// report stamped with the current load that satisfies ok: what the
// reply to a command says, not what the next poll would.
func waitCurrent(t *testing.T, drv connect.Driver, what string, ok func(connect.DriverEvent) bool) {
	t.Helper()
	lc := drv.(connect.LoadCounter)
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-drv.Events():
			if ev.Volume == nil && ev.Load == lc.CurrentLoad() && ok(ev) {
				return
			}
		case <-deadline:
			t.Fatalf("no current report of %s before the next poll", what)
		}
	}
}

// TestALoadReportsFromItsReply: a receiver that answers a LOAD and
// broadcasts nothing has said what it plays in the reply alone.
func TestALoadReportsFromItsReply(t *testing.T) {
	_, drv := newTestDriver(t)
	if err := drv.Load(context.Background(), testItems(1), 0, 30_000, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	waitCurrent(t, drv, "the load playing", func(ev connect.DriverEvent) bool {
		return ev.Playing && ev.PositionMS >= 30_000
	})
}

// TestASeekKeepsThePauseItFound: scrubbing a paused receiver moves it and
// starts nothing, which one that broadcasts nothing says in the reply
// alone.
func TestASeekKeepsThePauseItFound(t *testing.T) {
	r, drv := newTestDriver(t)
	ctx := context.Background()
	if err := drv.Load(ctx, testItems(1), 0, 0, false); err != nil {
		t.Fatalf("Load: %v", err)
	}
	waitCurrent(t, drv, "the load paused", func(ev connect.DriverEvent) bool { return !ev.Playing })
	if err := drv.SeekTo(ctx, 90_000); err != nil {
		t.Fatalf("SeekTo: %v", err)
	}
	waitCurrent(t, drv, "the seek", func(ev connect.DriverEvent) bool { return ev.PositionMS >= 90_000 })
	if got := r.PlayerState(); got != "PAUSED" {
		t.Errorf("player state after the seek = %q, want PAUSED still", got)
	}
}

func TestLoadQueuePausedPausesAfterStart(t *testing.T) {
	r, drv := newTestDriver(t)
	if err := drv.Load(context.Background(), testItems(2), 0, 0, false); err != nil {
		t.Fatalf("Load: %v", err)
	}
	// QUEUE_LOAD has no autoplay knob, so the driver pauses right
	// after the receiver starts.
	if !slices.Contains(r.Actions(), "PAUSE") {
		t.Errorf("actions = %v, want a PAUSE after QUEUE_LOAD", r.Actions())
	}
	if got := r.PlayerState(); got != "PAUSED" {
		t.Errorf("player state = %q, want PAUSED", got)
	}
}

func TestVerbsReachReceiver(t *testing.T) {
	r, drv := newTestDriver(t)
	ctx := context.Background()
	if err := drv.Load(ctx, testItems(1), 0, 0, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := drv.Pause(ctx); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if got := r.PlayerState(); got != "PAUSED" {
		t.Errorf("after Pause, player state = %q", got)
	}
	if err := drv.Play(ctx); err != nil {
		t.Fatalf("Play: %v", err)
	}
	if err := drv.SeekTo(ctx, 90_000); err != nil {
		t.Fatalf("SeekTo: %v", err)
	}
	if got := r.LastSeekSeconds(); got != 90 {
		t.Errorf("seek target = %v seconds, want 90", got)
	}
	if err := drv.SetVolume(ctx, 0.5); err != nil {
		t.Fatalf("SetVolume: %v", err)
	}
	if got := r.VolumeLevel(); got != 0.5 {
		t.Errorf("volume = %v, want 0.5", got)
	}
	if err := drv.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := r.PlayerState(); got != "IDLE" {
		t.Errorf("after Stop, player state = %q", got)
	}
	actions := r.Actions()
	for _, want := range []string{"LOAD", "PAUSE", "PLAY", "SEEK", "SET_VOLUME", "STOP"} {
		if !slices.Contains(actions, want) {
			t.Errorf("actions = %v, missing %s", actions, want)
		}
	}
}

func TestVolumeEventFromReceiverStatus(t *testing.T) {
	_, drv := newTestDriver(t)
	ctx := context.Background()
	if err := drv.Load(ctx, testItems(1), 0, 0, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := drv.SetVolume(ctx, 0.25); err != nil {
		t.Fatalf("SetVolume: %v", err)
	}
	ev := waitEvent(t, drv, "volume event", func(ev connect.DriverEvent) bool {
		return ev.Volume != nil && *ev.Volume == 0.25
	})
	if ev.Fatal || ev.Finished {
		t.Errorf("volume event carried fatal/finished: %+v", ev)
	}
	// The receiver says nothing of where playback is by it, and what the
	// last poll said can be seconds old.
	if !ev.Playing || !ev.Unplaced || ev.PositionMS != 0 {
		t.Errorf("the volume reads %+v, want playing on with no place", ev)
	}
}

func TestVerbsWithoutLoadFail(t *testing.T) {
	_, drv := newTestDriver(t)
	ctx := context.Background()
	if err := drv.Play(ctx); err == nil {
		t.Error("Play before Load succeeded, want an error")
	}
	if err := drv.SeekTo(ctx, 1000); err == nil {
		t.Error("SeekTo before Load succeeded, want an error")
	}
}

func TestSetRateFails(t *testing.T) {
	_, drv := newTestDriver(t)
	if err := drv.SetRate(context.Background(), 1.5); err == nil {
		t.Fatal("SetRate succeeded, want an error: cast receivers play at fixed rate")
	}
}

func TestPositionsFollowMockClock(t *testing.T) {
	r, drv := newTestDriver(t)
	if err := drv.Load(context.Background(), testItems(1), 0, 30_000, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	waitEvent(t, drv, "playing event", func(ev connect.DriverEvent) bool { return ev.Playing })

	r.Advance(7)
	r.PushStatus()
	waitEvent(t, drv, "advanced position", func(ev connect.DriverEvent) bool {
		return ev.Playing && ev.PositionMS >= 37_000
	})
}

func TestFinishedEvent(t *testing.T) {
	r, drv := newTestDriver(t)
	if err := drv.Load(context.Background(), testItems(1), 0, 0, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	waitEvent(t, drv, "playing event", func(ev connect.DriverEvent) bool { return ev.Playing })

	r.FinishCurrent()
	ev := waitEvent(t, drv, "finished event", func(ev connect.DriverEvent) bool { return ev.Finished })
	if ev.Playing {
		t.Error("finished event still claims playing")
	}
}

func TestConnectionDeathIsFatal(t *testing.T) {
	r, drv := newTestDriver(t)
	if err := drv.Load(context.Background(), testItems(1), 0, 0, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	waitEvent(t, drv, "playing event", func(ev connect.DriverEvent) bool { return ev.Playing })

	r.Close()
	ev := waitEvent(t, drv, "fatal event", func(ev connect.DriverEvent) bool { return ev.Fatal })
	if ev.Err == nil {
		t.Error("fatal event carries no error")
	}
}

func TestCloseSendsNoStop(t *testing.T) {
	r, drv := newTestDriver(t)
	if err := drv.Load(context.Background(), testItems(1), 0, 0, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := drv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Close is teardown, not a verb: the receiver keeps playing.
	if slices.Contains(r.Actions(), "STOP") {
		t.Errorf("actions = %v, Close must not STOP", r.Actions())
	}
	if got := r.PlayerState(); got != "PLAYING" {
		t.Errorf("player state after Close = %q, want PLAYING", got)
	}
}

// TestAStoppedReceiverHoldsNoPlayback: a receiver stopped by voice or by
// another app goes idle at zero, and one whose app was closed says only
// that nothing runs. Neither is a position, and nor is anything the
// driver says after it, a volume report included.
func TestAStoppedReceiverHoldsNoPlayback(t *testing.T) {
	for name, stop := range map[string]func(*testreceiver.Receiver){
		"stopped by voice":   func(r *testreceiver.Receiver) { r.StopCurrent("CANCELLED") },
		"another app's load": func(r *testreceiver.Receiver) { r.StopCurrent("INTERRUPTED") },
		"finished":           func(r *testreceiver.Receiver) { r.FinishCurrent() },
		"its app was closed": func(r *testreceiver.Receiver) { r.QuitApp() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, drv := newTestDriver(t)
			ctx := context.Background()
			if err := drv.Load(ctx, testItems(1), 0, 30_000, true); err != nil {
				t.Fatalf("Load: %v", err)
			}
			waitEvent(t, drv, "playing event", func(ev connect.DriverEvent) bool { return ev.Playing && !ev.Idle })
			stop(r)
			ev := waitEvent(t, drv, "the stop", func(ev connect.DriverEvent) bool { return !ev.Playing })
			if !ev.Idle || ev.Finished != (name == "finished") {
				t.Errorf("the stop reads %+v, want an idle device", ev)
			}
			if err := drv.SetVolume(ctx, 0.25); err != nil {
				t.Fatalf("SetVolume: %v", err)
			}
			ev = waitEvent(t, drv, "the volume", func(ev connect.DriverEvent) bool { return ev.Volume != nil && *ev.Volume == 0.25 })
			if ev.Playing || !ev.Idle {
				t.Errorf("the volume after the stop reads %+v, want an idle device", ev)
			}

			// Loaded again, it holds playback again, its app started anew
			// where it was closed.
			if err := drv.Load(ctx, testItems(1), 0, 60_000, true); err != nil {
				t.Fatalf("Load after the stop: %v", err)
			}
			waitCurrent(t, drv, "playing again", func(ev connect.DriverEvent) bool {
				return ev.Playing && !ev.Idle && ev.PositionMS >= 60_000
			})
		})
	}
}

// TestAnotherSendersMediaIsNotTheLoads: Home Assistant speaks through the
// default receiver a load plays on, or plays its own music there. That is
// another media session, whose place, end and transport are not this
// load's, and the next load takes the receiver back.
func TestAnotherSendersMediaIsNotTheLoads(t *testing.T) {
	const announcement = "http://homeassistant.local:8123/api/tts_proxy/a.mp3"
	for name, load := range map[string]func(*testreceiver.Receiver){
		"playing": func(*testreceiver.Receiver) {},
		// A reply naming no session leaves it to the status after it.
		"answered bare": func(r *testreceiver.Receiver) { r.AnswerNextLoadBare() },
	} {
		for _, paused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, paused %v", name, paused), func(t *testing.T) {
				t.Parallel()
				r, drv := newTestDriver(t)
				ctx := context.Background()
				load(r)
				if err := drv.Load(ctx, testItems(2), 1, 30_000, true); err != nil {
					t.Fatalf("Load: %v", err)
				}
				r.PushStatus()
				waitEvent(t, drv, "playing event", func(ev connect.DriverEvent) bool { return ev.Playing })
				if paused {
					if err := drv.Pause(ctx); err != nil {
						t.Fatalf("Pause: %v", err)
					}
				}
				// Behind every report the load has made so far.
				if err := drv.SetVolume(ctx, 0.75); err != nil {
					t.Fatalf("SetVolume: %v", err)
				}
				waitEvent(t, drv, "the volume", func(ev connect.DriverEvent) bool {
					return ev.Volume != nil && *ev.Volume == 0.75 && ev.Playing != paused
				})

				r.LoadFromElsewhere(announcement, 2)
				check := func(when string) {
					t.Helper()
					ev := waitEvent(t, drv, when, func(connect.DriverEvent) bool { return true })
					if ev.Playing || !ev.Idle || ev.Finished || ev.Index != 1 {
						t.Fatalf("%s reads %+v, want an idle device on item 1", when, ev)
					}
				}
				check("the announcement")
				if err := drv.Stop(ctx); err == nil || r.PlayerState() != "PLAYING" {
					t.Errorf("a stop of this load: %v, and the announcement is %s; want it refused", err, r.PlayerState())
				}
				if err := drv.SetVolume(ctx, 0.25); err != nil {
					t.Fatalf("SetVolume: %v", err)
				}
				check("the volume meanwhile")
				r.FinishCurrent()
				check("the end of the announcement")

				// Its last status is on the wire as the load goes out.
				r.LoadFromElsewhere(announcement, 2)
				check("another announcement")
				r.CrossNextLoad()
				if err := drv.Load(ctx, testItems(2), 1, 30_000, true); err != nil {
					t.Fatalf("Load over it: %v", err)
				}
				lc := drv.(connect.LoadCounter)
				ev := waitEvent(t, drv, "the new load", func(ev connect.DriverEvent) bool { return ev.Load == lc.CurrentLoad() })
				if !ev.Playing || ev.Idle || ev.PositionMS != 30_000 {
					t.Errorf("the new load first reads %+v, want it playing at 30 seconds", ev)
				}
			})
		}
	}
}

// TestAReceiverLoadingItsNextItemIsNotDone: between two items of a queue
// a receiver is IDLE, the last one FINISHED, and says beside that what it
// is loading. The queue is neither over nor stopped.
func TestAReceiverLoadingItsNextItemIsNotDone(t *testing.T) {
	for _, named := range []bool{true, false} {
		t.Run(fmt.Sprintf("named %v", named), func(t *testing.T) {
			t.Parallel()
			r, drv := newTestDriver(t)
			if err := drv.Load(context.Background(), testItems(2), 0, 30_000, true); err != nil {
				t.Fatalf("Load: %v", err)
			}
			if err := drv.SetVolume(context.Background(), 0.75); err != nil {
				t.Fatalf("SetVolume: %v", err)
			}
			waitEvent(t, drv, "the volume", func(ev connect.DriverEvent) bool { return ev.Volume != nil && *ev.Volume == 0.75 })
			r.LoadNext(named)
			ev := waitEvent(t, drv, "the load of the next item", func(connect.DriverEvent) bool { return true })
			if !ev.Playing || ev.Idle || ev.Finished || !ev.Unplaced || ev.Index != 0 {
				t.Errorf("the load of the next item reads %+v, want playing on with no place", ev)
			}
			r.StartNext()
			ev = waitEvent(t, drv, "the next item", func(connect.DriverEvent) bool { return true })
			if !ev.Playing || ev.Unplaced || ev.Index != 1 {
				t.Errorf("the next item reads %+v, want it playing", ev)
			}
			r.FinishCurrent()
			waitEvent(t, drv, "the end", func(ev connect.DriverEvent) bool { return ev.Finished && ev.Idle })
		})
	}
}

// TestAStopAfterARefusedLoadStopsWhatPlays: a driver whose load was
// refused has no media session of its own, and is what is left to stop the
// media an earlier one started.
func TestAStopAfterARefusedLoadStopsWhatPlays(t *testing.T) {
	r, first := newTestDriver(t)
	ctx := context.Background()
	if err := first.Load(ctx, testItems(1), 0, 0, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	first.Close()
	next, err := r.Device().Dial(supervise.NewGroup(nil), nil)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { next.Close() })
	r.FailNextLoad("NOT_FOUND")
	if err := next.Load(ctx, testItems(1), 0, 0, true); err == nil {
		t.Fatal("a load the device refused succeeded")
	}
	if got := r.PlayerState(); got != "PLAYING" {
		t.Fatalf("player state after the refusal = %q, want PLAYING", got)
	}
	if err := next.Stop(ctx); err != nil {
		t.Errorf("Stop: %v", err)
	}
	if got := r.PlayerState(); got != "IDLE" {
		t.Errorf("player state after Stop = %q, want IDLE", got)
	}
}

// TestAStopComesAfterALoadUnderWay: Next and then Stop, while the receiver
// is still opening the media. Overtaken, the load would play on with its
// session over: the stop names a media session the load replaces.
func TestAStopComesAfterALoadUnderWay(t *testing.T) {
	r, drv := newTestDriver(t)
	ctx := context.Background()
	if err := drv.Load(ctx, testItems(1), 0, 0, true); err != nil {
		t.Fatalf("Load: %v", err)
	}
	opening := make(chan struct{}, 1)
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		opening <- struct{}{}
		time.Sleep(60 * time.Millisecond)
	}))
	t.Cleanup(slow.Close)
	r.FetchMedia()
	loaded := make(chan error, 1)
	go func() {
		loaded <- drv.Load(ctx, []connect.MediaItem{{URL: slow.URL, MimeType: "audio/mpeg"}}, 0, 0, true)
	}()
	<-opening
	if err := drv.Stop(ctx); err != nil {
		t.Errorf("Stop: %v", err)
	}
	drv.Close()
	if err := <-loaded; err != nil {
		t.Errorf("Load: %v", err)
	}
	if got := r.PlayerState(); got != "IDLE" {
		t.Errorf("with the session over the receiver is %s, want it stopped", got)
	}
}
