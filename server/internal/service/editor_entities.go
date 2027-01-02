package service

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxbin/waxerr"
)

// EditEntity applies curation edits to a shared artist, release group,
// or album; genre entities support artwork only.
func (l *Editor) EditEntity(ctx context.Context, entityType, apiEntityPID string, edits map[string]string, p MetadataEditParams) (EditOutcomeDTO, error) {
	et, ok := mergeEntityForType(entityType)
	if !ok {
		return EditOutcomeDTO{}, errInvalid("unknown entity type " + entityType)
	}
	if !model.EntityEditable(et) {
		return EditOutcomeDTO{}, errInvalid("genre entities support artwork only; they carry no editable fields")
	}
	pid, err := editorEntityPID(entityType, apiEntityPID)
	if err != nil {
		return EditOutcomeDTO{}, err
	}
	if len(edits) == 0 {
		return EditOutcomeDTO{}, errInvalid("at least one field edit is required")
	}
	for name, value := range edits {
		if !model.IsEntityEditField(et, name) {
			return EditOutcomeDTO{}, errInvalid("field " + name + " is not editable on a " + entityType + " entity")
		}
		if err := validateIdentifierField(name, value); err != nil {
			return EditOutcomeDTO{}, err
		}
		if name == "type" && value != "" && !model.ValidReleaseGroupType(value) {
			return EditOutcomeDTO{}, errInvalid("type is not a recognized release-group type: " + value)
		}
	}
	if p.WriteBack {
		if err := l.Settings.CheckWritable(ctx, ""); err != nil {
			return EditOutcomeDTO{}, err
		}
	}
	var rep *model.EntityEditReport
	err = pastProviderLocks(p.Force, func(force bool) (err error) {
		rep, err = l.lib.EditEntity(ctx, et, pid, edits, waxbin.EntityEditOptions{
			WriteBack: p.WriteBack, Lock: model.LockOf(p.Lock), Force: force,
		})
		return err
	}, func() error {
		held, err := l.entityHeldByHand(ctx, et, pid, slices.Sorted(maps.Keys(edits))...)
		if err != nil || len(held) == 0 {
			return err
		}
		return lockRefusal(held[0])
	})
	out, err := editOutcomeFromWriteBack(err)
	if err != nil {
		return EditOutcomeDTO{}, entityMiss(err, entityType, apiEntityPID)
	}
	// The report survives a write-back error: the catalog re-key
	// committed, so a caller still following the old pid needs the
	// survivor even when the member files went unwritten.
	if rep != nil {
		out.MergedInto = entityAPIPID(entityPrefixForType(entityType), rep.MergedInto)
		for _, moved := range rep.MovedAlbums {
			out.MovedAlbums = append(out.MovedAlbums, apiPID(PrefixAlbum, moved))
		}
		out.Folded = foldedOf(rep.Merges, pid)
		out.StripsOwed, out.ValuesOwed = rep.StripsOwed, rep.ValuesOwed
		l.repointMerged(ctx, rep.Merges)
	}
	// Files left owing a strip are listed by the write rule, which reads
	// the health index only a sweep writes. An id written to the files asks
	// too: it pays what an earlier edit left, which the index lists until a
	// sweep.
	if _, ok := edits["mbid"]; out.StripsOwed+out.ValuesOwed > 0 || p.WriteBack && ok {
		if err := l.Health.requestHealthSweep(ctx, "entity-edit"); err != nil {
			l.log.Warn("editor: asking for a sweep after an id's edit", "entity", apiEntityPID, "err", err)
		}
	}
	return out, nil
}

// EntityRenameOutcomeDTO reports what an entity rename did.
type EntityRenameOutcomeDTO struct {
	EntityPID   string
	Outcome     string
	MergedInto  string
	MovedAlbums []string
	Folded      []FoldedDTO
	Members     int
	Credits     int
	Failures    []WriteBackFailureDTO
}

// RenameEntity moves a whole album, release group, or artist onto new
// keying values, keeping the row. Upstream owns the field vocabulary
// and every refusal that guards coverage (an empty name, one a credit
// reads as several artists, a member a person locked, members that would
// land apart), so this validates only what it knows first: that the entity
// type has keying fields at all, and that the pid parses.
//
// The rename is the entity-rung answer to a bulk item edit, which moves
// only the members it covers and leaves the rest behind on the old key.
//
// With no fields it writes an album's names into the files (writeNames).
// A rename to the names it has would give every track of it one title, and
// the tracks of a release can each have their own.
func (l *Editor) RenameEntity(ctx context.Context, entityType, apiEntityPID string, fields map[string]string, p MetadataEditParams) (EntityRenameOutcomeDTO, error) {
	et, ok := mergeEntityForType(entityType)
	if !ok {
		return EntityRenameOutcomeDTO{}, errInvalid("unknown entity type " + entityType)
	}
	if !model.EntityRenamable(et) {
		return EntityRenameOutcomeDTO{}, errInvalid(entityType + " entities carry no keying fields to rename")
	}
	pid, err := editorEntityPID(entityType, apiEntityPID)
	if err != nil {
		return EntityRenameOutcomeDTO{}, err
	}
	names := len(fields) == 0
	if names && (et != model.MergeAlbum || !p.WriteBack) {
		return EntityRenameOutcomeDTO{}, errInvalid("at least one field is required")
	}
	// The catalog refuses it too, in words naming its own vocabulary;
	// this one says where a year is edited.
	if _, ok := fields["year"]; ok && (et == model.MergeAlbum || et == model.MergeReleaseGroup) {
		return EntityRenameOutcomeDTO{}, errInvalid("an album's year follows its tracks rather than keying it; edit the tracks' year instead")
	}
	if p.WriteBack {
		if err := l.Settings.CheckWritable(ctx, ""); err != nil {
			return EntityRenameOutcomeDTO{}, err
		}
	}
	if names {
		return l.writeNames(ctx, pid, apiEntityPID)
	}
	var rep *model.EntityRenameReport
	var refusal error
	err = pastProviderLocks(p.Force, func(force bool) error {
		rep, refusal = l.lib.RenameEntity(ctx, et, pid, fields, waxbin.RenameOptions{
			WriteBack: p.WriteBack, Lock: model.LockOf(p.Lock), Force: force,
		})
		return refusal
	}, func() error { return l.refuseHeldRename(ctx, et, pid, slices.Sorted(maps.Keys(fields)), refusal) })
	if KindOf(classify(err)) == KindConflict && strings.Contains(waxDetail(err), "different folders") {
		return EntityRenameOutcomeDTO{}, splitRefusal(et)
	}
	// A write-back failure leaves the rename standing, so the report is
	// still the answer and the failed files ride along in it.
	out, err := editOutcomeFromWriteBack(err)
	if err != nil {
		return EntityRenameOutcomeDTO{}, entityMiss(err, entityType, apiEntityPID)
	}
	if rep == nil {
		return EntityRenameOutcomeDTO{}, &Error{Kind: KindInternal, Msg: "the rename committed without reporting what it did"}
	}
	prefix := entityPrefixForType(entityType)
	res := EntityRenameOutcomeDTO{
		EntityPID:  apiPID(prefix, rep.EntityPID),
		Outcome:    string(rep.Outcome),
		MergedInto: entityAPIPID(prefix, rep.MergedInto),
		Members:    rep.Members,
		Credits:    rep.Credits,
		Failures:   out.Failures,
	}
	for _, moved := range rep.MovedAlbums {
		res.MovedAlbums = append(res.MovedAlbums, apiPID(PrefixAlbum, moved))
	}
	res.Folded = foldedOf(rep.Merges, pid)
	l.repointMerged(ctx, rep.Merges)
	return res, nil
}

// splitRefusal words the catalog's refusal of a rename that would split an album
// lying in several folders that only its names hold together, as one whose
// release id was cleared: the catalog names its items by their ids.
func splitRefusal(et model.MergeEntity) error {
	whose := "this album"
	switch et {
	case model.MergeArtist:
		whose = "an album of this artist"
	case model.MergeReleaseGroup:
		whose = "an edition of this album"
	}
	return &Error{Kind: KindConflict, Msg: "the songs of " + whose + " are in different folders, so a rename would split it. Move them into place first, then rename it"}
}

// writeNames puts an album's title and album artist into the files that lack
// them, each track's own under the attribution it carries, and leaves every
// other file as it is.
func (l *Editor) writeNames(ctx context.Context, album model.PID, apiAlbumPID string) (EntityRenameOutcomeDTO, error) {
	owed, tracks, err := l.namesOwed(ctx, album)
	if err != nil {
		return EntityRenameOutcomeDTO{}, err
	}
	if tracks == 0 {
		return EntityRenameOutcomeDTO{}, errNotFound("no album with pid " + apiAlbumPID)
	}
	res := EntityRenameOutcomeDTO{EntityPID: apiAlbumPID, Outcome: string(model.EntityRenameRefreshed)}
	for _, t := range owed {
		err := l.Ingest.payWriteDrift(ctx, t.it, writeDrift{owed: t.names})
		refused, only := writeBackRefusals(err)
		switch {
		case err == nil:
			res.Members++
		case !only:
			return EntityRenameOutcomeDTO{}, classify(err)
		}
		for _, r := range refused {
			res.Failures = append(res.Failures, writeBackFailures(r)...)
		}
	}
	// The write rule lists them until the next sweep.
	if res.Members > 0 {
		if err := l.Health.requestHealthSweep(ctx, "entity-rename"); err != nil {
			l.log.Warn("editor: asking for a sweep after writing names", "entity", apiAlbumPID, "err", err)
		}
	}
	return res, nil
}

// trackNames is a track and which of its album's names its file lacks.
type trackNames struct {
	it    *model.ItemView
	names []string
}

// namesOwed lists an album's tracks with a file that lacks the album title or
// album artist they hold, an edit having changed it in the catalog alone or
// failed to write it, and counts all its tracks.
func (l *Editor) namesOwed(ctx context.Context, album model.PID) (owed []trackNames, tracks int, err error) {
	q := visibleTracks().Where("album_pid", query.OpIs, string(album)).Build()
	for cursor := read.Cursor(""); ; {
		page, err := l.lib.QueryPage(ctx, q, cursor, 200, false, "")
		if err != nil {
			return nil, 0, classify(err)
		}
		for _, it := range page.Items {
			drift, err := l.Ingest.itemWriteDrift(ctx, it)
			if err != nil {
				return nil, 0, err
			}
			tracks++
			names := slices.DeleteFunc(drift.owed, func(key string) bool { return key != "album" && key != "album_artist" })
			if len(names) > 0 {
				owed = append(owed, trackNames{it: it, names: names})
			}
		}
		if !page.HasMore {
			return owed, tracks, nil
		}
		cursor = page.Next
	}
}

// EntityCurationDTO is an entity's curated fields, and for an administrator
// how many of an album's tracks owe a file its names (namesOwed).
type EntityCurationDTO struct {
	Curated []EntityCuratedFieldDTO
	// Values is what the entity holds now, whoever set it: an artist's,
	// a release group's and an album's mbid, and a release group's type.
	// An empty value is left out.
	Values    map[string]string
	NamesOwed int
}

// EntityCurationFor reads an entity's curated fields with provenance,
// behind the gate the entity's detail keeps (entityReached).
func (l *Editor) EntityCurationFor(ctx context.Context, uc *UserCtx, entityType, apiEntityPID string) (EntityCurationDTO, error) {
	et, ok := mergeEntityForType(entityType)
	if !ok {
		return EntityCurationDTO{}, errInvalid("unknown entity type " + entityType)
	}
	pid, err := editorEntityPID(entityType, apiEntityPID)
	if err != nil {
		return EntityCurationDTO{}, err
	}
	if reached, err := l.Reads.entityReached(ctx, uc, et, pid); err != nil {
		return EntityCurationDTO{}, err
	} else if !reached {
		return EntityCurationDTO{}, errNotFound("no " + entityType + " with pid " + apiEntityPID)
	}
	rows, err := l.lib.EntityCuration(ctx, et, pid)
	if err != nil {
		return EntityCurationDTO{}, entityMiss(classify(err), entityType, apiEntityPID)
	}
	values, err := l.entityValues(ctx, et, pid)
	if err != nil {
		return EntityCurationDTO{}, entityMiss(err, entityType, apiEntityPID)
	}
	var owed []trackNames
	if et == model.MergeAlbum && uc.Admin {
		if owed, _, err = l.namesOwed(ctx, pid); err != nil {
			return EntityCurationDTO{}, err
		}
	}
	out := EntityCurationDTO{Curated: make([]EntityCuratedFieldDTO, 0, len(rows)), Values: values, NamesOwed: len(owed)}
	for _, r := range rows {
		dto := EntityCuratedFieldDTO{
			Field: r.Field, Value: r.Value, Source: string(r.Source), Provider: r.Provider, Locked: r.Locked,
			LockSource: string(r.LockSource), LockProvider: r.LockProvider,
		}
		if r.UpdatedAt > 0 {
			dto.UpdatedAt = time.Unix(0, r.UpdatedAt).UTC()
		}
		out.Curated = append(out.Curated, dto)
	}
	return out, nil
}

// entityValues is EntityCurationDTO.Values, empty for a kind that holds
// neither.
func (l *Editor) entityValues(ctx context.Context, et model.MergeEntity, pid model.PID) (map[string]string, error) {
	out := map[string]string{}
	var kind read.EntityKind
	switch et {
	case model.MergeArtist:
		kind = read.EntityArtist
	case model.MergeReleaseGroup:
		kind = read.EntityReleaseGroup
	case model.MergeAlbum:
		kind = read.EntityAlbum
	default:
		return out, nil
	}
	info, err := l.lib.EntityByPID(ctx, kind, pid)
	if err != nil {
		return nil, classify(err)
	}
	if info.MBID != "" {
		out["mbid"] = info.MBID
	}
	if info.Type != "" {
		out["type"] = info.Type
	}
	return out, nil
}

// DetachOutcomeDTO reports where a detached track came from and where
// it landed.
type DetachOutcomeDTO struct {
	ItemPID            string
	OldAlbumPID        string
	NewAlbumPID        string
	NewReleaseGroupPID string
	// StripsOwed counts the files still owing the strip of a release id
	// once the call is done: the track's, and those of songs put on its
	// album that went along.
	StripsOwed int
	// ValuesOwed counts those of them still holding what enrichment wrote by
	// the id of an album they are off.
	ValuesOwed int
	// ReadOnly is set beside either when the track's library or the server is
	// read-only, so what is owed cannot be written from here.
	ReadOnly bool
	Failures []WriteBackFailureDTO
}

// detachRefusals is what the API says for each reason the catalog refuses a
// detach for; it carries the reason too, for a client to word.
var detachRefusals = map[waxerr.Reason]string{
	model.ReasonDetachNotTrack:  "only a music track can be detached from a release",
	model.ReasonDetachNoAlbum:   "the track is on no album",
	model.ReasonDetachNoID:      "no MusicBrainz id keeps the track on its album, so there is nothing to detach it from",
	model.ReasonDetachOwnTags:   "the track's own album title and folder put it on this album, so it would stay; give it another album title to take it off",
	model.ReasonDetachFolded:    "a merged name keeps the track on the album; give it another album title, or unfold that name",
	model.ReasonDetachStripOwed: "the track is off its release already, but its file still names it; detach it again with writeBack",
	model.ReasonDetachUnmoved:   "the track could not be taken off this album, so nothing changed",
}

func detachRefused(reason waxerr.Reason, err error) error {
	return &Error{Kind: KindInvalid, Msg: detachRefusals[reason], Err: err,
		Params: map[string]string{"reason": strings.ReplaceAll(string(reason), "_", "-")}}
}

// DetachItem pulls one track off the release a MusicBrainz id ties it to and
// onto the album its own tags and folder imply; an album's only track takes
// the album along. With write-back, a track whose file still names an id the
// catalog gave up only has it stripped, and the outcome names no album left.
func (l *Editor) DetachItem(ctx context.Context, uc *UserCtx, apiPID string, writeBack bool) (DetachOutcomeDTO, error) {
	it, err := l.Grants.getVisibleItem(ctx, uc, apiPID)
	if err != nil {
		return DetachOutcomeDTO{}, err
	}
	if writeBack {
		if err := l.Settings.checkPathWritable(ctx, string(it.Path)); err != nil {
			return DetachOutcomeDTO{}, err
		}
	}
	rep, err := l.lib.Detach(ctx, it.PID, waxbin.DetachOptions{WriteBack: writeBack})
	// A write-back failure leaves the detach standing, so the report is
	// still the answer and the failed file rides along in it.
	out, err := editOutcomeFromWriteBack(err)
	if err != nil {
		reason := waxerr.ReasonOf(err)
		// The write that refusal asks for is refused where nothing can be
		// written, so it is answered as the detach that left the strip was.
		if reason == model.ReasonDetachStripOwed && l.readOnlyAt(ctx, it) {
			return DetachOutcomeDTO{
				ItemPID:            apiPID,
				NewAlbumPID:        entityAPIPID(PrefixAlbum, it.AlbumPID),
				NewReleaseGroupPID: entityAPIPID(PrefixReleaseGroup, it.ReleaseGroupPID),
				StripsOwed:         1, // a track has one file
				ReadOnly:           true,
			}, nil
		}
		if _, ok := detachRefusals[reason]; ok {
			return DetachOutcomeDTO{}, detachRefused(reason, err)
		}
		return DetachOutcomeDTO{}, err
	}
	if rep == nil {
		return DetachOutcomeDTO{}, &Error{Kind: KindInternal, Msg: "the detach committed without reporting what it did"}
	}
	// One pid for both is an only track's album, off its release with it, or a
	// song somebody put there that its own names keep there.
	if rep.OldAlbumPID != "" && rep.OldAlbumPID == rep.NewAlbumPID {
		now, err := l.lib.Get(ctx, it.PID)
		if err != nil {
			return DetachOutcomeDTO{}, classify(err)
		}
		if now.AlbumMBID != "" && now.AlbumMBID == it.AlbumMBID {
			return DetachOutcomeDTO{}, detachRefused(model.ReasonDetachOwnTags, nil)
		}
	}
	dto := DetachOutcomeDTO{
		ItemPID:            apiPID,
		OldAlbumPID:        entityAPIPID(PrefixAlbum, rep.OldAlbumPID),
		NewAlbumPID:        entityAPIPID(PrefixAlbum, rep.NewAlbumPID),
		NewReleaseGroupPID: entityAPIPID(PrefixReleaseGroup, rep.NewReleaseGroupPID),
		StripsOwed:         rep.StripsOwed,
		ValuesOwed:         rep.ValuesOwed,
		Failures:           out.Failures,
	}
	if dto.StripsOwed+dto.ValuesOwed > 0 && !writeBack {
		dto.ReadOnly = l.readOnlyAt(ctx, it)
	}
	// Files left owing a strip are listed by the write rule, which reads
	// the health index only a sweep writes. A detach written to the files
	// asks too: it pays the strips an earlier one left.
	if dto.StripsOwed+dto.ValuesOwed > 0 || writeBack {
		if err := l.Health.requestHealthSweep(ctx, "detach"); err != nil {
			l.log.Warn("editor: asking for a sweep after a detach", "item", apiPID, "err", err)
		}
	}
	return dto, nil
}

// readOnlyAt reports whether an item's library or the server is read-only.
func (l *Editor) readOnlyAt(ctx context.Context, it *model.ItemView) bool {
	return KindOf(l.Settings.checkPathWritable(ctx, string(it.Path))) == KindReadOnly
}
