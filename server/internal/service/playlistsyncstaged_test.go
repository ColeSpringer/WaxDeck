package service

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin/source"
	catalogerr "github.com/colespringer/waxbin/waxerr"
	waxtap "github.com/colespringer/waxtap/v3"

	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// A cut-short batch counts the task's staged items against the batch and
// the staged items it no longer lists.
func TestACutShortBatchCountsWhatEarlierRunsStaged(t *testing.T) {
	t.Parallel()
	fetched := []fetchedItem{{Key: "one"}, {Key: "two"}}
	for name, batch := range map[string][]acquireItem{
		"all listed":        {{GUID: "one"}, {GUID: "two"}, {GUID: "three"}},
		"staged not listed": {{GUID: "three"}},
		"one of them":       {{GUID: "two"}, {GUID: "three"}},
	} {
		if got := cutShort(fetched, batch, nil); got.staged != 2 || got.total != 3 {
			t.Errorf("%s: %d of %d, want 2 of 3", name, got.staged, got.total)
		}
	}
}

// failingLister lists three videos and fails the fetch of each video in
// fail, comma-separated ("two" when unset), with err until healed.
type failingLister struct {
	stallingLister
	fail   string
	err    error
	healed atomic.Bool
	// snaps counts the listings asked of it.
	snaps atomic.Int32
}

func (s *failingLister) PlaylistSnapshot(ctx context.Context, id string, opts syncsource.SnapshotOptions) (*syncsource.PlaylistSnapshot, error) {
	s.snaps.Add(1)
	return s.stallingLister.PlaylistSnapshot(ctx, id, opts)
}

func (s *failingLister) FetchWith(ctx context.Context, req source.FetchRequest, w io.Writer, opts syncsource.FetchOptions) (*source.FetchResult, error) {
	for id := range strings.SplitSeq(cmp.Or(s.fail, "two"), ",") {
		if strings.HasSuffix(req.URL, "="+id) && !s.healed.Load() {
			return nil, s.err
		}
	}
	return s.stallingLister.FetchWith(ctx, req, w, opts)
}

// syncSummary is a finished sync's summary counts.
func syncSummary(t *testing.T, ctx context.Context, svc *Library, id string) map[string]int {
	t.Helper()
	row := storedTask(t, ctx, svc, id)
	if row.State != taskStateDone {
		t.Fatalf("sync = %s (error %q), want it done", row.State, row.Error)
	}
	var sum map[string]int
	if err := json.Unmarshal([]byte(row.Summary), &sum); err != nil {
		t.Fatal(err)
	}
	return sum
}

// Two items in a row the link or the bridge failed on mid-sync stop the
// batch and the sync waits to try again, neither given up on; a throttle
// or a bot check stops it at once; a lone item that failed in passing is
// skipped and counted unavailable, and the batch goes on.
func TestASyncWaitsOutTheLinkAndSkipsWhatTheSourceRefuses(t *testing.T) {
	t.Parallel()
	stall := catalogerr.Wrap(catalogerr.CodeIO, "fetch", &url.Error{Op: "Get", URL: "https://rr1.example/videoplayback", Err: tapStall{}})
	for name, tc := range map[string]struct {
		err          error
		fail         string
		wait, reason string
	}{
		"timed out twice":      {stall, "one,two", "source-retry", reasonTimedOut},
		"unreachable twice":    {&url.Error{Op: "Get", URL: "https://rr1.example/videoplayback", Err: io.ErrUnexpectedEOF}, "one,two", "source-retry", reasonUnreachable},
		"rate limited at once": {waxtap.ErrRateLimited, "two", "rate-limited", reasonRateLimited},
		"bot checked at once":  {botCheck, "two", "source-retry", reasonBotCheck},
		// YouTube refusing the bridge's streams, and WaxSeal refusing its
		// tokens, as WaxTap reports each.
		"stream refused twice": {&waxtap.HTTPStatusError{StatusCode: 403, Status: "403 Forbidden",
			URL: "https://rr1.example/videoplayback?sig=x"}, "one,two", "source-retry", reasonSourceBroken},
		"token refused twice": {fmt.Errorf("%w: PO token provider failed: %w", waxtap.ErrNeedsPOToken,
			&waxtap.SidecarResponseError{Label: "bgutil PO-token server", StatusCode: 502, Code: "mint-failed"}),
			"one,two", "source-retry", reasonSourceBroken},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := &failingLister{fail: tc.fail, err: tc.err}
			ctx, svc, uc := acquireFixture(t, src)
			pid := boundPlaylist(t, ctx, svc, uc)
			task, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
			if err != nil {
				t.Fatal(err)
			}
			drainOnce(t, ctx, svc)
			row := storedTask(t, ctx, svc, task.ID)
			var params map[string]string
			_ = json.Unmarshal([]byte(row.ErrorParams), &params)
			if row.State != taskStateRunning || row.WaitReason != tc.wait || params["reason"] != tc.reason {
				t.Fatalf("sync = %s waiting on %q (params %v, error %q), want it waiting %s for %s",
					row.State, row.WaitReason, params, row.Error, tc.wait, tc.reason)
			}
			if got := src.fetchCounts()["https://tube.example/watch?v=three"]; got != 0 {
				t.Errorf("the item after the failure was fetched %d times, want the batch stopped", got)
			}
			src.healed.Store(true)
			drainTaskAt(t, ctx, svc, time.Now().Add(24*time.Hour))
			if sum := syncSummary(t, ctx, svc, task.ID); sum["unavailable"] != 0 {
				t.Errorf("the retried sync reads %v, want nothing unavailable", sum)
			}
			// The run after the wait goes by the list the first one read.
			if n := src.snaps.Load(); n != 1 {
				t.Errorf("the source was asked for its list %d times, want once", n)
			}
		})
	}
	t.Run("one bad video between good ones", func(t *testing.T) {
		t.Parallel()
		src := &failingLister{err: fmt.Errorf("%w: chunk at offset 0", waxtap.ErrIncompleteStream)}
		ctx, svc, uc := acquireFixture(t, src)
		pid := boundPlaylist(t, ctx, svc, uc)
		task, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
		if err != nil {
			t.Fatal(err)
		}
		drainOnce(t, ctx, svc)
		if sum := syncSummary(t, ctx, svc, task.ID); sum["unavailable"] != 1 || sum["queued"] != 2 {
			t.Errorf("the sync reads %v, want the bad video skipped as unavailable and the rest queued", sum)
		}
	})
	t.Run("refused by the source", func(t *testing.T) {
		t.Parallel()
		src := &failingLister{err: waxtap.ErrVideoUnavailable}
		ctx, svc, uc := acquireFixture(t, src)
		pid := boundPlaylist(t, ctx, svc, uc)
		task, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
		if err != nil {
			t.Fatal(err)
		}
		drainOnce(t, ctx, svc)
		if sum := syncSummary(t, ctx, svc, task.ID); sum["unavailable"] != 1 || sum["queued"] != 2 {
			t.Errorf("the sync reads %v, want the refused item skipped as unavailable and the rest queued", sum)
		}
	})
}

// Sync now asks the source again, of a sync waiting to try again too: a
// video added since its last run listed comes with that press, made while
// the sync waits or as its run was reading the list.
func TestSyncNowReadsTheSourceAgainForAWaitingSync(t *testing.T) {
	t.Parallel()
	for name, reading := range map[string]bool{"pressed while it waits": false, "pressed as a run reads the list": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three")
			src.list = []string{"one", "two"}
			src.fails["two"] = verdict(waxtap.ErrRateLimited)
			ctx, svc, uc := mixFixture(t, src)
			pid := bindMix(t, ctx, svc, uc)
			task, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
			if err != nil {
				t.Fatal(err)
			}
			press := func() {
				src.set(func() { src.list, src.listed = []string{"one", "two", "three"}, nil })
				again, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
				if err != nil || again.ID != task.ID {
					t.Errorf("the press answered %q, %v; want the sync %q", again.ID, err, task.ID)
				}
			}
			if reading {
				src.set(func() { src.listed = press })
			}
			drainOnce(t, ctx, svc)
			if row := storedTask(t, ctx, svc, task.ID); row.State != taskStateRunning || row.WaitReason != "rate-limited" {
				t.Fatalf("sync = %s waiting on %q (error %q), want it waiting", row.State, row.WaitReason, row.Error)
			}
			if !reading {
				press()
			}
			src.set(func() { src.fails = map[string]error{} })
			drainTaskAt(t, ctx, svc, time.Now().Add(24*time.Hour))
			syncSummary(t, ctx, svc, task.ID)
			if got := src.fetched(); got["three"] != 1 {
				t.Errorf("fetched %v, want the video added since the first listing", got)
			}
		})
	}
}

// An empty answer refuses a mirror's run and is not what the next try goes
// by: that one reads the source again, and goes on when it answers in full.
func TestAnEmptyAnswerIsAskedForAgain(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	ctx, svc, uc := mixFixture(t, src)
	pid := playlistAs(t, ctx, svc, uc, "Mirrored", "private", nil)
	if _, err := svc.Playlists.SetPlaylistSource(ctx, uc, pid, PlaylistSourceUpdateDTO{URL: mixLink, Mode: "mirror", IntervalHours: 1, NamesSource: true}); err != nil {
		t.Fatal(err)
	}
	syncMix(t, ctx, svc, uc, pid)
	src.set(func() { src.list = nil })
	task, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	if row := storedTask(t, ctx, svc, task.ID); row.State != taskStateRunning || !strings.Contains(row.Error, "listed no entries") {
		t.Fatalf("sync = %s (error %q), want it waiting to try again over the empty answer", row.State, row.Error)
	}
	src.set(func() { src.list = []string{"one", "two"} })
	drainTaskAt(t, ctx, svc, time.Now().Add(24*time.Hour))
	if row := storedTask(t, ctx, svc, task.ID); row.State != taskStateDone {
		t.Errorf("sync = %s (error %q), want it done once the source answers in full", row.State, row.Error)
	}
}

// droppingLister lists without "one" once drop is set.
type droppingLister struct {
	failingLister
	drop atomic.Bool
}

func (s *droppingLister) PlaylistSnapshot(ctx context.Context, id string, opts syncsource.SnapshotOptions) (*syncsource.PlaylistSnapshot, error) {
	snap, err := s.failingLister.PlaylistSnapshot(ctx, id, opts)
	if err == nil && s.drop.Load() {
		snap.Entries = snap.Entries[1:]
	}
	return snap, err
}

// A playlist sync whose waits run out says how much it staged before, as
// one a verdict cuts short does, counting what it staged that the source
// no longer lists.
func TestASyncWhoseWaitsRunOutSaysWhatStaged(t *testing.T) {
	t.Parallel()
	stall := catalogerr.Wrap(catalogerr.CodeIO, "fetch", &url.Error{Op: "Get", URL: "https://rr1.example/videoplayback", Err: tapStall{}})
	for name, drop := range map[string]bool{"listed": false, "dropped by the source": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := &droppingLister{failingLister: failingLister{fail: "two,three", err: stall}}
			ctx, svc, uc := acquireFixture(t, src)
			pid := boundPlaylist(t, ctx, svc, uc)
			task, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
			if err != nil {
				t.Fatal(err)
			}
			at := time.Now()
			for range toolSourceWaits + 1 {
				drainTaskAt(t, ctx, svc, at)
				src.drop.Store(drop)
				if storedTask(t, ctx, svc, task.ID).State != taskStateRunning {
					break
				}
				at = at.Add(24 * time.Hour)
			}
			row := storedTask(t, ctx, svc, task.ID)
			var params map[string]string
			_ = json.Unmarshal([]byte(row.ErrorParams), &params)
			if row.State != taskStateFailed || row.ErrorCode != "source-refused" || params["reason"] != reasonTimedOut ||
				!strings.HasPrefix(row.Error, "1 of 3 items staged before: ") {
				t.Errorf("sync = %s, code %q %v, error %q, want it failed as source-refused for timed-out saying one of three staged",
					row.State, row.ErrorCode, params, row.Error)
			}
		})
	}
}
