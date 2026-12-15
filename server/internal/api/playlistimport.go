package api

import (
	"context"
	"net/http"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// Streaming-service playlist import and portable export.

func (s *Server) ImportPlaylist(ctx context.Context, req ImportPlaylistRequestObject) (ImportPlaylistResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody()
	}
	uc := userCtx(ctx)
	in := service.PlaylistImportInput{
		Source:      string(req.Body.Source),
		Name:        deref(req.Body.Name),
		Description: deref(req.Body.Description),
		Payload:     deref(req.Body.Payload),
	}
	if len(in.Payload) > 4000000 {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "payload must be at most 4000000 characters")
	}
	if req.Body.Refs != nil {
		if len(*req.Body.Refs) > 10000 {
			return nil, refuse(http.StatusBadRequest, "invalid-request", "at most 10000 refs")
		}
		in.Refs = make([]service.PortableRefDTO, 0, len(*req.Body.Refs))
		for _, r := range *req.Body.Refs {
			in.Refs = append(in.Refs, refDTOFromWire(r))
		}
	}
	res, err := s.svc.Playlists.ImportStreamingPlaylist(ctx, uc, in)
	if err != nil {
		return nil, err
	}
	out := PlaylistImportResult{
		Name:      res.Name,
		Requested: res.Requested,
		Resolved:  res.Resolved,
		Missing:   []PlaylistImportMiss{},
		Rungs: ResolveRungCounts{
			Essence:     res.Rungs.Essence,
			StrongId:    res.Rungs.StrongID,
			Fingerprint: res.Rungs.Fingerprint,
			Descriptive: res.Rungs.Descriptive,
		},
	}
	if res.PlaylistPID != "" {
		out.PlaylistPid = new(res.PlaylistPID)
	}
	for _, m := range res.Missing {
		out.Missing = append(out.Missing, importMissJSON(m))
	}
	return ImportPlaylist200JSONResponse(out), nil
}

func (s *Server) ExportPlaylistPortable(ctx context.Context, req ExportPlaylistPortableRequestObject) (ExportPlaylistPortableResponseObject, error) {
	uc := userCtx(ctx)
	head, refs, err := s.svc.Playlists.ExportPlaylistPortable(ctx, uc, req.Pid)
	if err != nil {
		return nil, err
	}
	out := PortablePlaylist{Name: head.Name, Refs: []PortableRef{}}
	if head.Description != "" {
		out.Description = new(head.Description)
	}
	for _, r := range refs {
		out.Refs = append(out.Refs, refDTOToWire(r))
	}
	return ExportPlaylistPortable200JSONResponse(out), nil
}

// importMissJSON renders one unmatched entry for the wire, shared by
// the import report and the sync preview so a field added to the miss
// lands on both.
func importMissJSON(m service.ImportMiss) PlaylistImportMiss {
	miss := PlaylistImportMiss{Title: m.Title}
	if m.Artist != "" {
		miss.Artist = new(m.Artist)
	}
	if m.Album != "" {
		miss.Album = new(m.Album)
	}
	if m.DurationMs > 0 {
		miss.DurationMs = new(m.DurationMs)
	}
	return miss
}

func refDTOFromWire(r PortableRef) service.PortableRefDTO {
	out := service.PortableRefDTO{
		Kind:       string(r.Kind),
		Essence:    deref(r.Essence),
		MBID:       deref(r.Mbid),
		ASIN:       deref(r.Asin),
		ISBN:       deref(r.Isbn),
		ISRC:       deref(r.Isrc),
		Artist:     deref(r.Artist),
		Title:      r.Title,
		Album:      deref(r.Album),
		DurationMs: derefInt64(r.DurationMs),
	}
	if r.Fingerprint != nil {
		out.Fingerprint = *r.Fingerprint
	}
	if r.FingerprintAlgo != nil {
		out.FingerprintAlgo = *r.FingerprintAlgo
	}
	out.FingerprintBucket = derefInt64(r.FingerprintBucket)
	return out
}

func refDTOToWire(r service.PortableRefDTO) PortableRef {
	out := PortableRef{Kind: PortableRefKind(r.Kind), Title: r.Title}
	if r.Essence != "" {
		out.Essence = new(r.Essence)
	}
	if len(r.Fingerprint) > 0 {
		out.Fingerprint = &r.Fingerprint
	}
	if r.FingerprintAlgo != 0 {
		out.FingerprintAlgo = new(r.FingerprintAlgo)
	}
	if r.FingerprintBucket != 0 {
		out.FingerprintBucket = new(r.FingerprintBucket)
	}
	if r.MBID != "" {
		out.Mbid = new(r.MBID)
	}
	if r.ASIN != "" {
		out.Asin = new(r.ASIN)
	}
	if r.ISBN != "" {
		out.Isbn = new(r.ISBN)
	}
	if r.Artist != "" {
		out.Artist = new(r.Artist)
	}
	if r.Album != "" {
		out.Album = new(r.Album)
	}
	if r.DurationMs > 0 {
		out.DurationMs = new(r.DurationMs)
	}
	return out
}
