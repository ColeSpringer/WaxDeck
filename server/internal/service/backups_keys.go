package service

import (
	"cmp"
	"context"
	"encoding/base64"
	"net/url"

	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// Whether this server's secrets key opens what a backup keeps sealed.

// sealedOnAnotherKey names the secrets of a backup's waxdeck.db, at path,
// that this server's key does not open: each is tried by the sealer that
// would read it. A show's login in the catalog's own half is not looked at,
// since it is the one its holder's row here keeps.
func (b *Backups) sealedOnAnotherKey(ctx context.Context, path string) ([]SealedCasualty, error) {
	secrets, err := wdb.SealedSecrets(ctx, path, settingLastfmSecret)
	if err != nil {
		return nil, err
	}
	var out []SealedCasualty
	for _, s := range secrets {
		if !b.opensSecret(s) {
			out = append(out, b.casualtyOf(ctx, s))
		}
	}
	return out, nil
}

func (b *Backups) opensSecret(s wdb.SealedSecret) bool {
	if s.Table == wdb.SealedFeedLogins {
		_, _, err := b.Podcasts.openFollowerLogin(s.UserID, s.ShowPID, s.Sealed)
		return err == nil
	}
	sealed := s.Sealed
	if s.Table == wdb.SealedSettings {
		raw, err := base64.StdEncoding.DecodeString(string(sealed))
		if err != nil {
			return false
		}
		sealed = raw
	}
	if b.sealer == nil {
		return false
	}
	_, err := b.sealer.Open(sealed)
	return err == nil
}

// casualtyOf names a secret as a person knows it. A feed is named by its
// show, else its host: its address can carry a credential.
func (b *Backups) casualtyOf(ctx context.Context, s wdb.SealedSecret) SealedCasualty {
	owner := cmp.Or(s.Username, "server")
	switch s.Table {
	case wdb.SealedAppPasswords:
		return SealedCasualty{Kind: "app-password", Name: owner + "/" + s.Label}
	case wdb.SealedScrobbling:
		return SealedCasualty{Kind: "scrobble-connection", Name: owner + "/" + s.Service}
	case wdb.SealedNotifications:
		name := owner + "/" + s.Service
		if s.Label != "" {
			name += "/" + s.Label
		}
		return SealedCasualty{Kind: "notification-target", Name: name}
	case wdb.SealedFeedLogins:
		show := ""
		if b.lib != nil {
			if pod, err := b.lib.Podcasts().Get(ctx, model.PID(s.ShowPID)); err == nil {
				show = pod.Title
			}
		}
		if u, err := url.Parse(s.FeedURL); show == "" && err == nil {
			show = u.Hostname()
		}
		return SealedCasualty{Kind: "private-feed", Name: owner + "/" + cmp.Or(show, s.ShowPID)}
	}
	return SealedCasualty{Kind: "lastfm", Name: owner}
}
