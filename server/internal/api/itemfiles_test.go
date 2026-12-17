package api

import (
	"testing"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// A file row the catalog could not read sends no size, as it sends no
// codec, rather than claiming an empty file.
func TestAnUnreadFileSendsNoSize(t *testing.T) {
	t.Parallel()
	row := itemFileJSON(service.ItemFileDTO{FilePID: "fi-1", Role: "alternate", Name: "a.flac"})
	if row.SizeBytes != nil || row.Codec != nil {
		t.Fatalf("row = %+v, want no size and no codec", row)
	}
	if row := itemFileJSON(service.ItemFileDTO{FilePID: "fi-2", Role: "primary", Name: "b.flac", SizeBytes: 9}); row.SizeBytes == nil || *row.SizeBytes != 9 {
		t.Fatalf("row = %+v, want its 9 bytes", row)
	}
}

// A book's file sends its part, and its disc for a book numbered by
// disc. A file at no part sends neither.
func TestABooksFileSendsItsPlace(t *testing.T) {
	t.Parallel()
	row := itemFileJSON(service.ItemFileDTO{FilePID: "fi-1", Role: "part", Name: "a.mp3", Part: 3, Disc: 2})
	if row.Part == nil || *row.Part != 3 || row.Disc == nil || *row.Disc != 2 {
		t.Fatalf("row = %+v, want part 3 of disc 2", row)
	}
	row = itemFileJSON(service.ItemFileDTO{FilePID: "fi-2", Role: "part", Name: "b.mp3", Part: 1})
	if row.Part == nil || *row.Part != 1 || row.Disc != nil {
		t.Fatalf("row = %+v, want part 1 and no disc", row)
	}
	if row := itemFileJSON(service.ItemFileDTO{FilePID: "fi-3", Role: "primary", Name: "c.flac"}); row.Part != nil || row.Disc != nil {
		t.Fatalf("row = %+v, want no place", row)
	}
}
