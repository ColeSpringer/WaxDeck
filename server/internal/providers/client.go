// Package providers implements the network clients behind WaxDeck's
// matching and enrichment ports: MusicBrainz and AcoustID supply release
// candidates for the match engine, and Deezer, iTunes, fanart.tv, and
// Audnexus supply covers and audiobook metadata through WaxBin's enrich
// port. Every client shares one HTTP core that enforces per-host request
// pacing, an in-memory response cache, a required User-Agent, and typed
// throttle errors, so no remote service is ever hammered or fetched
// without attribution.
package providers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// ErrThrottled reports a 429 or 503 from a remote service. Callers treat
// it as transient and retry on a later pass rather than failing the run.
var ErrThrottled = errors.New("throttled")

// errImageGone marks an image fetch that would fail the same way again:
// the picture is gone, too large, or not one a URL can serve. A caller
// drops that image as a miss; any other fetch failure is the lookup's.
var errImageGone = errors.New("providers: the image will not come")

// errBodyTooLarge is readCapped's refusal.
var errBodyTooLarge = errors.New("body exceeds the size cap")

const (
	defaultUserAgent = "WaxDeck/1.0 (+https://github.com/colespringer/waxdeck)"
	defaultTimeout   = 15 * time.Second

	// maxCacheEntries bounds the in-memory response cache per client, and
	// maxCacheBytes what its keys and bodies add up to: a body can be
	// megabytes, and a provider keeps one for days.
	maxCacheEntries = 4096
	maxCacheBytes   = 32 << 20
	// maxResponseBytes bounds an API response body read.
	maxResponseBytes = 16 << 20
	// maxImageBytes bounds an image download.
	maxImageBytes = 8 << 20

	// A host that says slow down is left alone for its Retry-After, kept
	// between throttleFloor and throttleCap: a header of zero or one in
	// hours would otherwise hammer it or park a whole identify run.
	throttleFloor = 1 * time.Second
	throttleCap   = 60 * time.Second
	// throttleRetries is how many more times a refused request is asked,
	// each after the host's push, before it fails as ErrThrottled.
	throttleRetries = 4
)

// throttleFallback is the push for a refusal without a readable
// Retry-After, about what a loaded MusicBrainz needs to recover. A variable
// so the package's tests need not wait it out.
var throttleFallback = 5 * time.Second

// core is the shared HTTP helper behind every client in the package. It
// paces requests per host with a minimum interval, caches 200 responses
// by URL (plus body hash for POSTs) up to a count and a size, and stamps
// the client's User-Agent on every request. Safe for concurrent use.
type core struct {
	httpClient  *http.Client
	userAgent   string
	minInterval time.Duration
	// authorization, when set, rides every request as the Authorization
	// header (Hardcover's bearer token). Key-in-query providers leave it
	// empty.
	authorization string

	mu    sync.Mutex
	hosts map[string]*hostPace

	// log receives one Debug line per network answer; nil logs nothing.
	log *slog.Logger

	cacheMu sync.Mutex
	cache   map[string]cacheEntry
	// maxEntries bounds the response cache. Per-core rather than a
	// package constant because the bound is only meaningful next to what
	// the keys are: an enrichment client's keys are derived from catalog
	// entities, so the set is bounded by the library, while a name
	// search's keys are whatever a caller typed and the set is bounded
	// by nothing but this.
	maxEntries int
	// maxBytes bounds what the cached keys and bodies add up to, and
	// cacheBytes is that sum.
	maxBytes   int
	cacheBytes int
}

type cacheEntry struct {
	body      []byte
	fetchedAt time.Time
}

// newCore builds a core around the injected client (a 15s-timeout default
// when nil), the required User-Agent, and the per-host minimum interval.
func newCore(client *http.Client, userAgent string, minInterval time.Duration) *core {
	return newBoundedCore(client, userAgent, minInterval, maxCacheEntries)
}

// withLog gives the core the provider's logger.
func withLog(c *core, log *slog.Logger) *core {
	c.log = log
	return c
}

// newBoundedCore is newCore with an explicit cache bound, for a client
// whose cache keys are free text rather than catalog-derived.
func newBoundedCore(client *http.Client, userAgent string, minInterval time.Duration, maxEntries int) *core {
	if client == nil {
		client = &http.Client{Timeout: defaultTimeout}
	}
	if maxEntries <= 0 {
		maxEntries = maxCacheEntries
	}
	return &core{
		httpClient:  client,
		userAgent:   userAgent,
		minInterval: minInterval,
		hosts:       make(map[string]*hostPace),
		cache:       make(map[string]cacheEntry),
		maxEntries:  maxEntries,
		maxBytes:    maxCacheBytes,
	}
}

// pastCacheKey marks a request that goes past the kept answer and keeps the
// fresh one; searchesAnewKey asks that of the searches made under a context.
type pastCacheKey struct{}
type searchesAnewKey struct{}

// AskSearchesAnew has the MusicBrainz searches made under ctx go past the
// answers kept of earlier ones. The lookups of what they list do not.
func AskSearchesAnew(ctx context.Context) context.Context {
	return context.WithValue(ctx, searchesAnewKey{}, true)
}

// searchCtx is the context a search's own request goes under.
func searchCtx(ctx context.Context) context.Context {
	if ctx.Value(searchesAnewKey{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, pastCacheKey{}, true)
}

// get performs a paced, cached GET. It returns the body and status code;
// the caller decides how to treat non-200 statuses (except 429/503, which
// are retried and then surface as ErrThrottled).
func (c *core) get(ctx context.Context, rawURL string, ttl time.Duration) ([]byte, int, error) {
	return c.do(ctx, http.MethodGet, rawURL, "", nil, ttl, nil, "")
}

// getReduced is get for a body far larger than what is read from it: reduce
// runs on a fresh 200 body, and what it returns is what is cached and
// answered, so a hit answers the reduced form as well. variant names what
// that reduction keeps beyond the URL's own ("" for nothing) and keys the
// cache with it.
func (c *core) getReduced(ctx context.Context, rawURL, variant string, ttl time.Duration, reduce func([]byte) ([]byte, error)) ([]byte, int, error) {
	return c.do(ctx, http.MethodGet, rawURL, "", nil, ttl, reduce, variant)
}

// postForm performs a paced, cached form-encoded POST. The cache key
// includes a hash of the encoded body.
func (c *core) postForm(ctx context.Context, rawURL string, form url.Values, ttl time.Duration) ([]byte, int, error) {
	return c.do(ctx, http.MethodPost, rawURL, "application/x-www-form-urlencoded", []byte(form.Encode()), ttl, nil, "")
}

// postJSON performs a paced, cached JSON POST (a GraphQL query). The
// cache key includes a hash of the body.
func (c *core) postJSON(ctx context.Context, rawURL string, body []byte, ttl time.Duration) ([]byte, int, error) {
	return c.do(ctx, http.MethodPost, rawURL, "application/json", body, ttl, nil, "")
}

func (c *core) do(ctx context.Context, method, rawURL, contentType string, reqBody []byte, ttl time.Duration, reduce func([]byte) ([]byte, error), variant string) ([]byte, int, error) {
	key := rawURL
	if len(reqBody) > 0 {
		sum := sha256.Sum256(reqBody)
		key = rawURL + "#" + hex.EncodeToString(sum[:])
	}
	if variant != "" {
		key += "#variant=" + variant
	}
	if ctx.Value(pastCacheKey{}) == nil {
		if body, ok := c.cached(key, ttl); ok {
			return body, http.StatusOK, nil
		}
	}
	// Every error below names the query-stripped URL rather than the raw
	// one: some API keys still ride as query parameters, and a transport
	// error string ends up in the server log.
	safe := stripQuery(rawURL)
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, 0, fmt.Errorf("providers: parse url %q: %w", safe, err)
	}
	// A refusal is asked again after the host's push: a loaded MusicBrainz
	// sheds a share of requests and answers the rest.
	var resp *http.Response
	for attempt := 0; ; attempt++ {
		if err := c.pace(ctx, u.Host); err != nil {
			if attempt > 0 {
				// Ended while a refusal was waited out: still the throttle.
				return nil, 0, fmt.Errorf("providers: %s: %w: %w", u.Host, ErrThrottled, err)
			}
			return nil, 0, fmt.Errorf("providers: wait for %s: %w", u.Host, err)
		}
		var rd io.Reader
		if reqBody != nil {
			rd = bytes.NewReader(reqBody)
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
		if err != nil {
			return nil, 0, fmt.Errorf("providers: build request for %s: %w", safe, err)
		}
		req.Header.Set("User-Agent", c.userAgent)
		if c.authorization != "" {
			req.Header.Set("Authorization", c.authorization)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		began := time.Now()
		resp, err = c.httpClient.Do(req)
		if err != nil {
			c.debugAnswer(u, 0, time.Since(began), err)
			// A transport failure is a *url.Error carrying the full URL
			// inside its own message, so wrapping it verbatim would undo
			// the stripping above; the inner cause is kept, the echo is
			// not.
			if uerr, ok := errors.AsType[*url.Error](err); ok {
				return nil, 0, fmt.Errorf("providers: request %s: %s: %w", safe, uerr.Op, uerr.Err)
			}
			return nil, 0, fmt.Errorf("providers: request %s: %w", safe, err)
		}
		if !isThrottle(resp.StatusCode) {
			c.debugAnswer(u, resp.StatusCode, time.Since(began), nil)
			break
		}
		wait := c.throttled(u, resp, time.Since(began))
		resp.Body.Close()
		if attempt == throttleRetries || !c.roomToRetry(ctx, u.Host, wait) {
			return nil, resp.StatusCode, fmt.Errorf("providers: %s: %w", u.Host, ErrThrottled)
		}
	}
	defer resp.Body.Close()
	body, err := readCapped(resp.Body, maxResponseBytes)
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("providers: read response from %s: %w", u.Host, err)
	}
	if resp.StatusCode == http.StatusOK && reduce != nil {
		if body, err = reduce(body); err != nil {
			return nil, resp.StatusCode, err
		}
	}
	if resp.StatusCode == http.StatusOK && ttl > 0 {
		c.store(key, body)
	}
	return body, resp.StatusCode, nil
}

// hostPace is one host's pacing state, guarded by core.mu.
type hostPace struct {
	// next is when the host's following request may start.
	next time.Time
	// urgent counts the urgent waiters, and changed is closed when that
	// count falls to zero so the waiters yielding to them look again.
	urgent  int
	changed chan struct{}
}

// pace blocks until the host's next-allowed time, honoring context
// cancellation while waiting, then reserves the following slot.
func (c *core) pace(ctx context.Context, host string) error {
	return c.paceFor(ctx, host, false)
}

// paceFor is pace with a priority: an urgent waiter takes the first slot
// that frees, and a waiter that is not urgent yields while one is waiting
// for the same host.
func (c *core) paceFor(ctx context.Context, host string, urgent bool) error {
	c.mu.Lock()
	h := c.hosts[host]
	if h == nil {
		h = &hostPace{}
		c.hosts[host] = h
	}
	if urgent {
		h.urgent++
		// Taken or given up, the waiter leaves no count behind.
		defer func() {
			c.mu.Lock()
			h.urgent--
			if h.urgent == 0 && h.changed != nil {
				close(h.changed)
				h.changed = nil
			}
			c.mu.Unlock()
		}()
	}
	for {
		now := time.Now()
		free := !now.Before(h.next)
		if free && (urgent || h.urgent == 0) {
			h.next = now.Add(c.minInterval)
			c.mu.Unlock()
			return nil
		}
		var wake <-chan struct{}
		var timer *time.Timer
		var fired <-chan time.Time
		if free {
			// Yield to the urgent waiter: wake when it has gone, and
			// look at the slot it left again.
			if h.changed == nil {
				h.changed = make(chan struct{})
			}
			wake = h.changed
		} else {
			timer = time.NewTimer(h.next.Sub(now))
			fired = timer.C
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return ctx.Err()
		case <-wake:
		case <-fired:
		}
		c.mu.Lock()
	}
}

// pushHost moves the host's next slot out to now plus wait, never earlier
// than it already is. Waiters asleep on the old time wake, read the new one
// and sleep again.
func (c *core) pushHost(host string, wait time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.hosts[host]
	if h == nil {
		h = &hostPace{}
		c.hosts[host] = h
	}
	if until := time.Now().Add(wait); until.After(h.next) {
		h.next = until
	}
}

// roomToRetry reports whether the caller's deadline outlasts the host's next
// slot by another push of wait: a budget shorter than that would spend
// itself waiting and end in its own error, where at once the caller can
// still say the service is busy.
func (c *core) roomToRetry(ctx context.Context, host string, wait time.Duration) bool {
	deadline, ok := ctx.Deadline()
	if !ok {
		return true
	}
	c.mu.Lock()
	next := c.hosts[host].next
	c.mu.Unlock()
	return !deadline.Before(next.Add(wait))
}

// throttleWait is how long a host that answered 429 or 503 is left alone:
// its Retry-After (delta-seconds or an HTTP date) kept between the floor and
// the cap, or the fallback when the header is absent or unreadable.
func (c *core) throttleWait(h http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	wait := throttleFallback
	if secs, err := strconv.ParseInt(v, 10, 32); err == nil {
		wait = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		wait = t.Sub(now)
	} else {
		return wait
	}
	return min(max(wait, throttleFloor), throttleCap)
}

// debugAnswer logs one network answer: host, query-stripped path, status
// and duration, or the error when the transport failed. The error is the
// bare cause: the *url.Error around it quotes the full URL, key and all.
func (c *core) debugAnswer(u *url.URL, status int, took time.Duration, err error) {
	if c.log == nil {
		return
	}
	args := []any{"host", u.Host, "path", u.Path, "ms", took.Milliseconds()}
	if err != nil {
		if uerr, ok := errors.AsType[*url.Error](err); ok {
			err = uerr.Err
		}
		c.log.Debug("provider request failed", append(args, "err", err)...)
		return
	}
	c.log.Debug("provider answered", append(args, "status", status)...)
}

// throttled pushes the host out for a 429 or 503 and logs the answer with
// what tells a per-address limit from an overload: the Retry-After read,
// the push applied, any rate-limit headers and the start of the body. It
// returns the push.
func (c *core) throttled(u *url.URL, resp *http.Response, took time.Duration) time.Duration {
	wait := c.throttleWait(resp.Header, time.Now())
	c.pushHost(u.Host, wait)
	if c.log == nil {
		return wait
	}
	args := []any{"host", u.Host, "path", u.Path, "ms", took.Milliseconds(), "status", resp.StatusCode,
		"retry_after", resp.Header.Get("Retry-After"), "push", wait}
	for _, h := range []string{"X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset"} {
		if v := resp.Header.Get(h); v != "" {
			args = append(args, strings.ToLower(h), v)
		}
	}
	head, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	args = append(args, "body", strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, string(head)))
	c.log.Debug("provider throttled", args...)
	return wait
}

func (c *core) cached(key string, ttl time.Duration) ([]byte, bool) {
	if ttl <= 0 {
		return nil, false
	}
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	e, ok := c.cache[key]
	if !ok || time.Since(e.fetchedAt) >= ttl {
		return nil, false
	}
	return e.body, true
}

// store inserts a 200 response body, evicting the oldest entries while the
// cache is over its count or its bytes (a linear scan is fine at this size).
// A body larger than the whole bound is not kept.
func (c *core) store(key string, body []byte) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	c.drop(key)
	size := len(key) + len(body)
	if size > c.maxBytes {
		return
	}
	for len(c.cache) > 0 && (len(c.cache) >= c.maxEntries || c.cacheBytes+size > c.maxBytes) {
		var oldestKey string
		var oldestAt time.Time
		for k, e := range c.cache {
			if oldestKey == "" || e.fetchedAt.Before(oldestAt) {
				oldestKey, oldestAt = k, e.fetchedAt
			}
		}
		c.drop(oldestKey)
	}
	c.cache[key] = cacheEntry{body: body, fetchedAt: time.Now()}
	c.cacheBytes += size
}

// drop removes one entry and gives its bytes back. cacheMu is held.
func (c *core) drop(key string) {
	if e, ok := c.cache[key]; ok {
		c.cacheBytes -= len(key) + len(e.body)
		delete(c.cache, key)
	}
}

// forgetPrefix drops every cached response whose url starts with prefix,
// so one caller's queries can be purged without emptying the cache a
// provider shares with its other callers.
func (c *core) forgetPrefix(prefix string) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	for k := range c.cache {
		if strings.HasPrefix(k, prefix) {
			c.drop(k)
		}
	}
}

// fetchImage downloads cover art. Unlike the API endpoints, image URLs
// are dynamic hosts chosen by the remote service, so the fetch requires
// https, refuses redirects to non-https, caps the body at maxImageBytes,
// and refuses non-image content types. It returns the bytes and the media
// type from the Content-Type header.
func fetchImage(ctx context.Context, c *core, rawURL string) ([]byte, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", fmt.Errorf("providers: parse image url %q: %w: %w", rawURL, err, errImageGone)
	}
	if u.Scheme != "https" {
		return nil, "", fmt.Errorf("providers: image url %q: https required: %w", rawURL, errImageGone)
	}
	if err := c.pace(ctx, u.Host); err != nil {
		return nil, "", fmt.Errorf("providers: wait for %s: %w", u.Host, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("providers: build image request for %s: %w", rawURL, err)
	}
	req.Header.Set("User-Agent", c.userAgent)
	// A copy of the injected client carries the redirect policy without
	// mutating shared state; the Transport is still shared.
	client := *c.httpClient
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return fmt.Errorf("redirect to non-https url: %w", errImageGone)
		}
		if len(via) >= 5 {
			return fmt.Errorf("too many redirects: %w", errImageGone)
		}
		return nil
	}
	began := time.Now()
	resp, err := client.Do(req)
	if err == nil && isThrottle(resp.StatusCode) {
		c.throttled(u, resp, time.Since(began))
	} else {
		c.debugAnswer(u, statusOf(resp), time.Since(began), err)
	}
	if err != nil {
		return nil, "", fmt.Errorf("providers: fetch image %s: %w", rawURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		return nil, "", fmt.Errorf("providers: %s: %w", u.Host, ErrThrottled)
	}
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("providers: fetch image %s: status %d", rawURL, resp.StatusCode)
		// A refusal of the request itself comes back the same next time.
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout {
			err = fmt.Errorf("%w: %w", err, errImageGone)
		}
		return nil, "", err
	}
	mediaType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if mt, _, err := mime.ParseMediaType(mediaType); err == nil {
		mediaType = mt
	}
	mediaType = strings.ToLower(mediaType)
	// Bytes of no stated type are judged by what they are.
	sniff := mediaType == "" || mediaType == "application/octet-stream" || mediaType == "binary/octet-stream"
	if !sniff && !strings.HasPrefix(mediaType, "image/") {
		return nil, "", fmt.Errorf("providers: fetch image %s: content type %q is not an image", rawURL, mediaType)
	}
	// SVG is the one image type a browser runs rather than paints, and
	// this type is taken on the remote's word: the bytes behind it reach
	// the catalog as a cover and are served back from WaxDeck's own
	// origin. Nothing here can draw one either, so refusing at the door
	// costs no picture anybody would have seen.
	if strings.HasSuffix(mediaType, "/svg+xml") || strings.HasSuffix(mediaType, "/svg") {
		return nil, "", fmt.Errorf("providers: fetch image %s: content type %q is markup: %w", rawURL, mediaType, errImageGone)
	}
	body, err := readCapped(resp.Body, maxImageBytes)
	if errors.Is(err, errBodyTooLarge) {
		return nil, "", fmt.Errorf("providers: read image %s: %w: %w", rawURL, err, errImageGone)
	}
	if err != nil {
		return nil, "", fmt.Errorf("providers: read image %s: %w", rawURL, err)
	}
	if sniff {
		mediaType = http.DetectContentType(body)
		if !strings.HasPrefix(mediaType, "image/") || strings.Contains(mediaType, "svg") {
			return nil, "", fmt.Errorf("providers: fetch image %s: its bytes are %q: %w", rawURL, mediaType, errImageGone)
		}
	}
	return body, mediaType, nil
}

func isThrottle(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
}

func statusOf(resp *http.Response) int {
	if resp == nil {
		return 0
	}
	return resp.StatusCode
}

// stripQuery drops everything from the first "?" on, for URLs quoted in
// error messages: query strings are where keyed providers carry their
// credentials. Byte-level on purpose - it must work on the URLs that do
// not parse.
func stripQuery(rawURL string) string {
	if before, _, ok := strings.Cut(rawURL, "?"); ok {
		return before
	}
	return rawURL
}

// readCapped reads at most limit bytes and errors when the body is
// larger, so a misbehaving remote cannot exhaust memory.
func readCapped(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%w of %d bytes", errBodyTooLarge, limit)
	}
	return b, nil
}

// forget drops one cached response, so an answer that turned out to be a
// failure is asked again rather than replayed.
func (c *core) forget(key string) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	c.drop(key)
}
