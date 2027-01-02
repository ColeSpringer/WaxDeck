package service

import (
	"testing"

	"github.com/colespringer/waxbin/model"
)

func TestWindowBuckets(t *testing.T) {
	t.Parallel()

	// 1000 buckets over 1000 s decoded at 44.1 kHz: a second a bucket.
	const sec = 44100
	cases := []struct {
		name           string
		start, end     int64
		wantLo, wantHi int
	}{
		{"whole file", 0, 0, 0, 1000},
		{"closed window on bucket edges", 100 * sec, 200 * sec, 100, 200},
		{"a partial last bucket is kept", 100 * sec, 200*sec + 5880, 100, 201},
		{"open end runs to the last bucket", 800 * sec, 0, 800, 1000},
		{"a window inside one bucket is that bucket", 100*sec + 11760, 100*sec + 17640, 100, 101},
		{"an empty window still answers a bucket", 100 * sec, 100 * sec, 100, 101},
	}
	for _, c := range cases {
		lo, hi, ok := windowBuckets(1000, 44_100_000, c.start, c.end)
		if !ok || lo != c.wantLo || hi != c.wantHi {
			t.Errorf("%s: [%d, %d) = [%d, %d) %v, want [%d, %d)", c.name, c.start, c.end, lo, hi, ok, c.wantLo, c.wantHi)
		}
	}
}

// Every stretch is placed by the rate its envelope was decoded at, multiplied
// first: 7274 CD frames at 32 kHz is sample 3103573, bucket 969 of 1000 over
// 100 s (960 dividing first, 968 at a truncated 426 samples a frame).
func TestAStretchIsPlacedToTheSample(t *testing.T) {
	t.Parallel()
	cue := &model.ItemView{Virtual: true, StartFrames: 7274, SampleRate: 44100}
	if from, to, err := waveformSpan(cue, 3_200_000, 32000); err != nil || from != 3_103_573 || to != 0 {
		t.Errorf("a cue track = [%d, %d) %v, want [3103573, 0)", from, to, err)
	}
	if lo, hi, ok := windowBuckets(1000, 3_200_000, 3_103_573, 0); !ok || lo != 969 || hi != 1000 {
		t.Errorf("the cue track draws [%d, %d) %v, want [969, 1000)", lo, hi, ok)
	}
	trimmed := &model.ItemView{Trimmed: true, StartMS: 12345, EndMS: 99999, SampleRate: 44100}
	if from, to, err := waveformSpan(trimmed, 3_200_000, 32000); err != nil || from != 395_040 || to != 3_199_968 {
		t.Errorf("a trimmed track = [%d, %d) %v, want [395040, 3199968)", from, to, err)
	}
	trimmed.EndMS = 120_000
	if _, to, err := waveformSpan(trimmed, 3_200_000, 32000); err != nil || to != 3_200_000 {
		t.Errorf("a trim past the audio ends at %d (%v), want the audio's 3200000", to, err)
	}
	if _, _, err := waveformSpan(trimmed, 3_200_000, 0); err == nil {
		t.Error("placed a trim in audio of no known rate")
	}
}

// A window that ends before it starts is no window, and one bucket drawn
// for it would be made up.
func TestAReversedWindowIsNotPlaced(t *testing.T) {
	t.Parallel()
	if lo, hi, ok := windowBuckets(1000, 44_100_000, 400*44100, 200*44100); ok {
		t.Errorf("placed the reversed window [400 s, 200 s) as [%d, %d)", lo, hi)
	}
}

// A window past the decoded audio cannot be drawn from it, and peaks
// that carry no length place nothing.
func TestAWindowPastTheDecodedSpanIsNotPlaced(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name               string
		frames, start, end int64
	}{
		{"an end past the audio", 44_100_000, 41_160_000, 47_040_000},
		{"a start past the audio", 44_100_000, 47_040_000, 0},
		{"a start at the audio's end", 44_100_000, 44_100_000, 0},
		{"no frames", 0, 0, 4_410_000},
	} {
		if _, _, ok := windowBuckets(1000, c.frames, c.start, c.end); ok {
			t.Errorf("%s: placed [%d, %d) in %d frames", c.name, c.start, c.end, c.frames)
		}
	}
}

// A carved track's validator names the span its window was placed by: a
// re-analysis that decodes a different length re-slices the buckets.
func TestACarvedValidatorNamesTheSpanItWasPlacedBy(t *testing.T) {
	t.Parallel()
	base := waveformWindow(225, 450, 44_100_000, 44100)
	if base == waveformWindow(225, 450, 44_200_000, 44100) {
		t.Fatal("two decoded lengths give one validator")
	}
	if base == waveformWindow(225, 450, 44_100_000, 48000) {
		t.Fatal("two decoded rates give one validator")
	}
}
