package service

import (
	"context"
	"crypto/rand"
	"maps"
	"slices"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/server/internal/connect"
)

// The connect subsystem's service-layer glue: queue hydration for
// sessions and the per-user playback write-through for remote
// (server-driven) playback. Mirror sessions never write through here;
// their owning client checkpoints itself over the REST surface, and a
// second writer would fight it.

// QueueEntries hydrates queue entries for the pids, in order,
// enforcing the caller's visibility. Any invisible or unknown pid
// fails the whole call: a queue is one decision, never a partial load.
func (l *Playback) QueueEntries(ctx context.Context, userID string, pids []string) ([]connect.QueueEntry, error) {
	uc, err := l.Grants.UserCtxByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]connect.QueueEntry, 0, len(pids))
	for _, pid := range pids {
		it, err := l.Grants.getVisibleItem(ctx, uc, pid)
		if err != nil {
			return nil, err
		}
		out = append(out, connect.QueueEntry{
			PID:        pid,
			Title:      it.Title,
			Artist:     it.Artist,
			DurationMS: it.DurationMS,
		})
	}
	return out, nil
}

// QueueEntriesVisible answers which of a queue's pids the account may
// see, as QueueEntries resolves them: inside its library grants and
// content rules. An account that cannot be read sees none, and a read
// that fails answers none: the caller shows an empty slot for each.
func (l *Playback) QueueEntriesVisible(userID string, pids []string) map[string]bool {
	ctx := context.Background()
	out := make(map[string]bool, len(pids))
	uc, err := l.Grants.UserCtxByID(ctx, userID)
	if err != nil {
		return out
	}
	if seesEverything(uc) {
		for _, pid := range pids {
			out[pid] = true
		}
		return out
	}
	bare := make([]model.PID, 0, len(pids))
	for _, api := range pids {
		if prefix, pid, ok := parseAPIPID(api); ok && itemPrefix(prefix) {
			bare = append(bare, pid)
		}
	}
	views, err := l.Reads.readItems(ctx, bare)
	if err != nil {
		l.log.Warn("reading a shared session's queue for a receiver", "err", err)
		return out
	}
	verdicts, err := l.Grants.tagVerdicts(ctx, uc, slices.Collect(maps.Values(views)))
	if err != nil {
		l.log.Warn("reading a shared session's queue for a receiver", "err", err)
		return out
	}
	for _, api := range pids {
		prefix, pid, ok := parseAPIPID(api)
		if !ok {
			continue
		}
		if v := views[pid]; v != nil && prefixFitsKind(prefix, v.Kind) &&
			l.Grants.viewVisible(ctx, uc, v) && l.Grants.contentAllows(ctx, uc, verdicts, v) {
			out[api] = true
		}
	}
	return out
}

// PlayerProgress buffers a position tick for a remote session. The
// per-tick user and item resolution is deliberate, not an oversight:
// both are point reads on a local read pool (the item through the
// pidpath cache), the cadence is one tick per five seconds per
// playing remote session, and resolving fresh keeps organize moves
// and permission changes honest mid-session. A cache here would buy
// microseconds and cost an invalidation contract.
func (l *Playback) PlayerProgress(userID, pid string, positionMS int64, takenUp time.Time) {
	// Progress is a buffered facade tick keyed by catalog user; resolve
	// lazily and drop on failure (the periodic checkpoint is durable).
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	uc, err := l.Grants.UserCtxByID(ctx, userID)
	if err != nil {
		return
	}
	it, err := l.Grants.getVisibleItem(ctx, uc, pid)
	if err != nil {
		return
	}
	// Under the item's stripe, and not only for what it reads: the tick
	// lands in the catalog's pending buffer and is persisted by
	// whatever flush comes next, from anywhere, so a tick buffered
	// while an undo held the stripe would be written after the undo's
	// own position and beside the flags it cleared - the end position
	// with the flags off, which is the state the stripe exists to make
	// unreachable. Taking it costs one uncontended mutex per five
	// seconds per playing remote session.
	unlock := l.lockPlayed(uc.ID, it.PID)
	defer unlock()
	st, err := l.lib.Playback().State(ctx, model.PID(uc.CatalogPID), it.PID)
	if err != nil || (placeWrite{takenUp: takenUp}).overtaken(it, st) {
		return
	}
	l.lib.Playback().Progress(model.PID(uc.CatalogPID), it.PID, placeAt(it, positionMS))
}

// PlayerCheckpoint persists a remote session's position now (pause,
// stop, the session's end) and emits the play-state event. Nothing is
// written over an item finished somewhere else since takenUp.
func (l *Playback) PlayerCheckpoint(ctx context.Context, userID, pid string, positionMS int64, takenUp time.Time) {
	uc, err := l.Grants.UserCtxByID(ctx, userID)
	if err != nil {
		return
	}
	if _, err := l.checkpoint(ctx, uc, pid, positionMS, placeWrite{reopens: true, takenUp: takenUp}); err != nil {
		l.log.Warn("player checkpoint", "pid", pid, "err", err)
	}
}

// PlayerSetQueue mirrors the active queue into the catalog's per-user
// play queue, so queue state survives WaxDeck itself.
func (l *Playback) PlayerSetQueue(ctx context.Context, userID string, pids []string) {
	uc, err := l.Grants.UserCtxByID(ctx, userID)
	if err != nil {
		return
	}
	catalogPIDs := make([]model.PID, 0, len(pids))
	for _, pid := range pids {
		it, err := l.Grants.getVisibleItem(ctx, uc, pid)
		if err != nil {
			continue
		}
		catalogPIDs = append(catalogPIDs, it.PID)
	}
	if err := l.lib.Playback().SetQueue(ctx, model.PID(uc.CatalogPID), catalogPIDs); err != nil {
		l.log.Warn("player queue mirror", "err", err)
	}
}

// PlayerListen ingests a listen accumulated by a remote session,
// riding the same dedupe-correct path client reports use.
func (l *Playback) PlayerListen(ctx context.Context, userID, pid string, msPlayed int64, startedAt time.Time) {
	uc, err := l.Grants.UserCtxByID(ctx, userID)
	if err != nil {
		return
	}
	sess := ListenSession{
		SessionID: newConnectListenID(),
		PID:       pid,
		StartedAt: startedAt,
		MsPlayed:  msPlayed,
		Client:    "connect",
		// Live, because that is what it is: a session playing now, on a
		// device the server is driving. Which device it was is the
		// client field's to say, and "remote" was neither a source the
		// ingest accepts nor one the contract declares, so every one of
		// these was refused before it reached a row.
		Source: "live",
	}
	if _, err := l.IngestListens(ctx, uc, []ListenSession{sess}); err != nil {
		l.log.Warn("player listen ingest", "pid", pid, "err", err)
	}
}

func newConnectListenID() string {
	return ulid.MustNew(ulid.Timestamp(time.Now()), rand.Reader).String()
}

// leftHeardFloor is how much of an episode or a long track must be heard
// before leaving it moves the listener's place on it.
const leftHeardFloor = 30 * time.Second

// PlayerLeft keeps the place of an item a remote session moved off. A
// track under musicLongTrack has none; a book stands where it stood; an
// episode or a longer track does once leftHeardFloor of it was heard, else
// where it was before, so looking through a queue costs no place. One
// that reached its end is ended, not left: an episode or a book is
// written at its end, which finishes it, and a track has no place there.
// Where the session had written its place already, all it can do is give
// an earlier one back, and not over one written elsewhere since.
func (l *Playback) PlayerLeft(ctx context.Context, userID string, e connect.LeftEntry) {
	uc, err := l.Grants.UserCtxByID(ctx, userID)
	if err != nil {
		return
	}
	it, err := l.Grants.getVisibleItem(ctx, uc, e.PID)
	if err != nil {
		return
	}
	place := e.StoodMS
	switch {
	case it.Kind == model.KindTrack && (e.Ended || !recencyPrimary(it)):
		place = 0
	case e.Ended:
		place = max(place, it.DurationMS)
	case it.Kind != model.KindBook && e.HeardMS < leftHeardFloor.Milliseconds():
		place = e.HadMS
	}
	w := placeWrite{reopens: true, takenUp: e.TakenUp}
	if e.Kept {
		if place == e.StoodMS {
			return
		}
		w.from = &e.StoodMS
	}
	if _, err := l.checkpoint(ctx, uc, e.PID, place, w); err != nil {
		l.log.Warn("player leaving an item", "pid", e.PID, "err", err)
	}
}

// PlayerPlace is where a remote session starts an item it skips onto: the
// listener's place on it, none for a finished item, one at its end, or a
// track under musicLongTrack.
func (l *Playback) PlayerPlace(ctx context.Context, userID, pid string) int64 {
	uc, err := l.Grants.UserCtxByID(ctx, userID)
	if err != nil {
		return 0
	}
	it, err := l.Grants.getVisibleItem(ctx, uc, pid)
	if err != nil || (it.Kind == model.KindTrack && !recencyPrimary(it)) {
		return 0
	}
	st, err := l.lib.Playback().State(ctx, model.PID(uc.CatalogPID), it.PID)
	if err != nil || st == nil || st.Finished || atSpokenEnd(it, st.PositionMS) {
		return 0
	}
	return placeAt(it, st.PositionMS)
}
