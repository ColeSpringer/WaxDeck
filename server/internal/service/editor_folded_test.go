package service

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/read"

	"github.com/colespringer/waxdeck/fixtures"
)

// foldRelease is one artist's one-track release, filed in folder.
type foldRelease struct{ folder, artist, title string }

// foldLibrary scans the releases and answers each one's item by artist.
func foldLibrary(t *testing.T, releases ...foldRelease) (context.Context, *Library, *UserCtx, map[string]*model.ItemView) {
	t.Helper()
	var root string
	ctx, svc, admin := openEnrichFixture(t, func(c *Config) { root = c.Roots[0].Path })
	for i, r := range releases {
		spec := fixtures.Spec{
			Name: r.artist, Codec: fixtures.CodecFLAC, Duration: time.Duration(i+1) * time.Second,
			Tags: map[string]string{"TITLE": r.artist + " song", "ARTIST": r.artist, "ALBUMARTIST": r.artist, "ALBUM": r.title},
		}
		if _, err := fixtures.Generate(filepath.Join(root, r.folder), spec); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	views, err := svc.lib.Query(ctx, visibleItems().Build(), "")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]*model.ItemView{}
	for _, v := range views {
		by[v.Artist] = v
	}
	if len(by) != len(releases) {
		t.Fatalf("scanned %d artists' items, want %d", len(by), len(releases))
	}
	return ctx, svc, admin, by
}

// An artist renamed onto another's name merges into it, and a release of
// a title the survivor already has folds into the survivor's: the answer
// names each one that stopped answering and the one it became.
func TestAnArtistMergeNamesTheReleasesItFolded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		releases      []foldRelease
		albums, group bool
	}{
		// One folder: the editions share a key once the artist does.
		{"a same-titled release in one folder", []foldRelease{
			{"shared", "Ash Vale", "Common Ground"}, {"shared", "Birch Lane", "Common Ground"},
		}, true, true},
		// The folder keeps the editions apart; the release group is one.
		{"a same-titled release in two folders", []foldRelease{
			{"ash", "Ash Vale", "Common Ground"}, {"birch", "Birch Lane", "Common Ground"},
		}, false, true},
		{"releases titled apart", []foldRelease{
			{"ash", "Ash Vale", "Low Tide"}, {"birch", "Birch Lane", "High Tide"},
		}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, _, by := foldLibrary(t, tc.releases...)
			gone, kept := by["Ash Vale"], by["Birch Lane"]
			out, err := svc.Editor.RenameEntity(ctx, "artist", apiPID(PrefixArtist, gone.ArtistPID),
				map[string]string{"name": "Birch Lane"}, MetadataEditParams{})
			if err != nil {
				t.Fatal(err)
			}
			if out.Outcome != string(model.EntityRenameMerged) {
				t.Fatalf("outcome = %q, want merged", out.Outcome)
			}
			var want []FoldedDTO
			if tc.albums {
				want = append(want, FoldedDTO{apiPID(PrefixAlbum, gone.AlbumPID), apiPID(PrefixAlbum, kept.AlbumPID)})
			}
			if tc.group {
				want = append(want, FoldedDTO{
					apiPID(PrefixReleaseGroup, gone.ReleaseGroupPID), apiPID(PrefixReleaseGroup, kept.ReleaseGroupPID)})
			}
			// The write's own order; albums read before groups here.
			slices.SortFunc(out.Folded, func(a, b FoldedDTO) int { return strings.Compare(a.PID, b.PID) })
			if !slices.Equal(out.Folded, want) {
				t.Fatalf("folded = %+v, want %+v", out.Folded, want)
			}
			kinds := map[string]read.EntityKind{PrefixAlbum: read.EntityAlbum, PrefixReleaseGroup: read.EntityReleaseGroup}
			for _, f := range out.Folded {
				prefix, from, _ := parseAPIPID(f.PID)
				_, into, _ := parseAPIPID(f.Into)
				found, err := svc.lib.EntityByPIDs(ctx, kinds[prefix], []model.PID{from, into})
				if err != nil {
					t.Fatal(err)
				}
				if found[from] != nil || found[into] == nil {
					t.Errorf("%s answers %v and %s answers %v, want only the one it became", f.PID, found[from] != nil, f.Into, found[into] != nil)
				}
			}
		})
	}
}

// An album pinned to Home keeps its place there when the rename that folds
// it into the surviving edition retires its pid: the pin follows to the
// survivor. A person who pinned both ends with one pin, and a pin of the
// renamed artist itself follows it to the artist it merged into.
func TestAnArtistMergeMovesTheHomePinsOfWhatItFolded(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, by := foldLibrary(t,
		foldRelease{"shared", "Ash Vale", "Common Ground"}, foldRelease{"shared", "Birch Lane", "Common Ground"})
	gone, kept := by["Ash Vale"], by["Birch Lane"]
	goneAlbum, keptAlbum := apiPID(PrefixAlbum, gone.AlbumPID), apiPID(PrefixAlbum, kept.AlbumPID)
	goneArtist, keptArtist := apiPID(PrefixArtist, gone.ArtistPID), apiPID(PrefixArtist, kept.ArtistPID)
	other := apiPID(PrefixAlbum, "01JZX5N8QW3F4V9T2B7KDAAAAA")

	if _, err := svc.Identity.PutPrefs(ctx, admin, Prefs{Pinned: []string{goneAlbum, other, goneArtist, keptAlbum}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Editor.RenameEntity(ctx, "artist", goneArtist,
		map[string]string{"name": "Birch Lane"}, MetadataEditParams{}); err != nil {
		t.Fatal(err)
	}
	prefs, err := svc.Identity.Prefs(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{keptAlbum, other, keptArtist}; !slices.Equal(prefs.Pinned, want) {
		t.Fatalf("pins = %v, want %v", prefs.Pinned, want)
	}
	// The document still saves as it reads: no duplicate left to refuse it.
	if _, err := svc.Identity.PutPrefs(ctx, admin, prefs); err != nil {
		t.Fatalf("saving the moved pins: %v", err)
	}
}
