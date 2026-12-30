package providers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"
)

// The first is a cut of a release with everything, with a conductor and a
// producer added on the whole release. The second has a genre on the release
// alone, and the third is it with one on its artist alone.
var mbCreditsJSON = map[string]string{
	"full": `{"title": "Dummy",
  "artist-credit": [{"name": "Portishead", "artist": {"name": "Portishead", "genres": [{"name": "folktronica", "count": 40}]}}],
  "genres": [{"name": "trip hop", "count": 2}],
  "release-group": {"genres": [{"name": "acid jazz", "count": 2}, {"name": "downtempo", "count": 2}, {"name": "electronic", "count": 3}, {"name": "trip hop", "count": 21}]},
  "relations": [
    {"type": "engineer", "target-type": "artist", "artist": {"name": "Dave McDonald"}},
    {"type": "conductor", "target-type": "artist", "target-credit": "N. Ingman", "artist": {"name": "Nick Ingman"}},
    {"type": "producer", "target-type": "artist", "artist": {"name": "Portishead"}}],
  "media": [{"position": 1, "tracks": [
    {"position": 1, "title": "Mysterons", "recording": {"id": "b5d7d380-f43a-4c1f-a5de-694150b093ac",
      "genres": [{"name": "acid jazz", "count": 1}, {"name": "downtempo", "count": 3}, {"name": "electronic", "count": 2}, {"name": "trip hop", "count": 10}],
      "relations": [
        {"type": "engineer", "target-type": "artist", "artist": {"name": "Dave McDonald"}},
        {"type": "instrument", "target-type": "artist", "attributes": ["guitar", "theremin"], "artist": {"name": "Adrian Utley"}},
        {"type": "producer", "target-type": "artist", "artist": {"name": "Portishead"}},
        {"type": "producer", "target-type": "artist", "attributes": ["co"], "artist": {"name": "Adrian Utley"}},
        {"type": "performance", "target-type": "work", "work": {"title": "Mysterons", "relations": [
          {"type": "writer", "target-type": "artist", "artist": {"name": "Geoff Barrow"}},
          {"type": "writer", "target-type": "artist", "artist": {"name": "Beth Gibbons"}},
          {"type": "publishing", "target-type": "label", "label": {"name": "Chrysalis Music"}}]}}]}},
    {"position": 2, "title": "Bare", "recording": {"id": "rec-bare"}}]}]}`,
	"release": `{"title": "Detrooklyn.", "artist-credit": [{"name": "Amir Obè", "artist": {"genres": [{"name": "trap", "count": 9}]}}],
  "genres": [{"name": "hip hop", "count": 1}], "release-group": {"genres": []}, "relations": [],
  "media": [{"tracks": [{"title": "Liquor Store", "recording": {"id": "rec-1", "genres": [], "relations": []}}]}]}`,
	"artist": `{"title": "Detrooklyn.", "artist-credit": [{"name": "Amir Obè", "artist": {"genres": [{"name": "hip hop", "count": 1}]}}],
  "genres": [], "release-group": {"genres": []}, "relations": [],
  "media": [{"tracks": [{"title": "Liquor Store", "recording": {"id": "rec-1", "genres": [], "relations": []}}]}]}`,
}

func TestAReleasesCreditsAndGenresAreRead(t *testing.T) {
	t.Parallel()
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Query().Get("inc"))
		body, ok := mbCreditsJSON[strings.TrimPrefix(r.URL.Path, "/release/")]
		if !ok {
			http.Error(w, `{"error": "Not Found"}`, http.StatusNotFound)
			return
		}
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	mb := NewMusicBrainz(MusicBrainzConfig{BaseURL: srv.URL, MinInterval: time.Nanosecond})

	type roles = map[model.ContributorRole][]string
	whole := roles{model.RoleConductor: {"Nick Ingman"}, model.RoleProducer: {"Portishead"}}
	for id, want := range map[string]ReleaseCredits{
		"full": {
			"b5d7d380-f43a-4c1f-a5de-694150b093ac": {
				Roles: roles{
					model.RoleWriter: {"Geoff Barrow", "Beth Gibbons"}, model.RoleProducer: {"Portishead", "Adrian Utley"},
					model.RoleConductor: {"Nick Ingman"},
				},
				Genres: []string{"trip hop", "downtempo", "electronic", "acid jazz"},
			},
			"rec-bare": {Roles: whole, Genres: []string{"trip hop", "electronic", "acid jazz", "downtempo"}},
		},
		"release": {"rec-1": {Roles: roles{}, Genres: []string{"hip hop"}}},
		"artist":  {"rec-1": {Roles: roles{}, Genres: []string{"hip hop"}}},
		"unknown": nil,
	} {
		got, err := mb.ReleaseCredits(context.Background(), id)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v (%v), want %+v", id, got, err, want)
		}
	}
	if len(asked) != 4 || !strings.Contains(asked[0], "work-level-rels") {
		t.Errorf("asked %q, want one request for each", asked)
	}
}
