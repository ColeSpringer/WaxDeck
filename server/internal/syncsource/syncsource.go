// Package syncsource holds the acquisition capabilities WaxDeck adds
// beside WaxBin's source.Provider port, each found by type assertion: a
// provider that can list a playlist in true order - no newest-first stop
// cursor, unavailable entries flagged rather than dropped - implements
// Snapshotter for the playlist-sync reconciler, one that can honour an
// acquisition's options implements FetchWith (FetchOptions), every
// acquisition source decides what a link names from the link (LinkShape) and
// checks it before it is queued (Probe, AcquireTarget), and one that lists a
// show by what the catalog holds of it implements CatalogAsker.
package syncsource

import (
	"context"
	"strings"
	"time"
)

// MaxListed is how many entries of a channel or playlist WaxDeck reads,
// whether it follows, downloads or keeps in sync with the list.
const MaxListed = 1000

// IsChannel reports whether a show's identity is a YouTube channel's, that
// of its uploads list, whose id starts with UU. That list is newest first,
// where a playlist is in whatever order its owner keeps.
func IsChannel(identityKey string) bool { return strings.HasPrefix(identityKey, "youtube:UU") }

// BotCheck reports whether the words of a sign-in wall are YouTube's bot
// check ("Sign in to confirm you're not a bot"), the words WaxSeal knows
// it by. It is about the server's address and passes, where a wall with
// other words may be the video's own.
func BotCheck(reason string) bool {
	return strings.Contains(strings.ToLower(reason), "not a bot")
}

// WithBacklog has a listing made under ctx tell older the GUID of each
// entry it adds that is no news: it was in the list before, out of reach of
// the show's listings. One that goes further than those brings such entries,
// and so does a long list that has changed.
func WithBacklog(ctx context.Context, older func(guid string)) context.Context {
	return context.WithValue(ctx, backlogKey{}, older)
}

// TellBacklog tells WithBacklog's function of an older entry.
func TellBacklog(ctx context.Context, guid string) {
	if older, ok := ctx.Value(backlogKey{}).(func(guid string)); ok {
		older(guid)
	}
}

type backlogKey struct{}

// HeldShow is what the catalog holds of a show: its episodes by GUID, and
// the LastModified the source last answered for it.
type HeldShow struct {
	Episodes     map[string]HeldEpisode
	LastModified string
}

// HeldEpisode is what the catalog holds of an episode its source listed.
// Published is zero for an undated one, and Duration that of the file of a
// downloaded one.
type HeldEpisode struct {
	Title       string
	Description string
	ImageURL    string
	Duration    time.Duration
	Published   time.Time
}

// HeldEpisodes answers what the catalog holds of the show with an identity,
// nil for a show it does not have.
type HeldEpisodes func(ctx context.Context, identityKey string) (*HeldShow, error)

// LocalError is a listing's failure on this server's side, as of its catalog
// or its own store. WaxBin marks whatever a provider returns as the source's.
type LocalError struct{ Err error }

func (e *LocalError) Error() string { return e.Err.Error() }

func (e *LocalError) Unwrap() error { return e.Err }

// CatalogAsker is a source that asks held before it lists a show the
// catalog may have. AskCatalog is called once, before any listing.
type CatalogAsker interface {
	AskCatalog(held HeldEpisodes)
}

// FetchOptions are what an acquisition asks of one fetch beyond WaxBin's
// source.FetchRequest. Format is the preferred output format ("" or
// "best" is the provider's default copy; "opus", "mp3", "m4a", "flac"
// transcode). Music says the download lands in a music library, so the
// provider may clean the title and read release facts the source states.
// OnEvent, when set, hears what the fetch is doing as it does it, on the
// fetching goroutine.
type FetchOptions struct {
	Format  string
	Music   bool
	OnEvent func(FetchEvent)
}

// The phases a fetch reports.
const (
	PhaseDownloading = "downloading"
	// PhaseProcessing is converting or cutting what was fetched.
	PhaseProcessing = "processing"
)

// FetchEvent is one thing a fetch did. Phase is PhaseDownloading or
// PhaseProcessing, or "" for activity within the phase it was in (a
// retry, a warning). Bytes and Total are the download's bytes so far and
// its size, 0 when unknown; a new download attempt starts again at 0.
type FetchEvent struct {
	Phase        string
	Bytes, Total int64
}

// ListProgress hears a listing as it reads: OnPage the entries listed
// so far after each page, OnLookup each entry lookup done of those the
// listing makes. Either may be nil.
type ListProgress struct {
	OnPage   func(listed int)
	OnLookup func(done, total int)
}

// EnumerateOptions are what an acquisition asks of one listing beyond
// WaxBin's source.Request.
type EnumerateOptions struct {
	Progress ListProgress
	// OnCut is told when the listing stopped at the source's own cap,
	// the source holding more than it listed.
	OnCut func()
	// OnLeftOut hears each entry the listing leaves out because the
	// source would not deliver it, in the list's order.
	OnLeftOut func(LeftOut)
}

// LeftOut is an entry a listing left out: After is how many entries it had
// kept by then, Err why the source would not deliver it, and URL where it
// would download from, for a reason that may pass.
type LeftOut struct {
	ID    string
	Title string
	URL   string
	After int
	Err   error
}

// PlaylistSnapshotEntry is one entry of a playlist snapshot, carrying
// the source's own entry identity and its true playlist position.
type PlaylistSnapshotEntry struct {
	ID         string // the source's entry id (a video id)
	Index      int    // 0-based true playlist position, stable across drops
	URL        string // the canonical per-entry URL a fetch takes
	Title      string
	DurationMS int64
	// ThumbnailURL is the entry's own thumbnail, known only for
	// entries the enrichment budget reached.
	ThumbnailURL string
	// Unavailable says the source reported the entry undeliverable
	// (members-only, geo-blocked, removed, ...). Flagged, never
	// dropped: a mirror must keep an already-downloaded track after
	// its source video goes private. Meaningful only when
	// AvailabilityKnown is true; past the enrichment budget
	// availability stays unknown until a download attempt says.
	Unavailable       bool
	AvailabilityKnown bool
}

// PlaylistSnapshot is the full ordered state of one playlist: every
// listed entry in playlist order, no incremental cursor.
type PlaylistSnapshot struct {
	ID          string
	IdentityKey string // the provider's stable identity for the playlist
	Title       string
	Author      string
	// CoverURL is the best cover the source offers, best-effort: for a
	// provider with no playlist-level image it is the first available
	// entry's thumbnail, which is also what the platform itself shows
	// for a playlist without a hand-set cover.
	CoverURL string
	// CoverUnknown says the snapshot cannot tell which entry is the
	// first available one: an entry ahead of it kept its availability
	// unknown (a throttled lookup, or one past the lookup budget).
	// CoverURL is then empty, and says nothing about the source's
	// cover.
	CoverUnknown bool
	Entries      []PlaylistSnapshotEntry
	// Truncated says the listing hit the provider's item cap and the
	// source holds more entries than Entries carries.
	Truncated bool
	// VideoCount is the count the source states for the list, 0 when it
	// states none. It counts entries the listing hides, so it is not
	// len(Entries).
	VideoCount int
}

// SnapshotOptions bounds one snapshot. Zero values take the provider's
// defaults; a small MaxEntries with a small EnrichLimit is the cheap
// identity-and-cover probe a bind uses.
type SnapshotOptions struct {
	MaxEntries  int
	EnrichLimit int
	Progress    ListProgress
}

// Snapshotter lists a playlist URL in full order.
type Snapshotter interface {
	PlaylistSnapshot(ctx context.Context, url string, opts SnapshotOptions) (*PlaylistSnapshot, error)
}

// The shapes an acquisition link can name, in the words a task's summary
// uses.
const (
	ShapeVideo    = "video"
	ShapePlaylist = "playlist"
	ShapeChannel  = "channel"
)

// Link is what a link names, decided from the link alone: its shape, and
// for a video the id a list that holds it lists it under.
type Link struct {
	Shape   string
	VideoID string
}

// AcquireTarget is what a probe found a link to name: its shape, decided
// from the link alone, the title the source gave it, when the check read
// one, and for a list the count of videos the source states, 0 when it
// states none.
type AcquireTarget struct {
	Shape string
	Title string
	Count int
}

// ReasonUnsupportedURL is the refusal of a link that is not a video,
// playlist or channel the provider can read.
const ReasonUnsupportedURL = "unsupported-url"

// Refusal is a provider's refusal of a link or an item, in WaxDeck's words:
// Reason is one of the API's source-refused reasons. Its text names only the
// reason; Err keeps the source's own failure for errors.Is and the log.
type Refusal struct {
	Reason string
	Err    error
}

func (r *Refusal) Error() string { return "the source refused the link: " + r.Reason }

func (r *Refusal) Unwrap() error { return r.Err }

// SidecarHealth is what the attestation sidecar said of itself when asked.
// ProbeFailed says it answered that its own check found its browser lost;
// BrowserIdle that it is asleep, its browser closed for want of use; Busy
// that its check could not take the page from a request using it, so
// Error is the check's own failure and says nothing of a launch or a
// refusal. LaunchFailures counts the session launches in a row that
// failed; RefusedSessions counts the sessions YouTube refused since one
// last passed the sidecar's streaming proof, a count that outlives the
// wait and a session launched since, until that one passes. Error is its
// account of the last failure (or of the failed check), and RetryAfter is
// what is left of the cool-down before it launches again.
type SidecarHealth struct {
	ProbeFailed     bool
	BrowserIdle     bool
	Busy            bool
	LaunchFailures  int
	RefusedSessions int
	Error           string
	RetryAfter      time.Duration
}
