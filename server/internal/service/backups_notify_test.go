package service

import (
	"database/sql"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A backup says how it went: finished with what it saved, or, to whoever
// listens for failures, what of it was not backed up and why. Over a real
// catalog, whose own scan is what an archive has to hold all of.
func TestABackupOfAScannedLibraryAndWhatItAnnounces(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newCatalogFixture(t)
	b := svc.Backups
	// Archives are named by the second they were begun in.
	began, minutes := time.Now(), atomic.Int64{}
	b.now = func() time.Time { return began.Add(time.Duration(minutes.Add(1)) * time.Minute) }
	c, err := b.Components(ctx)
	if err != nil || len(c.Libraries) != 1 || c.Libraries[0].ItemCount != 4 {
		t.Fatalf("components = %+v, %v; want the library and its four tracks", c, err)
	}
	lib := c.Libraries[0]
	run := func() Backup {
		t.Helper()
		bk, err := b.Create(ctx, admin, originManual, &BackupPlan{Libraries: []string{lib.Name}})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.Run(ctx, bk.ID); err != nil {
			t.Fatal(err)
		}
		if bk, err = b.Get(ctx, bk.ID); err != nil {
			t.Fatal(err)
		}
		return bk
	}
	bk := run()
	if p := wantPart(t, bk, lib.Name, partDone, ""); p.Files != 4 {
		t.Fatalf("part = %+v, want the four tracks", p)
	}
	rows := eventRows(t, ctx, svc, admin, "backup-completed")
	if len(rows) != 1 || !strings.Contains(rows[0].Body, bk.FileName+": the databases, ") || !strings.Contains(rows[0].Body, "; "+lib.Name+", ") {
		t.Fatalf("announced %+v", rows)
	}
	if err := os.Rename(lib.Path, lib.Path+"-away"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(lib.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	wantPart(t, run(), lib.Name, partSkipped, partEmpty)
	rows = eventRows(t, ctx, svc, admin, "backup-failed")
	if len(rows) != 1 || rows[0].Title != "Backup incomplete" || !strings.Contains(rows[0].Body, lib.Name+" was not backed up: its folder is empty where the catalog knows files.") {
		t.Fatalf("announced %+v", rows)
	}
	if err := os.Remove(lib.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(lib.Path+"-away", lib.Path); err != nil {
		t.Fatal(err)
	}
	// Made by hand into a folder on another disk with none of the earlier
	// ones in it, which may be the one its drive is mounted on.
	if err := os.Rename(b.dir, b.dir+"-drive"); err != nil {
		t.Fatal(err)
	}
	b.disk = func(fs.FileInfo) uint64 { return 1 }
	wantPart(t, run(), lib.Name, partDone, "")
	rows = eventRows(t, ctx, svc, admin, "backup-failed")
	if len(rows) != 2 || !slices.ContainsFunc(rows, func(n InboxNotification) bool {
		return n.Title == "Backup incomplete" && strings.HasSuffix(n.Body, ". None of the earlier backups is in the backup folder. Is its drive mounted?")
	}) {
		t.Fatalf("announced %+v", rows)
	}
}

// What a backup leaves out is what a scan leaves out, folder by folder:
// each name the walk knows, holding a real track, is one the catalog does
// not list.
func TestTheWalkPassesOverWhatAScanDoes(t *testing.T) {
	t.Parallel()
	var names []string
	names = append(names, passedOverFolders...)
	for _, n := range passedOverNames {
		if !strings.ContainsAny(n, "\r") && !strings.Contains(n, ".db") && !strings.HasSuffix(n, ".ini") && n != ".ds_store" {
			names = append(names, n)
		}
	}
	names = append(names, ".Trash-1000", ".waxbin-trash")
	ctx, svc, _ := newCatalogFixtureWith(t, catalogFixtureOptions{extra: func(t *testing.T, dir string) {
		raw, err := os.ReadFile(filepath.Join(dir, "amber.flac"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range append([]string{"An Album"}, names...) {
			if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, name, "again.flac"), raw, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "._amber.flac"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}})
	root := svc.Roots.Table()[0].Path
	list, err := listLibrary(ctx, root, nil, func() {})
	if err != nil {
		t.Fatal(err)
	}
	var walked, scanned []string
	for _, f := range list.files {
		walked = append(walked, f.path)
	}
	catalog, err := sql.Open("sqlite", "file:"+filepath.Join(svc.Backups.dataDir, "waxbin.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	rows, err := catalog.QueryContext(ctx, "SELECT CAST(path AS TEXT) FROM file")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		scanned = append(scanned, filepath.ToSlash(rel))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(walked)
	slices.Sort(scanned)
	if !slices.Contains(scanned, "An Album/again.flac") || !slices.Equal(walked, scanned) {
		t.Errorf("a backup takes %v, a scan %v", walked, scanned)
	}
}
