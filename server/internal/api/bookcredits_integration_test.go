package api

import (
	"io"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// TestBookCreditsBrowseEveryAuthorAndNarrator: a co-authored, narrated
// book is filed under each of its authors and narrators, every bucket
// opens exactly the books it counts and never a track (the demo library
// beside them is music), the book names every credit by its bucket's
// pid, and a co-author's card counts the book.
func TestBookCreditsBrowseEveryAuthorAndNarrator(t *testing.T) {
	t.Parallel()
	books := t.TempDir()
	for _, b := range []struct{ title, author string }{
		{"Alma Solo", "Alma First"},
		{"Zed Duo", "Zed Second"},
		{"Nameless", ""},
	} {
		tags := map[string]string{"TITLE": b.title, "ALBUM": b.title}
		if b.author != "" {
			tags["ARTIST"], tags["ALBUMARTIST"] = b.author, b.author
		}
		if _, err := fixtures.GenerateM4B(filepath.Join(books, b.title), fixtures.Spec{
			Name: b.title, Duration: 2 * time.Second, Tags: tags,
		}); err != nil {
			t.Fatalf("generating %s: %v", b.title, err)
		}
	}
	h := newHarness(t, service.Root{Name: "books", Path: books})

	duo := bookInSeries(t, h, "Zed Duo")
	resp := h.patchJSON(t, "/api/v1/items/"+duo+"/metadata", map[string]any{
		"fields": map[string]string{"author": "Zed Second; Quill Third", "narrator": "Aaron Reader"},
	})
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("crediting the duo = %d: %s", resp.StatusCode, body)
	}

	pids := map[string]string{}
	for _, tc := range []struct {
		dimension string
		want      map[string]int
	}{
		{"author", map[string]int{"Alma First": 1, "Zed Second": 1, "Quill Third": 1, "[Unknown Author]": 1}},
		{"narrator", map[string]int{"Aaron Reader": 1, "[No Narrator]": 2}},
	} {
		// The books hub scopes its indexes to books; the dimension is books
		// alone without it too.
		for _, scope := range []string{"", "&facet=kind&facetKey=book"} {
			got := map[string]int{}
			for _, b := range facetPage(t, h, "?dimension="+tc.dimension+scope+"&limit=200").Buckets {
				got[b.Label] = b.Count
				if b.EntityPid != nil {
					pids[b.Label] = *b.EntityPid
				}
				opened := h.items(t, "?facet="+tc.dimension+"&facetKey="+b.Key+"&limit=100").Items
				if len(opened) != b.Count {
					t.Fatalf("%s bucket %q counts %d but opens %d items", tc.dimension, b.Label, b.Count, len(opened))
				}
				for _, it := range opened {
					if it.MediaType != MediaTypeAudiobook {
						t.Fatalf("%s bucket %q opens %q, a %s", tc.dimension, b.Label, it.Title, it.MediaType)
					}
				}
			}
			if !maps.Equal(got, tc.want) {
				t.Fatalf("%s buckets%s = %v, want %v", tc.dimension, scope, got, tc.want)
			}
		}
	}

	// The book names every credit by the pid its bucket carries.
	detail := decode[BookDetail](t, get(t, h.ts, "/api/v1/books/"+duo, h.token))
	credits := func(cs []BookCredit) []string {
		out := []string{}
		for _, c := range cs {
			if c.Pid != pids[c.Name] {
				t.Errorf("credit %q pid = %s, want its bucket's %s", c.Name, c.Pid, pids[c.Name])
			}
			out = append(out, c.Name)
		}
		return out
	}
	if got := credits(detail.AuthorCredits); !slices.Equal(got, []string{"Zed Second", "Quill Third"}) {
		t.Errorf("authorCredits = %v, want both authors in credit order", got)
	}
	if got := credits(detail.NarratorCredits); !slices.Equal(got, []string{"Aaron Reader"}) {
		t.Errorf("narratorCredits = %v, want the narrator", got)
	}
	nameless := decode[BookDetail](t, get(t, h.ts, "/api/v1/books/"+bookInSeries(t, h, "Nameless"), h.token))
	if nameless.AuthorCredits == nil || len(nameless.AuthorCredits) != 0 || len(nameless.NarratorCredits) != 0 {
		t.Errorf("a book crediting nobody has authorCredits %v, narratorCredits %v", nameless.AuthorCredits, nameless.NarratorCredits)
	}

	quill := pids["Quill Third"]
	resp = h.postJSON(t, "/api/v1/library/entities", map[string]any{"pids": []string{quill}})
	if resp.StatusCode != 200 {
		t.Fatalf("resolve status = %d", resp.StatusCode)
	}
	list := decode[EntityCardList](t, resp)
	if len(list.Entities) != 1 {
		t.Fatalf("entities = %+v, want the co-author's card", list.Entities)
	}
	card := list.Entities[0]
	if m := card.MediaTypes; m == nil || len(*m) != 1 || (*m)[0] != MediaTypeAudiobook {
		t.Errorf("co-author card mediaTypes = %v, want [audiobook]", m)
	}
	if card.ItemCount == nil || *card.ItemCount != 1 {
		t.Errorf("co-author card itemCount = %v, want 1", card.ItemCount)
	}
}
