package connect

import (
	"encoding/json"
	"time"
)

// Session authorities: who advances playback and whose position wins.
// Remote sessions are driven by the server; mirror sessions are driven
// by the playing client and mirrored here. Both are controlled the
// same way.
const (
	AuthorityRemote = "remote"
	AuthorityMirror = "mirror"
)

// QueueEntry is one queue member, hydrated for display.
type QueueEntry struct {
	PID        string
	Title      string
	Artist     string
	DurationMS int64
}

// TimelineBoundary places one queue entry on a minted timeline, in
// samples at the timeline's envelope rate.
type TimelineBoundary struct {
	PID             string
	OffsetSamples   int64
	DurationSamples int64
}

// TimelineMedia is a gapless rendering of a queue as one stream, through to
// its last entry.
type TimelineMedia struct {
	Item         MediaItem
	EnvelopeRate int
	DurationMS   int64
	Boundaries   []TimelineBoundary
	// First is the queue entry the rendering begins at, whose boundary is
	// the first.
	First int
}

// plays reports whether the rendering can be started at positionMS into
// entry index: it holds the entry, and the one before it is not still
// fading out there, which only the stream's own crossing should sound.
func (tm *TimelineMedia) plays(index int, positionMS int64) bool {
	at := index - tm.First
	if at < 0 || at >= len(tm.Boundaries) {
		return false
	}
	return at == 0 || positionMS >= tm.fadeMS(at)
}

// fadeMS is how long the member before member at is still heard there, fading
// out, zero where the two join.
func (tm *TimelineMedia) fadeMS(at int) int64 {
	before := tm.Boundaries[at-1]
	fade := before.OffsetSamples + before.DurationSamples - tm.Boundaries[at].OffsetSamples
	return fade * 1000 / int64(max(tm.EnvelopeRate, 1))
}

// mediaSlot is one loaded media item's place in the queue: the entry
// it belongs to and where on that entry's own timeline it begins. A
// queue of whole items is one slot per entry starting at zero; a
// multi-file audiobook is one entry over one slot per part. A trimmed
// track sent as its whole file starts before zero.
//
// Starts rather than windows, so the table reads the way the timeline
// boundaries do: a slot runs until the next slot of the same entry
// begins, and the last runs to the end. A part whose duration the
// catalog never learned is then a slot nothing can land in rather than
// a hole a seek falls through.
type mediaSlot struct {
	Entry   int
	StartMS int64
	Trimmed bool // a trimmed track's whole file
}

// slotsFor maps a rendered media list back to the queue it was
// rendered for.
func slotsFor(items []MediaItem) []mediaSlot {
	slots := make([]mediaSlot, len(items))
	for i, it := range items {
		slots[i] = mediaSlot{Entry: it.Entry, StartMS: it.PartStartMS, Trimmed: it.Trimmed}
	}
	return slots
}

// loadEnd is the queue entry the device's load ends with: the queue's last
// but where one entry was loaded alone. Callers hold s.mu.
func (sess *session) loadEnd() int {
	if n := len(sess.slots); n > 0 {
		return sess.slots[n-1].Entry
	}
	return len(sess.q.Entries) - 1
}

// locate maps a driver observation - which loaded item it is playing
// and how far into it - onto the queue: the entry, and the position on
// that entry's own timeline. An item the table does not cover reads as
// the entry of the same number, which is what a queue of whole items
// means.
func locate(slots []mediaSlot, mediaIdx int, posMS int64) (int, int64) {
	if mediaIdx < 0 || mediaIdx >= len(slots) {
		return mediaIdx, posMS
	}
	sl := slots[mediaIdx]
	return sl.Entry, sl.StartMS + posMS
}

// place inverts locate: the loaded item holding a position on an
// entry's timeline, and the position inside that item. The last slot
// of the entry that begins at or before the position, so a position
// past the end lands in the final part - which is where seeking to the
// end of a book belongs.
func place(slots []mediaSlot, entry int, entryMS int64) (int, int64) {
	found := -1
	for i, sl := range slots {
		if sl.Entry != entry {
			continue
		}
		if found < 0 || sl.StartMS <= entryMS {
			found = i
		}
	}
	if found < 0 {
		return entry, entryMS
	}
	return found, max(entryMS-slots[found].StartMS, 0)
}

// queueState is a session's playback state. Position is an
// observation: PositionMS was true at PositionAt; snapshots
// extrapolate forward with Rate while Playing.
type queueState struct {
	Entries      []QueueEntry
	Index        int
	PositionMS   int64
	PositionAt   time.Time
	Playing      bool
	Rate         float64
	Volume       *float64
	Repeat       string
	Shuffle      bool
	QueueVersion int64
	Source       *QueueSource
}

// session is the manager's in-memory record of one playback session.
type session struct {
	id         string
	ownerID    string
	ownerName  string
	endpointID string
	authority  string
	q          queueState

	// Remote plumbing: the live driver and, when the whole queue plays
	// as one stream, the timeline that maps positions. Loaded per item
	// instead, slots map the loaded media back to queue entries and
	// mediaIndex is the item the device last reported playing.
	driver       Driver
	driverCancel func()
	timeline     *TimelineMedia
	slots        []mediaSlot
	mediaIndex   int
	// entry is the current entry's place; nil until that is read, when
	// nothing may be written for it, and for a mirror, whose client keeps
	// its own places.
	entry *entryPlace
	// moving counts the loads under way that move the session. The device
	// reports in terms of the old load or the new one meanwhile, and the
	// session's index is not settled, so nothing it says is read.
	moving int
	// idle says the device holds no playback (DriverEvent.Idle): it has
	// nothing to resume or to seek in, so playing on is a load.
	idle bool

	// heard is how long the queue has played by the client's reports
	// since it became this session's.
	heard time.Duration
	// still is where a paused session stands and since when (settle).
	still stillness
	// heardOutAt is when another device last heard this queue out.
	heardOutAt time.Time

	createdAt time.Time
	updatedAt time.Time
	ended     bool
}

// Session is the public snapshot handed to the API layer and pushed to
// watchers. Position is already extrapolated to the snapshot instant.
type Session struct {
	ID           string
	EndpointID   string
	EndpointName string
	OwnerUserID  string
	OwnerName    string
	Authority    string
	Playing      bool
	Index        int
	PositionMS   int64
	PositionAt   time.Time
	Rate         float64
	Volume       *float64
	Repeat       string
	Shuffle      bool
	QueueVersion int64
	Entries      []QueueEntry
	Ended        bool
	UpdatedAt    time.Time
}

// EndedSession is one stopped queue: an ended session's final state,
// read back from the history rows, or that of a session paused on
// another device. It has no live half by construction - no `playing`,
// nothing to extrapolate, no queue version - because restoring one means
// starting a new session from this queue, not reviving this one.
type EndedSession struct {
	ID           string
	EndpointID   string
	EndpointName string
	Authority    string
	Index        int
	PositionMS   int64
	PositionAt   time.Time
	Rate         float64
	Repeat       string
	Shuffle      bool
	Entries      []QueueEntry
	// Source is what the queue was built from, nil for one put together
	// by hand.
	Source *QueueSource
}

// on reports whether the session is live and still on the entry a command
// found it on: entry index of the queue at version. The caller holds the
// service's lock.
func (sess *session) on(index int, version int64) bool {
	return !sess.ended && sess.q.Index == index && sess.q.QueueVersion == version
}

// extrapolate returns the position the observation implies at now.
func (q *queueState) extrapolate(now time.Time) int64 {
	if !q.Playing || q.PositionAt.IsZero() {
		return q.PositionMS
	}
	elapsed := now.Sub(q.PositionAt)
	if elapsed <= 0 {
		return q.PositionMS
	}
	rate := q.Rate
	if rate <= 0 {
		rate = 1
	}
	pos := q.PositionMS + int64(float64(elapsed.Milliseconds())*rate)
	if cur := q.currentDurationMS(); cur > 0 && pos > cur {
		pos = cur
	}
	return pos
}

// nearest is index brought to the closest entry the queue has.
func (q *queueState) nearest(index int) int {
	return max(0, min(index, len(q.Entries)-1))
}

// currentPID is the pid of the entry the queue is on, or "".
func (q *queueState) currentPID() string {
	if q.Index >= 0 && q.Index < len(q.Entries) {
		return q.Entries[q.Index].PID
	}
	return ""
}

func (q *queueState) currentDurationMS() int64 {
	if q.Index >= 0 && q.Index < len(q.Entries) {
		return q.Entries[q.Index].DurationMS
	}
	return 0
}

// persistedState is the JSON checkpoint written to playback_sessions.
type persistedState struct {
	Entries      []persistedEntry `json:"entries"`
	Index        int              `json:"index"`
	PositionMS   int64            `json:"positionMs"`
	Playing      bool             `json:"playing"`
	Rate         float64          `json:"rate"`
	Repeat       string           `json:"repeat,omitempty"`
	Shuffle      bool             `json:"shuffle,omitempty"`
	QueueVersion int64            `json:"queueVersion"`
	Source       *QueueSource     `json:"source,omitempty"`
}

type persistedEntry struct {
	PID        string `json:"pid"`
	Title      string `json:"title"`
	Artist     string `json:"artist,omitempty"`
	DurationMS int64  `json:"durationMs,omitempty"`
}

func (s *session) persisted() string {
	ps := persistedState{
		Index:        s.q.Index,
		PositionMS:   s.q.PositionMS,
		Playing:      s.q.Playing,
		Rate:         s.q.Rate,
		Repeat:       s.q.Repeat,
		Shuffle:      s.q.Shuffle,
		QueueVersion: s.q.QueueVersion,
		Source:       s.q.Source,
	}
	for _, e := range s.q.Entries {
		ps.Entries = append(ps.Entries, persistedEntry(e))
	}
	data, err := json.Marshal(ps)
	if err != nil {
		return "{}"
	}
	return string(data)
}

// Wire frames the connect package originates. Shapes mirror the spec
// components (PlaybackSession, WsSessionFrame, WsEndpointCommandFrame);
// the api package owns the client-to-server halves.

type wireEntry struct {
	PID        string `json:"pid"`
	Title      string `json:"title"`
	Artist     string `json:"artist,omitempty"`
	DurationMS int64  `json:"durationMs,omitempty"`
}

type wireSession struct {
	ID           string      `json:"id"`
	EndpointID   string      `json:"endpointId"`
	EndpointName string      `json:"endpointName,omitempty"`
	Mine         bool        `json:"mine"`
	OwnerName    string      `json:"ownerName,omitempty"`
	Authority    string      `json:"authority"`
	Playing      bool        `json:"playing"`
	Index        int         `json:"index"`
	PositionMS   int64       `json:"positionMs"`
	PositionAt   string      `json:"positionAt"`
	Rate         float64     `json:"rate"`
	Volume       *float64    `json:"volume,omitempty"`
	Repeat       string      `json:"repeat,omitempty"`
	Shuffle      bool        `json:"shuffle,omitempty"`
	QueueVersion int64       `json:"queueVersion"`
	Entries      []wireEntry `json:"entries,omitempty"`
	Ended        bool        `json:"ended,omitempty"`
	UpdatedAt    string      `json:"updatedAt"`
}

type wireSessionFrame struct {
	Type    string      `json:"type"`
	Session wireSession `json:"session"`
}

type wireEndpointCommand struct {
	Type       string   `json:"type"`
	ID         string   `json:"id"`
	SessionID  string   `json:"sessionId"`
	Verb       string   `json:"verb"`
	ItemPids   []string `json:"itemPids,omitempty"`
	Index      *int     `json:"index,omitempty"`
	PositionMS *int64   `json:"positionMs,omitempty"`
	Play       *bool    `json:"play,omitempty"`
	Volume     *float64 `json:"volume,omitempty"`
	Rate       *float64 `json:"rate,omitempty"`
	Repeat     string   `json:"repeat,omitempty"`
	Shuffle    *bool    `json:"shuffle,omitempty"`
	// Source rides a load, so a queue handed over keeps its name.
	Source *QueueSource `json:"source,omitempty"`
}

// WireSessionPayload converts a snapshot into the wire session object
// (the PlaybackSession schema) for one receiver, without the frame
// envelope; acks embed it directly.
func WireSessionPayload(s Session, forUserID string, withEntries bool) any {
	frame := WireSessionFrame(s, forUserID, withEntries).(wireSessionFrame)
	return frame.Session
}

// WireSessionFrame converts a snapshot into a session frame for one
// receiver: Mine is receiver-relative, OwnerName shows only on
// sessions the receiver does not own, and entries ride only when
// withEntries (the first frame of a watch and queue changes).
func WireSessionFrame(s Session, forUserID string, withEntries bool) any {
	ws := wireSession{
		ID:           s.ID,
		EndpointID:   s.EndpointID,
		EndpointName: s.EndpointName,
		Mine:         s.OwnerUserID == forUserID,
		Authority:    s.Authority,
		Playing:      s.Playing,
		Index:        s.Index,
		PositionMS:   s.PositionMS,
		PositionAt:   s.PositionAt.UTC().Format("2006-01-02T15:04:05.000Z07:00"),
		Rate:         s.Rate,
		Volume:       s.Volume,
		Repeat:       s.Repeat,
		Shuffle:      s.Shuffle,
		QueueVersion: s.QueueVersion,
		Ended:        s.Ended,
		UpdatedAt:    s.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000Z07:00"),
	}
	if !ws.Mine {
		ws.OwnerName = s.OwnerName
	}
	if withEntries {
		ws.Entries = make([]wireEntry, 0, len(s.Entries))
		for _, e := range s.Entries {
			ws.Entries = append(ws.Entries, wireEntry(e))
		}
	}
	return wireSessionFrame{Type: "session", Session: ws}
}
