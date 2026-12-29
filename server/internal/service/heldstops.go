package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"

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

// madeUpID is an id an undo of an entry writes over another for a moment, always
// the same for one entry, so that a stop leaves none that cannot be told.
func madeUpID(entryID string) string {
	of := fmt.Sprintf("%x", sha256.Sum256([]byte(entryID)))
	return madeUpIDs + of[:3] + "-" + of[3:15]
}

// madeUpIDs begins each of them, and none of MusicBrainz's, whose version is
// another.
const madeUpIDs = "77617864-6563-8b00-8"

// takeOffMade takes the id an undo of the entry that stopped had made up off the
// album or group that holds it, and off its files.
func (l *Ingest) takeOffMade(ctx context.Context, entryID string, said *undoWords) error {
	id := madeUpID(entryID)
	var on map[model.MergeEntity][]model.PID
	if err := l.Reads.withHeld(ctx, func(m *heldMap) {
		on = map[model.MergeEntity][]model.PID{model.MergeAlbum: slices.Clone(m.byRelease[id]), model.MergeReleaseGroup: slices.Clone(m.byGroupID[id])}
	}); err != nil {
		return err
	}
	for et, pids := range on {
		for _, pid := range pids {
			if err := l.makeBackEdits(ctx, et, pid, []factEdit{{map[string]string{"mbid": ""}, entityEditAs(model.SourceTag, "", false, true)}}, said); err != nil {
				return err
			}
		}
	}
	return nil
}

// settleHalf ends each edit of an album or group a try stopped in between its two
// goes (unowedEdits): the value is right, and no clean-up pass had put it there.
func (l *Ingest) settleHalf(ctx context.Context, snap reviewSnapshot, pids []model.PID) error {
	for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
		on := slices.Collect(maps.Keys(l.entitiesOf(ctx, et, pids)))
		for _, d := range slices.Concat(snap.Left, snap.Stood, snap.Entities) {
			if d.Type == et && d.PID != "" {
				on = append(on, model.PID(d.PID))
			}
		}
		if snap.Join != nil && et == model.MergeAlbum {
			on = append(on, model.PID(snap.Join.Album))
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
					half[field] = entityFact{Value: f.Value, Source: model.SourceTag, Locked: f.Locked}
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

// owing is what the files of items owe the catalog, for each that owes anything.
func (l *Ingest) owing(ctx context.Context, items []model.PID) map[string][]string {
	owed := map[string][]string{}
	for _, pid := range items {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			continue
		}
		if drift, err := l.itemWriteDrift(ctx, it); err == nil && len(drift.owed) > 0 {
			owed[string(pid)] = drift.owed
		}
	}
	return owed
}

// settleMadeUp finishes the undos a stop left songs under a title of the server's
// own by, or an album or group under such an id, and takes back such an approval.
func (l *Ingest) settleMadeUp(ctx context.Context) {
	songs, err := l.madeUp(ctx)
	if err != nil {
		l.log.Warn("looking for what a stopped decision left", "err", err)
		return
	}
	if len(songs) == 0 {
		return
	}
	ids, err := l.db.EntriesOver(ctx, songs)
	if err != nil {
		l.log.Warn("looking for a stopped decision", "err", err)
		return
	}
	for _, id := range ids {
		if err := l.settleStopped(ctx, id); err != nil {
			l.log.Warn("finishing what a stopped decision left", "entry", id, "err", err)
		}
	}
}

// madeUp is the songs an undo or an approval has under a title of its own, and
// those of an album or group it has under an id.
func (l *Ingest) madeUp(ctx context.Context) ([]string, error) {
	titled, err := l.lib.Query(ctx, visibleItems().Where("album", query.OpContains, singleAlbumSuffix+" ").Build(), "")
	if err != nil {
		return nil, classify(err)
	}
	var songs []string
	for _, it := range titled {
		if madeUpTitle.MatchString(it.Album) {
			songs = append(songs, string(it.PID))
		}
	}
	on := map[model.MergeEntity][]model.PID{}
	err = l.Reads.withHeld(ctx, func(m *heldMap) {
		for et, held := range map[model.MergeEntity]map[string][]model.PID{model.MergeAlbum: m.byRelease, model.MergeReleaseGroup: m.byGroupID} {
			for id, pids := range held {
				if strings.HasPrefix(id, madeUpIDs) {
					on[et] = append(on[et], pids...)
				}
			}
		}
	})
	for et, pids := range on {
		for _, pid := range pids {
			there, err := l.membersOf(ctx, et, pid)
			if err != nil {
				return nil, classify(err)
			}
			for _, it := range there {
				songs = append(songs, string(it.PID))
			}
		}
	}
	return songs, err
}

// settleStopped finishes the undo of an entry that began to write, or takes back
// what a decision that stopped wrote on one that waits.
func (l *Ingest) settleStopped(ctx context.Context, id string) error {
	release, ok := l.claimEntry(id)
	if !ok {
		return errEntryBusy()
	}
	defer release()
	e, err := l.db.ReviewEntryByID(ctx, id)
	if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	var snap reviewSnapshot
	if json.Unmarshal([]byte(e.Snapshot), &snap) != nil || e.Status != reviewPending && !snap.Undoing {
		return nil
	}
	if e.Status != reviewPending {
		_, err := l.revertEntry(ctx, &e, nil)
		return err
	}
	free, err := l.holdTracks(ctx, id, snap.tracks(), nil)
	if err != nil {
		return err
	}
	defer free()
	return l.undoFailedApply(ctx, &e, &undoWords{readers: decisionReaders{one: true}})
}

// owesSince is what a song's file owes the catalog that it did not before the
// decision or its undo began.
func (l *Ingest) owesSince(ctx context.Context, snap reviewSnapshot, it *model.ItemView) ([]string, error) {
	drift, err := l.itemWriteDrift(ctx, it)
	return slices.DeleteFunc(drift.owed, func(key string) bool { return slices.Contains(snap.Owed[string(it.PID)], key) }), err
}

// owesFacts reports whether a try that stopped left a song's file owing a field of
// its album but the id. Nothing but a write of all of the album's files pays that,
// or the song's leaving it.
func (l *Ingest) owesFacts(ctx context.Context, snap reviewSnapshot, it *model.ItemView) (bool, error) {
	owed, err := l.owesSince(ctx, snap, it)
	return slices.ContainsFunc(owed, func(key string) bool {
		et, field := owedFact(key)
		return et == model.MergeAlbum && field != "mbid"
	}), err
}

// payStopped writes into the files of items what a try that stopped between the
// catalog and them left owing, but for what they owed before it. What the album or
// group holds goes into no file of others' songs, nor over what one of these says
// by right: its own word, once undone.
func (l *Ingest) payStopped(ctx context.Context, snap reviewSnapshot, items []model.PID, undone bool, said *undoWords) error {
	for _, pid := range items {
		it, err := l.lib.Get(ctx, pid)
		if KindOf(classify(err)) == KindNotFound || err == nil && len(it.Path) == 0 {
			continue
		}
		if err != nil {
			return classify(err)
		}
		owed, err := l.owesSince(ctx, snap, it)
		if err != nil {
			return err
		}
		pay := []string{}
		for _, key := range owed {
			et, field := owedFact(key)
			if on := entityOf(it, et); field != "" && on != "" {
				facts, err := l.entityFacts(ctx, et, on)
				if err != nil {
					return err
				}
				if others, err := l.othersOn(ctx, et, on, items); err != nil {
					return err
				} else if others && (field != "mbid" || facts[field].Value != "") {
					continue
				}
				if undone && field != "mbid" && slices.ContainsFunc(items, func(pid model.PID) bool {
					o, err := l.lib.Get(ctx, pid)
					return err == nil && entityOf(o, et) == on && l.saysOtherwise(ctx, snap, o, et, field, facts[field].Value)
				}) {
					continue
				}
			}
			pay = append(pay, key)
		}
		if len(pay) == 0 {
			continue
		}
		w, err := l.tagWarnings(ctx, said.readers, l.payWriteDrift(ctx, it, writeDrift{owed: pay}))
		said.add(w...)
		if err != nil {
			return err
		}
	}
	return nil
}

// saysOtherwise reports whether a song's file says of a field of its album or group
// what it said before the decision, and that is not v.
func (l *Ingest) saysOtherwise(ctx context.Context, snap reviewSnapshot, it *model.ItemView, et model.MergeEntity, field, v string) bool {
	d, _ := snap.leftOf(et, it.PID)
	own, read := d.Files[string(it.PID)]
	if as, ok := model.NormalizeIdentifierField(field, own[field]); !read || ok && as == v {
		return false
	}
	return l.wordsInFile(ctx, it, et)[field] == own[field]
}

// madeUp reports whether an album title is one undoTitle gave a song of the entry,
// which others of it can share.
func (s reviewSnapshot) madeUp(album string) bool {
	return underUndoTitles(itemPIDs(s.tracks()), album)
}

// madeUpTitle is how every one of them ends.
var madeUpTitle = regexp.MustCompile(regexp.QuoteMeta(singleAlbumSuffix) + ` [0-9A-HJKMNP-TV-Z]{6}( 2)?$`)

// underUndoTitles reports whether a name is one undoTitle gave any of items.
func underUndoTitles(items []model.PID, name string) bool {
	return slices.ContainsFunc(items, func(pid model.PID) bool { return underUndoTitle(pid, name) })
}
