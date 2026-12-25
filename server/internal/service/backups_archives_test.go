package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// keep stores the retention policy.
func (a *audioBackups) keep(t *testing.T, key, value string) {
	t.Helper()
	if err := a.db.SettingSet(context.Background(), key, value, 1); err != nil {
		t.Fatal(err)
	}
}

// listed are the backups as a client reads them, by id.
func (a *audioBackups) listed(t *testing.T) map[string]Backup {
	t.Helper()
	rows, err := a.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Backup{}
	for _, r := range rows {
		out[r.ID] = r
	}
	return out
}

// Each library's archives are kept to a count of their own, one unless
// said otherwise, while the databases' go by theirs. A backup whose audio
// went says so, and one with nothing left that a newer one lacks goes.
func TestRetentionByKind(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	first := a.back(t, "music")
	put(t, a.music, "new.flac", "changed")
	second := a.back(t, "music")
	rows := a.listed(t)
	was := rows[first.ID]
	wantPart(t, was, "music", partRemoved, "")
	wantPart(t, was, "", partDone, "")
	wantPart(t, rows[second.ID], "music", partDone, "")
	if a.names(t)[first.part("music").FileName] {
		t.Fatal("the older of two archives is there still, though one is kept")
	}

	// The databases' count takes no audio: the second backup's archive is
	// what the third points at.
	a.keep(t, settingBackupKeep, "1")
	third := a.back(t, "music")
	rows = a.listed(t)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want the third alone: it has all the others had", rows)
	}
	p := wantPart(t, rows[third.ID], "music", partUnchanged, "")
	if !a.names(t)[p.FileName] {
		t.Fatal("the archive the newest backup points at went with the backup that wrote it")
	}

	// Backups of the databases alone push their own kind out, and the row
	// that holds the only copy of the music stays for that.
	fourth := a.back(t)
	rows = a.listed(t)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want the newest and the one with the music", rows)
	}
	wantPart(t, rows[third.ID], "", partRemoved, "")
	wantPart(t, rows[third.ID], "music", partUnchanged, "")
	wantPart(t, rows[fourth.ID], "", partDone, "")
}

// Two kept are two states of the library, not two backups that point at
// one, and the bytes never take the newest.
func TestRetentionCountsStatesOfALibrary(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	a.keep(t, settingBackupAudioKeep, "2")
	first := a.back(t, "music")
	put(t, a.music, "new.flac", "changed")
	second := a.back(t, "music")
	a.back(t, "music")
	a.back(t, "music")
	names := a.names(t)
	if !names[first.part("music").FileName] || !names[second.part("music").FileName] {
		t.Fatalf("folder = %v, want both states of the library", a.folder(t))
	}
	a.keep(t, settingBackupAudioBytes, "1")
	last := a.back(t, "music")
	names = a.names(t)
	if names[first.part("music").FileName] || !names[last.part("music").FileName] {
		t.Fatalf("folder = %v, want the newest state alone", a.folder(t))
	}
}

// An archive that holds what the newest could not read stays beside it, and
// goes once a later one has it: a folder that was closed to the server, in a
// library that grew elsewhere.
func TestRetentionKeepsWhatCannotBeReadAnyMore(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	a := newAudioBackups(t)
	put(t, a.music, "Private/1.flac", "one")
	put(t, a.music, "Private/2.flac", "two")
	good := wantPart(t, a.back(t, "music"), "music", partDone, "")
	folder := filepath.Join(a.music, "Private")
	os.Chmod(folder, 0)
	t.Cleanup(func() { os.Chmod(folder, 0o755) })
	for i := range 5 {
		put(t, a.music, fmt.Sprintf("New/%d.flac", i), "elsewhere")
	}
	bk := a.back(t, "music")
	p := wantPart(t, bk, "music", partDone, "")
	if !p.OlderKept || p.OlderAtNS != good.WrittenAtNS || p.LostFiles != 0 || !a.names(t)[good.FileName] {
		t.Fatalf("part = %+v, folder = %v; want the older one kept", p, a.folder(t))
	}
	if words := bk.missed(); !strings.Contains(words, "music lacks 1 file or folder that could not be read: Private/. The archive of music from ") {
		t.Fatalf("announced as %q", words)
	}
	wantPart(t, a.back(t, "music"), "music", partUnchanged, "")
	put(t, a.music, "New/6.flac", "one more")
	wantPart(t, a.back(t, "music"), "music", partDone, "")
	if !a.names(t)[good.FileName] || len(a.folder(t)) != 6 {
		t.Fatalf("folder = %v, want four of the databases, the newest and the one from before", a.folder(t))
	}
	os.Chmod(folder, 0o755)
	if p := wantPart(t, a.back(t, "music"), "music", partDone, ""); p.OlderKept || a.names(t)[good.FileName] {
		t.Fatalf("part = %+v, folder = %v; want the older one gone", p, a.folder(t))
	}
	// An archive that made room lacks nothing any more.
	for id, bk := range a.listed(t) {
		if q := bk.part("music"); q.State == partRemoved && (q.UnreadFiles != 0 || q.Reason != "" || q.OlderKept) {
			t.Fatalf("%s = %+v, want nothing said of what an archive that is gone lacked", id, q)
		}
	}
}

// Two disks lost one after the other: each archive that alone holds one of
// them stays, and an archive all of whose files another has goes.
func TestRetentionKeepsEachLossOnce(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	sizes := map[string]int{"One": 10, "Two": 20, "Three": 30}
	disk := func(name string) {
		for i := range 5 {
			put(t, a.music, fmt.Sprintf("%s/%d.flac", name, i), strings.Repeat("x", sizes[name]+i))
		}
	}
	lose := func(name string) { os.RemoveAll(filepath.Join(a.music, name)) }
	file := func() string { return wantAny(t, a.back(t, "music"), "music").FileName }
	disk("One")
	first := file()
	lose("One")
	file()
	disk("Two")
	second := file()
	lose("Two")
	disk("Three")
	third := file()
	names := a.names(t)
	var audio []string
	for name := range names {
		if strings.Contains(name, ".audio-") {
			audio = append(audio, name)
		}
	}
	if len(audio) != 3 || !names[first] || !names[second] || !names[third] {
		t.Fatalf("archives = %v, want %s, %s and the newest, %s", audio, first, second, third)
	}
	// Both back: nothing is lost any more.
	disk("One")
	disk("Two")
	last := file()
	names = a.names(t)
	if names[first] || names[second] || !names[last] {
		t.Fatalf("folder = %v, want the newest alone", a.folder(t))
	}
}

// audio counts the archives of libraries in the backup folder.
func (a *audioBackups) audio(t *testing.T) (n int) {
	t.Helper()
	for name := range a.names(t) {
		if strings.Contains(name, ".audio-") {
			n++
		}
	}
	return n
}

// Half a small library is over a tenth of it: four audiobooks, a file
// each, on a pool that lost the disk with two of them.
func TestALossInASmallLibrary(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	for i := range 4 {
		put(t, a.music, fmt.Sprintf("Author/Book %d.m4b", i), strings.Repeat("x", 10+i))
	}
	os.RemoveAll(filepath.Join(a.music, "Artist"))
	good := wantPart(t, a.back(t, "music"), "music", partDone, "")
	os.Remove(filepath.Join(a.music, "Author/Book 0.m4b"))
	os.Remove(filepath.Join(a.music, "Author/Book 1.m4b"))
	if p := wantPart(t, a.back(t, "music"), "music", partDone, partShrunk); p.LostFiles != 2 || !p.OlderKept || !a.names(t)[good.FileName] {
		t.Fatalf("part = %+v, folder = %v; want the archive with all four kept", p, a.folder(t))
	}
}

// Files emptied where they were, as a tag editor does on a full disk, are
// lost though their names are there.
func TestEmptiedFilesAreLost(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	for i := range 9 {
		put(t, a.music, fmt.Sprintf("Pool/%d.flac", i), strings.Repeat("x", 10+i))
	}
	good := wantPart(t, a.back(t, "music"), "music", partDone, "")
	for i := range 9 {
		put(t, a.music, fmt.Sprintf("Pool/%d.flac", i), "")
	}
	if p := wantPart(t, a.back(t, "music"), "music", partDone, partShrunk); p.LostFiles != 9 || !a.names(t)[good.FileName] {
		t.Fatalf("part = %+v, folder = %v; want the archive with their content kept", p, a.folder(t))
	}
}

// A name that is not UTF-8, as old rips have, is the file's own through the
// manifest: one that broke off part way is not taken for whole.
func TestANameThatIsNotUTF8(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	const name = "Artist/Album/Caf\xe9.flac"
	if err := os.WriteFile(filepath.Join(a.music, name), []byte("a whole file"), 0o644); err != nil {
		t.Skipf("this disk takes no such name: %v", err)
	}
	good := wantPart(t, a.back(t, "music"), "music", partDone, "")
	put(t, a.music, "new.flac", "changed")
	whole := a.open
	a.open = func(path string) (openedFile, error) {
		f, err := os.Open(path)
		if err == nil && filepath.Base(path) == "Caf\xe9.flac" {
			return &badSector{f, 3}, nil
		}
		return f, err
	}
	p := wantPart(t, a.back(t, "music"), "music", partDone, "")
	if p.UnreadFiles != 1 || !p.OlderKept || !a.names(t)[good.FileName] {
		t.Fatalf("part = %+v, folder = %v; want the archive with the whole file kept", p, a.folder(t))
	}
	m, err := readArchiveManifest(a.archivePath(p.FileName))
	if err != nil || !slices.Equal(m.PartRead, []string{name}) || !slices.Equal(m.Unread, []string{name}) {
		t.Fatalf("manifest = %q, %q, %v", m.PartRead, m.Unread, err)
	}
	a.open = whole
	if p := wantPart(t, a.back(t, "music"), "music", partDone, ""); p.UnreadFiles != 0 || a.names(t)[good.FileName] {
		t.Fatalf("part = %+v, folder = %v; want the file read again", p, a.folder(t))
	}
}

// A library whose files come and go keeps an archive for each lot that went
// and says how many and how much, not one name after the other.
func TestSeveralOlderArchivesAreToldTogether(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	var bk Backup
	for week := range 6 {
		for i := range 5 {
			put(t, a.music, fmt.Sprintf("Shows/%d-%d.mp3", week, i), strings.Repeat("x", 10*(week+1)+i))
			os.Remove(filepath.Join(a.music, fmt.Sprintf("Shows/%d-%d.mp3", week-1, i)))
		}
		bk = a.back(t, "music")
	}
	p := wantPart(t, bk, "music", partDone, partShrunk)
	if p.OlderArchives != 5 || p.LostFiles != 25 || a.audio(t) != 6 {
		t.Fatalf("part = %+v, folder = %v; want five older archives", p, a.folder(t))
	}
	if words := bk.missed(); !strings.HasPrefix(words, "music lacks 25 files that 5 older archives of it hold, ") || !strings.Contains(words, "Restore files from them, or delete those whose files ") {
		t.Fatalf("announced as %q", words)
	}
	// As they are deleted, the rest is told.
	for id, old := range a.listed(t) {
		if wantAny(t, old, "music").HoldsLost {
			if err := a.Delete(context.Background(), nil, id, "music"); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if q := wantAny(t, a.get(t, bk.ID), "music"); q.OlderArchives != 4 || q.LostFiles != 20 || q.OlderBytes >= p.OlderBytes {
		t.Fatalf("part = %+v, want the four that are left", q)
	}
}

// Two backup disks used in turns, one always off site, are each kept to the
// policy: what is on the other one was not taken out by hand. The root of
// any two disks looks the same.
func TestTwoBackupDisksInTurns(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	a.keep(t, settingBackupKeep, "2")
	shelf := []string{t.TempDir(), t.TempDir()}
	var databases []string
	swap := func(from, to string) {
		t.Helper()
		entries, err := os.ReadDir(from)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if err := os.Rename(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for week := range 8 {
		swap(shelf[week%2], a.dir)
		put(t, a.music, fmt.Sprintf("week%d.flac", week), strings.Repeat("x", 10+week))
		// The first disk keeps the one the copy had too, which went there.
		want := 1
		if week > 0 && week%2 == 0 {
			want = 2
		}
		bk := a.back(t, "music")
		if a.audio(t) != want || bk.missed() != "" {
			t.Fatalf("week %d: %q, folder = %v; want %d of the music", week, bk.missed(), a.folder(t), want)
		}
		// Nor do those on the other disk push this one's out.
		if databases = append(databases, bk.FileName); week > 1 && !a.names(t)[databases[week-2]] {
			t.Fatalf("week %d: folder = %v, want the databases of two weeks before too", week, a.folder(t))
		}
		if week == 0 {
			// The second disk begins as a copy of the first, and they share
			// what is on it for good.
			if err := os.CopyFS(shelf[1], os.DirFS(a.dir)); err != nil {
				t.Fatal(err)
			}
		}
		swap(a.dir, shelf[week%2])
	}
}

// The backup drive that is not mounted leaves a bare folder a backup could
// fill the system disk with. A schedule stops there and says so, however
// few archives are kept, and one made by hand goes on, as onto a new disk.
func TestABackupFolderOnAnotherDisk(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	a.keep(t, settingBackupKeep, "1")
	var disk uint64 = 1
	a.disk = func(fs.FileInfo) uint64 { return disk }
	day := 0
	scheduled := func() error {
		t.Helper()
		day++
		put(t, a.music, "today.flac", strings.Repeat("x", day))
		bk, err := a.Create(ctx, nil, originScheduled, &BackupPlan{Libraries: []string{"music"}})
		if err == nil {
			err = a.Run(ctx, bk.ID)
		}
		return err
	}
	swap := func(from, to string, number uint64) {
		t.Helper()
		if err := os.RemoveAll(to); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
		disk = number
	}
	drive := a.dir + "-drive"
	// One earlier backup is enough: a drive nobody told the system to mount
	// is away at the first restart. So is the fifth.
	for _, before := range []int{1, 4} {
		for range before {
			if err := scheduled(); err != nil {
				t.Fatal(err)
			}
		}
		swap(a.dir, drive, 2)
		for range 2 {
			err := scheduled()
			wantKind(t, err, KindStorageUnwritable)
			if !strings.Contains(err.Error(), "its drive may not be mounted") || len(a.names(t)) != 0 {
				t.Fatalf("after %d: refused as %q, folder = %v", before, err, a.folder(t))
			}
		}
		// Mounted again it can have another number.
		swap(drive, a.dir, 3)
	}
	if err := scheduled(); err != nil {
		t.Fatalf("with the drive back: %v", err)
	}
	// The power cut that ends a backup half way keeps the drive away too:
	// what that one had saved is on no list of what the last left there.
	bk, err := a.Create(ctx, nil, originManual, &BackupPlan{})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.archiveDatabases(ctx, &backupRun{}, &bk); err != nil {
		t.Fatal(err)
	}
	a.save(ctx, &bk)
	a.SettleInterrupted(ctx)
	swap(a.dir, drive, 6)
	wantKind(t, scheduled(), KindStorageUnwritable)
	swap(drive, a.dir, 7)
	if err := scheduled(); err != nil {
		t.Fatalf("with the drive back after the power cut: %v", err)
	}
	// A new disk: by hand it is taken, and the schedule goes on with it.
	swap(a.dir, drive, 4)
	wantPart(t, a.back(t, "music"), "music", partDone, "")
	if err := scheduled(); err != nil {
		t.Fatalf("on the new disk: %v", err)
	}
	// Which is missed like the old one.
	swap(a.dir, a.dir+"-second", 8)
	wantKind(t, scheduled(), KindStorageUnwritable)
	swap(a.dir+"-second", a.dir, 4)
	// Two disks in turns, though a listing has forgotten what the other one
	// holds: its archives are there.
	swap(a.dir, a.dir+"-second", 5)
	for id := range a.listed(t) {
		if err := a.db.DeleteBackup(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	swap(drive, a.dir, 5)
	if err := scheduled(); err != nil {
		t.Fatalf("with the first disk in again: %v", err)
	}
	// Nor is a drive missed whose backups were all deleted here.
	for id := range a.listed(t) {
		if err := a.Delete(ctx, nil, id, ""); err != nil {
			t.Fatal(err)
		}
	}
	disk = 9
	if err := scheduled(); err != nil {
		t.Fatalf("after every backup was deleted: %v", err)
	}
}

// A backup folder that got another path is where somebody wants it, and
// from then on as good as the first.
func TestABackupFolderThatWasChanged(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	var disk uint64 = 1
	a.disk = func(fs.FileInfo) uint64 { return disk }
	scheduled := func() error {
		t.Helper()
		bk, err := a.Create(ctx, nil, originScheduled, &BackupPlan{Libraries: []string{"music"}})
		if err == nil {
			err = a.Run(ctx, bk.ID)
		}
		return err
	}
	for range 2 {
		if err := scheduled(); err != nil {
			t.Fatal(err)
		}
	}
	a.dir, disk = filepath.Join(t.TempDir(), "drive", "backups"), 2
	for range 2 {
		if err := scheduled(); err != nil {
			t.Fatalf("in the new folder: %v", err)
		}
	}
	if err := os.RemoveAll(a.dir); err != nil {
		t.Fatal(err)
	}
	disk = 1
	wantKind(t, scheduled(), KindStorageUnwritable)
}

// A folder whose archives are moved off to another machine, once a week or
// after every backup, is no drive that is away, though a restart numbers
// its disk anew.
func TestABackupFolderSomethingEmpties(t *testing.T) {
	t.Parallel()
	for name, every := range map[string]int{"after every backup": 1, "once a week": 4} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newAudioBackups(t)
			ctx := context.Background()
			var disk uint64 = 1
			a.disk = func(fs.FileInfo) uint64 { return disk }
			for day := range 12 {
				bk, err := a.Create(ctx, nil, originScheduled, &BackupPlan{Libraries: []string{"music"}})
				if err != nil {
					t.Fatalf("day %d: %v", day, err)
				}
				if err := a.Run(ctx, bk.ID); err != nil {
					t.Fatal(err)
				}
				if (day+1)%every == 0 {
					if err := os.RemoveAll(a.dir); err != nil {
						t.Fatal(err)
					}
				}
				// The first restart, after the folder was emptied once.
				if day > every {
					disk++
				}
			}
		})
	}
}

// A bigger disk in the port of the old one looks like a folder something
// emptied, but not for ever: away a month and a half later it is missed.
func TestABiggerBackupDisk(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	var disk uint64 = 1
	a.disk = func(fs.FileInfo) uint64 { return disk }
	clock, later := a.now, time.Duration(0)
	a.now = func() time.Time { return clock().Add(later) }
	scheduled := func() error {
		t.Helper()
		bk, err := a.Create(ctx, nil, originScheduled, &BackupPlan{Libraries: []string{"music"}})
		if err == nil {
			err = a.Run(ctx, bk.ID)
		}
		return err
	}
	for _, wait := range []time.Duration{0, folderEmptiedFor} {
		if err := scheduled(); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(a.dir); err != nil {
			t.Fatal(err)
		}
		if err := scheduled(); err != nil {
			t.Fatalf("onto the new disk: %v", err)
		}
		later += wait
	}
	if err := os.RemoveAll(a.dir); err != nil {
		t.Fatal(err)
	}
	disk = 2
	wantKind(t, scheduled(), KindStorageUnwritable)
}

// What a power cut left half written on a drive that came after the
// server's start goes with the next backup, before its room is asked for,
// and what is being written stays.
func TestWhatIsLeftOnALateDriveGoes(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	left, fresh := ".waxdeck-waxdeck-backup-20260102-030405.audio-music.zip.tmp-123", ".waxdeck-import.tmp-456"
	for _, name := range []string{left, fresh} {
		put(t, a.dir, name, "x")
	}
	now := a.now()
	if err := os.Chtimes(filepath.Join(a.dir, fresh), now, now); err != nil {
		t.Fatal(err)
	}
	plenty := a.free
	a.free = func(dir string) (int64, bool) {
		if a.names(t)[left] {
			return 0, true
		}
		return plenty(dir)
	}
	a.back(t, "music")
	if got := a.names(t); got[left] || !got[fresh] {
		t.Fatalf("folder = %v, want the leftover gone and the upload there", a.folder(t))
	}
}

// What the newest archive of a library lacks is said on every backup that
// holds it, and on none that holds an older one.
func TestWhatTheNewestArchiveLacksIsSaidOnIt(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	for i := range 5 {
		put(t, a.music, fmt.Sprintf("Lost/%d.flac", i), strings.Repeat("x", 10+i))
	}
	full := a.back(t, "music")
	os.RemoveAll(filepath.Join(a.music, "Lost"))
	less := a.back(t, "music")
	again := a.back(t, "music")
	rows := a.listed(t)
	for _, id := range []string{less.ID, again.ID} {
		if p := wantAny(t, rows[id], "music"); p.Reason != partShrunk || p.LostFiles != 5 || !p.OlderKept || p.HoldsLost {
			t.Fatalf("%s = %+v, want it to lack five", id, p)
		}
	}
	if p := wantAny(t, rows[full.ID], "music"); p.Reason != "" || p.OlderAtNS != 0 || !p.HoldsLost {
		t.Fatalf("the older one = %+v, want it to hold them", p)
	}
	// The staged plan says it too, read again as the archives are then.
	if _, err := a.StageRestore(context.Background(), nil, again.ID); err != nil {
		t.Fatal(err)
	}
	staged := func() BackupPart {
		t.Helper()
		plan, err := a.StagedRestore(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return wantAny(t, Backup{Parts: plan.Parts}, "music")
	}
	if p := staged(); p.LostFiles != 5 {
		t.Fatalf("staged = %+v, want what its library's archive lacks", p)
	}
	if err := a.Delete(context.Background(), nil, full.ID, "music"); err != nil {
		t.Fatal(err)
	}
	if p := staged(); p.LostFiles != 0 || p.Reason != "" {
		t.Fatalf("staged = %+v, want nothing said of an archive that is gone", p)
	}
}

// The databases restored on a new host from archives copied in by hand:
// this server wrote those, as it now knows, and the policy goes on over
// them.
func TestArchivesAreTheServersOwnAgainOnANewHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	old, fresh := newAudioBackups(t), newAudioBackups(t)
	bk := old.back(t, "music")
	music := bk.part("music").FileName
	old.moveTo(t, fresh, bk.FileName, music)
	whole := fresh.listed(t)[bk.ID]
	if whole.Origin != originImported || !wantAny(t, whole, "music").ByHand {
		t.Fatalf("copied in, the backup reads %+v, want it as somebody's", whole)
	}
	// The restored waxdeck.db names the server as the old one did, and
	// knows the old one's folder.
	if err := fresh.db.SettingSet(ctx, settingBackupServer, old.serverID(ctx), 1); err != nil {
		t.Fatal(err)
	}
	if err := fresh.db.SettingSet(ctx, settingBackupSeen, marshalJSON(old.lastSeen(ctx)), 1); err != nil {
		t.Fatal(err)
	}
	if err := fresh.PostRestoreSweep(ctx, RestoreReportLike{BackupID: bk.ID, FileName: bk.FileName, Backup: &whole}); err != nil {
		t.Fatal(err)
	}
	fresh.TakeInRestored(ctx)
	if got := fresh.listed(t)[bk.ID]; got.Origin != originManual || wantAny(t, got, "music").ByHand {
		t.Fatalf("restored, it reads %+v, want it as this server's", got)
	}
	if seen := fresh.lastSeen(ctx); seen.Wrote != "" {
		t.Fatalf("the last run's folder is still taken for %+v", seen)
	}
	put(t, fresh.music, "new.flac", "changed")
	fresh.back(t, "music")
	if fresh.names(t)[music] {
		t.Fatalf("folder = %v, want the newest of the music alone", fresh.folder(t))
	}
}

// Another server's archive of a library of the same name, uploaded since,
// takes nothing from the warning on the one that holds what is lost.
func TestAnUploadSilencesNoWarning(t *testing.T) {
	t.Parallel()
	old, a := newAudioBackups(t), newAudioBackups(t)
	for i := range 9 {
		put(t, a.music, fmt.Sprintf("Lost/%d.flac", i), strings.Repeat("x", 50+i))
	}
	good := a.back(t, "music")
	os.RemoveAll(filepath.Join(a.music, "Lost"))
	a.back(t, "music")
	theirs, err := os.Open(old.archivePath(wantPart(t, old.back(t, "music"), "music", partDone, "").FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer theirs.Close()
	if _, err := a.Import(context.Background(), nil, theirs, 0); err != nil {
		t.Fatal(err)
	}
	if p := wantAny(t, a.listed(t)[good.ID], "music"); !p.HoldsLost {
		t.Fatalf("part = %+v, want it said to hold what is lost", p)
	}
}

// An older archive whose directory cannot be read is no use to anybody, and
// is said to be there.
func TestAnOlderArchiveThatCannotBeCompared(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	good := wantPart(t, a.back(t, "music"), "music", partDone, "")
	raw, err := os.ReadFile(a.archivePath(good.FileName))
	if err != nil {
		t.Fatal(err)
	}
	clear(raw[len(raw)-40:])
	if err := os.WriteFile(a.archivePath(good.FileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	put(t, a.music, "new.flac", "changed")
	bk := a.back(t, "music")
	if p := wantPart(t, bk, "music", partDone, ""); p.OlderKept || p.OlderDamaged != 1 || !a.names(t)[good.FileName] {
		t.Fatalf("part = %+v, folder = %v", p, a.folder(t))
	}
	// The backup itself lacks nothing for it.
	const told = " An older archive of music could not be read, so nothing tells whether it holds files the newer one lacks. It is kept until you delete it."
	if bk.missed() != "" || bk.damaged() != told {
		t.Fatalf("announced as %q, %q", bk.missed(), bk.damaged())
	}
	said := func() {
		t.Helper()
		for id, row := range a.listed(t) {
			if q := row.part("music"); q.CannotRead != (q.FileName == good.FileName) {
				t.Fatalf("%s = %+v, want the damaged one said to be", id, q)
			}
		}
	}
	said()
	// Nor does it go unsaid where every archive is kept and nothing changed.
	a.keep(t, settingBackupAudioKeep, "0")
	wantPart(t, a.back(t, "music"), "music", partUnchanged, "")
	said()
	a.keep(t, settingBackupAudioKeep, "1")
	// Beside one that is kept for what was lost, both are said.
	for i := range 9 {
		put(t, a.music, fmt.Sprintf("Lost/%d.flac", i), strings.Repeat("x", 50+i))
	}
	a.back(t, "music")
	os.RemoveAll(filepath.Join(a.music, "Lost"))
	bk = a.back(t, "music")
	if !strings.HasPrefix(bk.missed(), "music lacks 9 files its archive of ") || bk.damaged() != told {
		t.Fatalf("announced as %q, %q", bk.missed(), bk.damaged())
	}
}

// An archive that landed as the server was killed, before its row had it,
// is its run's own: the policy goes on over it.
func TestAnArchiveThatLandedAsTheServerDied(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	bk := a.back(t, "music")
	name := bk.part("music").FileName
	bk.State, bk.Parts[1] = backupStateRunning, BackupPart{Kind: partAudio, Library: "music", State: partPending}
	if err := a.db.UpdateBackup(ctx, bk.row()); err != nil {
		t.Fatal(err)
	}
	a.SettleInterrupted(ctx)
	wantPart(t, a.listed(t)[bk.ID], "music", partDone, "")
	put(t, a.music, "new.flac", "changed")
	a.back(t, "music")
	if a.names(t)[name] {
		t.Fatalf("folder = %v, want the newest alone", a.folder(t))
	}
}

// What is lost stays in one archive, the one with the most files, and not
// in every older one that has it.
func TestRetentionKeepsALossInOneArchive(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	a.keep(t, settingBackupAudioKeep, "0")
	for i := range 5 {
		put(t, a.music, fmt.Sprintf("Lost/%d.flac", i), strings.Repeat("x", 10+i))
	}
	first := wantPart(t, a.back(t, "music"), "music", partDone, "").FileName
	put(t, a.music, "new.flac", "one more")
	second := wantPart(t, a.back(t, "music"), "music", partDone, "").FileName
	a.keep(t, settingBackupAudioKeep, "1")
	os.RemoveAll(filepath.Join(a.music, "Lost"))
	p := wantPart(t, a.back(t, "music"), "music", partDone, partShrunk)
	if got := a.names(t); got[first] || !got[second] || p.OlderArchives != 1 || p.LostFiles != 5 {
		t.Fatalf("part = %+v, folder = %v; want %s alone beside the newest", p, a.folder(t), second)
	}
}

// Files moved to other folders are the files they were.
func TestMovedFilesAreNotLost(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	for i := range 9 {
		put(t, a.music, fmt.Sprintf("Artist/Album/1%d.flac", i), strings.Repeat("x", i))
	}
	old := wantPart(t, a.back(t, "music"), "music", partDone, "")
	if err := os.Rename(filepath.Join(a.music, "Artist"), filepath.Join(a.music, "The Artist")); err != nil {
		t.Fatal(err)
	}
	bk := a.back(t, "music")
	wantPart(t, bk, "music", partDone, "")
	if words := bk.missed(); words != "" || a.names(t)[old.FileName] {
		t.Fatalf("announced as %q, folder %v", words, a.folder(t))
	}
	// One that turns up stands for one that went, not for all alike.
	for i := range 5 {
		put(t, a.music, fmt.Sprintf("Covers/%d.jpg", i), "the same picture")
	}
	a.back(t, "music")
	os.RemoveAll(filepath.Join(a.music, "Covers"))
	put(t, a.music, "Elsewhere/cover.jpg", "the same picture")
	if p := wantPart(t, a.back(t, "music"), "music", partDone, partShrunk); p.LostFiles != 4 {
		t.Fatalf("part = %+v, want four of the five lost", p)
	}
}

// Who keeps several archives hears of a loss once, and is not sent to
// delete them one by one.
func TestALossIsToldOnceWhereArchivesStayAnyway(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	a.keep(t, settingBackupAudioKeep, "0")
	for i := range 9 {
		put(t, a.music, fmt.Sprintf("Pool/%d.flac", i), fmt.Sprint("on the second disk ", i))
	}
	a.back(t, "music")
	put(t, a.music, "new.flac", "one more")
	a.back(t, "music")
	os.RemoveAll(filepath.Join(a.music, "Pool"))
	less := a.back(t, "music")
	p := wantPart(t, less, "music", partDone, partShrunk)
	if p.LostFiles != 9 || p.OlderKept {
		t.Fatalf("part = %+v", p)
	}
	if words := less.missed(); !strings.HasPrefix(words, "music lacks 9 files its archive of ") || strings.Contains(words, "delete") {
		t.Fatalf("announced as %q", words)
	}
	// Deleting the one that has them is warned of all the same.
	alone := func() (n int) {
		for _, bk := range a.listed(t) {
			if bk.part("music").HoldsLost {
				n++
			}
		}
		return n
	}
	if n := alone(); n != 1 {
		t.Fatalf("%d archives are said to hold what is lost, want one", n)
	}
	wantPart(t, a.back(t, "music"), "music", partUnchanged, "")
	if n := alone(); n != 1 {
		t.Fatalf("%d archives are said to hold what is lost, want one though nothing changed", n)
	}
	// Nor is it told again for fewer being kept, the one that has them too.
	a.keep(t, settingBackupAudioKeep, "2")
	if bk := a.back(t, "music"); bk.missed() != "" || a.audio(t) != 2 || alone() != 1 {
		t.Fatalf("announced as %q, folder = %v", bk.missed(), a.folder(t))
	}
	a.keep(t, settingBackupAudioKeep, "0")
	put(t, a.music, "newer.flac", "and another")
	if bk := a.back(t, "music"); bk.missed() != "" {
		t.Fatalf("announced as %q", bk.missed())
	}
	if n := alone(); n != 1 {
		t.Fatalf("%d archives are said to hold what is lost, want one still", n)
	}
	if p := wantAny(t, a.get(t, less.ID), "music"); p.Reason != "" || p.LostFiles != 0 {
		t.Fatalf("the backup that told of it reads %+v, want that left to the newest archive", p)
	}
}

// A backup of the databases alone has compared no library's archives, and
// lets none go, whatever the count says by now.
func TestABackupLetsGoOfWhatItLookedAt(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	a.keep(t, settingBackupAudioKeep, "2")
	first := wantPart(t, a.back(t, "music"), "music", partDone, "")
	put(t, a.music, "new.flac", "changed")
	a.back(t, "music")
	a.keep(t, settingBackupAudioKeep, "1")
	a.back(t)
	if !a.names(t)[first.FileName] {
		t.Fatalf("folder = %v, want both archives", a.folder(t))
	}
	a.back(t, "music")
	if a.names(t)[first.FileName] {
		t.Fatalf("folder = %v, want the newest alone", a.folder(t))
	}
}

// One of this server's own that somebody deleted here and puts back from a
// copy is theirs to delete again, not the policy's.
func TestACopyPutBackStays(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	first := a.back(t, "music")
	name := first.part("music").FileName
	if err := a.db.DeleteBackup(context.Background(), first.ID); err != nil {
		t.Fatal(err)
	}
	a.listed(t)
	for _, change := range []string{"new.flac", "newer.flac"} {
		put(t, a.music, change, "changed")
		a.back(t, "music")
	}
	if !a.names(t)[name] || len(a.folder(t)) != 5 {
		t.Fatalf("folder = %v, want the copy beside the newest", a.folder(t))
	}
}

// An archive somebody took to a shelf and brings back, to put an album back
// from it, is not the policy's to delete.
func TestAnArchiveBroughtBackStays(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	for i := range 20 {
		put(t, a.music, fmt.Sprintf("More/%d.flac", i), strings.Repeat("x", 10+i))
	}
	first := wantPart(t, a.back(t, "music"), "music", partDone, "")
	shelf := filepath.Join(t.TempDir(), "shelf.zip")
	if err := os.Rename(a.archivePath(first.FileName), shelf); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(a.music, "Artist/Album/01 One.flac"))
	a.back(t, "music")
	if err := os.Rename(shelf, a.archivePath(first.FileName)); err != nil {
		t.Fatal(err)
	}
	put(t, a.music, "new.flac", "changed")
	a.back(t, "music")
	if !a.names(t)[first.FileName] {
		t.Fatalf("folder = %v, want the one that was brought back", a.folder(t))
	}
}

// One brought back that is the library's newest speaks for it as it did:
// of an older one that has what it lacks.
func TestTheNewestArchiveBroughtBackStillSpeaks(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	for i := range 9 {
		put(t, a.music, fmt.Sprintf("Lost/%d.flac", i), strings.Repeat("x", 10+i))
	}
	full := a.back(t, "music")
	os.RemoveAll(filepath.Join(a.music, "Lost"))
	less := wantAny(t, a.back(t, "music"), "music").FileName
	shelf := filepath.Join(t.TempDir(), "shelf.zip")
	if err := os.Rename(a.archivePath(less), shelf); err != nil {
		t.Fatal(err)
	}
	a.back(t)
	if err := os.Rename(shelf, a.archivePath(less)); err != nil {
		t.Fatal(err)
	}
	last := a.back(t, "music")
	rows := a.listed(t)
	p := wantAny(t, rows[last.ID], "music")
	if p.FileName != less || p.State != partUnchanged || p.LostFiles != 9 || !wantAny(t, rows[full.ID], "music").HoldsLost {
		t.Fatalf("newest = %+v, older = %+v; want the nine files told of", p, rows[full.ID].Parts)
	}
}

// A backup drive that is away for a night, its mount point standing in for
// it, is no archive taken out: the policy goes on over what is on it.
func TestABackupDriveAwayForANight(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	first := wantPart(t, a.back(t, "music"), "music", partDone, "")
	drive := a.dir + "-drive"
	if err := os.Rename(a.dir, drive); err != nil {
		t.Fatal(err)
	}
	put(t, a.music, "new.flac", "changed")
	a.back(t, "music")
	a.back(t, "music")
	if err := os.RemoveAll(a.dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(drive, a.dir); err != nil {
		t.Fatal(err)
	}
	if !a.names(t)[first.FileName] {
		t.Fatal("the archive on the drive went while it was away")
	}
	put(t, a.music, "newer.flac", "changed again")
	last := wantPart(t, a.back(t, "music"), "music", partDone, "")
	if got := a.names(t); got[first.FileName] || !got[last.FileName] {
		t.Fatalf("folder = %v, want the newest alone", a.folder(t))
	}
}

// The archive a staged restore waits for stays until the restart: without
// it the server would refuse to start.
func TestRetentionLeavesAStagedArchive(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	a.keep(t, settingBackupKeep, "1")
	staged := a.back(t)
	if _, err := a.StageRestore(ctx, nil, staged.ID); err != nil {
		t.Fatal(err)
	}
	a.back(t)
	if !a.names(t)[staged.FileName] {
		t.Fatal("retention took the archive a staged restore needs")
	}
	if err := a.CancelStagedRestore(ctx, nil); err != nil {
		t.Fatal(err)
	}
	a.back(t)
	if a.names(t)[staged.FileName] {
		t.Fatal("an archive nothing needs outlived the count")
	}
}

// An archive files are being put back from is left alone, by retention and
// by a delete.
func TestArchivesInUseByARestore(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	first := a.back(t, "music")
	name := first.part("music").FileName
	task := newToolTask(&UserCtx{ID: "01JZX5N8QW3F4V9T2B7KD3M9R6"}, taskTypeRestoreFiles, "",
		toolTaskParams{BackupID: first.ID, Restores: []fileRestoreParams{{Library: "music", Into: "music", Archive: name}}}, "")
	task.LockKey = restoreFilesLock
	if _, err := a.db.InsertLockedToolTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	put(t, a.music, "new.flac", "changed")
	a.back(t, "music")
	if !a.names(t)[name] {
		t.Fatal("retention took an archive files are being restored from")
	}
	for _, library := range []string{"", "music"} {
		if err := a.Delete(ctx, nil, first.ID, library); KindOf(err) != KindConflict {
			t.Fatalf("delete(%q) = %v, want refused", library, err)
		}
	}
}

// Deleting a backup keeps the archive a later one points at. Deleting a
// library's archive takes it from every backup that holds it.
func TestDeletingWhatBackupsShare(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	first, second := a.back(t, "music"), a.back(t, "music")
	name := first.part("music").FileName
	if err := a.Delete(ctx, nil, first.ID, ""); err != nil {
		t.Fatal(err)
	}
	rows := a.listed(t)
	if _, still := rows[first.ID]; still || a.names(t)[first.FileName] {
		t.Fatal("the deleted backup is there still")
	}
	wantPart(t, rows[second.ID], "music", partUnchanged, "")

	third := a.back(t, "music")
	if err := a.Delete(ctx, nil, third.ID, "music"); err != nil {
		t.Fatal(err)
	}
	if a.names(t)[name] {
		t.Fatal("the deleted archive is there still")
	}
	rows = a.listed(t)
	for _, id := range []string{second.ID, third.ID} {
		wantPart(t, rows[id], "music", partRemoved, "")
		wantPart(t, rows[id], "", partDone, "")
	}
	if err := a.Delete(ctx, nil, third.ID, "music"); KindOf(err) != KindConflict {
		t.Fatalf("deleting it again = %v, want refused", err)
	}
	// And the next backup writes it anew.
	wantPart(t, a.back(t, "music"), "music", partDone, "")
}

// A backup that is running may point at an earlier one's archive, which
// can then be deleted neither way until it ends.
func TestDeletingUnderARunningBackup(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	other := filepath.Join(t.TempDir(), "books")
	put(t, other, "Artist/Album/02 Two.flac", "a book")
	a.have = append(a.have, backupSource{Name: "books", Path: other, Media: "audiobook", ItemCount: 1})
	first := a.back(t, "music")
	reached, let := a.holdAt(t)
	bk, err := a.Create(ctx, nil, originManual, &BackupPlan{Libraries: []string{"music", "books"}})
	if err != nil {
		t.Fatal(err)
	}
	ran := make(chan error, 1)
	go func() { ran <- a.Run(ctx, bk.ID) }()
	<-reached
	if err := a.Delete(ctx, nil, first.ID, "music"); KindOf(err) != KindConflict {
		t.Errorf("deleting the archive the running backup points at = %v, want refused", err)
	}
	if err := a.Delete(ctx, nil, first.ID, ""); err != nil {
		t.Errorf("deleting the earlier backup: %v", err)
	}
	let()
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	if p := wantPart(t, a.get(t, bk.ID), "music", partUnchanged, ""); !a.names(t)[p.FileName] {
		t.Fatal("the archive went from under the running backup")
	}
}

// Backups that saved nothing are listed until one does, a few of them, and
// then go.
func TestBackupsThatSavedNothingGo(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	fail := func() {
		t.Helper()
		bk, err := a.Create(ctx, nil, originScheduled, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Run(ctx, bk.ID); err == nil {
			t.Fatal("the run succeeded")
		}
	}
	a.catalog = testCatalog{fail: true}
	for range backupFailedKept + 3 {
		fail()
	}
	if rows := a.listed(t); len(rows) != backupFailedKept {
		t.Fatalf("%d failed backups are listed, want the newest %d", len(rows), backupFailedKept)
	}
	a.catalog = testCatalog{}
	good := a.back(t)
	if rows := a.listed(t); len(rows) != 1 || rows[good.ID].State != backupStateDone {
		t.Fatalf("rows = %+v, want the one that saved something", rows)
	}
}

// moveTo copies this server's archives named by keep into another's folder.
func (a *audioBackups) moveTo(t *testing.T, other *audioBackups, names ...string) {
	t.Helper()
	if err := os.MkdirAll(other.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		raw, err := os.ReadFile(a.archivePath(name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(other.archivePath(name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Archives put into the folder of a new server are listed as imported ones,
// those of one run as one backup, whenever they come, and are kept
// whatever the policy. What is no archive, or not whole yet, is not.
func TestArchivesPutIntoTheFolderAreTakenIn(t *testing.T) {
	t.Parallel()
	old, fresh := newAudioBackups(t), newAudioBackups(t)
	bk := old.back(t, "music")
	music := bk.part("music").FileName
	old.moveTo(t, fresh, bk.FileName)
	put(t, fresh.dir, "photos.zip", "another tool's")
	// Another name is left alone, whatever it holds.
	raw, err := os.ReadFile(old.archivePath(music))
	if err != nil {
		t.Fatal(err)
	}
	put(t, fresh.dir, "elsewhere.zip", string(raw))
	put(t, fresh.dir, "waxdeck-backup-torn.zip", "PK, and then nothing")

	rows := fresh.listed(t)
	got, ok := rows[bk.ID]
	if !ok || len(rows) != 1 || got.Origin != originImported || got.State != backupStateDone || len(got.Parts) != 1 {
		t.Fatalf("rows = %+v, want the databases of %s as an imported backup", rows, bk.ID)
	}
	if got.CreatedAtNS != bk.Parts[0].WrittenAtNS {
		t.Fatalf("it is dated %v, want when it was made", time.Unix(0, got.CreatedAtNS))
	}
	// The music arrives later, and joins the same backup.
	old.moveTo(t, fresh, music)
	got = fresh.listed(t)[bk.ID]
	if p := wantPart(t, got, "music", partDone, ""); p.Files != 3 || p.Media != "music" || p.Fingerprint != bk.part("music").Fingerprint {
		t.Fatalf("part = %+v", p)
	}
	// The torn one is read again once it is whole.
	if raw, err = os.ReadFile(old.archivePath(old.back(t).FileName)); err != nil {
		t.Fatal(err)
	}
	put(t, fresh.dir, "waxdeck-backup-torn.zip", string(raw))
	if rows := fresh.listed(t); len(rows) != 2 {
		t.Fatalf("rows = %+v, want the archive that finished copying", rows)
	}
	// Exempt from retention, as an upload is.
	fresh.keep(t, settingBackupKeep, "1")
	fresh.back(t, "music")
	put(t, fresh.music, "new.flac", "changed")
	fresh.back(t, "music")
	names := fresh.names(t)
	if !names[bk.FileName] || !names[music] || !names["photos.zip"] {
		t.Fatalf("folder = %v, want what was put there", fresh.folder(t))
	}
}

// An archive that is not in the folder keeps nothing: taken away by hand,
// or on a drive that was not mounted when it was looked for, it does not
// push out the copy there is.
func TestRetentionCountsWhatIsThere(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	a.keep(t, settingBackupAudioKeep, "2")
	first := wantPart(t, a.back(t, "music"), "music", partDone, "").FileName
	put(t, a.music, "new.flac", "changed")
	second := wantPart(t, a.back(t, "music"), "music", partDone, "").FileName
	if err := os.Remove(a.archivePath(second)); err != nil {
		t.Fatal(err)
	}
	// Two are to be kept, and there are two.
	put(t, a.music, "newer.flac", "changed again")
	bk := a.back(t, "music")
	third := wantPart(t, bk, "music", partDone, "").FileName
	if got := a.names(t); !got[first] || !got[third] || bk.missed() != "" {
		t.Fatalf("folder = %v, announced as %q; want %s and %s", a.folder(t), bk.missed(), first, third)
	}
	if err := os.Remove(a.archivePath(third)); err != nil {
		t.Fatal(err)
	}
	a.keep(t, settingBackupAudioKeep, "1")
	os.RemoveAll(a.music)
	wantPart(t, a.back(t, "music"), "music", partSkipped, partUnreachable)
	if !a.names(t)[first] {
		t.Fatalf("folder = %v, want the one copy there is, %s", a.folder(t), first)
	}
}

// An archive cut off on its way to another disk is not the library's
// backup, until the rest of it is there.
func TestAnArchiveThatIsNotWholeIsMissing(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	first := a.back(t, "music")
	p := wantPart(t, first, "music", partDone, "")
	raw, err := os.ReadFile(a.archivePath(p.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(a.archivePath(p.FileName), p.SizeBytes/2); err != nil {
		t.Fatal(err)
	}
	wantPart(t, a.listed(t)[first.ID], "music", partMissing, "")
	if again := wantPart(t, a.back(t, "music"), "music", partDone, ""); again.FileName == p.FileName {
		t.Fatalf("the backup points at half an archive: %+v", again)
	}
	if !a.names(t)[p.FileName] {
		t.Fatal("the file being copied in was taken away")
	}
	if err := os.WriteFile(a.archivePath(p.FileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	wantPart(t, a.listed(t)[first.ID], "music", partDone, "")
}

// The backup that just ended is the newest, whatever a clock that ran ahead
// once has dated later.
func TestAClockThatRanAheadCostsNoArchive(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	a.keep(t, settingBackupKeep, "1")
	was := a.now
	a.now = func() time.Time { return was().AddDate(5, 0, 0) }
	ahead := a.back(t, "music")
	a.now = was
	put(t, a.music, "new.flac", "changed")
	bk := a.back(t, "music")
	wantPart(t, bk, "", partDone, "")
	wantPart(t, bk, "music", partDone, "")
	if rows := a.listed(t); len(rows) != 1 || rows[bk.ID].ID == "" {
		t.Fatalf("rows = %+v, want the newest alone and %s gone", rows, ahead.ID)
	}
}

// Archives somebody put there count toward nothing: a newer one of theirs
// does not push out this server's own.
func TestImportedArchivesDoNotCount(t *testing.T) {
	t.Parallel()
	old, a := newAudioBackups(t), newAudioBackups(t)
	own := a.back(t, "music")
	put(t, old.music, "new.flac", "changed")
	old.now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	theirs := old.back(t, "music")
	old.moveTo(t, a, theirs.part("music").FileName)
	a.listed(t)
	if err := a.applyRetention(context.Background(), "", nil); err != nil {
		t.Fatal(err)
	}
	if got := a.folder(t); len(got) != 3 || !slices.Contains(got, own.part("music").FileName) {
		t.Fatalf("folder = %v, want this server's archive beside the imported one", got)
	}
}

// A library put back from another server's archive is unchanged from it,
// so the first backup here does not write it all again.
func TestAnImportedArchiveCountsAsTheLast(t *testing.T) {
	t.Parallel()
	old, fresh := newAudioBackups(t), newAudioBackups(t)
	bk := old.back(t, "music")
	old.moveTo(t, fresh, bk.part("music").FileName)
	fresh.listed(t)
	if p := wantPart(t, fresh.back(t, "music"), "music", partUnchanged, ""); p.FileName != bk.part("music").FileName {
		t.Fatalf("part = %+v", p)
	}
}

// After a restore the backups table is the one the snapshot held: the
// newer archives are in the folder and in no row. They come back as this
// server's own, so retention goes on with them, and one the snapshot calls
// cut short is whole again.
func TestAServersOwnArchivesComeBackAsTheyWere(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	first, second := a.back(t, "music"), a.back(t, "music")
	// The table as the snapshot of the second had it.
	if err := a.db.DeleteBackup(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	cut := wdb.Backup{ID: second.ID, State: backupStateFailed, Origin: originManual, FileName: second.FileName,
		Error: "interrupted by a server restart", CreatedAtNS: second.CreatedAtNS, FinishedAtNS: second.CreatedAtNS,
		Contents: `{"parts":[{"kind":"databases","state":"pending"},{"kind":"audio","library":"music","state":"pending"}]}`}
	if err := a.db.UpdateBackup(ctx, cut); err != nil {
		t.Fatal(err)
	}
	a.TakeInRestored(ctx)
	rows := a.listed(t)
	if len(rows) != 2 || rows[first.ID].Origin != originManual || rows[second.ID].State != backupStateDone || rows[second.ID].Error != "" {
		t.Fatalf("rows = %+v, want both backups whole", rows)
	}
	wantPart(t, rows[first.ID], "music", partDone, "")
	wantPart(t, rows[second.ID], "", partDone, "")
	a.keep(t, settingBackupKeep, "1")
	put(t, a.music, "new.flac", "changed")
	a.back(t, "music")
	if got := a.folder(t); len(got) != 2 {
		t.Fatalf("folder = %v, want one archive of each kind", got)
	}
}

// A copy of an archive that is listed adds nothing, and an archive missing
// from the folder says so and is back once it is.
func TestCopiesAndMissingArchives(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	bk := a.back(t)
	raw, err := os.ReadFile(a.archivePath(bk.FileName))
	if err != nil {
		t.Fatal(err)
	}
	copied := strings.TrimSuffix(bk.FileName, ".zip") + " (1).zip"
	if err := os.WriteFile(a.archivePath(copied), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if rows := a.listed(t); len(rows) != 1 || rows[bk.ID].FileName != bk.FileName || rows[bk.ID].Parts[0].FileName != bk.FileName {
		t.Fatalf("rows = %+v, want the one backup as it was", rows)
	}
	os.Remove(a.archivePath(copied))
	os.Rename(a.archivePath(bk.FileName), filepath.Join(a.dir, "aside"))
	wantPart(t, a.listed(t)[bk.ID], "", partMissing, "")
	if _, err := a.ArchivePath(ctx, bk.ID, ""); KindOf(err) != KindNotFound {
		t.Fatalf("path = %v, want not found", err)
	}
	if _, err := a.StageRestore(ctx, nil, bk.ID); KindOf(err) != KindConflict {
		t.Fatalf("stage = %v, want refused", err)
	}
	os.Rename(filepath.Join(a.dir, "aside"), a.archivePath(bk.FileName))
	wantPart(t, a.listed(t)[bk.ID], "", partDone, "")
	// Under another name it is the same archive.
	os.Rename(a.archivePath(bk.FileName), a.archivePath(copied))
	if got := a.listed(t)[bk.ID]; got.FileName != copied {
		t.Fatalf("backup = %+v, want the renamed archive", got)
	}
}

// An upload takes a library's archive as it takes the databases', and one
// this server made is a backup of its own beside the one it came from.
func TestImportingALibrarysArchive(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	bk := a.back(t, "music")
	raw, err := os.ReadFile(a.archivePath(bk.part("music").FileName))
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Import(ctx, nil, bytes.NewReader(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID == bk.ID || got.Origin != originImported || !strings.HasSuffix(got.FileName, ".audio-music.zip") {
		t.Fatalf("imported = %+v", got)
	}
	wantPart(t, got, "music", partDone, "")
	if _, err := a.StageRestore(ctx, nil, got.ID); KindOf(err) != KindConflict {
		t.Fatalf("staging it = %v, want refused: it has no databases", err)
	}
	if rows := a.listed(t); len(rows) != 2 {
		t.Fatalf("rows = %+v, want both", rows)
	}
	a.dir = filepath.Join(a.dir, "file-in-the-way")
	put(t, filepath.Dir(a.dir), "file-in-the-way", "")
	if _, err := a.Import(ctx, nil, io.LimitReader(bytes.NewReader(raw), 10), 0); err == nil {
		t.Fatal("imported into a folder that is a file")
	}
}

// A folder that refuses the server is said before anything is claimed.
func TestABackupFolderThatRefusesTheServer(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes everywhere")
	}
	a := newAudioBackups(t)
	if err := os.MkdirAll(a.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(a.dir, 0o700) })
	_, err := a.Create(context.Background(), nil, originManual, nil)
	wantKind(t, err, KindStorageUnwritable)
	if RefusalParams(err)["reason"] != "backup-folder" {
		t.Fatalf("params = %v", RefusalParams(err))
	}
	if rows := a.listed(t); len(rows) != 0 {
		t.Fatalf("rows = %+v, want none", rows)
	}
	c, err := a.Components(context.Background())
	if err != nil || c.FolderWritable {
		t.Fatalf("components = %+v, %v; want the folder told as refusing", c, err)
	}
}

// What a crash left half written goes at the start, by this server's own
// names: the folder may be shared with other tools.
func TestSweepingWhatACrashLeft(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	for _, name := range []string{
		".waxdeck-waxdeck-backup-20260102-030405.zip.tmp-123", ".waxdeck-bu-01JZX5N8QW3F4V9T2B7KD3M9R6-waxbin.tmp.part",
		".photos.zip.tmp-9", "waxdeck-backup-20260102-030405.zip",
	} {
		put(t, a.dir, name, "x")
	}
	// The snapshots of the databases are made beside them.
	snapshot := ".waxdeck-bu-01JZX5N8QW3F4V9T2B7KD3M9R6-waxdeck.tmp.part"
	put(t, a.dataDir, snapshot, "x")
	put(t, a.dataDir, archiveEntryWaxbin, "x")
	a.SweepTempFiles(context.Background())
	if got := a.folder(t); !slices.Equal(got, []string{".photos.zip.tmp-9", "waxdeck-backup-20260102-030405.zip"}) {
		t.Fatalf("folder = %v", got)
	}
	if _, err := os.Stat(filepath.Join(a.dataDir, snapshot)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the half-made snapshot is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(a.dataDir, archiveEntryWaxbin)); err != nil {
		t.Fatal(err)
	}
}

// The databases a restore set aside go after a month, and nothing else in
// the data folder does.
func TestSweepingWhatOldRestoresSetAside(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	dir := a.dataDir
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }
	stay := []string{"waxdeck.db", "waxbin.db.pre-restore-20260201-000000", "waxbin.db.pre-restore-notes", "secret.key"}
	for _, name := range append([]string{"waxbin.db.pre-restore-20260101-000000", "waxdeck.db-wal.pre-restore-20260101-000000"}, stay...) {
		put(t, dir, name, "x")
	}
	a.sweepSetAside(context.Background())
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	slices.Sort(stay)
	if !slices.Equal(left, stay) {
		t.Fatalf("left = %v, want %v", left, stay)
	}
}
