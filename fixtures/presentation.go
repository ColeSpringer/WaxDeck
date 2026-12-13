package fixtures

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/colespringer/waxflow"
	"github.com/colespringer/waxflow/container"
	"github.com/colespringer/waxflow/container/mp4"
	"github.com/colespringer/waxflow/m3u8"
)

// ConformancePresentationFormats are the renderings the engine suite
// plays: Opus, what a capped or boosted stream gets, and FLAC, what a
// track carved from a lossless rip gets.
var ConformancePresentationFormats = []string{"opus", "flac"}

// ConformancePresentationDir is where the conformance preset writes the
// tone's presentation in format: beside the tone, so a harness that knows
// where the tone is finds it.
func ConformancePresentationDir(format string) string { return "conformance-hls-" + format }

// GenerateConformancePresentations writes the conformance tone into out as
// a presentation in each of ConformancePresentationFormats, cut every two
// seconds, and returns their master playlists' paths in that order.
func GenerateConformancePresentations(out string) ([]string, error) {
	var masters []string
	for _, format := range ConformancePresentationFormats {
		master, err := GeneratePresentation(filepath.Join(out, ConformancePresentationDir(format)),
			ConformanceMedia()[0], format, 2)
		if err != nil {
			return masters, err
		}
		masters = append(masters, master)
	}
	return masters, nil
}

// GeneratePresentation writes spec's tone into dir as an HLS presentation
// the way the streaming engine renders one item for a player that plays
// HLS, through the engine's own segmenter: master.m3u8 naming one variant,
// its VOD media.m3u8, an fMP4 init.mp4 and seg-<n>.m4s every segSeconds.
// format is an engine output with a segmented form ("opus" is what the
// server hands a capped or boosted stream). Returns the master's path.
func GeneratePresentation(dir string, spec Spec, format string, segSeconds float64) (string, error) {
	s := spec.withDefaults()
	wav, err := buildSourceWAV(s)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("fixtures: creating %s: %w", dir, err)
	}
	info, err := engine.Probe(context.Background(), container.BytesSource(wav), "wav", nil)
	if err != nil {
		return "", fmt.Errorf("fixtures: probing the tone: %w", err)
	}
	opts := waxflow.TranscodeOptions{Format: format}
	plan, err := engine.PlanSegments(info.Default(), opts, segSeconds)
	if err != nil {
		return "", fmt.Errorf("fixtures: planning %s segments: %w", format, err)
	}
	init, err := engine.InitSegment(plan, opts)
	if err != nil {
		return "", fmt.Errorf("fixtures: the init header: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "init.mp4"), init, 0o644); err != nil {
		return "", err
	}
	_, err = engine.TranscodeSegments(context.Background(), container.BytesSource(wav), "wav", opts,
		waxflow.SegmentedOptions{SegmentSamples: plan.SegmentSamples},
		func(seg mp4.Segment) error {
			return os.WriteFile(filepath.Join(dir, fmt.Sprintf("seg-%d.m4s", seg.Index)), seg.Data, 0o644)
		})
	if err != nil {
		return "", fmt.Errorf("fixtures: encoding %s segments: %w", format, err)
	}

	rows, err := plan.MediaSegments(func(n int64) string { return fmt.Sprintf("seg-%d.m4s", n) })
	if err != nil {
		return "", fmt.Errorf("fixtures: listing %s segments: %w", format, err)
	}
	media, err := m3u8.Media("init.mp4", rows)
	if err != nil {
		return "", fmt.Errorf("fixtures: the media playlist: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "media.m3u8"), []byte(media), 0o644); err != nil {
		return "", err
	}
	master, err := m3u8.Master(m3u8.MasterPlaylist{Variants: []m3u8.MasterVariant{plan.MasterVariant("media.m3u8")}})
	if err != nil {
		return "", fmt.Errorf("fixtures: the master playlist: %w", err)
	}
	path := filepath.Join(dir, "master.m3u8")
	if err := os.WriteFile(path, []byte(master), 0o644); err != nil {
		return "", err
	}
	return path, nil
}
