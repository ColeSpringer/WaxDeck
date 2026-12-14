package service

// Entity folds: the names a merge, or an entity rename that locks, folded
// into an entity, so a file still spelled that way files under it. They
// are listed for administrators and released by key, all or none.

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// maxUnfoldKeys is the most fold keys one unfold names, as the API
// bounds them.
const maxUnfoldKeys = 100

// foldTypes are the mergeable entity types in the order the listing
// pages them, which is their API spelling's.
var foldTypes = []model.MergeEntity{
	model.MergeAlbum, model.MergeArtist, model.MergeGenre, model.MergeReleaseGroup, model.MergeSeries,
}

// EntityFoldDTO is one name folded into an entity. EntityType is spelled
// as the duplicates listing spells it, Key is the catalog's own (the
// handle an unfold takes), Spelling the name the key was read from, and
// EntityPID the form the app opens. Facet, Folder and Library are what
// tell apart folds that spell alike: a genre's facet, an album's folder
// within the library holding it, as it was at the fold.
type EntityFoldDTO struct {
	EntityType string
	Key        string
	Spelling   string
	Facet      string
	Folder     string
	Library    string
	EntityPID  string
	EntityName string
	CreatedAt  time.Time
}

// foldReader reads one type's folds, by key.
type foldReader func(context.Context, model.MergeEntity) ([]model.EntityFold, error)

// ListEntityFolds pages every type's folds, by type, then key. A
// non-positive limit lists them all. Administrators only.
func (l *Reads) ListEntityFolds(ctx context.Context, uc *UserCtx, cursor string, limit int) ([]EntityFoldDTO, string, error) {
	if !uc.Admin {
		return nil, "", &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	return foldsPage(ctx, l.allEntityFolds, l.libraryNames, cursor, limit)
}

// libraryNames names every library by its pid.
func (l *Reads) libraryNames(ctx context.Context) (map[model.PID]string, error) {
	libs, err := l.lib.Libraries(ctx)
	if err != nil {
		return nil, classify(err)
	}
	names := make(map[model.PID]string, len(libs))
	for _, lib := range libs {
		names[lib.PID] = l.Roots.libraryInfo(lib).Name
	}
	return names, nil
}

// allEntityFolds reads every fold of a type, draining the catalog's pages.
func (l *Reads) allEntityFolds(ctx context.Context, et model.MergeEntity) ([]model.EntityFold, error) {
	var all []model.EntityFold
	after := ""
	for {
		p, err := l.lib.EntityFolds(ctx, et, after, 0)
		if err != nil {
			return nil, err
		}
		all = append(all, p.Folds...)
		if !p.HasMore {
			return all, nil
		}
		after = p.Next
	}
}

// foldsPage pages the folds read reads, naming the library of each that
// has a folder with names, read once a page and only when one does.
func foldsPage(ctx context.Context, read foldReader, names func(context.Context) (map[model.PID]string, error),
	cursor string, limit int) ([]EntityFoldDTO, string, error) {
	page, next, err := foldsAfter(ctx, read, cursor, limit)
	if err != nil {
		return nil, "", err
	}
	var libraries map[model.PID]string
	for _, f := range page {
		if f.Folder != "" && names != nil {
			if libraries, err = names(ctx); err != nil {
				return nil, "", err
			}
			break
		}
	}
	out := make([]EntityFoldDTO, 0, len(page))
	for _, f := range page {
		out = append(out, foldDTO(f, libraries))
	}
	return out, next, nil
}

// foldsAfter reads the page after cursor, reading a type only while the
// page has room. A page that fills at the end of a type ends there, its
// cursor naming the next type, so the page after it can be empty.
func foldsAfter(ctx context.Context, read foldReader, cursor string, limit int) ([]model.EntityFold, string, error) {
	afterType, afterKey, ok := decodeFoldCursor(cursor)
	if !ok {
		return nil, "", errInvalid("bad cursor")
	}
	var page []model.EntityFold
	for i, et := range foldTypes {
		entityType := foldEntityType(et)
		if entityType < afterType {
			continue
		}
		folds, err := read(ctx, et)
		if err != nil {
			return nil, "", classify(err)
		}
		for _, f := range folds {
			if entityType == afterType && f.Key <= afterKey {
				continue
			}
			if limit > 0 && len(page) == limit {
				last := page[len(page)-1]
				return page, encodeFoldCursor(foldEntityType(last.EntityType), last.Key), nil
			}
			page = append(page, f)
		}
		if limit > 0 && len(page) == limit && i+1 < len(foldTypes) {
			return page, encodeFoldCursor(foldEntityType(foldTypes[i+1]), ""), nil
		}
	}
	return page, "", nil
}

// UnfoldEntities forgets folds of one entity type, all of them or none
// (a key no fold holds is not found, naming it), in a job that reads
// again the files the folds kept, so each files under the name it
// states. The job takes the library's files: it is refused as busy while
// another job holds them. Administrators only.
func (l *Reads) UnfoldEntities(ctx context.Context, uc *UserCtx, entityType string, keys []string) (Job, error) {
	if !uc.Admin {
		return Job{}, &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	et, ok := mergeEntityForType(entityType)
	if !ok {
		return Job{}, errInvalid("unknown entity type " + entityType)
	}
	if len(keys) == 0 || len(keys) > maxUnfoldKeys {
		return Job{}, errInvalid("an unfold names 1 to 100 keys")
	}
	release := l.Roots.holdWatcher()
	pid, err := l.Jobs.startCancelable(l.procCtx, wdb.JobOrigin{UserID: uc.ID}, func(ctx context.Context) (model.PID, error) {
		return l.lib.StartUnfold(ctx, et, keys, waxbin.UnfoldOptions{ReResolve: true})
	})
	release()
	if err != nil {
		return Job{}, classifyMutation(err)
	}
	l.Audit.Record(ctx, uc, "entity.unfold", AuditTarget{Kind: entityType}, map[string]any{"keys": keys})
	return l.Jobs.Status(ctx, apiPID(PrefixJob, pid))
}

func foldDTO(f model.EntityFold, libraries map[model.PID]string) EntityFoldDTO {
	out := EntityFoldDTO{
		EntityType: foldEntityType(f.EntityType), Key: f.Key, Spelling: f.Name, Facet: foldFacet(f.EntityType, f.Key),
		EntityPID: foldEntityPID(f.EntityType, f.EntityPID), EntityName: f.EntityName,
	}
	if f.Folder != "" {
		out.Folder, out.Library = filepath.ToSlash(f.Folder), libraries[f.LibraryPID]
	}
	if f.CreatedAt > 0 {
		out.CreatedAt = time.Unix(0, f.CreatedAt).UTC()
	}
	return out
}

// foldEntityType is an entity type in the API's spelling.
func foldEntityType(et model.MergeEntity) string {
	return strings.ReplaceAll(string(et), "_", "-")
}

// foldEntityPID is the pid of the entity a fold names, in the form the
// app opens it by: a genre has no prefix, and its listing takes it bare.
func foldEntityPID(et model.MergeEntity, pid model.PID) string {
	switch et {
	case model.MergeArtist:
		return apiPID(PrefixArtist, pid)
	case model.MergeAlbum:
		return apiPID(PrefixAlbum, pid)
	case model.MergeReleaseGroup:
		return apiPID(PrefixReleaseGroup, pid)
	case model.MergeSeries:
		return apiPID(PrefixSeries, pid)
	default:
		return string(pid)
	}
}

// foldFacet is a genre fold's facet, its key's prefix ("genre:hip hop");
// no other type has one.
func foldFacet(et model.MergeEntity, key string) string {
	if et != model.MergeGenre {
		return ""
	}
	if facet, _, ok := strings.Cut(key, ":"); ok {
		return facet
	}
	return ""
}

// A fold cursor is the type and key the next page starts after; an empty
// key starts at the type's first fold.
func encodeFoldCursor(entityType, key string) string {
	return encodeOpaqueCursor("f1|" + entityType + "|" + key)
}

// decodeFoldCursor answers where the page after cursor starts; an empty
// cursor starts at the first fold.
func decodeFoldCursor(cursor string) (entityType, key string, ok bool) {
	if cursor == "" {
		return "", "", true
	}
	raw, ok := decodeOpaqueCursor(cursor)
	if !ok {
		return "", "", false
	}
	parts := strings.SplitN(raw, "|", 3)
	if len(parts) != 3 || parts[0] != "f1" {
		return "", "", false
	}
	if _, known := mergeEntityForType(parts[1]); !known {
		return "", "", false
	}
	return parts[1], parts[2], true
}
