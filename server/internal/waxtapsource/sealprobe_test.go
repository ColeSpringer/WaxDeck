package waxtapsource

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// TestSealProbeReadsWhatThePingSays replays the /ping answers WaxSeal 1.6
// gives under strict: awake, asleep, refused by YouTube, its check failed,
// and a wrong key.
func TestSealProbeReadsWhatThePingSays(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		want    syncsource.SidecarHealth
		wantErr bool
	}{
		{name: "ready", status: 200, body: `{"ok":true,"probe":"tenant","reason":"ok","keyed":true}`},
		{name: "asleep", status: 200,
			body: `{"ok":false,"probe":"tenant","reason":"no-session","browser_idle":true,"keyed":true}`,
			want: syncsource.SidecarHealth{BrowserIdle: true}},
		{name: "refused", status: 200,
			body: `{"ok":false,"probe":"tenant","reason":"no-session","error":"youtube refused the session","consecutive_launch_failures":3,"retry_after_seconds":60,"keyed":true}`,
			want: syncsource.SidecarHealth{LaunchFailures: 3, Error: "youtube refused the session", RetryAfter: time.Minute}},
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

func TestSealProbeSaysWhenNothingAnswers(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	if _, err := NewSealProbe(url, "").Ping(context.Background()); err == nil {
		t.Fatal("a closed port answered")
	}
}
