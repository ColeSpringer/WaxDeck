package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/providers"
	"github.com/colespringer/waxdeck/server/internal/service"
)

type fixedRests []providers.Rest

func (r fixedRests) Now(time.Time) []providers.Rest { return r }

func TestARestingSourceIsNamed(t *testing.T) {
	t.Parallel()
	since := time.Now().Add(-3 * time.Minute).UTC().Truncate(time.Second)
	h := newHarnessWith(t, func(c *service.Config) {
		c.SourceRests = fixedRests{{Source: "musicbrainz", Since: since, Until: since.Add(5 * time.Minute), Reason: "answered 503"}}
	})
	const path = "/api/v1/library/enrichment/unanswered"
	got := decode[EnrichmentUnanswered](t, get(t, h.ts, path, h.token)).Sources
	want := SourceUnanswered{Provider: "musicbrainz", ProviderName: "MusicBrainz", Since: since,
		NextTryAt: since.Add(5 * time.Minute), Reason: "answered 503"}
	if len(got) != 1 || got[0].Provider != want.Provider || got[0].ProviderName != want.ProviderName ||
		!got[0].Since.Equal(want.Since) || !got[0].NextTryAt.Equal(want.NextTryAt) || got[0].Reason != want.Reason {
		t.Fatalf("unanswered = %+v, want %+v", got, want)
	}
	wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{"username": "bob", "password": testPassword}), 201, "another user")
	wantStatus(t, get(t, h.ts, path, loginAs(t, h.ts, "bob", testPassword).Token), http.StatusForbidden, "for a member")
}
