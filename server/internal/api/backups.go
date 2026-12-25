package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// The backups of the databases and the libraries' files, and the restores
// from them. The archives themselves are served by ServeBackupArchive
// (download.go).

func (s *Server) ListBackups(ctx context.Context, _ ListBackupsRequestObject) (ListBackupsResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	rows, err := s.svc.Backups.List(ctx)
	if err != nil {
		return nil, err
	}
	out := BackupList{Backups: make([]Backup, 0, len(rows))}
	for _, b := range rows {
		out.Backups = append(out.Backups, backupJSON(b))
	}
	return ListBackups200JSONResponse(out), nil
}

func (s *Server) CreateBackup(ctx context.Context, req CreateBackupRequestObject) (CreateBackupResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	row, err := s.svc.Backups.Create(ctx, uc, "manual", backupPlanFrom(req.Body))
	if err != nil {
		return nil, err
	}
	return CreateBackup202JSONResponse(backupJSON(row)), nil
}

func (s *Server) GetBackupComponents(ctx context.Context, _ GetBackupComponentsRequestObject) (GetBackupComponentsResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	c, err := s.svc.Backups.Components(ctx)
	if err != nil {
		return nil, err
	}
	return GetBackupComponents200JSONResponse(backupComponentsJSON(c)), nil
}

func (s *Server) GetBackup(ctx context.Context, req GetBackupRequestObject) (GetBackupResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	row, err := s.svc.Backups.Get(ctx, string(req.BackupId))
	if err != nil {
		return nil, err
	}
	return GetBackup200JSONResponse(backupJSON(row)), nil
}

func (s *Server) CancelBackup(ctx context.Context, req CancelBackupRequestObject) (CancelBackupResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	row, err := s.svc.Backups.Cancel(ctx, uc, string(req.BackupId))
	if err != nil {
		return nil, err
	}
	return CancelBackup200JSONResponse(backupJSON(row)), nil
}

func (s *Server) DeleteBackup(ctx context.Context, req DeleteBackupRequestObject) (DeleteBackupResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := s.svc.Backups.Delete(ctx, uc, string(req.BackupId), deref(req.Params.Library)); err != nil {
		return nil, err
	}
	return DeleteBackup204Response{}, nil
}

// DownloadBackup is unreachable: ServeBackupArchive owns BackupArchiveRoute
// on the outer mux, and an exact pattern wins over the generated router's
// /api/v1/ prefix. The method stays because the generated strict
// interface requires one for every declared operation, and the
// operation stays declared so clients keep generating against it. The
// generated response shape streams a whole body and cannot serve
// ranges, which is exactly why the raw handler exists.
//
// Reaching this means a mux registered the generated router without
// BackupArchiveRoute beside it, so the error names that rather than
// pretending to be a server fault.
func (s *Server) DownloadBackup(ctx context.Context, req DownloadBackupRequestObject) (DownloadBackupResponseObject, error) {
	return nil, errors.New("api: the backup archive is served outside the generated router; this mux is missing api.BackupArchiveRoute")
}

func (s *Server) ImportBackup(ctx context.Context, req ImportBackupRequestObject) (ImportBackupResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	row, err := s.svc.Backups.Import(ctx, uc, req.Body, service.MaxBackupUpload)
	if err != nil {
		return nil, err
	}
	return ImportBackup201JSONResponse(backupJSON(row)), nil
}

func (s *Server) RestoreBackupFiles(ctx context.Context, req RestoreBackupFilesRequestObject) (RestoreBackupFilesResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	asked := make([]service.FilesRestore, 0, len(req.Body.Libraries))
	for _, l := range req.Body.Libraries {
		asked = append(asked, service.FilesRestore{Library: l.Library, Into: deref(l.Into)})
	}
	task, err := s.svc.Backups.StartRestoreFiles(ctx, uc, string(req.BackupId), asked)
	if err != nil {
		return nil, err
	}
	return RestoreBackupFiles202JSONResponse(toolTaskJSON(task)), nil
}

func (s *Server) StageRestore(ctx context.Context, req StageRestoreRequestObject) (StageRestoreResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	plan, err := s.svc.Backups.StageRestore(ctx, uc, string(req.BackupId))
	if err != nil {
		kind := service.KindOf(err)
		if kind == service.KindInvalid && errors.Is(err, service.ErrArchiveSchema) {
			return nil, refuseParams(http.StatusBadRequest, "invalid-request", serviceMessage(err), map[string]string{"reason": "incompatible-schema"})
		}
		return nil, err
	}
	return StageRestore200JSONResponse(restorePlanJSON(plan)), nil
}

func (s *Server) GetStagedRestore(ctx context.Context, _ GetStagedRestoreRequestObject) (GetStagedRestoreResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	plan, err := s.svc.Backups.StagedRestore(ctx)
	if err != nil {
		return nil, err
	}
	return GetStagedRestore200JSONResponse(restorePlanJSON(plan)), nil
}

func (s *Server) CancelStagedRestore(ctx context.Context, _ CancelStagedRestoreRequestObject) (CancelStagedRestoreResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := s.svc.Backups.CancelStagedRestore(ctx, uc); err != nil {
		return nil, err
	}
	return CancelStagedRestore204Response{}, nil
}

// backupPlanFrom reads a plan off the wire, nil for none.
func backupPlanFrom(p *BackupPlan) *service.BackupPlan {
	if p == nil {
		return nil
	}
	out := &service.BackupPlan{DatabaseCompression: deref(p.DatabaseCompression), AudioCompression: deref(p.AudioCompression)}
	if p.Libraries != nil {
		out.Libraries = *p.Libraries
	}
	return out
}

func backupPlanJSON(p service.BackupPlan) BackupPlan {
	return BackupPlan{
		Libraries:           new(append([]string{}, p.Libraries...)),
		DatabaseCompression: new(p.DatabaseCompression),
		AudioCompression:    new(p.AudioCompression),
	}
}

func backupJSON(b service.Backup) Backup {
	out := Backup{
		Id:        b.ID,
		State:     b.State,
		Trigger:   b.Origin,
		FileName:  b.FileName,
		CreatedAt: time.Unix(0, b.CreatedAtNS).UTC(),
		Parts:     backupPartsJSON(b.Parts),
	}
	if b.SizeBytes > 0 {
		out.SizeBytes = new(b.SizeBytes)
	}
	if b.Error != "" {
		out.Error = new(b.Error)
	}
	if b.FinishedAtNS > 0 {
		out.FinishedAt = new(time.Unix(0, b.FinishedAtNS).UTC())
	}
	if b.CancelRequested {
		out.CancelRequested = new(true)
	}
	if p := b.Progress; p != nil {
		out.Progress = &BackupProgress{Phase: p.Phase}
		if p.Library != "" {
			out.Progress.Library = new(p.Library)
		}
		if p.FilesTotal > 0 {
			out.Progress.FilesDone, out.Progress.FilesTotal = new(p.FilesDone), new(p.FilesTotal)
			out.Progress.BytesDone, out.Progress.BytesTotal = new(p.BytesDone), new(p.BytesTotal)
		}
	}
	return out
}

func backupPartsJSON(parts []service.BackupPart) *[]BackupPart {
	out := make([]BackupPart, 0, len(parts))
	for _, p := range parts {
		w := BackupPart{Kind: p.Kind, State: p.State}
		for _, f := range []struct {
			to   **string
			from string
		}{
			{&w.Library, p.Library}, {&w.Media, p.Media}, {&w.Reason, p.Reason}, {&w.Error, p.Error},
			{&w.FileName, p.FileName}, {&w.Compression, p.Compression},
		} {
			if f.from != "" {
				*f.to = new(f.from)
			}
		}
		if p.NeedBytes > 0 {
			w.NeedBytes, w.FreeBytes = new(p.NeedBytes), new(p.FreeBytes)
		}
		if p.LostFiles > 0 {
			w.LostFiles = new(p.LostFiles)
		}
		if p.HoldsLost {
			w.HoldsLost = new(true)
		}
		if p.CannotRead {
			w.Damaged = new(true)
		}
		if p.OlderDamaged > 0 {
			w.OlderDamaged = new(p.OlderDamaged)
		}
		if p.OlderAtNS > 0 {
			w.OlderAt, w.OlderKept = new(time.Unix(0, p.OlderAtNS).UTC()), new(p.OlderKept)
		}
		if p.OlderKept {
			w.OlderArchives, w.OlderBytes = new(p.OlderArchives), new(p.OlderBytes)
		}
		if p.SizeBytes > 0 {
			w.SizeBytes = new(p.SizeBytes)
		}
		if p.WrittenAtNS > 0 {
			w.WrittenAt = new(time.Unix(0, p.WrittenAtNS).UTC())
		}
		if p.Kind == "audio" && p.FileName != "" && p.State != "removed" {
			w.Files = new(p.Files)
		}
		if p.UnreadFiles > 0 {
			w.UnreadFiles, w.Unread = new(p.UnreadFiles), new(append([]string{}, p.Unread...))
		}
		out = append(out, w)
	}
	return &out
}

func backupComponentsJSON(c service.BackupComponents) BackupComponents {
	out := BackupComponents{
		Folder: c.Folder, FolderWritable: c.FolderWritable,
		DatabasesBytes: c.DatabasesBytes, DatabasesNeedBytes: c.DatabasesNeedBytes, MaxUploadBytes: c.MaxUploadBytes,
		Libraries: make([]BackupLibrary, 0, len(c.Libraries)),
	}
	if c.FreeBytes >= 0 {
		out.FreeBytes = new(c.FreeBytes)
	}
	for _, l := range c.Libraries {
		w := BackupLibrary{
			Name: l.Name, Path: l.Path, Media: l.Media, ItemCount: l.ItemCount, Measuring: l.Measuring,
			Unchanged: l.Unchanged, Unreachable: l.Unreachable, ReadOnly: l.ReadOnly,
		}
		if l.Counted {
			w.Files, w.SizeBytes, w.NeedBytes = new(l.Files), new(l.SizeBytes), new(l.NeedBytes)
		}
		if l.ArchivedAtNS > 0 {
			w.ArchivedAt = new(time.Unix(0, l.ArchivedAtNS).UTC())
		}
		if l.UnreachableReason != "" {
			w.UnreachableReason = new(l.UnreachableReason)
		}
		out.Libraries = append(out.Libraries, w)
	}
	return out
}

func restorePlanJSON(plan service.RestorePlan) RestorePlan {
	out := RestorePlan{
		BackupId:         plan.BackupID,
		StagedAt:         time.Unix(0, plan.StagedAtNS).UTC(),
		KeyfilePresent:   plan.KeyfilePresent,
		KeyfileMatches:   plan.KeyfileMatches,
		SealedCasualties: make([]SealedCasualty, 0, len(plan.SealedCasualties)),
		Warnings:         plan.Warnings,
		Parts:            backupPartsJSON(plan.Parts),
		LeftOut:          new(append([]string{}, plan.LeftOut...)),
	}
	if out.Warnings == nil {
		out.Warnings = []string{}
	}
	for _, c := range plan.SealedCasualties {
		out.SealedCasualties = append(out.SealedCasualties, SealedCasualty{Kind: c.Kind, Name: c.Name})
	}
	return out
}
