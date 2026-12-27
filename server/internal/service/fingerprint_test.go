package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/testfpcalc"
)

// A read fpcalc ended in an error is kept when its fingerprint covers
// the span asked for, which is the file's own length capped at fpcalc's
// two minutes, and refused when it stops short or the length is unknown.
func TestFingerprintKeepsACoveringPartialRead(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newCatalogFixture(t)
	for _, c := range []struct {
		name     string
		stub     string
		expected time.Duration
		keep     bool
	}{
		{"a damaged frame past the span", testfpcalc.Write(t, testfpcalc.Raw(300.4, 948), testfpcalc.DecodeNote, 3), 300 * time.Second, true},
		{"a read that stopped short", testfpcalc.Write(t, testfpcalc.Raw(300.4, 300), testfpcalc.DecodeNote, 3), 300 * time.Second, false},
		{"an unknown length", testfpcalc.Write(t, testfpcalc.Raw(300.4, 948), testfpcalc.DecodeNote, 3), 0, false},
		{"a clean run", testfpcalc.Write(t, testfpcalc.Raw(300.4, 948), "", 0), 0, true},
	} {
		svc.Ingest.fpcalcPath = c.stub
		fp, raw, secs := svc.Ingest.fingerprintFile(ctx, "/music/song.flac", c.expected)
		if got := fp != ""; got != c.keep {
			t.Errorf("%s: fingerprint kept = %v (%q), want %v", c.name, got, fp, c.keep)
		}
		if got := len(raw) > 0; got != c.keep {
			t.Errorf("%s: raw vector kept = %v, want %v", c.name, got, c.keep)
		}
		if c.keep && secs != 300 {
			t.Errorf("%s: length = %d s, want fpcalc's 300", c.name, secs)
		}
	}
}

// The identify pipeline asks fpcalc with the length the review unit
// stored, so a file whose last frame is damaged still gets its
// fingerprint.
func TestMatchTracksKeepsAPartialFingerprint(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newCatalogFixture(t)
	svc.Ingest.fpcalcPath = testfpcalc.Write(t, testfpcalc.Raw(300.4, 948), testfpcalc.DecodeNote, 3)
	tracks, err := svc.Ingest.matchTracks(ctx, []reviewTrackDoc{{Path: filepath.Join(t.TempDir(), "song.flac"), DurationMS: 300000}})
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != 1 || tracks[0].Fingerprint == "" {
		t.Fatalf("tracks = %+v, want the partial read's fingerprint", tracks)
	}
}

// Matching a ripped CD again never fingerprints the rip, whose opening
// audio would vote for every track carved from it. An ordinary file in
// the same unit is still read. The docs are taken from the stored entry,
// as the identify worker reads them.
func TestMatchTracksLeavesACarvedTrackUnprinted(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, carved, ripDir, _ := cueSplitFixture(t)
	if _, err := fixtures.Generate(ripDir, fixtures.Spec{
		Name: "Bonus", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": "Bonus", "ALBUM": "Rip Album", "ARTIST": "Rip Artist", "ALBUMARTIST": "Rip Artist", "TRACKNUMBER": "3"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	id, err := svc.Ingest.RematchItem(ctx, uc, carved)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := svc.db.ReviewEntryByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(entry.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Tracks) != 3 {
		t.Fatalf("unit = %+v, want the two carved tracks and the bonus", payload.Tracks)
	}
	// An entry identified before keeps what the rip was read as.
	for i := range payload.Tracks {
		if filepath.Base(payload.Tracks[i].Path) != "Bonus.flac" {
			payload.Tracks[i].Fingerprint = "the rip's opening"
		}
	}
	bin, calls := testfpcalc.WriteLogging(t, testfpcalc.Raw(2, 16), "", 0)
	svc.Ingest.fpcalcPath = bin
	tracks, err := svc.Ingest.matchTracks(ctx, payload.Tracks)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range tracks {
		if printed, want := tr.Fingerprint != "", filepath.Base(tr.Path) == "Bonus.flac"; printed != want {
			t.Errorf("%s (%s) fingerprinted = %v, want %v", tr.Tags["TITLE"], filepath.Base(tr.Path), printed, want)
		}
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(log), "Rip Album.flac") || !strings.Contains(string(log), "Bonus.flac") {
		t.Errorf("fpcalc ran on %q, want the bonus file alone", log)
	}
}
