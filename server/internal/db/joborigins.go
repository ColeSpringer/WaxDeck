package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// JobOrigin is who started a catalog job; Rule is set for a health fix,
// Detail is what settling its end needs that the job does not keep, and
// CancelAsked whether somebody asked the job to cancel (read, never
// inserted).
type JobOrigin struct {
	PID         string
	UserID      string
	Rule        string
	Detail      string
	CreatedAtNS int64
	CancelAsked bool
}

// InsertJobOrigin records who started a job. An origin already there stays,
// but one of no one's, which kept the follow-up of a job that ended first.
func (d *DB) InsertJobOrigin(ctx context.Context, o JobOrigin) error {
	_, err := d.w.ExecContext(ctx, `
		INSERT INTO job_origins (pid, user_id, rule, detail, created_at_ns) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (pid) DO UPDATE SET user_id = excluded.user_id, rule = excluded.rule, detail = excluded.detail
			WHERE job_origins.user_id = '' AND excluded.user_id != ''`,
		o.PID, o.UserID, o.Rule, o.Detail, o.CreatedAtNS)
	if err != nil {
		return fmt.Errorf("db: recording job origin: %w", err)
	}
	return nil
}

// ClaimJobOrigin takes a job's end in hand at nowNS and returns its
// origin, so of two callers settling the same job only one gets it. The
// claim holds until the origin is dropped or a start releases it.
// ErrNotFound when there is none to take.
func (d *DB) ClaimJobOrigin(ctx context.Context, pid string, nowNS int64) (JobOrigin, error) {
	var o JobOrigin
	err := d.w.QueryRowContext(ctx, `
		UPDATE job_origins SET settling_at_ns = ? WHERE pid = ? AND settling_at_ns = 0
		RETURNING pid, user_id, rule, detail, created_at_ns, cancel_asked`, nowNS, pid).Scan(
		&o.PID, &o.UserID, &o.Rule, &o.Detail, &o.CreatedAtNS, &o.CancelAsked)
	if errors.Is(err, sql.ErrNoRows) {
		return JobOrigin{}, ErrNotFound
	}
	if err != nil {
		return JobOrigin{}, fmt.Errorf("db: claiming job origin: %w", err)
	}
	return o, nil
}

// AskJobOriginCancel records on a job's origin that somebody asked the
// job to cancel; a job with no origin has nothing to record.
func (d *DB) AskJobOriginCancel(ctx context.Context, pid string) error {
	if _, err := d.w.ExecContext(ctx, `
		UPDATE job_origins SET cancel_asked = 1 WHERE pid = ?`, pid); err != nil {
		return fmt.Errorf("db: recording a job's cancel: %w", err)
	}
	return nil
}

// ReleaseJobOriginClaims lets go of every job end taken in hand. A start
// calls it before anything settles: each claim it finds was cut short by
// the stop before it, whatever the clock read then or reads now.
func (d *DB) ReleaseJobOriginClaims(ctx context.Context) error {
	if _, err := d.w.ExecContext(ctx, `
		UPDATE job_origins SET settling_at_ns = 0 WHERE settling_at_ns <> 0`); err != nil {
		return fmt.Errorf("db: releasing job origin claims: %w", err)
	}
	return nil
}

// DeleteJobOrigin drops a job's origin and answers the rule it carried;
// ErrNotFound when there was none.
func (d *DB) DeleteJobOrigin(ctx context.Context, pid string) (string, error) {
	var rule string
	err := d.w.QueryRowContext(ctx, `
		DELETE FROM job_origins WHERE pid = ? RETURNING rule`, pid).Scan(&rule)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("db: deleting job origin: %w", err)
	}
	return rule, nil
}

// SettleJobOrigin drops a settled job's origin and, when audit is given,
// records it in the same transaction. An origin already gone writes
// nothing and answers ErrNotFound, so a settle repeated after one landed,
// across a stop or a crash, never records the job twice.
func (d *DB) SettleJobOrigin(ctx context.Context, pid string, audit *AuditEvent) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: settling job origin: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM job_origins WHERE pid = ?`, pid)
	if err != nil {
		return fmt.Errorf("db: settling job origin: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("db: settling job origin: %w", err)
	} else if n == 0 {
		return ErrNotFound
	}
	if audit != nil {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO audit_log (actor_id, actor_name, action, target_kind, target_pid, target_name, detail, created_at_ns)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			audit.ActorID, audit.ActorName, audit.Action, audit.TargetKind, audit.TargetPID, audit.TargetName,
			audit.Detail, audit.CreatedAtNS); err != nil {
			return fmt.Errorf("db: auditing a settled job: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: settling job origin: %w", err)
	}
	return nil
}

// JobOriginGet reads a job's origin without claiming it; ErrNotFound
// when there is none.
func (d *DB) JobOriginGet(ctx context.Context, pid string) (JobOrigin, error) {
	var o JobOrigin
	err := d.r.QueryRowContext(ctx, `
		SELECT pid, user_id, rule, detail, created_at_ns, cancel_asked FROM job_origins WHERE pid = ?`, pid).Scan(
		&o.PID, &o.UserID, &o.Rule, &o.Detail, &o.CreatedAtNS, &o.CancelAsked)
	if errors.Is(err, sql.ErrNoRows) {
		return JobOrigin{}, ErrNotFound
	}
	if err != nil {
		return JobOrigin{}, fmt.Errorf("db: reading job origin: %w", err)
	}
	return o, nil
}

// HasJobOrigin reports whether anyone waits to hear a job ended.
func (d *DB) HasJobOrigin(ctx context.Context, pid string) (bool, error) {
	var n int
	if err := d.r.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM job_origins WHERE pid = ?`, pid).Scan(&n); err != nil {
		return false, fmt.Errorf("db: reading job origin: %w", err)
	}
	return n > 0, nil
}

// JobOriginRules lists the rules whose fix job runs or is being settled.
func (d *DB) JobOriginRules(ctx context.Context) ([]string, error) {
	rows, err := d.r.QueryContext(ctx, `
		SELECT DISTINCT rule FROM job_origins WHERE rule <> '' ORDER BY rule`)
	if err != nil {
		return nil, fmt.Errorf("db: listing fixing rules: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var rule string
		if err := rows.Scan(&rule); err != nil {
			return nil, fmt.Errorf("db: scanning fixing rule: %w", err)
		}
		out = append(out, rule)
	}
	return out, rows.Err()
}

// JobOrigins lists every origin whose job's end is still to be told.
func (d *DB) JobOrigins(ctx context.Context) ([]JobOrigin, error) {
	rows, err := d.r.QueryContext(ctx, `
		SELECT pid, user_id, rule, detail, created_at_ns, cancel_asked FROM job_origins ORDER BY created_at_ns, pid`)
	if err != nil {
		return nil, fmt.Errorf("db: listing job origins: %w", err)
	}
	defer rows.Close()
	var out []JobOrigin
	for rows.Next() {
		var o JobOrigin
		if err := rows.Scan(&o.PID, &o.UserID, &o.Rule, &o.Detail, &o.CreatedAtNS, &o.CancelAsked); err != nil {
			return nil, fmt.Errorf("db: scanning job origin: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
