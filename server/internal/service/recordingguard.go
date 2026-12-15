package service

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/waxerr"
)

// recordingIDField is a track's recording id.
const recordingIDField = "mbid"

// heldRecordingReason and heldRecordingWords say why a track's recording
// id stayed out of its file: as a file's write-back failure, and as a
// warning.
const (
	heldRecordingReason = "another track in the library holds this recording id, and the next scan would merge the two"
	heldRecordingWords  = "recording id kept out of the file: another track in the library holds it, and the next scan would merge the two"
)

// recordingHolders is the tracks holding each recording id: every
// whole-file track, trashed or not, as a scan joins a file naming an id to
// the track holding it. Written into another track's file, a held id
// would fold that track into its holder on the next read.
type recordingHolders map[string][]model.PID

// readRecordingHolders reads in one query which tracks hold ids.
func readRecordingHolders(ctx context.Context, lib *waxbin.Library, ids []string) (recordingHolders, error) {
	want := map[string]bool{}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			want[id] = true
		}
	}
	if len(want) == 0 {
		return recordingHolders{}, nil
	}
	items, err := lib.Query(ctx, query.New(query.EntityTracks).
		WhereValues("recording_mbid", query.OpIn, query.Values(slices.Sorted(maps.Keys(want)))...).Build(), "")
	if err != nil {
		return nil, err
	}
	out := recordingHolders{}
	for _, it := range items {
		if !it.Virtual {
			out[it.MBID] = append(out[it.MBID], it.PID)
		}
	}
	return out, nil
}

// heldElsewhere reports whether a track other than pid holds id.
func (h recordingHolders) heldElsewhere(pid model.PID, id string) bool {
	return slices.ContainsFunc(h[strings.TrimSpace(id)], func(p model.PID) bool { return p != pid })
}

// recordingHeldElsewhere reports whether a track other than pid holds id.
func recordingHeldElsewhere(ctx context.Context, lib *waxbin.Library, pid model.PID, id string) (bool, error) {
	h, err := readRecordingHolders(ctx, lib, []string{id})
	if err != nil {
		return false, err
	}
	return h.heldElsewhere(pid, id), nil
}

// recordingKeeper decides, edit by edit through one batch, which
// recording ids stay out of the files: one another track holds, or one an
// earlier edit of the batch writes, which would fold the two tracks just
// the same.
type recordingKeeper struct {
	holders recordingHolders
	written map[string]bool
}

// keeps reports whether pid's edit naming id keeps it out of the file,
// counting it written otherwise.
func (k *recordingKeeper) keeps(pid model.PID, id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	if k.written[id] || k.holders.heldElsewhere(pid, id) {
		return true
	}
	if k.written == nil {
		k.written = map[string]bool{}
	}
	k.written[id] = true
	return false
}

// splitHeldRecordingIDs takes out of a write-back batch the recording ids
// to keep out of the files (recordingKeeper), for the catalog alone.
// Neither batch shares a map with the one it came from.
func splitHeldRecordingIDs(ctx context.Context, lib *waxbin.Library, batch []model.ItemFieldEdit) (rest, held []model.ItemFieldEdit, err error) {
	var ids []string
	for _, e := range batch {
		if id, ok := e.Fields[recordingIDField]; ok {
			ids = append(ids, id)
		}
	}
	holders, err := readRecordingHolders(ctx, lib, ids)
	if err != nil {
		return nil, nil, err
	}
	keeper := recordingKeeper{holders: holders}
	rest = make([]model.ItemFieldEdit, 0, len(batch))
	for _, e := range batch {
		fields := maps.Clone(e.Fields)
		if id, ok := fields[recordingIDField]; ok && keeper.keeps(e.ItemPID, id) {
			delete(fields, recordingIDField)
			held = append(held, model.ItemFieldEdit{ItemPID: e.ItemPID, Fields: map[string]string{recordingIDField: id}})
		}
		if len(fields) > 0 {
			rest = append(rest, model.ItemFieldEdit{ItemPID: e.ItemPID, Fields: fields})
		}
	}
	return rest, held, nil
}

// editKeepingRecordingIDs is a write-back edit of items some of which
// (held) keep the recording id out of their files. The files take the edit
// first, with the caller's options, a held item's all but its id, so the
// write-back sees the titles it replaces; then the held ids land in the
// catalog alone, locked, or the next read of their silent files would
// clear them. A held item's locked id refuses the whole edit before
// anything moves (or, skipping locked items, skips that item), as the
// catalog edit would.
func (l *Editor) editKeepingRecordingIDs(ctx context.Context, pids []model.PID, held map[model.PID]*model.ItemView, fields map[string]string, opts waxbin.EditOptions) (*waxbin.BatchEditResult, error) {
	res := &waxbin.BatchEditResult{}
	skipped := map[model.PID]bool{}
	if !opts.Force {
		for _, pid := range pids {
			if held[pid] == nil {
				continue
			}
			prov, err := l.lib.Provenance(ctx, pid)
			if err != nil {
				return nil, err
			}
			if !slices.ContainsFunc(prov, func(p model.FieldProvenance) bool { return p.Field == recordingIDField && p.Locked }) {
				continue
			}
			if !opts.SkipLocked {
				return nil, waxerr.New(waxerr.CodeLocked, "store.EditManyFields", "field is locked (use force to override): "+recordingIDField)
			}
			skipped[pid] = true
			res.Skipped = append(res.Skipped, pid)
		}
	}
	rest := maps.Clone(fields)
	delete(rest, recordingIDField)
	var batch []model.ItemFieldEdit
	var ids []model.ItemFieldEdit
	for _, pid := range pids {
		switch {
		case skipped[pid]:
		case held[pid] == nil:
			batch = append(batch, model.ItemFieldEdit{ItemPID: pid, Fields: fields})
		default:
			if len(rest) > 0 {
				batch = append(batch, model.ItemFieldEdit{ItemPID: pid, Fields: rest})
			}
			ids = append(ids, model.ItemFieldEdit{ItemPID: pid, Fields: map[string]string{recordingIDField: fields[recordingIDField]}})
		}
	}
	edited := map[model.PID]bool{}
	var err error
	if len(batch) > 0 {
		written, werr := l.lib.EditItemsFields(ctx, batch, opts)
		if written == nil {
			return nil, werr
		}
		err = werr
		res.Skipped = append(res.Skipped, written.Skipped...)
		res.WriteBackErrors = written.WriteBackErrors
		for _, pid := range written.Edited {
			edited[pid] = true
		}
		// An item the batch skipped for a lock keeps its id unchanged too.
		ids = slices.DeleteFunc(ids, func(e model.ItemFieldEdit) bool {
			return len(rest) > 0 && !edited[e.ItemPID]
		})
	}
	if len(ids) > 0 {
		catalog := opts
		catalog.WriteBack, catalog.Lock, catalog.Force, catalog.SkipLocked = false, model.LockOn, true, false
		if _, e := l.lib.EditItemsFields(context.WithoutCancel(ctx), ids, catalog); e != nil {
			return nil, e
		}
		for _, e := range ids {
			edited[e.ItemPID] = true
		}
	}
	for _, pid := range pids {
		if edited[pid] {
			res.Edited = append(res.Edited, pid)
		}
	}
	return res, err
}
