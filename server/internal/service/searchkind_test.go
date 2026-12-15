package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
)

// kindsLibrary holds a musician with two tracks (Alder Ames), an author
// with two books (Bertha Quill), and a person with one of each (Cora
// Both), tracks in the music root and books in the audiobook root. It
// returns the books library's bare pid for grant tests.
func kindsLibrary(t *testing.T) (context.Context, *Library, *UserCtx, string) {
	t.Helper()
	ctx, svc, admin, music, books := spellingLibraryWithBooks(t)
	track := func(name, title, artist string, d time.Duration) fixtures.Spec {
		return spellingTrack(name, d, map[string]string{
			"TITLE": title, "ARTIST": artist, "ALBUMARTIST": artist, "ALBUM": title + " LP"})
	}
	book := func(name, title, author string, d time.Duration) fixtures.Spec {
		return spellingTrack(name, d, map[string]string{
			"TITLE": title, "ARTIST": author, "ALBUMARTIST": author, "ALBUM": title, "TRACKNUMBER": "1"})
	}
	if _, err := fixtures.Generate(music,
		track("anvil", "Anvil Song", "Alder Ames", 1*time.Second),
		track("bellows", "Bellows", "Alder Ames", 2*time.Second),
		track("chorus", "Chorale", "Cora Both", 3*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.Generate(books,
		book("tome", "Long Tome", "Bertha Quill", 1*time.Second),
		book("saga", "Short Saga", "Bertha Quill", 2*time.Second),
		book("memoir", "Memoir", "Cora Both", 3*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	spellingScan(t, ctx, svc)
	libs, err := svc.Roots.Libraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range libs {
		if lib.Name == "books" {
			return ctx, svc, admin, strings.TrimPrefix(lib.PID, PrefixLibrary+"-")
		}
	}
	t.Fatalf("no books library in %+v", libs)
	return nil, nil, nil, ""
}

func hitTitles(hits []SearchHit) []string {
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.Title)
	}
	return out
}

// Search's artists are people credited on music and its authors people
// credited on books: an author with no tracks is not an artist, a
// musician with no books is not an author, and one with both is both.
func TestSearchKeepsArtistsAndAuthorsApart(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _ := kindsLibrary(t)
	for _, c := range []struct {
		query            string
		artists, authors []string
	}{
		{"Bertha", nil, []string{"Bertha Quill"}},
		{"Alder", []string{"Alder Ames"}, nil},
		{"Cora", []string{"Cora Both"}, []string{"Cora Both"}},
	} {
		res, err := svc.Reads.Search(ctx, admin, c.query, 10)
		if err != nil {
			t.Fatal(err)
		}
		if got := hitTitles(res.Artists); strings.Join(got, "|") != strings.Join(c.artists, "|") {
			t.Errorf("%q: artists = %v, want %v", c.query, got, c.artists)
		}
		if got := hitTitles(res.Authors); strings.Join(got, "|") != strings.Join(c.authors, "|") {
			t.Errorf("%q: authors = %v, want %v", c.query, got, c.authors)
		}
		for _, h := range res.Authors {
			if h.Kind != "author" || !strings.HasPrefix(h.PID, PrefixArtist+"-") || h.Exact {
				t.Errorf("%q: author hit %+v, want kind author on an artist pid", c.query, h)
			}
		}
		for _, h := range res.Artists {
			if h.Kind != "artist" {
				t.Errorf("%q: artist hit %+v, want kind artist", c.query, h)
			}
		}
	}
	// A whole name is the exact author, as it is the exact artist.
	res, err := svc.Reads.Search(ctx, admin, "Bertha Quill", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Authors) != 1 || !res.Authors[0].Exact {
		t.Errorf("authors for the whole name = %+v, want Bertha Quill marked exact", res.Authors)
	}
}

// A caller granted only the books sees Cora Both as an author and not as
// an artist: her track is outside the grant.
func TestSearchAuthorsFollowTheGrant(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, booksLib := kindsLibrary(t)
	reader := &UserCtx{ID: admin.ID, CatalogPID: admin.CatalogPID, Libraries: map[string]bool{booksLib: true}}
	res, err := svc.Reads.Search(ctx, reader, "Cora", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := hitTitles(res.Artists); len(got) != 0 {
		t.Errorf("artists = %v, want none", got)
	}
	if got := hitTitles(res.Authors); strings.Join(got, "|") != "Cora Both" {
		t.Errorf("authors = %v, want [Cora Both]", got)
	}
}

// kindsItem finds one of the library's items by its title.
func kindsItem(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, title string) ItemSummary {
	t.Helper()
	page, err := svc.Reads.Items(ctx, uc, ItemFilter{}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range page.Items {
		if it.Title == title {
			return it
		}
	}
	t.Fatalf("no item titled %q", title)
	return ItemSummary{}
}

// A tag rule that denies a person's track and allows their book leaves
// them an author and not an artist. The catalog's search does not read
// tag rules, so only the track gate keeps them out of Artists.
func TestSearchArtistsFollowTagRules(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _ := kindsLibrary(t)
	chorale := kindsItem(t, ctx, svc, admin, "Chorale")
	if _, err := svc.Editor.SetItemTag(ctx, admin, chorale.PID, "MOOD", []string{"loud"}, MetadataEditParams{}); err != nil {
		t.Fatal(err)
	}
	settleCatalogFeed(t, svc)
	reader := &UserCtx{
		ID: admin.ID, CatalogPID: admin.CatalogPID, AllLibraries: true, Explicit: true,
		TagDeny: []TagRule{{Key: "MOOD", Value: "loud"}},
	}
	res, err := svc.Reads.Search(ctx, reader, "Cora", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := hitTitles(res.Artists); len(got) != 0 {
		t.Errorf("artists = %v, want none: the track is denied", got)
	}
	if got := hitTitles(res.Authors); strings.Join(got, "|") != "Cora Both" {
		t.Errorf("authors = %v, want [Cora Both]", got)
	}
}

// creditsLibrary holds a duet whose credit features a second artist and
// names a producer, a track whose album artist performs none of it, a
// co-authored and narrated book in a series, and a
// second narrated book in another series. It returns the music and the
// books libraries' bare pids.
func creditsLibrary(t *testing.T) (context.Context, *Library, *UserCtx, string, string) {
	t.Helper()
	ctx, svc, admin, music, books := spellingLibraryWithBooks(t)
	if _, err := fixtures.Generate(music, spellingTrack("duet", time.Second, map[string]string{
		"TITLE": "Duet", "ARTIST": "Eli Echo feat. Fea Turing", "ALBUMARTIST": "Eli Echo", "ALBUM": "Echoes"}),
		spellingTrack("overture", 2*time.Second, map[string]string{
			"TITLE": "Overture", "ARTIST": "Ola Strings", "ALBUMARTIST": "Varied Hands", "ALBUM": "Collected"}),
	); err != nil {
		t.Fatal(err)
	}
	book := func(name, title, author string) fixtures.Spec {
		return spellingTrack(name, time.Second, map[string]string{
			"TITLE": title, "ARTIST": author, "ALBUMARTIST": author, "ALBUM": title, "TRACKNUMBER": "1"})
	}
	if _, err := fixtures.Generate(books, book("tome", "Long Tome", "Bertha Quill"), book("memoir", "Memoir", "Cora Both")); err != nil {
		t.Fatal(err)
	}
	spellingScan(t, ctx, svc)
	edit := func(title string, fields map[string]string) {
		t.Helper()
		if _, err := svc.Editor.EditItemMetadata(ctx, admin, kindsItem(t, ctx, svc, admin, title).PID, fields, MetadataEditParams{}); err != nil {
			t.Fatalf("editing %s: %v", title, err)
		}
	}
	edit("Long Tome", map[string]string{"author": "Bertha Quill; Dana Second", "narrator": "Nora Voice", "series": "Quill Cycle"})
	edit("Memoir", map[string]string{"narrator": "Nils Reader", "series": "Both Ways"})
	if _, err := svc.Editor.SetItemCredits(ctx, admin, kindsItem(t, ctx, svc, admin, "Duet").PID, "producer", []string{"Pia Producer"}, MetadataEditParams{}); err != nil {
		t.Fatal(err)
	}
	settleCatalogFeed(t, svc)
	libs, err := svc.Roots.Libraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pids := map[string]string{}
	for _, lib := range libs {
		pids[lib.Name] = strings.TrimPrefix(lib.PID, PrefixLibrary+"-")
	}
	return ctx, svc, admin, pids["lib"], pids["books"]
}

// searchGroups runs one search and names the hits of each group.
func searchGroups(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, q string) map[string][]SearchHit {
	t.Helper()
	res, err := svc.Reads.Search(ctx, uc, q, 10)
	if err != nil {
		t.Fatalf("searching %q: %v", q, err)
	}
	return map[string][]SearchHit{
		"artists": res.Artists, "authors": res.Authors, "narrators": res.Narrators, "series": res.Series,
		"albums": res.Albums, "tracks": res.Tracks, "books": res.Books, "podcasts": res.Podcasts, "episodes": res.Episodes,
	}
}

// Search finds every person a book or a track credits: each author of a
// co-authored book, its narrator, its series, an artist featured on a
// track, and an album artist who performs none of it. A producer-only
// credit is no artist hit: an artist page opens on the tracks a person
// performs.
func TestSearchFindsEveryCreditedPerson(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _, _ := creditsLibrary(t)
	for _, c := range []struct {
		query, group, title, kind, prefix string
		exact                             bool
	}{
		{"Dana", "authors", "Dana Second", "author", PrefixArtist, false},
		{"Nora Voice", "narrators", "Nora Voice", "narrator", PrefixArtist, true},
		{"Quill Cycle", "series", "Quill Cycle", "series", PrefixSeries, true},
		{"Fea Turing", "artists", "Fea Turing", "artist", PrefixArtist, true},
		{"Varied Hands", "artists", "Varied Hands", "artist", PrefixArtist, true},
	} {
		hits := searchGroups(t, ctx, svc, admin, c.query)[c.group]
		if got := hitTitles(hits); !slices.Contains(got, c.title) {
			t.Errorf("%q: %s = %v, want %s among them", c.query, c.group, got, c.title)
			continue
		}
		for _, h := range hits {
			if h.Title == c.title && (h.Kind != c.kind || !strings.HasPrefix(h.PID, c.prefix+"-") || h.Exact != c.exact) {
				t.Errorf("%q: %s hit %+v, want kind %s, a %s- pid, exact %v", c.query, c.group, h, c.kind, c.prefix, c.exact)
			}
		}
	}
	if got := hitTitles(searchGroups(t, ctx, svc, admin, "Pia Producer")["artists"]); slices.Contains(got, "Pia Producer") {
		t.Errorf("artists = %v, want no producer-only credit", got)
	}
}

// The book groups hold what the caller may open: nothing of a book
// outside the libraries granted, or of one a tag rule denies, while the
// rest stays.
func TestSearchBookGroupsFollowGrantsAndTagRules(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, musicLib, booksLib := creditsLibrary(t)
	tome := kindsItem(t, ctx, svc, admin, "Long Tome")
	if _, err := svc.Editor.SetItemTag(ctx, admin, tome.PID, "MOOD", []string{"loud"}, MetadataEditParams{}); err != nil {
		t.Fatal(err)
	}
	settleCatalogFeed(t, svc)
	music := &UserCtx{ID: admin.ID, CatalogPID: admin.CatalogPID, Libraries: map[string]bool{musicLib: true}}
	books := &UserCtx{ID: admin.ID, CatalogPID: admin.CatalogPID, Libraries: map[string]bool{booksLib: true}}
	denied := &UserCtx{
		ID: admin.ID, CatalogPID: admin.CatalogPID, AllLibraries: true, Explicit: true,
		TagDeny: []TagRule{{Key: "MOOD", Value: "loud"}},
	}
	for _, c := range []struct {
		who   string
		uc    *UserCtx
		query string
		group string
		want  []string
	}{
		{"granted music", music, "Nora", "narrators", nil},
		{"granted music", music, "Quill Cycle", "series", nil},
		{"granted music", music, "Dana", "authors", nil},
		{"granted books", books, "Nora", "narrators", []string{"Nora Voice"}},
		{"granted books", books, "Quill Cycle", "series", []string{"Quill Cycle"}},
		{"granted books", books, "Dana", "authors", []string{"Dana Second", "Bertha Quill"}},
		{"denied the tome", denied, "Nora", "narrators", nil},
		{"denied the tome", denied, "Quill Cycle", "series", nil},
		{"denied the tome", denied, "Dana", "authors", nil},
		{"denied the tome", denied, "Nils", "narrators", []string{"Nils Reader"}},
		{"denied the tome", denied, "Both Ways", "series", []string{"Both Ways"}},
	} {
		got := hitTitles(searchGroups(t, ctx, svc, c.uc, c.query)[c.group])
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s, %q: %s = %v, want %v", c.who, c.query, c.group, got, c.want)
		}
	}
}
