package service

import (
	"cmp"
	"slices"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"

	"github.com/colespringer/waxdeck/fixtures"
)

// An item's artist is filed under one key: the stated sort spelling's
// when there is one, else the artist's, else a track's album artist's,
// folded the way titles are. A listing carries it, and read in its order
// the listing shelves artists as a library does.
func TestAListingCarriesTheKeyItsArtistsAreFiledUnder(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := spellingLibrary(t,
		spellingTrack("stripes", 1*time.Second, map[string]string{"TITLE": "One", "ARTIST": "The Stripes", "ALBUM": "Shelf"}),
		spellingTrack("zola", 2*time.Second, map[string]string{"TITLE": "Two", "ARTIST": "Émile Zola", "ALBUM": "Shelf"}),
		spellingTrack("zed", 3*time.Second, map[string]string{
			"TITLE": "Three", "ARTIST": "Zed", "ARTISTSORT": "Aardvark, Z", "ALBUM": "Shelf"}),
		spellingTrack("album", 4*time.Second, map[string]string{
			"TITLE": "Four", "ALBUMARTIST": "The Album Artist", "ALBUM": "Shelf"}),
		spellingTrack("beatles", 5*time.Second, map[string]string{
			"TITLE": "Five", "ARTIST": "The Beatles", "ARTISTSORT": "Beatles, Thé", "ALBUM": "Shelf"}),
	)
	want := map[string]struct{ key, spelling string }{
		"One":   {"stripes", ""},
		"Two":   {"emile zola", ""},
		"Three": {"aardvark, z", "Aardvark, Z"},
		"Four":  {"album artist", ""},
		"Five":  {"beatles, the", "Beatles, Thé"},
	}
	listed := spellingWalk(t, ctx, svc, admin, 50)
	if len(listed) != len(want) {
		t.Fatalf("listed %d items, want %d", len(listed), len(want))
	}
	for _, it := range listed {
		if w := want[it.Title]; it.ArtistSortKey != w.key || it.ArtistSort != w.spelling {
			t.Errorf("%q = artist key %q spelling %q; want %q and %q", it.Title, it.ArtistSortKey, it.ArtistSort, w.key, w.spelling)
		}
	}
	slices.SortFunc(listed, func(a, b ItemSummary) int { return cmp.Compare(a.ArtistSortKey, b.ArtistSortKey) })
	var titles []string
	for _, it := range listed {
		titles = append(titles, it.Title)
	}
	if want := []string{"Three", "Four", "Five", "Two", "One"}; !slices.Equal(titles, want) {
		t.Errorf("in artist key order the listing reads %q, want %q", titles, want)
	}
	for _, it := range listed {
		if it.Title != "Three" {
			continue
		}
		d, err := svc.Reads.Item(ctx, admin, it.PID)
		if err != nil {
			t.Fatal(err)
		}
		if d.ArtistSortKey != "aardvark, z" {
			t.Errorf("detail artist key = %q, want the summary's", d.ArtistSortKey)
		}
	}
}

// The key is the one the catalog stores, not a guess at it. A query of
// symbols alone is answered from the key beside each track's artist, so a
// stated spelling and an album artist reach their track exactly when the
// stored key was made from them.
func TestTheArtistKeyIsTheOneTheCatalogStores(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := spellingLibrary(t,
		spellingTrack("spelled", 1*time.Second, map[string]string{
			"TITLE": "Spelled", "ARTIST": "Quiet One", "ARTISTSORT": "!!!", "ALBUM": "Symbols"}),
		spellingTrack("album", 2*time.Second, map[string]string{
			"TITLE": "Albumed", "ALBUMARTIST": "###", "ALBUM": "Symbols"}),
	)
	keys := map[string]string{"Spelled": "!!!", "Albumed": "###"}
	for _, it := range spellingWalk(t, ctx, svc, admin, 50) {
		if it.ArtistSortKey != keys[it.Title] {
			t.Errorf("%q carries artist key %q, want %q", it.Title, it.ArtistSortKey, keys[it.Title])
		}
	}
	for title, key := range keys {
		res, err := svc.Reads.Search(ctx, admin, key, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Tracks) != 1 || res.Tracks[0].Title != title {
			t.Errorf("searching for the key %q finds %+v, want the one track %q", key, res.Tracks, title)
		}
	}
}

// A book's artist key is its author's, and a list the catalog orders by
// author comes back in that key's order.
func TestABooksArtistKeyFollowsTheCatalogsAuthorOrder(t *testing.T) {
	t.Parallel()
	ctx, svc, _, _, books := spellingLibraryWithBooks(t)
	book := func(name, title, author, spelling string, d time.Duration) fixtures.Spec {
		tags := map[string]string{"TITLE": title, "ARTIST": author, "ALBUMARTIST": author, "ALBUM": title, "TRACKNUMBER": "1"}
		if spelling != "" {
			tags["ARTISTSORT"] = spelling
		}
		return spellingTrack(name, d, tags)
	}
	if _, err := fixtures.Generate(books,
		book("one", "Bk One", "The Quiet Writer", "", 1*time.Second),
		book("two", "Bk Two", "Émile Zola", "", 2*time.Second),
		book("three", "Bk Three", "Ann Author", "Author, Ann", 3*time.Second),
		book("four", "Bk Four", "Zed Zimmer", "", 4*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	spellingScan(t, ctx, svc)
	views, err := svc.lib.Query(ctx, visibleItems().
		Where("kind", query.OpIs, string(model.KindBook)).OrderBy("author_sort", false).Build(), "")
	if err != nil {
		t.Fatal(err)
	}
	var titles, keys []string
	for _, v := range views {
		s := summary(v, nil)
		titles, keys = append(titles, s.Title), append(keys, s.ArtistSortKey)
	}
	if want := []string{"Bk Three", "Bk Two", "Bk One", "Bk Four"}; !slices.Equal(titles, want) {
		t.Fatalf("the catalog's author order is %q, want %q", titles, want)
	}
	if want := []string{"author, ann", "emile zola", "quiet writer", "zed zimmer"}; !slices.Equal(keys, want) {
		t.Errorf("in that order the books carry artist keys %q, want %q", keys, want)
	}
}

// A track that states no album artist carries none, though the catalog
// answers its own artist's pid for it, and neither does a book.
func TestASummaryCarriesOnlyAStatedAlbumArtist(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := spellingLibrary(t,
		spellingTrack("bare", 1*time.Second, map[string]string{"TITLE": "Bare", "ARTIST": "Ann Rivers", "ALBUM": "Shelf"}),
		spellingTrack("stated", 2*time.Second, map[string]string{
			"TITLE": "Stated", "ARTIST": "Bo Lane", "ALBUMARTIST": "Ann Rivers", "ALBUM": "Shelf"}),
	)
	for title, want := range map[string]string{"Bare": "", "Stated": "Ann Rivers"} {
		views, err := svc.lib.Query(ctx, query.New(query.EntityItems).Where("title", query.OpIs, title).Build(), "")
		if err != nil || len(views) != 1 {
			t.Fatalf("%s: views = %v, err %v", title, views, err)
		}
		v := views[0]
		if v.AlbumArtistPID == "" {
			t.Fatalf("%s: the catalog answers no album artist, so nothing is told apart here", title)
		}
		pid := ""
		if want != "" {
			pid = apiPID(PrefixArtist, v.AlbumArtistPID)
		}
		if s := summary(v, nil); s.AlbumArtist != want || s.AlbumArtistPID != pid {
			t.Errorf("%s states album artist %q (%s), want %q (%s)", title, s.AlbumArtist, s.AlbumArtistPID, want, pid)
		}
	}
	book := &model.ItemView{Kind: model.KindBook, Artist: "Ann Author", AlbumArtist: "Ann Author", AlbumArtistPID: "x"}
	if s := summary(book, nil); s.AlbumArtist != "" || s.AlbumArtistPID != "" {
		t.Errorf("a book states album artist %q (%s), want none", s.AlbumArtist, s.AlbumArtistPID)
	}
}

// Two files that spell one artist two ways share the artist, and the key
// that says so. A guest's credit has a key of its own.
func TestASummarysArtistKeyIsTheArtistsNotTheSpellings(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := spellingLibrary(t,
		spellingTrack("plain", 1*time.Second, map[string]string{"TITLE": "Plain", "ARTIST": "Beyonce", "ALBUM": "Plain"}),
		spellingTrack("accent", 2*time.Second, map[string]string{"TITLE": "Accent", "ARTIST": "Beyoncé", "ALBUM": "Accent"}),
		spellingTrack("guest", 3*time.Second, map[string]string{"TITLE": "Guest", "ARTIST": "Beyoncé feat. Jay-Z", "ALBUM": "Guest"}),
	)
	got := map[string]ItemSummary{}
	for _, title := range []string{"Plain", "Accent", "Guest"} {
		views, err := svc.lib.Query(ctx, query.New(query.EntityItems).Where("title", query.OpIs, title).Build(), "")
		if err != nil || len(views) != 1 {
			t.Fatalf("%s: views = %v, err %v", title, views, err)
		}
		got[title] = summary(views[0], nil)
	}
	plain, accent, guest := got["Plain"], got["Accent"], got["Guest"]
	if plain.ArtistPID == "" || accent.ArtistPID != plain.ArtistPID || guest.ArtistPID != plain.ArtistPID {
		t.Fatalf("artists %s, %s and %s, want one behind all three", plain.ArtistPID, accent.ArtistPID, guest.ArtistPID)
	}
	if plain.ArtistKey == "" || accent.ArtistKey != plain.ArtistKey || guest.ArtistKey == plain.ArtistKey {
		t.Errorf("keys %q, %q and %q, want the first two alike and the guest's its own", plain.ArtistKey, accent.ArtistKey, guest.ArtistKey)
	}
	album, err := svc.Reads.Album(ctx, admin, guest.AlbumPID)
	if err != nil {
		t.Fatal(err)
	}
	if album.ArtistKey == "" || album.ArtistKey != plain.ArtistKey {
		t.Errorf("the guest's album is by %q with the key %q, want %q", album.Artist, album.ArtistKey, plain.ArtistKey)
	}
	book := &model.ItemView{Kind: model.KindBook, Artist: "Ann Author", AlbumArtist: "Ann Author"}
	if s := summary(book, nil); s.ArtistKey != "" || s.AlbumArtistKey != "" {
		t.Errorf("a book carries the keys %q and %q, want none", s.ArtistKey, s.AlbumArtistKey)
	}
}

// A merge leaves each track's credit as its file spells it, so the album
// answers the names the merge kept beside the survivor's own.
func TestAnAlbumAnswersItsArtistsOtherNames(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := spellingLibrary(t,
		spellingTrack("one", 1*time.Second, map[string]string{"TITLE": "One", "ARTIST": "Beatles", "ALBUM": "First"}),
		spellingTrack("two", 2*time.Second, map[string]string{"TITLE": "Two", "ARTIST": "The Beatles", "ALBUM": "Second"}),
	)
	row := func(title string) ItemSummary {
		t.Helper()
		views, err := svc.lib.Query(ctx, query.New(query.EntityItems).Where("title", query.OpIs, title).Build(), "")
		if err != nil || len(views) != 1 {
			t.Fatalf("%s: views = %v, err %v", title, views, err)
		}
		return summary(views[0], nil)
	}
	one, two := row("One"), row("Two")
	album := func() AlbumDetail {
		t.Helper()
		d, err := svc.Reads.Album(ctx, admin, one.AlbumPID)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := album(); d.ArtistKey != one.ArtistKey || len(d.ArtistAliasKeys) != 0 {
		t.Fatalf("before the merge the album's artist has the keys %q and %q, want %q alone", d.ArtistKey, d.ArtistAliasKeys, one.ArtistKey)
	}
	if _, err := svc.Health.MergeDuplicates(ctx, admin, "artist", two.ArtistPID, []string{one.ArtistPID}); err != nil {
		t.Fatal(err)
	}
	one = row("One")
	d := album()
	if one.Artist != "Beatles" || d.Artist != "The Beatles" || one.ArtistPID != d.ArtistPID {
		t.Fatalf("after the merge %q (%s) is on an album by %q (%s)", one.Artist, one.ArtistPID, d.Artist, d.ArtistPID)
	}
	if d.ArtistKey == one.ArtistKey || !slices.Contains(d.ArtistAliasKeys, one.ArtistKey) {
		t.Errorf("the album's artist has the keys %q and %q, want %q among the others", d.ArtistKey, d.ArtistAliasKeys, one.ArtistKey)
	}
}
