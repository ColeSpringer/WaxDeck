package api

import (
	"path/filepath"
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

// An upload of a library track in another encoding is flagged as its
// fingerprint duplicate: the library file's fingerprint is the catalog's
// analysis, run with the configured fpcalc.
func TestAnUploadOfAReEncodedTrackIsItsFingerprintDuplicate(t *testing.T) {
	t.Parallel()
	// Answers only a "twin-" file, so the upload relies on staging keeping its name.
	fpcalc := testfpcalc.WriteFor(t, "twin-", testfpcalc.Raw(10, 79))
	h := newHarnessWith(t, func(cfg *service.Config) { cfg.FpcalcPath = fpcalc })
	tags := map[string]string{"TITLE": "Twin Song", "ARTIST": "Twin Band", "ALBUM": "Twin Album"}
	if _, err := fixtures.Generate(filepath.Join(h.library, "Twin Band"), fixtures.Spec{
		Name: "twin-original", Codec: fixtures.CodecFLAC, Duration: 10 * time.Second, Tags: tags,
	}); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	analyzeAndWait(t, h)
	original := h.itemTitled(t, h.token, "Twin Song").Pid

	paths, err := fixtures.Generate(t.TempDir(), fixtures.Spec{
		Name: "twin-reencode", Codec: fixtures.CodecMP3, Duration: 10 * time.Second, Tags: tags,
	})
	if err != nil {
		t.Fatal(err)
	}
	up := uploadFile(t, h, h.token, paths[0], "music", "")
	if up.Duplicate == nil || up.Duplicate.Kind != "fingerprint" || up.Duplicate.ItemPid == nil || *up.Duplicate.ItemPid != original {
		t.Fatalf("duplicate = %+v, want a fingerprint duplicate of %s", up.Duplicate, original)
	}
}
