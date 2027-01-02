package api

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/connect"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// trim gives a track a start and an end, an end of 0 the file's.
func (h *harness) trim(t *testing.T, pid string, startMS, endMS int64) {
	t.Helper()
	wantStatus(t, h.putJSON(t, "/api/v1/items/"+pid+"/trim", map[string]any{"startMs": startMS, "endMs": endMS}), 204, "a trim")
}

// wantSpan asserts an item's window in its file, as every list shows it.
func wantSpan(t *testing.T, it ItemSummary, startMS, endMS int64) {
	t.Helper()
	if derefInt64(it.SpanStartMs) != startMS || derefInt64(it.SpanEndMs) != endMS || it.SpanStartMs == nil {
		t.Errorf("%s plays %v to %v of its file, want %d to %d", it.Title, it.SpanStartMs, it.SpanEndMs, startMS, endMS)
	}
	if it.DurationMs != endMS-startMS {
		t.Errorf("%s is %d ms long, want its window's %d", it.Title, it.DurationMs, endMS-startMS)
	}
}

// A trimmed track is as long as its trim wherever it is listed, and its file
// stays as long as it was. Both ends at 0 take the trim off.
func TestATrackIsGivenAStartAndAnEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	whole := h.itemTitled(t, h.token, "Alpha Song")
	if whole.SpanStartMs != nil || whole.SpanEndMs != nil {
		t.Fatalf("an untrimmed track states a span: %+v", whole)
	}

	h.trim(t, whole.Pid, 234, 1456)
	wantSpan(t, h.itemTitled(t, h.token, "Alpha Song"), 234, 1456)
	if it := decode[Item](t, get(t, h.ts, "/api/v1/items/"+whole.Pid, h.token)); derefInt64(it.SpanStartMs) != 234 || derefInt64(it.SpanEndMs) != 1456 {
		t.Errorf("read alone it plays %v to %v, want what the list says", it.SpanStartMs, it.SpanEndMs)
	}
	md := h.itemMeta(t, whole.Pid)
	if md.Trim == nil || md.Trim.StartMs != 234 || md.Trim.EndMs != 1456 || derefInt64(md.FileDurationMs) != whole.DurationMs || md.DurationMs != 1222 {
		t.Errorf("metadata = trim %+v, file %v, duration %d; want 234 to 1456 of a file of %d", md.Trim, md.FileDurationMs, md.DurationMs, whole.DurationMs)
	}

	// An open end is the file's, and is stated.
	h.trim(t, whole.Pid, 234, 0)
	wantSpan(t, h.itemTitled(t, h.token, "Alpha Song"), 234, whole.DurationMs)
	if md := h.itemMeta(t, whole.Pid); md.Trim == nil || md.Trim.EndMs != whole.DurationMs {
		t.Errorf("metadata = trim %+v, want its end at the file's, %d", md.Trim, whole.DurationMs)
	}

	h.trim(t, whole.Pid, 0, 0)
	if it := h.itemTitled(t, h.token, "Alpha Song"); it.SpanStartMs != nil || it.DurationMs != whole.DurationMs {
		t.Errorf("with the trim off the track is %+v, want it whole", it)
	}
	if md := h.itemMeta(t, whole.Pid); md.Trim != nil || derefInt64(md.FileDurationMs) != whole.DurationMs {
		t.Errorf("metadata = trim %+v of %v, want none of %d", md.Trim, md.FileDurationMs, whole.DurationMs)
	}
}

// A cue track's stretch of its rip is stated as a trim is, the last one's
// open end closed.
func TestACueTrackStatesItsSpan(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, tracks := cueRip(t, h)
	wantSpan(t, tracks["Cue One"], 0, 3000)
	wantSpan(t, tracks["Cue Two"], 3000, 6000)
}

func TestATrimIsRefusedWithItsReason(t *testing.T) {
	t.Parallel()
	books := t.TempDir()
	if _, err := fixtures.GenerateM4B(filepath.Join(books, "Wren Vale", "Tide Book"), fixtures.Spec{
		Name: "Tide Book", Duration: 6 * time.Second,
		Tags: map[string]string{"TITLE": "Tide Book", "ALBUM": "Tide Book", "ARTIST": "Wren Vale"},
	}); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, service.Root{Name: "books", Path: books, Media: "audiobook"})
	_, tracks := cueRip(t, h)
	alpha := h.itemTitled(t, h.token, "Alpha Song")
	refused := func(pid string, startMS, endMS int64, status int, code, reason string) {
		t.Helper()
		e := refusedAs(t, h.putJSON(t, "/api/v1/items/"+pid+"/trim", map[string]any{"startMs": startMS, "endMs": endMS}), status, code, "a trim refused for "+reason)
		if e.Params == nil || (*e.Params)["reason"] != reason {
			t.Errorf("refusal = %+v, want the reason %s", e, reason)
		}
	}
	refused(h.itemTitled(t, h.token, "Tide Book").Pid, 1000, 2000, 400, "invalid-request", "trim-book")
	refused(tracks["Cue Two"].Pid, 1000, 2000, 400, "invalid-request", "trim-cue-track")
	refused(alpha.Pid, 1000, 1000, 400, "invalid-request", "trim-empty")
	refused(alpha.Pid, 1000, alpha.DurationMs+1, 400, "invalid-request", "trim-outside")
	wantStatus(t, h.putJSON(t, "/api/v1/items/tr-01JZX5N8QW3F4V9T2B7KD3M9R6/trim", map[string]any{"startMs": 0, "endMs": 0}), 404, "a trim of no item")

	wantStatus(t, h.postJSON(t, "/api/v1/library/items/delete", map[string]any{"pids": []string{alpha.Pid}, "mode": "trash"}), 200, "a delete")
	refused(alpha.Pid, 1000, 1500, 409, "conflict", "trim-no-file")
}

// Only the catalog holds a trim, so the track of a read-only library takes one.
func TestATrackOfAReadOnlyLibraryTakesATrim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alpha := h.itemTitled(t, h.token, "Alpha Song")
	lib := decode[Libraries](t, get(t, h.ts, "/api/v1/libraries", h.token)).Libraries[0].Pid
	wantStatus(t, h.putJSON(t, "/api/v1/libraries/"+lib+"/read-only", map[string]any{"readOnly": true}), 200, "read-only")
	h.trim(t, alpha.Pid, 1000, 1500)
	wantSpan(t, h.itemTitled(t, h.token, "Alpha Song"), 1000, 1500)
}

// A save that stages a trim beside other parts applies it last, and one
// that only trims is a save of its own.
func TestACommitAppliesATrimLast(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alpha := h.itemTitled(t, h.token, "Alpha Song")
	got := commitStatuses(metadataCommit(t, h, alpha.Pid, map[string]any{
		"trim":   map[string]any{"startMs": 500, "endMs": 1900},
		"lyrics": map[string]any{"lrc": "[00:00.20]talking\n[00:01.50]first line\n"},
		"fields": map[string]string{"genre": "Ambient"},
	}))
	if len(got) != 3 || got[2] != "trim=committed" {
		t.Fatalf("parts = %v, want the trim last", got)
	}
	md := h.itemMeta(t, alpha.Pid)
	if md.Trim == nil || md.Lyrics == nil || !strings.Contains(deref(md.Lyrics.Lrc), "[00:01.000] first line") {
		t.Errorf("trim %+v, lyrics %q; want the line where it was sung, a second in", md.Trim, deref(md.Lyrics.Lrc))
	}
	if got := commitStatuses(metadataCommit(t, h, alpha.Pid, map[string]any{"trim": map[string]any{"startMs": 0, "endMs": 0}})); len(got) != 1 || got[0] != "trim=committed" {
		t.Errorf("parts = %v, want the trim alone", got)
	}
	refusal := metadataCommit(t, h, alpha.Pid, map[string]any{"trim": map[string]any{"startMs": 1500, "endMs": 1000}})
	if got := commitStatuses(refusal); len(got) != 1 || got[0] != "trim=refused" || refusal.Parts[0].Refusal == nil ||
		refusal.Parts[0].Refusal.Params == nil || (*refusal.Parts[0].Refusal.Params)["reason"] != "trim-empty" {
		t.Errorf("parts = %+v, want the trim refused as its own endpoint refuses it", refusal.Parts)
	}
}

// wantPlays asserts a play-info that sends a track's file whole with the
// stretch of it to play, and answers the bytes behind it.
func wantPlays(t *testing.T, h *harness, pi PlayInfo, startMS, endMS int64, what string) []byte {
	t.Helper()
	if pi.SpanStartMs == nil || *pi.SpanStartMs != startMS || derefInt64(pi.SpanEndMs) != endMS || pi.DurationMs != endMS-startMS || !pi.Seekable {
		t.Errorf("%s: plays %v to %v of its file, %d ms, seekable %v; want %d to %d", what,
			pi.SpanStartMs, pi.SpanEndMs, pi.DurationMs, pi.Seekable, startMS, endMS)
	}
	return fetchBytes(t, h, pi.Url)
}

// engineWindow is the stretch of a file, in samples, the last stream asked of
// the engine was of, "" for all of it.
func engineWindow(h *harness) string {
	all := h.flowLog.all()
	q := all[len(all)-1].q
	if !q.Has("from") && !q.Has("to") {
		return ""
	}
	return q.Get("from") + "-" + q.Get("to")
}

// The app is sent a trimmed track's file whole with the stretch to play,
// whatever the engine is doing. An MP3, which players seek by estimate, the
// engine cuts while it is there.
func TestATrimmedTrackPlaysDirectlyWithItsSpan(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alpha, bravo := h.itemTitled(t, h.token, "Alpha Song").Pid, h.itemTitled(t, h.token, "Bravo Song").Pid
	h.trim(t, alpha, 234, 1456)
	h.trim(t, bravo, 234, 1456)

	up := playInfoOf(t, h, alpha, "")
	whole := wantPlays(t, h, up, 234, 1456, "a FLAC")
	if got := engineWindow(h); got != "" || !strings.HasPrefix(up.Url, "/media/stream?") {
		t.Errorf("a FLAC is cut to %q of %s, want the file", got, up.Url)
	}
	// A limit the file is over makes it an encode, which carries the cut.
	capped := playInfoOf(t, h, alpha, "?maxBitrateKbps=96")
	fetchBytes(t, h, capped.Url)
	if got := engineWindow(h); got != "10319-64209" || capped.SpanStartMs != nil || capped.DurationMs != 1222 {
		t.Errorf("under a limit a FLAC is cut to %q, span %v, %d ms", got, capped.SpanStartMs, capped.DurationMs)
	}
	cut := playInfoOf(t, h, bravo, "")
	fetchBytes(t, h, cut.Url)
	if got := engineWindow(h); got != "10319-64209" || cut.SpanStartMs != nil || cut.DurationMs != 1222 || cut.Seekable {
		t.Errorf("an MP3 is cut to %q, span %v, %d ms, seekable %v", got, cut.SpanStartMs, cut.DurationMs, cut.Seekable)
	}

	takeEngineAway(t, h)
	away := playInfoOf(t, h, alpha, "")
	if got := wantPlays(t, h, away, 234, 1456, "a FLAC with the engine away"); !bytes.Equal(got, whole) {
		t.Error("with the engine away other bytes are served than with it up")
	}
	wantPlays(t, h, playInfoOf(t, h, bravo, ""), 234, 1456, "an MP3 with the engine away")
	fetchBytes(t, h, up.Url)
	resp, err := http.Get(h.ts.URL + cut.Url)
	if err != nil {
		t.Fatal(err)
	}
	wantEngineDown(t, resp, "an MP3's cut")
	// A url minted meanwhile goes on working.
	bringEngineBack(t, h)
	fetchBytes(t, h, away.Url)

	direct := newHarnessDirect(t)
	pid := direct.itemTitled(t, direct.token, "Alpha Song").Pid
	direct.trim(t, pid, 234, 1456)
	wantPlays(t, direct, playInfoOf(t, direct, pid, ""), 234, 1456, "a server without an engine")
}

// Each way a track's format is seeked by estimate or exactly, as the catalog
// reads the file.
func TestTheEngineCutsOnlyWhatPlayersSeekByEstimate(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cut := map[string]bool{"mp3": true, "adts": true, "flac": false, "wav": false, "mp4": false, "ogg": false, "opus": false}
	for name, spec := range map[string]fixtures.Spec{
		"mp3": {Codec: fixtures.CodecMP3}, "adts": {Codec: fixtures.CodecAAC, Container: fixtures.ContainerADTS},
		"flac": {Codec: fixtures.CodecFLAC}, "wav": {Codec: fixtures.CodecPCM}, "mp4": {Codec: fixtures.CodecAAC, Container: fixtures.ContainerMP4},
		"ogg": {Codec: fixtures.CodecVorbis}, "opus": {Codec: fixtures.CodecOpus},
	} {
		spec.Name, spec.Duration, spec.Tags = "seek "+name, 2*time.Second, map[string]string{"TITLE": "Seek " + name, "ARTIST": "Ora Vance"}
		if _, err := fixtures.Generate(h.library, spec); err != nil {
			t.Fatal(err)
		}
	}
	h.rescanAndWait(t)
	for name, want := range cut {
		var pid string
		for _, it := range h.items(t, "?mediaType=music&limit=50").Items {
			if it.Title == "Seek "+name || it.Title == "seek "+name {
				pid = it.Pid
			}
		}
		if pid == "" {
			t.Fatalf("no track of the %s file", name)
		}
		h.trim(t, pid, 500, 1500)
		pi := playInfoOf(t, h, pid, "")
		fetchBytes(t, h, pi.Url)
		if got := engineWindow(h) != ""; got != want || (pi.SpanStartMs == nil) != want {
			t.Errorf("%s: cut by the engine %v with a span from %v, want cut %v", name, got, pi.SpanStartMs, want)
		}
	}
}

// A trim not saved yet plays as it will once it is, whatever trim stands, and
// is refused as saving it would be. Nothing is written for it.
func TestATrimIsPlayedBeforeItIsSaved(t *testing.T) {
	t.Parallel()
	books := t.TempDir()
	if _, err := fixtures.GenerateM4B(filepath.Join(books, "Wren Vale", "Tide Book"), fixtures.Spec{
		Name: "Tide Book", Duration: 6 * time.Second,
		Tags: map[string]string{"TITLE": "Tide Book", "ALBUM": "Tide Book", "ARTIST": "Wren Vale"},
	}); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, service.Root{Name: "books", Path: books, Media: "audiobook"})
	_, tracks := cueRip(t, h)
	alpha, bravo := h.itemTitled(t, h.token, "Alpha Song"), h.itemTitled(t, h.token, "Bravo Song")
	book := h.itemTitled(t, h.token, "Tide Book").Pid
	ask := func(startMS, endMS int64) string {
		return fmt.Sprintf("?trimStartMs=%d&trimEndMs=%d", startMS, endMS)
	}
	previews := func(h *harness, alpha, bravo ItemSummary, cuts bool, state string) {
		t.Helper()
		wantPlays(t, h, playInfoOf(t, h, alpha.Pid, ask(234, 1456)), 234, 1456, state)
		wantPlays(t, h, playInfoOf(t, h, alpha.Pid, ask(234, 0)), 234, alpha.DurationMs, state+", to the end")
		mp3 := playInfoOf(t, h, bravo.Pid, ask(234, 1456))
		if !cuts {
			wantPlays(t, h, mp3, 234, 1456, state+", an MP3")
		} else if fetchBytes(t, h, mp3.Url); engineWindow(h) != "10319-64209" || mp3.SpanStartMs != nil || mp3.DurationMs != 1222 {
			t.Errorf("%s: an MP3 is cut to %q, span %v, %d ms", state, engineWindow(h), mp3.SpanStartMs, mp3.DurationMs)
		}
		// Over one that stands, and taken off again.
		h.trim(t, alpha.Pid, 1000, 1500)
		wantPlays(t, h, playInfoOf(t, h, alpha.Pid, ask(234, 1456)), 234, 1456, state+", over another trim")
		for _, none := range []string{ask(0, 0), ask(0, alpha.DurationMs)} {
			if pi := playInfoOf(t, h, alpha.Pid, none); pi.SpanStartMs != nil || pi.DurationMs != alpha.DurationMs {
				t.Errorf("%s: with the trim off the track plays from %v for %d ms, want all of it", state, pi.SpanStartMs, pi.DurationMs)
			}
		}
		if md := h.itemMeta(t, alpha.Pid); md.Trim == nil || md.Trim.StartMs != 1000 || md.Trim.EndMs != 1500 {
			t.Errorf("%s: the trim is %+v after playing another", state, md.Trim)
		}
		h.trim(t, alpha.Pid, 0, 0)
	}
	refused := func(pid string, startMS, endMS int64, status int, code, reason string) {
		t.Helper()
		e := refusedAs(t, get(t, h.ts, "/api/v1/items/"+pid+"/play-info"+ask(startMS, endMS), h.token), status, code, "a trim played that is refused for "+reason)
		saved := refusedAs(t, h.putJSON(t, "/api/v1/items/"+pid+"/trim", map[string]any{"startMs": startMS, "endMs": endMS}), status, code, "the same saved")
		if e.Params == nil || (*e.Params)["reason"] != reason || e.Message != saved.Message {
			t.Errorf("refusal = %+v, want %q for %s", e, saved.Message, reason)
		}
	}
	refusals := func() {
		t.Helper()
		refused(book, 1000, 2000, 400, "invalid-request", "trim-book")
		refused(book, 0, 0, 400, "invalid-request", "trim-book")
		refused(tracks["Cue Two"].Pid, 1000, 2000, 400, "invalid-request", "trim-cue-track")
		refused(alpha.Pid, 1000, 1000, 400, "invalid-request", "trim-empty")
		refused(alpha.Pid, 1000, alpha.DurationMs+1, 400, "invalid-request", "trim-outside")
		refused(alpha.Pid, alpha.DurationMs, 0, 400, "invalid-request", "trim-empty")
		refused(alpha.Pid, -1, 0, 400, "invalid-request", "trim-outside")
	}

	previews(h, alpha, bravo, true, "the engine up")
	refusals()
	takeEngineAway(t, h)
	previews(h, alpha, bravo, false, "the engine away")
	refusals()
	wantStatus(t, h.postJSON(t, "/api/v1/library/items/delete", map[string]any{"pids": []string{alpha.Pid}, "mode": "trash"}), 200, "a delete")
	refused(alpha.Pid, 1000, 1500, 409, "conflict", "trim-no-file")

	direct := newHarnessDirect(t)
	previews(direct, direct.itemTitled(t, direct.token, "Alpha Song"), direct.itemTitled(t, direct.token, "Bravo Song"), false, "no engine")
}

// A url goes on serving what it was minted for: trimming a song while it
// plays, trimming it again and taking the trim off change none of its bytes.
func TestATrimDuringPlayLeavesTheStreamAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alpha, bravo := h.itemTitled(t, h.token, "Alpha Song").Pid, h.itemTitled(t, h.token, "Bravo Song").Pid
	wholeFile := playInfoOf(t, h, bravo, "").Url
	// Cut a second and a half in, which a trim makes outside the track.
	capped := playInfoOf(t, h, alpha, "?maxBitrateKbps=96&positionMs=1900").Url
	h.trim(t, bravo, 234, 1456)
	trimmed := playInfoOf(t, h, bravo, "").Url
	h.trim(t, alpha, 234, 1000)
	stands := func(when string) {
		t.Helper()
		for _, c := range []struct{ url, window, cut string }{
			{wholeFile, "", ""}, {capped, "", "1.9"}, {trimmed, "10319-64209", ""},
		} {
			fetchBytes(t, h, c.url)
			if got := engineWindow(h); got != c.window || h.flowReq.cut != c.cut {
				t.Errorf("%s: %s serves %q from %q, want %q from %q", when, c.url, got, h.flowReq.cut, c.window, c.cut)
			}
		}
	}
	stands("trimmed")
	h.trim(t, bravo, 500, 900)
	stands("trimmed again")
	h.trim(t, bravo, 0, 0)
	h.trim(t, alpha, 0, 0)
	stands("the trim off")

	// The window is the mint's own: the token binds it.
	u, err := url.Parse(trimmed)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	for _, edit := range []string{"0-88200", ""} {
		q.Del("tw")
		if edit != "" {
			q.Set("tw", edit)
		}
		if got := statusOf(t, h, "/media/stream?"+q.Encode()); got != http.StatusUnauthorized {
			t.Errorf("with the window %q = %d, want 401", edit, got)
		}
	}
	if got := statusOf(t, h, "/media/download?"+u.RawQuery); got != http.StatusUnauthorized {
		t.Errorf("a cut's token on the download route = %d, want 401", got)
	}
}

// A speaker is sent the trimmed stretch. Without the engine it is sent the
// whole file, placed so that the queue's clock is the track's.
func TestASpeakerIsSentATrimmedTrack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alpha, bravo := h.itemTitled(t, h.token, "Alpha Song"), h.itemTitled(t, h.token, "Bravo Song")
	h.trim(t, alpha.Pid, 234, 1456)
	h.trim(t, bravo.Pid, 234, 1456)
	queue := []connect.QueueEntry{{PID: alpha.Pid, DurationMS: 1222}, {PID: bravo.Pid, DurationMS: 1222}}
	send := func(h *harness, kind string, queue []connect.QueueEntry) []connect.MediaItem {
		t.Helper()
		target := connect.EndpointTarget{Kind: kind}
		if kind == connect.KindDLNA {
			target.Formats = []string{"audio/flac", "audio/mpeg"}
		}
		items, err := castResolver(h).StreamItems(context.Background(), adminUserID(t, h), queue, target, "", time.Hour)
		if err != nil || len(items) != len(queue) {
			t.Fatalf("%s is sent %d items, %v", kind, len(items), err)
		}
		return items
	}
	for _, item := range send(h, connect.KindCast, queue) {
		if item.MimeType != "application/vnd.apple.mpegurl" || item.PartStartMS != 0 || item.DurationMS != 1222 {
			t.Errorf("a Chromecast is sent %+v, want the stretch's own presentation", item)
		}
	}
	for i, want := range []string{"audio/flac", "audio/mpeg"} {
		item := send(h, connect.KindDLNA, queue)[i]
		fetchBytes(t, h, item.URL)
		if got := engineWindow(h); got != "10319-64209" || item.MimeType != want || item.PartStartMS != 0 {
			t.Errorf("a renderer is sent %s cut to %q, want %s of the stretch", item.MimeType, got, want)
		}
	}
	// An engine that takes no window in a queue leaves it to single items.
	setPrefs(t, h, adminUserID(t, h), service.Prefs{MusicTransition: service.TransitionGapless})
	if tm, err := castResolver(h).Timeline(context.Background(), adminUserID(t, h), queue, 0, 0, ""); tm != nil || err != nil {
		t.Errorf("a queue no engine renders = %+v, %v; want it left to single items", tm, err)
	}

	whole := func(h *harness, queue []connect.QueueEntry, file int64, state string) {
		t.Helper()
		for _, kind := range []string{connect.KindCast, connect.KindDLNA} {
			for _, item := range send(h, kind, queue) {
				if item.Refusal != nil || item.PartStartMS != -234 || item.DurationMS != file {
					t.Errorf("%s: a %s is sent %+v, want the whole file, which starts 234 ms before the track", state, kind, item)
				}
				fetchBytes(t, h, item.URL)
			}
		}
	}
	takeEngineAway(t, h)
	whole(h, queue[:1], alpha.DurationMs, "the engine away")
	wantEngineAwayRefusal(t, "a trimmed track for the jukebox", deviceRefusal(h, adminUserID(t, h), alpha.Pid, connect.KindJukebox), alpha.Pid)

	direct := newHarnessDirect(t)
	it := direct.itemTitled(t, direct.token, "Alpha Song")
	direct.trim(t, it.Pid, 234, 1456)
	whole(direct, []connect.QueueEntry{{PID: it.Pid, DurationMS: 1222}}, it.DurationMs, "no engine")
}

var audioSrc = regexp.MustCompile(`<audio[^>]* src="([^"]*)"`)

// sharePlayer is the address a share's page gives its first player.
func sharePlayer(t *testing.T, h *harness, share Share) string {
	t.Helper()
	_, page := anon(t, h, http.MethodGet, share.Url, "")
	m := audioSrc.FindSubmatch(page)
	if m == nil {
		t.Fatalf("the page draws no player:\n%s", page)
	}
	return html.UnescapeString(string(m[1]))
}

// A shared track plays its trim: the file with the stretch to play on the
// player's address, or for an MP3 the engine's cut where there is one. The
// download is the original.
func TestASharedTrimmedTrackPlaysItsTrim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alpha, bravo := h.itemTitled(t, h.token, "Alpha Song").Pid, h.itemTitled(t, h.token, "Bravo Song").Pid
	plain := sharePlayer(t, h, shareOf(t, h, bravo, nil))
	h.trim(t, alpha, 234, 1456)
	h.trim(t, bravo, 234, 1456)
	flac, mp3 := shareOf(t, h, alpha, map[string]any{"allowDownload": true}), shareOf(t, h, bravo, nil)
	names, err := filepath.Glob(filepath.Join(h.library, "alpha*"))
	if err != nil || len(names) != 1 {
		t.Fatalf("locating the fixture flac: %v %v", names, err)
	}
	original, err := os.ReadFile(names[0])
	if err != nil {
		t.Fatal(err)
	}
	player := func(share Share, query, fragment, window string) string {
		t.Helper()
		src := sharePlayer(t, h, share)
		path, frag, _ := strings.Cut(src, "#")
		if want := share.Url + "/stream?" + query; path != want || frag != fragment {
			t.Errorf("the player is given %s, want %s#%s", src, want, fragment)
		}
		resp, body := anon(t, h, http.MethodGet, path, "")
		if resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Errorf("%s = %d with %d bytes", path, resp.StatusCode, len(body))
		}
		if got := engineWindow(h); h.bridge.Up() && got != window {
			t.Errorf("%s is cut to %q, want %q", path, got, window)
		}
		return path
	}
	player(flac, "i=0", "t=0.234,1.456", "")
	cut := player(mp3, "i=0&cut=1", "", "10319-64209")
	// The page opened before the trim plays on.
	if resp, _ := anon(t, h, http.MethodGet, plain, ""); resp.StatusCode != http.StatusOK || engineWindow(h) != "" {
		t.Errorf("a player drawn before the trim = %d, cut to %q", resp.StatusCode, engineWindow(h))
	}
	if _, body := anon(t, h, http.MethodGet, flac.Url+"/download", ""); !bytes.Equal(body, original) {
		t.Error("the download is not the original file")
	}
	if _, page := anon(t, h, http.MethodGet, flac.Url, ""); !strings.Contains(string(page), flac.Url+"/download") {
		t.Error("the page offers no download")
	}

	takeEngineAway(t, h)
	player(flac, "i=0", "t=0.234,1.456", "")
	player(mp3, "i=0", "t=0.234,1.456", "")
	resp, body := anon(t, h, http.MethodGet, cut, "")
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "streaming-engine") {
		t.Errorf("a cut with the engine away = %d %s, want the outage's refusal", resp.StatusCode, body)
	}
}

// A phone that was offline while a track was trimmed sends where its listener
// stood by the track as it was, past the end the track has now.
func TestAPlaceFromBeforeATrimKeepsItsSpot(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alpha := h.itemTitled(t, h.token, "Alpha Song")
	reached := time.Now().UTC().Format(time.RFC3339Nano)
	h.trim(t, alpha.Pid, 1000, 0)
	wantStatus(t, h.putJSON(t, "/api/v1/items/"+alpha.Pid+"/play-state", map[string]any{"positionMs": 1500, "recordedAt": reached}), 204, "a place sent late")
	if st := decode[PlayState](t, get(t, h.ts, "/api/v1/items/"+alpha.Pid+"/play-state", h.token)); st.PositionMs != 500 {
		t.Errorf("1500 of the whole file reads %d of a track that starts at 1000, want 500", st.PositionMs)
	}
	// At the end the track has now it is the end, as ever.
	wantStatus(t, h.putJSON(t, "/api/v1/items/"+alpha.Pid+"/play-state", map[string]any{"positionMs": 1000, "recordedAt": time.Now().UTC().Format(time.RFC3339Nano)}), 204, "its end sent late")
	if st := decode[PlayState](t, get(t, h.ts, "/api/v1/items/"+alpha.Pid+"/play-state", h.token)); st.PositionMs != 0 {
		t.Errorf("the track's end reads %d, want no place", st.PositionMs)
	}
}
