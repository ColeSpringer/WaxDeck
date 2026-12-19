package service

import (
	"context"

	"github.com/colespringer/waxbin/model"
)

// artVersions is the cover version of each item of a page, by bare pid:
// the hash its art URL carries. An item with no cover has no entry.
type artVersions map[model.PID]string

// artHashes reads the cover versions of refs in one catalog call. A ref
// that resolves no cover has no entry.
func (c *core) artHashes(ctx context.Context, refs []model.EntityRef) (map[model.EntityRef]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	fronts, err := c.lib.ArtFronts(ctx, refs)
	if err != nil {
		return nil, classify(err)
	}
	hashes := make(map[model.EntityRef]string, len(fronts))
	for ref, f := range fronts {
		hashes[ref] = f.SourceHash
	}
	return hashes, nil
}

// itemArtVersions reads the cover versions of a page of item views, one
// call for the page.
func (c *core) itemArtVersions(ctx context.Context, views []*model.ItemView) (artVersions, error) {
	refs := make([]model.EntityRef, 0, len(views))
	for _, v := range views {
		if v != nil {
			refs = append(refs, v.ArtRef())
		}
	}
	hashes, err := c.artHashes(ctx, refs)
	if err != nil {
		return nil, err
	}
	out := make(artVersions, len(hashes))
	for ref, h := range hashes {
		out[ref.PID] = h
	}
	return out, nil
}

// apiArtRef is the art level an API pid's cover is read at, for the
// entity and item prefixes the art endpoint serves; false for any other.
func apiArtRef(apiPID string) (model.EntityRef, bool) {
	prefix, pid, ok := parseAPIPID(apiPID)
	if !ok {
		return model.EntityRef{}, false
	}
	switch prefix {
	case PrefixAlbum:
		return model.EntityRef{Type: model.ArtAlbum, PID: pid}, true
	case PrefixArtist:
		return model.EntityRef{Type: model.ArtArtist, PID: pid}, true
	case PrefixPodcast:
		return model.EntityRef{Type: model.ArtPodcast, PID: pid}, true
	case PrefixPlaylist:
		return model.EntityRef{Type: model.ArtPlaylist, PID: pid}, true
	case PrefixEpisode:
		return model.EntityRef{Type: model.ArtEpisode, PID: pid}, true
	case PrefixTrack, PrefixBook:
		return model.EntityRef{Type: model.ArtTrack, PID: pid}, true
	}
	return model.EntityRef{}, false
}

// summaries converts a page of item views to list rows, their cover
// versions read in one call.
func (c *core) summaries(ctx context.Context, views []*model.ItemView) ([]ItemSummary, error) {
	art, err := c.itemArtVersions(ctx, views)
	if err != nil {
		return nil, err
	}
	out := make([]ItemSummary, 0, len(views))
	for _, v := range views {
		out = append(out, summary(v, art))
	}
	return out, nil
}

// The caching pair a cover response takes: for good when the version
// its URL or id carries names the picture served, else revalidating
// through the ETag on every use. Private, since a cover follows its
// entity's visibility.
const (
	ArtImmutable  = "private, max-age=31536000, immutable"
	ArtRevalidate = "private, no-cache"
)

// ArtVersions reads the cover version of each API pid in one catalog
// call, for a response that names its covers by id. A pid with no cover,
// or of a kind the art read does not serve, has no entry. The pids are
// ones the caller's own reads already answered, so no gate is kept here.
func (l *Reads) ArtVersions(ctx context.Context, apiPIDs []string) (map[string]string, error) {
	refs := make([]model.EntityRef, 0, len(apiPIDs))
	byRef := make(map[model.EntityRef]string, len(apiPIDs))
	for _, p := range apiPIDs {
		ref, ok := apiArtRef(p)
		if !ok {
			continue
		}
		if _, seen := byRef[ref]; !seen {
			refs = append(refs, ref)
			byRef[ref] = p
		}
	}
	hashes, err := l.artHashes(ctx, refs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(hashes))
	for ref, h := range hashes {
		out[byRef[ref]] = h
	}
	return out, nil
}
