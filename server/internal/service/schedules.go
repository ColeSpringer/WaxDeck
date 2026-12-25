package service

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/colespringer/waxdeck/server/internal/cron"
)

// ScheduleDTO is one scheduled job's configuration and history.
type ScheduleDTO struct {
	Kind       string
	Cron       string
	Enabled    bool
	LastRunNS  int64
	LastStatus string
	LastError  string
	NextRunNS  int64
}

// scheduleKinds is the closed schedule set: each kind exists exactly
// once. Scan, backup, and analyze ship disabled until an administrator
// opts in; prune ships enabled because the event log and stamp tables
// otherwise grow without bound, and enrich because a library that is
// never enriched is a library missing artwork and lyrics nobody asked
// it to skip.
var scheduleKinds = []string{"scan", "backup", "prune", "analyze", "enrich"}

// Analyze defaults to a weekly small-hours window rather than a nightly
// one. It is the only pass that decodes audio, so it is priced in hours
// on a large library and there is nothing to re-analyze until new files
// arrive; a nightly firing would mostly wake up to find nothing to do.
//
// Enrich fires after prune's 03:30 and the scan slot, so a scan an
// administrator enabled feeds the same night's pass. The loop runs
// kinds in sequence, so a collision only delays.
var scheduleDefaults = map[string]scheduleState{
	"scan":    {Cron: "0 3 * * *"},
	"backup":  {Cron: "0 4 * * 0"},
	"prune":   {Cron: "30 3 * * *", Enabled: true},
	"analyze": {Cron: "0 2 * * 0"},
	"enrich":  {Cron: "45 3 * * *", Enabled: true},
}

// scheduleState is the persisted per-kind document (settings KV).
type scheduleState struct {
	Cron       string `json:"cron"`
	Enabled    bool   `json:"enabled"`
	LastRunNS  int64  `json:"lastRunNs,omitempty"`
	LastStatus string `json:"lastStatus,omitempty"`
	LastError  string `json:"lastError,omitempty"`
}

func scheduleKey(kind string) string { return "schedule:" + kind }

func validScheduleKind(kind string) bool {
	return slices.Contains(scheduleKinds, kind)
}

func (l *Integrations) scheduleState(ctx context.Context, kind string) scheduleState {
	st := scheduleDefaults[kind]
	if raw, err := l.db.SettingGet(ctx, scheduleKey(kind)); err == nil {
		var loaded scheduleState
		if err := json.Unmarshal([]byte(raw), &loaded); err == nil {
			st = loaded
		}
	}
	return st
}

func (l *Integrations) writeScheduleState(ctx context.Context, kind string, st scheduleState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	if err := l.db.SettingSet(ctx, scheduleKey(kind), string(raw), time.Now().UnixNano()); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	return nil
}

func scheduleDTO(kind string, st scheduleState) ScheduleDTO {
	out := ScheduleDTO{
		Kind:       kind,
		Cron:       st.Cron,
		Enabled:    st.Enabled,
		LastRunNS:  st.LastRunNS,
		LastStatus: st.LastStatus,
		LastError:  st.LastError,
	}
	if st.Enabled {
		if sched, err := cron.Parse(st.Cron); err == nil {
			if next := sched.Next(time.Now()); !next.IsZero() {
				out.NextRunNS = next.UnixNano()
			}
		}
	}
	return out
}

// Schedules lists every schedule kind with its state.
func (l *Integrations) Schedules(ctx context.Context) []ScheduleDTO {
	out := make([]ScheduleDTO, 0, len(scheduleKinds))
	for _, kind := range scheduleKinds {
		out = append(out, scheduleDTO(kind, l.scheduleState(ctx, kind)))
	}
	return out
}

// PutSchedule replaces one schedule's cron and enabled state, keeping
// its run history.
func (l *Integrations) PutSchedule(ctx context.Context, actor *UserCtx, kind, cronSpec string, enabled bool) (ScheduleDTO, error) {
	if !validScheduleKind(kind) {
		return ScheduleDTO{}, errInvalid("unknown schedule kind " + kind)
	}
	if _, err := cron.Parse(cronSpec); err != nil {
		return ScheduleDTO{}, errInvalid(err.Error())
	}
	st := l.scheduleState(ctx, kind)
	st.Cron, st.Enabled = cronSpec, enabled
	if err := l.writeScheduleState(ctx, kind, st); err != nil {
		return ScheduleDTO{}, err
	}
	l.Audit.Record(ctx, actor, "schedule.update", AuditTarget{Kind: "schedule", Name: kind},
		map[string]any{"cron": cronSpec, "enabled": enabled})
	return scheduleDTO(kind, st), nil
}

// DueSchedule reports whether the kind is enabled and due at now: its
// cron has a firing time after the last run (or the last check) and at
// or before now. lastCheck bounds the window for schedules that were
// never run, so enabling one does not fire it retroactively.
func (l *Integrations) DueSchedule(ctx context.Context, kind string, lastCheck, now time.Time) bool {
	st := l.scheduleState(ctx, kind)
	if !st.Enabled {
		return false
	}
	sched, err := cron.Parse(st.Cron)
	if err != nil {
		return false
	}
	after := lastCheck
	if st.LastRunNS > 0 {
		if t := time.Unix(0, st.LastRunNS); t.After(after) {
			after = t
		}
	}
	next := sched.Next(after)
	return !next.IsZero() && !next.After(now)
}

// markScheduleStart records that a run began whose outcome comes later
// (markScheduleOutcome): it counts as run at once, so it does not fire
// again while it lasts.
func (l *Integrations) markScheduleStart(ctx context.Context, kind string) {
	st := l.scheduleState(ctx, kind)
	st.LastRunNS, st.LastStatus, st.LastError = time.Now().UnixNano(), "", ""
	if err := l.writeScheduleState(ctx, kind, st); err != nil {
		l.log.Warn("recording schedule run", "kind", kind, "err", err)
	}
}

// markScheduleOutcome records how the run markScheduleStart began ended.
func (l *Integrations) markScheduleOutcome(ctx context.Context, kind string, runErr error) {
	st := l.scheduleState(ctx, kind)
	st.LastStatus, st.LastError = "ok", ""
	if runErr != nil {
		st.LastStatus, st.LastError = "failed", runErr.Error()
	}
	if err := l.writeScheduleState(ctx, kind, st); err != nil {
		l.log.Warn("recording schedule run", "kind", kind, "err", err)
	}
}

// MarkScheduleRun records a run's outcome.
func (l *Integrations) MarkScheduleRun(ctx context.Context, kind string, runErr error) {
	st := l.scheduleState(ctx, kind)
	st.LastRunNS = time.Now().UnixNano()
	if runErr != nil {
		st.LastStatus, st.LastError = "failed", runErr.Error()
	} else {
		st.LastStatus, st.LastError = "ok", ""
	}
	if err := l.writeScheduleState(ctx, kind, st); err != nil {
		l.log.Warn("recording schedule run", "kind", kind, "err", err)
	}
}

// RunPrune is the scheduled prune pass: event log, mutation stamps,
// gpodder episode actions and subscription removals, bookmark
// tombstones, held YouTube entries, audit log, ended playback sessions,
// finished tool tasks and the organize journal past the same window, and
// silence and sonic analysis rows that spent their attempts, so their audio
// gets another round.
// Horizons are deliberately server-owned constants; sync consumers whose
// cursor falls below the surviving event floor get a clean resync by
// design.
func (l *Integrations) RunPrune(ctx context.Context) error {
	const (
		keepEvents     = 100_000
		keepAudit      = 50_000
		stampRetention = 365 * 24 * time.Hour
		// A replay the tombstone refuses comes from a device offline this
		// long, the same year the stamps guard position replays for.
		tombstoneRetention = 365 * 24 * time.Hour
		// Stopped queues of music, and of the rest, per user.
		keepSessionsPer = 5
		// A week since the row last tried, because it is a give-up rather
		// than a receipt and deleting it re-opens the work. Long enough
		// that a file broken for good costs about five attempts a week
		// rather than thrashing, short enough that an outage heals within
		// days of ending. The contrast is ExhaustMatches, which
		// drops immediately: there the review entry records the give-up,
		// so nothing is lost by clearing the queue row at once.
		keepExhaustedAnalysis = 7 * 24 * time.Hour
	)
	var firstErr error
	record := func(what string, err error) {
		if err != nil {
			l.log.Warn("scheduled prune", "what", what, "err", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	n, err := l.library.PruneServerEvents(ctx, keepEvents)
	record("event log", err)
	if n > 0 {
		l.log.Info("pruned event log", "rows", n)
	}
	sn, err := l.db.PruneStamps(ctx, time.Now().Add(-stampRetention).UnixNano())
	record("play stamps", err)
	if sn > 0 {
		l.log.Info("pruned play stamps", "rows", sn)
	}
	gn, err := l.db.PruneGpodderActions(ctx, time.Now().Add(-gpodderActionRetention).Unix())
	record("gpodder actions", err)
	if gn > 0 {
		l.log.Info("pruned gpodder actions", "rows", gn)
	}
	en, err := l.db.PruneGpodderSubEvents(ctx, time.Now().Add(-gpodderActionRetention).Unix())
	record("gpodder subscription changes", err)
	if en > 0 {
		l.log.Info("pruned gpodder subscription changes", "rows", en)
	}
	nn, err := l.db.PruneGpodderNotices(ctx, time.Now().Add(-gpodderNoticeWindow).UnixNano())
	record("gpodder notices", err)
	if nn > 0 {
		l.log.Info("pruned gpodder notices", "rows", nn)
	}
	bn, err := l.db.PruneBookmarkTombstones(ctx, time.Now().Add(-tombstoneRetention).UnixNano())
	record("bookmark tombstones", err)
	if bn > 0 {
		l.log.Info("pruned bookmark tombstones", "rows", bn)
	}
	yn, err := l.db.PruneYouTubePending(ctx, time.Now().UnixNano())
	record("held youtube entries", err)
	if yn > 0 {
		l.log.Info("pruned held youtube entries", "rows", yn)
	}
	an, err := l.db.PruneAudit(ctx, keepAudit)
	record("audit log", err)
	if an > 0 {
		l.log.Info("pruned audit log", "rows", an)
	}
	record("playback sessions", l.db.PrunePlaybackSessions(ctx, keepSessionsPer))
	// The one horizon here that is not a server-owned constant: how long
	// a receipt is worth keeping is an operator's policy. Re-read every
	// pass, so a change needs no restart; 0 is an explicit "keep them".
	if days := l.Settings.TaskRetentionDays(ctx); days > 0 {
		before := time.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixNano()
		// What a finished merge or split left hidden is settled before
		// its row goes, as a clear by hand settles it.
		old, err := l.db.FinishedToolTasks(ctx, "", true, before)
		record("tool tasks", err)
		ids := make([]string, 0, len(old))
		for _, t := range old {
			// One whose hidden files could not take their names stays,
			// saying so, for the next pass.
			if l.Tools.settleClearedTask(ctx, nil, t) == nil {
				ids = append(ids, t.ID)
			}
		}
		tn, err := l.db.DeleteToolTasksByID(ctx, ids)
		record("tool tasks", err)
		if tn > 0 {
			l.log.Info("pruned finished tool tasks", "rows", tn, "retentionDays", days)
		}
		// An organize run's journal is its receipt too, and its undo goes
		// with it.
		prune := l.lib.PruneOrganizeJournal
		if l.journalPruneHook != nil {
			prune = l.journalPruneHook
		}
		on, err := prune(ctx, time.Duration(days)*24*time.Hour)
		record("organize journal", err)
		if on > 0 {
			l.log.Info("pruned organize journal", "rows", on, "retentionDays", days)
		}
	}
	qn, err := l.db.PruneExhaustedAnalysis(ctx,
		time.Now().Add(-keepExhaustedAnalysis).UnixNano(), analysisMaxAttempts)
	record("exhausted analysis", err)
	if qn > 0 {
		l.log.Info("pruned exhausted analysis", "rows", qn)
	}
	xn, err := l.db.PruneExhaustedSimilarity(ctx, time.Now().Add(-keepExhaustedAnalysis).UnixNano())
	record("exhausted sonic analysis", err)
	if xn > 0 {
		l.log.Info("pruned exhausted sonic analysis", "rows", xn)
		l.Similarity.sweepOwed(xn)
	}
	return firstErr
}
