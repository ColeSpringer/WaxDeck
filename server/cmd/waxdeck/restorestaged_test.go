package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/service"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// startedAt runs the start's own order over dataDir, the staged restore
// first, and answers the service with its stop.
func startedAt(t *testing.T, dataDir string) (context.Context, *service.Library, *db.DB, func()) {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	backupDir := filepath.Join(dataDir, "backups")
	staged, err := applyStagedRestore(dataDir, backupDir, log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	store, err := db.Open(ctx, filepath.Join(dataDir, "waxdeck.db"))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := settleStore(ctx, store, staged); err != nil {
		t.Fatal(err)
	}
	group := supervise.NewGroup(log)
	svc, err := service.Open(ctx, service.Config{DataDir: dataDir, BackupDir: backupDir, Logger: log,
		Roots: []service.Root{{Name: "music", Path: filepath.Join(dataDir, "..", "music")}}}, store, group)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	startBackups(ctx, group, svc, staged, log)
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		group.Wait()
		svc.Close()
		store.Close()
	}
	t.Cleanup(stop)
	return ctx, svc, store, stop
}

// newRestoreDirs is a data folder beside a music library.
func newRestoreDirs(t *testing.T) string {
	t.Helper()
	top := t.TempDir()
	for _, dir := range []string{"music", "data"} {
		if err := os.Mkdir(filepath.Join(top, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(top, "data")
}

// madeBackup makes a backup to its end.
func madeBackup(t *testing.T, ctx context.Context, svc *service.Library) service.Backup {
	t.Helper()
	bk, err := svc.Backups.Create(ctx, nil, "manual", &service.BackupPlan{})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); bk.State == "running"; time.Sleep(20 * time.Millisecond) {
		if bk, err = svc.Backups.Get(ctx, bk.ID); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the backup never ended")
		}
	}
	return bk
}

// listed is the backup id as the list has it.
func listed(t *testing.T, ctx context.Context, svc *service.Library, id string) service.Backup {
	t.Helper()
	all, err := svc.Backups.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(b service.Backup) bool { return b.ID == id })
	if at < 0 {
		t.Fatalf("no backup %s among %+v", id, all)
	}
	return all[at]
}

// The database a backup holds was copied while that very backup ran, so
// restored it knows nothing of the backup's end. The start that restores
// puts the backup back as it was listed when it was staged, one whose
// library lies in an earlier backup's archive included.
func TestARestoreKeepsTheBackupItCameFrom(t *testing.T) {
	t.Parallel()
	dataDir := newRestoreDirs(t)
	ctx, svc, store, stop := startedAt(t, dataDir)
	first := madeBackup(t, ctx, svc)
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for name, body := range map[string]string{"music/a.flac": "audio", "manifest.json": `{"formatVersion":1,"kind":"audio",
		"createdAt":"2026-01-02T03:04:05Z","library":"music","folder":"music","files":1,"backup":"` + first.ID + `"}`} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	const audio = "waxdeck-backup-first.audio-music.zip"
	if err := os.WriteFile(filepath.Join(dataDir, "backups", audio), archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if held := listed(t, ctx, svc, first.ID); len(held.Parts) != 2 {
		t.Fatalf("the first backup = %+v, want its library's archive taken in", held)
	}

	// The second backup's library had not changed: it points at the first's.
	second := madeBackup(t, ctx, svc)
	row, err := store.BackupByID(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	var contents map[string]any
	if err := json.Unmarshal([]byte(row.Contents), &contents); err != nil {
		t.Fatal(err)
	}
	contents["parts"] = append(contents["parts"].([]any),
		map[string]any{"kind": "audio", "library": "music", "state": "unchanged", "fileName": audio, "files": 1})
	raw, err := json.Marshal(contents)
	if err != nil {
		t.Fatal(err)
	}
	row.Contents = string(raw)
	if err := store.UpdateBackup(ctx, row); err != nil {
		t.Fatal(err)
	}
	want := listed(t, ctx, svc, second.ID)
	if _, err := svc.Backups.StageRestore(ctx, nil, second.ID); err != nil {
		t.Fatal(err)
	}
	stop()

	ctx, svc, _, _ = startedAt(t, dataDir)
	if got := listed(t, ctx, svc, second.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the restore the backup reads\n%+v\nwant it as it was staged\n%+v", got, want)
	}
}

// An imported archive is no backup the restored database ever heard of.
func TestARestoreKeepsTheImportedBackupItCameFrom(t *testing.T) {
	t.Parallel()
	dataDir := newRestoreDirs(t)
	ctx, svc, _, stop := startedAt(t, dataDir)
	made := madeBackup(t, ctx, svc)
	raw, err := os.ReadFile(filepath.Join(dataDir, "backups", made.FileName))
	if err != nil {
		t.Fatal(err)
	}
	in, err := svc.Backups.Import(ctx, nil, bytes.NewReader(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	want := listed(t, ctx, svc, in.ID)
	if _, err := svc.Backups.StageRestore(ctx, nil, in.ID); err != nil {
		t.Fatal(err)
	}
	stop()

	// The restored database knows its server for the one that wrote it, and
	// when that was: listed until now by when it was uploaded.
	want.Origin = "manual"
	want.CreatedAtNS, want.FinishedAtNS = want.Parts[0].WrittenAtNS, want.Parts[0].WrittenAtNS
	ctx, svc, _, _ = startedAt(t, dataDir)
	if got := listed(t, ctx, svc, in.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the restore the backup reads\n%+v\nwant it as it was staged\n%+v", got, want)
	}
}

// Uploaded to a new host the archive is listed by another id than the run
// that wrote it, which the restored database holds as it was copied, still
// running. That one is no backup cut short, and nobody hears that it was.
func TestARestoreFromAnUploadReportsNoFailure(t *testing.T) {
	t.Parallel()
	oldDir := newRestoreDirs(t)
	ctx, svc, _, stop := startedAt(t, oldDir)
	made := madeBackup(t, ctx, svc)
	raw, err := os.ReadFile(filepath.Join(oldDir, "backups", made.FileName))
	if err != nil {
		t.Fatal(err)
	}
	stop()
	dataDir := newRestoreDirs(t)
	ctx, svc, _, stop = startedAt(t, dataDir)
	in, err := svc.Backups.Import(ctx, nil, bytes.NewReader(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Backups.StageRestore(ctx, nil, in.ID); err != nil {
		t.Fatal(err)
	}
	stop()
	ctx, svc, store, _ := startedAt(t, dataDir)
	all, err := svc.Backups.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].ID != in.ID || all[0].State != "done" || all[0].Origin != "manual" {
		t.Fatalf("backups = %+v, want the one restored from alone", all)
	}
	if ended, err := store.ListAudit(ctx, db.AuditFilter{Action: "backup.finish"}, 0, 5); err != nil || len(ended) != 0 {
		t.Fatalf("ends on the record = %+v, %v; want none", ended, err)
	}
}

// A marker that says nothing of the backup, one written by hand, restores
// all the same and puts nothing back.
func TestAMarkerWithoutTheBackupStillRestores(t *testing.T) {
	t.Parallel()
	dataDir := newRestoreDirs(t)
	ctx, svc, _, stop := startedAt(t, dataDir)
	made := madeBackup(t, ctx, svc)
	stop()
	marker, err := json.Marshal(map[string]string{"backupId": made.ID, "fileName": made.FileName})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "restore-staged.json"), marker, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, _, store, _ := startedAt(t, dataDir)
	row, err := store.BackupByID(ctx, made.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "failed" || row.Error != "interrupted by a server restart" {
		t.Fatalf("the backup's row = %+v, want it as the restored database had it", row)
	}
}

// A backup can be staged once its databases have landed, hours before its
// libraries have. The start that restores it ends it as any the stop cut
// short, and never makes it again over the archive it came from.
func TestABackupStagedWhileItRanEndsWithTheRestart(t *testing.T) {
	t.Parallel()
	dataDir := newRestoreDirs(t)
	ctx, svc, store, stop := startedAt(t, dataDir)
	bk := madeBackup(t, ctx, svc)
	const landed = "waxdeck-backup-landed.audio-books.zip"
	if err := os.WriteFile(filepath.Join(dataDir, "backups", landed), []byte("an archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	row, err := store.BackupByID(ctx, bk.ID)
	if err != nil {
		t.Fatal(err)
	}
	var contents map[string]any
	if err := json.Unmarshal([]byte(row.Contents), &contents); err != nil {
		t.Fatal(err)
	}
	contents["parts"] = append(contents["parts"].([]any),
		map[string]any{"kind": "audio", "library": "books", "state": "done", "fileName": landed, "sizeBytes": len("an archive")},
		map[string]any{"kind": "audio", "library": "music", "state": "pending"})
	raw, err := json.Marshal(contents)
	if err != nil {
		t.Fatal(err)
	}
	row.Contents, row.State, row.FinishedAtNS = string(raw), "running", 0
	if err := store.UpdateBackup(ctx, row); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Backups.StageRestore(ctx, nil, bk.ID); err != nil {
		t.Fatal(err)
	}
	stop()
	archive := filepath.Join(dataDir, "backups", bk.FileName)
	was, err := os.Stat(archive)
	if err != nil {
		t.Fatal(err)
	}

	ctx, svc, _, _ = startedAt(t, dataDir)
	got := listed(t, ctx, svc, bk.ID)
	states := map[string]string{}
	for _, p := range got.Parts {
		states[p.Kind+p.Library] = p.State
	}
	if want := map[string]string{"databases": "done", "audiobooks": "done", "audiomusic": "canceled"}; got.State != "failed" ||
		got.Error != "interrupted by a server restart" || got.FinishedAtNS == 0 || !reflect.DeepEqual(states, want) {
		t.Errorf("the backup reads %s (%s), its parts %v, want it failed by the restart, its parts %v", got.State, got.Error, states, want)
	}
	if next := madeBackup(t, ctx, svc); next.State != "done" {
		t.Errorf("the next backup ended %s: %s", next.State, next.Error)
	}
	_ = svc.Backups.Run(ctx, bk.ID)
	if now, err := os.Stat(archive); err != nil || !os.SameFile(was, now) || !now.ModTime().Equal(was.ModTime()) {
		t.Errorf("the archive restored from was written again (%v)", err)
	}
}
