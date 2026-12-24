package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/bridge/flow"
	"github.com/colespringer/waxdeck/server/internal/connect"
	"github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// castResolver rebuilds the resolver the harness wired into connect, so
// these tests can drive StreamItems with a chosen endpoint target
// instead of standing up a fake renderer to reach it.
func castResolver(h *harness) *ConnectResolver {
	return &ConnectResolver{Svc: h.svc, Bridge: h.bridge, Media: h.media}
}

// adminUserID is the account the harness bootstrapped, which is the one
// the resolver resolves visibility against.
func adminUserID(t *testing.T, h *harness) string {
	t.Helper()
	return bootstrap(t, h.ts).User.Id
}

func castEntries(t *testing.T, h *harness, titles ...string) []connect.QueueEntry {
	t.Helper()
	byTitle := map[string]ItemSummary{}
	for _, it := range h.items(t, "?mediaType=music").Items {
		byTitle[it.Title] = it
	}
	out := make([]connect.QueueEntry, 0, len(titles))
	for _, title := range titles {
		it, ok := byTitle[title]
		if !ok {
			t.Fatalf("no item titled %q in the demo library: %v", title, byTitle)
		}
		out = append(out, connect.QueueEntry{PID: it.Pid, Title: it.Title, DurationMS: 30_000})
	}
	return out
}

func TestStreamItemsNegotiatesRendererFormat(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r := castResolver(h)
	entries := castEntries(t, h, "Alpha Song")
	ctx := context.Background()
	userID := adminUserID(t, h)

	cases := []struct {
		name     string
		target   connect.EndpointTarget
		wantFmt  string
		wantMime string
	}{
		{
			// The floor, which is what every renderer got before
			// negotiation existed. A renderer that says nothing still
			// gets it.
			name:     "a renderer that declared nothing",
			target:   connect.EndpointTarget{Kind: connect.KindDLNA},
			wantFmt:  "mp3",
			wantMime: "audio/mpeg",
		},
		{
			// Alpha Song is flac, so a renderer that plays flac gets the
			// file itself: no fmt on the URL, the container's own media
			// type, and no engine session spent.
			name: "a renderer that takes flac gets the flac file",
			target: connect.EndpointTarget{
				Kind:    connect.KindDLNA,
				Formats: []string{"audio/mpeg", "audio/flac"},
			},
			wantFmt:  "",
			wantMime: "audio/flac",
		},
		{
			// ...and the renderer's own spelling comes back on the res
			// element, not ours. A resource declaring a type absent from
			// the sink is one a strict renderer refuses to load.
			name: "a renderer spelling it x-flac gets that spelling back",
			target: connect.EndpointTarget{
				Kind:    connect.KindDLNA,
				Formats: []string{"audio/x-flac"},
			},
			wantFmt:  "",
			wantMime: "audio/x-flac",
		},
		{
			name: "a renderer that takes mp3 only still transcodes",
			target: connect.EndpointTarget{
				Kind:    connect.KindDLNA,
				Formats: []string{"audio/mpeg"},
			},
			wantFmt:  "mp3",
			wantMime: "audio/mpeg",
		},
		{
			// The test renderer's own default profile. Ranking wav above
			// mp3 because it is lossless would send 1.4 Mbit/s of PCM
			// for every flac track on the most ordinary renderer there
			// is, where mp3 was sent before.
			name: "mp3 plus wav does not become wav",
			target: connect.EndpointTarget{
				Kind:    connect.KindDLNA,
				Formats: []string{"audio/mpeg", "audio/wav"},
			},
			wantFmt:  "mp3",
			wantMime: "audio/mpeg",
		},
		{
			// Not negotiable: the jukebox reads a wav preamble off its
			// input and fails on anything else, so what the endpoint
			// might also accept is beside the point.
			name:     "the jukebox is not negotiated",
			target:   connect.EndpointTarget{Kind: connect.KindJukebox, Formats: []string{"audio/flac"}},
			wantFmt:  "wav",
			wantMime: "audio/wav",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items, err := r.StreamItems(ctx, userID, entries, tc.target, "http://192.0.2.10:4420", 30*time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 1 {
				t.Fatalf("items = %d, want 1", len(items))
			}
			u, err := url.Parse(items[0].URL)
			if err != nil {
				t.Fatal(err)
			}
			if got := u.Query().Get("fmt"); got != tc.wantFmt {
				t.Errorf("forced format = %q, want %q", got, tc.wantFmt)
			}
			if items[0].MimeType != tc.wantMime {
				t.Errorf("mime type = %q, want %q", items[0].MimeType, tc.wantMime)
			}
		})
	}
}

// A lossy source is the case the intersection reading gets wrong: a
// renderer advertising flac must not make the server inflate an mp3
// into it.
func TestStreamItemsNeverInflatesALossySource(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r := castResolver(h)
	entries := castEntries(t, h, "Bravo Song") // mp3 in the demo library
	items, err := r.StreamItems(context.Background(), adminUserID(t, h), entries,
		connect.EndpointTarget{Kind: connect.KindDLNA, Formats: []string{"audio/flac"}},
		"http://192.0.2.10:4420", 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(items[0].URL)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("fmt"); got == "flac" {
		t.Fatal("an mp3 source was transcoded to flac for a renderer that merely accepts flac")
	}
	// The floor the negotiation lands on is mp3, which this source
	// already is, so the mint drops the hint and the renderer is handed
	// the file itself: same media type, no re-encode, no session slot.
	if got := u.Query().Get("fmt"); got != "" {
		t.Fatalf("forced format = %q, want the source's own bytes", got)
	}
	if items[0].MimeType != "audio/mpeg" {
		t.Fatalf("mime type = %q, want audio/mpeg", items[0].MimeType)
	}
}

func TestStreamItemsMintsFetchableArt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r := castResolver(h)
	entries := castEntries(t, h, "Alpha Song")
	// The demo fixtures carry no covers, so give this one something to
	// serve; the endpoint's own fallback chain is the art endpoint's and
	// is tested there.
	wantStatus(t, metadataPutBytes(t, h.ts, "/api/v1/items/"+entries[0].PID+"/artwork", h.token, tinyPNG(t)),
		200, "set cover")
	items, err := r.StreamItems(context.Background(), adminUserID(t, h), entries,
		connect.EndpointTarget{Kind: connect.KindCast}, h.ts.URL, 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	art := items[0].ArtURL
	if art == "" {
		t.Fatal("a cast item carries no art URL")
	}
	if !strings.HasPrefix(art, h.ts.URL+"/media/art?") {
		t.Fatalf("art URL = %q, want an absolute /media/art URL", art)
	}

	// The point of the endpoint: a device with no session fetches it
	// with nothing but the URL it was handed.
	resp, err := http.Get(art)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("art status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/") {
		t.Fatalf("art content type = %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("art Cache-Control = %q, want no-store: the URL carries a credential", cc)
	}

	// The token binds one pid. Pointing the same token at another item
	// is the attack this shape exists to refuse.
	other := castEntries(t, h, "Bravo Song")
	u, _ := url.Parse(art)
	q := u.Query()
	q.Set("pid", other[0].PID)
	u.RawQuery = q.Encode()
	resp2, err := http.Get(u.String())
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 401 {
		t.Fatalf("art for another pid = %d, want 401", resp2.StatusCode)
	}

	// No token at all is the same refusal.
	q.Del("mt")
	u.RawQuery = q.Encode()
	resp3, err := http.Get(u.String())
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != 401 {
		t.Fatalf("art without a token = %d, want 401", resp3.StatusCode)
	}
}

// TestStreamItemsSplitsAMultiPartBook pins the resolver's half of
// playing a book on a device: one media item per backing file, each
// naming the entry it belongs to and where it starts on the book's own
// timeline. The session manager reads positions back through exactly
// those two fields, so a wrong one is a listener losing their place
// mid-book rather than anything that fails to compile.
func TestStreamItemsSplitsAMultiPartBook(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, err := fixtures.GenerateBook(h.library); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	books := h.items(t, "?mediaType=audiobook")
	if len(books.Items) != 1 {
		t.Fatalf("audiobooks = %d, want the fixture's one", len(books.Items))
	}
	book := books.Items[0]
	entries := []connect.QueueEntry{
		{PID: book.Pid, Title: book.Title, DurationMS: book.DurationMs},
	}

	r := castResolver(h)
	items, err := r.StreamItems(context.Background(), adminUserID(t, h), entries,
		connect.EndpointTarget{Kind: connect.KindCast}, h.ts.URL, 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("a three-part book rendered %d items", len(items))
	}
	var start int64
	seen := map[string]bool{}
	for i, item := range items {
		if item.PID != book.Pid {
			t.Fatalf("item %d names %q rather than the book", i, item.PID)
		}
		if item.Entry != 0 {
			t.Fatalf("item %d belongs to entry %d; the book is entry 0", i, item.Entry)
		}
		if item.PartStartMS != start {
			t.Fatalf("part %d starts at %dms, want %d on the book timeline", i, item.PartStartMS, start)
		}
		if item.DurationMS <= 0 {
			t.Fatalf("part %d has no duration", i)
		}
		start += item.DurationMS
		if seen[item.URL] {
			t.Fatalf("part %d fetches the same bytes as an earlier one: %s", i, item.URL)
		}
		seen[item.URL] = true

		// A device fetches these itself, with nothing but the URL.
		resp, err := http.Get(item.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("part %d answered %d", i, resp.StatusCode)
		}
	}
	// The parts add up to the entry the queue holds, which is what
	// every position on this session is expressed in.
	if start != book.DurationMs {
		t.Fatalf("the parts cover %dms of a %dms book", start, book.DurationMs)
	}

	// The timeline is off for such a queue: parts have a reading order
	// one continuous stream cannot carry.
	tm, err := r.Timeline(context.Background(), adminUserID(t, h), entries, 0, 0, h.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	if tm != nil {
		t.Fatal("a queue holding a multi-file book still minted a timeline")
	}
}

// TestBookPiecesResolveInOnePass pins the shape that keeps a book's
// parts off the catalog one at a time: one call answers for every
// part, and both views of a part - the engine's source and the
// original file - come off the same row, so which one a server can use
// costs it nothing. A regression to per-part resolution has to delete
// this call to happen.
func TestBookPiecesResolveInOnePass(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	if _, err := fixtures.GenerateBook(h.library); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	books := h.items(t, "?mediaType=audiobook")
	if len(books.Items) != 1 {
		t.Fatalf("audiobooks = %d, want the fixture's one", len(books.Items))
	}
	book := books.Items[0]
	uc, err := h.svc.Grants.UserCtxByID(ctx, adminUserID(t, h))
	if err != nil {
		t.Fatal(err)
	}

	pieces, err := h.svc.Playback.BookPieces(ctx, uc, book.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if len(pieces) != 3 {
		t.Fatalf("pieces = %d, want one per part of the fixture book", len(pieces))
	}
	var start int64
	seen := map[string]bool{}
	for i, p := range pieces {
		if p.Part.StartMS != start || p.Part.DurationMS <= 0 {
			t.Fatalf("part %d sits at %d for %dms, want it to start at %d", i, p.Part.StartMS, p.Part.DurationMS, start)
		}
		start += p.Part.DurationMS
		if p.Src.Path == "" || p.Src.Path != p.File.Path {
			t.Fatalf("part %d: the source and the file disagree (%q vs %q), so they came off different reads",
				i, p.Src.Path, p.File.Path)
		}
		if seen[p.Src.Path] {
			t.Fatalf("part %d resolves to a file an earlier part already had: %s", i, p.Src.Path)
		}
		seen[p.Src.Path] = true
		if p.Src.DurationMS != p.Part.DurationMS {
			t.Fatalf("part %d streams %dms of a %dms part", i, p.Src.DurationMS, p.Part.DurationMS)
		}
		// Spoken word, which is what voice boost derives its gain from
		// and what StreamSource sets for a book.
		if !p.Src.SpokenWord {
			t.Fatalf("part %d is not marked spoken word", i)
		}
		if p.File.ETag == "" || p.File.MimeType == "" {
			t.Fatalf("part %d has no fetchable identity: %+v", i, p.File)
		}
	}
	if start != book.DurationMs {
		t.Fatalf("the parts cover %dms of a %dms book", start, book.DurationMs)
	}

	// Nothing else lays out as pieces: a track is served whole.
	track := h.items(t, "?mediaType=music").Items[0]
	if got, err := h.svc.Playback.BookPieces(ctx, uc, track.Pid); err != nil || got != nil {
		t.Fatalf("a track laid out as %+v (err %v), want nothing", got, err)
	}
}

// A cast queue's gapless rendering is minted from the session's stored
// queue, so every entry is checked against the owner's reach as the
// REST mint checks it: once the owner can no longer see an entry, no
// timeline is minted and the per-item load, which refuses it, decides.
func TestCastTimelineChecksEveryEntry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	items := h.items(t, "?mediaType=music").Items
	id, _, _ := mediaListener(t, h, "caster", nil)
	entries := []connect.QueueEntry{{PID: items[0].Pid}, {PID: items[1].Pid}}
	setPrefs(t, h, id, service.Prefs{MusicTransition: service.TransitionGapless})
	r := castResolver(h)
	if tm, err := r.Timeline(ctx, id, entries, 0, 0, h.ts.URL); err != nil || tm == nil {
		t.Fatalf("a visible queue's timeline = %v, %v", tm, err)
	}

	lib := decodeStatus[Library](t, h.postJSON(t, "/api/v1/libraries", map[string]any{
		"name": "elsewhere", "path": t.TempDir(),
	}), 201, "a second library")
	wantStatus(t, h.patchJSON(t, "/api/v1/users/"+id, map[string]any{
		"libraryAccess": map[string]any{"mode": "granted", "libraryPids": []string{lib.Pid}},
	}), 200, "narrowing the grant")
	if tm, err := r.Timeline(ctx, id, entries, 0, 0, h.ts.URL); tm != nil {
		t.Errorf("a queue its owner can no longer see minted a timeline (%v)", err)
	}
}

// setPrefs stores p as the account's whole preference document.
func setPrefs(t *testing.T, h *harness, userID string, p service.Prefs) {
	t.Helper()
	uc, err := h.svc.Grants.UserCtxByID(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Identity.PutPrefs(context.Background(), uc, p); err != nil {
		t.Fatal(err)
	}
}

// A cast queue is one rendered stream only where its owner's music joins
// or fades between tracks: standard is the device's own break, and spoken
// word is never rendered into a queue, whose one fade covers every seam.
func TestCastTimelineFollowsTheMusicTransition(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	if _, err := fixtures.GenerateBook(h.library); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	owner := adminUserID(t, h)
	music := castEntries(t, h, "Alpha Song", "Bravo Song")
	book := h.items(t, "?mediaType=audiobook").Items[0]
	r := castResolver(h)

	for _, c := range []struct {
		name    string
		prefs   service.Prefs
		entries []connect.QueueEntry
		renders bool
		fade    string
	}{
		{"nothing chosen", service.Prefs{}, music, false, ""},
		{"standard", service.Prefs{MusicTransition: service.TransitionStandard, CrossfadeSeconds: 8}, music, false, ""},
		{"gapless, a length left over", service.Prefs{MusicTransition: service.TransitionGapless, CrossfadeSeconds: 8}, music, true, ""},
		// The shorter of the two lasts two seconds, and half of it is all
		// the fade it can carry.
		{"crossfade", service.Prefs{MusicTransition: service.TransitionCrossfade, CrossfadeSeconds: 2}, music, true, "0.9"},
		{"crossfade of no named length", service.Prefs{MusicTransition: service.TransitionCrossfade}, music, true, "0.9"},
		{"a book among the music", service.Prefs{MusicTransition: service.TransitionGapless}, append(slices.Clone(music), connect.QueueEntry{PID: book.Pid}), false, ""},
	} {
		setPrefs(t, h, owner, c.prefs)
		tm, err := r.Timeline(ctx, owner, c.entries, 0, 0, h.ts.URL)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if (tm != nil) != c.renders {
			t.Fatalf("%s: rendered %v, want %v", c.name, tm != nil, c.renders)
		}
		if tm == nil {
			continue
		}
		u, err := url.Parse(tm.Item.URL)
		if err != nil {
			t.Fatal(err)
		}
		// The rendering key is format, gain, and fade.
		key := strings.Split(u.Query().Get("rk"), "~")
		if len(key) != 3 || key[2] != c.fade && (c.fade != "" || key[2] != "0") {
			t.Fatalf("%s: rendering key %q, want a fade of %q", c.name, key, c.fade)
		}
		if fade, _ := strconv.ParseFloat(key[2], 64); float64(tm.FadeMS) != fade*1000 {
			t.Errorf("%s: says it fades for %d ms, want %s s", c.name, tm.FadeMS, key[2])
		}
	}
}

// Under Standard a cast queue goes out item by item, each as the file the
// receiver decodes or as that item's own rendering.
func TestStreamItemsSendsAChromecastWhatItDecodes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	specs := []fixtures.Spec{
		{Name: "itunes rip", Codec: fixtures.CodecALAC, Duration: 3 * time.Second,
			Tags: map[string]string{"TITLE": "Ripped Song", "ARTIST": "Ora Vance", "ALBUM": "The Rip"}},
		{Name: "studio master", Codec: fixtures.CodecFLAC, SampleRate: 192_000, Duration: time.Second,
			Tags: map[string]string{"TITLE": "Studio Master", "ARTIST": "Ora Vance", "ALBUM": "The Rip"}},
	}
	if _, err := fixtures.Generate(h.library, specs...); err != nil {
		t.Fatal(err)
	}
	var parts []fixtures.Spec
	for part := range 2 {
		parts = append(parts, fixtures.Spec{
			Name: fmt.Sprintf("%02d - Part", part+1), Codec: fixtures.CodecALAC, Duration: 2 * time.Second,
			Tags: map[string]string{"TITLE": fmt.Sprintf("Part %d", part+1), "ARTIST": "Ora Vance", "ALBUM": "Lossless Book",
				"GENRE": "Audiobook", "TRACKNUMBER": strconv.Itoa(part + 1)},
		})
	}
	if _, err := fixtures.Generate(filepath.Join(h.library, "Ora Vance", "Lossless Book"), parts...); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	entries := castEntries(t, h, "Alpha Song", "Ripped Song", "Studio Master")
	for _, book := range h.items(t, "?mediaType=audiobook").Items {
		entries = append(entries, connect.QueueEntry{PID: book.Pid, Title: book.Title, DurationMS: book.DurationMs})
	}
	items, err := castResolver(h).StreamItems(t.Context(), adminUserID(t, h), entries,
		connect.EndpointTarget{Kind: connect.KindCast}, h.ts.URL, 5*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 5 {
		t.Fatalf("%d items for three tracks and a book in two parts", len(items))
	}
	if items[0].MimeType != "audio/flac" || !strings.Contains(items[0].URL, "/media/stream?") {
		t.Errorf("a FLAC goes as %s %s, want the file", items[0].MimeType, items[0].URL)
	}
	for i, what := range []string{"an ALAC", "a FLAC at 192 kHz", "a book's first part in ALAC", "its second"} {
		item := items[i+1]
		if item.MimeType != "application/vnd.apple.mpegurl" {
			t.Errorf("%s goes as %s %s, want a rendering", what, item.MimeType, item.URL)
			continue
		}
		resp, err := http.Get(item.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("the rendering of %s answers %d", what, resp.StatusCode)
		}
	}
}

// A crossfaded queue started part way in is rendered from there, and one
// started past the fade, or without one, whole.
func TestCastTimelineBeginsWhereAStartWouldSoundTheTrackBefore(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	owner := adminUserID(t, h)
	music := castEntries(t, h, "Alpha Song", "Bravo Song")
	r := castResolver(h)
	fade := service.Prefs{MusicTransition: service.TransitionCrossfade, CrossfadeSeconds: 2}
	for _, c := range []struct {
		name       string
		prefs      service.Prefs
		index      int
		positionMS int64
		first      int
		fades      bool
	}{
		{"the head of the queue", fade, 0, 0, 0, true},
		{"the second track", fade, 1, 0, 1, true},
		{"the second track, past its fade", fade, 1, 1_500, 0, true},
		{"the second track, joined", service.Prefs{MusicTransition: service.TransitionGapless}, 1, 0, 0, false},
	} {
		setPrefs(t, h, owner, c.prefs)
		tm, err := r.Timeline(t.Context(), owner, music, c.index, c.positionMS, h.ts.URL)
		if err != nil || tm == nil {
			t.Fatalf("%s: %v %v", c.name, tm, err)
		}
		if tm.First != c.first || len(tm.Boundaries) != len(music)-c.first || tm.Boundaries[0].PID != music[c.first].PID {
			t.Errorf("%s: begins at %d with %d members, want %d", c.name, tm.First, len(tm.Boundaries), c.first)
		}
		if tm.Item.Title != music[c.first].Title {
			t.Errorf("%s: called %q, want what it begins with", c.name, tm.Item.Title)
		}
		// What a seek reads to tell where a start would still sound the
		// track before.
		if (tm.FadeMS > 0) != c.fades {
			t.Errorf("%s: says it fades for %d ms", c.name, tm.FadeMS)
		}
	}
}

// One level covers a queue, wherever its rendering begins: a skip that
// begins another is not to make a track louder or quieter.
func TestACastQueueKeepsItsLevelWhereverItBegins(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	owner := adminUserID(t, h)
	music := castEntries(t, h, "Alpha Song", "Bravo Song")
	peak := -14.0
	for i, lufs := range []float64{-30, -22} {
		src, err := h.svc.Playback.StreamSource(t.Context(), music[i].PID, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := h.store.PutSilenceMap(t.Context(), db.SilenceMap{EssenceHash: src.EssenceHash, Spans: "[]", IntegratedLUFS: &lufs, TruePeakDB: &peak}); err != nil {
			t.Fatal(err)
		}
	}
	setPrefs(t, h, owner, service.Prefs{MusicTransition: service.TransitionCrossfade, CrossfadeSeconds: 2, ReplayGain: true})
	var levels []string
	for index := range music {
		tm, err := castResolver(h).Timeline(t.Context(), owner, music, index, 0, h.ts.URL)
		if err != nil || tm == nil || tm.First != index {
			t.Fatalf("from entry %d: %+v %v", index, tm, err)
		}
		u, err := url.Parse(tm.Item.URL)
		if err != nil {
			t.Fatal(err)
		}
		levels = append(levels, strings.Split(u.Query().Get("rk"), "~")[1])
	}
	if levels[0] == "off" || levels[0] != levels[1] {
		t.Errorf("rendered at %q from the first and from the second, want one level", levels)
	}
}

// With nothing to convert it, what a Chromecast does not decode is not sent
// to it, and says why.
func TestStreamItemsSaysWhatAChromecastCannotPlay(t *testing.T) {
	t.Parallel()
	away := newHarness(t)
	for _, c := range []struct {
		name    string
		h       *harness
		feature string
	}{
		{"without an engine", newHarnessDirect(t), "cast-format"},
		{"with the engine away", away, flow.FeatureStreamingEngine},
	} {
		if _, err := fixtures.Generate(c.h.library,
			fixtures.Spec{Name: "itunes rip", Codec: fixtures.CodecALAC, Duration: time.Second,
				Tags: map[string]string{"TITLE": "Ripped Song", "ARTIST": "Ora Vance", "ALBUM": "The Rip"}},
			fixtures.Spec{Name: "studio master", Codec: fixtures.CodecFLAC, SampleRate: 192_000, Duration: time.Second,
				Tags: map[string]string{"TITLE": "Studio Master", "ARTIST": "Ora Vance", "ALBUM": "The Rip"}},
		); err != nil {
			t.Fatal(err)
		}
		var parts []fixtures.Spec
		for part := range 2 {
			parts = append(parts, fixtures.Spec{Name: fmt.Sprintf("%02d - Part", part+1), Codec: fixtures.CodecALAC, Duration: time.Second,
				Tags: map[string]string{"TITLE": fmt.Sprintf("Part %d", part+1), "ARTIST": "Ora Vance", "ALBUM": "Lossless Book",
					"GENRE": "Audiobook", "TRACKNUMBER": strconv.Itoa(part + 1)}})
		}
		if _, err := fixtures.Generate(filepath.Join(c.h.library, "Ora Vance", "Lossless Book"), parts...); err != nil {
			t.Fatal(err)
		}
		c.h.rescanAndWait(t)
		entries := castEntries(t, c.h, "Alpha Song", "Ripped Song", "Studio Master")
		for _, book := range c.h.items(t, "?mediaType=audiobook").Items {
			entries = append(entries, connect.QueueEntry{PID: book.Pid})
		}
		if c.h == away {
			takeEngineAway(t, away)
		}
		for _, kind := range []string{connect.KindCast, connect.KindDLNA} {
			items, err := castResolver(c.h).StreamItems(t.Context(), adminUserID(t, c.h), entries,
				connect.EndpointTarget{Kind: kind}, "", time.Hour)
			if err != nil || len(items) != 5 {
				t.Fatalf("%s, %s: %d items, %v", c.name, kind, len(items), err)
			}
			for i, item := range items {
				var why connect.InvalidError
				if refused := errors.As(item.Refusal, &why); refused != (kind == connect.KindCast && i > 0) {
					t.Errorf("%s, %s: item %d refused %v", c.name, kind, i, item.Refusal)
				} else if refused && (why.Code != "feature-unavailable" || why.Params["feature"] != c.feature || why.Params["pid"] != item.PID) {
					t.Errorf("%s: item %d refused as %+v", c.name, i, why)
				}
			}
		}
	}
}

// A codec no scan read may be one it decodes: the file is worth a try.
func TestAChromecastIsNotRefusedWhatNobodyKnows(t *testing.T) {
	t.Parallel()
	r := &ConnectResolver{}
	if why := r.castRefusal("tr-1", flow.Source{Container: "mp4"}); why != nil {
		t.Errorf("refused: %v", why)
	}
	if why := r.castRefusal("tr-1", flow.Source{Container: "mp4", Codec: "alac"}); why == nil {
		t.Error("an ALAC is sent as it is")
	}
}

func TestFadeAcrossFitsTheShortestTrack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		asked float64
		ms    []int64
		want  float64
	}{
		{"room for it everywhere", 12, []int64{180_000, 24_200, 240_000}, 12},
		{"an interlude", 12, []int64{180_000, 10_000, 240_000}, 4.9},
		{"a sting too short to fade", 6, []int64{180_000, 900, 240_000}, 0},
		{"a length nobody knows", 6, []int64{180_000, 0}, 6},
		{"no fade asked for", 0, []int64{180_000, 10_000}, 0},
	} {
		members := make([]flow.TimelineMember, len(c.ms))
		for i, ms := range c.ms {
			members[i].Src.DurationMS = ms
		}
		if got := fadeAcross(c.asked, members); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
