package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"

	"github.com/colespringer/waxdeck/server/internal/httpcache"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// reviewArt200Headers and reviewArt304Headers hold the fields both review
// picture operations' generated header types hold, in their order, so
// each operation converts them to its own.
type reviewArt200Headers struct {
	CacheControl          *string
	ContentSecurityPolicy *string
	ETag                  *string
	Vary                  *string
	XContentTypeOptions   *string
}

type reviewArt304Headers struct {
	CacheControl *string
	ETag         *string
	Vary         *string
}

// reviewArtReply is a review picture's answer: the 304's headers when the
// caller's copy is current, else the 200's with the body.
type reviewArtReply struct {
	notModified bool
	revalidated reviewArt304Headers
	headers     reviewArt200Headers
	body        *bytes.Reader
	length      int64
	png         bool
}

// serveReviewArt answers a review picture request as getItemArt answers a
// cover: a size outside the art range is refused, then load's rendition
// goes out under a validator addressing its picture at the one rendition
// size, immutable only when v names that picture, and a matching
// If-None-Match is a 304 repeating the validator and the freshness.
func serveReviewArt(size *int, v, ifNoneMatch *string, load func() (service.ReviewArtDTO, error)) (reviewArtReply, error) {
	// Accepted, since a client sizes every cover URL it asks for, and
	// answered with the one rendition held.
	if size != nil && (*size < minArtSize || *size > service.ArtSizeMax) {
		return reviewArtReply{}, refuse(http.StatusBadRequest, "invalid-request", fmt.Sprintf("size must be between %d and %d", minArtSize, service.ArtSizeMax))
	}
	pic, err := load()
	if err != nil {
		return reviewArtReply{}, err
	}
	etag := fmt.Sprintf("%q", pic.Hash+"-256")
	cacheControl, vary := artRevalidate, artVary
	if v != nil && *v != "" && *v == pic.Hash {
		cacheControl = artImmutable
	}
	if ifNoneMatch != nil && httpcache.ETagMatches(*ifNoneMatch, etag) {
		return reviewArtReply{notModified: true, revalidated: reviewArt304Headers{
			CacheControl: &cacheControl, ETag: &etag, Vary: &vary,
		}}, nil
	}
	noSniff, csp := service.ArtNoSniff, service.ArtCSP
	return reviewArtReply{
		headers: reviewArt200Headers{
			CacheControl: &cacheControl, ContentSecurityPolicy: &csp, ETag: &etag, Vary: &vary, XContentTypeOptions: &noSniff,
		},
		body:   bytes.NewReader(pic.Bytes),
		length: int64(len(pic.Bytes)),
		png:    pic.Format == "png",
	}, nil
}

// GetReviewEntryArt serves the small rendition of the picture a review entry's staged files carry.
func (s *Server) GetReviewEntryArt(ctx context.Context, req GetReviewEntryArtRequestObject) (GetReviewEntryArtResponseObject, error) {
	p := req.Params
	r, err := serveReviewArt(p.Size, p.V, p.IfNoneMatch, func() (service.ReviewArtDTO, error) {
		return s.svc.Ingest.ReviewEntryArt(ctx, userCtx(ctx), string(req.EntryId))
	})
	switch {
	case err != nil:
		return nil, err
	case r.notModified:
		return GetReviewEntryArt304Response{Headers: GetReviewEntryArt304ResponseHeaders(r.revalidated)}, nil
	case r.png:
		return GetReviewEntryArt200ImagepngResponse{Body: r.body, ContentLength: r.length, Headers: GetReviewEntryArt200ResponseHeaders(r.headers)}, nil
	}
	return GetReviewEntryArt200ImagejpegResponse{Body: r.body, ContentLength: r.length, Headers: GetReviewEntryArt200ResponseHeaders(r.headers)}, nil
}

// GetReviewCandidateArt serves the small rendition of a review candidate's release or release group cover.
func (s *Server) GetReviewCandidateArt(ctx context.Context, req GetReviewCandidateArtRequestObject) (GetReviewCandidateArtResponseObject, error) {
	p := req.Params
	r, err := serveReviewArt(p.Size, p.V, p.IfNoneMatch, func() (service.ReviewArtDTO, error) {
		return s.svc.Ingest.ReviewCandidateArt(ctx, userCtx(ctx), string(req.EntryId), req.Mbid)
	})
	switch {
	case err != nil:
		return nil, err
	case r.notModified:
		return GetReviewCandidateArt304Response{Headers: GetReviewCandidateArt304ResponseHeaders(r.revalidated)}, nil
	case r.png:
		return GetReviewCandidateArt200ImagepngResponse{Body: r.body, ContentLength: r.length, Headers: GetReviewCandidateArt200ResponseHeaders(r.headers)}, nil
	}
	return GetReviewCandidateArt200ImagejpegResponse{Body: r.body, ContentLength: r.length, Headers: GetReviewCandidateArt200ResponseHeaders(r.headers)}, nil
}
