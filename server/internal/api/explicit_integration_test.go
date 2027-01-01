package api

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxlabel/tag"
)

// stickerLibrary adds two albums whose files say what they are of their
// words: "Mixed Sleeve" by The Sleeves holds an explicit, a clean and an
// unmarked song, and both songs of "All Sticker" by Sticker Only are
// explicit. It answers the songs' pids by title and the albums' by name.
func stickerLibrary(t *testing.T, h *harness) (songs, albums map[string]string) {
	t.Helper()
	song := func(title, artist, album, advisory string, d time.Duration) fixtures.Spec {
		tags := map[string]string{"TITLE": title, "ARTIST": artist, "ALBUMARTIST": artist, "ALBUM": album, "GENRE": "Sleeve Rock"}
		if advisory != "" {
			tags["ITUNESADVISORY"] = advisory
		}
		return fixtures.Spec{Name: title, Codec: fixtures.CodecFLAC, Duration: d, Tags: tags}
	}
	if _, err := fixtures.Generate(h.library,
		song("Swear Box", "The Sleeves", "Mixed Sleeve", "1", 2100*time.Millisecond),
		song("Radio Cut", "The Sleeves", "Mixed Sleeve", "2", 2300*time.Millisecond),
		song("Quiet One", "The Sleeves", "Mixed Sleeve", "", 2500*time.Millisecond),
		song("Loud Mouth", "Sticker Only", "All Sticker", "1", 2700*time.Millisecond),
		song("Louder Mouth", "Sticker Only", "All Sticker", "4", 2900*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	songs, albums = map[string]string{}, map[string]string{}
	for _, it := range h.items(t, "?mediaType=music").Items {
		songs[it.Title] = it.Pid
		albums[deref(it.Album)] = deref(it.AlbumPid)
	}
	for _, title := range []string{"Swear Box", "Radio Cut", "Quiet One", "Loud Mouth", "Louder Mouth"} {
		if songs[title] == "" {
			t.Fatalf("%q did not scan: %v", title, songs)
		}
	}
	return songs, albums
}

// An account without explicit content neither sees nor plays a song that
// says it is explicit, on any surface, and an album or an artist with
// nothing else is not there either. Every count is what the list holds.
func TestAnAccountWithoutExplicitContentSeesNoExplicitSong(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	songs, albums := stickerLibrary(t, h)
	hidden := map[string]bool{songs["Swear Box"]: true, songs["Loud Mouth"]: true, songs["Louder Mouth"]: true}
	mixed, sticker := albums["Mixed Sleeve"], albums["All Sticker"]
	stickerArtist := deref(decode[AlbumDetail](t, get(t, h.ts, "/api/v1/albums/"+sticker, h.token)).ArtistPid)
	shared := decodeStatus[Playlist](t, h.postJSON(t, "/api/v1/playlists", map[string]any{
		"name": "Shared", "kind": "static", "visibility": "shared", "itemPids": []string{songs["Swear Box"], songs["Radio Cut"]},
	}), 201, "the shared playlist")
	kid := restrictedListener(t, h, "kid")

	listed := func(path string) []ItemSummary {
		t.Helper()
		page := decodeStatus[ItemPage](t, get(t, h.ts, path, kid), 200, path)
		for _, it := range page.Items {
			if hidden[it.Pid] {
				t.Errorf("%s offers %q", path, it.Title)
			}
		}
		return page.Items
	}
	listed("/api/v1/library/items?mediaType=music&limit=100")
	listed("/api/v1/library/browse?list=recently-added&limit=100")
	listed("/api/v1/library/browse?list=random&limit=100")
	if got := listed("/api/v1/library/items?facet=album&facetKey=" + strings.TrimPrefix(mixed, "al-")); len(got) != 2 {
		t.Errorf("the mixed album's page lists %d songs, want its two others", len(got))
	}

	// The index pages: no bucket counts what its list leaves out.
	for _, dimension := range []string{"album", "artist", "genre", "kind"} {
		page := decodeStatus[FacetPage](t, get(t, h.ts, "/api/v1/library/facets?dimension="+dimension+"&limit=100", kid), 200, dimension)
		for _, b := range page.Buckets {
			if b.Label == "All Sticker" || b.Label == "Sticker Only" {
				t.Errorf("the %s index lists %q, which opens onto nothing", dimension, b.Label)
			}
			q := "/api/v1/library/items?limit=100&facet=" + dimension + "&facetKey=" + url.QueryEscape(b.Key)
			if got := listed(q); len(got) != b.Count {
				t.Errorf("the %s index counts %d under %q, its list holds %d", dimension, b.Count, b.Label, len(got))
			}
		}
	}

	if d := decodeStatus[AlbumDetail](t, get(t, h.ts, "/api/v1/albums/"+mixed, kid), 200, "the mixed album"); d.TrackCount == nil || *d.TrackCount != 2 || d.ItemCount != nil && *d.ItemCount != 2 {
		t.Errorf("the mixed album = %+v, want it to count 2 songs", d)
	}
	wantStatus(t, get(t, h.ts, "/api/v1/albums/"+sticker, kid), 404, "the album of explicit songs alone")
	wantStatus(t, get(t, h.ts, "/api/v1/items/"+sticker+"/art", kid), 404, "its cover")
	cards := decodeStatus[EntityCardList](t, reqAs(t, h, "POST", "/api/v1/library/entities", kid,
		map[string]any{"pids": []string{mixed, sticker, stickerArtist}}), 200, "cards")
	for _, c := range cards.Entities {
		if c.Pid != mixed {
			t.Errorf("a card for %q, which opens onto nothing", c.Title)
		} else if c.ItemCount != nil && *c.ItemCount != 2 {
			t.Errorf("the mixed album's card counts %d songs, want 2", *c.ItemCount)
		}
	}

	for _, q := range []string{"Swear Box", "Sticker", "Mouth"} {
		hits := decodeStatus[SearchResults](t, get(t, h.ts, "/api/v1/library/search?q="+url.QueryEscape(q), kid), 200, "search")
		for _, hit := range slices.Concat(hits.Tracks, hits.Albums, hits.Artists) {
			// The album and the artist a hidden song matched by keep others to show.
			if hit.Title != "Mixed Sleeve" && hit.Title != "The Sleeves" {
				t.Errorf("searching %q finds the %s %q", q, hit.Kind, hit.Title)
			}
		}
	}

	entries := decodeStatus[PlaylistItemsPage](t, get(t, h.ts, "/api/v1/playlists/"+shared.Pid+"/items", kid), 200, "the shared list").Entries
	if len(entries) != 1 || entries[0].Item.Pid != songs["Radio Cut"] {
		t.Errorf("the shared list shows %d songs, want the clean one alone", len(entries))
	}
	if got := decodeStatus[Playlist](t, get(t, h.ts, "/api/v1/playlists/"+shared.Pid, kid), 200, "the shared list's header"); got.ItemCount == nil || *got.ItemCount != 1 {
		t.Errorf("the shared list = %+v, want it to count 1", got)
	}

	mix := decodeStatus[InstantMix](t, reqAs(t, h, "POST", "/api/v1/mixes/instant", kid,
		map[string]any{"genre": "Sleeve Rock", "size": 50}), 200, "a mix")
	for _, it := range mix.Items {
		if hidden[it.Pid] {
			t.Errorf("a mix holds %q", it.Title)
		}
	}

	for _, verb := range []string{"", "/play-info", "/download-info", "/lyrics", "/art", "/waveform", "/play-state"} {
		wantStatus(t, get(t, h.ts, "/api/v1/items/"+songs["Swear Box"]+verb, kid), 404, "an explicit song's"+verb)
	}
	wantStatus(t, reqAs(t, h, "POST", "/api/v1/shares", kid, map[string]any{"pid": songs["Swear Box"]}), 404, "sharing an explicit song")

	for _, e := range decodeStatus[CatalogSyncPage](t, get(t, h.ts, "/api/v1/sync/catalog?limit=500", kid), 200, "the mirror").Entries {
		if hidden[e.Pid] {
			t.Errorf("the mirror's snapshot carries %s", e.Pid)
		}
	}
}

// Marking a song takes effect at once: a stream address handed out before
// stops, and a Subsonic client that has read the album already loses it.
func TestASongMarkedExplicitStopsForWhoMayNotHearIt(t *testing.T) {
	t.Parallel()
	h := newHarnessDirect(t)
	songs, albums := stickerLibrary(t, h)
	song := songs["Quiet One"]
	kid := restrictedListener(t, h, "kid")
	secret := decode[AppPasswordCreated](t, reqAs(t, h, "POST", "/api/v1/users/me/app-passwords", kid, map[string]any{"label": "kid"})).Secret
	rest := func() (status string, seen map[string]string) {
		t.Helper()
		resp, err := http.Get(h.ts.URL + "/rest/getAlbum?apiKey=" + secret + "&v=1.16.1&c=test&f=json&id=" + url.QueryEscape(albums["Mixed Sleeve"]))
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Album struct {
				SongCount      int    `json:"songCount"`
				ExplicitStatus string `json:"explicitStatus"`
				Songs          []struct {
					ID             string `json:"id"`
					ExplicitStatus string `json:"explicitStatus"`
				} `json:"song"`
			} `json:"album"`
		}
		decodeSubsonicBody(t, resp, &out)
		seen = map[string]string{}
		for _, s := range out.Album.Songs {
			seen[s.ID] = s.ExplicitStatus
		}
		if len(seen) != out.Album.SongCount {
			t.Errorf("the album counts %d songs and holds %d", out.Album.SongCount, len(seen))
		}
		return out.Album.ExplicitStatus, seen
	}
	status, seen := rest()
	if _, there := seen[songs["Swear Box"]]; there || len(seen) != 2 {
		t.Fatalf("the album over Subsonic = %v, want its two other songs", seen)
	}
	if seen[songs["Radio Cut"]] != "clean" || seen[song] != "" || status != "clean" {
		t.Errorf("explicitStatus = %v, the album's %q; want clean on the one marked so and on the album", seen, status)
	}
	info := decodeStatus[PlayInfo](t, get(t, h.ts, "/api/v1/items/"+song+"/play-info", kid), 200, "play-info")
	wantStatus(t, get(t, h.ts, info.Url, ""), 200, "the stream before")

	flagExplicit(t, h, song)
	if resp := get(t, h.ts, info.Url, ""); resp.StatusCode < 400 {
		t.Errorf("the stream address from before still plays: %d", resp.StatusCode)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		_, seen = rest()
		if _, there := seen[song]; !there {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the Subsonic client still sees the song")
		}
	}
}

// The editor marks a song explicit or clean and takes the mark off, for
// one song and for several, and writes it to the file as any field.
func TestTheEditorMarksASongExplicitOrClean(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	pid, path := h.alphaFile(t)
	mark := func(value string) ItemMetadata {
		t.Helper()
		res := decodeStatus[MetadataEditResult](t, h.patchJSON(t, "/api/v1/items/"+pid+"/metadata", map[string]any{
			"fields": map[string]string{"explicit": value}, "writeBack": true, "force": true,
		}), 200, "marking "+value)
		if res.WriteBackFailures != nil {
			t.Fatalf("marking %q = %+v, want it written", value, res)
		}
		return h.itemMeta(t, pid)
	}
	for _, tc := range []struct{ value, field, onDisk string }{
		{"explicit", "explicit", "1"}, {"clean", "clean", "2"}, {"", "", ""},
	} {
		md := mark(tc.value)
		if got := md.Fields["explicit"]; got != tc.field {
			t.Errorf("after %q the editor opens on %q, want %q", tc.value, got, tc.field)
		}
		if !slices.Contains(md.LockedFields, "explicit") {
			t.Errorf("after %q the field is not locked: %v", tc.value, md.LockedFields)
		}
		if got := tagOnDisk(t, path, tag.ITunesAdvisory); got != tc.onDisk {
			t.Errorf("after %q the file says %q, want %q", tc.value, got, tc.onDisk)
		}
		said := ""
		if a := decode[Item](t, get(t, h.ts, "/api/v1/items/"+pid, h.token)).Advisory; a != nil {
			said = string(*a)
		}
		if said != tc.field {
			t.Errorf("after %q the song's detail says %q, want %q", tc.value, said, tc.field)
		}
	}
	wantStatus(t, h.patchJSON(t, "/api/v1/items/"+pid+"/metadata",
		map[string]any{"fields": map[string]string{"explicit": "filthy"}, "force": true}), 400, "a word that is neither")

	other := h.itemTitled(t, h.token, "Bravo Song").Pid
	wantStatus(t, h.postJSON(t, "/api/v1/items/bulk-edit", map[string]any{
		"itemPids": []string{pid, other}, "fields": map[string]string{"explicit": "clean"}, "force": true,
	}), 200, "marking both clean")
	for _, p := range []string{pid, other} {
		if got := h.itemMeta(t, p).Fields["explicit"]; got != "clean" {
			t.Errorf("%s after the bulk edit = %q, want clean", p, got)
		}
	}
}

// The advisory is no custom tag, so a rule on it would hide nothing: it is
// refused rather than kept.
func TestATagRuleOnTheAdvisoryIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for key, want := range map[string]int{"ITUNESADVISORY": 400, "KIDS": 201} {
		wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{
			"username": "kid-" + strings.ToLower(key), "password": testPassword,
			"permissions": map[string]any{"tagDeny": []map[string]string{{"key": key, "value": "1"}}},
		}), want, "a deny rule on "+key)
	}
}
