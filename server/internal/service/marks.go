package service

import (
	"context"
	"time"

	"github.com/colespringer/waxbin/model"
)

// The calling user's stars, ratings and play record, read in batches for
// the compatibility surfaces, which annotate whole responses with them.
// None of these reads checks visibility: the pids come from a response
// already scoped to the caller, and every answer is the caller's own
// state.

// ItemMark is the caller's star, rating and play record for one item,
// and its resume position.
type ItemMark struct {
	StarredAt    time.Time // zero when not starred
	Rating       *int      // 0..100; nil when unrated
	PlayCount    int
	LastPlayedAt time.Time // zero when never played
	PositionMS   int64     // zero for a finished item, which has no resume point
}

// EntityMark is the caller's star and rating for one artist or album.
type EntityMark struct {
	StarredAt time.Time // zero when not starred
	Rating    *int      // 0..100; nil when unrated
}

// ItemMarks reads the caller's marks for the items, keyed by API pid, in
// one catalog batch. Untouched items and malformed pids are absent.
func (l *Reads) ItemMarks(ctx context.Context, uc *UserCtx, apiItemPIDs []string) (map[string]ItemMark, error) {
	back := make(map[model.PID]string, len(apiItemPIDs))
	pids := make([]model.PID, 0, len(apiItemPIDs))
	for _, api := range apiItemPIDs {
		prefix, pid, ok := parseAPIPID(api)
		if !ok || !itemPrefix(prefix) {
			continue
		}
		if _, dup := back[pid]; dup {
			continue
		}
		back[pid] = api
		pids = append(pids, pid)
	}
	out := make(map[string]ItemMark, len(pids))
	if len(pids) == 0 {
		return out, nil
	}
	states, err := l.lib.PlayStatesForItems(ctx, pids)
	if err != nil {
		return nil, classify(err)
	}
	user := model.PID(uc.CatalogPID)
	for pid, rows := range states {
		st := userPlayState(rows, user)
		if st == nil {
			continue
		}
		m := ItemMark{PlayCount: st.PlayCount}
		if !st.Finished {
			m.PositionMS = st.PositionMS
		}
		if st.Starred {
			m.StarredAt = markStarredAt(st.StarredAt, st.StarredChangedAt, st.UpdatedAt)
		}
		if st.HasRating {
			r := st.Rating
			m.Rating = &r
		}
		if st.LastPlayedAt > 0 {
			m.LastPlayedAt = time.Unix(0, st.LastPlayedAt).UTC()
		}
		if m == (ItemMark{}) {
			continue
		}
		out[back[pid]] = m
	}
	return out, nil
}

// markStarredAt is when a star was set: its own stamp, else the last
// change that could have set it.
func markStarredAt(stamps ...int64) time.Time {
	for _, ns := range stamps {
		if ns > 0 {
			return time.Unix(0, ns).UTC()
		}
	}
	return time.Time{}
}

// entityWant is one artist or album a marks read was asked about.
type entityWant struct {
	kind model.MergeEntity
	pid  model.PID
	api  string
}

// entityWants parses the artist and album pids out of apiEntityPIDs,
// each once; anything else is not an entity with marks and is skipped.
func entityWants(apiEntityPIDs []string) []entityWant {
	seen := make(map[model.PID]bool, len(apiEntityPIDs))
	out := make([]entityWant, 0, len(apiEntityPIDs))
	for _, api := range apiEntityPIDs {
		prefix, pid, ok := parseAPIPID(api)
		if !ok || seen[pid] {
			continue
		}
		kind, ok := mergeEntityForPrefix(prefix)
		if !ok {
			continue
		}
		seen[pid] = true
		out = append(out, entityWant{kind, pid, api})
	}
	return out
}

// entityStates reads one list of the caller's artist or album states for
// each kind wants names, keyed by entity pid: one read per kind.
func (l *Reads) entityStates(ctx context.Context, uc *UserCtx, wants []entityWant,
	list func(context.Context, model.PID, model.MergeEntity) ([]model.EntityPlayState, error)) (map[model.PID]model.EntityPlayState, error) {
	kinds := map[model.MergeEntity]bool{}
	for _, w := range wants {
		kinds[w.kind] = true
	}
	out := map[model.PID]model.EntityPlayState{}
	for kind := range kinds {
		states, err := list(ctx, model.PID(uc.CatalogPID), kind)
		if err != nil {
			return nil, classify(err)
		}
		for _, st := range states {
			out[st.EntityPID] = st
		}
	}
	return out, nil
}

// EntityMarks reads the caller's stars and ratings for the artists and
// albums named, keyed by API pid: one starred and one rated list read per
// kind, however many are named. Entities with neither are absent, as are
// pids that name no artist or album. A rating read that fails still
// answers the stars, beside the error.
func (l *Reads) EntityMarks(ctx context.Context, uc *UserCtx, apiEntityPIDs []string) (map[string]EntityMark, error) {
	wants := entityWants(apiEntityPIDs)
	out := make(map[string]EntityMark, len(wants))
	if len(wants) == 0 {
		return out, nil
	}
	starred, err := l.entityStates(ctx, uc, wants, l.lib.StarredEntities)
	if err != nil {
		return nil, err
	}
	for _, w := range wants {
		if st, ok := starred[w.pid]; ok && st.Starred {
			out[w.api] = EntityMark{StarredAt: markStarredAt(st.StarredAt, st.StarredChangedAt, st.UpdatedAt)}
		}
	}
	rated, err := l.entityStates(ctx, uc, wants, l.lib.RatedEntities)
	if err != nil {
		return out, err
	}
	for _, w := range wants {
		if st, ok := rated[w.pid]; ok {
			m := out[w.api]
			m.Rating = stateRating(&st)
			out[w.api] = m
		}
	}
	return out, nil
}

// StarredAlbumMarks lists the caller's starred albums by API pid, in the
// catalog's starred order, each with its marks: one read, which carries
// the ratings too. No visibility check, as the header says; the caller
// shows only the ones its own scoped view holds.
func (l *Reads) StarredAlbumMarks(ctx context.Context, uc *UserCtx) ([]string, map[string]EntityMark, error) {
	return l.albumMarks(ctx, uc, l.lib.StarredEntities)
}

// RatedAlbumMarks is StarredAlbumMarks for the caller's rated albums,
// highest rating first, then the most recently rated.
func (l *Reads) RatedAlbumMarks(ctx context.Context, uc *UserCtx) ([]string, map[string]EntityMark, error) {
	return l.albumMarks(ctx, uc, l.lib.RatedEntities)
}

// albumMarks lists one of the caller's album lists by API pid, in its
// order, each with its marks.
func (l *Reads) albumMarks(ctx context.Context, uc *UserCtx,
	list func(context.Context, model.PID, model.MergeEntity) ([]model.EntityPlayState, error)) ([]string, map[string]EntityMark, error) {
	states, err := list(ctx, model.PID(uc.CatalogPID), model.MergeAlbum)
	if err != nil {
		return nil, nil, classify(err)
	}
	order := make([]string, 0, len(states))
	marks := make(map[string]EntityMark, len(states))
	for i := range states {
		st := &states[i]
		api := apiPID(PrefixAlbum, st.EntityPID)
		order = append(order, api)
		m := EntityMark{Rating: stateRating(st)}
		if st.Starred {
			m.StarredAt = markStarredAt(st.StarredAt, st.StarredChangedAt, st.UpdatedAt)
		}
		marks[api] = m
	}
	return order, marks, nil
}

// stateRating is a state's rating, nil when unrated or there is no state.
func stateRating(st *model.EntityPlayState) *int {
	if st == nil || !st.HasRating {
		return nil
	}
	r := st.Rating
	return &r
}
