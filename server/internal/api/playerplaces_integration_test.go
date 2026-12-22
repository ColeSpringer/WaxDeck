package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/cast/castv2/testreceiver"
	"github.com/colespringer/waxdeck/server/internal/cast/dlna"
	"github.com/colespringer/waxdeck/server/internal/cast/dlna/testrenderer"
	"github.com/colespringer/waxdeck/server/internal/connect"
)

// scriptedDriver is an endpoint that takes everything and reports only
// what the test says.
type scriptedDriver struct {
	started chan int64 // the position of each load, in its item
}

func (d *scriptedDriver) Load(_ context.Context, _ []connect.MediaItem, _ int, positionMS int64, _ bool) error {
	d.started <- positionMS
	return nil
}
func (d *scriptedDriver) Play(context.Context) error               { return nil }
func (d *scriptedDriver) Pause(context.Context) error              { return nil }
func (d *scriptedDriver) Stop(context.Context) error               { return nil }
func (d *scriptedDriver) SeekTo(context.Context, int64) error      { return nil }
func (d *scriptedDriver) SetVolume(context.Context, float64) error { return nil }
func (d *scriptedDriver) SetRate(context.Context, float64) error   { return nil }
func (d *scriptedDriver) Events() <-chan connect.DriverEvent       { return nil }
func (d *scriptedDriver) Close() error                             { return nil }
func (d *scriptedDriver) CurrentLoad() uint64                      { return 0 }

// The places a speaker leaves behind are the listener's own, as the
// server keeps them: a short track has none, a glance at an episode or a
// long set moves nothing, half a minute does, and one played out is
// finished.
func TestASpeakerKeepsTheListenersPlaces(t *testing.T) {
	t.Parallel()
	h := newPodcastHarness(t)
	if _, err := fixtures.GenerateLong(h.library, "The Long Set", 40*time.Minute); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	var song, set string
	for _, it := range h.items(t, "?mediaType=music&limit=100").Items {
		switch it.Title {
		case "The Long Set":
			set = it.Pid
		case "Delta Song": // three and a half seconds
			song = it.Pid
		}
	}
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd"><channel><title>Half Hour</title>
<item><title>One</title><guid>half-hour-1</guid><enclosure url="http://%s/one.mp3" type="audio/mpeg" length="1"/><itunes:duration>1800</itunes:duration></item></channel></rss>`, r.Host)
	}))
	t.Cleanup(feed.Close)
	show := decode[Subscription](t, h.postJSON(t, "/api/v1/podcasts", map[string]any{"url": feed.URL + "/feed.xml"})).Show.Pid
	eps := decode[EpisodePage](t, get(t, h.ts, "/api/v1/podcasts/"+show+"/episodes", h.token)).Items
	if song == "" || set == "" || len(eps) != 1 {
		t.Fatalf("song %q, set %q, episodes %+v", song, set, eps)
	}
	episode := eps[0].Pid
	const place, end = int64(300_000), int64(1_800_000)
	putPlayState(t, h, episode, place)
	state := func(pid string) PlayState {
		t.Helper()
		return decode[PlayState](t, get(t, h.ts, "/api/v1/items/"+pid+"/play-state", h.token))
	}

	driver := &scriptedDriver{started: make(chan int64, 8)}
	gate := &reportGate{Driver: driver, out: make(chan connect.DriverEvent)}
	ep, err := h.connect.EndpointOnline(context.Background(), "cast", "cast-places", "Kitchen speaker", "192.0.2.50:8009", true, false,
		func(context.Context) (connect.Driver, error) { return gate, nil })
	if err != nil {
		t.Fatal(err)
	}
	start := func(at int64, pids ...string) (id string) {
		t.Helper()
		var sess struct{ Id string }
		pPost(t, h, "/api/v1/player/sessions", h.token, map[string]any{"endpointId": ep.ID, "itemPids": pids, "positionMs": at}, http.StatusCreated, &sess)
		<-driver.started
		return sess.Id
	}
	// The device's clock runs ahead of the server's by what the test has
	// it play.
	clock := time.Now()
	plays := func(index int, from, ms int64) {
		t.Helper()
		gate.deliver(t, connect.DriverEvent{At: clock, Playing: true, Index: index, PositionMS: from})
		clock = clock.Add(time.Duration(ms) * time.Millisecond)
		gate.deliver(t, connect.DriverEvent{At: clock, Playing: true, Index: index, PositionMS: from + ms})
	}
	controller := dialWS(t, h, h.token)
	skip := func(id, verb string) (startedAt int64) {
		t.Helper()
		controller.send(map[string]any{"type": "cmd", "id": "s", "sessionId": id, "verb": verb})
		controller.expect("ack")
		return <-driver.started
	}

	id := start(0, song, episode, set)
	plays(0, 0, 2000)
	if at := skip(id, "next"); at != place {
		t.Errorf("the skip onto the episode started at %d, want its own place", at)
	}
	if st := state(song); st.PositionMs != 0 {
		t.Errorf("the song left part way = %+v, want no place", st)
	}
	if st := state(episode); st.PositionMs != place {
		t.Errorf("the episode skipped onto = %+v, want its place untouched", st)
	}
	plays(1, place, 5000)
	if at := skip(id, "next"); at != 0 {
		t.Errorf("the untouched set started at %d", at)
	}
	if st := state(episode); st.PositionMs != place {
		t.Errorf("the episode after five seconds = %+v, want the place it had", st)
	}
	plays(2, 0, 40_000)
	if at := skip(id, "previous"); at != place {
		t.Errorf("the skip back started at %d, want the episode's place", at)
	}
	if st := state(set); st.PositionMs != 40_000 || st.Finished {
		t.Errorf("the set after 40 seconds = %+v, want it where it stood", st)
	}
	plays(1, place, 31_000)
	if at := skip(id, "next"); at != 40_000 {
		t.Errorf("the set started again at %d, want 40000", at)
	}
	if st := state(episode); st.PositionMs != place+31_000 || st.Played {
		t.Errorf("the episode after 31 seconds = %+v, want it where it stood", st)
	}

	// Its last minute, to the end of the queue.
	start(end-60_000, episode)
	plays(0, end-60_000, 59_000)
	clock = clock.Add(time.Second)
	gate.deliver(t, connect.DriverEvent{At: clock, Index: 0, Finished: true})
	if st := state(episode); !st.Finished || !st.Played || st.PlayCount != 1 || st.PositionMs != end {
		t.Errorf("the episode played out = %+v, want it finished once", st)
	}

	// Paused by a renderer that then stopped, and finished on the phone:
	// the speaker's place is no longer the listener's when it ends.
	id = start(1_200_000, set)
	plays(0, 1_200_000, 40_000)
	gate.deliver(t, connect.DriverEvent{At: clock, Playing: false, PositionMS: 1_240_000})
	gate.deliver(t, connect.DriverEvent{At: clock, Idle: true})
	if st := state(set); st.PositionMs != 1_240_000 {
		t.Errorf("the set after its speaker stopped = %+v, want it where it stood", st)
	}
	wantStatus(t, h.putJSON(t, "/api/v1/items/"+set+"/played", map[string]any{"played": true, "finished": true, "positionMs": 0}), 200, "finishing it on the phone")
	gate.deliver(t, connect.DriverEvent{At: clock, Idle: true})
	req, err := http.NewRequest(http.MethodDelete, h.ts.URL+"/api/v1/player/sessions/"+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, resp, http.StatusNoContent, "ending the session")
	time.Sleep(100 * time.Millisecond)
	if st := state(set); !st.Finished || st.PositionMs != 0 {
		t.Errorf("the set finished on the phone = %+v, want it finished with no place", st)
	}
}

// A second queue put on a speaker that plays a long set takes nothing of
// the first one's: not its place, though every sender hears of the new
// media, and not the renderer, which the first would drive on to its own
// next item. The devices here say nothing that tells the two apart.
func TestASecondQueueOnABusySpeakerLeavesThePlace(t *testing.T) {
	t.Parallel()
	const place = int64(1_200_000)
	for _, kind := range []string{"dlna", "cast"} {
		for _, how := range []string{"create", "transfer"} {
			t.Run(kind+", "+how, func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)
				if _, err := fixtures.GenerateLong(h.library, "The Long Set", 40*time.Minute); err != nil {
					t.Fatal(err)
				}
				h.rescanAndWait(t)
				var songs []string
				var set string
				for _, it := range h.items(t, "?mediaType=music&limit=100").Items {
					if it.Title == "The Long Set" {
						set = it.Pid
					} else {
						songs = append(songs, it.Pid)
					}
				}
				if set == "" || len(songs) < 2 {
					t.Fatalf("set %q, songs %v", set, songs)
				}
				online := func(kind, key, address string, dial connect.DialFunc) string {
					t.Helper()
					ep, err := h.connect.EndpointOnline(context.Background(), kind, key, key, address, true, false, dial)
					if err != nil {
						t.Fatal(err)
					}
					return ep.ID
				}
				var kitchen string
				first := []string{set}
				var before, after func()
				if kind == "dlna" {
					rend := testrenderer.Start(t)
					rend.NameURIs(func(string) string { return "" })
					kitchen = online("dlna", "kitchen", rend.Location(), dlna.Device{Location: rend.Location()}.Dial(h.group, nil))
					first = append(first, songs[0])
					before = func() { rend.PlayTakes(1500 * time.Millisecond) }
					after = func() {
						if uris := rend.URIsSet(); len(uris) != 2 {
							t.Errorf("uris set = %v, want each queue's first alone", uris)
						}
					}
				} else {
					recv := testreceiver.Start(t)
					recv.KeepSessionID()
					dev := recv.Device()
					kitchen = online("cast", dev.Key(), recv.Addr(), dev.Dial(h.group, nil))
					before, after = recv.AnnounceNextLoad, func() {}
				}
				start := func(endpoint string, at int64, pids ...string) (id string) {
					t.Helper()
					var sess struct{ Id string }
					pPost(t, h, "/api/v1/player/sessions", h.token, map[string]any{"endpointId": endpoint, "itemPids": pids, "positionMs": at}, http.StatusCreated, &sess)
					return sess.Id
				}
				state := func() PlayState {
					t.Helper()
					return decode[PlayState](t, get(t, h.ts, "/api/v1/items/"+set+"/play-state", h.token))
				}
				start(kitchen, place, first...)
				time.Sleep(1200 * time.Millisecond) // a poll of the renderer
				if how == "create" {
					before()
					start(kitchen, 0, songs[1])
				} else {
					den := online("cast", "den", "192.0.2.51:8009", func(context.Context) (connect.Driver, error) {
						return &scriptedDriver{started: make(chan int64, 8)}, nil
					})
					id := start(den, 0, songs[1])
					before()
					var moved struct{ Id string }
					pPost(t, h, "/api/v1/player/sessions/"+id+"/transfer", h.token, map[string]any{"endpointId": kitchen}, http.StatusOK, &moved)
				}
				time.Sleep(200 * time.Millisecond) // the first session's teardown
				if st := state(); st.PositionMs < place || st.PositionMs > place+10_000 {
					t.Errorf("the set stands at %d, want it where it was at %d", st.PositionMs, place)
				}
				after()
			})
		}
	}
}
