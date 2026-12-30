package service

import (
	"context"
	"math"
	"math/rand"
	"sort"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"

	"github.com/colespringer/waxdeck/server/internal/similarity"
)

// Discovery: similar tracks, instant mixes, and sonic paths. Sonic
// answers ride the embedding engine; every surface except paths
// degrades to metadata heuristics (genre and artist neighborhoods) so
// discovery works with zero setup. All results honor the caller's
// library visibility and content rules.

// BasisSonic and BasisMetadata name which engine answered.
const (
	BasisSonic    = "sonic"
	BasisMetadata = "metadata"
)

// SimilarTracksResult is the similar-tracks answer.
type SimilarTracksResult struct {
	Basis string
	Items []ItemSummary
}

// InstantMixInput is a mix request.
type InstantMixInput struct {
	SeedPID         string
	Genre           string
	Adventurousness float64
	Size            int
	ExcludePIDs     []string
}

// InstantMixResult is a computed mix.
type InstantMixResult struct {
	Basis string
	Items []ItemSummary
	// Excluded counts distinct candidates dropped because the request's
	// ExcludePIDs named them, which is what lets a client tell "every
	// candidate is already queued" apart from "no candidates exist".
	Excluded int
}

// exclusionSet is the pids a mix must not hand back, counting the
// distinct candidates it actually dropped on the caller's behalf. The
// seed rides in the set but never in the count: its absence is a given
// the caller did not ask for, so it says nothing about their queue.
type exclusionSet struct {
	pids    map[string]bool
	seed    string
	dropped map[string]bool
}

func newExclusionSet(pids map[string]bool) *exclusionSet {
	return &exclusionSet{pids: pids, dropped: map[string]bool{}}
}

// blocks answers whether pid must stay out of the mix, recording the
// drop when the caller asked for it. Distinct by pid: the same track
// surfacing from two candidate pools is one exclusion, not two.
func (x *exclusionSet) blocks(pid string) bool {
	if !x.pids[pid] {
		return false
	}
	if pid != x.seed {
		x.dropped[pid] = true
	}
	return true
}

// addSeed excludes the seed itself without counting it.
func (x *exclusionSet) addSeed(pid string) {
	x.seed = pid
	x.pids[pid] = true
}

func (x *exclusionSet) count() int { return len(x.dropped) }

// SonicPathResult is a sonic path between two tracks.
type SonicPathResult struct {
	Complete bool
	Items    []ItemSummary
}

// itemAnalysisKey resolves the key an item's vector is stored under;
// empty when its file cannot be read.
func (l *Similarity) itemAnalysisKey(ctx context.Context, it *model.ItemView) string {
	f, err := l.lib.File(ctx, it.FilePID)
	if err != nil {
		return ""
	}
	return analysisKey(f.EssenceHash, it)
}

// SimilarTracksFor answers tracks similar to a seed track.
func (l *Similarity) SimilarTracksFor(ctx context.Context, uc *UserCtx, apiItemPID string, limit int) (SimilarTracksResult, error) {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiItemPID)
	if err != nil {
		return SimilarTracksResult{}, err
	}
	if it.Kind != model.KindTrack {
		return SimilarTracksResult{}, errInvalid("similar tracks needs a music track seed")
	}
	if err := l.warmSimilarity(ctx); err != nil {
		return SimilarTracksResult{}, err
	}
	exclude := newExclusionSet(map[string]bool{})
	exclude.addSeed(string(it.PID))
	if essence := l.itemAnalysisKey(ctx, it); essence != "" && l.sim.Has(essence) {
		edges := l.sim.Similar(essence, limit*4, nil)
		items, err := l.edgesToSummaries(ctx, uc, edges, limit, exclude)
		if err != nil {
			return SimilarTracksResult{}, err
		}
		if len(items) > 0 {
			return SimilarTracksResult{Basis: BasisSonic, Items: items}, nil
		}
	}
	items, err := l.metadataMix(ctx, uc, it.Genre, it.Artist, 0.3, limit, exclude)
	if err != nil {
		return SimilarTracksResult{}, err
	}
	return SimilarTracksResult{Basis: BasisMetadata, Items: items}, nil
}

// InstantMix builds a mix from a track pid, an artist pid, or a genre.
func (l *Similarity) InstantMix(ctx context.Context, uc *UserCtx, in InstantMixInput) (InstantMixResult, error) {
	if (in.SeedPID == "") == (in.Genre == "") {
		return InstantMixResult{}, errInvalid("exactly one of seedPid and genre must be set")
	}
	adv := math.Min(1, math.Max(0, in.Adventurousness))
	size := in.Size
	if size <= 0 {
		size = 50
	}
	if size > 200 {
		size = 200
	}
	if err := l.warmSimilarity(ctx); err != nil {
		return InstantMixResult{}, err
	}
	pids := map[string]bool{}
	for _, ex := range in.ExcludePIDs {
		if _, pid, ok := parseAPIPID(ex); ok {
			pids[string(pid)] = true
		}
	}
	exclude := newExclusionSet(pids)
	var res InstantMixResult
	var err error
	switch {
	case in.Genre != "":
		res, err = l.genreMix(ctx, uc, in.Genre, adv, size, exclude)
	default:
		prefix, _, ok := parseAPIPID(in.SeedPID)
		if !ok {
			return InstantMixResult{}, errInvalid("malformed seedPid")
		}
		switch prefix {
		case PrefixTrack:
			res, err = l.trackMix(ctx, uc, in.SeedPID, adv, size, exclude)
		case PrefixArtist:
			res, err = l.artistMix(ctx, uc, in.SeedPID, adv, size, exclude)
		case PrefixAlbum:
			res, err = l.albumMix(ctx, uc, in.SeedPID, adv, size, exclude)
		default:
			return InstantMixResult{}, errInvalid("seedPid must be a track, artist, or album pid")
		}
	}
	if err != nil {
		return InstantMixResult{}, err
	}
	// Across every engine that ran: a sonic attempt that excluded its
	// way to nothing fell through to metadata, and both halves of that
	// story belong in the count.
	res.Excluded = exclude.count()
	return res, nil
}

func (l *Similarity) trackMix(ctx context.Context, uc *UserCtx, apiItemPID string, adv float64, size int, exclude *exclusionSet) (InstantMixResult, error) {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiItemPID)
	if err != nil {
		return InstantMixResult{}, err
	}
	if it.Kind != model.KindTrack {
		return InstantMixResult{}, errInvalid("instant mix needs a music seed")
	}
	exclude.addSeed(string(it.PID))
	if essence := l.itemAnalysisKey(ctx, it); essence != "" && l.sim.Has(essence) {
		if vec, ok := l.sim.Vector(essence); ok {
			items, err := l.sonicSample(ctx, uc, vec, map[string]bool{essence: true}, adv, size, exclude)
			if err != nil {
				return InstantMixResult{}, err
			}
			if len(items) > 0 {
				return InstantMixResult{Basis: BasisSonic, Items: items}, nil
			}
		}
	}
	items, err := l.metadataMix(ctx, uc, it.Genre, it.Artist, adv, size, exclude)
	if err != nil {
		return InstantMixResult{}, err
	}
	return InstantMixResult{Basis: BasisMetadata, Items: items}, nil
}

func (l *Similarity) artistMix(ctx context.Context, uc *UserCtx, apiArtistPID string, adv float64, size int, exclude *exclusionSet) (InstantMixResult, error) {
	_, pid, _ := parseAPIPID(apiArtistPID)
	// The entity lookup validates the pid and gives the canonical name
	// for the metadata fallback; the artist_pid facet field resolves the
	// members directly, retiring the old full-facet scan that mapped pid
	// to display name.
	info, err := l.lib.EntityByPID(ctx, read.EntityArtist, pid)
	if err != nil {
		return InstantMixResult{}, classify(err)
	}
	name := info.Name
	tracks, err := l.tracksWhere(ctx, uc, query.Cond{Field: "artist_pid", Op: query.OpIs, Value: string(pid)}, 200)
	if err != nil {
		return InstantMixResult{}, err
	}
	if len(tracks) == 0 {
		return InstantMixResult{}, errNotFound("no tracks for artist " + apiArtistPID)
	}
	// The artist's own tracks stay eligible simply by not being in the
	// exclude set; writing false entries for them would clobber pids
	// the caller explicitly excluded (already played this session).
	var essences []string
	for _, t := range tracks {
		if es := l.itemAnalysisKey(ctx, t); es != "" {
			essences = append(essences, es)
		}
	}
	if vec, ok := l.sim.Centroid(essences); ok {
		// No essence exclusions: the centroid's seed tracks are valid
		// members of their own artist's mix.
		items, err := l.sonicSample(ctx, uc, vec, map[string]bool{}, adv, size, exclude)
		if err != nil {
			return InstantMixResult{}, err
		}
		if len(items) > 0 {
			return InstantMixResult{Basis: BasisSonic, Items: items}, nil
		}
	}
	names, err := l.Reads.genreNames(ctx)
	if err != nil {
		return InstantMixResult{}, err
	}
	items, err := l.metadataMix(ctx, uc, names.mostHeld(tracks), name, adv, size, exclude)
	if err != nil {
		return InstantMixResult{}, err
	}
	return InstantMixResult{Basis: BasisMetadata, Items: items}, nil
}

// albumMix builds a mix seeded from an album entity: the album's own
// tracks anchor the sonic centroid, with a metadata blend as the
// zero-embedding fallback. The album_pid facet field resolves the
// members by entity identity rather than a display-string match.
func (l *Similarity) albumMix(ctx context.Context, uc *UserCtx, apiAlbumPID string, adv float64, size int, exclude *exclusionSet) (InstantMixResult, error) {
	_, pid, _ := parseAPIPID(apiAlbumPID)
	if _, err := l.lib.EntityByPID(ctx, read.EntityAlbum, pid); err != nil {
		return InstantMixResult{}, classify(err)
	}
	tracks, err := l.tracksWhere(ctx, uc, query.Cond{Field: "album_pid", Op: query.OpIs, Value: string(pid)}, 200)
	if err != nil {
		return InstantMixResult{}, err
	}
	if len(tracks) == 0 {
		return InstantMixResult{}, errNotFound("no tracks for album " + apiAlbumPID)
	}
	var essences []string
	artist := ""
	for _, t := range tracks {
		if artist == "" {
			if t.AlbumArtist != "" {
				artist = t.AlbumArtist
			} else if t.Artist != "" {
				artist = t.Artist
			}
		}
		if es := l.itemAnalysisKey(ctx, t); es != "" {
			essences = append(essences, es)
		}
	}
	if vec, ok := l.sim.Centroid(essences); ok {
		// No essence exclusions: the album's own tracks are valid members.
		items, err := l.sonicSample(ctx, uc, vec, map[string]bool{}, adv, size, exclude)
		if err != nil {
			return InstantMixResult{}, err
		}
		if len(items) > 0 {
			return InstantMixResult{Basis: BasisSonic, Items: items}, nil
		}
	}
	names, err := l.Reads.genreNames(ctx)
	if err != nil {
		return InstantMixResult{}, err
	}
	items, err := l.metadataMix(ctx, uc, names.mostHeld(tracks), artist, adv, size, exclude)
	if err != nil {
		return InstantMixResult{}, err
	}
	return InstantMixResult{Basis: BasisMetadata, Items: items}, nil
}

func (l *Similarity) genreMix(ctx context.Context, uc *UserCtx, genre string, adv float64, size int, exclude *exclusionSet) (InstantMixResult, error) {
	tracks, err := l.tracksOfGenres(ctx, uc, genre, 500)
	if err != nil {
		return InstantMixResult{}, err
	}
	if len(tracks) == 0 {
		return InstantMixResult{}, errNotFound("no tracks in genre " + genre)
	}
	// With embedding coverage a genre mixes sonically around its own
	// centroid, which orders the wander musically instead of purely at
	// random.
	var essences []string
	for _, t := range tracks {
		if es := l.itemAnalysisKey(ctx, t); es != "" && l.sim.Has(es) {
			essences = append(essences, es)
			if len(essences) >= 50 {
				break
			}
		}
	}
	if len(essences) >= 10 {
		if vec, ok := l.sim.Centroid(essences); ok {
			items, err := l.sonicSample(ctx, uc, vec, map[string]bool{}, adv, size, exclude)
			if err != nil {
				return InstantMixResult{}, err
			}
			if len(items) > 0 {
				return InstantMixResult{Basis: BasisSonic, Items: items}, nil
			}
		}
	}
	items, err := l.metadataMix(ctx, uc, genre, "", adv, size, exclude)
	if err != nil {
		return InstantMixResult{}, err
	}
	return InstantMixResult{Basis: BasisMetadata, Items: items}, nil
}

// SonicPathFor answers a listening path between two tracks. Paths have
// no metadata fallback: both endpoints need embeddings.
func (l *Similarity) SonicPathFor(ctx context.Context, uc *UserCtx, fromPID, toPID string, length int) (SonicPathResult, error) {
	from, err := l.Grants.getVisibleItem(ctx, uc, fromPID)
	if err != nil {
		return SonicPathResult{}, err
	}
	to, err := l.Grants.getVisibleItem(ctx, uc, toPID)
	if err != nil {
		return SonicPathResult{}, err
	}
	if from.Kind != model.KindTrack || to.Kind != model.KindTrack {
		return SonicPathResult{}, errInvalid("sonic paths connect music tracks")
	}
	if err := l.warmSimilarity(ctx); err != nil {
		return SonicPathResult{}, err
	}
	fromEss, toEss := l.itemAnalysisKey(ctx, from), l.itemAnalysisKey(ctx, to)
	if fromEss == "" || toEss == "" || !l.sim.Has(fromEss) || !l.sim.Has(toEss) {
		return SonicPathResult{}, &Error{Kind: KindFeature,
			Msg: "no embedding coverage for these tracks; the similarity worker has not analyzed them yet"}
	}
	essences, complete := l.sim.Path(fromEss, toEss, length)
	edges := make([]similarity.Edge, len(essences))
	for i, es := range essences {
		edges[i] = similarity.Edge{Neighbor: es}
	}
	items, err := l.edgesToSummaries(ctx, uc, edges, length+2, newExclusionSet(map[string]bool{}))
	if err != nil {
		return SonicPathResult{}, err
	}
	return SonicPathResult{Complete: complete, Items: items}, nil
}

// sonicSample picks size tracks near a seed vector. Adventurousness
// widens the candidate pool and jitters the ranking: 0 keeps the
// nearest neighbors in order, 1 samples far into the pool.
func (l *Similarity) sonicSample(ctx context.Context, uc *UserCtx, vec []float32, seedEssences map[string]bool, adv float64, size int, exclude *exclusionSet) ([]ItemSummary, error) {
	pool := int(float64(size) * (2 + 8*adv))
	edges := l.sim.SimilarToVector(vec, pool, seedEssences)
	if len(edges) == 0 {
		return nil, nil
	}
	// Jittered rank: each candidate's sort key is its rank plus noise
	// whose amplitude grows with adventurousness.
	type keyed struct {
		e   similarity.Edge
		key float64
	}
	keys := make([]keyed, len(edges))
	for i, e := range edges {
		keys[i] = keyed{e: e, key: float64(i) + rand.Float64()*adv*float64(len(edges))}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].key < keys[j].key })
	ordered := make([]similarity.Edge, len(keys))
	for i, k := range keys {
		ordered[i] = k.e
	}
	return l.edgesToSummaries(ctx, uc, ordered, size, exclude)
}

// edgesToSummaries resolves essences to visible items in order, capped
// at limit. Items gone from the catalog, outside the caller's
// visibility, or in the exclude set drop silently.
func (l *Similarity) edgesToSummaries(ctx context.Context, uc *UserCtx, edges []similarity.Edge, limit int, exclude *exclusionSet) ([]ItemSummary, error) {
	essences := make([]string, 0, len(edges))
	for _, e := range edges {
		essences = append(essences, e.Neighbor)
	}
	byEssence, err := l.db.EmbeddingItemPIDs(ctx, essences)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	pids := make([]model.PID, 0, len(edges))
	order := make([]string, 0, len(edges))
	for _, e := range edges {
		pid, ok := byEssence[e.Neighbor]
		if !ok || exclude.blocks(pid) {
			continue
		}
		pids = append(pids, model.PID(pid))
		order = append(order, pid)
	}
	if len(pids) == 0 {
		return nil, nil
	}
	views, err := l.lib.GetMany(ctx, pids)
	if err != nil {
		return nil, classify(err)
	}
	byPID := make(map[string]*model.ItemView, len(views))
	for _, v := range views {
		byPID[string(v.PID)] = v
	}
	kept := make([]*model.ItemView, 0, limit)
	seen := map[string]bool{}
	for _, pid := range order {
		if len(kept) >= limit {
			break
		}
		if seen[pid] {
			continue
		}
		seen[pid] = true
		v := byPID[pid]
		if v == nil || v.Kind != model.KindTrack {
			continue
		}
		// Neighbours arrive as pids from the similarity index, so the mix's
		// other half filters by query and this half has to filter here.
		if archived(v) {
			continue
		}
		if !uc.AllLibraries && !l.Grants.viewVisible(ctx, uc, v) {
			continue
		}
		if !l.Grants.allowedByContent(ctx, uc, v) {
			continue
		}
		kept = append(kept, v)
	}
	return l.summaries(ctx, kept)
}

// tracksWhere pages the music tracks the caller may be offered that match
// (a text field case-insensitively, by the engine's text semantics),
// capped. The caller's grants and content rules ride the
// query, so the cap counts tracks the caller can have.
func (l *Similarity) tracksWhere(ctx context.Context, uc *UserCtx, match query.Node, cap int) ([]*model.ItemView, error) {
	q := l.Grants.scopedTo(ctx, uc, visibleItems().
		Where("kind", query.OpIs, string(model.KindTrack)).
		WhereNode(match).
		OrderBy("title", false)).Build()
	var out []*model.ItemView
	cursor := read.Cursor("")
	for len(out) < cap {
		page, err := l.lib.QueryPage(ctx, q, cursor, 200, false, model.PID(uc.CatalogPID))
		if err != nil {
			return nil, classify(err)
		}
		out = append(out, page.Items...)
		if !page.HasMore {
			break
		}
		cursor = page.Next
	}
	if len(out) > cap {
		out = out[:cap]
	}
	return out, nil
}

// randomTracks draws up to limit of the music tracks the caller may be
// offered at random, of those that match where match is given.
func (l *Similarity) randomTracks(ctx context.Context, uc *UserCtx, match query.Node, limit int) ([]*model.ItemView, error) {
	page, err := l.lib.Browse(ctx, read.ListRandom, read.BrowseOptions{
		UserPID: model.PID(uc.CatalogPID),
		Seed:    rand.Int63(),
		Limit:   limit,
		Query: l.Grants.scopedTo(ctx, uc, visibleItems().
			Where("kind", query.OpIs, string(model.KindTrack)).
			WhereNode(match)).Build(),
	})
	if err != nil {
		return nil, classify(err)
	}
	return page.Items, nil
}

// metadataMix is the zero-setup fallback: a shuffled blend of same-
// artist, same-genre, and random-catalog tracks whose proportions
// follow the adventurousness knob. genre is a genre tag, whose every name
// lends its tracks.
func (l *Similarity) metadataMix(ctx context.Context, uc *UserCtx, genre, artist string, adv float64, size int, exclude *exclusionSet) ([]ItemSummary, error) {
	var artistPool, genrePool []*model.ItemView
	if artist != "" {
		pool, err := l.tracksWhere(ctx, uc, query.Cond{Field: "artist", Op: query.OpIs, Value: artist}, 100)
		if err != nil {
			return nil, err
		}
		artistPool = pool
	}
	if genre != "" {
		pool, err := l.tracksOfGenres(ctx, uc, genre, 400)
		if err != nil {
			return nil, err
		}
		genrePool = pool
	}
	// Random catalog tracks widen the mix; always fetched so a sparse
	// genre still fills the request. Scoped in the draw, as the two pools
	// above are, so 300 rows are 300 candidates.
	randomPool, err := l.randomTracks(ctx, uc, nil, 300)
	if err != nil {
		return nil, err
	}
	// Blend proportions: closeness favors the seed artist, wandering
	// favors the random pool, the genre carries the middle.
	pArtist := 0.35 * (1 - adv)
	pRandom := 0.15 + 0.6*adv
	if artist == "" {
		pArtist = 0
	}
	if genre == "" {
		pRandom = 1 - pArtist
	}
	shuffle := func(pool []*model.ItemView) {
		rand.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	}
	shuffle(artistPool)
	shuffle(genrePool)
	shuffle(randomPool)
	out := make([]*model.ItemView, 0, size)
	seen := map[string]bool{}
	take := func(pool *[]*model.ItemView) bool {
		for len(*pool) > 0 {
			it := (*pool)[0]
			*pool = (*pool)[1:]
			pid := string(it.PID)
			if seen[pid] || exclude.blocks(pid) {
				continue
			}
			seen[pid] = true
			out = append(out, it)
			return true
		}
		return false
	}
	for len(out) < size {
		r := rand.Float64()
		var ok bool
		switch {
		case r < pArtist:
			ok = take(&artistPool)
		case r < pArtist+pRandom:
			ok = take(&randomPool)
		default:
			ok = take(&genrePool)
		}
		if !ok {
			// The chosen pool ran dry; drain the others in preference
			// order before giving up.
			if !take(&genrePool) && !take(&artistPool) && !take(&randomPool) {
				break
			}
		}
	}
	return l.summaries(ctx, out)
}
