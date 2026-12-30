package fixtures

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"

	"golang.org/x/image/tiff"
)

// Cover art the artwork surfaces are tested against, synthesized here
// for the same reason the audio is: no binary media in the repository,
// and a generator says what the bytes are instead of a file asking to be
// trusted.

// ExoticCoverWidth and ExoticCoverHeight are what a test asserts the
// catalog measured. Not square, so a cover reported as 240 x 180 proves
// the dimensions were read rather than guessed from one number.
const (
	ExoticCoverWidth  = 240
	ExoticCoverHeight = 180
)

// ExoticCoverName is the file GenerateExoticCover writes. The extension
// is what a picker filters on, so it has to be one the app offers.
const ExoticCoverName = "sleeve.tiff"

// GenerateExoticCover writes a TIFF cover into dir and returns its path.
//
// TIFF is the useful format to test with: it is the one the catalog
// decodes and the Go standard library does not, so a cover that reaches
// the slot measured proves the artwork guard asked the catalog's own
// recognizer rather than http.DetectContentType.
func GenerateExoticCover(dir string) (string, error) {
	img := image.NewRGBA(image.Rect(0, 0, ExoticCoverWidth, ExoticCoverHeight))
	for x := range ExoticCoverWidth {
		for y := range ExoticCoverHeight {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 160, A: 255})
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("fixtures: cover directory: %w", err)
	}
	// Encoded whole and written once, like every other fixture: a
	// streamed encode reports its last error at Close, and a deferred
	// Close that drops it hands back a truncated file with a nil error.
	var buf bytes.Buffer
	if err := tiff.Encode(&buf, img, nil); err != nil {
		return "", fmt.Errorf("fixtures: encoding cover: %w", err)
	}
	path := filepath.Join(dir, ExoticCoverName)
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		return "", fmt.Errorf("fixtures: writing cover: %w", err)
	}
	return path, nil
}

// RasterCoverSize is the side of the square cover RasterCover draws: the
// Cover Art Archive's 500 px rendition, which is the one a review row draws.
const RasterCoverSize = 500

// RasterCover encodes a square PNG cover for seed, the picture an archive
// stub serves for a release: a field and a diagonal band in two colours
// the seed picks, the band's slope turning with it, so each seed draws a
// cover of its own and the same seed draws the same bytes.
func RasterCover(seed int) ([]byte, error) { return RasterCoverAt(seed, RasterCoverSize) }

// RasterCoverAt is RasterCover size pixels square, as an archive's larger
// rendition of the same picture.
func RasterCoverAt(seed, size int) ([]byte, error) {
	field, band := coverColour(seed), coverColour(seed+7)
	slope := seed%3 + 1
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := range size {
		for x := range size {
			c := field
			if at := RasterCoverSize * (x + y*slope) / size; at%160 < 48 {
				c = band
			}
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("fixtures: encoding cover: %w", err)
	}
	return buf.Bytes(), nil
}

// coverColour is an opaque colour for n, its channels stepped apart by
// different primes so neighbouring n read as different colours.
func coverColour(n int) color.RGBA {
	n = max(n, 0)
	return color.RGBA{
		R: uint8(40 + n*83%200),
		G: uint8(40 + n*151%200),
		B: uint8(40 + n*211%200),
		A: 255,
	}
}
