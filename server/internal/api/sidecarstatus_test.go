package api

import (
	"context"
	"testing"

	"github.com/colespringer/waxdeck/server/internal/service"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

type quietSidecar struct{}

func (quietSidecar) Ping(context.Context) (syncsource.SidecarHealth, error) {
	return syncsource.SidecarHealth{}, nil
}

// The sidecar's health is an administrator's read, never the open /health.
func TestTheSidecarStatusIsAdministrative(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	st := decode[SidecarStatus](t, get(t, h.ts, "/api/v1/admin/sidecar", h.token))
	if st.Configured || st.State != SidecarStatusStateNotConfigured || st.CheckedAt != nil {
		t.Fatalf("no sidecar = %+v, want not configured", st)
	}

	resp := h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "pip", "password": testPassword,
	})
	if resp.StatusCode != 201 {
		resp.Body.Close()
		t.Fatalf("create user status = %d, want 201", resp.StatusCode)
	}
	resp.Body.Close()
	pip := loginAs(t, h.ts, "pip", testPassword)
	wantStatus(t, get(t, h.ts, "/api/v1/admin/sidecar", pip.Token), 403, "a listener reads the sidecar status")
}

// A configured sidecar reads as checking until its first ping answers.
func TestAConfiguredSidecarIsCheckingUntilItsFirstPing(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(c *service.Config) {
		c.SidecarProbe = quietSidecar{}
	})
	st := decode[SidecarStatus](t, get(t, h.ts, "/api/v1/admin/sidecar", h.token))
	if !st.Configured || st.State != SidecarStatusStateChecking || st.Reachable {
		t.Fatalf("unpinged sidecar = %+v, want configured and checking", st)
	}
}
