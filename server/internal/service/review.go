package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

// waxbinTagOpts builds the tag edit options the unofficial mark uses:
// always forced (the mark must land over an earlier lock), locked when
// setting so scans and enrichment respect it, and written to the files
// when writeBack says so.
func waxbinTagOpts(lock, writeBack bool) waxbin.TagEditOptions {
	return waxbin.TagEditOptions{Lock: model.LockOf(lock), Force: true, WriteBack: writeBack}
}

// ReviewEntryDTO is the API-facing entry summary.
type ReviewEntryDTO struct {
	ID          string
	Kind        string
	Status      string
	MediaType   string
	Origin      string
	Title       string
	Artist      string
	TrackCount  int
	LibraryPID  string
	UploadedBy  string
	Identifying bool
	// IdentifyState is where an identifying entry's job stands
	// (identifyQueued, identifyRunning, identifyRetrying), empty when
	// the entry is not identifying.
	IdentifyState string
	// IdentifyFailure is why the last identification ended with no
	// answer (wdb.IdentifyExhausted), empty for none and while
	// identifying.
	IdentifyFailure string
	Best            *CandidateSummaryDTO
	AppliedMBID     string
	CreatedAt       time.Time
	DecidedAt       time.Time
	DecidedBy       string
	// DuplicateCount is how many of the unit's files arrived carrying a
	// duplicate warning.
	DuplicateCount int
	// Revertible says the caller may revert or reopen the entry now.
	Revertible bool
	// ArtHash is the version of the unit's picture, empty for none.
	// ArtPID is the item or album whose cover it is, empty for the
	// entry's own rendition of the picture its staged files carry.
	ArtPID  string
	ArtHash string
	// FiledName is what a decision that filed the track under the
	// suggested name filed it as, nil otherwise.
	FiledName *ReviewNameDTO
	// CoverOwed is where the release's cover stands that some of an applied
	// entry's tracks still wait for, nil for none.
	CoverOwed *CoverOwedDTO
}

// CoverOwedDTO is a cover on its way: the source that did not answer last,
// and when it is asked again, all empty while nothing went wrong.
type CoverOwedDTO struct {
	Provider, ProviderName string
	NextTryAt              time.Time
}

// ReviewNameDTO is an artist and a title a track reads.
type ReviewNameDTO struct {
	Artist string
	Title  string
}

// CandidateSummaryDTO is the ranked best in one line.
type CandidateSummaryDTO struct {
	MBID          string
	Title         string
	Artist        string
	Year          int
	SimilarityPct float64
	InLibrary     *InLibraryDTO
}

// InLibraryDTO is what the library holds of a candidate's album: heldAsRelease,
// heldAsEdition or heldAsAlbum, how many of its tracks the caller sees, and how
// many of the entry's files pair to one of them.
type InLibraryDTO struct {
	Match      string
	TrackCount int
	HeldTracks int
}

// ReviewSearchDTO is what an entry's last search asked and what came of it.
type ReviewSearchDTO struct {
	Provider, ProviderName string
	Artist, Album, Title   string
	Outcome                string
	Count                  int
	Unchanged              bool
	EndedAt                time.Time
}

// ReviewDetailDTO adds the stored evidence.
type ReviewDetailDTO struct {
	ReviewEntryDTO
	// UploadedByName is the submitting account's display name, or its
	// username without one; empty when the account is gone.
	UploadedByName string
	Tracks         []reviewTrackDoc
	Candidates     []reviewCandidateDoc
	// CandidateArt is the hash of the cover each candidate shows, its
	// release's else its release group's, by index, "" where none is
	// held.
	CandidateArt []string
	// InLibrary is what the library holds of each candidate's album, by
	// index, nil where it holds none.
	InLibrary []*InLibraryDTO
	// Returned says an undo took files of the entry out of the library and
	// staged them again (returned).
	Returned bool
	// IdentifyDeclined says the submission asked not to be identified,
	// which is what tells an empty candidate list apart from a search
	// that came back empty.
	IdentifyDeclined bool
	// AcceptBestWithheld is why a pending entry that asked to take its
	// best match waits ("below-floor", "ambiguous", "no-candidates");
	// empty otherwise, and while it is being identified.
	AcceptBestWithheld string
	// MediumFixed says a file of the unit is in the library, so a
	// decision naming another medium is refused.
	MediumFixed bool
	// LastSearch is what the last search that ended asked, nil before one.
	LastSearch *ReviewSearchDTO
	// Override is what the last re-identify searched for; nil when
	// nothing was typed.
	Override *ReviewOverrideDTO
	// Suggested is what the matching parse read out of a loose
	// acquisition's source title. A suggestion, never a claim about the
	// files; Override supersedes it.
	Suggested *ReviewOverrideDTO
	// SuggestedName is what the entry's track reads once filed under the
	// suggested name, nil where the entry offers no suggestion.
	SuggestedName *ReviewNameDTO
	// Warnings are what the decision that stands could not do, as the
	// entry's uploader may read it, whoever reads the entry.
	Warnings []string
	// ApplyFailed is why what a pending entry was to do without review,
	// apply its match or import itself, was not done, empty when nothing
	// was tried or it waits.
	ApplyFailed string
}

// ReviewStatsDTO mirrors the calibration surface: entry counts by status
// plus the auto-apply calibration counters.
type ReviewStatsDTO struct {
	Pending             int
	Identifying         int
	Applied             int
	AutoApplied         int
	AsIs                int
	Unofficial          int
	Skipped             int
	Reverted            int
	RevertedAutoApplied int
	// Decided is every status but pending: the size of the "decided"
	// listing.
	Decided int
}

func reviewDTO(e wdb.ReviewEntry) ReviewEntryDTO {
	dto := ReviewEntryDTO{
		ID:          e.ID,
		Kind:        e.Kind,
		Status:      e.Status,
		MediaType:   e.MediaType,
		Origin:      e.Origin,
		Title:       e.Title,
		Artist:      e.Artist,
		TrackCount:  e.TrackCount,
		LibraryPID:  e.LibraryPID,
		UploadedBy:  e.UploadedBy,
		Identifying: e.Identifying,
		AppliedMBID: e.AppliedMBID,
		CreatedAt:   time.Unix(0, e.CreatedAtNS).UTC(),
		DecidedBy:   e.DecidedBy,
	}
	if !e.Identifying {
		dto.IdentifyFailure = e.IdentifyFailure
	}
	if e.DecidedAtNS > 0 {
		dto.DecidedAt = time.Unix(0, e.DecidedAtNS).UTC()
	}
	if e.BestMBID != "" {
		dto.Best = &CandidateSummaryDTO{
			MBID: e.BestMBID, Title: e.BestTitle, Artist: e.BestArtist,
			Year: e.BestYear, SimilarityPct: e.BestSimilarity,
		}
	}
	dto.FiledName = filedName(e)
	return dto
}

// filedName is what e's decision filed its track as under the suggested
// name, read off the payload the row already carries. Only an as-is or
// unofficial decision files one, so no other entry's payload is parsed for it.
func filedName(e wdb.ReviewEntry) *ReviewNameDTO {
	switch e.Status {
	case reviewAsIs, reviewUnofficial:
	default:
		return nil
	}
	var payload struct {
		Filed *reviewName `json:"filed"`
	}
	if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil || payload.Filed == nil {
		return nil
	}
	return &ReviewNameDTO{Artist: payload.Filed.Artist, Title: payload.Filed.Title}
}

// ListReviewQueue pages entries: administrators see everything, other
// callers their own uploads' entries.
func (l *Ingest) ListReviewQueue(ctx context.Context, uc *UserCtx, status, cursor string, limit int) ([]ReviewEntryDTO, string, error) {
	uploader := reviewScope(uc)
	beforeNS, beforeID, err := decodeTimeCursor(cursor)
	if err != nil {
		return nil, "", errInvalid("bad cursor")
	}
	rows, err := l.db.ListReviewEntries(ctx, status, uploader, beforeNS, beforeID, limit)
	if err != nil {
		return nil, "", &Error{Kind: KindInternal, Err: err}
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	dups, err := l.db.DuplicateCountsByEntry(ctx, ids)
	if err != nil {
		return nil, "", &Error{Kind: KindInternal, Err: err}
	}
	// Whether a skipped import can reopen rests on its staged files: one
	// read for the page.
	var skipped []string
	for _, r := range rows {
		if r.Status == reviewSkipped && r.Kind == reviewKindImport {
			skipped = append(skipped, r.ID)
		}
	}
	uploads, err := l.db.ListUploadsByReviewEntries(ctx, skipped)
	if err != nil {
		return nil, "", &Error{Kind: KindInternal, Err: err}
	}
	covers, err := l.coversOwed(ctx, rows...)
	if err != nil {
		return nil, "", &Error{Kind: KindInternal, Err: err}
	}
	art := l.entriesArt(ctx, uc, rows)
	states, err := l.identifyStates(ctx, rows...)
	if err != nil {
		return nil, "", &Error{Kind: KindInternal, Err: err}
	}
	out := make([]ReviewEntryDTO, 0, len(rows))
	best := l.heldBests(ctx, uc, rows...)
	for _, r := range rows {
		dto := reviewDTO(r)
		dto.Best = cmp.Or(best[r.ID], dto.Best)
		dto.IdentifyState, dto.CoverOwed = states[r.ID], covers[r.ID]
		dto.ArtPID, dto.ArtHash = art[r.ID].ref, art[r.ID].hash
		dto.DuplicateCount = dups[r.ID]
		dto.Revertible = mayUndo(uc, &r, func() bool { return l.stagedFilesGone(uploads[r.ID]) })
		out = append(out, dto)
	}
	next := ""
	if len(rows) == limit {
		last := rows[len(rows)-1]
		next = encodeTimeCursor(last.CreatedAtNS, last.ID)
	}
	return out, next, nil
}

// identifyStates reads where the identifying entries' jobs stand, in one
// read: running while a run holds the lease, retrying while a failed
// attempt holds it back, queued otherwise (with no job too). An entry
// not identifying is absent.
func (l *Ingest) identifyStates(ctx context.Context, rows ...wdb.ReviewEntry) (map[string]string, error) {
	var ids []string
	for _, r := range rows {
		if r.Identifying {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	jobs, err := l.db.MatchJobs(ctx, ids)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixNano()
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		job := jobs[id]
		switch {
		case job.LeaseUntilNS > now:
			out[id] = identifyRunning
		case job.NextAtNS > now:
			out[id] = identifyRetrying
		default:
			out[id] = identifyQueued
		}
	}
	return out, nil
}

// coversOwed is where the covers stand that the applied ones of rows owe
// their tracks, by entry, in one read: the source that did not answer, of the
// track due first.
func (l *Ingest) coversOwed(ctx context.Context, rows ...wdb.ReviewEntry) (map[string]*CoverOwedDTO, error) {
	var ids []string
	for _, r := range rows {
		if r.Status == reviewApplied || r.Status == reviewAutoApplied {
			ids = append(ids, r.ID)
		}
	}
	owed, err := l.db.OwedLookupsOf(ctx, wdb.OwedCover, ids...)
	if err != nil {
		return nil, err
	}
	out := map[string]*CoverOwedDTO{}
	for _, o := range owed {
		if out[o.EntryID] == nil {
			out[o.EntryID] = &CoverOwedDTO{}
		}
		if dto := out[o.EntryID]; o.LastSource != "" && dto.Provider == "" {
			dto.Provider, dto.ProviderName = o.LastSource, l.Enrichment.ProviderName(o.LastSource)
			dto.NextTryAt = time.Unix(0, o.NextAtNS).UTC()
		}
	}
	return out, nil
}

// reviewEntryForCaller loads an entry the caller may see.
func (l *Ingest) reviewEntryForCaller(ctx context.Context, uc *UserCtx, id string) (wdb.ReviewEntry, error) {
	e, err := l.db.ReviewEntryByID(ctx, id)
	if errors.Is(err, wdb.ErrNotFound) {
		return wdb.ReviewEntry{}, errNotFound("no such review entry")
	}
	if err != nil {
		return wdb.ReviewEntry{}, &Error{Kind: KindInternal, Err: err}
	}
	if !uc.Admin && e.UploadedBy != uc.ID {
		return wdb.ReviewEntry{}, errNotFound("no such review entry")
	}
	return e, nil
}

// GetReviewEntry reads one entry with its evidence.
func (l *Ingest) GetReviewEntry(ctx context.Context, uc *UserCtx, id string) (ReviewDetailDTO, error) {
	e, err := l.reviewEntryForCaller(ctx, uc, id)
	if err != nil {
		return ReviewDetailDTO{}, err
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
		return ReviewDetailDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	states, err := l.identifyStates(ctx, e)
	if err != nil {
		return ReviewDetailDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	// Someone is looking: its covers go ahead of the worker's other work.
	l.coversOpened(&e, payload.Candidates)
	detail := ReviewDetailDTO{
		ReviewEntryDTO:   reviewDTO(e),
		Tracks:           payload.Tracks,
		Candidates:       payload.Candidates,
		IdentifyDeclined: payload.IdentifyDeclined,
		MediumFixed:      l.mediumFixed(ctx, &payload),
		// Decorated here, never written to the payload: identification
		// and auto-apply compare its text.
		CandidateArt: l.candidateArt(payload.Candidates),
	}
	if held, err := l.heldChoice(ctx, uc, &e, &payload); err != nil {
		l.log.Warn("reading what the library holds of an entry's candidates", "entry", e.ID, "err", err)
	} else if held.marks != nil {
		detail.InLibrary, detail.Best = held.marks, held.summary(&payload)
		l.heldOpened(ctx, &e, &payload, held.missing)
	}
	detail.IdentifyState = states[e.ID]
	covers, err := l.coversOwed(ctx, e)
	if err != nil {
		return ReviewDetailDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	detail.CoverOwed = covers[e.ID]
	// The caller passed reviewEntryForCaller, so it is the entry's
	// submitter or an administrator: the name goes to no one else.
	if e.UploadedBy != "" {
		if u, err := l.db.UserByID(ctx, e.UploadedBy); err == nil && u != nil {
			detail.UploadedByName = cmp.Or(u.DisplayName, u.Username)
		}
	}
	switch {
	case e.Status != reviewPending:
		detail.Warnings = payload.Warnings
	case !e.Identifying:
		detail.AcceptBestWithheld, detail.ApplyFailed = payload.AcceptBestWithheld, payload.ApplyFailed
	}
	if o := payload.Override; o != nil {
		detail.Override = &ReviewOverrideDTO{
			Artist: o.Artist, Album: o.Album, Title: o.Title,
		}
	}
	if s := payload.Suggested; s != nil {
		detail.Suggested = &ReviewOverrideDTO{
			Artist: s.Artist, Album: s.Album, Title: s.Title,
		}
	}
	if s := payload.LastSearch; s != nil {
		detail.LastSearch = &ReviewSearchDTO{
			Provider: s.Provider, ProviderName: providers.DisplayName(s.Provider),
			Artist: s.Artist, Album: s.Album, Title: s.Title,
			Outcome: s.Outcome, Count: s.Count, Unchanged: s.Unchanged, EndedAt: s.EndedAt,
		}
	}
	var uploads []wdb.Upload
	if e.Origin == reviewOriginUpload || e.Origin == reviewOriginAcquire {
		rows, err := l.db.ListUploadsByReviewEntry(ctx, e.ID)
		if err != nil {
			return ReviewDetailDTO{}, &Error{Kind: KindInternal, Err: err}
		}
		uploads = rows
	}
	// Read before the tracks below are cut for the wire: what the track
	// reads filed under the suggested name, off its staged tags or its
	// item.
	if name := suggestedNameFor(&payload); name != nil && len(payload.Tracks) > 0 {
		reads := l.previewName(ctx, uc, *name, payload.Tracks[0], uploads)
		detail.SuggestedName = &ReviewNameDTO{Artist: reads.Artist, Title: reads.Title}
	}
	// Each file's upload says whether it arrived duplicating the
	// library, matched on the staged path before the paths are cut to
	// base names.
	for _, r := range uploads {
		if r.DuplicatePID == "" {
			continue
		}
		detail.DuplicateCount++
		for i := range detail.Tracks {
			if detail.Tracks[i].Path == r.StagingPath {
				detail.Tracks[i].Duplicate = l.duplicateFor(ctx, uc, r.DuplicatePID, r.DuplicateKind)
			}
		}
	}
	// Staged paths are private server layout, and where the library
	// keeps its files is the administrators' to read: everyone else
	// gets the base name. An uploaded or downloaded file is named alone
	// for administrators too: its staging path is gone once it lands,
	// and where it landed is the item's to say. A copy that joined an
	// item the reader cannot see does not name it, as its duplicate
	// warning does not. The payload stores bare catalog pids - its
	// internal consumers cast them straight to model.PID - while the
	// wire carries type-prefixed pids everywhere, so a cataloged track's
	// pid is prefixed on the way out; served bare, the review screen's
	// own edit door pushed a location nothing could resolve. An entry
	// whose media type maps to no kind keeps its pid bare rather than
	// guessing a prefix: the kind fallback is tr-, and tr-<book pid> is
	// the same broken door.
	kind, kindKnown := kindForMediaType(e.MediaType)
	prefix := prefixForKind(kind)
	staged := e.Origin == reviewOriginUpload || e.Origin == reviewOriginAcquire
	items := make([]string, len(detail.Tracks))
	for i := range detail.Tracks {
		tr := &detail.Tracks[i]
		if tr.PID == "" || !uc.Admin || staged {
			tr.Path = filepath.Base(tr.Path)
		}
		if tr.PID != "" && tr.Joined && !uc.Admin {
			if _, ok := l.itemInReach(ctx, uc, model.PID(tr.PID)); !ok {
				tr.PID = ""
			}
		}
		items[i] = tr.PID
		if _, _, ok := parseAPIPID(tr.PID); tr.PID != "" && !ok && kindKnown {
			tr.PID = apiPID(prefix, model.PID(tr.PID))
		}
		tr.Tags = nil
		tr.Fingerprint = ""
	}
	l.markGone(ctx, detail.Tracks, items)
	detail.Revertible = mayUndo(uc, &e, func() bool { return l.stagedFilesGone(uploads) })
	detail.Returned = returned(uploads)
	detail.ArtPID, detail.ArtHash = l.entryArt(ctx, uc, e)
	return detail, nil
}

// markGone marks the tracks whose items, by index, "" for none, are deleted or
// were folded away since, in one read. One that fails marks none.
func (l *Ingest) markGone(ctx context.Context, tracks []reviewTrackDoc, items []string) {
	pids := itemPIDs(slices.DeleteFunc(slices.Clone(items), func(pid string) bool { return pid == "" }))
	if len(pids) == 0 {
		return
	}
	views, err := l.lib.GetMany(ctx, pids)
	if err != nil {
		l.log.Warn("reading whether an entry's songs are still there", "err", err)
		return
	}
	there := map[string]bool{}
	for _, it := range views {
		there[string(it.PID)] = !archived(it)
	}
	for i, pid := range items {
		tracks[i].Gone = pid != "" && !there[pid]
	}
}

// mayUndo reports whether uc may revert or reopen e now, as
// RevertReviewEntry would. The caller is an administrator, the entry's
// decider, or the uploader of an entry nobody decided. A decision reverts where
// it left something to take back (canTakeBack), and a skipped entry reopens, an
// import's while its staged files stand. What only the catalog knows, a later
// decision over the same tracks or files that are gone, is not asked after.
// filesGone is asked only for a skipped import.
func mayUndo(uc *UserCtx, e *wdb.ReviewEntry, filesGone func() bool) bool {
	if uc == nil || (!uc.Admin && (e.UploadedBy != uc.ID || (e.DecidedBy != uc.ID && e.DecidedBy != ""))) {
		return false
	}
	switch e.Status {
	case reviewApplied, reviewAutoApplied, reviewAsIs, reviewUnofficial:
		return canTakeBack(e)
	case reviewSkipped:
		return e.Kind != reviewKindImport || !filesGone()
	}
	return false
}

// returned reports whether an undo took a file of uploads out of the library
// and staged it again, which then never expires.
func returned(uploads []wdb.Upload) bool {
	return slices.ContainsFunc(uploads, func(u wdb.Upload) bool { return u.State == uploadStaged && u.ExpiresAtNS == 0 })
}

// mayDiscard refuses uc the staged files of uploads where one was in the library:
// it goes for good, which wants the right a delete there does. Its uploader can
// still decide on it again.
func mayDiscard(uc *UserCtx, uploads []wdb.Upload) error {
	if uc.Admin || uc.Delete || !returned(uploads) {
		return nil
	}
	return &Error{Kind: KindForbidden, Msg: "these files were in the library, and this account cannot delete library items"}
}

// stagedFilesGone reports whether an import entry's staged files are
// gone, read off its uploads: one discarded, still receiving, or staged
// with its folder missing. A file already moved into the library is no
// loss.
func (l *Ingest) stagedFilesGone(uploads []wdb.Upload) bool {
	for _, u := range uploads {
		switch u.State {
		case uploadImported:
		case uploadStaged:
			if _, err := os.Stat(filepath.Join(l.stagingDir, u.ID)); err != nil {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// entryDTO is e as uc reads it, revertible and art filled.
func (l *Ingest) entryDTO(ctx context.Context, uc *UserCtx, e wdb.ReviewEntry) ReviewEntryDTO {
	dto := reviewDTO(e)
	dto.Best = cmp.Or(l.heldBests(ctx, uc, e)[e.ID], dto.Best)
	states, err := l.identifyStates(ctx, e)
	if err != nil {
		l.log.Warn("reading an entry's identify job", "entry", e.ID, "err", err)
	}
	dto.IdentifyState = states[e.ID]
	covers, err := l.coversOwed(ctx, e)
	if err != nil {
		l.log.Warn("reading the covers an entry is owed", "entry", e.ID, "err", err)
	}
	dto.CoverOwed = covers[e.ID]
	dto.ArtPID, dto.ArtHash = l.entryArt(ctx, uc, e)
	dto.Revertible = l.mayUndoNow(ctx, uc, &e)
	return dto
}

// mayUndoNow is mayUndo reading the entry's uploads where it asks of them.
func (l *Ingest) mayUndoNow(ctx context.Context, uc *UserCtx, e *wdb.ReviewEntry) bool {
	return mayUndo(uc, e, func() bool {
		rows, err := l.db.ListUploadsByReviewEntry(ctx, e.ID)
		return err != nil || l.stagedFilesGone(rows)
	})
}

// claimEntry holds an entry for one change at a time - a decision, a
// revert, a new search, a discard - so a second does not read the
// first's half-done state as its own; ok is false while another holds it.
// A track is held the same way, by its pid (holdTracks). A declined import
// the claim held off goes once it is released.
func (l *Ingest) claimEntry(id string) (release func(), ok bool) { return l.claim(id, struct{}{}) }

func (l *Ingest) claim(id string, by any) (release func(), ok bool) {
	if _, busy := l.deciding.LoadOrStore(id, by); busy {
		return nil, false
	}
	return func() {
		l.deciding.Delete(id)
		if _, owed := l.heldOff.LoadAndDelete(id); owed {
			l.importLater([]string{id})
		}
	}, true
}

// payment is the claim on an entry whose tracks are getting what its approval
// owed them. done closes as it ends, and wanted asks it to end soon.
type payment struct {
	done   chan struct{}
	wanted atomic.Bool
}

// claimToPay is claimEntry for a payment, which waits as untilFree does.
func (l *Ingest) claimToPay(id string) (p *payment, release func(), ok bool) {
	p = &payment{done: make(chan struct{})}
	for l.untilFree(id) {
		if free, ok := l.claim(id, p); ok {
			return p, func() { free(); close(p.done) }, true
		}
	}
	return nil, nil, false
}

// claimGrace is how long a payment waits for a decision to let go: one shows
// what it owes a moment before it does.
const claimGrace = time.Second

// untilFree waits for whoever holds an entry or a track: a decision for
// claimGrace, another payment its turn, since an approval's cover and its
// credits come at much the same time. It reports whether nobody holds it.
func (l *Ingest) untilFree(id string) bool {
	for began := time.Now(); ; {
		by, held := l.deciding.Load(id)
		if !held {
			return true
		}
		if other, paying := by.(*payment); paying {
			if other.wanted.Load() || !other.over(undoWait-time.Since(began)) {
				return false
			}
			continue
		}
		if time.Since(began) > claimGrace {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// over waits for the payment to end, for wait at most, and reports whether it
// did.
func (p *payment) over(wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-p.done:
		return true
	case <-timer.C:
		return false
	}
}

// undoWait is how long an undo waits for a payment under way.
const undoWait = 5 * time.Second

// claimToUndo is claimEntry for an undo, which waits for a payment under way
// where it would be refused over a decision.
func (l *Ingest) claimToUndo(ctx context.Context, id string) (release func(), ok bool) {
	limit := time.NewTimer(undoWait)
	defer limit.Stop()
	for {
		if release, ok := l.claimEntry(id); ok {
			return release, true
		}
		by, held := l.deciding.Load(id)
		if !held {
			continue
		}
		p, paying := by.(*payment)
		if !paying {
			return nil, false
		}
		p.wanted.Store(true)
		select {
		case <-p.done:
		case <-limit.C:
			return nil, false
		case <-ctx.Done():
			return nil, false
		}
	}
}

// holdTracks holds the tracks a decision or an undo of an entry writes over,
// so no other entry's does until release, and first takes back what another
// entry's stopped decision left on them: written over, that could no longer
// be told apart and taken off. The other entry then waits as it did. ready,
// where given, is asked once the tracks are held and nothing is written yet.
func (l *Ingest) holdTracks(ctx context.Context, entryID string, pids []string, ready func() error) (_ func(), err error) {
	var held []func()
	release := func() {
		for _, r := range held {
			r()
		}
	}
	hold := func(id string) bool {
		r, ok := l.claimEntry(id)
		if ok {
			held = append(held, r)
		}
		return ok
	}
	defer func() {
		if err != nil {
			release()
		}
	}()
	for _, pid := range distinctIDs(pids) {
		if !hold(pid) {
			return nil, errEntryBusy()
		}
	}
	if ready != nil {
		if err := ready(); err != nil {
			return nil, err
		}
	}
	stopped, err := l.db.StoppedDecisions(ctx, entryID)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	for _, s := range stopped {
		var snap reviewSnapshot
		if json.Unmarshal([]byte(s.Snapshot), &snap) != nil || !slices.ContainsFunc(pids, snap.names) {
			continue
		}
		if !hold(s.ID) {
			return nil, errEntryBusy()
		}
		e, err := l.db.ReviewEntryByID(ctx, s.ID)
		if err != nil {
			return nil, &Error{Kind: KindInternal, Err: err}
		}
		if e.Status != reviewPending {
			continue
		}
		said := &undoWords{readers: decisionReaders{one: true}}
		if err := l.undoFailedApply(ctx, &e, said); err != nil {
			return nil, err
		}
		// The entry waits, which shows none.
		for _, w := range l.undone(ctx, said) {
			l.log.Info("taking back a stopped decision", "entry", e.ID, "warning", w.said)
		}
	}
	return release, nil
}

// errEntryBusy answers a change to an entry another is still making,
// with the reason a client words itself: the sentence names nothing of
// the entry.
func errEntryBusy() error {
	return &Error{Kind: KindConflict, Msg: "the entry is being decided; ask again shortly",
		Params: map[string]string{"reason": "busy"}}
}

// isEntryBusy reports whether err is errEntryBusy's.
func isEntryBusy(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Params["reason"] == "busy"
}

// errEntryDecided refuses a change to an entry already decided, with the
// reason a client words itself: the sentence names nothing of the entry.
func errEntryDecided() error {
	return &Error{Kind: KindConflict, Msg: "the entry is already decided",
		Params: map[string]string{"reason": "decided"}}
}

// DecideReviewEntry applies one decision to a pending entry. Once it
// starts it finishes, whether or not the client is still there for the
// answer: stopping between moving the files and recording them would
// leave them landed under an entry that says they never did. With
// useSuggested, an as-is import as music writes the artist and title the
// entry suggests onto its tracks once they land, as a metadata edit does.
// An unofficial one writes them unless useSuggested is false. A file lies where
// the names its decision gives it put it, or where its delivered tags do while
// another file has that place.
func (l *Ingest) DecideReviewEntry(ctx context.Context, uc *UserCtx, id, action, candidateMBID, mediaType string, useSuggested *bool) (ReviewEntryDTO, DecisionWords, error) {
	e, said, err := l.decideReviewEntry(ctx, uc, id, action, candidateMBID, mediaType, useSuggested, false)
	if err != nil {
		return ReviewEntryDTO{}, said, err
	}
	return l.entryDTO(ctx, uc, e), said, nil
}

// decideReviewEntry is DecideReviewEntry answering the decided row, which
// a bulk decision reads nothing of. many says it is one of a bulk's.
func (l *Ingest) decideReviewEntry(ctx context.Context, uc *UserCtx, id, action, candidateMBID, mediaType string, useSuggested *bool, many bool) (wdb.ReviewEntry, DecisionWords, error) {
	release, ok := l.claimEntry(id)
	if !ok {
		return wdb.ReviewEntry{}, DecisionWords{}, errEntryBusy()
	}
	defer release()
	ctx, cancel := l.untilShutdown(ctx)
	defer cancel()
	e, err := l.reviewEntryForCaller(ctx, uc, id)
	if err != nil {
		return wdb.ReviewEntry{}, DecisionWords{}, err
	}
	if e.Status != reviewPending {
		return wdb.ReviewEntry{}, DecisionWords{}, errEntryDecided()
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
		return wdb.ReviewEntry{}, DecisionWords{}, &Error{Kind: KindInternal, Err: err}
	}
	// A person deciding takes the entry from an auto-apply waiting for
	// the catalog, whether their decision stands or fails.
	dropsWait := payload.WaitingApply != ""
	if err := l.writeDroppedWait(ctx, &e, &payload); err != nil {
		return wdb.ReviewEntry{}, DecisionWords{}, &Error{Kind: KindInternal, Err: err}
	}
	decided := false
	if dropsWait {
		// One that fails leaves the entry waiting for a person: it counts.
		defer func() {
			if !decided {
				l.notifyReview(ctx, e.ID, e.UploadedBy, e.Origin, reviewMayJoin)
			}
		}()
	}

	// Whether the decision files the tracks under the suggested name: an
	// as-is one where asked to, an unofficial one unless asked not to.
	suggested := action == "unofficial"
	if useSuggested != nil {
		suggested = *useSuggested
	}
	// Ahead of the medium's own refusals, as nothing has landed yet. An
	// unofficial decision with no suggestion has nothing to refuse.
	if suggested && action == "as-is" &&
		cmp.Or(mediaType, e.MediaType) == "music" && payload.Suggested == nil {
		return wdb.ReviewEntry{}, DecisionWords{}, errInvalid("the entry offers no suggested artist and title")
	}

	// Skips and discards touch no files; every other decision can write
	// into the entry's target library.
	if action != "skip" && action != "discard" {
		if err := l.chooseMedium(ctx, &e, &payload, action, mediaType); err != nil {
			return wdb.ReviewEntry{}, DecisionWords{}, err
		}
		bareLib := ""
		if prefix, pid, ok := parseAPIPID(e.LibraryPID); ok && prefix == PrefixLibrary {
			bareLib = string(pid)
		}
		if err := l.Settings.CheckWritable(ctx, bareLib); err != nil {
			return wdb.ReviewEntry{}, DecisionWords{}, err
		}
	}

	if (action == "approve" || action == "unofficial") && e.Kind == reviewKindMatch {
		if err := l.refuseAllGone(ctx, payload.Tracks); err != nil {
			return wdb.ReviewEntry{}, DecisionWords{}, err
		}
	}

	if action == "discard" && e.Kind == reviewKindImport {
		rows, err := l.db.ListUploadsByReviewEntry(ctx, e.ID)
		if err != nil {
			return wdb.ReviewEntry{}, DecisionWords{}, &Error{Kind: KindInternal, Err: err}
		}
		if err := mayDiscard(uc, rows); err != nil {
			return wdb.ReviewEntry{}, DecisionWords{}, err
		}
	}

	// Deciding otherwise takes back first what a failed apply wrote, on
	// the files it landed too before a discard leaves them standing.
	readers := l.decisionReadersOf(ctx, uc, &e)
	var warnings []decisionWarning
	if action == "as-is" || action == "unofficial" || action == "skip" || (action == "discard" && e.Kind == reviewKindImport) {
		back := &undoWords{readers: readers}
		if err := l.undoFailedApply(ctx, &e, back); err != nil {
			return wdb.ReviewEntry{}, DecisionWords{}, err
		}
		warnings = l.undone(ctx, back)
	}

	switch action {
	case "approve":
		if candidateMBID == "" {
			if candidateMBID, err = l.takeUnnamed(ctx, uc, &e, &payload, many); err != nil {
				return wdb.ReviewEntry{}, DecisionWords{}, err
			}
		}
		warnings, err = l.applyEntry(ctx, &e, &payload, candidateMBID, readers, false)
		if err != nil {
			return wdb.ReviewEntry{}, saidWords(warnings), err
		}
	case "as-is", "unofficial":
		// The name the tracks are filed under where the decision takes
		// the suggestion.
		var name *reviewName
		if suggested && acquiredMusic(&e) {
			name = suggestedNameFor(&payload)
		}
		if e.Kind == reviewKindImport {
			w, ierr := l.importEntryFiles(ctx, readers, &e, &payload, loosePlaces(&e, name, payload.Tracks))
			warnings = append(warnings, w...)
			if ierr != nil {
				return wdb.ReviewEntry{}, saidWords(warnings), ierr
			}
			e.Payload = marshalJSON(payload)
		}
		// What the track then reads, recorded once the entry is decided. A
		// file the library held before files nothing.
		var filed *reviewName
		if name != nil && len(payload.Tracks) > 0 && !payload.Tracks[0].heldBefore() {
			f := l.filedAs(ctx, *name, payload.Tracks[0])
			filed = &f
		}
		// What landed is stored already (importEntryFiles), so a retry
		// after this finds it.
		free, err := l.holdTracks(ctx, e.ID, ownTracks(&payload), nil)
		if err != nil {
			return wdb.ReviewEntry{}, saidWords(warnings), err
		}
		defer free()
		if err := l.recordDecisionWrites(ctx, &e, &payload, name, action == "unofficial"); err != nil {
			return wdb.ReviewEntry{}, saidWords(warnings), &Error{Kind: KindInternal, Err: err}
		}
		if name != nil {
			warnings = append(warnings, l.writeSuggested(ctx, &e, &payload, readers)...)
		}
		w, failed := l.defaultSingleAlbum(ctx, &e, &payload, readers)
		warnings = append(append(warnings, w...), failed...)
		status := reviewAsIs
		if action == "unofficial" {
			status = reviewUnofficial
			// The mark reaches the files as an approval's values do.
			writeBack := l.unitWritable(ctx, ownLanded(&payload))
			for _, doc := range payload.Tracks {
				// A joined file's item was the library's before this
				// entry, and is not this decision's to mark; it says so,
				// as an approval says what it left alone.
				if doc.heldBefore() {
					warnings = leftAlone(warnings, doc, "it was not marked unofficial")
					continue
				}
				if doc.PID == "" {
					continue
				}
				w, err := l.markUnofficial(ctx, readers, model.PID(doc.PID), writeBack)
				if err != nil {
					warnings = append(warnings, l.errorWarning(readers, filepath.Base(doc.Path)+": ", err))
				}
				warnings = append(warnings, w...)
			}
		}
		l.settleDecisionSnapshot(ctx, &e)
		payload.SearchCut = e.Identifying
		markDecided(&e, status, uc.ID)
		l.keepWarnings(e.ID, &payload, warnings)
		payload.Filed = filed
		e.Payload = marshalJSON(payload)
		err = nil
		if l.decidedWriteHook != nil {
			err = l.decidedWriteHook()
		}
		if err == nil {
			err = l.db.UpdateReviewEntry(ctx, e)
		}
		if err != nil {
			return wdb.ReviewEntry{}, saidWords(warnings), &Error{Kind: KindInternal, Err: err}
		}
	case "skip":
		// A search queued or running never lands on a decided entry, so
		// a reopen owes the entry its search.
		payload.SearchCut = e.Identifying
		payload.Warnings, payload.ApplyFailed = addKept(nil, warnings), ""
		e.Payload = marshalJSON(payload)
		markDecided(&e, reviewSkipped, uc.ID)
		if err := l.db.UpdateReviewEntry(ctx, e); err != nil {
			return wdb.ReviewEntry{}, DecisionWords{}, &Error{Kind: KindInternal, Err: err}
		}
	case "discard":
		if e.Kind != reviewKindImport {
			return wdb.ReviewEntry{}, DecisionWords{}, errInvalid("only entries staging new files can discard them")
		}
		// A failed decide may have moved part of the unit into the
		// library already. Those files stay where they landed, as their
		// own items or copies; the discard drops what is still staged,
		// and says what stayed.
		if landed := l.landedTracks(ctx, &payload); landed > 0 {
			warnings = append(warnings, everyones(fmt.Sprintf(
				"%d of the files already entered the library and stay there", landed)))
		}
		discarded, err := l.discardEntryFiles(ctx, &e)
		if err != nil {
			return wdb.ReviewEntry{}, saidWords(warnings), err
		}
		l.keepWarnings(e.ID, &payload, warnings)
		e.Payload = marshalJSON(payload)
		markDecided(&e, reviewDiscarded, uc.ID)
		e.ArtRef = ""
		if err := l.db.UpdateReviewEntryArt(ctx, e); err != nil {
			return wdb.ReviewEntry{}, saidWords(warnings), &Error{Kind: KindInternal, Err: err}
		}
		l.dropRendition(e.ID)
		l.Playlists.wakeWaiting(ctx, discarded, true)
	default:
		return wdb.ReviewEntry{}, DecisionWords{}, errInvalid("unknown decision")
	}
	decided = true
	l.notifyReview(ctx, e.ID, e.UploadedBy, e.Origin, reviewNoJoin)
	return e, saidWords(warnings), nil
}

// refuseAllGone refuses to write over tracks the library held when their entry was
// opened where every one left it since, by an undo of the import that brought it in or
// a deletion: nobody would have what reads applied.
func (l *Ingest) refuseAllGone(ctx context.Context, tracks []reviewTrackDoc) error {
	pids := make([]model.PID, len(tracks))
	for i, doc := range tracks {
		pids[i] = model.PID(doc.PID)
	}
	items, err := l.lib.GetMany(ctx, pids)
	if err != nil {
		return classify(err)
	}
	if len(pids) == 0 || slices.ContainsFunc(items, func(it *model.ItemView) bool { return !archived(it) }) {
		return nil
	}
	return errSongsGone()
}

// markDecided records a decision on e: its status, when, and who (empty
// for the matcher or the janitor). A decided entry is no longer
// identifying, whatever run was in flight: that run's write misses and
// its job leaves the queue.
func markDecided(e *wdb.ReviewEntry, status, by string) {
	e.Status = status
	e.Identifying = false
	e.DecidedAtNS = time.Now().UnixNano()
	e.DecidedBy = by
}

// singleAlbumSuffix closes the album an unmatched download is given,
// "<Title> - Single", which the matcher reads as no album.
const singleAlbumSuffix = " - Single"

// acquiredMusic reports an acquisition imported as music, the entry the
// suggestion and the album default write to.
func acquiredMusic(e *wdb.ReviewEntry) bool {
	return e.Origin == reviewOriginAcquire && e.MediaType == "music"
}

// ownLanded is the items the entry's files landed as, leaving out those
// the library held before it.
func ownLanded(payload *reviewPayload) []model.PID {
	var out []model.PID
	for _, doc := range payload.Tracks {
		if doc.PID != "" && !doc.heldBefore() {
			out = append(out, model.PID(doc.PID))
		}
	}
	return out
}

// ownTracks is ownLanded as holdTracks takes them.
func ownTracks(payload *reviewPayload) []string {
	var out []string
	for _, pid := range ownLanded(payload) {
		out = append(out, string(pid))
	}
	return out
}

// suggestedNameFor is the name an acquired single is filed under when a
// decision takes the suggestion (unofficial unless useSuggested is
// false, or as-is with it true): field by field what the last search
// searched, else what the parse suggested. Nil where the entry offers no
// suggestion. An album searched for is no part of it.
func suggestedNameFor(payload *reviewPayload) *reviewName {
	s := payload.Suggested
	if s == nil {
		return nil
	}
	n := reviewName{Artist: strings.TrimSpace(s.Artist), Title: strings.TrimSpace(s.Title)}
	if o := payload.Override; o != nil {
		n.Artist = cmp.Or(strings.TrimSpace(o.Artist), n.Artist)
		n.Title = cmp.Or(strings.TrimSpace(o.Title), n.Title)
	}
	return &n
}

// nameInputs is what the suggested-name rule reads of a track: its
// artist as the catalog shows it, the names it credits as artists, and
// its title.
type nameInputs struct {
	artist   string
	credited []string
	title    string
}

// credits reports whether the track already credits name, compared
// folded: its artist as a whole, each name of a comma-joined artist, or
// one of its artist credits.
func (in nameInputs) credits(name string) bool {
	want := identity.MatchKey(name)
	if want == "" {
		return false
	}
	names := append(strings.Split(in.artist, ","), in.artist)
	names = append(names, in.credited...)
	return slices.ContainsFunc(names, func(n string) bool { return identity.MatchKey(n) == want })
}

// fileUnder is the one rule for filing a track under a name, which the
// write and the preview both run: the name's artist is written unless the
// track already credits it, so a suggestion corrects a channel's credit
// and never thins a real one, and its title unless the track already
// reads it. A field the name lacks is left alone. It answers what the
// track then reads and which of the two get written.
func fileUnder(name reviewName, in nameInputs) (reads reviewName, writeArtist, writeTitle bool) {
	reads = reviewName{Artist: in.artist, Title: in.title}
	if name.Artist != "" && !in.credits(name.Artist) {
		reads.Artist, writeArtist = name.Artist, true
	}
	if name.Title != "" && in.title != name.Title {
		reads.Title, writeTitle = name.Title, true
	}
	return reads, writeArtist, writeTitle
}

// itemNameInputs reads the rule's inputs off a landed item.
func (l *Ingest) itemNameInputs(ctx context.Context, it *model.ItemView) nameInputs {
	in := nameInputs{artist: it.Artist, title: it.Title}
	if credits, err := l.lib.Credits(ctx, it.PID); err == nil {
		for _, c := range credits {
			if c.Role == model.RoleArtist {
				in.credited = append(in.credited, c.Name)
			}
		}
	}
	return in
}

// stagedNameInputs reads the rule's inputs off a staged file's tags as
// the catalog will take them on import: a repeated ARTIST is a stated
// list, credited as it stands and shown joined with commas, and a single
// one is shown as it stands and credited split as a music credit is
// (identity.SplitPerformerCredit, never on a comma or an ampersand).
func stagedNameInputs(doc reviewTrackDoc) nameInputs {
	in := nameInputs{title: strings.TrimSpace(firstNonEmpty(doc.Tags["TITLE"], doc.Title))}
	artists := stagedArtists(doc.Tags)
	if len(artists) == 0 {
		if a := strings.TrimSpace(firstNonEmpty(doc.Tags["ARTIST"], doc.Artist)); a != "" {
			artists = []string{a}
		}
	}
	switch len(artists) {
	case 0:
	case 1:
		in.artist, in.credited = artists[0], identity.SplitPerformerCredit(artists[0])
	default:
		in.artist, in.credited = identity.JoinCredits(artists), artists
	}
	return in
}

// filedAs is what one of an entry's own tracks reads once filed under
// name: read off its item once the file is in the library, off its staged
// tags before.
func (l *Ingest) filedAs(ctx context.Context, name reviewName, doc reviewTrackDoc) reviewName {
	in := stagedNameInputs(doc)
	if doc.PID != "" {
		if it, err := l.lib.Get(ctx, model.PID(doc.PID)); err == nil {
			in = l.itemNameInputs(ctx, it)
		}
	}
	reads, _, _ := fileUnder(name, in)
	return reads
}

// previewName is what the track reads once filed under name, as uc is
// shown it. A file the library already holds, landed on an item the
// import did not create or staged with the same audio as one, joins that
// item, which no decision edits: it reads as the item does where uc may
// see it, else as the file's own tags do. Any other file is filedAs.
func (l *Ingest) previewName(ctx context.Context, uc *UserCtx, name reviewName, doc reviewTrackDoc, uploads []wdb.Upload) reviewName {
	holder := model.PID("")
	switch {
	case doc.Joined:
		holder = model.PID(doc.PID)
	case doc.Held || (doc.PID == "" && !doc.Imported):
		for _, u := range uploads {
			if u.StagingPath == doc.Path && u.DuplicateKind == "content" {
				holder = model.PID(u.DuplicatePID)
			}
		}
	}
	if holder == "" && !doc.heldBefore() {
		return l.filedAs(ctx, name, doc)
	}
	if holder != "" {
		if it, ok := l.itemInReach(ctx, uc, holder); ok {
			return reviewName{Artist: it.Artist, Title: it.Title}
		}
	}
	in := stagedNameInputs(doc)
	return reviewName{Artist: in.artist, Title: in.title}
}

// writeSuggested files an acquired music entry's own tracks under the
// suggested name, as a metadata edit by the decider would: locked, and
// only what looseNames says to write. A lock set since keeps its value,
// named in the warnings, but one an item a file brought back returned
// with does not (editOwnTracks). One edit per field, since a lock refuses
// the whole edit it is named in.
func (l *Ingest) writeSuggested(ctx context.Context, e *wdb.ReviewEntry, payload *reviewPayload, readers decisionReaders) []decisionWarning {
	name := suggestedNameFor(payload)
	if name == nil || !acquiredMusic(e) {
		return nil
	}
	var out []decisionWarning
	for _, field := range []string{"artist", "title"} {
		warnings, failed := l.editOwnTracks(ctx, payload, readers, waxbin.EditOptions{Lock: model.LockOn},
			func(it *model.ItemView) map[string]string {
				fields, _ := looseNames(name, l.itemNameInputs(ctx, it), it.Album).fields()
				maps.DeleteFunc(fields, func(f, _ string) bool { return f != field })
				return fields
			})
		for _, w := range append(warnings, failed...) {
			if !slices.Contains(out, w) {
				out = append(out, w)
			}
		}
	}
	return out
}

// recordDecisionWrites records on a pending entry, ahead of an as-is or
// unofficial decision's writes, the snapshot an approval takes: on each
// of the entry's own items, what it holds of what the decision is about
// to change, the artist and title the suggested name writes (name, when
// the decision honours it) with the artists the track credited where it
// credited several, the album and album artist of a download's single's
// album, and the unofficial mark (mark). A revert restores it, and a
// retry after a failure takes back what still holds this decision's
// values. A plain as-is one of anything but a download writes nothing of
// the kind and records nothing.
func (l *Ingest) recordDecisionWrites(ctx context.Context, e *wdb.ReviewEntry, payload *reviewPayload, name *reviewName, mark bool) error {
	if name == nil && !mark && !acquiredMusic(e) {
		return nil
	}
	snap := reviewSnapshot{Items: map[string]map[string]string{}, AsTyped: true}
	for _, doc := range payload.Tracks {
		if doc.PID == "" || doc.heldBefore() {
			continue
		}
		pid := model.PID(doc.PID)
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			// The write fails on it too, and says so.
			continue
		}
		was := applyFields(it)
		l.noteLocks(ctx, &snap, pid)
		record := func(field, value string) {
			if v := storedFieldValue(field, value); was[field] != v {
				snap.record(doc.PID, field, was[field], v)
			}
		}
		if acquiredMusic(e) {
			fields, _ := looseNames(name, l.itemNameInputs(ctx, it), it.Album).fields()
			for field, value := range fields {
				record(field, value)
			}
			if artist, writes := fields["artist"]; writes {
				// Several artists the field would not give back.
				if st, err := l.artistsState(ctx, pid); err == nil && len(st.Names) > 1 {
					st.Display = it.Artist
					snap.recordArtists(doc.PID, st, identity.SplitPerformerCredit(artist))
				}
			}
		}
		if mark {
			before, err := l.tagState(ctx, pid, releaseStatusKey)
			if err != nil {
				return err
			}
			wrote := []string{releaseStatusUnofficial}
			if !slices.Equal(before.Values, wrote) || !before.Locked {
				snap.recordTag(doc.PID, releaseStatusKey, before, wrote)
			}
		}
	}
	if !snap.restorable() {
		return nil
	}
	if err := l.recordApplying(ctx, e, snap); err != nil {
		return err
	}
	// Recorded, an item it took back is this decision's to write and to
	// revert, as an approval's is.
	l.releaseTakenBack(context.WithoutCancel(ctx), e.ID, takenBack(payload, snap))
	return nil
}

// settleDecisionSnapshot keeps, of what an as-is or unofficial decision
// recorded ahead of its writes, what the items hold now: a write a lock
// refused, or one that failed, has nothing to restore. The entry is still
// pending.
func (l *Ingest) settleDecisionSnapshot(ctx context.Context, e *wdb.ReviewEntry) {
	if e.Snapshot == "" {
		return
	}
	snap := l.retrySnapshot(ctx, e)
	e.Snapshot = ""
	if snap.restorable() {
		e.Snapshot = marshalJSON(snap)
	}
}

// defaultSingleAlbum gives each of an acquired music entry's own tracks
// that has a title and no album the album "<Title> - Single" by its
// artist, unlocked and attributed to normalization, so a match, an
// enrichment or an edit replaces it. It answers the files the write
// could not reach apart from the items the edit refused.
func (l *Ingest) defaultSingleAlbum(ctx context.Context, e *wdb.ReviewEntry, payload *reviewPayload, readers decisionReaders) (warnings, failed []decisionWarning) {
	if !acquiredMusic(e) {
		return nil, nil
	}
	return l.editOwnTracks(ctx, payload, readers, waxbin.EditOptions{Lock: model.LockOff, Source: model.SourceNormalize},
		func(it *model.ItemView) map[string]string {
			fields, _ := looseNames(nil, nameInputs{artist: it.Artist, title: it.Title}, it.Album).fields()
			return fields
		})
}

// editOwnTracks edits each of the entry's own items as fields says, in
// the files too where the library allows. An item a file brought back is
// written over the locks it returned with, as one the import made has
// none. It answers the files the write could not reach, as each of readers
// may read of them, and apart, each item the edit refused, by its file's
// name; the decision stands either way.
func (l *Ingest) editOwnTracks(ctx context.Context, payload *reviewPayload, readers decisionReaders, opts waxbin.EditOptions, fields func(*model.ItemView) map[string]string) (warnings, failed []decisionWarning) {
	opts.WriteBack = l.unitWritable(ctx, ownLanded(payload))
	for _, doc := range payload.Tracks {
		if doc.PID == "" || doc.heldBefore() {
			continue
		}
		it, err := l.lib.Get(ctx, model.PID(doc.PID))
		if err != nil {
			failed = append(failed, l.errorWarning(readers, filepath.Base(doc.Path)+": ", classify(err)))
			continue
		}
		f := fields(it)
		if len(f) == 0 {
			continue
		}
		o := opts
		o.Force = o.Force || doc.Revived
		// One deleted here since has no file to write.
		o.WriteBack = o.WriteBack && len(it.Path) > 0
		w, err := l.tagWarnings(ctx, readers, l.lib.EditFields(ctx, it.PID, f, o))
		if err != nil {
			failed = append(failed, l.errorWarning(readers, filepath.Base(doc.Path)+": ", err))
		}
		warnings = append(warnings, w...)
	}
	return warnings, failed
}

// chooseMedium checks the medium a decision imports the entry as, its
// own when mediaType is empty, and makes a different one the entry's own
// so a retry, and every later reader, sees one value. The decision's own
// row write, partial or whole, persists it.
func (l *Ingest) chooseMedium(ctx context.Context, e *wdb.ReviewEntry, payload *reviewPayload, action, mediaType string) error {
	if mediaType != "" {
		if _, err := requireUploadMediaType(mediaType); err != nil {
			return err
		}
	}
	medium := cmp.Or(mediaType, e.MediaType)
	// An entry switched to audiobook by an earlier attempt still holds
	// the music candidates it was identified with.
	if action == "approve" && isBookMedia(medium) {
		return errInvalid("an audiobook is kept as it is: a release to approve is music")
	}
	if medium == e.MediaType {
		return nil
	}
	if e.Kind != reviewKindImport {
		return errInvalid("the entry's items are already in the library; changing their kind is the kind change's job")
	}
	if e.LibraryPID != "" {
		if prefix, pid, ok := parseAPIPID(e.LibraryPID); ok && prefix == PrefixLibrary {
			lib, err := l.Roots.libraryByPID(ctx, pid)
			if err != nil && KindOf(err) != KindNotFound {
				return err
			}
			if lib != nil && !slices.Contains(acceptedMediaTypes(lib.MediaType()), medium) {
				return errInvalid("the entry's library does not take " + medium)
			}
		}
	}
	if l.mediumFixed(ctx, payload) {
		return &Error{Kind: KindConflict, Msg: "part of the entry is already in the library as " + e.MediaType}
	}
	l.setMedium(ctx, e, payload, medium)
	return nil
}

// setMedium makes medium the entry's own, titled as the entry's openers title
// a unit of it.
func (l *Ingest) setMedium(ctx context.Context, e *wdb.ReviewEntry, payload *reviewPayload, medium string) {
	if medium == e.MediaType {
		return
	}
	e.MediaType = medium
	switch {
	case len(payload.Tracks) > 1 && isBookMedia(medium):
		e.Title = l.importBookTitle(ctx, e, payload)
	case len(payload.Tracks) > 0:
		e.Title = firstNonEmpty(payload.Tracks[0].Tags["ALBUM"], payload.Tracks[0].Title)
	}
}

// markUnofficial sets the locked release-status tag, in the files too
// with writeBack, answering readers the files that could not take it.
func (l *Ingest) markUnofficial(ctx context.Context, readers decisionReaders, pid model.PID, writeBack bool) ([]decisionWarning, error) {
	return l.tagWarnings(ctx, readers, l.setReleaseStatus(ctx, pid, true, writeBack))
}

// setReleaseStatus marks an item unofficial, the release-status tag
// locked, or clears the mark, in the files too with writeBack.
func (l *Ingest) setReleaseStatus(ctx context.Context, pid model.PID, unofficial, writeBack bool) error {
	_, err := l.lib.SetItemTags(ctx, pid, []model.TagEdit{releaseStatusEdit(unofficial)}, waxbinTagOpts(unofficial, writeBack))
	return err
}

// marksUnofficial reports release-status values that mark an item
// unofficial: the mark a decision writes, or a file's own bootleg.
func marksUnofficial(values []string) bool {
	return slices.ContainsFunc(values, func(v string) bool {
		return strings.EqualFold(v, releaseStatusUnofficial) || strings.EqualFold(v, releaseStatusBootleg)
	})
}

// tagWriteBackWarnings splits a tag edit's error: files the write could
// not reach are warnings beside a standing edit, those reader may see,
// and anything else fails it.
func (l *Ingest) tagWriteBackWarnings(ctx context.Context, reader *UserCtx, err error) ([]string, error) {
	if err == nil {
		return nil, nil
	}
	var wbe *waxbin.WriteBackError
	if !errors.As(err, &wbe) {
		return nil, classify(err)
	}
	out := make([]string, 0, len(wbe.Failures))
	for _, f := range wbe.Failures {
		if l.mayReadFailure(ctx, reader, f) {
			out = append(out, l.writeBackWarning(reader, f))
		}
	}
	return out, nil
}

// tagWarnings is tagWriteBackWarnings for each of a decision's readers.
func (l *Ingest) tagWarnings(ctx context.Context, readers decisionReaders, err error) ([]decisionWarning, error) {
	if _, failed := l.tagWriteBackWarnings(ctx, nil, err); err == nil || failed != nil {
		return nil, failed
	}
	return readers.words(func(reader *UserCtx) []string {
		w, _ := l.tagWriteBackWarnings(ctx, reader, err)
		return w
	}), nil
}

// mayReadFailure reports whether reader may read of a file a write could
// not reach: an administrator, or no reader at all, any; anyone else one
// in a library they are granted.
func (l *Ingest) mayReadFailure(ctx context.Context, reader *UserCtx, f waxbin.WriteBackFailure) bool {
	return reader == nil || reader.Admin || f.FilePID == "" || l.Editor.fileGranted(ctx, reader, f.FilePID)
}

// writeBackWarning words for reader one file a write could not reach, by
// name rather than by path: the reader may not be an administrator. A
// failure that names no file says so without a name.
func (l *Ingest) writeBackWarning(reader *UserCtx, f waxbin.WriteBackFailure) string {
	msg := "tags not written: " + l.failureWordsTo(reader, f.Reason)
	if f.Path == "" {
		return msg
	}
	return filepath.Base(f.Path) + ": " + msg
}

// discardEntryFiles removes an import entry's staged files and marks
// the backing uploads discarded. An upload it cannot mark fails the
// discard, which leaves the entry undecided: a retry finds the row still
// staged, its files already gone, and marks it. It answers the uploads it
// discarded.
func (l *Ingest) discardEntryFiles(ctx context.Context, e *wdb.ReviewEntry) ([]string, error) {
	if e.Origin != reviewOriginUpload && e.Origin != reviewOriginAcquire {
		return nil, errInvalid("only upload and acquisition entries hold discardable files")
	}
	rows, err := l.db.ListUploadsByReviewEntry(ctx, e.ID)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	var discarded []string
	for _, u := range rows {
		if u.State != uploadStaged {
			continue
		}
		if err := os.RemoveAll(filepath.Join(l.stagingDir, u.ID)); err != nil {
			return nil, &Error{Kind: KindInternal, Err: err}
		}
		u.State = uploadDiscarded
		if err := l.db.UpdateUpload(ctx, u); err != nil {
			return nil, &Error{Kind: KindInternal, Err: err}
		}
		discarded = append(discarded, u.ID)
		l.emitUserEvent(ctx, u.UserID, eventUpload, u.ID)
	}
	return discarded, nil
}

// RevertReviewEntry takes a decision back where no later one stands over its
// tracks (revertEntry, refuseUnderLater), or takes a skipped entry back to
// pending, finishing as a decision does once it starts. It answers what could
// not be put back.
func (l *Ingest) RevertReviewEntry(ctx context.Context, uc *UserCtx, id string) (ReviewEntryDTO, DecisionWords, error) {
	e, said, err := l.revertReviewEntry(ctx, uc, id)
	if err != nil {
		return ReviewEntryDTO{}, DecisionWords{}, err
	}
	return l.entryDTO(ctx, uc, e), said, nil
}

// revertReviewEntry is RevertReviewEntry answering the row as it is then,
// which a bulk revert reads little of.
func (l *Ingest) revertReviewEntry(ctx context.Context, uc *UserCtx, id string) (wdb.ReviewEntry, DecisionWords, error) {
	fail := func(err error) (wdb.ReviewEntry, DecisionWords, error) {
		return wdb.ReviewEntry{}, DecisionWords{}, err
	}
	release, ok := l.claimToUndo(ctx, id)
	if !ok {
		return fail(errEntryBusy())
	}
	defer release()
	ctx, cancel := l.untilShutdown(ctx)
	defer cancel()
	e, err := l.reviewEntryForCaller(ctx, uc, id)
	if err != nil {
		return fail(err)
	}
	// reviewEntryForCaller left a non-administrator their own uploads only,
	// so an entry nobody decided (an auto-apply) is the caller's to revert.
	if !uc.Admin && e.DecidedBy != uc.ID && e.DecidedBy != "" {
		return fail(&Error{Kind: KindForbidden, Msg: "only administrators, the deciding user, and the uploader of an entry nobody decided revert"})
	}
	if e.Status == reviewSkipped {
		if err := l.reopenEntry(ctx, &e); err != nil {
			return fail(err)
		}
		return e, DecisionWords{}, nil
	}
	warnings, err := l.revertEntry(ctx, &e, uc)
	if err != nil {
		return fail(err)
	}
	return e, saidWords(warnings), nil
}

// reopenEntry takes a skipped entry back to pending (waitAgain). An import
// whose staged files are gone has nothing left to decide.
func (l *Ingest) reopenEntry(ctx context.Context, e *wdb.ReviewEntry) error {
	if e.Kind == reviewKindImport {
		rows, err := l.db.ListUploadsByReviewEntry(ctx, e.ID)
		if err != nil {
			return &Error{Kind: KindInternal, Err: err}
		}
		if l.stagedFilesGone(rows) {
			return &Error{Kind: KindConflict, Msg: "the entry's staged files are gone, so it cannot be reopened",
				Params: map[string]string{"reason": "staged-files-gone"}}
		}
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	return l.waitAgain(ctx, e, &payload, nil)
}

// waitAgain takes a decided entry back to pending with its candidates,
// search and evidence, as if never decided, so it waits in the queue and
// counts in the inbox again. One decided while it was being identified is
// identified again with the search it was running. staged is where its files
// that left the library are now, by upload.
func (l *Ingest) waitAgain(ctx context.Context, e *wdb.ReviewEntry, payload *reviewPayload, staged map[string]string) error {
	// The flag and the job land together, as a search again does.
	e.Status, e.Identifying = reviewPending, payload.SearchCut
	e.DecidedAtNS, e.DecidedBy = 0, ""
	payload.SearchCut, payload.Warnings = false, nil
	e.Payload = marshalJSON(*payload)
	if err := l.db.ReturnReviewEntry(ctx, *e, staged); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	if !e.Identifying {
		l.notifyReview(ctx, e.ID, e.UploadedBy, e.Origin, reviewMayJoin)
		return nil
	}
	// Identifying, the entry is out of every count until it lands.
	l.notifyReview(ctx, e.ID, e.UploadedBy, e.Origin, reviewNoJoin)
	l.matchWakeup()
	return nil
}

// ReviewOverrideDTO is what a re-identify searches for in place of the
// files' own tags. Empty fields mean "use what the files claim".
type ReviewOverrideDTO struct {
	Artist string
	Album  string
	Title  string
}

// maxOverrideField bounds one typed search value, matching the
// contract's own maxLength.
const maxOverrideField = 300

// ReidentifyEntry stores a search override on a pending entry and
// requeues it for the identify worker.
//
// The sibling of openReviewEntry's update path: the same fields move,
// minus the insert. The override replaces whatever was there, so an
// empty request is how a reviewer goes back to the plain derivation.
func (l *Ingest) ReidentifyEntry(ctx context.Context, uc *UserCtx, id string, o ReviewOverrideDTO) (ReviewEntryDTO, error) {
	release, ok := l.claimEntry(id)
	if !ok {
		return ReviewEntryDTO{}, errEntryBusy()
	}
	defer release()
	e, err := l.reviewEntryForCaller(ctx, uc, id)
	if err != nil {
		return ReviewEntryDTO{}, err
	}
	if e.Status != reviewPending {
		return ReviewEntryDTO{}, errEntryDecided()
	}
	override := reviewOverride{
		Artist: strings.TrimSpace(o.Artist),
		Album:  strings.TrimSpace(o.Album),
		Title:  strings.TrimSpace(o.Title),
	}
	for _, v := range []string{override.Artist, override.Album, override.Title} {
		// Runes, because the contract's maxLength counts characters:
		// a byte check would refuse a 300-character CJK query at 100.
		if utf8.RuneCountInString(v) > maxOverrideField {
			return ReviewEntryDTO{}, errInvalid(fmt.Sprintf("a search value may be at most %d characters", maxOverrideField))
		}
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
		return ReviewEntryDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	// Nor does an apply waiting for the catalog outlive the new search,
	// even one failing below.
	if err := l.writeDroppedWait(ctx, &e, &payload); err != nil {
		return ReviewEntryDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	if override.empty() {
		payload.Override = nil
	} else {
		payload.Override = &override
	}
	// Searching again is asking to be identified, whatever the
	// submission originally said - so the declined mark goes with it,
	// and the empty state stops claiming nothing was searched.
	payload.IdentifyDeclined = false
	payload.ImportStalled = false
	payload.AcceptBestWithheld = ""
	payload.ApplyFailed = ""
	payload.SearchAnew, payload.LastSearch = true, nil
	// A declined import waiting for the catalog is moot with it.
	payload.WaitingForCatalog = false
	raw, err := json.Marshal(payload)
	if err != nil {
		return ReviewEntryDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	// The flag and the job land together: every path that clears
	// `identifying` needs a job, and a run completing meanwhile keeps it.
	e.Payload = string(raw)
	e.Identifying = true
	if err := l.db.ReidentifyReviewEntry(ctx, e); err != nil {
		return ReviewEntryDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	l.waitingForCatalog.Delete(e.ID)
	// Identifying again, the entry is out of every count until it lands.
	l.notifyReview(ctx, e.ID, e.UploadedBy, e.Origin, reviewNoJoin)
	l.matchWakeup()
	return l.entryDTO(ctx, uc, e), nil
}

// BulkOutcome is one entry's outcome in a bulk decision or a bulk revert.
type BulkOutcome struct {
	EntryID string
	OK      bool
	// Status is what the entry reads now and Revertible whether the caller
	// may take it back, where OK.
	Status     string
	Revertible bool
	Code       string
	Error      string
	Params     map[string]string
	DecisionWords
}

// DecideReviewBulk applies one decision to many entries independently,
// reporting each as the single decide would.
func (l *Ingest) DecideReviewBulk(ctx context.Context, uc *UserCtx, entryIDs []string, action string) []BulkOutcome {
	out := make([]BulkOutcome, 0, len(entryIDs))
	for _, id := range entryIDs {
		e, said, err := l.decideReviewEntry(ctx, uc, id, action, "", "", nil, true)
		out = append(out, l.bulkOutcome(ctx, uc, id, e, said, err))
	}
	return out
}

// RevertReviewBulk takes many decisions back independently, reporting each as
// RevertReviewEntry would, in the order they were named. The newest goes
// first, as one over the same tracks holds the ones before it back
// (refuseUnderLater).
func (l *Ingest) RevertReviewBulk(ctx context.Context, uc *UserCtx, entryIDs []string) []BulkOutcome {
	order, decided := make([]int, len(entryIDs)), make([]int64, len(entryIDs))
	for i, id := range entryIDs {
		order[i] = i
		// One that cannot be read says so on its turn.
		if e, err := l.db.ReviewEntryByID(ctx, id); err == nil {
			decided[i] = e.DecidedAtNS
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(decided[b], decided[a]) })
	out := make([]BulkOutcome, len(entryIDs))
	for _, i := range order {
		e, said, err := l.revertReviewEntry(ctx, uc, entryIDs[i])
		out[i] = l.bulkOutcome(ctx, uc, entryIDs[i], e, said, err)
	}
	return out
}

// bulkOutcome reports one entry of a bulk call as the single one would: a
// refusal by its code, and what stood with its warnings and notes and what the
// entry reads now. A refusal has none, since what landed before it is no part
// of a decision.
func (l *Ingest) bulkOutcome(ctx context.Context, uc *UserCtx, id string, e wdb.ReviewEntry, said DecisionWords, err error) BulkOutcome {
	if err == nil {
		return BulkOutcome{EntryID: id, OK: true, Status: e.Status, Revertible: l.mayUndoNow(ctx, uc, &e), DecisionWords: said}
	}
	o := BulkOutcome{EntryID: id, Code: string(KindOf(err)), Error: err.Error(), Params: RefusalParams(err)}
	if KindOf(err) == KindInternal {
		// The cause is for the log, as a single call's is.
		l.log.Error("bulk review call", "entry", id, "err", err)
		o.Error = "an internal error stopped it"
	}
	return o
}

// reviewScope is the uploader a caller's review reads are limited to:
// none for an administrator, else the caller, who sees what their own
// uploads, acquisitions and rematches produced. Scan entries, and an
// administrator's rematches, carry no uploader, so they stay the
// administrators'.
func reviewScope(uc *UserCtx) string {
	if uc.Admin {
		return ""
	}
	return uc.ID
}

// ReviewStatsFor computes the calibration statistics over the entries
// the caller's queue lists.
func (l *Ingest) ReviewStatsFor(ctx context.Context, uc *UserCtx) (ReviewStatsDTO, error) {
	s, err := l.db.ReviewStatsNow(ctx, reviewScope(uc))
	if err != nil {
		return ReviewStatsDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	return ReviewStatsDTO(s), nil
}
