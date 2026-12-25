package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// The archives a server holds: listed, downloaded, taken in, kept to the
// retention policy and deleted. A backup whose library had not changed
// points at the archive an earlier one wrote, so a file goes only when no
// backup that stays points at it.

// allBackups reads every row, newest first.
func (b *Backups) allBackups(ctx context.Context) ([]Backup, error) {
	rows, err := b.db.ListBackups(ctx)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	out := make([]Backup, len(rows))
	for i, row := range rows {
		out[i] = readBackup(row)
	}
	return out, nil
}

// folderAnswered refuses a backup folder that does not answer within a
// bound, as one on a share whose server is off does not: nobody who only
// asks about the backups waits on it.
func (b *Backups) folderAnswered(ctx context.Context) error {
	look, err := b.Roots.answeredLook(ctx, &rootClaim{path: b.dir})
	if err != nil {
		return err
	}
	if look == nil {
		return errBackupFolderAway()
	}
	return nil
}

func errBackupFolderAway() error {
	return &Error{Kind: KindStorageUnwritable, Msg: "the backup folder does not answer",
		Params: map[string]string{"reason": "backup-folder"}}
}

// folderEntries are what the backup folder holds, nothing while there is
// no folder yet.
func (b *Backups) folderEntries(ctx context.Context) ([]os.DirEntry, error) {
	if err := b.folderAnswered(ctx); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(b.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return entries, b.folderRefused(ctx, err)
}

// folderFiles are the sizes of the files in the backup folder that have an
// archive's name.
type folderFiles map[string]int64

// hold reports whether the folder holds the archive of p, all of it: one
// still being copied in, or cut off on the way, is not that archive.
func (f folderFiles) hold(p *BackupPart) bool {
	size, ok := f[p.FileName]
	return p.held() && ok && size == p.SizeBytes
}

// folderFiles reads the backup folder, and answers none with an error: what
// decides about archives by them stops there.
func (b *Backups) folderFiles(ctx context.Context) (folderFiles, error) {
	files := folderFiles{}
	entries, err := b.folderEntries(ctx)
	if err != nil {
		return files, err
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), backupNamePrefix) {
			continue
		}
		if info, err := e.Info(); err == nil {
			files[e.Name()] = info.Size()
		}
	}
	return files, nil
}

// asTheyStand fills in what only the moment can say of the backups, all of
// them and newest first: the archives that are not in the folder, how far a
// running one is, and what the newest archive of each library says of the
// older ones, on every backup that holds it.
func (b *Backups) asTheyStand(rows []Backup, files folderFiles) {
	there, newest, seen := map[string]*BackupPart{}, map[string]*BackupPart{}, map[string]bool{}
	for i := range rows {
		for j := range rows[i].Parts {
			p := &rows[i].Parts[j]
			if !files.hold(p) {
				continue
			}
			there[p.FileName] = p
			// One somebody put there is a library's newest once a backup
			// found it to hold just the library's files.
			own := rows[i].Origin != originImported && !p.ByHand || p.State == partUnchanged
			if p.Kind == partAudio && own && !seen[p.Library] {
				seen[p.Library], newest[p.FileName] = true, p
			}
		}
	}
	lost, damaged := map[string]bool{}, map[string]bool{}
	for _, p := range newest {
		p.tellOlder(func(file string) *BackupPart { return there[file] })
		for _, o := range p.Older {
			lost[o.File], damaged[o.File] = o.Why != olderDamaged, o.Why == olderDamaged
		}
	}
	for i := range rows {
		bk := &rows[i]
		for j := range bk.Parts {
			p := &bk.Parts[j]
			if !p.held() {
				continue
			}
			if there[p.FileName] == nil {
				p.State = partMissing
				continue
			}
			if by := newest[p.FileName]; by != nil {
				p.Reason, p.OlderSummary = by.Reason, by.OlderSummary
			}
			p.HoldsLost, p.CannotRead = lost[p.FileName], damaged[p.FileName]
		}
		if bk.State == backupStateRunning {
			b.runningNow(bk)
		}
	}
}

// runningNow says how far a running backup is.
func (b *Backups) runningNow(bk *Backup) {
	b.runsMu.Lock()
	defer b.runsMu.Unlock()
	if run := b.runs[bk.ID]; run != nil {
		bk.CancelRequested = run.asked
		if run.progress != nil {
			at := *run.progress
			bk.Progress = &at
		}
	}
}

// List returns every backup, newest first, those the folder gained since
// included.
func (b *Backups) List(ctx context.Context) ([]Backup, error) {
	b.takeIn(ctx, true)
	out, err := b.allBackups(ctx)
	if err != nil {
		return nil, err
	}
	files, err := b.folderFiles(ctx)
	if err != nil {
		b.log.Warn("reading the backup folder", "folder", b.dir, "err", err)
	}
	b.asTheyStand(out, files)
	return out, nil
}

// Get returns one backup.
func (b *Backups) Get(ctx context.Context, id string) (Backup, error) {
	rows, err := b.allBackups(ctx)
	if err != nil {
		return Backup{}, err
	}
	files, err := b.folderFiles(ctx)
	if err != nil {
		b.log.Warn("reading the backup folder", "folder", b.dir, "err", err)
	}
	b.asTheyStand(rows, files)
	i := slices.IndexFunc(rows, func(bk Backup) bool { return bk.ID == id })
	if i < 0 {
		return Backup{}, errNotFound("no backup with id " + id)
	}
	return rows[i], nil
}

// ArchivePath resolves an archive of a backup for the download handler:
// the databases', or that of library's files.
func (b *Backups) ArchivePath(ctx context.Context, id, library string) (string, error) {
	bk, err := b.Get(ctx, id)
	if err != nil {
		return "", err
	}
	p := bk.part(library)
	switch {
	case p != nil && p.held():
		return b.archivePath(p.FileName), nil
	case p != nil && p.State == partMissing:
		return "", errNotFound("the backup archive file is missing")
	}
	return "", &Error{Kind: KindConflict, Msg: "the backup has no such archive"}
}

// errArchiveInUse refuses to take an archive from under a restore.
func errArchiveInUse(what string) error { return &Error{Kind: KindConflict, Msg: what} }

// Delete removes a backup and its archives, but for a library's archive
// another backup points at. With library, only that library's archive
// goes, from this backup and every other that points at it.
func (b *Backups) Delete(ctx context.Context, actor *UserCtx, id, library string) error {
	if err := b.folderAnswered(ctx); err != nil {
		return err
	}
	b.filesMu.Lock()
	defer b.filesMu.Unlock()
	bk, err := b.Get(ctx, id)
	if err != nil {
		return err
	}
	if bk.State == backupStateRunning {
		return &Error{Kind: KindConflict, Msg: "the backup is still running"}
	}
	rows, err := b.allBackups(ctx)
	if err != nil {
		return err
	}
	staged, restoring, err := b.archivesInUse(ctx)
	if err != nil {
		return err
	}
	drop := map[string]bool{}
	if library != "" {
		p := bk.part(library)
		if p == nil || p.FileName == "" || !p.held() && p.State != partMissing {
			return &Error{Kind: KindConflict, Msg: "the backup holds no files of " + library}
		}
		if slices.ContainsFunc(rows, func(r Backup) bool { return r.State == backupStateRunning && r.pointsAt(p.FileName) }) {
			return errArchiveInUse("the backup running now uses this archive")
		}
		drop[p.FileName] = true
	} else {
		if staged.BackupID == id {
			return errArchiveInUse("a staged restore references this backup; cancel it first")
		}
		for _, p := range bk.Parts {
			elsewhere := slices.ContainsFunc(rows, func(r Backup) bool { return r.ID != id && r.pointsAt(p.FileName) })
			if p.FileName != "" && !elsewhere {
				drop[p.FileName] = true
			}
		}
	}
	for name := range drop {
		if restoring[name] {
			return errArchiveInUse("files are being restored from this archive")
		}
	}
	detail := map[string]any{"origin": bk.Origin, "sizeBytes": bk.SizeBytes}
	if library != "" {
		p := bk.part(library)
		detail = map[string]any{"library": library, "fileName": p.FileName, "sizeBytes": p.SizeBytes}
	}
	whole := ""
	if library == "" {
		whole = id
	}
	if _, err := b.dropArchives(ctx, rows, drop, whole); err != nil {
		return b.folderRefused(ctx, err)
	}
	b.Audit.Record(ctx, actor, "backup.delete",
		AuditTarget{Kind: "backup", PID: bk.ID, Name: bk.FileName}, detail)
	return nil
}

// pointsAt reports whether the backup holds the archive name.
func (b *Backup) pointsAt(name string) bool {
	return name != "" && slices.ContainsFunc(b.Parts, func(p BackupPart) bool { return p.held() && p.FileName == name })
}

// archivesInUse are the archives a restore needs: the staged one, and
// those files are being put back from.
func (b *Backups) archivesInUse(ctx context.Context) (staged stagedMarker, restoring map[string]bool, err error) {
	staged, _, err = b.readStagedMarker()
	if err != nil {
		return staged, nil, &Error{Kind: KindInternal, Err: err}
	}
	restoring = map[string]bool{}
	id, err := b.db.ToolTaskHolding(ctx, restoreFilesLock)
	if err != nil {
		return staged, nil, &Error{Kind: KindInternal, Err: err}
	}
	if id == "" {
		return staged, restoring, nil
	}
	t, err := b.db.ToolTaskByID(ctx, id)
	if err != nil && !errors.Is(err, wdb.ErrNotFound) {
		return staged, nil, &Error{Kind: KindInternal, Err: err}
	}
	for _, r := range taskParamsOf(&t).Restores {
		restoring[r.Archive] = true
	}
	return staged, restoring, nil
}

// strayArchive is an archive in the folder that no backup holds.
type strayArchive struct {
	name     string
	size     int64
	modified time.Time
	manifest backupManifest
	byHand   bool
}

// part is the archive as a backup holds it.
func (a *strayArchive) part() BackupPart {
	m := a.manifest
	at := m.createdAt()
	if at.IsZero() {
		at = a.modified
	}
	return BackupPart{
		Kind: m.Kind, Library: m.Library, Media: m.Media, State: partDone, FileName: a.name, SizeBytes: a.size, WrittenAtNS: at.UnixNano(),
		Compression: m.Compression, Files: m.Files, UnreadFiles: m.UnreadFiles,
		Unread: m.Unread[:min(len(m.Unread), maxUnreadNamed)], Fingerprint: m.Fingerprint, ByHand: a.byHand,
	}
}

// backupIDShape is a backup pid, as the API takes one.
var backupIDShape = regexp.MustCompile(`^` + PrefixBackup + `-[0-9A-HJKMNP-TV-Z]{26}$`)

// TakeInRestored takes in this server's own archives that a database just
// restored does not know, as they were: retention goes on over them.
func (b *Backups) TakeInRestored(ctx context.Context) { b.takeIn(ctx, false) }

// takeIn takes in the archives in the folder that no backup holds. The
// archives of one run make one backup, or join it where it is listed;
// another server's are imported ones. byHand says that somebody put them
// there, so retention leaves them alone.
func (b *Backups) takeIn(ctx context.Context, byHand bool) {
	// Off the lock, which a folder that does not answer must not hold.
	entries, err := b.folderEntries(ctx)
	if err != nil || len(entries) == 0 {
		return
	}
	b.filesMu.Lock()
	defer b.filesMu.Unlock()
	rows, err := b.allBackups(ctx)
	if err != nil {
		b.log.Warn("reading the backups", "err", err)
		return
	}
	writing, known := map[string]bool{}, folderFiles{}
	for _, bk := range rows {
		if bk.State == backupStateRunning {
			writing[bk.FileName] = true
		}
		for _, p := range bk.Parts {
			if p.held() {
				known[p.FileName] = p.SizeBytes
			}
		}
	}
	var strays []strayArchive
	files := folderFiles{}
	for _, e := range entries {
		name := e.Name()
		if writing[name] || !e.Type().IsRegular() || !strings.HasPrefix(name, backupNamePrefix) || !strings.EqualFold(filepath.Ext(name), ".zip") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files[name] = info.Size()
		if size, ok := known[name]; ok && size == info.Size() {
			continue
		}
		// One that is no archive, or is still being copied in, is read
		// again once it has changed.
		look := fmt.Sprint(info.Size(), info.ModTime().UnixNano())
		if b.passed[name] == look {
			continue
		}
		b.passed[name] = look
		m, err := readArchiveManifest(b.archivePath(name))
		if err != nil {
			b.log.Info("a file in the backup folder is no archive this server reads", "file", name, "err", err)
			continue
		}
		strays = append(strays, strayArchive{name: name, size: info.Size(), modified: info.ModTime(), manifest: m})
	}
	if len(strays) == 0 {
		return
	}
	// The databases' archives first: they name their run.
	slices.SortStableFunc(strays, func(x, y strayArchive) int {
		return strings.Compare(y.manifest.Kind, x.manifest.Kind)
	})
	server := b.serverID(ctx)
	for i := range strays {
		a := &strays[i]
		at := slices.IndexFunc(rows, func(bk Backup) bool { return bk.ID == a.manifest.Backup })
		a.byHand = byHand && !(at >= 0 && rows[at].neverHad(a.manifest.Kind, a.manifest.Library))
		if at >= 0 && rows[at].State == backupStateRunning {
			// Being written, or landed late: looked at again after the run.
			delete(b.passed, a.name)
			continue
		}
		if at < 0 {
			rows = append(rows, b.backupFrom(a, server))
			at = len(rows) - 1
			if err := b.db.InsertBackup(ctx, rows[at].row()); err != nil {
				b.log.Warn("taking in an archive", "file", a.name, "err", err)
				continue
			}
		} else if !rows[at].take(a.part(), files) {
			// A copy of an archive that is listed.
			continue
		} else if err := b.db.UpdateBackup(ctx, rows[at].row()); err != nil {
			b.log.Warn("taking in an archive", "file", a.name, "err", err)
			continue
		}
		b.log.Info("took in an archive from the backup folder", "file", a.name, "backup", rows[at].ID)
		b.Audit.Record(ctx, nil, "backup.import", AuditTarget{Kind: "backup", PID: rows[at].ID, Name: a.name},
			map[string]any{"sizeBytes": a.size, "foundInFolder": true})
	}
}

// backupFrom is a backup made of an archive found in the folder.
func (b *Backups) backupFrom(a *strayArchive, server string) Backup {
	p := a.part()
	bk := Backup{
		ID: a.manifest.Backup, State: backupStateDone, Origin: originImported, FileName: a.name,
		SizeBytes: a.size, CreatedAtNS: p.WrittenAtNS, FinishedAtNS: p.WrittenAtNS, Parts: []BackupPart{p},
	}
	if !backupIDShape.MatchString(bk.ID) {
		bk.ID = PrefixBackup + "-" + ulid.Make().String()
	}
	if own := a.manifest.ownOrigin(server); own != "" {
		bk.Origin = own
	}
	return bk
}

// ownOrigin is how the run that wrote the archive was started, where that
// was a run of server; nothing for another's.
func (m *backupManifest) ownOrigin(server string) string {
	if server != "" && m.Server == server && (m.Trigger == originManual || m.Trigger == originScheduled) {
		return m.Trigger
	}
	return ""
}

// neverHad reports whether the backup says of a part of its own that no
// archive of it landed: one found in the folder is its run's then, cut off
// between the archive and the row.
func (b *Backup) neverHad(kind, library string) bool {
	if kind == partDatabases {
		library = ""
	}
	p := b.part(library)
	return p != nil && p.FileName == ""
}

// take gives a backup an archive its run wrote, unless it has that one.
func (b *Backup) take(p BackupPart, files folderFiles) bool {
	switch old := b.part(p.Library); {
	case old == nil && p.Kind == partDatabases:
		b.Parts = slices.Insert(b.Parts, 0, p)
	case old == nil:
		b.Parts = append(b.Parts, p)
	case files.hold(old):
		return false
	default:
		*old = p
	}
	if p.Kind == partDatabases {
		b.State, b.Error, b.FileName = backupStateDone, "", p.FileName
	}
	b.SizeBytes = 0
	for _, held := range b.Parts {
		if held.State == partDone {
			b.SizeBytes += held.SizeBytes
		}
	}
	b.FinishedAtNS = max(b.FinishedAtNS, p.WrittenAtNS)
	return true
}

// MaxBackupUpload is the biggest archive an upload brings.
const MaxBackupUpload = 16 << 30

// BackupUploadTooBig refuses an archive bigger than an upload may be.
func BackupUploadTooBig(maxBytes int64) error {
	return &Error{Kind: KindQuota, Msg: fmt.Sprintf("an archive of more than %s cannot be uploaded. Copy it into the backup folder on the server instead", sizeWords(maxBytes)),
		Params: map[string]string{"reason": "backup-upload", "maxBytes": strconv.FormatInt(maxBytes, 10)}}
}

// Import lands an uploaded archive: stream to a temp file, validate it
// is a WaxDeck backup, rename it in, and record the row. maxBytes
// bounds the stream when positive.
func (b *Backups) Import(ctx context.Context, actor *UserCtx, r io.Reader, maxBytes int64) (Backup, error) {
	if err := b.checkFolder(ctx); err != nil {
		return Backup{}, err
	}
	// A share can say at the end alone that it is full.
	failed := func(err error) error {
		if ranOut(err) {
			return &Error{Kind: KindStorageFull, Msg: "there is no room for the archive where backups are kept", Err: err}
		}
		return &Error{Kind: KindInternal, Err: err}
	}
	tmp, err := os.CreateTemp(b.dir, backupTempPrefix+"import"+backupTempMark+"-*")
	if err != nil {
		return Backup{}, failed(err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	defer tmp.Close()
	src := r
	if maxBytes > 0 {
		src = io.LimitReader(r, maxBytes+1)
	}
	n, err := io.Copy(tmp, src)
	if err != nil {
		return Backup{}, failed(err)
	}
	if maxBytes > 0 && n > maxBytes {
		return Backup{}, BackupUploadTooBig(maxBytes)
	}
	if err := tmp.Sync(); err != nil {
		return Backup{}, failed(err)
	}
	if err := tmp.Close(); err != nil {
		return Backup{}, failed(err)
	}
	m, err := readArchiveManifest(tmpName)
	if err != nil {
		return Backup{}, &Error{Kind: KindInvalid,
			Msg: "not a WaxDeck backup archive: " + err.Error()}
	}

	// Before a listing could take the renamed file in as one it found.
	b.filesMu.Lock()
	defer b.filesMu.Unlock()
	now := b.now().UTC()
	tail := ""
	if m.Kind == partAudio {
		tail = audioTail(m.Library)
	}
	fileName := b.freeName(backupNamePrefix+"-imported-"+now.Format("20060102-150405"), tail)
	if err := os.Rename(tmpName, b.archivePath(fileName)); err != nil {
		return Backup{}, &Error{Kind: KindInternal, Err: err}
	}
	backupFsyncDir(b.dir)
	a := strayArchive{name: fileName, size: n, modified: now, manifest: m}
	bk := b.backupFrom(&a, "")
	// A new one whatever run wrote it, which may be listed already.
	bk.ID = PrefixBackup + "-" + ulid.Make().String()
	bk.CreatedAtNS, bk.FinishedAtNS = now.UnixNano(), now.UnixNano()
	if err := b.db.InsertBackup(ctx, bk.row()); err != nil {
		return Backup{}, &Error{Kind: KindInternal, Err: err}
	}
	b.Audit.Record(ctx, actor, "backup.import",
		AuditTarget{Kind: "backup", PID: bk.ID, Name: bk.FileName},
		map[string]any{"sizeBytes": n})
	return bk, nil
}

// audioTail is what tells a library's archive from the databases' in its
// file name.
func audioTail(library string) string { return ".audio-" + archiveFolder(library) }

// liveSchemaVersion reads the running waxdeck.db schema version.
func (b *Backups) liveSchemaVersion(ctx context.Context) (int, error) {
	var v int
	err := b.db.Reader().QueryRowContext(ctx, "PRAGMA user_version").Scan(&v)
	return v, err
}

// backupFsyncDir makes a directory rename durable where the
// filesystem supports it; failures are not actionable here.
func backupFsyncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// setAsideKept is how long the databases a restore set aside stay beside
// the restored ones: long enough to find out that they were needed.
const setAsideKept = 30 * 24 * time.Hour

// setAsideShape is the name internal/restore gives them: the file's, and
// when it was set aside.
var setAsideShape = regexp.MustCompile(`^wax(?:bin|deck)\.db(?:-wal|-shm)?\.pre-restore-(\d{8}-\d{6})$`)

// sweepSetAside removes the databases earlier restores set aside once they
// are old.
func (b *Backups) sweepSetAside(ctx context.Context) {
	entries, err := os.ReadDir(b.dataDir)
	if err != nil {
		return
	}
	var gone []string
	for _, e := range entries {
		m := setAsideShape.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		at, err := time.Parse("20060102-150405", m[1])
		if err != nil || b.now().Sub(at) < setAsideKept {
			continue
		}
		if err := os.Remove(filepath.Join(b.dataDir, e.Name())); err != nil {
			b.log.Warn("removing a database an old restore set aside", "file", e.Name(), "err", err)
			continue
		}
		gone = append(gone, e.Name())
	}
	if len(gone) > 0 {
		b.log.Info("removed the databases an old restore set aside", "files", gone)
		b.Audit.Record(ctx, nil, "restore.set-aside-removed", AuditTarget{Kind: "backup"}, map[string]any{"files": gone})
	}
}

// SweepTempFiles removes orphaned temp files from the backup folder and
// the data directory, by the name everything a backup writes there has: at
// startup no backup can be running, so any survivor is a crash leftover
// holding space for nothing. The folder may hold other tools' files, which
// stay.
func (b *Backups) SweepTempFiles(ctx context.Context) {
	b.sweepFolder(ctx, 0)
	if entries, err := os.ReadDir(b.dataDir); err == nil {
		b.sweepTemps(b.dataDir, entries, 0)
	}
}

// sweepFolder removes those of the backup folder that nobody wrote to for
// left.
func (b *Backups) sweepFolder(ctx context.Context, left time.Duration) {
	entries, err := b.folderEntries(ctx)
	if err != nil {
		b.log.Warn("reading the backup folder", "folder", b.dir, "err", err)
	}
	b.sweepTemps(b.dir, entries, left)
}

func (b *Backups) sweepTemps(dir string, entries []os.DirEntry, left time.Duration) {
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, backupTempPrefix) || !strings.Contains(name, backupTempMark) {
			continue
		}
		if info, err := e.Info(); left > 0 && (err != nil || b.now().Sub(info.ModTime()) < left) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			b.log.Warn("removing orphaned backup temp file", "file", name, "err", err)
		} else {
			b.log.Info("removed orphaned backup temp file", "file", name)
		}
	}
}
