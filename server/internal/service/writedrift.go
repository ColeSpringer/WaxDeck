package service

import (
	"context"
	"errors"
	"slices"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
)

// writeDrift is how far an item's files lag the catalog: a write-back
// refused, failed or lost, and the values an edit changed in the catalog
// alone, by key.
type writeDrift struct {
	unsynced bool
	owed     []string
}

func (d writeDrift) any() bool { return d.unsynced || len(d.owed) > 0 }

// itemWriteDrift reads an item's write drift from the diagnostics of the
// files the sweep grades it by, leaving out what no file is owed: a
// clean-up pass's values and owedToFiles.
func (l *Ingest) itemWriteDrift(ctx context.Context, it *model.ItemView) (writeDrift, error) {
	rows, err := l.lib.FileDiagnostics(ctx, model.DiagnosticFilter{ItemPID: it.PID})
	if err != nil {
		return writeDrift{}, classify(err)
	}
	graded := map[model.PID]bool{}
	for _, f := range l.Health.gradedFiles(ctx, it) {
		graded[f.FilePID] = true
	}
	var d writeDrift
	var owed []string
	for _, r := range rows {
		if !graded[r.FilePID] {
			continue
		}
		switch r.Code {
		case model.DiagTagWriteUnsynced, model.DiagTagWriteLost:
			d.unsynced = true
		case model.DiagTagWriteOwed:
			if r.Source != model.SourceNormalize && !slices.Contains(owed, r.TagKey) {
				owed = append(owed, r.TagKey)
			}
		}
	}
	var held recordingHolders
	if it.Kind == model.KindTrack && slices.Contains(owed, recordingIDField) {
		if held, err = readRecordingHolders(ctx, l.lib, []string{it.MBID}); err != nil {
			return writeDrift{}, classify(err)
		}
	}
	d.owed = owedToFiles(it, owed, held)
	return d, nil
}

// fixWriteDrift writes an item's lagging values into its files, counting
// it filled only once nothing is owed: a write the file refused is
// skipped as refused, and a value left owed (a cover or an origin,
// which their own editors write) as still out of sync. A refusal from a
// file the item is not graded by, a copy in a read-only library, does
// not hold back a fill. An item already in sync whose album or release
// group id this run wrote again was settled by that write, and counts
// as filled.
func (l *Ingest) fixWriteDrift(ctx context.Context, it *model.ItemView, sum *healthFixSummary) {
	drift, err := l.itemWriteDrift(ctx, it)
	if err != nil {
		sum.Failed++
		return
	}
	if !drift.any() {
		if sum.paidEntities[it.AlbumPID] || sum.paidEntities[it.ReleaseGroupPID] {
			sum.Filled++
		} else {
			sum.Skipped["already in sync"]++
		}
		return
	}
	for _, key := range drift.owed {
		var pid model.PID
		switch key {
		case model.OwedAlbumMBID:
			pid = it.AlbumPID
		case model.OwedReleaseGroupMBID:
			pid = it.ReleaseGroupPID
		}
		if pid != "" {
			if sum.paidEntities == nil {
				sum.paidEntities = map[model.PID]bool{}
			}
			sum.paidEntities[pid] = true
		}
	}
	paid := l.payWriteDrift(ctx, it, drift)
	if paid != nil && !writeBackRefusedOnly(paid) {
		sum.Failed++
		return
	}
	switch now, err := l.itemWriteDrift(ctx, it); {
	case err != nil:
		sum.Failed++
	case !now.any():
		sum.Filled++
	case paid != nil:
		sum.Skipped["write refused"]++
	default:
		sum.Skipped["still out of sync"]++
	}
}

// writeBackRefusedOnly reports whether err is made of write-back refusals
// alone: a hard failure joined beside them makes the pass a failure.
func writeBackRefusedOnly(err error) bool {
	_, only := writeBackRefusals(err)
	return only
}

// writeBackRefusals lists the write-back refusals err is made of, and
// whether it is made of nothing else.
func writeBackRefusals(err error) (refused []*waxbin.WriteBackError, only bool) {
	switch e := err.(type) {
	case *waxbin.WriteBackError:
		return []*waxbin.WriteBackError{e}, true
	case interface{ Unwrap() []error }:
		parts := e.Unwrap()
		only = len(parts) > 0
		for _, p := range parts {
			r, alone := writeBackRefusals(p)
			refused, only = append(refused, r...), only && alone
		}
		return refused, only
	case interface{ Unwrap() error }:
		return writeBackRefusals(e.Unwrap())
	}
	return nil, false
}

// creditTwin is the plain field a role's credit shares its column with on
// an item of kind k, or "": a track's artist and composer, a book's author
// and narrator. A write through either spelling settles the other's owed
// row, and retires its provenance row unless that still describes the
// column.
func creditTwin(k model.Kind, role string) string {
	switch r := model.ContributorRole(role); {
	case k == model.KindTrack && (r == model.RoleArtist || r == model.RoleComposer),
		k == model.KindBook && (r == model.RoleAuthor || r == model.RoleNarrator):
		return role
	}
	return ""
}

// payWriteDrift re-asserts each owed value through the verb that owns
// it, with write-back, under the attribution the value carries so the
// fix does not turn a source's value into a person's: scalar fields,
// credits, custom tags, the item's own front cover and its album's and
// release group's ids. A file that
// refused or lost a write, and that nothing else here writes, is
// rewritten by re-asserting its title.
func (l *Ingest) payWriteDrift(ctx context.Context, it *model.ItemView, drift writeDrift) error {
	prov, err := l.lib.Provenance(ctx, it.PID)
	if err != nil {
		return err
	}
	attribution := map[string]model.Attribution{}
	for _, p := range prov {
		attribution[p.Field] = p.Attribution
	}
	// A value with no row came from the file's own tags, and an empty
	// source would record it as a person's edit.
	attributionOf := func(field string) model.Attribution {
		if a, ok := attribution[field]; ok {
			return a
		}
		return model.Attribution{Source: model.SourceTag}
	}
	vocabulary := map[string]bool{}
	for _, f := range editorFieldsForKind(it.Kind) {
		vocabulary[f.Name] = true
	}
	values := editorScalarFields(it, prov)
	fields := map[model.Attribution]map[string]string{}
	payField := func(key, value string) {
		a := attributionOf(key)
		if fields[a] == nil {
			fields[a] = map[string]string{}
		}
		fields[a][key] = value
	}
	var roles, tags []string
	var entities []model.MergeEntity
	var art bool
	for _, key := range drift.owed {
		role, credit := model.CutCreditPrefix(key)
		tagKey, custom := model.CutTagPrefix(key)
		_, hasRow := attribution[key]
		switch twin := creditTwin(it.Kind, role); {
		case credit && twin != "" && !hasRow:
			// A write through the plain twin retired the credit's row, so
			// the twin holds the column: paying it pays both, where the
			// credit would re-assert the names it replaced, or none.
			payField(twin, values[twin])
		case credit:
			roles = append(roles, role)
		case custom:
			tags = append(tags, tagKey)
		case key == model.OwedArt:
			art = true
		case key == model.OwedAlbumMBID:
			entities = append(entities, model.MergeAlbum)
		case key == model.OwedReleaseGroupMBID:
			entities = append(entities, model.MergeReleaseGroup)
		case vocabulary[key]:
			payField(key, values[key])
		}
	}
	if drift.unsynced && len(fields) == 0 && len(roles) == 0 && len(tags) == 0 {
		payField("title", it.Title)
	}
	var errs []error
	for a, edit := range fields {
		errs = append(errs, l.lib.EditFields(ctx, it.PID, edit, waxbin.EditOptions{
			WriteBack: true, Force: true, Lock: model.LockUnchanged, Source: a.Source, Provider: a.Provider,
		}))
	}
	if len(roles) > 0 {
		credits, err := l.lib.Credits(ctx, it.PID)
		if err != nil {
			return err
		}
		for _, role := range roles {
			var names []string
			for _, c := range credits {
				if string(c.Role) == role {
					names = append(names, c.Name)
				}
			}
			a := attributionOf(model.CreditField(model.ContributorRole(role)))
			_, _, err := l.lib.SetCredits(ctx, it.PID, model.ContributorRole(role), names, waxbin.CreditEditOptions{
				WriteBack: true, Force: true, Lock: model.LockUnchanged, Source: a.Source, Provider: a.Provider,
			})
			errs = append(errs, err)
		}
	}
	if len(tags) > 0 {
		held, err := l.lib.ItemTags(ctx, it.PID)
		if err != nil {
			return err
		}
		// One write per attribution, each file rewritten once for its keys.
		var order []model.Attribution
		edits := map[model.Attribution][]model.TagEdit{}
		for _, key := range tags {
			var vals []string
			for _, t := range held {
				if t.Key == key {
					vals = t.Values
				}
			}
			a := attributionOf(model.TagLockField(key))
			if _, ok := edits[a]; !ok {
				order = append(order, a)
			}
			edits[a] = append(edits[a], model.TagEdit{Key: key, Values: vals})
		}
		for _, a := range order {
			_, err := l.lib.SetItemTags(ctx, it.PID, edits[a], waxbin.TagEditOptions{
				WriteBack: true, Force: true, Lock: model.LockUnchanged, Source: a.Source, Provider: a.Provider,
			})
			errs = append(errs, err)
		}
	}
	if art {
		errs = append(errs, l.payOwedArt(ctx, it, attributionOf(model.OwedArt)))
	}
	for _, et := range entities {
		errs = append(errs, l.payOwedEntityID(ctx, it, et))
	}
	return errors.Join(errs...)
}

// payOwedEntityID pays what the member files owe of the item's album's or
// release group's id by making that entity's id edit again, with
// write-back, under the attribution the id carries. An entity holding an
// id has it set again, which writes it whole. One holding none has it
// cleared again, which moves nothing in the catalog and strips what an
// earlier clear or detach left in the files. An item on no such entity
// has nothing to pay through, and stays owed.
func (l *Ingest) payOwedEntityID(ctx context.Context, it *model.ItemView, et model.MergeEntity) error {
	pid := it.AlbumPID
	if et == model.MergeReleaseGroup {
		pid = it.ReleaseGroupPID
	}
	if pid == "" {
		return nil
	}
	id, ok := l.entityMBID(ctx, et, pid)
	if !ok {
		return nil
	}
	a := model.Attribution{Source: model.SourceTag}
	if row := l.entityMBIDRow(ctx, et, pid); row != nil {
		a = model.Attribution{Source: row.Source, Provider: row.Provider}
	}
	_, err := l.lib.EditEntity(ctx, et, pid, map[string]string{"mbid": id}, waxbin.EntityEditOptions{
		WriteBack: true, Force: true, Lock: model.LockUnchanged, Source: a.Source, Provider: a.Provider,
	})
	return err
}

// payOwedArt embeds the item's own front cover in its files again. A
// cover cleared in the catalog has nothing to embed, and stays owed: the
// catalog's chain would answer with the album's, an artist's or a
// genre's picture, which is not the item's to carry.
func (l *Ingest) payOwedArt(ctx context.Context, it *model.ItemView, a model.Attribution) error {
	ref := model.EntityRef{Type: model.ArtTrack, PID: it.PID}
	if it.Kind == model.KindEpisode {
		ref.Type = model.ArtEpisode
	}
	if p, err := l.lib.ArtProvenance(ctx, ref, model.ArtRoleFront); err != nil || p.Level != ref.Type || p.Derived {
		return nil
	}
	blob, err := l.lib.ResolveArt(ctx, ref, model.ArtRoleFront, 0)
	if err != nil || blob == nil {
		return err
	}
	return l.lib.SetItemArt(ctx, it.PID, model.ArtRoleFront, blob.Bytes, waxbin.ArtEditOptions{
		WriteBack: true, Force: true, Lock: model.LockUnchanged, Source: a.Source, Provider: a.Provider, SourceURL: a.SourceURL,
	})
}
