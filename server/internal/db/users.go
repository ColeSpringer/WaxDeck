package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// User is one account row. Roles is stored comma-separated and exposed
// as a slice; LibraryAccess is "all" or "granted" (grants live in
// library_grants). PasswordHash is empty for accounts without local
// login (OIDC-provisioned accounts that never set a password).
type User struct {
	ID            string
	Username      string
	DisplayName   string
	PasswordHash  string
	Roles         []string
	Disabled      bool
	LibraryAccess string
	WaxbinUserPID string
	// UploadEnabled grants the upload surface; UploadQuotaBytes caps the
	// account's live uploads (0 means no per-user cap).
	UploadEnabled    bool
	UploadQuotaBytes int64
	// Granular permission toggles. Administrators implicitly hold every
	// permission; these govern everyone else.
	PermDownload      bool
	PermDelete        bool
	PermExplicit      bool
	PermSharedOutputs bool
	PermPodcasts      bool
	// MaxTranscodeKbps caps the account's transcode bitrate (0 means the
	// server default applies).
	MaxTranscodeKbps int64
	// MaxServeKbps caps what the account's downloads get together (0 means
	// the server default applies).
	MaxServeKbps int64
	// TagRules is the account's tag allow/deny document as raw JSON
	// (empty means no rules); its shape belongs to the service layer.
	TagRules  string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Identity is one linked OIDC identity.
type Identity struct {
	UserID   string
	Provider string
	Subject  string
	Email    string
}

// ErrNotFound reports a missing row. Callers translate it to their own
// error taxonomy.
var ErrNotFound = errors.New("db: not found")

// ErrConflict reports a uniqueness violation (taken username, replayed
// insert).
var ErrConflict = errors.New("db: conflict")

const userCols = "id, username, display_name, password_hash, roles, disabled, library_access, waxbin_user_pid, upload_enabled, upload_quota_bytes, perm_download, perm_delete, perm_explicit, perm_shared_outputs, perm_podcasts, max_transcode_kbps, max_serve_kbps, tag_rules, created_at_ns, updated_at_ns"

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var roles string
	var created, updated int64
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &roles,
		&u.Disabled, &u.LibraryAccess, &u.WaxbinUserPID, &u.UploadEnabled,
		&u.UploadQuotaBytes, &u.PermDownload, &u.PermDelete,
		&u.PermExplicit, &u.PermSharedOutputs, &u.PermPodcasts,
		&u.MaxTranscodeKbps, &u.MaxServeKbps, &u.TagRules, &created, &updated)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	u.Roles = splitRoles(roles)
	u.CreatedAt = time.Unix(0, created).UTC()
	u.UpdatedAt = time.Unix(0, updated).UTC()
	return &u, nil
}

func splitRoles(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func joinRoles(roles []string) string { return strings.Join(roles, ",") }

// ErrNameAskedFor reports a name somebody waiting to join has asked for.
var ErrNameAskedFor = errors.New("db: the name is asked for by a waiting request")

// ErrInviteSpent reports an invite no account can be made by any more.
var ErrInviteSpent = errors.New("db: the invite is spent")

// ErrRequestDecided reports a request to join that is no longer there to
// decide.
var ErrRequestDecided = errors.New("db: the request is decided")

// ErrIdentityLinked reports a single sign-on identity another account has.
var ErrIdentityLinked = errors.New("db: the identity is linked")

// NewUser is an account to store with what comes with it, all of it or
// none.
type NewUser struct {
	User *User
	// Grants are the library pids of granted access.
	Grants []string
	// Identity is the single sign-on identity it signs in with, whose
	// UserID is filled in.
	Identity *Identity
	// OnlyIfNoAdmin is the bootstrap door: the insert applies only while no
	// enabled administrator exists, so of two concurrent bootstraps with
	// different usernames, which would both pass a separate count, one
	// succeeds and the other is ErrConflict.
	OnlyIfNoAdmin bool
	// InviteID is the invite it joins by, which gives up one use.
	InviteID string
	// RequestID is the request to join it answers, and DecidedBy who
	// approved it.
	RequestID, DecidedBy string
}

// CreateUser stores a new account. A name another account has is
// ErrConflict, one somebody else is waiting with ErrNameAskedFor.
func (d *DB) CreateUser(ctx context.Context, n NewUser) error {
	u := n.User
	now := time.Now().UnixNano()
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if n.InviteID != "" {
		res, err := tx.ExecContext(ctx,
			`UPDATE invites SET used_count = used_count + 1 WHERE id = ? AND `+liveInvite, n.InviteID, now)
		if err != nil {
			return err
		}
		if requireRow(res) != nil {
			return ErrInviteSpent
		}
	}
	guard, refused := `NOT EXISTS (SELECT 1 FROM join_requests WHERE state = 'waiting' AND username_ci = ? AND id <> ?)`, ErrNameAskedFor
	args := []any{
		u.ID, u.Username, strings.ToLower(u.Username), u.DisplayName, u.PasswordHash,
		joinRoles(u.Roles), u.Disabled, u.LibraryAccess, u.WaxbinUserPID, u.UploadEnabled,
		u.UploadQuotaBytes, u.PermDownload, u.PermDelete, u.PermExplicit,
		u.PermSharedOutputs, u.PermPodcasts, u.MaxTranscodeKbps, u.MaxServeKbps, u.TagRules, now, now,
	}
	if n.OnlyIfNoAdmin {
		guard, refused = `NOT EXISTS (SELECT 1 FROM users WHERE `+enabledAdminPredicate+`)`, ErrConflict
	} else {
		args = append(args, strings.ToLower(u.Username), n.RequestID)
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO users (id, username, username_ci, display_name, password_hash, roles,
		                   disabled, library_access, waxbin_user_pid, upload_enabled,
		                   upload_quota_bytes, perm_download, perm_delete,
		                   perm_explicit, perm_shared_outputs, perm_podcasts,
		                   max_transcode_kbps, max_serve_kbps, tag_rules, created_at_ns, updated_at_ns)
		SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,? WHERE `+guard, args...)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	}
	if requireRow(res) != nil {
		return refused
	}
	if err := insertGrants(ctx, tx, u.ID, n.Grants); err != nil {
		return err
	}
	if n.Identity != nil {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO identities (user_id, provider, subject, email, created_at_ns) VALUES (?,?,?,?,?)`,
			u.ID, n.Identity.Provider, n.Identity.Subject, n.Identity.Email, now); err != nil {
			if isUniqueViolation(err) {
				return ErrIdentityLinked
			}
			return err
		}
	}
	if n.InviteID != "" {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO invite_redemptions (invite_id, user_id, username, joined_at_ns) VALUES (?,?,?,?)`,
			n.InviteID, u.ID, u.Username, now); err != nil {
			return err
		}
	}
	if n.RequestID != "" {
		res, err := tx.ExecContext(ctx, `
			UPDATE join_requests SET state = 'approved', username = ?, username_ci = ?, user_id = ?,
				decided_by = ?, decided_at_ns = ?, reason = '', password_hash = ''
			WHERE id = ? AND state <> 'approved'`,
			u.Username, strings.ToLower(u.Username), u.ID, n.DecidedBy, now, n.RequestID)
		if err != nil {
			return err
		}
		if requireRow(res) != nil {
			return ErrRequestDecided
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	u.CreatedAt = time.Unix(0, now).UTC()
	u.UpdatedAt = u.CreatedAt
	return nil
}

// NameFree says why a new account cannot have a name: ErrConflict when
// another account has it, ErrNameAskedFor when a waiting request other than
// exceptRequest does, nil when it can.
func (d *DB) NameFree(ctx context.Context, username, exceptRequest string) error {
	var taken, asked bool
	if err := d.r.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM users WHERE username_ci = ?1),
			EXISTS (SELECT 1 FROM join_requests WHERE state = 'waiting' AND username_ci = ?1 AND id <> ?2)`,
		strings.ToLower(username), exceptRequest).Scan(&taken, &asked); err != nil {
		return err
	}
	switch {
	case taken:
		return ErrConflict
	case asked:
		return ErrNameAskedFor
	}
	return nil
}

// UserByID fetches one account.
func (d *DB) UserByID(ctx context.Context, id string) (*User, error) {
	return scanUser(d.r.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

// UserByUsername fetches one account by case-insensitive username.
func (d *DB) UserByUsername(ctx context.Context, username string) (*User, error) {
	return scanUser(d.r.QueryRowContext(ctx,
		`SELECT `+userCols+` FROM users WHERE username_ci = ?`, strings.ToLower(username)))
}

// enabledAdminPredicate matches enabled admin rows; the roles column is
// comma-separated.
const enabledAdminPredicate = `disabled = 0 AND (','||roles||',') LIKE '%,admin,%'`

// CountEnabledAdmins counts enabled admin accounts.
func (d *DB) CountEnabledAdmins(ctx context.Context) (int, error) {
	var n int
	err := d.r.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users WHERE `+enabledAdminPredicate).Scan(&n)
	return n, err
}

// EnabledAdminIDs lists enabled administrator ids, for fan-out of
// curation events to everyone who can see the shared surfaces.
func (d *DB) EnabledAdminIDs(ctx context.Context) ([]string, error) {
	rows, err := d.r.QueryContext(ctx,
		`SELECT id FROM users WHERE `+enabledAdminPredicate+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// EnabledUserIDs lists every account that can sign in, for news every
// account reads.
func (d *DB) EnabledUserIDs(ctx context.Context) ([]string, error) {
	rows, err := d.r.QueryContext(ctx,
		`SELECT id FROM users WHERE disabled = 0 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// UpdateUser persists the mutable account fields. When
// requireOtherAdmin is set, the update carries its own guard: it
// applies only while another enabled administrator exists, in one
// atomic statement, so two concurrent demotions can never leave the
// server adminless (a separate count-then-write would race). A guard
// refusal returns ErrConflict.
func (d *DB) UpdateUser(ctx context.Context, u *User, requireOtherAdmin bool) error {
	guard := ""
	if requireOtherAdmin {
		guard = ` AND EXISTS (SELECT 1 FROM users other WHERE other.id != users.id AND other.` +
			`disabled = 0 AND (','||other.roles||',') LIKE '%,admin,%')`
	}
	res, err := d.w.ExecContext(ctx,
		`UPDATE users SET display_name = ?, password_hash = ?, roles = ?, disabled = ?,
		        library_access = ?, upload_enabled = ?, upload_quota_bytes = ?,
		        perm_download = ?, perm_delete = ?, perm_explicit = ?, perm_shared_outputs = ?,
		        perm_podcasts = ?, max_transcode_kbps = ?, max_serve_kbps = ?, tag_rules = ?, updated_at_ns = ?
		 WHERE id = ?`+guard,
		u.DisplayName, u.PasswordHash, joinRoles(u.Roles), u.Disabled,
		u.LibraryAccess, u.UploadEnabled, u.UploadQuotaBytes,
		u.PermDownload, u.PermDelete, u.PermExplicit, u.PermSharedOutputs,
		u.PermPodcasts, u.MaxTranscodeKbps, u.MaxServeKbps, u.TagRules, time.Now().UnixNano(), u.ID)
	if err != nil {
		return err
	}
	return d.classifyGuardedResult(ctx, res, u.ID, requireOtherAdmin)
}

// DeleteUser removes the account; sessions, grants, prefs, identities,
// and pending codes cascade. requireOtherAdmin guards exactly like
// UpdateUser's.
func (d *DB) DeleteUser(ctx context.Context, id string, requireOtherAdmin bool) error {
	guard := ""
	if requireOtherAdmin {
		guard = ` AND EXISTS (SELECT 1 FROM users other WHERE other.id != users.id AND other.` +
			`disabled = 0 AND (','||other.roles||',') LIKE '%,admin,%')`
	}
	res, err := d.w.ExecContext(ctx, `DELETE FROM users WHERE id = ?`+guard, id)
	if err != nil {
		return err
	}
	return d.classifyGuardedResult(ctx, res, id, requireOtherAdmin)
}

// classifyGuardedResult turns a zero-row guarded mutation into the
// right error: the row not existing is ErrNotFound, the guard refusing
// is ErrConflict. The existence probe runs after the fact, purely for
// classification; the atomicity lives in the guarded statement itself.
func (d *DB) classifyGuardedResult(ctx context.Context, res sql.Result, id string, guarded bool) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if !guarded {
		return ErrNotFound
	}
	if _, err := d.UserByID(ctx, id); errors.Is(err, ErrNotFound) {
		return ErrNotFound
	}
	return ErrConflict
}

// ListUsers pages accounts by username. The cursor is the previous
// page's last username_ci; the empty cursor starts at the head.
func (d *DB) ListUsers(ctx context.Context, afterUsernameCI string, limit int) ([]*User, error) {
	rows, err := d.r.QueryContext(ctx,
		`SELECT `+userCols+` FROM users WHERE username_ci > ? ORDER BY username_ci LIMIT ?`,
		afterUsernameCI, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// eachUserPage is how many accounts EachUser reads at a time.
const eachUserPage = 200

// EachUser calls fn for every account in username order, a page at a
// time, and stops at the first error either returns.
func (d *DB) EachUser(ctx context.Context, fn func(*User) error) error {
	for after := ""; ; {
		users, err := d.ListUsers(ctx, after, eachUserPage)
		if err != nil {
			return err
		}
		for _, u := range users {
			if err := fn(u); err != nil {
				return err
			}
		}
		if len(users) < eachUserPage {
			return nil
		}
		after = strings.ToLower(users[len(users)-1].Username)
	}
}

// SetLibraryGrants replaces the account's granted-library set.
func (d *DB) SetLibraryGrants(ctx context.Context, userID string, libraryPIDs []string) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM library_grants WHERE user_id = ?`, userID); err != nil {
		return err
	}
	if err := insertGrants(ctx, tx, userID, libraryPIDs); err != nil {
		return err
	}
	return tx.Commit()
}

func insertGrants(ctx context.Context, tx *sql.Tx, userID string, libraryPIDs []string) error {
	for _, pid := range libraryPIDs {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO library_grants (user_id, library_pid) VALUES (?,?)`, userID, pid); err != nil {
			return err
		}
	}
	return nil
}

// LibraryGrants returns the account's granted library PIDs.
func (d *DB) LibraryGrants(ctx context.Context, userID string) ([]string, error) {
	rows, err := d.r.QueryContext(ctx,
		`SELECT library_pid FROM library_grants WHERE user_id = ? ORDER BY library_pid`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var pid string
		if err := rows.Scan(&pid); err != nil {
			return nil, err
		}
		out = append(out, pid)
	}
	return out, rows.Err()
}

// LinkIdentity records an OIDC identity for the account, updating the
// stored email on re-link. A subject already linked to a different
// account returns ErrConflict.
func (d *DB) LinkIdentity(ctx context.Context, ident Identity) error {
	res, err := d.w.ExecContext(ctx,
		`INSERT INTO identities (user_id, provider, subject, email, created_at_ns)
		 VALUES (?,?,?,?,?)
		 ON CONFLICT (provider, subject) DO UPDATE SET email = excluded.email
		 WHERE identities.user_id = excluded.user_id`,
		ident.UserID, ident.Provider, ident.Subject, ident.Email, time.Now().UnixNano())
	if err != nil {
		return err
	}
	// A conflicting row owned by another user matches neither the insert
	// nor the guarded update: zero rows affected.
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrConflict
	}
	return nil
}

// IdentityBySubject resolves a provider identity to its account.
func (d *DB) IdentityBySubject(ctx context.Context, provider, subject string) (*Identity, error) {
	var ident Identity
	err := d.r.QueryRowContext(ctx,
		`SELECT user_id, provider, subject, email FROM identities WHERE provider = ? AND subject = ?`,
		provider, subject).Scan(&ident.UserID, &ident.Provider, &ident.Subject, &ident.Email)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &ident, nil
}

// IdentitiesByUser lists the account's linked identities.
func (d *DB) IdentitiesByUser(ctx context.Context, userID string) ([]Identity, error) {
	rows, err := d.r.QueryContext(ctx,
		`SELECT user_id, provider, subject, email FROM identities WHERE user_id = ? ORDER BY provider`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Identity
	for rows.Next() {
		var ident Identity
		if err := rows.Scan(&ident.UserID, &ident.Provider, &ident.Subject, &ident.Email); err != nil {
			return nil, err
		}
		out = append(out, ident)
	}
	return out, rows.Err()
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE")
}

func requireRow(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
