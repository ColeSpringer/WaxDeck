package service

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"
)

// An episode never downloaded has no file, so the M3U export leaves it out
// rather than writing an empty path line, and the tracks around it keep
// their order.
func TestM3UExportLeavesOutAnUnfetchedEpisode(t *testing.T) {
	t.Parallel()
	feed := &stubFeed{kind: model.SourceRSS, n: 1, prefix: "Unfetched"}
	ctx, svc, uc := newCatalogFixtureWith(t, catalogFixtureOptions{sources: []source.Provider{feed}, podcasts: true})
	sub, _, err := svc.Podcasts.Subscribe(ctx, uc, SubscribeRequest{URL: "https://feeds.example/unfetched", SourceType: "rss"})
	if err != nil {
		t.Fatal(err)
	}
	eps, _, err := svc.Podcasts.Episodes(ctx, uc, sub.Show.PID, EpisodesNewest, "", 10)
	if err != nil || len(eps) != 1 {
		t.Fatalf("episodes = %d (%v), want 1", len(eps), err)
	}
	tracks := fixtureItemPIDs(t, ctx, svc, uc)
	pl, err := svc.Playlists.CreatePlaylist(ctx, uc, PlaylistCreate{
		Name: "Mixed", Kind: "static", ItemPIDs: []string{tracks[0], eps[0].PID, tracks[1]},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := memberPIDs(t, ctx, svc, uc, pl.PID); len(got) != 3 {
		t.Fatalf("the listing shows %d members, want the episode among 3", len(got))
	}

	doc, err := svc.Playlists.ExportPlaylistM3U(ctx, uc, pl.PID)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(doc, "\n"), "\n")
	var paths []string
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			t.Fatalf("the export holds an empty line:\n%s", doc)
		}
		if !strings.HasPrefix(l, "#") {
			paths = append(paths, l)
		}
	}
	if strings.Contains(doc, "Unfetched 000") {
		t.Errorf("the export names the unfetched episode:\n%s", doc)
	}
	first, second := itemPath(t, ctx, svc, uc, tracks[0]), itemPath(t, ctx, svc, uc, tracks[1])
	if len(paths) != 2 || !strings.HasSuffix(paths[0], first) || !strings.HasSuffix(paths[1], second) {
		t.Errorf("paths = %q, want the two tracks in order (%s, %s)", paths, first, second)
	}
}

// itemPath is the file name an item's export line ends in.
func itemPath(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, pid string) string {
	t.Helper()
	it, err := svc.Grants.getVisibleItem(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Base(it.DisplayPath)
}

// A limited smart list spends its limit on what it shows, after the trash
// is left out, and its portable export carries every entry the listing
// does, in its order.
func TestALimitedSmartListExportsWhatItsListingShows(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	pl := smartPlaylist(t, ctx, svc, uc, "First three", "private", SmartRule{
		Root: allMusic(), Sorts: []RuleSort{{Field: "title"}}, Limit: 3,
	})
	before := memberPIDs(t, ctx, svc, uc, pl)
	if len(before) != 3 {
		t.Fatalf("the listing shows %d, want the limit of 3", len(before))
	}
	trashItems(t, ctx, svc, uc, before[0])
	shown := memberPIDs(t, ctx, svc, uc, pl)
	if len(shown) != 3 {
		t.Fatalf("after a trash the listing shows %d, want 3 again", len(shown))
	}

	_, refs, err := svc.Playlists.ExportPlaylistPortable(ctx, uc, pl)
	if err != nil {
		t.Fatal(err)
	}
	var want, got []string
	for _, pid := range shown {
		it, err := svc.Grants.getVisibleItem(ctx, uc, pid)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, it.Title)
	}
	for _, r := range refs {
		got = append(got, r.Title)
	}
	if !slices.Equal(got, want) {
		t.Errorf("exported %q, want the listing's %q", got, want)
	}
}
