package providers

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"

	"github.com/colespringer/waxbin/model"
)

// ReleaseCredits is who made the recordings of a release and what genres
// they are, by recording id.
type ReleaseCredits map[string]RecordingCredits

// RecordingCredits is the names a recording credits by role, each once in the
// order MusicBrainz gives them, and its genres, the most voted first.
type RecordingCredits struct {
	Roles  map[model.ContributorRole][]string
	Genres []string
}

type mbGenre struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// mbRelation is a relation to an artist, or a recording's to a work, with that
// one's own.
type mbRelation struct {
	Type   string `json:"type"`
	Artist *struct {
		Name string `json:"name"`
	} `json:"artist,omitempty"`
	Work *struct {
		Relations []mbRelation `json:"relations"`
	} `json:"work,omitempty"`
}

type mbCreditsRelease struct {
	ArtistCredit []struct {
		Artist struct {
			Genres []mbGenre `json:"genres"`
		} `json:"artist"`
	} `json:"artist-credit"`
	Genres       []mbGenre `json:"genres"`
	ReleaseGroup struct {
		Genres []mbGenre `json:"genres"`
	} `json:"release-group"`
	Relations []mbRelation `json:"relations"`
	Media     []struct {
		Tracks []struct {
			Recording struct {
				ID        string       `json:"id"`
				Genres    []mbGenre    `json:"genres"`
				Relations []mbRelation `json:"relations"`
			} `json:"recording"`
		} `json:"tracks"`
	} `json:"media"`
}

// The roles read of a work, and of a recording or a whole release. No others
// are: every name becomes an artist of the library.
var (
	workRoles      = []model.ContributorRole{model.RoleComposer, model.RoleLyricist, model.RoleWriter, model.RoleArranger}
	recordingRoles = []model.ContributorRole{model.RoleArranger, model.RoleConductor, model.RoleProducer, model.RoleRemixer}
)

// CreditRoles is every role [MusicBrainz.ReleaseCredits] answers.
var CreditRoles = append(slices.Clone(workRoles), recordingRoles[1:]...)

// ReleaseCredits fetches the credits and genres of a release's recordings in
// one request. A release MusicBrainz does not have is nil.
func (m *MusicBrainz) ReleaseCredits(ctx context.Context, mbid string) (ReleaseCredits, error) {
	q := url.Values{}
	q.Set("inc", "recordings artist-credits release-groups genres artist-rels recording-level-rels work-rels work-level-rels")
	q.Set("fmt", "json")
	u := m.base + "/release/" + url.PathEscape(mbid) + "?" + q.Encode()
	body, status, err := m.core.getReduced(ctx, u, "", m.ttl, func(b []byte) ([]byte, error) {
		r, err := reduceBody[mbCreditsRelease](b)
		if err != nil {
			return nil, fmt.Errorf("providers: decode musicbrainz credits of release %s: %w", mbid, err)
		}
		return r, nil
	})
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusBadRequest:
		return nil, nil
	default:
		return nil, fmt.Errorf("providers: musicbrainz credits of release %s: status %d", mbid, status)
	}
	var rel mbCreditsRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("providers: decode musicbrainz credits of release %s: %w", mbid, err)
	}
	return mapReleaseCredits(&rel), nil
}

func mapReleaseCredits(rel *mbCreditsRelease) ReleaseCredits {
	var artists [][]mbGenre
	for _, c := range rel.ArtistCredit {
		artists = append(artists, c.Artist.Genres)
	}
	out := ReleaseCredits{}
	for _, medium := range rel.Media {
		for _, t := range medium.Tracks {
			rec := t.Recording
			if rec.ID == "" {
				continue
			}
			c := RecordingCredits{Roles: map[model.ContributorRole][]string{}}
			c.credit(recordingRoles, rec.Relations)
			for _, r := range rec.Relations {
				if r.Work != nil {
					c.credit(workRoles, r.Work.Relations)
				}
			}
			c.credit(recordingRoles, rel.Relations)
			if c.Genres = byVotes(rec.Genres, rel.Genres, rel.ReleaseGroup.Genres); len(c.Genres) == 0 {
				c.Genres = byVotes(artists...)
			}
			out[rec.ID] = c
		}
	}
	return out
}

// credit adds the artists rels name in one of roles.
func (c RecordingCredits) credit(roles []model.ContributorRole, rels []mbRelation) {
	for _, r := range rels {
		role := model.ContributorRole(r.Type)
		if r.Artist == nil || r.Artist.Name == "" || !slices.Contains(roles, role) || slices.Contains(c.Roles[role], r.Artist.Name) {
			continue
		}
		c.Roles[role] = append(c.Roles[role], r.Artist.Name)
	}
}

// byVotes is the genres of lists by the votes each has in all of them.
func byVotes(lists ...[]mbGenre) []string {
	votes := map[string]int{}
	for _, list := range lists {
		for _, g := range list {
			if g.Name != "" {
				votes[g.Name] += g.Count
			}
		}
	}
	return slices.SortedFunc(maps.Keys(votes), func(a, b string) int {
		return cmp.Or(cmp.Compare(votes[b], votes[a]), cmp.Compare(a, b))
	})
}
