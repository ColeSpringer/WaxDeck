package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/colespringer/waxbin/port"
	"github.com/oklog/ulid/v2"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/diskspace"
)

// The backups. One run makes one archive of both databases, always, and
// one of each library's files the plan names, all zips in the backup
// folder: waxbin.db (the catalog's own snapshot), waxdeck.db (VACUUM INTO)
// and manifest.json in the first, the library's files and manifest.json in
// the others. This file is the run and what is done with its archives;
// backups_contents.go is what a row and a manifest hold, and
// backups_restore.go the way back.

const (
	backupsDirName    = "backups"
	restoreMarkerName = "restore-staged.json"

	archiveEntryWaxbin   = "waxbin.db"
	archiveEntryWaxdeck  = "waxdeck.db"
	archiveEntryManifest = "manifest.json"

	backupStateRunning  = "running"
	backupStateDone     = "done"
	backupStateFailed   = "failed"
	backupStateCanceled = "canceled"

	originManual    = "manual"
	originScheduled = "scheduled"
	originImported  = "imported"

	// backupNamePrefix starts every archive's name, and is what tells one
	// from whatever else the folder holds.
	backupNamePrefix = "waxdeck-backup"
	// backupTempPrefix and backupTempMark are in the name of everything
	// this file writes on its way, which a start sweeps.
	backupTempPrefix = ".waxdeck-"
	backupTempMark   = ".tmp"
	// tempLeft is how long one of those stands unwritten before a backup
	// that starts takes it for left behind.
	tempLeft = time.Hour

	// backupStaleWarnAge is how old an archive gets before staging it
	// warns that current data is likely much newer.
	backupStaleWarnAge = 30 * 24 * time.Hour
)

// backupCatalog is the one catalog capability backups need: a
// consistent byte copy of waxbin.db written to a path. *waxbin.Library
// satisfies it; tests substitute a fake.
type backupCatalog interface {
	Backup(ctx context.Context, dest string, opts port.BackupOptions) error
}

// Backups is the backups of the databases and the libraries' files, and
// the restores from them.
type Backups struct {
	*core
	// dataDir holds the live databases and the staged-restore marker, and
	// dir the archives.
	dataDir string
	dir     string
	// catalog is the catalog's snapshot, a field so a test needs none.
	catalog backupCatalog
	// catalogStamp is this build's catalog baseline stamp, the one an
	// archive's catalog must carry to restore.
	catalogStamp func() (int32, error)
	// now is the clock, free the room left in a folder, probe the try
	// whether one takes a file, disk the number of the disk a file is on
	// and renumbers whether a folder's disk numbers its files anew at every
	// mount, fields so a test can set them.
	now       func() time.Time
	free      func(dir string) (int64, bool)
	probe     func(dir string) error
	disk      func(fs.FileInfo) uint64
	renumbers func(dir string) bool
	// sourcesHook stands in for the catalog's libraries in a test; nothing
	// in the server sets it.
	sourcesHook func() ([]backupSource, error)
	// open opens a library's file to be copied; a field so a test can hold
	// or fail a read.
	open func(path string) (openedFile, error)
	// stall is how long a disk may stand still before a run goes on without
	// it, zero for backupStall. A test shortens it.
	stall time.Duration
	// wake hands the runner a backup Create claimed.
	wake chan string
	// runs are the backups a call here is making or settling, by id, so
	// no two do the same one.
	runsMu sync.Mutex
	runs   map[string]*backupRun
	// filesMu is held by whatever takes archives in or away, and by a run
	// while it settles which archives it points at, never while one is
	// written. passed are the files in the folder that were no archive, by
	// name, with the size and time they had.
	filesMu sync.Mutex
	passed  map[string]string
	// measures are the last counts of the libraries' files, by name, and
	// measuring the libraries one is under way for.
	measureMu sync.Mutex
	measures  map[string]libraryMeasure
	measuring map[string]bool
	// asking is the question for the room in the backup folder under way.
	asking *roomAsk
}

func newBackups(c *core, cfg Config) *Backups {
	b := &Backups{
		core:         c,
		dataDir:      cfg.DataDir,
		dir:          cfg.BackupDir,
		catalog:      c.lib,
		catalogStamp: port.BaselineStamp,
		now:          time.Now,
		free:         diskspace.Free,
		probe:        probeWritable,
		disk:         diskOf,
		renumbers:    renumbers,
		open:         func(path string) (openedFile, error) { return os.Open(path) },
		wake:         make(chan string, 8),
		runs:         map[string]*backupRun{},
		passed:       map[string]string{},
		measures:     map[string]libraryMeasure{},
		measuring:    map[string]bool{},
	}
	if b.dir == "" {
		b.dir = filepath.Join(cfg.DataDir, backupsDirName)
	}
	return b
}

// backupRun is a backup being made.
type backupRun struct {
	cancel context.CancelCauseFunc
	// spare are the archives of libraries this run found to hold nothing
	// that the newest lacks: no other may go by the policy.
	spare map[string]bool
	// Under Backups.runsMu.
	progress *BackupProgress
	asked    bool
}

// errBackupCanceled is the cause a canceled run is stopped with.
var errBackupCanceled = errors.New("the backup was canceled")

func (b *Backups) markerPath() string { return filepath.Join(b.dataDir, restoreMarkerName) }
func (b *Backups) archivePath(fileName string) string {
	return filepath.Join(b.dir, fileName)
}

// Create claims the one backup there can be at a time and queues it for
// the runner, answering its running row. plan is what this one takes, nil
// for the saved plan.
func (b *Backups) Create(ctx context.Context, actor *UserCtx, origin string, plan *BackupPlan) (Backup, error) {
	if origin != originManual && origin != originScheduled {
		return Backup{}, errInvalid("backup origin must be manual or scheduled")
	}
	bk, err := b.create(ctx, actor, origin, plan)
	if kind := KindOf(err); err != nil && origin == originScheduled && kind != KindConflict && kind != KindMaintenance {
		// Nobody is there to read a refusal.
		b.Integrations.EmitServerNotification(ctx, "backup-failed", "Backup failed", err.Error(), NotifyKey("backup-refused "+string(kind)))
	}
	return bk, err
}

func (b *Backups) create(ctx context.Context, actor *UserCtx, origin string, plan *BackupPlan) (Backup, error) {
	if b.library.Maintenance() {
		return Backup{}, &Error{Kind: KindMaintenance}
	}
	rows, err := b.allBackups(ctx)
	if err != nil {
		return Backup{}, err
	}
	// Before the room, which a backup under way may have used up.
	if slices.ContainsFunc(rows, func(bk Backup) bool { return bk.State == backupStateRunning }) {
		return Backup{}, errBackupRunning()
	}
	bk := Backup{ID: PrefixBackup + "-" + ulid.Make().String(), State: backupStateRunning, Origin: origin}
	if plan == nil {
		bk.Plan = b.Settings.backupPlan(ctx)
	} else if bk.Plan, err = b.checkPlan(ctx, *plan); err != nil {
		return Backup{}, err
	}
	if err := b.makeFolder(ctx); err != nil {
		return Backup{}, err
	}
	if origin == originScheduled && b.strangeFolder(ctx, "") {
		return Backup{}, &Error{Kind: KindStorageUnwritable, Params: map[string]string{"reason": "backup-folder"},
			Msg: "none of the earlier backups is in the backup folder, so its drive may not be mounted. Nothing was written. " +
				"If it is a new drive, make a backup by hand and the schedule goes on"}
	}
	refused := b.checkFolder(ctx)
	if refused != nil && KindOf(refused) != KindStorageFull {
		return Backup{}, refused
	}
	// Before the room, of which one cut off can hold a library's worth: its
	// drive may have come after the start's own sweep.
	b.sweepFolder(ctx, tempLeft)
	if err := b.checkRoom(ctx, rows, bk.Plan); err != nil {
		return Backup{}, err
	}
	if refused != nil {
		if err := b.checkFolder(ctx); err != nil {
			return Backup{}, err
		}
	}
	now := b.now().UTC()
	bk.CreatedAtNS = now.UnixNano()
	bk.FileName = b.freeName(backupNamePrefix+"-"+now.Format("20060102-150405"), "")
	bk.Parts = []BackupPart{{Kind: partDatabases, State: partPending}}
	for _, name := range bk.Plan.Libraries {
		bk.Parts = append(bk.Parts, BackupPart{Kind: partAudio, Library: name, State: partPending})
	}
	if err := b.db.ClaimBackupSlot(ctx, bk.row()); err != nil {
		if errors.Is(err, wdb.ErrConflict) {
			return Backup{}, errBackupRunning()
		}
		return Backup{}, &Error{Kind: KindInternal, Err: err}
	}
	detail := map[string]any{"origin": origin}
	if len(bk.Plan.Libraries) > 0 {
		detail["libraries"] = bk.Plan.Libraries
	}
	b.Audit.Record(ctx, actor, "backup.create", AuditTarget{Kind: "backup", PID: bk.ID, Name: bk.FileName}, detail)
	if origin == originScheduled {
		// Before the runner can record how it ended.
		b.Integrations.markScheduleStart(ctx, "backup")
	}
	// A full queue is fine: the runner sweeps for claimed rows too.
	select {
	case b.wake <- bk.ID:
	default:
	}
	return bk, nil
}

func errBackupRunning() error { return &Error{Kind: KindConflict, Msg: "a backup is already running"} }

// makeFolder makes the backup folder where there is none.
func (b *Backups) makeFolder(ctx context.Context) error {
	if err := b.folderAnswered(ctx); err != nil {
		return err
	}
	return b.folderRefused(ctx, os.MkdirAll(b.dir, 0o700))
}

// checkFolder makes the backup folder and tries it for writes. On some
// disks a full one takes not even an empty file.
func (b *Backups) checkFolder(ctx context.Context) error {
	if err := b.makeFolder(ctx); err != nil {
		return err
	}
	return b.folderRefused(ctx, b.probe(b.dir))
}

// folderRefused is err as a refusal of the backup folder's, where it is
// one.
func (b *Backups) folderRefused(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ranOut(err) {
		return b.errRanOut(ctx, b.dir, databasesSpare)
	}
	cause := storageRefusal(err.Error())
	if cause == "" {
		return &Error{Kind: KindInternal, Msg: "the backup folder cannot be used", Err: err}
	}
	return &Error{Kind: KindStorageUnwritable, Msg: "the backup folder refused the write: " + cause, Err: err,
		Params: map[string]string{"reason": "backup-folder"}}
}

// ranOut reports whether err is a disk or a quota that filled up: the
// system's words for it, or SQLite's.
func ranOut(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) ||
		err != nil && strings.Contains(err.Error(), "disk is full")
}

// freeName is base with tail and .zip after it, numbered past the names
// the folder and taken hold.
func (b *Backups) freeName(base, tail string, taken ...string) string {
	name := base + tail + ".zip"
	for i := 2; ; i++ {
		// Any stat error ends the search: not-exist means the name is
		// free, and anything else (permissions, a clobbered directory)
		// will surface properly from the write that follows - looping
		// on it would spin forever.
		if _, err := os.Lstat(b.archivePath(name)); err != nil && !slices.Contains(taken, name) {
			return name
		}
		name = fmt.Sprintf("%s-%d%s.zip", base, i, tail)
	}
}

// RunQueued makes the backups Create queues until ctx ends. Once a day it
// lets go of what old restores set aside.
func (b *Backups) RunQueued(ctx context.Context) error {
	b.sweepSetAside(ctx)
	daily := time.NewTicker(24 * time.Hour)
	defer daily.Stop()
	run := func(id string) {
		// A conflict is one that was canceled before its turn.
		if err := b.Run(ctx, id); err != nil && ctx.Err() == nil && KindOf(err) != KindConflict {
			b.log.Warn("backup run", "backup", id, "err", err)
		}
	}
	sweep := time.NewTicker(time.Minute)
	defer sweep.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case id := <-b.wake:
			run(id)
		case <-daily.C:
			b.sweepSetAside(ctx)
		case <-sweep.C:
			// A wake dropped by a full queue leaves a claimed row running
			// with nobody on it.
			rows, err := b.db.ListBackups(ctx)
			if err != nil {
				continue
			}
			for _, row := range rows {
				if row.State == backupStateRunning {
					run(row.ID)
				}
			}
		}
	}
}

// hold takes the backup id for one call to make or settle, under a context
// a cancel ends, until release. It answers the call that has it instead,
// and no release, when one does.
func (b *Backups) hold(ctx context.Context, id string) (context.Context, *backupRun, func()) {
	b.runsMu.Lock()
	defer b.runsMu.Unlock()
	if run := b.runs[id]; run != nil {
		return nil, run, nil
	}
	ctx, cancel := context.WithCancelCause(ctx)
	run := &backupRun{cancel: cancel, spare: map[string]bool{}}
	b.runs[id] = run
	return ctx, run, func() {
		cancel(nil)
		b.runsMu.Lock()
		delete(b.runs, id)
		b.runsMu.Unlock()
	}
}

// note records how far a run is.
func (b *Backups) note(run *backupRun, p BackupProgress) {
	b.runsMu.Lock()
	defer b.runsMu.Unlock()
	run.progress = &p
}

// advance adds what a copy moved to how far a run is, unless the run went
// on without it.
func (b *Backups) advance(ctx context.Context, run *backupRun, files int, bytes int64) {
	b.runsMu.Lock()
	defer b.runsMu.Unlock()
	if ctx.Err() == nil && run.progress != nil {
		run.progress.FilesDone += files
		run.progress.BytesDone += bytes
	}
}

// Run makes a claimed backup's archives and records how it ended. The
// databases go first and land by themselves, so they are safe whatever the
// hours of audio after them bring: a run is done once they are, and each
// part says what became of it. The creating actor is gone by now, so its
// audit entry carries the origin instead.
func (b *Backups) Run(ctx context.Context, id string) error {
	runCtx, run, release := b.hold(ctx, id)
	if release == nil {
		// Someone is at it already (the sweep racing the queue).
		return nil
	}
	defer release()
	row, err := b.db.BackupByID(ctx, id)
	if errors.Is(err, wdb.ErrNotFound) {
		return errNotFound("no backup with id " + id)
	}
	if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	if row.State != backupStateRunning {
		return &Error{Kind: KindConflict, Msg: "the backup is not running"}
	}
	bk := readBackup(row)
	buildErr := b.build(runCtx, run, &bk)
	if ctx.Err() != nil {
		// The server is stopping: what landed is on the row, and the next
		// start says that the run was cut short.
		return ctx.Err()
	}
	b.finish(ctx, run, &bk, buildErr)
	if buildErr != nil && bk.State == backupStateFailed {
		return &Error{Kind: KindInternal, Err: buildErr}
	}
	return nil
}

// build makes a backup's archives, each recorded as it lands.
func (b *Backups) build(ctx context.Context, run *backupRun, bk *Backup) error {
	if err := b.archiveDatabases(ctx, run, bk); err != nil {
		if ctx.Err() == nil {
			bk.Parts[0].State = partFailed
		}
		return err
	}
	b.save(ctx, bk)
	return b.archiveLibraries(ctx, run, bk)
}

// SettleInterrupted ends the backup a stop of the server cut short, for
// the start to call before anything can ask for another: what landed of it
// stays, and whoever listens for failures hears of the rest.
func (b *Backups) SettleInterrupted(ctx context.Context) {
	rows, err := b.allBackups(ctx)
	if err != nil {
		b.log.Warn("reading the backups", "err", err)
		return
	}
	for i := range rows {
		if bk := &rows[i]; bk.State == backupStateRunning {
			bk.State, bk.Error = backupStateFailed, "interrupted by a server restart"
			b.end(ctx, bk)
		}
	}
}

// save records a running backup as it stands.
func (b *Backups) save(ctx context.Context, bk *Backup) {
	bk.SizeBytes = 0
	for _, p := range bk.Parts {
		if p.State == partDone {
			bk.SizeBytes += p.SizeBytes
		}
	}
	if err := b.db.UpdateBackup(context.WithoutCancel(ctx), bk.row()); err != nil {
		b.log.Warn("recording a backup", "backup", bk.ID, "err", err)
	}
}

// finish records a run's end, tells of it and applies retention.
func (b *Backups) finish(ctx context.Context, run *backupRun, bk *Backup, buildErr error) {
	b.runsMu.Lock()
	canceled := run.asked
	b.runsMu.Unlock()
	switch {
	case buildErr == nil:
		bk.State = backupStateDone
	case canceled:
		bk.State = backupStateCanceled
	default:
		bk.State, bk.Error = backupStateFailed, buildErr.Error()
	}
	b.end(ctx, bk)
	if err := b.applyRetention(ctx, bk.ID, run.spare); err != nil {
		// Retention failing must not fail the backup that just landed.
		b.log.Warn("applying backup retention", "err", err)
	}
}

// end records a backup whose outcome is settled and tells of it. What it
// never came to is canceled.
func (b *Backups) end(ctx context.Context, bk *Backup) {
	bk.FinishedAtNS = b.now().UnixNano()
	for i := range bk.Parts {
		if bk.Parts[i].State == partPending {
			bk.Parts[i].State = partCanceled
		}
	}
	b.save(ctx, bk)
	b.Audit.Record(ctx, nil, "backup.finish",
		AuditTarget{Kind: "backup", PID: bk.ID, Name: bk.FileName},
		map[string]any{"origin": bk.Origin, "state": bk.State,
			"sizeBytes": bk.SizeBytes, "error": bk.Error})
	b.log.Info("a backup ended", "backup", bk.ID, "state", bk.State, "saved", bk.saved(), "missed", bk.missed(), "err", bk.Error)
	b.tell(ctx, bk)
}

// tell announces how a run ended, and has its schedule say so. Whoever
// listens for failures alone hears of a backup that could not take all it
// was asked for too.
func (b *Backups) tell(ctx context.Context, bk *Backup) {
	missed, damaged := bk.missed(), bk.damaged()
	if bk.State == backupStateDone && b.strangeFolder(ctx, bk.ID) {
		missed = strings.TrimSpace(missed + " None of the earlier backups is in the backup folder. Is its drive mounted?")
	}
	var outcome error
	switch {
	case bk.State == backupStateFailed:
		outcome = errors.New(bk.Error)
		body := bk.FileName + ": " + bk.Error
		if saved := bk.saved(); saved != "" {
			body += ". Saved before that: " + saved + "."
		}
		b.Integrations.EmitServerNotification(ctx, "backup-failed", "Backup failed", body)
	case bk.State == backupStateDone && missed != "":
		outcome = errors.New(missed)
		// The same shortfall night after night is one row in an inbox.
		b.Integrations.EmitServerNotification(ctx, "backup-failed", "Backup incomplete", bk.FileName+": "+bk.saved()+". "+missed+damaged,
			NotifyKey("backup-incomplete "+missed))
	case bk.State == backupStateDone:
		b.Integrations.EmitServerNotification(ctx, "backup-completed", "Backup completed", bk.FileName+": "+bk.saved()+"."+damaged,
			NotifyKey("backup-completed"))
	case bk.State == backupStateCanceled:
		outcome = errBackupCanceled
	}
	if bk.Origin == originScheduled {
		b.Integrations.markScheduleOutcome(ctx, "backup", outcome)
	}
}

// saved names what a backup holds, in the words of its announcement.
func (b *Backup) saved() string {
	var out []string
	for _, p := range b.Parts {
		var words string
		switch {
		case !p.held():
			continue
		case p.Kind == partDatabases:
			words = "the databases, " + sizeWords(p.SizeBytes)
		case p.State == partUnchanged:
			words = p.Library + ", unchanged since " + time.Unix(0, p.WrittenAtNS).Format("2 January 2006")
		default:
			words = p.Library + ", " + sizeWords(p.SizeBytes)
		}
		out = append(out, words)
	}
	return strings.Join(out, "; ")
}

// missed says what a backup was asked for and does not hold, and why:
// whole libraries, and files of one that could not be read. Empty for
// nothing. A library with no files at all is not missed.
func (b *Backup) missed() string {
	var out []string
	for _, p := range b.Parts {
		if p.held() && p.UnreadFiles > 0 {
			what := "files or folders"
			if p.UnreadFiles == 1 {
				what = "file or folder"
			}
			out = append(out, fmt.Sprintf("%s lacks %d %s that could not be read: %s.",
				p.Library, p.UnreadFiles, what, strings.Join(p.Unread[:min(len(p.Unread), 3)], ", ")))
		}
		if p.held() && p.OlderAtNS > 0 {
			out = append(out, p.olderWords())
		}
		if p.Kind != partAudio || p.State != partSkipped && p.State != partFailed || p.Reason == partNoFiles {
			continue
		}
		why := map[string]string{
			partNoLibrary:   "there is no library of that name, so choose again what to back up",
			partUnreachable: "its folder is out of reach",
			partEmpty:       "its folder is empty where the catalog knows files",
		}[p.Reason]
		if why == "" {
			why = p.Error
		}
		out = append(out, p.Library+" was not backed up: "+why+".")
	}
	return strings.Join(out, " ")
}

// damaged says, after a space, which libraries have older archives that
// could not be read; nothing without one. The backup itself lacks nothing
// for it.
func (b *Backup) damaged() string {
	out := ""
	for _, p := range b.Parts {
		switch n := p.OlderDamaged; {
		case !p.held() || n == 0:
		case n == 1:
			out += fmt.Sprintf(" An older archive of %s could not be read, so nothing tells whether it holds files the newer one lacks. "+
				"It is kept until you delete it.", p.Library)
		default:
			out += fmt.Sprintf(" %d older archives of %s could not be read, so nothing tells whether they hold files the newer one lacks. "+
				"They are kept until you delete them.", n, p.Library)
		}
	}
	return out
}

// olderWords say what a library's archive lacks of its older ones, and what
// to do about those that are kept for it.
func (p *BackupPart) olderWords() string {
	when, lacks := time.Unix(0, p.OlderAtNS).Format("2 January 2006"), fmt.Sprintf("%s lacks %d files", p.Library, p.LostFiles)
	if p.LostFiles == 1 {
		lacks = p.Library + " lacks 1 file"
	}
	switch {
	case !p.OlderKept:
		return fmt.Sprintf("%s its archive of %s holds.", lacks, when)
	case p.LostFiles == 0:
		return fmt.Sprintf("The archive of %s from %s has some of them and is kept.", p.Library, when)
	case p.OlderArchives > 1:
		return fmt.Sprintf("%s that %d older archives of it hold, %s together, the oldest of %s, which are kept for that. "+
			"Restore files from them, or delete those whose files were removed or renamed on purpose.",
			lacks, p.OlderArchives, sizeWords(p.OlderBytes), when)
	}
	return fmt.Sprintf("%s its archive of %s holds, which is kept for that. "+
		"Restore files from it, or delete it if what is missing was removed or renamed on purpose.", lacks, when)
}

// Cancel asks a running backup to stop and answers it as it then stands.
// The archive in hand is dropped and those that landed stay. A finished
// one is answered as it is.
func (b *Backups) Cancel(ctx context.Context, actor *UserCtx, id string) (Backup, error) {
	bk, err := b.Get(ctx, id)
	if err != nil || bk.State != backupStateRunning {
		return bk, err
	}
	_, run, release := b.hold(ctx, id)
	if release == nil {
		b.runsMu.Lock()
		first := !run.asked
		run.asked = true
		run.cancel(errBackupCanceled)
		b.runsMu.Unlock()
		if first {
			b.Audit.Record(ctx, actor, "backup.cancel", AuditTarget{Kind: "backup", PID: bk.ID, Name: bk.FileName}, nil)
		}
		return b.Get(ctx, id)
	}
	defer release()
	// Queued and not begun: nothing will make it now.
	if bk, err = b.Get(ctx, id); err != nil || bk.State != backupStateRunning {
		return bk, err
	}
	b.runsMu.Lock()
	run.asked = true
	b.runsMu.Unlock()
	b.Audit.Record(ctx, actor, "backup.cancel", AuditTarget{Kind: "backup", PID: bk.ID, Name: bk.FileName}, nil)
	b.finish(ctx, run, &bk, errBackupCanceled)
	return bk, nil
}

// archiveDatabases snapshots both databases side by side, so they agree,
// zips them and lands the archive. Each snapshot goes once it is zipped.
// The snapshots lie in the data directory, where SQLite works already: the
// backup folder may be on a share, which SQLite cannot lock files on, or on
// a disk so slow that the live databases would wait for it.
func (b *Backups) archiveDatabases(ctx context.Context, run *backupRun, bk *Backup) error {
	b.note(run, BackupProgress{Phase: phaseDatabases})
	m := b.manifestFor(ctx, bk, bk.Plan.DatabaseCompression)
	m.Kind = partDatabases
	m.FileNames = []string{archiveEntryWaxbin, archiveEntryWaxdeck}
	size, _ := b.databasesRoom(nil, "")
	snapshot := func(name string, take func(dest string) error) (string, error) {
		dest := filepath.Join(b.dataDir, backupTempPrefix+bk.ID+"-"+name+backupTempMark)
		err := take(dest)
		if ranOut(err) {
			err = b.errRanOut(ctx, b.dataDir, size+databasesSpare)
		} else if err != nil {
			err = fmt.Errorf("%s snapshot: %w", name, err)
		}
		return dest, err
	}
	catTmp, err := snapshot("waxbin", func(dest string) error { return b.catalog.Backup(ctx, dest, port.BackupOptions{}) })
	defer os.Remove(catTmp)
	if err != nil {
		return err
	}
	// VACUUM INTO produces a consistent single-file snapshot of the
	// live database, from a reader, so that writes go on meanwhile. The
	// statement cannot take the path as a bind parameter, so it is
	// inlined; the path is server-built, and the quoting below is belt
	// and braces.
	wdTmp, err := snapshot("waxdeck", func(dest string) error {
		_, err := b.db.Reader().ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", strings.ReplaceAll(dest, "'", "''")))
		return err
	})
	defer os.Remove(wdTmp)
	if err != nil {
		return err
	}
	if m.WaxdeckSchema, err = b.liveSchemaVersion(ctx); err != nil {
		return fmt.Errorf("reading schema version: %w", err)
	}
	name := bk.FileName
	written := make(chan int64, 1)
	err = b.apart(ctx, func(ctx context.Context, beat func()) error {
		size, err := b.writeArchive(ctx, name, m.Compression, func(zw *archiveWriter) error {
			for _, e := range []struct{ name, path string }{{archiveEntryWaxbin, catTmp}, {archiveEntryWaxdeck, wdTmp}} {
				if err := zw.addFile(ctx, e.name, e.path, beat); err != nil {
					return err
				}
				os.Remove(e.path)
			}
			return zw.addManifest(m)
		})
		written <- size
		return err
	})
	switch {
	case ranOut(err):
		return b.errRanOut(ctx, b.dir, size+databasesSpare)
	case errors.Is(err, errStalled):
		return errBackupFolderAway()
	case err != nil:
		return err
	}
	bk.Parts[0] = BackupPart{Kind: partDatabases, State: partDone, FileName: name, SizeBytes: <-written,
		WrittenAtNS: m.createdAt().UnixNano(), Compression: m.Compression}
	return nil
}

// manifestFor starts the manifest of an archive bk writes now.
func (b *Backups) manifestFor(ctx context.Context, bk *Backup, compression string) backupManifest {
	return backupManifest{
		FormatVersion: backupFormatVersion,
		CreatedAt:     b.now().UTC().Format(time.RFC3339),
		Backup:        bk.ID,
		Server:        b.serverID(ctx),
		Trigger:       bk.Origin,
		Compression:   compression,
	}
}

// serverID names this server in the archives it writes. It lives in
// waxdeck.db, so a restore brings it along with everything else.
func (b *Backups) serverID(ctx context.Context) string {
	if v, err := b.db.SettingGet(ctx, settingBackupServer); err == nil && v != "" {
		return v
	}
	id := ulid.Make().String()
	if err := b.db.SettingSet(ctx, settingBackupServer, id, b.now().UnixNano()); err != nil {
		b.log.Warn("naming this server for its archives", "err", err)
		return ""
	}
	return id
}
