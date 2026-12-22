package service

import (
	"context"
	"slices"
	"testing"
	"time"

	waxtap "github.com/colespringer/waxtap/v3"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// The first sync follows the download at once: the end that wakes the sweep
// for it is over to the sweep even before its last step is recorded.
func TestTheFirstSyncFollowsADownloadWhoseEndIsStillBeingRecorded(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := mixFixture(t, newMix(t, "one"))
	if _, err := svc.db.Writer().ExecContext(ctx, `CREATE TRIGGER stalled BEFORE UPDATE OF settle_pending ON tool_tasks
		WHEN NEW.settle_pending = 0 AND OLD.settle_pending <> 0 BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: true}, nil)
	drainOnce(t, ctx, svc)
	if !syncWoken(svc) {
		t.Fatal("the download's end woke no sweep")
	}
	svc.Playlists.SyncDuePlaylistSources(ctx)
	if !slices.ContainsFunc(queuedTasks(t, ctx, svc, uc), func(d ToolTaskDTO) bool { return d.Type == taskTypePlaylistSync }) {
		t.Error("the wake queued no sync")
	}
}

// slowList is a source whose listing, with listing set, goes on until the
// sync is canceled.
type slowList struct {
	*mixSource
	listing func()
}

func (s *slowList) PlaylistSnapshot(ctx context.Context, url string, o syncsource.SnapshotOptions) (*syncsource.PlaylistSnapshot, error) {
	if s.listing == nil {
		return s.mixSource.PlaylistSnapshot(ctx, url, o)
	}
	s.listing()
	<-ctx.Done()
	return nil, ctx.Err()
}

// activeSync is the playlist's queued or running sync.
func activeSync(t *testing.T, ctx context.Context, svc *Library, pid string) wdb.ToolTask {
	t.Helper()
	task, err := svc.db.ActiveToolTask(ctx, taskTypePlaylistSync, pid)
	if err != nil {
		t.Fatalf("the playlist's sync: %v", err)
	}
	return task
}

// A sync canceled while it lists its source is over until the next
// scheduled run.
func TestASyncCanceledWhileItListsStaysCanceled(t *testing.T) {
	t.Parallel()
	src := &slowList{mixSource: newMix(t, "one")}
	ctx, svc, uc := mixFixture(t, src)
	pid := bindMix(t, ctx, svc, uc)
	runs := 0
	src.listing = func() {
		runs++
		if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, activeSync(t, ctx, svc, pid).ID); err != nil {
			t.Error(err)
		}
	}
	if _, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid); err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	for range 5 {
		syncAfter(t, ctx, svc, time.Minute)
	}
	if runs != 1 {
		t.Errorf("five minutes on, a sync canceled each time ran %d times, want once", runs)
	}
	syncAfter(t, ctx, svc, time.Hour)
	if runs != 2 {
		t.Errorf("an interval on, it ran %d times, want the scheduled run", runs)
	}
}

// A sync canceled before it began does nothing of what it was queued for,
// whether the person or the schedule started it: a mirror that trashes
// keeps the track that left its source until the next scheduled run.
func TestASyncCanceledWhileQueuedStaysCanceled(t *testing.T) {
	t.Parallel()
	for name, asked := range map[string]bool{"asked for": true, "scheduled": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two")
			ctx, svc, uc := mixFixture(t, src)
			_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: true}, nil)
			drainOnce(t, ctx, svc)
			decide(t, ctx, svc, uc, "as-is", "one", "two")
			syncMix(t, ctx, svc, uc, pid)
			if _, err := svc.Playlists.SetPlaylistSource(ctx, uc, pid, PlaylistSourceUpdateDTO{Mode: "mirror-trash", IntervalHours: 6}); err != nil {
				t.Fatal(err)
			}
			src.set(func() { src.list = []string{"one"} })
			if asked {
				if _, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE playlist_source SET last_attempt_ns = ?`, time.Now().Add(-7*time.Hour).UnixNano()); err != nil {
					t.Fatal(err)
				}
				svc.Playlists.SyncDuePlaylistSources(ctx)
			}
			if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, activeSync(t, ctx, svc, pid).ID); err != nil {
				t.Fatal(err)
			}
			if syncAfter(t, ctx, svc, time.Minute) {
				t.Error("the canceled sync came back within a minute")
			}
			wantMembers(t, ctx, svc, uc, pid, "a minute after the cancel", "one", "two")
			trashed := func() (n int) {
				if err := svc.db.Reader().QueryRowContext(ctx, `SELECT last_trashed FROM playlist_source`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			if n := trashed(); n != 0 {
				t.Errorf("%d went to the trash after the cancel", n)
			}
			syncAfter(t, ctx, svc, 6*time.Hour)
			wantMembers(t, ctx, svc, uc, pid, "after the next scheduled run", "one")
			if n := trashed(); n != 1 {
				t.Errorf("the scheduled run trashed %d, want 1", n)
			}
		})
	}
}

// What lands while a sync is still going joins although the person cancels
// it then, and brings nothing else with it.
func TestALandingDuringACanceledSyncStillJoins(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three")
	src.fails["two"] = verdict(waxtap.ErrRateLimited)
	ctx, svc, uc := mixFixture(t, src)
	pid := bindMix(t, ctx, svc, uc)
	task, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	decide(t, ctx, svc, uc, "as-is", "one")
	if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, task.ID); err != nil {
		t.Fatal(err)
	}
	src.set(func() { src.fails, src.fetches = map[string]error{}, nil })
	if !syncAfter(t, ctx, svc, time.Minute) {
		t.Error("what landed before the cancel joins only an interval later")
	}
	wantMembers(t, ctx, svc, uc, pid, "a minute after the cancel", "one")
	if got := src.fetched(); len(got) > 0 {
		t.Errorf("the canceled sync went on: %v", got)
	}
}

// The downloads a cancel holds are let go one interval after it, whatever
// landed meanwhile. A mode changed since takes its own grace first.
func TestAHoldEndsAnIntervalAfterTheCancel(t *testing.T) {
	t.Parallel()
	for name, remode := range map[string]bool{"a landing": false, "a changed mode": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three")
			src.fails["two"] = verdict(waxtap.ErrRateLimited)
			ctx, svc, uc := mixFixture(t, src)
			id, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: true}, nil)
			drainOnce(t, ctx, svc)
			if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, id); err != nil {
				t.Fatal(err)
			}
			src.set(func() { src.fails, src.fetches = map[string]error{}, nil })
			syncAfter(t, ctx, svc, 0)
			syncAfter(t, ctx, svc, 5*time.Hour)
			decide(t, ctx, svc, uc, "as-is", "one")
			syncAfter(t, ctx, svc, 0)
			wantMembers(t, ctx, svc, uc, pid, "five hours after the cancel", "one")
			if remode {
				if _, err := svc.Playlists.SetPlaylistSource(ctx, uc, pid, PlaylistSourceUpdateDTO{Mode: "append", IntervalHours: 6}); err != nil {
					t.Fatal(err)
				}
			}
			if got := src.fetched(); len(got) > 0 {
				t.Fatalf("the hold let %v through", got)
			}
			if ran := syncAfter(t, ctx, svc, 61*time.Minute); ran == remode {
				t.Errorf("six hours after the cancel a sync ran: %v", ran)
			}
			if remode {
				syncAfter(t, ctx, svc, 5*time.Hour)
			}
			if got := len(src.fetched()); got != 2 {
				t.Errorf("the run that ends the hold fetched %v, want the rest", src.fetched())
			}
		})
	}
}
