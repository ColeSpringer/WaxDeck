package service

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxbin/waxerr"
)

// heldMap is which albums and release groups of the catalog hold which
// MusicBrainz ids, with each album's year and group and who the group is by. It
// says nothing of songs:
// an album's row outlives its songs in the trash, and one put on an album, or
// moved to another library, moves no row of the album's.
type heldMap struct {
	albums map[model.PID]recordedAlbum
	groups map[model.PID]recordedGroup
	// artists is the names of those a group is by.
	artists map[model.PID]string
	// The same the other way round: by release id, by release group id, a
	// release group's albums and an artist's release groups.
	byRelease, byGroupID map[string][]model.PID
	members, byArtist    map[model.PID][]model.PID
}

// recordedAlbum is one album of a heldMap: the release it is recorded as, "" for
// none.
type recordedAlbum struct {
	release string
	group   model.PID
	year    int
}

// recordedGroup is one release group of a heldMap: its own id and who it is by,
// "" for none.
type recordedGroup struct {
	mbid   string
	artist model.PID
}

func newHeldMap() *heldMap {
	return &heldMap{albums: map[model.PID]recordedAlbum{}, groups: map[model.PID]recordedGroup{}, artists: map[model.PID]string{},
		byRelease: map[string][]model.PID{}, byGroupID: map[string][]model.PID{},
		members: map[model.PID][]model.PID{}, byArtist: map[model.PID][]model.PID{}}
}

// setAlbum files an album as the catalog has it now, nil for one it has no
// more.
func (m *heldMap) setAlbum(pid model.PID, e *read.EntityInfo) {
	was := m.albums[pid]
	delete(m.albums, pid)
	takeOff(m.byRelease, was.release, pid)
	takeOff(m.members, was.group, pid)
	if e == nil {
		return
	}
	m.albums[pid] = recordedAlbum{release: e.MBID, group: e.ReleaseGroupPID, year: e.Year}
	putUnder(m.byRelease, e.MBID, pid)
	putUnder(m.members, e.ReleaseGroupPID, pid)
}

// setGroup is setAlbum for a release group.
func (m *heldMap) setGroup(pid model.PID, e *read.EntityInfo) {
	was := m.groups[pid]
	delete(m.groups, pid)
	takeOff(m.byGroupID, was.mbid, pid)
	takeOff(m.byArtist, was.artist, pid)
	if e == nil {
		return
	}
	m.groups[pid] = recordedGroup{mbid: e.MBID, artist: e.ArtistPID}
	putUnder(m.byGroupID, e.MBID, pid)
	putUnder(m.byArtist, e.ArtistPID, pid)
}

// artistOf names the artist an album's release group is filed under, the first
// of several.
func (m *heldMap) artistOf(album recordedAlbum) string {
	return m.artists[m.groups[album.group].artist]
}

// putUnder adds pid to what by holds under key, where there is one.
func putUnder[K ~string](by map[K][]model.PID, key K, pid model.PID) {
	if key != "" {
		by[key] = append(by[key], pid)
	}
}

// takeOff takes pid off what by holds under key.
func takeOff[K ~string](by map[K][]model.PID, key K, pid model.PID) {
	if left := slices.DeleteFunc(by[key], func(p model.PID) bool { return p == pid }); len(left) > 0 {
		by[key] = left
	} else {
		delete(by, key)
	}
}

// ofGroup is the albums of the release groups holding a group id.
func (m *heldMap) ofGroup(groupMBID string) []model.PID {
	var out []model.PID
	for _, g := range m.byGroupID[groupMBID] {
		out = append(out, m.members[g]...)
	}
	return out
}

// heldReleases keeps a heldMap in step with the catalog's change log, read as
// catalogWatch reads it: an album, release group or artist a row names is read
// again, a group's albums and an artist's groups with it, since merging two
// moves what one of them had without a row for each. A log pruned past the last
// look or too far ahead of it, and a catalog replaced since, have the map read
// whole again. A look that fails moves nothing.
type heldReleases struct {
	mu  sync.Mutex
	m   *heldMap // nil before the first look
	gen int64
	seq int64 // read to here
	// began is when the last good look started, whose answer a caller that
	// arrived before it takes.
	began time.Time
}

// withHeld calls use with what the catalog holds as it stands. use runs under
// the map's lock, so it reads nothing but the map, and keeps no part of it.
func (l *Reads) withHeld(ctx context.Context, use func(*heldMap)) error {
	arrived := time.Now()
	h := &l.held
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.m == nil || !h.began.After(arrived) {
		began := time.Now()
		if err := l.lookHeld(ctx, h); err != nil {
			return classify(err)
		}
		h.began = began
	}
	use(h.m)
	return nil
}

// lookHeld catches the map up with the change log.
func (l *Reads) lookHeld(ctx context.Context, h *heldReleases) error {
	head, err := l.latestChangeSeq(ctx)
	if err != nil {
		return err
	}
	gen := l.library.catalogGeneration()
	if h.m == nil || h.gen != gen || head < h.seq {
		return l.buildHeld(ctx, h, gen, head)
	}
	seq, albums, groups, artists := h.seq, map[model.PID]bool{}, map[model.PID]bool{}, map[model.PID]bool{}
	for pages := 0; seq < head; pages++ {
		if pages == catalogWatchPages {
			return l.buildHeld(ctx, h, gen, head)
		}
		rows, err := l.changesSince(ctx, seq)
		if waxerr.CodeOf(err) == waxerr.CodeNotFound {
			return l.buildHeld(ctx, h, gen, head)
		}
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for _, ch := range rows {
			switch ch.EntityType {
			case model.ChangeCatalog:
				return l.buildHeld(ctx, h, gen, head)
			case string(read.EntityAlbum):
				albums[ch.EntityPID] = true
			case string(read.EntityReleaseGroup):
				groups[ch.EntityPID] = true
				for _, pid := range h.m.members[ch.EntityPID] {
					albums[pid] = true
				}
			case string(read.EntityArtist):
				artists[ch.EntityPID] = true
				for _, pid := range h.m.byArtist[ch.EntityPID] {
					groups[pid] = true
				}
			}
			seq = ch.Seq
		}
	}
	albumsNow, err := l.lib.EntityByPIDs(ctx, read.EntityAlbum, slices.Collect(maps.Keys(albums)))
	if err != nil {
		return err
	}
	groupsNow, err := l.lib.EntityByPIDs(ctx, read.EntityReleaseGroup, slices.Collect(maps.Keys(groups)))
	if err != nil {
		return err
	}
	for _, g := range groupsNow {
		if _, named := h.m.artists[g.ArtistPID]; !named && g.ArtistPID != "" {
			artists[g.ArtistPID] = true
		}
	}
	artistsNow, err := l.lib.EntityByPIDs(ctx, read.EntityArtist, slices.Collect(maps.Keys(artists)))
	if err != nil {
		return err
	}
	for pid := range albums {
		h.m.setAlbum(pid, albumsNow[pid])
	}
	for pid := range groups {
		h.m.setGroup(pid, groupsNow[pid])
	}
	h.m.setArtists(artistsNow)
	h.seq = seq
	return nil
}

// setArtists takes the names just read, and lets go of an artist no group is by
// any more.
func (m *heldMap) setArtists(now map[model.PID]*read.EntityInfo) {
	for pid, e := range now {
		if e != nil {
			m.artists[pid] = e.Name
		}
	}
	maps.DeleteFunc(m.artists, func(pid model.PID, _ string) bool { return len(m.byArtist[pid]) == 0 })
}

// buildHeld reads the map whole. head was read before it, so what is written
// meanwhile is read again at the next look.
func (l *Reads) buildHeld(ctx context.Context, h *heldReleases, gen, head int64) error {
	m := newHeldMap()
	for kind, set := range map[read.EntityKind]func(model.PID, *read.EntityInfo){
		read.EntityAlbum: m.setAlbum, read.EntityReleaseGroup: m.setGroup,
	} {
		for cursor := read.Cursor(""); ; {
			page, err := l.lib.EntityPage(ctx, kind, cursor, 1000)
			if err != nil {
				return err
			}
			for _, e := range page.Entities {
				set(e.PID, e)
			}
			if !page.HasMore {
				break
			}
			cursor = page.Next
		}
	}
	artists, err := l.lib.EntityByPIDs(ctx, read.EntityArtist, slices.Collect(maps.Keys(m.byArtist)))
	if err != nil {
		return err
	}
	m.setArtists(artists)
	h.m, h.gen, h.seq = m, gen, head
	return nil
}

// albumHolding is the album of library recorded as exactly the release, else
// one whose every song is in the trash: its row holds the id still, and refuses
// it to any other album. "" where there is none.
func (l *Reads) albumHolding(ctx context.Context, library model.PID, releaseMBID string) (model.PID, error) {
	var pids []model.PID
	if err := l.withHeld(ctx, func(m *heldMap) { pids = slices.Clone(m.byRelease[releaseMBID]) }); err != nil || len(pids) == 0 {
		return "", err
	}
	infos, err := l.lib.EntityByPIDs(ctx, read.EntityAlbum, pids)
	if err != nil {
		return "", classify(err)
	}
	var emptied model.PID
	for _, pid := range pids {
		switch e := infos[pid]; {
		case e == nil || e.MBID != releaseMBID:
		case slices.Contains(e.PrimaryLibraryPIDs, library):
			return pid, nil
		case e.ItemCount == 0:
			emptied = pid
		}
	}
	return emptied, nil
}
