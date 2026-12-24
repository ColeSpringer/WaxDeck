// Package pace holds downloads to the speeds they are allowed: what the
// server sends altogether, what one account and one device get of it, and
// what the server's own downloads bring in.
//
// A download goes out a piece at a time and waits for each piece's turn on
// every limit over it. Playback waits for nothing: what it sends takes its
// time on the server's limit behind it, so downloads make room. The limits
// can change at any moment and reach what is already running.
package pace

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/colespringer/waxdeck/server/internal/respwriter"
)

// Limits are the server's, in kbit/s; zero is no limit.
type Limits struct {
	// Serve is what goes out altogether, playback counted.
	Serve int
	// ServePerUser is what the downloads of one account get together, where
	// it has no limit of its own.
	ServePerUser int
	// Fetch is what the server's own downloads get together.
	Fetch int
}

// Account is whose limit a download counts against; none without an ID.
type Account struct {
	ID string
	// Kbps is the account's own limit, zero for the server's.
	Kbps int
	// Exempt has neither hold it: an administrator's downloads count toward
	// Limits.Serve alone.
	Exempt bool
}

// Download is what a download goes out under besides Limits.Serve.
type Download struct {
	Account Account
	// Device is the session that asked, whose downloads share DeviceKbps;
	// zero is as fast as they come.
	Device     string
	DeviceKbps int
}

// Pacer holds the limits. A nil one holds nothing back.
type Pacer struct {
	serve, fetch line

	mu      sync.Mutex
	perUser int
	// accounts and devices hold a line for each with a download running.
	accounts map[string]*accountLine
	devices  map[string]*sharedLine
}

type sharedLine struct {
	line
	running int
}

type accountLine struct {
	sharedLine
	account Account
}

// New is a Pacer with no limits.
func New() *Pacer {
	return &Pacer{accounts: map[string]*accountLine{}, devices: map[string]*sharedLine{}}
}

// SetLimits replaces the server's limits.
func (p *Pacer) SetLimits(l Limits) {
	if p == nil {
		return
	}
	p.serve.set(l.Serve)
	p.fetch.set(l.Fetch)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.perUser = l.ServePerUser
	for _, a := range p.accounts {
		p.setAccountLocked(a, a.account)
	}
}

// SetAccount tells the account's running downloads of its changed limit.
func (p *Pacer) SetAccount(account Account) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if a := p.accounts[account.ID]; a != nil {
		p.setAccountLocked(a, account)
	}
}

func (p *Pacer) setAccountLocked(a *accountLine, account Account) {
	a.account = account
	switch {
	case account.Exempt:
		a.set(0)
	case account.Kbps > 0:
		a.set(account.Kbps)
	default:
		a.set(p.perUser)
	}
}

// Download answers a writer that sends a download over w as fast as d and the
// server's limit allow, and the function that ends it. A wait ends with ctx.
func (p *Pacer) Download(ctx context.Context, w http.ResponseWriter, d Download) (paced http.ResponseWriter, done func()) {
	if p == nil {
		return w, func() {}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	lines := []*line{&p.serve}
	if d.Account.ID != "" {
		a := p.accounts[d.Account.ID]
		if a == nil {
			a = &accountLine{}
			p.accounts[d.Account.ID] = a
		}
		a.running++
		p.setAccountLocked(a, d.Account)
		lines = append(lines, &a.line)
	}
	if d.Device != "" && d.DeviceKbps > 0 {
		dev := p.devices[d.Device]
		if dev == nil {
			dev = &sharedLine{}
			p.devices[d.Device] = dev
		}
		dev.running++
		dev.set(d.DeviceKbps)
		lines = append(lines, &dev.line)
	}
	out := newWriter(w)
	headSent := false
	out.Turn = func(left int64) (int64, error) {
		n := left
		for _, l := range lines {
			n = min(n, l.piece())
		}
		now := time.Now()
		at := now
		for _, l := range lines {
			at = later(at, l.take(now, n))
		}
		if !headSent && at.After(now) {
			// The answer's head does not wait with its first piece.
			headSent = true
			out.Flush()
		}
		return n, wait(ctx, at)
	}
	return out, func() { p.end(d) }
}

// end lets go of the lines a download held.
func (p *Pacer) end(d Download) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if a := p.accounts[d.Account.ID]; a != nil {
		if a.running--; a.running == 0 {
			delete(p.accounts, d.Account.ID)
		}
	}
	if dev := p.devices[d.Device]; dev != nil && d.DeviceKbps > 0 {
		if dev.running--; dev.running == 0 {
			delete(p.devices, d.Device)
		}
	}
}

// Playback answers a writer that counts what goes over w toward the server's
// limit and holds none of it back.
func (p *Pacer) Playback(w http.ResponseWriter) http.ResponseWriter {
	if p == nil {
		return w
	}
	out := newWriter(w)
	out.Turn = func(left int64) (int64, error) {
		n := min(left, freePiece)
		if p.serve.piece() < freePiece {
			n = min(n, piece)
		}
		p.serve.take(time.Now(), n)
		return n, nil
	}
	return out
}

func newWriter(w http.ResponseWriter) *respwriter.Pieces {
	return &respwriter.Pieces{Writer: respwriter.Writer{ResponseWriter: w}}
}
