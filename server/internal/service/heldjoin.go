package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/meta"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"
	waxlabel "github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// heldJoin is the album of a library recorded as exactly the release an
// approval applies, which its songs in that library go on.
type heldJoin struct {
	album model.PID
	libs  []model.PID
	// names is the title, album artist and year its songs state, for the ones
	// that join it: with the release's in their place a forced rescan would
	// credit the album to the artist as the release spells it, and a move
	// file them in another folder. None where it holds the entry's songs
	// alone, which take the release's.
	names map[string]string
	// songs is those the match pairs, and already the ones of them it has: a
	// second copy of one would be listed twice, so nothing joins then.
	songs, already []heldSong
	// there is for one of those the release's names put on it all the same, in a
	// folder of the album's: no album title of its own could be the release's.
	there bool
	// gathers is for an album the approval itself made, which its other songs go
	// on (gather).
	gathers bool
	// beside is for a song that could not join: its file may not name the album,
	// and its folder has others of the album's names nobody approved.
	beside bool
}

// heldSong is a song of an entry, as the release titles it, and its item once its
// file landed.
type heldSong struct {
	title string
	pid   model.PID
}

// takes reports whether an approved song goes on the album.
func (j *heldJoin) takes(it *model.ItemView) bool {
	return j != nil && (len(j.already) == 0 && slices.Contains(j.libs, it.LibraryPID) || j.there && it.AlbumPID == j.album)
}

// lands reports whether the release's names alone put any of an entry's songs on
// an album that has one of them already (heldJoin.there).
func (l *Ingest) lands(ctx context.Context, j *heldJoin, order []model.PID) (bool, error) {
	if j == nil || len(j.already) == 0 {
		return false, nil
	}
	for _, pid := range order {
		if it, err := l.lib.Get(ctx, pid); err != nil {
			return false, classify(err)
		} else if it.AlbumPID == j.album {
			return true, nil
		}
	}
	return false, nil
}

// reviewJoinDoc is the album an approval put songs on, kept ahead of that:
// what it and its group held, the merges' folds into it, and the folder each
// song lay in, which a fold is told by. Front is the cover of its own it had,
// and Fronts that of each album merged into it, which the merge drops or gives
// it, the pictures kept as an item's is.
type reviewJoinDoc struct {
	Album   string                              `json:"album"`
	Was     map[string]map[string]reviewFactDoc `json:"was"`
	Folds   []string                            `json:"folds,omitempty"`
	Folders map[string]string                   `json:"folders,omitempty"`
	Front   reviewCoverDoc                      `json:"front,omitzero"`
	Fronts  map[string]reviewCoverDoc           `json:"fronts,omitempty"`
}

// planJoin looks for the album an approval's songs go on, nil for none: in the
// libraries they are in, or, of an entry none of whose files landed yet, those
// they can land in.
func (l *Ingest) planJoin(ctx context.Context, entry *wdb.ReviewEntry, cand *reviewCandidateDoc, payload *reviewPayload) (*heldJoin, error) {
	if !isUUID(cand.MBID) {
		return nil, nil
	}
	own := itemPIDs(ownTracks(payload))
	songs, err := l.lib.GetMany(ctx, own)
	if err != nil {
		return nil, classify(err)
	}
	var libs []model.PID
	for _, it := range songs {
		if !slices.Contains(libs, it.LibraryPID) {
			libs = append(libs, it.LibraryPID)
		}
	}
	if len(songs) == 0 {
		libs = landsIn(entry, func() []model.PID { return l.importsLand(ctx) })
	}
	var j *heldJoin
	for _, lib := range libs {
		album, err := l.Reads.albumHolding(ctx, lib, cand.MBID)
		if err != nil {
			return nil, err
		}
		if album == "" {
			continue
		}
		if j == nil {
			j = &heldJoin{album: album}
		}
		j.libs = append(j.libs, lib)
	}
	if j == nil {
		return nil, nil
	}
	members, err := l.everyoneOn(ctx, model.MergeAlbum, j.album)
	if err != nil {
		return nil, err
	}
	others := slices.DeleteFunc(slices.Clone(members), func(it *model.ItemView) bool { return slices.Contains(own, it.PID) })
	// One whose songs are all in the trash is of the library they were in, where
	// they still tell.
	j.libs = slices.DeleteFunc(j.libs, func(lib model.PID) bool {
		return len(members) > 0 && !slices.ContainsFunc(members, func(it *model.ItemView) bool { return it.LibraryPID == lib || it.LibraryPID == "" })
	})
	if len(j.libs) == 0 {
		return nil, nil
	}
	if len(others) > 0 {
		if j.names, err = l.albumNames(ctx, j.album, others); err != nil {
			return nil, err
		}
	}
	// A song of the entry's own that no pairing takes is there as any other is:
	// one entry can hold both copies of an album. One that a pairing takes brings
	// no second of itself, and one whose file is gone is no copy.
	paired := pairedTracks(payload, cand)
	there := slices.DeleteFunc(slices.Clone(members), func(it *model.ItemView) bool { return !hasCopy(it) || slices.Contains(paired, it.PID) })
	files := doubled(payload, cand, there)
	for _, p := range cand.Pairings {
		song := heldSong{p.Title, model.PID(payload.Tracks[p.TrackIndex].PID)}
		if j.songs = append(j.songs, song); slices.Contains(files, p.TrackIndex) {
			j.already = append(j.already, song)
		}
	}
	return j, nil
}

// hasCopy reports whether a song's file is where the last scan looked for it: not
// in the trash, and not gone from its folder.
func hasCopy(it *model.ItemView) bool { return !archived(it) && it.State != model.StateMissing }

// pairedTracks is the items an approval of cand writes.
func pairedTracks(payload *reviewPayload, cand *reviewCandidateDoc) []model.PID {
	var out []model.PID
	for _, p := range cand.Pairings {
		if d := payload.Tracks[p.TrackIndex]; !d.heldBefore() && d.PID != "" {
			out = append(out, model.PID(d.PID))
		}
	}
	return out
}

// doubled is which of an entry's files, by index, pair under cand to one of
// songs: as heldFiles tells it, and by the title where a song has no number.
func doubled(payload *reviewPayload, cand *reviewCandidateDoc, songs []*model.ItemView) []int {
	out := heldFiles(payload, cand, songs, true)
	for _, p := range cand.Pairings {
		title := identity.MatchKey(p.Title)
		if title != "" && !payload.Tracks[p.TrackIndex].heldBefore() && !slices.Contains(out, p.TrackIndex) &&
			slices.ContainsFunc(songs, func(it *model.ItemView) bool { return it.TrackNo == 0 && identity.MatchKey(it.Title) == title }) {
			out = append(out, p.TrackIndex)
		}
	}
	return out
}

// gather is the album an approval's other songs go on where they landed on
// several, as those of an upload whose files came with different albums do, each
// in a folder of its own: only one can hold the release, one of its release group
// (groupMBID) where there is one. nil is for no need.
func (l *Ingest) gather(ctx context.Context, edits approvalEdits, groupMBID string) (*heldJoin, error) {
	var j *heldJoin
	grouped, albums := false, map[model.PID]bool{}
	for _, pid := range edits.order {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return nil, classify(err)
		}
		if it.AlbumPID == "" || albums[it.AlbumPID] || j != nil && !slices.Contains(j.libs, it.LibraryPID) {
			continue
		}
		albums[it.AlbumPID] = true
		of := it.ReleaseGroupMBID != "" && it.ReleaseGroupMBID == groupMBID
		if j != nil && (grouped || !of) {
			continue
		}
		if shared, err := l.approvedApart(ctx, model.MergeAlbum, it.AlbumPID, edits.order, edits.standing); err != nil {
			return nil, err
		} else if !shared {
			j, grouped = &heldJoin{album: it.AlbumPID, libs: []model.PID{it.LibraryPID}, gathers: true}, of
		}
	}
	if len(albums) < 2 {
		return nil, nil
	}
	return j, nil
}

// leaveOther takes the approved songs off an album of another release with
// others on it, where an id holds them whatever they are called: the library has
// none of theirs to join (planJoin). A fold that led only such a song there, as an
// undo leaves one where its file could not have the id back, is forgotten.
func (l *Ingest) leaveOther(ctx context.Context, edits approvalEdits, release string, writeBack bool) error {
	for _, pid := range edits.order {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return classify(err)
		}
		if it.AlbumMBID == "" || it.AlbumMBID == release {
			continue
		}
		if shared, err := l.entityHoldsOthers(ctx, model.MergeAlbum, it.AlbumPID, edits.moved()); err != nil {
			return classify(err)
		} else if !shared {
			continue
		}
		was := it.AlbumPID
		if it, err = l.detach(ctx, it, writeBack); err != nil {
			return err
		}
		if it.AlbumPID != was {
			continue
		}
		if free, err := l.forgetLeading(ctx, it, edits.moved()); err != nil {
			return err
		} else if !free {
			continue
		}
		if _, err := l.detach(ctx, it, writeBack); err != nil {
			return err
		}
	}
	return nil
}

// forgetLeading forgets the folds that lead a song's names and folder to the album
// it is on, unless a song but those of moved is there by them too.
func (l *Ingest) forgetLeading(ctx context.Context, it *model.ItemView, moved []model.PID) (bool, error) {
	dir := filepath.Dir(string(it.Path))
	resting, err := l.restingOn(ctx, it.AlbumPID, moved)
	if err != nil || slices.ContainsFunc(resting[dir], func(o *model.ItemView) bool { return identity.MatchKey(o.Album) == identity.MatchKey(it.Album) }) {
		return false, err
	}
	folds, err := l.Reads.allEntityFolds(ctx, model.MergeAlbum)
	if err != nil {
		return false, classify(err)
	}
	var drop []string
	for _, f := range folds {
		if f.EntityPID == it.AlbumPID && foldName(f.Name, l.foldedFolder(ctx, f)) == foldName(it.Album, dir) {
			drop = append(drop, f.Key)
		}
	}
	if len(drop) == 0 {
		return false, nil
	}
	return true, classify(l.lib.UnfoldEntity(ctx, model.MergeAlbum, drop...))
}

// everyoneOn is the songs on an album or group, those in the trash too.
func (l *Ingest) everyoneOn(ctx context.Context, et model.MergeEntity, pid model.PID) ([]*model.ItemView, error) {
	field := "album_pid"
	if et == model.MergeReleaseGroup {
		field = "release_group_pid"
	}
	items, err := l.lib.Query(ctx, query.New(query.EntityItems).Where(field, query.OpIs, string(pid)).Build(), "")
	return items, classify(err)
}

// othersOn reports whether an album or group has songs besides pids, one that is
// in the trash or gone from disk among them. entityHoldsOthers leaves those out:
// they go where the album goes, but no id is written into its files past one.
func (l *Ingest) othersOn(ctx context.Context, et model.MergeEntity, pid model.PID, pids []model.PID) (bool, error) {
	all, err := l.everyoneOn(ctx, et, pid)
	return slices.ContainsFunc(all, func(it *model.ItemView) bool { return !slices.Contains(pids, it.PID) }), err
}

// albumNames is the title, album artist and year an album has, as songs of it
// state them, by the field an approval writes each to. Where they state no album
// artist it is the one its group is credited to.
func (l *Ingest) albumNames(ctx context.Context, album model.PID, songs []*model.ItemView) (map[string]string, error) {
	al, err := l.lib.EntityByPID(ctx, read.EntityAlbum, album)
	if err != nil {
		return nil, classify(err)
	}
	names := map[string]string{"album": al.Name}
	if al.Year > 0 {
		names["year"] = strconv.Itoa(al.Year)
	}
	if i := slices.IndexFunc(songs, func(it *model.ItemView) bool { return it.AlbumArtist != "" }); i >= 0 {
		names["album_artist"] = songs[i].AlbumArtist
		return names, nil
	}
	rg, err := l.lib.EntityByPID(ctx, read.EntityReleaseGroup, al.ReleaseGroupPID)
	if err != nil {
		return nil, classify(err)
	}
	if rg.ArtistPID != "" {
		by, err := l.lib.EntityByPID(ctx, read.EntityArtist, rg.ArtistPID)
		if err != nil {
			return nil, classify(err)
		}
		names["album_artist"] = by.Name
	}
	return names, nil
}

// recordJoin keeps in the snapshot, ahead of the writes, what putting the
// entry's songs on j's album changes: how the album stood, and where each song
// lay. It answers, with what they are now in edits, the songs the match pairs
// with nothing that go along, since the album they share with others goes whole.
// None does from an album where one of them doubles a song the match takes: the
// others leave that one by one.
func (l *Ingest) recordJoin(ctx context.Context, entryID string, j *heldJoin, cand *reviewCandidateDoc, edits approvalEdits, payload *reviewPayload, snap *reviewSnapshot) (along []model.PID, err error) {
	doc := &reviewJoinDoc{Album: string(j.album), Was: map[string]map[string]reviewFactDoc{}, Folders: map[string]string{}}
	al, err := l.lib.EntityByPID(ctx, read.EntityAlbum, j.album)
	if err != nil {
		return nil, classify(err)
	}
	for et, pid := range map[model.MergeEntity]model.PID{model.MergeAlbum: j.album, model.MergeReleaseGroup: al.ReleaseGroupPID} {
		facts, err := l.entityFacts(ctx, et, pid)
		if err != nil {
			return nil, err
		}
		was := make(map[string]reviewFactDoc, len(facts))
		for field, f := range facts {
			was[field] = factDocOf(f)
		}
		doc.Was[string(et)] = was
	}
	var out []*model.ItemView
	parts := map[model.PID]bool{}
	for _, pid := range itemPIDs(ownTracks(payload)) {
		if it := edits.before[pid]; it != nil {
			if j.takes(it) || j.there {
				doc.Folders[string(pid)] = filepath.Dir(string(it.Path))
			}
			continue
		}
		it, err := l.lib.Get(ctx, pid)
		if err != nil || j.gathers || it.AlbumPID == j.album || !slices.ContainsFunc(edits.order, func(o model.PID) bool {
			b := edits.before[o]
			return b.AlbumPID == it.AlbumPID && j.takes(b) && edits.keepsAlbum(o)
		}) {
			continue
		}
		out = append(out, it)
		if hasCopy(it) && len(doubled(payload, cand, []*model.ItemView{it})) > 0 {
			parts[it.AlbumPID] = true
		}
	}
	for _, it := range out {
		if parts[it.AlbumPID] {
			continue
		}
		along = append(along, it.PID)
		edits.before[it.PID] = it
		doc.Folders[string(it.PID)] = filepath.Dir(string(it.Path))
		l.noteLocks(ctx, snap, it.PID)
		snap.record(string(it.PID), "album", it.Album, it.Album)
	}
	if doc.Front, err = l.albumFront(ctx, j.album); err != nil {
		return nil, err
	}
	moved := slices.Concat(edits.order, along)
	folds, err := l.Reads.allEntityFolds(ctx, model.MergeAlbum)
	if err != nil {
		return nil, classify(err)
	}
	// One an approval made that these lie under already is theirs to forget too.
	led, err := l.foldsInto(ctx, j.album, edits.standing)
	if err != nil {
		return nil, err
	}
	for f, approvals := range led {
		if at := l.foldedFolder(ctx, f); approvals && slices.Contains(slices.Collect(maps.Values(doc.Folders)), at) {
			doc.Folds = append(doc.Folds, f.Key)
		}
	}
	slices.Sort(doc.Folds)
	seen := map[model.PID]bool{}
	for _, pid := range moved {
		it := edits.before[pid]
		if seen[it.AlbumPID] || !j.takes(it) || it.AlbumPID == "" || it.AlbumPID == j.album {
			continue
		}
		seen[it.AlbumPID] = true
		shared, err := l.othersOn(ctx, model.MergeAlbum, it.AlbumPID, moved)
		if err == nil && shared && edits.keepsAlbum(pid) {
			shared, err = l.approvedApart(ctx, model.MergeAlbum, it.AlbumPID, moved, edits.standing)
		}
		if err != nil {
			return nil, err
		}
		if shared {
			continue
		}
		// They go where it goes, and would stay there after it.
		for _, f := range folds {
			if f.EntityPID == it.AlbumPID {
				doc.Folds = append(doc.Folds, f.Key)
			}
		}
		front, err := l.keepAlbumFront(ctx, entryID, it.AlbumPID)
		if err != nil {
			return nil, err
		}
		if front.Had {
			if doc.Fronts == nil {
				doc.Fronts = map[string]reviewCoverDoc{}
			}
			doc.Fronts[string(it.AlbumPID)] = front
		}
	}
	snap.Join = doc
	return along, nil
}

// led is the folds an approval's songs came to the album by, or rest on.
func (s reviewSnapshot) led() []string {
	if s.Join == nil {
		return s.Led
	}
	return slices.Concat(s.Led, s.Join.Folds)
}

// foldsInto is the folds into an album, each with whether the merge of an
// approval that stands made it, and no person's.
func (l *Ingest) foldsInto(ctx context.Context, album model.PID, standing *standingSongs) (map[model.EntityFold]bool, error) {
	folds, err := l.Reads.allEntityFolds(ctx, model.MergeAlbum)
	if err != nil {
		return nil, classify(err)
	}
	folds = slices.DeleteFunc(folds, func(f model.EntityFold) bool { return f.EntityPID != album })
	var raws []string
	if len(folds) > 0 && standing != nil && standing.release != "" {
		if raws, err = l.db.ApprovalSnapshots(ctx, standing.entry, standing.release, string(album)); err != nil {
			return nil, &Error{Kind: KindInternal, Err: err}
		}
	}
	made := map[string]bool{}
	for _, raw := range raws {
		var s reviewSnapshot
		if json.Unmarshal([]byte(raw), &s) == nil {
			for _, key := range s.led() {
				made[key] = true
			}
		}
	}
	out := map[model.EntityFold]bool{}
	for _, f := range folds {
		out[f] = made[f.Key]
	}
	return out, nil
}

// albumFront is the front cover an album has of its own, and whether its slot
// is locked.
func (l *Ingest) albumFront(ctx context.Context, album model.PID) (reviewCoverDoc, error) {
	roles, err := l.lib.ArtRoles(ctx, model.EntityRef{Type: model.ArtAlbum, PID: album})
	if KindOf(classify(err)) == KindNotFound {
		return reviewCoverDoc{}, nil
	}
	if err != nil {
		return reviewCoverDoc{}, classify(err)
	}
	i := slices.IndexFunc(roles, func(r model.ArtRoleInfo) bool { return r.Role == model.ArtRoleFront })
	if i < 0 {
		return reviewCoverDoc{}, nil
	}
	r := roles[i]
	return reviewCoverDoc{Had: r.SourceHash != "", Format: r.Format, Source: r.Source, Provider: r.Provider, SourceURL: r.SourceURL,
		Locked: r.Locked, Applied: r.SourceHash}, nil
}

// keepAlbumFront keeps an album's own front cover for the undo of its merge, and
// whether its files have it.
func (l *Ingest) keepAlbumFront(ctx context.Context, entryID string, album model.PID) (reviewCoverDoc, error) {
	front, err := l.albumFront(ctx, album)
	if err != nil || !front.Had {
		return front, err
	}
	blob, err := l.lib.ResolveArt(ctx, model.EntityRef{Type: model.ArtAlbum, PID: album}, model.ArtRoleFront, 0)
	if err != nil {
		return front, classify(err)
	}
	kept := l.keptCoverPath(entryID, album)
	if err := os.MkdirAll(filepath.Dir(kept), 0o755); err != nil {
		return front, &Error{Kind: KindInternal, Err: err}
	}
	if err := writeFileCrashSafe(kept, blob.Bytes, 0o600); err != nil {
		return front, &Error{Kind: KindInternal, Err: err}
	}
	members, err := l.membersOf(ctx, model.MergeAlbum, album)
	if err != nil {
		return front, classify(err)
	}
	front.InFiles = true
	for _, it := range members {
		drift, err := l.itemWriteDrift(ctx, it)
		if err != nil {
			return front, err
		}
		front.InFiles = front.InFiles && !slices.Contains(drift.owed, model.OwedAlbumArt)
	}
	return front, nil
}

// keepOwnFront takes off the joined album the cover a merge gave it, where it
// had none.
func (l *Ingest) keepOwnFront(ctx context.Context, album model.PID, snap *reviewSnapshot) error {
	if snap.Join.Front.Had || len(snap.Join.Fronts) == 0 {
		return nil
	}
	now, err := l.albumFront(ctx, album)
	if err != nil || !slices.ContainsFunc(slices.Collect(maps.Values(snap.Join.Fronts)), func(f reviewCoverDoc) bool { return f.Applied == now.Applied }) {
		return err
	}
	if err := l.stopHere("front"); err != nil {
		return err
	}
	return classify(l.lib.SetEntityArt(ctx, model.ArtAlbum, album, model.ArtRoleFront, nil, waxbin.ArtEditOptions{
		Lock: model.LockOf(snap.Join.Front.Locked), Force: true,
	}))
}

// joinHeld puts the approved songs on the album j holds by merging into it the
// one each landed on, and leaves the album what it had. A song its new names
// put there already is on it.
func (l *Ingest) joinHeld(ctx context.Context, j *heldJoin, edits approvalEdits, snap *reviewSnapshot, opts waxbin.EditOptions) error {
	own := edits.moved()
	named, err := l.namedByOthers(ctx, model.MergeAlbum, j.album, edits)
	if err != nil {
		return err
	}
	catalog := opts
	catalog.WriteBack = false
	for _, pid := range edits.order {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return classify(err)
		}
		if !j.takes(it) {
			continue
		}
		if it.AlbumPID == j.album {
			if err := l.followMerged(ctx, edits.before[pid].AlbumPID, j.album); err != nil {
				return err
			}
			continue
		}
		shared, err := l.othersOn(ctx, model.MergeAlbum, it.AlbumPID, own)
		if err == nil && shared {
			// With the last of them approved they all go.
			shared, err = l.approvedApart(ctx, model.MergeAlbum, it.AlbumPID, own, edits.standing)
		}
		if err != nil {
			return err
		}
		if shared && !named && edits.keepsAlbum(pid) {
			// Its names and folder would have it back there at once.
			j.beside = true
			continue
		}
		if !shared {
			if err := l.mergeJoined(ctx, j, it.AlbumPID, snap); err != nil {
				return err
			}
			continue
		}
		// Songs that are not the entry's are on it too, as a channel's downloads
		// of one album are until each is approved. This one leaves it by a title
		// only it has, whose fold is nobody's. A release's id in its file holds
		// it there under any title.
		landed := it.AlbumPID
		if it, err = l.retitle(ctx, it, undoTitle(it, false), catalog); err != nil {
			return err
		}
		if it.AlbumPID == landed {
			if it, err = l.detach(ctx, it, opts.WriteBack); err != nil {
				return err
			}
		}
		if it.AlbumPID == j.album || it.AlbumPID == landed {
			continue
		}
		folds := len(snap.Join.Folds)
		if err := l.mergeJoined(ctx, j, it.AlbumPID, snap); err != nil {
			return err
		}
		if err := l.stopHere("unfold"); err != nil {
			return err
		}
		if err := l.lib.UnfoldEntity(ctx, model.MergeAlbum, snap.Join.Folds[folds:]...); err != nil {
			return classify(err)
		}
		snap.Join.Folds = snap.Join.Folds[:folds]
	}
	if err := l.keepOwnRows(ctx, j.album, snap); err != nil {
		return err
	}
	return l.keepOwnFront(ctx, j.album, snap)
}

// mergeJoined merges an album into the one j holds, whose fold leads the songs'
// names and folder there from then on. A cover it has goes first, where the one
// that stays has none: taken off that one after, its own files would owe it.
func (l *Ingest) mergeJoined(ctx context.Context, j *heldJoin, landed model.PID, snap *reviewSnapshot) error {
	if !snap.Join.Front.Had {
		if front, err := l.albumFront(ctx, landed); err != nil {
			return err
		} else if front.Had {
			if err := l.stopHere("front"); err != nil {
				return err
			}
			if err := l.lib.SetEntityArt(ctx, model.ArtAlbum, landed, model.ArtRoleFront, nil, waxbin.ArtEditOptions{Lock: model.LockOff, Force: true}); err != nil {
				return classify(err)
			}
		}
	}
	if err := l.stopHere("merge"); err != nil {
		return err
	}
	rep, err := l.lib.Merge(ctx, model.MergeAlbum, j.album, landed)
	if err != nil {
		return classify(err)
	}
	snap.Join.Folds = append(snap.Join.Folds, rep.Folds...)
	l.repointMerged(ctx, []model.EntityMerge{{EntityType: model.MergeAlbum, Loser: landed, Survivor: j.album}})
	return nil
}

// approvedApart reports whether an album or group has a living song besides own
// that no standing approval put to the release. One whose every other song is can
// go whole where it could not for the first of them.
func (l *Ingest) approvedApart(ctx context.Context, et model.MergeEntity, pid model.PID, own []model.PID, standing *standingSongs) (bool, error) {
	songs, err := l.everyoneOn(ctx, et, pid)
	if err != nil {
		return false, err
	}
	for _, it := range songs {
		if slices.Contains(own, it.PID) || !hasCopy(it) {
			continue
		}
		if put, err := standing.has(ctx, it.PID); err != nil || !put {
			return true, err
		}
	}
	return false, nil
}

// namedByOthers reports whether an album's or a group's id may go into its files:
// where every other one names it already or is of a song approved to the release
// too, or the server lets enrichment write tags, as the nightly pass then would.
// Nobody asked for the owner's files to be written with an approval of another,
// nor for those of songs that wait. One that cannot be read says nothing here.
func (l *Ingest) namedByOthers(ctx context.Context, et model.MergeEntity, pid model.PID, edits approvalEdits) (bool, error) {
	if l.Settings.enrichWritesTags(ctx) {
		return true, nil
	}
	facts, err := l.entityFacts(ctx, et, pid)
	if err != nil {
		return false, err
	}
	members, err := l.membersOf(ctx, et, pid)
	if err != nil {
		return false, classify(err)
	}
	own := edits.moved()
	for _, it := range members {
		if slices.Contains(own, it.PID) {
			continue
		}
		if words := l.wordsInFile(ctx, it, et); words == nil || words["mbid"] == facts["mbid"].Value {
			continue
		}
		if put, err := edits.standing.has(ctx, it.PID); err != nil || !put {
			return false, err
		}
	}
	return true, nil
}

// followMerged moves the home pins of an album whose songs' new names alone put
// it into another.
func (l *Ingest) followMerged(ctx context.Context, was, into model.PID) error {
	if was == "" || was == into {
		return nil
	}
	_, err := l.lib.EntityByPID(ctx, read.EntityAlbum, was)
	if KindOf(classify(err)) == KindNotFound {
		l.repointMerged(ctx, []model.EntityMerge{{EntityType: model.MergeAlbum, Loser: was, Survivor: into}})
		return nil
	}
	return classify(err)
}

// keepOwnRows puts back where each fact of the joined album came from, and its
// lock: a merge gives it the other album's word on both.
func (l *Ingest) keepOwnRows(ctx context.Context, album model.PID, snap *reviewSnapshot) error {
	was := map[string]entityFact{}
	for field, d := range snap.Join.Was[string(model.MergeAlbum)] {
		was[field] = d.before()
	}
	return l.keepRows(ctx, model.MergeAlbum, album, was)
}

// keepRows is [Ingest.keepOwnRows] of an album or group that held was. Its sort
// name goes back too, which a merge takes along with the row.
func (l *Ingest) keepRows(ctx context.Context, et model.MergeEntity, pid model.PID, was map[string]entityFact) error {
	now, err := l.entityFacts(ctx, et, pid)
	if err != nil {
		return err
	}
	back := map[string]entityFact{}
	for field, f := range was {
		if n := now[field]; (n.Value == f.Value || field == "sort") && !factDocOf(f).same(n) {
			back[field] = f
		}
	}
	if len(back) == 0 {
		return nil
	}
	if err := l.stopHere("rows"); err != nil {
		return err
	}
	for _, e := range unowedEdits(back) {
		if _, err := l.lib.EditEntity(ctx, et, pid, e.fields, e.opts); err != nil {
			return classify(err)
		}
	}
	return nil
}

// settleJoin ends a join once the album's ids stand: they go into the songs'
// files, and a song that came to it by a title of its own takes the album's.
// Without the id in its file that takes it off again, and a merge under these
// names, whose fold stays, has it back, where no other song has them.
func (l *Ingest) settleJoin(ctx context.Context, j *heldJoin, name string, edits approvalEdits, snap *reviewSnapshot, opts waxbin.EditOptions, readers decisionReaders) ([]decisionWarning, error) {
	var warnings []decisionWarning
	if opts.WriteBack && !j.gathers {
		if err := l.stopHere("ids"); err != nil {
			return nil, err
		}
		warnings = l.payJoined(ctx, j, name, edits, readers)
	}
	for _, pid := range edits.order {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return warnings, classify(err)
		}
		if !underUndoTitle(pid, it.Album) {
			continue
		}
		o, title := opts, edits.fields[pid]["album"]
		if title == "" {
			// Its own was the album's already, and somebody's.
			o.Source, o.Provider, title = model.SourceUser, "", edits.before[pid].Album
		}
		if it, err = l.retitle(ctx, it, title, o); err != nil {
			return warnings, err
		}
		if it.AlbumPID == j.album || it.AlbumPID == "" {
			continue
		}
		apart, err := l.approvedApart(ctx, model.MergeAlbum, it.AlbumPID, edits.moved(), edits.standing)
		if err != nil {
			return warnings, err
		}
		if apart {
			j.beside = true
			continue
		}
		if err := l.mergeJoined(ctx, j, it.AlbumPID, snap); err != nil {
			return warnings, err
		}
	}
	if j.beside {
		warnings = append(warnings, l.besideWords(ctx, name, j, readers))
	}
	if j.there {
		warnings = append(warnings, l.twiceWords(ctx, name, j, readers))
	}
	return warnings, l.forgetLed(ctx, j.album, snap.Join.Folds)
}

// forgetLed forgets those of keys, folds into an album, that no song rests on
// once its ids are in the files: the next song of such a folder, approved to
// another edition under the same names, would follow one here.
func (l *Ingest) forgetLed(ctx context.Context, album model.PID, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	folds, err := l.Reads.allEntityFolds(ctx, model.MergeAlbum)
	if err != nil {
		return classify(err)
	}
	resting, err := l.restingOn(ctx, album, nil)
	if err != nil {
		return err
	}
	var drop []string
	for _, f := range folds {
		if f.EntityPID == album && slices.Contains(keys, f.Key) && len(resting[l.foldedFolder(ctx, f)]) == 0 {
			drop = append(drop, f.Key)
		}
	}
	if len(drop) == 0 {
		return nil
	}
	if err := l.stopHere("folds"); err != nil {
		return err
	}
	return classify(l.lib.UnfoldEntity(ctx, model.MergeAlbum, drop...))
}

// besideWords says why a song is not on the album j holds though it could be.
func (l *Ingest) besideWords(ctx context.Context, name string, j *heldJoin, readers decisionReaders) decisionWarning {
	return l.wordOfAlbum(ctx, readers, j.album, name+": it stays beside the library's album of this release while other songs of its folder have its names. It joins once they are approved too",
		", or once you move it into place and rematch it")
}

// errSongHeld refuses an approval nobody looked at of a song the library's
// album of the release has: somebody has it to decide which copy to keep.
var errSongHeld = &Error{Kind: KindConflict, Msg: "the library's album of this release already has the song"}

// refuseUnseen refuses an approval nobody looked at that would change what a
// person holds (refuseOverLocks), or file a second copy of a song.
func (l *Ingest) refuseUnseen(ctx context.Context, cand *reviewCandidateDoc, edits approvalEdits, j *heldJoin) error {
	if j != nil && len(j.already) > 0 {
		return errSongHeld
	}
	return l.refuseOverLocks(ctx, cand, edits)
}

// payJoined writes what the joined album and its group hold into the files of
// the songs that came to it, as theirs: the ids, which hold them there wherever
// they are moved, and its other fields (owedByJoin), but for one the catalog
// holds that no edit takes. An id the album's own files do not name stays out
// (namedByOthers): the join rests on its fold then, which is said once, as it is
// where a file of the album cannot take it. The files of songs approved to the
// release before get both with them, where theirs was kept out then.
func (l *Ingest) payJoined(ctx context.Context, j *heldJoin, name string, edits approvalEdits, readers decisionReaders) []decisionWarning {
	var warnings []decisionWarning
	order, heldBack := edits.moved(), false
	holdBack := func(why string) {
		if !heldBack {
			warnings = append(warnings, l.idsOutWords(ctx, name, order, why, readers))
		}
		heldBack = true
	}
	for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
		var on *model.ItemView
		for _, pid := range order {
			if it, err := l.lib.Get(ctx, pid); err == nil && it.AlbumPID == j.album {
				on = it
			}
		}
		if on == nil {
			return warnings
		}
		fields, err := l.owedByJoin(ctx, et, entityOf(on, et), edits)
		if err == nil && slices.Contains(fields, "mbid") {
			var named bool
			if named, err = l.namedByOthers(ctx, et, entityOf(on, et), edits); err == nil && !named {
				fields = slices.DeleteFunc(fields, func(f string) bool { return f == "mbid" })
				if et == model.MergeAlbum {
					holdBack("")
				}
			}
		}
		if err == nil && len(fields) > 0 {
			err = l.payOwedFacts(ctx, on, et, fields)
		}
		refused, only := writeBackRefusals(err)
		if err != nil && !only {
			warnings = append(warnings, l.errorWarning(readers, name+": the album's details were not written into the files: ", classify(err)))
		}
		for _, r := range refused {
			for _, f := range r.Failures {
				if !idKey(f.Key) {
					warnings = append(warnings, readers.word(func(reader *UserCtx) string {
						if !l.mayReadFailure(ctx, reader, f) {
							return ""
						}
						return l.writeBackWarning(reader, f)
					}))
					continue
				}
				// An id goes into all of the album's files or none, each
				// named with the one reason.
				holdBack(f.Reason)
			}
		}
	}
	return warnings
}

func idKey(key string) bool {
	return key == string(tag.MBReleaseID) || key == string(tag.MBReleaseGroupID)
}

// idsOutWords says that the ids of the album songs are on are not in their
// files, and why: what a write refused for, "" where other files name none.
func (l *Ingest) idsOutWords(ctx context.Context, name string, songs []model.PID, why string, readers decisionReaders) decisionWarning {
	return readers.word(func(reader *UserCtx) string {
		words := name + ": the release's MusicBrainz ids are not in the files of what was approved, so a song moved to another folder can leave the album: "
		if why == "" {
			return words + "not all of the album's other files name them"
		}
		for album := range l.entitiesOf(ctx, model.MergeAlbum, songs) {
			if !l.seesAll(ctx, reader, album) {
				return words + "a file of the album cannot take them"
			}
		}
		return words + l.failureWordsTo(reader, why)
	})
}

// seesAll reports whether a reader may see every song of an album: the reason an
// id stays out names a file of any of them.
func (l *Ingest) seesAll(ctx context.Context, reader *UserCtx, album model.PID) bool {
	if reader == nil || reader.Admin {
		return true
	}
	songs, err := l.membersOf(ctx, model.MergeAlbum, album)
	return err == nil && !slices.ContainsFunc(songs, func(it *model.ItemView) bool {
		_, seen := l.itemInReach(ctx, reader, it.PID)
		return !seen
	})
}

// owedByJoin is the fields of a joined album or group its new songs' files are
// written: those it holds, and an empty one a file of theirs states, which would
// fill the album at the next rescan, where it is an album of others too. The
// write reaches the album's own files too,
// so a field any of them says otherwise, or says more of, is left out. So is one
// a new song's file has several values of, which no undo could give back. A song
// approved to the release before is as new for what the release says, not for what
// a file of another song gave the album.
func (l *Ingest) owedByJoin(ctx context.Context, et model.MergeEntity, pid model.PID, edits approvalEdits) ([]string, error) {
	order := edits.moved()
	facts, err := l.entityFacts(ctx, et, pid)
	if err != nil {
		return nil, err
	}
	members, err := l.membersOf(ctx, et, pid)
	if err != nil {
		return nil, classify(err)
	}
	var fields []string
	for _, field := range releaseFields(et) {
		f := facts[field]
		key, writable := meta.EntityFieldTagKey(et, field)
		if _, ok := model.NormalizeIdentifierField(field, f.Value); !ok || !writable || field == "mbid" && f.Value == "" {
			continue
		}
		if field == "mbid" {
			fields = append(fields, field)
			continue
		}
		lacks, theirs, others := false, true, false
		for _, it := range members {
			vals := l.fileValues(ctx, it, tag.Key(key))
			says := strings.Join(vals, "\x00") == f.Value
			ours := slices.Contains(order, it.PID)
			if !ours && !says && f.approvals() {
				if ours, err = edits.standing.has(ctx, it.PID); err != nil {
					return nil, err
				}
			}
			if ours {
				lacks, theirs = lacks || !says, theirs && len(vals) < 2
			} else {
				theirs, others = theirs && says, true
			}
		}
		if lacks && theirs && (others || f.Value != "") {
			fields = append(fields, field)
		}
	}
	slices.Sort(fields)
	return fields, nil
}

// fileValues is what a song's file says under a tag, nothing where it cannot be
// read.
func (l *Ingest) fileValues(ctx context.Context, it *model.ItemView, key tag.Key) []string {
	doc, err := waxlabel.ParseFile(ctx, string(it.Path), waxlabel.WithUnmeasuredAudio())
	if err != nil {
		return nil
	}
	vals, _ := doc.Get(key)
	return vals
}

// fileLacks reports a song's file that can be read and says nothing under a
// tag.
func (l *Ingest) fileLacks(ctx context.Context, it *model.ItemView, key tag.Key) bool {
	doc, err := waxlabel.ParseFile(ctx, string(it.Path), waxlabel.WithUnmeasuredAudio())
	if err != nil {
		return false
	}
	vals, _ := doc.Get(key)
	return len(vals) == 0
}

// wordsInFile is what a song's file says of its album or group by field, as an
// undo tells it from what the approval wrote there: an id as it stands, any
// other field its first value. nil is for a file that cannot be read.
func (l *Ingest) wordsInFile(ctx context.Context, it *model.ItemView, et model.MergeEntity) map[string]string {
	doc, err := waxlabel.ParseFile(ctx, string(it.Path), waxlabel.WithUnmeasuredAudio())
	if err != nil {
		return nil
	}
	words := map[string]string{}
	for _, field := range releaseFields(et) {
		key, ok := meta.EntityFieldTagKey(et, field)
		vals, _ := doc.Get(tag.Key(key))
		switch {
		case !ok || len(vals) == 0:
		case field == "mbid":
			words[field] = strings.Join(vals, "; ")
		default:
			words[field] = vals[0]
		}
	}
	return words
}

// releaseFields is the fields of an album or release group an approval writes.
func releaseFields(et model.MergeEntity) []string {
	if et == model.MergeReleaseGroup {
		return []string{"mbid", "type"}
	}
	return []string{"mbid", "barcode", "label", "catalog_number", "media", "country"}
}

// songTitles lists songs by title, the first few of them, each once.
func songTitles(songs []heldSong) string {
	var titles []string
	for _, s := range songs {
		if t := strconv.Quote(s.title); !slices.Contains(titles, t) {
			titles = append(titles, t)
		}
	}
	if n := len(titles); n > 6 {
		titles = append(titles[:5], fmt.Sprintf("%d more", n-5))
	}
	return joinWords(titles)
}

// onIt sorts songs by whether they are on the album j holds.
func (l *Ingest) onIt(ctx context.Context, j *heldJoin, songs []heldSong) (on, off []heldSong) {
	for _, s := range songs {
		if it, err := l.lib.Get(ctx, s.pid); err == nil && it.AlbumPID == j.album {
			on = append(on, s)
		} else {
			off = append(off, s)
		}
	}
	return on, off
}

// advice is what somebody who may delete, move and rematch what the library has
// can do, which is no use to another reader.
func advice(reader *UserCtx, words string) string {
	if reader == nil || reader.Admin {
		return words
	}
	return ""
}

// twiceWords says that the album has songs of what was approved twice now.
func (l *Ingest) twiceWords(ctx context.Context, name string, j *heldJoin, readers decisionReaders) decisionWarning {
	on, _ := l.onIt(ctx, j, j.already)
	if len(on) == 0 {
		// Only songs it had not are on it so.
		return decisionWarning{}
	}
	what := "the song"
	if len(on) > 1 {
		what = "those songs"
	}
	return l.wordOfAlbum(ctx, readers, j.album, name+": the library's album of this release already has "+songTitles(on)+
		", and what was approved is on it too, as its names and folder are the album's. So the album has "+what+" twice", " until you delete one of the copies")
}

// apartWords says why an approval's songs are not on the album that holds its
// release, name being what the approval calls their own, and which where some of
// them are.
func (l *Ingest) apartWords(ctx context.Context, cand *reviewCandidateDoc, name string, j *heldJoin, readers decisionReaders) decisionWarning {
	if j != nil && j.beside {
		return l.besideWords(ctx, name, j, readers)
	}
	if j != nil && len(j.already) > 0 {
		has, stays := j.already, "what was approved stays"
		if j.there {
			_, off := l.onIt(ctx, j, j.songs)
			if _, apart := l.onIt(ctx, j, j.already); len(apart) > 0 {
				has = apart
			}
			if stays = songTitles(off) + " stay"; len(off) == 1 {
				stays += "s"
			}
		}
		return l.wordOfAlbum(ctx, readers, j.album, name+": the library's album of this release already has "+songTitles(has)+", so "+stays+" beside it",
			". Delete the copies you do not want, then rematch to put the rest together")
	}
	var album model.PID
	err := l.Reads.withHeld(ctx, func(m *heldMap) {
		if pids := m.byRelease[cand.MBID]; len(pids) > 0 {
			album = pids[0]
		}
	})
	if err != nil || album == "" {
		return everyones(name + ": another album already holds this release, so it is not recorded on this one")
	}
	return l.wordOfAlbum(ctx, readers, album, name+": an album of another library already holds this release, so it is not recorded on this one", "")
}

// wordOfAlbum is a sentence that tells of an album, for those of readers who may
// see it, with what an administrator can do about it. The log has it for the
// rest.
func (l *Ingest) wordOfAlbum(ctx context.Context, readers decisionReaders, album model.PID, words, does string) decisionWarning {
	return readers.word(func(reader *UserCtx) string {
		if reader == nil {
			return words + does
		}
		if seen, err := l.Reads.entityReached(ctx, reader, model.MergeAlbum, album); err != nil || !seen {
			l.log.Info("a review decision's warning of an album its reader may not see", "reader", reader.ID, "warning", words)
			return ""
		}
		return words + advice(reader, does)
	})
}

// undoTitle is an album title nothing else has, which takes a song off an album
// it shares. again is for one its file's own id has put back into the group
// under the first.
func undoTitle(it *model.ItemView, again bool) string {
	title := it.Title + undoTitleEnd(it.PID)
	if again {
		title += " 2"
	}
	return title
}

func undoTitleEnd(pid model.PID) string {
	return singleAlbumSuffix + " " + string(pid[max(0, len(pid)-6):])
}

// underUndoTitle reports whether a song's album title is one undoTitle gave it.
func underUndoTitle(pid model.PID, album string) bool {
	return strings.HasSuffix(strings.TrimSuffix(album, " 2"), undoTitleEnd(pid))
}

// retitle gives a song an album title alone, answering the song as it is then.
func (l *Ingest) retitle(ctx context.Context, it *model.ItemView, title string, opts waxbin.EditOptions) (*model.ItemView, error) {
	if err := l.stopHere("title"); err != nil {
		return nil, err
	}
	res, err := l.lib.EditItemsFields(ctx, []model.ItemFieldEdit{{ItemPID: it.PID, Fields: map[string]string{"album": title}}}, opts)
	if err != nil && (res == nil || len(res.Edited) == 0) {
		return nil, classify(err)
	}
	now, err := l.lib.Get(ctx, it.PID)
	return now, classify(err)
}

// detach takes a song off an album an id holds it on, answering the song as it
// is then: where it was, if its own names and folder keep it there.
func (l *Ingest) detach(ctx context.Context, it *model.ItemView, writeBack bool) (*model.ItemView, error) {
	if err := l.stopHere("detach"); err != nil {
		return nil, err
	}
	_, err := l.lib.Detach(ctx, it.PID, waxbin.DetachOptions{WriteBack: writeBack})
	var wbe *waxbin.WriteBackError
	switch {
	case err == nil, errors.As(err, &wbe):
	case KindOf(classify(err)) == KindInvalid:
		l.log.Info("a song stays on the album its own names and folder make", "item", it.PID, "err", err)
	default:
		return nil, classify(err)
	}
	now, err := l.lib.Get(ctx, it.PID)
	return now, classify(err)
}

// holdReleases holds the albums of releases for one approval or undo at a time:
// two songs approved to one at once would each find nothing to join, and an undo
// could clear the id of an album another song is joining.
func (l *Ingest) holdReleases(ctx context.Context, ids ...string) (release func(), err error) {
	ids = slices.Compact(slices.Sorted(slices.Values(slices.DeleteFunc(ids, func(id string) bool { return id == "" }))))
	var held []func()
	release = func() {
		for _, r := range held {
			r()
		}
		held = nil
	}
	for _, id := range ids {
		r, err := l.releaseLocks.acquire(ctx, id)
		if err != nil {
			release()
			return release, classify(err)
		}
		held = append(held, r)
	}
	return release, nil
}

// stopHere is where a test stops a join or an undo, ahead of a write.
func (l *Ingest) stopHere(what string) error {
	if l.joinStepHook == nil {
		return nil
	}
	return l.joinStepHook(what)
}

// joinedFields is the facts a snapshot kept of the album or group its songs
// joined.
func (s reviewSnapshot) joinedFields(et model.MergeEntity) map[string]reviewFactDoc {
	if s.Join == nil {
		return nil
	}
	return maps.Clone(s.Join.Was[string(et)])
}
