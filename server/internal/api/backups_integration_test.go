package api

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// postBare posts with no body at all, as a client asking for the default
// does.
func (h *harness) postBare(t *testing.T, path string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// answered is a response's body, its status checked.
func answered[T any](t *testing.T, resp *http.Response, want int, what string) T {
	t.Helper()
	if resp.StatusCode != want {
		t.Fatalf("%s status = %d, want %d", what, resp.StatusCode, want)
	}
	return decode[T](t, resp)
}

// ranBackup makes a backup through the API, with no body when body is nil,
// runs it and answers it as the API then lists it.
func (h *harness) ranBackup(t *testing.T, body map[string]any) Backup {
	t.Helper()
	var resp *http.Response
	if body == nil {
		resp = h.postBare(t, "/api/v1/admin/backups")
	} else {
		resp = h.postJSON(t, "/api/v1/admin/backups", body)
	}
	started := answered[Backup](t, resp, 202, "create a backup")
	if started.State != "running" || started.Parts == nil || (*started.Parts)[0].State != "pending" {
		t.Fatalf("started = %+v, want it running with nothing saved yet", started)
	}
	if err := h.svc.Backups.Run(context.Background(), started.Id); err != nil {
		t.Fatal(err)
	}
	return decode[Backup](t, get(t, h.ts, "/api/v1/admin/backups/"+started.Id, h.token))
}

// A backup takes the libraries its plan names, each as an archive the same
// route serves, and what it can take and what is saved round-trip.
func TestABackupWithALibrary(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	c := decode[BackupComponents](t, get(t, h.ts, "/api/v1/admin/backups/components", h.token))
	if len(c.Libraries) != 1 || c.Libraries[0].Name != "lib" || c.Libraries[0].Path != h.library || !c.FolderWritable ||
		c.DatabasesBytes == 0 || c.DatabasesNeedBytes < c.DatabasesBytes || c.FreeBytes == nil {
		t.Fatalf("components = %+v", c)
	}

	bk := h.ranBackup(t, map[string]any{"libraries": []string{"lib"}, "audioCompression": "none"})
	if bk.State != "done" || len(*bk.Parts) != 2 {
		t.Fatalf("backup = %+v", bk)
	}
	part := (*bk.Parts)[1]
	if part.Kind != "audio" || *part.Library != "lib" || part.State != "done" || *part.Files == 0 || *part.Compression != "none" || part.WrittenAt == nil {
		t.Fatalf("part = %+v", part)
	}
	resp := get(t, h.ts, "/api/v1/admin/backups/"+bk.Id+"/archive?library="+url.QueryEscape("lib"), h.token)
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 || int64(len(raw)) != *part.SizeBytes || !strings.Contains(resp.Header.Get("Content-Disposition"), *part.FileName) {
		t.Fatalf("archive: %d, %d bytes, %v, %v", resp.StatusCode, len(raw), resp.Header, err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File[:len(zr.File)-1] {
		if !strings.HasPrefix(f.Name, "lib/") || f.Method != zip.Store {
			t.Fatalf("entry %s, method %d", f.Name, f.Method)
		}
	}
	if last := zr.File[len(zr.File)-1].Name; last != "manifest.json" {
		t.Fatalf("the last entry is %s", last)
	}

	wantStatus(t, get(t, h.ts, "/api/v1/admin/backups/"+bk.Id+"/archive?library=books", h.token), 409, "an archive it does not hold")
	wantStatus(t, h.postJSON(t, "/api/v1/admin/backups", map[string]any{"libraries": []string{"books"}}), 400, "a library there is not")
	wantStatus(t, h.postJSON(t, "/api/v1/admin/backups", map[string]any{"databaseCompression": "zstd"}), 400, "a preset there is not")

	wantStatus(t, h.deleteReq(t, "/api/v1/admin/backups/"+bk.Id+"?library=lib"), 204, "delete the library's archive")
	bk = decode[Backup](t, get(t, h.ts, "/api/v1/admin/backups/"+bk.Id, h.token))
	if (*bk.Parts)[0].State != "done" || (*bk.Parts)[1].State != "removed" {
		t.Fatalf("parts = %+v, want the library's archive gone and the databases there", *bk.Parts)
	}
}

// The plan is saved with the settings, and followed by a backup that names
// none.
func TestTheBackupPlanIsSaved(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	st := decode[AdminSettings](t, get(t, h.ts, "/api/v1/admin/settings", h.token))
	if p := st.BackupPlan; p == nil || len(*p.Libraries) != 0 || *p.DatabaseCompression != "balanced" || *p.AudioCompression != "none" || *st.BackupAudioKeepCount != 1 || *st.BackupAudioKeepBytes != 0 {
		t.Fatalf("settings = %+v, want databases only and one copy of a library", st)
	}
	resp := h.putJSON(t, "/api/v1/admin/settings", map[string]any{
		"backupPlan": map[string]any{"libraries": []string{"lib"}, "databaseCompression": "fast"}, "backupAudioKeepCount": 2,
	})
	wantStatus(t, resp, 200, "save the plan")
	if bk := h.ranBackup(t, nil); len(*bk.Parts) != 2 || *(*bk.Parts)[0].Compression != "fast" {
		t.Fatalf("backup = %+v, want the saved plan followed", bk)
	}
	if bk := h.ranBackup(t, map[string]any{}); len(*bk.Parts) != 1 || *(*bk.Parts)[0].Compression != "balanced" {
		t.Fatalf("backup = %+v, want its own empty plan, with the defaults", bk)
	}
	wantStatus(t, h.putJSON(t, "/api/v1/admin/settings", map[string]any{"backupPlan": map[string]any{"libraries": []string{"typo"}}}), 400, "a library there is not")
	wantStatus(t, h.putJSON(t, "/api/v1/admin/settings", map[string]any{"backupAudioKeepCount": -1}), 400, "fewer than none kept")
}

// A backup not begun is canceled at once, and a member can do none of it.
func TestBackupsAreTheAdministrators(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := answered[Backup](t, h.postBare(t, "/api/v1/admin/backups"), 202, "create a backup").Id
	wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{"username": "sam", "password": testPassword}), 201, "create sam")
	sam := loginAs(t, h.ts, "sam", testPassword).Token
	for _, path := range []string{"/components", "", "/" + id} {
		wantStatus(t, get(t, h.ts, "/api/v1/admin/backups"+path, sam), 403, "a member reading "+path)
	}
	if bk := answered[Backup](t, h.postBare(t, "/api/v1/admin/backups/"+id+"/cancel"), 200, "cancel"); bk.State != "canceled" || bk.CancelRequested != nil {
		t.Fatalf("canceled = %+v", bk)
	}
}
