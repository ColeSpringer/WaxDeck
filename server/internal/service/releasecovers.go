package service

import (
	"context"
	"errors"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/server/internal/providers"
)

// releaseAsk is what a release's cover is asked for by. noFront is
// MusicBrainz's word that the archive has none for the release itself.
type releaseAsk struct {
	mbid, group, barcode string
	title, artist        string
	noFront              bool
}

// askOf is the release a candidate names.
func askOf(cand *reviewCandidateDoc) releaseAsk {
	return releaseAsk{
		mbid: cand.MBID, group: cand.ReleaseGroupMBID, barcode: cand.Barcode,
		title: cand.Title, artist: cand.Artist, noFront: cand.Front != nil && !*cand.Front,
	}
}

// coverAsker is one source a release's cover is asked of: its provider id,
// the rank a cover of it has (artRankRelease, artRankGroup), and the ask,
// which answers nil for no cover and an error for no answer.
type coverAsker struct {
	provider string
	rank     int
	ask      func(context.Context) (*fetchedFront, error)
}

// coverSources is who is asked for a release's cover, in order: the archive
// for the release's own front and then its group's, the cover providers for
// the release, by its barcode, and then for its group, by its id and name.
func (l *Ingest) coverSources(r releaseAsk) []coverAsker {
	var out []coverAsker
	archive := func(rank int, mbid string, fetch func(context.Context, string) (providers.Front, error)) {
		out = append(out, coverAsker{provider: enrich.ProviderCoverArt, rank: rank, ask: func(ctx context.Context) (*fetchedFront, error) {
			f, err := fetch(ctx, mbid)
			if errors.Is(err, providers.ErrNoCover) {
				return nil, nil
			}
			if err == nil {
				err = validateArtworkBytes(f.Data)
			}
			if err != nil {
				return nil, err
			}
			return &fetchedFront{raw: f.Data, opts: waxbin.ArtEditOptions{
				Source: model.SourceEnrichment, Provider: enrich.ProviderCoverArt, SourceURL: f.URL, Format: f.MIME,
			}}, nil
		}})
	}
	if l.releaseCovers != nil {
		if isUUID(r.mbid) && !r.noFront {
			archive(artRankRelease, r.mbid, l.releaseCovers.LargeFront)
		}
		if isUUID(r.group) {
			archive(artRankGroup, r.group, l.releaseCovers.LargeGroupFront)
		}
	}
	for _, target := range []enrich.TargetType{enrich.TargetRelease, enrich.TargetReleaseGroup} {
		req := enrich.Request{Type: target, MBID: r.mbid, ReleaseGroupMBID: r.group, Barcode: r.barcode, Title: r.title, Artist: r.artist}
		if target == enrich.TargetReleaseGroup {
			req.MBID = r.group
		}
		for _, p := range l.Enrichment.enrichProvidersWith(enrich.CapCover, target) {
			out = append(out, coverAsker{provider: p.Name(), rank: artRankGroup, ask: func(ctx context.Context) (*fetchedFront, error) {
				got, err := enrichAsk(ctx, p, req, enrich.CapCover)
				if err != nil || got == nil || got.Cover == nil || len(got.Cover.Data) == 0 {
					return nil, err
				}
				if validateArtworkBytes(got.Cover.Data) != nil {
					// The same picture would come again.
					return nil, nil
				}
				return &fetchedFront{raw: got.Cover.Data, opts: waxbin.ArtEditOptions{
					Source: model.SourceEnrichment, Provider: p.Name(), SourceURL: got.Cover.SourceURL, Format: got.Cover.Format,
				}}, nil
			}})
		}
	}
	return out
}
