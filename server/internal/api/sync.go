package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/colespringer/waxdeck/server/internal/auth"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// --- delta sync --------------------------------------------------------------

func (s *Server) SyncCatalog(ctx context.Context, req SyncCatalogRequestObject) (SyncCatalogResponseObject, error) {
	uc := userCtx(ctx)
	limit, err := pageLimit(req.Params.Limit, 500, 1000)
	if err != nil {
		return nil, err
	}
	if req.Params.Since != nil && req.Params.Cursor != nil {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "since and cursor are mutually exclusive")
	}

	if req.Params.Since != nil {
		delta, err := s.svc.SyncCatalogDelta(ctx, uc, *req.Params.Since, limit)
		if err != nil {
			return nil, err
		}
		out := CatalogSyncPage{
			Entries:   s.catalogEntriesJSON(delta.Entries),
			NextSince: delta.NextSince,
		}
		if delta.More {
			out.More = new(true)
		}
		return SyncCatalog200JSONResponse(out), nil
	}

	cursor := deref(req.Params.Cursor)
	page, err := s.svc.SyncCatalogSnapshot(ctx, uc, cursor, limit)
	if err != nil {
		return nil, err
	}
	out := CatalogSyncPage{
		Entries:   s.catalogEntriesJSON(page.Entries),
		NextSince: page.NextSince,
	}
	if page.NextCursor != "" {
		out.NextCursor = new(page.NextCursor)
	}
	return SyncCatalog200JSONResponse(out), nil
}

func (s *Server) SyncCatalogRemoved(ctx context.Context, req SyncCatalogRemovedRequestObject) (SyncCatalogRemovedResponseObject, error) {
	var asked []string
	if req.Body != nil {
		asked = req.Body.Pids
	}
	pids, err := s.svc.RemovedItems(ctx, asked)
	if err != nil {
		return nil, err
	}
	return SyncCatalogRemoved200JSONResponse(RemovedItemList{Pids: pids}), nil
}

func (s *Server) catalogEntriesJSON(entries []service.CatalogSyncEntry) []CatalogSyncEntry {
	out := make([]CatalogSyncEntry, 0, len(entries))
	for _, e := range entries {
		je := CatalogSyncEntry{Op: e.Op, Pid: e.PID}
		if e.Reason != "" {
			reason := e.Reason
			je.Reason = &reason
		}
		if e.Item != nil {
			item := summaryJSON(*e.Item)
			je.Item = &item
		}
		if e.Episode != nil {
			ep := episodeSummaryJSON(*e.Episode)
			je.Episode = &ep
		}
		if e.Show != nil {
			show := s.showJSON(*e.Show)
			je.Show = &show
		}
		out = append(out, je)
	}
	return out
}

func (s *Server) SyncServer(ctx context.Context, req SyncServerRequestObject) (SyncServerResponseObject, error) {
	uc := userCtx(ctx)
	limit, err := pageLimit(req.Params.Limit, 500, 1000)
	if err != nil {
		return nil, err
	}

	if req.Params.Since == nil {
		cursor, err := s.svc.MintServerCursor(ctx)
		if err != nil {
			return nil, err
		}
		return SyncServer200JSONResponse(ServerSyncPage{
			Events: []ServerSyncEvent{}, NextSince: cursor, UserId: uc.ID,
		}), nil
	}

	delta, err := s.svc.SyncServerDelta(ctx, uc, *req.Params.Since, limit)
	if err != nil {
		return nil, err
	}
	out := ServerSyncPage{
		Events:    make([]ServerSyncEvent, 0, len(delta.Events)),
		NextSince: delta.NextSince,
		UserId:    uc.ID,
	}
	if delta.More {
		out.More = new(true)
	}
	for _, e := range delta.Events {
		je := ServerSyncEvent{Kind: e.Kind}
		if e.PID != "" {
			je.Pid = new(e.PID)
		}
		if e.PlayState != nil {
			st := playStateJSON(*e.PlayState)
			je.PlayState = &st
		}
		if e.Prefs != nil {
			p := prefsJSON(*e.Prefs)
			je.Prefs = &p
		}
		if e.Subscription != nil {
			sub := s.subscriptionJSON(*e.Subscription)
			je.Subscription = &sub
		}
		if e.BookSettings != nil {
			bs := bookSettingsJSON(*e.BookSettings)
			je.BookSettings = &bs
		}
		if e.Bookmarks != nil {
			marks := make([]Bookmark, 0, len(e.Bookmarks))
			for _, m := range e.Bookmarks {
				marks = append(marks, bookmarkJSON(m))
			}
			je.Bookmarks = &marks
		}
		if e.Playlist != nil {
			pl := playlistJSON(*e.Playlist)
			je.Playlist = &pl
		}
		out.Events = append(out.Events, je)
	}
	return SyncServer200JSONResponse(out), nil
}

// --- batch play states -------------------------------------------------------

func (s *Server) ListPlayStates(ctx context.Context, req ListPlayStatesRequestObject) (ListPlayStatesResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody()
	}
	if len(req.Body.Pids) == 0 {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "pids must not be empty")
	}
	if len(req.Body.Pids) > 500 {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "at most 500 pids per request")
	}
	uc := userCtx(ctx)
	states, err := s.svc.PlayStates(ctx, uc, req.Body.Pids)
	if err != nil {
		return nil, err
	}
	out := PlayStateList{States: make([]PlayState, 0, len(states))}
	for _, st := range states {
		out.States = append(out.States, playStateJSON(st))
	}
	return ListPlayStates200JSONResponse(out), nil
}

// --- download info -----------------------------------------------------------

// downloadURLLife is how long a download's URL opens. Under a limit one file
// can take hours, and a connection lost on the way goes on from where it
// stopped only while its URL still opens. Every fetch asks whether the session
// and the permission behind it still hold, whatever this says.
const downloadURLLife = 24 * time.Hour

func (s *Server) GetDownloadInfo(ctx context.Context, req GetDownloadInfoRequestObject) (GetDownloadInfoResponseObject, error) {
	uc := userCtx(ctx)
	p, _ := principalFromContext(ctx)
	if s.media == nil {
		return nil, errStreamingUnavailable
	}
	res, err := s.svc.Playback.DownloadInfo(ctx, uc, req.Pid)
	if err != nil {
		if errors.Is(err, service.ErrEpisodeNotFetched) {
			return nil, refuse(http.StatusNotFound, "not-found", "the episode's audio is not on this server; fetch it before downloading")
		}
		return nil, err
	}
	token, exp := s.media.MintFor(auth.MediaClaims{
		User: uc.ID, Cred: sessionCred(p), Purpose: auth.PurposeDownload, PID: req.Pid,
	}, downloadURLLife)
	rate := ""
	if kbps := req.Params.MaxKbps; kbps != nil && *kbps > 0 {
		rate = "&" + deviceRateKey + "=" + strconv.Itoa(*kbps)
	}
	out := DownloadInfo{Pid: req.Pid, ExpiresAt: exp, Files: make([]DownloadFile, 0, len(res.Files))}
	for _, f := range res.Files {
		df := DownloadFile{
			Url: "/media/download?pid=" + url.QueryEscape(req.Pid) +
				"&mt=" + url.QueryEscape(token) +
				"&f=" + url.QueryEscape(f.FilePID) +
				"&id=" + url.QueryEscape(f.ETag) + rate,
			MimeType:    f.MimeType,
			SizeBytes:   f.Size,
			FileName:    f.FileName,
			EssenceHash: f.EssenceHash,
			Etag:        f.ETag,
		}
		// Omitted rather than reported as zero: a client sequencing a
		// downloaded book's parts has to tell "this part is 40 minutes"
		// from "nobody knows how long this part is", and a zero would
		// place every later part at the same offset.
		if f.DurationMS > 0 {
			df.DurationMs = new(f.DurationMS)
		}
		out.Files = append(out.Files, df)
	}
	if res.HasSpan {
		out.SpanStartMs = new(res.SpanStartMS)
		out.SpanEndMs = new(res.SpanEndMS)
	}
	return GetDownloadInfo200JSONResponse(out), nil
}

// --- app passwords -----------------------------------------------------------

func (s *Server) ListAppPasswords(ctx context.Context, _ ListAppPasswordsRequestObject) (ListAppPasswordsResponseObject, error) {
	uc := userCtx(ctx)
	rows, err := s.svc.Identity.AppPasswords(ctx, uc)
	if err != nil {
		return nil, err
	}
	out := AppPasswordList{AppPasswords: make([]AppPassword, 0, len(rows))}
	for _, ap := range rows {
		out.AppPasswords = append(out.AppPasswords, appPasswordJSON(ap))
	}
	return ListAppPasswords200JSONResponse(out), nil
}

func (s *Server) CreateAppPassword(ctx context.Context, req CreateAppPasswordRequestObject) (CreateAppPasswordResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody()
	}
	uc := userCtx(ctx)
	created, err := s.svc.Identity.CreateAppPassword(ctx, uc, req.Body.Label)
	if err != nil {
		return nil, err
	}
	base := appPasswordJSON(created.AppPassword)
	return CreateAppPassword201JSONResponse(AppPasswordCreated{
		Id: base.Id, Label: base.Label, CreatedAt: base.CreatedAt,
		LastUsedAt: base.LastUsedAt, Secret: created.Secret,
	}), nil
}

func (s *Server) RevokeAppPassword(ctx context.Context, req RevokeAppPasswordRequestObject) (RevokeAppPasswordResponseObject, error) {
	uc := userCtx(ctx)
	if err := s.svc.Identity.RevokeAppPassword(ctx, uc, req.AppPasswordId); err != nil {
		return nil, err
	}
	return RevokeAppPassword204Response{}, nil
}

func appPasswordJSON(ap service.AppPassword) AppPassword {
	out := AppPassword{Id: ap.ID, Label: ap.Label, CreatedAt: ap.CreatedAt}
	if !ap.LastUsedAt.IsZero() {
		out.LastUsedAt = &ap.LastUsedAt
	}
	return out
}
