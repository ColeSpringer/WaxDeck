package sourcetags

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	waxlabel "github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/fixtures"
)

// Restamp reads the uploader and title out of the file it is handed, so a
// source with nothing beside its file still delivers the clean tags.
func TestRestampCleansTheFilesOwnTags(t *testing.T) {
	t.Parallel()
	paths, err := fixtures.Generate(t.TempDir(), fixtures.Spec{Codec: fixtures.CodecMP3, Duration: 200 * time.Millisecond,
		Tags: map[string]string{"TITLE": "Song (Official Video)", "ARTIST": "Juvenile - Topic"}})
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	var out bytes.Buffer
	n, err := Restamp(context.Background(), t.TempDir(), ".mp3", in, &out, Source{URL: "https://example.invalid/v/1", ID: "1", Music: true})
	if err != nil {
		t.Fatalf("Restamp: %v", err)
	}
	if n != int64(out.Len()) {
		t.Errorf("n = %d, wrote %d", n, out.Len())
	}
	doc, err := waxlabel.Parse(context.Background(), waxlabel.BytesSource(out.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[tag.Key][]string{
		tag.Artist:    {"Juvenile"},
		tag.Title:     {"Song"},
		tag.SourceURL: {"https://example.invalid/v/1"},
		tag.SourceID:  {"1"},
	} {
		if got, _ := doc.Get(k); !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

// The committed-with-error quadrant is driven by a post-commit fsync, which
// no integration test can provoke, so this table is the only pin the
// decision gets.
func TestWriteLanded(t *testing.T) {
	t.Parallel()
	postCommit := errors.New("syncing directory: input/output error")
	for _, tc := range []struct {
		name string
		res  waxlabel.SaveResult
		err  error
		want bool
	}{
		{"the bytes landed", waxlabel.SaveResult{Committed: true}, nil, true},
		{"a no-op plan wrote nothing by contract", waxlabel.SaveResult{}, nil, true},
		{"the write landed and a step after it failed", waxlabel.SaveResult{Committed: true}, postCommit, true},
		{"nothing was written", waxlabel.SaveResult{}, postCommit, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := writeLanded(tc.res, tc.err); got != tc.want {
				t.Errorf("writeLanded(%+v, %v) = %v, want %v", tc.res, tc.err, got, tc.want)
			}
		})
	}
}

// embedded is an MP3 holding tags as WaxTap's embed writes them before the
// tag pass runs.
func embedded(t *testing.T, tags map[string]string) string {
	t.Helper()
	paths, err := fixtures.Generate(t.TempDir(), fixtures.Spec{Codec: fixtures.CodecMP3, Duration: 200 * time.Millisecond, Tags: tags})
	if err != nil {
		t.Fatal(err)
	}
	return paths[0]
}

// The embed dates a video by its upload year unless an Art Track states a
// release date, so a music video that carries a Music card's album (the
// watch-page fallback) loses that date: beside an album it would read as
// the album's. An Art Track's release date, a plain video's date and a
// podcast's or book's tags stay as they are.
func TestAnUploadDateNeverStandsBesideACardAlbum(t *testing.T) {
	t.Parallel()
	const video = "Radiohead - Paranoid Android (Official Video)"
	for _, tc := range []struct {
		name      string
		tags      map[string]string
		src       Source
		album     []string
		date      []string
		wantTitle string
	}{
		{"a music video with a card album",
			map[string]string{"TITLE": video, "ARTIST": "Radiohead", "ALBUM": "OK Computer", "DATE": "2009"},
			Source{Author: "Radiohead", Title: video, Music: true},
			[]string{"OK Computer"}, nil, "Radiohead - Paranoid Android"},
		{"an Art Track with a release date",
			map[string]string{"TITLE": "Paranoid Android", "ARTIST": "Radiohead", "ALBUM": "OK Computer", "DATE": "1997"},
			Source{Author: "Radiohead - Topic", Title: "Paranoid Android", Music: true,
				ArtTrack: &ArtTrack{Title: "Paranoid Android", Artists: []string{"Radiohead"}, Album: "OK Computer", Released: "1997-05-21"}},
			[]string{"OK Computer"}, []string{"1997-05-21"}, "Paranoid Android"},
		{"a plain video",
			map[string]string{"TITLE": video, "ARTIST": "Radiohead", "DATE": "2009"},
			Source{Author: "Radiohead", Title: video, Music: true},
			nil, []string{"2009"}, "Radiohead - Paranoid Android"},
		{"a podcast episode",
			map[string]string{"TITLE": "Episode 12", "ARTIST": "The Show", "ALBUM": "The Show", "DATE": "2021"},
			Source{Author: "The Show", Title: "Episode 12"},
			[]string{"The Show"}, []string{"2021"}, "Episode 12"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := embedded(t, tc.tags)
			if err := Stamp(context.Background(), path, tc.src); err != nil {
				t.Fatalf("Stamp: %v", err)
			}
			doc, err := waxlabel.ParseFile(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			for k, want := range map[tag.Key][]string{tag.Album: tc.album, tag.RecordingDate: tc.date, tag.Title: {tc.wantTitle}} {
				if got, _ := doc.Get(k); !slices.Equal(got, want) {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
		})
	}
}
