package fixtures_test

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxflow/m3u8"
)

// The conformance presentations are the tone as the streaming engine
// renders one item for a player that plays HLS, in each format the suite
// plays: a master naming one variant, a VOD media playlist whose lengths
// add up to the tone's, an fMP4 init header and every segment it lists.
func TestConformancePresentations(t *testing.T) {
	tone := fixtures.ConformanceMedia()[0]
	out := t.TempDir()
	masters, err := fixtures.GenerateConformancePresentations(out)
	if err != nil {
		t.Fatal(err)
	}
	codecs := map[string]string{"opus": "Opus", "flac": "fLaC"}
	if len(masters) != len(fixtures.ConformancePresentationFormats) {
		t.Fatalf("%d presentations, want one per format", len(masters))
	}
	for i, format := range fixtures.ConformancePresentationFormats {
		t.Run(format, func(t *testing.T) {
			dir := filepath.Join(out, fixtures.ConformancePresentationDir(format))
			if masters[i] != filepath.Join(dir, "master.m3u8") {
				t.Fatalf("master at %s, want %s", masters[i], filepath.Join(dir, "master.m3u8"))
			}
			verifyPresentation(t, dir, tone, codecs[format])
		})
	}
}

func verifyPresentation(t *testing.T, dir string, tone fixtures.Spec, codecs string) {
	t.Helper()
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	master, err := m3u8.ParseMaster(string(read("master.m3u8")))
	if err != nil {
		t.Fatal(err)
	}
	if len(master.Variants) != 1 || master.Variants[0].URI != "media.m3u8" || master.Variants[0].Codecs != codecs {
		t.Fatalf("master variants %+v, want one media.m3u8 with codecs %q", master.Variants, codecs)
	}
	media, err := m3u8.ParseMedia(string(read("media.m3u8")))
	if err != nil {
		t.Fatal(err)
	}
	if media.InitURI != "init.mp4" || !media.End {
		t.Fatalf("media playlist init %q end %v, want init.mp4 and an ENDLIST", media.InitURI, media.End)
	}
	if init := read("init.mp4"); len(init) < 8 || string(init[4:8]) != "ftyp" {
		t.Fatalf("init header starts %q, want an ftyp box", init[:min(8, len(init))])
	}
	var total float64
	for _, row := range media.Segments {
		total += row.Seconds
		seg := read(row.URI)
		if len(seg) < 8 || (string(seg[4:8]) != "styp" && string(seg[4:8]) != "moof") {
			t.Fatalf("segment %s starts %q, want an fMP4 fragment", row.URI, seg[:min(8, len(seg))])
		}
	}
	if len(media.Segments) < 4 {
		t.Fatalf("%d segments, want the tone cut every two seconds", len(media.Segments))
	}
	if want := tone.Duration.Seconds(); math.Abs(total-want) > 0.05 {
		t.Fatalf("segments add up to %.3f s, want the tone's %.3f", total, want)
	}
}
