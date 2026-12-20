package api

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// refusingSource fails every lookup, as a lookup service refusing the
// server does.
type refusingSource struct{}

var errRefused = errors.New("lookup refused")

func (refusingSource) ReleaseByMBID(context.Context, string) (*match.Release, error) {
	return nil, errRefused
}

func (refusingSource) ReleasesByGroup(context.Context, string) ([]*match.Release, error) {
	return nil, errRefused
}

func (refusingSource) LookupFingerprint(context.Context, match.Fingerprint) ([]match.FingerprintHit, error) {
	return nil, errRefused
}

func (refusingSource) SearchReleases(context.Context, string, string, int) ([]*match.Release, error) {
	return nil, errRefused
}

func (refusingSource) SearchRecordings(context.Context, string, string, string, string) (match.RecordingSearch, error) {
	return match.RecordingSearch{}, errRefused
}

// The queue listing and the entry's detail say where its identification
// stands while it runs, and why it ended with no answer once every
// attempt failed.
func TestReviewEntriesSayWhereIdentificationStands(t *testing.T) {
	t.Parallel()
	h := newHarnessWith(t, func(cfg *service.Config) {
		cfg.MatchSource = refusingSource{}
		for i := range cfg.Roots {
			cfg.Roots[i].Managed = true
		}
	})
	paths, err := fixtures.Generate(filepath.Join(t.TempDir(), "up"), fixtures.Spec{
		Name: "refused", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": "Refused", "ARTIST": "Nobody Answers"},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := *uploadFile(t, h, h.token, paths[0], "music", "").ReviewEntryId
	read := func() (listed, detail map[string]any) {
		t.Helper()
		page := decodeStatus[map[string]any](t, reqAs(t, h, "GET", "/api/v1/review/queue", h.token, nil), 200, "queue")
		entries, _ := page["entries"].([]any)
		for _, e := range entries {
			if m, _ := e.(map[string]any); m["id"] == id {
				listed = m
			}
		}
		if listed == nil {
			t.Fatal("the entry is not listed")
		}
		return listed, decodeStatus[map[string]any](t, reqAs(t, h, "GET", "/api/v1/review/queue/"+id, h.token, nil), 200, "entry")
	}
	listed, detail := read()
	for name, m := range map[string]map[string]any{"listed": listed, "detail": detail} {
		if m["identifyState"] != "queued" || m["identifyFailure"] != nil {
			t.Errorf("%s before its job ran: identifyState %v, identifyFailure %v; want queued and none",
				name, m["identifyState"], m["identifyFailure"])
		}
	}
	// One attempt left: it fails, and the job is spent.
	if _, err := h.store.Writer().ExecContext(context.Background(), `UPDATE match_queue SET attempts = 4`); err != nil {
		t.Fatal(err)
	}
	h.svc.Ingest.DrainMatchQueue(context.Background())
	listed, detail = read()
	for name, m := range map[string]map[string]any{"listed": listed, "detail": detail} {
		if m["identifying"] != false || m["identifyState"] != nil || m["identifyFailure"] != "exhausted" {
			t.Errorf("%s after the last attempt failed: identifying %v, identifyState %v, identifyFailure %v; want done and exhausted",
				name, m["identifying"], m["identifyState"], m["identifyFailure"])
		}
	}
}
