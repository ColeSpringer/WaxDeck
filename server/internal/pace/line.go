package pace

import (
	"context"
	"sync"
	"time"
)

const (
	// piece is the most that goes over a limited line at once: a copy's own
	// buffer, so downloads that share a line take turns of one size.
	piece = 32 << 10
	// pieceTime is how long one piece may keep a line, which makes it smaller
	// on a slow one, down to leastPiece.
	pieceTime  = 100 * time.Millisecond
	leastPiece = 1 << 10
	// freePiece is the most that goes out at once with no limit, after which
	// the limits are looked at again.
	freePiece = 256 << 10
	// idleCredit is how far behind the clock a line starts after a rest, so
	// a turn taken late is made up for.
	idleCredit = 250 * time.Millisecond
	// maxOwed is the most a line is behind with. Playback it has room for
	// counts in full, several listeners' segments landing together included,
	// and a player that buffers an album at once holds downloads back for a
	// moment, not the minutes it would take to pay for.
	maxOwed = 8 * time.Second
	// maxWait is the longest a piece waits for its turn. With nothing left
	// for them downloads go on at a trickle, so no client gives one up:
	// ExoPlayer, which Subsonic apps download through, does after eight
	// seconds without a byte.
	maxWait = 5 * time.Second
)

// line is one limit. Bytes go over it a piece at a time, each when the one
// before it is through.
type line struct {
	mu   sync.Mutex
	rate float64   // bytes a second, zero for no limit
	free time.Time // when it is through with what it was given
}

// set changes the limit. What the line was given keeps its time.
func (l *line) set(kbps int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rate = max(0, float64(kbps)) * 1000 / 8
}

// piece is the most to give the line at once.
func (l *line) piece() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rate == 0 {
		return freePiece
	}
	return min(piece, max(leastPiece, int64(l.rate*pieceTime.Seconds())))
}

// take gives the line n bytes and answers when they may go. What does not
// wait for that takes its time on the line all the same.
func (l *line) take(now time.Time, n int64) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rate == 0 {
		return now
	}
	at := later(l.free, now.Add(-idleCredit))
	through := at.Add(time.Duration(float64(n) / l.rate * float64(time.Second)))
	l.free = later(l.free, earlier(through, now.Add(maxOwed)))
	return earlier(at, now.Add(maxWait))
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// wait returns at at, or as ctx ends with its error.
func wait(ctx context.Context, at time.Time) error {
	d := time.Until(at)
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
