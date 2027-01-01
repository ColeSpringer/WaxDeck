package service

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/scan"
)

// A library's reach record takes the words of every scan and of the
// watcher's looks, newest first. A look that finds the folder there never
// lifts what a scan found a stat cannot see (a folder standing empty, or
// unreadable): only a later scan that reached it does. A look that finds
// it out of reach always lands, and one that agrees with the record adds
// nothing to it.
func TestAReachableWordDoesNotLiftAScansEmpty(t *testing.T) {
	t.Parallel()
	const pid = model.PID("lib")
	scanWord := func(r *rootReach, at int64, unreachable bool, reason model.RootReason, held int) reachNews {
		return r.note([]scan.Result{{LibraryPID: pid, LibraryName: "lib", RootUnreachable: unreachable, RootReason: reason, MissingHeld: held}}, at, at, true)
	}
	expect := func(t *testing.T, r *rootReach, step string, want reachAt) {
		t.Helper()
		r.mu.Lock()
		got := r.byLib[pid]
		r.mu.Unlock()
		if got != want {
			t.Fatalf("%s: record = %+v, want %+v", step, got, want)
		}
	}
	moved := func(t *testing.T, step string, news reachNews, want bool) {
		t.Helper()
		if news.moved != want {
			t.Fatalf("%s: moved = %v, want %v", step, news.moved, want)
		}
	}

	t.Run("a scan's empty outlasts the looks until one finds it gone", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		news := scanWord(&r, 10, true, model.RootEmpty, 2)
		moved(t, "the scan's empty", news, true)
		if len(news.gone) != 1 {
			t.Fatalf("the scan's empty told %d libraries gone, want one", len(news.gone))
		}
		empty := reachAt{unreachable: true, reason: model.RootEmpty, missingHeld: 2, held: true, atNS: 10, heldAtNS: 10}
		expect(t, &r, "the scan's empty", empty)
		if !r.held(pid) {
			t.Fatal("a scan's empty does not hold the library")
		}
		moved(t, "a look that finds the folder", r.noteWord(pid, true, "", 20), false)
		expect(t, &r, "a look that finds the folder", empty)
		moved(t, "a look out of reach that names nothing", r.noteWord(pid, false, "", 30), false)
		expect(t, &r, "a look out of reach that names nothing", empty)
		moved(t, "a look that finds it gone", r.noteWord(pid, false, model.RootGone, 40), true)
		expect(t, &r, "a look that finds it gone", reachAt{unreachable: true, reason: model.RootGone, missingHeld: 2, atNS: 40, heldAtNS: 10})
		if r.held(pid) {
			t.Fatal("a library a look found gone is still held")
		}
		news = r.noteWord(pid, true, "", 50)
		moved(t, "a look that finds it back", news, true)
		if len(news.back) != 1 {
			t.Fatalf("the look that found it back told %d libraries back, want one", len(news.back))
		}
		expect(t, &r, "a look that finds it back", reachAt{missingHeld: 2, atNS: 50, heldAtNS: 10})
	})

	t.Run("a scan that reached lifts a scan's empty", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		scanWord(&r, 10, true, model.RootEmpty, 2)
		news := scanWord(&r, 20, false, "", 0)
		moved(t, "the scan that reached", news, true)
		if len(news.back) != 1 {
			t.Fatalf("the scan that reached told %d libraries back, want one", len(news.back))
		}
		expect(t, &r, "the scan that reached", reachAt{atNS: 20, heldAtNS: 20})
	})

	t.Run("a scan's unreadable outlasts a look", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		scanWord(&r, 10, true, model.RootUnreadable, 0)
		moved(t, "a look that finds the folder", r.noteWord(pid, true, "", 20), false)
		expect(t, &r, "a look that finds the folder", reachAt{unreachable: true, reason: model.RootUnreadable, held: true, atNS: 10, heldAtNS: 10})
	})

	t.Run("a look lifts a scan's gone", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		scanWord(&r, 10, true, model.RootGone, 0)
		if r.held(pid) {
			t.Fatal("a scan's gone holds the library")
		}
		moved(t, "a look that finds it back", r.noteWord(pid, true, "", 20), true)
		expect(t, &r, "a look that finds it back", reachAt{atNS: 20, heldAtNS: 10})
	})

	t.Run("an older scan read late lands under no newer word", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		r.noteWord(pid, false, model.RootGone, 30)
		moved(t, "a scan older than the look", scanWord(&r, 20, false, "", 0), false)
		expect(t, &r, "a scan older than the look", reachAt{unreachable: true, reason: model.RootGone, atNS: 30, heldAtNS: 20})
	})

	t.Run("a look that agrees leaves room for a scan read late", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		scanWord(&r, 10, false, "", 0)
		moved(t, "a look that agrees", r.noteWord(pid, true, "", 30), false)
		moved(t, "a scan that ended before the look", scanWord(&r, 20, true, model.RootEmpty, 4), true)
		expect(t, &r, "a scan that ended before the look", reachAt{unreachable: true, reason: model.RootEmpty, missingHeld: 4, held: true, atNS: 20, heldAtNS: 20})
	})

	// A scan of several libraries walked this one somewhere between its
	// start (10) and its end (30), so a look made while it ran (20) is
	// the newer word, but no look sees a folder standing empty.
	jobWord := func(r *rootReach, unreachable bool, reason model.RootReason) reachNews {
		return r.note([]scan.Result{{LibraryPID: pid, LibraryName: "lib", RootUnreachable: unreachable, RootReason: reason}}, 10, 30, true)
	}

	t.Run("a look made while a scan ran outlasts its reachable", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		r.noteWord(pid, false, model.RootGone, 20)
		moved(t, "the scan's reachable", jobWord(&r, false, ""), false)
		expect(t, &r, "the scan's reachable", reachAt{unreachable: true, reason: model.RootGone, atNS: 20, heldAtNS: 30})
	})

	t.Run("a look made while a scan ran outlasts its gone", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		r.noteWord(pid, true, "", 20)
		moved(t, "the scan's gone", jobWord(&r, true, model.RootGone), false)
		expect(t, &r, "the scan's gone", reachAt{atNS: 20, heldAtNS: 30})
	})

	t.Run("a scan's empty lands over a look made while it ran", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		r.noteWord(pid, true, "", 20)
		moved(t, "the scan's empty", jobWord(&r, true, model.RootEmpty), true)
		expect(t, &r, "the scan's empty", reachAt{unreachable: true, reason: model.RootEmpty, held: true, atNS: 30, heldAtNS: 30})
	})

	t.Run("a held count that moves is news", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		scanWord(&r, 10, false, "", 0)
		moved(t, "a scan that held files", scanWord(&r, 20, false, "", 3), true)
		moved(t, "a scan that held as many", scanWord(&r, 30, false, "", 3), false)
		moved(t, "a scan whose reason moved", scanWord(&r, 40, true, model.RootGone, 0), true)
		moved(t, "a scan with another reason", scanWord(&r, 50, true, model.RootEmpty, 3), true)
	})

	t.Run("a folder's scan leaves the held count", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		scanWord(&r, 10, false, "", 3)
		folder := func(at int64, held int) reachNews {
			return r.note([]scan.Result{{LibraryPID: pid, LibraryName: "lib", MissingHeld: held}}, at, at, false)
		}
		moved(t, "a folder's scan that reached", folder(20, 0), false)
		expect(t, &r, "a folder's scan that reached", reachAt{missingHeld: 3, atNS: 20, heldAtNS: 10})
		moved(t, "the next whole scan", scanWord(&r, 30, false, "", 2), true)
		expect(t, &r, "the next whole scan", reachAt{missingHeld: 2, atNS: 30, heldAtNS: 30})
	})

	// A start's scan stamps its runs at its start (10), so the watcher's
	// first look (20) is the newer reach word, but only a whole scan
	// counts the held files, and its count dates from its end (30).
	t.Run("a whole scan's held count lands under a newer look", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		r.noteWord(pid, true, "", 20)
		whole := func(start, end int64, held int) reachNews {
			return r.note([]scan.Result{{LibraryPID: pid, LibraryName: "lib", MissingHeld: held}}, start, end, true)
		}
		count := func(t *testing.T, step string, want int, wantAt int64) {
			t.Helper()
			r.mu.Lock()
			got := r.byLib[pid]
			r.mu.Unlock()
			if got.missingHeld != want || got.atNS != wantAt || got.unreachable {
				t.Fatalf("%s: record = %+v, want %d held, reachable as of %d", step, got, want, wantAt)
			}
		}
		moved(t, "the scan's count", whole(10, 30, 40), true)
		count(t, "the scan's count", 40, 20)
		moved(t, "a later look", r.noteWord(pid, true, "", 40), false)
		count(t, "a later look", 40, 20)
		moved(t, "an older scan read late", whole(5, 8, 7), false)
		count(t, "an older scan read late", 40, 20)
	})

	t.Run("a look is the first word of a library", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		news := r.noteWord(pid, true, "", 10)
		if len(news.first) != 1 {
			t.Fatalf("a first look told %d libraries first seen, want one", len(news.first))
		}
		if r.held("other") {
			t.Fatal("a library with no word is held")
		}
	})
}

// A rescan canceled midway counted nothing of what it did not find, so the
// library keeps the count of its last whole scan, and with it the action
// that marks those files missing. The next scan to end moves it. A canceled
// scan's earlier libraries were scanned whole, and one it found empty was.
func TestACanceledRescanLeavesTheHeldCount(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ctx, svc, _, _ := openServiceAt(t, dataDir, nil)
	root := filepath.Join(dataDir, "configured")
	for i := range 4 {
		dropTrack(t, filepath.Join(root, fmt.Sprintf("Album %d", i)), fmt.Sprintf("Kept %d", i))
	}
	pid := tablePID(t, svc, root)
	read := make(chan model.PID, 16)
	hook := func(j *model.Job, done bool) {
		if j.Kind == "scan" && !done {
			read <- j.PID
		}
	}
	svc.Jobs.jobFinishedHook.Store(&hook)
	t.Cleanup(func() { svc.Jobs.jobFinishedHook.Store(nil) })
	start := func() model.PID {
		t.Helper()
		job, err := svc.Rescan(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		_, bare, _ := parseAPIPID(job.PID)
		return bare
	}
	ended := func(job model.PID) *model.Job {
		t.Helper()
		for {
			select {
			case got := <-read:
				if got != job {
					continue
				}
				j, err := svc.lib.Job(ctx, job)
				if err != nil {
					t.Fatal(err)
				}
				return j
			case <-time.After(watchWait):
				t.Fatal("the scan's end was not read")
			}
		}
	}
	ended(start())
	for i := range 3 {
		if err := os.RemoveAll(filepath.Join(root, fmt.Sprintf("Album %d", i+1))); err != nil {
			t.Fatal(err)
		}
	}
	ended(start())
	if got := reachOf(svc, pid).missingHeld; got != 3 {
		t.Fatalf("the library keeps %d files listed, want 3", got)
	}

	writeBulk(t, filepath.Join(root, "Bulk"))
	rescan := start()
	waitForTitle(t, ctx, svc, "Bulk 0000")
	if err := svc.lib.CancelJob(ctx, rescan); err != nil {
		t.Fatal(err)
	}
	if j := ended(rescan); j.State != model.JobCanceled || !strings.Contains(j.Result, pid) {
		t.Fatalf("the rescan = %s %s, want it canceled with what it did in the library", j.State, j.Result)
	}
	if got := reachOf(svc, pid).missingHeld; got != 3 {
		t.Errorf("after a canceled rescan the library keeps %d files listed, want still 3", got)
	}
	ended(start())
	if got := reachOf(svc, pid).missingHeld; got != 0 {
		t.Errorf("after a finished rescan the library keeps %d files listed, want none", got)
	}

	// Canceled at the next library's folder, which leaves no run: this one's is
	// whole.
	began := time.Now().UnixNano()
	ended(start())
	result, err := json.Marshal(struct{ Runs []scan.Result }{[]scan.Result{{LibraryPID: model.PID(pid), AudioFiles: 1, MissingHeld: 7}}})
	if err != nil {
		t.Fatal(err)
	}
	svc.Roots.noteScanReach(ctx, &model.Job{Kind: "scan", State: model.JobCanceled, Result: string(result), StartedAt: began, FinishedAt: time.Now().UnixNano()})
	if got := reachOf(svc, pid).missingHeld; got != 7 {
		t.Errorf("a library scanned whole before the cancel keeps %d files listed, want the 7 its run counted", got)
	}

	canceled := func(runs ...scan.Result) {
		t.Helper()
		result, err := json.Marshal(struct{ Runs []scan.Result }{runs})
		if err != nil {
			t.Fatal(err)
		}
		at := time.Now().UnixNano()
		svc.Roots.noteScanReach(ctx, &model.Job{Kind: "scan", State: model.JobCanceled, Result: string(result), StartedAt: at, FinishedAt: at})
	}
	canceled(scan.Result{LibraryPID: model.PID(pid), MissingHeld: 2}, scan.Result{LibraryPID: "next"})
	if got := reachOf(svc, pid).missingHeld; got != 2 {
		t.Errorf("a library scanned before the cancel keeps %d files listed, want the 2 its run counted", got)
	}
	canceled(scan.Result{LibraryPID: model.PID(pid), RootUnreachable: true, RootReason: model.RootEmpty, MissingHeld: 5})
	if got := reachOf(svc, pid); got.reason != model.RootEmpty || got.missingHeld != 5 {
		t.Errorf("a library found empty before the cancel = %+v, want it empty with 5 files listed", got)
	}
	canceled(scan.Result{LibraryPID: model.PID(pid)})
	if got := reachOf(svc, pid); got.reason != model.RootEmpty {
		t.Errorf("after a cancel before any file was read = %+v, want it empty still", got)
	}
	canceled(scan.Result{LibraryPID: model.PID(pid), FilesSeen: 500, AudioFiles: 500})
	if got := reachOf(svc, pid); got.unreachable || got.missingHeld != 5 {
		t.Errorf("after a canceled scan read its files = %+v, want it reached, with 5 files listed still", got)
	}
}
