package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxbin/waxerr"
	"github.com/oklog/ulid/v2"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
)

// The matching pipeline: album units of files become review entries,
// the identify worker scores candidates through the engine, confident
// matches auto apply under the library's matching mode, and everything
// else waits for a decision. Entries store their evidence as a JSON
// payload; the catalog is touched only when a decision applies.

// The unofficial state rides a locked custom tag: RELEASESTATUS of
// unofficial (or an already tagged bootleg) excludes content from match
// retries and health penalties. Content with no canonical release is a
// terminal state, not an error.
const (
	releaseStatusKey        = "RELEASESTATUS"
	releaseStatusUnofficial = "unofficial"
	// releaseStatusBootleg is the second value the exemption honors:
	// pre-tagged content (the review flow itself only writes
	// releaseStatusUnofficial).
	releaseStatusBootleg = "bootleg"
)

// unofficialRule matches the items marked unofficial or bootleg, in any
// case. Contains is case-insensitive where an equality test is not, and
// no other MusicBrainz status contains either word.
func unofficialRule() query.Node {
	field := "tag." + releaseStatusKey
	return query.Or{Nodes: []query.Node{
		query.Cond{Field: field, Op: query.OpContains, Value: releaseStatusUnofficial},
		query.Cond{Field: field, Op: query.OpContains, Value: releaseStatusBootleg},
	}}
}

// enrichExclusionDoc is the rule document the library leaves out of
// every unscoped enrichment pass and its coverage.
func enrichExclusionDoc() (json.RawMessage, error) {
	return query.MarshalRule(query.New(query.EntityItems).WhereNode(unofficialRule()).Build())
}

// Review entry lifecycle states.
const (
	reviewPending     = "pending"
	reviewApplied     = "applied"
	reviewAutoApplied = "auto-applied"
	reviewAsIs        = "as-is"
	reviewUnofficial  = "unofficial"
	reviewSkipped     = "skipped"
	reviewDiscarded   = "discarded"
	reviewReverted    = "reverted"
)

// Entry kinds and origins.
const (
	reviewKindMatch  = "match"
	reviewKindImport = "import"

	reviewOriginScan    = "scan"
	reviewOriginUpload  = "upload"
	reviewOriginRematch = "rematch"
	reviewOriginAcquire = "acquisition"
)

// Library matching modes.
const (
	matchingAuto   = "auto"
	matchingReview = "review"
	matchingOff    = "off"
)

// reviewTrackDoc is one file in a stored review unit. Imported records
// that the file physically entered the library even when its item pid
// never resolved: a retried decision must not re-import it (the staged
// copy was moved), and a discard must count it as landed. Joined records
// that it landed on an item the import did not create, which no decision
// on this entry edits; Held that its audio was already where it would
// have gone, so nothing of it entered. Revived records that it brought
// back an item whose file was gone: joined, one the decision may not
// edit, else the entry's own again, which the decision writes over the
// locks it returned with.
type reviewTrackDoc struct {
	PID         string            `json:"pid,omitempty"`
	Imported    bool              `json:"imported,omitempty"`
	Joined      bool              `json:"joined,omitempty"`
	Revived     bool              `json:"revived,omitempty"`
	Held        bool              `json:"held,omitempty"`
	Path        string            `json:"path"`
	Title       string            `json:"title"`
	Artist      string            `json:"artist,omitempty"`
	TrackNo     int               `json:"trackNo,omitempty"`
	DiscNo      int               `json:"discNo,omitempty"`
	DurationMS  int64             `json:"durationMs"`
	Tags        map[string]string `json:"tags,omitempty"`
	Fingerprint string            `json:"fingerprint,omitempty"`
	// SourceType and SourceURL name the source provider a download came
	// through and its item's address; empty for an upload, which knows
	// the bytes arrived, not where from.
	SourceType model.SourceType `json:"sourceType,omitempty"`
	SourceURL  string           `json:"sourceUrl,omitempty"`
	// ListPosition and ListTotal are a book part's place in the list an
	// acquisition fetched the book from as several items, which number
	// it whichever try staged it; zero otherwise.
	ListPosition int `json:"listPosition,omitempty"`
	ListTotal    int `json:"listTotal,omitempty"`
	// Duplicate is the warning the file's upload arrived with, as the
	// reader may see it; filled for the read, never stored.
	Duplicate *DuplicateDTO `json:"-"`
}

// heldBefore reports a file the library held before this entry: it
// landed on an item the import did not create, or its audio was already
// where it would have gone. No decision on the entry edits it.
func (d reviewTrackDoc) heldBefore() bool { return d.Joined || d.Held }

// reviewPairingDoc is one stored file-to-release-track pairing.
type reviewPairingDoc struct {
	TrackIndex    int     `json:"trackIndex"`
	Position      int     `json:"position"`
	Disc          int     `json:"disc,omitempty"`
	Title         string  `json:"title"`
	Artist        string  `json:"artist,omitempty"`
	DurationMS    int64   `json:"durationMs,omitempty"`
	RecordingMBID string  `json:"recordingMbid,omitempty"`
	Distance      float64 `json:"distance"`
	// Credits is the track's own artist credit, where it differs from
	// the release's.
	Credits []reviewCreditDoc `json:"credits,omitempty"`
}

// reviewCreditDoc is one credited artist: the name as credited and the
// artist's MusicBrainz id.
type reviewCreditDoc struct {
	Name string `json:"name"`
	MBID string `json:"mbid"`
}

// reviewComponentDoc is one stored distance component.
type reviewComponentDoc struct {
	Name     string  `json:"name"`
	Distance float64 `json:"distance"`
	Weight   float64 `json:"weight"`
}

// reviewCandidateDoc is one stored scored candidate.
type reviewCandidateDoc struct {
	MBID             string               `json:"mbid"`
	ReleaseGroupMBID string               `json:"releaseGroupMbid,omitempty"`
	Title            string               `json:"title"`
	Artist           string               `json:"artist"`
	Year             int                  `json:"year,omitempty"`
	MediaCount       int                  `json:"mediaCount,omitempty"`
	TrackCount       int                  `json:"trackCount"`
	Country          string               `json:"country,omitempty"`
	Label            string               `json:"label,omitempty"`
	CatalogNumber    string               `json:"catalogNumber,omitempty"`
	Compilation      bool                 `json:"compilation,omitempty"`
	Disambiguation   string               `json:"disambiguation,omitempty"`
	Status           string               `json:"status,omitempty"`
	Format           string               `json:"format,omitempty"`
	Credits          []reviewCreditDoc    `json:"credits,omitempty"`
	SimilarityPct    float64              `json:"similarityPct"`
	Components       []reviewComponentDoc `json:"components,omitempty"`
	Pairings         []reviewPairingDoc   `json:"pairings"`
	MissingTitles    []string             `json:"missingTitles,omitempty"`
	ExtraIndexes     []int                `json:"extraIndexes,omitempty"`
	// Front is the Cover Art Archive's word on a front image, absent when
	// the source did not say.
	Front *bool `json:"front,omitempty"`
}

// reviewOverride is what a reviewer typed to search for in place of
// what the files claim. Data on the entry rather than a parameter of
// one run: identification rebuilds its query from the payload every
// time, so storing it here is what makes a retry after a provider
// failure search for the same thing.
type reviewOverride struct {
	Artist string `json:"artist,omitempty"`
	Album  string `json:"album,omitempty"`
	Title  string `json:"title,omitempty"`
}

// empty reports whether nothing was typed, which is how a cleared
// override is stored: as no override at all.
func (o reviewOverride) empty() bool {
	return o.Artist == "" && o.Album == "" && o.Title == ""
}

// reviewName is an artist and a title a track reads.
type reviewName struct {
	Artist string `json:"artist,omitempty"`
	Title  string `json:"title,omitempty"`
}

// reviewPayload is the entry's stored evidence.
type reviewPayload struct {
	Tracks     []reviewTrackDoc     `json:"tracks"`
	Candidates []reviewCandidateDoc `json:"candidates"`
	// IdentifyDeclined records that the submission asked not to be
	// identified, so a reader can tell an empty candidate list that was
	// never searched from one that was searched and found nothing.
	IdentifyDeclined bool `json:"identifyDeclined,omitempty"`
	// ImportStalled records that a declined submission's own import could
	// not land, so it waits for a person; until then it is in flight and
	// the inbox counts it toward nothing.
	ImportStalled bool `json:"importStalled,omitempty"`
	// AcceptBest records that the submission asked to take its best match
	// without review; AcceptBestWithheld is why the last identification
	// did not ("below-floor", "ambiguous", "no-candidates"), empty when it
	// did or something other than the candidates held the entry back.
	AcceptBest         bool   `json:"acceptBest,omitempty"`
	AcceptBestWithheld string `json:"acceptBestWithheld,omitempty"`
	// Override is what the last re-identify asked to search for.
	Override *reviewOverride `json:"override,omitempty"`
	// Suggested is what the matching parse read out of a loose
	// acquisition's source title, offered to the reviewer as a starting
	// point. With Override it makes the suggested name (suggestedNameFor),
	// which an unofficial decision, or an as-is one with useSuggested, writes.
	Suggested *reviewOverride `json:"suggested,omitempty"`
	// SearchCut records that a skip landed while the entry was being
	// identified, which leaves that search unrun: reopening the entry
	// queues it again.
	SearchCut bool `json:"searchCut,omitempty"`
	// Filed is what the track read once a decision filed it under the
	// suggested name, set only as the entry is decided: identification
	// compares a pending payload's text.
	Filed *reviewName `json:"filed,omitempty"`
	// WaitingForCatalog records that a declined import, or an auto-apply
	// of WaitingApply (WaitingAsked: the submission asked for it), met
	// another job holding the catalog, so the next start takes the wait
	// up again. WaitingDigest is the payload as the apply left it, so
	// the retry applies only to an entry nobody changed since.
	WaitingForCatalog bool   `json:"waitingForCatalog,omitempty"`
	WaitingApply      string `json:"waitingApply,omitempty"`
	WaitingAsked      bool   `json:"waitingAsked,omitempty"`
	WaitingDigest     string `json:"waitingDigest,omitempty"`
	// List is the title of the list an acquisition fetched the unit from,
	// which names a book in parts where a folder would. ListURL and
	// ListID are a listed book's: the list's own address and id, which
	// the book records as its origin.
	List    string `json:"list,omitempty"`
	ListURL string `json:"listUrl,omitempty"`
	ListID  string `json:"listId,omitempty"`
	// Warnings are what the decision that stands could not do, as the
	// entry's uploader may read it; none on an entry with no decision.
	// LandedWarnings are what the files a stopped decision landed said, on
	// the pending entry: the next try, which passes over them, does not say
	// it again.
	Warnings       []string `json:"warnings,omitempty"`
	LandedWarnings []string `json:"landedWarnings,omitempty"`
	// ApplyFailed is why an apply without review, or a declined
	// submission's own import, left the pending entry waiting.
	ApplyFailed string `json:"applyFailed,omitempty"`
}

// waitDigest digests the payload apart from its wait for the catalog.
func (p reviewPayload) waitDigest() string {
	p.WaitingForCatalog, p.WaitingApply, p.WaitingAsked, p.WaitingDigest = false, "", false, ""
	sum := sha256.Sum256([]byte(marshalJSON(p)))
	return hex.EncodeToString(sum[:])
}

// reviewSnapshot preserves pre-decision values for revert: per catalog
// item, the scalar fields the decision overwrote and which of them were
// locked, the custom tags it set or cleared, the artists it credited
// where the artist field would not give them back, where its recording
// id came from, the front it replaced, and the release ids it recorded,
// as they were. Credited is, per item whose artist the decision writes,
// the artist entities it credited before and the MusicBrainz id each
// held then, and CreditedAttr, per artist holding one, the attribution
// that id carried. It is recorded on the entry ahead of the writes, while
// the entry is still pending, and Applying is then what the decision
// writes over each field, so a retry knows which before-values still
// stand.
type reviewSnapshot struct {
	Items        map[string]map[string]string       `json:"items"`
	Locked       map[string][]string                `json:"locked,omitempty"`
	Tags         map[string]map[string]reviewTagDoc `json:"tags,omitempty"`
	Artists      map[string]reviewArtistsDoc        `json:"artists,omitempty"`
	Credited     map[string]map[string]string       `json:"credited,omitempty"`
	CreditedAttr map[string]artistIDAttr            `json:"creditedAttr,omitempty"`
	Recordings   map[string]reviewAttribution       `json:"recordings,omitempty"`
	Covers       map[string]reviewCoverDoc          `json:"covers,omitempty"`
	Entities     []reviewEntityDoc                  `json:"entities,omitempty"`
	Applying     map[string]map[string]string       `json:"applying,omitempty"`
	// lockedBefore is, per item, the fields locked as the decision began,
	// read ahead of its writes (noteLocks), which record keeps with the
	// values it records.
	lockedBefore map[string]map[string]bool
}

// artistIDAttr is the attribution an artist's MusicBrainz id carried
// before a decision: its source, the provider that supplied it, and
// whether it was locked.
type artistIDAttr struct {
	Source   string `json:"source,omitempty"`
	Provider string `json:"provider,omitempty"`
	Locked   bool   `json:"locked,omitempty"`
}

// reviewTagDoc is one custom tag of an item as it stood before a decision
// wrote it, keyed by its canonical key: its values (none when the item
// had no such tag) and whether its lock was set. Wrote is what the
// decision left it holding (none for a clear), which a retry compares
// with what the item holds now.
type reviewTagDoc struct {
	Values []string `json:"values,omitempty"`
	Locked bool     `json:"locked,omitempty"`
	Wrote  []string `json:"wrote,omitempty"`
}

// reviewArtistsDoc is an item's performing artists as they stood before a
// decision wrote its artist: the names it credited, in order, the artist
// field that showed them, and whether the credit was locked. Wrote is the
// list the decision left it crediting, which a retry compares with what
// the item credits now.
type reviewArtistsDoc struct {
	Names   []string `json:"names,omitempty"`
	Display string   `json:"display,omitempty"`
	Locked  bool     `json:"locked,omitempty"`
	Wrote   []string `json:"wrote,omitempty"`
}

// byField reports whether the artist field gives the artists back: the
// item read them from one string the catalog splits into them ("A feat.
// B", "A / B"), which the field restores as it was, files included. Only
// a stated list (a repeated ARTIST) goes back as the credit list.
func (d reviewArtistsDoc) byField() bool {
	return d.Display != "" && sameArtists(identity.SplitPerformerCredit(d.Display), d.Names)
}

// restorable reports whether the snapshot holds anything a revert puts
// back.
func (s reviewSnapshot) restorable() bool {
	return len(s.Items) > 0 || len(s.Tags) > 0 || len(s.Artists) > 0
}

// snapshotRestorable reports whether a stored snapshot is restorable.
func snapshotRestorable(raw string) bool {
	var s reviewSnapshot
	return raw != "" && json.Unmarshal([]byte(raw), &s) == nil && s.restorable()
}

// names reports whether the snapshot records a write over an item.
func (s reviewSnapshot) names(pid string) bool {
	_, field := s.Items[pid]
	_, tag := s.Tags[pid]
	_, artists := s.Artists[pid]
	return field || tag || artists
}

// letGo forgets an item a later entry took back, which is that entry's
// alone: a revert no longer touches it. It reports whether the snapshot
// held anything of the item.
func (s *reviewSnapshot) letGo(pid string) bool {
	named := false
	for _, held := range []bool{
		forget(s.Items, pid), forget(s.Locked, pid), forget(s.Tags, pid), forget(s.Artists, pid),
		forget(s.Credited, pid), forget(s.Recordings, pid), forget(s.Covers, pid), forget(s.Applying, pid),
	} {
		named = named || held
	}
	return named
}

// forget deletes key from m, reporting whether m held it.
func forget[V any](m map[string]V, key string) bool {
	_, held := m[key]
	delete(m, key)
	return held
}

// recordTag notes that a decision leaves an item's custom tag key holding
// wrote: its state before is kept unless an earlier attempt's already is.
func (s *reviewSnapshot) recordTag(pid, key string, before reviewTagDoc, wrote []string) {
	if s.Tags == nil {
		s.Tags = map[string]map[string]reviewTagDoc{}
	}
	if s.Tags[pid] == nil {
		s.Tags[pid] = map[string]reviewTagDoc{}
	}
	doc, held := s.Tags[pid][key]
	if !held {
		doc = reviewTagDoc{Values: before.Values, Locked: before.Locked}
	}
	doc.Wrote = wrote
	s.Tags[pid][key] = doc
}

// dropTag forgets an item's custom tag key, for a write that missed.
func (s *reviewSnapshot) dropTag(pid, key string) {
	delete(s.Tags[pid], key)
	if len(s.Tags[pid]) == 0 {
		delete(s.Tags, pid)
	}
}

// recordArtists notes that a decision leaves an item crediting wrote as
// its performing artists: its credit before is kept unless an earlier
// attempt's already is.
func (s *reviewSnapshot) recordArtists(pid string, before reviewArtistsDoc, wrote []string) {
	if s.Artists == nil {
		s.Artists = map[string]reviewArtistsDoc{}
	}
	doc, held := s.Artists[pid]
	if !held {
		doc = reviewArtistsDoc{Names: before.Names, Display: before.Display, Locked: before.Locked}
	}
	doc.Wrote = wrote
	s.Artists[pid] = doc
}

// recordCredited notes the artists an item credits before a decision
// writes its artist, with the attribution of each id from attrs, unless
// an earlier attempt's record already stands.
func (s *reviewSnapshot) recordCredited(pid string, artists map[string]string, attrs map[string]artistIDAttr) {
	if _, held := s.Credited[pid]; held {
		return
	}
	if s.Credited == nil {
		s.Credited = map[string]map[string]string{}
	}
	s.Credited[pid] = artists
	for a := range artists {
		attr, ok := attrs[a]
		if _, held := s.CreditedAttr[a]; !ok || held {
			continue
		}
		if s.CreditedAttr == nil {
			s.CreditedAttr = map[string]artistIDAttr{}
		}
		s.CreditedAttr[a] = attr
	}
}

// creditedArtists is the artist entities an item credits, as performers
// and as album artist, each with its MusicBrainz id.
func (l *Ingest) creditedArtists(ctx context.Context, it *model.ItemView) (map[string]string, error) {
	credits, err := l.lib.Credits(ctx, it.PID)
	if err != nil {
		return nil, err
	}
	var pids []model.PID
	for _, c := range credits {
		if c.Role == model.RoleArtist && c.ArtistPID != "" {
			pids = append(pids, c.ArtistPID)
		}
	}
	if it.AlbumArtistPID != "" {
		pids = append(pids, it.AlbumArtistPID)
	}
	infos, err := l.lib.EntityByPIDs(ctx, read.EntityArtist, pids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(pids))
	for _, pid := range pids {
		if info := infos[pid]; info != nil {
			out[string(pid)] = info.MBID
		}
	}
	return out, nil
}

// artistsState reads an item's performing artists as a snapshot keeps
// them: the names it credits, in order, and whether the credit is locked,
// through either of its spellings.
func (l *Ingest) artistsState(ctx context.Context, pid model.PID) (reviewArtistsDoc, error) {
	var doc reviewArtistsDoc
	credits, err := l.lib.Credits(ctx, pid)
	if err != nil {
		return doc, err
	}
	for _, c := range credits {
		if c.Role == model.RoleArtist {
			doc.Names = append(doc.Names, c.Name)
		}
	}
	prov, err := l.lib.Provenance(ctx, pid)
	if err != nil {
		return doc, err
	}
	for _, p := range prov {
		if p.Field == "artist" || p.Field == model.CreditField(model.RoleArtist) {
			doc.Locked = doc.Locked || p.Locked
		}
	}
	return doc, nil
}

// sameArtists reports whether two artist lists name the same people in
// the same order, compared folded as the catalog keys artists.
func sameArtists(a, b []string) bool {
	return slices.EqualFunc(a, b, func(x, y string) bool { return identity.MatchKey(x) == identity.MatchKey(y) })
}

// statedArtists is the list a track's credit is written as where the
// joined credit would not split back into the artists MusicBrainz credits
// ("A & B", "A x B", "A, B & C"): each credited name, in order. Nil where
// it names one artist or splits back as credited ("A feat. B"), which the
// artist field then carries as MusicBrainz displays it.
func statedArtists(joined string, credits []reviewCreditDoc) []string {
	var names []string
	seen := map[string]bool{}
	for _, c := range credits {
		name := strings.TrimSpace(c.Name)
		if key := identity.MatchKey(name); key != "" && !seen[key] {
			seen[key] = true
			names = append(names, name)
		}
	}
	if len(names) < 2 || sameArtists(identity.SplitPerformerCredit(joined), names) {
		return nil
	}
	return names
}

// tagState reads an item's custom tag key as a snapshot keeps it: its
// values and whether its lock is set.
func (l *Ingest) tagState(ctx context.Context, pid model.PID, key string) (reviewTagDoc, error) {
	var doc reviewTagDoc
	tags, err := l.lib.ItemTags(ctx, pid)
	if err != nil {
		return doc, err
	}
	for _, t := range tags {
		if t.Key == key {
			doc.Values = t.Values
		}
	}
	prov, err := l.lib.Provenance(ctx, pid)
	if err != nil {
		return doc, err
	}
	for _, p := range prov {
		if p.Field == model.TagLockField(key) {
			doc.Locked = p.Locked
		}
	}
	return doc, nil
}

// record notes that an apply writes value over an item's field: its
// before-value, and its lock, are kept unless an earlier attempt's
// already are.
func (s *reviewSnapshot) record(pid, field, before, value string) {
	if s.Items[pid] == nil {
		s.Items[pid] = map[string]string{}
	}
	if _, held := s.Items[pid][field]; !held {
		s.Items[pid][field] = before
		if s.lockedBefore[pid][field] {
			s.lock(pid, field)
		}
	}
	if s.Applying == nil {
		s.Applying = map[string]map[string]string{}
	}
	if s.Applying[pid] == nil {
		s.Applying[pid] = map[string]string{}
	}
	s.Applying[pid][field] = storedFieldValue(field, value)
}

// lock notes that an item's field was locked before the decision.
func (s *reviewSnapshot) lock(pid, field string) {
	if s.Locked == nil {
		s.Locked = map[string][]string{}
	}
	if !slices.Contains(s.Locked[pid], field) {
		s.Locked[pid] = append(s.Locked[pid], field)
	}
}

// noteLocks reads which of an item's fields are locked before a decision
// writes any of them, for record to keep with their values, so a revert
// puts back the locks an item had, as one a file brought back returns
// with them. An unreadable item notes none.
func (l *Ingest) noteLocks(ctx context.Context, s *reviewSnapshot, pid model.PID) {
	prov, err := l.lib.Provenance(ctx, pid)
	if err != nil {
		return
	}
	locked := map[string]bool{}
	for _, p := range prov {
		if p.Locked {
			locked[p.Field] = true
		}
	}
	if s.lockedBefore == nil {
		s.lockedBefore = map[string]map[string]bool{}
	}
	s.lockedBefore[string(pid)] = locked
}

// storedFieldValue is value as the catalog stores an edit of field and
// applyFields reads it back: trimmed, an identifier in its canonical
// form, a number without padding, a flag as true or false.
func storedFieldValue(field, value string) string {
	v := strings.TrimSpace(value)
	if n, ok := model.NormalizeIdentifierField(field, v); ok {
		v = n
	}
	switch field {
	case "year", "track_no", "disc_no", "track_total", "disc_total":
		if n, err := strconv.Atoi(v); err == nil {
			return zeroableInt(n)
		}
	case "compilation":
		if b, ok := model.ParseBoolValue(v); ok {
			return strconv.FormatBool(b)
		}
	}
	return v
}

// applyFields is the fields an apply may change, as an item holds them.
func applyFields(it *model.ItemView) map[string]string {
	return map[string]string{
		"title": it.Title, "artist": it.Artist, "album_artist": it.AlbumArtist,
		"album": it.Album, "year": zeroableInt(it.Year), "track_no": zeroableInt(it.TrackNo),
		"disc_no": zeroableInt(it.DiscNo), "mbid": it.MBID,
		"compilation": strconv.FormatBool(it.Compilation),
		"track_total": zeroableInt(it.TrackTotal), "disc_total": zeroableInt(it.DiscTotal),
	}
}

// retrySnapshot is the before-state an earlier attempt at deciding a
// still-pending entry recorded, as far as the catalog still holds what
// that attempt wrote: a field, tag, id or front holding anything else was
// not written by it, or was changed since, and is nothing of its to undo.
func (l *Ingest) retrySnapshot(ctx context.Context, entry *wdb.ReviewEntry) reviewSnapshot {
	snap := reviewSnapshot{Items: map[string]map[string]string{}}
	var was reviewSnapshot
	if entry.Status != reviewPending || entry.Snapshot == "" || json.Unmarshal([]byte(entry.Snapshot), &was) != nil {
		return snap
	}
	for pid, fields := range was.Items {
		it, err := l.lib.Get(ctx, model.PID(pid))
		if err != nil {
			continue
		}
		now := applyFields(it)
		for f, before := range fields {
			wrote, ok := was.Applying[pid][f]
			if !ok || now[f] != wrote {
				continue
			}
			snap.record(pid, f, before, wrote)
			if slices.Contains(was.Locked[pid], f) {
				snap.lock(pid, f)
			}
			if a, ok := was.Recordings[pid]; ok && f == recordingIDField {
				if snap.Recordings == nil {
					snap.Recordings = map[string]reviewAttribution{}
				}
				snap.Recordings[pid] = a
			}
		}
	}
	for pid, tags := range was.Tags {
		for key, doc := range tags {
			now, err := l.tagState(ctx, model.PID(pid), key)
			if err != nil || !slices.Equal(now.Values, doc.Wrote) {
				continue
			}
			snap.recordTag(pid, key, doc, doc.Wrote)
		}
	}
	for pid, doc := range was.Artists {
		now, err := l.artistsState(ctx, model.PID(pid))
		if err != nil || !sameArtists(now.Names, doc.Wrote) {
			continue
		}
		snap.recordArtists(pid, doc, doc.Wrote)
	}
	// The artists credited before the first attempt, which a later one
	// would read as including that attempt's own.
	for pid, artists := range was.Credited {
		snap.recordCredited(pid, artists, was.CreditedAttr)
	}
	for _, e := range was.Entities {
		if id, ok := l.entityMBID(ctx, e.Type, model.PID(e.PID)); ok && e.Applied != "" && id == e.Applied {
			snap.Entities = append(snap.Entities, e)
		}
	}
	for pid, c := range was.Covers {
		prov, err := l.lib.ArtProvenance(ctx, model.EntityRef{Type: model.ArtTrack, PID: model.PID(pid)}, model.ArtRoleFront)
		if err != nil || prov.Level != model.ArtTrack || c.Applied == "" || prov.SourceHash != c.Applied {
			continue
		}
		if snap.Covers == nil {
			snap.Covers = map[string]reviewCoverDoc{}
		}
		snap.Covers[pid] = c
	}
	return snap
}

// recordApplying records on a pending entry what its apply is about to
// replace, ahead of the writes, so an attempt that fails after them
// leaves its retry, and the revert after that, what stood before.
func (l *Ingest) recordApplying(ctx context.Context, entry *wdb.ReviewEntry, snap reviewSnapshot) error {
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	if err := l.db.SetPendingSnapshot(ctx, entry.ID, string(raw)); err != nil {
		return err
	}
	entry.Snapshot = string(raw)
	return nil
}

// reviewAttribution is where a value came from, as provenance records it.
type reviewAttribution struct {
	Source   model.ProvenanceSource `json:"source"`
	Provider string                 `json:"provider,omitempty"`
}

// recordingAttribution is where an item's recording id came from, when
// provenance records it.
func (l *Ingest) recordingAttribution(ctx context.Context, pid model.PID) (reviewAttribution, bool) {
	prov, err := l.lib.Provenance(ctx, pid)
	if err != nil {
		return reviewAttribution{}, false
	}
	for _, p := range prov {
		if p.Field == recordingIDField {
			return reviewAttribution{Source: p.Source, Provider: p.Provider}, true
		}
	}
	return reviewAttribution{}, false
}

// reviewMatchProvider names what an approved match's values came from.
// Every value the apply writes is off a MusicBrainz release - the
// candidates are release documents, and AcoustID only ever picks
// recordings to look them up by - so an approval is an enrichment write
// from that service, not the reviewer's own typing.
const reviewMatchProvider = "musicbrainz"

func newReviewID() string { return "rv-" + ulid.Make().String() }

// reviewChange says what a queue change can do to the inbox's counts.
type reviewChange int

const (
	// reviewMayJoin: the entry may now wait for a person, as when
	// identification ends, an import stalls or an apply's wait ends.
	reviewMayJoin reviewChange = iota
	// reviewNoJoin: nothing joined a count, as with a decision, a revert,
	// a discard, a new search starting, an entry opened to be identified
	// or a scan's pass.
	reviewNoJoin
)

// notifyReview fans a review marker to every administrator plus the
// entry's uploader, and brings the inbox's review rows up to date when
// the entry's origin is one the inbox counts.
func (l *Ingest) notifyReview(ctx context.Context, entryID, uploadedBy, origin string, change reviewChange) {
	recipients := distinctIDs(l.reviewRecipients(ctx, uploadedBy))
	for _, id := range recipients {
		l.emitUserEvent(ctx, id, eventReview, entryID)
	}
	if !slices.Contains(reviewInboxOrigins, origin) {
		return
	}
	joined := false
	if change == reviewMayJoin {
		var err error
		if joined, err = l.db.ReviewEntryWaits(ctx, entryID, reviewInboxOrigins); err != nil {
			l.log.Warn("reading whether a review entry waits", "entry", entryID, "err", err)
		}
	}
	l.syncReviewInbox(ctx, recipients, joined)
}

// reviewInboxKey keys the one review-ready row each inbox holds.
const reviewInboxKey = "review-ready"

// reviewInboxOrigins are the entries an inbox announces: what somebody
// sent in. A scan's or a rematch's queue is worked from the queue itself.
var reviewInboxOrigins = []string{reviewOriginUpload, reviewOriginAcquire}

// reviewMarkedOrigins are the entries whose identify job sends review
// markers as it runs and retries: what somebody sent in or asked to
// rematch, and so waits on.
var reviewMarkedOrigins = []string{reviewOriginUpload, reviewOriginAcquire, reviewOriginRematch}

// syncReviewInbox sets the review-ready row of each recipient, and of
// every account already holding an open one, to how many entries wait for
// it, recomputed from the queue in the scope the account has now: every
// one for an administrator, their own uploads for anyone else. Only
// entries that wait for a person count: one still identifying, a declined
// import until it stalls and an apply waiting for the catalog are in
// flight. The row resolves when none wait. An account holding no open row
// gets one only when joined, an entry having joined its count: a row it
// deleted stays gone through decisions. Serialized, so the last sync to
// run reads the last change to the queue.
func (l *Ingest) syncReviewInbox(ctx context.Context, recipients []string, joined bool) {
	if len(distinctIDs(recipients)) == 0 {
		return
	}
	// The queue change is committed; a caller gone now must not leave
	// the count behind it.
	ctx = context.WithoutCancel(ctx)
	l.reviewInboxMu.Lock()
	defer l.reviewInboxMu.Unlock()
	admins, err := l.db.EnabledAdminIDs(ctx)
	if err != nil {
		l.log.Warn("listing admins for the review inbox", "err", err)
		return
	}
	holders, err := l.db.UnresolvedKeyHolders(ctx, reviewInboxKey)
	if err != nil {
		l.log.Warn("listing the review inbox's open rows", "err", err)
	}
	recipients = distinctIDs(append(recipients, holders...))
	type tally struct {
		n      int
		newest wdb.ReviewEntry
	}
	var whole *tally
	for _, uid := range recipients {
		scope := uid
		if slices.Contains(admins, uid) {
			scope = ""
		}
		var t tally
		if scope == "" && whole != nil {
			t = *whole
		} else {
			if l.reviewTallyHook != nil {
				l.reviewTallyHook()
			}
			n, newest, err := l.db.ReviewInboxTally(ctx, scope, reviewInboxOrigins)
			if err != nil {
				l.log.Warn("counting the review inbox", "user", uid, "err", err)
				continue
			}
			t = tally{n, newest}
			if scope == "" {
				whole = &t
			}
		}
		body := ""
		if t.n > 0 {
			body = l.reviewReadyBody(ctx, &t.newest)
		}
		l.Integrations.recountNotification(ctx, uid, "review-ready", reviewInboxKey,
			fmt.Sprintf("%d waiting for review", t.n), body, t.n, !joined)
	}
}

// notifyIdentified announces one finished identification in whichever of
// its two terminal shapes it landed: waiting for a decision (found or
// given up), or already filed. Emitted here, not at entry open, so the
// re-read sees an auto-apply that landed in between; scan and rematch
// stay silent.
func (l *Ingest) notifyIdentified(ctx context.Context, entryID string) {
	entry, err := l.db.ReviewEntryByID(ctx, entryID)
	if err != nil {
		return
	}
	if entry.Status != reviewPending && entry.Status != reviewAutoApplied {
		return
	}
	if entry.Origin != reviewOriginUpload && entry.Origin != reviewOriginAcquire {
		return
	}
	recipients := l.reviewRecipients(ctx, entry.UploadedBy)
	if entry.Status == reviewPending {
		// Outbound only: notifyReview keeps the inbox's one row.
		l.Integrations.DeliverNotification(ctx, "review-ready", "Ready for review",
			l.reviewReadyBody(ctx, &entry), "", recipients)
		return
	}
	// Best* rather than the entry's own tags: an applied entry names what
	// it was identified *as*, which is what landed in the library.
	var payload reviewPayload
	if err := json.Unmarshal([]byte(entry.Payload), &payload); err != nil {
		l.log.Warn("decoding an applied entry", "entry", entry.ID, "err", err)
	}
	l.announceImport(ctx, &entry, recipients, entryWhat(entry.BestArtist, entry.BestTitle, entry.TrackCount)+
		" was identified and added to the library.", len(payload.Warnings))
}

// announceImport files an import nobody decided in each recipient's one
// row of them, read for the account that sent it in: it did what it was
// asked. One that could not do undone things is that account's unread row
// of its own, saying how many.
func (l *Ingest) announceImport(ctx context.Context, entry *wdb.ReviewEntry, recipients []string, body string, undone int) {
	recipients = distinctIDs(recipients)
	fold := recipients
	if undone > 0 {
		short := " 1 thing could not be done, and its review entry says what."
		if undone > 1 {
			short = fmt.Sprintf(" %d things could not be done, and its review entry says what.", undone)
		}
		l.Integrations.EmitNotificationFor(ctx, "import-completed", "Import finished", body+short, entry.ID, []string{entry.UploadedBy})
		fold = slices.DeleteFunc(slices.Clone(recipients), func(uid string) bool { return uid == entry.UploadedBy })
	}
	l.Integrations.EmitNotificationFor(ctx, "import-completed", "Import finished", body, entry.ID, fold,
		NotifyKey("import-completed"), NotifyReadFor(entry.UploadedBy))
	for _, uid := range recipients {
		l.emitUserEvent(ctx, uid, eventImportCompleted, entry.ID)
	}
}

// entryWhat names an entry for a notification body.
func entryWhat(artist, title string, tracks int) string {
	if title == "" {
		return fmt.Sprintf("%d files", tracks)
	}
	if artist != "" {
		return artist + ": " + title
	}
	return title
}

// openReviewEntry stores a pending entry and, unless the submission
// declined identification, queues it for the identify worker. A
// declined entry opens with no candidates and identification never
// started: the queue stays the audit trail and one decision imports
// the files with the tags they arrived with.
func (l *Ingest) openReviewEntry(ctx context.Context, e wdb.ReviewEntry, payload reviewPayload, identify bool) (string, error) {
	return l.openLinkedReviewEntry(ctx, e, payload, identify, nil)
}

// openLinkedReviewEntry is openReviewEntry that links the staged uploads
// to the entry in the transaction that stores and queues it.
func (l *Ingest) openLinkedReviewEntry(ctx context.Context, e wdb.ReviewEntry, payload reviewPayload, identify bool, uploadIDs []string) (string, error) {
	if e.ID == "" {
		e.ID = newReviewID()
	}
	payload.IdentifyDeclined = !identify
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", &Error{Kind: KindInternal, Err: err}
	}
	e.Status = reviewPending
	e.Identifying = identify
	e.Payload = string(raw)
	e.TrackCount = len(payload.Tracks)
	e.CreatedAtNS = time.Now().UnixNano()
	// Stored ahead of the row that names it, unless the opener reads it
	// after (a pending reference).
	if e.ArtRef != artRefPending {
		e.ArtRef = l.openingArtRef(ctx, &e, payload.Tracks)
	}
	if err := l.db.InsertReviewEntryLinked(ctx, e, uploadIDs); err != nil {
		l.dropRendition(e.ID)
		return "", &Error{Kind: KindInternal, Err: err}
	}
	if identify {
		l.matchWakeup()
	}
	// Only when a person is actually being awaited. An entry that
	// declined identification is on its way to importing itself with the
	// tags it arrived with, so a bell saying "the review queue changed"
	// asks somebody to look at a queue they have nothing to do in -
	// which is what an as-is upload used to ring. If that import stalls,
	// importDeclinedEntry rings then, when it is true.
	//
	// The scan origin is excluded for a different reason: batching, not
	// relevance. A scan that discovers a library opens thousands of
	// entries, and one event per entry per administrator is a flood that
	// arrives faster than the pacer behind it can spend. The sweeper
	// raises one marker per pass instead, once it knows how many it
	// opened.
	if identify && e.Origin != reviewOriginScan {
		l.notifyReview(ctx, e.ID, e.UploadedBy, e.Origin, reviewNoJoin)
	}
	return e.ID, nil
}

// resolveAcceptBest picks a submission's accept-best choice the way
// resolveIdentify does, the account default being off.
func (l *Ingest) resolveAcceptBest(ctx context.Context, userID string, asked *bool) bool {
	if asked != nil {
		return *asked
	}
	return l.Identity.PrefsForUser(ctx, userID).AcceptBestMatch
}

// resolveIdentify picks a submission's identification choice: what it
// asked for, or the account's own default when it asked for nothing.
// Resolved once, when the submission is accepted, so a preference
// changed while bytes are still moving does not move what is moving.
func (l *Ingest) resolveIdentify(ctx context.Context, userID string, asked *bool) bool {
	if asked != nil {
		return *asked
	}
	return !l.Identity.PrefsForUser(ctx, userID).IdentifyOptOut
}

// importDeclinedEntry files a declined submission as-is, as the button
// would; an import that refuses leaves it pending for a person. Called
// after the caller links its upload rows, which settling keys on.
//
// The review marker is raised here and only here, on the three paths
// that leave the entry pending. Two notification layers meet in this
// function and they are easy to mistake for each other: notifyReview
// fans a user-stream marker, which is the in-app bell, while
// notifyReviewReady and notifyImported go to the external provider
// system. The stall paths already sent the external one and never rang
// the bell; the success path rang the bell for a queue with nothing in
// it. Both are now the other way round.
func (l *Ingest) importDeclinedEntry(ctx context.Context, entryID string) {
	// Another change to the entry goes first, and the import once it lets
	// go, finding the entry decided if that was a decision. Owed before
	// the second try, so a release in between is not missed.
	release, ok := l.claimEntry(entryID)
	if !ok {
		l.heldOff.Store(entryID, struct{}{})
		if release, ok = l.claimEntry(entryID); !ok {
			return
		}
		l.heldOff.Delete(entryID)
	}
	defer release()
	entry, err := l.db.ReviewEntryByID(ctx, entryID)
	if err != nil {
		l.log.Warn("reading a declined entry to import", "entry", entryID, "err", err)
		return
	}
	if entry.Status != reviewPending || entry.Kind != reviewKindImport {
		return
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(entry.Payload), &payload); err != nil {
		l.log.Warn("decoding a declined entry", "entry", entryID, "err", err)
		return
	}
	if payload.WaitingApply != "" {
		l.applyWaitingEntry(ctx, &entry, &payload)
		return
	}
	// A stalled entry waits for a person's decision, not another try.
	if !payload.IdentifyDeclined || payload.ImportStalled {
		return
	}
	if payload.WaitingForCatalog {
		l.markWaiting(ctx, &entry, &payload, false)
	}

	// Declining is a statement about metadata, not consent to a second
	// copy - and importing is one-way, so the duplicate warning would
	// stop being actionable.
	if l.entryHasFlaggedDuplicate(ctx, entryID) {
		l.log.Info("a declined submission waits for review: it duplicates something", "entry", entryID)
		// Its tracks carry the duplicate.
		l.importStalled(ctx, &entry, "")
		return
	}

	// The same gate the decision surface applies: a library nothing may
	// be written to leaves the entry pending rather than half-importing.
	bareLib := ""
	if prefix, pid, ok := parseAPIPID(entry.LibraryPID); ok && prefix == PrefixLibrary {
		bareLib = string(pid)
	}
	readers := l.decisionReadersOf(ctx, nil, &entry)
	if err := l.Settings.CheckWritable(ctx, bareLib); err != nil {
		l.log.Info("a declined submission waits for review", "entry", entryID, "err", err)
		l.importStalled(ctx, &entry, l.applyFailedWords(readers.uploader, err))
		return
	}

	warnings, err := l.importEntryFiles(ctx, readers, &entry, &payload)
	if KindOf(err) == KindCatalogBusy {
		// Another job holds the catalog: the import goes again when it
		// frees, as it would have gone on arrival.
		l.log.Info("a declined submission waits for the catalog", "entry", entryID)
		l.markWaiting(ctx, &entry, &payload, true)
		l.waitingForCatalog.Store(entryID, struct{}{})
		return
	}
	if err != nil {
		l.log.Warn("a declined submission could not import; it waits for review",
			"entry", entryID, "err", err)
		l.importStalled(ctx, &entry, l.applyFailedWords(readers.uploader, err))
		return
	}
	// A field edit takes no file-mutation scope, so the catalog wait the
	// import retries on never refuses it, so nothing here waits for it.
	single, failed := l.defaultSingleAlbum(ctx, &entry, &payload, readers)
	l.keepWarnings(entryID, &payload, slices.Concat(warnings, single, failed))
	entry.Payload = marshalJSON(payload)
	entry.Status = reviewAsIs
	entry.DecidedAtNS = time.Now().UnixNano()
	// The uploader decided it, at submission time. Naming them rather
	// than leaving it blank keeps "who did this" answerable, and blank
	// is what an auto-apply uses.
	entry.DecidedBy = entry.UploadedBy
	if err := l.db.UpdateReviewEntry(ctx, entry); err != nil {
		l.log.Warn("marking a declined submission imported", "entry", entryID, "err", err)
		return
	}
	l.notifyImported(ctx, &entry)
}

// importStalled records that a declined entry's import could not land,
// which is when it starts waiting for a person, and says so. why is the
// reason as its uploader may read it, "" where the entry shows it already.
// The entry is read again, since an import that failed part-way recorded
// what landed; held, the copy the caller has, stands in when that read
// fails.
func (l *Ingest) importStalled(ctx context.Context, held *wdb.ReviewEntry, why string) {
	entry := *held
	if fresh, err := l.db.ReviewEntryByID(ctx, held.ID); err != nil {
		l.log.Warn("reading a stalled declined submission", "entry", held.ID, "err", err)
	} else {
		entry = fresh
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(entry.Payload), &payload); err != nil {
		l.log.Warn("decoding a stalled declined submission", "entry", entry.ID, "err", err)
	} else if !payload.ImportStalled {
		payload.ImportStalled, payload.ApplyFailed = true, why
		entry.Payload = marshalJSON(payload)
		if err := l.db.UpdateReviewEntry(ctx, entry); err != nil {
			// Unflagged, it counts nowhere until the next start takes it up.
			l.log.Error("recording a declined submission's stall", "entry", entry.ID, "err", err)
		}
	}
	l.notifyReviewReady(ctx, &entry)
	l.notifyReview(ctx, entry.ID, entry.UploadedBy, entry.Origin, reviewMayJoin)
}

// settleStranded takes up the declined entries an earlier process opened
// and stopped before importing. An upload's entry waits for a person:
// importing it is not sound, since the duplicate guard and settling read
// the upload rows a caller links after opening the entry, and a stop can
// fall before or between those links. A download's entry is opened with
// its links in one transaction, so it is imported as its submitter chose:
// by its task's next run while one is owed, else here.
func (l *Ingest) settleStranded(ctx context.Context) {
	ids, err := l.db.ReviewEntriesDeclinedInFlight(ctx, l.openedNS, toolTaskMaxAttempts)
	if err != nil {
		l.log.Warn("listing declined submissions a stop left", "err", err)
		return
	}
	var acquired []string
	for _, id := range ids {
		release, ok := l.claimEntry(id)
		if !ok {
			continue
		}
		entry, err := l.db.ReviewEntryByID(ctx, id)
		var payload reviewPayload
		if err == nil && entry.Status == reviewPending &&
			json.Unmarshal([]byte(entry.Payload), &payload) == nil && payload.IdentifyDeclined &&
			!payload.ImportStalled && !payload.WaitingForCatalog && payload.WaitingApply == "" {
			if entry.Origin == reviewOriginAcquire {
				l.log.Info("importing a declined download a stop left", "entry", id)
				acquired = append(acquired, id)
			} else {
				l.log.Info("a declined submission a stop left waits for review", "entry", id)
				l.importStalled(ctx, &entry, "the server stopped before it was imported")
			}
		}
		release()
	}
	l.importLater(acquired)
}

// markWaiting records on a declined entry whether it waits for the
// catalog, so a restart finds the wait an earlier process owed.
func (l *Ingest) markWaiting(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload, waiting bool) {
	payload.WaitingForCatalog = waiting
	entry.Payload = marshalJSON(*payload)
	if err := l.db.UpdateReviewEntry(ctx, *entry); err != nil {
		l.log.Warn("recording a declined submission's wait for the catalog", "entry", entry.ID, "err", err)
	}
}

// retryWaitingImports imports again the declined submissions a busy
// catalog held back. One still held waits for the next try.
func (l *Ingest) retryWaitingImports() {
	var ids []string
	l.waitingForCatalog.Range(func(k, _ any) bool {
		ids = append(ids, k.(string))
		l.waitingForCatalog.Delete(k)
		return true
	})
	l.importLater(ids)
}

// loadWaitingImports takes up the waits for the catalog an earlier
// process left on declined entries, and the imports it left before they
// ran.
func (l *Ingest) loadWaitingImports(ctx context.Context) {
	ids, err := l.db.ReviewEntriesWaitingForCatalog(ctx)
	if err != nil {
		l.log.Warn("listing declined submissions waiting for the catalog", "err", err)
		return
	}
	for _, id := range ids {
		l.waitingForCatalog.Store(id, struct{}{})
	}
	l.settleStranded(ctx)
}

// waitingImports reports whether a declined submission waits for the
// catalog.
func (l *Ingest) waitingImports() bool {
	waiting := false
	l.waitingForCatalog.Range(func(any, any) bool {
		waiting = true
		return false
	})
	return waiting
}

// importLater imports declined submissions again off the caller.
func (l *Ingest) importLater(ids []string) {
	if len(ids) == 0 {
		return
	}
	l.workers.GoOnce(l.procCtx, "declined-imports", func(ctx context.Context) error {
		for _, id := range ids {
			l.importDeclinedEntry(ctx, id)
		}
		return nil
	})
}

// entryHasFlaggedDuplicate reports whether any session behind an entry
// arrived carrying a duplicate warning.
func (l *Ingest) entryHasFlaggedDuplicate(ctx context.Context, entryID string) bool {
	rows, err := l.db.ListUploadsByReviewEntry(ctx, entryID)
	if err != nil {
		// Unreadable is treated as flagged: stopping for a person is
		// the recoverable outcome, importing twice is not.
		l.log.Warn("checking a declined entry for duplicates", "entry", entryID, "err", err)
		return true
	}
	for _, r := range rows {
		if r.DuplicatePID != "" {
			return true
		}
	}
	return false
}

// notifyReviewReady tells the administrators' and the uploader's
// delivery targets that an entry is waiting for a decision, and how much
// of it already landed; notifyReview keeps the inbox's one row.
func (l *Ingest) notifyReviewReady(ctx context.Context, entry *wdb.ReviewEntry) {
	l.Integrations.DeliverNotification(ctx, "review-ready", "Ready for review",
		l.reviewReadyBody(ctx, entry), "", l.reviewRecipients(ctx, entry.UploadedBy))
}

// reviewReadyBody says why one entry waits for a decision: identification
// finished or gave up, or a declined import could not land on its own,
// and how much of it did.
func (l *Ingest) reviewReadyBody(ctx context.Context, entry *wdb.ReviewEntry) string {
	what := entryWhat(entry.Artist, entry.Title, entry.TrackCount)
	if entry.IdentifyFailure == wdb.IdentifyExhausted {
		return what + " could not be identified because the lookup services did not answer. " +
			"A new search can be started from the review queue."
	}
	var payload reviewPayload
	if json.Unmarshal([]byte(entry.Payload), &payload) != nil || !payload.IdentifyDeclined {
		return what + " finished identification and waits for a decision."
	}
	landed := l.landedTracks(ctx, &payload)
	if landed == 0 {
		return what + " could not be imported on its own and waits for a decision."
	}
	verb, rest := "were", "the rest wait"
	if landed == 1 {
		verb = "was"
	}
	if len(payload.Tracks)-landed == 1 {
		rest = "the other waits"
	}
	return fmt.Sprintf("%s: %d of its %d files %s added to the library; %s for a decision.",
		what, landed, len(payload.Tracks), verb, rest)
}

// notifyImported announces files that reached the library with no
// decision asked for: added with the tags they arrived with where they
// made new items, and saying so of those that joined items the library
// already had, of those it already held where they would go, which
// added nothing, and of those that brought back deleted items, joined or
// taken back, which the import writes nothing to.
func (l *Ingest) notifyImported(ctx context.Context, entry *wdb.ReviewEntry) {
	what := entryWhat(entry.Artist, entry.Title, entry.TrackCount)
	body := what + " was added to the library with the tags it arrived with."
	var payload reviewPayload
	if json.Unmarshal([]byte(entry.Payload), &payload) == nil {
		held, joined, revived := 0, 0, 0
		for _, doc := range payload.Tracks {
			switch {
			case doc.Held:
				held++
			case doc.Revived:
				revived++
			case doc.Joined:
				joined++
			}
		}
		switch n := len(payload.Tracks); {
		case held > 0 && held == n:
			body = what + " was already in the library, so nothing was added."
		case joined > 0 && joined == n:
			body = what + " was already in the library and was added to what it holds, which keeps its details."
		case revived == 1 && n == 1:
			body = what + " brought back an item whose file was gone, which keeps its details."
		case revived > 1 && revived == n:
			body = what + " brought back items whose files were gone, which keep their details."
		default:
			if n > 0 && held+joined+revived == n {
				// None of its files made a new item.
				body = what + " added no new item to the library."
			}
			body += filesAlready(joined, " and was added to what it holds", " and were added to what it holds")
			body += filesAlready(held, ", so nothing was added for it", ", so nothing was added for them")
			switch {
			case revived == 1:
				body += " One of its files brought back an item whose file was gone, which keeps its details."
			case revived > 1:
				body += fmt.Sprintf(" %d of its files brought back items whose files were gone, which keep their details.", revived)
			}
		}
	}
	l.announceImport(ctx, entry, l.reviewRecipients(ctx, entry.UploadedBy), body, len(payload.Warnings))
}

// filesAlready is the sentence for n of an entry's files the library
// already had, closed by what came of the one or of the many.
func filesAlready(n int, one, many string) string {
	switch {
	case n == 1:
		return " One of its files was already in the library" + one + "."
	case n > 1:
		return fmt.Sprintf(" %d of its files were already in the library%s.", n, many)
	}
	return ""
}

// reviewRecipients is every administrator plus the entry's uploader.
func (l *Ingest) reviewRecipients(ctx context.Context, uploadedBy string) []string {
	recipients := []string{}
	if admins, err := l.db.EnabledAdminIDs(ctx); err == nil {
		recipients = append(recipients, admins...)
	} else {
		l.log.Warn("listing admins for a review notification", "err", err)
	}
	if uploadedBy != "" {
		recipients = append(recipients, uploadedBy)
	}
	return recipients
}

// matchWake is the identify worker's lossy wakeup hint; the ticker is
// the backstop.
func (l *Ingest) matchWakeup() {
	select {
	case l.matchWake <- struct{}{}:
	default:
	}
}

// MatchWakeups exposes the identify worker's wakeup channel to main.
func (l *Ingest) MatchWakeups() <-chan struct{} { return l.matchWake }

// RematchItem rebuilds the album unit containing an item and opens a
// fresh review entry for it. The unit is the item's album siblings;
// an item with no album is a unit of one.
func (l *Ingest) RematchItem(ctx context.Context, uc *UserCtx, apiItemPID string) (string, error) {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiItemPID)
	if err != nil {
		return "", err
	}
	if it.Kind != model.KindTrack {
		return "", errInvalid("matching covers music tracks; podcasts and audiobooks identify through their own pipelines")
	}
	unit, err := l.albumUnit(ctx, it)
	if err != nil {
		return "", err
	}
	libraryPID := string(it.LibraryPID)
	entry := wdb.ReviewEntry{
		Kind:       reviewKindMatch,
		MediaType:  mediaTypeForKind(it.Kind),
		Origin:     reviewOriginRematch,
		LibraryPID: libraryPID,
		Title:      firstNonEmpty(it.Album, it.Title),
		Artist:     firstNonEmpty(it.AlbumArtist, it.Artist),
	}
	if !uc.Admin {
		// The entry is the asker's to open and decide, so it holds only
		// the tracks their uploads brought in: an approval must not edit
		// album siblings they may not curate.
		entry.UploadedBy = uc.ID
		if unit, err = l.ownedTracks(ctx, uc, unit); err != nil {
			return "", err
		}
	}
	// A rematch is a request to identify; there is nothing else it does.
	return l.openReviewEntry(ctx, entry, reviewPayload{Tracks: unit}, true)
}

// ownedTracks keeps the docs whose items the caller's uploads brought in.
func (l *Ingest) ownedTracks(ctx context.Context, uc *UserCtx, unit []reviewTrackDoc) ([]reviewTrackDoc, error) {
	kept := unit[:0:0]
	for _, doc := range unit {
		owns, err := l.db.UploadOwnsItem(ctx, uc.ID, doc.PID)
		if err != nil {
			return nil, &Error{Kind: KindInternal, Err: err}
		}
		if owns {
			kept = append(kept, doc)
		}
	}
	return kept, nil
}

// albumUnit gathers an item's album siblings as review track docs. It
// fetches every track sharing the album title and lets the engine's
// own clustering pick the unit the seed belongs to, which is what
// keeps a compilation together and two same-named albums by different
// artists apart (the store's album_artist column is empty for files
// tagged with per-track artists only, so filtering on it would lose
// siblings).
func (l *Ingest) albumUnit(ctx context.Context, it *model.ItemView) ([]reviewTrackDoc, error) {
	items := []*model.ItemView{it}
	if it.Album != "" {
		b := query.New(query.EntityTracks).Where("album", query.OpIs, it.Album)
		page, err := l.lib.QueryPage(ctx, b.Build(), read.Cursor(""), 1000, false, "")
		if err != nil {
			return nil, classify(err)
		}
		if len(page.Items) > 0 {
			byPID := make(map[string]*model.ItemView, len(page.Items))
			tracks := make([]match.Track, 0, len(page.Items))
			for _, sib := range page.Items {
				byPID[string(sib.PID)] = sib
				doc := itemTrackDoc(sib)
				tracks = append(tracks, match.Track{
					PID: doc.PID, Path: doc.Path, Tags: doc.Tags,
					DurationSec: float64(doc.DurationMS) / 1000,
				})
			}
			for _, unit := range match.Cluster(tracks) {
				holdsSeed := false
				for _, t := range unit.Tracks {
					if t.PID == string(it.PID) {
						holdsSeed = true
						break
					}
				}
				if holdsSeed {
					items = items[:0]
					for _, t := range unit.Tracks {
						items = append(items, byPID[t.PID])
					}
					break
				}
			}
		}
	}
	docs := make([]reviewTrackDoc, 0, len(items))
	for _, sib := range items {
		docs = append(docs, itemTrackDoc(sib))
	}
	return docs, nil
}

// itemTrackDoc renders a catalog item as a stored review track.
func itemTrackDoc(it *model.ItemView) reviewTrackDoc {
	return reviewTrackDoc{
		PID:        string(it.PID),
		Path:       it.DisplayPath,
		Title:      it.Title,
		Artist:     it.Artist,
		TrackNo:    it.TrackNo,
		DiscNo:     it.DiscNo,
		DurationMS: it.DurationMS,
		Tags:       itemTags(it),
	}
}

// itemTags rebuilds the engine's tag map from an item view.
func itemTags(it *model.ItemView) map[string]string {
	tags := map[string]string{}
	set := func(k, v string) {
		if v != "" {
			tags[k] = v
		}
	}
	set("TITLE", it.Title)
	set("ARTIST", it.Artist)
	set("ALBUM", it.Album)
	set("ALBUMARTIST", it.AlbumArtist)
	if it.TrackNo > 0 {
		tags["TRACKNUMBER"] = strconv.Itoa(it.TrackNo)
	}
	if it.DiscNo > 0 {
		tags["DISCNUMBER"] = strconv.Itoa(it.DiscNo)
	}
	if it.Year > 0 {
		tags["DATE"] = strconv.Itoa(it.Year)
	}
	if it.Compilation {
		tags["COMPILATION"] = "1"
	}
	return tags
}

// matchTracks converts stored track docs to engine input, computing
// fingerprints for real files when the fingerprint binary is present.
// A track carved from a rip has none, whatever its entry stored: the
// file's opening audio is another track's.
func (l *Ingest) matchTracks(ctx context.Context, docs []reviewTrackDoc) ([]match.Track, error) {
	carved, err := l.carvedTracks(ctx, docs)
	if err != nil {
		return nil, err
	}
	out := make([]match.Track, 0, len(docs))
	for _, d := range docs {
		t := match.Track{
			PID:         d.PID,
			Path:        d.Path,
			Tags:        d.Tags,
			DurationSec: float64(d.DurationMS) / 1000,
			Fingerprint: d.Fingerprint,
		}
		if t.Tags == nil {
			t.Tags = map[string]string{}
		}
		if carved[d.PID] {
			t.Fingerprint = ""
		} else if t.Fingerprint == "" && filepath.IsAbs(d.Path) {
			t.Fingerprint, _, _ = l.fingerprintFile(ctx, d.Path, time.Duration(d.DurationMS)*time.Millisecond)
		}
		out = append(out, t)
	}
	return out, nil
}

// carvedTracks is which of docs' catalog items are cut from a shared rip,
// by pid.
func (l *Ingest) carvedTracks(ctx context.Context, docs []reviewTrackDoc) (map[string]bool, error) {
	var pids []model.PID
	for _, d := range docs {
		if d.PID != "" {
			pids = append(pids, model.PID(d.PID))
		}
	}
	if len(pids) == 0 {
		return nil, nil
	}
	views, err := l.lib.GetMany(ctx, pids)
	if err != nil {
		return nil, classify(err)
	}
	carved := map[string]bool{}
	for _, it := range views {
		if it.Virtual {
			carved[string(it.PID)] = true
		}
	}
	return carved, nil
}

// markUploadDates flags an acquired file's DATE as its upload's: beside an
// album the tag pass leaves a release date or none (an Art Track's stated
// date, never the upload year it dates a Music card's album by), so a date
// beside no album is the downloader's.
func markUploadDates(tracks []match.Track) {
	for i := range tracks {
		tracks[i].UploadDated = tracks[i].Tags["ALBUM"] == ""
	}
}

// LibraryMatchingMode reads a library's matching mode (default auto).
// The key is the bare catalog pid; a prefixed API pid is normalized so
// both the handler (prefixed) and the pipeline (bare) read one truth.
func (l *Ingest) LibraryMatchingMode(ctx context.Context, libraryPID string) string {
	if prefix, bare, ok := parseAPIPID(libraryPID); ok && prefix == PrefixLibrary {
		libraryPID = string(bare)
	}
	mode, err := l.db.SettingGet(ctx, "matching:"+libraryPID)
	if err != nil || mode == "" {
		return matchingAuto
	}
	return mode
}

// LibrarySinglesAutoApply reads whether a library lets confident
// one-file units apply themselves (default off: a lone track picking
// among near-tied releases is a wrong-release risk a person accepts
// deliberately). Stored as "true"/absent like the read-only flag; the
// key normalization matches LibraryMatchingMode.
func (l *Ingest) LibrarySinglesAutoApply(ctx context.Context, libraryPID string) bool {
	if prefix, bare, ok := parseAPIPID(libraryPID); ok && prefix == PrefixLibrary {
		libraryPID = string(bare)
	}
	v, err := l.db.SettingGet(ctx, "matching-singles:"+libraryPID)
	return err == nil && v == "true"
}

// singlesAutoApplyFor resolves the singles switch for one entry, read
// from its matchingLibrary. With no single library deciding it is on
// only where every library the entry could land in has it on: honoring
// one library's opt-in would auto-apply under a grant nobody made for
// the others.
func (l *Ingest) singlesAutoApplyFor(ctx context.Context, entry *wdb.ReviewEntry) bool {
	if pid := l.matchingLibrary(ctx, entry); pid != "" {
		return l.LibrarySinglesAutoApply(ctx, pid)
	}
	libs := l.destinationLibraries(ctx, entry)
	for _, pid := range libs {
		if !l.LibrarySinglesAutoApply(ctx, string(pid)) {
			return false
		}
	}
	return len(libs) > 0
}

// matchingLibrary is the library whose matching behavior governs an
// entry: the one it targets, or, for an upload or acquisition that named
// none, the one library that could hold the entry's media - the
// unambiguous destination on the common single-library server. Empty
// when there is no such library.
func (l *Ingest) matchingLibrary(ctx context.Context, entry *wdb.ReviewEntry) string {
	if entry.LibraryPID != "" {
		return entry.LibraryPID
	}
	if libs := l.destinationLibraries(ctx, entry); len(libs) == 1 {
		return string(libs[0])
	}
	return ""
}

// matchingModeFor is the matching mode governing an entry: its
// matchingLibrary's, or, with several libraries an untargeted entry
// could land in, the strictest mode among them that still identifies:
// review where any is, off only where all are, so a download is neither
// applied unseen under a library that asked to review nor identified for
// libraries that all declined it.
func (l *Ingest) matchingModeFor(ctx context.Context, entry *wdb.ReviewEntry) string {
	if pid := l.matchingLibrary(ctx, entry); pid != "" {
		return l.LibraryMatchingMode(ctx, pid)
	}
	libs := l.destinationLibraries(ctx, entry)
	if len(libs) == 0 {
		return l.LibraryMatchingMode(ctx, "")
	}
	mode := matchingOff
	for _, pid := range libs {
		switch l.LibraryMatchingMode(ctx, string(pid)) {
		case matchingReview:
			return matchingReview
		case matchingOff:
		default:
			mode = matchingAuto
		}
	}
	return mode
}

// destinationLibraries is every library an entry naming none could land
// in: the destination picker's set, minus visibility. Non-podcast,
// accepts the kind, and writable. Writability matters because the picker
// offers only writable libraries, so a server with one writable music
// root and one read-only one shows no picker, sends no pid, and would
// otherwise count two candidates for an ambiguity the uploader was never
// given a way to resolve. Visibility is left out because it is per-user
// and this is not: an entry reaches here after its uploader is gone from
// the request.
func (l *Ingest) destinationLibraries(ctx context.Context, entry *wdb.ReviewEntry) []model.PID {
	kind, ok := kindForMediaType(entry.MediaType)
	if !ok {
		return nil
	}
	libs, err := l.lib.Libraries(ctx)
	if err != nil {
		return nil
	}
	var out []model.PID
	for _, lib := range libs {
		if lib.Mode == model.ModePodcast {
			continue
		}
		if lib.Media != "" && !lib.Media.Accepts(kind) {
			continue
		}
		if l.Settings.CheckWritable(ctx, string(lib.PID)) != nil {
			continue
		}
		out = append(out, lib.PID)
	}
	return out
}

// LibraryMatching is a library's matching behavior for the API.
type LibraryMatching struct {
	Mode             string
	SinglesAutoApply bool
}

// LibraryMatchingFor reads a library's matching behavior for the API,
// validating that the library exists first so an unknown or malformed
// pid answers not-found rather than a fabricated default. The pipeline
// reads the mode through LibraryMatchingMode, which never errors.
func (l *Ingest) LibraryMatchingFor(ctx context.Context, uc *UserCtx, apiLibraryPID string) (LibraryMatching, error) {
	if !uc.Admin {
		return LibraryMatching{}, &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	prefix, pid, ok := parseAPIPID(apiLibraryPID)
	if !ok || prefix != PrefixLibrary {
		return LibraryMatching{}, errNotFound("no such library")
	}
	if _, err := l.Roots.libraryByPID(ctx, pid); err != nil {
		return LibraryMatching{}, err
	}
	return LibraryMatching{
		Mode:             l.LibraryMatchingMode(ctx, string(pid)),
		SinglesAutoApply: l.LibrarySinglesAutoApply(ctx, string(pid)),
	}, nil
}

// SetLibraryMatching stores a library's matching behavior whole: the
// PUT is a full replace, so both fields land on every write.
func (l *Ingest) SetLibraryMatching(ctx context.Context, uc *UserCtx, apiLibraryPID string, matching LibraryMatching) error {
	if !uc.Admin {
		return &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	switch matching.Mode {
	case matchingAuto, matchingReview, matchingOff:
	default:
		return errInvalid("unknown matching mode")
	}
	prefix, pid, ok := parseAPIPID(apiLibraryPID)
	if !ok || prefix != PrefixLibrary {
		return errNotFound("no such library")
	}
	lib, err := l.Roots.libraryByPID(ctx, pid)
	if err != nil {
		return err
	}
	if lib.Mode == model.ModePodcast {
		return errInvalid("a podcast library takes no matching behavior; its episodes come from their feeds")
	}
	// Singles first, deliberately: the flag is inert unless the mode is
	// auto, so if the second write fails (or a drain lands between
	// them) every intermediate state behaves like one the caller asked
	// for. Mode-first could flip an as-is library to auto and stop.
	if matching.SinglesAutoApply {
		if err := l.db.SettingSet(ctx, "matching-singles:"+string(pid), "true", time.Now().UnixNano()); err != nil {
			return &Error{Kind: KindInternal, Err: err}
		}
	} else if err := l.db.SettingDelete(ctx, "matching-singles:"+string(pid)); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	if err := l.db.SettingSet(ctx, "matching:"+string(pid), matching.Mode, time.Now().UnixNano()); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	l.Audit.Record(ctx, uc, "library.matching", l.Settings.libraryAuditTarget(ctx, apiLibraryPID, pid),
		map[string]any{"mode": matching.Mode, "singlesAutoApply": matching.SinglesAutoApply})
	return nil
}

// The identify queue's bounds. A job holds its lease past its deadline,
// so a run cut at the deadline is never leased twice.
const (
	identifyLease       = 10 * time.Minute
	identifyJobTimeout  = 5 * time.Minute
	maxIdentifyAttempts = 5
)

// Where an identifying entry's job stands, as its DTO says.
const (
	identifyQueued   = "queued"
	identifyRunning  = "running"
	identifyRetrying = "retrying"
)

// DrainMatchQueue runs one identify job; true means it did work. The
// lease charges the attempt, the lookups run under the job's deadline,
// and the result write and the queue writes recording the outcome run
// under ctx.
func (l *Ingest) DrainMatchQueue(ctx context.Context) bool {
	if l.library.Maintenance() {
		return false
	}
	now := time.Now()
	l.exhaustMatches(ctx, now)
	row, err := l.db.LeaseMatch(ctx, now.UnixNano(), int64(identifyLease), maxIdentifyAttempts)
	if err != nil {
		if !errors.Is(err, wdb.ErrNotFound) {
			l.log.Warn("leasing match work", "err", err)
		}
		return false
	}
	entry, err := l.db.ReviewEntryByID(ctx, row.EntryID)
	if err != nil {
		// The entry vanished; nothing to identify.
		_ = l.db.CompleteMatch(ctx, row.ID)
		return true
	}
	if entry.Status != reviewPending || !entry.Identifying {
		_ = l.db.CompleteMatch(ctx, row.ID)
		return true
	}
	l.markReview(ctx, &entry)
	// The deadline starts with the lookups, after the files' fingerprints
	// (each fpcalc run bounded on its own), and the lease is taken afresh
	// then to cover them. The lease outlasts the deadline, so the result
	// write after lookups the deadline cut still holds it.
	var jobCtx context.Context
	cancel := func() {}
	defer func() { cancel() }()
	startLookups := func() context.Context {
		start := time.Now()
		if err := l.db.RenewMatchLease(ctx, row.ID, start.Add(identifyLease).UnixNano()); err != nil {
			l.log.Warn("renewing an identify lease", "entry", entry.ID, "err", err)
		}
		jobCtx, cancel = context.WithTimeout(ctx, cmp.Or(l.identifyJobBound, identifyJobTimeout))
		return jobCtx
	}
	n, err := l.identifyEntry(ctx, &entry, startLookups, row.Attempts >= maxIdentifyAttempts)
	ended := func(outcome string, args ...any) {
		l.log.Info("identify job ended", append([]any{"entry", entry.ID, "attempt", row.Attempts,
			"ms", time.Since(now).Milliseconds(), "outcome", outcome}, args...)...)
	}
	switch {
	case err == nil:
		ended("identified", "candidates", n)
		if l.identifiedHook != nil {
			l.identifiedHook(entry.ID)
		}
		if err := l.db.CompleteMatch(ctx, row.ID); err != nil {
			l.log.Warn("completing match work", "entry", entry.ID, "err", err)
		}
	case errors.Is(err, errIdentifyStale):
		// One statement, so the job is never briefly absent: an
		// entry marked identifying with nothing queued never
		// recovers.
		if rerr := l.db.RearmMatch(ctx, row.ID); rerr != nil {
			l.log.Warn("rearming a stale match", "entry", entry.ID, "err", rerr)
		}
		ended("rearmed as stale")
		l.markReview(ctx, &entry)
	default:
		retry := time.Now().Add(backoffFor(row.Attempts)).UnixNano()
		held, ferr := l.db.FailMatch(ctx, row.ID, row.Attempts, err.Error(), retry)
		if ferr != nil {
			l.log.Warn("recording match failure", "entry", entry.ID, "err", ferr)
		}
		outcome := "failed"
		if ctx.Err() == nil && jobCtx != nil && errors.Is(jobCtx.Err(), context.DeadlineExceeded) {
			outcome = "timed out"
		}
		ended(outcome, "err", err)
		if held && row.Attempts >= maxIdentifyAttempts {
			// The last attempt: closed now rather than read as retrying.
			l.exhaustMatches(ctx, time.Now())
		} else {
			// Retrying, or queued again by a search typed during the run.
			l.markReview(ctx, &entry)
		}
	}
	return true
}

// ReleaseMatchLeases releases every identify job's lease, as the match
// worker starts: a lease standing then is a run a stop, a crash or a
// panic cut, which would otherwise read running and wait out the lease.
// The cut attempt stays charged.
func (l *Ingest) ReleaseMatchLeases(ctx context.Context) {
	if err := l.db.ReleaseMatchLeases(ctx); err != nil {
		l.log.Warn("releasing identify leases", "err", err)
	}
}

// backoffFor is how long a job waits after its n-th failed attempt:
// 1, 2, 4, 8 minutes, capped.
func backoffFor(n int) time.Duration {
	return min(time.Minute<<max(n-1, 0), 30*time.Minute)
}

// exhaustMatches drops the jobs out of attempts and closes their entries
// with no candidates, then tells their screens and announces the end.
func (l *Ingest) exhaustMatches(ctx context.Context, now time.Time) {
	closed, err := l.db.ExhaustMatches(ctx, now.UnixNano(), maxIdentifyAttempts)
	if err != nil {
		l.log.Warn("closing exhausted identifications", "err", err)
		return
	}
	for _, m := range closed {
		l.log.Info("identification exhausted", "entry", m.EntryID, "outcome", wdb.IdentifyExhausted, "err", m.LastError)
		l.notifyReview(ctx, m.EntryID, m.UploadedBy, m.Origin, reviewMayJoin)
		l.notifyIdentified(ctx, m.EntryID)
	}
}

// markReview sends the entry's review marker to its recipients, and
// nothing to the inbox: its identify job moved, which no count reads.
// Only for an entry somebody sent in or asked to rematch and waits on;
// a scan's is marked when it ends.
func (l *Ingest) markReview(ctx context.Context, e *wdb.ReviewEntry) {
	if !slices.Contains(reviewMarkedOrigins, e.Origin) {
		return
	}
	for _, id := range distinctIDs(l.reviewRecipients(ctx, e.UploadedBy)) {
		l.emitUserEvent(ctx, id, eventReview, e.ID)
	}
}

// identifyEntry runs the engine for one entry and applies the
// confident outcome when the library's mode allows it. The files'
// fingerprints are read under ctx, and stored before the lookups so a
// failed attempt's retry reuses them. startLookups then answers the
// context of the job's deadline, which only the engine runs under: the
// gate reads and the result write after it run under ctx, so a last
// attempt the deadline cut still stores what it found. They stay inside
// the lease, which startLookups renewed for longer than the deadline. A
// gather a failed lookup left incomplete fails the attempt so the job
// retries, unless last says it is the final one, which stores what was
// found for a person. It answers how many candidates it stored.
func (l *Ingest) identifyEntry(ctx context.Context, entry *wdb.ReviewEntry, startLookups func() context.Context, last bool) (int, error) {
	var payload reviewPayload
	if err := json.Unmarshal([]byte(entry.Payload), &payload); err != nil {
		return 0, fmt.Errorf("decoding payload: %w", err)
	}
	// An entry naming no library is governed by where it would land, so a
	// destination set to off is not identified through an upload.
	mode := l.matchingModeFor(ctx, entry)
	if l.engine == nil || mode == matchingOff || entry.MediaType != "music" {
		entry.Identifying = false
		// Out of the matcher's reach, so out of its waiting apply's too.
		dropped := dropApplyWait(&payload)
		if dropped || payload.AcceptBestWithheld != "" {
			payload.AcceptBestWithheld = ""
			entry.Payload = marshalJSON(payload)
		}
		if err := l.db.UpdateReviewEntry(ctx, *entry); err != nil {
			return 0, err
		}
		if dropped {
			l.waitingForCatalog.Delete(entry.ID)
		}
		l.notifyReview(ctx, entry.ID, entry.UploadedBy, entry.Origin, reviewMayJoin)
		l.notifyIdentified(ctx, entry.ID)
		return 0, nil
	}

	// The row as it was leased. The writes below are conditional on it,
	// so a decision or a re-identify landing mid-run is not overwritten
	// by this one.
	wasPayload := entry.Payload
	tracks, err := l.matchTracks(ctx, payload.Tracks)
	if err != nil {
		return 0, err
	}
	printed := false
	for i := range tracks {
		printed = printed || payload.Tracks[i].Fingerprint != tracks[i].Fingerprint
		payload.Tracks[i].Fingerprint = tracks[i].Fingerprint
	}
	// Stored before the lookups, so a retry after a failed attempt runs
	// no fpcalc for these files.
	if printed {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, err
		}
		wrote, err := l.db.SwapReviewPayload(ctx, entry.ID, wasPayload, string(raw))
		switch {
		case err != nil:
			l.log.Warn("storing an entry's fingerprints", "entry", entry.ID, "err", err)
		case !wrote:
			return 0, errIdentifyStale
		default:
			wasPayload = string(raw)
			entry.Payload = wasPayload
		}
	}
	jobCtx := startLookups()
	if entry.Origin == reviewOriginAcquire {
		markUploadDates(tracks)
	}
	applyQueryOverride(tracks, payload.Override)
	units := match.Cluster(tracks)
	unit := match.Unit{Tracks: tracks}
	if len(units) == 1 {
		unit = units[0]
	}
	proposal, err := l.engine.Identify(jobCtx, unit)
	if err != nil {
		return 0, fmt.Errorf("identifying: %w", err)
	}
	if err := proposal.Incomplete(); err != nil {
		if !last {
			return 0, fmt.Errorf("identifying: a lookup failed beside the candidates found: %w", err)
		}
		l.log.Info("identify gather incomplete on the last attempt, stored for review", "entry", entry.ID, "err", err)
	}

	// The cluster may have reordered tracks; map pairings back to the
	// payload's track order by PID-or-path identity.
	indexOf := make(map[string]int, len(payload.Tracks))
	for i, d := range payload.Tracks {
		indexOf[d.PID+"\x00"+d.Path] = i
	}
	payload.Candidates = payload.Candidates[:0]
	for i := range proposal.Candidates {
		payload.Candidates = append(payload.Candidates, candidateDoc(&proposal.Candidates[i], unit, indexOf))
	}
	entry.Identifying = false
	// Cleared first: a re-run that finds nothing must not leave the
	// previous best advertised, which Approve would then reach for.
	entry.BestMBID, entry.BestTitle, entry.BestArtist = "", "", ""
	entry.BestYear, entry.BestSimilarity = 0, 0
	if best := proposal.Best(); best != nil {
		entry.BestMBID = best.Release.MBID
		entry.BestTitle = best.Release.Title
		entry.BestArtist = best.Release.Artist
		entry.BestYear = best.Release.Year
		entry.BestSimilarity = best.Similarity() * 100
	}

	// Decided before the write, so a withheld reason lands with the
	// candidates.
	autoApply := payload.Override == nil && proposal.Decision == match.DecisionAutoApply && mode == matchingAuto
	// A one-file unit auto-applies only where the library opted in: a
	// lone track picking among near-tied releases is a wrong-release
	// risk, so the default queues every single for a person even when
	// the engine is confident. Checked last so the setting is only read
	// when it would decide anything.
	singlesOff := autoApply && len(unit.Tracks) == 1 && !l.singlesAutoApplyFor(ctx, entry)
	autoApply = autoApply && !singlesOff
	// The submission's own ask to take its best match goes past the
	// singles switch and mode review; never past a typed search, a
	// duplicate, or mode off (which returned above).
	asking := payload.AcceptBest && payload.Override == nil
	// A unit duplicating the library waits for a person: what to do with
	// a second copy is theirs to say, and importing is one-way.
	duplicate := (autoApply || asking) && l.entryHasFlaggedDuplicate(ctx, entry.ID)
	acceptMBID := ""
	payload.AcceptBestWithheld = ""
	// This run decides afresh what to apply.
	dropped := dropApplyWait(&payload)
	if asking && !autoApply && !duplicate {
		best, verdict := proposal.JudgeBest(l.engine.Config())
		if verdict == match.BestAcceptable {
			acceptMBID = best.Release.MBID
		} else {
			payload.AcceptBestWithheld = verdict.String()
		}
	}
	acceptBest := acceptMBID != ""
	autoApply = autoApply && !duplicate
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	// Conditional on the row this run was handed: the entry stays
	// editable while the engine works, so a full-row write would undo a
	// decision or drop a typed search. A miss re-arms instead.
	entry.Payload = string(raw)
	wrote, err := l.db.UpdateIdentifyResult(ctx, *entry, wasPayload)
	if err != nil {
		return 0, err
	}
	if !wrote {
		return 0, errIdentifyStale
	}
	if dropped {
		l.waitingForCatalog.Delete(entry.ID)
	}

	// Never on the reviewer's own guess: an override is what the scorer
	// measures, so the distance collapses and a locked auto-apply would
	// write the guess into the catalog unseen.
	if payload.Override != nil && (proposal.Decision == match.DecisionAutoApply || payload.AcceptBest) {
		l.log.Info("auto-apply withheld: the query was typed by a reviewer", "entry", entry.ID)
	}
	if singlesOff && !acceptBest {
		l.log.Info("auto-apply withheld: singles auto-apply is off for the destination library", "entry", entry.ID)
	}
	if duplicate {
		l.log.Info("auto-apply withheld: the unit duplicates something the library holds", "entry", entry.ID)
	}
	if payload.AcceptBestWithheld != "" {
		l.log.Info("accept-best withheld", "entry", entry.ID, "reason", payload.AcceptBestWithheld)
	}
	switch {
	case autoApply:
		l.autoApplyEntry(ctx, entry, &payload, entry.BestMBID, false)
	case acceptBest:
		l.autoApplyEntry(ctx, entry, &payload, acceptMBID, true)
	}
	// A day-old miss this run names is asked again, and the cover worker
	// looks at what it named.
	l.coversNamed(entry.ID, payload.Candidates)
	l.notifyReview(ctx, entry.ID, entry.UploadedBy, entry.Origin, reviewMayJoin)
	l.notifyIdentified(ctx, entry.ID)
	return len(payload.Candidates), nil
}

// autoApplyEntry applies an identification's confident candidate mbid,
// unless a person decided the entry meanwhile or is deciding it now.
// asked says the submission asked for it rather than the matcher's own
// threshold deciding, which keeps it out of calibration.
func (l *Ingest) autoApplyEntry(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload, mbid string, asked bool) {
	release, ok := l.claimEntry(entry.ID)
	if !ok {
		l.log.Info("auto-apply withheld: the entry is being decided", "entry", entry.ID)
		return
	}
	defer release()
	// The row as it stands, not the copy identification ran on: a failed
	// decision may have saved another medium since, which this run's
	// copy would import against and then write back.
	fresh, err := l.db.ReviewEntryByID(ctx, entry.ID)
	if err != nil || fresh.Status != reviewPending || fresh.Payload != entry.Payload {
		l.log.Info("auto-apply withheld: the entry changed since it was identified", "entry", entry.ID)
		return
	}
	if fresh.MediaType != entry.MediaType || fresh.MediaType != "music" {
		l.log.Info("auto-apply withheld: the entry is no longer music", "entry", entry.ID, "medium", fresh.MediaType)
		return
	}
	l.applyClaimed(ctx, &fresh, payload, mbid, asked)
}

// applyClaimed applies mbid to a claimed pending entry for the matcher or
// the submission's ask. One that meets another job holding the catalog
// waits for it, as a declined import does (importDeclinedEntry takes it
// up again); any other failure leaves the entry for a person, saying why,
// its evidence stored either way.
func (l *Ingest) applyClaimed(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload, mbid string, asked bool) {
	was := entry.AcceptedBest
	entry.AcceptedBest = asked
	readers := l.decisionReadersOf(ctx, nil, entry)
	_, err := l.applyEntry(ctx, entry, payload, mbid, readers, true)
	switch {
	case KindOf(err) == KindCatalogBusy:
		l.log.Info("auto-apply waits for the catalog", "entry", entry.ID)
		entry.AcceptedBest = was
		payload.WaitingApply, payload.WaitingAsked = mbid, asked
		payload.WaitingDigest = payload.waitDigest()
		l.markWaiting(ctx, entry, payload, true)
		l.waitingForCatalog.Store(entry.ID, struct{}{})
	case err != nil:
		l.log.Warn("auto apply failed; leaving entry for review", "entry", entry.ID, "err", err)
		l.noteApplyFailed(ctx, entry, readers.uploader, err)
	}
}

// applyWaitingEntry takes up on a claimed entry the auto-apply a busy
// catalog held back, if the entry and its library still stand as the
// apply left them.
func (l *Ingest) applyWaitingEntry(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload) {
	mbid, asked, digest := payload.WaitingApply, payload.WaitingAsked, payload.WaitingDigest
	dropApplyWait(payload)
	l.markWaiting(ctx, entry, payload, false)
	if why := l.applyWaitStale(ctx, entry, payload, mbid, asked, digest); why != "" {
		l.log.Info("auto-apply withheld: "+why, "entry", entry.ID)
		l.notifyReview(ctx, entry.ID, entry.UploadedBy, entry.Origin, reviewMayJoin)
		return
	}
	l.applyClaimed(ctx, entry, payload, mbid, asked)
	l.notifyReview(ctx, entry.ID, entry.UploadedBy, entry.Origin, reviewMayJoin)
	if entry.Status == reviewAutoApplied {
		l.notifyIdentified(ctx, entry.ID)
	}
}

// applyWaitStale says why a waiting apply of mbid no longer stands, ""
// when it does: the identification's own gates, read again.
func (l *Ingest) applyWaitStale(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload, mbid string, asked bool, digest string) string {
	stored := false
	for _, c := range payload.Candidates {
		stored = stored || c.MBID == mbid
	}
	switch {
	case entry.Identifying || payload.Override != nil || digest == "" || payload.waitDigest() != digest || !stored:
		return "the entry changed since the apply began to wait"
	case entry.MediaType != "music":
		return "the entry is no longer music"
	}
	mode := l.matchingModeFor(ctx, entry)
	switch {
	case l.engine == nil || mode == matchingOff:
		return "matching is off for the destination library"
	case !asked && mode != matchingAuto:
		return "the destination library no longer auto-applies"
	case !asked && len(payload.Tracks) == 1 && !l.singlesAutoApplyFor(ctx, entry):
		return "singles auto-apply is off for the destination library"
	case l.entryHasFlaggedDuplicate(ctx, entry.ID):
		return "the unit duplicates something the library holds"
	}
	return ""
}

// dropApplyWait clears an auto-apply's wait for the catalog off a payload,
// reporting whether it had one. The in-memory mark goes only once the
// drop is written, so a failed write leaves the wait standing in both.
func dropApplyWait(payload *reviewPayload) bool {
	if payload.WaitingApply == "" {
		return false
	}
	payload.WaitingForCatalog, payload.WaitingApply, payload.WaitingAsked, payload.WaitingDigest = false, "", false, ""
	return true
}

// writeDroppedWait drops e's apply wait and writes the drop at once,
// ahead of a person's change: one failing after it leaves no wait a
// restart could take up.
func (l *Ingest) writeDroppedWait(ctx context.Context, e *wdb.ReviewEntry, payload *reviewPayload) error {
	if !dropApplyWait(payload) {
		return nil
	}
	e.Payload = marshalJSON(*payload)
	if err := l.db.UpdateReviewEntry(ctx, *e); err != nil {
		return err
	}
	l.waitingForCatalog.Delete(e.ID)
	return nil
}

// writeBackWarnings words the files a committed batch could not write,
// those reader may see (every one for an administrator, or with no
// reader). err is a failure after the commit, which the batch still
// stands through.
func (l *Ingest) writeBackWarnings(ctx context.Context, reader *UserCtx, res *waxbin.BatchEditResult, err error) []string {
	var out []string
	if res != nil {
		for _, wbe := range res.WriteBackErrors {
			for _, f := range wbe.Failures {
				if l.mayReadFailure(ctx, reader, f) {
					out = append(out, l.writeBackWarning(reader, f))
				}
			}
		}
	}
	if err != nil {
		out = append(out, "tags not written: "+l.failureWordsTo(reader, err.Error()))
	}
	sort.Strings(out)
	return out
}

// errIdentifyStale says the entry was decided or re-queried while the
// engine worked, so the drain re-arms rather than failing the job.
var errIdentifyStale = errors.New("the entry changed while it was being identified")

// applyQueryOverride carries typed values two ways: a complete Query
// for the recording search, and unit-level tags for the album search
// and scoring. The half nobody typed is derived here, the title as it
// is judged, so the search still knows which recording the file names.
// Per-track ARTIST and TITLE are left alone - scoring pairs on both -
// and the maps are copied, since the payload is re-marshalled after
// the run.
func applyQueryOverride(tracks []match.Track, o *reviewOverride) {
	if o == nil || o.empty() {
		return
	}
	single := len(tracks) == 1
	for i := range tracks {
		derivedArtist, derivedTitle := match.DerivedQuery(tracks[i])
		if _, judged, ok := match.SuggestedQuery(tracks[i]); ok {
			derivedTitle = judged
		}
		tags := make(map[string]string, len(tracks[i].Tags)+2)
		maps.Copy(tags, tracks[i].Tags)
		if o.Artist != "" {
			tags["ALBUMARTIST"] = o.Artist
		}
		if o.Album != "" {
			tags["ALBUM"] = o.Album
		}
		if o.Title != "" && single {
			tags["TITLE"] = o.Title
		}
		tracks[i].Tags = tags
		tracks[i].Query = &match.TrackQuery{
			Artist: firstNonEmpty(o.Artist, derivedArtist),
			Title:  firstNonEmpty(titleFor(o.Title, single), derivedTitle),
		}
	}
}

// titleFor drops a typed track title on a unit of several files, where
// it names none of them in particular.
func titleFor(typed string, single bool) string {
	if !single {
		return ""
	}
	return typed
}

// candidateDoc flattens a scored match for storage, remapping track
// indexes from the clustered unit back to payload order.
func candidateDoc(m *match.Match, unit match.Unit, indexOf map[string]int) reviewCandidateDoc {
	doc := reviewCandidateDoc{
		MBID:             m.Release.MBID,
		ReleaseGroupMBID: m.Release.ReleaseGroupMBID,
		Title:            m.Release.Title,
		Artist:           m.Release.Artist,
		Year:             m.Release.Year,
		MediaCount:       m.Release.Media,
		TrackCount:       len(m.Release.Tracks),
		Country:          m.Release.Country,
		Label:            m.Release.Label,
		CatalogNumber:    m.Release.CatalogNumber,
		Compilation:      m.Release.Compilation,
		Disambiguation:   m.Release.Disambiguation,
		Status:           m.Release.Status,
		Format:           m.Release.Format,
		Credits:          creditDocs(m.Release.Credits),
		Front:            m.Release.Front,
		SimilarityPct:    m.Similarity() * 100,
	}
	remap := func(unitIdx int) int {
		t := unit.Tracks[unitIdx]
		if i, ok := indexOf[t.PID+"\x00"+t.Path]; ok {
			return i
		}
		return unitIdx
	}
	for _, c := range m.Components {
		doc.Components = append(doc.Components, reviewComponentDoc{Name: c.Name, Distance: c.Distance, Weight: c.Weight})
	}
	for _, p := range m.Pairings {
		rt := m.Release.Tracks[p.ReleaseIndex]
		doc.Pairings = append(doc.Pairings, reviewPairingDoc{
			TrackIndex:    remap(p.TrackIndex),
			Position:      rt.Position,
			Disc:          rt.Disc,
			Title:         rt.Title,
			Artist:        rt.Artist,
			DurationMS:    int64(rt.DurationSec * 1000),
			RecordingMBID: rt.RecordingMBID,
			Distance:      p.Distance,
			Credits:       creditDocs(rt.Credits),
		})
	}
	for _, j := range m.MissingIndexes {
		doc.MissingTitles = append(doc.MissingTitles, m.Release.Tracks[j].Title)
	}
	for _, i := range m.ExtraIndexes {
		doc.ExtraIndexes = append(doc.ExtraIndexes, remap(i))
	}
	return doc
}

// creditDocs stores artist credits, nil for none.
func creditDocs(credits []match.ArtistCredit) []reviewCreditDoc {
	var out []reviewCreditDoc
	for _, c := range credits {
		out = append(out, reviewCreditDoc{Name: c.Name, MBID: c.MBID})
	}
	return out
}

// applyEntry applies one candidate's metadata to the unit. For import
// entries the staged file enters the library first. Returns non-fatal
// warnings, which the entry keeps; the entry is decided on return.
func (l *Ingest) applyEntry(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload, candidateMBID string, readers decisionReaders, auto bool) ([]decisionWarning, error) {
	var cand *reviewCandidateDoc
	for i := range payload.Candidates {
		if payload.Candidates[i].MBID == candidateMBID {
			cand = &payload.Candidates[i]
			break
		}
	}
	if cand == nil {
		return nil, errInvalid("no such candidate on this entry")
	}

	var warnings []decisionWarning
	// Once the files landed, a stop records them with the medium they
	// landed as, as a finished apply does, so a retry sees what is there.
	stop := func(err error) ([]decisionWarning, error) { return warnings, err }
	if entry.Kind == reviewKindImport {
		w, err := l.importEntryFiles(ctx, readers, entry, payload)
		warnings = append(warnings, w...)
		if err != nil {
			return warnings, err
		}
		stop = func(err error) ([]decisionWarning, error) {
			l.persistDecideProgress(ctx, entry, payload)
			return warnings, err
		}
	}

	// A retry keeps what an earlier attempt replaced, where it stands.
	snapshot := l.retrySnapshot(ctx, entry)
	// One edit per item, first-seen order. EditItemsFields rejects a duplicate
	// pid, so if two pairings resolve to the same file the last one wins, the
	// same outcome the old per-item last-write-wins loop produced.
	editByPID := make(map[model.PID]map[string]string, len(cand.Pairings))
	before := make(map[model.PID]*model.ItemView, len(cand.Pairings))
	trackCredits := make(map[model.PID][]reviewCreditDoc, len(cand.Pairings))
	// The tracks whose artists are written as MusicBrainz's stated list.
	lists := map[model.PID][]string{}
	var order []model.PID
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
		edits := map[string]string{
			"album":        cand.Title,
			"album_artist": cand.Artist,
			"track_no":     strconv.Itoa(p.Position),
			"title":        p.Title,
		}
		if p.Title == "" {
			delete(edits, "title")
		}
		if cand.Year > 0 {
			edits["year"] = strconv.Itoa(cand.Year)
		}
		if p.Disc > 0 {
			edits["disc_no"] = strconv.Itoa(p.Disc)
		}
		if isUUID(p.RecordingMBID) {
			// The store validates mbid as a UUID; a malformed id from a
			// provider is dropped rather than sinking the whole apply.
			edits["mbid"] = p.RecordingMBID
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
		delete(lists, pid)
		if list := statedArtists(joined, credits); writes && list != nil {
			lists[pid] = list
		} else if writes {
			edits["artist"] = joined
		}
		if cand.Compilation {
			edits["compilation"] = "true"
		}
		if _, seen := editByPID[pid]; !seen {
			order = append(order, pid)
		}
		editByPID[pid] = edits
		before[pid] = it
		trackCredits[pid] = p.Credits
	}
	// The revert restores, and unlocks, exactly what the apply names: a
	// field it leaves alone keeps its value and any lock someone set, and
	// a compilation flag it sets is reached, which scans and enrichment
	// would otherwise refuse to change.
	for _, pid := range order {
		it, edits := before[pid], editByPID[pid]
		l.noteLocks(ctx, &snapshot, pid)
		// The fields the apply may change, as they were: the item's own
		// recording id included.
		was := applyFields(it)
		for f, v := range edits {
			snapshot.record(string(pid), f, was[f], v)
		}
		// A prior id keeps its attribution, for a revert that restores it
		// to the catalog alone, unless an earlier attempt's before-value
		// stands.
		_, kept := snapshot.Recordings[string(pid)]
		if _, ok := edits[recordingIDField]; ok && it.MBID != "" && !kept && snapshot.Items[string(pid)][recordingIDField] == it.MBID {
			if a, ok := l.recordingAttribution(ctx, pid); ok {
				if snapshot.Recordings == nil {
					snapshot.Recordings = map[string]reviewAttribution{}
				}
				snapshot.Recordings[string(pid)] = a
			}
		}
	}
	// An item's artists as they stood go with the fields where the field
	// restore alone would not give them back: where it credited several,
	// or where the apply writes a list. The artists it credits, as album
	// artist too, are kept apart from the ones the apply brings in.
	for _, pid := range order {
		if artists, err := l.creditedArtists(ctx, before[pid]); err == nil {
			snapshot.recordCredited(string(pid), artists, l.artistIDAttrs(ctx, artists))
		}
		value, field := editByPID[pid]["artist"]
		wrote, listed := lists[pid]
		if !field && !listed {
			continue
		}
		st, err := l.artistsState(ctx, pid)
		if err != nil {
			continue
		}
		st.Display = before[pid].Artist
		if !listed {
			wrote = identity.SplitPerformerCredit(value)
		}
		// An earlier attempt's record takes this attempt's list.
		_, earlier := snapshot.Artists[string(pid)]
		if listed || earlier || len(st.Names) > 1 {
			snapshot.recordArtists(string(pid), st, wrote)
		}
	}
	// An item marked unofficial that is matched to a catalogue release is
	// that release's again, unless the release is a bootleg itself (its
	// status as MusicBrainz names it, "Bootleg"). A candidate identified
	// before releases carried their status leaves the mark. Its state
	// before is recorded with the fields.
	var unmark []model.PID
	if cand.Status != "" && !strings.EqualFold(cand.Status, releaseStatusBootleg) {
		for _, pid := range order {
			if st, err := l.tagState(ctx, pid, releaseStatusKey); err == nil && marksUnofficial(st.Values) {
				snapshot.recordTag(string(pid), releaseStatusKey, st, nil)
				unmark = append(unmark, pid)
			}
		}
	}

	// Apply the whole unit in one atomic catalog batch, so a mid-unit failure
	// rolls the lot back instead of leaving earlier tracks edited under a
	// returned error. The files are written once the batch commits; a file
	// that cannot take its tags leaves the apply standing and is named in
	// the warnings.
	if len(order) > 0 {
		batch := make([]model.ItemFieldEdit, 0, len(order))
		for _, pid := range order {
			batch = append(batch, model.ItemFieldEdit{ItemPID: pid, Fields: editByPID[pid]})
		}
		// Stamped, not left to default to a user edit: the values are
		// MusicBrainz's, and a reviewer approving them is not the same
		// as a reviewer typing them. Without this the metadata editor
		// shows every approved field as "you", which is both wrong and
		// the reason nobody can tell an approval from a hand edit.
		//
		// The files take what the catalog takes where their library
		// allows; the catalog refuses the others file by file, which the
		// warnings name and the health rule lists. A recording id another
		// track holds, or that an earlier track of the unit takes, stays in
		// the catalog (splitHeldRecordingIDs).
		edit := l.lib.EditItemsFields
		if l.editFieldsHook != nil {
			edit = l.editFieldsHook
		}
		opts := waxbin.EditOptions{
			Lock: model.LockOn, Force: true, WriteBack: l.unitWritable(ctx, order),
			Source: model.SourceEnrichment, Provider: reviewMatchProvider,
		}
		var held []model.ItemFieldEdit
		if opts.WriteBack {
			var err error
			if batch, held, err = splitHeldRecordingIDs(ctx, l.lib, batch); err != nil {
				return stop(classify(err))
			}
		}
		if err := l.recordApplying(ctx, entry, snapshot); err != nil {
			return stop(&Error{Kind: KindInternal, Err: err})
		}
		// Recorded, an item it took back is this decision's to write and
		// to revert, a stop after this included.
		l.releaseTakenBack(context.WithoutCancel(ctx), entry.ID, takenBack(payload, snapshot))
		res, err := edit(ctx, batch, opts)
		if err != nil && (res == nil || len(res.Edited) == 0) {
			return stop(classify(err))
		}
		warnings = append(warnings, readers.words(func(reader *UserCtx) []string {
			return l.writeBackWarnings(ctx, reader, res, err)
		})...)
		if len(held) > 0 {
			catalog := opts
			catalog.WriteBack = false
			if _, err := l.lib.EditItemsFields(context.WithoutCancel(ctx), held, catalog); err != nil {
				warnings = append(warnings, readers.word(func(reader *UserCtx) string {
					return "recording ids not recorded: " + l.failureWordsTo(reader, err.Error())
				}))
			} else {
				for _, e := range held {
					warnings = append(warnings, everyones(filepath.Base(string(before[e.ItemPID].Path))+": "+heldRecordingWords))
				}
			}
		}
		// Before the artist ids are planned, so each artist of a
		// collaboration is its own entity by then.
		if len(lists) > 0 {
			w, err := l.writeArtistLists(ctx, order, lists, opts.WriteBack, readers)
			if err != nil {
				return stop(err)
			}
			for _, msg := range w {
				if !slices.Contains(warnings, msg) {
					warnings = append(warnings, msg)
				}
			}
		}
		for _, pid := range unmark {
			w, err := l.tagWarnings(ctx, readers, l.setReleaseStatus(ctx, pid, false, opts.WriteBack))
			warnings = append(warnings, w...)
			if err != nil {
				snapshot.dropTag(string(pid), releaseStatusKey)
				warnings = append(warnings, l.errorWarning(readers, filepath.Base(string(before[pid].Path))+": still marked unofficial: ", err))
			}
		}
		// A total a new number past it cleared is the apply's doing too.
		for _, pid := range order {
			now, err := l.lib.Get(ctx, pid)
			if err != nil {
				continue
			}
			was := before[pid]
			if now.TrackTotal != was.TrackTotal {
				snapshot.record(string(pid), "track_total", zeroableInt(was.TrackTotal), zeroableInt(now.TrackTotal))
			}
			if now.DiscTotal != was.DiscTotal {
				snapshot.record(string(pid), "disc_total", zeroableInt(was.DiscTotal), zeroableInt(now.DiscTotal))
			}
		}
		// The release and artist ids and fronts this apply replaces are
		// recorded before any is written, as the fields were. The items'
		// artists are the approved ones once the batch committed.
		ids := l.planReleaseIdentity(ctx, cand, order, &snapshot)
		ids = append(ids, l.planArtistIdentity(ctx, cand, trackCredits, order, &snapshot)...)
		// The cover store keeps an auto-apply's covers as background
		// writes, which never evict what pending entries show.
		artCtx := ctx
		if auto {
			artCtx = withAutoApply(ctx)
		}
		covers, w := l.planApprovalArt(artCtx, entry.ID, cand, order, before, &snapshot)
		for _, s := range w {
			warnings = append(warnings, everyones(s))
		}
		if err := l.recordApplying(ctx, entry, snapshot); err != nil {
			l.dropUnrecordedCovers(covers)
			return stop(&Error{Kind: KindInternal, Err: err})
		}
		warnings = append(warnings, l.writeReleaseIdentity(ctx, ids, order, &snapshot, readers)...)
		warnings = append(warnings, l.writeApprovalArt(ctx, covers, order, &snapshot, readers)...)
	}

	// Applied: nothing is left in progress for a retry to weigh.
	snapshot.Applying = nil
	rawSnap, err := json.Marshal(snapshot)
	if err != nil {
		return stop(&Error{Kind: KindInternal, Err: err})
	}
	l.keepWarnings(entry.ID, payload, warnings)
	rawPayload, err := json.Marshal(*payload)
	if err != nil {
		return stop(&Error{Kind: KindInternal, Err: err})
	}
	entry.Payload = string(rawPayload)
	entry.Snapshot = string(rawSnap)
	entry.AppliedMBID = cand.MBID
	entry.Auto = auto
	status, by := reviewApplied, ""
	if auto {
		status = reviewAutoApplied
	}
	if readers.decider != nil {
		by = readers.decider.ID
	}
	markDecided(entry, status, by)
	entry.BestMBID = cand.MBID
	entry.BestTitle = cand.Title
	entry.BestArtist = cand.Artist
	entry.BestYear = cand.Year
	entry.BestSimilarity = cand.SimilarityPct
	err = nil
	if l.appliedWriteHook != nil {
		err = l.appliedWriteHook()
	}
	if err == nil {
		err = l.db.UpdateReviewEntry(ctx, *entry)
	}
	if err != nil {
		return warnings, &Error{Kind: KindInternal, Err: err}
	}
	return warnings, nil
}

// writeArtistLists writes the approved tracks' artists as the lists
// MusicBrainz credits, in one catalog batch, attributed to the match and
// locked as the approval's fields are, and into the files where writeBack
// says (a repeated ARTIST). It answers the files the write could not
// reach.
func (l *Ingest) writeArtistLists(ctx context.Context, order []model.PID, lists map[model.PID][]string, writeBack bool, readers decisionReaders) ([]decisionWarning, error) {
	edits := make([]model.ItemCreditEdit, 0, len(lists))
	for _, pid := range order {
		if list, ok := lists[pid]; ok {
			edits = append(edits, model.ItemCreditEdit{ItemPID: pid, Role: model.RoleArtist, Names: list})
		}
	}
	res, err := l.lib.SetCreditsBatch(ctx, edits, waxbin.CreditEditOptions{
		WriteBack: writeBack, Lock: model.LockOn, Force: true,
		Source: model.SourceEnrichment, Provider: reviewMatchProvider,
	})
	if err != nil {
		return nil, classify(err)
	}
	return readers.words(func(reader *UserCtx) []string {
		return l.writeBackWarnings(ctx, reader, &waxbin.BatchEditResult{WriteBackErrors: res.WriteBackErrors}, nil)
	}), nil
}

// revertEntry restores the snapshot a decision took, an approval's or
// that of an as-is or unofficial decision that wrote the suggested name
// or the unofficial mark: it unlocks the fields the decision locked, puts
// the tags it set back as they were, and the release ids and fronts an
// approval replaced. An acquired music track left with no album then
// gets the single's album an unmatched download is given, so the tracks
// read as a plain as-is decision would have left them.
func (l *Ingest) revertEntry(ctx context.Context, entry *wdb.ReviewEntry, decidedBy string) error {
	switch entry.Status {
	case reviewApplied, reviewAutoApplied, reviewUnofficial, reviewAsIs:
	default:
		return &Error{Kind: KindConflict, Msg: "only an approval, an unofficial decision or one that filed the suggested name reverts, and only a skipped entry reopens"}
	}
	var snap reviewSnapshot
	if entry.Snapshot == "" || json.Unmarshal([]byte(entry.Snapshot), &snap) != nil || !snap.restorable() {
		return &Error{Kind: KindConflict, Msg: "the entry carries no snapshot to restore"}
	}
	if err := l.restoreSnapshot(ctx, entry.ID, snap); err != nil {
		return err
	}
	// A reverted download is unmatched again: it gets the album an
	// unmatched one is given.
	var payload reviewPayload
	if err := json.Unmarshal([]byte(entry.Payload), &payload); err == nil {
		if acquiredMusic(entry) {
			single, failed := l.defaultSingleAlbum(ctx, entry, &payload, decisionReaders{one: true})
			for _, w := range saidWords(append(single, failed...)).Warnings {
				l.log.Warn("giving a reverted download its single's album", "entry", entry.ID, "warning", w)
			}
		}
		payload.Warnings = nil
		entry.Payload = marshalJSON(payload)
	}
	entry.Status = reviewReverted
	entry.DecidedAtNS = time.Now().UnixNano()
	entry.DecidedBy = decidedBy
	if err := l.db.UpdateReviewEntry(ctx, *entry); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	l.dropKeptCovers(entry.ID)
	l.notifyReview(ctx, entry.ID, entry.UploadedBy, entry.Origin, reviewNoJoin)
	return nil
}

// undoFailedApply takes back what a decision that failed part way wrote
// on a still-pending entry, before the entry is decided otherwise: only
// where the catalog still holds what that attempt wrote, so a person's
// edit since stands. An entry with nothing standing is left as it is.
func (l *Ingest) undoFailedApply(ctx context.Context, entry *wdb.ReviewEntry) error {
	if entry.Snapshot == "" {
		return nil
	}
	snap := l.retrySnapshot(ctx, entry)
	if snap.restorable() || len(snap.Entities) > 0 || len(snap.Covers) > 0 {
		if err := l.restoreSnapshot(ctx, entry.ID, snap); err != nil {
			return err
		}
	}
	if err := l.db.SetPendingSnapshot(ctx, entry.ID, ""); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	entry.Snapshot = ""
	l.dropKeptCovers(entry.ID)
	return nil
}

// restoreSnapshot puts back what a decision replaced, as its snapshot
// recorded it, and unlocks the fields the decision locked, those locked
// before it locked again, then the custom tags it set, the release ids
// and fronts an approval replaced, and the ids of the artists the items
// credit again that the decision's rename took off.
func (l *Ingest) restoreSnapshot(ctx context.Context, entryID string, snap reviewSnapshot) error {
	pids := make([]model.PID, 0, len(snap.Items))
	add := func(pid string) {
		if !slices.Contains(pids, model.PID(pid)) {
			pids = append(pids, model.PID(pid))
		}
	}
	for pid := range snap.Items {
		add(pid)
	}
	for pid := range snap.Covers {
		add(pid)
	}
	for pid := range snap.Tags {
		add(pid)
	}
	for pid := range snap.Artists {
		add(pid)
	}
	batch := make([]model.ItemFieldEdit, 0, len(snap.Items))
	for pid, fields := range snap.Items {
		// Artists the item read from one string go back through the field
		// as that string, a stated list ("A, B") through the credit list
		// instead, below.
		if doc, ok := snap.Artists[pid]; ok {
			fields = maps.Clone(fields)
			delete(fields, "artist")
			if doc.byField() {
				fields["artist"] = doc.Display
			}
		}
		if len(fields) > 0 {
			batch = append(batch, model.ItemFieldEdit{ItemPID: model.PID(pid), Fields: fields})
		}
	}
	for pid, doc := range snap.Artists {
		if _, ok := snap.Items[pid]; !ok && doc.byField() {
			batch = append(batch, model.ItemFieldEdit{ItemPID: model.PID(pid), Fields: map[string]string{"artist": doc.Display}})
		}
	}
	// One batch for the whole unit, mirroring the apply, and that is
	// load-bearing rather than tidy: the restored fields include the
	// three that key a release, and the rename pre-pass only keeps an
	// album's pid when a batch covers every member. Splitting the unit
	// - to restore each field under the exact attribution it carried,
	// say - would hand the pre-pass partial coverage and fork the album
	// in two.
	//
	// So the whole unit restores as `tag`, which is where these values
	// came from in the overwhelming case: the snapshot is what a scan
	// read off the files, and a scanned field carries no provenance row
	// at all until something edits it. A prior value someone had typed
	// reads as `tag` afterwards, which is the trade - and the better
	// side of it, since the alternative said "you" for every field an
	// approval had taken off a file.
	//
	// Written to the files as the apply was, under the same rule; a file
	// that cannot take its tags leaves the revert standing, and the
	// health rule lists it.
	opts := waxbin.EditOptions{
		Lock: model.LockOff, Force: true, Source: model.SourceTag, WriteBack: l.unitWritable(ctx, pids),
	}
	// A restored recording id kept out of the files (splitHeldRecordingIDs)
	// goes back to the catalog alone, under the attribution it had, and
	// locked, or the next read of the silent file would clear it.
	var held []model.ItemFieldEdit
	if opts.WriteBack {
		var err error
		if batch, held, err = splitHeldRecordingIDs(ctx, l.lib, batch); err != nil {
			return classify(err)
		}
	}
	if len(batch) > 0 {
		res, err := l.lib.EditItemsFields(ctx, batch, opts)
		if err != nil && (res == nil || len(res.Edited) == 0) {
			return classify(err)
		}
		for _, w := range l.writeBackWarnings(ctx, nil, res, err) {
			l.log.Info("reverting a review entry", "entry", entryID, "warning", w)
		}
	}
	// Not reverted until the ids are back: a retry restores them.
	kept := map[string]bool{}
	for _, e := range held {
		o := opts
		o.WriteBack, o.Lock = false, model.LockOn
		kept[string(e.ItemPID)] = true
		if a, ok := snap.Recordings[string(e.ItemPID)]; ok {
			o.Source, o.Provider = a.Source, a.Provider
		}
		if _, err := l.lib.EditItemsFields(context.WithoutCancel(ctx), []model.ItemFieldEdit{e}, o); err != nil {
			return classify(err)
		}
	}
	for pid, fields := range snap.Items {
		names := slices.Collect(maps.Keys(fields))
		if kept[pid] {
			names = slices.DeleteFunc(names, func(n string) bool { return n == recordingIDField })
		}
		// A field locked before the decision is locked again, as it was.
		relock := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return !slices.Contains(snap.Locked[pid], n) })
		names = slices.DeleteFunc(names, func(n string) bool { return slices.Contains(relock, n) })
		if err := l.lib.Unlock(ctx, model.PID(pid), names...); err != nil {
			l.log.Warn("unlocking reverted fields", "item", pid, "err", err)
		}
		if err := l.lib.Lock(ctx, model.PID(pid), relock...); err != nil {
			l.log.Warn("locking reverted fields again", "item", pid, "err", err)
		}
	}
	// The artists an item credited go back as that list where it does not
	// credit them now, locked only if they were, the files taking it as
	// the fields. Where the field gave them back, only its lock is left.
	// An item gone since has nothing to restore.
	for pid, doc := range snap.Artists {
		if now, err := l.artistsState(ctx, model.PID(pid)); err == nil && sameArtists(now.Names, doc.Names) {
			if now.Locked == doc.Locked {
				continue
			}
			if doc.byField() {
				if doc.Locked {
					err = l.lib.Lock(ctx, model.PID(pid), "artist")
				} else {
					err = l.lib.Unlock(ctx, model.PID(pid), "artist", model.CreditField(model.RoleArtist))
				}
				if err != nil && KindOf(classify(err)) != KindNotFound {
					return classify(err)
				}
				continue
			}
		}
		_, _, err := l.lib.SetCredits(ctx, model.PID(pid), model.RoleArtist, doc.Names, waxbin.CreditEditOptions{
			WriteBack: opts.WriteBack, Lock: model.LockOf(doc.Locked), Force: true, Source: model.SourceTag,
		})
		w, err := l.tagWriteBackWarnings(ctx, nil, err)
		for _, msg := range w {
			l.log.Info("reverting a review entry", "entry", entryID, "warning", msg)
		}
		if err != nil && KindOf(err) != KindNotFound {
			return err
		}
	}
	// Each tag goes back as it was, locked only if it was. An item gone
	// since has nothing to restore.
	for pid, tags := range snap.Tags {
		for key, doc := range tags {
			_, err := l.lib.SetItemTags(ctx, model.PID(pid), []model.TagEdit{{Key: key, Values: doc.Values}}, waxbin.TagEditOptions{
				Lock: model.LockOf(doc.Locked), Force: true, Source: model.SourceTag, WriteBack: opts.WriteBack,
			})
			w, err := l.tagWriteBackWarnings(ctx, nil, err)
			for _, msg := range w {
				l.log.Info("reverting a review entry", "entry", entryID, "warning", msg)
			}
			if err != nil && KindOf(err) != KindNotFound {
				return err
			}
		}
	}
	l.revertApprovalExtras(ctx, entryID, snap, pids)
	l.restoreArtistIDs(ctx, &snap)
	return nil
}

// restoreArtistIDs gives each artist the items credited before a decision
// the MusicBrainz id it held then, under the attribution it had, where
// the decision renamed it in place and WaxBin took that id off with the
// old name. Only an artist that still stands, that the restored items
// credit, and that holds no id now takes it, and never over a hand's
// row or a lock. An id another artist holds since stays there.
func (l *Ingest) restoreArtistIDs(ctx context.Context, snap *reviewSnapshot) {
	prior := map[string]string{}
	for _, artists := range snap.Credited {
		for a, id := range artists {
			if id != "" && prior[a] == "" {
				prior[a] = id
			}
		}
	}
	if len(prior) == 0 {
		return
	}
	// Only the items that credited an artist holding an id are read.
	crediting := map[string]bool{}
	for item, artists := range snap.Credited {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(artists)), func(a string) bool { return prior[a] != "" }) {
			continue
		}
		it, err := l.lib.Get(ctx, model.PID(item))
		if err != nil {
			continue
		}
		now, err := l.creditedArtists(ctx, it)
		if err != nil {
			l.log.Warn("restoring a reverted artist id: reading the credits", "item", item, "err", err)
			continue
		}
		for a := range now {
			crediting[a] = true
		}
	}
	for _, a := range slices.Sorted(maps.Keys(prior)) {
		pid := model.PID(a)
		if !crediting[a] {
			continue
		}
		if have, ok := l.entityMBID(ctx, model.MergeArtist, pid); !ok || have != "" {
			continue
		}
		if row := l.entityMBIDRow(ctx, model.MergeArtist, pid); row != nil && (row.Source == model.SourceUser || row.Locked) {
			continue
		}
		attr := snap.CreditedAttr[a]
		src, provider := model.ProvenanceSource(attr.Source), attr.Provider
		if !src.ValidForField() {
			src, provider = model.SourceTag, ""
		}
		_, err := l.lib.EditEntity(ctx, model.MergeArtist, pid, map[string]string{"mbid": prior[a]}, waxbin.EntityEditOptions{
			Source: src, Provider: provider, Lock: model.LockOf(attr.Locked), Force: true,
		})
		switch {
		case err == nil:
		case waxerr.Is(err, waxerr.CodeConflict):
			l.log.Info("restoring a reverted artist id: another artist holds it now, left there", "artist", a)
		default:
			l.log.Warn("restoring a reverted artist id", "artist", a, "err", err)
		}
	}
}

// unitWritable reports whether a decision over a unit writes its files:
// when the server takes writes and any member's library does. A member
// whose library is read-only is then refused by the catalog file by
// file, and a unit with none to write stays catalog-only, owing them.
func (l *Ingest) unitWritable(ctx context.Context, pids []model.PID) bool {
	if l.Settings.CheckWritable(ctx, "") != nil {
		return false
	}
	for _, pid := range pids {
		if it, err := l.lib.Get(ctx, pid); err == nil && l.Settings.checkPathWritable(ctx, string(it.Path)) == nil {
			return true
		}
	}
	return false
}

// isUUID reports the canonical 8-4-4-4-12 hex form.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			hex := (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
			if !hex {
				return false
			}
		}
	}
	return true
}

func zeroableInt(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
