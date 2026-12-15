package service

// Library health: the sweep that grades every item against the health
// rules, the issue index it maintains, and the duplicate and upgrade
// maintenance surfaces built on the catalog audit. The fixes are in
// healthfix.go.
//
// Rule coverage notes. small-art rides along with missing-art for
// free: resolving art for that rule already loads the source blob,
// whose decoded dimensions come with it.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/organize"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxbin/trash"

	"github.com/colespringer/waxdeck/server/internal/auth"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/genre"
)

// Health is library health, its fixes, and organizing files.
type Health struct {
	*core
	// pathPlanHook runs as the path rule plans the items it is given, nil
	// for the whole library, in a test; nothing in the server sets it.
	pathPlanHook func(pids []string)
	// heldReadHook runs as the write rule reads which tracks hold the
	// recording ids it is given, in a test; nothing in the server sets it.
	heldReadHook func(ids []string)
	// jobOriginInsertHook stands in for recording who started a job, and
	// awaitJobHook for waiting a catalog job out, in a test; nothing in the
	// server sets them.
	jobOriginInsertHook func(context.Context, wdb.JobOrigin) error
	awaitJobHook        func(ctx context.Context, pid model.PID, silence time.Duration, tick func(context.Context)) (*model.Job, error)
	// profilesMu serializes a saved profile's round trip.
	profilesMu sync.Mutex
	// runProfiles is the profile each organize run the history last listed
	// laid out by, which a finished run never changes.
	runProfilesMu sync.Mutex
	runProfiles   map[model.PID]string
	// sweeping is a health sweep in progress.
	sweeping atomic.Bool
	// sweepFailed is the last sweep having failed, until one lands.
	sweepFailed atomic.Bool
	// cursorSealer seals listing cursors (Config.CursorSealer).
	cursorSealer *auth.Sealer
}

func newHealth(c *core, _ Config) *Health { return &Health{core: c} }

const (
	// healthStateKey holds the sweep's aggregate JSON (healthState) in
	// the settings table; healthSweepReqKey is the off-schedule sweep
	// request flag the worker checks.
	healthStateKey    = "health:state"
	healthSweepReqKey = "health:sweep-requested"

	// healthSweepInterval is how stale the last sweep may get before
	// SweepDue asks the worker for another.
	healthSweepInterval = 24 * time.Hour

	// smallArtMinSide is the minimum width and height source art must
	// have to pass the small-art rule.
	smallArtMinSide = 500

	// releaseStatusBootleg is the second RELEASESTATUS value the
	// unofficial exemption honors (pre-tagged content; the review flow
	// itself only ever writes releaseStatusUnofficial).
	releaseStatusBootleg = "bootleg"
)

// Health rule names, exactly as the API spec spells them.
const (
	ruleMissingArt       = "missing-art"
	ruleSmallArt         = "small-art"
	ruleMissingMBID      = "missing-mbid"
	ruleMissingYear      = "missing-year"
	ruleMissingGenre     = "missing-genre"
	ruleGenreWhitelist   = "genre-whitelist"
	ruleMissingLyrics    = "missing-lyrics"
	ruleMissingNarrator  = "missing-narrator"
	ruleMissingASIN      = "missing-asin"
	rulePathMismatch     = "path-mismatch"
	ruleWriteUnsynced    = "write-unsynced"
	ruleLegacyTags       = "legacy-tags"
	ruleCorruptAudio     = "corrupt-audio"
	ruleDurationMismatch = "duration-mismatch"
)

// healthRules is every implemented rule, in the order the summary lists
// ties.
var healthRules = []string{
	ruleCorruptAudio, ruleMissingArt, ruleSmallArt, ruleMissingGenre,
	ruleGenreWhitelist, ruleMissingYear, ruleMissingMBID, ruleMissingLyrics,
	ruleMissingNarrator, ruleMissingASIN, rulePathMismatch, ruleWriteUnsynced,
	ruleLegacyTags, ruleDurationMismatch,
}

var healthRuleLabels = map[string]string{
	ruleMissingArt:      "Missing cover art",
	ruleSmallArt:        "Low-resolution cover art",
	ruleMissingMBID:     "Missing MusicBrainz identifier",
	ruleMissingYear:     "Missing release year",
	ruleMissingGenre:    "Missing genre",
	ruleGenreWhitelist:  "Genre outside the canonical tree",
	ruleMissingLyrics:   "Missing lyrics",
	ruleMissingNarrator: "Missing narrator",
	ruleMissingASIN:     "Missing ASIN",
	rulePathMismatch:    "File path does not match the organize profile",
	ruleWriteUnsynced:   "File tags out of sync with the catalog",
	ruleLegacyTags:      "Legacy-only tags",
	ruleCorruptAudio:    "Corrupt audio",
	// Analyzed files only, off by more than two seconds and two percent.
	ruleDurationMismatch: "Header duration disagrees with the audio",
}

// healthRuleWeight is a rule's contribution to an item's failure
// weight: corrupt audio is the worst thing that can be true of a file,
// missing art is the most visible gap, everything else weighs one.
func healthRuleWeight(rule string) float64 {
	switch rule {
	case ruleCorruptAudio:
		return 3
	case ruleMissingArt:
		return 2
	default:
		return 1
	}
}

// itemFailWeightCap caps one item's summed rule weights, so the score
// reads as "share of items in good shape" rather than letting one
// thoroughly broken item swing it.
const itemFailWeightCap = 3.0

// itemFailWeight is one failing item's contribution to the score: its
// rules' weights summed, capped, over the cap, so a clean item gives 0
// and a thoroughly broken one 1.
func itemFailWeight(rules []string) float64 {
	w := 0.0
	for _, r := range rules {
		w += healthRuleWeight(r)
	}
	return min(w, itemFailWeightCap) / itemFailWeightCap
}

// healthScore is 100 times the weighted share of evaluated items passing
// every rule that applies to them.
func healthScore(failWeight float64, evaluated int) float64 {
	if evaluated == 0 {
		return 100
	}
	return 100 * (1 - failWeight/float64(evaluated))
}

// healthState is the aggregate JSON stored under healthStateKey.
type healthState struct {
	Score          float64 `json:"score"`
	TotalItems     int     `json:"totalItems"`
	EvaluatedItems int     `json:"evaluatedItems"`
	SweptAtNS      int64   `json:"sweptAtNs"`
}

// HealthRuleCountDTO is one rule's standing for the API. FixBlocked
// says what this install lacks to fix a rule that has a fix.
type HealthRuleCountDTO struct {
	Rule       string
	Label      string
	Failing    int
	Fixable    bool
	FixBlocked string
	// Fixing is a fix for the rule under way.
	Fixing bool
}

// HealthSummaryDTO is the health dashboard aggregate.
type HealthSummaryDTO struct {
	Score          float64
	TotalItems     int
	EvaluatedItems int
	SweptAt        time.Time
	WarmingUp      bool
	// Sweeping is a sweep running, or one an administrator asked for.
	Sweeping bool
	// SweepFailed is the last sweep having failed: the numbers are the
	// last landed sweep's.
	SweepFailed bool
	Rules       []HealthRuleCountDTO
}

// HealthIssueDTO is one failing item with the rules it fails.
type HealthIssueDTO struct {
	PID       string
	MediaType string
	Title     string
	Artist    string
	Rules     []string
	// Duration is the two lengths duration-mismatch compared, when failed.
	Duration *DurationMismatchDTO
}

// DurationMismatchDTO is a file's header length beside its decoded one:
// a book's part PartIndex, or the whole file a carved track is cut from.
type DurationMismatchDTO struct {
	HeaderMS  int64 `json:"headerMs"`
	DecodedMS int64 `json:"decodedMs"`
	PartIndex *int  `json:"partIndex,omitempty"`
	WholeFile bool  `json:"wholeFile,omitempty"`
}

func (d *DurationMismatchDTO) gap() int64 {
	g := d.DecodedMS - d.HeaderMS
	return max(g, -g)
}

// DuplicateEntityDTO is one member of a duplicate group, with the live
// tracks it holds.
type DuplicateEntityDTO struct {
	PID        string
	Name       string
	TrackCount int
}

// DuplicateGroupDTO is one duplicate finding, survivor first. Reason is
// why its members were paired, in the API's spelling (duplicateReasons).
type DuplicateGroupDTO struct {
	EntityType string
	Reason     string
	Survivor   DuplicateEntityDTO
	Losers     []DuplicateEntityDTO
}

// duplicateReasons spells each reason the catalog pairs duplicates for
// as the API does.
var duplicateReasons = map[model.DuplicateReason]string{
	model.ReasonSharedMBID:       "shared-mbid",
	model.ReasonSameCollationKey: "same-collation-key",
	model.ReasonSameAlbumName:    "same-album-name",
}

// MergeResultDTO is a duplicate merge outcome. Folds are the keys the
// merge now folds into the survivor, one per loser.
type MergeResultDTO struct {
	Merged        int
	ChildrenMoved int
	Folds         []string
}

// UpgradeMemberDTO is one encoding of a recording: an item, and the file
// it is, which tells apart the encodings one item holds.
type UpgradeMemberDTO struct {
	ItemPID    string
	FilePID    string
	Path       string
	Title      string
	Artist     string
	Codec      string
	Bitrate    int
	SampleRate int
	BitDepth   int
	Lossless   bool
	Best       bool
}

// UpgradeGroupDTO is one recording's encodings, best first.
type UpgradeGroupDTO struct {
	Members []UpgradeMemberDTO
}

// duplicateGroupCap bounds the duplicates listing, per the spec.
const duplicateGroupCap = 200

// SweepHealth walks the whole library once, stores each failing item's
// rules in the health index, prunes rows the pass did not touch (items
// now clean, deleted, or newly exempt), and writes the aggregate state.
// It runs synchronously; the main-registered health worker calls it on
// its ticker (see SweepDue), never a bare goroutine.
func (l *Health) SweepHealth(ctx context.Context) error {
	sweepStart := time.Now().UnixNano()

	unofficial, err := l.unofficialItems(ctx)
	if err != nil {
		return err
	}
	fileRules, err := l.fileDiagnosticRules(ctx)
	if err != nil {
		return err
	}
	lyricsPresent, err := l.lyricsPresence(ctx)
	if err != nil {
		// A bulk-lyrics-query failure skips the missing-lyrics rule this sweep
		// (nil map = "unknown" to itemHealthRules) rather than aborting every
		// other rule for every item; the periodic sweep re-runs and catches up.
		l.log.Warn("health: bulk lyrics presence unavailable; skipping missing-lyrics this sweep", "err", err)
		lyricsPresent = nil
	}
	moves := l.plannedMoves(ctx)
	// The genre vocabulary is loaded once for the whole sweep. A failure
	// leaves it nil, which skips genre-whitelist for this pass rather
	// than aborting every other rule for every item.
	norm, err := l.Reads.genreNormalizer(ctx)
	if err != nil {
		l.log.Warn("health: genre vocabulary unavailable; skipping genre-whitelist this sweep", "err", err)
		norm = nil
	}

	var evaluated int
	var failWeight float64
	// Only present items are in scope: archived, missing, and remote
	// items have no local file to grade.
	q := query.New(query.EntityItems).Where("state", query.OpIs, string(model.StatePresent)).Build()
	cursor := read.Cursor("")
	for {
		page, err := l.lib.QueryPage(ctx, q, cursor, 500, false, "")
		if err != nil {
			return classify(err)
		}
		held := l.heldRecordings(ctx, page.Items, fileRules)
		for _, it := range page.Items {
			fromFiles, duration := l.itemFileRules(ctx, it, fileRules, held)
			rules := l.itemHealthRules(ctx, it, unofficial[it.PID], fromFiles, moves[it.PID], lyricsPresent, norm)
			evaluated++
			if len(rules) == 0 {
				continue
			}
			failWeight += itemFailWeight(rules)
			raw, err := json.Marshal(rules)
			if err != nil {
				return &Error{Kind: KindInternal, Err: err}
			}
			detail := ""
			if duration != nil && slices.Contains(rules, ruleDurationMismatch) {
				if b, err := json.Marshal(duration); err == nil {
					detail = string(b)
				}
			}
			if err := l.db.UpsertHealthRow(ctx, wdb.HealthRow{
				ItemPID:   string(it.PID),
				MediaType: mediaTypeForKind(it.Kind),
				Title:     it.Title,
				Artist:    it.Artist,
				Rules:     string(raw),
				RuleCount: len(rules),
				SweptAtNS: sweepStart,
				Detail:    detail,
			}); err != nil {
				return &Error{Kind: KindInternal, Err: err}
			}
		}
		if !page.HasMore {
			break
		}
		cursor = page.Next
	}
	if _, err := l.db.PruneHealthRows(ctx, sweepStart); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}

	state := healthState{
		Score:          healthScore(failWeight, evaluated),
		TotalItems:     evaluated,
		EvaluatedItems: evaluated,
		SweptAtNS:      time.Now().UnixNano(),
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	if err := l.db.SettingSet(ctx, healthStateKey, string(raw), time.Now().UnixNano()); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	return nil
}

// itemHealthRules grades one item. Unofficial-marked items (and podcast
// episodes, which are not canonical-release content either) answer only
// for corrupt audio and unsynced tag writes.
func (l *Health) itemHealthRules(ctx context.Context, it *model.ItemView, exempt bool, fileRules []string, planned bool, lyricsPresent map[model.PID]bool, norm *genre.Normalizer) []string {
	var rules []string
	for _, r := range fileRules {
		if (exempt || it.Kind == model.KindEpisode) && r == ruleLegacyTags {
			continue
		}
		rules = append(rules, r)
	}
	if exempt || it.Kind == model.KindEpisode {
		return rules
	}

	// Art: the item resolver serves tracks and books alike, walking the
	// fallback chain to album and artist art. Both rules read the stored
	// source's dimensions, which the metadata-only resolve answers without
	// loading a cover per item across a whole-library sweep.
	prov, err := l.lib.ArtProvenance(ctx, model.EntityRef{Type: model.ArtTrack, PID: it.PID}, model.ArtRoleFront)
	switch {
	case err == nil:
		if prov.Width > 0 && prov.Height > 0 && (prov.Width < smallArtMinSide || prov.Height < smallArtMinSide) {
			rules = append(rules, ruleSmallArt)
		}
	case KindOf(classify(err)) == KindNotFound:
		rules = append(rules, ruleMissingArt)
	default:
		// A degraded art store never fails the item; the rule just
		// skips this sweep.
		l.log.Warn("health: resolving art", "item", it.PID, "err", err)
	}

	// Every genre-carrying kind is graded against the canonical
	// vocabulary, books included: a book's genre rides the same scalar
	// and the same browse dimension a track's does.
	if len(offTreeGenres(norm, it.Genre)) > 0 {
		rules = append(rules, ruleGenreWhitelist)
	}

	// The item's own identifier: a recording id for a track, a release
	// id for a book. Both kinds carry one, so this sits outside the kind
	// switch, and the view projects it, so the rule costs no read.
	if it.MBID == "" {
		rules = append(rules, ruleMissingMBID)
	}

	switch it.Kind {
	case model.KindTrack:
		if it.Genre == "" {
			rules = append(rules, ruleMissingGenre)
		}
		if it.Year == 0 {
			rules = append(rules, ruleMissingYear)
		}
		// Lyrics presence comes from the bulk has_lyrics pass, so the sweep
		// reads no lyrics per music item. A nil map means that pass failed
		// this sweep: skip the rule rather than flag every track (an empty
		// non-nil map is a real "no track has lyrics" and flags them all).
		if lyricsPresent != nil && !lyricsPresent[it.PID] {
			rules = append(rules, ruleMissingLyrics)
		}
	case model.KindBook:
		if it.Narrator == "" {
			rules = append(rules, ruleMissingNarrator)
		}
		if it.ASIN == "" {
			rules = append(rules, ruleMissingASIN)
		}
	}
	if planned {
		rules = append(rules, rulePathMismatch)
	}
	return rules
}

// lyricsPresence builds the set of music items carrying their own lyrics
// in one paginated pass over the query engine's has_lyrics field, so the
// sweep grades missing-lyrics from a set lookup instead of a Lyrics point
// read per item. (has_lyrics is item-own, matching the point read it
// replaces; the art rules stay on the resolve, which walks the fallback
// chain that the own-only has_art field cannot express.)
func (l *Health) lyricsPresence(ctx context.Context) (map[model.PID]bool, error) {
	present := make(map[model.PID]bool)
	q := query.New(query.EntityItems).
		Where("kind", query.OpIs, string(model.KindTrack)).
		Where("has_lyrics", query.OpIs, 1).Build()
	cursor := read.Cursor("")
	for {
		page, err := l.lib.QueryPage(ctx, q, cursor, 500, false, "")
		if err != nil {
			return nil, classify(err)
		}
		for _, it := range page.Items {
			present[it.PID] = true
		}
		if !page.HasMore {
			break
		}
		cursor = page.Next
	}
	return present, nil
}

// unofficialItems collects the pids carrying the RELEASESTATUS
// unofficial or bootleg custom tag, in one query per value rather than
// one ItemTags read per item.
func (l *Health) unofficialItems(ctx context.Context) (map[model.PID]bool, error) {
	out := map[model.PID]bool{}
	for _, v := range []string{releaseStatusUnofficial, releaseStatusBootleg} {
		items, err := l.lib.Query(ctx, query.New(query.EntityItems).
			Where("tag."+releaseStatusKey, query.OpIs, v).Build(), "")
		if err != nil {
			return nil, classify(err)
		}
		for _, it := range items {
			out[it.PID] = true
		}
	}
	return out, nil
}

// fileFinding is what the audit found about one file: the rules it
// fails and, for duration-mismatch, both lengths.
type fileFinding struct {
	rules               []string
	headerMS, decodedMS int64
	// owed is the keys an edit changed in the catalog without writing
	// them into this file.
	owed []string
}

// fileDiagnosticRules runs the audit's per-file checks once per sweep, keyed
// by file pid (or path for a finding naming none). A finding's message is
// "code: path[: detail]" upstream, so its leading word selects the rule.
func (l *Health) fileDiagnosticRules(ctx context.Context) (map[string]*fileFinding, error) {
	rep, err := l.lib.Audit(ctx, waxbin.AuditOptions{
		Only:   []model.AuditCheck{model.CheckFileDiagnostic, model.CheckCorruptAudio, model.CheckDurationMismatch},
		Sample: 1 << 20,
	})
	if err != nil {
		return nil, classify(err)
	}
	out := map[string]*fileFinding{}
	for _, f := range rep.Findings {
		key := cmp.Or(string(f.FilePID), f.Path)
		if key == "" {
			continue // capped-summary rows name no file
		}
		ff := out[key]
		if ff == nil {
			ff = &fileFinding{}
			out[key] = ff
		}
		add := func(rule string) {
			if !slices.Contains(ff.rules, rule) {
				ff.rules = append(ff.rules, rule)
			}
		}
		switch f.Check {
		case model.CheckCorruptAudio:
			add(ruleCorruptAudio)
		case model.CheckDurationMismatch:
			add(ruleDurationMismatch)
			ff.headerMS, ff.decodedMS = f.HeaderMS, f.DecodedMS
		case model.CheckFileDiagnostic:
			switch model.DiagnosticCode(f.Reason) {
			case model.DiagTagWriteUnsynced, model.DiagTagWriteLost:
				add(ruleWriteUnsynced)
			case model.DiagLegacyOnlyTags:
				add(ruleLegacyTags)
			}
		}
	}
	// What edits left owed is read with its keys, which the audit's
	// sentence only quotes. A clean-up pass's catalog-only rewrite is the
	// file's to keep, so its rows are left out.
	owed, err := l.lib.FileDiagnostics(ctx, model.DiagnosticFilter{
		Code: model.DiagTagWriteOwed, ExcludeSource: model.SourceNormalize, OmitItemPID: true,
	})
	if err != nil {
		return nil, classify(err)
	}
	for _, d := range owed {
		ff := out[string(d.FilePID)]
		if ff == nil {
			ff = &fileFinding{}
			out[string(d.FilePID)] = ff
		}
		ff.owed = append(ff.owed, d.TagKey)
	}
	return out, nil
}

// findingFor is a file's finding, by pid or else by path.
func findingFor(findings map[string]*fileFinding, filePID model.PID, path string) *fileFinding {
	if ff := findings[string(filePID)]; filePID != "" && ff != nil {
		return ff
	}
	return findings[path]
}

// duration is the finding's two lengths, nil when it has none.
func (ff *fileFinding) duration() *DurationMismatchDTO {
	if ff.headerMS <= 0 && ff.decodedMS <= 0 {
		return nil
	}
	return &DurationMismatchDTO{HeaderMS: ff.headerMS, DecodedMS: ff.decodedMS}
}

// itemFileRules gathers an item's file findings, its own file's or every
// part's for a multi-file book, and the lengths of the file furthest off.
// held is heldRecordings over the items graded with it.
func (l *Health) itemFileRules(ctx context.Context, it *model.ItemView, findings map[string]*fileFinding, held recordingHolders) ([]string, *DurationMismatchDTO) {
	if len(findings) == 0 {
		return nil, nil
	}
	rules, d, owed := l.itemFindings(ctx, it, findings)
	// Owed values make the item out of sync only where the file is to
	// carry them (owedToFiles).
	if len(owed) > 0 && !slices.Contains(rules, ruleWriteUnsynced) && len(owedToFiles(it, owed, held)) > 0 {
		rules = append(slices.Clone(rules), ruleWriteUnsynced)
	}
	return rules, d
}

// gradedFiles are the files an item is graded by: its primary, or a
// multi-part book's parts. Copies follow them and are no part of the
// grade: a finding on one belongs to the copy, not to a part it would
// misnumber.
func (l *Health) gradedFiles(ctx context.Context, it *model.ItemView) []model.ItemFileRef {
	if it.Kind == model.KindBook {
		parts, err := l.lib.ItemFiles(ctx, it.PID)
		parts = slices.DeleteFunc(parts, func(f model.ItemFileRef) bool { return f.Role == fileRoleAlternate })
		if err == nil && len(parts) > 1 {
			return parts
		}
	}
	return []model.ItemFileRef{{FilePID: it.FilePID, DisplayPath: it.DisplayPath}}
}

// itemFindings reads an item's files' findings: their rules, the worst
// duration mismatch, and the keys owed to them.
func (l *Health) itemFindings(ctx context.Context, it *model.ItemView, findings map[string]*fileFinding) ([]string, *DurationMismatchDTO, []string) {
	if parts := l.gradedFiles(ctx, it); len(parts) > 1 {
		var rules, owed []string
		var worst *DurationMismatchDTO
		for i, p := range parts {
			ff := findingFor(findings, p.FilePID, p.DisplayPath)
			if ff == nil {
				continue
			}
			for _, r := range ff.rules {
				if !slices.Contains(rules, r) {
					rules = append(rules, r)
				}
			}
			owed = append(owed, ff.owed...)
			if d := ff.duration(); d != nil && (worst == nil || d.gap() > worst.gap()) {
				d.PartIndex = &i
				worst = d
			}
		}
		return rules, worst, owed
	}
	ff := findingFor(findings, it.FilePID, it.DisplayPath)
	if ff == nil {
		return nil, nil, nil
	}
	d := ff.duration()
	if d != nil {
		d.WholeFile = it.Virtual
	}
	return ff.rules, d, ff.owed
}

// owedToFiles drops the owed keys no file is to be written: a track's
// recording id another track holds, read in held, and owedClears. A
// clean-up pass's values are left out where the rows are read.
func owedToFiles(it *model.ItemView, keys []string, held recordingHolders) []string {
	keys = owedClears(it, keys)
	if it.Kind != model.KindTrack || !slices.Contains(keys, recordingIDField) || !held.heldElsewhere(it.PID, it.MBID) {
		return keys
	}
	return slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return k == recordingIDField })
}

// owedClears drops an owed album or release-group id the item's album or
// release group no longer holds: a clear in the catalog alone, which
// nothing can strip from the files later, so a fix could never pay it.
func owedClears(it *model.ItemView, keys []string) []string {
	return slices.DeleteFunc(slices.Clone(keys), func(k string) bool {
		return (k == model.OwedAlbumMBID && it.AlbumMBID == "") ||
			(k == model.OwedReleaseGroupMBID && it.ReleaseGroupMBID == "")
	})
}

// heldRecordings reads in one query which tracks hold the recording ids
// that alone decide whether one of items is out of sync: a track owing its
// id and no other key, its files not out of sync already. A failed read
// holds none, so those items read as out of sync.
func (l *Health) heldRecordings(ctx context.Context, items []*model.ItemView, findings map[string]*fileFinding) recordingHolders {
	if len(findings) == 0 {
		return nil
	}
	var ids []string
	for _, it := range items {
		if it.Kind != model.KindTrack || it.MBID == "" {
			continue
		}
		rules, _, owed := l.itemFindings(ctx, it, findings)
		owed = owedClears(it, owed)
		if !slices.Contains(rules, ruleWriteUnsynced) && slices.Contains(owed, recordingIDField) &&
			!slices.ContainsFunc(owed, func(k string) bool { return k != recordingIDField }) {
			ids = append(ids, it.MBID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if l.heldReadHook != nil {
		l.heldReadHook(ids)
	}
	held, err := readRecordingHolders(ctx, l.lib, ids)
	if err != nil {
		l.log.Warn("health: reading who holds owed recording ids", "err", err)
		return nil
	}
	return held
}

// plannedMoves plans the default organize profile across the library
// and returns the items a pass would move, backing the path-mismatch
// rule. Best-effort: a server with no managed library (in-place roots
// only) has no canonical layout to mismatch, so the rule is skipped.
func (l *Health) plannedMoves(ctx context.Context) map[model.PID]bool {
	moves, err := l.readPlannedMoves(ctx)
	if err != nil {
		l.log.Debug("health: organize plan for path-mismatch", "err", err)
		return nil
	}
	return moves
}

// readPlannedMoves is plannedMoves with its failure. Each library plans
// under its own profile.
func (l *Health) readPlannedMoves(ctx context.Context) (map[model.PID]bool, error) {
	if l.pathPlanHook != nil {
		l.pathPlanHook(nil)
	}
	plan, err := l.lib.PlanOrganize(ctx, query.New(query.EntityItems).Build(), waxbin.OrganizeOptions{SkipDiskCheck: true})
	if err != nil {
		return nil, classify(err)
	}
	out := map[model.PID]bool{}
	for i := range plan.Actions {
		if a := &plan.Actions[i]; a.ItemPID != "" && misplaced(a) {
			out[a.ItemPID] = true
		}
	}
	return out, nil
}

// misplaced reports whether the profile wants a's file elsewhere: a move,
// or one the catalog holds back. The rule plans from the catalog alone,
// so a file whose destination is taken, or whose folder is out of reach,
// still counts.
func misplaced(a *organize.Action) bool {
	if a.Dst == "" || filepath.Clean(a.Src) == filepath.Clean(a.Dst) {
		return false
	}
	switch a.Code {
	case "", organize.HoldCollision, organize.HoldOccupied, organize.HoldOccupiedCase, organize.HoldBookHeld:
		return true
	}
	return false
}

// SummaryFor reads the dashboard aggregate: the stored sweep
// state (absent means the first sweep has not landed, reported as
// warming up) plus live per-rule counts from the health index. A caller
// who does not see everything reads the counts, totals and score over
// the items it is offered instead.
func (l *Health) SummaryFor(ctx context.Context, uc *UserCtx) (HealthSummaryDTO, error) {
	out := HealthSummaryDTO{WarmingUp: true}
	raw, err := l.db.SettingGet(ctx, healthStateKey)
	switch {
	case err == nil:
		var st healthState
		if jerr := json.Unmarshal([]byte(raw), &st); jerr == nil {
			out.Score = st.Score
			out.TotalItems = st.TotalItems
			out.EvaluatedItems = st.EvaluatedItems
			out.SweptAt = time.Unix(0, st.SweptAtNS).UTC()
			out.WarmingUp = false
		}
	case errors.Is(err, wdb.ErrNotFound):
		// Warming up: zero counts, provisional score.
	default:
		return HealthSummaryDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	out.Sweeping = l.sweeping.Load() || l.SweepRequested(ctx)
	out.SweepFailed = l.sweepFailed.Load()
	var counts map[string]int
	if seesEverything(uc) {
		if counts, err = l.db.HealthRuleCounts(ctx); err != nil {
			return HealthSummaryDTO{}, &Error{Kind: KindInternal, Err: err}
		}
	} else {
		var failWeight float64
		if counts, failWeight, err = l.offeredHealthCounts(ctx, uc); err != nil {
			return HealthSummaryDTO{}, err
		}
		// The totals and the score stay zero while warming up, as the
		// stored state's do.
		if !out.WarmingUp {
			evaluated, err := l.evaluatedFor(ctx, uc)
			if err != nil {
				return HealthSummaryDTO{}, err
			}
			out.TotalItems, out.EvaluatedItems = evaluated, evaluated
			out.Score = healthScore(failWeight, evaluated)
		}
	}
	fixing, err := l.fixingRules(ctx)
	if err != nil {
		return HealthSummaryDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	for _, rule := range healthRules {
		fixable, blocked := l.fixability(rule)
		out.Rules = append(out.Rules, HealthRuleCountDTO{
			Rule:       rule,
			Label:      healthRuleLabels[rule],
			Failing:    counts[rule],
			Fixable:    fixable,
			FixBlocked: blocked,
			Fixing:     fixing[rule],
		})
	}
	sort.SliceStable(out.Rules, func(i, j int) bool {
		return out.Rules[i].Failing > out.Rules[j].Failing
	})
	return out, nil
}

// ListHealthIssuesFor pages failing items worst first, optionally
// restricted to one rule, and only those the caller's listings offer:
// inside their library grants and content rules. A caller who sees
// everything reads every row.
func (l *Health) ListHealthIssuesFor(ctx context.Context, uc *UserCtx, rule, cursor string, limit int) ([]HealthIssueDTO, string, error) {
	afterCount, afterTitle, afterPID := 0, "", ""
	if cursor != "" {
		c, t, p, ok := l.openHealthCursor(ctx, cursor)
		if !ok {
			return nil, "", errInvalid("malformed cursor")
		}
		afterCount, afterTitle, afterPID = c, t, p
	}
	// A narrowed caller's page can fall short of what one read holds, so
	// the scan reads on in bigger steps until the page and the row that
	// proves there is a next one are in hand, or until it has read
	// healthScanBudget rows: then the page goes out short, with a sealed
	// cursor at the last row read.
	everything := seesEverything(uc)
	step := limit + 1
	if !everything {
		step = max(step, healthScanStep)
	}
	var rows []wdb.HealthRow
	scanned, cut := 0, false
	for len(rows) <= limit {
		if !everything && scanned >= healthScanBudget {
			cut = true
			break
		}
		batch, err := l.db.ListHealthRows(ctx, rule, afterCount, afterTitle, afterPID, step)
		if err != nil {
			return nil, "", &Error{Kind: KindInternal, Err: err}
		}
		if len(batch) == 0 {
			break
		}
		last := batch[len(batch)-1]
		afterCount, afterTitle, afterPID = last.RuleCount, last.Title, last.ItemPID
		read := len(batch)
		scanned += read
		if !everything {
			if batch, err = l.offeredHealthRows(ctx, uc, batch); err != nil {
				return nil, "", err
			}
		}
		rows = append(rows, batch...)
		if read < step {
			break
		}
	}
	next := ""
	switch {
	case len(rows) > limit:
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next = encodeHealthCursor(last.RuleCount, last.Title, last.ItemPID)
	case cut:
		var err error
		if next, err = l.sealHealthCursor(afterCount, afterTitle, afterPID); err != nil {
			return nil, "", err
		}
	}
	out := make([]HealthIssueDTO, 0, len(rows))
	for _, r := range rows {
		var rules []string
		if jerr := json.Unmarshal([]byte(r.Rules), &rules); jerr != nil {
			rules = nil
		}
		issue := HealthIssueDTO{
			PID:       healthAPIPID(r.MediaType, r.ItemPID),
			MediaType: r.MediaType,
			Title:     r.Title,
			Artist:    r.Artist,
			Rules:     rules,
		}
		if slices.Contains(rules, ruleDurationMismatch) && r.Detail != "" {
			var d DurationMismatchDTO
			if json.Unmarshal([]byte(r.Detail), &d) == nil {
				issue.Duration = &d
			}
		}
		out = append(out, issue)
	}
	return out, next, nil
}

// healthScanStep is how many index rows a narrowed caller's listing reads
// at a time, the size one item read takes. healthScanBudget is how many
// one page reads before it goes out short.
const (
	healthScanStep   = 400
	healthScanBudget = 4 * healthScanStep
)

// offeredHealthCounts walks the whole health index for a caller who does
// not see everything and answers, over the rows offeredHealthRows keeps,
// each rule's failing count and the summed failure weight.
func (l *Health) offeredHealthCounts(ctx context.Context, uc *UserCtx) (map[string]int, float64, error) {
	counts := map[string]int{}
	var failWeight float64
	afterCount, afterTitle, afterPID := 0, "", ""
	for {
		batch, err := l.db.ListHealthRows(ctx, "", afterCount, afterTitle, afterPID, healthScanStep)
		if err != nil {
			return nil, 0, &Error{Kind: KindInternal, Err: err}
		}
		if len(batch) == 0 {
			break
		}
		last := batch[len(batch)-1]
		afterCount, afterTitle, afterPID = last.RuleCount, last.Title, last.ItemPID
		read := len(batch)
		if batch, err = l.offeredHealthRows(ctx, uc, batch); err != nil {
			return nil, 0, err
		}
		for _, r := range batch {
			var rules []string
			if json.Unmarshal([]byte(r.Rules), &rules) != nil {
				continue
			}
			for _, rule := range rules {
				counts[rule]++
			}
			failWeight += itemFailWeight(rules)
		}
		if read < healthScanStep {
			break
		}
	}
	return counts, failWeight, nil
}

// evaluatedFor counts the items a sweep grades, the present ones,
// that the caller is offered as offeredHealthRows reads it: its grants,
// tag rules and explicit toggle.
func (l *Health) evaluatedFor(ctx context.Context, uc *UserCtx) (int, error) {
	b := visibleItems().Where("state", query.OpIs, string(model.StatePresent))
	for _, n := range l.Grants.contentNarrow(ctx, uc) {
		b = b.WhereNode(n)
	}
	if grants := l.Grants.node(ctx, uc); grants != nil {
		b = b.WhereNode(grants)
	}
	n, err := l.lib.Count(ctx, b.Build(), "")
	if err != nil {
		return 0, classify(err)
	}
	return n, nil
}

// offeredHealthRows keeps the rows whose items the caller's listings
// offer: inside their library grants and content rules, and not in the
// trash. An item the catalog no longer holds is not offered.
func (l *Health) offeredHealthRows(ctx context.Context, uc *UserCtx, rows []wdb.HealthRow) ([]wdb.HealthRow, error) {
	pids := make([]model.PID, len(rows))
	for i, r := range rows {
		pids[i] = model.PID(r.ItemPID)
	}
	views, err := l.itemViewsByPID(ctx, pids)
	if err != nil {
		return nil, err
	}
	verdicts, err := l.Grants.tagVerdicts(ctx, uc, slices.Collect(maps.Values(views)))
	if err != nil {
		return nil, err
	}
	kept := make([]wdb.HealthRow, 0, len(rows))
	for _, r := range rows {
		if v, ok := views[model.PID(r.ItemPID)]; ok && l.Grants.offersWith(ctx, uc, verdicts, v) {
			kept = append(kept, r)
		}
	}
	return kept, nil
}

// healthAPIPID renders a stored bare item pid with the API prefix its
// media type implies.
func healthAPIPID(mediaType, pid string) string {
	kind, ok := kindForMediaType(mediaType)
	if !ok {
		kind = model.KindTrack
	}
	return apiPID(prefixForKind(kind), model.PID(pid))
}

// encodeHealthCursor renders the issues listing's three-part keyset
// cursor: ruleCount, base64url(title) (titles are free text), and the
// bare item pid, dot-separated. The base64url alphabet and the other
// two parts are dot-free, so parsing is a strict three-way split.
func encodeHealthCursor(count int, title, pid string) string {
	return strconv.Itoa(count) + "." + base64.RawURLEncoding.EncodeToString([]byte(title)) + "." + pid
}

// A sealed issues cursor: the rule count, the bare pid, the title's
// first healthCursorTitle bytes with their length and a digest of the
// whole title, one size whatever the row holds. A longer title is read
// back from the row by its pid, when the digest says it is still the one.
const (
	sealedHealthCursor = "s."
	healthCursorPID    = 26
	healthCursorTitle  = 64
	healthCursorDigest = 16
	healthCursorSize   = 1 + 4 + healthCursorPID + 1 + healthCursorTitle + healthCursorDigest
)

// healthTitleDigest is what a sealed cursor keeps of a whole title.
func healthTitleDigest(title string) []byte {
	sum := sha256.Sum256([]byte(title))
	return sum[:healthCursorDigest]
}

// sealHealthCursor seals a cursor standing on the last row a cut page
// read, which is usually one the caller may not see: the position comes
// back with the next request, and nothing of the row, its title's length
// included, goes to anyone.
func (l *Health) sealHealthCursor(count int, title, pid string) (string, error) {
	if len(pid) != healthCursorPID || count < 0 || int64(count) > math.MaxUint32 {
		return "", &Error{Kind: KindInternal, Msg: "an issues cursor cannot stand on row " + pid}
	}
	buf := make([]byte, healthCursorSize)
	n := min(len(title), healthCursorTitle)
	if len(title) > n {
		buf[0] = 1
	}
	binary.BigEndian.PutUint32(buf[1:5], uint32(count))
	copy(buf[5:], pid)
	buf[5+healthCursorPID] = byte(n)
	copy(buf[6+healthCursorPID:], title[:n])
	copy(buf[healthCursorSize-healthCursorDigest:], healthTitleDigest(title))
	sealed, err := l.cursorSealer.Seal(buf)
	if err != nil {
		return "", &Error{Kind: KindInternal, Err: err}
	}
	return sealedHealthCursor + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// openHealthCursor parses an issues cursor, sealed or not. A sealed one
// over a longer title takes the rest of it from the row, where the row
// still stands as the cursor left it (its count and its title's digest
// unchanged); otherwise the position is the title's first bytes, which
// at worst reads a few rows sharing them twice, and never skips one.
func (l *Health) openHealthCursor(ctx context.Context, s string) (count int, title, pid string, ok bool) {
	rest, sealed := strings.CutPrefix(s, sealedHealthCursor)
	if !sealed {
		return decodeHealthCursor(s)
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return 0, "", "", false
	}
	buf, err := l.cursorSealer.Open(raw)
	if err != nil || len(buf) != healthCursorSize || buf[0] > 1 {
		return 0, "", "", false
	}
	pid = string(buf[5 : 5+healthCursorPID])
	n := int(buf[5+healthCursorPID])
	if n > healthCursorTitle || !model.PID(pid).Valid() {
		return 0, "", "", false
	}
	count, title = int(binary.BigEndian.Uint32(buf[1:5])), string(buf[6+healthCursorPID:6+healthCursorPID+n])
	if buf[0] == 1 {
		digest := buf[healthCursorSize-healthCursorDigest:]
		if row, err := l.db.HealthRowByItem(ctx, pid); err == nil && row.RuleCount == count &&
			strings.HasPrefix(row.Title, title) && bytes.Equal(healthTitleDigest(row.Title), digest) {
			title = row.Title
		}
	}
	return count, title, pid, true
}

// decodeHealthCursor strictly parses an issues cursor; ok is false for
// anything encodeHealthCursor did not produce.
func decodeHealthCursor(s string) (count int, title, pid string, ok bool) {
	parts := strings.Split(s, ".")
	if len(parts) != 3 || parts[2] == "" {
		return 0, "", "", false
	}
	n, err := strconv.Atoi(parts[0])
	if err != nil || n < 0 {
		return 0, "", "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0, "", "", false
	}
	if !model.PID(parts[2]).Valid() {
		return 0, "", "", false
	}
	return n, string(raw), parts[2], true
}

// QueueHealthSweep flags an off-schedule full sweep. The 202 answers
// immediately; the main-registered health worker sees the flag on its
// next tick and runs RunHealthSweep. The flag names who asked and when,
// so a request made while a sweep runs outlives that sweep.
func (l *Health) QueueHealthSweep(ctx context.Context, uc *UserCtx) error {
	if !uc.Admin {
		return &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	now := time.Now().UnixNano()
	if err := l.db.SettingSet(ctx, healthSweepReqKey, uc.ID+"@"+strconv.FormatInt(now, 10), now); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	l.Jobs.emitEveryoneEvent(ctx, eventHealth)
	return nil
}

// sweepRequest is the pending request's flag, empty when none is.
func (l *Health) sweepRequest(ctx context.Context) string {
	v, err := l.db.SettingGet(ctx, healthSweepReqKey)
	if err != nil {
		return ""
	}
	return v
}

// SweepRequested reports whether an admin has asked for an off-schedule
// sweep.
func (l *Health) SweepRequested(ctx context.Context) bool {
	return l.sweepRequest(ctx) != ""
}

// RunHealthSweep is the health worker's sweep: it shows as sweeping while
// it runs, answers the request it found waiting once it lands, and tells
// every account the summary moved.
func (l *Health) RunHealthSweep(ctx context.Context) error {
	req := l.sweepRequest(ctx)
	l.sweeping.Store(true)
	err := l.SweepHealth(ctx)
	l.sweepEnded(ctx, req, err)
	return err
}

// sweepEnded settles a sweep that answered req (empty when none asked): a
// failure answers it too, one cut short by a stop or a hand-off keeps it.
// Accounts hear of a landing, a requested end, and a run's first failure.
func (l *Health) sweepEnded(ctx context.Context, req string, err error) {
	stopping := err != nil && (ctx.Err() != nil || KindOf(err) == KindMaintenance)
	if req != "" && !stopping {
		if derr := l.db.SettingDeleteIf(ctx, healthSweepReqKey, req); derr != nil {
			l.log.Warn("health: clearing sweep request", "err", derr)
		}
	}
	l.sweeping.Store(false)
	if stopping {
		return
	}
	if failedBefore := l.sweepFailed.Swap(err != nil); err == nil || !failedBefore || req != "" {
		l.Jobs.emitEveryoneEvent(ctx, eventHealth)
	}
}

// SweepDue reports whether the main-registered health worker
// should sweep now: an explicit request is pending, no sweep has ever
// completed, or the last one is older than healthSweepInterval. Main's
// ticker loop calls this, then RunHealthSweep, synchronously on the
// supervised worker.
func (l *Health) SweepDue(ctx context.Context) bool {
	if l.library.Maintenance() {
		return false
	}
	if l.SweepRequested(ctx) {
		return true
	}
	raw, err := l.db.SettingGet(ctx, healthStateKey)
	if err != nil {
		return true // never swept (or unreadable state): sweep
	}
	var st healthState
	if jerr := json.Unmarshal([]byte(raw), &st); jerr != nil {
		return true
	}
	return time.Since(time.Unix(0, st.SweptAtNS)) > healthSweepInterval
}

// ListDuplicateGroups runs the catalog's duplicate audits and maps the
// findings to merge-ready groups, survivor first, capped at
// duplicateGroupCap.
func (l *Health) ListDuplicateGroups(ctx context.Context, uc *UserCtx) ([]DuplicateGroupDTO, error) {
	if !uc.Admin {
		return nil, &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	// The release-group check is here for catalogs that predate the
	// mbid-first group key: nothing this server does can put one
	// MusicBrainz id on two groups now (an entity edit that would is
	// refused, and a scan of an edition carrying the id adopts it into
	// the group already holding it), but a catalog forked by an older
	// build still carries the pair, and the contract has always
	// promised release-group groups here.
	rep, err := l.lib.Audit(ctx, waxbin.AuditOptions{
		Only: []model.AuditCheck{
			model.CheckDuplicateArtist, model.CheckDuplicateAlbum,
			model.CheckDuplicateGenre, model.CheckDuplicateReleaseGroup,
		},
	})
	if err != nil {
		return nil, classify(err)
	}
	out := make([]DuplicateGroupDTO, 0, min(len(rep.Findings), duplicateGroupCap))
	for _, f := range rep.Findings {
		if f.MergeType == "" || len(f.Members) < 2 {
			continue
		}
		if len(out) >= duplicateGroupCap {
			break
		}
		reason, ok := duplicateReasons[model.DuplicateReason(f.Reason)]
		if !ok {
			l.log.Warn("health: a duplicate finding with a reason the listing does not know; left out",
				"reason", f.Reason, "type", string(f.MergeType))
			continue
		}
		member := func(m model.DuplicateMember) DuplicateEntityDTO {
			return DuplicateEntityDTO{PID: string(m.PID), Name: m.Name, TrackCount: m.TrackCount}
		}
		g := DuplicateGroupDTO{
			EntityType: strings.ReplaceAll(string(f.MergeType), "_", "-"),
			Reason:     reason,
			Survivor:   member(f.Members[0]),
			Losers:     make([]DuplicateEntityDTO, 0, len(f.Members)-1),
		}
		for _, m := range f.Members[1:] {
			g.Losers = append(g.Losers, member(m))
		}
		out = append(out, g)
	}
	return out, nil
}

// MergeDuplicates merges the losers into the survivor atomically.
func (l *Health) MergeDuplicates(ctx context.Context, uc *UserCtx, entityType, survivorPid string, loserPids []string) (MergeResultDTO, error) {
	if !uc.Admin {
		return MergeResultDTO{}, &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	met, ok := mergeEntityForType(entityType)
	if !ok {
		return MergeResultDTO{}, errInvalid("unknown entity type " + entityType)
	}
	if len(loserPids) == 0 {
		return MergeResultDTO{}, errInvalid("loserPids are required")
	}
	survivor, ok := bareEntityPID(survivorPid)
	if !ok {
		return MergeResultDTO{}, errInvalid("bad entity pid " + survivorPid)
	}
	losers := make([]model.PID, 0, len(loserPids))
	for _, p := range loserPids {
		pid, ok := bareEntityPID(p)
		if !ok {
			return MergeResultDTO{}, errInvalid("bad entity pid " + p)
		}
		if pid == survivor {
			return MergeResultDTO{}, errInvalid("survivorPid cannot also be a loser")
		}
		losers = append(losers, pid)
	}
	reports, err := l.lib.MergeMany(ctx, met, survivor, losers)
	if err != nil {
		// The catalog's miss names the entity by its bare catalog pid.
		if KindOf(err) == KindNotFound {
			return MergeResultDTO{}, errNotFound("no such entity")
		}
		return MergeResultDTO{}, classify(err)
	}
	res := MergeResultDTO{Merged: len(reports), Folds: []string{}}
	for _, r := range reports {
		res.ChildrenMoved += r.Children
		res.Folds = append(res.Folds, r.Folds...)
	}
	l.Audit.Record(ctx, uc, "entity.merge",
		AuditTarget{Kind: entityType, PID: survivorPid},
		map[string]any{"losers": loserPids, "childrenMoved": res.ChildrenMoved, "folds": res.Folds})
	return res, nil
}

// bareEntityPID accepts both the bare catalog pids the duplicates
// listing returns (it reports genres and albums bare) and a prefixed
// API pid, yielding the bare pid.
func bareEntityPID(s string) (model.PID, bool) {
	if _, pid, ok := parseAPIPID(s); ok {
		return pid, true
	}
	pid := model.PID(s)
	return pid, pid.Valid()
}

// ListUpgradeGroups reports same-recording different-encoding groups,
// best quality first within each: an item holding a lesser encoding of
// its recording, then items the fingerprint index ties together.
func (l *Health) ListUpgradeGroups(ctx context.Context, uc *UserCtx) ([]UpgradeGroupDTO, error) {
	if !uc.Admin {
		return nil, &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	groups, err := l.lib.FindUpgrades(ctx)
	if err != nil {
		// The listing names no resource, so a miss inside the catalog's
		// walk is its fault, never a 404.
		if KindOf(err) == KindNotFound {
			l.log.Error("listing upgrade groups", "err", err)
			return nil, &Error{Kind: KindInternal, Err: err}
		}
		return nil, classify(err)
	}
	out := make([]UpgradeGroupDTO, 0, len(groups))
	for _, g := range groups {
		dg := UpgradeGroupDTO{Members: make([]UpgradeMemberDTO, 0, len(g.Members))}
		alike := alikeMembers(g.Members)
		for _, m := range g.Members {
			path := ""
			if alike[m.FilePID] {
				if f, err := l.lib.File(ctx, m.FilePID); err == nil {
					path = f.DisplayPath
				}
			}
			// Upgrade groups are track-only upstream (FindUpgrades
			// queries the tracks entity), so the prefix is fixed.
			dg.Members = append(dg.Members, UpgradeMemberDTO{
				ItemPID:    apiPID(PrefixTrack, m.ItemPID),
				FilePID:    string(m.FilePID),
				Path:       path,
				Title:      m.Title,
				Artist:     m.Artist,
				Codec:      m.Codec,
				Bitrate:    m.Bitrate,
				SampleRate: m.SampleRate,
				BitDepth:   m.BitDepth,
				Lossless:   m.Lossless,
				Best:       m.Best,
			})
		}
		out = append(out, dg)
	}
	return out, nil
}

// alikeMembers are the members of an upgrade group another member
// shares a codec and a bitrate with. Their files' names are what tell
// them apart, so only theirs are read; the rest go without a path.
func alikeMembers(ms []waxbin.UpgradeCandidate) map[model.PID]bool {
	type quality struct {
		codec   string
		bitrate int
	}
	n := map[quality]int{}
	for _, m := range ms {
		n[quality{m.Codec, m.Bitrate}]++
	}
	out := map[model.PID]bool{}
	for _, m := range ms {
		if n[quality{m.Codec, m.Bitrate}] > 1 {
			out[m.FilePID] = true
		}
	}
	return out
}

// UpgradeResolveDTO names what a resolve keeps and trashes: whole items
// across items, or files of the kept item within it.
type UpgradeResolveDTO struct {
	KeepItemPID    string
	RemoveItemPIDs []string
	KeepFilePID    string
	RemoveFilePIDs []string
}

// ResolveUpgrade keeps one encoding and moves the named inferior ones to
// the trash (recoverable within the retention window): items across
// items, files within one.
func (l *Health) ResolveUpgrade(ctx context.Context, uc *UserCtx, req UpgradeResolveDTO) (int, error) {
	if !uc.Admin {
		return 0, &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	keepPrefix, keep, ok := parseAPIPID(req.KeepItemPID)
	if !ok || !itemPrefix(keepPrefix) {
		return 0, errInvalid("bad item pid " + req.KeepItemPID)
	}
	switch {
	case len(req.RemoveItemPIDs) > 100 || len(req.RemoveFilePIDs) > 100:
		return 0, errInvalid("a resolve names at most 100 files or items")
	case len(req.RemoveItemPIDs) > 0 && len(req.RemoveFilePIDs) > 0:
		return 0, errInvalid("name either removeItemPids or removeFilePids, not both")
	case len(req.RemoveFilePIDs) > 0:
		return l.resolveUpgradeFiles(ctx, uc, keep, req)
	case len(req.RemoveItemPIDs) == 0:
		return 0, errInvalid("removeItemPids or removeFilePids are required")
	}
	if err := l.Settings.CheckWritable(ctx, ""); err != nil {
		return 0, err
	}
	removes := make([]model.PID, 0, len(req.RemoveItemPIDs))
	carved := false
	for _, p := range req.RemoveItemPIDs {
		prefix, pid, ok := parseAPIPID(p)
		if !ok || !itemPrefix(prefix) {
			return 0, errInvalid("bad item pid " + p)
		}
		if pid == keep {
			return 0, errInvalid("keepItemPid cannot also be removed")
		}
		// Judged by the resolved item's kind, not the request's prefix:
		// the catalog pid is the bare ULID, so an episode wearing a tr-
		// prefix would pass a prefix check and reach the catalog's
		// refusal, which reads back in CLI verbs. The read also answers
		// not-found for a typo before anything moves, the same courtesy
		// the keeper gets below.
		it, err := l.lib.Get(ctx, pid)
		if err != nil {
			return 0, classify(err)
		}
		if it.Kind == model.KindEpisode {
			return 0, errEpisodeNotDeletable()
		}
		carved = carved || it.Virtual
		// Every file goes with the item, so every one's library has to
		// take the move: a copy left in a read-only one would keep the
		// item, on its lesser encoding.
		refs, err := l.lib.ItemFiles(ctx, pid)
		if err != nil {
			return 0, classify(err)
		}
		for _, ref := range refs {
			if err := l.Settings.CheckWritable(ctx, string(ref.LibraryPID)); err != nil {
				return 0, err
			}
		}
		removes = append(removes, pid)
	}
	// Verify the keeper exists so a typo answers not-found before
	// anything moves.
	if _, err := l.lib.Get(ctx, keep); err != nil {
		return 0, classify(err)
	}
	plan, err := l.lib.PlanDeletePIDs(ctx, removes, model.DeleteTrash)
	if err != nil {
		return 0, planRefusal(err, carved)
	}
	// Finished and recorded once started, as a delete is.
	ctx = context.WithoutCancel(ctx)
	run, err := l.applyUpgradeDelete(ctx, plan, "")
	switch {
	case run.changed():
		apiOf := make(map[model.PID]string, len(req.RemoveItemPIDs))
		for _, p := range req.RemoveItemPIDs {
			if _, pid, ok := parseAPIPID(p); ok {
				apiOf[pid] = p
			}
		}
		var removed []string
		for _, pid := range removes {
			if !run.left(pid) {
				removed = append(removed, apiOf[pid])
			}
		}
		l.Audit.Record(ctx, uc, "items.delete",
			AuditTarget{Kind: "item", PID: req.KeepItemPID},
			run.record(map[string]any{"reason": "quality-upgrade", "removed": removed, "trashed": run.trashed()},
				func(item model.PID) string { return apiOf[item] }))
	case errors.Is(err, errNothingDeleted):
		l.Audit.Record(ctx, uc, "items.delete.refused",
			AuditTarget{Kind: "item", PID: req.KeepItemPID},
			map[string]any{"reason": "quality-upgrade", "removed": req.RemoveItemPIDs, "error": err.Error()})
	}
	if err != nil {
		return 0, err
	}
	return run.trashed(), nil
}

// resolveUpgradeFiles trashes lesser encodings one item holds as its
// files, keeping the named one. A copy of a removed file's audio goes
// with it, so the place the removed file leaves can only go to the kept
// encoding, and the alternates go before the primary for the same
// reason. A copy in a read-only library stays when the kept encoding is
// in a writable one, which the catalog promotes first.
func (l *Health) resolveUpgradeFiles(ctx context.Context, uc *UserCtx, item model.PID, req UpgradeResolveDTO) (int, error) {
	if req.KeepFilePID == "" {
		return 0, errInvalid("keepFilePid is required with removeFilePids")
	}
	refs, err := l.lib.ItemFiles(ctx, item)
	if err != nil {
		return 0, classify(err)
	}
	byPID := make(map[string]model.ItemFileRef, len(refs))
	for _, ref := range refs {
		byPID[string(ref.FilePID)] = ref
	}
	if _, ok := byPID[req.KeepFilePID]; !ok {
		return 0, errNotFound("item " + req.KeepItemPID + " has no file " + FileAPIPID(req.KeepFilePID))
	}
	essences := map[string]bool{}
	going := map[string]bool{}
	for _, fp := range req.RemoveFilePIDs {
		if fp == req.KeepFilePID {
			return 0, errInvalid("keepFilePid cannot also be removed")
		}
		if _, ok := byPID[fp]; !ok {
			return 0, errNotFound("item " + req.KeepItemPID + " has no file " + FileAPIPID(fp))
		}
		going[fp] = true
		if f, err := l.lib.File(ctx, model.PID(fp)); err == nil && f.EssenceHash != "" {
			essences[f.EssenceHash] = true
		}
	}
	for _, ref := range refs {
		fp := string(ref.FilePID)
		if going[fp] || fp == req.KeepFilePID || ref.Role != fileRoleAlternate {
			continue
		}
		if f, err := l.lib.File(ctx, ref.FilePID); err == nil && essences[f.EssenceHash] {
			going[fp] = true
		}
	}
	named := make(map[string]bool, len(req.RemoveFilePIDs))
	for _, fp := range req.RemoveFilePIDs {
		named[fp] = true
	}
	keeperWritable := l.Settings.CheckWritable(ctx, string(byPID[req.KeepFilePID].LibraryPID)) == nil
	var files []model.PID
	for _, primaryLast := range []bool{false, true} {
		for _, ref := range refs {
			if !going[string(ref.FilePID)] || (ref.Role == fileRoleAlternate) == primaryLast {
				continue
			}
			if err := l.Settings.CheckWritable(ctx, string(ref.LibraryPID)); err != nil {
				if keeperWritable && !named[string(ref.FilePID)] && KindOf(err) == KindReadOnly {
					continue
				}
				return 0, err
			}
			files = append(files, ref.FilePID)
		}
	}
	plan, err := l.lib.PlanDeleteFiles(ctx, files, model.DeleteTrash)
	if err != nil {
		return 0, classify(err)
	}
	ctx = context.WithoutCancel(ctx)
	run, err := l.applyUpgradeDelete(ctx, plan, item)
	switch {
	case run.changed():
		removed := slices.DeleteFunc(slices.Clone(files), func(f model.PID) bool {
			_, stayed := run.stayed[f]
			return stayed
		})
		l.Audit.Record(ctx, uc, "items.delete-files",
			AuditTarget{Kind: "item", PID: req.KeepItemPID},
			run.record(map[string]any{"reason": "quality-upgrade", "kept": req.KeepFilePID, "removed": removed, "trashed": run.trashed()},
				func(model.PID) string { return req.KeepItemPID }))
	case errors.Is(err, errNothingDeleted):
		l.Audit.Record(ctx, uc, "items.delete-files.refused",
			AuditTarget{Kind: "item", PID: req.KeepItemPID},
			map[string]any{"reason": "quality-upgrade", "kept": req.KeepFilePID, "removed": files, "error": err.Error()})
	}
	if err != nil {
		return 0, err
	}
	return run.trashed(), nil
}

// upgradeRun is what an upgrade's move to the trash did: its plan, the
// catalog's report, and each planned file that stayed, with why.
type upgradeRun struct {
	plan   *trash.Plan
	rep    *trash.Report
	stayed map[model.PID]stayedFile
}

// trashed is how many files went to the trash.
func (r upgradeRun) trashed() int {
	if r.rep == nil {
		return 0
	}
	return r.rep.Trashed
}

// changed reports whether the run moved a file, counting one a failed
// catalog write left in the trash.
func (r upgradeRun) changed() bool {
	return r.trashed() > 0 || leftItsPlace(r.stayed)
}

// left reports whether a planned file of item stayed, which keeps it. A
// CUE rip's file is planned once, under the first of its tracks named,
// and keeps every track it plays.
func (r upgradeRun) left(item model.PID) bool {
	for _, a := range r.plan.Actions {
		if _, ok := r.stayed[a.FilePID]; ok && (a.ItemPID == item || slices.Contains(a.Tracks, item)) {
			return true
		}
	}
	return false
}

// record adds to an upgrade's audit detail the files the run left, as a
// delete records them: how many, and each with its item (as itemPID
// names it), its name, why, and where a failure left it.
func (r upgradeRun) record(detail map[string]any, itemPID func(model.PID) string) map[string]any {
	var failures []map[string]string
	for _, a := range r.plan.Actions {
		if left, ok := r.stayed[a.FilePID]; ok {
			failures = append(failures, left.audited(itemPID(a.ItemPID), a))
		}
	}
	if len(failures) > 0 {
		detail["failed"], detail["failures"] = len(failures), failures
	}
	return detail
}

// applyUpgradeDelete moves an upgrade's lesser encodings to the trash.
// A file the plan cannot take refuses the resolve before anything
// moves, as does, for files of one item, a cue rip's file that plays
// other tracks too; a run that moved nothing is refused as a delete
// is, and a move that fails after others went refuses the resolve with
// how many did, rather than answering a smaller count as success.
func (l *Health) applyUpgradeDelete(ctx context.Context, plan *trash.Plan, item model.PID) (upgradeRun, error) {
	for _, a := range plan.Actions {
		if a.Skip {
			return upgradeRun{}, &Error{Kind: KindConflict, Msg: filepath.Base(a.Src) + ": " + a.Reason}
		}
		if item != "" && ripPlaysOthers(a, item) {
			return upgradeRun{}, errCueRipPart()
		}
	}
	rep, stayed, err := l.Tools.applyDeletion(ctx, plan)
	if err != nil {
		return upgradeRun{}, err
	}
	run := upgradeRun{plan: plan, rep: rep, stayed: stayed}
	if refused := l.Tools.deletionRefused(plan, rep, stayed); refused != nil {
		return run, refused
	}
	if left := rep.Errored + rep.Skipped; left > 0 {
		for _, a := range plan.Actions {
			if stay, ok := stayed[a.FilePID]; ok {
				return run, upgradeLeftError(left, a, stay)
			}
		}
		return run, &Error{Kind: KindConflict, Msg: fmt.Sprintf("%d of the files could not be moved to the trash", left)}
	}
	return run, nil
}

// upgradeLeftError refuses an upgrade some of whose files did not go, by
// the first of them, said as its delete warning says it: one a failed
// catalog write left removed or in the trash is not one that stayed.
func upgradeLeftError(left int, a trash.Action, stay stayedFile) *Error {
	msg := fmt.Sprintf("%d of the files could not be moved to the trash: %s", left, stay.why)
	if disk := stay.failure.Disk; disk != "" && disk != trash.DiskInPlace {
		msg = fmt.Sprintf("%d of the files did not go to the trash as planned: %s", left, stayedWarning(a, stay))
	}
	return &Error{Kind: KindConflict, Msg: msg}
}
