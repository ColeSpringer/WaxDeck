package service

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/colespringer/waxbin/port"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// audioBackups is a Backups over real folders: a library named music, and
// whatever a test adds to sources.
type audioBackups struct {
	*Backups
	db    *wdb.DB
	music string
	have  []backupSource
}

func newAudioBackups(t *testing.T) *audioBackups {
	t.Helper()
	b, _, _ := newTestBackups(t)
	return withMusic(t, b)
}

// withMusic gives b the library named music, and plenty of room.
func withMusic(t *testing.T, b *Backups) *audioBackups {
	t.Helper()
	a := &audioBackups{Backups: b, db: b.core.db, music: filepath.Join(t.TempDir(), "music")}
	a.have = []backupSource{{Name: "music", Path: a.music, Media: "music", ItemCount: 3}}
	b.sourcesHook = func() ([]backupSource, error) { return a.have, nil }
	b.free = func(string) (int64, bool) { return 1 << 40, true }
	put(t, a.music, "Artist/Album/01 One.flac", "one")
	put(t, a.music, "Artist/Album/02 Two.flac", "two two")
	put(t, a.music, "Artist/Album/cover.jpg", "picture")
	return a
}

// put writes a file under dir, modified on a fixed day.
func put(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2025, 5, 1, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// back makes a backup of the databases and libraries, and answers it.
func (a *audioBackups) back(t *testing.T, libraries ...string) Backup {
	t.Helper()
	return a.backPlan(t, BackupPlan{Libraries: libraries})
}

func (a *audioBackups) backPlan(t *testing.T, plan BackupPlan) Backup {
	t.Helper()
	ctx := context.Background()
	bk, err := a.Create(ctx, nil, originManual, &plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Run(ctx, bk.ID); err != nil {
		t.Fatal(err)
	}
	return a.get(t, bk.ID)
}

func (a *audioBackups) get(t *testing.T, id string) Backup {
	t.Helper()
	bk, err := a.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return bk
}

// wantPart is library's part of bk, in the state and for the reason given.
func wantPart(t *testing.T, bk Backup, library, state, reason string) BackupPart {
	t.Helper()
	p := bk.part(library)
	if p == nil {
		t.Fatalf("the backup has no part for %q: %+v", library, bk.Parts)
	}
	if p.State != state || p.Reason != reason {
		t.Fatalf("%q reads %s (%s, %s), want %s (%s)", library, p.State, p.Reason, p.Error, state, reason)
	}
	return *p
}

// archiveHolds are an archive's entries but for the manifest, by name.
func (a *audioBackups) archiveHolds(t *testing.T, fileName string) map[string]*zip.File {
	t.Helper()
	zr, err := zip.OpenReader(a.archivePath(fileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { zr.Close() })
	out := map[string]*zip.File{}
	for _, f := range zr.File {
		if f.Name != archiveEntryManifest {
			out[f.Name] = f
		}
	}
	return out
}

// names are the names the backup folder holds.
func (a *audioBackups) names(t *testing.T) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
	}
	return names
}

// wantAny is the part of library, which has an archive.
func wantAny(t *testing.T, bk Backup, library string) BackupPart {
	t.Helper()
	p := bk.part(library)
	if p == nil || !p.held() {
		t.Fatalf("%q = %+v, want an archive", library, p)
	}
	return *p
}

func (a *audioBackups) folder(t *testing.T) []string {
	t.Helper()
	var out []string
	for name := range a.names(t) {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func body(t *testing.T, f *zip.File) string {
	t.Helper()
	rc, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	raw, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A backup nobody chose a library for is the databases alone, as every one
// was before there was a choice.
func TestABackupTakesTheDatabasesAloneUnlessAsked(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	bk := createAndRun(t, a.Backups)
	if len(bk.Parts) != 1 || bk.State != backupStateDone {
		t.Fatalf("backup = %+v, want the databases alone", bk)
	}
	if got := a.folder(t); !slices.Equal(got, []string{bk.FileName}) {
		t.Fatalf("folder = %v, want %s alone", got, bk.FileName)
	}
	p := wantPart(t, bk, "", partDone, "")
	if p.Compression != compressBalanced || p.SizeBytes != bk.SizeBytes {
		t.Fatalf("databases = %+v", p)
	}
}

// A chosen library's files go into an archive of their own, stored as they
// are under the library's name, with their times and the files beside the
// audio, and the manifest last.
func TestALibrarysFilesGoIntoTheirOwnArchive(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	bk := a.back(t, "music")
	p := wantPart(t, bk, "music", partDone, "")
	if p.Files != 3 || p.Compression != compressNone || p.UnreadFiles != 0 || p.WrittenAtNS == 0 {
		t.Fatalf("part = %+v", p)
	}
	if want := strings.TrimSuffix(bk.FileName, ".zip") + ".audio-music.zip"; p.FileName != want {
		t.Fatalf("archive is named %s, want %s", p.FileName, want)
	}
	held := a.archiveHolds(t, p.FileName)
	if len(held) != 3 {
		t.Fatalf("entries = %v", held)
	}
	f := held["music/Artist/Album/02 Two.flac"]
	if f == nil || f.Method != zip.Store || body(t, f) != "two two" {
		t.Fatalf("entry = %+v", f)
	}
	if want := time.Date(2025, 5, 1, 10, 0, 0, 0, time.UTC); !f.Modified.Equal(want) {
		t.Fatalf("entry is dated %v, want the file's %v", f.Modified, want)
	}
	m, err := readArchiveManifest(a.archivePath(p.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != partAudio || m.Library != "music" || m.Backup != bk.ID || m.Files != 3 || m.Bytes != int64(len("one")+len("two two")+len("picture")) {
		t.Fatalf("manifest = %+v", m)
	}
	if bk.SizeBytes != p.SizeBytes+bk.Parts[0].SizeBytes {
		t.Fatalf("size = %d, want what both archives take", bk.SizeBytes)
	}
}

// Compression is packed as asked: stored, or deflated tighter by the preset.
func TestTheCompressionPresets(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	put(t, a.music, "long.wav", strings.Repeat("a wave that repeats itself. ", 40000))
	sizes := map[string]int64{}
	for _, preset := range []string{compressNone, compressFast, compressBalanced, compressSmall} {
		bk := a.backPlan(t, BackupPlan{Libraries: []string{"music"}, AudioCompression: preset, DatabaseCompression: preset})
		p := wantPart(t, bk, "music", partDone, "")
		sizes[preset] = p.SizeBytes
		want := zip.Deflate
		if preset == compressNone {
			want = zip.Store
		}
		for _, f := range a.archiveHolds(t, p.FileName) {
			if f.Method != want {
				t.Errorf("%s: %s has method %d, want %d", preset, f.Name, f.Method, want)
			}
		}
		for _, f := range a.archiveHolds(t, bk.FileName) {
			if f.Method != want {
				t.Errorf("%s: %s has method %d, want %d", preset, f.Name, f.Method, want)
			}
		}
		if p.Compression != preset {
			t.Errorf("part says %s, want %s", p.Compression, preset)
		}
	}
	if sizes[compressNone] <= sizes[compressFast] || sizes[compressFast] <= sizes[compressSmall] {
		t.Errorf("sizes = %v, want each preset tighter than the last", sizes)
	}
	if _, err := a.Create(context.Background(), nil, originManual, &BackupPlan{AudioCompression: "zstd"}); KindOf(err) != KindInvalid {
		t.Errorf("a preset there is not = %v, want refused", err)
	}
	if _, err := a.Create(context.Background(), nil, originManual, &BackupPlan{Libraries: []string{"Music"}}); KindOf(err) != KindInvalid {
		t.Errorf("a library there is not = %v, want refused", err)
	}
}

// What a scan passes over stays out, and so do the backups themselves:
// a share's snapshot folder holds the library again, and a backup folder
// inside the library would take the last archive into the next.
func TestAnArchiveLeavesOutWhatIsNotTheLibrarys(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	for _, name := range []string{
		".waxbin-trash/01/gone.flac", "#snapshot/daily/Artist/01 One.flac", "@eaDir/01 One.flac/thumb.jpg", "$RECYCLE.BIN/x.flac",
		"Artist/._01 One.flac", "Artist/.DS_Store", "Artist/Thumbs.db", ".Trash-1000/files/a.flac",
		"Artist/Album/.waxdeck-tool-tk-1-0", "Artist/Album/.waxlabel-3x9.tmp",
	} {
		put(t, a.music, name, "not the library's")
	}
	a.dir = filepath.Join(a.music, "backups")
	a.dataDir = filepath.Join(a.music, "waxdeck-data")
	put(t, a.dataDir, "waxbin.db", "the live catalog")
	put(t, filepath.Dir(a.music), "elsewhere/linked.flac", "outside")
	for link, target := range map[string]string{"link": "elsewhere", "linked.flac": "elsewhere/linked.flac"} {
		if err := os.Symlink(filepath.Join(filepath.Dir(a.music), target), filepath.Join(a.music, link)); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
	}
	if p := wantPart(t, a.back(t, "music"), "music", partDone, ""); p.UnreadFiles != 0 {
		t.Fatalf("part = %+v, want nothing unread", p)
	}
	p := wantPart(t, a.back(t, "music"), "music", partUnchanged, "")
	var names []string
	for name := range a.archiveHolds(t, p.FileName) {
		names = append(names, name)
	}
	slices.Sort(names)
	want := []string{"music/Artist/Album/01 One.flac", "music/Artist/Album/02 Two.flac", "music/Artist/Album/cover.jpg"}
	if !slices.Equal(names, want) {
		t.Fatalf("archive holds %v, want %v", names, want)
	}
}

// A library registered at a link to its folder is archived as that folder.
func TestALibraryAtALinkIsArchived(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	link := filepath.Join(t.TempDir(), "music-link")
	if err := os.Symlink(a.music, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	a.have[0].Path = link
	if p := wantPart(t, a.back(t, "music"), "music", partDone, ""); p.Files != 3 {
		t.Fatalf("part = %+v, want the folder's three files", p)
	}
}

// A library that is as its last archive has it is not written again, and
// one changed in any way is.
func TestAnUnchangedLibraryIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	// Enough of them that one file fewer is no loss to speak of.
	for i := range 17 {
		put(t, a.music, fmt.Sprintf("More/%d.flac", i), strings.Repeat("x", 20+i))
	}
	first := wantPart(t, a.back(t, "music"), "music", partDone, "")
	bk := a.back(t, "music")
	again := wantPart(t, bk, "music", partUnchanged, "")
	if again.FileName != first.FileName || again.WrittenAtNS != first.WrittenAtNS || again.Files != 20 {
		t.Fatalf("part = %+v, want the first archive", again)
	}
	if bk.SizeBytes != bk.Parts[0].SizeBytes {
		t.Fatalf("size = %d, want what this backup wrote, the databases", bk.SizeBytes)
	}

	changes := map[string]func(){
		"a new file":     func() { put(t, a.music, "Artist/Album/03 Three.flac", "three") },
		"a file gone":    func() { os.Remove(filepath.Join(a.music, "Artist/Album/03 Three.flac")) },
		"a rename":       func() { os.Rename(filepath.Join(a.music, "Artist"), filepath.Join(a.music, "The Artist")) },
		"new tags":       func() { put(t, a.music, "The Artist/Album/01 One.flac", "one, tagged") },
		"a time alone":   func() { os.Chtimes(filepath.Join(a.music, "The Artist/Album/cover.jpg"), time.Now(), time.Now()) },
		"another preset": func() {},
	}
	last := first.FileName
	for _, name := range []string{"a new file", "a file gone", "a rename", "new tags", "a time alone", "another preset"} {
		changes[name]()
		plan := BackupPlan{Libraries: []string{"music"}}
		if name == "another preset" {
			plan.AudioCompression = compressFast
		}
		bk := a.backPlan(t, plan)
		p := bk.part("music")
		if name == "a file gone" {
			// Back to what the first archive held, which keeping one let go.
			if p.State != partDone {
				t.Errorf("%s: part = %+v, want a new archive", name, p)
			}
		} else if p.State != partDone || p.FileName == last {
			t.Errorf("%s: part = %+v, want a new archive", name, p)
		}
		last = p.FileName
	}

	// The archive itself has to be there still.
	if err := os.Remove(a.archivePath(last)); err != nil {
		t.Fatal(err)
	}
	wantPart(t, a.backPlan(t, BackupPlan{Libraries: []string{"music"}, AudioCompression: compressFast}), "music", partDone, "")
}

// A folder out of reach, and one standing empty where the catalog knows
// files, take nothing, and the last good archive stays. So said on the part and in the
// announcement, and the databases are saved all the same.
func TestALibraryThatIsNotAllThereKeepsItsLastArchive(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		reason string
		lose   func(t *testing.T, a *audioBackups)
	}{
		"gone":  {partUnreachable, func(t *testing.T, a *audioBackups) { os.RemoveAll(a.music) }},
		"empty": {partEmpty, func(t *testing.T, a *audioBackups) { os.RemoveAll(a.music); os.MkdirAll(a.music, 0o755) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := newAudioBackups(t)
			good := wantPart(t, a.back(t, "music"), "music", partDone, "")
			c.lose(t, a)
			bk := a.back(t, "music")
			wantPart(t, bk, "music", partSkipped, c.reason)
			if bk.State != backupStateDone || !bk.Parts[0].held() {
				t.Fatalf("backup = %+v, want the databases saved", bk)
			}
			if !a.names(t)[good.FileName] {
				t.Fatal("the last good archive went")
			}
			if words := bk.missed(); !strings.Contains(words, "music was not backed up: ") {
				t.Fatalf("announced as %q", words)
			}
		})
	}
}

// A library that lost files is backed up as it is, and its older archive
// stays for what it alone holds: a pool that lost a disk still answers, with
// what the others hold. It stays and is told however the library grows
// meanwhile, until the files are back or somebody deletes it.
func TestALibraryThatLostFilesKeepsItsFullerArchive(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"the files are back", "it is deleted"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			a := newAudioBackups(t)
			sizes := map[string]int{"Lost": 100, "Rest": 200, "New": 300}
			pool := func(disk string, files int) {
				for i := range files {
					put(t, a.music, fmt.Sprintf("%s/%d.flac", disk, i), strings.Repeat("x", sizes[disk]+i))
				}
			}
			pool("Lost", 4)
			pool("Rest", 9)
			good := wantPart(t, a.back(t, "music"), "music", partDone, "")
			os.RemoveAll(filepath.Join(a.music, "Lost"))
			less := a.back(t, "music")
			p := wantPart(t, less, "music", partDone, partShrunk)
			if p.LostFiles != 4 || !p.OlderKept || p.OlderAtNS != good.WrittenAtNS || !a.names(t)[good.FileName] || !a.names(t)[p.FileName] {
				t.Fatalf("part = %+v, folder = %v; want both archives", p, a.folder(t))
			}
			told := "music lacks 4 files its archive of " + time.Unix(0, good.WrittenAtNS).Format("2 January 2006") +
				" holds, which is kept for that. Restore files from it, or delete it if what is missing was removed or renamed on purpose."
			if words := less.missed(); words != told {
				t.Fatalf("announced as %q", words)
			}
			if bk := a.back(t, "music"); bk.missed() != told || wantPart(t, bk, "music", partUnchanged, partShrunk).FileName != p.FileName {
				t.Fatalf("announced as %q", bk.missed())
			}
			for id, bk := range a.listed(t) {
				if q := wantAny(t, bk, "music"); q.HoldsLost != (q.FileName == good.FileName) {
					t.Fatalf("%s = %+v, want the older archive alone said to hold what is lost", id, q)
				}
			}
			// More comes in than was lost.
			pool("New", 20)
			if bk := a.back(t, "music"); bk.missed() != told || !a.names(t)[good.FileName] || a.names(t)[p.FileName] {
				t.Fatalf("announced as %q, folder = %v; want the older one kept still, and the one between gone", bk.missed(), a.folder(t))
			}
			if end == "the files are back" {
				pool("Lost", 4)
			} else {
				for id, bk := range a.listed(t) {
					if q := bk.part("music"); q != nil && q.FileName == good.FileName {
						if err := a.Delete(context.Background(), nil, id, "music"); err != nil {
							t.Fatal(err)
						}
						break
					}
				}
				// The advice was taken, and is given no more.
				for id, bk := range a.listed(t) {
					if q := bk.part("music"); q.Reason != "" || q.OlderKept || q.OlderAtNS != 0 || q.LostFiles != 0 || bk.missed() != "" {
						t.Fatalf("%s = %+v, want nothing said of an archive that is gone", id, q)
					}
				}
			}
			bk := a.back(t, "music")
			if words := bk.missed(); words != "" || a.names(t)[good.FileName] {
				t.Fatalf("announced as %q, folder = %v", words, a.folder(t))
			}
		})
	}
}

// A disk of a pool that goes while the library is copied takes its files
// one by one, as if they had been deleted. No archive is made of the rest.
func TestADiskOfAPoolThatGoesAwayInTheMiddle(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	for i := range 40 {
		put(t, a.music, fmt.Sprintf("Pool/%02d.flac", i), "on the second disk")
	}
	good := wantPart(t, a.back(t, "music"), "music", partDone, "")
	put(t, a.music, "new.flac", "changed")
	opened := 0
	a.open = func(path string) (openedFile, error) {
		if opened++; opened > 10 {
			return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
		}
		return os.Open(path)
	}
	if p := wantPart(t, a.back(t, "music"), "music", partFailed, ""); p.Error != errFilesWent.Error() || !a.names(t)[good.FileName] {
		t.Fatalf("part = %+v, folder = %v; want the last whole archive alone", p, a.folder(t))
	}
}

// Another server's archive is no reason to keep from this one's library,
// however much more it holds.
func TestAnotherServersFullerArchiveIsNoLoss(t *testing.T) {
	t.Parallel()
	old, a := newAudioBackups(t), newAudioBackups(t)
	for i := range 9 {
		put(t, old.music, fmt.Sprintf("More/%d.flac", i), "of the other server")
	}
	theirs := old.back(t, "music")
	old.moveTo(t, a, theirs.part("music").FileName)
	a.listed(t)
	bk := a.back(t, "music")
	wantPart(t, bk, "music", partDone, "")
	if words := bk.missed(); words != "" || !a.names(t)[theirs.part("music").FileName] {
		t.Fatalf("announced as %q, folder %v", words, a.folder(t))
	}
}

// testStall is a stall a test can wait out. It bounds what gets on as well,
// the databases' own archive first, so it leaves a loaded runner the time
// to write that.
const testStall = 3 * time.Second

// A disk that stands still in the middle of a file costs its library, not
// the run: the others have their turn, and what the copy had written goes
// once the disk lets go.
func TestADiskThatStandsStill(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	a.stall = testStall
	other := filepath.Join(t.TempDir(), "books")
	put(t, other, "Book.m4b", "a book")
	a.have = append(a.have, backupSource{Name: "books", Path: other, Media: "audiobook", ItemCount: 1})
	hung := make(chan struct{})
	a.open = func(path string) (openedFile, error) {
		if filepath.Base(path) == "02 Two.flac" {
			<-hung
		}
		return os.Open(path)
	}
	bk := a.back(t, "music", "books")
	wantPart(t, bk, "music", partSkipped, partUnreachable)
	wantPart(t, bk, "books", partDone, "")
	close(hung)
	a.workers.Wait()
	if got := a.folder(t); !slices.Equal(got, []string{bk.part("books").FileName, bk.FileName}) {
		t.Fatalf("folder = %v, want nothing of the music", got)
	}
}

// A cancel comes through though the disk does not answer.
func TestCancelingOverADiskThatStandsStill(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	a.stall = time.Minute
	reached, let := a.holdAt(t)
	ctx := context.Background()
	bk, err := a.Create(ctx, nil, originManual, &BackupPlan{Libraries: []string{"music"}})
	if err != nil {
		t.Fatal(err)
	}
	ran := make(chan error, 1)
	go func() { ran <- a.Run(ctx, bk.ID) }()
	<-reached
	if _, err := a.Cancel(ctx, nil, bk.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ran:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the cancel waits for the disk")
	}
	if got := a.get(t, bk.ID); got.State != backupStateCanceled || got.Parts[0].State != partDone {
		t.Fatalf("backup = %+v", got)
	}
	let()
	a.workers.Wait()
	if got := a.folder(t); !slices.Equal(got, []string{bk.FileName}) {
		t.Fatalf("folder = %v, want the databases alone", got)
	}
}

type catalogFunc func(ctx context.Context, dest string) error

func (f catalogFunc) Backup(ctx context.Context, dest string, _ port.BackupOptions) error {
	return f(ctx, dest)
}

// One canceled while the databases are copied says canceled, not failed.
func TestCancelingInTheFirstSeconds(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	bk, err := a.Create(ctx, nil, originManual, &BackupPlan{Libraries: []string{"music"}})
	if err != nil {
		t.Fatal(err)
	}
	a.catalog = catalogFunc(func(ctx context.Context, dest string) error {
		if _, err := a.Cancel(context.Background(), nil, bk.ID); err != nil {
			t.Error(err)
		}
		<-ctx.Done()
		return ctx.Err()
	})
	if err := a.Run(ctx, bk.ID); err != nil {
		t.Fatal(err)
	}
	got := a.get(t, bk.ID)
	wantPart(t, got, "", partCanceled, "")
	wantPart(t, got, "music", partCanceled, "")
	if got.State != backupStateCanceled {
		t.Fatalf("backup = %+v", got)
	}
}

// A second backup asked for while one runs is a conflict, which a schedule
// waits out, also when the first has filled the disk.
func TestASecondBackupWaitsWhateverTheRoom(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	if _, err := a.Create(ctx, nil, originManual, nil); err != nil {
		t.Fatal(err)
	}
	put(t, a.dataDir, archiveEntryWaxbin, strings.Repeat("x", 1<<20))
	a.free = func(string) (int64, bool) { return 0, true }
	_, err := a.Create(ctx, nil, originScheduled, nil)
	wantKind(t, err, KindConflict)
}

// Of many files that could not be read, the last put right is noticed as
// the first is.
func TestEveryFileThatCouldNotBeReadIsTriedAgain(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	a := newAudioBackups(t)
	last := ""
	for i := range maxUnreadNamed + 5 {
		put(t, a.music, fmt.Sprintf("Locked/%02d.flac", i), "locked")
		last = filepath.Join(a.music, fmt.Sprintf("Locked/%02d.flac", i))
		os.Chmod(last, 0)
	}
	p := wantPart(t, a.back(t, "music"), "music", partDone, "")
	if p.UnreadFiles != maxUnreadNamed+5 || len(p.Unread) != maxUnreadNamed {
		t.Fatalf("part = %+v", p)
	}
	wantPart(t, a.back(t, "music"), "music", partUnchanged, "")
	os.Chmod(last, 0o644)
	if p := wantPart(t, a.back(t, "music"), "music", partDone, ""); p.UnreadFiles != maxUnreadNamed+4 {
		t.Fatalf("part = %+v", p)
	}
}

// The databases of a server's first backup name it, so that its later
// archives are its own still once they are restored.
func TestTheFirstBackupNamesItsServer(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	bk := a.back(t)
	zr, err := zip.OpenReader(a.archivePath(bk.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	m, err := manifestOf(&zr.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, f := range zr.File {
		if f.Name == archiveEntryWaxdeck {
			put(t, dir, "waxdeck.db", body(t, f))
		}
	}
	d, err := wdb.Open(context.Background(), filepath.Join(dir, "waxdeck.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if id, err := d.SettingGet(context.Background(), settingBackupServer); err != nil || id == "" || id != m.Server {
		t.Fatalf("the database calls its server %q (%v), the archive %q", id, err, m.Server)
	}
}

// The databases' snapshots are made in the data directory, not where
// backups go: SQLite cannot work on every share. And writes go on
// meanwhile.
func TestTheSnapshotsAreMadeBesideTheDatabases(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	var where string
	a.catalog = catalogFunc(func(ctx context.Context, dest string) error {
		where = filepath.Dir(dest)
		return testCatalog{}.Backup(ctx, dest, port.BackupOptions{})
	})
	a.serverID(ctx)
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Held for the whole backup: the snapshot must not want the writer.
	conn, err := a.db.Writer().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bk := Backup{ID: "bu-1", Origin: originManual, FileName: "waxdeck-backup-x.zip", Parts: []BackupPart{{Kind: partDatabases}},
		Plan: BackupPlan{}.filled()}
	done := make(chan error, 1)
	go func() { done <- a.archiveDatabases(ctx, &backupRun{}, &bk) }()
	select {
	case err = <-done:
	case <-time.After(20 * time.Second):
		t.Error("the snapshot waits for the database's one writer")
	}
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	if where != a.dataDir || !a.names(t)[bk.FileName] {
		t.Fatalf("snapshots in %q, folder %v", where, a.folder(t))
	}
	if entries, err := filepath.Glob(filepath.Join(a.dataDir, backupTempPrefix+"*")); err != nil || len(entries) != 0 {
		t.Fatalf("left in the data directory: %v, %v", entries, err)
	}
}

// A mount that stopped answering is passed over within a bound, and the
// others have their turn.
func TestAFolderThatNeverAnswers(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	other := filepath.Join(t.TempDir(), "books")
	put(t, other, "Book.m4b", "a book")
	a.have = append(a.have, backupSource{Name: "books", Path: other, Media: "audiobook", ItemCount: 1})
	hung := make(chan struct{})
	t.Cleanup(func() { close(hung) })
	a.Roots.creates.wait = time.Second
	a.Roots.creates.look = func(path string) folderAnswer {
		if path == a.music {
			<-hung
		}
		return folderListed
	}
	bk := a.back(t, "music", "books")
	wantPart(t, bk, "music", partSkipped, partUnreachable)
	wantPart(t, bk, "books", partDone, "")
}

// A catalog that cannot say which libraries there are costs the audio, not
// the databases that are saved already.
func TestABackupWithNoWordOfTheLibraries(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	bk, err := a.Create(ctx, nil, originManual, &BackupPlan{Libraries: []string{"music"}})
	if err != nil {
		t.Fatal(err)
	}
	a.sourcesHook = func() ([]backupSource, error) { return nil, &Error{Kind: KindMaintenance} }
	if err := a.Run(ctx, bk.ID); err != nil {
		t.Fatal(err)
	}
	got := a.get(t, bk.ID)
	wantPart(t, got, "", partDone, "")
	if p := wantPart(t, got, "music", partFailed, ""); p.Error == "" || got.State != backupStateDone {
		t.Fatalf("backup = %+v, want it done, saying why the music is not there", got)
	}
}

// A backup folder that stopped answering, on a share whose server is off,
// holds nobody: not the list, not the screen's figures, not the start. A
// backup under way writes no library it cannot compare with its last
// archive.
func TestABackupFolderThatNeverAnswers(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	first := a.back(t, "music")
	bk, err := a.Create(ctx, nil, originManual, &BackupPlan{Libraries: []string{"music"}})
	if err != nil {
		t.Fatal(err)
	}
	hung := make(chan struct{})
	t.Cleanup(func() { close(hung) })
	a.Roots.creates.wait = time.Second
	a.Roots.creates.look = func(path string) folderAnswer {
		if path == a.dir {
			<-hung
		}
		return folderListed
	}
	room := a.free
	a.free = func(dir string) (int64, bool) {
		if dir == a.dir {
			t.Error("a folder that does not answer was asked for its room")
		}
		return room(dir)
	}
	wantPart(t, a.listed(t)[first.ID], "music", partMissing, "")
	wantPart(t, a.get(t, first.ID), "music", partMissing, "")
	if c, err := a.Components(ctx); err != nil || c.FolderWritable || c.FreeBytes != -1 || len(c.Libraries) != 1 {
		t.Fatalf("components = %+v, %v", c, err)
	}
	a.SweepTempFiles(ctx)
	a.free = room
	if err := a.Run(ctx, bk.ID); err != nil {
		t.Fatal(err)
	}
	row, err := a.db.BackupByID(ctx, bk.ID)
	if err != nil {
		t.Fatal(err)
	}
	bk = readBackup(row)
	if p := wantPart(t, bk, "music", partFailed, ""); p.Error != "the backup folder does not answer" {
		t.Fatalf("part = %+v", p)
	}
	_, err = a.Create(ctx, nil, originManual, nil)
	wantKind(t, err, KindStorageUnwritable)
	_, err = a.Import(ctx, nil, strings.NewReader("PK"), 0)
	wantKind(t, err, KindStorageUnwritable)
	wantKind(t, a.Delete(ctx, nil, first.ID, ""), KindStorageUnwritable)
}

// The backup disk that stops answering while a library is written costs
// that one its wait, and the next none.
func TestABackupDiskThatStopsAnsweringOnTheWay(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	other := filepath.Join(t.TempDir(), "books")
	put(t, other, "Book.m4b", "a book")
	a.have = append(a.have, backupSource{Name: "books", Path: other, Media: "audiobook", ItemCount: 1})
	a.stall, a.Roots.creates.wait = testStall, 200*time.Millisecond
	hung := make(chan struct{})
	t.Cleanup(func() { a.workers.Wait() })
	t.Cleanup(func() { close(hung) })
	var away atomic.Bool
	a.Roots.creates.look = func(path string) folderAnswer {
		if path == a.dir && away.Load() {
			<-hung
		}
		return folderListed
	}
	a.open = func(path string) (openedFile, error) {
		if filepath.Base(path) == "Book.m4b" {
			t.Error("the next library was begun")
		}
		away.Store(true)
		<-hung
		return os.Open(path)
	}
	ctx := context.Background()
	bk, err := a.Create(ctx, nil, originManual, &BackupPlan{Libraries: []string{"music", "books"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Run(ctx, bk.ID); err != nil {
		t.Fatal(err)
	}
	row, err := a.db.BackupByID(ctx, bk.ID)
	if err != nil {
		t.Fatal(err)
	}
	bk = readBackup(row)
	for _, name := range []string{"music", "books"} {
		if p := wantPart(t, bk, name, partFailed, ""); p.Error != "the backup folder does not answer" {
			t.Fatalf("part = %+v, want the backup folder named", p)
		}
	}
}

// A disk that does not say how much room it has holds up neither the
// screen nor a backup.
func TestABackupDiskThatDoesNotSayItsRoom(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	a.Roots.creates.wait = 200 * time.Millisecond
	hung := make(chan struct{})
	t.Cleanup(func() { a.workers.Wait() })
	t.Cleanup(func() { close(hung) })
	a.free = func(dir string) (int64, bool) {
		if dir == a.dir {
			<-hung
		}
		return 1 << 40, true
	}
	if c, err := a.Components(context.Background()); err != nil || !c.FolderWritable || c.FreeBytes != -1 {
		t.Fatalf("components = %+v, %v; want the room not known", c, err)
	}
	wantPart(t, a.back(t, "music"), "music", partDone, "")
}

// An archive whose backup was given up while its last bytes were written
// does not land.
func TestAnArchiveGivenUpDoesNotLand(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, giveUp := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		_, err := a.writeArchive(ctx, "waxdeck-backup-x.zip", compressNone, func(zw *archiveWriter) error {
			if giveUp {
				cancel()
			}
			return zw.addManifest(backupManifest{FormatVersion: backupFormatVersion, Kind: partAudio, Library: "music", Folder: "music"})
		})
		cancel()
		if giveUp != errors.Is(err, context.Canceled) {
			t.Fatalf("given up %v: %v", giveUp, err)
		}
		if got := a.folder(t); giveUp && len(got) != 0 || !giveUp && !slices.Equal(got, []string{"waxdeck-backup-x.zip"}) {
			t.Fatalf("given up %v: folder = %v", giveUp, got)
		}
		os.Remove(a.archivePath("waxdeck-backup-x.zip"))
	}
}

// A library that holds nothing and never did is nothing missed: podcasts
// with no episode downloaded, say. Nor is a podcast folder that listening
// emptied by half.
func TestALibraryWithNothingInItIsNotMissed(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	pods := filepath.Join(t.TempDir(), "podcasts")
	if err := os.MkdirAll(pods, 0o755); err != nil {
		t.Fatal(err)
	}
	a.have = append(a.have, backupSource{Name: "podcasts", Path: pods, Media: "podcast", Podcasts: true})
	bk := a.back(t, "podcasts")
	wantPart(t, bk, "podcasts", partSkipped, partNoFiles)
	if words := bk.missed(); words != "" {
		t.Fatalf("announced as missed: %q", words)
	}
	for _, name := range []string{"Show/1.mp3", "Show/2.mp3", "Show/3.mp3"} {
		put(t, pods, name, name)
	}
	wantPart(t, a.back(t, "podcasts"), "podcasts", partDone, "")
	os.Remove(filepath.Join(pods, "Show/1.mp3"))
	os.Remove(filepath.Join(pods, "Show/2.mp3"))
	wantPart(t, a.back(t, "podcasts"), "podcasts", partDone, "")
}

// A file or folder the server may not read is named and left out, and the
// rest is archived. It does not make the library read as changed, until it
// can be read.
func TestWhatCannotBeReadIsNamed(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	a := newAudioBackups(t)
	put(t, a.music, "Private/secret.flac", "hidden")
	locked, folder := filepath.Join(a.music, "Artist/Album/02 Two.flac"), filepath.Join(a.music, "Private")
	os.Chmod(locked, 0)
	os.Chmod(folder, 0)
	t.Cleanup(func() { os.Chmod(folder, 0o755) })
	bk := a.back(t, "music")
	p := wantPart(t, bk, "music", partDone, "")
	if p.Files != 2 || p.UnreadFiles != 2 || !slices.Equal(p.Unread, []string{"Artist/Album/02 Two.flac", "Private/"}) {
		t.Fatalf("part = %+v", p)
	}
	if held := a.archiveHolds(t, p.FileName); len(held) != 2 || held["music/Artist/Album/02 Two.flac"] != nil {
		t.Fatalf("archive holds %v", held)
	}
	if words := bk.missed(); words != "music lacks 2 files or folders that could not be read: Artist/Album/02 Two.flac, Private/." {
		t.Fatalf("announced as %q", words)
	}
	wantPart(t, a.back(t, "music"), "music", partUnchanged, "")
	// Its size and time are what they were: only opening it tells.
	os.Chmod(locked, 0o644)
	if p := wantPart(t, a.back(t, "music"), "music", partDone, ""); p.Files != 3 || p.UnreadFiles != 1 {
		t.Fatalf("part = %+v, want the file now readable taken", p)
	}
}

// What does not fit is refused before a byte is written: at once where the
// sizes are known, and by library when they were not.
func TestABackupThatDoesNotFit(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	put(t, a.dataDir, archiveEntryWaxbin, strings.Repeat("x", 1<<20))

	a.free = func(string) (int64, bool) { return databasesSpare + 1<<20, true }
	_, err := a.Create(ctx, nil, originManual, nil)
	wantKind(t, err, KindStorageFull)
	if p := RefusalParams(err); p["needBytes"] != "69206016" || p["freeBytes"] != "68157440" {
		t.Fatalf("params = %v, want both figures", p)
	}

	// Never counted: found out on the way, the databases saved first.
	a.free = func(string) (int64, bool) { return databasesSpare + 8<<20, true }
	bk := a.back(t, "music")
	p := wantPart(t, bk, "music", partFailed, partNoRoom)
	if p.NeedBytes <= p.FreeBytes || p.FreeBytes != databasesSpare+8<<20 || p.FileName != "" {
		t.Fatalf("part = %+v", p)
	}
	if words := bk.missed(); !strings.Contains(words, "not enough room") {
		t.Fatalf("announced as %q", words)
	}

	// Counted now, so the next is refused whole.
	_, err = a.Create(ctx, nil, originManual, &BackupPlan{Libraries: []string{"music"}})
	wantKind(t, err, KindStorageFull)
	// A staged restore is unpacked on the same disk at the next start, which
	// a backup in the night before must leave it the room for.
	rows, err := a.allBackups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	size, archive := a.databasesRoom(rows, compressBalanced)
	left := databasesSpare + size + archive + 8<<20
	a.free = func(string) (int64, bool) { return left, true }
	if err := a.writeStagedMarker(stagedMarker{BackupID: bk.ID, FileName: bk.FileName, UnpackBytes: 8<<20 + 1}); err != nil {
		t.Fatal(err)
	}
	_, err = a.Create(ctx, nil, originManual, &BackupPlan{})
	wantKind(t, err, KindStorageFull)
	// So must a library nobody counted before its turn.
	clear(a.measures)
	a.free = func(string) (int64, bool) { return audioSpare + 8<<20, true }
	if p := wantPart(t, a.back(t, "music"), "music", partFailed, partNoRoom); p.NeedBytes <= p.FreeBytes {
		t.Fatalf("part = %+v, want both figures", p)
	}
	if err := a.CancelStagedRestore(ctx, nil); err != nil {
		t.Fatal(err)
	}
	clear(a.measures)
	wantPart(t, a.back(t, "music"), "music", partDone, "")
	// The snapshots are made in the data directory, on a disk of its own
	// here.
	a.free = func(dir string) (int64, bool) {
		if dir == a.dataDir {
			return databasesSpare, true
		}
		return 1 << 40, true
	}
	_, err = a.Create(ctx, nil, originManual, &BackupPlan{})
	wantKind(t, err, KindStorageFull)
	if !strings.Contains(err.Error(), "in the data directory") {
		t.Fatalf("refused as %q, want the disk named that is full", err)
	}
	// The databases alone still fit.
	a.free = func(string) (int64, bool) { return databasesSpare + 8<<20, true }
	if _, err := a.Create(ctx, nil, originManual, &BackupPlan{}); err != nil {
		t.Fatal(err)
	}
}

// A folder that takes no writes says so and not that it is full, though the
// disk it stands on is short of room as well: the bare folder a drive is
// away from, or a disk the system mounted read-only.
func TestAFolderThatRefusesWritesOnAShortDisk(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	a.free = func(string) (int64, bool) { return 1 << 20, true }
	for _, why := range []error{syscall.EACCES, syscall.EROFS} {
		a.probe = func(dir string) error { return &fs.PathError{Op: "open", Path: dir, Err: why} }
		for _, origin := range []string{originManual, originScheduled} {
			_, err := a.Create(context.Background(), nil, origin, nil)
			wantKind(t, err, KindStorageUnwritable)
		}
	}
}

// On ZFS and btrfs a full disk takes not even an empty file, so trying the
// folder fails for want of room. It is told as that, and what a run cut off
// left there goes first: that may be all that fills it.
func TestAFullBackupDisk(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	left := int64(0)
	a.free = func(dir string) (int64, bool) {
		if dir == a.dir {
			return left, true
		}
		return 1 << 40, true
	}
	why := error(syscall.ENOSPC)
	a.probe = func(dir string) error { return &fs.PathError{Op: "open", Path: dir, Err: why} }
	refused := func(figures bool) {
		t.Helper()
		_, err := a.Create(ctx, nil, originManual, nil)
		wantKind(t, err, KindStorageFull)
		if p := RefusalParams(err); (p["needBytes"] != "") != figures {
			t.Fatalf("params = %v, want figures %v", p, figures)
		}
		_, err = a.Import(ctx, nil, strings.NewReader("PK"), 0)
		wantKind(t, err, KindStorageFull)
		if c, err := a.Components(ctx); err != nil || !c.FolderWritable || c.FreeBytes != left {
			t.Fatalf("components = %+v, %v; want a folder with %d left", c, err, left)
		}
	}
	refused(true)
	// Under a quota the disk has room to show.
	left, why = 1<<40, syscall.EDQUOT
	refused(false)

	half := filepath.Join(a.dir, ".waxdeck-waxdeck-backup-20250101-030405.audio-music.zip.tmp-123")
	put(t, a.dir, filepath.Base(half), "300 GB of it")
	full := func() bool { _, err := os.Stat(half); return err == nil }
	a.free = func(dir string) (int64, bool) {
		if dir == a.dir && full() {
			return 0, true
		}
		return 1 << 40, true
	}
	a.probe = func(dir string) error {
		if full() {
			return &fs.PathError{Op: "open", Path: dir, Err: syscall.ENOSPC}
		}
		return probeWritable(dir)
	}
	wantPart(t, a.back(t, "music"), "music", partDone, "")
}

// A disk that fills up on the way ends the library's archive as one that
// did not fit, and leaves nothing of it. The figures are given where they
// explain it, which under a quota they do not.
func TestADiskThatFillsUpOnTheWay(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	fills := func(err error, left int64) Backup {
		t.Helper()
		plenty := a.free
		a.open = func(path string) (openedFile, error) {
			a.free = func(string) (int64, bool) { return left, true }
			return nil, fmt.Errorf("%w: %w", errArchiveWrite, &os.PathError{Op: "write", Path: "archive", Err: err})
		}
		defer func() { a.free = plenty }()
		return a.back(t, "music")
	}
	quota := fills(syscall.EDQUOT, 1<<40)
	if p := wantPart(t, quota, "music", partFailed, partNoRoom); p.NeedBytes != 0 || p.FreeBytes != 0 || !strings.Contains(p.Error, "quota") {
		t.Fatalf("part = %+v, want the quota and no figures", p)
	}
	if err := a.Delete(context.Background(), nil, quota.ID, ""); err != nil {
		t.Fatal(err)
	}
	fat := fills(syscall.EFBIG, 1<<40)
	if p := wantPart(t, fat, "music", partFailed, partTooBig); !strings.Contains(p.Error, "FAT32") {
		t.Fatalf("part = %+v, want the disk's own limit named", p)
	}
	if err := a.Delete(context.Background(), nil, fat.ID, ""); err != nil {
		t.Fatal(err)
	}
	bk := fills(syscall.ENOSPC, 1<<20)
	if p := wantPart(t, bk, "music", partFailed, partNoRoom); p.NeedBytes <= p.FreeBytes || p.FreeBytes != 1<<20 {
		t.Fatalf("part = %+v, want both figures", p)
	}
	if got := a.folder(t); !slices.Equal(got, []string{bk.FileName}) {
		t.Fatalf("folder = %v, want the databases alone", got)
	}
}

// before runs do as a backup is about to open the file called name.
func (a *audioBackups) before(name string, do func()) {
	a.open = func(path string) (openedFile, error) {
		if filepath.Base(path) == name {
			do()
		}
		return os.Open(path)
	}
}

// holdAt has a backup wait before it reads one file, until let.
func (a *audioBackups) holdAt(t *testing.T) (reached <-chan struct{}, let func()) {
	t.Helper()
	at, gate := make(chan struct{}), make(chan struct{})
	a.before("02 Two.flac", func() {
		close(at)
		<-gate
	})
	return at, func() { close(gate) }
}

// A cancel drops the archive in hand and keeps those that landed, and the
// backup says so. Nothing is left half written.
func TestCancelingABackup(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	reached, let := a.holdAt(t)
	bk, err := a.Create(ctx, nil, originManual, &BackupPlan{Libraries: []string{"music"}})
	if err != nil {
		t.Fatal(err)
	}
	ran := make(chan error, 1)
	go func() { ran <- a.Run(ctx, bk.ID) }()
	<-reached
	running := a.get(t, bk.ID)
	if p := running.Progress; p == nil || p.Phase != phaseAudio || p.Library != "music" || p.FilesDone != 1 || p.FilesTotal != 3 || p.BytesDone != 3 {
		t.Fatalf("progress = %+v, want one of three files copied", p)
	}
	if !running.Parts[0].held() || running.CancelRequested {
		t.Fatalf("running = %+v, want the databases saved already", running)
	}
	asked, err := a.Cancel(ctx, nil, bk.ID)
	if err != nil || !asked.CancelRequested || asked.State != backupStateRunning {
		t.Fatalf("cancel = %+v, %v; want it winding down", asked, err)
	}
	let()
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	got := a.get(t, bk.ID)
	if got.State != backupStateCanceled || got.Error != "" || got.FinishedAtNS == 0 {
		t.Fatalf("backup = %+v, want canceled", got)
	}
	wantPart(t, got, "", partDone, "")
	wantPart(t, got, "music", partCanceled, "")
	if names := a.folder(t); !slices.Equal(names, []string{bk.FileName}) {
		t.Fatalf("folder = %v, want the databases' archive alone", names)
	}
	if again, err := a.Cancel(ctx, nil, bk.ID); err != nil || again.State != backupStateCanceled {
		t.Fatalf("cancel of an ended one = %+v, %v; want it as it is", again, err)
	}
	if _, err := a.Create(ctx, nil, originManual, nil); err != nil {
		t.Fatalf("the next backup: %v", err)
	}
}

// One canceled before the runner took it is never made.
func TestCancelingAQueuedBackup(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	bk, err := a.Create(ctx, nil, originManual, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Somebody has the screen open meanwhile. Only what a listing reads of
	// the run itself: the database would put the two in order.
	watched, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		for at := bk; ; {
			select {
			case <-done:
				return
			default:
				a.runningNow(&at)
			}
		}
	}()
	got, err := a.Cancel(ctx, nil, bk.ID)
	close(done)
	<-watched
	if err != nil || got.State != backupStateCanceled {
		t.Fatalf("cancel = %+v, %v", got, err)
	}
	if err := a.Run(ctx, bk.ID); KindOf(err) != KindConflict {
		t.Fatalf("run = %v, want it refused", err)
	}
	if names := a.folder(t); len(names) != 0 {
		t.Fatalf("folder = %v, want nothing", names)
	}
}

// Its turn comes all the same, and is no failure for the log. One that
// does fail is.
func TestTheRunnerPassesOverACanceledBackup(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	logs := &lockedBuffer{}
	a.log = slog.New(slog.NewTextHandler(logs, nil))
	canceled, err := a.Create(ctx, nil, originManual, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Cancel(ctx, nil, canceled.ID); err != nil {
		t.Fatal(err)
	}
	a.catalog = catalogFunc(func(context.Context, string) error { return errors.New("the catalog is broken") })
	broken, err := a.Create(ctx, nil, originManual, nil)
	if err != nil {
		t.Fatal(err)
	}
	ran := make(chan error, 1)
	go func() { ran <- a.RunQueued(ctx) }()
	waitFor(t, func() bool { return strings.Contains(logs.String(), `msg="backup run" backup=`+broken.ID) }, "the failed backup in the log")
	stop()
	<-ran
	if strings.Contains(logs.String(), `msg="backup run" backup=`+canceled.ID) {
		t.Fatalf("the canceled backup reads as failed:\n%s", logs.String())
	}
}

// A drive that goes away in the middle ends its library's archive, however
// it goes: files that vanish one by one are not files somebody deleted.
func TestADriveThatGoesAwayInTheMiddle(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	good := wantPart(t, a.back(t, "music"), "music", partDone, "")
	put(t, a.music, "Artist/Album/03 Three.flac", "three")
	var tried []string
	a.open = func(path string) (openedFile, error) {
		if tried = append(tried, filepath.Base(path)); filepath.Base(path) == "02 Two.flac" {
			os.RemoveAll(a.music)
			os.MkdirAll(a.music, 0o755)
		}
		return os.Open(path)
	}
	bk := a.back(t, "music")
	wantPart(t, bk, "music", partSkipped, partUnreachable)
	// Each open of a file on a dead mount can take a minute to fail.
	if want := []string{"01 One.flac", "02 Two.flac"}; !slices.Equal(tried, want) {
		t.Fatalf("opened %v, want no more than %v", tried, want)
	}
	if got := a.folder(t); !slices.Contains(got, good.FileName) || len(got) != 3 {
		t.Fatalf("folder = %v, want both databases and the good archive", got)
	}
}

// A file deleted while the backup runs is no news: the archive is of the
// library without it, and the next look finds nothing changed.
func TestAFileDeletedMeanwhile(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	a.before("01 One.flac", func() { os.Remove(filepath.Join(a.music, "Artist/Album/02 Two.flac")) })
	if p := wantPart(t, a.back(t, "music"), "music", partDone, ""); p.Files != 2 || p.UnreadFiles != 0 {
		t.Fatalf("part = %+v, want the two files left", p)
	}
	wantPart(t, a.back(t, "music"), "music", partUnchanged, "")
}

// badSector is a file that stops reading after its first bytes.
type badSector struct {
	openedFile
	left int
}

func (f *badSector) Read(p []byte) (int, error) {
	if f.left == 0 {
		return 0, &os.PathError{Op: "read", Path: "01 One.flac", Err: syscall.EIO}
	}
	n, err := f.openedFile.Read(p[:min(len(p), f.left)])
	f.left -= n
	return n, err
}

// A damaged file costs the archive that file alone. One that stopped part
// way has its start in there, which the manifest says, so a restore can
// tell it from a whole one.
func TestADamagedFile(t *testing.T) {
	t.Parallel()
	for name, left := range map[string]int{"at once": 0, "part way": 2} {
		a := newAudioBackups(t)
		a.open = func(path string) (openedFile, error) {
			f, err := os.Open(path)
			if err == nil && filepath.Base(path) == "01 One.flac" {
				return &badSector{f, left}, nil
			}
			return f, err
		}
		p := wantPart(t, a.back(t, "music"), "music", partDone, "")
		if p.Files != 2 || !slices.Equal(p.Unread, []string{"Artist/Album/01 One.flac"}) {
			t.Fatalf("%s: part = %+v, want two files and the damaged one named", name, p)
		}
		m, err := readArchiveManifest(a.archivePath(p.FileName))
		if err != nil {
			t.Fatal(err)
		}
		started := a.archiveHolds(t, p.FileName)["music/Artist/Album/01 One.flac"] != nil
		if started != (left > 0) || (len(m.PartRead) == 1) != started {
			t.Fatalf("%s: started %v, part read %v", name, started, m.PartRead)
		}
		// Its first bytes read as they did, which is no reason to copy the
		// library again.
		if again := wantPart(t, a.back(t, "music"), "music", partUnchanged, ""); again.UnreadFiles != 1 {
			t.Fatalf("%s: again = %+v", name, again)
		}
	}
}

// A file whose reading broke off once, as when a share goes for a moment,
// is read again, and the library with it once it reads to its end.
func TestAFileThatBrokeOffOnce(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	whole := a.open
	a.open = func(path string) (openedFile, error) {
		f, err := os.Open(path)
		if err == nil && filepath.Base(path) == "01 One.flac" {
			return &badSector{f, 2}, nil
		}
		return f, err
	}
	if p := wantPart(t, a.back(t, "music"), "music", partDone, ""); p.UnreadFiles != 1 {
		t.Fatalf("part = %+v", p)
	}
	wantPart(t, a.back(t, "music"), "music", partUnchanged, "")
	a.open = whole
	if p := wantPart(t, a.back(t, "music"), "music", partDone, ""); p.UnreadFiles != 0 || p.Files != 3 {
		t.Fatalf("part = %+v, want the file whole", p)
	}
}

// A stop leaves the backup to the next start, which keeps what landed and
// says that the rest did not.
func TestAStopKeepsWhatLanded(t *testing.T) {
	t.Parallel()
	_, svc, admin := newCatalogFixture(t)
	a := withMusic(t, svc.Backups)
	ctx, stop := context.WithCancel(context.Background())
	reached, let := a.holdAt(t)
	bk, err := a.Create(ctx, nil, originScheduled, &BackupPlan{Libraries: []string{"music"}})
	if err != nil {
		t.Fatal(err)
	}
	ran := make(chan error, 1)
	go func() { ran <- a.Run(ctx, bk.ID) }()
	<-reached
	stop()
	let()
	if err := <-ran; !errors.Is(err, context.Canceled) {
		t.Fatalf("run = %v", err)
	}
	a.SettleInterrupted(context.Background())
	got := a.get(t, bk.ID)
	if got.State != backupStateFailed || !strings.Contains(got.Error, "restart") || got.FinishedAtNS == 0 {
		t.Fatalf("backup = %+v, want it cut short", got)
	}
	rows := eventRows(t, context.Background(), svc, admin, "backup-failed")
	if len(rows) != 1 || !strings.Contains(rows[0].Body, "interrupted by a server restart. Saved before that: the databases, ") {
		t.Fatalf("announced %+v", rows)
	}
	if s := backupSchedule(t, a); s.LastStatus != "failed" || !strings.Contains(s.LastError, "restart") {
		t.Fatalf("schedule = %+v, want the run cut short", s)
	}
	// Settled once.
	a.SettleInterrupted(context.Background())
	if rows := eventRows(t, context.Background(), svc, admin, "backup-failed"); len(rows) != 1 {
		t.Fatalf("announced %+v", rows)
	}
	wantPart(t, got, "", partDone, "")
	wantPart(t, got, "music", partCanceled, "")
	if _, err := a.ArchivePath(context.Background(), bk.ID, ""); err != nil {
		t.Fatalf("the databases of a backup cut short: %v", err)
	}
	if names := a.folder(t); !slices.Equal(names, []string{bk.FileName}) {
		t.Fatalf("folder = %v", names)
	}
}

// What a backup can take, with the sizes counted off the request and what
// is unchanged costing nothing.
func TestBackupComponents(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	put(t, a.dataDir, archiveEntryWaxbin, strings.Repeat("x", 1000))
	put(t, a.dataDir, archiveEntryWaxbin+"-wal", strings.Repeat("x", 24))
	read := func() BackupComponents {
		t.Helper()
		c, err := a.Components(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first := read()
	if !first.Libraries[0].Measuring || first.Libraries[0].Counted {
		t.Fatalf("library = %+v, want it being counted", first.Libraries[0])
	}
	if first.DatabasesBytes != 1024 || first.DatabasesNeedBytes != 2048 || !first.FolderWritable || first.FreeBytes != 1<<40 {
		t.Fatalf("components = %+v", first)
	}
	a.workers.Wait()
	lib := read().Libraries[0]
	if lib.Measuring || lib.Files != 3 || lib.SizeBytes != 17 || lib.NeedBytes <= 17 || lib.Unchanged || lib.ArchivedAtNS != 0 {
		t.Fatalf("library = %+v, want it counted", lib)
	}
	p := wantPart(t, a.back(t, "music"), "music", partDone, "")
	lib = read().Libraries[0]
	if !lib.Unchanged || lib.NeedBytes != 0 || lib.ArchivedAtNS != p.WrittenAtNS {
		t.Fatalf("library = %+v, want it unchanged", lib)
	}
	a.have[0].Unreachable, a.have[0].Reason = true, "gone"
	if lib = read().Libraries[0]; !lib.Unreachable || lib.UnreachableReason != "gone" || lib.Measuring {
		t.Fatalf("library = %+v, want it out of reach", lib)
	}
}

// backupSchedule is the backup schedule as the screen reads it.
func backupSchedule(t *testing.T, a *audioBackups) ScheduleDTO {
	t.Helper()
	for _, s := range a.Integrations.Schedules(context.Background()) {
		if s.Kind == "backup" {
			return s
		}
	}
	t.Fatal("no backup schedule")
	return ScheduleDTO{}
}

// A scheduled backup counts as run from its start, so it cannot fire again
// while it lasts, and its schedule says how it ended once it has: a
// backup that could not take a library did not go well.
func TestAScheduledBackupTellsItsSchedule(t *testing.T) {
	t.Parallel()
	a := newAudioBackups(t)
	ctx := context.Background()
	scheduled := func(plan *BackupPlan) Backup {
		t.Helper()
		bk, err := a.Create(ctx, nil, originScheduled, plan)
		if err != nil {
			t.Fatal(err)
		}
		return bk
	}
	run := func(bk Backup) {
		t.Helper()
		if err := a.Run(ctx, bk.ID); err != nil {
			t.Fatal(err)
		}
	}
	bk := scheduled(&BackupPlan{Libraries: []string{"music"}})
	if s := backupSchedule(t, a); s.LastRunNS == 0 || s.LastStatus != "" {
		t.Fatalf("schedule = %+v, want a run begun and not ended", s)
	}
	run(bk)
	if s := backupSchedule(t, a); s.LastStatus != "ok" || s.LastError != "" {
		t.Fatalf("schedule = %+v, want ok", s)
	}
	os.RemoveAll(a.music)
	run(scheduled(&BackupPlan{Libraries: []string{"music"}}))
	if s := backupSchedule(t, a); s.LastStatus != "failed" || !strings.Contains(s.LastError, "music was not backed up: its folder is out of reach") {
		t.Fatalf("schedule = %+v, want the library missed", s)
	}
	// One an administrator starts is not the schedule's.
	a.back(t)
	if s := backupSchedule(t, a); s.LastStatus != "failed" {
		t.Fatalf("schedule = %+v, want it as the scheduled one left it", s)
	}
}

// The saved plan is what a backup follows that names none, and says of a
// library that is gone that it is missed.
func TestTheSavedPlan(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newCatalogFixture(t)
	a := withMusic(t, svc.Backups)
	books := filepath.Join(t.TempDir(), "books")
	put(t, books, "Book.m4b", "a book")
	music := a.have
	a.have = append(slices.Clone(music), backupSource{Name: "books", Path: books, Media: "audiobook", ItemCount: 1})
	st, err := a.Settings.AdminSettingsPut(ctx, admin, AdminSettingsChange{BackupPlan: &BackupPlan{Libraries: []string{"books", "music", "books"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := BackupPlan{Libraries: []string{"books", "music"}, DatabaseCompression: compressBalanced, AudioCompression: compressNone}
	if !reflect.DeepEqual(st.BackupPlan, want) || st.BackupAudioKeepCount != 1 || st.BackupKeepCount != 0 {
		t.Fatalf("settings = %+v, want the plan with its defaults and one copy of a library kept", st)
	}
	bk := createAndRun(t, a.Backups)
	wantPart(t, bk, "books", partDone, "")
	wantPart(t, bk, "music", partDone, "")
	// One whose library got another name is missed, not forgotten.
	a.have = music
	bk = createAndRun(t, a.Backups)
	wantPart(t, bk, "books", partSkipped, partNoLibrary)
	if words := bk.missed(); words != "books was not backed up: there is no library of that name, so choose again what to back up." {
		t.Fatalf("announced as %q", words)
	}
	save := func(libraries ...string) error {
		_, err := a.Settings.AdminSettingsPut(ctx, admin, AdminSettingsChange{BackupPlan: &BackupPlan{Libraries: libraries}})
		return err
	}
	if err := save("typo"); KindOf(err) != KindInvalid {
		t.Fatalf("saving a library there is not = %v, want refused", err)
	}
	if err := save("books", "music"); err != nil {
		t.Fatalf("saving the plan as it stands = %v", err)
	}
	// One removed here is taken out.
	if err := a.Settings.dropFromBackupPlan(ctx, "books"); err != nil {
		t.Fatal(err)
	}
	if bk := createAndRun(t, a.Backups); len(bk.Parts) != 2 || bk.missed() != "" {
		t.Fatalf("parts = %+v, want the music alone", bk.Parts)
	}
	if err := save("books"); KindOf(err) != KindInvalid {
		t.Fatalf("saving a library that was removed = %v, want refused", err)
	}
	// And back once one of its name is added, though the plan was saved
	// meanwhile. One that was not backed up stays out.
	if err := save("music"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		for _, name := range []string{"books", "other"} {
			if err := a.Settings.backToBackupPlan(ctx, name); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := a.Settings.backupPlan(ctx).Libraries; !slices.Equal(got, []string{"music", "books"}) {
		t.Fatalf("plan = %v, want the books back in it", got)
	}
	// Once: taken out on purpose since, it stays out.
	if err := save("music"); err != nil {
		t.Fatal(err)
	}
	if err := a.Settings.backToBackupPlan(ctx, "books"); err != nil {
		t.Fatal(err)
	}
	if got := a.Settings.backupPlan(ctx).Libraries; !slices.Equal(got, []string{"music"}) {
		t.Fatalf("plan = %v, want the music alone", got)
	}
}
