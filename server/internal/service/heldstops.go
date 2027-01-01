package service

import (
	"context"
	"maps"
	"slices"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// keepUndo stores what an undo works from as it knows it now, for the next try
// should this one stop.
func (l *Ingest) keepUndo(ctx context.Context, entry *wdb.ReviewEntry, snap reviewSnapshot) error {
	var err error
	if entry.Status == reviewPending {
		err = l.recordApplying(ctx, entry, snap)
	} else {
		e := *entry
		e.Snapshot = marshalJSON(snap)
		err = l.db.UpdateReviewEntry(ctx, e)
	}
	if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	return nil
}

// readAnew reads the files of items again that changed since they were read, as one
// did that a stop left written with nothing of it in the catalog.
func (l *Ingest) readAnew(ctx context.Context, items []model.PID) {
	for _, pid := range items {
		it, err := l.lib.Get(ctx, pid)
		if err != nil || len(it.Path) == 0 {
			continue
		}
		if err := l.Tools.scan(ctx, waxbin.ScanRequest{LibraryPID: it.LibraryPID, SubPath: string(it.Path)}); err != nil {
			l.log.Warn("reading a file a stopped decision wrote", "item", pid, "err", err)
		}
	}
}

// settleHalf ends each edit of an album's or group's id a try stopped in between its
// two goes (unowedEdits): the id is right, and no clean-up pass had put it there.
func (l *Ingest) settleHalf(ctx context.Context, snap reviewSnapshot, pids []model.PID) error {
	for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
		on := slices.Collect(maps.Keys(l.entitiesOf(ctx, et, pids)))
		for _, d := range slices.Concat(snap.Left, snap.Stood, snap.Entities) {
			if d.Type == et && d.PID != "" {
				on = append(on, model.PID(d.PID))
			}
		}
		if snap.Join != "" && et == model.MergeAlbum {
			on = append(on, model.PID(snap.Join))
		}
		slices.Sort(on)
		for _, pid := range slices.Compact(on) {
			facts, err := l.entityFacts(ctx, et, pid)
			if KindOf(err) == KindNotFound {
				continue
			}
			if err != nil {
				return err
			}
			half := map[string]entityFact{}
			for field, f := range facts {
				if f.Source == model.SourceNormalize {
					half[field] = entityFact{Value: f.Value, Source: model.SourceTag, Locked: f.Locked, lockedBy: f.lockedBy}
				}
			}
			for _, e := range factEdits(half, false) {
				if _, err := l.lib.EditEntity(ctx, et, pid, e.fields, e.opts); err != nil {
					return classify(err)
				}
			}
		}
	}
	return nil
}
