package subsonic

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// settle waits for the catalog positions to hold still and for the change
// feed to reach them, so a test about what is kept under one reads one
// position throughout. Still alone is not enough: the content position
// answers the feed's while the feed trails the log, and a slow feed looks
// still until it moves.
func settle(t *testing.T, h *Handler) {
	t.Helper()
	ctx := context.Background()
	at := func() (pos [2]int64, fed bool) {
		plays, ok := h.svc.Reads.CatalogPlaysSeq(ctx)
		return [2]int64{plays, h.svc.Reads.CatalogContentSeq(ctx)}, ok && h.svc.CatalogTailSeq() >= plays
	}
	last, _ := at()
	stable := 0
	for deadline := time.Now().Add(10 * time.Second); stable < 5; {
		if time.Now().After(deadline) {
			t.Fatal("the catalog positions never held still with the feed caught up")
		}
		time.Sleep(20 * time.Millisecond)
		if now, fed := at(); fed && now == last {
			stable++
		} else {
			last, stable = now, 0
		}
	}
}

// fellBack is a watch whose reads fell back while fell holds.
func fellBack(fell *atomic.Bool) func(context.Context) (context.Context, func() bool) {
	return func(ctx context.Context) (context.Context, func() bool) {
		return ctx, fell.Load
	}
}

// heldIndexes counts the indexes the handler keeps.
func heldIndexes(h *Handler) int {
	h.idxMu.Lock()
	defer h.idxMu.Unlock()
	n := len(h.idxScoped)
	if h.idxShared != nil {
		n++
	}
	return n
}

// An index whose build saw a read fall back is served to the request that
// built it and never kept; the next build, over reads that held, is.
func TestAnIndexOverAFallbackIsNotKept(t *testing.T) {
	h, uc := serviceHandler(t)
	settle(t, h)
	var fell atomic.Bool
	h.watch = fellBack(&fell)
	ctx := context.Background()
	fell.Store(true)
	if _, err := h.index(ctx, uc); err != nil {
		t.Fatal(err)
	}
	if n := heldIndexes(h); n != 0 {
		t.Fatalf("an index built over a fallback was kept (%d held)", n)
	}
	fell.Store(false)
	if _, err := h.index(ctx, uc); err != nil {
		t.Fatal(err)
	}
	if n := heldIndexes(h); n != 1 {
		t.Fatalf("an index built over reads that held was not kept (%d held)", n)
	}
}

// A playlist's totals counted over a fallback answer the request that
// counted them and are not kept for the next one.
func TestPlaylistTotalsOverAFallbackAreNotKept(t *testing.T) {
	h, uc := serviceHandler(t)
	var fell atomic.Bool
	h.watch = fellBack(&fell)
	ctx := context.Background()
	pl, err := h.svc.Playlists.CreatePlaylist(ctx, uc, service.PlaylistCreate{Name: "Counted", Kind: "static"})
	if err != nil {
		t.Fatal(err)
	}
	held := func() int {
		h.totalsMu.Lock()
		defer h.totalsMu.Unlock()
		return len(h.totals)
	}
	fell.Store(true)
	if _, _, _, err := h.playlistTotals(ctx, uc, uc.ScopeKey(), pl); err != nil {
		t.Fatal(err)
	}
	if n := held(); n != 0 {
		t.Fatalf("totals counted over a fallback were kept (%d held)", n)
	}
	fell.Store(false)
	if _, _, _, err := h.playlistTotals(ctx, uc, uc.ScopeKey(), pl); err != nil {
		t.Fatal(err)
	}
	if n := held(); n != 1 {
		t.Fatalf("totals counted over reads that held were not kept (%d held)", n)
	}
}
