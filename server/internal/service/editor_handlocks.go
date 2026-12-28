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

// Who holds a lock. An approval locks what it writes against scans and
// the nightly pass, and a person's edit passes that lock. Every other lock
// is a person's: one that came with their own edit, and one set with the
// lock button, which hand_locks notes since WaxBin keeps a provider's
// value under its provider.

// handLocks reads the fields a person holds locked on each of items, each
// under every name its lock goes by.
func (c *core) handLocks(ctx context.Context, items []model.PID) (map[model.PID]map[string]bool, error) {
	noted, err := c.handNotes(ctx, items)
	if err != nil {
		return nil, err
	}
	out := make(map[model.PID]map[string]bool, len(items))
	for _, pid := range items {
		prov, err := c.lib.Provenance(ctx, pid)
		if err != nil {
			return nil, classify(err)
		}
		out[pid] = locksByHand(prov, noted[string(pid)])
	}
	return out, nil
}

// locksByHand picks from an item's provenance the fields a person holds
// locked.
func locksByHand(prov []model.FieldProvenance, notes []string) map[string]bool {
	held := map[string]bool{}
	for _, p := range prov {
		names := lockNames(p.Field)
		pressed := slices.ContainsFunc(names, func(n string) bool { return slices.Contains(notes, n) })
		if !p.Locked || !pressed && p.Source == model.SourceEnrichment {
			continue
		}
		for _, n := range names {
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
// locked. No lock button reaches those, so a row's source decides.
func (c *core) entityHeldByHand(ctx context.Context, et model.MergeEntity, pid model.PID, fields ...string) ([]string, error) {
	rows, err := c.lib.EntityCuration(ctx, et, pid)
	if err != nil {
		return nil, classify(err)
	}
	return slices.DeleteFunc(slices.Clone(fields), func(f string) bool {
		return !slices.ContainsFunc(rows, func(r model.EntityCuration) bool {
			return r.Field == f && r.Locked && r.Source != model.SourceEnrichment
		})
	}), nil
}

// dropLooseHandLocks forgets the notes on items' fields that are not
// locked now, the lock they were made for being gone. Whoever is about to
// lock fields for a provider's values calls it first, or an old note would
// make that lock a person's.
func (c *core) dropLooseHandLocks(ctx context.Context, items []model.PID) error {
	noted, err := c.handNotes(ctx, items)
	if err != nil {
		return err
	}
	for pid, fields := range noted {
		prov, err := c.lib.Provenance(ctx, model.PID(pid))
		if err != nil {
			return classify(err)
		}
		loose := slices.DeleteFunc(fields, func(f string) bool {
			return slices.ContainsFunc(prov, func(p model.FieldProvenance) bool {
				return p.Locked && slices.Contains(lockNames(f), p.Field)
			})
		})
		if len(loose) == 0 {
			continue
		}
		if err := c.db.DropHandLocks(ctx, pid, loose); err != nil {
			return &Error{Kind: KindInternal, Err: err}
		}
	}
	return nil
}

// dropWrittenHandLocks forgets the notes on the fields an approval is to write
// over: their lock is its own then, and one pressed again is a person's. It
// answers the notes it took off, by item.
func (c *core) dropWrittenHandLocks(ctx context.Context, edits approvalEdits) (map[string][]string, error) {
	noted, err := c.handNotes(ctx, edits.order)
	if err != nil {
		return nil, err
	}
	for pid := range noted {
		var names []string
		for field := range edits.fields[model.PID(pid)] {
			names = append(names, lockNames(field)...)
		}
		if edits.lists[model.PID(pid)] != nil {
			names = append(names, lockNames("artist")...)
		}
		noted[pid] = slices.DeleteFunc(noted[pid], func(n string) bool { return !slices.Contains(names, n) })
		if err := c.db.DropHandLocks(ctx, pid, names); err != nil {
			c.noteHandLocksAgain(ctx, noted)
			return nil, &Error{Kind: KindInternal, Err: err}
		}
	}
	return noted, nil
}

// noteHandLocksAgain puts back the notes of an approval that wrote nothing.
func (c *core) noteHandLocksAgain(ctx context.Context, notes map[string][]string) {
	for pid, names := range notes {
		if err := c.db.NoteHandLocks(context.WithoutCancel(ctx), pid, names); err != nil {
			c.log.Warn("noting a person's locks again", "item", pid, "err", err)
		}
	}
}

func (c *core) handNotes(ctx context.Context, items []model.PID) (map[string][]string, error) {
	pids := make([]string, len(items))
	for i, pid := range items {
		pids[i] = string(pid)
	}
	noted, err := c.db.HandLocks(ctx, pids)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	return noted, nil
}

// lockNames is every name the lock on a field goes by: a credit whose
// people fill a field of its own name shares that field's lock.
func lockNames(field string) []string {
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
		named, err := members(query.Or{Nodes: []query.Node{is("artist_pid"), is("credit_artist_pid"), is("author_pid")}})
		if err != nil {
			return err
		}
		add(named, func(it *model.ItemView) []string {
			if it.Kind == model.KindBook {
				return []string{"author"}
			}
			return []string{"artist"}
		})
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
