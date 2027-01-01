package api

import (
	"context"
	"net/http"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// Review queue handlers: listing, evidence, decisions, calibration.

func reviewEntryJSON(e service.ReviewEntryDTO) ReviewEntry {
	out := ReviewEntry{
		Id:          e.ID,
		Kind:        e.Kind,
		Status:      e.Status,
		MediaType:   MediaType(e.MediaType),
		Origin:      e.Origin,
		TrackCount:  e.TrackCount,
		Identifying: e.Identifying,
		CreatedAt:   e.CreatedAt,
	}
	if e.Title != "" {
		out.Title = new(e.Title)
	}
	if e.Artist != "" {
		out.Artist = new(e.Artist)
	}
	if e.LibraryPID != "" {
		out.LibraryPid = new(e.LibraryPID)
	}
	if e.UploadedBy != "" {
		out.UploadedBy = new(e.UploadedBy)
	}
	if e.AppliedMBID != "" {
		out.AppliedMbid = new(e.AppliedMBID)
	}
	if !e.DecidedAt.IsZero() {
		out.DecidedAt = new(e.DecidedAt)
	}
	if e.DecidedBy != "" {
		out.DecidedBy = new(e.DecidedBy)
	}
	if e.DuplicateCount > 0 {
		out.DuplicateCount = new(e.DuplicateCount)
	}
	if e.Revertible {
		out.Revertible = new(true)
	}
	if e.IdentifyState != "" {
		out.IdentifyState = new(e.IdentifyState)
	}
	if e.IdentifyFailure != "" {
		out.IdentifyFailure = new(e.IdentifyFailure)
	}
	out.FiledName = reviewNameJSON(e.FiledName)
	if o := e.CoverOwed; o != nil {
		out.CoverOwed = &CoverOwed{}
		setOpt(&out.CoverOwed.Provider, o.Provider)
		setOpt(&out.CoverOwed.ProviderName, o.ProviderName)
		if !o.NextTryAt.IsZero() {
			out.CoverOwed.NextTryAt = new(o.NextTryAt)
		}
	}
	// The catalog cover the entry names (the album or book staged files
	// join, or once filed its first item or the book its parts joined),
	// else the entry's own rendition of what its staged files carry.
	if e.ArtPID != "" {
		out.ArtUrl = artURL(e.ArtPID, e.ArtHash)
	} else {
		out.ArtUrl = reviewEntryArtURL(e.ID, e.ArtHash)
	}
	if e.Best != nil {
		out.Best = &CandidateSummary{
			Mbid: e.Best.MBID, Title: e.Best.Title, Artist: e.Best.Artist,
			SimilarityPct: e.Best.SimilarityPct,
		}
		if e.Best.Year > 0 {
			out.Best.Year = new(e.Best.Year)
		}
		out.Best.InLibrary = inLibraryJSON(e.Best.InLibrary)
	}
	return out
}

// inLibraryJSON is what the library holds of a candidate's album, nil for
// nothing.
func inLibraryJSON(in *service.InLibraryDTO) *CandidateInLibrary {
	if in == nil {
		return nil
	}
	out := &CandidateInLibrary{Match: in.Match, TrackCount: in.TrackCount}
	if in.HeldTracks > 0 {
		out.HeldTracks = new(in.HeldTracks)
	}
	return out
}

// reviewSearchJSON maps an entry's last search, dropping empties.
func reviewSearchJSON(s *service.ReviewSearchDTO) *ReviewSearch {
	if s == nil {
		return nil
	}
	out := &ReviewSearch{Outcome: s.Outcome, Count: s.Count, Unchanged: s.Unchanged, EndedAt: s.EndedAt}
	for _, f := range []struct {
		to   **string
		from string
	}{
		{&out.Provider, s.Provider}, {&out.ProviderName, s.ProviderName},
		{&out.Artist, s.Artist}, {&out.Album, s.Album}, {&out.Title, s.Title},
	} {
		if f.from != "" {
			*f.to = new(f.from)
		}
	}
	return out
}

func (s *Server) ListReviewQueue(ctx context.Context, req ListReviewQueueRequestObject) (ListReviewQueueResponseObject, error) {
	uc := userCtx(ctx)
	limit, err := pageLimit(req.Params.Limit, 50, 200)
	if err != nil {
		return nil, err
	}
	entries, next, err := s.svc.Ingest.ListReviewQueue(ctx, uc, deref(req.Params.Status), deref(req.Params.Cursor), limit)
	if err != nil {
		return nil, err
	}
	page := ReviewEntryPage{Entries: make([]ReviewEntry, 0, len(entries))}
	for _, e := range entries {
		page.Entries = append(page.Entries, reviewEntryJSON(e))
	}
	if next != "" {
		page.NextCursor = new(next)
	}
	return ListReviewQueue200JSONResponse(page), nil
}

func (s *Server) GetReviewEntry(ctx context.Context, req GetReviewEntryRequestObject) (GetReviewEntryResponseObject, error) {
	uc := userCtx(ctx)
	detail, err := s.svc.Ingest.GetReviewEntry(ctx, uc, string(req.EntryId))
	if err != nil {
		return nil, err
	}
	return GetReviewEntry200JSONResponse(reviewDetailJSON(detail)), nil
}

func reviewDetailJSON(d service.ReviewDetailDTO) ReviewEntryDetail {
	base := reviewEntryJSON(d.ReviewEntryDTO)
	out := ReviewEntryDetail{
		Id: base.Id, Kind: base.Kind, Status: base.Status, MediaType: base.MediaType,
		Origin: base.Origin, TrackCount: base.TrackCount, Identifying: base.Identifying,
		CreatedAt: base.CreatedAt, Title: base.Title, Artist: base.Artist,
		LibraryPid: base.LibraryPid, UploadedBy: base.UploadedBy, AppliedMbid: base.AppliedMbid,
		DecidedAt: base.DecidedAt, DecidedBy: base.DecidedBy, Best: base.Best,
		DuplicateCount:  base.DuplicateCount,
		Revertible:      base.Revertible,
		IdentifyState:   base.IdentifyState,
		IdentifyFailure: base.IdentifyFailure,
		FiledName:       base.FiledName,
		CoverOwed:       base.CoverOwed,
		ArtUrl:          base.ArtUrl,
		Tracks:          make([]ReviewTrack, 0, len(d.Tracks)),
		Candidates:      make([]ReviewCandidate, 0, len(d.Candidates)),
	}
	if d.UploadedByName != "" {
		out.UploadedByName = new(d.UploadedByName)
	}
	if d.Returned {
		out.Returned = new(true)
	}
	if d.IdentifyDeclined {
		out.IdentifyDeclined = new(true)
	}
	if d.MediumFixed {
		out.MediumFixed = new(true)
	}
	if d.AcceptBestWithheld != "" {
		out.AcceptBestWithheld = new(ReviewEntryDetailAcceptBestWithheld(d.AcceptBestWithheld))
	}
	if len(d.Warnings) > 0 {
		out.Warnings = &d.Warnings
	}
	if d.ApplyFailed != "" {
		out.ApplyFailed = new(d.ApplyFailed)
	}
	out.LastSearch = reviewSearchJSON(d.LastSearch)
	out.IdentifyOverride = identifyRequestJSON(d.Override)
	out.Suggested = identifyRequestJSON(d.Suggested)
	out.SuggestedName = reviewNameJSON(d.SuggestedName)
	for _, t := range d.Tracks {
		rt := ReviewTrack{Path: t.Path, Title: t.Title, DurationMs: t.DurationMS}
		if t.PID != "" {
			rt.Pid = new(t.PID)
		}
		if t.Artist != "" {
			rt.Artist = new(t.Artist)
		}
		if t.TrackNo > 0 {
			rt.TrackNo = new(t.TrackNo)
		}
		if t.DiscNo > 0 {
			rt.DiscNo = new(t.DiscNo)
		}
		rt.Duplicate = duplicateJSON(t.Duplicate)
		if t.Joined {
			rt.Joined = new(true)
		}
		if t.Gone {
			rt.Gone = new(true)
		}
		out.Tracks = append(out.Tracks, rt)
	}
	for i, c := range d.Candidates {
		rc := ReviewCandidate{
			Mbid: c.MBID, Title: c.Title, Artist: c.Artist, SimilarityPct: c.SimilarityPct,
			Pairings: make([]CandidatePairing, 0, len(c.Pairings)),
		}
		if i < len(d.CandidateArt) {
			rc.ArtUrl = reviewCandidateArtURL(d.ID, c.MBID, d.CandidateArt[i])
		}
		if i < len(d.InLibrary) {
			rc.InLibrary = inLibraryJSON(d.InLibrary[i])
		}
		if c.ReleaseGroupMBID != "" {
			rc.ReleaseGroupMbid = new(c.ReleaseGroupMBID)
		}
		if c.Year > 0 {
			rc.Year = new(c.Year)
		}
		if c.GroupYear {
			rc.GroupYear = new(true)
		}
		if c.MediaCount > 0 {
			rc.MediaCount = new(c.MediaCount)
		}
		if c.TrackCount > 0 {
			rc.TrackCount = new(c.TrackCount)
		}
		if c.Country != "" {
			rc.Country = new(c.Country)
		}
		if c.Label != "" {
			rc.Label = new(c.Label)
		}
		if c.CatalogNumber != "" {
			rc.CatalogNumber = new(c.CatalogNumber)
		}
		if c.Barcode != "" {
			rc.Barcode = new(c.Barcode)
		}
		if c.ReleaseGroupType != "" {
			rc.ReleaseGroupType = new(c.ReleaseGroupType)
		}
		if c.Compilation {
			rc.Compilation = new(true)
		}
		if c.Format != "" {
			rc.Format = new(c.Format)
		}
		if c.Disambiguation != "" {
			rc.Disambiguation = new(c.Disambiguation)
		}
		if c.Status != "" {
			rc.Status = new(c.Status)
		}
		if len(c.Components) > 0 {
			comps := make([]CandidateComponent, 0, len(c.Components))
			for _, comp := range c.Components {
				comps = append(comps, CandidateComponent{
					Name: comp.Name, Distance: comp.Distance, Weight: comp.Weight,
				})
			}
			rc.Components = new(comps)
		}
		for _, p := range c.Pairings {
			cp := CandidatePairing{
				TrackIndex: p.TrackIndex, Position: p.Position, Title: p.Title, Distance: p.Distance,
			}
			if p.Disc > 0 {
				cp.Disc = new(p.Disc)
			}
			if p.TrackTotal > 0 {
				cp.TrackTotal = new(p.TrackTotal)
			}
			if p.Artist != "" {
				cp.Artist = new(p.Artist)
			}
			if p.DurationMS > 0 {
				cp.DurationMs = new(p.DurationMS)
			}
			if p.RecordingMBID != "" {
				cp.RecordingMbid = new(p.RecordingMBID)
			}
			rc.Pairings = append(rc.Pairings, cp)
		}
		if len(c.MissingTitles) > 0 {
			rc.MissingTitles = new(append([]string{}, c.MissingTitles...))
		}
		if len(c.ExtraIndexes) > 0 {
			rc.ExtraTrackIndexes = new(append([]int{}, c.ExtraIndexes...))
		}
		out.Candidates = append(out.Candidates, rc)
	}
	return out
}

// reviewNameJSON maps an artist and title a track reads, dropping
// empties.
func reviewNameJSON(n *service.ReviewNameDTO) *ReviewName {
	if n == nil {
		return nil
	}
	out := &ReviewName{}
	if n.Artist != "" {
		out.Artist = new(n.Artist)
	}
	if n.Title != "" {
		out.Title = new(n.Title)
	}
	return out
}

// identifyRequestJSON maps one set of search values, dropping empties.
func identifyRequestJSON(o *service.ReviewOverrideDTO) *ReviewIdentifyRequest {
	if o == nil {
		return nil
	}
	out := &ReviewIdentifyRequest{}
	if o.Artist != "" {
		out.Artist = new(o.Artist)
	}
	if o.Album != "" {
		out.Album = new(o.Album)
	}
	if o.Title != "" {
		out.Title = new(o.Title)
	}
	return out
}

func (s *Server) DecideReviewEntry(ctx context.Context, req DecideReviewEntryRequestObject) (DecideReviewEntryResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	var mediaType string
	if req.Body.MediaType != nil {
		mediaType = string(*req.Body.MediaType)
	}
	entry, said, err := s.svc.Ingest.DecideReviewEntry(ctx, uc, string(req.EntryId),
		string(req.Body.Action), deref(req.Body.CandidateMbid), mediaType, req.Body.UseSuggested)
	if err != nil {
		return nil, err
	}
	result := ReviewDecideResult{Entry: reviewEntryJSON(entry)}
	result.Warnings, result.Notes = decisionWordsJSON(said)
	return DecideReviewEntry200JSONResponse(result), nil
}

// decisionWordsJSON is a decision's warnings and notes, each nil for none.
func decisionWordsJSON(said service.DecisionWords) (warnings, notes *[]string) {
	if len(said.Warnings) > 0 {
		warnings = &said.Warnings
	}
	if len(said.Notes) > 0 {
		notes = &said.Notes
	}
	return warnings, notes
}

func (s *Server) RevertReviewEntry(ctx context.Context, req RevertReviewEntryRequestObject) (RevertReviewEntryResponseObject, error) {
	uc := userCtx(ctx)
	entry, said, err := s.svc.Ingest.RevertReviewEntry(ctx, uc, string(req.EntryId))
	if err != nil {
		return nil, err
	}
	result := ReviewDecideResult{Entry: reviewEntryJSON(entry)}
	result.Warnings, result.Notes = decisionWordsJSON(said)
	return RevertReviewEntry200JSONResponse(result), nil
}

func (s *Server) RevertReviewBulk(ctx context.Context, req RevertReviewBulkRequestObject) (RevertReviewBulkResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	if err := bulkEntryIDs(req.Body.EntryIds); err != nil {
		return nil, err
	}
	return RevertReviewBulk200JSONResponse(bulkResultJSON(s.svc.Ingest.RevertReviewBulk(ctx, uc, req.Body.EntryIds))), nil
}

// bulkEntryIDs refuses a bulk call naming no entry or too many.
func bulkEntryIDs(ids []string) error {
	if len(ids) == 0 {
		return refuse(http.StatusBadRequest, "invalid-request", "entryIds are required")
	}
	if len(ids) > 200 {
		return refuse(http.StatusBadRequest, "invalid-request", "at most 200 entries per call")
	}
	return nil
}

func (s *Server) ReidentifyReviewEntry(ctx context.Context, req ReidentifyReviewEntryRequestObject) (ReidentifyReviewEntryResponseObject, error) {
	uc := userCtx(ctx)
	// The body is optional: sending none is how a reviewer clears an
	// override and runs the plain derivation again.
	var override service.ReviewOverrideDTO
	if req.Body != nil {
		override = service.ReviewOverrideDTO{
			Artist: deref(req.Body.Artist),
			Album:  deref(req.Body.Album),
			Title:  deref(req.Body.Title),
		}
	}
	entry, err := s.svc.Ingest.ReidentifyEntry(ctx, uc, string(req.EntryId), override)
	if err != nil {
		return nil, err
	}
	return ReidentifyReviewEntry200JSONResponse(reviewEntryJSON(entry)), nil
}

func (s *Server) DecideReviewBulk(ctx context.Context, req DecideReviewBulkRequestObject) (DecideReviewBulkResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	if err := bulkEntryIDs(req.Body.EntryIds); err != nil {
		return nil, err
	}
	outcomes := s.svc.Ingest.DecideReviewBulk(ctx, uc, req.Body.EntryIds, string(req.Body.Action))
	return DecideReviewBulk200JSONResponse(bulkResultJSON(outcomes)), nil
}

func bulkResultJSON(outcomes []service.BulkOutcome) ReviewBulkResult {
	result := ReviewBulkResult{Results: make([]ReviewBulkOutcome, 0, len(outcomes))}
	for _, o := range outcomes {
		ro := ReviewBulkOutcome{EntryId: o.EntryID, Ok: o.OK}
		if o.Error != "" {
			ro.Code, ro.Error = new(o.Code), new(o.Error)
			if len(o.Params) > 0 {
				ro.Params = new(o.Params)
			}
		}
		if o.Status != "" {
			ro.Status = new(o.Status)
		}
		if o.Revertible {
			ro.Revertible = new(true)
		}
		ro.Warnings, ro.Notes = decisionWordsJSON(o.DecisionWords)
		result.Results = append(result.Results, ro)
	}
	return result
}

func (s *Server) GetReviewStats(ctx context.Context, _ GetReviewStatsRequestObject) (GetReviewStatsResponseObject, error) {
	uc := userCtx(ctx)
	stats, err := s.svc.Ingest.ReviewStatsFor(ctx, uc)
	if err != nil {
		return nil, err
	}
	out := ReviewStats{
		Pending:             stats.Pending,
		Decided:             stats.Decided,
		Applied:             stats.Applied,
		AutoApplied:         stats.AutoApplied,
		Reverted:            stats.Reverted,
		RevertedAutoApplied: stats.RevertedAutoApplied,
	}
	if stats.Identifying > 0 {
		out.Identifying = new(stats.Identifying)
	}
	if stats.AsIs > 0 {
		out.AsIs = new(stats.AsIs)
	}
	if stats.Unofficial > 0 {
		out.Unofficial = new(stats.Unofficial)
	}
	if stats.Skipped > 0 {
		out.Skipped = new(stats.Skipped)
	}
	return GetReviewStats200JSONResponse(out), nil
}

func (s *Server) GetLibraryMatching(ctx context.Context, req GetLibraryMatchingRequestObject) (GetLibraryMatchingResponseObject, error) {
	uc := userCtx(ctx)
	matching, err := s.svc.Ingest.LibraryMatchingFor(ctx, uc, string(req.Pid))
	if err != nil {
		return nil, err
	}
	return GetLibraryMatching200JSONResponse(LibraryMatching{
		Mode:             LibraryMatchingMode(matching.Mode),
		SinglesAutoApply: matching.SinglesAutoApply,
	}), nil
}

func (s *Server) SetLibraryMatching(ctx context.Context, req SetLibraryMatchingRequestObject) (SetLibraryMatchingResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	matching := service.LibraryMatching{
		Mode:             string(req.Body.Mode),
		SinglesAutoApply: req.Body.SinglesAutoApply,
	}
	if err := s.svc.Ingest.SetLibraryMatching(ctx, uc, string(req.Pid), matching); err != nil {
		return nil, err
	}
	return SetLibraryMatching200JSONResponse(LibraryMatching{
		Mode:             req.Body.Mode,
		SinglesAutoApply: matching.SinglesAutoApply,
	}), nil
}
