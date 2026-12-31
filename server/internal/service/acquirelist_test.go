package service

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"
	catalogerr "github.com/colespringer/waxbin/waxerr"
	waxtap "github.com/colespringer/waxtap/v3"

	"github.com/colespringer/waxdeck/server/internal/pace"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

const mixLink = "https://tube.example/playlist?list=PLmix"

// mixSource is a playlist of real songs a test changes between runs: what
// it lists, what its fetches refuse and what its listing leaves out.
type mixSource struct {
	stagingSource
	title string
	// count is how many videos the source states for the list.
	count int
	// fails is what the fetch of a video answers, and out why the listing
	// leaves one out; both under mu.
	fails map[string]error
	out   map[string]error
	// snapErr fails the look a bind takes; snaps counts every snapshot,
	// and lists every listing a download asked for.
	snapErr error
	snaps   atomic.Int32
	lists   atomic.Int32
	cover   string
	// identity is the list's own in a snapshot, the mix's when blank.
	identity string
	// before runs first in every fetch.
	before func(ctx context.Context, id string)
	// listed runs once a snapshot is read, before it is answered.
	listed func()
}

func newMix(t *testing.T, ids ...string) *mixSource {
	t.Helper()
	tags := map[string]map[string]string{}
	for _, id := range ids {
		tags[id] = nil
	}
	src := &mixSource{title: "The Mix", fails: map[string]error{}, out: map[string]error{}}
	src.list, src.audio = ids, taggedAudio(t, tags)
	return src
}

func (s *mixSource) set(edit func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	edit()
}

func (s *mixSource) Probe(_ context.Context, rawURL string, wantPlaylist bool) (syncsource.AcquireTarget, error) {
	shape, err := linkShapeOf(rawURL, wantPlaylist)
	return syncsource.AcquireTarget{Shape: shape, Title: s.title, Count: s.count}, err
}

func (s *mixSource) EnumerateOnce(_ context.Context, _ source.Request, opts syncsource.EnumerateOptions) (*source.Enumeration, error) {
	s.lists.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	feed := &model.Feed{Title: s.title, Link: mixLink}
	for _, id := range s.list {
		if why := s.out[id]; why != nil {
			if opts.OnLeftOut != nil {
				opts.OnLeftOut(syncsource.LeftOut{ID: id, Title: id, URL: "https://tube.example/watch?v=" + id, After: len(feed.Episodes), Err: why})
			}
			continue
		}
		feed.Episodes = append(feed.Episodes, model.FeedEpisode{GUID: id, Title: id, EnclosureURL: "https://tube.example/watch?v=" + id})
	}
	return &source.Enumeration{Feed: feed, SourceID: "PLmix"}, nil
}

func (s *mixSource) FetchWith(ctx context.Context, req source.FetchRequest, w io.Writer, _ syncsource.FetchOptions) (*source.FetchResult, error) {
	id := req.URL[strings.LastIndexByte(req.URL, '=')+1:]
	if s.before != nil {
		s.before(ctx, id)
	}
	s.mu.Lock()
	err := s.fails[id]
	s.mu.Unlock()
	if err != nil {
		s.set(func() {
			if s.fetches == nil {
				s.fetches = map[string]int{}
			}
			s.fetches[req.URL]++
		})
		return nil, err
	}
	return s.stagingSource.Fetch(ctx, req, w)
}

func (s *mixSource) PlaylistSnapshot(_ context.Context, _ string, _ syncsource.SnapshotOptions) (*syncsource.PlaylistSnapshot, error) {
	s.snaps.Add(1)
	if s.snapErr != nil {
		return nil, s.snapErr
	}
	s.mu.Lock()
	snap := &syncsource.PlaylistSnapshot{ID: "PLmix", IdentityKey: cmp.Or(s.identity, "youtube:PLmix"), Title: s.title, CoverURL: s.cover, VideoCount: s.count}
	for i, id := range s.list {
		snap.Entries = append(snap.Entries, syncsource.PlaylistSnapshotEntry{ID: id, Index: i, URL: "https://tube.example/watch?v=" + id, Title: id, Unavailable: s.out[id] != nil})
	}
	listed := s.listed
	s.mu.Unlock()
	if listed != nil {
		listed()
	}
	return snap, nil
}

// fetched is how often each video was fetched, by id.
func (s *mixSource) fetched() map[string]int {
	out := map[string]int{}
	for link, n := range s.fetchCounts() {
		out[link[strings.LastIndexByte(link, '=')+1:]] = n
	}
	return out
}

// mixFixture is a server with src as its source and two managed music
// libraries, "lib" where songs go by default and "side" beside it.
func mixFixture(t *testing.T, src source.Provider) (context.Context, *Library, *UserCtx) {
	t.Helper()
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) {
		cfg.SourceProviders = []source.Provider{src}
		cfg.AllowPrivateFeedHosts = true
		cfg.Roots[0].Media = "music"
	}, Root{Name: "side", Path: t.TempDir(), Managed: true})
	uc.UploadEnabled = true
	return ctx, svc, uc
}

func libraryNamed(t *testing.T, ctx context.Context, svc *Library, name string) string {
	t.Helper()
	libs, err := svc.Roots.Libraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range libs {
		if l.Name == name {
			return l.PID
		}
	}
	t.Fatalf("no library %q", name)
	return ""
}

// acquireMix queues the mix's download for uc and runs it once.
func acquireMix(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, mediaType, library string, identify *bool) string {
	t.Helper()
	task, err := svc.Ingest.StartAcquisition(ctx, uc, mixLink, false, mediaType, library, "", identify, nil)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	return task.ID
}

// mixSummary is what a download's summary says it left out.
type mixSummary struct {
	Entries     []string `json:"entries"`
	Imported    *int     `json:"imported"`
	Known       *int     `json:"known"`
	Skipped     []string `json:"skipped"`
	Truncated   bool     `json:"truncated"`
	Limit       int      `json:"limit"`
	PlaylistPID string   `json:"playlistPid"`
}

func summaryOf(t *testing.T, ctx context.Context, svc *Library, id string) (state string, sum mixSummary) {
	t.Helper()
	row := storedTask(t, ctx, svc, id)
	if err := json.Unmarshal([]byte(row.Summary), &sum); err != nil {
		t.Fatal(err)
	}
	return row.State, sum
}

func wantLeftOut(t *testing.T, ctx context.Context, svc *Library, id string, known int, skipped ...string) {
	t.Helper()
	state, sum := summaryOf(t, ctx, svc, id)
	if state != taskStateDone {
		t.Fatalf("task = %s (error %q), want it done", state, storedTask(t, ctx, svc, id).Error)
	}
	got := 0
	if sum.Known != nil {
		got = *sum.Known
	}
	if got != known || (known == 0) != (sum.Known == nil) || !slices.Equal(sum.Skipped, skipped) {
		t.Errorf("summary says %d held (key there: %v) and %v skipped, want %d and %v", got, sum.Known != nil, sum.Skipped, known, skipped)
	}
}

// uploadOf is the newest upload of the video id.
func uploadOf(t *testing.T, ctx context.Context, svc *Library, id string) (upload, entry string) {
	t.Helper()
	if err := svc.db.Reader().QueryRowContext(ctx,
		`SELECT id, review_entry_id FROM uploads WHERE file_name = ? ORDER BY created_at_ns DESC LIMIT 1`, id+".mp3").Scan(&upload, &entry); err != nil {
		t.Fatalf("the upload of %s: %v", id, err)
	}
	return upload, entry
}

// decide takes a decision on the newest download of each video, in order.
func decide(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, action string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		_, entry := uploadOf(t, ctx, svc, id)
		if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, entry, action, "", "", nil); err != nil {
			t.Fatalf("%s %s: %v", action, id, err)
		}
	}
}

// itemOf is the item the map says the one download of a video became.
func itemOf(t *testing.T, ctx context.Context, svc *Library, id string) model.PID {
	t.Helper()
	rows, err := svc.db.PlaylistSourceMapFor(ctx, "youtube", []string{id})
	if err != nil || len(rows[id]) != 1 || rows[id][0].ItemPID == "" {
		t.Fatalf("the map holds no one item for %s (%+v, %v)", id, rows, err)
	}
	return model.PID(rows[id][0].ItemPID)
}

// A task records a lone video under its link, id or none, so one that
// staged it before a restart finds it again, and a listed one under its id.
func TestALoneVideoGoesByItsLinkInItsTask(t *testing.T) {
	t.Parallel()
	const link = "https://tube.example/watch?v=one"
	ctx, svc, _ := mixFixture(t, newMix(t, "one"))
	_, items, _, _, err := svc.Ingest.acquireList(ctx, "", toolTaskParams{URL: link})
	if err != nil || len(items) != 1 || items[0].GUID != "one" || items[0].key() != link {
		t.Errorf("the link lists %+v (%v), want the video one, recorded under the link", items, err)
	}
	if got := (acquireItem{URL: link, GUID: "one"}).key(); got != "one" {
		t.Errorf("a listed video is recorded under %q, want its id", got)
	}
}

func verdict(err error) error { return catalogerr.Wrap(catalogerr.CodeIO, "fetch", err) }

// signInWall is YouTube asking for a sign-in, as WaxTap reports it.
var signInWall = verdict(&waxtap.PlayabilityError{Status: "LOGIN_REQUIRED", Sentinel: waxtap.ErrLoginRequired})

// botCheck is YouTube taking the server's address for a bot, in its own
// words, as WaxTap reports it once every client met it.
var botCheck = verdict(fmt.Errorf("%w (tried web_context, profile:0)",
	&waxtap.PlayabilityError{Status: "LOGIN_REQUIRED", Reason: "Sign in to confirm you\u2019re not a bot", Sentinel: waxtap.ErrLoginRequired}))

// A list leaves out what the caller holds: an item they can see, or a
// download of their own waiting in review. What is in the trash, hidden
// from them, somebody else's to review, discarded by them or gone from the
// catalog is nothing they have, and downloads.
func TestAListLeavesOutWhatTheCallerHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// before brings "two" to its state; the caller then lists all three.
		before func(t *testing.T, ctx context.Context, svc *Library, admin, member *UserCtx)
		member bool
		known  int
	}{
		{"an item they can see", func(t *testing.T, ctx context.Context, svc *Library, admin, _ *UserCtx) {
			decide(t, ctx, svc, admin, "as-is", "two")
		}, false, 1},
		{"their own download in review", func(*testing.T, context.Context, *Library, *UserCtx, *UserCtx) {}, false, 1},
		{"an item in the trash", func(t *testing.T, ctx context.Context, svc *Library, admin, _ *UserCtx) {
			decide(t, ctx, svc, admin, "as-is", "two")
			if _, err := svc.Tools.DeleteItems(ctx, admin, []string{apiPID(PrefixTrack, itemOf(t, ctx, svc, "two"))}, "", false); err != nil {
				t.Fatal(err)
			}
		}, false, 0},
		{"an item gone for good", func(t *testing.T, ctx context.Context, svc *Library, admin, _ *UserCtx) {
			decide(t, ctx, svc, admin, "as-is", "two")
			if _, err := svc.Tools.DeleteItems(ctx, admin, []string{apiPID(PrefixTrack, itemOf(t, ctx, svc, "two"))}, "permanent", false); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE playlist_source_map SET item_pid = '01J0000000000000000000GONE', essence = ''`); err != nil {
				t.Fatal(err)
			}
		}, false, 0},
		{"one they discarded", func(t *testing.T, ctx context.Context, svc *Library, admin, _ *UserCtx) {
			decide(t, ctx, svc, admin, "discard", "two")
		}, false, 0},
		{"an item hidden from them", func(t *testing.T, ctx context.Context, svc *Library, admin, _ *UserCtx) {
			decide(t, ctx, svc, admin, "as-is", "two")
		}, true, 0},
		{"another account's download in review", func(*testing.T, context.Context, *Library, *UserCtx, *UserCtx) {}, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three")
			ctx, svc, admin := mixFixture(t, src)
			_, member := memberAs(t, ctx, svc, AccountCreate{Username: "digger", UploadEnabled: true,
				AccessMode: "granted", LibraryPIDs: []string{libraryNamed(t, ctx, svc, "side")}})
			src.set(func() { src.list = []string{"two"} })
			acquireMix(t, ctx, svc, admin, "music", libraryNamed(t, ctx, svc, "lib"), nil)
			tc.before(t, ctx, svc, admin, member)
			src.set(func() { src.list, src.fetches = []string{"one", "two", "three"}, nil })
			caller := admin
			if tc.member {
				caller = member
			}
			id := acquireMix(t, ctx, svc, caller, "music", "", nil)
			wantLeftOut(t, ctx, svc, id, tc.known)
			want := map[string]int{"one": 1, "two": 1, "three": 1}
			if tc.known > 0 {
				delete(want, "two")
			}
			if got := src.fetched(); !maps.Equal(got, want) {
				t.Errorf("fetched %v, want %v", got, want)
			}
		})
	}
}

// A list held whole is done, says how many it held and opens nothing.
func TestAListHeldWholeIsDoneWithTheCount(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	ctx, svc, uc := mixFixture(t, src)
	acquireMix(t, ctx, svc, uc, "music", "", nil)
	id := acquireMix(t, ctx, svc, uc, "music", "", nil)
	wantLeftOut(t, ctx, svc, id, 2)
	if row := storedTask(t, ctx, svc, id); row.ResultPIDs != "[]" {
		t.Errorf("results = %s, want none", row.ResultPIDs)
	}
	if got, want := src.fetched(), map[string]int{"one": 1, "two": 1}; !maps.Equal(got, want) {
		t.Errorf("fetched %v, want %v", got, want)
	}
}

// A download says how many of its entries are in the library already as it
// ends, which one that declined identification files as it opens them.
func TestADownloadSaysWhatItFiledItself(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		identify bool
		want     int
	}{"declined": {false, 2}, "identified": {true, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := mixFixture(t, newMix(t, "one", "two"))
			_, sum := summaryOf(t, ctx, svc, acquireMix(t, ctx, svc, uc, "music", "", &tc.identify))
			got := 0
			if sum.Imported != nil {
				got = *sum.Imported
			}
			if len(sum.Entries) != 2 || got != tc.want || (tc.want == 0) != (sum.Imported == nil) {
				t.Errorf("summary lists %v with %d filed (key there: %v), want two with %d", sum.Entries, got, sum.Imported != nil, tc.want)
			}
		})
	}
}

// A video the list names twice downloads once and is held once.
func TestAVideoListedTwiceDownloadsOnce(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	src.list = []string{"one", "two", "one"}
	ctx, svc, uc := mixFixture(t, src)
	wantLeftOut(t, ctx, svc, acquireMix(t, ctx, svc, uc, "music", "", nil), 0)
	if got, want := src.fetched(), map[string]int{"one": 1, "two": 1}; !maps.Equal(got, want) {
		t.Errorf("fetched %v, want %v", got, want)
	}
	wantLeftOut(t, ctx, svc, acquireMix(t, ctx, svc, uc, "music", "", nil), 2)
}

// An audiobook's list is one book: every part downloads whatever is held,
// what the listing leaves out is named, and a part it cannot get stops it.
func TestAnAudiobooksListTakesEveryPartAndStopsAtAGap(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three")
	ctx, svc, uc := mixFixture(t, src)
	acquireMix(t, ctx, svc, uc, "audiobook", "", nil)
	src.set(func() {
		src.fetches = nil
		src.fails["three"], src.out["one"] = verdict(waxtap.ErrVideoUnavailable), waxtap.ErrMembersOnly
	})
	id := acquireMix(t, ctx, svc, uc, "audiobook", "", nil)
	row := storedTask(t, ctx, svc, id)
	if row.State != taskStateFailed || row.ErrorParams != `{"reason":"video-unavailable"}` || !strings.Contains(row.Error, "1 of 3 items staged before") {
		t.Errorf("task = %s, %s (error %q), want it stopped at the part it cannot get", row.State, row.ErrorParams, row.Error)
	}
	if _, sum := summaryOf(t, ctx, svc, id); sum.Known != nil || !slices.Equal(sum.Skipped, []string{"one"}) {
		t.Errorf("an audiobook's summary = %+v, want nothing held and the part left out named", sum)
	}
	if got, want := src.fetched(), map[string]int{"two": 1, "three": 1}; !maps.Equal(got, want) {
		t.Errorf("fetched %v, want every part again up to the gap", got)
	}
}

// A part the listing left out over a bot check, which is about the
// server's address, is asked for all the same: the book does not end
// without it, on the run that listed it or on one that goes by that list.
// One left out over a wall that may be its own is passed over and named.
func TestAnAudiobookAsksForAPartABotCheckHeldBackAtTheListing(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three", "four")
	src.out["two"], src.fails["one"], src.out["four"] = botCheck, botCheck, signInWall
	ctx, svc, uc := mixFixture(t, src)
	id := acquireMix(t, ctx, svc, uc, "audiobook", "", nil)
	if row := storedTask(t, ctx, svc, id); row.State != taskStateRunning || row.ErrorParams != `{"reason":"bot-check"}` {
		t.Fatalf("task = %s, %s (error %q), want it waiting out the bot check", row.State, row.ErrorParams, row.Error)
	}
	src.set(func() { src.fails = map[string]error{} })
	drainTaskAt(t, ctx, svc, time.Now().Add(24*time.Hour))
	if row := storedTask(t, ctx, svc, id); row.State != taskStateDone {
		t.Fatalf("task = %s (error %q), want it done", row.State, row.Error)
	}
	if got, want := src.fetched(), map[string]int{"one": 2, "two": 1, "three": 1}; !maps.Equal(got, want) {
		t.Errorf("fetched %v, want every part but the one behind its own wall: %v", got, want)
	}
	wantLeftOut(t, ctx, svc, id, 0, "four")
	if n := src.lists.Load(); n != 1 {
		t.Errorf("the source was asked for its list %d times, want once", n)
	}
}

// A part asked for over a bot check at its lookup that the source then
// refuses is passed over as the listing would have left it out: the rest
// of the book downloads, the part is named, and the book lands with the
// others.
func TestAnAudiobookPassesOverAPartItsLookupWouldHaveLeftOut(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]error{"on a verdict": verdict(waxtap.ErrMembersOnly), "at a wall of its own": signInWall} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three")
			src.out["two"], src.fails["two"] = botCheck, refusal
			ctx, svc, uc := mixFixture(t, src)
			id := acquireMix(t, ctx, svc, uc, "audiobook", "", nil)
			row := storedTask(t, ctx, svc, id)
			entries := taskParamsOf(&row).Entries
			if row.State != taskStateDone || len(entries) != 1 {
				t.Fatalf("task = %s with entries %v (error %q), want it done with the book's one entry", row.State, entries, row.Error)
			}
			wantLeftOut(t, ctx, svc, id, 0, "two")
			if got, want := src.fetched(), map[string]int{"one": 1, "two": 1, "three": 1}; !maps.Equal(got, want) {
				t.Errorf("fetched %v, want each part asked for once: %v", got, want)
			}
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, entries[0], "as-is", "", "", nil); err != nil {
				t.Fatalf("taking the book as it is: %v", err)
			}
			if got := bookRates(t, ctx, svc, landedBook(t, ctx, svc, entries[0]).PID); len(got) != 2 {
				t.Errorf("the book holds files at %v, want its two parts", got)
			}
		})
	}
}

// A video the source will not deliver is skipped and named, in list order
// with those the listing left out, and the rest download.
func TestAListGoesOnPastWhatTheSourceWillNotDeliver(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three", "four", "five")
	src.fails["two"] = verdict(waxtap.ErrVideoUnavailable)
	src.out["one"], src.out["four"] = waxtap.ErrMembersOnly, waxtap.ErrLiveContent
	ctx, svc, uc := mixFixture(t, src)
	id := acquireMix(t, ctx, svc, uc, "music", "", nil)
	wantLeftOut(t, ctx, svc, id, 0, "one", "two", "four")
	if _, sum := summaryOf(t, ctx, svc, id); !slices.Equal(sum.Entries, []string{"three", "five"}) {
		t.Errorf("entries = %v, want the two that download", sum.Entries)
	}
}

// A download that finished without some of its videos tells whoever
// started it which, once however often a start finds its end unfinished.
// One that brought them all tells nobody.
func TestAFinishedDownloadNamesTheVideosItSkipped(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three")
	src.fails["two"] = verdict(waxtap.ErrVideoUnavailable)
	src.out["one"] = waxtap.ErrMembersOnly
	ctx, svc, uc := mixFixture(t, src)
	id := acquireMix(t, ctx, svc, uc, "music", "", nil)
	wantLeftOut(t, ctx, svc, id, 0, "one", "two")
	for pass := 0; pass <= 2; pass++ {
		rows := inboxOf(t, ctx, svc, uc, "download-incomplete")
		if len(rows) != 1 || rows[0].TargetPID != id || !rows[0].ReadAt.IsZero() {
			t.Fatalf("after %d starts: notices %+v, want the one unread, for the download", pass, rows)
		}
		if want := "URL download finished without 2 videos: The Mix"; rows[0].Title != want {
			t.Errorf("title = %q, want %q", rows[0].Title, want)
		}
		if want := "URL download of The Mix finished without 2 videos: one; two"; rows[0].Body != want {
			t.Errorf("body = %q, want %q", rows[0].Body, want)
		}
		unfinishRunEnd(t, ctx, svc, id)
		if err := svc.Tools.finishToolTaskSettles(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if rows := inboxOf(t, ctx, svc, uc, "tool-task-failed"); len(rows) != 0 {
		t.Errorf("failure notices %+v, want none: the download finished", rows)
	}

	src.set(func() { clear(src.fails); clear(src.out) })
	whole := acquireMix(t, ctx, svc, uc, "music", "", nil)
	if state, sum := summaryOf(t, ctx, svc, whole); state != taskStateDone || len(sum.Skipped) != 0 {
		t.Fatalf("the second download = %s, skipped %v; want it whole", state, sum.Skipped)
	}
	if rows := inboxOf(t, ctx, svc, uc, "download-incomplete"); len(rows) != 1 {
		t.Errorf("notices after a whole download %+v, want none added", rows)
	}
}

// A book whose list holds a part the source no longer has comes without
// it, and says so as a music list does.
func TestAnAudiobookSaysWhichPartsItCameWithout(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three")
	src.out["two"] = waxtap.ErrVideoUnavailable
	ctx, svc, uc := mixFixture(t, src)
	id := acquireMix(t, ctx, svc, uc, "audiobook", "", nil)
	wantLeftOut(t, ctx, svc, id, 0, "two")
	rows := inboxOf(t, ctx, svc, uc, "download-incomplete")
	if want := "URL download of The Mix finished without 1 video: two"; len(rows) != 1 || rows[0].Body != want {
		t.Errorf("notices %+v, want one reading %q", rows, want)
	}
}

// A part keeps its place in the book over the runs of a download that one
// was left out of, so the parts of a later run land beside the earlier
// ones, and what the task has is not named as missing by a list read anew.
func TestAnAudiobooksPartsKeepTheirPlacesPastAGap(t *testing.T) {
	t.Parallel()
	for name, anew := range map[string]bool{"by the list it has": false, "by a list read anew": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three", "four")
			src.out["two"] = botCheck
			src.fails["two"], src.fails["four"] = verdict(waxtap.ErrMembersOnly), botCheck
			ctx, svc, uc := mixFixture(t, src)
			id := acquireMix(t, ctx, svc, uc, "audiobook", "", nil)
			if row := storedTask(t, ctx, svc, id); row.State != taskStateRunning {
				t.Fatalf("task = %s (error %q), want it waiting out the bot check", row.State, row.Error)
			}
			src.set(func() { clear(src.fails) })
			if anew {
				// As a restart leaves it.
				src.set(func() { src.out["one"] = waxtap.ErrVideoUnavailable })
				svc.Tools.listAgain(id)
			}
			drainTaskAt(t, ctx, svc, time.Now().Add(24*time.Hour))
			wantLeftOut(t, ctx, svc, id, 0, "two")
			row := storedTask(t, ctx, svc, id)
			entries := taskParamsOf(&row).Entries
			for _, entry := range entries {
				if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, entry, "as-is", "", "", nil); err != nil {
					t.Fatalf("taking the book as it is: %v", err)
				}
			}
			if got := bookRates(t, ctx, svc, landedBook(t, ctx, svc, entries[0]).PID); len(got) != 3 {
				t.Errorf("the book holds files at %v, want its three parts", got)
			}
		})
	}
}

// A list that skipped hundreds of videos names as many as a push message
// carries, and counts the rest.
func TestADownloadsNoticeBoundsTheVideosItNames(t *testing.T) {
	t.Parallel()
	ids := make([]string, 200)
	out := map[string]error{}
	for i := range ids {
		ids[i] = fmt.Sprintf("Skipped video %03d of a very long playlist", i)
		out[ids[i]] = waxtap.ErrMembersOnly
	}
	src := newMix(t, "one")
	src.list, src.out = append(src.list, ids...), out
	ctx, svc, uc := mixFixture(t, src)
	acquireMix(t, ctx, svc, uc, "music", "", nil)
	rows := inboxOf(t, ctx, svc, uc, "download-incomplete")
	if len(rows) != 1 {
		t.Fatalf("notices %+v, want one", rows)
	}
	body := rows[0].Body
	named := strings.Count(body, "Skipped video")
	if len(body) > 1024 || named < 10 || !strings.HasSuffix(body, fmt.Sprintf("; and %d more", 200-named)) || !strings.Contains(body, "without 200 videos") {
		t.Errorf("body of %d bytes names %d: %q; want it within a push message, the rest counted", len(body), named, body)
	}
}

// A sign-in wall that does not say why may be a bot check as well as a
// warning about one video's content, so at the listing it is no verdict:
// the video is asked for. Met by one video among others that download it is
// that video's own, which is skipped.
func TestAListAsksForWhatASignInWallHeldBackAtTheListing(t *testing.T) {
	t.Parallel()
	for name, walled := range map[string]bool{"the lookup's alone": false, "the video's own": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three")
			src.out["two"] = signInWall
			want, skipped := []string{"one", "two", "three"}, []string(nil)
			if walled {
				src.fails["two"] = signInWall
				want, skipped = []string{"one", "three"}, []string{"two"}
			}
			ctx, svc, uc := mixFixture(t, src)
			id, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
			drainOnce(t, ctx, svc)
			wantLeftOut(t, ctx, svc, id, 0, skipped...)
			if got := src.fetched(); !maps.Equal(got, map[string]int{"one": 1, "two": 1, "three": 1}) {
				t.Errorf("fetched %v, want each asked for once", got)
			}
			decide(t, ctx, svc, uc, "as-is", want...)
			fillWoken(t, ctx, svc)
			wantMembers(t, ctx, svc, uc, pid, "with all that came approved", want...)
		})
	}
}

// The only video left to fetch says nothing of whose the wall is: it waits,
// unless its lookup met the wall too.
func TestTheLastVideoLeftWaitsOutASignInWall(t *testing.T) {
	t.Parallel()
	for name, listed := range map[string]bool{"met by the fetch alone": false, "met by its lookup too": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two")
			src.list = []string{"one"}
			ctx, svc, uc := mixFixture(t, src)
			acquireMix(t, ctx, svc, uc, "music", "", nil)
			src.set(func() {
				src.list, src.fails["two"] = []string{"one", "two"}, signInWall
				if listed {
					src.out["two"] = signInWall
				}
			})
			id := acquireMix(t, ctx, svc, uc, "music", "", nil)
			if listed {
				wantLeftOut(t, ctx, svc, id, 1, "two")
				return
			}
			if row := storedTask(t, ctx, svc, id); row.State != taskStateRunning || row.WaitReason != "source-retry" {
				t.Fatalf("task = %s waiting on %q (error %q), want it waiting", row.State, row.WaitReason, row.Error)
			}
			src.set(func() { src.fails = map[string]error{} })
			drainTaskAt(t, ctx, svc, time.Now().Add(24*time.Hour))
			wantLeftOut(t, ctx, svc, id, 1)
		})
	}
}

// Two videos in a row that meet the wall are the address's trouble: the list
// waits, neither given up on, and goes on once it lifts. One that never lifts
// is skipped on the last run.
func TestAListWaitsOutASignInWallTwoInARowMeet(t *testing.T) {
	t.Parallel()
	for name, lifts := range map[string]bool{"it lifts": true, "it stays": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three", "four")
			for _, id := range []string{"two", "three"} {
				src.out[id], src.fails[id] = signInWall, signInWall
			}
			ctx, svc, uc := mixFixture(t, src)
			id := acquireMix(t, ctx, svc, uc, "music", "", nil)
			at := time.Now()
			for wait := 1; wait <= toolSourceWaits; wait++ {
				if row := storedTask(t, ctx, svc, id); row.State != taskStateRunning || row.WaitReason != "source-retry" {
					t.Fatalf("run %d: task = %s waiting on %q (error %q), want it waiting", wait, row.State, row.WaitReason, row.Error)
				}
				if got := src.fetched(); got["one"] != 1 || got["four"] != 0 {
					t.Fatalf("run %d fetched %v, want it stopped at the wall", wait, got)
				}
				if lifts {
					src.set(func() { src.out, src.fails = map[string]error{}, map[string]error{} })
				}
				at = at.Add(24 * time.Hour)
				drainTaskAt(t, ctx, svc, at)
				if lifts {
					wantLeftOut(t, ctx, svc, id, 0)
					break
				}
			}
			if !lifts {
				wantLeftOut(t, ctx, svc, id, 0, "two", "three")
			}
			if got := src.fetched(); got["one"] != 1 || got["four"] != 1 {
				t.Errorf("fetched %v, want the rest of the list once", got)
			}
		})
	}
}

// A bot check is about the server's address, whichever video meets it and
// however many download around it: the list waits at the first, saying so
// and not that a video is private. One that stays fails the list as held
// back, with what staged.
func TestAListWaitsOutABotCheck(t *testing.T) {
	t.Parallel()
	for name, lifts := range map[string]bool{"it lifts": true, "it stays": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three")
			src.fails["two"] = botCheck
			ctx, svc, uc := mixFixture(t, src)
			id := acquireMix(t, ctx, svc, uc, "music", "", nil)
			at := time.Now()
			for wait := 1; wait <= toolSourceWaits; wait++ {
				row := storedTask(t, ctx, svc, id)
				if row.State != taskStateRunning || row.WaitReason != "source-retry" || row.ErrorParams != `{"reason":"bot-check"}` {
					t.Fatalf("run %d: task = %s waiting on %q, %s (error %q), want it waiting out the bot check",
						wait, row.State, row.WaitReason, row.ErrorParams, row.Error)
				}
				if got := src.fetched(); got["one"] != 1 || got["three"] != 0 {
					t.Fatalf("run %d fetched %v, want it stopped at the check", wait, got)
				}
				if lifts {
					src.set(func() { src.fails = map[string]error{} })
				}
				at = at.Add(24 * time.Hour)
				drainTaskAt(t, ctx, svc, at)
				if lifts {
					wantLeftOut(t, ctx, svc, id, 0)
					return
				}
			}
			row := storedTask(t, ctx, svc, id)
			if row.State != taskStateFailed || row.ErrorParams != `{"reason":"bot-check"}` ||
				!strings.Contains(row.Error, "1 of 3 items staged before: "+sourceReasons[reasonBotCheck].sentence) {
				t.Errorf("task = %s, %s (error %q), want it failed as held back, saying what staged", row.State, row.ErrorParams, row.Error)
			}
			if got := src.fetched(); got["three"] != 0 {
				t.Errorf("fetched %v past the check", got)
			}
		})
	}
}

// A download reads its list once: a run that waited on the source goes by
// what the first one listed and looked up, and the end of the download lets
// that go.
func TestALaterRunGoesByTheListTheFirstRead(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three")
	src.out["three"] = waxtap.ErrMembersOnly
	src.fails["two"] = verdict(&url.Error{Op: "Get", URL: "https://rr1.example/videoplayback", Err: tapStall{}})
	ctx, svc, uc := mixFixture(t, src)
	id := acquireMix(t, ctx, svc, uc, "music", "", nil)
	if row := storedTask(t, ctx, svc, id); row.State != taskStateRunning || row.WaitReason != "source-retry" {
		t.Fatalf("task = %s waiting on %q (error %q), want it waiting", row.State, row.WaitReason, row.Error)
	}
	if svc.Tools.keptListing(id) == nil {
		t.Fatal("nothing is kept of the list while its download waits")
	}
	// What the source would say now is not asked.
	src.set(func() { src.fails, src.out = map[string]error{}, map[string]error{} })
	drainTaskAt(t, ctx, svc, time.Now().Add(24*time.Hour))
	wantLeftOut(t, ctx, svc, id, 0, "three")
	if n := src.lists.Load(); n != 1 {
		t.Errorf("the source was asked for its list %d times, want once", n)
	}
	if got := src.fetched(); got["one"] != 1 || got["two"] != 2 || got["three"] != 0 {
		t.Errorf("fetched %v, want only what was left of the first list", got)
	}
	if svc.Tools.keptListing(id) != nil {
		t.Error("the list is still kept after its download ended")
	}
}

// A video past its own time bound is the video's trouble: skipped too.
func TestAListSkipsAVideoThatRunsOutItsBound(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	src.before = func(ctx context.Context, id string) {
		if id == "one" {
			<-ctx.Done()
		}
	}
	src.fails["one"] = context.DeadlineExceeded
	ctx, svc, uc := mixFixture(t, src)
	svc.Ingest.acquireItemBound = 2 * time.Second
	wantLeftOut(t, ctx, svc, acquireMix(t, ctx, svc, uc, "music", "", nil), 0, "one")
}

// What a video waits for its turn under the download limit is no time of its
// own: a long one under a low limit is not cut off at the bound.
func TestAWaitForTheDownloadLimitIsNotTheVideosTime(t *testing.T) {
	t.Parallel()
	pacer := pace.New()
	pacer.SetLimits(pace.Limits{Fetch: 8})
	crawl := pacer.Transport(silence(4<<10), func(*http.Request) bool { return true })
	src := newMix(t, "one", "two")
	src.before = func(ctx context.Context, id string) {
		if id != "one" {
			return
		}
		// 4 KB a second apart, most of three seconds under a bound of half that.
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://audio.example/one", nil)
		resp, err := crawl.RoundTrip(req)
		if err == nil {
			_, err = io.Copy(io.Discard, resp.Body)
		}
		if err != nil {
			t.Errorf("the fetch ended with %v", err)
		}
	}
	ctx, svc, uc := mixFixture(t, src)
	svc.Ingest.acquireItemBound = 1500 * time.Millisecond
	wantLeftOut(t, ctx, svc, acquireMix(t, ctx, svc, uc, "music", "", nil), 0)
}

// silence answers every request with this many bytes.
type silence int

func (n silence) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Request: r, Body: io.NopCloser(bytes.NewReader(make([]byte, n)))}, nil
}

// A video that went private is held all the same by whoever has it.
func TestAVideoTheListingLeavesOutIsHeldByWhoHasIt(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	ctx, svc, uc := mixFixture(t, src)
	acquireMix(t, ctx, svc, uc, "music", "", nil)
	decide(t, ctx, svc, uc, "as-is", "one")
	src.set(func() { src.out["one"], src.out["two"] = waxtap.ErrVideoRestricted, waxtap.ErrVideoRestricted })
	wantLeftOut(t, ctx, svc, acquireMix(t, ctx, svc, uc, "music", "", nil), 2)
}

// Passing trouble stops the list and waits, a skip before it kept: the
// next run asks for that video no more and names it once. The run after the
// last wait skips what still fails.
func TestAListWaitsOutPassingTroubleAndSkipsItOnlyAtTheEnd(t *testing.T) {
	t.Parallel()
	stall := verdict(&url.Error{Op: "Get", URL: "https://rr1.example/videoplayback", Err: tapStall{}})
	src := newMix(t, "one", "two", "three", "four")
	src.fails["one"], src.fails["three"] = verdict(waxtap.ErrVideoUnavailable), stall
	ctx, svc, uc := mixFixture(t, src)
	id := acquireMix(t, ctx, svc, uc, "music", "", nil)
	at := time.Now()
	for wait := 1; wait <= toolSourceWaits; wait++ {
		if row := storedTask(t, ctx, svc, id); row.State != taskStateRunning || row.WaitReason != "source-retry" {
			t.Fatalf("run %d: task = %s waiting on %q (error %q), want it waiting", wait, row.State, row.WaitReason, row.Error)
		}
		if got := src.fetched(); got["four"] != 0 || got["one"] != 1 || got["two"] != 1 {
			t.Fatalf("run %d fetched %v, want the batch stopped at the stall and nothing asked again", wait, got)
		}
		at = at.Add(24 * time.Hour)
		drainTaskAt(t, ctx, svc, at)
	}
	wantLeftOut(t, ctx, svc, id, 0, "one", "three")
	if got := src.fetched(); got["four"] != 1 {
		t.Errorf("fetched %v, want the video behind the stall got on the last run", got)
	}
}

// On that last run two passing failures in a row, a throttle or a bot
// check still stop the list, which fails saying what staged.
func TestALastRunStopsAtTroubleThatIsNotOneVideos(t *testing.T) {
	t.Parallel()
	stall := verdict(&url.Error{Op: "Get", URL: "https://rr1.example/videoplayback", Err: tapStall{}})
	for reason, fails := range map[string]map[string]error{
		reasonTimedOut:    {"two": stall, "three": stall},
		reasonRateLimited: {"two": verdict(waxtap.ErrRateLimited)},
		reasonBotCheck:    {"two": botCheck},
	} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three", "four")
			src.fails = fails
			ctx, svc, uc := mixFixture(t, src)
			id := acquireMix(t, ctx, svc, uc, "music", "", nil)
			at := time.Now()
			for range toolSourceWaits {
				at = at.Add(24 * time.Hour)
				drainTaskAt(t, ctx, svc, at)
			}
			row := storedTask(t, ctx, svc, id)
			if row.State != taskStateFailed || row.ErrorParams != `{"reason":"`+reason+`"}` || !strings.Contains(row.Error, "1 of 4 items staged before") {
				t.Errorf("task = %s, %s (error %q), want it failed for %s", row.State, row.ErrorParams, row.Error, reason)
			}
			if got := src.fetched(); got["four"] != 0 {
				t.Errorf("fetched %v past the trouble", got)
			}
		})
	}
}

// A list none of which the source delivers fails with the last video's
// reason, whether its listing or its fetches said so.
func TestAListNoneOfWhichIsDeliveredFailsWithTheLastReason(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three")
	src.fails["one"], src.fails["two"] = verdict(waxtap.ErrVideoUnavailable), verdict(waxtap.ErrGeoBlocked)
	src.out["three"] = waxtap.ErrMembersOnly
	ctx, svc, uc := mixFixture(t, src)
	id := acquireMix(t, ctx, svc, uc, "music", "", nil)
	row := storedTask(t, ctx, svc, id)
	if row.State != taskStateFailed || row.ErrorCode != "source-refused" || row.ErrorParams != `{"reason":"members-only"}` || row.Error != sourceReasons[reasonMembersOnly].sentence {
		t.Errorf("task = %s, code %q %s (error %q), want it failed as members-only", row.State, row.ErrorCode, row.ErrorParams, row.Error)
	}
	if _, sum := summaryOf(t, ctx, svc, id); !slices.Equal(sum.Skipped, []string{"one", "two", "three"}) {
		t.Errorf("skipped = %v, want all three named", sum.Skipped)
	}
}

// The server's own trouble with a download says nothing of the video, and
// is never taken for the source's, the last run included.
func TestAListNeverSkipsOverTheServersOwnTrouble(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	ctx, svc, uc := mixFixture(t, src)
	if _, err := svc.db.Writer().ExecContext(ctx, `CREATE TRIGGER no_uploads BEFORE INSERT ON uploads BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	task, err := svc.Ingest.StartAcquisition(ctx, uc, mixLink, false, "music", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	onLastRun(t, ctx, svc, task.ID)
	drainOnce(t, ctx, svc)
	if state, sum := summaryOf(t, ctx, svc, task.ID); state != taskStateRunning || sum.Skipped != nil {
		t.Errorf("task = %s, skipped %v, want it waiting to run again with nothing skipped", state, sum.Skipped)
	}
}

// The cap counts the list's first entries, held and left out among them.
func TestTheCapIsOnTheListingAheadOfWhatIsLeftOut(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three", "four")
	src.out["two"] = waxtap.ErrMembersOnly
	ctx, svc, uc := mixFixture(t, src)
	svc.Ingest.acquireItemCap = 3
	id := acquireMix(t, ctx, svc, uc, "music", "", nil)
	wantLeftOut(t, ctx, svc, id, 0, "two")
	if _, sum := summaryOf(t, ctx, svc, id); !sum.Truncated || sum.Limit != 3 || !slices.Equal(sum.Entries, []string{"one", "three"}) {
		t.Errorf("summary = %+v, want the first three entries read, cut at three", sum)
	}
	id = acquireMix(t, ctx, svc, uc, "music", "", nil)
	wantLeftOut(t, ctx, svc, id, 2, "two")
}

func TestASkippedItemsFailure(t *testing.T) {
	t.Parallel()
	item := acquireItem{Title: "Song", GUID: "one", at: 4}
	for name, tc := range map[string]struct {
		err    error
		bound  bool
		reason string
	}{
		"a verdict":               {waxtap.ErrGeoBlocked, false, reasonRegionBlocked},
		"past its bound":          {errors.New("killed"), true, reasonTimedOut},
		"a failure nothing names": {fmt.Errorf("the bridge said something new"), false, ""},
	} {
		s := skippedAs(item, tc.err, tc.bound)
		if s.Key != "one" || s.Title != "Song" || s.At != 4 || s.Reason != tc.reason {
			t.Errorf("%s = %+v, want reason %q", name, s, tc.reason)
		}
		err := s.failure()
		if !permanentToolErr(err) || RefusalParams(err)["reason"] != tc.reason {
			t.Errorf("%s fails as %v (%v), want it final for %q", name, err, RefusalParams(err), tc.reason)
		}
		if tc.reason == "" && !strings.Contains(err.Error(), "something new") {
			t.Errorf("%s fails as %q, want its own words", name, err)
		}
	}
}
