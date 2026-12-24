package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// --- audit -------------------------------------------------------------------------

func (s *Server) ListAuditEvents(ctx context.Context, req ListAuditEventsRequestObject) (ListAuditEventsResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	limit, err := pageLimit(req.Params.Limit, 100, 500)
	if err != nil {
		return nil, err
	}
	filter := service.AuditFilter{
		Action:    deref(req.Params.Action),
		ActorID:   deref(req.Params.ActorId),
		TargetPID: deref(req.Params.TargetPid),
	}
	page, err := s.svc.Audit.Events(ctx, filter, deref(req.Params.Cursor), limit)
	if err != nil {
		return nil, err
	}
	out := AuditEventPage{Events: make([]AuditEvent, 0, len(page.Events))}
	for _, e := range page.Events {
		out.Events = append(out.Events, auditEventJSON(e))
	}
	if page.Next != "" {
		out.NextCursor = new(page.Next)
	}
	return ListAuditEvents200JSONResponse(out), nil
}

func auditEventJSON(e service.AuditEventDTO) AuditEvent {
	out := AuditEvent{
		Id:        e.ID,
		Action:    e.Action,
		CreatedAt: time.Unix(0, e.CreatedAtNS).UTC(),
	}
	if e.ActorID != "" {
		out.ActorId = new(e.ActorID)
	}
	if e.ActorName != "" {
		out.ActorName = new(e.ActorName)
	}
	if e.TargetKind != "" {
		out.TargetKind = new(e.TargetKind)
	}
	if e.TargetPID != "" {
		out.TargetPid = new(e.TargetPID)
	}
	if e.TargetName != "" {
		out.TargetName = new(e.TargetName)
	}
	if len(e.Detail) > 0 {
		detail := e.Detail
		out.Detail = &detail
	}
	return out
}

// --- runtime settings --------------------------------------------------------------

func (s *Server) GetAdminSettings(ctx context.Context, _ GetAdminSettingsRequestObject) (GetAdminSettingsResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	st, err := s.svc.Settings.AdminSettingsGet(ctx)
	if err != nil {
		return nil, err
	}
	return GetAdminSettings200JSONResponse(adminSettingsJSON(st)), nil
}

func (s *Server) PutAdminSettings(ctx context.Context, req PutAdminSettingsRequestObject) (PutAdminSettingsResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	st, err := s.svc.Settings.AdminSettingsPut(ctx, uc, service.AdminSettingsChange{
		SignupEnabled:       req.Body.SignupEnabled,
		ReadOnly:            req.Body.ReadOnly,
		SonicAnalysis:       req.Body.SonicAnalysis,
		BackupKeepCount:     req.Body.BackupKeepCount,
		BackupKeepBytes:     req.Body.BackupKeepBytes,
		TrashRetentionDays:  req.Body.TrashRetentionDays,
		TaskRetentionDays:   req.Body.TaskRetentionDays,
		EnrichmentWriteTags: req.Body.EnrichmentWriteTags,
		RadioExternalArt:    req.Body.RadioExternalArt,
	})
	if err != nil {
		return nil, err
	}
	return PutAdminSettings200JSONResponse(adminSettingsJSON(st)), nil
}

func adminSettingsJSON(st service.AdminSettings) AdminSettings {
	return AdminSettings{
		SignupEnabled:       st.SignupEnabled,
		ReadOnly:            st.ReadOnly,
		SonicAnalysis:       new(st.SonicAnalysis),
		BackupKeepCount:     st.BackupKeepCount,
		BackupKeepBytes:     st.BackupKeepBytes,
		TrashRetentionDays:  new(st.TrashRetentionDays),
		TaskRetentionDays:   new(st.TaskRetentionDays),
		EnrichmentWriteTags: new(st.EnrichmentWriteTags),
		RadioExternalArt:    new(st.RadioExternalArt),
	}
}

// --- transcoding limits ------------------------------------------------------------

func (s *Server) GetTranscodingLimits(ctx context.Context, _ GetTranscodingLimitsRequestObject) (GetTranscodingLimitsResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	lim := s.svc.Settings.TranscodingLimitsGet(ctx)
	return GetTranscodingLimits200JSONResponse(transcodingLimitsJSON(lim)), nil
}

func (s *Server) GetTranscodingActivity(ctx context.Context, _ GetTranscodingActivityRequestObject) (GetTranscodingActivityResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	activity := s.svc.Playback.ActiveTranscodeSessions()
	timelines := activity.Timelines
	return GetTranscodingActivity200JSONResponse(TranscodingActivity{
		ActiveSessions:  activity.Sessions,
		ActiveTimelines: &timelines,
	}), nil
}

func (s *Server) GetSidecarStatus(ctx context.Context, _ GetSidecarStatusRequestObject) (GetSidecarStatusResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	st, err := s.svc.Ingest.SidecarStatus(userCtx(ctx))
	if err != nil {
		return nil, err
	}
	out := SidecarStatus{
		Configured:      st.Configured,
		Reachable:       st.Reachable,
		State:           SidecarStatusState(st.State),
		LaunchFailures:  st.LaunchFailures,
		RefusedSessions: st.RefusedSessions,
	}
	if st.LaunchError != "" {
		out.LaunchError = new(st.LaunchError)
	}
	if st.FailedChecks > 0 {
		out.FailedChecks = new(st.FailedChecks)
	}
	if !st.RetryAt.IsZero() {
		out.RetryAt = new(st.RetryAt.UTC())
	}
	if !st.CheckedAt.IsZero() {
		out.CheckedAt = new(st.CheckedAt.UTC())
	}
	return GetSidecarStatus200JSONResponse(out), nil
}

func (s *Server) PutTranscodingLimits(ctx context.Context, req PutTranscodingLimitsRequestObject) (PutTranscodingLimitsResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	lim, err := s.svc.Settings.TranscodingLimitsPut(ctx, uc, service.TranscodingLimits{
		MaxConcurrent:         req.Body.MaxConcurrent,
		MaxConcurrentPerUser:  req.Body.MaxConcurrentPerUser,
		DefaultMaxBitrateKbps: req.Body.DefaultMaxBitrateKbps,
	})
	if err != nil {
		return nil, err
	}
	return PutTranscodingLimits200JSONResponse(transcodingLimitsJSON(lim)), nil
}

func transcodingLimitsJSON(lim service.TranscodingLimits) TranscodingLimits {
	return TranscodingLimits{
		MaxConcurrent:         lim.MaxConcurrent,
		MaxConcurrentPerUser:  lim.MaxConcurrentPerUser,
		DefaultMaxBitrateKbps: lim.DefaultMaxBitrateKbps,
	}
}

// --- transfer limits ---------------------------------------------------------------

func (s *Server) GetTransferLimits(ctx context.Context, _ GetTransferLimitsRequestObject) (GetTransferLimitsResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	return GetTransferLimits200JSONResponse(transferLimitsJSON(s.svc.Settings.TransferLimitsGet(ctx))), nil
}

func (s *Server) PutTransferLimits(ctx context.Context, req PutTransferLimitsRequestObject) (PutTransferLimitsResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	lim, err := s.svc.Settings.TransferLimitsPut(ctx, uc, service.TransferLimits{
		MaxServeKbps:        req.Body.MaxServeKbps,
		MaxServePerUserKbps: req.Body.MaxServePerUserKbps,
		MaxFetchKbps:        req.Body.MaxFetchKbps,
	})
	if err != nil {
		return nil, err
	}
	return PutTransferLimits200JSONResponse(transferLimitsJSON(lim)), nil
}

func transferLimitsJSON(lim service.TransferLimits) TransferLimits {
	return TransferLimits{
		MaxServeKbps:        lim.MaxServeKbps,
		MaxServePerUserKbps: lim.MaxServePerUserKbps,
		MaxFetchKbps:        lim.MaxFetchKbps,
	}
}

// --- schedules ---------------------------------------------------------------------

func (s *Server) ListSchedules(ctx context.Context, _ ListSchedulesRequestObject) (ListSchedulesResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	rows := s.svc.Integrations.Schedules(ctx)
	out := ScheduleList{Schedules: make([]Schedule, 0, len(rows))}
	for _, row := range rows {
		out.Schedules = append(out.Schedules, scheduleJSON(row))
	}
	return ListSchedules200JSONResponse(out), nil
}

func (s *Server) PutSchedule(ctx context.Context, req PutScheduleRequestObject) (PutScheduleResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	row, err := s.svc.Integrations.PutSchedule(ctx, uc, string(req.Kind), req.Body.Cron, req.Body.Enabled)
	if err != nil {
		return nil, err
	}
	return PutSchedule200JSONResponse(scheduleJSON(row)), nil
}

func scheduleJSON(row service.ScheduleDTO) Schedule {
	out := Schedule{
		Kind:    ScheduleKind(row.Kind),
		Cron:    row.Cron,
		Enabled: row.Enabled,
	}
	if row.LastRunNS > 0 {
		out.LastRunAt = new(time.Unix(0, row.LastRunNS).UTC())
	}
	if row.LastStatus != "" {
		out.LastStatus = new(row.LastStatus)
	}
	if row.LastError != "" {
		out.LastError = new(row.LastError)
	}
	if row.NextRunNS > 0 {
		out.NextRunAt = new(time.Unix(0, row.NextRunNS).UTC())
	}
	return out
}

// --- trash -------------------------------------------------------------------------

func (s *Server) ListTrash(ctx context.Context, req ListTrashRequestObject) (ListTrashResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	limit, err := pageLimit(req.Params.Limit, 200, 1000)
	if err != nil {
		return nil, err
	}
	entries, err := s.svc.Tools.TrashEntries(ctx, uc, derefBool(req.Params.IncludeRestored), limit)
	if err != nil {
		return nil, err
	}
	out := TrashList{Entries: make([]TrashEntry, 0, len(entries))}
	for _, e := range entries {
		row := TrashEntry{
			Id:        e.ID,
			Name:      e.Name,
			Reason:    e.Reason,
			SizeBytes: e.SizeBytes,
			TrashedAt: time.Unix(0, e.TrashedAtNS).UTC(),
		}
		if e.ItemPID != "" {
			row.ItemPid = new(e.ItemPID)
		}
		if e.RestoredNS > 0 {
			row.RestoredAt = new(time.Unix(0, e.RestoredNS).UTC())
		}
		if e.LibraryPID != "" {
			row.LibraryPid = new(e.LibraryPID)
		}
		if e.LibraryName != "" {
			row.LibraryName = new(e.LibraryName)
		}
		out.Entries = append(out.Entries, row)
	}
	return ListTrash200JSONResponse(out), nil
}

func (s *Server) RestoreTrashEntry(ctx context.Context, req RestoreTrashEntryRequestObject) (RestoreTrashEntryResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := s.svc.Tools.RestoreTrashEntry(ctx, uc, string(req.TrashId)); err != nil {
		kind := service.KindOf(err)
		if kind == service.KindConflict || kind == service.KindInvalid {
			return nil, refuse(http.StatusConflict, "conflict", serviceMessage(err))
		}
		return nil, err
	}
	return RestoreTrashEntry204Response{}, nil
}

func (s *Server) EmptyTrash(ctx context.Context, _ EmptyTrashRequestObject) (EmptyTrashResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	rep, err := s.svc.Tools.EmptyTrash(ctx, uc)
	if err != nil {
		return nil, err
	}
	return EmptyTrash200JSONResponse(TrashEmptyResult{
		Purged:          rep.Purged,
		Errored:         rep.Errored,
		ReclaimedBytes:  rep.ReclaimedBytes,
		SkippedReadOnly: rep.SkippedReadOnly,
	}), nil
}

func (s *Server) PurgeTrashEntry(ctx context.Context, req PurgeTrashEntryRequestObject) (PurgeTrashEntryResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	reclaimed, err := s.svc.Tools.PurgeTrashEntry(ctx, uc, string(req.TrashId))
	if err != nil {
		// A malformed or unknown trash id both read as "no such entry".
		if kind := service.KindOf(err); kind == service.KindNotFound || kind == service.KindInvalid {
			return nil, refuse(http.StatusNotFound, "not-found", "no trash entry with id "+string(req.TrashId))
		}
		return nil, err
	}
	return PurgeTrashEntry200JSONResponse(TrashPurgeResult{ReclaimedBytes: reclaimed}), nil
}

// --- thumbnail cache ---------------------------------------------------------------

func (s *Server) GetThumbnailCache(ctx context.Context, _ GetThumbnailCacheRequestObject) (GetThumbnailCacheResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	rep, err := s.svc.ThumbCacheStats(ctx, uc)
	if err != nil {
		return nil, err
	}
	out := ThumbnailCacheReport{
		Rows: rep.Rows, Bytes: rep.Bytes,
		Sources: rep.Sources, ArtSources: rep.ArtSources,
		ArtSourceBytes: rep.ArtSourceBytes,
		Rungs:          make([]ThumbnailRung, 0, len(rep.Rungs)),
	}
	// Both timestamps are zero together on an empty cache, and an empty
	// cache has no oldest entry rather than one at the epoch.
	if rep.OldestAtNS != 0 {
		out.OldestAt = new(time.Unix(0, rep.OldestAtNS).UTC())
	}
	if rep.NewestAtNS != 0 {
		out.NewestAt = new(time.Unix(0, rep.NewestAtNS).UTC())
	}
	for _, r := range rep.Rungs {
		out.Rungs = append(out.Rungs, ThumbnailRung{Size: r.Size, Rows: r.Rows, Bytes: r.Bytes})
	}
	return GetThumbnailCache200JSONResponse(out), nil
}

func (s *Server) PruneThumbnailCache(ctx context.Context, req PruneThumbnailCacheRequestObject) (PruneThumbnailCacheResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	// The two bounds are forwarded as they arrived, absences included:
	// an absent field is unbounded on that axis and a zero is a real
	// bound, so folding them into numbers here would lose the
	// difference the service refuses on.
	rep, err := s.svc.PruneThumbnails(ctx, uc, req.Body.OlderThanSeconds, req.Body.MaxBytes)
	if err != nil {
		return nil, err
	}
	return PruneThumbnailCache200JSONResponse(ThumbnailPruneResult{
		Removed: rep.Removed, FreedBytes: rep.FreedBytes,
	}), nil
}

func (s *Server) GetEnrichmentCache(ctx context.Context, _ GetEnrichmentCacheRequestObject) (GetEnrichmentCacheResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	rep, err := s.svc.Enrichment.CacheStats(ctx, uc)
	if err != nil {
		return nil, err
	}
	return GetEnrichmentCache200JSONResponse(enrichmentCacheReport(rep)), nil
}

// enrichmentCacheReport is the census on the wire. The stamps follow the
// rows, since a fetch stamp of zero is still a stamp.
func enrichmentCacheReport(rep service.EnrichCacheDTO) EnrichmentCacheReport {
	out := EnrichmentCacheReport{
		Rows: rep.Rows, Bytes: rep.Bytes,
		ExemptRows: rep.ExemptRows, ExemptBytes: rep.ExemptBytes,
		Kinds: make([]EnrichmentCacheKind, 0, len(rep.Kinds)),
	}
	if rep.Rows > 0 {
		out.OldestAt = new(time.Unix(0, rep.OldestAtNS).UTC())
		out.NewestAt = new(time.Unix(0, rep.NewestAtNS).UTC())
	}
	for _, k := range rep.Kinds {
		out.Kinds = append(out.Kinds, EnrichmentCacheKind{Kind: k.Kind, Rows: k.Rows, Bytes: k.Bytes, Exempt: k.Exempt})
	}
	return out
}

func (s *Server) PruneEnrichmentCache(ctx context.Context, req PruneEnrichmentCacheRequestObject) (PruneEnrichmentCacheResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	// Forwarded as they arrived: an absent bound and a zero one differ.
	rep, err := s.svc.Enrichment.PruneEnrichmentCache(ctx, uc, req.Body.OlderThanSeconds, req.Body.MaxBytes)
	if err != nil {
		return nil, err
	}
	return PruneEnrichmentCache200JSONResponse(EnrichmentCachePruneResult{
		Removed: rep.Removed, FreedBytes: rep.FreedBytes,
	}), nil
}

// --- deletion ----------------------------------------------------------------------

func (s *Server) DeleteLibraryItems(ctx context.Context, req DeleteLibraryItemsRequestObject) (DeleteLibraryItemsResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	mode := ""
	if req.Body.Mode != nil {
		mode = string(*req.Body.Mode)
	}
	res, err := s.svc.Tools.DeleteItems(ctx, uc, req.Body.Pids, mode, derefBool(req.Body.DryRun))
	if err != nil {
		if service.KindOf(err) == service.KindInvalid && errors.Is(err, service.ErrCueRipPart) {
			return nil, refuseParams(http.StatusBadRequest, "invalid-request", serviceMessage(err), cueRipParams(err))
		}
		return nil, err
	}
	return DeleteLibraryItems200JSONResponse(deleteResultJSON(res)), nil
}

// deleteResultJSON is a deletion's plan or outcome in the spec's words.
func deleteResultJSON(res service.DeleteItemsResultDTO) DeleteItemsResult {
	out := DeleteItemsResult{Applied: res.Applied, Mode: res.Mode,
		Entries: make([]DeletePlanEntry, 0, len(res.Entries))}
	for _, e := range res.Entries {
		row := DeletePlanEntry{Pid: e.PID, Files: e.Files, Bytes: e.Bytes, ItemSurvives: new(e.ItemSurvives)}
		if e.Name != "" {
			row.Name = new(e.Name)
		}
		if len(e.Paths) > 0 {
			row.Paths = new(append([]string{}, e.Paths...))
		}
		if len(e.Sidecars) > 0 {
			row.Sidecars = new(append([]string{}, e.Sidecars...))
		}
		if e.Failed > 0 {
			row.Failed, row.Error = new(e.Failed), new(e.Error)
		}
		if len(e.FileList) > 0 {
			files := make([]DeletePlanFile, 0, len(e.FileList))
			for _, f := range e.FileList {
				file := DeletePlanFile{FilePid: service.FileAPIPID(f.FilePID), Name: f.Name, Role: f.Role}
				if f.SizeBytes > 0 {
					file.SizeBytes = new(f.SizeBytes)
				}
				files = append(files, file)
			}
			row.FileList = &files
		}
		out.Entries = append(out.Entries, row)
	}
	if len(res.Folders) > 0 {
		folders := make([]DeleteFolder, 0, len(res.Folders))
		for _, f := range res.Folders {
			folder := DeleteFolder{Path: f.Path}
			if len(f.Companions) > 0 {
				folder.Companions = new(append([]string{}, f.Companions...))
			}
			folders = append(folders, folder)
		}
		out.Folders = &folders
	}
	if len(res.Warnings) > 0 {
		out.Warnings = &res.Warnings
	}
	if res.Applied {
		out.Trashed, out.Deleted, out.Failed = new(res.Trashed), new(res.Deleted), new(res.Failed)
		out.DirsPruned, out.ReclaimedBytes = new(res.DirsPruned), new(res.ReclaimedBytes)
	}
	return out
}

// --- catalog jobs ------------------------------------------------------------------

func (s *Server) ListJobs(ctx context.Context, req ListJobsRequestObject) (ListJobsResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	limit, err := pageLimit(req.Params.Limit, 50, 200)
	if err != nil {
		return nil, err
	}
	jobs, err := s.svc.Jobs.List(ctx, uc, limit)
	if err != nil {
		return nil, err
	}
	out := JobList{Jobs: make([]Job, 0, len(jobs))}
	for _, job := range jobs {
		out.Jobs = append(out.Jobs, jobJSON(job))
	}
	return ListJobs200JSONResponse(out), nil
}

func (s *Server) ClearFinishedJobs(ctx context.Context, _ ClearFinishedJobsRequestObject) (ClearFinishedJobsResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	n, err := s.svc.Jobs.ClearFinishedJobs(ctx, uc)
	if err != nil {
		return nil, err
	}
	return ClearFinishedJobs200JSONResponse(JobsCleared{Cleared: n}), nil
}

func (s *Server) ClearJob(ctx context.Context, req ClearJobRequestObject) (ClearJobResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := s.svc.Jobs.ClearJob(ctx, uc, req.Pid); err != nil {
		return nil, err
	}
	return ClearJob204Response{}, nil
}

// --- library read-only -------------------------------------------------------------

func (s *Server) SetLibraryReadOnly(ctx context.Context, req SetLibraryReadOnlyRequestObject) (SetLibraryReadOnlyResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	if err := s.svc.Settings.LibraryReadOnlySet(ctx, uc, req.Pid, req.Body.ReadOnly); err != nil {
		return nil, err
	}
	return SetLibraryReadOnly200JSONResponse(LibraryReadOnly{ReadOnly: req.Body.ReadOnly, LibraryPid: new(req.Pid)}), nil
}

func (s *Server) SetLibraryFolderFallback(ctx context.Context, req SetLibraryFolderFallbackRequestObject) (SetLibraryFolderFallbackResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	if err := s.svc.Settings.LibraryFolderFallbackSet(ctx, uc, req.Pid, req.Body.FolderFallback); err != nil {
		return nil, err
	}
	return SetLibraryFolderFallback200JSONResponse(LibraryFolderFallback{
		FolderFallback: req.Body.FolderFallback, LibraryPid: new(req.Pid),
	}), nil
}

func (s *Server) SetLibraryMedia(ctx context.Context, req SetLibraryMediaRequestObject) (SetLibraryMediaResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	lib, err := s.svc.Roots.SetLibraryMedia(ctx, uc, req.Pid, string(req.Body.Media))
	if err != nil {
		return nil, err
	}
	return SetLibraryMedia200JSONResponse(libraryMediaChangedJSON(lib)), nil
}

func (s *Server) SetLibraryProfile(ctx context.Context, req SetLibraryProfileRequestObject) (SetLibraryProfileResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	lib, err := s.svc.Health.SetLibraryProfile(ctx, uc, req.Pid, req.Body.Profile)
	if err != nil {
		return nil, err
	}
	return SetLibraryProfile200JSONResponse(libraryDTO(lib)), nil
}

func (s *Server) CreateLibrary(ctx context.Context, req CreateLibraryRequestObject) (CreateLibraryResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	in := service.AddLibraryInput{
		Name:        req.Body.Name,
		Path:        req.Body.Path,
		Managed:     derefBool(req.Body.Managed),
		AllowAbsent: derefBool(req.Body.AllowAbsent),
	}
	if req.Body.Media != nil {
		in.Media = string(*req.Body.Media)
	}
	lib, err := s.svc.Roots.AddLibrary(ctx, uc, in)
	if err != nil {
		return nil, err
	}
	return CreateLibrary201JSONResponse(libraryCreatedJSON(lib)), nil
}

func (s *Server) RemoveLibrary(ctx context.Context, req RemoveLibraryRequestObject) (RemoveLibraryResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	job, err := s.svc.Roots.RemoveLibrary(ctx, uc, req.Pid)
	if err != nil {
		return nil, err
	}
	return RemoveLibrary202JSONResponse(jobJSON(job)), nil
}

func (s *Server) ReconcileLibrary(ctx context.Context, req ReconcileLibraryRequestObject) (ReconcileLibraryResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	job, err := s.svc.Roots.ReconcileLibrary(ctx, uc, req.Pid)
	if err != nil {
		if service.KindOf(err) == service.KindConflict {
			return nil, refuse(http.StatusConflict, "conflict", "a conflicting catalog job is already running")
		}
		return nil, err
	}
	return ReconcileLibrary202JSONResponse(jobJSON(job)), nil
}

// libraryCreatedJSON is Library's fields plus the warning and the scan
// flag: the generators flatten the allOf rather than embed a Library.
func libraryCreatedJSON(lib service.LibraryInfo) LibraryCreated {
	base := libraryDTO(lib)
	out := LibraryCreated{
		Pid:            base.Pid,
		Name:           base.Name,
		Media:          base.Media,
		Path:           base.Path,
		ItemCount:      base.ItemCount,
		ReadOnly:       base.ReadOnly,
		FolderFallback: base.FolderFallback,
		MediaDeclared:  base.MediaDeclared,
		Managed:        base.Managed,
		Profile:        base.Profile,
		Configured:     base.Configured,
		Unreachable:    base.Unreachable,
		MissingHeld:    base.MissingHeld,
		Writable:       base.Writable,
	}
	if base.UnreachableReason != nil {
		out.UnreachableReason = new(LibraryCreatedUnreachableReason(*base.UnreachableReason))
	}
	if lib.StreamingWarning != "" {
		out.StreamingWarning = new(lib.StreamingWarning)
	}
	out.ScanStarted = new(lib.ScanStarted)
	return out
}

// libraryMediaChangedJSON is a media change's answer: the library, and
// whether its scan started.
func libraryMediaChangedJSON(lib service.LibraryInfo) LibraryMediaChanged {
	base := libraryDTO(lib)
	out := LibraryMediaChanged{
		Pid:            base.Pid,
		Name:           base.Name,
		Media:          base.Media,
		MediaDeclared:  base.MediaDeclared,
		Path:           base.Path,
		ItemCount:      base.ItemCount,
		ReadOnly:       base.ReadOnly,
		FolderFallback: base.FolderFallback,
		Managed:        base.Managed,
		Profile:        base.Profile,
		Configured:     base.Configured,
		Unreachable:    base.Unreachable,
		MissingHeld:    base.MissingHeld,
		Writable:       base.Writable,
		ScanStarted:    lib.ScanStarted,
	}
	if base.UnreachableReason != nil {
		out.UnreachableReason = new(LibraryMediaChangedUnreachableReason(*base.UnreachableReason))
	}
	return out
}

// libraryDTO renders a catalog library for the admin surface. The count
// is omitted rather than sent as zero where nothing counted it (a
// create), so a client can tell "nothing here yet" from "not asked".
func libraryDTO(lib service.LibraryInfo) Library {
	out := Library{Pid: lib.PID, Name: lib.Name, ReadOnly: lib.ReadOnly, Managed: lib.Managed,
		FolderFallback: new(lib.FolderFallback)}
	if lib.Managed && lib.Profile != "" {
		out.Profile = new(lib.Profile)
	}
	if lib.Media != "" {
		out.Media = new(lib.Media)
	}
	if lib.MediaDeclared {
		out.MediaDeclared = new(true)
	}
	if lib.Path != "" {
		out.Path = new(lib.Path)
	}
	if lib.ItemCount > 0 {
		out.ItemCount = new(lib.ItemCount)
	}
	if lib.Configured {
		out.Configured = new(true)
	}
	if lib.Unreachable {
		out.Unreachable = new(true)
		if lib.UnreachableReason != "" {
			out.UnreachableReason = new(LibraryUnreachableReason(lib.UnreachableReason))
		}
	}
	if lib.MissingHeld > 0 {
		out.MissingHeld = new(lib.MissingHeld)
	}
	out.Writable = lib.Writable
	return out
}

// --- migration ---------------------------------------------------------------------

func (s *Server) StageMigrationExport(ctx context.Context, req StageMigrationExportRequestObject) (StageMigrationExportResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	// The declared length, when the client gave one: room is checked
	// before the body is read rather than after it is on disk. A chunked
	// body says nothing, and the cap on the copy is what bounds it.
	declared := declaredBodyBytes(ctx)
	export, err := s.svc.Migrate.StageMigrationExport(ctx, uc, req.Body, declared)
	if err != nil {
		return nil, err
	}
	return StageMigrationExport201JSONResponse(migrationExportJSON(export)), nil
}

func (s *Server) DiscardMigrationExport(ctx context.Context, req DiscardMigrationExportRequestObject) (DiscardMigrationExportResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := s.svc.Migrate.DiscardMigrationExport(ctx, uc, string(req.ExportId)); err != nil {
		return nil, err
	}
	return DiscardMigrationExport204Response{}, nil
}

// migrationExportJSON renders a staged export for the API.
func migrationExportJSON(e service.MigrationExportDTO) MigrationExport {
	files := e.Files
	if files == nil {
		files = []string{}
	}
	return MigrationExport{
		Pid:       e.PID,
		Source:    MigrationExportSource(e.Source),
		Files:     files,
		SizeBytes: e.SizeBytes,
		ExpiresAt: e.ExpiresAt,
	}
}

func (s *Server) CreateMigration(ctx context.Context, req CreateMigrationRequestObject) (CreateMigrationResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	in := service.MigrationRequest{
		Source:    req.Body.Source,
		ServerURL: deref(req.Body.ServerUrl),
		Username:  deref(req.Body.Username),
		Password:  deref(req.Body.Password),
		Token:     deref(req.Body.Token),
		AccountID: deref(req.Body.AccountId),
		ExportID:  deref(req.Body.ExportId),
		Stars:     true, Ratings: true, History: true, Progress: true,
		DryRun: derefBool(req.Body.DryRun),
	}
	if o := req.Body.Options; o != nil {
		if o.Stars != nil {
			in.Stars = *o.Stars
		}
		if o.Ratings != nil {
			in.Ratings = *o.Ratings
		}
		if o.History != nil {
			in.History = *o.History
		}
		if o.Progress != nil {
			in.Progress = *o.Progress
		}
	}
	task, err := s.svc.Migrate.StartMigration(ctx, uc, in)
	if err != nil {
		return nil, err
	}
	return CreateMigration202JSONResponse(toolTaskJSON(task)), nil
}

// --- genre vocabulary --------------------------------------------------------------

// genreTreeJSON renders the service's vocabulary DTO.
func genreTreeJSON(d service.GenreTreeDTO) GenreTree {
	out := GenreTree{
		Source: GenreTreeSource(d.Source),
		Genres: make([]GenreNode, 0, len(d.Genres)),
	}
	for _, n := range d.Genres {
		node := GenreNode{Name: n.Name}
		if n.Parent != "" {
			node.Parent = new(n.Parent)
		}
		if len(n.Aliases) > 0 {
			node.Aliases = new(append([]string{}, n.Aliases...))
		}
		out.Genres = append(out.Genres, node)
	}
	return out
}

func (s *Server) GetGenreTree(ctx context.Context, req GetGenreTreeRequestObject) (GetGenreTreeResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	tree, err := s.svc.Reads.GenreTreeFor(ctx, uc)
	if err != nil {
		return nil, err
	}
	return GetGenreTree200JSONResponse(genreTreeJSON(tree)), nil
}

func (s *Server) PutGenreTree(ctx context.Context, req PutGenreTreeRequestObject) (PutGenreTreeResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	nodes := make([]service.GenreNodeDTO, 0, len(req.Body.Genres))
	for _, n := range req.Body.Genres {
		node := service.GenreNodeDTO{Name: n.Name, Parent: deref(n.Parent)}
		if n.Aliases != nil {
			node.Aliases = *n.Aliases
		}
		nodes = append(nodes, node)
	}
	tree, err := s.svc.Reads.PutGenreTree(ctx, uc, nodes)
	if err != nil {
		return nil, err
	}
	return PutGenreTree200JSONResponse(genreTreeJSON(tree)), nil
}

func (s *Server) CreateGenreNormalization(ctx context.Context, req CreateGenreNormalizationRequestObject) (CreateGenreNormalizationResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	dryRun := false
	if req.Body != nil {
		dryRun = derefBool(req.Body.DryRun)
	}
	task, err := s.svc.Reads.StartGenreNormalize(ctx, uc, dryRun)
	if err != nil {
		return nil, err
	}
	return CreateGenreNormalization202JSONResponse(toolTaskJSON(task)), nil
}

// --- task event stream -------------------------------------------------------------

// StreamToolTaskEvents serves one task's progress as server-sent
// events. The stream is a pull-based reader: each Read polls the task
// and blocks until it changes, so no goroutine is spawned and the
// generated response writer's copy loop drives the pacing.
func (s *Server) StreamToolTaskEvents(ctx context.Context, req StreamToolTaskEventsRequestObject) (StreamToolTaskEventsResponseObject, error) {
	uc := userCtx(ctx)
	p, _ := principalFromContext(ctx)
	task, err := s.svc.Tools.GetToolTaskFor(ctx, uc, string(req.TaskId))
	if err != nil {
		return nil, err
	}
	return StreamToolTaskEvents200TexteventStreamResponse{
		Body: &taskEventStream{ctx: ctx, s: s, uc: uc, sessionID: sessionIDOf(p), taskID: string(req.TaskId), last: task, checked: time.Now()},
	}, nil
}

// taskEventStream produces SSE frames on demand. The first Read emits
// the current state; later Reads poll until the task changes, then emit
// it; a terminal state emits a final done event and then EOF, and so
// does the end of the session that opened the stream.
type taskEventStream struct {
	ctx       context.Context
	s         *Server
	uc        *service.UserCtx
	sessionID string
	taskID    string
	last      service.ToolTaskDTO
	started   bool
	done      bool
	buf       []byte
	// checked is when the caller's session and rights were last read;
	// sentAt when the last frame was staged.
	checked time.Time
	sentAt  time.Time
}

func (t *taskEventStream) Read(p []byte) (int, error) {
	for len(t.buf) == 0 {
		if t.done {
			return 0, io.EOF
		}
		if !t.started {
			t.started = true
			t.stage(t.last)
			continue
		}
		if terminalTaskState(t.last.State) {
			t.buf = append(t.buf, "event: done\ndata: {}\n\n"...)
			t.done = true
			continue
		}
		select {
		case <-t.ctx.Done():
			return 0, t.ctx.Err()
		case <-time.After(time.Second):
		}
		// Every few polls the stream re-reads who is asking: the session
		// can end, and the account can lose what reading this task needed
		// (a demotion), which a fresh read would refuse. A read that
		// fails keeps the rights it had and tries again next time.
		if now := time.Now(); now.Sub(t.checked) >= t.s.streamRecheckEvery {
			t.checked = now
			if t.s.sessionEnded(t.ctx, t.sessionID) {
				return 0, io.EOF
			}
			uc, err := t.s.svc.Grants.UserCtxByID(t.ctx, t.uc.ID)
			if service.KindOf(err) == service.KindNotFound {
				return 0, io.EOF
			}
			if err == nil {
				t.uc = uc
			}
		}
		cur, err := t.s.svc.Tools.GetToolTaskFor(t.ctx, t.uc, t.taskID)
		if err != nil {
			return 0, io.EOF
		}
		if t.worthSending(cur, time.Now()) {
			t.last = cur
			t.stage(cur)
		}
	}
	n := copy(p, t.buf)
	t.buf = t.buf[n:]
	return n, nil
}

// stage buffers one task event frame.
func (t *taskEventStream) stage(task service.ToolTaskDTO) {
	t.sentAt = time.Now()
	payload, err := json.Marshal(toolTaskJSON(task))
	if err != nil {
		payload = []byte("{}")
	}
	t.buf = append(t.buf, fmt.Sprintf("event: task\ndata: %s\n\n", payload)...)
}

// terminalTaskState is service.ToolTaskFinished: a parked task ends its
// stream as a failed one does.
func terminalTaskState(state string) bool {
	return service.ToolTaskFinished(state)
}

// worthSending reports whether the task as it now reads is a frame to
// send: a change of state, error, wait, phase or cancel request at once,
// moving progress or activity at most every taskActivityEvery.
func (t *taskEventStream) worthSending(cur service.ToolTaskDTO, now time.Time) bool {
	last := t.last
	if last.State != cur.State || last.Error != cur.Error || last.WaitReason != cur.WaitReason ||
		activityPhase(last) != activityPhase(cur) || last.CancelRequested != cur.CancelRequested {
		return true
	}
	if last.ProgressPct == cur.ProgressPct && sameActivity(last.Activity, cur.Activity) {
		return false
	}
	return now.Sub(t.sentAt) >= taskActivityEvery
}

// taskActivityEvery paces a stream's frames for moving activity, as the
// task-progress markers are paced.
const taskActivityEvery = 2 * time.Second

func activityPhase(d service.ToolTaskDTO) string {
	if d.Activity == nil {
		return ""
	}
	return d.Activity.Phase
}

func sameActivity(a, b *service.ToolTaskActivity) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// --- backups -----------------------------------------------------------------------

func (s *Server) ListBackups(ctx context.Context, _ ListBackupsRequestObject) (ListBackupsResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	rows, err := s.backups.List(ctx)
	if err != nil {
		return nil, err
	}
	out := BackupList{Backups: make([]Backup, 0, len(rows))}
	for _, b := range rows {
		out.Backups = append(out.Backups, backupJSON(b))
	}
	return ListBackups200JSONResponse(out), nil
}

func (s *Server) CreateBackup(ctx context.Context, _ CreateBackupRequestObject) (CreateBackupResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	row, err := s.backups.Create(ctx, uc, "manual")
	if err != nil {
		return nil, err
	}
	// The runner loop in main drains this; a full channel is fine (the
	// loop also sweeps for claimed-but-unrun rows).
	if s.backupWake != nil {
		select {
		case s.backupWake <- row.ID:
		default:
		}
	}
	return CreateBackup202JSONResponse(backupJSON(row)), nil
}

func (s *Server) GetBackup(ctx context.Context, req GetBackupRequestObject) (GetBackupResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	row, err := s.backups.Get(ctx, string(req.BackupId))
	if err != nil {
		return nil, err
	}
	return GetBackup200JSONResponse(backupJSON(row)), nil
}

func (s *Server) DeleteBackup(ctx context.Context, req DeleteBackupRequestObject) (DeleteBackupResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if err := s.backups.Delete(ctx, uc, string(req.BackupId)); err != nil {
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
	const maxImportBytes = 16 << 30
	row, err := s.backups.Import(ctx, uc, req.Body, maxImportBytes)
	if err != nil {
		return nil, err
	}
	return ImportBackup201JSONResponse(backupJSON(row)), nil
}

func (s *Server) StageRestore(ctx context.Context, req StageRestoreRequestObject) (StageRestoreResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	plan, err := s.backups.StageRestore(ctx, uc, string(req.BackupId))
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
	plan, err := s.backups.StagedRestore(ctx)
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
	if err := s.backups.CancelStagedRestore(ctx, uc); err != nil {
		return nil, err
	}
	return CancelStagedRestore204Response{}, nil
}

func backupJSON(b service.Backup) Backup {
	out := Backup{
		Id:        b.ID,
		State:     b.State,
		Trigger:   b.Origin,
		FileName:  b.FileName,
		CreatedAt: time.Unix(0, b.CreatedAtNS).UTC(),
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
	}
	if out.Warnings == nil {
		out.Warnings = []string{}
	}
	for _, c := range plan.SealedCasualties {
		out.SealedCasualties = append(out.SealedCasualties, SealedCasualty{Kind: c.Kind, Name: c.Name})
	}
	return out
}

// --- scrobbling credentials ----------------------------------------------------

func (s *Server) GetScrobblingConfig(ctx context.Context, _ GetScrobblingConfigRequestObject) (GetScrobblingConfigResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	return GetScrobblingConfig200JSONResponse(scrobblingConfigJSON(s.svc.Integrations.LastfmConfigGet(ctx))), nil
}

func (s *Server) PutScrobblingConfig(ctx context.Context, req PutScrobblingConfigRequestObject) (PutScrobblingConfigResponseObject, error) {
	uc := userCtx(ctx)
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody()
	}
	cfg, err := s.svc.Integrations.LastfmConfigPut(ctx, uc, req.Body.LastfmApiKey, req.Body.LastfmSecret)
	if err != nil {
		return nil, err
	}
	return PutScrobblingConfig200JSONResponse(scrobblingConfigJSON(cfg)), nil
}

func scrobblingConfigJSON(cfg service.LastfmServerConfig) ScrobblingAdminConfig {
	out := ScrobblingAdminConfig{
		LastfmConfigured: cfg.Configured,
		LastfmSource:     cfg.Source,
		LastfmSecretSet:  cfg.SecretSet,
	}
	if cfg.Configured {
		out.LastfmApiKey = new(cfg.APIKey)
	}
	return out
}
