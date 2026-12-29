package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/meta"
	"github.com/colespringer/waxbin/model"
)

// leftOf is the album or group an item was on as the approval began. ok is
// false where the snapshot has no word of it.
func (s reviewSnapshot) leftOf(et model.MergeEntity, pid model.PID) (reviewEntityDoc, bool) {
	i := slices.IndexFunc(s.Left, func(d reviewEntityDoc) bool { return d.Type == et && slices.Contains(d.Items, string(pid)) })
	if i < 0 {
		return reviewEntityDoc{}, false
	}
	return s.Left[i], true
}

// approvedOnto reports whether an item is on the album the approval left it on,
// or on one that holds its release.
func (s reviewSnapshot) approvedOnto(it *model.ItemView) bool {
	left := s.Stood
	if len(left) == 0 {
		// Of an attempt that stopped, what it wrote on.
		left = s.Entities
	}
	return it.AlbumPID != "" && (it.AlbumMBID != "" && it.AlbumMBID == s.Release || s.Join != nil && s.Join.Album == string(it.AlbumPID) ||
		slices.ContainsFunc(left, func(d reviewEntityDoc) bool {
			return d.Type == model.MergeAlbum && d.PID == string(it.AlbumPID)
		}))
}

// leaving is which of an undone entry's items the release goes from.
type leaving struct {
	// off is those that come off its album one by one, others being on it, or
	// that a stopped undo or a person took off it with its ids or its other
	// fields in their files, or that the stopped undo gave another's.
	off []model.PID
	// alone is those with its album to themselves, which goes back whole.
	alone []model.PID
}

// planLeaving sorts an undone entry's items by how the release goes from them.
// Those of an album that held it before the decision only get their fields back:
// its id says so and not the album, which an approval of a whole one keeps. One
// that its own names had put there has the release in its file since, or another
// field that its file had not, and comes off for as long as that takes. So does one
// that has the album to itself, which a later approval recorded.
func (l *Ingest) planLeaving(ctx context.Context, snap reviewSnapshot, pids []model.PID) (leaving, error) {
	var out leaving
	var items []*model.ItemView
	var goes []model.PID
	for _, pid := range pids {
		d, ok := snap.leftOf(model.MergeAlbum, pid)
		had := snap.Release != "" && d.Fields["mbid"].Value == snap.Release
		if !ok || had && !d.Shared {
			continue
		}
		it, err := l.lib.Get(ctx, pid)
		if KindOf(classify(err)) == KindNotFound {
			continue
		}
		if err != nil {
			return out, classify(err)
		}
		if it.Kind != model.KindTrack {
			// Made an audiobook since, it is on no album.
			continue
		}
		if had {
			if words, read := d.Files[string(pid)]; read && (words["mbid"] == "" && l.keepsRelease(ctx, snap, it) || l.saysNew(ctx, snap, it)) {
				out.off = append(out.off, pid)
			}
			continue
		}
		items, goes = append(items, it), append(goes, pid)
	}
	for _, it := range items {
		if !snap.madeUp(it.Album) && snap.approvedOnto(it) {
			shared, err := l.othersOn(ctx, model.MergeAlbum, it.AlbumPID, goes)
			if d, _ := snap.leftOf(model.MergeAlbum, it.PID); err == nil && shared && d.PID == string(it.AlbumPID) {
				// The very album they began on: a deleted song of it goes back
				// with them, where one of an album they joined has it still.
				shared, err = l.entityHoldsOthers(ctx, model.MergeAlbum, it.AlbumPID, goes)
				err = classify(err)
			}
			if err != nil {
				return out, err
			}
			if !shared && (it.AlbumMBID != snap.Release || snap.recorded(it.AlbumPID)) {
				out.alone = append(out.alone, it.PID)
				continue
			}
		}
		led, err := l.ledAstray(ctx, snap, it, goes)
		if err != nil {
			return out, err
		}
		if led || snap.madeUp(it.Album) || snap.Join != nil && snap.Join.Album == string(it.AlbumPID) ||
			it.AlbumMBID != "" && it.AlbumMBID == snap.Release || l.keepsRelease(ctx, snap, it) || snap.Undoing && len(l.wordsLost(ctx, snap, nil, it)) > 0 {
			out.off = append(out.off, it.PID)
		}
	}
	return out, nil
}

// ledAstray reports whether the decision's names have a song on an album of another
// release, with others on it, that it was not on: a fold leads them there, and an id
// holds it whatever it is called next.
func (l *Ingest) ledAstray(ctx context.Context, snap reviewSnapshot, it *model.ItemView, pids []model.PID) (bool, error) {
	d, _ := snap.leftOf(model.MergeAlbum, it.PID)
	before, ours := snap.Items[string(it.PID)]["album"]
	if !ours || before == it.Album || it.AlbumMBID == "" || it.AlbumMBID == snap.Release || string(it.AlbumPID) == d.PID {
		return false, nil
	}
	return l.othersOn(ctx, model.MergeAlbum, it.AlbumPID, pids)
}

// recorded reports whether the decision kept what an album held for its undo.
func (s reviewSnapshot) recorded(album model.PID) bool {
	return s.Release == "" || s.Join != nil && s.Join.Album == string(album) || slices.ContainsFunc(s.Entities, func(e reviewEntityDoc) bool {
		return e.Type == model.MergeAlbum && e.PID == string(album)
	})
}

// namesNew reports whether an item's file names an id of its album or group it
// did not before the decision.
func (l *Ingest) namesNew(ctx context.Context, snap reviewSnapshot, it *model.ItemView, et model.MergeEntity) bool {
	d, _ := snap.leftOf(et, it.PID)
	got := l.wordsInFile(ctx, it, et)["mbid"]
	return got != "" && got != d.Files[string(it.PID)]["mbid"]
}

// keepsRelease reports whether an item's file has an id or another field of the
// release that it had not before the decision.
func (l *Ingest) keepsRelease(ctx context.Context, snap reviewSnapshot, it *model.ItemView) bool {
	return l.namesNew(ctx, snap, it, model.MergeAlbum) || l.namesNew(ctx, snap, it, model.MergeReleaseGroup) || l.saysNew(ctx, snap, it)
}

// says reports whether a value is what the release the decision applied says of
// a field of its album.
func (s reviewSnapshot) says(field, v string) bool { return v != "" && s.Says[field] == v }

// saysNew reports whether an item's file says of its album what the decision
// left there and it did not say before.
func (l *Ingest) saysNew(ctx context.Context, snap reviewSnapshot, it *model.ItemView) bool {
	d, _ := snap.leftOf(model.MergeAlbum, it.PID)
	own, read := d.Files[string(it.PID)]
	i := slices.IndexFunc(snap.Stood, func(s reviewEntityDoc) bool {
		return s.Type == model.MergeAlbum && slices.Contains(s.Items, string(it.PID))
	})
	if !read {
		return false
	}
	for field, word := range l.wordsInFile(ctx, it, model.MergeAlbum) {
		if v, ok := model.NormalizeIdentifierField(field, word); ok && field != "mbid" && word != own[field] && (i >= 0 && v == snap.Stood[i].Fields[field].Value || snap.says(field, v)) {
			return true
		}
	}
	return false
}

// comeOff takes one song off the album of the release it was approved to, where
// others stay, and leaves its file saying what it did of its own: by an album
// title only it has, a detach where an id holds it there still, and each id its
// file names yet. Its fields go back after.
func (l *Ingest) comeOff(ctx context.Context, entryID string, snap reviewSnapshot, left []leftEntity, pid model.PID, said *undoWords) error {
	it, err := l.lib.Get(ctx, pid)
	if err != nil {
		return classify(err)
	}
	writeBack, on := l.unitWritable(ctx, []model.PID{pid}), it.AlbumPID
	_, ours := snap.Items[string(pid)]["album"]
	_, given := snap.Given[string(pid)]
	if (ours || given) && !snap.madeUp(it.Album) {
		if it, err = l.retitle(ctx, it, undoTitle(it, false), undoTitleOptions); err != nil {
			return err
		}
	}
	if snap.approvedOnto(it) || snap.madeUp(it.Album) && it.AlbumPID == on && it.AlbumMBID != "" {
		if it, err = l.detach(ctx, it, writeBack); err != nil {
			return err
		}
	}
	if !writeBack {
		return nil
	}
	for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
		if err := l.stripID(ctx, entryID, snap, et, []model.PID{pid}, said); err != nil {
			return err
		}
	}
	return l.ownWords(ctx, snap, left, pid, said)
}

// givenAlbum is an album title a song has that the decision did not give it, as
// its own or by somebody since, with where that came from.
type givenAlbum struct {
	Title    string                 `json:"title"`
	Locked   bool                   `json:"locked,omitempty"`
	Source   model.ProvenanceSource `json:"source,omitempty"`
	Provider string                 `json:"provider,omitempty"`
}

// options are an edit's that gives the title back as it was.
func (g givenAlbum) options(writeBack bool) waxbin.EditOptions {
	return waxbin.EditOptions{Lock: model.LockOf(g.Locked), Force: true, Source: cmp.Or(g.Source, model.SourceTag), Provider: g.Provider, WriteBack: writeBack}
}

// noteGiven keeps in the snapshot the album title of its own of each song that
// shares the album with others, where what the release left in its file has to
// come off, or the files of those that go back together said different things of
// their album: that takes an album it has to itself, so the title goes for a
// while (givenBack). So it does to leave a release group others are in
// (leaveGroup). It reports whether there was one to keep.
func (l *Ingest) noteGiven(ctx context.Context, snap *reviewSnapshot, leaves leaving) (bool, error) {
	kept := false
	for i, pid := range slices.Concat(leaves.off, leaves.alone) {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return kept, classify(err)
		}
		if _, ours := snap.Items[string(pid)]["album"]; ours || it.AlbumPID == "" || snap.madeUp(it.Album) {
			continue
		}
		grouped := false
		if alone := i >= len(leaves.off); alone && l.inGroup(ctx, *snap, it) {
			if grouped, err = l.othersOn(ctx, model.MergeReleaseGroup, it.ReleaseGroupPID, leaves.alone); err != nil {
				return kept, err
			}
		} else if alone && !snap.differ(leaves.alone) {
			if owes, err := l.owesFacts(ctx, *snap, it); err != nil || !owes {
				if err != nil {
					return kept, err
				}
				continue
			}
		}
		if itself, err := l.hasToItself(ctx, model.MergeAlbum, it, []model.PID{pid}); err != nil {
			return kept, err
		} else if itself && !grouped {
			continue
		}
		if _, err := l.giveTitle(ctx, snap, pid); err != nil {
			return kept, err
		}
		kept = true
	}
	return kept, nil
}

// differ reports whether the files of items said different things of their
// albums, but for ids.
func (s reviewSnapshot) differ(items []model.PID) bool {
	return slices.ContainsFunc(releaseFields(model.MergeAlbum), func(field string) bool {
		word := func(pid model.PID) string {
			d, _ := s.leftOf(model.MergeAlbum, pid)
			return d.Files[string(pid)][field]
		}
		return field != "mbid" && slices.ContainsFunc(items, func(pid model.PID) bool { return word(pid) != word(items[0]) })
	})
}

// givenBack gives each song the album title noteGiven kept again.
func (l *Ingest) givenBack(ctx context.Context, snap reviewSnapshot, writeBack bool, said *undoWords) error {
	for _, p := range slices.Sorted(maps.Keys(snap.Given)) {
		pid, g := model.PID(p), snap.Given[p]
		it, err := l.lib.Get(ctx, pid)
		if KindOf(classify(err)) == KindNotFound || err == nil && !snap.madeUp(it.Album) {
			continue
		}
		if err != nil {
			return classify(err)
		}
		if err := l.stopHere("given"); err != nil {
			return err
		}
		w, err := l.tagWarnings(ctx, said.readers, l.lib.EditFields(ctx, pid, map[string]string{"album": g.Title}, g.options(writeBack)))
		said.add(w...)
		if err != nil {
			return err
		}
	}
	return nil
}

// stepAside has each song's file say what it said of its album. One that shares
// the album with others leaves it for a while to say something else than they do.
func (l *Ingest) stepAside(ctx context.Context, snap reviewSnapshot, left []leftEntity, alone []model.PID, said *undoWords) error {
	if !l.unitWritable(ctx, alone) {
		return nil
	}
	for _, pid := range alone {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return classify(err)
		}
		owes, err := l.owesFacts(ctx, snap, it)
		if err != nil {
			return err
		}
		if !owes && len(l.wordsLost(ctx, snap, left, it)) == 0 {
			continue
		}
		itself, err := l.hasToItself(ctx, model.MergeAlbum, it, []model.PID{pid})
		if err != nil {
			return err
		}
		_, ours := snap.Items[string(pid)]["album"]
		if _, given := snap.Given[string(pid)]; !itself && !ours && !given {
			continue
		}
		if !itself {
			if err := l.stepOff(ctx, []model.PID{pid}, it.AlbumPID, undoTitle(it, false)); err != nil {
				return err
			}
		}
		if err := l.ownWords(ctx, snap, left, pid, said); err != nil {
			return err
		}
	}
	return nil
}

// stepOff takes songs together off an album by a title of their own, and by a
// detach where the id of a release group their files name keys the album, which
// then goes by no title.
func (l *Ingest) stepOff(ctx context.Context, pids []model.PID, from model.PID, title string) error {
	if err := l.stopHere("title"); err != nil {
		return err
	}
	batch := make([]model.ItemFieldEdit, len(pids))
	for i, pid := range pids {
		batch[i] = model.ItemFieldEdit{ItemPID: pid, Fields: map[string]string{"album": title}}
	}
	if _, err := l.lib.EditItemsFields(ctx, batch, undoTitleOptions); err != nil {
		return classify(err)
	}
	for _, pid := range pids {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return classify(err)
		}
		if it.AlbumPID == from {
			if _, err := l.detach(ctx, it, l.unitWritable(ctx, []model.PID{pid})); err != nil {
				return err
			}
		}
	}
	return nil
}

// undoTitleOptions are an undo's edit of a title that goes again with the
// fields: in the catalog alone, and still the decision's own.
var undoTitleOptions = waxbin.EditOptions{Lock: model.LockOn, Force: true, Source: model.SourceEnrichment, Provider: reviewMatchProvider}

// stripID takes an id the songs' files name, and did not before the decision,
// off them by way of the album or group they have to themselves: the catalog
// takes none off one file, and does not see one the nightly pass wrote before a
// merge, so one nothing holds is written over it there and cleared.
func (l *Ingest) stripID(ctx context.Context, entryID string, snap reviewSnapshot, et model.MergeEntity, pids []model.PID, said *undoWords) error {
	it, err := l.lib.Get(ctx, pids[0])
	if err != nil {
		return classify(err)
	}
	if !l.namesNew(ctx, snap, it, et) {
		return nil
	}
	alone, err := l.hasToItself(ctx, et, it, pids)
	if err != nil {
		return err
	}
	if !alone && et == model.MergeReleaseGroup && snap.madeUp(it.Album) {
		// A forced rescan since put it back into the group by the file's own
		// id, under this very title.
		if it, err = l.retitle(ctx, it, undoTitle(it, true), undoTitleOptions); err != nil {
			return err
		}
		if alone, err = l.hasToItself(ctx, et, it, pids); err != nil {
			return err
		}
	}
	if !alone {
		said.add(l.fileWord(ctx, said.readers, it, "its file still names the MusicBrainz ids of the release, as the album it is on now has other songs"))
		return nil
	}
	for _, id := range []string{madeUpID(entryID), ""} {
		if err := l.stopHere("strip"); err != nil {
			return err
		}
		if err := l.makeBackEdits(ctx, et, entityOf(it, et), []factEdit{{map[string]string{"mbid": id}, entityEditAs(model.SourceTag, "", false, true)}}, said); err != nil {
			return err
		}
	}
	return nil
}

// hasToItself reports whether the album or group of an item has none but pids.
func (l *Ingest) hasToItself(ctx context.Context, et model.MergeEntity, it *model.ItemView, pids []model.PID) (bool, error) {
	pid := entityOf(it, et)
	if pid == "" {
		return false, nil
	}
	others, err := l.othersOn(ctx, et, pid, pids)
	return !others, err
}

// ownWords has a song's file say of its album what it said before the decision,
// by way of the album it has to itself, and what somebody typed there since. A
// value of its own no edit takes is left out, which is said, so that the
// release's goes all the same. What a try that stopped left it owing of the album
// is settled with it.
func (l *Ingest) ownWords(ctx context.Context, snap reviewSnapshot, left []leftEntity, pid model.PID, said *undoWords) error {
	it, err := l.lib.Get(ctx, pid)
	if err != nil {
		return classify(err)
	}
	if alone, err := l.hasToItself(ctx, model.MergeAlbum, it, []model.PID{pid}); err != nil || !alone {
		return err
	}
	back := map[string]entityFact{}
	for field, own := range l.wordsLost(ctx, snap, left, it) {
		v, ok := model.NormalizeIdentifierField(field, own)
		if !ok {
			said.add(l.fileWord(ctx, said.readers, it, "the "+factWords[field]+" it had before, "+own+", is not one the library can write, so it has none now"))
			v = ""
		}
		back[field] = entityFact{Value: v, Source: model.SourceTag}
	}
	if len(back) > 0 {
		if err := l.stopHere("words"); err != nil {
			return err
		}
		if err := l.putBack(ctx, model.MergeAlbum, it.AlbumPID, back, true, said); err != nil {
			return err
		}
	}
	owed, err := l.owesSince(ctx, snap, it)
	if err != nil {
		return err
	}
	var fields []string
	for _, key := range owed {
		if et, field := owedFact(key); et == model.MergeAlbum && field != "mbid" {
			fields = append(fields, field)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	w, err := l.tagWarnings(ctx, said.readers, l.payOwedFacts(ctx, it, model.MergeAlbum, fields))
	said.add(w...)
	return err
}

// wordsLost is what a song's file said of its album before the decision and does
// not say now, by field, but for what somebody changed there since and what no
// approval of the release wrote: of a song that joined an album, whatever is not
// that album's own word.
func (l *Ingest) wordsLost(ctx context.Context, snap reviewSnapshot, left []leftEntity, it *model.ItemView) map[string]string {
	d, ok := snap.leftOf(model.MergeAlbum, it.PID)
	lost, now := map[string]string{}, l.wordsInFile(ctx, it, model.MergeAlbum)
	if !ok || now == nil {
		return nil
	}
	var joined map[string]reviewFactDoc
	if snap.Join != nil && snap.Join.Album != d.PID {
		stood, _ := snap.stood(model.MergeAlbum, model.PID(snap.Join.Album), nil)
		joined = stood.Fields
	}
	for _, field := range releaseFields(model.MergeAlbum) {
		_, written := meta.EntityFieldTagKey(model.MergeAlbum, field)
		theirs, ok := joined[field]
		stays := slices.ContainsFunc(left, func(e leftEntity) bool {
			return e.et == model.MergeAlbum && (e.since[field] || e.unwritten[field] && (!ok || theirs.Value != now[field]) && !snap.says(field, now[field])) && slices.Contains(e.items, it.PID)
		})
		if own := d.Files[string(it.PID)][field]; written && field != "mbid" && !stays && own != now[field] {
			lost[field] = own
		}
	}
	return lost
}

var factWords = map[string]string{"barcode": "barcode", "label": "label", "catalog_number": "catalog number", "country": "country"}

// fileWord is a sentence on a song, by its file, for those of readers who may
// see it.
func (l *Ingest) fileWord(ctx context.Context, readers decisionReaders, it *model.ItemView, words string) decisionWarning {
	return readers.word(func(reader *UserCtx) string {
		if reader != nil && !reader.Admin {
			if _, ok := l.itemInReach(ctx, reader, it.PID); !ok {
				return ""
			}
		}
		return filepath.Base(string(it.Path)) + ": " + words
	})
}

// inGroup reports whether an item's file names the id of its release group and
// did not before the decision.
func (l *Ingest) inGroup(ctx context.Context, snap reviewSnapshot, it *model.ItemView) bool {
	_, ok := snap.leftOf(model.MergeReleaseGroup, it.PID)
	return ok && l.namesNew(ctx, snap, it, model.MergeReleaseGroup)
}

// leaveGroup takes songs that go back as the album they were out of the release
// group the approval put them in, where other albums are in it and so it keeps
// its id: by a title of their own, together, and the id off their files.
func (l *Ingest) leaveGroup(ctx context.Context, entryID string, snap reviewSnapshot, alone []model.PID, said *undoWords) error {
	byAlbum := map[model.PID][]model.PID{}
	for _, pid := range alone {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return classify(err)
		}
		if l.inGroup(ctx, snap, it) {
			byAlbum[it.AlbumPID] = append(byAlbum[it.AlbumPID], pid)
		}
	}
	for _, album := range slices.Sorted(maps.Keys(byAlbum)) {
		pids := byAlbum[album]
		first, err := l.lib.Get(ctx, pids[0])
		if err != nil {
			return classify(err)
		}
		if !l.unitWritable(ctx, pids) {
			continue
		}
		if err := l.stopHere("title"); err != nil {
			return err
		}
		var batch []model.ItemFieldEdit
		for _, pid := range pids {
			_, ours := snap.Items[string(pid)]["album"]
			if _, given := snap.Given[string(pid)]; ours || given {
				batch = append(batch, model.ItemFieldEdit{ItemPID: pid, Fields: map[string]string{"album": undoTitle(first, false)}})
			}
		}
		if len(batch) == 0 {
			continue
		}
		if _, err := l.lib.EditItemsFields(ctx, batch, undoTitleOptions); err != nil {
			return classify(err)
		}
		// Of two folders they are two albums by now, each in a group of its own.
		on := l.entitiesOf(ctx, model.MergeReleaseGroup, pids)
		for _, group := range slices.Sorted(maps.Keys(on)) {
			if err := l.stripID(ctx, entryID, snap, model.MergeReleaseGroup, on[group], said); err != nil {
				return err
			}
		}
	}
	return nil
}

// forgetFolds forgets the folds into the album the songs were put on that would
// lead them back to it: those the join made and those of the folders they lay
// and lie in. One another song rests on stays: a song of such a folder with no
// id in its file to hold it there. On one an approval made only approved songs
// rest: one taken back before these stayed while these had it, and one that waits
// was led there. It answers the songs that are on the album still, for the end to
// read anew.
func (l *Ingest) forgetFolds(ctx context.Context, entryID string, snap reviewSnapshot, was map[model.MergeEntity][]model.PID, leaves leaving, pids []model.PID) (stranded []*model.ItemView, err error) {
	goes, join := pids, snap.Join
	if join == nil {
		// Another entry's song of its folder can have taken it to an album.
		if goes = leaves.off; len(was[model.MergeAlbum]) == 0 {
			return nil, nil
		}
		join = &reviewJoinDoc{Album: string(was[model.MergeAlbum][0])}
	}
	if len(goes) == 0 {
		return nil, nil
	}
	folds, err := l.Reads.allEntityFolds(ctx, model.MergeAlbum)
	if err != nil {
		return nil, classify(err)
	}
	led := snap.led()
	folds = slices.DeleteFunc(folds, func(f model.EntityFold) bool {
		return string(f.EntityPID) != join.Album || !slices.Contains(led, f.Key) && slices.ContainsFunc(snap.Left, func(d reviewEntityDoc) bool {
			return d.PID == join.Album && slices.Contains(d.Folds, foldName(f.Name, l.foldedFolder(ctx, f)))
		})
	})
	if len(folds) == 0 {
		return nil, nil
	}
	folders := map[string]bool{}
	for _, pid := range goes {
		if at := join.Folders[string(pid)]; at != "" {
			folders[at] = true
		}
		if it, err := l.lib.Get(ctx, pid); err == nil {
			folders[filepath.Dir(string(it.Path))] = true
		}
	}
	resting, err := l.restingOn(ctx, model.PID(join.Album), nil)
	if err != nil {
		return nil, err
	}
	standing := l.standing(entryID, snap.Release)
	var drop []string
	for _, f := range folds {
		at := l.foldedFolder(ctx, f)
		if !slices.Contains(led, f.Key) && !folders[at] {
			continue
		}
		rests, heirs := false, []string{}
		for _, it := range resting[at] {
			// One of these has it still by an earlier approval.
			held, err := standing.has(ctx, it.PID)
			if err != nil {
				return nil, err
			}
			if held {
				heirs = append(heirs, string(it.PID))
			}
			rests = rests || held || !slices.Contains(led, f.Key) && !slices.Contains(goes, it.PID)
		}
		if !rests {
			drop, stranded = append(drop, f.Key), append(stranded, resting[at]...)
		} else if slices.Contains(led, f.Key) {
			if err := l.handOn(ctx, entryID, snap.Release, f.Key, heirs); err != nil {
				return nil, err
			}
		}
	}
	if len(drop) == 0 {
		return nil, nil
	}
	if err := l.stopHere("folds"); err != nil {
		return nil, err
	}
	return stranded, classify(l.lib.UnfoldEntity(ctx, model.MergeAlbum, drop...))
}

// handOn leaves a fold an undone approval made to those whose songs rest on it,
// for the last of them to forget.
func (l *Ingest) handOn(ctx context.Context, entryID, release, key string, heirs []string) error {
	_, err := l.db.RewriteRevertSnapshots(ctx, entryID, heirs, func(raw string) (string, bool) {
		var snap reviewSnapshot
		if json.Unmarshal([]byte(raw), &snap) != nil || snap.Release != release || slices.Contains(snap.led(), key) || !slices.ContainsFunc(heirs, snap.names) {
			return "", false
		}
		snap.Led = append(snap.Led, key)
		return marshalJSON(snap), true
	})
	if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	return nil
}

// readAnew reads a song's file as a scan does, which files the song under what
// it says now. otherwise is for one that is not read.
func (l *Ingest) readAnew(ctx context.Context, it *model.ItemView, otherwise string, said *undoWords) {
	if err := l.Tools.scan(ctx, waxbin.ScanRequest{LibraryPID: it.LibraryPID, SubPath: string(it.Path), Force: true, ReResolve: true}); err != nil {
		l.log.Warn("reading an undone file again", "item", it.PID, "err", err)
		said.add(l.fileWord(ctx, said.readers, it, otherwise))
	}
}

// restingOn is an album's songs that no id in the file holds there, by folder,
// but for those of goes: a fold of such a one is all that does.
func (l *Ingest) restingOn(ctx context.Context, album model.PID, goes []model.PID) (map[string][]*model.ItemView, error) {
	there, err := l.membersOf(ctx, model.MergeAlbum, album)
	if err != nil {
		return nil, classify(err)
	}
	resting := map[string][]*model.ItemView{}
	for _, it := range there {
		if !slices.Contains(goes, it.PID) && l.wordsInFile(ctx, it, model.MergeAlbum)["mbid"] == "" {
			dir := filepath.Dir(string(it.Path))
			resting[dir] = append(resting[dir], it)
		}
	}
	return resting, nil
}

// foldName is a name in a folder, as a fold of an album tells its songs.
func foldName(album, folder string) string { return identity.MatchKey(album) + "\x00" + folder }

// forgetTitles forgets what a join that stopped between its merge and this left:
// the fold of a song's title of its own, which would lead it back under the very
// title that is to take it off.
func (l *Ingest) forgetTitles(ctx context.Context, snap reviewSnapshot, off []model.PID) error {
	if snap.Join == nil || len(off) == 0 {
		return nil
	}
	folds, err := l.Reads.allEntityFolds(ctx, model.MergeAlbum)
	if err != nil {
		return classify(err)
	}
	var drop []string
	for _, f := range folds {
		if snap.madeUp(f.Name) {
			drop = append(drop, f.Key)
		}
	}
	if len(drop) == 0 {
		return nil
	}
	return classify(l.lib.UnfoldEntity(ctx, model.MergeAlbum, drop...))
}

// foldedFolder is the folder an album's fold was made in, "" for none.
func (l *Ingest) foldedFolder(ctx context.Context, f model.EntityFold) string {
	if f.LibraryPID == "" {
		return ""
	}
	lib, err := l.Roots.libraryByPID(ctx, f.LibraryPID)
	if err != nil {
		return ""
	}
	return filepath.Join(string(lib.Root), f.Folder)
}

// giveUpWords empties on each album undone songs came off what nothing but the
// files they came with said of it: a merge of theirs into it takes that over, and a
// rescan fills it in from one read before the album's own values were written.
func (l *Ingest) giveUpWords(ctx context.Context, snap reviewSnapshot, began map[model.PID][]model.PID, pids []model.PID) error {
	albums := slices.Collect(maps.Keys(began))
	for _, d := range snap.Stood {
		albums = append(albums, model.PID(d.PID))
	}
	had := map[string]reviewFactDoc{}
	if snap.Join != nil {
		albums, had = append(albums, model.PID(snap.Join.Album)), snap.Join.Was[string(model.MergeAlbum)]
	}
	slices.Sort(albums)
	for _, album := range slices.Compact(albums) {
		now, err := l.entityFacts(ctx, model.MergeAlbum, album)
		if KindOf(err) == KindNotFound {
			continue
		}
		if err != nil {
			return err
		}
		back := map[string]entityFact{}
		for _, field := range releaseFields(model.MergeAlbum) {
			f := now[field]
			if field == "mbid" || f.empty() || f.Source != model.SourceTag || f.Locked || snap.Join != nil && snap.Join.Album == string(album) && had[field].Value != "" {
				continue
			}
			if slices.ContainsFunc(pids, func(pid model.PID) bool {
				d, _ := snap.leftOf(model.MergeAlbum, pid)
				return d.Files[string(pid)][field] == f.Value
			}) {
				back[field] = entityFact{Source: model.SourceTag}
			}
		}
		if len(back) == 0 {
			continue
		}
		there, err := l.membersOf(ctx, model.MergeAlbum, album)
		if err != nil {
			return classify(err)
		}
		for _, it := range there {
			words := l.wordsInFile(ctx, it, model.MergeAlbum)
			maps.DeleteFunc(back, func(field string, _ entityFact) bool { return words == nil || words[field] != "" })
		}
		if err := l.editUnowed(ctx, model.MergeAlbum, album, back); err != nil {
			return err
		}
	}
	return nil
}

// sayStaying names a song that is on an album of the release still once its
// fields are back, or says how many are: their own names and folder put them
// there, or a fold another song rests on.
func (l *Ingest) sayStaying(ctx context.Context, snap reviewSnapshot, off []model.PID, said *undoWords) {
	stay := map[model.PID][]*model.ItemView{}
	for _, pid := range off {
		if d, _ := snap.leftOf(model.MergeAlbum, pid); snap.Release != "" && d.Files[string(pid)]["mbid"] == snap.Release {
			// Its file had it there before.
			continue
		}
		if it, err := l.lib.Get(ctx, pid); err == nil && snap.Release != "" && it.AlbumMBID == snap.Release {
			stay[it.AlbumPID] = append(stay[it.AlbumPID], it)
		}
	}
	for _, album := range slices.Sorted(maps.Keys(stay)) {
		songs := stay[album]
		if len(songs) == 1 {
			said.add(l.fileWord(ctx, said.readers, songs[0], "it stays on the album, where its own names and folder put it"))
			continue
		}
		said.add(said.readers.word(func(reader *UserCtx) string {
			n := len(songs)
			if reader != nil && !reader.Admin {
				for _, it := range songs {
					if _, ok := l.itemInReach(ctx, reader, it.PID); !ok {
						n--
					}
				}
			}
			if n == 0 {
				return ""
			}
			return fmt.Sprintf("%s: %d of the songs stay on the album, where their own names and folder put them", songs[0].Album, n)
		}))
	}
}

// onRelease is the albums and groups recorded as the decision's release that any
// of items are on.
func (l *Ingest) onRelease(ctx context.Context, snap reviewSnapshot, items []model.PID) map[model.MergeEntity][]model.PID {
	out := map[model.MergeEntity][]model.PID{}
	for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
		for pid := range l.entitiesOf(ctx, et, items) {
			if facts, err := l.entityFacts(ctx, et, pid); err == nil && snap.release(et) != "" && facts["mbid"].Value == snap.release(et) {
				out[et] = append(out[et], pid)
			}
		}
		slices.Sort(out[et])
	}
	return out
}

// giveUpRelease takes the release off each album and group the undone songs were
// in, once nothing holds it there: an approval had recorded it, none that stands
// put any song there to the release, and no file names it. So it is where songs
// approved one by one share an album of their own, or somebody's rip was approved
// and is taken back before the songs that joined it.
func (l *Ingest) giveUpRelease(ctx context.Context, entryID string, snap reviewSnapshot, was map[model.MergeEntity][]model.PID, said *undoWords) error {
	standing := l.standing(entryID, snap.Release)
	// Those that hold it still as well: an undo that stopped took its songs off.
	var holds map[model.MergeEntity][]model.PID
	if err := l.Reads.withHeld(ctx, func(m *heldMap) {
		holds = map[model.MergeEntity][]model.PID{model.MergeAlbum: slices.Clone(m.byRelease[snap.Release]), model.MergeReleaseGroup: slices.Clone(m.byGroupID[snap.Group])}
	}); err != nil {
		return err
	}
	for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
		on := slices.Concat(was[et], holds[et])
		slices.Sort(on)
		for _, pid := range slices.Compact(on) {
			if err := l.giveUp(ctx, snap, et, pid, standing, said); err != nil {
				return err
			}
		}
	}
	return nil
}

// giveUp is [Ingest.giveUpRelease] for one album or group. A group is held by any
// album recorded as a release of it as well.
func (l *Ingest) giveUp(ctx context.Context, snap reviewSnapshot, et model.MergeEntity, pid model.PID, standing *standingSongs, said *undoWords) error {
	facts, err := l.entityFacts(ctx, et, pid)
	if KindOf(err) == KindNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	if id := facts["mbid"]; id.Value == "" || id.Value != snap.release(et) || !id.approvals() || !id.Locked {
		return nil
	}
	songs, err := l.everyoneOn(ctx, et, pid)
	if err != nil {
		return err
	}
	before := map[model.PID]*model.ItemView{}
	for _, it := range songs {
		if et == model.MergeReleaseGroup && it.AlbumMBID != "" || l.wordsInFile(ctx, it, et)["mbid"] == snap.release(et) {
			return nil
		}
		if put, err := standing.has(ctx, it.PID); err != nil || put {
			return err
		}
		before[it.PID] = it
	}
	// What the files say of it themselves is there again, as a scan finds it.
	words := l.fileFacts(ctx, et, pid, songs, approvalEdits{before: before})
	back := map[string]entityFact{}
	for field, f := range facts {
		if !f.approvals() {
			continue
		}
		own := entityFact{Source: model.SourceTag}
		switch w := words[field]; {
		case field == "type":
			own.Value = defaultGroupType
		case field != "mbid" && w.valid:
			own.Value = w.Value
		}
		back[field] = own
	}
	if err := l.stopHere("give up"); err != nil {
		return err
	}
	return l.makeBackEdits(ctx, et, pid, unowedEdits(back), said)
}

// frontsBack gives the albums an approval merged into another the cover each
// had, where the songs that were on it are on one with none again: the last of
// them finds those undone before it there.
func (l *Ingest) frontsBack(ctx context.Context, entryID string, snap reviewSnapshot, said *undoWords) error {
	if snap.Join == nil {
		return nil
	}
	for _, was := range slices.Sorted(maps.Keys(snap.Join.Fronts)) {
		front := snap.Join.Fronts[was]
		i := slices.IndexFunc(snap.Left, func(d reviewEntityDoc) bool { return d.Type == model.MergeAlbum && d.PID == was })
		if i < 0 {
			continue
		}
		for album, items := range l.entitiesOf(ctx, model.MergeAlbum, itemPIDs(snap.Left[i].Items)) {
			now, err := l.albumFront(ctx, album)
			if err != nil {
				return err
			}
			if now.Had || now.Locked || string(album) == snap.Join.Album {
				continue
			}
			data, err := os.ReadFile(l.keptCoverPath(entryID, model.PID(was)))
			if err != nil {
				l.log.Warn("putting back an album's cover: the kept one is unreadable", "album", album, "err", err)
				l.addOf(ctx, said, model.MergeAlbum, album, everyones("the cover it had before could not be read, so it has none of its own"))
				continue
			}
			if err := l.stopHere("front"); err != nil {
				return err
			}
			// The files that have it already are written nothing, and owe nothing.
			err = l.lib.SetEntityArt(ctx, model.ArtAlbum, album, model.ArtRoleFront, data, waxbin.ArtEditOptions{
				Source: front.Source, Provider: front.Provider, SourceURL: front.SourceURL, Format: front.Format,
				Lock: model.LockOf(front.Locked), Force: true, WriteBack: front.InFiles && l.unitWritable(ctx, items),
			})
			if wbe, ok := errors.AsType[*waxbin.WriteBackError](err); ok {
				said.add(l.coverWarnings(ctx, said.readers, l.entityName(ctx, model.MergeAlbum, album), wbe)...)
			} else if err != nil {
				return classify(err)
			}
		}
	}
	return nil
}

// leaveReleaseBehind takes what an approval recorded of a release off an album
// a person's edit files, whole, under the names of another in its folder: the two
// merge, and songs nobody approved would hold the release. An edit that leaves an
// album its names moves none. back puts it there again, for an edit that is refused,
// whoever asked for it being gone too. An error has put it there already.
func (l *Ingest) leaveReleaseBehind(ctx context.Context, pids []model.PID, fields map[string]string, writeBack bool) (back func(), err error) {
	back = func() {}
	if !slices.ContainsFunc([]string{"album", "album_artist", "artist"}, func(f string) bool { _, ok := fields[f]; return ok }) {
		return back, nil
	}
	items, err := l.lib.GetMany(ctx, pids)
	if err != nil {
		return back, classify(err)
	}
	edits := approvalEdits{before: map[model.PID]*model.ItemView{}}
	albums := map[model.PID]string{}
	for _, it := range items {
		edits.order, edits.before[it.PID] = append(edits.order, it.PID), it
		if it.AlbumPID != "" && it.AlbumMBID != "" && renames(it, fields) {
			albums[it.AlbumPID] = it.AlbumMBID
		}
	}
	if len(albums) == 0 {
		return back, nil
	}
	said := &undoWords{readers: decisionReaders{one: true}}
	records := &approvalRecords{l: l, own: &reviewSnapshot{}}
	var undo []func()
	back = func() {
		for _, u := range undo {
			u()
		}
		undo = nil
	}
	defer func() {
		if err != nil {
			back()
		}
	}()
	for _, album := range slices.Sorted(maps.Keys(albums)) {
		first := items[slices.IndexFunc(items, func(it *model.ItemView) bool { return it.AlbumPID == album && renames(it, fields) })]
		if shared, err := l.othersOn(ctx, model.MergeAlbum, album, pids); err != nil {
			return back, err
		} else if shared {
			continue
		}
		if joins, err := l.typedOntoAnother(ctx, first, pids, fields); err != nil {
			return back, err
		} else if !joins {
			continue
		}
		for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
			pid := entityOf(first, et)
			if shared, err := l.othersOn(ctx, et, pid, pids); err != nil {
				return back, err
			} else if shared {
				break
			}
			now, err := l.entityFacts(ctx, et, pid)
			if err != nil {
				return back, err
			}
			was, before := map[string]entityFact{}, map[string]entityFact{}
			for field, f := range now {
				if f.empty() || !f.approvals() {
					continue
				}
				b, _ := records.fact(ctx, edits, albums[album], et, pid, field, f)
				was[field], before[field] = f, entityFact{Value: b.Value, Source: model.SourceTag}
			}
			if len(before) == 0 {
				continue
			}
			undo = append(undo, func() {
				if err := l.putBack(context.WithoutCancel(ctx), et, pid, was, writeBack, said); err != nil {
					l.log.Warn("putting a release back after a refused edit", "entity", et, "pid", pid, "err", err)
				}
			})
			if err := l.putBack(ctx, et, pid, before, writeBack, said); err != nil {
				return back, err
			}
		}
	}
	for _, w := range said.warnings {
		l.log.Info("taking a release off an album somebody gave another's names", "warning", w.said)
	}
	return back, nil
}

// renamed is the album title and artist an edit leaves a song with.
func renamed(it *model.ItemView, fields map[string]string) (album, by string) {
	return reviewSnapshot{Items: map[string]map[string]string{string(it.PID): fields}}.namesBack(it)
}

// renames reports whether an edit gives a song another album title or artist, as
// the catalog compares names.
func renames(it *model.ItemView, fields map[string]string) bool {
	album, by := renamed(it, fields)
	return identity.MatchKey(album) != identity.MatchKey(it.Album) || identity.MatchKey(by) != identity.MatchKey(cmp.Or(it.AlbumArtist, it.Artist))
}

// typedOntoAnother reports whether an edit of an album's songs gives them the
// names of another album in the folder of it.
func (l *Ingest) typedOntoAnother(ctx context.Context, it *model.ItemView, pids []model.PID, fields map[string]string) (bool, error) {
	album, by := renamed(it, fields)
	if identity.MatchKey(album) == "" {
		return false, nil
	}
	named, err := l.onAlbumsNamed(ctx, album)
	return slices.ContainsFunc(named, func(o *model.ItemView) bool {
		return !slices.Contains(pids, o.PID) && o.AlbumPID != it.AlbumPID && filepath.Dir(string(o.Path)) == filepath.Dir(string(it.Path)) &&
			identity.MatchKey(cmp.Or(o.AlbumArtist, o.Artist)) == identity.MatchKey(by)
	}), classify(err)
}

// cameWithAlbum reports whether the album title or album artist a song reads is
// one the album it was approved onto gave it: its other songs state it, after a
// rename of the album too, or an undo that stopped put it there. An artist typed
// with another title is somebody's, whoever it is.
func (l *Ingest) cameWithAlbum(ctx context.Context, snap *reviewSnapshot, it *model.ItemView, field, now string, pids []model.PID) (bool, error) {
	if field == "album" && snap.madeUp(now) {
		return true, nil
	}
	d, ok := snap.leftOf(model.MergeAlbum, it.PID)
	if !ok || snap.Release == "" || d.Fields["mbid"].Value == snap.Release {
		return false, nil
	}
	album := it.AlbumPID
	if snap.Join != nil {
		album = model.PID(snap.Join.Album)
	} else if it.AlbumMBID != snap.Release && !snap.madeUp(it.Album) {
		return false, nil
	}
	items, err := l.membersOf(ctx, model.MergeAlbum, album)
	if err != nil {
		return false, classify(err)
	}
	// An id can hold a song there under a title somebody gave it.
	titled := snap.madeUp(it.Album)
	return slices.ContainsFunc(items, func(o *model.ItemView) bool {
		if slices.Contains(pids, o.PID) || !titled && identity.MatchKey(o.Album) != identity.MatchKey(it.Album) {
			return false
		}
		return field == "album" || identity.MatchKey(o.AlbumArtist) == identity.MatchKey(now)
	}), nil
}
