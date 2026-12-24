package service

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/pace"
)

// Limits saved before a restart hold from its start, and a save of any other
// setting leaves them as they are.
func TestTransferLimitsHoldFromTheStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx, svc, admin, closeService := openServiceAt(t, dir, nil)
	want := TransferLimits{MaxServeKbps: 8, MaxServePerUserKbps: 5000, MaxFetchKbps: 9000}
	if _, err := svc.Settings.TransferLimitsPut(ctx, admin, want); err != nil {
		t.Fatal(err)
	}
	closeService()

	pacer := pace.New()
	ctx, svc, admin, closeService = openServiceAt(t, dir, func(cfg *Config) { cfg.Pacer = pacer })
	defer closeService()
	if got := svc.Settings.TransferLimitsGet(ctx); got != want {
		t.Errorf("the limits after a restart = %+v, want %+v", got, want)
	}
	if !holds(t, pacer) {
		t.Error("a download after a restart is not held to the limit saved before it")
	}
	keep := 3
	if _, err := svc.Settings.AdminSettingsPut(ctx, admin, AdminSettingsChange{BackupKeepCount: &keep}); err != nil {
		t.Fatal(err)
	}
	if !holds(t, pacer) {
		t.Error("saving another setting let downloads go")
	}
	if _, err := svc.Settings.TransferLimitsPut(ctx, admin, TransferLimits{}); err != nil {
		t.Fatal(err)
	}
	if holds(t, pacer) {
		t.Error("a download is held with the limit off")
	}
}

// holds reports whether 100 KB, which 8 kbit/s takes minutes over, have to
// wait to go out.
func holds(t *testing.T, p *pace.Pacer) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	w, done := p.Download(ctx, httptest.NewRecorder(), pace.Download{})
	defer done()
	_, err := w.Write(make([]byte, 100<<10))
	return errors.Is(err, context.DeadlineExceeded)
}
