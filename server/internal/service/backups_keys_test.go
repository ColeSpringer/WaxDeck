package service

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxdeck/server/internal/auth"
)

// keyedSealers are a server's two sealers under one secrets key.
func keyedSealers(t *testing.T, secret string) (*auth.Sealer, *auth.AADSealer) {
	t.Helper()
	sealer, err := auth.NewSealer([]byte(secret), "waxdeck-app-password-v1")
	if err != nil {
		t.Fatal(err)
	}
	logins, err := auth.NewAADSealer([]byte(secret), "waxdeck-feed-login-v1")
	if err != nil {
		t.Fatal(err)
	}
	return sealer, logins
}

// addAppPassword adds an account with one app password, sealed as given.
func addAppPassword(t *testing.T, b *Backups, username, label string, sealed []byte) {
	t.Helper()
	id := "us-" + username
	for _, err := range []error{
		execOn(b, `INSERT INTO users (id, username, username_ci, waxbin_user_pid, created_at_ns, updated_at_ns) VALUES (?, ?, ?, '', 1, 1)`,
			id, username, username),
		execOn(b, `INSERT INTO app_passwords (id, user_id, label, secret_enc, secret_hash, created_at_ns) VALUES (?, ?, ?, ?, ?, 1)`,
			"ap-"+username, id, label, sealed, username),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func execOn(b *Backups, q string, args ...any) error {
	_, err := b.db.Writer().ExecContext(context.Background(), q, args...)
	return err
}

const (
	thisHostsKey  = "0123456789abcdef0123456789abcdef"
	otherHostsKey = "fedcba9876543210fedcba9876543210"
)

// Every kind of sealed secret a server keeps, each by itself: staged under
// the key that sealed it nothing breaks, and under another each is named.
func TestStagingNamesEverySecretTheKeyDoesNotOpen(t *testing.T) {
	t.Parallel()
	ctx, svc := openFeedClients(t, true)
	u, err := svc.Grants.UserByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	uc, err := svc.Grants.UserCtxFor(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	svc.sealer, svc.Podcasts.loginSealer = keyedSealers(t, thisHostsKey)
	seal := func(plain string) []byte {
		t.Helper()
		sealed, err := svc.sealer.Seal([]byte(plain))
		if err != nil {
			t.Fatal(err)
		}
		return sealed
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := svc.db.Writer().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	host := newPictureFeed(t)
	host.change(func(h *pictureFeed) { h.user, h.pass = "member", "feed-pass" })

	for _, c := range []struct {
		kind, name string
		add, drop  func()
	}{
		{"private-feed", "admin/Picture Show", func() {
			if _, _, err := svc.Podcasts.Subscribe(ctx, uc, SubscribeRequest{URL: host.URL, Username: "member", Password: "feed-pass"}); err != nil {
				t.Fatal(err)
			}
		}, func() { exec("DELETE FROM podcast_subscriptions") }},
		{"private-feed", "admin/feeds.example.org", func() {
			const show = "01JZX5N8QW3F4V9T2B7KD3M9R6"
			sealed, err := svc.Podcasts.sealFollowerLogin(uc.ID, show, "member", "feed-pass")
			if err != nil {
				t.Fatal(err)
			}
			exec(`INSERT INTO podcast_subscriptions (user_id, show_pid, created_at_ns, updated_at_ns, feed_url, feed_login)
				VALUES (?, ?, 1, 1, 'https://feeds.example.org/f/s3cr3t-token.xml', ?)`, uc.ID, show, sealed)
		}, func() { exec("DELETE FROM podcast_subscriptions") }},
		{"lastfm", "server", func() {
			exec(`INSERT INTO settings (key, value, updated_at_ns) VALUES (?, 'the-key', 1), (?, ?, 1)`,
				settingLastfmAPIKey, settingLastfmSecret, base64.StdEncoding.EncodeToString(seal("shared")))
		}, func() { exec("DELETE FROM settings WHERE key IN (?, ?)", settingLastfmAPIKey, settingLastfmSecret) }},
		{"app-password", "admin/kitchen tablet", func() {
			exec(`INSERT INTO app_passwords (id, user_id, label, secret_enc, secret_hash, created_at_ns)
				VALUES ('ap-1', ?, 'kitchen tablet', ?, 'h', 1)`, uc.ID, seal("pw"))
		}, func() { exec("DELETE FROM app_passwords") }},
		{"scrobble-connection", "admin/listenbrainz", func() {
			exec(`INSERT INTO scrobble_connections (user_id, service, sealed_secret, created_at_ns, updated_at_ns)
				VALUES (?, 'listenbrainz', ?, 1, 1)`, uc.ID, seal("token"))
		}, func() { exec("DELETE FROM scrobble_connections") }},
		{"notification-target", "server/ntfy/ops", func() {
			exec(`INSERT INTO notification_targets (id, kind, scope, label, sealed_config, created_at_ns)
				VALUES ('nt-1', 'ntfy', 'server', 'ops', ?, 1)`, seal("{}"))
		}, func() { exec("DELETE FROM notification_targets") }},
	} {
		c.add()
		bk := createAndRun(t, svc.Backups)
		plan, err := svc.Backups.StageRestore(ctx, uc, bk.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !plan.KeyfilePresent || !plan.KeyfileMatches || len(plan.SealedCasualties) != 0 {
			t.Errorf("%s under its own key: %+v, want it to open", c.name, plan)
		}
		sealer, logins := svc.sealer, svc.Podcasts.loginSealer
		svc.sealer, svc.Podcasts.loginSealer = keyedSealers(t, otherHostsKey)
		plan, err = svc.Backups.StageRestore(ctx, uc, bk.ID)
		if err != nil {
			t.Fatal(err)
		}
		if want := []SealedCasualty{{Kind: c.kind, Name: c.name}}; !plan.KeyfilePresent || plan.KeyfileMatches ||
			!slices.Equal(plan.SealedCasualties, want) {
			t.Errorf("under another key: present %v, matches %v, casualties %+v, want %+v",
				plan.KeyfilePresent, plan.KeyfileMatches, plan.SealedCasualties, want)
		}
		svc.sealer, svc.Podcasts.loginSealer = sealer, logins
		c.drop()
	}
}

// One secret that opens says nothing of the next: a feed login under this
// host's key beside a password under another's names the password alone.
func TestEachSecretIsJudgedByItself(t *testing.T) {
	t.Parallel()
	b, _, _ := newTestBackups(t)
	ctx := context.Background()
	b.sealer, b.Podcasts.loginSealer = keyedSealers(t, thisHostsKey)
	foreign, _ := keyedSealers(t, otherHostsKey)
	mine, err := b.sealer.Seal([]byte("pw"))
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := foreign.Seal([]byte("pw"))
	if err != nil {
		t.Fatal(err)
	}
	addAppPassword(t, b, "alice", "phone", mine)
	addAppPassword(t, b, "bob", "old tablet", theirs)
	plan, err := b.StageRestore(ctx, nil, createAndRun(t, b).ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []SealedCasualty{{Kind: "app-password", Name: "bob/old tablet"}}; plan.KeyfileMatches || !slices.Equal(plan.SealedCasualties, want) {
		t.Fatalf("matches %v, casualties %+v, want %+v alone", plan.KeyfileMatches, plan.SealedCasualties, want)
	}
	if slices.ContainsFunc(plan.Warnings, func(w string) bool { return strings.Contains(w, "not checked") }) {
		t.Fatalf("warnings = %q for a server with a key", plan.Warnings)
	}
}
