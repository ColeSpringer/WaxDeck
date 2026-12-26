package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/oklog/ulid/v2"
)

// archivedFile is a file as an archive keeps it, name its whole name there.
type archivedFile struct {
	name string
	body []byte
	at   time.Time
	mode fs.FileMode
}

// filesUnder reads dir as a library's archive would hold it.
func filesUnder(t *testing.T, dir, folder string) []archivedFile {
	t.Helper()
	var out []archivedFile
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		out = append(out, archivedFile{name: folder + "/" + filepath.ToSlash(rel), body: body, at: info.ModTime()})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// writeLibraryArchive writes a library's archive into the backup folder:
// its files under folder, then the manifest.
func writeLibraryArchive(t *testing.T, b *Backups, name, library, folder string, method uint16, files []archivedFile, partRead ...string) {
	t.Helper()
	if err := os.MkdirAll(b.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(b.archivePath(name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for _, h := range files {
		hdr := &zip.FileHeader{Name: h.name, Method: method, Modified: h.at}
		if h.mode != 0 {
			hdr.SetMode(h.mode)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(h.body); err != nil {
			t.Fatal(err)
		}
	}
	w, err := zw.Create(archiveEntryManifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(w).Encode(backupManifest{FormatVersion: backupFormatVersion, Kind: partAudio,
		CreatedAt: time.Now().UTC().Format(time.RFC3339), Library: library, Folder: folder, Files: len(files), PartRead: respell(partRead, spelled)}); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(zw.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
}

// holdBackup records a backup holding the archives, by library.
func holdBackup(t *testing.T, b *Backups, archives map[string]string) Backup {
	t.Helper()
	bk := Backup{ID: PrefixBackup + "-" + ulid.Make().String(), State: backupStateDone, Origin: originManual,
		FileName: "waxdeck-backup-test.zip", CreatedAtNS: time.Now().UnixNano()}
	for _, library := range slices.Sorted(maps.Keys(archives)) {
		size := int64(0)
		if info, err := os.Stat(b.archivePath(archives[library])); err == nil {
			size = info.Size()
		}
		bk.Parts = append(bk.Parts, BackupPart{Kind: partAudio, Library: library, State: partDone,
			FileName: archives[library], SizeBytes: size})
	}
	if err := b.db.InsertBackup(context.Background(), bk.row()); err != nil {
		t.Fatal(err)
	}
	return bk
}

// backedUp archives the fixture's library "lib" as it stands and answers
// its folder and the backup.
func backedUp(t *testing.T, svc *Library, method uint16) (dir string, bk Backup) {
	t.Helper()
	dir = svc.Roots.Table()[0].Path
	writeLibraryArchive(t, svc.Backups, "waxdeck-backup-test.audio-lib.zip", "lib", "lib", method, filesUnder(t, dir, "lib"))
	return dir, holdBackup(t, svc.Backups, map[string]string{"lib": "waxdeck-backup-test.audio-lib.zip"})
}

// restoreAsked queues a restore of the libraries, each into its own.
func restoreAsked(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string, libraries ...string) ToolTaskDTO {
	t.Helper()
	var asked []FilesRestore
	for _, l := range libraries {
		asked = append(asked, FilesRestore{Library: l})
	}
	task, err := svc.Backups.StartRestoreFiles(ctx, uc, id, asked)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// restored runs the queued restore to its end and answers the task and its
// report.
func restored(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) (ToolTaskDTO, restoreFilesSummary) {
	t.Helper()
	for svc.Tools.drainToolTasksAt(ctx, longDrain, time.Now().Add(time.Hour).UnixNano()) {
	}
	return restoreTask(t, ctx, svc, uc, id)
}

func restoreTask(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, id string) (ToolTaskDTO, restoreFilesSummary) {
	t.Helper()
	task, err := svc.Tools.GetToolTaskFor(ctx, uc, id)
	if err != nil {
		t.Fatal(err)
	}
	var sum restoreFilesSummary
	if err := json.Unmarshal([]byte(marshalJSON(task.Summary)), &sum); err != nil {
		t.Fatal(err)
	}
	return task, sum
}

// wantCounts checks one library's report.
func wantCounts(t *testing.T, r fileRestoreReport, files, restored, kept, failed int) {
	t.Helper()
	if r.FileRestoreCounts == nil {
		t.Fatalf("%s was never worked on, want %d restored", r.Library, restored)
	}
	if c := *r.FileRestoreCounts; c.Files != files || c.Restored != restored || c.Kept != kept || c.Failed != failed {
		t.Fatalf("%s = %+v, want %d files, %d restored, %d kept, %d failed", r.Library, c, files, restored, kept, failed)
	}
}

// wantNoLeftovers fails on a temporary file a restore left under dir.
func wantNoLeftovers(t *testing.T, dir string) {
	t.Helper()
	for _, f := range filesUnder(t, dir, "") {
		if strings.Contains(f.name, restoreTempPrefix) {
			t.Errorf("%s was left behind", f.name)
		}
	}
}

// waitForScans waits until no scan runs.
func waitForScans(t *testing.T, ctx context.Context, svc *Library) {
	t.Helper()
	waitLong(t, func() bool {
		jobs, err := svc.lib.Jobs(ctx, 50)
		return err == nil && !slices.ContainsFunc(jobs, func(j *model.Job) bool { return j.State == model.JobRunning })
	}, "a scan still runs")
}

func scanNow(t *testing.T, ctx context.Context, svc *Library) {
	t.Helper()
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
}

func titled(t *testing.T, ctx context.Context, svc *Library, title string) *model.ItemView {
	t.Helper()
	items := itemsTitled(t, ctx, svc, title)
	if len(items) != 1 {
		t.Fatalf("%d items titled %s, want one", len(items), title)
	}
	return items[0]
}

// A track deleted from the disk comes back as the item it was, and what is
// there stays byte for byte, the file that differs from the archive's too.
func TestRestoringFilesBringsADeletedTrackBack(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir := svc.Roots.Table()[0].Path
	old := time.Date(2019, 5, 6, 7, 8, 9, 0, time.UTC)
	gone, changed := filepath.Join(dir, "amber.flac"), filepath.Join(dir, "basalt.flac")
	if err := os.Chtimes(gone, old, old); err != nil {
		t.Fatal(err)
	}
	was, err := os.ReadFile(gone)
	if err != nil {
		t.Fatal(err)
	}
	_, bk := backedUp(t, svc, zip.Store)
	pid := titled(t, ctx, svc, "Amber Waves").PID

	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	retagged, err := os.ReadFile(filepath.Join(dir, "cobalt.flac"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(changed, retagged, 0o644); err != nil {
		t.Fatal(err)
	}
	scanNow(t, ctx, svc)
	if it := titled(t, ctx, svc, "Amber Waves"); it.State != model.StateMissing {
		t.Fatalf("the deleted track is %s, want it missing", it.State)
	}
	before := filesUnder(t, dir, "")

	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	if task.Type != taskTypeRestoreFiles || task.State != taskStateQueued || task.ItemTitle != "lib" ||
		task.Summary["backup"] != bk.ID || task.Summary["fileName"] != bk.FileName {
		t.Fatalf("the queued task = %+v, want it to name the backup and the library", task)
	}
	if _, queued := restoreTask(t, ctx, svc, uc, task.ID); len(queued.Libraries) != 1 || queued.Libraries[0].Into != "lib" ||
		queued.Libraries[0].FileRestoreCounts != nil {
		t.Fatalf("the queued task's libraries = %+v, want lib with nothing counted yet", queued.Libraries)
	}
	phases := map[string]string{}
	svc.Tools.activityHook = func(_ string, a ToolTaskActivity) { phases[a.Phase] = a.ItemTitle }
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	if !maps.Equal(phases, map[string]string{"restoring": "lib"}) {
		t.Errorf("activity = %v, want it restoring lib", phases)
	}
	wantCounts(t, sum.Libraries[0], 4, 1, 3, 0)
	if sum.Libraries[0].ScanStarted == nil || !*sum.Libraries[0].ScanStarted {
		t.Errorf("no scan followed: %+v", sum.Libraries[0])
	}
	waitForScans(t, ctx, svc)
	if it := titled(t, ctx, svc, "Amber Waves"); it.PID != pid || it.State != model.StatePresent {
		t.Fatalf("after the scan the track is %s, %s, want %s present", it.PID, it.State, pid)
	}
	loc, err := svc.paths.Locate(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(loc.Path); err != nil || !bytes.Equal(got, was) {
		t.Fatalf("the track plays %d bytes (%v), want the %d it was", len(got), err, len(was))
	}
	if info, err := os.Stat(gone); err != nil || !info.ModTime().Equal(old) {
		t.Errorf("the restored file's time = %v (%v), want the archive's %v", info.ModTime(), err, old)
	}
	after := filesUnder(t, dir, "")
	for _, b := range before {
		if !slices.ContainsFunc(after, func(a archivedFile) bool {
			return a.name == b.name && bytes.Equal(a.body, b.body) && a.at.Equal(b.at)
		}) {
			t.Errorf("%s is not as it was", b.name)
		}
	}
	if len(after) != len(before)+1 {
		t.Errorf("%d files after, want %d", len(after), len(before)+1)
	}
	detail := waitForAudit(t, ctx, svc, "backup.restore-files")
	libs, _ := detail["libraries"].([]any)
	if len(libs) != 1 || detail["task"] != task.ID || detail["state"] != taskStateDone {
		t.Fatalf("audit = %v, want the task's end", detail)
	}
	if l, _ := libs[0].(map[string]any); l["library"] != "lib" || l["restored"] != float64(1) || l["kept"] != float64(3) {
		t.Errorf("audit = %v, want what each library got", detail)
	}
	waitForInbox(t, ctx, svc, uc, "job-finished")
}

// A new disk: the folder stands empty, which the catalog calls out of
// reach, and everything comes back, from a deflated archive too.
func TestRestoringIntoAnEmptyFolder(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	album := filepath.Join(svc.Roots.Table()[0].Path, "Signal Garden", "CD1")
	if err := os.MkdirAll(album, 0o755); err != nil {
		t.Fatal(err)
	}
	// A name from before UTF-8 is a name like any other.
	latin := "caf\xe9.txt"
	if err := os.WriteFile(filepath.Join(album, latin), []byte("notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir, bk := backedUp(t, svc, zip.Deflate)
	want := filesUnder(t, dir, "")
	pid := titled(t, ctx, svc, "Delta Groove").PID
	for _, name := range []string{"amber.flac", "basalt.flac", "cobalt.flac", "delta.flac", "Signal Garden"} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Logf("scanning the empty folder: %v", err)
	}
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	wantCounts(t, sum.Libraries[0], 5, 5, 0, 0)
	got := filesUnder(t, dir, "")
	if len(got) != len(want) {
		t.Fatalf("%d files came back, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].name != want[i].name || !bytes.Equal(got[i].body, want[i].body) || !got[i].at.Equal(want[i].at.Truncate(time.Second)) {
			t.Errorf("%q came back as %q at %v, want it at %v", want[i].name, got[i].name, got[i].at, want[i].at)
		}
	}
	if info, err := os.Stat(filepath.Join(dir, "amber.flac")); err != nil || info.Mode().Perm()&0o044 == 0 {
		t.Errorf("the restored file's mode = %v (%v), want others able to read it", info.Mode(), err)
	}
	waitForScans(t, ctx, svc)
	if it := titled(t, ctx, svc, "Delta Groove"); it.PID != pid || it.State != model.StatePresent {
		t.Fatalf("after the scan the track is %s, %s, want %s present", it.PID, it.State, pid)
	}
}

// A zip somebody hands the server names what it likes: nothing is written
// outside the library, and what is good of it comes back.
func TestARestoreWritesNothingOutsideTheLibrary(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir := svc.Roots.Table()[0].Path
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	body := []byte("planted")
	files := []archivedFile{
		{name: "lib/../../climbed.flac", body: body},
		{name: "../climbed.flac", body: body},
		{name: "/" + filepath.ToSlash(outside) + "/absolute.flac", body: body},
		{name: "other/elsewhere.flac", body: body},
		{name: "lib/linked/through.flac", body: body},
		{name: "lib/linked/deeper/through.flac", body: body},
		{name: "lib/new/", mode: fs.ModeDir | 0o755},
		{name: "lib/link.flac", body: []byte("/etc/passwd"), mode: fs.ModeSymlink | 0o777},
		{name: "lib/good/track.flac", body: body},
	}
	writeLibraryArchive(t, svc.Backups, "waxdeck-backup-bad.zip", "lib", "lib", zip.Store, files)
	bk := holdBackup(t, svc.Backups, map[string]string{"lib": "waxdeck-backup-bad.zip"})
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	wantCounts(t, sum.Libraries[0], 7, 1, 0, 6)
	for _, f := range sum.Libraries[0].Failures {
		if f.Name == "" || f.Error == "" {
			t.Errorf("a failure that does not say what or why: %+v", f)
		}
	}
	if len(sum.Libraries[0].Failures) != 6 {
		t.Errorf("failures = %+v, want all six", sum.Libraries[0].Failures)
	}
	if left := filesUnder(t, outside, ""); len(left) != 0 {
		t.Errorf("written outside the library: %+v", left)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(dir), "climbed.flac")); err == nil {
		t.Error("a name climbed out of the library")
	}
	if _, err := os.Lstat(filepath.Join(dir, "link.flac")); err == nil {
		t.Error("a link in the zip was made")
	}
	if got, err := os.ReadFile(filepath.Join(dir, "good", "track.flac")); err != nil || !bytes.Equal(got, body) {
		t.Errorf("the good file = %q, %v", got, err)
	}
}

// One damaged copy and one folder that refuses are counted, and the rest
// come back.
func TestAFileThatFailsDoesNotStopTheRest(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes into any folder")
	}
	ctx, svc, uc := newCatalogFixture(t)
	dir := svc.Roots.Table()[0].Path
	for _, d := range []string{"closed", "open"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("n", 300) + ".flac"
	files := []archivedFile{
		{name: "lib/closed/a.flac", body: []byte("refused")},
		{name: "lib/open/damaged.flac", body: []byte("DAMAGED-COPY")},
		{name: "lib/open/" + long, body: []byte("too long")},
		{name: "lib/open/z.flac", body: []byte("fine")},
	}
	const name = "waxdeck-backup-rot.zip"
	writeLibraryArchive(t, svc.Backups, name, "lib", "lib", zip.Store, files)
	path := svc.Backups.archivePath(name)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(raw, []byte("DAMAGED-COPY"), []byte("DAMAGED-XXXX"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "closed"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "closed"), 0o755) })
	bk := holdBackup(t, svc.Backups, map[string]string{"lib": name})
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	wantCounts(t, sum.Libraries[0], 4, 1, 0, 3)
	why := map[string]string{}
	for _, f := range sum.Libraries[0].Failures {
		why[f.Name] = f.Error
	}
	want := map[string]string{
		"closed/a.flac": "permission denied", "open/damaged.flac": "its copy in the archive is damaged", "open/" + long: "file name too long",
	}
	if !maps.Equal(why, want) {
		t.Errorf("failures = %v, want %v", why, want)
	}
	wantNoLeftovers(t, dir)
}

// A file the backup could read only the start of says so in the manifest
// alone, its sum being right for that start: it is never written, and one
// the library still has stays.
func TestAFileReadInPartIsNotPutBack(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir := svc.Roots.Table()[0].Path
	writeLibraryArchive(t, svc.Backups, "waxdeck-backup-part.zip", "lib", "lib", zip.Store, []archivedFile{
		{name: "lib/amber.flac", body: []byte("fLaC")},
		{name: "lib/old/cut.flac", body: []byte("fLaC")},
		{name: "lib/old/caf\xe9.flac", body: []byte("fLaC")},
		{name: "lib/old/whole.flac", body: []byte("whole")},
	}, "amber.flac", "old/cut.flac", "old/caf\xe9.flac")
	bk := holdBackup(t, svc.Backups, map[string]string{"lib": "waxdeck-backup-part.zip"})
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	wantCounts(t, sum.Libraries[0], 4, 1, 1, 2)
	for _, f := range sum.Libraries[0].Failures {
		if f.Error != "the backup holds only the start of it" {
			t.Errorf("%s failed for %q", f.Name, f.Error)
		}
	}
	if got := filesUnder(t, filepath.Join(dir, "old"), "old"); len(got) != 1 || got[0].name != "old/whole.flac" {
		t.Errorf("written: %+v, want the whole one alone", got)
	}
}

// A library with no room for what it lacks fails before a byte is written,
// saying how much it takes, and the asker's inbox says so.
func TestARestoreWithNoRoomWritesNothing(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := backedUp(t, svc, zip.Store)
	if err := os.Remove(filepath.Join(dir, "amber.flac")); err != nil {
		t.Fatal(err)
	}
	svc.Backups.free = func(at string) (int64, bool) {
		if at != dir {
			t.Errorf("asked for the room in %s, want the library's", at)
		}
		return 1000, true
	}
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	done, _ := restored(t, ctx, svc, uc, task.ID)
	need, _ := strconv.ParseInt(done.ErrorParams["needBytes"], 10, 64)
	if done.State != taskStateFailed || done.ErrorCode != string(KindStorageFull) || done.ErrorParams["freeBytes"] != "1000" ||
		need <= 1000 || done.ErrorParams["library"] != "lib" || !strings.Contains(done.Error, "lib") {
		t.Fatalf("the task = %+v, want it failed for want of room", done)
	}
	if n := len(filesUnder(t, dir, "")); n != 3 {
		t.Errorf("%d files in the library, want the 3 there were", n)
	}
	if row := waitForInbox(t, ctx, svc, uc, "tool-task-failed"); row.Title != "File restore failed: lib" {
		t.Errorf("inbox = %+v, want the restore named", row)
	}
	if d := waitForAudit(t, ctx, svc, "backup.restore-files"); d["state"] != taskStateFailed || d["error"] == nil {
		t.Errorf("audit = %v, want the failure", d)
	}
}

// bigLibrary archives three files of several reads each, a, b and c, that
// the library lacks.
func bigLibrary(t *testing.T, svc *Library) (dir string, bk Backup) {
	t.Helper()
	dir = svc.Roots.Table()[0].Path
	var files []archivedFile
	for _, name := range []string{"a", "b", "c"} {
		files = append(files, archivedFile{name: "lib/big/" + name + ".bin", body: bytes.Repeat([]byte(name), 5<<20)})
	}
	writeLibraryArchive(t, svc.Backups, "waxdeck-backup-big.zip", "lib", "lib", zip.Store, files)
	return dir, holdBackup(t, svc.Backups, map[string]string{"lib": "waxdeck-backup-big.zip"})
}

// midFile runs do once, as the restore has read part of its nth file.
func midFile(svc *Library, nth int, do func()) {
	ran := false
	svc.Tools.activityHook = func(_ string, a ToolTaskActivity) {
		if !ran && a.ItemsDone == nth-1 && a.BytesDone > 0 && a.BytesDone < a.BytesTotal {
			ran = true
			do()
		}
	}
}

// A cancel stops inside a file, takes away what it had of it, and leaves
// what is back.
func TestACanceledRestoreStopsInsideAFile(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := bigLibrary(t, svc)
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	midFile(svc, 2, func() {
		if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, task.ID); err != nil {
			t.Error(err)
		}
	})
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateCanceled {
		t.Fatalf("the task ended %s: %s, want it canceled", done.State, done.Error)
	}
	wantCounts(t, sum.Libraries[0], 3, 1, 0, 0)
	if got := filesUnder(t, filepath.Join(dir, "big"), ""); len(got) != 1 || len(got[0].body) != 5<<20 {
		t.Errorf("%d files in the folder, want the whole one that was back", len(got))
	}
	if d := waitForAudit(t, ctx, svc, "backup.restore-files"); d["state"] != taskStateCanceled {
		t.Errorf("audit = %v, want the cancel", d)
	}
	if rows := inboxOf(t, ctx, svc, uc, "tool-task-failed"); len(rows) > 0 {
		t.Errorf("a cancel told the inbox: %+v", rows)
	}
	// The archive can go now.
	if err := svc.Backups.Delete(ctx, uc, bk.ID, ""); err != nil {
		t.Errorf("deleting the backup after the cancel: %v", err)
	}
}

// An archive a restore did not bring all files back from stays while the
// library lacks one of them, however few: a new disk that takes no name
// with a question mark in it. It goes once they are back.
func TestABackupAfterARestoreThatLeftFilesOut(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	a := withMusic(t, svc.Backups)
	for i := range 40 {
		put(t, a.music, fmt.Sprintf("Artist/Other/%02d.flac", i), fmt.Sprint("song ", i))
	}
	put(t, a.music, "Artist/Live/1.flac", "live one")
	put(t, a.music, "Artist/Live/2.flac", "live two")
	bk := a.back(t, "music")
	first := wantPart(t, bk, "music", partDone, "").FileName
	if err := os.RemoveAll(a.music); err != nil {
		t.Fatal(err)
	}
	inTheWay := filepath.Join(a.music, "Artist/Live")
	put(t, a.music, "Artist/Live", "in the way")
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "music")
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	wantCounts(t, sum.Libraries[0], 45, 43, 0, 2)
	os.Remove(inTheWay)
	put(t, a.music, "Artist/Live/1.flac", "live one")
	one := a.back(t, "music")
	if words := one.missed(); !strings.HasPrefix(words, "music lacks 1 file its archive of ") {
		t.Fatalf("announced as %q", words)
	}
	os.Remove(filepath.Join(a.music, "Artist/Live/1.flac"))
	for range 2 {
		again := a.back(t, "music")
		if p := again.part("music"); p.Reason != partShrunk || p.LostFiles != 2 || !p.OlderKept || !a.names(t)[first] {
			t.Fatalf("part = %+v, folder = %v; want the archive with the two kept, and said", p, a.folder(t))
		}
	}
	task = restoreAsked(t, ctx, svc, uc, bk.ID, "music")
	if _, sum = restored(t, ctx, svc, uc, task.ID); sum.Libraries[0].Failed != 0 {
		t.Fatalf("report = %+v", sum.Libraries[0].FileRestoreCounts)
	}
	if owed := a.owedArchives(ctx); len(owed) != 0 {
		t.Fatalf("still owed: %v", owed)
	}
	if again := a.back(t, "music"); again.missed() != "" || again.part("music").Files != 45 || a.audio(t) != 1 {
		t.Fatalf("announced as %q, folder = %v; want one archive with all of it", again.missed(), a.folder(t))
	}
	// Files somebody brings back themselves settle it as well.
	os.RemoveAll(inTheWay)
	put(t, a.music, "Artist/Live", "in the way")
	task = restoreAsked(t, ctx, svc, uc, bk.ID, "music")
	if _, sum = restored(t, ctx, svc, uc, task.ID); sum.Libraries[0].Failed != 2 {
		t.Fatalf("report = %+v", sum.Libraries[0].FileRestoreCounts)
	}
	os.Remove(inTheWay)
	put(t, a.music, "Artist/Live/1.flac", "live one")
	put(t, a.music, "Artist/Live/2.flac", "live two")
	put(t, a.music, "new.flac", "and a new one")
	if again := a.back(t, "music"); again.missed() != "" || a.names(t)[first] || len(a.owedArchives(ctx)) != 0 {
		t.Fatalf("announced as %q, folder = %v, owed %v; want the newest alone", again.missed(), a.folder(t), a.owedArchives(ctx))
	}
}

// So does one whose restore was canceled at nine tenths, to go on tomorrow,
// with backups due before that. Another archive has the files too, but only
// for as long as the policy keeps it.
func TestABackupAfterACanceledRestore(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	a := withMusic(t, svc.Backups)
	for i := range 40 {
		put(t, a.music, fmt.Sprintf("Artist/Other/%02d.flac", i), strings.Repeat(fmt.Sprint(i%10), 1100000+i))
	}
	a.keep(t, settingBackupAudioKeep, "2")
	bk := a.back(t, "music")
	first := wantPart(t, bk, "music", partDone, "").FileName
	put(t, a.music, "new.flac", "one more")
	second := wantPart(t, a.back(t, "music"), "music", partDone, "").FileName
	if err := os.RemoveAll(a.music); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(a.music, 0o755); err != nil {
		t.Fatal(err)
	}
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "music")
	midFile(svc, 41, func() {
		if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, task.ID); err != nil {
			t.Error(err)
		}
	})
	if done, _ := restored(t, ctx, svc, uc, task.ID); done.State != taskStateCanceled {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	for night := range 2 {
		put(t, a.music, fmt.Sprintf("night%d.flac", night), "recorded")
		again := a.back(t, "music")
		if p := again.part("music"); p.LostFiles == 0 || !p.OlderKept || !a.names(t)[first] {
			t.Fatalf("night %d: part = %+v, folder = %v; want the archive restored from kept", night, p, a.folder(t))
		}
	}
	if a.names(t)[second] || a.audio(t) != 3 {
		t.Fatalf("folder = %v, want the newest two and the one restored from", a.folder(t))
	}
	// And the rest can be asked for.
	task = restoreAsked(t, ctx, svc, uc, bk.ID, "music")
	if done, sum := restored(t, ctx, svc, uc, task.ID); done.State != taskStateDone || sum.Libraries[0].Failed != 0 {
		t.Fatalf("the task ended %s, %+v", done.State, sum.Libraries[0].FileRestoreCounts)
	}
}

// A restore asked for while a backup runs, after it has compared the
// archives, keeps the one it restores from, however it ends.
func TestARestoreAskedForWhileABackupRuns(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	a := withMusic(t, svc.Backups)
	for i := range 30 {
		put(t, a.music, fmt.Sprintf("Artist/Other/%02d.flac", i), fmt.Sprint("song ", i))
	}
	bk := a.back(t, "music")
	first := wantPart(t, bk, "music", partDone, "").FileName
	os.Remove(filepath.Join(a.music, "Artist/Other/00.flac"))
	other := filepath.Join(t.TempDir(), "books")
	put(t, other, "Book.m4b", "a book")
	a.have = append(a.have, backupSource{Name: "books", Path: other, Media: "audiobook", ItemCount: 1})
	// By the time the books are read the music has been compared.
	a.before("Book.m4b", func() {
		task := restoreAsked(t, ctx, svc, uc, bk.ID, "music")
		if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, task.ID); err != nil {
			t.Error(err)
		}
	})
	wantPart(t, a.back(t, "music", "books"), "music", partDone, "")
	if !a.names(t)[first] {
		t.Fatalf("folder = %v, want the archive the restore was asked of", a.folder(t))
	}
	// One that is refused, another under way, leaves its archive as it was.
	restoreAsked(t, ctx, svc, uc, bk.ID, "music")
	last := a.back(t, "books")
	if _, err := svc.Backups.StartRestoreFiles(ctx, uc, last.ID, []FilesRestore{{Library: "books"}}); KindOf(err) != KindConflict {
		t.Fatalf("a second restore = %v, want it refused", err)
	}
	if owed := a.owedArchives(ctx); !slices.Equal(owed, []string{first}) {
		t.Fatalf("owed = %v, want the first restore's archive alone", owed)
	}
}

// A file that was moved or renamed since the backup is there. One that was
// deleted comes back, and so does one of several alike when one of them
// went: that one, not the one that moved.
func TestARestoreLeavesWhatWasMoved(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	a := withMusic(t, svc.Backups)
	put(t, a.music, "beatles/Help/1.flac", "help one")
	put(t, a.music, "beatles/Help/2.flac", "help two!")
	put(t, a.music, "beatles/Help/cover.jpg", "the same picture")
	put(t, a.music, "beatles/cover.jpg", "the same picture")
	put(t, a.music, "Live/cover.jpg", "the same picture")
	put(t, a.music, "Studio/cover.jpg", "the same picture")
	put(t, a.music, "Live/empty.txt", "")
	bk := a.back(t, "music")
	// Empty files are all alike.
	put(t, a.music, "later.txt", "")
	if err := os.Rename(filepath.Join(a.music, "beatles"), filepath.Join(a.music, "The Beatles")); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"Artist", "Live"} {
		if err := os.RemoveAll(filepath.Join(a.music, gone)); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []struct{ restored, kept int }{{5, 5}, {0, 10}} {
		task := restoreAsked(t, ctx, svc, uc, bk.ID, "music")
		done, sum := restored(t, ctx, svc, uc, task.ID)
		if done.State != taskStateDone {
			t.Fatalf("the task ended %s: %s", done.State, done.Error)
		}
		wantCounts(t, sum.Libraries[0], 10, want.restored, want.kept, 0)
	}
	if _, err := os.Stat(filepath.Join(a.music, "beatles")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the renamed folder came back under its old name: %v", err)
	}
	if _, err := os.Stat(filepath.Join(a.music, "Live", "cover.jpg")); err != nil {
		t.Errorf("the deleted album came back without its picture: %v", err)
	}
	if names := filesUnder(t, a.music, ""); len(names) != 11 {
		t.Errorf("%d files, want the ten there were and the later one", len(names))
	}
}

// A restart between libraries goes on where it was: the first is not gone
// over again, what the second got before is counted as put back, and what
// a crash left half written goes.
func TestARestoreGoesOnAfterARestart(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	first, _ := backedUp(t, svc, zip.Store)
	second := t.TempDir()
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "more", Path: second}); err != nil {
		t.Fatal(err)
	}
	waitForScans(t, ctx, svc)
	if err := os.Mkdir(filepath.Join(second, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second, "x", "own.bin"), []byte("own"), 0o644); err != nil {
		t.Fatal(err)
	}
	var files []archivedFile
	for _, name := range []string{"own", "a", "b", "c"} {
		files = append(files, archivedFile{name: "more/x/" + name + ".bin", body: bytes.Repeat([]byte(name), 3<<20)})
	}
	writeLibraryArchive(t, svc.Backups, "waxdeck-backup-more.zip", "more", "more", zip.Store, files)
	bk := holdBackup(t, svc.Backups, map[string]string{"lib": "waxdeck-backup-test.audio-lib.zip", "more": "waxdeck-backup-more.zip"})
	if err := os.Remove(filepath.Join(first, "amber.flac")); err != nil {
		t.Fatal(err)
	}

	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib", "more")
	stopping, stop := context.WithCancel(ctx)
	ran := false
	svc.Tools.activityHook = func(_ string, a ToolTaskActivity) {
		if !ran && a.ItemTitle == "more" && a.ItemsDone == 2 && a.BytesDone > 0 {
			ran = true
			stop()
		}
	}
	svc.Tools.drainToolTasksAt(stopping, longDrain, time.Now().UnixNano())
	mid, sum := restoreTask(t, ctx, svc, uc, task.ID)
	if mid.State != taskStateRunning {
		t.Fatalf("the task is %s after the stop, want it to run again", mid.State)
	}
	wantCounts(t, sum.Libraries[0], 4, 1, 3, 0)
	wantCounts(t, sum.Libraries[1], 4, 1, 1, 0)

	// Gone over again, the first library would get this back.
	if err := os.Remove(filepath.Join(first, "amber.flac")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second, "x", restoreTempPrefix+"left"), []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	wantCounts(t, sum.Libraries[0], 4, 1, 3, 0)
	wantCounts(t, sum.Libraries[1], 4, 3, 1, 0)
	if _, err := os.Lstat(filepath.Join(first, "amber.flac")); err == nil {
		t.Error("the finished library was gone over again")
	}
	if got, _ := os.ReadFile(filepath.Join(second, "x", "own.bin")); string(got) != "own" {
		t.Errorf("the library's own file = %d bytes, want it as it was", len(got))
	}
	wantNoLeftovers(t, second)
}

// A run that reaches its bound is no failure while it gets anywhere:
// another goes on.
func TestARestoreOutOfTimeGoesOnInAnotherRun(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := bigLibrary(t, svc)
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	const bound = 2 * time.Second
	svc.Tools.toolRunBound = bound
	midFile(svc, 2, func() { time.Sleep(bound + 200*time.Millisecond) })
	svc.Tools.drainToolTasksAt(ctx, longDrain, time.Now().UnixNano())
	row, err := svc.db.ToolTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != taskStateRunning || row.WaitReason != "stopped" || row.Attempts != 0 {
		t.Fatalf("the task = %s waiting with %q after %d attempts, want it to go on, none spent", row.State, row.WaitReason, row.Attempts)
	}
	svc.Tools.toolRunBound = 0
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	wantCounts(t, sum.Libraries[0], 3, 3, 0, 0)
	wantNoLeftovers(t, dir)
}

// A file that comes while its archive copy is being written wins.
func TestARestoreNeverReplacesAFileThatCameMeanwhile(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := bigLibrary(t, svc)
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	midFile(svc, 1, func() {
		if err := os.WriteFile(filepath.Join(dir, "big", "a.bin"), []byte("theirs"), 0o644); err != nil {
			t.Error(err)
		}
	})
	_, sum := restored(t, ctx, svc, uc, task.ID)
	wantCounts(t, sum.Libraries[0], 3, 2, 1, 0)
	if got, _ := os.ReadFile(filepath.Join(dir, "big", "a.bin")); string(got) != "theirs" {
		t.Errorf("the file that came is %d bytes now, want it as it came", len(got))
	}
	wantNoLeftovers(t, dir)
}

// A disk without hard links still takes files, and still keeps one that
// came first.
func TestPlacingAFileWithoutHardLinks(t *testing.T) {
	t.Parallel()
	at, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer at.Close()
	noLinks := func(old, new string) error { return &os.LinkError{Op: "link", Old: old, New: new, Err: syscall.EPERM} }
	for _, c := range []struct {
		name, there string
		placed      bool
	}{{"new.flac", "", true}, {"held.flac", "theirs", false}} {
		if err := at.WriteFile("tmp", []byte("ours"), 0o644); err != nil {
			t.Fatal(err)
		}
		want := "ours"
		if c.there != "" {
			want = c.there
			if err := at.WriteFile(c.name, []byte(c.there), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		placed, err := placeNew(at, "tmp", c.name, noLinks)
		if err != nil || placed != c.placed {
			t.Errorf("%s: placed %v, %v, want %v", c.name, placed, err, c.placed)
		}
		if got, _ := at.ReadFile(c.name); string(got) != want {
			t.Errorf("%s = %q, want %q", c.name, got, want)
		}
	}
}

// A library whose folder goes away part way ends the task with that,
// rather than failing every file after it.
func TestALibraryThatGoesAwayEndsTheRestore(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := bigLibrary(t, svc)
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	midFile(svc, 1, func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateFailed || done.ErrorCode != string(KindConflict) ||
		done.ErrorParams["reason"] != "library-unreachable" || done.ErrorParams["library"] != "lib" {
		t.Fatalf("the task = %+v, want it failed over the library's folder", done)
	}
	wantCounts(t, sum.Libraries[0], 3, 0, 0, 0)
}

// A disk that fills up, or turns read-only, ends the task; a damaged copy
// does not.
func TestWhatEndsARestore(t *testing.T) {
	t.Parallel()
	on := func(e error) error { return &fs.PathError{Op: "write", Path: "x", Err: e} }
	for _, c := range []struct {
		err  error
		kind ErrorKind
	}{
		{on(syscall.ENOSPC), KindStorageFull}, {on(syscall.EDQUOT), KindStorageFull}, {on(syscall.EROFS), KindStorageUnwritable},
		{on(syscall.EACCES), ""}, {on(syscall.ENAMETOOLONG), ""}, {&archiveReadError{zip.ErrChecksum}, ""},
		{&archiveReadError{on(syscall.EIO)}, ""},
	} {
		err := endsRestore("lib", 10, 5, c.err)
		if KindOf(err) != c.kind {
			t.Errorf("%v ends the task with %v, want %q", c.err, err, c.kind)
		}
		if c.kind != "" && c.kind != KindInternal && !permanentToolErr(err) {
			t.Errorf("%v would be tried again", c.err)
		}
	}
}

// A busy catalog is no failure of the restore's: the files are back, and
// the report says no scan started.
func TestARestoreIsDoneThoughNoScanStarts(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := backedUp(t, svc, zip.Store)
	if err := os.Remove(filepath.Join(dir, "amber.flac")); err != nil {
		t.Fatal(err)
	}
	svc.Tools.mutateHook = func(op string) error {
		if op == "scan" {
			return &Error{Kind: KindLocked, Msg: "another job holds the catalog"}
		}
		return nil
	}
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone || sum.Libraries[0].ScanStarted == nil || *sum.Libraries[0].ScanStarted {
		t.Fatalf("the task = %+v, want it done with no scan started", done)
	}
	wantCounts(t, sum.Libraries[0], 4, 1, 3, 0)
}

// holdMedia records a backup whose one archive is of library, holding media.
func holdMedia(t *testing.T, b *Backups, library, media string) Backup {
	t.Helper()
	name := "waxdeck-backup-" + media + "-" + library + ".zip"
	writeLibraryArchive(t, b, name, library, library, zip.Store,
		[]archivedFile{{name: library + "/Show/part-1.mp3", body: []byte("episode")}})
	bk := holdBackup(t, b, map[string]string{library: name})
	bk.Parts[0].Media = media
	if err := b.db.UpdateBackup(context.Background(), bk.row()); err != nil {
		t.Fatal(err)
	}
	return bk
}

// Podcast downloads are told by what the archive holds, not by its name:
// they go back into the podcast downloads whatever those are called here,
// which no scan reads, and mix with no other library.
func TestRestoringPodcastDownloads(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixtureWith(t, catalogFixtureOptions{podcasts: true})
	have, err := svc.Backups.sources(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	pods := have[slices.IndexFunc(have, func(s backupSource) bool { return s.Podcasts })]
	shows := holdMedia(t, svc.Backups, "shows", "podcast")
	music := holdMedia(t, svc.Backups, "lib", "music")
	theirs := holdMedia(t, svc.Backups, pods.Name, "music")
	for _, c := range []struct {
		bk    Backup
		asked FilesRestore
	}{
		{shows, FilesRestore{Library: "shows", Into: "lib"}},
		{music, FilesRestore{Library: "lib", Into: pods.Name}},
		{theirs, FilesRestore{Library: pods.Name}},
	} {
		if _, err := svc.Backups.StartRestoreFiles(ctx, uc, c.bk.ID, []FilesRestore{c.asked}); KindOf(err) != KindInvalid {
			t.Errorf("%+v = %v, want %s", c.asked, err, KindInvalid)
		}
	}
	plan, err := svc.Backups.StageRestore(ctx, uc, withDatabases(t, ctx, svc.Backups, shows).ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.LeftOut, []string{"lib"}) {
		t.Errorf("staging says %v is left out, want lib alone: the podcast downloads are held under another name", plan.LeftOut)
	}
	if err := svc.Backups.CancelStagedRestore(ctx, uc); err != nil {
		t.Fatal(err)
	}
	for _, into := range []string{"", pods.Name} {
		task, err := svc.Backups.StartRestoreFiles(ctx, uc, shows.ID, []FilesRestore{{Library: "shows", Into: into}})
		if err != nil {
			t.Fatal(err)
		}
		done, sum := restored(t, ctx, svc, uc, task.ID)
		if done.State != taskStateDone || sum.Libraries[0].Into != pods.Name || sum.Libraries[0].ScanStarted != nil {
			t.Fatalf("the task = %+v, want it done into %s with no word of a scan", done, pods.Name)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(pods.Path, "Show", "part-1.mp3")); string(got) != "episode" {
		t.Errorf("the episode = %q", got)
	}

	// A server with podcasts turned off has nowhere for them.
	svc.Backups.sourcesHook = func() ([]backupSource, error) { return have[:1], nil }
	_, err = svc.Backups.StartRestoreFiles(ctx, uc, shows.ID, []FilesRestore{{Library: "shows"}})
	if KindOf(err) != KindConflict || RefusalParams(err)["reason"] != "no-library" || RefusalParams(err)["library"] != "shows" {
		t.Errorf("with podcasts off = %v, %v, want no-library", err, RefusalParams(err))
	}
}

// withDatabases gives a backup the databases' archive of one made now, so
// it can be staged.
func withDatabases(t *testing.T, ctx context.Context, b *Backups, bk Backup) Backup {
	t.Helper()
	made, err := b.Create(ctx, nil, originManual, &BackupPlan{})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Run(ctx, made.ID); err != nil {
		t.Fatal(err)
	}
	if made, err = b.Get(ctx, made.ID); err != nil {
		t.Fatal(err)
	}
	bk.Parts = append([]BackupPart{made.Parts[0]}, bk.Parts...)
	if err := b.db.UpdateBackup(ctx, bk.row()); err != nil {
		t.Fatal(err)
	}
	return bk
}

// swapForMountPoint moves dir's disk away, leaving the bare folder it was
// mounted on, and answers how it comes back.
func swapForMountPoint(t *testing.T, dir string) (back func()) {
	t.Helper()
	disk := dir + "-disk"
	if err := errors.Join(os.Rename(dir, disk), os.Mkdir(dir, 0o755)); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		// Fails on a folder anything was written into.
		if err := errors.Join(os.Remove(dir), os.Rename(disk, dir)); err != nil {
			t.Fatal(err)
		}
	}
}

// wantWaits runs the task once and checks that it waits for reason, the
// wait spending no attempt.
func wantWaits(t *testing.T, ctx context.Context, svc *Library, id, reason string) {
	t.Helper()
	before, err := svc.db.ToolTaskByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	svc.Tools.drainToolTasksAt(ctx, longDrain, time.Now().Add(time.Hour).UnixNano())
	row, err := svc.db.ToolTaskByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != taskStateRunning || row.WaitReason != reason || row.Attempts != before.Attempts {
		t.Fatalf("the task = %s waiting with %q after %d attempts (%s), want it waiting with %s",
			row.State, row.WaitReason, row.Attempts, row.Error, reason)
	}
}

// wantWaitsForDrive is wantWaits for the library's folder, with nothing
// written into it.
func wantWaitsForDrive(t *testing.T, ctx context.Context, svc *Library, id, dir string) {
	t.Helper()
	wantWaits(t, ctx, svc, id, "library-unavailable")
	if left := filesUnder(t, dir, ""); len(left) != 0 {
		t.Fatalf("%d files were put into the bare folder", len(left))
	}
}

// waitedLong dates a task's wait back to the longest one there is.
func waitedLong(t *testing.T, ctx context.Context, svc *Library, id string) {
	t.Helper()
	row, err := svc.db.ToolTaskByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Tools.editTaskParams(ctx, &row, func(p *toolTaskParams) {
		p.WaitFromNS = time.Now().Add(-toolWaitCap).UnixNano()
	}); err != nil {
		t.Fatal(err)
	}
}

// The backups' own drive can be the late one after a restart: bare, gone or
// not answering, it is waited for, and the restore goes on once it is back.
func TestARestoreWaitsForTheBackupDrive(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := bigLibrary(t, svc)
	if err := os.Mkdir(filepath.Join(dir, "big"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "big", "a.bin"), []byte("own"), 0o644); err != nil {
		t.Fatal(err)
	}
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	stopping, stop := context.WithCancel(ctx)
	midFile(svc, 3, stop)
	svc.Tools.drainToolTasksAt(stopping, longDrain, time.Now().UnixNano())

	backups := svc.Backups.dir
	back := swapForMountPoint(t, backups)
	wantWaits(t, ctx, svc, task.ID, "backup-unavailable")
	if err := os.Remove(backups); err != nil {
		t.Fatal(err)
	}
	wantWaits(t, ctx, svc, task.ID, "backup-unavailable")
	if err := os.Mkdir(backups, 0o700); err != nil {
		t.Fatal(err)
	}
	back()

	svc.Roots.creates.wait = 100 * time.Millisecond
	hung := make(chan struct{})
	svc.Roots.creates.look = func(path string) folderAnswer {
		if path == backups {
			<-hung
		}
		return lookAt(path)
	}
	wantWaits(t, ctx, svc, task.ID, "backup-unavailable")
	close(hung)
	svc.Roots.creates.wait = 0

	_, sum := restoreTask(t, ctx, svc, uc, task.ID)
	wantCounts(t, sum.Libraries[0], 3, 1, 1, 0)
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	wantCounts(t, sum.Libraries[0], 3, 2, 1, 0)
}

// A backup drive that stays away ends the task at the cap, once and for
// all, with what is wrong: the archive is not there, or the folder does not
// answer.
func TestARestoreGivesUpOnABackupDriveThatStaysAway(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	_, bk := backedUp(t, svc, zip.Store)
	backups := svc.Backups.dir
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	back := swapForMountPoint(t, backups)
	wantWaits(t, ctx, svc, task.ID, "backup-unavailable")
	waitedLong(t, ctx, svc, task.ID)
	done, _ := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateFailed || done.ErrorCode != string(KindNotFound) || !strings.Contains(done.Error, "is not in the backup folder") {
		t.Fatalf("the task = %+v, want it failed for want of the archive", done)
	}
	back()

	task = restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	svc.Roots.creates.wait = 100 * time.Millisecond
	hung := make(chan struct{})
	defer close(hung)
	svc.Roots.creates.look = func(path string) folderAnswer {
		if path == backups {
			<-hung
		}
		return lookAt(path)
	}
	wantWaits(t, ctx, svc, task.ID, "backup-unavailable")
	waitedLong(t, ctx, svc, task.ID)
	svc.Tools.drainToolTasksAt(ctx, longDrain, time.Now().Add(time.Hour).UnixNano())
	done, _ = restoreTask(t, ctx, svc, uc, task.ID)
	if done.State != taskStateFailed || done.ErrorCode != string(KindStorageUnwritable) || done.ErrorParams["reason"] != "backup-folder" {
		t.Fatalf("the task = %+v, want it failed over the backup folder", done)
	}
}

// What is there and is no archive of a library is not waited on.
func TestARestoreFromWhatIsNoArchiveFailsAtOnce(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	_, bk := backedUp(t, svc, zip.Store)
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	if err := os.WriteFile(svc.Backups.archivePath("waxdeck-backup-test.audio-lib.zip"), []byte("no zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc.Tools.drainToolTasksAt(ctx, longDrain, time.Now().UnixNano())
	if done, _ := restoreTask(t, ctx, svc, uc, task.ID); done.State != taskStateFailed || done.ErrorCode != string(KindInvalid) {
		t.Fatalf("the task = %+v, want it failed over the archive", done)
	}
}

// A bare mount point commonly belongs to root: it refuses the server's
// files, and is waited on as the drive that is away all the same.
func TestARestoreWaitsOverAMountPointThatRefusesWrites(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes into any folder")
	}
	for _, c := range []struct {
		name  string
		empty bool
	}{{"a library that held files", false}, {"a new disk nothing was put on yet", true}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := newCatalogFixture(t)
			dir, bk := backedUp(t, svc, zip.Store)
			restore := 1
			if err := os.Remove(filepath.Join(dir, "amber.flac")); err != nil {
				t.Fatal(err)
			}
			if c.empty {
				restore = 4
				for _, f := range filesUnder(t, dir, "") {
					if err := os.Remove(filepath.Join(dir, f.name)); err != nil {
						t.Fatal(err)
					}
				}
			}
			task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
			back := swapForMountPoint(t, dir)
			if err := os.Chmod(dir, 0o555); err != nil {
				t.Fatal(err)
			}
			wantWaitsForDrive(t, ctx, svc, task.ID, dir)
			back()
			done, sum := restored(t, ctx, svc, uc, task.ID)
			if done.State != taskStateDone {
				t.Fatalf("the task ended %s: %s", done.State, done.Error)
			}
			wantCounts(t, sum.Libraries[0], 4, restore, 4-restore, 0)
		})
	}
}

// A new disk that turns the server's files away waits too, since it took
// them when asked for, and at the cap ends with that refusal.
func TestARestoreGivesUpOnANewDiskThatRefusesWrites(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes into any folder")
	}
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := backedUp(t, svc, zip.Store)
	for _, f := range filesUnder(t, dir, "") {
		if err := os.Remove(filepath.Join(dir, f.name)); err != nil {
			t.Fatal(err)
		}
	}
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	wantWaitsForDrive(t, ctx, svc, task.ID, dir)
	waitedLong(t, ctx, svc, task.ID)
	done, _ := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateFailed || done.ErrorCode != string(KindStorageUnwritable) || !strings.Contains(done.Error, "permission denied") {
		t.Fatalf("the task = %+v, want it failed over the refusal", done)
	}
}

// Two new disks, and the server restarts while the first is being filled:
// the second, still empty, is told from the bare folder under it, and is
// taken for what it is when it is there.
func TestARestoreTellsANewDiskFromTheFolderUnderIt(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	bigLibrary(t, svc)
	other := filepath.Join(t.TempDir(), "spare")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "spare", Path: other}); err != nil {
		t.Fatal(err)
	}
	waitForScans(t, ctx, svc)
	writeLibraryArchive(t, svc.Backups, "waxdeck-backup-spare.zip", "spare", "spare", zip.Store,
		[]archivedFile{{name: "spare/a.bin", body: []byte("a")}, {name: "spare/b.bin", body: []byte("b")}})
	bk := holdBackup(t, svc.Backups, map[string]string{"lib": "waxdeck-backup-big.zip", "spare": "waxdeck-backup-spare.zip"})
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib", "spare")
	stopping, stop := context.WithCancel(ctx)
	midFile(svc, 2, stop)
	svc.Tools.drainToolTasksAt(stopping, longDrain, time.Now().UnixNano())
	back := swapForMountPoint(t, other)
	wantWaitsForDrive(t, ctx, svc, task.ID, other)
	back()
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	wantCounts(t, sum.Libraries[0], 3, 3, 0, 0)
	wantCounts(t, sum.Libraries[1], 2, 2, 0, 0)
}

// exFAT numbers its folders anew at every mount. A new disk of that kind
// that was mounted again before its first file was back is not waited for.
func TestARestoreOntoANewExFATDiskGoesOnAfterARestart(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	bigLibrary(t, svc)
	other := filepath.Join(t.TempDir(), "spare")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "spare", Path: other}); err != nil {
		t.Fatal(err)
	}
	waitForScans(t, ctx, svc)
	writeLibraryArchive(t, svc.Backups, "waxdeck-backup-spare.zip", "spare", "spare", zip.Store,
		[]archivedFile{{name: "spare/a.bin", body: []byte("a")}})
	bk := holdBackup(t, svc.Backups, map[string]string{"lib": "waxdeck-backup-big.zip", "spare": "waxdeck-backup-spare.zip"})
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib", "spare")
	stopping, stop := context.WithCancel(ctx)
	midFile(svc, 2, stop)
	svc.Tools.drainToolTasksAt(stopping, longDrain, time.Now().UnixNano())
	if renumbers(other) {
		t.Skip("this disk numbers its folders anew itself")
	}
	svc.Backups.renumbers = func(path string) bool { return path == other }
	if err := errors.Join(os.Rename(other, other+"-before"), os.Mkdir(other, 0o755)); err != nil {
		t.Fatal(err)
	}
	svc.Tools.drainToolTasksAt(ctx, longDrain, time.Now().Add(time.Hour).UnixNano())
	done, sum := restoreTask(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task is %s, waiting for %q: %s", done.State, done.WaitReason, done.Error)
	}
	wantCounts(t, sum.Libraries[1], 1, 1, 0, 0)
}

// Asked for a second time while one runs it is refused before any library's
// folder is tried: a slow share takes its time over each.
func TestASecondRestoreIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	_, bk := bigLibrary(t, svc)
	first := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	svc.Roots.creates.look = func(path string) folderAnswer {
		if path != svc.Backups.dir {
			t.Errorf("%s was looked at", path)
		}
		return folderListed
	}
	_, err := svc.Backups.StartRestoreFiles(ctx, uc, bk.ID, []FilesRestore{{Library: "lib"}})
	wantKind(t, err, KindConflict)
	if p := RefusalParams(err); p["reason"] != "task-running" || p["task"] != first.ID {
		t.Fatalf("params = %v, want the one that runs", p)
	}
}

// The archives' sizes share out the progress, and a run that cannot see the
// archives has no other word on it.
func TestTheProgressStandsWhileTheBackupDriveIsAway(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	spare := t.TempDir()
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "spare", Path: spare}); err != nil {
		t.Fatal(err)
	}
	waitForScans(t, ctx, svc)
	writeLibraryArchive(t, svc.Backups, "waxdeck-backup-spare.zip", "spare", "spare", zip.Store,
		[]archivedFile{{name: "spare/a.bin", body: []byte("a")}})
	var files []archivedFile
	for _, name := range "abcdefghij" {
		files = append(files, archivedFile{name: "lib/big/" + string(name) + ".bin", body: bytes.Repeat([]byte("x"), 3<<20)})
	}
	writeLibraryArchive(t, svc.Backups, "waxdeck-backup-big.zip", "lib", "lib", zip.Store, files)
	bk := holdBackup(t, svc.Backups, map[string]string{"lib": "waxdeck-backup-big.zip", "spare": "waxdeck-backup-spare.zip"})
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "spare", "lib")
	stopping, stop := context.WithCancel(ctx)
	svc.Tools.activityHook = func(_ string, a ToolTaskActivity) {
		if a.ItemTitle == "lib" && a.ItemsDone == 1 && a.BytesDone > 0 {
			stop()
		}
	}
	svc.Tools.drainToolTasksAt(stopping, longDrain, time.Now().UnixNano())
	before, _ := restoreTask(t, ctx, svc, uc, task.ID)
	if before.ProgressPct < 9 || before.ProgressPct > 21 {
		t.Fatalf("progress = %.1f%% in the second of ten files, want between one and two tenths", before.ProgressPct)
	}
	swapForMountPoint(t, svc.Backups.dir)
	wantWaits(t, ctx, svc, task.ID, "backup-unavailable")
	if after, _ := restoreTask(t, ctx, svc, uc, task.ID); after.ProgressPct != before.ProgressPct {
		t.Errorf("progress = %.1f%% while the drive is away, want the %.1f%% it was", after.ProgressPct, before.ProgressPct)
	}
}

// patchyDisk is an archive on a disk that gives only what reads says.
type patchyDisk struct {
	reads func(off int64) bool
	asked map[int64]bool
}

func (d patchyDisk) ReadAt(p []byte, off int64) (int, error) {
	d.asked[off] = true
	if d.reads(off) {
		return len(p), nil
	}
	return 0, syscall.EIO
}

// A disk that died still gives the pieces the system has read before, an
// archive's two ends above all: it counts as gone when three places in a
// row give nothing, and each look goes to other places.
func TestADeadBackupDiskIsToldFromABadSpot(t *testing.T) {
	t.Parallel()
	const size = 300 << 30
	looks := 0
	dead := patchyDisk{func(off int64) bool { return off < 1<<20 || off > size-1<<20 }, map[int64]bool{}}
	if err := readsSomewhere(dead, size, &looks); !errors.Is(err, syscall.EIO) || len(dead.asked) != 3 {
		t.Errorf("a dead disk = %v after %d places, want it gone after three", err, len(dead.asked))
	}
	// Whatever spot is bad, the archive is there.
	for bad := range int64(10) {
		spot := patchyDisk{func(off int64) bool { return off*10/size != bad }, map[int64]bool{}}
		for range 20 {
			if err := readsSomewhere(spot, size, &looks); err != nil {
				t.Fatalf("a tenth that does not read = %v, want the archive there", err)
			}
		}
		if len(spot.asked) < 20 {
			t.Fatalf("20 looks read %d places, want another each time", len(spot.asked))
		}
	}
	small := bytes.NewReader([]byte("PK"))
	if err := readsSomewhere(small, small.Size(), &looks); err != nil {
		t.Errorf("an archive smaller than a piece = %v", err)
	}
}

// On a disk that takes two spellings for one name both answer as there once
// one is, so a later run has to tell them apart itself.
func TestALaterRunStillSaysWhichFileTheDiskHasInOtherLetters(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir := svc.Roots.Table()[0].Path
	writeLibraryArchive(t, svc.Backups, "waxdeck-backup-case.zip", "lib", "lib", zip.Store, []archivedFile{
		{name: "lib/Guns N' Roses/01.flac", body: []byte("a")}, {name: "lib/Guns n' Roses/01.flac", body: []byte("b")},
		{name: "lib/Bjork/01.flac", body: []byte("c")}, {name: "lib/bjork/01.flac", body: []byte("d")},
	})
	// One file under both names, as such a disk answers, and two of the
	// others, as any other disk holds them.
	for _, name := range []string{"Guns N' Roses", "Guns n' Roses", "Bjork", "bjork"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if name == "Guns n' Roses" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name, "01.flac"), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(dir, "Guns N' Roses", "01.flac"), filepath.Join(dir, "Guns n' Roses", "01.flac")); err != nil {
		t.Skip("no hard links here:", err)
	}
	bk := holdBackup(t, svc.Backups, map[string]string{"lib": "waxdeck-backup-case.zip"})
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	_, sum := restored(t, ctx, svc, uc, task.ID)
	wantCounts(t, sum.Libraries[0], 4, 0, 3, 1)
	if f := sum.Libraries[0].Failures; f[0].Name != "Guns n' Roses/01.flac" ||
		f[0].Error != "this disk already has a file of that name in other letters" {
		t.Errorf("failures = %+v", f)
	}
}

// A restart with the library's drive not mounted leaves a bare folder where
// it was. The restore waits for the drive rather than fill the disk under
// it, and once it is back goes on with what each file was before.
func TestARestoreWaitsForADriveThatIsAwayAfterARestart(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir := svc.Roots.Table()[0].Path
	files := filesUnder(t, dir, "lib")
	for _, name := range []string{"a", "b", "c"} {
		files = append(files, archivedFile{name: "lib/big/" + name + ".bin", body: bytes.Repeat([]byte(name), 5<<20)})
	}
	writeLibraryArchive(t, svc.Backups, "waxdeck-backup-big.zip", "lib", "lib", zip.Store, files)
	bk := holdBackup(t, svc.Backups, map[string]string{"lib": "waxdeck-backup-big.zip"})
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	stopping, stop := context.WithCancel(ctx)
	midFile(svc, 6, stop)
	svc.Tools.drainToolTasksAt(stopping, longDrain, time.Now().UnixNano())
	back := swapForMountPoint(t, dir)
	wantWaitsForDrive(t, ctx, svc, task.ID, dir)
	_, sum := restoreTask(t, ctx, svc, uc, task.ID)
	wantCounts(t, sum.Libraries[0], 7, 1, 4, 0)
	wantWaitsForDrive(t, ctx, svc, task.ID, dir)
	back()
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	wantCounts(t, sum.Libraries[0], 7, 3, 4, 0)
}

// A mount point can hold something of its own, a marker or a lost+found:
// with none of what an earlier run found in it, it is no library either.
func TestARestoreWaitsWhereNothingOfTheEarlierRunIs(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := bigLibrary(t, svc)
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	stopping, stop := context.WithCancel(ctx)
	midFile(svc, 2, stop)
	svc.Tools.drainToolTasksAt(stopping, longDrain, time.Now().UnixNano())
	swapForMountPoint(t, dir)
	if err := os.Mkdir(filepath.Join(dir, "lost+found"), 0o755); err != nil {
		t.Fatal(err)
	}
	wantWaitsForDrive(t, ctx, svc, task.ID, dir)
}

// The first run starts late too, behind another long task or after a
// restart: a folder that held files when the restore was asked for is not
// the one it was when it stands empty, or is gone.
func TestALateRestoreWaitsForADriveThatWentAway(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := backedUp(t, svc, zip.Store)
	if err := os.Remove(filepath.Join(dir, "amber.flac")); err != nil {
		t.Fatal(err)
	}
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	back := swapForMountPoint(t, dir)
	wantWaitsForDrive(t, ctx, svc, task.ID, dir)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	svc.Tools.drainToolTasksAt(ctx, longDrain, time.Now().Add(time.Hour).UnixNano())
	if row, err := svc.db.ToolTaskByID(ctx, task.ID); err != nil || row.WaitReason != "library-unavailable" {
		t.Fatalf("with the folder gone the task = %s waiting with %q (%v), want it waiting", row.State, row.WaitReason, err)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	back()
	done, sum := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateDone {
		t.Fatalf("the task ended %s: %s", done.State, done.Error)
	}
	wantCounts(t, sum.Libraries[0], 4, 1, 3, 0)
}

// It waits as long as the other tools do, then ends with the folder as the
// cause.
func TestARestoreGivesUpOnADriveThatStaysAway(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := backedUp(t, svc, zip.Store)
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	swapForMountPoint(t, dir)
	wantWaitsForDrive(t, ctx, svc, task.ID, dir)
	waitedLong(t, ctx, svc, task.ID)
	done, _ := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateFailed || done.ErrorParams["reason"] != "library-unreachable" || done.ErrorParams["library"] != "lib" {
		t.Fatalf("the task = %+v, want it failed over the library's folder", done)
	}
}

// unreadable opens an entry whose bytes the disk does not give, once do ran.
func unreadable(do func()) (io.ReadCloser, error) {
	do()
	return io.NopCloser(iotest.ErrReader(&fs.PathError{Op: "read", Path: "archive", Err: syscall.EIO})), nil
}

// A bad sector under one file of the archive costs that file, and the rest
// come back. An archive whose disk is gone ends the task instead.
func TestAnUnreadableSpotInTheArchiveCostsOneFile(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	_, bk := bigLibrary(t, svc)
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	row, err := svc.db.ToolTaskByID(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The scan is no part of this.
	svc.Tools.mutateHook = busyAlways("scan")
	run := func(do func()) (*filesRestoreRun, error) {
		r := svc.Backups.newFilesRestore(&row)
		r.open = func(f *zip.File) (io.ReadCloser, error) {
			if f.Name == "lib/big/b.bin" {
				return unreadable(do)
			}
			return f.Open()
		}
		return r, r.run(ctx, taskParamsOf(&row))
	}
	fresh := row
	r, err := run(func() {})
	if err != nil {
		t.Fatalf("the run ended with %v, want it to go on", err)
	}
	wantCounts(t, r.sum.Libraries[0], 3, 2, 0, 1)
	if f := r.sum.Libraries[0].Failures; f[0].Name != "big/b.bin" || f[0].Error != "its copy in the archive cannot be read" {
		t.Errorf("failures = %+v", f)
	}

	row = fresh
	_, err = run(func() {
		if err := os.Remove(svc.Backups.archivePath("waxdeck-backup-big.zip")); err != nil {
			t.Error(err)
		}
	})
	if KindOf(err) != KindInternal || !strings.Contains(err.Error(), "archive of lib") {
		t.Errorf("with the archive gone the run ended with %v, want it to say so", err)
	}
}

// On a disk that takes two spellings for one name the second file cannot
// be put back, and is not said to be there.
func TestAFileTheDiskHasInOtherLettersFails(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir := svc.Roots.Table()[0].Path
	writeLibraryArchive(t, svc.Backups, "waxdeck-backup-case.zip", "lib", "lib", zip.Store, []archivedFile{
		{name: "lib/Guns N' Roses/01.flac", body: bytes.Repeat([]byte("a"), 3<<20)},
		{name: "lib/Guns n' Roses/01.flac", body: bytes.Repeat([]byte("b"), 3<<20)},
	})
	bk := holdBackup(t, svc.Backups, map[string]string{"lib": "waxdeck-backup-case.zip"})
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	// What such a disk would say of the second name.
	midFile(svc, 2, func() {
		if err := os.WriteFile(filepath.Join(dir, "Guns n' Roses", "01.flac"), []byte("the first"), 0o644); err != nil {
			t.Error(err)
		}
	})
	_, sum := restored(t, ctx, svc, uc, task.ID)
	wantCounts(t, sum.Libraries[0], 2, 1, 0, 1)
	if f := sum.Libraries[0].Failures; f[0].Name != "Guns n' Roses/01.flac" ||
		f[0].Error != "this disk already has a file of that name in other letters" {
		t.Errorf("failures = %+v", f)
	}
}

func TestNamesThatDifferInLettersAlone(t *testing.T) {
	t.Parallel()
	placed := map[string]string{}
	for _, name := range []string{"Bjork/Post.flac", "\u00c9tienne/01.flac", "same.flac"} {
		placed[strings.ToLower(name)] = name
	}
	for name, want := range map[string]bool{
		"bjork/Post.flac": true, "Bjork/post.FLAC": true, "\u00e9tienne/01.flac": true, "same.flac": false, "Bjork/Debut.flac": false,
	} {
		if got := takenInOtherLetters(placed, name); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
}

// Marked done, a library is never gone over again, so its counts are on
// the record first.
func TestALibraryIsMarkedDoneAfterItsCounts(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := backedUp(t, svc, zip.Store)
	if err := os.Remove(filepath.Join(dir, "amber.flac")); err != nil {
		t.Fatal(err)
	}
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	for _, q := range []string{
		"CREATE TABLE at_done (summary TEXT)",
		`CREATE TRIGGER note_done AFTER UPDATE OF params ON tool_tasks WHEN NEW.params LIKE '%"done":true%'
			BEGIN INSERT INTO at_done VALUES (NEW.summary); END`,
	} {
		if err := execOn(svc.Backups, q); err != nil {
			t.Fatal(err)
		}
	}
	restored(t, ctx, svc, uc, task.ID)
	var raw string
	if err := svc.db.Reader().QueryRowContext(ctx, "SELECT summary FROM at_done").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var sum restoreFilesSummary
	if err := json.Unmarshal([]byte(raw), &sum); err != nil {
		t.Fatal(err)
	}
	wantCounts(t, sum.Libraries[0], 4, 1, 3, 0)
	if sum.Libraries[0].ScanStarted == nil {
		t.Error("the scan was not on the record")
	}
}

// Figures are named only where they say why there is no room.
func TestWhatARefusalForRoomSays(t *testing.T) {
	t.Parallel()
	full, quota := &fs.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}, &fs.PathError{Op: "write", Path: "x", Err: syscall.EDQUOT}
	for _, c := range []struct {
		name       string
		need, free int64
		err        error
		msg        string
		figures    bool
	}{
		{"what it lacks does not fit", 1200 << 20, 400 << 20, full,
			"there is no room in lib for the files it lacks: they need 1.2 GB and 400.0 MB is free", true},
		{"a probe on a full disk", 0, 0, full, "there is no room left in lib", false},
		{"a disk out of something else than bytes", 10, 5000, full, "there is no room left in lib", false},
		{"a quota", 10, 5, quota, "the server has used up its quota in lib", false},
	} {
		err := endsRestore("lib", c.need, c.free, c.err)
		_, need := RefusalParams(err)["needBytes"]
		_, free := RefusalParams(err)["freeBytes"]
		if KindOf(err) != KindStorageFull || err.Error() != c.msg || need != c.figures || free != c.figures {
			t.Errorf("%s = %v with %v, want %q, figures %v", c.name, err, RefusalParams(err), c.msg, c.figures)
		}
	}
}

// What a restore refuses before it is queued.
func TestWhatARestoreOfFilesRefuses(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	svc.Backups.dir = t.TempDir()
	dir, _ := backedUp(t, svc, zip.Store)
	const held = "waxdeck-backup-test.audio-lib.zip"
	other := t.TempDir()
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "spare", Path: other}); err != nil {
		t.Fatal(err)
	}
	waitForScans(t, ctx, svc)
	bk := holdBackup(t, svc.Backups, map[string]string{"lib": held, "old": held, "spare": "waxdeck-backup-gone.zip"})
	refused := func(what string, kind ErrorKind, reason string, asked ...FilesRestore) {
		t.Helper()
		_, err := svc.Backups.StartRestoreFiles(ctx, uc, bk.ID, asked)
		if KindOf(err) != kind || RefusalParams(err)["reason"] != reason {
			t.Errorf("%s = %v (%s, %v), want %s %q", what, err, KindOf(err), RefusalParams(err), kind, reason)
		}
	}
	_, err := svc.Backups.StartRestoreFiles(ctx, &UserCtx{ID: uc.ID}, bk.ID, []FilesRestore{{Library: "lib"}})
	wantKind(t, err, KindForbidden)
	_, err = svc.Backups.StartRestoreFiles(ctx, uc, "bu-01JZX5N8QW3F4V9T2B7KDEAAAA", []FilesRestore{{Library: "lib"}})
	wantKind(t, err, KindNotFound)
	refused("nothing asked for", KindInvalid, "")
	refused("a library the backup does not hold", KindConflict, "", FilesRestore{Library: "films"})
	refused("no library named", KindInvalid, "", FilesRestore{})
	refused("an archive that is gone", KindNotFound, "", FilesRestore{Library: "spare"})
	refused("a library this server has not", KindConflict, "no-library", FilesRestore{Library: "old"})
	refused("a target there is not", KindInvalid, "", FilesRestore{Library: "lib", Into: "films"})
	refused("two archives into one library", KindInvalid, "", FilesRestore{Library: "lib"}, FilesRestore{Library: "old", Into: "lib"})
	refused("one archive into two libraries", KindInvalid, "", FilesRestore{Library: "lib"}, FilesRestore{Library: "lib", Into: "spare"})

	svc.Roots.creates.wait = 100 * time.Millisecond
	hung := make(chan struct{})
	svc.Roots.creates.look = func(path string) folderAnswer {
		if path == dir {
			<-hung
		}
		return lookAt(path)
	}
	refused("a mount that does not answer", KindConflict, "library-unreachable", FilesRestore{Library: "lib"})
	close(hung)
	svc.Roots.creates.look = func(path string) folderAnswer {
		if path == dir {
			return folderUnlisted
		}
		return lookAt(path)
	}
	waitLong(t, func() bool {
		svc.Roots.creates.mu.Lock()
		defer svc.Roots.creates.mu.Unlock()
		return len(svc.Roots.creates.looks) == 0
	}, "the look that hung")
	refused("a folder it cannot list", KindConflict, "library-unreachable", FilesRestore{Library: "lib"})
	svc.Roots.creates.look = nil
	svc.Roots.creates.wait = 0

	if os.Geteuid() != 0 {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		refused("a folder that takes no files", KindStorageUnwritable, "", FilesRestore{Library: "lib"})
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}
	refused("a folder that is gone", KindConflict, "library-unreachable", FilesRestore{Library: "old", Into: "spare"})

	// The same library twice is once.
	task, err := svc.Backups.StartRestoreFiles(ctx, uc, bk.ID, []FilesRestore{{Library: "lib"}, {Library: "lib", Into: "lib"}})
	if err != nil {
		t.Fatal(err)
	}
	if libs, _ := task.Summary["libraries"].([]any); len(libs) != 1 {
		t.Errorf("libraries = %v, want lib once", task.Summary["libraries"])
	}
	refused("a second restore", KindConflict, "task-running", FilesRestore{Library: "lib"})
	if err := svc.Backups.Delete(ctx, uc, bk.ID, "lib"); KindOf(err) != KindConflict {
		t.Errorf("deleting the archive under the restore = %v, want conflict", err)
	}
}

// Another library as the target takes the archive's files under its own
// folder.
func TestRestoringIntoAnotherLibrary(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := backedUp(t, svc, zip.Store)
	other := t.TempDir()
	if _, err := svc.Roots.AddLibrary(ctx, uc, AddLibraryInput{Name: "spare", Path: other}); err != nil {
		t.Fatal(err)
	}
	waitForScans(t, ctx, svc)
	task, err := svc.Backups.StartRestoreFiles(ctx, uc, bk.ID, []FilesRestore{{Library: "lib", Into: "spare"}})
	if err != nil {
		t.Fatal(err)
	}
	_, sum := restored(t, ctx, svc, uc, task.ID)
	if sum.Libraries[0].Library != "lib" || sum.Libraries[0].Into != "spare" {
		t.Fatalf("report = %+v, want lib into spare", sum.Libraries[0])
	}
	wantCounts(t, sum.Libraries[0], 4, 4, 0, 0)
	if got, want := filesUnder(t, other, ""), filesUnder(t, dir, ""); len(got) != len(want) {
		t.Errorf("%d files in the other library, want %d", len(got), len(want))
	}
}

// Nothing is written into a library that is read-only, nor on a server that
// is.
func TestAReadOnlyLibraryTakesNoRestore(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	dir, bk := backedUp(t, svc, zip.Store)
	have, err := svc.Backups.sources(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	have[0].ReadOnly = true
	svc.Backups.sourcesHook = func() ([]backupSource, error) { return have, nil }
	_, err = svc.Backups.StartRestoreFiles(ctx, uc, bk.ID, []FilesRestore{{Library: "lib"}})
	wantKind(t, err, KindReadOnly)

	// Made read-only while the restore waited its turn.
	have[0].ReadOnly = false
	task := restoreAsked(t, ctx, svc, uc, bk.ID, "lib")
	have[0].ReadOnly = true
	if err := os.Remove(filepath.Join(dir, "amber.flac")); err != nil {
		t.Fatal(err)
	}
	done, _ := restored(t, ctx, svc, uc, task.ID)
	if done.State != taskStateFailed || done.ErrorCode != string(KindReadOnly) {
		t.Fatalf("the task = %+v, want it failed as read-only", done)
	}
	if _, err := os.Lstat(filepath.Join(dir, "amber.flac")); err == nil {
		t.Error("a read-only library was written to")
	}
}

// Its runs take hours on a slow disk, as a catalog repair's do.
func TestARestoreRunHasHours(t *testing.T) {
	t.Parallel()
	if got := toolRunTimeoutFor(taskTypeRestoreFiles); got != catalogRepairTimeout {
		t.Errorf("a file restore run's bound = %v, want %v", got, catalogRepairTimeout)
	}
}
