// Package sourcetags is the tag pass every acquisition provider runs on a
// downloaded file: provenance (where the audio came from) and the clean
// tags the source got wrong, in one WaxLabel write. The noise rules live
// in sourcenoise; this package only decides what to write.
package sourcetags

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	waxlabel "github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/server/internal/sourcenoise"
)

// Source is what the source says about one download.
type Source struct {
	URL    string // written as SOURCE_URL
	ID     string // written as SOURCE_ID
	Author string // the uploader; the file's ARTIST
	Title  string
	// ArtTrack is what an Art Track's description states, nil for any
	// other upload.
	ArtTrack *ArtTrack
	// Music cleans the title and takes ArtTrack; a podcast episode or an
	// audiobook keeps its title as delivered.
	Music bool
	// CardArtists is who the Music card on a video's page credits its song to,
	// nil where it has none.
	CardArtists []string
}

// ArtTrack is the label's own metadata for an Art Track upload: its whole
// title, credited artists, album and release date (YYYY-MM-DD, "" when it
// states none).
type ArtTrack struct {
	Title    string
	Artists  []string
	Album    string
	Released string
}

// ErrPostCommit says the tags landed and a step after the write failed.
var ErrPostCommit = errors.New("source tags written; a step after the write failed")

// Stamp writes the provenance tags and, from src, ARTIST without YouTube's
// " - Topic" suffix; for music also the title without upload notes and,
// for an Art Track, its title, artists, album and release date (no date
// when it states none). A music video with a Music card is by the card's
// artists, and one carrying the card's album loses the embed's date, its
// upload's. A VEVO channel's is by the artist it is named for
// (sourcenoise.VevoCredit); any other title's "Artist - Track" split is never
// written. A tag already holding what it would get is left alone.
func Stamp(ctx context.Context, path string, src Source) error {
	doc, err := waxlabel.ParseFile(ctx, path)
	if err != nil {
		return fmt.Errorf("parse: %w", err)
	}
	ed := doc.Edit()
	set := func(k tag.Key, vals ...string) {
		if cur, _ := doc.Get(k); !slices.Equal(cur, vals) {
			ed.Set(k, vals...)
		}
	}
	if src.URL != "" {
		set(tag.SourceURL, src.URL)
	}
	if src.ID != "" {
		set(tag.SourceID, src.ID)
	}
	set(tag.AcquisitionDate, time.Now().UTC().Format(time.RFC3339))
	c := clean(src)
	if album, _ := doc.Get(tag.Album); src.Music && src.ArtTrack == nil && len(album) > 0 {
		// An album without an Art Track is the watch page's Music card,
		// which states no date, so the embed dated the file by its upload.
		c.dropDate = true
	}
	if len(c.artists) > 0 {
		// Several artists are a repeated ARTIST, which the catalog reads as
		// a stated credit list rather than a joined name it must guess at.
		set(tag.Artist, c.artists...)
	}
	if c.title != "" {
		set(tag.Title, c.title)
	}
	if c.album != "" {
		set(tag.Album, c.album)
	}
	switch {
	case c.date != "":
		set(tag.RecordingDate, c.date)
	case c.dropDate:
		// The embed's upload date would date a real album.
		if cur, _ := doc.Get(tag.RecordingDate); len(cur) > 0 {
			ed.Clear(tag.RecordingDate)
		}
	}
	plan, err := ed.Prepare()
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	if _, res, err := plan.Execute(ctx, waxlabel.SaveBack()); err != nil {
		if writeLanded(res, err) {
			return fmt.Errorf("%w: %w", ErrPostCommit, err)
		}
		return fmt.Errorf("write: %w", err)
	}
	return nil
}

type cleaned struct {
	artists            []string
	title, album, date string
	dropDate           bool
}

func clean(src Source) cleaned {
	var c cleaned
	if a := strings.TrimSpace(sourcenoise.StripTopicSuffix(src.Author)); a != "" {
		c.artists = []string{a}
	}
	if !src.Music {
		return c
	}
	c.title = sourcenoise.CleanUploadNotes(src.Title)
	if len(c.artists) > 0 && sourcenoise.IsVevo(c.artists[0]) {
		c.artists[0], c.title = sourcenoise.VevoCredit(c.artists[0], c.title)
	}
	if len(src.CardArtists) > 0 {
		c.artists = src.CardArtists
	}
	// The label's own metadata wins whole: its title, and its release date
	// or none.
	if at := src.ArtTrack; at != nil && at.Title != "" && len(at.Artists) > 0 {
		c.artists, c.title, c.album, c.date = at.Artists, at.Title, at.Album, at.Released
		c.dropDate = at.Released == ""
	}
	return c
}

// Restamp lands r in a temp file under dir (the system temp when empty),
// stamps it with the file's own ARTIST and TITLE as the author and title,
// and copies the result to w. It is for a source whose file carries all it
// knows; the stamp is best effort, so a file WaxLabel cannot read is
// copied as delivered.
func Restamp(ctx context.Context, dir, ext string, r io.Reader, w io.Writer, src Source) (int64, error) {
	tmp, err := os.CreateTemp(dir, "restamp-*"+ext)
	if err != nil {
		return 0, err
	}
	path := tmp.Name()
	defer os.Remove(path)
	_, err = io.Copy(tmp, r)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, err
	}
	if doc, err := waxlabel.ParseFile(ctx, path); err == nil {
		f := doc.Fields()
		src.Title = f.Title
		// A stated list of several is already a credit, not an uploader.
		if len(f.Artists) == 1 {
			src.Author = f.Artists[0]
		}
		_ = Stamp(ctx, path, src)
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return io.Copy(w, f)
}

// writeLanded says whether a SaveBack write reached the file. Committed is
// what answers that, not the error: an error with Committed set is a landed
// write whose post-commit step failed, so the bytes are in place and the plan
// is spent. A clean run with Committed clear is a no-op plan, which writes
// nothing by contract and is not a failure either. Duplicated from the
// service package, which this one cannot import.
func writeLanded(res waxlabel.SaveResult, err error) bool {
	return err == nil || res.Committed
}
