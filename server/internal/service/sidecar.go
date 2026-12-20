package service

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// SidecarProbe asks the attestation sidecar how it is. The error is set
// only when no health answer came back.
type SidecarProbe interface {
	Ping(ctx context.Context) (syncsource.SidecarHealth, error)
}

// The sidecar's states, as the admin status names them.
const (
	SidecarNotConfigured = "not-configured"
	SidecarChecking      = "checking"
	SidecarReady         = "ready"
	SidecarAsleep        = "asleep"
	SidecarRefused       = "refused"
	SidecarFailing       = "failing"
	SidecarUnreachable   = "unreachable"
)

const (
	// The first ping waits out WaxSeal's warm-up (about ten seconds). Then
	// one every five minutes: a ping never wakes an idle browser, and a
	// failed launch's cool-down starts at 15 s and doubles, so the status
	// trails a launch by a few minutes at most.
	sidecarFirstPing = 30 * time.Second
	sidecarPingEvery = 5 * time.Minute
	// sidecarPingBound is past the 110 s WaxSeal allows a ping that finds
	// its browser wedged and relaunches it.
	sidecarPingBound = 2 * time.Minute
)

// SidecarStatusDTO is the last answer the sidecar gave. RetryAt and
// CheckedAt are zero when unknown.
type SidecarStatusDTO struct {
	Configured     bool
	Reachable      bool
	State          string
	LaunchFailures int
	// RefusedSessions counts the sessions YouTube refused since one last
	// held, past the wait and beside a session not yet proven.
	RefusedSessions int
	LaunchError     string
	// FailedChecks counts the checks in a row the sidecar answered failed,
	// while State is failing.
	FailedChecks int
	RetryAt      time.Time
	CheckedAt    time.Time
}

// sidecarWatch holds the probe and what it last heard.
type sidecarWatch struct {
	probe SidecarProbe
	// first and every stand in for the ping timing in a test; zero is
	// each constant.
	first, every time.Duration
	mu           sync.Mutex
	last         SidecarStatusDTO
}

// SidecarStatus answers the sidecar's last state, administrators only.
func (l *Ingest) SidecarStatus(uc *UserCtx) (SidecarStatusDTO, error) {
	if !uc.Admin {
		return SidecarStatusDTO{}, &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	if l.sidecar.probe == nil {
		return SidecarStatusDTO{State: SidecarNotConfigured}, nil
	}
	l.sidecar.mu.Lock()
	defer l.sidecar.mu.Unlock()
	if l.sidecar.last.CheckedAt.IsZero() {
		return SidecarStatusDTO{Configured: true, State: SidecarChecking}, nil
	}
	return l.sidecar.last, nil
}

// RunSidecarProbe pings the sidecar on a timer until ctx ends, keeping
// the last answer. Never per request: a ping can take two minutes.
func (l *Ingest) RunSidecarProbe(ctx context.Context) error {
	if l.sidecar.probe == nil {
		return nil
	}
	timer := time.NewTimer(cmp.Or(l.sidecar.first, sidecarFirstPing))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		l.pingSidecar(ctx)
		timer.Reset(cmp.Or(l.sidecar.every, sidecarPingEvery))
	}
}

func (l *Ingest) pingSidecar(ctx context.Context) {
	pctx, cancel := context.WithTimeout(ctx, sidecarPingBound)
	h, err := l.sidecar.probe.Ping(pctx)
	cancel()
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	st := SidecarStatusDTO{Configured: true, CheckedAt: now}
	switch {
	case err != nil:
		st.State = SidecarUnreachable
	case h.ProbeFailed:
		// Its check confirmed a loss and replaced what it could; only a run
		// of these says the replacement does not hold.
		st.Reachable, st.State = true, SidecarFailing
		st.LaunchFailures, st.RefusedSessions = h.LaunchFailures, h.RefusedSessions
	case h.LaunchFailures > 0, h.RefusedSessions > 0, h.RetryAfter > 0:
		// Refused outranks asleep: a sidecar whose launches fail sleeps too.
		// Refused sessions read refused past their wait and beside a session
		// launched since, until one passes the sidecar's streaming proof;
		// an open wait holds every launch back, whatever opened it.
		st.Reachable, st.State = true, SidecarRefused
		st.LaunchFailures, st.RefusedSessions = h.LaunchFailures, h.RefusedSessions
		// A busy check's error is its own: a download holding the page,
		// most often while it proves a session after refused ones.
		if !h.Busy {
			st.LaunchError = h.Error
		}
	case h.BrowserIdle:
		st.Reachable, st.State = true, SidecarAsleep
	default:
		st.Reachable, st.State = true, SidecarReady
	}
	if st.Reachable && h.RetryAfter > 0 {
		st.RetryAt = now.Add(h.RetryAfter)
	}
	l.sidecar.mu.Lock()
	prev := l.sidecar.last.State
	if st.State == SidecarFailing {
		st.FailedChecks = 1
		if prev == SidecarFailing {
			st.FailedChecks = l.sidecar.last.FailedChecks + 1
		}
	}
	l.sidecar.last = st
	l.sidecar.mu.Unlock()
	// Logged as it changes, not every ping.
	switch {
	case st.FailedChecks == 2:
		l.log.Warn("attestation sidecar keeps failing its own check; check its container", "err", h.Error)
	case prev == st.State:
	case st.State == SidecarUnreachable:
		l.log.Warn("attestation sidecar did not answer its ping", "err", err)
	case st.State == SidecarRefused:
		l.log.Warn("YouTube refuses the attestation sidecar's sessions",
			"launchFailures", h.LaunchFailures, "refusedSessions", h.RefusedSessions,
			"err", st.LaunchError, "retryAfter", h.RetryAfter)
	case st.State == SidecarFailing:
		l.log.Info("attestation sidecar's check found a loss and replaced what it could", "err", h.Error)
	}
}
