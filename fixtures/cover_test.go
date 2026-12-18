package fixtures

import (
	"bytes"
	"image"
	_ "image/png"
	"os"
	"path/filepath"
	"testing"

	_ "golang.org/x/image/tiff"
)

// The cover is what the artwork surfaces assert against, so its
// dimensions and its format are the fixture's contract: a spec reads
// "tiff, 240 x 180" off the screen and off the catalog.
func TestExoticCoverIsATiffOfTheDeclaredSize(t *testing.T) {
	dir := t.TempDir()
	path, err := GenerateExoticCover(dir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != ExoticCoverName {
		t.Fatalf("wrote %q, want %q", filepath.Base(path), ExoticCoverName)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if format != "tiff" {
		t.Errorf("format = %q, want tiff", format)
	}
	if cfg.Width != ExoticCoverWidth || cfg.Height != ExoticCoverHeight {
		t.Errorf("size = %dx%d, want %dx%d",
			cfg.Width, cfg.Height, ExoticCoverWidth, ExoticCoverHeight)
	}
}

// The archive stub serves these as release fronts, and a spec tells two
// releases' covers apart by their pixels: each seed draws its own, and
// the same seed draws the same bytes on every run.
func TestRasterCoverIsADistinctPNGPerSeed(t *testing.T) {
	decode := func(seed int) (image.Image, []byte) {
		t.Helper()
		raw, err := RasterCover(seed)
		if err != nil {
			t.Fatal(err)
		}
		img, format, err := image.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if format != "png" {
			t.Errorf("seed %d: format = %q, want png", seed, format)
		}
		if b := img.Bounds(); b.Dx() != RasterCoverSize || b.Dy() != RasterCoverSize {
			t.Errorf("seed %d: size = %dx%d, want %dx%d", seed, b.Dx(), b.Dy(), RasterCoverSize, RasterCoverSize)
		}
		return img, raw
	}
	one, oneRaw := decode(1)
	two, _ := decode(2)
	_, again := decode(1)
	if !bytes.Equal(oneRaw, again) {
		t.Error("one seed drew two different covers")
	}
	differ := false
	for _, at := range []image.Point{{0, 0}, {RasterCoverSize / 2, RasterCoverSize / 2}, {RasterCoverSize - 1, RasterCoverSize - 1}} {
		if one.At(at.X, at.Y) != two.At(at.X, at.Y) {
			differ = true
		}
	}
	if !differ {
		t.Error("seeds 1 and 2 drew the same cover")
	}
}
