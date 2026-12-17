package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/fixtures"
)

// bookFilePlaces lists a book's files as its caller sees them, each as
// "disc.part role bitrate", sorted.
func bookFilePlaces(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, apiPID string) []string {
	t.Helper()
	files, err := svc.Reads.ItemFiles(ctx, uc, apiPID)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, fmt.Sprintf("%d.%d %s %d", f.Disc, f.Part, f.Role, f.Bitrate))
	}
	slices.Sort(out)
	return out
}

// A book's files list the place each stands at, a copy the place of the
// part it sits beside.
func TestABooksFilesListTheirPlaces(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 3, 64000, false)
	sendBookMP3s(t, ctx, svc, uc, 3, 128000, false)
	got := bookFilePlaces(t, ctx, svc, uc, itemAPIPID(landedBook(t, ctx, svc, first)))
	want := []string{
		"0.1 alternate 64", "0.1 primary 128", "0.2 alternate 64", "0.2 part 128", "0.3 alternate 64", "0.3 part 128",
	}
	if !slices.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}
}

// A track's files and a one-file book's file at no part number list no
// place.
func TestFilesAtNoPartListNoPlace(t *testing.T) {
	c := newCopyReach(t)
	files, err := c.svc.Reads.ItemFiles(c.ctx, c.admin, itemAPIPID(c.item))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("files = %+v, want the track's file and its copy", files)
	}
	for _, f := range files {
		if f.Part != 0 || f.Disc != 0 {
			t.Errorf("track file %+v, want no place", f)
		}
	}

	ctx, svc, uc := managedUploadFixture(t)
	id, _ := sendBookMP3s(t, ctx, svc, uc, 1, 64000, false)
	if got, want := bookFilePlaces(t, ctx, svc, uc, itemAPIPID(landedBook(t, ctx, svc, id))), []string{"0.0 primary 64"}; !slices.Equal(got, want) {
		t.Errorf("one-file book's files = %q, want %q", got, want)
	}
}

// A book ripped to disc folders lists each part's disc and its place on
// the disc.
func TestADiscBooksFilesListTheirDiscs(t *testing.T) {
	books := t.TempDir()
	ctx, svc, admin := managedUploadFixture(t, Root{Name: "books", Path: books, Media: "audiobook"})
	for i, f := range []struct{ disc, track string }{{"CD1", "1"}, {"CD1", "2"}, {"CD2", "1"}} {
		tomePart(t, filepath.Join(books, "Ann Author", "Shared Tome", f.disc), fmt.Sprintf("part%d", i), "Part", f.track,
			time.Duration(2+i)*time.Second)
	}
	scan, err := svc.lib.StartScan(ctx, waxbin.ScanRequest{})
	if err != nil {
		t.Fatal(err)
	}
	waitForJob(t, ctx, svc, scan)
	book := itemPIDByTitle(t, ctx, svc, admin, "Shared Tome")
	files, err := svc.Reads.ItemFiles(ctx, admin, book)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range files {
		got[f.Name] = fmt.Sprintf("%d.%d", f.Disc, f.Part)
	}
	want := map[string]string{"part0.flac": "1.1", "part1.flac": "1.2", "part2.flac": "2.1"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("places = %v, want %v", got, want)
	}
}

// A one-file MP3 book with no track number sent again at a better bit
// rate lands doubled: the new file as part 1 beside the old one at no
// number, so the book plays twice. Deleting the lesser file to the trash
// leaves the book on the better one, playing once.
func TestADoubledOneFileBookLosesItsLesserFile(t *testing.T) {
	ctx, svc, uc := managedUploadFixture(t)
	first, _ := sendBookMP3s(t, ctx, svc, uc, 1, 64000, false)
	sendBookMP3s(t, ctx, svc, uc, 1, 128000, false)
	it := landedBook(t, ctx, svc, first)
	pid := itemAPIPID(it)
	got := bookFilePlaces(t, ctx, svc, uc, pid)
	if want := []string{"0.0 primary 64", "0.1 part 128"}; !slices.Equal(got, want) {
		t.Fatalf("files = %q, want %q", got, want)
	}
	if parts, err := svc.Playback.BookParts(ctx, pid); err != nil || len(parts) != 2 {
		t.Fatalf("the doubled book plays %d parts (%v), want both files", len(parts), err)
	}

	files, err := svc.Reads.ItemFiles(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	var lesser, better ItemFileDTO
	for _, f := range files {
		if f.Bitrate == 64 {
			lesser = f
		} else {
			better = f
		}
	}
	if _, err := svc.Tools.DeleteItemFiles(ctx, uc, pid, []string{lesser.FilePID}, "trash", false); err != nil {
		t.Fatal(err)
	}

	refs, err := svc.lib.ItemFiles(ctx, it.PID)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 1 || string(refs[0].FilePID) != better.FilePID || refs[0].Role != fileRolePrimary {
		t.Fatalf("files after the delete = %+v, want the 128 kb/s file alone as the primary", refs)
	}
	if parts, err := svc.Playback.BookParts(ctx, pid); err != nil || len(parts) > 1 {
		t.Errorf("the book plays %d parts (%v), want one", len(parts), err)
	}
	src, err := svc.Playback.StreamSource(ctx, pid, "")
	if err != nil || src.Path != string(refs[0].Path) {
		t.Errorf("the book streams %q (%v), want its 128 kb/s file %q", src.Path, err, refs[0].Path)
	}
	if _, err := os.Stat(src.Path); err != nil {
		t.Errorf("the playing file: %v", err)
	}
	entries, err := svc.lib.Trash(ctx, true, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].OrigDisplay != lesser.Path || entries[0].RestoredAt != 0 {
		t.Fatalf("trash = %+v, want the 64 kb/s file %q", entries, lesser.Path)
	}
	if _, err := os.Stat(string(entries[0].TrashPath)); err != nil {
		t.Errorf("the trashed file: %v", err)
	}
}

// An MP3 book whose parts carry track numbers and sit in the library at
// names of their own, sent again at a better bit rate, lands doubled at
// every place. Deleting the lesser file at each place, as a per-file
// delete does, leaves the book its better files, playing once.
func TestADoubledNumberedBookLosesOneFileAtAPlace(t *testing.T) {
	books := t.TempDir()
	ctx, svc, uc := managedUploadFixture(t, Root{Name: "books", Path: books, Media: "audiobook", Managed: true})
	dir := filepath.Join(books, "Ann Author", "Unit Book")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, c := range unitChapters {
		bookMP3(t, dir, c.name, c.title, c.length, 64000, map[string]string{"TRACKNUMBER": fmt.Sprint(i + 1), "ALBUM": "Unit Book"})
	}
	scan, err := svc.lib.StartScan(ctx, waxbin.ScanRequest{})
	if err != nil {
		t.Fatal(err)
	}
	waitForJob(t, ctx, svc, scan)
	pid := itemPIDByTitle(t, ctx, svc, uc, "Unit Book")
	if got, want := bookFilePlaces(t, ctx, svc, uc, pid), []string{"0.1 primary 64", "0.2 part 64", "0.3 part 64"}; !slices.Equal(got, want) {
		t.Fatalf("scanned book = %q, want %q", got, want)
	}
	sendBookMP3s(t, ctx, svc, uc, 3, 128000, true)
	got := bookFilePlaces(t, ctx, svc, uc, pid)
	want := []string{"0.1 part 128", "0.1 primary 64", "0.2 part 128", "0.2 part 64", "0.3 part 128", "0.3 part 64"}
	if !slices.Equal(got, want) {
		t.Fatalf("files = %q, want %q", got, want)
	}
	if parts, err := svc.Playback.BookParts(ctx, pid); err != nil || len(parts) != 6 {
		t.Fatalf("the doubled book plays %d parts (%v), want all six files", len(parts), err)
	}

	files, err := svc.Reads.ItemFiles(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Bitrate != 64 {
			continue
		}
		if _, err := svc.Tools.DeleteItemFiles(ctx, uc, pid, []string{f.FilePID}, "trash", false); err != nil {
			t.Fatalf("deleting part %d's 64 kb/s file: %v", f.Part, err)
		}
	}
	got = bookFilePlaces(t, ctx, svc, uc, pid)
	if want := []string{"0.1 primary 128", "0.2 part 128", "0.3 part 128"}; !slices.Equal(got, want) {
		t.Errorf("files after the deletes = %q, want %q", got, want)
	}
	if parts, err := svc.Playback.BookParts(ctx, pid); err != nil || len(parts) != 3 {
		t.Errorf("the book plays %d parts (%v), want three", len(parts), err)
	}
	if entries, err := svc.lib.Trash(ctx, true, 10); err != nil || len(entries) != 3 {
		t.Errorf("trash = %+v (%v), want the three 64 kb/s files", entries, err)
	}
}

// An MP3 book whose files carry no track numbers, named "Chapter 01" to
// "Epilogue", lists its chapters at their numbers and its epilogue at no
// part number, and a re-send counts the chapters, not the epilogue's
// sort place.
func TestABooksBackMatterHasNoPartNumber(t *testing.T) {
	books := t.TempDir()
	ctx, svc, admin := managedUploadFixture(t, Root{Name: "books", Path: books, Media: "audiobook"})
	dir := filepath.Join(books, "Ann Author", "Shared Tome")
	for i, name := range []string{"Chapter 01", "Chapter 02", "Epilogue"} {
		if _, err := fixtures.Generate(dir, fixtures.Spec{
			Name: name, Codec: fixtures.CodecMP3, Duration: time.Duration(2+i) * time.Second,
			Tags: map[string]string{"ARTIST": "Ann Author", "ALBUMARTIST": "Ann Author", "ALBUM": "Shared Tome"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	scan, err := svc.lib.StartScan(ctx, waxbin.ScanRequest{})
	if err != nil {
		t.Fatal(err)
	}
	waitForJob(t, ctx, svc, scan)
	book := itemPIDByTitle(t, ctx, svc, admin, "Shared Tome")
	files, err := svc.Reads.ItemFiles(ctx, admin, book)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range files {
		got[f.Name] = fmt.Sprintf("%d.%d", f.Disc, f.Part)
	}
	want := map[string]string{"Chapter 01.mp3": "0.1", "Chapter 02.mp3": "0.2", "Epilogue.mp3": "0.0"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("places = %v, want %v", got, want)
	}
	_, pid, _ := parseAPIPID(book)
	if n := svc.Ingest.lastPart(ctx, pid); n != 2 {
		t.Errorf("lastPart = %d, want 2", n)
	}
}

// A lossy file's bit depth is its container's declared sample size, not
// the audio's, so only a lossless file sends one.
func TestOnlyALosslessFileSendsItsBitDepth(t *testing.T) {
	files := []itemFile{
		{ref: model.ItemFileRef{FilePID: "f1", Codec: "aac", Bitrate: 64, SampleRate: 44100, BitDepth: 16}},
		{ref: model.ItemFileRef{FilePID: "f2", Codec: "flac", SampleRate: 44100, BitDepth: 24}},
	}
	got := itemFileDTOs(files, false, true)
	if got[0].BitDepth != 0 || got[0].Bitrate != 64 {
		t.Errorf("aac file = %+v, want its bit rate and no bit depth", got[0])
	}
	if got[1].BitDepth != 24 {
		t.Errorf("flac file = %+v, want bit depth 24", got[1])
	}
}
