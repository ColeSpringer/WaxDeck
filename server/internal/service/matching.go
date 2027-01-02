package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"
	"github.com/oklog/ulid/v2"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/providers"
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
	// Essence is the file's audio and Dst where it goes in the library, noted
	// before the import moves it, and FilePID its row there once it landed. Rip
	// says it plays the tracks of its cue sheet, which no undo takes back.
	Essence string `json:"essence,omitempty"`
	Dst     string `json:"dst,omitempty"`
	FilePID string `json:"filePid,omitempty"`
	Rip     bool   `json:"rip,omitempty"`
	// Beside is the album the library had that an approval's import laid the
	// file out on, whose names the song takes.
	Beside *albumNames `json:"beside,omitempty"`
	// Delivered is, by key, the tags the file came with that a book's details
	// were written over, "" for none.
	Delivered map[string]string `json:"delivered,omitempty"`
	// Was is the entry's own item the file was until an undo staged it again,
	// which it is once more when it lands.
	Was string `json:"was,omitempty"`
	// Duplicate is the warning the file's upload arrived with, as the
	// reader may see it; filled for the read, never stored.
	Duplicate *DuplicateDTO `json:"-"`
	// Gone says the item the file became has been deleted since; filled for
	// the read, never stored.
	Gone bool `json:"-"`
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
	// TrackTotal, DiscSubtitle and Medium are of the disc the track is on.
	TrackTotal   int      `json:"trackTotal,omitempty"`
	DiscSubtitle string   `json:"discSubtitle,omitempty"`
	Medium       string   `json:"medium,omitempty"`
	ISRCs        []string `json:"isrcs,omitempty"`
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

// reviewCandidateDoc is one stored scored candidate. Compilation is set where
// it is credited to Various Artists, whatever its ReleaseGroupType.
type reviewCandidateDoc struct {
	MBID             string               `json:"mbid"`
	ReleaseGroupMBID string               `json:"releaseGroupMbid,omitempty"`
	Title            string               `json:"title"`
	Artist           string               `json:"artist"`
	Year             int                  `json:"year,omitempty"`
	GroupYear        bool                 `json:"groupYear,omitempty"` // the release has no date, and Year is its group's first
	MediaCount       int                  `json:"mediaCount,omitempty"`
	TrackCount       int                  `json:"trackCount"`
	Country          string               `json:"country,omitempty"`
	Label            string               `json:"label,omitempty"`
	CatalogNumber    string               `json:"catalogNumber,omitempty"`
	Barcode          string               `json:"barcode,omitempty"`
	ReleaseGroupType string               `json:"releaseGroupType,omitempty"`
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
	// Offered says no identification found it: it was added beside what one
	// did, as a release the library holds (offerHeld).
	Offered bool `json:"offered,omitempty"`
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

// reviewSearch is one finished search: the service asked, by its id, what it
// was asked for, and what came of it.
type reviewSearch struct {
	Provider  string    `json:"provider,omitempty"`
	Artist    string    `json:"artist,omitempty"`
	Album     string    `json:"album,omitempty"`
	Title     string    `json:"title,omitempty"`
	Outcome   string    `json:"outcome"`
	Count     int       `json:"count,omitempty"`
	Unchanged bool      `json:"unchanged,omitempty"`
	EndedAt   time.Time `json:"endedAt"`
}

// The outcomes a finished search has: something found, nothing, or nothing
// asked.
const (
	searchFound = "found"
	searchNone  = "none"
	searchOff   = "off"
)

// endSearch records on p a search that ended with a result, now.
func (p *reviewPayload) endSearch(s reviewSearch) {
	s.EndedAt = time.Now().UTC()
	p.LastSearch, p.SearchAnew = &s, false
}

// searchOf is the search of unit that found now, on an entry whose candidates
// were was. An empty list is never one that came back the same.
func searchOf(unit match.Unit, was []string, now []reviewCandidateDoc) reviewSearch {
	s := reviewSearch{Provider: enrich.ProviderMusicBrainz, Outcome: searchNone, Count: len(now)}
	s.Artist, s.Album, s.Title = unit.Asked()
	if len(now) > 0 {
		s.Outcome = searchFound
		ids := candidateIDs(now)
		slices.Sort(was)
		slices.Sort(ids)
		s.Unchanged = slices.Equal(was, ids)
	}
	return s
}

func candidateIDs(docs []reviewCandidateDoc) []string {
	ids := make([]string, len(docs))
	for i, c := range docs {
		ids[i] = c.MBID
	}
	return ids
}

// reviewPayload is the entry's stored evidence.
type reviewPayload struct {
	Tracks     []reviewTrackDoc     `json:"tracks"`
	Candidates []reviewCandidateDoc `json:"candidates"`
	// Tagged is the release the files are tagged with, as the candidates name
	// it (match.Proposal.Tagged), which the choice goes by.
	Tagged string `json:"tagged,omitempty"`
	// Listed is every release the search listed a lone song on
	// (match.Proposal.ListedOn): the library can come to have one that is none
	// of the candidates.
	Listed []string `json:"listed,omitempty"`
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
	// SearchAnew records that somebody pressed for the search the entry
	// waits on, which then asks past the answers kept of earlier ones, a
	// retry's too. It goes once a search ends with a result.
	SearchAnew bool `json:"searchAnew,omitempty"`
	// LastSearch is what the last search asked and found, none while a new
	// one waits or runs and after one that failed.
	LastSearch *reviewSearch `json:"lastSearch,omitempty"`
	// Suggested is what the matching parse read out of a loose
	// acquisition's source title, offered to the reviewer as a starting
	// point. With Override it makes the suggested name (suggestedNameFor),
	// which an unofficial decision, or an as-is one with useSuggested, writes.
	Suggested *reviewOverride `json:"suggested,omitempty"`
	// SearchCut records that a decision landed while the entry was being
	// identified, which leaves that search unrun: taking the decision back
	// queues it again.
	SearchCut bool `json:"searchCut,omitempty"`
	// Undone records that somebody took a decision of the entry back: from
	// then on nothing but a person's decision applies a candidate to it.
	Undone bool `json:"undone,omitempty"`
	// Filed is what the track read once a decision filed it under the
	// suggested name, set only as the entry is decided: identification
	// compares a pending payload's text.
	Filed *reviewName `json:"filed,omitempty"`
	// WaitingForCatalog records that a declined import, or an auto-apply
	// of WaitingApply (WaitingAsked: the submission asked for it), met
	// another job holding the catalog, or for an auto-apply another entry
	// being decided over its tracks, so the next start takes the wait up
	// again. WaitingDigest is the payload as the apply left it, so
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
	// Warnings are what the decision that stands could not do, as the entry's
	// uploader may read it; none on an entry with no decision.
	// LandedWarnings are what the files a stopped decision landed said, on
	// the pending entry: the next try, which passes over them, does not say
	// it again.
	Warnings       []string `json:"warnings,omitempty"`
	LandedWarnings []string `json:"landedWarnings,omitempty"`
	// ApplyFailed is why an apply without review, or a declined
	// submission's own import, left the pending entry waiting.
	ApplyFailed string `json:"applyFailed,omitempty"`
}

// found is the candidates as the last identification left them, without what
// the entry was offered since.
func (p reviewPayload) found() []reviewCandidateDoc {
	return slices.DeleteFunc(slices.Clone(p.Candidates), func(c reviewCandidateDoc) bool { return c.Offered })
}

// waitDigest digests the payload as identification left it, apart from its wait
// for the catalog.
func (p reviewPayload) waitDigest() string {
	p.WaitingForCatalog, p.WaitingApply, p.WaitingAsked, p.WaitingDigest = false, "", false, ""
	p.Candidates = p.found()
	sum := sha256.Sum256([]byte(marshalJSON(p)))
	return hex.EncodeToString(sum[:])
}

// reviewSnapshot preserves pre-decision values for revert: per catalog item, the
// scalar fields the decision overwrote and whose the lock of each was, the custom
// tags it set or cleared, the artists it credited where the artist field would not
// give them back, where its recording id came from, the front it replaced, and
// what it recorded of the release, as they were. Provided is where the value of
// each locked field came from, and that of an unlocked genre a provider gave, which
// a revert gives it back. Credits is the credits in other roles that the approval's
// release gave late, or that it took off, and its album artists where a file lists
// several. CreditedAs is what each artist the items credited was called, which tells
// one the decision renames, and Sorts the sort name each item had of its artist,
// which goes with that one's name (sortNamesBack). All is recorded on the entry ahead
// of the writes, while the entry is still pending, and Applying is then what the
// decision writes over each field, so a retry knows which before-values still stand
// and a revert which were changed since. Tried is what an attempt that stopped had
// left in those a later one is about to write over, and AsTyped says the decision
// writes as a person's own edit does. Left is the albums and groups it renamed the
// items off, each whole as it stood (putBackLeft), and Stood those it left them on,
// as it left them. Join is the album of the library that held the release, where it
// put them on that one, and Pins the home pins, stars and ratings that went along.
// Release and Group are the MusicBrainz ids of what an approval applied, and Says
// what that release says of its album besides, by field, which a later approval of
// it can write into these files. Undoing says that an undo began, and is all there
// is in the snapshot of an import that wrote nothing. A start finishes it, but one
// Refused, which whoever asked was told of.
// TakenBack is the items it let go of (letGo), whose album's before-values stay
// for the entries that took them. Found is what the nightly pass had for the artists
// the decision takes songs off or gives an id.
type reviewSnapshot struct {
	Items    map[string]map[string]string            `json:"items"`
	Locked   map[string]map[string]reviewAttribution `json:"locked,omitempty"`
	Provided map[string]map[string]reviewAttribution `json:"provided,omitempty"`
	Tags     map[string]map[string]reviewTagDoc      `json:"tags,omitempty"`
	Artists  map[string]reviewArtistsDoc             `json:"artists,omitempty"`
	Credits  map[string]reviewRolesDoc               `json:"credits,omitempty"`
	// Genres is what genre each item had as an approval began, "" for none,
	// which tells one given since from one that was there.
	Genres     map[string]string            `json:"genres,omitempty"`
	CreditedAs map[string]string            `json:"creditedAs,omitempty"`
	Sorts      map[string]string            `json:"sorts,omitempty"`
	Recordings map[string]reviewAttribution `json:"recordings,omitempty"`
	Covers     map[string]reviewCoverDoc    `json:"covers,omitempty"`
	Entities   []reviewEntityDoc            `json:"entities,omitempty"`
	Left       []reviewEntityDoc            `json:"left,omitempty"`
	Stood      []reviewEntityDoc            `json:"stood,omitempty"`
	Join       string                       `json:"join,omitempty"`
	Pins       []reviewPinsDoc              `json:"pins,omitempty"`
	Release    string                       `json:"release,omitempty"`
	Group      string                       `json:"group,omitempty"`
	Says       map[string]string            `json:"says,omitempty"`
	Undoing    bool                         `json:"undoing,omitempty"`
	Refused    bool                         `json:"refused,omitempty"`
	Applying   map[string]map[string]string `json:"applying,omitempty"`
	Tried      map[string]map[string]string `json:"tried,omitempty"`
	AsTyped    bool                         `json:"asTyped,omitempty"`
	TakenBack  []string                     `json:"takenBack,omitempty"`
	Found      []reviewFoundDoc             `json:"found,omitempty"`
	// lockedBefore is, per item, the fields locked as the decision began,
	// read ahead of its writes (noteLocks), which record keeps with the
	// values it records.
	lockedBefore map[string]map[string]fieldLock
}

// reviewPinsDoc is the home pins of an album an approval left with no songs, which
// went to the one those are on now, and whose they are. Stars and Ratings are the
// accounts that one has a star or a rating for besides, as the other has, and when each
// was given, which tells it from one the account gives since.
type reviewPinsDoc struct {
	Album   string           `json:"album"`
	To      string           `json:"to"`
	Of      []string         `json:"of,omitempty"`
	Stars   map[string]int64 `json:"stars,omitempty"`
	Ratings map[string]int64 `json:"ratings,omitempty"`
}

// reviewTagDoc is one custom tag of an item as it stood before a decision
// wrote it, keyed by its canonical key: its values (none when the item
// had no such tag), where they came from, and whether its lock was set.
// Wrote is what the decision left it holding (none for a clear), which a
// retry compares with what the item holds now, and Tried what an attempt that
// stopped had, until a later one writes it.
type reviewTagDoc struct {
	Values   []string               `json:"values,omitempty"`
	Source   model.ProvenanceSource `json:"source,omitempty"`
	Provider string                 `json:"provider,omitempty"`
	Locked   bool                   `json:"locked,omitempty"`
	LockedBy reviewAttribution      `json:"lockedBy,omitzero"`
	Wrote    []string               `json:"wrote,omitempty"`
	Tried    *[]string              `json:"tried,omitempty"`
}

// reviewArtistsDoc is an item's performing artists as they stood before a
// decision wrote its artist: the names it credited, in order, the artist
// field that showed them, and whether the credit was locked, by whom, and where
// it came from if so. Wrote is the list the decision left
// it crediting, which a retry compares with what the item credits now, and
// Tried what an attempt that stopped had, until a later one writes it.
type reviewArtistsDoc struct {
	Names    []string          `json:"names,omitempty"`
	Display  string            `json:"display,omitempty"`
	Locked   bool              `json:"locked,omitempty"`
	LockedBy reviewAttribution `json:"lockedBy,omitzero"`
	Provided reviewAttribution `json:"provided,omitzero"`
	Wrote    []string          `json:"wrote,omitempty"`
	Tried    []string          `json:"tried,omitempty"`
}

// reviewRolesDoc is an item's credits in other roles than its artist, each as
// [reviewArtistsDoc] keeps those, with no field to show them.
type reviewRolesDoc map[model.ContributorRole]reviewArtistsDoc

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

// tracks is every item the snapshot holds anything of.
func (s reviewSnapshot) tracks() []string {
	all := map[string]bool{}
	for _, keys := range []iter.Seq[string]{maps.Keys(s.Items), maps.Keys(s.Covers), maps.Keys(s.Tags), maps.Keys(s.Artists)} {
		for pid := range keys {
			all[pid] = true
		}
	}
	for _, d := range s.Left {
		for _, pid := range d.Items {
			all[pid] = true
		}
	}
	return slices.Sorted(maps.Keys(all))
}

// wrote reports whether the decision wrote over an item, one it let go of
// since included.
func (s reviewSnapshot) wrote(pid string) bool {
	return s.names(pid) || slices.Contains(s.TakenBack, pid)
}

// letGo forgets an item a later entry took back, which is that entry's
// alone: a revert no longer touches it. It reports whether the snapshot
// held anything of the item.
func (s *reviewSnapshot) letGo(pid string) bool {
	named := false
	for _, held := range []bool{
		forget(s.Items, pid), forget(s.Locked, pid), forget(s.Provided, pid), forget(s.Tags, pid), forget(s.Artists, pid),
		forget(s.Recordings, pid), forget(s.Covers, pid), forget(s.Applying, pid),
		forget(s.Tried, pid), forget(s.Credits, pid), forget(s.Sorts, pid),
	} {
		named = named || held
	}
	for i := range s.Left {
		s.Left[i].Items = slices.DeleteFunc(s.Left[i].Items, func(it string) bool { return it == pid })
	}
	if named && !slices.Contains(s.TakenBack, pid) {
		s.TakenBack = append(s.TakenBack, pid)
	}
	return named
}

// forget deletes key from m, reporting whether m held it.
func forget[V any](m map[string]V, key string) bool {
	held := has(m, key)
	delete(m, key)
	return held
}

func has[V any](m map[string]V, key string) bool {
	_, ok := m[key]
	return ok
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
		doc = before
	} else if was := doc.Wrote; !slices.Equal(was, wrote) {
		doc.Tried = &was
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
		doc = before
	} else if !sameArtists(doc.Wrote, wrote) {
		doc.Tried = doc.Wrote
	}
	doc.Wrote = wrote
	s.Artists[pid] = doc
}

// noteCredited keeps what the artists an item credits are called, as performers and
// as album artist, but for those an earlier attempt kept.
func (l *Ingest) noteCredited(ctx context.Context, s *reviewSnapshot, pid model.PID) error {
	credits, err := l.lib.Credits(ctx, pid)
	if err != nil {
		return err
	}
	for _, c := range credits {
		if c.Role != model.RoleArtist && c.Role != model.RoleAlbumArtist || has(s.CreditedAs, string(c.ArtistPID)) {
			continue
		}
		info, err := l.lib.EntityByPID(ctx, read.EntityArtist, c.ArtistPID)
		if err != nil {
			return err
		}
		if s.CreditedAs == nil {
			s.CreditedAs = map[string]string{}
		}
		s.CreditedAs[string(c.ArtistPID)] = info.Name
	}
	return nil
}

// artistsState reads an item's performing artists as a snapshot keeps
// them: the names it credits, in order, and whether the credit is locked,
// through either of its spellings, and by whom.
func (l *Ingest) artistsState(ctx context.Context, pid model.PID) (reviewArtistsDoc, error) {
	return l.creditState(ctx, pid, model.RoleArtist)
}

// creditState is artistsState for any role.
func (l *Ingest) creditState(ctx context.Context, pid model.PID, role model.ContributorRole) (reviewArtistsDoc, error) {
	var doc reviewArtistsDoc
	credits, err := l.lib.Credits(ctx, pid)
	if err != nil {
		return doc, err
	}
	doc.Names = creditNames(credits, role)
	rows, err := l.itemRowsOf(ctx, pid)
	if err != nil {
		return doc, err
	}
	lock, locked := rows.locks()[model.CreditField(role)]
	doc.Locked, doc.LockedBy, doc.Provided = locked, lock.by, lock.from
	return doc, nil
}

// creditKey is a list of names as sameArtists compares it.
func creditKey(names []string) string {
	key := ""
	for _, n := range names {
		key += identity.MatchKey(n) + "\x00"
	}
	return key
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
// values, where they came from, and whether its lock is set.
func (l *Ingest) tagState(ctx context.Context, pid model.PID, key string) (reviewTagDoc, error) {
	tags, err := l.lib.ItemTags(ctx, pid)
	if err != nil {
		return reviewTagDoc{}, err
	}
	prov, err := l.lib.Provenance(ctx, pid)
	if err != nil {
		return reviewTagDoc{}, err
	}
	return tagDoc(tags, provenanceByField(prov), key), nil
}

// tagDoc is tagState over an item's tags and provenance already read.
func tagDoc(tags []model.ItemTag, rows map[string]model.FieldProvenance, key string) reviewTagDoc {
	row := rows[model.TagLockField(key)]
	doc := reviewTagDoc{Source: row.Source, Provider: row.Provider, Locked: row.Locked, LockedBy: lockHolder(row)}
	for _, t := range tags {
		if t.Key == key {
			doc.Values = t.Values
		}
	}
	return doc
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
		if lock, locked := s.lockedBefore[pid][field]; locked {
			s.lock(pid, field, lock)
		}
	}
	if s.Applying == nil {
		s.Applying = map[string]map[string]string{}
	}
	if s.Applying[pid] == nil {
		s.Applying[pid] = map[string]string{}
	}
	value = storedFieldValue(field, value)
	if was, ok := s.Applying[pid][field]; ok && was != value {
		if s.Tried == nil {
			s.Tried = map[string]map[string]string{}
		}
		if s.Tried[pid] == nil {
			s.Tried[pid] = map[string]string{}
		}
		s.Tried[pid][field] = was
	}
	s.Applying[pid][field] = value
}

// lock notes that an item's field was locked before the decision.
func (s *reviewSnapshot) lock(pid, field string, lock fieldLock) {
	if s.Locked == nil {
		s.Locked = map[string]map[string]reviewAttribution{}
	}
	if s.Locked[pid] == nil {
		s.Locked[pid] = map[string]reviewAttribution{}
	}
	s.Locked[pid][field] = lock.by
	if lock.from != (reviewAttribution{}) {
		s.provide(pid, field, lock.from)
	}
}

// provide notes where the value an item's field had came from.
func (s *reviewSnapshot) provide(pid, field string, from reviewAttribution) {
	if s.Provided == nil {
		s.Provided = map[string]map[string]reviewAttribution{}
	}
	if s.Provided[pid] == nil {
		s.Provided[pid] = map[string]reviewAttribution{}
	}
	s.Provided[pid][field] = from
}

// noteWrote keeps what the items hold now of each field, artist list and tag
// the decision wrote, as the catalog stored it, for a retry or an undo to tell
// what changed since.
func (l *Ingest) noteWrote(ctx context.Context, s *reviewSnapshot, items []model.PID) {
	for _, pid := range items {
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			continue
		}
		now := applyFields(it)
		for field := range s.Applying[string(pid)] {
			s.Applying[string(pid)][field] = now[field]
		}
		delete(s.Tried, string(pid))
		if doc, ok := s.Artists[string(pid)]; ok {
			if st, err := l.artistsState(ctx, pid); err == nil {
				doc.Wrote, doc.Tried = st.Names, nil
				s.Artists[string(pid)] = doc
			}
		}
		for key, doc := range s.Tags[string(pid)] {
			doc.Tried = nil
			s.Tags[string(pid)][key] = doc
		}
	}
}

// midway reports names an undo that stopped had given a credit for the time being
// (renamedBack).
func (s reviewSnapshot) midway(names []string) bool {
	return s.Undoing && len(names) > 0 && !slices.ContainsFunc(names, func(n string) bool {
		return !slices.ContainsFunc(slices.Collect(maps.Values(s.CreditedAs)), func(was string) bool { return identity.NameKey(was) == identity.NameKey(n) })
	})
}

// keepSetSince takes out of the snapshot each field, artist list and tag of
// an item that is no longer the decision's: another value, or one a person
// typed or locked since. It stays as it is, with its lock. One an undo that
// stopped had put back already is put back again. pids are its tracks. What an
// item can no longer take goes out too (dropUntakable), ahead of every write,
// as one refused field refuses them all.
func (l *Ingest) keepSetSince(ctx context.Context, entry *wdb.ReviewEntry, s *reviewSnapshot, pids []model.PID, said *undoWords) error {
	// Such a decision wrote as a person's edit does, so there the value alone
	// tells.
	asTyped := s.wroteAsTyped(entry)
	// leaves reports a track whose release goes with the undo: off its album,
	// or by the name the track goes back to.
	alone := map[model.PID]bool{}
	leaves := func(it *model.ItemView) bool {
		if !s.gave(model.MergeAlbum, it.AlbumMBID) {
			return false
		}
		if album, ok := s.Items[string(it.PID)]["album"]; ok && identity.MatchKey(album) != identity.MatchKey(it.Album) {
			return true
		}
		if _, asked := alone[it.AlbumPID]; !asked {
			others, err := l.entityHoldsOthers(ctx, model.MergeAlbum, it.AlbumPID, pids)
			alone[it.AlbumPID] = err == nil && !others
		}
		return alone[it.AlbumPID]
	}
	for _, pid := range s.tracks() {
		it, err := l.lib.Get(ctx, model.PID(pid))
		if KindOf(classify(err)) == KindNotFound {
			// Folded into a book, say.
			clear(s.Items[pid])
			delete(s.Artists, pid)
			delete(s.Credits, pid)
			clear(s.Tags[pid])
			continue
		}
		if err != nil {
			return classify(err)
		}
		if keeps, wrote := s.dropUntakable(it); wrote && len(it.Path) > 0 {
			what := ": no longer a song, so what only a song has was not put back"
			if len(keeps) > 0 {
				what = ": no longer a song, so it keeps the " + s.gaver(entry) + "'s " + joinWords(keeps) + ", and what only a song has was not put back"
			}
			said.add(everyones(filepath.Base(string(it.Path)) + what))
		}
		rows, err := l.itemRowsOf(ctx, it.PID)
		if err != nil {
			return err
		}
		theirs := func(field string) bool { return rows.typed(field) || rows.held[field] }
		since := func(field, now, wrote, before string, asTyped bool) bool {
			return theirs(field) && !(asTyped && now == wrote) || now != wrote && now != before
		}
		now := applyFields(it)
		// A total or medium filled in since goes with the release that gave it,
		// and so do a genre and credits, which an enrichment may have given
		// before.
		given := func(field string) bool {
			return slices.Contains(discFields, field) && now[field] != "" && rows.approvals(field) && leaves(it)
		}
		filled := func(field string) bool {
			return entry.Status != reviewPending && rows.rows[field].UpdatedAt > entry.DecidedAtNS && rows.approvals(field) && leaves(it)
		}
		// A genre a provider gave is the decision's where it wrote one or found
		// none, whatever it reads by now: the clean-up respells it, and a fill
		// or a pass gives one only where there is none.
		if s.Items[pid] != nil && rows.genreGiven() {
			row := rows.rows["genre"]
			before, wrote := s.Items[pid]["genre"]
			had, noted := s.Genres[pid]
			if !noted && (row.UpdatedAt <= entry.DecidedAtNS || providers.IsRespelled(row.Provider)) {
				// An entry from before this was noted goes by the time, which a
				// respelling moves.
				had = now["genre"]
			}
			if wrote || had == "" && now["genre"] != "" && entry.Status != reviewPending && leaves(it) {
				s.record(pid, "genre", before, now["genre"])
			}
		}
		for _, role := range providers.CreditRoles {
			doc, wrote := s.Credits[pid][role]
			field := model.CreditField(role)
			if !wrote && !filled(field) {
				continue
			}
			st, err := l.creditState(ctx, it.PID, role)
			if err != nil {
				return classify(err)
			}
			if !wrote || len(doc.Wrote) == 0 && filled(field) {
				s.recordCredit(pid, role, doc, st.Names)
			} else if since(field, creditKey(st.Names), creditKey(doc.Wrote), creditKey(doc.Names), asTyped) {
				delete(s.Credits[pid], role)
			}
		}
		for _, field := range discFields {
			if _, wrote := s.Items[pid][field]; !wrote && s.Items[pid] != nil && given(field) {
				s.record(pid, field, "", now[field])
			}
		}
		doc, listed := s.Artists[pid]
		for field, before := range s.Items[pid] {
			if field == "artist" && listed {
				continue
			}
			wrote, kept := s.Applying[pid][field]
			if !kept {
				wrote = now[field]
			}
			is := now[field]
			if field == "genre" && is != wrote {
				// Unlocked, it is the clean-up's own once respelled.
				norm, err := l.Reads.genreNormalizer(ctx)
				if err != nil {
					return err
				}
				for _, v := range []*string{&is, &wrote, &before} {
					*v, _ = norm.NormalizeScalar(*v)
				}
			}
			if given(field) || !since(field, is, wrote, before, asTyped) {
				continue
			}
			if (field == sortFields["title"] || field == sortFields["album"]) && !theirs(field) {
				// A spelling of the name that goes.
				continue
			}
			if (field == "artist" || field == "album_artist") && !theirs(field) && s.midway(identity.SplitPerformerCredit(is)) {
				continue
			}
			if field == "album" || field == "album_artist" {
				came, err := l.cameWithAlbum(ctx, s, it, field, now[field], pids)
				if err != nil {
					return err
				}
				if came {
					continue
				}
			}
			delete(s.Items[pid], field)
			if field == "album_artist" {
				delete(s.Credits[pid], model.RoleAlbumArtist)
			}
		}
		// A sort name stays where its name does. One typed since is given again, as the
		// name going back would take it along, but for a locked one.
		for name, sort := range sortFields {
			if before, back := s.Items[pid][name]; !back {
				delete(s.Items[pid], sort)
			} else if now[sort] != "" && rows.typed(sort) && !rows.held[sort] && before != now[name] {
				s.Items[pid][sort] = now[sort]
			}
		}
		if listed {
			st, err := l.artistsState(ctx, it.PID)
			if err != nil {
				return err
			}
			// The field shows the list, where the decision wrote it as well.
			before, field := s.Items[pid]["artist"]
			wrote, kept := s.Applying[pid]["artist"]
			as := func(names []string, display string) string {
				key := ""
				for _, n := range names {
					key += identity.MatchKey(n) + "\x00"
				}
				if field && kept {
					key += "\x00" + display
				}
				return key
			}
			if since("artist", as(st.Names, now["artist"]), as(doc.Wrote, wrote), as(doc.Names, before), asTyped) && (theirs("artist") || !s.midway(st.Names)) {
				s.dropArtists(pid)
			}
		}
		if !has(s.Items[pid], "artist") && !has(s.Artists, pid) {
			delete(s.Sorts, pid)
		}
		for key, doc := range s.Tags[pid] {
			tag, err := l.tagState(ctx, it.PID, key)
			if err != nil {
				return classify(err)
			}
			text := func(values []string) string { return strings.Join(values, "\x00") }
			// The mark is set and cleared as a person's edit.
			if since(model.TagLockField(key), text(tag.Values), text(doc.Wrote), text(doc.Values), asTyped || key == releaseStatusKey) {
				delete(s.Tags[pid], key)
			}
		}
	}
	return nil
}

// dropUntakable takes out what an item of another kind by now, a song made an
// audiobook, has no place for. It reports whether the decision wrote any of it,
// and which of a title and an artist the item took from what it wrote: a book is
// titled by its album.
func (s *reviewSnapshot) dropUntakable(it *model.ItemView) (keeps []string, wrote bool) {
	pid := string(it.PID)
	before, applied, doc := maps.Clone(s.Items[pid]), s.Applying[pid], s.Artists[pid]
	takes := editorFieldsForKind(it.Kind)
	for field, was := range before {
		if slices.ContainsFunc(takes, func(f EditableFieldDTO) bool { return f.Name == field }) {
			continue
		}
		v, ok := applied[field]
		wrote = wrote || ok && v != was
		delete(s.Items[pid], field)
	}
	if _, listed := s.Artists[pid]; listed && !model.RoleValidForKind(model.RoleArtist, it.Kind) {
		wrote = true
		s.dropArtists(pid)
	}
	for role := range s.Credits[pid] {
		if !model.RoleValidForKind(role, it.Kind) {
			wrote = true
			delete(s.Credits[pid], role)
		}
	}
	if !wrote {
		return nil, false
	}
	if it.Title != "" && it.Title == applied["album"] && it.Title != before["album"] && it.Title != applied["title"] {
		keeps = append(keeps, "title")
	}
	if a := it.Artist; a != "" && a != before["artist"] && a != doc.Display && slices.Contains([]string{applied["artist"], applied["album_artist"], identity.JoinCredits(doc.Wrote)}, a) {
		keeps = append(keeps, "artist")
	}
	return keeps, true
}

// gaver is whose the values entry's decision wrote are, in a warning's words.
func (s reviewSnapshot) gaver(entry *wdb.ReviewEntry) string {
	if s.wroteAsTyped(entry) {
		return "decision"
	}
	return "release"
}

// wroteAsTyped reports whether entry's decision wrote as a person's own edit
// does.
func (s reviewSnapshot) wroteAsTyped(entry *wdb.ReviewEntry) bool {
	return s.AsTyped || entry.Status == reviewAsIs || entry.Status == reviewUnofficial
}

// dropArtists forgets what an item's artist was, the item staying one the
// decision wrote over.
func (s *reviewSnapshot) dropArtists(pid string) {
	delete(s.Artists, pid)
	if s.Items[pid] == nil {
		s.Items[pid] = map[string]string{}
	}
	delete(s.Items[pid], "artist")
}

// noteLocks reads which of an item's fields are locked before a decision
// writes any of them, for record to keep with their values, so a revert
// puts back the locks an item had, as one a file brought back returns
// with them. An unreadable item notes none.
func (l *Ingest) noteLocks(ctx context.Context, s *reviewSnapshot, pid model.PID) {
	if rows, err := l.itemRowsOf(ctx, pid); err == nil {
		s.noteLocks(string(pid), rows)
	}
}

// noteLocks is [Ingest.noteLocks] over an item's rows already read.
func (s *reviewSnapshot) noteLocks(pid string, rows itemRows) {
	if s.lockedBefore == nil {
		s.lockedBefore = map[string]map[string]fieldLock{}
	}
	s.lockedBefore[pid] = rows.locks()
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

// sortFields is the sort name beside each name of an item, which WaxBin drops with it.
// An artist's is no field of the item (sortNamesBack).
var sortFields = map[string]string{"title": "title_sort", "album": "album_sort"}

// noteSort keeps the sort name an item has of its artist, unless an earlier attempt's
// already is.
func (s *reviewSnapshot) noteSort(it *model.ItemView) {
	if it.ArtistSort == "" || has(s.Sorts, string(it.PID)) {
		return
	}
	if s.Sorts == nil {
		s.Sorts = map[string]string{}
	}
	s.Sorts[string(it.PID)] = it.ArtistSort
}

// applyFields is the fields an apply may change, as an item holds them, its
// recording id as idOf has it.
func applyFields(it *model.ItemView) map[string]string {
	return map[string]string{
		"title": it.Title, "artist": it.Artist, "album_artist": it.AlbumArtist,
		"album": it.Album, "year": zeroableInt(it.Year), "track_no": zeroableInt(it.TrackNo),
		"disc_no": zeroableInt(it.DiscNo), "mbid": idOf(it.MBID),
		"compilation": strconv.FormatBool(it.Compilation),
		"track_total": zeroableInt(it.TrackTotal), "disc_total": zeroableInt(it.DiscTotal),
		"isrc": it.ISRC, "genre": it.Genre, "media": it.Media,
		"title_sort": it.TitleSort, "album_sort": it.AlbumSort,
	}
}

// retrySnapshot is the before-state an earlier attempt at deciding a
// still-pending entry recorded, as far as the catalog still holds what
// that attempt wrote: a field, tag, fact or front holding anything else was
// not written by it, or was changed since, and is nothing of its to undo. Where
// that was being taken back it is as that began, whatever is back by now.
func (l *Ingest) retrySnapshot(ctx context.Context, entry *wdb.ReviewEntry) reviewSnapshot {
	snap := reviewSnapshot{Items: map[string]map[string]string{}}
	var was reviewSnapshot
	if entry.Status != reviewPending || entry.Snapshot == "" || json.Unmarshal([]byte(entry.Snapshot), &was) != nil {
		return snap
	}
	if was.Undoing {
		return was
	}
	snap.AsTyped, snap.Join, snap.Pins, snap.Release, snap.Group, snap.Says = was.AsTyped, was.Join, was.Pins, was.Release, was.Group, was.Says
	for _, e := range was.Entities {
		facts, err := l.entityFacts(ctx, e.Type, model.PID(e.PID))
		if err != nil {
			continue
		}
		for field, doc := range e.Fields {
			if !doc.stands(facts[field]) {
				delete(e.Fields, field)
				continue
			}
			doc.Applied = facts[field].Value
			e.Fields[field] = doc
		}
		if len(e.Fields) > 0 {
			snap.Entities = append(snap.Entities, e)
		}
	}
	for pid, fields := range was.Items {
		it, err := l.lib.Get(ctx, model.PID(pid))
		if err != nil {
			continue
		}
		now := applyFields(it)
		for f, before := range fields {
			wrote, ok := was.Applying[pid][f]
			tried, again := was.Tried[pid][f]
			if (!ok || now[f] != wrote) && (!again || now[f] != tried) {
				continue
			}
			snap.record(pid, f, before, now[f])
			if from, ok := was.Provided[pid][f]; has(was.Locked[pid], f) {
				snap.lock(pid, f, fieldLock{by: was.Locked[pid][f], from: from})
			} else if ok {
				snap.provide(pid, f, from)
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
			if err != nil || !slices.Equal(now.Values, doc.Wrote) && (doc.Tried == nil || !slices.Equal(now.Values, *doc.Tried)) {
				continue
			}
			doc.Tried = nil
			snap.recordTag(pid, key, doc, now.Values)
		}
	}
	for pid, doc := range was.Artists {
		now, err := l.artistsState(ctx, model.PID(pid))
		if err != nil || !sameArtists(now.Names, doc.Wrote) && (len(doc.Tried) == 0 || !sameArtists(now.Names, doc.Tried)) {
			continue
		}
		doc.Tried = nil
		snap.recordArtists(pid, doc, now.Names)
	}
	for pid, roles := range was.Credits {
		for role, doc := range roles {
			if now, err := l.creditState(ctx, model.PID(pid), role); err == nil && sameArtists(now.Names, doc.Wrote) {
				snap.recordCredit(pid, role, doc, now.Names)
			}
		}
	}
	// The albums the first attempt took its items off, where it got so far, or
	// wrote on, or handed back what they held. A song that comes off its album
	// leaves its group too.
	left := map[string]bool{}
	slices.SortStableFunc(was.Left, func(a, b reviewEntityDoc) int { return cmp.Compare(a.Type, b.Type) })
	for _, e := range was.Left {
		wrote := slices.ContainsFunc(snap.Entities, func(d reviewEntityDoc) bool { return d.Type == e.Type && d.PID == e.PID })
		e.Items = slices.DeleteFunc(e.Items, func(pid string) bool {
			it, err := l.lib.Get(ctx, model.PID(pid))
			return err != nil || !left[pid] && !wrote && string(entityOf(it, e.Type)) == e.PID && !slices.ContainsFunc([]string{"album", "album_artist"}, func(f string) bool {
				before, stands := snap.Items[pid][f]
				return stands && before != snap.Applying[pid][f]
			})
		})
		if len(e.Items) > 0 {
			snap.Left = append(snap.Left, e)
		}
		planned := slices.ContainsFunc(was.Entities, func(d reviewEntityDoc) bool { return d.Type == e.Type && d.PID == e.PID })
		for _, pid := range e.Items {
			left[pid] = true
			if it, err := l.lib.Get(ctx, model.PID(pid)); err == nil && planned && string(entityOf(it, e.Type)) != e.PID && snap.Items[pid] == nil {
				// All there was time for: its album gave its id up and went into
				// another of its names.
				snap.Items[pid] = map[string]string{}
			}
		}
	}
	// The artists credited before the first attempt, which a later one
	// would read as including that attempt's own, and the sort names it took off.
	snap.CreditedAs, snap.Sorts, snap.Found = was.CreditedAs, was.Sorts, was.Found
	for pid, c := range was.Covers {
		prov, err := l.lib.ArtProvenance(ctx, model.EntityRef{Type: model.ArtTrack, PID: model.PID(pid)}, model.ArtRoleFront)
		if err != nil || prov.Level != model.ArtTrack || !c.gave(prov.SourceHash) {
			continue
		}
		c.Applied, c.Coming = prov.SourceHash, ""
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

// holder is who a lock put back is recorded as set by, nil for whoever the edit
// is of.
func (a reviewAttribution) holder() *model.Attribution {
	if a == (reviewAttribution{}) {
		return nil
	}
	return &model.Attribution{Source: a.Source, Provider: a.Provider}
}

// lockOptions is a lock put back as a's.
func (a reviewAttribution) lockOptions() waxbin.LockOptions {
	return waxbin.LockOptions{By: model.Attribution{Source: a.Source, Provider: a.Provider}}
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

// approvalHolder is whose an approval's locks are. What it writes of the release
// is locked so by itself, and a cover, of another source, names it.
var approvalHolder = reviewAttribution{Source: model.SourceEnrichment, Provider: reviewMatchProvider}

func newReviewID() string { return "rv-" + ulid.Make().String() }

// reviewChange says what a queue change can do to the inbox's counts.
type reviewChange int

const (
	// reviewMayJoin: the entry may now wait for a person, as when
	// identification ends, an import stalls, an apply's wait ends or a
	// decision is taken back.
	reviewMayJoin reviewChange = iota
	// reviewNoJoin: nothing joined a count, as with a decision, a discard,
	// a new search starting, an entry opened to be identified or a scan's
	// pass.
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
// would; an import that refuses leaves it pending for a person. An entry an
// auto-apply waits on is applied instead (applyWaitingEntry), and a decided
// one an undo stopped on undone (finishUndo). Called after the caller links
// its upload rows, which settling keys on.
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
	if entry.Status != reviewPending {
		l.finishUndo(ctx, &entry)
		return
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(entry.Payload), &payload); err != nil {
		l.log.Warn("decoding a declined entry", "entry", entryID, "err", err)
		return
	}
	// A rematch's too, which has nothing to import.
	if payload.WaitingApply != "" {
		l.applyWaitingEntry(ctx, &entry, &payload)
		return
	}
	// A stalled entry waits for a person's decision, not another try.
	if entry.Kind != reviewKindImport || !payload.IdentifyDeclined || payload.ImportStalled {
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

	warnings, err := l.importEntryFiles(ctx, readers, &entry, &payload, loosePlaces(&entry, nil, payload.Tracks))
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
	if err := l.recordDecisionWrites(ctx, &entry, &payload, nil, false); err != nil {
		l.log.Warn("recording what a declined submission's import writes", "entry", entryID, "err", err)
	}
	single, failed := l.defaultSingleAlbum(ctx, &entry, &payload, readers)
	l.settleDecisionSnapshot(ctx, &entry)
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

// loadWaitingImports takes up what an earlier process left: the imports and
// the undos a stop cut off, the waits for the catalog on declined entries, and
// the imports it left before they ran.
func (l *Ingest) loadWaitingImports(ctx context.Context) {
	l.settleImports(ctx)
	undos, err := l.db.ReviewEntriesMidUndo(ctx)
	if err != nil {
		l.log.Warn("listing undos a stop cut off", "err", err)
	}
	l.importLater(undos)
	waits, err := l.db.ReviewEntriesWaitingForCatalog(ctx)
	if err != nil {
		l.log.Warn("listing declined submissions waiting for the catalog", "err", err)
		return
	}
	for _, id := range waits {
		l.waitingForCatalog.Store(id, struct{}{})
	}
	l.settleStranded(ctx)
	if err := l.ownTitles(ctx, nil); err != nil {
		l.log.Warn("giving songs a stopped undo had aside their album titles", "err", err)
	}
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

// importLater takes declined submissions, and decided entries an undo stopped
// on, through importDeclinedEntry off the caller.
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
	if err := inTrash(it, apiItemPID); err != nil {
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
		// Theirs alone is gone from disk, the others' songs being there.
		if len(unit) == 0 {
			if unit, err = l.ownedTracks(ctx, uc, []reviewTrackDoc{itemTrackDoc(it)}); err != nil {
				return "", err
			}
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
// siblings). A song deleted here, or whose file is gone from disk, is no part
// of it, the seed included: it would take the release track of the copy that is
// left. An album none of whose files is there is one unit still.
func (l *Ingest) albumUnit(ctx context.Context, it *model.ItemView) ([]reviewTrackDoc, error) {
	items := []*model.ItemView{it}
	if it.Album != "" {
		// All of them: a big library has a great many tracks on albums called
		// "Greatest Hits".
		titled, err := l.lib.Query(ctx, visibleTracks().Where("album", query.OpIs, it.Album).Build(), "")
		if err != nil {
			return nil, classify(err)
		}
		if len(titled) > 0 {
			byPID := make(map[string]*model.ItemView, len(titled))
			tracks := make([]match.Track, 0, len(titled))
			for _, sib := range titled {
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
	if there := slices.DeleteFunc(slices.Clone(items), func(sib *model.ItemView) bool { return sib.State == model.StateMissing }); len(there) > 0 {
		items = there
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

// itemTags rebuilds the engine's tag map from an item view, the release its
// album is recorded as with it, as a tagger leaves it in a file.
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
	set("MUSICBRAINZ_ALBUMID", idOf(it.AlbumMBID))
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

// storedTracks is stored track docs as engine input.
func storedTracks(docs []reviewTrackDoc) []match.Track {
	out := make([]match.Track, len(docs))
	for i, d := range docs {
		out[i] = match.Track{
			PID:         d.PID,
			Path:        d.Path,
			Tags:        d.Tags,
			DurationSec: float64(d.DurationMS) / 1000,
			Fingerprint: d.Fingerprint,
		}
		if d.Tags == nil {
			out[i].Tags = map[string]string{}
		}
	}
	return out
}

// matchTracks converts stored track docs to engine input, computing
// fingerprints for real files when the fingerprint binary is present.
// A track carved from a rip has none, whatever its entry stored: the
// file's opening audio is another track's. A trimmed one's is of its whole
// file, and goes with that file's length.
func (l *Ingest) matchTracks(ctx context.Context, docs []reviewTrackDoc) ([]match.Track, error) {
	items, err := l.docItems(ctx, docs)
	if err != nil {
		return nil, err
	}
	out := storedTracks(docs)
	for i, d := range docs {
		t, it, fileMS := &out[i], items[d.PID], d.DurationMS
		if it != nil && it.Trimmed {
			fileMS = it.FileDurationMS
			t.FileDurationSec = float64(fileMS) / 1000
		}
		if it != nil && it.Virtual {
			t.Fingerprint = ""
		} else if t.Fingerprint == "" && filepath.IsAbs(d.Path) {
			t.Fingerprint, _, _ = l.fingerprintFile(ctx, d.Path, time.Duration(fileMS)*time.Millisecond)
		}
	}
	return out, nil
}

// docItems is docs' catalog items as they are now, by pid.
func (l *Ingest) docItems(ctx context.Context, docs []reviewTrackDoc) (map[string]*model.ItemView, error) {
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
	items := make(map[string]*model.ItemView, len(views))
	for _, it := range views {
		items[string(it.PID)] = it
	}
	return items, nil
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
	// identifyOutageMax is how long an outage of MusicBrainz holds jobs back
	// and costs them nothing.
	identifyOutageMax = 2 * time.Hour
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
// under ctx. Nothing is leased while MusicBrainz is left alone, and a run
// that failed as it was gives its attempt back and is due when that ends.
func (l *Ingest) DrainMatchQueue(ctx context.Context) bool {
	if l.library.Maintenance() {
		return false
	}
	// Somebody waits on these.
	if l.offerOpened(ctx) {
		return true
	}
	now := time.Now()
	l.exhaustMatches(ctx, now)
	if !l.outageUntil().IsZero() {
		return false
	}
	// What somebody waits for, then what approvals owe, one request a release,
	// then what a scan found, which can be hours of it.
	row, err := l.db.LeaseMatch(ctx, now.UnixNano(), int64(identifyLease), maxIdentifyAttempts, wdb.MatchInteractive)
	if errors.Is(err, wdb.ErrNotFound) {
		if l.payOwedCredits(ctx) {
			return true
		}
		row, err = l.db.LeaseMatch(ctx, now.UnixNano(), int64(identifyLease), maxIdentifyAttempts, wdb.MatchBackground)
	}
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
	rest := l.outageUntil()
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
	case !rest.IsZero():
		if perr := l.db.PutOffMatch(ctx, row.ID, row.Attempts, err.Error(), rest.UnixNano()); perr != nil {
			l.log.Warn("putting an identify job off", "entry", entry.ID, "err", perr)
		}
		ended("put off, MusicBrainz is not answering", "err", err)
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

// outageUntil is when MusicBrainz is asked again, zero unless it is left
// alone, and zero once that has gone on for identifyOutageMax: to a server that
// cannot reach it, or with one release it never answers for alone in the queue,
// it looks away for good, and their identifications have to end.
func (l *Ingest) outageUntil() time.Time {
	r := l.Enrichment.resting(enrich.ProviderMusicBrainz)
	if !r.Until.IsZero() && time.Since(r.Since) > identifyOutageMax {
		return time.Time{}
	}
	return r.Until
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
	if slices.Contains(reviewMarkedOrigins, e.Origin) {
		l.tellReview(ctx, e)
	}
}

// tellReview is markReview for an entry somebody has open, whatever its
// origin.
func (l *Ingest) tellReview(ctx context.Context, e *wdb.ReviewEntry) {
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
// found for a person, or fails too while MusicBrainz is left alone, since
// that attempt is given back. It answers how many candidates it stored.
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
		payload.AcceptBestWithheld = ""
		payload.endSearch(reviewSearch{Outcome: searchOff})
		entry.Payload = marshalJSON(payload)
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
	if payload.SearchAnew {
		jobCtx = providers.AskSearchesAnew(jobCtx)
	}
	unit, indexOf := scoredUnit(entry, &payload, tracks)
	unit.Held = l.heldFor(ctx, entry, &payload)
	proposal, err := l.engine.Identify(jobCtx, unit)
	if err != nil {
		return 0, fmt.Errorf("identifying: %w", err)
	}
	if err := proposal.Incomplete(); err != nil {
		if !last || !l.outageUntil().IsZero() {
			return 0, fmt.Errorf("identifying: a lookup failed beside the candidates found: %w", err)
		}
		l.log.Info("identify gather incomplete on the last attempt, stored for review", "entry", entry.ID, "err", err)
	}

	before := candidateIDs(payload.Candidates)
	payload.Candidates = payload.Candidates[:0]
	for i := range proposal.Candidates {
		payload.Candidates = append(payload.Candidates, candidateDoc(&proposal.Candidates[i], unit, indexOf))
	}
	payload.Tagged, payload.Listed = proposal.Tagged, proposal.ListedOn()
	payload.endSearch(searchOf(unit, before, payload.Candidates))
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

	// Applied unseen is the choice, in the top's place: a release the library
	// holds that the files fit as well.
	l.unseenMu.Lock()
	defer l.unseenMu.Unlock()
	choice, heldErr := l.heldChoice(ctx, l.entryReader(ctx, entry), entry, &payload)
	if heldErr != nil {
		l.log.Warn("reading what the library holds of an entry's candidates", "entry", entry.ID, "err", heldErr)
	}
	chosen := entry.BestMBID
	if choice.best > 0 {
		chosen = payload.Candidates[choice.best].MBID
	}

	// Decided before the write, so a withheld reason lands with the
	// candidates.
	autoApply := payload.Override == nil && proposal.DecisionFor(chosen) == match.DecisionAutoApply && mode == matchingAuto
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
	// a second copy is theirs to say, and importing is one-way. One of two
	// entries over the same song duplicates it only once the other landed.
	duplicate := (autoApply || asking) && (heldErr != nil || choice.again || l.entryHasFlaggedDuplicate(ctx, entry.ID))
	acceptMBID := ""
	payload.AcceptBestWithheld = ""
	// This run decides afresh what to apply.
	dropped := dropApplyWait(&payload)
	if asking && !autoApply && !duplicate {
		if _, verdict := proposal.JudgeBest(l.engine.Config()); verdict == match.BestAcceptable {
			acceptMBID = chosen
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
		l.autoApplyEntry(ctx, entry, &payload, chosen, false)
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

// scoredUnit is an entry's files as they are scored, in the order that
// clusters them: an acquisition's upload dates marked and what a reviewer typed
// in their tags' place. indexOf is each file's place in the payload, by its pid
// and path (candidateDoc).
func scoredUnit(entry *wdb.ReviewEntry, payload *reviewPayload, tracks []match.Track) (unit match.Unit, indexOf map[string]int) {
	if entry.Origin == reviewOriginAcquire {
		markUploadDates(tracks)
	}
	applyQueryOverride(tracks, payload.Override)
	unit = match.Unit{Tracks: tracks}
	if units := match.Cluster(tracks); len(units) == 1 {
		unit = units[0]
	}
	indexOf = make(map[string]int, len(payload.Tracks))
	for i, d := range payload.Tracks {
		indexOf[d.PID+"\x00"+d.Path] = i
	}
	return unit, indexOf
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
// the submission's ask. One that meets another job holding the catalog, or
// another entry being decided over its tracks, waits for it, as a declined
// import does (importDeclinedEntry takes it up again); one that would
// change what a person holds (refuseOverLocks), and any other failure,
// leaves the entry for a person, saying why, its evidence stored either way.
// One somebody took a decision of back is a person's alone, and so is a
// rematch, which somebody pressed for an answer of their own.
func (l *Ingest) applyClaimed(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload, mbid string, asked bool) {
	switch {
	case payload.Undone:
		l.log.Info("auto-apply withheld: a decision of the entry was taken back", "entry", entry.ID)
		return
	case entry.Origin == reviewOriginRematch:
		l.log.Info("auto-apply withheld: somebody asked for the rematch", "entry", entry.ID)
		return
	}
	was := entry.AcceptedBest
	entry.AcceptedBest = asked
	readers := l.decisionReadersOf(ctx, nil, entry)
	_, err := l.applyEntry(ctx, entry, payload, mbid, readers, true)
	switch {
	case KindOf(err) == KindCatalogBusy || isEntryBusy(err):
		l.log.Info("auto-apply waits its turn", "entry", entry.ID, "why", err)
		entry.AcceptedBest = was
		payload.WaitingApply, payload.WaitingAsked = mbid, asked
		payload.WaitingDigest = payload.waitDigest()
		l.markWaiting(ctx, entry, payload, true)
		l.waitingForCatalog.Store(entry.ID, struct{}{})
	case errors.Is(err, errSongHeld):
		l.log.Info("auto-apply withheld: the library's album of the release has the song", "entry", entry.ID)
	case KindOf(err) == KindLocked:
		l.log.Info("auto-apply withheld: it would change what somebody set", "entry", entry.ID, "why", err)
		l.noteApplyFailed(ctx, entry, readers.uploader, err)
	case err != nil:
		l.log.Warn("auto apply failed; leaving entry for review", "entry", entry.ID, "err", err)
		l.noteApplyFailed(ctx, entry, readers.uploader, err)
	}
}

// applyWaitingEntry takes up on a claimed entry the auto-apply a busy
// catalog held back, if the entry and its library still stand as the
// apply left them. The row keeps the wait until its turn has come and that is
// settled, so a stop before then leaves it to the next start.
func (l *Ingest) applyWaitingEntry(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload) {
	l.unseenMu.Lock()
	defer l.unseenMu.Unlock()
	asked := payload.WaitingAsked
	mbid, why := l.applyWaitStale(ctx, entry, payload, payload.WaitingApply, asked, payload.WaitingDigest)
	if ctx.Err() != nil {
		return
	}
	dropApplyWait(payload)
	l.markWaiting(ctx, entry, payload, false)
	if why != "" {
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
// when it does: the identification's own gates, read again. It then applies
// the choice as it stands now, which the job it waited for may have moved.
func (l *Ingest) applyWaitStale(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload, mbid string, asked bool, digest string) (apply, why string) {
	stored := false
	for _, c := range payload.Candidates {
		stored = stored || c.MBID == mbid
	}
	switch {
	case entry.Identifying || payload.Override != nil || digest == "" || payload.waitDigest() != digest || !stored:
		return "", "the entry changed since the apply began to wait"
	case entry.MediaType != "music":
		return "", "the entry is no longer music"
	}
	mode := l.matchingModeFor(ctx, entry)
	switch {
	case l.engine == nil || mode == matchingOff:
		return "", "matching is off for the destination library"
	case !asked && mode != matchingAuto:
		return "", "the destination library no longer auto-applies"
	case !asked && len(payload.Tracks) == 1 && !l.singlesAutoApplyFor(ctx, entry):
		return "", "singles auto-apply is off for the destination library"
	case l.entryHasFlaggedDuplicate(ctx, entry.ID):
		return "", "the unit duplicates something the library holds"
	}
	choice, err := l.heldChoice(ctx, l.entryReader(ctx, entry), entry, payload)
	switch {
	case err != nil:
		return "", "what the library holds could not be read: " + err.Error()
	case choice.again:
		return "", "the library's album has one of the unit's songs already"
	}
	c, cfg := &payload.Candidates[choice.best], l.engine.Config()
	limit := cfg.AutoApplyThreshold
	if len(payload.Tracks) == 1 {
		limit = cfg.SinglesAutoApplyThreshold
	}
	if !asked && c.MBID != mbid && 1-c.SimilarityPct/100 > limit {
		return "", "the release the library has by now is no sure match"
	}
	return c.MBID, ""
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
	doc := releaseDoc(m.Release)
	doc.SimilarityPct = m.Similarity() * 100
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
			TrackTotal:    rt.TrackTotal,
			DiscSubtitle:  rt.DiscSubtitle,
			Medium:        rt.Medium,
			ISRCs:         rt.ISRCs,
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

// releaseDoc is what a candidate stores of its release.
func releaseDoc(r *match.Release) reviewCandidateDoc {
	return reviewCandidateDoc{
		MBID:             r.MBID,
		ReleaseGroupMBID: r.ReleaseGroupMBID,
		Title:            r.Title,
		Artist:           r.Artist,
		Year:             r.Year,
		GroupYear:        r.GroupYear,
		MediaCount:       r.Media,
		TrackCount:       len(r.Tracks),
		Country:          r.Country,
		Label:            r.Label,
		CatalogNumber:    r.CatalogNumber,
		Barcode:          r.Barcode,
		ReleaseGroupType: r.GroupType,
		Compilation:      r.VariousArtists,
		Disambiguation:   r.Disambiguation,
		Status:           r.Status,
		Format:           r.Format,
		Credits:          creditDocs(r.Credits),
		Front:            r.Front,
	}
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
// entries the staged file enters the library first. An auto one that would
// change what a person holds is refused as KindLocked (refuseOverLocks)
// before anything lands, or, over an item its files brought back, before
// anything is written on it. So is one whose song the library's album of the
// release has. Returns non-fatal warnings, which the entry keeps; the entry is
// decided on return.
func (l *Ingest) applyEntry(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload, candidateMBID string, readers decisionReaders, auto bool) ([]decisionWarning, error) {
	warnings, err := l.applyOnce(ctx, entry, payload, candidateMBID, readers, auto, false)
	if errors.Is(err, errReleaseTaken) {
		return l.applyOnce(ctx, entry, payload, candidateMBID, readers, auto, true)
	}
	return warnings, err
}

// errReleaseTaken says another album was recorded as the release, by the nightly
// pass, after the approval had looked for one to join. What it wrote is taken
// back, and the next look finds that album.
var errReleaseTaken = errors.New("another album took the approved release meanwhile")

// applyOnce is one go of [Ingest.applyEntry], again after errReleaseTaken.
func (l *Ingest) applyOnce(ctx context.Context, entry *wdb.ReviewEntry, payload *reviewPayload, candidateMBID string, readers decisionReaders, auto, again bool) ([]decisionWarning, error) {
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

	own := ownTracks(payload)
	release, err := l.holdTracks(ctx, entry.ID, own, nil)
	if err != nil {
		return nil, err
	}
	defer release()
	back := &undoWords{readers: readers}
	// A retry keeps what an earlier attempt replaced, where it stands.
	if entry.Snapshot != "" {
		l.readAnew(ctx, itemPIDs(own))
	}
	snapshot := l.retrySnapshot(ctx, entry)
	if snapshot.AsTyped || snapshot.Join != "" || snapshot.Undoing {
		// What another decision wrote would read as typed by a person, a join
		// begun is finished by beginning again, and an undo by its end.
		if err := l.undoFailedApply(ctx, entry, back); err != nil {
			return nil, err
		}
		snapshot = l.retrySnapshot(ctx, entry)
	}
	records := &approvalRecords{l: l, entryID: entry.ID, own: &snapshot}
	// From the look for the album that holds the release to the ids: two songs
	// approved to it at once would each find none to join.
	free, err := l.holdReleases(ctx, cand.MBID)
	if err != nil {
		return nil, err
	}
	defer func() { free() }()
	var join *heldJoin
	var edits approvalEdits
	var unread []decisionWarning
	look := func() error {
		var err error
		if join, err = l.planJoin(ctx, entry, cand, payload); err != nil {
			return err
		}
		edits, unread = l.approvalEdits(ctx, cand, payload, join, records, readers)
		if auto {
			return l.refuseUnseen(ctx, cand, edits, join)
		}
		return nil
	}
	// What the entry names already, before any of its files land.
	if err := look(); err != nil {
		return nil, err
	}

	var warnings []decisionWarning
	// Each once: a file no write reaches says so of every one.
	warn := func(said ...decisionWarning) {
		for _, w := range said {
			if !slices.Contains(warnings, w) {
				warnings = append(warnings, w)
			}
		}
	}
	// Once the files landed, a stop records them with the medium they
	// landed as, as a finished apply does, so a retry sees what is there.
	stop := func(err error) ([]decisionWarning, error) { return warnings, err }
	if entry.Kind == reviewKindImport {
		w, err := l.importEntryFiles(ctx, readers, entry, payload, matchPlaces(cand, payload.Tracks, join))
		warnings = append(warnings, w...)
		if err != nil {
			return warnings, err
		}
		stop = func(err error) ([]decisionWarning, error) {
			l.persistDecideProgress(ctx, entry, payload)
			return warnings, err
		}
		// An item a file brought back may be on another entry too, and is
		// known only now the file landed.
		landed := slices.DeleteFunc(ownTracks(payload), func(pid string) bool { return slices.Contains(own, pid) })
		// Taking another entry's stopped decision back holds its releases, and
		// two that each waited for the other's would wait for good.
		free()
		letGo, err := l.holdTracks(ctx, entry.ID, landed, nil)
		if err != nil {
			return stop(err)
		}
		defer letGo()
		if free, err = l.holdReleases(ctx, cand.MBID); err != nil {
			return stop(err)
		}
		snapshot = l.retrySnapshot(ctx, entry)
		// One that came back has its locks.
		if err := look(); err != nil {
			return stop(err)
		}
	}
	snapshot.Release, snapshot.Group = "", ""
	if isUUID(cand.MBID) {
		snapshot.Release = cand.MBID
	}
	if isUUID(cand.ReleaseGroupMBID) {
		snapshot.Group = cand.ReleaseGroupMBID
	}
	snapshot.Says, _ = releaseFacts(model.MergeAlbum, cand)
	maps.DeleteFunc(snapshot.Says, func(field, v string) bool { return field == "mbid" || v == "" })
	warn(l.undone(ctx, back)...)
	warn(unread...)
	order := edits.order

	// The tracks a better cover may still come for.
	var uncovered []approvalWant
	// The revert restores, and unlocks, exactly what the apply names: a
	// field it leaves alone keeps its value and any lock someone set, and
	// a compilation flag it sets is reached, which scans and enrichment
	// would otherwise refuse to change.
	for _, pid := range order {
		it, fields := edits.before[pid], edits.fields[pid]
		// One left as it is, a person holding every field, is the approval's
		// to undo all the same: its album and its front are.
		if snapshot.Items[string(pid)] == nil {
			snapshot.Items[string(pid)] = map[string]string{}
		}
		snapshot.noteLocks(string(pid), edits.rows[pid])
		if snapshot.Genres == nil {
			snapshot.Genres = map[string]string{}
		}
		snapshot.Genres[string(pid)] = it.Genre
		// The fields the apply may change, as they were: the item's own
		// recording id included.
		was := applyFields(it)
		for f, v := range fields {
			snapshot.record(string(pid), f, was[f], v)
			if sort := sortFields[f]; was[sort] != "" && storedFieldValue(f, v) != was[f] {
				snapshot.record(string(pid), sort, was[sort], "")
			}
		}
		snapshot.noteSort(it)
		for field, before := range edits.back[pid] {
			snapshot.record(string(pid), field, was[field], before.Value)
		}
		stale := edits.stale[pid]
		if stale.genre != "" {
			snapshot.record(string(pid), "genre", stale.genre, "")
			if _, known := snapshot.Provided[string(pid)]["genre"]; !known && stale.from != (reviewAttribution{}) {
				snapshot.provide(string(pid), "genre", stale.from)
			}
		}
		for role, doc := range stale.roles {
			snapshot.recordCredit(string(pid), role, doc, nil)
		}
		// A prior id keeps its attribution, for a revert that restores it
		// to the catalog alone, unless an earlier attempt's before-value
		// stands.
		_, kept := snapshot.Recordings[string(pid)]
		if _, ok := fields[recordingIDField]; ok && it.MBID != "" && !kept && snapshot.Items[string(pid)][recordingIDField] == it.MBID {
			if a, ok := l.recordingAttribution(ctx, pid); ok {
				if snapshot.Recordings == nil {
					snapshot.Recordings = map[string]reviewAttribution{}
				}
				snapshot.Recordings[string(pid)] = a
			}
		}
	}
	renamed := slices.DeleteFunc(slices.Clone(order), func(pid model.PID) bool { return !edits.renames(pid) })
	losing, err := l.creditedBy(ctx, renamed)
	if err != nil {
		return stop(err)
	}
	l.keepFoundOf(ctx, entry.ID, &snapshot, losing...)
	// An item's artists as they stood go with the fields where the field
	// restore alone would not give them back: where it credited several,
	// or where the apply writes a list.
	for _, pid := range order {
		if err := l.noteCredited(ctx, &snapshot, pid); err != nil {
			l.log.Warn("keeping whom an item credited before an approval", "item", pid, "err", err)
		}
		if by, writes := edits.fields[pid]["album_artist"]; writes {
			was, err := l.creditState(ctx, pid, model.RoleAlbumArtist)
			if err == nil && len(was.Names) > 1 && !sameArtists(identity.SplitPerformerCredit(edits.before[pid].AlbumArtist), was.Names) {
				snapshot.recordCredit(string(pid), model.RoleAlbumArtist, was, identity.SplitPerformerCredit(by))
			}
		}
		value, field := edits.fields[pid]["artist"]
		wrote, listed := edits.lists[pid]
		if !field && !listed {
			continue
		}
		st, err := l.artistsState(ctx, pid)
		if err != nil {
			continue
		}
		st.Display = edits.before[pid].Artist
		if !listed {
			wrote = identity.SplitPerformerCredit(value)
		}
		// An earlier attempt's record takes this attempt's list.
		_, earlier := snapshot.Artists[string(pid)]
		if listed || earlier || len(st.Names) > 1 {
			snapshot.recordArtists(string(pid), st, wrote)
		}
	}
	for _, pid := range order {
		for key, tag := range edits.tags[pid] {
			snapshot.recordTag(string(pid), key, tag.before, tag.wrote)
		}
	}

	// Apply the whole unit in one atomic catalog batch, so a mid-unit failure
	// rolls the lot back instead of leaving earlier tracks edited under a
	// returned error. The files are written once the batch commits; a file
	// that cannot take its tags leaves the apply standing and is named in
	// the warnings.
	if len(order) > 0 {
		if join != nil && len(join.already) == 0 {
			snapshot.Join = string(join.album)
			edits.along = l.alongWith(ctx, join, cand, edits, payload, &snapshot)
		}
		placed, err := l.placedBy(ctx, join, edits, snapshot.Release)
		if err != nil {
			return stop(err)
		}
		batch := make([]model.ItemFieldEdit, 0, len(order))
		for _, pid := range order {
			if e := (model.ItemFieldEdit{ItemPID: pid, Fields: edits.fields[pid], Album: placed[pid]}); len(e.Fields) > 0 || e.Album.Named() {
				batch = append(batch, e)
			}
			delete(placed, pid)
		}
		for _, pid := range slices.Sorted(maps.Keys(placed)) {
			batch = append(batch, model.ItemFieldEdit{ItemPID: pid, Album: placed[pid]})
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
			if batch, held, err = splitHeldRecordingIDs(ctx, l.lib, batch); err != nil {
				return stop(classify(err))
			}
		}
		handed, err := l.planHandBack(ctx, edits, join, records, &snapshot)
		if err = cmp.Or(err, records.err); err != nil {
			return stop(err)
		}
		if err := l.recordApplying(ctx, entry, snapshot); err != nil {
			return stop(&Error{Kind: KindInternal, Err: err})
		}
		// Recorded, an item it took back is this decision's to write and
		// to revert, a stop after this included.
		l.releaseTakenBack(context.WithoutCancel(ctx), entry.ID, takenBack(payload, snapshot))
		for _, h := range handed {
			if err := l.putBack(ctx, h.et, h.pid, h.facts(), opts.WriteBack, back); err != nil {
				return stop(err)
			}
		}
		var res *waxbin.BatchEditResult
		if len(batch) > 0 {
			if err = l.stopHere("batch"); err == nil {
				res, err = edit(ctx, batch, opts)
			}
			if err != nil && (res == nil || len(res.Edited) == 0) {
				return stop(classify(err))
			}
		}
		warn(l.undone(ctx, back)...)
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
					warnings = append(warnings, everyones(edits.name(e.ItemPID)+": "+heldRecordingWords))
				}
			}
		}
		for _, pid := range order {
			for _, field := range slices.Sorted(maps.Keys(edits.back[pid])) {
				w, err := l.tagWarnings(ctx, readers, l.setFieldBack(ctx, pid, field, edits.back[pid][field], opts.WriteBack))
				if err != nil {
					return stop(classify(err))
				}
				warn(w...)
			}
		}
		// Before the artist ids are planned, so each artist of a
		// collaboration is its own entity by then.
		if len(edits.lists) > 0 {
			w, err := l.writeArtistLists(ctx, order, edits.lists, opts.WriteBack, readers)
			if err != nil {
				return stop(err)
			}
			warn(w...)
		}
		cleared, err := l.clearStale(ctx, edits.stale, opts.WriteBack, readers)
		if err != nil {
			return stop(err)
		}
		warn(cleared...)
		for _, pid := range order {
			for _, key := range slices.Sorted(maps.Keys(edits.tags[pid])) {
				what := ": the disc title was not written: "
				write := func() error { return l.setDiscTitle(ctx, pid, edits.tags[pid][key], opts.WriteBack) }
				if key == releaseStatusKey {
					what = ": still marked unofficial: "
					write = func() error { return l.setReleaseStatus(ctx, pid, false, opts.WriteBack) }
				}
				w, err := l.tagWarnings(ctx, readers, write())
				warn(w...)
				if err != nil {
					snapshot.dropTag(string(pid), key)
					warn(l.errorWarning(readers, edits.name(pid)+what, err))
				}
			}
		}
		// A total a new number past it cleared is the apply's doing too.
		for _, pid := range order {
			now, err := l.lib.Get(ctx, pid)
			if err != nil {
				continue
			}
			was := edits.before[pid]
			if now.TrackTotal != was.TrackTotal {
				snapshot.record(string(pid), "track_total", zeroableInt(was.TrackTotal), zeroableInt(now.TrackTotal))
			}
			if now.DiscTotal != was.DiscTotal {
				snapshot.record(string(pid), "disc_total", zeroableInt(was.DiscTotal), zeroableInt(now.DiscTotal))
			}
		}
		if join == nil && !again {
			late, err := l.planJoin(ctx, entry, cand, payload)
			if err != nil {
				return stop(err)
			}
			if late != nil {
				free()
				if err := l.undoFailedApply(ctx, entry, back); err != nil {
					return stop(err)
				}
				return stop(errReleaseTaken)
			}
		}
		var onto map[model.PID]model.PID
		switch {
		case join == nil && snapshot.Release != "":
			onto, err = l.gather(ctx, edits, snapshot.Group)
		case join != nil && len(join.already) > 0:
			// The names of one put it there, and its file takes the ids then.
			onto, err = l.landed(ctx, join, order)
			join.there = len(onto) > 0
		}
		if err != nil {
			return stop(err)
		}
		if said, err := l.putOn(ctx, onto, opts, readers); err != nil {
			return stop(err)
		} else {
			warn(said...)
		}
		if err := l.pinsFollow(ctx, edits, &snapshot); err != nil {
			return stop(err)
		}
		l.noteWrote(ctx, &snapshot, order)
		if len(snapshot.Pins) > 0 {
			// Moved already, and a retry finds nothing left to move.
			if err := l.recordApplying(ctx, entry, snapshot); err != nil {
				return stop(&Error{Kind: KindInternal, Err: err})
			}
		}
		if err := l.stopHere("marks"); err != nil {
			return stop(err)
		}
		// What this apply replaces of the album, its group, the artists'
		// ids and the fronts is recorded before any is written, as the
		// fields were. The items' artists are the approved ones once the
		// batch committed.
		ids, said := l.planReleaseIdentity(ctx, cand, edits, join, handed, records, &snapshot, readers)
		if records.err != nil {
			return stop(records.err)
		}
		warn(said...)
		artists := l.planArtistIdentity(ctx, cand, edits.credits, order, records)
		if records.err != nil {
			return stop(records.err)
		}
		for _, w := range artists {
			l.keepFoundOf(ctx, entry.ID, &snapshot, w.pid)
		}
		ids = append(ids, artists...)
		if err := l.recordApplying(ctx, entry, snapshot); err != nil {
			return stop(&Error{Kind: KindInternal, Err: err})
		}
		// Ahead of the covers: until the album has its ids, the next song of
		// the release has none to join.
		if err := l.stopHere("ids"); err != nil {
			return stop(err)
		}
		said, failed := l.writeReleaseIdentity(ctx, ids, edits, &snapshot, readers)
		warn(said...)
		if err := l.foundStays(ctx, &snapshot, order); err != nil {
			l.log.Warn("keeping an artist's pictures through a new spelling", "entry", entry.ID, "err", err)
		}
		if snapshot.Release != "" && opts.WriteBack {
			said, err := l.payGiven(ctx, edits, failed, readers)
			warn(said...)
			if err != nil {
				return stop(err)
			}
		}
		if join != nil && join.there {
			warn(l.twiceWords(ctx, cand.Title, join, readers))
		}
		if opts.WriteBack {
			warn(l.payAgreed(ctx, edits, readers)...)
		}
		free()
		uncovered = l.coverWants(ctx, askOf(cand), order, snapshot)
		covers, w := l.planApprovalArt(ctx, entry.ID, askOf(cand), uncovered, &snapshot)
		warnings = append(warnings, w...)
		if err := l.recordApplying(ctx, entry, snapshot); err != nil {
			l.dropUnrecordedCovers(covers)
			return stop(&Error{Kind: KindInternal, Err: err})
		}
		warnings = append(warnings, l.writeApprovalArt(ctx, covers, &snapshot)...)
	}

	// What it does not wait for, and gets later.
	owed := slices.Concat(l.oweCovers(ctx, entry, askOf(cand), uncovered, snapshot), l.oweCredits(ctx, entry, cand, order))

	// Applied: how it leaves the albums, with nothing left in progress there.
	l.noteStood(ctx, &snapshot, order)
	for _, e := range snapshot.Entities {
		for field, d := range e.Fields {
			d.Handed = nil
			e.Fields[field] = d
		}
	}
	rawSnap, err := json.Marshal(snapshot)
	if err != nil {
		return stop(&Error{Kind: KindInternal, Err: err})
	}
	l.keepWarnings(entry.ID, payload, warnings)
	payload.SearchCut = entry.Identifying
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
		err = l.db.ApplyReviewEntry(ctx, *entry, owed)
	}
	if err != nil {
		return warnings, &Error{Kind: KindInternal, Err: err}
	}
	if len(owed) > 0 {
		l.coverWakeup()
		l.matchWakeup()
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

// payAgreed writes into the files what they are owed of the values an approval
// left to the person who holds them, as that person's still.
func (l *Ingest) payAgreed(ctx context.Context, edits approvalEdits, readers decisionReaders) []decisionWarning {
	var warnings []decisionWarning
	for _, pid := range edits.order {
		var agreed []string
		for _, field := range edits.agreed[pid] {
			agreed = append(agreed, lockNames(field)...)
		}
		it, err := l.lib.Get(ctx, pid)
		if err == nil {
			agreed = slices.Concat(agreed, edits.agreedFacts[it.AlbumPID], edits.agreedFacts[it.ReleaseGroupPID])
		}
		if len(agreed) == 0 {
			continue
		}
		var drift writeDrift
		if err == nil {
			drift, err = l.itemWriteDrift(ctx, it)
		}
		owed := slices.DeleteFunc(drift.owed, func(key string) bool { return !slices.Contains(agreed, key) })
		if err == nil && len(owed) > 0 {
			err = l.payWriteDrift(ctx, it, writeDrift{owed: owed})
		}
		if err == nil {
			continue
		}
		refused, only := writeBackRefusals(err)
		if !only {
			warnings = append(warnings, l.errorWarning(readers, edits.name(pid)+": tags not written: ", err))
		}
		for _, r := range refused {
			w, _ := l.tagWarnings(ctx, readers, r)
			warnings = append(warnings, w...)
		}
	}
	return warnings
}

// canTakeBack reports whether e's decision left something to take back: the
// snapshot of what it replaced, whatever still stands of that, a file an import
// brought into the library, or for an entry over files the library held already,
// kept or marked, that it was decided.
func canTakeBack(e *wdb.ReviewEntry) bool {
	if snapshotRestorable(e.Snapshot) {
		return true
	}
	if e.Kind == reviewKindMatch {
		return e.Status == reviewAsIs || e.Status == reviewUnofficial
	}
	var p struct {
		Tracks []struct {
			FilePID string `json:"filePid"`
			Rip     bool   `json:"rip"`
		} `json:"tracks"`
	}
	if json.Unmarshal([]byte(e.Payload), &p) != nil {
		return false
	}
	for _, t := range p.Tracks {
		if t.FilePID != "" && !t.Rip {
			return true
		}
	}
	return false
}

// revertEntry takes a decision back for uc, nil for the server finishing what a
// stop cut short. It restores the snapshot that one
// took, an approval's or that of an as-is or unofficial decision that wrote
// the suggested name, a single's album or the unofficial mark: it unlocks the
// fields the decision locked, puts the tags it set back as they were, and the
// release ids and fronts an approval replaced. The files an import brought in
// then leave the library for where they were staged (takeFilesBack), which comes
// second, as a file goes as it stands. The entry waits again.
// The snapshot goes with that last write: one that stops before it is there to
// be taken back still, its restore done where a file is staged again. It answers
// what could not be put back.
func (l *Ingest) revertEntry(ctx context.Context, entry *wdb.ReviewEntry, uc *UserCtx) (_ []decisionWarning, err error) {
	switch entry.Status {
	case reviewApplied, reviewAutoApplied, reviewUnofficial, reviewAsIs:
	default:
		return nil, &Error{Kind: KindConflict, Msg: "only an approval, an as-is or an unofficial decision reverts, and only a skipped entry reopens"}
	}
	var snap reviewSnapshot
	var payload reviewPayload
	read := func() error {
		snap, payload = reviewSnapshot{}, reviewPayload{}
		if !canTakeBack(entry) {
			return &Error{Kind: KindConflict, Msg: "the decision changed nothing a revert puts back"}
		}
		if err := json.Unmarshal([]byte(entry.Payload), &payload); err != nil {
			return &Error{Kind: KindInternal, Err: err}
		}
		if entry.Snapshot == "" {
			return nil
		}
		if err := json.Unmarshal([]byte(entry.Snapshot), &snap); err != nil {
			return &Error{Kind: KindInternal, Err: err}
		}
		return nil
	}
	imported := entry.Kind == reviewKindImport
	tracks := func() []string {
		if !imported {
			return snap.tracks()
		}
		return distinctIDs(slices.Concat(snap.tracks(), ownTracks(&payload)))
	}
	if err := read(); err != nil {
		return nil, err
	}
	var files []fileBack
	release, err := l.holdTracks(ctx, entry.ID, tracks(), func() error {
		// Another decision may have written them until they were held.
		now, err := l.db.ReviewEntryByID(ctx, entry.ID)
		if err != nil {
			return &Error{Kind: KindInternal, Err: err}
		}
		*entry = now
		if err := read(); err != nil {
			return err
		}
		// Ahead of the later decision, which a song that is gone has nothing of
		// this entry's under.
		if imported {
			if files, err = l.filesBack(ctx, entry, &payload); err != nil {
				return err
			}
		}
		return l.refuseUnderLater(ctx, entry, tracks())
	})
	if err != nil {
		return nil, err
	}
	defer release()
	// A file staged again is for the next start to finish, whoever was told.
	defer func() {
		if err != nil && uc != nil && ctx.Err() == nil && !anyStaged(files) {
			l.undoRefused(ctx, entry.ID)
		}
	}()
	// Nothing it owed comes any more, an undo that stops included.
	if err := l.db.DropOwedOf(ctx, entry.ID); err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	said := &undoWords{readers: l.decisionReadersOf(ctx, uc, entry)}
	// The entry waits, which keeps none of it.
	left := func() []decisionWarning {
		warnings := l.undone(ctx, said)
		for _, w := range warnings {
			l.log.Info("an undone review decision left something", "entry", entry.ID, "warning", cmp.Or(w.said, w.kept))
		}
		return warnings
	}
	if snap.Refused || imported && !snap.Undoing && !snap.restorable() {
		snap.Undoing, snap.Refused = true, false
		if err := l.keepUndo(ctx, entry, snap); err != nil {
			return nil, err
		}
	}
	// One a stop cut off past the restore has a file staged again.
	if snap.restorable() && !anyStaged(files) {
		if err := l.restoreSnapshot(ctx, entry, snap, said); err != nil {
			return nil, err
		}
	}
	var staged map[string]string
	if imported {
		if err := l.takeFilesBack(ctx, files, said); err != nil {
			left()
			return nil, err
		}
		if err := l.stopHere("stage"); err != nil {
			return nil, err
		}
		staged = l.sentInAgain(ctx, entry, &payload, files, said)
	}
	entry.Undone = true
	entry.AutoUndone = entry.AutoUndone || entry.Status == reviewAutoApplied && !entry.AcceptedBest
	payload.Undone, payload.Filed = true, nil
	entry.Snapshot, entry.AppliedMBID, entry.Auto, entry.AcceptedBest = "", "", false, false
	// An approval had put the release it applied there.
	best := reviewCandidateDoc{}
	if len(payload.Candidates) > 0 {
		best = payload.Candidates[0]
	}
	entry.BestMBID, entry.BestTitle, entry.BestArtist = best.MBID, best.Title, best.Artist
	entry.BestYear, entry.BestSimilarity = best.Year, best.SimilarityPct
	if err := l.waitAgain(ctx, entry, &payload, staged); err != nil {
		return nil, err
	}
	l.dropKeptCovers(entry.ID)
	for _, f := range files {
		if f.staged {
			l.emitUserEvent(ctx, f.upload.UserID, eventUpload, f.upload.ID)
		}
	}
	return left(), nil
}

// refuseUnderLater refuses the undo of an entry over any of whose tracks a later
// decision stands that can itself be undone: what that one wrote and what it
// would put back are both its own. The sentence names nothing of the other
// entry, which the caller may not be allowed to see.
func (l *Ingest) refuseUnderLater(ctx context.Context, entry *wdb.ReviewEntry, tracks []string) error {
	later, err := l.db.LaterDecision(ctx, entry.ID, entry.DecidedAtNS, tracks)
	if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	if !later {
		return nil
	}
	return &Error{Kind: KindConflict, Msg: "a later decision changed some of the same tracks: revert that one first",
		Params: map[string]string{"reason": "later-decision"}}
}

// undoFailedApply takes back what a decision that failed part way wrote
// on a still-pending entry, before the entry is decided otherwise: only
// where the catalog still holds what that attempt wrote, so a person's
// edit since stands. An entry with nothing standing is left as it is. said
// takes what stayed as that attempt wrote it.
func (l *Ingest) undoFailedApply(ctx context.Context, entry *wdb.ReviewEntry, said *undoWords) error {
	if entry.Snapshot == "" {
		return nil
	}
	snap := l.retrySnapshot(ctx, entry)
	if snap.restorable() || len(snap.Entities) > 0 || len(snap.Covers) > 0 {
		if err := l.restoreSnapshot(ctx, entry, snap, said); err != nil {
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

// restoreSnapshot puts back what a decision replaced, as its snapshot recorded it,
// but for what changed since (keepSetSince, untouched): first what an approval
// recorded of the release (revertEntity), then the fields, and with them where
// each song goes (homes), unlocking those the decision locked and locking again
// those locked before it, a person's as theirs and an earlier approval's as that
// approval's, then the custom tags it set, what the albums it renamed the items
// off held (putBackLeft), and the fronts it replaced. An artist the decision renamed
// has its MusicBrainz id again with the name (renamedBack), and every artist what the
// nightly pass had found for it (foundBack). said takes what could not
// go back: a value the catalog refuses, and a file that keeps the decision's.
// It fails where the catalog cannot be written, for the next try to finish.
func (l *Ingest) restoreSnapshot(ctx context.Context, entry *wdb.ReviewEntry, snap reviewSnapshot, said *undoWords) error {
	entryID := entry.ID
	pids := itemPIDs(snap.tracks())
	releases := []string{snap.Release}
	for _, d := range snap.Left {
		if d.Type == model.MergeAlbum {
			releases = append(releases, d.Fields["mbid"].Value)
		}
	}
	letGo, err := l.holdReleases(ctx, releases...)
	if err != nil {
		return err
	}
	defer letGo()
	again := snap.Undoing || entry.Status == reviewPending
	if again {
		l.readAnew(ctx, pids)
		if err := l.ownTitles(ctx, pids); err != nil {
			return err
		}
		if err := l.settleHalf(ctx, snap, pids); err != nil {
			return err
		}
	}
	// An id taken off the files goes for a moment, where the artist has the same after.
	artists, err := l.creditedBy(ctx, pids)
	if err != nil {
		return err
	}
	var found []reviewFoundDoc
	for _, artist := range artists {
		if d, ok, err := l.foundFor(ctx, artist); err != nil {
			return err
		} else if ok {
			found = append(found, d)
		}
	}
	if err := l.keepSetSince(ctx, entry, &snap, pids, said); err != nil {
		return err
	}
	if err := l.sayTrashed(ctx, entry, snap, said); err != nil {
		return err
	}
	l.followEntities(ctx, &snap, pids)
	joining, err := l.joining(ctx, snap, pids)
	if err != nil {
		return err
	}
	leaves, off, err := l.leaving(ctx, snap, pids)
	if err != nil {
		return err
	}
	was := l.onRelease(ctx, snap, pids)
	left, changed, err := l.planLeft(ctx, snap, joining, off)
	if err != nil {
		return err
	}
	if changed || !snap.Undoing {
		snap.Undoing = true
		if err := l.keepUndo(ctx, entry, snap); err != nil {
			return err
		}
	}
	// Before the fields: they can take the tracks back onto an album others
	// are on, and the merge would give that one what the approval's own
	// album still held.
	for _, e := range snap.Entities {
		e.part(left)
		if err := l.revertEntity(ctx, entry.ID, snap, e, pids, said); err != nil {
			return err
		}
	}
	first, onto, err := l.saidFirst(ctx, snap, leaves)
	if err != nil {
		return err
	}
	if err := l.ownWords(ctx, snap, left, first, false, said); err != nil {
		return err
	}
	if _, err := l.putOn(ctx, onto, waxbin.EditOptions{Force: true, Source: model.SourceTag}, said.readers); err != nil {
		return err
	}
	homes, err := l.homes(ctx, snap, leaves, onto)
	if err != nil {
		return err
	}
	// The last track to leave an album takes its row along: never onto one
	// others are on, which would then hold what that one does.
	order := slices.Sorted(maps.Keys(snap.Items))
	slices.SortStableFunc(order, func(a, b string) int {
		switch joins := joining[model.PID(a)]; {
		case joins == joining[model.PID(b)]:
			return 0
		case joins:
			return -1
		}
		return 1
	})
	batch := make([]model.ItemFieldEdit, 0, len(order))
	for _, pid := range order {
		fields := snap.Items[pid]
		if _, listed := snap.Credits[pid][model.RoleAlbumArtist]; listed {
			fields = maps.Clone(fields)
			delete(fields, "album_artist")
		}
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
		if home := homes[model.PID(pid)]; len(fields) > 0 || home.Named() {
			batch = append(batch, model.ItemFieldEdit{ItemPID: model.PID(pid), Fields: fields, Album: home})
		}
		delete(homes, model.PID(pid))
	}
	for pid, doc := range snap.Artists {
		if _, ok := snap.Items[pid]; !ok && doc.byField() {
			batch = append(batch, model.ItemFieldEdit{ItemPID: model.PID(pid), Fields: map[string]string{"artist": doc.Display}, Album: homes[model.PID(pid)]})
			delete(homes, model.PID(pid))
		}
	}
	for _, pid := range slices.Sorted(maps.Keys(homes)) {
		batch = append(batch, model.ItemFieldEdit{ItemPID: pid, Album: homes[pid]})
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
	if !opts.WriteBack {
		l.sayUnwritable(ctx, snap, said)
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
	edit := func(batch []model.ItemFieldEdit) error {
		if len(batch) == 0 {
			return nil
		}
		if err := l.stopHere("fields"); err != nil {
			return err
		}
		edit := l.lib.EditItemsFields
		if l.undoFieldsHook != nil {
			edit = l.undoFieldsHook
		}
		res, err := edit(ctx, batch, opts)
		if err != nil && (res == nil || len(res.Edited) == 0) {
			return classify(err)
		}
		if res != nil {
			maps.DeleteFunc(res.WriteBackErrors, func(pid model.PID, _ *waxbin.WriteBackError) bool { return !l.hasFile(ctx, pid) })
		}
		said.add(said.readers.words(func(reader *UserCtx) []string { return l.writeBackWarnings(ctx, reader, res, err) })...)
		return nil
	}
	if err := l.renamedBack(ctx, snap); err != nil {
		return err
	}
	if err := edit(batch); err != nil {
		return err
	}
	if err := l.restoreProvided(ctx, snap, batch); err != nil {
		return err
	}
	// Not reverted until the ids are back: a retry restores them.
	kept := map[string]bool{}
	for _, e := range held {
		o := opts
		o.WriteBack, o.Lock = false, model.LockOn
		// Its lock where it had one, else no person's.
		o.LockBy = cmp.Or(snap.Locked[string(e.ItemPID)][recordingIDField], approvalHolder).holder()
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
		relock := map[reviewAttribution][]string{}
		names = slices.DeleteFunc(names, func(n string) bool {
			by, locked := snap.Locked[pid][n]
			if locked {
				relock[by] = append(relock[by], n)
			}
			return locked
		})
		err := l.lib.Unlock(ctx, model.PID(pid), names...)
		for by, names := range relock {
			if err == nil {
				err = l.lib.Lock(ctx, model.PID(pid), by.lockOptions(), names...)
			}
		}
		if err != nil && KindOf(classify(err)) != KindNotFound {
			return classify(err)
		}
	}
	// The artists an item credited go back as that list where it does not
	// credit them now, locked only if they were, the files taking it as
	// the fields. Where the field gave them back, only its lock is left.
	// An item gone since has nothing to restore.
	for pid, doc := range snap.Artists {
		if now, err := l.artistsState(ctx, model.PID(pid)); err == nil && sameArtists(now.Names, doc.Names) {
			if now.Locked == doc.Locked && now.LockedBy == doc.LockedBy && now.Provided == doc.Provided {
				continue
			}
			if doc.byField() {
				if doc.Locked {
					err = l.lib.Lock(ctx, model.PID(pid), doc.LockedBy.lockOptions(), "artist")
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
			WriteBack: opts.WriteBack && l.hasFile(ctx, model.PID(pid)), Lock: model.LockOf(doc.Locked), LockBy: doc.LockedBy.holder(), Force: true,
			Source: cmp.Or(doc.Provided.Source, model.SourceTag), Provider: doc.Provided.Provider,
		})
		w, err := l.tagWarnings(ctx, said.readers, err)
		said.add(w...)
		if err != nil && KindOf(err) != KindNotFound {
			return err
		}
	}
	if err := l.restoreCredits(ctx, snap, opts.WriteBack, said); err != nil {
		return err
	}
	if opts.WriteBack {
		if err := l.sortNamesBack(ctx, snap, pids, said); err != nil {
			return err
		}
	}
	// Each tag goes back as it was, locked only if it was. An item gone
	// since has nothing to restore.
	for pid, tags := range snap.Tags {
		for key, doc := range tags {
			_, err := l.lib.SetItemTags(ctx, model.PID(pid), []model.TagEdit{{Key: key, Values: doc.Values}}, waxbin.TagEditOptions{
				Lock: model.LockOf(doc.Locked), LockBy: doc.LockedBy.holder(), Force: true, WriteBack: opts.WriteBack && l.hasFile(ctx, model.PID(pid)),
				Source: cmp.Or(doc.Source, model.SourceTag), Provider: doc.Provider,
			})
			w, err := l.tagWarnings(ctx, said.readers, err)
			said.add(w...)
			if err != nil && KindOf(err) != KindNotFound {
				return err
			}
		}
	}
	rest := slices.DeleteFunc(slices.Clone(leaves), func(pid model.PID) bool { return slices.Contains(first, pid) })
	if err := l.ownWords(ctx, snap, left, rest, true, said); err != nil {
		return err
	}
	if err := l.backOn(ctx, snap, leaves, opts, said); err != nil {
		return err
	}
	if err := l.putBackLeft(ctx, snap, left, pids, said); err != nil {
		return err
	}
	if err := l.giveUpRelease(ctx, entryID, snap, was, said); err != nil {
		return err
	}
	l.sayStaying(ctx, snap, leaves, said)
	l.pinsBack(ctx, snap)
	for _, e := range snap.Entities {
		if e.Type == model.MergeArtist {
			artists = append(artists, model.PID(e.PID))
		}
	}
	credited, err := l.creditedBy(ctx, pids)
	if err == nil {
		err = l.foundBack(ctx, slices.Compact(slices.Sorted(slices.Values(slices.Concat(artists, credited)))), slices.Concat(found, snap.Found))
	}
	if err != nil {
		return err
	}
	return l.revertApprovalCovers(ctx, entryID, snap, pids, said)
}

// renamedBack calls each artist the decision renamed what it was again, wherever the
// undone items credit it and all at once: the artist is then the one it was, with its
// star and its MusicBrainz id. It is for items that go back to several artists, or to
// lists of them, of which WaxBin would make another: where all name one the fields do
// it. It is the catalog's alone, as the files take the whole of each credit after it.
// Items of several albums, one of them of a release, are left to that as well: called
// alike for a moment they would all be that one's.
func (l *Ingest) renamedBack(ctx context.Context, snap reviewSnapshot) error {
	albums, first, release, lists := map[string]bool{}, map[string]bool{}, false, false
	for pid, fields := range snap.Items {
		d, _ := snap.leftOf(model.MergeAlbum, model.PID(pid))
		albums[d.PID], release = true, release || d.Fields["mbid"].Value != ""
		doc, listed := snap.Artists[pid]
		_, by := snap.Credits[pid][model.RoleAlbumArtist]
		lists = lists || by || listed && !doc.byField()
		for _, text := range []string{fields["artist"], fields["album_artist"]} {
			if names := identity.SplitPerformerCredit(text); len(names) > 0 {
				first[identity.NameKey(names[0])] = true
			}
		}
	}
	if !lists && len(first) < 2 || len(albums) > 1 && release {
		return nil
	}
	var batch []model.ItemCreditEdit
	for _, pid := range slices.Sorted(maps.Keys(snap.Items)) {
		credits, err := l.lib.Credits(ctx, model.PID(pid))
		if KindOf(classify(err)) == KindNotFound {
			continue
		}
		if err != nil {
			return classify(err)
		}
		for _, role := range []model.ContributorRole{model.RoleArtist, model.RoleAlbumArtist} {
			if _, listed := snap.Artists[pid]; !has(snap.Items[pid], string(role)) && !(listed && role == model.RoleArtist) {
				continue
			}
			names, renamed := []string{}, false
			for _, c := range credits {
				if c.Role != role {
					continue
				}
				name := c.Name
				if was := snap.CreditedAs[string(c.ArtistPID)]; was != "" && identity.NameKey(was) != identity.NameKey(name) {
					name, renamed = was, true
				}
				names = append(names, name)
			}
			if renamed {
				batch = append(batch, model.ItemCreditEdit{ItemPID: model.PID(pid), Role: role, Names: names})
			}
		}
	}
	if len(batch) == 0 {
		return nil
	}
	if err := l.stopHere("names"); err != nil {
		return err
	}
	_, err := l.lib.SetCreditsBatch(ctx, batch, waxbin.CreditEditOptions{Force: true, Source: model.SourceTag})
	return classify(err)
}

// sortNamesBack gives undone songs the sort name of their artist again, which went with
// the artist's name: the one somebody gave the artist, else what the songs that credit
// the artist alone said, which is the files' to say again then. WaxBin has no write of it
// but the artist's own, into the files of all songs they are first credited in, so an
// artist whom others credit is left out, and one whom the songs spell in two ways.
func (l *Ingest) sortNamesBack(ctx context.Context, snap reviewSnapshot, pids []model.PID, said *undoWords) error {
	type spelled struct {
		now, alone, all []string
		lost            bool
	}
	artists := map[model.PID]*spelled{}
	for _, pid := range pids {
		it, err := l.lib.Get(ctx, pid)
		if KindOf(classify(err)) == KindNotFound {
			continue
		}
		if err != nil {
			return classify(err)
		}
		if it.Kind != model.KindTrack || it.ArtistPID == "" {
			continue
		}
		credits, err := l.lib.Credits(ctx, pid)
		if err != nil {
			return classify(err)
		}
		a := artists[it.ArtistPID]
		if a == nil {
			a = &spelled{}
			artists[it.ArtistPID] = a
		}
		sort := cmp.Or(it.ArtistSort, snap.Sorts[string(pid)])
		a.now, a.all, a.lost = append(a.now, it.ArtistSort), append(a.all, sort), a.lost || sort != it.ArtistSort
		if len(creditNames(credits, model.RoleArtist)) == 1 {
			a.alone = append(a.alone, sort)
		}
	}
	for _, artist := range slices.Sorted(maps.Keys(artists)) {
		a := artists[artist]
		rows, err := l.lib.EntityCuration(ctx, model.MergeArtist, artist)
		if err != nil {
			return classify(err)
		}
		opts, sort, given := entityEditAs(model.SourceTag, "", true, true), a.all[0], false
		if i := slices.IndexFunc(rows, func(r model.EntityCuration) bool { return r.Field == "sort" && r.Value != "" }); i >= 0 {
			if r := rows[i]; r.Locked && r.LockSource == model.SourceTag {
				// A try that stopped had it locked.
				a.lost = true
			} else {
				sort, given = r.Value, true
				opts = waxbin.EntityEditOptions{Force: true, Source: r.Source, Provider: r.Provider, WriteBack: true}
			}
		}
		if !given {
			if len(a.alone) > 0 {
				sort = a.alone[0]
			}
			if slices.Contains(a.all, "") || slices.ContainsFunc(a.alone, func(s string) bool { return s != sort }) ||
				len(a.alone) == 0 && slices.ContainsFunc(a.all, func(s string) bool { return s != sort }) {
				continue
			}
		}
		if !a.lost || slices.ContainsFunc(a.now, func(s string) bool { return s != "" && s != sort }) {
			continue
		}
		if others, err := l.entityHoldsOthers(ctx, model.MergeArtist, artist, pids); err != nil {
			return classify(err)
		} else if others {
			continue
		}
		if err := l.stopHere("sort name"); err != nil {
			return err
		}
		_, err = l.lib.EditEntity(ctx, model.MergeArtist, artist, map[string]string{"sort": sort}, opts)
		w, err := l.tagWarnings(ctx, said.readers, err)
		said.add(w...)
		if err == nil && !given {
			if err = l.stopHere("sort name's row"); err == nil {
				err = l.lib.UnlockEntity(ctx, model.MergeArtist, artist, "sort")
			}
		}
		if err != nil {
			return classify(err)
		}
	}
	return nil
}

// hasFile reports whether an item has a file to write: one deleted here since
// outlives its own.
func (l *Ingest) hasFile(ctx context.Context, pid model.PID) bool {
	it, err := l.lib.Get(ctx, pid)
	return err == nil && len(it.Path) > 0
}

// sayTrashed names each song that is in the trash with what the decision wrote
// in its file, which a restore reads back. One deleted for good leaves none.
func (l *Ingest) sayTrashed(ctx context.Context, entry *wdb.ReviewEntry, snap reviewSnapshot, said *undoWords) error {
	var gone []model.PID
	for _, pid := range snap.tracks() {
		_, wrote := snap.Artists[pid]
		_, cover := snap.Covers[pid]
		wrote = wrote || cover || len(snap.Tags[pid]) > 0 || len(snap.Credits[pid]) > 0
		for field, before := range snap.Items[pid] {
			wrote = wrote || snap.Applying[pid][field] != before
		}
		if it, err := l.lib.Get(ctx, model.PID(pid)); wrote && err == nil && len(it.Path) == 0 {
			gone = append(gone, it.PID)
		}
	}
	if len(gone) == 0 {
		return nil
	}
	rows, err := l.lib.RestorableTrash(ctx, gone)
	if err != nil {
		return classify(err)
	}
	for _, pid := range gone {
		said.add(said.readers.word(func(reader *UserCtx) string {
			for _, row := range rows[pid] {
				if reader == nil || reader.Admin || libraryGranted(reader, row.LibraryPID) {
					return filepath.Base(row.OrigDisplay) + ": in the trash, so its file keeps the " + snap.gaver(entry) + "'s tags, and restoring it brings them back"
				}
			}
			return ""
		}))
	}
	return nil
}

// sayUnwritable names each track whose file keeps what the decision wrote, no
// library of the unit taking writes now. A file still owed those values never
// took them.
func (l *Ingest) sayUnwritable(ctx context.Context, snap reviewSnapshot, said *undoWords) {
	why := "its library is read-only"
	if l.Settings.ServerReadOnly() {
		why = errServerReadOnly().Error()
	}
	for _, pid := range snap.tracks() {
		it, err := l.lib.Get(ctx, model.PID(pid))
		if err != nil || len(it.Path) == 0 {
			continue
		}
		drift, err := l.itemWriteDrift(ctx, it)
		if err != nil {
			continue
		}
		owed := func(key string) bool { return drift.unsynced || slices.Contains(drift.owed, key) }
		now, keeps := applyFields(it), false
		for field, before := range snap.Items[pid] {
			wrote, ok := snap.Applying[pid][field]
			if field == sortFields["title"] || field == sortFields["album"] {
				// Its name tells.
				continue
			}
			// One a stopped undo put back in the catalog is owed for that.
			keeps = keeps || ok && wrote != before && (now[field] != wrote || !owed(field))
		}
		for key := range snap.Tags[pid] {
			keeps = keeps || !owed(model.TagLockField(key))
		}
		if _, listed := snap.Artists[pid]; listed {
			keeps = keeps || !owed("artist") && !owed(model.CreditField(model.RoleArtist))
		}
		for role, doc := range snap.Credits[pid] {
			keeps = keeps || !sameArtists(doc.Wrote, doc.Names) && !owed(model.CreditField(role)) && !owed(string(role))
		}
		if !keeps {
			continue
		}
		said.add(said.readers.word(func(reader *UserCtx) string {
			if reader != nil && !reader.Admin {
				if _, ok := l.itemInReach(ctx, reader, it.PID); !ok {
					return ""
				}
			}
			return filepath.Base(string(it.Path)) + ": tags not written: " + why
		}))
	}
}

// restoreProvided gives the restored values of locked fields where they came from
// again, each under its lock, in the catalog alone: a person's typing, or an earlier
// approval. An unlocked genre a provider gave is that one's again too, or no later
// match would take it away.
// batch is the restore as written, whose values these are again, so the
// entities they key stay where it put them.
func (l *Ingest) restoreProvided(ctx context.Context, snap reviewSnapshot, batch []model.ItemFieldEdit) error {
	type as struct {
		from, by reviewAttribution
		locked   bool
	}
	again := map[as][]model.ItemFieldEdit{}
	for _, e := range batch {
		pid := string(e.ItemPID)
		doc, listed := snap.Artists[pid]
		fields := map[as]map[string]string{}
		for field, value := range e.Fields {
			by, locked := snap.Locked[pid][field]
			a := as{snap.Provided[pid][field], by, locked}
			if field == "artist" && listed {
				a = as{doc.Provided, doc.LockedBy, doc.Locked}
			}
			if a.from == (reviewAttribution{}) || a.from.Source == model.SourceTag {
				continue
			}
			if fields[a] == nil {
				fields[a] = map[string]string{}
			}
			fields[a][field] = value
		}
		for a, f := range fields {
			again[a] = append(again[a], model.ItemFieldEdit{ItemPID: e.ItemPID, Fields: f})
		}
	}
	for a, edits := range again {
		if _, err := l.lib.EditItemsFields(context.WithoutCancel(ctx), edits, waxbin.EditOptions{
			Lock: model.LockOf(a.locked), LockBy: a.by.holder(), Force: true, Source: a.from.Source, Provider: a.from.Provider,
		}); err != nil {
			return classify(err)
		}
	}
	return nil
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
