package api

import (
	"archive/zip"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// putLibraryArchive puts a library's archive of one run in the backup
// folder: its files by their path in the library, then the manifest.
func putLibraryArchive(t *testing.T, dir, run, library string, files map[string][]byte) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "waxdeck-backup-20260102-030405.audio-"+library+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	add := func(name string, body []byte) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range files {
		add(library+"/"+name, body)
	}
	add("manifest.json", []byte(`{"formatVersion":1,"kind":"audio","createdAt":"2026-01-02T03:04:05Z","backup":"`+run+
		`","library":"`+library+`","folder":"`+library+`"}`))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

// Files go back through the API as one task at a time that says what each
// library got, every refusal has its code, and none of it is a member's.
func TestRestoreBackupFiles(t *testing.T) {
	t.Parallel()
	backups := t.TempDir()
	h := newHarnessWith(t, func(c *service.Config) { c.BackupDir = backups })
	files := map[string][]byte{}
	if err := filepath.WalkDir(h.library, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(h.library, path)
		if err == nil {
			files[filepath.ToSlash(rel)], err = os.ReadFile(path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	gone := ""
	for name := range files {
		gone = name
	}
	const run = "bu-01JZX5N8QW3F4V9T2B7KD3M9R6"
	putLibraryArchive(t, backups, run, "lib", files)
	putLibraryArchive(t, backups, run, "old", map[string][]byte{"a.flac": []byte("a")})
	putLibraryArchive(t, backups, run, "lost", map[string][]byte{"a.flac": []byte("a")})
	list := decodeStatus[BackupList](t, get(t, h.ts, "/api/v1/admin/backups", h.token), 200, "the backups")
	if len(list.Backups) != 1 || list.Backups[0].Id != run {
		t.Fatalf("backups = %+v, want the one put in the folder", list.Backups)
	}
	if err := os.Remove(filepath.Join(backups, "waxdeck-backup-20260102-030405.audio-lost.zip")); err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/admin/backups/" + run + "/restore-files"
	ask := func(targets ...map[string]any) map[string]any { return map[string]any{"libraries": targets} }
	lib := map[string]any{"library": "lib"}

	refused := func(what string, status int, code, reason string, body any) {
		t.Helper()
		e := decodeStatus[Error](t, h.postJSON(t, path, body), status, what)
		got := ""
		if e.Params != nil {
			got = (*e.Params)["reason"]
		}
		if string(e.Code) != code || got != reason {
			t.Errorf("%s = %+v, want %s %q", what, e, code, reason)
		}
	}
	refused("no libraries", 400, "invalid-request", "", ask())
	refused("a library the backup has none of", 409, "conflict", "", ask(map[string]any{"library": "films"}))
	refused("an archive that is gone", 404, "not-found", "", ask(map[string]any{"library": "lost"}))
	refused("a library this server has not", 409, "conflict", "no-library", ask(map[string]any{"library": "old"}))
	refused("a target there is not", 400, "invalid-request", "", ask(map[string]any{"library": "lib", "into": "films"}))
	refused("two into one", 400, "invalid-request", "", ask(lib, map[string]any{"library": "old", "into": "lib"}))
	wantStatus(t, h.postJSON(t, "/api/v1/admin/backups/bu-01JZX5N8QW3F4V9T2B7KDEAAAA/restore-files", ask(lib)), 404, "no such backup")

	wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{"username": "listener", "password": "long-enough-pw"}), 201, "create a member")
	member := loginAs(t, h.ts, "listener", "long-enough-pw").Token
	wantStatus(t, reqAs(t, h, "POST", path, member, ask(lib)), 403, "a member's restore")

	aside := h.library + "-aside"
	if err := os.Rename(h.library, aside); err != nil {
		t.Fatal(err)
	}
	refused("a folder that is gone", 409, "conflict", "library-unreachable", ask(lib))
	if err := os.Rename(aside, h.library); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(h.library, 0o555); err != nil {
			t.Fatal(err)
		}
		refused("a folder that takes no files", 409, "storage-unwritable", "", ask(lib))
		if err := os.Chmod(h.library, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pid := decode[Libraries](t, get(t, h.ts, "/api/v1/libraries", h.token)).Libraries[0].Pid
	readOnly := func(on bool) {
		t.Helper()
		wantStatus(t, h.putJSON(t, "/api/v1/libraries/"+pid+"/read-only", map[string]any{"readOnly": on}), 200, "read-only")
	}
	readOnly(true)
	refused("a read-only library", 409, "read-only", "", ask(lib))
	readOnly(false)

	if err := os.Remove(filepath.Join(h.library, filepath.FromSlash(gone))); err != nil {
		t.Fatal(err)
	}
	task := decodeStatus[ToolTask](t, h.postJSON(t, path, ask(lib)), 202, "restore")
	if task.Type != "restore-files" || task.State != "queued" || deref(task.ItemTitle) != "lib" {
		t.Fatalf("the restore = %+v, want a queued restore-files task of lib", task)
	}
	refused("a second restore", 409, "conflict", "task-running", ask(lib))
	for h.svc.Tools.DrainLongToolTasks(context.Background()) {
	}
	done := decodeStatus[ToolTask](t, get(t, h.ts, "/api/v1/tools/tasks/"+task.Id, h.token), 200, "the restore task")
	if done.State != "done" || done.Summary == nil {
		t.Fatalf("the restore = %+v, want it done with a summary", done)
	}
	sum := *done.Summary
	libs, _ := sum["libraries"].([]any)
	if sum["backup"] != run || len(libs) != 1 {
		t.Fatalf("summary = %v, want the backup and the one library", sum)
	}
	got, _ := libs[0].(map[string]any)
	want := map[string]any{"library": "lib", "into": "lib", "files": float64(len(files)), "restored": 1.0,
		"kept": float64(len(files) - 1), "failed": 0.0, "scanStarted": true}
	if !jsonEqual(got, want) {
		t.Errorf("the library's report = %v, want %v", got, want)
	}
	if back, err := os.ReadFile(filepath.Join(h.library, filepath.FromSlash(gone))); err != nil || string(back) != string(files[gone]) {
		t.Errorf("%s came back as %d bytes (%v), want %d", gone, len(back), err, len(files[gone]))
	}
}
