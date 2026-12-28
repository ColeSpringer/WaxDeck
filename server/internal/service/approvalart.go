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
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/art"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/meta"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"
	waxlabel "github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

// ReleaseCovers fetches the Cover Art Archive's front covers for an
// approved release: the release's own, and its release group's. Each
// answers the bytes and their media type; the URL methods name the
// address each fetches from, which the cover is attributed to.
type ReleaseCovers interface {
	FrontCover(ctx context.Context, releaseMBID string) ([]byte, string, error)
	GroupFrontCover(ctx context.Context, releaseGroupMBID string) ([]byte, string, error)
	FrontCoverURL(releaseMBID string) string
	GroupFrontCoverURL(releaseGroupMBID string) string
}

// reviewCoverDirName is the data dir folder an approval keeps the
// fronts it replaced in, one folder per entry.
const reviewCoverDirName = "review-covers"

// The cover fetches one decision may wait on, and those one bulk
// decision shares across its entries.
const (
	decideCoverBudget = 5 * time.Second
	bulkCoverBudget   = 10 * time.Second
)

// reviewCoverDoc is the front an approval replaced on one item, its
// bytes kept under reviewCoverDir. Had is false for an item with no
// front of its own, which a revert leaves with none. Locked and Approval
// say the slot was locked and the front an earlier approval's, and
// Placeholder that it was a download's stand-in, a mark a catalog repair
// drops once nothing maps the picture. Applied is the hash of the cover
// the approval set: a revert leaves a front that changed since alone.
type reviewCoverDoc struct {
	Had         bool                   `json:"had,omitempty"`
	Format      string                 `json:"format,omitempty"`
	Source      model.ProvenanceSource `json:"source,omitempty"`
	Provider    string                 `json:"provider,omitempty"`
	SourceURL   string                 `json:"sourceUrl,omitempty"`
	Locked      bool                   `json:"locked,omitempty"`
	Approval    bool                   `json:"approval,omitempty"`
	Placeholder bool                   `json:"placeholder,omitempty"`
	Applied     string                 `json:"applied"`
}

// reviewEntityDoc is the fields of an album, release group or artist an
// approval wrote, each as it was. Items is, for one it renamed its tracks
// off (reviewSnapshot.Left) and one it left them on (reviewSnapshot.Stood),
// those of them that were on it.
type reviewEntityDoc struct {
	Type   model.MergeEntity        `json:"type"`
	PID    string                   `json:"pid"`
	Items  []string                 `json:"items,omitempty"`
	Fields map[string]reviewFactDoc `json:"fields"`
}

// reviewFactDoc is one field of an entity before an approval wrote it,
// attributed as it was. Applied is what the approval gave it, "" for a
// clear: a revert leaves a value that changed since alone. Joined marks one
// it wrote nothing over, as an earlier approval had given it already to the
// album its tracks joined: Value is then what the tracks' own files say.
// Handed is, while the approval is under way, what it first puts back there
// (planHandBack), which a stop can leave standing. InFile is, of an album
// the approval renamed its tracks off, what their files said in place of an
// earlier approval's Value, which only the album's first tracks were given.
type reviewFactDoc struct {
	Value    string                 `json:"value,omitempty"`
	Source   model.ProvenanceSource `json:"source,omitempty"`
	Provider string                 `json:"provider,omitempty"`
	Locked   bool                   `json:"locked,omitempty"`
	Applied  string                 `json:"applied,omitempty"`
	Joined   bool                   `json:"joined,omitempty"`
	Handed   *string                `json:"handed,omitempty"`
	InFile   *string                `json:"inFile,omitempty"`
}

// before is the field as it was.
func (d reviewFactDoc) before() entityFact {
	return entityFact{Value: d.Value, Source: cmp.Or(d.Source, model.SourceTag), Provider: d.Provider, Locked: d.Locked}
}

// factDocOf keeps a fact as it stands.
func factDocOf(f entityFact) reviewFactDoc {
	return reviewFactDoc{Value: f.Value, Source: f.Source, Provider: f.Provider, Locked: f.Locked}
}

// same reports whether the entity holds the field as kept.
func (d reviewFactDoc) same(now entityFact) bool {
	return now.stillAs(d.before(), false)
}

// stillAs reports whether a field is as a decision left it: the same value of
// the same source, with no lock a person put on it since (held, for a lock
// the source does not tell of). One taken off what an approval wrote only
// says that it may be replaced.
func (f entityFact) stillAs(left entityFact, held bool) bool {
	f.unset, left.unset = false, false
	if f.approvals() {
		f.Locked = left.Locked
	}
	return !held && f == left
}

// stands reports whether the entity still holds what the approval gave it,
// of an attempt that stopped before it could keep how it left the entity.
func (d reviewFactDoc) stands(now entityFact) bool {
	return (now.Value == d.Applied || d.Handed != nil && now.Value == *d.Handed) && now.Source != model.SourceUser
}

// coverBudget is the fetching time a decision's covers have left. A bulk
// call shares one across its decisions, which run one after another;
// only the fetches spend it.
type coverBudget struct{ left time.Duration }

type coverBudgetKey struct{}

// withCoverBudget gives every decision made under ctx one shared budget
// for its cover fetches, unless an outer call already set one.
func withCoverBudget(ctx context.Context, d time.Duration) context.Context {
	if _, ok := ctx.Value(coverBudgetKey{}).(*coverBudget); ok {
		return ctx
	}
	return context.WithValue(ctx, coverBudgetKey{}, &coverBudget{left: d})
}

// coverBudgetFor is the budget ctx shares, else one decision's own.
func coverBudgetFor(ctx context.Context) *coverBudget {
	if b, ok := ctx.Value(coverBudgetKey{}).(*coverBudget); ok {
		return b
	}
	return &coverBudget{left: decideCoverBudget}
}

// entityWrite is what an approval records on an album, group or artist.
// name is what the warnings call it, the album's title or the artist's
// name. back is the fields put back as they were before an earlier approval.
// earlier is, per field an earlier attempt's snapshot doc names, what that
// attempt gave it.
type entityWrite struct {
	et              model.MergeEntity
	pid             model.PID
	name            string
	fields, earlier map[string]string
	back            map[string]entityFact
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

// approvalReach is how much of an album or group holding the id has an
// approval over pids of the release or group want writes: all of one they
// hold alone, and of one other tracks share, whose id it leaves, only what
// that lacks, and only where it is recorded as this release already. writes
// is false where it writes nothing.
func (l *Ingest) approvalReach(ctx context.Context, et model.MergeEntity, pid model.PID, pids []model.PID, has, want string) (reach factReach, writes bool) {
	others, err := l.entityHoldsOthers(ctx, et, pid, pids)
	if err != nil {
		l.log.Warn("reading an approved release's members", "entity", et, "pid", pid, "err", err)
	} else if !others {
		return reachWhole, true
	}
	return reachEmpty, want != "" && has == want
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
// and a lock onto the album that stands.
func (h handBack) facts() map[string]entityFact {
	out := make(map[string]entityFact, len(h.before))
	for field, f := range h.before {
		out[field] = entityFact{Value: f.Value, Source: model.SourceTag}
	}
	return out
}

// planHandBack keeps in the snapshot the albums and groups this approval
// renames items off (leave), and picks what earlier approvals wrote on those
// the items hold alone: the new name can be another album's, and the merge
// into it would give that album the earlier release's id, locks and type.
func (l *Ingest) planHandBack(ctx context.Context, cand *reviewCandidateDoc, edits approvalEdits, records *approvalRecords, snap *reviewSnapshot) ([]handBack, error) {
	var out []handBack
	seen := map[model.PID]bool{}
	for _, item := range edits.order {
		it := edits.before[item]
		if identity.MatchKey(cand.Title) == identity.MatchKey(it.Album) &&
			identity.MatchKey(cand.Artist) == identity.MatchKey(cmp.Or(it.AlbumArtist, it.Artist)) {
			continue
		}
		for _, et := range []model.MergeEntity{model.MergeAlbum, model.MergeReleaseGroup} {
			pid := entityOf(it, et)
			if pid == "" || seen[pid] {
				continue
			}
			seen[pid] = true
			was, err := l.entityFacts(ctx, et, pid)
			if err != nil {
				return nil, err
			}
			l.leave(ctx, snap, et, pid, was, edits)
			before := map[string]entityFact{}
			for field, f := range was {
				if f.Value == "" || !f.Locked || !f.approvals() {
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
			others, err := l.entityHoldsOthers(ctx, et, pid, edits.order)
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

// leave keeps an album or group the approval renames items off whole, for
// those of them an earlier attempt did not keep it for already.
func (l *Ingest) leave(ctx context.Context, s *reviewSnapshot, et model.MergeEntity, pid model.PID, facts map[string]entityFact, edits approvalEdits) {
	e := reviewEntityDoc{Type: et, PID: string(pid), Fields: map[string]reviewFactDoc{}}
	var items []*model.ItemView
	for _, item := range edits.order {
		if entityOf(edits.before[item], et) == pid && !slices.ContainsFunc(s.Left, func(d reviewEntityDoc) bool {
			return d.Type == et && slices.Contains(d.Items, string(item))
		}) {
			e.Items = append(e.Items, string(item))
			items = append(items, edits.before[item])
		}
	}
	if len(e.Items) == 0 {
		return
	}
	files := sync.OnceValue(func() map[string]fileFact { return l.fileFacts(ctx, et, pid, items, edits) })
	for field, f := range facts {
		d := factDocOf(f)
		// The catalog knows nothing of the release of a track an edit took to an
		// album of its own, whatever its file says.
		others := f.Value != "" && f.Locked && f.approvals() || f.Source == model.SourceTag && !f.Locked && field != "mbid"
		if _, ok := meta.EntityFieldTagKey(et, field); ok && others {
			if own := files()[field].Value; own != f.Value {
				d.InFile = &own
			}
		}
		e.Fields[field] = d
	}
	s.Left = append(s.Left, e)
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
// value, which no scan makes of one, and one from the files of an album the
// decision never left the items on; so does what an undo that stopped had put
// back. A decision that stopped kept no word of how it left the album, so
// there all but a person's does.
func (s reviewSnapshot) untouched(et model.MergeEntity, pid model.PID, items []model.PID, field string, now entityFact) bool {
	d, kept := s.stood(et, pid, items)
	if now.Source == model.SourceTag && !now.Locked && (now.empty() || d.PID != string(pid)) {
		return true
	}
	if s.gaveBack(et, field, now) {
		return true
	}
	if kept {
		doc, wrote := s.factDoc(et, pid, field)
		return d.Fields[field].same(now) || wrote && doc.same(now)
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
	// stopped, their files hold still what it first gave them all.
	joins, parted bool
}

// planLeft reads, ahead of an undo's writes, what the albums and groups its
// items were renamed off held. A field changed since on the one they are on
// is left out, as their files bring it along: what a person made of it goes
// with them as theirs, but for an id, which is one album's alone. changed says
// there were such fields, which the snapshot then holds as they are now: once
// the tracks have parted, nothing else would tell. joining is the items that go
// back to an album others are on.
func (l *Ingest) planLeft(ctx context.Context, snap reviewSnapshot, joining map[model.PID]bool) (out []leftEntity, changed bool, err error) {
	// Kept at the end: each album's are told by what all of them held.
	since := make([]map[string]reviewFactDoc, len(snap.Left))
	for i, d := range snap.Left {
		since[i] = map[string]reviewFactDoc{}
		for on, items := range l.entitiesOf(ctx, d.Type, itemPIDs(d.Items)) {
			e := leftEntity{et: d.Type, items: items, facts: map[string]entityFact{}, own: map[string]entityFact{}, unwritten: map[string]bool{}, was: on}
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
			for field, f := range now {
				if snap.untouched(d.Type, on, items, field, f) {
					continue
				}
				if field != "mbid" && f.Value != "" && f.approvals() && snap.gave(d.Type, now["mbid"].Value) {
					// Filled in since from the release that goes, in the files too.
					e.unwritten[field] = false
					continue
				}
				since[i][field] = reviewFactDoc{}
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
			if stood, ok := snap.stood(d.Type, on, items); ok {
				e.parted = len(l.entitiesOf(ctx, d.Type, itemPIDs(stood.Items))) > 1
			}
			out = append(out, e)
		}
	}
	for i, fields := range since {
		for field, kept := range fields {
			if snap.Left[i].Fields[field] = kept; kept == (reviewFactDoc{}) {
				delete(snap.Left[i].Fields, field)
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
		back := func(field, now string) string {
			if was, ok := snap.Items[string(pid)][field]; ok {
				return was
			}
			return now
		}
		album, artist := back("album", it.Album), back("artist", it.Artist)
		if doc, ok := snap.Artists[string(pid)]; ok {
			artist = doc.Display
		}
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
		out[pid] = albums[album][identity.MatchKey(cmp.Or(back("album_artist", it.AlbumArtist), artist))]
	}
	return out, nil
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

// part readies the album or group e for tracks that go back to more than one.
// The id is put back once each is on its own again: a file that leaves the one
// holding it keeps it. All else is put back then too, but not on one others are
// on, so ahead of that every file takes what was in theirs. It answers those
// the tracks go back to where others are, the first of which e is ready for.
func (e reviewEntityDoc) part(left []leftEntity) []*leftEntity {
	var joins []*leftEntity
	n := 0
	for i, l := range left {
		if l.et == e.Type && l.was == model.PID(e.PID) {
			n++
			if l.joins {
				joins = append(joins, &left[i])
			}
		}
	}
	if n < 2 {
		return joins
	}
	for field, d := range e.Fields {
		if field != "mbid" && len(joins) == 0 {
			continue
		}
		said := reviewFactDoc{Applied: d.Applied, Handed: d.Handed}
		if field != "mbid" {
			said.Value = joins[0].said(field)
		}
		e.Fields[field] = said
	}
	return joins
}

// said is what the files of the items said of a field, by the album's word
// where they said nothing else.
func (e leftEntity) said(field string) string {
	if own, ok := e.own[field]; ok {
		return own.Value
	}
	return e.facts[field].Value
}

// leaveInTurn makes the edits of batch that take tracks back to albums others
// are on, one album's at a time, each with what its own album's files said in
// theirs. It answers the edits left to make, the last such album's among them,
// which its files are ready for. joins is what part answered of each entity.
func (l *Ingest) leaveInTurn(ctx context.Context, snap reviewSnapshot, joins [][]*leftEntity, joining map[model.PID]bool, batch []model.ItemFieldEdit, pids []model.PID, edit func([]model.ItemFieldEdit) error) ([]model.ItemFieldEdit, error) {
	var turns [][]model.PID
	for i, e := range snap.Entities {
		for _, j := range joins[i] {
			if e.Type == model.MergeAlbum {
				turns = append(turns, slices.DeleteFunc(slices.Clone(j.items), func(pid model.PID) bool { return !joining[pid] }))
			}
		}
	}
	// to is where items go of the i-th entity.
	to := func(i int, items []model.PID) *leftEntity {
		k := slices.IndexFunc(joins[i], func(j *leftEntity) bool {
			return slices.ContainsFunc(items, func(pid model.PID) bool { return slices.Contains(j.items, pid) })
		})
		if k < 0 {
			return nil
		}
		return joins[i][k]
	}
	same := func(a, b []model.PID) bool {
		for i, e := range snap.Entities {
			x, y := to(i, a), to(i, b)
			for field := range e.Fields {
				if field != "mbid" && x != nil && y != nil && x.said(field) != y.said(field) {
					return false
				}
			}
		}
		return true
	}
	for n, items := range turns {
		last := n == len(turns)-1
		if !last && same(items, turns[len(turns)-1]) {
			continue
		}
		for i, e := range snap.Entities {
			if j := to(i, items); j != nil {
				if err := l.say(ctx, snap, e, *j, pids); err != nil {
					return nil, err
				}
			}
		}
		if last {
			break
		}
		var leave, rest []model.ItemFieldEdit
		for _, b := range batch {
			if slices.Contains(items, b.ItemPID) {
				leave = append(leave, b)
			} else {
				rest = append(rest, b)
			}
		}
		if err := edit(leave); err != nil {
			return nil, err
		}
		batch = rest
	}
	return batch, nil
}

// say has the album or group e, and the files still on it, say what those of the
// ones about to leave for to did, where the undo itself put there what they say
// now.
func (l *Ingest) say(ctx context.Context, snap reviewSnapshot, e reviewEntityDoc, to leftEntity, pids []model.PID) error {
	pid := model.PID(e.PID)
	others, err := l.entityHoldsOthers(ctx, e.Type, pid, pids)
	if err != nil || others {
		return classify(err)
	}
	now, err := l.entityFacts(ctx, e.Type, pid)
	if err != nil {
		if KindOf(err) == KindNotFound {
			return nil
		}
		return err
	}
	back := map[string]entityFact{}
	for field := range e.Fields {
		f, v := now[field], to.said(field)
		if field != "mbid" && f.Value != v && f.Source == model.SourceTag && !f.Locked && (f.Value == "" || snap.gaveBack(e.Type, field, f)) {
			back[field] = entityFact{Value: v, Source: model.SourceTag}
		}
	}
	return l.putBack(ctx, e.Type, pid, back, l.unitWritable(ctx, pids))
}

// putBackLeft gives the album or group each of the undone items is on now
// what the one it was renamed off held, where no other items are on it: the
// undo of tracks of several albums, or of an album other tracks have joined,
// takes them to a new one, and their files held one release's values alike.
// The album they were all on goes first, as it can hold an id that belongs
// on a new one.
func (l *Ingest) putBackLeft(ctx context.Context, left []leftEntity, undone []model.PID) error {
	done := map[model.PID]bool{}
	for _, stayed := range []bool{true, false} {
		for _, e := range left {
			for pid, items := range l.entitiesOf(ctx, e.et, e.items) {
				// Somebody can have made one album of several since: it has
				// what the first of them held.
				if (pid == e.was) != stayed || done[pid] {
					continue
				}
				done[pid] = true
				if err := l.putBackOn(ctx, e, pid, items, undone); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// putBackOn is putBackLeft for one album or group and those of the items on
// it.
func (l *Ingest) putBackOn(ctx context.Context, e leftEntity, pid model.PID, items, undone []model.PID) error {
	others, err := l.entityHoldsOthers(ctx, e.et, pid, undone)
	if err != nil {
		return classify(err)
	}
	now, err := l.entityFacts(ctx, e.et, pid)
	if err != nil {
		return err
	}
	if others {
		return l.putIDBack(ctx, e, pid, items, now["mbid"])
	}
	// Into the files what they said, then into the catalog alone what the
	// album held over it, which they owed as little as before.
	writeBack := l.unitWritable(ctx, items)
	said, over := map[string]entityFact{}, map[string]entityFact{}
	for field, f := range e.facts {
		f.unset = now[field].unset
		_, own := e.own[field]
		switch {
		case e.unwritten[field]:
			if f != now[field] {
				over[field] = f
			}
		case own && writeBack:
			over[field] = f
		// One the undo left on its album has it in the files already.
		case pid != e.was || f != now[field] || e.parted:
			said[field] = f
		}
	}
	for field, own := range e.own {
		if _, ok := model.NormalizeIdentifierField(field, own.Value); ok && writeBack && !e.unwritten[field] {
			said[field] = own
		}
	}
	if err := l.putBack(ctx, e.et, pid, said, writeBack); err != nil {
		return err
	}
	return l.makeBackEdits(ctx, e.et, pid, unowedEdits(over))
}

// putIDBack writes an approved id into the files of items back on the album or
// group others kept it on, which had it before the undone approval took them
// off. An id goes into every file or none, so one another file lacks stays out.
func (l *Ingest) putIDBack(ctx context.Context, e leftEntity, pid model.PID, items []model.PID, now entityFact) error {
	_, lacked := e.own["mbid"]
	if was := e.facts["mbid"]; lacked || was.Value == "" || was.Value != now.Value || !was.approvals() || !l.unitWritable(ctx, items) {
		return nil
	}
	members, err := l.membersOf(ctx, e.et, pid)
	if err != nil {
		return classify(err)
	}
	for _, it := range members {
		if !slices.Contains(items, it.PID) && l.fileFacts(ctx, e.et, pid, []*model.ItemView{it}, approvalEdits{before: map[model.PID]*model.ItemView{it.PID: it}})["mbid"].Value != now.Value {
			return nil
		}
	}
	return l.makeBackEdits(ctx, e.et, pid, factEdits(map[string]entityFact{"mbid": now}, true))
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
// The warnings name a value MusicBrainz has that the catalog takes for none.
func (l *Ingest) planReleaseIdentity(ctx context.Context, cand *reviewCandidateDoc, edits approvalEdits, handed []handBack, records *approvalRecords, snap *reviewSnapshot, readers decisionReaders) ([]entityWrite, []decisionWarning) {
	var writes []entityWrite
	var warnings []decisionWarning
	var items []*model.ItemView
	for _, pid := range edits.order {
		if it, err := l.lib.Get(ctx, pid); err == nil {
			items = append(items, it)
		}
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
		has := facts["mbid"]
		reach, ok := l.approvalReach(ctx, et, pid, edits.order, has.Value, want["mbid"])
		if !ok {
			l.log.Info("an approved release is not recorded: other items share it", "entity", et, "pid", pid)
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
		// The release whose approval wrote what is replaced here.
		release := edits.before[on[0].PID].AlbumMBID
		before := maps.Clone(facts)
		fields, back := map[string]string{}, map[string]entityFact{}
		for field, v := range want {
			f, holder := facts[field], pid
			if field != "mbid" && et == model.MergeAlbum && f.Value == "" && f.Source == model.SourceTag {
				if b, ok := files()[field]; ok {
					if v != "" && !b.valid {
						// No revert could put the file's own back.
						continue
					}
					own := b.Value
					if b.several && releaseLists(v, own) {
						// Joined they are all kept, the first alone would not be.
						own = v
					}
					before[field] = entityFact{Value: own, Source: model.SourceTag}
					if v == "" {
						f, holder = b.entityFact, b.left
					}
				}
			}
			if v != "" && f.Value == v && f.persons() {
				edits.agreedFacts[pid] = append(edits.agreedFacts[pid], string(et)+"."+field)
			}
			if !f.takes(field, v, reach) {
				// Handed back, a value the two releases share.
				if now[field] != facts[field] {
					fields[field] = v
				}
				continue
			}
			if v == "" {
				was, ok := h.before[field]
				if !ok {
					was, _ = records.fact(ctx, edits, release, et, holder, field, f)
				}
				if !was.empty() {
					if now[field] != was {
						back[field] = was
					}
					continue
				}
			}
			fields[field] = v
		}
		if len(fields)+len(back) > 0 {
			writes = append(writes, snap.planEntity(et, pid, album, before, fields, back))
		}
		if reach == reachEmpty && has.Locked && has.approvals() {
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
// it takes no such value from an edit, as a country of "US & Europe".
// several says a file has more values than this first one. left is the album
// or group the tracks came from: where another than they are on holds the same
// value from an earlier approval, the value is attributed so.
type fileFact struct {
	entityFact
	valid, several bool
	left           model.PID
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
		for _, field := range []string{"mbid", "barcode", "label", "catalog_number", "media", "country"} {
			key, ok := meta.EntityFieldTagKey(et, field)
			if field == "media" && et == model.MergeAlbum {
				// Read into the album, and never written from it.
				key, ok = string(tag.Media), true
			}
			vals, has := doc.Get(tag.Key(key))
			if _, found := out[field]; found || !ok || !has || len(vals) == 0 || strings.TrimSpace(vals[0]) == "" ||
				field == "mbid" && idOf(strings.TrimSpace(vals[0])) == "" {
				continue
			}
			f := fileFact{several: len(vals) > 1, left: left}
			f.Source = model.SourceTag
			if f.Value, f.valid = model.NormalizeIdentifierField(field, strings.TrimSpace(vals[0])); !f.valid {
				f.Value = strings.TrimSpace(vals[0])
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
// always the release's). Only an artist with no id of its own takes one,
// so nothing is relabelled, and a person's lock on its empty id stands.
// One an earlier attempt gave an id takes this one's. An artist named
// for a joint credit (an album artist "A & B") matches no single credit,
// and an artist whose name two credits share with two ids takes neither.
func (l *Ingest) planArtistIdentity(ctx context.Context, cand *reviewCandidateDoc, trackCredits map[model.PID][]reviewCreditDoc, order []model.PID, snap *reviewSnapshot) []entityWrite {
	// A candidate identified before releases carried their credits.
	if len(cand.Credits) == 0 && !slices.ContainsFunc(order, func(pid model.PID) bool { return len(trackCredits[pid]) > 0 }) {
		return nil
	}
	type credited struct{ name, id string }
	found := map[model.PID]*credited{}
	var artists []model.PID
	note := func(pid model.PID, name string, credits []reviewCreditDoc) {
		key := identity.MatchKey(name)
		if pid == "" || key == "" {
			return
		}
		i := slices.IndexFunc(credits, func(c reviewCreditDoc) bool { return identity.MatchKey(c.Name) == key })
		if i < 0 || !isUUID(credits[i].MBID) {
			return
		}
		switch c := found[pid]; {
		case c == nil:
			found[pid] = &credited{name: name, id: credits[i].MBID}
			artists = append(artists, pid)
		case c.id != credits[i].MBID:
			c.id = ""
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
		if c.id == "" {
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
		if have.Value == c.id || !earlier && (have.Value != "" || have.Locked) {
			continue
		}
		writes = append(writes, snap.planEntity(model.MergeArtist, pid, c.name, facts, map[string]string{"mbid": c.id}, nil))
	}
	return writes
}

// writeReleaseIdentity records what is planned of the release and the
// artist ids, locked, and writes what a file carries into the unit's files
// (an artist's id is the catalog's alone). A field the write misses keeps
// the snapshot doc it had before. An id another entity already holds costs
// that id alone. That, a file the write missed, and an entity that took
// nothing are named in the warnings.
func (l *Ingest) writeReleaseIdentity(ctx context.Context, writes []entityWrite, order []model.PID, snap *reviewSnapshot, readers decisionReaders) []decisionWarning {
	var warnings []decisionWarning
	said := map[decisionWarning]bool{}
	warn := func(w decisionWarning) {
		if !said[w] {
			said[w] = true
			warnings = append(warnings, w)
		}
	}
	writeBack := len(writes) > 0 && l.unitWritable(ctx, order)
	write := func(w entityWrite, e factEdit) {
		idHeld, err := l.editFacts(ctx, w.et, w.pid, e.fields, e.opts)
		if idHeld {
			snap.unplanEntity(w, "mbid")
			switch w.et {
			case model.MergeAlbum:
				warn(everyones(w.name + ": another album in the library already holds this release, so it is not recorded on this one"))
			case model.MergeArtist:
				warn(everyones(w.name + ": another artist in the library already holds this artist's MusicBrainz id, so it is not recorded on this one"))
			default:
				warn(everyones(w.name + ": another release group in the library already holds this release's group, so it is not recorded on this album's"))
			}
		}
		if err == nil {
			return
		}
		if wbe, ok := errors.AsType[*waxbin.WriteBackError](err); ok {
			for _, f := range wbe.Failures {
				warn(readers.word(func(reader *UserCtx) string {
					if !l.mayReadFailure(ctx, reader, f) {
						return ""
					}
					return l.writeBackWarning(reader, f)
				}))
			}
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
		if len(w.fields) > 0 {
			write(w, factEdit{w.fields, entityEditAs(model.SourceEnrichment, reviewMatchProvider, true, writeBack)})
		}
		for _, e := range l.backEdits(ctx, w.et, w.pid, w.back, writeBack) {
			write(w, e)
		}
	}
	return warnings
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

// artistIDAttrs is the attribution of each id the artists hold, keyed as
// artists is, for those holding one: a scan's where no row records it.
func (l *Ingest) artistIDAttrs(ctx context.Context, artists map[string]string) map[string]artistIDAttr {
	out := map[string]artistIDAttr{}
	for a, id := range artists {
		if id == "" {
			continue
		}
		attr := artistIDAttr{Source: string(model.SourceTag)}
		if facts, err := l.entityFacts(ctx, model.MergeArtist, model.PID(a)); err == nil {
			f := facts["mbid"]
			attr = artistIDAttr{Source: string(f.Source), Provider: f.Provider, Locked: f.Locked}
		}
		out[a] = attr
	}
	return out
}

// entityHoldsOthers reports whether an album or release group has
// members besides pids, or an artist is credited by items besides pids,
// in any role a track or a book names it in.
func (l *Ingest) entityHoldsOthers(ctx context.Context, et model.MergeEntity, pid model.PID, pids []model.PID) (bool, error) {
	var where query.Node = query.Cond{Field: "album_pid", Op: query.OpIs, Value: string(pid)}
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
	members, err := l.lib.Query(ctx, visibleItems().WhereNode(where).Limit(len(pids)+1).Build(), "")
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(members, func(it *model.ItemView) bool { return !slices.Contains(pids, it.PID) }), nil
}

// approvalCover is one source's answer for the approved release, asked
// at most once per decision.
type approvalCover struct {
	rank                  int
	ask                   func(context.Context) (data []byte, format, provider, url string, err error)
	data                  []byte
	format, provider, url string
	asked, late, failed   bool
}

var errNoApprovalCover = errors.New("no cover for the release")

// approvalWant is an item an approval's cover may replace the front of.
// rank is the bar a cover must rank above; stands is the rank the front
// holds for the warning. An earlier approval's front is replaced by any
// cover the chain finds.
type approvalWant struct {
	pid             model.PID
	rank, stands    int
	locked, earlier bool
}

// approvalCoverWrite is a cover an approval puts on an item. kept is
// where this attempt kept the front it replaces, "" for none; before is
// the snapshot doc an earlier attempt left for the item.
type approvalCoverWrite struct {
	w          approvalWant
	name, kept string
	cover      *approvalCover
	before     *reviewCoverDoc
}

// planApprovalArt picks the cover each edited item takes where its own
// front ranks below the one found, and keeps the front it replaces for
// the revert: the release's front, else its group's, else a cover
// provider's answer for the release. A cover an earlier approval wrote
// gives way; a cover set by hand, any other locked one, and a file's own
// art are kept. Fetches stop when the decision's budget is spent; an
// item left with no cover better than a thumbnail is named in the
// warnings. It never fails the approval.
func (l *Ingest) planApprovalArt(ctx context.Context, entryID string, cand *reviewCandidateDoc, order []model.PID, items map[model.PID]*model.ItemView, snap *reviewSnapshot) ([]approvalCoverWrite, []string) {
	if l.releaseCovers == nil || len(order) == 0 {
		return nil, nil
	}
	var wanting []approvalWant
	for _, pid := range order {
		ref := model.EntityRef{Type: model.ArtTrack, PID: pid}
		locked, err := l.lib.ArtLocked(ctx, model.ArtTrack, pid, model.ArtRoleFront)
		if err != nil {
			continue
		}
		if prov, ok := l.approvalFront(ctx, ref); ok {
			if prov.SourceURL != l.releaseCovers.FrontCoverURL(cand.MBID) {
				wanting = append(wanting, approvalWant{pid: pid, rank: artRankNone, stands: artRank(prov, false), locked: locked, earlier: true})
			}
			continue
		}
		rank := l.frontArtRank(ctx, ref, locked)
		if rank == artRankHeld || rank == artRankFile || rank <= artRankRelease {
			continue
		}
		wanting = append(wanting, approvalWant{pid: pid, rank: rank, stands: rank, locked: locked})
	}
	if len(wanting) == 0 {
		return nil, nil
	}

	release := &approvalCover{rank: artRankRelease, ask: func(ctx context.Context) ([]byte, string, string, string, error) {
		if !isUUID(cand.MBID) {
			return nil, "", "", "", errNoApprovalCover
		}
		data, mime, err := l.releaseCovers.FrontCover(ctx, cand.MBID)
		return data, mime, enrich.ProviderCoverArt, l.releaseCovers.FrontCoverURL(cand.MBID), err
	}}
	group := &approvalCover{rank: artRankGroup, ask: func(ctx context.Context) ([]byte, string, string, string, error) {
		if !isUUID(cand.ReleaseGroupMBID) {
			return nil, "", "", "", errNoApprovalCover
		}
		data, mime, err := l.releaseCovers.GroupFrontCover(ctx, cand.ReleaseGroupMBID)
		return data, mime, enrich.ProviderCoverArt, l.releaseCovers.GroupFrontCoverURL(cand.ReleaseGroupMBID), err
	}}
	provided := &approvalCover{rank: artRankGroup, ask: func(ctx context.Context) ([]byte, string, string, string, error) {
		req := enrich.Request{
			Type: enrich.TargetRelease, MBID: cand.MBID, ReleaseGroupMBID: cand.ReleaseGroupMBID,
			Title: cand.Title, Artist: cand.Artist,
		}
		for _, p := range l.Enrichment.enrichProvidersWith(enrich.CapCover, enrich.TargetRelease) {
			if err := ctx.Err(); err != nil {
				return nil, "", "", "", err
			}
			got, err := enrichAsk(ctx, p, req, enrich.CapCover)
			if err != nil || got == nil || got.Cover == nil || validateArtworkBytes(got.Cover.Data) != nil {
				continue
			}
			return got.Cover.Data, got.Cover.Format, p.Name(), got.Cover.SourceURL, nil
		}
		return nil, "", "", "", errNoApprovalCover
	}}
	chain := []*approvalCover{release, group, provided}

	budget := coverBudgetFor(ctx)
	fetch := func(c *approvalCover) {
		if c.asked {
			return
		}
		c.asked = true
		if budget.left <= 0 {
			c.late = true
			return
		}
		start := time.Now()
		fctx, cancel := context.WithTimeout(ctx, budget.left)
		data, format, provider, url, err := c.ask(fctx)
		late := errors.Is(fctx.Err(), context.DeadlineExceeded)
		cancel()
		budget.left -= time.Since(start)
		switch {
		case err == nil && validateArtworkBytes(data) == nil:
			c.data, c.format, c.provider, c.url = data, format, provider, url
		case late:
			c.late = true
		case errors.Is(err, providers.ErrNoCover), errors.Is(err, errNoApprovalCover):
		default:
			if err == nil {
				err = validateArtworkBytes(data)
			}
			l.log.Warn("fetching an approval's cover", "release", cand.MBID, "err", err)
			c.failed = true
		}
	}

	var writes []approvalCoverWrite
	var warnings []string
	for _, w := range wanting {
		name, path := string(w.pid), ""
		if it := items[w.pid]; it != nil {
			name, path = filepath.Base(string(it.Path)), string(it.Path)
		}
		var cover *approvalCover
		late, failed := false, false
		for _, c := range chain {
			// Only a cover that ranks above the item's own replaces it.
			if c.rank >= w.rank {
				break
			}
			fetch(c)
			late, failed = late || c.late, failed || c.failed
			if c.data != nil {
				cover = c
				break
			}
		}
		if cover == nil {
			// One keeping a cover better than a thumbnail lost nothing.
			switch {
			case w.stands < artRankDownload:
			case late:
				warnings = append(warnings, name+": the release's cover could not be fetched in time; it keeps the cover it had")
			case failed:
				warnings = append(warnings, name+": the cover could not be fetched; it keeps the cover it had")
			default:
				warnings = append(warnings, name+": no cover found for the release; it keeps the cover it had")
			}
			continue
		}
		write, ok := l.keepApprovalFront(ctx, entryID, w, name, path, cover, snap)
		if !ok {
			warnings = append(warnings, name+": the cover it had could not be kept for a revert, so it was not replaced")
			continue
		}
		writes = append(writes, write)
	}
	return writes, warnings
}

// approvalFront answers an item's own front when it is the one an
// approval wrote, known by the hash recorded when it was set.
func (l *Ingest) approvalFront(ctx context.Context, ref model.EntityRef) (*model.ArtProvenance, bool) {
	prov, err := l.lib.ArtProvenance(ctx, ref, model.ArtRoleFront)
	if err != nil || prov.Level != ref.Type || prov.Derived || prov.Source != model.SourceEnrichment || prov.SourceHash == "" {
		return nil, false
	}
	if hash, err := l.db.ApprovalArt(ctx, string(ref.PID)); err != nil || hash != prov.SourceHash {
		return nil, false
	}
	return prov, true
}

// forgetApprovalFront makes an item's front no approval's: a person set,
// cleared or pinned it, so no later approval may replace it.
func (c *core) forgetApprovalFront(ctx context.Context, pid model.PID) {
	if err := c.db.ForgetApprovalArt(ctx, string(pid)); err != nil {
		c.log.Warn("forgetting an approval's cover", "item", pid, "err", err)
	}
}

// keepApprovalFront keeps the front an approval's cover replaces on an
// item, for the revert, and records it in the snapshot under the hash of
// the cover going in. An earlier attempt's doc for the item stands: the
// front it kept is the one from before. ok is false when the front
// could not be kept. path is the item's file.
func (l *Ingest) keepApprovalFront(ctx context.Context, entryID string, w approvalWant, name, path string, c *approvalCover, snap *reviewSnapshot) (approvalCoverWrite, bool) {
	pid := w.pid
	write := approvalCoverWrite{w: w, name: name, cover: c}
	if snap.Covers == nil {
		snap.Covers = map[string]reviewCoverDoc{}
	}
	if doc, ok := snap.Covers[string(pid)]; ok {
		before := doc
		write.before = &before
		doc.Applied = art.Hash(c.data)
		snap.Covers[string(pid)] = doc
		return write, true
	}
	ref := model.EntityRef{Type: model.ArtTrack, PID: pid}
	prior := reviewCoverDoc{Applied: art.Hash(c.data)}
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
			own, pic, ok := l.ownFrontPicture(ctx, ref, path)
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
		prior.Locked, prior.Approval, prior.Placeholder = w.locked, w.earlier, placeholder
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

// writeApprovalArt puts the planned covers in place, written into the
// files and locked: the reviewer chose it, and the lock keeps the
// catalog's enrichment pass off it. A cover the write misses leaves the
// item's snapshot doc as it was before.
func (l *Ingest) writeApprovalArt(ctx context.Context, writes []approvalCoverWrite, order []model.PID, snap *reviewSnapshot, readers decisionReaders) []decisionWarning {
	if len(writes) == 0 {
		return nil
	}
	writeBack := l.unitWritable(ctx, order)
	var warnings []decisionWarning
	for _, cw := range writes {
		pid, c := cw.w.pid, cw.cover
		err := l.lib.SetItemArt(ctx, pid, model.ArtRoleFront, c.data, waxbin.ArtEditOptions{
			Source: model.SourceEnrichment, Provider: c.provider, SourceURL: c.url, Format: c.format,
			Lock: model.LockOn, Force: cw.w.locked, WriteBack: writeBack,
		})
		var wbe *waxbin.WriteBackError
		if err != nil && !errors.As(err, &wbe) {
			l.log.Warn("storing an approval's cover", "item", pid, "err", err)
			if cw.before != nil {
				snap.Covers[string(pid)] = *cw.before
			} else {
				delete(snap.Covers, string(pid))
			}
			if cw.kept != "" {
				_ = os.Remove(cw.kept)
			}
			warnings = append(warnings, everyones(cw.name+": the release's cover could not be stored"))
			continue
		}
		if wbe != nil {
			for _, f := range wbe.Failures {
				warnings = append(warnings, readers.word(func(reader *UserCtx) string {
					if !l.mayReadFailure(ctx, reader, f) {
						return ""
					}
					return cw.name + ": cover not written: " + l.failureWordsTo(reader, f.Reason)
				}))
			}
		}
		if prov, err := l.lib.ArtProvenance(ctx, model.EntityRef{Type: model.ArtTrack, PID: pid}, model.ArtRoleFront); err == nil {
			doc := snap.Covers[string(pid)]
			doc.Applied = prov.SourceHash
			snap.Covers[string(pid)] = doc
			if err := l.db.RecordApprovalArt(ctx, string(pid), prov.SourceHash); err != nil {
				l.log.Warn("recording an approval's cover", "item", pid, "err", err)
			}
		}
	}
	return warnings
}

// keptCoverPath is where an approval keeps the front it replaced on pid.
func (l *Ingest) keptCoverPath(entryID string, pid model.PID) string {
	return filepath.Join(l.reviewCoverDir, entryID, string(pid))
}

// revertApprovalCovers puts back the fronts an approval replaced, each as it
// was, or removes the one it gave an item that had none. A front that
// changed since the approval is left as it is. Failures are logged: the
// field revert already stands.
func (l *Ingest) revertApprovalCovers(ctx context.Context, entryID string, snap reviewSnapshot, pids []model.PID) {
	if len(snap.Covers) == 0 {
		return
	}
	writeBack := l.unitWritable(ctx, pids)
	for p, c := range snap.Covers {
		pid := model.PID(p)
		prov, err := l.lib.ArtProvenance(ctx, model.EntityRef{Type: model.ArtTrack, PID: pid}, model.ArtRoleFront)
		if err != nil || prov.Level != model.ArtTrack || prov.SourceHash != c.Applied {
			l.log.Info("reverting an approval's cover: the front changed since; left as it is", "item", pid)
			continue
		}
		var data []byte
		opts := waxbin.ArtEditOptions{Lock: model.LockOff, Force: true, WriteBack: writeBack}
		if c.Locked {
			opts.Lock = model.LockOn
		}
		if c.Had {
			if data, err = os.ReadFile(l.keptCoverPath(entryID, pid)); err != nil {
				l.log.Warn("reverting an approval's cover: the kept front is unreadable", "item", pid, "err", err)
				continue
			}
			opts.Source, opts.Provider, opts.SourceURL, opts.Format = c.Source, c.Provider, c.SourceURL, c.Format
		}
		err = l.lib.SetItemArt(ctx, pid, model.ArtRoleFront, data, opts)
		var wbe *waxbin.WriteBackError
		switch {
		case err == nil:
		case errors.As(err, &wbe):
			l.log.Info("reverting an approval's cover: files not written", "item", pid, "err", err)
		default:
			l.log.Warn("reverting an approval's cover", "item", pid, "err", err)
			continue
		}
		if c.Had && c.Placeholder {
			l.remarkPlaceholder(ctx, pid)
		}
		l.reRecordApprovalFront(ctx, pid, c)
	}
}

// revertEntity puts back the fields an approval wrote of an album, group or
// artist no other items have joined since, each where it is still as the
// approval left it (an artist other tracks credit keeps its id, which
// nothing unattended would give it again). With the release id goes what
// MusicBrainz gave by it since, as an album's fill does. It fails where the
// catalog cannot be read or written.
func (l *Ingest) revertEntity(ctx context.Context, snap reviewSnapshot, e reviewEntityDoc, pids []model.PID) error {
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
			return left.Fields[field].same(facts[field])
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
	if others {
		l.log.Info("reverting an approved release: other items share it; left as it is", "entity", e.Type, "pid", e.PID)
		return nil
	}
	return l.putBack(ctx, e.Type, pid, back, l.unitWritable(ctx, pids))
}

// remarkPlaceholder marks a restored front a placeholder again.
func (l *Ingest) remarkPlaceholder(ctx context.Context, pid model.PID) {
	prov, err := l.lib.ArtProvenance(ctx, model.EntityRef{Type: model.ArtTrack, PID: pid}, model.ArtRoleFront)
	if err == nil {
		_, err = l.lib.SetArtPlaceholder(ctx, prov.SourceHash, true)
	}
	if err != nil {
		l.log.Warn("marking a reverted approval's thumbnail a placeholder", "item", pid, "err", err)
	}
}

// reRecordApprovalFront records a restored front that an earlier
// approval wrote as that approval's again, and forgets the reverted one.
func (l *Ingest) reRecordApprovalFront(ctx context.Context, pid model.PID, c reviewCoverDoc) {
	err := l.db.DropApprovalArt(ctx, string(pid), c.Applied)
	if err == nil && c.Had && c.Approval {
		var prov *model.ArtProvenance
		if prov, err = l.lib.ArtProvenance(ctx, model.EntityRef{Type: model.ArtTrack, PID: pid}, model.ArtRoleFront); err == nil {
			err = l.db.RecordApprovalArt(ctx, string(pid), prov.SourceHash)
		}
	}
	if err != nil {
		l.log.Warn("recording a reverted approval's cover", "item", pid, "err", err)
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
// reach any more: reverted, decided otherwise, or gone (a restored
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
		case err == nil && (e.Status == reviewApplied || e.Status == reviewAutoApplied || e.Status == reviewPending):
			continue
		case err != nil && !errors.Is(err, wdb.ErrNotFound):
			continue
		}
		l.dropKeptCovers(d.Name())
	}
}
