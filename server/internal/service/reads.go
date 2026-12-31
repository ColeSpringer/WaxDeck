package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	waxart "github.com/colespringer/waxbin/art"
	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/genre"
)

// Reads is reading the catalog: listings, facets, genres, stats, books,
// shares and the per-entity facts and marks clients render, and the
// writes that keep those reads' state: kind changes, the genre tree,
// shares and folds.
type Reads struct {
	*core
	// remapHook stands in for db.RemapItems in a test; nothing in the
	// server sets it.
	remapHook func(context.Context, wdb.KindMoves) error
	// kindReadHook stands in for the catalog's item read in a kind
	// change's follow-up and tally in a test; nothing in the server sets
	// it.
	kindReadHook func(context.Context, model.PID) (*model.ItemView, error)
	// fileReadHook stands in for the catalog's read of a file's row in a
	// test; nothing in the server sets it.
	fileReadHook func(context.Context, model.PID) (*model.File, error)
	// genrePage is how many items a genre normalize reads a page, zero
	// for 500; a test shortens it. Nothing in the server sets it.
	genrePage int
	// trackFacts caches the compatibility surface's track sweep.
	trackFacts trackFactsCache
	// genres holds the built genre vocabulary; facets caches the
	// full-visibility browse-dimension enumerations.
	genres genreVocabulary
	facets facetCache
	// held is which albums and release groups hold which MusicBrainz ids.
	held heldReleases
	// tagValues holds the stored spellings of each custom-tag field, for
	// compiling a caller's tag rules into a query. Same generation as
	// facets, since both are functions of the catalog's contents.
	tagValues tagValueCache
	// searchCandidates shrinks Search's candidate pool in a test; zero is
	// searchMaxCandidates.
	searchCandidates int
}

func newReads(c *core, _ Config) *Reads { return &Reads{core: c} }

// ItemFilter narrows a library listing. Facet and FacetKey together
// drill one bucket of a browse dimension (the enumeration answers both
// values); FacetKey is legitimately empty for a dimension's unknown
// bucket, so the pair is applied whenever Facet is set. Library narrows
// the listing to what is placed in one library (lb-...) by its primary
// file, within the caller's grants as every listing is.
type ItemFilter struct {
	MediaType string
	Facet     string
	FacetKey  string
	Library   string
}

// Where applyItemFilter's scope holds the media type and the facet
// bucket; a library, when named, follows them.
const (
	scopeMediaType = iota
	scopeFacet
	scopeFacetKey
)

// applyItemFilter narrows an item query by media type, facet bucket and
// library, and answers the canonical scope they name.
func applyItemFilter(b *query.Builder, filter ItemFilter) (*query.Builder, []string, error) {
	scope := []string{filter.MediaType}
	if filter.MediaType != "" {
		kind, ok := kindForMediaType(filter.MediaType)
		if !ok {
			return nil, nil, errInvalid("unknown mediaType " + filter.MediaType)
		}
		b = b.Where("kind", query.OpIs, string(kind))
	}
	if filter.Facet == "" {
		scope = append(scope, "", "")
	} else {
		// Canonical, not what the caller typed: tag.mood and tag.MOOD are
		// one dimension and must name one scope.
		_, canonical, err := facetGroupFor(filter.Facet)
		if err != nil {
			return nil, nil, err
		}
		if b, err = applyFacetFilter(b, canonical, filter.FacetKey); err != nil {
			return nil, nil, err
		}
		scope = append(scope, canonical, filter.FacetKey)
	}
	if filter.Library != "" {
		prefix, lib, ok := parseAPIPID(filter.Library)
		if !ok || prefix != PrefixLibrary {
			return nil, nil, errInvalid("unknown library " + filter.Library)
		}
		// Named only when set, so a scope minted without it keeps its hash.
		b, scope = b.Where("primary_library", query.OpIs, string(lib)), append(scope, filter.Library)
	}
	return b, scope, nil
}

// listingQuery narrows base by the filter and to what a listing may
// offer this caller. subs is the caller's follow set: read here, once,
// for the query, which pageDTO then checks the page's rows against, and
// not read at all where the filter leaves episodes out.
func (l *Reads) listingQuery(ctx context.Context, uc *UserCtx, base *query.Builder, filter ItemFilter, subs *subscriptionFilter) (*query.Builder, []string, error) {
	b, scope, err := applyItemFilter(base, filter)
	if err != nil {
		return nil, nil, err
	}
	episodes := (scope[scopeMediaType] == "" || scope[scopeMediaType] == "podcast") && !facetNoEpisodes[scope[scopeFacet]]
	return b.WhereNode(l.Playlists.listingNarrow(ctx, uc, subs, episodes)), scope, nil
}

// Items pages the whole library (optionally one media type, optionally
// one browse-dimension bucket) in stable (title, pid) order for the
// acting user. The cursor is WaxBin's token inside a scope envelope.
func (l *Reads) Items(ctx context.Context, uc *UserCtx, filter ItemFilter, cursor string, limit int) (Page, error) {
	subs := l.Podcasts.newSubscriptionFilter(uc)
	b, scope, err := l.listingQuery(ctx, uc, visibleItems().OrderBy("title", false), filter, subs)
	if err != nil {
		return Page{}, err
	}
	key := cursorScope(append([]string{"items"}, scope...)...)
	token, err := decodeScopedCursor(cursor, key)
	if err != nil {
		return Page{}, err
	}
	page, err := l.lib.QueryPage(ctx, b.Build(), read.Cursor(token), limit, false, model.PID(uc.CatalogPID))
	if err != nil {
		return Page{}, classify(err)
	}
	return l.pageDTO(ctx, uc, subs, page, key)
}

// browseLists maps API discovery-list names onto WaxBin's. The names
// match one-to-one for the lists the API exposes.
var browseLists = map[string]read.DiscoveryList{
	"newest":          read.ListNewest,
	"recently-added":  read.ListRecentlyAdded,
	"most-played":     read.ListMostPlayed,
	"recently-played": read.ListRecentlyPlayed,
	"random":          read.ListRandom,
	"starred":         read.ListStarred,
	"alphabetical":    read.ListAlphabetical,
	"in-progress":     read.ListInProgress,
}

// browseNarrowing is the clause a catalog list carries where the API
// defines its membership more tightly than the catalog does.
var browseNarrowing = map[string]func() query.Node{
	// The catalog holds every unfinished item with a saved position,
	// short tracks included. What a listener carries on with there is the
	// queue, so a track is part way through only once it is long enough
	// to be left like an episode.
	"in-progress": func() query.Node {
		return query.Or{Nodes: []query.Node{
			query.Cond{Field: "kind", Op: query.OpIsNot, Value: string(model.KindTrack)},
			query.Cond{Field: "duration_ms", Op: query.OpGte, Value: musicLongTrack.Milliseconds()},
		}}
	},
}

// listByAuthor is the discovery list that reads the books as a shelf. It is
// the catalog's own query, whose ordering terms are its sort keys, since no
// catalog list has the order.
const listByAuthor = "by-author"

// authorPlace is where a page of listByAuthor ended: the last book's keys, as
// the catalog files it.
type authorPlace struct {
	Author string `json:"a,omitempty"`
	Title  string `json:"t"`
	PID    string `json:"p"`
}

// booksByAuthor reads a page of the books b selects, by author and then by
// title, those that name no author behind the rest.
func (l *Reads) booksByAuthor(ctx context.Context, uc *UserCtx, b *query.Builder, token string, limit int) (*read.Page, error) {
	var after authorPlace
	if token != "" {
		if err := json.Unmarshal([]byte(token), &after); err != nil || after.PID == "" {
			return nil, errInvalid("malformed cursor")
		}
	}
	gt := func(field, value string) query.Node { return query.Cond{Field: field, Op: query.OpGt, Value: value} }
	is := func(field, value string) query.Node { return query.Cond{Field: field, Op: query.OpIs, Value: value} }
	all := func(nodes ...query.Node) query.Node { return query.And{Nodes: nodes} }
	later := query.Or{Nodes: []query.Node{gt("sort_key", after.Title), all(is("sort_key", after.Title), gt("pid", after.PID))}}

	b = b.Where("kind", query.OpIs, string(model.KindBook)).OrderBy("author_sort", false).OrderBy("sort_key", false)
	base := b.Limit(limit + 1).Build()
	page := &read.Page{}
	take := func(nodes ...query.Node) error {
		q := base
		q.Where, q.Limit = all(append(nodes, base.Where)...), limit+1-len(page.Items)
		items, err := l.lib.Query(ctx, q, model.PID(uc.CatalogPID))
		page.Items = append(page.Items, items...)
		return classify(err)
	}
	authored := query.Cond{Field: "author_sort", Op: query.OpIsPresent}
	nobody := query.Cond{Field: "author_sort", Op: query.OpIsMissing}
	var err error
	switch {
	case token == "":
		err = take(authored)
	case after.Author != "":
		err = take(authored, query.Or{Nodes: []query.Node{gt("author_sort", after.Author), all(is("author_sort", after.Author), later)}})
	}
	if err == nil && len(page.Items) <= limit {
		if token == "" || after.Author != "" {
			err = take(nobody)
		} else {
			err = take(nobody, later)
		}
	}
	if err != nil {
		return nil, err
	}
	if len(page.Items) > limit {
		page.Items, page.HasMore = page.Items[:limit], true
		last := page.Items[limit-1]
		next, err := json.Marshal(authorPlace{Author: artistSortKey(last), Title: model.SortKey(cmp.Or(last.TitleSort, last.Title)), PID: string(last.PID)})
		if err != nil {
			return nil, &Error{Kind: KindInternal, Err: err}
		}
		page.Next = read.Cursor(next)
	}
	return page, nil
}

// rediscoverAfter is how long an item has to have gone unplayed to count
// as forgotten. Six months, so a shelf redrawn in the spring does not
// offer back what was on it in the winter.
const rediscoverAfter = 182 * 24 * time.Hour

// rediscoverRating is the rating that stands in for a star. The contract
// runs ratings 0..100, so this is four stars out of five.
const rediscoverRating = 80

// collectionLists are the two discovery lists WaxBin has no name for.
// They are selections rather than orderings, so they are expressed as
// queries over the same per-user play state every other play-derived
// list reads, and paged by the same keyset the item listing uses. Both
// come back A to Z, which is what QueryPage orders by; the contract
// says so, and says why neither has a more meaningful order.
var collectionLists = map[string]func() query.Node{
	// Owned and never opened. play_count coalesces to 0, so an item with
	// no play_state row at all matches, which is the whole population
	// this list is about.
	"never-played": func() query.Node {
		return query.Cond{Field: "play_count", Op: query.OpIs, Value: 0}
	},
	// Starred or rated well, and not heard in months. notInTheLast
	// matches NULL by contract, so something starred and never played
	// belongs here too - which is right: it is exactly what a listener
	// meant to get back to.
	"rediscover": func() query.Node {
		return query.And{Nodes: []query.Node{
			query.Or{Nodes: []query.Node{
				query.Cond{Field: "starred", Op: query.OpIs, Value: 1},
				query.Cond{Field: "rating", Op: query.OpGte, Value: rediscoverRating},
			}},
			query.Cond{
				Field: "last_played",
				Op:    query.OpNotInTheLast,
				Value: int64(rediscoverAfter),
			},
		}}
	},
}

// Browse pages one discovery list; play-derived lists reflect the acting
// user's own state. The filter narrows the list to one medium, one
// browse-dimension bucket, or both.
//
// Both halves are pushed into the catalog's query, so a narrowed page
// comes back full. It is the same filter the bucket's own listing uses,
// so a count, the list it opens, and a shuffle over it cannot disagree.
func (l *Reads) Browse(ctx context.Context, uc *UserCtx, list string, filter ItemFilter, seed int64, cursor string, limit int) (Page, error) {
	subs := l.Podcasts.newSubscriptionFilter(uc)
	b, scope, err := l.listingQuery(ctx, uc, visibleItems(), filter, subs)
	if err != nil {
		return Page{}, err
	}
	// The seed is part of the scope: a cursor names a position in a
	// seeded permutation, and another seed is another permutation.
	key := cursorScope(append([]string{"browse", list, strconv.FormatInt(seed, 10)}, scope...)...)
	token, err := decodeScopedCursor(cursor, key)
	if err != nil {
		return Page{}, err
	}
	if where, ok := collectionLists[list]; ok {
		b = b.WhereNode(where())
		b = leaveEpisodesOut(b, list, filter, scope)
		page, err := l.lib.QueryPage(ctx, b.Build(), read.Cursor(token), limit, false, model.PID(uc.CatalogPID))
		if err != nil {
			return Page{}, classify(err)
		}
		return l.pageDTO(ctx, uc, subs, page, key)
	}
	if list == listByAuthor {
		if named := cmp.Or(filter.MediaType, "audiobook"); named != "audiobook" {
			return Page{}, errInvalid("the " + list + " list never contains " + named + " items")
		}
		if key := scope[scopeFacetKey]; scope[scopeFacet] == "kind" && key != string(model.KindBook) {
			return Page{}, errInvalid("the " + list + " list never contains " + key + " items")
		}
		page, err := l.booksByAuthor(ctx, uc, b, token, limit)
		if err != nil {
			return Page{}, err
		}
		return l.pageDTO(ctx, uc, subs, page, key)
	}
	dl, ok := browseLists[list]
	if !ok {
		return Page{}, errInvalid("unknown list " + list)
	}
	if err := browseScopeKindError(dl, list, filter, scope[scopeFacet], scope[scopeFacetKey]); err != nil {
		return Page{}, err
	}
	if narrow, ok := browseNarrowing[list]; ok {
		b = b.WhereNode(narrow())
	}
	b = leaveEpisodesOut(b, list, filter, scope)
	// Unconditionally: the state predicate is always there now, so there
	// is no longer an unfiltered case to short-circuit. The catalog
	// validates UserPID whenever it compiles a query, so every list
	// resolves the acting user where only a filtered one used to. Nothing
	// an ItemFilter or a list's narrowing names is a per-user field, so
	// the lookup is validation.
	opts := read.BrowseOptions{
		UserPID: model.PID(uc.CatalogPID),
		Seed:    seed,
		Cursor:  read.Cursor(token),
		Limit:   limit,
		Query:   b.Build(),
	}
	page, err := l.lib.Browse(ctx, dl, opts)
	if err != nil {
		return Page{}, classify(err)
	}
	return l.pageDTO(ctx, uc, subs, page, key)
}

// episodeFreeLists are the lists Home draws shelves from. Episodes have
// their own lists, and a show's feed lands its whole backlog (unplayed,
// newest by creation) where these lists would otherwise hold it.
var episodeFreeLists = map[string]bool{
	"recently-added": true,
	"never-played":   true,
	"rediscover":     true,
	"most-played":    true,
}

// leaveEpisodesOut makes an unfiltered shelf list music and books. Naming
// podcasts, by medium or by the kind dimension, still lists the episodes.
func leaveEpisodesOut(b *query.Builder, list string, filter ItemFilter, scope []string) *query.Builder {
	if episodeFreeLists[list] && filter.MediaType == "" &&
		(scope[scopeFacet] != "kind" || scope[scopeFacetKey] != string(model.KindEpisode)) {
		return b.Where("kind", query.OpIsNot, string(model.KindEpisode))
	}
	return b
}

// browseScopeKindError refuses a browse whose filter names a kind the
// list cannot hold.
//
// A few discovery lists are scoped to the kinds they can order by:
// `newest` orders by release year, which an episode has not got.
// Upstream answers an out-of-scope kind with an empty page, and an empty
// page is an honest-looking lie on a surface whose whole job is saying
// what the library holds. The guard reads the scope off the list rather
// than naming any list, so one scoped later inherits it.
func browseScopeKindError(dl read.DiscoveryList, list string, filter ItemFilter, canonicalFacet, facetKey string) error {
	kinds := dl.Kinds()
	if len(kinds) == 0 {
		return nil
	}
	refuse := func(named string) error {
		return errInvalid("the " + list + " list never contains " + named + " items")
	}
	if filter.MediaType != "" {
		// Already validated by applyItemFilter, so an unknown one cannot
		// reach here.
		if kind, ok := kindForMediaType(filter.MediaType); ok && !slices.Contains(kinds, kind) {
			return refuse(filter.MediaType)
		}
	}
	if canonicalFacet == "kind" && facetKey != "" && !slices.Contains(kinds, model.Kind(facetKey)) {
		return refuse(facetKey)
	}
	return nil
}

// cursorScope names the listing a cursor was issued for. Hashed rather
// than joined so the token leaks no bucket key.
func cursorScope(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// cursorVersion stamps every scoped cursor this build mints.
//
// oldCursorVersions lists the versions a previous build minted whose
// scope hash this build no longer computes the same way. It exists
// because the moment it is needed is the moment it is too late: a stored
// queue carries its source cursor, and a change to what a scope hashes
// over turns every one of them into a scope mismatch at once. A mismatch
// is a 400, the pager treats a 400 as no cursor, and no cursor means a
// placement walk of up to forty pages per queue - all of them, on the
// first play after an upgrade.
//
// With the version byte, a token from a retired version is recognizable
// as stale rather than as wrong-scope, so it can be handed to the
// catalog to accept or refuse on its own terms instead of costing a
// walk. Retiring a version is one line here, in the change that alters
// the scope, and the next page a client asks for re-mints at the current
// version, so stored queues upgrade themselves.
//
// s1 is retired and deliberately not listed. Moving Items onto
// visibleItems() and making Browse pass a Query unconditionally changed
// the result set behind an s1 cursor, while the scope covers only the
// list, the seed, and the ItemFilter - not the state predicate.
// A retired version's token is handed straight to the catalog, which
// would accept it and answer a coherent-looking wrong window; refusing
// s1 outright costs one placement walk per stored queue, once, and is
// the only answer that cannot lie.
const cursorVersion = "s2"

var oldCursorVersions = map[string]bool{}

// encodeScopedCursor wraps the catalog's keyset token in an envelope
// carrying the scope it was issued under, so a cursor reused under a
// changed list, seed, or filter is refused rather than answered wrong.
// An empty token stays empty.
func encodeScopedCursor(scope, token string) string {
	if token == "" {
		return ""
	}
	return encodeOpaqueCursor(cursorVersion + "|" + scope + "|" + token)
}

// decodeScopedCursor unwraps a scoped cursor, refusing one minted for a
// different scope. An empty cursor is the first page.
func decodeScopedCursor(cursor, scope string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	raw, ok := decodeOpaqueCursor(cursor)
	if !ok {
		return "", errInvalid("malformed cursor")
	}
	// SplitN 3: the catalog's token may hold a separator of its own.
	parts := strings.SplitN(raw, "|", 3)
	if len(parts) != 3 {
		return "", errInvalid("malformed cursor")
	}
	if parts[0] != cursorVersion {
		if !oldCursorVersions[parts[0]] {
			return "", errInvalid("malformed cursor")
		}
		// A scope hash from a retired version means nothing to this
		// build, so there is no comparison to make: hand the token
		// through and let the catalog judge it. The worst case is what a
		// client already gets from a stale cursor today, and the ordinary
		// case is a page rather than a walk.
		return parts[2], nil
	}
	if parts[1] != scope {
		return "", errInvalid("cursor was issued for a different list, filter, or seed")
	}
	return parts[2], nil
}

// pageDTO converts a catalog page, dropping items outside the caller's
// visible libraries and podcast episodes of shows the caller does not
// subscribe to (subscriptions are per-user views; unsubscribing removes
// a show's episodes from your listings while the catalog keeps
// everything), and items the advisory check refuses. Short pages that
// still carry a cursor stay legal; the contract documents that.
//
// Both callers build their query through listingQuery, which carries
// all of it - grants, follows, tag rules and the advisory flags - so a
// page comes back full rather than short or empty, and the tag rules
// cost no ItemTags read per row. The checks here are a second line,
// which in the ordinary case drops nothing, and subs is the follow set
// the query was built from. A third caller has to build its query the
// same way, or it will list what the checks hide.
func (l *Reads) pageDTO(ctx context.Context, uc *UserCtx, subs *subscriptionFilter, p *read.Page, scope string) (Page, error) {
	kept := make([]*model.ItemView, 0, len(p.Items))
	for _, it := range p.Items {
		if !l.Grants.viewVisible(ctx, uc, it) {
			continue
		}
		if !subs.allowsItem(ctx, l.Podcasts, it) {
			continue
		}
		if !advisoryAllows(uc, it) {
			continue
		}
		kept = append(kept, it)
	}
	items, err := l.summaries(ctx, kept)
	if err != nil {
		return Page{}, err
	}
	out := Page{Items: items}
	if p.HasMore {
		out.Next = encodeScopedCursor(scope, string(p.Next))
	}
	return out, nil
}

// searchMaxCandidates bounds how many full-text matches are ranked
// before the per-group limit is applied. A common term on a large corpus
// can match most of it, and ranking every match is the hundreds-of-
// milliseconds worst case the cap exists to avoid; the newest matches win
// the pool and SearchResults.Truncated reports when it filled.
const searchMaxCandidates = 5000

// Search runs grouped full-text search. The catalog ranks every group
// and gathers the entity groups (artists, authors, narrators, series,
// albums, shows) from the items it matched and by name. A restricted
// caller's grants select by the primary file's library inside that
// ranking (`SearchOptions.PrimaryLibraries`), and episodes keep to the
// shows the caller follows (`SearchOptions.Podcasts`), administrators
// included.
//
// The state rule rides the query too, as `SearchOptions.States`, so
// archived items never enter the ranking. That deleted the widening
// pass this used to carry: the archived filter was the only one that bit
// every caller, so on a single-administrator install - which is most of
// them - a group could not come back short before it, and a whole album
// deleted in one go matched its own name best and took the top of the
// ranking. `MaxCandidates` now bounds the pool to the newest N matches
// *in those states*, which is the pairing that makes one pass enough.
//
// The remaining filters run after the per-group cap, so a group can
// still come back short of `limit` for them: for every caller, an artist
// must perform or head the album of a track the caller is offered (an
// artist page opens on those, so a producer-only credit is no hit) and
// an album must hold one; an item must pass the caller's content
// settings (tag rules, and the explicit toggle for episodes); and under
// tag rules an author, narrator or series must hold a book that passes.
func (l *Reads) Search(ctx context.Context, uc *UserCtx, q string, limit int) (SearchResults, error) {
	// A restricted caller with no granted libraries can see nothing, and
	// an empty library list is no scope at all to the catalog, so skip the
	// FTS ranking entirely rather than rank a whole corpus unscoped.
	if !uc.AllLibraries && len(uc.Libraries) == 0 {
		return SearchResults{Query: q}, nil
	}
	shows, err := l.Podcasts.searchShows(ctx, uc)
	if err != nil {
		return SearchResults{}, err
	}
	opts := l.searchOptions(uc, limit, shows)
	episodes := len(shows) > 0
	if !uc.AllLibraries {
		// Every podcast library, so an episode fetched under an earlier
		// podcast directory is found as the listings find it.
		if episodes {
			podcastLibs, err := l.Grants.podcastLibraries(ctx)
			if err != nil {
				return SearchResults{}, err
			}
			for _, lib := range podcastLibs {
				if !uc.Libraries[lib] {
					opts.PrimaryLibraries = append(opts.PrimaryLibraries, model.PID(lib))
				}
			}
		}
	}
	res, err := l.lib.Search(ctx, q, opts)
	if err != nil {
		return SearchResults{}, classify(err)
	}
	// Except an unfetched episode, which has no file for a library scope
	// to reach. A caller who sees the podcast library sees every episode
	// of the shows it follows, so the unfetched backlog is searched too,
	// and only it: its episode and show hits follow the scoped ones, and
	// the filters below still apply. The answer reads as cut short only
	// for what the caller is granted, the backlog included.
	if len(opts.PrimaryLibraries) > 0 && episodes {
		backlog := opts
		backlog.PrimaryLibraries = nil
		backlog.States = []model.ItemState{model.StateRemote}
		more, err := l.lib.Search(ctx, q, backlog)
		if err != nil {
			return SearchResults{}, classify(err)
		}
		res.Episodes = appendUnseen(res.Episodes, more.Episodes)
		res.Podcasts = appendUnseen(res.Podcasts, more.Podcasts)
		res.Truncated = res.Truncated || more.Truncated
	}
	// convEntity keeps, when gate is set, the hits one of whose members
	// of kind the caller's listings offer, asking each scope in turn for
	// the hits the ones before it did not keep. The facet is the gate,
	// so a failure can neither hand the caller entities it may not see
	// nor pass as an honest empty group: it fails the search.
	convEntity := func(hits []read.SearchHit, prefix string, gate bool, kind model.Kind, scopes ...string) ([]SearchHit, error) {
		keep := make(map[model.PID]bool, len(hits))
		pending := make([]model.PID, 0, len(hits))
		for _, h := range hits {
			if gate {
				pending = append(pending, h.PID)
			} else {
				keep[h.PID] = true
			}
		}
		for _, scope := range scopes {
			if len(pending) == 0 {
				break
			}
			live, err := l.entityMemberCounts(ctx, uc, scope, kind, pending)
			if err != nil {
				return nil, err
			}
			rest := pending[:0]
			for _, pid := range pending {
				if live[pid] > 0 {
					keep[pid] = true
				} else {
					rest = append(rest, pid)
				}
			}
			pending = rest
		}
		out := make([]SearchHit, 0, len(hits))
		for _, h := range hits {
			if keep[h.PID] {
				out = append(out, searchHitDTO(h, prefix))
			}
		}
		return truncateHits(out, limit), nil
	}
	tagged := tagRestricted(uc)
	out := SearchResults{
		Query:     res.Query,
		Tracks:    l.searchItemHits(ctx, uc, res.Tracks, PrefixTrack, limit),
		Books:     l.searchItemHits(ctx, uc, res.Books, PrefixBook, limit),
		Episodes:  l.searchItemHits(ctx, uc, res.Episodes, PrefixEpisode, limit),
		Truncated: res.Truncated,
	}
	// An artist hit opens the artist page, which offers the tracks the
	// artist performs or heads the album of.
	if out.Artists, err = convEntity(res.Artists, PrefixArtist, true, model.KindTrack, scopeCreditArtist, scopeAlbumArtist); err != nil {
		return SearchResults{}, err
	}
	if out.Albums, err = convEntity(res.Albums, PrefixAlbum, true, model.KindTrack, PrefixAlbum); err != nil {
		return SearchResults{}, err
	}
	if out.Authors, err = convEntity(res.Authors, PrefixArtist, tagged, model.KindBook, scopeAuthor); err != nil {
		return SearchResults{}, err
	}
	if out.Narrators, err = convEntity(res.Narrators, PrefixArtist, tagged, model.KindBook, scopeNarrator); err != nil {
		return SearchResults{}, err
	}
	if out.Series, err = convEntity(res.Series, PrefixSeries, tagged, model.KindBook, PrefixSeries); err != nil {
		return SearchResults{}, err
	}
	// Shows are narrowed to the caller's own, which searchShows already
	// held to the show rule.
	if out.Podcasts, err = convEntity(res.Podcasts, PrefixPodcast, false, ""); err != nil {
		return SearchResults{}, err
	}
	return out, nil
}

// searchTracks is Search's Tracks group alone, for a caller that reads
// nothing else: the same scope and hit checks, without the show read,
// the backlog pass and the entity gates. No episode enters its pool.
func (l *Reads) searchTracks(ctx context.Context, uc *UserCtx, q string, limit int) ([]SearchHit, error) {
	if !uc.AllLibraries && len(uc.Libraries) == 0 {
		return nil, nil
	}
	res, err := l.lib.Search(ctx, q, l.searchOptions(uc, limit, []model.PID{}))
	if err != nil {
		return nil, classify(err)
	}
	return l.searchItemHits(ctx, uc, res.Tracks, PrefixTrack, limit), nil
}

// searchOptions is the catalog search a caller runs, episodes kept to
// shows. A restricted caller's search is scoped to what is placed in
// the libraries granted, by the primary file as every listing is, which
// also drops fileless items. Full-visibility callers scan unscoped.
func (l *Reads) searchOptions(uc *UserCtx, limit int, shows []model.PID) read.SearchOptions {
	opts := read.SearchOptions{
		Limit:         limit,
		MaxCandidates: searchMaxCandidates,
		States:        listableStates,
		Podcasts:      shows,
	}
	if l.searchCandidates > 0 {
		opts.MaxCandidates = l.searchCandidates
	}
	if !uc.AllLibraries {
		opts.PrimaryLibraries = make([]model.PID, 0, len(uc.Libraries))
		for lib := range uc.Libraries {
			opts.PrimaryLibraries = append(opts.PrimaryLibraries, model.PID(lib))
		}
	}
	return opts
}

// searchItemHits keeps the item hits the caller's content settings
// allow, cut to the contract's cap.
func (l *Reads) searchItemHits(ctx context.Context, uc *UserCtx, hits []read.SearchHit, prefix string, limit int) []SearchHit {
	out := make([]SearchHit, 0, len(hits))
	for _, h := range hits {
		if !l.Grants.contentAllowsPID(ctx, uc, h.PID) {
			continue
		}
		out = append(out, searchHitDTO(h, prefix))
	}
	return truncateHits(out, limit)
}

// truncateHits cuts a filtered group to the contract's cap. The catalog
// already capped at the same number, so this only ever bites when a
// filter returned everything it was given.
func truncateHits(hits []SearchHit, limit int) []SearchHit {
	if len(hits) > limit {
		return hits[:limit]
	}
	return hits
}

func searchHitDTO(h read.SearchHit, prefix string) SearchHit {
	return SearchHit{PID: apiPID(prefix, h.PID), Kind: h.Kind, Title: h.Title, Subtitle: h.Subtitle, Exact: h.Exact, ArtHash: h.ArtHash}
}

// appendUnseen appends the hits of more that hits does not hold.
func appendUnseen(hits, more []read.SearchHit) []read.SearchHit {
	seen := make(map[model.PID]bool, len(hits))
	for _, h := range hits {
		seen[h.PID] = true
	}
	for _, h := range more {
		if !seen[h.PID] {
			hits = append(hits, h)
		}
	}
	return hits
}

// entityScope is how a catalog entity kind is tested for visibility:
// the item field naming its members and the facet dimension grouping
// by it, the same membership the catalog attributes libraries through.
type entityScope struct {
	field string
	group read.GroupBy
}

var entityScopes = map[string]entityScope{
	PrefixArtist:       {"artist_pid", read.GroupArtist},
	PrefixAlbum:        {"album_pid", read.GroupAlbum},
	PrefixReleaseGroup: {"release_group_pid", read.GroupReleaseGroup},
	PrefixSeries:       {"series_pid", read.GroupSeries},
	scopeAuthor:        {"author_pid", read.GroupAuthor},
	scopeNarrator:      {"narrator_pid", read.GroupNarrator},
	scopeCreditArtist:  {"credit_artist_pid", read.GroupCreditArtist},
	scopeAlbumArtist:   {"album_artist_pid", read.GroupAlbumArtist},
}

// scopeAuthor and scopeNarrator key entityScopes for an artist (an `ar-`
// pid) taken as the author or the narrator of books: every book crediting
// them in that role, where PrefixArtist reads the first author alone.
//
// scopeCreditArtist and scopeAlbumArtist key it for an artist taken as
// one a track's artist credit names, featured artists included, or as a
// track's album artist.
const (
	scopeAuthor       = "author"
	scopeNarrator     = "narrator"
	scopeCreditArtist = "creditArtist"
	scopeAlbumArtist  = "albumArtist"
)

// fullReach reports whether the caller sees every track and book: every
// library and no tag rule. Entity gates skip their member read for such
// a caller. The explicit toggle is not part of it: it hides episodes
// alone, and nothing gated on this holds one (albums, artists, release
// groups, series, the music in a recap).
func fullReach(uc *UserCtx) bool {
	return uc.AllLibraries && !tagRestricted(uc)
}

// visibleEntities answers which of the entities hold at least one member
// this caller's listings offer: the facet scope (state, library grants,
// content rules) narrowed to the entities, in one facet. An artist whose
// every track is in the trash, or an album a tag rule denies throughout,
// is not visible, so no entity surface hands out a pid that opens onto
// an empty drill.
//
// Never nil without an error: callers read a nil set as "nothing was
// filtered" (a caller of full reach), so a kind missing from
// entityScopes is an error rather than a set any of them could misread.
func (l *Reads) visibleEntities(ctx context.Context, uc *UserCtx, prefix string, pids []model.PID) (map[model.PID]bool, error) {
	counts, err := l.entityMemberCounts(ctx, uc, prefix, "", pids)
	if err != nil {
		return nil, err
	}
	out := make(map[model.PID]bool, len(counts))
	for pid := range counts {
		out[pid] = true
	}
	return out, nil
}

// entityMemberCounts is visibleEntities' facet with its counts: how
// many members of each entity the caller's listings offer, only those
// of one kind when kind is set. An entity with none is absent.
func (l *Reads) entityMemberCounts(ctx context.Context, uc *UserCtx, prefix string, kind model.Kind, pids []model.PID) (map[model.PID]int, error) {
	scope, ok := entityScopes[prefix]
	if !ok {
		return nil, &Error{Kind: KindInternal, Err: fmt.Errorf("no visibility scope for entity kind %q", prefix)}
	}
	if len(pids) == 0 {
		return map[model.PID]int{}, nil
	}
	values := make([]string, 0, len(pids))
	for _, pid := range pids {
		values = append(values, string(pid))
	}
	b := l.facetScopeBuilder(ctx, uc).WhereNode(inSet(scope.field, values))
	if kind != "" {
		b = b.Where("kind", query.OpIs, string(kind))
	}
	res, err := l.lib.Facet(ctx, b.Build(), scope.group, read.FacetOrderLabel, 0, model.PID(""))
	if err != nil {
		return nil, classify(err)
	}
	out := make(map[model.PID]int, len(res.Buckets))
	for _, b := range res.Buckets {
		if b.EntityPID != "" && b.Count > 0 {
			out[b.EntityPID] = b.Count
		}
	}
	return out, nil
}

// entityVisible is visibleEntities for one entity, skipped for a caller
// of full reach.
func (l *Reads) entityVisible(ctx context.Context, uc *UserCtx, prefix string, pid model.PID) (bool, error) {
	if fullReach(uc) {
		return true, nil
	}
	vis, err := l.visibleEntities(ctx, uc, prefix, []model.PID{pid})
	if err != nil {
		return false, err
	}
	return vis[pid], nil
}

// artistReached is entityVisible for an artist named by any of the ways
// an item names one: its artist, its album's artist, a credit, any of a
// book's authors, or its narrator. The facet gate reads the first alone,
// which would hide a featured artist or a narrator the caller is offered
// an item by; it is still asked first, being the indexed read and the
// usual answer.
func (l *Reads) artistReached(ctx context.Context, uc *UserCtx, pid model.PID) (bool, error) {
	if ok, err := l.entityVisible(ctx, uc, PrefixArtist, pid); err != nil || ok {
		return ok, err
	}
	return l.artistOfferedInAnotherRole(ctx, uc, pid)
}

// artistOfferedInAnotherRole is artistReached past the facet: whether the
// caller is offered an item naming the artist in a role other than its own.
func (l *Reads) artistOfferedInAnotherRole(ctx context.Context, uc *UserCtx, pid model.PID) (bool, error) {
	return l.offeredWhere(ctx, uc, query.Or{Nodes: []query.Node{
		query.Cond{Field: "album_artist_pid", Op: query.OpIs, Value: string(pid)},
		query.Cond{Field: "credit_artist_pid", Op: query.OpIs, Value: string(pid)},
		query.Cond{Field: "author_pid", Op: query.OpIs, Value: string(pid)},
		query.Cond{Field: "narrator_pid", Op: query.OpIs, Value: string(pid)},
	}})
}

// admitArtistsInOtherRoles is artistOfferedInAnotherRole for many pids:
// it marks in visible each pid not yet there that the caller is offered
// an item naming in another role, one facet per role over the pids left.
func (l *Reads) admitArtistsInOtherRoles(ctx context.Context, uc *UserCtx, pids []model.PID, visible map[model.PID]bool) error {
	for _, scope := range []string{scopeAlbumArtist, scopeCreditArtist, scopeAuthor, scopeNarrator} {
		var rest []model.PID
		for _, pid := range pids {
			if !visible[pid] {
				rest = append(rest, pid)
			}
		}
		if len(rest) == 0 {
			return nil
		}
		counts, err := l.entityMemberCounts(ctx, uc, scope, "", rest)
		if err != nil {
			return err
		}
		for pid := range counts {
			visible[pid] = true
		}
	}
	return nil
}

// offeredWhere reports whether the caller's listings offer any item the
// node selects.
func (l *Reads) offeredWhere(ctx context.Context, uc *UserCtx, node query.Node) (bool, error) {
	items, err := l.lib.Query(ctx, l.facetScopeBuilder(ctx, uc).WhereNode(node).Limit(1).Build(), "")
	if err != nil {
		return false, classify(err)
	}
	return len(items) > 0, nil
}

// entityReached is the gate an entity's curation read shares with its
// detail read: an entity none of whose items the caller is offered
// answers as one that does not exist. Free for a caller of full reach.
func (l *Reads) entityReached(ctx context.Context, uc *UserCtx, et model.MergeEntity, pid model.PID) (bool, error) {
	if fullReach(uc) {
		return true, nil
	}
	switch et {
	case model.MergeAlbum:
		return l.entityVisible(ctx, uc, PrefixAlbum, pid)
	case model.MergeReleaseGroup:
		return l.entityVisible(ctx, uc, PrefixReleaseGroup, pid)
	case model.MergeArtist:
		return l.artistReached(ctx, uc, pid)
	case model.MergeGenre:
		return l.offeredWhere(ctx, uc, query.Cond{Field: "genre_pid", Op: query.OpIs, Value: string(pid)})
	case model.MergeSeries:
		return l.entityVisible(ctx, uc, PrefixSeries, pid)
	}
	return false, nil
}

// Item returns full detail for one item.
// ItemDuration answers how long one visible item is, and nothing else.
//
// It exists so a caller that wants only this does not pay for a detail
// read, and the listen submission path calls it once per id: a client
// flushing fifty offline plays would otherwise run fifty detail reads to
// use one number from each. Same visibility rules and same not-found error
// as Item, so a caller can swap one for the other without changing what it
// reports.
func (l *Reads) ItemDuration(ctx context.Context, uc *UserCtx, apiItemPID string) (int64, error) {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiItemPID)
	if err != nil {
		return 0, err
	}
	return it.DurationMS, nil
}

func (l *Reads) Item(ctx context.Context, uc *UserCtx, apiItemPID string) (ItemDetail, error) {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiItemPID)
	if err != nil {
		return ItemDetail{}, err
	}
	art, err := l.itemArtVersions(ctx, []*model.ItemView{it})
	if err != nil {
		return ItemDetail{}, err
	}
	d := ItemDetail{
		ItemSummary: summary(it, art),
		Year:        it.Year,
		BPM:         it.BPM,
		TrackTotal:  it.TrackTotal,
		DiscTotal:   it.DiscTotal,
		PartTotal:   it.PartTotal,
		Codec:       it.Codec,
		Container:   it.Container,
		SampleRate:  it.SampleRate,
		MBID:        it.MBID,
		ISRC:        it.ISRC,
	}
	d.Genres = genre.Split(it.Genre)
	d.Bitrate = it.Bitrate
	// An episode's is when its feed first listed it, fetched or not.
	d.AddedAt = time.Unix(0, it.CreatedAt).UTC()
	if refs, err := l.lib.ItemFiles(ctx, it.PID); err == nil {
		for _, ref := range refs {
			if ref.Role == fileRoleAlternate && libraryGranted(uc, ref.LibraryPID) {
				d.Copies++
			}
		}
	}
	entity := model.ArtTrack
	if it.Kind == model.KindEpisode {
		entity = model.ArtEpisode
	}
	d.ArtSource = l.artSourceForRef(ctx, model.EntityRef{Type: entity, PID: it.PID}, it.AlbumPID)
	return d, nil
}

// albumInfo reads an album the caller may see. One they may not, or a pid
// that names none, is not found.
func (l *Reads) albumInfo(ctx context.Context, uc *UserCtx, apiAlbumPID string) (*read.EntityInfo, error) {
	prefix, pid, ok := parseAPIPID(apiAlbumPID)
	if !ok || prefix != PrefixAlbum {
		// A track pid presented as an album is a not-found rather than a
		// wrong-shaped answer, the rule getItem applies to its own prefixes.
		return nil, errNotFound("no album with pid " + apiAlbumPID)
	}
	info, err := l.lib.EntityByPID(ctx, read.EntityAlbum, pid)
	if err != nil {
		if KindOf(err) == KindNotFound {
			return nil, errNotFound("no album with pid " + apiAlbumPID)
		}
		return nil, classify(err)
	}
	if info == nil {
		return nil, errNotFound("no album with pid " + apiAlbumPID)
	}
	if ok, err := l.entityVisible(ctx, uc, PrefixAlbum, pid); err != nil {
		return nil, err
	} else if !ok {
		return nil, errNotFound("no album with pid " + apiAlbumPID)
	}
	return info, nil
}

// statedGroupType is a release group's type, empty for an "album" nobody
// stated: the catalog files every scanned group as one, and a revert puts
// that back under the files' source.
func (l *Reads) statedGroupType(ctx context.Context, group *read.EntityInfo) (string, error) {
	if group.Type != defaultGroupType {
		return group.Type, nil
	}
	rows, err := l.lib.EntityCuration(ctx, model.MergeReleaseGroup, group.PID)
	if err != nil {
		return "", classify(err)
	}
	if slices.ContainsFunc(rows, func(r model.EntityCuration) bool { return r.Field == "type" && r.Source != model.SourceTag }) {
		return group.Type, nil
	}
	return "", nil
}

// CheckAlbum refuses an album the caller cannot see as [Reads.Album] does,
// for a write that answers so before it says anything of rights.
func (l *Reads) CheckAlbum(ctx context.Context, uc *UserCtx, apiAlbumPID string) error {
	_, err := l.albumInfo(ctx, uc, apiAlbumPID)
	return err
}

// Album returns one album entity's identity: the release facts the
// catalog keeps on the entity rather than on any of its tracks.
//
// A screen deriving an album from its tracks (AlbumFacts, client side)
// can reach the title, the artist, and the year, because every track
// carries them. It cannot reach the barcode, the label, the catalog
// number, the media, or the country, because those describe the edition
// and upstream keeps them off the item row on purpose. This is the read
// half of the editEntity write surface.
func (l *Reads) Album(ctx context.Context, uc *UserCtx, apiAlbumPID string) (AlbumDetail, error) {
	info, err := l.albumInfo(ctx, uc, apiAlbumPID)
	if err != nil {
		return AlbumDetail{}, err
	}
	mayCurate, err := l.Ingest.MayCurateAlbum(ctx, uc, apiAlbumPID)
	if err != nil {
		return AlbumDetail{}, err
	}
	var groups map[model.PID]*read.EntityInfo
	if info.ReleaseGroupPID != "" {
		if groups, err = l.lib.EntityByPIDs(ctx, read.EntityReleaseGroup, []model.PID{info.ReleaseGroupPID}); err != nil {
			return AlbumDetail{}, classify(err)
		}
	}
	out := AlbumDetail{
		PID:             apiPID(PrefixAlbum, info.PID),
		Title:           info.Name,
		SortKey:         info.SortKey,
		MBID:            info.MBID,
		Year:            info.Year,
		ReleaseGroupPID: entityAPIPID(PrefixReleaseGroup, info.ReleaseGroupPID),
		Barcode:         info.Barcode,
		Label:           info.Label,
		CatalogNumber:   info.CatalogNumber,
		Media:           info.Media,
		Country:         info.Country,
		ArtHash:         info.ArtHash,
		MayCurate:       mayCurate,
		MayFill:         mayCurate && l.Ingest.releases != nil && model.IsMBID(info.MBID),
	}
	if group := groups[info.ReleaseGroupPID]; group != nil {
		if out.ReleaseType, err = l.statedGroupType(ctx, group); err != nil {
			return AlbumDetail{}, err
		}
	}
	if artist := l.entityArtists(ctx, PrefixReleaseGroup, groups)[info.ReleaseGroupPID]; artist != nil {
		out.Artist, out.ArtistPID = artist.Name, apiPID(PrefixArtist, artist.PID)
		out.ArtistKey = identity.MatchKey(artist.Name)
		for _, name := range artist.Aliases {
			if key := identity.MatchKey(name); key != "" && key != out.ArtistKey && !slices.Contains(out.ArtistAliasKeys, key) {
				out.ArtistAliasKeys = append(out.ArtistAliasKeys, key)
			}
		}
	}
	// The catalog's counts are catalog-wide: EntityByPID takes no library
	// or content scope, so they describe the release rather than the
	// caller's reach. Handing them to a restricted caller would advertise
	// nine tracks on a screen that can open three, so they are answered
	// only where they are true. TrackCount below is the caller's own.
	if fullReach(uc) {
		out.ItemCount, out.TotalDurationMS = info.ItemCount, info.TotalDurationMS
	}
	tracks, err := l.albumTracks(ctx, uc, info.PID)
	if err != nil {
		return AlbumDetail{}, err
	}
	out.TrackCount, out.Genres = len(tracks), l.albumGenres(ctx, tracks)
	out.ArtSource = l.artSourceForRef(ctx, model.EntityRef{Type: model.ArtAlbum, PID: info.PID}, "")
	return out, nil
}

// The hardening pair every response carrying a picture from this origin
// sets, wherever it is served from.
//
// These bytes came from a host somebody named - a provider, a feed, a
// station, a file somebody uploaded - and they go out under a URL a
// browser can simply open. artMime already refuses to declare a type a
// browser executes; these two make that hold even if it stops holding.
// `nosniff` stops a browser deciding the body is really markup, and the
// policy neutralizes script and navigation for a document opened
// straight from the URL. Cheap, and exactly the layer that turns a
// future mistake in the type derivation from a stored-XSS hole into a
// broken image.
const (
	ArtNoSniff = "nosniff"
	ArtCSP     = "default-src 'none'; sandbox; style-src 'unsafe-inline'"
)

// The same pair for a relayed episode and a share's stream, whichever
// path serves it. A podcast host's bytes leave under this origin's URL,
// and the relay's type gate already refuses a page; these keep a
// browser from rendering one if the gate misses.
const (
	MediaNoSniff = "nosniff"
	MediaCSP     = "default-src 'none'; sandbox"
)

// artScriptable are the stored formats a browser opens as a document
// rather than paints. SVG is markup, and markup served from this origin
// is script running as the reader; a cover can reach the catalog under
// one, because a provider naming `image/svg+xml` is enough, so the byte
// endpoints answer with a type a browser downloads instead. Nothing
// WaxDeck draws with renders SVG, so no picture is lost.
var artScriptable = map[string]bool{"svg": true, "svg+xml": true}

// artMime names what the resolver actually handed back. Every format the
// catalog can hold spells its media type as `image/` plus the stored
// token - png, webp, gif, bmp and tiff, and every exotic it holds without
// decoding - so the derivation covers more than a table could be kept in
// step with: the resolver serves an unthumbnailable source unscaled,
// which after bmp and tiff became first-class means avif and heic, and
// claiming jpeg for those is a mislabel a client draws a broken image
// for.
//
// The token is normalized before it reaches a header. It is stored data,
// and a stored format ultimately came from a fetched picture's media type
// or a file's own tag; NormalizeFormat is idempotent on anything it
// produced, reads a whole media type as well as a bare token, and turns
// anything it cannot read into the empty answer below.
//
// No format at all is bytes nothing could name. The store refuses to
// hold one, so this is the unreachable case rather than the common one,
// and octet-stream is what it would mean - every client that draws
// artwork decodes from the bytes, so naming them honestly costs nothing.
func artMime(format string) string {
	f := waxart.NormalizeFormat(format)
	if f == "" || artScriptable[f] {
		return "application/octet-stream"
	}
	return "image/" + f
}

// Art resolves artwork: original when size is 0, square-fit thumbnail
// otherwise. Besides item PIDs it accepts album, artist, show and
// playlist PIDs, so search hits render artwork without a second
// identifier scheme, and each answers only what its own read would show
// the caller (artTarget).
func (l *Reads) Art(ctx context.Context, uc *UserCtx, apiPID, role string, size int) (ArtBlob, error) {
	art, ok := model.ParseArtRole(role)
	if !ok {
		return ArtBlob{}, errInvalid("unknown art role " + role)
	}
	ref, pl, album, err := l.artTarget(ctx, uc, apiPID)
	if err != nil {
		return ArtBlob{}, err
	}
	generated := false
	if pl != nil && art == model.ArtRoleFront {
		member, err := l.Playlists.readerPlaylistCover(ctx, uc, pl)
		if err != nil {
			return ArtBlob{}, err
		}
		if member != nil {
			ref, album, generated = *member, "", true
		}
	}
	blob, err := l.lib.ResolveArt(ctx, ref, art, size)
	if err != nil {
		if KindOf(err) == KindNotFound {
			return ArtBlob{}, errNotFound("no artwork for pid " + apiPID)
		}
		return ArtBlob{}, classify(err)
	}
	source := l.artSourceFor(ctx, ref, album, art, blobFront(blob), artSourceFromBlob(blob))
	if generated {
		// Drawn from the members for this reader, as the stored cover is
		// drawn from them for the owner: nobody chose it.
		source = ArtSourceDTO{
			Source: string(model.SourceGenerated), Level: string(model.ArtPlaylist), UpdatedAt: source.UpdatedAt,
		}
	}
	return ArtBlob{
		Bytes:      blob.Bytes,
		MimeType:   artMime(blob.Format),
		SourceHash: blob.SourceHash,
		Source:     source,
		Width:      blob.Width,
		Height:     blob.Height,
		Box:        blob.Box,
	}, nil
}

// The two art-source values a producer outside the catalog reports,
// taken from the catalog's own vocabulary so the two cannot drift.
// Radio is that producer: a picture the station announced in its own
// stream is its feed, and one a lookup supplied is enrichment.
const (
	artSourceFeed       = string(model.SourceFeed)
	artSourceEnrichment = string(model.SourceEnrichment)
)

// artSourceMark reads the provenance an art resolve carried. The picture
// came from one level of the fallback chain and that level's attachment is
// what a caller marks, so a derived album cover honestly reports the member
// track's answer rather than claiming the album made the choice.
//
// The two reads that answer this question - the byte resolve and the
// metadata-only one - carry the same values under different types, so each
// gets a one-line constructor over this shared body rather than a call site
// spelling the field list out.
func artSourceFromBlob(blob *model.ArtBlob) ArtSourceDTO {
	return artSourceMark(blob.Attribution, blob.Level, blob.Derived, blob.UpdatedAt)
}

func artSourceFromProvenance(prov *model.ArtProvenance) ArtSourceDTO {
	return artSourceMark(prov.Attribution, prov.Level, prov.Derived, prov.UpdatedAt)
}

func artSourceMark(attr model.Attribution, level model.ArtEntity, derived bool, updatedAt int64) ArtSourceDTO {
	out := ArtSourceDTO{
		Source:    string(attr.Source),
		Provider:  attr.Provider,
		SourceURL: attr.SourceURL,
		Level:     string(level),
		Derived:   derived,
	}
	if updatedAt != 0 {
		out.UpdatedAt = time.Unix(0, updatedAt).UTC()
	}
	return out
}

// artSourceForRef answers where an entity's front cover came from, for
// the detail reads that draw one. It resolves rather than reading the
// entity's own slots: an album normally owns no art row and shows a
// member track's cover, so the own-level read would leave almost every
// album header unmarked.
//
// The zero value is the honest answer for an entity with no cover at
// all, and for any failure below - a caption is not worth failing a
// detail read over.
//
// It walks the same chain a front-cover read walks and answers off the row
// alone, so a detail screen that draws a caption does not pay for the
// picture it is not going to show.
func (l *Reads) artSourceForRef(ctx context.Context, ref model.EntityRef, album model.PID) ArtSourceDTO {
	prov, err := l.lib.ArtProvenance(ctx, ref, model.ArtRoleFront)
	if err != nil || prov == nil {
		return ArtSourceDTO{}
	}
	return l.artSourceFor(ctx, ref, album, model.ArtRoleFront, provenanceFront(prov), artSourceFromProvenance(prov))
}

// artSourceFor is the provenance a caller may be shown for one resolved
// cover: what the blob carried, a front marked as frontMark marks it,
// minus a source URL that is somebody's credential.
//
// A feed cover's URL is minted from the feed document and lives on the
// feed's host, so for a credentialed show it carries the same token the
// feed URL does - the value showDTO withholds, opml skips, shares
// refuse, and classifyFeedErr keeps out of error text. Every other
// source's URL is a public provider address and is reported as fetched.
//
// It lives here, between the resolve and every DTO, rather than at the
// call sites: the leak this closes was four call sites wide, and a
// fifth would not know the rule either.
func (l *Reads) artSourceFor(ctx context.Context, ref model.EntityRef, album model.PID, role model.ArtRole, ans frontAnswer, out ArtSourceDTO) ArtSourceDTO {
	if role == model.ArtRoleFront {
		out = l.Ingest.frontMark(ctx, ref, album, ans, out)
	}
	return l.artSourceRedactor(ctx, ref)(out)
}

// artSourceRedactor is artSourceFor bound to one entity, with the show
// lookup taken at most once. The roles read applies the rule to every
// row it returns and an episode holds up to five, so the per-call form
// would pay for the same answer five times.
//
// A URL that survives the show rule still goes out reduced to scheme,
// host and path, for the reason redactedSourceURL gives: these reads
// answer everyone who can see the item, and what the catalog stored is
// verbatim.
func (l *Reads) artSourceRedactor(ctx context.Context, ref model.EntityRef) func(ArtSourceDTO) ArtSourceDTO {
	var public, checked bool
	return func(out ArtSourceDTO) ArtSourceDTO {
		if out.SourceURL == "" {
			return out
		}
		if out.Source == artSourceFeed {
			if !checked {
				public, checked = l.feedArtIsPublic(ctx, ref), true
			}
			if !public {
				out.SourceURL = ""
				return out
			}
		}
		out.SourceURL = redactedSourceURL(out.SourceURL)
		return out
	}
}

// feedArtIsPublic reports whether the show a feed-sourced cover came
// from is one whose addresses may be handed out. It fails closed: a ref
// whose show cannot be established withholds the URL, because a chain
// that grew a rung this rule has not been taught must not leak while it
// waits to be taught.
func (l *Reads) feedArtIsPublic(ctx context.Context, ref model.EntityRef) bool {
	show := ref.PID
	switch ref.Type {
	case model.ArtPodcast:
	case model.ArtEpisode:
		it, err := l.lib.Get(ctx, ref.PID)
		if err != nil || it == nil || it.PodcastPID == "" {
			return false
		}
		show = it.PodcastPID
	default:
		return false
	}
	pod, err := l.lib.Podcasts().Get(ctx, show)
	if err != nil || pod == nil {
		return false
	}
	return !l.Podcasts.showIsPrivate(ctx, pod)
}

// artRef resolves an art read/roles pid to its entity ref and an item's
// album; see artTarget.
func (l *Reads) artRef(ctx context.Context, uc *UserCtx, apiPID string) (model.EntityRef, model.PID, error) {
	ref, _, album, err := l.artTarget(ctx, uc, apiPID)
	return ref, album, err
}

// artTarget resolves an art pid to its entity ref behind the gate the
// entity's own read keeps, not-found when it fails: an item inside the
// caller's grants and content rules, an album or artist with a member
// the caller is offered, a show while the podcast library is granted,
// and a playlist of the caller's own or a shared one, which comes back
// too for the cover rule a reader of somebody else's follows. An item
// answers its album as well, for frontMark.
func (l *Reads) artTarget(ctx context.Context, uc *UserCtx, apiPID string) (model.EntityRef, *model.Playlist, model.PID, error) {
	prefix, pid, ok := parseAPIPID(apiPID)
	if !ok {
		return model.EntityRef{}, nil, "", errNotFound("no artwork for pid " + apiPID)
	}
	gate := func(ok bool, err error) error {
		if err != nil {
			return err
		}
		if !ok {
			return errNotFound("no artwork for pid " + apiPID)
		}
		return nil
	}
	// The entity's own miss is no artwork too, in whatever words its read
	// gave it.
	missing := func(err error) error {
		if KindOf(err) == KindNotFound {
			return errNotFound("no artwork for pid " + apiPID)
		}
		return err
	}
	switch {
	case prefix == PrefixAlbum:
		if err := gate(l.entityVisible(ctx, uc, PrefixAlbum, pid)); err != nil {
			return model.EntityRef{}, nil, "", err
		}
		return model.EntityRef{Type: model.ArtAlbum, PID: pid}, nil, "", nil
	case prefix == PrefixArtist:
		if err := gate(l.artistReached(ctx, uc, pid)); err != nil {
			return model.EntityRef{}, nil, "", err
		}
		return model.EntityRef{Type: model.ArtArtist, PID: pid}, nil, "", nil
	case prefix == PrefixPodcast:
		// A show is not a catalog item: it resolves to its own art level
		// (its feed image) behind what the show's detail answers.
		if err := gate(l.Podcasts.showReached(ctx, uc, pid)); err != nil {
			return model.EntityRef{}, nil, "", err
		}
		return model.EntityRef{Type: model.ArtPodcast, PID: pid}, nil, "", nil
	case prefix == PrefixPlaylist:
		pl, err := l.Playlists.resolvePlaylist(ctx, uc, apiPID)
		if err != nil {
			return model.EntityRef{}, nil, "", missing(err)
		}
		return model.EntityRef{Type: model.ArtPlaylist, PID: pl.PID}, pl, "", nil
	case itemPrefix(prefix):
		it, err := l.Grants.getVisibleItem(ctx, uc, apiPID)
		if err != nil {
			return model.EntityRef{}, nil, "", missing(err)
		}
		return it.ArtRef(), nil, it.AlbumPID, nil
	default:
		return model.EntityRef{}, nil, "", errNotFound("no artwork for pid " + apiPID)
	}
}

// ArtRoleInfoDTO is one artwork slot an entity holds at its own level,
// with where its image came from and whether it is pinned. An entry with
// Locked set and no Format is a pin with nothing behind it - a cleared
// and pinned cover, which is the state that used to be invisible.
//
// Locked is the effective pin on the slot: the entity's whole-artwork
// pin, which gates the front cover and enrichment's fills in every other
// role, or the role's own. RoleLocked is the slot's own pin alone, so
// the pair says which of the two set it - an auxiliary slot that is
// Locked and not RoleLocked is held by the whole-artwork pin, and
// releasing its own pin would open nothing. On the front the two pins
// are one field and the two values agree.
type ArtRoleInfoDTO struct {
	Role string
	// SourceHash is the version of the slot's picture, empty for a pin
	// with nothing behind it.
	SourceHash string
	Format     string
	Width      int
	Height     int
	Source     string
	Provider   string
	SourceURL  string
	UpdatedAt  time.Time
	Locked     bool
	RoleLocked bool
}

// ArtRolesDTO is an entity's own artwork slots plus the provenance of
// the cover a front-cover read would answer with, which is the inherited
// one when the entity holds none of its own.
type ArtRolesDTO struct {
	Roles     []ArtRoleInfoDTO
	ArtSource ArtSourceDTO
	// ArtHash is the version of the cover a front-cover read answers,
	// empty for none.
	ArtHash string
}

// ItemArtRoles lists the artwork slots an entity holds at its own level
// (not inherited from the album/artist chain), the own-versus-inherited
// signal the front-cover read cannot give. Accepts the PIDs Art does,
// behind the same gate.
func (l *Reads) ItemArtRoles(ctx context.Context, uc *UserCtx, apiPID string) (ArtRolesDTO, error) {
	ref, album, err := l.artRef(ctx, uc, apiPID)
	if err != nil {
		return ArtRolesDTO{}, err
	}
	infos, err := l.lib.ArtRoles(ctx, ref)
	if err != nil {
		if KindOf(err) == KindNotFound {
			return ArtRolesDTO{}, errNotFound("no artwork for pid " + apiPID)
		}
		return ArtRolesDTO{}, classify(err)
	}
	hashes, err := l.artHashes(ctx, []model.EntityRef{ref})
	if err != nil {
		return ArtRolesDTO{}, err
	}
	out := ArtRolesDTO{
		Roles:     make([]ArtRoleInfoDTO, 0, len(infos)),
		ArtSource: l.artSourceForRef(ctx, ref, album),
		ArtHash:   hashes[ref],
	}
	// Every row through the same rule the envelope's mark goes through.
	// These are the call sites artSourceFor's comment warned would not
	// know it: they read the slot's own attribution rather than a
	// resolve's, so a private show's cover handed out its credentialed
	// URL here while the mark beside it withheld the same value.
	redact := l.artSourceRedactor(ctx, ref)
	for _, i := range infos {
		mark := ArtSourceDTO{Source: string(i.Source), Provider: i.Provider, SourceURL: i.SourceURL}
		if i.Role == model.ArtRoleFront {
			// A slot is the entity's own, so it answers at the entity's level.
			mark.Level = string(ref.Type)
			mark = l.Ingest.frontMark(ctx, ref, album, frontAnswer{hash: i.SourceHash, placeholder: i.Placeholder}, mark)
		}
		mark = redact(mark)
		role := ArtRoleInfoDTO{
			Role:       string(i.Role),
			SourceHash: i.SourceHash,
			Format:     i.Format,
			Width:      i.Width,
			Height:     i.Height,
			Source:     mark.Source,
			Provider:   mark.Provider,
			SourceURL:  mark.SourceURL,
			Locked:     i.Locked,
			RoleLocked: i.RoleLocked,
		}
		if i.UpdatedAt != 0 {
			role.UpdatedAt = time.Unix(0, i.UpdatedAt).UTC()
		}
		out.Roles = append(out.Roles, role)
	}
	return out, nil
}

// ItemLyrics returns the item's lyrics; not-found when it has none.
func (l *Reads) ItemLyrics(ctx context.Context, uc *UserCtx, apiItemPID string) (Lyrics, error) {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiItemPID)
	if err != nil {
		if KindOf(err) == KindNotFound {
			return Lyrics{}, errNotFound("no lyrics for pid " + apiItemPID)
		}
		return Lyrics{}, err
	}
	ly, err := l.lib.Lyrics(ctx, it.PID)
	if err != nil {
		if KindOf(err) == KindNotFound {
			return Lyrics{}, errNotFound("no lyrics for pid " + apiItemPID)
		}
		return Lyrics{}, classify(err)
	}
	out := Lyrics{PID: apiItemPID, Source: string(ly.Source), Provider: ly.Provider, Unsynced: ly.Unsynced}
	for _, line := range ly.Synced {
		out.Synced = append(out.Synced, SyncedLine{TimeMS: line.TimeMS, Text: line.Text})
	}
	return out, nil
}
