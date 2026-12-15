package service

import (
	"context"
	"time"

	"github.com/colespringer/waxbin/model"
)

// catalogChangeReadTimeout bounds what a catalog invalidation may wait on
// the catalog: the account's epoch read, on a socket's writer, and a
// subscribe's walk of the log after its cursor, on that socket's own
// goroutine. Two of the hub's coalesce windows. A wait that runs out
// sends a frame with no cursor, or an answer that something changed.
const catalogChangeReadTimeout = 500 * time.Millisecond

// wakesCatalog reports whether a change row of the type wakes the hub:
// items feed summary mirrors, podcast rows show lists, and entity rows,
// though in no mirror, are drawn (a portrait, a cover, a name) and some
// of their writes log no item row.
func wakesCatalog(entityType string) bool {
	switch entityType {
	case "item", "podcast", "artist", "album", "release_group", "genre", "series":
		return true
	}
	return false
}

// wakeCatalog hints the hub that the catalog moved. Lossy: a hint already
// waiting covers this one.
func (l *Library) wakeCatalog() {
	select {
	case l.catalogWake <- struct{}{}:
	default:
	}
}

// CatalogPosition is where the catalog stream stands: the feed follows
// committed rows only, so a read after a frame covering it shows every
// change up to it. order sorts positions across generations, as
// CatalogTailSeq does; pos is a cursor at it under no account's epoch
// yet.
func (l *Library) CatalogPosition() (order int64, pos string) {
	l.feed.mu.Lock()
	defer l.feed.mu.Unlock()
	return l.feed.mints<<40 | l.feed.tail, encodeCatalogCursor(l.feed.gen, 0, l.feed.tail, l.feed.tailTS)
}

// CatalogFrameFor is the cursor at pos under the account's grant epoch,
// read as a catalog invalidation is sent; "" when pos is none, or when
// the epoch could not be read or a shutdown cut the read short. Read
// then, a change to the account's grants in between retires the cursor.
func (l *Library) CatalogFrameFor(userID, pos string) (since string) {
	at, ok := decodeCatalogCursor(pos)
	if !ok {
		return ""
	}
	ctx, cancel := context.WithTimeout(l.procCtx, catalogChangeReadTimeout)
	defer cancel()
	epoch, err := l.Grants.grantEpoch(ctx, userID)
	if err != nil {
		return ""
	}
	return encodeCatalogCursor(at.gen, epoch, at.seq, at.ts)
}

// CatalogChangesSince answers a subscribe that presented a catalog
// cursor: unchanged says no row after it wakes the catalog, only rows
// that leave it as it was, a user's own state among them, followed; with
// the position the answer covers up to. Any other answer, for a cursor
// the stream cannot serve (one a pull answers sync-reset or refuses) and
// for a read that failed or ran out of its bound too, covers up to where
// the stream stood when it was asked.
func (l *Library) CatalogChangesSince(userID, cursor string) (unchanged bool, order int64, pos string) {
	return l.catalogChangesSince(userID, cursor, l.lib.Changes)
}

// catalogChangesSince is CatalogChangesSince over the read it is handed.
// It stops at the first row that wakes the catalog, and holds no lock
// the feed takes while it reads.
func (l *Library) catalogChangesSince(
	userID, cursor string,
	changes func(context.Context, int64) ([]model.Change, error),
) (unchanged bool, order int64, pos string) {
	order, pos = l.CatalogPosition()
	ctx, cancel := context.WithTimeout(l.procCtx, catalogChangeReadTimeout)
	defer cancel()
	c, ok := decodeCatalogCursor(cursor)
	if !ok || !c.stamped {
		return false, order, pos
	}
	epoch, err := l.Grants.grantEpoch(ctx, userID)
	if err != nil {
		return false, order, pos
	}
	l.feed.mu.Lock()
	gen, floor, mints := l.feed.gen, l.feed.floor, l.feed.mints
	l.feed.mu.Unlock()
	if c.gen != gen || c.epoch != epoch || c.seq < floor {
		return false, order, pos
	}
	// The rows after the cursor's, checked as the delta checks them: the
	// row it stands on must still be the row it stood on.
	seq, ts := c.seq, c.ts
	standing := c.ts != 0 && c.seq > floor
	if standing {
		seq--
	}
	for {
		if ctx.Err() != nil {
			return false, order, pos
		}
		rows, err := changes(ctx, seq)
		if err != nil {
			return false, order, pos
		}
		if standing {
			standing = false
			if len(rows) == 0 || rows[0].Seq != c.seq || rows[0].TS != c.ts {
				return false, order, pos
			}
			// A read may end at that row with more behind it.
			if seq, rows = c.seq, rows[1:]; len(rows) == 0 {
				continue
			}
		}
		if len(rows) == 0 {
			break
		}
		for _, ch := range rows {
			if ch.EntityType == model.ChangeCatalog || wakesCatalog(ch.EntityType) {
				return false, order, pos
			}
			seq, ts = ch.Seq, ch.TS
		}
	}
	return true, mints<<40 | seq, encodeCatalogCursor(gen, 0, seq, ts)
}
