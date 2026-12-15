package service

import (
	"context"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
)

// An item's detail reads no file row: its bitrate is its primary file's
// and its added time the catalog's, so a book in parts entered the
// library when the book did, not when its primary part was found.
func TestAnItemsDetailTakesItsFactsFromTheItem(t *testing.T) {
	books := t.TempDir()
	ctx, svc, admin := managedUploadFixture(t, Root{Name: "books", Path: books, Media: "audiobook"})
	for i, d := range []time.Duration{2 * time.Second, 3 * time.Second, 4 * time.Second} {
		tomePart(t, books, "part"+string(rune('a'+i)), "Part", string(rune('1'+i)), d)
	}
	scan, err := svc.lib.StartScan(ctx, waxbin.ScanRequest{})
	if err != nil {
		t.Fatal(err)
	}
	waitForJob(t, ctx, svc, scan)
	book := itemPIDByTitle(t, ctx, svc, admin, "Shared Tome")
	reads := 0
	svc.Reads.fileReadHook = func(ctx context.Context, pid model.PID) (*model.File, error) {
		reads++
		return svc.lib.File(ctx, pid)
	}
	d, err := svc.Reads.Item(ctx, admin, book)
	if err != nil {
		t.Fatal(err)
	}
	_, bare, _ := parseAPIPID(book)
	it, err := svc.lib.Get(ctx, bare)
	if err != nil {
		t.Fatal(err)
	}
	if reads != 0 || d.Bitrate != it.Bitrate || d.Bitrate == 0 || !d.AddedAt.Equal(time.Unix(0, it.CreatedAt)) {
		t.Fatalf("file rows read %d, detail bitrate %d added %v; want none read, bitrate %d and the catalog's %v",
			reads, d.Bitrate, d.AddedAt, it.Bitrate, time.Unix(0, it.CreatedAt))
	}
}

// Whoever reads an item, it entered the library when the catalog says;
// only the copies counted follow what the reader may see.
func TestAnItemsAddedTimeIsTheCatalogsForEveryReader(t *testing.T) {
	c := newCopyReach(t)
	for _, who := range []struct {
		uc     *UserCtx
		copies int
	}{{c.admin, 1}, {c.bob, 0}} {
		d, err := c.svc.Reads.Item(c.ctx, who.uc, itemAPIPID(c.item))
		if err != nil {
			t.Fatal(err)
		}
		if !d.AddedAt.Equal(time.Unix(0, c.item.CreatedAt)) || d.Copies != who.copies {
			t.Errorf("%s: added at %v with %d copies, want %v and %d", who.uc.ID, d.AddedAt, d.Copies,
				time.Unix(0, c.item.CreatedAt), who.copies)
		}
	}
}

// An item's file list takes each file's facts from the catalog's list;
// a file's row is read only to tell why a copy is one.
func TestAnItemsFilesReadRowsOnlyForACopysReason(t *testing.T) {
	reads := 0
	counting := func(svc *Library) func(context.Context, model.PID) (*model.File, error) {
		return func(ctx context.Context, pid model.PID) (*model.File, error) {
			reads++
			return svc.lib.File(ctx, pid)
		}
	}
	c := newCopyReach(t)
	c.svc.Reads.fileReadHook = counting(c.svc)
	files, err := c.svc.Reads.ItemFiles(c.ctx, c.admin, itemAPIPID(c.item))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || reads != 2 {
		t.Fatalf("files = %+v after %d row reads, want the primary and its copy, both read", files, reads)
	}
	for _, f := range files {
		if f.SizeBytes <= 0 || f.Bitrate <= 0 || f.Codec == "" || f.Container == "" || f.SampleRate <= 0 || f.DurationMS <= 0 {
			t.Errorf("file %+v, want its facts", f)
		}
	}
	if files[1].Role != fileRoleAlternate || files[1].Reason != copyReasonSameAudio {
		t.Errorf("the copy = %+v, want an alternate of the same audio", files[1])
	}

	reads = 0
	ctx, svc, admin := newCatalogFixture(t)
	svc.Reads.fileReadHook = counting(svc)
	rows, err := svc.Reads.TrackFacts(ctx, admin)
	if err != nil || len(rows) == 0 {
		t.Fatalf("tracks = %d (%v)", len(rows), err)
	}
	files, err = svc.Reads.ItemFiles(ctx, admin, rows[0].PID)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || reads != 0 || files[0].SizeBytes <= 0 || files[0].Codec == "" {
		t.Fatalf("a one-file item's files = %+v after %d row reads, want its file's facts and no read", files, reads)
	}
}
