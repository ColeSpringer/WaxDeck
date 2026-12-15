package service

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxdeck/fixtures"
)

// An entry naming a recording two items share an id for lands on the
// copy whose album it names: the tie on the id is taken only when nothing
// else in the entry tells the copies apart, and then it takes the copy
// with the lowest pid.
func TestPlaylistImportKeepsTheCopyTheAlbumNames(t *testing.T) {
	t.Parallel()
	ctx, f := newMigrateFixtureWith(t, copiesOfOneRecording)
	const mbid = "00000000-0000-4000-8000-0000000000dd"
	namesakes := f.itemsTitled(t, ctx, "Twice Song")
	if len(namesakes) != 2 {
		t.Fatalf("namesakes = %d items, want two", len(namesakes))
	}
	for _, it := range namesakes {
		if err := f.svc.lib.EditFields(ctx, it.PID, map[string]string{"mbid": mbid}, waxbin.EditOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	lowest, named := namesakes[0], namesakes[1]

	out, err := f.svc.Playlists.ImportStreamingPlaylist(ctx, f.uc, PlaylistImportInput{
		Source: "portable", Name: "Named copy",
		Refs: []PortableRefDTO{
			{Kind: "track", MBID: mbid, Artist: "Twice Artist", Title: "Twice Song", Album: named.Album},
			{Kind: "track", MBID: mbid, Artist: "Twice Artist", Title: "Twice Song"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Resolved != 2 {
		t.Fatalf("import = %+v, want both entries resolved", out)
	}
	want := []string{apiPID(PrefixTrack, named.PID), apiPID(PrefixTrack, lowest.PID)}
	if got := memberPIDs(t, ctx, f.svc, f.uc, out.PlaylistPID); !samePIDs(got, want) {
		t.Fatalf("members = %v, want the %s copy, then the lowest pid for the entry naming no album (%v)", got, named.Album, want)
	}
}

// splitRecording is one recording held in two libraries, a copy in each
// under one file name and with one recording id as enrichment gives them:
// the home library's on "Single", the other's on "Compilation". It
// answers the copies,
// lowest pid first, and the API pid of the library each album sits in.
func splitRecording(t *testing.T) (context.Context, *migrateFixture, []*model.ItemView, map[string]string) {
	t.Helper()
	// One file name, two recordings' worth of audio.
	song := func(title, album string) fixtures.Spec {
		return fixtures.Spec{
			Name: "split", SameAudioAs: album, Codec: fixtures.CodecFLAC, Duration: 3 * time.Second,
			Tags: map[string]string{"TITLE": title, "ARTIST": "Split Artist", "ALBUM": album},
		}
	}
	elsewhere := t.TempDir()
	if _, err := fixtures.Generate(elsewhere, song("Split Song", "Compilation")); err != nil {
		t.Fatal(err)
	}
	ctx, f := newMigrateFixtureWith(t, func(t *testing.T, libDir string) {
		if _, err := fixtures.Generate(filepath.Join(libDir, "single"), song("Split Song", "Single")); err != nil {
			t.Fatal(err)
		}
	}, Root{Name: "elsewhere", Path: elsewhere})
	copies := f.itemsTitled(t, ctx, "Split Song")
	if len(copies) != 2 {
		t.Fatalf("copies = %d items, want one in each library", len(copies))
	}
	for _, it := range copies {
		if err := f.svc.lib.EditFields(ctx, it.PID, map[string]string{"mbid": splitRecordingMBID}, waxbin.EditOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	libs, err := f.svc.Roots.Libraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	libraryOf := map[string]string{}
	for _, lib := range libs {
		if lib.Name == "elsewhere" {
			libraryOf["Compilation"] = lib.PID
		} else {
			libraryOf["Single"] = lib.PID
		}
	}
	return ctx, f, copies, libraryOf
}

const splitRecordingMBID = "00000000-0000-4000-8000-0000000000ee"

// grantedOnly is a reader granted the one library given by its API pid.
func grantedOnly(uc *UserCtx, library string) *UserCtx {
	return &UserCtx{
		ID: uc.ID, CatalogPID: uc.CatalogPID,
		Libraries: map[string]bool{strings.TrimPrefix(library, PrefixLibrary+"-"): true},
	}
}

// An importer granted one of two libraries that each hold a copy of a
// recording lands on the copy they may hold, whichever pid it has and
// whichever album the entry names, and never on the hidden one.
func TestPlaylistImportLooksPastAHiddenCopy(t *testing.T) {
	t.Parallel()
	ctx, f, copies, libraryOf := splitRecording(t)
	for _, c := range []struct {
		what            string
		visible, hidden int
	}{
		{"the visible copy has the lower pid", 0, 1},
		{"the visible copy has the higher pid", 1, 0},
	} {
		reader := grantedOnly(f.uc, libraryOf[copies[c.visible].Album])
		out, err := f.svc.Playlists.ImportStreamingPlaylist(ctx, reader, PlaylistImportInput{
			Source: "portable", Name: c.what,
			Refs: []PortableRefDTO{{
				Kind: "track", MBID: splitRecordingMBID, Artist: "Split Artist", Title: "Split Song", Album: copies[c.hidden].Album,
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if out.Resolved != 1 {
			t.Errorf("%s: import = %+v, want the entry resolved", c.what, out)
			continue
		}
		want := []string{apiPID(PrefixTrack, copies[c.visible].PID)}
		if got := memberPIDs(t, ctx, f.svc, f.uc, out.PlaylistPID); !samePIDs(got, want) {
			t.Errorf("%s: members = %v, want the visible copy %v", c.what, got, want)
		}
	}
}

// An M3U line naming a file by a relative path that both libraries hold
// names the one copy its importer may see, which a line with no label
// takes; for a reader of both it names two, which such a line cannot
// pick between.
func TestM3UImportTakesTheOneCopyItsImporterMaySee(t *testing.T) {
	t.Parallel()
	ctx, f, copies, libraryOf := splitRecording(t)
	doc := "#EXTM3U\nsplit.flac\n"
	for _, c := range copies {
		reader := grantedOnly(f.uc, libraryOf[c.Album])
		out, err := f.svc.Playlists.ImportPlaylistM3U(ctx, reader, "From "+c.Album, "", doc)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{apiPID(PrefixTrack, c.PID)}
		if got := memberPIDs(t, ctx, f.svc, f.uc, out.Playlist.PID); out.Matched != 1 || !samePIDs(got, want) {
			t.Errorf("a reader of %s: matched %d, members %v, want %v", c.Album, out.Matched, got, want)
		}
	}
	preview, err := f.svc.Playlists.PreviewPlaylistM3U(ctx, f.uc, doc)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Unmatched != 1 {
		t.Errorf("a reader of both libraries = %+v, want the line unmatched", preview)
	}
}
