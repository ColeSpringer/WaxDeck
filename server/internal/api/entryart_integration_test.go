package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin/art"
	waxlabel "github.com/colespringer/waxlabel"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/providers"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// countingCovers is a Cover Art Archive that counts what it is asked and
// holds nothing.
type countingCovers struct{ asked atomic.Int32 }

func (c *countingCovers) FrontCover(context.Context, string) ([]byte, string, error) {
	c.asked.Add(1)
	return nil, "", errors.New("no cover")
}

func (c *countingCovers) GroupFrontCover(context.Context, string) ([]byte, string, error) {
	c.asked.Add(1)
	return nil, "", errors.New("no cover")
}

func (c *countingCovers) LargeFront(context.Context, string) (providers.Front, error) {
	c.asked.Add(1)
	return providers.Front{}, errors.New("no cover")
}

func (c *countingCovers) LargeGroupFront(context.Context, string) (providers.Front, error) {
	c.asked.Add(1)
	return providers.Front{}, errors.New("no cover")
}

func (c *countingCovers) FrontCoverURL(id string) string {
	return "https://coverartarchive.test/release/" + id + "/front"
}

func (c *countingCovers) GroupFrontCoverURL(id string) string {
	return "https://coverartarchive.test/release-group/" + id + "/front"
}

// stagedPicture is the front picture an entry's first staged file
// carries, read off the file itself.
func stagedPicture(t *testing.T, h *harness, entryID string) []byte {
	t.Helper()
	rows, err := h.store.ListUploadsByReviewEntry(context.Background(), entryID)
	if err != nil || len(rows) == 0 {
		t.Fatalf("the entry's uploads: %v, %v", rows, err)
	}
	doc, err := waxlabel.ParseFile(context.Background(), rows[0].StagingPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range doc.Pictures() {
		if p.Type == waxlabel.PicFrontCover {
			return p.Data
		}
	}
	t.Fatal("the staged file carries no front picture")
	return nil
}

// queuedArt is the artUrl an entry carries on the queue's page.
func queuedArt(t *testing.T, h *harness, entryID string) *string {
	t.Helper()
	page := decode[ReviewEntryPage](t, get(t, h.ts, "/api/v1/review/queue?limit=200", h.token))
	for _, e := range page.Entries {
		if e.Id == entryID {
			return e.ArtUrl
		}
	}
	t.Fatalf("entry %s is not on the queue", entryID)
	return nil
}

// A downloaded and an uploaded entry each carry, on the queue and in the
// detail, an artUrl that serves the rendition of the picture its staged
// file carries with item artwork's headers, revalidates to a 304, and
// answers no one else. No request leaves the server for it. Once the
// upload is kept as it is, its URL is the item's cover.
func TestAReviewEntryCarriesAndServesItsOwnPicture(t *testing.T) {
	t.Parallel()
	const videoURL = "https://tube.example/watch?v=entryart"
	covers := &countingCovers{}
	src := &fakeAcquireSource{files: map[string]string{videoURL: downloadFixture(t, "Entry Art Cut", videoURL)}}
	h := newHarnessWith(t, func(cfg *service.Config) {
		cfg.SourceProviders = append(cfg.SourceProviders, src)
		for i := range cfg.Roots {
			cfg.Roots[i].Managed = true
		}
		cfg.AllowPrivateFeedHosts = true
		cfg.ReleaseCovers = covers
	})
	wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{
		"username": "bob", "password": testPassword,
		"permissions": map[string]any{"download": true, "delete": false, "explicitContent": true},
	}), 201, "another user")
	bob := loginAs(t, h.ts, "bob", testPassword).Token

	task := decodeStatus[ToolTask](t, h.postJSON(t, "/api/v1/acquisitions",
		map[string]any{"url": videoURL, "mediaType": "music"}), 202, "acquisition")
	drainTools(t, h)
	done := decode[ToolTask](t, get(t, h.ts, "/api/v1/tools/tasks/"+task.Id, h.token))
	if done.State != "done" || done.ResultPids == nil || len(*done.ResultPids) != 1 {
		t.Fatalf("acquire task = %+v", done)
	}
	downloaded := (*done.ResultPids)[0]

	paths, err := fixtures.Generate(t.TempDir(), fixtures.Spec{
		Name: "own-art", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": "Own Art", "ARTIST": "Upload Band", "ALBUM": "Own Art"},
	})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := waxlabel.ParseFile(context.Background(), paths[0])
	if err != nil {
		t.Fatal(err)
	}
	ed := doc.Edit()
	ed.AddPicture(waxlabel.Picture{Type: waxlabel.PicFrontCover, MIME: "image/png", Data: coverBytes(t, 120)})
	plan, err := ed.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := plan.Execute(context.Background(), waxlabel.SaveBack()); err != nil {
		t.Fatal(err)
	}
	up := uploadFile(t, h, h.token, paths[0], "music", "")
	if up.ReviewEntryId == nil {
		t.Fatal("the upload opened no entry")
	}
	uploaded := *up.ReviewEntryId
	drainMatches(t, h)

	for what, id := range map[string]string{"download": downloaded, "upload": uploaded} {
		picture := stagedPicture(t, h, id)
		hash := art.Hash(picture)
		thumb, _, _, _, err := art.Thumbnail(picture, 256)
		if err != nil {
			t.Fatal(err)
		}
		want := "/api/v1/review/queue/" + id + "/art?v=" + hash
		if got := getReview(t, h, id).ArtUrl; got == nil || *got != want {
			t.Fatalf("%s: detail artUrl = %v, want %s", what, deref(got), want)
		}
		if got := queuedArt(t, h, id); got == nil || *got != want {
			t.Errorf("%s: queued artUrl = %v, want %s", what, deref(got), want)
		}
		etag := `"` + hash + `-256"`
		resp := getArt(t, h, want, "")
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !bytes.Equal(body, thumb) {
			t.Fatalf("%s: art = %d with %d bytes, want the rendition", what, resp.StatusCode, len(body))
		}
		for header, v := range map[string]string{
			"Content-Type": "image/png", "ETag": etag, "Cache-Control": service.ArtImmutable,
			"Vary": "Cookie, Authorization", "X-Content-Type-Options": service.ArtNoSniff,
			"Content-Security-Policy": service.ArtCSP,
		} {
			if got := resp.Header.Get(header); got != v {
				t.Errorf("%s: %s = %q, want %q", what, header, got, v)
			}
		}
		revalidated := getArt(t, h, want, etag)
		revalidated.Body.Close()
		if revalidated.StatusCode != 304 || revalidated.Header.Get("ETag") != etag {
			t.Errorf("%s: revalidation = %d with ETag %q, want 304", what, revalidated.StatusCode, revalidated.Header.Get("ETag"))
		}
		wantStatus(t, reqAs(t, h, "GET", want, bob, nil), 404, what+": another user's entry")
	}
	if n := covers.asked.Load(); n != 0 {
		t.Errorf("the archive was asked %d times, want none", n)
	}
	src.mu.Lock()
	fetched := len(src.asked)
	src.mu.Unlock()
	if fetched != 1 {
		t.Errorf("the source was asked for %d videos, want the one download", fetched)
	}

	result := decodeStatus[ReviewDecideResult](t, h.postJSON(t, "/api/v1/review/queue/"+uploaded+"/decide",
		map[string]any{"action": "as-is"}), 200, "as-is")
	tracks := getReview(t, h, uploaded).Tracks
	if len(tracks) != 1 || tracks[0].Pid == nil {
		t.Fatalf("tracks after the decision = %+v", tracks)
	}
	item := decode[Item](t, get(t, h.ts, "/api/v1/items/"+*tracks[0].Pid, h.token))
	if item.ArtUrl == nil || !strings.HasPrefix(*item.ArtUrl, "/api/v1/items/"+*tracks[0].Pid+"/art?v=") {
		t.Fatalf("the item's artUrl = %v", deref(item.ArtUrl))
	}
	if got := result.Entry.ArtUrl; got == nil || *got != *item.ArtUrl {
		t.Errorf("the decision's artUrl = %v, want the item's %s", deref(got), *item.ArtUrl)
	}
	if got := queuedArt(t, h, uploaded); got == nil || *got != *item.ArtUrl {
		t.Errorf("queued artUrl after the decision = %v, want the item's %s", deref(got), *item.ArtUrl)
	}
	wantStatus(t, getArt(t, h, *item.ArtUrl, ""), 200, "the item's cover")
	wantStatus(t, getArt(t, h, "/api/v1/review/queue/"+uploaded+"/art", ""), 404, "the landed entry's own picture")
}
