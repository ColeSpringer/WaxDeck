package service

import (
	"archive/zip"
	"cmp"
	"compress/flate"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/oklog/ulid/v2"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// Restore files: the libraries' archives put back where files are missing,
// as a tool task.

const (
	taskTypeRestoreFiles = "restore-files"

	// restoreFilesLock is what a file restore holds while it is queued or
	// running: one at a time.
	restoreFilesLock = "restore-files"

	// restoreFilesTimeout bounds one run: a library's files come back at
	// the pace of its disk. One that got anywhere is followed by another.
	restoreFilesTimeout = 6 * time.Hour

	// restoreTempPrefix names a file being put back until it is whole. It
	// has no audio extension, so a scan passes over it.
	restoreTempPrefix = ".waxdeck-restore-"

	// restoreFailuresNamed is how many of a library's failed files its
	// report names.
	restoreFailuresNamed = 10

	// restoreKeepEvery is how often a run records how far it is, and
	// restoreLookEvery how often its failures have the library's folder
	// looked at again.
	restoreKeepEvery = 3 * time.Second
	restoreLookEvery = 3 * time.Second

	activityRestoring = "restoring"

	// mediaPodcast is what a part says of the podcast downloads.
	mediaPodcast = "podcast"
)

// FilesRestore is one library's files to put back: Library as the backup
// names it, and Into the library here they go into, by name, the one of
// the same name when empty.
type FilesRestore struct {
	Library string `json:"library"`
	Into    string `json:"into,omitempty"`
}

// fileRestoreParams is one library's part of the task: its archive's file
// name and size, the library here the files go into, how that one's folder
// stood when the restore was asked for, and whether a run finished it.
type fileRestoreParams struct {
	Library string `json:"library"`
	Archive string `json:"archive"`
	Size    int64  `json:"size,omitempty"`
	Into    string `json:"into"`
	Empty   bool   `json:"empty,omitempty"`
	Inode   uint64 `json:"inode,omitempty"`
	Done    bool   `json:"done,omitempty"`
}

// anotherFolder reports whether an empty folder is not the one the restore
// was asked for, but what a drive that is away was mounted on: that one
// held files then, or an earlier run counted some there, or it was empty
// too under another inode. A disk's root and the folders on it keep their
// inode over a remount, unlike the disk's own number, which can go to
// another disk at a restart. An exFAT disk's folders do not, but no system
// has its mount points on one: an empty folder there is on the drive. A
// share that numbers its files anew at every mount has its run wait for
// nothing, and asking again goes on.
func (b *Backups) anotherFolder(r fileRestoreParams, path string, empty, counted bool, folder fs.FileInfo) bool {
	switch {
	case !empty:
		return false
	case !r.Empty || counted:
		return true
	case folder == nil || r.Inode == 0:
		return false
	}
	now := inodeOf(folder)
	return now != 0 && now != r.Inode && !b.renumbers(path)
}

// restoreFilesSummary is the task's report, there from the moment it is
// queued.
type restoreFilesSummary struct {
	Backup    string              `json:"backup"`
	FileName  string              `json:"fileName"`
	Libraries []fileRestoreReport `json:"libraries"`
}

// fileRestoreReport is what became of one library, its counts absent until
// it is worked on. ScanStarted is absent until its files are back, and
// always for the podcast downloads, which no scan reads.
type fileRestoreReport struct {
	Library string `json:"library"`
	Into    string `json:"into"`
	*FileRestoreCounts
	ScanStarted *bool `json:"scanStarted,omitempty"`
}

// FileRestoreCounts are a library's files so far: those its archive holds,
// those put back, those that were there already, and those that failed, of
// which Failures names the first few.
type FileRestoreCounts struct {
	Files    int                  `json:"files"`
	Restored int                  `json:"restored"`
	Kept     int                  `json:"kept"`
	Failed   int                  `json:"failed"`
	Failures []FileRestoreFailure `json:"failures,omitempty"`
}

// FileRestoreFailure is a file that could not be put back: its path in the
// library, and why.
type FileRestoreFailure struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

// counted reports whether a run found any of the library's files there or
// put any back.
func (r *fileRestoreReport) counted() bool {
	return r.FileRestoreCounts != nil && r.Kept+r.Restored > 0
}

func (c *FileRestoreCounts) fail(name, why string) {
	c.Failed++
	if len(c.Failures) < restoreFailuresNamed {
		c.Failures = append(c.Failures, FileRestoreFailure{Name: name, Error: why})
	}
}

// StartRestoreFiles queues the task that puts the files a backup holds of
// the libraries asked for back. Administrators only.
func (b *Backups) StartRestoreFiles(ctx context.Context, uc *UserCtx, id string, libraries []FilesRestore) (ToolTaskDTO, error) {
	if !uc.Admin {
		return ToolTaskDTO{}, &Error{Kind: KindForbidden, Msg: "administrators only"}
	}
	if b.library.Maintenance() {
		return ToolTaskDTO{}, &Error{Kind: KindMaintenance}
	}
	const what = "a file restore"
	if err := b.Tools.refuseHeld(ctx, restoreFilesLock, what); err != nil {
		return ToolTaskDTO{}, err
	}
	bk, err := b.Get(ctx, id)
	if err != nil {
		return ToolTaskDTO{}, err
	}
	have, err := b.sources(ctx, false)
	if err != nil {
		return ToolTaskDTO{}, err
	}
	restores, err := chooseRestores(&bk, have, libraries)
	if err != nil {
		return ToolTaskDTO{}, err
	}
	sum := restoreFilesSummary{Backup: bk.ID, FileName: bk.FileName}
	var names []string
	for i, r := range restores {
		target, err := b.restoreTarget(have, r)
		if err != nil {
			return ToolTaskDTO{}, err
		}
		look, err := b.folderTakesFiles(ctx, target)
		if err != nil {
			return ToolTaskDTO{}, err
		}
		if restores[i].Empty = look.empty; look.folder != nil {
			restores[i].Inode = inodeOf(look.folder)
		}
		sum.Libraries = append(sum.Libraries, fileRestoreReport{Library: r.Library, Into: r.Into})
		names = append(names, r.Library)
	}
	t := newToolTask(uc, taskTypeRestoreFiles, "", toolTaskParams{BackupID: bk.ID, Restores: restores}, marshalJSON(sum))
	t.LockKey, t.ItemTitle = restoreFilesLock, strings.Join(names, ", ")
	// Queued, the task keeps its archives from retention and a delete,
	// either of which may have taken one while the folders were looked at.
	b.filesMu.Lock()
	defer b.filesMu.Unlock()
	if bk, err = b.Get(ctx, id); err != nil {
		return ToolTaskDTO{}, err
	}
	for _, r := range restores {
		if _, err := heldArchive(&bk, r.Library); err != nil {
			return ToolTaskDTO{}, err
		}
	}
	// Kept until all of it is back, which the restore's end or a later
	// backup finds out.
	was, noted := b.owedArchives(ctx), context.WithoutCancel(ctx)
	var owed []string
	for _, r := range restores {
		if !slices.Contains(was, r.Archive) {
			owed = append(owed, r.Archive)
		}
	}
	if err := b.noteOwed(noted, owed, nil); err != nil {
		return ToolTaskDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	task, err := b.Tools.queueLockedToolTask(ctx, t, what)
	if err != nil {
		if err := b.noteOwed(noted, nil, owed); err != nil {
			b.log.Warn("taking back the note of a file restore that was refused", "err", err)
		}
		return ToolTaskDTO{}, err
	}
	return task, nil
}

// heldArchive is what bk holds of library's files.
func heldArchive(bk *Backup, library string) (*BackupPart, error) {
	p := bk.part(library)
	switch {
	case library == "":
		return nil, errInvalid("name the library to put back")
	case p != nil && p.State == partMissing:
		return nil, errNotFound("the backup's archive of " + library + " is not in the backup folder")
	case p == nil || !p.held():
		return nil, &Error{Kind: KindConflict, Msg: "the backup holds no files of " + library}
	}
	return p, nil
}

// chooseRestores settles which archive goes into which library, in the
// order asked for and each once.
func chooseRestores(bk *Backup, have []backupSource, asked []FilesRestore) ([]fileRestoreParams, error) {
	if len(asked) == 0 {
		return nil, errInvalid("name the libraries to put back")
	}
	var out []fileRestoreParams
	for _, a := range asked {
		part, err := heldArchive(bk, a.Library)
		if err != nil {
			return nil, err
		}
		target, err := targetOf(have, part, a.Into)
		if err != nil {
			return nil, err
		}
		r := fileRestoreParams{Library: a.Library, Archive: part.FileName, Size: part.SizeBytes, Into: target.Name}
		switch {
		case slices.Contains(out, r):
			continue
		case slices.ContainsFunc(out, func(o fileRestoreParams) bool { return o.Library == r.Library }):
			return nil, errInvalid(r.Library + " can go back into one library at a time")
		case slices.ContainsFunc(out, func(o fileRestoreParams) bool { return o.Into == r.Into }):
			return nil, errInvalid("two libraries cannot both go back into " + r.Into)
		}
		out = append(out, r)
	}
	return out, nil
}

// targetOf is the library here that part goes into: the one named into, or
// the one of its own name. Podcast downloads go into the podcast downloads,
// whatever those are called here, and nothing else goes there.
func targetOf(have []backupSource, part *BackupPart, into string) (backupSource, error) {
	target, ok := sourceNamed(have, cmp.Or(into, part.Library))
	podcasts := part.Media == mediaPodcast
	if podcasts && into == "" {
		at := slices.IndexFunc(have, func(s backupSource) bool { return s.Podcasts })
		if at < 0 {
			e := errNoLibrary(part.Library)
			e.Msg = "this server keeps no podcast downloads to put " + part.Library + " into"
			return target, e
		}
		return have[at], nil
	}
	switch {
	case !ok && into != "":
		return target, errInvalid("no library is named " + into)
	case !ok:
		return target, errNoLibrary(part.Library)
	case target.Podcasts != podcasts:
		return target, errInvalid("podcast downloads go back only where podcast downloads are kept, and nothing else goes there")
	}
	return target, nil
}

func sourceNamed(have []backupSource, name string) (backupSource, bool) {
	at := slices.IndexFunc(have, func(s backupSource) bool { return s.Name == name })
	if at < 0 {
		return backupSource{}, false
	}
	return have[at], true
}

// errNoLibrary refuses a restore into a library this server has not.
func errNoLibrary(name string) *Error {
	return &Error{Kind: KindConflict, Msg: "this server has no library named " + name + "; choose one to put the files into",
		Params: map[string]string{"reason": "no-library", "library": name}}
}

// errRestoreAway refuses a restore into a library whose folder is out of
// reach. A run that meets it before it writes waits it out.
func errRestoreAway(name string) *Error {
	return &Error{Kind: KindConflict, Err: errLibraryAway, Msg: "the folder of " + name + " is gone, does not answer or cannot be read",
		Params: map[string]string{"reason": "library-unreachable", "library": name}}
}

// errBackupAway is an archive that is not where backups are kept, for now
// or for good: after a restart their drive can be the late one.
var errBackupAway = errors.New("the backup folder is away")

// archiveThere refuses an archive whose folder does not answer within the
// bound, or does not hold it.
func (b *Backups) archiveThere(ctx context.Context, name string) error {
	if err := b.folderAnswered(ctx); err != nil {
		e := toolFailure(err)
		e.Err = errBackupAway
		return e
	}
	if _, err := os.Stat(b.archivePath(name)); err != nil {
		return &Error{Kind: KindNotFound, Err: errBackupAway, Msg: "the archive " + name + " is not in the backup folder"}
	}
	return nil
}

// restoreTarget is the library r goes into, refused where nothing may be
// written into it.
func (b *Backups) restoreTarget(have []backupSource, r fileRestoreParams) (backupSource, error) {
	target, ok := sourceNamed(have, r.Into)
	switch {
	case !ok:
		return target, errNoLibrary(r.Into)
	case b.Settings.ServerReadOnly():
		return target, &Error{Kind: KindReadOnly, Msg: errServerReadOnly().Error(), Err: errToolPermanent}
	case target.ReadOnly:
		return target, &Error{Kind: KindReadOnly, Msg: errReadOnly(r.Into).Error(), Err: errToolPermanent}
	}
	return target, nil
}

// folderTakesFiles looks at a library's folder, within the bound a new
// library's is, and tries it for writes. It answers the look, which says
// whether the folder stands empty, with the refusal of one that takes none
// too. A person asking may mean an empty one: a new disk is what a restore
// is for.
func (b *Backups) folderTakesFiles(ctx context.Context, target backupSource) (*folderLook, error) {
	look, err := b.Roots.probeFolder(ctx, target.Path)
	switch {
	case err != nil:
		return nil, err
	case look == nil || look.answer != folderListed:
		return nil, errRestoreAway(target.Name)
	case look.probeErr != nil:
		if err := endsRestore(target.Name, 0, 0, look.probeErr); err != nil {
			return look, err
		}
		return look, errRestoreRefused(target.Name, look.probeErr)
	}
	return look, nil
}

// folderEmpty reports whether the folder at path holds nothing.
func folderEmpty(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	empty, err := holdsNothing(f)
	return err == nil && empty
}

// holdsNothing reads an open folder's names up to the first that is not a
// file this server writes there on its way.
func holdsNothing(f *os.File) (bool, error) {
	for {
		names, err := f.Readdirnames(64)
		if slices.ContainsFunc(names, func(n string) bool {
			return !strings.HasPrefix(n, restoreTempPrefix) && !strings.HasPrefix(n, writeProbePrefix)
		}) {
			return false, nil
		}
		if err == io.EOF {
			return true, nil
		}
		if err != nil {
			return false, err
		}
	}
}

func errRestoreRefused(library string, err error) *Error {
	e := errStorageUnwritableFor(library, cmp.Or(storageRefusal(err.Error()), errnoWords(err)))
	e.Err, e.Params = errToolPermanent, map[string]string{"library": library}
	return e
}

// errRestoreFull ends a restore for want of room: need is what the library
// takes, with what is kept to spare, and free what it has. They are named
// where they say why: a full disk whose figures nobody knows, or one out of
// something else than bytes, has none that do.
func errRestoreFull(library string, need, free int64) *Error {
	e := &Error{Kind: KindStorageFull, Err: errToolPermanent, Msg: "there is no room left in " + library,
		Params: map[string]string{"library": library}}
	if need > free {
		e.Msg = fmt.Sprintf("there is no room in %s for the files it lacks: they need %s and %s is free",
			library, sizeWords(need), sizeWords(free))
		e.Params["needBytes"], e.Params["freeBytes"] = strconv.FormatInt(need, 10), strconv.FormatInt(free, 10)
	}
	return e
}

// endsRestore is the end of the whole task that one file's failure is: a
// full disk or one that takes no writes. nil is a failure of that file's
// own.
func endsRestore(library string, need, free int64, err error) error {
	switch _, reading := errors.AsType[*archiveReadError](err); {
	case reading:
		return nil
	case errors.Is(err, syscall.EDQUOT):
		// The disk's free figure is not the quota's.
		e := errRestoreFull(library, 0, 0)
		e.Msg = "the server has used up its quota in " + library
		return e
	case errors.Is(err, syscall.ENOSPC):
		return errRestoreFull(library, need, free)
	case errors.Is(err, syscall.EROFS):
		return errRestoreRefused(library, err)
	}
	return nil
}

// archiveReads reports what keeps the archive at path from being read at
// all, nil when only a part of it does not. It is opened afresh; looks
// counts the places read, one after another over a run.
func archiveReads(path string, looks *int) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return readsSomewhere(f, info.Size(), looks)
}

// readsSomewhere reads a small piece of an archive at up to three places,
// nil once one of them reads. looks counts the places over a run, so none
// is asked twice: a disk that died still gives the pieces the system has
// kept of it.
func readsSomewhere(f io.ReaderAt, size int64, looks *int) error {
	piece := make([]byte, 512)
	var err error
	for range 3 {
		*looks++
		// The golden ratio's multiples spread evenly however many there are.
		_, at := math.Modf(float64(*looks) * math.Phi)
		if _, err = f.ReadAt(piece, int64(at*float64(max(size-int64(len(piece)), 0)))); err == nil || err == io.EOF {
			return nil
		}
	}
	return err
}

// archiveReadError is a failure reading an entry, not writing it.
type archiveReadError struct{ err error }

func (e *archiveReadError) Error() string { return e.err.Error() }
func (e *archiveReadError) Unwrap() error { return e.err }

// words say what is wrong with the entry.
func (e *archiveReadError) words() string {
	switch {
	case errors.Is(e.err, zip.ErrAlgorithm):
		return "the archive compresses it in a way this server does not read"
	case damagedZip(e.err):
		return "its copy in the archive is damaged"
	}
	return "its copy in the archive cannot be read"
}

// damagedZip reports whether err is an archive's entry that is not what was
// written.
func damagedZip(err error) bool {
	_, corrupt := errors.AsType[flate.CorruptInputError](err)
	return corrupt || errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrFormat) || errors.Is(err, io.ErrUnexpectedEOF)
}

// errnoWords is a file error's cause without the call and the path.
func errnoWords(err error) string {
	if ar, ok := errors.AsType[*archiveReadError](err); ok {
		return ar.words()
	}
	if pathEscapes(err) {
		return "its folder leads out of the library"
	}
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		err = pe.Err
	} else if le, ok := errors.AsType[*os.LinkError](err); ok {
		err = le.Err
	}
	return err.Error()
}

// pathEscapes reports whether an os.Root refused a path for leading out of
// it, which it has no exported error for.
func pathEscapes(err error) bool {
	return err != nil && strings.Contains(err.Error(), "path escapes from parent")
}

// filesRestoreRun is one run of the task.
type filesRestoreRun struct {
	b   *Backups
	t   *wdb.ToolTask
	sum restoreFilesSummary
	buf []byte
	// weights are the archives' sizes, which share out the progress.
	weights []float64
	landed  int
	keptAt  time.Time
	// lookedAt and readAt are when a failure last had the library's folder
	// looked at, and the archive read again.
	lookedAt time.Time
	readAt   time.Time
	looks    int
	// placed are the files of the library in hand this run put back, by
	// their path in small letters.
	placed    map[string]string
	moving    int
	needBytes int64
	doneBytes int64
	// open opens an entry of an archive, a field so a test can have one
	// that does not read.
	open func(*zip.File) (io.ReadCloser, error)
}

// runRestoreFiles puts the files back, library by library, going on where
// an earlier run stopped.
func (b *Backups) runRestoreFiles(ctx context.Context, t *wdb.ToolTask, p toolTaskParams) error {
	return b.newFilesRestore(t).run(ctx, p)
}

func (b *Backups) newFilesRestore(t *wdb.ToolTask) *filesRestoreRun {
	return &filesRestoreRun{b: b, t: t, buf: make([]byte, 1<<20), open: (*zip.File).Open}
}

func (r *filesRestoreRun) run(ctx context.Context, p toolTaskParams) error {
	b, t := r.b, r.t
	if err := json.Unmarshal([]byte(t.Summary), &r.sum); err != nil || len(r.sum.Libraries) != len(p.Restores) {
		return fmt.Errorf("%w: bad task summary", errToolPermanent)
	}
	for _, x := range p.Restores {
		r.weights = append(r.weights, float64(x.Size)+1)
	}
	for i, x := range p.Restores {
		if x.Done {
			continue
		}
		r.moving, r.needBytes, r.doneBytes, r.placed = i, 0, 0, map[string]string{}
		err := r.library(ctx, x)
		r.keep(ctx)
		if err == nil {
			// Its counts are kept by now: no run goes over it again.
			err = b.Tools.editTaskParams(ctx, t, func(p *toolTaskParams) { p.Restores[i].Done = true })
		}
		if err != nil {
			return r.stopped(ctx, err)
		}
	}
	return nil
}

// stopped is a run's failure as the drain takes it.
func (r *filesRestoreRun) stopped(ctx context.Context, err error) error {
	switch {
	case errors.Is(context.Cause(ctx), errToolCanceled):
		return errToolCanceled
	case errors.Is(ctx.Err(), context.DeadlineExceeded) && r.landed > 0:
		return &toolRetry{after: toolBackoff(1), err: errors.New("the run used up its time; another goes on where it was"), reason: "stopped"}
	case ctx.Err() != nil:
		return ctx.Err()
	case KindOf(err) == KindMaintenance || r.b.library.Maintenance():
		return &toolRetry{after: toolBackoff(1), err: err, reason: "catalog-maintenance"}
	}
	return err
}

// keep records how far the run is.
func (r *filesRestoreRun) keep(ctx context.Context) {
	r.keptAt = time.Now()
	total, done := 0.0, 0.0
	for i, w := range r.weights {
		total += w
		switch {
		case i < r.moving:
			done += w
		case i == r.moving && r.needBytes > 0:
			done += w * float64(r.doneBytes) / float64(r.needBytes)
		}
	}
	// A run that goes on counts what is left, not what there was.
	r.t.ProgressPct = max(r.t.ProgressPct, min(100*done/total, 100))
	r.b.Tools.keepAttemptSummary(ctx, r.t, r.sum)
}

// wait is a library's folder or the backups' out of reach before anything
// is written, waited out for as long as other tools wait, the attempt not
// counted. Any other failure stays what it is.
func (r *filesRestoreRun) wait(ctx context.Context, err error) error {
	reason := "library-unavailable"
	switch {
	case ctx.Err() != nil:
		return err
	case errors.Is(err, errBackupAway):
		reason = "backup-unavailable"
	case !errors.Is(err, errLibraryAway):
		return err
	}
	p := taskParamsOf(r.t)
	from := cmp.Or(p.WaitFromNS, time.Now().UnixNano())
	if time.Since(time.Unix(0, from)) >= toolWaitCap {
		gaveUp := toolFailure(err)
		gaveUp.Err = errToolPermanent
		gaveUp.Msg = fmt.Sprintf("gave up waiting after %s: %s", toolWaitCap, gaveUp.Msg)
		return gaveUp
	}
	if err := r.b.Tools.editTaskParams(ctx, r.t, func(p *toolTaskParams) { p.Waits, p.WaitFromNS = p.Waits+1, from }); err != nil {
		r.b.log.Warn("recording a file restore's wait", "task", r.t.ID, "err", err)
	}
	return &toolRetry{after: toolBackoff(p.Waits + 1), err: err, reason: reason}
}

// library puts one library's files back and has it scanned.
func (r *filesRestoreRun) library(ctx context.Context, x fileRestoreParams) error {
	b, report := r.b, &r.sum.Libraries[r.moving]
	have, err := b.sources(ctx, false)
	if err != nil {
		return err
	}
	target, err := b.restoreTarget(have, x)
	if err != nil {
		return err
	}
	// The folder may be a drive that is not there now, and what stands
	// empty in its place the disk under it.
	look, err := b.folderTakesFiles(ctx, target)
	switch {
	case err == nil:
	case look != nil && b.anotherFolder(x, target.Path, look.empty, report.counted(), look.folder):
		return r.wait(ctx, errRestoreAway(target.Name))
	case look != nil && x.Empty && KindOf(err) == KindStorageUnwritable:
		// It took the same try when the restore was asked for.
		refused := toolFailure(err)
		refused.Err = errLibraryAway
		return r.wait(ctx, refused)
	default:
		return r.wait(ctx, err)
	}
	root, err := os.OpenRoot(target.Path)
	if err != nil {
		return r.wait(ctx, errRestoreAway(target.Name))
	}
	defer root.Close()
	dir := &restoreDir{root: root}
	defer dir.leave()
	// Again on the folder the run now holds open and writes into.
	empty, folder, err := dir.empty()
	if err != nil || b.anotherFolder(x, target.Path, empty, report.counted(), folder) {
		return r.wait(ctx, errRestoreAway(target.Name))
	}
	if err := b.archiveThere(ctx, x.Archive); err != nil {
		return r.wait(ctx, err)
	}
	zr, err := zip.OpenReader(b.archivePath(x.Archive))
	if err != nil {
		return errInvalid("the archive " + x.Archive + " cannot be read: " + errnoWords(err))
	}
	defer zr.Close()
	m, err := manifestOf(&zr.Reader)
	if err == nil && m.Kind != partAudio {
		err = errors.New("it holds no library's files")
	}
	if err != nil {
		return errInvalid("the archive " + x.Archive + " cannot be restored from: " + err.Error())
	}
	missing, err := r.missing(ctx, &zr.Reader, m, dir, report, target)
	if err != nil {
		return r.wait(ctx, err)
	}
	if taskParamsOf(r.t).Waits > 0 {
		if err := b.Tools.editTaskParams(ctx, r.t, func(p *toolTaskParams) { p.Waits, p.WaitFromNS = 0, 0 }); err != nil {
			return err
		}
	}
	// Before the first file lands: a run that goes on tells what was there
	// from what came back by this.
	r.keep(ctx)
	if free, ok := b.free(target.Path); ok && r.needBytes > 0 && r.needBytes > free-stagingReserve {
		return errRestoreFull(target.Name, r.needBytes+stagingReserve, free)
	}
	for _, e := range missing {
		if err := r.one(ctx, b.archivePath(x.Archive), target, dir, e, report.FileRestoreCounts); err != nil {
			return err
		}
	}
	if !target.Podcasts {
		started := b.scanRestored(r.t.UserID, target)
		report.ScanStarted = &started
	}
	return nil
}

// archivedEntry is a file an archive holds, by its place in the library.
type archivedEntry struct {
	file      *zip.File
	dir, name string
}

func (e archivedEntry) path() string { return path.Join(e.dir, e.name) }

// missing lists the files of the archive the library lacks, folder by
// folder, so each is opened once, and counts the rest: those that are
// there, or were moved since. What a crash left half written in those
// folders goes. A folder with none of the files an earlier run counted
// there is not the library's.
func (r *filesRestoreRun) missing(ctx context.Context, zr *zip.Reader, m backupManifest, dir *restoreDir, report *fileRestoreReport, target backupSource) ([]archivedEntry, error) {
	before := report.FileRestoreCounts
	counts := &FileRestoreCounts{}
	part := map[string]bool{}
	for _, name := range m.PartRead {
		part[name] = true
	}
	var entries []archivedEntry
	for _, f := range zr.File {
		if f.Name == archiveEntryManifest || strings.HasSuffix(f.Name, "/") || f.Mode()&fs.ModeType != 0 {
			continue
		}
		counts.Files++
		rel, ok := strings.CutPrefix(f.Name, m.Folder+"/")
		if !ok || !insideLibrary(rel) {
			counts.fail(f.Name, "its name leads out of the library")
			continue
		}
		entries = append(entries, archivedEntry{f, path.Dir(rel), path.Base(rel)})
	}
	slices.SortStableFunc(entries, func(x, y archivedEntry) int { return strings.Compare(x.dir, y.dir) })
	r.b.Tools.noteActivity(ctx, r.t.ID, func(a *ToolTaskActivity) {
		*a = ToolTaskActivity{Phase: activityRestoring, ItemsTotal: counts.Files, ItemTitle: report.Into}
	})
	there := 0
	// The entries that are there by their path in small letters, for a disk
	// that takes two spellings for one name.
	held := map[string]string{}
	var out []archivedEntry
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		isThere, err := dir.holds(e.dir, e.name)
		other, seen := held[strings.ToLower(e.path())]
		switch {
		case isThere && seen && other != e.path() && dir.oneFile(other, e.path()):
			counts.fail(e.path(), otherLettersWords)
		case isThere:
			there++
			held[strings.ToLower(e.path())] = e.path()
		case pathEscapes(err):
			counts.fail(e.path(), errnoWords(err))
		case part[e.path()]:
			counts.fail(e.path(), "the backup holds only the start of it")
		default:
			out = append(out, e)
		}
	}
	if len(out) > 0 {
		moved, err := r.b.movedSince(ctx, target, out, held)
		if err != nil {
			return nil, err
		}
		out = slices.DeleteFunc(out, func(e archivedEntry) bool { return moved[e.path()] })
		there += len(moved)
	}
	for _, e := range out {
		r.needBytes = min(r.needBytes+int64(min(e.file.UncompressedSize64, 1<<50)), 1<<60)
	}
	if there == 0 && report.counted() {
		return nil, errRestoreAway(report.Into)
	}
	counts.Kept = there
	if before != nil {
		// Of an earlier run, whatever is there beyond what that one found.
		counts.Kept = min(before.Kept, there)
		counts.Restored = there - counts.Kept
	}
	report.FileRestoreCounts = counts
	return out, nil
}

// movedSince are those of missing that the library holds under another
// path: a file with the size and time of one, which the archive does not
// have at its own path, one for one. Where more are missing than moved,
// such as a picture that lies in several albums' folders, those that went
// where the rest of their folder did are taken first. held are the
// archive's files that are there, by their path in small letters.
func (b *Backups) movedSince(ctx context.Context, target backupSource, missing []archivedEntry, held map[string]string) (map[string]bool, error) {
	list, err := listLibrary(ctx, target.Path, b.notInBackups(ctx), func() {})
	if errors.Is(err, errFolderAway) {
		return nil, errRestoreAway(target.Name)
	}
	if err != nil {
		return nil, err
	}
	strays := map[archivedStat][]string{}
	for _, f := range list.files {
		if _, own := held[strings.ToLower(f.path)]; !own && f.size > 0 {
			st := archivedStat{uint64(f.size), f.modified}
			strays[st] = append(strays[st], f.path)
		}
	}
	lacking := map[archivedStat][]string{}
	for _, e := range missing {
		if st := (archivedStat{e.file.UncompressedSize64, e.file.Modified.Unix()}); len(strays[st]) > 0 {
			lacking[st] = append(lacking[st], e.path())
		}
	}
	went := folderMoves{}
	for st, paths := range lacking {
		if len(paths) == 1 && len(strays[st]) == 1 {
			went.note(paths[0], strays[st][0])
		}
	}
	moved := map[string]bool{}
	for st, paths := range lacking {
		if n := len(strays[st]); len(paths) > n {
			paths = went.first(paths, strays[st])[:n]
		}
		for _, p := range paths {
			moved[p] = true
		}
	}
	return moved, nil
}

// folderMoves is where the folders of files that were surely moved went.
type folderMoves map[string][]string

// note takes a file moved from one path to another: its folder went there,
// and so did each folder above it for as long as the names below are the
// same.
func (m folderMoves) note(from, to string) {
	for {
		from, to = path.Dir(from), path.Dir(to)
		if !slices.Contains(m[from], to) {
			m[from] = append(m[from], to)
		}
		if from == "." || to == "." || path.Base(from) != path.Base(to) {
			return
		}
	}
}

// first puts those of paths ahead that one of strays is, going by where
// their folder went.
func (m folderMoves) first(paths, strays []string) []string {
	there := make(map[string]bool, len(strays))
	for _, s := range strays {
		there[s] = true
	}
	followed := func(p string) bool {
		for dir := path.Dir(p); ; dir = path.Dir(dir) {
			rest := strings.TrimPrefix(p, dir+"/")
			if slices.ContainsFunc(m[dir], func(to string) bool { return there[path.Join(to, rest)] }) {
				return true
			}
			if dir == "." {
				return false
			}
		}
	}
	var ahead, rest []string
	for _, p := range paths {
		if followed(p) {
			ahead = append(ahead, p)
		} else {
			rest = append(rest, p)
		}
	}
	return append(ahead, rest...)
}

// insideLibrary reports whether rel is the plain path of a file under the
// library's folder. It need not be UTF-8: old collections hold names that
// are not, and the archive keeps their bytes.
func insideLibrary(rel string) bool {
	return rel != "" && path.Clean(rel) == rel && filepath.IsLocal(filepath.FromSlash(rel)) && !strings.ContainsRune(rel, 0) &&
		(filepath.Separator == '/' || !strings.ContainsRune(rel, filepath.Separator))
}

// one puts one file back and counts it, answering only what ends the task.
func (r *filesRestoreRun) one(ctx context.Context, archive string, target backupSource, dir *restoreDir, e archivedEntry, counts *FileRestoreCounts) error {
	b, size := r.b, int64(min(e.file.UncompressedSize64, 1<<50))
	fileDone, before := int64(0), r.doneBytes
	note := func() {
		b.Tools.noteActivity(ctx, r.t.ID, func(a *ToolTaskActivity) {
			*a = ToolTaskActivity{Phase: activityRestoring, ItemsDone: counts.Restored + counts.Kept + counts.Failed,
				ItemsTotal: counts.Files, ItemTitle: target.Name, BytesDone: fileDone, BytesTotal: size}
		})
		if time.Since(r.keptAt) >= restoreKeepEvery {
			r.keep(ctx)
		}
	}
	note()
	placed, err := r.putBack(ctx, dir, e, func(n int) {
		fileDone += int64(n)
		r.doneBytes += int64(n)
		note()
	})
	switch {
	case err == nil && placed:
		counts.Restored++
		r.landed++
		r.placed[strings.ToLower(e.path())] = e.path()
		if counts.Restored == 1 {
			// From here on an empty folder is another one.
			r.keep(ctx)
		}
		return nil
	case err == nil && takenInOtherLetters(r.placed, e.path()):
		counts.fail(e.path(), otherLettersWords)
		return nil
	case err == nil:
		counts.Kept++
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	}
	need, free := r.needBytes-before+stagingReserve, int64(0)
	if have, ok := b.free(target.Path); ok {
		free = have
	} else {
		need = 0
	}
	if err := endsRestore(target.Name, need, free, err); err != nil {
		return err
	}
	if _, reading := errors.AsType[*archiveReadError](err); reading {
		if time.Since(r.readAt) >= restoreLookEvery {
			r.readAt = time.Now()
			if err := archiveReads(archive, &r.looks); err != nil {
				return &Error{Kind: KindInternal, Msg: "the archive of " + r.sum.Libraries[r.moving].Library + " cannot be read: " + errnoWords(err), Err: err}
			}
		}
	} else if time.Since(r.lookedAt) >= restoreLookEvery {
		r.lookedAt = time.Now()
		if err := b.stillThere(ctx, target, dir.root); err != nil {
			return err
		}
	}
	r.doneBytes = before + size
	counts.fail(e.path(), errnoWords(err))
	return nil
}

// stillThere refuses a library whose folder is no longer the one the run
// opened: an unplugged drive, a share that went away.
func (b *Backups) stillThere(ctx context.Context, target backupSource, root *os.Root) error {
	look, err := b.Roots.probeFolder(ctx, target.Path)
	if err != nil {
		return err
	}
	opened, err := root.Stat(".")
	if err != nil || look == nil || look.answer != folderListed || look.folder == nil || !os.SameFile(opened, look.folder) {
		return errRestoreAway(target.Name)
	}
	return nil
}

// putBack writes one file beside its place, whole and synced, then puts it
// there unless a file came meanwhile, which it reports. moved hears of
// every piece written.
func (r *filesRestoreRun) putBack(ctx context.Context, dir *restoreDir, e archivedEntry, moved func(n int)) (placed bool, err error) {
	at, err := dir.make(e.dir)
	if err != nil {
		return false, err
	}
	src, err := r.open(e.file)
	if err != nil {
		return false, &archiveReadError{err}
	}
	defer src.Close()
	tmp := restoreTempPrefix + ulid.Make().String()
	out, err := at.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return false, err
	}
	defer at.Remove(tmp)
	defer out.Close()
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		n, rerr := src.Read(r.buf)
		if n > 0 {
			if _, err := out.Write(r.buf[:n]); err != nil {
				return false, err
			}
			moved(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return false, &archiveReadError{rerr}
		}
	}
	if err := out.Sync(); err != nil {
		return false, err
	}
	if err := out.Close(); err != nil {
		return false, err
	}
	if when := e.file.Modified; !when.IsZero() {
		// Some mounts keep no times of their own; the file is back all the
		// same.
		_ = at.Chtimes(tmp, when, when)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	placed, err = placeNew(at, tmp, e.name, at.Link)
	dir.changed = dir.changed || placed
	return placed, err
}

// placeNew gives the file tmp its name in at, unless something has that
// name by then. A hard link never replaces a file; on a disk without them a
// last look and a rename come as close as there is.
func placeNew(at *os.Root, tmp, name string, link func(old, new string) error) (bool, error) {
	err := link(tmp, name)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if _, err := at.Lstat(name); err == nil {
		return false, nil
	}
	if err := at.Rename(tmp, name); err != nil {
		return false, err
	}
	return true, nil
}

// otherLettersWords is why a file is not there on a disk that has another
// under the same name but for upper and lower case.
const otherLettersWords = "this disk already has a file of that name in other letters"

// takenInOtherLetters reports whether a file that found its name taken was
// kept out by one this run placed under a name that differs in upper and
// lower case alone, as a disk that does not tell them apart does.
func takenInOtherLetters(placed map[string]string, name string) bool {
	other, ok := placed[strings.ToLower(name)]
	return ok && other != name
}

// restoreDir is the folder of the library a run is in, open, with the
// names in it as they were when it was entered.
type restoreDir struct {
	root *os.Root
	path string
	at   *os.Root
	err  error
	// names are read for holds alone.
	names   map[string]bool
	changed bool
}

// enter moves to the folder at dir, which may not be there: at is then nil
// and err says why.
func (d *restoreDir) enter(dir string) {
	if d.path == dir && (d.at != nil || d.err != nil) {
		return
	}
	d.leave()
	d.path = dir
	d.at, d.err = d.root.OpenRoot(filepath.FromSlash(dir))
}

// leave closes the folder, syncing it when a file was put there.
func (d *restoreDir) leave() {
	if d.at != nil {
		if d.changed {
			if f, err := d.at.Open("."); err == nil {
				_ = f.Sync()
				f.Close()
			}
		}
		d.at.Close()
	}
	*d = restoreDir{root: d.root}
}

// empty reports whether the library's whole folder holds nothing, and what
// folder that is.
func (d *restoreDir) empty() (bool, fs.FileInfo, error) {
	f, err := d.root.Open(".")
	if err != nil {
		return false, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, nil, err
	}
	empty, err := holdsNothing(f)
	return empty, info, err
}

// holds reports whether the folder at dir holds name, a link counting as
// there. The names are read once a folder, and only one not among them is
// looked for by itself, for a disk that spells names its own way.
func (d *restoreDir) holds(dir, name string) (bool, error) {
	d.enter(dir)
	if d.at == nil {
		return false, d.err
	}
	if d.names == nil {
		d.names = map[string]bool{}
		if f, err := d.at.Open("."); err == nil {
			names, _ := f.Readdirnames(-1)
			f.Close()
			for _, n := range names {
				if strings.HasPrefix(n, restoreTempPrefix) {
					_ = d.at.Remove(n)
					continue
				}
				d.names[n] = true
			}
		}
	}
	if d.names[name] {
		return true, nil
	}
	_, err := d.at.Lstat(name)
	return err == nil, err
}

// oneFile reports whether two paths of the library are one file.
func (d *restoreDir) oneFile(x, y string) bool {
	a, errA := d.root.Lstat(filepath.FromSlash(x))
	b, errB := d.root.Lstat(filepath.FromSlash(y))
	return errA == nil && errB == nil && os.SameFile(a, b)
}

// make is the folder at dir, made with its parents when it is not there.
func (d *restoreDir) make(dir string) (*os.Root, error) {
	d.enter(dir)
	if d.at != nil {
		return d.at, nil
	}
	if errors.Is(d.err, fs.ErrNotExist) {
		d.err = d.root.MkdirAll(filepath.FromSlash(dir), 0o755)
		if d.err == nil {
			d.at, d.err = d.root.OpenRoot(filepath.FromSlash(dir))
		}
	}
	return d.at, d.err
}

// scanRestored starts a scan of the library, whose end the asker hears of,
// and reports whether it could: another job may hold the catalog, and the
// watcher finds the files then.
func (b *Backups) scanRestored(userID string, target backupSource) bool {
	if hook := b.Tools.mutateHook; hook != nil {
		if err := hook("scan"); err != nil {
			return false
		}
	}
	release := b.Roots.holdWatcher()
	defer release()
	_, err := b.Jobs.startScan(b.procCtx, wdb.JobOrigin{UserID: userID}, false, waxbin.ScanRequest{LibraryPID: target.PID})
	if err != nil {
		b.log.Info("no scan followed a file restore", "library", target.Name, "err", err)
	}
	return err == nil
}

// restoreFilesEnded records a file restore's end, however it ended, once.
func (b *Backups) restoreFilesEnded(ctx context.Context, t *wdb.ToolTask) {
	const action = "backup.restore-files"
	ctx = context.WithoutCancel(ctx)
	if told, err := b.db.AuditNamesTask(ctx, action, t.ID, "state"); err != nil {
		b.log.Warn("reading whether a file restore's end is on the record", "task", t.ID, "err", err)
	} else if told {
		return
	}
	var sum restoreFilesSummary
	_ = json.Unmarshal([]byte(t.Summary), &sum)
	detail := map[string]any{"task": t.ID, "state": t.State, "libraries": sum.Libraries}
	if t.Error != "" {
		detail["error"] = t.Error
	}
	var back []string
	for i, r := range taskParamsOf(t).Restores {
		if r.Done && i < len(sum.Libraries) && sum.Libraries[i].FileRestoreCounts != nil && sum.Libraries[i].Failed == 0 {
			back = append(back, r.Archive)
		}
	}
	if len(back) > 0 {
		b.filesMu.Lock()
		err := b.noteOwed(ctx, nil, back)
		b.filesMu.Unlock()
		if err != nil {
			b.log.Warn("noting that a file restore brought everything back", "task", t.ID, "err", err)
		}
	}
	b.Tools.auditToolTask(ctx, t, action, AuditTarget{Kind: "backup", PID: sum.Backup, Name: sum.FileName}, detail)
}
