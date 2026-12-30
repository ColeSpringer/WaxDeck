package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/colespringer/waxdeck/server/internal/match"
)

// AcoustIDConfig configures the AcoustID client. Zero values take the
// documented defaults.
type AcoustIDConfig struct {
	// Log receives a Debug line per network answer; nil logs nothing.
	Log *slog.Logger
	// Rests is told when the source is left alone; nil for none.
	Rests *Rests
	// BaseURL defaults to "https://api.acoustid.org/v2".
	BaseURL string
	// APIKey is required for use; when empty, lookups return (nil, nil)
	// without a network call.
	APIKey string
	// UserAgent defaults to the WaxDeck identifying string.
	UserAgent string
	// HTTPClient defaults to one of the package's own.
	HTTPClient *http.Client
	// MinInterval defaults to 350ms (etiquette: three requests per second).
	MinInterval time.Duration
	// CacheTTL defaults to 30 days (fingerprint results are stable).
	CacheTTL time.Duration
}

// AcoustID resolves Chromaprint fingerprints to recordings and release
// groups through the AcoustID web service.
type AcoustID struct {
	base   string
	apiKey string
	ttl    time.Duration
	core   *core
	log    *slog.Logger

	// warned holds the refusals already logged, so a rejected key is
	// one warning rather than one per lookup.
	warnMu sync.Mutex
	warned map[string]bool
}

// maxRefusalWarnings bounds the distinct refusals warned about.
const maxRefusalWarnings = 16

// NewAcoustID builds a client from cfg, applying defaults for zero
// fields.
func NewAcoustID(cfg AcoustIDConfig) *AcoustID {
	base := cfg.BaseURL
	if base == "" {
		base = "https://api.acoustid.org/v2"
	}
	ua := cfg.UserAgent
	if ua == "" {
		ua = defaultUserAgent
	}
	interval := cfg.MinInterval
	if interval == 0 {
		interval = 350 * time.Millisecond
	}
	ttl := cfg.CacheTTL
	if ttl == 0 {
		ttl = 30 * 24 * time.Hour
	}
	return &AcoustID{
		base:   strings.TrimRight(base, "/"),
		apiKey: cfg.APIKey,
		ttl:    ttl,
		core:   withLog(cfg.Rests.watch(newCore("acoustid", cfg.HTTPClient, ua, interval)), cfg.Log),
		log:    cfg.Log,
	}
}

// LookupFingerprint resolves one fingerprint. It yields one hit per
// (result, recording) pair; an empty API key short-circuits to a clean
// miss so an unconfigured deployment degrades to text matching. A lookup
// AcoustID refuses for the request itself (a 4xx other than a throttle, or
// an error status: a rejected key, an unreadable fingerprint) is a clean
// miss as well, warned about once: no later attempt answers it otherwise.
// A throttle, a transport failure or a 5xx is the error.
func (a *AcoustID) LookupFingerprint(ctx context.Context, fp match.Fingerprint) ([]match.FingerprintHit, error) {
	if a.apiKey == "" {
		return nil, nil
	}
	form := url.Values{}
	form.Set("client", a.apiKey)
	form.Set("duration", strconv.Itoa(fp.DurationSec))
	form.Set("fingerprint", fp.Value)
	form.Set("meta", "recordingids releasegroupids")
	body, status, err := a.core.postForm(ctx, a.base+"/lookup", form, a.ttl)
	if err != nil {
		return nil, err
	}
	if status >= http.StatusInternalServerError {
		return nil, fmt.Errorf("providers: acoustid lookup: status %d", status)
	}
	var parsed struct {
		Status string `json:"status"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
		Results []struct {
			Score      float64 `json:"score"`
			Recordings []struct {
				ID            string `json:"id"`
				ReleaseGroups []struct {
					ID string `json:"id"`
				} `json:"releasegroups"`
			} `json:"recordings"`
		} `json:"results"`
	}
	if status != http.StatusOK {
		// A refusal's body names why; one that does not read still is one.
		_ = json.Unmarshal(body, &parsed)
	} else if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("providers: decode acoustid lookup: %w", err)
	}
	if status != http.StatusOK || parsed.Status != "ok" {
		msg := parsed.Status
		if parsed.Error != nil && parsed.Error.Message != "" {
			msg = parsed.Error.Message
		}
		a.warnRefused(status, msg)
		return nil, nil
	}
	var hits []match.FingerprintHit
	for _, res := range parsed.Results {
		for _, rec := range res.Recordings {
			hit := match.FingerprintHit{
				RecordingMBID: rec.ID,
				Score:         res.Score,
			}
			for _, rg := range rec.ReleaseGroups {
				hit.ReleaseGroupMBIDs = append(hit.ReleaseGroupMBIDs, rg.ID)
			}
			hits = append(hits, hit)
		}
	}
	return hits, nil
}

// warnRefused logs a refused lookup at Warn the first time AcoustID gives
// that reason. The message is AcoustID's own, never the request's key.
func (a *AcoustID) warnRefused(status int, msg string) {
	if a.log == nil {
		return
	}
	reason := strconv.Itoa(status) + " " + msg
	a.warnMu.Lock()
	seen := a.warned[reason] || len(a.warned) >= maxRefusalWarnings
	if !seen {
		if a.warned == nil {
			a.warned = make(map[string]bool)
		}
		a.warned[reason] = true
	}
	a.warnMu.Unlock()
	if !seen {
		a.log.Warn("acoustid refused the lookup; matching goes on without fingerprint evidence",
			"status", status, "reason", msg)
	}
}
