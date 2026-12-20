package waxtapsource

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// TestSealProbeReadsWhatThePingSays replays the /ping answers WaxSeal 1.7.1
// gives under strict: awake, asleep, its launches refused by YouTube, the
// sessions it launched refused, its check failed, and a wrong key.
func TestSealProbeReadsWhatThePingSays(t *testing.T) {
	const retired = `no attested session: the last session was retired: YouTube refused this browser session's attestation: YouTube answered the browser's own player \"attestation required\" at 100.0s (buffered end 20.0), past the 70s preview`
	cases := []struct {
		name    string
		status  int
		body    string
		want    syncsource.SidecarHealth
		wantErr bool
	}{
		{name: "ready", status: 200, body: `{"ok":true,"probe":"tenant","reason":"ok","keyed":true,"consecutive_launch_failures":0,"consecutive_attestation_refusals":0}`},
		{name: "asleep", status: 200,
			body: `{"ok":false,"probe":"tenant","reason":"no-session","browser_idle":true,"keyed":true}`,
			want: syncsource.SidecarHealth{BrowserIdle: true}},
		{name: "launches refused", status: 200,
			body: `{"ok":false,"probe":"tenant","reason":"no-session","error":"youtube refused the session","consecutive_launch_failures":3,"retry_after_seconds":60,"keyed":true}`,
			want: syncsource.SidecarHealth{LaunchFailures: 3, Error: "youtube refused the session", RetryAfter: time.Minute}},
		// Past three in a row the next launch waits; the run is counted
		// apart from failed launches and outlives the wait.
		{name: "sessions refused, waiting", status: 200,
			body: `{"ok":false,"probe":"tenant","reason":"no-session","error":"` + retired + `","consecutive_launch_failures":0,"consecutive_attestation_refusals":4,"retry_after_seconds":15,"keyed":true}`,
			want: syncsource.SidecarHealth{RefusedSessions: 4, Error: strings.ReplaceAll(retired, `\"`, `"`), RetryAfter: 15 * time.Second}},
		{name: "sessions refused, past the wait", status: 200,
			body: `{"ok":false,"probe":"tenant","reason":"no-session","error":"` + retired + `","consecutive_launch_failures":0,"consecutive_attestation_refusals":4,"keyed":true}`,
			want: syncsource.SidecarHealth{RefusedSessions: 4, Error: strings.ReplaceAll(retired, `\"`, `"`)}},
		// A session launched since holds only once it passes the proof.
		{name: "sessions refused, a fresh one unproven", status: 200,
			body: `{"ok":true,"probe":"tenant","reason":"ok","attest":"integrity","consecutive_launch_failures":0,"consecutive_attestation_refusals":4,"keyed":true}`,
			want: syncsource.SidecarHealth{RefusedSessions: 4}},
		// A download proving that session holds the page; the check's own
		// failure is no account of the refusals.
		{name: "sessions refused, the page busy", status: 200,
			body: `{"ok":false,"probe":"tenant","reason":"busy","error":"ping probe failed while the session was busy: context deadline exceeded","consecutive_launch_failures":0,"consecutive_attestation_refusals":4,"keyed":true}`,
			want: syncsource.SidecarHealth{Busy: true, RefusedSessions: 4, Error: "ping probe failed while the session was busy: context deadline exceeded"}},
		{name: "check failed", status: 503,
			body: `{"ok":false,"probe":"tenant","reason":"probe-failed","error":"browser gone","keyed":true}`,
			want: syncsource.SidecarHealth{ProbeFailed: true, Error: "browser gone"}},
		{name: "wrong key", status: 401, body: `{"error":"unauthorized"}`, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotKey, gotPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotKey, gotPath = r.Header.Get("X-API-Key"), r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			got, err := NewSealProbe(srv.URL, "k1").Ping(context.Background())
			if gotKey != "k1" || gotPath != "/ping" {
				t.Errorf("sent key %q to %q, want k1 to /ping", gotKey, gotPath)
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("health = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A keyed sidecar answers a server that sends no key for its browser
// alone, while it refuses every request that needs a session: that is no
// health answer for this server. A keyless sidecar answers for its one
// tenant with or without a key.
func TestSealProbeWantsTheKeyAKeyedSidecarAsks(t *testing.T) {
	cases := []struct {
		name, key, body string
		wantErr         bool
	}{
		{name: "keyed, no key sent", body: `{"ok":true,"probe":"daemon","keyed":true,"reason":"ok","browser_relaunched":false,"browser_idle":false}`, wantErr: true},
		{name: "keyless, no key sent", body: `{"ok":true,"probe":"tenant","keyed":false,"tenant":"","reason":"ok","consecutive_launch_failures":0,"consecutive_attestation_refusals":0}`},
		{name: "keyless, a key sent", key: "k1", body: `{"ok":true,"probe":"tenant","keyed":false,"tenant":"","reason":"ok","consecutive_launch_failures":0,"consecutive_attestation_refusals":0}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			got, err := NewSealProbe(srv.URL, tc.key).Ping(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			if got != (syncsource.SidecarHealth{}) {
				t.Errorf("health = %+v, want a healthy answer or none", got)
			}
		})
	}
}

func TestSealProbeSaysWhenNothingAnswers(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	if _, err := NewSealProbe(url, "").Ping(context.Background()); err == nil {
		t.Fatal("a closed port answered")
	}
}
