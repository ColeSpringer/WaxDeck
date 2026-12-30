package service

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"

	"github.com/colespringer/waxdeck/server/internal/genre"
)

// An album's genres are those of its tracks, counted. Nothing stores them on
// the album, where a copy would drift from the tracks: editing them adds
// genres to the tracks and takes genres off, by name.

const genreField = "genre"

// maxGenresNamed bounds the names on each side of a genre change.
const maxGenresNamed = 100

// EditAlbumGenres adds genres to the tracks of an album the caller sees, those
// the album's own read counts, and takes genres off them.
func (l *Editor) EditAlbumGenres(ctx context.Context, uc *UserCtx, apiAlbumPID string, change GenreChange, p MetadataEditParams) (BulkEditOutcomeDTO, error) {
	info, err := l.Reads.albumInfo(ctx, uc, apiAlbumPID)
	if err != nil {
		return BulkEditOutcomeDTO{}, err
	}
	if len(change.Add) == 0 && len(change.Remove) == 0 {
		return BulkEditOutcomeDTO{}, errInvalid("name a genre to add or to remove")
	}
	tracks, err := l.Reads.albumTracks(ctx, uc, info.PID)
	if err != nil {
		return BulkEditOutcomeDTO{}, err
	}
	return l.bulkEdit(ctx, tracks, func(pid model.PID) string { return apiPID(PrefixTrack, pid) },
		BulkEditParams{Genres: change, WriteBack: p.WriteBack, Force: p.Force}, model.LockOf(p.Lock))
}

// spellGenres is fields with its genres under the vocabulary's names, as the
// clean-up writes them: it passes over a genre an edit has locked, and one
// left as "Rap" would stand beside "Hip Hop" for good.
func (l *Editor) spellGenres(ctx context.Context, fields map[string]string) (map[string]string, error) {
	if genre.Split(fields[genreField]) == nil {
		return fields, nil
	}
	norm, err := l.Reads.genreNormalizer(ctx)
	if err != nil {
		return nil, err
	}
	fields = maps.Clone(fields)
	fields[genreField], _ = norm.NormalizeScalar(fields[genreField])
	return fields, nil
}

// genreChange is what a bulk edit makes of an item's genres, and whether it
// changes them; nil where it names none.
func (l *Editor) genreChange(ctx context.Context, p BulkEditParams) (func(scalar string) (string, bool), error) {
	add, remove := p.Genres.Add, p.Genres.Remove
	if len(add) == 0 && len(remove) == 0 {
		return nil, nil
	}
	if _, ok := p.Fields[genreField]; ok {
		return nil, errInvalid("genres changes the genres each item has and fields.genre replaces them: send one of the two")
	}
	if len(add) > maxGenresNamed || len(remove) > maxGenresNamed {
		return nil, errInvalid("at most 100 genres to add and 100 to remove")
	}
	norm, err := l.Reads.genreNormalizer(ctx)
	if err != nil {
		return nil, err
	}
	off := map[string]bool{}
	for i, names := range [][]string{remove, add} {
		for _, raw := range names {
			split := genre.Split(raw)
			if len(split) == 0 {
				return nil, errInvalid("a genre needs a name")
			}
			for _, name := range split {
				switch key := norm.Key(name); {
				case i == 0:
					off[key] = true
				case off[key]:
					return nil, errInvalid(name + " is to be both added and removed")
				}
			}
		}
	}
	return func(scalar string) (string, bool) { return norm.Change(scalar, add, remove) }, nil
}

// albumTracks reads the tracks of an album the caller sees, in album order.
func (l *Reads) albumTracks(ctx context.Context, uc *UserCtx, album model.PID) ([]*model.ItemView, error) {
	// No condition on the kind: it would keep the catalog off its album index.
	items, err := l.lib.Query(ctx, l.facetScopeBuilder(ctx, uc).Where("album_pid", query.OpIs, string(album)).Build(), "")
	if err != nil {
		return nil, classify(err)
	}
	items = slices.DeleteFunc(items, func(it *model.ItemView) bool { return it.Kind != model.KindTrack })
	slices.SortStableFunc(items, func(a, b *model.ItemView) int {
		return cmp.Or(cmp.Compare(a.DiscNo, b.DiscNo), cmp.Compare(a.TrackNo, b.TrackNo), strings.Compare(a.Title, b.Title))
	})
	return items, nil
}

// albumGenres counts the genres of an album's tracks under the vocabulary's
// names, most-held first and the earliest of a tie ahead.
func (l *Reads) albumGenres(ctx context.Context, tracks []*model.ItemView) []AlbumGenre {
	norm, err := l.genreNormalizer(ctx)
	if err != nil {
		l.log.Warn("album genres: genre vocabulary unavailable; showing stored names", "err", err)
		noteDegraded(ctx)
	}
	var out []AlbumGenre
	at := map[string]int{}
	for _, it := range tracks {
		counted := map[string]bool{}
		for _, name := range genre.Split(it.Genre) {
			label := canonicalGenreLabel(norm, name)
			key := genre.Fold(label)
			if counted[key] {
				continue
			}
			counted[key] = true
			i, known := at[key]
			if !known {
				i = len(out)
				at[key] = i
				out = append(out, AlbumGenre{Name: label})
			}
			out[i].TrackCount++
		}
	}
	slices.SortStableFunc(out, func(a, b AlbumGenre) int { return cmp.Compare(b.TrackCount, a.TrackCount) })
	return out
}
