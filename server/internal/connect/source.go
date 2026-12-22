package connect

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"time"
)

// QueueSource is what a queue was built from, as the playing client
// names it: the album, the playlist, the mix. A nil one is a queue put
// together by hand.
type QueueSource struct {
	Kind  string `json:"kind"`
	Label string `json:"label,omitempty"`
	PID   string `json:"pid,omitempty"`
}

// sourceLibrary is the whole library: the one source with no name of its
// own that is still a single queue.
const sourceLibrary = "library"

// item reports whether the source is one item somebody tapped, a search
// hit included. Its label is that item's title and its pid the item's: a
// client keeps playing with a mix of its own after it, and names the mix
// once it is on it.
func (s *QueueSource) item() bool {
	return s != nil && (s.Kind == "single" || s.Kind == "search")
}

func (s *QueueSource) named() bool { return s.PID != "" || s.Label != "" }

// queueKey names what makes two sessions the same queue, so that an
// account's stopped queues hold each once: a tapped item is that item, a
// source is its pid or its name, and a queue nothing names is its
// entries in order.
func queueKey(src *QueueSource, entries []QueueEntry) string {
	switch {
	case src.item() && src.PID != "":
		return "item " + src.PID
	case src == nil && len(entries) == 1, src.item() && len(entries) > 0:
		return "item " + entries[0].PID
	case src != nil && src.PID != "":
		return src.Kind + " pid " + src.PID
	case src != nil && src.Label != "":
		return src.Kind + " label " + src.Label
	case src != nil && src.Kind == sourceLibrary:
		return sourceLibrary
	}
	h := sha256.New()
	for _, e := range entries {
		h.Write([]byte(e.PID))
		h.Write([]byte{'\n'})
	}
	return "entries " + hex.EncodeToString(h.Sum(nil))
}

const (
	// reportSilence is how far past its last report a playing client or
	// speaker is taken to have played on: two of the reports the slowest
	// sends every five seconds. One that is gone is noticed later, by up to
	// forty seconds.
	reportSilence = 10 * time.Second
	// keepReplacedAfter is how much of a queue was heard before one that
	// takes its place on the device leaves it to come back to.
	keepReplacedAfter = 30 * time.Second
	// queueTailMS is how close to its end the last entry counts as played
	// out, since the report of the end can fall a little short of it.
	queueTailMS = 3000
)

// heardUntil is the instant a playing session's state is good for at
// now: now, or reportSilence past the last report.
func (q *queueState) heardUntil(now time.Time) time.Time {
	if last := q.PositionAt.Add(reportSilence); last.Before(now) {
		return last
	}
	return now
}

// onMusic reports whether the queue stands on a track. Stopped queues are
// kept so many of music and so many of the rest, so that a week of
// podcasts does not push out the album before them.
func (q *queueState) onMusic() bool { return strings.HasPrefix(q.currentPID(), "tr-") }

// stillSlackMS is how far a paused position may wander and still be the
// same place.
const stillSlackMS = 1000

// stillness is the place a paused session stands at, and since when. The
// observation itself does not say: a speaker reports its place while it is
// paused too, and so does a client that comes back from a dropped
// connection. Zero for a playing session.
type stillness struct {
	pid        string
	positionMS int64
	since      time.Time
}

// settle brings s.still up to date. The caller holds the service's lock.
func (s *session) settle() {
	q := &s.q
	if q.Playing {
		s.still = stillness{}
		return
	}
	at := s.still
	if !at.since.IsZero() && at.pid == q.currentPID() && max(at.positionMS-q.PositionMS, q.PositionMS-at.positionMS) <= stillSlackMS {
		return
	}
	s.still = stillness{pid: q.currentPID(), positionMS: q.PositionMS, since: q.PositionAt}
}

// stoodAt is the instant the session's place is good for at now: the pause
// it still stands at, or as late as it is known to have played on. The
// caller holds the service's lock.
func (s *session) stoodAt(now time.Time) time.Time {
	s.settle()
	if !s.q.Playing {
		return s.still.since
	}
	return s.q.heardUntil(now)
}

// behind reports whether the session is paused where its queue was before
// it was heard out on another device. The caller holds the service's lock.
func (s *session) behind() bool {
	s.settle()
	return !s.q.Playing && !s.heardOutAt.IsZero() && !s.still.since.After(s.heardOutAt)
}

// ranOut reports whether the queue played to its end. A repeating one has
// none.
func (q *queueState) ranOut(positionMS int64) bool {
	if q.Repeat != "" && q.Repeat != "off" {
		return false
	}
	dur := q.currentDurationMS()
	return q.Index == len(q.Entries)-1 && dur > 0 && positionMS >= dur-queueTailMS
}

// becomes reports whether a reported queue is this one carried on rather
// than another taking its place. By hand it always is, and so is one that
// begins with these entries whatever names it: a client appends a mix to
// a queue that has played out and renames it as it runs into the mix. A
// nameless source is told by the entry this one stands on, which an edit
// of it still holds.
func (q *queueState) becomes(src *QueueSource, entries []QueueEntry) bool {
	if q.Source == nil && src == nil {
		return true
	}
	if queueKey(q.Source, q.Entries) == queueKey(src, entries) {
		return true
	}
	if len(entries) >= len(q.Entries) && slices.EqualFunc(q.Entries, entries[:len(q.Entries)], func(a, b QueueEntry) bool {
		return a.PID == b.PID
	}) {
		return true
	}
	if q.Source == nil || src == nil || q.Source.Kind != src.Kind || q.Source.named() || src.named() {
		return false
	}
	return q.Index >= 0 && q.Index < len(q.Entries) && slices.ContainsFunc(entries, func(e QueueEntry) bool {
		return e.PID == q.Entries[q.Index].PID
	})
}

// supersedeLocked is what a reported queue does to the one on its device.
//
// Another queue taking its place leaves it as an ended session of its own
// to save, where it holds several items, stopped part way, and was really
// listened to. over is the key of a queue that is done with instead, so
// that no place up to at is one to come back to: it ran out, or it is one
// item that was really listened to, or it carried on under another key.
// One put on for a moment is neither. The caller holds s.mu.
func (s *Service) supersedeLocked(sess *session, src *QueueSource, entries []QueueEntry, now time.Time) (left *session, over string, at time.Time) {
	key := queueKey(sess.q.Source, sess.q.Entries)
	if sess.q.becomes(src, entries) {
		if key != queueKey(src, entries) {
			over, at = key, now
		}
	} else {
		at = sess.stoodAt(now)
		positionMS := sess.q.extrapolate(at)
		switch {
		case sess.q.ranOut(positionMS):
			over = key
		case sess.heard < keepReplacedAfter:
		case len(sess.q.Entries) < 2 || sess.q.Source.item():
			over = key
		default:
			kept := *sess
			kept.id = newSessionID()
			kept.ended = true
			kept.q.PositionMS = positionMS
			kept.q.PositionAt = at
			kept.q.Playing = false
			kept.settle()
			kept.updatedAt = at
			left = &kept
		}
		sess.heard, sess.still = 0, stillness{}
	}
	if over != "" {
		// The devices still paused on it are behind.
		for _, other := range s.sessions {
			if other != sess && other.ownerID == sess.ownerID && queueKey(other.q.Source, other.q.Entries) == over {
				other.heardOutAt = at
			}
		}
	}
	return left, over, at
}
