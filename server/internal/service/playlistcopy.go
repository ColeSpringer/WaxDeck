package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// A playlist made with the download of a list: kept in sync with it, which
// is an ordinary binding made in the same breath, or a one-time copy. A
// copy keeps a binding of its own kind while it fills, naming the download
// it fills from, whose rows are the list's entries in the source's order.
// Each track joins as it lands, whatever order reviews resolve in, and the
// binding goes once the download is over and nothing of it still waits.
// Only its filling ever reads that binding: to everything else the
// playlist is unbound.

const (
	// acquiredPlaylistInterval is how often, in hours, a playlist made with
	// a download syncs.
	acquiredPlaylistInterval = 6

	// playlistCopyBackstop is how long a copy goes without a look at it when
	// nothing it waits for has said anything.
	playlistCopyBackstop = time.Hour
)

// PlaylistCopyRequest asks for a playlist made with a download: its name,
// blank for the source's title, and whether it is kept in sync.
type PlaylistCopyRequest struct {
	Name string
	Sync bool
}

// StartPlaylistAcquisition is Ingest.StartAcquisition for a music playlist
// that also makes a playlist of uc's own from it. Everything that can
// refuse does before the playlist is made, and a failure after takes it
// back.
func (l *Playlists) StartPlaylistAcquisition(ctx context.Context, uc *UserCtx, rawURL string, playlist bool, mediaType, libraryPID, format string, identify, acceptBest *bool, as PlaylistCopyRequest) (ToolTaskDTO, error) {
	order, err := l.Ingest.checkAcquisition(ctx, uc, rawURL, playlist, mediaType, libraryPID, format, identify, acceptBest)
	if err != nil {
		return ToolTaskDTO{}, err
	}
	if isBookMedia(mediaType) {
		return ToolTaskDTO{}, errInvalid("only music makes a playlist")
	}
	if order.target.Shape != syncsource.ShapePlaylist {
		return ToolTaskDTO{}, errInvalid("the link names no playlist to make one from")
	}
	name, err := copiedPlaylistName(as.Name, order.target.Title)
	if err != nil {
		return ToolTaskDTO{}, err
	}
	bind := l.copyBinding
	if as.Sync {
		bind = l.syncBinding
	}
	row, err := bind(ctx, order)
	if err != nil {
		return ToolTaskDTO{}, err
	}

	pid, err := l.createStaticWith(ctx, name, "", model.PID(uc.CatalogPID), model.VisibilityPrivate, nil)
	if err != nil {
		return ToolTaskDTO{}, err
	}
	task, pl, err := l.queueWithPlaylist(ctx, uc, order, pid, row, !as.Sync)
	// Taken back, or seen through, whether or not the client still waits.
	ctx = context.WithoutCancel(ctx)
	if err != nil {
		if rerr := l.removePlaylist(ctx, &model.Playlist{PID: pid}); rerr != nil {
			l.log.Warn("taking back a playlist whose download did not start", "playlist", pid, "err", rerr)
		}
		return ToolTaskDTO{}, err
	}
	if as.Sync {
		// The download is under way and the client waits for its answer: a
		// picture slow to come is the first run's to get.
		bounded, cancel := context.WithTimeout(ctx, l.Ingest.probeBudget()/2)
		l.bindingStored(bounded, uc, pl, row)
		cancel()
	}
	l.emitPlaylistEvent(ctx, uc, false, string(pid))
	return task, nil
}

// queueWithPlaylist binds the playlist pid as row and queues the download,
// which names it. The binding stands before the download can run.
func (l *Playlists) queueWithPlaylist(ctx context.Context, uc *UserCtx, order acquisitionOrder, pid model.PID, row wdb.PlaylistSourceRow, copies bool) (ToolTaskDTO, *model.Playlist, error) {
	pl, err := l.lib.Playlists().Get(ctx, pid)
	if err != nil {
		return ToolTaskDTO{}, nil, classify(err)
	}
	order.params.PlaylistPID, order.params.CopiesList = apiPID(PrefixPlaylist, pid), copies
	t := order.task(uc)
	if copies {
		row.CopyTaskID = t.ID
	}
	if err := l.storeBinding(ctx, pid, &row, l.db.ReplacePlaylistSource); err != nil {
		return ToolTaskDTO{}, nil, err
	}
	l.passSourcePoint("bound")
	task, err := l.Tools.queueToolTask(ctx, t)
	return task, pl, err
}

// copiedPlaylistName is the name of a playlist made with a download: the
// one given, else the source's title, cut to what a name may hold.
func copiedPlaylistName(given, title string) (string, error) {
	if name := strings.TrimSpace(given); name != "" {
		return name, checkPlaylistName(name)
	}
	name := strings.TrimSpace(title)
	if r := []rune(name); len(r) > maxPlaylistName {
		name = strings.TrimSpace(string(r[:maxPlaylistName]))
	}
	if name == "" {
		return "", errInvalid("the source gives the playlist no title; name it")
	}
	return name, nil
}

// copyBinding is the binding a one-time copy of the order's list fills by.
func (l *Playlists) copyBinding(_ context.Context, order acquisitionOrder) (wdb.PlaylistSourceRow, error) {
	provider, _, _, err := l.Ingest.acquireOwner(order.params.URL, order.params.Playlist)
	if err != nil {
		return wdb.PlaylistSourceRow{}, err
	}
	return wdb.PlaylistSourceRow{
		Source:      string(provider.SourceType()),
		URL:         order.params.URL,
		Title:       order.target.Title,
		Mode:        playlistSyncModeAppend,
		CreatedAtNS: time.Now().UnixNano(),
	}, nil
}

// syncBinding is the binding that keeps a playlist in sync with the
// order's list, as a bind of its link makes it: a mirror, whose downloads
// follow the order's choices.
func (l *Playlists) syncBinding(ctx context.Context, order acquisitionOrder) (wdb.PlaylistSourceRow, error) {
	tooLong := func(count int) error {
		if count <= playlistSyncMaxEntries {
			return nil
		}
		return &Error{Kind: KindInvalid, Params: map[string]string{"reason": reasonListTooLong},
			Msg: fmt.Sprintf("the source states more than %d videos, too many to keep in sync; make a one-time copy", playlistSyncMaxEntries)}
	}
	if err := tooLong(order.target.Count); err != nil {
		return wdb.PlaylistSourceRow{}, err
	}
	// Bounded as the link's check was: a client that gave up on both would
	// ask again, and have the playlist twice.
	ctx, cancel := context.WithTimeout(ctx, l.Ingest.probeBudget())
	defer cancel()
	row, count, err := l.buildPlaylistSourceRow(ctx, PlaylistSourceUpdateDTO{
		URL: order.params.URL, Mode: playlistSyncModeMirror, IntervalHours: acquiredPlaylistInterval,
	}, true)
	if err == nil {
		err = tooLong(count)
	}
	if err != nil {
		return wdb.PlaylistSourceRow{}, err
	}
	row.DownloadOpts = marshalJSON(syncDownloadOpts{
		LibraryPID: order.params.LibraryPID,
		Format:     order.params.Format,
		Identify:   !order.params.IdentifyDeclined,
		AcceptBest: order.params.AcceptBest,
	})
	return row, nil
}

// syncDownloadOpts are the choices a synced playlist's downloads follow in
// place of its owner's defaults, as they were made when the playlist was.
type syncDownloadOpts struct {
	LibraryPID string `json:"library,omitempty"`
	Format     string `json:"format,omitempty"`
	Identify   bool   `json:"identify"`
	AcceptBest bool   `json:"acceptBest"`
}

// syncDownloadParams are the params a sync's downloads run under: the
// binding's choices, else the owner's defaults. A library that takes the
// owner's uploads no more gives way to the default routing: the sync sheet
// has no control to mend it with.
func (l *Playlists) syncDownloadParams(ctx context.Context, owner *UserCtx, pl *model.Playlist, b wdb.PlaylistSourceRow) (toolTaskParams, error) {
	p := toolTaskParams{MediaType: "music"}
	if b.DownloadOpts == "" {
		p.IdentifyDeclined = !l.Ingest.resolveIdentify(ctx, owner.ID, nil)
		p.AcceptBest = l.Ingest.resolveAcceptBest(ctx, owner.ID, nil)
		return p, nil
	}
	var opts syncDownloadOpts
	if err := json.Unmarshal([]byte(b.DownloadOpts), &opts); err != nil {
		return p, &Error{Kind: KindInternal, Err: err}
	}
	p.LibraryPID, p.Format, p.IdentifyDeclined, p.AcceptBest = opts.LibraryPID, opts.Format, !opts.Identify, opts.AcceptBest
	if err := l.Ingest.validateUploadTargetLibrary(ctx, owner, p.LibraryPID); err != nil {
		switch KindOf(err) {
		case KindNotFound, KindForbidden, KindReadOnly:
		default:
			return p, err
		}
		l.log.Info("a synced playlist's library takes its downloads no more; routing them by default",
			"playlist", pl.PID, "library", p.LibraryPID, "err", err)
		p.LibraryPID = ""
	}
	return p, nil
}

// recordDownloadEntries records the entries a download's run brings the
// playlist made with it, unless it was unbound or bound elsewhere since,
// and has a copy take what is held already.
func (l *Playlists) recordDownloadEntries(ctx context.Context, t *wdb.ToolTask, p toolTaskParams, sourceKind string, entries []wdb.PlaylistSourceEntry) error {
	_, bare, _ := parseAPIPID(p.PlaylistPID)
	copyTask := ""
	if p.CopiesList {
		copyTask = t.ID
	}
	bound, err := l.db.RecordPlaylistSourceEntries(ctx, string(bare), copyTask, sourceKind, p.URL, entries, time.Now().UnixNano())
	if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	if bound && p.CopiesList {
		l.markDue(ctx, string(bare), t.ID)
		l.wakeCopies()
	}
	return nil
}

// downloadEnded tells the playlist made with a download that it is over,
// however it ended: its binding is due, so what was held joins now and a
// copy with nothing left to wait for ends. A sync whose download the person
// canceled downloads nothing of its own before its next scheduled run.
func (l *Playlists) downloadEnded(ctx context.Context, t *wdb.ToolTask) {
	p := taskParamsOf(t)
	if p.PlaylistPID == "" {
		return
	}
	_, bare, _ := parseAPIPID(p.PlaylistPID)
	b, err := l.db.PlaylistSourceFor(ctx, string(bare))
	if err != nil {
		if !errors.Is(err, wdb.ErrNotFound) {
			l.log.Warn("reading a finished download's playlist", "task", t.ID, "playlist", bare, "err", err)
		}
		return
	}
	switch {
	case p.CopiesList:
		if b.CopyTaskID == t.ID {
			l.markDue(ctx, b.PlaylistPID, t.ID)
			l.wakeCopies()
		}
	case b.CopyTaskID != "" || b.URL != p.URL:
		// Bound to something else since.
	case t.State == taskStateCanceled:
		l.holdDownloads(ctx, b.PlaylistPID, true)
		l.markDue(ctx, b.PlaylistPID, "")
	default:
		l.markDue(ctx, b.PlaylistPID, "")
		wake(l.syncWake)
	}
}

// syncEnded is the end of a sync task. One the person canceled holds the
// playlist's downloads and does not come back before its next scheduled
// run, but for what lands: a landing while it ran has marked the binding
// due, and that stands. A mark from before a run that never began is what
// the canceled task was queued for, and goes with it.
func (l *Playlists) syncEnded(ctx context.Context, t *wdb.ToolTask) {
	if t.State != taskStateCanceled {
		return
	}
	_, bare, _ := parseAPIPID(taskParamsOf(t).PlaylistPID)
	began := t.LeaseUntilNS != 0
	l.holdDownloads(ctx, string(bare), began)
}

func (l *Playlists) holdDownloads(ctx context.Context, playlistPID string, keepDue bool) {
	if err := l.db.HoldPlaylistDownloads(ctx, playlistPID, time.Now().UnixNano(), keepDue); err != nil {
		l.log.Warn("holding a synced playlist's downloads", "playlist", playlistPID, "err", err)
	}
}

func (l *Playlists) markDue(ctx context.Context, playlistPID, copyTaskID string) {
	if err := l.db.MarkPlaylistSourceDue(context.WithoutCancel(ctx), playlistPID, copyTaskID); err != nil {
		l.log.Warn("marking a playlist source due", "playlist", playlistPID, "err", err)
	}
}

// wakeWaiting makes due the playlists that wait for what uploads were
// downloaded for, now that they are settled, and has the copies among them
// fill at once. copiesOnly leaves the synced ones to their schedule.
func (l *Playlists) wakeWaiting(ctx context.Context, uploads []string, copiesOnly bool) {
	due := false
	for _, id := range uploads {
		copies, err := l.db.MarkPlaylistSourcesDueFor(ctx, id, copiesOnly)
		if err != nil {
			l.log.Warn("re-arming playlist sources after a settle", "upload", id, "err", err)
		}
		due = due || copies
	}
	if due {
		l.wakeCopies()
	}
}

func (l *Playlists) wakeCopies() { wake(l.copyWake) }

// wake tells c's reader something is due, once however often it is told.
func wake(c chan<- struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// CopyWakeups is told when a one-time copy is due to fill, for the worker
// that calls FillDuePlaylistCopies.
func (l *Playlists) CopyWakeups() <-chan struct{} { return l.copyWake }

// SyncWakeups is told when the download a synced playlist was made with has
// ended, for the worker that calls SyncDuePlaylistSources: its first sync
// follows at once rather than at the next tick.
func (l *Playlists) SyncWakeups() <-chan struct{} { return l.syncWake }

// FillDuePlaylistCopies puts into each one-time copy that is due what
// landed for it since, and ends those with nothing left to wait for. One
// that could not be filled, or met an edit made meanwhile, stays due for
// the next tick. Called by the playlist-sync worker alone, so no copy fills
// beside itself.
func (l *Playlists) FillDuePlaylistCopies(ctx context.Context) {
	if l.library.Maintenance() {
		return
	}
	rows, err := l.db.DuePlaylistCopies(ctx, time.Now().Add(-playlistCopyBackstop).UnixNano())
	if err != nil {
		l.log.Warn("listing due playlist copies", "err", err)
		return
	}
	for _, b := range rows {
		if ctx.Err() != nil {
			return
		}
		again, err := l.fillPlaylistCopy(ctx, b)
		if err != nil {
			l.log.Warn("filling a playlist copy", "playlist", b.PlaylistPID, "err", err)
		}
		if again || err != nil {
			l.markDue(ctx, b.PlaylistPID, b.CopyTaskID)
		}
	}
}

// fillPlaylistCopy fills one copy; again says an edit made meanwhile stood
// in its way.
func (l *Playlists) fillPlaylistCopy(ctx context.Context, b wdb.PlaylistSourceRow) (again bool, err error) {
	// Stamped before anything is read, so whatever changes after a read
	// marks the copy due again.
	if err := l.db.RecordPlaylistSyncAttempt(ctx, b.PlaylistPID, time.Now().UnixNano()); err != nil {
		return false, err
	}
	over := false
	switch t, err := l.db.ToolTaskByID(ctx, b.CopyTaskID); {
	case errors.Is(err, wdb.ErrNotFound):
		over = true
	case err != nil:
		return false, err
	default:
		over = ToolTaskFinished(t.State)
	}
	end := func() error { return l.db.EndPlaylistCopy(ctx, b.PlaylistPID, b.CopyTaskID) }
	pl, err := l.lib.Playlists().Get(ctx, model.PID(b.PlaylistPID))
	if err != nil {
		if KindOf(classify(err)) == KindNotFound {
			return false, end()
		}
		return false, classify(err)
	}
	uc, err := l.Grants.UserCtxByID(ctx, pl.OwnerName)
	if KindOf(err) == KindNotFound {
		// Disabled: it fills once they are back, looked at by the hour.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	out, err := l.reconcilePlaylistSource(ctx, nil, uc, pl, b, false)
	if err != nil || out.conflicted {
		return out.conflicted, err
	}
	if over && out.preview.Pending == 0 {
		return false, end()
	}
	return false, nil
}

// placeCopied puts each item of add into members at its place among the
// copy's entries, which are in the source's order: after the nearest
// earlier one that is a member, else before the nearest later one, else at
// the end. Members keep the order their owner gave them.
func placeCopied(members []model.PID, entries []syncedSourceEntry, add []model.PID) []model.PID {
	target := slices.Clone(members)
	for _, pid := range add {
		i := slices.IndexFunc(entries, func(e syncedSourceEntry) bool { return e.pid == pid })
		at := len(target)
		if j := lastMember(target, entries[:i]); j >= 0 {
			at = j + 1
		} else if j := firstMember(target, entries[i+1:]); j >= 0 {
			at = j
		}
		target = slices.Insert(target, at, pid)
	}
	return target
}

// lastMember is where in members the last of entries that is one sits, -1
// for none; firstMember is where the first does.
func lastMember(members []model.PID, entries []syncedSourceEntry) int {
	for _, e := range slices.Backward(entries) {
		if j := memberIndex(members, e); j >= 0 {
			return j
		}
	}
	return -1
}

func firstMember(members []model.PID, entries []syncedSourceEntry) int {
	for _, e := range entries {
		if j := memberIndex(members, e); j >= 0 {
			return j
		}
	}
	return -1
}

func memberIndex(members []model.PID, e syncedSourceEntry) int {
	if e.pid == "" {
		return -1
	}
	return slices.Index(members, e.pid)
}
