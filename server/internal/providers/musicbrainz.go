package providers

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/colespringer/waxdeck/server/internal/match"
)

// MusicBrainzConfig configures the MusicBrainz client. Zero values take
// the documented defaults.
type MusicBrainzConfig struct {
	// BaseURL defaults to "https://musicbrainz.org/ws/2".
	BaseURL string
	// UserAgent is required by MusicBrainz etiquette; defaults to the
	// WaxDeck identifying string.
	UserAgent string
	// HTTPClient defaults to one of the package's own.
	HTTPClient *http.Client
	// MinInterval defaults to 1100ms (etiquette: one request per second).
	MinInterval time.Duration
	// CacheTTL defaults to 7 days (release data is stable).
	CacheTTL time.Duration
	// Log receives a Debug line for each answer (nil discards).
	Log *slog.Logger
	// Rests is told when MusicBrainz is left alone; nil for none.
	Rests *Rests
}

// MusicBrainz looks up releases against the MusicBrainz web service. It
// serves the match engine's candidate lookups; fingerprint resolution
// belongs to AcoustID (see Source).
type MusicBrainz struct {
	base string
	ttl  time.Duration
	core *core
}

// NewMusicBrainz builds a client from cfg, applying defaults for zero
// fields.
func NewMusicBrainz(cfg MusicBrainzConfig) *MusicBrainz {
	base := cfg.BaseURL
	if base == "" {
		base = "https://musicbrainz.org/ws/2"
	}
	ua := cfg.UserAgent
	if ua == "" {
		ua = defaultUserAgent
	}
	interval := cfg.MinInterval
	if interval == 0 {
		interval = 1100 * time.Millisecond
	}
	ttl := cfg.CacheTTL
	if ttl == 0 {
		ttl = 7 * 24 * time.Hour
	}
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	core := withLog(cfg.Rests.watch(newCore("musicbrainz", cfg.HTTPClient, ua, interval)), log)
	return &MusicBrainz{
		base: strings.TrimRight(base, "/"),
		ttl:  ttl,
		core: core,
	}
}

// Minimal shapes for the JSON actually consumed; everything else in the
// MusicBrainz payload is ignored.
type mbArtistCredit struct {
	Name       string `json:"name"`
	JoinPhrase string `json:"joinphrase"`
	Artist     *struct {
		ID string `json:"id"`
	} `json:"artist"`
}

type mbLabelInfo struct {
	CatalogNumber string `json:"catalog-number"`
	Label         *struct {
		Name string `json:"name"`
	} `json:"label"`
}

type mbRecording struct {
	ID     string   `json:"id"`
	Length *int     `json:"length"`
	ISRCs  []string `json:"isrcs,omitempty"`
}

type mbTrack struct {
	Position     int              `json:"position"`
	Title        string           `json:"title"`
	Length       *int             `json:"length"`
	Recording    *mbRecording     `json:"recording"`
	ArtistCredit []mbArtistCredit `json:"artist-credit"`
}

type mbMedium struct {
	Position int `json:"position"`
	// Title is null or empty for a disc without one.
	Title string `json:"title,omitempty"`
	// Format is null for a medium of unknown format.
	Format     string    `json:"format"`
	TrackCount int       `json:"track-count"`
	Tracks     []mbTrack `json:"tracks"`
}

type mbReleaseGroup struct {
	ID               string   `json:"id"`
	FirstReleaseDate string   `json:"first-release-date"`
	PrimaryType      string   `json:"primary-type"`
	SecondaryTypes   []string `json:"secondary-types"`
}

type mbRelease struct {
	ID             string           `json:"id"`
	Title          string           `json:"title"`
	Date           string           `json:"date"`
	Country        string           `json:"country"`
	Barcode        string           `json:"barcode"`
	Disambiguation string           `json:"disambiguation"`
	Status         string           `json:"status"`
	ArtistCredit   []mbArtistCredit `json:"artist-credit"`
	ReleaseGroup   *mbReleaseGroup  `json:"release-group"`
	LabelInfo      []mbLabelInfo    `json:"label-info"`
	Media          []mbMedium       `json:"media"`
	CoverArt       *struct {
		Front bool `json:"front"`
	} `json:"cover-art-archive"`
}

// mbSearchRelease is a release as a recording search lists it, its group
// inline.
type mbSearchRelease struct {
	ID           string          `json:"id"`
	Title        string          `json:"title"`
	ReleaseGroup *mbReleaseGroup `json:"release-group"`
}

// ReleaseByMBID fetches one release with its tracklist. A 404, or a 400 for
// an id that is no MBID, is a clean miss: (nil, nil).
func (m *MusicBrainz) ReleaseByMBID(ctx context.Context, mbid string) (*match.Release, error) {
	q := url.Values{}
	q.Set("inc", "recordings artist-credits release-groups labels isrcs")
	q.Set("fmt", "json")
	u := m.base + "/release/" + url.PathEscape(mbid) + "?" + q.Encode()
	body, status, err := m.core.getReduced(ctx, u, "", m.ttl, func(b []byte) ([]byte, error) {
		r, err := reduceBody[mbRelease](b)
		if err != nil {
			return nil, fmt.Errorf("providers: decode musicbrainz release %s: %w", mbid, err)
		}
		return r, nil
	})
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusBadRequest:
		return nil, nil
	default:
		return nil, fmt.Errorf("providers: musicbrainz release %s: status %d", mbid, status)
	}
	var rel mbRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("providers: decode musicbrainz release %s: %w", mbid, err)
	}
	return mapMBRelease(&rel, ""), nil
}

// RecordingMBIDByISRC resolves an ISRC to its recording MBID, for the
// playlist importer's strong-identifier upgrade. An ISRC mapping to
// several recordings takes the first (they are the same performance by
// definition; MusicBrainz splits them only for edit-history reasons).
// A 404 is a clean miss: ("", nil).
func (m *MusicBrainz) RecordingMBIDByISRC(ctx context.Context, isrc string) (string, error) {
	q := url.Values{}
	q.Set("fmt", "json")
	u := m.base + "/isrc/" + url.PathEscape(isrc) + "?" + q.Encode()
	body, status, err := m.core.get(ctx, u, m.ttl)
	if err != nil {
		return "", err
	}
	switch status {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusBadRequest:
		return "", nil
	default:
		return "", fmt.Errorf("providers: musicbrainz isrc %s: status %d", isrc, status)
	}
	var parsed struct {
		Recordings []mbRecording `json:"recordings"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("providers: decode musicbrainz isrc %s: %w", isrc, err)
	}
	if len(parsed.Recordings) == 0 {
		return "", nil
	}
	return parsed.Recordings[0].ID, nil
}

// mbBrowsePageSize is the browse limit's documented maximum. A release
// page holds at most 500 tracks, so it can come back shorter.
const mbBrowsePageSize = 100

// mbBrowseMaxPages bounds a release-group browse: ten 500-track pages
// cover a group of about 100 editions even when most are long, at a
// paced request per page.
const mbBrowseMaxPages = 10

// ReleasesByGroup fetches the releases in a release group, tracklists
// included (the browse endpoint honors inc=recordings per release), one
// page per paced request until the group is read or the page bound is
// reached. A failed first page fails the browse (a 404 is a clean miss).
// A later page's failure answers the editions read before it beside the
// error, so identification can rank them and still know the browse was cut
// short. A cancelled context is always the error alone.
func (m *MusicBrainz) ReleasesByGroup(ctx context.Context, rgMBID string) ([]*match.Release, error) {
	q := url.Values{}
	q.Set("release-group", rgMBID)
	// release-groups included for the secondary types: without them an
	// artist-credited compilation ("Greatest Hits") browses in as
	// Compilation=false and the single-file ranking preference cannot
	// see it for what it is.
	q.Set("inc", "recordings artist-credits labels release-groups isrcs")
	q.Set("fmt", "json")
	q.Set("limit", strconv.Itoa(mbBrowsePageSize))
	var out []*match.Release
	offset := 0
	for page := 0; page < mbBrowseMaxPages; page++ {
		q.Set("offset", strconv.Itoa(offset))
		u := m.base + "/release?" + q.Encode()
		var parsed mbReleasePage
		body, status, err := m.core.getReduced(ctx, u, "", m.ttl, func(b []byte) ([]byte, error) {
			r, err := reduceBody[mbReleasePage](b)
			if err != nil {
				return nil, fmt.Errorf("providers: decode musicbrainz release group %s: %w", rgMBID, err)
			}
			return r, nil
		})
		switch {
		case err != nil:
		case status == http.StatusOK:
			if derr := json.Unmarshal(body, &parsed); derr != nil {
				err = fmt.Errorf("providers: decode musicbrainz release group %s: %w", rgMBID, derr)
			}
		case status == http.StatusNotFound && page == 0:
			return nil, nil
		default:
			err = fmt.Errorf("providers: musicbrainz release group %s offset %d: status %d", rgMBID, offset, status)
		}
		if err != nil {
			if page == 0 || ctx.Err() != nil {
				return nil, err
			}
			return out, fmt.Errorf("providers: musicbrainz release group %s cut short at offset %d: %w", rgMBID, offset, err)
		}
		for i := range parsed.Releases {
			out = append(out, mapMBRelease(&parsed.Releases[i], rgMBID))
		}
		// The next page starts after what this one returned, not at the
		// limit: the track cap cuts pages short.
		offset += len(parsed.Releases)
		if len(parsed.Releases) == 0 || offset >= parsed.Count {
			break
		}
	}
	return out, nil
}

// mbReleasePage is a release browse page as read: the group's release count
// and each release in the shape mapMBRelease reads.
type mbReleasePage struct {
	Count    int         `json:"release-count"`
	Releases []mbRelease `json:"releases"`
}

// reduceBody keeps what T reads of a body. A browse page is up to 500 tracks
// as MusicBrainz sends it, a boxed set's lookup hundreds, and both land in one
// cache.
func reduceBody[T any](body []byte) ([]byte, error) {
	var kept T
	if err := json.Unmarshal(body, &kept); err != nil {
		return nil, err
	}
	return json.Marshal(kept)
}

// SearchReleases finds releases by album artist and title text. Search
// results carry no recordings, so the top hits are hydrated through
// ReleaseByMBID (cached and paced). A hit that answers not found is skipped.
// A hit whose lookup fails is skipped, and the releases that hydrated are
// returned beside the failure (hydrationOutcome). A 400 (bad lucene edge
// case) or 404 is a clean miss.
func (m *MusicBrainz) SearchReleases(ctx context.Context, artist, album string, trackCount int) ([]*match.Release, error) {
	_ = trackCount // reserved for search refinement; the engine scores tracklists itself
	query := "release:" + luceneQuote(album)
	if artist != "" {
		query += " AND artist:" + luceneQuote(artist)
	}
	q := url.Values{}
	q.Set("query", query)
	q.Set("fmt", "json")
	q.Set("limit", "8")
	u := m.base + "/release?" + q.Encode()
	body, status, err := m.core.get(searchCtx(ctx), u, m.ttl)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusBadRequest, http.StatusNotFound:
		return nil, nil
	default:
		return nil, fmt.Errorf("providers: musicbrainz search: status %d", status)
	}
	var parsed struct {
		Releases []struct {
			ID string `json:"id"`
		} `json:"releases"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("providers: decode musicbrainz search: %w", err)
	}
	var out []*match.Release
	var hy hydrationFailures
	for i, hit := range parsed.Releases {
		if i >= 5 {
			break
		}
		rel, err := m.ReleaseByMBID(ctx, hit.ID)
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("providers: musicbrainz search hydration: %w", ctx.Err())
			}
			hy.add(err)
			continue
		}
		hy.lookups++
		if rel != nil {
			out = append(out, rel)
		}
	}
	return out, hy.outcome("release search")
}

// hydrationFailures counts the release lookups behind a search that failed
// (a lookup answering not found is a miss, not a failure) and keeps the
// first error.
type hydrationFailures struct {
	lookups, failed int
	first           error
}

func (h *hydrationFailures) add(err error) {
	h.lookups++
	h.failed++
	if h.first == nil {
		h.first = err
	}
}

// outcome is the error a search answers beside the releases it hydrated: nil
// when every lookup answered, else how many failed and the first failure, so
// a caller neither reads a miss nor takes a partial answer for a whole one.
func (h hydrationFailures) outcome(search string) error {
	if h.failed == 0 {
		return nil
	}
	return fmt.Errorf("providers: musicbrainz %s hydration: %d of %d lookups failed: %w", search, h.failed, h.lookups, h.first)
}

// namedBoost is the Lucene boost on the named title's phrase in a recording
// search: a hit holding it also holds the song's phrase, and the boost puts
// it above every hit that holds the song's alone.
const namedBoost = 3

// mbListing is a recording search reduced to what is read from it, which is
// what the cache holds: a page of a hundred hits is megabytes as MusicBrainz
// sends it, every hit listing its releases in full, and like this some 150
// bytes a hit and 40 a release.
type mbListing struct {
	// Count is how many hits the search counted, listed or not.
	Count int `json:"count"`
	// Releases is how many distinct releases the hits listed.
	Releases   int        `json:"releases"`
	Recordings []mbListed `json:"recordings"`
}

// mbListed is one hit. Releases are the ids of every release carrying it,
// ranked as covers are (album, single, the rest, compilations behind): a
// spread reaches a few, and any of them may be one the library holds. Album is
// the first of them titled as the album the search was reduced for.
type mbListed struct {
	ID       string   `json:"id"`
	Score    int      `json:"score"`
	Title    string   `json:"title"`
	Artist   string   `json:"artist,omitempty"`
	LengthMS int      `json:"length,omitempty"`
	Releases []string `json:"releases,omitempty"`
	Album    string   `json:"album,omitempty"`
}

// reduceRecordingSearch turns a recording search body into its mbListing,
// keeping each hit's release titled as album (match.AlbumKey; "" for none).
func reduceRecordingSearch(body []byte, album string) ([]byte, error) {
	var parsed struct {
		Count      int `json:"count"`
		Recordings []struct {
			ID           string            `json:"id"`
			Score        int               `json:"score"`
			Title        string            `json:"title"`
			Length       *int              `json:"length"`
			ArtistCredit []mbArtistCredit  `json:"artist-credit"`
			Releases     []mbSearchRelease `json:"releases"`
		} `json:"recordings"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("providers: decode musicbrainz recording search: %w", err)
	}
	listing := mbListing{Count: parsed.Count, Recordings: make([]mbListed, 0, len(parsed.Recordings))}
	listed := make(map[string]bool)
	for _, rec := range parsed.Recordings {
		l := mbListed{ID: rec.ID, Score: rec.Score, Title: rec.Title, Artist: joinCredit(rec.ArtistCredit)}
		if rec.Length != nil {
			l.LengthMS = *rec.Length
		}
		slices.SortStableFunc(rec.Releases, func(a, b mbSearchRelease) int {
			return coverReleaseRank(a.ReleaseGroup) - coverReleaseRank(b.ReleaseGroup)
		})
		for _, rel := range rec.Releases {
			if rel.ID == "" {
				continue
			}
			listed[rel.ID] = true
			if !slices.Contains(l.Releases, rel.ID) {
				l.Releases = append(l.Releases, rel.ID)
			}
			if album != "" && l.Album == "" && match.AlbumKey(rel.Title) == album {
				l.Album = rel.ID
			}
		}
		listing.Recordings = append(listing.Recordings, l)
	}
	listing.Releases = len(listed)
	return json.Marshal(listing)
}

// SearchRecordings finds releases carrying a recording that matches the artist
// and track title, each asked for as a phrase: a title holding more than the
// song ("Song (Live at X)") matches nothing, which is why title is the song
// alone. named, the title with what names the recording kept, is asked for
// beside it in the same request, boosted (namedBoost): a popular song has
// more plain-titled recordings than a page lists, and the one named would
// sit past them. It is the descriptive path for loose tracks, and for a unit
// whose album no release search found: the recording search lists a page of match.RecordingSearchPage hits with the
// releases each appears on, and match.SpreadReleases picks which are hydrated
// through ReleaseByMBID (cached and paced), a release titled as album (the
// album the unit names) first, then the hits titled as named, then the first
// match.RecordingSearchSpread: one search and at most
// match.RecordingSearchCap lookups, spread over several recordings, each
// recording's releases ranked as covers are (album, single, the rest,
// compilations behind). Every listed recording is answered as well, with its
// score and every release it is on, from the same listing; and whether
// releases were listed that were not hydrated, and hits counted that were not
// listed. A lookup that fails is
// skipped, and what hydrated is returned beside the failure; a 400 (bad
// lucene edge case) or 404 is a clean miss.
func (m *MusicBrainz) SearchRecordings(ctx context.Context, artist, title, named, album string) (match.RecordingSearch, error) {
	var res match.RecordingSearch
	if strings.TrimSpace(title) == "" {
		return res, nil
	}
	query := "recording:" + luceneQuote(title)
	if strings.TrimSpace(named) != "" {
		query = "(" + query + " OR recording:" + luceneQuote(named) + "^" + strconv.Itoa(namedBoost) + ")"
	}
	if artist != "" {
		query += " AND artist:" + luceneQuote(artist)
	}
	q := url.Values{}
	q.Set("query", query)
	q.Set("fmt", "json")
	q.Set("limit", strconv.Itoa(match.RecordingSearchPage))
	u := m.base + "/recording?" + q.Encode()
	key := match.AlbumKey(album)
	variant := ""
	if key != "" {
		variant = "album=" + url.QueryEscape(key)
	}
	body, status, err := m.core.getReduced(searchCtx(ctx), u, variant, m.ttl, func(b []byte) ([]byte, error) {
		return reduceRecordingSearch(b, key)
	})
	if err != nil {
		return res, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusBadRequest, http.StatusNotFound:
		return res, nil
	default:
		return res, fmt.Errorf("providers: musicbrainz recording search: status %d", status)
	}
	var listing mbListing
	if err := json.Unmarshal(body, &listing); err != nil {
		return res, fmt.Errorf("providers: decode musicbrainz recording search: %w", err)
	}
	res.Unlisted = listing.Count > len(listing.Recordings)
	hits := make([]match.SearchHit, len(listing.Recordings))
	for i, rec := range listing.Recordings {
		res.Listed = append(res.Listed, match.ListedRecording{
			MBID: rec.ID, Title: rec.Title, Artist: rec.Artist, Score: rec.Score,
			DurationSec: float64(rec.LengthMS) / 1000, Releases: rec.Releases,
		})
		hits[i] = match.SearchHit{Title: rec.Title, Releases: rec.Releases}
		if rec.Album != "" {
			hits[i].Albums = map[string]string{key: rec.Album}
		}
	}
	ids := match.SpreadReleases(hits, named, album)
	res.Capped = listing.Releases > len(ids)
	var hy hydrationFailures
	for _, id := range ids {
		rel, err := m.ReleaseByMBID(ctx, id)
		if err != nil {
			if ctx.Err() != nil {
				return match.RecordingSearch{}, fmt.Errorf("providers: musicbrainz recording hydration: %w", ctx.Err())
			}
			hy.add(err)
			continue
		}
		hy.lookups++
		if rel != nil {
			res.Releases = append(res.Releases, rel)
		}
	}
	return res, hy.outcome("recording search")
}

// ReleaseMBIDsForRecording answers the releases an announced artist and
// title sit on, best first, or nothing when the search matched nothing.
//
// A search rather than SearchRecordings, deliberately: that one hydrates
// up to five releases to build full candidates, which is five more paced
// round trips than a cover needs. This reads the release ids the search
// already returned and costs one request.
//
// Several rather than one, because having a release is not having a
// picture of it: the caller asks the archive in this order and stops at
// the first that answers.
//
// Ranked rather than taken in search order, which is what the index
// happened to store and puts compilations first about as often as not -
// so a song on the radio drew a greatest-hits sleeve it was never
// released on. Album, then single, then the rest, compilations behind
// their own kind; the search order breaks ties, so the best-matching
// recording still wins between two releases of the same kind.
func (m *MusicBrainz) ReleaseMBIDsForRecording(ctx context.Context, artist, title string) ([]string, error) {
	if strings.TrimSpace(title) == "" {
		return nil, nil
	}
	query := "recording:" + luceneQuote(title)
	if artist != "" {
		query += " AND artist:" + luceneQuote(artist)
	}
	q := url.Values{}
	q.Set("query", query)
	q.Set("fmt", "json")
	q.Set("limit", "3")
	body, status, err := m.core.get(ctx, m.base+"/recording?"+q.Encode(), m.ttl)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusBadRequest, http.StatusNotFound:
		return nil, nil
	default:
		return nil, fmt.Errorf("providers: musicbrainz recording search: status %d", status)
	}
	// The search index embeds each release's group inline, types
	// included, so the ranking below costs no extra request.
	var parsed struct {
		Recordings []struct {
			Releases []struct {
				ID           string          `json:"id"`
				ReleaseGroup *mbReleaseGroup `json:"release-group"`
			} `json:"releases"`
		} `json:"recordings"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("providers: decode musicbrainz recording search: %w", err)
	}
	type candidate struct {
		id   string
		rank int
	}
	// Every release in the body, not a prefix of it: truncating first
	// would rank whatever the index happened to list early, which is the
	// ordering this exists to distrust - a song on two dozen compilations
	// would fill the cut and the album behind them would never be seen.
	// The body is already read and capped, so this costs nothing upstream.
	seen := map[string]bool{}
	var pool []candidate
	for _, rec := range parsed.Recordings {
		for _, rel := range rec.Releases {
			if rel.ID == "" || seen[rel.ID] {
				continue
			}
			seen[rel.ID] = true
			pool = append(pool, candidate{rel.ID, coverReleaseRank(rel.ReleaseGroup)})
		}
	}
	slices.SortStableFunc(pool, func(a, b candidate) int { return a.rank - b.rank })
	walk := pool[:min(len(pool), maxCoverReleases)]
	out := make([]string, len(walk))
	for i, c := range walk {
		out[i] = c.id
	}
	return out, nil
}

// coverReleaseRank orders one release by how likely it is to carry the
// picture somebody means by this song: album, single, then everything
// else, with compilations behind their own kind. An unknown or absent
// group ranks with the rest rather than being dropped - a release with
// a cover is still a cover.
func coverReleaseRank(rg *mbReleaseGroup) int {
	if rg == nil {
		return 2
	}
	rank := 2
	switch {
	case strings.EqualFold(rg.PrimaryType, "Album"):
		rank = 0
	case strings.EqualFold(rg.PrimaryType, "Single"):
		rank = 1
	}
	if isCompilation(rg.SecondaryTypes) {
		rank += 3
	}
	return rank
}

func isCompilation(secondaryTypes []string) bool {
	return slices.ContainsFunc(secondaryTypes, func(st string) bool {
		return strings.EqualFold(st, "Compilation")
	})
}

// maxCoverReleases bounds how many of a recording's releases are worth
// asking the archive about.
//
// More than one because a recording is on many releases and only some
// carry art: a single is routinely entered twice, once for the digital
// release nobody uploaded a sleeve for and once for the album that has
// one. Taking the first and stopping is why a current chart track drew
// nothing while its cover sat in the archive one release along. Bounded
// because the tail is long and each miss is another paced request.
const maxCoverReleases = 6

// LookupFingerprint is not a MusicBrainz capability; the composite Source
// routes fingerprints to AcoustID. Returning an error here keeps a bare
// MusicBrainz from silently claiming the whole CandidateSource port.
func (m *MusicBrainz) LookupFingerprint(ctx context.Context, fp match.Fingerprint) ([]match.FingerprintHit, error) {
	return nil, errors.New("providers: fingerprint lookup requires acoustid")
}

// luceneQuote wraps s in a quoted lucene phrase. Inside quotes only the
// backslash and the quote character need escaping.
func luceneQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// mapMBRelease converts a MusicBrainz release payload to the engine's
// shape. groupMBID overrides the release-group id for browse responses,
// which omit the release-group block.
func mapMBRelease(rel *mbRelease, groupMBID string) *match.Release {
	artist := joinCredit(rel.ArtistCredit)
	out := &match.Release{
		MBID:             rel.ID,
		ReleaseGroupMBID: groupMBID,
		Title:            rel.Title,
		Artist:           artist,
		Year:             yearFromDate(rel.Date),
		Media:            len(rel.Media),
		Country:          rel.Country,
		Barcode:          rel.Barcode,
		VariousArtists:   variousArtists(rel.ArtistCredit),
		Disambiguation:   rel.Disambiguation,
		Status:           rel.Status,
		Format:           mediaFormat(rel.Media),
		Credits:          creditIDs(rel.ArtistCredit),
	}
	if rel.CoverArt != nil {
		out.Front = new(rel.CoverArt.Front)
	}
	if rel.ReleaseGroup != nil {
		if out.ReleaseGroupMBID == "" {
			out.ReleaseGroupMBID = rel.ReleaseGroup.ID
		}
		if out.Year == 0 {
			out.Year = yearFromDate(rel.ReleaseGroup.FirstReleaseDate)
			out.GroupYear = out.Year > 0
		}
		out.GroupType = groupType(rel.ReleaseGroup)
		out.Compilation = isCompilation(rel.ReleaseGroup.SecondaryTypes)
	}
	var labels, numbers []string
	for _, li := range rel.LabelInfo {
		numbers = append(numbers, li.CatalogNumber)
		if li.Label != nil {
			labels = append(labels, li.Label.Name)
		}
	}
	out.Label, out.CatalogNumber = joinNamed(labels), joinNamed(numbers)
	for di, medium := range rel.Media {
		disc := cmp.Or(medium.Position, di+1)
		total := cmp.Or(medium.TrackCount, len(medium.Tracks))
		for _, tr := range medium.Tracks {
			rt := match.ReleaseTrack{
				Title:        tr.Title,
				Disc:         disc,
				Position:     tr.Position,
				TrackTotal:   total,
				DiscSubtitle: strings.TrimSpace(medium.Title),
			}
			length := tr.Length
			if tr.Recording != nil {
				rt.RecordingMBID = tr.Recording.ID
				rt.ISRCs = tr.Recording.ISRCs
				if length == nil {
					length = tr.Recording.Length
				}
			}
			if length != nil {
				rt.DurationSec = float64(*length) / 1000
			}
			// The track artist is carried only when it differs from the
			// release artist; the engine treats empty as "same artist".
			if ta := joinCredit(tr.ArtistCredit); ta != artist {
				rt.Artist = ta
				rt.Credits = creditIDs(tr.ArtistCredit)
			}
			out.Tracks = append(out.Tracks, rt)
		}
	}
	return out
}

// variousArtistsMBID is MusicBrainz's own Various Artists, which a release
// may credit under another name ("Varios Artistas").
const variousArtistsMBID = "89ad4ac3-39f7-470e-963a-56509c546377"

// variousArtists reports whether a credit is Various Artists alone.
func variousArtists(credits []mbArtistCredit) bool {
	if len(credits) == 1 && credits[0].Artist != nil && credits[0].Artist.ID == variousArtistsMBID {
		return true
	}
	return strings.EqualFold(joinCredit(credits), "Various Artists")
}

// groupType is a release group's type as WaxBin stores one, by the rule of
// its own MusicBrainz provider (enrich's mapReleaseGroupType, unexported).
func groupType(rg *mbReleaseGroup) string {
	for _, s := range rg.SecondaryTypes {
		switch strings.ToLower(s) {
		case "compilation":
			return "compilation"
		case "audiobook", "audio drama", "spokenword":
			return "audiobook"
		}
	}
	switch primary := strings.ToLower(rg.PrimaryType); primary {
	case "", "ep", "single":
		return primary
	default:
		return "album"
	}
}

// joinNamed joins a release's labels or catalog numbers with "; ", each once,
// leaving out MusicBrainz's words for having none.
func joinNamed(values []string) string {
	var named []string
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || strings.EqualFold(v, "[no label]") || strings.EqualFold(v, "[none]") || slices.Contains(named, v) {
			continue
		}
		named = append(named, v)
	}
	return strings.Join(named, "; ")
}

// joinCredit renders an artist-credit list as MusicBrainz displays it:
// each name followed by its join phrase.
func joinCredit(credits []mbArtistCredit) string {
	var b strings.Builder
	for _, c := range credits {
		b.WriteString(c.Name)
		b.WriteString(c.JoinPhrase)
	}
	return b.String()
}

// creditIDs lists the credited artists with their MusicBrainz ids, each
// under the name it is credited as. A credit with no artist id is left out.
func creditIDs(credits []mbArtistCredit) []match.ArtistCredit {
	var out []match.ArtistCredit
	for _, c := range credits {
		if c.Artist != nil && c.Artist.ID != "" {
			out = append(out, match.ArtistCredit{Name: c.Name, MBID: c.Artist.ID})
		}
	}
	return out
}

// mediaFormat names a release's media as MusicBrainz does, each format
// counted in order of first appearance ("2xCD + DVD-Video"). Media of
// unknown format are left out.
func mediaFormat(media []mbMedium) string {
	var names []string
	counts := map[string]int{}
	for _, m := range media {
		if m.Format == "" {
			continue
		}
		if counts[m.Format] == 0 {
			names = append(names, m.Format)
		}
		counts[m.Format]++
	}
	parts := make([]string, 0, len(names))
	for _, n := range names {
		if c := counts[n]; c > 1 {
			parts = append(parts, strconv.Itoa(c)+"x"+n)
		} else {
			parts = append(parts, n)
		}
	}
	return strings.Join(parts, " + ")
}

// yearFromDate extracts the leading four-digit year of a MusicBrainz
// date ("1997", "1997-01-20"); 0 when absent or malformed.
func yearFromDate(d string) int {
	if len(d) < 4 {
		return 0
	}
	y, err := strconv.Atoi(d[:4])
	if err != nil || y <= 0 {
		return 0
	}
	return y
}
