package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// isCatalogFrame reports whether the frame is a catalog invalidation.
func isCatalogFrame(f map[string]any) bool {
	return f["type"] == "invalidate" && f["topic"] == "catalog"
}

// returningCatalogFrame subscribes as a client that presents a catalog
// cursor does and answers the invalidation it is sent for that.
func returningCatalogFrame(t *testing.T, h *harness, token, cursor string) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.ts.URL, "http")+"/api/v1/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}},
	})
	if err != nil {
		t.Fatalf("dialing ws: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	sub, _ := json.Marshal(map[string]any{"topics": []string{"catalog"}, "catalogSince": cursor})
	if err := conn.Write(ctx, websocket.MessageText, sub); err != nil {
		t.Fatalf("subscribing: %v", err)
	}
	for {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for the subscribe-time invalidation: %v", err)
		}
		var f map[string]any
		if err := json.Unmarshal(msg, &f); err != nil {
			t.Fatalf("frame %s: %v", msg, err)
		}
		if isCatalogFrame(f) {
			return f
		}
	}
}

// catalogCursorOf is the cursor the account's pull is handed now.
func catalogCursorOf(t *testing.T, h *harness, token string) string {
	t.Helper()
	page := decode[CatalogSyncPage](t, get(t, h.ts, "/api/v1/sync/catalog?limit=1", token))
	if page.NextSince == "" {
		t.Fatal("the snapshot handed no cursor")
	}
	return page.NextSince
}

// frameSince is the position a catalog frame carries, failing a frame
// that carries none.
func frameSince(t *testing.T, f map[string]any) string {
	t.Helper()
	since, _ := f["since"].(string)
	if since == "" {
		t.Fatalf("a catalog frame carries no since: %v", f)
	}
	return since
}

// atTheHead reports whether the frame says nothing in the catalog moved
// and nothing else: type, topic, since and unchanged alone.
func atTheHead(t *testing.T, f map[string]any) bool {
	t.Helper()
	frameSince(t, f)
	return f["unchanged"] == true && len(f) == 4
}

// bareCatalogFrame reports whether the frame carries type, topic and
// since alone: it asks for a pull and a refresh of listings.
func bareCatalogFrame(t *testing.T, f map[string]any) bool {
	t.Helper()
	frameSince(t, f)
	return len(f) == 3
}

// quietCatalog waits for the change feed to stand still and for the
// frames that answered it to have reached the sockets, then forgets
// them: the startup scan's invalidation can land after a connect, and a
// late row of its own would ride the frame a test is about to read.
func quietCatalog(t *testing.T, h *harness, sockets ...*wsClient) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	last, stable := h.svc.CatalogTailSeq(), 0
	for stable < 10 {
		if time.Now().After(deadline) {
			t.Fatal("the catalog change feed never settled")
		}
		time.Sleep(50 * time.Millisecond)
		if now := h.svc.CatalogTailSeq(); now == last {
			stable++
		} else {
			last, stable = now, 0
		}
	}
	for _, c := range sockets {
		for drained := false; !drained; {
			select {
			case <-c.recv:
			default:
				drained = true
			}
		}
	}
}

// newestSince reads the socket's catalog frames until none has come for
// a while and returns the position of the last, or of first when none
// came after it.
func newestSince(t *testing.T, c *wsClient, first map[string]any) string {
	t.Helper()
	since := frameSince(t, first)
	for {
		select {
		case f, ok := <-c.recv:
			if !ok {
				t.Fatal("socket closed while its catalog frames were read")
			}
			if isCatalogFrame(f) {
				since = frameSince(t, f)
			}
		case <-time.After(time.Second):
			return since
		}
	}
}

// A cover set wakes every socket subscribed to the catalog, an account
// nothing narrows and one granted the library alike, with a frame that
// carries the position it covers up to and nothing else. A client that
// subscribes presenting a cursor is told nothing changed at the head,
// sent the bare frame behind the change, told nothing changed again for
// the position a live frame carried, and sent the bare frame for what is
// not a cursor.
func TestTheCatalogFrameCarriesItsPositionOnTheSocket(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tracks := h.items(t, "").Items
	if len(tracks) == 0 {
		t.Fatal("the demo library has no items")
	}
	var music string
	for _, lib := range decode[Libraries](t, get(t, h.ts, "/api/v1/libraries", h.token)).Libraries {
		if lib.Path != nil && *lib.Path == h.library {
			music = lib.Pid
		}
	}
	if music == "" {
		t.Fatal("no library at the music root")
	}
	created := decode[struct {
		ID string `json:"id"`
	}](t, h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "music-only", "password": testPassword,
		"libraryAccess": map[string]any{"mode": "granted", "libraryPids": []string{music}},
	}))
	if created.ID == "" {
		t.Fatal("the library-restricted account was not created")
	}

	whole := dialWS(t, h, h.token, "catalog")
	narrowed := dialWS(t, h, loginAs(t, h.ts, "music-only", testPassword).Token, "catalog")
	quietCatalog(t, h, whole, narrowed)
	narrowedToken := loginAs(t, h.ts, "music-only", testPassword).Token
	cursors := map[string]string{}
	for _, token := range []string{h.token, narrowedToken} {
		// A row landing after the cursor is a change by the contract, so
		// only an answer that is never unchanged is a failure.
		var f map[string]any
		for range 5 {
			cursors[token] = catalogCursorOf(t, h, token)
			if f = returningCatalogFrame(t, h, token, cursors[token]); atTheHead(t, f) {
				break
			}
			quietCatalog(t, h, whole, narrowed)
		}
		if !atTheHead(t, f) {
			t.Fatalf("the subscribe-time invalidation at the head = %v every time, want type, topic, since and unchanged alone", f)
		}
	}
	wantStatus(t, metadataPutBytes(t, h.ts, "/api/v1/items/"+tracks[0].Pid+"/artwork", h.token, tinyPNG(t)),
		200, "set a track's cover")
	first := whole.expectWhere("a catalog frame", isCatalogFrame)
	if !bareCatalogFrame(t, first) {
		t.Fatalf("the live frame = %v, want type, topic and since alone", first)
	}
	live := newestSince(t, whole, first)
	if f := narrowed.expectWhere("a catalog frame for the granted account", isCatalogFrame); !bareCatalogFrame(t, f) {
		t.Fatalf("the granted account's live frame = %v, want type, topic and since alone", f)
	}

	for _, token := range []string{h.token, narrowedToken} {
		if f := returningCatalogFrame(t, h, token, cursors[token]); !bareCatalogFrame(t, f) {
			t.Fatalf("subscribing behind the cover = %v, want type, topic and since alone", f)
		}
	}
	if f := returningCatalogFrame(t, h, h.token, live); !atTheHead(t, f) {
		t.Fatalf("subscribing at the live frame's since = %v, want type, topic, since and unchanged alone", f)
	}
	if f := returningCatalogFrame(t, h, h.token, "1|1"); !bareCatalogFrame(t, f) {
		t.Fatalf("subscribing with what is not a cursor = %v, want type, topic and since alone", f)
	}
}

// A client that subscribes behind rows of a user's own state alone is
// told nothing in the catalog moved; one behind a genre's own row is
// sent the bare frame, which asks for a pass.
func TestASubscribeIsToldNothingChangedOnlyWhenTheCatalogDidNot(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tracks := h.items(t, "").Items
	if len(tracks) == 0 {
		t.Fatal("the demo library has no items")
	}
	wantStatus(t, h.patchJSON(t, "/api/v1/items/"+tracks[0].Pid+"/metadata", map[string]any{
		"fields": map[string]string{"genre": "Ambient"},
	}), 200, "give a track a genre")
	genre := ""
	for _, b := range decode[FacetPage](t, get(t, h.ts, "/api/v1/library/facets?dimension=genre", h.token)).Buckets {
		if b.Label == "Ambient" {
			genre = b.Key
		}
	}
	if genre == "" {
		t.Fatal("no genre bucket for the track's genre")
	}

	// A row of the scan's landing after the cursor is a change by the
	// contract, so only an answer that is never unchanged is a failure.
	var cursor string
	var f map[string]any
	for i := range 5 {
		quietCatalog(t, h)
		cursor = catalogCursorOf(t, h, h.token)
		wantStatus(t, h.putJSON(t, "/api/v1/items/"+tracks[0].Pid+"/star", map[string]any{"starred": i%2 == 0}),
			200, "star a track")
		if f = returningCatalogFrame(t, h, h.token, cursor); atTheHead(t, f) {
			break
		}
	}
	if !atTheHead(t, f) {
		t.Fatalf("subscribing behind a star = %v every time, want type, topic, since and unchanged alone", f)
	}
	if frameSince(t, f) == cursor {
		t.Fatalf("the answer behind a star covers up to the cursor presented, %s: no row followed it", cursor)
	}

	wantStatus(t, metadataPutBytes(t, h.ts, "/api/v1/entities/genre/gn-"+genre+"/artwork", h.token, tinyPNG(t)),
		200, "set a genre's cover")
	if f := returningCatalogFrame(t, h, h.token, cursor); !bareCatalogFrame(t, f) {
		t.Fatalf("subscribing behind a genre's cover = %v, want type, topic and since alone", f)
	}
}
