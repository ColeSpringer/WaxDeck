package api

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxdeck/fixtures"

	"github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// TestHealthSweepAndIssues drives a full health sweep over the demo
// library (whose fixtures carry no art, genre, year, or lyrics) and
// checks the summary, the per-rule issue listing with its keyset
// cursor, and the bulk-fix queue.
func TestHealthSweepAndIssues(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()

	// The sweep endpoint queues; the worker is wired in main, so the
	// test asserts the flag and then drives the sweep synchronously
	// through the service handle.
	resp := h.postJSON(t, "/api/v1/library/health/sweep", nil)
	if resp.StatusCode != 202 {
		t.Fatalf("sweep status = %d, want 202", resp.StatusCode)
	}
	resp.Body.Close()
	if !h.svc.Health.SweepRequested(ctx) {
		t.Fatal("sweep request flag not set")
	}
	if sum := decode[HealthSummary](t, get(t, h.ts, "/api/v1/library/health", h.token)); sum.Sweeping == nil || !*sum.Sweeping {
		t.Fatalf("sweeping = %v while the request waits, want true", sum.Sweeping)
	}
	if err := h.svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatalf("sweeping: %v", err)
	}
	if h.svc.Health.SweepRequested(ctx) {
		t.Fatal("sweep request flag not cleared")
	}

	resp = get(t, h.ts, "/api/v1/library/health", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("health status = %d", resp.StatusCode)
	}
	sum := decode[HealthSummary](t, resp)
	if sum.WarmingUp {
		t.Fatal("warmingUp after a completed sweep")
	}
	if sum.TotalItems != 4 || sum.EvaluatedItems != 4 {
		t.Fatalf("total/evaluated = %d/%d, want 4/4", sum.TotalItems, sum.EvaluatedItems)
	}
	if sum.SweptAt == nil {
		t.Fatal("no sweptAt after a sweep")
	}
	if sum.Sweeping == nil || *sum.Sweeping {
		t.Fatalf("sweeping = %v after the sweep, want false", sum.Sweeping)
	}
	if sum.Score >= 100 {
		t.Fatalf("score = %v, want under 100 for an unenriched library", sum.Score)
	}
	counts := map[string]int{}
	fixable := map[string]bool{}
	for _, r := range sum.Rules {
		counts[r.Rule] = r.Failing
		fixable[r.Rule] = r.Fixable
	}
	for _, rule := range []string{"missing-art", "missing-genre", "missing-year", "missing-lyrics"} {
		if counts[rule] != 4 {
			t.Fatalf("%s failing = %d, want 4 (rules: %+v)", rule, counts[rule], sum.Rules)
		}
	}
	if fixable["corrupt-audio"] || fixable["legacy-tags"] || fixable["missing-year"] {
		t.Fatalf("unfixable rules flagged fixable: %+v", fixable)
	}

	// The issues worklist, filtered to one rule and keyset-paged.
	resp = get(t, h.ts, "/api/v1/library/health/issues?rule=missing-genre&limit=3", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("issues status = %d", resp.StatusCode)
	}
	page := decode[HealthIssuePage](t, resp)
	if len(page.Items) != 3 || page.NextCursor == nil {
		t.Fatalf("first page = %d items, cursor %v", len(page.Items), page.NextCursor)
	}
	seen := map[string]bool{}
	for _, it := range page.Items {
		seen[it.Pid] = true
		if it.MediaType != "music" {
			t.Fatalf("issue mediaType = %q", it.MediaType)
		}
		has := false
		for _, r := range it.Rules {
			if r == "missing-genre" {
				has = true
			}
		}
		if !has {
			t.Fatalf("filtered issue %q lacks the rule: %v", it.Pid, it.Rules)
		}
	}
	resp = get(t, h.ts, "/api/v1/library/health/issues?rule=missing-genre&limit=3&cursor="+url.QueryEscape(*page.NextCursor), h.token)
	page2 := decode[HealthIssuePage](t, resp)
	if len(page2.Items) != 1 || page2.NextCursor != nil {
		t.Fatalf("second page = %d items, cursor %v", len(page2.Items), page2.NextCursor)
	}
	for _, it := range page2.Items {
		if seen[it.Pid] {
			t.Fatalf("pid %q repeated across pages", it.Pid)
		}
		seen[it.Pid] = true
	}
	if len(seen) != 4 {
		t.Fatalf("paged pids = %d distinct, want 4", len(seen))
	}

	// A garbage cursor answers invalid-request.
	resp = get(t, h.ts, "/api/v1/library/health/issues?cursor=garbage", h.token)
	if resp.StatusCode != 400 {
		t.Fatalf("garbage cursor status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// Rules with no automated fix refuse by name.
	resp = h.postJSON(t, "/api/v1/library/health/fix", map[string]any{"rule": "corrupt-audio"})
	if resp.StatusCode != 400 {
		t.Fatalf("corrupt-audio fix status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// A rule this install cannot fix says why and refuses: no contact,
	// so nothing may ask MusicBrainz for genres.
	for _, r := range sum.Rules {
		if r.Rule == "missing-genre" && (r.Fixable || r.FixBlocked == nil || *r.FixBlocked != HealthRuleCountFixBlockedNeedsContact) {
			t.Fatalf("missing-genre = %+v, want unfixable for want of a contact", r)
		}
		if r.Rule == "write-unsynced" && (!r.Fixable || r.FixBlocked != nil) {
			t.Fatalf("write-unsynced = %+v, want fixable", r)
		}
	}
	resp = h.postJSON(t, "/api/v1/library/health/fix", map[string]any{"rule": "missing-genre"})
	wantStatus(t, resp, 400, "a blocked rule's fix")

	// A write-back retry runs as a task that reports what it did: an
	// item whose file already carries its values is no fill, and one a
	// catalog-only edit left behind is written and counted.
	fixOne := func(pid string) map[string]any {
		t.Helper()
		resp := h.postJSON(t, "/api/v1/library/health/fix", map[string]any{
			"rule": "write-unsynced", "itemPids": []string{pid},
		})
		if resp.StatusCode != 202 {
			t.Fatalf("write-unsynced fix status = %d, want 202", resp.StatusCode)
		}
		fix := decode[HealthFixResult](t, resp)
		if fix.Queued != 1 || fix.TaskId == nil || fix.JobPid != nil {
			t.Fatalf("fix = %+v, want one item on a task", fix)
		}
		for h.svc.Tools.DrainLongToolTasks(ctx) {
		}
		task := decode[ToolTask](t, get(t, h.ts, "/api/v1/tools/tasks/"+*fix.TaskId, h.token))
		if task.State != "done" || task.Summary == nil || (*task.Summary)["attempted"] != float64(1) ||
			(*task.Summary)["rule"] != "write-unsynced" {
			t.Fatalf("task = %+v (summary %v), want the one item attempted", task, task.Summary)
		}
		return *task.Summary
	}
	pid := page.Items[0].Pid
	if sum := fixOne(pid); sum["filled"] != float64(0) || sum["skipped"].(map[string]any)["already in sync"] != float64(1) {
		t.Fatalf("summary %v, want the in-sync item skipped", sum)
	}
	wantStatus(t, h.patchJSON(t, "/api/v1/items/"+pid+"/metadata", map[string]any{
		"fields": map[string]string{"comment": "written later"},
	}), 200, "a catalog-only edit")
	if sum := fixOne(pid); sum["filled"] != float64(1) {
		t.Fatalf("summary %v, want the edit written back", sum)
	}
}

// stubLyricist answers lyrics for one title and holds every answer at
// its gate until the test lets it go.
type stubLyricist struct {
	title string
	gate  chan struct{}
	asked chan struct{}
}

func (p *stubLyricist) Name() string                    { return "stublyrics" }
func (p *stubLyricist) Capabilities() enrich.Capability { return enrich.CapLyrics }
func (p *stubLyricist) Enrich(ctx context.Context, req enrich.Request) (*enrich.Candidate, error) {
	select {
	case p.asked <- struct{}{}:
	default:
	}
	select {
	case <-p.gate:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if req.Title != p.title {
		return nil, nil
	}
	return &enrich.Candidate{Lyrics: &model.Lyrics{Unsynced: "la la la"}}, nil
}

// A fix of missing lyrics runs the catalog's lyrics pass as a job the
// administrator can follow, refuses a second while it runs, and on
// finishing re-checks the rule and says what it filled.
func TestHealthFixStartsEnrichJob(t *testing.T) {
	t.Parallel()
	stub := &stubLyricist{title: "Alpha Song", gate: make(chan struct{}), asked: make(chan struct{}, 1)}
	h := newHarnessWith(t, func(c *service.Config) {
		c.EnrichmentProviders = []enrich.Provider{stub}
	})
	ctx := context.Background()
	if err := h.svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	since := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server", h.token)).NextSince

	resp := h.postJSON(t, "/api/v1/library/health/fix", map[string]any{"rule": "missing-lyrics"})
	if resp.StatusCode != 202 {
		t.Fatalf("fix status = %d, want 202", resp.StatusCode)
	}
	fix := decode[HealthFixResult](t, resp)
	if fix.Queued != 4 || fix.JobPid == nil || !strings.HasPrefix(*fix.JobPid, "jb-") || fix.TaskId != nil {
		t.Fatalf("fix = %+v, want the four failing items on a catalog job", fix)
	}
	<-stub.asked
	resp = h.postJSON(t, "/api/v1/library/health/fix", map[string]any{"rule": "missing-lyrics"})
	wantStatus(t, resp, 409, "a second fix while the pass runs")
	fixing := func() bool {
		sum := decode[HealthSummary](t, get(t, h.ts, "/api/v1/library/health", h.token))
		for _, r := range sum.Rules {
			if r.Rule == "missing-lyrics" {
				return r.Fixing
			}
		}
		t.Fatal("no missing-lyrics in the summary")
		return false
	}
	if !fixing() {
		t.Fatal("the summary does not say missing-lyrics is fixing while its pass runs")
	}
	close(stub.gate)

	row := waitForNotificationRow(t, h, "health-fix-finished")
	if row.TargetPid == nil || *row.TargetPid != *fix.JobPid || !strings.Contains(row.Body, "Filled 1 of 4") {
		t.Fatalf("row = %+v, want the job's fix filling one of four", row)
	}
	var sawJob, sawHealth bool
	for _, ev := range decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server?since="+since, h.token)).Events {
		sawJob = sawJob || (ev.Kind == "job" && ev.Pid != nil && *ev.Pid == *fix.JobPid)
		sawHealth = sawHealth || ev.Kind == "health"
	}
	if !sawJob || !sawHealth {
		t.Fatalf("stream: job marker %v, health marker %v; want both", sawJob, sawHealth)
	}
	issues := decode[HealthIssuePage](t, get(t, h.ts, "/api/v1/library/health/issues?rule=missing-lyrics", h.token))
	if len(issues.Items) != 3 {
		t.Fatalf("still missing lyrics = %d, want the three nothing answered for", len(issues.Items))
	}
	deadline := time.Now().Add(10 * time.Second)
	for fixing() {
		if time.Now().After(deadline) {
			t.Fatal("missing-lyrics still reads as fixing after its re-check")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitForNotificationRow waits for the admin's inbox to hold a row for event.
func waitForNotificationRow(t *testing.T, h *harness, event string) Notification {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		page := decode[NotificationPage](t, get(t, h.ts, "/api/v1/users/me/notifications?limit=100", h.token))
		for _, n := range page.Notifications {
			if n.Event == event {
				return n
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s row reached the inbox", event)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// An analyzed file whose header states half its audio fails
// duration-mismatch, and its issue row carries both lengths; the honest
// demo files do not.
func TestHealthFlagsAHeaderThatMisstatesTheAudio(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	paths, err := fixtures.Generate(filepath.Join(h.library, "Half Artist", "Half Album"), fixtures.Spec{
		Name: "Half Song", Codec: fixtures.CodecFLAC, Duration: 8 * time.Second,
		Tags: map[string]string{"TITLE": "Half Song", "ARTIST": "Half Artist", "ALBUM": "Half Album"},
	})
	if err != nil {
		t.Fatal(err)
	}
	understateFLAC(t, paths[0], 1, 2)
	h.rescanAndWait(t)
	analyzeAndWait(t, h)
	if err := h.svc.Health.SweepHealth(ctx); err != nil {
		t.Fatalf("sweeping: %v", err)
	}

	sum := decode[HealthSummary](t, get(t, h.ts, "/api/v1/library/health", h.token))
	var rule *HealthRuleCount
	for i := range sum.Rules {
		if sum.Rules[i].Rule == "duration-mismatch" {
			rule = &sum.Rules[i]
		}
	}
	if rule == nil || rule.Failing != 1 || rule.Fixable {
		t.Fatalf("duration-mismatch in the summary = %+v, want one failing, not fixable", rule)
	}
	page := decode[HealthIssuePage](t, get(t, h.ts, "/api/v1/library/health/issues?rule=duration-mismatch", h.token))
	if len(page.Items) != 1 || page.Items[0].Title != "Half Song" {
		t.Fatalf("duration-mismatch issues = %+v, want Half Song alone", page.Items)
	}
	d := page.Items[0].Detail
	if d == nil || d.HeaderMs == nil || d.DecodedMs == nil || *d.HeaderMs != 4000 || *d.DecodedMs != 8000 {
		t.Fatalf("issue detail = %+v, want header 4000 ms and audio 8000 ms", d)
	}
	if d.PartIndex != nil || (d.WholeFile != nil && *d.WholeFile) {
		t.Errorf("a track's own file named part %v, whole file %v", d.PartIndex, d.WholeFile)
	}

	// A header fixed since the sweep: the row and the lengths the sweep
	// saw stand until the next one, which clears them.
	understateFLAC(t, paths[0], 2, 1)
	h.rescanAndWait(t)
	page = decode[HealthIssuePage](t, get(t, h.ts, "/api/v1/library/health/issues?rule=duration-mismatch", h.token))
	if len(page.Items) != 1 || page.Items[0].Detail == nil || *page.Items[0].Detail.HeaderMs != 4000 {
		t.Fatalf("after the fix, issues = %+v, want the swept row with its lengths", page.Items)
	}
	analyzeAndWait(t, h)
	if err := h.svc.Health.SweepHealth(ctx); err != nil {
		t.Fatalf("sweeping: %v", err)
	}
	page = decode[HealthIssuePage](t, get(t, h.ts, "/api/v1/library/health/issues?rule=duration-mismatch", h.token))
	if len(page.Items) != 0 {
		t.Fatalf("after the next sweep, issues = %+v, want none", page.Items)
	}
}

// A multi-file book answers for every part, not only the one its path
// names: its third part's header states half of its 6 s.
func TestHealthFindsAMisstatedPartOfABook(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	paths := flacBook(t, filepath.Join(h.library, "book"), "Book Author", "The Book", []bookPart{
		{"01 - Part One", "1", 4 * time.Second, 0},
		{"02 - Part Two", "2", 5 * time.Second, 0},
		{"03 - Part Three", "3", 6 * time.Second, 0},
	})
	understateFLAC(t, paths[2], 1, 2)
	// A copy of the misstated part joins the book as a copy, never as a
	// fourth part.
	copied := filepath.Join(h.library, "copied part")
	if err := os.MkdirAll(copied, 0o755); err != nil {
		t.Fatal(err)
	}
	part, err := os.ReadFile(paths[2])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copied, "Part Three (copy).flac"), part, 0o644); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	analyzeAndWait(t, h)
	if err := h.svc.Health.SweepHealth(ctx); err != nil {
		t.Fatalf("sweeping: %v", err)
	}

	page := decode[HealthIssuePage](t, get(t, h.ts, "/api/v1/library/health/issues?rule=duration-mismatch", h.token))
	if len(page.Items) != 1 || page.Items[0].MediaType != "audiobook" {
		t.Fatalf("duration-mismatch issues = %+v, want the book", page.Items)
	}
	d := page.Items[0].Detail
	if d == nil || d.HeaderMs == nil || d.DecodedMs == nil ||
		*d.HeaderMs < 2900 || *d.HeaderMs > 3100 || *d.DecodedMs < 5900 || *d.DecodedMs > 6100 {
		t.Fatalf("issue detail = %+v, want part three's 3 s header over 6 s of audio", d)
	}
	if d.PartIndex == nil || *d.PartIndex != 2 {
		t.Errorf("issue detail names part %v, want 2", d.PartIndex)
	}
}

// A one-file book with a copy is still one file to health: its finding
// names no part, since the copy is not one.
func TestHealthNamesNoPartForACopiedOneFileBook(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	staged := t.TempDir()
	paths := flacBook(t, filepath.Join(staged, "Solo Author", "Solo Book"), "Solo Author", "Solo Book", []bookPart{
		{"Solo Book", "", 6 * time.Second, 0},
	})
	understateFLAC(t, paths[0], 1, 2)
	for _, dir := range []string{"solo", "solo copy"} {
		if err := os.CopyFS(filepath.Join(h.library, dir), os.DirFS(staged)); err != nil {
			t.Fatal(err)
		}
	}
	h.rescanAndWait(t)
	analyzeAndWait(t, h)
	if err := h.svc.Health.SweepHealth(ctx); err != nil {
		t.Fatalf("sweeping: %v", err)
	}

	page := decode[HealthIssuePage](t, get(t, h.ts, "/api/v1/library/health/issues?rule=duration-mismatch", h.token))
	if len(page.Items) != 1 || page.Items[0].MediaType != "audiobook" {
		t.Fatalf("duration-mismatch issues = %+v, want the one book", page.Items)
	}
	if d := page.Items[0].Detail; d == nil || d.PartIndex != nil {
		t.Fatalf("issue detail = %+v, want no part named for a one-file book", d)
	}
}

// A cue-carved track is flagged for the file it is cut from, and says the
// lengths are that whole file's rather than its own.
func TestHealthNamesTheWholeFileACarvedTrackIsCutFrom(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	ripDir := filepath.Join(h.library, "Rip Artist", "Rip Album")
	paths, err := fixtures.Generate(ripDir, fixtures.Spec{
		Name: "Rip Album", Codec: fixtures.CodecFLAC, Duration: 8 * time.Second,
		Tags: map[string]string{"TITLE": "Rip Album", "ALBUM": "Rip Album", "ARTIST": "Rip Artist", "ALBUMARTIST": "Rip Artist"},
	})
	if err != nil {
		t.Fatal(err)
	}
	understateFLAC(t, paths[0], 1, 2)
	sheet := "PERFORMER \"Rip Artist\"\nTITLE \"Rip Album\"\nFILE \"Rip Album.flac\" WAVE\n" +
		"  TRACK 01 AUDIO\n    TITLE \"Rip One\"\n    INDEX 01 00:00:00\n" +
		"  TRACK 02 AUDIO\n    TITLE \"Rip Two\"\n    INDEX 01 00:02:00\n"
	if err := os.WriteFile(filepath.Join(ripDir, "Rip Album.cue"), []byte(sheet), 0o644); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	analyzeAndWait(t, h)
	if err := h.svc.Health.SweepHealth(ctx); err != nil {
		t.Fatalf("sweeping: %v", err)
	}

	page := decode[HealthIssuePage](t, get(t, h.ts, "/api/v1/library/health/issues?rule=duration-mismatch", h.token))
	if len(page.Items) != 2 {
		t.Fatalf("duration-mismatch issues = %+v, want both carved tracks", page.Items)
	}
	// The lengths are the sweep's: a header fixed since changes nothing
	// until the next one.
	understateFLAC(t, paths[0], 2, 1)
	h.rescanAndWait(t)
	page = decode[HealthIssuePage](t, get(t, h.ts, "/api/v1/library/health/issues?rule=duration-mismatch", h.token))
	if len(page.Items) != 2 {
		t.Fatalf("duration-mismatch issues after the fix = %+v, want both swept rows", page.Items)
	}
	for _, it := range page.Items {
		d := it.Detail
		if d == nil || d.HeaderMs == nil || *d.HeaderMs != 4000 || d.DecodedMs == nil || *d.DecodedMs != 8000 ||
			d.WholeFile == nil || !*d.WholeFile {
			t.Errorf("%s detail = %+v, want the whole file's 4 s header over 8 s", it.Title, d)
		}
	}
}

// TestHealthAdminGates checks that the mutating and audit-priced
// surfaces are admin-only while the dashboard reads stay open to every
// authenticated user.
func TestHealthAdminGates(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	resp := h.postJSON(t, "/api/v1/users", map[string]any{"username": "sam", "password": testPassword})
	if resp.StatusCode != 201 {
		t.Fatalf("creating user: status %d", resp.StatusCode)
	}
	resp.Body.Close()
	sam := loginAs(t, h.ts, "sam", testPassword).Token

	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/library/health/sweep", nil},
		{"POST", "/api/v1/library/health/fix", map[string]any{"rule": "missing-genre"}},
		{"GET", "/api/v1/library/duplicates", nil},
		{"POST", "/api/v1/library/duplicates/merge", map[string]any{
			"entityType": "artist", "survivorPid": "01ARZ3NDEKTSV4RRFFQ69G5FAV",
			"loserPids": []string{"01BX5ZZKBKACTAV9WEVGEMMVRZ"}}},
		{"GET", "/api/v1/library/upgrades", nil},
		{"POST", "/api/v1/library/upgrades/resolve", map[string]any{
			"keepItemPid":    "tr-01ARZ3NDEKTSV4RRFFQ69G5FAV",
			"removeItemPids": []string{"tr-01BX5ZZKBKACTAV9WEVGEMMVRZ"}}},
		{"GET", "/api/v1/library/enrichment", nil},
		{"POST", "/api/v1/library/enrichment/run", map[string]any{}},
	} {
		resp := reqAs(t, h, tc.method, tc.path, sam, tc.body)
		if resp.StatusCode != 403 {
			t.Fatalf("%s %s as non-admin: status %d, want 403", tc.method, tc.path, resp.StatusCode)
		}
		resp.Body.Close()
	}

	// The health dashboard reads are for everyone.
	resp = get(t, h.ts, "/api/v1/library/health", sam)
	if resp.StatusCode != 200 {
		t.Fatalf("health as non-admin: status %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
	resp = get(t, h.ts, "/api/v1/library/health/issues", sam)
	if resp.StatusCode != 200 {
		t.Fatalf("issues as non-admin: status %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
}

// TestDuplicatesListAndMerge seeds two artist spellings the audit's
// collation-key check groups ("Dupe Artist" vs "The Dupe Artist"),
// merges them through the API, and checks the group resolves.
func TestDuplicatesListAndMerge(t *testing.T) {
	t.Parallel()
	dupes := t.TempDir()
	specs := []fixtures.Spec{
		{Name: "echo", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: map[string]string{
			"TITLE": "Echo Song", "ARTIST": "Dupe Artist", "ALBUM": "Dupe Album"}},
		{Name: "foxtrot", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: map[string]string{
			"TITLE": "Foxtrot Song", "ARTIST": "The Dupe Artist", "ALBUM": "Other Album"}},
	}
	if _, err := fixtures.Generate(dupes, specs...); err != nil {
		t.Fatalf("generating duplicate fixtures: %v", err)
	}
	h := newHarness(t, service.Root{Name: "dupes", Path: dupes})

	resp := get(t, h.ts, "/api/v1/library/duplicates", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("duplicates status = %d", resp.StatusCode)
	}
	groups := decode[DuplicateGroups](t, resp).Groups
	var grp *DuplicateGroup
	for i := range groups {
		if groups[i].EntityType == "artist" && len(groups[i].Losers) == 1 {
			grp = &groups[i]
			break
		}
	}
	if grp == nil {
		t.Fatalf("no duplicate artist group in %+v", groups)
	}
	if grp.Survivor.Name == "" || grp.Losers[0].Name == "" {
		t.Fatalf("group names not resolved: %+v", *grp)
	}
	if grp.Reason != "same-collation-key" || grp.Survivor.TrackCount != 1 || grp.Losers[0].TrackCount != 1 {
		t.Fatalf("group = %+v, want two one-track artists paired by their collation key", *grp)
	}

	resp = h.postJSON(t, "/api/v1/library/duplicates/merge", map[string]any{
		"entityType":  "artist",
		"survivorPid": grp.Survivor.Pid,
		"loserPids":   []string{grp.Losers[0].Pid},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("merge status = %d", resp.StatusCode)
	}
	res := decode[MergeResult](t, resp)
	if res.Merged != 1 {
		t.Fatalf("merged = %d, want 1", res.Merged)
	}

	// The group is resolved: listing again shows no artist duplicates.
	resp = get(t, h.ts, "/api/v1/library/duplicates", h.token)
	for _, g := range decode[DuplicateGroups](t, resp).Groups {
		if g.EntityType == "artist" {
			t.Fatalf("artist duplicate survived the merge: %+v", g)
		}
	}

	// The loser is gone from search; the survivor's name still finds
	// both tracks' artist entity.
	resp = get(t, h.ts, "/api/v1/library/search?q=Dupe", h.token)
	sr := decode[SearchResults](t, resp)
	if len(sr.Artists) != 1 {
		t.Fatalf("post-merge artist hits = %+v, want exactly one", sr.Artists)
	}
}

// TestReleaseGroupsMergeAndNeverFork covers the group rung the
// duplicates listing gained. Two halves, because the listing's own
// finding is not reachable on a catalog this server built: upstream
// refuses a user edit that would put one MusicBrainz id on two groups,
// and a scan of an edition carrying that id adopts it into the group
// already holding it rather than forking a twin. So the check earns its
// place for catalogs predating the mbid-first key, and what is testable
// here is the no-fork rule and the merge verb behind it.
func TestReleaseGroupsMergeAndNeverFork(t *testing.T) {
	t.Parallel()
	const rgMBID = "44444444-4444-4444-4444-444444444444"
	dupes := t.TempDir()
	if _, err := fixtures.Generate(dupes, fixtures.Spec{
		Name: "hotel", Codec: fixtures.CodecFLAC, Duration: 3 * time.Second, Tags: map[string]string{
			"TITLE": "Hotel Song", "ARTIST": "Group Twins", "ALBUM": "Loose Edition"},
	}); err != nil {
		t.Fatalf("generating the loose fixture: %v", err)
	}
	h := newHarness(t, service.Root{Name: "dupes", Path: dupes})

	// The loose group takes the id in its column, which is what
	// enrichment does: the group's own key does not move with it.
	loose := releaseGroupOf(t, h, "Hotel Song")
	resp := h.patchJSON(t, "/api/v1/entities/release-group/"+loose, map[string]any{
		"edits": map[string]string{"mbid": rgMBID},
	})
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("setting the release-group mbid status = %d: %s", resp.StatusCode, body)
	}

	// A second edition arrives carrying the same id in its tags, under
	// a title that would key a group of its own. It joins the group
	// holding the id instead, which is why the duplicate finding does
	// not arise here.
	if _, err := fixtures.Generate(dupes, fixtures.Spec{
		Name: "golf", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: map[string]string{
			"TITLE": "Golf Song", "ARTIST": "Group Twins", "ALBUM": "Keyed Edition",
			"MUSICBRAINZ_RELEASEGROUPID": rgMBID},
	}); err != nil {
		t.Fatalf("generating the keyed fixture: %v", err)
	}
	h.rescanAndWait(t)
	if keyed := releaseGroupOf(t, h, "Golf Song"); keyed != loose {
		t.Fatalf("the id-carrying edition forked group %s beside %s", keyed, loose)
	}
	resp = get(t, h.ts, "/api/v1/library/duplicates", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("duplicates status = %d", resp.StatusCode)
	}
	for _, g := range decode[DuplicateGroups](t, resp).Groups {
		if g.EntityType == "release-group" {
			t.Fatalf("release-group duplicate reported on a catalog that cannot hold one: %+v", g)
		}
	}

	// The merge verb takes the group rung, which is what a listed
	// finding would ask it to do.
	if _, err := fixtures.Generate(dupes, fixtures.Spec{
		Name: "india", Codec: fixtures.CodecFLAC, Duration: 4 * time.Second, Tags: map[string]string{
			"TITLE": "India Song", "ARTIST": "Group Twins", "ALBUM": "Third Edition"},
	}); err != nil {
		t.Fatalf("generating the third fixture: %v", err)
	}
	h.rescanAndWait(t)
	third := releaseGroupOf(t, h, "India Song")
	if third == loose {
		t.Fatalf("the third edition landed on the same group %s", loose)
	}
	resp = h.postJSON(t, "/api/v1/library/duplicates/merge", map[string]any{
		"entityType":  "release-group",
		"survivorPid": loose,
		"loserPids":   []string{third},
	})
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("release-group merge status = %d: %s", resp.StatusCode, body)
	}
	res := decode[MergeResult](t, resp)
	if res.Merged != 1 || res.ChildrenMoved == 0 {
		t.Fatalf("merge result = %+v, want one merge that re-parented an album", res)
	}
	if got := releaseGroupOf(t, h, "India Song"); got != loose {
		t.Fatalf("after the merge the third edition sits under %s, want the survivor %s", got, loose)
	}
}

// releaseGroupOf resolves the release group behind the track with the
// given title, which is two hops: an item names its album and an album
// names its group.
func releaseGroupOf(t *testing.T, h *harness, title string) string {
	t.Helper()
	for _, it := range h.items(t, "?limit=100").Items {
		if it.Title != title || it.AlbumPid == nil {
			continue
		}
		album := decode[AlbumDetail](t, get(t, h.ts, "/api/v1/albums/"+*it.AlbumPid, h.token))
		if album.ReleaseGroupPid == nil {
			t.Fatalf("album %s carries no release group", *it.AlbumPid)
		}
		return *album.ReleaseGroupPid
	}
	t.Fatalf("no track titled %q in the library", title)
	return ""
}

// TestUpgradesEndpoints exercises the listing and resolve validation.
// The harness's library holds no two encodings of one recording, so the
// listing is legitimately empty; upgrades_integration_test.go has some.
func TestUpgradesEndpoints(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := get(t, h.ts, "/api/v1/library/upgrades", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("upgrades status = %d", resp.StatusCode)
	}
	if groups := decode[UpgradeGroups](t, resp).Groups; len(groups) != 0 {
		t.Fatalf("unanalyzed library produced upgrade groups: %+v", groups)
	}

	// A malformed keeper pid refuses.
	resp = h.postJSON(t, "/api/v1/library/upgrades/resolve", map[string]any{
		"keepItemPid":    "garbage",
		"removeItemPids": []string{"tr-01ARZ3NDEKTSV4RRFFQ69G5FAV"},
	})
	if resp.StatusCode != 400 {
		t.Fatalf("bad keeper status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// A keeper listed for removal refuses.
	resp = h.postJSON(t, "/api/v1/library/upgrades/resolve", map[string]any{
		"keepItemPid":    "tr-01ARZ3NDEKTSV4RRFFQ69G5FAV",
		"removeItemPids": []string{"tr-01ARZ3NDEKTSV4RRFFQ69G5FAV"},
	})
	if resp.StatusCode != 400 {
		t.Fatalf("self-removal status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// A well-formed but unknown keeper answers not-found before
	// anything moves.
	resp = h.postJSON(t, "/api/v1/library/upgrades/resolve", map[string]any{
		"keepItemPid":    "tr-01ARZ3NDEKTSV4RRFFQ69G5FAV",
		"removeItemPids": []string{"tr-01BX5ZZKBKACTAV9WEVGEMMVRZ"},
	})
	if resp.StatusCode != 404 {
		t.Fatalf("unknown keeper status = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()
}

// TestEnrichmentStatusAndItemEnrich covers the status shape on a server
// with no injected providers and the per-item fetch's skip reporting.
func TestEnrichmentStatusAndItemEnrich(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := get(t, h.ts, "/api/v1/library/enrichment", h.token)
	if resp.StatusCode != 200 {
		t.Fatalf("enrichment status = %d", resp.StatusCode)
	}
	st := decode[EnrichmentStatus](t, resp)
	if st.Running {
		t.Fatal("running with no pass started")
	}
	// No injected providers in the harness: only the catalog built-ins.
	if len(st.Providers) != 4 {
		t.Fatalf("providers = %+v, want the four built-ins", st.Providers)
	}
	// No contact, so the catalog registered none of them: listed in the
	// order with their switches, not configured.
	for _, p := range st.Providers {
		if !p.Builtin || p.Configured || p.Enabled == nil || !*p.Enabled {
			t.Fatalf("built-in %q reported builtin=%v configured=%v enabled=%v", p.Name, p.Builtin, p.Configured, p.Enabled)
		}
	}
	if st.Coverage.Lyrics.Total != 4 || st.Coverage.Lyrics.Enriched != 0 || st.Coverage.LyricsAsked != 0 {
		t.Fatalf("lyrics = %+v, asked %d; want none of the 4 music tracks, none asked",
			st.Coverage.Lyrics, st.Coverage.LyricsAsked)
	}

	// Per-item enrich with no injected providers: nothing applies and
	// every want reports why.
	page := h.items(t, "?limit=1")
	pid := page.Items[0].Pid

	// A track marked unofficial leaves the lyrics figures, and the status
	// says how many it left out.
	if st.Coverage.LyricsExcluded != 0 {
		t.Fatalf("lyricsExcluded = %d before any mark, want 0", st.Coverage.LyricsExcluded)
	}
	resp = h.putJSON(t, "/api/v1/items/"+pid+"/release-status", map[string]any{"unofficial": true})
	wantStatus(t, resp, 200, "mark unofficial")
	resp = get(t, h.ts, "/api/v1/library/enrichment", h.token)
	marked := decode[EnrichmentStatus](t, resp)
	if marked.Coverage.LyricsExcluded != 1 || marked.Coverage.Lyrics.Total != 3 {
		t.Fatalf("after a mark: lyrics total %d, excluded %d; want 3, 1",
			marked.Coverage.Lyrics.Total, marked.Coverage.LyricsExcluded)
	}
	resp = h.putJSON(t, "/api/v1/items/"+pid+"/release-status", map[string]any{"unofficial": false})
	wantStatus(t, resp, 200, "clear unofficial")
	resp = h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{
		"want": []string{"cover", "genres", "lyrics"},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("enrich item status = %d", resp.StatusCode)
	}
	res := decode[EnrichItemResult](t, resp)
	if len(res.Applied) != 0 || len(res.Skipped) != 3 {
		t.Fatalf("enrich result = %+v, want 0 applied / 3 skipped", res)
	}

	// An unknown want refuses.
	resp = h.postJSON(t, "/api/v1/items/"+pid+"/enrich", map[string]any{"want": []string{"everything"}})
	if resp.StatusCode != 400 {
		t.Fatalf("unknown want status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()

	if st.Configured {
		t.Fatalf("configured = %v, want false without a contact", st.Configured)
	}

	// 501, and the message must name the WaxDeck knob, not upstream's.
	resp = h.postJSON(t, "/api/v1/library/enrichment/run", map[string]any{})
	if resp.StatusCode != 501 {
		t.Fatalf("enrichment run status = %d, want 501 without a contact", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "WAXDECK_ENRICHMENT_CONTACT") {
		t.Errorf("refusal does not name the WaxDeck flag: %s", body)
	}
	if strings.Contains(string(body), "WAXBIN_ENRICH_CONTACT") {
		t.Errorf("refusal passes upstream's own knob through: %s", body)
	}
}

// A duplicate group names its members as the catalog holds them, a name
// carrying the " / " the audit's sentence separates names with included.
func TestDuplicateAlbumsNameTheirMembersWhateverTheirTitles(t *testing.T) {
	t.Parallel()
	dupes := t.TempDir()
	// One album tagged in part reads as two albums of one name.
	tags := func(title string) map[string]string {
		return map[string]string{"TITLE": title, "ARTIST": "Stone Tribute", "ALBUMARTIST": "Stone Tribute",
			"ALBUM": "Hot Rocks / 1964-1971"}
	}
	tagged := tags("Gimme")
	tagged["MUSICBRAINZ_ALBUMID"] = "00000000-0000-4000-8000-0000000000b1"
	for i, spec := range []fixtures.Spec{
		{Name: "gimme", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: tagged},
		{Name: "angie", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second, Tags: tags("Angie")},
	} {
		if _, err := fixtures.Generate(filepath.Join(dupes, fmt.Sprintf("disc%d", i)), spec); err != nil {
			t.Fatal(err)
		}
	}
	h := newHarness(t, service.Root{Name: "dupes", Path: dupes})
	var grp *DuplicateGroup
	groups := decodeStatus[DuplicateGroups](t, get(t, h.ts, "/api/v1/library/duplicates", h.token), 200, "duplicates").Groups
	for i := range groups {
		if groups[i].EntityType == "album" {
			grp = &groups[i]
		}
	}
	if grp == nil {
		t.Fatalf("no duplicate album group in %+v", groups)
	}
	if grp.Survivor.Name != "Hot Rocks / 1964-1971" || len(grp.Losers) != 1 || grp.Losers[0].Name != "Hot Rocks / 1964-1971" {
		t.Fatalf("group = %+v, want both albums named", *grp)
	}
}

// The issues worklist lists only what the caller may see: an account
// granted one library reads that library's issues, never the other's, and
// pages through them with a cursor over its own rows.
func TestHealthIssuesFollowTheCallersGrants(t *testing.T) {
	t.Parallel()
	books := t.TempDir()
	if _, err := fixtures.GenerateSeriesBooks(books, "Tidewater", 3); err != nil {
		t.Fatalf("generating the series: %v", err)
	}
	h := newHarness(t, service.Root{Name: "books", Path: books})
	if err := h.svc.Health.RunHealthSweep(context.Background()); err != nil {
		t.Fatalf("sweeping: %v", err)
	}

	issues := func(token, query string) HealthIssuePage {
		t.Helper()
		resp := get(t, h.ts, "/api/v1/library/health/issues"+query, token)
		if resp.StatusCode != 200 {
			t.Fatalf("issues status = %d", resp.StatusCode)
		}
		return decode[HealthIssuePage](t, resp)
	}
	byMedia := func(page HealthIssuePage) map[string]int {
		out := map[string]int{}
		for _, it := range page.Items {
			out[string(it.MediaType)]++
		}
		return out
	}

	all := byMedia(issues(h.token, "?limit=500"))
	if all["music"] == 0 || all["audiobook"] != 3 {
		t.Fatalf("the administrator reads %v, want music and 3 audiobooks", all)
	}

	libs := decode[Libraries](t, get(t, h.ts, "/api/v1/libraries", h.token))
	var booksLib, musicLib string
	for _, lib := range libs.Libraries {
		if lib.Name == "books" {
			booksLib = lib.Pid
		} else {
			musicLib = lib.Pid
		}
	}
	granted := func(name, lib string) string {
		t.Helper()
		resp := h.postJSON(t, "/api/v1/users", map[string]any{
			"username": name, "password": name + "-pass",
			"libraryAccess": map[string]any{"mode": "granted", "libraryPids": []string{lib}},
		})
		wantStatus(t, resp, 201, "create "+name)
		return loginAs(t, h.ts, name, name+"-pass").Token
	}

	reader := granted("healthbooks", booksLib)
	if got := byMedia(issues(reader, "?limit=500")); len(got) != 1 || got["audiobook"] != 3 {
		t.Fatalf("an account granted the books library reads %v, want only its 3 audiobooks", got)
	}
	// Paged over its own rows: two, then the last, with no cursor after.
	first := issues(reader, "?limit=2")
	if len(first.Items) != 2 || first.NextCursor == nil {
		t.Fatalf("first page = %d items, cursor %v", len(first.Items), first.NextCursor)
	}
	second := issues(reader, "?limit=2&cursor="+url.QueryEscape(*first.NextCursor))
	if len(second.Items) != 1 || second.NextCursor != nil {
		t.Fatalf("second page = %d items, cursor %v", len(second.Items), second.NextCursor)
	}

	listener := granted("healthmusic", musicLib)
	if got := byMedia(issues(listener, "?limit=500")); got["audiobook"] != 0 || got["music"] != all["music"] {
		t.Fatalf("an account granted the music library reads %v, want its %d tracks", got, all["music"])
	}
}

// The health listing and summary leave out what the explicit toggle
// hides: an account with every library and no tag rules but explicit
// content off is listed neither a feed-flagged episode's issues nor
// counted them, as its item detail answers not-found for the episode,
// while one with explicit content on reads both episodes.
func TestHealthLeavesFlaggedEpisodesToExplicitContent(t *testing.T) {
	t.Parallel()
	h := newPodcastHarness(t)
	feed := newCountsFeed(t, []countsEpisode{{title: "Flagged", explicit: true}, {title: "Unflagged"}})
	show := decodeStatus[Subscription](t, h.postJSON(t, "/api/v1/podcasts", map[string]any{"url": feed.feedURL()}), 201, "subscribe").Show.Pid
	episodes := map[string]string{}
	for _, ep := range decode[EpisodePage](t, get(t, h.ts, "/api/v1/podcasts/"+show+"/episodes", h.token)).Items {
		episodes[ep.Title] = ep.Pid
	}
	if len(episodes) != 2 {
		t.Fatalf("episodes = %v, want both", episodes)
	}
	ctx := context.Background()
	if err := h.svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatalf("sweeping: %v", err)
	}
	// What a sweep writes for an episode whose file fails a check: the
	// fixture's are never fetched, so the rows are put in place.
	for title, pid := range episodes {
		if err := h.store.UpsertHealthRow(ctx, db.HealthRow{
			ItemPID: pid[strings.Index(pid, "-")+1:], MediaType: "podcast", Title: title,
			Rules: `["corrupt-audio"]`, RuleCount: 1, SweptAtNS: time.Now().UnixNano(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	_, hidden := listenerAccount(t, h, "noexplicit", false)
	_, open := listenerAccount(t, h, "explicit", true)
	wantStatus(t, reqAs(t, h, "GET", "/api/v1/items/"+episodes["Flagged"], hidden, nil), 404,
		"the flagged episode's detail without explicit content")
	listed := func(token string) map[string]bool {
		t.Helper()
		out := map[string]bool{}
		for _, it := range decodeStatus[HealthIssuePage](t, reqAs(t, h, "GET", "/api/v1/library/health/issues?limit=500", token, nil), 200, "the issues").Items {
			out[it.Pid] = true
		}
		return out
	}
	corrupt := func(token string) int {
		t.Helper()
		for _, r := range decodeStatus[HealthSummary](t, reqAs(t, h, "GET", "/api/v1/library/health", token, nil), 200, "the summary").Rules {
			if r.Rule == "corrupt-audio" {
				return r.Failing
			}
		}
		return 0
	}
	if got := listed(open); !got[episodes["Flagged"]] || !got[episodes["Unflagged"]] {
		t.Errorf("the account with explicit content lists %v, want both episodes", got)
	}
	got := listed(hidden)
	if got[episodes["Flagged"]] {
		t.Error("the account without explicit content is listed the flagged episode")
	}
	if !got[episodes["Unflagged"]] {
		t.Error("the account without explicit content is not listed the unflagged episode")
	}
	if all, mine := corrupt(h.token), corrupt(hidden); mine != all-1 {
		t.Errorf("the account without explicit content counts %d corrupt items of the %d, want the flagged one left out", mine, all)
	}
}

// A restricted account's page reads a bounded part of the index: with
// thousands of rows it cannot see ahead of its own, the first page comes
// back empty with a cursor rather than reading all of them, and the
// cursors lead on to exactly the rows it may see.
func TestHealthIssuesReadABoundedPartOfTheIndexPerPage(t *testing.T) {
	t.Parallel()
	s := newGrantsScene(t)
	ctx := context.Background()
	if err := s.h.svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatalf("sweeping: %v", err)
	}
	// Rows for items the catalog does not hold, worse than any real one
	// so they sort first: the account is offered none of them.
	for i := range 4000 {
		if err := s.h.store.UpsertHealthRow(ctx, db.HealthRow{
			ItemPID: fmt.Sprintf("01J%023d", i), MediaType: "music", Title: fmt.Sprintf("Elsewhere %04d", i),
			Rules: `["missing-art"]`, RuleCount: 9, SweptAtNS: time.Now().UnixNano(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Every demo track fails a rule (none carries art, a genre or a year),
	// so the account's own rows are its items.
	want := map[string]bool{}
	for _, it := range s.items(t, s.token, "") {
		want[it.Pid] = true
	}
	got := map[string]bool{}
	cursor, pages := "", 0
	for {
		q := "/api/v1/library/health/issues?limit=100"
		if cursor != "" {
			q += "&cursor=" + url.QueryEscape(cursor)
		}
		page := decodeStatus[HealthIssuePage](t, reqAs(t, s.h, "GET", q, s.token, nil), 200, "a page")
		pages++
		if pages == 1 && (len(page.Items) != 0 || page.NextCursor == nil) {
			t.Fatalf("the first page = %d items, cursor %v; want it cut short before the account's rows, with a cursor",
				len(page.Items), page.NextCursor)
		}
		for _, it := range page.Items {
			got[it.Pid] = true
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
		if pages > 20 {
			t.Fatal("the cursors do not end")
		}
	}
	if len(got) != len(want) {
		t.Errorf("the pages list %v, want the account's own failing items %v", got, want)
	}
	for pid := range got {
		if !want[pid] {
			t.Errorf("the pages list %s, which the account cannot see", pid)
		}
	}
}

// A page the scan budget cuts short hands back a cursor that names no row
// the caller may not see, though the row it stops on is one: the second
// library's track, failing as many rules as the rows sorting ahead of it.
// Paging on from it still reaches each of the caller's rows once.
func TestHealthIssuesCutCursorNamesNoHiddenRow(t *testing.T) {
	t.Parallel()
	s := newGrantsScene(t)
	ctx := context.Background()
	if err := s.h.svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatalf("sweeping: %v", err)
	}
	for i := range 1599 {
		if err := s.h.store.UpsertHealthRow(ctx, db.HealthRow{
			ItemPID: fmt.Sprintf("01J%023d", i), MediaType: "music", Title: fmt.Sprintf("A%04d", i),
			Rules: `["missing-art"]`, RuleCount: 9, SweptAtNS: time.Now().UnixNano(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	bare := bareULID(s.hidden.Pid)
	if err := s.h.store.UpsertHealthRow(ctx, db.HealthRow{
		ItemPID: bare, MediaType: "music", Title: "Hidden Song",
		Rules: `["missing-art"]`, RuleCount: 9, SweptAtNS: time.Now().UnixNano(),
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, it := range s.items(t, s.token, "") {
		want[it.Pid] = true
	}
	got := map[string]int{}
	cursor := ""
	for pages := 1; ; pages++ {
		q := "/api/v1/library/health/issues?limit=100"
		if cursor != "" {
			q += "&cursor=" + url.QueryEscape(cursor)
		}
		page := decodeStatus[HealthIssuePage](t, reqAs(t, s.h, "GET", q, s.token, nil), 200, "a page")
		if pages == 1 && (len(page.Items) != 0 || page.NextCursor == nil) {
			t.Fatalf("the first page = %d items, cursor %v; want it cut short on the hidden row, with a cursor",
				len(page.Items), page.NextCursor)
		}
		for _, it := range page.Items {
			got[it.Pid]++
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
		if what := cursorNames(cursor, bare, "Hidden Song"); what != "" {
			t.Errorf("page %d's cursor %q carries the hidden row's %s", pages, cursor, what)
		}
		if pages > 20 {
			t.Fatal("the cursors do not end")
		}
	}
	for pid, n := range got {
		if !want[pid] || n != 1 {
			t.Errorf("the pages list %s %d times; want each of the account's own failing items once", pid, n)
		}
	}
	if len(got) != len(want) {
		t.Errorf("the pages list %d items, want the account's own %d", len(got), len(want))
	}
}

// cursorNames answers which of needles a cursor carries, read as it
// stands and with it and each dot-separated part decoded as base64url;
// empty when none.
func cursorNames(cursor string, needles ...string) string {
	readings := []string{cursor}
	for _, part := range append([]string{cursor}, strings.Split(cursor, ".")...) {
		for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.StdEncoding} {
			if raw, err := enc.DecodeString(part); err == nil {
				readings = append(readings, string(raw))
			}
		}
	}
	for _, needle := range needles {
		for _, r := range readings {
			if strings.Contains(r, needle) {
				return needle
			}
		}
	}
	return ""
}

// A cut page's sealed cursor is one length whatever the hidden row it
// stands on holds: cursors cut on hidden titles of different lengths, each
// still leading to every row of the account's once.
func TestHealthCutCursorsHaveOneLength(t *testing.T) {
	t.Parallel()
	s := newGrantsScene(t)
	ctx := context.Background()
	if err := s.h.svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatalf("sweeping: %v", err)
	}
	for i := range 1599 {
		if err := s.h.store.UpsertHealthRow(ctx, db.HealthRow{
			ItemPID: fmt.Sprintf("01J%023d", i), MediaType: "music", Title: fmt.Sprintf("A%04d", i),
			Rules: `["missing-art"]`, RuleCount: 9, SweptAtNS: time.Now().UnixNano(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	want := len(s.items(t, s.token, ""))
	lengths := map[int]bool{}
	for _, title := range []string{"Hidden Song", "Hidden Song " + strings.Repeat("with a much longer title ", 3)} {
		if err := s.h.store.UpsertHealthRow(ctx, db.HealthRow{
			ItemPID: bareULID(s.hidden.Pid), MediaType: "music", Title: title,
			Rules: `["missing-art"]`, RuleCount: 9, SweptAtNS: time.Now().UnixNano(),
		}); err != nil {
			t.Fatal(err)
		}
		page := decodeStatus[HealthIssuePage](t, reqAs(t, s.h, "GET", "/api/v1/library/health/issues?limit=100", s.token, nil), 200, "a page")
		if len(page.Items) != 0 || page.NextCursor == nil {
			t.Fatalf("the first page = %d items, cursor %v; want it cut short on the hidden row", len(page.Items), page.NextCursor)
		}
		lengths[len(*page.NextCursor)] = true
		got := map[string]int{}
		for cursor := page.NextCursor; cursor != nil; {
			next := decodeStatus[HealthIssuePage](t, reqAs(t, s.h, "GET",
				"/api/v1/library/health/issues?limit=100&cursor="+url.QueryEscape(*cursor), s.token, nil), 200, "a page")
			for _, it := range next.Items {
				got[it.Pid]++
			}
			cursor = next.NextCursor
		}
		if len(got) != want {
			t.Errorf("paging on from the cursor cut on a %d-byte title reaches %d rows, want the account's %d", len(title), len(got), want)
		}
		for pid, n := range got {
			if n != 1 {
				t.Errorf("paging on from the cursor cut on a %d-byte title lists %s %d times", len(title), pid, n)
			}
		}
	}
	if len(lengths) != 1 {
		t.Errorf("cursors cut on hidden titles of different lengths are %v long, want one length", lengths)
	}
}

// A cut cursor stands on a hidden row whose title runs past the bytes the
// cursor keeps. Retitled between two requests, keeping those bytes and its
// rule count, the row must not move the position past the account's own
// rows: paging on reaches every one of them.
func TestHealthCutCursorOverARetitledRowSkipsNothing(t *testing.T) {
	t.Parallel()
	s := newGrantsScene(t)
	ctx := context.Background()
	if err := s.h.svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatalf("sweeping: %v", err)
	}
	failing := func(pid, title string) {
		t.Helper()
		if err := s.h.store.UpsertHealthRow(ctx, db.HealthRow{
			ItemPID: pid, MediaType: "music", Title: title,
			Rules: `["missing-art"]`, RuleCount: 9, SweptAtNS: time.Now().UnixNano(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	prefix := strings.Repeat("Q", 64)
	own := s.items(t, s.token, "")
	for i, it := range own {
		failing(bareULID(it.Pid), fmt.Sprintf("%s m%02d", prefix, i))
	}
	for i := range 1599 {
		failing(fmt.Sprintf("01J%023d", i), fmt.Sprintf("A%04d", i))
	}
	bare := bareULID(s.hidden.Pid)
	failing(bare, prefix+" a-old")
	page := decodeStatus[HealthIssuePage](t, reqAs(t, s.h, "GET", "/api/v1/library/health/issues?limit=100", s.token, nil), 200, "a page")
	if len(page.Items) != 0 || page.NextCursor == nil {
		t.Fatalf("the first page = %d items, cursor %v; want it cut short on the hidden row", len(page.Items), page.NextCursor)
	}
	failing(bare, prefix+" z-new")
	got := map[string]int{}
	for cursor := page.NextCursor; cursor != nil; {
		next := decodeStatus[HealthIssuePage](t, reqAs(t, s.h, "GET",
			"/api/v1/library/health/issues?limit=100&cursor="+url.QueryEscape(*cursor), s.token, nil), 200, "a page")
		for _, it := range next.Items {
			got[it.Pid]++
		}
		cursor = next.NextCursor
	}
	if len(got) != len(own) {
		t.Errorf("paging on past the retitled row reaches %d rows, want the account's %d", len(got), len(own))
	}
	for pid, n := range got {
		if n != 1 {
			t.Errorf("paging on past the retitled row lists %s %d times", pid, n)
		}
	}
}
