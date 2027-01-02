package api

import (
	"context"
	"io"
	"maps"
	"net/http"
	"slices"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// Metadata editor handlers: field vocabulary, full item reads, scalar
// and bulk edits, credits, lyrics, chapters, artwork, custom tags,
// locks, entity curation, and release status. Reads are open to any
// user who can see the item. Mutations are for administrators, and those
// of an item or an album for whoever brought it in.

// artworkByteLimit mirrors the service's 16 MiB artwork cap; one extra
// byte is read so the service can tell "at the cap" from "over it".
const artworkByteLimit = 16 << 20

// boolOr dereferences an optional flag with its spec default.
func boolOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func editParams(writeBack, lock, force *bool) service.MetadataEditParams {
	return service.MetadataEditParams{
		WriteBack: boolOr(writeBack, false),
		Lock:      boolOr(lock, true),
		Force:     boolOr(force, false),
	}
}

// editResultJSON renders an edit's outcome for the caller, its
// write-back failures as they may read them.
func (s *Server) editResultJSON(ctx context.Context, uc *service.UserCtx, o service.EditOutcomeDTO) MetadataEditResult {
	out := MetadataEditResult{Applied: true}
	if fs := s.writeBackFailuresJSON(ctx, uc, o.Failures); len(fs) > 0 {
		out.WriteBackFailures = &fs
	}
	if len(o.Warnings) > 0 {
		ws := append([]string{}, o.Warnings...)
		out.Warnings = &ws
	}
	if o.MergedInto != "" {
		out.MergedInto = new(o.MergedInto)
	}
	if len(o.MovedAlbums) > 0 {
		moved := append([]string{}, o.MovedAlbums...)
		out.MovedAlbums = &moved
	}
	if o.StripsOwed > 0 {
		out.StripsOwed = new(o.StripsOwed)
	}
	if o.ValuesOwed > 0 {
		out.ValuesOwed = new(o.ValuesOwed)
	}
	out.Folded = foldedJSON(o.Folded)
	return out
}

// foldedJSON renders the releases a write dissolved; nil when none did.
func foldedJSON(folded []service.FoldedDTO) *[]FoldedEntity {
	if len(folded) == 0 {
		return nil
	}
	out := make([]FoldedEntity, 0, len(folded))
	for _, f := range folded {
		out = append(out, FoldedEntity{Pid: f.PID, Into: f.Into})
	}
	return &out
}

// writeBackFailuresJSON renders a write-back's failures as the caller
// may read them: only an administrator reads every file, by its path.
func (s *Server) writeBackFailuresJSON(ctx context.Context, uc *service.UserCtx, failures []service.WriteBackFailureDTO) []WriteBackFailure {
	return narrowedWriteBackFailuresJSON(s.svc.Editor.WriteBackFailuresFor(ctx, uc, failures))
}

// narrowedWriteBackFailuresJSON renders failures the service already
// narrowed for their reader.
func narrowedWriteBackFailuresJSON(failures []service.WriteBackFailureDTO) []WriteBackFailure {
	out := make([]WriteBackFailure, 0, len(failures))
	for _, f := range failures {
		wf := WriteBackFailure{FilePid: service.FileAPIPID(f.FilePID), Reason: f.Reason}
		if f.Path != "" {
			wf.Path = new(f.Path)
		}
		if f.Key != "" {
			wf.Key = new(f.Key)
		}
		out = append(out, wf)
	}
	return out
}

func editableFieldsJSON(fields []service.EditableFieldDTO) []EditableField {
	out := make([]EditableField, 0, len(fields))
	for _, f := range fields {
		out = append(out, EditableField{Name: f.Name, WriteBack: f.WriteBack})
	}
	return out
}

func chapterMarksJSON(chapters []service.ChapterMark) []ChapterMark {
	out := make([]ChapterMark, 0, len(chapters))
	for _, ch := range chapters {
		cm := ChapterMark{Index: ch.Index, StartMs: ch.StartMS}
		if ch.Title != "" {
			cm.Title = new(ch.Title)
		}
		if ch.EndMS > 0 {
			cm.EndMs = new(ch.EndMS)
		}
		out = append(out, cm)
	}
	return out
}

func (s *Server) itemMetadataJSON(d service.ItemMetadataDTO) ItemMetadata {
	out := ItemMetadata{
		Pid:             d.PID,
		MediaType:       MediaType(d.MediaType),
		DurationMs:      d.DurationMS,
		Fields:          d.Fields,
		LockedFields:    d.LockedFields,
		Provenance:      make([]FieldProvenance, 0, len(d.Provenance)),
		Credits:         make([]Credit, 0, len(d.Credits)),
		CustomTags:      make([]CustomTag, 0, len(d.CustomTags)),
		Unofficial:      d.Unofficial,
		VirtualTrack:    d.VirtualTrack,
		HasArtwork:      d.HasArtwork,
		HasOwnArtwork:   d.HasOwnArtwork,
		WriteBackIssues: make([]WriteBackIssue, 0, len(d.WriteBackIssues)),
		MayCurate:       d.MayCurate,
	}
	setOpt(&out.ArtistPid, d.ArtistPID)
	setOpt(&out.AlbumPid, d.AlbumPID)
	setOpt(&out.ReleaseGroupPid, d.ReleaseGroupPID)
	if d.FileDurationMS > 0 {
		out.FileDurationMs = new(d.FileDurationMS)
	}
	if d.Trim != nil {
		out.Trim = &ItemTrim{StartMs: d.Trim.StartMS, EndMs: d.Trim.EndMS}
	}
	if d.SourceType != "" {
		out.SourceType = &d.SourceType
	}
	if a := d.Acquisition; a != nil {
		acq := ItemAcquisition{SourceType: a.SourceType}
		if !a.AcquiredAt.IsZero() {
			acq.AcquiredAt = new(a.AcquiredAt)
		}
		if a.SourceURL != "" {
			acq.SourceUrl = new(a.SourceURL)
		}
		if a.SourceID != "" {
			acq.SourceId = new(a.SourceID)
		}
		if a.Provider != "" {
			acq.Provider = new(a.Provider)
		}
		if a.Locked {
			acq.Locked = new(true)
		}
		out.Acquisition = &acq
	}
	for _, p := range d.Provenance {
		fp := FieldProvenance{Field: p.Field, Source: p.Source, Locked: p.Locked}
		fp.Provider, fp.ProviderName = s.providerJSON(p.Provider)
		fp.LockSource, fp.LockProvider, fp.LockProviderName = s.lockHolderJSON(p.LockSource, p.LockProvider)
		if p.SourceURL != "" {
			fp.SourceUrl = new(p.SourceURL)
		}
		if !p.UpdatedAt.IsZero() {
			fp.UpdatedAt = new(p.UpdatedAt)
		}
		out.Provenance = append(out.Provenance, fp)
	}
	for _, c := range d.Credits {
		out.Credits = append(out.Credits, Credit{Role: c.Role, Names: c.Names})
	}
	for _, tg := range d.CustomTags {
		out.CustomTags = append(out.CustomTags, CustomTag{Key: tg.Key, Values: tg.Values})
	}
	for _, w := range d.WriteBackIssues {
		wi := WriteBackIssue{FilePid: service.FileAPIPID(w.FilePID), Code: w.Code}
		if w.TagKey != "" {
			wi.TagKey = new(w.TagKey)
		}
		if w.Detail != "" {
			wi.Detail = new(w.Detail)
		}
		out.WriteBackIssues = append(out.WriteBackIssues, wi)
	}
	if d.Lyrics != nil {
		ls := LyricsState{Synced: d.Lyrics.Synced, Source: d.Lyrics.Source}
		if d.Lyrics.Provider != "" {
			ls.Provider = new(d.Lyrics.Provider)
		}
		if d.Lyrics.LRC != "" {
			ls.Lrc = new(d.Lyrics.LRC)
		}
		out.Lyrics = &ls
	}
	if len(d.Chapters) > 0 {
		chs := chapterMarksJSON(d.Chapters)
		out.Chapters = &chs
	}
	return out
}

// --- vocabulary and reads ---------------------------------------------------------

func (s *Server) GetMetadataFields(ctx context.Context, _ GetMetadataFieldsRequestObject) (GetMetadataFieldsResponseObject, error) {
	vocab := s.svc.Editor.MetadataFieldVocabulary()
	out := MetadataFields{
		Kinds:       make([]KindFields, 0, len(vocab.Kinds)),
		EntityTypes: make([]EntityTypeFields, 0, len(vocab.EntityTypes)),
	}
	for _, k := range vocab.Kinds {
		out.Kinds = append(out.Kinds, KindFields{
			Kind:        MediaType(k.Kind),
			Fields:      editableFieldsJSON(k.Fields),
			CreditRoles: editableFieldsJSON(k.CreditRoles),
		})
	}
	for _, e := range vocab.EntityTypes {
		out.EntityTypes = append(out.EntityTypes, EntityTypeFields{
			EntityType: e.EntityType,
			Fields:     editableFieldsJSON(e.Fields),
		})
	}
	if len(vocab.ReservedTagKeys) > 0 {
		keys := append([]string{}, vocab.ReservedTagKeys...)
		out.ReservedTagKeys = &keys
	}
	return GetMetadataFields200JSONResponse(out), nil
}

func (s *Server) GetItemPermissions(ctx context.Context, req GetItemPermissionsRequestObject) (GetItemPermissionsResponseObject, error) {
	uc := userCtx(ctx)
	may, err := s.svc.Ingest.MayCurateItem(ctx, uc, string(req.Pid))
	if err != nil {
		return nil, err
	}
	return GetItemPermissions200JSONResponse(ItemPermissions{MayCurate: may}), nil
}

func (s *Server) GetItemMetadata(ctx context.Context, req GetItemMetadataRequestObject) (GetItemMetadataResponseObject, error) {
	uc := userCtx(ctx)
	d, err := s.svc.Editor.ItemMetadataFor(ctx, uc, req.Pid)
	if err != nil {
		return nil, err
	}
	return GetItemMetadata200JSONResponse(s.itemMetadataJSON(d)), nil
}

// --- scalar edits -----------------------------------------------------------------

func (s *Server) EditItemMetadata(ctx context.Context, req EditItemMetadataRequestObject) (EditItemMetadataResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	if len(req.Body.Fields) == 0 {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "a fields body is required")
	}
	out, err := s.svc.Editor.EditItemMetadata(ctx, uc, req.Pid, req.Body.Fields,
		editParams(req.Body.WriteBack, req.Body.Lock, req.Body.Force))
	if err != nil {
		return nil, err
	}
	return EditItemMetadata200JSONResponse(s.editResultJSON(ctx, uc, out)), nil
}

// CommitItemMetadata runs a whole staged editor draft in one request.
//
// Gated per item exactly like the sequential parts it orchestrates:
// administrators, or the user whose upload brought the item in. It is
// not the bulk edit and does not carry that operation's admin-only
// gate.
//
// A part refused mid-way is a 200 carrying that part's refusal, not a
// 4xx: the write-back failures the earlier parts accumulated are what
// the editor's banner is made of, and a status code would discard them.
// The refusals below are for a request that commits nothing at all.
func (s *Server) CommitItemMetadata(ctx context.Context, req CommitItemMetadataRequestObject) (CommitItemMetadataResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	out, err := s.svc.Editor.CommitItemMetadata(ctx, uc, req.Pid, metadataCommitDTO(*req.Body))
	if err != nil {
		return nil, err
	}
	return CommitItemMetadata200JSONResponse(s.commitResultJSON(ctx, uc, out)), nil
}

// metadataCommitDTO reads the wire body into the service's staged-parts
// shape. The pointer fields stay pointers: an absent chapter list and an
// empty one mean different things, and so do an absent release status
// and a cleared one.
func metadataCommitDTO(b MetadataCommit) service.MetadataCommitDTO {
	out := service.MetadataCommitDTO{
		ClearLyrics: derefBool(b.ClearLyrics),
		Unofficial:  b.Unofficial,
		Params:      editParams(b.WriteBack, b.Lock, b.Force),
	}
	if b.Fields != nil {
		out.Fields = *b.Fields
	}
	if b.Credits != nil {
		for _, c := range *b.Credits {
			out.Credits = append(out.Credits, service.CommitCreditsDTO{Role: c.Role, Names: c.Names})
		}
	}
	if b.Lyrics != nil {
		out.Lyrics = &service.CommitLyricsDTO{
			LRC: deref(b.Lyrics.Lrc), Plain: deref(b.Lyrics.Plain),
		}
	}
	if b.Chapters != nil {
		marks := make([]service.ChapterMark, 0, len(*b.Chapters))
		for _, ch := range *b.Chapters {
			marks = append(marks, chapterMarkDTO(ch))
		}
		out.Chapters = &marks
	}
	if b.TagSets != nil {
		out.TagSets = *b.TagSets
	}
	if b.TagRemoves != nil {
		out.TagRemoves = *b.TagRemoves
	}
	if b.Trim != nil {
		out.Trim = &service.TrimDTO{StartMS: b.Trim.StartMs, EndMS: b.Trim.EndMs}
	}
	return out
}

// commitResultJSON is the compound commit's envelope, assembled the way
// the bulk edit's is.
func (s *Server) commitResultJSON(ctx context.Context, uc *service.UserCtx, out service.MetadataCommitOutcomeDTO) MetadataCommitResult {
	result := MetadataCommitResult{Parts: make([]MetadataCommitPart, 0, len(out.Parts))}
	for _, p := range out.Parts {
		part := MetadataCommitPart{
			Part:   MetadataCommitPartPart(p.Part),
			Status: MetadataCommitPartStatus(p.Status),
		}
		if p.Detail != "" {
			part.Detail = new(p.Detail)
		}
		if p.Refusal != nil {
			refusal := s.partRefusal(p.Refusal)
			part.Refusal = &refusal
		}
		result.Parts = append(result.Parts, part)
	}
	if fs := s.writeBackFailuresJSON(ctx, uc, out.Failures); len(fs) > 0 {
		result.WriteBackFailures = &fs
	}
	if len(out.Warnings) > 0 {
		result.Warnings = &out.Warnings
	}
	return result
}

// chapterMarkDTO reads one wire chapter into the service's form. Shared
// by the chapters endpoint and the compound commit, so the two cannot
// read a chapter differently.
func chapterMarkDTO(ch ChapterMark) service.ChapterMark {
	return service.ChapterMark{
		Index:   ch.Index,
		Title:   deref(ch.Title),
		StartMS: ch.StartMs,
		EndMS:   derefInt64(ch.EndMs),
	}
}

// partRefusal is the answer a part's own endpoint gives its error, without
// the status, so a refusal reads the same on either save path.
func (s *Server) partRefusal(err error) Error {
	if s.handedOff(err) {
		err = maintenanceAnswer()
	}
	answer := answerTo(err)
	body := Error{Code: answer.Code, Message: answer.Message}
	if len(answer.Params) > 0 {
		body.Params = &answer.Params
	}
	return body
}

// SetItemTrim gives a track a start and an end inside its own file, under
// the gate of the other item edits.
func (s *Server) SetItemTrim(ctx context.Context, req SetItemTrimRequestObject) (SetItemTrimResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	if err := s.svc.Editor.SetTrim(ctx, uc, req.Pid, service.TrimDTO{StartMS: req.Body.StartMs, EndMS: req.Body.EndMs}); err != nil {
		return nil, err
	}
	return SetItemTrim204Response{}, nil
}

func (s *Server) BulkEditMetadata(ctx context.Context, req BulkEditMetadataRequestObject) (BulkEditMetadataResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	if len(req.Body.ItemPids) == 0 {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "itemPids are required")
	}
	p := service.BulkEditParams{
		WriteBack: derefBool(req.Body.WriteBack), SkipLocked: derefBool(req.Body.SkipLocked), Force: derefBool(req.Body.Force),
	}
	if req.Body.Fields != nil {
		p.Fields = *req.Body.Fields
	}
	if g := req.Body.Genres; g != nil {
		p.Genres = genreChange(g.Add, g.Remove)
	}
	out, err := s.svc.Editor.BulkEditMetadata(ctx, uc, req.Body.ItemPids, p)
	if err != nil {
		return nil, err
	}
	return BulkEditMetadata200JSONResponse(s.bulkEditJSON(ctx, uc, out)), nil
}

func genreChange(add, remove *[]string) service.GenreChange {
	var g service.GenreChange
	if add != nil {
		g.Add = *add
	}
	if remove != nil {
		g.Remove = *remove
	}
	return g
}

func (s *Server) bulkEditJSON(ctx context.Context, uc *service.UserCtx, out service.BulkEditOutcomeDTO) BulkEditResult {
	result := BulkEditResult{Edited: out.Edited, Skipped: out.Skipped}
	if fs := s.writeBackFailuresJSON(ctx, uc, out.Failures); len(fs) > 0 {
		result.WriteBackFailures = &fs
	}
	if out.ResultingAlbumPID != "" {
		result.ResultingAlbumPid = &out.ResultingAlbumPID
	}
	return result
}

// EditAlbumGenres changes the genres of an album's tracks, for whoever may
// curate the album.
func (s *Server) EditAlbumGenres(ctx context.Context, req EditAlbumGenresRequestObject) (EditAlbumGenresResponseObject, error) {
	uc := userCtx(ctx)
	if err := s.requireAlbumCurator(ctx, uc, req.Pid); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	out, err := s.svc.Editor.EditAlbumGenres(ctx, uc, req.Pid, genreChange(req.Body.Add, req.Body.Remove),
		editParams(req.Body.WriteBack, req.Body.Lock, req.Body.Force))
	if err != nil {
		return nil, err
	}
	return EditAlbumGenres200JSONResponse(s.bulkEditJSON(ctx, uc, out)), nil
}

// --- credits ----------------------------------------------------------------------

func (s *Server) SetItemCredits(ctx context.Context, req SetItemCreditsRequestObject) (SetItemCreditsResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	if req.Body.Role == "" {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "a role body is required")
	}
	out, err := s.svc.Editor.SetItemCredits(ctx, uc, req.Pid, req.Body.Role, req.Body.Names,
		editParams(req.Body.WriteBack, req.Body.Lock, req.Body.Force))
	if err != nil {
		return nil, err
	}
	return SetItemCredits200JSONResponse(s.editResultJSON(ctx, uc, out)), nil
}

// --- lyrics -----------------------------------------------------------------------

func (s *Server) SetItemLyrics(ctx context.Context, req SetItemLyricsRequestObject) (SetItemLyricsResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	out, err := s.svc.Editor.SetItemLyrics(ctx, uc, req.Pid, deref(req.Body.Lrc), deref(req.Body.Plain),
		editParams(req.Body.WriteBack, req.Body.Lock, req.Body.Force))
	if err != nil {
		return nil, err
	}
	return SetItemLyrics200JSONResponse(s.editResultJSON(ctx, uc, out)), nil
}

func (s *Server) ClearItemLyrics(ctx context.Context, req ClearItemLyricsRequestObject) (ClearItemLyricsResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	out, err := s.svc.Editor.ClearItemLyrics(ctx, uc, req.Pid,
		service.MetadataEditParams{WriteBack: derefBool(req.Params.WriteBack)})
	if err != nil {
		return nil, err
	}
	// A 204 carries no body to name a sidecar that stayed.
	for _, f := range out.Failures {
		s.log.Warn("clearing lyrics: the sidecar stayed", "item", req.Pid, "reason", f.Reason)
	}
	return ClearItemLyrics204Response{}, nil
}

// --- chapters ---------------------------------------------------------------------

func (s *Server) SetBookChapters(ctx context.Context, req SetBookChaptersRequestObject) (SetBookChaptersResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	chapters := make([]service.ChapterMark, 0, len(req.Body.Chapters))
	for _, ch := range req.Body.Chapters {
		chapters = append(chapters, chapterMarkDTO(ch))
	}
	out, err := s.svc.Editor.SetBookChapters(ctx, uc, req.Pid, chapters,
		boolOr(req.Body.Lock, true), derefBool(req.Body.Force))
	if err != nil {
		return nil, err
	}
	return SetBookChapters200JSONResponse(s.editResultJSON(ctx, uc, out)), nil
}

// --- artwork ----------------------------------------------------------------------

// readArtworkBody buffers the raw image body, one byte past the cap so
// the service can reject oversize uploads without unbounded buffering.
func readArtworkBody(body io.Reader) ([]byte, error) {
	if body == nil {
		return nil, nil
	}
	return io.ReadAll(io.LimitReader(body, artworkByteLimit+1))
}

func (s *Server) SetItemArtwork(ctx context.Context, req SetItemArtworkRequestObject) (SetItemArtworkResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	// Reject a bad role before buffering up to 16 MiB of image body.
	if req.Params.Role != nil && !req.Params.Role.Valid() {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "unknown art role")
	}
	raw, err := readArtworkBody(req.Body)
	if err != nil {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "reading the image body failed")
	}
	out, err := s.svc.Editor.SetItemArtwork(ctx, uc, req.Pid, enumStr(req.Params.Role), raw,
		derefBool(req.Params.WriteBack), boolOr(req.Params.Lock, true))
	if err != nil {
		return nil, err
	}
	return SetItemArtwork200JSONResponse(s.editResultJSON(ctx, uc, out)), nil
}

func (s *Server) ClearItemArtwork(ctx context.Context, req ClearItemArtworkRequestObject) (ClearItemArtworkResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	if err := s.svc.Editor.ClearItemArtwork(ctx, uc, req.Pid, enumStr(req.Params.Role)); err != nil {
		return nil, err
	}
	return ClearItemArtwork204Response{}, nil
}

// entityArtworkPermitted is the API-side gate on the entity-artwork
// surface, one answer for the set, clear, and pin endpoints. Catalog
// entities are administrators-only, with two exceptions: a playlist
// cover is its owner's (the service enforces ownership, and the pin
// endpoints refuse the type outright with the documented
// invalid-request, so nothing owner-pinnable leaks through the wider
// gate), and a podcast show's cover belongs to whoever curates shows,
// which is ManagePodcasts as well as administrators - pin included,
// because the pin is what keeps a hand-set cover from being refetched
// by the next feed sync.
func entityArtworkPermitted(uc *service.UserCtx, entityType string) bool {
	switch {
	case uc.Admin:
		return true
	case service.EntityArtworkOwned(entityType):
		return true
	case entityType == "podcast":
		return uc.ManagePodcasts
	}
	return false
}

// entityArtworkRefusal names who the entity-artwork gate admits for
// the type, for the forbidden body.
func entityArtworkRefusal(entityType string) string {
	if entityType == "podcast" {
		return "administrators, or an account that may manage podcasts"
	}
	return "administrators only"
}

func (s *Server) SetEntityArtwork(ctx context.Context, req SetEntityArtworkRequestObject) (SetEntityArtworkResponseObject, error) {
	uc := userCtx(ctx)
	if !entityArtworkPermitted(uc, string(req.EntityType)) {
		return nil, refuse(http.StatusForbidden, "forbidden", entityArtworkRefusal(string(req.EntityType)))
	}
	// Reject a bad role before buffering up to 16 MiB of image body.
	if req.Params.Role != nil && !req.Params.Role.Valid() {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "unknown art role")
	}
	raw, err := readArtworkBody(req.Body)
	if err != nil {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "reading the image body failed")
	}
	out, err := s.svc.Editor.SetEntityArtwork(ctx, uc, string(req.EntityType), req.EntityPid, enumStr(req.Params.Role), raw,
		derefBool(req.Params.WriteBack))
	if err != nil {
		return nil, err
	}
	return SetEntityArtwork200JSONResponse(s.editResultJSON(ctx, uc, out)), nil
}

func (s *Server) ClearEntityArtwork(ctx context.Context, req ClearEntityArtworkRequestObject) (ClearEntityArtworkResponseObject, error) {
	uc := userCtx(ctx)
	if !entityArtworkPermitted(uc, string(req.EntityType)) {
		return nil, refuse(http.StatusForbidden, "forbidden", entityArtworkRefusal(string(req.EntityType)))
	}
	if req.Params.Role != nil && !req.Params.Role.Valid() {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "unknown art role")
	}
	if err := s.svc.Editor.ClearEntityArtwork(ctx, uc, string(req.EntityType), req.EntityPid, enumStr(req.Params.Role), derefBool(req.Params.Lock)); err != nil {
		return nil, err
	}
	return ClearEntityArtwork204Response{}, nil
}

// GetEntityArtworkLock and SetEntityArtworkLock share the entity-
// artwork gate deliberately: the podcast arm carries into the pin, and
// the playlist exemption it also admits is refused outright by the
// service (the documented invalid-request), so no owner ever pins.

func (s *Server) GetEntityArtworkLock(ctx context.Context, req GetEntityArtworkLockRequestObject) (GetEntityArtworkLockResponseObject, error) {
	uc := userCtx(ctx)
	if !entityArtworkPermitted(uc, string(req.EntityType)) {
		return nil, refuse(http.StatusForbidden, "forbidden", entityArtworkRefusal(string(req.EntityType)))
	}
	locked, err := s.svc.Editor.EntityArtworkLock(ctx, uc, string(req.EntityType), req.EntityPid, enumStr(req.Params.Role))
	if err != nil {
		return nil, err
	}
	return GetEntityArtworkLock200JSONResponse(ArtworkLock{
		Locked:     locked.Locked,
		RoleLocked: new(locked.RoleLocked),
	}), nil
}

func (s *Server) SetEntityArtworkLock(ctx context.Context, req SetEntityArtworkLockRequestObject) (SetEntityArtworkLockResponseObject, error) {
	uc := userCtx(ctx)
	if !entityArtworkPermitted(uc, string(req.EntityType)) {
		return nil, refuse(http.StatusForbidden, "forbidden", entityArtworkRefusal(string(req.EntityType)))
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	locked, err := s.svc.Editor.SetEntityArtworkLock(ctx, uc, string(req.EntityType), req.EntityPid, enumStr(req.Params.Role), req.Body.Locked)
	if err != nil {
		return nil, err
	}
	return SetEntityArtworkLock200JSONResponse(ArtworkLock{
		Locked:     locked.Locked,
		RoleLocked: new(locked.RoleLocked),
	}), nil
}

func (s *Server) RefreshEntityArtwork(ctx context.Context, req RefreshEntityArtworkRequestObject) (RefreshEntityArtworkResponseObject, error) {
	uc := userCtx(ctx)
	if !entityArtworkPermitted(uc, string(req.EntityType)) {
		return nil, refuse(http.StatusForbidden, "forbidden", entityArtworkRefusal(string(req.EntityType)))
	}
	got, err := s.svc.Editor.RefreshEntityArtwork(ctx, uc, string(req.EntityType), req.EntityPid,
		req.Body != nil && derefBool(req.Body.Replace), req.Body != nil && derefBool(req.Body.WriteBack))
	if err != nil {
		return nil, err
	}
	out := ArtworkRefresh{Outcome: got.Outcome}
	if got.Provider != "" {
		out.Provider, out.ProviderName = new(got.Provider), new(s.svc.Enrichment.ProviderName(got.Provider))
	}
	if fs := s.writeBackFailuresJSON(ctx, uc, got.Failures); len(fs) > 0 {
		out.WriteBackFailures = &fs
	}
	return RefreshEntityArtwork200JSONResponse(out), nil
}

// --- custom tags ------------------------------------------------------------------

func (s *Server) SetItemTag(ctx context.Context, req SetItemTagRequestObject) (SetItemTagResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	out, err := s.svc.Editor.SetItemTag(ctx, uc, req.Pid, req.Key, req.Body.Values,
		editParams(req.Body.WriteBack, req.Body.Lock, req.Body.Force))
	if err != nil {
		return nil, err
	}
	res := TagEditResult{Key: out.Key, Stored: out.Stored}
	if fs := s.writeBackFailuresJSON(ctx, uc, out.Failures); len(fs) > 0 {
		res.WriteBackFailures = &fs
	}
	return SetItemTag200JSONResponse(res), nil
}

func (s *Server) ClearItemTag(ctx context.Context, req ClearItemTagRequestObject) (ClearItemTagResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	out, err := s.svc.Editor.ClearItemTag(ctx, uc, req.Pid, req.Key,
		service.MetadataEditParams{WriteBack: derefBool(req.Params.WriteBack)})
	if err != nil {
		return nil, err
	}
	// A 204 carries no body to name the files a write-back missed; the
	// health rule lists them.
	for _, f := range out.Failures {
		s.log.Warn("clearing a custom tag: a file kept it", "item", req.Pid, "key", req.Key, "reason", f.Reason)
	}
	return ClearItemTag204Response{}, nil
}

// --- acquisition ------------------------------------------------------------------

// The origin verbs mirror the custom-tag pair beside them: the same
// curate gate, the same not-found sentence, and the same field-locked
// answer, because the origin is one more curated field with a lock of its
// own. What differs is the replacement rule the schema documents - the
// four editable columns are written as sent, absent meaning cleared -
// which is the whole reason a correction is possible at all.

func (s *Server) SetItemAcquisition(ctx context.Context, req SetItemAcquisitionRequestObject) (SetItemAcquisitionResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	edit := service.AcquisitionEdit{
		SourceType: req.Body.SourceType,
		SourceURL:  req.Body.SourceUrl,
		SourceID:   deref(req.Body.SourceId),
		Provider:   deref(req.Body.Provider),
	}
	if req.Body.AcquiredAt != nil {
		edit.AcquiredAt = *req.Body.AcquiredAt
	}
	out, err := s.svc.Editor.SetItemAcquisition(ctx, uc, req.Pid, edit, service.MetadataEditParams{
		WriteBack: derefBool(req.Body.WriteBack),
		Lock:      boolOr(req.Body.Lock, true),
		Force:     derefBool(req.Body.Force),
	})
	if err != nil {
		return nil, err
	}
	return SetItemAcquisition200JSONResponse(s.editResultJSON(ctx, uc, out)), nil
}

func (s *Server) ClearItemAcquisition(ctx context.Context, req ClearItemAcquisitionRequestObject) (ClearItemAcquisitionResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	out, err := s.svc.Editor.ClearItemAcquisition(ctx, uc, req.Pid, service.MetadataEditParams{
		WriteBack: derefBool(req.Params.WriteBack),
		Lock:      boolOr(req.Params.Lock, true),
		Force:     derefBool(req.Params.Force),
	})
	if err != nil {
		return nil, err
	}
	return ClearItemAcquisition200JSONResponse(s.editResultJSON(ctx, uc, out)), nil
}

// --- locks ------------------------------------------------------------------------

func (s *Server) SetItemLocks(ctx context.Context, req SetItemLocksRequestObject) (SetItemLocksResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	if len(req.Body.Fields) == 0 {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "a fields body is required")
	}
	locked, err := s.svc.Editor.SetItemLocks(ctx, uc, req.Pid, req.Body.Fields, req.Body.Locked)
	if err != nil {
		return nil, err
	}
	return SetItemLocks200JSONResponse(LocksResult{LockedFields: locked}), nil
}

// --- entity curation --------------------------------------------------------------

// requireAlbumCurator refuses a caller who may not change an album's own
// facts, and answers not-found first for an album they cannot see.
func (s *Server) requireAlbumCurator(ctx context.Context, uc *service.UserCtx, albumPid string) error {
	if uc.Admin {
		return nil
	}
	if err := s.svc.Reads.CheckAlbum(ctx, uc, albumPid); err != nil {
		return err
	}
	if !s.svc.Ingest.CanCurateAlbum(ctx, uc, albumPid) {
		return refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose uploads brought in every track on the album")
	}
	return nil
}

// uploaderAlbumField reports whether an uploader may change the field on
// an album that is theirs. The release id can merge the album into one
// that is not, and the sort name files it for everybody.
func uploaderAlbumField(name string) bool {
	switch name {
	case "barcode", "label", "catalog_number", "media", "country":
		return true
	}
	return false
}

// EditEntity is for administrators, and on an album for whoever may curate
// it, in the fields uploaderAlbumField names.
func (s *Server) EditEntity(ctx context.Context, req EditEntityRequestObject) (EditEntityResponseObject, error) {
	var fields []string
	if req.Body != nil {
		fields = slices.Collect(maps.Keys(req.Body.Edits))
	}
	if err := s.requireEntityEditor(ctx, req.EntityType, req.EntityPid, fields); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	if len(req.Body.Edits) == 0 {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "an edits body is required")
	}
	out, err := s.svc.Editor.EditEntity(ctx, string(req.EntityType), req.EntityPid, req.Body.Edits,
		editParams(req.Body.WriteBack, req.Body.Lock, req.Body.Force))
	if err != nil {
		return nil, err
	}
	return EditEntity200JSONResponse(s.editResultJSON(ctx, userCtx(ctx), out)), nil
}

// SetEntityLocks is for whoever may edit the fields: an administrator, and on
// an album its curator, in the fields uploaderAlbumField names.
func (s *Server) SetEntityLocks(ctx context.Context, req SetEntityLocksRequestObject) (SetEntityLocksResponseObject, error) {
	var fields []string
	if req.Body != nil {
		fields = req.Body.Fields
	}
	if err := s.requireEntityEditor(ctx, req.EntityType, req.EntityPid, fields); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	locked, err := s.svc.Editor.SetEntityLocks(ctx, string(req.EntityType), req.EntityPid, req.Body.Fields, req.Body.Locked)
	if err != nil {
		return nil, err
	}
	return SetEntityLocks200JSONResponse(LocksResult{LockedFields: locked}), nil
}

// requireEntityEditor refuses a caller who may not change fields of an entity.
func (s *Server) requireEntityEditor(ctx context.Context, et EntityType, pid string, fields []string) error {
	uc := userCtx(ctx)
	if et != EntityTypeAlbum {
		return requireAdmin(ctx)
	}
	if err := s.requireAlbumCurator(ctx, uc, pid); err != nil {
		return err
	}
	if !uc.Admin && slices.ContainsFunc(fields, func(f string) bool { return !uploaderAlbumField(f) }) {
		return refuse(http.StatusForbidden, "forbidden",
			"only the barcode, label, catalog number, media and country of an album are its uploader's to change")
	}
	return nil
}

// ListTagsOwed answers anybody, each for what they can see.
func (s *Server) ListTagsOwed(ctx context.Context, req ListTagsOwedRequestObject) (ListTagsOwedResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody()
	}
	owed, err := s.svc.Editor.TagsOwed(ctx, userCtx(ctx), req.Body.Pids)
	if err != nil {
		return nil, err
	}
	out := TagsOwedList{Owed: make([]TagsOwed, 0, len(owed))}
	for _, o := range owed {
		out.Owed = append(out.Owed, TagsOwed{Pid: o.PID, Keys: append([]string{}, o.Keys...), Unwritten: o.Unwritten})
	}
	return ListTagsOwed200JSONResponse(out), nil
}

// FillAlbumFromRelease fills an album in from the release its id names, for
// whoever may curate it.
func (s *Server) FillAlbumFromRelease(ctx context.Context, req FillAlbumFromReleaseRequestObject) (FillAlbumFromReleaseResponseObject, error) {
	uc := userCtx(ctx)
	if err := s.requireAlbumCurator(ctx, uc, req.Pid); err != nil {
		return nil, err
	}
	out, err := s.svc.Ingest.FillAlbum(ctx, req.Pid, req.Body != nil && boolOr(req.Body.WriteBack, false))
	if err != nil {
		return nil, err
	}
	res := AlbumFill{Filled: append([]string{}, out.Filled...), Unanswered: out.Unanswered}
	if out.UnknownRelease {
		res.UnknownRelease = new(true)
	}
	if out.CreditsUnanswered {
		res.CreditsUnanswered = new(true)
	}
	if fs := s.writeBackFailuresJSON(ctx, uc, out.Failures); len(fs) > 0 {
		res.WriteBackFailures = &fs
	}
	return FillAlbumFromRelease200JSONResponse(res), nil
}

// RenameEntity moves a whole entity onto new keying values. The
// refusals are upstream's and arrive as sentences worth showing: a
// field outside the rung's vocabulary and an empty name as 400, a
// locked member as 409 field-locked, and the coverage refusals (members
// landing apart, an archived member, a group titled apart) as 409
// conflict.
func (s *Server) RenameEntity(ctx context.Context, req RenameEntityRequestObject) (RenameEntityResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	out, err := s.svc.Editor.RenameEntity(ctx, string(req.EntityType), req.EntityPid, req.Body.Fields,
		editParams(req.Body.WriteBack, req.Body.Lock, req.Body.Force))
	if err != nil {
		return nil, err
	}
	res := EntityRenameResult{
		EntityPid: out.EntityPID,
		Outcome:   EntityRenameResultOutcome(out.Outcome),
		Members:   out.Members,
		Credits:   out.Credits,
	}
	if out.MergedInto != "" {
		res.MergedInto = new(out.MergedInto)
	}
	if len(out.MovedAlbums) > 0 {
		moved := append([]string{}, out.MovedAlbums...)
		res.MovedAlbums = &moved
	}
	res.Folded = foldedJSON(out.Folded)
	if fs := s.writeBackFailuresJSON(ctx, uc, out.Failures); len(fs) > 0 {
		res.Failures = &fs
	}
	return RenameEntity200JSONResponse(res), nil
}

func (s *Server) GetEntityCuration(ctx context.Context, req GetEntityCurationRequestObject) (GetEntityCurationResponseObject, error) {
	uc := userCtx(ctx)
	cur, err := s.svc.Editor.EntityCurationFor(ctx, uc, string(req.EntityType), req.EntityPid)
	if err != nil {
		return nil, err
	}
	out := EntityCuration{Curated: make([]EntityCuratedField, 0, len(cur.Curated)), Values: cur.Values}
	if cur.NamesOwed > 0 {
		out.NamesOwed = new(cur.NamesOwed)
	}
	for _, r := range cur.Curated {
		cf := EntityCuratedField{Field: r.Field, Source: r.Source, Locked: r.Locked}
		cf.Provider, cf.ProviderName = s.providerJSON(r.Provider)
		cf.LockSource, cf.LockProvider, cf.LockProviderName = s.lockHolderJSON(r.LockSource, r.LockProvider)
		if r.Value != "" {
			cf.Value = new(r.Value)
		}
		if !r.UpdatedAt.IsZero() {
			cf.UpdatedAt = new(r.UpdatedAt)
		}
		out.Curated = append(out.Curated, cf)
	}
	return GetEntityCuration200JSONResponse(out), nil
}

// --- detach -------------------------------------------------------------------------

// SetItemKind starts a kind change, answering its job at once.
func (s *Server) SetItemKind(ctx context.Context, req SetItemKindRequestObject) (SetItemKindResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	job, err := s.svc.Reads.SetItemsKind(ctx, uc, req.Body.Pids, string(req.Body.MediaType), derefBool(req.Body.WriteBack))
	if err != nil {
		return nil, err
	}
	return SetItemKind202JSONResponse(jobJSON(job)), nil
}

// DetachItem pulls one track off its mbid-pinned release. Curate-gated
// like every item mutation beside it.
func (s *Server) DetachItem(ctx context.Context, req DetachItemRequestObject) (DetachItemResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	writeBack := false
	if req.Body != nil {
		writeBack = boolOr(req.Body.WriteBack, false)
	}
	out, err := s.svc.Editor.DetachItem(ctx, uc, req.Pid, writeBack)
	if err != nil {
		return nil, err
	}
	res := DetachResult{ItemPid: out.ItemPID}
	if out.OldAlbumPID != "" {
		res.OldAlbumPid = new(out.OldAlbumPID)
	}
	if out.NewAlbumPID != "" {
		res.NewAlbumPid = new(out.NewAlbumPID)
	}
	if out.NewReleaseGroupPID != "" {
		res.NewReleaseGroupPid = new(out.NewReleaseGroupPID)
	}
	if out.StripsOwed > 0 {
		res.StripsOwed = new(out.StripsOwed)
	}
	if out.ValuesOwed > 0 {
		res.ValuesOwed = new(out.ValuesOwed)
	}
	if out.ReadOnly {
		res.ReadOnly = new(true)
	}
	if fs := s.writeBackFailuresJSON(ctx, uc, out.Failures); len(fs) > 0 {
		res.Failures = &fs
	}
	return DetachItem200JSONResponse(res), nil
}

// --- release status ---------------------------------------------------------------

func (s *Server) SetReleaseStatus(ctx context.Context, req SetReleaseStatusRequestObject) (SetReleaseStatusResponseObject, error) {
	uc := userCtx(ctx)
	if !s.svc.Ingest.CanCurateItem(ctx, uc, string(req.Pid)) {
		return nil, refuse(http.StatusForbidden, "forbidden", "administrators, or the user whose upload brought the item in")
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	out, err := s.svc.Editor.SetReleaseStatus(ctx, uc, req.Pid, req.Body.Unofficial,
		service.MetadataEditParams{WriteBack: derefBool(req.Body.WriteBack)})
	if err != nil {
		return nil, err
	}
	return SetReleaseStatus200JSONResponse(s.editResultJSON(ctx, uc, out)), nil
}
