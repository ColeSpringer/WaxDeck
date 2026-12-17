package service

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/fixtures"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/stubsource"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// The acquired-import sites (the merge tool's result, an upload's
// duplicate probe, and the review settle of an upload) know that a file
// arrived, not how, and pass no SourceType (a download's settle names
// the source it came through). An import that relinks a standing item
// fills its origin only from the same acquisition, so neither no claim
// nor a manual one replaces the rss or youtube origin a download had
// already recorded.
func TestAcquiredImportKeepsAStandingOrigin(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		claim model.SourceType
		want  model.SourceType
	}{
		{name: "no claim", claim: "", want: model.SourceYouTube},
		{name: "manual claim", claim: model.SourceManual, want: model.SourceYouTube},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc := newAcquiredOriginFixture(t)

			page, err := svc.lib.QueryPage(ctx,
				visibleItems().OrderBy("title", false).Build(), "", 10, false, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Items) != 1 {
				t.Fatalf("scanned %d items, want 1", len(page.Items))
			}
			it := page.Items[0]

			// The origin a download would have recorded. LockOff
			// matters: a locked row is skipped in silence by the
			// automatic writers, which would make the assertion below
			// pass for the wrong reason.
			if err := svc.lib.SetAcquisition(ctx, it.PID, model.AcquisitionInput{
				SourceType: model.SourceYouTube,
				SourceURL:  "https://www.youtube.test/watch?v=abc123",
				SourceID:   "abc123",
				Provider:   "waxtap",
			}, waxbin.AcquisitionEditOptions{Lock: model.LockOff}); err != nil {
				t.Fatalf("recording the download's origin: %v", err)
			}

			res, err := svc.lib.ImportAcquired(ctx,
				waxbin.AcquiredFile{Path: string(it.Path)}, model.KindTrack,
				waxbin.AcquiredMeta{SourceType: tc.claim, Copy: false, DupPolicy: model.DupAllow})
			if err != nil {
				t.Fatalf("importing the acquired file: %v", err)
			}
			if res.Plan == nil {
				t.Fatal("the import planner produced no plan")
			}
			if _, err := svc.lib.ApplyImport(ctx, res.Plan); err != nil {
				t.Fatalf("applying the import: %v", err)
			}

			acq, err := svc.lib.Acquisition(ctx, it.PID)
			if err != nil {
				t.Fatalf("reading the origin back: %v", err)
			}
			if acq.SourceType != tc.want {
				t.Errorf("sourceType = %q, want %q", acq.SourceType, tc.want)
			}
			// The merge is field-wise, so the url and id ride through
			// either way: emptiness is not evidence.
			if acq.SourceID != "abc123" {
				t.Errorf("sourceId = %q, want the download's", acq.SourceID)
			}
		})
	}
}

// An audiobook downloaded from a playlist records the playlist as its
// origin, its address with its id, never the first chapter's video id
// that chapter's own tags carry.
func TestAPlaylistDownloadedAsABookRecordsThePlaylist(t *testing.T) {
	t.Parallel()
	media := t.TempDir()
	audio := map[string][]byte{}
	for i, id := range []string{"ch-1", "ch-2"} {
		paths, err := fixtures.Generate(media, fixtures.Spec{Name: id, Codec: fixtures.CodecMP3, Duration: time.Duration(2+i) * time.Second,
			Tags: map[string]string{"TITLE": fmt.Sprintf("Chapter %d", i+1), "ARTIST": "Ann Author"}})
		if err != nil {
			t.Fatal(err)
		}
		if audio[id], err = os.ReadFile(paths[0]); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/audio/"); ok {
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write(audio[id])
			return
		}
		_, _ = io.WriteString(w, `{"id":"PLbook","title":"The Listed Book","entries":[{"id":"ch-1","title":"Chapter 1"},{"id":"ch-2","title":"Chapter 2"}]}`)
	}))
	t.Cleanup(srv.Close)
	ctx, svc, uc := acquireFixture(t, stubsource.New(srv.URL))
	list := srv.URL + "/lists/PLbook"
	task, err := svc.Ingest.StartAcquisition(ctx, uc, list, true, "audiobook", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	row := storedTask(t, ctx, svc, task.ID)
	entries := taskParamsOf(&row).Entries
	if row.State != taskStateDone || len(entries) != 1 {
		t.Fatalf("task = %s with entries %v (error %q), want it done with the book's one entry", row.State, entries, row.Error)
	}
	if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, entries[0], "as-is", "", "", false); err != nil {
		t.Fatal(err)
	}
	_, p := decidedEntry(t, ctx, svc, entries[0])
	book := p.Tracks[0].PID
	for _, doc := range p.Tracks {
		if doc.PID == "" || doc.PID != book {
			t.Fatalf("parts landed on %q and %q, want one book", book, doc.PID)
		}
	}
	acq, err := svc.lib.Acquisition(ctx, model.PID(book))
	if err != nil {
		t.Fatal(err)
	}
	if acq.SourceType != model.SourceYouTube || acq.SourceURL != list || acq.SourceID != "PLbook" {
		t.Errorf("book origin = %s %q id %q, want %s %q id %q", acq.SourceType, acq.SourceURL, acq.SourceID, model.SourceYouTube, list, "PLbook")
	}
}

// The parts of a listed book a run staged and died before giving an
// entry, as a server stop leaves them, open on the next run knowing the
// list's address and id, as the run's own parts do.
func TestAListedBooksStrandedPartsKeepTheList(t *testing.T) {
	t.Parallel()
	src := &stagingSource{}
	src.answerThree(func(context.Context) error { panic("the run died") })
	ctx, svc, uc := acquireFixture(t, src)
	task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLthree", false, "audiobook", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the run did not die")
			}
		}()
		drainOnce(t, ctx, svc)
	}()
	src.answerThree(nil)
	drainTaskAt(t, ctx, svc, time.Now().Add(time.Hour))
	row := storedTask(t, ctx, svc, task.ID)
	entries := taskParamsOf(&row).Entries
	if row.State != taskStateDone || len(entries) != 2 {
		t.Fatalf("task = %s with entries %v (error %q), want it done with the stranded parts' entry and the last part's", row.State, entries, row.Error)
	}
	for _, id := range entries {
		_, p := decidedEntry(t, ctx, svc, id)
		if p.ListURL != "https://tube.example/playlist?list=PLthree" || p.ListID != "PLthree" {
			t.Errorf("entry of %d parts names list %q id %q, want the list's", len(p.Tracks), p.ListURL, p.ListID)
		}
	}
}

// A list downloaded again as an audiobook at another bit rate in its own
// codec pairs each part with the part its list place holds: the better
// download plays and the first stays beside it.
func TestAListedBookDownloadedAgainAtABetterRatePairsEachPart(t *testing.T) {
	t.Parallel()
	var audio atomic.Pointer[map[string][]byte]
	encode := func(bitrate int) {
		dir := t.TempDir()
		got := map[string][]byte{}
		for i, id := range []string{"ch-1", "ch-2"} {
			data, err := os.ReadFile(bookMP3(t, dir, id, fmt.Sprintf("Chapter %d", i+1), time.Duration(2+i)*time.Second, bitrate, nil))
			if err != nil {
				t.Fatal(err)
			}
			got[id] = data
		}
		audio.Store(&got)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/audio/"); ok {
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write((*audio.Load())[id])
			return
		}
		_, _ = io.WriteString(w, `{"id":"PLbook","title":"The Listed Book","entries":[{"id":"ch-1","title":"Chapter 1"},{"id":"ch-2","title":"Chapter 2"}]}`)
	}))
	t.Cleanup(srv.Close)
	ctx, svc, uc := acquireFixture(t, stubsource.New(srv.URL))
	acquire := func(bitrate int) string {
		encode(bitrate)
		task, err := svc.Ingest.StartAcquisition(ctx, uc, srv.URL+"/lists/PLbook", true, "audiobook", "", "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		drainOnce(t, ctx, svc)
		row := storedTask(t, ctx, svc, task.ID)
		entries := taskParamsOf(&row).Entries
		if row.State != taskStateDone || len(entries) != 1 {
			t.Fatalf("task = %s with entries %v (error %q), want it done with the book's one entry", row.State, entries, row.Error)
		}
		if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, entries[0], "as-is", "", "", false); err != nil {
			t.Fatalf("deciding the %d kb/s download: %v", bitrate/1000, err)
		}
		return entries[0]
	}
	first := acquire(64000)
	again := acquire(128000)
	book := landedBook(t, ctx, svc, first).PID
	if got := landedBook(t, ctx, svc, again).PID; got != book {
		t.Fatalf("the 128 kb/s download landed on %s, want the book %s", got, book)
	}
	wantRates(t, ctx, svc, book, map[int][]string{1: {"plays 128", "alternate 64"}, 2: {"plays 128", "alternate 64"}})
}

func newAcquiredOriginFixture(t *testing.T) (context.Context, *Library) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	libDir := t.TempDir()
	if _, err := fixtures.Generate(libDir, fixtures.Spec{
		Name: "acquired", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": "Acquired Cut", "ARTIST": "Night Transit"},
	}); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	store, err := wdb.Open(ctx, filepath.Join(dataDir, "waxdeck.db"))
	if err != nil {
		t.Fatal(err)
	}
	group := supervise.NewGroup(log)
	svc, err := Open(ctx, Config{
		DataDir: dataDir,
		Roots:   []Root{{Name: "lib", Path: libDir, Managed: true}},
		Logger:  log,
	}, store, group)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		group.Wait()
		svc.Close()
		store.Close()
	})
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatalf("scanning the fixture library: %v", err)
	}
	return ctx, svc
}
