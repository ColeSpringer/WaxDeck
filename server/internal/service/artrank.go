package service

import (
	"context"
	"net/url"
	"strings"

	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
)

// How readily a better cover may replace the front standing on an entity:
// a lower rank holds against a higher one.
const (
	// artRankHeld is a person's choice: a user cover, or any locked slot.
	artRankHeld = iota + 1
	// artRankRelease is a provider's cover keyed on the exact release.
	artRankRelease
	// artRankGroup is a provider's cover keyed on the release group or
	// found by name.
	artRankGroup
	// artRankFile is a file's own art.
	artRankFile
	// artRankDownload is a placeholder: the picture a download arrived
	// with, such as a video thumbnail.
	artRankDownload
	// artRankGenerated is composed by the server; nobody chose it.
	artRankGenerated
	// artRankNone is no art at all.
	artRankNone
)

// artSourceAcquisition is the source a read reports for a placeholder,
// with the source its download came through as the provider.
const artSourceAcquisition = "acquisition"

// artRank ranks a front cover from its attribution and whether the slot
// is locked.
func artRank(prov *model.ArtProvenance, locked bool) int {
	if locked {
		return artRankHeld
	}
	if prov == nil {
		return artRankNone
	}
	if prov.Placeholder {
		return artRankDownload
	}
	switch prov.Source {
	case model.SourceUser:
		return artRankHeld
	case model.SourceEnrichment:
		if releaseKeyedCover(prov.Attribution) {
			return artRankRelease
		}
		return artRankGroup
	case model.SourceGenerated:
		return artRankGenerated
	}
	return artRankFile
}

// artVacant reports whether a cover of this rank leaves the slot open to
// the enrichment cover want and the catalog's pass.
func artVacant(rank int) bool { return rank == artRankDownload || rank == artRankNone }

// releaseKeyedCover reports whether a provider's cover was fetched by the
// exact release, which only the Cover Art Archive's release front is: its
// address is .../release/<mbid>/front[-size], where a group's is
// .../release-group/<mbid>/front[-size].
func releaseKeyedCover(a model.Attribution) bool {
	if a.Provider != enrich.ProviderCoverArt {
		return false
	}
	u, err := url.Parse(a.SourceURL)
	if err != nil {
		return false
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	n := len(segs)
	return n >= 3 && segs[n-3] == "release" && strings.HasPrefix(segs[n-1], "front")
}

// frontArtRank ranks the front a cover want would replace on a track or
// book. Its own placeholder ranks as one whatever the walk answers above
// it: the walk ranks it below an album's or a sibling's cover, yet it is
// still what the file carries for every other player. Anything else is
// ranked by the front the walk answers, so an item covered by its
// album's art is left alone. A read that fails ranks as no art, the
// reading the enrichment guards have always given it.
func (l *Ingest) frontArtRank(ctx context.Context, ref model.EntityRef, locked bool) int {
	if locked {
		return artRankHeld
	}
	if roles, err := l.lib.ArtRoles(ctx, ref); err == nil {
		for _, r := range roles {
			if r.Role == model.ArtRoleFront && r.Placeholder {
				return artRankDownload
			}
		}
	}
	prov, err := l.lib.ArtProvenance(ctx, ref, model.ArtRoleFront)
	if err != nil {
		prov = nil
	}
	return artRank(prov, false)
}

// frontAnswer is what a front read landed on, past the attribution its
// mark starts from: the picture's hash, whether it is a placeholder, and
// the member a derived answer came from.
type frontAnswer struct {
	hash        string
	placeholder bool
	member      model.PID
}

func blobFront(b *model.ArtBlob) frontAnswer {
	return frontAnswer{hash: b.SourceHash, placeholder: b.Placeholder, member: b.MemberPID}
}

func provenanceFront(p *model.ArtProvenance) frontAnswer {
	return frontAnswer{hash: p.SourceHash, placeholder: p.Placeholder, member: p.MemberPID}
}

// frontMark is the mark a read reports for a front. A placeholder is
// named as the source its download came through, from the acquisition
// record of the item it belongs to, with no address: where a download
// came from is that record. A track's own front read from its file that
// is its album's cover, written into the file from the album, carries
// the album row's attribution; album is that track's album, which every
// caller already holds, empty for none.
func (l *Ingest) frontMark(ctx context.Context, ref model.EntityRef, album model.PID, ans frontAnswer, out ArtSourceDTO) ArtSourceDTO {
	if ans.placeholder {
		pid := ref.PID
		if out.Derived {
			pid = ans.member
		}
		out.Source, out.Provider, out.SourceURL = artSourceAcquisition, "", ""
		if acq, err := l.lib.Acquisition(ctx, pid); err == nil {
			out.Provider = string(acq.SourceType)
		}
		return out
	}
	if ref.Type != model.ArtTrack || out.Level != string(model.ArtTrack) || out.Derived ||
		out.Source != string(model.SourceTag) || ans.hash == "" || album == "" {
		return out
	}
	roles, err := l.lib.ArtRoles(ctx, model.EntityRef{Type: model.ArtAlbum, PID: album})
	if err != nil {
		return out
	}
	for _, r := range roles {
		if r.Role == model.ArtRoleFront && r.SourceHash == ans.hash {
			out.Source, out.Provider, out.SourceURL = string(r.Source), r.Provider, r.SourceURL
		}
	}
	return out
}
