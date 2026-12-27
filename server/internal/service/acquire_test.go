package service

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"
	catalogerr "github.com/colespringer/waxbin/waxerr"
	"github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"
	waxtap "github.com/colespringer/waxtap/v3"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/stubsource"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
	"github.com/colespringer/waxdeck/server/internal/waxtapsource"
)

// The capability is matched by method alone, so a rename on the provider
// would quietly send acquisitions back through the subscription's poll.
var _ onceEnumerator = (*waxtapsource.Provider)(nil)

// So is the check before queuing.
var (
	_ acquireProber = (*waxtapsource.Provider)(nil)
	_ acquireProber = (*stubsource.Provider)(nil)
)

// onceSource answers its subscription listing and its one-shot listing
// with different entries, so a test can tell which one was read.
type onceSource struct{}

func (onceSource) SourceType() model.SourceType { return model.SourceYouTube }

func (onceSource) Resolve(context.Context, source.Request) (*source.Resolved, error) {
	return nil, errors.New("not used")
}

func (onceSource) Enumerate(context.Context, source.Request) (*source.Enumeration, error) {
	return listingOf("subscription poll"), nil
}

func (onceSource) EnumerateOnce(context.Context, source.Request, syncsource.EnumerateOptions) (*source.Enumeration, error) {
	return listingOf("one-shot read"), nil
}

func (onceSource) Fetch(context.Context, source.FetchRequest, io.Writer) (*source.FetchResult, error) {
	return nil, errors.New("not used")
}

func (onceSource) LinkShape(rawURL string, wantPlaylist bool) (syncsource.Link, error) {
	return linkOf(rawURL, wantPlaylist)
}

// linkOf is linkShapeOf with the id of the video a link names.
func linkOf(rawURL string, wantPlaylist bool) (syncsource.Link, error) {
	shape, err := linkShapeOf(rawURL, wantPlaylist)
	link := syncsource.Link{Shape: shape}
	if u, perr := url.Parse(rawURL); perr == nil && shape == syncsource.ShapeVideo {
		link.VideoID = cmp.Or(u.Query().Get("v"), strings.TrimPrefix(u.Path, "/"))
	}
	return link, err
}

func (onceSource) Probe(_ context.Context, rawURL string, wantPlaylist bool) (syncsource.AcquireTarget, error) {
	shape, err := linkShapeOf(rawURL, wantPlaylist)
	return syncsource.AcquireTarget{Shape: shape}, err
}

// linkShapeOf decides a link's shape from the link alone, as the bridges
// do: a video id is the video unless the list it also names is asked for.
func linkShapeOf(rawURL string, wantPlaylist bool) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", &syncsource.Refusal{Reason: syncsource.ReasonUnsupportedURL, Err: err}
	}
	video := u.Query().Get("v") != "" || u.Host == "youtu.be"
	list := u.Query().Get("list") != ""
	switch {
	case video && list && wantPlaylist:
		return syncsource.ShapePlaylist, nil
	case video:
		return syncsource.ShapeVideo, nil
	case list:
		return syncsource.ShapePlaylist, nil
	case strings.HasPrefix(u.Path, "/@") || strings.HasPrefix(u.Path, "/channel/"):
		return syncsource.ShapeChannel, nil
	}
	return "", &syncsource.Refusal{Reason: syncsource.ReasonUnsupportedURL}
}

// unprobedSource is a provider that cannot check a link.
type unprobedSource struct{ inner onceSource }

func (s unprobedSource) SourceType() model.SourceType { return s.inner.SourceType() }

func (s unprobedSource) Resolve(ctx context.Context, req source.Request) (*source.Resolved, error) {
	return s.inner.Resolve(ctx, req)
}

func (s unprobedSource) Enumerate(ctx context.Context, req source.Request) (*source.Enumeration, error) {
	return s.inner.Enumerate(ctx, req)
}

func (s unprobedSource) Fetch(ctx context.Context, req source.FetchRequest, w io.Writer) (*source.FetchResult, error) {
	return s.inner.Fetch(ctx, req, w)
}

func listingOf(title string) *source.Enumeration {
	return &source.Enumeration{Feed: &model.Feed{Episodes: []model.FeedEpisode{
		{Title: title, EnclosureURL: "https://tube.example/watch?v=one"},
	}}}
}

// Acquiring a channel is a one-shot read, so it takes the listing that
// leaves a subscription's state alone where the provider offers one: the
// YouTube poll's listing can hand over, and forget, a premiere the
// subscription is waiting on.
func TestAcquisitionReadsTheOneShotListing(t *testing.T) {
	l := bareLibrary(&core{})
	l.Ingest.sourceProviders = []source.Provider{onceSource{}}
	_, items, _, _, err := l.Ingest.acquireList(context.Background(), "", toolTaskParams{URL: "https://tube.example/@channel", Shape: syncsource.ShapeChannel})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Title != "one-shot read" {
		t.Errorf("items = %+v, want the one-shot read's entry", items)
	}
}

// countedSource counts the listings asked of it.
type countedSource struct {
	onceSource
	listed *atomic.Int32
}

func (s countedSource) EnumerateOnce(ctx context.Context, req source.Request, opts syncsource.EnumerateOptions) (*source.Enumeration, error) {
	s.listed.Add(1)
	return s.onceSource.EnumerateOnce(ctx, req, opts)
}

// An acquisition queued by an account that can no longer sign in, or
// that is gone, fails for good before anything is asked of the source.
func TestAnAcquisitionAsksNothingForAnAccountThatCannotSignIn(t *testing.T) {
	t.Parallel()
	var listed atomic.Int32
	ctx, svc, _ := newCatalogFixtureWith(t, catalogFixtureOptions{sources: []source.Provider{countedSource{listed: &listed}}})
	acct, _ := memberAs(t, ctx, svc, AccountCreate{Username: "digger", UploadEnabled: true})
	off := true
	if _, err := svc.Identity.UpdateAccount(ctx, acct.User.ID, AccountUpdate{Disabled: &off}); err != nil {
		t.Fatal(err)
	}
	for who, id := range map[string]string{"disabled": acct.User.ID, "deleted": "us-nobody"} {
		_, err := svc.Ingest.runAcquire(ctx, &wdb.ToolTask{UserID: id}, toolTaskParams{URL: "https://tube.example/@channel"})
		if !permanentToolErr(err) {
			t.Errorf("an acquisition for a %s account = %v, want a failure no retry is owed", who, err)
		}
	}
	if n := listed.Load(); n != 0 {
		t.Errorf("the source was listed %d times for accounts that cannot sign in", n)
	}
}

// A failed read of the account says nothing about it. A run cut off
// there, as by the server stopping, is left to run again rather than
// failed for good as an account that is gone.
func TestAnAcquisitionRunsAgainAfterAFailedAccountRead(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newCatalogFixture(t)
	stopping, stop := context.WithCancel(ctx)
	stop()
	_, err := svc.Ingest.runAcquire(stopping, &wdb.ToolTask{UserID: admin.ID}, toolTaskParams{URL: "https://tube.example/@channel"})
	if err == nil {
		t.Fatal("an acquisition whose account could not be read finished clean")
	}
	if permanentToolErr(err) {
		t.Fatalf("a failed read of the account = %v, which fails the task for good", err)
	}
}

// probeSource checks a link the way the bridges do: a link naming both a
// video and a list is the video unless the list is asked for. It records
// what the check and the run then ask of it.
type probeSource struct {
	onceSource
	// err is what the check answers; block holds the check until its
	// context ends, and probing is closed as it starts to.
	err     error
	block   bool
	probing chan struct{}
	// listErr fails the run's listing.
	listErr error
	// host, when set, is the only host whose links the source reads.
	host string
	// fetchErr, when set, is what every fetch answers.
	fetchErr error
	// count is the number of videos a list's check says it holds.
	count int

	mu      sync.Mutex
	probes  []bool
	listed  []string
	fetched []string
}

var _ acquireProber = (*probeSource)(nil)

func (s *probeSource) Probe(ctx context.Context, url string, wantPlaylist bool) (syncsource.AcquireTarget, error) {
	s.mu.Lock()
	s.probes = append(s.probes, wantPlaylist)
	s.mu.Unlock()
	target := syncsource.AcquireTarget{Shape: syncsource.ShapeVideo, Title: "One Video"}
	if wantPlaylist {
		target = syncsource.AcquireTarget{Shape: syncsource.ShapePlaylist, Title: "The List", Count: s.count}
	}
	if s.block {
		if s.probing != nil {
			close(s.probing)
		}
		<-ctx.Done()
		return target, catalogerr.FromContext("probe", ctx.Err(), catalogerr.CodeCanceled)
	}
	return target, s.err
}

func (s *probeSource) LinkShape(rawURL string, wantPlaylist bool) (syncsource.Link, error) {
	if u, err := url.Parse(rawURL); s.host != "" && (err != nil || u.Host != s.host) {
		return syncsource.Link{}, &syncsource.Refusal{Reason: syncsource.ReasonUnsupportedURL}
	}
	return linkOf(rawURL, wantPlaylist)
}

func (s *probeSource) EnumerateOnce(_ context.Context, req source.Request, _ syncsource.EnumerateOptions) (*source.Enumeration, error) {
	s.mu.Lock()
	s.listed = append(s.listed, req.URL)
	s.mu.Unlock()
	if s.listErr != nil {
		return nil, s.listErr
	}
	return &source.Enumeration{Feed: &model.Feed{Title: "The List", Episodes: []model.FeedEpisode{
		{GUID: "one", Title: "first", EnclosureURL: "https://tube.example/watch?v=one"},
		{GUID: "two", Title: "second", EnclosureURL: "https://tube.example/watch?v=two"},
	}}}, nil
}

func (s *probeSource) Fetch(_ context.Context, req source.FetchRequest, _ io.Writer) (*source.FetchResult, error) {
	s.mu.Lock()
	s.fetched = append(s.fetched, req.URL)
	s.mu.Unlock()
	if s.fetchErr != nil {
		return nil, s.fetchErr
	}
	return nil, errors.New("no bytes here")
}

func (s *probeSource) calls() (probes []bool, listed, fetched []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.probes), slices.Clone(s.listed), slices.Clone(s.fetched)
}

// acquireFixture is a server with a managed library and src as its one
// acquisition source, and an account that may upload.
func acquireFixture(t *testing.T, src source.Provider, opts ...func(*Config)) (context.Context, *Library, *UserCtx) {
	t.Helper()
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) {
		cfg.SourceProviders = []source.Provider{src}
		cfg.AllowPrivateFeedHosts = true
		for _, o := range opts {
			o(cfg)
		}
	})
	uc.UploadEnabled = true
	return ctx, svc, uc
}

func queuedTasks(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) []ToolTaskDTO {
	t.Helper()
	tasks, _, err := svc.Tools.ListToolTasksFor(ctx, uc, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	return tasks
}

// YouTube asks for a sign-in over several things. Its bot check says so, in
// words about the server's address and with either apostrophe, and is not
// a video that needs a sign-in; a wall that says another thing, or nothing,
// may be the video's own. Neither is a verdict.
func TestABotCheckIsToldFromAnotherSignInWall(t *testing.T) {
	t.Parallel()
	wall := func(status, reason string) error {
		return &waxtap.PlayabilityError{Status: status, Reason: reason, Sentinel: waxtap.ErrLoginRequired}
	}
	for name, tc := range map[string]struct {
		err    error
		reason string
	}{
		"the bot check":           {wall("LOGIN_REQUIRED", "Sign in to confirm you\u2019re not a bot"), reasonBotCheck},
		"typed with a plain mark": {wall("LOGIN_REQUIRED", "Sign in to confirm you're not a bot"), reasonBotCheck},
		"as a download ends on it": {fmt.Errorf("%w (tried web_context, profile:0)",
			wall("LOGIN_REQUIRED", "Sign in to confirm you\u2019re not a bot")), reasonBotCheck},
		"through the catalog":  {catalogerr.Wrap(catalogerr.CodeIO, "fetch", wall("LOGIN_REQUIRED", "Sign in to confirm you\u2019re not a bot")), reasonBotCheck},
		"a warning on content": {wall("CONTENT_CHECK_REQUIRED", "The following content may contain suicide or self-harm topics."), reasonVideoPrivate},
		"a wall with no words": {wall("LOGIN_REQUIRED", ""), reasonVideoPrivate},
		"the bare sentinel":    {waxtap.ErrLoginRequired, reasonVideoPrivate},
	} {
		reason, verdict := acquireReason(tc.err)
		if reason != tc.reason || verdict {
			t.Errorf("%s: reason %q, verdict %v; want %q and no verdict", name, reason, verdict, tc.reason)
		}
		if got := sourceThrottled(tc.err); got != (tc.reason == reasonBotCheck) {
			t.Errorf("%s: read as holding the server back: %v", name, got)
		}
	}
}

// Each verdict the source can give about a link refuses it at once, with
// the reason a client words, and queues nothing.
func TestEachSourceVerdictRefusesTheAcquisition(t *testing.T) {
	t.Parallel()
	asSource := func(err error) error { return catalogerr.Wrap(catalogerr.CodeIO, "probe", err) }
	for _, tc := range []struct {
		err    error
		reason string
	}{
		{&waxtap.PlaylistUnavailableError{Kind: waxtap.PlaylistUnavailablePrivate}, "playlist-private"},
		{&waxtap.PlaylistUnavailableError{Kind: waxtap.PlaylistUnavailableNotFound}, "playlist-not-found"},
		{&waxtap.PlaylistUnavailableError{Kind: waxtap.PlaylistUnavailableUnviewable}, "unsupported-url"},
		{&waxtap.PlaylistUnavailableError{Reason: "This playlist does not exist."}, "playlist-unavailable"},
		{fmt.Errorf("%w: HTTP 404", waxtap.ErrPlaylistUnavailable), "playlist-unavailable"},
		{waxtap.ErrPlaylistEmpty, "playlist-empty"},
		{&waxtap.PlayabilityError{Status: "LOGIN_REQUIRED", Reason: "This video is private", Sentinel: waxtap.ErrVideoRestricted}, "video-private"},
		{waxtap.ErrVideoUnavailable, "video-unavailable"},
		{waxtap.ErrAgeRestricted, "age-restricted"},
		{waxtap.ErrGeoBlocked, "region-blocked"},
		{waxtap.ErrMembersOnly, "members-only"},
		{waxtap.ErrLiveContent, "live"},
		{waxtap.ErrLiveNotStarted, "not-started"},
		{waxtap.ErrNoAudioFormats, "no-audio"},
		{waxtap.ErrShortsPlaylist, "unsupported-url"},
		{waxtap.ErrInvalidPlaylistID, "unsupported-url"},
		{&syncsource.Refusal{Reason: syncsource.ReasonUnsupportedURL}, "unsupported-url"},
		{&syncsource.Refusal{Reason: "playlist-unavailable"}, "playlist-unavailable"},
		{&syncsource.Refusal{Reason: "playlist-private"}, "playlist-private"},
	} {
		t.Run(tc.reason+"/"+tc.err.Error(), func(t *testing.T) {
			t.Parallel()
			src := &probeSource{err: asSource(tc.err)}
			ctx, svc, uc := acquireFixture(t, src)
			_, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil)
			if KindOf(err) != KindRefused {
				t.Fatalf("acquisition = %v (%s), want source-refused", err, KindOf(err))
			}
			if got := RefusalParams(err)["reason"]; got != tc.reason {
				t.Errorf("reason = %q, want %q", got, tc.reason)
			}
			if msg := err.Error(); msg == "" || strings.Contains(msg, "waxtap") {
				t.Errorf("refusal says %q, want a sentence of the server's own", msg)
			}
			if tasks := queuedTasks(t, ctx, svc, uc); len(tasks) != 0 {
				t.Errorf("a refused link queued %d tasks", len(tasks))
			}
		})
	}
}

// A check that reaches no verdict, the source throttling, the bridge in
// need of mending, the network failing, queues the task anyway: its run
// asks again.
func TestACheckWithoutAVerdictQueues(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{
		"rate limited": &waxtap.RateLimitError{RetryAfter: time.Minute, StatusCode: 429},
		"throttled": fmt.Errorf("%w: %w", waxtap.ErrTemporarilyUnavailable, &waxtap.PlayabilityError{
			Status: "UNPLAYABLE", Reason: "Video unavailable", Sentinel: waxtap.ErrVideoUnavailable,
		}),
		"sign-in wall":   &waxtap.PlayabilityError{Status: "LOGIN_REQUIRED", Sentinel: waxtap.ErrLoginRequired},
		"damaged media":  waxtap.ErrUnsupportedInput,
		"extraction":     &waxtap.ExtractionError{Stage: "player-response", Cause: errors.New("bad json")},
		"po token":       waxtap.ErrNeedsPOToken,
		"cipher":         waxtap.ErrCipherSolve,
		"transport":      &net.OpError{Op: "dial", Err: errors.New("connection refused")},
		"something else": errors.New("the bridge said something new"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := &probeSource{err: catalogerr.Wrap(catalogerr.CodeIO, "probe", err)}
			ctx, svc, uc := acquireFixture(t, src)
			if _, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil); err != nil {
				t.Fatalf("acquisition = %v, want it queued", err)
			}
			if tasks := queuedTasks(t, ctx, svc, uc); len(tasks) != 1 {
				t.Errorf("queued %d tasks, want 1", len(tasks))
			}
		})
	}
}

// A check that runs out of time is no verdict either.
func TestACheckThatRunsOutOfTimeQueues(t *testing.T) {
	t.Parallel()
	src := &probeSource{block: true}
	ctx, svc, uc := acquireFixture(t, src)
	svc.Ingest.acquireProbeBudget = 50 * time.Millisecond
	task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil)
	if err != nil {
		t.Fatalf("acquisition = %v, want it queued", err)
	}
	if task.State != taskStateQueued {
		t.Errorf("task = %+v, want it queued", task)
	}
}

// A client that goes away while the link is being checked queues nothing.
func TestAnAcquisitionCanceledWhileCheckedQueuesNothing(t *testing.T) {
	t.Parallel()
	src := &probeSource{block: true, probing: make(chan struct{})}
	ctx, svc, uc := acquireFixture(t, src)
	req, cancel := context.WithCancel(ctx)
	go func() {
		<-src.probing
		cancel()
	}()
	_, err := svc.Ingest.StartAcquisition(req, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("acquisition = %v, want the request's cancellation", err)
	}
	if tasks := queuedTasks(t, ctx, svc, uc); len(tasks) != 0 {
		t.Errorf("a canceled request queued %d tasks", len(tasks))
	}
}

// runQueued runs the one queued acquisition as the worker would.
func runQueued(t *testing.T, ctx context.Context, svc *Library, id string) error {
	t.Helper()
	row, err := svc.db.ToolTaskByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var p toolTaskParams
	if err := json.Unmarshal([]byte(row.Params), &p); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Ingest.runAcquire(ctx, &row, p)
	return err
}

// A link naming a video inside a list downloads the video, and only the
// list when the request asks for it; the run takes the path the check
// decided.
func TestALinkNamingAVideoAndAListTakesThePathAskedFor(t *testing.T) {
	t.Parallel()
	const link = "https://tube.example/watch?v=one&list=PLmix"
	for _, wantList := range []bool{false, true} {
		t.Run(fmt.Sprint("playlist=", wantList), func(t *testing.T) {
			t.Parallel()
			src := &probeSource{}
			ctx, svc, uc := acquireFixture(t, src)
			task, err := svc.Ingest.StartAcquisition(ctx, uc, link, wantList, "music", "", "", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			_ = runQueued(t, ctx, svc, task.ID)
			probes, listed, fetched := src.calls()
			if !slices.Equal(probes, []bool{wantList}) {
				t.Errorf("checks = %v, want one asking playlist=%v", probes, wantList)
			}
			if !wantList {
				if len(listed) != 0 || !slices.Equal(fetched, []string{link}) {
					t.Errorf("listed %v and fetched %v, want the one video fetched and nothing listed", listed, fetched)
				}
				return
			}
			if !slices.Equal(listed, []string{link}) || len(fetched) == 0 || fetched[0] != "https://tube.example/watch?v=one" {
				t.Errorf("listed %v and fetched %v, want the list read and its entries fetched", listed, fetched)
			}
		})
	}
}

// A list the source will not read is the answer: the run never fetches
// the link as a single item instead.
func TestAFailedListReadIsTheAnswer(t *testing.T) {
	t.Parallel()
	src := &probeSource{listErr: catalogerr.Wrap(catalogerr.CodeIO, "list", &waxtap.PlaylistUnavailableError{Kind: waxtap.PlaylistUnavailablePrivate})}
	ctx, svc, uc := acquireFixture(t, src)
	// The check gave no verdict, so the task queued and the run meets it.
	src.err = waxtap.ErrRateLimited
	task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLmix", true, "music", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = runQueued(t, ctx, svc, task.ID)
	if !errors.Is(err, waxtap.ErrPlaylistUnavailable) {
		t.Errorf("run = %v, want the list's own refusal", err)
	}
	if _, _, fetched := src.calls(); len(fetched) != 0 {
		t.Errorf("fetched %v after the list read failed", fetched)
	}
}

// The links a user pastes that are not a plain video or list are refused
// in words or queued, never a server fault: a video inside a list is the
// video, a page that names neither is not the source's, and a Shorts shelf
// is a list the source will not read.
func TestOddLinksRefuseInWordsOrQueue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		link   string
		probe  error
		reason string
	}{
		{"https://youtu.be/dQw4w9WgXcQ?list=PLmix", nil, ""},
		{"https://example.com/some/page", nil, "unsupported-url"},
		{"https://www.youtube.com/playlist?list=UUSH0123456789012345678901", waxtap.ErrShortsPlaylist, "unsupported-url"},
	} {
		t.Run(tc.link, func(t *testing.T) {
			t.Parallel()
			src := &probeSource{err: tc.probe}
			ctx, svc, uc := acquireFixture(t, src)
			_, err := svc.Ingest.StartAcquisition(ctx, uc, tc.link, false, "music", "", "", nil, nil)
			if tc.reason == "" {
				if err != nil || len(queuedTasks(t, ctx, svc, uc)) != 1 {
					t.Fatalf("acquisition = %v, want it queued", err)
				}
				return
			}
			if KindOf(err) != KindRefused || RefusalParams(err)["reason"] != tc.reason {
				t.Errorf("acquisition = %v (%s, %v), want source-refused for %s", err, KindOf(err), RefusalParams(err), tc.reason)
			}
		})
	}
}

// Every acquisition source checks a link before it is queued: a server
// whose only source cannot is running none to acquire with.
func TestASourceThatCannotCheckALinkAcquiresNothing(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := acquireFixture(t, unprobedSource{})
	_, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLmix", false, "music", "", "", nil, nil)
	if KindOf(err) != KindUnsupported {
		t.Fatalf("acquisition = %v (%s), want source-unavailable", err, KindOf(err))
	}
}

// Asking what a link names answers its shape and what the source says of
// it, and queues nothing.
func TestAProbeSaysWhatALinkNames(t *testing.T) {
	t.Parallel()
	const link = "https://tube.example/watch?v=one&list=PLmix"
	src := &probeSource{count: 12}
	ctx, svc, uc := acquireFixture(t, src)
	for _, tc := range []struct {
		playlist bool
		want     syncsource.AcquireTarget
	}{
		{false, syncsource.AcquireTarget{Shape: syncsource.ShapeVideo, Title: "One Video"}},
		{true, syncsource.AcquireTarget{Shape: syncsource.ShapePlaylist, Title: "The List", Count: 12}},
	} {
		got, err := svc.Ingest.ProbeAcquisition(ctx, uc, link, tc.playlist)
		if err != nil || got != tc.want {
			t.Errorf("probe (playlist=%v) = %+v, %v; want %+v", tc.playlist, got, err, tc.want)
		}
	}
	if tasks := queuedTasks(t, ctx, svc, uc); len(tasks) != 0 {
		t.Errorf("asking what a link names queued %d tasks", len(tasks))
	}
}

// A verdict on the link refuses the question as it refuses the download.
func TestAProbeRefusesOnTheSourcesVerdict(t *testing.T) {
	t.Parallel()
	src := &probeSource{err: catalogerr.Wrap(catalogerr.CodeIO, "probe", &waxtap.PlaylistUnavailableError{Kind: waxtap.PlaylistUnavailablePrivate})}
	ctx, svc, uc := acquireFixture(t, src)
	_, err := svc.Ingest.ProbeAcquisition(ctx, uc, "https://tube.example/playlist?list=PLmix", false)
	if KindOf(err) != KindRefused || RefusalParams(err)["reason"] != "playlist-private" {
		t.Fatalf("probe = %v (%s, %v), want source-refused for playlist-private", err, KindOf(err), RefusalParams(err))
	}
}

// A check with no verdict answers the shape, which the link decides, and
// nothing the source did not get to say.
func TestAProbeWithoutAVerdictAnswersTheShape(t *testing.T) {
	t.Parallel()
	for name, src := range map[string]*probeSource{
		"rate limited": {err: catalogerr.Wrap(catalogerr.CodeIO, "probe", waxtap.ErrRateLimited)},
		"out of time":  {block: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := acquireFixture(t, src)
			svc.Ingest.acquireProbeBudget = 50 * time.Millisecond
			got, err := svc.Ingest.ProbeAcquisition(ctx, uc, "https://tube.example/playlist?list=PLmix", true)
			if want := (syncsource.AcquireTarget{Shape: syncsource.ShapePlaylist}); err != nil || got != want {
				t.Errorf("probe = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}

// Asking needs the upload right, before anything is said of the link, and
// reaches no private address.
func TestAProbeNeedsTheRightAndAPublicAddress(t *testing.T) {
	t.Parallel()
	const private = "http://127.0.0.1/watch?v=one"
	src := &probeSource{}
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) {
		cfg.SourceProviders = []source.Provider{src}
	})
	uc.UploadEnabled = false
	if _, err := svc.Ingest.ProbeAcquisition(ctx, uc, private, false); KindOf(err) != KindForbidden {
		t.Errorf("probe without the upload right = %v (%s), want forbidden", err, KindOf(err))
	}
	uc.UploadEnabled = true
	_, err := svc.Ingest.ProbeAcquisition(ctx, uc, private, false)
	if KindOf(err) != KindInvalid || RefusalParams(err)["reason"] != reasonBlockedAddress {
		t.Errorf("probe of a private address = %v (%s, %v), want it refused as blocked", err, KindOf(err), RefusalParams(err))
	}
	if probes, _, _ := src.calls(); len(probes) != 0 {
		t.Errorf("the source was asked %d times for links that were never checked", len(probes))
	}
}

// The run fetches through the source that reads the link, as the check
// chose it, never the first source running.
func TestTheRunFetchesThroughTheSourceThatOwnsTheLink(t *testing.T) {
	t.Parallel()
	tube, stub := &probeSource{host: "tube.example"}, &probeSource{host: "stub.example"}
	ctx, svc, uc := managedUploadFixtureWith(t, func(cfg *Config) {
		cfg.SourceProviders = []source.Provider{tube, stub}
		cfg.AllowPrivateFeedHosts = true
	})
	uc.UploadEnabled = true
	const link = "https://stub.example/watch?v=one"
	task, err := svc.Ingest.StartAcquisition(ctx, uc, link, false, "music", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = runQueued(t, ctx, svc, task.ID)
	tubeProbes, _, tubeFetched := tube.calls()
	_, _, stubFetched := stub.calls()
	if len(tubeProbes) != 0 || len(tubeFetched) != 0 || !slices.Equal(stubFetched, []string{link}) {
		t.Errorf("tube checked %v and fetched %v, stub fetched %v; want only the stub asked", tubeProbes, tubeFetched, stubFetched)
	}
}

// What WaxTap says may pass reads so before any availability sentinel it
// wraps, a sign-in wall waits as a private video does not, and a damaged
// download is no verdict about the link.
func TestTheClassifierReadsWhatMayPassFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		err       error
		reason    string
		permanent bool
	}{
		{"budget ran out", fmt.Errorf("%w: %w", waxtap.ErrTemporarilyUnavailable, &waxtap.PlayabilityError{
			Status: "UNPLAYABLE", Reason: "Video unavailable", Sentinel: waxtap.ErrVideoUnavailable,
		}), reasonRateLimited, false},
		{"sign-in wall", &waxtap.PlayabilityError{Status: "LOGIN_REQUIRED", Sentinel: waxtap.ErrLoginRequired}, reasonVideoPrivate, false},
		{"private", &waxtap.PlayabilityError{Status: "LOGIN_REQUIRED", Reason: "This video is private", Sentinel: waxtap.ErrVideoRestricted}, reasonVideoPrivate, true},
		{"shorts shelf", waxtap.ErrShortsPlaylist, reasonUnsupportedURL, true},
		{"damaged download", fmt.Errorf("remux: %w", waxtap.ErrUnsupportedInput), "", false},
	} {
		reason, permanent := acquireReason(catalogerr.Wrap(catalogerr.CodeIO, "fetch", tc.err))
		if reason != tc.reason || permanent != tc.permanent {
			t.Errorf("%s = %q (permanent %v), want %q (permanent %v)", tc.name, reason, permanent, tc.reason, tc.permanent)
		}
	}
}

// A source that could not be reached, or broke off, is named for what it
// is, retryable and no verdict on the link.
func TestASourceThatCannotBeReachedIsUnreachable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"dns", &url.Error{Op: "Get", URL: "https://tube.example", Err: &net.OpError{Op: "dial", Net: "tcp",
			Err: &net.DNSError{Err: "no such host", Name: "tube.example", IsNotFound: true}}}},
		{"refused", &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}},
		{"reset", &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}},
		{"tls", &url.Error{Op: "Get", URL: "https://tube.example", Err: &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}}},
		{"tls record", tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}},
		{"broke off", fmt.Errorf("reading the body: %w", io.ErrUnexpectedEOF)},
		{"incomplete stream", fmt.Errorf("%w: chunk at offset 0", waxtap.ErrIncompleteStream)},
		{"url expired", fmt.Errorf("%w: stream refresh", waxtap.ErrURLExpired)},
		{"server error", &waxtap.HTTPStatusError{StatusCode: 503, URL: "https://tube.example/watch"}},
	} {
		reason, permanent := acquireReason(catalogerr.Wrap(catalogerr.CodeIO, "fetch", tc.err))
		if reason != reasonUnreachable || permanent {
			t.Errorf("%s = %q (permanent %v), want %q and no verdict", tc.name, reason, permanent, reasonUnreachable)
		}
	}
	if reason, _ := acquireReason(&url.Error{Op: "Get", URL: "https://tube.example", Err: context.Canceled}); reason != "" {
		t.Errorf("a canceled request = %q, want no reason", reason)
	}
	// The session sidecar is the server's own bridge, not the source.
	sidecar := &waxtap.SidecarError{Label: "session sidecar", Endpoint: "http://waxseal:8080",
		Err: &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}}
	if reason, permanent := acquireReason(catalogerr.Wrap(catalogerr.CodeIO, "fetch", sidecar)); reason != reasonSourceBroken || permanent {
		t.Errorf("a refused sidecar = %q (permanent %v), want %q and no verdict", reason, permanent, reasonSourceBroken)
	}
	timeout := &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
	if reason, permanent := acquireReason(timeout); reason != reasonTimedOut || permanent {
		t.Errorf("a dial out of time = %q (permanent %v), want %q", reason, permanent, reasonTimedOut)
	}
}

// tapStall stands in for WaxTap's unexported httpx.StallError, which ends a
// transfer that sent nothing for its idle window: a timeout, by
// context.DeadlineExceeded.
type tapStall struct{}

func (tapStall) Error() string        { return "rr1.example sent nothing for 30s after 1048576 bytes" }
func (tapStall) Is(target error) bool { return target == context.DeadlineExceeded }

// A download WaxTap gave up on for silence is the source not answering in
// time: no verdict, so the task waits to try again, no attempt spent.
func TestADownloadTheSourceLetStallWaitsToTryAgain(t *testing.T) {
	t.Parallel()
	stall := catalogerr.Wrap(catalogerr.CodeIO, "fetch", &url.Error{Op: "Get", URL: "https://rr1.example/videoplayback", Err: tapStall{}})
	if reason, permanent := acquireReason(stall); reason != reasonTimedOut || permanent {
		t.Fatalf("a stalled transfer = %q (permanent %v), want %q and no verdict", reason, permanent, reasonTimedOut)
	}
	ctx, svc, uc := acquireFixture(t, &probeSource{fetchErr: stall})
	task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	row := storedTask(t, ctx, svc, task.ID)
	var params map[string]string
	_ = json.Unmarshal([]byte(row.ErrorParams), &params)
	if row.State != taskStateRunning || row.WaitReason != "source-retry" || row.Attempts != 0 || params["reason"] != reasonTimedOut {
		t.Errorf("task = %s waiting on %q after %d attempts (params %v, error %q), want it waiting to retry as timed-out, no attempt spent",
			row.State, row.WaitReason, row.Attempts, params, row.Error)
	}
}

// A stream YouTube refused, worded as WaxTap words it, is the bridge's
// trouble: the task waits to try again and says so in the server's
// sentence, never in the signed URL, which names the server's address.
func TestAStreamYouTubeRefusedWaitsWithoutItsURL(t *testing.T) {
	t.Parallel()
	refused := catalogerr.Wrap(catalogerr.CodeIO, "fetch", fmt.Errorf("%w (client %q)", &waxtap.HTTPStatusError{
		StatusCode: 403, Status: "403 Forbidden",
		URL: "https://rr1---sn-abc.googlevideo.com/videoplayback?ip=203.0.113.9&sig=AE0s",
	}, "WEB_CONTEXT"))
	ctx, svc, uc := acquireFixture(t, &probeSource{fetchErr: refused})
	task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	row := storedTask(t, ctx, svc, task.ID)
	var params map[string]string
	_ = json.Unmarshal([]byte(row.ErrorParams), &params)
	if row.State != taskStateRunning || row.WaitReason != "source-retry" || params["reason"] != reasonSourceBroken ||
		row.Error != sourceReasons[reasonSourceBroken].sentence {
		t.Errorf("task = %s waiting on %q (params %v, error %q), want it waiting to retry as %s in its sentence",
			row.State, row.WaitReason, params, row.Error, reasonSourceBroken)
	}
}

// storedTask reads a task's row as the store has it.
func storedTask(t *testing.T, ctx context.Context, svc *Library, id string) wdb.ToolTask {
	t.Helper()
	row, err := svc.db.ToolTaskByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// onLastRun has a queued download's next run be its last: every wait on
// the source is spent.
func onLastRun(t *testing.T, ctx context.Context, svc *Library, id string) {
	t.Helper()
	row := storedTask(t, ctx, svc, id)
	if err := svc.Tools.editTaskParams(ctx, &row, func(p *toolTaskParams) { p.SourceWaits = toolSourceWaits }); err != nil {
		t.Fatal(err)
	}
}

// drainTaskAt leases and works one task as the worker would at now.
func drainTaskAt(t *testing.T, ctx context.Context, svc *Library, now time.Time) {
	t.Helper()
	if !drainShortAt(ctx, svc, now.UnixNano()) {
		t.Fatal("the worker found no task to run")
	}
}

// A verdict the source gives once the run asks fails the task on that
// run, with the code and reason a client words it by.
func TestASourceVerdictFailsTheAcquisitionAtOnce(t *testing.T) {
	t.Parallel()
	for reason, err := range map[string]error{
		"video-unavailable": waxtap.ErrVideoUnavailable,
		"unsupported-url":   waxtap.ErrIsPlaylist,
	} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			src := &probeSource{fetchErr: catalogerr.Wrap(catalogerr.CodeIO, "fetch", err)}
			ctx, svc, uc := acquireFixture(t, src)
			task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			drainOnce(t, ctx, svc)
			row := storedTask(t, ctx, svc, task.ID)
			if row.State != taskStateFailed || row.Attempts != 1 || row.ErrorCode != "source-refused" ||
				row.ErrorParams != `{"reason":"`+reason+`"}` {
				t.Fatalf("task = %s after %d attempts, code %q %s (error %q); want it failed for %s on the first",
					row.State, row.Attempts, row.ErrorCode, row.ErrorParams, row.Error, reason)
			}
			dto := queuedTasks(t, ctx, svc, uc)[0]
			if dto.ErrorCode != "source-refused" || dto.ErrorParams["reason"] != reason {
				t.Errorf("the task reads %q %v, want source-refused for %s", dto.ErrorCode, dto.ErrorParams, reason)
			}
		})
	}
}

// A source that asks the run to slow down is waited out for as long as it
// asks, in view and without spending an attempt; after three waits the
// task fails, saying why.
func TestARateLimitedSourceIsWaitedOutAsItAsks(t *testing.T) {
	t.Parallel()
	src := &probeSource{fetchErr: catalogerr.Wrap(catalogerr.CodeIO, "fetch",
		&waxtap.RateLimitError{RetryAfter: 90 * time.Second, StatusCode: 429})}
	ctx, svc, uc := acquireFixture(t, src)
	task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	drainOnce(t, ctx, svc)
	after := time.Now()
	row := storedTask(t, ctx, svc, task.ID)
	if row.State != taskStateRunning || row.WaitReason != "rate-limited" || row.Attempts != 0 || row.Error == "" {
		t.Fatalf("task = %s waiting on %q after %d attempts (error %q); want it waiting as rate-limited, no attempt spent",
			row.State, row.WaitReason, row.Attempts, row.Error)
	}
	if lo, hi := before.Add(90*time.Second).UnixNano(), after.Add(90*time.Second).UnixNano(); row.LeaseUntilNS < lo || row.LeaseUntilNS > hi {
		t.Errorf("next try at %v, want 90s after the run", time.Unix(0, row.LeaseUntilNS).Sub(after))
	}
	if dto := queuedTasks(t, ctx, svc, uc)[0]; dto.WaitReason != "rate-limited" || dto.RetryAtNS != row.LeaseUntilNS {
		t.Errorf("the task reads waiting on %q until %d, want rate-limited until %d", dto.WaitReason, dto.RetryAtNS, row.LeaseUntilNS)
	}
	later := time.Now().Add(time.Hour)
	for wait := 2; wait <= 3; wait++ {
		drainTaskAt(t, ctx, svc, later)
		if row := storedTask(t, ctx, svc, task.ID); row.WaitReason != "rate-limited" {
			t.Fatalf("wait %d: task = %s waiting on %q (error %q), want it waiting again", wait, row.State, row.WaitReason, row.Error)
		}
		later = later.Add(time.Hour)
	}
	drainTaskAt(t, ctx, svc, later)
	row = storedTask(t, ctx, svc, task.ID)
	if row.State != taskStateFailed || row.ErrorCode != "source-refused" || row.ErrorParams != `{"reason":"rate-limited"}` {
		t.Fatalf("after three waits task = %s, code %q %s (error %q); want it failed as rate-limited",
			row.State, row.ErrorCode, row.ErrorParams, row.Error)
	}
	if _, _, fetched := src.calls(); len(fetched) != 4 {
		t.Errorf("fetched %d times, want the first try and one after each wait", len(fetched))
	}
}

// stagingSource lists three videos and fetches each as a few bytes;
// atThree, when set, runs first in the third video's fetch, an error
// answering it.
type stagingSource struct {
	onceSource

	mu      sync.Mutex
	fetches map[string]int
	atThree func(ctx context.Context) error
	// cut has the listing say it stopped at the source's own cap.
	cut bool
	// audio, when it holds a video id, is what that video's fetch
	// delivers in place of the few bytes.
	audio map[string][]byte
	// list is the videos the playlist lists, one, two and three when nil.
	list []string
}

func (s *stagingSource) answerThree(answer func(ctx context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.atThree = answer
}

func (s *stagingSource) EnumerateOnce(_ context.Context, _ source.Request, opts syncsource.EnumerateOptions) (*source.Enumeration, error) {
	if s.cut && opts.OnCut != nil {
		opts.OnCut()
	}
	feed := &model.Feed{Title: "Three"}
	list := s.list
	if list == nil {
		list = []string{"one", "two", "three"}
	}
	for _, id := range list {
		feed.Episodes = append(feed.Episodes, model.FeedEpisode{GUID: id, Title: id, EnclosureURL: "https://tube.example/watch?v=" + id})
	}
	feed.Link = "https://tube.example/playlist?list=PLthree"
	return &source.Enumeration{Feed: feed, SourceID: "PLthree"}, nil
}

func (s *stagingSource) Fetch(ctx context.Context, req source.FetchRequest, w io.Writer) (*source.FetchResult, error) {
	s.mu.Lock()
	if s.fetches == nil {
		s.fetches = map[string]int{}
	}
	s.fetches[req.URL]++
	atThree := s.atThree
	s.mu.Unlock()
	if strings.HasSuffix(req.URL, "=three") && atThree != nil {
		if err := atThree(ctx); err != nil {
			return nil, err
		}
	}
	if data, ok := s.audio[req.URL[strings.LastIndexByte(req.URL, '=')+1:]]; ok {
		n, err := w.Write(data)
		return &source.FetchResult{Bytes: int64(n), ContentType: "audio/mpeg"}, err
	}
	n, err := io.WriteString(w, "a few bytes of "+req.URL)
	return &source.FetchResult{Bytes: int64(n), ContentType: "audio/mpeg"}, err
}

func (s *stagingSource) fetchCounts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.fetches)
}

// A fetch the source let stall costs only that item: what staged before it
// keeps its review entries, the task waits, and the next try fetches only
// what is left.
func TestAStalledFetchKeepsWhatStagedAndTheRetrySkipsIt(t *testing.T) {
	t.Parallel()
	src := &stagingSource{}
	src.answerThree(func(context.Context) error { return catalogerr.Wrap(catalogerr.CodeIO, "fetch", tapStall{}) })
	ctx, svc, uc := acquireFixture(t, src)
	task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLthree", false, "music", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	row := storedTask(t, ctx, svc, task.ID)
	if row.State != taskStateRunning || row.WaitReason != "source-retry" {
		t.Fatalf("task = %s waiting on %q (error %q), want it waiting to try again", row.State, row.WaitReason, row.Error)
	}
	var withEntries int
	if err := svc.db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM uploads WHERE review_entry_id <> ''`).Scan(&withEntries); err != nil {
		t.Fatal(err)
	}
	if withEntries != 2 {
		t.Fatalf("%d staged downloads have review entries, want the two that staged", withEntries)
	}
	src.answerThree(nil)
	drainTaskAt(t, ctx, svc, time.Now().Add(time.Hour))
	row = storedTask(t, ctx, svc, task.ID)
	if row.State != taskStateDone {
		t.Fatalf("the retry left the task %s (error %q), want it done", row.State, row.Error)
	}
	want := map[string]int{"https://tube.example/watch?v=one": 1, "https://tube.example/watch?v=two": 1, "https://tube.example/watch?v=three": 2}
	if got := src.fetchCounts(); !maps.Equal(got, want) {
		t.Errorf("fetches = %v, want %v: the retry fetched only what was left", got, want)
	}
	var entries []string
	if err := json.Unmarshal([]byte(row.ResultPIDs), &entries); err != nil || len(entries) == 0 {
		t.Fatalf("results %s, want the entries of both tries", row.ResultPIDs)
	}
	var linked int
	if err := svc.db.Reader().QueryRowContext(ctx, `SELECT COUNT(DISTINCT review_entry_id) FROM uploads WHERE review_entry_id <> ''`).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != len(entries) {
		t.Errorf("the task lists %d entries, the downloads sit in %d", len(entries), linked)
	}
}

// taggedAudio is each video of tags as an MP3 carrying them, as an Art
// Track's description or a watch page's Music card tags a download.
func taggedAudio(t *testing.T, tags map[string]map[string]string) map[string][]byte {
	t.Helper()
	dir := t.TempDir()
	out := map[string][]byte{}
	for _, id := range slices.Sorted(maps.Keys(tags)) {
		data, err := os.ReadFile(bookMP3(t, dir, id, id, time.Duration(2+len(out))*time.Second, 64000, tags[id]))
		if err != nil {
			t.Fatal(err)
		}
		out[id] = data
	}
	return out
}

// albumAudio is the named videos as tracks of one album.
func albumAudio(t *testing.T, album string, ids ...string) map[string][]byte {
	t.Helper()
	tags := map[string]map[string]string{}
	for _, id := range ids {
		tags[id] = map[string]string{"ALBUM": album, "ALBUMARTIST": "Ann Author"}
	}
	return taggedAudio(t, tags)
}

// pairAudio is the first two videos as tracks of the album "Pair" and the
// third on an album of its own name, so the pair's one entry waits until
// the third stages and the third's for the batch's end.
func pairAudio(t *testing.T) map[string][]byte {
	t.Helper()
	tags := albumAudio(t, "Pair", "one", "two")
	maps.Copy(tags, taggedAudio(t, map[string]map[string]string{"three": {"ALBUM": "three", "ALBUMARTIST": "Artist 3"}}))
	return tags
}

// holdThird works the one queued task until src begins fetching the
// third video, which it holds there. The call it returns lets that fetch
// deliver and waits for the run to end.
func holdThird(t *testing.T, ctx context.Context, svc *Library, src *eventfulSource) func() {
	t.Helper()
	return holdAt(t, ctx, svc, src, "three")
}

// holdAt is holdThird for the video src holds, id.
func holdAt(t *testing.T, ctx context.Context, svc *Library, src *eventfulSource, id string) func() {
	t.Helper()
	var once sync.Once
	release := func() { once.Do(func() { close(src.release) }) }
	t.Cleanup(release)
	done := make(chan bool, 1)
	go func() { done <- drainShortAt(ctx, svc, time.Now().UnixNano()) }()
	awaitFetch(t, src, id)
	return func() {
		t.Helper()
		release()
		if !<-done {
			t.Fatal("the worker found no task to run")
		}
	}
}

// holdingThird sets src to hold the third video's fetch, delivering
// audio where it names a video.
func holdingThird(src *eventfulSource, audio map[string][]byte) {
	src.hold, src.release, src.fetching = "three", make(chan struct{}), make(chan string, 3)
	src.audio = audio
}

// entriesByFile is each staged download's review entry by file name, ""
// for one that has none.
func entriesByFile(t *testing.T, ctx context.Context, svc *Library) map[string]string {
	t.Helper()
	rows, err := svc.db.Reader().QueryContext(ctx, `SELECT file_name, review_entry_id FROM uploads`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, entry string
		if err := rows.Scan(&name, &entry); err != nil {
			t.Fatal(err)
		}
		out[name] = entry
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// startHeldPlaylist queues the three-video playlist as mediaType from a
// source holding its third fetch, and works it until that fetch begins.
func startHeldPlaylist(t *testing.T, mediaType string, audio map[string][]byte) (context.Context, *Library, string, func()) {
	t.Helper()
	return startHeldList(t, mediaType, nil, audio)
}

// startHeldList is startHeldPlaylist over the videos list names, holding
// the last one's fetch.
func startHeldList(t *testing.T, mediaType string, list []string, audio map[string][]byte) (context.Context, *Library, string, func()) {
	t.Helper()
	src := &eventfulSource{}
	holdingThird(src, audio)
	if len(list) > 0 {
		src.list, src.hold = list, list[len(list)-1]
	}
	ctx, svc, uc := acquireFixture(t, src)
	task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLthree", false, mediaType, "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, svc, task.ID, holdAt(t, ctx, svc, src, src.hold)
}

// A playlist of ordinary videos puts each in the review queue as it
// downloads, not once the last one has: what staged has its entry, and
// the task lists it, while a later video still downloads.
func TestPlaylistVideosReachReviewAsEachStages(t *testing.T) {
	t.Parallel()
	ctx, svc, taskID, finish := startHeldPlaylist(t, "music", nil)
	got := entriesByFile(t, ctx, svc)
	if got["one.mp3"] == "" || got["two.mp3"] == "" || got["one.mp3"] == got["two.mp3"] {
		t.Fatalf("entries while the third downloads = %v, want one each for the first two", got)
	}
	if listed := taskParamsOf(new(storedTask(t, ctx, svc, taskID))).Entries; !slices.Equal(listed, []string{got["one.mp3"], got["two.mp3"]}) {
		t.Errorf("the task lists %v while the third downloads, want the first two's entries", listed)
	}
	finish()
	row := storedTask(t, ctx, svc, taskID)
	got = entriesByFile(t, ctx, svc)
	want := []string{got["one.mp3"], got["two.mp3"], got["three.mp3"]}
	if listed := taskParamsOf(&row).Entries; row.State != taskStateDone || !slices.Equal(listed, want) || slices.Contains(want, "") {
		t.Errorf("task = %s listing %v (error %q), want it done listing %v, one entry per video, each once", row.State, listed, row.Error, want)
	}
}

// An album playlist (Art Tracks sharing an album) still waits for its
// last track and opens as one album entry.
func TestAnAlbumPlaylistOpensOneEntryAfterItsLast(t *testing.T) {
	t.Parallel()
	ctx, svc, taskID, finish := startHeldPlaylist(t, "music", albumAudio(t, "Same Album", "one", "two", "three"))
	if got := entriesByFile(t, ctx, svc); got["one.mp3"] != "" || got["two.mp3"] != "" {
		t.Fatalf("entries while the third downloads = %v, want none before the album's last track", got)
	}
	finish()
	row := storedTask(t, ctx, svc, taskID)
	got := entriesByFile(t, ctx, svc)
	listed := taskParamsOf(&row).Entries
	if len(listed) != 1 || got["one.mp3"] != listed[0] || got["two.mp3"] != listed[0] || got["three.mp3"] != listed[0] {
		t.Errorf("task lists %v, downloads sit in %v, want one album entry holding all three", listed, got)
	}
}

// A playlist downloaded as an audiobook still waits for its last part and
// opens as one book.
func TestAListedBookOpensOneEntryAfterItsLast(t *testing.T) {
	t.Parallel()
	ctx, svc, taskID, finish := startHeldPlaylist(t, "audiobook", nil)
	for name, entry := range entriesByFile(t, ctx, svc) {
		if entry != "" {
			t.Fatalf("%s has entry %s while the third part downloads, want none before the book's last part", name, entry)
		}
	}
	finish()
	row := storedTask(t, ctx, svc, taskID)
	listed := taskParamsOf(&row).Entries
	got := entriesByFile(t, ctx, svc)
	if len(listed) != 1 || len(got) != 3 {
		t.Fatalf("task lists %v, downloads %v, want one book of three parts", listed, got)
	}
	for name, entry := range got {
		if entry != listed[0] {
			t.Errorf("%s sits in %q, want the book's entry %s", name, entry, listed[0])
		}
	}
}

// A video that arrives with an album (a music video whose download read
// the watch page's Music card) opens once the next video stages, which
// could have been another track of its album, while the plain videos
// around it go to review as they stage.
func TestAVideoWithAnAlbumOpensOnceTheNextStages(t *testing.T) {
	t.Parallel()
	ctx, svc, taskID, finish := startHeldPlaylist(t, "music", albumAudio(t, "Card Album", "two"))
	if got := entriesByFile(t, ctx, svc); got["one.mp3"] == "" || got["two.mp3"] != "" {
		t.Fatalf("entries while the third downloads = %v, want the plain video's and none yet for the one with an album", got)
	}
	finish()
	row := storedTask(t, ctx, svc, taskID)
	got := entriesByFile(t, ctx, svc)
	want := []string{got["one.mp3"], got["two.mp3"], got["three.mp3"]}
	if listed := taskParamsOf(&row).Entries; !slices.Equal(listed, want) || slices.Contains(want, "") || got["one.mp3"] == got["two.mp3"] || got["two.mp3"] == got["three.mp3"] {
		t.Errorf("task lists %v, downloads sit in %v, want each video its own entry, in list order", listed, got)
	}
}

// songsAudio is each named video as a song of its own album by an artist
// of its own, as a YouTube Music playlist's Art Tracks carry them.
func songsAudio(t *testing.T, ids ...string) map[string][]byte {
	t.Helper()
	tags := map[string]map[string]string{}
	for i, id := range ids {
		tags[id] = map[string]string{"ALBUM": "Album of " + id, "ARTIST": fmt.Sprintf("Artist %d", i+1)}
	}
	return taggedAudio(t, tags)
}

// A playlist of songs from different albums (a YouTube Music playlist,
// whose Art Tracks each carry their album) puts each song in the review
// queue once the next one stages and shows it is not the same album's.
func TestAPlaylistOfSongsOpensEachOnceTheNextStages(t *testing.T) {
	t.Parallel()
	ctx, svc, taskID, finish := startHeldPlaylist(t, "music", songsAudio(t, "one", "two", "three"))
	got := entriesByFile(t, ctx, svc)
	if got["one.mp3"] == "" || got["two.mp3"] != "" {
		t.Fatalf("entries while the third downloads = %v, want the first song's, the second's waiting on the third", got)
	}
	if listed := taskParamsOf(new(storedTask(t, ctx, svc, taskID))).Entries; !slices.Equal(listed, []string{got["one.mp3"]}) {
		t.Errorf("the task lists %v while the third downloads, want the first song's entry", listed)
	}
	finish()
	row := storedTask(t, ctx, svc, taskID)
	got = entriesByFile(t, ctx, svc)
	want := []string{got["one.mp3"], got["two.mp3"], got["three.mp3"]}
	if listed := taskParamsOf(&row).Entries; row.State != taskStateDone || !slices.Equal(listed, want) || slices.Contains(want, "") || len(slices.Compact(slices.Sorted(slices.Values(want)))) != 3 {
		t.Errorf("task = %s listing %v (error %q), downloads in %v, want one entry per song, in list order", row.State, listed, row.Error, got)
	}
}

// Two albums listed back to back open as two album entries, the first
// while the second still downloads.
func TestTwoAlbumsBackToBackOpenAsTwoEntries(t *testing.T) {
	t.Parallel()
	audio := albumAudio(t, "First Album", "one", "two")
	maps.Copy(audio, albumAudio(t, "Second Album", "three", "four"))
	ctx, svc, taskID, finish := startHeldList(t, "music", []string{"one", "two", "three", "four"}, audio)
	got := entriesByFile(t, ctx, svc)
	if got["one.mp3"] == "" || got["two.mp3"] != got["one.mp3"] || got["three.mp3"] != "" {
		t.Fatalf("entries while the last track downloads = %v, want the first album's one entry and none yet for the second", got)
	}
	finish()
	row := storedTask(t, ctx, svc, taskID)
	got = entriesByFile(t, ctx, svc)
	listed := taskParamsOf(&row).Entries
	if row.State != taskStateDone || !slices.Equal(listed, []string{got["one.mp3"], got["three.mp3"]}) ||
		got["two.mp3"] != got["one.mp3"] || got["four.mp3"] != got["three.mp3"] || got["one.mp3"] == got["three.mp3"] {
		t.Errorf("task = %s listing %v (error %q), downloads in %v, want the two albums' entries in list order", row.State, listed, row.Error, got)
	}
}

// creditedAudio is each named video as a track of album crediting the
// artist artists names for it, as an album playlist's Art Tracks carry
// them (no album artist).
func creditedAudio(t *testing.T, album string, artists map[string]string) map[string][]byte {
	t.Helper()
	tags := map[string]map[string]string{}
	for id, artist := range artists {
		tags[id] = map[string]string{"ALBUM": album, "ARTIST": artist}
	}
	return taggedAudio(t, tags)
}

// An album playlist with a duet among its tracks is one run: the album's
// tracks wait past the duet, and the run opens at its end as two
// entries, the album artist's tracks and the duet.
func TestAnAlbumPlaylistRunsOnPastADuet(t *testing.T) {
	t.Parallel()
	audio := creditedAudio(t, "Album", map[string]string{"one": "A", "two": "A", "three": "Guest, A", "four": "A"})
	ctx, svc, taskID, finish := startHeldList(t, "music", []string{"one", "two", "three", "four"}, audio)
	for name, entry := range entriesByFile(t, ctx, svc) {
		if entry != "" {
			t.Errorf("%s has entry %s while the album's last track downloads, want none before the album's run ends", name, entry)
		}
	}
	finish()
	row := storedTask(t, ctx, svc, taskID)
	got := entriesByFile(t, ctx, svc)
	listed := taskParamsOf(&row).Entries
	if row.State != taskStateDone || len(listed) != 2 || got["one.mp3"] == "" || got["two.mp3"] != got["one.mp3"] ||
		got["four.mp3"] != got["one.mp3"] || got["three.mp3"] == "" || got["three.mp3"] == got["one.mp3"] {
		t.Errorf("task = %s listing %v (error %q), downloads in %v, want two entries: one, two and four, and the duet", row.State, listed, row.Error, got)
	}
}

// A soundtrack's tracks, each crediting its own artist, are one run that
// opens at its end as match.Cluster splits it: one entry per artist,
// however the playlist interleaves them.
func TestASoundtrackRunOpensPerArtistAtItsEnd(t *testing.T) {
	t.Parallel()
	audio := creditedAudio(t, "Soundtrack", map[string]string{"one": "X", "two": "Y", "three": "X", "four": "Z"})
	ctx, svc, taskID, finish := startHeldList(t, "music", []string{"one", "two", "three", "four"}, audio)
	for name, entry := range entriesByFile(t, ctx, svc) {
		if entry != "" {
			t.Errorf("%s has entry %s while the soundtrack's last track downloads, want none before its run ends", name, entry)
		}
	}
	finish()
	row := storedTask(t, ctx, svc, taskID)
	got := entriesByFile(t, ctx, svc)
	listed := taskParamsOf(&row).Entries
	distinct := len(slices.Compact(slices.Sorted(maps.Values(got))))
	if row.State != taskStateDone || len(listed) != 3 || distinct != 3 || got["one.mp3"] == "" || got["three.mp3"] != got["one.mp3"] || slices.Contains(slices.Collect(maps.Values(got)), "") {
		t.Errorf("task = %s listing %v (error %q), downloads in %v, want three entries: X's two tracks, Y's and Z's", row.State, listed, row.Error, got)
	}
}

// A playlist sync's downloads reach review as each stages too.
func TestASyncsDownloadsReachReviewAsEachStages(t *testing.T) {
	t.Parallel()
	src := &stallingLister{}
	holdingThird(&src.eventfulSource, nil)
	ctx, svc, uc := acquireFixture(t, src)
	pid := boundPlaylist(t, ctx, svc, uc)
	task, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	finish := holdThird(t, ctx, svc, &src.eventfulSource)
	got := entriesByFile(t, ctx, svc)
	if got["one.mp3"] == "" || got["two.mp3"] == "" {
		t.Fatalf("entries while the third downloads = %v, want the first two's", got)
	}
	if listed := taskParamsOf(new(storedTask(t, ctx, svc, task.ID))).Entries; !slices.Equal(listed, []string{got["one.mp3"], got["two.mp3"]}) {
		t.Errorf("the sync lists %v while the third downloads, want the first two's entries", listed)
	}
	finish()
	if sum := syncSummary(t, ctx, svc, task.ID); sum["queued"] != 3 {
		t.Errorf("the sync reads %v, want three queued", sum)
	}
	if got := entriesByFile(t, ctx, svc); got["three.mp3"] == "" {
		t.Errorf("entries after the sync = %v, want the third's too", got)
	}
}

// A download whose source drops the connection waits to try again, and
// once its waits run out fails as a source that could not be reached.
func TestADroppedConnectionWaitsThenFailsUnreachable(t *testing.T) {
	t.Parallel()
	src := &stagingSource{}
	src.answerThree(func(context.Context) error {
		return &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	})
	ctx, svc, uc := acquireFixture(t, src)
	task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=three", false, "music", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	if row := storedTask(t, ctx, svc, task.ID); row.State != taskStateRunning || row.WaitReason != "source-retry" {
		t.Fatalf("task = %s waiting on %q (error %q, code %q), want it waiting to try again", row.State, row.WaitReason, row.Error, row.ErrorCode)
	}
	at := time.Now()
	for range toolSourceWaits {
		at = at.Add(24 * time.Hour)
		drainTaskAt(t, ctx, svc, at)
		if storedTask(t, ctx, svc, task.ID).State != taskStateRunning {
			break
		}
	}
	row := storedTask(t, ctx, svc, task.ID)
	var params map[string]string
	_ = json.Unmarshal([]byte(row.ErrorParams), &params)
	if row.State != taskStateFailed || row.ErrorCode != "source-refused" || params["reason"] != reasonUnreachable {
		t.Errorf("task = %s, code %q %v (error %q), want it failed as source-refused for unreachable", row.State, row.ErrorCode, params, row.Error)
	}
}

// uploadsWithoutEntry counts the staged downloads no review entry holds.
func uploadsWithoutEntry(t *testing.T, ctx context.Context, svc *Library) int {
	t.Helper()
	var n int
	if err := svc.db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM uploads WHERE review_entry_id = ''`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A run that dies after some items of an album staged and before their
// entries open (the process killed, a panic the worker recovers) loses
// nothing: the next run opens their entries without fetching them again,
// and leaves out one the person removed since.
func TestARunThatDiesAfterStagingOpensTheirEntriesNextTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		removed bool
	}{
		{"staged", false},
		{"removed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := &stagingSource{audio: albumAudio(t, "Same Album", "one", "two", "three")}
			src.answerThree(func(context.Context) error { panic("the run died") })
			ctx, svc, uc := acquireFixture(t, src)
			task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLthree", false, "music", "", "", nil, nil)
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
			if n := uploadsWithoutEntry(t, ctx, svc); n != 2 {
				t.Fatalf("%d staged downloads without an entry after the run died, want the two it staged", n)
			}
			if tc.removed {
				upload, _ := uploadOf(t, ctx, svc, "one")
				if err := svc.Ingest.DeleteUpload(ctx, uc, upload); err != nil {
					t.Fatal(err)
				}
			}
			src.answerThree(nil)
			drainTaskAt(t, ctx, svc, time.Now().Add(time.Hour))
			row := storedTask(t, ctx, svc, task.ID)
			if row.State != taskStateDone {
				t.Fatalf("the next run left the task %s (error %q), want it done", row.State, row.Error)
			}
			if n := uploadsWithoutEntry(t, ctx, svc); n != 0 {
				t.Errorf("%d staged downloads have no review entry, want none", n)
			}
			want := map[string]int{"https://tube.example/watch?v=one": 1, "https://tube.example/watch?v=two": 1, "https://tube.example/watch?v=three": 2}
			if got := src.fetchCounts(); !maps.Equal(got, want) {
				t.Errorf("fetches = %v, want %v", got, want)
			}
			var entries []string
			if err := json.Unmarshal([]byte(row.ResultPIDs), &entries); err != nil {
				t.Fatal(err)
			}
			var linked int
			if err := svc.db.Reader().QueryRowContext(ctx, `SELECT COUNT(DISTINCT review_entry_id) FROM uploads WHERE review_entry_id <> ''`).Scan(&linked); err != nil {
				t.Fatal(err)
			}
			if linked == 0 || linked != len(entries) {
				t.Errorf("the task lists %d entries, the downloads sit in %d", len(entries), linked)
			}
		})
	}
}

// A run the server stops mid-fetch still opens the entries of what staged
// before, and is not failed for it: it runs again once the server is back.
func TestAStoppedRunStillOpensWhatStaged(t *testing.T) {
	t.Parallel()
	src := &stagingSource{}
	ctx, svc, uc := acquireFixture(t, src)
	task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLthree", false, "music", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	stopping, stop := context.WithCancel(ctx)
	defer stop()
	src.answerThree(func(ctx context.Context) error {
		stop()
		<-ctx.Done()
		return ctx.Err()
	})
	svc.Tools.drainToolTasksAt(stopping, sourceDrain, time.Now().UnixNano())
	var withEntries int
	if err := svc.db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM uploads WHERE review_entry_id <> ''`).Scan(&withEntries); err != nil {
		t.Fatal(err)
	}
	if withEntries != 2 {
		t.Errorf("%d staged downloads have review entries, want the two that staged before the stop", withEntries)
	}
	if row := storedTask(t, ctx, svc, task.ID); row.State != taskStateRunning || row.WaitReason != "" {
		t.Errorf("the stopped task = %s waiting on %q (error %q), want it left to run again", row.State, row.WaitReason, row.Error)
	}
}

// A run's failure no retry changes says what kind it is, so no row
// headlines one as the server's fault; one that cut a list short says how
// much of it staged before.
func TestAFinalRunFailureSaysWhatKindItIs(t *testing.T) {
	t.Parallel()
	t.Run("upload rights revoked", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc := acquireFixture(t, &stagingSource{})
		task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLthree", false, "music", "", "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		member, _ := memberAs(t, ctx, svc, AccountCreate{Username: "revoked"})
		if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE tool_tasks SET user_id = ? WHERE id = ?`, member.User.ID, task.ID); err != nil {
			t.Fatal(err)
		}
		drainOnce(t, ctx, svc)
		if row := storedTask(t, ctx, svc, task.ID); row.State != taskStateFailed || row.ErrorCode != "forbidden" {
			t.Errorf("task = %s, code %q (error %q), want it failed as forbidden", row.State, row.ErrorCode, row.Error)
		}
	})
	t.Run("pending-upload limit full", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc := acquireFixture(t, &stagingSource{})
		quota := int64(1)
		if _, err := svc.Identity.UpdateAccount(ctx, uc.ID, AccountUpdate{UploadQuotaBytes: &quota}); err != nil {
			t.Fatal(err)
		}
		task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLthree", false, "music", "", "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		drainOnce(t, ctx, svc)
		row := storedTask(t, ctx, svc, task.ID)
		if row.State != taskStateFailed || row.ErrorCode != "quota-exceeded" || !strings.Contains(row.Error, "1 of 3 items staged before") {
			t.Errorf("task = %s, code %q (error %q), want it failed as quota-exceeded saying one of three staged", row.State, row.ErrorCode, row.Error)
		}
	})
	t.Run("nothing to download", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc := acquireFixture(t, emptySource{})
		task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLnone", false, "music", "", "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		drainOnce(t, ctx, svc)
		if row := storedTask(t, ctx, svc, task.ID); row.State != taskStateFailed || row.ErrorCode != "source-refused" || row.ErrorParams != `{"reason":"playlist-empty"}` {
			t.Errorf("task = %s, code %q %s (error %q), want it failed as source-refused, playlist-empty", row.State, row.ErrorCode, row.ErrorParams, row.Error)
		}
	})
	t.Run("a verdict mid-book", func(t *testing.T) {
		t.Parallel()
		src := &stagingSource{}
		src.answerThree(func(context.Context) error {
			return catalogerr.Wrap(catalogerr.CodeIO, "fetch", waxtap.ErrVideoUnavailable)
		})
		ctx, svc, uc := acquireFixture(t, src)
		task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLthree", false, "audiobook", "", "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		drainOnce(t, ctx, svc)
		row := storedTask(t, ctx, svc, task.ID)
		if row.State != taskStateFailed || row.ErrorCode != "source-refused" || row.ErrorParams != `{"reason":"video-unavailable"}` ||
			!strings.Contains(row.Error, "2 of 3 items staged before") {
			t.Errorf("task = %s, code %q %s (error %q), want it failed as video-unavailable saying two of three staged",
				row.State, row.ErrorCode, row.ErrorParams, row.Error)
		}
	})
}

// emptySource lists a playlist with nothing in it to download.
type emptySource struct{ onceSource }

func (emptySource) EnumerateOnce(context.Context, source.Request, syncsource.EnumerateOptions) (*source.Enumeration, error) {
	return &source.Enumeration{Feed: &model.Feed{Title: "Nothing"}}, nil
}

// A source wait keeps the reason it was for, so a task its attempts later
// retire (its runs ending with the process) fails with that reason rather
// than as the server's fault.
func TestASourceWaitRetiredByItsAttemptsKeepsItsReason(t *testing.T) {
	t.Parallel()
	src := &probeSource{fetchErr: catalogerr.Wrap(catalogerr.CodeIO, "fetch",
		&waxtap.RateLimitError{RetryAfter: 90 * time.Second, StatusCode: 429})}
	ctx, svc, uc := acquireFixture(t, src)
	task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	row := storedTask(t, ctx, svc, task.ID)
	if row.WaitReason != "rate-limited" || row.ErrorCode != "source-refused" || row.ErrorParams != `{"reason":"rate-limited"}` {
		t.Fatalf("the wait = %q, code %q %s, want rate-limited recorded as source-refused for rate-limited", row.WaitReason, row.ErrorCode, row.ErrorParams)
	}
	now := time.Now().Add(time.Hour)
	for range toolTaskMaxAttempts {
		if _, err := svc.db.LeaseToolTask(ctx, now.UnixNano(), toolTaskLease.Nanoseconds(), toolTaskMaxAttempts, wdb.TaskTypes{}); err != nil {
			t.Fatal(err)
		}
		now = now.Add(toolTaskLease + time.Second)
	}
	svc.Tools.drainToolTasksAt(ctx, sourceDrain, now.UnixNano())
	row = storedTask(t, ctx, svc, task.ID)
	if row.State != taskStateFailed || row.ErrorCode != "source-refused" || row.ErrorParams != `{"reason":"rate-limited"}` {
		t.Errorf("retired task = %s, code %q %s (error %q), want it failed as source-refused for rate-limited",
			row.State, row.ErrorCode, row.ErrorParams, row.Error)
	}
}

// A source asking for a longer pause than the waits' own longest gets that
// longest, so no row waits a day on one answer.
func TestASourcesRetryAfterIsCapped(t *testing.T) {
	t.Parallel()
	src := &probeSource{fetchErr: catalogerr.Wrap(catalogerr.CodeIO, "fetch",
		&waxtap.RateLimitError{RetryAfter: 24 * time.Hour, StatusCode: 429})}
	ctx, svc, uc := acquireFixture(t, src)
	task, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	drainOnce(t, ctx, svc)
	after := time.Now()
	row := storedTask(t, ctx, svc, task.ID)
	if lo, hi := before.Add(30*time.Minute).UnixNano(), after.Add(30*time.Minute).UnixNano(); row.WaitReason != "rate-limited" || row.LeaseUntilNS < lo || row.LeaseUntilNS > hi {
		t.Errorf("waiting on %q until %v after the run, want rate-limited for thirty minutes", row.WaitReason, time.Unix(0, row.LeaseUntilNS).Sub(after))
	}
}

// artistsAudio is the video id as an MP3 crediting each of artists in a
// repeated ARTIST, as a download of an Art Track with several artists
// carries them.
func artistsAudio(t *testing.T, id string, artists ...string) map[string][]byte {
	t.Helper()
	ctx := context.Background()
	path := bookMP3(t, t.TempDir(), id, id, 2*time.Second, 64000, nil)
	doc, err := waxlabel.ParseFile(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	ed := doc.Edit()
	ed.Set(tag.Artist, artists...)
	plan, err := ed.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := plan.Execute(ctx, waxlabel.SaveBack()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{id: data}
}

// A staged track credited to several artists (a YouTube Music song by two,
// an upload tagged with each) reads in review as the catalog will show it
// once it lands: every artist, joined.
func TestAStagedTrackReadsEveryArtistItCredits(t *testing.T) {
	t.Parallel()
	t.Run("a download", func(t *testing.T) {
		t.Parallel()
		src := &stagingSource{audio: artistsAudio(t, "one", "Artist A", "Artist B")}
		ctx, svc, uc := acquireFixture(t, src)
		if _, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/playlist?list=PLthree", false, "music", "", "", nil, nil); err != nil {
			t.Fatal(err)
		}
		drainOnce(t, ctx, svc)
		d, err := svc.Ingest.GetReviewEntry(ctx, uc, entriesByFile(t, ctx, svc)["one.mp3"])
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Tracks) != 1 || d.Tracks[0].Artist != "Artist A, Artist B" {
			t.Errorf("tracks = %+v, want one by %q", d.Tracks, "Artist A, Artist B")
		}
	})
	t.Run("an upload", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc := managedUploadFixture(t)
		id := stagedSingle(t, ctx, svc, uc, "Song", []string{"Artist C", "Artist D"}, nil, nil)
		d, err := svc.Ingest.GetReviewEntry(ctx, uc, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Tracks) != 1 || d.Tracks[0].Artist != "Artist C, Artist D" {
			t.Errorf("tracks = %+v, want one by %q", d.Tracks, "Artist C, Artist D")
		}
	})
}

// A name cut to length keeps its last character whole: half of one is
// changed on its way through JSON, and names a file that is not there.
func TestALongTitleIsCutBetweenCharacters(t *testing.T) {
	t.Parallel()
	for _, title := range []string{"A" + strings.Repeat("音", 60), strings.Repeat("é", 100), "x" + strings.Repeat("Ж", 90), strings.Repeat("a", 119) + "🎵"} {
		for what, name := range map[string]string{"a download": acquireFileName(title, "audio/mp4", 0), "a merge or split": safeFileName(title)} {
			if stem := strings.TrimSuffix(name, ".m4a"); !utf8.ValidString(name) || len(stem) > 120 || len(stem) < 117 || !strings.HasPrefix(title, stem) {
				t.Errorf("%s of %q is named %q", what, title, name)
			}
		}
	}
}
