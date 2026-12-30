package flow

import (
	"errors"
	"net/http"
	"time"

	"github.com/colespringer/waxdeck/server/internal/silence"
)

// errEngineStalled is a wait on the engine that ran past the stall limit:
// an engine that stopped answering mid-stream, or never started, which a
// stopped or wedged process does without closing its connections.
var errEngineStalled = errors.New("the streaming engine stopped sending")

// engineTransport is the connection pool every stream request to the
// engine rides. Every wait on the engine during a stream is held to the
// stall limit: for the response headers, which the engine writes at once,
// and for each read of the body, which a live encode feeds faster than it
// plays. A listener who paused stops the copy at its write, so no read of
// the engine is waiting meanwhile and nothing is cut. A stall ends that
// request and asks for a probe; the probe, not one slow read, says whether
// the engine is gone (unreachable).
func (b *Bridge) engineTransport() http.RoundTripper {
	return silence.Transport{
		Base:   http.DefaultTransport.(*http.Transport).Clone(),
		Limit:  func() time.Duration { return b.stallLimit },
		Err:    errEngineStalled,
		OnRead: b.probeSoon,
	}
}
