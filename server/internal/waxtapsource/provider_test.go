package waxtapsource

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	waxbin "github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/config"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/podcast"
	"github.com/colespringer/waxbin/source"
	catalogerr "github.com/colespringer/waxbin/waxerr"
	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
	waxlabel "github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"
	waxtap "github.com/colespringer/waxtap/v3"
	"github.com/colespringer/waxtap/v3/waxerr"
)

// fakeTap is a canned, network-free tap. Its Enumerate honors MaxItems, Stop
// and Skip the way the real client documents them (Stop halts before appending
// the matched entry; MaxItems counts appended entries, which skipped ones are
// not).
type fakeTap struct {
	playlist  waxtap.Playlist
	infos     map[string]*waxtap.Video
	infoErrs  map[string]error
	infoCalls []string
	// infoOpts is how many read options each Info call carried, beside
	// infoCalls.
	infoOpts []int
	// beforeInfo, when set, runs as each Info call starts.
	beforeInfo func(id string)

	// workDir is where the provider stages downloads; Download writes payload
	// into the staged fetch file it finds there.
	workDir     string
	payload     []byte
	downloadErr error
	downloads   int
	warnings    []waxtap.Warning // emitted as events, and echoed on a successful Result
	// events are emitted after the warnings, as the download's stages.
	events []waxtap.Event
	// lastReq is the request the provider built, for the tests that are
	// about the spec rather than about the bytes.
	lastReq waxtap.Request
	// cards is what a download's own read of a video's page states of its
	// music, which a lookup does not bring.
	cards map[string]*waxtap.Music
	// lastEnum is the options the provider asked enumeration with.
	lastEnum waxtap.EnumerateOptions
	// enumErr, when set, fails every listing, and listErr those that look
	// nothing up.
	enumErr error
	listErr error
	// pageErr, when set, fails the page after the first pageAt entries, as
	// the real client reports it: the entries so far, the failure in
	// Errors and a resume point at the page.
	pageErr error
	pageAt  int
	// enumURLs is the link each listing was asked for.
	enumURLs []string
	// ages, when set, has a listing say how old each video is, counted from
	// made or else from the date its lookup gives.
	ages *ages
	made map[string]time.Time
	// followedAt is the clock's time as the list is followed, zero for
	// pendingProvider's.
	followedAt time.Time
}

var _ tap = (*fakeTap)(nil)

func (f *fakeTap) Enumerate(ctx context.Context, url string, opts waxtap.EnumerateOptions) (*waxtap.Playlist, error) {
	f.lastEnum = opts
	f.enumURLs = append(f.enumURLs, url)
	if f.enumErr != nil {
		return nil, f.enumErr
	}
	if f.listErr != nil && !opts.Enrich {
		return nil, f.listErr
	}
	out := &waxtap.Playlist{ID: f.playlist.ID, Title: f.playlist.Title, Author: f.playlist.Author, VideoCount: f.playlist.VideoCount}
	for _, e := range f.playlist.Entries {
		if opts.Stop != nil && opts.Stop(e.VideoID) {
			break
		}
		if opts.Skip != nil && opts.Skip(e.VideoID) {
			continue
		}
		if f.pageErr != nil && len(out.Entries) == f.pageAt {
			out.Errors = append(out.Errors, f.pageErr)
			out.Continuation = "next-page"
			break
		}
		if f.ages != nil && !liveEntry(e) {
			e.PublishDate, e.PublishPrecision = f.ages.of(f.madeAt(e.VideoID), len(out.Entries))
		}
		out.Entries = append(out.Entries, e)
		if opts.MaxItems > 0 && len(out.Entries) >= opts.MaxItems {
			break
		}
	}
	if opts.OnProgress != nil {
		opts.OnProgress(len(out.Entries))
	}
	if !opts.Enrich {
		return out, nil
	}
	// Enrichment mirrors the real client's: the leading MaxEnrich entries that
	// are not live get a lookup, a fetched field left empty keeps the listing's,
	// and a failure lands in Errors under the entry's playlist position.
	asked := 0
	for i := range out.Entries {
		if opts.MaxEnrich > 0 && asked == opts.MaxEnrich {
			break
		}
		if s := out.Entries[i].LiveStatus; s == waxtap.LiveNow || s == waxtap.LiveUpcoming {
			continue
		}
		asked++
		v, err := f.Info(ctx, out.Entries[i].VideoID, waxtap.InfoBasic, opts.EnrichOptions...)
		if opts.OnEnrichProgress != nil {
			opts.OnEnrichProgress(asked, min(len(out.Entries), cmp.Or(opts.MaxEnrich, len(out.Entries))))
		}
		if err != nil {
			out.Errors = append(out.Errors, &waxtap.EnrichError{
				VideoID: out.Entries[i].VideoID,
				Index:   out.Entries[i].Index,
				Err:     err,
			})
			continue
		}
		out.Entries[i].Video = v
		out.Entries[i].Title = cmp.Or(v.Title, out.Entries[i].Title)
		out.Entries[i].Author = cmp.Or(v.Author, out.Entries[i].Author)
		out.Entries[i].Duration = cmp.Or(v.Duration, out.Entries[i].Duration)
		if !v.PublishDate.IsZero() {
			out.Entries[i].PublishDate, out.Entries[i].PublishPrecision = v.PublishDate, waxtap.PrecisionSecond
		}
	}
	return out, nil
}

func (f *fakeTap) Info(_ context.Context, url string, _ waxtap.InfoDepth, opts ...waxtap.ReadOption) (*waxtap.Video, error) {
	id := strings.TrimPrefix(url, "https://www.youtube.com/watch?v=")
	if f.beforeInfo != nil {
		f.beforeInfo(id)
	}
	f.infoCalls = append(f.infoCalls, id)
	f.infoOpts = append(f.infoOpts, len(opts))
	if err, ok := f.infoErrs[id]; ok {
		return nil, err
	}
	if v, ok := f.infos[id]; ok {
		return v, nil
	}
	return &waxtap.Video{ID: id, Title: "video " + id}, nil
}

func (f *fakeTap) Download(_ context.Context, req waxtap.Request) (*waxtap.Result, error) {
	f.downloads++
	f.lastReq = req
	// Warnings reach the event stream as the conditions occur, ahead of any
	// failure. The real client also copies them onto a successful Result (below),
	// and only onto a successful one -- that asymmetry is the thing under test.
	for i := range f.warnings {
		if req.Events != nil {
			req.Events(waxtap.Event{Stage: waxtap.StageWarning, Warning: &f.warnings[i]})
		}
	}
	for _, e := range f.events {
		if req.Events != nil {
			req.Events(e)
		}
	}
	if f.downloadErr != nil {
		return nil, f.downloadErr
	}
	matches, err := filepath.Glob(filepath.Join(f.workDir, "fetch-*"))
	if err != nil || len(matches) != 1 {
		return nil, fmt.Errorf("fake download: expected one staged fetch file in %s, found %d", f.workDir, len(matches))
	}
	path := matches[0]
	if err := os.WriteFile(path, f.payload, 0o644); err != nil {
		return nil, err
	}
	id := strings.TrimPrefix(req.URL, "https://www.youtube.com/watch?v=")
	res := &waxtap.Result{
		VideoID:      id,
		Title:        "video " + id,
		OutputPath:   path,
		OutputFormat: waxtap.Format{Extension: strings.TrimPrefix(filepath.Ext(path), ".")},
		Warnings:     f.warnings,
	}
	// The real client attaches what it read of the video when asked, the
	// page's Music card only where the request has it read the page.
	if req.IncludeMetadata {
		res.Metadata = &waxtap.VideoMetadata{}
		if req.FullMetadata {
			res.Metadata.Music = f.cards[id]
		}
	}
	return res, nil
}

// vid returns a deterministic 11-character video id for entry n.
func vid(n int) string { return fmt.Sprintf("vid%08d", n) }

// webLadder is the thumbnail ladder the WEB client lists for a video with
// no HD render: hqdefault at signed resizes,
// largest first, which i.ytimg.com answers as WebP or AVIF.
func webLadder(id string) []waxtap.Thumbnail {
	signed := "https://i.ytimg.com/vi/" + id + "/hqdefault.jpg?sqp=-oaymwEcCNACELwBSFXyq4qpAw4IARUAAIhCGAFwAcABBg==&rs=AOn4CLD"
	return []waxtap.Thumbnail{
		{URL: signed + "a", Width: 336, Height: 188},
		{URL: signed + "b", Width: 246, Height: 138},
	}
}

// coverOf is the cover WaxDeck keeps of a video with webLadder(id): the
// widescreen JPEG each has, where the ladder's own letterboxes the picture.
func coverOf(id string) string { return "https://i.ytimg.com/vi/" + id + "/mqdefault.jpg" }

// channelFake builds a fake with n uploads, newest first (entry ids vid(n) down
// to vid(1)), each with enrichable metadata.
func channelFake(n int) *fakeTap {
	f := &fakeTap{
		playlist: waxtap.Playlist{ID: "UUexample0123456789abcd", Title: "Example Uploads", Author: "Example"},
		infos:    map[string]*waxtap.Video{},
	}
	for i := n; i >= 1; i-- {
		id := vid(i)
		f.playlist.Entries = append(f.playlist.Entries, waxtap.PlaylistEntry{
			VideoID:  id,
			Title:    "upload " + id,
			Author:   "Example",
			Duration: time.Duration(i) * time.Minute,
			Index:    n - i,
		})
		f.infos[id] = &waxtap.Video{
			ID:          id,
			Title:       "full title " + id,
			Author:      "Example",
			Duration:    time.Duration(i) * time.Minute,
			PublishDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * 24 * time.Hour),
			Description: "description " + id,
			Thumbnails:  webLadder(id),
		}
	}
	return f
}

func testProvider(t *testing.T, f *fakeTap, logs *bytes.Buffer) *Provider {
	t.Helper()
	return testProviderWith(t, f, logs, nil)
}

// testProviderWith is testProvider with a hand on the configuration, for
// the tests that are about what a config switch puts in the spec.
func testProviderWith(t *testing.T, f *fakeTap, logs *bytes.Buffer, mutate func(*Config)) *Provider {
	t.Helper()
	f.workDir = t.TempDir()
	var log *slog.Logger
	if logs != nil {
		log = slog.New(slog.NewTextHandler(logs, nil))
	}
	cfg := Config{WorkDir: f.workDir}
	if mutate != nil {
		mutate(&cfg)
	}
	return newProvider(f, cfg, log, nil)
}

func TestEnumerateFirstSync(t *testing.T) {
	f := channelFake(30)
	p := testProvider(t, f, nil)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "https://www.youtube.com/@example"})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if enum.NotModified {
		t.Fatal("first enumeration reported NotModified")
	}
	if enum.ETag != vid(30) {
		t.Errorf("ETag = %q, want newest id %q", enum.ETag, vid(30))
	}
	if enum.IdentityKey != "youtube:UUexample0123456789abcd" || enum.SourceID != "UUexample0123456789abcd" {
		t.Errorf("identity = %q / %q", enum.IdentityKey, enum.SourceID)
	}
	feed := enum.Feed
	if feed == nil {
		t.Fatal("nil feed")
	}
	if feed.Title != "Example Uploads" || feed.Author != "Example" {
		t.Errorf("feed title/author = %q/%q", feed.Title, feed.Author)
	}
	// The plain JPEG, not the signed resize the WEB ladder lists, which
	// can answer AVIF.
	if want := coverOf(vid(30)); feed.ImageURL != want {
		t.Errorf("feed image = %q, want %q", feed.ImageURL, want)
	}
	if len(feed.Episodes) != 30 {
		t.Fatalf("episodes = %d, want 30", len(feed.Episodes))
	}
	newest := feed.Episodes[0]
	if newest.GUID != vid(30) {
		t.Errorf("newest GUID = %q", newest.GUID)
	}
	if want := "https://www.youtube.com/watch?v=" + vid(30); newest.EnclosureURL != want {
		t.Errorf("enclosure = %q, want %q", newest.EnclosureURL, want)
	}
	if newest.EnclosureType != "audio/mp4" {
		t.Errorf("enclosure type = %q", newest.EnclosureType)
	}
	if newest.Description == "" || newest.PubDateNS == 0 {
		t.Errorf("newest entry not enriched: %+v", newest)
	}
	if want := coverOf(vid(30)); newest.ImageURL != want {
		t.Errorf("newest image = %q, want %q", newest.ImageURL, want)
	}
	if newest.Title != "full title "+vid(30) {
		t.Errorf("newest title = %q, want the enriched title", newest.Title)
	}
	// Enrichment is capped: 25 Info calls, so the 5 oldest stay basic.
	if len(f.infoCalls) != 25 {
		t.Errorf("info calls = %d, want 25", len(f.infoCalls))
	}
	oldest := feed.Episodes[29]
	if oldest.Description != "" || oldest.PubDateNS != 0 {
		t.Errorf("oldest entry unexpectedly enriched: %+v", oldest)
	}
	if oldest.Title != "upload "+vid(1) {
		t.Errorf("oldest title = %q, want the listing title", oldest.Title)
	}
	if oldest.DurationMS != time.Minute.Milliseconds() {
		t.Errorf("oldest duration = %d", oldest.DurationMS)
	}
}

// A list read through a video's link names the list's own address, which
// a book downloaded from it records as its origin.
func TestEnumerateNamesTheListsOwnAddress(t *testing.T) {
	p := testProvider(t, channelFake(2), nil)
	enum, err := p.EnumerateOnce(context.Background(), source.Request{URL: "https://www.youtube.com/watch?v=" + vid(1) + "&list=UUexample0123456789abcd"}, syncsource.EnumerateOptions{})
	if err != nil {
		t.Fatalf("EnumerateOnce: %v", err)
	}
	if want := "https://www.youtube.com/playlist?list=UUexample0123456789abcd"; enum.Feed.Link != want {
		t.Errorf("feed link = %q, want %q", enum.Feed.Link, want)
	}
}

func TestEnumerateNotModified(t *testing.T) {
	f := channelFake(5)
	p := testProvider(t, f, nil)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u", ETag: vid(5)})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if !enum.NotModified {
		t.Fatal("want NotModified when the newest id matches the cursor")
	}
	if enum.ETag != vid(5) {
		t.Errorf("ETag = %q, want the cursor echoed back", enum.ETag)
	}
	if enum.Feed != nil {
		t.Error("NotModified enumeration carries a feed")
	}
	if len(f.infoCalls) != 0 {
		t.Errorf("info calls = %d, want 0", len(f.infoCalls))
	}
}

func TestEnumerateIncremental(t *testing.T) {
	f := channelFake(6)
	p := testProvider(t, f, nil)

	// The cursor sits at vid(5): exactly one newer upload (vid(6)) exists.
	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u", ETag: vid(5)})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if enum.NotModified {
		t.Fatal("unexpected NotModified with a newer upload present")
	}
	if enum.ETag != vid(6) {
		t.Errorf("ETag = %q, want fresh cursor %q", enum.ETag, vid(6))
	}
	if len(enum.Feed.Episodes) != 1 {
		t.Fatalf("episodes = %d, want exactly the new entry", len(enum.Feed.Episodes))
	}
	ep := enum.Feed.Episodes[0]
	if ep.GUID != vid(6) || ep.Description == "" || ep.PubDateNS == 0 {
		t.Errorf("new entry not enriched: %+v", ep)
	}
	if len(f.infoCalls) != 1 {
		t.Errorf("info calls = %d, want 1", len(f.infoCalls))
	}
}

func TestEnumerateSkipsUnavailableEntry(t *testing.T) {
	f := channelFake(4)
	f.infoErrs = map[string]error{
		vid(3): fmt.Errorf("enrich %s: %w", vid(3), waxtap.ErrMembersOnly),
	}
	var logs bytes.Buffer
	p := testProvider(t, f, &logs)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u"})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if len(enum.Feed.Episodes) != 3 {
		t.Fatalf("episodes = %d, want 3 (members-only entry dropped)", len(enum.Feed.Episodes))
	}
	for _, ep := range enum.Feed.Episodes {
		if ep.GUID == vid(3) {
			t.Error("members-only entry was cataloged")
		}
	}
	if enum.ETag != vid(4) {
		t.Errorf("ETag = %q, want %q", enum.ETag, vid(4))
	}
	if !strings.Contains(logs.String(), "skipping unavailable youtube entry") {
		t.Error("skip was not logged")
	}
}

// deferredErr is what enumeration reports for an entry it never got to
// prove: the throttle shape relabeled ErrTemporarilyUnavailable, which
// is upstream's word for "the budget ran out, come back".
func deferredErr() error {
	return fmt.Errorf("%w: %w", waxtap.ErrTemporarilyUnavailable, &waxerr.PlayabilityError{
		Status: "UNPLAYABLE", Reason: "Video unavailable",
		Sentinel: waxtap.ErrVideoUnavailable,
	})
}

// deadErr is what a removed, private, or nonexistent video answers:
// ErrVideoUnavailable under status ERROR.
func deadErr() error {
	return &waxerr.PlayabilityError{
		Status: "ERROR", Reason: "Video unavailable",
		Sentinel: waxtap.ErrVideoUnavailable,
	}
}

// provenUnplayableErr is the throttle's own shape arriving unrelabeled:
// enumeration retired the identity that refused it and a fresh one
// refused it again, so it is a verdict about the video.
func provenUnplayableErr() error {
	return &waxerr.PlayabilityError{
		Status: "UNPLAYABLE", Reason: "Video unavailable",
		Sentinel: waxtap.ErrVideoUnavailable,
	}
}

// TestEnumerateAsksEnumerationToEnrich pins where the per-entry budget
// is spent. It has to be inside enumeration: that is the only place the
// metadata throttle is escaped, because escaping it means retiring the
// identity the refusals came from and asking again.
func TestEnumerateAsksEnumerationToEnrich(t *testing.T) {
	f := channelFake(3)
	p := testProvider(t, f, nil)

	if _, err := p.Enumerate(context.Background(), source.Request{URL: "u"}); err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if !f.lastEnum.Enrich {
		t.Error("enumeration was asked without Enrich")
	}
	if f.lastEnum.MaxEnrich != enrichLimit {
		t.Errorf("MaxEnrich = %d, want the budget %d", f.lastEnum.MaxEnrich, enrichLimit)
	}
	if len(f.lastEnum.EnrichOptions) != 1 {
		t.Errorf("EnrichOptions = %d, want the full-metadata pass", len(f.lastEnum.EnrichOptions))
	}
}

func TestEnumerateKeepsDeferredEntriesBare(t *testing.T) {
	f := channelFake(4)
	// Entries are newest first, so vid(4) leads; the second entry is the
	// one enumeration ran out of budget on.
	f.infoErrs = map[string]error{vid(3): deferredErr()}
	var logs bytes.Buffer
	p := testProvider(t, f, &logs)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u"})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	// Every entry survives: a deferral is about the identity asking, not
	// about the videos. This is the regression - the same sentinel under
	// a different status once dropped a third of a catalogue.
	if len(enum.Feed.Episodes) != 4 {
		t.Fatalf("episodes = %d, want all 4 kept", len(enum.Feed.Episodes))
	}
	// The deferred entry keeps the listing's own title rather than the
	// enriched one, which is exactly what "unenriched" means.
	byID := map[string]string{}
	for _, ep := range enum.Feed.Episodes {
		byID[ep.GUID] = ep.Title
	}
	if got := byID[vid(4)]; got != "full title "+vid(4) {
		t.Errorf("first entry title = %q, want the enriched one", got)
	}
	if got := byID[vid(3)]; got != "upload "+vid(3) {
		t.Errorf("deferred entry title = %q, want the listing's", got)
	}
	// The entries after it are enriched all the same: enumeration spent
	// the budget on them under a rotated identity, so there is nothing
	// left for this pass to save by stopping.
	if got := byID[vid(2)]; got != "full title "+vid(2) {
		t.Errorf("entry after the deferral = %q, want it enriched", got)
	}
	if !strings.Contains(logs.String(), "youtube metadata deferred") {
		t.Error("the deferral was not logged")
	}
	if strings.Contains(logs.String(), "skipping unavailable youtube entry") {
		t.Error("a deferred entry was reported as unavailable")
	}
	// The cursor does not move past entries this pass could not enrich.
	// Advancing it would make the gap permanent: the next run's Stop
	// lists nothing at or below the cursor, so those episodes would keep
	// the listing's bare title for the life of the subscription.
	if enum.ETag != "" {
		t.Errorf("ETag = %q on a deferred first sync, want the cursor held", enum.ETag)
	}
}

// TestEnumerateHoldsTheCursorWhenDeferred is the incremental half: a
// later run that defers must leave the stored cursor where it was, so
// the entries it could not enrich are listed again next time.
func TestEnumerateHoldsTheCursorWhenDeferred(t *testing.T) {
	f := channelFake(4)
	f.infoErrs = map[string]error{vid(3): deferredErr()}
	p := testProvider(t, f, nil)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u", ETag: vid(2)})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if enum.ETag != vid(2) {
		t.Errorf("ETag = %q, want the incoming cursor %q held", enum.ETag, vid(2))
	}
}

// TestEnumerateAdvancesTheCursorWhenOnlySkipping is the contrast: a
// dropped entry is genuinely gone, so the cursor moves past it.
func TestEnumerateAdvancesTheCursorWhenOnlySkipping(t *testing.T) {
	f := channelFake(4)
	f.infoErrs = map[string]error{vid(3): deadErr()}
	p := testProvider(t, f, nil)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u"})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if enum.ETag != vid(4) {
		t.Errorf("ETag = %q, want the newest listed id %q", enum.ETag, vid(4))
	}
}

func TestEnumerateStillSkipsAnErrorStatusVideo(t *testing.T) {
	f := channelFake(3)
	f.infoErrs = map[string]error{vid(2): deadErr()}
	var logs bytes.Buffer
	p := testProvider(t, f, &logs)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u"})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if len(enum.Feed.Episodes) != 2 {
		t.Fatalf("episodes = %d, want the removed video dropped", len(enum.Feed.Episodes))
	}
	for _, ep := range enum.Feed.Episodes {
		if ep.GUID == vid(2) {
			t.Error("a status-ERROR video was cataloged")
		}
	}
	// And the pass carries on: a verdict about one video says nothing
	// about the next.
	if len(f.infoCalls) != 3 {
		t.Errorf("Info calls = %v, want every entry probed", f.infoCalls)
	}
	if !strings.Contains(logs.String(), "skipping unavailable youtube entry") {
		t.Error("the skip was not logged")
	}
}

// TestEnumerateDropsAProvenUnplayableEntry is the half of the taxonomy
// that changed when enumeration took the budget over. An UNPLAYABLE
// refusal used to be kept on the chance it was the throttle, because a
// lone lookup could not tell; enumeration can, by retiring the identity
// and asking again, so one that arrives unrelabeled has already been
// re-asked under a fresh identity and is a verdict about the video.
func TestEnumerateDropsAProvenUnplayableEntry(t *testing.T) {
	f := channelFake(3)
	f.infoErrs = map[string]error{vid(2): provenUnplayableErr()}
	p := testProvider(t, f, nil)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u"})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if len(enum.Feed.Episodes) != 2 {
		t.Fatalf("episodes = %d, want the proven-unplayable entry dropped", len(enum.Feed.Episodes))
	}
	if enum.ETag != vid(3) {
		t.Errorf("ETag = %q, want the cursor advanced past a settled verdict", enum.ETag)
	}
}

// TestEnumerateKeepsAWhollyRefusedPass is the address the platform has
// flagged: every identity minted from it is refused the same way, and
// WaxTap's rule that a pass recovering nothing proves the failures real
// reports the whole budget as removed videos. A channel does not lose
// twenty-five episodes in one poll; the pass is kept bare and re-listed.
func TestEnumerateKeepsAWhollyRefusedPass(t *testing.T) {
	f := channelFake(30)
	f.infoErrs = map[string]error{}
	for i := 30; i > 5; i-- {
		f.infoErrs[vid(i)] = provenUnplayableErr()
	}
	var logs bytes.Buffer
	p := testProvider(t, f, &logs)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u"})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if len(enum.Feed.Episodes) != 30 {
		t.Fatalf("episodes = %d, want all 30 kept", len(enum.Feed.Episodes))
	}
	if enum.ETag != "" {
		t.Errorf("ETag = %q, want the cursor held so the pass is re-listed", enum.ETag)
	}
	if !strings.Contains(logs.String(), "every youtube entry the budget reached was refused") {
		t.Error("the refused pass was not logged")
	}
	if strings.Contains(logs.String(), "skipping unavailable youtube entry") {
		t.Error("a refused pass was reported as removals")
	}
}

// TestEnumerateStillDropsAPartlyRefusedPass is the contrast that keeps
// the guard honest: verdicts among successes are verdicts.
func TestEnumerateStillDropsAPartlyRefusedPass(t *testing.T) {
	f := channelFake(30)
	f.infoErrs = map[string]error{vid(30): provenUnplayableErr(), vid(29): provenUnplayableErr()}
	p := testProvider(t, f, nil)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u"})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if len(enum.Feed.Episodes) != 28 {
		t.Fatalf("episodes = %d, want the two verdicts dropped", len(enum.Feed.Episodes))
	}
	if enum.ETag != vid(30) {
		t.Errorf("ETag = %q, want the cursor advanced", enum.ETag)
	}
}

// episodeGUIDs lists a feed's episode ids in order.
func episodeGUIDs(feed *model.Feed) []string {
	var out []string
	for _, ep := range feed.Episodes {
		out = append(out, ep.GUID)
	}
	return out
}

// A live or upcoming broadcast cannot download until it ends, so it is not
// cataloged, and the cursor stays below one at the top of the feed so the
// entry is listed again once it has.
func TestEnumerateDropsLiveAndUpcomingEntries(t *testing.T) {
	f := channelFake(5)
	f.playlist.Entries[0].LiveStatus = waxtap.LiveUpcoming // vid(5), the newest
	f.playlist.Entries[2].LiveStatus = waxtap.LiveNow      // vid(3)
	f.playlist.Entries[3].LiveStatus = waxtap.LiveWasLive  // vid(2), a finished stream
	p := testProvider(t, f, nil)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u"})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if got, want := episodeGUIDs(enum.Feed), []string{vid(4), vid(2), vid(1)}; !slices.Equal(got, want) {
		t.Errorf("episodes = %v, want %v", got, want)
	}
	if enum.ETag != vid(4) {
		t.Errorf("ETag = %q, want the newest entry that is not live, %q", enum.ETag, vid(4))
	}
}

// A premiere at the top of a channel has no video to lend the feed its
// image, so the newest entry that does lends it instead.
func TestEnumerateTakesTheImagePastALiveEntry(t *testing.T) {
	f := channelFake(3)
	f.playlist.Entries[0].LiveStatus = waxtap.LiveUpcoming // vid(3)
	p := testProvider(t, f, nil)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u"})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if want := coverOf(vid(2)); enum.Feed.ImageURL != want {
		t.Errorf("feed image = %q, want %q", enum.Feed.ImageURL, want)
	}
}

// examplePlaylist is channelFake's playlist id, which the held entries
// are keyed by.
const examplePlaylist = "UUexample0123456789abcd"

// pendingProvider is testProvider with the second look wired to a real
// store and a clock the test moves.
func pendingProvider(t *testing.T, f *fakeTap, logs *bytes.Buffer) (*Provider, *db.DB, *time.Time) {
	t.Helper()
	store, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "waxdeck.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	p := testProviderWith(t, f, logs, func(c *Config) { c.Pending = store })
	clock := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return clock }
	return p, store, &clock
}

// heldIDs lists what the second look holds at the test's clock.
func heldIDs(t *testing.T, store *db.DB, clock *time.Time) []string {
	t.Helper()
	ids, err := store.YouTubePending(context.Background(), examplePlaylist, clock.UnixNano())
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// infoCallsFor counts the lookups made for one id.
func infoCallsFor(f *fakeTap, id string) int {
	n := 0
	for _, c := range f.infoCalls {
		if c == id {
			n++
		}
	}
	return n
}

// A premiere below a newer upload no longer holds the cursor, so the
// listing never names it again; it is looked at on later polls and
// cataloged on the first one after it airs, with the cursor left where
// the listing put it.
func TestEnumerateCatalogsAPassedOverPremiereOnceItAirs(t *testing.T) {
	f := channelFake(3)
	f.playlist.Entries[1].LiveStatus = waxtap.LiveUpcoming // vid(2), below vid(3)
	f.infoErrs = map[string]error{vid(2): waxtap.ErrLiveNotStarted}
	p, store, clock := pendingProvider(t, f, nil)
	ctx := context.Background()

	first, err := p.Enumerate(ctx, source.Request{URL: "u"})
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if first.ETag != vid(3) {
		t.Fatalf("ETag = %q, want %q", first.ETag, vid(3))
	}
	if got, want := episodeGUIDs(first.Feed), []string{vid(3), vid(1)}; !slices.Equal(got, want) {
		t.Fatalf("episodes = %v, want %v", got, want)
	}

	still, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(3)})
	if err != nil {
		t.Fatalf("poll while upcoming: %v", err)
	}
	if !still.NotModified {
		t.Errorf("poll while upcoming = %+v, want NotModified", still)
	}
	if n := infoCallsFor(f, vid(2)); n != 1 {
		t.Errorf("lookups for the premiere = %d, want 1", n)
	}

	// The premiere airs: a lookup now answers with the video.
	f.playlist.Entries[1].LiveStatus = waxtap.LiveNone
	delete(f.infoErrs, vid(2))
	aired, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(3)})
	if err != nil {
		t.Fatalf("poll after it aired: %v", err)
	}
	if aired.NotModified || aired.Feed == nil {
		t.Fatalf("poll after it aired = %+v, want a feed", aired)
	}
	if got := episodeGUIDs(aired.Feed); !slices.Equal(got, []string{vid(2)}) {
		t.Fatalf("episodes = %v, want the premiere alone", got)
	}
	ep := aired.Feed.Episodes[0]
	if ep.Title != "full title "+vid(2) || ep.Description == "" || ep.PubDateNS == 0 {
		t.Errorf("premiere not built as an enriched entry: %+v", ep)
	}
	if want := "https://www.youtube.com/watch?v=" + vid(2); ep.EnclosureURL != want {
		t.Errorf("enclosure = %q, want %q", ep.EnclosureURL, want)
	}
	// The listing named nothing, so the feed's own fields are what keep
	// the show row from being blanked.
	if aired.Feed.Title != "Example Uploads" || aired.Feed.Author != "Example" {
		t.Errorf("feed title/author = %q/%q", aired.Feed.Title, aired.Feed.Author)
	}
	if want := coverOf(vid(2)); aired.Feed.ImageURL != want {
		t.Errorf("feed image = %q, want %q", aired.Feed.ImageURL, want)
	}

	// The catalog stores the answer's cursor, which still stops where the
	// listing left it and now confirms the hand-over.
	after, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: aired.ETag})
	if err != nil {
		t.Fatalf("poll after cataloging: %v", err)
	}
	if !after.NotModified {
		t.Errorf("poll after cataloging = %+v, want NotModified", after)
	}
	if n := infoCallsFor(f, vid(2)); n != 2 {
		t.Errorf("lookups for the premiere = %d, want no more after it was cataloged", n)
	}
	if held := heldIDs(t, store, clock); len(held) != 0 {
		t.Errorf("held = %v, want nothing", held)
	}
}

// An aired entry is let go only once the catalog has written it, which
// the next poll's cursor says: one whose sync failed, so the catalog
// still holds the old cursor, is offered again.
func TestEnumerateOffersAnAiredEntryAgainUntilTheCatalogHasIt(t *testing.T) {
	f := channelFake(3)
	f.playlist.Entries[1].LiveStatus = waxtap.LiveUpcoming // vid(2)
	f.infoErrs = map[string]error{vid(2): waxtap.ErrLiveNotStarted}
	p, store, clock := pendingProvider(t, f, nil)
	ctx := context.Background()
	first, err := p.Enumerate(ctx, source.Request{URL: "u"})
	if err != nil {
		t.Fatal(err)
	}
	delete(f.infoErrs, vid(2))
	if _, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: first.ETag}); err != nil {
		t.Fatal(err)
	}

	again, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: first.ETag})
	if err != nil {
		t.Fatal(err)
	}
	if again.Feed == nil || !slices.Equal(episodeGUIDs(again.Feed), []string{vid(2)}) {
		t.Fatalf("poll after the lost answer = %+v, want the premiere offered again", again)
	}
	if held := heldIDs(t, store, clock); !slices.Equal(held, []string{vid(2)}) {
		t.Errorf("held = %v, want the premiere until the catalog has it", held)
	}

	done, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: again.ETag})
	if err != nil {
		t.Fatal(err)
	}
	if !done.NotModified {
		t.Errorf("poll after the stored answer = %+v, want NotModified", done)
	}
	if held := heldIDs(t, store, clock); len(held) != 0 {
		t.Errorf("held = %v, want nothing", held)
	}
}

// A throttled pass holds the cursor, and a hand-over in the same poll
// still rides it: the next poll re-lists the deferred upload and lets
// the premiere the listing cataloged go.
func TestEnumerateHandsOverBesideADeferredPass(t *testing.T) {
	f := channelFake(3)
	f.playlist.Entries[0].LiveStatus = waxtap.LiveUpcoming // vid(3), at the top
	p, store, clock := pendingProvider(t, f, nil)
	ctx := context.Background()
	first, err := p.Enumerate(ctx, source.Request{URL: "u"})
	if err != nil {
		t.Fatal(err)
	}

	// The premiere airs as a newer upload lands whose enrichment is deferred.
	f.playlist.Entries[0].LiveStatus = waxtap.LiveNone
	f.playlist.Entries = append([]waxtap.PlaylistEntry{{VideoID: vid(4), Title: "upload " + vid(4)}}, f.playlist.Entries...)
	f.infoErrs = map[string]error{vid(4): deferredErr()}
	both, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: first.ETag})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := episodeGUIDs(both.Feed), []string{vid(4), vid(3)}; !slices.Equal(got, want) {
		t.Fatalf("episodes = %v, want %v", got, want)
	}

	delete(f.infoErrs, vid(4))
	next, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: both.ETag})
	if err != nil {
		t.Fatal(err)
	}
	if next.Feed == nil || !slices.Equal(episodeGUIDs(next.Feed), []string{vid(4), vid(3)}) {
		t.Fatalf("next poll = %+v, want the held cursor's page listed again", next)
	}
	if held := heldIDs(t, store, clock); len(held) != 0 {
		t.Errorf("held = %v, want the premiere let go", held)
	}
}

// The horizon runs from the last listing that showed an entry live, so
// one passed over late in a long wait still gets all of it.
func TestEnumerateCountsTheHorizonFromTheLastLiveListing(t *testing.T) {
	f := channelFake(3)
	f.playlist.Entries[0].LiveStatus = waxtap.LiveUpcoming // vid(3), at the top
	f.infoErrs = map[string]error{vid(3): waxtap.ErrLiveNotStarted}
	p, _, clock := pendingProvider(t, f, nil)
	ctx := context.Background()
	first, err := p.Enumerate(ctx, source.Request{URL: "u"})
	if err != nil {
		t.Fatal(err)
	}

	// 89 days on it is still listed at the top when an upload passes it.
	*clock = clock.Add(89 * 24 * time.Hour)
	f.playlist.Entries = append([]waxtap.PlaylistEntry{{VideoID: vid(4), Title: "upload " + vid(4)}}, f.playlist.Entries...)
	passed, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: first.ETag})
	if err != nil {
		t.Fatal(err)
	}

	*clock = clock.Add(2 * 24 * time.Hour)
	f.infoCalls = nil
	if _, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: passed.ETag}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.infoCalls, []string{vid(3)}) {
		t.Errorf("lookups two days after it was passed over = %v, want the premiere", f.infoCalls)
	}
}

// A stream that starts and ends between two polls lists as an ordinary
// video, and its lookup can still say live or not started. That is "not
// yet", so the entry is held like a live one rather than dropped while
// the cursor passes it.
func TestEnumerateHoldsAnEntryWhoseLookupFindsItLive(t *testing.T) {
	f := channelFake(3)
	f.infoErrs = map[string]error{vid(3): fmt.Errorf("enrich: %w", waxtap.ErrLiveNotStarted)}
	p, store, clock := pendingProvider(t, f, nil)
	ctx := context.Background()
	first, err := p.Enumerate(ctx, source.Request{URL: "u"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := episodeGUIDs(first.Feed), []string{vid(2), vid(1)}; !slices.Equal(got, want) {
		t.Fatalf("episodes = %v, want %v", got, want)
	}
	if held := heldIDs(t, store, clock); !slices.Equal(held, []string{vid(3)}) {
		t.Fatalf("held = %v, want the stream", held)
	}

	delete(f.infoErrs, vid(3))
	ready, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: first.ETag})
	if err != nil {
		t.Fatal(err)
	}
	if ready.Feed == nil || !slices.Equal(episodeGUIDs(ready.Feed), []string{vid(3)}) {
		t.Errorf("poll once it is ready = %+v, want the stream", ready)
	}
}

// A held stream that ends lists as an ordinary video while its
// recording is still processing, and a lookup then answers in ways that
// are not a verdict. It stays held, and is cataloged once it is ready.
func TestEnumerateKeepsAHeldEntryTheListingCouldNotSettle(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"still live", waxtap.ErrLiveNotStarted},
		{"removed-shaped", deadErr()},
		{"no audio yet", waxtap.ErrNoAudioFormats},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := channelFake(3)
			f.playlist.Entries[0].LiveStatus = waxtap.LiveNow // vid(3), at the top
			p, store, clock := pendingProvider(t, f, nil)
			ctx := context.Background()
			first, err := p.Enumerate(ctx, source.Request{URL: "u"})
			if err != nil {
				t.Fatal(err)
			}

			f.playlist.Entries[0].LiveStatus = waxtap.LiveNone
			f.infoErrs = map[string]error{vid(3): fmt.Errorf("enrich: %w", tc.err)}
			ended, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: first.ETag})
			if err != nil {
				t.Fatal(err)
			}
			if ended.Feed != nil && slices.Contains(episodeGUIDs(ended.Feed), vid(3)) {
				t.Fatalf("episodes = %v, want the stream left out until it is ready", episodeGUIDs(ended.Feed))
			}
			if held := heldIDs(t, store, clock); !slices.Equal(held, []string{vid(3)}) {
				t.Fatalf("held = %v, want the stream kept", held)
			}

			delete(f.infoErrs, vid(3))
			ready, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: ended.ETag})
			if err != nil {
				t.Fatal(err)
			}
			if ready.Feed == nil || !slices.Equal(episodeGUIDs(ready.Feed), []string{vid(3)}) {
				t.Errorf("poll once it is ready = %+v, want the stream", ready)
			}
		})
	}
}

// A settled verdict says the entry will never download here, whoever
// asks, so it is let go whether the listing or a lookup gives it.
func TestEnumerateLetsAHeldEntryGoOnASettledVerdict(t *testing.T) {
	settled := []struct {
		name string
		err  error
	}{
		{"members only", waxtap.ErrMembersOnly},
		{"geo blocked", waxtap.ErrGeoBlocked},
		{"age restricted", waxtap.ErrAgeRestricted},
		{"private", waxtap.ErrVideoRestricted},
	}
	for _, tc := range settled {
		t.Run("lookup, "+tc.name, func(t *testing.T) {
			f := channelFake(3)
			f.playlist.Entries[1].LiveStatus = waxtap.LiveNow // vid(2), below vid(3)
			p, store, clock := pendingProvider(t, f, nil)
			ctx := context.Background()
			first, err := p.Enumerate(ctx, source.Request{URL: "u"})
			if err != nil {
				t.Fatal(err)
			}
			f.infoErrs = map[string]error{vid(2): tc.err}
			if _, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: first.ETag}); err != nil {
				t.Fatal(err)
			}
			if held := heldIDs(t, store, clock); len(held) != 0 {
				t.Errorf("held = %v, want the entry let go", held)
			}
		})
	}
	t.Run("listing, members only", func(t *testing.T) {
		f := channelFake(3)
		f.playlist.Entries[0].LiveStatus = waxtap.LiveNow // vid(3), at the top
		p, store, clock := pendingProvider(t, f, nil)
		ctx := context.Background()
		first, err := p.Enumerate(ctx, source.Request{URL: "u"})
		if err != nil {
			t.Fatal(err)
		}
		f.playlist.Entries[0].LiveStatus = waxtap.LiveNone
		f.infoErrs = map[string]error{vid(3): fmt.Errorf("enrich: %w", waxtap.ErrMembersOnly)}
		if _, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: first.ETag}); err != nil {
			t.Fatal(err)
		}
		if held := heldIDs(t, store, clock); len(held) != 0 {
			t.Errorf("held = %v, want the entry let go", held)
		}
	})
}

// A held entry a full listing reaches past its enrichment budget is
// cataloged bare, which would leave it undated for good; it stays held,
// so the next poll looks it up and fills it in.
func TestEnumerateLooksUpAHeldEntryTheListingLeftBare(t *testing.T) {
	f := channelFake(30)
	p, store, clock := pendingProvider(t, f, nil)
	ctx := context.Background()
	if err := store.RememberYouTubePending(ctx, examplePlaylist, []string{vid(2)}, clock.UnixNano()); err != nil {
		t.Fatal(err)
	}
	full, err := p.Enumerate(ctx, source.Request{URL: "u"})
	if err != nil {
		t.Fatal(err)
	}
	var bare model.FeedEpisode
	for _, ep := range full.Feed.Episodes {
		if ep.GUID == vid(2) {
			bare = ep
		}
	}
	if bare.GUID == "" || bare.PubDateNS != 0 {
		t.Fatalf("held entry in the full listing = %+v, want it cataloged bare", bare)
	}

	next, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: full.ETag})
	if err != nil {
		t.Fatal(err)
	}
	if next.Feed == nil || !slices.Equal(episodeGUIDs(next.Feed), []string{vid(2)}) {
		t.Fatalf("next poll = %+v, want the bare entry again", next)
	}
	if ep := next.Feed.Episodes[0]; ep.PubDateNS == 0 || ep.Title != "full title "+vid(2) {
		t.Errorf("entry after its lookup = %+v, want it dated and titled", ep)
	}
}

// A subscribe or a re-add is an unconditional request, not a poll: it
// leaves the lookups to the polls, which auto-download what they add.
func TestEnumerateLeavesLookupsToThePolls(t *testing.T) {
	f := channelFake(3)
	p, store, clock := pendingProvider(t, f, nil)
	ctx := context.Background()
	if err := store.RememberYouTubePending(ctx, examplePlaylist, []string{"aired000001"}, clock.UnixNano()); err != nil {
		t.Fatal(err)
	}
	sub, err := p.Enumerate(ctx, source.Request{URL: "u"})
	if err != nil {
		t.Fatal(err)
	}
	if n := infoCallsFor(f, "aired000001"); n != 0 {
		t.Errorf("the subscribe looked the held entry up %d times", n)
	}

	poll, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: sub.ETag})
	if err != nil {
		t.Fatal(err)
	}
	if poll.Feed == nil || !slices.Equal(episodeGUIDs(poll.Feed), []string{"aired000001"}) {
		t.Errorf("first poll = %+v, want the held entry", poll)
	}
}

// A listing the throttle deferred says the session is being refused;
// lookups then would only be refused too, and spend what the next
// show's enrichment needs. They wait for a poll that was not.
func TestEnumerateSkipsLookupsAfterAThrottledListing(t *testing.T) {
	f := channelFake(3)
	p, store, clock := pendingProvider(t, f, nil)
	ctx := context.Background()
	if err := store.RememberYouTubePending(ctx, examplePlaylist, []string{"aired000001"}, clock.UnixNano()); err != nil {
		t.Fatal(err)
	}
	f.playlist.Entries = append([]waxtap.PlaylistEntry{{VideoID: vid(4), Title: "upload " + vid(4)}}, f.playlist.Entries...)
	f.infoErrs = map[string]error{vid(4): deferredErr()}
	throttled, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(3)})
	if err != nil {
		t.Fatal(err)
	}
	if n := infoCallsFor(f, "aired000001"); n != 0 {
		t.Errorf("the held entry was looked up %d times after a throttled listing", n)
	}

	delete(f.infoErrs, vid(4))
	next, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: throttled.ETag})
	if err != nil {
		t.Fatal(err)
	}
	if next.Feed == nil || !slices.Equal(episodeGUIDs(next.Feed), []string{vid(4), "aired000001"}) {
		t.Errorf("next poll = %+v, want the upload and the held entry", next)
	}
}

// A lookup that cannot settle the entry leaves it held: still live,
// still upcoming, the throttle's removed-shaped refusal, and even a
// removal, which a recording still being processed can look like.
func TestEnumerateKeepsAnEntryALookupCannotSettle(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"live", waxtap.ErrLiveContent},
		{"upcoming", waxtap.ErrLiveNotStarted},
		{"throttled", provenUnplayableErr()},
		{"removed", deadErr()},
		{"no audio yet", waxtap.ErrNoAudioFormats},
		{"sign-in wall", waxtap.ErrLoginRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := channelFake(3)
			f.playlist.Entries[1].LiveStatus = waxtap.LiveNow // vid(2)
			p, store, clock := pendingProvider(t, f, nil)
			ctx := context.Background()
			if _, err := p.Enumerate(ctx, source.Request{URL: "u"}); err != nil {
				t.Fatal(err)
			}

			f.infoErrs = map[string]error{vid(2): tc.err}
			enum, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(3)})
			if err != nil {
				t.Fatalf("Enumerate = %v, want the refusal absorbed", err)
			}
			if !enum.NotModified {
				t.Errorf("enumeration = %+v, want NotModified", enum)
			}
			if n := infoCallsFor(f, vid(2)); n != 1 {
				t.Errorf("lookups = %d, want 1", n)
			}
			if held := heldIDs(t, store, clock); !slices.Equal(held, []string{vid(2)}) {
				t.Errorf("held = %v, want the entry kept", held)
			}
		})
	}
}

// Premieres are scheduled weeks out, so an entry is looked for over
// months; one first seen more than 90 days ago is let go unasked.
func TestEnumerateForgetsAPassedOverEntryAfterNinetyDays(t *testing.T) {
	f := channelFake(3)
	f.playlist.Entries[1].LiveStatus = waxtap.LiveUpcoming // vid(2)
	f.infoErrs = map[string]error{vid(2): waxtap.ErrLiveNotStarted}
	p, store, clock := pendingProvider(t, f, nil)
	ctx := context.Background()
	if _, err := p.Enumerate(ctx, source.Request{URL: "u"}); err != nil {
		t.Fatal(err)
	}

	*clock = clock.Add(89 * 24 * time.Hour)
	if _, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(3)}); err != nil {
		t.Fatal(err)
	}
	if n := infoCallsFor(f, vid(2)); n != 1 {
		t.Fatalf("lookups at 89 days = %d, want 1", n)
	}

	*clock = clock.Add(2 * 24 * time.Hour)
	if _, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(3)}); err != nil {
		t.Fatal(err)
	}
	if n := infoCallsFor(f, vid(2)); n != 1 {
		t.Errorf("lookups at 91 days = %d, want none after the first", n)
	}
	if held := heldIDs(t, store, clock); len(held) != 0 {
		t.Errorf("held = %v, want the entry forgotten", held)
	}
}

// A poll looks at five held entries at most, the ones looked at longest
// ago, so a handful that never resolve cannot starve the rest.
func TestEnumerateLooksAtFiveHeldEntriesPerPollInTurn(t *testing.T) {
	f := channelFake(1)
	f.infoErrs = map[string]error{}
	var held []string
	for i := 1; i <= 7; i++ {
		id := fmt.Sprintf("held%07d", i)
		held = append(held, id)
		f.infoErrs[id] = waxtap.ErrLiveContent
	}
	p, store, clock := pendingProvider(t, f, nil)
	ctx := context.Background()
	if err := store.RememberYouTubePending(ctx, examplePlaylist, held, clock.UnixNano()); err != nil {
		t.Fatal(err)
	}

	*clock = clock.Add(time.Hour)
	if _, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(1)}); err != nil {
		t.Fatal(err)
	}
	if want := held[:5]; !slices.Equal(f.infoCalls, want) {
		t.Errorf("first poll looked at %v, want %v", f.infoCalls, want)
	}

	f.infoCalls = nil
	*clock = clock.Add(time.Hour)
	if _, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(1)}); err != nil {
		t.Fatal(err)
	}
	if want := []string{held[5], held[6], held[0], held[1], held[2]}; !slices.Equal(f.infoCalls, want) {
		t.Errorf("second poll looked at %v, want %v", f.infoCalls, want)
	}
}

// An entry the listing catalogs with its video rides the same receipt
// as one a lookup found: held until the catalog's next cursor says it
// was written, and not looked up once it has.
func TestEnumerateLetsTheListingTakeAHeldEntry(t *testing.T) {
	f := channelFake(3)
	f.playlist.Entries[0].LiveStatus = waxtap.LiveUpcoming // vid(3), at the top
	p, store, clock := pendingProvider(t, f, nil)
	ctx := context.Background()
	first, err := p.Enumerate(ctx, source.Request{URL: "u"})
	if err != nil {
		t.Fatal(err)
	}
	if held := heldIDs(t, store, clock); !slices.Equal(held, []string{vid(3)}) {
		t.Fatalf("held = %v, want the premiere", held)
	}

	// It airs above the cursor, so the listing names it again.
	f.playlist.Entries[0].LiveStatus = waxtap.LiveNone
	aired, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: first.ETag})
	if err != nil {
		t.Fatal(err)
	}
	if got := episodeGUIDs(aired.Feed); !slices.Equal(got, []string{vid(3)}) {
		t.Fatalf("episodes = %v, want the premiere from the listing", got)
	}
	if held := heldIDs(t, store, clock); !slices.Equal(held, []string{vid(3)}) {
		t.Errorf("held = %v, want the premiere until the catalog has it", held)
	}

	f.infoCalls = nil
	after, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: aired.ETag})
	if err != nil {
		t.Fatal(err)
	}
	if !after.NotModified || len(f.infoCalls) != 0 {
		t.Errorf("next poll = %+v with lookups %v, want NotModified and none", after, f.infoCalls)
	}
	if held := heldIDs(t, store, clock); len(held) != 0 {
		t.Errorf("held = %v, want nothing once the receipt came back", held)
	}
}

// A rate limit is about the address, not the entry, and WaxTap has
// already waited it out once, so the poll stops looking and keeps
// everything it holds.
func TestEnumerateStopsLookingWhenRateLimited(t *testing.T) {
	f := channelFake(1)
	held := []string{"held0000001", "held0000002", "held0000003"}
	f.infoErrs = map[string]error{held[0]: fmt.Errorf("probe: %w", waxtap.ErrRateLimited)}
	p, store, clock := pendingProvider(t, f, nil)
	ctx := context.Background()
	if err := store.RememberYouTubePending(ctx, examplePlaylist, held, clock.UnixNano()); err != nil {
		t.Fatal(err)
	}

	*clock = clock.Add(time.Hour)
	enum, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(1)})
	if err != nil {
		t.Fatalf("Enumerate = %v, want the rate limit absorbed", err)
	}
	if !enum.NotModified {
		t.Errorf("enumeration = %+v, want NotModified", enum)
	}
	if !slices.Equal(f.infoCalls, held[:1]) {
		t.Errorf("lookups = %v, want only %v", f.infoCalls, held[:1])
	}
	if got := heldIDs(t, store, clock); len(got) != 3 {
		t.Errorf("held = %v, want all three kept", got)
	}

	// The refused lookup counts as a look, so the next poll starts past it.
	for _, id := range held {
		f.infoErrs[id] = waxtap.ErrLiveContent
	}
	f.infoCalls = nil
	*clock = clock.Add(time.Hour)
	if _, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(1)}); err != nil {
		t.Fatal(err)
	}
	if want := []string{held[1], held[2], held[0]}; !slices.Equal(f.infoCalls, want) {
		t.Errorf("next poll looked at %v, want %v", f.infoCalls, want)
	}
}

// The lookup asks for what the listing's enrichment asks for, so the
// episode carries its publish date: the show lists, and retention keeps,
// episodes by date, and an undated one sorts last.
func TestEnumerateLooksAHeldEntryUpInFull(t *testing.T) {
	f := channelFake(3)
	f.playlist.Entries[1].LiveStatus = waxtap.LiveUpcoming // vid(2)
	p, _, _ := pendingProvider(t, f, nil)
	ctx := context.Background()
	if _, err := p.Enumerate(ctx, source.Request{URL: "u"}); err != nil {
		t.Fatal(err)
	}
	f.infoCalls, f.infoOpts = nil, nil
	if _, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(3)}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.infoCalls, []string{vid(2)}) {
		t.Fatalf("lookups = %v, want the held entry", f.infoCalls)
	}
	if f.infoOpts[0] != len(f.lastEnum.EnrichOptions) {
		t.Errorf("lookup carried %d read options, want the enrichment's %d", f.infoOpts[0], len(f.lastEnum.EnrichOptions))
	}
}

// Acquiring a channel is a one-shot read: it must not hand a held
// premiere to a download and forget it before the subscription sees
// it, nor hold entries for a listing nobody polls.
func TestEnumerateOnceLeavesTheHeldEntriesAlone(t *testing.T) {
	f := channelFake(3)
	f.playlist.Entries[1].LiveStatus = waxtap.LiveNow // vid(2)
	p, store, clock := pendingProvider(t, f, nil)
	ctx := context.Background()
	if err := store.RememberYouTubePending(ctx, examplePlaylist, []string{"aired000001"}, clock.UnixNano()); err != nil {
		t.Fatal(err)
	}

	once, err := p.EnumerateOnce(ctx, source.Request{URL: "u"}, syncsource.EnumerateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := episodeGUIDs(once.Feed), []string{vid(3), vid(1)}; !slices.Equal(got, want) {
		t.Errorf("episodes = %v, want %v", got, want)
	}
	if n := infoCallsFor(f, "aired000001"); n != 0 {
		t.Errorf("the held entry was looked up %d times", n)
	}
	if held := heldIDs(t, store, clock); !slices.Equal(held, []string{"aired000001"}) {
		t.Errorf("held = %v, want only the subscription's entry", held)
	}

	sub, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(3)})
	if err != nil {
		t.Fatal(err)
	}
	if sub.Feed == nil {
		t.Fatalf("subscription poll = %+v, want a feed", sub)
	}
	if got := episodeGUIDs(sub.Feed); !slices.Equal(got, []string{"aired000001"}) {
		t.Errorf("subscription poll episodes = %v, want the held entry", got)
	}
}

// The second look is best effort: a store that fails is logged, and the
// listing's own episodes still reach the catalog.
func TestEnumerateCatalogsTheListingWhenTheStoreFails(t *testing.T) {
	f := channelFake(3)
	f.playlist.Entries[1].LiveStatus = waxtap.LiveNow // vid(2)
	var logs bytes.Buffer
	p, store, _ := pendingProvider(t, f, &logs)
	store.Close()

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u"})
	if err != nil {
		t.Fatalf("Enumerate = %v, want the store's failure absorbed", err)
	}
	if got, want := episodeGUIDs(enum.Feed), []string{vid(3), vid(1)}; !slices.Equal(got, want) {
		t.Errorf("episodes = %v, want %v", got, want)
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("the store's failure was not logged:\n%s", logs.String())
	}
}

// A sync being torn down stops looking rather than spending lookups
// whose answers nothing will write, whether the cancel lands before the
// second look or between two of its lookups.
func TestEnumerateStopsLookingWhenTheSyncIsCanceled(t *testing.T) {
	held := []string{"aired000001", "aired000002"}
	for _, tc := range []struct {
		name     string
		cancelAt string // the lookup that cancels; "" cancels up front
		want     []string
	}{
		{name: "before the look", want: nil},
		{name: "between lookups", cancelAt: held[0], want: held[:1]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := channelFake(1)
			p, store, clock := pendingProvider(t, f, nil)
			if err := store.RememberYouTubePending(context.Background(), examplePlaylist, held, clock.UnixNano()); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelAt == "" {
				cancel()
			}
			f.beforeInfo = func(id string) {
				if id == tc.cancelAt {
					cancel()
				}
			}

			if _, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(1)}); !errors.Is(err, context.Canceled) {
				t.Errorf("Enumerate = %v, want context.Canceled", err)
			}
			if !slices.Equal(f.infoCalls, tc.want) {
				t.Errorf("lookups = %v, want %v", f.infoCalls, tc.want)
			}
		})
	}
}

// contractViolation names what an answer does that source.Provider's
// Enumerate rules out, which the catalog refuses as a failed sync.
func contractViolation(req source.Request, enum *source.Enumeration) string {
	switch {
	case enum == nil:
		return "a nil enumeration with a nil error"
	case enum.NotModified && enum.Feed != nil:
		return "not-modified with a feed"
	case !enum.NotModified && enum.Feed == nil:
		return "neither a feed nor not-modified"
	case enum.NotModified && req.ETag == "" && req.LastModified == "":
		return "not-modified to a request with no cursor"
	}
	return ""
}

func TestEnumerateAnswersOnlyWhatTheContractAllows(t *testing.T) {
	premieres := func() *fakeTap {
		f := channelFake(2)
		for i := range f.playlist.Entries {
			f.playlist.Entries[i].LiveStatus = waxtap.LiveUpcoming
		}
		return f
	}
	uploads := func(n int) func() *fakeTap { return func() *fakeTap { return channelFake(n) } }
	for _, c := range []struct {
		name string
		fake func() *fakeTap
		etag string
	}{
		{"a first sync", uploads(3), ""},
		{"a first sync of an empty channel", uploads(0), ""},
		{"a first sync of nothing but premieres", premieres, ""},
		{"a receipt with no listing cursor", uploads(0), "@7"},
		{"an unchanged channel", uploads(3), vid(3)},
	} {
		for _, second := range []bool{false, true} {
			var p *Provider
			if second {
				p, _, _ = pendingProvider(t, c.fake(), nil)
			} else {
				p = testProvider(t, c.fake(), nil)
			}
			req := source.Request{URL: "u", ETag: c.etag}
			enum, err := p.Enumerate(context.Background(), req)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if v := contractViolation(req, enum); v != "" {
				t.Errorf("%s (second look %v): %s", c.name, second, v)
			}
		}
	}
}

// A failure reaches the catalog classed as the source's, which is how a
// sync tells it from the catalog's own, cause kept; a canceled one stays so.
func TestAFailedListingIsClassedTheSources(t *testing.T) {
	boom := errors.New("youtube answered 503")
	f := channelFake(2)
	f.enumErr = boom
	p := testProvider(t, f, nil)
	for name, call := range map[string]func(context.Context) error{
		"a poll": func(ctx context.Context) error {
			_, err := p.Enumerate(ctx, source.Request{URL: "u", ETag: vid(1)})
			return err
		},
		"a resolve": func(ctx context.Context) error { _, err := p.Resolve(ctx, source.Request{URL: "u"}); return err },
	} {
		err := call(context.Background())
		if catalogerr.CodeOf(err) != catalogerr.CodeIO || !errors.Is(err, boom) {
			t.Errorf("%s failed with %v (class %q), want the cause classed io", name, err, catalogerr.CodeOf(err))
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		f.enumErr = context.Canceled
		if err := call(ctx); catalogerr.CodeOf(err) != catalogerr.CodeCanceled {
			t.Errorf("%s canceled failed with %v (class %q), want canceled", name, err, catalogerr.CodeOf(err))
		}
		f.enumErr = boom
	}
}

// Only a live entry is new, so the feed is unchanged: the answer is
// NotModified rather than an empty feed written every poll.
func TestEnumerateHoldsTheCursorUnderOnlyLiveEntries(t *testing.T) {
	f := channelFake(4)
	f.playlist.Entries[0].LiveStatus = waxtap.LiveNow // vid(4)
	p := testProvider(t, f, nil)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u", ETag: vid(3)})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if !enum.NotModified || enum.Feed != nil {
		t.Errorf("enumeration = %+v, want NotModified", enum)
	}
	if enum.ETag != vid(3) {
		t.Errorf("ETag = %q, want the incoming cursor %q held", enum.ETag, vid(3))
	}
}

// The wholesale rule counts what WaxTap reports it attempted, not a copy
// of its selection rule: five refusals are the whole pass when only five
// entries were asked about.
func TestEnrichFailuresCountsWhatThePassAttempted(t *testing.T) {
	pl := &waxtap.Playlist{}
	for i := range 10 {
		pl.Entries = append(pl.Entries, waxtap.PlaylistEntry{VideoID: vid(i), Index: i})
	}
	for i := range 5 {
		pl.Errors = append(pl.Errors, &waxtap.EnrichError{VideoID: vid(i), Index: i, Err: provenUnplayableErr()})
	}
	p := testProvider(t, channelFake(1), nil)
	if _, wholesale := p.enrichFailures(pl); !wholesale {
		t.Error("five refusals out of five attempts did not read as a refused pass")
	}
}

// A live entry is not one the budget reached, so it cannot mask a wholly
// refused pass.
func TestEnumerateKeepsAWhollyRefusedPassBesideALiveEntry(t *testing.T) {
	f := channelFake(6)
	f.playlist.Entries[0].LiveStatus = waxtap.LiveNow // vid(6)
	f.infoErrs = map[string]error{}
	for i := 5; i >= 1; i-- {
		f.infoErrs[vid(i)] = provenUnplayableErr()
	}
	p := testProvider(t, f, nil)

	enum, err := p.Enumerate(context.Background(), source.Request{URL: "u"})
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if len(enum.Feed.Episodes) != 5 {
		t.Fatalf("episodes = %v, want the five refused entries kept", episodeGUIDs(enum.Feed))
	}
	if enum.ETag != "" {
		t.Errorf("ETag = %q, want the cursor held", enum.ETag)
	}
}

func TestEnumerateHardInfoErrorFails(t *testing.T) {
	f := channelFake(2)
	f.infoErrs = map[string]error{
		vid(2): fmt.Errorf("enrich %s: %w", vid(2), waxtap.ErrRateLimited),
	}
	p := testProvider(t, f, nil)

	if _, err := p.Enumerate(context.Background(), source.Request{URL: "u"}); err == nil {
		t.Fatal("want a hard enrichment error to fail the sync")
	}
}

func TestResolve(t *testing.T) {
	f := channelFake(3)
	p := testProvider(t, f, nil)

	res, err := p.Resolve(context.Background(), source.Request{URL: "https://www.youtube.com/@example"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.IdentityKey != "youtube:UUexample0123456789abcd" || res.SourceID != "UUexample0123456789abcd" {
		t.Errorf("identity = %q / %q", res.IdentityKey, res.SourceID)
	}
	if res.SourceType != model.SourceYouTube {
		t.Errorf("source type = %q", res.SourceType)
	}
	if res.Title != "Example Uploads" {
		t.Errorf("title = %q", res.Title)
	}
	if len(f.infoCalls) != 0 {
		t.Errorf("Resolve made %d info calls, want 0", len(f.infoCalls))
	}
}

// audioFormats is a candidate list whose best-audio row is an m4a AAC stream.
func audioFormats() []waxtap.Format {
	return []waxtap.Format{{
		Itag:     140,
		MIMEType: `audio/mp4; codecs="mp4a.40.2"`,
		Codec:    "mp4a.40.2", Extension: "m4a",
		Bitrate: 128000, Channels: 2,
		AudioQuality: waxtap.QualityMedium,
	}}
}

// opusFormats is a candidate list whose best-audio row is YouTube's highest
// quality Opus stream, which the platform delivers in a WebM container.
func opusFormats() []waxtap.Format {
	return []waxtap.Format{{
		Itag:     251,
		MIMEType: `audio/webm; codecs="opus"`,
		Codec:    "opus", Extension: "webm",
		Bitrate: 160000, Channels: 2,
		AudioQuality: waxtap.QualityHigh,
	}}
}

// TestContainerExtForCodec locks the codec-to-container mapping: YouTube's best
// audio (Opus in WebM) must stage as .opus, never .webm, so the catalog imports
// it and cover art can be embedded.
func TestContainerExtForCodec(t *testing.T) {
	cases := []struct {
		codec, native, want string
	}{
		{"opus", "webm", "opus"},     // the reported bug: Opus-in-WebM
		{"vorbis", "webm", "ogg"},    // legacy Vorbis-in-WebM
		{"mp4a.40.2", "m4a", "m4a"},  // AAC-LC
		{"mp4a.40.5", "m4a", "m4a"},  // HE-AAC
		{"mp4a.40.34", "m4a", "mp3"}, // MP3 in an MP4 descriptor
		{"mp3", "mp3", "mp3"},
		{"flac", "flac", "flac"},
		{"", "m4a", "m4a"},   // unknown codec, recognized native container
		{"", "webm", "opus"}, // unknown codec, unrecognized native: Ogg-Opus fallback
	}
	for _, c := range cases {
		if got := containerExtForCodec(c.codec, c.native); got != c.want {
			t.Errorf("containerExtForCodec(%q, %q) = %q, want %q", c.codec, c.native, got, c.want)
		}
	}
}

// TestTranscodeFor locks the format-preference mapping: "best"/empty is the
// lossless copy (container from the codec), and each named format transcodes
// into its own recognized, picture-capable container.
func TestTranscodeFor(t *testing.T) {
	best := opusFormats()
	cases := []struct {
		format  string
		wantF   waxtap.TranscodeFormat
		wantExt string
	}{
		{"", waxtap.FormatCopy, "opus"},
		{"best", waxtap.FormatCopy, "opus"},
		{"opus", waxtap.FormatOpus, "opus"},
		{"mp3", waxtap.FormatMP3, "mp3"},
		{"m4a", waxtap.FormatAAC, "m4a"},
		{"flac", waxtap.FormatFLAC, "flac"},
		{"weird", waxtap.FormatCopy, "opus"}, // unknown falls back to best
	}
	for _, c := range cases {
		spec, ext := transcodeFor(c.format, best)
		if spec.Format != c.wantF || ext != c.wantExt {
			t.Errorf("transcodeFor(%q) = (%v, %q), want (%v, %q)", c.format, spec.Format, ext, c.wantF, c.wantExt)
		}
	}
}

// TestFetchWithTranscodesToRequestedContainer checks a named format delivers
// its own container through the acquisition capability path.
func TestFetchWithTranscodesToRequestedContainer(t *testing.T) {
	f := channelFake(1)
	f.infos[vid(1)].Formats = opusFormats()
	f.payload = []byte("stand-in for transcoded mp3 bytes")
	p := testProvider(t, f, nil)

	var sink bytes.Buffer
	res, err := p.FetchWith(context.Background(), source.FetchRequest{URL: "https://www.youtube.com/watch?v=" + vid(1)}, &sink, syncsource.FetchOptions{Format: "mp3"})
	if err != nil {
		t.Fatalf("FetchWith: %v", err)
	}
	if res.ContentType != "audio/mpeg" {
		t.Errorf("ContentType = %q, want audio/mpeg", res.ContentType)
	}
}

// TestFetchDeliversOpusInRecognizedContainer is the end-to-end guard for the
// same bug through Fetch: an Opus best-audio row must surface as audio/opus.
func TestFetchDeliversOpusInRecognizedContainer(t *testing.T) {
	f := channelFake(1)
	f.infos[vid(1)].Formats = opusFormats()
	f.payload = []byte("deterministic bytes standing in for an ogg-opus container")
	p := testProvider(t, f, nil)

	var sink bytes.Buffer
	res, err := p.Fetch(context.Background(), source.FetchRequest{URL: "https://www.youtube.com/watch?v=" + vid(1)}, &sink)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if res.ContentType != "audio/opus" {
		t.Errorf("ContentType = %q, want audio/opus (never audio/webm)", res.ContentType)
	}
}

// The cover-art mode rides the thumbnail switch and cannot be set
// without it: a mode with no embed to shape is ErrIncompatibleSpec,
// which would fail every acquisition rather than shape none of them.
func TestFetchCoverArtFollowsEmbedThumbnail(t *testing.T) {
	for _, tc := range []struct {
		name  string
		embed bool
		want  waxtap.CoverArtMode
	}{
		{name: "embedding", embed: true, want: waxtap.CoverArtSquare},
		{name: "not embedding", embed: false, want: waxtap.CoverArtFrame},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := channelFake(1)
			f.infos[vid(1)].Formats = audioFormats()
			f.payload = []byte("deterministic bytes")
			p := testProviderWith(t, f, nil, func(c *Config) { c.EmbedThumbnail = tc.embed })

			var sink bytes.Buffer
			if _, err := p.Fetch(context.Background(),
				source.FetchRequest{URL: "https://www.youtube.com/watch?v=" + vid(1)}, &sink); err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if got := f.lastReq.EmbedThumbnail; got != tc.embed {
				t.Fatalf("EmbedThumbnail = %v, want %v", got, tc.embed)
			}
			if got := f.lastReq.CoverArt; got != tc.want {
				t.Errorf("CoverArt = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFetchStreamsBytesAndCleansUp(t *testing.T) {
	f := channelFake(1)
	f.infos[vid(1)].Formats = audioFormats()
	f.payload = []byte("not a real container, just deterministic bytes")
	var logs bytes.Buffer
	p := testProvider(t, f, &logs)

	var sink bytes.Buffer
	res, err := p.Fetch(context.Background(), source.FetchRequest{URL: "https://www.youtube.com/watch?v=" + vid(1)}, &sink)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !bytes.Equal(sink.Bytes(), f.payload) {
		t.Error("streamed bytes differ from the downloaded payload")
	}
	if res.Bytes != int64(len(f.payload)) {
		t.Errorf("Bytes = %d, want %d", res.Bytes, len(f.payload))
	}
	if res.ContentHash == "" {
		t.Error("empty ContentHash")
	}
	if res.ContentType != "audio/mp4" {
		t.Errorf("ContentType = %q, want audio/mp4", res.ContentType)
	}
	if f.downloads != 1 {
		t.Errorf("downloads = %d, want 1", f.downloads)
	}
	// The staged temp file is always removed.
	left, _ := filepath.Glob(filepath.Join(f.workDir, "fetch-*"))
	if len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}
	// The tag pass is best effort: the unparseable payload is logged, not fatal.
	if !strings.Contains(logs.String(), "source tags skipped") {
		t.Errorf("expected a best-effort provenance log line, got: %s", logs.String())
	}
}

// TestFetchLogsWarningsOnFailedDownload is the reason the provider reads the
// event stream instead of Result.Warnings. WaxTap copies its accumulated warnings
// onto the Result only when the job succeeds, so a failed download returns a nil
// Result and takes them with it -- losing them from exactly the run that needed
// explaining (a Seal sidecar answering 401 warns about the context fallback, then
// fails). The error still propagates untouched.
func TestFetchLogsWarningsOnFailedDownload(t *testing.T) {
	f := channelFake(1)
	f.infos[vid(1)].Formats = audioFormats()
	f.downloadErr = errors.New("player-context sidecar: 401")
	f.warnings = []waxtap.Warning{
		{Code: waxtap.WarnWebContextFallback, Detail: "set or verify --api-key"},
	}
	var logs bytes.Buffer
	p := testProvider(t, f, &logs)

	var sink bytes.Buffer
	_, err := p.Fetch(context.Background(), source.FetchRequest{URL: "https://www.youtube.com/watch?v=" + vid(1)}, &sink)
	if err == nil {
		t.Fatal("Fetch succeeded, want the download error")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("err = %v, want the download error unwrapped through", err)
	}
	for _, want := range []string{`level=WARN msg="youtube download degraded"`, `code=web-context-fallback`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing %q in logs:\n%s", want, logs.String())
		}
	}
}

// TestFetchLogsDownloadWarnings pins the split: WaxTap reports its non-fatal
// conditions rather than failing, so a degraded delivery is indistinguishable
// from a clean one unless the provider surfaces them. A condition WaxTap
// recovered from is informational; one that changed what was delivered warns.
func TestFetchLogsDownloadWarnings(t *testing.T) {
	f := channelFake(1)
	f.infos[vid(1)].Formats = audioFormats()
	f.payload = []byte("deterministic bytes")
	f.warnings = []waxtap.Warning{
		{Code: waxtap.WarnSessionRotated, Detail: "continuing with a new session"},
		{Code: waxtap.WarnProceedUncut, Detail: "sponsorblock unreachable"},
		// A code this build's WaxTap added: the recovered set is a
		// closed list and everything else warns, so a new one describing
		// a worse delivery lands on the right side without being named.
		{Code: waxtap.WarnImplicitLossy, Detail: "opus re-encoded into m4a"},
		{Code: waxtap.WarnInputNote, Detail: "ignored a data stream"},
	}
	var logs bytes.Buffer
	p := testProvider(t, f, &logs)

	var sink bytes.Buffer
	if _, err := p.Fetch(context.Background(), source.FetchRequest{URL: "https://www.youtube.com/watch?v=" + vid(1)}, &sink); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	for _, want := range []string{
		`level=INFO msg="youtube download recovered" url=`,
		`code=session-rotated`,
		`level=WARN msg="youtube download degraded" url=`,
		`code=proceed-uncut`,
		`code=implicit-lossy`,
		`code=input-note`,
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing %q in logs:\n%s", want, logs.String())
		}
	}
	// A remark about a well-formed file is not a degraded delivery.
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, "code=input-note") && !strings.Contains(line, "level=INFO") {
			t.Errorf("input note logged as degraded: %s", line)
		}
	}
}

// underPressure is what WaxTap reads from an Art Track's description.
func underPressure(released bool) *waxtap.Music {
	m := &waxtap.Music{Title: "Under Pressure", Artists: []string{"Queen", "David Bowie"}, Album: "Hot Space",
		Copyright: "\u2117 1982 Queen Productions Ltd", Source: waxtap.MusicFromDescription}
	if released {
		m.ReleaseDate = time.Date(1982, 5, 21, 0, 0, 0, 0, time.UTC)
	}
	return m
}

// cutTitle is a classical Art Track's title, longer than the 100
// characters YouTube keeps of a video's title.
const cutTitle = "Symphony No. 9 in D Minor, Op. 125 \"Choral\": IV. Presto - Allegro assai - Presto (O Freunde, nicht diese T\u00f6ne)"

// The fetch pass rewrites what the source got wrong in one WaxLabel write
// beside the provenance tags, on a real container carrying what WaxTap's
// embed writes (the video title and the channel as ARTIST).
func TestFetchStampsProvenanceOnRealContainer(t *testing.T) {
	type want struct {
		artist []string
		title  string
		album  string // "" means no ALBUM
		date   string // RECORDINGDATE; "" means unchanged from the embed
		noDate bool   // RECORDINGDATE removed
	}
	for _, tc := range []struct {
		name     string
		author   string
		title    string
		stated   *waxtap.Music // what WaxTap read from the description
		card     *waxtap.Music // what the download read off the video's page
		music    bool          // FetchWith{Music: true}; otherwise plain Fetch
		embedOff bool
		want     want
	}{
		{name: "a topic channel loses its suffix", author: "Juvenile - Topic", title: "Back That Azz Up",
			want: want{artist: []string{"Juvenile"}, title: "Back That Azz Up"}},
		{name: "a topic channel loses its suffix on a music fetch", author: "Juvenile - Topic", title: "Back That Azz Up", music: true,
			want: want{artist: []string{"Juvenile"}, title: "Back That Azz Up"}},
		{name: "a channel named Topic is a name", author: "Topic", title: "Song",
			want: want{artist: []string{"Topic"}, title: "Song"}},
		{name: "a suffix only counts at the end", author: "Topic - Band", title: "Song",
			want: want{artist: []string{"Topic - Band"}, title: "Song"}},
		{name: "a music title loses its upload note", author: "Some Channel", title: "Song (Official Video)", music: true,
			want: want{artist: []string{"Some Channel"}, title: "Song"}},
		{name: "a music title keeps a recording note", author: "Some Channel", title: "Song (Live)", music: true,
			want: want{artist: []string{"Some Channel"}, title: "Song (Live)"}},
		{name: "a music title is never split", author: "Some Channel", title: "Nas - How Ya Livin' (Official Video)", music: true,
			want: want{artist: []string{"Some Channel"}, title: "Nas - How Ya Livin'"}},
		{name: "an art track lands its artists, album and date", author: "Queen - Topic", title: "Under Pressure",
			stated: underPressure(true), music: true,
			want: want{artist: []string{"Queen", "David Bowie"}, title: "Under Pressure", album: "Hot Space", date: "1982-05-21"}},
		{name: "an art track whose title YouTube cut lands whole", author: "Wiener Philharmoniker - Topic", title: cutTitle[:100],
			stated: &waxtap.Music{Title: cutTitle, Artists: []string{"Wiener Philharmoniker", "Karl B\u00f6hm"},
				Album: "Beethoven: Symphony No. 9", Source: waxtap.MusicFromDescription}, music: true,
			want: want{artist: []string{"Wiener Philharmoniker", "Karl B\u00f6hm"}, title: cutTitle, album: "Beethoven: Symphony No. 9", noDate: true}},
		{name: "an upload note before an explicit mark goes", author: "Some Channel", title: "Song (Official Audio) (Explicit)", music: true,
			want: want{artist: []string{"Some Channel"}, title: "Song (Explicit)"}},
		{name: "an art track with no release date drops the upload date", author: "Queen - Topic", title: "Under Pressure",
			stated: underPressure(false), music: true,
			want: want{artist: []string{"Queen", "David Bowie"}, title: "Under Pressure", album: "Hot Space", noDate: true}},
		{name: "a clean edit stays a clean edit", author: "Juvenile - Topic", title: "Back That Azz Up (Clean)", music: true,
			want: want{artist: []string{"Juvenile"}, title: "Back That Azz Up (Clean)"}},
		{name: "an 8D render stays an 8D render", author: "Some Channel", title: "Song (8D Audio)", music: true,
			want: want{artist: []string{"Some Channel"}, title: "Song (8D Audio)"}},
		{name: "a teaser stays a teaser", author: "Some Channel", title: "Song (Teaser)", music: true,
			want: want{artist: []string{"Some Channel"}, title: "Song (Teaser)"}},
		{name: "a trailer stays a trailer", author: "Some Channel", title: "Song (Trailer)", music: true,
			want: want{artist: []string{"Some Channel"}, title: "Song (Trailer)"}},
		{name: "a lyrics note goes", author: "Some Channel", title: "Song [Lyrics]", music: true,
			want: want{artist: []string{"Some Channel"}, title: "Song"}},
		{name: "a visualizer note goes", author: "Some Channel", title: "Song (Visualizer)", music: true,
			want: want{artist: []string{"Some Channel"}, title: "Song"}},
		{name: "an audio note goes", author: "Some Channel", title: "Song (Audio)", music: true,
			want: want{artist: []string{"Some Channel"}, title: "Song"}},
		{name: "a Music card's artist stands over the channel's name", author: "Queen Official", title: "Queen - Innuendo (Official Video)", music: true,
			stated: &waxtap.Music{Title: "Innuendo", Artists: []string{"Queen"}, Source: waxtap.MusicFromWatchPage},
			want:   want{artist: []string{"Queen"}, title: "Queen - Innuendo"}},
		// No lookup brings the card: the download reads the page for it.
		{name: "a Music card only the download read stands too", author: "Queen Official", title: "Queen - Innuendo (Official Video)", music: true,
			card: &waxtap.Music{Title: "Innuendo", Artists: []string{"Queen"}, Source: waxtap.MusicFromWatchPage},
			want: want{artist: []string{"Queen"}, title: "Queen - Innuendo"}},
		{name: "a podcast fetch keeps its title and ignores the description", author: "Pod Channel - Topic", title: "Episode 5 (Official Video)",
			stated: underPressure(true),
			want:   want{artist: []string{"Pod Channel"}, title: "Episode 5 (Official Video)"}},
		{name: "without embedded metadata only provenance is written", author: "Juvenile - Topic", title: "Song (Official Video)",
			music: true, embedOff: true,
			want: want{artist: []string{"Juvenile - Topic"}, title: "Song (Official Video)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			media := t.TempDir()
			// What WaxTap's embed leaves in the file: the video title, the
			// channel as ARTIST and the upload date.
			paths, err := fixtures.Generate(media, fixtures.Spec{
				Codec: fixtures.CodecAAC, Container: fixtures.ContainerMP4, Duration: 200 * time.Millisecond,
				Tags: map[string]string{"TITLE": tc.title, "ARTIST": tc.author, "DATE": "2014-08-01"},
			})
			if err != nil {
				t.Fatalf("fixture: %v", err)
			}
			payload, err := os.ReadFile(paths[0])
			if err != nil {
				t.Fatalf("fixture read: %v", err)
			}

			f := channelFake(1)
			v := f.infos[vid(1)]
			v.Formats = audioFormats()
			v.Author, v.Title, v.Music = tc.author, tc.title, tc.stated
			f.payload, f.cards = payload, map[string]*waxtap.Music{vid(1): tc.card}
			p := testProviderWith(t, f, nil, func(c *Config) { c.EmbedMetadata = !tc.embedOff })

			var sink bytes.Buffer
			watch := "https://www.youtube.com/watch?v=" + vid(1)
			var res *source.FetchResult
			if tc.music {
				res, err = p.FetchWith(context.Background(), source.FetchRequest{URL: watch}, &sink, syncsource.FetchOptions{Music: true})
			} else {
				res, err = p.Fetch(context.Background(), source.FetchRequest{URL: watch}, &sink)
			}
			if err != nil {
				t.Fatalf("fetch: %v", err)
			}
			if res.Bytes != int64(sink.Len()) {
				t.Errorf("Bytes = %d, sink has %d", res.Bytes, sink.Len())
			}
			// The page is read for what the embed writes, whichever client
			// delivers, and not where nothing is embedded.
			if got := f.lastReq.FullMetadata; got == tc.embedOff {
				t.Errorf("FullMetadata = %v with the embed off: %v", got, tc.embedOff)
			}
			doc, err := waxlabel.Parse(context.Background(), waxlabel.BytesSource(sink.Bytes()))
			if err != nil {
				t.Fatalf("parsing streamed output: %v", err)
			}
			// Provenance lands beside the clean tags, in every case.
			if got, _ := doc.Get(tag.SourceURL); len(got) != 1 || got[0] != watch {
				t.Errorf("SOURCE_URL = %v, want %q", got, watch)
			}
			if got, _ := doc.Get(tag.SourceID); len(got) != 1 || got[0] != vid(1) {
				t.Errorf("SOURCE_ID = %v, want %q", got, vid(1))
			}
			if got, _ := doc.Get(tag.AcquisitionDate); len(got) != 1 || got[0] == "" {
				t.Errorf("ACQUISITION_DATE = %v, want a value", got)
			}
			if got, _ := doc.Get(tag.Artist); !slices.Equal(got, tc.want.artist) {
				t.Errorf("ARTIST = %q, want %q", got, tc.want.artist)
			}
			if got, _ := doc.Get(tag.Title); len(got) != 1 || got[0] != tc.want.title {
				t.Errorf("TITLE = %q, want %q", got, tc.want.title)
			}
			gotAlbum, _ := doc.Get(tag.Album)
			if tc.want.album == "" && len(gotAlbum) != 0 || tc.want.album != "" && !slices.Equal(gotAlbum, []string{tc.want.album}) {
				t.Errorf("ALBUM = %q, want %q", gotAlbum, tc.want.album)
			}
			wantDate := cmp.Or(tc.want.date, "2014-08-01")
			if got, _ := doc.Get(tag.RecordingDate); tc.want.noDate && len(got) != 0 ||
				!tc.want.noDate && (len(got) != 1 || got[0] != wantDate) {
				t.Errorf("RECORDINGDATE = %q, want %q (removed: %v)", got, wantDate, tc.want.noDate)
			}
		})
	}
}

func TestFetchEnforcesMaxBytes(t *testing.T) {
	f := channelFake(1)
	f.infos[vid(1)].Formats = audioFormats()
	f.payload = bytes.Repeat([]byte("x"), 64)
	p := testProvider(t, f, nil)

	var sink bytes.Buffer
	_, err := p.Fetch(context.Background(), source.FetchRequest{
		URL: "https://www.youtube.com/watch?v=" + vid(1), MaxBytes: 16,
	}, &sink)
	if err == nil {
		t.Fatal("want an over-size error")
	}
	if !strings.Contains(err.Error(), "exceeds 16-byte limit") {
		t.Errorf("error = %v, want the byte-limit refusal", err)
	}
	if sink.Len() != 0 {
		t.Errorf("sink received %d bytes despite the refusal", sink.Len())
	}
	left, _ := filepath.Glob(filepath.Join(f.workDir, "fetch-*"))
	if len(left) != 0 {
		t.Errorf("temp files left behind: %v", left)
	}
}

// TestWaxBinIntegration wires the provider into a real WaxBin library:
// subscribing a channel creates a youtube show whose episodes match the fake
// uploads, and downloading an episode pulls bytes through Fetch and flips it to
// downloaded.
func TestWaxBinIntegration(t *testing.T) {
	ctx := context.Background()
	f := channelFake(3)
	// Keep the catalog offline: no thumbnails or feed image means WaxBin never
	// tries to fetch artwork over the network.
	for _, v := range f.infos {
		v.Thumbnails = nil
	}
	for id := range f.infos {
		f.infos[id].Formats = audioFormats()
	}
	f.payload = []byte("episode payload bytes for the integration test")
	p := testProvider(t, f, nil)

	dir := t.TempDir()
	lib, err := waxbin.Open(ctx, waxbin.Options{
		DBPath:          filepath.Join(dir, "waxbin.db"),
		Podcasts:        config.PodcastConfig{Dir: filepath.Join(dir, "podcasts")},
		SourceProviders: []source.Provider{p},
	})
	if err != nil {
		t.Fatalf("waxbin.Open: %v", err)
	}
	defer lib.Close()

	pod, err := lib.Podcasts().AddSource(ctx, "https://www.youtube.com/@example", model.SourceYouTube, podcast.AddOptions{})
	if err != nil {
		t.Fatalf("AddSource: %v", err)
	}
	if pod.SourceType != model.SourceYouTube {
		t.Errorf("show source type = %q", pod.SourceType)
	}
	if pod.IdentityKey != "youtube:UUexample0123456789abcd" {
		t.Errorf("show identity = %q", pod.IdentityKey)
	}
	if pod.Title != "Example Uploads" {
		t.Errorf("show title = %q", pod.Title)
	}
	if pod.ETag != vid(3) {
		t.Errorf("stored ETag = %q, want the sync cursor %q", pod.ETag, vid(3))
	}

	eps, err := lib.Podcasts().Episodes(ctx, pod.PID, 0)
	if err != nil {
		t.Fatalf("Episodes: %v", err)
	}
	if len(eps) != 3 {
		t.Fatalf("episodes = %d, want 3", len(eps))
	}
	byGUID := map[string]bool{}
	for _, ep := range eps {
		byGUID[ep.GUID] = true
		if want := "https://www.youtube.com/watch?v=" + ep.GUID; ep.EnclosureURL != want {
			t.Errorf("episode %s enclosure = %q, want %q", ep.GUID, ep.EnclosureURL, want)
		}
	}
	for i := 1; i <= 3; i++ {
		if !byGUID[vid(i)] {
			t.Errorf("missing episode for %s", vid(i))
		}
	}

	// A cursor-honoring re-sync is a no-op: the provider answers NotModified.
	if res, err := lib.Podcasts().Sync(ctx, pod.PID); err != nil {
		t.Fatalf("Sync: %v", err)
	} else if res.EpisodesAdded != 0 || res.EpisodesUpdated != 0 {
		t.Errorf("unchanged channel re-sync touched episodes: %+v", res)
	}

	dl, err := lib.Podcasts().Download(ctx, eps[0].PID)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if dl.Bytes != int64(len(f.payload)) {
		t.Errorf("downloaded %d bytes, want %d", dl.Bytes, len(f.payload))
	}
	got, err := os.ReadFile(dl.Path)
	if err != nil {
		t.Fatalf("reading downloaded file: %v", err)
	}
	if !bytes.Equal(got, f.payload) {
		t.Error("downloaded file differs from the provider payload")
	}
	detail, err := lib.Podcasts().Episode(ctx, eps[0].PID)
	if err != nil {
		t.Fatalf("Episode: %v", err)
	}
	if !detail.Episode.Downloaded {
		t.Error("episode did not flip to downloaded")
	}
}

// TestWaxBinCatalogsAPremiereAfterItAirs is the catalog's half of the
// second look: a feed that carries only the premiere, under a cursor that
// did not move, is written like any other, and the cursor stored with it
// lets the premiere go on the next sync.
func TestWaxBinCatalogsAPremiereAfterItAirs(t *testing.T) {
	ctx := context.Background()
	f := channelFake(3)
	for _, v := range f.infos {
		v.Thumbnails = nil // keeps the catalog off the network
	}
	f.playlist.Entries[1].LiveStatus = waxtap.LiveUpcoming // vid(2)
	f.infoErrs = map[string]error{vid(2): waxtap.ErrLiveNotStarted}
	p, store, clock := pendingProvider(t, f, nil)

	dir := t.TempDir()
	lib, err := waxbin.Open(ctx, waxbin.Options{
		DBPath:          filepath.Join(dir, "waxbin.db"),
		Podcasts:        config.PodcastConfig{Dir: filepath.Join(dir, "podcasts")},
		SourceProviders: []source.Provider{p},
	})
	if err != nil {
		t.Fatalf("waxbin.Open: %v", err)
	}
	defer lib.Close()

	pod, err := lib.Podcasts().AddSource(ctx, "https://www.youtube.com/@example", model.SourceYouTube, podcast.AddOptions{})
	if err != nil {
		t.Fatalf("AddSource: %v", err)
	}
	if res, err := lib.Podcasts().Sync(ctx, pod.PID); err != nil || res.EpisodesAdded != 0 {
		t.Fatalf("sync while upcoming = (%+v, %v), want nothing added", res, err)
	}

	delete(f.infoErrs, vid(2))
	res, err := lib.Podcasts().Sync(ctx, pod.PID)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if res.EpisodesAdded != 1 {
		t.Errorf("episodes added = %d, want the premiere", res.EpisodesAdded)
	}
	eps, err := lib.Podcasts().Episodes(ctx, pod.PID, 0)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for _, ep := range eps {
		titles[ep.GUID] = ep.Title
	}
	if got := titles[vid(2)]; got != "full title "+vid(2) {
		t.Errorf("premiere title = %q, want the enriched one (episodes %v)", got, titles)
	}
	after, err := lib.Podcasts().Get(ctx, pod.PID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Title != "Example Uploads" {
		t.Errorf("show title = %q, want the channel's", after.Title)
	}
	if held := heldIDs(t, store, clock); !slices.Equal(held, []string{vid(2)}) {
		t.Fatalf("held = %v, want the premiere until the catalog's cursor confirms it", held)
	}

	res, err = lib.Podcasts().Sync(ctx, pod.PID)
	if err != nil || res.EpisodesAdded != 0 || res.EpisodesUpdated != 0 {
		t.Errorf("next sync = (%+v, %v), want nothing touched", res, err)
	}
	if held := heldIDs(t, store, clock); len(held) != 0 {
		t.Errorf("held = %v, want nothing once the catalog had it", held)
	}
}

// The link alone decides what it names, as WaxTap's command line reads it:
// a video id makes a video unless the list it also names is asked for. The
// check then asks the source about that one thing, and reads its title.
func TestProbeDecidesTheShapeFromTheLink(t *testing.T) {
	t.Parallel()
	const (
		id   = "dQw4w9WgXcQ"
		list = "PLexample0123456789"
	)
	for _, tc := range []struct {
		link         string
		wantPlaylist bool
		shape        string
	}{
		{"https://www.youtube.com/watch?v=" + id, false, syncsource.ShapeVideo},
		{"https://www.youtube.com/watch?v=" + id + "&list=" + list, false, syncsource.ShapeVideo},
		{"https://www.youtube.com/watch?v=" + id + "&list=" + list, true, syncsource.ShapePlaylist},
		{"https://youtu.be/" + id + "?list=" + list, false, syncsource.ShapeVideo},
		{"https://youtu.be/" + id + "?list=" + list, true, syncsource.ShapePlaylist},
		{"https://www.youtube.com/shorts/" + id, false, syncsource.ShapeVideo},
		{"https://www.youtube.com/watch?v=" + id, true, syncsource.ShapeVideo},
		{"https://www.youtube.com/playlist?list=" + list, false, syncsource.ShapePlaylist},
		{"https://music.youtube.com/playlist?list=" + list, false, syncsource.ShapePlaylist},
		{"https://www.youtube.com/@example", false, syncsource.ShapeChannel},
		{"https://www.youtube.com/@example/videos", true, syncsource.ShapeChannel},
		{"https://www.youtube.com/channel/UCexample0123456789abcde", false, syncsource.ShapeChannel},
	} {
		t.Run(fmt.Sprintf("%s playlist=%v", tc.link, tc.wantPlaylist), func(t *testing.T) {
			t.Parallel()
			f := channelFake(1)
			p := testProvider(t, f, nil)
			got, err := p.Probe(context.Background(), tc.link, tc.wantPlaylist)
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if got.Shape != tc.shape {
				t.Errorf("shape = %q, want %q", got.Shape, tc.shape)
			}
			// A video's id is the one its list's entry goes by.
			want := syncsource.Link{Shape: tc.shape}
			if tc.shape == syncsource.ShapeVideo {
				want.VideoID = id
			}
			if link, err := p.LinkShape(tc.link, tc.wantPlaylist); err != nil || link != want {
				t.Errorf("the link alone names %+v (%v), want %+v", link, err, want)
			}
			if tc.shape == syncsource.ShapeVideo {
				if len(f.infoCalls) != 1 || len(f.enumURLs) != 0 || got.Title == "" {
					t.Errorf("a video asked %d lookups and %d listings, titled %q; want one lookup and its title", len(f.infoCalls), len(f.enumURLs), got.Title)
				}
				return
			}
			if !slices.Equal(f.enumURLs, []string{tc.link}) || f.lastEnum.MaxItems != 1 || len(f.infoCalls) != 0 {
				t.Errorf("a list asked %v (max %d) and %d lookups, want one one-entry listing of the link", f.enumURLs, f.lastEnum.MaxItems, len(f.infoCalls))
			}
			if got.Title != "Example Uploads" {
				t.Errorf("title = %q, want the list's", got.Title)
			}
		})
	}
}

// The check of a list carries the count the source states from its one-entry
// listing, which a video has none of.
func TestProbeReadsTheListsStatedCount(t *testing.T) {
	t.Parallel()
	f := channelFake(1)
	f.playlist.VideoCount = 500
	p := testProvider(t, f, nil)
	list, err := p.Probe(context.Background(), "https://www.youtube.com/playlist?list=PLexample0123456789", false)
	if err != nil || list.Count != 500 {
		t.Errorf("list check = %+v (%v), want the 500 the source states", list, err)
	}
	video, err := p.Probe(context.Background(), "https://www.youtube.com/watch?v=dQw4w9WgXcQ", false)
	if err != nil || video.Count != 0 {
		t.Errorf("video check = %+v (%v), want no count", video, err)
	}
}

// A link that names no video, playlist or channel is refused in WaxDeck's
// words before the source is asked anything; a foreign host's list= is not
// a YouTube playlist.
func TestProbeRefusesALinkItCannotRead(t *testing.T) {
	t.Parallel()
	for _, link := range []string{
		"https://example.com/watch?v=dQw4w9WgXcQ&list=PLexample0123456789",
		"https://example.com/some/page",
		"https://www.youtube.com/feed/history",
		"https://www.youtube.com/watch?v=short",
	} {
		t.Run(link, func(t *testing.T) {
			t.Parallel()
			f := channelFake(1)
			p := testProvider(t, f, nil)
			_, err := p.Probe(context.Background(), link, true)
			var refusal *syncsource.Refusal
			if !errors.As(err, &refusal) || refusal.Reason != syncsource.ReasonUnsupportedURL {
				t.Fatalf("Probe = %v, want an unsupported-url refusal", err)
			}
			if len(f.infoCalls)+len(f.enumURLs) != 0 {
				t.Errorf("the source was asked %d times about a link it cannot read", len(f.infoCalls)+len(f.enumURLs))
			}
		})
	}
}

// A check the source fails still says what the link names, so a caller
// that queues anyway knows the path; the failure keeps WaxTap's cause.
func TestProbeKeepsTheShapeWhenTheSourceFails(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		link  string
		err   error
		shape string
	}{
		"a throttled list":  {"https://www.youtube.com/playlist?list=PLexample0123456789", waxtap.ErrRateLimited, syncsource.ShapePlaylist},
		"a private list":    {"https://www.youtube.com/playlist?list=PLexample0123456789", &waxtap.PlaylistUnavailableError{Kind: waxtap.PlaylistUnavailablePrivate}, syncsource.ShapePlaylist},
		"a Shorts shelf":    {"https://www.youtube.com/playlist?list=UUSH0123456789abcdefghijkl", waxtap.ErrShortsPlaylist, syncsource.ShapePlaylist},
		"a private video":   {"https://www.youtube.com/watch?v=dQw4w9WgXcQ", waxtap.ErrLoginRequired, syncsource.ShapeVideo},
		"a throttled video": {"https://www.youtube.com/watch?v=dQw4w9WgXcQ", waxtap.ErrRateLimited, syncsource.ShapeVideo},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := channelFake(1)
			f.enumErr = tc.err
			f.infoErrs = map[string]error{"dQw4w9WgXcQ": tc.err}
			p := testProvider(t, f, nil)
			got, err := p.Probe(context.Background(), tc.link, false)
			if !errors.Is(err, tc.err) {
				t.Errorf("Probe = %v, want WaxTap's %v under it", err, tc.err)
			}
			if got.Shape != tc.shape {
				t.Errorf("shape = %q, want %q", got.Shape, tc.shape)
			}
		})
	}
}

// A fetch handed a link that is no single video says so in WaxDeck's
// words, not WaxTap's advice to enumerate.
func TestFetchRefusesALinkThatIsNoVideo(t *testing.T) {
	t.Parallel()
	const link = "https://www.youtube.com/playlist?list=PLexample0123456789"
	f := channelFake(1)
	f.infoErrs = map[string]error{link: waxtap.ErrIsPlaylist}
	p := testProvider(t, f, nil)
	_, err := p.Fetch(context.Background(), source.FetchRequest{URL: link}, io.Discard)
	var refusal *syncsource.Refusal
	if !errors.As(err, &refusal) || refusal.Reason != syncsource.ReasonUnsupportedURL {
		t.Fatalf("Fetch = %v, want an unsupported-url refusal", err)
	}
	if strings.Contains(err.Error(), "Enumerate") {
		t.Errorf("Fetch says %q, WaxTap's words", err)
	}
	if f.downloads != 0 {
		t.Errorf("downloaded %d times", f.downloads)
	}
}

// What a download does reaches the fetch's caller in WaxDeck's phases: the
// client chain and the transfer as downloading, with its bytes, and every
// stage after the transfer as processing. A warning is activity in the
// phase at hand, and is still logged.
func TestFetchReportsWhatTheDownloadIsDoing(t *testing.T) {
	f := channelFake(1)
	f.infos[vid(1)].Formats = audioFormats()
	f.payload = []byte("deterministic bytes")
	f.warnings = []waxtap.Warning{{Code: waxtap.WarnProceedUncut, Detail: "sponsorblock unreachable"}}
	f.events = []waxtap.Event{
		{Stage: waxtap.StageExtracting},
		{Stage: waxtap.StageResolving},
		{Stage: waxtap.StageDownloading},
		{Stage: waxtap.StageDownloading, Bytes: 256 << 10, Total: 1 << 20},
		{Stage: waxtap.StageDownloading, Bytes: 1 << 20, Total: 1 << 20},
		{Stage: waxtap.StageStaging},
		{Stage: waxtap.StageProbing},
		{Stage: waxtap.StageCutting},
		{Stage: waxtap.StageTranscoding},
		{Stage: waxtap.StageFinalizing},
		{Stage: waxtap.StageDone},
	}
	var logs bytes.Buffer
	p := testProvider(t, f, &logs)

	var got []syncsource.FetchEvent
	var sink bytes.Buffer
	_, err := p.FetchWith(context.Background(), source.FetchRequest{URL: "https://www.youtube.com/watch?v=" + vid(1)}, &sink,
		syncsource.FetchOptions{OnEvent: func(e syncsource.FetchEvent) { got = append(got, e) }})
	if err != nil {
		t.Fatalf("FetchWith: %v", err)
	}
	dl, pr := syncsource.PhaseDownloading, syncsource.PhaseProcessing
	want := []syncsource.FetchEvent{
		{},
		{Phase: dl}, {Phase: dl}, {Phase: dl},
		{Phase: dl, Bytes: 256 << 10, Total: 1 << 20},
		{Phase: dl, Bytes: 1 << 20, Total: 1 << 20},
		{Phase: pr}, {Phase: pr}, {Phase: pr}, {Phase: pr}, {Phase: pr},
	}
	if !slices.Equal(got, want) {
		t.Errorf("events = %+v\nwant     %+v", got, want)
	}
	if !strings.Contains(logs.String(), "code=proceed-uncut") {
		t.Errorf("the warning was not logged:\n%s", logs.String())
	}
}

// A one-shot listing and a snapshot report their pages and lookups as they
// read them.
func TestAListingReportsItsPagesAndLookups(t *testing.T) {
	type heard struct {
		pages   []int
		lookups [][2]int
	}
	progress := func(h *heard) syncsource.ListProgress {
		return syncsource.ListProgress{
			OnPage:   func(n int) { h.pages = append(h.pages, n) },
			OnLookup: func(done, total int) { h.lookups = append(h.lookups, [2]int{done, total}) },
		}
	}
	f := channelFake(3)
	p := testProvider(t, f, nil)
	var once heard
	if _, err := p.EnumerateOnce(context.Background(), source.Request{URL: "u"}, syncsource.EnumerateOptions{Progress: progress(&once)}); err != nil {
		t.Fatal(err)
	}
	var snap heard
	if _, err := p.PlaylistSnapshot(context.Background(), "u", syncsource.SnapshotOptions{Progress: progress(&snap)}); err != nil {
		t.Fatal(err)
	}
	for name, h := range map[string]heard{"listing": once, "snapshot": snap} {
		if !slices.Equal(h.pages, []int{3}) {
			t.Errorf("%s pages = %v, want [3]", name, h.pages)
		}
		if len(h.lookups) != 3 || h.lookups[2] != [2]int{3, 3} {
			t.Errorf("%s lookups = %v, want three ending at 3 of 3", name, h.lookups)
		}
	}
}

// A one-shot listing that stops at the provider's cap says so; one that
// lists everything does not.
func TestEnumerateOnceSaysWhenItStoppedAtTheCap(t *testing.T) {
	for _, tc := range []struct {
		max int
		cut bool
	}{{max: 2, cut: true}, {max: 5, cut: false}} {
		p := testProviderWith(t, channelFake(3), nil, func(c *Config) { c.MaxItems = tc.max })
		cut := false
		en, err := p.EnumerateOnce(context.Background(), source.Request{URL: "u"},
			syncsource.EnumerateOptions{OnCut: func() { cut = true }})
		if err != nil {
			t.Fatal(err)
		}
		if cut != tc.cut || len(en.Feed.Episodes) != min(tc.max, 3) {
			t.Errorf("cap %d: %d listed, cut %v; want cut %v", tc.max, len(en.Feed.Episodes), cut, tc.cut)
		}
	}
}

// A one-shot listing names each entry it leaves out, in place among those
// it keeps and with what the source would refuse it for.
func TestEnumerateOnceNamesWhatItLeavesOut(t *testing.T) {
	f := channelFake(6)
	f.playlist.Entries[1].LiveStatus = waxtap.LiveNow
	f.playlist.Entries[2].LiveStatus = waxtap.LiveUpcoming
	f.infoErrs = map[string]error{f.playlist.Entries[4].VideoID: waxtap.ErrMembersOnly, f.playlist.Entries[5].VideoID: waxtap.ErrLiveNotStarted}
	p := testProviderWith(t, f, nil, nil)
	var got []syncsource.LeftOut
	en, err := p.EnumerateOnce(context.Background(), source.Request{URL: "u"},
		syncsource.EnumerateOptions{OnLeftOut: func(e syncsource.LeftOut) { got = append(got, e) }})
	if err != nil {
		t.Fatal(err)
	}
	if len(en.Feed.Episodes) != 2 {
		t.Fatalf("%d listed, want the two the source delivers", len(en.Feed.Episodes))
	}
	want := []struct {
		entry, after int
		err          error
	}{{1, 1, waxtap.ErrLiveContent}, {2, 1, waxtap.ErrLiveNotStarted}, {4, 2, waxtap.ErrMembersOnly}, {5, 2, waxtap.ErrLiveNotStarted}}
	if len(got) != len(want) {
		t.Fatalf("left out %+v, want %d entries", got, len(want))
	}
	for i, w := range want {
		e := f.playlist.Entries[w.entry]
		if g := got[i]; g.ID != e.VideoID || g.Title != e.Title || g.After != w.after || !errors.Is(g.Err, w.err) {
			t.Errorf("left out %+v, want %s (%q) after %d for %v", g, e.VideoID, e.Title, w.after, w.err)
		}
	}
}

// A later page that could not be read fails the listing, a poll's, a
// one-shot's and a snapshot's alike, rather than passing the entries
// before it off as the whole list: a poll would move its cursor past
// entries it never saw. A page past the cap is no loss.
func TestAListingWhosePageFailedFails(t *testing.T) {
	stalled := fmt.Errorf("youtube: browse continuation: %w", context.DeadlineExceeded)
	failing := func(at int) *fakeTap {
		f := channelFake(5)
		f.pageErr, f.pageAt = stalled, at
		return f
	}
	p := testProviderWith(t, failing(2), nil, func(c *Config) { c.MaxItems = 4 })
	if _, err := p.Enumerate(context.Background(), source.Request{URL: "u"}); err == nil {
		t.Error("a poll whose second page failed succeeded")
	}
	if _, err := p.EnumerateOnce(context.Background(), source.Request{URL: "u"}, syncsource.EnumerateOptions{}); err == nil {
		t.Error("a one-shot listing whose second page failed succeeded")
	}
	if _, err := snapshotProvider(failing(2), 4).PlaylistSnapshot(context.Background(), "u", syncsource.SnapshotOptions{}); err == nil {
		t.Error("a snapshot whose second page failed succeeded")
	}

	p = testProviderWith(t, failing(3), nil, func(c *Config) { c.MaxItems = 2 })
	cut := false
	en, err := p.EnumerateOnce(context.Background(), source.Request{URL: "u"}, syncsource.EnumerateOptions{OnCut: func() { cut = true }})
	if err != nil || !cut || len(en.Feed.Episodes) != 2 {
		t.Errorf("a listing cut at the cap before its failed page = %v, cut %v; want the cap's 2 entries, cut", err, cut)
	}
}

// A listing of exactly the cap is whole; one entry more is a cut, for an
// acquisition's listing and a sync's snapshot alike, which keep the cap.
func TestAListingOfExactlyTheCapIsNotACut(t *testing.T) {
	for _, tc := range []struct {
		n   int
		cut bool
	}{{n: syncsource.MaxListed, cut: false}, {n: syncsource.MaxListed + 1, cut: true}} {
		p := testProviderWith(t, channelFake(tc.n), nil, nil)
		cut := false
		en, err := p.EnumerateOnce(context.Background(), source.Request{URL: "u"},
			syncsource.EnumerateOptions{OnCut: func() { cut = true }})
		if err != nil {
			t.Fatal(err)
		}
		if cut != tc.cut || len(en.Feed.Episodes) != syncsource.MaxListed {
			t.Errorf("listing of %d: %d listed, cut %v; want %d, cut %v", tc.n, len(en.Feed.Episodes), cut, syncsource.MaxListed, tc.cut)
		}
		snap, err := snapshotProvider(channelFake(tc.n), 0).PlaylistSnapshot(context.Background(), "u", syncsource.SnapshotOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if snap.Truncated != tc.cut || len(snap.Entries) != syncsource.MaxListed {
			t.Errorf("snapshot of %d: %d entries, truncated %v; want %d, truncated %v", tc.n, len(snap.Entries), snap.Truncated, syncsource.MaxListed, tc.cut)
		}
	}
}
