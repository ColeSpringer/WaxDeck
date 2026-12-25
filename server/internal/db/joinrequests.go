package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// JoinRequest states, as stored and as the API says them.
const (
	JoinWaiting  = "waiting"
	JoinApproved = "approved"
	JoinDeclined = "declined"
)

// JoinRequest is somebody who asked to join. PasswordHash is what they
// chose to sign in with, empty for one who came by single sign-on, whose
// identity Provider and Subject name, and once approved.
type JoinRequest struct {
	ID           string
	Username     string
	DisplayName  string
	PasswordHash string
	Note         string
	Provider     string
	Subject      string
	Email        string
	State        string
	Reason       string
	// UserID is the account it became, once approved.
	UserID      string
	DecidedBy   string
	CreatedAtNS int64
	DecidedAtNS int64
}

// ErrJoinRequestsFull reports that as many requests wait as may.
var ErrJoinRequestsFull = errors.New("db: as many requests to join wait as may")

const joinRequestCols = `id, username, display_name, password_hash, note, provider, subject, email,
	state, reason, COALESCE(user_id, ''), decided_by, created_at_ns, decided_at_ns`

func scanJoinRequest(row interface{ Scan(...any) error }) (JoinRequest, error) {
	var r JoinRequest
	err := row.Scan(&r.ID, &r.Username, &r.DisplayName, &r.PasswordHash, &r.Note, &r.Provider, &r.Subject,
		&r.Email, &r.State, &r.Reason, &r.UserID, &r.DecidedBy, &r.CreatedAtNS, &r.DecidedAtNS)
	if errors.Is(err, sql.ErrNoRows) {
		return JoinRequest{}, ErrNotFound
	}
	if err != nil {
		return JoinRequest{}, fmt.Errorf("db: reading join request: %w", err)
	}
	return r, nil
}

// InsertJoinRequest stores a waiting request, whose outcome the secret
// behind secretHash reads, nil for none yet. A name an account or another
// waiting request has is ErrConflict; ErrJoinRequestsFull when limit (0
// for none) wait already; ErrIdentityLinked when the identity has a
// request.
func (d *DB) InsertJoinRequest(ctx context.Context, r JoinRequest, secretHash []byte, limit int) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: inserting join request: %w", err)
	}
	defer tx.Rollback()
	var taken bool
	var waiting int
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM users WHERE username_ci = ?),
			(SELECT COUNT(*) FROM join_requests WHERE state = 'waiting')`,
		strings.ToLower(r.Username)).Scan(&taken, &waiting); err != nil {
		return fmt.Errorf("db: inserting join request: %w", err)
	}
	switch {
	case taken:
		return ErrConflict
	case limit > 0 && waiting >= limit:
		return ErrJoinRequestsFull
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO join_requests (id, username, username_ci, display_name, password_hash, note,
			provider, subject, email, created_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Username, strings.ToLower(r.Username), r.DisplayName, r.PasswordHash, r.Note,
		r.Provider, r.Subject, r.Email, r.CreatedAtNS); err != nil {
		switch {
		case isUniqueViolation(err) && strings.Contains(err.Error(), "provider"):
			return ErrIdentityLinked
		case isUniqueViolation(err):
			return ErrConflict
		}
		return fmt.Errorf("db: inserting join request: %w", err)
	}
	if secretHash != nil {
		if err := addJoinRequestSecret(ctx, tx, r.ID, secretHash); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: inserting join request: %w", err)
	}
	return nil
}

// JoinRequestByID reads one request.
func (d *DB) JoinRequestByID(ctx context.Context, id string) (JoinRequest, error) {
	return scanJoinRequest(d.r.QueryRowContext(ctx,
		`SELECT `+joinRequestCols+` FROM join_requests WHERE id = ?`, id))
}

// JoinRequestBySecret reads the request a status secret was given for.
func (d *DB) JoinRequestBySecret(ctx context.Context, secretHash []byte) (JoinRequest, error) {
	return scanJoinRequest(d.r.QueryRowContext(ctx,
		`SELECT `+joinRequestCols+` FROM join_requests
		WHERE id = (SELECT request_id FROM join_request_secrets WHERE secret_hash = ?)`, secretHash))
}

// JoinRequestByIdentity reads the request of a single sign-on identity.
func (d *DB) JoinRequestByIdentity(ctx context.Context, provider, subject string) (JoinRequest, error) {
	return scanJoinRequest(d.r.QueryRowContext(ctx,
		`SELECT `+joinRequestCols+` FROM join_requests WHERE provider = ? AND provider <> '' AND subject = ?`,
		provider, subject))
}

// JoinRequestByUsername reads the request a sign-in under a name no
// account has may be of: the waiting one, else the last declined.
func (d *DB) JoinRequestByUsername(ctx context.Context, username string) (JoinRequest, error) {
	return scanJoinRequest(d.r.QueryRowContext(ctx, `
		SELECT `+joinRequestCols+` FROM join_requests
		WHERE username_ci = ? AND state IN ('waiting', 'declined') AND password_hash <> ''
		ORDER BY state = 'waiting' DESC, decided_at_ns DESC, id DESC LIMIT 1`, strings.ToLower(username)))
}

// WaitingJoinRequests pages the requests that wait, oldest first. The
// cursor is the previous page's last (CreatedAtNS, ID); zero values start
// at the head.
func (d *DB) WaitingJoinRequests(ctx context.Context, afterNS int64, afterID string, limit int) ([]JoinRequest, error) {
	return d.joinRequests(ctx, `
		SELECT `+joinRequestCols+` FROM join_requests
		WHERE state = 'waiting' AND (created_at_ns, id) > (?, ?)
		ORDER BY created_at_ns, id LIMIT ?`, afterNS, afterID, limit)
}

// DeclinedJoinRequests pages the declined ones, the last decided first.
// The cursor is the previous page's last (DecidedAtNS, ID); an empty id
// starts at the head.
func (d *DB) DeclinedJoinRequests(ctx context.Context, beforeNS int64, beforeID string, limit int) ([]JoinRequest, error) {
	return d.joinRequests(ctx, `
		SELECT `+joinRequestCols+` FROM join_requests
		WHERE state = 'declined' AND (? = '' OR (decided_at_ns, id) < (?, ?))
		ORDER BY decided_at_ns DESC, id DESC LIMIT ?`, beforeID, beforeNS, beforeID, limit)
}

func (d *DB) joinRequests(ctx context.Context, q string, args ...any) ([]JoinRequest, error) {
	rows, err := d.r.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("db: listing join requests: %w", err)
	}
	defer rows.Close()
	var out []JoinRequest
	for rows.Next() {
		r, err := scanJoinRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountWaitingJoinRequests counts the requests that wait.
func (d *DB) CountWaitingJoinRequests(ctx context.Context) (int, error) {
	var n int
	err := d.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM join_requests WHERE state = 'waiting'`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("db: counting join requests: %w", err)
	}
	return n, nil
}

// maxJoinRequestSecrets is how many pages one person follows their request
// on: past it the oldest secret stops answering.
const maxJoinRequestSecrets = 20

// AddJoinRequestSecret gives a request one more status secret.
func (d *DB) AddJoinRequestSecret(ctx context.Context, id string, secretHash []byte) error {
	return addJoinRequestSecret(ctx, d.w, id, secretHash)
}

func addJoinRequestSecret(ctx context.Context, w execer, id string, secretHash []byte) error {
	if _, err := w.ExecContext(ctx,
		`INSERT INTO join_request_secrets (request_id, secret_hash) VALUES (?, ?)`, id, secretHash); err != nil {
		return fmt.Errorf("db: adding a join request's secret: %w", err)
	}
	if _, err := w.ExecContext(ctx, `
		DELETE FROM join_request_secrets WHERE request_id = ?1 AND id NOT IN (
			SELECT id FROM join_request_secrets WHERE request_id = ?1 ORDER BY id DESC LIMIT ?2)`,
		id, maxJoinRequestSecrets); err != nil {
		return fmt.Errorf("db: adding a join request's secret: %w", err)
	}
	return nil
}

// AddToJoinRequest stores what the person of a waiting request said since:
// a name and a note, each where they gave one.
func (d *DB) AddToJoinRequest(ctx context.Context, id, displayName, note string) error {
	if _, err := d.w.ExecContext(ctx, `
		UPDATE join_requests SET display_name = COALESCE(NULLIF(?, ''), display_name),
			note = COALESCE(NULLIF(?, ''), note)
		WHERE id = ? AND state = 'waiting'`, displayName, note, id); err != nil {
		return fmt.Errorf("db: adding to a join request: %w", err)
	}
	return nil
}

// DeclineJoinRequest declines a waiting request; ErrRequestDecided when it
// does not wait.
func (d *DB) DeclineJoinRequest(ctx context.Context, id, by, reason string) error {
	res, err := d.w.ExecContext(ctx, `
		UPDATE join_requests SET state = 'declined', decided_by = ?, reason = ?, decided_at_ns = ?
		WHERE id = ? AND state = 'waiting'`, by, reason, time.Now().UnixNano(), id)
	if err != nil {
		return fmt.Errorf("db: declining join request: %w", err)
	}
	if requireRow(res) != nil {
		return ErrRequestDecided
	}
	return nil
}

// PruneJoinRequests drops the requests decided before ns.
func (d *DB) PruneJoinRequests(ctx context.Context, ns int64) (int64, error) {
	res, err := d.w.ExecContext(ctx,
		`DELETE FROM join_requests WHERE state <> 'waiting' AND decided_at_ns < ?`, ns)
	if err != nil {
		return 0, fmt.Errorf("db: pruning join requests: %w", err)
	}
	return res.RowsAffected()
}
