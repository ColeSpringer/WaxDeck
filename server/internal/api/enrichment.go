package api

import (
	"context"
	"net/http"
	"time"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// Enrichment handlers: provider status, the whole-library pass, and the
// per-item fetch.

func (s *Server) GetEnrichmentStatus(ctx context.Context, _ GetEnrichmentStatusRequestObject) (GetEnrichmentStatusResponseObject, error) {
	uc := userCtx(ctx)
	st, err := s.svc.Enrichment.StatusFor(ctx, uc)
	if err != nil {
		return nil, err
	}
	return GetEnrichmentStatus200JSONResponse(s.enrichmentStatusJSON(st)), nil
}

func (s *Server) GetEnrichmentUnanswered(ctx context.Context, _ GetEnrichmentUnansweredRequestObject) (GetEnrichmentUnansweredResponseObject, error) {
	rests, err := s.svc.Enrichment.UnansweredFor(userCtx(ctx))
	if err != nil {
		return nil, err
	}
	out := EnrichmentUnanswered{Sources: make([]SourceUnanswered, 0, len(rests))}
	for _, r := range rests {
		out.Sources = append(out.Sources, SourceUnanswered{
			Provider: r.Source, ProviderName: s.svc.Enrichment.ProviderName(r.Source),
			Since: r.Since, NextTryAt: r.Until, Reason: r.Reason,
		})
	}
	return GetEnrichmentUnanswered200JSONResponse(out), nil
}

// enrichmentStatusJSON is the status surface on the wire.
func (s *Server) enrichmentStatusJSON(st service.EnrichmentStatusDTO) EnrichmentStatus {
	phases := make([]EnrichmentPhase, 0, len(st.Phases))
	for _, ph := range st.Phases {
		phases = append(phases, EnrichmentPhase(ph))
	}
	out := EnrichmentStatus{
		Running:               st.Running,
		Configured:            st.Configured,
		MusicbrainzConfigured: st.MusicbrainzConfigured,
		Phases:                phases,
		Providers:             make([]EnrichmentProvider, 0, len(st.Providers)),
		Coverage: EnrichmentCoverage{
			Artists:        CoverageCount{Enriched: st.Coverage.Artists.Enriched, Total: st.Coverage.Artists.Total},
			ReleaseGroups:  CoverageCount{Enriched: st.Coverage.ReleaseGroups.Enriched, Total: st.Coverage.ReleaseGroups.Total},
			Books:          CoverageCount{Enriched: st.Coverage.Books.Enriched, Total: st.Coverage.Books.Total},
			Lyrics:         CoverageCount{Enriched: st.Coverage.Lyrics.Enriched, Total: st.Coverage.Lyrics.Total},
			LyricsAsked:    st.Coverage.LyricsAsked,
			LyricsExcluded: st.Coverage.LyricsExcluded,
		},
	}
	setOpt(&out.RunningJob, st.RunningJob)
	if st.LastRun != nil {
		out.LastRun = enrichmentLastRun(st.LastRun)
	}
	for _, p := range st.Providers {
		caps := p.Capabilities
		if caps == nil {
			caps = []string{}
		}
		out.Providers = append(out.Providers, EnrichmentProvider{
			Name:         p.Name,
			DisplayName:  s.svc.Enrichment.ProviderName(p.Name),
			Capabilities: caps,
			Configured:   p.Configured,
			Builtin:      p.Builtin,
			Enabled:      new(p.Enabled),
		})
	}
	return out
}

// enrichmentLastRun is the status surface's last-run block.
func enrichmentLastRun(r *service.EnrichmentLastRunDTO) *EnrichmentLastRun {
	out := &EnrichmentLastRun{
		ArtistsEnriched: r.ArtistsEnriched, ArtistsMatched: r.ArtistsMatched,
		ReleaseGroupsEnriched: r.ReleaseGroupsEnriched, ReleaseGroupsMatched: r.ReleaseGroupsMatched,
		AlbumsSearched: r.AlbumsSearched, AlbumsMatched: r.AlbumsMatched,
		AlbumFactsEnriched: r.AlbumFactsEnriched, AlbumFactsMatched: r.AlbumFactsMatched,
		BooksEnriched: r.BooksEnriched, BooksMatched: r.BooksMatched,
		LyricsEnriched: r.LyricsEnriched, LyricsMatched: r.LyricsMatched,
		GroupArtEnriched: r.GroupArtEnriched, GroupArtMatched: r.GroupArtMatched,
		ArtistArtEnriched: r.ArtistArtEnriched, ArtistArtMatched: r.ArtistArtMatched,
		AlbumArtEnriched: r.AlbumArtEnriched, AlbumArtMatched: r.AlbumArtMatched,
		TrackFieldsEnriched: r.TrackFieldsEnriched, TrackFieldsMatched: r.TrackFieldsMatched,
		BookFieldsEnriched: r.BookFieldsEnriched, BookFieldsMatched: r.BookFieldsMatched,
		AlbumFieldsEnriched: r.AlbumFieldsEnriched, AlbumFieldsMatched: r.AlbumFieldsMatched,
		Retried: r.Retried, Deferred: r.Deferred, Unanswered: r.Unanswered,
		ArtFetched: r.ArtFetched, AuxArtFetched: r.AuxArtFetched, ArtReused: r.ArtReused,
		TagsWritten: r.TagsWritten, TagsFailed: r.TagsFailed,
		TagsUnrepresented: r.TagsUnrepresented, TagsSkipped: r.TagsSkipped, TagsReadOnly: r.TagsReadOnly,
		IdsHeld: r.IDsHeld,
		Stalled: make([]EnrichmentPhase, 0, len(r.Stalled)),
	}
	for _, ph := range r.Stalled {
		out.Stalled = append(out.Stalled, EnrichmentPhase(ph))
	}
	if r.FinishedAtNS > 0 {
		out.FinishedAt = new(time.Unix(0, r.FinishedAtNS).UTC())
	}
	return out
}

func (s *Server) RunEnrichment(ctx context.Context, req RunEnrichmentRequestObject) (RunEnrichmentResponseObject, error) {
	uc := userCtx(ctx)
	force := req.Body != nil && derefBool(req.Body.Force)
	// Unchecked here: the service answers an unknown phase after its
	// own admin check.
	var phases []string
	if req.Body != nil && req.Body.ForcePhases != nil {
		for _, p := range *req.Body.ForcePhases {
			phases = append(phases, string(p))
		}
	}
	var walk []string
	if req.Body != nil && req.Body.Phases != nil {
		for _, p := range *req.Body.Phases {
			walk = append(walk, string(p))
		}
	}
	jobPid, err := s.svc.Enrichment.RunEnrichment(ctx, uc, force, phases, walk)
	if err != nil {
		if service.KindOf(err) == service.KindConflict {
			return nil, refuse(http.StatusConflict, "conflict", "a conflicting catalog job is already running")
		}
		return nil, err
	}
	return RunEnrichment202JSONResponse(EnrichmentRunResult{JobPid: jobPid}), nil
}

func (s *Server) EnrichItem(ctx context.Context, req EnrichItemRequestObject) (EnrichItemResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	if len(req.Body.Want) == 0 {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "want is required")
	}
	wants := make([]string, 0, len(req.Body.Want))
	for _, w := range req.Body.Want {
		if !w.Valid() {
			return nil, refuse(http.StatusBadRequest, "invalid-request", "unknown want "+string(w))
		}
		wants = append(wants, string(w))
	}
	done, err := s.svc.Enrichment.EnrichItemFor(ctx, uc, string(req.Pid), wants, enrichProposalDTO(req.Body.Proposal))
	if err != nil {
		return nil, err
	}
	out := EnrichItemResult{Applied: append([]string{}, done.Applied...), Skipped: append([]string{}, done.Skipped...)}
	if len(done.Warnings) > 0 {
		out.Warnings = &done.Warnings
	}
	if fs := s.writeBackFailuresJSON(ctx, uc, done.Failures); len(fs) > 0 {
		out.WriteBackFailures = &fs
	}
	return EnrichItem200JSONResponse(out), nil
}

func (s *Server) PreviewEnrichItem(ctx context.Context, req PreviewEnrichItemRequestObject) (PreviewEnrichItemResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	if len(req.Body.Want) == 0 {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "want is required")
	}
	wants := make([]string, 0, len(req.Body.Want))
	for _, w := range req.Body.Want {
		if !w.Valid() {
			return nil, refuse(http.StatusBadRequest, "invalid-request", "unknown want "+string(w))
		}
		wants = append(wants, string(w))
	}
	preview, err := s.svc.Enrichment.EnrichPreviewFor(ctx, uc, string(req.Pid), wants)
	if err != nil {
		return nil, err
	}
	out := EnrichPreview{
		Fields:  make([]EnrichFieldProposal, 0, len(preview.Fields)),
		Skipped: preview.Skipped,
	}
	if out.Skipped == nil {
		out.Skipped = []string{}
	}
	if len(preview.Warnings) > 0 {
		out.Warnings = &preview.Warnings
	}
	for _, f := range preview.Fields {
		out.Fields = append(out.Fields, s.enrichFieldProposalJSON(f))
	}
	if c := preview.Cover; c != nil {
		out.Cover = s.enrichCoverProposalJSON(*c)
	}
	return PreviewEnrichItem200JSONResponse(out), nil
}

// enrichProposalDTO maps the wire proposal onto the service's shape;
// nil stays nil, which is what selects the fetching path.
func enrichProposalDTO(p *EnrichProposal) *service.EnrichProposalDTO {
	if p == nil {
		return nil
	}
	out := &service.EnrichProposalDTO{}
	if p.Fields != nil {
		out.Fields = make([]service.EnrichFieldProposalDTO, 0, len(*p.Fields))
		for _, f := range *p.Fields {
			out.Fields = append(out.Fields, service.EnrichFieldProposalDTO{
				Name: f.Name, Current: deref(f.Current), Proposed: f.Proposed, Provider: f.Provider,
			})
		}
	}
	if c := p.Cover; c != nil {
		out.Cover = &service.EnrichCoverProposalDTO{
			Provider: c.Provider, Format: deref(c.Format), SourceURL: deref(c.SourceUrl), Data: c.Data,
		}
	}
	return out
}

func (s *Server) enrichFieldProposalJSON(f service.EnrichFieldProposalDTO) EnrichFieldProposal {
	out := EnrichFieldProposal{Name: f.Name, Proposed: f.Proposed, Provider: f.Provider}
	_, out.ProviderName = s.providerJSON(f.Provider)
	// Empty today by construction (enrichment only fills empty fields),
	// but mapped rather than assumed so a future replace mode cannot
	// silently report a wrong diff.
	out.Current = new(f.Current)
	return out
}

func (s *Server) enrichCoverProposalJSON(c service.EnrichCoverProposalDTO) *EnrichCoverProposal {
	out := &EnrichCoverProposal{Provider: c.Provider, Data: c.Data}
	_, out.ProviderName = s.providerJSON(c.Provider)
	if c.Format != "" {
		out.Format = new(c.Format)
	}
	if c.SourceURL != "" {
		out.SourceUrl = new(c.SourceURL)
	}
	return out
}

func (s *Server) PutEnrichmentSources(ctx context.Context, req PutEnrichmentSourcesRequestObject) (PutEnrichmentSourcesResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	list := make([]service.EnrichmentSource, 0, len(req.Body.Sources))
	for _, src := range req.Body.Sources {
		list = append(list, service.EnrichmentSource{Name: src.Name, Enabled: src.Enabled})
	}
	st, err := s.svc.Enrichment.PutEnrichmentSources(ctx, uc, list)
	if err != nil {
		return nil, err
	}
	return PutEnrichmentSources200JSONResponse(s.enrichmentStatusJSON(st)), nil
}
