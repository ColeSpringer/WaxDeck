// Package waxtapsource implements WaxBin's source.Provider over WaxTap, so a
// YouTube channel or playlist can be subscribed and synced like a podcast feed.
// Enumerate maps a channel/playlist listing to a model.Feed, and looks again
// at live entries an earlier listing passed over; Fetch downloads one
// video's audio through WaxTap, and Resolve is the cheap identity probe. The
// provider is injected into WaxBin via waxbin.Options.SourceProviders; nothing in
// this package touches WaxBin's store directly.
package waxtapsource

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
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

	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// enrichLimit caps the per-video metadata lookups made during one enumeration.
// Full metadata costs two fetches per video, so only the newest new entries are
// enriched; older entries keep the basic listing fields.
const enrichLimit = 25

// defaultMaxItems caps one enumeration when Config.MaxItems is zero.
const defaultMaxItems = 200

// Config configures a Provider.
type Config struct {
	// WorkDir is the scratch directory for in-flight downloads before they are
	// streamed to the caller. Required; created if absent.
	WorkDir string

	// SealBaseURL, when set, points at a WaxSeal-style sidecar that mints PO
	// tokens and attested player contexts. The provider then forces WaxTap's
	// "web" client so streams run under the attested session. SealAPIKey is the
	// optional X-API-Key header value for that sidecar.
	SealBaseURL string
	SealAPIKey  string

	// SponsorBlock lists SponsorBlock category names (such as "sponsor",
	// "selfpromo") to cut from downloaded audio. Empty disables cutting.
	SponsorBlock []string

	// EmbedThumbnail and EmbedMetadata ask WaxTap to embed the video thumbnail
	// and basic tags into the downloaded file when the container supports it.
	EmbedThumbnail bool
	EmbedMetadata  bool

	// MaxItems caps the entries returned by one enumeration (0 = 200).
	MaxItems int

	// Pending holds the live and upcoming entries a subscription's
	// listing passed over, for later polls to look at again. Nil
	// disables the second look.
	Pending PendingLive

	// Logger receives structured logs; nil discards them.
	Logger *slog.Logger
}

// PendingLive stores the entries Enumerate leaves to its second look, those
// passed over while live or upcoming and those a playlist has that its
// listing did not reach, keyed by the listing's playlist id. *db.DB
// implements it, and owns the horizon: an entry a listing last showed
// live longer ago than that is no longer listed, and a sweep outside
// the provider deletes it.
type PendingLive interface {
	// YouTubePending lists one playlist's held ids at nowNS, least
	// recently probed first, leaving out those past the horizon.
	YouTubePending(ctx context.Context, sourceID string, nowNS int64) ([]string, error)
	// RememberYouTubePending holds ids a listing showed at nowNS. One
	// already held takes the sighting, which restarts its horizon, and
	// keeps its probe stamp.
	RememberYouTubePending(ctx context.Context, sourceID string, ids []string, nowNS int64) error
	// MarkYouTubePendingProbed stamps a look that left an id held.
	MarkYouTubePendingProbed(ctx context.Context, sourceID, videoID string, nowNS int64) error
	// HandOverYouTubePending marks ids handed to the catalog under
	// token; they stay held until confirmed.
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
	asked      sync.Map                // the listedVideo keys holdMissing has held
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

	opts := waxtap.Options{
		Logger:   log,
		TempDir:  cfg.WorkDir,
		Timeouts: tapTimeouts,
	}
	if cfg.SealBaseURL != "" {
		pot, err := waxtap.NewSidecarPOTokenProvider(cfg.SealBaseURL, waxtap.WithSidecarAPIKey(cfg.SealAPIKey))
		if err != nil {
			return nil, fmt.Errorf("waxtapsource: PO-token sidecar: %w", err)
		}
		pcp, err := waxtap.NewSidecarPlayerContextProvider(cfg.SealBaseURL, waxtap.WithSidecarAPIKey(cfg.SealAPIKey))
		if err != nil {
			return nil, fmt.Errorf("waxtapsource: player-context sidecar: %w", err)
		}
		opts.POTokenProvider = pot
		opts.PlayerContextProvider = pcp
		// The attested context and its tokens are minted for the WEB client, so
		// force a uniform web chain.
		opts.Client = "web"
	}
	client, err := waxtap.New(opts)
	if err != nil {
		return nil, fmt.Errorf("waxtapsource: waxtap client: %w", err)
	}
	return newProvider(client, cfg, log, categories), nil
}

// newProvider assembles a Provider over any tap, applying config defaults. It is
// the seam tests use to inject a fake client.
func newProvider(t tap, cfg Config, log *slog.Logger, categories []waxtap.Category) *Provider {
	if cfg.MaxItems <= 0 {
		cfg.MaxItems = defaultMaxItems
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
// said. So is a bare one below an entry it holds: an earlier listing passed
// it over, or it is new to a playlist and the second look's to take up.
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
	if lastSeen != "" {
		opts.Stop = func(id string) bool { return id == lastSeen }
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
	// A channel's uploads are newest first. A playlist is in whatever order
	// its owner keeps, so a poll looks for new videos in all of it.
	anywhere := lastSeen != "" && pending != nil && !strings.HasPrefix(pl.ID, uploadsPrefix)
	bare := func(e waxtap.PlaylistEntry) bool { return e.Video == nil }
	var known map[string]time.Time
	if held != nil && (anywhere || slices.ContainsFunc(pl.Entries, bare)) {
		if known, err = held(ctx, identityKey(pl.ID)); err != nil {
			return nil, err
		}
	}
	deferred, old := false, false
	listed := make(listings, len(pl.Entries))
	for i := range pl.Entries {
		entry := pl.Entries[i]
		if _, ok := known[entry.VideoID]; ok {
			old = true
		}
		if liveEntry(entry) {
			// It cannot download until the broadcast ends; see the cursor below.
			p.log.Debug("skipping live youtube entry", "video", entry.VideoID, "live", entry.LiveStatus.String())
			listed.note(entry.VideoID, listedLive)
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
				listed.note(entry.VideoID, listedLive)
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
				// episode that can never download, so drop it and move on.
				p.log.Warn("skipping unavailable youtube entry", "video", entry.VideoID, "err", ferr)
				if settledVerdict(ferr) {
					listed.note(entry.VideoID, listedSettled)
				} else {
					listed.note(entry.VideoID, listedDropped)
				}
				leftOut(entry, ferr)
				continue
			default:
				return nil, sourceErr(ctx, "waxtapsource.Enumerate", ferr)
			}
		}
		if _, twice := listed[entry.VideoID]; held != nil && bare(entry) && (old || twice) {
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
	if anywhere && known != nil {
		if err := p.holdMissing(ctx, pending, req.URL, pl.ID, known); err != nil {
			p.log.Warn("looking for new entries in a youtube playlist", "playlist", pl.ID, "err", err)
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
		// After the listing's own entries, so those lend the image first, and
		// then the newest of these, unless the catalog holds a newer one.
		slices.SortStableFunc(aired, func(a, b airedEntry) int { return b.video.PublishDate.Compare(a.video.PublishDate) })
		newest := slices.MaxFunc(append(slices.Collect(maps.Values(known)), time.Time{}), time.Time.Compare)
		for i, a := range aired {
			feed.Episodes = append(feed.Episodes, episodeOf(a.id, "", 0, a.video))
			if i == 0 && !a.video.PublishDate.Before(newest) {
				lend(a.video)
			}
		}
	}
	if lastSeen != "" && etag == lastSeen && len(feed.Episodes) == 0 {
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
	return &source.Enumeration{
		Feed:        feed,
		ETag:        etag,
		IdentityKey: identityKey(pl.ID),
		SourceID:    pl.ID,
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

// uploadsPrefix starts the id of a channel's uploads list.
const uploadsPrefix = "UU"

// holdMissing holds for the second look what a playlist has that the
// catalog lacks. Most grow at their end, which a poll that stops at its
// cursor never reaches, and what this poll lists past its lookups gets its
// own there. Each is held once, and settling it is the second look's. A
// playlist is looked through as far as a listing goes.
func (p *Provider) holdMissing(ctx context.Context, pending PendingLive, url, sourceID string, known map[string]time.Time) error {
	pl, err := p.tap.Enumerate(ctx, url, waxtap.EnumerateOptions{MaxItems: pastCap(p.cfg.MaxItems)})
	if err != nil {
		return err
	}
	cut := keepCap(pl, p.cfg.MaxItems)
	var missing []string
	for _, e := range pl.Entries {
		_, have := known[e.VideoID]
		_, asked := p.asked.Load(listedVideo{sourceID, e.VideoID})
		if !have && !asked {
			missing = append(missing, e.VideoID)
		}
	}
	if len(missing) > 0 {
		if err := pending.RememberYouTubePending(ctx, sourceID, missing, p.now().UnixNano()); err != nil {
			return err
		}
		for _, id := range missing {
			p.asked.Store(listedVideo{sourceID, id}, true)
		}
	}
	return pageFailed(pl, cut)
}

// probeLimit caps the held entries one poll looks up.
const probeLimit = 5

// listing is what one poll's listing did with an entry, which decides
// what the second look does with it if held.
type listing int

const (
	listedLive      listing = iota + 1 // live by its badge or its lookup: not yet
	listedCataloged                    // in the feed with its video
	listedBare                         // in the feed without one
	listedSettled                      // dropped on a verdict that will not change
	listedDropped                      // dropped on one that may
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

// airedEntry is a held entry whose lookup answered with the video.
type airedEntry struct {
	id    string
	video *waxtap.Video
}

// secondLook is how a live or upcoming entry reaches the feed once the
// cursor has passed it. Every entry the listing found live is held. A
// held entry the listing cataloged with its video is handed over, one it
// dropped on a settled verdict is let go, and the rest stay held: one
// cataloged bare is left for its own lookup. With lookups on, it then
// looks up at most probeLimit held entries the listing did not name, the
// ones looked at longest ago, and returns those that answered with the
// video. A lookup keeps its entry on anything but a settled verdict,
// since the metadata throttle refuses in a removed video's words and a
// recording still processing answers much the same. The store is best
// effort, its failures logged; only a canceled sync fails the look.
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
	var live []string
	for id, o := range listed {
		if o == listedLive {
			live = append(live, id)
		}
	}
	if len(live) > 0 {
		if err := pending.RememberYouTubePending(ctx, sourceID, live, now.UnixNano()); err != nil {
			p.log.Warn("holding live youtube entries", "playlist", sourceID, "err", err)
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
// needs an identity WaxTap can retire, which holds here because New passes
// no HTTPClient - the default client's jar rotates - and both sidecar
// providers implement potoken.SessionInvalidator.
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
	if attempted >= wholesaleFloor && refusals == attempted {
		p.log.Warn("every youtube entry the budget reached was refused; keeping the pass unenriched",
			"refused", refusals)
		return failures, true
	}
	return failures, false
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
