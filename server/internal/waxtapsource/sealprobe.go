package waxtapsource

import (
	"context"
	"errors"

	waxtap "github.com/colespringer/waxtap/v3"

	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// SealProbe asks the WaxSeal sidecar the provider attests through how it
// is. A ping is not use: it never wakes an idle browser.
type SealProbe struct {
	baseURL, apiKey string
}

// NewSealProbe probes the sidecar at baseURL with apiKey, as Config's
// SealBaseURL and SealAPIKey name it.
func NewSealProbe(baseURL, apiKey string) *SealProbe {
	return &SealProbe{baseURL: baseURL, apiKey: apiKey}
}

// errSealNeedsKey is a keyed sidecar's answer to a server that sends it no
// key: the health of its browser alone, while every request that needs a
// session is refused for want of the key.
var errSealNeedsKey = errors.New("the sidecar is keyed and this server sends it no key (WAXDECK_SEAL_API_KEY)")

// sealPingBusy is WaxSeal's reason word for a check that could not take
// the page from a request using it.
const sealPingBusy = "busy"

// Ping asks once. The error is set when no health answer for this server
// came back (no connection, a wrong key or none to a keyed sidecar, a
// daemon with no /ping); a sidecar that answered its own check failed
// comes back as ProbeFailed.
func (p *SealProbe) Ping(ctx context.Context) (syncsource.SidecarHealth, error) {
	h, err := waxtap.PingSidecar(ctx, p.baseURL, waxtap.WithSidecarAPIKey(p.apiKey))
	if err != nil && h.Reason == "" {
		return syncsource.SidecarHealth{}, err
	}
	if h.Keyed && p.apiKey == "" {
		return syncsource.SidecarHealth{}, errSealNeedsKey
	}
	return syncsource.SidecarHealth{
		ProbeFailed:     err != nil,
		BrowserIdle:     h.BrowserIdle,
		Busy:            h.Reason == sealPingBusy,
		LaunchFailures:  h.LaunchFailures,
		RefusedSessions: h.AttestationRefusals,
		Error:           h.Error,
		RetryAfter:      h.RetryAfter,
	}, nil
}
