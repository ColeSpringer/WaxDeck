package flow

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxflow"
	"github.com/colespringer/waxflow/container"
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

// seconds is how long what rec answered plays, by the engine's own decoder.
func seconds(t *testing.T, rec *httptest.ResponseRecorder, format string) float64 {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("answers %d %s", rec.Code, rec.Body.String())
	}
	res, err := waxflow.New().Transcode(t.Context(), container.BytesSource(rec.Body.Bytes()), format,
		io.Discard, waxflow.TranscodeOptions{Format: "wav"})
	if err != nil {
		t.Fatalf("decoding the stream: %v", err)
	}
	return float64(res.Samples) / float64(res.Format.Rate)
}

// What is minted for a trimmed track plays as long as its trim: cut by the
// engine for a client that cannot place one, and for an MP3 for the app too,
// as a stream and as a presentation. The app's FLAC is the file, with its
// span.
func TestTheEngineCutsATrimmedTrackToItsTrim(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, c := range []struct {
		codec  fixtures.Codec
		format string
		appCut bool
	}{{fixtures.CodecMP3, "mp3", true}, {fixtures.CodecFLAC, "flac", false}} {
		t.Run(c.format, func(t *testing.T) {
			t.Parallel()
			src := generated(t, root, fixtures.Spec{Name: "trimmed " + c.format, Codec: c.codec, SampleRate: 44100, Duration: 5 * time.Second})
			src.BitrateKbps, src.FileDurationMS = 192, src.DurationMS
			src.Trimmed, src.FromSample, src.ToSample = true, 44100*5/4, 44100*15/4
			src.StartMS, src.EndMS, src.DurationMS = 1250, 3750, 2500
			b := newRealEngineBridge(t, root, staticResolver{src})
			fetch := func(opts PlayOptions) (PlayInfo, *httptest.ResponseRecorder) {
				t.Helper()
				info, err := b.PlayInfoFor(t.Context(), "us-1", "tr-1", opts)
				if err != nil {
					t.Fatal(err)
				}
				rec := httptest.NewRecorder()
				if info.MimeType != hlsMimeType {
					b.ServeStream(rec, httptest.NewRequest(http.MethodGet, info.URL, nil))
				}
				return info, rec
			}
			_, rec := fetch(PlayOptions{CapFormat: "mp3"})
			if got := seconds(t, rec, c.format); math.Abs(got-2.5) > 0.06 {
				t.Errorf("a client that places nothing is sent %.3f s, want 2.5", got)
			}
			_, rec = fetch(PlayOptions{CapFormat: "mp3", StartMS: 1000, CutOriginal: true})
			if got := seconds(t, rec, c.format); math.Abs(got-1.5) > 0.06 {
				t.Errorf("from a second in it is sent %.3f s, want 1.5", got)
			}
			app, rec := fetch(PlayOptions{PlaysSpan: true})
			format, want := c.format, 5.0
			if c.appCut {
				format, want = "ogg", 2.5
			}
			if got := seconds(t, rec, format); math.Abs(got-want) > 0.06 || app.HasSpan == c.appCut || app.DurationMS != 2500 {
				t.Errorf("the app is sent %.3f s, span %v, of %d ms; want %v s", got, app.HasSpan, app.DurationMS, want)
			}
			if hls, _ := fetch(PlayOptions{PlaysSpan: true, HLS: true}); (hls.MimeType == hlsMimeType) != c.appCut {
				t.Errorf("an app that plays HLS is sent %s", hls.MimeType)
			} else if code, body := fetchFirst(t, b, hls.URL); code != http.StatusOK {
				t.Errorf("which answers %d %s", code, body)
			}
		})
	}
}

// Each seam of a crossfaded queue is as long as its two tracks want it, which
// is what the engine renders and its boundaries say.
func TestTheEngineFadesEachSeamForItself(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	long := func(name string, place Source) Source {
		path, err := fixtures.GenerateLong(root, name, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		place.Path, place.Codec, place.Container = path, "pcm", "wav"
		place.SampleRate, place.DurationMS = 8000, time.Minute.Milliseconds()
		return place
	}
	short := generated(t, root, fixtures.Spec{Name: "interlude", Codec: fixtures.CodecFLAC, Duration: 1500 * time.Millisecond})
	queue := []TimelineMember{
		{PID: "tr-1", Src: long("first of the album", Source{AlbumPID: "ALBUM1", TrackNo: 1})},
		{PID: "tr-2", Src: long("second of the album", Source{AlbumPID: "ALBUM1", TrackNo: 2})},
		{PID: "tr-3", Src: long("another song", Source{AlbumPID: "ALBUM2", TrackNo: 3})},
		{PID: "tr-4", Src: short},
		{PID: "tr-5", Src: long("the last", Source{})},
	}
	b := newRealEngineBridge(t, root, staticResolver{short})
	res, err := b.TimelineFor(t.Context(), "us-1", queue, TimelineOptions{CrossfadeSeconds: 8})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Boundaries) != len(queue) {
		t.Fatalf("%d boundaries for %d tracks", len(res.Boundaries), len(queue))
	}
	for i, want := range []float64{0, 8, 0.5, 0.5} {
		here, next := res.Boundaries[i], res.Boundaries[i+1]
		fade := float64(here.OffsetSamples+here.DurationSamples-next.OffsetSamples) / float64(res.EnvelopeRate)
		if fade != want {
			t.Errorf("%s fades into %s for %v s, want %v", here.PID, next.PID, fade, want)
		}
	}
	if code, body := fetchFirst(t, b, res.URL); code != http.StatusOK {
		t.Errorf("answers %d %s", code, body)
	}
}

// Tracks laid out for other speakers mint, and are refused as the format to
// render them in is named. That is about the queue, not this server being
// unwell: a player goes on item by item.
func TestTheEngineRefusesAQueueOfOtherLayouts(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	surround := generated(t, root, fixtures.Spec{Name: "surround", Codec: fixtures.CodecFLAC, Channels: 6})
	// Three speakers in front and one behind, which flac names in a tag where
	// it is not the layout it has for the count. The fixtures write only that
	// one, so the tag is given its name after.
	front := generated(t, root, fixtures.Spec{Name: "front", Codec: fixtures.CodecFLAC, Channels: 4,
		Tags: map[string]string{"WAVEFORMATEXTENSIBLE_CHANNEL_MASX": "0x0107"}})
	raw, err := os.ReadFile(front.Path)
	if err != nil {
		t.Fatal(err)
	}
	named := bytes.Replace(raw, []byte("CHANNEL_MASX="), []byte("CHANNEL_MASK="), 1)
	if bytes.Equal(named, raw) {
		t.Fatal("the fixture holds no tag to name the speakers by")
	}
	if err := os.WriteFile(front.Path, named, 0o644); err != nil {
		t.Fatal(err)
	}
	b := newRealEngineBridge(t, root, staticResolver{surround})
	queue := []TimelineMember{{PID: "tr-1", Src: front}, {PID: "tr-2", Src: surround}}
	if _, err := b.TimelineFor(t.Context(), "us-1", queue, TimelineOptions{Formats: []string{"flac"}}); !errors.Is(err, ErrTimelineUnrenderable) {
		t.Errorf("in FLAC: %v, want the queue refused", err)
	}
	res, err := b.TimelineFor(t.Context(), "us-1", queue, TimelineOptions{Formats: []string{"aac"}})
	if err != nil {
		t.Fatalf("in AAC: %v", err)
	}
	if code, body := fetchFirst(t, b, res.URL); code != http.StatusOK {
		t.Errorf("in AAC: answers %d %s", code, body)
	}
}
