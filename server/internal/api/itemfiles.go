package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/colespringer/waxdeck/server/internal/service"
)

func (s *Server) GetItemFiles(ctx context.Context, req GetItemFilesRequestObject) (GetItemFilesResponseObject, error) {
	uc := userCtx(ctx)
	files, err := s.svc.Reads.ItemFiles(ctx, uc, req.Pid)
	if err != nil {
		return nil, err
	}
	out := ItemFiles{Files: make([]ItemFile, 0, len(files))}
	for _, f := range files {
		out.Files = append(out.Files, itemFileJSON(f))
	}
	return GetItemFiles200JSONResponse(out), nil
}

// itemFileJSON maps one of an item's files, leaving out each fact the
// catalog could not read.
func itemFileJSON(f service.ItemFileDTO) ItemFile {
	row := ItemFile{FilePid: service.FileAPIPID(f.FilePID), Role: f.Role, Name: f.Name}
	if f.SizeBytes > 0 {
		row.SizeBytes = new(f.SizeBytes)
	}
	if f.Path != "" {
		row.Path = new(f.Path)
	}
	if f.Codec != "" {
		row.Codec = new(f.Codec)
	}
	if f.Container != "" {
		row.Container = new(f.Container)
	}
	if f.Bitrate > 0 {
		row.Bitrate = new(f.Bitrate)
	}
	if f.SampleRate > 0 {
		row.SampleRate = new(f.SampleRate)
	}
	if f.BitDepth > 0 {
		row.BitDepth = new(f.BitDepth)
	}
	if f.DurationMS > 0 {
		row.DurationMs = new(f.DurationMS)
	}
	if f.LibraryPID != "" {
		row.LibraryPid = new(f.LibraryPID)
	}
	if f.Reason != "" {
		row.Reason = new(f.Reason)
	}
	if f.Part > 0 {
		row.Part = new(f.Part)
	}
	if f.Disc > 0 {
		row.Disc = new(f.Disc)
	}
	return row
}

func (s *Server) DeleteItemFiles(ctx context.Context, req DeleteItemFilesRequestObject) (DeleteItemFilesResponseObject, error) {
	uc := userCtx(ctx)
	if req.Body == nil {
		return nil, errNoBody()
	}
	mode := ""
	if req.Body.Mode != nil {
		mode = string(*req.Body.Mode)
	}
	filePIDs, bad := bareFilePIDs(req.Body.FilePids)
	if bad != "" {
		return nil, refuse(http.StatusBadRequest, "invalid-request", "bad file pid "+bad)
	}
	res, err := s.svc.Tools.DeleteItemFiles(ctx, uc, req.Pid, filePIDs, mode, derefBool(req.Body.DryRun))
	if err != nil {
		if service.KindOf(err) == service.KindInvalid && errors.Is(err, service.ErrCueRipPart) {
			return nil, refuseParams(http.StatusBadRequest, "invalid-request", serviceMessage(err), cueRipParams(err))
		}
		return nil, err
	}
	return DeleteItemFiles200JSONResponse(deleteResultJSON(res)), nil
}

// cueRipParams are a partial cue rip delete's refusal params: the reason,
// and every track of the rip when the refusal names them.
func cueRipParams(err error) map[string]string {
	params := map[string]string{"reason": "cue-rip"}
	var rip *service.CueRipTracks
	if errors.As(err, &rip) && len(rip.Tracks) > 0 {
		params["tracks"] = strings.Join(rip.Tracks, ",")
	}
	return params
}

// bareFilePIDs reads the file pids a request names into the catalog's
// form, answering the first that is not one.
func bareFilePIDs(pids []string) ([]string, string) {
	out := make([]string, 0, len(pids))
	for _, p := range pids {
		bare, ok := service.ParseFilePID(p)
		if !ok {
			return nil, p
		}
		out = append(out, bare)
	}
	return out, ""
}
