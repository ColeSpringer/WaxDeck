package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Invite is one invite's record. Only its token's hash is stored; the
// token itself is shown once, when it is made. Perms is the permission
// preset as raw JSON (empty means the defaults), LibraryGrants the
// granted-library pids as a JSON array; both shapes belong to the service
// layer.
type Invite struct {
	ID               string
	TokenHash        []byte
	Note             string
	Roles            []string
	LibraryAccess    string
	LibraryGrants    string
	Perms            string
	UploadEnabled    bool
	UploadQuotaBytes int64
	MaxUses          int
	UsedCount        int
	Revoked          bool
	// MakerGone says that whoever made it is no enabled administrator any
	// more, which stops it: an invite is their word.
	MakerGone bool
	// LifetimeDays is how long a new link of it works, 0 for good.
	LifetimeDays int
	ExpiresAtNS  int64
	CreatedByID  string
	CreatedBy    string
	CreatedAtNS  int64
	// Joined is who joined by it, oldest first; ListInvites fills it.
	Joined []InviteJoin
}

// InviteJoin is somebody who joined by an invite, under the name they
// took. UserID is empty once their account is gone.
type InviteJoin struct {
	Username   string
	UserID     string
	JoinedAtNS int64
}

const inviteCols = `id, token_hash, note, roles, library_access, library_grants, perms,
	upload_enabled, upload_quota_bytes, max_uses, used_count, revoked,
	lifetime_days, expires_at_ns, created_by_id, created_by, created_at_ns`

// usesLeft and liveInvite match invites that still make accounts, the
// second at a time given as its one argument, and vouchedFor the ones
// whose maker is an enabled administrator.
const (
	usesLeft   = `(max_uses = 0 OR used_count < max_uses)`
	vouchedFor = `EXISTS (SELECT 1 FROM users WHERE users.id = invites.created_by_id AND ` + enabledAdminPredicate + `)`
	liveInvite = `revoked = 0 AND (expires_at_ns = 0 OR expires_at_ns > ?) AND ` + usesLeft + ` AND ` + vouchedFor
)

// selectInvites reads what scanInvite takes.
const selectInvites = `SELECT ` + inviteCols + `, NOT ` + vouchedFor + ` FROM invites `

func scanInvite(row interface{ Scan(...any) error }) (Invite, error) {
	var iv Invite
	var roles string
	err := row.Scan(&iv.ID, &iv.TokenHash, &iv.Note, &roles, &iv.LibraryAccess,
		&iv.LibraryGrants, &iv.Perms, &iv.UploadEnabled, &iv.UploadQuotaBytes,
		&iv.MaxUses, &iv.UsedCount, &iv.Revoked, &iv.LifetimeDays, &iv.ExpiresAtNS,
		&iv.CreatedByID, &iv.CreatedBy, &iv.CreatedAtNS, &iv.MakerGone)
	if errors.Is(err, sql.ErrNoRows) {
		return Invite{}, ErrNotFound
	}
	if err != nil {
		return Invite{}, fmt.Errorf("db: reading invite: %w", err)
	}
	iv.Roles = splitRoles(roles)
	return iv, nil
}

// InsertInvite stores a new invite.
func (d *DB) InsertInvite(ctx context.Context, iv Invite) error {
	_, err := d.w.ExecContext(ctx, `
		INSERT INTO invites (`+inviteCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		iv.ID, iv.TokenHash, iv.Note, joinRoles(iv.Roles), iv.LibraryAccess,
		iv.LibraryGrants, iv.Perms, iv.UploadEnabled, iv.UploadQuotaBytes,
		iv.MaxUses, iv.UsedCount, iv.Revoked, iv.LifetimeDays, iv.ExpiresAtNS,
		iv.CreatedByID, iv.CreatedBy, iv.CreatedAtNS)
	if err != nil {
		return fmt.Errorf("db: inserting invite: %w", err)
	}
	return nil
}

// ListInvites returns every invite, newest first, with who joined by it.
func (d *DB) ListInvites(ctx context.Context) ([]Invite, error) {
	return d.invitesWhere(ctx, "")
}

// InviteByID reads one invite, with who joined by it.
func (d *DB) InviteByID(ctx context.Context, id string) (Invite, error) {
	found, err := d.invitesWhere(ctx, id)
	if err != nil {
		return Invite{}, err
	}
	if len(found) == 0 {
		return Invite{}, ErrNotFound
	}
	return found[0], nil
}

// invitesWhere reads every invite, or the one with id.
func (d *DB) invitesWhere(ctx context.Context, id string) ([]Invite, error) {
	rows, err := d.r.QueryContext(ctx,
		selectInvites+`WHERE ? IN ('', id) ORDER BY created_at_ns DESC, id DESC`, id)
	if err != nil {
		return nil, fmt.Errorf("db: listing invites: %w", err)
	}
	defer rows.Close()
	var out []Invite
	at := map[string]int{}
	for rows.Next() {
		iv, err := scanInvite(rows)
		if err != nil {
			return nil, err
		}
		at[iv.ID] = len(out)
		out = append(out, iv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("db: listing invites: %w", err)
	}
	joins, err := d.r.QueryContext(ctx, `
		SELECT r.invite_id, r.username, COALESCE(u.id, ''), r.joined_at_ns
		FROM invite_redemptions r LEFT JOIN users u ON u.id = r.user_id
		WHERE ? IN ('', r.invite_id) ORDER BY r.id`, id)
	if err != nil {
		return nil, fmt.Errorf("db: listing who joined: %w", err)
	}
	defer joins.Close()
	for joins.Next() {
		var invite string
		var j InviteJoin
		if err := joins.Scan(&invite, &j.Username, &j.UserID, &j.JoinedAtNS); err != nil {
			return nil, fmt.Errorf("db: listing who joined: %w", err)
		}
		if i, ok := at[invite]; ok {
			out[i].Joined = append(out[i].Joined, j)
		}
	}
	return out, joins.Err()
}

// InviteByToken reads the invite a token is of, whatever its state.
func (d *DB) InviteByToken(ctx context.Context, tokenHash []byte) (Invite, error) {
	return scanInvite(d.r.QueryRowContext(ctx, selectInvites+`WHERE token_hash = ?`, tokenHash))
}

// JoinedByInvite reports whether the account under username was made by
// the invite a token is of.
func (d *DB) JoinedByInvite(ctx context.Context, tokenHash []byte, username string) (bool, error) {
	var did bool
	err := d.r.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM invites i
			JOIN invite_redemptions r ON r.invite_id = i.id
			JOIN users u ON u.id = r.user_id
			WHERE i.token_hash = ? AND u.username_ci = ?)`, tokenHash, strings.ToLower(username)).Scan(&did)
	if err != nil {
		return false, fmt.Errorf("db: reading who joined: %w", err)
	}
	return did, nil
}

// SetInviteLife stores how often an invite may be used, how long a link of
// it works and when this one stops; ErrConflict on a revoked one, or one
// whose maker is gone.
func (d *DB) SetInviteLife(ctx context.Context, id string, maxUses, lifetimeDays int, expiresAtNS int64) error {
	return d.changeInvite(ctx, id, `
		UPDATE invites SET max_uses = ?, lifetime_days = ?, expires_at_ns = ? WHERE id = ? AND revoked = 0 AND `+vouchedFor,
		maxUses, lifetimeDays, expiresAtNS, id)
}

// ReissueInvite gives an invite another token, which works until
// expiresAtNS (0 for good); ErrConflict on one that is revoked or used up,
// or whose maker is gone.
func (d *DB) ReissueInvite(ctx context.Context, id string, tokenHash []byte, expiresAtNS int64) error {
	return d.changeInvite(ctx, id, `
		UPDATE invites SET token_hash = ?, expires_at_ns = ? WHERE id = ? AND revoked = 0 AND `+usesLeft+` AND `+vouchedFor,
		tokenHash, expiresAtNS, id)
}

// changeInvite runs a guarded update of one invite: ErrNotFound where
// there is none, ErrConflict where the guard refused it.
func (d *DB) changeInvite(ctx context.Context, id, stmt string, args ...any) error {
	res, err := d.w.ExecContext(ctx, stmt, args...)
	if err != nil {
		return fmt.Errorf("db: changing invite: %w", err)
	}
	if requireRow(res) == nil {
		return nil
	}
	var there bool
	if err := d.r.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM invites WHERE id = ?)`, id).Scan(&there); err != nil {
		return fmt.Errorf("db: changing invite: %w", err)
	}
	if !there {
		return ErrNotFound
	}
	return ErrConflict
}

// RevokeInvite marks the invite revoked; ErrNotFound when absent.
func (d *DB) RevokeInvite(ctx context.Context, id string) error {
	res, err := d.w.ExecContext(ctx, `UPDATE invites SET revoked = 1 WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("db: revoking invite: %w", err)
	}
	return requireRow(res)
}

// DeleteInvite removes the invite and the record of who joined by it.
func (d *DB) DeleteInvite(ctx context.Context, id string) error {
	res, err := d.w.ExecContext(ctx, `DELETE FROM invites WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("db: deleting invite: %w", err)
	}
	return requireRow(res)
}

// UsedUp reports whether the invite made as many accounts as it may.
func (iv Invite) UsedUp() bool { return iv.MaxUses > 0 && iv.UsedCount >= iv.MaxUses }

// Expired reports whether the invite's link has stopped working at now.
func (iv Invite) Expired(now time.Time) bool {
	return iv.ExpiresAtNS != 0 && iv.ExpiresAtNS <= now.UnixNano()
}
