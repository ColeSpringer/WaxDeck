package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin/art"

	"github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/service"
)

const (
	artEntryID      = "rv-01JZX5N8QW3F4V9T2B7KD3M9R6"
	artOwnRelease   = "5a6b7c8d-9e0f-4a1b-8c2d-3e4f5a6b7c8d"
	artOwnGroup     = "6b7c8d9e-0f1a-4b2c-9d3e-4f5a6b7c8d9e"
	artGroupRelease = "7c8d9e0f-1a2b-4c3d-ae4f-5a6b7c8d9e0f"
	artGroupOnly    = "8d9e0f1a-2b3c-4d4e-bf5a-6b7c8d9e0f1a"
	artNoRelease    = "9e0f1a2b-3c4d-4e5f-806b-7c8d9e0f1a2b"
)

// seedCandidateCover lays a cover into a data dir's candidate cover store
// as the store writes one, ahead of the service opening over it: the PNG
// as fetched beside its 256 px rendition, named by key and hash. It
// answers the cover's hash and the rendition.
func seedCandidateCover(t *testing.T, dataDir, stem string, picture []byte) (string, []byte) {
	t.Helper()
	dir := filepath.Join(dataDir, "candidate-covers")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	thumb, format, _, _, err := art.Thumbnail(picture, 256)
	if err != nil {
		t.Fatal(err)
	}
	hash := art.Hash(picture)
	for name, data := range map[string][]byte{
		stem + "." + hash + ".full.png":      picture,
		stem + "." + hash + ".256." + format: thumb,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return hash, thumb
}

// A candidate whose release or release group has a cover held carries a
// versioned artUrl that serves the rendition with item artwork's headers,
// revalidates to a 304, and is immutable only under its own version. A
// candidate with no cover held carries none and its URL is a 404, as is
// a release no candidate names and an entry the caller may not read.
func TestReviewCandidatesCarryAndServeTheirCovers(t *testing.T) {
	t.Parallel()
	var ownHash, groupHash string
	var ownThumb, groupThumb []byte
	h := newHarnessWith(t, func(cfg *service.Config) {
		ownHash, ownThumb = seedCandidateCover(t, cfg.DataDir, "release-"+artOwnRelease, coverBytes(t, 10))
		groupHash, groupThumb = seedCandidateCover(t, cfg.DataDir, "group-"+artGroupOnly, coverBytes(t, 20))
	})
	if err := h.store.InsertReviewEntry(context.Background(), db.ReviewEntry{
		ID: artEntryID, Kind: "match", Status: "pending", MediaType: "music", Origin: "scan",
		Title: "Covered", CreatedAtNS: time.Now().UnixNano(),
		Payload: `{"tracks":[],"candidates":[
			{"mbid":"` + artOwnRelease + `","releaseGroupMbid":"` + artOwnGroup + `","title":"Own","artist":"A","trackCount":1,"similarityPct":90,"pairings":[]},
			{"mbid":"` + artGroupRelease + `","releaseGroupMbid":"` + artGroupOnly + `","title":"Group's","artist":"A","trackCount":1,"similarityPct":80,"pairings":[]},
			{"mbid":"` + artNoRelease + `","title":"None","artist":"A","trackCount":1,"similarityPct":70,"pairings":[]}]}`,
	}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "bob", "password": testPassword,
		"permissions": map[string]any{"download": true, "delete": false, "explicitContent": true},
	}), 201, "another user")
	bob := loginAs(t, h.ts, "bob", testPassword).Token

	entry := getReview(t, h, artEntryID)
	if len(entry.Candidates) != 3 {
		t.Fatalf("entry has %d candidates, want 3", len(entry.Candidates))
	}
	base := "/api/v1/review/queue/" + artEntryID + "/candidates/"
	for i, want := range []*string{
		new(base + artOwnRelease + "/art?v=" + ownHash),
		new(base + artGroupRelease + "/art?v=" + groupHash),
		nil,
	} {
		got := entry.Candidates[i].ArtUrl
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("candidate %d artUrl = %v, want %v", i, deref(got), deref(want))
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	serves := func(what, path, ifNoneMatch string, status int, body []byte, etag, cacheControl string) *http.Response {
		t.Helper()
		resp := getArt(t, h, path, ifNoneMatch)
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("%s: status %d (%s), want %d", what, resp.StatusCode, got, status)
		}
		if body != nil && !bytes.Equal(got, body) {
			t.Errorf("%s: served %d bytes that are not the rendition", what, len(got))
		}
		if body != nil && resp.Header.Get("Content-Type") != "image/png" {
			t.Errorf("%s: Content-Type %q", what, resp.Header.Get("Content-Type"))
		}
		for header, want := range map[string]string{
			"ETag": etag, "Cache-Control": cacheControl, "Vary": "Cookie, Authorization",
		} {
			if got := resp.Header.Get(header); got != want {
				t.Errorf("%s: %s = %q, want %q", what, header, got, want)
			}
		}
		return resp
	}
	ownETag := `"` + ownHash + `-256"`
	resp := serves("its own cover", *entry.Candidates[0].ArtUrl, "", 200, ownThumb, ownETag, service.ArtImmutable)
	if resp.Header.Get("X-Content-Type-Options") != service.ArtNoSniff || resp.Header.Get("Content-Security-Policy") != service.ArtCSP {
		t.Errorf("the art guards are %q and %q", resp.Header.Get("X-Content-Type-Options"), resp.Header.Get("Content-Security-Policy"))
	}
	serves("revalidated", *entry.Candidates[0].ArtUrl, ownETag, 304, nil, ownETag, service.ArtImmutable)
	serves("unversioned", base+artOwnRelease+"/art", "", 200, ownThumb, ownETag, service.ArtRevalidate)
	serves("another version", base+artOwnRelease+"/art?v=0123", "", 200, ownThumb, ownETag, service.ArtRevalidate)
	serves("revalidated unversioned", base+artOwnRelease+"/art", ownETag, 304, nil, ownETag, service.ArtRevalidate)
	serves("sized as a client asks", *entry.Candidates[0].ArtUrl+"&size=128", "", 200, ownThumb, ownETag, service.ArtImmutable)
	serves("upper case", base+strings.ToUpper(artOwnRelease)+"/art", "", 200, ownThumb, ownETag, service.ArtRevalidate)
	serves("its group's cover", *entry.Candidates[1].ArtUrl, "", 200, groupThumb, `"`+groupHash+`-256"`, service.ArtImmutable)

	wantStatus(t, getArt(t, h, base+artNoRelease+"/art", ""), 404, "a candidate with no cover held")
	wantStatus(t, getArt(t, h, base+artOwnGroup+"/art", ""), 404, "a release no candidate names")
	wantStatus(t, getArt(t, h, base+artOwnRelease+"/art?size=8", ""), 400, "a size below the floor")
	wantStatus(t, reqAs(t, h, "GET", *entry.Candidates[0].ArtUrl, bob, nil), 404, "another user's entry")
	wantStatus(t, getArt(t, h, "/api/v1/review/queue/rv-01JZX5N8QW3F4V9T2B7KD3M9R7/candidates/"+artOwnRelease+"/art", ""), 404, "no such entry")
}
