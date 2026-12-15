package service

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxbin/model"
)

// A grant reaches an item through the library its primary file sits in.
// A reader granted only the library holding a copy of a track finds it
// in no facet count, no listing and no search; a reader granted the
// primary's library finds it in all three.
func TestAGrantReachesAnItemByItsPlacement(t *testing.T) {
	t.Parallel()
	var dir string
	ctx, svc, uc := newCatalogFixtureWith(t, catalogFixtureOptions{extra: func(_ *testing.T, libDir string) { dir = libDir }})
	copies := t.TempDir()
	amber, err := os.ReadFile(filepath.Join(dir, "amber.flac"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copies, "amber.flac"), amber, 0o644); err != nil {
		t.Fatal(err)
	}
	lib, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "copies", Path: copies, Media: "music"})
	if err != nil {
		t.Fatalf("adding the library of copies: %v", err)
	}
	held := strings.TrimPrefix(lib.PID, PrefixLibrary+"-")
	track := pidsTitled(t, ctx, svc, uc)["Amber Waves"][0]
	_, bare, _ := parseAPIPID(track)
	waitFor(t, func() bool {
		files, err := svc.lib.ItemFiles(ctx, bare)
		return err == nil && slices.ContainsFunc(files, func(f model.ItemFileRef) bool { return string(f.LibraryPID) == held })
	}, "the copy scanned in as an alternate of Amber Waves")
	it, err := svc.lib.Get(ctx, bare)
	if err != nil {
		t.Fatal(err)
	}

	reader := func(lib string) *UserCtx {
		return &UserCtx{ID: uc.ID, CatalogPID: uc.CatalogPID, Libraries: map[string]bool{lib: true}}
	}
	tracks := func(who *UserCtx) int {
		t.Helper()
		page, err := svc.Reads.Facets(ctx, who, FacetQuery{Dimension: "kind", Order: FacetSortLabel})
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range page.Buckets {
			if b.Key == string(model.KindTrack) {
				return b.Count
			}
		}
		return 0
	}
	searched := func(who *UserCtx) []SearchHit {
		t.Helper()
		res, err := svc.Reads.Search(ctx, who, "Amber Waves", 10)
		if err != nil {
			t.Fatal(err)
		}
		return res.Tracks
	}

	copyOnly := reader(held)
	if n := tracks(copyOnly); n != 0 {
		t.Errorf("a reader granted only the copy's library counts %d tracks, want 0", n)
	}
	if listed := pidsTitled(t, ctx, svc, copyOnly); len(listed) != 0 {
		t.Errorf("a reader granted only the copy's library lists %v, want nothing", listed)
	}
	if hits := searched(copyOnly); len(hits) != 0 {
		t.Errorf("a reader granted only the copy's library finds %+v, want nothing", hits)
	}

	placed := reader(string(it.LibraryPID))
	if n := tracks(placed); n != 4 {
		t.Errorf("a reader granted the primary's library counts %d tracks, want 4", n)
	}
	if listed := pidsTitled(t, ctx, svc, placed); len(listed["Amber Waves"]) != 1 {
		t.Errorf("a reader granted the primary's library lists %v, want Amber Waves", listed)
	}
	if hits := searched(placed); !slices.ContainsFunc(hits, func(h SearchHit) bool { return h.PID == track }) {
		t.Errorf("a reader granted the primary's library finds %+v, want Amber Waves", hits)
	}
}
