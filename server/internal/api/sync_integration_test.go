package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/connect"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// syncCatalog pulls one page of /sync/catalog with the given query.
func (h *harness) syncCatalog(t *testing.T, query string) (CatalogSyncPage, int) {
	t.Helper()
	resp := get(t, h.ts, "/api/v1/sync/catalog"+query, h.token)
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return CatalogSyncPage{}, mustErrStatus(t, resp.StatusCode, body)
	}
	return decode[CatalogSyncPage](t, resp), 200
}

func mustErrStatus(t *testing.T, status int, body []byte) int {
	t.Helper()
	var e Error
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("non-200 response is not a structured error: %s", body)
	}
	return status
}

// mirror runs a full snapshot and returns the mirrored entries by pid
// plus the minted change cursor.
func (h *harness) mirror(t *testing.T, limit int) (map[string]ItemSummary, string) {
	t.Helper()
	items := make(map[string]ItemSummary)
	since := ""
	cursor := ""
	for {
		q := fmt.Sprintf("?limit=%d", limit)
		if cursor != "" {
			q += "&cursor=" + cursor
		}
		page, status := h.syncCatalog(t, q)
		if status != 200 {
			t.Fatalf("snapshot page status = %d", status)
		}
		if page.NextSince == "" {
			t.Fatal("snapshot page carries no nextSince")
		}
		if since == "" {
			since = page.NextSince
		} else if since != page.NextSince {
			t.Fatalf("snapshot pages disagree on nextSince: %q vs %q", since, page.NextSince)
		}
		for _, e := range page.Entries {
			if e.Op != "upsert" || e.Item == nil {
				t.Fatalf("snapshot entry op = %q item nil = %v, want hydrated upserts", e.Op, e.Item == nil)
			}
			items[e.Pid] = *e.Item
		}
		if page.NextCursor == nil {
			return items, since
		}
		cursor = *page.NextCursor
	}
}

// deleteReasons drains the delta from `since` and answers each
// tombstone's reason by pid. Read-only: it does not advance the caller's
// cursor, so the assertion and the mirror stay independent.
func (h *harness) deleteReasons(t *testing.T, since string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for {
		page, status := h.syncCatalog(t, "?since="+since)
		if status != 200 {
			t.Fatalf("delta status = %d", status)
		}
		for _, e := range page.Entries {
			if e.Op != "delete" {
				continue
			}
			// Tombstones carry the track prefix whatever the item was, so
			// the map keys on the ULID's own pid form the caller holds.
			if e.Reason != nil {
				out[e.Pid] = *e.Reason
			}
		}
		since = page.NextSince
		if page.More == nil || !*page.More {
			return out
		}
	}
}

// applyDelta folds delta pages into the mirror until the stream is
// drained, returning the advanced cursor.
func (h *harness) applyDelta(t *testing.T, items map[string]ItemSummary, since string) string {
	t.Helper()
	for {
		page, status := h.syncCatalog(t, "?since="+since)
		if status != 200 {
			t.Fatalf("delta status = %d", status)
		}
		for _, e := range page.Entries {
			switch e.Op {
			case "upsert":
				items[e.Pid] = *e.Item
			case "delete":
				// Tombstones match on the ULID: the kind is unknowable
				// once an item is gone.
				ulid := e.Pid[strings.Index(e.Pid, "-")+1:]
				for pid := range items {
					if strings.HasSuffix(pid, ulid) {
						delete(items, pid)
					}
				}
			default:
				t.Fatalf("unknown delta op %q", e.Op)
			}
		}
		since = page.NextSince
		if page.More == nil || !*page.More {
			return since
		}
	}
}

func TestSyncCatalogMirror(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	// Snapshot with a page size smaller than the library so paging is
	// exercised; every page repeats the same minted cursor.
	items, since := h.mirror(t, 3)
	if len(items) != 4 {
		t.Fatalf("mirrored %d items, want 4", len(items))
	}
	for pid, it := range items {
		if !strings.HasPrefix(pid, "tr-") || it.Title == "" || it.DurationMs == 0 {
			t.Fatalf("bad mirrored summary %q: %+v", pid, it)
		}
	}

	// A drained stream deltas to nothing.
	page, status := h.syncCatalog(t, "?since="+since)
	if status != 200 || len(page.Entries) != 0 {
		t.Fatalf("empty delta status = %d entries = %d", status, len(page.Entries))
	}
	since = page.NextSince

	// A new file appears in the library; the delta upserts it.
	if _, err := fixtures.Generate(h.library, fixtures.Spec{
		Name: "echo", Codec: fixtures.CodecFLAC, Duration: 4200 * time.Millisecond,
		Tags: map[string]string{"TITLE": "Echo Song", "ARTIST": "Fixture Artist", "ALBUM": "Fixture Album"},
	}); err != nil {
		t.Fatalf("generating new fixture: %v", err)
	}
	h.rescanAndWait(t)
	since = h.applyDelta(t, items, since)
	if len(items) != 5 {
		t.Fatalf("after add, mirror holds %d items, want 5", len(items))
	}
	var echoPID string
	for pid, it := range items {
		if it.Title == "Echo Song" {
			echoPID = pid
		}
	}
	if echoPID == "" {
		t.Fatal("Echo Song did not arrive through the delta")
	}

	// The file vanishes. The catalog marks the item missing rather than
	// deleting it (deletes come from trash and retention operations), so
	// the mirror keeps the row, exactly like the online item listing;
	// the mark still lands on the stream as an upsert.
	if err := os.Remove(filepath.Join(h.library, "echo.flac")); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	since = h.applyDelta(t, items, since)
	if _, alive := items[echoPID]; !alive {
		t.Fatal("missing-state item dropped from the mirror; only true deletions tombstone")
	}

	// Trashing is the state that does leave the mirror. Archiving emits
	// an update rather than a delete on the catalog stream, so without
	// a tombstone an offline client keeps a track the online
	// listing has already dropped.
	var doomed string
	for pid, it := range items {
		if it.Title == "Alpha Song" {
			doomed = pid
		}
	}
	if doomed == "" {
		t.Fatal("no Alpha Song in the mirror to trash")
	}
	resp := h.postJSON(t, "/api/v1/library/items/delete", map[string]any{
		"pids": []string{doomed}, "mode": "trash",
	})
	wantStatus(t, resp, 200, "delete to trash")
	trashed := h.deleteReasons(t, since)
	since = h.applyDelta(t, items, since)
	if _, alive := items[doomed]; alive {
		t.Fatal("trashed item survived in the mirror; archiving must tombstone")
	}
	// Hidden, not removed: the row goes and the bytes stay, because a
	// restore would otherwise cost the whole download again.
	if got := trashed[doomed]; got != "hidden" {
		t.Fatalf("trash tombstone reason = %q, want hidden", got)
	}

	// And a client mirroring from scratch never hears about it at all:
	// the snapshot drops archived items rather than paying a delete per
	// trashed row for a mirror that never held one. h.mirror fails on any
	// entry that is not a hydrated upsert, which is that assertion.
	fresh, _ := h.mirror(t, 3)
	if _, there := fresh[doomed]; there {
		t.Fatal("a fresh snapshot carried the trashed item")
	}

	// A permanent delete is the other tombstone, and the one that lets a
	// client reclaim what it downloaded: this one cannot be taken back.
	// A different item, because the first is already archived and its
	// bytes are in the trash.
	var erased string
	for pid, it := range items {
		if it.Title == "Bravo Song" {
			erased = pid
		}
	}
	if erased == "" {
		t.Fatalf("no Bravo Song in the mirror to delete: %v", items)
	}
	resp = h.postJSON(t, "/api/v1/library/items/delete", map[string]any{
		"pids": []string{erased}, "mode": "permanent",
	})
	wantStatus(t, resp, 200, "permanent delete")
	reasons := h.deleteReasons(t, since)
	if got := reasons[erased]; got != "removed" {
		t.Fatalf("permanent-delete tombstone reason = %q, want removed", got)
	}

	// Parameter validation.
	resp = get(t, h.ts, "/api/v1/sync/catalog?since=notacursor", h.token)
	if resp.StatusCode != 400 {
		t.Fatalf("malformed cursor status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
	resp = get(t, h.ts, "/api/v1/sync/catalog?since="+since+"&cursor=abc", h.token)
	if resp.StatusCode != 400 {
		t.Fatalf("since+cursor status = %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestSyncCatalogResetPaths(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, since := h.mirror(t, 100)

	// Add a change so the log has rows past the mirror cursor, then
	// prune the log to almost nothing: the cursor falls below the floor.
	if _, err := fixtures.Generate(h.library, fixtures.Spec{
		Name: "foxtrot", Codec: fixtures.CodecMP3, Duration: 4700 * time.Millisecond,
		Tags: map[string]string{"TITLE": "Foxtrot Song", "ARTIST": "Fixture Artist", "ALBUM": "Fixture Album"},
	}); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	if _, err := h.svc.PruneCatalogChanges(context.Background(), 1); err != nil {
		t.Fatalf("pruning change log: %v", err)
	}

	resp := get(t, h.ts, "/api/v1/sync/catalog?since="+since, h.token)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 410 {
		t.Fatalf("pruned-cursor status = %d, want 410 (body %s)", resp.StatusCode, body)
	}
	var e Error
	if json.Unmarshal(body, &e) != nil || e.Code != "sync-reset" {
		t.Fatalf("pruned-cursor error = %s, want sync-reset", body)
	}

	// The documented recovery: a fresh snapshot works and includes the
	// item whose change rows were pruned away.
	items, _ := h.mirror(t, 100)
	if len(items) != 5 {
		t.Fatalf("post-reset mirror holds %d items, want 5", len(items))
	}
}

func TestSyncCatalogGrantEpoch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	// A restricted user with access to the only library.
	libs := decode[Libraries](t, get(t, h.ts, "/api/v1/libraries", h.token))
	if len(libs.Libraries) != 1 {
		t.Fatalf("libraries = %d, want 1", len(libs.Libraries))
	}
	resp := h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "restricted", "password": "restricted-pass",
		"libraryAccess": map[string]any{"mode": "granted", "libraryPids": []string{libs.Libraries[0].Pid}},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create user status = %d", resp.StatusCode)
	}
	user := decode[UserAccount](t, resp)
	rToken := loginAs(t, h.ts, "restricted", "restricted-pass").Token

	rGet := func(path string) *http.Response { return get(t, h.ts, path, rToken) }
	snap := decode[CatalogSyncPage](t, rGet("/api/v1/sync/catalog?limit=100"))
	if len(snap.Entries) != 4 {
		t.Fatalf("restricted snapshot entries = %d, want 4", len(snap.Entries))
	}

	// The admin narrows the account's visibility: the outstanding
	// cursor answers sync-reset.
	resp = h.patchJSON(t, "/api/v1/users/"+user.Id, map[string]any{
		"libraryAccess": map[string]any{"mode": "granted", "libraryPids": []string{}},
	})
	if resp.StatusCode != 200 {
		t.Fatalf("narrow grants status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = rGet("/api/v1/sync/catalog?since=" + snap.NextSince)
	if resp.StatusCode != 410 {
		t.Fatalf("post-grant-change delta status = %d, want 410", resp.StatusCode)
	}
	resp.Body.Close()

	// And the re-snapshot reflects the new (empty) visibility.
	snap = decode[CatalogSyncPage](t, rGet("/api/v1/sync/catalog?limit=100"))
	if len(snap.Entries) != 0 {
		t.Fatalf("re-snapshot entries = %d, want 0", len(snap.Entries))
	}
}

// A change landing between two snapshot pages must fall inside the
// first delta: the change cursor is captured before the first page's
// read and repeated verbatim on every later page, so a moving feed
// tail can never swallow a mid-snapshot edit.
func TestSyncSnapshotFrozenCursor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	page1, status := h.syncCatalog(t, "?limit=3")
	if status != 200 {
		t.Fatalf("page 1 status = %d", status)
	}
	if page1.NextCursor == nil {
		t.Fatal("4 items at limit 3 should page")
	}

	// The catalog moves while the client is between pages.
	if _, err := fixtures.Generate(h.library, fixtures.Spec{
		Name: "golf", Codec: fixtures.CodecFLAC, Duration: 4400 * time.Millisecond,
		Tags: map[string]string{"TITLE": "Golf Song", "ARTIST": "Fixture Artist", "ALBUM": "Fixture Album"},
	}); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)

	page2, status := h.syncCatalog(t, "?limit=3&cursor="+*page1.NextCursor)
	if status != 200 {
		t.Fatalf("page 2 status = %d", status)
	}
	if page2.NextSince != page1.NextSince {
		t.Fatalf("page 2 nextSince %q != page 1 %q; later pages must repeat the frozen cursor",
			page2.NextSince, page1.NextSince)
	}

	// Wherever the pages left the mirror, the first delta from the
	// frozen cursor delivers the mid-snapshot addition.
	items := map[string]ItemSummary{}
	for _, e := range append(page1.Entries, page2.Entries...) {
		items[e.Pid] = *e.Item
	}
	h.applyDelta(t, items, page1.NextSince)
	found := false
	for _, it := range items {
		if it.Title == "Golf Song" {
			found = true
		}
	}
	if !found {
		t.Fatal("mid-snapshot change fell between the pages' cursors and never reached the mirror")
	}
}

// An item whose change leaves it outside a restricted caller's
// visibility tombstones on their delta instead of being silently
// skipped: skipping would strand a stale row in the offline mirror
// that the live listing hides. The transition here is a re-home: the
// file moves under a root the caller was never granted, which changes
// the item without touching their grants (so no epoch bump covers it).
func TestSyncDeltaInvisibleTombstone(t *testing.T) {
	t.Parallel()
	lib2 := t.TempDir()
	h := newHarness(t, service.Root{Name: "lib2", Path: lib2})

	libs := decode[Libraries](t, get(t, h.ts, "/api/v1/libraries", h.token))
	var grantPID string
	for _, lib := range libs.Libraries {
		if lib.Name == "lib" {
			grantPID = lib.Pid
		}
	}
	if grantPID == "" {
		t.Fatalf("library named lib not in %+v", libs.Libraries)
	}
	resp := h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "scoped", "password": "scoped-pass",
		"libraryAccess": map[string]any{"mode": "granted", "libraryPids": []string{grantPID}},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create user status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	rToken := loginAs(t, h.ts, "scoped", "scoped-pass").Token

	snap := decode[CatalogSyncPage](t, get(t, h.ts, "/api/v1/sync/catalog?limit=100", rToken))
	var gonePID string
	for _, e := range snap.Entries {
		if e.Item != nil && e.Item.Title == "Alpha Song" {
			gonePID = e.Pid
		}
	}
	if gonePID == "" {
		t.Fatal("Alpha Song missing from the scoped snapshot")
	}

	// The move: same bytes, ungranted root.
	data, err := os.ReadFile(filepath.Join(h.library, "alpha.flac"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib2, "alpha.flac"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(h.library, "alpha.flac")); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)

	// The admin still sees the item; the scoped user's delta tombstones
	// it.
	if err := get(t, h.ts, "/api/v1/items/"+gonePID, h.token).Body.Close(); err != nil {
		t.Fatal(err)
	}
	delta := decode[CatalogSyncPage](t, get(t, h.ts, "/api/v1/sync/catalog?since="+snap.NextSince, rToken))
	tombstoned := false
	for _, e := range delta.Entries {
		if e.Pid == gonePID {
			if e.Op != "delete" {
				t.Fatalf("invisible transition surfaced as %q, want a delete tombstone", e.Op)
			}
			tombstoned = true
		}
	}
	if !tombstoned {
		t.Fatalf("visible-to-invisible transition emitted nothing (delta %+v); the mirror strands the stale row", delta.Entries)
	}
}

func TestSyncServerFlow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	pid := items.Items[0].Pid

	// Mint a cursor; the stream is empty from here.
	mint := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server", h.token))
	if len(mint.Events) != 0 || mint.NextSince == "" {
		t.Fatalf("mint = %+v, want no events and a cursor", mint)
	}

	// A star lands on the stream as a hydrated play-state event.
	resp := h.putJSON(t, "/api/v1/items/"+pid+"/star", map[string]any{"starred": true})
	if resp.StatusCode != 200 {
		t.Fatalf("star status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	delta := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server?since="+mint.NextSince, h.token))
	if len(delta.Events) != 1 {
		t.Fatalf("events = %d, want 1", len(delta.Events))
	}
	ev := delta.Events[0]
	if ev.Kind != "play-state" || ev.Pid == nil || *ev.Pid != pid || ev.PlayState == nil || !ev.PlayState.Starred {
		t.Fatalf("event = %+v, want starred play-state for %s", ev, pid)
	}

	// Prefs changes ride the same stream.
	resp = h.putJSON(t, "/api/v1/users/me/prefs", map[string]any{"theme": "oled"})
	if resp.StatusCode != 200 {
		t.Fatalf("prefs status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	delta2 := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server?since="+delta.NextSince, h.token))
	if len(delta2.Events) != 1 || delta2.Events[0].Kind != "prefs" || delta2.Events[0].Prefs == nil {
		t.Fatalf("prefs delta = %+v", delta2.Events)
	}

	// An administrator hears that an account was made.
	resp = h.postJSON(t, "/api/v1/users", map[string]any{"username": "watcher", "password": "watcher-pass"})
	if resp.StatusCode != 201 {
		t.Fatalf("create user status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	made := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server?since="+delta2.NextSince, h.token))
	if len(made.Events) != 1 || made.Events[0].Kind != "people" {
		t.Fatalf("a new account put %+v on its maker's stream, want one people marker", made.Events)
	}

	// Another user's activity never appears on this user's stream.
	wToken := loginAs(t, h.ts, "watcher", "watcher-pass").Token
	resp = putJSON(t, h.ts, "/api/v1/items/"+pid+"/star", wToken, map[string]any{"starred": true})
	if resp.StatusCode != 200 {
		t.Fatalf("watcher star status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	delta3 := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server?since="+made.NextSince, h.token))
	if len(delta3.Events) != 0 {
		t.Fatalf("saw another user's events: %+v", delta3.Events)
	}

	// A cursor from a different stream generation resets.
	forged := base64.RawURLEncoding.EncodeToString([]byte("s1|01WRONGGENWRONGGENWRONGGEN|0"))
	resp = get(t, h.ts, "/api/v1/sync/server?since="+forged, h.token)
	if resp.StatusCode != 410 {
		t.Fatalf("forged-generation status = %d, want 410", resp.StatusCode)
	}
	resp.Body.Close()
}

// A page names the account whose changes it carries, the minting one
// included: a browser tab whose cookie another tab signed into another
// account reads that account's stream, and only the page can say so.
func TestSyncServerPageNamesItsAccount(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	resp := h.postJSON(t, "/api/v1/users", map[string]any{"username": "watcher", "password": "watcher-pass"})
	if resp.StatusCode != 201 {
		t.Fatalf("create user status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	wToken := loginAs(t, h.ts, "watcher", "watcher-pass").Token

	for _, token := range []string{h.token, wToken} {
		me := decode[SessionInfo](t, get(t, h.ts, "/api/v1/auth/session", token))
		if me.User == nil || me.User.Id == "" {
			t.Fatalf("session = %+v, want a user", me)
		}
		mint := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server", token))
		page := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server?since="+mint.NextSince, token))
		if mint.UserId != me.User.Id || page.UserId != me.User.Id {
			t.Fatalf("pages name %q and %q, want %q", mint.UserId, page.UserId, me.User.Id)
		}
	}
}

func TestOfflineReplayGuards(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	pid := items.Items[0].Pid

	state := func() PlayState {
		return decode[PlayState](t, get(t, h.ts, "/api/v1/items/"+pid+"/play-state", h.token))
	}
	checkpoint := func(pos int64, rec *time.Time) {
		t.Helper()
		body := map[string]any{"positionMs": pos}
		if rec != nil {
			body["recordedAt"] = rec.UTC().Format(time.RFC3339Nano)
		}
		resp := h.putJSON(t, "/api/v1/items/"+pid+"/play-state", body)
		if resp.StatusCode != 204 {
			t.Fatalf("checkpoint status = %d", resp.StatusCode)
		}
		resp.Body.Close()
	}

	// Live checkpoint establishes the state and its stamp. Every position
	// here sits well inside the two-second fixture: one in its tail is its
	// end, which keeps no place.
	checkpoint(1000, nil)
	if got := state().PositionMs; got != 1000 {
		t.Fatalf("position = %d, want 1000", got)
	}

	// A stale offline replay (recorded before the live write, nearer
	// position) is skipped: the live state wins.
	old := time.Now().Add(-time.Hour)
	checkpoint(500, &old)
	if got := state().PositionMs; got != 1000 {
		t.Fatalf("stale replay applied: position = %d, want 1000", got)
	}

	// A further offline replay within the recency guard wins (music is
	// furthest-position).
	recent := time.Now().Add(-time.Minute)
	checkpoint(1500, &recent)
	if got := state().PositionMs; got != 1500 {
		t.Fatalf("further replay skipped: position = %d, want 1500", got)
	}

	// The applied older replay must not have rewound the stamp: a nearer
	// replay recorded after it but before the live write still loses. A
	// downgraded stamp would read this one as newest and apply it.
	between := time.Now().Add(-30 * time.Second)
	checkpoint(700, &between)
	if got := state().PositionMs; got != 1500 {
		t.Fatalf("stamp rewound by applied replay: position = %d, want 1500", got)
	}

	// A further replay far past the guard loses to the recent state.
	checkpoint(1700, &old)
	if got := state().PositionMs; got != 1500 {
		t.Fatalf("ancient further replay applied: position = %d, want 1500", got)
	}

	// Star resurrection: star, unstar, then replay the old star. The
	// unstar's stamp wins and the star stays cleared.
	starAt := time.Now().Add(-30 * time.Minute)
	resp := h.putJSON(t, "/api/v1/items/"+pid+"/star", map[string]any{"starred": true})
	resp.Body.Close()
	resp = h.putJSON(t, "/api/v1/items/"+pid+"/star", map[string]any{"starred": false})
	resp.Body.Close()
	resp = h.putJSON(t, "/api/v1/items/"+pid+"/star",
		map[string]any{"starred": true, "recordedAt": starAt.UTC().Format(time.RFC3339Nano)})
	st := decode[PlayState](t, resp)
	if st.Starred {
		t.Fatal("stale offline star resurrected an undone star")
	}
}

func TestBatchPlayStates(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	if len(items.Items) < 2 {
		t.Fatal("need two items")
	}
	touched, untouched := items.Items[0].Pid, items.Items[1].Pid
	resp := h.putJSON(t, "/api/v1/items/"+touched+"/star", map[string]any{"starred": true})
	resp.Body.Close()

	resp = h.postJSON(t, "/api/v1/play-states", map[string]any{"pids": []string{touched, untouched, "tr-01JZX5N8QW3F4V9T2B7KD3M9R6"}})
	if resp.StatusCode != 200 {
		t.Fatalf("batch status = %d", resp.StatusCode)
	}
	list := decode[PlayStateList](t, resp)
	if len(list.States) != 1 || list.States[0].Pid != touched || !list.States[0].Starred {
		t.Fatalf("batch states = %+v, want only the starred item", list.States)
	}
}

func TestDownloadOriginal(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	var alpha ItemSummary
	for _, it := range items.Items {
		if it.Title == "Alpha Song" {
			alpha = it
		}
	}
	if alpha.Pid == "" {
		t.Fatal("no Alpha Song in the fixture library")
	}

	info := decode[DownloadInfo](t, get(t, h.ts, "/api/v1/items/"+alpha.Pid+"/download-info", h.token))
	if len(info.Files) != 1 {
		t.Fatalf("files = %d, want 1", len(info.Files))
	}
	f := info.Files[0]
	if f.MimeType != "audio/flac" || f.SizeBytes <= 0 || f.EssenceHash == "" || f.Etag == "" {
		t.Fatalf("bad download file: %+v", f)
	}
	if f.FileName != "alpha.flac" {
		t.Fatalf("fileName = %q, want alpha.flac", f.FileName)
	}
	if f.DurationMs == nil || *f.DurationMs != alpha.DurationMs {
		t.Fatalf("durationMs = %v, want the item's own %d", f.DurationMs, alpha.DurationMs)
	}
	if info.SpanStartMs != nil {
		t.Fatal("whole-file item carries a span")
	}

	// The full download: original bytes, strong validator, attachment.
	resp, err := http.Get(h.ts.URL + f.Url)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || int64(len(body)) != f.SizeBytes {
		t.Fatalf("download status = %d size = %d, want 200 with %d bytes", resp.StatusCode, len(body), f.SizeBytes)
	}
	if got := resp.Header.Get("ETag"); got != `"`+f.Etag+`"` {
		t.Fatalf("ETag = %q, want %q", got, `"`+f.Etag+`"`)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, "alpha.flac") {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	onDisk, err := os.ReadFile(filepath.Join(h.library, "alpha.flac"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != string(onDisk) {
		t.Fatal("downloaded bytes differ from the original file")
	}

	// Ranged resume.
	req, _ := http.NewRequest("GET", h.ts.URL+f.Url, nil)
	req.Header.Set("Range", "bytes=100-199")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || len(part) != 100 || string(part) != string(onDisk[100:200]) {
		t.Fatalf("range status = %d len = %d", resp.StatusCode, len(part))
	}

	// A URL minted for different bytes answers the stale error.
	staleURL := strings.Replace(f.Url, "id="+f.Etag, "id=1-1", 1)
	if staleURL == f.Url {
		t.Fatalf("could not derive stale URL from %q", f.Url)
	}
	resp, err = http.Get(h.ts.URL + staleURL)
	if err != nil {
		t.Fatal(err)
	}
	staleBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 410 || !strings.Contains(string(staleBody), "stream-stale") {
		t.Fatalf("stale download status = %d body = %s, want 410 stream-stale", resp.StatusCode, staleBody)
	}

	// A tampered token fails closed.
	resp, err = http.Get(h.ts.URL + strings.Replace(f.Url, "mt=", "mt=x", 1))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("tampered token status = %d, want 401", resp.StatusCode)
	}
}

func TestAppPasswordLifecycle(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	resp := h.postJSON(t, "/api/v1/users/me/app-passwords", map[string]any{"label": "Symfonium on Pixel"})
	if resp.StatusCode != 201 {
		t.Fatalf("create status = %d", resp.StatusCode)
	}
	created := decode[AppPasswordCreated](t, resp)
	if !strings.HasPrefix(created.Id, "ap-") || len(created.Secret) != 26 {
		t.Fatalf("created = %+v, want ap- id and a 26-char secret", created)
	}

	list := decode[AppPasswordList](t, get(t, h.ts, "/api/v1/users/me/app-passwords", h.token))
	if len(list.AppPasswords) != 1 || list.AppPasswords[0].Id != created.Id {
		t.Fatalf("list = %+v", list.AppPasswords)
	}

	// The secret round-trips through the verification paths the
	// Subsonic adapter will use.
	ctx := context.Background()
	if u, _, err := h.svc.Identity.VerifyAppPasswordKey(ctx, created.Secret); err != nil || u == nil {
		t.Fatalf("apiKey verify = (%v, %v), want the admin", u, err)
	}
	if u, _, _ := h.svc.Identity.VerifyAppPasswordKey(ctx, "WRONGWRONGWRONGWRONGWRONGW"); u != nil {
		t.Fatal("wrong apiKey verified")
	}

	resp = h.deleteReq(t, "/api/v1/users/me/app-passwords/"+created.Id)
	if resp.StatusCode != 204 {
		t.Fatalf("revoke status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	if u, _, _ := h.svc.Identity.VerifyAppPasswordKey(ctx, created.Secret); u != nil {
		t.Fatal("revoked app password still verifies")
	}
	resp = h.deleteReq(t, "/api/v1/users/me/app-passwords/"+created.Id)
	if resp.StatusCode != 404 {
		t.Fatalf("second revoke status = %d, want 404", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestWebSocketInvalidations(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	items := h.items(t, "")
	pid := items.Items[0].Pid

	// dialWS returns once the hub has the socket, so no wake below can
	// land ahead of the subscription. Frames for other topics may
	// interleave: the startup scan's catalog invalidation can land after
	// connect.
	ws := dialWS(t, h, h.token)

	// A user-state mutation surfaces as a coalesced user invalidation.
	wantStatus(t, h.putJSON(t, "/api/v1/items/"+pid+"/star", map[string]any{"starred": true}), 200, "star")
	ws.expectInvalidate("user")

	// A catalog change surfaces on the catalog topic.
	if _, err := fixtures.Generate(h.library, fixtures.Spec{
		Name: "golf", Codec: fixtures.CodecFLAC, Duration: 5200 * time.Millisecond,
		Tags: map[string]string{"TITLE": "Golf Song", "ARTIST": "Fixture Artist", "ALBUM": "Fixture Album"},
	}); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	ws.expectInvalidate("catalog")

	// An unauthenticated upgrade is refused before the handshake.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/v1/ws"
	if _, resp2, err := websocket.Dial(ctx, wsURL, nil); err == nil {
		t.Fatal("unauthenticated upgrade succeeded")
	} else if resp2 == nil || resp2.StatusCode != 401 {
		t.Fatalf("unauthenticated upgrade status = %v, want 401", resp2)
	}
}

// patchJSON and deleteReq round out the harness verbs.
func (h *harness) patchJSON(t *testing.T, path string, body any) *http.Response {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest("PATCH", h.ts.URL+path, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func (h *harness) deleteReq(t *testing.T, path string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("DELETE", h.ts.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+h.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// Purging a trashed item flips its tombstone from hidden to removed on
// the next delta, so a client stops keeping bytes it can no longer get
// back.
//
// This needs no WaxDeck code and that is exactly why it needs a test.
// The catalog appends an item update on every purge now, and WaxDeck's
// tombstone reason is re-derived from the trash journal per delta page,
// so the flip falls out of two things neither of which mentions the
// other. Nothing in this repo would fail if the catalog stopped
// appending it; this would.
func TestSyncCatalogPurgeFlipsTheTombstoneToRemoved(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	items, since := h.mirror(t, 50)
	var doomed string
	for pid, it := range items {
		if it.Title == "Alpha Song" {
			doomed = pid
		}
	}
	if doomed == "" {
		t.Fatalf("no Alpha Song in the mirror: %v", items)
	}

	resp := h.postJSON(t, "/api/v1/library/items/delete", map[string]any{
		"pids": []string{doomed}, "mode": "trash",
	})
	wantStatus(t, resp, 200, "delete to trash")

	// Recoverable while the journal row is there.
	if got := h.deleteReasons(t, since)[doomed]; got != "hidden" {
		t.Fatalf("trash tombstone reason = %q, want hidden", got)
	}
	// Advance past the trash tombstone, so what follows is only what the
	// purge itself emitted.
	since = h.applyDelta(t, items, since)

	ulid := doomed[strings.Index(doomed, "-")+1:]
	entries := decode[TrashList](t, get(t, h.ts, "/api/v1/admin/trash", h.token)).Entries
	var trashID string
	for _, e := range entries {
		if e.ItemPid != nil && strings.HasSuffix(*e.ItemPid, ulid) {
			trashID = e.Id
		}
	}
	if trashID == "" {
		t.Fatalf("no trash entry for %s: %+v", doomed, entries)
	}

	resp = h.deleteReq(t, "/api/v1/admin/trash/"+trashID)
	wantStatus(t, resp, 200, "purge the trash entry")

	// The purge is a catalog change now, so a second tombstone follows and
	// says the bytes are gone for good.
	deadline := time.Now().Add(30 * time.Second)
	for {
		got := h.deleteReasons(t, since)[doomed]
		if got == "removed" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("tombstone reason after purge = %q, want removed", got)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// A restricted caller gets the same tombstone reasons an administrator
// does, which is not free: archiving is what an item does when it loses
// its last file, so an archived view carries no path at all - and
// viewVisible answers false for every caller without AllLibraries the
// moment the path is empty. Decided in that order, every restricted
// caller took the visibility branch, every tombstone they saw said
// hidden, and the reclaim worked for administrators only.
func TestSyncCatalogTombstoneReasonsForARestrictedCaller(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	libs := decode[Libraries](t, get(t, h.ts, "/api/v1/libraries", h.token))
	if len(libs.Libraries) != 1 {
		t.Fatalf("libraries = %d, want 1", len(libs.Libraries))
	}
	resp := h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "scoped", "password": "scoped-pass-123",
		"libraryAccess": map[string]any{
			"mode": "granted", "libraryPids": []string{libs.Libraries[0].Pid},
		},
	})
	if resp.StatusCode != 201 {
		t.Fatalf("create user status = %d", resp.StatusCode)
	}
	resp.Body.Close()
	token := loginAs(t, h.ts, "scoped", "scoped-pass-123").Token

	snap := decode[CatalogSyncPage](t, get(t, h.ts, "/api/v1/sync/catalog?limit=100", token))
	mirrored := map[string]string{}
	for _, e := range snap.Entries {
		if e.Item != nil {
			mirrored[e.Item.Title] = e.Pid
		}
	}
	trashed, gone := mirrored["Alpha Song"], mirrored["Bravo Song"]
	if trashed == "" || gone == "" {
		t.Fatalf("restricted snapshot did not carry both fixtures: %v", mirrored)
	}

	// Both deletes run as the administrator; what is under test is what
	// the *restricted* caller's delta says about them.
	resp = h.postJSON(t, "/api/v1/library/items/delete", map[string]any{
		"pids": []string{trashed}, "mode": "trash",
	})
	wantStatus(t, resp, 200, "delete to trash")
	resp = h.postJSON(t, "/api/v1/library/items/delete", map[string]any{
		"pids": []string{gone}, "mode": "permanent",
	})
	wantStatus(t, resp, 200, "permanent delete")

	reasons := map[string]string{}
	since := snap.NextSince
	for {
		page := decode[CatalogSyncPage](t,
			get(t, h.ts, "/api/v1/sync/catalog?since="+since, token))
		for _, e := range page.Entries {
			if e.Op == "delete" && e.Reason != nil {
				reasons[e.Pid] = *e.Reason
			}
		}
		since = page.NextSince
		if page.More == nil || !*page.More {
			break
		}
	}
	if got := reasons[trashed]; got != "hidden" {
		t.Errorf("trash reason for a restricted caller = %q, want hidden", got)
	}
	if got := reasons[gone]; got != "removed" {
		t.Errorf("permanent-delete reason for a restricted caller = %q, want removed", got)
	}
}

// A catalog job reaches administrators as a `job` marker naming its pid,
// and nobody else: the job surface is an administrator's.
func TestJobMarkersReachAdmins(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "listener", "password": "listener-pass",
	}), 201, "create listener")
	listener := loginAs(t, h.ts, "listener", "listener-pass").Token
	adminSince := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server", h.token)).NextSince
	listenerSince := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server", listener)).NextSince

	pid := h.rescanAndWait(t)

	deadline := time.Now().Add(10 * time.Second)
	for !slices.ContainsFunc(
		decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server?since="+adminSince, h.token)).Events,
		func(ev ServerSyncEvent) bool { return ev.Kind == "job" && ev.Pid != nil && *ev.Pid == pid },
	) {
		if time.Now().After(deadline) {
			t.Fatalf("the administrator's stream never carried a job marker for %s", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, ev := range decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server?since="+listenerSince, listener)).Events {
		if ev.Kind == "job" {
			t.Fatalf("a listener's stream carried a job marker: %+v", ev)
		}
	}

	job := decode[Job](t, get(t, h.ts, "/api/v1/jobs/"+pid, h.token))
	if job.StartedAt == nil || job.FinishedAt == nil || job.FinishedAt.Before(*job.StartedAt) {
		t.Fatalf("finished job = started %v, finished %v; want both, in order", job.StartedAt, job.FinishedAt)
	}
	if job.Result == nil || (*job.Result)["filesSeen"] == nil {
		t.Fatalf("finished scan result = %v, want its counts", job.Result)
	}
}

// A job on one target names it: restoring a trash entry names the entry,
// and a whole scan names none. The finished targeted job leaves the list,
// and its end reaches every administrator.
func TestAJobListsItsTarget(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	scan := h.rescanAndWait(t)
	pid := h.items(t, "?mediaType=music").Items[0].Pid
	wantStatus(t, h.postJSON(t, "/api/v1/library/items/delete", map[string]any{"pids": []string{pid}, "mode": "trash"}),
		200, "delete to trash")
	entry := decode[TrashList](t, get(t, h.ts, "/api/v1/admin/trash", h.token)).Entries[0]
	since := decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server", h.token)).NextSince
	wantStatus(t, h.postJSON(t, "/api/v1/admin/trash/"+entry.Id+"/restore", nil), 204, "restore")

	var restore *Job
	for deadline := time.Now().Add(10 * time.Second); restore == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no job marker named the restore")
		}
		for _, ev := range decode[ServerSyncPage](t, get(t, h.ts, "/api/v1/sync/server?since="+since, h.token)).Events {
			if ev.Kind == "job" && ev.Pid != nil {
				if j := decode[Job](t, get(t, h.ts, "/api/v1/jobs/"+*ev.Pid, h.token)); j.Kind == "restore" {
					restore = &j
				}
			}
		}
	}
	if restore.Target == nil || restore.Target.Type != "trash" || restore.Target.Pid != entry.Id ||
		deref(restore.Target.Name) != entry.Name {
		t.Fatalf("restore job = %+v, want the entry as its target", restore)
	}
	var whole *Job
	for _, j := range decode[JobList](t, get(t, h.ts, "/api/v1/jobs?limit=50", h.token)).Jobs {
		if j.Pid == restore.Pid {
			t.Errorf("the finished restore is listed: %+v", j)
		}
		if j.Pid == scan {
			whole = &j
		}
	}
	if whole == nil || whole.Target != nil {
		t.Fatalf("scan job = %+v, want no target", whole)
	}
}

// wsAccount creates a plain account, signs it in twice, and answers its
// id with both sessions' tokens and ids.
func wsAccount(t *testing.T, h *harness, username string) (userID string, tokens, sessions [2]string) {
	t.Helper()
	resp := h.postJSON(t, "/api/v1/users", map[string]any{"username": username, "password": testPassword})
	userID = decode[UserAccount](t, resp).Id
	for i := range tokens {
		tokens[i] = loginAs(t, h.ts, username, testPassword).Token
		for _, s := range decode[SessionList](t, get(t, h.ts, "/api/v1/auth/sessions", tokens[i])).Sessions {
			if s.Current {
				sessions[i] = s.Id
			}
		}
	}
	return userID, tokens, sessions
}

// A socket lives no longer than its session: every way a session ends
// closes it with 4401, and reconnecting answers 401.
func TestWebSocketClosesWhenItsSessionEnds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cases := []struct {
		name string
		end  func(userID string, tokens, sessions [2]string)
	}{
		{"sign out", func(_ string, tokens, _ [2]string) {
			wantStatus(t, reqAs(t, h, "POST", "/api/v1/auth/logout", tokens[0], nil), 204, "logout")
		}},
		{"revoked from another device", func(_ string, tokens, sessions [2]string) {
			wantStatus(t, reqAs(t, h, "DELETE", "/api/v1/auth/sessions/"+sessions[0], tokens[1], nil), 204, "revoke")
		}},
		{"signed out everywhere", func(userID string, _, _ [2]string) {
			wantStatus(t, h.deleteReq(t, "/api/v1/users/"+userID+"/sessions"), 204, "revoke all")
		}},
		{"password reset", func(userID string, _, _ [2]string) {
			wantStatus(t, h.putJSON(t, "/api/v1/users/"+userID+"/password",
				map[string]any{"newPassword": "another-long-password"}), 204, "reset")
		}},
		{"disabled", func(userID string, _, _ [2]string) {
			wantStatus(t, h.patchJSON(t, "/api/v1/users/"+userID, map[string]any{"disabled": true}), 200, "disable")
		}},
		{"deleted", func(userID string, _, _ [2]string) {
			wantStatus(t, h.deleteReq(t, "/api/v1/users/"+userID), 204, "delete")
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			userID, tokens, sessions := wsAccount(t, h, fmt.Sprintf("socket%d", i))
			ws := dialWS(t, h, tokens[0])
			tc.end(userID, tokens, sessions)
			if got := ws.closedWith(2 * time.Second); got != 4401 {
				t.Errorf("close status = %d, want 4401", got)
			}
		})
	}
}

// Signing out everywhere else keeps the session that asked, socket and
// all.
func TestWebSocketRevokeAllKeepsTheCallersSocket(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	userID, tokens, _ := wsAccount(t, h, "keeper")
	other, mine := dialWS(t, h, tokens[0]), dialWS(t, h, tokens[1])
	wantStatus(t, reqAs(t, h, "DELETE", "/api/v1/users/"+userID+"/sessions", tokens[1], nil), 204, "revoke the others")
	if got := other.closedWith(2 * time.Second); got != 4401 {
		t.Errorf("the other session's socket closed with %d, want 4401", got)
	}
	if !mine.stillOpen(300 * time.Millisecond) {
		t.Error("the caller's own socket closed")
	}
}

// A revoked device's socket closes, and its player endpoint goes offline
// with it.
func TestRevokedSocketCannotDriveThePlayer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, tokens, sessions := wsAccount(t, h, "driver")
	phone := dialWS(t, h, tokens[0])
	endpoint := phone.register("Phone D")
	wantStatus(t, reqAs(t, h, "DELETE", "/api/v1/auth/sessions/"+sessions[0], tokens[1], nil), 204, "revoke the phone")
	if got := phone.closedWith(2 * time.Second); got != 4401 {
		t.Fatalf("the revoked phone's socket closed with %d, want 4401", got)
	}
	// The endpoint goes with the connection, once the close handshake
	// has run its course; a slow host takes a moment longer.
	online := func() bool {
		var eps struct {
			Endpoints []struct {
				Id     string
				Online bool
			}
		}
		pGet(t, h, "/api/v1/player/endpoints", tokens[1], &eps)
		return slices.ContainsFunc(eps.Endpoints, func(ep struct {
			Id     string
			Online bool
		}) bool {
			return ep.Id == endpoint && ep.Online
		})
	}
	for deadline := time.Now().Add(5 * time.Second); online(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the revoked phone is still an online endpoint")
		}
	}
}

// The ping-time re-check closes a socket whose session ended in a way
// nothing announced: here the row is deleted behind the session
// manager's back.
func TestWebSocketBackstopClosesWithoutANotification(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.srv.wsPingEvery = 50 * time.Millisecond
	_, tokens, sessions := wsAccount(t, h, "backstop")
	ws := dialWS(t, h, tokens[0])
	if err := h.store.DeleteSession(context.Background(), sessions[0]); err != nil {
		t.Fatal(err)
	}
	if got := ws.closedWith(2 * time.Second); got != 4401 {
		t.Errorf("close status = %d, want 4401", got)
	}
}

// A check that could not be made is not an ended session: a writer
// whose own socket just closed re-checks under a cancelled context, and
// reading that as a dead session would end every other socket of it.
func TestAFailedSessionCheckEndsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, _, sessions := wsAccount(t, h, "tabs")
	stalled, cancel := context.WithCancel(context.Background())
	cancel()
	if h.srv.sessionEnded(stalled, sessions[0]) {
		t.Error("a session check under a cancelled context read as an ended session")
	}
	if !h.srv.sessionEnded(context.Background(), "se-gone") {
		t.Error("an unknown session read as live")
	}
	if !h.srv.sessionEnded(context.Background(), "") {
		t.Error("a principal with no session read as live")
	}
}

// Once the ping-time re-check finds a session ended, none of its sockets
// acts on another frame, including one whose own re-check has not come
// round and whose client ignores control frames and keeps writing.
func TestBackstopEndsEverySocketOfTheSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.srv.wsPingEvery = 50 * time.Millisecond
	_, tokens, sessions := wsAccount(t, h, "lingerer")
	named := func(name string) bool {
		var eps struct{ Endpoints []struct{ Name string } }
		pGet(t, h, "/api/v1/player/endpoints", tokens[1], &eps)
		return slices.ContainsFunc(eps.Endpoints, func(e struct{ Name string }) bool { return e.Name == name })
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	deaf, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.ts.URL, "http")+"/api/v1/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + tokens[0]}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer deaf.CloseNow()
	register := func(name string) {
		frame, _ := json.Marshal(map[string]any{"type": "register-endpoint", "id": name, "name": name})
		if err := deaf.Write(ctx, websocket.MessageText, frame); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}
	if err := deaf.Write(ctx, websocket.MessageText, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	register("Before")
	for deadline := time.Now().Add(5 * time.Second); !named("Before"); {
		if time.Now().After(deadline) {
			t.Fatal("the deaf socket's registration never landed")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Past its first ping, which a deaf client never answers: this
	// socket's own re-check is ten seconds away, so only the other
	// socket's can end it in time.
	time.Sleep(150 * time.Millisecond)
	ws := dialWS(t, h, tokens[0])
	if err := h.store.DeleteSession(context.Background(), sessions[0]); err != nil {
		t.Fatal(err)
	}
	if got := ws.closedWith(2 * time.Second); got != 4401 {
		t.Fatalf("close status = %d, want 4401", got)
	}
	register("After")
	time.Sleep(300 * time.Millisecond)
	if named("After") {
		t.Error("a frame sent after the session ended registered an endpoint")
	}
}

// A phone app that was killed and opened again finds its last connection
// still held, and with it the queue it was paused on. The server asks that
// one as the new one registers, so the queue is there to carry on within
// moments and not once the next keepalive has gone unanswered. A second
// tab asks the same of the first, which answers and keeps its session.
func TestAnotherConnectionOfTheDeviceEndsADeadOne(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.srv.wsAnswerWait = 100 * time.Millisecond
	pid := h.items(t, "").Items[0].Pid
	for name, dead := range map[string]bool{"a killed app": true, "a tab beside another": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, tokens, _ := wsAccount(t, h, "comes-back-"+strconv.FormatBool(dead))
			token := tokens[0]
			history := func() []PlaybackSessionHistoryEntry {
				var got PlaybackSessionHistoryList
				pGet(t, h, "/api/v1/player/sessions/history", token, &got)
				return got.Sessions
			}
			paused := map[string]any{"type": "session-report", "playing": false, "positionMs": 1200, "index": 0, "itemPids": []string{pid}}

			var first *wsClient
			if dead {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.ts.URL, "http")+"/api/v1/ws", &websocket.DialOptions{
					HTTPHeader: http.Header{"Authorization": []string{"Bearer " + token}},
				})
				if err != nil {
					t.Fatal(err)
				}
				defer conn.CloseNow()
				for _, frame := range []map[string]any{{}, {"type": "register-endpoint", "id": "r1", "name": "Phone"}, paused} {
					data, _ := json.Marshal(frame)
					if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
						t.Fatal(err)
					}
				}
				// Read up to the session it was given, and never again: what
				// does not read answers no ping.
				for given := false; !given; {
					_, msg, err := conn.Read(ctx)
					if err != nil {
						t.Fatal(err)
					}
					given = strings.Contains(string(msg), `"type":"session"`)
				}
			} else {
				first = dialWS(t, h, token)
				first.register("Browser")
				first.send(paused)
				first.expect("session")
			}
			if got := history(); len(got) != 0 {
				t.Fatalf("the device holding the queue is offered it: %+v", got)
			}

			dialWS(t, h, token).register("Again")
			if !dead {
				if !first.stillOpen(4 * h.srv.wsAnswerWait) {
					t.Error("the first tab was closed under a second one")
				}
				if got := history(); len(got) != 0 {
					t.Errorf("the first tab lost its session to the second: %+v", got)
				}
				return
			}
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if got := history(); len(got) == 1 && got[0].PositionMs == 1200 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("history = %+v, want the queue the dead connection was paused on", history())
				}
			}
		})
	}
}

// slowSpeaker takes its time over a pause.
type slowSpeaker struct {
	*scriptedDriver
	asked, release chan struct{}
}

func (d *slowSpeaker) Pause(context.Context) error {
	close(d.asked)
	<-d.release
	return nil
}

// A client's frames are read one at a time, so while a slow speaker holds
// its command its answer to a ping is not read either. It is there all the
// same: a second tab opening leaves the first its socket, its command and
// its session.
func TestACommandUnderWayIsNoSilence(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.srv.wsAnswerWait = 100 * time.Millisecond
	pid := h.items(t, "").Items[0].Pid
	for i, name := range []string{"sent before the ping", "sent as the ping arrives"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, tokens, _ := wsAccount(t, h, fmt.Sprintf("two-tabs-%d", i))
			token := tokens[0]
			speaker := &slowSpeaker{scriptedDriver: &scriptedDriver{started: make(chan int64, 8)}, asked: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(speaker.release) })
			t.Cleanup(release)
			ep, err := h.connect.EndpointOnline(context.Background(), "cast", name, name, "192.0.2.50:8009", true, false,
				func(context.Context) (connect.Driver, error) { return speaker, nil })
			if err != nil {
				t.Fatal(err)
			}
			var remote struct{ Id string }
			pPost(t, h, "/api/v1/player/sessions", token, map[string]any{"endpointId": ep.ID, "itemPids": []string{pid}}, http.StatusCreated, &remote)

			pause := map[string]any{"type": "cmd", "id": "p1", "sessionId": remote.Id, "verb": "pause"}
			var asked func(*websocket.Conn)
			if i == 1 {
				var once sync.Once
				asked = func(conn *websocket.Conn) {
					once.Do(func() {
						data, _ := json.Marshal(pause)
						if err := conn.Write(context.Background(), websocket.MessageText, data); err != nil {
							t.Errorf("sending the command: %v", err)
						}
					})
				}
			}
			first := dialWSAsked(t, h, token, asked)
			first.register("First tab")
			first.send(map[string]any{"type": "session-report", "playing": false, "positionMs": 1200, "index": 0, "itemPids": []string{pid}})
			own := first.expect("session")["session"].(map[string]any)["id"]
			if i == 0 {
				first.send(pause)
				<-speaker.asked
			}
			dialWS(t, h, token).register("Second tab")
			<-speaker.asked
			if !first.stillOpen(4 * h.srv.wsAnswerWait) {
				t.Fatal("the first tab was closed while its command ran")
			}
			release()
			if ack := first.expect("ack"); ack["id"] != "p1" {
				t.Errorf("the command was answered %v", ack)
			}
			var live PlaybackSessionList
			pGet(t, h, "/api/v1/player/sessions", token, &live)
			if !slices.ContainsFunc(live.Sessions, func(s PlaybackSession) bool { return s.Id == own }) {
				t.Error("the first tab lost its session")
			}
		})
	}
}

// A bearer-authenticated upgrade carries its credential in a header a
// browser page cannot set, so its Origin is not checked (api/events.md
// promises as much); a cookie-authenticated one from a foreign page is
// still refused.
func TestBearerSocketSkipsTheOriginCheck(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	wsURL := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/api/v1/ws"
	dial := func(header http.Header) (*websocket.Conn, *http.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		header.Set("Origin", "https://elsewhere.example")
		return websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: header})
	}
	conn, _, err := dial(http.Header{"Authorization": []string{"Bearer " + h.token}})
	if err != nil {
		t.Fatalf("a bearer upgrade with a foreign Origin: %v", err)
	}
	conn.Close(websocket.StatusNormalClosure, "")
	_, resp, err := dial(http.Header{"Cookie": []string{sessionCookie + "=" + h.token}})
	if err == nil {
		t.Fatal("a cookie upgrade from a foreign page was accepted")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("a cookie upgrade from a foreign page = %v, want 403", resp)
	}
}

// Signing an account out everywhere and resetting another account's
// password both end sessions on purpose, so both leave a record; a
// listener's own routine sign-out or password change does not.
func TestSessionEndingActionsAreAudited(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	userID, tokens, _ := wsAccount(t, h, "audited")
	events := func(action string) []AuditEvent {
		t.Helper()
		return decode[AuditEventPage](t, get(t, h.ts, "/api/v1/admin/audit?action="+action, h.token)).Events
	}

	wantStatus(t, h.deleteReq(t, "/api/v1/users/"+userID+"/sessions"), 204, "an administrator signs them out")
	wantStatus(t, reqAs(t, h, "DELETE", "/api/v1/users/"+userID+"/sessions", tokens[1], nil), 401,
		"the revoked session")
	token := loginAs(t, h.ts, "audited", testPassword).Token
	wantStatus(t, reqAs(t, h, "DELETE", "/api/v1/users/"+userID+"/sessions", token, nil), 204, "they sign out elsewhere")
	revokes := events("user.sessions-revoke")
	if len(revokes) != 2 {
		t.Fatalf("user.sessions-revoke entries = %+v, want 2", revokes)
	}
	// Newest first: the account's own, keeping its session, then the
	// administrator's.
	for i, want := range []map[string]any{{"self": true, "kept": true}, {"self": false, "kept": false}} {
		got := map[string]any{}
		if revokes[i].Detail != nil {
			got = *revokes[i].Detail
		}
		if revokes[i].TargetPid == nil || *revokes[i].TargetPid != userID || got["self"] != want["self"] || got["kept"] != want["kept"] {
			t.Errorf("entry %d = %+v %v, want target %s and %v", i, revokes[i].TargetPid, got, userID, want)
		}
	}

	wantStatus(t, reqAs(t, h, "PUT", "/api/v1/users/"+userID+"/password", token,
		map[string]any{"currentPassword": testPassword, "newPassword": "a-new-long-password"}), 204, "their own change")
	if got := events("user.password-reset"); len(got) != 0 {
		t.Errorf("a listener's own password change was audited: %+v", got)
	}
	wantStatus(t, h.putJSON(t, "/api/v1/users/"+userID+"/password",
		map[string]any{"newPassword": "a-reset-long-password"}), 204, "the administrator's reset")
	if got := events("user.password-reset"); len(got) != 1 || got[0].TargetPid == nil || *got[0].TargetPid != userID {
		t.Errorf("user.password-reset entries = %+v, want the administrator's reset", got)
	}
}

// A task's event stream re-checks its session on every poll, so it ends
// when the session does instead of streaming for the hours a task can
// run.
func TestTaskStreamEndsWithItsSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.srv.streamRecheckEvery = 0
	token := loginAs(t, h.ts, "admin", testPassword).Token
	var session string
	for _, s := range decode[SessionList](t, get(t, h.ts, "/api/v1/auth/sessions", token)).Sessions {
		if s.Current {
			session = s.Id
		}
	}
	resp := postJSON(t, h.ts.URL+"/api/v1/admin/genre-normalize", token, `{"dryRun":true}`)
	task := decodeStatus[ToolTask](t, resp, 202, "queue a task")

	req, err := http.NewRequest("GET", h.ts.URL+"/api/v1/tools/tasks/"+task.Id+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	ended := make(chan struct{})
	go func() {
		io.Copy(io.Discard, stream.Body)
		close(ended)
	}()

	wantStatus(t, reqAs(t, h, "DELETE", "/api/v1/auth/sessions/"+session, h.token, nil), 204,
		"revoke the stream's session from another")
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the task stream outlived its session")
	}
}

// Signing an account out everywhere ends its gpodder logins with its
// sessions; a password reset does not, since app passwords survive one
// by design and the gpodder login is one of theirs.
func TestSignOutEverywhereEndsGpodderLogins(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	userID, tokens, _ := wsAccount(t, h, "podsync")
	resp := reqAs(t, h, "POST", "/api/v1/users/me/app-passwords", tokens[0], map[string]any{"label": "antennapod"})
	secret := decode[AppPasswordCreated](t, resp).Secret
	login := func() string {
		t.Helper()
		_, cookie, _, err := h.svc.Podcasts.GpodderLogin(ctx, "podsync", "podsync", secret)
		if err != nil || cookie == "" {
			t.Fatalf("gpodder login = %q, %v", cookie, err)
		}
		return cookie
	}
	alive := func(cookie string) bool {
		t.Helper()
		u, err := h.svc.Podcasts.GpodderSessionUser(ctx, cookie)
		if err != nil {
			t.Fatal(err)
		}
		return u != nil
	}

	cookie := login()
	wantStatus(t, h.putJSON(t, "/api/v1/users/"+userID+"/password",
		map[string]any{"newPassword": "a-reset-long-password"}), 204, "a password reset")
	if !alive(cookie) {
		t.Error("a password reset ended the gpodder login")
	}
	wantStatus(t, h.deleteReq(t, "/api/v1/users/"+userID+"/sessions"), 204, "signing them out everywhere")
	if alive(cookie) {
		t.Error("signing out everywhere left the gpodder login")
	}
}

// A job's detail answers the audience its list has, not anyone holding a
// pid.
func TestJobDetailIsAdministratorsOnly(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	resp := h.postJSON(t, "/api/v1/library/analyze", nil)
	if resp.StatusCode != 202 {
		t.Fatalf("analyze status = %d", resp.StatusCode)
	}
	job := decode[Job](t, resp)
	wantStatus(t, get(t, h.ts, "/api/v1/jobs/"+job.Pid, h.token), 200, "the administrator's read")
	_, tokens, _ := wsAccount(t, h, "bystander")
	wantStatus(t, get(t, h.ts, "/api/v1/jobs/"+job.Pid, tokens[0]), 403, "another account's read")
}

// A timeline mint that outlasts its inline wait answers a job, and the job
// reads for the account that minted it alone: another account's read is a
// 404, not a refusal that tells it the pid exists.
func TestTimelineJobIsReadByItsMinterAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.pendingTimeline.Store(true)
	items := h.items(t, "").Items
	job := decodeStatus[Job](t, h.postJSON(t, "/api/v1/player/timeline", map[string]any{
		"itemPids": []string{items[0].Pid, items[1].Pid},
	}), 202, "a timeline mint the engine is still measuring")
	if !strings.HasPrefix(job.Pid, "jb-") || job.Kind != "timeline" {
		t.Fatalf("job = %+v, want a timeline job", job)
	}
	read := decodeStatus[Job](t, get(t, h.ts, "/api/v1/jobs/"+job.Pid, h.token), 200, "the minter's read")
	if read.Pid != job.Pid || read.Kind != "timeline" || read.State != "running" {
		t.Fatalf("minter's read = %+v, want the running timeline job", read)
	}
	_, tokens, _ := wsAccount(t, h, "bystander")
	wantStatus(t, get(t, h.ts, "/api/v1/jobs/"+job.Pid, tokens[0]), 404, "another account's read")
}

// The catalog mirror carries what its caller can see, content rules
// included: a snapshot leaves out what a rule hides, and an item flagged
// after the snapshot leaves the mirror through a hidden tombstone rather
// than arriving as an upsert.
func TestCatalogSyncHonoursContentRules(t *testing.T) {
	t.Parallel()
	eachContentRule(t, catalogSyncHonoursContentRules)
}

func catalogSyncHonoursContentRules(t *testing.T, kidAccount func(*testing.T, *harness, string) string, hide func(*testing.T, *harness, ...string)) {
	h := newHarness(t)
	items := h.items(t, "?mediaType=music").Items
	hide(t, h, items[0].Pid)
	kid := kidAccount(t, h, "mirror-kid")
	page := func(q string) CatalogSyncPage {
		t.Helper()
		return decodeStatus[CatalogSyncPage](t, get(t, h.ts, "/api/v1/sync/catalog"+q, kid), 200, "sync page")
	}
	upserts := map[string]bool{}
	since, cursor := "", ""
	for {
		q := "?limit=200"
		if cursor != "" {
			q += "&cursor=" + cursor
		}
		p := page(q)
		for _, e := range p.Entries {
			if e.Op == "upsert" {
				upserts[e.Pid] = true
			}
		}
		since = p.NextSince
		if p.NextCursor == nil {
			break
		}
		cursor = *p.NextCursor
	}
	if upserts[items[0].Pid] || !upserts[items[1].Pid] {
		t.Fatalf("the kid's snapshot holds the flagged track %v, the unflagged one %v",
			upserts[items[0].Pid], upserts[items[1].Pid])
	}

	hide(t, h, items[1].Pid)
	var got *CatalogSyncEntry
	for {
		p := page("?since=" + since)
		for _, e := range p.Entries {
			if e.Pid == items[1].Pid {
				got = &e
			}
		}
		since = p.NextSince
		if p.More == nil || !*p.More {
			break
		}
	}
	if got == nil || got.Op != "delete" || got.Reason == nil || *got.Reason != "hidden" {
		t.Errorf("the delta after a flag = %+v, want a hidden tombstone", got)
	}
}

// refuseDeletes makes every delete from table fail until the returned
// func runs, which is how a revoke that cannot complete is staged.
func refuseDeletes(t *testing.T, h *harness, table string) func() {
	t.Helper()
	ctx := context.Background()
	if _, err := h.store.Writer().ExecContext(ctx, `CREATE TRIGGER refuse_`+table+` BEFORE DELETE ON `+table+
		` BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := h.store.Writer().ExecContext(ctx, `DROP TRIGGER refuse_`+table); err != nil {
			t.Fatal(err)
		}
	}
}

// gpodderLoginAs signs the account in over gpodder with a fresh app
// password and answers the session cookie.
func gpodderLoginAs(t *testing.T, h *harness, username, token string) string {
	t.Helper()
	resp := reqAs(t, h, "POST", "/api/v1/users/me/app-passwords", token, map[string]any{"label": "podcasts"})
	secret := decode[AppPasswordCreated](t, resp).Secret
	_, cookie, _, err := h.svc.Podcasts.GpodderLogin(context.Background(), username, username, secret)
	if err != nil || cookie == "" {
		t.Fatalf("gpodder login = %q, %v", cookie, err)
	}
	return cookie
}

// A disable whose revoke fails, of the sessions or of the gpodder
// logins, has still disabled the account: the other half ends and the
// change is on the record, and the failure is reported so a retry
// finishes it, leaving nothing for a re-enable to bring back.
func TestDisableReportsARevokeThatFailed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for i, table := range []string{"sessions", "gpodder_sessions"} {
		name := fmt.Sprintf("sticky%d", i)
		id, token, _ := mediaListener(t, h, name, nil)
		cookie := gpodderLoginAs(t, h, name, token)
		disable := func(v bool) *http.Response {
			return h.patchJSON(t, "/api/v1/users/"+id, map[string]any{"disabled": v})
		}
		allow := refuseDeletes(t, h, table)
		wantStatus(t, disable(true), http.StatusInternalServerError, "a disable whose "+table+" revoke failed")
		allow()
		audited := false
		for _, e := range decode[AuditEventPage](t, get(t, h.ts, "/api/v1/admin/audit?action=user.update", h.token)).Events {
			if e.TargetName != nil && *e.TargetName == name {
				audited = true
			}
		}
		if !audited {
			t.Errorf("the disable whose %s revoke failed left no audit entry", table)
		}
		// The half that did not fail ended all the same.
		wantStatus(t, disable(false), 200, "re-enabling before the retry")
		if table == "sessions" {
			if u, err := h.svc.Podcasts.GpodderSessionUser(context.Background(), cookie); err != nil || u != nil {
				t.Errorf("the gpodder login a failed session revoke left = %v, %v", u, err)
			}
		} else {
			wantStatus(t, get(t, h.ts, "/api/v1/auth/sessions", token), 401, "the session a failed gpodder revoke left")
		}
		wantStatus(t, disable(true), 200, "the retry")
		wantStatus(t, disable(false), 200, "re-enabling")
		wantStatus(t, get(t, h.ts, "/api/v1/auth/sessions", token), 401, "the session after a "+table+" failure")
		if u, err := h.svc.Podcasts.GpodderSessionUser(context.Background(), cookie); err != nil || u != nil {
			t.Errorf("the gpodder login after a %s failure = %v, %v", table, u, err)
		}
	}
}

// Signing out everywhere has happened once the sessions are revoked: it
// is on the record even when ending the gpodder logins then fails, and
// the failure is reported so the caller tries again.
func TestSignOutEverywhereIsAuditedWhenTheGpodderHalfFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id, token, _ := mediaListener(t, h, "halfway", nil)
	gpodderLoginAs(t, h, "halfway", token)
	allow := refuseDeletes(t, h, "gpodder_sessions")
	wantStatus(t, reqAs(t, h, "DELETE", "/api/v1/users/"+id+"/sessions", h.token, nil), http.StatusInternalServerError, "revoke with gpodder refused")
	allow()
	wantStatus(t, get(t, h.ts, "/api/v1/auth/sessions", token), 401, "the revoked session")
	events := decode[AuditEventPage](t, get(t, h.ts, "/api/v1/admin/audit?action=user.sessions-revoke", h.token)).Events
	if len(events) != 1 {
		t.Errorf("sign-out-everywhere audit entries = %d, want 1", len(events))
	}
}

// A task stream re-reads its caller's rights as it goes: an
// administrator demoted mid-stream stops receiving another account's
// task, as a fresh read of it would answer not-found.
func TestTaskStreamFollowsItsCallersRights(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.srv.streamRecheckEvery = 0
	deputy := decodeStatus[UserAccount](t, h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "deputy", "password": testPassword, "roles": []string{"admin"},
	}), 201, "a second administrator")
	token := loginAs(t, h.ts, "deputy", testPassword).Token
	task := decodeStatus[ToolTask](t, h.postJSON(t, "/api/v1/admin/genre-normalize", map[string]any{"dryRun": true}), 202, "queue a task")

	req, err := http.NewRequest("GET", h.ts.URL+"/api/v1/tools/tasks/"+task.Id+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	ended := make(chan struct{})
	go func() {
		io.Copy(io.Discard, stream.Body)
		close(ended)
	}()

	wantStatus(t, h.patchJSON(t, "/api/v1/users/"+deputy.Id, map[string]any{"roles": []string{}}), 200, "demote the deputy")
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the task stream outlived its caller's rights")
	}
}
