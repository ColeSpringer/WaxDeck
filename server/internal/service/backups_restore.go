package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/colespringer/waxbin/port"
	"github.com/colespringer/waxbin/waxerr"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// The restores of the databases: the preflight and the marker the boot path
// (internal/restore) acts on before anything opens, and what follows the
// start that applied one.

// SealedCasualty is one sealed credential a restore onto a different
// key cannot recover: an app-password, a private-feed login, a
// scrobble-connection, a notification-target or the lastfm secret by its
// Kind, and Name which one, for the operator.
type SealedCasualty struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// RestorePlan is the staged-restore preflight: what applying the named
// backup at next boot would mean.
type RestorePlan struct {
	BackupID         string
	StagedAtNS       int64
	KeyfilePresent   bool
	KeyfileMatches   bool
	SealedCasualties []SealedCasualty
	Warnings         []string
	// Parts are what the backup holds, and LeftOut this server's libraries
	// it holds no files of.
	Parts   []BackupPart
	LeftOut []string
}

// RestoreReportLike carries what the boot-time apply did, for the
// post-open sweep. It mirrors internal/restore's Report without
// importing it, plus the sealed casualties and the backup recorded at
// staging time, nil for a marker that does not say.
type RestoreReportLike struct {
	BackupID   string
	FileName   string
	SetAside   []string
	Casualties []SealedCasualty
	Backup     *Backup
}

// stagedMarker is the restore-staged.json shape. internal/restore reads
// backupId and fileName; the rest replays the plan to the admin UI.
type stagedMarker struct {
	BackupID         string           `json:"backupId"`
	FileName         string           `json:"fileName"`
	StagedAtNS       int64            `json:"stagedAtNS"`
	KeyfilePresent   bool             `json:"keyfilePresent"`
	KeyfileMatches   bool             `json:"keyfileMatches"`
	SealedCasualties []SealedCasualty `json:"sealedCasualties,omitempty"`
	Warnings         []string         `json:"warnings,omitempty"`
	LeftOut          []string         `json:"leftOut,omitempty"`
	// UnpackBytes is the room the start needs in the data directory.
	UnpackBytes int64 `json:"unpackBytes,omitempty"`
	// Backup is the whole backup. waxdeck.db was copied while that very
	// backup ran, so the restored one calls it cut short and knows none of
	// its libraries, and an imported one it does not know at all.
	Backup *Backup `json:"backup,omitempty"`
}

// extractArchiveEntry copies one named entry out of the archive into a
// temp file in dir, fsynced; the caller removes it.
func extractArchiveEntry(archivePath, entryName, dir, tmpPattern string) (string, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != entryName {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		defer rc.Close()
		out, err := os.CreateTemp(dir, tmpPattern)
		if err != nil {
			return "", err
		}
		if _, err := io.Copy(out, rc); err != nil {
			out.Close()
			os.Remove(out.Name())
			return "", err
		}
		if err := out.Sync(); err != nil {
			out.Close()
			os.Remove(out.Name())
			return "", err
		}
		if err := out.Close(); err != nil {
			os.Remove(out.Name())
			return "", err
		}
		return out.Name(), nil
	}
	return "", fmt.Errorf("archive has no %s", entryName)
}

// archiveUnpacked is how big entries of an archive are out of it.
func archiveUnpacked(archive string, entries ...string) (int64, error) {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return 0, err
	}
	defer zr.Close()
	size := int64(0)
	for _, f := range zr.File {
		if slices.Contains(entries, f.Name) {
			size += int64(min(f.UncompressedSize64, 1<<50))
		}
	}
	return size, nil
}

// archiveEntryStamp reads an archived database's stamp from its header
// alone, so a catalog of any size is never extracted to be judged.
func archiveEntryStamp(archive, entry string) (int32, error) {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return 0, err
	}
	defer zr.Close()
	rc, err := zr.Open(entry)
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	var hdr [100]byte
	n, err := io.ReadFull(rc, hdr[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return 0, err
	}
	stamp, err := port.ReadStamp(bytes.NewReader(hdr[:n]))
	if waxerr.Is(err, waxerr.CodeInvalid) {
		return 0, errors.New("not an sqlite database")
	}
	return stamp, err
}

func errNoDatabases() error {
	return &Error{Kind: KindConflict, Msg: "the backup holds no databases to restore"}
}

// StageRestore runs the restore preflight for a finished backup and
// persists the staged-restore marker the boot path acts on. Staging
// replaces any prior staged restore.
func (b *Backups) StageRestore(ctx context.Context, actor *UserCtx, id string) (RestorePlan, error) {
	row, err := b.Get(ctx, id)
	if err != nil {
		return RestorePlan{}, err
	}
	databases := row.part("")
	if databases == nil || !databases.held() {
		return RestorePlan{}, errNoDatabases()
	}
	archive := b.archivePath(databases.FileName)
	manifest, err := readArchiveManifest(archive)
	if err != nil {
		return RestorePlan{}, &Error{Kind: KindInvalid, Msg: "the archive is unreadable: " + err.Error()}
	}
	// The start unpacks both databases into the data directory, beside the
	// live ones, and without room for them it would not get past that.
	need, err := archiveUnpacked(archive, archiveEntryWaxbin, archiveEntryWaxdeck)
	if err != nil {
		return RestorePlan{}, &Error{Kind: KindInvalid, Msg: "the archive is unreadable: " + err.Error()}
	}
	if free, ok := b.free(b.dataDir); ok && free-databasesSpare < need {
		return RestorePlan{}, b.errNoRoom(b.dataDir, need+databasesSpare, free)
	}
	// There too: SQLite cannot work on every share backups are kept on, and
	// a disk that is full or takes no writes still gives its archives.
	probeDB, err := extractArchiveEntry(archive, archiveEntryWaxdeck, b.dataDir, backupTempPrefix+"probe"+backupTempMark+"-*")
	switch {
	case ranOut(err):
		return RestorePlan{}, b.errRanOut(ctx, b.dataDir, need+databasesSpare)
	case damagedZip(err):
		return RestorePlan{}, &Error{Kind: KindInvalid, Msg: "the archive is damaged: " + err.Error()}
	case err != nil:
		return RestorePlan{}, &Error{Kind: KindInternal, Err: err}
	}
	defer os.Remove(probeDB)
	if err := b.checkArchiveSchemas(ctx, archive, probeDB); err != nil {
		return RestorePlan{}, err
	}

	plan := RestorePlan{BackupID: id, StagedAtNS: b.now().UnixNano(), Parts: row.Parts}
	have, err := b.sources(ctx, false)
	if err != nil {
		return RestorePlan{}, err
	}
	for _, s := range have {
		if !slices.ContainsFunc(row.Parts, func(p BackupPart) bool {
			podcasts := p.Media == mediaPodcast
			return p.Kind == partAudio && p.held() && podcasts == s.Podcasts && (podcasts || p.Library == s.Name)
		}) {
			plan.LeftOut = append(plan.LeftOut, s.Name)
		}
	}
	if b.sealer == nil && b.Podcasts.loginSealer == nil {
		plan.Warnings = append(plan.Warnings,
			"this server has no secrets key; the archive's sealed credentials were not checked against one")
	} else {
		plan.KeyfilePresent = true
		if plan.SealedCasualties, err = b.sealedOnAnotherKey(ctx, probeDB); err != nil {
			return RestorePlan{}, &Error{Kind: KindInternal, Err: err}
		}
		plan.KeyfileMatches = len(plan.SealedCasualties) == 0
	}
	if created, err := time.Parse(time.RFC3339, manifest.CreatedAt); err == nil {
		if age := b.now().Sub(created); age > backupStaleWarnAge {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf(
				"the archive is %d days old; data written since then will be lost", int(age.Hours()/24)))
		}
	}

	// Retention or a delete may have taken the archive while it was looked
	// at. From here on they find it staged.
	if err := b.folderAnswered(ctx); err != nil {
		return RestorePlan{}, err
	}
	b.filesMu.Lock()
	defer b.filesMu.Unlock()
	if row, err = b.Get(ctx, id); err != nil {
		return RestorePlan{}, err
	}
	if p := row.part(""); p == nil || !p.held() || p.FileName != databases.FileName {
		return RestorePlan{}, errNoDatabases()
	}
	plan.Parts = row.Parts
	// Nobody saw this plan, so nothing is staged on it.
	if err := ctx.Err(); err != nil {
		return RestorePlan{}, err
	}
	// As its row has it, not as the folder stands now.
	stored, err := b.db.BackupByID(ctx, id)
	if err != nil {
		return RestorePlan{}, &Error{Kind: KindInternal, Err: err}
	}
	whole := readBackup(stored)
	marker := stagedMarker{
		BackupID:         plan.BackupID,
		FileName:         databases.FileName,
		StagedAtNS:       plan.StagedAtNS,
		KeyfilePresent:   plan.KeyfilePresent,
		KeyfileMatches:   plan.KeyfileMatches,
		SealedCasualties: plan.SealedCasualties,
		Warnings:         plan.Warnings,
		LeftOut:          plan.LeftOut,
		UnpackBytes:      need,
		Backup:           &whole,
	}
	if err := b.writeStagedMarker(marker); err != nil {
		return RestorePlan{}, &Error{Kind: KindInternal, Err: err}
	}
	b.Audit.Record(ctx, actor, "restore.stage",
		AuditTarget{Kind: "backup", PID: id, Name: row.FileName},
		map[string]any{"keyfilePresent": plan.KeyfilePresent,
			"keyfileMatches": plan.KeyfileMatches,
			"casualties":     len(plan.SealedCasualties),
			"warnings":       plan.Warnings})
	return plan, nil
}

// ErrArchiveSchema marks a refusal of an archive whose databases this
// server's schema cannot open.
var ErrArchiveSchema = errors.New("the archive's schema is not this server's")

// checkArchiveSchemas refuses an archive the next start would refuse:
// applied, it would set the live databases aside for ones this build
// will not open.
func (b *Backups) checkArchiveSchemas(ctx context.Context, archive, probeDB string) error {
	refuse := func(msg string) error { return &Error{Kind: KindInvalid, Msg: msg, Err: ErrArchiveSchema} }
	stale := refuse("the archive was built from a different schema baseline than this server's, " +
		"so the server would refuse it at start; restore it under the version it was taken with")
	switch err := wdb.CheckBaseline(ctx, probeDB); {
	case errors.Is(err, wdb.ErrStaleBaseline):
		return stale
	case errors.Is(err, wdb.ErrNewerSchema):
		return refuse("the archive comes from a newer server than this one; upgrade this server before restoring it")
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return &Error{Kind: KindInvalid, Msg: "the archive's waxdeck.db is not a database this server can read", Err: err}
	}
	got, err := archiveEntryStamp(archive, archiveEntryWaxbin)
	if err != nil {
		return &Error{Kind: KindInvalid, Msg: "the archive's catalog is unreadable: " + err.Error()}
	}
	want, err := b.catalogStamp()
	if err != nil {
		return &Error{Kind: KindInternal, Err: fmt.Errorf("reading this build's catalog stamp: %w", err)}
	}
	if got != want {
		return stale
	}
	return nil
}

// VetRestore refuses extracted restore databases this build would not
// open, before the boot-time apply sets the live ones aside; its reasons
// name the archive, never the files the refusals it wraps advise on.
func VetRestore(waxdeckDB, catalogDB string) error {
	ctx := context.Background()
	switch err := wdb.CheckBaseline(ctx, waxdeckDB); {
	case errors.Is(err, wdb.ErrStaleBaseline):
		return errors.New("its waxdeck.db was built from another schema baseline")
	case errors.Is(err, wdb.ErrNewerSchema):
		return errors.New("its waxdeck.db comes from a newer server")
	case err != nil:
		return errors.New("its waxdeck.db is not a database this server can read")
	}
	switch _, err := port.ValidateBackup(ctx, catalogDB); {
	case waxerr.ReasonOf(err) == port.ReasonStaleBackup:
		return errors.New("its catalog was built from another schema baseline")
	case err != nil:
		return errors.New("its catalog is not one this server can read")
	}
	return nil
}

// StagedRestore reports the currently staged restore, if any.
func (b *Backups) StagedRestore(ctx context.Context) (RestorePlan, error) {
	m, ok, err := b.readStagedMarker()
	if err != nil {
		return RestorePlan{}, &Error{Kind: KindInternal, Err: err}
	}
	if !ok {
		return RestorePlan{}, errNotFound("no restore is staged")
	}
	plan := RestorePlan{
		BackupID:         m.BackupID,
		StagedAtNS:       m.StagedAtNS,
		KeyfilePresent:   m.KeyfilePresent,
		KeyfileMatches:   m.KeyfileMatches,
		SealedCasualties: m.SealedCasualties,
		Warnings:         m.Warnings,
		LeftOut:          m.LeftOut,
	}
	if bk, err := b.Get(ctx, m.BackupID); err == nil {
		plan.Parts = bk.Parts
	} else if m.Backup != nil {
		plan.Parts = m.Backup.Parts
	}
	return plan, nil
}

// CancelStagedRestore removes the staged-restore marker.
func (b *Backups) CancelStagedRestore(ctx context.Context, actor *UserCtx) error {
	m, ok, err := b.readStagedMarker()
	if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	if !ok {
		return errNotFound("no restore is staged")
	}
	if err := os.Remove(b.markerPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return &Error{Kind: KindInternal, Err: err}
	}
	backupFsyncDir(b.dataDir)
	b.Audit.Record(ctx, actor, "restore.cancel",
		AuditTarget{Kind: "backup", PID: m.BackupID, Name: m.FileName}, nil)
	return nil
}

// PostRestoreSweep runs after the server reopens on restored databases:
// it records what the boot-time apply did, flags the sealed credentials
// that need re-entry and puts the backup back as it was staged, still
// running when it was staged before its libraries had landed, which
// SettleInterrupted then ends. One of this server's own, as the restored
// databases know it, is that again, whoever brought it here, and an
// uploaded one stands for its run. The sync stream reset itself happens earlier
// and elsewhere: main clears sync_state between the boot-time apply and the
// service open, so the reopened streams mint fresh generations and every
// outstanding client cursor answers sync-reset.
func (b *Backups) PostRestoreSweep(ctx context.Context, rep RestoreReportLike) error {
	detail := map[string]any{"backupId": rep.BackupID, "fileName": rep.FileName}
	if len(rep.SetAside) > 0 {
		detail["setAside"] = rep.SetAside
	}
	b.Audit.Record(ctx, nil, "restore.apply",
		AuditTarget{Kind: "backup", PID: rep.BackupID, Name: rep.FileName}, detail)
	if len(rep.Casualties) > 0 {
		list := make([]map[string]string, 0, len(rep.Casualties))
		for _, c := range rep.Casualties {
			list = append(list, map[string]string{"kind": c.Kind, "name": c.Name})
		}
		b.Audit.Record(ctx, nil, "restore.credentials-pending",
			AuditTarget{Kind: "backup", PID: rep.BackupID, Name: rep.FileName},
			map[string]any{"casualties": list})
	}
	// What the last backup of an earlier day left in the folder says nothing
	// of what is there.
	if err := b.db.SettingSet(ctx, settingBackupSeen, "", b.now().UnixNano()); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	if rep.Backup == nil || rep.Backup.ID != rep.BackupID {
		return nil
	}
	bk := *rep.Backup
	m, err := readArchiveManifest(b.archivePath(rep.FileName))
	if err != nil {
		b.log.Warn("reading the archive just restored from", "file", rep.FileName, "err", err)
	}
	if own := m.ownOrigin(b.serverID(ctx)); own != "" {
		if at := m.createdAt(); bk.Origin == originImported && !at.IsZero() {
			// Listed until now by when it was uploaded.
			bk.CreatedAtNS, bk.FinishedAtNS = at.UnixNano(), at.UnixNano()
		}
		bk.Origin = own
		for i := range bk.Parts {
			bk.Parts[i].ByHand = false
		}
	}
	if err := b.db.PutBackup(ctx, bk.row()); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	if m.Backup == "" || m.Backup == bk.ID {
		return nil
	}
	// The run itself, copied while it ran. What else it wrote is taken in
	// from the folder again.
	run, err := b.db.BackupByID(ctx, m.Backup)
	if err == nil && run.State == backupStateRunning {
		err = b.db.DeleteBackup(ctx, run.ID)
	}
	if err != nil && !errors.Is(err, wdb.ErrNotFound) {
		return &Error{Kind: KindInternal, Err: err}
	}
	return nil
}

// readStagedMarker loads the marker; ok is false when none is staged.
func (b *Backups) readStagedMarker() (stagedMarker, bool, error) {
	raw, err := os.ReadFile(b.markerPath())
	if errors.Is(err, os.ErrNotExist) {
		return stagedMarker{}, false, nil
	}
	if err != nil {
		return stagedMarker{}, false, err
	}
	var m stagedMarker
	if err := json.Unmarshal(raw, &m); err != nil {
		return stagedMarker{}, false, fmt.Errorf("corrupt staged-restore marker: %w", err)
	}
	return m, true, nil
}

// writeStagedMarker lands the marker atomically in the data dir.
func (b *Backups) writeStagedMarker(m stagedMarker) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(b.dataDir, "."+restoreMarkerName+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, b.markerPath()); err != nil {
		return err
	}
	backupFsyncDir(b.dataDir)
	return nil
}
