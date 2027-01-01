package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// TestFileDiagnosticsDashboard drives the diagnostics query and summary
// surface: scanning a file the parser cannot read records an
// unsupported-format diagnostic the query returns and the summary counts; a
// code filter narrows the result; a non-admin is refused; and a bad cursor
// and unknown library are rejected.
func TestFileDiagnosticsDashboard(t *testing.T) {
	t.Parallel()
	broken := t.TempDir()
	if _, err := fixtures.Generate(broken,
		fixtures.Spec{
			Name: "garbage", Codec: fixtures.CodecMP3, Duration: 2 * time.Second,
			Corrupt: fixtures.CorruptGarbage,
			Tags:    map[string]string{"TITLE": "Garbage", "ARTIST": "Static", "ALBUM": "Static"},
		},
	); err != nil {
		t.Fatalf("generating corrupt fixture: %v", err)
	}
	h := newHarness(t, service.Root{Name: "broken", Path: broken})

	// The scan recorded at least one unsupported-format diagnostic.
	resp := get(t, h.ts, "/api/v1/library/diagnostics", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("diagnostics status = %d, want 200", resp.StatusCode)
	}
	page := decode[FileDiagnosticPage](t, resp)
	var found *FileDiagnostic
	for i := range page.Diagnostics {
		if page.Diagnostics[i].Code == "unsupported_format" {
			found = &page.Diagnostics[i]
		}
	}
	if found == nil {
		t.Fatalf("no unsupported-format diagnostic after scanning garbage: %+v", page.Diagnostics)
	}
	if found.Origin != "scan" || found.Path == "" || found.SeenAt.IsZero() {
		t.Fatalf("unsupported diagnostic = %+v", *found)
	}

	// The summary counts it.
	sum := decode[DiagnosticSummary](
		t, get(t, h.ts, "/api/v1/library/diagnostics/summary", h.token))
	var count int
	for _, c := range sum.Counts {
		if c.Code == "unsupported_format" {
			count += c.Count
		}
	}
	if count < 1 {
		t.Fatalf("summary unsupported-format count = %d, want >= 1", count)
	}

	// A code filter narrows: filtering to an unrecorded code drops the row,
	// and filtering to the recorded one keeps it.
	empty := decode[FileDiagnosticPage](
		t, get(t, h.ts, "/api/v1/library/diagnostics?code=legacy_only_tags", h.token))
	for _, d := range empty.Diagnostics {
		if d.Code == "unsupported_format" {
			t.Fatal("legacy-only filter leaked an unsupported-format row")
		}
	}
	kept := decode[FileDiagnosticPage](
		t, get(t, h.ts, "/api/v1/library/diagnostics?code=unsupported_format&origin=scan", h.token))
	if len(kept.Diagnostics) < 1 {
		t.Fatal("code+origin filter dropped the matching row")
	}

	// A bad cursor is rejected up front.
	resp = get(t, h.ts, "/api/v1/library/diagnostics?cursor=not+base64", h.token)
	wantStatus(t, resp, 400, "bad cursor")

	// A well-formed but unknown library is a clean 404.
	resp = get(t, h.ts,
		"/api/v1/library/diagnostics?library=lb-01JZX5N8QW3F4V9T2B7KD3M9R6", h.token)
	wantStatus(t, resp, 404, "unknown library")

	// A non-admin cannot read diagnostics.
	resp = h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "listener", "password": "long-enough-pw",
	})
	wantStatus(t, resp, 201, "create non-admin user")
	userToken := loginAs(t, h.ts, "listener", "long-enough-pw").Token
	resp = get(t, h.ts, "/api/v1/library/diagnostics", userToken)
	wantStatus(t, resp, 403, "non-admin diagnostics")
}

// The analyze pass records the decode damage it met under its own
// origin, which the origin filter selects.
func TestTheAnalyzePassRecordsUnderItsOwnOrigin(t *testing.T) {
	t.Parallel()
	damaged := t.TempDir()
	if _, err := fixtures.Generate(damaged, fixtures.Spec{
		Name: "cut-short", Codec: fixtures.CodecFLAC, Duration: 4 * time.Second,
		Corrupt: fixtures.CorruptTruncated,
		Tags:    map[string]string{"TITLE": "Cut Short", "ARTIST": "Static", "ALBUM": "Static"},
	}); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, service.Root{Name: "damaged", Path: damaged})
	analyzeAndWait(t, h)

	page := decode[FileDiagnosticPage](t, get(t, h.ts, "/api/v1/library/diagnostics?origin=analyze", h.token))
	if len(page.Diagnostics) == 0 {
		t.Fatal("the analyze pass recorded nothing under its origin for a truncated file")
	}
	for _, d := range page.Diagnostics {
		// A host with fpcalc also records the files it could not read,
		// under the same origin.
		if d.Code == "fingerprint_fallback" {
			continue
		}
		if d.Origin != "analyze" || d.Code != "corrupt_audio" || !strings.HasSuffix(d.Path, "cut-short.flac") {
			t.Errorf("origin=analyze listed %+v", d)
		}
	}
}

// Chapters joined into one MP3, the second in mono, hold audio the engine
// stops short of. The scan says so, and the code filter finds it.
func TestAJoinedMP3ListsItsUnplayedAudio(t *testing.T) {
	t.Parallel()
	src, dir := t.TempDir(), t.TempDir()
	parts, err := fixtures.Generate(src,
		fixtures.Spec{Name: "one", Codec: fixtures.CodecMP3, Duration: 2 * time.Second, Tags: map[string]string{"TITLE": "Joined"}},
		fixtures.Spec{Name: "two", Codec: fixtures.CodecMP3, Duration: 2 * time.Second, Channels: 1, Tags: map[string]string{"TITLE": "Chapter Two"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	var joined []byte
	for _, part := range parts {
		b, err := os.ReadFile(part)
		if err != nil {
			t.Fatal(err)
		}
		joined = append(joined, b...)
	}
	if err := os.WriteFile(filepath.Join(dir, "joined.mp3"), joined, 0o644); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, service.Root{Name: "joined", Path: dir})
	page := decode[FileDiagnosticPage](t, get(t, h.ts, "/api/v1/library/diagnostics?code="+string(DiagnosticCodeFilterUnplayedAudio), h.token))
	if len(page.Diagnostics) != 1 || page.Diagnostics[0].Code != "unplayed_audio" || page.Diagnostics[0].Origin != "scan" {
		t.Fatalf("diagnostics = %+v, want the joined file's unplayed audio", page.Diagnostics)
	}
}
