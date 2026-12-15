package waxtapsource

import (
	"context"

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

// Ping asks once. The error is set only when no health answer came back
// (no connection, a refused key, a daemon with no /ping); a sidecar that
// answered its own check failed comes back as ProbeFailed.
func (p *SealProbe) Ping(ctx context.Context) (syncsource.SidecarHealth, error) {
	h, err := waxtap.PingSidecar(ctx, p.baseURL, waxtap.WithSidecarAPIKey(p.apiKey))
	if err != nil && h.Reason == "" {
		return syncsource.SidecarHealth{}, err
	}
	return syncsource.SidecarHealth{
		ProbeFailed:    err != nil,
		BrowserIdle:    h.BrowserIdle,
		LaunchFailures: h.LaunchFailures,
		Error:          h.Error,
		RetryAfter:     h.RetryAfter,
	}, nil
}
