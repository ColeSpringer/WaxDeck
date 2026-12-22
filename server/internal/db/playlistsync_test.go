package db

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"
)

func testBinding(pid string, now int64) PlaylistSourceRow {
	return PlaylistSourceRow{
		PlaylistPID: pid, Source: "youtube", Live: true,
		URL: "https://youtube.example/playlist?list=PL1", IdentityKey: "youtube:PL1",
		SourceID: "PL1", Title: "Road Tapes", Mode: "mirror", IntervalHours: 6,
		CreatedAtNS: now, UpdatedAtNS: now,
	}
}

func TestPlaylistSourceBindingRoundTrip(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()

	if _, err := d.PlaylistSourceFor(ctx, "pl-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unbound playlist read: %v", err)
	}

	in := testBinding("pl-1", now)
	if err := d.PutPlaylistSource(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err := d.PlaylistSourceFor(ctx, "pl-1")
	if err != nil {
		t.Fatal(err)
	}
	if got != in {
		t.Fatalf("round trip: got %+v want %+v", got, in)
	}

	// A replace overwrites the settings whole and starts health over.
	if _, err := d.RecordPlaylistSyncFailure(ctx, "pl-1", "boom", now, 10); err != nil {
		t.Fatal(err)
	}
	in.Mode = "append"
	in.IntervalHours = 24
	if err := d.PutPlaylistSource(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err = d.PlaylistSourceFor(ctx, "pl-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != "append" || got.IntervalHours != 24 {
		t.Fatalf("replace kept old settings: %+v", got)
	}
	if got.ConsecutiveFailures != 0 || got.LastError != "" {
		t.Fatalf("replace kept old health: %+v", got)
	}
}

func TestDeletePlaylistSourceKeepsTheSharedMap(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()

	if err := d.PutPlaylistSource(ctx, testBinding("pl-1", now)); err != nil {
		t.Fatal(err)
	}
	if err := d.SetPlaylistSourceEntryState(ctx, "pl-1", "vid-a", PlaylistEntryAttached, now); err != nil {
		t.Fatal(err)
	}
	if err := d.PutPlaylistSourceMapPending(ctx, "youtube", "vid-a", "us-1", "up-1", now); err != nil {
		t.Fatal(err)
	}

	if err := d.DeletePlaylistSource(ctx, "pl-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PlaylistSourceFor(ctx, "pl-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("binding survived delete: %v", err)
	}
	states, err := d.PlaylistSourceEntryStates(ctx, "pl-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 0 {
		t.Fatalf("entry states survived delete: %v", states)
	}
	m, err := d.PlaylistSourceMapFor(ctx, "youtube", []string{"vid-a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m["vid-a"]; !ok {
		t.Fatal("shared map row went with the binding")
	}
}

func TestDuePlaylistSourcesHonorsIntervalDisabledAndLive(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()
	hour := int64(time.Hour)

	put := func(pid string, mutate func(*PlaylistSourceRow)) {
		t.Helper()
		row := testBinding(pid, now)
		row.IntervalHours = 1
		mutate(&row)
		if err := d.PutPlaylistSource(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	put("pl-due", func(r *PlaylistSourceRow) { r.LastAttemptNS = now - 2*hour })
	put("pl-never-run", func(r *PlaylistSourceRow) {})
	put("pl-fresh", func(r *PlaylistSourceRow) { r.LastAttemptNS = now - hour/2 })
	put("pl-disabled", func(r *PlaylistSourceRow) {
		r.LastAttemptNS = now - 2*hour
		r.DownloadsAfterNS = now - hour
		r.Disabled = true
	})
	put("pl-held", func(r *PlaylistSourceRow) { r.LastAttemptNS, r.DownloadsAfterNS = now-hour/2, now+hour/4 })
	put("pl-hold-over", func(r *PlaylistSourceRow) { r.LastAttemptNS, r.DownloadsAfterNS = now-hour/2, now })
	put("pl-matched", func(r *PlaylistSourceRow) {
		r.Live = false
		r.Source = "spotify"
		r.IntervalHours = 0
	})

	due, err := d.DuePlaylistSources(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, row := range due {
		got[row.PlaylistPID] = true
	}
	want := map[string]bool{"pl-due": true, "pl-never-run": true, "pl-hold-over": true}
	if !maps.Equal(got, want) {
		t.Fatalf("due set: got %v want %v", got, want)
	}
}

func TestPlaylistSyncFailureAccountingDisablesOnTheEdge(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()

	if err := d.PutPlaylistSource(ctx, testBinding("pl-1", now)); err != nil {
		t.Fatal(err)
	}
	if err := d.RecordPlaylistSyncAttempt(ctx, "pl-1", now); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		st, err := d.RecordPlaylistSyncFailure(ctx, "pl-1", "boom", now, 3)
		if err != nil {
			t.Fatal(err)
		}
		if st.ConsecutiveFailures != i {
			t.Fatalf("failure %d: counter %d", i, st.ConsecutiveFailures)
		}
		if wantDisabled := i >= 3; st.Disabled != wantDisabled {
			t.Fatalf("failure %d: disabled=%v", i, st.Disabled)
		}
		if st.LastError != "boom" {
			t.Fatalf("failure %d: lastError %q", i, st.LastError)
		}
	}

	// A success is the recovery path: counters reset, disable lifts,
	// and the run's counts land.
	counts := PlaylistSyncCounts{Added: 2, Removed: 1, Queued: 3, Unavailable: 1}
	if err := d.RecordPlaylistSyncSuccess(ctx, "pl-1", now+1, counts); err != nil {
		t.Fatal(err)
	}
	st, err := d.PlaylistSourceFor(ctx, "pl-1")
	if err != nil {
		t.Fatal(err)
	}
	if st.Disabled || st.ConsecutiveFailures != 0 || st.LastError != "" {
		t.Fatalf("success did not recover: %+v", st)
	}
	if st.LastCounts != counts {
		t.Fatalf("run counts: got %+v want %+v", st.LastCounts, counts)
	}
	if st.LastSyncedNS != now+1 || st.LastAttemptNS != now+1 {
		t.Fatalf("timestamps: %+v", st)
	}
}

func TestPlaylistSourceMapPendingCompleteAndHeal(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()

	if err := d.PutPlaylistSourceMapPending(ctx, "youtube", "vid-a", "us-1", "up-1", now); err != nil {
		t.Fatal(err)
	}
	// Completion keys on the upload row, not the entry: the settle path
	// knows nothing about sources.
	changed, err := d.CompletePlaylistSourceMap(ctx, "up-1", "tr-1", "ess-1", now+1)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("completion missed the pending row")
	}
	changed, err = d.CompletePlaylistSourceMap(ctx, "up-unrelated", "tr-9", "ess-9", now+1)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("an unrelated upload completed a map row")
	}
	if changed, err = d.CompletePlaylistSourceMap(ctx, "", "tr-9", "ess-9", now+1); err != nil || changed {
		t.Fatalf("empty upload id must be a no-op: %v %v", changed, err)
	}

	m, err := d.PlaylistSourceMapFor(ctx, "youtube", []string{"vid-a", "vid-b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 1 || len(m["vid-a"]) != 1 || m["vid-a"][0].UserID != "us-1" || m["vid-a"][0].ItemPID != "tr-1" || m["vid-a"][0].Essence != "ess-1" {
		t.Fatalf("map read: %+v", m)
	}

	// Downloaded again, the entry has a row for each, the newest first, so
	// neither's settle is lost for the other.
	if err := d.PutPlaylistSourceMapPending(ctx, "youtube", "vid-a", "us-1", "up-2", now+2); err != nil {
		t.Fatal(err)
	}
	m, err = d.PlaylistSourceMapFor(ctx, "youtube", []string{"vid-a"})
	if err != nil {
		t.Fatal(err)
	}
	if r := m["vid-a"]; len(r) != 2 || r[0].UploadID != "up-2" || r[0].ItemPID != "" || r[1].UploadID != "up-1" || r[1].ItemPID != "tr-1" {
		t.Fatalf("the two downloads read as %+v", r)
	}
	if err := d.DeletePlaylistSourceMap(ctx, m["vid-a"][0]); err != nil {
		t.Fatal(err)
	}

	// Self-heal rewrites the item; forgetting makes the entry new again.
	if err := d.SetPlaylistSourceMapItem(ctx, m["vid-a"][1], "tr-2", "ess-1", now+3); err != nil {
		t.Fatal(err)
	}
	m, _ = d.PlaylistSourceMapFor(ctx, "youtube", []string{"vid-a"})
	if len(m["vid-a"]) != 1 || m["vid-a"][0].ItemPID != "tr-2" {
		t.Fatalf("self-heal: %+v", m["vid-a"])
	}
	if err := d.DeletePlaylistSourceMap(ctx, m["vid-a"][0]); err != nil {
		t.Fatal(err)
	}
	m, _ = d.PlaylistSourceMapFor(ctx, "youtube", []string{"vid-a"})
	if len(m) != 0 {
		t.Fatalf("row survived delete: %+v", m)
	}
}

// Two accounts' downloads of one video are two rows: each its account's to
// move, a settle completing the one its upload is for and waking whoever
// waits for the video.
func TestPlaylistSourceMapHoldsARowPerAccount(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()
	for _, r := range [][2]string{{"us-2", "up-2"}, {"us-1", "up-1"}} {
		if err := d.PutPlaylistSourceMapPending(ctx, "youtube", "vid-a", r[0], r[1], now); err != nil {
			t.Fatal(err)
		}
	}
	want := func(when string, want ...string) []PlaylistSourceMapRow {
		t.Helper()
		m, err := d.PlaylistSourceMapFor(ctx, "youtube", []string{"vid-a"})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range m["vid-a"] {
			got = append(got, r.UserID+" "+r.UploadID+" "+r.ItemPID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s the map holds %q, want %q", when, got, want)
		}
		return m["vid-a"]
	}
	rows := want("with both downloaded", "us-1 up-1 ", "us-2 up-2 ")

	for _, pid := range []string{"pl-1", "pl-2"} {
		row := testBinding(pid, now)
		row.LastAttemptNS = now
		if err := d.PutPlaylistSource(ctx, row); err != nil {
			t.Fatal(err)
		}
		if err := d.SetPlaylistSourceEntryState(ctx, pid, "vid-a", PlaylistEntryWaiting, now); err != nil {
			t.Fatal(err)
		}
	}
	if changed, err := d.CompletePlaylistSourceMap(ctx, "up-1", "tr-1", "ess-1", now+1); err != nil || !changed {
		t.Fatalf("complete = %v, %v", changed, err)
	}
	want("with one landed", "us-1 up-1 tr-1", "us-2 up-2 ")
	if _, err := d.MarkPlaylistSourcesDueFor(ctx, "up-1", false); err != nil {
		t.Fatal(err)
	}
	if a, b := lastAttempt(t, d, "pl-1"), lastAttempt(t, d, "pl-2"); a != 0 || b != 0 {
		t.Errorf("the one landing left the playlists at %d and %d, want both due", a, b)
	}

	// The first row has landed since it was read: nothing takes that back.
	if err := d.DeletePlaylistSourceMap(ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	if err := d.SetPlaylistSourceMapItem(ctx, rows[0], "tr-9", "", now+2); err != nil {
		t.Fatal(err)
	}
	rows = want("with a stale read written back", "us-1 up-1 tr-1", "us-2 up-2 ")
	if err := d.SetPlaylistSourceMapItem(ctx, rows[0], "tr-3", "ess-1", now+2); err != nil {
		t.Fatal(err)
	}
	if err := d.DeletePlaylistSourceMap(ctx, rows[1]); err != nil {
		t.Fatal(err)
	}
	want("with one healed and the other forgotten", "us-1 up-1 tr-3")
}

func TestPlaylistSourceEntryStates(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()

	if err := d.SetPlaylistSourceEntryState(ctx, "pl-1", "vid-a", PlaylistEntryAttached, now); err != nil {
		t.Fatal(err)
	}
	if err := d.SetPlaylistSourceEntryState(ctx, "pl-1", "vid-b", PlaylistEntryAttached, now); err != nil {
		t.Fatal(err)
	}
	// The same entry under another playlist is independent state.
	if err := d.SetPlaylistSourceEntryState(ctx, "pl-2", "vid-a", PlaylistEntryTombstoned, now); err != nil {
		t.Fatal(err)
	}
	if err := d.SetPlaylistSourceEntryState(ctx, "pl-1", "vid-b", PlaylistEntryTombstoned, now+1); err != nil {
		t.Fatal(err)
	}
	states, err := d.PlaylistSourceEntryStates(ctx, "pl-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 2 || states["vid-a"] != PlaylistEntryAttached || states["vid-b"] != PlaylistEntryTombstoned {
		t.Fatalf("states: %v", states)
	}

	if err := d.DeletePlaylistSourceEntryState(ctx, "pl-1", "vid-a"); err != nil {
		t.Fatal(err)
	}
	if err := d.ReplacePlaylistSource(ctx, testBinding("pl-1", now)); err != nil {
		t.Fatal(err)
	}
	states, err = d.PlaylistSourceEntryStates(ctx, "pl-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 0 {
		t.Fatalf("a replaced binding left rows: %v", states)
	}
	other, err := d.PlaylistSourceEntryStates(ctx, "pl-2")
	if err != nil {
		t.Fatal(err)
	}
	if other["vid-a"] != PlaylistEntryTombstoned {
		t.Fatalf("the replace crossed playlists: %v", other)
	}
}

// copyBinding is a one-time copy of task's list.
func copyBinding(pid, task string, now int64) PlaylistSourceRow {
	row := testBinding(pid, now)
	row.Live, row.IntervalHours, row.Mode, row.CoverURL = false, 0, "append", ""
	row.CopyTaskID, row.LastAttemptNS = task, now
	return row
}

func lastAttempt(t *testing.T, d *DB, pid string) int64 {
	t.Helper()
	row, err := d.PlaylistSourceFor(context.Background(), pid)
	if err != nil {
		t.Fatal(err)
	}
	return row.LastAttemptNS
}

// A binding keeps what its downloads follow and what it is a copy of, and
// a bind over it stores its own.
func TestPlaylistSourceCopyAndOptionsRoundTrip(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()
	row := copyBinding("pl-1", "tk-1", now)
	row.DownloadOpts = `{"format":"flac"}`
	if err := d.PutPlaylistSource(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, err := d.PlaylistSourceFor(ctx, "pl-1")
	if err != nil || got != row {
		t.Fatalf("read back %+v (%v), want %+v", got, err, row)
	}
	over := testBinding("pl-1", now)
	if err := d.PutPlaylistSource(ctx, over); err != nil {
		t.Fatal(err)
	}
	if got, err = d.PlaylistSourceFor(ctx, "pl-1"); err != nil || got.CopyTaskID != "" || got.DownloadOpts != "" || !got.Live {
		t.Fatalf("after a bind over it: %+v (%v), want no copy and no options", got, err)
	}
}

func TestDuePlaylistCopiesAreTheCopiesAlone(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()
	hour := int64(time.Hour)
	for pid, attempt := range map[string]int64{"pl-old": now - 2*hour, "pl-marked": 0, "pl-fresh": now} {
		row := copyBinding(pid, "tk-"+pid, now)
		row.LastAttemptNS = attempt
		if err := d.PutPlaylistSource(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	sync := testBinding("pl-sync", now)
	sync.IntervalHours = 1
	if err := d.PutPlaylistSource(ctx, sync); err != nil {
		t.Fatal(err)
	}
	copies, err := d.DuePlaylistCopies(ctx, now-hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(copies) != 2 || copies[0].PlaylistPID != "pl-marked" || copies[1].PlaylistPID != "pl-old" {
		t.Errorf("due copies = %+v, want the marked one, then the old one", copies)
	}
	syncs, err := d.DuePlaylistSources(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(syncs) != 1 || syncs[0].PlaylistPID != "pl-sync" {
		t.Errorf("due syncs = %+v, want no copy among them", syncs)
	}
}

// A settled download marks due the bindings of its source that wait for
// its entry, whatever put the row there, and no other.
func TestMarkPlaylistSourcesDueForWhatWaits(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()
	put := func(row PlaylistSourceRow, state string) {
		t.Helper()
		row.LastAttemptNS = now
		if row.PlaylistPID != "pl-mirror" {
			row.Mode = "append"
		}
		if err := d.PutPlaylistSource(ctx, row); err != nil {
			t.Fatal(err)
		}
		if state != "" {
			if err := d.SetPlaylistSourceEntryState(ctx, row.PlaylistPID, "vid-a", state, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	put(testBinding("pl-waiting", now), PlaylistEntryWaiting)
	put(testBinding("pl-fetching", now), PlaylistEntryFetching)
	put(testBinding("pl-attached", now), PlaylistEntryAttached)
	put(testBinding("pl-no-row", now), "")
	put(testBinding("pl-mirror", now), PlaylistEntryTombstoned)
	put(copyBinding("pl-copy", "tk-1", now), PlaylistEntryWaiting)
	other := testBinding("pl-other-source", now)
	other.Source = "elsewhere"
	put(other, PlaylistEntryWaiting)
	if err := d.PutPlaylistSourceMapPending(ctx, "youtube", "vid-a", "us-1", "up-1", now); err != nil {
		t.Fatal(err)
	}
	due := func() map[string]bool {
		out := map[string]bool{}
		for _, pid := range []string{"pl-waiting", "pl-fetching", "pl-attached", "pl-no-row", "pl-copy", "pl-other-source", "pl-mirror"} {
			if lastAttempt(t, d, pid) == 0 {
				out[pid] = true
			}
		}
		return out
	}
	if copies, err := d.MarkPlaylistSourcesDueFor(ctx, "up-unrelated", false); err != nil || copies || len(due()) != 0 {
		t.Fatalf("an unrelated upload marked %v (copies %v, %v)", due(), copies, err)
	}
	if copies, err := d.MarkPlaylistSourcesDueFor(ctx, "up-1", true); err != nil || !copies {
		t.Fatalf("copies only = %v, %v", copies, err)
	}
	if got := due(); len(got) != 1 || !got["pl-copy"] {
		t.Fatalf("copies only marked %v", got)
	}
	if copies, err := d.MarkPlaylistSourcesDueFor(ctx, "up-1", false); err != nil || !copies {
		t.Fatalf("mark = %v, %v", copies, err)
	}
	if got := due(); len(got) != 4 || !got["pl-waiting"] || !got["pl-fetching"] || !got["pl-copy"] || !got["pl-mirror"] {
		t.Errorf("marked %v, want the two that wait, the copy and the mirror", got)
	}
}

// A due mark set while a run goes on outlives the run's closing record.
func TestADueMarkOutlivesTheRunsClosingRecord(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()
	if err := d.PutPlaylistSource(ctx, testBinding("pl-1", now)); err != nil {
		t.Fatal(err)
	}
	for name, closing := range map[string]func() error{
		"success": func() error { return d.RecordPlaylistSyncSuccess(ctx, "pl-1", now+5, PlaylistSyncCounts{}) },
		"failure": func() error { _, err := d.RecordPlaylistSyncFailure(ctx, "pl-1", "boom", now+5, 10); return err },
	} {
		if err := d.RecordPlaylistSyncAttempt(ctx, "pl-1", now+1); err != nil {
			t.Fatal(err)
		}
		if err := closing(); err != nil {
			t.Fatal(err)
		}
		if err := d.MarkPlaylistSourceDue(ctx, "pl-1", "tk-1"); err != nil {
			t.Fatal(err)
		}
		if got := lastAttempt(t, d, "pl-1"); got != now+5 {
			t.Errorf("%s with no mark, but one for a copy, left the stamp %d, want %d", name, got, now+5)
		}
		if err := d.MarkPlaylistSourceDue(ctx, "pl-1", ""); err != nil {
			t.Fatal(err)
		}
		if err := closing(); err != nil {
			t.Fatal(err)
		}
		if got := lastAttempt(t, d, "pl-1"); got != 0 {
			t.Errorf("%s overwrote the due mark with %d", name, got)
		}
	}
}

// A cancel holds a live binding's downloads for one of its intervals and
// makes it due, a suspended one keeping its schedule; the hold is stored
// with the binding, and ends when told.
func TestHoldPlaylistDownloads(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()
	before := now - int64(time.Hour)
	for pid, row := range map[string]PlaylistSourceRow{
		"pl-live": testBinding("pl-live", now), "pl-due": testBinding("pl-due", now), "pl-dropped": testBinding("pl-dropped", now),
		"pl-copy": copyBinding("pl-copy", "tk-1", now),
	} {
		row.IntervalHours, row.LastAttemptNS = 6, before
		if pid == "pl-due" || pid == "pl-dropped" {
			row.LastAttemptNS = 0
		}
		if err := d.PutPlaylistSource(ctx, row); err != nil {
			t.Fatal(err)
		}
		if err := d.HoldPlaylistDownloads(ctx, pid, now, pid != "pl-dropped"); err != nil {
			t.Fatal(err)
		}
	}
	held := func(pid string, until, attempt int64) PlaylistSourceRow {
		t.Helper()
		row, err := d.PlaylistSourceFor(ctx, pid)
		if err != nil {
			t.Fatal(err)
		}
		if row.DownloadsAfterNS != until || row.LastAttemptNS != attempt {
			t.Errorf("%s holds until %d, attempted %d; want %d and %d", pid, row.DownloadsAfterNS, row.LastAttemptNS, until, attempt)
		}
		return row
	}
	until := now + 6*int64(time.Hour)
	held("pl-due", until, 0)
	held("pl-dropped", until, now)
	held("pl-copy", 0, before)
	if err := d.PutPlaylistSource(ctx, held("pl-live", until, now)); err != nil {
		t.Fatal(err)
	}
	held("pl-live", until, now)
	if err := d.EndPlaylistDownloadHold(ctx, "pl-live"); err != nil {
		t.Fatal(err)
	}
	held("pl-live", 0, now)
}

// A download records its entries only while the playlist is bound as it
// left it; one with a row keeps its state and takes the new position.
func TestRecordPlaylistSourceEntriesNeedsItsBinding(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()
	row := copyBinding("pl-1", "tk-1", now)
	if err := d.PutPlaylistSource(ctx, row); err != nil {
		t.Fatal(err)
	}
	first := []PlaylistSourceEntry{{"vid-b", PlaylistEntryFetching, 0}, {"vid-a", PlaylistEntryWaiting, 1}}
	for name, tc := range map[string]struct{ task, source, url string }{
		"another task": {"tk-2", row.Source, row.URL}, "a sync": {"", row.Source, row.URL},
		"another source": {"tk-1", "elsewhere", row.URL}, "another link": {"tk-1", row.Source, "https://elsewhere.example"},
	} {
		if bound, err := d.RecordPlaylistSourceEntries(ctx, "pl-1", tc.task, tc.source, tc.url, first, now); err != nil || bound {
			t.Errorf("%s recorded (%v, %v)", name, bound, err)
		}
	}
	if got, err := d.PlaylistCopyEntries(ctx, "pl-1"); err != nil || len(got) != 0 {
		t.Fatalf("rows no binding asked for: %+v (%v)", got, err)
	}
	if bound, err := d.RecordPlaylistSourceEntries(ctx, "pl-1", "tk-1", row.Source, row.URL, first, now); err != nil || !bound {
		t.Fatalf("record = %v, %v", bound, err)
	}
	if err := d.SetPlaylistCopyEntryState(ctx, "pl-1", "tk-1", "vid-a", PlaylistEntryLinked, now); err != nil {
		t.Fatal(err)
	}
	if err := d.SetPlaylistCopyEntryState(ctx, "pl-1", "tk-2", "vid-b", PlaylistEntryLinked, now); err != nil {
		t.Fatal(err)
	}
	again := []PlaylistSourceEntry{{"vid-a", PlaylistEntryFetching, 0}, {"vid-c", PlaylistEntryFetching, 1}, {"vid-b", PlaylistEntryFetching, 2}}
	if _, err := d.RecordPlaylistSourceEntries(ctx, "pl-1", "tk-1", row.Source, row.URL, again, now); err != nil {
		t.Fatal(err)
	}
	got, err := d.PlaylistCopyEntries(ctx, "pl-1")
	if err != nil {
		t.Fatal(err)
	}
	want := []PlaylistSourceEntry{{"vid-a", PlaylistEntryLinked, 0}, {"vid-c", PlaylistEntryFetching, 1}, {"vid-b", PlaylistEntryFetching, 2}}
	if !slices.Equal(got, want) {
		t.Errorf("entries = %+v, want %+v", got, want)
	}

	// Ending the copy takes binding and rows, unless a bind took its place.
	if err := d.EndPlaylistCopy(ctx, "pl-1", "tk-2"); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.PlaylistCopyEntries(ctx, "pl-1"); len(got) != 3 {
		t.Fatalf("another task's end left %d rows, want all three", len(got))
	}
	if err := d.EndPlaylistCopy(ctx, "pl-1", "tk-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PlaylistSourceFor(ctx, "pl-1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the ended copy still has a binding (%v)", err)
	}
	if got, _ := d.PlaylistCopyEntries(ctx, "pl-1"); len(got) != 0 {
		t.Errorf("the ended copy left %+v", got)
	}
	if err := d.PutPlaylistSource(ctx, testBinding("pl-2", now)); err != nil {
		t.Fatal(err)
	}
	if err := d.EndPlaylistCopy(ctx, "pl-2", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PlaylistSourceFor(ctx, "pl-2"); err != nil {
		t.Errorf("ending no copy took a sync's binding (%v)", err)
	}
}

func TestPlaylistDownloadActive(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	for id, state := range map[string]string{"tk-queued": "queued", "tk-running": "running", "tk-done": "done", "tk-ending": "done", "tk-settling": "canceled", "tk-canceled": "canceled"} {
		if err := d.InsertToolTask(ctx, ToolTask{ID: id, Type: "acquire", State: state, Params: `{"playlistPid":"pl-` + id + `"}`, ResultPIDs: "[]", CreatedAtNS: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.w.ExecContext(ctx, `UPDATE tool_tasks SET settle_pending = 1 WHERE id IN ('tk-settling', 'tk-ending')`); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"tk-queued": true, "tk-running": true, "tk-settling": true, "tk-canceled": false, "tk-done": false, "tk-ending": false, "tk-none": false} {
		if got, err := d.PlaylistDownloadActive(ctx, "acquire", "pl-"+id); err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", id, got, err, want)
		}
	}
	if got, err := d.PlaylistDownloadActive(ctx, "playlist-sync", "pl-tk-queued"); err != nil || got {
		t.Errorf("another type = %v, %v", got, err)
	}
}
