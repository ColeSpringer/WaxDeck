package service

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/waxerr"
)

// lockedByPerson reports whether a lock is a person's, by whom WaxBin has as its
// holder. An approval locks what it writes against scans and the nightly pass, and
// a person's edit passes that lock. Every other one holds against it.
func lockedByPerson(locked bool, holder model.ProvenanceSource) bool {
	return locked && holder != model.SourceEnrichment
}

// handLocks reads the fields a person holds locked on each of items, each
// under every name its lock goes by.
func (c *core) handLocks(ctx context.Context, items []model.PID) (map[model.PID]map[string]bool, error) {
	out := make(map[model.PID]map[string]bool, len(items))
	for _, pid := range items {
		prov, err := c.lib.Provenance(ctx, pid)
		if err != nil {
			return nil, classify(err)
		}
		out[pid] = locksByHand(prov)
	}
	return out, nil
}

// locksByHand picks from an item's provenance the fields a person holds
// locked.
func locksByHand(prov []model.FieldProvenance) map[string]bool {
	held := map[string]bool{}
	for _, p := range prov {
		if !lockedByPerson(p.Locked, p.LockSource) {
			continue
		}
		for _, n := range lockNames(p.Field) {
			held[n] = true
		}
	}
	return held
}

// heldByHand answers which of an item's fields a person holds locked. A
// field is named as the lock endpoint names it, a tag's key in its
// canonical form.
func (c *core) heldByHand(ctx context.Context, item model.PID, fields ...string) ([]string, error) {
	held, err := c.handLocks(ctx, []model.PID{item})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(fields), func(f string) bool { return !held[item][f] }), nil
}

// entityHeldByHand answers which of an entity's fields a person holds
// locked.
func (c *core) entityHeldByHand(ctx context.Context, et model.MergeEntity, pid model.PID, fields ...string) ([]string, error) {
	rows, err := c.lib.EntityCuration(ctx, et, pid)
	if err != nil {
		return nil, classify(err)
	}
	return slices.DeleteFunc(slices.Clone(fields), func(f string) bool {
		return !slices.ContainsFunc(rows, func(r model.EntityCuration) bool {
			return r.Field == f && lockedByPerson(r.Locked, r.LockSource)
		})
	}), nil
}

// lockNames is every name the lock on a field goes by: a credit whose
// people fill a field of its own name shares that field's lock, and a date
// its year's.
func lockNames(field string) []string {
	if field == "year" || field == "date" {
		return []string{"year", "date"}
	}
	name, credit := model.CutCreditPrefix(field)
	if !credit {
		name = field
	}
	role := model.ContributorRole(name)
	if !role.Valid() || !model.IsMetadataField(name) {
		return []string{field}
	}
	return []string{name, model.CreditField(role)}
}

// pastProviderLocks runs a person's write, and runs it again with force
// where a lock refused it that no person holds. held answers the refusal
// where one does.
func pastProviderLocks(force bool, write func(force bool) error, held func() error) error {
	err := write(force)
	if force || !waxerr.Is(err, waxerr.CodeLocked) {
		return err
	}
	if err := held(); err != nil {
		return err
	}
	return write(true)
}

// refuseHeld refuses a write of an item's fields over one a person holds.
func (l *Editor) refuseHeld(ctx context.Context, item model.PID, fields ...string) error {
	held, err := l.heldByHand(ctx, item, fields...)
	if err != nil || len(held) == 0 {
		return err
	}
	return lockRefusal(held[0])
}

// lockRefusal is WaxBin's own refusal of a write over a locked field.
func lockRefusal(field string) error {
	msg := "field is locked (use force to override): " + field
	if role, ok := model.CutCreditPrefix(field); ok {
		msg = "credit role is locked (use force to override): " + role
	} else if key, ok := model.CutTagPrefix(field); ok {
		msg = "tag " + key + " is locked (use force to override)"
	}
	return waxerr.New(waxerr.CodeLocked, "service.lockRefusal", msg)
}

// refuseHeldRename refuses a rename of an entity over a member field it
// would write that a person holds. refusal is what WaxBin said: a locked
// credit in a role no field shares stands as said, since no approval locks
// one. WaxBin checks those first, so a refusal over a field means none is.
func (l *Editor) refuseHeldRename(ctx context.Context, et model.MergeEntity, pid model.PID, fields []string, refusal error) error {
	is := func(field string) query.Node { return query.Cond{Field: field, Op: query.OpIs, Value: string(pid)} }
	members := func(where query.Node) ([]*model.ItemView, error) {
		items, err := l.lib.Query(ctx, query.New(query.EntityItems).WhereNode(where).Build(), "")
		return items, classify(err)
	}
	written := map[model.PID][]string{}
	add := func(items []*model.ItemView, fields func(*model.ItemView) []string) {
		for _, it := range items {
			written[it.PID] = append(written[it.PID], fields(it)...)
		}
	}
	switch et {
	case model.MergeArtist:
		if !strings.HasPrefix(waxDetail(refusal), "field is locked") {
			return refusal
		}
		named, err := members(query.Or{Nodes: []query.Node{is("artist_pid"), is("credit_artist_pid")}})
		if err != nil {
			return err
		}
		add(named, func(*model.ItemView) []string { return []string{"artist"} })
		// A blank album artist follows the artist and is not written.
		filed, err := members(is("album_artist_pid"))
		if err != nil {
			return err
		}
		add(filed, func(it *model.ItemView) []string {
			if it.Kind == model.KindTrack && it.AlbumArtist != "" {
				return []string{"album_artist"}
			}
			return nil
		})
	default:
		field := "album_pid"
		if et == model.MergeReleaseGroup {
			field = "release_group_pid"
		}
		tracks, err := members(is(field))
		if err != nil {
			return err
		}
		add(tracks, func(*model.ItemView) []string { return fields })
	}
	held, err := l.handLocks(ctx, slices.Sorted(maps.Keys(written)))
	if err != nil {
		return err
	}
	for _, item := range slices.Sorted(maps.Keys(written)) {
		for _, f := range written[item] {
			if held[item][f] {
				return lockRefusal(f)
			}
		}
	}
	return nil
}
