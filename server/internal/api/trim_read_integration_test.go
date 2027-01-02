package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
)

// drawn is an item's ready waveform and its validator, query after the path.
func drawn(t *testing.T, h *harness, pid, query string) (peaks []int, etag string) {
	t.Helper()
	resp := get(t, h.ts, "/api/v1/items/"+pid+"/waveform"+query, h.token)
	etag = resp.Header.Get("ETag")
	wf := decode[Waveform](t, resp)
	if wf.State != "ready" || wf.Peaks == nil || wf.Resolution == nil || *wf.Resolution != len(*wf.Peaks) || etag == "" {
		t.Fatalf("waveform%s of %s = %s over %v buckets, validator %q; want it ready", query, pid, wf.State, derefIntOr(wf.Resolution), etag)
	}
	return *wf.Peaks, etag
}

// loneTrack generates an 8 s track, rewrites its header and answers its item.
func loneTrack(t *testing.T, h *harness, title string, header func(path string)) ItemSummary {
	t.Helper()
	paths, err := fixtures.Generate(filepath.Join(h.library, title), fixtures.Spec{
		Name: title, Codec: fixtures.CodecFLAC, Duration: 8 * time.Second,
		Tags: map[string]string{"TITLE": title, "ALBUM": title, "ARTIST": "Lone Artist"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if header != nil {
		header(paths[0])
	}
	h.rescanAndWait(t)
	return h.itemTitled(t, h.token, title)
}

// A trimmed track's waveform is its stretch of the file's, and an editor
// reads the whole file's under it. Each has a validator of its own.
func TestATrimmedTrackDrawsItsStretchOfTheFile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, tracks := cueRip(t, h)
	song := loneTrack(t, h, "Lone Song", nil)
	analyzeAndWait(t, h)
	whole, wholeTag := drawn(t, h, song.Pid, "")

	h.trim(t, song.Pid, 2000, 5000)
	// A browser asks again and is not left with the whole file's.
	if got := get(t, h.ts, "/api/v1/items/"+song.Pid+"/waveform", h.token).Header.Get("Cache-Control"); got != artRevalidate {
		t.Errorf("a waveform is kept as %q, want %q: a trim changes it under its url", got, artRevalidate)
	}
	part, partTag := drawn(t, h, song.Pid, "")
	if !slices.Equal(part, whole[250:625]) {
		t.Errorf("trimmed to 2 to 5 s of 8 the track draws %d buckets, want the file's 250 to 625", len(part))
	}
	file, fileTag := drawn(t, h, song.Pid, "?span=file")
	if !slices.Equal(file, whole) || fileTag != wholeTag {
		t.Errorf("the whole file draws %d buckets under %s, want the untrimmed track's %d under %s", len(file), fileTag, len(whole), wholeTag)
	}
	h.trim(t, song.Pid, 2000, 0)
	open, openTag := drawn(t, h, song.Pid, "")
	if !slices.Equal(open, whole[250:]) {
		t.Errorf("trimmed from 2 s on the track draws %d buckets, want the file's last 750", len(open))
	}
	if partTag == wholeTag || openTag == wholeTag || partTag == openTag {
		t.Errorf("validators = %s whole, %s and %s trimmed; want three", wholeTag, partTag, openTag)
	}

	rip, ripTag := drawn(t, h, tracks["Cue Two"].Pid, "?span=file")
	cue, cueTag := drawn(t, h, tracks["Cue Two"].Pid, "")
	if !slices.Equal(rip[500:], cue) || ripTag == cueTag {
		t.Errorf("a cue track draws %d buckets and its file %d under %s and %s, want the file's second half", len(cue), len(rip), cueTag, ripTag)
	}
}

// An .lrc is timed by the file it lies beside, so a trimmed track's lyrics
// read the same once a scan has taken them from it.
func TestATrimmedTracksLyricsComeBackFromTheirSidecar(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	pid, path := h.alphaFile(t)
	sidecar := strings.TrimSuffix(path, filepath.Ext(path)) + ".lrc"
	set := func(lrc string) {
		t.Helper()
		decodeStatus[MetadataEditResult](t, h.putJSON(t, "/api/v1/items/"+pid+"/lyrics", map[string]any{
			"lrc": lrc, "writeBack": true, "lock": false,
		}), 200, "set lyrics")
	}
	lines := func() []SyncedLine {
		t.Helper()
		ly := decodeStatus[Lyrics](t, get(t, h.ts, "/api/v1/items/"+pid+"/lyrics", h.token), 200, "the lyrics")
		if ly.Synced == nil {
			return nil
		}
		return *ly.Synced
	}
	set("[00:00.10]talking\n[00:00.70]one\n[00:01.90]credits\n")
	h.trim(t, pid, 500, 1800)
	set("[00:00.20]one\n[00:01.00]two\n")

	raw, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(raw), "[00:00.700] one\n[00:01.500] two\n"; got != want {
		t.Errorf("the .lrc holds %q, want the lines where the file has them, %q", got, want)
	}
	want := []SyncedLine{{TimeMs: 200, Text: "one"}, {TimeMs: 1000, Text: "two"}}
	if got := lines(); !slices.Equal(got, want) {
		t.Errorf("lyrics = %v, want %v", got, want)
	}
	h.rescanAndWaitWith(t, `{"force": true}`)
	if got := lines(); !slices.Equal(got, want) {
		t.Errorf("lyrics after a scan read the .lrc = %v, want %v", got, want)
	}
}

// A vector is kept by the audio of its file, so a worker hears all of it.
func TestASonicWorkerHearsATrimmedTracksWholeFile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	pid, _ := h.alphaFile(t)
	h.trim(t, pid, 500, 1800)
	rec := httptest.NewRecorder()
	h.bridge.ServeAnalysisAudio(rec, httptest.NewRequest("GET", "/media/analysis/"+pid, nil), pid)
	if rec.Code != http.StatusOK {
		t.Fatalf("the worker's audio = %d: %s", rec.Code, rec.Body)
	}
	asked := h.flowLog.all()
	if q := asked[len(asked)-1].q; q.Get("rate") != "16000" || q.Has("from") || q.Has("to") {
		t.Errorf("the engine was asked for %v, want the whole file", q)
	}
}

// Health's two lengths are of the file, which a trimmed track's own is not.
func TestHealthNamesTheWholeFileOfATrimmedTrack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	song := loneTrack(t, h, "Short Header", func(path string) { understateFLAC(t, path, 1, 2) })
	h.trim(t, song.Pid, 1000, 3000)
	analyzeAndWait(t, h)
	if err := h.svc.Health.SweepHealth(context.Background()); err != nil {
		t.Fatal(err)
	}
	page := decode[HealthIssuePage](t, get(t, h.ts, "/api/v1/library/health/issues?rule=duration-mismatch", h.token))
	if len(page.Items) != 1 {
		t.Fatalf("duration-mismatch issues = %+v, want the track", page.Items)
	}
	if d := page.Items[0].Detail; d == nil || derefInt64(d.HeaderMs) != 4000 || derefInt64(d.DecodedMs) != 8000 || d.WholeFile == nil || !*d.WholeFile {
		t.Errorf("detail = %+v, want the whole file's 4 s header over 8 s", d)
	}
}
