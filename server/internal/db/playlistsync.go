package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Playlist source-entry states. fetching says this playlist's sync
// queued the entry's download, which is what later makes the file the
// sync's own to trash; attached says a sync added the entry's item to
// the playlist AND owns the file's presence (its own download brought
// it in); linked says the sync added the item but the file was already
// in the library - a hand acquisition's, another binding's - so
// mirror-trash must never touch it. An attached or linked member's
// later absence is the owner removing it by hand; tombstoned is the
// do-not-re-download memory that removal (or a review discard) leaves.
// waiting is an entry whose download something else queued, or that was
// held when a one-time copy was made, and whose landing the playlist
// waits for.
const (
	PlaylistEntryFetching   = "fetching"
	PlaylistEntryWaiting    = "waiting"
	PlaylistEntryAttached   = "attached"
	PlaylistEntryLinked     = "linked"
	PlaylistEntryTombstoned = "tombstoned"
)

// PlaylistSyncCounts is one completed sync run's accounting.
type PlaylistSyncCounts struct {
	Added       int
	Removed     int
	Trashed     int
	Queued      int
	Unavailable int
	Missing     int
}

// PlaylistSourceRow is a playlist's external source binding: the stored
// settings, the resolved source identity, and the sync scheduler's
// health record (the feed_state shape). A row with a CopyTaskID is no
// sync but a one-time copy filling from that task's download, never Live.
// DownloadOpts is the JSON a sync's downloads follow, "" for the owner's
// own defaults. DownloadsAfterNS, 0 for none, is when a scheduled run may
// download again, the owner having canceled a download.
type PlaylistSourceRow struct {
	PlaylistPID         string
	Source              string
	Live                bool
	URL                 string
	IdentityKey         string
	SourceID            string
	Title               string
	RefsJSON            string
	Mode                string
	IntervalHours       int
	CoverURL            string
	CopyTaskID          string
	DownloadOpts        string
	DownloadsAfterNS    int64
	ConsecutiveFailures int
	Disabled            bool
	LastError           string
	LastAttemptNS       int64
	LastSyncedNS        int64
	LastCounts          PlaylistSyncCounts
	CreatedAtNS         int64
	UpdatedAtNS         int64
}

const playlistSourceCols = `playlist_pid, source, live, url, identity_key, source_id, title,
	refs_json, mode, interval_hours, cover_url, copy_task_id, download_opts,
	downloads_after_ns, consecutive_failures, disabled, last_error,
	last_attempt_ns, last_synced_ns, last_added, last_removed, last_trashed, last_queued,
	last_unavailable, last_missing, created_at_ns, updated_at_ns`

func scanPlaylistSource(scan func(...any) error) (PlaylistSourceRow, error) {
	var row PlaylistSourceRow
	var live, disabled int64
	err := scan(&row.PlaylistPID, &row.Source, &live, &row.URL, &row.IdentityKey,
		&row.SourceID, &row.Title, &row.RefsJSON, &row.Mode, &row.IntervalHours,
		&row.CoverURL, &row.CopyTaskID, &row.DownloadOpts, &row.DownloadsAfterNS,
		&row.ConsecutiveFailures, &disabled, &row.LastError,
		&row.LastAttemptNS, &row.LastSyncedNS, &row.LastCounts.Added,
		&row.LastCounts.Removed, &row.LastCounts.Trashed, &row.LastCounts.Queued,
		&row.LastCounts.Unavailable, &row.LastCounts.Missing,
		&row.CreatedAtNS, &row.UpdatedAtNS)
	if err != nil {
		return PlaylistSourceRow{}, err
	}
	row.Live = live != 0
	row.Disabled = disabled != 0
	return row, nil
}

// PlaylistSourceFor reads one playlist's binding; ErrNotFound when it
// has none.
func (d *DB) PlaylistSourceFor(ctx context.Context, playlistPID string) (PlaylistSourceRow, error) {
	row, err := scanPlaylistSource(d.r.QueryRowContext(ctx, `
		SELECT `+playlistSourceCols+` FROM playlist_source WHERE playlist_pid = ?`,
		playlistPID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return PlaylistSourceRow{}, ErrNotFound
	}
	if err != nil {
		return PlaylistSourceRow{}, fmt.Errorf("db: reading playlist source: %w", err)
	}
	return row, nil
}

// PutPlaylistSource stores a binding whole, replacing any previous one.
// Health starts over deliberately: the owner just changed what the sync
// follows or how, so stale failure accounting has nothing to say about
// the new settings.
func (d *DB) PutPlaylistSource(ctx context.Context, row PlaylistSourceRow) error {
	return putPlaylistSource(ctx, d.w, row)
}

// ReplacePlaylistSource is PutPlaylistSource for a binding to another
// source: the playlist's per-entry state goes with the binding it was
// kept for, the ids naming someone else's entries.
func (d *DB) ReplacePlaylistSource(ctx context.Context, row PlaylistSourceRow) error {
	return d.playlistSourceTx(ctx, "replacing playlist source", func(tx *sql.Tx) error {
		if err := putPlaylistSource(ctx, tx, row); err != nil {
			return err
		}
		return deletePlaylistSourceEntries(ctx, tx, row.PlaylistPID)
	})
}

// playlistSourceTx runs work in one write transaction, naming op in its
// failure.
func (d *DB) playlistSourceTx(ctx context.Context, op string, work func(tx *sql.Tx) error) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: %s: %w", op, err)
	}
	defer tx.Rollback()
	if err := work(tx); err != nil {
		return fmt.Errorf("db: %s: %w", op, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: %s: %w", op, err)
	}
	return nil
}

func putPlaylistSource(ctx context.Context, w execer, row PlaylistSourceRow) error {
	live, disabled := boolInt(row.Live), boolInt(row.Disabled)
	_, err := w.ExecContext(ctx, `
		INSERT INTO playlist_source (`+playlistSourceCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (playlist_pid) DO UPDATE SET
			source = excluded.source,
			live = excluded.live,
			url = excluded.url,
			identity_key = excluded.identity_key,
			source_id = excluded.source_id,
			title = excluded.title,
			refs_json = excluded.refs_json,
			mode = excluded.mode,
			interval_hours = excluded.interval_hours,
			cover_url = excluded.cover_url,
			copy_task_id = excluded.copy_task_id,
			download_opts = excluded.download_opts,
			downloads_after_ns = excluded.downloads_after_ns,
			consecutive_failures = excluded.consecutive_failures,
			disabled = excluded.disabled,
			last_error = excluded.last_error,
			last_attempt_ns = excluded.last_attempt_ns,
			last_synced_ns = excluded.last_synced_ns,
			last_added = excluded.last_added,
			last_removed = excluded.last_removed,
			last_trashed = excluded.last_trashed,
			last_queued = excluded.last_queued,
			last_unavailable = excluded.last_unavailable,
			last_missing = excluded.last_missing,
			updated_at_ns = excluded.updated_at_ns`,
		row.PlaylistPID, row.Source, live, row.URL, row.IdentityKey, row.SourceID,
		row.Title, row.RefsJSON, row.Mode, row.IntervalHours, row.CoverURL,
		row.CopyTaskID, row.DownloadOpts, row.DownloadsAfterNS,
		row.ConsecutiveFailures, disabled, row.LastError, row.LastAttemptNS,
		row.LastSyncedNS, row.LastCounts.Added, row.LastCounts.Removed,
		row.LastCounts.Trashed, row.LastCounts.Queued, row.LastCounts.Unavailable,
		row.LastCounts.Missing, row.CreatedAtNS, row.UpdatedAtNS)
	if err != nil {
		return fmt.Errorf("db: storing playlist source: %w", err)
	}
	return nil
}

// DeletePlaylistSource removes a binding and the playlist's per-entry
// sync bookkeeping. The shared entry-to-item map stays: what a video
// became in the library is a fact about the library, and it is what
// spares a later re-bind from downloading everything again.
func (d *DB) DeletePlaylistSource(ctx context.Context, playlistPID string) error {
	if _, err := d.w.ExecContext(ctx, `DELETE FROM playlist_source WHERE playlist_pid = ?`, playlistPID); err != nil {
		return fmt.Errorf("db: deleting playlist source: %w", err)
	}
	return deletePlaylistSourceEntries(ctx, d.w, playlistPID)
}

func deletePlaylistSourceEntries(ctx context.Context, w execer, playlistPID string) error {
	if _, err := w.ExecContext(ctx, `DELETE FROM playlist_source_entries WHERE playlist_pid = ?`, playlistPID); err != nil {
		return fmt.Errorf("db: deleting playlist source entries: %w", err)
	}
	return nil
}

// EndPlaylistCopy removes a one-time copy's binding and entries, unless
// the playlist was bound to something else since.
func (d *DB) EndPlaylistCopy(ctx context.Context, playlistPID, copyTaskID string) error {
	return d.playlistSourceTx(ctx, "ending playlist copy", func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			DELETE FROM playlist_source WHERE playlist_pid = ? AND copy_task_id = ? AND copy_task_id <> ''`,
			playlistPID, copyTaskID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		return deletePlaylistSourceEntries(ctx, tx, playlistPID)
	})
}

// DuePlaylistSources lists live, enabled bindings whose interval has
// elapsed since the last attempt, or whose downloads were held until now
// or earlier, oldest attempt first. The hold counts for itself: what lands
// during it has runs of its own, each moving the last attempt on.
func (d *DB) DuePlaylistSources(ctx context.Context, nowNS int64) ([]PlaylistSourceRow, error) {
	return d.listPlaylistSources(ctx, `live = 1 AND disabled = 0
		  AND (last_attempt_ns + interval_hours * 3600000000000 <= ?
			OR (downloads_after_ns <> 0 AND downloads_after_ns <= ?))`, nowNS, nowNS)
}

// DuePlaylistCopies lists the one-time copies last filled at beforeNS or
// earlier, longest ago first, one marked due among them.
func (d *DB) DuePlaylistCopies(ctx context.Context, beforeNS int64) ([]PlaylistSourceRow, error) {
	return d.listPlaylistSources(ctx, `copy_task_id <> '' AND last_attempt_ns <= ?`, beforeNS)
}

func (d *DB) listPlaylistSources(ctx context.Context, where string, args ...any) ([]PlaylistSourceRow, error) {
	rows, err := d.r.QueryContext(ctx, `
		SELECT `+playlistSourceCols+` FROM playlist_source
		WHERE `+where+` ORDER BY last_attempt_ns`, args...)
	if err != nil {
		return nil, fmt.Errorf("db: listing due playlist sources: %w", err)
	}
	defer rows.Close()
	var out []PlaylistSourceRow
	for rows.Next() {
		row, err := scanPlaylistSource(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("db: scanning playlist source: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// RecordPlaylistSyncAttempt stamps that a run started, so the due check
// measures from run start and a long run is not immediately due again. It
// ends a due mark (a stamp of 0), so a run stamps before it reads anything
// a mark is set over.
func (d *DB) RecordPlaylistSyncAttempt(ctx context.Context, playlistPID string, ns int64) error {
	_, err := d.w.ExecContext(ctx, `
		UPDATE playlist_source SET last_attempt_ns = ? WHERE playlist_pid = ?`,
		ns, playlistPID)
	if err != nil {
		return fmt.Errorf("db: recording playlist sync attempt: %w", err)
	}
	return nil
}

// RecordPlaylistSyncSuccess resets failure accounting after a run that
// worked (which also re-enables a disabled binding; a successful manual
// sync is the recovery path) and stores the run's counts. A due mark set
// since the run began stands.
func (d *DB) RecordPlaylistSyncSuccess(ctx context.Context, playlistPID string, ns int64, c PlaylistSyncCounts) error {
	_, err := d.w.ExecContext(ctx, `
		UPDATE playlist_source SET
			consecutive_failures = 0,
			disabled = 0,
			last_error = '',
			last_attempt_ns = CASE last_attempt_ns WHEN 0 THEN 0 ELSE ? END,
			last_synced_ns = ?,
			last_added = ?,
			last_removed = ?,
			last_trashed = ?,
			last_queued = ?,
			last_unavailable = ?,
			last_missing = ?
		WHERE playlist_pid = ?`,
		ns, ns, c.Added, c.Removed, c.Trashed, c.Queued, c.Unavailable, c.Missing,
		playlistPID)
	if err != nil {
		return fmt.Errorf("db: recording playlist sync success: %w", err)
	}
	return nil
}

// RecordPlaylistSyncFailure bumps the failure counter and disables the
// binding once it reaches disableAfter, a due mark set since the run
// began standing. Returns the updated row, read
// through the write connection so the disable edge is visible to the
// caller that has to notify exactly once.
func (d *DB) RecordPlaylistSyncFailure(ctx context.Context, playlistPID, msg string, ns int64, disableAfter int) (PlaylistSourceRow, error) {
	_, err := d.w.ExecContext(ctx, `
		UPDATE playlist_source SET
			consecutive_failures = consecutive_failures + 1,
			disabled = CASE WHEN consecutive_failures + 1 >= ? THEN 1 ELSE disabled END,
			last_error = ?,
			last_attempt_ns = CASE last_attempt_ns WHEN 0 THEN 0 ELSE ? END
		WHERE playlist_pid = ?`,
		disableAfter, msg, ns, playlistPID)
	if err != nil {
		return PlaylistSourceRow{}, fmt.Errorf("db: recording playlist sync failure: %w", err)
	}
	row, err := scanPlaylistSource(d.w.QueryRowContext(ctx, `
		SELECT `+playlistSourceCols+` FROM playlist_source WHERE playlist_pid = ?`,
		playlistPID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return PlaylistSourceRow{}, ErrNotFound
	}
	if err != nil {
		return PlaylistSourceRow{}, fmt.Errorf("db: reading playlist source: %w", err)
	}
	return row, nil
}

// SetPlaylistSourceEnumerated stores what the latest enumeration said
// about the source itself: its title and its cover thumbnail URL.
func (d *DB) SetPlaylistSourceEnumerated(ctx context.Context, playlistPID, title, coverURL string) error {
	_, err := d.w.ExecContext(ctx, `
		UPDATE playlist_source SET title = ?, cover_url = ? WHERE playlist_pid = ?`,
		title, coverURL, playlistPID)
	if err != nil {
		return fmt.Errorf("db: recording playlist source enumeration: %w", err)
	}
	return nil
}

// PlaylistSourceMapRow says what one download of a source entry, an
// account's, became in the library. ItemPID is empty while the download is
// still in flight or its review entry has not resolved.
type PlaylistSourceMapRow struct {
	Source      string
	EntryID     string
	UserID      string
	UploadID    string
	ItemPID     string
	Essence     string
	UpdatedAtNS int64
}

// PlaylistSourceMapFor batch-reads every account's map rows for the given
// entry ids, keyed by entry id, in the accounts' order and an account's last
// written first. Absent entries are simply absent. Chunked so a long-lived
// binding's accumulated ids never outgrow SQLite's variable cap.
func (d *DB) PlaylistSourceMapFor(ctx context.Context, source string, entryIDs []string) (map[string][]PlaylistSourceMapRow, error) {
	out := map[string][]PlaylistSourceMapRow{}
	for start := 0; start < len(entryIDs); start += 400 {
		chunk := entryIDs[start:min(start+400, len(entryIDs))]
		args := make([]any, 0, len(chunk)+1)
		args = append(args, source)
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := d.r.QueryContext(ctx, `
			SELECT source, entry_id, user_id, upload_id, item_pid, essence, updated_at_ns
			FROM playlist_source_map
			WHERE source = ? AND entry_id IN (?`+strings.Repeat(",?", len(chunk)-1)+`)
			ORDER BY entry_id, user_id, updated_at_ns DESC`,
			args...)
		if err != nil {
			return nil, fmt.Errorf("db: reading playlist source map: %w", err)
		}
		for rows.Next() {
			var m PlaylistSourceMapRow
			if err := rows.Scan(&m.Source, &m.EntryID, &m.UserID, &m.UploadID, &m.ItemPID, &m.Essence, &m.UpdatedAtNS); err != nil {
				rows.Close()
				return nil, fmt.Errorf("db: scanning playlist source map row: %w", err)
			}
			out[m.EntryID] = append(out[m.EntryID], m)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, fmt.Errorf("db: reading playlist source map: %w", err)
		}
	}
	return out, nil
}

// MarkPlaylistSourcesDueFor makes due, at the sweeper's next tick, every
// enabled live binding and every one-time copy that waits for the entry
// upload was downloaded for, whoever's upload and playlist they are: one
// of the same source with a fetching or waiting row for it, or in a mirror
// a row of any state, since one discarded or trashed before and asked for
// again joins it. copiesOnly leaves the live ones to their schedule.
// It reports whether a copy is among them.
func (d *DB) MarkPlaylistSourcesDueFor(ctx context.Context, uploadID string, copiesOnly bool) (bool, error) {
	rows, err := d.w.QueryContext(ctx, `
		UPDATE playlist_source SET last_attempt_ns = 0
		WHERE disabled = 0 AND (copy_task_id <> '' OR (live = 1 AND ? = 0))
		  AND EXISTS (
			SELECT 1 FROM playlist_source_map m
			JOIN playlist_source_entries e ON e.entry_id = m.entry_id
			WHERE m.upload_id = ? AND m.source = playlist_source.source
			  AND e.playlist_pid = playlist_source.playlist_pid
			  AND (e.state IN ('`+PlaylistEntryFetching+`', '`+PlaylistEntryWaiting+`')
				OR (playlist_source.live = 1 AND playlist_source.mode <> 'append')))
		RETURNING copy_task_id`, boolInt(copiesOnly), uploadID)
	if err != nil {
		return false, fmt.Errorf("db: marking playlist sources due: %w", err)
	}
	defer rows.Close()
	copies := false
	for rows.Next() {
		var task string
		if err := rows.Scan(&task); err != nil {
			return copies, fmt.Errorf("db: marking playlist sources due: %w", err)
		}
		copies = copies || task != ""
	}
	return copies, rows.Err()
}

// MarkPlaylistSourceDue makes one playlist's binding due at the sweeper's
// next tick, as long as it still is the copy of copyTaskID, "" for a sync:
// a bind meanwhile keeps its own schedule.
func (d *DB) MarkPlaylistSourceDue(ctx context.Context, playlistPID, copyTaskID string) error {
	_, err := d.w.ExecContext(ctx, `
		UPDATE playlist_source SET last_attempt_ns = 0
		WHERE playlist_pid = ? AND copy_task_id = ? AND disabled = 0`, playlistPID, copyTaskID)
	if err != nil {
		return fmt.Errorf("db: marking playlist source due: %w", err)
	}
	return nil
}

// HoldPlaylistDownloads has a live binding's runs download nothing for one
// interval from ns unless they are asked for, and stamps it as attempted
// then. keepDue leaves a due mark standing.
func (d *DB) HoldPlaylistDownloads(ctx context.Context, playlistPID string, ns int64, keepDue bool) error {
	_, err := d.w.ExecContext(ctx, `
		UPDATE playlist_source SET
			downloads_after_ns = ? + interval_hours * 3600000000000,
			last_attempt_ns = CASE WHEN last_attempt_ns = 0 AND ? THEN 0 ELSE ? END
		WHERE playlist_pid = ? AND live = 1`, ns, keepDue, ns, playlistPID)
	if err != nil {
		return fmt.Errorf("db: holding playlist downloads: %w", err)
	}
	return nil
}

// EndPlaylistDownloadHold lets a binding download again.
func (d *DB) EndPlaylistDownloadHold(ctx context.Context, playlistPID string) error {
	_, err := d.w.ExecContext(ctx, `
		UPDATE playlist_source SET downloads_after_ns = 0 WHERE playlist_pid = ?`, playlistPID)
	if err != nil {
		return fmt.Errorf("db: ending a playlist download hold: %w", err)
	}
	return nil
}

// PutPlaylistSourceMapPending records that userID's download for the entry
// is in flight under uploadID, beside what others of theirs became.
func (d *DB) PutPlaylistSourceMapPending(ctx context.Context, source, entryID, userID, uploadID string, ns int64) error {
	_, err := d.w.ExecContext(ctx, `
		INSERT INTO playlist_source_map (source, entry_id, user_id, upload_id, item_pid, essence, updated_at_ns)
		VALUES (?, ?, ?, ?, '', '', ?)`,
		source, entryID, userID, uploadID, ns)
	if err != nil {
		return fmt.Errorf("db: recording playlist source download: %w", err)
	}
	return nil
}

// CompletePlaylistSourceMap fills the item a settled upload resolved to,
// keyed by the upload row's id; reports whether any map row was waiting
// on it (the common case is none - most uploads are not playlist-sync
// downloads). An empty essence keeps whatever the row already holds,
// for the settle arms that know the pid but not the essence (an episode,
// an already-landed retry).
func (d *DB) CompletePlaylistSourceMap(ctx context.Context, uploadID, itemPID, essence string, ns int64) (bool, error) {
	if uploadID == "" {
		return false, nil
	}
	res, err := d.w.ExecContext(ctx, `
		UPDATE playlist_source_map SET
			item_pid = ?,
			essence = CASE WHEN ? != '' THEN ? ELSE essence END,
			updated_at_ns = ?
		WHERE upload_id = ?`,
		itemPID, essence, essence, ns, uploadID)
	if err != nil {
		return false, fmt.Errorf("db: completing playlist source map: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("db: completing playlist source map: %w", err)
	}
	return n > 0, nil
}

// A row is corrected or forgotten as it was read: one a download or a
// settle moved since stays as that left it.
const asRead = ` WHERE source = ? AND entry_id = ? AND user_id = ? AND upload_id = ? AND item_pid = ?`

// SetPlaylistSourceMapItem corrects row, as it was read, whose item moved
// (the self-heal path after a merge re-resolved the essence).
func (d *DB) SetPlaylistSourceMapItem(ctx context.Context, row PlaylistSourceMapRow, itemPID, essence string, ns int64) error {
	_, err := d.w.ExecContext(ctx, `
		UPDATE playlist_source_map SET item_pid = ?, essence = ?, updated_at_ns = ?`+asRead,
		itemPID, essence, ns, row.Source, row.EntryID, row.UserID, row.UploadID, row.ItemPID)
	if err != nil {
		return fmt.Errorf("db: updating playlist source map: %w", err)
	}
	return nil
}

// DeletePlaylistSourceMap forgets row, as it was read: what an account's
// download of the entry came to.
func (d *DB) DeletePlaylistSourceMap(ctx context.Context, row PlaylistSourceMapRow) error {
	_, err := d.w.ExecContext(ctx, `
		DELETE FROM playlist_source_map`+asRead,
		row.Source, row.EntryID, row.UserID, row.UploadID, row.ItemPID)
	if err != nil {
		return fmt.Errorf("db: deleting playlist source map row: %w", err)
	}
	return nil
}

// PlaylistSourceEntryStates reads a playlist's per-entry sync states,
// keyed by entry id.
func (d *DB) PlaylistSourceEntryStates(ctx context.Context, playlistPID string) (map[string]string, error) {
	rows, err := d.r.QueryContext(ctx, `
		SELECT entry_id, state FROM playlist_source_entries WHERE playlist_pid = ?`,
		playlistPID)
	if err != nil {
		return nil, fmt.Errorf("db: reading playlist source entries: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			return nil, fmt.Errorf("db: scanning playlist source entry: %w", err)
		}
		out[id] = state
	}
	return out, rows.Err()
}

// SetPlaylistSourceEntryState upserts one entry's per-playlist state.
func (d *DB) SetPlaylistSourceEntryState(ctx context.Context, playlistPID, entryID, state string, ns int64) error {
	_, err := d.w.ExecContext(ctx, `
		INSERT INTO playlist_source_entries (playlist_pid, entry_id, state, at_ns)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (playlist_pid, entry_id) DO UPDATE SET
			state = excluded.state,
			at_ns = excluded.at_ns`,
		playlistPID, entryID, state, ns)
	if err != nil {
		return fmt.Errorf("db: storing playlist source entry state: %w", err)
	}
	return nil
}

// DeletePlaylistSourceEntryState drops one entry's per-playlist state.
func (d *DB) DeletePlaylistSourceEntryState(ctx context.Context, playlistPID, entryID string) error {
	_, err := d.w.ExecContext(ctx, `
		DELETE FROM playlist_source_entries WHERE playlist_pid = ? AND entry_id = ?`,
		playlistPID, entryID)
	if err != nil {
		return fmt.Errorf("db: deleting playlist source entry state: %w", err)
	}
	return nil
}

// PlaylistSourceEntry is one entry a download records for its playlist.
type PlaylistSourceEntry struct {
	ID       string
	State    string
	Position int
}

// RecordPlaylistSourceEntries stores the entries a download brings a
// playlist, one with a row already keeping its state and taking the new
// position, as long as the playlist is still bound as the download left
// it: to url at source, as the copy of copyTaskID, "" for a sync. It
// reports whether it is.
func (d *DB) RecordPlaylistSourceEntries(ctx context.Context, playlistPID, copyTaskID, source, url string, entries []PlaylistSourceEntry, ns int64) (bool, error) {
	bound := false
	err := d.playlistSourceTx(ctx, "recording playlist source entries", func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM playlist_source
				WHERE playlist_pid = ? AND copy_task_id = ? AND source = ? AND url = ?)`,
			playlistPID, copyTaskID, source, url).Scan(&bound); err != nil || !bound {
			return err
		}
		for _, e := range entries {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO playlist_source_entries (playlist_pid, entry_id, state, at_ns, position)
				VALUES (?, ?, ?, ?, ?)
				ON CONFLICT (playlist_pid, entry_id) DO UPDATE SET position = excluded.position`,
				playlistPID, e.ID, e.State, ns, e.Position); err != nil {
				return err
			}
		}
		return nil
	})
	return bound, err
}

// PlaylistCopyEntries lists a one-time copy's entries in the source's
// order.
func (d *DB) PlaylistCopyEntries(ctx context.Context, playlistPID string) ([]PlaylistSourceEntry, error) {
	rows, err := d.r.QueryContext(ctx, `
		SELECT entry_id, state, position FROM playlist_source_entries
		WHERE playlist_pid = ? ORDER BY position, entry_id`, playlistPID)
	if err != nil {
		return nil, fmt.Errorf("db: reading playlist copy entries: %w", err)
	}
	defer rows.Close()
	var out []PlaylistSourceEntry
	for rows.Next() {
		var e PlaylistSourceEntry
		if err := rows.Scan(&e.ID, &e.State, &e.Position); err != nil {
			return nil, fmt.Errorf("db: scanning playlist copy entry: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// SetPlaylistCopyEntryState moves one entry of a one-time copy to state,
// unless the playlist was bound to something else since.
func (d *DB) SetPlaylistCopyEntryState(ctx context.Context, playlistPID, copyTaskID, entryID, state string, ns int64) error {
	_, err := d.w.ExecContext(ctx, `
		UPDATE playlist_source_entries SET state = ?, at_ns = ?
		WHERE playlist_pid = ? AND entry_id = ? AND EXISTS (
			SELECT 1 FROM playlist_source WHERE playlist_pid = ? AND copy_task_id = ?)`,
		state, ns, playlistPID, entryID, playlistPID, copyTaskID)
	if err != nil {
		return fmt.Errorf("db: storing playlist copy entry state: %w", err)
	}
	return nil
}
