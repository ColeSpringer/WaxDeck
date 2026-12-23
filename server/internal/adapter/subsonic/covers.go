package subsonic

import (
	"context"
	"strings"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// Clients cache a cover by its coverArt id, so the id carries the
// cover's version after a dot: a replaced cover lists a new id, and
// getCoverArt answers an id naming the picture it serves for good. Ids
// minted before carried no version and still answer, revalidating.

// coverVersionLen is how much of a cover's version an id carries.
const coverVersionLen = 16

func coverVersion(hash string) string { return hash[:min(len(hash), coverVersionLen)] }

// coverID is the coverArt id for id's cover at hash, none without one.
// Neither entity pids nor minted group ids hold a dot, so getCoverArt
// can always split the version off.
func coverID(id, hash string) string {
	if hash == "" {
		return ""
	}
	return id + "." + coverVersion(hash)
}

// splitCoverID undoes coverID, an empty version for a bare id.
func splitCoverID(id string) (bare, version string) {
	bare, version, _ = strings.Cut(id, ".")
	return bare, version
}

// coverPIDs are the pids an album or artist id's cover is served through,
// the first that holds one: a catalog album's own alone, whose level falls
// back to a member's cover itself, so a cover set on the album wins over
// its tracks' as on WaxDeck's album page. An artist's level has no such
// fallback, so a catalog artist's own pid is followed by its first album's
// first track, whose chain reaches the album's cover. A group the catalog
// holds no entity for goes through its first track.
func coverPIDs(idx *index, id string) []string {
	var pids []string
	var tracks []track
	if al := idx.findAlbum(id); al != nil {
		if al.pid != "" {
			return []string{al.pid}
		}
		tracks = al.tracks
	} else if a := idx.findArtist(id); a != nil {
		if a.pid != "" {
			pids = append(pids, a.pid)
		}
		if len(a.albums) > 0 {
			tracks = a.albums[0].tracks
		}
	}
	if len(tracks) > 0 {
		pids = append(pids, tracks[0].PID)
	}
	return pids
}

// versionCovers turns every bare coverArt id the shapes carry into the
// versioned one, reading the versions in one call, and drops the id of
// a cover there is none of. A failed read leaves the bare ids, which
// still answer. An id a shape already versioned (an episode's, from its
// page's read) is left as it is.
func (h *Handler) versionCovers(ctx context.Context, uc *service.UserCtx, s *shapes) {
	var ids []*string
	for _, c := range s.songs {
		if _, version := splitCoverID(c.CoverArt); version == "" {
			ids = append(ids, &c.CoverArt)
		}
	}
	for _, c := range s.groups {
		ids = append(ids, &c.CoverArt)
	}
	for _, al := range s.albums {
		ids = append(ids, &al.CoverArt)
	}
	for _, a := range s.artists {
		ids = append(ids, &a.CoverArt)
	}
	served := map[string][]string{}
	var pids []string
	var idx *index
	for _, id := range ids {
		if *id == "" {
			continue
		}
		if _, ok := served[*id]; ok {
			continue
		}
		through := []string{*id}
		if entityGroupID(*id) {
			if idx == nil {
				var err error
				if idx, err = h.index(ctx, uc); err != nil {
					h.warn("subsonic cover versions", "err", err)
					return
				}
			}
			through = coverPIDs(idx, *id)
		}
		served[*id] = through
		pids = append(pids, through...)
	}
	if len(served) == 0 {
		return
	}
	versions, err := h.svc.Reads.ArtVersions(ctx, pids)
	if err != nil {
		h.warn("subsonic cover versions", "err", err)
		return
	}
	for _, id := range ids {
		if *id == "" {
			continue
		}
		hash := ""
		for _, pid := range served[*id] {
			if hash = versions[pid]; hash != "" {
				break
			}
		}
		*id = coverID(*id, hash)
	}
}
