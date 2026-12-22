package db

import (
	"context"
	"database/sql"
	"errors"
)

// JobsClearedAt is the end time, in unix nanoseconds, at or before which
// the account no longer lists finished catalog jobs; 0 when it never
// cleared any.
func (d *DB) JobsClearedAt(ctx context.Context, userID string) (int64, error) {
	var ns int64
	err := d.r.QueryRowContext(ctx, `SELECT cleared_at_ns FROM job_clears WHERE user_id = ?`, userID).Scan(&ns)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return ns, err
}

// SetJobsClearedAt records the account's watermark; it never moves back, so
// clears that race land on the newest. The hides the mark covers are dropped
// with it; a newer one stays, or its job would list again.
func (d *DB) SetJobsClearedAt(ctx context.Context, userID string, ns int64) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO job_clears (user_id, cleared_at_ns) VALUES (?,?)
		 ON CONFLICT (user_id) DO UPDATE SET cleared_at_ns = MAX(job_clears.cleared_at_ns, excluded.cleared_at_ns)`,
		userID, ns); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM job_hides WHERE user_id = ?
		 AND ended_ns <= (SELECT cleared_at_ns FROM job_clears WHERE user_id = job_hides.user_id)`,
		userID); err != nil {
		return err
	}
	return tx.Commit()
}

// HideJob takes one ended job, which ended at endedNS, out of the account's
// list; repeating it changes nothing.
func (d *DB) HideJob(ctx context.Context, userID, jobPID string, endedNS int64) error {
	_, err := d.w.ExecContext(ctx,
		`INSERT INTO job_hides (user_id, job_pid, ended_ns) VALUES (?,?,?)
		 ON CONFLICT (user_id, job_pid) DO NOTHING`,
		userID, jobPID, endedNS)
	return err
}

// HiddenJobs are the pids of the jobs the account hid one at a time.
func (d *DB) HiddenJobs(ctx context.Context, userID string) (map[string]bool, error) {
	rows, err := d.r.QueryContext(ctx, `SELECT job_pid FROM job_hides WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var pid string
		if err := rows.Scan(&pid); err != nil {
			return nil, err
		}
		out[pid] = true
	}
	return out, rows.Err()
}
