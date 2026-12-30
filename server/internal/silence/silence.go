// Package silence ends an HTTP exchange that has gone quiet: one whose
// headers do not come, or whose body stops arriving, which a wedged remote
// does without closing its connections.
package silence

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"time"
)

// Transport holds every wait of an exchange to a limit: the one for its
// headers, and each read of its body. Only a wait in progress counts, so a
// body still arriving, or one nobody is reading for now, is never cut.
type Transport struct {
	Base http.RoundTripper
	// Limit is read at each wait.
	Limit func() time.Duration
	// Err is what a wait past the limit answers.
	Err error
	// OnRead, when set, runs as a read of a body is given up.
	OnRead func()
}

func (t Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(req.Context())
	silent := t.watch(cancel)
	resp, err := t.Base.RoundTrip(req.WithContext(ctx))
	if silent() {
		if resp != nil {
			resp.Body.Close()
		}
		cancel(nil)
		return nil, t.Err
	}
	if err != nil {
		cancel(nil)
		return nil, err
	}
	resp.Body = &body{ReadCloser: resp.Body, t: t, cancel: cancel}
	return resp, nil
}

// watch cancels the exchange once the limit has passed. The func it answers
// ends the watch and reports whether it had.
func (t Transport) watch(cancel context.CancelCauseFunc) func() bool {
	var silent atomic.Bool
	timer := time.AfterFunc(t.Limit(), func() {
		silent.Store(true)
		cancel(t.Err)
	})
	return func() bool {
		timer.Stop()
		return silent.Load()
	}
}

type body struct {
	io.ReadCloser
	t      Transport
	cancel context.CancelCauseFunc
}

func (b *body) Read(p []byte) (int, error) {
	silent := b.t.watch(b.cancel)
	n, err := b.ReadCloser.Read(p)
	if silent() {
		if b.t.OnRead != nil {
			b.t.OnRead()
		}
		return n, b.t.Err
	}
	return n, err
}

func (b *body) Close() error {
	err := b.ReadCloser.Close()
	b.cancel(nil)
	return err
}
