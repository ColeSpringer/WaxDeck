package service

import (
	"cmp"
	"context"
	"maps"
	"path/filepath"
	"slices"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// backTogether makes one again of an album that a merge kept together, by a
// person or an earlier approval, where its songs are on several now: what led
// some of them there went with the approval's own merge.
func (l *Ingest) backTogether(ctx context.Context, snap reviewSnapshot, pids []model.PID) error {
	for _, d := range snap.Left {
		if d.Type != model.MergeAlbum || len(d.Folds) == 0 {
			continue
		}
		var into model.PID
		var led []model.PID
		on := l.entitiesOf(ctx, d.Type, itemPIDs(d.Items))
		for _, album := range slices.Sorted(maps.Keys(on)) {
			it, err := l.lib.Get(ctx, on[album][0])
			if err != nil {
				return classify(err)
			}
			if alone, err := l.hasToItself(ctx, d.Type, it, pids); err != nil {
				return err
			} else if !alone {
				continue
			}
			if slices.Contains(d.Folds, foldName(it.Album, filepath.Dir(string(it.Path)))) {
				led = append(led, album)
			} else if into == "" {
				into = album
			}
		}
		for _, from := range led {
			if into == "" {
				into = from
				continue
			}
			folds, err := l.mergeBack(ctx, d.Type, into, from)
			if err == nil {
				err = l.forgetLed(ctx, into, folds)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// backOnto puts songs that came off an album of another release, with others on
// it still, back on that one: their names may have put them there, and where the
// id in the file alone had held them they do not. It answers what is left to do
// once their files have their ids again: forget the folds, which are to hold only
// one whose file could not have it.
func (l *Ingest) backOnto(ctx context.Context, snap reviewSnapshot, off []model.PID) (settle func() error, err error) {
	var after []func() error
	settle = func() error {
		for _, do := range after {
			if err := do(); err != nil {
				return err
			}
		}
		return nil
	}
	for _, pid := range off {
		d, _ := snap.leftOf(model.MergeAlbum, pid)
		id := d.Fields["mbid"].Value
		if words, read := d.Files[string(pid)]; !d.Shared || id == "" || read && words["mbid"] != id {
			continue
		}
		was, err := l.lib.EntityByPID(ctx, entityKindOf(model.MergeAlbum), model.PID(d.PID))
		if KindOf(classify(err)) == KindNotFound || err == nil && idOf(was.MBID) != id {
			continue
		}
		if err != nil {
			return settle, classify(err)
		}
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return settle, classify(err)
		}
		if it.AlbumPID == was.PID || it.AlbumPID == "" {
			continue
		}
		if alone, err := l.hasToItself(ctx, model.MergeAlbum, it, off); err != nil {
			return settle, err
		} else if !alone {
			continue
		}
		folds, err := l.mergeBack(ctx, model.MergeAlbum, was.PID, it.AlbumPID)
		if err != nil {
			return settle, err
		}
		after = append(after, func() error { return l.unfoldNamed(ctx, model.MergeAlbum, []model.PID{pid}, id, folds) })
	}
	return settle, nil
}

// mergeBack merges an album or group an undo made into the one its songs came
// from, which keeps what it held as it held it. It answers the folds of it.
func (l *Ingest) mergeBack(ctx context.Context, et model.MergeEntity, into, from model.PID) ([]string, error) {
	was, err := l.entityFacts(ctx, et, into)
	if err != nil {
		return nil, err
	}
	// A merge locks what either had locked. Ahead of it, as a retry would find
	// no word of how the one that stays had it.
	free, err := l.entityFacts(ctx, et, from)
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(free, func(field string, f entityFact) bool { return !f.Locked || was[field].Locked })
	for field, f := range free {
		f.Locked = false
		free[field] = f
	}
	for _, e := range unowedEdits(free) {
		if _, err := l.lib.EditEntity(ctx, et, from, e.fields, e.opts); err != nil {
			return nil, classify(err)
		}
	}
	if err := l.stopHere("merge back"); err != nil {
		return nil, err
	}
	rep, err := l.lib.Merge(ctx, et, into, from)
	if err != nil {
		return nil, classify(err)
	}
	return rep.Folds, l.keepRows(ctx, et, into, was)
}

// unfoldNamed forgets the folds of a merge where an id in the songs' files holds
// them on the album or group.
func (l *Ingest) unfoldNamed(ctx context.Context, et model.MergeEntity, items []model.PID, id string, folds []string) error {
	if len(folds) == 0 {
		return nil
	}
	for _, pid := range items {
		if it, err := l.lib.Get(ctx, pid); err != nil || l.wordsInFile(ctx, it, et)["mbid"] != id {
			return classify(err)
		}
	}
	return classify(l.lib.UnfoldEntity(ctx, et, folds...))
}

// holding is where songs that go back to an id another album or group has by now
// belong, "" for nowhere: the group that has it, or an album of their library
// that others of them are on, or that a rescan would put them on, every file there
// naming it as theirs did, or that they shared before by an id or a fold, whatever
// its own files name.
func (l *Ingest) holding(ctx context.Context, e leftEntity, id string, song model.PID) (model.PID, error) {
	if e.et == model.MergeReleaseGroup {
		return l.groupHolding(ctx, id)
	}
	it, err := l.lib.Get(ctx, song)
	if err != nil {
		return "", classify(err)
	}
	album, err := l.Reads.albumHolding(ctx, it.LibraryPID, id)
	if err != nil || album == "" {
		return "", err
	}
	members, err := l.membersOf(ctx, e.et, album)
	if err != nil {
		return "", classify(err)
	}
	was := e.doc.Shared && string(album) == e.doc.PID && (e.files[string(song)]["mbid"] == id || !e.doc.ByNames)
	theirs := was || slices.ContainsFunc(members, func(it *model.ItemView) bool { return slices.Contains(e.doc.Items, string(it.PID)) })
	named := e.files[string(song)]["mbid"] == id && !slices.ContainsFunc(members, func(it *model.ItemView) bool { return l.wordsInFile(ctx, it, e.et)["mbid"] != id })
	if !theirs && !named {
		return "", nil
	}
	return album, nil
}

// parting is songs of one release that go back to it from an album or a group
// their names share with others: on one of a title of their own for a while,
// where its ids go into their files.
type parting struct {
	items []model.PID
	// title is the album title each has.
	title map[model.PID]givenAlbum
}

// ownIDs is the ids of its album and group a song has of its own, "" for none.
type ownIDs struct{ album, group string }

// ownIDs is what a song's file named before the decision, or names still where
// that never took the song off its album.
func (l *Ingest) ownIDs(ctx context.Context, snap reviewSnapshot, it *model.ItemView) ownIDs {
	named := func(et model.MergeEntity) string {
		d, ok := snap.leftOf(et, it.PID)
		if !ok {
			return l.wordsInFile(ctx, it, et)["mbid"]
		}
		if id := d.Fields["mbid"].Value; id != "" && d.Files[string(it.PID)]["mbid"] == id {
			return id
		}
		return ""
	}
	return ownIDs{named(model.MergeAlbum), named(model.MergeReleaseGroup)}
}

// partReleases takes apart songs whose files named a release or a group of their
// own from the others on the album or in the group they are back in, which have
// another or none: names and folder cannot tell those apart, only the ids their
// files get back (rejoin).
func (l *Ingest) partReleases(ctx context.Context, entry *wdb.ReviewEntry, snap *reviewSnapshot, pids []model.PID) ([]parting, error) {
	on, idsOf, units := map[model.PID]*model.ItemView{}, map[model.PID]ownIDs{}, map[ownIDs][]model.PID{}
	var order []ownIDs
	var stay []model.PID
	for _, pid := range pids {
		it, err := l.lib.Get(ctx, pid)
		if KindOf(classify(err)) == KindNotFound || err == nil && (it.AlbumPID == "" || !hasCopy(it)) {
			continue
		}
		if err != nil {
			return nil, classify(err)
		}
		if !l.unitWritable(ctx, []model.PID{pid}) {
			continue
		}
		ids := l.ownIDs(ctx, *snap, it)
		on[pid], idsOf[pid] = it, ids
		if _, left := snap.leftOf(model.MergeAlbum, pid); !left {
			// A decision that stopped never took it off its album.
			stay = append(stay, pid)
			continue
		}
		if units[ids] == nil {
			order = append(order, ids)
		}
		units[ids] = append(units[ids], pid)
	}
	// Those of no release stay, else the first.
	slices.SortStableFunc(order, func(a, b ownIDs) int {
		return cmp.Or(cmp.Compare(min(len(a.album), 1), min(len(b.album), 1)), cmp.Compare(min(len(a.group), 1), min(len(b.group), 1)))
	})
	var out []parting
	for _, ids := range order {
		parts := false
		for _, pid := range units[ids] {
			for _, e := range []struct {
				et model.MergeEntity
				id string
				of func(ownIDs) string
			}{{model.MergeAlbum, ids.album, func(o ownIDs) string { return o.album }}, {model.MergeReleaseGroup, ids.group, func(o ownIDs) string { return o.group }}} {
				at := entityOf(on[pid], e.et)
				parts = parts || slices.ContainsFunc(stay, func(o model.PID) bool { return entityOf(on[o], e.et) == at && e.of(idsOf[o]) != e.id })
				if e.id == "" || parts {
					continue
				}
				others, err := l.othersOn(ctx, e.et, at, pids)
				if err != nil {
					return nil, err
				}
				if others {
					facts, err := l.entityFacts(ctx, e.et, at)
					if err != nil {
						return nil, err
					}
					parts = facts["mbid"].Value != e.id
				}
			}
		}
		if ids == (ownIDs{}) || !parts {
			stay = append(stay, units[ids]...)
			continue
		}
		p := parting{items: units[ids], title: map[model.PID]givenAlbum{}}
		for _, pid := range p.items {
			own, err := l.giveTitle(ctx, snap, pid)
			if err != nil {
				return nil, err
			}
			p.title[pid] = own
		}
		// For the next try, should this one stop.
		if err := l.keepUndo(ctx, entry, *snap); err != nil {
			return nil, err
		}
		title := undoTitle(on[p.items[0]], false)
		from := l.entitiesOf(ctx, model.MergeAlbum, p.items)
		for _, album := range slices.Sorted(maps.Keys(from)) {
			if err := l.stepOff(ctx, from[album], album, title); err != nil {
				return nil, err
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// regroup takes an album approved songs have to themselves out of a release group
// that is recorded as another and has others in it. Their names lead to an album
// other songs of them left empty, which stays in the catalog for a while and goes
// along where its group is given another's name. Under a title of its own the album
// leaves it, and under theirs again it is in the group of that.
func (l *Ingest) regroup(ctx context.Context, entry *wdb.ReviewEntry, edits approvalEdits, snap *reviewSnapshot) error {
	albums := l.entitiesOf(ctx, model.MergeAlbum, edits.order)
	for _, album := range slices.Sorted(maps.Keys(albums)) {
		items := albums[album]
		it, err := l.lib.Get(ctx, items[0])
		if err != nil {
			return classify(err)
		}
		if it.ReleaseGroupMBID == "" || it.ReleaseGroupMBID == snap.Group ||
			identity.MatchKey(l.entityName(ctx, model.MergeReleaseGroup, it.ReleaseGroupPID)) == identity.MatchKey(it.Album) {
			continue
		}
		if itself, err := l.hasToItself(ctx, model.MergeAlbum, it, items); err != nil || !itself {
			if err != nil {
				return err
			}
			continue
		}
		if others, err := l.othersOn(ctx, model.MergeReleaseGroup, it.ReleaseGroupPID, edits.moved()); err != nil || !others {
			if err != nil {
				return err
			}
			continue
		}
		// The files say theirs already, which a write settles.
		title, back, writeBack := undoTitle(it, false), map[waxbin.EditOptions][]model.ItemFieldEdit{}, l.unitWritable(ctx, items)
		for _, pid := range items {
			own, err := l.giveTitle(ctx, snap, pid)
			if err != nil {
				return err
			}
			o := own.options(writeBack)
			back[o] = append(back[o], model.ItemFieldEdit{ItemPID: pid, Fields: map[string]string{"album": own.Title}})
		}
		if err := l.recordApplying(ctx, entry, *snap); err != nil {
			return &Error{Kind: KindInternal, Err: err}
		}
		if err := l.stepOff(ctx, items, album, title); err != nil {
			return err
		}
		for o, batch := range back {
			if res, err := l.lib.EditItemsFields(ctx, batch, o); err != nil && (res == nil || len(res.Edited) == 0) {
				return classify(err)
			}
		}
	}
	return nil
}

// giveTitle keeps in the snapshot the album title a song has that no field of it
// gives back, ahead of one of the server's own, and answers the title as it is.
func (l *Ingest) giveTitle(ctx context.Context, snap *reviewSnapshot, pid model.PID) (givenAlbum, error) {
	it, err := l.lib.Get(ctx, pid)
	if err != nil {
		return givenAlbum{}, classify(err)
	}
	rows, err := l.itemRowsOf(ctx, pid)
	if err != nil {
		return givenAlbum{}, err
	}
	r := rows.rows["album"]
	own := givenAlbum{Title: it.Album, Locked: rows.held["album"], Source: r.Source, Provider: r.Provider}
	if _, ours := snap.Items[string(pid)]["album"]; !ours {
		if snap.Given == nil {
			snap.Given = map[string]givenAlbum{}
		}
		snap.Given[string(pid)] = own
	}
	return own, nil
}

// giveNothing empties the albums and groups of songs that go back to a release of their own
// by way of an album their names share with others (partReleases), which would
// take over what theirs holds. Their files say it, and putBackLeft puts it back.
func (l *Ingest) giveNothing(ctx context.Context, snap reviewSnapshot, pids []model.PID, joining map[model.PID]bool) error {
	var goes []model.PID
	for _, pid := range pids {
		it, err := l.lib.Get(ctx, pid)
		if err != nil || !joining[pid] || l.ownIDs(ctx, snap, it) == (ownIDs{}) {
			continue
		}
		if album, by := snap.namesBack(it); renames(it, map[string]string{"album": album, "album_artist": by}) {
			goes = append(goes, pid)
		}
	}
	for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
		for pid, items := range l.entitiesOf(ctx, et, goes) {
			if others, err := l.othersOn(ctx, et, pid, items); err != nil {
				return err
			} else if others {
				continue
			}
			if err := l.empty(ctx, et, pid); err != nil {
				return err
			}
		}
	}
	return nil
}

// empty takes off an album or group, in the catalog alone, all another could take
// over from it.
func (l *Ingest) empty(ctx context.Context, et model.MergeEntity, pid model.PID) error {
	facts, err := l.entityFacts(ctx, et, pid)
	if err != nil {
		return err
	}
	bare := map[string]entityFact{}
	for field, f := range facts {
		if !f.empty() && field != "type" {
			bare[field] = entityFact{Source: model.SourceTag}
		}
	}
	return l.editUnowed(ctx, et, pid, bare)
}

// rejoin gives the songs partReleases took apart their album title again. That
// has them on the album their names share with others, so each file is read again,
// whose ids make the album and group it is of, by the names it says. The one the
// songs had for the while gives up what it holds first, which the others' would
// take over, and the one made has it again.
func (l *Ingest) rejoin(ctx context.Context, parts []parting, said *undoWords) error {
	for _, p := range parts {
		var had []leftEntity
		for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
			own := l.entitiesOf(ctx, et, p.items)
			for _, pid := range slices.Sorted(maps.Keys(own)) {
				if others, err := l.othersOn(ctx, et, pid, p.items); err != nil {
					return err
				} else if others {
					// One of the library's that has their id.
					continue
				}
				facts, err := l.entityFacts(ctx, et, pid)
				if err != nil {
					return err
				}
				had = append(had, leftEntity{et: et, was: pid, items: own[pid], facts: facts})
			}
		}
		if err := l.stopHere("rejoin"); err != nil {
			return err
		}
		for _, e := range had {
			if err := l.empty(ctx, e.et, e.was); err != nil {
				return err
			}
		}
		for _, pid := range p.items {
			own := p.title[pid]
			w, err := l.tagWarnings(ctx, said.readers, l.lib.EditFields(ctx, pid, map[string]string{"album": own.Title}, own.options(l.unitWritable(ctx, []model.PID{pid}))))
			said.add(w...)
			if err != nil {
				return err
			}
		}
		for _, pid := range p.items {
			it, err := l.lib.Get(ctx, pid)
			if err != nil {
				return classify(err)
			}
			l.readAnew(ctx, it, "it goes back to the album of its own release once the library's files are read again", said)
		}
		for _, e := range had {
			for pid := range l.entitiesOf(ctx, e.et, e.items) {
				if others, err := l.othersOn(ctx, e.et, pid, e.items); err != nil {
					return err
				} else if others {
					continue
				}
				now, err := l.entityFacts(ctx, e.et, pid)
				if err != nil {
					return err
				}
				back := map[string]entityFact{}
				for field, f := range e.facts {
					if f != now[field] {
						back[field] = f
					}
				}
				if err := l.editUnowed(ctx, e.et, pid, back); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// editUnowed makes unowedEdits of facts. An id that goes can take the album or
// group along into another of its names.
func (l *Ingest) editUnowed(ctx context.Context, et model.MergeEntity, pid model.PID, facts map[string]entityFact) error {
	for _, e := range unowedEdits(facts) {
		_, err := l.lib.EditEntity(ctx, et, pid, e.fields, e.opts)
		if KindOf(classify(err)) == KindNotFound {
			return nil
		}
		if err != nil {
			return classify(err)
		}
	}
	return nil
}

// nameGroups gives each release group of items that is called by a title an undo
// gave one of them the title its albums have, which an edit of them all does.
func (l *Ingest) nameGroups(ctx context.Context, items []model.PID) error {
	for group, own := range l.entitiesOf(ctx, model.MergeReleaseGroup, items) {
		if group == "" || !underUndoTitles(items, l.entityName(ctx, model.MergeReleaseGroup, group)) {
			continue
		}
		songs, err := l.everyoneOn(ctx, model.MergeReleaseGroup, group)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(songs, func(it *model.ItemView) bool {
			return !slices.Contains(own, it.PID) || it.Album != songs[0].Album || underUndoTitle(it.PID, it.Album)
		}) {
			continue
		}
		by := map[waxbin.EditOptions][]model.ItemFieldEdit{}
		var all []model.ItemFieldEdit
		var opts waxbin.EditOptions
		for _, it := range songs {
			rows, err := l.itemRowsOf(ctx, it.PID)
			if err != nil {
				return err
			}
			r := rows.rows["album"]
			opts = waxbin.EditOptions{Lock: model.LockUnchanged, Force: true, Source: cmp.Or(r.Source, model.SourceTag), Provider: r.Provider}
			e := model.ItemFieldEdit{ItemPID: it.PID, Fields: map[string]string{"album": it.Album}}
			by[opts], all = append(by[opts], e), append(all, e)
		}
		if _, err := l.lib.EditItemsFields(ctx, all, opts); err != nil {
			return classify(err)
		}
		// The others have where theirs came from again.
		delete(by, opts)
		for o, batch := range by {
			if _, err := l.lib.EditItemsFields(ctx, batch, o); err != nil {
				return classify(err)
			}
		}
	}
	return nil
}

// groupHolding is the release group that holds an id, "" for none.
func (l *Ingest) groupHolding(ctx context.Context, id string) (model.PID, error) {
	var group model.PID
	err := l.Reads.withHeld(ctx, func(m *heldMap) {
		if pids := m.byGroupID[id]; len(pids) > 0 {
			group = pids[0]
		}
	})
	return group, err
}
