package providers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// restAfter failures in a row rest a host.
	restAfter = 3
	// A rest is firstRest at first, and twice the last with each failure
	// after that, up to longestRest.
	firstRest   = 1 * time.Minute
	longestRest = 30 * time.Minute
	// staleRun after its last failure a run is over: one picture that cannot
	// be had, asked for every few hours, is no source that does not answer.
	staleRun = 2 * longestRest
)

// RestingError answers a request a source's client did not send, since the
// source failed several times in a row and is left alone until Until. It is
// an ErrThrottled: the same request may be answered later.
type RestingError struct {
	// Source is the provider id, as DisplayName takes it.
	Source string
	Until  time.Time
}

func (e *RestingError) Error() string {
	return fmt.Sprintf("providers: %s is not answering, so it is not asked until %s", DisplayName(e.Source), e.Until.UTC().Format(time.RFC3339))
}

func (e *RestingError) Unwrap() error { return ErrThrottled }

// Rest is one source left alone: since when it has failed, until when it is
// not asked, and what the last failure was.
type Rest struct {
	Source       string
	Since, Until time.Time
	Reason       string
}

// Rests gathers the sources every client it was given to leaves alone. The
// zero value is ready, and nil gathers nothing.
type Rests struct {
	mu    sync.Mutex
	cores []*core
}

// watch adds c's hosts to what r gathers, and answers c.
func (r *Rests) watch(c *core) *core {
	if r != nil {
		r.mu.Lock()
		r.cores = append(r.cores, c)
		r.mu.Unlock()
	}
	return c
}

// Now is what rests at now, one row a source, the longest rest of its
// hosts, ordered by source. A rest that has run out still shows until the
// next request settles it, but for no longer than the rest was.
func (r *Rests) Now(now time.Time) []Rest {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	cores := slices.Clone(r.cores)
	r.mu.Unlock()
	longest := map[string]Rest{}
	for _, c := range cores {
		c.mu.Lock()
		for _, h := range c.hosts {
			if h.rest.length > 0 && now.Before(h.rest.until.Add(h.rest.length)) && h.rest.until.After(longest[c.source].Until) {
				longest[c.source] = Rest{Source: c.source, Since: h.rest.since, Until: h.rest.until, Reason: h.rest.reason}
			}
		}
		c.mu.Unlock()
	}
	out := make([]Rest, 0, len(longest))
	for _, rest := range longest {
		out = append(out, rest)
	}
	slices.SortFunc(out, func(a, b Rest) int { return strings.Compare(a.Source, b.Source) })
	return out
}

// hostRest is a host's failures in a row and the rest they earned it,
// guarded by core.mu. Any answer clears it.
type hostRest struct {
	failures int
	// since is the first of the failures, and last the latest.
	since, last time.Time
	// until and length are the last rest's, zero before the first.
	until  time.Time
	length time.Duration
	reason string
}

// resting refuses a request to a host left alone; an urgent one goes out.
func (c *core) resting(host string, urgent bool) error {
	if urgent {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if until := c.host(host).rest.until; time.Now().Before(until) {
		return &RestingError{Source: c.source, Until: until}
	}
	return nil
}

// failed counts a request sent at sent that its host failed. One sent before
// the rest was over, under way as it began or urgent, is a failure that rest
// answers for already.
func (c *core) failed(host string, sent time.Time, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := &c.host(host).rest
	if sent.Before(r.until) {
		return
	}
	now := time.Now()
	if now.Sub(r.last) > staleRun {
		*r = hostRest{}
	}
	if r.failures++; r.failures == 1 {
		r.since = now
	}
	r.last = now
	if r.failures < restAfter {
		return
	}
	r.length = min(cmp.Or(2*r.length, firstRest), longestRest)
	r.until, r.reason = now.Add(r.length), reason
	if c.log != nil {
		c.log.Debug("provider left alone", "source", c.source, "host", host, "for", r.length, "reason", reason)
	}
}

// answered ends the host's failures and its rest.
func (c *core) answered(host string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.host(host).rest = hostRest{}
}

func answeredWord(status int) string { return fmt.Sprintf("answered %d", status) }

// failureWord says what a request that got no answer met, naming no address.
func failureWord(err error) string {
	netErr, isNet := errors.AsType[net.Error](err)
	_, isDNS := errors.AsType[*net.DNSError](err)
	switch {
	case errors.Is(err, context.DeadlineExceeded), isNet && netErr.Timeout():
		return "timed out"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the connection was refused"
	case isDNS:
		return "its address could not be looked up"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the connection was lost"
	}
	return "could not be reached"
}

// errSilent ends a wait for headers or for more of a body. It is a
// deadline, as the whole request's is.
var errSilent error = silentError{}

type silentError struct{}

func (silentError) Error() string        { return "nothing arrived for too long" }
func (silentError) Timeout() bool        { return true }
func (silentError) Is(target error) bool { return target == context.DeadlineExceeded }
