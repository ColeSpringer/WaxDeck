package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/colespringer/waxdeck/server/internal/service"
)

// Library health handlers: the summary, the issues worklist, sweeps,
// bulk fixes, duplicates, and quality upgrades.

func (s *Server) GetLibraryHealth(ctx context.Context, _ GetLibraryHealthRequestObject) (GetLibraryHealthResponseObject, error) {
	uc := userCtx(ctx)
	sum, err := s.svc.Health.SummaryFor(ctx, uc)
	if err != nil {
		return nil, err
	}
	out := HealthSummary{
		Score:          sum.Score,
		TotalItems:     sum.TotalItems,
		EvaluatedItems: sum.EvaluatedItems,
		WarmingUp:      sum.WarmingUp,
		Sweeping:       new(sum.Sweeping),
		SweepFailed:    sum.SweepFailed,
		Rules:          make([]HealthRuleCount, 0, len(sum.Rules)),
	}
	if !sum.SweptAt.IsZero() {
		out.SweptAt = new(sum.SweptAt)
	}
	for _, r := range sum.Rules {
		rc := HealthRuleCount{Rule: r.Rule, Failing: r.Failing, Fixable: r.Fixable, Fixing: r.Fixing}
		if r.Label != "" {
			rc.Label = new(r.Label)
		}
		if r.FixBlocked != "" {
			rc.FixBlocked = new(HealthRuleCountFixBlocked(r.FixBlocked))
		}
		out.Rules = append(out.Rules, rc)
	}
	return GetLibraryHealth200JSONResponse(out), nil
}

func (s *Server) ListHealthIssues(ctx context.Context, req ListHealthIssuesRequestObject) (ListHealthIssuesResponseObject, error) {
	uc := userCtx(ctx)
	limit, err := pageLimit(req.Params.Limit, 100, 500)
	if err != nil {
		return nil, err
	}
	items, next, err := s.svc.Health.ListHealthIssuesFor(ctx, uc, deref(req.Params.Rule), deref(req.Params.Cursor), limit)
	if err != nil {
		return nil, err
	}
	page := HealthIssuePage{Items: make([]HealthIssue, 0, len(items))}
	for _, it := range items {
		hi := HealthIssue{
			Pid:       it.PID,
			MediaType: MediaType(it.MediaType),
			Title:     it.Title,
			Rules:     it.Rules,
		}
		if hi.Rules == nil {
			hi.Rules = []string{}
		}
		if it.Artist != "" {
			hi.Artist = new(it.Artist)
		}
		if d := it.Duration; d != nil {
			hi.Detail = &HealthIssueDetail{HeaderMs: new(d.HeaderMS), DecodedMs: new(d.DecodedMS), PartIndex: d.PartIndex}
			if d.WholeFile {
				hi.Detail.WholeFile = new(true)
			}
		}
		page.Items = append(page.Items, hi)
	}
	if next != "" {
		page.NextCursor = new(next)
	}
	return ListHealthIssues200JSONResponse(page), nil
}

func (s *Server) SweepLibraryHealth(ctx context.Context, _ SweepLibraryHealthRequestObject) (SweepLibraryHealthResponseObject, error) {
	uc := userCtx(ctx)
	if err := s.svc.Health.QueueHealthSweep(ctx, uc); err != nil {
		return nil, err
	}
	return SweepLibraryHealth202Response{}, nil
}

func (s *Server) FixHealthIssues(ctx context.Context, req FixHealthIssuesRequestObject) (FixHealthIssuesResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	var pids []string
	if req.Body.ItemPids != nil {
		pids = *req.Body.ItemPids
	}
	start, err := s.svc.Health.StartHealthFix(ctx, uc, req.Body.Rule, pids)
	if err != nil {
		return nil, err
	}
	out := HealthFixResult{Queued: start.Queued}
	if start.JobPID != "" {
		out.JobPid = new(start.JobPID)
	}
	if start.TaskID != "" {
		out.TaskId = new(start.TaskID)
	}
	return FixHealthIssues202JSONResponse(out), nil
}

func (s *Server) ListDuplicates(ctx context.Context, _ ListDuplicatesRequestObject) (ListDuplicatesResponseObject, error) {
	uc := userCtx(ctx)
	groups, err := s.svc.Health.ListDuplicateGroups(ctx, uc)
	if err != nil {
		return nil, err
	}
	out := DuplicateGroups{Groups: make([]DuplicateGroup, 0, len(groups))}
	for _, g := range groups {
		dg := DuplicateGroup{
			EntityType: g.EntityType,
			Reason:     DuplicateGroupReason(g.Reason),
			Survivor:   DuplicateEntity{Pid: g.Survivor.PID, Name: g.Survivor.Name, TrackCount: g.Survivor.TrackCount},
			Losers:     make([]DuplicateEntity, 0, len(g.Losers)),
		}
		for _, m := range g.Losers {
			dg.Losers = append(dg.Losers, DuplicateEntity{Pid: m.PID, Name: m.Name, TrackCount: m.TrackCount})
		}
		out.Groups = append(out.Groups, dg)
	}
	return ListDuplicates200JSONResponse(out), nil
}

func (s *Server) MergeDuplicates(ctx context.Context, req MergeDuplicatesRequestObject) (MergeDuplicatesResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	if !req.Body.EntityType.Valid() {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "unknown entity type")
	}
	res, err := s.svc.Health.MergeDuplicates(ctx, uc, string(req.Body.EntityType), req.Body.SurvivorPid, req.Body.LoserPids)
	if err != nil {
		return nil, err
	}
	return MergeDuplicates200JSONResponse(MergeResult{Merged: res.Merged, ChildrenMoved: res.ChildrenMoved, Folds: res.Folds}), nil
}

func (s *Server) ListUpgrades(ctx context.Context, _ ListUpgradesRequestObject) (ListUpgradesResponseObject, error) {
	uc := userCtx(ctx)
	groups, err := s.svc.Health.ListUpgradeGroups(ctx, uc)
	if err != nil {
		return nil, err
	}
	out := UpgradeGroups{Groups: make([]UpgradeGroup, 0, len(groups))}
	for _, g := range groups {
		ug := UpgradeGroup{Members: make([]UpgradeMember, 0, len(g.Members))}
		for _, m := range g.Members {
			um := UpgradeMember{
				ItemPid:  m.ItemPID,
				FilePid:  service.FileAPIPID(m.FilePID),
				Title:    m.Title,
				Codec:    m.Codec,
				Lossless: m.Lossless,
				Best:     m.Best,
			}
			if m.Path != "" {
				um.Path = new(m.Path)
			}
			if m.Artist != "" {
				um.Artist = new(m.Artist)
			}
			if m.Bitrate > 0 {
				um.Bitrate = new(m.Bitrate)
			}
			if m.SampleRate > 0 {
				um.SampleRate = new(m.SampleRate)
			}
			if m.BitDepth > 0 {
				um.BitDepth = new(m.BitDepth)
			}
			ug.Members = append(ug.Members, um)
		}
		out.Groups = append(out.Groups, ug)
	}
	return ListUpgrades200JSONResponse(out), nil
}

func (s *Server) ResolveUpgrade(ctx context.Context, req ResolveUpgradeRequestObject) (ResolveUpgradeResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	body := service.UpgradeResolveDTO{KeepItemPID: req.Body.KeepItemPid}
	if req.Body.RemoveItemPids != nil {
		body.RemoveItemPIDs = *req.Body.RemoveItemPids
	}
	if req.Body.KeepFilePid != nil {
		keep, bad := bareFilePIDs([]string{*req.Body.KeepFilePid})
		if bad != "" {
			return nil, refuse(http.StatusBadRequest, "invalid-request", "bad file pid "+bad)
		}
		body.KeepFilePID = keep[0]
	}
	if req.Body.RemoveFilePids != nil {
		remove, bad := bareFilePIDs(*req.Body.RemoveFilePids)
		if bad != "" {
			return nil, refuse(http.StatusBadRequest, "invalid-request", "bad file pid "+bad)
		}
		body.RemoveFilePIDs = remove
	}
	trashed, err := s.svc.Health.ResolveUpgrade(ctx, uc, body)
	if err != nil {
		if service.KindOf(err) == service.KindInvalid && errors.Is(err, service.ErrCueRipPart) {
			return nil, refuseParams(http.StatusBadRequest, "invalid-request", serviceMessage(err), map[string]string{"reason": "cue-rip"})
		}
		return nil, err
	}
	return ResolveUpgrade200JSONResponse(UpgradeResolveResult{Trashed: trashed}), nil
}
