package service

import (
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"
)

// An album is its uploader's by all of its tracks, those past the first
// page of them too, and two uploaders' album is neither's.
func TestAnAlbumIsOwnedByEveryPageOfIt(t *testing.T) {
	ctx, svc, _ := managedUploadFixture(t)
	v, u := grantedUploader(t, ctx, svc, "vee", "lib"), grantedUploader(t, ctx, svc, "you", "lib")
	bring := func(uc *UserCtx, name, title, number string, length time.Duration) string {
		t.Helper()
		up := uploadPathAs(t, ctx, svc, uc, tomePart(t, t.TempDir(), name, title, number, length), "music", false, "")
		row, err := svc.db.UploadByID(ctx, up.ID)
		if err != nil || row.ItemPID == "" {
			t.Fatalf("upload = %+v, %v; want it imported", row, err)
		}
		it, err := svc.lib.Get(ctx, model.PID(row.ItemPID))
		if err != nil {
			t.Fatal(err)
		}
		return string(it.AlbumPID)
	}
	album := bring(v, "one", "Track One", "1", 2*time.Second)
	for _, more := range []string{
		bring(v, "two", "Track Two", "2", 3*time.Second), bring(v, "three", "Track Three", "3", 4*time.Second),
	} {
		if more != album {
			t.Fatalf("one of the tracks is on %s, want %s", more, album)
		}
	}
	owns := func(what string, uc *UserCtx, want bool) {
		t.Helper()
		for _, page := range []int{1, 2, 200} {
			if got, err := svc.Ingest.ownsAlbum(ctx, uc.ID, model.PID(album), page); err != nil || got != want {
				t.Errorf("%s, %d a page: owned = %v, %v; want %v", what, page, got, err, want)
			}
		}
	}
	owns("its uploader", v, true)
	owns("somebody else", u, false)

	if joined := bring(u, "last", "Zed Track", "4", 5*time.Second); joined != album {
		t.Fatalf("the last track is on %s, want %s", joined, album)
	}
	owns("its first uploader, sharing it", v, false)
	owns("its second", u, false)
	if owned, err := svc.Ingest.ownsAlbum(ctx, v.ID, "01JZX5N8QW3F4V9T2B7KD3M9R7", 200); err != nil || owned {
		t.Errorf("an album of no tracks: owned = %v, %v; want false", owned, err)
	}
}
