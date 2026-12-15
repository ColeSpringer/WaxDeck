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

// coverPID is the pid an album or artist id's cover is served
// through: a catalog album's own, so a cover set on the album wins over
// its tracks' as on WaxDeck's album page; else the album's first track,
// or the artist's first album's (see getCoverArt for why an artist goes
// through a member).
func coverPID(idx *index, id string) (string, bool) {
	var tracks []track
	if al := idx.findAlbum(id); al != nil {
		if al.pid != "" {
			return al.pid, true
		}
		tracks = al.tracks
	} else if a := idx.findArtist(id); a != nil && len(a.albums) > 0 {
		tracks = a.albums[0].tracks
	}
	if len(tracks) == 0 {
		return "", false
	}
	return tracks[0].PID, true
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
	served := map[string]string{}
	var idx *index
	for _, id := range ids {
		if *id == "" {
			continue
		}
		if _, ok := served[*id]; ok {
			continue
		}
		pid := *id
		if entityGroupID(pid) {
			if idx == nil {
				var err error
				if idx, err = h.index(ctx, uc); err != nil {
					h.warn("subsonic cover versions", "err", err)
					return
				}
			}
			pid, _ = coverPID(idx, pid)
		}
		served[*id] = pid
	}
	if len(served) == 0 {
		return
	}
	pids := make([]string, 0, len(served))
	for _, pid := range served {
		if pid != "" {
			pids = append(pids, pid)
		}
	}
	versions, err := h.svc.Reads.ArtVersions(ctx, pids)
	if err != nil {
		h.warn("subsonic cover versions", "err", err)
		return
	}
	for _, id := range ids {
		if *id != "" {
			*id = coverID(*id, versions[served[*id]])
		}
	}
}
