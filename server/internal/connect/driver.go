// Package connect is the multi-device control core: the endpoint
// registry (who can play), the session manager (what is playing
// where), and the command routing between controllers, the server, and
// player endpoints. Remote endpoints (cast, DLNA, jukebox) are driven
// by the server through the Driver interface; first-party clients
// drive themselves and mirror their state here, staying remotely
// controllable through routed commands over their WebSocket.
package connect

import (
	"context"
	"time"
)

// MediaItem is one device-fetchable stream: an absolute URL the
// endpoint pulls itself, plus display metadata for the device's own
// UI (cast receivers and renderers show it).
//
// One queue entry is usually one item, but not always: a multi-file
// audiobook is one entry laid out over one item per part, because a
// device fetches whole files and steps through them itself. Entry and
// PartStartMS are what the session manager rebuilds queue positions
// from, so a resolver that renders several items for one entry must
// fill them; drivers never read either.
type MediaItem struct {
	PID        string
	URL        string
	MimeType   string
	Title      string
	Artist     string
	ArtURL     string
	DurationMS int64
	// Entry is the index, in the queue this render was asked for, of
	// the entry this item plays part or all of.
	Entry int
	// PartStartMS is where this item begins on its entry's own
	// timeline; zero for an entry rendered whole, and negative for a
	// trimmed track sent as its whole file, which begins before it.
	PartStartMS int64
	// Trimmed says this is such a file, which can play on past the
	// entry's end whether or not it begins before its start.
	Trimmed bool
	// Refusal is why the endpoint cannot play this item, nil where it can.
	// Drivers are handed none that has one.
	Refusal error
}

// DriverEvent is one state observation from a driven endpoint. Fields
// are absolute: Index and PositionMS locate playback inside the loaded
// items at the At instant. Finished means the whole load ran out (not
// a single track ending; drivers advance through their items
// themselves). Idle means the device holds no playback - stopped,
// loaded and not started, its media or its app gone - so Index and
// PositionMS say nothing: a stopped device answers zero for both.
// Own means the device names what it plays as an item of the load, which
// not every device can say. Unplaced means the report does not say where
// playback is: the item is still loading, or the report is of the volume
// alone. PositionMS is then zero and means nothing.
// Fatal means the endpoint is gone and the
// driver is dead; the session ends.
type DriverEvent struct {
	At         time.Time
	Playing    bool
	Index      int
	PositionMS int64
	Volume     *float64
	Finished   bool
	Idle       bool
	Own        bool
	Unplaced   bool
	Fatal      bool
	Err        error
	// Load is the load or command the observation describes, numbered as
	// the driver's LoadCounter numbers them: zero is from before the
	// first. The observations of a driver without one are all read as
	// current.
	Load uint64
}

// LoadCounter is the optional capability of a driver that numbers what
// changes its playback - each load and each seek the device takes, and
// each play, pause and stop where a report can be under way across one -
// and stamps each event with the one it describes. Events queue between
// the driver and the session, so a report from before a load or a
// command can reach the session after that set the state itself; of an
// event older than CurrentLoad the session reads the volume alone. A
// driver counts a command no later than the call returns, which is
// before the session writes, and does not count one the device refused:
// the media it still plays is what its reports go on describing.
// CurrentLoad is called under the session lock and must not block.
type LoadCounter interface {
	CurrentLoad() uint64
}

// EndpointTarget describes the endpoint a load is being rendered for.
// Kind is what picks the format floor; Formats is what the endpoint
// itself said it accepts, when it says anything at all.
type EndpointTarget struct {
	Kind string
	// Formats are the media types the endpoint declared, lowercased and
	// in the endpoint's own spelling (renderers disagree about
	// `audio/flac` versus `audio/x-flac`, so a resolver normalizes
	// before comparing). Empty means the endpoint declared nothing, or
	// declared a wildcard, which constrains nothing either way: the
	// floor stands.
	Formats []string
}

// FormatSink is the optional capability of a driver whose endpoint
// declares what it can play. A driver that does not implement it is
// treated as having declared nothing, which is the same answer a driver
// whose device answered a wildcard gives.
type FormatSink interface {
	AcceptedFormats() []string
}

// TargetFor builds the target for an endpoint and the driver currently
// dialed to it.
func TargetFor(kind string, d Driver) EndpointTarget {
	t := EndpointTarget{Kind: kind}
	if fs, ok := d.(FormatSink); ok {
		t.Formats = fs.AcceptedFormats()
	}
	return t
}

// Idler is the optional capability of a driver that can say whether
// its device is in the middle of something. Loading media takes a
// device over - on a Chromecast it launches the default media receiver
// over whatever app is running - so anything that would do that for a
// diagnosis rather than for a listener asks first. A driver that does
// not implement it is treated as idle, which is what a device with
// nothing to report would say.
//
// The detail names what is playing: "busy" a listener cannot place is
// not something they can act on.
type Idler interface {
	Idle(ctx context.Context) (idle bool, detail string)
}

// Turn has a driver's loads and stops wait for one another. A stop that
// overtakes a load under way comes before what that goes on to play, and
// leaves the device playing with its session over.
type Turn chan struct{}

func NewTurn() Turn { return make(Turn, 1) }

// Take waits for the turn, or for ctx to end, and answers what gives the
// turn up again.
func (t Turn) Take(ctx context.Context) (give func(), err error) {
	select {
	case t <- struct{}{}:
		return func() { <-t }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Driver drives one physical output for one load at a time. Load
// replaces whatever is playing. Implementations serialize their own
// protocol I/O, a Stop after the Load it finds under way (Turn); calls
// may block on the device. Events delivers state observations until
// Close; it is never closed by the driver before Close so consumers can
// range freely.
type Driver interface {
	Load(ctx context.Context, items []MediaItem, index int, positionMS int64, play bool) error
	Play(ctx context.Context) error
	Pause(ctx context.Context) error
	Stop(ctx context.Context) error
	SeekTo(ctx context.Context, positionMS int64) error
	SetVolume(ctx context.Context, volume float64) error
	SetRate(ctx context.Context, rate float64) error
	Events() <-chan DriverEvent
	Close() error
}

// DialFunc opens a live driver to a device endpoint. The session
// manager dials when a session starts and closes when it ends, so
// idle devices hold no connections.
type DialFunc func(ctx context.Context) (Driver, error)
