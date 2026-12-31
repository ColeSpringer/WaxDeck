package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// A candidate answers its barcode, its group's type and each track's disc
// total, and leaves out what MusicBrainz did not give.
func TestReviewCandidateAnswersItsEditionFacts(t *testing.T) {
	var d service.ReviewDetailDTO
	if err := json.Unmarshal([]byte(`[
		{"mbid": "rel-hits", "title": "The Whole Story", "artist": "Kate Bush", "barcode": "077774641425", "releaseGroupType": "compilation", "year": 1986, "groupYear": true,
		 "pairings": [{"trackIndex": 0, "position": 3, "title": "Running Up That Hill", "trackTotal": 12}]},
		{"mbid": "rel-bare", "title": "Hounds of Love", "artist": "Kate Bush",
		 "pairings": [{"trackIndex": 0, "position": 1, "title": "Running Up That Hill"}]}
	]`), &d.Candidates); err != nil {
		t.Fatal(err)
	}
	out := reviewDetailJSON(d)
	full, bare := out.Candidates[0], out.Candidates[1]
	total := full.Pairings[0].TrackTotal
	if deref(full.Barcode) != "077774641425" || deref(full.ReleaseGroupType) != "compilation" || total == nil || *total != 12 || full.Compilation != nil {
		raw, _ := json.Marshal(full)
		t.Errorf("candidate = %s, want its barcode, type and total, and no compilation", raw)
	}
	if full.Year == nil || *full.Year != 1986 || full.GroupYear == nil || !*full.GroupYear {
		t.Errorf("year = %v, the group's %v, want 1986, marked as its group's", full.Year, full.GroupYear)
	}
	raw, err := json.Marshal(bare)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"barcode", "releaseGroupType", "trackTotal", "groupYear"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Errorf("%s answered for a candidate without one: %s", key, raw)
		}
	}
}
