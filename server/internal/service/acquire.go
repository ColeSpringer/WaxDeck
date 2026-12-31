package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/colespringer/waxbin/identity"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"
	waxlabel "github.com/colespringer/waxlabel"
	"github.com/oklog/ulid/v2"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/pace"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// Acquisition: download audio from a source URL (a single video, or
// every entry of a playlist or channel) through an injected provider,
// stage the files exactly like uploads, and open review entries so the
// content flows through the same identify and review pipeline. The
// source's own metadata arrives embedded by the provider and the
// review decisions (approve, as-is, unofficial) plus the
// uploader's item-scoped editing rights cover the long tail of content
// with no canonical release.

const taskTypeAcquire = "acquire"

// acquireFetcher is the optional capability a source provider advertises when
// it can honour an acquisition's options: the preferred output format, and
// whether the download is music, for which it may clean the tags the source
// got wrong. A provider without it gets plain Fetch: its default format and
// no cleaning.
type acquireFetcher interface {
	FetchWith(ctx context.Context, req source.FetchRequest, w io.Writer, opts syncsource.FetchOptions) (*source.FetchResult, error)
}

// onceEnumerator is the optional capability a source provider advertises
// when its Enumerate, a subscription's poll, keeps state a one-shot read
// must leave alone: the YouTube provider's poll hands over and forgets
// premieres it was holding for the subscription.
type onceEnumerator interface {
	EnumerateOnce(ctx context.Context, req source.Request, opts syncsource.EnumerateOptions) (*source.Enumeration, error)
}

// acquireProber is the capability every acquisition source has: deciding
// from the link alone whether it reads the link and what the link names,
// and checking the link before it is queued, the shape and what the
// source says of it. A provider without it acquires nothing.
type acquireProber interface {
	LinkShape(url string, wantPlaylist bool) (syncsource.Link, error)
	Probe(ctx context.Context, url string, wantPlaylist bool) (syncsource.AcquireTarget, error)
}

// errNoAcquireSource is a server running no source that can acquire.
var errNoAcquireSource = &Error{Kind: KindUnsupported, Msg: "no acquisition source is running; start the server with WAXDECK_YOUTUBE=true to acquire from URLs"}

// acquireOwner is the source that reads a link, the first whose check of
// the link alone accepts it, and what it says the link names. With no source
// that reads it, the first refusal is the answer.
func (l *Ingest) acquireOwner(rawURL string, wantPlaylist bool) (source.Provider, acquireProber, syncsource.Link, error) {
	var refusal error
	for _, p := range l.sourceProviders {
		prober, ok := p.(acquireProber)
		if !ok {
			continue
		}
		link, err := prober.LinkShape(rawURL, wantPlaylist)
		if err == nil {
			return p, prober, link, nil
		}
		if refusal == nil {
			refusal = err
		}
	}
	if refusal == nil {
		return nil, nil, syncsource.Link{}, errNoAcquireSource
	}
	return nil, nil, syncsource.Link{}, refusal
}

// canAcquire reports whether any source running can acquire.
func (l *Ingest) canAcquire() bool {
	for _, p := range l.sourceProviders {
		if _, ok := p.(acquireProber); ok {
			return true
		}
	}
	return false
}

// acquireProbeTimeout bounds the check of a link before it is queued, well
// inside the client's wait for the answer.
const acquireProbeTimeout = 8 * time.Second

func (l *Ingest) probeBudget() time.Duration {
	return cmp.Or(l.acquireProbeBudget, acquireProbeTimeout)
}

// acquireItemTimeout bounds one item's fetch and transcode, what it waits
// for its turn under the download limit aside. Only a backstop: the source
// bounds a transfer that goes silent itself, so this leaves a long file over
// a slow link the time it needs.
const acquireItemTimeout = time.Hour

// acquireItem is one pending download within an acquisition. GUID is
// the source's own entry id (a video id) when the item came from an
// enumeration; it keys the playlist-sync map row, so a synced playlist
// can recognize the entry once its download settles.
type acquireItem struct {
	Title string
	URL   string
	GUID  string
	// alone is a video asked for by its own link, which goes by that link
	// in its task.
	alone bool
	// at is the item's place in its list, and leftOut why the listing left
	// it out, nil for one it lists to download.
	at      int
	leftOut error
}

// key is what a task records the item under.
func (i acquireItem) key() string {
	if i.alone {
		return i.URL
	}
	return cmp.Or(i.GUID, i.URL)
}

// StartAcquisition queues an acquire task. Upload rights gate it, and
// the acquired bytes will count against the caller's upload quota. format
// is the caller's preferred output format ("" or "best" copies the
// source's highest-quality audio; "opus"/"mp3"/"m4a"/"flac" transcode).
// identify and acceptBest are the submission's identification and
// accept-best choices, nil for the account defaults. playlist takes the
// list over the video for a link naming both. The link is checked with the
// source first: a verdict refuses it and queues nothing.
func (l *Ingest) StartAcquisition(ctx context.Context, uc *UserCtx, rawURL string, playlist bool, mediaType, libraryPID, format string, identify, acceptBest *bool) (ToolTaskDTO, error) {
	order, err := l.checkAcquisition(ctx, uc, rawURL, playlist, mediaType, libraryPID, format, identify, acceptBest)
	if err != nil {
		return ToolTaskDTO{}, err
	}
	return l.Tools.queueToolTask(ctx, order.task(uc))
}

// acquisitionOrder is an acquisition that passed every check: its task's
// params, and what the source said of the link.
type acquisitionOrder struct {
	params toolTaskParams
	target syncsource.AcquireTarget
}

// task is the order's task, to queue. Its summary carries what is known
// of the download from the start.
func (o acquisitionOrder) task(uc *UserCtx) wdb.ToolTask {
	summary := map[string]any{"url": o.params.URL}
	if o.target.Shape != "" {
		summary["source"] = o.target.Shape
	}
	if o.target.Count > 0 {
		summary["videoCount"] = o.target.Count
	}
	if o.params.PlaylistPID != "" {
		summary["playlistPid"] = o.params.PlaylistPID
	}
	t := newToolTask(uc, taskTypeAcquire, "", o.params, marshalJSON(summary))
	t.ItemTitle = strings.TrimSpace(o.target.Title)
	return t
}

// checkAcquisition is every check of a request to acquire, the link's with
// its source last. It queues nothing.
func (l *Ingest) checkAcquisition(ctx context.Context, uc *UserCtx, rawURL string, playlist bool, mediaType, libraryPID, format string, identify, acceptBest *bool) (acquisitionOrder, error) {
	var none acquisitionOrder
	if err := l.Settings.CheckWritable(ctx, ""); err != nil {
		return none, err
	}
	if err := l.requireUploader(uc); err != nil {
		return none, err
	}
	acquireFormat, ok := normalizeAcquireFormat(format)
	if !ok {
		return none, errInvalid("unknown acquisition format")
	}
	kind, err := requireUploadMediaType(mediaType)
	if err != nil {
		return none, err
	}
	if !l.canAcquire() {
		return none, errNoAcquireSource
	}
	link, err := l.readAcquireLink(ctx, rawURL)
	if err != nil {
		return none, err
	}
	// The upload surfaces' own check, rather than a second copy of it:
	// this one used to stop at visibility and let an acquisition name a
	// read-only library the settle would then refuse, which targeted
	// acquisitions make ordinary rather than exotic.
	if err := l.validateUploadTargetLibrary(ctx, uc, libraryPID); err != nil {
		return none, err
	}
	// Acquired files are placed into the library, which the catalog
	// only does for a managed root. Fail here, before spending a
	// download, rather than staging bytes that would quarantine.
	has, err := l.hasManagedDestination(ctx, uc, kind)
	if err != nil {
		return none, err
	}
	if !has {
		return none, errInvalid("no managed " + mediaType +
			" library to receive the files; an administrator must mark a library root managed (WAXDECK_MANAGED_ROOTS)")
	}
	target, err := l.checkAcquireLink(ctx, link, playlist)
	if err != nil {
		return none, err
	}
	return acquisitionOrder{target: target, params: toolTaskParams{
		URL:        link,
		MediaType:  mediaType,
		LibraryPID: libraryPID,
		Format:     acquireFormat,
		// Stored as the decline rather than the choice, so a task queued
		// before this field existed reads as "identify" instead of
		// silently opting itself out.
		IdentifyDeclined: !l.resolveIdentify(ctx, uc.ID, identify),
		AcceptBest:       l.resolveAcceptBest(ctx, uc.ID, acceptBest),
		Shape:            target.Shape,
		Playlist:         playlist,
		SourceTitle:      target.Title,
		Asked:            true,
	}}, nil
}

// ProbeAcquisition answers what a link names, checked as StartAcquisition
// checks it before queuing, and queues nothing. Upload rights gate it.
func (l *Ingest) ProbeAcquisition(ctx context.Context, uc *UserCtx, rawURL string, playlist bool) (syncsource.AcquireTarget, error) {
	if err := l.requireUploader(uc); err != nil {
		return syncsource.AcquireTarget{}, err
	}
	if !l.canAcquire() {
		return syncsource.AcquireTarget{}, errNoAcquireSource
	}
	link, err := l.readAcquireLink(ctx, rawURL)
	if err != nil {
		return syncsource.AcquireTarget{}, err
	}
	return l.checkAcquireLink(ctx, link, playlist)
}

// readAcquireLink reads a pasted link as a web address the server may
// fetch from, refusing one that is not.
func (l *Ingest) readAcquireLink(ctx context.Context, rawURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", addressRefusal(reasonInvalidAddress, "the address must start with http:// or https://")
	}
	if err := l.guardAcquireHost(ctx, parsed.Hostname()); err != nil {
		return "", err
	}
	return parsed.String(), nil
}

// checkAcquireLink asks the source that reads a link about it, within the
// probe budget. A verdict refuses the link, as does no source reading it.
// A check that reaches none (out of time, throttled, the bridge failing)
// answers the shape alone, which lets a task queue, since its run asks
// again; a request that ended meanwhile answers its own error.
func (l *Ingest) checkAcquireLink(ctx context.Context, rawURL string, playlist bool) (syncsource.AcquireTarget, error) {
	_, prober, link, err := l.acquireOwner(rawURL, playlist)
	if err != nil {
		if reason, verdict := acquireReason(err); verdict {
			return syncsource.AcquireTarget{}, sourceRefused(reason, err)
		}
		return syncsource.AcquireTarget{}, err
	}
	budget := l.probeBudget()
	probeCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	target, err := prober.Probe(probeCtx, rawURL, playlist)
	target.Shape = cmp.Or(target.Shape, link.Shape)
	if ctx.Err() != nil {
		return target, ctx.Err()
	}
	if err == nil {
		return target, nil
	}
	reason, verdict := acquireReason(err)
	if verdict && probeCtx.Err() == nil {
		return target, sourceRefused(reason, err)
	}
	l.log.Info("acquisition link check reached no verdict", "reason", reason, "err", err)
	return syncsource.AcquireTarget{Shape: target.Shape}, nil
}

// notReadable reports a provider's answer that a link is not one it reads.
func notReadable(err error) bool {
	reason, _ := acquireReason(err)
	return reason == reasonUnsupportedURL
}

// normalizeAcquireFormat validates an acquisition format preference,
// returning the canonical lowercase form. "" and "best" both mean the
// lossless copy path and normalize to "".
func normalizeAcquireFormat(format string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "best":
		return "", true
	case "opus", "mp3", "m4a", "flac":
		return strings.ToLower(strings.TrimSpace(format)), true
	}
	return "", false
}

// runAcquire executes one leased acquire task: enumerate, fetch each
// item into upload staging, and open review entries per album unit once
// the item after its last track stages or the batch ends, a track with
// no album as it stages.
// What staged keeps its entries whatever stops the run, and is recorded,
// so a later run fetches only what is left, of the list as the first run
// read it. A source's verdict fails the task, but one on a video of a
// music list, which is skipped and named, as is a sign-in wall one of its
// videos alone meets; its other failures wait, at most toolSourceWaits
// times. A run that lets others go first waits for them. A music list also
// leaves out what the caller holds already (planMusicList), and a book
// takes every part its source has (noteBookGaps).
func (l *Ingest) runAcquire(ctx context.Context, t *wdb.ToolTask, p toolTaskParams) ([]string, error) {
	// However the run ends, its summary names what it opened.
	defer func() { t.Summary = l.acquireSummary(ctx, t) }()
	uc, err := l.Tools.taskAccount(ctx, t.UserID, "the acquiring account")
	if err != nil {
		return nil, err
	}
	if err := l.openStrandedEntries(ctx, t); err != nil {
		return nil, entriesFailure(err)
	}
	if !uc.UploadEnabled {
		return nil, finalFailure(KindForbidden, "upload rights were revoked", nil)
	}

	provider, items, list, cut, err := l.acquireList(ctx, t.ID, p)
	if err != nil {
		return nil, l.acquireFailure(ctx, t, err)
	}
	l.Tools.nameToolTask(ctx, t, list.title)
	if len(items) == 0 {
		return nil, finalFailure(KindRefused, "the source lists no downloadable audio", map[string]string{"reason": reasonPlaylistEmpty})
	}
	limit := l.itemCap()
	truncated := cut || len(items) > limit
	if truncated {
		l.log.Info("acquisition truncated", "task", t.ID, "listed", len(items), "cap", limit, "source cut", cut)
		items = items[:min(len(items), limit)]
	}
	if truncated != taskParamsOf(t).Truncated {
		if err := l.Tools.editTaskParams(ctx, t, func(p *toolTaskParams) { p.Truncated = truncated }); err != nil {
			l.log.Warn("recording an acquisition's cut", "task", t.ID, "err", err)
		}
	}

	p.ListURL, p.ListID = list.url, list.id
	skips := skipNone
	if list.music {
		if items, err = l.planMusicList(ctx, t, p, uc, provider.SourceType(), items); err != nil {
			return nil, err
		}
		skips = skipVerdicts
		if p.SourceWaits >= toolSourceWaits {
			// The last run: nothing is left to try again.
			skips = skipFailures
		}
	} else if err := l.noteBookGaps(ctx, t, items); err != nil {
		return nil, err
	}
	_, _, _, fetchErr, entriesErr := l.fetchAcquireBatch(ctx, t, p, provider, items, list.title, uc, 90, skips)
	if entriesErr != nil {
		// The files staged; opening their review entries did not. Plain:
		// a database that would not answer clears without the caller
		// changing anything, and what has no entry is fetched again.
		return nil, entriesFailure(entriesErr)
	}
	if fetchErr != nil {
		err := l.acquireFailure(ctx, t, fetchErr)
		if n := stillStaged(taskParamsOf(t).Fetched); n > 0 && len(items) > 1 && permanentToolErr(err) {
			err = stagedBefore(n, len(items), err)
		}
		return nil, err
	}
	// A download the person removed since is still one this run made.
	ran := taskParamsOf(t)
	if len(ran.Fetched) == 0 && len(ran.Entries) == 0 && ran.Known == 0 {
		if n := len(ran.Skipped); n > 0 {
			return nil, ran.Skipped[n-1].failure()
		}
		return nil, fmt.Errorf("%w: nothing was downloaded", errToolPermanent)
	}
	return append([]string{}, ran.Entries...), nil
}

// planMusicList is what of a music list the run downloads, its own earlier
// downloads kept in place, which the batch passes over: each video once,
// but those the caller holds already, those an earlier run skipped and
// those the listing left out on a verdict. One it left out for a reason that
// may pass, a sign-in wall, is asked for. It records what it leaves out, and
// tells the playlist made with the download what it holds and brings.
func (l *Ingest) planMusicList(ctx context.Context, t *wdb.ToolTask, p toolTaskParams, uc *UserCtx, src model.SourceType, items []acquireItem) ([]acquireItem, error) {
	ran := taskParamsOf(t)
	own, skipped := map[string]bool{}, map[string]bool{}
	for _, f := range ran.Fetched {
		own[f.Key] = true
	}
	for _, s := range ran.Skipped {
		skipped[s.Key] = true
	}
	var ids []string
	for _, item := range items {
		if item.GUID != "" && !own[item.key()] {
			ids = append(ids, item.GUID)
		}
	}
	holdings, err := l.Playlists.readSourceHoldings(ctx, uc, string(src), ids, false)
	if err != nil {
		return nil, err
	}
	var (
		fetch   []acquireItem
		rows    []wdb.PlaylistSourceEntry
		left    []skippedItem
		known   int
		listed  = map[string]bool{}
		placeAt = map[string]int{}
	)
	row := func(item acquireItem, state string) {
		if item.GUID != "" {
			rows = append(rows, wdb.PlaylistSourceEntry{ID: item.GUID, State: state, Position: item.at})
		}
	}
	for _, item := range items {
		key := item.key()
		if listed[key] {
			continue
		}
		listed[key], placeAt[key] = true, item.at
		if own[key] {
			fetch = append(fetch, item)
			row(item, wdb.PlaylistEntryFetching)
			continue
		}
		if skipped[key] {
			continue
		}
		held, err := holdings.of(ctx, item.GUID)
		if err != nil {
			return nil, err
		}
		switch {
		case held.pid != "" && !held.archived || held.pending && held.own:
			known++
			// A sync finds these for itself.
			if p.CopiesList {
				row(item, wdb.PlaylistEntryWaiting)
			}
		case refusedForGood(item.leftOut):
			left = append(left, skippedAs(item, item.leftOut, false))
		default:
			fetch = append(fetch, item)
			row(item, wdb.PlaylistEntryFetching)
		}
	}
	if err := l.Tools.editTaskParams(ctx, t, func(q *toolTaskParams) {
		q.Known = known
		for i := range q.Skipped {
			if at, ok := placeAt[q.Skipped[i].Key]; ok {
				q.Skipped[i].At = at
			}
		}
		q.Skipped = sortSkipped(append(q.Skipped, left...))
	}); err != nil {
		return nil, err
	}
	if p.PlaylistPID != "" {
		if err := l.Playlists.recordDownloadEntries(ctx, t, p, string(src), rows); err != nil {
			return nil, err
		}
	}
	return fetch, nil
}

// noteBookGaps records the parts of a book its list leaves out over the part
// itself, which the batch passes over in their place. A part held already or
// not is taken, and one the source's own trouble held back at the listing, a
// bot check, is asked for, or the book would end without it. One the task
// has staged is no gap, whatever a list read anew says of it.
func (l *Ingest) noteBookGaps(ctx context.Context, t *wdb.ToolTask, items []acquireItem) error {
	ran := taskParamsOf(t)
	known := map[string]bool{}
	for _, f := range ran.Fetched {
		known[f.Key] = true
	}
	for _, s := range ran.Skipped {
		known[s.Key] = true
	}
	var left []skippedItem
	for _, item := range items {
		if item.leftOut != nil && !sourceTrouble(item.leftOut) && !known[item.key()] {
			left = append(left, skippedAs(item, item.leftOut, false))
		}
	}
	if len(left) == 0 {
		return nil
	}
	return l.Tools.editTaskParams(ctx, t, func(q *toolTaskParams) {
		q.Skipped = sortSkipped(append(q.Skipped, left...))
	})
}

// skippedItem is a listed video the source would not deliver, by its key,
// its title and its place in the list: the reason a client words it by, or
// the failure's own text where nothing names it.
type skippedItem struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	At     int    `json:"at,omitempty"`
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
}

// skippedAs is item skipped over err; outOfBound is one past its own time.
func skippedAs(item acquireItem, err error, outOfBound bool) skippedItem {
	s := skippedItem{Key: item.key(), Title: cmp.Or(strings.TrimSpace(item.Title), item.key()), At: item.at}
	if s.Reason, _ = acquireReason(err); s.Reason == "" && outOfBound {
		s.Reason = reasonTimedOut
	}
	if s.Reason == "" {
		s.Error = taskFailureText(err)
	}
	return s
}

// failure is the skip as the failure of a list that brought nothing else.
func (s skippedItem) failure() error {
	if s.Reason != "" {
		return fmt.Errorf("%w: %w", errToolPermanent, sourceRefused(s.Reason, nil))
	}
	return fmt.Errorf("%w: %s", errToolPermanent, s.Error)
}

// sortSkipped puts skips in list order.
func sortSkipped(s []skippedItem) []skippedItem {
	slices.SortStableFunc(s, func(a, b skippedItem) int { return cmp.Compare(a.At, b.At) })
	return s
}

// entriesFailure is a failure to open review entries, said as that, of
// its cause's kind.
func entriesFailure(err error) error {
	return &Error{Kind: KindOf(err), Msg: "opening review entries: " + taskFailureText(err), Err: err, Params: RefusalParams(err)}
}

// openedEntries reads the review entries a task's runs opened: their titles,
// in order, and how many are in the library by now.
func (l *Ingest) openedEntries(ctx context.Context, t *wdb.ToolTask) (titles []string, imported int) {
	ids := taskParamsOf(t).Entries
	titles = make([]string, 0, len(ids))
	for _, id := range ids {
		e, err := l.db.ReviewEntryByID(ctx, id)
		if err != nil {
			l.log.Warn("reading a download's entry", "task", t.ID, "entry", id, "err", err)
			continue
		}
		titles = append(titles, e.Title)
		switch e.Status {
		case reviewAsIs, reviewUnofficial, reviewApplied, reviewAutoApplied, reviewReverted:
			imported++
		}
	}
	return titles, imported
}

// itemCap is how many items one acquisition takes at most.
func (l *Ingest) itemCap() int { return cmp.Or(l.acquireItemCap, syncsource.MaxListed) }

// acquireSummary is an acquisition's summary with what its runs did: the
// titles of the review entries they opened, in order, how many of them are
// in the library by now, whether the listing was cut and at how many items,
// how many videos were held already and the titles of those skipped.
func (l *Ingest) acquireSummary(ctx context.Context, t *wdb.ToolTask) string {
	ctx = context.WithoutCancel(ctx)
	sum := map[string]any{}
	if t.Summary != "" {
		_ = json.Unmarshal([]byte(t.Summary), &sum)
	}
	p := taskParamsOf(t)
	titles, imported := l.openedEntries(ctx, t)
	sum["entries"], sum["truncated"] = titles, p.Truncated
	if p.Truncated {
		sum["limit"] = l.itemCap()
	}
	if imported > 0 {
		sum["imported"] = imported
	}
	if p.Known > 0 {
		sum["known"] = p.Known
	}
	if len(p.Skipped) > 0 {
		names := make([]string, 0, len(p.Skipped))
		for _, s := range p.Skipped {
			names = append(names, s.Title)
		}
		sum["skipped"] = names
	}
	return marshalJSON(sum)
}

// acquireFailure is how a run takes what stopped it: the source's failures
// go through sourceWait, letting others go first waits for them, one
// retrying cannot fix fails the task, and the rest are the drain's to wait
// out. A run the server stopped is left as it is.
func (l *Ingest) acquireFailure(ctx context.Context, t *wdb.ToolTask, err error) error {
	var fault *sourceFault
	switch {
	case ctx.Err() != nil:
		return err
	case errors.Is(err, errOthersFirst):
		if err := l.Tools.editTaskParams(ctx, t, func(p *toolTaskParams) { p.Asked = false }); err != nil {
			l.log.Warn("recording a download's turn", "task", t.ID, "err", err)
		}
		return &toolRetry{err: err, reason: waitOtherDownloads}
	case errors.As(err, &fault):
		return l.Tools.sourceWait(ctx, t, err)
	case errors.Is(err, errToolPermanent):
		return err
	case kindIsPermanent(KindOf(err)):
		return fmt.Errorf("%w: %w", errToolPermanent, err)
	}
	return err
}

// batchSkips is which failed items a batch goes on past.
type batchSkips int

const (
	// skipNone stops the batch at the first failure, but for a part the
	// listing asked for over a bot check and the source then refuses.
	skipNone batchSkips = iota
	// skipVerdicts goes on past a video the source will not deliver, one
	// that ran out its own time and one a sign-in wall held back, unless
	// the one before it met the wall too.
	skipVerdicts
	// skipFailures goes on past every single failure, so an undeliverable
	// video never starves the entries behind it. A throttle or a bot check
	// still stops the batch, and so does a passing failure right after
	// another: two in a row read as the link's or the bridge's trouble.
	skipFailures
)

// fetchAcquireBatch stages each item with the per-item quota and room
// checks, each fetch within its own bound, reporting task progress up to
// progressCap percent and what it is doing as it goes, and opens review
// entries for whatever arrived - even when a fetch failed or the run was
// stopped. A track with no album gets its entry as it stages, the tracks
// of an album once an item that is not the album's stages or the batch
// ends, and a listed book's parts once the batch ends. Each item staged
// and each entry opened is recorded in the task's params as it happens,
// and a later run skips what staged. An entry that fails to open
// stops the batch, as do the systemic checks (context, quota, staging
// room), whatever skips goes on past. So does letting others go first
// (errOthersFirst), between two albums and never in a book. An acquisition
// records each item it skips, and skips none over the server's own trouble.
// Returns the opened entry ids, how many files staged, how many items were
// skipped over their own errors, the batch-stopping fetch error, and the
// entry-opening error - separately, because the two mean different things to
// the caller's retry policy.
func (l *Ingest) fetchAcquireBatch(ctx context.Context, t *wdb.ToolTask, p toolTaskParams, provider source.Provider, items []acquireItem, listTitle string, uc *UserCtx, progressCap float64, skips batchSkips) (entryIDs []string, staged, skipped int, fetchErr, entriesErr error) {
	var (
		docs      []reviewTrackDoc
		rowByPath = map[string]string{}
		settled   = map[string]bool{}
		bound     = cmp.Or(l.acquireItemBound, acquireItemTimeout)
		// A book listed as several items is one book, whichever of its
		// parts a try stages.
		listedBook = isBookMedia(p.MediaType) && len(items) > 1
		listTotal  int
		began      = time.Now()
		tried      bool
		// The item tried before this one failed in passing.
		lastPassing bool
		// The item tried before this one, where it met a sign-in wall that
		// does not say why, and the wall. A warning about a video's content
		// answers so, and a bot check may: one video's among others that
		// download is its own, two in a row are the address's, which passes.
		// So it is recorded once what follows tells which.
		walled  *acquireItem
		wallErr error
	)
	acquiring := t.Type == taskTypeAcquire
	skip := func(s skippedItem) {
		if err := l.Tools.editTaskParams(ctx, t, func(q *toolTaskParams) {
			q.Skipped = sortSkipped(append(q.Skipped, s))
		}); err != nil {
			l.log.Warn("recording a skipped acquisition item", "task", t.ID, "item", s.Key, "err", err)
		}
	}
	settleWall := func() {
		if walled != nil {
			skip(skippedAs(*walled, wallErr, false))
			walled = nil
		}
	}
	if listedBook {
		listTotal = len(items)
	}
	// openNow opens the entries of ds as the batch goes, whatever stops
	// the run after.
	openNow := func(ds []reviewTrackDoc) error {
		keep := context.WithoutCancel(ctx)
		ids, err := l.openAcquireEntries(keep, t, p, ds, listTitle, rowByPath, false)
		l.recordAcquireEntries(keep, t, ids)
		entryIDs = append(entryIDs, ids...)
		return err
	}
	// What an earlier run staged is passed over below, the run's start having
	// opened its entry, and so is what the task leaves out. A book's part keeps
	// its place in the list by it.
	ran := taskParamsOf(t)
	for _, f := range ran.Fetched {
		settled[f.Key] = true
	}
	for _, s := range ran.Skipped {
		settled[s.Key] = true
	}
	for i, item := range items {
		key := item.key()
		if settled[key] {
			continue
		}
		if ctx.Err() != nil {
			fetchErr = ctx.Err()
			break
		}
		if tried && len(docs) == 0 && !listedBook && l.Tools.othersFirst(ctx, t, began) {
			fetchErr = errOthersFirst
			break
		}
		if uc.UploadQuotaBytes > 0 {
			used, err := l.db.UploadBytesInUse(ctx, t.UserID)
			if err == nil && used >= uc.UploadQuotaBytes {
				fetchErr = finalFailure(KindQuota, fmt.Sprintf("the pending-upload limit is full (%d bytes waiting for review)", uc.UploadQuotaBytes), nil)
				break
			}
		}
		// The same volume an upload session is checked against, asked
		// the only question this path can answer: an acquisition never
		// declares a size, so what it can refuse is starting an item
		// with no room left at all. Raised as it is rather than wrapped
		// permanent: a full disk and a database that would not answer
		// are both conditions that clear without the caller changing
		// anything, which is what a retryable task failure means.
		if err := l.checkStagingRoom(ctx, 0); err != nil {
			fetchErr = err
			break
		}
		title := cmp.Or(item.Title, p.SourceTitle)
		l.Tools.noteActivity(ctx, t.ID, func(a *ToolTaskActivity) {
			*a = ToolTaskActivity{Phase: activityDownloading, ItemsDone: i, ItemsTotal: len(items), ItemTitle: title, pctShare: progressCap}
		})
		tried = true
		itemCtx, cancel := withRunBound(ctx, bound)
		fetchCtx := pace.OnWait(itemCtx, func(d time.Duration) { extendRunBound(itemCtx, d) })
		doc, uploadID, err := l.fetchAcquireItem(fetchCtx, provider, t, p, item, i, listTotal, func(ev syncsource.FetchEvent) {
			l.Tools.noteSourceActivity(ctx, t.ID, func(a *ToolTaskActivity) { a.fetchEvent(ev) })
		})
		// Out of its own bound, the item is the video's trouble, not the
		// link's: a sync skips it rather than retrying the same hour.
		outOfBound := errors.Is(itemCtx.Err(), context.DeadlineExceeded)
		cancel()
		if err != nil {
			passing := !outOfBound && sourceTrouble(err)
			_, verdict := acquireReason(err)
			wall := skips == skipVerdicts && signInWalled(err)
			goOn := false
			switch skips {
			case skipNone:
				// A part asked for though its lookup met a bot check,
				// refused now as that lookup would have refused it: left
				// out as the listing leaves such a part out.
				goOn = item.leftOut != nil && (verdict || signInWalled(err))
			case skipVerdicts:
				goOn = outOfBound || verdict || wall && walled == nil
			case skipFailures:
				goOn = !(passing && (lastPassing || sourceThrottled(err)))
			}
			if _, sources := errors.AsType[*sourceFault](err); acquiring && !sources {
				// The server's own trouble, which says nothing of the video.
				goOn = false
			}
			if goOn && ctx.Err() == nil {
				skipped++
				lastPassing = passing
				l.log.Warn("skipping undeliverable acquisition item", "item", item.URL, "err", err)
				if acquiring {
					settleWall()
					if wall {
						walled, wallErr = &item, err
					} else {
						skip(skippedAs(item, err, outOfBound))
					}
				}
				continue
			}
			fetchErr = err
			break
		}
		lastPassing = false
		settleWall()
		rowByPath[doc.Path] = uploadID
		if t.Type == taskTypeAcquire && len(items) == 1 {
			// A lone video is named by what it carries once fetched.
			l.Tools.nameToolTask(ctx, t, firstNonEmpty(doc.Tags["TITLE"], item.Title))
		}
		if err := l.Tools.editTaskParams(ctx, t, func(q *toolTaskParams) {
			q.Fetched = append(q.Fetched, fetchedItem{Key: key, Upload: uploadID})
			q.ListTitle, q.ListURL, q.ListID = listTitle, p.ListURL, p.ListID
		}); err != nil {
			l.log.Warn("recording a staged acquisition item", "task", t.ID, "item", key, "err", err)
		}
		t.ProgressPct = float64(i+1) / float64(len(items)) * progressCap
		if uerr := l.db.UpdateToolTask(ctx, *t); uerr == nil {
			l.Tools.notifyToolTaskProgress(ctx, t.ID)
		}
		l.Tools.noteActivity(ctx, t.ID, func(a *ToolTaskActivity) { a.ItemsDone, a.BytesDone, a.BytesTotal = i+1, 0, 0 })
		// A book's parts wait for the batch's end to be one book.
		if listedBook {
			docs = append(docs, doc)
			continue
		}
		// An album's tracks run on while each names the album those before
		// it name (a playlist lists an album's tracks together), whoever it
		// credits, and an item that does not closes the run, which opens
		// now, split by artist as match.Cluster splits it. A track with no
		// album is a unit of its own (its own staging folder), so its entry
		// opens now too.
		if len(docs) > 0 && !joinsRun(docs, doc) {
			run := docs
			docs = nil
			if entriesErr = openNow(run); entriesErr != nil {
				break
			}
			if doc.Tags["ALBUM"] != "" && l.Tools.othersFirst(ctx, t, began) {
				// It begins the next album, which the next run fetches whole.
				l.giveBack(ctx, t, uc, uploadID)
				delete(rowByPath, doc.Path)
				fetchErr = errOthersFirst
				break
			}
		}
		if doc.Tags["ALBUM"] != "" {
			docs = append(docs, doc)
			continue
		}
		if entriesErr = openNow([]reviewTrackDoc{doc}); entriesErr != nil {
			break
		}
	}
	switch {
	case walled == nil || fetchErr != nil || entriesErr != nil:
	case len(rowByPath) > 0 || walled.leftOut != nil:
		// Others downloaded, or its lookup met the wall too.
		settleWall()
	default:
		fetchErr = wallErr
	}
	if len(rowByPath) == 0 {
		return nil, 0, skipped, fetchErr, nil
	}
	// Whatever stopped the batch, what staged gets its entries.
	ctx = context.WithoutCancel(ctx)
	l.Tools.noteActivity(ctx, t.ID, func(a *ToolTaskActivity) {
		*a = ToolTaskActivity{Phase: activityImporting, ItemsDone: a.ItemsDone, ItemsTotal: a.ItemsTotal, pctShare: a.pctShare}
	})
	// What gets no entry here gets it at the start of the next run, as
	// does all that waited when an entry failed to open mid-batch.
	if len(docs) > 0 && entriesErr == nil {
		ids, err := l.openAcquireEntries(ctx, t, p, docs, listTitle, rowByPath, listedBook)
		l.recordAcquireEntries(ctx, t, ids)
		entryIDs, entriesErr = append(entryIDs, ids...), err
	}
	if entriesErr != nil && fetchErr != nil {
		// Both halves failed; neither may vanish into the other.
		l.log.Warn("acquisition batch failed twice over", "fetch", fetchErr, "entries", entriesErr)
	}
	// A download the person removed meanwhile is no longer staged.
	batch := make(map[string]bool, len(rowByPath))
	for _, up := range rowByPath {
		batch[up] = true
	}
	staged = len(rowByPath)
	for _, f := range taskParamsOf(t).Fetched {
		if f.Dropped && batch[f.Upload] {
			staged--
		}
	}
	return entryIDs, staged, skipped, fetchErr, entriesErr
}

// giveBack forgets what a batch staged last, for the next run to fetch
// again. One the task cannot forget stays, and that run opens its entry.
func (l *Ingest) giveBack(ctx context.Context, t *wdb.ToolTask, uc *UserCtx, uploadID string) {
	err := l.Tools.editTaskParams(ctx, t, func(p *toolTaskParams) {
		p.Fetched = slices.DeleteFunc(p.Fetched, func(f fetchedItem) bool { return f.Upload == uploadID })
	})
	if err == nil {
		// Whatever stops the run: left staged, it would read as held.
		err = l.DeleteUpload(context.WithoutCancel(ctx), uc, uploadID)
	}
	if err != nil {
		l.log.Warn("giving back the first track of an album", "task", t.ID, "upload", uploadID, "err", err)
	}
}

// stillStaged counts the items a task staged that the person has not
// removed since.
func stillStaged(fetched []fetchedItem) int {
	n := 0
	for _, f := range fetched {
		if !f.Dropped {
			n++
		}
	}
	return n
}

// recordAcquireEntries adds the review entries a run opened to the task's.
func (l *Ingest) recordAcquireEntries(ctx context.Context, t *wdb.ToolTask, entryIDs []string) {
	if len(entryIDs) == 0 {
		return
	}
	if err := l.Tools.editTaskParams(ctx, t, func(p *toolTaskParams) { p.Entries = append(p.Entries, entryIDs...) }); err != nil {
		l.log.Warn("recording an acquisition's entries", "task", t.ID, "err", err)
	}
}

// openStrandedEntries opens the review entries of what an earlier run of
// the task staged and recorded but never gave an entry (a run that ended
// with the process, or a panic), so nothing a run skips as fetched is left
// without one; takes as the task's an entry a run opened and died before
// recording; marks an item whose upload the person removed since, so no run
// fetches it again; and forgets one whose staged file is gone, for a later run
// to fetch.
func (l *Ingest) openStrandedEntries(ctx context.Context, t *wdb.ToolTask) error {
	p := taskParamsOf(t)
	var (
		docs      []reviewTrackDoc
		rowByPath = map[string]string{}
		gone      = map[string]bool{}
		removed   = map[string]bool{}
		entry     toolTaskParams
		known     = map[string]bool{}
		adopted   []string
		// declined are the adopted entries to land unreviewed.
		declined []string
	)
	for _, id := range p.Entries {
		known[id] = true
	}
	for _, f := range p.Fetched {
		if f.Dropped {
			continue
		}
		row, err := l.db.UploadByID(ctx, f.Upload)
		if errors.Is(err, wdb.ErrNotFound) {
			removed[f.Key] = true
			continue
		}
		if err != nil {
			return err
		}
		if row.ReviewEntryID != "" {
			if !known[row.ReviewEntryID] {
				known[row.ReviewEntryID] = true
				adopted = append(adopted, row.ReviewEntryID)
				if !row.Identify {
					declined = append(declined, row.ReviewEntryID)
				}
			}
			continue
		}
		var doc reviewTrackDoc
		if row.State != uploadStaged || json.Unmarshal([]byte(row.TrackDoc), &doc) != nil || doc.Path != row.StagingPath {
			gone[f.Key] = true
			continue
		}
		if _, err := os.Stat(row.StagingPath); err != nil {
			gone[f.Key] = true
			continue
		}
		if len(docs) == 0 {
			entry = toolTaskParams{MediaType: row.MediaType, LibraryPID: row.LibraryPID, IdentifyDeclined: !row.Identify, AcceptBest: row.AcceptBest,
				ListURL: p.ListURL, ListID: p.ListID}
		}
		docs = append(docs, doc)
		rowByPath[doc.Path] = row.ID
	}
	// The run that opened them died before their import, which answers
	// at once for one that is no longer pending. Imported before they are
	// recorded, as a run's own are: a stop between the two adopts them
	// again.
	for _, id := range declined {
		l.importDeclinedEntry(context.WithoutCancel(ctx), id)
	}
	if len(gone) > 0 || len(removed) > 0 || len(adopted) > 0 {
		if len(adopted) > 0 {
			l.log.Info("taking an earlier run's unrecorded entries", "task", t.ID, "entries", len(adopted))
		}
		if err := l.Tools.editTaskParams(ctx, t, func(p *toolTaskParams) {
			p.Fetched = slices.DeleteFunc(p.Fetched, func(f fetchedItem) bool { return gone[f.Key] })
			for i := range p.Fetched {
				if removed[p.Fetched[i].Key] {
					p.Fetched[i].Dropped = true
				}
			}
			p.Entries = append(p.Entries, adopted...)
		}); err != nil {
			return err
		}
	}
	if len(docs) == 0 {
		return nil
	}
	l.log.Info("opening the review entries of an earlier run's downloads", "task", t.ID, "files", len(docs))
	book := !slices.ContainsFunc(docs, func(d reviewTrackDoc) bool { return d.ListPosition == 0 })
	ctx = context.WithoutCancel(ctx)
	entryIDs, err := l.openAcquireEntries(ctx, t, entry, docs, p.ListTitle, rowByPath, book)
	l.recordAcquireEntries(ctx, t, entryIDs)
	return err
}

// guardAcquireHost refuses source URLs pointing at private, loopback,
// link-local, or otherwise internal addresses, the same posture every
// other user-pointed fetch in the server takes. Today's one provider
// never dials the raw host at all (it extracts platform ids and talks
// to the platform's own endpoints), so this is defense in depth for
// the generic provider port, not the load-bearing control; a resolve
// check cannot stop DNS rebinding, which only a per-dial guard inside
// a provider's own client can. The private-feed-hosts flag opts LAN
// sources back in, matching the feed surface.
func (l *Ingest) guardAcquireHost(ctx context.Context, host string) error {
	if l.Podcasts.allowPrivateFeedHosts {
		return nil
	}
	// Stricter than the write-time courtesy check (hostResolvesPrivate)
	// over the same lookup: a name that does not resolve is refused here.
	ips, err := l.hostAddrs(ctx, host)
	if err != nil {
		return addressRefusal(reasonInvalidAddress, "the url's host does not resolve")
	}
	for _, ip := range ips {
		if privateIP(ip) || ip.IsMulticast() {
			return addressRefusal(reasonBlockedAddress, "the url points at a private or internal address")
		}
	}
	return nil
}

// reasonInvalidAddress is a link that is no web address the server can
// reach: not http or https, or a host that does not resolve.
const reasonInvalidAddress = "invalid-address"

// addressRefusal refuses a link for its address, naming the reason a
// client places it by.
func addressRefusal(reason, msg string) error {
	return &Error{Kind: KindInvalid, Msg: msg, Params: map[string]string{"reason": reason}}
}

// hasManagedDestination reports whether a managed library the caller
// can see accepts the given item kind, which is the precondition for
// importing an acquired or uploaded file (the catalog places files
// only into managed roots).
func (l *Ingest) hasManagedDestination(ctx context.Context, uc *UserCtx, kind model.Kind) (bool, error) {
	roots := l.Roots.libraryRoots()
	managed := make(map[string]bool, len(roots))
	for _, r := range roots {
		if r.Managed {
			managed[cleanRootPath(r.Path)] = true
		}
	}
	if len(managed) == 0 {
		return false, nil
	}
	libs, err := l.lib.Libraries(ctx)
	if err != nil {
		return false, classify(err)
	}
	for _, lib := range libs {
		if lib.DisplayRoot == "" || !managed[cleanRootPath(lib.DisplayRoot)] {
			continue
		}
		if lib.Media != "" && !lib.Media.Accepts(kind) {
			continue
		}
		if !uc.AllLibraries && !uc.Libraries[string(lib.PID)] {
			continue
		}
		return true, nil
	}
	return false, nil
}

// cleanRootPath normalizes a root path for comparison across the
// config and catalog spellings.
func cleanRootPath(p string) string {
	return strings.TrimSuffix(filepath.Clean(p), string(filepath.Separator))
}

// kindIsPermanent classifies service error kinds retrying cannot fix.
func kindIsPermanent(k ErrorKind) bool {
	switch k {
	case KindInvalid, KindNotFound, KindUnsupported, KindFormat, KindQuota:
		return true
	default:
		return false
	}
}

// acquireListing is the list an acquisition reads: its title, and the
// list's own address and id as its source gives them. music says it is a
// list of songs, each on its own, where an audiobook's is one book.
type acquireListing struct {
	title, url, id string
	music          bool
}

// acquireListed is a list as an acquisition's run read it, which the
// task's later runs go by (Tools.keepListing).
type acquireListed struct {
	items []acquireItem
	list  acquireListing
	cut   bool
}

// acquireList resolves the task's link to the source that reads it, its
// download list, the list itself and whether the source stopped listing
// at its own cap. A video is one item; a playlist or channel enumerates
// within the enumeration bound, reporting as it reads, and a failed
// listing is the answer. A list an earlier run of the task read is the
// answer as that run had it, the source not asked again. The items
// include, in place, those the listing left out. A source failure comes
// back as a sourceFault.
func (l *Ingest) acquireList(ctx context.Context, taskID string, p toolTaskParams) (provider source.Provider, items []acquireItem, list acquireListing, cut bool, err error) {
	provider, _, link, err := l.acquireOwner(p.URL, p.Playlist)
	if err != nil {
		return nil, nil, list, false, &sourceFault{err}
	}
	if cmp.Or(p.Shape, link.Shape) == syncsource.ShapeVideo {
		return provider, []acquireItem{{URL: p.URL, GUID: link.VideoID, alone: true}}, list, false, nil
	}
	if kept, ok := l.Tools.keptListing(taskID).(*acquireListed); ok {
		return provider, slices.Clone(kept.items), kept.list, kept.cut, nil
	}
	ctx, cancel := context.WithTimeout(ctx, toolRunTimeout)
	defer cancel()
	progress := l.Tools.listingActivity(ctx, taskID)
	list.music = !isBookMedia(p.MediaType)
	var leftOut []syncsource.LeftOut
	enumerate := provider.Enumerate
	if o, ok := provider.(onceEnumerator); ok {
		opts := syncsource.EnumerateOptions{Progress: progress, OnCut: func() { cut = true }}
		opts.OnLeftOut = func(e syncsource.LeftOut) { leftOut = append(leftOut, e) }
		enumerate = func(ctx context.Context, req source.Request) (*source.Enumeration, error) {
			return o.EnumerateOnce(ctx, req, opts)
		}
	}
	en, err := enumerate(ctx, source.Request{URL: p.URL})
	if err != nil {
		return nil, nil, list, false, &sourceFault{err}
	}
	if en.Feed == nil {
		return provider, nil, list, false, nil
	}
	items = make([]acquireItem, 0, len(en.Feed.Episodes)+len(leftOut))
	takeLeftOut := func(kept int) {
		for len(leftOut) > 0 && leftOut[0].After <= kept {
			e := leftOut[0]
			leftOut = leftOut[1:]
			items = append(items, acquireItem{Title: e.Title, URL: e.URL, GUID: e.ID, at: len(items), leftOut: e.Err})
		}
	}
	for i, ep := range en.Feed.Episodes {
		takeLeftOut(i)
		if ep.EnclosureURL == "" {
			continue
		}
		items = append(items, acquireItem{Title: ep.Title, URL: ep.EnclosureURL, GUID: ep.GUID, at: len(items)})
	}
	takeLeftOut(len(en.Feed.Episodes))
	list.title, list.url, list.id = strings.TrimSpace(en.Feed.Title), en.Feed.Link, en.SourceID
	l.Tools.keepListing(taskID, &acquireListed{items: slices.Clone(items), list: list, cut: cut})
	return provider, items, list, cut, nil
}

// fetchAcquireItem downloads one item into upload staging with the
// crash-safe write discipline and records its upload session, telling
// onEvent what the fetch does and then that it imports what arrived. A
// listTotal is a book part's list, of which the item is index.
func (l *Ingest) fetchAcquireItem(ctx context.Context, provider source.Provider, t *wdb.ToolTask, p toolTaskParams, item acquireItem, index, listTotal int, onEvent func(syncsource.FetchEvent)) (reviewTrackDoc, string, error) {
	uploadID := "up-" + ulid.Make().String()
	dir := filepath.Join(l.stagingDir, uploadID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return reviewTrackDoc{}, "", err
	}
	tmp := filepath.Join(dir, "download.part")
	f, err := os.Create(tmp)
	if err != nil {
		return reviewTrackDoc{}, "", err
	}
	// WaxDeck drives the acquisition fetch directly, not through the WaxBin
	// facade, so the acquisition's options ride a WaxDeck-owned capability
	// rather than the source.FetchRequest port.
	freq := source.FetchRequest{URL: item.URL}
	var res *source.FetchResult
	if af, ok := provider.(acquireFetcher); ok {
		// Downloading from the call.
		onEvent(syncsource.FetchEvent{Phase: activityDownloading})
		res, err = af.FetchWith(ctx, freq, f, syncsource.FetchOptions{Format: p.Format, Music: p.MediaType == "music", OnEvent: onEvent})
	} else {
		res, err = provider.Fetch(ctx, freq, f)
	}
	if err != nil {
		err = &sourceFault{err}
	} else {
		onEvent(syncsource.FetchEvent{Phase: activityImporting})
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		if sf, serr := os.Open(tmp); serr == nil {
			_ = sf.Sync()
			sf.Close()
		}
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return reviewTrackDoc{}, "", err
	}

	name := acquireFileName(item.Title, res.ContentType, index)
	final := filepath.Join(dir, name)
	if err := os.Rename(tmp, final); err != nil {
		_ = os.RemoveAll(dir)
		return reviewTrackDoc{}, "", err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}

	doc := reviewTrackDoc{
		Path:       final,
		Title:      firstNonEmpty(item.Title, strings.TrimSuffix(name, filepath.Ext(name))),
		SourceType: provider.SourceType(),
		SourceURL:  item.URL,
	}
	if listTotal > 0 {
		doc.ListPosition, doc.ListTotal = index+1, listTotal
	}
	// The provider embeds the source metadata; read it back so the
	// identify pipeline and the review diff see what the file carries.
	var length time.Duration
	if tags, dur, err := parseFileTags(ctx, final); err == nil {
		doc.Tags = tags
		doc.Title = firstNonEmpty(tags["TITLE"], doc.Title)
		doc.Artist = stagedArtist(tags)
		doc.TrackNo = match.ParseOrdinal(tags["TRACKNUMBER"])
		length = dur
	}
	fp, _, fpSecs := l.fingerprintFile(ctx, final, length)
	doc.Fingerprint = fp
	doc.DurationMS = cmp.Or(length.Milliseconds(), int64(fpSecs)*1000)

	now := time.Now()
	row := wdb.Upload{
		ID:            uploadID,
		UserID:        t.UserID,
		FileName:      name,
		SizeBytes:     res.Bytes,
		ReceivedBytes: res.Bytes,
		MediaType:     p.MediaType,
		LibraryPID:    p.LibraryPID,
		State:         uploadStaged,
		StagingPath:   final,
		// Carried even though this path opens its own entries: an unset
		// field writes 0, so the row would read "declined" later.
		Identify:     !p.IdentifyDeclined,
		AcceptBest:   p.AcceptBest,
		CreatedAtNS:  now.UnixNano(),
		ReceivedAtNS: now.UnixNano(),
		ExpiresAtNS:  now.Add(l.uploadRetention).UnixNano(),
		// What the entry would hold, for a run that opens it later.
		TrackDoc: marshalJSON(doc),
	}
	if err := l.db.InsertUpload(ctx, row); err != nil {
		_ = os.RemoveAll(dir)
		return reviewTrackDoc{}, "", err
	}
	// Every download feeds the playlist-sync map, manual
	// acquisitions included: what a video became in the library is a
	// fact about the library, and whoever can see it need not download
	// the video again.
	if item.GUID != "" {
		if err := l.db.PutPlaylistSourceMapPending(ctx, string(provider.SourceType()), item.GUID, t.UserID, uploadID, time.Now().UnixNano()); err != nil {
			l.log.Warn("recording source map row", "entry", item.GUID, "err", err)
		}
	}
	l.emitUserEvent(ctx, t.UserID, eventUpload, uploadID)
	return doc, uploadID, nil
}

// stagedArtist is the artist a staged file's track shows once it lands:
// a repeated ARTIST joined as the catalog joins a stated list, else the
// one ARTIST as it stands.
func stagedArtist(tags map[string]string) string {
	if artists := stagedArtists(tags); len(artists) > 1 {
		return identity.JoinCredits(artists)
	}
	return tags["ARTIST"]
}

// suggestedQueryFor reads the artist and title a loose acquisition's
// source title is judged as (match.SuggestedQuery: upload notes dropped,
// what names the recording kept, where the search asks for the song
// alone), so the review surface can offer it as a starting point rather
// than making somebody retype a video title they can see.
//
// Single-file units only. An album-shaped unit arrived with real ALBUM
// and ARTIST tags, so a guess derived from one member's title would be
// worse than what is already there - and the derivation is built for
// exactly the shape a lone video has.
func suggestedQueryFor(mediaType string, unit match.Unit) *reviewOverride {
	// Music only: identification never runs for anything else, so an
	// episode title would be split into a performer nobody can search.
	if mediaType != "music" || len(unit.Tracks) != 1 {
		return nil
	}
	artist, title, ok := match.SuggestedQuery(unit.Tracks[0])
	if !ok {
		return nil
	}
	s := reviewOverride{Artist: artist, Title: title}
	if s.empty() {
		return nil
	}
	return &s
}

// joinsRun reports whether doc, a staged track, belongs to the album the
// run's tracks name, read by the album alone: a download carries no album
// artist, so the track artist Cluster would key it on changes at every
// duet or guest credit.
func joinsRun(run []reviewTrackDoc, doc reviewTrackDoc) bool {
	return match.OneAlbum(acquireTracks(append(slices.Clip(run), doc)))
}

// acquireTracks is the staged docs as the matcher's tracks.
func acquireTracks(docs []reviewTrackDoc) []match.Track {
	tracks := make([]match.Track, 0, len(docs))
	for _, d := range docs {
		tags := d.Tags
		if tags == nil {
			tags = map[string]string{}
		}
		tracks = append(tracks, match.Track{
			Path: d.Path, Tags: tags, DurationSec: float64(d.DurationMS) / 1000,
		})
	}
	return tracks
}

// openAcquireEntries groups the staged files into album units and
// opens one review entry per unit, linking the upload sessions. An
// audiobook listed as several items (book) is one book, in list order,
// titled by the list.
func (l *Ingest) openAcquireEntries(ctx context.Context, t *wdb.ToolTask, p toolTaskParams, docs []reviewTrackDoc, listTitle string, rowByPath map[string]string, book bool) ([]string, error) {
	tracks := acquireTracks(docs)
	docByPath := make(map[string]reviewTrackDoc, len(docs))
	for _, d := range docs {
		docByPath[d.Path] = d
	}
	units := []match.Unit{{Tracks: tracks}}
	if !book {
		units = match.Cluster(tracks)
	}
	var entryIDs []string
	for _, unit := range units {
		id, err := l.openAcquireUnit(ctx, t, p, unit, docByPath, listTitle, rowByPath, book)
		if err != nil {
			return entryIDs, err
		}
		if id == "" {
			continue
		}
		entryIDs = append(entryIDs, id)
		if p.IdentifyDeclined {
			// After the links, so settling can find the sessions.
			l.importDeclinedEntry(ctx, id)
		}
	}
	return entryIDs, nil
}

// openAcquireUnit opens one unit's review entry, linking its downloads. A
// download the person removed while the run went on is left out, marked so
// no later run fetches it again, and a unit left with none opens nothing.
func (l *Ingest) openAcquireUnit(ctx context.Context, t *wdb.ToolTask, p toolTaskParams, unit match.Unit, docByPath map[string]reviewTrackDoc, listTitle string, rowByPath map[string]string, book bool) (string, error) {
	for len(unit.Tracks) > 0 {
		unitDocs := make([]reviewTrackDoc, 0, len(unit.Tracks))
		var uploadIDs []string
		for _, tr := range unit.Tracks {
			d := docByPath[tr.Path]
			unitDocs = append(unitDocs, d)
			if id := rowByPath[d.Path]; id != "" {
				uploadIDs = append(uploadIDs, id)
			}
		}
		first := unitDocs[0]
		entry := wdb.ReviewEntry{
			Kind:       reviewKindImport,
			MediaType:  p.MediaType,
			Origin:     reviewOriginAcquire,
			LibraryPID: p.LibraryPID,
			UploadedBy: t.UserID,
			Title:      firstNonEmpty(first.Tags["ALBUM"], first.Title),
			Artist:     firstNonEmpty(first.Tags["ALBUMARTIST"], first.Artist),
		}
		payload := reviewPayload{
			Tracks: unitDocs, Suggested: suggestedQueryFor(p.MediaType, unit), List: listTitle,
			AcceptBest: p.AcceptBest,
		}
		if book {
			entry.ID = newReviewID()
			entry.Title = bookUnitTitle(nil, unitDocs, listTitle, entry.ID)
			payload.ListURL, payload.ListID = p.ListURL, p.ListID
		}
		id, err := l.openLinkedReviewEntry(ctx, entry, payload, !p.IdentifyDeclined, uploadIDs)
		var gone *wdb.UnlinkableUploadError
		if !errors.As(err, &gone) {
			return id, err
		}
		kept := slices.DeleteFunc(slices.Clone(unit.Tracks), func(tr match.Track) bool { return rowByPath[tr.Path] == gone.UploadID })
		if len(kept) == len(unit.Tracks) {
			return "", err
		}
		l.log.Info("leaving a removed download out of its entry", "task", t.ID, "upload", gone.UploadID)
		if err := l.Tools.editTaskParams(ctx, t, func(p *toolTaskParams) {
			for i := range p.Fetched {
				if p.Fetched[i].Upload == gone.UploadID {
					p.Fetched[i].Dropped = true
				}
			}
		}); err != nil {
			l.log.Warn("recording a removed download", "task", t.ID, "upload", gone.UploadID, "err", err)
		}
		unit.Tracks = kept
	}
	return "", nil
}

// acquireFileName builds a safe staged file name from the source title
// and the delivered content type.
func acquireFileName(title, contentType string, index int) string {
	base := strings.Map(func(r rune) rune {
		switch {
		case r == '/' || r == '\\' || r == 0:
			return '-'
		case r < 0x20:
			return -1
		default:
			return r
		}
	}, strings.TrimSpace(title))
	base = truncateUTF8(base, 120)
	if base == "" || base == "." || base == ".." {
		base = fmt.Sprintf("acquired-%02d", index+1)
	}
	ext := "m4a"
	ct := contentType
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	switch strings.TrimSpace(strings.ToLower(ct)) {
	case "audio/opus":
		ext = "opus"
	case "audio/ogg", "application/ogg":
		ext = "ogg"
	case "audio/mpeg", "audio/mp3":
		ext = "mp3"
	case "audio/mp4", "audio/aac", "audio/x-m4a":
		ext = "m4a"
	case "audio/flac", "audio/x-flac":
		ext = "flac"
	case "audio/webm", "video/webm":
		ext = "webm"
	case "audio/x-matroska", "video/x-matroska":
		ext = "mka"
	}
	return base + "." + ext
}

// parseFileTags reads a file's embedded tags as the engine's canonical
// map; a parse failure just yields no tags.
func parseFileTags(ctx context.Context, path string) (map[string]string, time.Duration, error) {
	doc, err := waxlabel.ParseFile(ctx, path)
	if err != nil {
		return nil, 0, err
	}
	return flatTags(doc), doc.Properties().Duration(), nil
}
