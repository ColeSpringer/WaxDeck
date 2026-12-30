package service

import (
	"cmp"
	"context"
	"strings"
	"sync"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/read"

	"github.com/colespringer/waxdeck/server/internal/genre"
)

// genreNames resolves genre names to the catalog's genre rows. Names are
// one genre by the vocabulary's key ("Rap" and "Hip Hop"), so a genre can
// be several rows.
type genreNames struct {
	norm *genre.Normalizer // nil where the vocabulary could not be read
	rows map[string]genreRows
	// into is where a genre merged away went, by both keys: its name stays in
	// its tracks' tags, and no row bears it.
	into map[string]string
}

type genreRows struct {
	label string // what the genre's browse bucket is called
	pids  []string
}

// genreNamesCache holds the names read under one generation, as
// tagValueCache holds a tag's spellings.
type genreNamesCache struct {
	mu   sync.Mutex
	gen  facetGeneration
	held *genreNames
}

// key is what two names of one genre share, empty for a name that is none.
func (g *genreNames) key(name string) string {
	key := genre.Fold(name)
	if g.norm != nil {
		key = g.norm.Key(name)
	}
	return cmp.Or(g.into[key], key)
}

// label is what the browse surface calls the genre.
func (g *genreNames) label(name string) string {
	if rows, ok := g.rows[g.key(name)]; ok {
		return rows.label
	}
	return canonicalGenreLabel(g.norm, name)
}

// pids is the genre rows of each genre a tag names, those with none left
// out.
func (g *genreNames) pids(scalar string) [][]string {
	var out [][]string
	seen := map[string]bool{}
	for _, name := range genre.Split(scalar) {
		key := g.key(name)
		if rows := g.rows[key].pids; len(rows) > 0 && !seen[key] {
			seen[key] = true
			out = append(out, rows)
		}
	}
	return out
}

// mostHeld is the genres most of the tracks hold, those tied for it all, as
// one genre tag.
func (g *genreNames) mostHeld(tracks []*model.ItemView) string {
	counts := map[string]int{}
	var keys, names []string
	most := 0
	for _, it := range tracks {
		counted := map[string]bool{}
		for _, name := range genre.Split(it.Genre) {
			key := g.key(name)
			if counted[key] {
				continue
			}
			counted[key] = true
			if counts[key] == 0 {
				keys, names = append(keys, key), append(names, name)
			}
			counts[key]++
			most = max(most, counts[key])
		}
	}
	var out []string
	for i, key := range keys {
		if counts[key] == most {
			out = append(out, names[i])
		}
	}
	return genre.Join(out)
}

// genreNames reads the catalog's genre rows by name, over the whole
// library whoever asks: it builds a filter, and the caller's scope rides
// the query. Kept and published as tagSpellings keeps its own, except
// that names resolved without the vocabulary answer this caller alone.
func (l *Reads) genreNames(ctx context.Context) (*genreNames, error) {
	gen := l.facetGeneration(ctx)
	cache := &l.genres.names
	cache.mu.Lock()
	held := cache.held
	if cache.gen != gen {
		held = nil
	}
	cache.mu.Unlock()
	if held != nil {
		return held, nil
	}

	res, err := l.lib.Facet(ctx, visibleItems().Build(), read.GroupGenre, read.FacetOrderLabel, 0, "")
	if err != nil {
		return nil, classify(err)
	}
	var norm *genre.Normalizer
	if err = l.fallbackFault("genre vocabulary"); err == nil {
		norm, err = l.genreNormalizer(ctx)
	}
	if err != nil {
		l.log.Warn("genre: vocabulary unavailable; matching genres by the catalog's names", "err", err)
		noteDegraded(ctx)
		norm = nil
	}
	out := &genreNames{norm: norm, rows: make(map[string]genreRows, len(res.Buckets))}
	keys := make(map[model.PID]string, len(res.Buckets))
	for _, b := range res.Buckets {
		if b.IsUnknown {
			continue
		}
		key := out.key(b.Display)
		rows := out.rows[key]
		if rows.label == "" {
			rows.label = canonicalGenreLabel(norm, b.Display)
		}
		rows.pids = append(rows.pids, b.Key)
		out.rows[key] = rows
		keys[model.PID(b.Key)] = key
	}
	folds, err := l.allEntityFolds(ctx, model.MergeGenre)
	if err != nil {
		return nil, classify(err)
	}
	into := map[string]string{}
	for _, f := range folds {
		facet, name, _ := strings.Cut(f.Key, ":")
		key, held := keys[f.EntityPID]
		if gone := out.key(name); facet == string(model.FacetGenre) && held && len(out.rows[gone].pids) == 0 {
			into[gone] = key
		}
	}
	out.into = into
	if norm != nil && l.facetGeneration(ctx) == gen {
		cache.mu.Lock()
		if cache.held == nil || gen.dominates(cache.gen) {
			cache.gen, cache.held = gen, out
		}
		cache.mu.Unlock()
	}
	return out, nil
}

// tracksOfGenres draws up to cap tracks at random from the genres a genre
// tag names, an equal share from each, so that a large one does not crowd out
// a small one.
func (l *Similarity) tracksOfGenres(ctx context.Context, uc *UserCtx, scalar string, cap int) ([]*model.ItemView, error) {
	names, err := l.Reads.genreNames(ctx)
	if err != nil {
		return nil, err
	}
	var out []*model.ItemView
	drawn := map[model.PID]bool{}
	genres := names.pids(scalar)
	for _, rows := range genres {
		share, err := l.randomTracks(ctx, uc, inSet("genre_pid", rows), max(1, cap/len(genres)))
		if err != nil {
			return nil, err
		}
		for _, it := range share {
			if !drawn[it.PID] {
				drawn[it.PID] = true
				out = append(out, it)
			}
		}
	}
	return out, nil
}
