package match

import (
	"cmp"
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/colespringer/waxdeck/server/internal/sourcenoise"
)

// Config tunes the engine. The zero value uses the defaults the
// evaluation corpus was calibrated against.
type Config struct {
	// AutoApplyThreshold is the distance at or below which the best
	// candidate applies without review. Calibrated for precision first:
	// a wrong auto apply is worse than any amount of queued review.
	AutoApplyThreshold float64
	// SinglesAutoApplyThreshold is the distance at or below which a
	// one-track unit's best candidate may auto apply. Stricter than
	// the album threshold because a lone track carries a fraction of
	// an album's evidence; defaults to half AutoApplyThreshold.
	SinglesAutoApplyThreshold float64
	// MaxCandidates caps the ranked candidates a proposal keeps; a release
	// the library holds is kept past it (maxHeldOffers).
	MaxCandidates int
	// MaxFingerprintLookups caps AcoustID lookups per unit; consensus
	// usually stops the spend well before the cap.
	MaxFingerprintLookups int
	// MinHitScore discards fingerprint hits below this confidence.
	MinHitScore float64
	// Weights tunes the distance model.
	Weights Weights
	// BestMatchMaxDistance and BestMatchMargin judge a top candidate a
	// submission asked to take without review (JudgeBest).
	BestMatchMaxDistance float64
	BestMatchMargin      float64
}

func (c Config) withDefaults() Config {
	if c.AutoApplyThreshold == 0 {
		c.AutoApplyThreshold = 0.08
	}
	if c.SinglesAutoApplyThreshold == 0 {
		c.SinglesAutoApplyThreshold = c.AutoApplyThreshold / 2
	}
	if c.MaxCandidates == 0 {
		c.MaxCandidates = 5
	}
	if c.MaxFingerprintLookups == 0 {
		c.MaxFingerprintLookups = 10
	}
	if c.MinHitScore == 0 {
		c.MinHitScore = 0.5
	}
	// Both at the precision edge of the evaluation corpus's safe window:
	// the floor at its farthest correct top (a single 4 s off its release),
	// the margin at its narrowest correct gap.
	if c.BestMatchMaxDistance == 0 {
		c.BestMatchMaxDistance = 0.0313
	}
	if c.BestMatchMargin == 0 {
		c.BestMatchMargin = 0.1413
	}
	return c
}

// maxRecordingSearches caps the distinct recording-search queries one unit
// issues, bounding provider spend for a large folder of loose tracks. A single
// acquired video needs one; a mislabeled album is covered by its lead tracks.
const maxRecordingSearches = 4

// Engine runs the pipeline against one CandidateSource.
type Engine struct {
	source CandidateSource
	cfg    Config
}

// NewEngine builds an engine over a candidate source.
func NewEngine(source CandidateSource, cfg Config) *Engine {
	return &Engine{source: source, cfg: cfg.withDefaults()}
}

// Config is the engine's configuration with its defaults filled in.
func (e *Engine) Config() Config { return e.cfg }

// Identify gathers candidates for a unit, scores them, and decides. An
// entirely failed gather returns the error. One where a lookup failed while
// other paths found candidates ranks what was found and is marked
// incomplete (Proposal.Incomplete), so it is reviewed rather than applied.
func (e *Engine) Identify(ctx context.Context, unit Unit) (*Proposal, error) {
	var (
		candidates []*Release
		seen       = make(map[string]bool)
		firstErr   error
	)
	keep := func(rs ...*Release) {
		for _, r := range rs {
			if r == nil || r.MBID == "" || seen[r.MBID] || len(r.Tracks) == 0 {
				continue
			}
			seen[r.MBID] = true
			candidates = append(candidates, r)
		}
	}

	// Tagged release id first: it is the strongest claim the files make.
	tagged := majorityTag(unit, "MUSICBRAINZ_ALBUMID")
	if tagged != "" {
		r, err := e.source.ReleaseByMBID(ctx, tagged)
		if err != nil {
			firstErr = err
		}
		keep(r)
		// One merged into another answers under the other's id.
		if r != nil && r.MBID != "" {
			tagged = r.MBID
		}
	}

	// Fingerprint consensus across the unit's members.
	groups, err := e.fingerprintConsensus(ctx, unit)
	if err != nil && firstErr == nil {
		firstErr = err
	}
	for _, rg := range groups {
		rs, err := e.source.ReleasesByGroup(ctx, rg)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		keep(rs...)
	}

	// Text search from whatever the tags collectively claim.
	album := unitAlbum(unit)
	if album != "" {
		rs, err := e.source.SearchReleases(ctx, unitAlbumArtist(unit), album, len(unit.Tracks))
		if err != nil && firstErr == nil {
			firstErr = err
		}
		keep(rs...)
	}

	// Recording search: the descriptive last resort, and the only text path for
	// loose tracks that carry a title but no album (an acquired video, a
	// mislabeled file). It runs when the album paths had nothing to key on, and
	// reads the "Artist - Track" titles and channel-style artist tags that
	// acquired content is shaped by. An album the paths found nothing for is
	// named to it: a compilation answers no search for a track's artist.
	capped, unlisted, pageEnd := false, false, 0
	var listed []ListedRecording
	if album == "" || len(candidates) == 0 {
		searched := make(map[string]bool)
		searches := 0
		for _, t := range unit.Tracks {
			if searches >= maxRecordingSearches {
				break
			}
			artist, title, named, ok := recordingQuery(t)
			if !ok {
				continue
			}
			key := artist + "\x00" + title + "\x00" + named
			if searched[key] {
				continue
			}
			searched[key] = true
			searches++
			rs, err := e.source.SearchRecordings(ctx, artist, title, named, album)
			if err != nil && firstErr == nil {
				firstErr = err
			}
			capped = capped || rs.Capped
			if rs.Unlisted && len(rs.Listed) > 0 {
				unlisted, pageEnd = true, max(pageEnd, rs.Listed[len(rs.Listed)-1].Score)
			}
			for _, l := range rs.Listed {
				if l.MBID != "" && !slices.ContainsFunc(listed, func(o ListedRecording) bool { return o.MBID == l.MBID }) {
					listed = append(listed, l)
				}
			}
			keep(rs.Releases...)
		}
	}

	if len(candidates) == 0 && firstErr != nil {
		return nil, firstErr
	}

	// One ranking serves the stored candidates, the matcher's decision and
	// accept-best: all score the unit as judgedUnit reads it.
	proposal := &Proposal{Unit: unit, judgedUnit: judgedUnit(unit), Tagged: tagged, capped: capped, listed: listed, unlisted: unlisted, pageEnd: pageEnd, cfg: e.cfg, incomplete: firstErr}
	proposal.found = proposal.rank(candidates, tagged)
	proposal.Decision = proposal.decide(proposal.found, false)
	// What is stored stops at the cut, and what the library holds is beside
	// it: an offer, on which nothing above was judged.
	e.offerHeld(ctx, proposal)
	return proposal, nil
}

// rank scores candidates for the unit and orders them.
func (p *Proposal) rank(candidates []*Release, tagged string) []Match {
	var ranked []Match
	for _, r := range candidates {
		ranked = append(ranked, Score(p.judgedUnit, r, p.cfg.Weights))
	}
	rankMatches(ranked, tagged)
	if len(p.Unit.Tracks) == 1 {
		reorderNearTies(ranked, tagged)
	}
	return ranked
}

// offerHeld stores the head of the ranking, and beside it at most
// maxHeldOffers releases the library holds that have the song (OffersSong):
// those ranked past the cut, then, fetched, those heldMissing lists. A fetched
// one stands by its distance, never on top, and stays out of the ranking
// everything is judged on. One that cannot be fetched is left out, and the
// gather stays as complete as it was.
//
// A release MusicBrainz merged into another since the album was filed answers
// under the other's id. The library's stands, which MusicBrainz goes on
// answering: for a fetched one, and for a candidate the lookups found under
// the other.
func (e *Engine) offerHeld(ctx context.Context, p *Proposal) {
	cut := min(len(p.found), e.cfg.MaxCandidates)
	p.Candidates = p.found[:cut:cut]
	held := p.Unit.Held
	if held == nil || cut == 0 {
		return
	}
	hasSong := p.songOf()
	past := func() []Match {
		var out []Match
		for i := cut; i < len(p.found) && len(out) < maxHeldOffers; i++ {
			if m := &p.found[i]; held.Holds(m.Release.MBID) && hasSong(lonePair(m)) {
				out = append(out, *m)
			}
		}
		return out
	}
	at := make(map[string]int)
	for i, m := range p.found {
		at[m.Release.MBID] = i
	}
	asked := make(map[string]bool)
	var offers []Match
	for _, id := range p.heldMissing(maxHeldOffers-len(past()), hasSong) {
		r, err := e.source.ReleaseByMBID(ctx, id)
		if err != nil || r == nil || len(r.Tracks) == 0 || r.MBID != id && (held.Holds(r.MBID) || asked[r.MBID]) {
			continue
		}
		asked[r.MBID] = true
		if i, ok := at[r.MBID]; ok {
			p.found[i].Release = withMBID(p.found[i].Release, id)
			if p.Tagged == r.MBID {
				p.Tagged = id
			}
			continue
		}
		if m := Score(p.judgedUnit, withMBID(r, id), p.cfg.Weights); hasSong(lonePair(&m)) {
			offers = append(offers, m)
		}
	}
	p.Candidates = append(p.Candidates, past()...)
	for _, m := range offers {
		i := 1
		for i < len(p.Candidates) && p.Candidates[i].Distance <= m.Distance {
			i++
		}
		p.Candidates = slices.Insert(p.Candidates, i, m)
	}
}

// heldMissing lists at most limit releases the library holds that no lookup
// fetched: those a recording search listed the song on, the ones carrying most
// of the recordings the top pairs first, then those of the ranking's groups,
// the closest candidate's first.
func (p *Proposal) heldMissing(limit int, hasSong func(PairedTrack) bool) []string {
	held := p.Unit.Held
	var ids []string
	add := func(id string) {
		if !slices.Contains(ids, id) && !slices.ContainsFunc(p.found, func(m Match) bool { return m.Release.MBID == id }) {
			ids = append(ids, id)
		}
	}
	own := make(map[string]bool)
	for _, rec := range pairedRecordings(&p.found[0]) {
		own[rec] = true
	}
	carries := make(map[string]int)
	for _, l := range p.listed {
		if !hasSong(PairedTrack{Recording: l.MBID, Title: l.Title}) {
			continue
		}
		for _, id := range l.Releases {
			if !held.Holds(id) {
				continue
			}
			add(id)
			if own[l.MBID] {
				carries[id]++
			}
		}
	}
	slices.SortStableFunc(ids, func(a, b string) int { return carries[b] - carries[a] })
	for _, m := range p.found {
		if group := m.Release.ReleaseGroupMBID; group != "" {
			for _, id := range held.OfGroup(group) {
				add(id)
			}
		}
	}
	return ids[:min(len(ids), limit)]
}

// ListedOn is every release a recording search listed a lone file's song on,
// held or not, for whoever asks later which of them the library has by then. It
// is nil for several files, which go by their album.
func (p *Proposal) ListedOn() []string {
	if len(p.Unit.Tracks) != 1 || len(p.found) == 0 {
		return nil
	}
	hasSong, seen := p.songOf(), map[string]bool{}
	var ids []string
	for _, l := range p.listed {
		if !hasSong(PairedTrack{Recording: l.MBID, Title: l.Title}) {
			continue
		}
		for _, id := range l.Releases {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// songOf is OffersSong over the ranking, for the track a release or a listing
// has the file on. Several files go by the whole album, and any passes.
func (p *Proposal) songOf() func(PairedTrack) bool {
	if len(p.Unit.Tracks) != 1 {
		return func(PairedTrack) bool { return true }
	}
	var gathered []PairedTrack
	for i := range p.found {
		gathered = append(gathered, lonePair(&p.found[i]))
	}
	return func(t PairedTrack) bool { return OffersSong(gathered, t) }
}

// lonePair is the release track a match pairs its one file to, zero for none.
func lonePair(m *Match) PairedTrack {
	if len(m.Pairings) != 1 {
		return PairedTrack{}
	}
	rt := m.Release.Tracks[m.Pairings[0].ReleaseIndex]
	return PairedTrack{Recording: rt.RecordingMBID, Title: rt.Title}
}

// withMBID is a copy of r under another id.
func withMBID(r *Release, mbid string) *Release {
	c := *r
	c.MBID = mbid
	return &c
}

// DecisionFor is the decision with the stored candidate mbid, which PreferHeld
// chose over the top, in the top's place, judged against what the lookups
// gathered. An mbid that is the top or is not stored answers Decision.
func (p *Proposal) DecisionFor(mbid string) Decision {
	i := slices.IndexFunc(p.Candidates, func(m Match) bool { return m.Release.MBID == mbid })
	if i <= 0 {
		return p.Decision
	}
	ranked := []Match{p.Candidates[i]}
	for _, m := range p.ranking() {
		if m.Release.MBID != mbid {
			ranked = append(ranked, m)
		}
	}
	return p.decide(ranked, true)
}

// decide is the matcher's decision on a ranking's top. A top that is not the
// closest is held back unless it was chosen: a candidate promoted past a
// strictly closer one is a display preference, and applying it unseen would
// spend precision on a tiebreak, while a chosen one is near tied and names the
// top's own recording (PreferHeld). An exact tie applies either way.
func (p *Proposal) decide(ranked []Match, chosen bool) Decision {
	if len(ranked) == 0 {
		return DecisionNoMatch
	}
	threshold := p.cfg.AutoApplyThreshold
	if len(p.Unit.Tracks) == 1 {
		threshold = p.cfg.SinglesAutoApplyThreshold
	}
	top := ranked[0].Distance
	closer := func(m Match) bool { return m.Distance < top }
	if p.incomplete == nil && top <= threshold && (chosen || !slices.ContainsFunc(ranked, closer)) && p.loneTopAcceptable(ranked) {
		return DecisionAutoApply
	}
	return DecisionReview
}

// loneTopAcceptable reports whether the matcher may apply the top of a
// one-track unit's ranking unseen. Not while accept-best's identity checks
// leave another recording possible (identityAmbiguous): a lone track's
// distance cannot tell its recording from a session, a re-recording or a twin
// track at the same length. Nor where the titles mark another cut
// (namesMarkedCut: a live take, a remix, a demo, an edit). A note naming no
// cut ("(Explicit)", "(Album Version)", "[Bonus Track]") is the distance's to
// judge here, though accept-best waits on it. Any other unit passes.
func (p *Proposal) loneTopAcceptable(ranked []Match) bool {
	if len(p.Unit.Tracks) != 1 {
		return true
	}
	return !p.oneTrackTitles(&ranked[0], namesMarkedCut) && !p.identityAmbiguous(ranked, p.cfg)
}

// rankMatches orders by distance. An exact tie (editions sharing one
// tracklist) puts the release the files are tagged with (tagged, their
// majority MUSICBRAINZ_ALBUMID) first, then an official release, then falls
// to MBID order.
func rankMatches(ms []Match, tagged string) {
	sort.SliceStable(ms, func(i, j int) bool {
		a, b := ms[i], ms[j]
		if a.Distance != b.Distance {
			return a.Distance < b.Distance
		}
		if ta, tb := isTagged(a, tagged), isTagged(b, tagged); ta != tb {
			return ta
		}
		if oa, ob := official(a.Release), official(b.Release); oa != ob {
			return oa
		}
		return a.Release.MBID < b.Release.MBID
	})
}

// isTagged reports whether m is the release the files name.
func isTagged(m Match, tagged string) bool {
	return tagged != "" && m.Release.MBID == tagged
}

// official reports whether MusicBrainz names the release Official or gives
// no status. Promotional, bootleg, pseudo, withdrawn and cancelled releases
// are not.
func official(r *Release) bool {
	return r.Status == "" || r.Status == "Official"
}

// judgedUnit is the unit the proposal scores and judges: a one-track unit
// re-read as judgedTrack derives it (an upload titled "Artist - Title" under a
// channel's name reads far from every release as tagged), any other as it is.
func judgedUnit(unit Unit) Unit {
	if len(unit.Tracks) != 1 {
		return unit
	}
	if t, ok := judgedTrack(unit.Tracks[0]); ok {
		return Unit{Key: unit.Key, Tracks: []Track{t}}
	}
	return unit
}

// Without the missing penalty a lone track scores nearly alike on
// every release carrying its recording - the album, each compilation,
// a single - so the top of a one-track ranking is decided by
// preference, not noise. nearTieEpsilon bounds the distance band
// treated as one tie (about a year component's worth of disagreement
// at a single's total weight); headerAgreeMax is how far a header
// component may sit from zero and still read as agreement.
const (
	nearTieEpsilon = 0.02
	headerAgreeMax = 0.1
)

// reorderNearTies stable-sorts the candidates within epsilon of the
// best by preference: the release the file is tagged with (tagged)
// first, then header agreement with the file's tags, then an official
// release over any other status, then a plain release over a
// compilation. Sorting the prefix keeps the comparison transitive where
// epsilon-tolerant comparator keys would not, and stability preserves
// the distance-then-MBID order wherever the preferences do not separate
// two candidates.
func reorderNearTies(cs []Match, tagged string) {
	n := 1
	for n < len(cs) && cs[n].Distance <= cs[0].Distance+nearTieEpsilon {
		n++
	}
	if n < 2 {
		return
	}
	prefix := cs[:n]
	sort.SliceStable(prefix, func(i, j int) bool {
		if a, b := isTagged(prefix[i], tagged), isTagged(prefix[j], tagged); a != b {
			return a
		}
		if a, b := headerAgreement(prefix[i]), headerAgreement(prefix[j]); a != b {
			return a > b
		}
		if a, b := official(prefix[i].Release), official(prefix[j].Release); a != b {
			return a
		}
		return !gathered(prefix[i].Release) && gathered(prefix[j].Release)
	})
}

// gathered reports whether a release gathers recordings from others: typed a
// compilation, or credited to Various Artists (a soundtrack is often typed
// otherwise).
func gathered(r *Release) bool { return r.Compilation || r.VariousArtists }

// headerAgreement counts the album header components (artist, album,
// year) that were compared and agree. A skipped component counts for
// nothing: absence of evidence is not agreement. A various artists
// release's artist zero never counts either - Score writes one for an
// album-shaped unit with no album artist tag (differing per-track
// artists are what such a release looks like); one-track units no
// longer earn it, but the exclusion stays so a fabricated agreement
// can never beat the plain-release preference right below if this
// reorder ever widens past singles.
func headerAgreement(m Match) int {
	agree := 0
	for _, c := range m.Components {
		switch c.Name {
		case "artist":
			if !m.Release.VariousArtists && c.Distance <= headerAgreeMax {
				agree++
			}
		case "album", "year":
			if c.Distance <= headerAgreeMax {
				agree++
			}
		}
	}
	return agree
}

// fingerprintConsensus looks up member fingerprints until a release
// group holds a majority of the unit's votes, then returns the top
// voted groups (majority holder first, at most three). Stopping at
// majority keeps provider spend low and makes the unit's stragglers
// bind to the consensus candidate through assignment instead of issuing
// their own lookups. A failed lookup is the error only where no majority
// formed: one the majority outvoted could not have changed its group.
func (e *Engine) fingerprintConsensus(ctx context.Context, unit Unit) ([]string, error) {
	votes := make(map[string]int)
	var firstErr error
	voters := 0
	majority := len(unit.Tracks)/2 + 1
	for _, t := range unit.Tracks {
		if t.Fingerprint == "" {
			continue
		}
		if voters >= e.cfg.MaxFingerprintLookups {
			break
		}
		voters++
		hits, err := e.source.LookupFingerprint(ctx, Fingerprint{Value: t.Fingerprint, DurationSec: int(cmp.Or(t.FileDurationSec, t.DurationSec) + 0.5)})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		// One vote per release group per track, however many hits agree.
		seen := make(map[string]bool)
		for _, h := range hits {
			if h.Score < e.cfg.MinHitScore {
				continue
			}
			for _, rg := range h.ReleaseGroupMBIDs {
				if rg == "" || seen[rg] {
					continue
				}
				seen[rg] = true
				votes[rg]++
			}
		}
		if leader, count := topVote(votes); leader != "" && count >= majority {
			firstErr = nil
			break
		}
	}
	if len(votes) == 0 {
		return nil, firstErr
	}
	type vote struct {
		rg    string
		count int
	}
	ranked := make([]vote, 0, len(votes))
	for rg, count := range votes {
		ranked = append(ranked, vote{rg, count})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].count != ranked[j].count {
			return ranked[i].count > ranked[j].count
		}
		return ranked[i].rg < ranked[j].rg
	})
	const maxGroups = 3
	out := make([]string, 0, maxGroups)
	for _, v := range ranked {
		if len(out) == maxGroups {
			break
		}
		out = append(out, v.rg)
	}
	return out, firstErr
}

func topVote(votes map[string]int) (string, int) {
	best, bestCount := "", 0
	for rg, count := range votes {
		if count > bestCount || (count == bestCount && rg < best) {
			best, bestCount = rg, count
		}
	}
	return best, bestCount
}

// BestVerdict says whether a proposal's top candidate may be taken
// without review, and why not.
type BestVerdict int

const (
	// BestAcceptable: the top is within the floor and every candidate
	// naming another recording trails it by the margin.
	BestAcceptable BestVerdict = iota
	// BestNoCandidates: nothing was found.
	BestNoCandidates
	// BestBelowFloor: the top is farther than the floor, or its recording
	// is titled as another cut of the song.
	BestBelowFloor
	// BestAmbiguous: nothing rules another recording out. One a candidate
	// or a listing names is within the margin of the top or closer; another
	// track of a one-track unit's top release, under the same title, scores
	// within the margin in its place; the top names no recording beside
	// other candidates; a search hydrated one recording and left releases
	// out, or its page ended inside the top's score; no artist was
	// compared; or a lookup the gather needed failed (Proposal.Incomplete).
	BestAmbiguous
)

// String names the verdict for logs and wire mapping.
func (v BestVerdict) String() string {
	switch v {
	case BestNoCandidates:
		return "no-candidates"
	case BestBelowFloor:
		return "below-floor"
	case BestAmbiguous:
		return "ambiguous"
	default:
		return "acceptable"
	}
}

// bestEpsilon absorbs float noise in the margin comparison, so a gap of
// exactly the margin passes.
const bestEpsilon = 1e-9

// JudgeBest judges the ranked top as a best match to take without
// review, on the whole ranking the gather found. The margin is measured on
// identity, not edition: a lone track scores nearly alike on every release
// carrying its recording, and that choice is the near-tie reorder's, so only
// a candidate naming another recording can make the top ambiguous -
// including one strictly closer than a promoted top, a recording a search
// listed without hydrating (listedRivals), one it counted past its page
// (pastThePage), and another track of the top's own release under the same
// title (twinTrackWithin). So can no evidence of identity: a top naming no
// recording beside other candidates, a capped recording search where nothing
// names another recording, or no artist on one side (comparesArtists); and so
// can a gather a failed lookup left incomplete. A top
// whose recording is titled as another cut of the song than the unit
// (topNamesAnotherCut) is outside the floor whatever its distance: a word
// prefix, a "[Bonus Track]" or "(Album Version)" note and a continuation
// ("II", "(Take 2)") all count, since taking a match unseen errs toward
// waiting. The match returned is the ranking's top, which is the first stored
// candidate: it is what gets applied.
func (p *Proposal) JudgeBest(cfg Config) (*Match, BestVerdict) {
	cfg = cfg.withDefaults()
	ranked := p.ranking()
	if len(ranked) == 0 {
		return nil, BestNoCandidates
	}
	if p.incomplete != nil {
		return nil, BestAmbiguous
	}
	top := &ranked[0]
	if top.Distance > cfg.BestMatchMaxDistance+bestEpsilon || p.topNamesAnotherCut(top) {
		return nil, BestBelowFloor
	}
	if p.identityAmbiguous(ranked, cfg) {
		return nil, BestAmbiguous
	}
	return top, BestAcceptable
}

// ranking is the whole ranking the gather found, of which the stored
// candidates are the head.
func (p *Proposal) ranking() []Match {
	if p.found == nil {
		return p.Candidates
	}
	return p.found
}

// identityAmbiguous is JudgeBest's identity check on a non-empty ranking's
// top, whatever its distance and title: whether nothing rules another
// recording out (BestAmbiguous).
func (p *Proposal) identityAmbiguous(ranked []Match, cfg Config) bool {
	top := &ranked[0]
	if !p.comparesArtists(top) || (len(ranked) > 1 && len(pairedRecordings(top)) == 0) ||
		p.twinTrackWithin(top, cfg.BestMatchMargin-bestEpsilon) {
		return true
	}
	rival := false
	others := append(slices.Clone(ranked[1:]), p.listedRivals(top)...)
	for i := range others {
		other := &others[i]
		if namesDifferentRecording(top, other) {
			if other.Distance-top.Distance < cfg.BestMatchMargin-bestEpsilon {
				return true
			}
			rival = true
		}
	}
	return p.pastThePage(top) || (!rival && p.capped)
}

// listedRivals scores each recording a search listed but did not hydrate as
// if it stood alone on top's release in place of the track top pairs (the
// header kept, the other tracks gone, so the scorer cannot pair the upload
// elsewhere), so only what the listing knows of it (title, artist, length)
// differs from top. A popular song lists more same-titled recordings (live
// takes, sessions, alternates, titled as the song) than a search hydrates.
// One-track units only.
func (p *Proposal) listedRivals(top *Match) []Match {
	if len(p.listed) == 0 || len(p.judgedUnit.Tracks) != 1 || len(top.Pairings) != 1 {
		return nil
	}
	j := top.Pairings[0].ReleaseIndex
	own := top.Release.Tracks[j].RecordingMBID
	byTrack := isItsTracksArtist(p.judgedUnit, top.Release, j)
	var out []Match
	for _, l := range p.listed {
		if l.MBID == own {
			continue
		}
		rel := *top.Release
		rel.Tracks = []ReleaseTrack{top.Release.Tracks[j]}
		rt := &rel.Tracks[0]
		rt.RecordingMBID, rt.Title, rt.DurationSec = l.MBID, l.Title, l.DurationSec
		if byTrack && titleDist(l.Artist, rt.Artist) == 0 {
			out = append(out, Score(p.judgedUnit, &rel, p.cfg.Weights))
			continue
		}
		rt.Artist = ""
		if l.Artist != "" && !rel.VariousArtists {
			rel.Artist = l.Artist
		} else if l.Artist != rel.Artist {
			rt.Artist = l.Artist
		}
		out = append(out, Score(p.judgedUnit, &rel, p.cfg.Weights))
	}
	return out
}

// pastThePage reports whether a recording search counted hits it did not
// list while its page ended at a score as good as the top recording's, or
// without listing that recording at all: a recording past the page may be
// closer than the top, and the margin never saw it. One-track units only, as
// listedRivals.
func (p *Proposal) pastThePage(top *Match) bool {
	if !p.unlisted || len(p.judgedUnit.Tracks) != 1 {
		return false
	}
	if len(top.Pairings) == 1 {
		if own := top.Release.Tracks[top.Pairings[0].ReleaseIndex].RecordingMBID; own != "" {
			for _, l := range p.listed {
				if l.MBID == own {
					return p.pageEnd >= l.Score
				}
			}
		}
	}
	return true
}

// judgedAs is the unit accept-best reads: judgedUnit where Identify set one.
func (p *Proposal) judgedAs() Unit {
	if len(p.judgedUnit.Tracks) > 0 {
		return p.judgedUnit
	}
	return p.Unit
}

// comparesArtists reports whether an artist of the unit was set against one
// of top's release. Without one on both sides a title and a length are all
// that agree, and every artist's recording of the title shares those.
func (p *Proposal) comparesArtists(top *Match) bool {
	unit := p.judgedAs()
	if unitAlbumArtist(unit) == "" {
		return false
	}
	if !top.Release.VariousArtists {
		return top.Release.Artist != ""
	}
	for _, pr := range top.Pairings {
		if unit.Tracks[pr.TrackIndex].Tags["ARTIST"] == "" || top.Release.Tracks[pr.ReleaseIndex].Artist == "" {
			return false
		}
	}
	return len(top.Pairings) > 0
}

// twinTrackWithin reports whether another track of top's release, titled as
// the one top pairs and another recording, scores within margin of it: a
// release prints a title twice (mono and stereo, a bonus take under the plain
// title), and found by its album no listing names the second. The twin is
// scored in the paired track's place, header and all. One-track units only.
func (p *Proposal) twinTrackWithin(top *Match, margin float64) bool {
	unit := p.judgedAs()
	if len(unit.Tracks) != 1 || len(top.Pairings) != 1 {
		return false
	}
	j := top.Pairings[0].ReleaseIndex
	own := top.Release.Tracks[j]
	for k, rt := range top.Release.Tracks {
		if k == j || (own.RecordingMBID != "" && rt.RecordingMBID == own.RecordingMBID) || titleDist(rt.Title, own.Title) != 0 {
			continue
		}
		twin := scoreAs(unit, top.Release, []int{k}, top.Release.VariousArtists, p.cfg.Weights.withDefaults())
		if twin.Distance-top.Distance < margin {
			return true
		}
	}
	return false
}

// namesDifferentRecording reports whether other pairs some unit track with
// a recording other than the one top pairs it with, or with none where
// top names one. A track top leaves unnamed constrains nothing.
func namesDifferentRecording(top, other *Match) bool {
	theirs := pairedRecordings(other)
	for track, rec := range pairedRecordings(top) {
		if theirs[track] != rec {
			return true
		}
	}
	return false
}

// pairedRecordings maps each unit track a match pairs to the recording it
// names; tracks paired with a release track carrying no recording id are
// left out.
func pairedRecordings(m *Match) map[int]string {
	out := make(map[int]string, len(m.Pairings))
	for _, p := range m.Pairings {
		if rec := m.Release.Tracks[p.ReleaseIndex].RecordingMBID; rec != "" {
			out[p.TrackIndex] = rec
		}
	}
	return out
}

// topNamesAnotherCut is namesAnotherCut for the title a one-track unit is
// judged on and the title of the recording top pairs it with. A search asks
// for the song alone, so a live or clean upload reaches the studio recording
// by design; this is what keeps accept-best from taking it for it. The
// matcher's own decision reads the narrower namesMarkedCut.
func (p *Proposal) topNamesAnotherCut(top *Match) bool {
	return p.oneTrackTitles(top, namesAnotherCut)
}

// oneTrackTitles applies differ to a one-track unit's judged title and the
// title of the recording top pairs it with; false for any other unit.
func (p *Proposal) oneTrackTitles(top *Match, differ func(judged, listed string) bool) bool {
	if len(p.judgedUnit.Tracks) != 1 || len(top.Pairings) != 1 {
		return false
	}
	return differ(trackTitle(p.judgedUnit.Tracks[0]), top.Release.Tracks[top.Pairings[0].ReleaseIndex].Title)
}

// namesAnotherCut reports whether two titles name different recordings or
// cuts of a song, however close the strings are: edit distance spreads a
// "(Live)" over the whole title, and a long one carries it under the floor.
// They do when what each holds past the song (a group or tail naming a
// recording, a cut mark; guest credits, upload and remaster notes aside) is
// not the same words, or when one song title only continues the other
// ("(Take 2)", "II"). Titles that differ inside the song are the distance's
// to judge.
func namesAnotherCut(judged, listed string) bool {
	js, jr := songAndRest(judged)
	ls, lr := songAndRest(listed)
	if !slices.Equal(jr, lr) {
		return true
	}
	if len(js) > len(ls) {
		js, ls = ls, js
	}
	return len(js) > 0 && len(js) < len(ls) && slices.Equal(ls[:len(js)], js)
}

// namesMarkedCut is the matcher's own cut check for one file: the titles
// differ in a group after the song that names a cut (sourcenoise.NamesCut),
// a live take, a remix, a demo, an edit, a clean or 8D cut that only one of
// them names or each names otherwise, or in a bracketed group ending the
// song itself ("(Take 2)", "(Part 2)"). A continuation of the song's words
// ("II", "Op. 27"), a bonus track, album version, explicit or original mix
// note and a remaster note leave the distance to judge.
func namesMarkedCut(judged, listed string) bool {
	return !slices.Equal(cutGroups(judged), cutGroups(listed))
}

// cutGroups is what follows the song in a title, read as songAndRest reads
// one, group by group: the groups naming a cut, normalized and sorted, and
// the song's own closing group where it has one, which the search keeps as
// naming no recording it knows of.
func cutGroups(title string) []string {
	s := judgedTitle(sourcenoise.VersionTails(stripFeat(title)))
	core := sourcenoise.CoreTitle(s)
	if !strings.HasPrefix(s, core) {
		return nil
	}
	rest := strings.TrimSpace(s[len(core):])
	var out []string
	if start, inner, ok := sourcenoise.TrailingGroup(core); ok && start > 0 {
		out = append(out, normalize(inner))
	}
	for rest != "" {
		start, inner, ok := sourcenoise.TrailingGroup(rest)
		if !ok {
			inner, start = rest, 0
		}
		if sourcenoise.NamesCut(inner) {
			out = append(out, normalize(inner))
		}
		rest = strings.TrimSpace(rest[:start])
	}
	slices.Sort(out)
	return out
}

// songAndRest splits a title, read as judgedTitle reads one, into the words
// of the song itself (sourcenoise.CoreTitle) and of what follows it.
func songAndRest(title string) (song, rest []string) {
	s := judgedTitle(sourcenoise.VersionTails(stripFeat(title)))
	core := sourcenoise.CoreTitle(s)
	if !strings.HasPrefix(s, core) {
		core = s
	}
	return strings.Fields(normalize(core)), strings.Fields(normalize(s[len(core):]))
}
