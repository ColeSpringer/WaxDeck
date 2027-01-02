package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxbin/waxerr"

	"github.com/colespringer/waxdeck/server/internal/providers"
)

// discTitleKey is the custom tag a disc's title is kept in, as a scan keeps
// the one a file carries.
const discTitleKey = "DISCSUBTITLE"

// entityFact is one field of an album, a release group or an artist as it
// stands, and where it came from. lockedBy is whose lock it is under, and
// unset marks a release group's "album" nobody stated: the catalog files every
// group it scans as one.
type entityFact struct {
	Value    string
	Source   model.ProvenanceSource
	Provider string
	Locked   bool
	lockedBy reviewAttribution
	unset    bool
}

// entityFacts reads the fields an approval may write of an entity, its id as
// idOf has it, and the sort name and the medium an album was given, its tracks'
// own left to them: nothing in any for no entity.
func (l *Ingest) entityFacts(ctx context.Context, et model.MergeEntity, pid model.PID) (map[string]entityFact, error) {
	info, rows := &read.EntityInfo{Type: defaultGroupType}, []model.EntityCuration(nil)
	if pid != "" {
		var err error
		if info, err = l.lib.EntityByPID(ctx, entityKindOf(et), pid); err != nil {
			return nil, classify(err)
		}
		if rows, err = l.lib.EntityCuration(ctx, et, pid); err != nil {
			return nil, classify(err)
		}
	}
	values := map[string]string{"mbid": idOf(info.MBID)}
	switch et {
	case model.MergeAlbum:
		values["barcode"], values["label"], values["catalog_number"] = info.Barcode, info.Label, info.CatalogNumber
		values["country"], values["media"], values["sort"] = info.Country, "", ""
	case model.MergeReleaseGroup:
		values["type"] = info.Type
	}
	facts := make(map[string]entityFact, len(values))
	for field, value := range values {
		f := entityFact{Value: value, Source: model.SourceTag}
		if i := slices.IndexFunc(rows, func(r model.EntityCuration) bool { return r.Field == field }); i >= 0 {
			f.Source, f.Provider, f.Locked = rows[i].Source, rows[i].Provider, rows[i].Locked
			f.lockedBy = reviewAttribution{Source: rows[i].LockSource, Provider: rows[i].LockProvider}
			switch field {
			case "sort":
				f.Value = rows[i].Value
			case "media":
				f.Value = info.Media
			}
		}
		f.unset = field == "type" && value == defaultGroupType && f.Source == model.SourceTag
		facts[field] = f
	}
	return facts, nil
}

// idOf is a MusicBrainz id as an undo can put it back: none for one that is
// no id, as two a tagger joined with "; ", which a scan takes from a file and
// an edit refuses, with all else it names.
func idOf(id string) string {
	if !model.IsMBID(id) {
		return ""
	}
	return id
}

// defaultGroupType is the type the catalog files a scanned group under.
const defaultGroupType = "album"

// persons reports a fact a person set or locked, which no approval changes
// where the review does not show it. One they cleared and left unlocked is
// free to fill.
func (f entityFact) persons() bool {
	return lockedByPerson(f.Locked, f.lockedBy.Source) || f.Source == model.SourceUser && f.Value != ""
}

// approvals reports a fact an approval wrote, or the nightly pass from the
// same service, which the next approval replaces or clears, unless a person
// locked it since.
func (f entityFact) approvals() bool {
	return !f.persons() && f.Source == model.SourceEnrichment && f.Provider == reviewMatchProvider
}

// found reports a value the nightly pass has: an album's by its id, which goes with
// that, or an artist's id, by the name. No file owes one.
func (f entityFact) found() bool {
	return !f.Locked && f.Source == model.SourceEnrichment && (f.Provider == reviewMatchProvider || f.Provider == model.EnrichProviderMBEdition)
}

// stated reports what the files say of a field, and nobody else.
func (f entityFact) stated() bool { return f.Source == model.SourceTag && !f.Locked }

func (f entityFact) empty() bool { return f.Value == "" || f.unset }

// editionFields is what an album's files state of it, which it reads again once
// nothing else gives it one.
var editionFields = []string{"barcode", "label", "catalog_number", "country", "media"}

// factReach is how much of an entity a release's facts are written over.
type factReach int

const (
	// reachWhole: an approval, on what its items hold alone. What an earlier
	// one wrote is replaced, or cleared where the release is silent, and
	// any other value but a person's is replaced. One the nightly pass found
	// becomes the approval's, for the files to have.
	reachWhole factReach = iota
	// reachEmpty: an approval, on what other tracks share. Of an album what it
	// lacks is the catalog's to fill ([waxbin.Library.ApplyAlbumFacts]).
	reachEmpty
	// reachFill: filling an album in, which corrects what an earlier release
	// gave it and clears nothing.
	reachFill
)

// takes reports whether a release's want, "" where the release is silent,
// is written over the fact. The release id is what an approval decides,
// whoever set the one before.
func (f entityFact) takes(field, want string, reach factReach) bool {
	switch {
	case want == "":
		return reach == reachWhole && field != "mbid" && f.Value != "" && f.approvals()
	case want == f.Value && !f.unset:
		return reach == reachWhole && f.found() && (field == "mbid" || slices.Contains(editionFields, field))
	case field == "mbid" && reach == reachWhole:
		return true
	case f.persons():
		return false
	case f.empty():
		return true
	case reach == reachEmpty, reach == reachFill && !f.approvals():
		return false
	}
	// What an edit refuses, as a scan's "US & Europe", no revert could put
	// back.
	was, ok := model.NormalizeIdentifierField(field, f.Value)
	return ok && was != want
}

// refusedFact is a value MusicBrainz has that the catalog takes for none.
type refusedFact struct{ field, value string }

// releaseFacts is what a candidate's release says of its album, or of its
// release group: each field as the catalog stores it, "" where the release
// is silent. An id is there only where it is one.
func releaseFacts(et model.MergeEntity, cand *reviewCandidateDoc) (want map[string]string, refused []refusedFact) {
	id := cand.MBID
	switch et {
	case model.MergeReleaseGroup:
		id, want = cand.ReleaseGroupMBID, map[string]string{"type": cand.ReleaseGroupType}
		if want["type"] != "" && !model.ValidReleaseGroupType(want["type"]) {
			want["type"] = ""
		}
	default:
		want = map[string]string{
			"barcode": cand.Barcode, "label": cand.Label, "catalog_number": cand.CatalogNumber,
			"country": cand.Country,
		}
		for _, field := range slices.Sorted(maps.Keys(want)) {
			v, ok := model.NormalizeIdentifierField(field, want[field])
			if !ok {
				refused = append(refused, refusedFact{field: field, value: want[field]})
			}
			want[field] = v
		}
	}
	for field, v := range want {
		want[field] = strings.TrimSpace(v)
	}
	if isUUID(id) {
		want["mbid"] = id
	}
	return want, refused
}

// sharedFacts is what a candidate's release says of its edition for an album that
// other tracks share to take what it lacks. Every candidate is a whole lookup of its
// release, so the nightly pass has nothing to ask for again.
func sharedFacts(cand *reviewCandidateDoc) model.ReleaseFacts {
	media := cand.Format
	if cand.MediaCount > 1 {
		// One format for all of its discs, or none.
		of, all := strings.CutPrefix(cand.Format, strconv.Itoa(cand.MediaCount)+"x")
		if media = ""; all {
			media = of
		}
	}
	return model.ReleaseFacts{MBID: cand.MBID, Labels: []string{cand.Label}, CatalogNumbers: []string{cand.CatalogNumber},
		Barcode: cand.Barcode, Country: cand.Country, Media: media, Whole: true}
}

// entityEditAs are the options of an entity edit an approval, or its
// revert, makes.
func entityEditAs(source model.ProvenanceSource, provider string, locked, writeBack bool) waxbin.EntityEditOptions {
	return waxbin.EntityEditOptions{
		Lock: model.LockOf(locked), Force: true, Source: source, Provider: provider, WriteBack: writeBack,
	}
}

// factEdit is one edit of an entity's fields.
type factEdit struct {
	fields map[string]string
	opts   waxbin.EntityEditOptions
}

// lockBy names whose lock each of edits puts back, by the holder of each.
func lockBy(edits []factEdit, by []reviewAttribution) []factEdit {
	for i := range edits {
		if edits[i].opts.Lock == model.LockOn {
			edits[i].opts.LockBy = by[i].holder()
		}
	}
	return edits
}

// factEdits is the edits that leave an entity holding facts, one for each
// source and lock. An id that is cleared goes last and alone: that can merge
// the entity into another, which refuses any other field beside it.
func factEdits(facts map[string]entityFact, writeBack bool) []factEdit {
	var edits, last []factEdit
	var by, lastBy []reviewAttribution
	for _, field := range slices.Sorted(maps.Keys(facts)) {
		f := facts[field]
		opts := entityEditAs(cmp.Or(f.Source, model.SourceTag), f.Provider, f.Locked, writeBack)
		if field == "mbid" && f.Value == "" {
			last, lastBy = append(last, factEdit{map[string]string{field: ""}, opts}), append(lastBy, f.lockedBy)
			continue
		}
		i := 0
		for i < len(edits) && (edits[i].opts != opts || by[i] != f.lockedBy) {
			i++
		}
		if i == len(edits) {
			edits, by = append(edits, factEdit{map[string]string{}, opts}), append(by, f.lockedBy)
		}
		edits[i].fields[field] = f.Value
	}
	return lockBy(append(edits, last...), append(by, lastBy...))
}

// backEdits is the edits that leave an entity holding facts it held before. What an
// album's files said goes into them with writeBack, and is then theirs to say: with
// nothing in the catalog over it the album follows a later retag. What the nightly pass
// had found only goes, as it comes again by the id (foundAgain).
func backEdits(et model.MergeEntity, facts map[string]entityFact, writeBack bool) []factEdit {
	into, off, id := map[string]entityFact{}, map[string]entityFact{}, map[string]entityFact{}
	for field, f := range facts {
		edition := et == model.MergeAlbum && slices.Contains(editionFields, field)
		switch {
		case field == "mbid" && f.Value == "":
			id[field] = f
			continue
		case edition && f.found():
			f = entityFact{Source: model.SourceTag}
		}
		if edition && f.stated() {
			off[field] = entityFact{Source: model.SourceTag}
			if !writeBack {
				continue
			}
		}
		into[field] = f
	}
	// The id last: without it the album can go into another, rows and all.
	return slices.Concat(factEdits(into, writeBack), factEdits(off, false), factEdits(id, writeBack))
}

// unowedEdits is factEdits of an id into the catalog alone, with no file owing it: as
// a clean-up pass's first, which none is owed, and then as it is, which changes no
// value.
func unowedEdits(facts map[string]entityFact) []factEdit {
	pass := make(map[string]entityFact, len(facts))
	for field, f := range facts {
		f.Source, f.Provider = model.SourceNormalize, ""
		pass[field] = f
	}
	return append(factEdits(pass, false), factEdits(facts, false)...)
}

// putBack leaves an entity holding facts it held before an approval. An id
// another entity holds since is cleared, not left as the approval's. A file
// that does not take a value, and a value the catalog refuses, are said; a
// catalog that cannot be written fails it.
func (l *Ingest) putBack(ctx context.Context, et model.MergeEntity, pid model.PID, facts map[string]entityFact, writeBack bool, said *undoWords) error {
	edits := backEdits(et, facts, writeBack)
	if writeBack && facts["mbid"].Value != "" && l.fileGone(ctx, et, pid) {
		// An id goes into all of their files or none: the approval's, which
		// they would keep, comes out first.
		if now, err := l.entityFacts(ctx, et, pid); err == nil && now["mbid"].Value != "" && now["mbid"].Value != facts["mbid"].Value {
			edits = slices.Insert(edits, 0, factEdit{map[string]string{"mbid": ""}, entityEditAs(model.SourceTag, "", false, true)})
		}
	}
	if err := l.makeBackEdits(ctx, et, pid, edits, said); err != nil || et != model.MergeAlbum {
		return err
	}
	return l.foundAgain(ctx, pid, facts["mbid"].Value, facts)
}

// foundAgain gives an album that holds the release id again what the nightly pass had
// found of that, as found: it would look it up only in its next run.
func (l *Ingest) foundAgain(ctx context.Context, pid model.PID, id string, facts map[string]entityFact) error {
	value := func(field string) string {
		if f := facts[field]; f.found() {
			return f.Value
		}
		return ""
	}
	again := model.ReleaseFacts{MBID: id, Labels: []string{value("label")}, CatalogNumbers: []string{value("catalog_number")},
		Barcode: value("barcode"), Country: value("country"), Media: value("media")}
	if id == "" || !slices.ContainsFunc(editionFields, func(field string) bool { return value(field) != "" }) {
		return nil
	}
	_, err := l.lib.ApplyAlbumFacts(ctx, pid, again)
	if waxerr.ReasonOf(err) == model.ReasonFactsOtherID || KindOf(classify(err)) == KindNotFound {
		// Another album has the id by now, or this one is gone.
		return nil
	}
	return classify(err)
}

// membersOf is the tracks on an album or group.
func (l *Ingest) membersOf(ctx context.Context, et model.MergeEntity, pid model.PID) ([]*model.ItemView, error) {
	field := "album_pid"
	if et == model.MergeReleaseGroup {
		field = "release_group_pid"
	}
	return l.lib.Query(ctx, visibleItems().Where(field, query.OpIs, string(pid)).Build(), "")
}

// pastGone leaves out of a write's refusals those of songs gone from disk, which
// nobody asked for: what they keep out of the other files these say.
func (l *Ingest) pastGone(ctx context.Context, et model.MergeEntity, pid model.PID, err error) error {
	wbe, ok := errors.AsType[*waxbin.WriteBackError](err)
	if !ok {
		return err
	}
	members, readErr := l.membersOf(ctx, et, pid)
	if readErr != nil {
		return err
	}
	kept := *wbe
	kept.Failures = slices.DeleteFunc(slices.Clone(wbe.Failures), func(f waxbin.WriteBackFailure) bool {
		return slices.ContainsFunc(members, func(it *model.ItemView) bool { return it.FilePID == f.FilePID && it.State == model.StateMissing })
	})
	if len(kept.Failures) == 0 {
		return nil
	}
	return &kept
}

// fileGone reports whether the file of a track on an album or group is not on
// disk.
func (l *Ingest) fileGone(ctx context.Context, et model.MergeEntity, pid model.PID) bool {
	members, err := l.membersOf(ctx, et, pid)
	return err == nil && slices.ContainsFunc(members, func(it *model.ItemView) bool {
		_, err := os.Stat(string(it.Path))
		return errors.Is(err, os.ErrNotExist)
	})
}

// makeBackEdits is [Ingest.putBack] of edits made up already.
func (l *Ingest) makeBackEdits(ctx context.Context, et model.MergeEntity, pid model.PID, edits []factEdit, said *undoWords) error {
	for i := 0; i < len(edits); i++ {
		idHeld, err := l.editFacts(ctx, et, pid, edits[i].fields, edits[i].opts)
		if idHeld {
			what := "another artist in the library holds the MusicBrainz id it had before, so it has none now"
			switch et {
			case model.MergeAlbum:
				what = "another album in the library holds the release it had before, so it has none now"
			case model.MergeReleaseGroup:
				what = "another release group in the library holds the id it had before, so it has none now"
			}
			l.addOf(ctx, said, et, pid, everyones(what))
			edits = append(edits, factEdit{map[string]string{"mbid": ""}, entityEditAs(model.SourceTag, "", false, edits[i].opts.WriteBack)})
		}
		files, err := l.tagWarnings(ctx, said.readers, l.pastGone(ctx, et, pid, err))
		said.add(files...)
		switch {
		case err == nil:
		case KindOf(err) == KindNotFound:
			l.log.Info("taking an approved release back: it is gone", "entity", et, "pid", pid, "err", err)
		case catalogRefuses(err):
			l.log.Warn("taking an approved release back", "entity", et, "pid", pid, "err", err)
			l.addOf(ctx, said, et, pid, l.errorWarning(said.readers, "what it had before was not put back: ", err))
		default:
			return err
		}
	}
	return nil
}

// entityName is what an album, a release group or an artist is called, "" for
// one that is gone.
func (l *Ingest) entityName(ctx context.Context, et model.MergeEntity, pid model.PID) string {
	info, err := l.lib.EntityByPID(ctx, entityKindOf(et), pid)
	if err != nil {
		return ""
	}
	return info.Name
}

func entityKindOf(et model.MergeEntity) read.EntityKind {
	switch et {
	case model.MergeReleaseGroup:
		return read.EntityReleaseGroup
	case model.MergeArtist:
		return read.EntityArtist
	}
	return read.EntityAlbum
}

// approvalRecords finds what stood before the approvals that wrote a value,
// in the snapshots that would undo them. own is the entry's own snapshot,
// which an earlier attempt of it may have begun. err is a read that failed:
// nothing found then is no proof that nothing stood there.
type approvalRecords struct {
	l       *Ingest
	entryID string
	own     *reviewSnapshot
	read    map[[2]string][]reviewSnapshot
	err     error
}

// naming is the snapshots of the approvals that stand and name pid, newest
// first: of release, or of all of them with none.
func (r *approvalRecords) naming(ctx context.Context, release, pid string) []reviewSnapshot {
	key := [2]string{release, pid}
	if out, ok := r.read[key]; ok {
		return out
	}
	raws, err := r.l.db.ApprovalSnapshots(ctx, r.entryID, release, pid)
	if err != nil {
		r.err = &Error{Kind: KindInternal, Err: err}
	}
	var out []reviewSnapshot
	for _, raw := range raws {
		var s reviewSnapshot
		if json.Unmarshal([]byte(raw), &s) == nil {
			out = append(out, s)
		}
	}
	if r.read == nil {
		r.read = map[[2]string][]reviewSnapshot{}
	}
	r.read[key] = out
	return out
}

// saying reports whether an approval that stands gave an artist the id, or came
// upon it.
func (r *approvalRecords) saying(ctx context.Context, artist model.PID, id string) bool {
	return slices.ContainsFunc(r.naming(ctx, "", string(artist)), func(s reviewSnapshot) bool {
		d, ok := s.factDoc(model.MergeArtist, artist, "mbid")
		return ok && d.Applied == id
	})
}

// guess is the id the nightly pass had found for an artist where an approval that
// stands gave them another over it, or the same, and what that one keeps of theirs.
func (r *approvalRecords) guess(ctx context.Context, artist model.PID, id string) (entityFact, []reviewFoundDoc, bool) {
	for _, s := range r.naming(ctx, "", string(artist)) {
		if d, ok := s.factDoc(model.MergeArtist, artist, "mbid"); ok && d.Applied == id && d.before().found() {
			return d.before(), slices.DeleteFunc(slices.Clone(s.Found), func(f reviewFoundDoc) bool { return !strings.EqualFold(f.ID, d.Value) }), true
		}
	}
	return entityFact{Source: model.SourceTag}, nil, false
}

// beforeApprovals walks back from now through what each approval that wrote
// it replaced, newest first, to a value no approval gave. It goes by one of
// items at a time, by the approvals of that one alone (another track's say
// what was in that track's file), and answers the first value that is not
// empty. The approval of release, the one the album holds, is looked for
// before all the others.
func beforeApprovals[T any](ctx context.Context, r *approvalRecords, release, pid string, items []model.PID, now T,
	replaced func(reviewSnapshot, T) (T, bool), approvals, empty func(T) bool) (before T, ok bool) {
	if v, wrote := replaced(*r.own, now); wrote {
		now = v
	}
	if !approvals(now) {
		return now, true
	}
	asked := []string{release}
	if release != "" {
		asked = append(asked, "")
	}
	for _, release := range asked {
		for _, item := range items {
			v := now
			for _, s := range r.naming(ctx, release, pid) {
				if !approvals(v) {
					break
				}
				if s.wrote(string(item)) {
					v, _ = replaced(s, v)
				}
			}
			switch {
			case approvals(v):
			case !empty(v):
				return v, true
			case !ok:
				before, ok = v, true
			}
		}
		if ok {
			break
		}
	}
	return before, ok
}

// fact is what an entity's field held before the approvals that gave it f,
// by those of the tracks edits writes that were on it.
func (r *approvalRecords) fact(ctx context.Context, edits approvalEdits, release string, et model.MergeEntity, pid model.PID, field string, f entityFact) (entityFact, bool) {
	on := slices.DeleteFunc(slices.Clone(edits.order), func(item model.PID) bool { return entityOf(edits.before[item], et) != pid })
	return beforeApprovals(ctx, r, release, string(pid), on, f, func(s reviewSnapshot, f entityFact) (entityFact, bool) {
		d, ok := s.factDoc(et, pid, field)
		if !ok || d.Applied != f.Value {
			return f, false
		}
		b := d.before()
		b.unset = field == "type" && b.Value == defaultGroupType && b.Source == model.SourceTag
		return b, true
	}, entityFact.approvals, entityFact.empty)
}

// field is what an item's field held before the approvals that gave it f.
func (r *approvalRecords) field(ctx context.Context, release string, pid model.PID, field string, f entityFact) (entityFact, bool) {
	return beforeApprovals(ctx, r, release, string(pid), []model.PID{pid}, f, func(s reviewSnapshot, f entityFact) (entityFact, bool) {
		was, ok := s.Items[string(pid)][field]
		if !ok || s.Applying[string(pid)][field] != f.Value {
			return f, false
		}
		from := s.Provided[string(pid)][field]
		return entityFact{Value: was, Source: from.Source, Provider: from.Provider, Locked: has(s.Locked[string(pid)], field), lockedBy: s.Locked[string(pid)][field]}, true
	}, entityFact.approvals, entityFact.empty)
}

// tag is what an item's custom tag held before the approvals that gave it t.
func (r *approvalRecords) tag(ctx context.Context, release string, pid model.PID, key string, t reviewTagDoc) (reviewTagDoc, bool) {
	return beforeApprovals(ctx, r, release, string(pid), []model.PID{pid}, t, func(s reviewSnapshot, t reviewTagDoc) (reviewTagDoc, bool) {
		d, ok := s.Tags[string(pid)][key]
		if !ok || !slices.Equal(d.Wrote, t.Values) {
			return t, false
		}
		return d, true
	}, func(t reviewTagDoc) bool {
		return entityFact{Source: t.Source, Provider: t.Provider, Locked: t.Locked, lockedBy: t.LockedBy}.approvals()
	}, func(t reviewTagDoc) bool { return len(t.Values) == 0 })
}

// editFacts writes fields on an entity in one edit, and without the id
// where another entity holds it, which idHeld reports.
func (l *Ingest) editFacts(ctx context.Context, et model.MergeEntity, pid model.PID, fields map[string]string, opts waxbin.EntityEditOptions) (idHeld bool, err error) {
	_, err = l.lib.EditEntity(ctx, et, pid, fields, opts)
	if fields["mbid"] == "" || !waxerr.Is(err, waxerr.CodeConflict) {
		return false, err
	}
	rest := maps.Clone(fields)
	delete(rest, "mbid")
	if len(rest) == 0 {
		return true, nil
	}
	_, err = l.lib.EditEntity(ctx, et, pid, rest, opts)
	return true, err
}

// itemRows is what is known of where an item's values came from: its
// provenance by field, and the fields a person holds locked.
type itemRows struct {
	rows map[string]model.FieldProvenance
	held map[string]bool
}

func (c *core) itemRowsOf(ctx context.Context, pid model.PID) (itemRows, error) {
	prov, err := c.lib.Provenance(ctx, pid)
	if err != nil {
		return itemRows{}, classify(err)
	}
	return itemRows{rows: provenanceByField(prov), held: locksByHand(prov)}, nil
}

func provenanceByField(prov []model.FieldProvenance) map[string]model.FieldProvenance {
	out := make(map[string]model.FieldProvenance, len(prov))
	for _, p := range prov {
		out[p.Field] = p
	}
	return out
}

// fieldLock is the lock of an item's field: whose it is, and where the value under
// it came from.
type fieldLock struct{ by, from reviewAttribution }

// lockHolder is whose lock a row is under.
func lockHolder(p model.FieldProvenance) reviewAttribution {
	return reviewAttribution{Source: p.LockSource, Provider: p.LockProvider}
}

// locks is the item's locked fields, each under every name its lock goes by, of
// which one with a lock of its own says itself what that is.
func (r itemRows) locks() map[string]fieldLock {
	out := map[string]fieldLock{}
	for field, p := range r.rows {
		if !p.Locked {
			continue
		}
		lock := fieldLock{by: lockHolder(p), from: reviewAttribution{Source: p.Source, Provider: p.Provider}}
		for _, name := range lockNames(field) {
			if name == field || !r.rows[name].Locked {
				out[name] = lock
			}
		}
	}
	return out
}

// typed reports a field a person wrote last. A credit and the field it fills
// are one, each with a row of its own.
func (r itemRows) typed(field string) bool {
	var last model.FieldProvenance
	for _, name := range lockNames(field) {
		if p := r.rows[name]; p.UpdatedAt > last.UpdatedAt {
			last = p
		}
	}
	return last.Source == model.SourceUser
}

// persons is [entityFact.persons] for a field of an item holding value.
func (r itemRows) persons(field, value string) bool {
	return r.held[field] || r.rows[field].Source == model.SourceUser && value != ""
}

// approvals is [entityFact.approvals] for a field of an item.
func (r itemRows) approvals(field string) bool {
	p := r.rows[field]
	return !r.held[field] && p.Source == model.SourceEnrichment && p.Provider == reviewMatchProvider
}

// fact is a field of an item holding value, with where it came from.
func (r itemRows) fact(field, value string) entityFact {
	p := r.rows[field]
	return entityFact{Value: value, Source: p.Source, Provider: p.Provider}
}

// genreGiven reports a genre a provider gave, by an approval or a pass, and no
// person holds: it goes with the match it was given under, and the clean-up
// respells it as that provider's. Nobody but an approval locks one.
func (r itemRows) genreGiven() bool {
	p := r.rows["genre"]
	return p.Source == model.SourceEnrichment && !r.held["genre"] && (!p.Locked || providers.Giver(p.Provider) == reviewMatchProvider)
}

// genreKept reports a locked genre the clean-up leaves alone.
func (r itemRows) genreKept() bool { return r.rows["genre"].Locked && !r.genreGiven() }

// firstISRC is the first of a recording's codes the catalog takes.
func firstISRC(codes []string) string {
	for _, c := range codes {
		if v, ok := model.NormalizeISRC(c); ok && v != "" {
			return v
		}
	}
	return ""
}
