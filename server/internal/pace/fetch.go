package pace

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"
)

// Transport is base with the answers to the requests paced picks read as fast
// as Limits.Fetch allows, all of them together.
func (p *Pacer) Transport(base http.RoundTripper, paced func(*http.Request) bool) http.RoundTripper {
	if p == nil {
		return base
	}
	return &transport{base: base, paced: paced, line: &p.fetch}
}

type transport struct {
	base  http.RoundTripper
	paced func(*http.Request) bool
	line  *line
}

func (t *transport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if err == nil && t.paced(r) {
		resp.Body = &body{ReadCloser: resp.Body, ctx: r.Context(), line: t.line}
	}
	return resp, err
}

// body is an answer read a piece at a time, each let go in its turn, so the
// host is kept waiting for no longer than one.
type body struct {
	io.ReadCloser
	ctx  context.Context
	line *line
}

func (b *body) Read(buf []byte) (int, error) {
	if most := b.line.piece(); int64(len(buf)) > most {
		buf = buf[:most]
	}
	n, err := b.ReadCloser.Read(buf)
	if n == 0 {
		return n, err
	}
	now := time.Now()
	at := b.line.take(now, int64(n))
	if w, ok := b.ctx.Value(waitsKey{}).(*waits); ok {
		w.add(now, at)
	}
	if waited := wait(b.ctx, at); waited != nil {
		return n, waited
	}
	return n, err
}

type waitsKey struct{}

// waits tells of the time fetches wait for their turn, that which passes for
// several at once told one time.
type waits struct {
	mu    sync.Mutex
	until time.Time
	tell  func(time.Duration)
}

// OnWait answers a context whose fetches tell how long the limit makes them
// wait, as each wait begins.
func OnWait(ctx context.Context, tell func(time.Duration)) context.Context {
	return context.WithValue(ctx, waitsKey{}, &waits{tell: tell})
}

func (w *waits) add(from, to time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if from.Before(w.until) {
		from = w.until
	}
	if to.After(from) {
		w.until = to
		w.tell(to.Sub(from))
	}
}
