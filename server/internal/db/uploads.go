package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Upload is one resumable upload session.
type Upload struct {
	ID            string
	UserID        string
	FileName      string
	SizeBytes     int64
	ReceivedBytes int64
	// ReceivedAtNS is when bytes last arrived: the session's creation,
	// then each chunk stored, or one whose bytes arrived and were not kept.
	ReceivedAtNS int64
	MediaType    string
	LibraryPID   string
	// BatchID and BatchPath join the session to an upload batch:
	// BatchPath is the file's directory relative to the picked folder,
	// the auto grouping's clustering hint.
	BatchID       string
	BatchPath     string
	SHA256        string
	State         string
	StagingPath   string
	ReviewEntryID string
	// TrackDoc holds a batch member's parsed review track document
	// (JSON) between completion and batch finalize, so finalization
	// never re-parses or re-fingerprints.
	TrackDoc      string
	DuplicatePID  string
	DuplicateKind string
	// ItemPID links an imported session, one an undo has staged again
	// included, to the catalog item it became, which is what grants the
	// uploader item-scoped editing rights.
	ItemPID string
	// Identify carries the submission's identification choice from
	// session creation to the review entry this session opens.
	Identify bool
	// AcceptBest carries whether that entry takes its best match without
	// review, the same way.
	AcceptBest  bool
	CreatedAtNS int64
	// ExpiresAtNS is when the staged bytes are reclaimed, 0 for never.
	ExpiresAtNS int64
}

const uploadCols = `id, user_id, file_name, size_bytes, received_bytes, received_at_ns,
	media_type, library_pid, batch_id, batch_path, sha256, state, staging_path,
	review_entry_id, track_doc, duplicate_pid, duplicate_kind, item_pid, identify,
	accept_best, created_at_ns, expires_at_ns`

func scanUpload(row interface{ Scan(...any) error }) (Upload, error) {
	var u Upload
	err := row.Scan(&u.ID, &u.UserID, &u.FileName, &u.SizeBytes, &u.ReceivedBytes,
		&u.ReceivedAtNS, &u.MediaType, &u.LibraryPID, &u.BatchID, &u.BatchPath,
		&u.SHA256, &u.State, &u.StagingPath, &u.ReviewEntryID, &u.TrackDoc,
		&u.DuplicatePID, &u.DuplicateKind, &u.ItemPID, &u.Identify, &u.AcceptBest,
		&u.CreatedAtNS, &u.ExpiresAtNS)
	return u, err
}

// InsertUpload stores a new session.
func (d *DB) InsertUpload(ctx context.Context, u Upload) error {
	_, err := d.w.ExecContext(ctx, `
		INSERT INTO uploads (`+uploadCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.ID, u.UserID, u.FileName, u.SizeBytes, u.ReceivedBytes, u.ReceivedAtNS,
		u.MediaType, u.LibraryPID, u.BatchID, u.BatchPath, u.SHA256, u.State,
		u.StagingPath, u.ReviewEntryID, u.TrackDoc, u.DuplicatePID, u.DuplicateKind,
		u.ItemPID, u.Identify, u.AcceptBest, u.CreatedAtNS, u.ExpiresAtNS)
	if err != nil {
		return fmt.Errorf("db: inserting upload: %w", err)
	}
	return nil
}

// UploadByID fetches one session.
func (d *DB) UploadByID(ctx context.Context, id string) (Upload, error) {
	u, err := scanUpload(d.r.QueryRowContext(ctx,
		`SELECT `+uploadCols+` FROM uploads WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Upload{}, ErrNotFound
	}
	if err != nil {
		return Upload{}, fmt.Errorf("db: reading upload: %w", err)
	}
	return u, nil
}

// ContentDuplicateByHash returns the item pid an earlier upload of the same
// byte-identical content resolved to: the most recent session whose sha256
// matches, that reached state, and that itself carried a duplicate item. It
// answers the upload pre-check directly by hash, so a duplicate uploaded any
// time before is caught rather than only within a capped recent window. ok is
// false when no such session exists.
func (d *DB) ContentDuplicateByHash(ctx context.Context, sha, state string) (string, bool, error) {
	var pid string
	err := d.r.QueryRowContext(ctx, `
		SELECT duplicate_pid FROM uploads
		WHERE sha256 = ? AND state = ? AND duplicate_pid != ''
		ORDER BY created_at_ns DESC LIMIT 1`, sha, state).Scan(&pid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("db: content duplicate lookup: %w", err)
	}
	return pid, true, nil
}

// UpdateUpload rewrites a stored session (same id).
func (d *DB) UpdateUpload(ctx context.Context, u Upload) error {
	res, err := d.w.ExecContext(ctx, `
		UPDATE uploads SET received_bytes = ?, state = ?, staging_path = ?,
			review_entry_id = ?, duplicate_pid = ?, duplicate_kind = ?, item_pid = ?,
			expires_at_ns = ?
		WHERE id = ?`,
		u.ReceivedBytes, u.State, u.StagingPath, u.ReviewEntryID, u.DuplicatePID,
		u.DuplicateKind, u.ItemPID, u.ExpiresAtNS, u.ID)
	if err != nil {
		return fmt.Errorf("db: updating upload: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AdvanceUploadReceived moves a receiving session's byte count from one
// value to the next, stamping atNS as when bytes last arrived, and reports
// whether it was still at from.
func (d *DB) AdvanceUploadReceived(ctx context.Context, id string, from, to, atNS int64) (bool, error) {
	res, err := d.w.ExecContext(ctx, `
		UPDATE uploads SET received_bytes = ?, received_at_ns = ?
		WHERE id = ? AND received_bytes = ? AND state = 'receiving'`, to, atNS, id, from)
	if err != nil {
		return false, fmt.Errorf("db: advancing upload: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("db: advancing upload: %w", err)
	}
	return n == 1, nil
}

// TouchUploadReceived records that bytes arrived for a receiving session
// at atNS without being kept, moving the time only forward.
func (d *DB) TouchUploadReceived(ctx context.Context, id string, atNS int64) error {
	_, err := d.w.ExecContext(ctx, `
		UPDATE uploads SET received_at_ns = MAX(received_at_ns, ?)
		WHERE id = ? AND state = 'receiving'`, atNS, id)
	if err != nil {
		return fmt.Errorf("db: touching upload: %w", err)
	}
	return nil
}

// DeleteUpload removes a session row.
func (d *DB) DeleteUpload(ctx context.Context, id string) error {
	res, err := d.w.ExecContext(ctx, `DELETE FROM uploads WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("db: deleting upload: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListUploads pages sessions newest first; userID empty lists everyone
// (administrators). The cursor is the previous page's last
// (created_at_ns, id).
func (d *DB) ListUploads(ctx context.Context, userID string, beforeNS int64, beforeID string, limit int) ([]Upload, error) {
	q := `SELECT ` + uploadCols + ` FROM uploads WHERE 1=1`
	args := []any{}
	if userID != "" {
		q += ` AND user_id = ?`
		args = append(args, userID)
	}
	if beforeID != "" {
		q += ` AND (created_at_ns < ? OR (created_at_ns = ? AND id < ?))`
		args = append(args, beforeNS, beforeNS, beforeID)
	}
	q += ` ORDER BY created_at_ns DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.r.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("db: listing uploads: %w", err)
	}
	defer rows.Close()
	var out []Upload
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, fmt.Errorf("db: scanning upload: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// The reads by entry repeat the entry index's own condition, without
// which SQLite cannot use a partial index and walks every upload.
const uploadsOfEntry = `SELECT ` + uploadCols + ` FROM uploads
	WHERE review_entry_id = ? AND review_entry_id != '' ORDER BY created_at_ns, id`

// duplicateCountsQuery counts the flagged sessions of n entries.
func duplicateCountsQuery(n int) string {
	return `SELECT review_entry_id, COUNT(*) FROM uploads
		WHERE review_entry_id IN (` + strings.Repeat("?,", n-1) + `?) AND review_entry_id != ''
		AND duplicate_pid != '' GROUP BY review_entry_id`
}

// ListUploadsByReviewEntry returns every session linked to one review
// entry, oldest first. The settle and discard paths walk an entry's own
// sessions through this rather than a capped newest-first page of the
// uploader's whole history, which would miss rows past the cap.
func (d *DB) ListUploadsByReviewEntry(ctx context.Context, entryID string) ([]Upload, error) {
	if entryID == "" {
		return nil, nil // '' is the column default, not a real entry
	}
	rows, err := d.r.QueryContext(ctx, uploadsOfEntry, entryID)
	if err != nil {
		return nil, fmt.Errorf("db: listing entry uploads: %w", err)
	}
	defer rows.Close()
	var out []Upload
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, fmt.Errorf("db: scanning upload: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ListUploadsByReviewEntries is ListUploadsByReviewEntry for many entries
// in one read per 500, keyed by entry. An entry with none is absent.
func (d *DB) ListUploadsByReviewEntries(ctx context.Context, entryIDs []string) (map[string][]Upload, error) {
	out := map[string][]Upload{}
	const chunkSize = 500
	for start := 0; start < len(entryIDs); start += chunkSize {
		chunk := entryIDs[start:min(start+chunkSize, len(entryIDs))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := d.r.QueryContext(ctx, `SELECT `+uploadCols+` FROM uploads
			WHERE review_entry_id IN (`+strings.Repeat("?,", len(chunk)-1)+`?) AND review_entry_id != ''
			ORDER BY created_at_ns, id`, args...)
		if err != nil {
			return nil, fmt.Errorf("db: listing entries' uploads: %w", err)
		}
		for rows.Next() {
			u, err := scanUpload(rows)
			if err != nil {
				rows.Close()
				return nil, fmt.Errorf("db: scanning upload: %w", err)
			}
			out[u.ReviewEntryID] = append(out[u.ReviewEntryID], u)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, fmt.Errorf("db: listing entries' uploads: %w", err)
		}
	}
	return out, nil
}

// DuplicateCountsByEntry counts, per review entry, the sessions that
// arrived carrying a duplicate warning; an entry with none is absent.
func (d *DB) DuplicateCountsByEntry(ctx context.Context, entryIDs []string) (map[string]int, error) {
	out := map[string]int{}
	const chunkSize = 500
	for start := 0; start < len(entryIDs); start += chunkSize {
		chunk := entryIDs[start:min(start+chunkSize, len(entryIDs))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := d.r.QueryContext(ctx, duplicateCountsQuery(len(chunk)), args...)
		if err != nil {
			return nil, fmt.Errorf("db: counting entry duplicates: %w", err)
		}
		for rows.Next() {
			var id string
			var n int
			if err := rows.Scan(&id, &n); err != nil {
				rows.Close()
				return nil, fmt.Errorf("db: counting entry duplicates: %w", err)
			}
			out[id] = n
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, fmt.Errorf("db: counting entry duplicates: %w", err)
		}
	}
	return out, nil
}

// UploadOwnsItem reports whether one of the user's sessions produced
// the catalog item, or a grant carried that right to it (a part a kind
// change split out of their book), which grants item-scoped editing
// rights.
func (d *DB) UploadOwnsItem(ctx context.Context, userID, itemPID string) (bool, error) {
	var one int
	err := d.r.QueryRowContext(ctx, `
		SELECT 1 FROM uploads WHERE item_pid = ? AND user_id = ?
		UNION ALL
		SELECT 1 FROM item_grants WHERE item_pid = ? AND user_id = ?
		LIMIT 1`,
		itemPID, userID, itemPID, userID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("db: checking upload ownership: %w", err)
	}
	return true, nil
}

// ownsItemsQuery counts which of n items a user owns by UploadOwnsItem's
// rule. The items go in twice, each time before the user.
func ownsItemsQuery(n int) string {
	in := "(" + strings.Repeat("?,", n-1) + "?)"
	return `SELECT COUNT(*) FROM (
		SELECT item_pid FROM uploads WHERE item_pid IN ` + in + ` AND user_id = ?
		UNION
		SELECT item_pid FROM item_grants WHERE item_pid IN ` + in + ` AND user_id = ?)`
}

// UploadOwnsItems reports whether every one of the items, each named
// once, is the user's by [DB.UploadOwnsItem]'s rule. True for none.
func (d *DB) UploadOwnsItems(ctx context.Context, userID string, itemPIDs []string) (bool, error) {
	if len(itemPIDs) == 0 {
		return true, nil
	}
	args := make([]any, 0, len(itemPIDs)+1)
	for _, pid := range itemPIDs {
		args = append(args, pid)
	}
	args = append(args, userID)
	var n int
	if err := d.r.QueryRowContext(ctx, ownsItemsQuery(len(itemPIDs)), append(args, args...)...).Scan(&n); err != nil {
		return false, fmt.Errorf("db: checking upload ownership: %w", err)
	}
	return n == len(itemPIDs), nil
}

// UploadedItemPIDs reports which of the given catalog items an upload
// session produced. The discovery sweeper asks: a file that arrived
// through the upload pipeline was already reviewed on its way in, and
// the scan that indexes it afterwards must not open a second entry for
// the same audio.
func (d *DB) UploadedItemPIDs(ctx context.Context, itemPIDs []string) (map[string]bool, error) {
	out := make(map[string]bool, len(itemPIDs))
	if len(itemPIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(itemPIDs))
	placeholders := make([]byte, 0, len(itemPIDs)*2)
	for i, pid := range itemPIDs {
		if i > 0 {
			placeholders = append(placeholders, ',')
		}
		placeholders = append(placeholders, '?')
		args = append(args, pid)
	}
	rows, err := d.r.QueryContext(ctx,
		`SELECT item_pid FROM uploads WHERE item_pid IN (`+string(placeholders)+`)
		UNION
		SELECT item_pid FROM item_grants WHERE item_pid IN (`+string(placeholders)+`)`, append(args, args...)...)
	if err != nil {
		return nil, fmt.Errorf("db: listing uploaded items: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var pid string
		if err := rows.Scan(&pid); err != nil {
			return nil, fmt.Errorf("db: listing uploaded items: %w", err)
		}
		out[pid] = true
	}
	return out, rows.Err()
}

// UploadsNaming reports which of the given catalog items an upload that was
// not discarded names: of one taken out of the library, those whose file is
// back in staging, or on its way there.
func (d *DB) UploadsNaming(ctx context.Context, itemPIDs []string) (map[string]bool, error) {
	pids, err := json.Marshal(itemPIDs)
	if err != nil {
		return nil, fmt.Errorf("db: listing items uploads name: %w", err)
	}
	rows, err := d.r.QueryContext(ctx, `SELECT DISTINCT item_pid FROM uploads
		WHERE item_pid IN (SELECT value FROM json_each(?)) AND item_pid != '' AND state != 'discarded'`, string(pids))
	if err != nil {
		return nil, fmt.Errorf("db: listing items uploads name: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var pid string
		if err := rows.Scan(&pid); err != nil {
			return nil, fmt.Errorf("db: listing items uploads name: %w", err)
		}
		out[pid] = true
	}
	return out, rows.Err()
}

// UploadBytesInUse sums the declared sizes of a user's sessions still
// sitting in staging, which is what quota checks charge.
//
// Neither discarded nor imported counts. The quota is a ceiling on
// in-flight footprint - what may wait in staging for a decision - not a
// cap on what an account has contributed, so a session that reached the
// library releases the room it held. Charging imported sessions instead
// made a filled quota permanent: nothing releases them, and deleting the
// item they became does not touch this table. Nor does one an undo staged
// again, which never expires: it was let in once, somebody else may have
// undone it, and an account without the delete right cannot clear it.
func (d *DB) UploadBytesInUse(ctx context.Context, userID string) (int64, error) {
	var n sql.NullInt64
	err := d.r.QueryRowContext(ctx, `
		SELECT SUM(size_bytes) FROM uploads
		WHERE user_id = ? AND state NOT IN ('discarded', 'imported')
			AND NOT (state = 'staged' AND expires_at_ns = 0)`, userID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("db: summing upload use: %w", err)
	}
	return n.Int64, nil
}

// UploadBytesOutstanding sums, across every account, the bytes that
// sessions opened since sinceNS have been promised room for and have
// not yet written.
//
// Free space already accounts for what landed on disk; what it cannot
// see is what is coming. Without this a hundred sessions that each fit
// the volume are each accepted and together overrun it.
//
// sinceNS is what keeps a promise from outliving the transfer that made
// it. A session holds its whole declared size the moment it opens and
// releases it only by finishing or being deleted, so without a bound a
// closed tab five minutes into a 16 GiB upload reserves the rest of it
// for the retention window - a week by default - and a caller who opens
// many and sends nothing reserves the volume out from under every other
// account for as long. The error runs the safe way: a transfer still
// running past the bound stops being counted, which risks admitting
// one upload too many into the reserve, where counting a dead one
// refuses every upload on the server until a janitor sweeps it.
func (d *DB) UploadBytesOutstanding(ctx context.Context, sinceNS int64) (int64, error) {
	var n sql.NullInt64
	err := d.r.QueryRowContext(ctx, `
		SELECT SUM(size_bytes - received_bytes) FROM uploads
		WHERE state = 'receiving' AND size_bytes > received_bytes
		  AND created_at_ns >= ?`, sinceNS).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("db: summing outstanding upload bytes: %w", err)
	}
	return n.Int64, nil
}

// ExpiredUploads returns sessions past their expiry that still hold
// staged bytes, for the janitor to reclaim. Members of a still-open
// batch are exempt: under the default retention this never bites
// (member retention far exceeds the batch window), but the retention
// is operator-configurable and a short one must not let the session
// janitor reap staged members before their batch finalizes. Once the
// batch closes, members return to normal retention.
func (d *DB) ExpiredUploads(ctx context.Context, nowNS int64, limit int) ([]Upload, error) {
	rows, err := d.r.QueryContext(ctx, `
		SELECT `+uploadCols+` FROM uploads
		WHERE expires_at_ns > 0 AND expires_at_ns < ? AND state IN ('receiving', 'staged')
			AND (batch_id = '' OR NOT EXISTS (
				SELECT 1 FROM upload_batches b WHERE b.id = batch_id AND b.state = 'open'))
		ORDER BY expires_at_ns LIMIT ?`, nowNS, limit)
	if err != nil {
		return nil, fmt.Errorf("db: listing expired uploads: %w", err)
	}
	defer rows.Close()
	var out []Upload
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, fmt.Errorf("db: scanning expired upload: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
