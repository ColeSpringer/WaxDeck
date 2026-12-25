package db

import (
	"context"
	"database/sql"
	"fmt"
)

// SealedSecret is a secret a waxdeck.db keeps encrypted, and what names it
// for a person: the account it is of ("" for the server's), the service or
// kind it is for, and its label.
type SealedSecret struct {
	Table            string
	UserID, Username string
	Service, Label   string
	// ShowPID and FeedURL are a feed login's.
	ShowPID, FeedURL string
	Sealed           []byte
}

// The tables sealed secrets are kept in, as SealedSecret.Table names them.
const (
	SealedAppPasswords  = "app_passwords"
	SealedScrobbling    = "scrobble_connections"
	SealedNotifications = "notification_targets"
	SealedFeedLogins    = "podcast_subscriptions"
	SealedSettings      = "settings"
)

// SealedSecrets reads every sealed secret of the database at path, which
// is not the open one: a backup's. secretSettings are the settings that
// hold one, each with its text as Sealed.
func SealedSecrets(ctx context.Context, path string, secretSettings ...string) ([]SealedSecret, error) {
	conn, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return nil, fmt.Errorf("db: opening %s: %w", path, err)
	}
	defer conn.Close()
	var out []SealedSecret
	read := func(q string, args ...any) error {
		rows, err := conn.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s SealedSecret
			if err := rows.Scan(&s.Table, &s.UserID, &s.Username, &s.Service, &s.Label, &s.ShowPID, &s.FeedURL, &s.Sealed); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	}
	for _, q := range []string{
		`SELECT 'app_passwords', u.id, u.username, '', s.label, '', '', s.secret_enc
			FROM app_passwords s JOIN users u ON u.id = s.user_id ORDER BY u.username_ci, s.created_at_ns`,
		`SELECT 'scrobble_connections', u.id, u.username, s.service, '', '', '', s.sealed_secret
			FROM scrobble_connections s JOIN users u ON u.id = s.user_id ORDER BY u.username_ci, s.service`,
		`SELECT 'notification_targets', COALESCE(u.id, ''), COALESCE(u.username, ''), s.kind, s.label, '', '', s.sealed_config
			FROM notification_targets s LEFT JOIN users u ON u.id = s.user_id ORDER BY u.username_ci, s.created_at_ns`,
		`SELECT 'podcast_subscriptions', u.id, u.username, '', '', s.show_pid, s.feed_url, s.feed_login
			FROM podcast_subscriptions s JOIN users u ON u.id = s.user_id
			WHERE length(s.feed_login) > 0 ORDER BY u.username_ci, s.created_at_ns`,
	} {
		if err := read(q); err != nil {
			return nil, fmt.Errorf("db: reading sealed secrets: %w", err)
		}
	}
	for _, key := range secretSettings {
		if err := read(`SELECT 'settings', '', '', key, '', '', '', value FROM settings WHERE key = ? AND value <> ''`, key); err != nil {
			return nil, fmt.Errorf("db: reading sealed secrets: %w", err)
		}
	}
	return out, nil
}
