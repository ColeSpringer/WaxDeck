package service

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/model"
)

// approvalEdits is what an approval writes on the entry's own items: order
// is the items, first seen first, each with what it held before, its
// fields, the list its artist is written as in place of the field, its own
// credits, the custom tags it sets or clears, and the fields it leaves to the
// person who holds them, who has what the release has.
type approvalEdits struct {
	order   []model.PID
	before  map[model.PID]*model.ItemView
	rows    map[model.PID]itemRows
	fields  map[model.PID]map[string]string
	lists   map[model.PID][]string
	credits map[model.PID][]reviewCreditDoc
	tags    map[model.PID]map[string]approvedTag
	// back is the year and the medium each item goes back to from an earlier
	// approval's, as they were before that.
	back   map[model.PID]map[string]entityFact
	agreed map[model.PID][]string
	// agreedFacts is, by album and group, the facts there it leaves so, as
	// their files are owed them (owedFact).
	agreedFacts map[model.PID][]string
	// along is the entry's items the match pairs with nothing that go where
	// the others do (alongWith).
	along []model.PID
	// standing is the songs other approvals put to this very release.
	standing *standingSongs
	// stale is what an approval of another recording gave the items late.
	stale map[model.PID]staleCredits
}

// standingSongs tells which songs an approval that stands, but the entry's own,
// put to a release, each looked up once. A later approval of that release may
// write their files: what it writes there is what their own wanted.
type standingSongs struct {
	l              *Ingest
	entry, release string
	asked          map[model.PID]bool
}

func (s *standingSongs) has(ctx context.Context, pid model.PID) (bool, error) {
	if s == nil || s.release == "" {
		return false, nil
	}
	put, asked := s.asked[pid]
	if !asked {
		var err error
		if put, err = s.l.db.ApprovedTo(ctx, s.entry, s.release, string(pid)); err != nil {
			return false, &Error{Kind: KindInternal, Err: err}
		}
		s.asked[pid] = put
	}
	return put, nil
}

func (l *Ingest) standing(entryID, release string) *standingSongs {
	return &standingSongs{l: l, entry: entryID, release: release, asked: map[model.PID]bool{}}
}

// approvedTag is a custom tag as it stands and what an approval leaves it
// holding, none for a clear. as is where that came from, for a value put
// back from before an earlier approval, nil for the release's.
type approvedTag struct {
	before reviewTagDoc
	wrote  []string
	as     *reviewTagDoc
}

// moved is every item of the entry an approval can take to another album.
func (a approvalEdits) moved() []model.PID { return slices.Concat(a.order, a.along) }

// keepsAlbum reports whether the names an approval gives an item are its
// album's already.
func (a approvalEdits) keepsAlbum(pid model.PID) bool {
	it, fields := a.before[pid], a.fields[pid]
	by := cmp.Or(it.AlbumArtist, it.Artist)
	return it.AlbumPID != "" && identity.MatchKey(cmp.Or(fields["album"], it.Album)) == identity.MatchKey(it.Album) &&
		identity.MatchKey(cmp.Or(fields["album_artist"], by)) == identity.MatchKey(by)
}

// name is what the warnings call an item, its file's name.
func (a approvalEdits) name(pid model.PID) string {
	return filepath.Base(string(a.before[pid].Path))
}

// approvalEdits works out what approving cand writes on the items the entry
// names now, and names the files it writes nothing on. Two pairings of one
// file leave the last one's. What the review shows of a track is written
// over whatever it holds. The rest, its recording's ISRC, its disc's title
// and medium and the compilation flag, keeps what a person set or locked: what
// an earlier approval wrote gives way, or goes where this release has nothing
// for it, a disc title, a medium or a year to the one it replaced. A field a
// person holds that reads as the release has it is left out too: written, its lock
// would be the approval's. A song that joins an album the library holds takes
// that one's names.
func (l *Ingest) approvalEdits(ctx context.Context, cand *reviewCandidateDoc, payload *reviewPayload, join *heldJoin, records *approvalRecords, readers decisionReaders) (approvalEdits, []decisionWarning) {
	n := len(cand.Pairings)
	a := approvalEdits{
		before: make(map[model.PID]*model.ItemView, n), rows: make(map[model.PID]itemRows, n),
		fields: make(map[model.PID]map[string]string, n), lists: map[model.PID][]string{},
		credits: make(map[model.PID][]reviewCreditDoc, n), tags: map[model.PID]map[string]approvedTag{},
		back:   map[model.PID]map[string]entityFact{},
		agreed: map[model.PID][]string{}, agreedFacts: map[model.PID][]string{},
		standing: l.standing(records.entryID, cand.MBID), stale: map[model.PID]staleCredits{},
	}
	var warnings []decisionWarning
	for _, p := range cand.Pairings {
		doc := payload.Tracks[p.TrackIndex]
		if doc.heldBefore() {
			// Its item was the library's before this entry: the match
			// is for what the entry brings in.
			warnings = leftAlone(warnings, doc, "its metadata was left alone")
			continue
		}
		if doc.PID == "" {
			warnings = append(warnings, everyones(filepath.Base(doc.Path)+": not in the library; skipped"))
			continue
		}
		pid := model.PID(doc.PID)
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			warnings = append(warnings, l.errorWarning(readers, doc.PID+": ", err))
			continue
		}
		rows, err := l.itemRowsOf(ctx, pid)
		var tags []model.ItemTag
		if err == nil {
			tags, err = l.lib.ItemTags(ctx, pid)
		}
		if err != nil {
			warnings = append(warnings, l.errorWarning(readers, filepath.Base(string(it.Path))+": ", err))
			continue
		}
		fields := map[string]string{
			"album":        cand.Title,
			"album_artist": cand.Artist,
			"track_no":     strconv.Itoa(p.Position),
			"title":        p.Title,
		}
		if p.Title == "" {
			delete(fields, "title")
		}
		if cand.Year > 0 && !cand.GroupYear {
			fields["year"] = strconv.Itoa(cand.Year)
		}
		if join.takes(it) {
			maps.Copy(fields, join.names)
		}
		if p.Disc > 0 {
			fields["disc_no"] = strconv.Itoa(p.Disc)
		}
		was := applyFields(it)
		a.back[pid] = map[string]entityFact{}
		if _, says := fields["year"]; !says && rows.approvals("year") {
			// An earlier approval's is another release's.
			if before, ok := records.field(ctx, it.AlbumMBID, pid, "year", rows.fact("year", was["year"])); ok {
				a.back[pid]["year"] = before
			}
		}
		// A total the release does not give goes only where an earlier
		// approval left it, for another release's number.
		for field, total := range map[string]int{"track_total": p.TrackTotal, "disc_total": discTotal(p.Disc, cand.MediaCount)} {
			if total > 0 || was[field] != "" && rows.approvals(field) {
				fields[field] = zeroableInt(total)
			}
		}
		switch now := was["media"]; {
		case rows.persons("media", now):
		case p.Medium != "":
			fields["media"] = p.Medium
		case now != "" && rows.approvals("media"):
			if before, ok := records.field(ctx, it.AlbumMBID, pid, "media", rows.fact("media", now)); ok {
				a.back[pid]["media"] = before
			} else {
				fields["media"] = ""
			}
		}
		if isUUID(p.RecordingMBID) {
			// The store validates mbid as a UUID; a malformed id from a
			// provider is dropped rather than sinking the whole apply.
			fields[recordingIDField] = p.RecordingMBID
		}
		// MusicBrainz's list of codes is often incomplete: one a file has
		// stands, and an approval's own while the recording is the same.
		if id, moves := fields[recordingIDField]; !rows.persons("isrc", it.ISRC) &&
			(it.ISRC == "" || rows.approvals("isrc") && moves && id != it.MBID) {
			if code := firstISRC(p.ISRCs); code != it.ISRC {
				fields["isrc"] = code
			}
		}
		switch flag := "compilation"; {
		case rows.persons(flag, was[flag]):
		case cand.Compilation:
			fields[flag] = "true"
		case it.Compilation && rows.approvals(flag):
			fields[flag] = "false"
		}
		// The track's credit: its own where its pairing has one, else the
		// release's. A collaboration the artist field would keep as one
		// artist ("A & B") is written as the list MusicBrainz credits, so
		// each artist keeps its own entity and takes its own id. The
		// album artist stays the release's one credit.
		joined, credits, writes := cand.Artist, cand.Credits, true
		switch {
		case p.Artist != "":
			joined, credits = p.Artist, p.Credits
		case cand.Compilation:
			// A compilation pairing without its own artist keeps the
			// file's artist tag.
			writes = false
		}
		delete(a.lists, pid)
		if list := statedArtists(joined, credits); writes && list != nil {
			a.lists[pid] = list
		} else if writes {
			fields["artist"] = joined
		}
		if _, seen := a.fields[pid]; !seen {
			a.order = append(a.order, pid)
		}
		a.before[pid], a.rows[pid], a.fields[pid], a.credits[pid] = it, rows, fields, p.Credits
		delete(a.agreed, pid)
		for _, f := range lockWords {
			if !rows.held[f.field] {
				continue
			}
			if changes, err := l.approvalChanges(ctx, a, pid, f.field); err == nil && !changes {
				a.agreed[pid] = append(a.agreed[pid], f.field)
				delete(fields, f.field)
				if f.field == "artist" {
					delete(a.lists, pid)
				}
			}
		}
		read := it.MBID
		if was, ok := records.own.Items[doc.PID][recordingIDField]; ok {
			// A stopped attempt's own is there.
			read = was
		}
		delete(a.stale, pid)
		if id := fields[recordingIDField]; l.releaseCredits != nil && id != "" && read != "" && id != read {
			if a.stale[pid], err = l.staleCreditsOf(ctx, it, rows); err != nil {
				warnings = append(warnings, l.errorWarning(readers, filepath.Base(string(it.Path))+": ", err))
			}
		}
		title := tagDoc(tags, rows.rows, discTitleKey)
		a.tags[pid] = approvedTags(cand, p, rows, title, tagDoc(tags, rows.rows, releaseStatusKey))
		if t, ok := a.tags[pid][discTitleKey]; ok && len(t.wrote) == 0 {
			if was, ok := records.tag(ctx, it.AlbumMBID, pid, discTitleKey, title); ok && len(was.Values) > 0 {
				t.wrote, t.as = was.Values, &was
				a.tags[pid][discTitleKey] = t
			}
		}
	}
	return a, warnings
}

// discFields is what a track says of its disc that a fill writes too.
var discFields = []string{"track_total", "disc_total", "media"}

// discTotal is the disc total of a track on disc, of discs: none for one
// past them, as MusicBrainz numbers a set with a disc missing.
func discTotal(disc, discs int) int {
	if disc < 1 || disc > discs {
		return 0
	}
	return discs
}

// approvedTags is the custom tags an approval writes on a track: its disc's
// title, and the unofficial mark, which goes from an item matched to a
// catalogue release unless the release is a bootleg itself (its status as
// MusicBrainz names it, "Bootleg"). A candidate identified before releases
// carried their status leaves the mark.
func approvedTags(cand *reviewCandidateDoc, p reviewPairingDoc, rows itemRows, title, mark reviewTagDoc) map[string]approvedTag {
	out := map[string]approvedTag{}
	field := model.TagLockField(discTitleKey)
	switch now := strings.Join(title.Values, ""); {
	case rows.persons(field, now):
	case p.DiscSubtitle != "":
		if wrote := []string{p.DiscSubtitle}; !slices.Equal(title.Values, wrote) {
			out[discTitleKey] = approvedTag{before: title, wrote: wrote}
		}
	case now != "" && rows.approvals(field):
		out[discTitleKey] = approvedTag{before: title}
	}
	if cand.Status != "" && !strings.EqualFold(cand.Status, releaseStatusBootleg) && marksUnofficial(mark.Values) {
		out[releaseStatusKey] = approvedTag{before: mark}
	}
	return out
}

// setDiscTitle writes a track's disc title for an approval, locked, or as it
// was where an earlier one had replaced it, or clears it, its lock with it,
// in the files too with writeBack.
func (l *Ingest) setDiscTitle(ctx context.Context, pid model.PID, t approvedTag, writeBack bool) error {
	opts := waxbin.TagEditOptions{
		Lock: model.LockOf(len(t.wrote) > 0), Force: true, WriteBack: writeBack,
		Source: model.SourceEnrichment, Provider: reviewMatchProvider,
	}
	if t.as != nil {
		opts.Lock, opts.LockBy = model.LockOf(t.as.Locked), t.as.LockedBy.holder()
		opts.Source, opts.Provider = cmp.Or(t.as.Source, model.SourceTag), t.as.Provider
	}
	_, err := l.lib.SetItemTags(ctx, pid, []model.TagEdit{{Key: discTitleKey, Values: t.wrote}}, opts)
	return err
}

// setFieldBack writes a field as a track had it before an earlier approval's,
// in the files too with writeBack.
func (l *Ingest) setFieldBack(ctx context.Context, pid model.PID, field string, was entityFact, writeBack bool) error {
	return l.lib.EditFields(ctx, pid, map[string]string{field: was.Value}, waxbin.EditOptions{
		Lock: model.LockOf(was.Locked), LockBy: was.lockedBy.holder(), Force: true, WriteBack: writeBack,
		Source: cmp.Or(was.Source, model.SourceTag), Provider: was.Provider,
	})
}

// lockWords names the fields an approval writes in a sentence, in the order
// they are said.
var lockWords = []struct{ field, words string }{
	{"title", "title"}, {"artist", "artist"}, {"album", "album"}, {"album_artist", "album artist"},
	{"year", "year"}, {"track_no", "track number"}, {"track_total", "track total"},
	{"disc_no", "disc number"}, {"disc_total", "disc total"}, {recordingIDField, "recording ID"},
}

// refuseOverLocks refuses an approval nobody looked at that would change
// what a person holds: a field they locked, the unofficial mark, or the
// release or group id they typed on the album. What the approval leaves to
// them (approvalEdits) is not named.
func (l *Ingest) refuseOverLocks(ctx context.Context, cand *reviewCandidateDoc, a approvalEdits) error {
	// Tracks with the same fields held are said once.
	type sentence struct {
		what  string
		items []model.PID
	}
	var said []sentence
	for _, pid := range a.order {
		var held []string
		for _, f := range lockWords {
			if !a.rows[pid].held[f.field] {
				continue
			}
			changes, err := l.approvalChanges(ctx, a, pid, f.field)
			if err != nil {
				return err
			}
			if changes {
				held = append(held, f.words)
			}
		}
		if t, ok := a.tags[pid][releaseStatusKey]; ok && a.rows[pid].persons(model.TagLockField(releaseStatusKey), strings.Join(t.before.Values, "")) {
			held = append(held, "unofficial mark")
		}
		if len(held) == 0 {
			continue
		}
		what := joinWords(held)
		if i := slices.IndexFunc(said, func(s sentence) bool { return s.what == what }); i >= 0 {
			said[i].items = append(said[i].items, pid)
		} else {
			said = append(said, sentence{what: what, items: []model.PID{pid}})
		}
	}
	var out []string
	for _, s := range said {
		on := a.name(s.items[0])
		switch more := len(s.items) - 1; {
		case more == 1:
			on += " and 1 more track"
		case more > 1:
			on += fmt.Sprintf(" and %d more tracks", more)
		}
		out = append(out, on+": the match would change the "+s.what+", which somebody locked")
	}
	typed, err := l.typedReleaseIDs(ctx, cand, a)
	if err != nil {
		return err
	}
	if out = append(out, typed...); len(out) == 0 {
		return nil
	}
	return &Error{Kind: KindLocked, Msg: strings.Join(out, "; ")}
}

// approvalChanges reports whether an approval leaves an item's field
// reading otherwise than it does. The artist counts who it credits too.
func (l *Ingest) approvalChanges(ctx context.Context, a approvalEdits, pid model.PID, field string) (bool, error) {
	value, writes := a.fields[pid][field]
	was := applyFields(a.before[pid])[field]
	list := a.lists[pid]
	if field != "artist" || !writes && list == nil {
		return writes && storedFieldValue(field, value) != was, nil
	}
	now, err := l.artistsState(ctx, pid)
	if err != nil {
		return false, classify(err)
	}
	if list == nil {
		return storedFieldValue(field, value) != was || !sameArtists(now.Names, identity.SplitPerformerCredit(value)), nil
	}
	// The catalog keeps the artist as it reads over a list of the same names.
	return !slices.Equal(now.Names, list) && (identity.JoinCredits(list) != was || !sameArtists(now.Names, list)), nil
}

// typedReleaseIDs names the albums the items are on whose release or group
// id a person set, where the approval would write its own over it.
func (l *Ingest) typedReleaseIDs(ctx context.Context, cand *reviewCandidateDoc, a approvalEdits) ([]string, error) {
	var out []string
	seen := map[model.PID]bool{}
	for _, pid := range a.order {
		it := a.before[pid]
		for _, e := range []struct {
			et        model.MergeEntity
			pid       model.PID
			id, words string
		}{
			{model.MergeAlbum, it.AlbumPID, cand.MBID, "release ID"},
			{model.MergeReleaseGroup, it.ReleaseGroupPID, cand.ReleaseGroupMBID, "release group ID"},
		} {
			if e.pid == "" || seen[e.pid] || !isUUID(e.id) {
				continue
			}
			seen[e.pid] = true
			facts, err := l.entityFacts(ctx, e.et, e.pid)
			if err != nil {
				return nil, err
			}
			f := facts["mbid"]
			if !f.persons() || f.Value == e.id {
				continue
			}
			if reach, writes, _ := l.approvalReach(ctx, e.et, e.pid, a, f.Value, e.id); writes && f.takes("mbid", e.id, reach) {
				out = append(out, it.Album+": the match would change the "+e.words+", which somebody set")
			}
		}
	}
	return out, nil
}

// joinWords lists words as a sentence does.
func joinWords(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}
