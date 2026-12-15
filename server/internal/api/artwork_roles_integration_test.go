package api

import (
	"net/url"
	"strings"
	"testing"
)

// TestPodcastShowArtRoles confirms the art and art-roles endpoints accept a
// podcast-show (pc-) PID, which the spec promises for both but the prefix
// switch used to reject as not-found. art-roles answers 200 (its own-level
// slots, possibly empty) for a recognized entity, so it distinguishes a
// recognized show from the old unrecognized-prefix 404.
func TestPodcastShowArtRoles(t *testing.T) {
	t.Parallel()
	h := newPodcastHarness(t)
	feed := newFeedServer(t, 1)
	resp := h.postJSON(t, "/api/v1/podcasts", map[string]any{"url": feed.feedURL()})
	if resp.StatusCode != 201 {
		t.Fatalf("subscribe status = %d", resp.StatusCode)
	}
	show := decode[Subscription](t, resp).Show
	wantStatus(t, get(t, h.ts, "/api/v1/items/"+show.Pid+"/art-roles", h.token),
		200, "podcast show art-roles")
}

// TestArtworkRolesAndLevelScope covers multi-slot artwork and the
// own-versus-inherited distinction: a front cover set on an item reads as
// its own; a back cover lands in its own slot without touching the front;
// the art-roles listing reports both slots with their pixel dimensions; each
// slot reads back its own image; clearing the front drops own-art while the
// back slot survives; and a bad role is rejected.
func TestArtworkRolesAndLevelScope(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	page := h.items(t, "")
	if len(page.Items) == 0 {
		t.Fatal("no items in the demo library")
	}
	pid := page.Items[0].Pid
	png := tinyPNG(t)

	// A front cover set on the item is its own (not inherited).
	resp := metadataPutBytes(t, h.ts, "/api/v1/items/"+pid+"/artwork", h.token, png)
	wantStatus(t, resp, 200, "set front")
	meta := h.itemMeta(t, pid)
	if !meta.HasArtwork || !meta.HasOwnArtwork {
		t.Fatalf("after set front: hasArtwork=%v hasOwnArtwork=%v, want true/true",
			meta.HasArtwork, meta.HasOwnArtwork)
	}

	// A back cover lands in its own slot.
	resp = metadataPutBytes(t, h.ts, "/api/v1/items/"+pid+"/artwork?role=back", h.token, png)
	wantStatus(t, resp, 200, "set back")

	// A bad role on the write path is rejected up front.
	resp = metadataPutBytes(t, h.ts, "/api/v1/items/"+pid+"/artwork?role=bogus", h.token, png)
	wantStatus(t, resp, 400, "set bad role")

	// art-roles lists both own-level slots, with pixel dimensions.
	roles := decode[ArtRoles](t, get(t, h.ts, "/api/v1/items/"+pid+"/art-roles", h.token))
	got := map[string]ArtRoleInfo{}
	for _, r := range roles.Roles {
		got[string(r.Role)] = r
	}
	if _, ok := got["front"]; !ok {
		t.Fatalf("art-roles missing front: %+v", roles.Roles)
	}
	if _, ok := got["back"]; !ok {
		t.Fatalf("art-roles missing back: %+v", roles.Roles)
	}
	if fr := got["front"]; fr.Width == nil || *fr.Width <= 0 || fr.Height == nil || *fr.Height <= 0 {
		t.Fatalf("front role missing dimensions: %+v", fr)
	}

	// Each slot reads back its own image; a bad role is rejected.
	wantStatus(t, get(t, h.ts, "/api/v1/items/"+pid+"/art?role=back", h.token), 200, "read back")
	wantStatus(t, get(t, h.ts, "/api/v1/items/"+pid+"/art?role=front", h.token), 200, "read front")
	wantStatus(t, get(t, h.ts, "/api/v1/items/"+pid+"/art?role=bogus", h.token), 400, "bad role")

	// Clearing the front drops own-art; the back slot survives. The
	// front row itself stays, pinned and empty: the PUT above locked
	// the slot (the `lock` parameter defaults true) and a clear leaves
	// the pin as the caller set it, so what is left is the "no cover,
	// and do not refill it" state rather than a slot enrichment may
	// fill on its next pass.
	wantStatus(t, h.deleteReq(t, "/api/v1/items/"+pid+"/artwork"), 204, "clear front")
	if h.itemMeta(t, pid).HasOwnArtwork {
		t.Fatal("after clearing the front cover, hasOwnArtwork stayed true")
	}
	after := decode[ArtRoles](t, get(t, h.ts, "/api/v1/items/"+pid+"/art-roles", h.token))
	var front *ArtRoleInfo
	var backStill bool
	for i, r := range after.Roles {
		switch string(r.Role) {
		case "front":
			front = &after.Roles[i]
		case "back":
			backStill = true
		}
	}
	if front == nil {
		t.Fatalf("front slot lost its pin on a clear: %+v", after.Roles)
	}
	if deref(front.Format) != "" {
		t.Errorf("front slot kept an image through a clear: %+v", front)
	}
	if front.Locked == nil || !*front.Locked {
		t.Errorf("front slot came back unpinned, so the next enrichment refills it: %+v", front)
	}
	if !backStill {
		t.Fatalf("back slot lost when clearing front: %+v", after.Roles)
	}
}

// TestArtCacheHeaders pins the caching contract the client grids are
// built on: the URL a read hands out carries the cover's version, and
// only a response whose version names the picture it serves is cached
// for good. Anything else revalidates through the ETag, so a replaced
// cover is never drawn from a copy cached under the URL it left. The 304
// carries the same headers as the body.
func TestArtCacheHeaders(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	page := h.items(t, "")
	if len(page.Items) == 0 {
		t.Fatal("no items in the demo library")
	}
	pid := page.Items[0].Pid
	wantStatus(t, metadataPutBytes(t, h.ts, "/api/v1/items/"+pid+"/artwork", h.token, tinyPNG(t)),
		200, "set front")
	item := decode[Item](t, get(t, h.ts, "/api/v1/items/"+pid, h.token))
	versioned := deref(item.ArtUrl)
	if !strings.Contains(versioned, "?v=") {
		t.Fatalf("artUrl = %q, want the cover's version in it", versioned)
	}

	resp := getArt(t, h, versioned+"&size=256", "")
	etag := resp.Header.Get("ETag")
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("art status = %d, want 200", resp.StatusCode)
	}
	if etag == "" {
		t.Error("the art response carries no ETag")
	}
	for _, c := range []struct {
		name, path, ifNoneMatch string
		status                  int
		want                    string
	}{
		{"the versioned URL", versioned + "&size=256", "", 200, artImmutable},
		{"its revalidation", versioned + "&size=256", etag, 304, artImmutable},
		{"no version", "/api/v1/items/" + pid + "/art?size=256", "", 200, artRevalidate},
		{"no version, revalidated", "/api/v1/items/" + pid + "/art?size=256", etag, 304, artRevalidate},
		{"a version the cover left", "/api/v1/items/" + pid + "/art?size=256&v=0123abcd", "", 200, artRevalidate},
	} {
		got := getArt(t, h, c.path, c.ifNoneMatch)
		got.Body.Close()
		if got.StatusCode != c.status {
			t.Errorf("%s: status = %d, want %d", c.name, got.StatusCode, c.status)
			continue
		}
		if cc := got.Header.Get("Cache-Control"); cc != c.want {
			t.Errorf("%s: Cache-Control = %q, want %q", c.name, cc, c.want)
		}
		// Artwork follows the item's visibility, so a cache shared by
		// two accounts must key on the session and no shared cache may
		// store it at all.
		if v := got.Header.Get("Vary"); v != artVary {
			t.Errorf("%s: Vary = %q, want %q", c.name, v, artVary)
		}
		if e := got.Header.Get("ETag"); e != etag {
			t.Errorf("%s: ETag = %q, want %q", c.name, e, etag)
		}
	}

	// The validator names the rung that answered, not the size that was
	// typed. Two requests that round to one rung are one picture and
	// share a validator; keying by the raw request instead would
	// survive a change to the ladder, so a browser holding pre-flip
	// bytes would revalidate into a 304 and keep the stale image for
	// as long as it held it.
	rounded := getArt(t, h, "/api/v1/items/"+pid+"/art?size=200", "")
	roundedETag := rounded.Header.Get("ETag")
	rounded.Body.Close()
	if !strings.HasSuffix(strings.TrimSuffix(roundedETag, `"`), "-256") {
		t.Errorf("ETag for size=200 = %q, want it keyed by the 256 rung", roundedETag)
	}
	sibling := getArt(t, h, "/api/v1/items/"+pid+"/art?size=250", "")
	siblingETag := sibling.Header.Get("ETag")
	sibling.Body.Close()
	if siblingETag != roundedETag {
		t.Errorf("size=250 ETag = %q, size=200 ETag = %q; one rung answers both",
			siblingETag, roundedETag)
	}
	// And the conditional request across the pair is honoured, which is
	// the behaviour the shared validator exists to buy.
	shared := getArt(t, h, "/api/v1/items/"+pid+"/art?size=250", roundedETag)
	shared.Body.Close()
	if shared.StatusCode != 304 {
		t.Errorf("If-None-Match across the rung status = %d, want 304", shared.StatusCode)
	}
}

// TestArtRoleURLsCarryTheirRolesVersion pins the same contract for a
// slot other than the front, as the player draws an item's back cover
// from its art-roles read: the slot's URL names its own version and is
// cached for good, and a version that is not the slot's revalidates.
func TestArtRoleURLsCarryTheirRolesVersion(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	page := h.items(t, "")
	if len(page.Items) == 0 {
		t.Fatal("no items in the demo library")
	}
	pid := page.Items[0].Pid
	wantStatus(t, metadataPutBytes(t, h.ts, "/api/v1/items/"+pid+"/artwork", h.token, tinyPNG(t)),
		200, "set front")
	wantStatus(t, metadataPutBytes(t, h.ts, "/api/v1/items/"+pid+"/artwork?role=back", h.token, bigPNG(t, 64)),
		200, "set back")

	roles := decode[ArtRoles](t, get(t, h.ts, "/api/v1/items/"+pid+"/art-roles", h.token))
	urls := map[string]string{}
	for _, r := range roles.Roles {
		urls[string(r.Role)] = deref(r.Url)
	}
	back, err := url.Parse(urls["back"])
	if err != nil || back.Query().Get("role") != "back" || back.Query().Get("v") == "" {
		t.Fatalf("back slot url = %q, want its role and its version", urls["back"])
	}
	front, err := url.Parse(urls["front"])
	if err != nil || front.Query().Get("v") == "" || front.Query().Get("v") == back.Query().Get("v") {
		t.Fatalf("front slot url = %q beside back %q, want a version of its own", urls["front"], urls["back"])
	}

	stale := url.Values{"role": {"back"}, "v": {front.Query().Get("v")}, "size": {"256"}}
	for _, c := range []struct {
		name, path string
		want       string
	}{
		{"the back slot's URL", urls["back"] + "&size=256", artImmutable},
		{"the back slot under the front's version", "/api/v1/items/" + pid + "/art?" + stale.Encode(), artRevalidate},
		{"the back slot with no version", "/api/v1/items/" + pid + "/art?role=back&size=256", artRevalidate},
	} {
		got := getArt(t, h, c.path, "")
		got.Body.Close()
		if got.StatusCode != 200 {
			t.Errorf("%s: status = %d, want 200", c.name, got.StatusCode)
			continue
		}
		if cc := got.Header.Get("Cache-Control"); cc != c.want {
			t.Errorf("%s: Cache-Control = %q, want %q", c.name, cc, c.want)
		}
	}
}

// TestArtURLsCarryTheCoverVersion pins what lets a client cache a cover
// for good: the URL a listing, an album's detail and an album bucket hand
// out names the cover's version, and moves when the cover is replaced.
func TestArtURLsCarryTheCoverVersion(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var album string
	var members []string
	for _, it := range h.items(t, "?limit=200").Items {
		if album == "" && deref(it.AlbumPid) != "" {
			album = *it.AlbumPid
		}
		if album != "" && deref(it.AlbumPid) == album {
			members = append(members, it.Pid)
		}
	}
	if album == "" {
		t.Fatal("no album in the demo library")
	}
	urls := func() (item, detail, bucket string) {
		t.Helper()
		for _, it := range h.items(t, "?limit=200").Items {
			if it.Pid == members[0] {
				item = deref(it.ArtUrl)
			}
		}
		detail = deref(decode[AlbumDetail](t, get(t, h.ts, "/api/v1/albums/"+album, h.token)).ArtUrl)
		for _, b := range facetPage(t, h, "?dimension=album&limit=200").Buckets {
			if deref(b.EntityPid) == album {
				bucket = deref(b.ArtUrl)
			}
		}
		for _, u := range []string{item, detail, bucket} {
			if !strings.Contains(u, "?v=") {
				t.Fatalf("art URLs %q, %q, %q: want each to carry the cover's version", item, detail, bucket)
			}
		}
		return item, detail, bucket
	}
	// Every member carries the cover, so the album draws it whichever
	// member it borrows from.
	cover := func(shade uint8) {
		t.Helper()
		for _, pid := range members {
			wantStatus(t, metadataPutBytes(t, h.ts, "/api/v1/items/"+pid+"/artwork", h.token, coverBytes(t, shade)),
				200, "set front")
		}
	}
	cover(40)
	item, detail, bucket := urls()
	cover(200)
	item2, detail2, bucket2 := urls()
	if item2 == item || detail2 == detail || bucket2 == bucket {
		t.Errorf("art URLs after the cover changed: item %q -> %q, album %q -> %q, bucket %q -> %q; want each to move",
			item, item2, detail, detail2, bucket, bucket2)
	}
	// The URL handed out is the one the picture is cached for good under.
	resp := getArt(t, h, item2, "")
	resp.Body.Close()
	if cc := resp.Header.Get("Cache-Control"); resp.StatusCode != 200 || cc != artImmutable {
		t.Errorf("GET %s = %d, Cache-Control %q; want 200 and %q", item2, resp.StatusCode, cc, artImmutable)
	}
}

// TestArtworkRolePins covers pinning one slot at a time. The two
// spellings differ in reach: the whole-artwork pin is the front cover's
// and also gates enrichment's fills in every other role, while a role's
// own pin holds that one slot. A read reports the effective lock, which
// is why an auxiliary slot can read pinned with nothing of its own set.
func TestArtworkRolePins(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	page := h.items(t, "")
	var albumPid string
	for _, it := range page.Items {
		if it.AlbumPid != nil && *it.AlbumPid != "" {
			albumPid = *it.AlbumPid
			break
		}
	}
	if albumPid == "" {
		t.Fatal("no demo item carries an album entity")
	}
	lock := "/api/v1/entities/album/" + albumPid + "/artwork/lock"

	// A clean slate: setting an album cover pins the whole artwork, and
	// this test is about the roles under it.
	wantStatus(t, putJSON(t, h.ts, lock, h.token, map[string]any{"locked": false}),
		200, "start unpinned")
	if entityPinned(t, h, lock+"?role=back") {
		t.Fatal("the back slot starts pinned")
	}

	// One auxiliary role alone: pinned, while its neighbours and the
	// front cover stay open.
	wantStatus(t, putJSON(t, h.ts, lock+"?role=back", h.token, map[string]any{"locked": true}),
		200, "pin the back slot")
	if !entityPinned(t, h, lock+"?role=back") {
		t.Fatal("the back slot did not pin")
	}
	for _, role := range []string{"disc", "booklet", "background"} {
		if entityPinned(t, h, lock+"?role="+role) {
			t.Errorf("pinning back also pinned %s", role)
		}
	}
	if entityPinned(t, h, lock) {
		t.Error("pinning an auxiliary role pinned the whole artwork")
	}

	// The whole-artwork pin reaches every role, which is the reach a
	// caller cannot get by pinning them one at a time.
	wantStatus(t, putJSON(t, h.ts, lock, h.token, map[string]any{"locked": true}),
		200, "pin the whole artwork")
	for _, role := range []string{"front", "back", "disc", "booklet", "background"} {
		if !entityPinned(t, h, lock+"?role="+role) {
			t.Errorf("the whole-artwork pin does not reach %s", role)
		}
	}

	// And lifting one role under it changes nothing: the effective lock
	// is still the whole-artwork one. The write's own answer has to say
	// so too - a client that recorded the requested value would show
	// the slot open while enrichment is still held off it, and the very
	// next read would contradict it.
	resp := putJSON(t, h.ts, lock+"?role=disc", h.token, map[string]any{"locked": false})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("unpin one role under the whole pin: status %d", resp.StatusCode)
	}
	if !decode[ArtworkLock](t, resp).Locked {
		t.Error("the write answered unlocked for a slot the whole pin still holds")
	}
	if !entityPinned(t, h, lock+"?role=disc") {
		t.Error("unpinning one role escaped the whole-artwork pin")
	}

	// An unknown role is a refusal on both verbs rather than a silent
	// fall back to the front, which would pin the wrong slot.
	wantStatus(t, get(t, h.ts, lock+"?role=sleeve", h.token), 400, "read an unknown role")
	wantStatus(t, putJSON(t, h.ts, lock+"?role=sleeve", h.token, map[string]any{"locked": true}),
		400, "pin an unknown role")

	// The item branch spells the same thing through the field-lock
	// surface: `art` is the whole pin, `art.<role>` one slot.
	pid := page.Items[0].Pid
	resp = putJSON(t, h.ts, "/api/v1/items/"+pid+"/locks", h.token,
		map[string]any{"fields": []string{"art.booklet"}, "locked": true})
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("locking one item art role: status %d", resp.StatusCode)
	}
	if fields := decode[LocksResult](t, resp).LockedFields; !containsString(fields, "art.booklet") {
		t.Errorf("locked fields = %v, want art.booklet", fields)
	}
}
