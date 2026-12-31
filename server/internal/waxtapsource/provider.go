// Package waxtapsource implements WaxBin's source.Provider over WaxTap, so a
// YouTube channel or playlist can be subscribed and synced like a podcast feed.
// Enumerate maps a channel/playlist listing to a model.Feed, and looks again
// at entries that were live or refused for now when listed; Fetch downloads one
// video's audio through WaxTap, and Resolve is the cheap identity probe. The
// provider is injected into WaxBin via waxbin.Options.SourceProviders; nothing in
// this package touches WaxBin's store directly.
package waxtapsource

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"
	"github.com/colespringer/waxbin/waxerr"
	waxtap "github.com/colespringer/waxtap/v3"

	"github.com/colespringer/waxdeck/server/internal/pace"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// enrichLimit caps the per-video metadata lookups made during one enumeration.
// Full metadata costs two fetches per video, so only the newest new entries are
// enriched; older entries keep the basic listing fields.
const enrichLimit = 25

// Config configures a Provider.
type Config struct {
	// WorkDir is the scratch directory for in-flight downloads before they are
	// streamed to the caller. Required; created if absent.
	WorkDir string

	// SealBaseURL, when set, points at a WaxSeal-style sidecar that mints PO
	// tokens and attested player contexts. WaxTap then asks it first for a
	// download's stream and goes on to its own clients where it fails; a
	// lookup, the one before each download included, asks those clients.
	// SealAPIKey is the optional X-API-Key header value for that sidecar.
	SealBaseURL string
	SealAPIKey  string

	// SponsorBlock lists SponsorBlock category names (such as "sponsor",
	// "selfpromo") to cut from downloaded audio. Empty disables cutting.
	SponsorBlock []string

	// EmbedThumbnail and EmbedMetadata ask WaxTap to embed the video thumbnail
	// and basic tags into the downloaded file when the container supports it.
	EmbedThumbnail bool
	EmbedMetadata  bool

	// MaxItems caps the entries returned by one enumeration (0 =
	// syncsource.MaxListed).
	MaxItems int

	// Pacer holds the audio to the server's download limit; nil holds
	// nothing back.
	Pacer *pace.Pacer

	// Pending holds the entries a subscription's listing passed over while
	// they were live, upcoming or refused for now, or could not place, for
	// later polls to look at again. Nil disables the second look.
	Pending PendingLive

	// Logger receives structured logs; nil discards them.
	Logger *slog.Logger
}

// PendingLive stores the entries Enumerate passed over while they were live,
// upcoming, refused for now or without their place in the list, keyed by the
// listing's playlist id.
// *db.DB implements it, and owns the horizon: an entry a listing last
// showed so longer ago than that is no longer listed, and a sweep outside
// the provider deletes it.
type PendingLive interface {
	// YouTubePending lists one playlist's held ids at nowNS, least
	// recently probed first, leaving out those past the horizon.
	YouTubePending(ctx context.Context, sourceID string, nowNS int64) ([]string, error)
	// RememberYouTubePending holds ids a listing passed over at nowNS.
	// One already held takes the sighting, which restarts its horizon,
	// and keeps its probe stamp.
	RememberYouTubePending(ctx context.Context, sourceID string, ids []string, nowNS int64) error
	// MarkYouTubePendingProbed stamps a look that left an id held.
	MarkYouTubePendingProbed(ctx context.Context, sourceID, videoID string, nowNS int64) error
	// HandOverYouTubePending marks ids handed to the catalog under
	// token, 0 for not; they stay held until confirmed.
	HandOverYouTubePending(ctx context.Context, sourceID string, ids []string, token int64) error
	// ConfirmYouTubePending drops the ids handed over under token.
	ConfirmYouTubePending(ctx context.Context, sourceID string, token int64) error
	// ForgetYouTubePending drops ids from one playlist's held set.
	ForgetYouTubePending(ctx context.Context, sourceID string, ids []string) error
}

// tap is the narrow slice of *waxtap.Client the provider uses. Tests inject a
// fake; New wires the real client.
type tap interface {
	Enumerate(ctx context.Context, url string, opts waxtap.EnumerateOptions) (*waxtap.Playlist, error)
	Info(ctx context.Context, url string, depth waxtap.InfoDepth, opts ...waxtap.ReadOption) (*waxtap.Video, error)
	Download(ctx context.Context, req waxtap.Request) (*waxtap.Result, error)
}

var _ tap = (*waxtap.Client)(nil)

// Provider is a WaxBin source.Provider for model.SourceYouTube. It is safe for
// concurrent use.
type Provider struct {
	tap        tap
	cfg        Config
	log        *slog.Logger
	categories []waxtap.Category       // SponsorBlock cut categories; empty = no cut
	held       syncsource.HeldEpisodes // nil until AskCatalog
	asked      sync.Map                // the listedVideo keys a lookup refused, which beyond passes over
	ageless    sync.Map                // when each channel's list was last read whole and told no ages
	now        func() time.Time
}

// listedVideo is one video of one playlist.
type listedVideo struct{ playlist, video string }

var (
	_ source.Provider         = (*Provider)(nil)
	_ syncsource.CatalogAsker = (*Provider)(nil)
)

// tapTimeouts are the CLI's.
var tapTimeouts = waxtap.Timeouts{
	Extraction:   45 * time.Second,
	Resolve:      30 * time.Second,
	WebContext:   60 * time.Second,
	SponsorBlock: 10 * time.Second,
	Stall:        30 * time.Second,
}

// New builds a Provider over a real WaxTap client.
func New(cfg Config) (*Provider, error) {
	if strings.TrimSpace(cfg.WorkDir) == "" {
		return nil, errors.New("waxtapsource: Config.WorkDir is required")
	}
	if err := os.MkdirAll(cfg.WorkDir, 0o755); err != nil {
		return nil, fmt.Errorf("waxtapsource: creating work dir: %w", err)
	}
	categories, err := parseCategories(cfg.SponsorBlock)
	if err != nil {
		return nil, err
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	opts, err := tapOptions(cfg, log)
	if err != nil {
		return nil, err
	}
	client, err := waxtap.New(opts)
	if err != nil {
		return nil, fmt.Errorf("waxtapsource: waxtap client: %w", err)
	}
	return newProvider(client, cfg, log, categories), nil
}

// tapOptions is the WaxTap client cfg asks for. No client is forced beside
// a sidecar: WaxTap asks it for a download's context first, and its own
// clients, which need no sidecar, deliver where that fails.
func tapOptions(cfg Config, log *slog.Logger) (waxtap.Options, error) {
	opts := waxtap.Options{
		HTTPClient: tapClient(cfg.Pacer, http.DefaultTransport),
		Logger:     log,
		TempDir:    cfg.WorkDir,
		Timeouts:   tapTimeouts,
	}
	if cfg.SealBaseURL == "" {
		return opts, nil
	}
	pot, err := waxtap.NewSidecarPOTokenProvider(cfg.SealBaseURL, waxtap.WithSidecarAPIKey(cfg.SealAPIKey))
	if err != nil {
		return opts, fmt.Errorf("waxtapsource: PO-token sidecar: %w", err)
	}
	pcp, err := waxtap.NewSidecarPlayerContextProvider(cfg.SealBaseURL, waxtap.WithSidecarAPIKey(cfg.SealAPIKey))
	if err != nil {
		return opts, fmt.Errorf("waxtapsource: player-context sidecar: %w", err)
	}
	opts.POTokenProvider, opts.PlayerContextProvider = pot, pcp
	return opts, nil
}

// tapClient is WaxTap's default client, a cookie jar over base, with the audio
// alone held to the download limit. Pages, the player script and lookups have
// deadlines of their own that a low limit would run out.
func tapClient(pacer *pace.Pacer, base http.RoundTripper) *http.Client {
	jar, _ := cookiejar.New(nil) // answers no error
	return &http.Client{Jar: jar, Transport: pacer.Transport(base, isAudio)}
}

// isAudio reports whether r asks for a video's audio, which YouTube serves
// from hosts of its own.
func isAudio(r *http.Request) bool {
	return strings.HasSuffix(strings.ToLower(r.URL.Hostname()), ".googlevideo.com")
}

// newProvider assembles a Provider over any tap, applying config defaults. It is
// the seam tests use to inject a fake client.
func newProvider(t tap, cfg Config, log *slog.Logger, categories []waxtap.Category) *Provider {
	if cfg.MaxItems <= 0 {
		cfg.MaxItems = syncsource.MaxListed
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Provider{tap: t, cfg: cfg, log: log, categories: categories, now: time.Now}
}

// parseCategories validates SponsorBlock category names against WaxTap's
// vocabulary so a typo fails at construction, not silently at cut time.
func parseCategories(names []string) ([]waxtap.Category, error) {
	if len(names) == 0 {
		return nil, nil
	}
	out := make([]waxtap.Category, 0, len(names))
	for _, name := range names {
		c := waxtap.Category(name)
		if !c.Valid() {
			return nil, fmt.Errorf("waxtapsource: unknown SponsorBlock category %q", name)
		}
		out = append(out, c)
	}
	return out, nil
}

// SourceType reports youtube: shows with that source type are dispatched here.
func (p *Provider) SourceType() model.SourceType { return model.SourceYouTube }

// identityKey derives the stable show identity from the provider-native
// playlist id (a channel URL resolves to its uploads playlist, whose id is
// derived from the UC channel id, so it is equally stable).
func identityKey(playlistID string) string { return "youtube:" + playlistID }

// watchURL is the canonical enclosure URL for one video.
func watchURL(videoID string) string { return "https://www.youtube.com/watch?v=" + videoID }

// playlistURL is a list's own address, which a channel's uploads list has
// too.
func playlistURL(playlistID string) string {
	return "https://www.youtube.com/playlist?list=" + url.QueryEscape(playlistID)
}

// Resolve probes the channel/playlist identity with a one-item enumeration.
func (p *Provider) Resolve(ctx context.Context, req source.Request) (*source.Resolved, error) {
	pl, err := p.tap.Enumerate(ctx, req.URL, waxtap.EnumerateOptions{MaxItems: 1})
	if err != nil {
		return nil, sourceErr(ctx, "waxtapsource.Resolve", err)
	}
	return &source.Resolved{
		IdentityKey: identityKey(pl.ID),
		SourceID:    pl.ID,
		SourceType:  model.SourceYouTube,
		Title:       pl.Title,
	}, nil
}

// AskCatalog implements syncsource.CatalogAsker for subscriptions'
// listings.
func (p *Provider) AskCatalog(held syncsource.HeldEpisodes) { p.held = held }

// Enumerate lists a channel or playlist for a subscription's poll, enriching
// at most enrichLimit new entries. The ETag is the cursor plus the token of
// any second-look hand-over, which the catalog returns only once stored.
//
// The catalog takes a listed entry as an update, so one listed bare is left
// out when the catalog holds it, or it would blank what an earlier lookup
// said. So is a bare one below an entry it holds, which an earlier listing
// passed over, and any that has come to a playlist, which beyond looks up.
//
// What was not looked up is dated by the age the list says, as dating has it.
//
// The LastModified is what the show's last listing had of its list (mark), for
// beyond to tell what is new from what was there and out of reach.
func (p *Provider) Enumerate(ctx context.Context, req source.Request) (*source.Enumeration, error) {
	return p.enumerate(ctx, req, p.cfg.Pending, p.held, syncsource.EnumerateOptions{})
}

// EnumerateOnce is Enumerate for a one-shot read such as an acquisition.
// It leaves the second look's held entries alone: a lookup there would
// hand an aired premiere to the one-shot reader and forget it before the
// subscription saw it. The listing reports its pages and lookups to
// opts.Progress, to opts.OnCut that it stopped at the cap, and to
// opts.OnLeftOut each entry it leaves out.
func (p *Provider) EnumerateOnce(ctx context.Context, req source.Request, opts syncsource.EnumerateOptions) (*source.Enumeration, error) {
	return p.enumerate(ctx, req, nil, nil, opts)
}

func (p *Provider) enumerate(ctx context.Context, req source.Request, pending PendingLive, held syncsource.HeldEpisodes, eo syncsource.EnumerateOptions) (*source.Enumeration, error) {
	lastSeen, receipt := splitETag(req.ETag)
	opts := enrichedOptions(pastCap(p.cfg.MaxItems), enrichLimit)
	opts.OnProgress, opts.OnEnrichProgress = eo.Progress.OnPage, eo.Progress.OnLookup
	stopped := false // at the last entry seen, with all below it unread
	if lastSeen != "" {
		opts.Stop = func(id string) bool {
			stopped = stopped || id == lastSeen
			return stopped
		}
	}
	pl, err := p.tap.Enumerate(ctx, req.URL, opts)
	if err != nil {
		return nil, sourceErr(ctx, "waxtapsource.Enumerate", err)
	}
	// Counted before the live and undeliverable entries drop out, as the
	// playlist snapshot counts its cut; a poll that met its last-seen
	// entry stopped there, which is no cap.
	cut := keepCap(pl, p.cfg.MaxItems)
	if err := pageFailed(pl, cut); err != nil {
		return nil, sourceErr(ctx, "waxtapsource.Enumerate", err)
	}
	if cut && eo.OnCut != nil && lastSeen == "" {
		eo.OnCut()
	}

	feed := &model.Feed{Title: pl.Title, Author: pl.Author, Link: playlistURL(pl.ID)}
	// The newest entry with a video lends the feed its image, which a live
	// one at the top is not.
	lend := func(v *waxtap.Video) {
		if feed.ImageURL == "" && v != nil {
			feed.ImageURL = v.CoverURL()
		}
	}
	leftOut := func(e waxtap.PlaylistEntry, why error) {
		if eo.OnLeftOut != nil {
			eo.OnLeftOut(syncsource.LeftOut{ID: e.VideoID, Title: e.Title, URL: watchURL(e.VideoID), After: len(feed.Episodes), Err: why})
		}
	}
	failures, wholesale := p.enrichFailures(pl)
	if wholesale {
		p.log.Warn("every youtube entry the budget reached was refused; keeping the pass unenriched", "refused", len(failures))
	}
	// A playlist is in whatever order its owner keeps, so a poll looks for new
	// videos in all of it. A channel's is read whole where listings go further
	// than its last did, and where that told no ages.
	poll, playlist := lastSeen != "", !syncsource.IsChannel(identityKey(pl.ID))
	now := p.now()
	was := markOf(req.LastModified)
	whole := poll && (playlist || was.reach != p.cfg.MaxItems || !was.ages && p.wantsAges(pl.ID, now))
	bare := func(e waxtap.PlaylistEntry) bool { return e.Video == nil }
	var known map[string]syncsource.HeldEpisode
	read := req.LastModified
	ask := func() error {
		show, err := held(ctx, identityKey(pl.ID))
		if err != nil {
			return &syncsource.LocalError{Err: err}
		}
		if show != nil {
			known, read = show.Episodes, show.LastModified
		}
		return nil
	}
	if held != nil && (whole || len(pl.Entries) > 0) {
		if err := ask(); err != nil {
			return nil, err
		}
	}
	follow := !poll && len(known) == 0
	deferred, old := false, false
	listed := make(listings, len(pl.Entries))
	for i := range pl.Entries {
		entry := pl.Entries[i]
		_, have := known[entry.VideoID]
		old = old || have
		if liveEntry(entry) {
			// It cannot download until the broadcast ends; see the cursor below.
			p.log.Debug("skipping live youtube entry", "video", entry.VideoID, "live", entry.LiveStatus.String())
			listed.note(entry.VideoID, listedNotYet)
			leftOut(entry, liveReason(entry))
			continue
		}
		if ferr, ok := failures[entry.Index]; ok {
			switch {
			case liveVerdict(ferr):
				// Listed as an ordinary video but live or not started by its
				// lookup: a stream that began and ended between two polls, or
				// one whose recording is still processing. Not yet rather
				// than never, so it goes to the second look as a live one
				// does.
				p.log.Debug("holding youtube entry its lookup found live", "video", entry.VideoID, "err", ferr)
				listed.note(entry.VideoID, listedNotYet)
				leftOut(entry, ferr)
				continue
			case wholesale || errors.Is(ferr, waxtap.ErrTemporarilyUnavailable):
				// Not a verdict about this video: enrichment ran out of
				// budget before a fresh identity could settle it, or the
				// whole pass was refused (see enrichFailures). The entry
				// is cataloged unenriched - it keeps the listing's title and
				// duration, which is what the basic page already gave - and
				// the pass carries on, because the entries after it were
				// asked about under the same rotation.
				deferred = true
				p.log.Info("youtube metadata deferred; entry left unenriched",
					"video", entry.VideoID, "err", ferr)
			case isSkipClass(ferr):
				// The video exists but cannot be delivered (members-only,
				// geo-blocked, removed, ...). Cataloging it would create an
				// episode that can never download, so leave it out and move
				// on, for good only on a settled verdict.
				p.log.Warn("skipping unavailable youtube entry", "video", entry.VideoID, "err", ferr)
				if settledVerdict(ferr) {
					listed.note(entry.VideoID, listedSettled)
				} else {
					listed.note(entry.VideoID, listedNotYet)
				}
				if playlist && held != nil {
					p.asked.Store(listedVideo{pl.ID, entry.VideoID}, true)
				}
				leftOut(entry, ferr)
				continue
			default:
				return nil, sourceErr(ctx, "waxtapsource.Enumerate", ferr)
			}
		}
		if _, twice := listed[entry.VideoID]; held != nil && bare(entry) && (old || twice || playlist && !follow) {
			continue
		}
		feed.Episodes = append(feed.Episodes, episodeOf(entry.VideoID, entry.Title, entry.Duration, entry.Video))
		lend(entry.Video)
		if entry.Video != nil {
			listed.note(entry.VideoID, listedCataloged)
		} else {
			listed.note(entry.VideoID, listedBare)
		}
	}

	// The newest listed id, even if enrichment dropped that entry: the cursor
	// tracks what was seen, not what was cataloged. A live or upcoming entry
	// is not seen yet, so one at the top is listed again next poll; one
	// below a newer upload is left to the second look.
	etag := lastSeen
	for _, e := range pl.Entries {
		if !liveEntry(e) {
			etag = e.VideoID
			break
		}
	}
	var handover int64
	// What is stored stands until a poll has read as much of the list as one
	// reads.
	lastModified := read
	var found []airedEntry
	var older []waxtap.PlaylistEntry
	list := pl.Entries         // as far as the poll reads it
	quiet := map[string]bool{} // what the poll brings that is no news
	tell := func(id string) {
		quiet[id] = true
		syncsource.TellBacklog(ctx, id)
	}
	switch {
	case held == nil:
	case follow:
		lastModified = p.markFor(pl, cut).String()
	case whole && known != nil:
		more, err := p.beyond(ctx, req.URL, known, listed, read, !deferred)
		if err != nil {
			p.log.Warn("reading the rest of a youtube list", "playlist", pl.ID, "err", err)
			// The poll's own listing tells of another order too where it did
			// not end at the last video the show saw.
			_, turned := markOf(read).since(pl.Entries)
			more = rest{reached: read, turned: turned && len(pl.Entries) >= p.cfg.MaxItems}
		} else if !playlist && !markOf(more.reached).ages {
			p.ageless.Store(pl.ID, now)
		}
		found, older, lastModified = more.found, more.older, more.reached
		if more.entries != nil {
			list, stopped = more.entries, false
		}
		if more.turned {
			for _, ep := range feed.Episodes {
				tell(ep.GUID)
			}
		}
	}
	if pending != nil {
		// A subscribe or a re-add is no poll, and a throttled listing says a
		// lookup would only be refused too: both leave the lookups to a poll
		// that follows, whose sync then auto-downloads what they find.
		lookups := req.ETag != "" && !deferred
		aired, token, err := p.secondLook(ctx, pending, pl.ID, listed, receipt, lookups)
		if err != nil {
			return nil, sourceErr(ctx, "waxtapsource.Enumerate", err)
		}
		handover = token
		found = append(found, aired...)
	}
	if held != nil && known == nil && len(found) > 0 {
		if err := ask(); err != nil {
			return nil, err
		}
	}
	var newest time.Time // of what the catalog holds
	for _, h := range known {
		if h.Published.After(newest) {
			newest = h.Published
		}
	}
	// After the listing's own entries, so those lend the image first, and
	// then the newest of these, unless the catalog holds a newer one.
	dateOf := func(a airedEntry) time.Time {
		if a.video.PublishDate.IsZero() && !a.older {
			return now
		}
		return a.video.PublishDate
	}
	slices.SortStableFunc(found, func(a, b airedEntry) int { return dateOf(b).Compare(dateOf(a)) })
	for i, a := range found {
		feed.Episodes = append(feed.Episodes, episodeOf(a.id, "", 0, a.video))
		if a.older {
			tell(a.id)
		}
		if i == 0 && !dateOf(a).Before(newest) {
			lend(a.video)
		}
	}
	for _, e := range older {
		if slices.ContainsFunc(found, func(a airedEntry) bool { return a.id == e.VideoID }) {
			continue
		}
		feed.Episodes = append(feed.Episodes, episodeOf(e.VideoID, e.Title, e.Duration, nil))
		tell(e.VideoID)
	}
	if held != nil {
		d := newDating(feed, known, now, follow)
		if !playlist {
			var floor time.Time
			if stopped {
				floor = known[lastSeen].Published
			}
			entries, floor, unplaced, err := p.around(ctx, req.URL, list, floor, stopped && floor.IsZero(), d)
			if err != nil {
				p.log.Warn("reading where new youtube entries belong", "playlist", pl.ID, "err", err)
			}
			if len(unplaced) > 0 && pending != nil {
				// In the show they could be out of order for good. Held, they
				// come with a poll that can place them.
				if err := holdBack(ctx, pending, pl.ID, unplaced, listed, now); err != nil {
					return nil, &syncsource.LocalError{Err: err}
				}
				feed.Episodes = slices.DeleteFunc(feed.Episodes, func(ep model.FeedEpisode) bool { return unplaced[ep.GUID] })
				d = newDating(feed, known, now, follow)
			}
			d.byList(entries, true, floor)
		} else {
			d.byList(list, false, time.Time{})
		}
		d.byPoll(quiet)
	}
	if lastSeen != "" && etag == lastSeen && lastModified == req.LastModified && len(feed.Episodes) == 0 {
		// Nothing new, or nothing but live entries: the feed has not changed.
		return &source.Enumeration{
			NotModified: true,
			ETag:        req.ETag,
			IdentityKey: identityKey(pl.ID),
			SourceID:    pl.ID,
		}, nil
	}
	if deferred {
		// A deferred pass is the one case where advancing the cursor would
		// make the gap permanent. The skip case above drops entries that are
		// genuinely gone, so moving past them loses nothing; a deferred entry
		// is cataloged but bare - listing title and duration only - and the
		// next run's Stop would list nothing at or below this cursor, leaving
		// those episodes without a description, a date or an image for the life
		// of the subscription. Holding the cursor where it was re-lists them
		// once the throttle lifts. It costs a re-walk of the same page, which
		// is what the throttle already forced.
		etag = lastSeen
	}
	if handover != 0 {
		etag += receiptSep + strconv.FormatInt(handover, 10)
	}
	for i := range feed.Episodes {
		if ep := &feed.Episodes[i]; ep.PubDateNS != 0 {
			ep.Year = time.Unix(0, ep.PubDateNS).UTC().Year()
		}
	}
	return &source.Enumeration{
		Feed:         feed,
		ETag:         etag,
		LastModified: lastModified,
		IdentityKey:  identityKey(pl.ID),
		SourceID:     pl.ID,
	}, nil
}

// sourceErr classes a failure to read the source as the source's, which is
// how a sync tells it from the catalog's own, or canceled once the caller is.
func sourceErr(ctx context.Context, op string, err error) error {
	if ctx.Err() != nil {
		return waxerr.FromContext(op, err, waxerr.CodeCanceled)
	}
	return waxerr.Wrap(waxerr.CodeIO, op, err)
}

// episodeOf builds one entry's feed episode: the listing's title and
// duration, overlaid with its lookup's metadata where there is one.
func episodeOf(id, title string, duration time.Duration, v *waxtap.Video) model.FeedEpisode {
	ep := model.FeedEpisode{
		GUID:          id,
		Title:         title,
		DurationMS:    duration.Milliseconds(),
		EnclosureURL:  watchURL(id),
		EnclosureType: "audio/mp4",
	}
	if v != nil {
		enrichEpisode(&ep, v)
	}
	return ep
}

// dating dates what a subscription's feed has without a date of YouTube's
// own: past the lookups, put off, or looked up in vain. The list says how old
// each is in one unit ("8 months ago"), so a date given here is known to
// within that (syncsource.Approximate). Where the list says nothing, what a
// show is followed with stays undated.
type dating struct {
	feed   *model.Feed
	at     map[string]int                    // a video's episode in feed
	known  map[string]syncsource.HeldEpisode // what the catalog holds
	now    time.Time
	follow bool // of a show the catalog does not have
}

// newDating is the dating of feed, all the poll has for the show.
func newDating(feed *model.Feed, known map[string]syncsource.HeldEpisode, now time.Time, follow bool) *dating {
	d := &dating{feed: feed, at: make(map[string]int, len(feed.Episodes)), known: known, follow: follow}
	var newest time.Time
	for _, h := range known {
		if h.Published.After(newest) {
			newest = h.Published
		}
	}
	for i, ep := range feed.Episodes {
		d.at[ep.GUID] = i
		if t := time.Unix(0, ep.PubDateNS); ep.PubDateNS != 0 && t.After(newest) {
			newest = t
		}
	}
	// Even by a clock that is behind, a new one on top came after the rest. A
	// second on leaves room for all the steps down from it.
	if d.now = newest.Add(time.Second); d.now.Before(now) {
		d.now = now
	}
	return d
}

// agesEvery is how often a channel whose list tells no ages, as YouTube words
// them anew, is read whole for them.
const agesEvery = 7 * 24 * time.Hour

// wantsAges reports whether a channel with no ages read yet is to be read whole
// for them, which dates all it was followed with and not looked up.
func (p *Provider) wantsAges(id string, now time.Time) bool {
	last, read := p.ageless.Load(id)
	return !read || now.Sub(last.(time.Time)) >= agesEvery
}

// tellsAges reports whether a listing says how old its videos are, or has none
// but what was looked up.
func tellsAges(entries []waxtap.PlaylistEntry) bool {
	bare := slices.DeleteFunc(slices.Clone(entries), func(e waxtap.PlaylistEntry) bool { return e.Video != nil || liveEntry(e) })
	return len(bare) == 0 || slices.ContainsFunc(bare, func(e waxtap.PlaylistEntry) bool { return ageOf(e).said() })
}

// step is the least two dates given here are apart.
const step = time.Millisecond

func approximate(at time.Time) bool { return syncsource.PrecisionOf(at) != syncsource.DateExact }

// own is the date YouTube gave a video, zero where none is known.
func (d *dating) own(id string) time.Time {
	if i, ok := d.at[id]; ok && d.feed.Episodes[i].PubDateNS != 0 {
		return time.Unix(0, d.feed.Episodes[i].PubDateNS)
	}
	if t := d.known[id].Published; !approximate(t) {
		return t
	}
	return time.Time{}
}

// age is when an entry came out as its list says: by to, and after from.
type age struct {
	from, to  time.Time
	precision syncsource.DatePrecision
}

// ageOf is what its list says of e, the zero age where that is nothing or a
// lookup said better.
func ageOf(e waxtap.PlaylistEntry) age {
	if e.PublishDate.IsZero() || e.Video != nil && !e.Video.PublishDate.IsZero() {
		return age{}
	}
	to := e.PublishDate
	switch e.PublishPrecision {
	case waxtap.PrecisionYear:
		return age{to.AddDate(-1, 0, 0), to, syncsource.DateToYear}
	case waxtap.PrecisionMonth:
		return age{to.AddDate(0, -1, 0), to, syncsource.DateToMonth}
	case waxtap.PrecisionWeek:
		return age{to.AddDate(0, 0, -7), to, syncsource.DateToWeek}
	case waxtap.PrecisionDay:
		return age{to.AddDate(0, 0, -1), to, syncsource.DateToDay}
	case waxtap.PrecisionHour:
		return age{to.Add(-time.Hour), to, syncsource.DateToDay}
	}
	return age{to.Add(-time.Minute), to, syncsource.DateToDay}
}

func (a age) said() bool { return !a.to.IsZero() }

// same reports whether two entries say one age, read off pages a little apart.
func (a age) same(b age) bool {
	near := min(a.to.Sub(a.from), b.to.Sub(b.from)) / 2
	return a.said() == b.said() && a.to.Sub(b.to).Abs() <= near && a.from.Sub(b.from).Abs() <= near
}

// row is a video of a list being dated.
type row struct {
	id        string
	place     int       // in the list, where a stream still on or one held back has one too
	at        time.Time // zero for none yet
	own       bool      // YouTube's
	age       age       // what its list says, where it has no date
	precision syncsource.DatePrecision
	duration  time.Duration
}

// rows is what byList is to date of entries and to go by: what has a date, and
// what the feed or the show has without one. A video followed that was not
// looked up and has no age stays without.
func (d *dating) rows(entries []waxtap.PlaylistEntry) []row {
	out := make([]row, 0, len(entries))
	for i, e := range entries {
		r := row{id: e.VideoID, place: i, at: d.own(e.VideoID), duration: e.Duration}
		held, have := d.known[e.VideoID]
		_, fed := d.at[e.VideoID]
		switch {
		case !r.at.IsZero():
			r.own = true
		case !held.Published.IsZero():
			// Its age was closer when that was given.
			r.at, r.precision = held.Published, syncsource.PrecisionOf(held.Published)
		default:
			if r.age = ageOf(e); !r.age.said() && (!fed || e.Video == nil && d.follow) || !fed && !have {
				continue
			}
			r.precision = cmp.Or(r.age.precision, syncsource.DateToDay)
		}
		out = append(out, r)
	}
	return out
}

// byList dates by entries, the list as read. A video dated before keeps its
// date, and those of one age one after another are spread over the time it
// leaves, the way the list runs. A channel's list is newest first whatever its
// ages say, and so is its show: there a date given here gives way to the
// order (settle), and a video without an age goes by its place alone. One the
// show holds that has another date by then is in the feed again, as the
// catalog holds it. floor is the date below the last of a channel's entries,
// zero for none known.
func (d *dating) byList(entries []waxtap.PlaylistEntry, channel bool, floor time.Time) {
	entries = firsts(entries)
	if !channel && oldestFirst(entries) {
		slices.Reverse(entries)
	}
	rows := d.rows(entries)
	if len(rows) == 0 {
		return
	}
	over, under := row{place: -1}, row{place: len(entries), at: floor}
	if _, have := d.known[rows[0].id]; !have && !d.follow {
		over.at = d.now
	}
	all := make([]*row, 0, len(rows))
	for i := range rows {
		all = append(all, &rows[i])
	}
	if channel {
		dated := slices.DeleteFunc(slices.Clone(all), func(r *row) bool { return r.at.IsZero() })
		settle(dated, over, under)
	}
	spread(rows, channel, floor)
	if channel {
		settle(all, over, under)
	}
	for _, r := range rows {
		held := d.known[r.id]
		if r.own || r.at.IsZero() {
			continue
		}
		if n, fed := d.at[r.id]; fed {
			d.feed.Episodes[n].PubDateNS = r.at.UnixNano()
		} else if !r.at.Equal(held.Published) {
			ep := episodeOf(r.id, held.Title, cmp.Or(r.duration, held.Duration), nil)
			ep.Description, ep.ImageURL, ep.PubDateNS = held.Description, held.ImageURL, r.at.UnixNano()
			d.feed.Episodes = append(d.feed.Episodes, ep)
		}
	}
}

// spread dates the rows that have an age and no date: those of one age one
// after another evenly over the time it leaves between the dates around them.
// In a channel's list, where those hold whatever the ages say, one the two do
// not agree on goes next to the date that rules its age out.
func spread(rows []row, channel bool, floor time.Time) {
	below := make([]time.Time, len(rows)) // the next date under each
	for i := len(rows) - 1; i >= 0; i-- {
		if below[i] = floor; !rows[i].at.IsZero() {
			floor = rows[i].at
		}
	}
	var above time.Time
	for i := 0; i < len(rows); i++ {
		of := rows[i].age
		if !rows[i].at.IsZero() {
			above = rows[i].at
			continue
		}
		if !of.said() {
			continue
		}
		n := 1
		for i+n < len(rows) && rows[i+n].at.IsZero() && of.same(rows[i+n].age) {
			n++
		}
		top, bottom, under := of.to, of.from, below[i+n-1]
		if !above.IsZero() && above.Before(top) && (channel || above.After(bottom)) {
			top = above
		}
		if under.After(bottom) && (channel || under.Before(top)) {
			bottom = under
		}
		apart := top.Sub(bottom) / time.Duration(n+1)
		switch {
		case apart >= step:
		case !channel:
			top, apart = of.to, of.to.Sub(of.from)/time.Duration(n+1)
		case above.IsZero() || !under.Before(of.to):
			top, apart = under.Add(step*time.Duration(n+1)), step
		default:
			top, apart = above, step
		}
		for k := range n {
			r := &rows[i+k]
			r.at = syncsource.Approximate(top.Add(-apart*time.Duration(k+1)), r.precision)
		}
		i += n - 1
		above = rows[i].at
	}
}

// settle puts a channel's rows in the order they are listed, newest first,
// between over and under where those have a date. YouTube's own dates stand.
// Any other moves as little as leaves room for what the list has between, and
// one without a date goes right under the row over it, or else right over the
// one under it.
func settle(rows []*row, over, under row) {
	for _, r := range rows {
		if !r.own && !over.at.IsZero() && (r.at.IsZero() || !r.at.Before(over.at)) {
			r.at = syncsource.Approximate(over.at.Add(-step*time.Duration(r.place-over.place)), r.precision)
		}
		if !r.at.IsZero() {
			over = *r
		}
	}
	for _, r := range slices.Backward(rows) {
		if !r.own && !under.at.IsZero() && !r.at.After(under.at) {
			r.at = syncsource.Approximate(under.at.Add(step*time.Duration(under.place-r.place)), r.precision)
		}
		if !r.at.IsZero() {
			under = *r
		}
	}
}

// oldestFirst reports whether a playlist runs from its oldest video to its
// newest, going by which way its dates and ages turn more often.
func oldestFirst(entries []waxtap.PlaylistEntry) bool {
	var last time.Time
	turns := 0
	for _, e := range entries {
		if e.PublishDate.IsZero() {
			continue
		}
		if !last.IsZero() {
			switch by := e.PublishDate.Sub(last); {
			case by > time.Minute:
				turns++
			case by < -time.Minute:
				turns--
			}
		}
		last = e.PublishDate
	}
	return turns > 0
}

// byPoll dates what is new to the show and has no age and no place to go by
// as of the poll that found it, but for what is quiet, no news and dated by
// nothing.
func (d *dating) byPoll(quiet map[string]bool) {
	for i := range d.feed.Episodes {
		ep := &d.feed.Episodes[i]
		held, have := d.known[ep.GUID]
		switch {
		case ep.PubDateNS != 0:
		case !held.Published.IsZero():
			ep.PubDateNS = held.Published.UnixNano()
		case !have && !d.follow && !quiet[ep.GUID]:
			ep.PubDateNS = syncsource.Approximate(d.now.Add(-step), syncsource.DateToDay).UnixNano()
		}
	}
}

// around is the list a channel's show is dated by, and the date below its
// last: entries, what a poll listed, with floor, or more of it where that does
// not do. What is listed is newer than all past entries, so it is out of order
// only with a later one there whose date was given here. A video past them
// goes by the list wherever the show has any such date, and without a date of
// its own always. So does one listed where the list is open, down to a video
// the show has no date for. With an error it is entries, and unplaced are those
// that need more, without one those that have neither a date nor a place in the
// list.
func (p *Provider) around(ctx context.Context, url string, entries []waxtap.PlaylistEntry, floor time.Time, open bool, d *dating) (list []waxtap.PlaylistEntry, below time.Time, unplaced map[string]bool, err error) {
	listed := make(map[string]bool, len(entries))
	for _, e := range entries {
		listed[e.VideoID] = true
	}
	var some bool        // whether any date was given here
	var latest time.Time // of those past entries
	for id, h := range d.known {
		if !approximate(h.Published) {
			continue
		}
		some = true
		if !listed[id] && h.Published.After(latest) {
			latest = h.Published
		}
	}
	unplaced = map[string]bool{}
	for id := range d.at {
		switch t := d.own(id); {
		case !listed[id] && (some || t.IsZero()), listed[id] && !t.IsZero() && t.Before(latest), open && t.IsZero():
			unplaced[id] = true
		}
	}
	if len(unplaced) == 0 {
		return entries, floor, nil, nil
	}
	left := maps.Clone(unplaced)
	pl, err := p.tap.Enumerate(ctx, url, waxtap.EnumerateOptions{
		MaxItems: pastCap(p.cfg.MaxItems),
		Stop: func(id string) bool {
			// Past entries, under a date of its own the rest is in its place.
			if t := d.known[id].Published; len(left) == 0 && !listed[id] && !t.IsZero() && !approximate(t) {
				below = t
				return true
			}
			delete(left, id)
			return false
		},
	})
	if err == nil {
		err = pageFailed(pl, keepCap(pl, p.cfg.MaxItems))
	}
	if err != nil {
		return entries, floor, unplaced, err
	}
	maps.DeleteFunc(left, func(id string, _ bool) bool { return !d.own(id).IsZero() })
	return pl.Entries, below, left, nil
}

// holdBack holds videos of a poll for the second look, not handing them over.
// Those it brought are held already and wait their turn again, no longer for
// it.
func holdBack(ctx context.Context, pending PendingLive, sourceID string, videos map[string]bool, listed listings, now time.Time) error {
	var fresh []string
	for id := range videos {
		if _, ok := listed[id]; ok {
			fresh = append(fresh, id)
		} else if err := pending.MarkYouTubePendingProbed(ctx, sourceID, id, now.UnixNano()); err != nil {
			return err
		}
	}
	if err := pending.RememberYouTubePending(ctx, sourceID, fresh, now.UnixNano()); err != nil {
		return err
	}
	return pending.HandOverYouTubePending(ctx, sourceID, slices.Collect(maps.Keys(videos)), 0)
}

// receiptSep joins the listing cursor and a hand-over token in the ETag.
// A video id never holds it.
const receiptSep = "@"

// splitETag parts a stored ETag into the listing cursor and its hand-over
// token (0 for none). Only a committed sync stores an ETag, so a token read
// back is the receipt for its episodes (source.Provider.Enumerate).
func splitETag(etag string) (cursor string, receipt int64) {
	cursor, token, ok := strings.Cut(etag, receiptSep)
	if ok {
		receipt, _ = strconv.ParseInt(token, 10, 64)
	}
	return cursor, receipt
}

// firstReach is how far listings went before their LastModified said so.
const firstReach = 200

// mark is what a show's LastModified says of its list: how far its last listing
// went, and of a playlist that goes on past that the videos it had, in order. A
// channel's never has those, but whether it told how old its videos are: once
// it goes as far as listings do and told that, its polls read only what is new.
type mark struct {
	reach  int
	ages   bool
	videos []string
}

// agesMark follows the reach of a channel's that did, and markSep parts it from
// the videos. A video id never holds that, nor a comma.
const (
	agesMark = "a"
	markSep  = "+"
)

// markFor is the mark of a listing.
func (p *Provider) markFor(pl *waxtap.Playlist, cut bool) mark {
	m := mark{reach: p.cfg.MaxItems}
	if syncsource.IsChannel(identityKey(pl.ID)) {
		m.ages = tellsAges(pl.Entries)
	} else if cut {
		for _, e := range firsts(pl.Entries) {
			m.videos = append(m.videos, e.VideoID)
		}
	}
	return m
}

func (m mark) String() string {
	s := strconv.Itoa(m.reach)
	if m.ages {
		s += agesMark
	}
	if len(m.videos) > 0 {
		s += markSep + strings.Join(m.videos, ",")
	}
	return s
}

// markOf reads a LastModified. One from before they said anything is of a
// listing that went firstReach far.
func markOf(lastModified string) mark {
	far, videos, cut := strings.Cut(lastModified, markSep)
	far, ages := strings.CutSuffix(far, agesMark)
	reach, err := strconv.Atoi(far)
	if err != nil {
		return mark{reach: firstReach}
	}
	m := mark{reach: reach, ages: ages}
	if cut {
		m.videos = strings.Split(videos, ",")
	}
	return m
}

// since compares a listing with the one the mark is of. end is where in its
// firsts the last video of that one is, -1 with none to go by: the last still
// in order that comes straight after another of them, as one alone under
// videos that listing did not have may be the second place of a video whose
// first was taken out. turned is whether the list is in another order: more of the
// videos left are out of theirs than a poll looks up, as one sorted another
// way has, or most of them, or a listing that goes as far has less than half
// of them in order, too few to go by.
func (m mark) since(entries []waxtap.PlaylistEntry) (end int, turned bool) {
	was := make(map[string]int, len(m.videos))
	for i, id := range m.videos {
		was[id] = i
	}
	left := 0
	end = -1
	var run []int   // the longest still in order; run[n] is the least that n+1 end on
	follows := true // whether the video before is one of them
	for i, e := range firsts(entries) {
		place, ok := was[e.VideoID]
		if ok {
			left++
			n, _ := slices.BinarySearch(run, place)
			if n == len(run) {
				run = append(run, place)
			}
			run[n] = place
			if n == len(run)-1 && follows {
				end = i
			}
		}
		follows = ok
	}
	full := len(m.videos) > 0 && len(entries) >= m.reach
	return end, left-len(run) > min(enrichLimit, left/2) || full && len(run)*2 < len(m.videos)
}

// firsts is a listing without the further places of the videos it has twice, as
// long playlists do.
func firsts(entries []waxtap.PlaylistEntry) []waxtap.PlaylistEntry {
	seen := make(map[string]bool, len(entries))
	var out []waxtap.PlaylistEntry
	for _, e := range entries {
		if !seen[e.VideoID] {
			seen[e.VideoID] = true
			out = append(out, e)
		}
	}
	return out
}

// rest is what beyond has of a show's list.
type rest struct {
	// found is what was looked up.
	found []airedEntry
	// older is what was there before and is not looked up, as it is listed.
	older []waxtap.PlaylistEntry
	// turned says the list is in another order than it was, so that nothing
	// the poll brings from it is news.
	turned bool
	// reached is the show's LastModified after it.
	reached string
	// entries is the list, read whole.
	entries []waxtap.PlaylistEntry
}

// beyond is what a show's list has past what a poll's own listing reached.
// What is new to a playlist, wherever its owner put it, is looked up when
// lookups are on, as many a poll as a listing is. One refused is not asked
// about here again: it is noted in listed as the listing's own are, for the
// second look to go on with where the refusal may pass.
//
// Not all the show lacks is new. Where its last listing (read, its stored
// LastModified) did not have the whole list, what is under the end of that and
// was not in it was there before, and so was the rest once the list is in
// another order. Of what a poll does not get to look up, the old comes as it
// is listed, and the new is left to the next poll, new to it still as reached
// has it.
func (p *Provider) beyond(ctx context.Context, url string, known map[string]syncsource.HeldEpisode, listed listings, read string, lookups bool) (rest, error) {
	pl, err := p.tap.Enumerate(ctx, url, waxtap.EnumerateOptions{MaxItems: pastCap(p.cfg.MaxItems)})
	if err != nil {
		return rest{}, err
	}
	cut := keepCap(pl, p.cfg.MaxItems)
	if err := pageFailed(pl, cut); err != nil {
		return rest{}, err
	}
	was := markOf(read)
	entries := firsts(pl.Entries)
	seen := make(map[string]bool, len(was.videos))
	for _, id := range was.videos {
		seen[id] = true
	}
	// Where the last listing ended, or that not known, the last entry the
	// catalog holds.
	last, turned := was.since(pl.Entries)
	if last < 0 {
		for i, e := range entries {
			if _, have := known[e.VideoID]; have {
				last = i
			}
		}
	}
	var among, past []waxtap.PlaylistEntry
	for i, e := range entries {
		_, have := known[e.VideoID]
		_, done := listed[e.VideoID]
		_, asked := p.asked.Load(listedVideo{pl.ID, e.VideoID})
		switch {
		case have || done || asked:
		case liveEntry(e):
			listed.note(e.VideoID, listedNotYet)
		case i > last && !seen[e.VideoID]:
			past = append(past, e)
		default:
			among = append(among, e)
		}
	}
	further := len(pl.Entries) > was.reach
	more := rest{entries: entries}
	old := map[string]bool{} // of among, what was there before
	switch {
	case syncsource.IsChannel(identityKey(pl.ID)):
		// An earlier listing passed over any other.
		among = nil
		if further {
			more.older = past
		}
	case turned, further && len(among) > enrichLimit:
		// The second is more than a listing refuses, so there too the list
		// is in another order than it was followed in.
		more.older, more.turned, among = append(among, past...), true, nil
	case further:
		more.older = past
	default:
		among = append(among, past...)
		for _, e := range past {
			old[e.VideoID] = len(was.videos) > 0
		}
	}
	more.reached = p.markFor(pl, cut).String()
	putOff := func(e waxtap.PlaylistEntry) {
		if old[e.VideoID] {
			more.older = append(more.older, e)
		}
	}
	var ask []waxtap.PlaylistEntry
	if lookups {
		ask = among[:min(len(among), enrichLimit)]
	}
	if len(ask) > 0 {
		want := make(map[string]bool, len(ask))
		for _, e := range ask {
			want[e.VideoID] = true
		}
		places := 0 // one listed twice has two
		for _, e := range pl.Entries {
			if want[e.VideoID] {
				places++
			}
		}
		opts := enrichedOptions(places, enrichLimit)
		opts.Skip = func(id string) bool { return !want[id] }
		if pl, err = p.tap.Enumerate(ctx, url, opts); err != nil {
			return rest{}, err
		}
		failures, _ := p.enrichFailures(pl)
		for _, e := range pl.Entries {
			ferr := failures[e.Index]
			switch {
			case e.Video != nil:
				more.found = append(more.found, airedEntry{id: e.VideoID, video: e.Video, older: old[e.VideoID]})
				listed.note(e.VideoID, listedCataloged)
				continue
			case errors.Is(ferr, waxtap.ErrTemporarilyUnavailable), botChecked(ferr):
				putOff(e) // the pass was, or the address is, which says nothing of the video
				continue
			case settledVerdict(ferr):
				listed.note(e.VideoID, listedSettled)
			case liveEntry(e) || isSkipClass(ferr):
				// The second look would bring an old one as news.
				if !old[e.VideoID] {
					listed.note(e.VideoID, listedNotYet)
				}
			default:
				putOff(e)
				continue
			}
			p.log.Info("leaving out a youtube playlist entry", "video", e.VideoID, "err", ferr)
			p.asked.Store(listedVideo{pl.ID, e.VideoID}, true)
		}
	}
	for _, e := range among[len(ask):] {
		putOff(e)
	}
	return more, nil
}

// probeLimit caps the held entries one poll looks up.
const probeLimit = 5

// listing is what one poll's listing did with an entry, which decides
// what the second look does with it if held.
type listing int

const (
	listedNotYet    listing = iota + 1 // live, or refused for now: held
	listedCataloged                    // in the feed with its video
	listedBare                         // in the feed without one
	listedSettled                      // left out on a verdict that will not change
)

// listings maps video ids to what the listing did with them.
type listings map[string]listing

// note records an entry; a playlist can list one video twice, and one
// of those in the feed with its video is the one that counts.
func (l listings) note(id string, o listing) {
	if l[id] != listedCataloged {
		l[id] = o
	}
}

// airedEntry is an entry whose lookup past the listing answered with the
// video.
type airedEntry struct {
	id    string
	video *waxtap.Video
	older bool // in the list before, out of reach of the show's listings
}

// secondLook is how an entry that was live, upcoming or refused for now
// reaches the feed once the cursor has passed it. Every entry the listing
// noted as not yet is held. A held entry the listing cataloged with its
// video is handed over, one it dropped on a settled verdict is let go, and
// the rest stay held: one cataloged bare is left for its own lookup. With
// lookups on, it then looks up at most probeLimit held entries the listing
// did not name, the ones looked at longest ago, and returns those that
// answered with the video. A lookup keeps its entry on anything but a
// settled verdict, since the metadata throttle refuses in a removed video's
// words and a recording still processing answers much the same. The store is
// best effort, its failures logged; only a canceled sync fails the look.
//
// A handed-over entry stays held under the returned token until a poll's
// cursor carries it back as receipt: a failed sync, or one another commit
// overtook, offers the entry again, which the catalog takes as an update.
func (p *Provider) secondLook(ctx context.Context, pending PendingLive, sourceID string, listed listings, receipt int64, lookups bool) ([]airedEntry, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if receipt != 0 {
		if err := pending.ConfirmYouTubePending(ctx, sourceID, receipt); err != nil {
			p.log.Warn("confirming handed-over youtube entries", "playlist", sourceID, "err", err)
		}
	}
	now := p.now()
	held, err := pending.YouTubePending(ctx, sourceID, now.UnixNano())
	if err != nil {
		p.log.Warn("reading held youtube entries", "playlist", sourceID, "err", err)
	}
	var notYet []string
	for id, o := range listed {
		if o == listedNotYet {
			notYet = append(notYet, id)
		}
	}
	if len(notYet) > 0 {
		if err := pending.RememberYouTubePending(ctx, sourceID, notYet, now.UnixNano()); err != nil {
			p.log.Warn("holding youtube entries", "playlist", sourceID, "err", err)
		}
	}

	var forget, handed, probe []string
	for _, id := range held {
		switch o, ok := listed[id]; {
		case !ok:
			if lookups && len(probe) < probeLimit {
				probe = append(probe, id)
			}
		case o == listedCataloged:
			handed = append(handed, id)
		case o == listedSettled:
			forget = append(forget, id)
		}
	}
	var aired []airedEntry
	for _, id := range probe {
		v, err := p.tap.Info(ctx, watchURL(id), waxtap.InfoBasic, fullMetadata...)
		if cerr := ctx.Err(); cerr != nil {
			return nil, 0, cerr
		}
		if err == nil {
			p.log.Info("held youtube entry is downloadable now", "video", id)
			aired = append(aired, airedEntry{id: id, video: v})
			handed = append(handed, id)
			continue
		}
		if settledVerdict(err) {
			p.log.Info("held youtube entry will not download; letting it go", "video", id, "err", err)
			forget = append(forget, id)
			continue
		}
		p.log.Debug("held youtube entry still pending", "video", id, "err", err)
		if merr := pending.MarkYouTubePendingProbed(ctx, sourceID, id, now.UnixNano()); merr != nil {
			p.log.Warn("stamping a held youtube entry", "video", id, "err", merr)
		}
		if errors.Is(err, waxtap.ErrRateLimited) {
			p.log.Info("youtube rate limited; held entries wait for the next poll", "playlist", sourceID)
			break
		}
	}
	if len(forget) > 0 {
		if err := pending.ForgetYouTubePending(ctx, sourceID, forget); err != nil {
			p.log.Warn("forgetting held youtube entries", "playlist", sourceID, "err", err)
		}
	}
	var token int64
	if len(handed) > 0 {
		// Random, not a clock reading: two concurrent polls of one show
		// on a coarse clock could otherwise share one, and confirming
		// the stored answer would let the other's entries go too.
		token = rand.Int64N(math.MaxInt64) + 1
		if err := pending.HandOverYouTubePending(ctx, sourceID, handed, token); err != nil {
			p.log.Warn("handing over youtube entries", "playlist", sourceID, "err", err)
		}
	}
	return aired, token, nil
}

// fullMetadata is the read the listing's enrichment and the second
// look's lookups both ask with: the watch-page pass that dates a video.
var fullMetadata = []waxtap.ReadOption{waxtap.WithFullMetadata()}

// pastCap is what a listing capped at maxItems asks for: one entry more,
// so a listing of exactly maxItems is not taken for a cut.
func pastCap(maxItems int) int {
	if maxItems <= 0 {
		return 0
	}
	return maxItems + 1
}

// keepCap trims a listing asked for with pastCap back to maxItems and
// reports whether the cap cut it: the entry past it exists.
func keepCap(pl *waxtap.Playlist, maxItems int) bool {
	if maxItems > 0 && len(pl.Entries) > maxItems {
		pl.Entries = pl.Entries[:maxItems]
		return true
	}
	return false
}

// pageFailed is the failure of a page a listing the cap did not cut could
// not read, nil when it read them all. WaxTap keeps the entries before
// such a page, with the failure in Errors and a resume point at the page;
// taken as the whole list, a poll would move its cursor past the rest.
func pageFailed(pl *waxtap.Playlist, cut bool) error {
	if cut || pl.Continuation == "" {
		return nil
	}
	for _, err := range slices.Backward(pl.Errors) {
		if _, ok := errors.AsType[*waxtap.EnrichError](err); !ok {
			return err
		}
	}
	return errors.New("waxtapsource: a page of the listing could not be read")
}

// enrichedOptions builds the enumeration options both listing paths share: a
// listing capped at maxItems whose leading budget entries are refreshed with
// full per-video metadata.
//
// Enrichment is asked of WaxTap rather than driven here with Info calls because
// only WaxTap can escape the metadata throttle - a session that has asked about
// enough videos is refused the rest, worded exactly like a removed video, and
// telling the two apart takes retiring the identity and asking again, which is
// internal to it.
func enrichedOptions(maxItems, budget int) waxtap.EnumerateOptions {
	return waxtap.EnumerateOptions{
		MaxItems:      maxItems,
		Enrich:        true,
		MaxEnrich:     budget,
		EnrichOptions: fullMetadata,
	}
}

// enrichFailures indexes a playlist's per-entry enrichment failures by the
// entry's own playlist position, and says whether the whole budget was
// refused. The position is the key, not the video id: Skip leaves holes
// in the listing so a slice index means nothing, and one playlist can list
// the same video twice.
//
// A verdict in the map is trusted one entry at a time, and the trust
// rests on what WaxTap does before reporting one: an entry refused with
// the throttle's shape is re-asked under a fresh identity, and only one
// still refused there is reported as it came. What that cannot tell apart
// is an address the platform has flagged as a whole: every identity
// minted from it is refused the same way, the re-ask recovers nothing,
// and WaxTap - whose rule is that a pass recovering nothing proves the
// failures real - reports twenty-five removed videos for a channel that
// lost none. That is what wholesale catches: a pass in which every entry
// the budget reached failed is a refusal of the pass, not a set of
// verdicts, and the caller keeps its entries and its cursor - the same
// answer a deferral gets, because a false deferral costs one more listing
// and a false verdict costs the episodes for good. The rotation itself
// needs an identity WaxTap can retire, which holds here because New's client
// has a jar, which rotates, and both sidecar providers implement
// potoken.SessionInvalidator.
//
// The signature is unanimity at scale, so two things bound it. Only
// refusals count - a hard error, a rate limit or a fetch that never
// answered, fails the run as it always did rather than being mistaken
// for a verdict of either kind. And the pass has to have filled a budget
// of at least wholesaleFloor entries: a short incremental poll whose one
// new upload is members-only is a verdict, and holding the cursor on it
// would re-list that video every poll for as long as it stood alone.
//
// Errors that are not per-entry enrichment failures are entries the listing
// could not parse, which enumeration tolerates (a page it could not read
// failed the call first, see pageFailed); they are logged and the pass
// carries on.
func (p *Provider) enrichFailures(pl *waxtap.Playlist) (failures map[int]error, wholesale bool) {
	if len(pl.Errors) == 0 {
		return nil, false
	}
	failures = make(map[int]error, len(pl.Errors))
	refusals, attempted := 0, 0
	for _, e := range pl.Entries {
		if e.Video != nil {
			attempted++ // an enriched entry
		}
	}
	for _, err := range pl.Errors {
		var ee *waxtap.EnrichError
		if !errors.As(err, &ee) {
			p.log.Warn("partial youtube enumeration", "err", err)
			continue
		}
		failures[ee.Index] = err
		attempted++
		if isSkipClass(err) || errors.Is(err, waxtap.ErrTemporarilyUnavailable) {
			refusals++
		}
	}
	return failures, attempted >= wholesaleFloor && refusals == attempted
}

// wholesaleFloor is the smallest pass whose unanimous refusal reads as
// the address being refused rather than as that many verdicts.
const wholesaleFloor = 5

// enrichEpisode overlays per-video metadata onto a listing-derived episode.
func enrichEpisode(ep *model.FeedEpisode, v *waxtap.Video) {
	if v.Title != "" {
		ep.Title = v.Title
	}
	if v.Duration > 0 {
		ep.DurationMS = v.Duration.Milliseconds()
	}
	ep.Description = v.Description
	if !v.PublishDate.IsZero() {
		ep.PubDateNS = v.PublishDate.UnixNano()
	}
	// The JPEG CoverURL names, not the ladder's own URL, which on the WEB
	// client can answer AVIF: the server cannot scale that, nor the desktop
	// apps draw it.
	if u := v.CoverURL(); u != "" {
		ep.ImageURL = u
	}
}

// liveEntry reports a live or upcoming broadcast, which WaxTap lists
// without a lookup and which cannot download until it ends.
func liveEntry(e waxtap.PlaylistEntry) bool {
	return e.LiveStatus == waxtap.LiveNow || e.LiveStatus == waxtap.LiveUpcoming
}

// liveReason is a live entry's badge as the refusal its download would
// meet.
func liveReason(e waxtap.PlaylistEntry) error {
	if e.LiveStatus == waxtap.LiveUpcoming {
		return waxtap.ErrLiveNotStarted
	}
	return waxtap.ErrLiveContent
}

// skipClass lists the WaxTap availability sentinels that mean "this one video
// cannot be delivered and retrying will not help". Per WaxTap's taxonomy a feed
// consumer skips these entries; everything else is a hard error.
var skipClass = []error{
	waxtap.ErrLiveContent,
	waxtap.ErrLiveNotStarted,
	waxtap.ErrLoginRequired,
	waxtap.ErrAgeRestricted,
	waxtap.ErrVideoRestricted,
	waxtap.ErrMembersOnly,
	waxtap.ErrGeoBlocked,
	waxtap.ErrVideoUnavailable,
	waxtap.ErrNoAudioFormats,
}

func isSkipClass(err error) bool {
	for _, s := range skipClass {
		if errors.Is(err, s) {
			return true
		}
	}
	return false
}

// settledVerdicts are the skip-class refusals that say a video will never
// download here, whoever asks. The rest (removed-shaped, no audio, a
// sign-in wall) are also what the metadata throttle, a bot check or a
// recording still processing answer, so a held entry outlasts them.
var settledVerdicts = []error{
	waxtap.ErrMembersOnly,
	waxtap.ErrGeoBlocked,
	waxtap.ErrAgeRestricted,
	waxtap.ErrVideoRestricted,
}

func settledVerdict(err error) bool {
	for _, s := range settledVerdicts {
		if errors.Is(err, s) {
			return true
		}
	}
	return false
}

// liveVerdict reports a lookup that found the video live or not started.
func liveVerdict(err error) bool {
	return errors.Is(err, waxtap.ErrLiveContent) || errors.Is(err, waxtap.ErrLiveNotStarted)
}
