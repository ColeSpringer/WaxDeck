package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/colespringer/waxdeck/server/internal/auth"
	"github.com/colespringer/waxdeck/server/internal/connect"
	"github.com/colespringer/waxdeck/server/internal/events"
)

// WebSocket timings. The subscribe deadline bounds a connection that
// upgrades and never speaks; the write deadline bounds a peer that
// stopped reading; pings keep intermediaries from reaping
// idle-but-live sockets. The answer deadline is a ping's where the same
// device has opened another connection, so that one left behind is let go
// of within seconds. The outbound queue bounds a slow reader:
// invalidations cannot overflow (flags and one position), and
// command-bus frames are best-effort or answer-or-close, so a full queue
// means the connection is dead anyway.
const (
	wsSubscribeDeadline = 5 * time.Second
	wsWriteDeadline     = 10 * time.Second
	wsAnswerDeadline    = 3 * time.Second
	wsPingInterval      = 30 * time.Second
	wsOutboundQueue     = 64
	wsMaxFrameBytes     = 64 * 1024
)

// wsSessionEnded is the close status for a socket whose session ended,
// telling a client apart from a dropped link that reconnecting will be
// refused.
const wsSessionEnded = websocket.StatusCode(4401)

// wsSubscribeFrame is the client's first frame. A catalog cursor is
// answered with what changed after it; a server cursor's presence just
// prompts an immediate invalidate, its validity judged by the sync
// endpoint.
type wsSubscribeFrame struct {
	CatalogSince string   `json:"catalogSince"`
	ServerSince  string   `json:"serverSince"`
	Topics       []string `json:"topics"`
}

// wsClientFrame is the union of every client-to-server frame after
// subscribe; Type discriminates. Shapes mirror the spec components.
type wsClientFrame struct {
	Type string `json:"type"`
	ID   string `json:"id"`

	// cmd
	SessionID  string   `json:"sessionId"`
	Verb       string   `json:"verb"`
	PositionMS *int64   `json:"positionMs"`
	Volume     *float64 `json:"volume"`
	Rate       *float64 `json:"rate"`
	ItemPids   []string `json:"itemPids"`
	Index      *int     `json:"index"`
	Repeat     string   `json:"repeat"`
	Shuffle    *bool    `json:"shuffle"`

	// tune
	Station string `json:"station"`

	// register-endpoint
	Name          string `json:"name"`
	VolumeControl bool   `json:"volumeControl"`
	RateControl   bool   `json:"rateControl"`

	// cmd-result
	OK      *bool  `json:"ok"`
	Code    string `json:"code"`
	Message string `json:"message"`

	// session-report
	Playing bool                 `json:"playing"`
	Source  *PlaybackQueueSource `json:"source"`

	// ping
	T *int64 `json:"t"`
}

type wsAckFrame struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	EndpointID string `json:"endpointId,omitempty"`
	Session    any    `json:"session,omitempty"`
}

type wsErrorFrame struct {
	Type    string            `json:"type"`
	ID      string            `json:"id,omitempty"`
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Params  map[string]string `json:"params,omitempty"`
}

type wsPongFrame struct {
	Type string `json:"type"`
	T    int64  `json:"t"`
	At   int64  `json:"at"`
}

// wsTurns counts the read loop's turns on a connection: one as a frame
// comes in and one as it is dealt with, so it is odd in between. The
// answer to a ping is read on that loop as well, and waits as long as the
// frame does, so only a client that neither answers nor is being served
// has gone quiet.
type wsTurns struct{ atomic.Uint64 }

// ServeWS upgrades the event channel and command bus. It runs behind
// AuthMiddleware (mounted on the mux with it), so a principal is
// always in context. A cookie-borne upgrade must be same-origin (the
// library's check, which also allows an absent Origin); a bearer one is
// not checked, since a browser page cannot set the header that carries
// it. A socket lives only as long as the session that opened it.
//
// Called once at startup, by main and by the test harness alike, which
// is where the session manager's revoke feed is wired to the hub.
func (s *Server) ServeWS(hub *events.Hub) http.HandlerFunc {
	if s.sessions != nil {
		s.sessions.OnRevoke(func(e auth.RevokeEvent) {
			if e.SessionID != "" {
				hub.EndSessions(e.SessionID)
				return
			}
			hub.EndUser(e.UserID, e.KeepID)
		})
	}
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "no valid session or token was presented")
			return
		}
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: !p.FromCookie})
		if err != nil {
			// Accept already answered the request (bad handshake or
			// forbidden origin).
			return
		}
		defer c.Close(websocket.StatusInternalError, "closed")
		c.SetReadLimit(wsMaxFrameBytes)

		subCtx, cancel := context.WithTimeout(r.Context(), wsSubscribeDeadline)
		_, data, err := c.Read(subCtx)
		cancel()
		if err != nil {
			c.Close(websocket.StatusPolicyViolation, "no subscribe frame")
			return
		}
		var sub wsSubscribeFrame
		if err := json.Unmarshal(data, &sub); err != nil {
			c.Close(websocket.StatusPolicyViolation, "malformed subscribe frame")
			return
		}

		sessionID := sessionIDOf(p)
		conn := hub.Register(p.User.ID, sessionID, sub.Topics)
		defer hub.Unregister(conn)
		// A session that ended between the upgrade and the subscribe
		// frame was announced to nobody.
		if s.sessionEnded(r.Context(), sessionID) {
			hub.EndSessions(sessionID)
			c.Close(wsSessionEnded, "session ended")
			return
		}

		// A returning client (any cursor presented) gets one immediate
		// invalidate per subscribed topic: pulling is cheap and a no-op
		// when current, and it closes the offline gap. The catalog's says
		// whether anything changed after the cursor, read here on the
		// socket's own goroutine under its own bound.
		if sub.CatalogSince != "" {
			conn.MarkCatalogSince(sub.CatalogSince)
		}
		if sub.ServerSince != "" {
			conn.Mark(events.TypeInvalidate, events.TopicUser)
		}

		// The writer goroutine owns every socket write; the read loop
		// (this goroutine) dispatches frames to the connect service.
		// The out queue drops best-effort frames when full and closes
		// the connection for must-deliver ones, which the enqueue
		// distinguishes by frame kind upstream.
		ctx, cancelAll := context.WithCancel(r.Context())
		defer cancelAll()
		// The read loop (this goroutine) closes the connection, except
		// when its session ends: then the writer closes it with
		// wsSessionEnded and only afterwards cancels the read, because a
		// cancelled read tears the transport down with no close frame and
		// the client would see 1006 instead. The library CAS-guards a
		// second Close, so the loser of a race is a no-op.
		out := make(chan any, wsOutboundQueue)
		var turns wsTurns
		probes := make(chan struct{}, 1)
		s.group.GoOnce(ctx, "ws-writer", func(wctx context.Context) error {
			pings := time.NewTicker(s.wsPingEvery)
			defer pings.Stop()
			endSession := func() {
				_ = c.Close(wsSessionEnded, "session ended")
				cancelAll()
			}
			for {
				select {
				case <-wctx.Done():
					return nil
				case <-conn.Ended():
					endSession()
					return nil
				case <-pings.C:
					// The backstop for an end nothing announced: an
					// expiry, a row deleted behind the manager's back.
					// Announcing it through the hub ends every socket of
					// the session at once, as a revoke does, so none of
					// them acts on another frame.
					if s.sessionEnded(wctx, sessionID) {
						hub.EndSessions(sessionID)
						endSession()
						return nil
					}
					if err := s.wsPing(wctx, c, &turns, wsWriteDeadline); err != nil {
						cancelAll()
						return nil
					}
				case <-probes:
					if err := s.wsPing(wctx, c, &turns, s.wsAnswerWait); err != nil {
						cancelAll()
						return nil
					}
				case <-conn.Wake():
					for _, f := range conn.TakePending() {
						if err := s.wsWrite(wctx, c, f); err != nil {
							cancelAll()
							return nil
						}
					}
				case v := <-out:
					if err := s.wsWrite(wctx, c, v); err != nil {
						cancelAll()
						return nil
					}
				}
			}
		})

		var link *connect.ClientLink
		if s.connect != nil {
			send := func(v any) bool {
				select {
				case out <- v:
					return true
				default:
					return false
				}
			}
			deviceName := ""
			if p.Session != nil && p.Session.DeviceName != "" {
				deviceName = p.Session.DeviceName
			}
			link = connect.NewClientLink(p.User.ID, p.User.Username, sessionID, deviceName, send)
			link.OnProbe(func() {
				select {
				case probes <- struct{}{}:
				default: // asked already
				}
			})
			defer s.connect.OnDisconnect(context.Background(), link)
		}

		for {
			_, data, err := c.Read(ctx)
			if err != nil {
				if ctx.Err() != nil {
					// A server-side end (shutdown, writer failure) says
					// goodbye properly; the deferred close is the
					// backstop for peer-initiated exits.
					c.Close(websocket.StatusNormalClosure, "")
				}
				return
			}
			turns.Add(1)
			s.dispatchWS(ctx, conn, link, out, cancelAll, data)
			turns.Add(1)
		}
	}
}

// dispatchWS handles one client frame after subscribe. Answers ride
// the out queue; a full queue on an answer frame closes the connection
// (the contract answers every request exactly once, and a peer that
// cannot absorb 64 pending frames is not reading anyway).
func (s *Server) dispatchWS(ctx context.Context, conn *events.Conn, link *connect.ClientLink, out chan any, cancel func(), data []byte) {
	// A frame racing the close of an ended session is not acted on.
	select {
	case <-conn.Ended():
		return
	default:
	}
	enqueue := func(v any) {
		select {
		case out <- v:
		default:
			cancel()
		}
	}
	var f wsClientFrame
	if err := json.Unmarshal(data, &f); err != nil {
		enqueue(wsErrorFrame{Type: "error", Code: "invalid-request", Message: "malformed frame"})
		return
	}
	if f.Type == "tune" {
		// Handled before the command-bus guard below: naming the station
		// this client is listening to is a radio-topic concern, and it
		// has to work on a server with no Connect service. Never acked
		// and never refused - an unknown pid simply matches no wake.
		// Bounded like an endpoint name: the frame is client input and
		// the pid it should carry is thirty characters.
		conn.Tune(truncateRunesafe(f.Station, 64))
		return
	}
	if s.connect == nil || link == nil {
		enqueue(wsErrorFrame{Type: "error", ID: f.ID, Code: "feature-unavailable", Message: "the player command bus is not available"})
		return
	}
	switch f.Type {
	case "ping":
		var t int64
		if f.T != nil {
			t = *f.T
		}
		enqueue(wsPongFrame{Type: "pong", T: t, At: time.Now().UnixMilli()})
	case "register-endpoint":
		if f.ID == "" {
			enqueue(wsErrorFrame{Type: "error", Code: "invalid-request", Message: "register-endpoint needs an id"})
			return
		}
		name := truncateRunesafe(f.Name, 128)
		endpointID := s.connect.HandleRegister(link, name, f.VolumeControl, f.RateControl)
		enqueue(wsAckFrame{Type: "ack", ID: f.ID, EndpointID: endpointID})
	case "cmd":
		if f.ID == "" || f.SessionID == "" || f.Verb == "" {
			enqueue(wsErrorFrame{Type: "error", ID: f.ID, Code: "invalid-request", Message: "cmd needs id, sessionId, and verb"})
			return
		}
		args := connect.CommandArgs{
			PositionMS: f.PositionMS,
			Volume:     f.Volume,
			Rate:       f.Rate,
			ItemPids:   f.ItemPids,
			Index:      f.Index,
			Repeat:     f.Repeat,
			Shuffle:    f.Shuffle,
		}
		snap, err := s.connect.HandleCommand(ctx, link, f.SessionID, f.Verb, args)
		if err != nil {
			code, message, params := s.wsRefusal(err)
			enqueue(wsErrorFrame{Type: "error", ID: f.ID, Code: code, Message: message, Params: params})
			return
		}
		ack := wsAckFrame{Type: "ack", ID: f.ID}
		if snap != nil {
			ack.Session = connect.WireSessionPayload(*snap, link.UserID, true)
		}
		enqueue(ack)
	case "cmd-result":
		// Deliberately no params: a client endpoint's code is
		// whitelisted before it reaches the wire, and an arbitrary map
		// from one would need the same treatment designed for it.
		ok := f.OK != nil && *f.OK
		s.connect.HandleCommandResult(f.ID, ok, f.Code, f.Message)
	case "session-report":
		rep := connect.SessionReport{
			Playing:    f.Playing,
			PositionMS: valueOrZero(f.PositionMS),
			Index:      indexOrZero(f.Index),
			Rate:       f.Rate,
			Volume:     f.Volume,
			ItemPids:   f.ItemPids,
			Repeat:     f.Repeat,
			Shuffle:    f.Shuffle,
			Source:     queueSource(f.Source),
		}
		if snap, answer := s.connect.HandleSessionReport(ctx, link, rep); answer && snap != nil {
			enqueue(connect.WireSessionFrame(*snap, link.UserID, true))
		}
	case "watch":
		// The service sends the first frame itself, so that no push to
		// the watcher can overtake it.
		found, sent := s.connect.HandleWatch(link, f.SessionID)
		switch {
		case !found:
			enqueue(wsErrorFrame{Type: "error", ID: f.ID, Code: "not-found", Message: "no such session is visible to you"})
		case !sent:
			// That frame is the watch's answer, and an answer that cannot
			// be queued closes the connection, as enqueue does.
			cancel()
		}
	default:
		enqueue(wsErrorFrame{Type: "error", ID: f.ID, Code: "invalid-request", Message: "unknown frame type " + f.Type})
	}
}

// truncateRunesafe bounds a string to maxBytes without splitting a
// rune at the cut (a byte slice through a multibyte character would
// mojibake the display name).
func truncateRunesafe(v string, maxBytes int) string {
	if len(v) <= maxBytes {
		return v
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(v[cut]) {
		cut--
	}
	return v[:cut]
}

func valueOrZero(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

func indexOrZero(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

// wsRefusal is a refused command's code, words and params, as REST answers
// the same error: the refusal the hub words, a failure during a hand-off
// as the hand-off, anything else by its kind. This is the seam the app's
// own control verbs come back through, so a refusal that arrived carrying
// a code leaves carrying the same one.
func (s *Server) wsRefusal(err error) (code, message string, params map[string]string) {
	if refusal := connectRefusal(err); refusal != nil {
		err = refusal
	} else if s.handedOff(err) {
		err = maintenanceAnswer()
	}
	answer := answerTo(err)
	return answer.Code, answer.Message, answer.Params
}

// sessionIDOf names the session a principal authenticated with, "" for
// none.
func sessionIDOf(p *auth.Principal) string {
	if p == nil || p.Session == nil {
		return ""
	}
	return p.Session.ID
}

// sessionEnded reports whether a long-lived response's session can no
// longer authenticate. Only a definite answer ends one: a check that
// failed (a cancelled context, a busy store) is retried at the next
// tick, because ending a session ends every socket it holds. A
// principal with no session has nothing that could be revoked, so it
// counts as ended.
func (s *Server) sessionEnded(ctx context.Context, sessionID string) bool {
	if sessionID == "" {
		return true
	}
	if s.sessions == nil {
		return false
	}
	alive, err := s.sessions.Alive(ctx, sessionID)
	return err == nil && !alive
}

func (s *Server) wsWrite(ctx context.Context, c *websocket.Conn, v any) error {
	wctx, cancel := context.WithTimeout(ctx, wsWriteDeadline)
	defer cancel()
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.Write(wctx, websocket.MessageText, data)
}

// wsPing asks the client to show it is there, and fails when nothing is
// heard of it within wait. One being served is there, and is not asked.
func (s *Server) wsPing(ctx context.Context, c *websocket.Conn, turns *wsTurns, wait time.Duration) error {
	before := turns.Load()
	if before%2 == 1 {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := c.Ping(pctx); err != nil && turns.Load() == before {
		return err
	}
	return nil
}
