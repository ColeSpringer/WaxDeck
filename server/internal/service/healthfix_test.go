package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/organize"
	"github.com/colespringer/waxbin/query"

	"github.com/colespringer/waxdeck/fixtures"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// Every phase a want or a prerequisite names is one the catalog has.
func TestHealthFixPhasesAreTheCatalogs(t *testing.T) {
	t.Parallel()
	var named []model.EnrichPhase
	for _, phases := range wantPhases {
		named = append(named, phases...)
	}
	for p, prereqs := range phasePrereqs {
		named = append(named, append(prereqs, p)...)
	}
	for _, p := range named {
		if !slices.Contains(model.EnrichPhases(), p) {
			t.Errorf("phase %q is not one the catalog has", p)
		}
	}
}

// A rule whose fix this install cannot run says what it lacks, in the
// terms an administrator can act on.
func TestHealthFixabilityNamesWhatIsMissing(t *testing.T) {
	t.Parallel()
	type want struct {
		fixable bool
		blocked string
	}
	for _, tc := range []struct {
		name    string
		mutate  func(*Config)
		sources []EnrichmentSource
		want    map[string]want
	}{
		{
			name:   "nothing configured",
			mutate: func(*Config) {},
			want: map[string]want{
				ruleMissingLyrics:   {false, fixBlockedContact},
				ruleMissingArt:      {false, fixBlockedContact},
				ruleMissingGenre:    {false, fixBlockedContact},
				ruleMissingNarrator: {false, fixBlockedBookSource},
				ruleMissingASIN:     {false, fixBlockedBookSource},
				rulePathMismatch:    {false, fixBlockedNoManaged},
				ruleWriteUnsynced:   {true, ""},
				ruleCorruptAudio:    {false, ""},
				ruleGenreWhitelist:  {false, ""},
			},
		},
		{
			name: "a lyrics provider and a managed root",
			mutate: func(c *Config) {
				c.EnrichmentProviders = []enrich.Provider{&lyricist{name: "a"}}
				c.Roots[0].Managed = true
			},
			want: map[string]want{
				ruleMissingLyrics: {true, ""},
				ruleMissingArt:    {false, fixBlockedContact},
				rulePathMismatch:  {true, ""},
			},
		},
		{
			name:   "a contact",
			mutate: func(c *Config) { c.EnrichmentContact = "ops@example.org" },
			want: map[string]want{
				ruleMissingLyrics: {true, ""},
				ruleMissingArt:    {true, ""},
				ruleMissingGenre:  {true, ""},
			},
		},
		{
			name:   "a contact with its lyrics and genre sources off",
			mutate: func(c *Config) { c.EnrichmentContact = "ops@example.org" },
			sources: []EnrichmentSource{
				{enrich.ProviderLRCLIB, false},
				{enrich.ProviderMusicBrainz, false},
				{enrich.ProviderListenBrainz, false},
			},
			want: map[string]want{
				ruleMissingLyrics: {false, fixBlockedLyricsSource},
				ruleMissingGenre:  {false, fixBlockedGenreSource},
				ruleMissingArt:    {true, ""},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := openEnrichFixture(t, tc.mutate)
			if tc.sources != nil {
				if _, err := svc.Enrichment.PutEnrichmentSources(ctx, uc, tc.sources); err != nil {
					t.Fatal(err)
				}
			}
			for rule, w := range tc.want {
				if fixable, blocked := svc.Health.fixability(rule); fixable != w.fixable || blocked != w.blocked {
					t.Errorf("%s = (%v, %q), want (%v, %q)", rule, fixable, blocked, w.fixable, w.blocked)
				}
			}
		})
	}
}

// A fix scoped to named items runs as a task over them, fills what a
// source answers, re-checks the rule and says what it did.
func TestAScopedFixFillsWhatItNames(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, track := openLyricsFixture(t, &lyricist{name: "a"})
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	api := apiPID(PrefixTrack, track)
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleMissingLyrics, []string{api})
	if err != nil {
		t.Fatal(err)
	}
	if start.Queued != 1 || start.TaskID == "" || start.JobPID != "" {
		t.Fatalf("start = %+v, want one item on a task", start)
	}
	sum := fixSummary(t, ctx, svc, uc, start.TaskID)
	if sum.Rule != ruleMissingLyrics || sum.Attempted != 1 || sum.Filled != 1 || sum.Failed != 0 {
		t.Fatalf("summary %+v, want one item filled", sum)
	}
	if issues, _, err := svc.Health.ListHealthIssuesFor(ctx, uc, ruleMissingLyrics, "", 10); err != nil || len(issues) != 0 {
		t.Fatalf("still missing lyrics = %+v (%v), want none after the re-check", issues, err)
	}
	rows := inboxOf(t, ctx, svc, uc, "health-fix-finished")
	if len(rows) != 1 || rows[0].TargetPID != start.TaskID || rows[0].Title != "Fix finished: Missing lyrics" {
		t.Fatalf("rows = %+v, want the task's fix", rows)
	}
}

// A fix that needs the enrichment lease while a pass holds it answers
// that it is busy rather than queueing work that would wait on it.
func TestAScopedFixWhileAPassRunsIsAConflict(t *testing.T) {
	t.Parallel()
	a := &lyricist{name: "a", asked: make(chan struct{}, 1), gate: make(chan struct{})}
	ctx, svc, uc, track := openLyricsFixture(t, a)
	pid, err := svc.lib.StartEnrich(ctx, waxbin.EnrichOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer waitForJob(t, ctx, svc, pid)
	defer close(a.gate)
	<-a.asked
	for _, scope := range [][]string{nil, {apiPID(PrefixTrack, track)}} {
		if _, err := svc.Health.StartHealthFix(ctx, uc, ruleMissingLyrics, scope); KindOf(err) != KindConflict {
			t.Errorf("fix scoped to %v during a pass = %v, want a conflict", scope, err)
		}
	}
}

// ruleFixing reads whether the summary says a fix for rule is running.
func ruleFixing(t *testing.T, ctx context.Context, svc *Library, rule string) bool {
	t.Helper()
	sum, err := svc.Health.SummaryFor(ctx, &UserCtx{Admin: true, AllLibraries: true, Explicit: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range sum.Rules {
		if r.Rule == rule {
			return r.Fixing
		}
	}
	t.Fatalf("no %s in the summary", rule)
	return false
}

// A fix reads as running from its start until its re-check has landed,
// not only while its pass runs: the counts move at the re-check.
func TestARuleReadsAsFixingUntilItsRecheckLands(t *testing.T) {
	t.Parallel()
	a := &lyricist{name: "a", asked: make(chan struct{}, 1), gate: make(chan struct{})}
	ctx, svc, uc, _ := openLyricsFixture(t, a)
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	if ruleFixing(t, ctx, svc, ruleMissingLyrics) {
		t.Fatal("a rule nobody fixes reads as fixing")
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleMissingLyrics, nil)
	if err != nil {
		t.Fatal(err)
	}
	gate := sync.OnceFunc(func() { close(a.gate) })
	defer gate()
	<-a.asked
	if !ruleFixing(t, ctx, svc, ruleMissingLyrics) {
		t.Fatalf("fix %+v under way, but the rule does not read as fixing", start)
	}
	gate()
	row := waitForInbox(t, ctx, svc, uc, "health-fix-finished")
	if row.TargetPID != start.JobPID {
		t.Fatalf("row = %+v, want the fix's job", row)
	}
	waitFor(t, func() bool { return !ruleFixing(t, ctx, svc, ruleMissingLyrics) },
		"the rule should stop reading as fixing once its re-check landed")
	if counts, err := svc.db.HealthRuleCounts(ctx); err != nil || counts[ruleMissingLyrics] != 0 {
		t.Fatalf("missing lyrics = %d (%v), want the re-check's 0", counts[ruleMissingLyrics], err)
	}
}

// A second fix for a rule whose fix is still running, or still settling
// its re-check, answers busy and starts nothing.
func TestAFixWhileTheRuleIsFixingIsAConflict(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, _ := openLyricsFixture(t, &lyricist{name: "a"})
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	// A pass-backed fix whose pass has ended and whose re-check runs.
	if err := svc.db.InsertJobOrigin(ctx, wdb.JobOrigin{
		PID: string(model.NewPID()), UserID: uc.ID, Rule: ruleMissingLyrics, CreatedAtNS: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if !ruleFixing(t, ctx, svc, ruleMissingLyrics) {
		t.Fatal("a rule with a fix settling does not read as fixing")
	}
	if _, err := svc.Health.StartHealthFix(ctx, uc, ruleMissingLyrics, nil); KindOf(err) != KindConflict {
		t.Fatalf("a second pass-backed fix = %v, want a conflict", err)
	}
	// A task-backed fix, twice.
	if _, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, nil); KindOf(err) != KindConflict {
		t.Fatalf("a second task-backed fix = %v, want a conflict", err)
	}
	tasks, _, err := svc.Tools.ListToolTasksFor(ctx, uc, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v, want the first fix's alone", tasks)
	}
	jobs, err := svc.lib.Jobs(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if j.Kind == "enrich" {
			t.Fatalf("a refused fix started pass %s", j.PID)
		}
	}
}

// A fix winding down from its cancel no longer holds its rule: the rule
// reads as not fixing, and another fix of it queues.
func TestAFixWindingDownFromACancelLetsAnotherQueue(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, _ := openLyricsFixture(t, &lyricist{name: "a"})
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	first, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE tool_tasks SET state = 'running', cancel_requested = 1 WHERE id = ?`, first.TaskID); err != nil {
		t.Fatal(err)
	}
	if ruleFixing(t, ctx, svc, ruleWriteUnsynced) {
		t.Error("a rule whose fix is winding down from a cancel reads as fixing")
	}
	again, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, nil)
	if err != nil {
		t.Fatalf("a fix while the last one winds down = %v, want it queued", err)
	}
	if again.TaskID == "" || again.TaskID == first.TaskID {
		t.Errorf("the second fix = %+v, want a task of its own", again)
	}
}

// A fix whose end a stopped process took in hand is told by this one:
// the origin outlives the claim until the re-check and the notification.
func TestAFixSettleCutShortIsTakenOver(t *testing.T) {
	t.Parallel()
	a := &lyricist{name: "a", asked: make(chan struct{}, 1), gate: make(chan struct{})}
	ctx, svc, uc, _ := openLyricsFixture(t, a)
	pid, err := svc.lib.StartEnrich(ctx, waxbin.EnrichOptions{})
	if err != nil {
		t.Fatal(err)
	}
	gate := sync.OnceFunc(func() { close(a.gate) })
	defer waitForJob(t, ctx, svc, pid)
	defer gate()
	<-a.asked
	if err := svc.db.InsertJobOrigin(ctx, wdb.JobOrigin{PID: string(pid), UserID: uc.ID, Rule: ruleMissingLyrics, CreatedAtNS: 1}); err != nil {
		t.Fatal(err)
	}
	// Taken in hand by a process that stopped before telling anyone, and
	// let go the way this one's start does.
	if _, err := svc.db.ClaimJobOrigin(ctx, string(pid), 1); err != nil {
		t.Fatal(err)
	}
	nextStart(t, ctx, svc)
	gate()
	if row := waitForInbox(t, ctx, svc, uc, "health-fix-finished"); row.TargetPID != apiPID(PrefixJob, pid) {
		t.Fatalf("row = %+v, want the cut-short fix's", row)
	}
	waitFor(t, func() bool {
		left, err := svc.db.JobOrigins(ctx)
		return err == nil && len(left) == 0
	}, "the settled origin should be gone")
}

// A re-check tells what now passes from what still fails, leaves an item
// that is gone out of both, and drops the gone item's row.
func TestARecheckCountsWhatPassesAndLeavesTheGoneOut(t *testing.T) {
	t.Parallel()
	ctx, svc, _, track := openLyricsFixture(t, &lyricist{name: "a"})
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	gone := string(model.NewPID())
	if err := svc.db.UpsertHealthRow(ctx, wdb.HealthRow{
		ItemPID: gone, MediaType: "music", Rules: `["missing-lyrics"]`, RuleCount: 1, SweptAtNS: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.lib.SetLyrics(ctx, track, &model.Lyrics{Unsynced: "la la"}, model.LockUnchanged.By(nil), false); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Health.recheckHealthRule(ctx, ruleMissingLyrics, nil)
	if err != nil || res != (healthRecheck{passing: 1, gone: 1}) {
		t.Fatalf("re-check = %+v (%v), want one passing and one gone", res, err)
	}
	if _, err := svc.db.HealthRowByItem(ctx, gone); !errors.Is(err, wdb.ErrNotFound) {
		t.Fatalf("the gone item's row = %v, want it dropped", err)
	}
	if row, err := svc.db.HealthRowByItem(ctx, string(track)); err == nil && strings.Contains(row.Rules, ruleMissingLyrics) {
		t.Fatalf("track row = %+v, want missing lyrics off it", row)
	}
}

// narrator is a book source that knows a book's narrator and nothing else.
type narrator struct{}

func (narrator) Name() string                    { return "narrator" }
func (narrator) Capabilities() enrich.Capability { return enrich.CapBookMeta }
func (narrator) Enrich(context.Context, enrich.Request) (*enrich.Candidate, error) {
	return &enrich.Candidate{Fields: map[string]string{"narrator": "Some Reader"}}, nil
}

// A scoped fix counts an item filled only where the rule it fixes now
// passes: a book source that fills the narrator applied something, and
// the ASIN is still missing.
func TestAScopedFixCountsFilledOnlyWhereTheRuleNowPasses(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) {
		c.EnrichmentProviders = []enrich.Provider{narrator{}}
		if _, err := fixtures.GenerateBook(c.Roots[0].Path); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	books, err := svc.lib.Query(ctx, query.New(query.EntityItems).
		Where("kind", query.OpIs, string(model.KindBook)).Build(), "")
	if err != nil || len(books) != 1 {
		t.Fatalf("books = %v (%v), want the fixture's one", books, err)
	}
	// An ISBN to look the book up by, and no ASIN.
	if err := svc.lib.EditFields(ctx, books[0].PID, map[string]string{"isbn": "9780306406157"},
		waxbin.EditOptions{Lock: model.LockUnchanged}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleMissingASIN, []string{apiPID(PrefixBook, books[0].PID)})
	if err != nil {
		t.Fatal(err)
	}
	sum := fixSummary(t, ctx, svc, uc, start.TaskID)
	if sum.Attempted != 1 || sum.Filled != 0 || sum.Skipped["no match"] != 1 {
		t.Fatalf("summary %+v, want the book attempted and skipped for want of an ASIN", sum)
	}
	it, err := svc.lib.Get(ctx, books[0].PID)
	if err != nil || it.Narrator != "Some Reader" {
		t.Fatalf("narrator = %q (%v), want the source's fill", it.Narrator, err)
	}
}

// A fix whose source is down says so, not that it found no match.
func TestAScopedFixNamesTheSourceThatDidNotAnswer(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, track := openLyricsFixture(t, downLyricist{})
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleMissingLyrics, []string{apiPID(PrefixTrack, track)})
	if err != nil {
		t.Fatal(err)
	}
	if sum := fixSummary(t, ctx, svc, uc, start.TaskID); sum.Skipped["downlyrics did not answer"] != 1 {
		t.Fatalf("summary %+v, want the source named", sum)
	}
}

// A path fix counts items, not the files it moves: a book is one item
// over several parts, and an item held back because another took its
// place is held under that code.
func TestAPathFixCountsItemsNotFiles(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) {
		c.Roots[0].Managed = true
		if _, err := fixtures.GenerateBook(c.Roots[0].Path); err != nil {
			t.Fatal(err)
		}
		for i, name := range []string{"twin-a", "twin-b"} {
			if _, err := fixtures.Generate(c.Roots[0].Path, fixtures.Spec{
				Name: name, Codec: fixtures.CodecFLAC, Duration: time.Duration(2+i) * time.Second,
				Tags: map[string]string{"TITLE": "Twin", "ARTIST": "Pair", "ALBUM": "Doubles", "TRACKNUMBER": "1"},
			}); err != nil {
				t.Fatal(err)
			}
		}
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	items, err := svc.lib.Query(ctx, query.New(query.EntityItems).Build(), "")
	if err != nil || len(items) != 3 {
		t.Fatalf("items = %v (%v), want the book and the twins", items, err)
	}
	var scope []string
	for _, it := range items {
		prefix := PrefixTrack
		if it.Kind == model.KindBook {
			prefix = PrefixBook
		}
		scope = append(scope, apiPID(prefix, it.PID))
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, rulePathMismatch, scope)
	if err != nil {
		t.Fatal(err)
	}
	sum := fixSummary(t, ctx, svc, uc, start.TaskID)
	if sum.Attempted != 3 || sum.Moved == nil || *sum.Moved != 2 || sum.Failed != 0 ||
		sum.Held[string(organize.HoldCollision)] != 1 || len(sum.Held) != 1 || len(sum.Skipped) != 0 {
		t.Fatalf("summary %+v, want the book and one twin moved and the other twin held back", sum)
	}
}

// Missing art is fixable with a source for either of its pictures, and
// the fix forces only the phase that can run: forcing one this install
// skips is refused by the catalog.
func TestMissingArtIsFixableWithOneOfItsSources(t *testing.T) {
	t.Parallel()
	albumCovers := &enrich.Mock{
		ProviderName: "album-covers", Caps: enrich.CapCover,
		CapsAt: map[enrich.TargetType]enrich.Capability{enrich.TargetRelease: enrich.CapCover},
	}
	ctx, svc, uc, _ := openLyricsFixture(t, albumCovers)
	if fixable, blocked := svc.Health.fixability(ruleMissingArt); !fixable || blocked != "" {
		t.Fatalf("missing-art = (%v, %q), want fixable with an album cover source", fixable, blocked)
	}
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleMissingArt, nil)
	if err != nil || start.JobPID == "" {
		t.Fatalf("start = %+v (%v), want a pass", start, err)
	}
	_, pid, _ := parseAPIPID(start.JobPID)
	waitForJob(t, ctx, svc, pid)
}

// A health fix, which can run for hours, runs on the long-task worker: the
// tool worker takes the task queued after it, and never the fix.
func TestHealthFixesRunOnTheLongTaskWorker(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, _ := openLyricsFixture(t, &lyricist{name: "a"})
	fix, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.Reads.StartGenreNormalize(ctx, uc, true)
	if err != nil {
		t.Fatal(err)
	}
	state := func(id string) string {
		task, err := svc.Tools.GetToolTaskFor(ctx, uc, id)
		if err != nil {
			t.Fatal(err)
		}
		return task.State
	}
	for svc.Tools.DrainToolTasks(ctx) {
	}
	if fixed, normalized := state(fix.TaskID), state(other.ID); fixed != taskStateQueued || normalized != taskStateDone {
		t.Fatalf("after the tool worker: fix %s, normalize %s; want the fix still queued", fixed, normalized)
	}
	for svc.Tools.DrainLongToolTasks(ctx) {
	}
	if fixed := state(fix.TaskID); fixed != taskStateDone {
		t.Fatalf("after the long-task worker: fix %s, want done", fixed)
	}
}

// A fix task's end reaches every account once its state is recorded, so
// a client reading the summary on the marker sees the rule no longer
// fixing.
func TestAFixTaskMarksHealthOnceItsEndLands(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, _ := openLyricsFixture(t, &lyricist{name: "a"})
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, nil)
	if err != nil {
		t.Fatal(err)
	}
	for svc.Tools.DrainLongToolTasks(ctx) {
	}
	evs, _, err := svc.db.EventsSince(ctx, uc.ID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var ended, health int64
	for _, e := range evs {
		switch {
		case e.Kind == eventTask && e.ItemPID == start.TaskID:
			ended = e.ID
		case e.Kind == eventHealth:
			health = e.ID
		}
	}
	if ended == 0 || health < ended {
		t.Fatalf("task marker %d, health marker %d: want health told after the task's end", ended, health)
	}
	waitForInbox(t, ctx, svc, uc, "health-fix-finished")
}

// A fix task that gave up tells every account its rule is no longer
// being fixed, and its starter why.
func TestAFixTaskThatGaveUpTellsItsStarter(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, _ := openLyricsFixture(t, &lyricist{name: "a"})
	id := "tk-" + string(model.NewPID())
	if err := svc.db.InsertToolTask(ctx, wdb.ToolTask{
		ID: id, Type: taskTypeHealthFix, State: "running", UserID: uc.ID,
		Params: `{"rule":"write-unsynced"}`, Summary: `{"rule":"write-unsynced"}`,
		ResultPIDs: "[]", Attempts: toolTaskMaxAttempts, CreatedAtNS: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if !ruleFixing(t, ctx, svc, ruleWriteUnsynced) {
		t.Fatal("a running fix task does not read as fixing")
	}
	seen := markers(t, ctx, svc, uc.ID, eventHealth, "")
	svc.Tools.DrainLongToolTasks(ctx)
	if task, err := svc.Tools.GetToolTaskFor(ctx, uc, id); err != nil || task.State != taskStateFailed {
		t.Fatalf("task = %+v (%v), want it retired", task, err)
	}
	if n := markers(t, ctx, svc, uc.ID, eventHealth, ""); n <= seen {
		t.Fatal("every account should hear the rule is no longer being fixed")
	}
	row := waitForInbox(t, ctx, svc, uc, "health-fix-finished")
	if row.TargetPID != id || !strings.Contains(row.Body, "gave up") {
		t.Fatalf("row = %+v, want the task's failure", row)
	}
}

// A pass-backed fix whose re-check failed says so, rather than
// reporting counts it never read.
func TestAFixJobThatCouldNotRecheckSaysSo(t *testing.T) {
	t.Parallel()
	done := Job{State: string(model.JobDone)}
	if got := healthFixJobBody(done, healthRecheck{passing: 3, failing: 1}, nil, false); got != "Filled 3 of 4; 1 still missing" {
		t.Errorf("landed = %q", got)
	}
	got := healthFixJobBody(done, healthRecheck{}, errors.New("the catalog went away"), false)
	if strings.Contains(got, "Filled") || !strings.Contains(got, "could not be re-checked") {
		t.Errorf("unchecked = %q, want the failed re-check and no counts", got)
	}
	failed := Job{State: string(model.JobFailed), Error: "the disk went away"}
	if got := healthFixJobBody(failed, healthRecheck{passing: 1}, nil, false); !strings.HasPrefix(got, "The enrichment pass failed (the disk went away). ") {
		t.Errorf("failed = %q", got)
	}
}

// A fix scoped to named items re-checks those items only: the rest of
// the rule's rows are the next sweep's.
func TestAScopedFixRechecksOnlyWhatItNames(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, track := openLyricsFixture(t, &lyricist{name: "a"})
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	other := string(model.NewPID())
	if err := svc.db.UpsertHealthRow(ctx, wdb.HealthRow{
		ItemPID: other, MediaType: "music", Rules: `["missing-lyrics"]`, RuleCount: 1, SweptAtNS: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Health.StartHealthFix(ctx, uc, ruleMissingLyrics, []string{apiPID(PrefixTrack, track)}); err != nil {
		t.Fatal(err)
	}
	for svc.Tools.DrainLongToolTasks(ctx) {
	}
	if _, err := svc.db.HealthRowByItem(ctx, other); err != nil {
		t.Fatalf("a row the fix never named = %v, want it left for the sweep", err)
	}
}

// A task's progress is not news: it goes out as `task-progress`, which
// refreshes task lists, apart from the `task` markers of its states.
func TestATaskSaysItsProgressApartFromItsNews(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, track := openLyricsFixture(t, &lyricist{name: "a"})
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleMissingLyrics, []string{apiPID(PrefixTrack, track)})
	if err != nil {
		t.Fatal(err)
	}
	for svc.Tools.DrainLongToolTasks(ctx) {
	}
	evs, _, err := svc.db.EventsSince(ctx, uc.ID, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, e := range evs {
		if e.ItemPID == start.TaskID {
			kinds = append(kinds, e.Kind)
		}
	}
	// Queued, running, one item's progress, done.
	if want := []string{eventTask, eventTask, eventTaskProgress, eventTask}; !slices.Equal(kinds, want) {
		t.Fatalf("markers = %v, want %v", kinds, want)
	}
}

// managedTrackFixture opens a managed library holding one track off
// the organize template, scanned; it answers the track's path and its
// API pid.
func managedTrackFixture(t *testing.T) (context.Context, *Library, *UserCtx, string, string) {
	t.Helper()
	var paths []string
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) {
		c.Roots[0].Managed = true
		var err error
		if paths, err = fixtures.Generate(c.Roots[0].Path, fixtures.Spec{
			Name: "stray", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
			Tags: map[string]string{"TITLE": "Stray", "ARTIST": "Nomad", "ALBUM": "Wander", "TRACKNUMBER": "1"},
		}); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	items, err := svc.lib.Query(ctx, query.New(query.EntityItems).Build(), "")
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %v (%v), want the one track", items, err)
	}
	return ctx, svc, uc, paths[0], apiPID(PrefixTrack, items[0].PID)
}

// A fix's summary counts its holds by the catalog's code, and a second
// pass over a moved track finds it in place and runs no job.
func TestAPathFixNamesWhatItHeldBack(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, scope := untaggedBesideStrayFixture(t)
	fix := func() healthFixSummary {
		t.Helper()
		start, err := svc.Health.StartHealthFix(ctx, uc, rulePathMismatch, scope)
		if err != nil {
			t.Fatal(err)
		}
		return fixSummary(t, ctx, svc, uc, start.TaskID)
	}
	if sum := fix(); sum.Moved == nil || *sum.Moved != 1 || sum.Held[string(organize.HoldUntagged)] != 1 ||
		len(sum.Held) != 1 || len(sum.Skipped) != 0 {
		t.Fatalf("first pass %+v, want the stray moved and the untagged track held for its tags", sum)
	}
	if sum := fix(); sum.Moved == nil || *sum.Moved != 0 || sum.Skipped["already in place"] != 1 ||
		sum.Held[string(organize.HoldUntagged)] != 1 || len(sum.JobPIDs) != 0 {
		t.Fatalf("second pass %+v, want the moved track found in place and no job run", sum)
	}
}

// untaggedBesideStrayFixture is a managed library of a misplaced track and
// one with no tags to file it under, and their api pids.
func untaggedBesideStrayFixture(t *testing.T) (context.Context, *Library, *UserCtx, []string) {
	t.Helper()
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) {
		c.Roots[0].Managed = true
		for _, spec := range []fixtures.Spec{
			{Name: "nameless", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
				Tags: map[string]string{"TITLE": "Nameless"}},
			{Name: "stray", Codec: fixtures.CodecFLAC, Duration: 3 * time.Second,
				Tags: map[string]string{"TITLE": "Stray", "ARTIST": "Nomad", "ALBUM": "Wander", "TRACKNUMBER": "1"}},
		} {
			if _, err := fixtures.Generate(c.Roots[0].Path, spec); err != nil {
				t.Fatal(err)
			}
		}
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	items, err := svc.lib.Query(ctx, query.New(query.EntityItems).Build(), "")
	if err != nil || len(items) != 2 {
		t.Fatalf("items = %v (%v), want the two tracks", items, err)
	}
	var scope []string
	for _, it := range items {
		scope = append(scope, apiPID(PrefixTrack, it.PID))
	}
	return ctx, svc, uc, scope
}

// The rule plans from the catalog alone, so a misplaced file stays
// flagged while its library's folder is out of reach (a share not
// mounted) rather than reading as in place, whole library and re-check
// alike.
func TestAMisplacedFileUnderAnUnmountedRootIsStillAPathMismatch(t *testing.T) {
	t.Parallel()
	ctx, svc, _, _, pid := managedTrackFixture(t)
	_, bare, _ := parseAPIPID(pid)
	if moves, err := svc.Health.readPlannedMoves(ctx); err != nil || !moves[bare] {
		t.Fatalf("moves = %v (%v), want the misplaced track", moves, err)
	}
	libs, err := svc.lib.Libraries(ctx)
	if err != nil || len(libs) != 1 {
		t.Fatalf("libraries = %v (%v), want the one", libs, err)
	}
	root := libs[0].DisplayRoot
	if err := os.Rename(root, root+".away"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Rename(root+".away", root) })
	if moves, err := svc.Health.readPlannedMoves(ctx); err != nil || !moves[bare] {
		t.Fatalf("moves = %v (%v), want the track flagged while its library is out of reach", moves, err)
	}
	if moves, err := svc.Health.plannedMovesOf(ctx, []string{string(bare)}); err != nil || !moves[bare] {
		t.Fatalf("re-check moves = %v (%v), want the track flagged while its library is out of reach", moves, err)
	}
}

// readOnlyFixture is managedTrackFixture with every library read-only.
func readOnlyFixture(t *testing.T) (context.Context, *Library, *UserCtx, string, string) {
	t.Helper()
	ctx, svc, uc, path, pid := managedTrackFixture(t)
	setLibrariesReadOnly(t, ctx, svc, uc, true)
	return ctx, svc, uc, path, pid
}

// setLibrariesReadOnly flags every library read-only, or clears them.
func setLibrariesReadOnly(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, readOnly bool) {
	t.Helper()
	libs, err := svc.lib.Libraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range libs {
		if err := svc.Settings.LibraryReadOnlySet(ctx, uc, apiPID(PrefixLibrary, lib.PID), readOnly); err != nil {
			t.Fatal(err)
		}
	}
}

// setServerReadOnly flips the server-wide flag.
func setServerReadOnly(t *testing.T, ctx context.Context, svc *Library, readOnly bool) {
	t.Helper()
	if err := svc.db.SettingSet(ctx, settingReadOnly, strconv.FormatBool(readOnly), time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	svc.Settings.loadRuntimeToggles(ctx)
}

// fixSummary runs the queued fixes and reads the report of the task,
// which has to have finished.
func fixSummary(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, taskID string) healthFixSummary {
	t.Helper()
	for svc.Tools.DrainLongToolTasks(ctx) {
	}
	task, err := svc.Tools.GetToolTaskFor(ctx, uc, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if task.State != taskStateDone {
		t.Fatalf("task %s, want it done", task.State)
	}
	raw, _ := json.Marshal(task.Summary)
	var sum healthFixSummary
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	return sum
}

func TestAPathFixLeavesAReadOnlyLibraryInPlace(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, path, pid := readOnlyFixture(t)
	start, err := svc.Health.StartHealthFix(ctx, uc, rulePathMismatch, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	sum := fixSummary(t, ctx, svc, uc, start.TaskID)
	if sum.Filled != 0 || sum.Held[string(organize.HoldReadOnly)] != 1 {
		t.Fatalf("summary %+v, want the track held back as read-only", sum)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the track moved out of a read-only library: %v", err)
	}
}

func TestAWriteBackFixLeavesAReadOnlyLibraryAlone(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, path, pid := readOnlyFixture(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleWriteUnsynced, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	sum := fixSummary(t, ctx, svc, uc, start.TaskID)
	if sum.Filled != 0 || sum.Skipped["read-only library"] != 1 {
		t.Fatalf("summary %+v, want the track left alone as read-only", sum)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("the fix rewrote a file in a read-only library (%v)", err)
	}
}

func TestAReadOnlyServerRefusesAFileWritingFix(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) { c.Roots[0].Managed = true })
	setServerReadOnly(t, ctx, svc, true)
	// A path fix names its items; unscoped, it is refused for that first.
	scope := []string{apiPID(PrefixTrack, model.NewPID())}
	for _, rule := range []string{ruleWriteUnsynced, rulePathMismatch} {
		if _, err := svc.Health.StartHealthFix(ctx, uc, rule, scope); KindOf(err) != KindReadOnly {
			t.Fatalf("%s: err = %v, want read-only", rule, err)
		}
	}
}

// A fix that writes files cannot run on a read-only server, and the
// rule says so rather than offering a fix that can only be refused.
func TestAReadOnlyServerBlocksTheFileWritingFixes(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := openEnrichFixture(t, func(c *Config) { c.Roots[0].Managed = true })
	setServerReadOnly(t, ctx, svc, true)
	for _, rule := range []string{ruleWriteUnsynced, rulePathMismatch} {
		if fixable, blocked := svc.Health.fixability(rule); fixable || blocked != fixBlockedReadOnly {
			t.Errorf("%s = (%v, %q), want blocked as read-only", rule, fixable, blocked)
		}
	}
}

// A path fix queued before the server went read-only moves nothing
// when it runs.
func TestAPathFixRunningOnAReadOnlyServerMovesNothing(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, path, pid := managedTrackFixture(t)
	start, err := svc.Health.StartHealthFix(ctx, uc, rulePathMismatch, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	setServerReadOnly(t, ctx, svc, true)
	sum := fixSummary(t, ctx, svc, uc, start.TaskID)
	if sum.Filled != 0 || sum.Held[string(organize.HoldReadOnly)] != 1 || len(sum.JobPIDs) != 0 {
		t.Fatalf("summary %+v, want the track held back as read-only", sum)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the track moved on a read-only server: %v", err)
	}
}

// A plan whose every move is held back runs no organize job, so it
// neither takes the file-mutation lease nor files a job row.
func TestAHeldPlanRunsNoOrganizeJob(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, _, pid := readOnlyFixture(t)
	if _, err := svc.Health.ApplyOrganize(ctx, uc, organize.DefaultProfileName, nil); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, rulePathMismatch, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	fixSummary(t, ctx, svc, uc, start.TaskID)
	jobs, err := svc.lib.Jobs(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if j.Kind == "organize" {
			t.Fatalf("an organize job ran with nothing to move: %+v", j)
		}
	}
}

// painter is a cover source that counts what it was asked.
func painter(asked *atomic.Int32) enrich.Provider {
	return &enrich.Mock{ProviderName: "painter", Caps: enrich.CapCover,
		EnrichFunc: func(context.Context, enrich.Request) (*enrich.Candidate, error) {
			asked.Add(1)
			return nil, nil
		}}
}

// A fix runs only its rule's phases: the lyrics fix asks the lyricist and
// never the artwork source a whole pass would ask too.
func TestAnUnscopedFixRunsOnlyItsPhases(t *testing.T) {
	t.Parallel()
	var painted atomic.Int32
	ctx, svc, uc, _ := openLyricsFixture(t, &lyricist{name: "a"}, painter(&painted))
	if err := svc.Health.RunHealthSweep(ctx); err != nil {
		t.Fatal(err)
	}
	start, err := svc.Health.StartHealthFix(ctx, uc, ruleMissingLyrics, nil)
	if err != nil {
		t.Fatal(err)
	}
	if row := waitForInbox(t, ctx, svc, uc, "health-fix-finished"); row.TargetPID != start.JobPID {
		t.Fatalf("row = %+v, want the fix's job", row)
	}
	if n := painted.Load(); n != 0 {
		t.Errorf("the lyrics fix asked the artwork source %d times", n)
	}
	if counts, err := svc.db.HealthRuleCounts(ctx); err != nil || counts[ruleMissingLyrics] != 0 {
		t.Fatalf("missing lyrics = %d (%v), want the fix to have filled it", counts[ruleMissingLyrics], err)
	}
}

// A narrowed pass keeps the identity phases its phases key on (the art
// rungs read the ids those land), forcing only what fills the want, and
// nothing this install does not run.
func TestNarrowedPassesKeepTheirIdentityPhases(t *testing.T) {
	t.Parallel()
	all := model.EnrichPhases()
	art := []model.EnrichPhase{model.EnrichPhaseArtist, model.EnrichPhaseReleaseGroup,
		model.EnrichPhaseAlbumRelease, model.EnrichPhaseGroupArt, model.EnrichPhaseAlbumArt}
	if walk, force := fixPhases(ruleMissingArt, all); !slices.Equal(walk, art) ||
		!slices.Equal(force, []model.EnrichPhase{model.EnrichPhaseGroupArt, model.EnrichPhaseAlbumArt}) {
		t.Errorf("missing-art walks %v forcing %v", walk, force)
	}
	if walk, force := fixPhases(ruleMissingLyrics, all); !slices.Equal(walk, force) || len(force) != 1 {
		t.Errorf("missing-lyrics walks %v forcing %v, want the lyrics phase alone", walk, force)
	}
	noContact := slices.DeleteFunc(slices.Clone(all), func(p model.EnrichPhase) bool {
		return p == model.EnrichPhaseArtist || p == model.EnrichPhaseReleaseGroup || p == model.EnrichPhaseAlbumRelease
	})
	for _, c := range []struct {
		wants   []string
		running []model.EnrichPhase
		want    []model.EnrichPhase
	}{
		{[]string{enrichWantCover}, all, art},
		{[]string{enrichWantCover}, noContact, []model.EnrichPhase{model.EnrichPhaseGroupArt, model.EnrichPhaseAlbumArt}},
		{[]string{enrichWantBook}, []model.EnrichPhase{model.EnrichPhaseLyrics}, []model.EnrichPhase{}},
		{[]string{enrichWantLyrics, "unmapped"}, all, nil},
	} {
		if got := itemPassPhases(c.wants, c.running); !slices.Equal(got, c.want) || (got == nil) != (c.want == nil) {
			t.Errorf("itemPassPhases(%v) = %v, want %v", c.wants, got, c.want)
		}
	}
}

// A path fix's news words each hold code a person can meet, a folder
// reached through a link included, not "held back".
func TestHoldLabelNamesTheCodesAFixMeets(t *testing.T) {
	t.Parallel()
	for code, want := range map[organize.HoldCode]string{
		organize.HoldRootUnreachable:      "library folder out of reach",
		organize.HoldLinkedFolder:         "folder reached through a link",
		organize.HoldMissing:              "file not on disk",
		organize.HoldCode("no-such-code"): "held back",
	} {
		if got := holdLabel(code, "read-only server"); got != want {
			t.Errorf("holdLabel(%q) = %q, want %q", code, got, want)
		}
	}
}
