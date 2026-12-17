package api

import (
	"slices"
	"testing"
)

// An item's files answer the part each of a book's files stands at, and
// none for a track's file.
func TestItemFilesAnswerABooksParts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, _, book := booksLibrary(t, h)
	var parts []int
	for _, f := range h.itemFiles(t, h.token, book.Pid) {
		if f.Part == nil || f.Disc != nil {
			t.Fatalf("book file %+v, want its part and no disc", f)
		}
		parts = append(parts, *f.Part)
	}
	slices.Sort(parts)
	if !slices.Equal(parts, []int{1, 2, 3}) {
		t.Errorf("parts = %v, want 1, 2 and 3", parts)
	}
	track := h.itemTitled(t, h.token, "Alpha Song").Pid
	for _, f := range h.itemFiles(t, h.token, track) {
		if f.Part != nil || f.Disc != nil {
			t.Errorf("track file %+v, want no place", f)
		}
	}
}
