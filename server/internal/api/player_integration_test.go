package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/cast/castv2/testreceiver"
	"github.com/colespringer/waxdeck/server/internal/cast/dlna"
	"github.com/colespringer/waxdeck/server/internal/cast/dlna/testrenderer"
	"github.com/colespringer/waxdeck/server/internal/connect"
	"github.com/colespringer/waxdeck/server/internal/service"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// wsClient is a test-side command-bus client: one socket, a reader
// pump, and typed expectations.
type wsClient struct {
	t    *testing.T
	conn *websocket.Conn
	recv chan map[string]any
	// status is the close status the socket ended with, set before recv
	// closes.
	status websocket.StatusCode
	// closing is set before cleanup closes the socket, so a reply that
	// fails after that is not a failure.
	closing atomic.Bool
	// answerers are the goroutines answering routed commands; cleanup
	// joins them before the test ends.
	answerers sync.WaitGroup
}

func dialWS(t *testing.T, h *harness, token string, topics ...string) *wsClient {
	t.Helper()
	return dialWSAsked(t, h, token, nil, topics...)
}

// dialWSAsked is dialWS for a client that runs asked, where given, as each
// of the server's pings arrives and before it answers it.
func dialWSAsked(t *testing.T, h *harness, token string, asked func(*websocket.Conn), topics ...string) *wsClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	wsURL := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/v1/ws"
	var conn *websocket.Conn
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}},
		OnPingReceived: func(context.Context, []byte) bool {
			if asked != nil {
				asked(conn)
			}
			return true
		},
	})
	if err != nil {
		t.Fatalf("dialing ws: %v", err)
	}
	sub := map[string]any{}
	if len(topics) > 0 {
		sub["topics"] = topics
	}
	data, _ := json.Marshal(sub)
	if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatalf("subscribing: %v", err)
	}
	c := &wsClient{t: t, conn: conn, recv: make(chan map[string]any, 64)}
	t.Cleanup(func() {
		c.closing.Store(true)
		conn.Close(websocket.StatusNormalClosure, "")
		c.answerers.Wait()
	})
	// Nothing acks a subscribe frame, and the hub wakes only the sockets
	// it has registered, so a caller that acted now could lose its
	// invalidation. Frames are dispatched in order once the socket is
	// registered, so the ping's answer is proof: a pong, or an error
	// frame from a server with no command bus. Frames ahead of it are
	// kept.
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`)); err != nil {
		t.Fatalf("ws ping: %v", err)
	}
	for registered := false; !registered; {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			// A socket the server closed instead (its session ended) is
			// the caller's to judge.
			if c.status = websocket.CloseStatus(err); c.status == -1 {
				t.Fatalf("waiting for the subscription to register: %v", err)
			}
			close(c.recv)
			return c
		}
		frame := c.decode(msg)
		switch {
		case frame == nil:
		case frame["type"] == "pong", frame["type"] == "error":
			registered = true
		default:
			// Nothing drains recv yet, so a full one fails rather than
			// blocks.
			select {
			case c.recv <- frame:
			default:
				t.Fatalf("more than %d frames arrived ahead of the ping's answer", cap(c.recv))
			}
		}
	}
	go func() {
		for {
			_, msg, err := conn.Read(context.Background())
			if err != nil {
				c.status = websocket.CloseStatus(err)
				close(c.recv)
				return
			}
			if frame := c.decode(msg); frame != nil {
				c.recv <- frame
			}
		}
	}()
	return c
}

// decode reads one frame, failing the test on one that is not JSON.
func (c *wsClient) decode(msg []byte) map[string]any {
	var frame map[string]any
	if err := json.Unmarshal(msg, &frame); err != nil {
		c.t.Errorf("frame %s: %v", msg, err)
		return nil
	}
	return frame
}

func (c *wsClient) write(v map[string]any) error {
	data, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.conn.Write(ctx, websocket.MessageText, data)
}

func (c *wsClient) send(v map[string]any) {
	c.t.Helper()
	if err := c.write(v); err != nil {
		c.t.Fatalf("ws write: %v", err)
	}
}

// reply is send for an answering goroutine, which may not stop the
// test: a failed write is an error unless cleanup is closing the socket.
func (c *wsClient) reply(v map[string]any) {
	c.t.Helper()
	if err := c.write(v); err != nil && !c.closing.Load() {
		c.t.Errorf("ws write: %v", err)
	}
}

// closedWith waits for the socket to close and answers the status it
// closed with, discarding frames on the way.
func (c *wsClient) closedWith(within time.Duration) websocket.StatusCode {
	c.t.Helper()
	deadline := time.After(within)
	for {
		select {
		case _, ok := <-c.recv:
			if !ok {
				return c.status
			}
		case <-deadline:
			c.t.Fatalf("the socket is still open after %v", within)
			return 0
		}
	}
}

// stillOpen reports whether the socket stays open for the whole window.
func (c *wsClient) stillOpen(window time.Duration) bool {
	c.t.Helper()
	deadline := time.After(window)
	for {
		select {
		case _, ok := <-c.recv:
			if !ok {
				return false
			}
		case <-deadline:
			return true
		}
	}
}

// expect waits for the next frame of the given type, discarding
// others (invalidations interleave freely).
func (c *wsClient) expect(frameType string) map[string]any {
	c.t.Helper()
	return c.expectWhere(frameType, func(f map[string]any) bool { return f["type"] == frameType })
}

// expectInvalidate waits for an invalidation of topic. Those of other
// topics may come first: ordering across topics is not contractual.
func (c *wsClient) expectInvalidate(topic string) {
	c.t.Helper()
	c.expectWhere("invalidate/"+topic, func(f map[string]any) bool {
		return f["type"] == "invalidate" && f["topic"] == topic
	})
}

// expectWhere waits for the next frame wanted takes, discarding others.
func (c *wsClient) expectWhere(what string, wanted func(map[string]any) bool) map[string]any {
	c.t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case f, ok := <-c.recv:
			if !ok {
				c.t.Fatalf("socket closed waiting for %s", what)
			}
			if wanted(f) {
				return f
			}
		case <-deadline:
			c.t.Fatalf("no %s frame arrived", what)
		}
	}
}

// register declares the connection a controllable endpoint and returns
// its endpoint id.
func (c *wsClient) register(name string) string {
	c.t.Helper()
	c.send(map[string]any{"type": "register-endpoint", "id": "r1", "name": name, "volumeControl": true, "rateControl": true})
	ack := c.expect("ack")
	id, _ := ack["endpointId"].(string)
	if id == "" {
		c.t.Fatalf("registration ack without endpointId: %v", ack)
	}
	return id
}

// pump answers routed endpoint commands like a real player client:
// acks every command and reports the implied state.
func (c *wsClient) pumpEndpoint(t *testing.T, state *endpointState) {
	t.Helper()
	c.answerers.Go(func() {
		for f := range c.recv {
			if f["type"] != "endpoint-cmd" {
				continue
			}
			id, _ := f["id"].(string)
			verb, _ := f["verb"].(string)
			state.mu(func() {
				switch verb {
				case "load":
					state.pids = stringSlice(f["itemPids"])
					state.index = intField(f, "index")
					state.positionMS = int64Field(f, "positionMs")
					state.playing = boolField(f, "play")
					state.loads++
				case "play":
					state.playing = true
				case "pause", "stop":
					state.playing = false
				case "seek":
					state.positionMS = int64Field(f, "positionMs")
				case "set-volume":
					state.volume = floatField(f, "volume")
				case "set-rate":
					state.rate = floatField(f, "rate")
				}
			})
			c.reply(map[string]any{"type": "cmd-result", "id": id, "ok": true})
			// The report is what updates the mirror.
			rep := map[string]any{
				"type": "session-report", "playing": state.playing,
				"positionMs": state.positionMS, "index": state.index,
			}
			if verb == "load" {
				rep["itemPids"] = state.pids
				rep["queueVersion"] = 1
				if src, ok := f["source"]; ok {
					rep["source"] = src
				}
			}
			c.reply(rep)
		}
	})
}

// pumpRefusing answers routed endpoint commands the way a client that
// cannot do what was asked does: `ok: false` carrying a code and a
// message of its own. `load` is acked when ackLoad is set, so a
// session exists for the refusals that follow.
func (c *wsClient) pumpRefusing(t *testing.T, ackLoad bool, code, message string) {
	t.Helper()
	c.answerers.Go(func() {
		for f := range c.recv {
			if f["type"] != "endpoint-cmd" {
				continue
			}
			id, _ := f["id"].(string)
			if ackLoad && f["verb"] == "load" {
				c.reply(map[string]any{"type": "cmd-result", "id": id, "ok": true})
				continue
			}
			c.reply(map[string]any{
				"type": "cmd-result", "id": id, "ok": false,
				"code": code, "message": message,
			})
		}
	})
}

type endpointState struct {
	lock       chan struct{}
	pids       []string
	index      int
	positionMS int64
	playing    bool
	volume     float64
	rate       float64
	loads      int
}

func newEndpointState() *endpointState {
	s := &endpointState{lock: make(chan struct{}, 1)}
	s.lock <- struct{}{}
	return s
}

func (s *endpointState) mu(fn func()) {
	<-s.lock
	defer func() { s.lock <- struct{}{} }()
	fn()
}

func stringSlice(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func intField(f map[string]any, k string) int {
	n, _ := f[k].(float64)
	return int(n)
}

func int64Field(f map[string]any, k string) int64 {
	n, _ := f[k].(float64)
	return int64(n)
}

func floatField(f map[string]any, k string) float64 {
	n, _ := f[k].(float64)
	return n
}

func boolField(f map[string]any, k string) bool {
	b, _ := f[k].(bool)
	return b
}

// TestConnectPlayOnClientEndpointAndRelay is the heart of the slice: a
// controller starts playback on another signed-in client, then relays
// seek and volume to it over the command bus.
func TestConnectPlayOnClientEndpointAndRelay(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	pidA := items.Items[0].Pid
	pidB := items.Items[1].Pid

	// Two device sessions for the same account: the player client and
	// the controller.
	playerToken := loginAs(t, h.ts, "admin", testPassword).Token
	controllerToken := loginAs(t, h.ts, "admin", testPassword).Token

	player := dialWS(t, h, playerToken)
	endpointID := player.register("Kitchen laptop")
	st := newEndpointState()
	player.pumpEndpoint(t, st)

	controller := dialWS(t, h, controllerToken)

	// The endpoint lists for its owner.
	var eps struct {
		Endpoints []struct {
			Id, Kind, Name string
			Online, Mine   bool
		}
	}
	pGet(t, h, "/api/v1/player/endpoints", controllerToken, &eps)
	found := false
	for _, ep := range eps.Endpoints {
		if ep.Id == endpointID {
			found = true
			if ep.Kind != "client" || !ep.Mine || !ep.Online {
				t.Fatalf("endpoint shape %+v", ep)
			}
		}
	}
	if !found {
		t.Fatalf("registered endpoint missing from %+v", eps)
	}

	// Play on it.
	var sess struct {
		Id, EndpointId, Authority string
		Playing                   bool
		Entries                   []struct{ Pid, Title string }
	}
	pPost(t, h, "/api/v1/player/sessions", controllerToken, map[string]any{
		"endpointId": endpointID,
		"itemPids":   []string{pidA, pidB},
	}, http.StatusCreated, &sess)
	if sess.EndpointId != endpointID || len(sess.Entries) != 2 {
		t.Fatalf("session %+v", sess)
	}
	st.mu(func() {
		if st.loads != 1 || len(st.pids) != 2 || st.pids[0] != pidA {
			t.Fatalf("player load state %+v", st)
		}
	})

	// Watch the session from the controller and relay a seek.
	controller.send(map[string]any{"type": "watch", "sessionId": sess.Id})
	controller.expect("session")

	controller.send(map[string]any{"type": "cmd", "id": "c1", "sessionId": sess.Id, "verb": "seek", "positionMs": 42000})
	controller.expect("ack")
	st.mu(func() {
		if st.positionMS != 42000 {
			t.Fatalf("seek did not reach the player: %d", st.positionMS)
		}
	})

	controller.send(map[string]any{"type": "cmd", "id": "c2", "sessionId": sess.Id, "verb": "set-volume", "volume": 0.4})
	controller.expect("ack")
	st.mu(func() {
		if st.volume != 0.4 {
			t.Fatalf("volume did not reach the player: %f", st.volume)
		}
	})

	// The player's own reports flow back to the watcher. A paused
	// report carries its exact position (no extrapolation, no
	// clamping), so the value round-trips verbatim.
	player.send(map[string]any{"type": "session-report", "playing": false, "positionMs": 1750, "index": 0})
	deadline := time.After(10 * time.Second)
	for {
		var f map[string]any
		select {
		case f = <-controller.recv:
		case <-deadline:
			t.Fatal("watcher never saw the report")
		}
		if f["type"] != "session" {
			continue
		}
		session, _ := f["session"].(map[string]any)
		if !boolField(session, "playing") && int64Field(session, "positionMs") == 1750 {
			return
		}
	}
}

// A refusal from the endpoint driving a session keeps its code out to
// whoever sent the command, over both seams: REST for the session
// verbs, and the socket for the control verbs the app actually uses.
func TestConnectRefusalKeepsItsCode(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	pidA := items.Items[0].Pid
	pidB := items.Items[1].Pid

	controllerToken := loginAs(t, h.ts, "admin", testPassword).Token
	controller := dialWS(t, h, controllerToken)

	t.Run("REST: a refused load answers with the client's code", func(t *testing.T) {
		player := dialWS(t, h, loginAs(t, h.ts, "admin", testPassword).Token)
		endpointID := player.register("Laptop that says no")
		player.pumpRefusing(t, false, "feature-unavailable", "this build has no audiobook engine")

		var errBody struct{ Code, Message string }
		pPost(t, h, "/api/v1/player/sessions", controllerToken, map[string]any{
			"endpointId": endpointID,
			"itemPids":   []string{pidA, pidB},
		}, http.StatusNotImplemented, &errBody)
		if errBody.Code != "feature-unavailable" {
			t.Errorf("code %q, want feature-unavailable", errBody.Code)
		}
		if !strings.Contains(errBody.Message, "this build has no audiobook engine") {
			t.Errorf("message %q lost the refusal's own words", errBody.Message)
		}
	})

	t.Run("REST: an undocumented code degrades but keeps its message", func(t *testing.T) {
		player := dialWS(t, h, loginAs(t, h.ts, "admin", testPassword).Token)
		endpointID := player.register("Laptop with opinions")
		player.pumpRefusing(t, false, "mercury-retrograde", "the stars are wrong")

		var errBody struct{ Code, Message string }
		pPost(t, h, "/api/v1/player/sessions", controllerToken, map[string]any{
			"endpointId": endpointID,
			"itemPids":   []string{pidA},
		}, http.StatusBadRequest, &errBody)
		if errBody.Code != "invalid-request" {
			t.Errorf("code %q, want invalid-request", errBody.Code)
		}
		if !strings.Contains(errBody.Message, "the stars are wrong") {
			t.Errorf("message %q lost the refusal's own words", errBody.Message)
		}
	})

	// The socket is the seam that mattered: every control verb the app
	// sends comes back through it, and it used to flatten all of them.
	t.Run("socket: a refused control verb answers with the client's code", func(t *testing.T) {
		player := dialWS(t, h, loginAs(t, h.ts, "admin", testPassword).Token)
		endpointID := player.register("Laptop mid-download")
		player.pumpRefusing(t, true, "conflict", "that track is still downloading")

		var sess struct{ Id string }
		pPost(t, h, "/api/v1/player/sessions", controllerToken, map[string]any{
			"endpointId": endpointID,
			"itemPids":   []string{pidA, pidB},
		}, http.StatusCreated, &sess)

		controller.send(map[string]any{"type": "cmd", "id": "r1", "sessionId": sess.Id, "verb": "next"})
		frame := controller.expect("error")
		if frame["code"] != "conflict" {
			t.Errorf("frame code %v, want conflict", frame["code"])
		}
		msg, _ := frame["message"].(string)
		if !strings.Contains(msg, "that track is still downloading") {
			t.Errorf("frame message %q lost the refusal's own words", msg)
		}
	})

	t.Run("socket: an undocumented code degrades but keeps its message", func(t *testing.T) {
		player := dialWS(t, h, loginAs(t, h.ts, "admin", testPassword).Token)
		endpointID := player.register("Laptop with a theory")
		player.pumpRefusing(t, true, "vibes-off", "not right now")

		var sess struct{ Id string }
		pPost(t, h, "/api/v1/player/sessions", controllerToken, map[string]any{
			"endpointId": endpointID,
			"itemPids":   []string{pidA, pidB},
		}, http.StatusCreated, &sess)

		controller.send(map[string]any{"type": "cmd", "id": "r2", "sessionId": sess.Id, "verb": "pause"})
		frame := controller.expect("error")
		if frame["code"] != "invalid-request" {
			t.Errorf("frame code %v, want invalid-request", frame["code"])
		}
		msg, _ := frame["message"].(string)
		if !strings.Contains(msg, "not right now") {
			t.Errorf("frame message %q lost the refusal's own words", msg)
		}
	})
}

// An ended session keeps its queue where a restore surface can read
// it, and leaves the live list alone.
func TestPlaybackSessionHistory(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	pidA := items.Items[0].Pid
	pidB := items.Items[1].Pid

	controllerToken := loginAs(t, h.ts, "admin", testPassword).Token
	playerToken := loginAs(t, h.ts, "admin", testPassword).Token
	player := dialWS(t, h, playerToken)
	endpointID := player.register("Kitchen laptop")
	st := newEndpointState()
	player.pumpEndpoint(t, st)

	type historyEntry struct {
		Id, EndpointId, EndpointName, Authority string
		Index                                   int
		PositionMs                              int64
		PositionAt                              time.Time
		Rate                                    float64
		Entries                                 []struct{ Pid, Title string }
	}
	history := func(token string) []historyEntry {
		t.Helper()
		var out struct{ Sessions []historyEntry }
		pGet(t, h, "/api/v1/player/sessions/history", token, &out)
		return out.Sessions
	}

	if got := history(controllerToken); len(got) != 0 {
		t.Fatalf("history before anything played: %+v", got)
	}

	var sess struct{ Id string }
	pPost(t, h, "/api/v1/player/sessions", controllerToken, map[string]any{
		"endpointId": endpointID,
		"itemPids":   []string{pidA, pidB},
		"index":      1,
		"positionMs": 1000,
		// Loaded paused, so the final position is the one we set
		// rather than that plus however long the test took: ending a
		// playing session extrapolates it forward first.
		"play": false,
	}, http.StatusCreated, &sess)

	// Paused on the laptop, it is there to carry on everywhere but on the
	// laptop, whose own queue it is.
	if got := history(controllerToken); len(got) != 1 || got[0].Id != sess.Id || got[0].EndpointId != endpointID || got[0].PositionMs != 1000 {
		t.Fatalf("read from another device, history = %+v, want the paused queue", got)
	}
	if got := history(playerToken); len(got) != 0 {
		t.Fatalf("the device holding the queue is offered it: %+v", got)
	}

	before := time.Now()
	req, _ := http.NewRequest(http.MethodDelete, h.ts.URL+"/api/v1/player/sessions/"+sess.Id, nil)
	req.Header.Set("Authorization", "Bearer "+controllerToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("ending the session: status %d", resp.StatusCode)
	}

	// Read straight back, with no poll: ending a session through the
	// REST call writes the row before answering, so a controller that
	// stops playback and offers to resume it does not race a teardown
	// goroutine. (Sessions that end other ways still persist from the
	// teardown, and the spec says so.)
	got := history(controllerToken)

	if len(got) != 1 {
		t.Fatalf("history %+v", got)
	}
	e := got[0]
	if e.Id != sess.Id || e.EndpointId != endpointID {
		t.Errorf("history entry identity %+v", e)
	}
	if e.EndpointName != "Kitchen laptop" {
		t.Errorf("endpointName %q, want the live endpoint's name", e.EndpointName)
	}
	if e.Authority != "mirror" {
		t.Errorf("authority %q, want mirror", e.Authority)
	}
	if len(e.Entries) != 2 || e.Entries[0].Pid != pidA || e.Entries[1].Pid != pidB {
		t.Errorf("the queue did not survive: %+v", e.Entries)
	}
	if e.Index != 1 || e.PositionMs != 1000 {
		t.Errorf("index/position %d/%d, want 1/1000", e.Index, e.PositionMs)
	}
	if e.Rate <= 0 {
		t.Errorf("rate %v, want a real rate", e.Rate)
	}
	if e.PositionAt.Before(before.Add(-time.Second)) || e.PositionAt.After(time.Now().Add(time.Second)) {
		t.Errorf("positionAt %v is not the instant the session ended (~%v)", e.PositionAt, before)
	}

	// The live list keeps its invariant: history is not in it.
	var live struct{ Sessions []struct{ Id string } }
	pGet(t, h, "/api/v1/player/sessions", controllerToken, &live)
	for _, s := range live.Sessions {
		if s.Id == sess.Id {
			t.Fatalf("the ended session is still in the live list: %+v", live)
		}
	}

	// History is the caller's own, whatever it played on: another
	// account sees none of it.
	resp = h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "listener", "password": "long-enough-pw",
	})
	wantStatus(t, resp, 201, "create second user")
	otherToken := loginAs(t, h.ts, "listener", "long-enough-pw").Token
	if other := history(otherToken); len(other) != 0 {
		t.Errorf("another user reads this history: %+v", other)
	}
}

// TestConnectClockSync pins the ping/pong shape.
func TestConnectClockSync(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := dialWS(t, h, h.token)
	c.send(map[string]any{"type": "ping", "t": 12345})
	pong := c.expect("pong")
	if int64Field(pong, "t") != 12345 {
		t.Fatalf("pong echo %v", pong)
	}
	if int64Field(pong, "at") == 0 {
		t.Fatalf("pong carries no server clock: %v", pong)
	}
}

// TestConnectMirrorAndPlayerTopic drives the mirror-session path: a
// playing client reports, the session lists, and lifecycle rides the
// player topic.
func TestConnectMirrorAndPlayerTopic(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	pid := items.Items[0].Pid

	playerToken := loginAs(t, h.ts, "admin", testPassword).Token
	watcherToken := loginAs(t, h.ts, "admin", testPassword).Token

	// The watcher subscribes to the player topic only.
	watcher := dialWS(t, h, watcherToken, "player")

	player := dialWS(t, h, playerToken)
	player.register("Phone")
	player.send(map[string]any{
		"type": "session-report", "playing": true, "positionMs": 5000, "index": 0,
		"itemPids": []string{pid}, "queueVersion": 1,
	})
	created := player.expect("session")
	session, _ := created["session"].(map[string]any)
	sessID, _ := session["id"].(string)
	if sessID == "" || session["authority"] != "mirror" {
		t.Fatalf("mirror session frame %v", created)
	}

	// Registration and session creation invalidate the player topic.
	inv := watcher.expect("invalidate")
	if inv["topic"] != "player" {
		t.Fatalf("invalidate topic %v", inv)
	}

	// The session lists over REST with hydrated entries.
	var sessions struct {
		Sessions []struct {
			Id      string
			Entries []struct{ Title string }
		}
	}
	pGet(t, h, "/api/v1/player/sessions", playerToken, &sessions)
	if len(sessions.Sessions) != 1 || sessions.Sessions[0].Id != sessID {
		t.Fatalf("sessions %+v", sessions)
	}
	if len(sessions.Sessions[0].Entries) != 1 || sessions.Sessions[0].Entries[0].Title == "" {
		t.Fatalf("entries not hydrated: %+v", sessions.Sessions[0])
	}

	// Ending over REST tears playback down.
	req, _ := http.NewRequest(http.MethodDelete, h.ts.URL+"/api/v1/player/sessions/"+sessID, nil)
	req.Header.Set("Authorization", "Bearer "+playerToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete status %d", resp.StatusCode)
	}
	pGet(t, h, "/api/v1/player/sessions", playerToken, &sessions)
	if len(sessions.Sessions) != 0 {
		t.Fatalf("session survived delete: %+v", sessions)
	}
}

// TestConnectTransferBetweenClients moves live playback between two
// player clients and keeps the position.
func TestConnectTransferBetweenClients(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	pid := items.Items[0].Pid

	tokenA := loginAs(t, h.ts, "admin", testPassword).Token
	tokenB := loginAs(t, h.ts, "admin", testPassword).Token
	controllerToken := loginAs(t, h.ts, "admin", testPassword).Token

	clientA := dialWS(t, h, tokenA)
	clientA.register("Phone")

	clientB := dialWS(t, h, tokenB)
	endpointB := clientB.register("Desktop")
	stB := newEndpointState()
	clientB.pumpEndpoint(t, stB)

	// A plays locally and reports; the answer frame carries the
	// assigned session id. The stop pump starts only after that, so
	// the expectation and the pump never race for the frame.
	// The fixture tracks are a few seconds long, so the reported
	// position stays inside the entry (snapshots clamp to duration).
	clientA.send(map[string]any{
		"type": "session-report", "playing": false, "positionMs": 1000, "index": 0,
		"itemPids": []string{pid}, "queueVersion": 1,
	})
	created := clientA.expect("session")
	session, _ := created["session"].(map[string]any)
	sessID, _ := session["id"].(string)
	stA := newEndpointState()
	clientA.pumpEndpoint(t, stA)

	// The controller moves it to B.
	var moved struct {
		Id, EndpointId string
		PositionMs     int64
	}
	pPost(t, h, "/api/v1/player/sessions/"+sessID+"/transfer", controllerToken,
		map[string]any{"endpointId": endpointB}, http.StatusOK, &moved)
	if moved.Id != sessID || moved.EndpointId != endpointB {
		t.Fatalf("transfer result %+v", moved)
	}
	if moved.PositionMs < 1000 {
		t.Fatalf("position lost: %d", moved.PositionMs)
	}
	stB.mu(func() {
		if stB.loads != 1 || stB.positionMS < 1000 || len(stB.pids) != 1 {
			t.Fatalf("target load %+v", stB)
		}
	})
}

// A rendering says the level it has, and one of the same queue is had at it.
func TestAQueueTimelineIsRenderedAtTheLevelAskedFor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	owner, pid := adminUserID(t, h), musicPid(t, h, "Alpha Song")
	for _, c := range []struct {
		name    string
		levels  bool
		asked   any
		status  int
		says    *float64
		renders string
	}{
		{"nothing measured", true, nil, http.StatusCreated, nil, "off"},
		{"kept", true, -3.5, http.StatusCreated, new(-3.5), "-3.5"},
		{"kept by one who levels nothing", false, -3.5, http.StatusCreated, nil, "off"},
		{"out of range", true, 12.5, http.StatusBadRequest, nil, ""},
	} {
		setPrefs(t, h, owner, service.Prefs{ReplayGain: c.levels})
		var tl struct {
			Url    string
			GainDb *float64
		}
		body := map[string]any{"itemPids": []string{pid}}
		if c.asked != nil {
			body["gainDb"] = c.asked
		}
		pPost(t, h, "/api/v1/player/timeline", h.token, body, c.status, &tl)
		if c.status != http.StatusCreated {
			continue
		}
		if (tl.GainDb == nil) != (c.says == nil) || c.says != nil && *tl.GainDb != *c.says {
			t.Errorf("%s: says %v", c.name, tl.GainDb)
		}
		if u, err := url.Parse(tl.Url); err != nil || strings.Split(u.Query().Get("rk"), "~")[1] != c.renders {
			t.Errorf("%s: renders as %s, want gain %s", c.name, tl.Url, c.renders)
		}
	}
}

// TestQueueTimelineEndpoint mints a gapless timeline over the REST
// surface and plays the playlist chain through the proxied HLS tree.
func TestQueueTimelineEndpoint(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	pidA := items.Items[0].Pid
	pidB := items.Items[1].Pid

	var tl struct {
		Pid           string
		Url, MimeType string
		Format        string
		DurationMs    int64
		EnvelopeRate  int
		Boundaries    []struct {
			Pid           string
			OffsetSamples int64
		}
	}
	pPost(t, h, "/api/v1/player/timeline", h.token, map[string]any{
		"itemPids": []string{pidA, pidB},
	}, http.StatusCreated, &tl)
	if tl.MimeType != "application/vnd.apple.mpegurl" || tl.EnvelopeRate != 44100 {
		t.Fatalf("timeline %+v", tl)
	}
	if tl.Format != "aac" {
		t.Fatalf("format %q, want the default ladder's choice", tl.Format)
	}

	// A caller that cannot decode aac names what it can, and the answer
	// says what it actually rendered. A different rendering is a
	// different URL, so the two live side by side.
	var flac struct {
		Pid, Url, Format string
	}
	pPost(t, h, "/api/v1/player/timeline", h.token, map[string]any{
		"itemPids": []string{pidA, pidB},
		"formats":  []string{"flac", "aac"},
	}, http.StatusCreated, &flac)
	if flac.Format != "flac" || flac.Url == tl.Url {
		t.Fatalf("flac mint %+v against %+v", flac, tl)
	}

	// A format name outside the contract is refused rather than quietly
	// ignored: a client asking for something is asking for a reason.
	pPost(t, h, "/api/v1/player/timeline", h.token, map[string]any{
		"itemPids": []string{pidA},
		"formats":  []string{"mp3"},
	}, http.StatusBadRequest, nil)

	// A queue the engine will not render as one stream is a conflict
	// naming what happened, not an internal fault: every member was
	// visible and resolvable, and the caller's move - play per item - is
	// the same as for the members this handler refuses itself.
	h.refuseTimeline.Store(true)
	pPost(t, h, "/api/v1/player/timeline", h.token, map[string]any{
		"itemPids": []string{pidA, pidB},
	}, http.StatusConflict, nil)
	h.refuseTimeline.Store(false)

	// A sidecar that is unwell is the other answer, and it has to stay
	// the other answer: a 409 would tell the caller its queue is at
	// fault, hand back whatever the transport said - an internal host
	// and port, a library path - and take a live outage out of the
	// error rate the operator watches.
	h.breakTimeline.Store(true)
	var broken struct{ Code, Message string }
	pPost(t, h, "/api/v1/player/timeline", h.token, map[string]any{
		"itemPids": []string{pidA, pidB},
	}, http.StatusInternalServerError, &broken)
	if strings.Contains(broken.Message, "http://") || strings.Contains(broken.Message, "encoder died") {
		t.Fatalf("the refusal repeats what the engine said: %q", broken.Message)
	}
	h.breakTimeline.Store(false)

	// A listener playing a queue gaplessly is holding a transcode slot
	// the same way a stream does, and the admin surface says how much of
	// its count is that.
	var activity struct {
		ActiveSessions  int
		ActiveTimelines int
	}
	pGet(t, h, "/api/v1/admin/transcoding/activity", h.token, &activity)
	if activity.ActiveTimelines < 1 || activity.ActiveSessions < activity.ActiveTimelines {
		t.Fatalf("activity %+v, want the live timelines counted", activity)
	}
	if len(tl.Boundaries) != 2 || tl.Boundaries[0].Pid != pidA || tl.Boundaries[1].OffsetSamples == 0 {
		t.Fatalf("boundaries %+v", tl.Boundaries)
	}

	// A crossfade longer than its tracks can carry is a shorter one, which
	// where the next begins says: the first lasts two seconds and fades for a
	// third of that.
	var faded struct {
		EnvelopeRate int
		Boundaries   []TimelineBoundary
	}
	pPost(t, h, "/api/v1/player/timeline", h.token, map[string]any{
		"itemPids": []string{pidA, pidB}, "crossfadeSeconds": 12,
	}, http.StatusCreated, &faded)
	at := faded.Boundaries
	if ms := (at[0].DurationSamples - at[1].OffsetSamples) * 1000 / int64(faded.EnvelopeRate); ms != 666 {
		t.Errorf("fades for %d ms, want 666", ms)
	}
	pPost(t, h, "/api/v1/player/timeline", h.token, map[string]any{
		"itemPids": []string{pidA, pidB}, "crossfadeSeconds": 12.5,
	}, http.StatusBadRequest, nil)

	// The minted URL serves the master playlist with stamped children.
	resp, err := http.Get(h.ts.URL + tl.Url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("master status %d", resp.StatusCode)
	}
	buf := make([]byte, 4096)
	n, _ := resp.Body.Read(buf)
	body := string(buf[:n])
	if !strings.Contains(body, "media.m3u8") || !strings.Contains(body, "mt=") {
		t.Fatalf("master body %q", body)
	}

	// Stopping releases the rendering, so the slot goes back without
	// waiting the idle sweep out. The endpoint needs a credential, and
	// an id it never minted is a 404.
	if !strings.HasPrefix(tl.Pid, "tl-") {
		t.Fatalf("timeline pid %q, want a tl- id", tl.Pid)
	}
	release := func(pid, token string) int {
		req, _ := http.NewRequest(http.MethodDelete, h.ts.URL+"/api/v1/player/timeline/"+pid, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := release(tl.Pid, ""); got != http.StatusUnauthorized {
		t.Fatalf("releasing without a token: status %d, want 401", got)
	}
	if got := release("tl-01JZX5N8QW3F4V9T2B7KD3M9R6", h.token); got != http.StatusNotFound {
		t.Fatalf("releasing an unminted id: status %d, want 404", got)
	}
	if got := release(tl.Pid, h.token); got != http.StatusNoContent {
		t.Fatalf("releasing: status %d, want 204", got)
	}
	// The flac rendering is still live and still counted, so the
	// listener keeps the one slot they had; releasing that too ends it.
	pGet(t, h, "/api/v1/admin/transcoding/activity", h.token, &activity)
	if activity.ActiveTimelines < 1 {
		t.Fatalf("activity %+v, want the other rendering still counted", activity)
	}
}

// TestCastPreflight answers candidates with plain-language notes.
func TestCastPreflight(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var out struct {
		Bases []struct {
			Base, Source string
			Reachable    bool
			Notes        []string
		}
	}
	pGet(t, h, "/api/v1/player/cast/preflight", h.token, &out)
	if len(out.Bases) != 1 {
		t.Fatalf("bases %+v", out.Bases)
	}
	b := out.Bases[0]
	// The harness advertises its own address, which is the reachable
	// case: the server fetching its own health check through the
	// address a device would use is what this endpoint answers.
	if b.Base != h.lanBase || b.Source != "detected" || !b.Reachable {
		t.Fatalf("base %+v, want the advertise address reachable", b)
	}
	if len(b.Notes) == 0 {
		t.Fatalf("no notes: %+v", b)
	}
}

// pPost posts a JSON body, asserts the status, and decodes the answer
// into out (nil skips decoding).
func pPost(t *testing.T, h *harness, path, token string, body any, wantStatus int, out any) {
	t.Helper()
	data, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, h.ts.URL+path, strings.NewReader(string(data)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != wantStatus {
		buf := make([]byte, 2048)
		n, _ := resp.Body.Read(buf)
		t.Fatalf("%s status %d, want %d: %s", path, resp.StatusCode, wantStatus, buf[:n])
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("decoding %s: %v", path, err)
		}
	}
}

// pGet fetches and decodes a JSON answer.
func pGet(t *testing.T, h *harness, path, token string, out any) {
	t.Helper()
	resp := get(t, h.ts, path, token)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s status %d", path, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("decoding %s: %v", path, err)
	}
}

// TestBookPlaysOnDeviceEndpoint is the multi-file audiobook reaching a
// cast device: one queue entry, one media item per part on the
// receiver, and positions on the book's own timeline in both
// directions - a seek is read as book milliseconds and the session
// reports them back the same way.
func TestBookPlaysOnDeviceEndpoint(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	if _, err := fixtures.GenerateBook(h.library); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	books := h.items(t, "?mediaType=audiobook")
	if len(books.Items) != 1 {
		t.Fatalf("audiobooks = %d, want the fixture's one", len(books.Items))
	}
	book := books.Items[0]

	recv := testreceiver.Start(t)
	dev := recv.Device()
	ep, err := h.connect.EndpointOnline(ctx, "cast", dev.Key(), "Kitchen speaker", recv.Addr(), true, false,
		dev.Dial(h.group, nil))
	if err != nil {
		t.Fatal(err)
	}

	var sess struct {
		Id         string
		Index      int
		PositionMs int64
		Entries    []struct{ Pid string }
	}
	pPost(t, h, "/api/v1/player/sessions", h.token, map[string]any{
		"endpointId": ep.ID,
		"itemPids":   []string{book.Pid},
	}, http.StatusCreated, &sess)
	if len(sess.Entries) != 1 || sess.Entries[0].Pid != book.Pid {
		t.Fatalf("a book is one queue entry: %+v", sess.Entries)
	}
	loaded := recv.LoadedItems()
	if len(loaded) != 3 {
		t.Fatalf("receiver got %d items, want one per part of the fixture book", len(loaded))
	}
	for _, it := range loaded {
		if it.Title != book.Title {
			t.Fatalf("a part names itself %q rather than the book: %+v", it.Title, it)
		}
	}
	if loaded[0].ContentID == loaded[1].ContentID {
		t.Fatalf("every part fetched the same bytes: %s", loaded[0].ContentID)
	}

	// The fixture's parts are 4s, 5s and 6s, so eight seconds into the
	// book is four into part two.
	controller := dialWS(t, h, h.token)
	controller.send(map[string]any{"type": "cmd", "id": "s1", "sessionId": sess.Id, "verb": "seek", "positionMs": 8000})
	controller.expect("ack")
	waitFor2(t, func() bool { return len(recv.Loads()) >= 2 })
	last := recv.Loads()[len(recv.Loads())-1]
	if last.StartIndex != 1 || last.CurrentTimeSeconds < 3.5 || last.CurrentTimeSeconds > 4.5 {
		t.Fatalf("seek to 8s of the book reloaded at item %d/%.1fs, want part two at 4s", last.StartIndex, last.CurrentTimeSeconds)
	}

	var after struct {
		Index      int
		PositionMs int64
	}
	pGet(t, h, "/api/v1/player/sessions/"+sess.Id, h.token, &after)
	if after.Index != 0 || after.PositionMs < 8000 || after.PositionMs > 9000 {
		t.Fatalf("session reads entry %d at %dms, want the book entry near 8000", after.Index, after.PositionMs)
	}
}

// reportGate stands between a driver and the session reading it, so a
// test decides when the device's reports arrive: the session reads out,
// and the driver's own channel holds what it reported meanwhile.
type reportGate struct {
	connect.Driver
	out chan connect.DriverEvent
}

func (g *reportGate) Events() <-chan connect.DriverEvent { return g.out }

func (g *reportGate) CurrentLoad() uint64 { return g.Driver.(connect.LoadCounter).CurrentLoad() }

// deliver hands ev to the session and returns once it has been folded
// in: out is unbuffered, so the second send completes only after the
// session pump has finished with the first.
func (g *reportGate) deliver(t *testing.T, ev connect.DriverEvent) {
	t.Helper()
	for range 2 {
		select {
		case g.out <- ev:
		case <-time.After(10 * time.Second):
			t.Fatal("the session stopped reading the endpoint's reports")
		}
	}
}

// TestBookSeekOutlivesAReportFromThePartItLeft: the device's report on
// the load a seek replaced can reach the session after the seek has
// reloaded the device and set the position itself. It describes
// playback that no longer exists, and folding it in put the listener
// back at the start of the book.
func TestBookSeekOutlivesAReportFromThePartItLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	if _, err := fixtures.GenerateBook(h.library); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	books := h.items(t, "?mediaType=audiobook")
	if len(books.Items) != 1 {
		t.Fatalf("audiobooks = %d, want the fixture's one", len(books.Items))
	}

	recv := testreceiver.Start(t)
	dev := recv.Device()
	dial := dev.Dial(h.group, nil)
	var gate atomic.Pointer[reportGate]
	ep, err := h.connect.EndpointOnline(ctx, "cast", dev.Key(), "Kitchen speaker", recv.Addr(), true, false,
		func(ctx context.Context) (connect.Driver, error) {
			d, err := dial(ctx)
			if err != nil {
				return nil, err
			}
			g := &reportGate{Driver: d, out: make(chan connect.DriverEvent)}
			gate.Store(g)
			return g, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	var sess struct{ Id string }
	pPost(t, h, "/api/v1/player/sessions", h.token, map[string]any{
		"endpointId": ep.ID,
		"itemPids":   []string{books.Items[0].Pid},
	}, http.StatusCreated, &sess)
	g := gate.Load()

	// The device's media report on the first load: part one, at its
	// start. Receiver reports carry volume and are let go.
	var stale connect.DriverEvent
	for found := false; !found; {
		select {
		case stale = <-g.Driver.Events():
			found = stale.Volume == nil
		case <-time.After(10 * time.Second):
			t.Fatal("the device never reported on the first load")
		}
	}
	if stale.Index != 0 || stale.PositionMS != 0 {
		t.Fatalf("the first load's report reads item %d at %dms, want part one at 0", stale.Index, stale.PositionMS)
	}

	controller := dialWS(t, h, h.token)
	controller.send(map[string]any{"type": "cmd", "id": "s1", "sessionId": sess.Id, "verb": "seek", "positionMs": 8000})
	controller.expect("ack")
	if n := len(recv.Loads()); n != 2 {
		t.Fatalf("receiver got %d loads, want the seek to have reloaded it", n)
	}
	g.deliver(t, stale)

	var after struct {
		Index      int
		PositionMs int64
	}
	pGet(t, h, "/api/v1/player/sessions/"+sess.Id, h.token, &after)
	if after.Index != 0 || after.PositionMs < 8000 || after.PositionMs > 9000 {
		t.Fatalf("session reads entry %d at %dms, want the book entry near 8000", after.Index, after.PositionMs)
	}
}

// gatedDevice is a device endpoint for a gated test: its registry key,
// its address, and how to dial it under the harness's group.
type gatedDevice struct {
	kind, key, address string
	dial               func(*supervise.Group) connect.DialFunc
}

// seekOutlivesAReportFromBeforeIt plays one track on a gated device
// endpoint, holds the device's first report on it, seeks, and hands the
// session that report once the seek is acknowledged: the report
// describes the playhead the seek moved away from, and folding it in
// sent the scrubber back until the device next reported.
func seekOutlivesAReportFromBeforeIt(t *testing.T, dev gatedDevice, report func(connect.DriverEvent) bool) {
	h := newHarness(t)
	ctx := context.Background()
	var track ItemSummary
	for _, it := range h.items(t, "").Items {
		if it.Title == "Delta Song" {
			track = it
		}
	}
	if track.Pid == "" {
		t.Fatal("the demo library has no Delta Song, the longest of its tracks")
	}

	dial := dev.dial(h.group)
	var gate atomic.Pointer[reportGate]
	ep, err := h.connect.EndpointOnline(ctx, dev.kind, dev.key, "Kitchen speaker", dev.address, true, false,
		func(ctx context.Context) (connect.Driver, error) {
			d, err := dial(ctx)
			if err != nil {
				return nil, err
			}
			g := &reportGate{Driver: d, out: make(chan connect.DriverEvent)}
			gate.Store(g)
			return g, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	var sess struct{ Id string }
	pPost(t, h, "/api/v1/player/sessions", h.token, map[string]any{
		"endpointId": ep.ID,
		"itemPids":   []string{track.Pid},
	}, http.StatusCreated, &sess)
	g := gate.Load()

	var stale connect.DriverEvent
	for found := false; !found; {
		select {
		case stale = <-g.Driver.Events():
			found = report(stale)
		case <-time.After(10 * time.Second):
			t.Fatal("the device never reported on the load")
		}
	}

	controller := dialWS(t, h, h.token)
	controller.send(map[string]any{"type": "cmd", "id": "s1", "sessionId": sess.Id, "verb": "seek", "positionMs": 2500})
	controller.expect("ack")
	g.deliver(t, stale)

	var after struct {
		Index      int
		PositionMs int64
	}
	pGet(t, h, "/api/v1/player/sessions/"+sess.Id, h.token, &after)
	if after.Index != 0 || after.PositionMs < 2500 || after.PositionMs > 3500 {
		t.Fatalf("session reads entry %d at %dms, want the track near the seek's 2500", after.Index, after.PositionMs)
	}
}

func TestCastSeekOutlivesAReportFromBeforeIt(t *testing.T) {
	t.Parallel()
	recv := testreceiver.Start(t)
	dev := recv.Device()
	seekOutlivesAReportFromBeforeIt(t, gatedDevice{kind: "cast", key: dev.Key(), address: recv.Addr(),
		dial: func(g *supervise.Group) connect.DialFunc { return dev.Dial(g, nil) }},
		// Receiver reports carry volume and are let go.
		func(ev connect.DriverEvent) bool { return ev.Volume == nil })
}

func TestRendererSeekOutlivesAReportFromBeforeIt(t *testing.T) {
	t.Parallel()
	rend := testrenderer.Start(t)
	dev := dlna.Device{Location: rend.Location()}
	seekOutlivesAReportFromBeforeIt(t, gatedDevice{kind: "dlna", key: "udn-1", address: rend.Location(),
		dial: func(g *supervise.Group) connect.DialFunc { return dev.Dial(g, nil) }},
		func(ev connect.DriverEvent) bool { return ev.Playing })
}

// A timeline's items are fixed when it is minted, so its token carries
// the account's reach and every HLS fetch checks it: narrowing what the
// account may see ends the timeline (the client re-requests it, and the
// mint checks the new reach), where a fetch-time item check would cost a
// read per member per segment.
func TestTimelineStopsWhenTheAccountsReachChanges(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	id, token, _ := mediaListener(t, h, "gapless", nil)
	var tl struct{ Url string }
	pPost(t, h, "/api/v1/player/timeline", token, map[string]any{
		"itemPids": []string{items.Items[0].Pid, items.Items[1].Pid},
	}, http.StatusCreated, &tl)
	if code := fetchStatus(t, h, tl.Url); code == http.StatusUnauthorized {
		t.Fatalf("the fresh timeline's master = %d", code)
	}

	lib := decodeStatus[Library](t, h.postJSON(t, "/api/v1/libraries", map[string]any{
		"name": "elsewhere", "path": t.TempDir(),
	}), 201, "a second library")
	wantStatus(t, h.patchJSON(t, "/api/v1/users/"+id, map[string]any{
		"libraryAccess": map[string]any{"mode": "granted", "libraryPids": []string{lib.Pid}},
	}), 200, "narrowing the grant")
	if code := fetchStatus(t, h, tl.Url); code != http.StatusUnauthorized {
		t.Errorf("the timeline after the grant narrowed = %d, want 401", code)
	}
}

// A timeline's URL outlives the 15 minutes of a stream URL (it lasts the
// queue), so it is bound to the session that minted it as well as to the
// account's reach: a revoked device stops opening it.
func TestTimelineStopsWhenItsSessionEnds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	_, token, _ := mediaListener(t, h, "gaplessout", nil)
	var tl struct{ Url string }
	pPost(t, h, "/api/v1/player/timeline", token, map[string]any{
		"itemPids": []string{items.Items[0].Pid, items.Items[1].Pid},
	}, http.StatusCreated, &tl)
	if code := fetchStatus(t, h, tl.Url); code == http.StatusUnauthorized {
		t.Fatalf("the fresh timeline's master = %d", code)
	}
	wantStatus(t, reqAs(t, h, "POST", "/api/v1/auth/logout", token, nil), http.StatusNoContent, "signing out")
	if code := fetchStatus(t, h, tl.Url); code != http.StatusUnauthorized {
		t.Errorf("the timeline after its session ended = %d, want 401", code)
	}
}
