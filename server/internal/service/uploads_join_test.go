package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// A file that joined an item settles imported with no item recorded, so
// its uploader holds no right over that item, while its staging goes
// and a sync download's map row still learns the item.
func TestAJoinedFileSettlesWithoutAGrant(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newCatalogFixture(t)
	acct, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: "uploader", Password: "correct-horse"})
	if err != nil {
		t.Fatal(err)
	}
	holder := fixtureItemPIDs(t, ctx, svc, admin)[0]
	_, bare, _ := parseAPIPID(holder)
	entry := wdb.ReviewEntry{ID: "re-joined", Kind: reviewKindImport, Status: reviewPending,
		MediaType: "music", Origin: reviewOriginUpload, UploadedBy: acct.User.ID, CreatedAtNS: time.Now().UnixNano()}
	if err := svc.db.InsertReviewEntry(ctx, entry); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(svc.Ingest.stagingDir, "up-joined", "copy.flac")
	if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := svc.db.InsertUpload(ctx, wdb.Upload{ID: "up-joined", UserID: acct.User.ID, FileName: "copy.flac",
		State: uploadStaged, StagingPath: staged, ReviewEntryID: entry.ID, DuplicatePID: string(bare),
		DuplicateKind: "content", CreatedAtNS: time.Now().UnixNano()}); err != nil {
		t.Fatal(err)
	}

	svc.Ingest.settleImportedUploads(ctx, &entry, nil, map[string]importedFile{staged: {pid: string(bare), joined: true}})

	row, err := svc.db.UploadByID(ctx, "up-joined")
	if err != nil {
		t.Fatal(err)
	}
	if row.State != uploadImported || row.ItemPID != "" || row.DuplicatePID != string(bare) {
		t.Fatalf("settled row = %+v, want imported, no item, its warning kept", row)
	}
	if owns, err := svc.db.UploadOwnsItem(ctx, acct.User.ID, string(bare)); err != nil || owns {
		t.Fatalf("uploader owns the item it joined = %v (%v)", owns, err)
	}
	if _, err := os.Stat(filepath.Dir(staged)); !os.IsNotExist(err) {
		t.Fatalf("staging left behind (%v)", err)
	}
}
