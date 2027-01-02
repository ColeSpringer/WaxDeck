package service

import (
	"context"
	"fmt"
	"slices"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"
)

// TagsOwedDTO is what the files behind one pid owe the catalog, sorted, and
// whether one of them is without a value that no key tells of.
type TagsOwedDTO struct {
	PID       string
	Keys      []string
	Unwritten bool
}

// TagsOwed reads what the files of each item owe, and those of everything on
// each album or release group or crediting each artist. A pid nothing the
// caller can see is behind is left out.
func (l *Editor) TagsOwed(ctx context.Context, uc *UserCtx, apiPIDs []string) ([]TagsOwedDTO, error) {
	if len(apiPIDs) == 0 {
		return nil, errInvalid("at least one pid is required")
	}
	if len(apiPIDs) > maxItemLookup {
		return nil, errInvalid(fmt.Sprintf("at most %d pids", maxItemLookup))
	}
	out := make([]TagsOwedDTO, 0, len(apiPIDs))
	var behind *filesBehind
	for _, api := range apiPIDs {
		prefix, pid, ok := parseAPIPID(api)
		if !ok {
			return nil, errInvalid("not a pid: " + api)
		}
		var drift writeDrift
		where, err := l.membersNode(ctx, prefix, pid)
		if err != nil {
			return nil, err
		}
		if where != nil {
			if behind == nil {
				var err error
				if behind, err = l.filesBehind(ctx); err != nil {
					return nil, err
				}
			}
			var any bool
			var err error
			if drift, any, err = l.membersDrift(ctx, uc, where, behind); err != nil {
				return nil, err
			} else if !any {
				continue
			}
		} else {
			it, err := l.Grants.getVisibleItem(ctx, uc, api)
			if KindOf(err) == KindNotFound {
				continue
			} else if err != nil {
				return nil, err
			}
			if drift, err = l.Ingest.itemWriteDrift(ctx, it); err != nil {
				return nil, err
			}
		}
		slices.Sort(drift.owed)
		out = append(out, TagsOwedDTO{PID: api, Keys: drift.owed, Unwritten: drift.untold})
	}
	return out, nil
}

// membersNode selects what an entity's values are written to: the tracks of an
// album or a release group, and everything that credits an artist. It is nil for
// any other pid.
func (l *Editor) membersNode(ctx context.Context, prefix string, pid model.PID) (query.Node, error) {
	is := func(field string, value string) query.Node {
		return query.Cond{Field: field, Op: query.OpIs, Value: value}
	}
	switch prefix {
	case PrefixAlbum:
		return is("album_pid", string(pid)), nil
	case PrefixReleaseGroup:
		return is("release_group_pid", string(pid)), nil
	case PrefixArtist:
		var roles []query.Node
		for _, f := range []string{"artist_pid", "album_artist_pid", "credit_artist_pid", "author_pid", "narrator_pid"} {
			roles = append(roles, is(f, string(pid)))
		}
		// Who wrote or made a song is found by name alone. A book's translators and
		// editors are in no file.
		info, err := l.lib.EntityByPID(ctx, read.EntityArtist, pid)
		if err = classify(err); err != nil && KindOf(err) != KindNotFound {
			return nil, err
		} else if err == nil {
			for _, r := range model.CrewRoles() {
				roles = append(roles, is(string(r), info.Name))
			}
		}
		return query.Or{Nodes: roles}, nil
	}
	return nil, nil
}

// filesBehind is the files and items the catalog has on record as lagging it, so
// that only those of an artist's thousands are read one by one.
type filesBehind struct{ files, items map[model.PID]bool }

func (l *Editor) filesBehind(ctx context.Context) (*filesBehind, error) {
	out := &filesBehind{files: map[model.PID]bool{}, items: map[model.PID]bool{}}
	for _, code := range []model.DiagnosticCode{model.DiagTagWriteOwed, model.DiagTagWriteUnsynced, model.DiagTagWriteLost} {
		rows, err := l.lib.FileDiagnostics(ctx, model.DiagnosticFilter{Code: code})
		if err != nil {
			return nil, classify(err)
		}
		for _, r := range rows {
			out.files[r.FilePID] = true
			if r.ItemPID != "" {
				out.items[r.ItemPID] = true
			}
		}
	}
	return out, nil
}

// membersDrift joins what the files of the items where selects owe, and reports
// whether the caller can see any of them.
func (l *Editor) membersDrift(ctx context.Context, uc *UserCtx, where query.Node, behind *filesBehind) (drift writeDrift, any bool, err error) {
	q := l.Grants.scopedTo(ctx, uc, visibleItems().WhereNode(where)).Build()
	for cursor := read.Cursor(""); ; {
		page, err := l.lib.QueryPage(ctx, q, cursor, 200, false, "")
		if err != nil {
			return writeDrift{}, false, classify(err)
		}
		for _, it := range page.Items {
			any = true
			if !behind.files[it.FilePID] && !behind.items[it.PID] {
				continue
			}
			d, err := l.Ingest.itemWriteDrift(ctx, it)
			if err != nil {
				return writeDrift{}, false, err
			}
			drift.add(d)
		}
		if !page.HasMore {
			return drift, any, nil
		}
		cursor = page.Next
	}
}
