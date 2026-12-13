package api

import (
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/service"
	"github.com/colespringer/waxdeck/server/internal/testfpcalc"
)

// An upload keeps its file's own length when fpcalc cannot read the
// file: the review unit, and the matching that reads it, are not told
// the track is silent.
func TestUploadKeepsItsFileDurationWhenFpcalcFails(t *testing.T) {
	t.Parallel()
	failing := testfpcalc.Write(t, "", "ERROR: Could not open the input file", 2)
	h := newHarnessWith(t, func(cfg *service.Config) { cfg.FpcalcPath = failing })
	paths, err := fixtures.Generate(t.TempDir(), fixtures.Spec{
		Name: "unreadable-to-fpcalc", Codec: fixtures.CodecFLAC, Duration: 3 * time.Second,
		Tags: map[string]string{"TITLE": "Long Enough", "ARTIST": "Meter Band"},
	})
	if err != nil {
		t.Fatal(err)
	}
	up := uploadFile(t, h, h.token, paths[0], "music", "")
	drainMatches(t, h)
	tracks := getReview(t, h, *up.ReviewEntryId).Tracks
	if len(tracks) != 1 || tracks[0].DurationMs < 2900 || tracks[0].DurationMs > 3100 {
		t.Fatalf("tracks = %+v, want the file's 3 s kept", tracks)
	}
}
