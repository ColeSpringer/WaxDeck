package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oklog/ulid/v2"
	"golang.org/x/text/language"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// Radio is internet radio: stations, saved stations, what is playing, listens and logos.
type Radio struct {
	*core
	// radioHTTP is the guarded client for radio streams and the
	// station directory, built on first use; allowPrivateRadioHosts
	// relaxes its SSRF guard. It carries no overall timeout (radio
	// streams are unbounded); bounded calls pass a request context.
	radioHTTP              *http.Client
	radioHTTPOnce          sync.Once
	allowPrivateRadioHosts bool
	// radioTitleFresh is how long an observed title outlives the last
	// metadata block; radioTitleFreshFor is its default.
	radioTitleFresh time.Duration
	// radioArtBudget bounds one external artwork lookup;
	// radioArtLookupBudget is its default and its only production value.
	// Tests set it short to reach the deadline without waiting a minute.
	radioArtBudget time.Duration
	// radioWake wakes the clients tuned to one station when its face has
	// something new. Set by SetRadioInvalidator; unset is a no-op.
	radioWake          atomic.Pointer[func(stationPID string)]
	radioDirectoryBase string
	// radioDirectoryMirrorList overrides mirror discovery, and
	// radioMirrors caches what discovery found. radioMirrorCold holds
	// the mirrors that just failed, which sort last for a few minutes
	// rather than being dropped: on an afternoon where the whole
	// directory is unwell, dropping them would leave nothing to ask.
	radioDirectoryMirrorList []string
	radioMirrors             []string
	radioMirrorsAt           time.Time
	radioMirrorCold          map[string]time.Time
	radioMirrorsMu           sync.Mutex
	// nowPlayingMemos caches the last ICY-title-to-track resolution per
	// listener and station, so a poll that changes nothing costs no FTS.
	nowPlayingMemos  map[string]nowPlayingMemo
	nowPlayingMemoMu sync.Mutex
	// radioTitles holds each station's last proxy-observed in-stream
	// title; process-local on purpose (a title only exists while this
	// process is proxying the stream).
	radioTitles   map[string]radioTitle
	radioTitlesMu sync.Mutex
	// radioLogos caches fetched station logos, and the stations found to
	// have none, so a household browsing the dial does not re-fetch the
	// same favicons once per device. Memory only and bounded by bytes:
	// logos are decoration, and losing them at restart costs one fetch
	// each. radioLogosOrder is insertion order, for eviction.
	// radioLogoFlights are the fetches in progress, keyed by station pid,
	// so two callers asking for one logo at the same moment cost one
	// request to the station host rather than two. A dial and a grid draw
	// the same station on one paint and two devices paint at once, and
	// against a dead host each of those is a ten-second wait.
	// radioLogoHints are logo URLs tried ahead of discovery: a station's
	// Icy-Logo, or a picture it repeated song after song. radioIcyLogos
	// and radioDirectoryLogos are only the logos stations declared.
	// radioWarmSlots bounds concurrent warm lookups: a client restoring
	// a whole station list creates in a burst, and an unbounded fan-out
	// of discovery flights (each up to the 12s budget) is a lot of
	// sockets for pictures. Queued warms hold only their claim; paints
	// join the flight and wait the same either way.
	radioLogos          map[string]radioLogo
	radioLogosOrder     []string
	radioLogosBytes     int
	radioLogoFlights    map[string]chan struct{}
	radioLogoHints      map[string]string
	radioIcyLogos       map[string]string
	radioDirectoryLogos map[string]string
	radioLogosMu        sync.Mutex
	radioWarmSlots      chan struct{}
	// radioListenFloor mirrors Config.RadioListenMinListen, resolved.
	radioListenFloor time.Duration
	// radioArtResolver mirrors Config.RadioArtResolver, and
	// radioArtCache holds what it has answered.
	radioArtResolver RadioArtResolver
	radioArtCache    radioArt
	// radioWrites hands radio bookkeeping from the goroutine relaying a
	// listener's audio to the writer Open starts. Everything the relay
	// loop does that touches SQLite goes through here, and nothing else
	// in that loop does.
	radioWrites chan radioWrite
	// radioWriteDone, when set, is called after each queued piece of
	// bookkeeping has been written, so a test can wait for the writer
	// instead of sleeping; nothing in the server sets it. Atomic because
	// the writer is already running by the time a test can install one.
	radioWriteDone atomic.Pointer[func()]
}

func newRadio(c *core, cfg Config) *Radio {
	return &Radio{
		core:                     c,
		allowPrivateRadioHosts:   cfg.AllowPrivateRadioHosts,
		radioTitleFresh:          cmp.Or(cfg.RadioTitleFreshFor, radioTitleFreshFor),
		radioArtBudget:           radioArtLookupBudget,
		radioDirectoryBase:       cfg.RadioDirectoryBase,
		radioDirectoryMirrorList: cfg.RadioDirectoryMirrors,
		radioTitles:              map[string]radioTitle{},
		radioLogos:               map[string]radioLogo{},
		radioLogoFlights:         map[string]chan struct{}{},
		radioWarmSlots:           make(chan struct{}, 4),
		radioListenFloor:         cmp.Or(cfg.RadioListenMinListen, RadioListenMinListen),
		radioArtResolver:         cfg.RadioArtResolver,
		radioWrites:              make(chan radioWrite, radioWriteQueue),
	}
}

// RadioStation is the API-facing station shape.
type RadioStation struct {
	PID         string
	Name        string
	StreamURL   string
	HomepageURL string
	LogoURL     string
	CreatedAt   time.Time
}

// RadioStationEdit is the create and update request.
type RadioStationEdit struct {
	Name        string
	StreamURL   string
	HomepageURL string
	LogoURL     string
}

// RadioDirectoryEntry is one station directory match.
type RadioDirectoryEntry struct {
	Name        string
	StreamURL   string
	HomepageURL string
	LogoURL     string
	Tags        string
	Country     string
	// CountryCode is the directory's ISO 3166-1 alpha-2 code, used to
	// rank a listener's own country first. Country is the display name
	// ("The Netherlands") and cannot do that job: matching it against a
	// BCP 47 region subtag would need a name table, which is a worse
	// answer than reading the code the directory already sends. Not on
	// the wire; ranking happens here.
	CountryCode string
	Codec       string
	BitrateKbps int
}

// defaultRadioDirectoryBase is the public radio-browser instance.
const defaultRadioDirectoryBase = "https://all.api.radio-browser.info"

// Stations lists the shared station library by name.
func (l *Radio) Stations(ctx context.Context) ([]RadioStation, error) {
	rows, err := l.db.ListRadioStations(ctx)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	out := make([]RadioStation, 0, len(rows))
	for _, r := range rows {
		out = append(out, radioStationDTO(r))
	}
	sort.Slice(out, func(i, j int) bool { return comesBefore(out[i].Name, out[i].PID, out[j].Name, out[j].PID) })
	return out, nil
}

// StationByPID reads one station.
func (l *Radio) StationByPID(ctx context.Context, apiStationPID string) (RadioStation, error) {
	row, err := l.stationRow(ctx, apiStationPID)
	if err != nil {
		return RadioStation{}, err
	}
	return radioStationDTO(row), nil
}

// CreateRadioStation adds a station to the shared library.
func (l *Radio) CreateRadioStation(ctx context.Context, uc *UserCtx, edit RadioStationEdit) (RadioStation, error) {
	row, err := l.validateStationEdit(ctx, edit)
	if err != nil {
		return RadioStation{}, err
	}
	row.ID = ulid.Make().String()
	row.CreatedBy = uc.ID
	row.CreatedAtNS = time.Now().UnixNano()
	if err := l.db.CreateRadioStation(ctx, row); err != nil {
		if errors.Is(err, wdb.ErrConflict) {
			return RadioStation{}, &Error{Kind: KindConflict, Msg: "a station with this stream URL already exists, or the station cap is reached"}
		}
		return RadioStation{}, &Error{Kind: KindInternal, Err: err}
	}
	station := radioStationDTO(row)
	// Warm the logo now rather than on the first paint, which raced the
	// client's own artwork timeout and was abandoned with it.
	l.warmRadioLogo(station.PID, row)
	return station, nil
}

// UpdateRadioStation replaces a station's fields.
func (l *Radio) UpdateRadioStation(ctx context.Context, apiStationPID string, edit RadioStationEdit) (RadioStation, error) {
	existing, err := l.stationRow(ctx, apiStationPID)
	if err != nil {
		return RadioStation{}, err
	}
	row, err := l.validateStationEdit(ctx, edit)
	if err != nil {
		return RadioStation{}, err
	}
	row.ID = existing.ID
	row.CreatedBy = existing.CreatedBy
	row.CreatedAtNS = existing.CreatedAtNS
	if err := l.db.UpdateRadioStation(ctx, row); err != nil {
		switch {
		case errors.Is(err, wdb.ErrNotFound):
			return RadioStation{}, errNotFound("no station " + apiStationPID)
		case errors.Is(err, wdb.ErrConflict):
			return RadioStation{}, &Error{Kind: KindConflict, Msg: "a station with this stream URL already exists"}
		}
		return RadioStation{}, &Error{Kind: KindInternal, Err: err}
	}
	// The logo cache is keyed by pid, which an edit does not change, so
	// fresh inputs would be shadowed by a day-old copy of the old
	// answer. All three feed the lookup: the declared URL directly, the
	// homepage and stream through discovery. The re-warm is the create
	// path's reasoning applied to an edit - the new answer is resolved
	// now, not at somebody's first paint.
	if row.LogoURL != existing.LogoURL ||
		row.HomepageURL != existing.HomepageURL ||
		row.StreamURL != existing.StreamURL {
		l.forgetRadioLogo(apiStationPID)
		l.warmRadioLogo(apiStationPID, row)
	}
	return radioStationDTO(row), nil
}

// DeleteRadioStation removes a station.
func (l *Radio) DeleteRadioStation(ctx context.Context, apiStationPID string) error {
	row, err := l.stationRow(ctx, apiStationPID)
	if err != nil {
		return err
	}
	if err := l.db.DeleteRadioStation(ctx, row.ID); err != nil {
		if errors.Is(err, wdb.ErrNotFound) {
			return errNotFound("no station " + apiStationPID)
		}
		return &Error{Kind: KindInternal, Err: err}
	}
	// PIDs are ULIDs and never reused, so this reclaims the bytes rather
	// than preventing a stale hit.
	l.forgetRadioLogo(apiStationPID)
	l.forgetRadioTitle(apiStationPID)
	return nil
}

// StreamSource resolves a station's stream URL for the proxy,
// re-checking its shape at fetch time (the row may predate a policy
// change). Its address is not resolved here: the proxy's client refuses
// a private one as it dials, and RadioDialRefusal says so in the words
// the save-time check uses.
func (l *Radio) StreamSource(ctx context.Context, apiStationPID string) (string, error) {
	row, err := l.stationRow(ctx, apiStationPID)
	if err != nil {
		return "", err
	}
	if _, err := streamURLShape(row.StreamURL); err != nil {
		return "", err
	}
	// Kept as the stream opens, the one moment the proxy asks: a picture
	// the station announces at its own logo's URL is that logo, and
	// knowing it now spares the first song being handed it for a cover.
	l.noteRadioDirectoryLogo(apiStationPID, row.LogoURL)
	return row.StreamURL, nil
}

// SearchRadioDirectory queries the public station directory by name,
// then ranks the listener's own country first.
//
// The ranking is a stable partition rather than a `countrycode` filter
// on the query, and the difference matters to someone searching for a
// station they already know: a filter would hide a good foreign match
// entirely, where a partition only moves it down.
// The directory is a volunteer pool of mirrors behind one round-robin
// name, so a single sick mirror used to be the whole feature failing:
// the pooled connection pinned it and every retry landed back on it.
// One search may therefore try a few mirrors before giving up, and a
// mirror that just failed sorts last for a few minutes afterwards.
func (l *Radio) SearchRadioDirectory(ctx context.Context, uc *UserCtx, q string, limit int) ([]RadioDirectoryEntry, error) {
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var (
		raw       []radioDirectoryRow
		answered  bool
		attempts  int
		throttles int
		lastErr   error
		lastCode  int
	)
	for _, base := range l.directoryMirrors(callCtx) {
		if attempts >= radioMirrorAttempts {
			break
		}
		attempts++
		body, code, err := l.fetchRadioDirectory(callCtx, base, q, limit)
		if err == nil && code == http.StatusOK {
			rows, decodeErr := decodeRadioDirectory(body)
			if decodeErr == nil {
				raw, answered = rows, true
				break
			}
			// A 200 that is not a list of stations is a sick mirror
			// answering rather than an answer: an empty body, an error
			// page, or the JSON literal `null` - which unmarshals
			// cleanly into nothing and would otherwise be reported as
			// "no stations match" while healthy mirrors went unasked.
			err = decodeErr
		}
		// The caller went away. A directory search is typeahead-shaped,
		// so every keystroke cancels the one before it, and the fetch
		// returns instantly with a context error. That says nothing
		// about the mirror it was talking to, and cooling it here would
		// put five healthy hosts at the back of the queue for five
		// minutes because somebody typed five letters.
		if callCtx.Err() != nil {
			break
		}
		// A 4xx that is not a throttle is this request's own fault, and
		// every other mirror would repeat it. Asking them anyway would
		// spend the budget to hear the same no three times.
		if code >= 400 && code < 500 && code != http.StatusTooManyRequests {
			return nil, &Error{Kind: KindDirectory, Msg: fmt.Sprintf("the station directory answered status %d", code)}
		}
		lastErr, lastCode = err, code
		if code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable {
			throttles++
		}
		l.coolRadioMirror(base)
	}
	if !answered {
		switch {
		// Every mirror asked said it was too busy, which is a different
		// thing from being broken and reads as one to a listener: the
		// wording matches the podcast directory's for the same state.
		case attempts > 0 && throttles == attempts:
			return nil, &Error{Kind: KindDirectory, Msg: "the station directory is busy; try again shortly", Err: lastErr}
		// Only a status worth printing. A mirror that answered 200 with
		// something that is not a list of stations lands here too, and
		// "the station directory answered status 200" tells a listener
		// nothing at all.
		case lastCode >= 400:
			return nil, &Error{Kind: KindDirectory, Msg: fmt.Sprintf("the station directory answered status %d", lastCode), Err: lastErr}
		default:
			return nil, &Error{Kind: KindDirectory, Msg: "the station directory could not be reached", Err: lastErr}
		}
	}
	out := make([]RadioDirectoryEntry, 0, len(raw))
	for _, r := range raw {
		stream := r.URLResolved
		if stream == "" {
			stream = r.URL
		}
		if stream == "" || r.Name == "" {
			continue
		}
		out = append(out, RadioDirectoryEntry{
			Name:        r.Name,
			StreamURL:   stream,
			HomepageURL: r.Homepage,
			LogoURL:     r.Favicon,
			Tags:        r.Tags,
			Country:     r.Country,
			CountryCode: r.CountryCode,
			Codec:       r.Codec,
			BitrateKbps: r.Bitrate,
		})
	}
	rankRadioByRegion(out, l.listenerRegion(ctx, uc))
	return out, nil
}

// radioDirectoryRow is one station as the directory sends it.
type radioDirectoryRow struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	URLResolved string `json:"url_resolved"`
	Homepage    string `json:"homepage"`
	Favicon     string `json:"favicon"`
	Tags        string `json:"tags"`
	Country     string `json:"country"`
	CountryCode string `json:"countrycode"`
	Codec       string `json:"codec"`
	Bitrate     int    `json:"bitrate"`
}

// decodeRadioDirectory parses a mirror's answer, refusing anything that
// is not a list. A nil result is the refusal that matters: `null` decodes
// without error into no rows at all, and reporting that as an empty
// search would turn one sick mirror into "there are no jazz stations".
func decodeRadioDirectory(body []byte) ([]radioDirectoryRow, error) {
	var rows []radioDirectoryRow
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, errors.New("the directory answered no list of stations")
	}
	return rows, nil
}

const (
	// radioMirrorAttempts bounds one search's mirror hops.
	radioMirrorAttempts = 3
	// radioMirrorTimeout is one mirror's slice of the search budget, and
	// the two multiply to fit inside it: three hops at three seconds sit
	// under the ten-second budget, where the five seconds this first had
	// meant two hanging mirrors spent the whole thing and the third
	// attempt returned instantly on a dead context. A healthy mirror
	// answers a name search in well under a second.
	radioMirrorTimeout = 3 * time.Second
	// radioMirrorLookupTimeout bounds SRV discovery, which happens at
	// most hourly and must not eat a search's budget when DNS is slow.
	radioMirrorLookupTimeout = 2 * time.Second
	// radioMirrorTTL is how long discovered mirrors are reused.
	radioMirrorTTL = time.Hour
	// radioMirrorFailTTL is how long a resolver that could not answer is
	// remembered. Some networks drop SRV entirely, and without a
	// negative memory every search on such a host would spend the whole
	// lookup budget before falling back to the round-robin name -- a
	// permanent tax on the feature this change exists to speed up.
	// Shorter than the positive TTL, since DNS coming back is ordinary.
	radioMirrorFailTTL = 5 * time.Minute
	// radioMirrorCooldown is how long a failed mirror sorts last.
	radioMirrorCooldown = 5 * time.Minute
	// radioDirectorySRVName is the directory's mirror-discovery record.
	// Its targets are the per-mirror hostnames, which is what makes
	// rotation possible at all: they carry their own valid certificates,
	// where the round-robin name in defaultRadioDirectoryBase resolves
	// to a set this process cannot steer within.
	radioDirectorySRVName = "radio-browser.info"
)

// fetchRadioDirectory asks one mirror. It answers the body, the status
// it answered with (zero when it answered nothing), and the error that
// says which of those happened.
func (l *Radio) fetchRadioDirectory(ctx context.Context, base, q string, limit int) ([]byte, int, error) {
	u := base + "/json/stations/search?" + url.Values{
		"name":       {q},
		"limit":      {fmt.Sprint(limit)},
		"hidebroken": {"true"},
		"order":      {"votes"},
		"reverse":    {"true"},
	}.Encode()
	callCtx, cancel := context.WithTimeout(ctx, radioMirrorTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	// The directory asks clients to identify themselves.
	req.Header.Set("User-Agent", l.UserAgent())
	resp, err := l.client().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("the station directory answered status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

// directoryMirrors answers the bases one search may try, best
// first. A configured base answers alone; otherwise the mirrors are
// shuffled so a household spreads its load, and the ones that recently
// failed sort last.
func (l *Radio) directoryMirrors(ctx context.Context) []string {
	if base := strings.TrimRight(l.radioDirectoryBase, "/"); base != "" {
		return []string{base}
	}
	bases := l.radioDirectoryMirrorList
	if len(bases) == 0 {
		bases = l.discoverRadioMirrors(ctx)
	}
	if len(bases) == 0 {
		// DNS said nothing useful, so the round-robin name is still
		// there: no mirrors discovered leaves the old behaviour exactly
		// as it was rather than leaving the feature with no host.
		return []string{defaultRadioDirectoryBase}
	}
	out := make([]string, 0, len(bases))
	for _, base := range bases {
		if base = strings.TrimRight(base, "/"); base != "" {
			out = append(out, base)
		}
	}
	rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	cold := l.coldRadioMirrors()
	sort.SliceStable(out, func(i, j int) bool { return !cold[out[i]] && cold[out[j]] })
	return out
}

// discoverRadioMirrors resolves the directory's mirror hostnames, reusing
// the last answer for an hour so a dial full of searches costs one lookup.
func (l *Radio) discoverRadioMirrors(ctx context.Context) []string {
	l.radioMirrorsMu.Lock()
	// Both answers are cached, and the empty one for less time: the
	// question is "have we asked lately", not "did we like the reply".
	ttl := radioMirrorTTL
	if len(l.radioMirrors) == 0 {
		ttl = radioMirrorFailTTL
	}
	if !l.radioMirrorsAt.IsZero() && time.Since(l.radioMirrorsAt) < ttl {
		cached := append([]string(nil), l.radioMirrors...)
		l.radioMirrorsMu.Unlock()
		return cached
	}
	l.radioMirrorsMu.Unlock()

	lookupCtx, cancel := context.WithTimeout(ctx, radioMirrorLookupTimeout)
	defer cancel()
	var bases []string
	if _, addrs, err := net.DefaultResolver.LookupSRV(lookupCtx, "api", "tcp", radioDirectorySRVName); err == nil {
		bases = radioMirrorBases(addrs)
	}
	// A search is typeahead-shaped, so the caller going away cancels the
	// lookup instantly and says nothing whatever about DNS. Caching that
	// as "there are no mirrors" would pin the round-robin name for the
	// next five minutes - the pinned-sick-mirror failure this whole path
	// exists to end. The attempt loop already refuses to cool a mirror
	// for the same reason.
	if ctx.Err() != nil {
		l.radioMirrorsMu.Lock()
		cached := append([]string(nil), l.radioMirrors...)
		l.radioMirrorsMu.Unlock()
		return cached
	}
	l.radioMirrorsMu.Lock()
	// A resolver that stopped answering does not un-discover the mirrors
	// it named an hour ago: those are stable hostnames, and holding them
	// beats falling back to the one name they exist to replace. Only a
	// cache with nothing in it records the empty answer.
	if len(bases) > 0 || len(l.radioMirrors) == 0 {
		l.radioMirrors = bases
	}
	l.radioMirrorsAt = time.Now()
	cached := append([]string(nil), l.radioMirrors...)
	l.radioMirrorsMu.Unlock()
	return cached
}

// radioMirrorBases turns SRV targets into directory bases. The port the
// record carries is deliberately ignored: the mirrors serve HTTPS on the
// default port, and a record advertising anything else would only get a
// certificate mismatch.
func radioMirrorBases(addrs []*net.SRV) []string {
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		host := strings.TrimSuffix(a.Target, ".")
		if host == "" {
			continue
		}
		out = append(out, "https://"+host)
	}
	return out
}

// coolRadioMirror sorts a mirror last for the next few minutes.
func (l *Radio) coolRadioMirror(base string) {
	l.radioMirrorsMu.Lock()
	defer l.radioMirrorsMu.Unlock()
	if l.radioMirrorCold == nil {
		l.radioMirrorCold = map[string]time.Time{}
	}
	l.radioMirrorCold[base] = time.Now().Add(radioMirrorCooldown)
}

// coldRadioMirrors is the set still in cooldown, forgetting the ones that
// have served theirs so the map cannot grow with every mirror ever seen.
func (l *Radio) coldRadioMirrors() map[string]bool {
	l.radioMirrorsMu.Lock()
	defer l.radioMirrorsMu.Unlock()
	now := time.Now()
	cold := make(map[string]bool, len(l.radioMirrorCold))
	for base, until := range l.radioMirrorCold {
		if until.After(now) {
			cold[base] = true
			continue
		}
		delete(l.radioMirrorCold, base)
	}
	return cold
}

// listenerRegion is the region subtag of the caller's stored locale, or
// empty when there is not one.
func (l *Radio) listenerRegion(ctx context.Context, uc *UserCtx) string {
	if uc == nil {
		return ""
	}
	return regionOfLocale(l.Identity.PrefsForUser(ctx, uc.ID).Locale)
}

// regionOfLocale reads the region subtag out of a BCP 47 tag, answering
// empty when the tag does not carry one.
//
// Empty is the common answer and the correct one. A locale is optional,
// and `en` is as valid a tag as `en-US`, so most installs have nothing
// here. What is deliberately not done is inferring: x/text will happily
// resolve `en` to `US` at low confidence, and a listener in Nairobi
// getting American stations first because they picked English is worse
// than the unranked list they had. Only a region the listener actually
// wrote counts, which is what language.Exact means here.
func regionOfLocale(locale string) string {
	if locale == "" {
		return ""
	}
	tag, err := language.Parse(locale)
	if err != nil {
		return ""
	}
	region, conf := tag.Region()
	if conf != language.Exact {
		return ""
	}
	return region.String()
}

// rankRadioByRegion moves stations in the listener's own country to the
// front, in place, keeping the directory's vote order inside each half.
//
// Stability is the whole design. Vote order is the directory's ranking
// and it is a good one; this only says that between two stations the
// directory likes equally, the local one is likelier to be the one meant.
// An empty region leaves the slice untouched, which is exactly the
// behaviour installs had before this existed.
func rankRadioByRegion(entries []RadioDirectoryEntry, region string) {
	if region == "" || len(entries) < 2 {
		return
	}
	local := make([]RadioDirectoryEntry, 0, len(entries))
	rest := make([]RadioDirectoryEntry, 0, len(entries))
	for _, e := range entries {
		if strings.EqualFold(e.CountryCode, region) {
			local = append(local, e)
			continue
		}
		rest = append(rest, e)
	}
	copy(entries, local)
	copy(entries[len(local):], rest)
}

// Logo cache and fetch bounds.
const (
	// radioLogoMaxBytes caps one logo. Directory logos are favicons and
	// small cover squares; anything past this is not a logo, and the
	// read stops rather than buffering whatever a station host sends.
	radioLogoMaxBytes = 512 << 10
	// radioLogoCacheBytes bounds the whole cache. At the 500-station cap
	// with logos in the tens of kilobytes this holds the entire dial;
	// the budget exists so one household's stations cannot be turned
	// into a memory leak by a handful of stations serving 512 KB each.
	radioLogoCacheBytes = 24 << 20
	// radioLogoFreshFor is how long a fetched logo is reused. A station
	// changing its mark is a once-in-years event.
	radioLogoFreshFor = 24 * time.Hour
	// radioLogoMissFreshFor is the same for "this station has no logo we
	// can draw", which is a transient far more often (a host down, a
	// certificate expired), so it is remembered for less.
	radioLogoMissFreshFor = time.Hour
	// radioLogoTimeout bounds one upstream fetch. A logo nobody can get
	// in this long is a monogram; the grid is not waiting on it.
	radioLogoTimeout = 5 * time.Second
)

// RadioLogo is a station logo ready to serve.
type RadioLogo struct {
	Bytes    []byte
	MimeType string
	// ETag is the content-addressed validator, quoted and ready for the
	// header.
	ETag string
}

// radioLogo is one cache entry. Empty Bytes means the station has no
// logo that can be drawn, which is worth remembering too.
type radioLogo struct {
	logo    RadioLogo
	fetched time.Time
}

// freshFor is how long this entry is worth answering from. A miss gets
// the shorter one: it is worth not asking a dead host thirty times a
// paint, and it is not worth an hour of a station's new logo not drawing.
func (e radioLogo) freshFor() time.Duration {
	if len(e.logo.Bytes) == 0 {
		return radioLogoMissFreshFor
	}
	return radioLogoFreshFor
}

// radioLogoMimes are the image types a station logo may be served as,
// keyed by what the station host called it. A station answering
// text/html where a favicon used to be has no logo, and a proxy that
// passed the type through would have clients rendering an error page as
// a picture.
//
// SVG is deliberately absent, and its absence is a security boundary
// rather than a coverage gap. A station's logo URL is attacker-supplied
// in the fullest sense - any account may add a station, pointing
// anywhere - and this endpoint serves the fetched bytes from WaxDeck's
// *own* origin. An SVG opened as a document executes its script in that
// origin, so proxying one would be stored XSS with a public write path
// into it. Sanitizing SVG is a real and unforgiving job (namespaces,
// entities, xlink, CSS, foreignObject) and not one worth doing for a
// decorative favicon: a station whose mark is an SVG draws the monogram,
// which is exactly what a station with no mark draws.
//
// What is left cannot carry script, and the sniff below is what keeps
// that true: this map is only what a host *claimed*, and bytes are
// served under the type they actually are.
var radioLogoMimes = map[string]string{
	"image/jpeg":  "image/jpeg",
	"image/jpg":   "image/jpeg",
	"image/pjpeg": "image/jpeg",
	"image/png":   "image/png",
	"image/webp":  "image/webp",
	"image/gif":   "image/gif",
	// Hosts label favicons every which way; the sniff below decides. The
	// empty key is a host that named no type, which is not a claim of
	// anything, and the sniff still gates what comes back.
	"":                         "",
	"image/x-icon":             "",
	"image/vnd.microsoft.icon": "",
	"application/octet-stream": "",
	"binary/octet-stream":      "",
}

// StationLogo answers a station's logo, fetching it through the
// guarded client the stream proxy uses and caching the result.
//
// Not-found is the answer to every way there is no picture, all cached
// alike: the caller draws a monogram either way, and none of them is
// worth retrying per paint.
//
// The fetch itself runs on the server's own context, warm-style, so an
// impatient caller abandons only its wait, never the lookup: the answer
// still lands in the cache for the next paint. This is what keeps a
// slow discovery on a pre-existing station from re-running on every
// paint after each client gives up on it.
func (l *Radio) StationLogo(ctx context.Context, apiStationPID string) (RadioLogo, error) {
	row, err := l.stationRow(ctx, apiStationPID)
	if err != nil {
		// A station that is not there has no picture either.
		if KindOf(err) == KindNotFound {
			return RadioLogo{}, errNotFound("no logo for station " + apiStationPID)
		}
		return RadioLogo{}, err
	}
	l.warmRadioLogo(apiStationPID, row)
	cached, hit, wait := l.claimRadioLogo(apiStationPID)
	if hit {
		return radioLogoOrNotFound(cached, apiStationPID)
	}
	if wait == nil {
		// The warm's flight ended between the kick and this look, and
		// the look claimed a fresh one: answer it inline.
		return l.paintRadioLogoInline(ctx, apiStationPID, row)
	}
	// The warm owns the flight; wait for its answer.
	select {
	case <-wait:
	case <-ctx.Done():
		return RadioLogo{}, errNotFound("no logo for station " + apiStationPID)
	}
	cached, hit, wait = l.claimRadioLogo(apiStationPID)
	if hit {
		return radioLogoOrNotFound(cached, apiStationPID)
	}
	if wait != nil {
		// One wait is the limit: queueing behind a chain of flights
		// would report a logo missing that is not.
		return RadioLogo{}, errNotFound("no logo for station " + apiStationPID)
	}
	// The flight ended without storing - a hint arrived too late for it,
	// or the station changed under it - and this look owns a fresh
	// claim: answer it inline against the current state.
	return l.paintRadioLogoInline(ctx, apiStationPID, row)
}

// paintRadioLogoInline resolves a logo on the caller's own claim and
// context, the pre-warm shape kept for the paints that end up owning a
// flight themselves. The hint is read once, before the lookup - tested
// and then read again, a listener opening the stream between the two
// would have the branch taken on one URL and the fetch run against
// another.
func (l *Radio) paintRadioLogoInline(ctx context.Context, apiStationPID string, row wdb.RadioStation) (RadioLogo, error) {
	defer l.endRadioLogoFetch(apiStationPID)
	logo, fetchErr := l.resolveRadioLogo(ctx, row, l.logoHint(apiStationPID))
	// A failure is remembered, unreachable hosts included: thirty
	// stations behind one dead host would otherwise cost thirty
	// timed-out fetches per paint. The exception is the caller going
	// away, which says nothing about the station.
	callerLeft := fetchErr != nil && ctx.Err() != nil
	if !callerLeft {
		l.storeRadioLogo(apiStationPID, logo)
	}
	if fetchErr != nil {
		return RadioLogo{}, errNotFound("no logo for station " + apiStationPID)
	}
	return logo, nil
}

// resolveRadioLogo runs one logo lookup for a station row: the declared
// URL when the row names one, else the hint the stream's own headers
// carried, else discovery.
//
// A station whose row names no logo is not a station with no logo:
// every By-URL add and every directory entry whose favicon was blank,
// SVG, or dead arrives this way, which is most of them. Go and look
// before answering the monogram. The caller caches the result, so the
// search happens once per station per refresh window, not per paint.
func (l *Radio) resolveRadioLogo(ctx context.Context, row wdb.RadioStation, hint string) (RadioLogo, error) {
	switch {
	case row.LogoURL != "":
		return l.fetchRadioLogo(ctx, row.LogoURL)
	// What the station said about itself while somebody was listening to
	// it, which beats going looking: the operator named this URL in the
	// stream's own headers. Only tried before discovery, never instead
	// of it - a hint that does not answer falls through to the search
	// rather than costing the station its picture.
	case hint != "":
		logo, err := l.fetchRadioLogo(ctx, hint)
		if err != nil {
			return l.discoverRadioLogo(ctx, row.HomepageURL, row.StreamURL)
		}
		return logo, nil
	default:
		return l.discoverRadioLogo(ctx, row.HomepageURL, row.StreamURL)
	}
}

// warmRadioLogo resolves a station's logo on the server's own context,
// so the answer is cached hit or miss with nobody waiting: first paints
// join this flight instead of starting a discovery whose result dies
// with their request. Kicked at create and edit, and by every paint
// that finds nothing cached.
func (l *Radio) warmRadioLogo(apiStationPID string, row wdb.RadioStation) {
	if _, hit, wait := l.claimRadioLogo(apiStationPID); hit || wait != nil {
		return
	}
	started := l.workers.GoOnce(l.procCtx, "radio-logo-warm", func(ctx context.Context) error {
		defer l.endRadioLogoFetch(apiStationPID)
		select {
		case l.radioWarmSlots <- struct{}{}:
			defer func() { <-l.radioWarmSlots }()
		case <-ctx.Done():
			return nil
		}
		triedHint := l.logoHint(apiStationPID)
		logo, err := l.resolveRadioLogo(ctx, row, triedHint)
		if err != nil && ctx.Err() == nil {
			// A hint the stream produced while the search ran - the
			// station is moments old, so any hint is news - is the one
			// URL the search may not have tried; one more look before
			// an hour of remembered miss.
			if hint := l.logoHint(apiStationPID); hint != "" {
				triedHint = hint
				logo, err = l.fetchRadioLogo(ctx, hint)
			}
		}
		if ctx.Err() != nil {
			// Shutdown mid-fetch says nothing about the station.
			return nil
		}
		// The answer belongs to the inputs it was resolved from. An edit
		// or delete landing mid-flight would otherwise be shadowed for
		// the whole refresh window by a result for a station that no
		// longer says those things - the edit's own warm covers it.
		if fresh, ferr := l.stationRow(ctx, apiStationPID); ferr != nil ||
			fresh.LogoURL != row.LogoURL ||
			fresh.HomepageURL != row.HomepageURL ||
			fresh.StreamURL != row.StreamURL {
			return nil
		}
		// A miss must not bury a hint this flight never tried: the
		// stream can name its mark at any point after the last look
		// here, and storing the miss anyway would hide it for the whole
		// freshness window. Left uncached, the very next paint tries it.
		if err != nil {
			if hint := l.logoHint(apiStationPID); hint != "" && hint != triedHint {
				return nil
			}
		}
		l.storeRadioLogo(apiStationPID, logo)
		if err == nil {
			// A tuned placeholder repaints on the wake, not on its next
			// interaction.
			l.wakeRadioListeners(apiStationPID)
		}
		return nil
	})
	if !started {
		// Shutdown refused the spawn; the claim must not outlive it, or
		// every later paint would wait on a flight that never flies.
		l.endRadioLogoFetch(apiStationPID)
	}
}

// fetchRadioLogo gets one logo URL through the guarded client. Every
// failure is the same failure to the caller; the error exists to say
// which of them happened in a log.
func (l *Radio) fetchRadioLogo(ctx context.Context, logoURL string) (RadioLogo, error) {
	if logoURL == "" {
		return RadioLogo{}, errors.New("the station has no logo url")
	}
	u, err := url.Parse(logoURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return RadioLogo{}, errors.New("the logo url is not http or https")
	}
	callCtx, cancel := context.WithTimeout(ctx, radioLogoTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, logoURL, nil)
	if err != nil {
		return RadioLogo{}, err
	}
	req.Header.Set("User-Agent", l.UserAgent())
	req.Header.Set("Accept", "image/*")
	// The stream proxy's client: private destinations refused at dial
	// time after DNS resolution, redirects bounded. A logo URL is
	// attacker-supplied in exactly the way a stream URL is.
	resp, err := l.client().Do(req)
	if err != nil {
		return RadioLogo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		// A 4xx is this URL's own answer and will be the same tomorrow -
		// a station whose StreamUrl 404s must cost one fetch a day, not
		// one every five minutes for as long as somebody listens. The
		// two throttle-shaped codes are the exception: those do change.
		if resp.StatusCode >= 400 && resp.StatusCode < 500 &&
			resp.StatusCode != http.StatusRequestTimeout &&
			resp.StatusCode != http.StatusTooManyRequests {
			return RadioLogo{}, fmt.Errorf("the logo host answered status %d: %w", resp.StatusCode, errRadioArtNotImage)
		}
		return RadioLogo{}, fmt.Errorf("the logo host answered status %d", resp.StatusCode)
	}
	declared, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	mime, allowed := radioLogoMimes[strings.ToLower(strings.TrimSpace(declared))]
	if !allowed {
		return RadioLogo{}, fmt.Errorf("the logo host answered %q: %w", declared, errRadioArtNotImage)
	}
	// One byte past the cap, so a body at exactly the limit is served and
	// one over it is refused rather than silently truncated into a
	// corrupt image.
	body, err := io.ReadAll(io.LimitReader(resp.Body, radioLogoMaxBytes+1))
	if err != nil {
		return RadioLogo{}, err
	}
	if len(body) == 0 {
		return RadioLogo{}, fmt.Errorf("the logo host answered an empty body: %w", errRadioArtNotImage)
	}
	if len(body) > radioLogoMaxBytes {
		return RadioLogo{}, fmt.Errorf("the logo is larger than %d bytes: %w", radioLogoMaxBytes, errRadioArtNotImage)
	}
	// The bytes decide, and they decide alone. What the host called the
	// body only got it this far; the served type is what the body
	// actually is, so nothing reaches a browser labelled as something it
	// is not. That also means markup can never be served from here: text
	// and XML sniff as themselves and are refused, with no branch that
	// takes a host's word for a type the sniffer disagrees with.
	sniffed := http.DetectContentType(body)
	served, ok := radioLogoMimes[sniffed]
	if !ok || served == "" {
		return RadioLogo{}, fmt.Errorf("the logo bytes are %q: %w", sniffed, errRadioArtNotImage)
	}
	mime = served
	sum := sha256.Sum256(body)
	return RadioLogo{
		Bytes:    body,
		MimeType: mime,
		ETag:     `"` + hex.EncodeToString(sum[:16]) + `"`,
	}, nil
}

// radioLogoOrNotFound turns a cache hit into the endpoint's two answers:
// the bytes, or the not-found every way of having no picture comes to.
func radioLogoOrNotFound(cached RadioLogo, apiStationPID string) (RadioLogo, error) {
	if len(cached.Bytes) == 0 {
		return RadioLogo{}, errNotFound("no logo for station " + apiStationPID)
	}
	return cached, nil
}

// claimRadioLogo answers a station's cached logo, or says who is fetching
// it. Three outcomes: a hit (second return true), a fetch already running
// to wait on (third return non-nil), or neither - in which case the
// caller now owns the fetch and must release it with
// [Radio.endRadioLogoFetch].
func (l *Radio) claimRadioLogo(apiStationPID string) (RadioLogo, bool, chan struct{}) {
	l.radioLogosMu.Lock()
	defer l.radioLogosMu.Unlock()
	if logo, ok := l.freshRadioLogoLocked(apiStationPID); ok {
		return logo, true, nil
	}
	if wait, ok := l.radioLogoFlights[apiStationPID]; ok {
		return RadioLogo{}, false, wait
	}
	l.radioLogoFlights[apiStationPID] = make(chan struct{})
	return RadioLogo{}, false, nil
}

// endRadioLogoFetch releases the fetch the caller owned, waking whoever
// is waiting on it.
func (l *Radio) endRadioLogoFetch(apiStationPID string) {
	l.radioLogosMu.Lock()
	wait := l.radioLogoFlights[apiStationPID]
	delete(l.radioLogoFlights, apiStationPID)
	l.radioLogosMu.Unlock()
	if wait != nil {
		close(wait)
	}
}

// freshRadioLogoLocked answers a station's cached logo while it is fresh.
// The second return distinguishes "cached, and there is nothing to draw"
// from "not cached". Callers hold the lock.
func (l *Radio) freshRadioLogoLocked(apiStationPID string) (RadioLogo, bool) {
	entry, ok := l.radioLogos[apiStationPID]
	if !ok {
		return RadioLogo{}, false
	}
	if time.Since(entry.fetched) > entry.freshFor() {
		return RadioLogo{}, false
	}
	return entry.logo, true
}

// storeRadioLogo caches one result, evicting oldest-first until the
// whole cache is inside its byte budget.
func (l *Radio) storeRadioLogo(apiStationPID string, logo RadioLogo) {
	l.radioLogosMu.Lock()
	defer l.radioLogosMu.Unlock()
	// A miss never replaces a logo that is still good. Reaching here means
	// the cache said nothing fresh when this fetch started, so an entry
	// that is fresh now was stored by somebody else while it ran - and of
	// two answers about the same station, the one with a picture in it is
	// the one to keep. Without this a second caller falling through the
	// one-wait limit could put an hour of "no logo" over bytes fetched a
	// moment earlier.
	if len(logo.Bytes) == 0 {
		if previous, ok := l.freshRadioLogoLocked(apiStationPID); ok && len(previous.Bytes) > 0 {
			return
		}
	}
	if previous, ok := l.radioLogos[apiStationPID]; ok {
		l.radioLogosBytes -= len(previous.logo.Bytes)
		// Re-fetched after its TTL ran out, so it goes to the back with the
		// other new arrivals. Left where it was, a logo fetched a moment ago
		// would be evicted ahead of one cached hours earlier, which is the
		// opposite of what the order is for.
		l.dropRadioLogoOrder(apiStationPID)
	}
	l.radioLogosOrder = append(l.radioLogosOrder, apiStationPID)
	l.radioLogos[apiStationPID] = radioLogo{logo: logo, fetched: time.Now()}
	l.radioLogosBytes += len(logo.Bytes)
	for l.radioLogosBytes > radioLogoCacheBytes && len(l.radioLogosOrder) > 1 {
		oldest := l.radioLogosOrder[0]
		l.radioLogosOrder = l.radioLogosOrder[1:]
		l.radioLogosBytes -= len(l.radioLogos[oldest].logo.Bytes)
		delete(l.radioLogos, oldest)
	}
}

// forgetRadioLogo drops a station's cached logo, so an edit that changes
// the URL is drawn from the new one rather than from a day-old copy of
// the old.
func (l *Radio) forgetRadioLogo(apiStationPID string) {
	l.radioLogosMu.Lock()
	defer l.radioLogosMu.Unlock()
	l.dropRadioLogoLocked(apiStationPID)
	// The hint goes with it. On a delete it would otherwise outlive the
	// station for the life of the process, so the map would grow with
	// every station ever streamed; on an edit that cleared the logo URL
	// it would keep answering for a decision the operator has just
	// reversed.
	delete(l.radioLogoHints, apiStationPID)
	delete(l.radioIcyLogos, apiStationPID)
	delete(l.radioDirectoryLogos, apiStationPID)
}

// dropRadioLogoLocked forgets one cached logo. Callers hold the lock.
func (l *Radio) dropRadioLogoLocked(apiStationPID string) {
	entry, ok := l.radioLogos[apiStationPID]
	if !ok {
		return
	}
	l.radioLogosBytes -= len(entry.logo.Bytes)
	delete(l.radioLogos, apiStationPID)
	l.dropRadioLogoOrder(apiStationPID)
}

// dropRadioLogoOrder removes one pid from the eviction order. Callers hold
// the lock.
func (l *Radio) dropRadioLogoOrder(apiStationPID string) {
	for i, pid := range l.radioLogosOrder {
		if pid == apiStationPID {
			l.radioLogosOrder = append(l.radioLogosOrder[:i], l.radioLogosOrder[i+1:]...)
			return
		}
	}
}

// radioTitleFreshFor bounds how long an observed in-stream title stays
// reportable: metadata blocks recur every few seconds while a proxied
// listener is connected, so anything older means the stream closed.
//
// A bound on the stream rather than on the song, and only because
// NoteRadioAlive rides the blocks that carry nothing. Announcements
// come once a track, so reading those alone expired the title mid-play
// on every song over two minutes.
const radioTitleFreshFor = 2 * time.Minute

// radioTitleHoldFor bounds a title standing on nothing but the
// station's silence, since a stream outlives the automation narrating
// it. Sized against the longest thing announced once - a classical work
// - rather than against a song; a DJ mix outlasts it and falls back to
// the station mark, which is the honest answer by then.
const radioTitleHoldFor = 45 * time.Minute

// NoteRadioTitle records the in-stream ICY title the proxy just
// observed for a station.
func (l *Radio) NoteRadioTitle(apiStationPID, title string) {
	l.NoteRadioMeta(apiStationPID, title, "")
}

// NoteRadioAlive records that the proxy saw a metadata block, whatever
// it said. Titles arrive once a song; these arrive every metaint, so
// this is what freshness above is actually measuring. A refresh only -
// a station with no observed title has nothing to keep fresh.
func (l *Radio) NoteRadioAlive(apiStationPID string) {
	l.radioTitlesMu.Lock()
	defer l.radioTitlesMu.Unlock()
	t, ok := l.radioTitles[apiStationPID]
	if !ok {
		return
	}
	t.seenNS = time.Now().UnixNano()
	l.radioTitles[apiStationPID] = t
}

// forgetRadioTitle drops a station's observed title, for a station that
// no longer exists.
func (l *Radio) forgetRadioTitle(apiStationPID string) {
	l.radioTitlesMu.Lock()
	defer l.radioTitlesMu.Unlock()
	delete(l.radioTitles, apiStationPID)
}

// NoteRadioMeta records a title and the picture the station announced
// with it.
//
// The art belongs to the announcement, not to the station, so every
// announcement replaces it - including with nothing. A bumper or an
// un-annotated track announced with no picture clears the last one and
// the ladder falls to the rungs below, which is the honest answer; the
// alternative is a cover that sticks to whatever plays next.
//
// An empty title is not a clear: automation sends an empty StreamTitle
// over idents and jingles, and honouring it emptied the face mid-song.
// A block with no title key at all is already ignored; an empty one says
// as much. radioTitleHoldFor is what bounds a title gone wrong.
func (l *Radio) NoteRadioMeta(apiStationPID, title, artURL string) {
	if title == "" {
		l.NoteRadioAlive(apiStationPID)
		return
	}
	// Read before the title lock: the two locks are never held together.
	mark := artURL != "" && l.isRadioStationMark(apiStationPID, artURL)
	l.radioTitlesMu.Lock()
	prev, had := l.radioTitles[apiStationPID]
	// A picture announced with two songs in a row is the station's mark;
	// one that changes with the song is a cover. The comparison skips
	// declared logos and announcements with no picture.
	repeated, proven := prev.repeatedArtURL, prev.artProven
	lastArt, lastArtTitle := prev.lastArtURL, prev.lastArtTitle
	if artURL != "" && !mark {
		if lastArt != "" && lastArtTitle != title {
			repeated = ""
			if lastArt == artURL {
				repeated = artURL
			}
			proven = repeated == ""
		}
		lastArt, lastArtTitle = artURL, title
	}
	fixed := mark || (artURL != "" && artURL == repeated)
	now := time.Now().UnixNano()
	l.radioTitles[apiStationPID] = radioTitle{
		title:          title,
		artURL:         artURL,
		artFixed:       fixed,
		artProven:      proven,
		repeatedArtURL: repeated,
		lastArtURL:     lastArt,
		lastArtTitle:   lastArtTitle,
		seenNS:         now,
		announcedNS:    now,
	}
	l.radioTitlesMu.Unlock()
	// Demoted rather than discarded: a mark is what the logo rung wants.
	if fixed && !mark {
		l.noteRadioLogoHint(apiStationPID, artURL, false)
	}
	// A new song is news to a tuned face, which would otherwise learn of
	// it on its next poll: up to a quarter-minute late, and longer for
	// the cover the rungs below go and get for it.
	if !had || prev.title != title {
		l.wakeRadioListeners(apiStationPID)
	}
}

// RadioAnnouncement is what a station last said it was playing.
type RadioAnnouncement struct {
	Title string
	// ArtURL is the picture announced with the title, empty where there
	// was none or where it is the station's own mark.
	ArtURL string
	// ArtProven says the picture has been seen to change with the song,
	// so it is this song's cover. Until then it might be the station's
	// mark, which a single song cannot tell apart.
	ArtProven bool
}

// NowPlayingAnnouncement reports the last observed announcement,
// read under one lock so its fields describe the same song: a second
// read could land the other side of a rollover.
//
// Two clocks, because the stream stopping and the station going quiet
// are different failures.
func (l *Radio) NowPlayingAnnouncement(apiStationPID string) RadioAnnouncement {
	l.radioTitlesMu.Lock()
	defer l.radioTitlesMu.Unlock()
	t, ok := l.radioTitles[apiStationPID]
	if !ok {
		return RadioAnnouncement{}
	}
	now := time.Now().UnixNano()
	if now-t.seenNS > int64(l.radioTitleFresh) || now-t.announcedNS > int64(radioTitleHoldFor) {
		// Dropped where it is found rather than left for a write that may
		// never come, the same rule the art cache next door keeps: a
		// station stops being relayed and nothing else would ever revisit
		// its entry.
		delete(l.radioTitles, apiStationPID)
		return RadioAnnouncement{}
	}
	// A mark the station repeats on every song is not this song's cover,
	// so it is not offered as one: it has already gone to the logo rung,
	// which is where the ladder draws it from.
	if t.artFixed {
		return RadioAnnouncement{Title: t.title}
	}
	return RadioAnnouncement{Title: t.title, ArtURL: t.artURL, ArtProven: t.artProven}
}

// NoteRadioLogoHint records the logo a station named in its connect
// headers (`icy-logo`), which is a better answer than going looking for
// one and costs nothing to keep.
func (l *Radio) NoteRadioLogoHint(apiStationPID, logoURL string) {
	l.noteRadioLogoHint(apiStationPID, logoURL, true)
}

// noteRadioLogoHint records a logo to try ahead of discovery. Only one
// the station declared is its mark from the first song; a repeat
// NoteRadioMeta demoted is a guess, and never replaces a declared one.
func (l *Radio) noteRadioLogoHint(apiStationPID, logoURL string, declared bool) {
	if logoURL == "" {
		return
	}
	l.radioLogosMu.Lock()
	defer l.radioLogosMu.Unlock()
	if declared {
		if l.radioIcyLogos == nil {
			l.radioIcyLogos = map[string]string{}
		}
		l.radioIcyLogos[apiStationPID] = logoURL
	} else if l.radioIcyLogos[apiStationPID] != "" {
		return
	}
	if l.radioLogoHints == nil {
		l.radioLogoHints = map[string]string{}
	}
	if l.radioLogoHints[apiStationPID] == logoURL {
		return
	}
	l.radioLogoHints[apiStationPID] = logoURL
	// A station with no logo has a discovery miss cached for an hour;
	// dropping it lets the hint answer now rather than then.
	l.dropRadioLogoLocked(apiStationPID)
}

func (l *Radio) logoHint(apiStationPID string) string {
	l.radioLogosMu.Lock()
	defer l.radioLogosMu.Unlock()
	return l.radioLogoHints[apiStationPID]
}

// noteRadioDirectoryLogo keeps the logo URL a station's record carries.
func (l *Radio) noteRadioDirectoryLogo(apiStationPID, logoURL string) {
	l.radioLogosMu.Lock()
	defer l.radioLogosMu.Unlock()
	if logoURL == "" {
		delete(l.radioDirectoryLogos, apiStationPID)
		return
	}
	if l.radioDirectoryLogos == nil {
		l.radioDirectoryLogos = map[string]string{}
	}
	l.radioDirectoryLogos[apiStationPID] = logoURL
}

// isRadioStationMark reports whether artURL is a logo the station
// declared: the one its record carries, or the one its headers named.
func (l *Radio) isRadioStationMark(apiStationPID, artURL string) bool {
	l.radioLogosMu.Lock()
	defer l.radioLogosMu.Unlock()
	return artURL == l.radioIcyLogos[apiStationPID] ||
		artURL == l.radioDirectoryLogos[apiStationPID]
}

// radioTitle is one station's last observed in-stream announcement.
type radioTitle struct {
	title  string
	artURL string
	// artFixed withholds this announcement's picture as the station's
	// mark; artProven says the station's pictures change with the song.
	artFixed  bool
	artProven bool
	// repeatedArtURL is the picture last seen with two songs in a row,
	// and lastArtURL/lastArtTitle what the next picture is compared to.
	repeatedArtURL string
	lastArtURL     string
	lastArtTitle   string
	// seenNS is the last block of any kind, announcedNS the last one that
	// named a song. Freshness needs both.
	seenNS      int64
	announcedNS int64
}

// HTTP is the guarded client the stream proxy uses: private
// destinations refused at dial time (after DNS resolution, defeating
// rebinding) unless the server allows LAN stations, redirects capped,
// no overall timeout (radio streams are unbounded).
func (l *Radio) HTTP() *http.Client { return l.client() }

func (l *Radio) client() *http.Client {
	l.radioHTTPOnce.Do(func() {
		transport := guardedTransport(l.allowPrivateRadioHosts)
		transport.ResponseHeaderTimeout = 15 * time.Second
		l.radioHTTP = &http.Client{
			Transport: transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return errors.New("too many redirects")
				}
				return nil
			},
		}
	})
	return l.radioHTTP
}

// stationRow parses an API station pid and reads its row.
func (l *Radio) stationRow(ctx context.Context, apiStationPID string) (wdb.RadioStation, error) {
	prefix, pid, ok := parseAPIPID(apiStationPID)
	if !ok || prefix != PrefixRadioStation {
		return wdb.RadioStation{}, errNotFound("no station " + apiStationPID)
	}
	row, err := l.db.RadioStationByID(ctx, string(pid))
	if err != nil {
		if errors.Is(err, wdb.ErrNotFound) {
			return wdb.RadioStation{}, errNotFound("no station " + apiStationPID)
		}
		return wdb.RadioStation{}, &Error{Kind: KindInternal, Err: err}
	}
	return row, nil
}

// validateStationEdit checks the request fields and returns a row ready
// for identity and timestamps.
func (l *Radio) validateStationEdit(ctx context.Context, edit RadioStationEdit) (wdb.RadioStation, error) {
	name := strings.TrimSpace(edit.Name)
	if name == "" {
		return wdb.RadioStation{}, errInvalid("a station needs a name")
	}
	if err := l.validateStreamURL(ctx, edit.StreamURL); err != nil {
		return wdb.RadioStation{}, err
	}
	for _, aux := range []string{edit.HomepageURL, edit.LogoURL} {
		if aux == "" {
			continue
		}
		if u, err := url.Parse(aux); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return wdb.RadioStation{}, errInvalid("station URLs must be http or https")
		}
	}
	return wdb.RadioStation{
		Name:        name,
		StreamURL:   edit.StreamURL,
		HomepageURL: edit.HomepageURL,
		LogoURL:     edit.LogoURL,
	}, nil
}

// privateStationRefusal is the stream URL policy's refusal of a private
// address, said the same when a station is saved and when the proxy's
// dial is refused.
const privateStationRefusal = "the stream URL resolves to a private address; the server does not allow private-range stations"

// validateStreamURL enforces the stream URL policy: http or https,
// and no private-range destinations unless the server allows LAN
// stations. The name is resolved here as a write-time courtesy; the
// dial-time guard on the proxy client is the real boundary.
func (l *Radio) validateStreamURL(ctx context.Context, raw string) error {
	u, err := streamURLShape(raw)
	if err != nil {
		return err
	}
	if l.allowPrivateRadioHosts {
		return nil
	}
	// Best effort: an unresolvable name fails at fetch time instead.
	if l.hostResolvesPrivate(ctx, u.Hostname()) {
		return errInvalid(privateStationRefusal)
	}
	return nil
}

// streamURLShape is the half of the stream URL policy a URL carries on
// its face: http or https, naming a host.
func streamURLShape(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errInvalid("the stream URL must be http or https")
	}
	return u, nil
}

// RadioDialRefusal is the stream URL policy's refusal a proxied
// station fetch failed on, or nil: the radio client refuses a private
// address as it dials, which reads as the save-time refusal does.
func RadioDialRefusal(err error) error {
	if errors.Is(err, errPrivateAddress) {
		return errInvalid(privateStationRefusal)
	}
	return nil
}

func radioStationDTO(r wdb.RadioStation) RadioStation {
	return RadioStation{
		PID:         PrefixRadioStation + "-" + r.ID,
		Name:        r.Name,
		StreamURL:   r.StreamURL,
		HomepageURL: r.HomepageURL,
		LogoURL:     r.LogoURL,
		CreatedAt:   time.Unix(0, r.CreatedAtNS).UTC(),
	}
}
