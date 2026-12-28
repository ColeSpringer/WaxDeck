package db

import (
	"context"
	"encoding/json"
	"fmt"
)

// NoteHandLocks notes that a person locked an item's fields.
func (d *DB) NoteHandLocks(ctx context.Context, itemPID string, fields []string) error {
	names, err := json.Marshal(fields)
	if err != nil {
		return fmt.Errorf("db: noting hand locks: %w", err)
	}
	if _, err := d.w.ExecContext(ctx, `
		INSERT OR IGNORE INTO hand_locks (item_pid, field) SELECT ?, value FROM json_each(?)`, itemPID, string(names)); err != nil {
		return fmt.Errorf("db: noting hand locks: %w", err)
	}
	return nil
}

// DropHandLocks takes the notes off an item's fields.
func (d *DB) DropHandLocks(ctx context.Context, itemPID string, fields []string) error {
	names, err := json.Marshal(fields)
	if err != nil {
		return fmt.Errorf("db: dropping hand locks: %w", err)
	}
	if _, err := d.w.ExecContext(ctx, `
		DELETE FROM hand_locks WHERE item_pid = ? AND field IN (SELECT value FROM json_each(?))`, itemPID, string(names)); err != nil {
		return fmt.Errorf("db: dropping hand locks: %w", err)
	}
	return nil
}

// HandLocks answers the noted fields of each of items that has any.
func (d *DB) HandLocks(ctx context.Context, itemPIDs []string) (map[string][]string, error) {
	pids, err := json.Marshal(itemPIDs)
	if err != nil {
		return nil, fmt.Errorf("db: reading hand locks: %w", err)
	}
	rows, err := d.r.QueryContext(ctx, `
		SELECT item_pid, field FROM hand_locks
		WHERE item_pid IN (SELECT value FROM json_each(?)) ORDER BY item_pid, field`, string(pids))
	if err != nil {
		return nil, fmt.Errorf("db: reading hand locks: %w", err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var pid, field string
		if err := rows.Scan(&pid, &field); err != nil {
			return nil, fmt.Errorf("db: reading hand locks: %w", err)
		}
		out[pid] = append(out[pid], field)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("db: reading hand locks: %w", err)
	}
	return out, nil
}
