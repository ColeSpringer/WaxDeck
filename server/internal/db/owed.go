package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// What an approval can owe an item.
const (
	OwedCover   = "cover"
	OwedCredits = "credits"
)

// OwedLookup is one thing an approval still owes an item (see the table).
type OwedLookup struct {
	ItemPID     string
	What        string
	EntryID     string
	ReleaseMBID string
	AlbumMBID   string
	// Attempts counts the tries that asked a source and got no answer.
	Attempts    int
	NextAtNS    int64
	LastSource  string
	LastError   string
	CreatedAtNS int64
}

const owedCols = `item_pid, what, entry_id, release_mbid, album_mbid, attempts, next_at_ns, last_source, last_error, created_at_ns`

func oweLookup(ctx context.Context, x execer, o OwedLookup) error {
	_, err := x.ExecContext(ctx, `INSERT OR REPLACE INTO owed_lookups (`+owedCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.ItemPID, o.What, o.EntryID, o.ReleaseMBID, o.AlbumMBID, o.Attempts, o.NextAtNS, o.LastSource, o.LastError, o.CreatedAtNS)
	if err != nil {
		return fmt.Errorf("db: recording an owed lookup: %w", err)
	}
	return nil
}

func dropOwedOf(ctx context.Context, x execer, entryID string) error {
	if _, err := x.ExecContext(ctx, `DELETE FROM owed_lookups WHERE entry_id = ?`, entryID); err != nil {
		return fmt.Errorf("db: dropping what an approval owes: %w", err)
	}
	return nil
}

// OwedLookups lists what is owed of one kind, the soonest due first.
func (d *DB) OwedLookups(ctx context.Context, what string) ([]OwedLookup, error) {
	return d.owedLookups(ctx, `WHERE what = ? ORDER BY next_at_ns, created_at_ns, item_pid`, what)
}

// OwedLookupsOf lists what the approvals of entryIDs owe of one kind.
func (d *DB) OwedLookupsOf(ctx context.Context, what string, entryIDs ...string) ([]OwedLookup, error) {
	if len(entryIDs) == 0 {
		return nil, nil
	}
	args := []any{what}
	for _, id := range entryIDs {
		args = append(args, id)
	}
	return d.owedLookups(ctx, `WHERE what = ? AND entry_id IN (?`+strings.Repeat(", ?", len(entryIDs)-1)+`)
		ORDER BY entry_id, next_at_ns, item_pid`, args...)
}

func (d *DB) owedLookups(ctx context.Context, where string, args ...any) ([]OwedLookup, error) {
	rows, err := d.r.QueryContext(ctx, `SELECT `+owedCols+` FROM owed_lookups `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("db: listing owed lookups: %w", err)
	}
	defer rows.Close()
	var out []OwedLookup
	for rows.Next() {
		var o OwedLookup
		if err := rows.Scan(&o.ItemPID, &o.What, &o.EntryID, &o.ReleaseMBID, &o.AlbumMBID, &o.Attempts,
			&o.NextAtNS, &o.LastSource, &o.LastError, &o.CreatedAtNS); err != nil {
			return nil, fmt.Errorf("db: scanning owed lookups: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// OwesLookup reports whether o's approval still owes it.
func (d *DB) OwesLookup(ctx context.Context, o OwedLookup) (bool, error) {
	var n int
	err := d.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM owed_lookups WHERE item_pid = ? AND what = ? AND entry_id = ?`,
		o.ItemPID, o.What, o.EntryID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("db: reading an owed lookup: %w", err)
	}
	return n > 0, nil
}

// PutOffOwedLookup sets when o is asked again and what its last try came
// to, where the approval that owed it still does.
func (d *DB) PutOffOwedLookup(ctx context.Context, o OwedLookup) error {
	_, err := d.w.ExecContext(ctx, `UPDATE owed_lookups SET attempts = ?, next_at_ns = ?, last_source = ?, last_error = ?
		WHERE item_pid = ? AND what = ? AND entry_id = ?`,
		o.Attempts, o.NextAtNS, o.LastSource, o.LastError, o.ItemPID, o.What, o.EntryID)
	if err != nil {
		return fmt.Errorf("db: putting off an owed lookup: %w", err)
	}
	return nil
}

// HastenOwedLookups has what the items are owed of one kind due now.
func (d *DB) HastenOwedLookups(ctx context.Context, what string, itemPIDs []string) error {
	now := time.Now().UnixNano()
	for chunk := range slices.Chunk(itemPIDs, fetchQueueChunk) {
		args := []any{now, what, now}
		for _, pid := range chunk {
			args = append(args, pid)
		}
		if _, err := d.w.ExecContext(ctx, `UPDATE owed_lookups SET next_at_ns = ? WHERE what = ? AND next_at_ns > ?
			AND item_pid IN (?`+strings.Repeat(", ?", len(chunk)-1)+`)`, args...); err != nil {
			return fmt.Errorf("db: hastening owed lookups: %w", err)
		}
	}
	return nil
}

// DropOwedLookup ends what entryID's approval owes an item of one kind.
func (d *DB) DropOwedLookup(ctx context.Context, what, itemPID, entryID string) error {
	if _, err := d.w.ExecContext(ctx, `DELETE FROM owed_lookups WHERE item_pid = ? AND what = ? AND entry_id = ?`,
		itemPID, what, entryID); err != nil {
		return fmt.Errorf("db: dropping an owed lookup: %w", err)
	}
	return nil
}

// ForgetOwedLookup ends whatever an item is owed of one kind, and answers the
// approval that owed it, "" for none.
func (d *DB) ForgetOwedLookup(ctx context.Context, what, itemPID string) (entryID string, err error) {
	err = d.w.QueryRowContext(ctx, `DELETE FROM owed_lookups WHERE item_pid = ? AND what = ? RETURNING entry_id`, itemPID, what).Scan(&entryID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("db: forgetting an owed lookup: %w", err)
	}
	return entryID, nil
}

// SwapDecidedPayload is SwapDecidedSnapshot for the entry's payload.
func (d *DB) SwapDecidedPayload(ctx context.Context, id, was, now string) (bool, error) {
	res, err := d.w.ExecContext(ctx, `UPDATE review_entries SET payload = ?
		WHERE id = ? AND status IN ('applied', 'auto-applied') AND payload = ?`, now, id, was)
	if err != nil {
		return false, fmt.Errorf("db: writing a decided entry's payload: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// DropOwedOf ends everything entryID's approval owes.
func (d *DB) DropOwedOf(ctx context.Context, entryID string) error {
	return dropOwedOf(ctx, d.w, entryID)
}
