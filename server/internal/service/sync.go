package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxbin/waxerr"
	"github.com/oklog/ulid/v2"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// The sync surface: snapshot and changed-since mirroring of the catalog
// (WaxBin's change feed, item-granular) and of per-user server state
// (the event_log stream). Cursors handed to clients are opaque and bind
// a stream generation, so a rebuilt catalog or restored database
// invalidates stale cursors instead of silently serving diverged
// history; catalog cursors additionally bind the user's grant epoch, so
// a visibility change forces a clean re-mirror.

// CatalogSyncEntry is one mirror instruction. Item is set for item
// upserts (Episode rides along for podcast episodes); Show is set for
// show upserts, which travel as their own operation because shows are
// catalog entities but not items.
type CatalogSyncEntry struct {
	Op  string
	PID string
	// Reason qualifies a delete, and is empty on every other op. It is
	// what tells a client whether the bytes it already downloaded are
	// dead weight or worth keeping; see the two constants.
	Reason  string
	Item    *ItemSummary
	Episode *EpisodeSummary
	Show    *PodcastShow
}

// Mirror instructions a catalog entry can carry.
const (
	syncOpUpsert     = "upsert"
	syncOpUpsertShow = "upsert-show"
	syncOpDelete     = "delete"
)

// Why a delete arrived.
//
// The pair exists because archiving has a tombstone of its own: an item
// deleted to the trash and one deleted outright both reach a mirror as a
// delete, and only one can be undone. Reclaiming a download on the wrong
// one costs somebody the whole transfer again after a restore, which is
// why the download stays in place.
const (
	// syncReasonRemoved: gone for good. A permanent or prune delete
	// unlinked the file, or the trash entry that held it was purged, and
	// no entry is left to restore it.
	syncReasonRemoved = "removed"
	// syncReasonHidden: out of this caller's sight, and recoverable. A
	// trashed file with its journal row, a song an undo sent back to review,
	// a library removed (adding its folder back brings the item back), a show
	// unsubscribed, a file re-homed out of their grant.
	syncReasonHidden = "hidden"
)

// trashPlaces is where an archived item's restorable trash rows say its
// files were trashed from: the libraries they name, and whether a row
// names none the server can place.
type trashPlaces struct {
	libs     []string
	unplaced bool
}

// restorableItems answers which of this page's archived items the trash
// journal can still put back, which is what makes an archive undoable,
// each with where its files were trashed from.
//
// Keyed to the page rather than the journal. It used to read the whole
// journal with no limit and build a map of it, expensive in exactly the
// case that matters: every trashed item is a
// delete entry, so a bulk delete-to-trash produces tombstone-bearing
// pages on every mirrored device at once, and a hundred-thousand-row
// journal meant a full scan and a hundred-thousand-entry map per page,
// per device, per poll. RestorableTrash is batched and index-served, and
// absence from its map is the answer for "nothing restorable" - a
// bounded listing was never a safe substitute, because an item it missed
// would read as permanently removed and a client would reclaim bytes it
// could have restored.
//
// Still a thunk that reads at most once, and only when something asks:
// the overwhelmingly common delta page carries no tombstone at all. A
// nil return means there is nothing to ask about; a read failure answers
// a nil map, which reads as recoverable rather than as unrecoverable
// (see tombstoneReason).
func (l *Library) restorableItems(ctx context.Context, items []*model.ItemView) func() map[string]trashPlaces {
	if len(items) == 0 {
		return nil
	}
	pids := make([]model.PID, len(items))
	for i, it := range items {
		pids[i] = it.PID
	}
	return sync.OnceValue(func() map[string]trashPlaces {
		entries, err := l.lib.RestorableTrash(ctx, pids)
		if err != nil {
			l.log.Warn("reading the trash journal for sync tombstones", "err", err)
			return nil
		}
		out := make(map[string]trashPlaces, len(entries))
		for pid, rows := range entries {
			if len(rows) == 0 {
				continue
			}
			// Every row, not the newest alone: an item with copies in
			// several libraries leaves one per file, and the last to go
			// need not be from the library a caller held it in.
			var places trashPlaces
			for _, row := range rows {
				lib := string(row.LibraryPID)
				if lib == "" {
					if found, err := l.Grants.libraryForPath(ctx, row.OrigDisplay); err == nil {
						lib = found
					}
				}
				if lib == "" {
					places.unplaced = true
					continue
				}
				places.libs = append(places.libs, lib)
			}
			out[string(pid)] = places
		}
		waiting, err := l.waitAgainFor(ctx, items)
		if err != nil {
			l.log.Warn("reading which songs wait for review again for sync tombstones", "err", err)
			return nil
		}
		for pid := range waiting {
			if _, trashed := out[pid]; !trashed {
				out[pid] = trashPlaces{}
			}
		}
		return out
	})
}

// waitAgainFor reports which of items an undo took out of the library whose
// review entry waits for another decision, which brings them back.
func (l *core) waitAgainFor(ctx context.Context, items []*model.ItemView) (map[string]bool, error) {
	var back []string
	for _, it := range items {
		if it.ArchiveReason == model.ArchiveTakenBack {
			back = append(back, string(it.PID))
		}
	}
	if len(back) == 0 {
		return nil, nil
	}
	return l.db.UploadsNaming(ctx, back)
}

// tombstoneReason says what a client may reclaim for an archived item:
// removed when a delete nothing undoes archived it and the trash holds no
// entry to restore it (a book a prune archived can still hold a part
// trashed before), or an undo took it back whose entry was discarded since.
//
// A nil thunk means the caller has no journal to consult (the snapshot,
// which drops its tombstones anyway) and a nil map means the read
// failed; both answer hidden. Keeping bytes that could have gone is
// cheaper than deleting bytes that should have stayed.
func tombstoneReason(restorable func() map[string]trashPlaces, it *model.ItemView) string {
	if restorable == nil || !archivedForGood(it) {
		return syncReasonHidden
	}
	live := restorable()
	if _, held := live[string(it.PID)]; live == nil || held {
		return syncReasonHidden
	}
	return syncReasonRemoved
}

// archivedForGood reports whether an archived item was purged from the
// trash, pruned, deleted permanently or taken back to staging, rather than
// trashed or left by its library's removal. A trash entry may still bring it
// back, and a decision on the entry its file waits with.
func archivedForGood(it *model.ItemView) bool {
	if !archived(it) {
		return false
	}
	switch it.ArchiveReason {
	case model.ArchivePurge, model.ArchivePrune, model.ArchivePermanent, model.ArchiveTakenBack:
		return true
	}
	return false
}

// archivedInReach reports whether an archived item's tombstone may go to
// the caller: an episode while the podcast library is in its grants
// (viewVisible's rule), anything else when one of the trash rows it left
// names a library the caller is granted or one the server cannot place,
// or when the library journal says the caller may hold it.
func (l *Library) archivedInReach(ctx context.Context, uc *UserCtx, reach *deltaReach, restorable func() map[string]trashPlaces, it *model.ItemView, created bool) bool {
	switch {
	case uc.AllLibraries:
		return true
	case it.Kind == model.KindEpisode:
		return l.Grants.podcastsVisible(ctx, uc)
	}
	if restorable != nil {
		if places, ok := restorable()[string(it.PID)]; ok {
			if places.unplaced || slices.ContainsFunc(places.libs, func(lib string) bool { return uc.Libraries[lib] }) {
				return true
			}
		}
	}
	return reach.mayHold(it.PID, created)
}

// archivedTombstone is the entry an item in the trash mirrors as.
//
// The pid carries the item's real prefix, unlike the tombstone a true
// deletion mints: that one cannot know the kind because the row is
// already gone, and this one is holding the view. A client keying its
// downloads on the pid it stored gets a hit either way only if it
// matches on the ULID, so saying the honest thing here costs nothing and
// removes one reason to have to.
func (l *Library) archivedTombstone(it *model.ItemView, restorable func() map[string]trashPlaces) CatalogSyncEntry {
	return CatalogSyncEntry{
		Op:     syncOpDelete,
		PID:    itemAPIPID(it),
		Reason: tombstoneReason(restorable, it),
	}
}

// CatalogDelta is one page of catalog changes.
type CatalogDelta struct {
	Entries   []CatalogSyncEntry
	NextSince string
	More      bool
}

// CatalogSnapshotPage is one keyset page of the full-mirror snapshot.
type CatalogSnapshotPage struct {
	Entries    []CatalogSyncEntry
	NextCursor string
	NextSince  string
}

// ServerSyncEvent is one user-scoped state change, hydrated fresh.
type ServerSyncEvent struct {
	Kind         string
	PID          string
	PlayState    *PlayState
	Prefs        *Prefs
	Subscription *Subscription
	BookSettings *BookSettings
	// Bookmarks is the caller's whole list for the book; empty, not nil,
	// once none are left.
	Bookmarks []Bookmark
	Playlist  *Playlist
}

// ServerDelta is one page of the caller's server-state changes.
type ServerDelta struct {
	Events    []ServerSyncEvent
	NextSince string
	More      bool
}

// Server event kinds on the event_log stream. The curation kinds are
// markers: they hydrate nothing (their surfaces are live reads, not
// mirrored state) and carry only the pid to refetch by.
const (
	eventPlayState    = "play-state"
	eventPrefs        = "prefs"
	eventSubscription = "subscription"
	eventBookSettings = "book-settings"
	eventBookmarks    = "bookmarks"
	eventPlaylist     = "playlist"
	eventReview       = "review"
	// eventReviewCovers marks the candidates' covers of one review entry
	// settled, so a client refetches that entry alone.
	eventReviewCovers = "review-covers"
	eventUpload       = "upload"
	eventTask         = "task"
	// eventTaskProgress marks a task's progress moving: task lists
	// refetch, and it is not news the way a start or an end is.
	eventTaskProgress = "task-progress"
	// eventEntityState marks a star or rating change on a catalog
	// entity. A marker, not a hydrated kind: its pid is an artist or
	// album, which the item-shaped play-state payload cannot carry, and
	// the entity state endpoints are live reads anyway.
	eventEntityState = "entity-state"
	// Announcements: no client was going to refetch for these, so the
	// marker is the whole news. Each rides the same emit as the
	// notification event of the same name.
	eventFeedDisabled      = "feed-disabled"
	eventImportCompleted   = "import-completed"
	eventEpisodeDownloaded = "episode-downloaded"
	eventPlaylistSynced    = "playlist-synced"
	// eventAccount marks the caller's own roles or effective
	// permissions moving under them. Pid-less: what changed is the
	// session view itself, so the client re-reads /auth/session.
	eventAccount = "account"
	// eventNotification marks an inbox row landing. Its pid is the row,
	// and it rides every emit, whether or not the account has anywhere
	// for the news to be delivered.
	eventNotification = "notification"
	// eventJob marks a catalog job moving, for administrators: first
	// seen, another five percent and a new message (at most every
	// fifteen seconds) for the jobs that report progress, and the end.
	eventJob = "job"
	// eventHealth marks the library's health moving: a sweep queued,
	// finished or failed, a fix started or finished. Pid-less, and for
	// every account.
	eventHealth = "health"
	// eventLibraries marks the root table moving, wherever the change came
	// from. Pid-less, and for every account.
	eventLibraries = "libraries"
	// eventPeople marks the accounts, invites or requests to join moving.
	// Pid-less, and for administrators.
	eventPeople = "people"
	// eventServer marks what /health reports moving: the streaming engine
	// going away or coming back. Pid-less, and for every account.
	eventServer = "server"
	// eventListens marks the caller's listening record growing. Pid-less.
	eventListens = "listens"
)

// PeekCatalogMints reads the mint count from the waxdeck.db in dataDir
// without opening it, for a staged restore about to replace that file.
func PeekCatalogMints(dataDir string) int64 {
	raw, err := wdb.PeekSyncState(context.Background(), filepath.Join(dataDir, "waxdeck.db"), syncKeyCatalogMints)
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(raw, 10, 64)
	return n
}

// ResetSyncAfterRestore drops a restored database's stream positions, so
// every client cursor answers sync-reset, and keeps the larger of the two
// databases' mint counts: the catalog key only grows.
func ResetSyncAfterRestore(ctx context.Context, store *wdb.DB, liveMints int64) error {
	raw, err := store.SyncStateGet(ctx, syncKeyCatalogMints)
	if err != nil {
		return err
	}
	restored, _ := strconv.ParseInt(raw, 10, 64)
	if err := store.ClearSyncState(ctx); err != nil {
		return err
	}
	if m := max(liveMints, restored); m > 0 {
		return store.SyncStateSet(ctx, syncKeyCatalogMints, strconv.FormatInt(m, 10))
	}
	return nil
}

// ErrSyncReset marks a cursor the stream can no longer serve
// contiguously; the API layer maps it to 410 sync-reset.
var ErrSyncReset = &Error{Kind: KindGone, Msg: "sync cursor is no longer serviceable; re-mirror from a fresh snapshot"}

// syncFeed is the catalog stream's identity and position, guarded by
// its own mutex (request goroutines read it, the feed consumer writes
// it), and what the stream saw move since a drain.
type syncFeed struct {
	mu    sync.Mutex
	gen   string
	floor int64
	tail  int64
	// tailTS is the change timestamp at tail; persisted beside it so the
	// next boot can confirm continuity (seqs alone cannot: AUTOINCREMENT
	// has gaps and a rebuilt catalog reuses low seqs).
	tailTS      int64
	lastPersist time.Time
	// mints counts the generations ever minted, persisted, so the key
	// CatalogTailSeq packs it into never goes back.
	mints int64
	// resetKey is the catalog row the last replacement resumed from.
	resetKey feedKey
	// bootTS stamps the head at a boot that could not continue its
	// cursor: catalog rows no later predate the generation it minted.
	bootTS int64
	// played holds the play_state rows the feed has yet to follow,
	// under mu; follow serializes the passes that follow them.
	played []playedRow
	follow sync.Mutex
}

// playedRow is a play_state row and the time of the row before it.
type playedRow struct {
	ch     model.Change
	prevTS int64
}

// feedKey names a change row across catalogs: a replaced catalog reuses
// seqs, so the timestamp tells two rows at one seq apart.
type feedKey struct{ seq, ts int64 }

// CatalogTailSeq is the catalog's feed position under the generation
// mint count, packed high so it only grows, across a replaced catalog
// too. Holds while tail < 2^40. Every change-log row moves it, a play
// or a star included; Reads.CatalogContentSeq is the one only content moves.
func (l *Library) CatalogTailSeq() int64 {
	l.feed.mu.Lock()
	defer l.feed.mu.Unlock()
	return l.feed.mints<<40 | l.feed.tail
}

// catalogGeneration counts the catalog's generations: a reset, a restore
// or a repair moves it, and nothing short of one does.
func (l *Library) catalogGeneration() int64 {
	l.feed.mu.Lock()
	defer l.feed.mu.Unlock()
	return l.feed.mints
}

// Sync-state keys in waxdeck.db.
const (
	syncKeyCatalogGen       = "catalog_gen"
	syncKeyCatalogMints     = "catalog_mints"
	syncKeyCatalogCursor    = "catalog_cursor"
	syncKeyServerGen        = "server_gen"
	syncKeyGrantEpoch       = "grant_epoch:"       // + user id
	syncKeyShowPrivate      = "show_private:"      // + bare show pid; sticky
	syncKeyShowCredentialed = "show_credentialed:" // + bare show pid; sticky

	// syncKeyCatalogResyncOwed names the catalog repair that owes every
	// client a catalog reset it has not given yet.
	syncKeyCatalogResyncOwed = "catalog_resync_owed"
)

// initSync loads or establishes the stream identities. The catalog
// generation survives only when the persisted (seq, ts) pair still
// matches a retained change row: anything else (fresh install, rebuilt
// catalog, pruned-past-cursor history) mints a new generation, which
// retires every outstanding client cursor at its next use.
func (l *Library) initSync(ctx context.Context) error {
	sg, err := l.db.SyncStateGet(ctx, syncKeyServerGen)
	if err != nil {
		return err
	}
	if sg == "" {
		sg = ulid.Make().String()
		if err := l.db.SyncStateSet(ctx, syncKeyServerGen, sg); err != nil {
			return err
		}
	}
	l.serverGen = sg

	gen, err := l.db.SyncStateGet(ctx, syncKeyCatalogGen)
	if err != nil {
		return err
	}
	cur, err := l.db.SyncStateGet(ctx, syncKeyCatalogCursor)
	if err != nil {
		return err
	}
	seq, ts := parseFeedCursor(cur)
	rawMints, err := l.db.SyncStateGet(ctx, syncKeyCatalogMints)
	if err != nil {
		return err
	}
	mints, _ := strconv.ParseInt(rawMints, 10, 64)

	first, err := l.lib.Changes(ctx, 0)
	if err != nil {
		return classify(err)
	}
	var minSurviving int64
	if len(first) > 0 {
		minSurviving = first[0].Seq
	}

	continuous := false
	if gen != "" && seq > 0 {
		// A cursor the log cannot serve (a replaced or pruned catalog) is
		// not continuous.
		probe, err := l.lib.Changes(ctx, seq-1)
		if err != nil && waxerr.CodeOf(err) != waxerr.CodeNotFound {
			return classify(err)
		}
		continuous = len(probe) > 0 && probe[0].Seq == seq && probe[0].TS == ts
	}
	var bootTS int64
	if !continuous {
		gen = ulid.Make().String()
		mints++
		if err := l.persistGeneration(ctx, gen, mints); err != nil {
			return err
		}
		seq, ts = 0, 0
		if minSurviving > 0 {
			seq = minSurviving - 1
		}
		head, err := l.lib.LatestChangeSeq(ctx)
		if err != nil {
			return classify(err)
		}
		bootTS = l.tsOf(ctx, head)
		// The generation is stored with a row to check it against (after
		// it, so a stop between the two mints again rather than keeping
		// the old one): the feed stores its own position only once its
		// first drain is done, and a stop before that would otherwise mint
		// again at the next start. The rows up to the head are this
		// boot's history, which a later start need not read again.
		if bootTS != 0 {
			if err := l.db.SyncStateSet(ctx, syncKeyCatalogCursor, fmt.Sprintf("%d|%d", head, bootTS)); err != nil {
				return err
			}
		}
	}
	var floor int64
	if minSurviving > 0 {
		floor = minSurviving - 1
	}
	l.feed.mu.Lock()
	l.feed.gen = gen
	l.feed.mints = mints
	l.feed.bootTS = bootTS
	l.feed.tail = seq
	l.feed.tailTS = ts
	l.feed.floor = floor
	l.feed.mu.Unlock()
	return l.openLibraryJournal(ctx, continuous, floor)
}

// mintCatalogGeneration retires every catalog cursor handed out so far,
// for a change to what mirrors hold that the change log has no row for:
// each answers sync-reset at its next delta, so its client snapshots the
// catalog again, and connected clients are nudged to pull at once, by an
// invalidation that names nothing: no row says what moved. The feed's
// position stands.
func (l *Library) mintCatalogGeneration(ctx context.Context) {
	l.resetMu.Lock()
	defer l.resetMu.Unlock()
	l.feed.mu.Lock()
	gen := ulid.Make().String()
	l.feed.gen = gen
	l.feed.mints++
	mints := l.feed.mints
	l.feed.mu.Unlock()
	if err := l.persistGeneration(ctx, gen, mints); err != nil {
		l.log.Warn("persisting the catalog generation", "err", err)
	}
	l.wakeCatalog()
}

// runCatalogFeed is the change-feed consumer: it subscribes before
// priming (the documented order, so nothing lands in the gap), drains
// to the tail, then follows live changes, waking the event hub on the
// rows a client mirrors or draws and persisting its position coarsely. The
// subscription drops rows when it falls behind, so a row past the next
// one, and a quiet tick, send it back to the log for what it missed.
func (l *Library) runCatalogFeed(ctx context.Context) error {
	sub, cancel := l.lib.Subscribe()
	defer cancel()
	if err := l.drainCatalog(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			l.persistFeedCursor(context.WithoutCancel(ctx), true)
			return nil
		case ch, ok := <-sub:
			if !ok {
				return nil
			}
			// The log holds the dropped rows and this one too.
			if l.feedSkipped(ch.Seq) && l.redrainCatalog(ctx) {
				continue
			}
			l.advanceFeed(ctx, ch)
			if len(sub) == 0 {
				l.followPlayState(ctx)
			}
		case <-ticker.C:
			if len(sub) == 0 && !l.Maintenance() {
				l.redrainCatalog(ctx)
			}
			l.followPlayState(ctx)
			l.persistFeedCursor(ctx, false)
		}
	}
}

// feedSkipped reports whether a live row lands past the one after the
// feed's position, which rows the subscription dropped leave behind.
func (l *Library) feedSkipped(seq int64) bool {
	l.feed.mu.Lock()
	defer l.feed.mu.Unlock()
	return seq > l.feed.tail+1
}

// redrainCatalog reads the log from the feed's position, reporting
// whether it could.
func (l *Library) redrainCatalog(ctx context.Context) bool {
	if err := l.drainCatalog(ctx); err != nil {
		if ctx.Err() == nil && !l.Maintenance() {
			l.log.Warn("catalog feed: reading missed changes", "err", err)
		}
		return false
	}
	return true
}

// drainCatalog pulls the change log from the feed's position to the
// tail.
func (l *Library) drainCatalog(ctx context.Context) error {
	for {
		l.feed.mu.Lock()
		since := l.feed.tail
		l.feed.mu.Unlock()
		rows, err := l.lib.Changes(ctx, since)
		if waxerr.CodeOf(err) == waxerr.CodeNotFound {
			return l.feedPastTheLog(ctx)
		}
		if err != nil {
			return classify(err)
		}
		if len(rows) == 0 {
			return nil
		}
		for _, ch := range rows {
			l.advanceFeed(ctx, ch)
		}
		l.followPlayState(ctx)
	}
}

// feedPastTheLog answers a feed position the log cannot serve: the
// catalog was replaced, whose head is its catalog row, or pruned past it.
// Mid-hand-off the reopen hook is about to reset, so it waits for that.
func (l *Library) feedPastTheLog(ctx context.Context) error {
	if l.Maintenance() {
		return nil
	}
	head, err := l.lib.LatestChangeSeq(ctx)
	if err != nil {
		return classify(err)
	}
	ts := l.tsOf(ctx, head)
	if l.catalogReplaced(ctx, head, ts) {
		return nil
	}
	// Reset from this row already; a stray row carried the position past it.
	l.feed.mu.Lock()
	if l.feed.tail > head {
		l.feed.tail, l.feed.tailTS = head, ts
	}
	l.feed.mu.Unlock()
	return nil
}

// advanceFeed tracks one change row and wakes the hub when a client's
// mirror or listings could care.
func (l *Library) advanceFeed(ctx context.Context, ch model.Change) {
	l.feed.mu.Lock()
	history := ch.TS <= l.feed.bootTS
	l.feed.mu.Unlock()
	if ch.EntityType == model.ChangeCatalog && !history {
		l.catalogReplaced(ctx, ch.Seq, ch.TS)
		l.wakeLibraryJournal()
		return
	}
	wakes := wakesCatalog(ch.EntityType)
	l.feed.mu.Lock()
	if ch.Seq > l.feed.tail {
		if ch.EntityType == "play_state" && !history {
			l.feed.played = append(l.feed.played, playedRow{ch, l.feed.tailTS})
		}
		l.feed.tail = ch.Seq
		l.feed.tailTS = ch.TS
	}
	l.feed.mu.Unlock()
	if ch.EntityType == "job" {
		l.Jobs.followJob(ch.EntityPID)
	}
	// New tracks are what the analysis queue waits on: an item created, or
	// a library added or brought back. Departures (a file gone missing is
	// an item update) and edits wait for the sweep's backstop, as reads
	// already drop departed tracks; so do new file rows, which every
	// episode download writes.
	if !history && ((ch.EntityType == "item" && ch.Op == model.OpCreate) || ch.EntityType == "library") {
		l.Similarity.wakeup()
	}
	// A root added or re-flagged elsewhere (the CLI, a restore) reaches
	// the root table here; mid-hand-off the reopen hook rebuilds it.
	// History needs neither: the start built the root table before it
	// fixed the boot's head, and the library table is read on first use
	// from a catalog already holding those rows.
	if ch.EntityType == "library" && !history && !l.Maintenance() {
		l.Roots.refreshLibraryState(ctx)
	}
	if wakes {
		l.wakeCatalog()
	}
}

// followPlayState tells each holder of an item whose play state the
// catalog moved itself (a part joining or leaving a book, a chapter edit,
// a fold) to read it again. A play_state row names only its item, and a
// listener's own write, already told by its call, logs one too, stamping
// its writer after the row before; a move stamps no one. So a row no
// holder's stamp postdates the row before is a move, and any other is
// passed over, a holder who wrote since included: that row can no longer
// be told from an own write.
func (l *Library) followPlayState(ctx context.Context) {
	l.feed.follow.Lock()
	defer l.feed.follow.Unlock()
	l.feed.mu.Lock()
	rows := l.feed.played
	l.feed.played = nil
	l.feed.mu.Unlock()
	if len(rows) == 0 {
		return
	}
	pids := make([]model.PID, 0, len(rows))
	for _, r := range rows {
		pids = append(pids, r.ch.EntityPID)
	}
	states, err := l.lib.PlayStatesForItems(ctx, pids)
	if err != nil {
		if ctx.Err() == nil {
			l.log.Warn("reading the play state the catalog moved", "err", err)
		}
		return
	}
	var moved []model.PID
	seen := make(map[model.PID]bool)
	for _, r := range rows {
		pid := r.ch.EntityPID
		held := states[pid]
		if len(held) == 0 || seen[pid] {
			continue
		}
		written := slices.ContainsFunc(held, func(s model.PlayState) bool {
			return s.UpdatedAt > r.prevTS
		})
		if !written {
			seen[pid] = true
			moved = append(moved, pid)
		}
	}
	if len(moved) == 0 {
		return
	}
	accounts := make(map[model.PID][]string)
	l.Tools.forEachCatalogUser(ctx, func(account string, user model.PID) {
		accounts[user] = append(accounts[user], account)
	})
	for _, pid := range moved {
		for _, st := range states[pid] {
			for _, account := range accounts[st.UserPID] {
				l.emitUserEvent(ctx, account, eventPlayState, string(pid))
			}
		}
	}
}

// persistFeedCursor stores the feed position; force writes even inside
// the coarse cadence (shutdown).
func (l *Library) persistFeedCursor(ctx context.Context, force bool) {
	l.feed.mu.Lock()
	if !force && time.Since(l.feed.lastPersist) < 2*time.Second {
		l.feed.mu.Unlock()
		return
	}
	cur := fmt.Sprintf("%d|%d", l.feed.tail, l.feed.tailTS)
	l.feed.lastPersist = time.Now()
	l.feed.mu.Unlock()
	if err := l.db.SyncStateSet(ctx, syncKeyCatalogCursor, cur); err != nil {
		l.log.Warn("persisting catalog cursor", "err", err)
	}
}

func parseFeedCursor(s string) (seq, ts int64) {
	a, b, ok := strings.Cut(s, "|")
	if !ok {
		return 0, 0
	}
	seq, _ = strconv.ParseInt(a, 10, 64)
	ts, _ = strconv.ParseInt(b, 10, 64)
	return seq, ts
}

// CatalogWakeups signals when item, show or entity changes landed. It
// is a coalesced hint, not a delivery guarantee; the sync endpoints are
// the authoritative path.
func (l *Library) CatalogWakeups() <-chan struct{} { return l.catalogWake }

// UserEventWakeups carries the WaxDeck user id whose server state just
// changed. Lossy by design (a dropped hint is covered by the next one
// or a poll).
func (l *Library) UserEventWakeups() <-chan string { return l.userWake }

// --- cursors -----------------------------------------------------------------

// encodeCatalogCursor binds generation, grant epoch, and position: the
// change row the cursor stands on, and that row's time, which tells it
// from another row a log put back to an earlier copy numbers the same. A
// zero ts stands on no row.
func encodeCatalogCursor(gen string, epoch, seq, ts int64) string {
	raw := fmt.Sprintf("c2|%s|%d|%d|%d", gen, epoch, seq, ts)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// catalogCursor is a decoded catalog cursor. One from before cursors
// carried their row's time is not stamped, and serves nothing.
type catalogCursor struct {
	gen            string
	epoch, seq, ts int64
	stamped        bool
}

func decodeCatalogCursor(s string) (catalogCursor, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return catalogCursor{}, false
	}
	parts := strings.Split(string(raw), "|")
	c := catalogCursor{stamped: len(parts) == 5 && parts[0] == "c2"}
	if !c.stamped && (len(parts) != 4 || parts[0] != "c1") {
		return catalogCursor{}, false
	}
	nums, ok := cursorInts(parts[2:])
	if !ok {
		return catalogCursor{}, false
	}
	c.gen, c.epoch, c.seq = parts[1], nums[0], nums[1]
	if c.stamped {
		c.ts = nums[2]
	}
	return c, true
}

// cursorInts parses a cursor's numeric fields.
func cursorInts(fields []string) ([]int64, bool) {
	out := make([]int64, len(fields))
	for i, f := range fields {
		n, err := strconv.ParseInt(f, 10, 64)
		if err != nil {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

// encodeSnapshotCursor wraps an item-phase snapshot page cursor: the
// change cursor frozen before the first page's read rides inside every
// keyset cursor, so later pages repeat it instead of re-reading a
// moving tail (a mid-snapshot edit must fall inside the first delta,
// not vanish between two pages' cursors).
func encodeSnapshotCursor(since string, next read.Cursor) string {
	raw := "n1|" + since + "|" + string(next)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// encodeShowSnapshotCursor wraps a show-phase snapshot cursor carrying
// the same frozen change cursor plus the last served bare show pid.
func encodeShowSnapshotCursor(since, afterShow string) string {
	raw := "n1s|" + since + "|" + afterShow
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeSnapshotCursor reads either snapshot phase's cursor. showsDone
// reports the item phase; afterShow positions the show phase.
func decodeSnapshotCursor(s string) (since string, next read.Cursor, afterShow string, showsDone, ok bool) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return "", "", "", false, false
	}
	if rest, found := strings.CutPrefix(string(raw), "n1s|"); found {
		before, after, ok := strings.Cut(rest, "|")
		if !ok {
			return "", "", "", false, false
		}
		since, afterShow = before, after
		if _, valid := decodeCatalogCursor(since); !valid {
			return "", "", "", false, false
		}
		return since, "", afterShow, false, true
	}
	rest, found := strings.CutPrefix(string(raw), "n1|")
	if !found {
		return "", "", "", false, false
	}
	// The frozen cursor is base64url and cannot contain the separator;
	// the keyset remainder may contain anything.
	before, after, ok := strings.Cut(rest, "|")
	if !ok {
		return "", "", "", false, false
	}
	since, next = before, read.Cursor(after)
	if _, valid := decodeCatalogCursor(since); !valid {
		return "", "", "", false, false
	}
	return since, next, "", true, true
}

// encodeServerCursor binds the stream's generation and position: the
// event the cursor stands on, and when it was written, which tells it from
// another event a log put back to an earlier copy numbers the same. A zero
// at stands on no event.
func encodeServerCursor(gen string, id, at int64) string {
	raw := fmt.Sprintf("s2|%s|%d|%d", gen, id, at)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// serverCursor is a decoded server cursor, stamped as a catalogCursor is.
type serverCursor struct {
	gen     string
	id, at  int64
	stamped bool
}

func decodeServerCursor(s string) (serverCursor, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return serverCursor{}, false
	}
	parts := strings.Split(string(raw), "|")
	c := serverCursor{stamped: len(parts) == 4 && parts[0] == "s2"}
	if !c.stamped && (len(parts) != 3 || parts[0] != "s1") {
		return serverCursor{}, false
	}
	nums, ok := cursorInts(parts[2:])
	if !ok {
		return serverCursor{}, false
	}
	c.gen, c.id = parts[1], nums[0]
	if c.stamped {
		c.at = nums[1]
	}
	return c, true
}

// --- catalog sync ------------------------------------------------------------

// SyncCatalogSnapshot serves one keyset page of the full mirror. The
// change cursor is captured once, before the first page's read, and
// threaded through the page cursor so every page repeats it per the
// contract; changes landing mid-snapshot fall inside the first delta.
// The snapshot runs in two phases behind one opaque cursor: podcast
// shows first (their own upsert operation), then items.
func (l *Library) SyncCatalogSnapshot(ctx context.Context, uc *UserCtx, cursor string, limit int) (CatalogSnapshotPage, error) {
	var since string
	inner := read.Cursor("")
	showsDone := false
	afterShow := ""
	if cursor == "" {
		epoch, err := l.Grants.grantEpoch(ctx, uc.ID)
		if err != nil {
			return CatalogSnapshotPage{}, err
		}
		// The rules again, after the epoch: the caller's were read before
		// it, and an administrator narrowing the account in between would
		// stamp a page served under the old rules with the epoch that
		// retires them, so no delta would ever take those items back.
		if uc, err = l.Grants.UserCtxByID(ctx, uc.ID); err != nil {
			return CatalogSnapshotPage{}, err
		}
		l.feed.mu.Lock()
		gen, tail, tailTS := l.feed.gen, l.feed.tail, l.feed.tailTS
		l.feed.mu.Unlock()
		// For a caller whose deltas the library journal decides tombstones
		// for, the cursor stands where the journal does once it has read
		// to the head: every change up to it seen where its item sat. A
		// journal that cannot read on fails the page, to be asked again.
		if !uc.AllLibraries {
			place, err := l.journalLibraries(ctx, journalToHead)
			if err != nil {
				return CatalogSnapshotPage{}, err
			}
			tail, tailTS = place.through, place.throughTS
		}
		since = encodeCatalogCursor(gen, epoch, tail, tailTS)
	} else {
		var ok bool
		since, inner, afterShow, showsDone, ok = decodeSnapshotCursor(cursor)
		if !ok {
			return CatalogSnapshotPage{}, errInvalid("malformed snapshot cursor")
		}
	}

	out := CatalogSnapshotPage{NextSince: since}
	if !showsDone {
		entries, nextShow, err := l.snapshotShows(ctx, uc, afterShow, limit)
		if err != nil {
			return CatalogSnapshotPage{}, err
		}
		out.Entries = entries
		if nextShow != "" {
			out.NextCursor = encodeShowSnapshotCursor(since, nextShow)
			return out, nil
		}
		// Shows fit in this page's remainder or were empty; fall through
		// to items only on a fresh page so entry counts stay bounded.
		if len(out.Entries) > 0 {
			out.NextCursor = encodeSnapshotCursor(since, "")
			return out, nil
		}
	}

	// The library journal up to the log's head before the read, for a
	// caller whose deltas it decides tombstones for: whatever a page
	// sends, it has seen where it sat.
	if !uc.AllLibraries {
		if _, err := l.journalLibraries(ctx, journalToHead); err != nil {
			return CatalogSnapshotPage{}, err
		}
	}
	// Content rules narrow the query itself: a tag rule per row would be
	// one tag read for every item of a restricted caller's first sync.
	b := visibleItems().WhereNode(l.Grants.contentNarrow(ctx, uc))
	page, err := l.lib.QueryPage(ctx, b.Build(), inner, limit, false, model.PID(uc.CatalogPID))
	if err != nil {
		return CatalogSnapshotPage{}, classify(err)
	}
	subs := l.Podcasts.newSubscriptionFilter(uc)
	// The query carries no grant, so the rows are sifted first and only
	// those the caller is sent are hydrated: a caller who cannot see the
	// podcast library reads no episode for a page of them.
	visible := make([]*model.ItemView, 0, len(page.Items))
	for _, it := range page.Items {
		if l.Grants.viewVisible(ctx, uc, it) {
			visible = append(visible, it)
		}
	}
	eps, err := l.Podcasts.episodeBatchFor(ctx, syncEpisodeViews(visible))
	if err != nil {
		return CatalogSnapshotPage{}, err
	}
	art, err := l.itemArtVersions(ctx, visible)
	if err != nil {
		return CatalogSnapshotPage{}, err
	}
	for _, it := range visible {
		entry, ok := l.itemSyncEntry(ctx, subs, nil, eps, art, it)
		if !ok || entry.Op == syncOpDelete {
			// A fresh mirror has nothing to tombstone, so an archived
			// item is simply absent here rather than one delete per
			// trashed item padding the first page. The query
			// above already drops them; this is the belt for the pids the
			// delta path tombstones.
			continue
		}
		out.Entries = append(out.Entries, entry)
	}
	if page.HasMore {
		out.NextCursor = encodeSnapshotCursor(since, page.Next)
	}
	return out, nil
}

// snapshotShows serves one page of the snapshot's show phase, ordered
// by bare pid: the caller's own subscriptions, since subscriptions are
// per-user views over the shared catalog. Returns the page and the
// last pid when more remain.
func (l *Library) snapshotShows(ctx context.Context, uc *UserCtx, afterShow string, limit int) ([]CatalogSyncEntry, string, error) {
	if !l.Grants.podcastsVisible(ctx, uc) {
		return nil, "", nil
	}
	own, err := l.Podcasts.accountFeedURLs(ctx, uc.ID)
	if err != nil {
		return nil, "", err
	}
	if len(own) == 0 {
		return nil, "", nil
	}
	pods, err := l.lib.Podcasts().List(ctx)
	if err != nil {
		// A catalog without the podcast subsystem configured has no
		// shows to mirror.
		return nil, "", nil
	}
	sort.Slice(pods, func(i, j int) bool { return pods[i].PID < pods[j].PID })
	var entries []CatalogSyncEntry
	last := ""
	for _, pod := range pods {
		url, followed := own[string(pod.PID)]
		if !followed {
			continue
		}
		if string(pod.PID) <= afterShow {
			continue
		}
		if len(entries) == limit {
			return entries, last, nil
		}
		show, err := l.Podcasts.showDTO(ctx, uc, pod, false, url)
		if err != nil {
			return nil, "", err
		}
		entries = append(entries, CatalogSyncEntry{Op: syncOpUpsertShow, PID: show.PID, Show: &show})
		last = string(pod.PID)
	}
	return entries, "", nil
}

// itemSyncEntry builds the mirror entry for one item view, attaching
// the episode summary for podcast episodes from the page's batch read.
// Episodes of shows the caller does not subscribe to are excluded (ok
// false): skipping is sound because the only transition that carries a
// mirrored episode out of the caller's scope is their own unsubscribe,
// which bumps their grant epoch and forces a clean re-mirror. The
// batched episode serves both the membership check and the payload.
//
// Both the snapshot and the delta build their entries here, which is why
// the archived tombstone lives here too. Filtering only the
// delta would tombstone correctly for a running client and still hand a
// fresh mirror every trashed item on first sync, shedding them only if
// some later change happened to touch that pid.
func (l *Library) itemSyncEntry(ctx context.Context, subs *subscriptionFilter, restorable func() map[string]trashPlaces, eps episodeBatch, art artVersions, it *model.ItemView) (CatalogSyncEntry, bool) {
	if archived(it) {
		// Archiving emits OpUpdate, not OpDelete (the item survives so a
		// restore can find it), so a mirror following the change log would
		// keep a deleted track. The tombstone the client already knows how
		// to apply says it plainly; a restore re-scans to present and
		// re-adds by the ordinary upsert path.
		return l.archivedTombstone(it, restorable), true
	}
	s := summary(it, art)
	entry := CatalogSyncEntry{Op: syncOpUpsert, PID: s.PID, Item: &s}
	if it.Kind == model.KindEpisode {
		ep := eps.eps[it.PID]
		if ep == nil || !subs.allowsShow(ctx, l.Podcasts, string(ep.PodcastPID)) {
			return CatalogSyncEntry{}, false
		}
		sum := l.Podcasts.episodeSummary(ctx, ep, eps.facts)
		entry.Episode = &sum
	}
	return entry, true
}

// syncEpisodeViews is the views of a sync page that itemSyncEntry reads
// an episode for: an archived one is tombstoned without it.
func syncEpisodeViews(views []*model.ItemView) []*model.ItemView {
	var out []*model.ItemView
	for _, it := range views {
		if it.Kind == model.KindEpisode && !archived(it) {
			out = append(out, it)
		}
	}
	return out
}

// SyncCatalogDelta serves the changes after the given cursor, coalesced
// per item within the page, hydrated fresh. True deletions and changes
// that carry an item out of the caller's visibility both become
// tombstones; a tombstone for an item never mirrored is a client no-op.
// A caller who does not see every library is sent one only for an item
// that sat, at the cursor or since, in a library its grants cover, by the
// library journal or, archived, by a trash row it left; where neither can
// say, it goes.
func (l *Library) SyncCatalogDelta(ctx context.Context, uc *UserCtx, since string, limit int) (CatalogDelta, error) {
	c, ok := decodeCatalogCursor(since)
	if !ok {
		return CatalogDelta{}, errInvalid("malformed sync cursor")
	}
	curEpoch, err := l.Grants.grantEpoch(ctx, uc.ID)
	if err != nil {
		return CatalogDelta{}, err
	}
	l.feed.mu.Lock()
	curGen, floor := l.feed.gen, l.feed.floor
	l.feed.mu.Unlock()
	if !c.stamped || c.gen != curGen || c.epoch != curEpoch || c.seq < floor {
		return CatalogDelta{}, ErrSyncReset
	}
	seq, ts := c.seq, c.ts
	// The row a cursor stands on must still be the row it stood on: a log
	// put back to an earlier copy, a full restore of the server, numbers its
	// rows again. Read from the row before it, the first row back is that
	// row. A cursor at the floor stands on a row a prune took, and a zero ts
	// on none, so neither is asked.
	standing := c.ts != 0 && c.seq > floor
	if standing {
		seq--
	}

	// Collect up to limit distinct entities' latest ops, tracking the
	// last consumed seq. The facade caps each pull at 1000 rows;
	// filtered rows (user state, files, entities the mirror cannot act
	// on) advance the cursor for free. Items and podcast shows both
	// count against the entry budget.
	type deltaKey struct {
		kind string
		pid  model.PID
	}
	ops := make(map[deltaKey]string)
	// created marks the entities this page saw made, which no client can
	// have held before its cursor.
	created := make(map[deltaKey]bool)
	order := make([]deltaKey, 0, limit)
	budgetHit := false
	for !budgetHit {
		rows, err := l.lib.Changes(ctx, seq)
		if waxerr.CodeOf(err) == waxerr.CodeNotFound {
			// Behind what a prune kept, or past the log's head: a catalog
			// replaced, or a log put back to an earlier copy.
			return CatalogDelta{}, ErrSyncReset
		}
		if err != nil {
			return CatalogDelta{}, classify(err)
		}
		if standing {
			standing = false
			if len(rows) == 0 || rows[0].Seq != c.seq || rows[0].TS != c.ts {
				return CatalogDelta{}, ErrSyncReset
			}
			seq, rows = c.seq, rows[1:]
		}
		if len(rows) == 0 {
			break
		}
		for _, ch := range rows {
			if ch.EntityType != "item" && ch.EntityType != "podcast" {
				seq, ts = ch.Seq, ch.TS
				continue
			}
			key := deltaKey{kind: ch.EntityType, pid: ch.EntityPID}
			if _, seen := ops[key]; !seen {
				if len(order) == limit {
					budgetHit = true
					break
				}
				order = append(order, key)
			}
			ops[key] = string(ch.Op)
			if ch.Op == model.OpCreate {
				created[key] = true
			}
			seq, ts = ch.Seq, ch.TS
		}
	}

	out := CatalogDelta{
		Entries:   make([]CatalogSyncEntry, 0, len(order)),
		NextSince: encodeCatalogCursor(curGen, curEpoch, seq, ts),
		More:      budgetHit,
	}
	// The library journal through the page before its items are read, so
	// what it says of them holds, and so the cursor handed back stands on
	// rows it has seen; a journal that cannot read on fails the page, to be
	// asked again, rather than decide blind. A caller who sees every
	// library is decided nothing. A cursor from before the journal last
	// started over stands where it placed nothing, so its caller mirrors
	// again.
	var reach *deltaReach
	if !uc.AllLibraries {
		place, err := l.journalLibraries(ctx, seq)
		if err != nil {
			return CatalogDelta{}, err
		}
		if c.seq < place.start {
			return CatalogDelta{}, ErrSyncReset
		}
		reach = &deltaReach{uc: uc, podcasts: l.Grants.podcastsVisible(ctx, uc)}
	}
	if len(order) == 0 {
		return out, nil
	}
	itemPIDs := make([]model.PID, 0, len(order))
	for _, key := range order {
		if key.kind == "item" {
			itemPIDs = append(itemPIDs, key.pid)
		}
	}
	byPID := make(map[model.PID]*model.ItemView, len(itemPIDs))
	if len(itemPIDs) > 0 {
		views, err := l.lib.GetMany(ctx, itemPIDs)
		if err != nil {
			return CatalogDelta{}, classify(err)
		}
		for _, v := range views {
			byPID[v.PID] = v
		}
	}
	showsVisible := l.Grants.podcastsVisible(ctx, uc)
	subs := l.Podcasts.newSubscriptionFilter(uc)
	// The addresses the caller follows its shows by, read for the first
	// show row the page sends.
	var own map[string]string
	// Once for the page, not once per archived row: it decides only
	// whether a tombstone lets the client reclaim what it downloaded.
	// Scoped to the archived rows this page actually holds, which on the
	// ordinary page is none at all and costs no read.
	var gone []*model.ItemView
	for _, v := range byPID {
		if archived(v) {
			gone = append(gone, v)
		}
	}
	restorable := l.restorableItems(ctx, gone)
	// Which rows the caller is sent, decided once: only those are
	// hydrated, and the loop below tombstones the rest as hidden.
	views := make([]*model.ItemView, 0, len(byPID))
	sent := make(map[model.PID]bool, len(byPID))
	for _, key := range order {
		v := byPID[key.pid]
		if key.kind != "item" || v == nil || ops[key] == string(model.OpDelete) || archived(v) {
			continue
		}
		if l.Grants.viewVisible(ctx, uc, v) && l.Grants.allowedByContent(ctx, uc, v) {
			sent[v.PID] = true
			views = append(views, v)
		}
	}
	eps, err := l.Podcasts.episodeBatchFor(ctx, syncEpisodeViews(views))
	if err != nil {
		return CatalogDelta{}, err
	}
	art, err := l.itemArtVersions(ctx, views)
	if err != nil {
		return CatalogDelta{}, err
	}
	// Where the libraries of the items this page would tombstone sat, read
	// once for the page.
	if reach != nil {
		var asked []string
		for _, key := range order {
			if v := byPID[key.pid]; key.kind == "item" && (v == nil || ops[key] == string(model.OpDelete) || archived(v) || !sent[key.pid]) {
				asked = append(asked, string(key.pid))
			}
		}
		if reach.history, err = l.db.ItemLibrariesAround(ctx, asked, c.seq); err != nil {
			return CatalogDelta{}, &Error{Kind: KindInternal, Err: err}
		}
	}
	for _, key := range order {
		if key.kind == "podcast" {
			if !showsVisible {
				continue
			}
			pod, err := l.lib.Podcasts().Get(ctx, key.pid)
			if ops[key] == string(model.OpDelete) || err != nil {
				// Both tombstone, but they do not mean the same thing: a
				// dropped row is gone for good, while a read that failed
				// is this poll going wrong and the next one repairing it.
				// Calling the second one removed would tell every device
				// to reclaim over a transient IO error.
				reason := syncReasonRemoved
				if err != nil {
					reason = syncReasonHidden
				}
				out.Entries = append(out.Entries, CatalogSyncEntry{
					Op:     syncOpDelete,
					PID:    apiPID(PrefixPodcast, key.pid),
					Reason: reason,
				})
				continue
			}
			// Show rows fan out only to their subscribers; everyone else
			// never mirrored the show, so skipping is a no-op for them.
			if !subs.allowsShow(ctx, l.Podcasts, string(pod.PID)) {
				continue
			}
			if own == nil {
				if own, err = l.Podcasts.accountFeedURLs(ctx, uc.ID); err != nil {
					return CatalogDelta{}, err
				}
			}
			show, err := l.Podcasts.showDTO(ctx, uc, pod, false, own[string(pod.PID)])
			if err != nil {
				return CatalogDelta{}, err
			}
			out.Entries = append(out.Entries, CatalogSyncEntry{Op: syncOpUpsertShow, PID: show.PID, Show: &show})
			continue
		}
		pid := key.pid
		it := byPID[pid]
		if ops[key] == string(model.OpDelete) || it == nil {
			// The kind is unknowable once the item is gone; tombstones
			// carry the track prefix and mirrors match on the ULID. This
			// is the one delete the catalog cannot take back, so it is
			// the one that lets a client reclaim what it downloaded, and
			// it goes where the caller's grants covered the item.
			if !reach.mayHold(pid, created[key]) {
				continue
			}
			out.Entries = append(out.Entries, CatalogSyncEntry{
				Op:     syncOpDelete,
				PID:    apiPID(PrefixTrack, pid),
				Reason: syncReasonRemoved,
			})
			continue
		}
		// Before the visibility check, and that order is load-bearing.
		// Archiving is what an item does when it loses its last file, so
		// an archived view carries no path - and viewVisible answers
		// false for any caller without AllLibraries the moment the path
		// is empty. Checked the other way round, every restricted caller
		// took the visibility branch below and the reclaim worked for
		// administrators only. Which libraries it left are the trash
		// journal's and the library journal's to say, and an item only
		// ever outside the caller's grants sends nothing: no client of
		// the caller's holds it.
		if archived(it) {
			if l.archivedInReach(ctx, uc, reach, restorable, it, created[key]) {
				out.Entries = append(out.Entries, l.archivedTombstone(it, restorable))
			}
			continue
		}
		if !sent[pid] {
			// A change can carry an item out of the caller's sight with
			// no grant or rule change to bump the epoch (a file re-homed
			// under an ungranted root keeps its item PID; a retag or an
			// advisory flag lands under a standing rule). Skipping would
			// strand the stale row in the client's mirror, so the
			// transition tombstones instead. Hidden, not removed: a
			// regrant, a move back or a retag puts it in sight again, and
			// the bytes would otherwise have to come down a second time.
			// An item only ever in libraries outside the caller's grants
			// gets none: no mirror of the caller's held it, and a tombstone
			// would only name it. One made since the cursor inside them and
			// moved out before this page keeps its tombstone: a later
			// snapshot page may have carried it.
			if !reach.mayHold(pid, created[key], viewLibrary(it)) {
				continue
			}
			out.Entries = append(out.Entries, CatalogSyncEntry{
				Op:     syncOpDelete,
				PID:    apiPID(PrefixTrack, pid),
				Reason: syncReasonHidden,
			})
			continue
		}
		if entry, ok := l.itemSyncEntry(ctx, subs, restorable, eps, art, it); ok {
			out.Entries = append(out.Entries, entry)
		}
	}
	return out, nil
}

// MaxRemovedAsk is the most pids one RemovedItems call takes, the page a
// device restoring its downloads asks the play states in as well.
const MaxRemovedAsk = 500

// RemovedItems names, of the items asked about, those the catalog holds
// purged from the trash, pruned or deleted permanently with nothing left
// to restore them from: the delta's `removed` for a row it still has. It
// is for a client whose snapshot carries no tombstones. The journal read
// is the delta's own (one that cannot be read names nothing), and the
// answer does not depend on who asks; an item merely out of the caller's
// sight, or a removed library's, is not named. Nor is a pid the catalog
// holds no row for: it may be one dropped here or one never minted here (a
// device holding another server's downloads), and that ambiguity keeps
// bytes. A pid without an item prefix, or no pid at all, is skipped.
// Answers repeat each pid as it was asked, once, in request order. An ask
// of no pids or of more than MaxRemovedAsk is refused.
func (l *Library) RemovedItems(ctx context.Context, apiPIDs []string) ([]string, error) {
	switch {
	case len(apiPIDs) == 0:
		return nil, errInvalid("pids must not be empty")
	case len(apiPIDs) > MaxRemovedAsk:
		return nil, errInvalid(fmt.Sprintf("at most %d pids per request", MaxRemovedAsk))
	}
	type ask struct {
		api string
		pid model.PID
	}
	var asks []ask
	var pids []model.PID
	seen := make(map[string]bool, len(apiPIDs))
	queried := make(map[model.PID]bool, len(apiPIDs))
	for _, api := range apiPIDs {
		prefix, pid, ok := parseAPIPID(api)
		if !ok || !itemPrefix(prefix) || seen[api] {
			continue
		}
		seen[api] = true
		asks = append(asks, ask{api: api, pid: pid})
		if !queried[pid] {
			queried[pid] = true
			pids = append(pids, pid)
		}
	}
	out := make([]string, 0, len(asks))
	if len(asks) == 0 {
		return out, nil
	}
	views, err := l.lib.GetMany(ctx, pids)
	if err != nil {
		return nil, classify(err)
	}
	byPID := make(map[model.PID]*model.ItemView, len(views))
	var gone []*model.ItemView
	for _, v := range views {
		byPID[v.PID] = v
		if archivedForGood(v) {
			gone = append(gone, v)
		}
	}
	restorable := l.restorableItems(ctx, gone)
	for _, a := range asks {
		v := byPID[a.pid]
		if archivedForGood(v) && tombstoneReason(restorable, v) == syncReasonRemoved {
			out = append(out, a.api)
		}
	}
	return out, nil
}

// PruneCatalogChanges trims the catalog change log to the newest keep
// rows and raises the served floor accordingly. Cursors below the new
// floor answer sync-reset from then on.
func (l *Library) PruneCatalogChanges(ctx context.Context, keep int) (int, error) {
	n, err := l.lib.PruneChangeLog(ctx, keep)
	if err != nil {
		return 0, classify(err)
	}
	rows, err := l.lib.Changes(ctx, 0)
	if err != nil {
		return n, classify(err)
	}
	if len(rows) > 0 {
		floor := rows[0].Seq - 1
		l.feed.mu.Lock()
		l.feed.floor = floor
		l.feed.mu.Unlock()
		// The library journal's rows below the floor go too, but for each
		// item's place at it, which the cursors left read.
		if _, err := l.db.PruneItemLibraries(ctx, floor); err != nil {
			l.log.Warn("pruning the library journal", "err", err)
		}
	}
	return n, nil
}

// --- server sync -------------------------------------------------------------

// MintServerCursor returns a fresh cursor at the stream's current tail.
func (l *Library) MintServerCursor(ctx context.Context) (string, error) {
	tail, at, err := l.db.LatestEvent(ctx)
	if err != nil {
		return "", &Error{Kind: KindInternal, Err: err}
	}
	return encodeServerCursor(l.serverGen, tail, at), nil
}

// SyncServerDelta serves the caller's state changes after the cursor,
// coalesced per item within the page, hydrated fresh at read time.
func (l *Library) SyncServerDelta(ctx context.Context, uc *UserCtx, since string, limit int) (ServerDelta, error) {
	c, ok := decodeServerCursor(since)
	if !ok {
		return ServerDelta{}, errInvalid("malformed sync cursor")
	}
	floor, err := l.db.EventFloor(ctx)
	if err != nil {
		return ServerDelta{}, &Error{Kind: KindInternal, Err: err}
	}
	tail, tailAt, err := l.db.LatestEvent(ctx)
	if err != nil {
		return ServerDelta{}, &Error{Kind: KindInternal, Err: err}
	}
	if !c.stamped || c.gen != l.serverGen || c.id < floor || c.id > tail {
		return ServerDelta{}, ErrSyncReset
	}
	// The event a cursor stands on must still be the one it stood on, as
	// for the catalog cursor: a log put back to an earlier copy numbers its
	// events again.
	if c.at != 0 && c.id > floor {
		at, found, err := l.db.EventWrittenAt(ctx, c.id)
		if err != nil {
			return ServerDelta{}, &Error{Kind: KindInternal, Err: err}
		}
		if !found || at != c.at {
			return ServerDelta{}, ErrSyncReset
		}
	}
	events, more, err := l.db.EventsSince(ctx, uc.ID, c.id, limit)
	if err != nil {
		return ServerDelta{}, &Error{Kind: KindInternal, Err: err}
	}
	next, nextAt := tail, tailAt
	if len(events) > 0 {
		last := events[len(events)-1]
		next, nextAt = last.ID, last.WrittenAtNS
	}
	// With no events for this user past the cursor, it jumps to the stream
	// tail so later reads scan nothing twice.
	out := ServerDelta{NextSince: encodeServerCursor(l.serverGen, next, nextAt), More: more}

	// Resolve every play-state event's state in one batch up front rather
	// than one Playback().State read per event as the loop hydrates.
	var statePIDs []model.PID
	statePre := make(map[string]bool)
	for _, e := range events {
		if e.Kind == eventPlayState && !statePre[e.ItemPID] {
			statePre[e.ItemPID] = true
			statePIDs = append(statePIDs, model.PID(e.ItemPID))
		}
	}
	var stateBatch map[model.PID][]model.PlayState
	if len(statePIDs) > 0 {
		stateBatch, err = l.lib.PlayStatesForItems(ctx, statePIDs)
		if err != nil {
			return ServerDelta{}, classify(err)
		}
	}

	seenState := make(map[string]bool)
	seenSub := make(map[string]bool)
	// Read once, on the first subscription event: an account that cannot
	// see the podcast library follows nothing here, as on every surface.
	podcastsKnown, podcasts := false, false
	seenBook := make(map[string]bool)
	seenMarks := make(map[string]bool)
	seenPlaylist := make(map[string]bool)
	seenMarker := make(map[string]bool)
	seenPrefs := false
	for _, e := range events {
		switch e.Kind {
		case eventReview, eventReviewCovers, eventUpload, eventTask, eventTaskProgress, eventEntityState,
			eventFeedDisabled, eventImportCompleted, eventEpisodeDownloaded,
			eventPlaylistSynced, eventAccount, eventNotification,
			eventJob, eventHealth, eventLibraries, eventPeople, eventServer, eventListens:
			// Marker kinds hydrate nothing: the pid names what to
			// refetch and the surfaces are live reads.
			key := e.Kind + "\x00" + e.ItemPID
			if seenMarker[key] {
				continue
			}
			seenMarker[key] = true
			out.Events = append(out.Events, ServerSyncEvent{Kind: e.Kind, PID: e.ItemPID})
		case eventPlayState:
			if seenState[e.ItemPID] {
				continue
			}
			seenState[e.ItemPID] = true
			apiItem, st, err := l.hydratePlayState(ctx, uc, e.ItemPID, stateBatch)
			if err != nil {
				return ServerDelta{}, err
			}
			if apiItem == "" {
				continue
			}
			out.Events = append(out.Events, ServerSyncEvent{Kind: eventPlayState, PID: apiItem, PlayState: &st})
		case eventPrefs:
			if seenPrefs {
				continue
			}
			seenPrefs = true
			p, err := l.Identity.Prefs(ctx, uc)
			if err != nil {
				return ServerDelta{}, err
			}
			out.Events = append(out.Events, ServerSyncEvent{Kind: eventPrefs, Prefs: &p})
		case eventSubscription:
			if seenSub[e.ItemPID] {
				continue
			}
			seenSub[e.ItemPID] = true
			ev := ServerSyncEvent{Kind: eventSubscription, PID: apiPID(PrefixPodcast, model.PID(e.ItemPID))}
			if !podcastsKnown {
				podcastsKnown, podcasts = true, l.Grants.podcastsVisible(ctx, uc)
			}
			// Hydrate fresh: subscribed carries the current subscription,
			// unsubscribed carries none (the removal is the payload), and a
			// missing subscription row is how unsubscribed reads.
			if !podcasts {
				out.Events = append(out.Events, ev)
				continue
			}
			if pod, err := l.lib.Podcasts().Get(ctx, model.PID(e.ItemPID)); err == nil {
				if sub, err := l.Podcasts.subscriptionFor(ctx, uc, pod); err == nil {
					ev.Subscription = &sub
				} else if !errors.Is(err, wdb.ErrNotFound) && KindOf(err) != KindNotFound {
					l.log.Warn("hydrating subscription event", "show", e.ItemPID, "err", err)
				}
			} else if KindOf(classify(err)) != KindNotFound {
				l.log.Warn("hydrating subscription event show", "show", e.ItemPID, "err", err)
			}
			out.Events = append(out.Events, ev)
		case eventBookSettings:
			if seenBook[e.ItemPID] {
				continue
			}
			seenBook[e.ItemPID] = true
			row, err := l.db.BookSettingsFor(ctx, uc.ID, e.ItemPID)
			if err != nil {
				return ServerDelta{}, &Error{Kind: KindInternal, Err: err}
			}
			bs := bookSettingsDTO(row)
			out.Events = append(out.Events, ServerSyncEvent{
				Kind: eventBookSettings, PID: apiPID(PrefixBook, model.PID(e.ItemPID)), BookSettings: &bs,
			})
		case eventBookmarks:
			if seenMarks[e.ItemPID] {
				continue
			}
			seenMarks[e.ItemPID] = true
			rows, err := l.db.BookmarksFor(ctx, uc.ID, e.ItemPID)
			if err != nil {
				return ServerDelta{}, &Error{Kind: KindInternal, Err: err}
			}
			out.Events = append(out.Events, ServerSyncEvent{
				Kind: eventBookmarks, PID: apiPID(PrefixBook, model.PID(e.ItemPID)), Bookmarks: bookmarkDTOs(rows),
			})
		case eventPlaylist:
			if seenPlaylist[e.ItemPID] {
				continue
			}
			seenPlaylist[e.ItemPID] = true
			ev := ServerSyncEvent{Kind: eventPlaylist, PID: apiPID(PrefixPlaylist, model.PID(e.ItemPID))}
			// Hydrate fresh: a playlist the caller can still read
			// carries its current state; one that is gone or now
			// private carries none (the absence is the payload).
			if pl, err := l.Playlists.ByPID(ctx, uc, ev.PID); err == nil {
				ev.Playlist = &pl
			} else if KindOf(err) != KindNotFound {
				l.log.Warn("hydrating playlist event", "playlist", e.ItemPID, "err", err)
			}
			out.Events = append(out.Events, ev)
		}
	}
	return out, nil
}

// hydratePlayState reads the user's current state for a bare catalog
// pid, returning the API pid ("" when the item vanished or is not
// visible to the caller; the event is then dropped). The state comes
// from the delta's pre-read batch, so hydration adds no per-event
// Playback().State round trip.
func (l *Library) hydratePlayState(ctx context.Context, uc *UserCtx, barePID string, stateBatch map[model.PID][]model.PlayState) (string, PlayState, error) {
	it, err := l.lib.Get(ctx, model.PID(barePID))
	if err != nil {
		if KindOf(classify(err)) == KindNotFound {
			return "", PlayState{}, nil
		}
		return "", PlayState{}, classify(err)
	}
	if !uc.AllLibraries && !l.Grants.viewVisible(ctx, uc, it) {
		return "", PlayState{}, nil
	}
	apiItem := itemAPIPID(it)
	st := playStateDTO(apiItem, userPlayState(stateBatch[it.PID], model.PID(uc.CatalogPID)))
	return apiItem, st, nil
}

// PlayStates reads the caller's state for a batch of items, skipping
// invisible and unknown pids and zero states. Visibility is resolved per
// item, but every state is read in one PlayStatesForItems pass rather
// than a Playback().State call each.
func (l *Library) PlayStates(ctx context.Context, uc *UserCtx, apiPIDs []string) ([]PlayState, error) {
	type visibleItem struct {
		apiItem string
		pid     model.PID
	}
	items := make([]visibleItem, 0, len(apiPIDs))
	for _, apiItem := range apiPIDs {
		it, err := l.Grants.getVisibleItem(ctx, uc, apiItem)
		if err != nil {
			if KindOf(err) == KindNotFound || KindOf(err) == KindInvalid {
				continue
			}
			return nil, err
		}
		items = append(items, visibleItem{apiItem: apiItem, pid: it.PID})
	}
	if len(items) == 0 {
		return []PlayState{}, nil
	}
	pids := make([]model.PID, len(items))
	for i, v := range items {
		pids[i] = v.pid
	}
	stateBatch, err := l.lib.PlayStatesForItems(ctx, pids)
	if err != nil {
		return nil, classify(err)
	}
	userPID := model.PID(uc.CatalogPID)
	out := make([]PlayState, 0, len(items))
	for _, v := range items {
		st := playStateDTO(v.apiItem, userPlayState(stateBatch[v.pid], userPID))
		if st.PositionMS == 0 && !st.Played && !st.Finished && st.PlayCount == 0 &&
			!st.Starred && st.Rating == nil {
			continue
		}
		out = append(out, st)
	}
	return out, nil
}

// PruneServerEvents trims the server event stream to the newest keep
// rows; cursors below the surviving floor answer sync-reset.
func (l *Library) PruneServerEvents(ctx context.Context, keep int) (int64, error) {
	n, err := l.db.PruneEventLog(ctx, keep)
	if err != nil {
		return 0, &Error{Kind: KindInternal, Err: err}
	}
	return n, nil
}
