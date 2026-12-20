package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

type scriptedProbe struct {
	health syncsource.SidecarHealth
	err    error
	pings  atomic.Int32
}

func (p *scriptedProbe) Ping(context.Context) (syncsource.SidecarHealth, error) {
	p.pings.Add(1)
	return p.health, p.err
}

func sidecarIngest(probe SidecarProbe) *Ingest {
	in := &Ingest{core: &core{log: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	if probe != nil {
		in.sidecar.probe = probe
	}
	return in
}

var sidecarAdmin = &UserCtx{ID: "us-admin", Admin: true}

func TestTheSidecarStatusNamesWhatThePingSaid(t *testing.T) {
	cases := []struct {
		name      string
		probe     *scriptedProbe
		want      string
		reachable bool
		failures  int
		refused   int
		launchErr string
		retry     bool
	}{
		{name: "ready", probe: &scriptedProbe{}, want: SidecarReady, reachable: true},
		{name: "asleep", probe: &scriptedProbe{health: syncsource.SidecarHealth{BrowserIdle: true}},
			want: SidecarAsleep, reachable: true},
		{name: "refused, asleep too",
			probe: &scriptedProbe{health: syncsource.SidecarHealth{BrowserIdle: true, LaunchFailures: 4,
				Error: "youtube refused the session", RetryAfter: 8 * time.Minute}},
			want: SidecarRefused, reachable: true, failures: 4, launchErr: "youtube refused the session", retry: true},
		// YouTube refused the sessions it launched: every launch worked,
		// and past three in a row the next one waits.
		{name: "refused sessions",
			probe: &scriptedProbe{health: syncsource.SidecarHealth{RefusedSessions: 4,
				Error: "the last session was retired: attestation refused", RetryAfter: 8 * time.Minute}},
			want: SidecarRefused, reachable: true, refused: 4, launchErr: "the last session was retired: attestation refused", retry: true},
		// The run outlives the wait: the next download launches again.
		{name: "refused sessions past their wait",
			probe: &scriptedProbe{health: syncsource.SidecarHealth{RefusedSessions: 4,
				Error: "the last session was retired: attestation refused"}},
			want: SidecarRefused, reachable: true, refused: 4, launchErr: "the last session was retired: attestation refused"},
		// A session launched since holds only once it passes the proof.
		{name: "refused sessions beside one unproven",
			probe: &scriptedProbe{health: syncsource.SidecarHealth{RefusedSessions: 4}},
			want:  SidecarRefused, reachable: true, refused: 4},
		{name: "refused sessions, asleep too",
			probe: &scriptedProbe{health: syncsource.SidecarHealth{BrowserIdle: true, RefusedSessions: 5}},
			want:  SidecarRefused, reachable: true, refused: 5},
		// An open wait holds every launch back, whatever opened it.
		{name: "a wait alone",
			probe: &scriptedProbe{health: syncsource.SidecarHealth{Error: "the last session was retired: attestation refused",
				RetryAfter: 8 * time.Minute}},
			want: SidecarRefused, reachable: true, launchErr: "the last session was retired: attestation refused", retry: true},
		// A download proving a session after refused ones holds the page;
		// the check's own failure is not the refusal's account.
		{name: "refused sessions, the page busy",
			probe: &scriptedProbe{health: syncsource.SidecarHealth{Busy: true, RefusedSessions: 4,
				Error: "ping probe failed while the session was busy: context deadline exceeded"}},
			want: SidecarRefused, reachable: true, refused: 4},
		{name: "its check failed behind refused sessions",
			probe: &scriptedProbe{health: syncsource.SidecarHealth{ProbeFailed: true, RefusedSessions: 2, Error: "page crashed"}},
			want:  SidecarFailing, reachable: true, refused: 2},
		{name: "its check failed", probe: &scriptedProbe{health: syncsource.SidecarHealth{ProbeFailed: true, Error: "browser gone"}},
			want: SidecarFailing, reachable: true},
		{name: "no answer", probe: &scriptedProbe{err: errors.New("connection refused")}, want: SidecarUnreachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := sidecarIngest(tc.probe)
			before := time.Now()
			in.pingSidecar(context.Background())
			got, err := in.SidecarStatus(sidecarAdmin)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Configured || got.State != tc.want || got.Reachable != tc.reachable {
				t.Errorf("status = %+v, want configured, %s, reachable %v", got, tc.want, tc.reachable)
			}
			if got.LaunchFailures != tc.failures || got.RefusedSessions != tc.refused || got.LaunchError != tc.launchErr {
				t.Errorf("launch failures %d, refused sessions %d, %q; want %d, %d, %q",
					got.LaunchFailures, got.RefusedSessions, got.LaunchError, tc.failures, tc.refused, tc.launchErr)
			}
			if got.CheckedAt.Before(before) {
				t.Errorf("checked at %v, before the ping", got.CheckedAt)
			}
			if tc.retry != !got.RetryAt.IsZero() || (tc.retry && got.RetryAt.Sub(got.CheckedAt) != 8*time.Minute) {
				t.Errorf("retry at %v (checked %v), want retry %v eight minutes on", got.RetryAt, got.CheckedAt, tc.retry)
			}
		})
	}
}

func TestAFailedCheckCountsUntilTheSidecarRecovers(t *testing.T) {
	probe := &scriptedProbe{health: syncsource.SidecarHealth{ProbeFailed: true}}
	in := sidecarIngest(probe)
	for want := 1; want <= 2; want++ {
		in.pingSidecar(context.Background())
		if got, _ := in.SidecarStatus(sidecarAdmin); got.State != SidecarFailing || got.FailedChecks != want {
			t.Fatalf("check %d: %+v, want failing with %d failed checks", want, got, want)
		}
	}
	probe.health = syncsource.SidecarHealth{}
	in.pingSidecar(context.Background())
	probe.health = syncsource.SidecarHealth{ProbeFailed: true}
	in.pingSidecar(context.Background())
	if got, _ := in.SidecarStatus(sidecarAdmin); got.FailedChecks != 1 {
		t.Errorf("a failure after a recovery counts %d, want 1", got.FailedChecks)
	}
}

func TestTheSidecarStatusBeforeAnyPing(t *testing.T) {
	got, err := sidecarIngest(nil).SidecarStatus(sidecarAdmin)
	if err != nil || got.Configured || got.State != SidecarNotConfigured {
		t.Errorf("no sidecar = %+v, %v; want not configured", got, err)
	}
	got, err = sidecarIngest(&scriptedProbe{}).SidecarStatus(sidecarAdmin)
	if err != nil || !got.Configured || got.State != SidecarChecking || !got.CheckedAt.IsZero() {
		t.Errorf("unpinged sidecar = %+v, %v; want configured and checking", got, err)
	}
}

func TestTheSidecarStatusIsForAdministrators(t *testing.T) {
	_, err := sidecarIngest(&scriptedProbe{}).SidecarStatus(&UserCtx{ID: "us-x"})
	if KindOf(err) != KindForbidden {
		t.Errorf("a listener read the sidecar status: %v", err)
	}
}

func TestTheSidecarProbePingsOnItsTimerUntilStopped(t *testing.T) {
	probe := &scriptedProbe{}
	in := sidecarIngest(probe)
	in.sidecar.first, in.sidecar.every = time.Millisecond, 5*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- in.RunSidecarProbe(ctx) }()
	deadline := time.After(10 * time.Second)
	for probe.pings.Load() < 3 {
		select {
		case <-deadline:
			t.Fatalf("pinged %d times", probe.pings.Load())
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, _ := in.SidecarStatus(sidecarAdmin); got.State != SidecarReady {
		t.Errorf("state %q after pings, want ready", got.State)
	}
}
