package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/colespringer/waxbin/model"
)

// The libraries' half of a backup: which there are, how big they are and
// their archives.

// backupSource is a library as a backup reads it.
type backupSource struct {
	Name, Path, Media string
	PID               model.PID
	Podcasts          bool
	ItemCount         int64
	Unreachable       bool
	Reason            string
	ReadOnly          bool
}

// sources are the libraries a backup can take the files of, the podcast
// downloads last. counts asks for how many items each holds too.
func (b *Backups) sources(ctx context.Context, counts bool) ([]backupSource, error) {
	if b.sourcesHook != nil {
		return b.sourcesHook()
	}
	libs, err := b.lib.Libraries(ctx)
	if err != nil {
		return nil, classify(err)
	}
	out := make([]backupSource, 0, len(libs))
	for _, lib := range libs {
		if lib.DisplayRoot == "" {
			continue
		}
		info := b.Roots.libraryInfo(lib)
		s := backupSource{
			Name: info.Name, Path: info.Path, Media: info.Media, PID: lib.PID, Podcasts: lib.Mode == model.ModePodcast,
			Unreachable: info.Unreachable, Reason: info.UnreachableReason,
			ReadOnly: info.ReadOnly || b.Settings.ServerReadOnly(),
		}
		if s.Podcasts {
			// Its folder's name could be a library's; the one it streams
			// under is nobody else's.
			s.Name = cmp.Or(b.Roots.podcastRootName, filepath.Base(lib.DisplayRoot))
		}
		if counts {
			s.ItemCount = b.Roots.libraryItemCount(ctx, lib.PID)
		}
		out = append(out, s)
	}
	slices.SortStableFunc(out, func(x, y backupSource) int {
		switch {
		case x.Podcasts == y.Podcasts:
			return 0
		case x.Podcasts:
			return 1
		}
		return -1
	})
	return out, nil
}

// checkPlan is plan with its defaults filled in, refused when it names a
// compression there is not, or a library there is not that the saved plan
// does not name either: one that got another name stays asked for, and said
// to be missed, until somebody takes it out.
func (b *Backups) checkPlan(ctx context.Context, plan BackupPlan) (BackupPlan, error) {
	plan = plan.filled()
	if err := plan.checkCompression(); err != nil {
		return BackupPlan{}, err
	}
	if len(plan.Libraries) == 0 {
		return plan, nil
	}
	have, err := b.sources(ctx, false)
	if err != nil {
		return BackupPlan{}, err
	}
	saved := b.Settings.backupPlan(ctx).Libraries
	for _, name := range plan.Libraries {
		if !slices.ContainsFunc(have, func(s backupSource) bool { return s.Name == name }) && !slices.Contains(saved, name) {
			return BackupPlan{}, errInvalid("no library is named " + name)
		}
	}
	return plan, nil
}

// BackupComponents is what a backup can take, and the room it has.
type BackupComponents struct {
	Folder         string
	FolderWritable bool
	// FreeBytes is negative where the platform cannot tell.
	FreeBytes          int64
	DatabasesBytes     int64
	DatabasesNeedBytes int64
	MaxUploadBytes     int64
	Libraries          []BackupLibrary
}

// BackupLibrary is a library a backup can take the files of. Files,
// SizeBytes and NeedBytes are nothing until Counted.
type BackupLibrary struct {
	Name, Path, Media string
	ItemCount         int64
	Measuring         bool
	Counted           bool
	Files             int
	SizeBytes         int64
	NeedBytes         int64
	Unchanged         bool
	ArchivedAtNS      int64
	Unreachable       bool
	UnreachableReason string
	ReadOnly          bool
}

const (
	// measureFresh is how long a count of a library's files stands before
	// it is asked for again.
	measureFresh = 10 * time.Minute
	// databasesSpare and audioSpare are what a backup leaves free. The
	// folder is on the disk of the live databases unless it was moved.
	databasesSpare = 64 << 20
	audioSpare     = 512 << 20
	// maxUnreadNamed is how many of the files an archive lacks its backup
	// names, and maxUnreadListed how many its manifest does.
	maxUnreadNamed  = 20
	maxUnreadListed = 10000
	// readableWait bounds the reading of the files an archive lacks, to see
	// whether one can be read by now.
	readableWait = 10 * time.Minute
	// sameRoom is how far the room left in two folders of one disk may move
	// apart between one question and the next.
	sameRoom = 16 << 20
	// goneFew is how many files may go while a library is copied, a
	// download finishing, an album filed, before a tenth of them gone says
	// that one of its disks did.
	goneFew = 20
)

// libraryMeasure is a count of a library's files.
type libraryMeasure struct {
	path        string
	files       int
	bytes, room int64
	fingerprint string
	at          time.Time
}

// measureOf is the last count of a library's files, false for none, or
// one of another folder that had its name.
func (b *Backups) measureOf(s backupSource) (libraryMeasure, bool) {
	b.measureMu.Lock()
	defer b.measureMu.Unlock()
	m, ok := b.measures[s.Name]
	return m, ok && m.path == s.Path
}

func (b *Backups) noteMeasure(s backupSource, l *libraryListing) {
	b.measureMu.Lock()
	defer b.measureMu.Unlock()
	b.measures[s.Name] = libraryMeasure{path: s.Path, files: len(l.files), bytes: l.bytes, room: l.room(), fingerprint: l.fingerprint(), at: b.now()}
}

// measure counts a library's files off the caller unless the count it has
// is fresh, and reports whether one is under way. Each library has a
// worker of its own, so a mount that hangs holds up no other's.
func (b *Backups) measure(s backupSource) bool {
	m, ok := b.measureOf(s)
	b.measureMu.Lock()
	defer b.measureMu.Unlock()
	if b.measuring[s.Name] {
		return true
	}
	if s.Unreachable || ok && b.now().Sub(m.at) < measureFresh {
		return false
	}
	b.measuring[s.Name] = true
	done := func() {
		b.measureMu.Lock()
		delete(b.measuring, s.Name)
		b.measureMu.Unlock()
	}
	started := b.workers.GoOnce(b.procCtx, "backup-measure", func(ctx context.Context) error {
		defer done()
		l, err := listLibrary(ctx, s.Path, b.notInBackups(ctx), func() {})
		if err != nil {
			if ctx.Err() == nil {
				b.log.Info("a library's files could not be counted", "library", s.Name, "err", err)
			}
			return nil
		}
		b.noteMeasure(s, &l)
		return nil
	})
	if !started {
		delete(b.measuring, s.Name)
	}
	return started
}

// notInBackups are the folders no library's archive takes, wherever they
// lie: the backups themselves, where they can be told, and the live
// databases.
func (b *Backups) notInBackups(ctx context.Context) []fs.FileInfo {
	var out []fs.FileInfo
	if look, err := b.Roots.answeredLook(ctx, &rootClaim{path: b.dir}); err == nil && look != nil && look.folder != nil {
		out = append(out, look.folder)
	}
	if info, err := os.Stat(b.dataDir); err == nil {
		out = append(out, info)
	}
	return out
}

// roomAsk is a question for the room left in the backup folder; free and ok
// are set before done closes.
type roomAsk struct {
	done chan struct{}
	free int64
	ok   bool
}

// roomForBackups is the room left in the backup folder, false where nobody
// can tell, or its disk does not answer within the bound of a look. One
// question is out at a time, whoever asks.
func (b *Backups) roomForBackups(ctx context.Context) (int64, bool) {
	b.measureMu.Lock()
	ask := b.asking
	if ask == nil {
		ask = &roomAsk{done: make(chan struct{})}
		if !b.workers.GoOnce(b.procCtx, "backup-room", func(context.Context) error {
			ask.free, ask.ok = b.free(b.dir)
			b.measureMu.Lock()
			b.asking = nil
			b.measureMu.Unlock()
			close(ask.done)
			return nil
		}) {
			b.measureMu.Unlock()
			return 0, false
		}
		b.asking = ask
	}
	b.measureMu.Unlock()
	timer := time.NewTimer(cmp.Or(b.Roots.creates.wait, folderCheckWait))
	defer timer.Stop()
	select {
	case <-ask.done:
		return ask.free, ask.ok
	case <-timer.C:
	case <-ctx.Done():
	}
	return 0, false
}

// Components says what a backup can take, starting a count of the
// libraries' files that is missing or old.
func (b *Backups) Components(ctx context.Context) (BackupComponents, error) {
	have, err := b.sources(ctx, true)
	if err != nil {
		return BackupComponents{}, err
	}
	rows, err := b.allBackups(ctx)
	if err != nil {
		return BackupComponents{}, err
	}
	plan := b.Settings.backupPlan(ctx)
	out := BackupComponents{Folder: b.dir, FreeBytes: -1, MaxUploadBytes: MaxBackupUpload}
	size, archive := b.databasesRoom(rows, plan.DatabaseCompression)
	out.DatabasesBytes, out.DatabasesNeedBytes = size, archive
	files, err := b.folderFiles(ctx)
	if err == nil {
		// A full disk is told by the room it has.
		refused := b.checkFolder(ctx)
		out.FolderWritable = refused == nil || KindOf(refused) == KindStorageFull
		if free, ok := b.roomForBackups(ctx); ok {
			out.FreeBytes = free
			if b.oneDisk(free) {
				out.DatabasesNeedBytes += size
			}
		}
	}
	for _, s := range have {
		lib := BackupLibrary{
			Name: s.Name, Path: s.Path, Media: s.Media, ItemCount: s.ItemCount,
			Unreachable: s.Unreachable, UnreachableReason: s.Reason, ReadOnly: s.ReadOnly,
			Measuring: b.measure(s),
		}
		if last := lastArchive(rows, s.Name, files); last != nil {
			lib.ArchivedAtNS = last.WrittenAtNS
		}
		if m, ok := b.measureOf(s); ok {
			lib.Counted, lib.Files, lib.SizeBytes, lib.NeedBytes = true, m.files, m.bytes, m.room
			if archiveOf(rows, s.Name, m.fingerprint, plan.AudioCompression, files) != nil {
				lib.Unchanged, lib.NeedBytes = true, 0
			}
		}
		out.Libraries = append(out.Libraries, lib)
	}
	return out, nil
}

// lastArchive is the newest archive of library's files there is, by the
// backup that last pointed at it; nil for none.
func lastArchive(rows []Backup, library string, files folderFiles) *BackupPart {
	for i := range rows {
		if p := rows[i].part(library); p != nil && files.hold(p) {
			return p
		}
	}
	return nil
}

// archiveOf is the archive that holds library's files as fingerprint has
// them, packed the same way; nil for none.
func archiveOf(rows []Backup, library, fingerprint, compression string, files folderFiles) *BackupPart {
	for i := range rows {
		p := rows[i].part(library)
		if p != nil && files.hold(p) && p.Fingerprint == fingerprint && p.Compression == compression {
			return p
		}
	}
	return nil
}

// databasesRoom is the size of the live databases, which a snapshot of them
// takes in the data directory, and of their archive, which is about as big
// as the last one packed the same way.
func (b *Backups) databasesRoom(rows []Backup, compression string) (size, archive int64) {
	for _, name := range []string{archiveEntryWaxbin, archiveEntryWaxdeck} {
		for _, suffix := range []string{"", "-wal"} {
			if info, err := os.Stat(filepath.Join(b.dataDir, name+suffix)); err == nil {
				size += info.Size()
			}
		}
	}
	archive = size
	for i := range rows {
		if p := rows[i].part(""); p != nil && p.SizeBytes > 0 && p.Compression == compression {
			archive = min(size, p.SizeBytes+p.SizeBytes/4)
			break
		}
	}
	return size, archive
}

// oneDisk reports whether the data directory shares its room with the
// backup folder, which has free left: two folders with the same room do.
func (b *Backups) oneDisk(free int64) bool {
	data, ok := b.free(b.dataDir)
	return ok && max(data-free, free-data) < sameRoom
}

// stagedRoom is what a staged restore takes at the next start of the disk
// the backup folder is on, which has free left.
func (b *Backups) stagedRoom(free int64) int64 {
	m, staged, err := b.readStagedMarker()
	if err != nil || !staged || !b.oneDisk(free) {
		return 0
	}
	return m.UnpackBytes
}

// checkRoom refuses a plan that is known not to fit: the databases, and
// the chosen libraries counted lately. One that is not is looked at when
// its turn comes, as every one is again.
func (b *Backups) checkRoom(ctx context.Context, rows []Backup, plan BackupPlan) error {
	size, need := b.databasesRoom(rows, plan.DatabaseCompression)
	free, ok := b.roomForBackups(ctx)
	if ok && b.oneDisk(free) {
		need += size
	} else if data, ok := b.free(b.dataDir); ok && data-databasesSpare < size {
		return b.errNoRoom(b.dataDir, size+databasesSpare, data)
	}
	if !ok {
		return nil
	}
	files, err := b.folderFiles(ctx)
	if err != nil {
		return err
	}
	spare := int64(databasesSpare)
	if len(plan.Libraries) > 0 {
		have, err := b.sources(ctx, false)
		if err != nil {
			return err
		}
		for _, s := range have {
			m, ok := b.measureOf(s)
			if !ok || !slices.Contains(plan.Libraries, s.Name) || b.now().Sub(m.at) >= measureFresh ||
				archiveOf(rows, s.Name, m.fingerprint, plan.AudioCompression, files) != nil {
				continue
			}
			need, spare = need+m.room, audioSpare
		}
	}
	spare += b.stagedRoom(free)
	if free-spare >= need {
		return nil
	}
	return b.errNoRoom(b.dir, need+spare, free)
}

// errNoRoom refuses what does not fit in dir, the backup folder or the data
// directory. need has what is to stay free there in it, or the two figures
// would contradict the refusal.
func (b *Backups) errNoRoom(dir string, need, free int64) *Error {
	return &Error{Kind: KindStorageFull, Msg: fmt.Sprintf("there is not enough room %s: about %s is needed and %s is free", b.whose(dir), sizeWords(need), sizeWords(free)),
		Params: map[string]string{"needBytes": strconv.FormatInt(need, 10), "freeBytes": strconv.FormatInt(free, 10)}}
}

// errRanOut is the refusal of what filled dir's disk up on the way, with no
// figures where what is free does not explain it: a quota did it.
func (b *Backups) errRanOut(ctx context.Context, dir string, need int64) *Error {
	room := func() (int64, bool) { return b.free(dir) }
	if dir == b.dir {
		room = func() (int64, bool) { return b.roomForBackups(ctx) }
	}
	if free, ok := room(); ok && free < need {
		return b.errNoRoom(dir, need, free)
	}
	return &Error{Kind: KindStorageFull, Msg: "there is no room left " + b.whose(dir) + ", on the disk or under a quota"}
}

func (b *Backups) whose(dir string) string {
	if dir == b.dataDir {
		return "in the data directory"
	}
	return "where backups are kept"
}

// errFilesWent is a library that lost much of itself while it was copied:
// a disk of its pool, or an Organizer run beside the backup.
var errFilesWent = errors.New("over a tenth of its files moved or went while they were copied")

// folderAnswers reports whether a library's folder can be listed, within
// a bound: a network mount that stopped answering must not hold a backup.
func (b *Backups) folderAnswers(ctx context.Context, path string) bool {
	look, err := b.Roots.answeredLook(ctx, &rootClaim{path: path})
	return err == nil && look != nil && look.answer == folderListed
}

// libraryTurn is a library whose files are to be archived.
type libraryTurn struct {
	part *BackupPart
	src  backupSource
	list libraryListing
}

// archiveLibraries makes the archives of the libraries' files. All of them
// are looked through first, so what there is to copy is known before the
// first byte. What keeps one library from its archive is said on its part
// and holds up no other: only a cancel or a stop ends the run.
func (b *Backups) archiveLibraries(ctx context.Context, run *backupRun, bk *Backup) error {
	if len(bk.Parts) < 2 {
		return nil
	}
	have, haveErr := b.sources(ctx, true)
	var turns []libraryTurn
	at := BackupProgress{Phase: phaseAudio}
	for i := 1; i < len(bk.Parts); i++ {
		p := &bk.Parts[i]
		b.note(run, BackupProgress{Phase: phaseCounting, Library: p.Library})
		turn, err := (*libraryTurn)(nil), haveErr
		if err == nil {
			turn, err = b.lookThrough(ctx, run, bk, p, have)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			b.partFailed(ctx, p, err)
		}
		b.save(ctx, bk)
		if turn != nil {
			turns = append(turns, *turn)
			at.FilesTotal += len(turn.list.files)
			at.BytesTotal += turn.list.bytes
		}
	}
	for i := range turns {
		turn := &turns[i]
		at.Library = turn.src.Name
		b.note(run, at)
		part, err := b.archiveLibrary(ctx, run, bk, turn)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			b.partFailed(ctx, turn.part, err)
		} else {
			*turn.part = part
			b.judged(ctx, run, bk, turn.part, true)
		}
		// By what there was to do, so a file that changed or went since
		// it was counted leaves the next library's count right.
		at.FilesDone, at.BytesDone = at.FilesDone+len(turn.list.files), at.BytesDone+turn.list.bytes
		b.save(ctx, bk)
	}
	return nil
}

// partFailed says on a part why it has no archive.
func (b *Backups) partFailed(ctx context.Context, p *BackupPart, err error) {
	b.log.Warn("a library was not backed up", "library", p.Library, "err", err)
	if errors.Is(err, errStalled) {
		// One of the two disks, and the backups' can be asked.
		if away := b.folderAnswered(ctx); away != nil {
			err = away
		}
	}
	var room *Error
	switch {
	case errors.Is(err, errFolderAway), errors.Is(err, errStalled):
		p.State, p.Reason = partSkipped, partUnreachable
	case errors.As(err, &room) && room.Kind == KindStorageFull:
		p.State, p.Reason, p.Error = partFailed, partNoRoom, room.Msg
		p.NeedBytes, _ = strconv.ParseInt(room.Params["needBytes"], 10, 64)
		p.FreeBytes, _ = strconv.ParseInt(room.Params["freeBytes"], 10, 64)
	case errors.Is(err, syscall.EFBIG):
		p.State, p.Reason, p.Error = partFailed, partTooBig, "the disk backups are kept on takes no file this big, as one formatted as FAT32 takes none over 4 GB"
	default:
		p.State, p.Error = partFailed, err.Error()
	}
}

// lookThrough lists a library's files and settles what there is to do for
// its part: nothing where its folder cannot be used, or where an archive
// holds just these files. It answers the turn left to take, nil for none.
func (b *Backups) lookThrough(ctx context.Context, run *backupRun, bk *Backup, p *BackupPart, have []backupSource) (*libraryTurn, error) {
	skip := func(reason string) (*libraryTurn, error) {
		p.State, p.Reason = partSkipped, reason
		return nil, nil
	}
	i := slices.IndexFunc(have, func(s backupSource) bool { return s.Name == p.Library })
	if i < 0 {
		return skip(partNoLibrary)
	}
	src := have[i]
	p.Media = src.Media
	if !b.folderAnswers(ctx, src.Path) {
		return skip(partUnreachable)
	}
	listed := make(chan libraryListing, 1)
	if err := b.apart(ctx, func(ctx context.Context, beat func()) error {
		list, err := listLibrary(ctx, src.Path, b.notInBackups(ctx), beat)
		listed <- list
		return err
	}); err != nil {
		return nil, err
	}
	list := <-listed
	b.noteMeasure(src, &list)
	if len(list.files) == 0 {
		if src.ItemCount == 0 && len(list.unread) == 0 {
			return skip(partNoFiles)
		}
		return skip(partEmpty)
	}
	if held, err := b.heldAlready(ctx, bk, p, src, &list); err != nil {
		return nil, err
	} else if held {
		b.judged(ctx, run, bk, p, false)
		return nil, nil
	}
	return &libraryTurn{part: p, src: src, list: list}, nil
}

// heldAlready points a library's part at the archive that holds just the
// files list has, and reports whether there is one.
func (b *Backups) heldAlready(ctx context.Context, bk *Backup, p *BackupPart, src backupSource, list *libraryListing) (bool, error) {
	fingerprint := list.fingerprint()
	find := func() (*BackupPart, error) {
		rows, err := b.allBackups(ctx)
		if err != nil {
			return nil, err
		}
		files, err := b.folderFiles(ctx)
		if err != nil {
			return nil, err
		}
		return archiveOf(rows, src.Name, fingerprint, bk.Plan.AudioCompression, files), nil
	}
	held, err := find()
	if err != nil || held == nil {
		return false, err
	}
	if held.UnreadFiles > 0 {
		readable := false
		archive := b.archivePath(held.FileName)
		err := b.apart(ctx, func(ctx context.Context, beat func()) error {
			if readableNow(ctx, b.open, src.Path, archive, beat) {
				return errReadableNow
			}
			return nil
		})
		if readable = errors.Is(err, errReadableNow); err != nil && !readable {
			return false, err
		}
		if readable {
			return false, nil
		}
	}
	// Recorded before the lock goes, so nothing takes the archive away in
	// between.
	b.filesMu.Lock()
	defer b.filesMu.Unlock()
	if held, err = find(); err != nil || held == nil {
		return false, err
	}
	*p = *held
	p.State = partUnchanged
	b.save(ctx, bk)
	return true, nil
}

// judged has judge look at a part that has its archive. When it cannot, the
// older archives stay as they are, for the next run to look at.
func (b *Backups) judged(ctx context.Context, run *backupRun, bk *Backup, p *BackupPart, fresh bool) {
	if err := b.judge(ctx, run, bk, p, fresh); err != nil && ctx.Err() == nil {
		b.log.Warn("comparing a library's archives", "library", p.Library, "err", err)
	}
}

var errReadableNow = errors.New("a file the archive lacks can be read now")

// readableNow reports whether any of the files or folders the archive lacks
// can be read by now, or it cannot say which those are. One that stopped
// reading part way opens as it did then, and is read to its end: on a
// damaged disk that costs a file a run, and not the library.
func readableNow(ctx context.Context, open func(string) (openedFile, error), root, archive string, beat func()) bool {
	m, err := readArchiveManifest(archive)
	if err != nil {
		return true
	}
	partRead := map[string]bool{}
	for _, name := range m.PartRead {
		partRead[name] = true
	}
	began, buf := time.Now(), make([]byte, 1<<20)
	return slices.ContainsFunc(m.Unread, func(name string) bool {
		beat()
		if ctx.Err() != nil || time.Since(began) > readableWait {
			return false
		}
		path := filepath.Join(root, filepath.FromSlash(name))
		if strings.HasSuffix(name, "/") {
			_, err := os.ReadDir(path)
			return err == nil
		}
		f, err := open(path)
		if err != nil {
			return false
		}
		defer f.Close()
		for {
			n, err := f.Read(buf)
			beat()
			switch {
			case errors.Is(err, io.EOF):
				return true
			case err != nil || ctx.Err() != nil || time.Since(began) > readableWait:
				return false
			case n > 0 && !partRead[name]:
				return true
			}
		}
	})
}

// archiveLibrary writes a library's archive from its folder, with no copy
// in between, and answers it as the backup holds it.
func (b *Backups) archiveLibrary(ctx context.Context, run *backupRun, bk *Backup, turn *libraryTurn) (BackupPart, error) {
	// Off while an earlier library was written, it would take each of the
	// next its ten minutes.
	if err := b.folderAnswered(ctx); err != nil {
		return BackupPart{}, err
	}
	room := turn.list.room()
	if free, ok := b.roomForBackups(ctx); ok {
		if spare := audioSpare + b.stagedRoom(free); free-spare < room {
			return BackupPart{}, b.errNoRoom(b.dir, room+spare, free)
		}
	}
	var taken []string
	for _, p := range bk.Parts {
		taken = append(taken, p.FileName)
	}
	m := b.manifestFor(ctx, bk, bk.Plan.AudioCompression)
	m.Kind, m.Library, m.Media, m.Folder = partAudio, turn.src.Name, turn.src.Media, archiveFolder(turn.src.Name)
	base, root, list := strings.TrimSuffix(bk.FileName, ".zip"), turn.src.Path, turn.list
	written := make(chan strayArchive, 1)
	err := b.apart(ctx, func(ctx context.Context, beat func()) error {
		moved := func(files int, bytes int64) {
			beat()
			b.advance(ctx, run, files, bytes)
		}
		name := b.freeName(base, audioTail(m.Library), taken...)
		size, err := b.writeArchive(ctx, name, m.Compression, func(zw *archiveWriter) error {
			return b.fillFromLibrary(ctx, zw, root, &list, &m, moved)
		})
		written <- strayArchive{name: name, size: size, manifest: m}
		return err
	})
	if ranOut(err) {
		return BackupPart{}, b.errRanOut(ctx, b.dir, room+audioSpare)
	}
	if err != nil {
		return BackupPart{}, err
	}
	a := <-written
	return a.part(), nil
}

// fillFromLibrary copies a library's listed files in and says in m what the
// archive holds and lacks, calling moved for each stretch and each file.
func (b *Backups) fillFromLibrary(ctx context.Context, zw *archiveWriter, root string, list *libraryListing, m *backupManifest, moved func(files int, bytes int64)) error {
	held := libraryListing{unread: list.unread}
	var unread []string
	gone := 0
	for _, f := range list.files {
		got := f
		src, err := b.open(filepath.Join(root, filepath.FromSlash(f.path)))
		if err == nil {
			got, err = zw.addLibraryFile(ctx, m.Folder+"/"+f.path, src, f, func(n int64) { moved(0, n) })
			src.Close()
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err == nil:
			held.files = append(held.files, got)
			m.Files++
			m.Bytes += got.size
		case errors.Is(err, errArchiveWrite):
			return err
		case !folderHolds(root):
			return fmt.Errorf("%w: %w", errFolderAway, err)
		case errors.Is(err, fs.ErrNotExist):
			// Gone since it was listed, so not of this state.
			gone++
		default:
			held.files = append(held.files, f)
			unread = append(unread, f.path)
			if errors.Is(err, errPartRead) {
				m.PartRead = append(m.PartRead, f.path)
			}
		}
		moved(1, 0)
	}
	// Files that went one by one as a drive did read as files deleted, and
	// the folder of a pool that lost one still holds the others'.
	if !folderHolds(root) {
		return errFolderAway
	}
	if gone > goneFew && gone*10 > len(list.files) {
		return errFilesWent
	}
	unread = append(unread, list.unread...)
	m.UnreadFiles, m.Unread = len(unread), unread[:min(len(unread), maxUnreadListed)]
	m.Fingerprint = held.fingerprint()
	return zw.addManifest(*m)
}
