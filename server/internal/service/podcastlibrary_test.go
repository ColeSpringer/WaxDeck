package service

import (
	"slices"
	"testing"

	"github.com/colespringer/waxbin/model"
)

// The podcast library is there from the start, before any episode is
// fetched, so an account can be granted podcasts at once.
func TestThePodcastLibraryIsThereBeforeAnyFetch(t *testing.T) {
	t.Parallel()
	f := openStubFeeds(t)
	if pid, read := f.svc.Grants.podcastLibrary(f.ctx); pid == "" || !read {
		t.Errorf("the podcast library before any fetch = %q (read %v), want it", pid, read)
	}
}

// A start that cannot continue its feed position reads the catalog's
// history back, the configured root's row among it. The library table is
// read from the catalog that row was already in, so a row from before the
// start drops no table: dropped under a request, it would answer that the
// server has no podcast library.
func TestARowFromBeforeTheStartKeepsTheLibraryTable(t *testing.T) {
	t.Parallel()
	f := openStubFeeds(t)
	feedCaughtUp(t, f.ctx, f.svc)
	rows, err := f.svc.lib.Changes(f.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows, func(ch model.Change) bool { return ch.EntityType == "library" })
	if i < 0 {
		t.Fatal("the catalog holds no row for the configured root")
	}
	f.svc.feed.mu.Lock()
	history := rows[i].TS <= f.svc.feed.bootTS
	f.svc.feed.mu.Unlock()
	if !history {
		t.Fatal("the root's row is not from before the start; the start continued its position")
	}
	if dirs, err := f.svc.Grants.attribution(f.ctx, false); err != nil || len(dirs) == 0 {
		t.Fatalf("the library table = %v, %v; want the configured root", dirs, err)
	}

	f.svc.advanceFeed(f.ctx, rows[i])
	f.svc.Grants.libDirs.mu.Lock()
	dropped := f.svc.Grants.libDirs.dirs == nil
	f.svc.Grants.libDirs.mu.Unlock()
	if dropped {
		t.Error("a row from before the start dropped the library table")
	}
}
