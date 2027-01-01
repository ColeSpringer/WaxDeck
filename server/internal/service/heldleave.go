package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/meta"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/waxerr"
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

// leaving is an undone entry's songs that the release goes from, and of those the
// ones that come off an album others stay on. Those of an album that held it before
// the decision only get their fields back: its id says so and not the album, which an
// approval of a whole one keeps. One that its own names had put there comes off where
// its file has the release since, or another field it had not.
func (l *Ingest) leaving(ctx context.Context, snap reviewSnapshot, pids []model.PID) (leaves, off []model.PID, err error) {
	var items []*model.ItemView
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
			return nil, nil, classify(err)
		}
		if it.Kind != model.KindTrack {
			// Made an audiobook since, it is on no album.
			continue
		}
		if words, read := d.Files[string(pid)]; had && (!read || (words["mbid"] != "" || !l.keepsRelease(ctx, snap, it)) && !l.saysNew(ctx, snap, it)) {
			continue
		}
		items, leaves = append(items, it), append(leaves, pid)
	}
	for _, it := range items {
		others := false
		if it.AlbumPID != "" {
			if others, err = l.othersOn(ctx, model.MergeAlbum, it.AlbumPID, leaves); err != nil {
				return nil, nil, err
			}
		}
		if others {
			off = append(off, it.PID)
		}
	}
	return leaves, off, nil
}

// ownRelease is the id of a release that a song's file named before the decision, ""
// where that is none or the one applied.
func (s reviewSnapshot) ownRelease(pid model.PID) string {
	d, _ := s.leftOf(model.MergeAlbum, pid)
	if id := d.Files[string(pid)]["mbid"]; isUUID(id) && id != s.Release {
		return id
	}
	return ""
}

// saidFirst is those of an undone entry's songs whose files are put right ahead of the
// restoring edit: the ones that go back to no album, which have none to write through
// then, and the ones of an album that others stayed on, whose values theirs would have
// a say in. onto is where the latter are put first: the last song to leave the
// approval's own album takes its row along, and the other would be merged into it.
func (l *Ingest) saidFirst(ctx context.Context, snap reviewSnapshot, leaves []model.PID) (first []model.PID, onto map[model.PID]model.PID, err error) {
	onto = map[model.PID]model.PID{}
	for _, pid := range leaves {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return nil, nil, classify(err)
		}
		if album, _ := snap.namesBack(it); album == "" {
			first = append(first, pid)
			continue
		}
		if it.AlbumPID == "" || snap.ownRelease(pid) != "" {
			continue
		}
		d, _ := snap.leftOf(model.MergeAlbum, pid)
		was, err := l.standsAs(ctx, d)
		if err != nil {
			return nil, nil, err
		}
		if was == "" || was == it.AlbumPID {
			continue
		}
		if others, err := l.othersOn(ctx, model.MergeAlbum, was, leaves); err != nil {
			return nil, nil, err
		} else if others {
			first, onto[pid] = append(first, pid), was
		}
	}
	return first, onto, nil
}

// homes is where the restoring edit files each song the release goes from. One
// whose file named another release goes on the album of that, which no name of its
// own finds. Any other is filed by its names and folder, off whatever holds it.
func (l *Ingest) homes(ctx context.Context, snap reviewSnapshot, leaves []model.PID, onto map[model.PID]model.PID) (map[model.PID]model.AlbumTarget, error) {
	out := map[model.PID]model.AlbumTarget{}
	for _, pid := range leaves {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return nil, classify(err)
		}
		d, _ := snap.leftOf(model.MergeAlbum, pid)
		id := snap.ownRelease(pid)
		if it.AlbumPID == "" || onto[pid] == "" && string(it.AlbumPID) == d.PID && (it.AlbumMBID != "" && it.AlbumMBID != snap.Release || it.AlbumMBID == "" && id == "" &&
			!l.namesNew(ctx, snap, it, model.MergeAlbum) && !l.namesNew(ctx, snap, it, model.MergeReleaseGroup)) {
			// There, and of its own release, or of one somebody gave it since.
			continue
		}
		if out[pid] = (model.AlbumTarget{Off: true}); id == "" {
			continue
		}
		on, err := l.Reads.albumHolding(ctx, it.LibraryPID, id)
		if err != nil {
			return nil, err
		}
		if on != "" && string(on) != d.PID {
			// Not one of songs of another release that somebody gave the id.
			facts, err := l.entityFacts(ctx, model.MergeAlbum, on)
			if err != nil {
				return nil, err
			}
			there, err := l.membersOf(ctx, model.MergeAlbum, on)
			if err != nil {
				return nil, classify(err)
			}
			if facts["mbid"].Source == model.SourceUser && !slices.ContainsFunc(there, func(o *model.ItemView) bool { return l.wordsInFile(ctx, o, model.MergeAlbum)["mbid"] == id }) {
				on = ""
			}
		}
		if on == "" {
			// It gave that up as the approval began.
			if on, err = l.standsAs(ctx, d); err != nil {
				return nil, err
			}
		}
		if on != "" {
			out[pid] = model.AlbumTarget{On: on}
		}
	}
	return out, nil
}

// standsAs is the album songs began on, where it is in the catalog and of no other
// release since, "" otherwise.
func (l *Ingest) standsAs(ctx context.Context, d reviewEntityDoc) (model.PID, error) {
	if d.PID == "" {
		return "", nil
	}
	was, err := l.lib.EntityByPID(ctx, entityKindOf(model.MergeAlbum), model.PID(d.PID))
	if KindOf(classify(err)) == KindNotFound || err == nil && idOf(was.MBID) != "" && idOf(was.MBID) != d.Fields["mbid"].Value {
		return "", nil
	}
	if err != nil {
		return "", classify(err)
	}
	return was.PID, nil
}

// backOn puts back on the album it was on each song that its names, given back, do
// not lead there: it had been put there, or moved to another folder since. An album
// somebody has called something else since is not that one any more, and one that its
// names have on the release's album stays there.
func (l *Ingest) backOn(ctx context.Context, snap reviewSnapshot, leaves []model.PID, opts waxbin.EditOptions, said *undoWords) error {
	back := map[model.PID]model.PID{}
	for _, pid := range leaves {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return classify(err)
		}
		d, _ := snap.leftOf(model.MergeAlbum, pid)
		if it.AlbumPID == "" || string(it.AlbumPID) == d.PID || snap.Release != "" && it.AlbumMBID == snap.Release ||
			isUUID(d.Files[string(pid)]["mbid"]) && it.AlbumMBID == d.Files[string(pid)]["mbid"] {
			continue
		}
		was, err := l.standsAs(ctx, d)
		if err != nil {
			return err
		}
		// Under names somebody gave it since it is where those have it.
		since := func(field string) bool {
			return has(snap.Applying[string(pid)], field) && !has(snap.Items[string(pid)], field)
		}
		if was == "" || since("album") || since("album_artist") {
			continue
		}
		if name := identity.TitleKey(l.entityName(ctx, model.MergeAlbum, was)); name == identity.TitleKey(d.Name) || name == identity.TitleKey(it.Album) {
			back[pid] = was
		}
	}
	w, err := l.putOn(ctx, back, opts, said.readers)
	said.add(w...)
	return err
}

// namesNew reports whether an item's file names an id of its album or group that it
// did not before the decision, which left it on one of that: the release's, or what
// the library's album goes by. One it has since is somebody's.
func (l *Ingest) namesNew(ctx context.Context, snap reviewSnapshot, it *model.ItemView, et model.MergeEntity) bool {
	d, _ := snap.leftOf(et, it.PID)
	got := l.wordsInFile(ctx, it, et)["mbid"]
	if got == "" || got == d.Files[string(it.PID)]["mbid"] {
		return false
	}
	return got == snap.release(et) || slices.ContainsFunc(snap.Stood, func(s reviewEntityDoc) bool {
		return s.Type == et && slices.Contains(s.Items, string(it.PID)) && s.Fields["mbid"].Value == got
	})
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

// ownWords has the file of each song say of its album what it said before the
// decision, and what somebody typed there since, and name no id it did not. A write
// of an album's goes into all of its files, so a song that shares one is by itself
// for that, under a title of its own in the catalog alone. A value of its own no edit
// takes is left out, which is said, so that the release's goes all the same. back says
// to put each on its album again.
func (l *Ingest) ownWords(ctx context.Context, snap reviewSnapshot, left []leftEntity, songs []model.PID, back bool, said *undoWords) error {
	for _, pid := range songs {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return classify(err)
		}
		if it.AlbumPID == "" || !l.unitWritable(ctx, []model.PID{pid}) {
			continue
		}
		on := it.AlbumPID
		shares, err := l.othersOn(ctx, model.MergeAlbum, on, []model.PID{pid})
		if err != nil {
			return err
		}
		lost := l.wordsLost(ctx, snap, left, it)
		// By itself on an album of another release, its own or one somebody gave it, a
		// detach would take that along.
		names := (shares || it.AlbumMBID == "" || it.AlbumMBID == snap.Release) &&
			(l.namesNew(ctx, snap, it, model.MergeAlbum) || l.namesNew(ctx, snap, it, model.MergeReleaseGroup))
		if len(lost) == 0 && !names {
			continue
		}
		if shares {
			if err := l.stopHere("aside"); err != nil {
				return err
			}
			if err := l.byItself(ctx, pid); err != nil {
				return err
			}
			if it, err = l.lib.Get(ctx, pid); err != nil {
				return classify(err)
			}
		}
		if names {
			_, err := l.lib.Detach(ctx, pid, waxbin.DetachOptions{WriteBack: true})
			w, err := l.tagWarnings(ctx, said.readers, err)
			said.add(w...)
			if err != nil && KindOf(err) != KindInvalid {
				return err
			}
			if it, err = l.lib.Get(ctx, pid); err != nil {
				return classify(err)
			}
		}
		if len(lost) > 0 {
			if err := l.stopHere("words"); err != nil {
				return err
			}
			if err := l.sayAgain(ctx, it, lost, said); err != nil {
				return err
			}
		}
		if shares && back {
			if err := l.stopHere("aside back"); err != nil {
				return err
			}
			if err := l.ownTitles(ctx, []model.PID{pid}); err != nil {
				return err
			}
			// It had been put there, or a merge had led it there.
			put := map[model.PID]model.PID{}
			if it, err := l.lib.Get(ctx, pid); err != nil {
				return classify(err)
			} else if it.AlbumPID != on {
				put[pid] = on
			}
			w, err := l.putOn(ctx, put, waxbin.EditOptions{Force: true, Source: model.SourceTag, WriteBack: true}, said.readers)
			if said.add(w...); err != nil {
				return err
			}
		}
	}
	return nil
}

// byItself puts a song on an album of its own, by a title nothing else has. Where the
// others are on its album by a merge alone, WaxBin renames that whole for the song whose
// names it goes by: they are put there by its pid then, which has them stay without it.
func (l *Ingest) byItself(ctx context.Context, pid model.PID) error {
	it, err := l.lib.Get(ctx, pid)
	if err != nil {
		return classify(err)
	}
	aside := func() error {
		return l.titleAs(ctx, pid, it.Album+asideTitle(pid), model.AlbumTarget{Off: true}, false)
	}
	if err := aside(); err != nil {
		return err
	}
	now, err := l.lib.Get(ctx, pid)
	if err != nil {
		return classify(err)
	}
	with, err := l.membersOf(ctx, model.MergeAlbum, now.AlbumPID)
	if err != nil {
		return classify(err)
	}
	stay := map[model.PID]model.PID{}
	for _, o := range with {
		if o.PID != pid {
			stay[o.PID] = now.AlbumPID
		}
	}
	if len(stay) == 0 {
		return nil
	}
	if err := l.titleAs(ctx, pid, it.Album, model.AlbumTarget{}, false); err != nil {
		return err
	}
	if _, err := l.putOn(ctx, stay, waxbin.EditOptions{Force: true, Source: model.SourceTag}, decisionReaders{one: true}); err != nil {
		return err
	}
	return aside()
}

// sayAgain writes into the file of a song by itself what it said of its album.
func (l *Ingest) sayAgain(ctx context.Context, it *model.ItemView, words map[string]string, said *undoWords) error {
	fields := map[string]entityFact{}
	for field, own := range words {
		v, ok := model.NormalizeIdentifierField(field, own)
		if !ok {
			said.add(l.fileWord(ctx, said.readers, it, "the "+factWords[field]+" it had before, "+own+", is not one the library can write, so it has none now"))
			v = ""
		}
		fields[field] = entityFact{Value: v, Source: model.SourceTag}
	}
	return l.putBack(ctx, model.MergeAlbum, it.AlbumPID, fields, true, said)
}

// asideTitle ends the album title of a song an undo has by itself for a moment.
func asideTitle(pid model.PID) string {
	return singleAlbumSuffix + " " + string(pid[max(0, len(pid)-6):])
}

// titleAs gives a song an album title and leaves where it came from as it was.
func (l *Ingest) titleAs(ctx context.Context, pid model.PID, title string, album model.AlbumTarget, writeBack bool) error {
	rows, err := l.itemRowsOf(ctx, pid)
	if err != nil {
		return err
	}
	r := rows.rows["album"]
	err = l.lib.EditFields(ctx, pid, map[string]string{"album": title}, waxbin.EditOptions{
		Force: true, Source: cmp.Or(r.Source, model.SourceTag), Provider: r.Provider, Album: album, WriteBack: writeBack,
	})
	if _, partly := errors.AsType[*waxbin.WriteBackError](err); partly {
		// Its file has the title all along.
		return nil
	}
	return classify(err)
}

// ownTitles gives those of songs that an undo had by themselves their own album
// title again, or with nil every one a stop left so, which is for a start: another undo
// can have one by itself at any other time.
func (l *Ingest) ownTitles(ctx context.Context, songs []model.PID) error {
	var items []*model.ItemView
	var err error
	if songs == nil {
		items, err = l.lib.Query(ctx, visibleItems().Where("album", query.OpContains, singleAlbumSuffix+" ").Build(), "")
	} else {
		items, err = l.lib.GetMany(ctx, songs)
	}
	if err != nil {
		return classify(err)
	}
	for _, it := range items {
		own, aside := strings.CutSuffix(it.Album, asideTitle(it.PID))
		if !aside {
			continue
		}
		if err := l.titleAs(ctx, it.PID, own, model.AlbumTarget{}, l.unitWritable(ctx, []model.PID{it.PID})); err != nil && !waxerr.Is(err, waxerr.CodeNotFound) {
			return err
		}
	}
	return nil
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
	if snap.Join != "" && snap.Join != d.PID {
		stood, _ := snap.stood(model.MergeAlbum, model.PID(snap.Join), nil)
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
// album recorded as a release of it as well. One with no album left, as a stop can
// leave it, holds the id for nobody, whoever gave it.
func (l *Ingest) giveUp(ctx context.Context, snap reviewSnapshot, et model.MergeEntity, pid model.PID, standing *standingSongs, said *undoWords) error {
	facts, err := l.entityFacts(ctx, et, pid)
	if KindOf(err) == KindNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	id := facts["mbid"]
	if id.Value == "" || id.Value != snap.release(et) {
		return nil
	}
	songs, err := l.everyoneOn(ctx, et, pid)
	if err != nil {
		return err
	}
	if left := et == model.MergeReleaseGroup && len(songs) == 0; !left && (!id.approvals() || !id.Locked) {
		return nil
	}
	var on []model.PID
	for _, it := range songs {
		on = append(on, it.PID)
		if et == model.MergeReleaseGroup && it.AlbumMBID != "" || l.wordsInFile(ctx, it, et)["mbid"] == snap.release(et) {
			return nil
		}
		if put, err := standing.has(ctx, it.PID); err != nil || put {
			return err
		}
	}
	// Cleared, a field reads what the files say of it again.
	back := map[string]entityFact{}
	for field, f := range facts {
		if f.approvals() && field != "mbid" {
			back[field] = entityFact{Source: model.SourceTag}
		}
	}
	if _, typed := back["type"]; typed {
		back["type"] = entityFact{Value: defaultGroupType, Source: model.SourceTag}
	}
	if err := l.stopHere("give up"); err != nil {
		return err
	}
	// The id into the files as well: out of them comes what a pass that writes tags
	// put there by it.
	edits := append(factEdits(back, false), factEdits(map[string]entityFact{"mbid": {Source: model.SourceTag}}, l.unitWritable(ctx, on))...)
	return l.makeBackEdits(ctx, et, pid, edits, said)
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
// rename of the album too. An artist typed with another title is somebody's, whoever
// it is.
func (l *Ingest) cameWithAlbum(ctx context.Context, snap *reviewSnapshot, it *model.ItemView, field, now string, pids []model.PID) (bool, error) {
	d, ok := snap.leftOf(model.MergeAlbum, it.PID)
	if !ok || snap.Release == "" || d.Fields["mbid"].Value == snap.Release {
		return false, nil
	}
	album := it.AlbumPID
	if snap.Join != "" {
		album = model.PID(snap.Join)
	} else if it.AlbumMBID != snap.Release {
		return false, nil
	}
	items, err := l.membersOf(ctx, model.MergeAlbum, album)
	if err != nil {
		return false, classify(err)
	}
	return slices.ContainsFunc(items, func(o *model.ItemView) bool {
		if slices.Contains(pids, o.PID) || identity.MatchKey(o.Album) != identity.MatchKey(it.Album) {
			return false
		}
		return field == "album" || identity.MatchKey(o.AlbumArtist) == identity.MatchKey(now)
	}), nil
}
