package service

import (
	"cmp"
	"context"
	"fmt"
	"maps"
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
	// that join it: under the release's own a song would read otherwise than the
	// rest. None where it holds the entry's songs alone, which take the release's.
	names *albumNames
	// songs is those the match pairs, and already the ones of them it has: a
	// second copy of one would be listed twice, so nothing joins then.
	songs, already []heldSong
	// there is for one of those the release's names put on it all the same, in a
	// folder of the album's: no album title of its own could be the release's.
	there bool
}

// heldSong is a song of an entry, as the release titles it, and its item once its
// file landed.
type heldSong struct {
	title string
	pid   model.PID
}

// takes reports whether an approved song goes on the album.
func (j *heldJoin) takes(it *model.ItemView) bool {
	return j != nil && len(j.already) == 0 && slices.Contains(j.libs, it.LibraryPID)
}

// landed is an approval's songs that the release's names alone put on an album
// that has one of them already (heldJoin.there).
func (l *Ingest) landed(ctx context.Context, j *heldJoin, order []model.PID) (map[model.PID]model.PID, error) {
	out := map[model.PID]model.PID{}
	for _, pid := range order {
		if it, err := l.lib.Get(ctx, pid); err != nil {
			return nil, classify(err)
		} else if it.AlbumPID == j.album {
			out[pid] = j.album
		}
	}
	return out, nil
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
		if j.names, err = l.albumNames(ctx, j.album, others, cand); err != nil {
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

// gather is where an approval's songs go that are on several albums of a library,
// each in a folder of its own: only one can hold the release. It is the first that
// has no song nobody approved, one of the release's group (groupMBID) where there is
// one.
func (l *Ingest) gather(ctx context.Context, edits approvalEdits, groupMBID string) (map[model.PID]model.PID, error) {
	var onto *model.ItemView
	var landed []*model.ItemView
	of := func(it *model.ItemView) bool { return it.ReleaseGroupMBID != "" && it.ReleaseGroupMBID == groupMBID }
	asked := map[model.PID]bool{}
	for _, pid := range edits.order {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return nil, classify(err)
		}
		if it.AlbumPID == "" {
			continue
		}
		landed = append(landed, it)
		if asked[it.AlbumPID] || onto != nil && (of(onto) || !of(it)) {
			continue
		}
		asked[it.AlbumPID] = true
		if apart, err := l.approvedApart(ctx, model.MergeAlbum, it.AlbumPID, edits.order, edits.standing); err != nil {
			return nil, err
		} else if !apart {
			onto = it
		}
	}
	out := map[model.PID]model.PID{}
	for _, it := range landed {
		if onto != nil && it.AlbumPID != onto.AlbumPID && it.LibraryPID == onto.LibraryPID {
			out[it.PID] = onto.AlbumPID
		}
	}
	return out, nil
}

// alongWith is the songs the match pairs with nothing that go where the others
// go, since the album they share with them goes whole, noted in edits and the
// snapshot as those are. None does from an album where one of them doubles a song
// the match takes: the others leave that one by one.
func (l *Ingest) alongWith(ctx context.Context, j *heldJoin, cand *reviewCandidateDoc, edits approvalEdits, payload *reviewPayload, snap *reviewSnapshot) []model.PID {
	var out []*model.ItemView
	parts := map[model.PID]bool{}
	for _, pid := range itemPIDs(ownTracks(payload)) {
		it, err := l.lib.Get(ctx, pid)
		if edits.before[pid] != nil || err != nil || it.AlbumPID == j.album || !slices.ContainsFunc(edits.order, func(o model.PID) bool {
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
	var along []model.PID
	for _, it := range out {
		if parts[it.AlbumPID] {
			continue
		}
		along = append(along, it.PID)
		edits.before[it.PID] = it
		l.noteLocks(ctx, snap, it.PID)
		snap.record(string(it.PID), "album", it.Album, it.Album)
	}
	return along
}

// placedBy is the album each of an approval's songs goes on with its fields: j's,
// or off one of another release that others are on, where an id holds it whatever
// it is called. With those on j's go the songs they leave behind that another
// approval put to the release, which waited for them.
func (l *Ingest) placedBy(ctx context.Context, j *heldJoin, edits approvalEdits, release string) (map[model.PID]model.AlbumTarget, error) {
	out, left := map[model.PID]model.AlbumTarget{}, map[model.PID]bool{"": true}
	for _, pid := range edits.moved() {
		it := edits.before[pid]
		if j.takes(it) {
			out[pid] = model.AlbumTarget{On: j.album}
			if left[it.AlbumPID] || it.AlbumPID == j.album {
				continue
			}
			left[it.AlbumPID] = true
			there, err := l.membersOf(ctx, model.MergeAlbum, it.AlbumPID)
			if err != nil {
				return nil, classify(err)
			}
			for _, o := range there {
				if slices.Contains(edits.moved(), o.PID) {
					continue
				}
				if put, err := edits.standing.has(ctx, o.PID); err != nil {
					return nil, err
				} else if put {
					out[o.PID] = model.AlbumTarget{On: j.album}
				}
			}
			continue
		}
		if release == "" || it.AlbumMBID == "" || it.AlbumMBID == release {
			continue
		}
		shared, err := l.entityHoldsOthers(ctx, model.MergeAlbum, it.AlbumPID, edits.moved())
		if err != nil {
			return nil, classify(err)
		}
		if shared {
			out[pid] = model.AlbumTarget{Off: true}
		}
	}
	return out, nil
}

// putOn puts songs on albums, whatever their names and folders say, with the ids
// the album's own files name in theirs where opts writes them.
func (l *Ingest) putOn(ctx context.Context, album map[model.PID]model.PID, opts waxbin.EditOptions, readers decisionReaders) ([]decisionWarning, error) {
	batch := make([]model.ItemFieldEdit, 0, len(album))
	for _, pid := range slices.Sorted(maps.Keys(album)) {
		batch = append(batch, model.ItemFieldEdit{ItemPID: pid, Album: model.AlbumTarget{On: album[pid]}})
	}
	if len(batch) == 0 {
		return nil, nil
	}
	if err := l.stopHere("put on"); err != nil {
		return nil, err
	}
	res, err := l.lib.EditItemsFields(ctx, batch, opts)
	if err != nil && (res == nil || len(res.Edited) == 0) {
		return nil, classify(err)
	}
	return readers.words(func(reader *UserCtx) []string { return l.writeBackWarnings(ctx, reader, res, err) }), nil
}

// payGiven writes into the files of an approval's songs what they owe of the album
// and the group they are on now: what somebody or an approval gave those. The write
// reaches every file there, so what one of a song nobody approved to the release owes
// too stays out: nobody asked for that one to be written. failed is the ones whose files
// just refused the release, which is said already.
func (l *Ingest) payGiven(ctx context.Context, edits approvalEdits, failed map[model.PID]bool, readers decisionReaders) ([]decisionWarning, error) {
	var warnings []decisionWarning
	songs := edits.moved()
	for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
		on := l.entitiesOf(ctx, et, songs)
		for _, pid := range slices.Sorted(maps.Keys(on)) {
			if failed[pid] {
				continue
			}
			there, err := l.membersOf(ctx, et, pid)
			if err != nil {
				return warnings, classify(err)
			}
			pay, theirs := map[string]bool{}, map[string]bool{}
			for _, it := range there {
				drift, err := l.itemWriteDrift(ctx, it)
				if err != nil {
					return warnings, err
				}
				for _, key := range drift.owed {
					of, field := owedFact(key)
					if of != et {
						continue
					}
					ours := slices.Contains(songs, it.PID)
					if !ours {
						if ours, err = edits.standing.has(ctx, it.PID); err != nil {
							return warnings, err
						}
					}
					pay[field], theirs[field] = true, theirs[field] || !ours
				}
			}
			maps.DeleteFunc(pay, func(field string, _ bool) bool { return theirs[field] })
			if len(pay) == 0 {
				continue
			}
			if err := l.stopHere("given"); err != nil {
				return warnings, err
			}
			it, err := l.lib.Get(ctx, on[pid][0])
			if err != nil {
				return warnings, classify(err)
			}
			w, err := l.tagWarnings(ctx, readers, l.payOwedFacts(ctx, it, et, slices.Sorted(maps.Keys(pay))))
			if warnings = append(warnings, w...); err != nil {
				return warnings, err
			}
		}
	}
	return warnings, nil
}

// pinsFollow moves the home pins of each album the approval left with no songs to
// the one those are on, gives that its stars and ratings (marksFollow), and keeps in the
// snapshot whose they were, for the undo to bring them back.
func (l *Ingest) pinsFollow(ctx context.Context, edits approvalEdits, snap *reviewSnapshot) error {
	seen := map[model.PID]bool{"": true}
	for _, pid := range edits.moved() {
		was := edits.before[pid].AlbumPID
		it, err := l.lib.Get(ctx, pid)
		if err != nil || seen[was] || it.AlbumPID == was || it.AlbumPID == "" {
			continue
		}
		seen[was] = true
		if left, err := l.membersOf(ctx, model.MergeAlbum, was); err != nil {
			return classify(err)
		} else if slices.ContainsFunc(left, hasCopy) {
			continue
		}
		d := reviewPinsDoc{Album: string(was), To: string(it.AlbumPID), Stars: map[string]int64{}, Ratings: map[string]int64{}}
		d.Of = l.repointAlbumPins(ctx, d.Album, d.To, nil)
		if err := l.marksFollow(ctx, was, it.AlbumPID, d); err != nil {
			l.log.Warn("starring and rating the album an approval put songs on", "from", d.Album, "to", d.To, "err", err)
		}
		if len(d.Of) > 0 || len(d.Stars) > 0 || len(d.Ratings) > 0 {
			snap.Pins = append(snap.Pins, d)
		}
	}
	return nil
}

// pinsBack is [Ingest.pinsFollow] undone.
func (l *Ingest) pinsBack(ctx context.Context, snap reviewSnapshot) {
	for _, p := range snap.Pins {
		i := slices.IndexFunc(snap.Left, func(d reviewEntityDoc) bool { return d.Type == model.MergeAlbum && d.PID == p.Album })
		if i < 0 {
			continue
		}
		for album := range l.entitiesOf(ctx, model.MergeAlbum, itemPIDs(snap.Left[i].Items)) {
			if string(album) != p.To {
				if len(p.Of) > 0 {
					l.repointAlbumPins(ctx, p.To, string(album), p.Of)
				}
				if err := l.marksBack(ctx, p); err != nil {
					l.log.Warn("taking an approval's stars and ratings off an album", "album", p.To, "err", err)
				}
				break
			}
		}
	}
}

// marksFollow stars and rates an album for each account as that has one left with no
// songs, which keeps its own, but where the account has given the album one itself. Each
// is noted in d. A star keeps its time, and so its place among the favourites.
func (l *Ingest) marksFollow(ctx context.Context, from, to model.PID, d reviewPinsDoc) error {
	// Past what the account said of the album last, which the catalog holds over an older word.
	past := func(at, last int64) *int64 { at = max(at, last+1); return &at }
	return l.db.EachUser(ctx, func(u *wdb.User) error {
		user := model.PID(l.Identity.catalogPID(u))
		had, err := l.lib.EntityPlayState(ctx, user, model.MergeAlbum, from)
		if KindOf(classify(err)) == KindNotFound || err == nil && !had.Starred && !had.HasRating {
			return nil
		}
		if err != nil {
			return err
		}
		now, err := l.lib.EntityPlayState(ctx, user, model.MergeAlbum, to)
		if err != nil {
			return err
		}
		if had.Starred && !now.Starred {
			at := past(had.StarredAt, now.StarredChangedAt)
			if _, err := l.lib.SetEntityStar(ctx, user, model.MergeAlbum, to, true, at); err != nil {
				return err
			}
			d.Stars[u.ID] = *at
		}
		if had.HasRating && !now.HasRating {
			at := past(had.RatingChangedAt, now.RatingChangedAt)
			if _, err := l.lib.SetEntityRating(ctx, user, model.MergeAlbum, to, &had.Rating, at); err != nil {
				return err
			}
			d.Ratings[u.ID] = *at
		}
		if d.Stars[u.ID] != 0 || d.Ratings[u.ID] != 0 {
			l.emitUserEvent(ctx, u.ID, eventEntityState, apiPID(PrefixAlbum, to))
		}
		return nil
	})
}

// marksBack is [Ingest.marksFollow] undone, but for what an account changed since.
func (l *Ingest) marksBack(ctx context.Context, p reviewPinsDoc) error {
	if len(p.Stars) == 0 && len(p.Ratings) == 0 {
		return nil
	}
	album := model.PID(p.To)
	return l.db.EachUser(ctx, func(u *wdb.User) error {
		star, rating := p.Stars[u.ID], p.Ratings[u.ID]
		if star == 0 && rating == 0 {
			return nil
		}
		user := model.PID(l.Identity.catalogPID(u))
		now, err := l.lib.EntityPlayState(ctx, user, model.MergeAlbum, album)
		if KindOf(classify(err)) == KindNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		changed := false
		if now.Starred && now.StarredChangedAt == star {
			star++
			if changed, err = l.lib.SetEntityStar(ctx, user, model.MergeAlbum, album, false, &star); err != nil {
				return err
			}
		}
		if now.HasRating && now.RatingChangedAt == rating {
			rating++
			cleared, err := l.lib.SetEntityRating(ctx, user, model.MergeAlbum, album, nil, &rating)
			if err != nil {
				return err
			}
			changed = changed || cleared
		}
		if changed {
			l.emitUserEvent(ctx, u.ID, eventEntityState, apiPID(PrefixAlbum, album))
		}
		return nil
	})
}

// repointAlbumPins moves the home pins of an album, of the accounts named or with
// nil of all, answering whose moved.
func (l *Ingest) repointAlbumPins(ctx context.Context, from, to string, of []string) []string {
	who, err := l.repointHomePins(ctx, []wdb.PinMove{{From: apiPID(PrefixAlbum, model.PID(from)), To: apiPID(PrefixAlbum, model.PID(to)), Of: of}})
	if err != nil {
		l.log.Warn("moving the home pins of an album whose songs moved", "from", from, "to", to, "err", err)
	}
	return who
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

// albumNames is what an album is called, as songs of it state it. Where they state
// no album artist it is the one its group is credited to, and what the library does
// not know of it is cand's.
func (l *Ingest) albumNames(ctx context.Context, album model.PID, songs []*model.ItemView, cand *reviewCandidateDoc) (*albumNames, error) {
	al, err := l.lib.EntityByPID(ctx, read.EntityAlbum, album)
	if err != nil {
		return nil, classify(err)
	}
	names := &albumNames{Title: al.Name, Artist: cand.Artist, Year: cmp.Or(al.Year, ownYear(cand)), Compilation: cand.Compilation}
	if i := slices.IndexFunc(songs, func(it *model.ItemView) bool { return it.AlbumArtist != "" }); i >= 0 {
		names.Artist = songs[i].AlbumArtist
		// Of a list the field cannot say, the first, which files a song alike.
		by, err := l.creditState(ctx, songs[i].PID, model.RoleAlbumArtist)
		if err != nil {
			return nil, classify(err)
		}
		if len(by.Names) > 1 && !sameArtists(identity.SplitPerformerCredit(names.Artist), by.Names) {
			names.Artist = by.Names[0]
		}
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
		names.Artist = by.Name
	}
	return names, nil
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

func idKey(key string) bool {
	return key == string(tag.MBReleaseID) || key == string(tag.MBReleaseGroupID)
}

// idsOutWords says that the ids of the album songs are on are not in their
// files, and why: what a write refused for.
func (l *Ingest) idsOutWords(ctx context.Context, name string, songs []model.PID, why string, readers decisionReaders) decisionWarning {
	return readers.word(func(reader *UserCtx) string {
		words := name + ": the release's MusicBrainz ids are not in the files of what was approved: "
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
// undo tells it from what the approval wrote there: an id as it stands, and the
// other fields as the catalog reads them. nil is for a file that cannot be read.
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
		case field == "label", field == "catalog_number":
			words[field] = model.JoinEditionValues(vals)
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
	return []string{"mbid", "barcode", "label", "catalog_number", "country"}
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

// stopHere is where a test stops an approval or an undo, ahead of a write.
func (l *Ingest) stopHere(what string) error {
	if l.joinStepHook == nil {
		return nil
	}
	return l.joinStepHook(what)
}
