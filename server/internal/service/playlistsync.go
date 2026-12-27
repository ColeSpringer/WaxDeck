package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	waxbin "github.com/colespringer/waxbin"
	waxart "github.com/colespringer/waxbin/art"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// Synced external playlists: a manual playlist bound to an external
// source, reconciled on a schedule and on demand. A live source (a
// YouTube playlist) is re-enumerated in full order and new entries are
// downloaded through the normal acquisition path, joining the playlist
// once their review entries resolve into items - eventual consistency
// by design. A matched source (a streaming export) stores its parsed
// portable refs and re-runs the resolve ladder on demand, downloading
// nothing. The binding, its per-run health, the shared entry-to-item
// map, and the per-playlist attach/tombstone bookkeeping live in
// waxdeck.db; membership writes go through ReplacePlaylistItems so the
// optimistic guard keeps a background run from clobbering an owner's
// concurrent edit.

const (
	taskTypePlaylistSync = "playlist-sync"

	playlistSyncModeAppend      = "append"
	playlistSyncModeMirror      = "mirror"
	playlistSyncModeMirrorTrash = "mirror-trash"

	// playlistSyncDisableAfter suspends a binding's schedule after this
	// many consecutive failed runs, feedDisableAfter's parity.
	playlistSyncDisableAfter = 10

	// reasonListTooLong is a mirror refused for a list past
	// syncsource.MaxListed, an invalid-request the client words.
	reasonListTooLong = "list-too-long"

	// playlistCoverMaxBytes caps a fetched source thumbnail.
	playlistCoverMaxBytes = 8 << 20
)

// errSyncEnumerate marks a reconcile that failed before it learned
// anything: the source did not enumerate. Preview maps it to a 400 -
// it is the validate-before-save affordance and a bad URL is the
// caller's to fix - while a scheduled run keeps it transient.
var errSyncEnumerate = errors.New("enumerating the source")

// playlistSyncIntervals is the closed set of scheduled-run intervals.
var playlistSyncIntervals = map[int]bool{1: true, 3: true, 6: true, 12: true, 24: true}

// PlaylistSourceDTO is a stored binding for the API layer.
type PlaylistSourceDTO struct {
	Source              string
	URL                 string
	Title               string
	Live                bool
	Mode                string
	IntervalHours       int
	RefCount            int
	Disabled            bool
	ConsecutiveFailures int
	LastError           string
	LastAttemptNS       int64
	LastSyncedNS        int64
	HasRun              bool
	LastCounts          PlaylistSyncCounts
	// VideoCount is the count a live source states for the list, read by
	// the bind's probe and answered by the bind alone; 0 otherwise.
	VideoCount int
}

// PlaylistSyncCounts is one completed sync run's accounting.
type PlaylistSyncCounts struct {
	Added       int
	Removed     int
	Trashed     int
	Queued      int
	Unavailable int
	Missing     int
}

// PlaylistSourceUpdateDTO is a binding to store, replacing any previous
// one whole.
type PlaylistSourceUpdateDTO struct {
	URL           string
	Source        string
	Payload       string
	Refs          []PortableRefDTO
	Mode          string
	IntervalHours int
	// NamesSource is true when the body carried any of the four source
	// fields, whatever they held. It is what tells a settings-only
	// re-save apart from a bind that named its source badly: an
	// explicit empty url is the second, and has always been refused.
	NamesSource bool
}

// PlaylistSyncPreviewDTO reports what a sync would do right now.
type PlaylistSyncPreviewDTO struct {
	Entries       int
	WouldAdd      int
	WouldDownload int
	WouldRemove   int
	WouldTrash    int
	Pending       int
	Unavailable   int
	Missing       int
	Misses        []ImportMiss
}

// playlistSyncOutcome is one reconcile's result: the counts a run
// records, the preview a dry run answers, and the review entries the
// download step opened.
type playlistSyncOutcome struct {
	counts     wdb.PlaylistSyncCounts
	preview    PlaylistSyncPreviewDTO
	entryIDs   []string
	conflicted bool
	// more says the downloads stopped to let others go first, which leaves
	// the rest to a run queued behind them.
	more bool
}

// hasPlaylistSnapshotter reports whether any source provider can list
// a playlist in full order - the gate the sync endpoints and sweeper
// check before doing anything.
func (l *Playlists) hasPlaylistSnapshotter() bool {
	for _, p := range l.Ingest.sourceProviders {
		if _, ok := p.(syncsource.Snapshotter); ok {
			return true
		}
	}
	return false
}

// firstSnapshotterSourceType is the source label of the first
// snapshot-capable provider, for the paths that need a label before
// any URL has been probed.
func (l *Playlists) firstSnapshotterSourceType() string {
	for _, p := range l.Ingest.sourceProviders {
		if _, ok := p.(syncsource.Snapshotter); ok {
			return string(p.SourceType())
		}
	}
	return ""
}

// snapshotFor lists a playlist URL through whichever snapshot-
// capable provider answers for it, the way acquireList probes each
// provider against the actual URL rather than trusting registration
// order. The provider that answered is returned beside the snapshot,
// since it is the one whose Fetch the download step must use.
func (l *Playlists) snapshotFor(ctx context.Context, url string, opts syncsource.SnapshotOptions) (source.Provider, *syncsource.PlaylistSnapshot, error) {
	var firstErr error
	tried := false
	for _, p := range l.Ingest.sourceProviders {
		s, ok := p.(syncsource.Snapshotter)
		if !ok {
			continue
		}
		tried = true
		snap, err := s.PlaylistSnapshot(ctx, url, opts)
		if err != nil {
			// A provider that does not read the link has the least to say.
			if firstErr == nil || notReadable(firstErr) && !notReadable(err) {
				firstErr = err
			}
			continue
		}
		return p, snap, nil
	}
	if !tried {
		return nil, nil, &Error{Kind: KindUnsupported, Msg: "no acquisition source is running; start the server with WAXDECK_YOUTUBE=true to sync from URLs"}
	}
	return nil, nil, fmt.Errorf("%w: %w", errSyncEnumerate, firstErr)
}

// bindRefusal is the refusal of a link a bind or its preview met the source
// refusing, for every reason the classifier names: neither can queue and
// try later, so a throttled source is said as plainly as a private list.
// Nil for a failure it cannot name.
func bindRefusal(err error) error {
	if reason, _ := acquireReason(err); reason != "" {
		return sourceRefused(reason, err)
	}
	return nil
}

// unnamedBindFailure is what a bind or its preview answers for a source
// failure the classifier cannot name: no refusal of the link, so a service
// error as it stands and anything else by its classification.
func unnamedBindFailure(err error) error {
	if _, ok := errors.AsType[*Error](err); ok {
		return err
	}
	return classify(err)
}

// boundSource reads the source a playlist is synced with; wdb.ErrNotFound
// when it is with none, a one-time copy still filling included: nobody
// asked for a sync of it, so nothing that asks about one is told of it.
func (l *Playlists) boundSource(ctx context.Context, pid model.PID) (wdb.PlaylistSourceRow, error) {
	row, err := l.db.PlaylistSourceFor(ctx, string(pid))
	if err == nil && row.CopyTaskID != "" {
		return wdb.PlaylistSourceRow{}, wdb.ErrNotFound
	}
	return row, err
}

// GetPlaylistSource reads a playlist's binding. Owner only.
func (l *Playlists) GetPlaylistSource(ctx context.Context, uc *UserCtx, apiPlaylistPID string) (PlaylistSourceDTO, error) {
	pl, err := l.resolveOwnedPlaylist(ctx, uc, apiPlaylistPID)
	if err != nil {
		return PlaylistSourceDTO{}, err
	}
	row, err := l.boundSource(ctx, pl.PID)
	if errors.Is(err, wdb.ErrNotFound) {
		return PlaylistSourceDTO{}, errNotFound("the playlist has no source binding")
	}
	if err != nil {
		return PlaylistSourceDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	return playlistSourceDTO(row), nil
}

// SetPlaylistSource binds a playlist to an external source, or re-saves
// the settings on the binding already stored.
//
// A body naming a source (a url, or a source with a payload or refs)
// replaces any previous binding whole. A body naming none of those is
// the settings-only form and needs a stored binding to re-save: the
// source, refs, identity and cover are kept and only the settings
// change. Owner only; static playlists only; selecting mirror-trash
// needs the delete right.
func (l *Playlists) SetPlaylistSource(ctx context.Context, uc *UserCtx, apiPlaylistPID string, in PlaylistSourceUpdateDTO) (PlaylistSourceDTO, error) {
	pl, err := l.resolveOwnedPlaylist(ctx, uc, apiPlaylistPID)
	if err != nil {
		return PlaylistSourceDTO{}, err
	}
	if pl.Kind != model.PlaylistStatic {
		return PlaylistSourceDTO{}, errInvalid("a smart playlist's membership is its rule")
	}
	// Read before the validator and the probe, because what the body
	// means depends on whether there is a binding under it.
	prev, prevErr := l.boundSource(ctx, pl.PID)
	if prevErr != nil && !errors.Is(prevErr, wdb.ErrNotFound) {
		return PlaylistSourceDTO{}, &Error{Kind: KindInternal, Err: prevErr}
	}
	if settingsOnlyPlaylistSource(in) {
		if prevErr != nil {
			return PlaylistSourceDTO{}, errInvalid("bind a url or a source export")
		}
		return l.resavePlaylistSourceSettings(ctx, uc, pl, apiPlaylistPID, prev, in)
	}
	if err := validatePlaylistSourceSettings(in); err != nil {
		return PlaylistSourceDTO{}, err
	}
	if in.Mode == playlistSyncModeMirrorTrash && !uc.Admin && !uc.Delete {
		return PlaylistSourceDTO{}, &Error{Kind: KindForbidden, Msg: "selecting mirror-trash needs the delete right"}
	}
	row, videoCount, err := l.buildPlaylistSourceRow(ctx, in, true)
	if err != nil {
		return PlaylistSourceDTO{}, err
	}
	// A binding pointed at a different source invalidates the per-entry
	// bookkeeping: the ids name someone else's entries. So does one that
	// takes the place of a one-time copy, whose rows were the copy's.
	store := l.db.ReplacePlaylistSource
	if prevErr == nil {
		row.CreatedAtNS = prev.CreatedAtNS
		if prev.IdentityKey == row.IdentityKey && prev.Source == row.Source && row.Live {
			store = l.db.PutPlaylistSource
			row.DownloadOpts = prev.DownloadOpts
		}
	}
	if err := l.storeBinding(ctx, pl.PID, &row, store); err != nil {
		return PlaylistSourceDTO{}, err
	}
	l.bindingStored(ctx, uc, pl, row)
	dto := playlistSourceDTO(row)
	dto.VideoCount = videoCount
	return dto, nil
}

// storeBinding stores a fresh binding of a playlist through store. Its
// first scheduled run comes one interval later; the sync endpoint is the
// immediate door. Binding must not surprise with downloads - or, under
// mirror-trash, with trashed files.
func (l *Playlists) storeBinding(ctx context.Context, pid model.PID, row *wdb.PlaylistSourceRow, store func(context.Context, wdb.PlaylistSourceRow) error) error {
	now := time.Now().UnixNano()
	row.PlaylistPID, row.LastAttemptNS, row.UpdatedAtNS = string(pid), now, now
	if err := store(ctx, *row); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	return nil
}

// bindingStored records the bind of a freshly bound playlist and gives it
// its source's cover.
func (l *Playlists) bindingStored(ctx context.Context, uc *UserCtx, pl *model.Playlist, row wdb.PlaylistSourceRow) {
	l.Audit.Record(ctx, uc, "playlist.source.bind",
		AuditTarget{Kind: "playlist", PID: apiPID(PrefixPlaylist, pl.PID), Name: pl.Name},
		map[string]any{"source": row.Source, "mode": row.Mode, "live": row.Live})
	if row.CoverURL != "" {
		l.syncSourcePlaylistCover(ctx, pl, row.CoverURL)
	} else if !row.Live {
		// A matched binding has no thumbnail to keep current; a live
		// binding's leftover source cover would otherwise stand frozen
		// with nothing left to refresh it.
		l.releaseSourcePlaylistCover(ctx, pl)
	}
}

// settingsOnlyPlaylistSource reports whether an update names no source
// at all, which is the re-save form: the settings change and the stored
// binding is otherwise kept.
//
// Absence, not emptiness. A body carrying `"url": ""` named a source
// and named it badly, which is a refusal the bind path already words;
// reading it as a re-save would quietly keep the binding somebody was
// trying to replace, and answer 200 for it.
func settingsOnlyPlaylistSource(in PlaylistSourceUpdateDTO) bool {
	return !in.NamesSource
}

// validateResavedPlaylistSourceSettings checks a settings-only body
// against the binding it is being applied to. The same rules the bind
// enforces, asked of the stored row rather than of the body, since the
// body no longer says which form this is: a matched binding downloads
// nothing and so never trashes, and takes no interval; a live one needs
// one.
func validateResavedPlaylistSourceSettings(live bool, in PlaylistSourceUpdateDTO) error {
	switch in.Mode {
	case playlistSyncModeAppend, playlistSyncModeMirror:
	case playlistSyncModeMirrorTrash:
		if !live {
			return errInvalid("a matched source downloads nothing and never removes files; append or mirror only")
		}
	default:
		return errInvalid("mode must be append, mirror, or mirror-trash")
	}
	if live {
		if !playlistSyncIntervals[in.IntervalHours] {
			return errInvalid("intervalHours must be 1, 3, 6, 12, or 24")
		}
	} else if in.IntervalHours != 0 {
		return errInvalid("a matched source syncs on demand only; no interval")
	}
	return nil
}

// resavePlaylistSourceSettings stores new settings on an existing
// binding, leaving its source, refs, identity and cover alone.
//
// Deliberately not through buildPlaylistSourceRow: that one probes a
// live source over the network for its identity and cover, which is
// exactly what a mode flip should not pay for, and would have to be
// handed a matched source's export again to rebuild the row at all.
// The entry bookkeeping is kept for the same reason: the binding still
// names the same source, so the stored entry ids still name its
// entries.
//
// Two things do not survive. The failure accounting starts over, which
// is what PutPlaylistSource documents for a binding whose owner "just
// changed what the sync follows or how" - without it a suspended
// binding stays suspended, the schedule keeps skipping the row, and the
// longer interval the owner just chose never runs. The last run's
// counts do survive it: they record something that happened to this
// same source, which a settings change does not falsify.
//
// And a changed mode takes the bind's grace period, for the bind's
// reason: escalating to mirror-trash must not put files in the trash
// before the next sweeper tick. An interval that changed alone keeps
// the stamp, so a shortened interval is measured from the last real
// attempt rather than from the save.
func (l *Playlists) resavePlaylistSourceSettings(
	ctx context.Context,
	uc *UserCtx,
	pl *model.Playlist,
	apiPlaylistPID string,
	prev wdb.PlaylistSourceRow,
	in PlaylistSourceUpdateDTO,
) (PlaylistSourceDTO, error) {
	if err := validateResavedPlaylistSourceSettings(prev.Live, in); err != nil {
		return PlaylistSourceDTO{}, err
	}
	if in.Mode == playlistSyncModeMirrorTrash && !uc.Admin && !uc.Delete {
		return PlaylistSourceDTO{}, &Error{Kind: KindForbidden, Msg: "selecting mirror-trash needs the delete right"}
	}
	now := time.Now().UnixNano()
	row := prev
	row.Mode = in.Mode
	if prev.Live {
		if row.DownloadsAfterNS != 0 {
			// The hold ends with the interval, counted from the cancel.
			row.DownloadsAfterNS += int64(in.IntervalHours-prev.IntervalHours) * int64(time.Hour)
		}
		row.IntervalHours = in.IntervalHours
	}
	row.ConsecutiveFailures, row.Disabled, row.LastError = 0, false, ""
	if prev.Mode != in.Mode {
		row.LastAttemptNS = now
		if row.DownloadsAfterNS != 0 {
			// The end of a hold is a run too, which waits out the grace.
			row.DownloadsAfterNS = now + int64(row.IntervalHours)*int64(time.Hour)
		}
	}
	row.UpdatedAtNS = now
	if err := l.db.PutPlaylistSource(ctx, row); err != nil {
		return PlaylistSourceDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	l.Audit.Record(ctx, uc, "playlist.source.mode",
		AuditTarget{Kind: "playlist", PID: apiPlaylistPID, Name: pl.Name},
		map[string]any{"source": row.Source, "mode": row.Mode, "live": row.Live})
	return playlistSourceDTO(row), nil
}

// UnbindPlaylistSource removes a binding; the playlist and its members
// stay as they are.
func (l *Playlists) UnbindPlaylistSource(ctx context.Context, uc *UserCtx, apiPlaylistPID string) error {
	pl, err := l.resolveOwnedPlaylist(ctx, uc, apiPlaylistPID)
	if err != nil {
		return err
	}
	if _, err := l.boundSource(ctx, pl.PID); errors.Is(err, wdb.ErrNotFound) {
		return errNotFound("the playlist has no source binding")
	} else if err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	if err := l.db.DeletePlaylistSource(ctx, string(pl.PID)); err != nil {
		return &Error{Kind: KindInternal, Err: err}
	}
	// The source thumbnail was the binding's to keep current; with the
	// binding gone it would stand frozen forever, so the slot goes back
	// to the mosaic. A custom cover is untouched.
	l.releaseSourcePlaylistCover(ctx, pl)
	l.Audit.Record(ctx, uc, "playlist.source.unbind",
		AuditTarget{Kind: "playlist", PID: apiPlaylistPID, Name: pl.Name}, nil)
	return nil
}

// PreviewPlaylistSync dry-runs the reconciler: the same computation a
// sync makes, writing nothing. With an update body it previews those
// prospective settings (the sheet's dry run before a bind commits);
// without one it previews the stored binding.
func (l *Playlists) PreviewPlaylistSync(ctx context.Context, uc *UserCtx, apiPlaylistPID string, in *PlaylistSourceUpdateDTO) (PlaylistSyncPreviewDTO, error) {
	pl, err := l.resolveOwnedPlaylist(ctx, uc, apiPlaylistPID)
	if err != nil {
		return PlaylistSyncPreviewDTO{}, err
	}
	// Asked of any body, not only a binding one: a smart playlist has no
	// membership to bind and none to re-save either, and its own
	// sentence beats the "no binding" one it would otherwise get.
	if in != nil && pl.Kind != model.PlaylistStatic {
		return PlaylistSyncPreviewDTO{}, errInvalid("a smart playlist's membership is its rule")
	}
	var row wdb.PlaylistSourceRow
	if in != nil && !settingsOnlyPlaylistSource(*in) {
		if err := validatePlaylistSourceSettings(*in); err != nil {
			return PlaylistSyncPreviewDTO{}, err
		}
		// No delete-right gate here: previewing what mirror-trash would
		// remove is how someone decides whether to ask for the right.
		row, _, err = l.buildPlaylistSourceRow(ctx, *in, false)
		if err != nil {
			return PlaylistSyncPreviewDTO{}, err
		}
	} else {
		row, err = l.boundSource(ctx, pl.PID)
		if errors.Is(err, wdb.ErrNotFound) {
			// With a body, this is the settings-only form with nothing
			// under it, which is the save's refusal rather than a
			// missing binding: the two have to answer alike, or the
			// sheet's Preview and its Save disagree about the same
			// form - and only one of the two sentences is about what
			// the visitor can do next.
			if in != nil {
				return PlaylistSyncPreviewDTO{}, errInvalid("bind a url or a source export")
			}
			return PlaylistSyncPreviewDTO{}, errNotFound("the playlist has no source binding")
		}
		if err != nil {
			return PlaylistSyncPreviewDTO{}, &Error{Kind: KindInternal, Err: err}
		}
		// The settings-only twin of the save: the stored binding, under
		// the settings the sheet is about to send. What Save would do,
		// which is what a preview is for.
		if in != nil {
			if err := validateResavedPlaylistSourceSettings(row.Live, *in); err != nil {
				return PlaylistSyncPreviewDTO{}, err
			}
			row.Mode = in.Mode
			if row.Live {
				row.IntervalHours = in.IntervalHours
			}
		}
	}
	out, err := l.reconcilePlaylistSource(ctx, nil, uc, pl, row, true)
	if err != nil {
		// Preview is the validate-before-save affordance: a source that
		// refused the link is the caller's URL to fix, answered the way the
		// bind's own probe answers it.
		if refusal := bindRefusal(err); refusal != nil && errors.Is(err, errSyncEnumerate) {
			return PlaylistSyncPreviewDTO{}, refusal
		}
		if errors.Is(err, errSyncEnumerate) {
			return PlaylistSyncPreviewDTO{}, unnamedBindFailure(err)
		}
		return PlaylistSyncPreviewDTO{}, err
	}
	return out.preview, nil
}

// SyncPlaylistSourceNow queues a sync run for the stored binding,
// answering a run already in flight with that task rather than a second
// one.
func (l *Playlists) SyncPlaylistSourceNow(ctx context.Context, uc *UserCtx, apiPlaylistPID string) (ToolTaskDTO, error) {
	if err := l.Settings.CheckWritable(ctx, ""); err != nil {
		return ToolTaskDTO{}, err
	}
	pl, err := l.resolveOwnedPlaylist(ctx, uc, apiPlaylistPID)
	if err != nil {
		return ToolTaskDTO{}, err
	}
	row, err := l.boundSource(ctx, pl.PID)
	if errors.Is(err, wdb.ErrNotFound) {
		return ToolTaskDTO{}, errNotFound("the playlist has no source binding")
	}
	if err != nil {
		return ToolTaskDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	if row.Live && !l.hasPlaylistSnapshotter() {
		return ToolTaskDTO{}, &Error{Kind: KindUnsupported, Msg: "no acquisition source is running; start the server with WAXDECK_YOUTUBE=true to sync from URLs"}
	}
	if t, err := l.db.ActiveToolTask(ctx, taskTypePlaylistSync, apiPlaylistPID); err == nil {
		// The press asks for what the source has now: a sync waiting to try
		// again reads it anew, not the list its last run kept.
		l.Tools.listAgain(t.ID)
		if p := taskParamsOf(&t); !p.Asked {
			// A scheduled run still waiting to start is the one this press
			// asks for: its run reads the mark once leased. A running one
			// keeps the params it has.
			p.Asked = true
			queued, err := l.db.UpdateQueuedToolTaskParams(ctx, t.ID, marshalJSON(p))
			if err != nil {
				l.log.Warn("marking a scheduled sync asked for", "task", t.ID, "err", err)
			}
			if !queued && row.DownloadsAfterNS != 0 {
				// The running one downloads nothing: the next follows it.
				l.endDownloadHold(ctx, row.PlaylistPID)
				l.markDue(ctx, row.PlaylistPID, "")
			}
		}
		return l.Tools.taskFor(uc, t), nil
	} else if !errors.Is(err, wdb.ErrNotFound) {
		return ToolTaskDTO{}, &Error{Kind: KindInternal, Err: err}
	}
	return l.Tools.queueToolTask(ctx, playlistSyncTask(uc, apiPlaylistPID, pl, true))
}

// playlistSyncTask is a queued sync of pl for uc, titled by the playlist;
// asked when the person started it.
func playlistSyncTask(uc *UserCtx, apiPlaylistPID string, pl *model.Playlist, asked bool) wdb.ToolTask {
	t := newToolTask(uc, taskTypePlaylistSync, apiPlaylistPID, toolTaskParams{PlaylistPID: apiPlaylistPID, Asked: asked}, "")
	t.ItemTitle = pl.Name
	return t
}

// errSyncTargetGone is a sync whose playlist or binding went meanwhile,
// which the person did: its failure tells nobody.
var errSyncTargetGone = fmt.Errorf("%w: the synced playlist or its binding is gone", errToolPermanent)

// syncTargetRemoved reports whether a sync's playlist or its binding is
// gone now. A read that fails answers no.
func (l *Playlists) syncTargetRemoved(ctx context.Context, apiPlaylistPID string) bool {
	prefix, bare, ok := parseAPIPID(apiPlaylistPID)
	if !ok || prefix != PrefixPlaylist {
		return false
	}
	if _, err := l.lib.Playlists().Get(ctx, bare); err != nil {
		return KindOf(classify(err)) == KindNotFound
	}
	_, err := l.boundSource(ctx, bare)
	return errors.Is(err, wdb.ErrNotFound)
}

// syncTargetGone is the failure of a sync that meets errSyncTargetGone.
func syncTargetGone(msg string) error {
	return &Error{Kind: KindNotFound, Msg: msg, Err: errSyncTargetGone}
}

// SyncDuePlaylistSources queues a sync task for every live binding
// whose interval elapsed. Called by the playlist-sync sweeper; it
// self-gates, so the worker spawns unconditionally at the composition
// root and a music-only or bridge-less instance simply idles.
func (l *Playlists) SyncDuePlaylistSources(ctx context.Context) {
	if !l.hasPlaylistSnapshotter() {
		return
	}
	if err := l.Settings.CheckWritable(ctx, ""); err != nil {
		return
	}
	rows, err := l.db.DuePlaylistSources(ctx, time.Now().UnixNano())
	if err != nil {
		l.log.Warn("listing due playlist sources", "err", err)
		return
	}
	for _, b := range rows {
		if ctx.Err() != nil {
			return
		}
		pl, err := l.lib.Playlists().Get(ctx, model.PID(b.PlaylistPID))
		if err != nil {
			if KindOf(classify(err)) == KindNotFound {
				// An orphaned binding: the playlist is gone, so the
				// bookkeeping goes too.
				if derr := l.db.DeletePlaylistSource(ctx, b.PlaylistPID); derr != nil {
					l.log.Warn("dropping orphaned playlist source", "playlist", b.PlaylistPID, "err", derr)
				}
			} else {
				l.log.Warn("reading synced playlist", "playlist", b.PlaylistPID, "err", err)
			}
			continue
		}
		// The catalog's OwnerName column carries the account id.
		uc, err := l.Grants.UserCtxByID(ctx, pl.OwnerName)
		if KindOf(err) == KindNotFound {
			l.log.Warn("synced playlist owner is gone or disabled", "playlist", b.PlaylistPID)
			continue
		}
		if err != nil {
			l.log.Warn("reading synced playlist owner", "playlist", b.PlaylistPID, "err", err)
			continue
		}
		apiPlaylistPID := apiPID(PrefixPlaylist, pl.PID)
		// The download the playlist was made with goes first: its end makes
		// the binding due, and a cancel of it is not undone by a sync queued
		// meanwhile.
		if active, err := l.db.PlaylistDownloadActive(ctx, taskTypeAcquire, apiPlaylistPID); err != nil {
			l.log.Warn("checking for a playlist's own download", "playlist", b.PlaylistPID, "err", err)
			continue
		} else if active {
			continue
		}
		if _, err := l.db.ActiveToolTask(ctx, taskTypePlaylistSync, apiPlaylistPID); err == nil {
			continue
		} else if !errors.Is(err, wdb.ErrNotFound) {
			l.log.Warn("checking for a running playlist sync", "playlist", b.PlaylistPID, "err", err)
			continue
		}
		if _, err := l.Tools.queueToolTask(ctx, playlistSyncTask(uc, apiPlaylistPID, pl, false)); err != nil {
			l.log.Warn("queuing playlist sync", "playlist", b.PlaylistPID, "err", err)
		}
	}
}

// runPlaylistSync executes one leased sync task: enumerate, reconcile
// membership, then download what is new. Failure accounting rides the
// binding row (feedwork pattern), and the auto-disable edge notifies
// exactly once.
func (l *Playlists) runPlaylistSync(ctx context.Context, t *wdb.ToolTask, p toolTaskParams) ([]string, error) {
	uc, err := l.Tools.taskAccount(ctx, t.UserID, "the playlist owner's account")
	if err != nil {
		return nil, err
	}
	if err := l.Ingest.openStrandedEntries(ctx, t); err != nil {
		return nil, entriesFailure(err)
	}
	pl, err := l.resolveOwnedPlaylist(ctx, uc, p.PlaylistPID)
	if err != nil {
		if KindOf(err) == KindNotFound {
			_, bare, _ := parseAPIPID(p.PlaylistPID)
			if derr := l.db.DeletePlaylistSource(ctx, string(bare)); derr != nil {
				l.log.Warn("dropping orphaned playlist source", "playlist", p.PlaylistPID, "err", derr)
			}
			return nil, syncTargetGone("the playlist is gone")
		}
		return nil, err
	}
	b, err := l.boundSource(ctx, pl.PID)
	if errors.Is(err, wdb.ErrNotFound) {
		return nil, syncTargetGone("the binding was removed")
	}
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixNano()
	if err := l.db.RecordPlaylistSyncAttempt(ctx, string(pl.PID), now); err != nil {
		l.log.Warn("recording playlist sync attempt", "playlist", pl.PID, "err", err)
	}
	if b.DownloadsAfterNS != 0 && (p.Asked || b.DownloadsAfterNS <= now) {
		b.DownloadsAfterNS = 0
		l.endDownloadHold(ctx, b.PlaylistPID)
	}
	out, rerr := l.reconcilePlaylistSource(ctx, t, uc, pl, b, false)
	l.passSourcePoint("closing")
	if rerr != nil && errors.Is(context.Cause(ctx), errToolCanceled) {
		// Asked to stop: no failure of the binding's.
		return nil, rerr
	}
	if rerr != nil {
		// One recorded failure per run, not per attempt: the task
		// worker retries a transient failure up to its attempts budget,
		// and charging each attempt would reach disable-after-ten in
		// four runs against the ten the constant promises. The run's
		// first attempt is the one that records - exactly once per run,
		// whatever the retries and waits behind it do - and the rest
		// only log.
		if t.Attempts <= 1 && p.SourceWaits == 0 {
			st, ferr := l.db.RecordPlaylistSyncFailure(ctx, string(pl.PID), rerr.Error(), time.Now().UnixNano(), playlistSyncDisableAfter)
			if ferr != nil {
				l.log.Warn("recording playlist sync failure", "playlist", pl.PID, "err", ferr)
			} else if st.Disabled && st.ConsecutiveFailures == playlistSyncDisableAfter {
				// == and not >=: the notification fires once, on the edge.
				l.notifyPlaylistSyncDisabled(ctx, uc.ID, pl)
			}
		} else {
			l.log.Warn("playlist sync attempt failed; the task will retry", "playlist", pl.PID, "attempt", t.Attempts, "err", rerr)
		}
		var (
			fault *sourceFault
			short *downloadsCutShort
			err   = rerr
		)
		switch {
		case ctx.Err() != nil:
			return nil, rerr
		case errors.Is(rerr, errSyncEnumerate) || errors.As(rerr, &fault):
			err = l.Tools.sourceWait(ctx, t, rerr)
		case errors.Is(rerr, errToolPermanent):
			// Already final: kept as is.
		case kindIsPermanent(KindOf(rerr)):
			err = fmt.Errorf("%w: %w", errToolPermanent, rerr)
		}
		if errors.As(rerr, &short) && short.staged > 0 && short.total > 1 && permanentToolErr(err) {
			err = stagedBefore(short.staged, short.total, err)
		}
		return nil, err
	}
	if out.conflicted {
		// The owner edited the playlist while the run computed; the
		// replace backed off whole and nothing is wrong with the
		// source. The next run retries against the fresh membership.
		l.goOn(ctx, uc, pl, p)
		t.Summary = marshalJSON(map[string]any{"conflicted": true})
		l.log.Info("playlist sync backed off a concurrent edit", "playlist", pl.PID)
		return taskParamsOf(t).Entries, nil
	}
	if err := l.db.RecordPlaylistSyncSuccess(ctx, string(pl.PID), time.Now().UnixNano(), out.counts); err != nil {
		l.log.Warn("recording playlist sync success", "playlist", pl.PID, "err", err)
	}
	if out.more {
		l.goOn(ctx, uc, pl, p)
	}
	sum := map[string]any{
		"added": out.counts.Added, "removed": out.counts.Removed,
		"trashed": out.counts.Trashed, "queued": out.counts.Queued,
		"unavailable": out.counts.Unavailable, "missing": out.counts.Missing,
	}
	if _, imported := l.Ingest.openedEntries(ctx, t); imported > 0 {
		sum["imported"] = imported
	}
	t.Summary = marshalJSON(sum)
	if out.counts.Added+out.counts.Removed+out.counts.Trashed > 0 {
		l.notifyPlaylistSynced(ctx, uc.ID, pl, out.counts)
	}
	return taskParamsOf(t).Entries, nil
}

// goOn has a sync that ended before it was through go on in another run: the
// sweeper's at its next tick, or, where the person asked for this one, one
// queued now, whose failure tells them as this one's would have.
func (l *Playlists) goOn(ctx context.Context, uc *UserCtx, pl *model.Playlist, p toolTaskParams) {
	if p.Asked || p.AskedBefore {
		rest := playlistSyncTask(uc, p.PlaylistPID, pl, false)
		rest.Params = marshalJSON(toolTaskParams{PlaylistPID: p.PlaylistPID, AskedBefore: true})
		_, err := l.Tools.queueToolTask(context.WithoutCancel(ctx), rest)
		if err == nil {
			return
		}
		l.log.Warn("queuing the rest of a playlist sync", "playlist", pl.PID, "err", err)
	}
	l.markDue(ctx, string(pl.PID), "")
}

func (l *Playlists) endDownloadHold(ctx context.Context, playlistPID string) {
	if err := l.db.EndPlaylistDownloadHold(ctx, playlistPID); err != nil {
		l.log.Warn("ending a synced playlist's download hold", "playlist", playlistPID, "err", err)
	}
}

// passSourcePoint runs the test's hook at point.
func (l *Playlists) passSourcePoint(point string) {
	if l.sourceHook != nil {
		l.sourceHook(point)
	}
}

// validatePlaylistSourceSettings checks the shape of an update: which
// form it takes, the mode vocabulary, and the interval set.
func validatePlaylistSourceSettings(in PlaylistSourceUpdateDTO) error {
	switch in.Mode {
	case playlistSyncModeAppend, playlistSyncModeMirror, playlistSyncModeMirrorTrash:
	default:
		return errInvalid("mode must be append, mirror, or mirror-trash")
	}
	live := strings.TrimSpace(in.URL) != ""
	matched := in.Source != "" || in.Payload != "" || len(in.Refs) > 0
	switch {
	case live && matched:
		return errInvalid("bind either a url or a source export, not both")
	case live:
		if !playlistSyncIntervals[in.IntervalHours] {
			return errInvalid("intervalHours must be 1, 3, 6, 12, or 24")
		}
	case matched:
		if in.Source == "" {
			return errInvalid("a source export needs its source named")
		}
		if in.IntervalHours != 0 {
			return errInvalid("a matched source syncs on demand only; no interval")
		}
		if in.Mode == playlistSyncModeMirrorTrash {
			return errInvalid("a matched source downloads nothing and never removes files; append or mirror only")
		}
	default:
		return errInvalid("bind a url or a source export")
	}
	return nil
}

// buildPlaylistSourceRow turns a validated update into the row to store
// for its playlist. resolveLive probes a live source over the network for
// its identity, title, cover and the count of videos it states, which
// comes back beside the row; a preview skips it, since the reconcile that
// follows enumerates anyway.
func (l *Playlists) buildPlaylistSourceRow(ctx context.Context, in PlaylistSourceUpdateDTO, resolveLive bool) (wdb.PlaylistSourceRow, int, error) {
	now := time.Now().UnixNano()
	row := wdb.PlaylistSourceRow{
		Mode:        in.Mode,
		CreatedAtNS: now,
		UpdatedAtNS: now,
	}
	if strings.TrimSpace(in.URL) != "" {
		if !l.hasPlaylistSnapshotter() {
			return row, 0, &Error{Kind: KindUnsupported, Msg: "no acquisition source is running; start the server with WAXDECK_YOUTUBE=true to sync from URLs"}
		}
		parsed, err := url.Parse(strings.TrimSpace(in.URL))
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return row, 0, addressRefusal(reasonInvalidAddress, "url must be an http or https URL")
		}
		if err := l.Ingest.guardAcquireHost(ctx, parsed.Hostname()); err != nil {
			return row, 0, err
		}
		// Decided from the link alone, before the source is asked: a link
		// no source reads is refused, and a single video is no playlist.
		switch _, _, link, err := l.Ingest.acquireOwner(parsed.String(), true); {
		case err != nil:
			if refusal := bindRefusal(err); refusal != nil {
				return row, 0, refusal
			}
			return row, 0, unnamedBindFailure(err)
		case link.Shape == syncsource.ShapeVideo:
			return row, 0, errInvalid("the link names a single video; a synced playlist needs a playlist or channel link")
		}
		row.Live = true
		// The label a prospective (unprobed) binding assumes, so a
		// preview's map reads still land; the bind probe below
		// replaces it with the answering provider's own.
		row.Source = l.firstSnapshotterSourceType()
		row.URL = parsed.String()
		row.IntervalHours = in.IntervalHours
		if resolveLive {
			// The cheap probe: identity, title, and the cover the
			// bind-time rung stores - and, by probing, the provider
			// whose source label the binding records. A URL that is
			// not a playlist any provider knows fails here, before
			// anything is stored.
			provider, snap, err := l.snapshotFor(ctx, row.URL, syncsource.SnapshotOptions{MaxEntries: 8, EnrichLimit: 4})
			if err != nil {
				if refusal := bindRefusal(err); refusal != nil {
					return row, 0, refusal
				}
				return row, 0, unnamedBindFailure(err)
			}
			row.Source = string(provider.SourceType())
			row.IdentityKey = snap.IdentityKey
			row.SourceID = snap.ID
			row.Title = snap.Title
			row.CoverURL = snap.CoverURL
			return row, snap.VideoCount, nil
		}
		return row, 0, nil
	}
	refs, _, err := parsePlaylistExport(in.Source, in.Payload, in.Refs)
	if err != nil {
		return row, 0, err
	}
	row.Source = in.Source
	row.RefsJSON = marshalJSON(refs)
	return row, 0, nil
}

// playlistSourceDTO maps a stored row onto the API shape.
func playlistSourceDTO(b wdb.PlaylistSourceRow) PlaylistSourceDTO {
	out := PlaylistSourceDTO{
		Source:              b.Source,
		URL:                 b.URL,
		Title:               b.Title,
		Live:                b.Live,
		Mode:                b.Mode,
		IntervalHours:       b.IntervalHours,
		Disabled:            b.Disabled,
		ConsecutiveFailures: b.ConsecutiveFailures,
		LastError:           b.LastError,
		LastAttemptNS:       b.LastAttemptNS,
		LastSyncedNS:        b.LastSyncedNS,
		HasRun:              b.LastSyncedNS > 0,
		LastCounts:          PlaylistSyncCounts(b.LastCounts),
	}
	if b.RefsJSON != "" {
		var refs []PortableRefDTO
		if json.Unmarshal([]byte(b.RefsJSON), &refs) == nil {
			out.RefCount = len(refs)
		}
	}
	return out
}

// syncedSourceEntry is one source entry as the reconciler sees it:
// identity, order, and what the library holds for it.
type syncedSourceEntry struct {
	id          string
	title       string
	fetchURL    string // "" for matched refs and a copy's rows
	unavailable bool
	entryHolding
}

// entryHolding is what the library holds for a source entry: the item it
// became, or a download of it still waiting. Zero is nothing.
type entryHolding struct {
	pid model.PID // resolved item, "" when none
	// also are the other items the reader sees that downloads of the entry
	// became, two accounts' filed apart: a member that is one is the entry.
	also     []model.PID
	archived bool // that item is in the trash
	pending  bool
	own      bool // the pending download is the reader's own, still staged
	rejected bool // a person discarded the reader's download in review
	hidden   bool // mapped to an item the reader cannot see: a miss
}

// sourceHoldings is what one account holds of a source's entries, read off
// the shared map: each entry's rows, the account's own first and of those
// the newest, their items' views and the account's reach.
type sourceHoldings struct {
	l      *Playlists
	uc     *UserCtx
	dryRun bool
	// keepSpent leaves a row whose download is over with nothing to show
	// for it, which a reader about to act on it forgets otherwise.
	keepSpent bool
	rows      map[string][]wdb.PlaylistSourceMapRow
	views     map[model.PID]*model.ItemView
	reach     memberFilter
}

// readSourceHoldings reads what uc holds of a source's entries ids,
// healing or forgetting the map's rows whose item is gone unless dryRun.
func (l *Playlists) readSourceHoldings(ctx context.Context, uc *UserCtx, sourceKind string, ids []string, dryRun bool) (*sourceHoldings, error) {
	rows, err := l.db.PlaylistSourceMapFor(ctx, sourceKind, ids)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	for _, ms := range rows {
		slices.SortStableFunc(ms, func(a, b wdb.PlaylistSourceMapRow) int {
			switch own := a.UserID == uc.ID; {
			case own == (b.UserID == uc.ID):
				return 0
			case own:
				return -1
			}
			return 1
		})
	}
	views, err := l.verifySourceMap(ctx, rows, dryRun)
	if err != nil {
		return nil, err
	}
	reach, err := l.withTagVerdicts(ctx, l.syncMemberFilter(uc), slices.Collect(maps.Values(views)))
	if err != nil {
		return nil, err
	}
	return &sourceHoldings{l: l, uc: uc, dryRun: dryRun, rows: rows, views: views, reach: reach}, nil
}

// of is what the account holds of one entry, the first that is so: an item
// it can see, whoever's download brought it; a download of its own that
// waits; one it threw away, unless another of its own became an item since
// lost to it; somebody else's waiting; an item in the trash or hidden from
// it, no member it could hold. What another account threw away is nothing to
// this one.
func (h *sourceHoldings) of(ctx context.Context, id string) (entryHolding, error) {
	var (
		live []model.PID
		lost entryHolding
	)
	for _, m := range h.rows[id] {
		pid := model.PID(m.ItemPID)
		if pid == "" {
			continue
		}
		v := h.views[pid]
		switch {
		case v != nil && !h.l.memberVisible(ctx, h.reach, v):
			if lost.pid == "" {
				lost.hidden = true
			}
		case v != nil && archived(v):
			if !lost.hidden {
				lost = entryHolding{pid: pid, archived: true}
			}
		case !slices.Contains(live, pid):
			live = append(live, pid)
		}
	}
	if len(live) > 0 {
		return entryHolding{pid: live[0], also: live[1:]}, nil
	}
	var waits, thrown entryHolding
	landed := false
	for _, m := range h.rows[id] {
		landed = landed || m.UserID == h.uc.ID && m.ItemPID != ""
		d, err := h.download(ctx, m)
		switch {
		case err != nil || d.own:
			return d, err
		case d.rejected:
			thrown = d
		case d.pending:
			waits = d
		}
	}
	switch {
	case thrown.rejected && !landed:
		return thrown, nil
	case waits.pending:
		return waits, nil
	}
	return lost, nil
}

// brought reports whether a download of the account's own became pid.
func (h *sourceHoldings) brought(id string, pid model.PID) bool {
	return slices.ContainsFunc(h.rows[id], func(m wdb.PlaylistSourceMapRow) bool {
		return m.UserID == h.uc.ID && m.ItemPID == string(pid)
	})
}

// owed is the item an attached entry's download put in the library, and
// whether no other account's became it too. A playlist handed over with its
// owner's deleted account keeps its entries, while the rows of what brought
// them stay that account's: with no row of the new owner's, the item is the
// one a deleted account's download became, as long as no other account's row
// names one.
func (h *sourceHoldings) owed(ctx context.Context, id string) (pid model.PID, alone bool, err error) {
	rows, by := h.rows[id], h.uc.ID
	if !slices.ContainsFunc(rows, func(m wdb.PlaylistSourceMapRow) bool { return m.UserID == by }) {
		by = ""
		for _, m := range rows {
			switch {
			case m.ItemPID == "" || m.UserID == by:
			case by != "":
				return "", false, nil
			default:
				by = m.UserID
			}
		}
		if by == "" {
			return "", false, nil
		}
		switch _, err := h.l.db.UserByID(ctx, by); {
		case err == nil:
			return "", false, nil
		case !errors.Is(err, wdb.ErrNotFound):
			return "", false, &Error{Kind: KindInternal, Err: err}
		}
	}
	i := slices.IndexFunc(rows, func(m wdb.PlaylistSourceMapRow) bool { return m.UserID == by && m.ItemPID != "" })
	if i < 0 {
		return "", false, nil
	}
	return model.PID(rows[i].ItemPID), !slices.ContainsFunc(rows, func(m wdb.PlaylistSourceMapRow) bool {
		return m.UserID != by && m.ItemPID == rows[i].ItemPID
	}), nil
}

// reconcilePlaylistSource is the one reconciler preview, sync and the
// filling of a one-time copy run: enumerate (or re-match, or read the
// copy's rows), verify the map, compute the mode's target membership,
// and - unless dryRun - replace, trash, and queue downloads. A copy lists,
// trashes and downloads nothing. dryRun writes nothing at all.
func (l *Playlists) reconcilePlaylistSource(ctx context.Context, t *wdb.ToolTask, uc *UserCtx, pl *model.Playlist, b wdb.PlaylistSourceRow, dryRun bool) (playlistSyncOutcome, error) {
	var out playlistSyncOutcome
	copying := b.CopyTaskID != ""
	if !dryRun && t == nil && !copying {
		// Defense in depth: every other non-dry caller is a task run, and
		// the download step keys on the task - a nil-task live call would
		// replace membership while silently downloading nothing.
		return out, errors.New("a live reconcile needs its task")
	}

	states, err := l.db.PlaylistSourceEntryStates(ctx, string(pl.PID))
	if err != nil {
		return out, &Error{Kind: KindInternal, Err: err}
	}

	var (
		entries      []syncedSourceEntry
		held         = &sourceHoldings{} // a matched source's names none
		views        map[model.PID]*model.ItemView
		provider     source.Provider
		sourceTitle  string
		sourceCover  string
		coverUnknown bool
		missingCount int
		misses       []ImportMiss
	)
	switch {
	case copying:
		rows, err := l.db.PlaylistCopyEntries(ctx, string(pl.PID))
		if err != nil {
			return out, &Error{Kind: KindInternal, Err: err}
		}
		ids := make([]string, 0, len(rows))
		for _, r := range rows {
			// What the owner removed or somebody discarded is settled, and
			// nothing of it is waited for.
			if r.State != wdb.PlaylistEntryTombstoned {
				ids = append(ids, r.ID)
			}
		}
		held, err = l.readSourceHoldings(ctx, uc, b.Source, ids, dryRun)
		if err != nil {
			return out, err
		}
		// The verdict on a discard stays in the map, for a sync of the same
		// source to read too.
		held.keepSpent = true
		views = held.views
		for _, id := range ids {
			h, err := held.of(ctx, id)
			if err != nil {
				return out, err
			}
			entries = append(entries, syncedSourceEntry{id: id, entryHolding: h})
		}
	case b.Live:
		var snap *syncsource.PlaylistSnapshot
		kept, reused := l.keptSnapshot(t, b.URL)
		if reused {
			provider, snap = kept.provider, kept.snap
		} else {
			listCtx, cancel := context.WithTimeout(ctx, toolRunTimeout)
			opts := syncsource.SnapshotOptions{MaxEntries: syncsource.MaxListed}
			if t != nil {
				opts.Progress = l.Tools.listingActivity(listCtx, t.ID)
			}
			provider, snap, err = l.snapshotFor(listCtx, b.URL, opts)
			cancel()
			if err != nil {
				return out, err
			}
		}
		if t != nil {
			// Working out what changed, until a download begins.
			l.Tools.noteActivity(ctx, t.ID, func(a *ToolTaskActivity) { *a = ToolTaskActivity{Phase: activityProcessing} })
		}
		// A truncated listing is a window, not the playlist. Append only
		// ever adds, so acting on the window is safe; the mirror modes
		// remove and trash whatever the window does not show, which on a
		// 250-entry source means dropping real members - and, one step
		// worse, adding a video at the top slides the window and trashes
		// another track every run. Refuse instead.
		if snap.Truncated && b.Mode != playlistSyncModeAppend {
			return out, &Error{Kind: KindInvalid, Params: map[string]string{"reason": reasonListTooLong},
				Msg: fmt.Sprintf("the source lists more than %d entries, too many to mirror; use append mode or a shorter list", syncsource.MaxListed)}
		}
		// The degenerate cousin: an enumeration that answered cleanly
		// with nothing, on a binding that has synced before (a playlist
		// turned private, a rate-limited page served empty). Mirroring
		// it would empty the playlist and trash every attached file on
		// one bad answer. A source the owner really emptied stays
		// refusable here - emptying the playlist by hand or unbinding
		// is one deliberate action, where this path runs unattended.
		if len(snap.Entries) == 0 && len(states) > 0 && b.Mode != playlistSyncModeAppend {
			return out, errors.New("the source listed no entries; refusing to empty a synced playlist on an empty answer")
		}
		// Kept once the run goes by it: one refused above is asked for
		// again by the next run.
		if t != nil && !reused {
			l.Tools.keepListing(t.ID, &syncListed{url: b.URL, provider: provider, snap: snap})
		}
		sourceTitle, sourceCover, coverUnknown = snap.Title, snap.CoverURL, snap.CoverUnknown
		// The map is read for the snapshot's entries plus every entry
		// the per-playlist state still remembers, so an entry that left
		// the source can still name the item mirror-trash owes a trash.
		idSet := map[string]bool{}
		ids := make([]string, 0, len(snap.Entries)+len(states))
		for _, e := range snap.Entries {
			if !idSet[e.ID] {
				idSet[e.ID] = true
				ids = append(ids, e.ID)
			}
		}
		for id := range states {
			if !idSet[id] {
				idSet[id] = true
				ids = append(ids, id)
			}
		}
		held, err = l.readSourceHoldings(ctx, uc, b.Source, ids, dryRun)
		if err != nil {
			return out, err
		}
		views = held.views
		for _, se := range snap.Entries {
			h, err := held.of(ctx, se.ID)
			if err != nil {
				return out, err
			}
			if h.hidden {
				missingCount++
				misses = append(misses, ImportMiss{Title: se.Title})
			}
			entries = append(entries, syncedSourceEntry{
				id:           se.ID,
				title:        se.Title,
				fetchURL:     se.URL,
				unavailable:  se.Unavailable,
				entryHolding: h,
			})
		}
	default:
		var refs []PortableRefDTO
		if err := json.Unmarshal([]byte(b.RefsJSON), &refs); err != nil {
			return out, fmt.Errorf("%w: the stored refs do not parse: %v", errToolPermanent, err)
		}
		// Trashed matches stay matches: the reconciler reads them as
		// "the owner removed this" below.
		var res []model.RefResolution
		res, views, err = l.resolvePlaylistImportRefs(ctx, l.syncMemberFilter(uc), refs)
		if err != nil {
			return out, err
		}
		for i, r := range res {
			e := syncedSourceEntry{
				id:    fmt.Sprintf("ref-%d", i),
				title: refs[i].Title,
			}
			if r.Rung != model.MatchNone && views[r.PID] != nil {
				e.pid, e.archived = r.PID, archived(views[r.PID])
			} else {
				missingCount++
				misses = append(misses, ImportMiss{
					Artist: refs[i].Artist, Title: refs[i].Title,
					Album: refs[i].Album, DurationMs: refs[i].DurationMs,
				})
			}
			entries = append(entries, e)
		}
	}

	// Current membership, archived members included: the catalog keeps
	// trashed members in place.
	stored, err := l.lib.Playlists().Items(ctx, pl.PID, pl.OwnerPID)
	if err != nil {
		return out, classify(err)
	}
	if views == nil {
		views = map[model.PID]*model.ItemView{}
	}
	var currentOrder []model.PID
	currentSet := map[model.PID]bool{}
	for _, it := range stored {
		views[it.PID] = it
		currentOrder = append(currentOrder, it.PID)
		currentSet[it.PID] = true
	}
	// An entry two accounts' downloads made two items of stays the one the
	// playlist holds.
	for i := range entries {
		if e := &entries[i]; !currentSet[e.pid] {
			if j := slices.IndexFunc(e.also, func(pid model.PID) bool { return currentSet[pid] }); j >= 0 {
				e.pid = e.also[j]
			}
		}
	}

	// Per-entry dispositions, in source order. An entry attaches as
	// "attached" only when this playlist's own sync queued its download
	// (the fetching record below) and the item is what the owner's
	// download became - that ownership is what licenses mirror-trash to
	// trash the file later. Any other entry resolved through the shared
	// map was brought by something else (a hand acquisition, another
	// binding, another account), so it attaches as "linked": a member
	// like any other, whose file is never this sync's to trash.
	var downloads []acquireItem
	fetching := map[string]bool{}
	type entryStateWrite struct{ id, state string }
	var toAttach []entryStateWrite // entry ids gaining attached/linked
	var toTombstone []string       // do-not-re-add / do-not-re-download memory
	sourceIDs := map[string]bool{}
	var toAwait []string // pending entries with no row of the playlist's
	pendingCount, unavailableCount := 0, 0
	var resolvedOrder []model.PID // resolved, live, in source order
	resolvedSet := map[model.PID]bool{}
	for _, e := range entries {
		sourceIDs[e.id] = true
		st := states[e.id]
		inList := st == wdb.PlaylistEntryAttached || st == wdb.PlaylistEntryLinked
		switch {
		case e.hidden:
			// Neither a member nor a download: the item exists, the
			// owner just cannot see it.
			continue
		case e.archived:
			// The owner trashed this one; re-adding it or downloading
			// it again would fight them.
			continue
		case e.pid != "":
			if b.Mode == playlistSyncModeAppend {
				if st == wdb.PlaylistEntryTombstoned {
					continue
				}
				if !currentSet[e.pid] && inList {
					// A sync attached it and it is gone: the owner
					// removed it by hand, so append must not re-add.
					toTombstone = append(toTombstone, e.id)
					continue
				}
			}
			if resolvedSet[e.pid] {
				// The same item twice (a re-uploaded video, a shared
				// recording): membership holds one row per item.
				continue
			}
			resolvedSet[e.pid] = true
			resolvedOrder = append(resolvedOrder, e.pid)
			if !inList {
				state := wdb.PlaylistEntryLinked
				if st == wdb.PlaylistEntryFetching && held.brought(e.id, e.pid) {
					state = wdb.PlaylistEntryAttached
				}
				toAttach = append(toAttach, entryStateWrite{e.id, state})
			}
		case e.rejected:
			toTombstone = append(toTombstone, e.id)
		case e.pending:
			pendingCount++
			if st == "" {
				toAwait = append(toAwait, e.id)
			}
		case e.unavailable:
			unavailableCount++
		case e.fetchURL != "":
			// Tombstones gate the download arm in every mode: mirror
			// re-adds a hand-removed member by design, but re-adding is
			// membership over an existing item - re-downloading content
			// a review decision discarded is a different act.
			if st == wdb.PlaylistEntryTombstoned || fetching[e.id] {
				continue
			}
			fetching[e.id] = true
			downloads = append(downloads, acquireItem{Title: e.title, URL: e.fetchURL, GUID: e.id})
		}
	}

	// The mode's target membership. Append keeps every member where it is,
	// one in the trash included, which a restore then puts back as in any
	// playlist. Mirror follows the source, which a restored track rejoins
	// by, except that a stored member its owner cannot see (another library,
	// an unsubscribed show, a content rule) keeps its place: a run never
	// drops what its owner cannot see, any more than a hand edit does.
	var target []model.PID
	if b.Mode == playlistSyncModeAppend {
		var add []model.PID
		for _, pid := range resolvedOrder {
			if !currentSet[pid] {
				add = append(add, pid)
			}
		}
		if copying {
			target = placeCopied(currentOrder, entries, add)
		} else {
			target = slices.Concat(currentOrder, add)
		}
	} else {
		ownerReach, err := l.withTagVerdicts(ctx, l.syncMemberFilter(uc), stored)
		if err != nil {
			return out, err
		}
		target = slices.Clone(resolvedOrder)
		for i, pid := range currentOrder {
			v := views[pid]
			if v == nil || archived(v) || resolvedSet[pid] || l.memberVisible(ctx, ownerReach, v) {
				continue
			}
			target = slices.Insert(target, min(i, len(target)), pid)
		}
	}
	targetSet := map[model.PID]bool{}
	for _, pid := range target {
		targetSet[pid] = true
	}
	addCount, removeCount := 0, 0
	for _, pid := range target {
		if !currentSet[pid] {
			addCount++
		}
	}
	for _, pid := range currentOrder {
		if !targetSet[pid] {
			removeCount++
		}
	}

	// What mirror-trash owes the trash: files this sync's own downloads
	// brought in ("attached", never "linked" - a linked file existed
	// before the sync and is not its to take) whose entries left the
	// source. Computed from the attach records rather than from
	// membership, so a run that replaced but failed before trashing
	// still owes them next time. Only tracks reach the trash here:
	// attach records are only ever written for entries the sync
	// resolved, and those are acquisition tracks.
	var toTrash []model.PID
	var trashEntryIDs []string
	var trashSpentIDs []string // states to drop without trashing
	if b.Live && b.Mode == playlistSyncModeMirrorTrash {
		trashSeen := map[model.PID]bool{}
		for id, st := range states {
			if st != wdb.PlaylistEntryAttached || sourceIDs[id] {
				continue
			}
			pid, alone, err := held.owed(ctx, id)
			if err != nil {
				return out, err
			}
			if pid == "" {
				continue
			}
			// Two entry ids can map to one item (a re-uploaded video, a
			// shared recording). While any surviving entry still
			// resolves the item it stays a member, so trashing it would
			// take a file the source still lists - the gone entry's
			// record is merely spent. So is one whose item another
			// account's download became since.
			if !alone || resolvedSet[pid] || trashSeen[pid] {
				trashSpentIDs = append(trashSpentIDs, id)
				continue
			}
			it := views[pid]
			if it == nil || archived(it) {
				continue
			}
			// An item a read-only library holds is not the trash's to
			// take, and the catalog refuses a plan that names one: its
			// entry stays owed until the flag is lifted, rather than
			// failing the run for every other entry.
			if l.Settings.checkPathWritable(ctx, string(it.Path)) != nil {
				continue
			}
			trashSeen[pid] = true
			toTrash = append(toTrash, pid)
			trashEntryIDs = append(trashEntryIDs, id)
		}
	}

	out.preview = PlaylistSyncPreviewDTO{
		Entries:       len(entries),
		WouldAdd:      addCount,
		WouldDownload: len(downloads),
		WouldRemove:   removeCount,
		WouldTrash:    len(toTrash),
		Pending:       pendingCount,
		Unavailable:   unavailableCount,
		Missing:       missingCount,
		Misses:        misses,
	}
	out.counts = wdb.PlaylistSyncCounts{
		Added: addCount, Removed: removeCount,
		Unavailable: unavailableCount, Missing: missingCount,
	}
	if dryRun {
		return out, nil
	}
	if b.DownloadsAfterNS != 0 {
		// The owner canceled the last download: what it would bring waits
		// for the next scheduled run, or for a sync asked for.
		downloads = nil
	}

	if b.Live {
		l.passSourcePoint("mapped")
		l.recordAwaited(ctx, pl.PID, b.Source, toAwait, held.rows, states, sourceIDs)
	}

	// The trash arm's permission is re-checked per run, not only at
	// mode selection: a Delete right revoked after the bind must stop
	// the trashing, scheduled runs and sync-now alike.
	if len(toTrash) > 0 && !uc.Admin && !uc.Delete {
		return out, finalFailure(KindForbidden, "the owner no longer holds the delete right, so mirror-trash cannot move files to the trash", nil)
	}

	if b.Live {
		if coverUnknown {
			// A listing that left the first available entry unsettled,
			// such as a throttled lookup ahead of it, says nothing about
			// the cover: the one the binding holds stands, rather than
			// the mosaic until the next run fetches it again.
			sourceCover = b.CoverURL
		}
		if sourceTitle != b.Title || sourceCover != b.CoverURL {
			if err := l.db.SetPlaylistSourceEnumerated(ctx, string(pl.PID), sourceTitle, sourceCover); err != nil {
				l.log.Warn("recording source enumeration", "playlist", pl.PID, "err", err)
			}
		}
		if !coverUnknown {
			l.syncSourcePlaylistCover(ctx, pl, sourceCover)
		}
	}

	if copying {
		l.passSourcePoint("placed")
	}
	if !slices.Equal(currentOrder, target) {
		if err := l.setSyncedMembers(ctx, uc, pl, target); err != nil {
			if KindOf(err) == KindConflict {
				out.conflicted = true
				return out, nil
			}
			return out, err
		}
		// The read-path cover sync assumes the caller re-reads the
		// list immediately; a sweeper has no reader, so the grid tile
		// would otherwise show the old mosaic until somebody opened the
		// playlist. A custom or source cover is left alone inside.
		l.refreshPlaylistCover(ctx, pl)
	}

	now := time.Now().UnixNano()
	setState := func(id, state string) error {
		if copying {
			return l.db.SetPlaylistCopyEntryState(ctx, string(pl.PID), b.CopyTaskID, id, state, now)
		}
		return l.db.SetPlaylistSourceEntryState(ctx, string(pl.PID), id, state, now)
	}
	for _, w := range toAttach {
		if err := setState(w.id, w.state); err != nil {
			l.log.Warn("recording playlist entry attach", "entry", w.id, "err", err)
		}
	}
	for _, id := range toTombstone {
		if err := setState(id, wdb.PlaylistEntryTombstoned); err != nil {
			l.log.Warn("recording playlist entry tombstone", "entry", id, "err", err)
		}
	}
	for _, id := range trashSpentIDs {
		if err := l.db.DeletePlaylistSourceEntryState(ctx, string(pl.PID), id); err != nil {
			l.log.Warn("clearing spent entry state", "entry", id, "err", err)
		}
	}

	if len(toTrash) > 0 {
		stayed, err := l.Tools.trashSyncedItems(ctx, toTrash)
		if err != nil {
			return out, fmt.Errorf("trashing removed entries: %w", err)
		}
		out.counts.Trashed = len(toTrash) - len(stayed)
		for i, id := range trashEntryIDs {
			// One whose file the trash could not take stays owed, so the
			// next run tries it again.
			if stayed[toTrash[i]] {
				continue
			}
			if err := l.db.DeletePlaylistSourceEntryState(ctx, string(pl.PID), id); err != nil {
				l.log.Warn("clearing trashed entry state", "entry", id, "err", err)
			}
		}
	} else if b.Live && b.Mode == playlistSyncModeMirror {
		// Plain mirror keeps the files; the records of entries that
		// left the source are spent (the map still remembers what the
		// entry became, so a return re-attaches without downloading).
		for id, st := range states {
			spent := st == wdb.PlaylistEntryAttached || st == wdb.PlaylistEntryLinked
			if spent && !sourceIDs[id] {
				if err := l.db.DeletePlaylistSourceEntryState(ctx, string(pl.PID), id); err != nil {
					l.log.Warn("clearing spent entry state", "entry", id, "err", err)
				}
			}
		}
	}

	if len(downloads) > 0 {
		// Read again rather than carried from the run's start: listing a
		// source can take minutes, and an upload right, a quota or an
		// account taken away meanwhile has to stop the downloads.
		owner, err := l.Tools.taskAccount(ctx, uc.ID, "the playlist owner's account")
		if err != nil {
			return out, err
		}
		if !owner.UploadEnabled {
			return out, finalFailure(KindForbidden, "the playlist owner cannot upload, so new entries cannot be downloaded", nil)
		}
		has, err := l.Ingest.hasManagedDestination(ctx, owner, model.KindTrack)
		if err != nil {
			return out, err
		}
		if !has {
			return out, finalFailure(KindInvalid, "no managed music library to receive the downloads", nil)
		}
		// The fetching record is the ownership claim behind the
		// attach-vs-linked split above: written before the fetch, so
		// even a batch cut short remembers which entries this sync was
		// bringing in itself. A failed fetch leaves the record with no
		// map row, which re-queues the entry next run, still owned.
		for _, d := range downloads {
			if err := l.db.SetPlaylistSourceEntryState(ctx, string(pl.PID), d.GUID, wdb.PlaylistEntryFetching, now); err != nil {
				l.log.Warn("recording playlist entry fetch claim", "entry", d.GUID, "err", err)
			}
		}
		dp, err := l.syncDownloadParams(ctx, owner, pl, b)
		if err != nil {
			return out, err
		}
		// Per-item fetch failures skip rather than fail the run: one
		// age-gated video past the enrichment budget must not starve
		// the entries behind it forever. A skipped entry has no map
		// row, so the next run simply tries it again. A throttle or a bot
		// check, or a dropped link or a broken bridge failing two in a
		// row, stops the batch instead, and the run waits it out.
		entryIDs, staged, skipped, fetchErr, entriesErr := l.Ingest.fetchAcquireBatch(ctx, t, dp, provider, downloads, "", owner, 95, skipFailures)
		out.entryIDs = entryIDs
		out.counts.Queued = staged
		out.counts.Unavailable += skipped
		if entriesErr != nil {
			return out, entriesFailure(entriesErr)
		}
		if errors.Is(fetchErr, errOthersFirst) {
			out.more = true
			return out, nil
		}
		if fetchErr != nil {
			return out, cutShort(taskParamsOf(t).Fetched, downloads, fetchErr)
		}
	}
	return out, nil
}

// syncListed is a source's list as a sync's run read it, which the task's
// later runs go by (Tools.keepListing).
type syncListed struct {
	url      string
	provider source.Provider
	snap     *syncsource.PlaylistSnapshot
}

// keptSnapshot is the list an earlier run of t read at url, false for a
// preview, a first run and a binding moved to another link since.
func (l *Playlists) keptSnapshot(t *wdb.ToolTask, url string) (*syncListed, bool) {
	if t == nil {
		return nil, false
	}
	kept, ok := l.Tools.keptListing(t.ID).(*syncListed)
	return kept, ok && kept.url == url
}

// downloadsCutShort is a sync's download batch a failure stopped, with
// how much of it the task has staged.
type downloadsCutShort struct {
	staged, total int
	err           error
}

func (e *downloadsCutShort) Error() string {
	return fmt.Sprintf("downloading new entries: %d of %d staged before: %v", e.staged, e.total, e.err)
}

func (e *downloadsCutShort) Unwrap() error { return e.err }

// cutShort counts what the task staged against the batch and what earlier
// runs staged, which a later run's batch no longer lists, leaving out a
// download the person removed.
func cutShort(fetched []fetchedItem, batch []acquireItem, err error) *downloadsCutShort {
	listed := make(map[string]bool, len(batch))
	for _, item := range batch {
		listed[cmp.Or(item.GUID, item.URL)] = true
	}
	total := len(batch)
	for _, f := range fetched {
		if !listed[f.Key] && !f.Dropped {
			total++
		}
	}
	return &downloadsCutShort{staged: stillStaged(fetched), total: total, err: err}
}

// recordAwaited keeps, for a live binding, a waiting row for each entry
// whose download something else queued (await) and drops the row of one
// that left the source: a download that lands makes due the playlists with
// a row for it. One that landed since the map was read found no row, so
// the run looks again once its rows stand, and marks itself due.
func (l *Playlists) recordAwaited(ctx context.Context, pid model.PID, sourceKind string, await []string, read map[string][]wdb.PlaylistSourceMapRow, states map[string]string, listed map[string]bool) {
	for id, st := range states {
		if st == wdb.PlaylistEntryWaiting && !listed[id] {
			if err := l.db.DeletePlaylistSourceEntryState(ctx, string(pid), id); err != nil {
				l.log.Warn("clearing a waiting entry that left its source", "entry", id, "err", err)
			}
		}
	}
	if len(await) == 0 {
		return
	}
	now := time.Now().UnixNano()
	for _, id := range await {
		if err := l.db.SetPlaylistSourceEntryState(ctx, string(pid), id, wdb.PlaylistEntryWaiting, now); err != nil {
			l.log.Warn("recording a waiting entry", "entry", id, "err", err)
		}
	}
	fresh, err := l.db.PlaylistSourceMapFor(ctx, sourceKind, await)
	if err != nil {
		l.log.Warn("reading waiting entries again", "playlist", pid, "err", err)
		return
	}
	for _, id := range await {
		if slices.ContainsFunc(fresh[id], func(m wdb.PlaylistSourceMapRow) bool {
			return m.ItemPID != "" && !slices.ContainsFunc(read[id], func(r wdb.PlaylistSourceMapRow) bool {
				return r.UserID == m.UserID && r.ItemPID == m.ItemPID
			})
		}) {
			if err := l.db.MarkPlaylistSourceDue(ctx, string(pid), ""); err != nil {
				l.log.Warn("marking a playlist source due", "playlist", pid, "err", err)
			}
			return
		}
	}
}

// verifySourceMap checks that every resolved map row still names a live
// item, healing moved ones through the essence rung (a merge keeps the
// audio essence, so the portable-ref ladder finds the survivor) and
// forgetting rows nothing resolves, so their entries read as new.
// Returns the item views for everything that resolved, keyed by pid.
func (l *Playlists) verifySourceMap(ctx context.Context, rows map[string][]wdb.PlaylistSourceMapRow, dryRun bool) (map[model.PID]*model.ItemView, error) {
	var pids []model.PID
	for _, ms := range rows {
		for _, m := range ms {
			if m.ItemPID != "" {
				pids = append(pids, model.PID(m.ItemPID))
			}
		}
	}
	views, err := l.itemViewsByPID(ctx, pids)
	if err != nil {
		return nil, err
	}
	for _, ms := range rows {
		for i := range ms {
			if ms[i].ItemPID == "" || views[model.PID(ms[i].ItemPID)] != nil {
				continue
			}
			l.healSourceRow(ctx, &ms[i], views, dryRun)
		}
	}
	return views, nil
}

// healSourceRow settles a map row whose item is gone: on the item that has
// its audio now, else on nothing.
func (l *Playlists) healSourceRow(ctx context.Context, m *wdb.PlaylistSourceMapRow, views map[model.PID]*model.ItemView, dryRun bool) {
	read := *m
	if m.Essence != "" {
		if it, _, err := l.lib.ResolveRef(ctx, model.PortableRef{Kind: model.KindTrack, Essence: m.Essence}); err == nil && it != nil {
			m.ItemPID = string(it.PID)
			views[it.PID] = it
			if !dryRun {
				if err := l.db.SetPlaylistSourceMapItem(ctx, read, m.ItemPID, m.Essence, time.Now().UnixNano()); err != nil {
					l.log.Warn("healing source map row", "entry", m.EntryID, "err", err)
				}
			}
			return
		}
	}
	m.ItemPID, m.UploadID = "", ""
	if !dryRun {
		if err := l.db.DeletePlaylistSourceMap(ctx, read); err != nil {
			l.log.Warn("forgetting dead source map row", "entry", m.EntryID, "err", err)
		}
	}
}

// download is what a map row's download says of its entry. Pending is
// staged and waiting - in review, or imported but not yet resolvable.
// Neither wants a second download; upload retention is the backstop that
// eventually frees a stuck one. Rejected is a person's discard in review
// of the account's own, a decision about the content: the caller
// tombstones the entry for its playlist rather than refill somebody's
// queue with it every interval. Nothing is a download gone (pruned,
// expired, reclaimed) with no decision behind it, so the entry reads as
// new, or another account's discard, which is theirs to read. A gone or
// rejected row is forgotten, unless it is kept, so the map stops naming a
// download that no longer exists. A row that names an item, one lost to
// the account, says nothing more.
func (h *sourceHoldings) download(ctx context.Context, m wdb.PlaylistSourceMapRow) (entryHolding, error) {
	if m.UploadID == "" || m.ItemPID != "" {
		return entryHolding{}, nil
	}
	forget := func() {
		if h.dryRun || h.keepSpent {
			return
		}
		if derr := h.l.db.DeletePlaylistSourceMap(ctx, m); derr != nil {
			h.l.log.Warn("forgetting dead source download", "entry", m.EntryID, "err", derr)
		}
	}
	own := m.UserID == h.uc.ID
	up, err := h.l.db.UploadByID(ctx, m.UploadID)
	gone := errors.Is(err, wdb.ErrNotFound)
	switch {
	case err != nil && !gone:
		return entryHolding{}, &Error{Kind: KindInternal, Err: err}
	case !gone && up.State == uploadStaged:
		return entryHolding{pending: true, own: own}, nil
	case gone:
		forget()
		return entryHolding{}, nil
	case up.State != uploadDiscarded:
		return entryHolding{pending: true}, nil
	case !own:
		return entryHolding{}, nil
	}
	// A discard with a person behind it is a decision; the janitor's (an
	// expired upload reclaimed, empty DecidedBy) is housekeeping.
	entry, err := h.l.db.ReviewEntryByID(ctx, up.ReviewEntryID)
	if err != nil && !errors.Is(err, wdb.ErrNotFound) {
		return entryHolding{}, &Error{Kind: KindInternal, Err: err}
	}
	forget()
	return entryHolding{rejected: err == nil && entry.Status == reviewDiscarded && entry.DecidedBy != ""}, nil
}

// syncMemberFilter is the owner's view of a synced list's candidates:
// their grants, subscriptions and content rules, archived items kept for
// the reconciler to read as removals.
func (l *Playlists) syncMemberFilter(uc *UserCtx) memberFilter {
	return memberFilter{uc: uc, subs: l.Podcasts.newSubscriptionFilter(uc), keepArchived: true}
}

// setSyncedMembers writes a run's target order. Not through the reorder
// primitive: that refuses while any stored member is hidden from its
// caller, because a client builds its list from what it was shown, where
// a run builds its target from the whole stored list and keeps every
// member its owner cannot see in place, so a hidden member is no reason
// to stall the run. The lost-update guard stays: an edit since the run
// read the list wins, and the run backs off.
func (l *Playlists) setSyncedMembers(ctx context.Context, uc *UserCtx, pl *model.Playlist, target []model.PID) error {
	fresh, err := l.lib.Playlists().Get(ctx, pl.PID)
	if err != nil {
		return classify(err)
	}
	if fresh.UpdatedAt != pl.UpdatedAt {
		return &Error{Kind: KindConflict, Msg: "the playlist changed since this run read it"}
	}
	if err := l.lib.Playlists().Set(ctx, pl.PID, target); err != nil {
		return classify(err)
	}
	l.emitPlaylistEvent(ctx, uc, pl.Visibility == model.VisibilityShared, string(pl.PID))
	return nil
}

// syncSourcePlaylistCover stores the source's own thumbnail as the
// playlist cover, preferred over the member mosaic and yielding to a
// user's upload. Best-effort: a fetch failure leaves whatever cover
// stands.
func (l *Playlists) syncSourcePlaylistCover(ctx context.Context, pl *model.Playlist, coverURL string) {
	rec, err := l.db.PlaylistCoverFor(ctx, string(pl.PID))
	switch {
	case err == nil:
	case errors.Is(err, wdb.ErrNotFound):
		rec = wdb.PlaylistCover{}
	default:
		l.log.Warn("reading playlist cover state", "playlist", pl.PID, "err", err)
		return
	}
	// A user's upload always wins.
	if rec.Origin == wdb.CoverCustom {
		return
	}
	if coverURL == "" {
		// The source lost its thumbnail; hand the slot back to the
		// mosaic rather than serving a stale source cover forever.
		if rec.Origin == wdb.CoverSource {
			l.releaseSourcePlaylistCover(ctx, pl)
		}
		return
	}
	// The fingerprint carries the URL the stored bytes came from, so an
	// unchanged thumbnail costs nothing on every sync.
	if rec.Origin == wdb.CoverSource && rec.Fingerprint == coverURL {
		return
	}
	raw, mime, err := l.fetchSyncedCoverImage(ctx, coverURL)
	if err != nil {
		l.log.Warn("fetching source playlist cover", "playlist", pl.PID, "err", err)
		return
	}
	if err := validateArtworkBytes(raw); err != nil {
		l.log.Warn("unusable source playlist cover", "playlist", pl.PID, "err", err)
		return
	}
	if err := l.lib.SetEntityArt(ctx, model.ArtPlaylist, pl.PID, model.ArtRoleFront, raw, waxbin.ArtEditOptions{
		Lock: model.LockOff, Force: true,
		Source: model.SourceFeed, SourceURL: coverURL,
		Format: waxart.NormalizeFormat(mime),
	}); err != nil {
		l.log.Warn("storing source playlist cover", "playlist", pl.PID, "err", err)
		return
	}
	pl.ArtHash = l.storedPlaylistArtHash(ctx, pl.PID)
	if err := l.db.PutPlaylistCover(ctx, wdb.PlaylistCover{
		PlaylistPID: string(pl.PID),
		Origin:      wdb.CoverSource,
		Fingerprint: coverURL,
		UpdatedAtNS: time.Now().UnixNano(),
	}); err != nil {
		l.log.Warn("recording source cover state", "playlist", pl.PID, "err", err)
	}
}

// releaseSourcePlaylistCover hands a source-origin cover's slot back to
// the mosaic: the provenance row goes, then the regeneration paints
// over the stored image. Any other origin is left exactly as it is.
func (l *Playlists) releaseSourcePlaylistCover(ctx context.Context, pl *model.Playlist) {
	rec, err := l.db.PlaylistCoverFor(ctx, string(pl.PID))
	if err != nil || rec.Origin != wdb.CoverSource {
		return
	}
	if err := l.db.DeletePlaylistCover(ctx, string(pl.PID)); err != nil {
		l.log.Warn("clearing source cover state", "playlist", pl.PID, "err", err)
		return
	}
	l.refreshPlaylistCover(ctx, pl)
}

// fetchSyncedCoverImage downloads a source thumbnail. HTTPS only, at
// every hop (the URL comes from the provider, not the user, but an image
// fetch has no business downgrading), bounded, image-typed, and over the
// hardened outbound client: the URL is third-party data, and a redirect
// must not walk the sweeper onto a private address the front door
// refused.
func (l *Playlists) fetchSyncedCoverImage(ctx context.Context, rawURL string) ([]byte, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" {
		return nil, "", fmt.Errorf("cover url must be https")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", l.UserAgent())
	client := *l.Podcasts.transcriptClient()
	capped := client.CheckRedirect
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if next.URL.Scheme != "https" {
			return errors.New("cover redirect leaves https")
		}
		if capped != nil {
			return capped(next, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("cover fetch answered %d", resp.StatusCode)
	}
	mime := resp.Header.Get("Content-Type")
	if i := strings.IndexByte(mime, ';'); i >= 0 {
		mime = mime[:i]
	}
	mime = strings.TrimSpace(strings.ToLower(mime))
	if !strings.HasPrefix(mime, "image/") {
		return nil, "", fmt.Errorf("cover fetch answered %q, not an image", mime)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, playlistCoverMaxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(raw) > playlistCoverMaxBytes {
		return nil, "", fmt.Errorf("cover exceeds %d bytes", playlistCoverMaxBytes)
	}
	return raw, mime, nil
}

// notifyPlaylistSynced announces a run that changed the playlist: one
// notification to the owner plus the sync-event marker of the same
// name.
func (l *Playlists) notifyPlaylistSynced(ctx context.Context, ownerID string, pl *model.Playlist, c wdb.PlaylistSyncCounts) {
	var parts []string
	if c.Added > 0 {
		parts = append(parts, fmt.Sprintf("%d added", c.Added))
	}
	if c.Removed > 0 {
		parts = append(parts, fmt.Sprintf("%d removed", c.Removed))
	}
	if c.Trashed > 0 {
		parts = append(parts, fmt.Sprintf("%d moved to the trash", c.Trashed))
	}
	if c.Queued > 0 {
		parts = append(parts, fmt.Sprintf("%d downloading", c.Queued))
	}
	body := fmt.Sprintf("%q synced from its source: %s.", pl.Name, strings.Join(parts, ", "))
	target := apiPID(PrefixPlaylist, pl.PID)
	l.Integrations.EmitNotificationFor(ctx, "playlist-synced", "Playlist synced", body,
		target, []string{ownerID}, NotifyKey("playlist-synced:"+target))
	l.emitUserEvent(ctx, ownerID, eventPlaylistSynced, apiPID(PrefixPlaylist, pl.PID))
}

// notifyPlaylistSyncDisabled announces the auto-disable edge, once.
func (l *Playlists) notifyPlaylistSyncDisabled(ctx context.Context, ownerID string, pl *model.Playlist) {
	body := fmt.Sprintf("%q kept failing to sync from its source, so its schedule was suspended. A successful manual sync turns it back on.", pl.Name)
	l.Integrations.EmitNotificationFor(ctx, "playlist-synced", "Playlist sync suspended", body,
		apiPID(PrefixPlaylist, pl.PID), []string{ownerID})
	l.emitUserEvent(ctx, ownerID, eventPlaylistSynced, apiPID(PrefixPlaylist, pl.PID))
}
