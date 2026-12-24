package flow

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxflow/server"
	"github.com/colespringer/waxflow/source"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/auth"
)

// newRealEngineBridge is a bridge to the pinned engine itself, over a library
// at root. The other tests' stand-ins sign whatever they are asked for; this
// one refuses what the engine cannot encode.
func newRealEngineBridge(t *testing.T, root string, src SourceResolver) *Bridge {
	t.Helper()
	roots, err := source.OpenRoots([]source.Root{{Name: "lib", Path: root}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { roots.Close() })
	eng, err := server.New(server.Config{
		Addr: "127.0.0.1:0", APIKeys: []string{"key"}, Resolver: roots,
		SigningKeys: []server.SigningKey{{ID: "a", Secret: []byte("test-secret-test-secret-test-sec")}},
		CacheDir:    t.TempDir(), TimelineDir: t.TempDir(), JobsDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { eng.Close() })
	srv := httptest.NewServer(eng)
	t.Cleanup(srv.Close)
	b, err := New(context.Background(), Config{
		BaseURL: srv.URL, APIKey: "key", Roots: []Root{{Name: "lib", Path: root}},
		Tokens:   auth.NewMediaTokens([]byte("test-secret-test-secret-test-sec"), 0),
		Resolver: src,
	})
	if err != nil {
		t.Fatal(err)
	}
	connect(t, b)
	b.SetTranscodeGate(&fakeGate{})
	return b
}

// generated is a file made to spec under root, as a scan would answer it.
func generated(t *testing.T, root string, spec fixtures.Spec) Source {
	t.Helper()
	paths, err := fixtures.Generate(root, spec)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	container := strings.TrimPrefix(filepath.Ext(paths[0]), ".")
	if container == "m4a" {
		container = "mp4"
	}
	return Source{
		Path: paths[0], Codec: string(spec.Codec), Container: container,
		SampleRate: spec.SampleRate, BitrateKbps: 900, DurationMS: spec.Duration.Milliseconds(),
		Size: st.Size(), MTimeNS: st.ModTime().UnixNano(),
	}
}

// fetchFirst plays what a minted URL names as far as its first sound, and
// answers the last status met.
func fetchFirst(t *testing.T, b *Bridge, u string) (int, string) {
	t.Helper()
	if !strings.HasPrefix(u, "/media/hls/") {
		rec := httptest.NewRecorder()
		b.ServeStream(rec, httptest.NewRequest(http.MethodGet, u, nil))
		return rec.Code, rec.Body.String()[:min(rec.Body.Len(), 200)]
	}
	rec := serveHLS(b, u)
	if rec.Code == http.StatusOK {
		rec = serveHLS(b, playlistChild(t, rec.Body.String(), "media.m3u8"))
	}
	if rec.Code == http.StatusOK {
		rec = serveHLS(b, playlistChild(t, rec.Body.String(), "seg/0"))
	}
	return rec.Code, rec.Body.String()[:min(rec.Body.Len(), 200)]
}

// High-rate music is encoded at a rate the format can state. The engine
// refuses an MP3 above 48 kHz and AAC above 96 rather than lower them
// unasked, and a speaker handed such a URL plays nothing.
func TestTheEngineTakesHighRateMusic(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, f := range []struct {
		name  string
		codec fixtures.Codec
		rate  int
	}{
		{"flac at 96", fixtures.CodecFLAC, 96_000},
		{"flac at 192", fixtures.CodecFLAC, 192_000},
		{"alac at 176", fixtures.CodecALAC, 176_400},
	} {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			src := generated(t, root, fixtures.Spec{Name: f.name, Codec: f.codec, SampleRate: f.rate, Duration: time.Second})
			b := newRealEngineBridge(t, root, staticResolver{src})
			for name, opts := range map[string]PlayOptions{
				"a Chromecast":              {Cast: true, TTL: time.Hour},
				"a speaker that plays MP3":  {ForceFormat: "mp3", DeviceFormats: []string{"audio/mpeg"}},
				"MP3 under a limit":         {MaxBitrateKbps: 128, CapFormat: "mp3"},
				"AAC under a limit":         {MaxBitrateKbps: 128, CapFormat: "aac"},
				"an app that asked for MP3": {MaxBitrateKbps: 128, CapFormat: "mp3", HLS: true},
			} {
				info, err := b.PlayInfoFor(t.Context(), "us-1", "tr-1", opts)
				if err != nil {
					t.Errorf("%s: %v", name, err)
					continue
				}
				// Refused as a presentation it would fall to a live encode,
				// which cannot be moved about in.
				if (opts.HLS || opts.Cast && !CastPlays(src)) && info.MimeType != hlsMimeType {
					t.Errorf("%s: sent %s, want its presentation", name, info.MimeType)
				}
				if code, body := fetchFirst(t, b, info.URL); code != http.StatusOK {
					t.Errorf("%s: %s answers %d %s", name, info.MimeType, code, body)
				}
			}
			queue := []TimelineMember{{PID: "tr-1", Src: src}, {PID: "tr-2", Src: src}}
			res, err := b.TimelineFor(t.Context(), "us-1", queue, TimelineOptions{})
			if err != nil {
				t.Fatalf("a rendered queue: %v", err)
			}
			if code, body := fetchFirst(t, b, res.URL); code != http.StatusOK {
				t.Errorf("a rendered queue answers %d %s", code, body)
			}
		})
	}
}

// A fade longer than the engine can blend is shortened to what it can, or the
// whole queue would be refused and left with a gap at every seam.
func TestTheEngineTakesALongFade(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stereo := generated(t, root, fixtures.Spec{Name: "stereo", Codec: fixtures.CodecFLAC, Duration: fixtures.MaxDuration})
	surround := generated(t, root, fixtures.Spec{Name: "surround", Codec: fixtures.CodecFLAC, SampleRate: 96_000, Channels: 6, Duration: fixtures.MaxDuration})
	surround.Channels = 6
	b := newRealEngineBridge(t, root, staticResolver{stereo})
	for _, c := range []struct {
		name  string
		queue []Source
		want  float64
	}{
		{"stereo", []Source{stereo, stereo}, 8},
		{"with one in surround", []Source{stereo, surround}, 7.2},
	} {
		var queue []TimelineMember
		for _, src := range c.queue {
			queue = append(queue, TimelineMember{PID: "tr-1", Src: src})
		}
		res, err := b.TimelineFor(t.Context(), "us-1", queue, TimelineOptions{CrossfadeSeconds: 8})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if res.CrossfadeSeconds != c.want {
			t.Errorf("%s: fades for %v s, want %v", c.name, res.CrossfadeSeconds, c.want)
		}
		if code, body := fetchFirst(t, b, res.URL); code != http.StatusOK {
			t.Errorf("%s: answers %d %s", c.name, code, body)
		}
	}
}
