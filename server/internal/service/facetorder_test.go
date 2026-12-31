package service

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/fixtures"
)

// datedAlbum is a song of an album by an artist, with the year it came out.
func datedAlbum(title, artist, album, year string) map[string]string {
	tags := map[string]string{"TITLE": title, "ARTIST": artist, "ALBUMARTIST": artist, "ALBUM": album}
	if year != "" {
		tags["DATE"] = year
	}
	return tags
}

// facetWalk reads a dimension a bucket at a time, as the catalog stands.
func (r heldRig) facetWalk(t *testing.T, q FacetQuery) []FacetBucket {
	t.Helper()
	feedCaughtUp(t, r.ctx, r.svc)
	var out []FacetBucket
	q.Limit = 1
	for q.Cursor = ""; ; {
		page, err := r.svc.Reads.Facets(r.ctx, r.uc, q)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, page.Buckets...)
		if page.Next == "" {
			return out
		}
		if len(out) > 50 {
			t.Fatal("paging never reached the last page")
		}
		q.Cursor = page.Next
	}
}

func bucketLabels(buckets []FacetBucket) []string {
	out := make([]string, len(buckets))
	for i, b := range buckets {
		out[i] = b.Label
	}
	return out
}

// openDatedShelf is a library of dated albums, one with no year and a song on
// no album.
func openDatedShelf(t *testing.T) heldRig {
	t.Helper()
	r := openHeldRig(t, nil)
	for name, tags := range map[string]map[string]string{
		"a": datedAlbum("A", "Band", "Zebra", "1997"),
		"b": datedAlbum("B", "Band", "Mirror", "2020"),
		"c": datedAlbum("C", "Other", "Éclair", "2020"),
		"d": datedAlbum("D", "Band", "Undated", ""),
		"e": {"TITLE": "E", "ARTIST": "Band", "DATE": "2024"},
	} {
		r.put(t, filepath.Join(r.main, name), name, tags)
	}
	r.scan(t, false)
	return r
}

func TestFacetReleasedOrderPagesAlbumsByYear(t *testing.T) {
	t.Parallel()
	r := openDatedShelf(t)
	got := r.facetWalk(t, FacetQuery{Dimension: "album", Order: FacetSortReleased})
	if want := []string{"Éclair", "Mirror", "Zebra", "Undated"}; len(got) != 5 || !got[4].Unknown || !slices.Equal(bucketLabels(got[:4]), want) {
		t.Fatalf("by year, a bucket a page: %+v; want %v and the songs on no album last", got, want)
	}
	if got[0].Year != 2020 || got[2].Year != 1997 || got[3].Year != 0 || got[4].Year != 0 {
		t.Errorf("the buckets carry the years %d, %d, %d, %d", got[0].Year, got[2].Year, got[3].Year, got[4].Year)
	}

	first, err := r.svc.Reads.Facets(r.ctx, r.uc, FacetQuery{Dimension: "album", Order: FacetSortReleased, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	for why, q := range map[string]FacetQuery{
		"its cursor under A to Z": {Dimension: "album", Order: FacetSortLabel, Cursor: first.Next, Limit: 1},
		"a letter to start at":    {Dimension: "album", Order: FacetSortReleased, StartsAt: "m", Limit: 1},
	} {
		if _, err := r.svc.Reads.Facets(r.ctx, r.uc, q); KindOf(err) != KindInvalid {
			t.Errorf("%s answered %v, want invalid-request", why, err)
		}
	}
}

func TestFacetReleasedOrderPutsYearsNewestFirst(t *testing.T) {
	t.Parallel()
	r := openDatedShelf(t)
	got := r.facetWalk(t, FacetQuery{Dimension: "year", Order: FacetSortReleased})
	if want := []string{"2024", "2020", "1997"}; len(got) != 4 || !got[3].Unknown || !slices.Equal(bucketLabels(got[:3]), want) {
		t.Fatalf("years, a bucket a page: %+v; want %v and those of no year last", got, want)
	}
}

func TestArtistAlbumsComeNewestReleaseFirst(t *testing.T) {
	t.Parallel()
	r := openDatedShelf(t)
	band := artistBucketKey(bucketPID(t, r.ctx, r.svc, r.uc, "artist", "Band"))
	got := r.facetWalk(t, FacetQuery{Dimension: "album", Order: FacetSortReleased, Facet: "artist", FacetKey: band})
	if want := []string{"Mirror", "Zebra", "Undated"}; len(got) != 4 || !slices.Equal(bucketLabels(got[:3]), want) {
		t.Fatalf("the artist's albums: %+v; want %v", got, want)
	}
}

// An album is as new as its own arrival: one that gains a song stays put.
func TestFacetAddedOrderLeadsWithTheNewestAlbum(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	for _, album := range []string{"Second of three", "A third", "First"} {
		r.put(t, filepath.Join(r.main, album), album, datedAlbum(album, "Band", album, "1990"))
		r.scan(t, false)
		time.Sleep(2 * time.Millisecond) // a pid holds the time to the millisecond
	}
	r.put(t, filepath.Join(r.main, "A third"), "later", datedAlbum("Later", "Band", "A third", "1990"))
	r.scan(t, false)
	got := bucketLabels(r.facetWalk(t, FacetQuery{Dimension: "album", Order: FacetSortAdded}))
	if want := []string{"First", "A third", "Second of three"}; !slices.Equal(got, want) {
		t.Fatalf("by arrival, a bucket a page: %v, want %v", got, want)
	}
}

func TestFacetSortRefusedOutsideItsDimension(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newShelfFixture(t)
	for _, q := range []FacetQuery{
		{Dimension: "genre", Order: FacetSortAdded}, {Dimension: "genre", Order: FacetSortReleased},
		{Dimension: "year", Order: FacetSortAdded}, {Dimension: "tag.MOOD", Order: FacetSortReleased},
	} {
		if _, err := svc.Reads.Facets(ctx, uc, q); KindOf(err) != KindInvalid {
			t.Errorf("%s in the %s order answered %v, want invalid-request", q.Dimension, q.Order, err)
		}
	}
	// The whole library and a scope are asked the same way.
	if _, err := svc.Reads.Facets(ctx, uc, FacetQuery{Dimension: "artist", Order: FacetSortReleased, Facet: "kind", FacetKey: "track"}); KindOf(err) != KindInvalid {
		t.Errorf("a scoped enumeration answered %v, want invalid-request", err)
	}
}

// Every order of the albums is kept from one read of the catalog, so
// choosing another costs no second one.
func TestEveryOrderOfTheAlbumsIsKept(t *testing.T) {
	t.Parallel()
	r := openDatedShelf(t)
	r.facetWalk(t, FacetQuery{Dimension: "album", Order: FacetSortLabel})
	r.svc.Reads.facets.mu.Lock()
	defer r.svc.Reads.facets.mu.Unlock()
	for _, order := range []FacetSort{FacetSortCount, FacetSortLabel, FacetSortReleased, FacetSortAdded} {
		if _, ok := r.svc.Reads.facets.byDimension[facetCacheKey{dimension: "album", sort: order}]; !ok {
			t.Errorf("the %s order was not kept", order)
		}
	}
}

// An album bucket says who the album is by, as the album's own page heads it,
// and follows the artist.
func TestAnAlbumBucketNamesItsArtist(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	r.put(t, filepath.Join(r.main, "one"), "one", datedAlbum("One", "Band", "Greatest Hits", "1990"))
	r.put(t, filepath.Join(r.main, "two"), "two", datedAlbum("Two", "Singer", "Greatest Hits", "2001"))
	guest := datedAlbum("Guest", "Someone", "Hosted", "2002")
	guest["ALBUMARTIST"] = "Band"
	r.put(t, filepath.Join(r.main, "three"), "three", guest)
	r.scan(t, false)
	check := func(when string, want ...string) {
		t.Helper()
		var got []string
		for _, b := range r.facetWalk(t, FacetQuery{Dimension: "album", Order: FacetSortReleased}) {
			got = append(got, b.Label+" by "+b.Artist)
			d, err := r.svc.Reads.Album(r.ctx, r.uc, b.EntityPID)
			if err != nil || d.Artist != b.Artist || d.Year != b.Year {
				t.Errorf("%s: the bucket says %q of %d, the album's page %q of %d (%v)", when, b.Artist, b.Year, d.Artist, d.Year, err)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", when, got, want)
		}
	}
	check("as scanned", "Hosted by Band", "Greatest Hits by Singer", "Greatest Hits by Band")

	artist := func(name string) model.PID {
		return model.PID(artistBucketKey(bucketPID(t, r.ctx, r.svc, r.uc, "album-artist", name)))
	}
	if _, err := r.svc.lib.RenameEntity(r.ctx, model.MergeArtist, artist("Band"), map[string]string{"name": "The Band"}, waxbin.RenameOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	check("the artist renamed", "Hosted by The Band", "Greatest Hits by Singer", "Greatest Hits by The Band")
	if _, err := r.svc.lib.Merge(r.ctx, model.MergeArtist, artist("The Band"), artist("Singer")); err != nil {
		t.Fatal(err)
	}
	check("the artists merged", "Hosted by The Band", "Greatest Hits by The Band", "Greatest Hits by The Band")
}

// The books read as a shelf, by author and then by title, those that name no
// author last, whatever the page's size.
func TestBooksByAuthorPageInOrder(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, music, books := spellingLibraryWithBooks(t)
	specs := []fixtures.Spec{}
	for i, b := range [][3]string{
		{"The Gamma", "Clark", ""}, {"Beta", "Clark", ""}, {"Zeta", "Douglas Adams", "Adams, Douglas"},
		{"Orphan", "", ""}, {"Alpha", "Adams, Douglas", ""}, {"Another orphan", "", ""}, {"Mid", "Émile Zola", ""},
	} {
		tags := map[string]string{"TITLE": b[0], "ALBUM": b[0]}
		if b[1] != "" {
			tags["ARTIST"], tags["ALBUMARTIST"] = b[1], b[1]
		}
		if b[2] != "" {
			tags["ARTISTSORT"] = b[2]
		}
		specs = append(specs, spellingTrack(b[0], time.Duration(i+1)*time.Second, tags))
	}
	if _, err := fixtures.Generate(books, specs...); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Generate(music, spellingTrack("song", time.Second, map[string]string{"TITLE": "Song", "ARTIST": "Clark", "ALBUM": "Record"})); err != nil {
		t.Fatal(err)
	}
	spellingScan(t, ctx, svc)
	want := []string{"Alpha", "Zeta", "Beta", "The Gamma", "Mid", "Another orphan", "Orphan"}
	walk := func(ctx context.Context, who *UserCtx, filter ItemFilter, limit int) []string {
		t.Helper()
		var got []string
		for cursor := ""; ; {
			page, err := svc.Reads.Browse(ctx, who, "by-author", filter, 0, cursor, limit)
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range page.Items {
				got = append(got, it.Title)
			}
			if page.Next == "" || len(got) > 20 {
				return got
			}
			cursor = page.Next
		}
	}
	for _, limit := range []int{1, 2, 3, 5, 7, 50} {
		if got := walk(ctx, uc, ItemFilter{MediaType: "audiobook"}, limit); !slices.Equal(got, want) {
			t.Errorf("%d a page: %q, want %q", limit, got, want)
		}
	}
	if got := walk(ctx, uc, ItemFilter{}, 3); !slices.Equal(got, want) {
		t.Errorf("with no medium named: %q, want the books alone", got)
	}
	clark := artistBucketKey(bucketPID(t, ctx, svc, uc, "author", "Clark"))
	if got := walk(ctx, uc, ItemFilter{Facet: "author", FacetKey: clark}, 1); !slices.Equal(got, []string{"Beta", "The Gamma"}) {
		t.Errorf("one author's: %q", got)
	}

	page, err := svc.Reads.Browse(ctx, uc, "by-author", ItemFilter{MediaType: "audiobook"}, 0, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	for why, ask := range map[string]func() error{
		"music by author": func() error {
			_, err := svc.Reads.Browse(ctx, uc, "by-author", ItemFilter{MediaType: "music"}, 0, "", 2)
			return err
		},
		"the tracks by author": func() error {
			_, err := svc.Reads.Browse(ctx, uc, "by-author", ItemFilter{Facet: "kind", FacetKey: "track"}, 0, "", 2)
			return err
		},
		"its cursor on another list": func() error {
			_, err := svc.Reads.Browse(ctx, uc, "alphabetical", ItemFilter{MediaType: "audiobook"}, 0, page.Next, 2)
			return err
		},
	} {
		if err := ask(); KindOf(err) != KindInvalid {
			t.Errorf("%s answered %v, want invalid-request", why, err)
		}
	}

	// A caller who holds only the music reads no book.
	restricted := *uc
	restricted.Admin, restricted.AllLibraries = false, false
	song, err := svc.Reads.Items(ctx, uc, ItemFilter{MediaType: "music"}, "", 1)
	if err != nil || len(song.Items) != 1 {
		t.Fatalf("the one song: %+v, %v", song, err)
	}
	_, pid, _ := parseAPIPID(song.Items[0].PID)
	view, err := svc.lib.Get(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	restricted.Libraries = map[string]bool{string(view.LibraryPID): true}
	if got := walk(ctx, &restricted, ItemFilter{MediaType: "audiobook"}, 3); len(got) != 0 {
		t.Errorf("without the books' library: %q", got)
	}
}

// Read from its oldest end a show keeps its undated episodes last, and a page
// of the one order is no place in the other.
func TestEpisodesOldestFirstPages(t *testing.T) {
	t.Parallel()
	day := func(d int) time.Time { return time.Date(2026, 1, d, 6, 0, 0, 0, time.UTC) }
	f := openListed(t, []listedVideo{
		{"newest", day(20), ""}, {"middle", day(10), ""}, {"undated, first", time.Time{}, ""}, {"undated, second", time.Time{}, ""}, {"oldest", day(1), ""},
	})
	for order, want := range map[EpisodeOrder][]string{
		EpisodesOldest: {"oldest", "middle", "newest", "undated, first", "undated, second"},
		EpisodesNewest: {"newest", "middle", "oldest", "undated, first", "undated, second"},
	} {
		for _, limit := range []int{1, 2, 50} {
			var got []string
			for cursor := ""; ; {
				eps, next, err := f.svc.Podcasts.Episodes(f.ctx, f.uc, f.show, order, cursor, limit)
				if err != nil {
					t.Fatal(err)
				}
				for _, ep := range eps {
					got = append(got, ep.Title)
				}
				if next == "" || len(got) > 10 {
					break
				}
				cursor = next
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s, %d a page: %v, want %v", order, limit, got, want)
			}
		}
	}
	_, next, err := f.svc.Podcasts.Episodes(f.ctx, f.uc, f.show, EpisodesNewest, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.Podcasts.Episodes(f.ctx, f.uc, f.show, EpisodesOldest, next, 2); KindOf(err) != KindInvalid {
		t.Errorf("a cursor of the one order under the other answered %v, want invalid-request", err)
	}
}

// The order an account reads a show in is kept with its follow.
func TestAShowsEpisodeOrderIsKeptWithTheFollow(t *testing.T) {
	t.Parallel()
	f := openListed(t, []listedVideo{{"one", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), ""}})
	if d, err := f.svc.Podcasts.DetailFor(f.ctx, f.uc, f.show); err != nil || d.Settings == nil || d.Settings.EpisodeOrder != "" {
		t.Fatalf("a new follow reads %+v (%v), want no order", d.Settings, err)
	}
	if _, err := f.svc.Podcasts.PutSubscriptionSettings(f.ctx, f.uc, f.show, SubscriptionSettings{Folder: "Serials", EpisodeOrder: EpisodesOldest}); err != nil {
		t.Fatal(err)
	}
	d, err := f.svc.Podcasts.DetailFor(f.ctx, f.uc, f.show)
	if err != nil || d.Settings == nil || d.Settings.EpisodeOrder != EpisodesOldest || d.Settings.Folder != "Serials" {
		t.Fatalf("the follow reads %+v (%v)", d.Settings, err)
	}
	if _, err := f.svc.Podcasts.PutSubscriptionSettings(f.ctx, f.uc, f.show, SubscriptionSettings{EpisodeOrder: "sideways"}); KindOf(err) != KindInvalid {
		t.Errorf("an unknown order answered %v, want invalid-request", err)
	}
}
