package service

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sync"

	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
)

// How the library holds a candidate's album (InLibraryDTO.Match), the closest
// first: an album recorded as this very release, one of its release group
// recorded as another, and one of its release group recorded as none.
const (
	heldAsRelease = "release"
	heldAsEdition = "edition"
	heldAsAlbum   = "album"
)

var heldCloseness = map[string]int{heldAsRelease: 3, heldAsEdition: 2, heldAsAlbum: 1}

// heldAsk is one entry heldChoices answers for, with its payload.
type heldAsk struct {
	entry   *wdb.ReviewEntry
	payload *reviewPayload
}

// heldChoice is what the library holds of a pending entry's candidates as one
// reader may see it, and what follows from it. The zero value is an entry of
// whose candidates nothing is held.
type heldChoice struct {
	// marks is what is held of each candidate, by index, nil for nothing.
	marks []*InLibraryDTO
	// best is the index of the candidate to take where nobody names one.
	best int
	// again says the album that candidate would join has one of the entry's
	// songs already. Files not in the library yet are not put on another
	// release for it: they would be filed a second time beside the first.
	again bool
	// missing is the releases held that are not among the candidates: those the
	// song was listed on, then those of the candidates' groups, the first
	// candidate's first.
	missing []string
}

// heldChoices answers, by entry id, for the pending music entries with
// candidates among asks, reading the library once for them all. Nothing of it
// is stored, so the next read tells of a decision, an undo, a deletion or a scan
// elsewhere. A mark means that approving the candidate puts the entry's songs
// with that album, so it is narrowed to the libraries they can land in, and the
// entry's own songs are no mark.
func (l *Ingest) heldChoices(ctx context.Context, uc *UserCtx, asks ...heldAsk) (map[string]heldChoice, error) {
	asks = slices.DeleteFunc(slices.Clone(asks), func(a heldAsk) bool {
		return a.entry.Status != reviewPending || a.entry.MediaType != "music" || len(a.payload.Candidates) == 0
	})
	if len(asks) == 0 {
		return nil, nil
	}
	// The albums the candidates may be, by release id and by group id, and the
	// release each is recorded as.
	byRelease, byGroup, recorded := map[string][]model.PID{}, map[string][]model.PID{}, map[model.PID]string{}
	err := l.Reads.withHeld(ctx, func(m *heldMap) {
		note := func(by map[string][]model.PID, id string, pids []model.PID) {
			if _, ok := by[id]; ok || id == "" {
				return
			}
			by[id] = slices.Clone(pids)
			for _, pid := range pids {
				recorded[pid] = m.albums[pid].release
			}
		}
		for _, a := range asks {
			for _, c := range a.payload.Candidates {
				note(byRelease, c.MBID, m.byRelease[c.MBID])
				note(byGroup, c.ReleaseGroupMBID, m.ofGroup(c.ReleaseGroupMBID))
			}
			for _, id := range a.payload.Listed {
				if pids := m.byRelease[id]; len(pids) > 0 {
					note(byRelease, id, pids)
				}
			}
		}
	})
	if err != nil {
		return nil, err
	}
	songs, err := l.songsOn(ctx, uc, recorded)
	if err != nil {
		return nil, err
	}
	// One read of where imports land, for the page.
	imports := sync.OnceValue(func() []model.PID { return l.importsLand(ctx) })
	out := make(map[string]heldChoice, len(asks))
	for _, a := range asks {
		beside := landing{libs: landsIn(a.entry, imports), own: ownTracks(a.payload)}
		// The song's own releases first: a group's may lack it.
		listed := slices.DeleteFunc(slices.Clone(a.payload.Listed), func(id string) bool {
			return !slices.ContainsFunc(byRelease[id], func(pid model.PID) bool { return len(beside.songs(songs[pid])) > 0 })
		})
		out[a.entry.ID] = chooseHeld(a.payload, listed, func(c *reviewCandidateDoc) (held []heldOn) {
			for _, pid := range slices.Concat(byRelease[c.MBID], byGroup[c.ReleaseGroupMBID]) {
				if on := beside.songs(songs[pid]); len(on) > 0 {
					held = append(held, heldOn{recorded[pid], on})
				}
			}
			return held
		})
	}
	return out, nil
}

// heldChoice is heldChoices for one entry.
func (l *Ingest) heldChoice(ctx context.Context, uc *UserCtx, e *wdb.ReviewEntry, payload *reviewPayload) (heldChoice, error) {
	all, err := l.heldChoices(ctx, uc, heldAsk{e, payload})
	return all[e.ID], err
}

// heldBests is the choice of each pending music entry among rows in one line,
// by entry id, marked with what uc may see the library holds of it. A read that
// fails leaves each its ranked best, unmarked.
func (l *Ingest) heldBests(ctx context.Context, uc *UserCtx, rows ...wdb.ReviewEntry) map[string]*CandidateSummaryDTO {
	var asks []heldAsk
	for i := range rows {
		// A decided entry's payload is not parsed.
		payload := &reviewPayload{}
		if rows[i].Status == reviewPending && json.Unmarshal([]byte(rows[i].Payload), payload) == nil {
			asks = append(asks, heldAsk{&rows[i], payload})
		}
	}
	held, err := l.heldChoices(ctx, uc, asks...)
	if err != nil {
		l.log.Warn("reading what the library holds of the queue's candidates", "err", err)
	}
	out := make(map[string]*CandidateSummaryDTO, len(held))
	for _, a := range asks {
		if h, ok := held[a.entry.ID]; ok {
			out[a.entry.ID] = h.summary(a.payload)
		}
	}
	return out
}

// summary is the choice in one line.
func (h heldChoice) summary(payload *reviewPayload) *CandidateSummaryDTO {
	c := payload.Candidates[h.best]
	return &CandidateSummaryDTO{MBID: c.MBID, Title: c.Title, Artist: c.Artist, Year: c.Year,
		SimilarityPct: c.SimilarityPct, InLibrary: h.marks[h.best]}
}

// heldOn is an album an entry's songs could join, by the release it is recorded
// as, with the songs on it.
type heldOn struct {
	release string
	songs   []*model.ItemView
}

// chooseHeld marks an entry's candidates and makes its choice, given the
// releases held of those its song was listed on, and the albums held of a
// candidate's release or its group.
func chooseHeld(payload *reviewPayload, listed []string, held func(*reviewCandidateDoc) []heldOn) heldChoice {
	out := heldChoice{marks: make([]*InLibraryDTO, len(payload.Candidates))}
	stored, settled := map[string]bool{}, map[string]bool{}
	for _, c := range payload.Candidates {
		stored[c.MBID] = true
	}
	for _, id := range listed {
		if !stored[id] {
			out.missing = append(out.missing, id)
		}
	}
	for i := range payload.Candidates {
		c := &payload.Candidates[i]
		for _, a := range held(c) {
			kind := heldAsEdition
			switch {
			case a.release == c.MBID:
				kind = heldAsRelease
				settled[c.ReleaseGroupMBID] = true
			case a.release == "":
				kind = heldAsAlbum
			case !stored[a.release] && !slices.Contains(out.missing, a.release):
				out.missing = append(out.missing, a.release)
			}
			was := out.marks[i]
			if was == nil || cmp.Or(heldCloseness[kind]-heldCloseness[was.Match], len(a.songs)-was.TrackCount) > 0 {
				out.marks[i] = &InLibraryDTO{Match: kind, TrackCount: len(a.songs), HeldTracks: len(heldFiles(payload, c, a.songs, kind == heldAsRelease))}
			}
		}
	}
	// Where one of a group is held itself, its near-identical siblings need
	// not say so too.
	ranked := make([]match.Contender, len(payload.Candidates))
	for i, c := range payload.Candidates {
		if m := out.marks[i]; m != nil && m.Match != heldAsRelease && settled[c.ReleaseGroupMBID] {
			out.marks[i] = nil
		}
		ranked[i] = contender(c)
		ranked[i].Joins = out.marks[i].joins()
	}
	// Songs that are in the library already may stand beside an album that has
	// them, as another edition. New ones go by the albums whatever is on them.
	if anyLanded(payload.Tracks) {
		for i := range ranked {
			ranked[i].Joins = ranked[i].Joins && out.marks[i].HeldTracks == 0
		}
	}
	out.best = match.PreferHeld(ranked, payload.Tagged)
	out.again = out.marks[out.best].joins() && out.marks[out.best].HeldTracks > 0
	return out
}

// joins reports whether approving the candidate marked m puts the entry's songs
// on the album m tells of.
func (m *InLibraryDTO) joins() bool { return m != nil && m.Match == heldAsRelease }

// contender is a stored candidate as match.PreferHeld weighs it.
func contender(c reviewCandidateDoc) match.Contender {
	out := match.Contender{MBID: c.MBID, Recordings: make(map[int]string, len(c.Pairings)),
		Whole: len(c.MissingTitles) == 0 && len(c.ExtraIndexes) == 0}
	components := make([]match.Component, len(c.Components))
	for i, d := range c.Components {
		components[i] = match.Component(d)
	}
	out.Distance = match.WithoutMissing(components)
	for _, p := range c.Pairings {
		out.Recordings[p.TrackIndex] = p.RecordingMBID
	}
	return out
}

// heldFiles is which of an entry's files, by index, pair under candidate c to a
// song an album has already: by its recording and, on the release itself, by
// its disc and track number too. A file the library held before the entry
// brings no second one.
func heldFiles(payload *reviewPayload, c *reviewCandidateDoc, songs []*model.ItemView, itself bool) []int {
	var out []int
	for _, p := range c.Pairings {
		if p.TrackIndex < 0 || p.TrackIndex >= len(payload.Tracks) || payload.Tracks[p.TrackIndex].heldBefore() {
			continue
		}
		if slices.ContainsFunc(songs, func(it *model.ItemView) bool {
			if p.RecordingMBID != "" && it.MBID == p.RecordingMBID {
				return true
			}
			// A song that names no disc is on the only one.
			disc := it.DiscNo == p.Disc || c.MediaCount <= 1 && min(it.DiscNo, p.Disc) == 0
			return itself && it.TrackNo > 0 && it.TrackNo == p.Position && disc
		}) {
			out = append(out, p.TrackIndex)
		}
	}
	return out
}

// songsOn is the songs on the albums that uc may see and whose files are there,
// by album, in one read.
func (l *Ingest) songsOn(ctx context.Context, uc *UserCtx, albums map[model.PID]string) (map[model.PID][]*model.ItemView, error) {
	if len(albums) == 0 {
		return nil, nil
	}
	if l.heldSongsHook != nil {
		l.heldSongsHook()
	}
	pids := make([]string, 0, len(albums))
	for pid := range albums {
		pids = append(pids, string(pid))
	}
	slices.Sort(pids)
	// By album alone: a kind beside it, or the caller's libraries, would send
	// the read over every song there is.
	items, err := l.lib.Query(ctx, visibleItems().WhereNode(inSet("album_pid", pids)).
		WhereNode(l.Grants.contentRuleNode(ctx, uc)).Build(), "")
	if err != nil {
		return nil, classify(err)
	}
	out := make(map[model.PID][]*model.ItemView, len(albums))
	for _, it := range items {
		if hasCopy(it) && l.Grants.viewVisible(ctx, uc, it) {
			out[it.AlbumPID] = append(out[it.AlbumPID], it)
		}
	}
	return out, nil
}

// landing is where an entry's songs can land and which songs are its own.
type landing struct {
	libs []model.PID
	own  []string
}

// songs is those of an album's songs an entry's would join.
func (w landing) songs(items []*model.ItemView) []*model.ItemView {
	var out []*model.ItemView
	for _, it := range items {
		if slices.Contains(w.libs, it.LibraryPID) && !slices.Contains(w.own, string(it.PID)) {
			out = append(out, it)
		}
	}
	return out
}

// landsIn is the library a match's songs are in, and for an import those imports
// answers.
func landsIn(e *wdb.ReviewEntry, imports func() []model.PID) []model.PID {
	if e.Kind == reviewKindImport || e.LibraryPID == "" {
		return imports()
	}
	if prefix, pid, ok := parseAPIPID(e.LibraryPID); ok && prefix == PrefixLibrary {
		return []model.PID{pid}
	}
	return []model.PID{model.PID(e.LibraryPID)}
}

// importsLand is where the catalog puts an imported song: the managed libraries
// that take music. The library an entry names only governs the import
// (UploadTargets), and often is a collection that is scanned alone.
func (l *Ingest) importsLand(ctx context.Context) []model.PID {
	libs, err := l.lib.Libraries(ctx)
	if err != nil {
		l.log.Warn("reading where imports land", "err", err)
		return nil
	}
	var out []model.PID
	for _, lib := range libs {
		if lib.Mode == model.ModeManaged && (lib.Media == "" || lib.Media.Accepts(model.KindTrack)) {
			out = append(out, lib.PID)
		}
	}
	return out
}

// entryReader is who an entry's choice is made for where nobody is there to
// decide it: its uploader, and with none left an administrator, as they alone
// read it then.
func (l *Ingest) entryReader(ctx context.Context, e *wdb.ReviewEntry) *UserCtx {
	return cmp.Or(l.decisionReadersOf(ctx, nil, e).uploader, &UserCtx{Admin: true, AllLibraries: true})
}

// heldForEntry is what the library holds as one entry's songs may join it, for
// the engine (match.HeldReleases): what heldChoices would mark.
type heldForEntry struct {
	l      *Ingest
	ctx    context.Context
	reader *UserCtx
	beside landing
}

func (l *Ingest) heldFor(ctx context.Context, e *wdb.ReviewEntry, payload *reviewPayload) heldForEntry {
	return heldForEntry{l: l, ctx: ctx, reader: l.entryReader(ctx, e), beside: landing{
		libs: landsIn(e, func() []model.PID { return l.importsLand(ctx) }), own: ownTracks(payload),
	}}
}

func (h heldForEntry) Holds(releaseMBID string) bool {
	return len(h.recorded(func(m *heldMap) []model.PID { return m.byRelease[releaseMBID] })) > 0
}

func (h heldForEntry) OfGroup(groupMBID string) []string {
	return h.recorded(func(m *heldMap) []model.PID { return m.ofGroup(groupMBID) })
}

// recorded is the releases the albums which picks are recorded as, those the
// entry's songs could join. A read that fails holds nothing: it is an offer
// lost.
func (h heldForEntry) recorded(which func(*heldMap) []model.PID) []string {
	albums := map[model.PID]string{}
	err := h.l.Reads.withHeld(h.ctx, func(m *heldMap) {
		for _, pid := range which(m) {
			if id := m.albums[pid].release; id != "" {
				albums[pid] = id
			}
		}
	})
	var songs map[model.PID][]*model.ItemView
	if err == nil {
		songs, err = h.l.songsOn(h.ctx, h.reader, albums)
	}
	if err != nil {
		h.l.log.Warn("reading which releases the library holds for an entry", "err", err)
		return nil
	}
	var out []string
	for pid, id := range albums {
		if len(h.beside.songs(songs[pid])) > 0 && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}
