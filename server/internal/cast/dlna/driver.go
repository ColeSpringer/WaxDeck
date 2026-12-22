package dlna

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/colespringer/waxdeck/server/internal/connect"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// Device identifies one discovered renderer well enough to dial it.
type Device struct {
	Location string
	UDN      string
	Name     string
}

const (
	// defaultPollInterval is the transport poll cadence. One second
	// matches what renderer remotes do; anything faster only warms the
	// renderer's HTTP stack.
	defaultPollInterval = time.Second
	// volumeEvery spaces GetVolume calls out to every fifth poll:
	// volume moves rarely and RenderingControl is a separate request.
	volumeEvery = 5
	// maxPollFailures is how many consecutive failed polls mean the
	// renderer is gone rather than busy.
	maxPollFailures = 5
	// eventBuffer bounds the events channel. Observations are
	// absolute, so a lagging consumer loses nothing it cannot
	// reconstruct from the next tick.
	eventBuffer = 16
	// seekStartWait bounds how long a seek waits for a renderer that is
	// still starting its item.
	seekStartWait = 5 * time.Second
)

// Dial returns a DialFunc for the device. The description is fetched
// per dial, not cached from discovery, so a renderer that rebooted onto
// new control URLs still connects.
func (dev Device) Dial(group *supervise.Group, log Logger) connect.DialFunc {
	if log == nil {
		log = nopLogger{}
	}
	return func(ctx context.Context) (connect.Driver, error) {
		desc, err := fetchDescription(ctx, dev.Location)
		if err != nil {
			return nil, err
		}
		if desc.AVTransport == "" {
			return nil, fmt.Errorf("dlna: device at %s exposes no avtransport service", dev.Location)
		}
		udn := dev.UDN
		if udn == "" {
			udn = desc.UDN
		}
		if udn == "" {
			udn = dev.Location
		}
		cl := newClient(desc)
		// Ask what the renderer plays, once, here. It is a fixed property
		// of the device, so asking per load would spend a SOAP round trip
		// to learn the same answer; and a renderer that cannot answer is
		// not a renderer that cannot play, so a failure narrows nothing
		// and the caller falls back to the mp3 floor.
		var accepts []string
		if desc.ConnectionManager != "" {
			mimes, err := cl.protocolInfo(ctx)
			if err != nil {
				log.Warn("dlna: renderer did not report its protocol info; using the format floor",
					"udn", udn, "err", err)
			} else {
				accepts = make([]string, 0, len(mimes))
				for mime := range mimes {
					accepts = append(accepts, mime)
				}
				slices.Sort(accepts)
			}
		}
		return &driver{
			cl:           cl,
			group:        group,
			log:          log,
			udn:          udn,
			accepts:      accepts,
			pollInterval: defaultPollInterval,
			events:       make(chan connect.DriverEvent, eventBuffer),
			turn:         connect.NewTurn(),
			lastVolume:   -1,
		}, nil
	}
}

// driver drives one renderer for one load at a time. The renderer
// offers no eventing worth trusting, so a poll worker started per load
// observes transport state and synthesizes DriverEvents, including the
// track-to-track advance the renderer will not do on its own.
type driver struct {
	cl    *client
	group *supervise.Group
	log   Logger
	udn   string
	// accepts is the renderer's Sink media types, read once at dial and
	// immutable after. Empty means it declared nothing usable.
	accepts      []string
	pollInterval time.Duration

	events chan connect.DriverEvent
	turn   connect.Turn

	mu       sync.Mutex
	items    []connect.MediaItem
	index    int
	played   bool
	finished bool
	// paused says the last poll found the renderer paused.
	paused bool
	// named says the renderer has named an item of this load as what it
	// plays, so any other name is somebody else's media; taken says it
	// gave one last, and holds nothing of this load until it names that
	// again.
	named, taken bool
	// startMS is the position of a load made without playing, which only
	// its first play can seek to.
	startMS    int64
	lastVolume int
	closed     bool
	cancelPoll context.CancelFunc
	pollDone   chan struct{}
	// load numbers the loads, seeks, plays, pauses and stops the renderer
	// took, stamped on every report so the session can drop what
	// describes playback one of them has since changed.
	load uint64
	// moved counts what takes the renderer off the item it plays or
	// moves the playhead, a load and a stop as they go out and the close
	// included. A seek still waiting gives up once it has changed.
	moved uint64
}

// Idle reports whether the renderer is free to be taken over. Setting
// a transport URI replaces what a renderer is playing and loses where
// it was, so anything doing that for a diagnosis rather than for a
// listener asks first: playing, starting, or paused is somebody's
// music, whether it came from WaxDeck or from the phone that was here
// before it.
//
// A transport read that fails answers idle: the load about to fail
// with the device's own fault says more than a refusal invented here.
func (d *driver) Idle(ctx context.Context) (bool, string) {
	state, err := d.cl.transportState(ctx)
	if err != nil {
		return true, ""
	}
	switch state {
	case statePlaying, stateTransitioning:
		return false, "this renderer is already playing something"
	case statePaused:
		// Paused is the commonest way a device sits in the middle of
		// something: a film somebody walked away from is still theirs,
		// and replacing the transport URI loses where they were.
		return false, "this renderer has something paused"
	}
	return true, ""
}

// Load replaces the renderer's queue with items starting at index. The
// item's mime type is used as given: the caller already applied the
// transcode floor policy, so by here every URL is device-playable.
// When play is false only the URI is set: most renderers refuse Seek
// while stopped, so positionMS waits for the Play that starts it.
func (d *driver) Load(ctx context.Context, items []connect.MediaItem, index int, positionMS int64, play bool) error {
	if index < 0 || index >= len(items) {
		return fmt.Errorf("dlna: load index %d out of range for %d items", index, len(items))
	}
	give, err := d.turn.Take(ctx)
	if err != nil {
		return err
	}
	defer give()
	polling := d.stopPoll()
	d.mu.Lock()
	closed := d.closed
	d.moved++
	d.mu.Unlock()
	if closed {
		return fmt.Errorf("dlna: driver is closed")
	}

	item := items[index]
	if err := d.cl.setURI(ctx, item.URL, didlLite(item)); err != nil {
		// Refused, the renderer plays on what it had, and the poll goes
		// on reporting that under the load it already was.
		if polling {
			d.startPoll()
		}
		return err
	}
	d.mu.Lock()
	d.items = slices.Clone(items)
	d.index = index
	d.played = false
	d.finished = false
	d.paused = false
	d.named, d.taken = false, false
	d.startMS = 0
	if !play {
		d.startMS = positionMS
	}
	d.load++
	d.mu.Unlock()
	// The renderer holds this load now, so it is what the poll reports
	// whatever fails next.
	defer d.startPoll()
	if play {
		if err := d.playFrom(ctx, positionMS); err != nil {
			return err
		}
	}
	d.setNext(ctx, items, index)
	return nil
}

// playFrom starts the renderer, at positionMS where that is not zero. One
// that refuses to seek plays from the top.
func (d *driver) playFrom(ctx context.Context, positionMS int64) error {
	if err := d.cl.play(ctx); err != nil {
		return err
	}
	if positionMS > 0 {
		if err := d.seek(ctx, positionMS); err != nil {
			d.log.Warn("dlna: resume seek refused", "udn", d.udn, "err", err)
		}
	}
	return nil
}

// seek moves the playhead. A renderer still opening its stream refuses
// one, so a refusal from there is asked again until it plays, or until
// something else moved it meanwhile.
func (d *driver) seek(ctx context.Context, positionMS int64) error {
	moves := func() uint64 {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.moved
	}
	began := moves()
	deadline := time.Now().Add(seekStartWait)
	for last := false; ; {
		err := d.cl.seek(ctx, positionMS)
		if err == nil || last || time.Now().After(deadline) {
			return err
		}
		state, stateErr := d.cl.transportState(ctx)
		switch {
		case stateErr != nil:
			return err
		case state == statePlaying:
			// It may have started between the two.
			last = true
		case state != stateTransitioning:
			return err
		default:
			select {
			case <-ctx.Done():
				return err
			case <-time.After(d.pollInterval / 4):
			}
		}
		if moves() != began {
			return err
		}
	}
}

// setNext arms the renderer's gapless slot with the item after index.
// Best effort by design: SetNextAVTransportURI is optional in the wild
// and a 718 or 602 refusal only means the poll loop does the advance. The
// same track again is left to that too: the step onto it would not show.
func (d *driver) setNext(ctx context.Context, items []connect.MediaItem, index int) {
	if index+1 >= len(items) || items[index+1].URL == items[index].URL {
		return
	}
	next := items[index+1]
	if err := d.cl.setNextURI(ctx, next.URL, didlLite(next)); err != nil {
		d.log.Warn("dlna: renderer refused next uri", "udn", d.udn, "err", err)
	}
}

func (d *driver) Play(ctx context.Context) error {
	d.mu.Lock()
	startMS := d.startMS
	d.startMS = 0
	d.mu.Unlock()
	return d.count(d.playFrom(ctx, startMS))
}

func (d *driver) Pause(ctx context.Context) error { return d.count(d.cl.pause(ctx)) }

// count numbers a command the renderer answered with err, if it took it: a
// poll that began before it reports what the command has since changed.
func (d *driver) count(err error) error {
	if err == nil {
		d.mu.Lock()
		d.load++
		d.mu.Unlock()
	}
	return err
}

// Stop leaves alone what somebody else has put on the renderer since. No
// poll runs until it is answered: one that found the renderer stopped would
// take that for the item's end, and start the next.
func (d *driver) Stop(ctx context.Context) error {
	d.mu.Lock()
	d.moved++
	d.mu.Unlock()
	give, err := d.turn.Take(ctx)
	if err != nil {
		return err
	}
	defer give()
	d.mu.Lock()
	taken := d.taken
	d.mu.Unlock()
	if taken {
		return nil
	}
	if d.stopPoll() {
		defer d.startPoll()
	}
	err = d.count(d.cl.stop(ctx))
	// Nothing came to an end, so nothing follows. A renderer that refused
	// plays on, and the next poll has its item come to an end again.
	d.mu.Lock()
	d.finished = true
	d.mu.Unlock()
	return err
}

func (d *driver) SeekTo(ctx context.Context, positionMS int64) error {
	if err := d.seek(ctx, positionMS); err != nil {
		return err
	}
	// A seek moves playback as a load does: a poll that began before the
	// renderer took it reports the playhead it left.
	d.mu.Lock()
	d.load++
	d.moved++
	d.mu.Unlock()
	return nil
}

func (d *driver) SetVolume(ctx context.Context, volume float64) error {
	v := int(math.Round(volume * 100))
	v = max(0, min(100, v))
	return d.cl.setVolume(ctx, v)
}

func (d *driver) SetRate(context.Context, float64) error {
	return fmt.Errorf("dlna: renderers play at fixed rate")
}

func (d *driver) Events() <-chan connect.DriverEvent { return d.events }

// CurrentLoad is the number of the newest load or command the renderer took.
func (d *driver) CurrentLoad() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.load
}

// AcceptedFormats reports the renderer's Sink media types, so the
// resolver can serve something better than the mp3 floor when the
// renderer and the engine agree on one. Fixed at dial; never nil-checked
// by the caller, which reads an empty result as "no constraint".
func (d *driver) AcceptedFormats() []string { return d.accepts }

// Close stops the poll worker and closes the events channel. The
// renderer is left as it is: closing a driver ends the session's view
// of the device, not whatever the device is doing.
func (d *driver) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	d.moved++
	d.mu.Unlock()
	// Nothing starts another from here on, a load still under way included.
	d.stopPoll()
	close(d.events)
	return nil
}

// startPoll spawns the poll worker for the current load under its own
// context, detached from the Load request's. A closed driver gets none.
func (d *driver) startPoll() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	d.cancelPoll, d.pollDone = cancel, done
	d.group.GoOnce(ctx, "dlna-poll-"+d.udn, func(ctx context.Context) error {
		defer close(done)
		d.poll(ctx)
		return nil
	})
}

// stopPoll cancels the running poll worker and waits it out, so the
// caller can mutate driver state or close the events channel without
// racing an emit. It reports whether one was running.
func (d *driver) stopPoll() bool {
	d.mu.Lock()
	cancel, done := d.cancelPoll, d.pollDone
	d.cancelPoll, d.pollDone = nil, nil
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	return cancel != nil
}

// poll observes the renderer once per interval until canceled. Five
// consecutive failures mean the device is gone: emit Fatal and end.
func (d *driver) poll(ctx context.Context) {
	ticker := time.NewTicker(d.pollInterval)
	defer ticker.Stop()
	failures := 0
	for tick := 0; ; tick++ {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		ev, err := d.observe(ctx, tick)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failures++
			if failures >= maxPollFailures {
				d.log.Warn("dlna: renderer unreachable, ending driver", "udn", d.udn, "err", err)
				d.emit(connect.DriverEvent{At: time.Now(), Fatal: true, Err: err})
				return
			}
			continue
		}
		failures = 0
		d.emit(ev)
	}
}

// observe reads transport and position state and runs the advance
// machine: renderers stop at the end of a URI, so moving through the
// item list is this driver's job unless the renderer honored the next
// slot itself.
func (d *driver) observe(ctx context.Context, tick int) (connect.DriverEvent, error) {
	// Stamped before the reads: what they return may predate a seek the
	// renderer takes while they are on the wire.
	d.mu.Lock()
	load := d.load
	d.mu.Unlock()
	state, err := d.cl.transportState(ctx)
	if err != nil {
		return connect.DriverEvent{}, err
	}
	pos, err := d.cl.positionInfo(ctx)
	if err != nil {
		return connect.DriverEvent{}, err
	}

	d.mu.Lock()
	items := d.items
	index := d.index
	played := d.played
	finished := d.finished
	wasPaused, wasTaken := d.paused, d.taken
	own := slices.ContainsFunc(items, func(it connect.MediaItem) bool { return it.URL == pos.TrackURI })
	switch {
	case own:
		// Back on the load, it may be: some take up again what an
		// announcement interrupted.
		d.named, d.taken = true, false
	case d.named && pos.TrackURI != "":
		d.taken = true
	}
	taken := d.taken
	d.mu.Unlock()

	playing := state == statePlaying || state == stateTransitioning
	if playing && !taken {
		// Started again at the renderer, a finished item has its end to
		// come to again.
		played, finished = true, false
	}
	ended := state == stateStopped || state == stateNoMedia
	positionMS := pos.RelMS
	// A renderer opening a stream answers zero, and some never answer.
	unplaced := state == stateTransitioning || !pos.RelKnown
	justFinished := false

	switch {
	case taken:
		// Another app, or the renderer's own remote, plays its media here:
		// neither its place nor its end is this load's.
		playing, positionMS = false, 0
	case playing && index+1 < len(items) && pos.TrackURI != "" && pos.TrackURI == items[index+1].URL && pos.TrackURI != items[index].URL:
		// The renderer promoted the next slot itself (gapless): the
		// playing URI moved on without a STOPPED gap. Follow it and
		// re-arm the slot.
		index++
		d.setNext(ctx, items, index)
	case ended && (wasPaused || wasTaken):
		// It gave up a pause, or came back to the load without playing it.
		// Nothing came to an end, so nothing follows.
		finished = true
	case ended && played && !finished:
		if index+1 < len(items) {
			// Renderer-driven advance: load and start the next item
			// ourselves. A failure here counts as a poll failure so a
			// dead device still trips Fatal.
			index++
			d.mu.Lock()
			d.moved++
			d.mu.Unlock()
			item := items[index]
			if err := d.cl.setURI(ctx, item.URL, didlLite(item)); err != nil {
				return connect.DriverEvent{}, err
			}
			if err := d.cl.play(ctx); err != nil {
				return connect.DriverEvent{}, err
			}
			d.setNext(ctx, items, index)
			playing, unplaced = true, false
			positionMS = 0
		} else {
			finished = true
			justFinished = true
		}
	}

	if unplaced {
		positionMS = 0
	}

	ev := connect.DriverEvent{
		At:         time.Now(),
		Playing:    playing,
		Index:      index,
		PositionMS: positionMS,
		Finished:   justFinished,
		Idle:       taken || (ended && !playing),
		Own:        own && !taken,
		Unplaced:   unplaced,
		Load:       load,
	}

	if tick%volumeEvery == 0 {
		vol, err := d.cl.volume(ctx)
		if err != nil {
			return connect.DriverEvent{}, err
		}
		d.mu.Lock()
		if vol != d.lastVolume {
			d.lastVolume = vol
			f := float64(vol) / 100
			ev.Volume = &f
		}
		d.mu.Unlock()
	}

	d.mu.Lock()
	if d.index != index {
		d.moved++
	}
	d.index = index
	d.played = played
	d.finished = finished
	d.paused = state == statePaused
	if playing {
		// Its first play, wherever that was pressed.
		d.startMS = 0
	}
	d.mu.Unlock()
	return ev, nil
}

// emit delivers without blocking the poll: observations are absolute,
// so when the consumer lags, the oldest buffered event is dropped for
// the newest.
func (d *driver) emit(ev connect.DriverEvent) {
	for {
		select {
		case d.events <- ev:
			return
		default:
		}
		select {
		case <-d.events:
		default:
		}
	}
}
