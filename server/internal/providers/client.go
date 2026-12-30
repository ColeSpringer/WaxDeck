// Package providers implements the network clients behind WaxDeck's
// matching and enrichment ports: MusicBrainz and AcoustID supply release
// candidates for the match engine, and Deezer, iTunes, fanart.tv, and
// Audnexus supply covers and audiobook metadata through WaxBin's enrich
// port. Every client shares one HTTP core that enforces per-host request
// pacing, time limits, a rest for a host that keeps failing, an in-memory
// response cache, a required User-Agent, and typed throttle errors, so no
// remote service is ever hammered or fetched without attribution.
package providers

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/colespringer/waxdeck/server/internal/silence"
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

	// What one try of a request may take, its wait for a slot apart:
	// connecting, any one wait for its headers or more of its body, and the
	// whole of it, which a picture still arriving needs more of than an API
	// answer does.
	connectBound = 10 * time.Second
	silenceBound = 15 * time.Second
	jsonBound    = 15 * time.Second
	imageBound   = 60 * time.Second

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
	// source is the provider id its hosts rest under.
	source      string
	httpClient  *http.Client
	userAgent   string
	minInterval time.Duration
	// authorization, when set, rides every API request as the Authorization
	// header (Hardcover's bearer token). Key-in-query providers leave it
	// empty.
	authorization string
	// jsonBound, imageBound and silence are the package's bounds; fields so
	// a test need not wait them out.
	jsonBound, imageBound, silence time.Duration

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

// newCore builds a core for a source around the injected client (one with
// the package's own transport when nil), the required User-Agent, and the
// per-host minimum interval.
func newCore(source string, client *http.Client, userAgent string, minInterval time.Duration) *core {
	return newBoundedCore(source, client, userAgent, minInterval, maxCacheEntries)
}

// withLog gives the core the provider's logger.
func withLog(c *core, log *slog.Logger) *core {
	c.log = log
	return c
}

// newBoundedCore is newCore with an explicit cache bound, for a client
// whose cache keys are free text rather than catalog-derived.
func newBoundedCore(source string, client *http.Client, userAgent string, minInterval time.Duration, maxEntries int) *core {
	if maxEntries <= 0 {
		maxEntries = maxCacheEntries
	}
	c := &core{
		source:      source,
		httpClient:  &http.Client{},
		userAgent:   userAgent,
		minInterval: minInterval,
		jsonBound:   jsonBound,
		imageBound:  imageBound,
		silence:     silenceBound,
		hosts:       make(map[string]*hostPace),
		cache:       make(map[string]cacheEntry),
		maxEntries:  maxEntries,
		maxBytes:    maxCacheBytes,
	}
	if client != nil {
		*c.httpClient = *client
	}
	c.httpClient.Transport = silence.Transport{
		Base:  cmp.Or[http.RoundTripper](c.httpClient.Transport, directTransport),
		Limit: func() time.Duration { return c.silence },
		Err:   errSilent,
	}
	return c
}

// directTransport is the connection pool of every client that is handed
// none of its own.
var directTransport http.RoundTripper = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: connectBound}).DialContext
	return t
}()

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
	ans, err := c.send(ctx, call{
		method: method, url: rawURL, contentType: contentType, body: reqBody,
		bound: c.jsonBound, limit: maxResponseBytes, authorized: true,
	})
	if err != nil {
		return nil, ans.status, err
	}
	body := ans.body
	if ans.status == http.StatusOK && reduce != nil {
		if body, err = reduce(body); err != nil {
			return nil, ans.status, err
		}
	}
	if ans.status == http.StatusOK && ttl > 0 {
		c.store(key, body)
	}
	return body, ans.status, nil
}

// call is one request as its client words it.
type call struct {
	method, url, contentType string
	body                     []byte
	// bound is what one try may take, limit what its body may weigh.
	bound time.Duration
	limit int64
	// authorized sends the core's authorization, which is for the source's
	// own API and no other host.
	authorized bool
	// redirect is the call's own rule for one; nil keeps the client's.
	redirect func(*http.Request, []*http.Request) error
	// accept, when set, sees the answer before its body is read, and its
	// error is the call's.
	accept func(*http.Response) error
}

type answer struct {
	status int
	body   []byte
}

// unanswered is a request the source gave no answer to: a connection that
// failed, or a time limit run out.
type unanswered struct {
	doing string
	err   error
}

func (e *unanswered) Error() string { return "providers: " + e.doing + ": " + e.err.Error() }
func (e *unanswered) Unwrap() error { return e.err }

// send is the one way out of the package. It waits for the host's slot,
// holds each try to its bounds, asks a refused request again after the
// host's push (a loaded MusicBrainz sheds a share of requests and answers
// the rest), and keeps the count that rests a failing host. A request
// under WithUrgency goes ahead of the ones waiting and past a rest. Every
// error names the query-stripped URL: some API keys still ride as query
// parameters, and an error string ends up in the server log.
func (c *core) send(ctx context.Context, q call) (answer, error) {
	u, err := url.Parse(q.url)
	if err != nil {
		return answer{}, fmt.Errorf("providers: parse url %q: %w", stripQuery(q.url), bareCause(err))
	}
	urgent := isUrgent(ctx)
	for attempt := 0; ; attempt++ {
		if err := c.resting(u.Host, urgent); err != nil {
			return answer{}, err
		}
		if err := c.paceFor(ctx, u.Host, urgent); err != nil {
			if attempt > 0 {
				// Ended while a refusal was waited out: still the throttle.
				return answer{}, fmt.Errorf("providers: %s: %w: %w", u.Host, ErrThrottled, err)
			}
			return answer{}, fmt.Errorf("providers: wait for %s: %w", u.Host, err)
		}
		// It may have begun to rest while this one waited.
		if err := c.resting(u.Host, urgent); err != nil {
			return answer{}, err
		}
		began := time.Now()
		ans, push, err := c.try(ctx, u, q)
		if err != nil || !isThrottle(ans.status) {
			return ans, err
		}
		last := attempt == throttleRetries
		if last {
			c.failed(u.Host, began, answeredWord(ans.status))
		}
		if last || !c.roomToRetry(ctx, u.Host, push) {
			return ans, fmt.Errorf("providers: %s: %w", u.Host, ErrThrottled)
		}
	}
}

// try sends q once and reads its answer. push is how long a refusal keeps
// its host alone.
func (c *core) try(ctx context.Context, u *url.URL, q call) (ans answer, push time.Duration, err error) {
	safe := stripQuery(q.url)
	tryCtx, cancel := context.WithTimeout(ctx, q.bound)
	defer cancel()
	var rd io.Reader
	if q.body != nil {
		rd = bytes.NewReader(q.body)
	}
	req, err := http.NewRequestWithContext(tryCtx, q.method, q.url, rd)
	if err != nil {
		return ans, 0, fmt.Errorf("providers: build request for %s: %w", safe, bareCause(err))
	}
	req.Header.Set("User-Agent", c.userAgent)
	if q.authorized && c.authorization != "" {
		req.Header.Set("Authorization", c.authorization)
	}
	if q.contentType != "" {
		req.Header.Set("Content-Type", q.contentType)
	}
	client := c.httpClient
	if q.redirect != nil {
		// A copy carries the rule; the transport is still shared.
		own := *client
		own.CheckRedirect = q.redirect
		client = &own
	}
	began := time.Now()
	// The host never answered, unless the asker is who gave up.
	lost := func(doing string, err error) error {
		err = bareCause(err)
		c.debugAnswer(u, 0, time.Since(began), err)
		if !gaveUp(ctx) {
			c.failed(u.Host, began, failureWord(err))
		}
		return &unanswered{doing: doing, err: err}
	}
	resp, err := client.Do(req)
	if errors.Is(err, errImageGone) {
		// A redirect the call will not follow is an answer.
		c.debugAnswer(u, 0, time.Since(began), err)
		c.answered(u.Host)
		return ans, 0, fmt.Errorf("providers: request %s: %w", safe, bareCause(err))
	}
	if err != nil {
		return ans, 0, lost("request "+safe, err)
	}
	defer resp.Body.Close()
	ans.status = resp.StatusCode
	if isThrottle(resp.StatusCode) {
		return ans, c.throttled(u, resp, time.Since(began)), nil
	}
	c.debugAnswer(u, resp.StatusCode, time.Since(began), nil)
	var refused error
	if q.accept != nil {
		refused = q.accept(resp)
	}
	if refused == nil {
		ans.body, err = readCapped(resp.Body, q.limit)
		if err != nil && !errors.Is(err, errBodyTooLarge) {
			return ans, 0, lost("read "+safe, err)
		}
		if err != nil {
			refused = fmt.Errorf("providers: read %s: %w", safe, err)
		}
	}
	if resp.StatusCode >= http.StatusInternalServerError {
		c.failed(u.Host, began, answeredWord(resp.StatusCode))
	} else {
		c.answered(u.Host)
	}
	return ans, 0, refused
}

// gaveUp reports whether ctx has ended, or its deadline has passed with
// its own timer a moment behind.
func gaveUp(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ctx.Err() != nil || ok && !time.Now().Before(deadline)
}

// bareCause is err without the *url.Error around it, which quotes the full
// URL, key and all.
func bareCause(err error) error {
	if uerr, ok := errors.AsType[*url.Error](err); ok {
		return uerr.Err
	}
	return err
}

// hostPace is one host's pacing state, guarded by core.mu.
type hostPace struct {
	// next is when the host's following request may start.
	next time.Time
	rest hostRest
	// urgent counts the urgent waiters, and changed is closed when that
	// count falls to zero so the waiters yielding to them look again.
	urgent  int
	changed chan struct{}
}

// host is a host's state, made on first use. mu is held.
func (c *core) host(name string) *hostPace {
	h := c.hosts[name]
	if h == nil {
		h = &hostPace{}
		c.hosts[name] = h
	}
	return h
}

// paceFor blocks until the host's next-allowed time, honoring context
// cancellation while waiting, then reserves the following slot. An urgent
// waiter takes the first slot that frees, and a waiter that is not urgent
// yields while one is waiting for the same host.
func (c *core) paceFor(ctx context.Context, host string, urgent bool) error {
	c.mu.Lock()
	h := c.host(host)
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
	h := c.host(host)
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
// and duration, or the error when the transport failed.
func (c *core) debugAnswer(u *url.URL, status int, took time.Duration, err error) {
	if c.log == nil {
		return
	}
	args := []any{"host", u.Host, "path", u.Path, "ms", took.Milliseconds()}
	if err != nil {
		c.log.Debug("provider request failed", append(args, "err", bareCause(err))...)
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
	safe := stripQuery(rawURL)
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, "", fmt.Errorf("providers: parse image url %q: %w: %w", safe, bareCause(err), errImageGone)
	}
	if u.Scheme != "https" {
		return nil, "", fmt.Errorf("providers: image url %q: https required: %w", safe, errImageGone)
	}
	var mediaType string
	sniff := false
	ans, err := c.send(ctx, call{
		method: http.MethodGet, url: rawURL, bound: c.imageBound, limit: maxImageBytes,
		redirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" {
				return fmt.Errorf("redirect to non-https url: %w", errImageGone)
			}
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects: %w", errImageGone)
			}
			return nil
		},
		accept: func(resp *http.Response) error {
			if resp.StatusCode != http.StatusOK {
				err := fmt.Errorf("providers: fetch image %s: status %d", safe, resp.StatusCode)
				// A refusal of the request itself comes back the same next time.
				if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout {
					err = fmt.Errorf("%w: %w", err, errImageGone)
				}
				return err
			}
			mediaType = strings.TrimSpace(resp.Header.Get("Content-Type"))
			if mt, _, err := mime.ParseMediaType(mediaType); err == nil {
				mediaType = mt
			}
			mediaType = strings.ToLower(mediaType)
			// Bytes of no stated type are judged by what they are.
			sniff = mediaType == "" || mediaType == "application/octet-stream" || mediaType == "binary/octet-stream"
			if !sniff && !strings.HasPrefix(mediaType, "image/") {
				return fmt.Errorf("providers: fetch image %s: content type %q is not an image", safe, mediaType)
			}
			// SVG is the one image type a browser runs rather than paints, and
			// this type is taken on the remote's word: the bytes behind it reach
			// the catalog as a cover and are served back from WaxDeck's own
			// origin. Nothing here can draw one either, so refusing at the door
			// costs no picture anybody would have seen.
			if strings.HasSuffix(mediaType, "/svg+xml") || strings.HasSuffix(mediaType, "/svg") {
				return fmt.Errorf("providers: fetch image %s: content type %q is markup: %w", safe, mediaType, errImageGone)
			}
			return nil
		},
	})
	if errors.Is(err, errBodyTooLarge) {
		return nil, "", fmt.Errorf("%w: %w", err, errImageGone)
	}
	if err != nil {
		return nil, "", err
	}
	if sniff {
		mediaType = http.DetectContentType(ans.body)
		if !strings.HasPrefix(mediaType, "image/") || strings.Contains(mediaType, "svg") {
			return nil, "", fmt.Errorf("providers: fetch image %s: its bytes are %q: %w", safe, mediaType, errImageGone)
		}
	}
	return ans.body, mediaType, nil
}

func isThrottle(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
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
