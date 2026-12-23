package service

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	waxtap "github.com/colespringer/waxtap/v3"
)

// turnsFixture is a server whose source worker lets others go first after
// every download, over src, a list of all its videos but "solo". A link to
// "solo" is asked for as during is fetched, by ask's return.
func turnsFixture(t *testing.T, src *mixSource, during string) (context.Context, *Library, *UserCtx, func() string) {
	t.Helper()
	src.list = slices.DeleteFunc(slices.Clone(src.list), func(id string) bool { return id == "solo" })
	ctx, svc, uc := mixFixture(t, src)
	svc.Tools.sourceTurnBound = time.Nanosecond
	var solo string
	src.before = func(_ context.Context, id string) {
		if id != during || solo != "" {
			return
		}
		task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=solo", false, "music", "", "", nil, nil)
		if err != nil {
			t.Error(err)
			return
		}
		solo = task.ID
	}
	return ctx, svc, uc, func() string { return solo }
}

// A list that has downloaded for its turn lets a link asked for meanwhile go
// first, and goes on where it was. It fetches nothing twice, and waits over
// nothing that went wrong.
func TestALongDownloadLetsOneAskedForSinceGoFirst(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three", "solo")
	ctx, svc, uc, solo := turnsFixture(t, src, "one")
	long := acquireMix(t, ctx, svc, uc, "music", "", nil)

	row := storedTask(t, ctx, svc, long)
	if row.State != taskStateRunning || row.WaitReason != waitOtherDownloads || row.Error != "" || row.ErrorCode != "" || row.Attempts != 0 {
		t.Errorf("the list = %s waiting on %q, error %q (%s), %d attempts; want it waiting for the link alone", row.State, row.WaitReason, row.Error, row.ErrorCode, row.Attempts)
	}
	if dto, err := svc.Tools.GetToolTaskFor(ctx, uc, long); err != nil || dto.WaitReason != waitOtherDownloads || dto.RetryAtNS != 0 {
		t.Errorf("the list says it waits on %q until %d (%v), want no time", dto.WaitReason, dto.RetryAtNS, err)
	}
	if got := src.fetched(); !maps.Equal(got, map[string]int{"one": 1}) {
		t.Errorf("fetched before it stopped: %v, want one alone", got)
	}

	drainOnce(t, ctx, svc)
	if state := storedTask(t, ctx, svc, solo()).State; state != taskStateDone {
		t.Fatalf("the link = %s, want it done next", state)
	}
	drainOnce(t, ctx, svc)
	if state, sum := summaryOf(t, ctx, svc, long); state != taskStateDone || !slices.Equal(sum.Entries, []string{"one", "two", "three"}) {
		t.Errorf("the list = %s with %v, want it done with all three", state, sum.Entries)
	}
	if got := src.fetched(); !maps.Equal(got, map[string]int{"one": 1, "two": 1, "three": 1, "solo": 1}) {
		t.Errorf("fetched %v, want each once", got)
	}
}

// It stops between two albums, never in one, and never in a book, which is
// one whatever its parts say. The track that says an album has ended begins
// the next, which is fetched whole once the list goes on.
func TestALongDownloadStopsBetweenAlbums(t *testing.T) {
	t.Parallel()
	ids := []string{"one", "two", "three", "four"}
	for name, tc := range map[string]struct {
		media  string
		albums []string
		first  []string // fetched before it stops
		again  string   // of those, fetched again
		want   []string
	}{
		"an album":                 {media: "music", albums: []string{"Pair", "Pair", "Pair", "Pair"}, first: ids, want: []string{"Pair"}},
		"an album after another":   {media: "music", albums: []string{"First", "First", "Pair", "Pair"}, first: ids[:3], again: "three", want: []string{"First", "Pair"}},
		"songs, each from its own": {media: "music", albums: []string{"First", "Second", "Third", "Fourth"}, first: ids[:2], again: "two", want: []string{"First", "Second", "Third", "Fourth"}},
		"songs with no album":      {media: "music", albums: []string{"", "", "", ""}, first: ids[:1], want: ids},
		"a song after an album":    {media: "music", albums: []string{"First", "First", "", "Pair"}, first: ids[:3], want: []string{"First", "three", "Pair"}},
		"the parts of a book":      {media: "audiobook", albums: []string{"", "", "", ""}, first: ids, want: []string{"The Mix"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, append(slices.Clone(ids), "solo")...)
			tags := map[string]map[string]string{"solo": nil}
			for i, id := range ids {
				tags[id] = nil
				if tc.albums[i] != "" {
					tags[id] = map[string]string{"ALBUM": tc.albums[i]}
				}
			}
			src.audio = taggedAudio(t, tags)
			ctx, svc, uc, _ := turnsFixture(t, src, "one")
			long := acquireMix(t, ctx, svc, uc, tc.media, "", nil)
			if got := slices.Sorted(maps.Keys(src.fetched())); !slices.Equal(got, slices.Sorted(slices.Values(tc.first))) {
				t.Errorf("fetched in its first turn: %v, want %v", got, tc.first)
			}
			// Bounded, so a worker that gets nowhere fails the test.
			for range 5 {
				svc.Tools.DrainSourceToolTasks(ctx)
			}
			if state, sum := summaryOf(t, ctx, svc, long); state != taskStateDone || !slices.Equal(sum.Entries, tc.want) {
				t.Errorf("the list = %s with %v, want it done with %v", state, sum.Entries, tc.want)
			}
			want := map[string]int{"solo": 1}
			for _, id := range ids {
				want[id] = 1
			}
			if tc.again != "" {
				want[tc.again] = 2
			}
			if got := src.fetched(); !maps.Equal(got, want) {
				t.Errorf("fetched %v, want %v", got, want)
			}
			if n := uploadsWithoutEntry(t, ctx, svc); n != 0 {
				t.Errorf("%d staged files have no entry, want none", n)
			}
		})
	}
}

// A sync stops for a link the same way: done, as far as it went, and due
// again behind what it let go first.
func TestALongSyncLetsOneAskedForSinceGoFirst(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three", "solo")
	ctx, svc, uc, solo := turnsFixture(t, src, "one")
	pid := boundPlaylist(t, ctx, svc, uc)
	first, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	if sum := syncSummary(t, ctx, svc, first.ID); sum["queued"] != 1 || sum["unavailable"] != 0 {
		t.Errorf("the first run reads %v, want one queued", sum)
	}
	svc.Playlists.SyncDuePlaylistSources(ctx)
	if got := queuedSyncs(t, ctx, svc, pid); len(got) != 1 {
		t.Errorf("%d syncs are queued for the rest, want one", len(got))
	}
	drainOnce(t, ctx, svc)
	if state := storedTask(t, ctx, svc, solo()).State; state != taskStateDone {
		t.Fatalf("the link = %s, want it done next", state)
	}
	drainOnce(t, ctx, svc)
	if got := src.fetched(); !maps.Equal(got, map[string]int{"one": 1, "two": 1, "three": 1, "solo": 1}) {
		t.Errorf("fetched %v, want each once", got)
	}
	svc.Playlists.SyncDuePlaylistSources(ctx)
	if svc.Tools.DrainSourceToolTasks(ctx) {
		t.Error("the playlist is due still with nothing left to download")
	}
}

// queuedSyncs lists the playlist's syncs that have yet to start.
func queuedSyncs(t *testing.T, ctx context.Context, svc *Library, pid string) []string {
	t.Helper()
	rows, err := svc.db.Writer().QueryContext(ctx, `
		SELECT id FROM tool_tasks WHERE type = ? AND item_pid = ? AND state = ?`, taskTypePlaylistSync, pid, taskStateQueued)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// A sync that ends before it is through, for others or over an edit, goes on
// in another run. After one the person asked for, a failure there tells them
// too, however many runs on, and after a scheduled one nobody.
func TestTheRestOfASyncAskedForTellsItsFailure(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, pid string, asked bool) {
		t.Helper()
		if !asked {
			svc.Playlists.SyncDuePlaylistSources(ctx)
			return
		}
		if _, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid); err != nil {
			t.Fatal(err)
		}
	}
	// fails fills the account's quota, runs what is left and says whom the
	// last run told.
	fails := func(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, pid string, asked bool) {
		t.Helper()
		if rows := inboxOf(t, ctx, svc, uc, "tool-task-failed"); len(rows) != 0 {
			t.Fatalf("the runs before it filed %+v", rows)
		}
		if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE users SET upload_quota_bytes = 1`); err != nil {
			t.Fatal(err)
		}
		svc.Playlists.SyncDuePlaylistSources(ctx)
		last := queuedSyncs(t, ctx, svc, pid)
		if len(last) != 1 {
			t.Fatalf("%d syncs are queued for the rest, want one", len(last))
		}
		drainOnce(t, ctx, svc)
		if row := storedTask(t, ctx, svc, last[0]); row.State != taskStateFailed || row.ErrorCode != string(KindQuota) {
			t.Fatalf("the last run = %s with %q (%s), want it stopped by the quota", row.State, row.Error, row.ErrorCode)
		}
		var told []string
		for _, n := range inboxOf(t, ctx, svc, uc, "tool-task-failed") {
			told = append(told, n.TargetPID)
		}
		if !asked {
			last = nil
		}
		if !slices.Equal(told, last) {
			t.Errorf("the failure told of %v, want %v", told, last)
		}
	}
	for _, asked := range []bool{true, false} {
		t.Run(fmt.Sprintf("two runs that let others go first, asked %v", asked), func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three", "solo", "duo")
			src.list = []string{"one", "two", "three"}
			ctx, svc, uc := mixFixture(t, src)
			svc.Tools.sourceTurnBound = time.Nanosecond
			links := map[string]string{"one": "solo", "two": "duo"}
			src.before = func(_ context.Context, id string) {
				link, ok := links[id]
				if delete(links, id); !ok {
					return
				}
				if _, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v="+link, false, "music", "", "", nil, nil); err != nil {
					t.Error(err)
				}
			}
			pid := boundPlaylist(t, ctx, svc, uc)
			start(t, ctx, svc, uc, pid, asked)
			for range 2 {
				drainOnce(t, ctx, svc) // the sync
				svc.Playlists.SyncDuePlaylistSources(ctx)
				drainOnce(t, ctx, svc) // the link
			}
			if got := src.fetched(); !maps.Equal(got, map[string]int{"one": 1, "two": 1, "solo": 1, "duo": 1}) {
				t.Fatalf("fetched %v, want all but the last of the list", got)
			}
			fails(t, ctx, svc, uc, pid, asked)
		})
		t.Run(fmt.Sprintf("one that met an edit, asked %v", asked), func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three", "solo")
			src.list = []string{"one", "two"}
			ctx, svc, uc := mixFixture(t, src)
			// One left to review is what counts against the quota.
			if _, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=solo", false, "music", "", "", nil, nil); err != nil {
				t.Fatal(err)
			}
			drainOnce(t, ctx, svc)
			no := false
			_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: true}, &no)
			drainOnce(t, ctx, svc)
			svc.Playlists.sourceHook = func(at string) {
				if at != "mapped" {
					return
				}
				svc.Playlists.sourceHook = nil
				name := "Renamed"
				if _, err := svc.Playlists.UpdatePlaylist(ctx, uc, pid, PlaylistUpdate{Name: &name}); err != nil {
					t.Error(err)
				}
			}
			start(t, ctx, svc, uc, pid, asked)
			src.set(func() { src.list = append(src.list, "three") })
			drainOnce(t, ctx, svc)
			fails(t, ctx, svc, uc, pid, asked)
		})
	}
}

// A track given back as the server stops leaves nothing behind that would
// read as held: the next run fetches it.
func TestATrackGivenBackInAStopIsFetchedAgain(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	src.audio = albumAudio(t, "Pair", "one", "two")
	ctx, svc, uc := mixFixture(t, src)
	stopped := false
	src.before = func(_ context.Context, id string) {
		if id == "two" && !stopped {
			stopped = true
			panic("the server went")
		}
	}
	task, err := svc.Ingest.StartAcquisition(ctx, uc, mixLink, false, "music", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() { _ = recover() }()
		drainOnce(t, ctx, svc)
	}()
	row := storedTask(t, ctx, svc, task.ID)
	upload, _ := uploadOf(t, ctx, svc, "one")
	stopping, stop := context.WithCancel(ctx)
	stop()
	svc.Ingest.giveBack(stopping, &row, uc, upload)

	drainTaskAt(t, ctx, svc, time.Now().Add(time.Hour))
	if state, sum := summaryOf(t, ctx, svc, task.ID); state != taskStateDone || sum.Known != nil || !slices.Equal(sum.Entries, []string{"Pair"}) {
		t.Errorf("the list = %s with %v, %v held; want it done with its album", state, sum.Entries, sum.Known)
	}
	if got := src.fetched(); got["one"] != 2 {
		t.Errorf("fetched %v, want the one given back again", got)
	}
	if n := uploadsWithoutEntry(t, ctx, svc); n != 0 {
		t.Errorf("%d staged files have no entry, want none", n)
	}
}

// One asked for since gets a turn of its own, and one longer than that then
// waits for what was there before it. Neither downloads what the other has.
func TestALongDownloadAskedForSinceGetsOneTurn(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three")
	ctx, svc, uc, _ := turnsFixture(t, src, "")
	var later string
	src.before = func(context.Context, string) {
		if later != "" {
			return
		}
		task, err := svc.Ingest.StartAcquisition(ctx, uc, mixLink, false, "music", "", "", nil, nil)
		if err != nil {
			t.Error(err)
			return
		}
		later = task.ID
	}
	first := acquireMix(t, ctx, svc, uc, "music", "", nil)
	var ran []string
	for range 3 {
		drainOnce(t, ctx, svc)
		ran = append(ran, fmt.Sprintf("%s and %s after %d", storedTask(t, ctx, svc, first).State, storedTask(t, ctx, svc, later).State, len(src.fetched())))
	}
	if want := []string{"running and running after 2", "done and running after 3", "done and done after 3"}; !slices.Equal(ran, want) {
		t.Errorf("the first and the later list, and the videos fetched: %v, want %v", ran, want)
	}
	if got := src.fetched(); !maps.Equal(got, map[string]int{"one": 1, "two": 1, "three": 1}) {
		t.Errorf("fetched %v, want each once", got)
	}
}

// A link whose turn the source or a stop of the server cut short has not had
// it: it goes before the list again.
func TestALinkCutShortKeepsItsTurn(t *testing.T) {
	t.Parallel()
	t.Run("by a throttle", func(t *testing.T) {
		t.Parallel()
		src := newMix(t, "one", "two", "three", "four", "solo")
		ctx, svc, uc, solo := turnsFixture(t, src, "one")
		src.fails["solo"] = &waxtap.RateLimitError{RetryAfter: time.Hour, StatusCode: 429}
		ask := src.before
		src.before = func(ctx context.Context, id string) {
			ask(ctx, id)
			if id != "two" {
				return
			}
			src.set(func() { delete(src.fails, "solo") })
			// The time the source asked for is over.
			if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE tool_tasks SET lease_until_ns = 0 WHERE id = ?`, solo()); err != nil {
				t.Error(err)
			}
		}
		acquireMix(t, ctx, svc, uc, "music", "", nil)
		drainOnce(t, ctx, svc) // the link, throttled
		if row := storedTask(t, ctx, svc, solo()); row.State != taskStateRunning || row.WaitReason != "rate-limited" {
			t.Fatalf("the link = %s waiting on %q, want it throttled", row.State, row.WaitReason)
		}
		drainOnce(t, ctx, svc) // the list, until the link's time comes
		drainOnce(t, ctx, svc)
		if state := storedTask(t, ctx, svc, solo()).State; state != taskStateDone || src.fetched()["three"] != 0 {
			t.Errorf("the link = %s with %v fetched, want it done before the list goes on", state, src.fetched())
		}
	})
	t.Run("by a stop", func(t *testing.T) {
		t.Parallel()
		src := newMix(t, "one", "two", "three", "solo")
		ctx, svc, uc, solo := turnsFixture(t, src, "one")
		ask, stopped := src.before, false
		src.before = func(ctx context.Context, id string) {
			ask(ctx, id)
			if id == "solo" && !stopped {
				stopped = true
				panic("the server went")
			}
		}
		acquireMix(t, ctx, svc, uc, "music", "", nil)
		func() {
			defer func() { _ = recover() }()
			drainOnce(t, ctx, svc)
		}()
		drainTaskAt(t, ctx, svc, time.Now().Add(time.Hour)) // both leases are over
		if state := storedTask(t, ctx, svc, solo()).State; state != taskStateDone {
			t.Errorf("the link = %s after the start, want it done first", state)
		}
	})
}

// What the person removes in Uploads while their list waits stays removed.
func TestADownloadRemovedWhileItsListWaitsStaysOut(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three", "solo")
	ctx, svc, uc, _ := turnsFixture(t, src, "one")
	long := acquireMix(t, ctx, svc, uc, "music", "", nil)
	upload, _ := uploadOf(t, ctx, svc, "one")
	if err := svc.Ingest.DeleteUpload(ctx, uc, upload); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		svc.Tools.DrainSourceToolTasks(ctx)
	}
	if state := storedTask(t, ctx, svc, long).State; state != taskStateDone {
		t.Errorf("the list = %s, want it done", state)
	}
	if got := src.fetched(); !maps.Equal(got, map[string]int{"one": 1, "two": 1, "three": 1, "solo": 1}) {
		t.Errorf("fetched %v, want each once", got)
	}
}

// Before its turn is over, or with only a sync nobody asked for behind it, a
// download goes on.
func TestADownloadGoesOnWithinItsTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		turn time.Duration
		sync bool
	}{
		"within its turn":      {turn: time.Hour},
		"before a sync's turn": {turn: time.Nanosecond, sync: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three", "solo")
			during := "one"
			if tc.sync {
				during = ""
			}
			ctx, svc, uc, _ := turnsFixture(t, src, during)
			svc.Tools.sourceTurnBound = tc.turn
			if tc.sync {
				boundPlaylist(t, ctx, svc, uc)
				ask := src.before
				src.before = func(ctx context.Context, id string) {
					ask(ctx, id)
					svc.Playlists.SyncDuePlaylistSources(ctx)
				}
			}
			long := acquireMix(t, ctx, svc, uc, "music", "", nil)
			if state := storedTask(t, ctx, svc, long).State; state != taskStateDone {
				t.Errorf("the list = %s after its first run, want it done", state)
			}
			if tc.sync && !svc.Tools.DrainSourceToolTasks(ctx) {
				t.Error("no sync was waiting, so nothing was tried")
			}
		})
	}
}
