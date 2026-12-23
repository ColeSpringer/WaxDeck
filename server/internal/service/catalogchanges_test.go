package service

import (
	"testing"

	"github.com/colespringer/waxbin/model"
)

// quietChanges waits out the fixture's own rows and takes their wake, so
// what a test sees next is what it wrote.
func quietChanges(t *testing.T, svc *Library) {
	t.Helper()
	settleCatalogFeed(t, svc)
	select {
	case <-svc.catalogWake:
	default:
	}
}

// An album's cover set by hand logs no item row, and the tracks that draw
// it carry the new version only once a client reads them again: the
// write wakes clients.
func TestAnAlbumsNewCoverWakesClients(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	album, _ := fixtureEntityPIDs(t, ctx, svc, uc)
	quietChanges(t, svc)

	if _, err := svc.Editor.SetEntityArtwork(ctx, uc, "album", album, "front", coverPNG(t, 40), false); err != nil {
		t.Fatal(err)
	}
	if !catalogWoken(t, ctx, svc) {
		t.Fatal("an album's new cover woke no client")
	}
}

// A show's cover set or cleared through the API wakes clients, which read
// the show and its episodes again for the cover's new version.
func TestAShowsCoverWakesClients(t *testing.T) {
	t.Parallel()
	f := openStubFeeds(t, &stubFeed{kind: model.SourceRSS, n: 3, prefix: "Episode"})
	show := f.subscribe(t, "https://feeds.example/small", "rss").Show.PID

	quietChanges(t, f.svc)
	if _, err := f.svc.Editor.SetEntityArtwork(f.ctx, f.uc, "podcast", show, "front", coverPNG(t, 40), false); err != nil {
		t.Fatal(err)
	}
	if !catalogWoken(t, f.ctx, f.svc) {
		t.Fatal("a show's cover set woke no client")
	}

	quietChanges(t, f.svc)
	if err := f.svc.Editor.ClearEntityArtwork(f.ctx, f.uc, "podcast", show, "front", false); err != nil {
		t.Fatal(err)
	}
	if !catalogWoken(t, f.ctx, f.svc) {
		t.Fatal("a show's cover cleared woke no client")
	}
}

// A replaced catalog wakes the hub, and only once the resync is queued, so
// no connection takes a catalog invalidation ahead of it: a mirror would
// re-mirror for each.
func TestAReplacedCatalogWakesAfterItsResync(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newCatalogFixture(t)
	quietChanges(t, svc)
	resynced, wokeFirst := false, false
	svc.SetCatalogResyncer(func() {
		resynced, wokeFirst = true, len(svc.catalogWake) > 0
	})

	svc.feed.mu.Lock()
	seq, ts := svc.feed.tail, svc.feed.tailTS
	svc.feed.mu.Unlock()
	if !svc.catalogReplaced(ctx, seq, ts+1) {
		t.Fatal("the fixture's catalog was not taken as replaced")
	}
	if !resynced || wokeFirst {
		t.Fatalf("resync sent %v, the hub woken before it %v: want the resync queued before the wake", resynced, wokeFirst)
	}
	select {
	case <-svc.CatalogWakeups():
	default:
		t.Fatal("a replaced catalog left the hub asleep")
	}
}
