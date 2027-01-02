package service

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/art"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/meta"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxbin/waxerr"
	waxlabel "github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

// ReleaseCovers fetches the Cover Art Archive's front covers for an
// approved release: the release's own, and its release group's. Each
// answers the bytes and their media type; the URL methods name the
// address each fetches from, which the cover is attributed to. The large
// ones are what the library keeps, the others what a review row draws.
type ReleaseCovers interface {
	LargeFront(ctx context.Context, releaseMBID string) (providers.Front, error)
	LargeGroupFront(ctx context.Context, releaseGroupMBID string) (providers.Front, error)
	FrontCover(ctx context.Context, releaseMBID string) ([]byte, string, error)
	GroupFrontCover(ctx context.Context, releaseGroupMBID string) ([]byte, string, error)
	FrontCoverURL(releaseMBID string) string
	GroupFrontCoverURL(releaseGroupMBID string) string
}

// reviewCoverDirName is the data dir folder an approval keeps the
// fronts it replaced in, and the pictures fetched for artists it takes songs
// off or gives an id, one folder per entry.
const reviewCoverDirName = "review-covers"

// reviewCoverDoc is the front an approval replaced on one item, its
// bytes kept under reviewCoverDir. Had is false for an item with no
// front of its own, which a revert leaves with none. Locked and LockedBy
// say the slot was locked and by whom, as by an earlier approval, and
// Placeholder that it was a download's stand-in, a mark a catalog repair
// drops once nothing maps the picture. Applied is the hash of the cover
// the approval set, and Coming that of the one about to take its place, which
// a stop can leave on either side of its write: a revert leaves a front that
// is neither alone. InFiles is, of an album's, that no file of it was owed the
// picture.
type reviewCoverDoc struct {
	Had         bool                   `json:"had,omitempty"`
	Format      string                 `json:"format,omitempty"`
	Source      model.ProvenanceSource `json:"source,omitempty"`
	Provider    string                 `json:"provider,omitempty"`
	SourceURL   string                 `json:"sourceUrl,omitempty"`
	Locked      bool                   `json:"locked,omitempty"`
	LockedBy    reviewAttribution      `json:"lockedBy,omitzero"`
	Placeholder bool                   `json:"placeholder,omitempty"`
	Applied     string                 `json:"applied"`
	Coming      string                 `json:"coming,omitempty"`
	InFiles     bool                   `json:"inFiles,omitempty"`
}

// gave reports whether the approval put the picture of a hash there.
func (d reviewCoverDoc) gave(hash string) bool {
	return hash != "" && (hash == d.Applied || hash == d.Coming)
}

// reviewEntityDoc is the fields of an album, release group or artist an
// approval wrote, each as it was. Items is, for one its tracks began on
// (reviewSnapshot.Left, with no PID for tracks on none) and one it left them
// on (reviewSnapshot.Stood), those of them that were on it. Of one they began
// on, Shared says other tracks were too, Files is what each item's own file
// said of it, by field, Name what it was called, Since the fields an undo that
// stopped found changed since, whose values go along, and Silent that the catalog
// alone had its id, as the nightly pass leaves one where no tags are written.
type reviewEntityDoc struct {
	Type   model.MergeEntity        `json:"type"`
	PID    string                   `json:"pid"`
	Name   string                   `json:"name,omitempty"`
	Items  []string                 `json:"items,omitempty"`
	Shared bool                     `json:"shared,omitempty"`
	Fields map[string]reviewFactDoc `json:"fields"`

	Files  map[string]map[string]string `json:"files,omitempty"`
	Since  []string                     `json:"since,omitempty"`
	Silent bool                         `json:"silent,omitempty"`
}

// reviewFactDoc is one field of an entity before an approval wrote it,
// attributed as it was. Applied is what the approval gave it, "" for a
// clear: a revert leaves a value that changed since alone. Joined marks one
// it wrote nothing over, as an earlier approval had given it already to the
// album its tracks joined, Value being then what the tracks' own files say, or to
// an artist they credit, Value being what the nightly pass had found.
// Handed is, while the approval is under way, what it first puts back there
// (planHandBack), which a stop can leave standing. InFile is, of an album
// the approval renamed its tracks off, what their files said in place of an
// earlier approval's Value, which only the album's first tracks were given.
type reviewFactDoc struct {
	Value    string                 `json:"value,omitempty"`
	Source   model.ProvenanceSource `json:"source,omitempty"`
	Provider string                 `json:"provider,omitempty"`
	Locked   bool                   `json:"locked,omitempty"`
	LockedBy reviewAttribution      `json:"lockedBy,omitzero"`
	Applied  string                 `json:"applied,omitempty"`
	Joined   bool                   `json:"joined,omitempty"`
	Handed   *string                `json:"handed,omitempty"`
	InFile   *string                `json:"inFile,omitempty"`
}

// before is the field as it was.
func (d reviewFactDoc) before() entityFact {
	return entityFact{Value: d.Value, Source: cmp.Or(d.Source, model.SourceTag), Provider: d.Provider, Locked: d.Locked, lockedBy: d.LockedBy}
}

// factDocOf keeps a fact as it stands.
func factDocOf(f entityFact) reviewFactDoc {
	return reviewFactDoc{Value: f.Value, Source: f.Source, Provider: f.Provider, Locked: f.Locked, LockedBy: f.lockedBy}
}

// same reports whether the entity holds the field as kept.
func (d reviewFactDoc) same(now entityFact) bool {
	return now.stillAs(d.before())
}

// kept is same, or that the files alone still say the value, as they do once the
// row went with an album all its songs had left.
func (d reviewFactDoc) kept(now entityFact) bool {
	return d.same(now) || now.Source == model.SourceTag && !now.Locked && now.Value == d.Value
}

// stillAs reports whether a field is as a decision left it: the same value of
// the same source, under the same lock. One taken off what an approval wrote only
// says that it may be replaced.
func (f entityFact) stillAs(left entityFact) bool {
	f.unset, left.unset = false, false
	if f.approvals() && left.approvals() {
		f.Locked, f.lockedBy = left.Locked, left.lockedBy
	}
	return f == left
}

// stands reports whether the entity still holds what the approval gave it,
// of an attempt that stopped before it could keep how it left the entity.
func (d reviewFactDoc) stands(now entityFact) bool {
	return (now.Value == d.Applied && !lockedByPerson(now.Locked, now.lockedBy.Source) || d.Handed != nil && now.Value == *d.Handed) && now.Source != model.SourceUser
}

// entityWrite is what an approval records on an album, group or artist.
// name is what the warnings call it, the album's title or the artist's
// name. back is the fields put back as they were before an earlier approval.
// earlier is, per field an earlier attempt's snapshot doc names, what that
// attempt gave it. facts is, of an album other tracks are on, what the release says
// of it in the place of all those: what it lacks goes with the id it holds.
type entityWrite struct {
	et              model.MergeEntity
	pid             model.PID
	name            string
	keyed           bool // by another id, which its files gave it (unkey)
	fields, earlier map[string]string
	back            map[string]entityFact
	facts           *model.ReleaseFacts
}

// planEntity keeps in the snapshot what an entity holds of fields and back,
// for the revert, and answers the write of them. A field an earlier attempt
// wrote keeps the doc of what stood before it.
func (s *reviewSnapshot) planEntity(et model.MergeEntity, pid model.PID, name string, facts map[string]entityFact, fields map[string]string, back map[string]entityFact) entityWrite {
	w := entityWrite{et: et, pid: pid, name: name, fields: fields, back: back, earlier: map[string]string{}}
	docs := s.entityDocs(et, pid)
	applied := maps.Clone(fields)
	for field, f := range back {
		if applied == nil {
			applied = map[string]string{}
		}
		applied[field] = f.Value
	}
	for field, value := range applied {
		doc, held := docs[field]
		if held {
			w.earlier[field] = doc.Applied
		} else {
			doc = factDocOf(facts[field])
		}
		doc.Applied, doc.Joined = value, false
		docs[field] = doc
	}
	return w
}

// factDoc is the snapshot's doc of an entity's field, where it has one.
func (s reviewSnapshot) factDoc(et model.MergeEntity, pid model.PID, field string) (reviewFactDoc, bool) {
	for _, e := range s.Entities {
		if e.Type == et && e.PID == string(pid) {
			d, ok := e.Fields[field]
			return d, ok
		}
	}
	return reviewFactDoc{}, false
}

// entityDocs is the snapshot's docs of an entity's fields, to add to.
func (s *reviewSnapshot) entityDocs(et model.MergeEntity, pid model.PID) map[string]reviewFactDoc {
	i := slices.IndexFunc(s.Entities, func(e reviewEntityDoc) bool { return e.Type == et && e.PID == string(pid) })
	if i < 0 {
		i = len(s.Entities)
		s.Entities = append(s.Entities, reviewEntityDoc{Type: et, PID: string(pid), Fields: map[string]reviewFactDoc{}})
	}
	return s.Entities[i].Fields
}

// approvalReach is how much of an album or group holding the id has an approval
// of the release or group want writes: all of one its tracks hold alone, or with
// others approved to the release. Of one that tracks nobody approved share, whose id
// it leaves, only what that lacks, and only where it is recorded as this release
// already. writes is false where it writes nothing, and shared says other tracks are
// on it.
func (l *Ingest) approvalReach(ctx context.Context, et model.MergeEntity, pid model.PID, edits approvalEdits, has, want string) (reach factReach, writes, shared bool) {
	shared, err := l.entityHoldsOthers(ctx, et, pid, edits.order)
	apart := shared
	if err == nil && shared && want != "" {
		apart, err = l.approvedApart(ctx, et, pid, edits.order, edits.standing)
	}
	if err != nil {
		l.log.Warn("reading an approved release's members", "entity", et, "pid", pid, "err", err)
	} else if !apart {
		return reachWhole, true, shared
	}
	return reachEmpty, want != "" && has == want, shared
}

// handBack is what an album or group an approval renames held as it began,
// and what stood before the earlier approvals that wrote it, which goes back
// first.
type handBack struct {
	et          model.MergeEntity
	pid         model.PID
	was, before map[string]entityFact
}

// facts is what goes back, each as the files': a merge moves an attribution
// and a lock onto the album that stands. What the nightly pass had found goes.
func (h handBack) facts() map[string]entityFact {
	out := make(map[string]entityFact, len(h.before))
	for field, f := range h.before {
		if f.found() && field != "mbid" {
			f.Value = ""
		}
		out[field] = entityFact{Value: f.Value, Source: model.SourceTag}
	}
	return out
}

// planHandBack keeps in the snapshot the albums and groups this approval's
// items are on (leave), and picks what earlier approvals wrote on those the
// items hold alone and are renamed off, or merged with into join's: the new
// name can be another album's, and the merge into it would give that album the
// earlier release's id, locks and type.
func (l *Ingest) planHandBack(ctx context.Context, edits approvalEdits, join *heldJoin, records *approvalRecords, snap *reviewSnapshot) ([]handBack, error) {
	var out []handBack
	seen := map[string]bool{}
	for _, item := range edits.moved() {
		it := edits.before[item]
		stays := edits.keepsAlbum(item)
		if join.takes(it) {
			stays = it.AlbumPID == join.album
		}
		for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
			pid := entityOf(it, et)
			if seen[string(et)+string(pid)] {
				continue
			}
			seen[string(et)+string(pid)] = true
			was, err := l.entityFacts(ctx, et, pid)
			if err != nil {
				return nil, err
			}
			if err := l.leave(ctx, snap, et, pid, was, edits); err != nil {
				return nil, err
			}
			if pid == "" {
				continue
			}
			before := map[string]entityFact{}
			for field, f := range was {
				if stays || f.Value == "" || !f.Locked || !f.approvals() {
					continue
				}
				b, ok := records.fact(ctx, edits, it.AlbumMBID, et, pid, field, f)
				if !ok && field == "type" {
					b = entityFact{Value: defaultGroupType, unset: true}
				}
				before[field] = b
			}
			if len(before) == 0 {
				continue
			}
			others, err := l.entityHoldsOthers(ctx, et, pid, edits.moved())
			if err != nil {
				return nil, classify(err)
			}
			if others {
				continue
			}
			h := handBack{et: et, pid: pid, was: was, before: before}
			back := h.facts()
			snap.planEntity(et, pid, it.Album, was, nil, back)
			docs := snap.entityDocs(et, pid)
			for field, f := range back {
				d := docs[field]
				d.Handed = &f.Value
				docs[field] = d
			}
			out = append(out, h)
		}
	}
	return out, nil
}

// leave keeps an album or group the approval finds items on whole, for those
// of them an earlier attempt did not keep it for already, with what each of
// their files names it.
func (l *Ingest) leave(ctx context.Context, s *reviewSnapshot, et model.MergeEntity, pid model.PID, facts map[string]entityFact, edits approvalEdits) error {
	e := reviewEntityDoc{Type: et, PID: string(pid), Fields: map[string]reviewFactDoc{}, Files: map[string]map[string]string{}}
	var items []*model.ItemView
	for _, item := range edits.moved() {
		if entityOf(edits.before[item], et) == pid && !slices.ContainsFunc(s.Left, func(d reviewEntityDoc) bool {
			return d.Type == et && slices.Contains(d.Items, string(item))
		}) {
			e.Items = append(e.Items, string(item))
			items = append(items, edits.before[item])
		}
	}
	if len(e.Items) == 0 {
		return nil
	}
	if pid != "" {
		var err error
		if e.Shared, err = l.othersOn(ctx, et, pid, edits.moved()); err != nil {
			return err
		}
		e.Name = l.entityName(ctx, et, pid)
	}
	e.Silent = facts["mbid"].Value != ""
	for _, it := range items {
		words := l.wordsInFile(ctx, it, et)
		if words != nil {
			e.Files[string(it.PID)] = words
		}
		if e.Silent = e.Silent && words != nil && words["mbid"] == ""; e.Silent {
			drift, err := l.itemWriteDrift(ctx, it)
			if err != nil {
				return err
			}
			e.Silent = !slices.Contains(drift.owed, string(et)+".mbid")
		}
	}
	files := sync.OnceValue(func() map[string]fileFact { return l.fileFacts(ctx, et, pid, items, edits) })
	for field, f := range facts {
		d := factDocOf(f)
		// The catalog knows nothing of the release of a track an edit took to an
		// album of its own, whatever its file says.
		others := f.Value != "" && (f.approvals() || f.found()) && (f.Locked || field != "mbid") || f.stated() && field != "mbid"
		if _, ok := meta.EntityFieldTagKey(et, field); ok && others {
			if own := files()[field].Value; own != f.Value {
				d.InFile = &own
			}
		}
		e.Fields[field] = d
	}
	s.Left = append(s.Left, e)
	return nil
}

// noteStood keeps in the snapshot the albums and groups a finished approval
// leaves its items on, whole, for the undo to tell what changed since.
func (l *Ingest) noteStood(ctx context.Context, s *reviewSnapshot, items []model.PID) {
	for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
		for pid, on := range l.entitiesOf(ctx, et, items) {
			facts, err := l.entityFacts(ctx, et, pid)
			if err != nil {
				l.log.Warn("keeping what an approval left", "entity", et, "pid", pid, "err", err)
				continue
			}
			d := reviewEntityDoc{Type: et, PID: string(pid), Fields: make(map[string]reviewFactDoc, len(facts))}
			for _, item := range on {
				d.Items = append(d.Items, string(item))
			}
			for field, f := range facts {
				d.Fields[field] = factDocOf(f)
			}
			s.Stood = append(s.Stood, d)
		}
	}
}

// stood is how the approval left the album or group pid, or the one items
// were on then, as a later approval's undo brings them to a new one. ok is
// false for an attempt that stopped.
func (s reviewSnapshot) stood(et model.MergeEntity, pid model.PID, items []model.PID) (reviewEntityDoc, bool) {
	i := slices.IndexFunc(s.Stood, func(d reviewEntityDoc) bool { return d.Type == et && d.PID == string(pid) })
	if i < 0 {
		i = slices.IndexFunc(s.Stood, func(d reviewEntityDoc) bool {
			return d.Type == et && slices.ContainsFunc(items, func(item model.PID) bool { return slices.Contains(d.Items, string(item)) })
		})
	}
	if i < 0 {
		return reviewEntityDoc{}, false
	}
	return s.Stood[i], true
}

// untouched reports whether a field of the album or group items are on now
// is as the decision left it. An undo's own doing counts as that: an empty
// value, and one from the files of an album the decision never left the items
// on; so does what an undo that stopped had put back. An edition field that is
// empty ahead of any undo is one somebody cleared, which leaves no other trace.
// A decision that stopped kept no word of how it left the album, so there all
// but a person's does.
func (s reviewSnapshot) untouched(et model.MergeEntity, pid model.PID, items []model.PID, field string, now entityFact) bool {
	d, kept := s.stood(et, pid, items)
	if cleared := kept && !s.Undoing && slices.Contains(editionFields, field); now.stated() && (now.empty() && !cleared || d.PID != string(pid)) {
		return true
	}
	if s.gaveBack(et, field, now) {
		return true
	}
	if kept {
		doc, wrote := s.factDoc(et, pid, field)
		return d.Fields[field].kept(now) || wrote && doc.kept(now)
	}
	return now.Source != model.SourceUser && !now.persons()
}

// gaveBack reports whether a field of an album or group is as one the decision
// renamed items off held it, or as the files' own of the same value, as an undo
// that stopped can leave it.
func (s reviewSnapshot) gaveBack(et model.MergeEntity, field string, now entityFact) bool {
	return slices.ContainsFunc(s.Left, func(d reviewEntityDoc) bool {
		was, ok := d.Fields[field]
		return ok && d.Type == et && (was.same(now) || now.Source == model.SourceTag && !now.Locked &&
			(now.Value == was.Value || was.InFile != nil && now.Value == *was.InFile))
	})
}

// gave reports whether the decision recorded id on an album or group.
func (s reviewSnapshot) gave(et model.MergeEntity, id string) bool {
	return id != "" && slices.ContainsFunc(s.Entities, func(e reviewEntityDoc) bool {
		return e.Type == et && e.Fields["mbid"].Applied == id
	})
}

// release is the id the decision applied to an album, or to its group.
func (s reviewSnapshot) release(et model.MergeEntity) string {
	if et == model.MergeReleaseGroup {
		return s.Group
	}
	return s.Release
}

// followEntities points the snapshot's last album and last group at the one
// the items are on now where none is on the recorded one: a later approval
// took them off it, and its undo brought them back to a new one of the name.
func (l *Ingest) followEntities(ctx context.Context, snap *reviewSnapshot, pids []model.PID) {
	for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
		last := -1
		for i, e := range snap.Entities {
			if e.Type == et {
				last = i
			}
		}
		on := l.entitiesOf(ctx, et, pids)
		if last < 0 || len(on) != 1 || on[model.PID(snap.Entities[last].PID)] != nil {
			continue
		}
		for pid := range on {
			snap.Entities[last].PID = string(pid)
		}
	}
}

// entitiesOf is the albums or groups items are on now, each with those on it.
func (l *Ingest) entitiesOf(ctx context.Context, et model.MergeEntity, items []model.PID) map[model.PID][]model.PID {
	out := map[model.PID][]model.PID{}
	for _, item := range items {
		if it, err := l.lib.Get(ctx, item); err == nil && entityOf(it, et) != "" {
			pid := entityOf(it, et)
			out[pid] = append(out[pid], item)
		}
	}
	return out
}

func itemPIDs(items []string) []model.PID {
	out := make([]model.PID, len(items))
	for i, item := range items {
		out[i] = model.PID(item)
	}
	return out
}

// leftEntity is what an undo gives back of an album or group its approval
// renamed items off, and the one they were on until the undo. own is, for a
// fact its files did not carry, what they said, and unwritten the facts the
// files have already: those the approval never wrote, and those changed since.
type leftEntity struct {
	et         model.MergeEntity
	items      []model.PID
	facts, own map[string]entityFact
	unwritten  map[string]bool
	was        model.PID
	// joins says others are on the album or group items go back to. parted says
	// those the approval left on one are on several now: by an undo that
	// stopped, their files hold still what it first gave them all. off says they
	// come off an album others stay on, and one that they go back
	// under one name in one folder, which keeps them one album with no id.
	joins, parted, off, one bool
	// since is the fields somebody changed since on the one they are on, whose
	// values go along.
	since map[string]bool
	// files is what the file of each said, as an item's reviewEntityDoc.Files,
	// and doc what the snapshot kept of the album or group.
	files map[string]map[string]string
	doc   reviewEntityDoc
}

// planLeft reads, ahead of an undo's writes, what the albums and groups its
// items were renamed off held. A field changed since on the one they are on
// is left out, as their files bring it along: what a person made of it goes
// with them as theirs, but for an id, which is one album's alone. changed says
// there were such fields, which the snapshot then holds as they are now: once
// the tracks have parted, nothing else would tell. joining is the items that go
// back to an album others are on, off those that come off one.
func (l *Ingest) planLeft(ctx context.Context, snap reviewSnapshot, joining map[model.PID]bool, off []model.PID) (out []leftEntity, changed bool, err error) {
	// Kept at the end: each album's are told by what all of them held.
	since := make([]map[string]reviewFactDoc, len(snap.Left))
	for i, d := range snap.Left {
		since[i] = map[string]reviewFactDoc{}
		for on, items := range l.entitiesOf(ctx, d.Type, itemPIDs(d.Items)) {
			e := leftEntity{et: d.Type, items: items, facts: map[string]entityFact{}, own: map[string]entityFact{}, unwritten: map[string]bool{}, was: on,
				since: map[string]bool{}, files: d.Files, doc: d, one: l.backAsOne(ctx, snap, items), off: slices.ContainsFunc(items, func(pid model.PID) bool { return slices.Contains(off, pid) })}
			for _, field := range d.Since {
				e.since[field] = true
			}
			for field, f := range d.Fields {
				// An earlier approval's is handed back first (planHandBack).
				e.unwritten[field] = field != "mbid" && !f.before().approvals() && !slices.ContainsFunc(snap.Entities, func(w reviewEntityDoc) bool {
					_, wrote := w.Fields[field]
					return wrote && w.Type == d.Type
				})
				// What a file said that no edit takes stays the file's.
				if _, ok := model.NormalizeIdentifierField(field, f.Value); ok {
					e.facts[field] = f.before()
				}
				if f.InFile != nil {
					e.own[field] = entityFact{Value: *f.InFile, Source: model.SourceTag}
				}
			}
			now, err := l.entityFacts(ctx, d.Type, on)
			if err != nil {
				return nil, false, err
			}
			files := sync.OnceValue(func() map[string]fileFact {
				views, before := []*model.ItemView{}, map[model.PID]*model.ItemView{}
				for _, item := range items {
					if it, err := l.lib.Get(ctx, item); err == nil {
						views, before[item] = append(views, it), it
					}
				}
				return l.fileFacts(ctx, d.Type, on, views, approvalEdits{before: before})
			})
			stood, _ := snap.stood(d.Type, on, items)
			others, err := l.othersOn(ctx, d.Type, on, itemPIDs(snap.tracks()))
			if err != nil {
				return nil, false, err
			}
			id := now["mbid"].Value
			goes := snap.gave(d.Type, id) || id != "" && id == snap.release(d.Type)
			for field, f := range now {
				untouched := snap.untouched(d.Type, on, items, field, f)
				if f.Value != "" && f.approvals() && (goes || d.Type == model.MergeAlbum && snap.says(field, f.Value)) && (e.off || !untouched) {
					// From the release that goes, in the files too: filled in since, or
					// by the last of the approvals that waited for each other. An undo
					// that stopped can have taken its id off.
					e.unwritten[field] = false
					continue
				}
				// Of an album theirs went into since, only what a person typed goes
				// along: the rest is that album's.
				if untouched || (e.off || others) && stood.PID != string(on) && f.Source != model.SourceUser {
					continue
				}
				since[i][field], e.since[field] = reviewFactDoc{}, true
				delete(e.facts, field)
				delete(e.own, field)
				if f.Source == model.SourceTag && !f.Locked && field != "mbid" {
					// A scan gives the album the first file's word. Each album
					// the tracks go back to takes its own files'.
					f.Value = files()[field].Value
				}
				if _, ok := model.NormalizeIdentifierField(field, f.Value); ok && field != "mbid" && !f.approvals() {
					e.facts[field], e.unwritten[field] = f, true
					since[i][field] = factDocOf(f)
				}
			}
			e.joins = slices.ContainsFunc(items, func(item model.PID) bool { return joining[item] })
			e.parted = len(l.entitiesOf(ctx, d.Type, itemPIDs(stood.Items))) > 1
			out = append(out, e)
		}
	}
	for i, fields := range since {
		for field, kept := range fields {
			if snap.Left[i].Fields[field] = kept; kept == (reviewFactDoc{}) {
				delete(snap.Left[i].Fields, field)
			}
			if !slices.Contains(snap.Left[i].Since, field) {
				snap.Left[i].Since = append(snap.Left[i].Since, field)
			}
			changed = true
		}
	}
	return out, changed, nil
}

// joining is those of pids an undo takes back to an album others are on, by the
// names each then has.
func (l *Ingest) joining(ctx context.Context, snap reviewSnapshot, pids []model.PID) (map[model.PID]bool, error) {
	out := map[model.PID]bool{}
	albums := map[string]map[string]bool{}
	for _, pid := range pids {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			continue
		}
		album, by := snap.namesBack(it)
		if identity.MatchKey(album) == "" {
			// The catalog has no album of such a name.
			continue
		}
		if albums[album] == nil {
			named, err := l.onAlbumsNamed(ctx, album)
			if err != nil {
				return nil, classify(err)
			}
			albums[album] = map[string]bool{}
			for _, o := range named {
				if !slices.Contains(pids, o.PID) {
					albums[album][identity.MatchKey(cmp.Or(o.AlbumArtist, o.Artist))] = true
				}
			}
		}
		out[pid] = albums[album][identity.MatchKey(by)]
	}
	return out, nil
}

// namesBack is the album title an item has once its fields are back, and the
// artist that keys the album with it.
func (s reviewSnapshot) namesBack(it *model.ItemView) (album, by string) {
	back := func(field, now string) string {
		if was, ok := s.Items[string(it.PID)][field]; ok {
			return was
		}
		return now
	}
	artist := back("artist", it.Artist)
	if doc, ok := s.Artists[string(it.PID)]; ok {
		artist = doc.Display
	}
	return back("album", it.Album), cmp.Or(back("album_artist", it.AlbumArtist), artist)
}

// backAsOne reports whether items go back under one name in one folder.
func (l *Ingest) backAsOne(ctx context.Context, snap reviewSnapshot, items []model.PID) bool {
	keys := map[string]bool{}
	for _, pid := range items {
		if it, err := l.lib.Get(ctx, pid); err == nil {
			album, by := snap.namesBack(it)
			keys[identity.MatchKey(album)+"\x00"+identity.MatchKey(by)+"\x00"+filepath.Dir(string(it.Path))] = true
		}
	}
	return len(keys) == 1
}

// onAlbumsNamed is the tracks on the albums of a name, as the catalog compares
// names: "Y" and "y" are one. Those that say the name just so are asked for
// themselves, as the search answers so many of a common word and no more.
func (l *Ingest) onAlbumsNamed(ctx context.Context, name string) ([]*model.ItemView, error) {
	named, err := l.lib.Query(ctx, visibleItems().Where("album", query.OpIs, name).Build(), "")
	if err != nil {
		return nil, err
	}
	found, err := l.lib.Search(ctx, name, read.SearchOptions{Limit: 500})
	if err != nil {
		return nil, err
	}
	var albums []any
	for _, h := range found.Albums {
		if identity.MatchKey(h.Title) == identity.MatchKey(name) {
			albums = append(albums, string(h.PID))
		}
	}
	if len(albums) == 0 {
		return named, nil
	}
	spelled, err := l.lib.Query(ctx, visibleItems().WhereNode(query.Cond{Field: "album_pid", Op: query.OpIn, Values: albums}).Build(), "")
	return append(named, spelled...), err
}

// part readies the album or group e for tracks that go back to more than one, or
// under another name: with a release's id on it an album stays in the group it is
// in, whatever its title, and a group's can be another's since. One the id alone
// keeps together has it all along, but for one the catalog alone had. The id is
// put back once each is on its own again: a file that leaves the one holding it
// keeps it. All else is put back then too, but not on one others are
// on, so ahead of that every file takes what was in the first such one's.
func (e reviewEntityDoc) part(left []leftEntity) {
	var joins *leftEntity
	n, one, named := 0, true, false
	for i, l := range left {
		if l.et == e.Type && l.was == model.PID(e.PID) && !l.off {
			n++
			one, named = one && l.one, named || !l.doc.Silent
			if l.joins && joins == nil {
				joins = &left[i]
			}
		}
	}
	if n < 2 {
		if d, ok := e.Fields["mbid"]; ok && n > 0 && (one || !named) {
			e.Fields["mbid"] = reviewFactDoc{Applied: d.Applied, Handed: d.Handed}
		}
		return
	}
	for field, d := range e.Fields {
		if field != "mbid" && joins == nil {
			continue
		}
		said := reviewFactDoc{Applied: d.Applied, Handed: d.Handed}
		if field != "mbid" {
			said.Value = joins.said(field)
		}
		e.Fields[field] = said
	}
}

// said is what the files of the items said of a field, by the album's word
// where they said nothing else.
func (e leftEntity) said(field string) string {
	if own, ok := e.own[field]; ok {
		return own.Value
	}
	return e.facts[field].Value
}

// otherwise reports whether the file of one of items said something else of a
// field of its album than value, or nothing, which then does not go into it.
func (s reviewSnapshot) otherwise(items []model.PID, field, value string) bool {
	return field != "mbid" && slices.ContainsFunc(items, func(pid model.PID) bool {
		d, _ := s.leftOf(model.MergeAlbum, pid)
		words, read := d.Files[string(pid)]
		own, _ := model.NormalizeIdentifierField(field, words[field])
		return read && own != value
	})
}

// putBackLeft gives the album or group each of the undone items is on now
// what the one it was renamed off held, where no other items are on it: the
// undo of tracks of several albums, or of an album other tracks have joined,
// takes them to a new one, and their files held one release's values alike.
// The album they were all on goes first, as it can hold an id that belongs
// on a new one, and the groups after every album, which can move to another's.
func (l *Ingest) putBackLeft(ctx context.Context, snap reviewSnapshot, left []leftEntity, undone []model.PID, said *undoWords) error {
	done := map[model.PID]bool{}
	for i := range 4 {
		et, stayed := model.MergeAlbum, i%2 == 0
		if i > 1 {
			et = model.MergeReleaseGroup
		}
		for _, e := range left {
			if e.et != et {
				continue
			}
			for pid, items := range l.entitiesOf(ctx, e.et, e.items) {
				if (pid == e.was) != stayed {
					continue
				}
				if done[pid] {
					// Somebody can have made one album of several since, or the
					// release did that has their id: it has what the first of
					// them held, and each file its id.
					now, err := l.entityFacts(ctx, e.et, pid)
					if err == nil {
						err = l.putIDBack(ctx, e, pid, items, now["mbid"], said)
					}
					if err != nil {
						return err
					}
					continue
				}
				done[pid] = true
				if err := l.putBackOn(ctx, snap, e, pid, items, undone, said); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// putBackOn is putBackLeft for one album or group and those of the items on
// it.
func (l *Ingest) putBackOn(ctx context.Context, snap reviewSnapshot, e leftEntity, pid model.PID, items, undone []model.PID, words *undoWords) error {
	others, err := l.entityHoldsOthers(ctx, e.et, pid, undone)
	if err != nil {
		return classify(err)
	}
	now, err := l.entityFacts(ctx, e.et, pid)
	if err != nil {
		return err
	}
	if id := e.facts["mbid"].Value; e.et == model.MergeReleaseGroup && id != "" && id != now["mbid"].Value {
		into, err := l.groupHolding(ctx, id)
		if err != nil {
			return err
		}
		if into != "" && into != pid && !others {
			return l.mergeGroup(ctx, e, into, pid, items, words)
		}
	}
	if others {
		return l.putIDBack(ctx, e, pid, items, now["mbid"], words)
	}
	// Into the files what they said, then into the catalog alone what the
	// album held over it. One that said something else has its own by now
	// (ownWords).
	writeBack := l.unitWritable(ctx, items)
	together := l.entitiesOf(ctx, e.et, undone)[pid]
	otherwise := func(field, v string) bool {
		return e.et == model.MergeAlbum && !e.since[field] && snap.otherwise(together, field, v)
	}
	said, over := map[string]entityFact{}, map[string]entityFact{}
	for field, f := range e.facts {
		f.unset = now[field].unset
		_, own := e.own[field]
		switch {
		case e.unwritten[field], !own && writeBack && otherwise(field, f.Value), field == "mbid" && e.doc.Silent:
			if f != now[field] {
				over[field] = f
			}
		case own && writeBack:
			over[field] = f
		// One the undo left on its album has it in the files already, but for an
		// id the edit took off with it.
		case pid != e.was || f != now[field] || e.parted || field == "mbid" && l.idLost(ctx, e, items):
			if said[field] = f; f.found() && field != "mbid" {
				// A pass that writes tags had it in the files too.
				said[field], over[field] = entityFact{Value: f.Value, Source: model.SourceTag}, f
			}
		}
	}
	for field, own := range e.own {
		if _, ok := model.NormalizeIdentifierField(field, own.Value); ok && writeBack && !e.unwritten[field] && !otherwise(field, own.Value) {
			said[field] = own
		}
	}
	if err := l.putBack(ctx, e.et, pid, said, writeBack, words); err != nil {
		return err
	}
	if f, ok := over["mbid"]; ok {
		// The catalog alone had it, and no file owed it.
		if err := l.makeBackEdits(ctx, e.et, pid, unowedEdits(map[string]entityFact{"mbid": f}), words); err != nil {
			return err
		}
		delete(over, "mbid")
	}
	if err := l.makeBackEdits(ctx, e.et, pid, backEdits(e.et, over, false), words); err != nil || e.et != model.MergeAlbum {
		return err
	}
	return l.foundAgain(ctx, pid, e.facts["mbid"].Value, over)
}

// mergeGroup makes one of the release group an undo gave items and the one that has
// the id theirs had. The files that name it again hold them there, and no fold does.
func (l *Ingest) mergeGroup(ctx context.Context, e leftEntity, into, from model.PID, items []model.PID, said *undoWords) error {
	if err := l.stopHere("merge groups"); err != nil {
		return err
	}
	rep, err := l.lib.Merge(ctx, e.et, into, from)
	if err != nil {
		return classify(err)
	}
	now, err := l.entityFacts(ctx, e.et, into)
	if err != nil {
		return err
	}
	if err := l.putIDBack(ctx, e, into, items, now["mbid"], said); err != nil {
		return err
	}
	for _, pid := range items {
		if it, err := l.lib.Get(ctx, pid); err != nil || l.wordsInFile(ctx, it, e.et)["mbid"] != now["mbid"].Value {
			return classify(err)
		}
	}
	if len(rep.Folds) == 0 {
		return nil
	}
	return classify(l.lib.UnfoldEntity(ctx, e.et, rep.Folds...))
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

// putIDBack writes an id into the files of items back on the album or group
// others kept it on, which named it before the undone approval took them off.
// An id goes into every file or none, so one another file lacks stays out.
func (l *Ingest) putIDBack(ctx context.Context, e leftEntity, pid model.PID, items []model.PID, now entityFact, said *undoWords) error {
	named := slices.ContainsFunc(items, func(pid model.PID) bool { return e.files[string(pid)]["mbid"] == now.Value })
	if was := e.facts["mbid"]; !named || was.Value == "" || was.Value != now.Value || !l.unitWritable(ctx, items) {
		return nil
	}
	members, err := l.membersOf(ctx, e.et, pid)
	if err != nil {
		return classify(err)
	}
	for _, it := range members {
		// One that went off with them takes it back with them.
		if slices.Contains(items, it.PID) || e.files[string(it.PID)]["mbid"] == now.Value || l.wordsInFile(ctx, it, e.et)["mbid"] == now.Value {
			continue
		}
		if !l.idLost(ctx, e, items) {
			return nil
		}
		what := "release"
		if e.et == model.MergeReleaseGroup {
			what = "release group"
		}
		for _, pid := range items {
			if own, err := l.lib.Get(ctx, pid); err == nil {
				said.add(l.fileWord(ctx, said.readers, own, "the MusicBrainz "+what+" id it had is not back in it, as other files of the "+what+" name none"))
			}
		}
		return nil
	}
	return l.makeBackEdits(ctx, e.et, pid, factEdits(map[string]entityFact{"mbid": now}, true), said)
}

// idLost reports whether a file of items names the id of its album or group no
// more that it named before the decision.
func (l *Ingest) idLost(ctx context.Context, e leftEntity, items []model.PID) bool {
	return slices.ContainsFunc(items, func(pid model.PID) bool {
		it, err := l.lib.Get(ctx, pid)
		own := e.files[string(pid)]["mbid"]
		return err == nil && own != "" && l.wordsInFile(ctx, it, e.et)["mbid"] != own
	})
}

// planReleaseIdentity picks the albums and groups the edited items now
// belong to that an approval records its release on (approvalReach), and
// what of it each takes, and keeps in the snapshot what each held for the
// revert: handed is what the approval gave back of them before it renamed
// them, and a value the items' own files brought to an album without one is
// what stood there. What an earlier approval wrote and this release has
// nothing for goes back to what that one replaced. Of a shared album or
// group that holds this release from an earlier approval, the snapshot keeps
// what the items' files say in its place, for the last of its songs undone.
// An album beside the one of the library that holds the release takes the rest
// of it, and the warnings say why (apartWords), as they name a value MusicBrainz
// has that the catalog takes for none.
func (l *Ingest) planReleaseIdentity(ctx context.Context, cand *reviewCandidateDoc, edits approvalEdits, join *heldJoin, handed []handBack, records *approvalRecords, snap *reviewSnapshot, readers decisionReaders) ([]entityWrite, []decisionWarning) {
	var writes []entityWrite
	var warnings []decisionWarning
	var items []*model.ItemView
	for _, pid := range edits.order {
		if it, err := l.lib.Get(ctx, pid); err == nil {
			items = append(items, it)
		}
	}
	var holders []model.PID
	if err := l.Reads.withHeld(ctx, func(m *heldMap) { holders = slices.Clone(m.byRelease[cand.MBID]) }); err != nil {
		// The write itself then finds the id held.
		l.log.Warn("reading which album holds an approved release", "release", cand.MBID, "err", err)
	}
	apart := func(album model.PID) bool { return len(holders) > 0 && !slices.Contains(holders, album) }
	put := func(it *model.ItemView) bool {
		return join != nil && it.AlbumPID == join.album && edits.before[it.PID].AlbumPID != join.album
	}
	seen := map[model.PID]bool{}
	plan := func(et model.MergeEntity, pid model.PID, album string) {
		if pid == "" || seen[pid] {
			return
		}
		seen[pid] = true
		now, err := l.entityFacts(ctx, et, pid)
		if err != nil {
			warnings = append(warnings, l.errorWarning(readers, album+": the release's details were not recorded: ", err))
			return
		}
		facts := now
		var h handBack
		if i := slices.IndexFunc(handed, func(h handBack) bool { return h.et == et && h.pid == pid }); i >= 0 {
			h = handed[i]
			facts = h.was
		}
		want, refused := releaseFacts(et, cand)
		if et == model.MergeAlbum && want["mbid"] != "" && apart(pid) {
			delete(want, "mbid")
			warnings = append(warnings, l.apartWords(ctx, cand, album, join, readers))
		}
		has, id := facts["mbid"], want["mbid"]
		reach, ok, shared := l.approvalReach(ctx, et, pid, edits, has.Value, id)
		if !ok {
			l.log.Info("an approved release is not recorded: other items share it", "entity", et, "pid", pid)
			if et == model.MergeAlbum && want["mbid"] != "" {
				warnings = append(warnings, readers.word(func(reader *UserCtx) string {
					return album + ": the album has songs that were not approved here, so the release is not recorded on it" + advice(reader, ". Rematch the album to match them all")
				}))
			}
			return
		}
		for _, r := range refused {
			if f := facts[r.field]; !f.persons() && (reach == reachWhole || f.empty()) {
				w := everyones(album + ": the release's " + r.field + " on MusicBrainz, " + r.value + ", is not a valid one, so it is not recorded")
				if !slices.Contains(warnings, w) {
					warnings = append(warnings, w)
				}
			}
		}
		on := slices.DeleteFunc(slices.Clone(items), func(it *model.ItemView) bool { return entityOf(it, et) != pid })
		files := sync.OnceValue(func() map[string]fileFact { return l.fileFacts(ctx, et, pid, on, edits) })
		joined := slices.ContainsFunc(on, put)
		// The release whose approval wrote what is replaced here.
		release := edits.before[on[0].PID].AlbumMBID
		before := maps.Clone(facts)
		fields, back := map[string]string{}, map[string]entityFact{}
		if et == model.MergeAlbum && reach == reachEmpty {
			lacks := sharedFacts(cand)
			writes = append(writes, entityWrite{et: et, pid: pid, name: album, facts: &lacks})
			clear(want)
		}
		for field, v := range want {
			if v == "" && shared && has.Value == id {
				// The others' approvals of it gave what there is.
				continue
			}
			f, holder := facts[field], pid
			if field != "mbid" && et == model.MergeAlbum && f.stated() {
				if b, ok := files()[field]; ok && (f.Value == "" || f.Value == b.Value) {
					if v != "" && !b.valid {
						// No revert could put the file's own back.
						continue
					}
					before[field] = entityFact{Value: b.Value, Source: model.SourceTag}
					if v == "" {
						f, holder = b.entityFact, b.left
					}
				}
			}
			if v != "" && f.Value == v && f.persons() && reach == reachWhole {
				edits.agreedFacts[pid] = append(edits.agreedFacts[pid], string(et)+"."+field)
			}
			if !f.takes(field, v, reach) {
				// Handed back, a value the two releases share, or the id of an album with
				// no song of its own left whose file would lend it.
				if now[field] != facts[field] || field == "mbid" && joined && reach == reachWhole && v != "" && files()[field].Value != v {
					fields[field] = v
				}
				continue
			}
			if v == "" {
				was, ok := h.before[field]
				if !ok {
					was, _ = records.fact(ctx, edits, release, et, holder, field, f)
				}
				if was.empty() || was.found() {
					// Nobody's: the files' again, or the next pass's to find.
					was = entityFact{Source: model.SourceTag}
				}
				if now[field] != was {
					back[field] = was
				}
				continue
			}
			fields[field] = v
		}
		if len(fields)+len(back) > 0 {
			w := snap.planEntity(et, pid, album, before, fields, back)
			if id := now["mbid"]; id.Value != "" && id.Source == model.SourceTag && fields["mbid"] != "" && fields["mbid"] != id.Value {
				w.keyed = true
				docs, none := snap.entityDocs(et, pid), ""
				d := docs["mbid"]
				d.Handed = &none
				docs["mbid"] = d
			}
			writes = append(writes, w)
		}
		if shared && has.Value == id && has.Locked && has.approvals() {
			came := slices.ContainsFunc(on, func(it *model.ItemView) bool { return entityOf(edits.before[it.PID], et) != pid })
			snap.joinEntity(et, pid, facts, fields, files(), came)
		}
	}
	for _, it := range items {
		plan(model.MergeAlbum, it.AlbumPID, it.Album)
		plan(model.MergeReleaseGroup, it.ReleaseGroupPID, it.Album)
	}
	return writes, warnings
}

// joinEntity keeps in the snapshot what the approved tracks' files say in
// place of what an earlier approval gave the album or group they share and
// this one leaves standing, for the undo that finds them alone on it. What
// that approval replaced was the first tracks', and an undo would write it
// into these files. came says they came to it from another album: tracks
// that were on it can carry the earlier approval's own values.
func (s *reviewSnapshot) joinEntity(et model.MergeEntity, pid model.PID, facts map[string]entityFact, writes map[string]string, files map[string]fileFact, came bool) {
	for field, f := range facts {
		own := files[field]
		switch _, wrote := writes[field]; {
		case wrote, f.Value == "", !f.Locked, !f.approvals():
			continue
		case field == "type":
			own.Value = defaultGroupType
		case own.Value != "" && !own.valid:
			// The undo would write over what it cannot put back.
			continue
		case !own.valid:
			own.Value = ""
		}
		if own.Value == f.Value && !came {
			continue
		}
		if docs := s.entityDocs(et, pid); docs[field] == (reviewFactDoc{}) {
			docs[field] = reviewFactDoc{Value: own.Value, Source: model.SourceTag, Applied: f.Value, Joined: true}
		}
	}
}

// fileFact is a field of an album or group as the files of an approval's
// tracks say it, where they do: as the catalog stores it, or not valid where
// it takes no such value from an edit, as a country of "US & Europe". left is the
// album or group the tracks came from: where another than they are on holds the same
// value from an earlier approval, the value is attributed so.
type fileFact struct {
	entityFact
	valid bool
	left  model.PID
}

// fileFacts reads what the items' own files say of the album or group they
// are on now, each field from the first file that has it.
func (l *Ingest) fileFacts(ctx context.Context, et model.MergeEntity, pid model.PID, items []*model.ItemView, edits approvalEdits) map[string]fileFact {
	out := map[string]fileFact{}
	for _, it := range items {
		doc, err := waxlabel.ParseFile(ctx, string(it.Path), waxlabel.WithUnmeasuredAudio())
		if err != nil {
			l.log.Info("reading what an approved file says of its album", "item", it.PID, "err", err)
			continue
		}
		left := entityOf(edits.before[it.PID], et)
		var held map[string]entityFact
		if left != "" && left != pid {
			// Gone where the tracks were all it had.
			held, _ = l.entityFacts(ctx, et, left)
		}
		for _, field := range []string{"mbid", "barcode", "label", "catalog_number", "country"} {
			key, ok := meta.EntityFieldTagKey(et, field)
			vals, has := doc.Get(tag.Key(key))
			if _, found := out[field]; found || !ok || !has || len(vals) == 0 {
				continue
			}
			own := strings.TrimSpace(vals[0])
			if field == "label" || field == "catalog_number" {
				own = model.JoinEditionValues(vals)
			}
			if own == "" || field == "mbid" && idOf(own) == "" {
				continue
			}
			f := fileFact{left: left}
			f.Source = model.SourceTag
			if f.Value, f.valid = model.NormalizeIdentifierField(field, own); !f.valid {
				f.Value = own
			}
			if h := held[field]; h.Value == f.Value && h.Locked && h.approvals() {
				f.entityFact = h
			}
			out[field] = f
		}
	}
	return out
}

// planArtistIdentity picks the artists the edited items credit, as
// performers and as album artist, that an approval records the release's
// artist ids on, and keeps in the snapshot what each held for the revert.
// An artist takes the id of the credit its name matches: the track's own
// credit where its pairing has one, else the release's (an album artist
// always the release's). Only an artist with no id of its own takes one, or
// one the nightly pass found, which went by the name alone: an id a file, a
// person or an earlier approval gave stays, as does a person's lock on none.
// One an earlier attempt gave an id takes this one's. One this approval
// renamed, which an earlier approval gave an id, loses it with the name,
// whatever the release has for it. An artist named
// for a joint credit (an album artist "A & B") matches no single credit,
// and an artist whose name two credits share with two ids takes neither.
func (l *Ingest) planArtistIdentity(ctx context.Context, cand *reviewCandidateDoc, trackCredits map[model.PID][]reviewCreditDoc, order []model.PID, records *approvalRecords) []entityWrite {
	snap := records.own
	type credited struct {
		name    string
		ids     []string
		renamed bool
	}
	found := map[model.PID]*credited{}
	var artists []model.PID
	note := func(pid model.PID, name string, credits []reviewCreditDoc) {
		if pid == "" {
			return
		}
		c, key := found[pid], identity.MatchKey(name)
		if c == nil {
			was := snap.CreditedAs[string(pid)]
			c = &credited{name: name, renamed: was != "" && identity.MatchKey(was) != key}
			found[pid] = c
			artists = append(artists, pid)
		}
		if key == "" {
			return
		}
		i := slices.IndexFunc(credits, func(c reviewCreditDoc) bool { return identity.MatchKey(c.Name) == key })
		if i >= 0 && isUUID(credits[i].MBID) && !slices.Contains(c.ids, credits[i].MBID) {
			c.ids = append(c.ids, credits[i].MBID)
		}
	}
	for _, pid := range order {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			continue
		}
		credits := trackCredits[pid]
		if len(credits) == 0 {
			credits = cand.Credits
		}
		if contributors, err := l.lib.Credits(ctx, pid); err == nil {
			for _, c := range contributors {
				if c.Role == model.RoleArtist {
					note(c.ArtistPID, c.Name, credits)
				}
			}
		}
		if it.AlbumArtistPID != "" {
			if info, err := l.lib.EntityByPID(ctx, read.EntityArtist, it.AlbumArtistPID); err == nil && info != nil {
				note(it.AlbumArtistPID, info.Name, cand.Credits)
			}
		}
	}
	var writes []entityWrite
	for _, pid := range artists {
		c := found[pid]
		if len(c.ids) != 1 && !c.renamed {
			continue
		}
		facts, err := l.entityFacts(ctx, model.MergeArtist, pid)
		if err != nil {
			continue
		}
		// One an earlier attempt gave an id, which it still holds, takes
		// this one's.
		have := facts["mbid"]
		earlier := slices.ContainsFunc(snap.Entities, func(e reviewEntityDoc) bool {
			return e.Type == model.MergeArtist && e.PID == string(pid)
		})
		if len(c.ids) == 1 && have.Value == c.ids[0] && !have.found() {
			if _, held := snap.factDoc(model.MergeArtist, pid, "mbid"); !held && have.Locked && have.approvals() {
				// Another approval's: the last of them taken back takes it off, where
				// these songs came to credit the artist or it was over the pass's.
				before, found, over := records.guess(ctx, pid, have.Value)
				if over || !has(snap.CreditedAs, string(pid)) {
					for _, d := range found {
						l.keepFound(records.entryID, snap, d)
					}
					doc := factDocOf(before)
					doc.Applied, doc.Joined = have.Value, true
					snap.entityDocs(model.MergeArtist, pid)["mbid"] = doc
				}
			}
			continue
		}
		if c.renamed && have.Value != "" && have.approvals() {
			// First and apart: the release's own can be another artist's.
			writes = append(writes, snap.planEntity(model.MergeArtist, pid, c.name, facts, nil, map[string]entityFact{"mbid": {Source: model.SourceTag}}))
			have = entityFact{}
		}
		if len(c.ids) == 1 && (earlier || have.found() || have.Value == "" && !have.Locked) {
			writes = append(writes, snap.planEntity(model.MergeArtist, pid, c.name, facts, map[string]string{"mbid": c.ids[0]}, nil))
		}
	}
	return writes
}

// writeReleaseIdentity records what is planned of the release and the
// artist ids, locked, and writes what a file carries into the unit's files. An
// artist's id goes into every file crediting them, so the catalog alone has that of
// one whom others credit too, and it takes all of them first: a file lists an id for
// everybody it credits or for nobody. An album other tracks share takes what it lacks
// as found by the id it holds, which no file owes. A field the
// write misses keeps the snapshot doc it had before. An id another entity
// already holds costs that id alone. That, a file the write missed, and an
// entity that took nothing are named in the warnings, but for a song gone from
// disk, an id one file keeps out of them all once, and an artist's that a file
// cannot list for want of another's.
func (l *Ingest) writeReleaseIdentity(ctx context.Context, writes []entityWrite, edits approvalEdits, snap *reviewSnapshot, readers decisionReaders) (warnings []decisionWarning, failed map[model.PID]bool) {
	order := edits.order
	failed = map[model.PID]bool{}
	said := map[decisionWarning]bool{}
	warn := func(w decisionWarning) {
		if !said[w] {
			said[w] = true
			warnings = append(warnings, w)
		}
	}
	writeBack := len(writes) > 0 && l.unitWritable(ctx, order)
	idOut := false
	// unwritten reports an edit that stands in the catalog, and says which files missed it.
	unwritten := func(w entityWrite, err error) bool {
		wbe, ok := errors.AsType[*waxbin.WriteBackError](err)
		if !ok {
			return false
		}
		failed[w.pid] = true
		for _, f := range wbe.Failures {
			if idKey(f.Key) {
				if !idOut {
					warn(l.idsOutWords(ctx, w.name, order, f.Reason, readers))
				}
				idOut = true
				continue
			}
			if f.Key == meta.ArtistIDTagKey || f.Key == meta.AlbumArtistIDTagKey {
				l.log.Info("an approved artist's id is not in a file", "artist", w.pid, "file", f.FilePID, "why", f.Reason)
				continue
			}
			warn(readers.word(func(reader *UserCtx) string {
				if !l.mayReadFailure(ctx, reader, f) {
					return ""
				}
				return l.writeBackWarning(reader, f)
			}))
		}
		return true
	}
	write := func(w entityWrite, e factEdit) {
		idHeld, err := l.editFacts(ctx, w.et, w.pid, e.fields, e.opts)
		if idHeld {
			snap.unplanEntity(w, "mbid")
			switch w.et {
			case model.MergeAlbum:
				warn(everyones(w.name + ": another album already holds this release, so it is not recorded on this one"))
			case model.MergeArtist:
				warn(everyones(w.name + ": another artist in the library already holds this artist's MusicBrainz id, so it is not recorded on this one"))
			default:
				warn(everyones(w.name + ": another release group in the library already holds this release's group, so it is not recorded on this album's"))
			}
		}
		if err = l.pastGone(ctx, w.et, w.pid, err); err == nil {
			return
		}
		if unwritten(w, err) {
			return
		}
		snap.unplanEntity(w, slices.Collect(maps.Keys(e.fields))...)
		what := ": the release's details were not recorded: "
		if w.et == model.MergeArtist {
			what = ": the artist's MusicBrainz id was not recorded: "
		}
		l.log.Warn("recording an approved release", "entity", w.et, "pid", w.pid, "err", err)
		warn(l.errorWarning(readers, w.name+what, classify(err)))
	}
	for _, w := range writes {
		if w.keyed {
			if err := l.unkey(ctx, w, writeBack); err != nil {
				l.log.Warn("taking the release its files gave an album off it", "entity", w.et, "pid", w.pid, "err", err)
			}
		}
		if w.facts != nil {
			if _, err := l.lib.ApplyAlbumFacts(ctx, w.pid, *w.facts); err != nil {
				l.log.Warn("filling in an album that holds an approved release", "pid", w.pid, "err", err)
				warn(l.errorWarning(readers, w.name+": the release's details were not recorded: ", classify(err)))
			}
			continue
		}
		into := writeBack && w.et != model.MergeArtist
		if len(w.fields) > 0 {
			write(w, factEdit{w.fields, entityEditAs(model.SourceEnrichment, reviewMatchProvider, true, into)})
		}
		for _, e := range backEdits(w.et, w.back, into) {
			write(w, e)
		}
	}
	paid := map[model.PID]bool{}
	for _, w := range writes {
		if !writeBack || w.et != model.MergeArtist || paid[w.pid] {
			continue
		}
		paid[w.pid] = true
		others, err := l.entityHoldsOthers(ctx, w.et, w.pid, edits.moved())
		if err == nil && !others {
			err = l.payArtistID(ctx, w.pid)
		}
		if err != nil && !unwritten(w, err) {
			l.log.Warn("writing an approved artist's id into the files", "artist", w.pid, "err", err)
		}
	}
	return warnings, failed
}

// payArtistID makes the edit of the id an artist has, or has none of, again for the
// files crediting them.
func (l *Ingest) payArtistID(ctx context.Context, pid model.PID) error {
	facts, err := l.entityFacts(ctx, model.MergeArtist, pid)
	if err != nil {
		return err
	}
	e := factEdits(map[string]entityFact{"mbid": facts["mbid"]}, true)[0]
	_, err = l.lib.EditEntity(ctx, model.MergeArtist, pid, e.fields, e.opts)
	return err
}

// unkey takes an id that its files gave an album or group off it, ahead of another:
// it is keyed by the first, and that release's own rip would land there later. Its
// files lose it with that, also where one that is gone keeps the other out of them all.
// Sent with another field, the clear is refused where it would make one of the album
// and another of its names, which then stays keyed as it is.
func (l *Ingest) unkey(ctx context.Context, w entityWrite, writeBack bool) error {
	facts, err := l.entityFacts(ctx, w.et, w.pid)
	if err != nil {
		return err
	}
	beside := map[model.MergeEntity]string{model.MergeAlbum: "country", model.MergeReleaseGroup: "type"}[w.et]
	_, err = l.lib.EditEntity(ctx, w.et, w.pid, map[string]string{"mbid": "", beside: facts[beside].Value},
		waxbin.EntityEditOptions{Force: true, Source: model.SourceTag, WriteBack: writeBack})
	if _, partly := errors.AsType[*waxbin.WriteBackError](err); partly || waxerr.Is(err, waxerr.CodeConflict) {
		return nil
	}
	return classify(err)
}

// unplanEntity puts fields of an entity's snapshot doc back as they were
// before a write that missed them: what an earlier attempt gave each, or
// nothing.
func (s *reviewSnapshot) unplanEntity(w entityWrite, fields ...string) {
	i := slices.IndexFunc(s.Entities, func(e reviewEntityDoc) bool { return e.Type == w.et && e.PID == string(w.pid) })
	if i < 0 {
		return
	}
	docs := s.Entities[i].Fields
	for _, field := range fields {
		doc, held := docs[field]
		if was, earlier := w.earlier[field]; held && earlier {
			doc.Applied = was
			docs[field] = doc
			continue
		}
		delete(docs, field)
	}
	if len(docs) == 0 {
		s.Entities = slices.Delete(s.Entities, i, i+1)
	}
}

// entityHoldsOthers reports whether an album or release group has
// members besides pids, or an artist is credited by items besides pids,
// in any role a track or a book names it in. A song whose file is gone holds
// its album no more than one in the trash: it goes along with it.
func (l *Ingest) entityHoldsOthers(ctx context.Context, et model.MergeEntity, pid model.PID, pids []model.PID) (bool, error) {
	var where query.Node = query.Cond{Field: "album_pid", Op: query.OpIs, Value: string(pid)}
	items := visibleItems()
	if et != model.MergeArtist {
		items = items.Where("state", query.OpIsNot, string(model.StateMissing))
	}
	switch et {
	case model.MergeReleaseGroup:
		where = query.Cond{Field: "release_group_pid", Op: query.OpIs, Value: string(pid)}
	case model.MergeArtist:
		var roles []query.Node
		for _, f := range []string{"artist_pid", "album_artist_pid", "credit_artist_pid", "author_pid", "narrator_pid"} {
			roles = append(roles, query.Cond{Field: f, Op: query.OpIs, Value: string(pid)})
		}
		where = query.Or{Nodes: roles}
	}
	// One more than pids is enough to find one that is not among them.
	members, err := l.lib.Query(ctx, items.WhereNode(where).Limit(len(pids)+1).Build(), "")
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(members, func(it *model.ItemView) bool { return !slices.Contains(pids, it.PID) }), nil
}

// coverStanding is the front a track has, as the cover of an approved release
// meets it. rank is what a cover must better: one an approval of another
// release put there counts as none, and one of this release's by what it is
// of. approvals says it is an approval's, by whose lock it is under, and small
// that the archive's large picture of the same rank betters it. kept is a front
// no approval's goes over: a person's, on the track or its album, and a file's
// own. bare is a download's picture or none.
type coverStanding struct {
	model.ArtRoleInfo
	rank                         int
	approvals, small, kept, bare bool
}

// wants reports whether a cover of src is better than the one standing.
func (s coverStanding) wants(src coverAsker) bool {
	return !s.kept && (src.rank < s.rank || src.rank == s.rank && s.small && src.provider == enrich.ProviderCoverArt)
}

// coverStands reads the front of a track for r. doc is what the approval that
// asks put there already. A track it owes a cover (owed) goes by its own front
// alone, where another shows its album's or a sibling's: those are what the
// approval gave them.
func (l *Ingest) coverStands(ctx context.Context, r releaseAsk, it *model.ItemView, doc reviewCoverDoc, owed bool) (coverStanding, error) {
	ref := model.EntityRef{Type: model.ArtTrack, PID: it.PID}
	own, err := l.Editor.frontSlot(ctx, ref)
	if err != nil {
		return coverStanding{}, err
	}
	s := coverStanding{ArtRoleInfo: own, rank: artRankNone}
	if own.SourceHash != "" && own.Source == model.SourceEnrichment {
		by := reviewAttribution{Source: own.LockSource, Provider: own.LockProvider}
		s.approvals = by == approvalHolder || !own.Locked && doc.gave(own.SourceHash)
	}
	switch {
	case s.approvals:
		s.small = own.Provider != enrich.ProviderCoverArt || !strings.HasSuffix(own.SourceURL, "-1200")
		switch {
		case archiveCoverOf(own.Attribution, r.mbid):
			s.rank = artRankRelease
		case archiveCoverOf(own.Attribution, r.group), doc.gave(own.SourceHash):
			s.rank = artRankGroup
		}
	case own.Locked:
		s.rank = artRankHeld
	case own.SourceHash != "" || !owed:
		s.rank = l.frontArtRank(ctx, ref, false)
		if s.rank == artRankRelease && own.SourceHash != "" && !archiveCoverOf(own.Attribution, r.mbid) {
			// Another release's, unpinned or fetched by hand, is no match by this one.
			s.rank = artRankGroup
		}
	}
	s.kept = s.rank == artRankFile || !s.approvals && s.rank <= artRankRelease
	s.bare = !s.approvals && s.rank >= artRankDownload
	// An approval's cover of another release goes, whoever chose the album's.
	if other := s.approvals && s.rank == artRankNone; !s.kept && !other && it.AlbumPID != "" {
		album, err := l.albumFront(ctx, it.AlbumPID)
		if err != nil {
			return s, err
		}
		s.kept = album.Locked || album.Had && album.Source == model.SourceUser
	}
	return s, nil
}

// archiveCoverOf reports whether a is the archive's front of the release or
// release group id.
func archiveCoverOf(a model.Attribution, id string) bool {
	return id != "" && a.Provider == enrich.ProviderCoverArt && strings.Contains(strings.ToLower(a.SourceURL), "/"+strings.ToLower(id)+"/")
}

// approvalWant is a track whose front an approval's cover may replace, as it
// stands.
type approvalWant struct {
	it *model.ItemView
	coverStanding
}

// name is the track as a warning calls it.
func (w approvalWant) name() string { return filepath.Base(string(w.it.Path)) }

// coverWants is those of pids whose front a cover of r may replace.
func (l *Ingest) coverWants(ctx context.Context, r releaseAsk, pids []model.PID, snap reviewSnapshot) []approvalWant {
	if l.releaseCovers == nil {
		return nil
	}
	var out []approvalWant
	for _, pid := range pids {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			continue
		}
		s, err := l.coverStands(ctx, r, it, snap.Covers[string(pid)], false)
		if err != nil {
			l.log.Warn("reading the front an approval may replace", "item", pid, "err", err)
			continue
		}
		if !s.kept {
			out = append(out, approvalWant{it, s})
		}
	}
	return out
}

// storedCover is the picture the review rows drew of r, by its rank: the
// release's, or its group's where the release is known to have none. nil for
// neither.
func (l *Ingest) storedCover(r releaseAsk) (*fetchedFront, int) {
	s := l.candidateCovers
	stored := func(k coverKey, address string) *fetchedFront {
		data, format, ok := s.fetched(k)
		if !ok {
			return nil
		}
		return &fetchedFront{raw: data, opts: waxbin.ArtEditOptions{
			Source: model.SourceEnrichment, Provider: enrich.ProviderCoverArt, SourceURL: address, Format: format,
		}}
	}
	none := r.noFront
	if k, ok := releaseCoverKey(r.mbid); ok {
		if f := stored(k, l.releaseCovers.FrontCoverURL(r.mbid)); f != nil {
			return f, artRankRelease
		}
		st := s.state(k)
		none = none || st.miss && s.now().Sub(st.asked) < coverMissTTL
	} else {
		none = true
	}
	if k, ok := groupCoverKey(r.group); ok && none {
		return stored(k, l.releaseCovers.GroupFrontCoverURL(r.group)), artRankGroup
	}
	return nil, 0
}

// approvalCoverWrite is the stored cover going onto a track. kept is where
// this attempt kept the front it replaces, "" for none; before is the snapshot
// doc an earlier attempt left for the track.
type approvalCoverWrite struct {
	approvalWant
	front  *fetchedFront
	kept   string
	before *reviewCoverDoc
}

// planApprovalArt picks the tracks the stored cover of r goes onto as the
// decision answers, and keeps the front each has for the revert. It asks
// nobody: what is not in the store is owed (oweCovers). It never fails the
// approval.
func (l *Ingest) planApprovalArt(ctx context.Context, entryID string, r releaseAsk, wants []approvalWant, snap *reviewSnapshot) ([]approvalCoverWrite, []decisionWarning) {
	if len(wants) == 0 {
		return nil, nil
	}
	front, rank := l.storedCover(r)
	if front == nil {
		return nil, nil
	}
	var writes []approvalCoverWrite
	var warnings []decisionWarning
	for _, w := range wants {
		if rank >= w.rank {
			continue
		}
		write, ok := l.keepApprovalFront(ctx, entryID, w, front, snap)
		if !ok {
			warnings = append(warnings, everyones(w.name()+": the cover it had could not be kept for a revert, so it was not replaced"))
			continue
		}
		writes = append(writes, write)
	}
	return writes, warnings
}

// keepApprovalFront keeps the front an approval's cover replaces on a track,
// for the revert, and records in the snapshot the cover going in beside the
// one that stands. An earlier doc of the track's stays: the front it kept is
// the one from before the approval. ok is false when the front could not be
// kept.
func (l *Ingest) keepApprovalFront(ctx context.Context, entryID string, w approvalWant, front *fetchedFront, snap *reviewSnapshot) (approvalCoverWrite, bool) {
	pid := w.it.PID
	write := approvalCoverWrite{approvalWant: w, front: front}
	if snap.Covers == nil {
		snap.Covers = map[string]reviewCoverDoc{}
	}
	if doc, ok := snap.Covers[string(pid)]; ok {
		before := doc
		write.before = &before
		if doc.Applied = ""; before.gave(w.SourceHash) {
			doc.Applied = w.SourceHash
		}
		doc.Coming = art.Hash(front.raw)
		snap.Covers[string(pid)] = doc
		return write, true
	}
	ref := model.EntityRef{Type: model.ArtTrack, PID: pid}
	prior := reviewCoverDoc{Coming: art.Hash(front.raw)}
	resolve := l.lib.ResolveArt
	if l.resolveArtHook != nil {
		resolve = l.resolveArtHook
	}
	blob, err := resolve(ctx, ref, model.ArtRoleFront, 0)
	if err != nil && KindOf(err) != KindNotFound {
		// The item was ranked from a front just now: an error is no
		// proof it has none, and a revert would delete it.
		l.log.Warn("reading the front an approval replaces", "item", pid, "err", err)
		return write, false
	}
	var data []byte
	var format string
	var a model.Attribution
	placeholder := false
	if err == nil {
		if blob.Level == model.ArtTrack && !blob.Derived {
			data, format, a, placeholder = blob.Bytes, blob.Format, blob.Attribution, blob.Placeholder
		} else {
			// The walk answers an album's or a sibling's cover above the
			// item's own placeholder, which the cover replaces all the same.
			own, pic, ok := l.ownFrontPicture(ctx, ref, string(w.it.Path))
			if !ok {
				return write, false
			}
			if own != nil {
				data, format, a, placeholder = pic, own.Format, own.Attribution, own.Placeholder
			}
		}
	}
	if data != nil {
		kept := l.keptCoverPath(entryID, pid)
		err := os.MkdirAll(filepath.Dir(kept), 0o755)
		if err == nil {
			err = writeFileCrashSafe(kept, data, 0o600)
		}
		if err != nil {
			// Without the old front the revert could not put it back.
			l.log.Warn("keeping the front an approval replaces", "item", pid, "err", err)
			return write, false
		}
		write.kept = kept
		prior.Had, prior.Format, prior.Source, prior.Provider, prior.SourceURL = true, format, a.Source, a.Provider, a.SourceURL
		prior.Locked, prior.LockedBy = w.Locked, reviewAttribution{Source: w.LockSource, Provider: w.LockProvider}
		prior.Placeholder = placeholder
	}
	snap.Covers[string(pid)] = prior
	return write, true
}

// ownFrontPicture reads the picture an item's own front slot holds from
// the item's file at path, for a slot the walk answers above. The catalog
// keeps a picture within art.MaxSourceDim as it arrived, so the file's
// copy hashes to the slot's. own is nil for an empty slot; ok is false
// when the file holds no picture matching the slot (one stored scaled),
// which a revert could not put back.
func (l *Ingest) ownFrontPicture(ctx context.Context, ref model.EntityRef, path string) (own *model.ArtRoleInfo, data []byte, ok bool) {
	roles, err := l.lib.ArtRoles(ctx, ref)
	if err != nil {
		l.log.Warn("reading the front an approval replaces", "item", ref.PID, "err", err)
		return nil, nil, false
	}
	for i := range roles {
		if roles[i].Role == model.ArtRoleFront && roles[i].SourceHash != "" {
			own = &roles[i]
		}
	}
	if own == nil {
		return nil, nil, true
	}
	if path == "" {
		return own, nil, false
	}
	doc, err := waxlabel.ParseFile(ctx, path, waxlabel.WithUnmeasuredAudio())
	if err != nil {
		l.log.Warn("reading the front an approval replaces", "item", ref.PID, "err", err)
		return own, nil, false
	}
	for _, p := range doc.Pictures() {
		if len(p.Data) > 0 && art.Hash(p.Data) == own.SourceHash {
			return own, p.Data, true
		}
	}
	l.log.Info("the front an approval replaces is not in its file as stored", "item", ref.PID)
	return own, nil, false
}

// writeApprovalArt puts the planned covers in place. A cover the write misses
// leaves the item's snapshot doc as it was before.
func (l *Ingest) writeApprovalArt(ctx context.Context, writes []approvalCoverWrite, snap *reviewSnapshot) []decisionWarning {
	var warnings []decisionWarning
	for _, cw := range writes {
		pid := string(cw.it.PID)
		if err := l.putApprovalFront(ctx, cw.approvalWant, cw.front); err != nil {
			l.log.Warn("storing an approval's cover", "item", pid, "err", err)
			if cw.before != nil {
				snap.Covers[pid] = *cw.before
			} else {
				delete(snap.Covers, pid)
			}
			if cw.kept != "" {
				_ = os.Remove(cw.kept)
			}
			warnings = append(warnings, everyones(cw.name()+": the release's cover could not be stored"))
			continue
		}
		doc := snap.Covers[pid]
		doc.Applied, doc.Coming = doc.Coming, ""
		snap.Covers[pid] = doc
	}
	return warnings
}

// putApprovalFront puts a cover on a track in the catalog alone, its file
// owing it. It is locked: the reviewer chose it, and the lock keeps the catalog's
// enrichment pass off it and says that it is an approval's, whatever source it
// is from.
func (l *Ingest) putApprovalFront(ctx context.Context, w approvalWant, front *fetchedFront) error {
	opts := front.opts
	opts.Lock, opts.LockBy, opts.Force = model.LockOn, approvalHolder.holder(), w.Locked
	return l.lib.SetItemArt(ctx, w.it.PID, model.ArtRoleFront, front.raw, opts)
}

// keptCoverPath is where an approval keeps the front it replaced on pid.
func (l *Ingest) keptCoverPath(entryID string, pid model.PID) string {
	return filepath.Join(l.reviewCoverDir, entryID, string(pid))
}

// revertApprovalCovers puts back the fronts an approval replaced, each as it
// was, or removes the one it gave an item that had none. A front that
// changed since the approval, or that a person pinned, is left as it is. One that cannot be put back
// is said, the field revert standing already. It fails where the catalog
// cannot be read or written.
func (l *Ingest) revertApprovalCovers(ctx context.Context, entryID string, snap reviewSnapshot, pids []model.PID, said *undoWords) error {
	if len(snap.Covers) == 0 {
		return nil
	}
	writeBack := l.unitWritable(ctx, pids)
	for _, p := range slices.Sorted(maps.Keys(snap.Covers)) {
		pid, c := model.PID(p), snap.Covers[p]
		it, err := l.lib.Get(ctx, pid)
		if KindOf(classify(err)) == KindNotFound {
			continue
		}
		if err != nil {
			return classify(err)
		}
		name := filepath.Base(string(it.Path))
		own, err := l.Editor.frontSlot(ctx, model.EntityRef{Type: model.ArtTrack, PID: pid})
		if err != nil {
			return err
		}
		if lockedByPerson(own.Locked, own.LockSource) || !c.gave(own.SourceHash) {
			l.log.Info("reverting an approval's cover: the front changed since; left as it is", "item", pid)
			continue
		}
		// Set by hand since, on the album the approval left the song on, it is the
		// song's as well.
		if slices.ContainsFunc(snap.Stood, func(e reviewEntityDoc) bool { return e.Type == model.MergeAlbum && e.PID == string(it.AlbumPID) }) {
			cover, err := l.albumCoverByHand(ctx, it)
			if err != nil {
				return classify(err)
			}
			if cover != nil {
				err := l.giveAlbumCover(ctx, it, cover, writeBack)
				if wbe, ok := errors.AsType[*waxbin.WriteBackError](err); ok {
					said.add(l.coverWarnings(ctx, said.readers, name, wbe)...)
				} else if err != nil {
					return classify(err)
				}
				continue
			}
		}
		var data []byte
		opts := waxbin.ArtEditOptions{Lock: model.LockOff, Force: true, WriteBack: writeBack && len(it.Path) > 0}
		if c.Locked {
			opts.Lock, opts.LockBy = model.LockOn, c.LockedBy.holder()
		}
		if c.Had {
			if data, err = os.ReadFile(l.keptCoverPath(entryID, pid)); err != nil {
				l.log.Warn("reverting an approval's cover: the kept front is unreadable", "item", pid, "err", err)
				said.add(everyones(name + ": the cover it had before could not be read, so it keeps the release's"))
				continue
			}
			opts.Source, opts.Provider, opts.SourceURL, opts.Format = c.Source, c.Provider, c.SourceURL, c.Format
		}
		err = l.lib.SetItemArt(ctx, pid, model.ArtRoleFront, data, opts)
		var wbe *waxbin.WriteBackError
		switch {
		case err == nil:
		case errors.As(err, &wbe):
			said.add(l.coverWarnings(ctx, said.readers, name, wbe)...)
		case catalogRefuses(classify(err)):
			l.log.Warn("reverting an approval's cover", "item", pid, "err", err)
			said.add(l.errorWarning(said.readers, name+": the cover it had before was not put back: ", classify(err)))
			continue
		default:
			return classify(err)
		}
		if c.Had && c.Placeholder {
			l.remarkPlaceholder(ctx, pid)
		}
	}
	return nil
}

// albumCoverByHand is the cover a person set for a track's album, nil for none.
func (l *Ingest) albumCoverByHand(ctx context.Context, it *model.ItemView) (*fetchedFront, error) {
	if it.AlbumPID == "" {
		return nil, nil
	}
	album := model.EntityRef{Type: model.ArtAlbum, PID: it.AlbumPID}
	front, err := l.Editor.frontSlot(ctx, album)
	if err != nil || front.SourceHash == "" || front.Source != model.SourceUser {
		return nil, err
	}
	blob, err := l.lib.ResolveArt(ctx, album, model.ArtRoleFront, 0)
	if err != nil || blob.SourceHash != front.SourceHash {
		return nil, err
	}
	return &fetchedFront{raw: blob.Bytes, opts: waxbin.ArtEditOptions{Source: model.SourceUser, Format: blob.Format}}, nil
}

// giveAlbumCover gives a track the cover a person set for its album in place of
// the one an approval put on it, in its file too.
func (l *Ingest) giveAlbumCover(ctx context.Context, it *model.ItemView, cover *fetchedFront, writeBack bool) error {
	opts := cover.opts
	opts.Lock, opts.Force, opts.WriteBack = model.LockOff, true, writeBack && len(it.Path) > 0
	return l.lib.SetItemArt(ctx, it.PID, model.ArtRoleFront, cover.raw, opts)
}

// coverWarnings names to each of readers the files of an item that did not
// take its cover.
func (l *Ingest) coverWarnings(ctx context.Context, readers decisionReaders, name string, wbe *waxbin.WriteBackError) []decisionWarning {
	var out []decisionWarning
	for _, f := range wbe.Failures {
		out = append(out, readers.word(func(reader *UserCtx) string {
			if !l.mayReadFailure(ctx, reader, f) {
				return ""
			}
			return name + ": cover not written: " + l.failureWordsTo(reader, f.Reason)
		}))
	}
	return out
}

// revertEntity puts back the fields an approval wrote of an album, group or
// artist no other items have joined since, each where it is still as the
// approval left it (an artist other tracks credit keeps its id, which
// nothing unattended would give it again). With the release id goes what
// MusicBrainz gave by it since, as an album's fill does. It fails where the
// catalog cannot be read or written.
func (l *Ingest) revertEntity(ctx context.Context, entryID string, snap reviewSnapshot, e reviewEntityDoc, pids []model.PID, said *undoWords) error {
	pid := model.PID(e.PID)
	facts, err := l.entityFacts(ctx, e.Type, pid)
	if KindOf(err) == KindNotFound {
		l.log.Info("reverting an approved release: it is gone", "entity", e.Type, "pid", e.PID)
		return nil
	}
	if err != nil {
		return err
	}
	left, kept := snap.stood(e.Type, pid, pids)
	back := map[string]entityFact{}
	stands := func(field string) bool {
		if kept {
			return left.Fields[field].kept(facts[field])
		}
		return e.Fields[field].stands(facts[field])
	}
	id, wrote := e.Fields["mbid"]
	goes := wrote && facts["mbid"].Value != "" && id.Value != facts["mbid"].Value && stands("mbid")
	given := func(field string) bool { return goes && facts[field].Value != "" && facts[field].approvals() }
	for field, f := range facts {
		// Without word of how the approval left the album, a value on one
		// that had a release before can be that one's.
		if _, wrote := e.Fields[field]; wrote || !given(field) || stands(field) || !kept && id.Value != "" {
			continue
		}
		was := left.Fields[field]
		if !kept && field == "type" {
			was.Value = defaultGroupType
		}
		if was.before() != f {
			back[field] = was.before()
		}
	}
	for field, doc := range e.Fields {
		if !stands(field) && !given(field) {
			l.log.Info("reverting an approved release: a field changed since; left as it is", "entity", e.Type, "pid", e.PID, "field", field)
			continue
		}
		back[field] = doc.before()
	}
	if len(back) == 0 {
		return nil
	}
	others, err := l.entityHoldsOthers(ctx, e.Type, pid, pids)
	if err != nil {
		return classify(err)
	}
	if !others && e.Type != model.MergeArtist {
		// One whose other songs are deleted is theirs, once these came off.
		on, err := l.membersOf(ctx, e.Type, pid)
		if err != nil {
			return classify(err)
		}
		others = !slices.ContainsFunc(on, hasCopy)
		if began := slices.ContainsFunc(snap.Left, func(d reviewEntityDoc) bool { return d.Type == e.Type && d.PID == e.PID }); !others && snap.Join != "" && !began {
			// They only joined it, and come off below. One in the trash is still its own.
			if others, err = l.othersOn(ctx, e.Type, pid, pids); err != nil {
				return err
			}
		}
	}
	if guess := back["mbid"]; e.Type == model.MergeArtist && guess.found() {
		return l.guessAgain(ctx, entryID, pid, pids, facts["mbid"], guess, others, l.unitWritable(ctx, pids), said)
	}
	if others {
		l.log.Info("reverting an approved release: other items share it; left as it is", "entity", e.Type, "pid", e.PID)
		return nil
	}
	return l.putBack(ctx, e.Type, pid, back, l.unitWritable(ctx, pids), said)
}

// guessAgain gives an artist the id the nightly pass had found back, in the place of
// given, an approval's: also one others credit, whom the approval took for somebody
// else, unless another approval that stands says the same, or another song's own file,
// which says more than a name. It is the catalog's alone, as it was, and the files of
// pids, which the approval may have written, lose given, but where that would take it
// out of another song's file.
func (l *Ingest) guessAgain(ctx context.Context, entryID string, pid model.PID, pids []model.PID, given, guess entityFact, others, writeBack bool, said *undoWords) error {
	listed, err := l.fileLists(ctx, pids, given.Value)
	if err != nil {
		return err
	}
	same := strings.EqualFold(given.Value, guess.Value)
	if others {
		records := &approvalRecords{l: l, entryID: entryID}
		if stands := records.saying(ctx, pid, given.Value); records.err != nil || stands {
			return records.err
		}
		if listed || !same {
			named, err := l.namedElsewhere(ctx, pid, given, pids)
			if err != nil || named && !same {
				return err
			}
			listed = listed && !named
		}
	}
	if listed {
		off := factEdit{map[string]string{"mbid": ""}, entityEditAs(model.SourceTag, "", false, writeBack)}
		if err := l.makeBackEdits(ctx, model.MergeArtist, pid, []factEdit{off}, said); err != nil {
			return err
		}
		if err := l.stopHere("guess"); err != nil {
			return err
		}
	}
	return l.makeBackEdits(ctx, model.MergeArtist, pid, factEdits(map[string]entityFact{"mbid": guess}, false), said)
}

// namedElsewhere reports whether the file of a song besides items names an artist's id,
// given, as the artist holds it.
func (l *Ingest) namedElsewhere(ctx context.Context, artist model.PID, given entityFact, items []model.PID) (bool, error) {
	if given.Value == "" {
		return false, nil
	}
	// The edit of the id as it stands changes nothing, and answers every item that
	// credits the artist or whose file names the id.
	e := factEdits(map[string]entityFact{"mbid": given}, false)[0]
	rep, err := l.lib.EditEntity(ctx, model.MergeArtist, artist, e.fields, e.opts)
	if err != nil {
		return false, classify(err)
	}
	return l.fileLists(ctx, slices.DeleteFunc(rep.CreditedPIDs, func(item model.PID) bool { return slices.Contains(items, item) }), given.Value)
}

// fileLists reports whether a file of any of items lists an artist's id, by its tags.
// An item that is gone has no file: songs made one audiobook leave one item.
func (l *Ingest) fileLists(ctx context.Context, items []model.PID, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	for _, item := range items {
		files, err := l.lib.ItemFiles(ctx, item)
		if err = classify(err); KindOf(err) == KindNotFound {
			continue
		} else if err != nil {
			return false, err
		}
		for _, f := range files {
			doc, err := waxlabel.ParseFile(ctx, string(f.Path), waxlabel.WithUnmeasuredAudio())
			if ctx.Err() != nil {
				return false, classify(ctx.Err())
			}
			if err != nil {
				l.log.Info("reading whom a file names", "item", item, "err", err)
				continue
			}
			artists, _ := doc.Get(tag.MBArtistID)
			albumArtists, _ := doc.Get(tag.MBAlbumArtistID)
			if slices.ContainsFunc(slices.Concat(artists, albumArtists), func(v string) bool {
				return strings.Contains(strings.ToLower(v), strings.ToLower(id))
			}) {
				return true, nil
			}
		}
	}
	return false, nil
}

// remarkPlaceholder marks a restored front a placeholder again: the track's
// own, where what the track shows can be its album's or a sibling's.
func (l *Ingest) remarkPlaceholder(ctx context.Context, pid model.PID) {
	own, err := l.Editor.frontSlot(ctx, model.EntityRef{Type: model.ArtTrack, PID: pid})
	if err == nil {
		_, err = l.lib.SetArtPlaceholder(ctx, own.SourceHash, true)
	}
	if err != nil {
		l.log.Warn("marking a reverted approval's thumbnail a placeholder", "item", pid, "err", err)
	}
}

// dropUnrecordedCovers removes the fronts an attempt kept for covers it
// could not record on its entry, and so will not write.
func (l *Ingest) dropUnrecordedCovers(writes []approvalCoverWrite) {
	for _, cw := range writes {
		if cw.kept != "" {
			_ = os.Remove(cw.kept)
		}
	}
}

// dropKeptCovers removes the fronts an entry's approval kept.
func (l *Ingest) dropKeptCovers(entryID string) {
	if l.reviewCoverDir == "" || entryID == "" {
		return
	}
	if err := os.RemoveAll(filepath.Join(l.reviewCoverDir, entryID)); err != nil {
		l.log.Warn("dropping an entry's kept covers", "entry", entryID, "err", err)
	}
}

// dropKeptCover removes the front an entry's approval kept for one item,
// which its revert no longer reaches. A front it never kept is no loss.
func (l *Ingest) dropKeptCover(entryID string, pid model.PID) {
	if l.reviewCoverDir == "" || entryID == "" {
		return
	}
	if err := os.Remove(l.keptCoverPath(entryID, pid)); err != nil && !errors.Is(err, os.ErrNotExist) {
		l.log.Warn("dropping an entry's kept cover", "entry", entryID, "item", pid, "err", err)
	}
}

// sweepReviewCovers removes the kept fronts of entries no revert can
// reach any more: taken back, decided otherwise, or gone (a restored
// database holds other entries than the folder). A pending entry keeps
// what an apply that failed part way kept, for its retry's revert.
func (l *Ingest) sweepReviewCovers(ctx context.Context) {
	if l.reviewCoverDir == "" {
		return
	}
	dirs, err := os.ReadDir(l.reviewCoverDir)
	if err != nil {
		return
	}
	for _, d := range dirs {
		e, err := l.db.ReviewEntryByID(ctx, d.Name())
		switch {
		case err == nil && (e.Status == reviewApplied || e.Status == reviewAutoApplied || e.Status == reviewPending && e.Snapshot != ""):
			continue
		case err != nil && !errors.Is(err, wdb.ErrNotFound):
			continue
		}
		l.dropKeptCovers(d.Name())
	}
}
