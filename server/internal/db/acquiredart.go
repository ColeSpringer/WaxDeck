package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// RecordApprovalArt records the front an approval wrote on an item,
// replacing what an earlier approval recorded.
func (d *DB) RecordApprovalArt(ctx context.Context, itemPID, artHash string) error {
	_, err := d.w.ExecContext(ctx, `
		INSERT INTO approval_art (item_pid, art_hash) VALUES (?, ?)
		ON CONFLICT (item_pid) DO UPDATE SET art_hash = excluded.art_hash`,
		itemPID, artHash)
	if err != nil {
		return fmt.Errorf("db: recording approval art: %w", err)
	}
	return nil
}

// ApprovalArt answers the hash of the front an approval wrote on an
// item; ErrNotFound when none is recorded.
func (d *DB) ApprovalArt(ctx context.Context, itemPID string) (string, error) {
	var hash string
	err := d.r.QueryRowContext(ctx, `SELECT art_hash FROM approval_art WHERE item_pid = ?`, itemPID).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("db: reading approval art: %w", err)
	}
	return hash, nil
}

// DropApprovalArt forgets an approval's front on an item, if the record
// still names that front.
func (d *DB) DropApprovalArt(ctx context.Context, itemPID, artHash string) error {
	if _, err := d.w.ExecContext(ctx, `DELETE FROM approval_art WHERE item_pid = ? AND art_hash = ?`, itemPID, artHash); err != nil {
		return fmt.Errorf("db: dropping approval art: %w", err)
	}
	return nil
}

// ForgetApprovalArt forgets whatever approval front is recorded on an
// item.
func (d *DB) ForgetApprovalArt(ctx context.Context, itemPID string) error {
	if _, err := d.w.ExecContext(ctx, `DELETE FROM approval_art WHERE item_pid = ?`, itemPID); err != nil {
		return fmt.Errorf("db: forgetting approval art: %w", err)
	}
	return nil
}
