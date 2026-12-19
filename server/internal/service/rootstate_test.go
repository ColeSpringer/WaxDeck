package service

import (
	"testing"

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
	scanWord := func(r *rootReach, at int64, unreachable bool, reason scan.RootReason, held int) reachNews {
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
		news := scanWord(&r, 10, true, scan.RootEmpty, 2)
		moved(t, "the scan's empty", news, true)
		if len(news.gone) != 1 {
			t.Fatalf("the scan's empty told %d libraries gone, want one", len(news.gone))
		}
		empty := reachAt{unreachable: true, reason: scan.RootEmpty, missingHeld: 2, held: true, atNS: 10, heldAtNS: 10}
		expect(t, &r, "the scan's empty", empty)
		if !r.held(pid) {
			t.Fatal("a scan's empty does not hold the library")
		}
		moved(t, "a look that finds the folder", r.noteWord(pid, true, "", 20), false)
		expect(t, &r, "a look that finds the folder", empty)
		moved(t, "a look out of reach that names nothing", r.noteWord(pid, false, "", 30), false)
		expect(t, &r, "a look out of reach that names nothing", empty)
		moved(t, "a look that finds it gone", r.noteWord(pid, false, scan.RootGone, 40), true)
		expect(t, &r, "a look that finds it gone", reachAt{unreachable: true, reason: scan.RootGone, missingHeld: 2, atNS: 40, heldAtNS: 10})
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
		scanWord(&r, 10, true, scan.RootEmpty, 2)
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
		scanWord(&r, 10, true, scan.RootUnreadable, 0)
		moved(t, "a look that finds the folder", r.noteWord(pid, true, "", 20), false)
		expect(t, &r, "a look that finds the folder", reachAt{unreachable: true, reason: scan.RootUnreadable, held: true, atNS: 10, heldAtNS: 10})
	})

	t.Run("a look lifts a scan's gone", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		scanWord(&r, 10, true, scan.RootGone, 0)
		if r.held(pid) {
			t.Fatal("a scan's gone holds the library")
		}
		moved(t, "a look that finds it back", r.noteWord(pid, true, "", 20), true)
		expect(t, &r, "a look that finds it back", reachAt{atNS: 20, heldAtNS: 10})
	})

	t.Run("an older scan read late lands under no newer word", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		r.noteWord(pid, false, scan.RootGone, 30)
		moved(t, "a scan older than the look", scanWord(&r, 20, false, "", 0), false)
		expect(t, &r, "a scan older than the look", reachAt{unreachable: true, reason: scan.RootGone, atNS: 30, heldAtNS: 20})
	})

	t.Run("a look that agrees leaves room for a scan read late", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		scanWord(&r, 10, false, "", 0)
		moved(t, "a look that agrees", r.noteWord(pid, true, "", 30), false)
		moved(t, "a scan that ended before the look", scanWord(&r, 20, true, scan.RootEmpty, 4), true)
		expect(t, &r, "a scan that ended before the look", reachAt{unreachable: true, reason: scan.RootEmpty, missingHeld: 4, held: true, atNS: 20, heldAtNS: 20})
	})

	// A scan of several libraries walked this one somewhere between its
	// start (10) and its end (30), so a look made while it ran (20) is
	// the newer word, but no look sees a folder standing empty.
	jobWord := func(r *rootReach, unreachable bool, reason scan.RootReason) reachNews {
		return r.note([]scan.Result{{LibraryPID: pid, LibraryName: "lib", RootUnreachable: unreachable, RootReason: reason}}, 10, 30, true)
	}

	t.Run("a look made while a scan ran outlasts its reachable", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		r.noteWord(pid, false, scan.RootGone, 20)
		moved(t, "the scan's reachable", jobWord(&r, false, ""), false)
		expect(t, &r, "the scan's reachable", reachAt{unreachable: true, reason: scan.RootGone, atNS: 20, heldAtNS: 30})
	})

	t.Run("a look made while a scan ran outlasts its gone", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		r.noteWord(pid, true, "", 20)
		moved(t, "the scan's gone", jobWord(&r, true, scan.RootGone), false)
		expect(t, &r, "the scan's gone", reachAt{atNS: 20, heldAtNS: 30})
	})

	t.Run("a scan's empty lands over a look made while it ran", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		r.noteWord(pid, true, "", 20)
		moved(t, "the scan's empty", jobWord(&r, true, scan.RootEmpty), true)
		expect(t, &r, "the scan's empty", reachAt{unreachable: true, reason: scan.RootEmpty, held: true, atNS: 30, heldAtNS: 30})
	})

	t.Run("a held count that moves is news", func(t *testing.T) {
		t.Parallel()
		var r rootReach
		scanWord(&r, 10, false, "", 0)
		moved(t, "a scan that held files", scanWord(&r, 20, false, "", 3), true)
		moved(t, "a scan that held as many", scanWord(&r, 30, false, "", 3), false)
		moved(t, "a scan whose reason moved", scanWord(&r, 40, true, scan.RootGone, 0), true)
		moved(t, "a scan with another reason", scanWord(&r, 50, true, scan.RootEmpty, 3), true)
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
