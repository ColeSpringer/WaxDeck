package service

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// The entity star and rating surface is gated exactly as entity search
// hits are: an entity is visible when a library holding one of its
// member items is granted. The gate reads a lookup and a visibility
// check, and those are two separate verdicts - a lookup failure is not
// a not-found - so both halves are pinned here.

// entityFixture returns a catalog fixture, an album entity pid, and two
// restricted contexts: one granted the library holding it, one granted
// a different library entirely.
func entityFixture(t *testing.T) (context.Context, *Library, *UserCtx, string, *UserCtx, *UserCtx) {
	t.Helper()
	ctx, svc, admin := newCatalogFixture(t)

	res, err := svc.Reads.Search(ctx, admin, "Signal Garden", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Albums) == 0 {
		t.Fatal("fixture album not in search results")
	}
	albumPID := res.Albums[0].PID

	libs, err := svc.Roots.Libraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(libs) != 1 {
		t.Fatalf("libraries = %d, want the one fixture root", len(libs))
	}
	granted := &UserCtx{
		ID: admin.ID, CatalogPID: admin.CatalogPID,
		Libraries: map[string]bool{strings.TrimPrefix(libs[0].PID, PrefixLibrary+"-"): true},
	}
	other, err := svc.Roots.AddLibrary(ctx, admin, AddLibraryInput{Name: "other", Path: t.TempDir()})
	if err != nil {
		t.Fatalf("adding a second library: %v", err)
	}
	elsewhere := &UserCtx{
		ID: admin.ID, CatalogPID: admin.CatalogPID,
		Libraries: map[string]bool{strings.TrimPrefix(other.PID, PrefixLibrary+"-"): true},
	}
	return ctx, svc, admin, albumPID, granted, elsewhere
}

func TestEntityStateRestrictedVisibility(t *testing.T) {
	t.Parallel()
	ctx, svc, _, albumPID, granted, elsewhere := entityFixture(t)

	// A caller granted the holding library reads and writes it.
	if _, err := svc.Identity.EntityPlayStateFor(ctx, granted, albumPID); err != nil {
		t.Fatalf("granted read: %v", err)
	}
	st, err := svc.Identity.SetEntityStar(ctx, granted, albumPID, true, nil)
	if err != nil || !st.Starred {
		t.Fatalf("granted star: %+v (%v), want starred", st, err)
	}

	// A caller granted some other library cannot tell the entity from
	// one that does not exist, on any entry point.
	if _, err := svc.Identity.EntityPlayStateFor(ctx, elsewhere, albumPID); KindOf(err) != KindNotFound {
		t.Errorf("ungranted read: kind = %v, want not-found", KindOf(err))
	}
	if _, err := svc.Identity.SetEntityStar(ctx, elsewhere, albumPID, true, nil); KindOf(err) != KindNotFound {
		t.Errorf("ungranted star: kind = %v, want not-found", KindOf(err))
	}
	rating := 60
	if _, err := svc.Identity.SetEntityRating(ctx, elsewhere, albumPID, &rating, nil); KindOf(err) != KindNotFound {
		t.Errorf("ungranted rating: kind = %v, want not-found", KindOf(err))
	}

	// The starred list filters the same way, so an ungranted caller
	// never receives a pid the reads above would refuse.
	list, err := svc.Identity.StarredEntities(ctx, elsewhere)
	if err != nil {
		t.Fatalf("ungranted starred list: %v", err)
	}
	if len(list.Albums) != 0 || len(list.Artists) != 0 {
		t.Errorf("ungranted starred list = %+v, want empty", list)
	}
	if list, err := svc.Identity.StarredEntities(ctx, granted); err != nil || len(list.Albums) != 1 {
		t.Errorf("granted starred list = %+v (%v), want the one starred album", list, err)
	}
}

// A malformed or non-entity pid is a plain not-found, never a panic or a
// pid handed to the catalog under the wrong kind.
func TestEntityStateRejectsNonEntityPIDs(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, _, _, _ := entityFixture(t)

	for _, pid := range []string{
		"",
		"nonsense",
		"al-not-a-ulid",
		"tr-01JZX5N8QW3F4V9T2B7KD3M9R6", // an item, not an entity
		"pl-01JZX5N8QW3F4V9T2B7KD3M9R6", // a playlist
	} {
		if _, err := svc.Identity.EntityPlayStateFor(ctx, admin, pid); KindOf(err) != KindNotFound {
			t.Errorf("read %q: kind = %v, want not-found", pid, KindOf(err))
		}
		if _, err := svc.Identity.SetEntityStar(ctx, admin, pid, true, nil); KindOf(err) != KindNotFound {
			t.Errorf("star %q: kind = %v, want not-found", pid, KindOf(err))
		}
	}

	// An out-of-range rating is rejected before the pid is resolved, so
	// it stays an invalid-request rather than becoming a not-found.
	rating := 500
	if _, err := svc.Identity.SetEntityRating(ctx, admin, "nonsense", &rating, nil); KindOf(err) != KindInvalid {
		t.Errorf("out-of-range rating: kind = %v, want invalid-request", KindOf(err))
	}
}

// A caller a tag rule shuts out of every track of an album cannot read,
// star or rate it, and their starred list drops it.
func TestEntityStateHidesAFullyDeniedAlbum(t *testing.T) {
	t.Parallel()
	f := newGenreFixture(t)
	album := apiPID(PrefixAlbum, f.itemNamed(t, "Canonical").AlbumPID)
	if _, err := f.svc.Identity.SetEntityStar(f.ctx, f.uc, album, true, nil); err != nil {
		t.Fatal(err)
	}
	f.tagAllCalm(t)
	kid := f.calmDenied()

	if _, err := f.svc.Identity.EntityPlayStateFor(f.ctx, kid, album); KindOf(err) != KindNotFound {
		t.Errorf("read = %v, want not-found", err)
	}
	if _, err := f.svc.Identity.SetEntityStar(f.ctx, kid, album, false, nil); KindOf(err) != KindNotFound {
		t.Errorf("star = %v, want not-found", err)
	}
	rating := 60
	if _, err := f.svc.Identity.SetEntityRating(f.ctx, kid, album, &rating, nil); KindOf(err) != KindNotFound {
		t.Errorf("rating = %v, want not-found", err)
	}
	list, err := f.svc.Identity.StarredEntities(f.ctx, kid)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Albums) != 0 {
		t.Errorf("starred albums = %+v, want the denied album dropped", list.Albums)
	}
}

// A person opened by any role a track or a book gives them (a featured
// artist, an album artist who performs none of it, a second author, a
// narrator) takes a star and a rating and shows a portrait to a reader
// offered one of those items, and to no other reader.
func TestAPersonReachedByAnyRoleTakesAStar(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, musicLib, booksLib := creditsLibrary(t)
	for _, c := range []struct {
		dimension, label, lib, other string
	}{
		{"credit-artist", "Fea Turing", musicLib, booksLib},
		{"album-artist", "Varied Hands", musicLib, booksLib},
		{"author", "Dana Second", booksLib, musicLib},
		{"narrator", "Nora Voice", booksLib, musicLib},
	} {
		pid := bucketPID(t, ctx, svc, admin, c.dimension, c.label)
		reader := &UserCtx{ID: admin.ID, CatalogPID: admin.CatalogPID, Libraries: map[string]bool{c.lib: true}}
		outsider := &UserCtx{ID: admin.ID, CatalogPID: admin.CatalogPID, Libraries: map[string]bool{c.other: true}}

		if _, err := svc.Identity.EntityPlayStateFor(ctx, reader, pid); err != nil {
			t.Errorf("%s: read = %v", c.label, err)
		}
		if st, err := svc.Identity.SetEntityStar(ctx, reader, pid, true, nil); err != nil || !st.Starred {
			t.Errorf("%s: star = %+v (%v), want starred", c.label, st, err)
		}
		rating := 80
		if _, err := svc.Identity.SetEntityRating(ctx, reader, pid, &rating, nil); err != nil {
			t.Errorf("%s: rating = %v", c.label, err)
		}
		if _, _, err := svc.Reads.artRef(ctx, reader, pid); err != nil {
			t.Errorf("%s: artwork = %v", c.label, err)
		}
		if list, err := svc.Identity.StarredEntities(ctx, reader); err != nil || !slices.Contains(hitTitles(list.Artists), c.label) {
			t.Errorf("%s: starred artists = %+v (%v), want them listed", c.label, list.Artists, err)
		}

		if _, err := svc.Identity.EntityPlayStateFor(ctx, outsider, pid); KindOf(err) != KindNotFound {
			t.Errorf("%s: outsider read = %v, want not-found", c.label, err)
		}
		if _, err := svc.Identity.SetEntityStar(ctx, outsider, pid, false, nil); KindOf(err) != KindNotFound {
			t.Errorf("%s: outsider star = %v, want not-found", c.label, err)
		}
		if _, err := svc.Identity.SetEntityRating(ctx, outsider, pid, &rating, nil); KindOf(err) != KindNotFound {
			t.Errorf("%s: outsider rating = %v, want not-found", c.label, err)
		}
		if _, _, err := svc.Reads.artRef(ctx, outsider, pid); KindOf(err) != KindNotFound {
			t.Errorf("%s: outsider artwork = %v, want not-found", c.label, err)
		}
		if list, err := svc.Identity.StarredEntities(ctx, outsider); err != nil || slices.Contains(hitTitles(list.Artists), c.label) {
			t.Errorf("%s: outsider starred artists = %+v (%v), want them dropped", c.label, list.Artists, err)
		}
	}
}

// The starred list admits people starred in other roles together: a
// featured artist and a narrator both show for a reader of both
// libraries, and neither for a reader of neither.
func TestStarredPeopleInOtherRolesListTogether(t *testing.T) {
	t.Parallel()
	ctx, svc, admin, musicLib, booksLib := creditsLibrary(t)
	featured := bucketPID(t, ctx, svc, admin, "credit-artist", "Fea Turing")
	narrator := bucketPID(t, ctx, svc, admin, "narrator", "Nora Voice")
	for _, pid := range []string{featured, narrator} {
		if _, err := svc.Identity.SetEntityStar(ctx, admin, pid, true, nil); err != nil {
			t.Fatal(err)
		}
	}
	other, err := svc.Roots.AddLibrary(ctx, admin, AddLibraryInput{Name: "other", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		libs []string
		want string
	}{
		{[]string{musicLib, booksLib}, "Fea Turing|Nora Voice"},
		{[]string{strings.TrimPrefix(other.PID, PrefixLibrary+"-")}, ""},
	} {
		reader := &UserCtx{ID: admin.ID, CatalogPID: admin.CatalogPID, Libraries: map[string]bool{}}
		for _, lib := range c.libs {
			reader.Libraries[lib] = true
		}
		list, err := svc.Identity.StarredEntities(ctx, reader)
		if err != nil {
			t.Fatal(err)
		}
		got := hitTitles(list.Artists)
		slices.Sort(got)
		if strings.Join(got, "|") != c.want {
			t.Errorf("starred artists for a reader of %v = %v, want %q", c.libs, got, c.want)
		}
	}
}
