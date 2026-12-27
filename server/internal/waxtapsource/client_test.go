package waxtapsource

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/pace"
)

// A sidecar is asked first and not alone: with a client forced beside it, a
// video the sidecar refuses fails where WaxTap's own clients deliver it.
func TestASidecarForcesNoClient(t *testing.T) {
	t.Parallel()
	opts, err := tapOptions(Config{WorkDir: t.TempDir(), SealBaseURL: "http://127.0.0.1:4416", SealAPIKey: "key"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.Client != "" {
		t.Errorf("client forced to %q beside the sidecar, want WaxTap's own chain behind it", opts.Client)
	}
	if opts.POTokenProvider == nil || opts.PlayerContextProvider == nil {
		t.Error("the sidecar is not asked for tokens and contexts")
	}
	if opts, err = tapOptions(Config{WorkDir: t.TempDir()}, nil); err != nil || opts.POTokenProvider != nil || opts.PlayerContextProvider != nil {
		t.Errorf("options without a sidecar = %+v, %v; want none asked", opts, err)
	}
}

// answers sends every request 100 KB.
type answers struct{}

func (answers) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Request: r, Body: io.NopCloser(strings.NewReader(strings.Repeat("x", 100<<10)))}, nil
}

// The download limit holds a video's audio and nothing a download has to read
// first: the watch page and the player script have to be in within seconds.
func TestOnlyTheAudioIsHeldToTheLimit(t *testing.T) {
	t.Parallel()
	pacer := pace.New()
	pacer.SetLimits(pace.Limits{Fetch: 8})
	client := tapClient(pacer, answers{})
	if client.Jar == nil {
		t.Error("the client has no cookie jar, so WaxTap cannot change its identity")
	}
	for address, held := range map[string]bool{
		"https://rr4---sn-p5qlsn7l.googlevideo.com/videoplayback?itag=251":    true,
		"https://rr1---sn-n4v7snls.googlevideo.com/videoplayback?sabr=1":      true,
		"https://www.youtube.com/watch?v=z2Ts8JUonlE":                         false,
		"https://www.youtube.com/s/player/a1b2c3d4/player_ias.vflset/base.js": false,
		"https://www.youtube.com/youtubei/v1/player":                          false,
		"https://i.ytimg.com/vi/z2Ts8JUonlE/maxresdefault.jpg":                false,
		"https://sponsor.ajay.app/api/skipSegments/a1b2":                      false,
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.Copy(io.Discard, resp.Body)
		if errors.Is(err, context.DeadlineExceeded) != held {
			t.Errorf("%s: read with %v, want it held: %v", address, err, held)
		}
		resp.Body.Close()
		cancel()
	}
}
