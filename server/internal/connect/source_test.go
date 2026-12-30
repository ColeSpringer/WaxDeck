package connect

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// clock is a service's time, moved by the test.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Now()} }

func (c *clock) read() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

var (
	albumBlue = &QueueSource{Kind: "album", Label: "Blue", PID: "al-blue"}
	albumRed  = &QueueSource{Kind: "album", Label: "Red", PID: "al-red"}
	twoTracks = []string{"tr-one", "tr-two"}
)

// phone is a signed-in client reporting what it plays, on a service with
// a clock the test moves.
type phone struct {
	t    *testing.T
	svc  *Service
	at   *clock
	link *ClientLink
	// sent is every frame the server sent, for a test that reads them.
	mu   sync.Mutex
	sent []any
}

func newPhone(t *testing.T, opts ...func(*Config)) *phone {
	t.Helper()
	at := newClock()
	svc, _, _ := newTestService(t, append(opts, func(c *Config) { c.Now = at.read })...)
	p := &phone{t: t, svc: svc, at: at}
	p.connect("se-phone")
	return p
}

// connect opens a connection that answers every command routed to it.
func (p *phone) connect(sessionID string) {
	p.t.Helper()
	p.link = NewClientLink("us-alice", "Alice", sessionID, "Phone", func(v any) bool {
		p.mu.Lock()
		p.sent = append(p.sent, v)
		p.mu.Unlock()
		if cmd, ok := v.(wireEndpointCommand); ok {
			p.svc.HandleCommandResult(cmd.ID, true, "", "")
		}
		return true
	})
	p.svc.HandleRegister(p.link, "Phone", true, true)
}

func (p *phone) report(rep SessionReport) {
	p.t.Helper()
	p.svc.HandleSessionReport(context.Background(), p.link, rep)
}

// play reports a queue starting, then plays on for heard, reporting every
// five seconds as the app does.
func (p *phone) play(src *QueueSource, pids []string, index int, heard time.Duration) {
	p.t.Helper()
	p.report(SessionReport{Playing: true, Index: index, ItemPids: pids, Source: src})
	for at := time.Duration(0); at < heard; {
		step := min(5*time.Second, heard-at)
		at += step
		p.at.advance(step)
		p.report(SessionReport{Playing: true, PositionMS: at.Milliseconds(), Index: index})
	}
}

// live is the id of the one session this account has.
func (p *phone) live() string {
	p.t.Helper()
	sessions := p.svc.Sessions("us-alice")
	if len(sessions) != 1 {
		p.t.Fatalf("%d live sessions, want one", len(sessions))
	}
	return sessions[0].ID
}

func (p *phone) end() {
	p.t.Helper()
	if err := p.svc.End(context.Background(), "us-alice", p.live()); err != nil {
		p.t.Fatal(err)
	}
	// The teardown writes the row once more.
	waitDrained(p.t, p.svc.cfg.Group)
	// The next report is past the grace that answers a stale one.
	p.at.advance(reportGrace + time.Second)
}

func (p *phone) history() []EndedSession {
	p.t.Helper()
	got, err := p.svc.SessionHistory(context.Background(), "us-alice", "")
	if err != nil {
		p.t.Fatal(err)
	}
	return got
}

// names is what each stopped queue was built from, newest first.
func names(history []EndedSession) []string {
	out := []string{}
	for _, e := range history {
		switch {
		case e.Source == nil:
			out = append(out, "by hand")
		case e.Source.Label == "":
			out = append(out, e.Source.Kind)
		default:
			out = append(out, e.Source.Label)
		}
	}
	return out
}

func (p *phone) wantHistory(want ...string) []EndedSession {
	p.t.Helper()
	got := p.history()
	if !slices.Equal(names(got), want) {
		p.t.Fatalf("stopped queues = %v, want %v", names(got), want)
	}
	return got
}

// A dead socket is noticed up to forty seconds after the last report, and
// a laptop closed on a playing album must not come back forty seconds
// further on.
func TestAMirrorSessionEndsNearItsLastReport(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	p.report(SessionReport{Playing: true, PositionMS: 20000, ItemPids: twoTracks, Source: albumBlue})
	reported := p.at.read()
	p.at.advance(40 * time.Second)
	p.svc.OnDisconnect(context.Background(), p.link)
	waitFor(t, func() bool { return len(p.history()) == 1 })
	got := p.history()[0]
	if got.PositionMS != 30000 {
		t.Errorf("position = %d, want ten seconds past the last report", got.PositionMS)
	}
	if want := reported.Add(10 * time.Second); !got.PositionAt.Equal(want) {
		t.Errorf("positionAt = %v, want %v", got.PositionAt, want)
	}
}

// One paused in the morning and closed at night stopped in the morning,
// so what was heard elsewhere between is the newer.
func TestAPausedMirrorSessionIsAsOldAsItsPause(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	p.report(SessionReport{Playing: false, PositionMS: 20000, ItemPids: twoTracks, Source: albumBlue})
	laptop := p.link
	p.at.advance(time.Hour)
	p.connect("se-other")
	p.report(SessionReport{Playing: false, PositionMS: 1000, ItemPids: twoTracks, Source: albumRed})
	p.svc.OnDisconnect(context.Background(), p.link)
	p.at.advance(time.Hour)
	p.svc.OnDisconnect(context.Background(), laptop)
	waitFor(t, func() bool { return len(p.history()) == 2 })
	if got := p.wantHistory("Red", "Blue"); got[1].PositionMS != 20000 {
		t.Errorf("position = %d, want where it was paused", got[1].PositionMS)
	}
}

// What a queue was built from survives a report without a queue, a move
// to another device and the row.
func TestASourceStaysWithItsQueue(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	ctx := context.Background()
	p.play(albumBlue, twoTracks, 0, 10*time.Second)
	id := p.live()

	tablet := clientLinkAnsweringLoads(p.svc, "us-alice", false)
	p.svc.HandleRegister(tablet, "Tablet", true, true)
	var load wireEndpointCommand
	tablet.send = func(v any) bool {
		if cmd, ok := v.(wireEndpointCommand); ok {
			if cmd.Verb == "load" {
				load = cmd
			}
			p.svc.HandleCommandResult(cmd.ID, true, "", "")
		}
		return true
	}
	if _, err := p.svc.Transfer(ctx, "us-alice", id, clientEndpointID(tablet.SessionID)); err != nil {
		t.Fatal(err)
	}
	if load.Source == nil || *load.Source != *albumBlue {
		t.Errorf("the load named %+v, want the album", load.Source)
	}
	wire, err := json.Marshal(load)
	if err != nil {
		t.Fatal(err)
	}
	if want := `"source":{"kind":"album","label":"Blue","pid":"al-blue"}`; !strings.Contains(string(wire), want) {
		t.Errorf("load frame %s, want %s in it", wire, want)
	}
	// On to a device the server drives, and off it again.
	if _, err := p.svc.Transfer(ctx, "us-alice", id, deviceEndpointID(t, p.svc, "us-alice")); err != nil {
		t.Fatal(err)
	}
	p.end()
	got := p.wantHistory("Blue")
	if *got[0].Source != *albumBlue {
		t.Errorf("history source = %+v, want %+v", got[0].Source, albumBlue)
	}
}

// A queue started on another device keeps the name it was started with.
func TestACreatedSessionKeepsItsSource(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	ctx := context.Background()
	for _, ep := range []string{deviceEndpointID(t, p.svc, "us-alice"), clientEndpointID(p.link.SessionID)} {
		if _, err := p.svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{
			EndpointID: ep, PIDs: twoTracks, Play: true, Source: albumRed,
		}); err != nil {
			t.Fatal(err)
		}
		p.end()
		if got := p.wantHistory("Red"); *got[0].Source != *albumRed {
			t.Errorf("history source = %+v, want %+v", got[0].Source, albumRed)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, v := range p.sent {
		if cmd, ok := v.(wireEndpointCommand); ok && cmd.Verb == "load" {
			if cmd.Source == nil || *cmd.Source != *albumRed {
				t.Errorf("the load named %+v, want the album", cmd.Source)
			}
		}
	}
}

func TestQueueKeySaysWhichQueueItIs(t *testing.T) {
	t.Parallel()
	entries := func(pids ...string) []QueueEntry {
		out := make([]QueueEntry, len(pids))
		for i, pid := range pids {
			out[i] = QueueEntry{PID: pid}
		}
		return out
	}
	ab, ba := entries("tr-a", "tr-b"), entries("tr-b", "tr-a")
	mix := &QueueSource{Kind: "mix"}
	library := &QueueSource{Kind: "library"}
	tapped := &QueueSource{Kind: "single", Label: "A", PID: "tr-a"}
	for _, c := range []struct {
		name       string
		src, other *QueueSource
		e, f       []QueueEntry
		same       bool
	}{
		{"an album shuffled is the album", albumBlue, albumBlue, ab, ba, true},
		{"a playlist renamed is the playlist", &QueueSource{Kind: "playlist", Label: "Old", PID: "pl-1"},
			&QueueSource{Kind: "playlist", Label: "New", PID: "pl-1"}, ab, ba, true},
		{"two albums are two", albumBlue, albumRed, ab, ab, false},
		{"a mix goes by its name", &QueueSource{Kind: "mix", Label: "Jazz"}, &QueueSource{Kind: "mix", Label: "Jazz"}, ab, ba, true},
		{"two named mixes are two", &QueueSource{Kind: "mix", Label: "Jazz"}, &QueueSource{Kind: "mix", Label: "Folk"}, ab, ab, false},
		{"an artist and a mix of one name are two", &QueueSource{Kind: "artist", Label: "Jazz"}, &QueueSource{Kind: "mix", Label: "Jazz"}, ab, ab, false},
		{"the whole library is one", library, library, ab, ba, true},
		{"a mix with no name is its entries", mix, mix, ab, ab, true},
		{"another mix with no name is another", mix, mix, ab, ba, false},
		{"a queue by hand is its entries", nil, nil, ab, ab, true},
		{"another by hand is another", nil, nil, ab, ba, false},
		{"an album of one track is the album, whatever follows it", albumBlue, albumBlue, entries("tr-a"), ab, true},
		{"and not its track", albumBlue, nil, entries("tr-a"), entries("tr-a"), false},
		{"a tapped item is that item, whatever follows it", tapped, tapped, entries("tr-a"), ab, true},
		{"tapped in a search or a listing", tapped, &QueueSource{Kind: "search", Label: "A", PID: "tr-a"}, ab, ab, true},
		{"or added to nothing by hand", tapped, nil, ab, entries("tr-a"), true},
		{"a tapped item with no pid is the one it began with", &QueueSource{Kind: "single"}, tapped, ab, ab, true},
		{"two items are two", nil, nil, entries("tr-a"), entries("tr-b"), false},
	} {
		if got := queueKey(c.src, c.e) == queueKey(c.other, c.f); got != c.same {
			t.Errorf("%s: same = %v, keys %q and %q", c.name, got, queueKey(c.src, c.e), queueKey(c.other, c.f))
		}
	}
}

// Each stopped queue is kept once, as it last stood, and an album come
// back to again and again does not push another queue out.
func TestAQueueIsKeptOnce(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	p.play(albumRed, twoTracks, 1, 10*time.Second)
	p.end()
	for i := range 6 {
		p.connect(fmt.Sprintf("se-again-%d", i))
		p.play(albumBlue, twoTracks, 0, time.Duration(i+1)*5*time.Second)
		p.end()
	}
	got := p.wantHistory("Blue", "Red")
	if got[0].PositionMS != 30000 {
		t.Errorf("the album stands at %d, want where it stopped last", got[0].PositionMS)
	}
	if err := p.svc.cfg.Store.PrunePlaybackSessions(context.Background(), sessionKeepPerKind); err != nil {
		t.Fatal(err)
	}
	p.wantHistory("Blue", "Red")
}

// A session closed late holds the older place of a queue heard further on
// another device since.
func TestALateEndKeepsTheNewerPlace(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	p.report(SessionReport{Playing: false, PositionMS: 1000, ItemPids: twoTracks, Source: albumBlue})
	laptop := p.link
	p.at.advance(time.Hour)
	p.connect("se-other")
	p.report(SessionReport{Playing: false, PositionMS: 50000, ItemPids: twoTracks, Source: albumBlue})
	p.svc.OnDisconnect(context.Background(), p.link)
	p.at.advance(time.Hour)
	p.svc.OnDisconnect(context.Background(), laptop)
	waitFor(t, func() bool { return len(p.svc.Sessions("us-alice")) == 0 && len(p.history()) == 1 })
	waitDrained(t, p.svc.cfg.Group)
	if got := p.wantHistory("Blue"); got[0].PositionMS != 50000 {
		t.Errorf("position = %d, want the newer one", got[0].PositionMS)
	}
}

// A queue a live session holds is not one to come back to.
func TestHistoryLeavesOutALiveQueue(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	p.play(albumBlue, twoTracks, 0, 10*time.Second)
	p.end()
	p.play(albumRed, twoTracks, 0, 10*time.Second)
	p.end()
	p.wantHistory("Red", "Blue")
	p.play(albumBlue, twoTracks, 1, 0)
	p.wantHistory("Red")
	p.end()
	p.wantHistory("Blue", "Red")
}

// A restart leaves the rows of sessions it cut off as they were, so one
// queue can hold several; each is answered once, and the older ones do
// not take the place of other queues.
func TestARestartAnswersEachQueueOnce(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	ctx := context.Background()
	for i := range 4 {
		p.play(&QueueSource{Kind: "album", Label: fmt.Sprint("Album ", i), PID: fmt.Sprint("al-", i)}, twoTracks, 0, 5*time.Second)
		p.end()
	}
	for i := range 4 {
		p.connect(fmt.Sprintf("se-cut-%d", i))
		p.play(albumBlue, twoTracks, 0, 5*time.Second)
	}
	restarted, err := New(ctx, p.svc.cfg)
	if err != nil {
		t.Fatal(err)
	}
	p.svc = restarted
	want := []string{"Blue", "Album 3", "Album 2", "Album 1", "Album 0"}
	p.wantHistory(want...)
	if err := p.svc.cfg.Store.PrunePlaybackSessions(ctx, sessionKeepPerKind); err != nil {
		t.Fatal(err)
	}
	p.wantHistory(want...)
}

// One connection is one session, so a queue left for another on the same
// device is kept as it stood, once it was really listened to.
func TestAReplacedQueueIsKept(t *testing.T) {
	t.Parallel()
	three := []string{"tr-one", "tr-two", "tr-three"}
	episode := []string{"tr-three"}
	for _, c := range []struct {
		name string
		do   func(p *phone)
		want []string
	}{
		{"heard for thirty seconds", func(p *phone) {
			p.play(albumBlue, twoTracks, 1, 30*time.Second)
			p.report(SessionReport{Playing: true, ItemPids: episode, Source: &QueueSource{Kind: "single", PID: "tr-three"}})
		}, []string{"Blue"}},
		{"heard for ten", func(p *phone) {
			p.play(albumBlue, twoTracks, 0, 10*time.Second)
			p.report(SessionReport{Playing: true, ItemPids: episode})
		}, []string{}},
		{"paused for a minute after ten", func(p *phone) {
			p.play(albumBlue, twoTracks, 0, 10*time.Second)
			p.report(SessionReport{PositionMS: 10000})
			p.at.advance(time.Minute)
			p.report(SessionReport{Playing: true, ItemPids: episode})
		}, []string{}},
		{"silent for a minute after ten", func(p *phone) {
			p.play(albumBlue, twoTracks, 0, 10*time.Second)
			p.at.advance(time.Minute)
			p.report(SessionReport{Playing: true, ItemPids: episode})
		}, []string{}},
		{"one item", func(p *phone) {
			p.play(albumBlue, []string{"tr-one"}, 0, 40*time.Second)
			p.report(SessionReport{Playing: true, ItemPids: twoTracks, Source: albumRed})
		}, []string{}},
		{"run out", func(p *phone) {
			p.play(albumBlue, twoTracks, 1, 85*time.Second)
			p.at.advance(5 * time.Second)
			p.report(SessionReport{PositionMS: 90000, Index: 1})
			p.report(SessionReport{Playing: true, ItemPids: episode})
		}, []string{}},
		{"repeating at its end", func(p *phone) {
			p.play(albumBlue, twoTracks, 1, 85*time.Second)
			p.at.advance(5 * time.Second)
			p.report(SessionReport{PositionMS: 90000, Index: 1, Repeat: "all"})
			p.report(SessionReport{Playing: true, ItemPids: episode})
		}, []string{"Blue"}},
		{"the same album with a track added", func(p *phone) {
			p.play(albumBlue, twoTracks, 0, 40*time.Second)
			p.report(SessionReport{Playing: true, PositionMS: 40000, ItemPids: three, Source: albumBlue})
		}, []string{}},
		{"a queue by hand, edited", func(p *phone) {
			p.play(nil, twoTracks, 0, 40*time.Second)
			p.report(SessionReport{Playing: true, PositionMS: 40000, ItemPids: []string{"tr-two", "tr-three"}})
		}, []string{}},
		{"a mix with no name that drew more", func(p *phone) {
			p.play(&QueueSource{Kind: "mix"}, twoTracks, 0, 40*time.Second)
			p.report(SessionReport{Playing: true, PositionMS: 40000, ItemPids: three, Source: &QueueSource{Kind: "mix"}})
		}, []string{}},
		{"a mix with no name for another", func(p *phone) {
			p.play(&QueueSource{Kind: "mix"}, twoTracks, 0, 40*time.Second)
			p.report(SessionReport{Playing: true, ItemPids: []string{"tr-three", "bk-one"}, Source: &QueueSource{Kind: "mix"}})
		}, []string{"mix"}},
		{"a tapped track with a mix after it", func(p *phone) {
			tapped := &QueueSource{Kind: "single", Label: "One", PID: "tr-one"}
			p.play(tapped, []string{"tr-one"}, 0, 10*time.Second)
			p.report(SessionReport{Playing: true, PositionMS: 10000, ItemPids: three, Source: tapped})
			for at := 15; at <= 60; at += 5 {
				p.at.advance(5 * time.Second)
				p.report(SessionReport{Playing: true, PositionMS: int64(at) * 1000})
			}
			p.report(SessionReport{Playing: true, ItemPids: episode, Source: albumRed})
		}, []string{}},
		{"an album that ran into a mix", func(p *phone) {
			p.play(albumBlue, twoTracks, 1, 40*time.Second)
			p.report(SessionReport{Playing: true, PositionMS: 40000, Index: 1, ItemPids: three, Source: albumBlue})
			p.report(SessionReport{Playing: true, Index: 2, ItemPids: three, Source: &QueueSource{Kind: "mix"}})
		}, []string{}},
		{"an album whose mix landed late", func(p *phone) {
			p.play(albumBlue, twoTracks, 1, 40*time.Second)
			p.report(SessionReport{Playing: true, Index: 2, ItemPids: three, Source: &QueueSource{Kind: "mix"}})
		}, []string{}},
		{"the mix an album ran into, heard from the album on", func(p *phone) {
			p.play(albumBlue, twoTracks, 0, 25*time.Second)
			p.report(SessionReport{Playing: true, Index: 2, ItemPids: three, Source: &QueueSource{Kind: "mix"}})
			p.at.advance(5 * time.Second)
			p.report(SessionReport{Playing: true, PositionMS: 5000, Index: 2})
			p.report(SessionReport{Playing: true, ItemPids: episode, Source: albumRed})
		}, []string{"mix"}},
		{"heard again from nothing after each", func(p *phone) {
			p.play(albumBlue, twoTracks, 0, 30*time.Second)
			p.play(albumRed, []string{"tr-two", "tr-one"}, 0, 10*time.Second)
			p.report(SessionReport{Playing: true, ItemPids: episode})
		}, []string{"Blue"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := newPhone(t)
			c.do(p)
			live := p.live()
			got := p.wantHistory(c.want...)
			for _, e := range got {
				if e.ID == live {
					t.Errorf("the kept queue took the live session's id %s", live)
				}
			}
		})
	}
}

// The kept queue stands where it was heard to, carried on to the moment it
// was left, and the queue that took its place keeps its own session.
func TestAReplacedQueueStandsWhereItWasLeft(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	p.play(albumBlue, twoTracks, 1, 40*time.Second)
	before := p.live()
	p.at.advance(3 * time.Second)
	p.report(SessionReport{Playing: true, ItemPids: []string{"tr-three"}})
	if after := p.live(); after != before {
		t.Errorf("the live session became %s, want %s", after, before)
	}
	got := p.wantHistory("Blue")[0]
	if got.Index != 1 || got.PositionMS != 43000 || len(got.Entries) != 2 {
		t.Errorf("kept %d entries at %d/%d, want 2 at 1/43000", len(got.Entries), got.Index, got.PositionMS)
	}
}

// An album carried on from where it stopped and heard into the mix behind
// it is over, so the place it was carried on from goes too.
func TestAnAlbumThatRanIntoAMixLeavesNoOlderPlace(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	p.play(albumBlue, twoTracks, 0, 10*time.Second)
	p.end()
	p.wantHistory("Blue")
	three := []string{"tr-one", "tr-two", "tr-three"}
	p.play(albumBlue, twoTracks, 1, 10*time.Second)
	p.report(SessionReport{Playing: true, Index: 2, ItemPids: three, Source: &QueueSource{Kind: "mix"}})
	p.wantHistory()
	p.end()
	if got := p.wantHistory("mix"); got[0].Index != 2 || len(got[0].Entries) != 3 {
		t.Errorf("the mix stopped on %d of %d, want the third of three", got[0].Index, len(got[0].Entries))
	}
}

// Closed on, a tapped track with a mix behind it is still that track.
func TestATappedTrackClosedOnStaysThatTrack(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	tapped := &QueueSource{Kind: "search", Label: "One", PID: "tr-one"}
	p.play(tapped, []string{"tr-one"}, 0, 10*time.Second)
	p.report(SessionReport{Playing: true, PositionMS: 10000, ItemPids: []string{"tr-one", "tr-two", "tr-three"}, Source: tapped})
	p.end()
	if got := p.wantHistory("One"); *got[0].Source != *tapped || got[0].Index != 0 || len(got[0].Entries) != 3 {
		t.Errorf("kept %+v at %d of %d, want the tapped track, first of three", got[0].Source, got[0].Index, len(got[0].Entries))
	}
}

// Another device reading the history on the invalidation must find the
// ended row there.
func TestAnEndedRowIsAnnouncedOnceWritten(t *testing.T) {
	t.Parallel()
	var p *phone
	var mu sync.Mutex
	seen := 0
	p = newPhone(t, func(c *Config) {
		store := c.Store
		c.InvalidatePlayer = func() {
			// Held over the read: the disconnect and the teardown announce
			// at once, and the older read must not be recorded last.
			mu.Lock()
			defer mu.Unlock()
			rows, err := store.EndedPlaybackSessions(context.Background(), "us-alice", nil, sessionKeepPerKind)
			if err != nil {
				t.Error(err)
			}
			seen = len(rows)
		}
	})
	p.play(albumBlue, twoTracks, 0, 5*time.Second)
	p.svc.OnDisconnect(context.Background(), p.link)
	waitDrained(t, p.svc.cfg.Group)
	mu.Lock()
	defer mu.Unlock()
	if seen != 1 {
		t.Errorf("the last announcement found %d ended rows, want one", seen)
	}
}

// A checkpoint waiting for the database as the phone disconnects does not
// land over the row that says the queue ended. The pool picks among those
// waiting at random, so one round proves little.
func TestACheckpointInHandDoesNotReviveAnEndedRow(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	writer := p.svc.cfg.Store.Writer()
	for round := range 12 {
		p.connect("se-phone")
		p.play(albumBlue, twoTracks, 0, 5*time.Second)
		busy, err := writer.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		waits := writer.Stats().WaitCount
		checkpointed := make(chan struct{})
		go func() {
			defer close(checkpointed)
			p.svc.checkpointPlaying(context.Background())
		}()
		waitFor(t, func() bool { return writer.Stats().WaitCount == waits+1 })
		p.svc.OnDisconnect(context.Background(), p.link)
		// Long enough for the teardown to reach the pool, were it not held
		// back until the checkpoint is written.
		for end := time.Now().Add(20 * time.Millisecond); time.Now().Before(end) && writer.Stats().WaitCount == waits+1; {
			time.Sleep(time.Millisecond)
		}
		if err := busy.Rollback(); err != nil {
			t.Fatal(err)
		}
		<-checkpointed
		waitDrained(t, p.svc.cfg.Group)
		if got := names(p.history()); !slices.Equal(got, []string{"Blue"}) {
			t.Fatalf("round %d: stopped queues = %v, want the album just left", round, got)
		}
		p.at.advance(reportGrace + time.Second)
	}
}
