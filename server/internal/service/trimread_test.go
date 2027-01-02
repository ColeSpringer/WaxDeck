package service

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/colespringer/waxbin"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/testfpcalc"
)

// A sonic vector is kept by the audio of its file, so a track trimmed below
// what can be analyzed is queued, offered and read by its whole file.
func TestATrimmedTrackIsAnalyzedByItsWholeFile(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCueFixture(t)
	it := titled(t, ctx, svc, "Delta Groove")
	key, _ := essenceFor(t, ctx, svc, uc, itemAPIPID(it))
	if err := svc.lib.SetTrim(ctx, it.PID, 1000, 2000); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Similarity.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	w, queued := leaseAll(t, ctx, svc)[itemAPIPID(it)]
	if !queued || w.Essence != key || w.DurationMs != 3500 || w.LocalPath == "" {
		t.Errorf("work = %+v (queued %v), want the file's 3500 ms under %s with its path", w, queued, key)
	}
	if from, to, err := sonicWindow(titled(t, ctx, svc, "Delta Groove")); from != 0 || to != 0 || err != nil {
		t.Errorf("the server's own analysis reads %d to %d (%v), want the whole file", from, to, err)
	}
}

// A trim set while a worker has the track changes nothing about the audio
// the worker heard.
func TestATrimKeepsTheVectorAWorkerIsMaking(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newCueFixture(t)
	if _, err := svc.Similarity.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	it := titled(t, ctx, svc, "Delta Groove")
	w, ok := leaseAll(t, ctx, svc)[itemAPIPID(it)]
	if !ok {
		t.Fatal("the track was not queued")
	}
	if err := svc.lib.SetTrim(ctx, it.PID, 1000, 2000); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Similarity.IngestEmbeddings(ctx, "test", 8, []EmbeddingUpload{{
		PID: w.PID, Essence: w.Essence, Vector: []float32{1, 0, 0, 0, 0, 0, 0, 0}}})
	if err != nil || res.Accepted != 1 {
		t.Fatalf("report = %+v (%v), want the vector kept", res, err)
	}
	forgetSweep(svc)
	if _, err := svc.Similarity.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got := embeddingCount(t, ctx, svc); got != 1 {
		t.Errorf("%d vectors after a sweep, want the trimmed track's", got)
	}
}

// askedSource keeps the fingerprints it is asked about.
type askedSource struct {
	lookupSource
	asked *[]match.Fingerprint
}

func (s askedSource) LookupFingerprint(_ context.Context, fp match.Fingerprint) ([]match.FingerprintHit, error) {
	*s.asked = append(*s.asked, fp)
	return nil, nil
}

// AcoustID knows a fingerprint by the length of the file it was made from, so
// a trimmed track is looked up by its file's, and scored by its own.
func TestATrimmedTrackIsLookedUpByItsFilesLength(t *testing.T) {
	t.Parallel()
	lib := t.TempDir()
	if _, err := fixtures.Generate(filepath.Join(lib, "Band"), fixtures.Spec{
		Name: "video", Codec: fixtures.CodecFLAC, Duration: 9 * time.Second,
		Tags: map[string]string{"TITLE": "Song", "ARTIST": "Band"},
	}); err != nil {
		t.Fatal(err)
	}
	var asked []match.Fingerprint
	ctx, svc, uc, _ := openServiceAt(t, t.TempDir(), func(cfg *Config) {
		cfg.Roots = []Root{{Name: "music", Path: lib}}
		cfg.MatchSource = askedSource{lookupSource{search: func(context.Context) error { return nil }}, &asked}
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	svc.Ingest.fpcalcPath = testfpcalc.Write(t, testfpcalc.Raw(9, 64), "", 0)
	it := titled(t, ctx, svc, "Song")
	if err := svc.lib.SetTrim(ctx, it.PID, 3000, 7000); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Ingest.RematchItem(ctx, uc, itemAPIPID(it)); err != nil {
		t.Fatal(err)
	}
	for svc.Ingest.DrainMatchQueue(ctx) {
	}
	if len(asked) != 1 || asked[0].DurationSec != 9 || asked[0].Value == "" {
		t.Errorf("AcoustID was asked about %+v, want the file's 9 s", asked)
	}
	tracks, err := svc.Ingest.matchTracks(ctx, []reviewTrackDoc{itemTrackDoc(titled(t, ctx, svc, "Song"))})
	if err != nil || len(tracks) != 1 || tracks[0].DurationSec != 4 {
		t.Errorf("tracks = %+v (%v), want one scored by its 4 s", tracks, err)
	}
}
