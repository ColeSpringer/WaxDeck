package connect

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// tab is one connection of a signed-in browser or phone: several share a
// device session, and so an endpoint.
type tab struct {
	t    *testing.T
	svc  *Service
	link *ClientLink

	mu    sync.Mutex
	verbs []string
	told  []wireSession
}

func openTab(p *phone, deviceSession string) *tab {
	p.t.Helper()
	tb := &tab{t: p.t, svc: p.svc}
	tb.link = NewClientLink("us-alice", "Alice", deviceSession, "Browser", func(v any) bool {
		tb.mu.Lock()
		defer tb.mu.Unlock()
		switch f := v.(type) {
		case wireEndpointCommand:
			tb.verbs = append(tb.verbs, f.Verb)
			p.svc.HandleCommandResult(f.ID, true, "", "")
		case wireSessionFrame:
			tb.told = append(tb.told, f.Session)
		}
		return true
	})
	p.svc.HandleRegister(tb.link, "Browser", true, true)
	return tb
}

// report sends one, and takes in what it is answered with as the socket
// does.
func (tb *tab) report(rep SessionReport) {
	tb.t.Helper()
	if snap, answer := tb.svc.HandleSessionReport(context.Background(), tb.link, rep); answer {
		tb.link.Send(WireSessionFrame(*snap, "us-alice", true))
	}
}

func (tb *tab) close() {
	tb.t.Helper()
	tb.svc.OnDisconnect(context.Background(), tb.link)
	waitDrained(tb.t, tb.svc.cfg.Group)
}

// heard is what the server said to this connection since last asked: the
// session frames, and the verbs routed to it.
func (tb *tab) heard() (told []wireSession, verbs []string) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	told, verbs = tb.told, tb.verbs
	tb.told, tb.verbs = nil, nil
	return told, verbs
}

// wantTold fails unless the connection was sent one session frame: that
// id, ended or not.
func (tb *tab) wantTold(what, id string, ended bool) {
	tb.t.Helper()
	told, _ := tb.heard()
	if len(told) != 1 || told[0].ID != id || told[0].Ended != ended {
		tb.t.Fatalf("%s was told %+v, want one frame of %s, ended %v", what, told, id, ended)
	}
}

func (p *phone) command(verb string) {
	p.t.Helper()
	remote := NewClientLink("us-alice", "Alice", "se-laptop", "Laptop", func(any) bool { return true })
	if _, err := p.svc.HandleCommand(context.Background(), remote, p.live(), verb, CommandArgs{}); err != nil {
		p.t.Fatalf("%s: %v", verb, err)
	}
}

func (p *phone) online(endpointID string) bool {
	_, ok := p.svc.reg.Lookup("us-alice", endpointID)
	return ok
}

const browser = "se-browser"

func TestAnIdleTabTakesNothingFromTheOneThatPlays(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	playing := openTab(p, browser)
	playing.report(SessionReport{Playing: true, ItemPids: twoTracks, Source: albumBlue})
	id := p.live()
	playing.heard()

	idle := openTab(p, browser)
	p.command("pause")
	if _, verbs := playing.heard(); len(verbs) != 1 {
		t.Errorf("the tab that plays heard %v, want the pause", verbs)
	}
	if _, verbs := idle.heard(); len(verbs) != 0 {
		t.Errorf("the idle tab heard %v", verbs)
	}

	idle.close()
	p.at.advance(4 * time.Second)
	if !p.online(clientEndpointID(browser)) {
		t.Error("the endpoint went with the idle tab")
	}
	playing.report(SessionReport{Playing: true, PositionMS: 5000, Index: 1})
	if got := p.live(); got != id {
		t.Errorf("session = %s, want %s still", got, id)
	}
	playing.close()
	if got := p.wantHistory("Blue"); got[0].Index != 1 || got[0].PositionMS != 5000 {
		t.Errorf("stopped at %d in track %d, want where the tab that played stood", got[0].PositionMS, got[0].Index)
	}
}

func TestTheTabLeftKeepsTheEndpoint(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	playing := openTab(p, browser)
	playing.report(SessionReport{Playing: true, ItemPids: twoTracks, Source: albumBlue})
	idle := openTab(p, browser)

	playing.close()
	if got := p.svc.Sessions("us-alice"); len(got) != 0 {
		t.Fatalf("%d sessions outlive the tab that played", len(got))
	}
	if !p.online(clientEndpointID(browser)) {
		t.Fatal("the endpoint went with one of its two tabs")
	}
	_, err := p.svc.CreateSession(context.Background(), "us-alice", "Alice", SessionRequest{
		EndpointID: clientEndpointID(browser), PIDs: twoTracks,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, verbs := idle.heard(); len(verbs) != 1 || verbs[0] != "load" {
		t.Errorf("the tab left heard %v, want the load", verbs)
	}
}

// A tab paused while another had its turn is told its session is over, so
// it brings its queue along when it is played again.
func TestAPausedTabPlaysAgainAfterAnother(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	first := openTab(p, browser)
	second := openTab(p, browser)
	first.report(SessionReport{PositionMS: 60000, ItemPids: twoTracks, Source: albumBlue})
	id := p.live()
	first.wantTold("the first tab", id, false)

	second.report(SessionReport{Playing: true, ItemPids: twoTracks, Source: albumRed})
	second.wantTold("the second tab", id, false)
	first.wantTold("the first tab", id, true)

	// One that crossed that answer says nothing of the other's queue.
	first.report(SessionReport{Playing: true, PositionMS: 61000, Index: 1})
	first.wantTold("the first tab", id, true)
	if got, err := p.svc.Session("us-alice", id); err != nil || got.Index != 0 || got.PositionMS != 0 {
		t.Fatalf("session = %+v (%v), want the second tab's untouched", got, err)
	}

	first.report(SessionReport{Playing: true, PositionMS: 62000, ItemPids: twoTracks, Source: albumBlue})
	first.wantTold("the first tab", id, false)
	second.wantTold("the second tab", id, true)
	p.command("pause")
	if _, verbs := first.heard(); len(verbs) != 1 {
		t.Errorf("the tab that plays heard %v, want the pause", verbs)
	}

	// The one that plays closes and the other is played within seconds:
	// nothing of the closed one can still be on its way.
	first.close()
	second.report(SessionReport{Playing: true, PositionMS: 9000, ItemPids: twoTracks, Source: albumRed})
	second.wantTold("the second tab", p.live(), false)
}

// A phone that moves from Wi-Fi to mobile data is back within seconds,
// while the server holds the old socket until it misses a ping.
func TestANewConnectionKeepsItsSessionWhenTheOldSocketGoes(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	old := openTab(p, browser)
	old.report(SessionReport{Playing: true, PositionMS: 10000, ItemPids: twoTracks, Source: albumBlue})
	id := p.live()

	p.at.advance(8 * time.Second)
	now := openTab(p, browser)
	now.report(SessionReport{Playing: true, PositionMS: 18000, ItemPids: twoTracks, Source: albumBlue})
	now.wantTold("the new connection", id, false)
	old.heard()

	p.at.advance(4 * time.Second)
	old.close()
	now.report(SessionReport{Playing: true, PositionMS: 22000})
	if got, err := p.svc.Session("us-alice", id); err != nil || !got.Playing || got.PositionMS != 22000 {
		t.Fatalf("session = %+v (%v), want it played on at 22 s", got, err)
	}
	p.command("pause")
	if _, verbs := now.heard(); len(verbs) != 1 {
		t.Errorf("the connection that plays heard %v, want the pause", verbs)
	}
}

// A drop that is noticed at once: the client is back inside the time a
// stale report is refused, and its own first report is not one.
func TestAPausedClientBackAtOnceIsHeard(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	old := openTab(p, browser)
	old.report(SessionReport{PositionMS: 10000, ItemPids: twoTracks, Source: albumBlue})
	old.close()
	p.at.advance(time.Second)
	now := openTab(p, browser)
	now.report(SessionReport{PositionMS: 10000, ItemPids: twoTracks, Source: albumBlue})
	now.wantTold("the client", p.live(), false)
}

func TestAReportWithNoSessionAndNoQueueAsksForOne(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	only := openTab(p, browser)
	only.report(SessionReport{Playing: true, PositionMS: 1000})
	if told, _ := only.heard(); len(told) != 1 || !told[0].Ended || told[0].ID == "" {
		t.Fatalf("told %+v, want one ended frame", told)
	}

	only.report(SessionReport{Playing: true, ItemPids: twoTracks, Source: albumBlue})
	id := p.live()
	only.heard()
	p.end()
	only.heard()
	only.report(SessionReport{Playing: true, PositionMS: 9000})
	only.wantTold("the client", id, true)
	only.report(SessionReport{Playing: true, PositionMS: 14000, ItemPids: twoTracks, Source: albumBlue})
	only.wantTold("the client", p.live(), false)
}

// The queue goes to a speaker and comes back to the tab it left, not to
// one opened before it that plays nothing.
func TestAQueueComesBackToTheTabItLeft(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	playing := openTab(p, browser)
	playing.report(SessionReport{Playing: true, ItemPids: twoTracks, Source: albumBlue})
	idle := openTab(p, browser)
	tablet := openTab(p, "se-tablet")

	id, ctx := p.live(), context.Background()
	if _, err := p.svc.Transfer(ctx, "us-alice", id, clientEndpointID("se-tablet")); err != nil {
		t.Fatal(err)
	}
	if _, verbs := playing.heard(); len(verbs) != 1 || verbs[0] != "stop" {
		t.Fatalf("the tab it left heard %v, want the stop", verbs)
	}
	// Reports it sent before the stop reached it open no session here.
	playing.report(SessionReport{Playing: true, PositionMS: 5000})
	playing.wantTold("the tab it left", id, true)
	playing.report(SessionReport{Playing: true, PositionMS: 5000, ItemPids: twoTracks, Source: albumBlue})
	playing.wantTold("the tab it left", id, true)
	p.live()

	tablet.report(SessionReport{Playing: true, PositionMS: 9000})
	if _, err := p.svc.Transfer(ctx, "us-alice", id, clientEndpointID(browser)); err != nil {
		t.Fatal(err)
	}
	if _, verbs := playing.heard(); len(verbs) != 1 || verbs[0] != "load" {
		t.Errorf("the tab it left heard %v, want the load", verbs)
	}
	if _, verbs := idle.heard(); len(verbs) != 0 {
		t.Errorf("the idle tab heard %v", verbs)
	}
}

// A device that opens another connection has its others asked whether they
// are still there. Nobody else's are, and neither is one registering again.
func TestAnotherConnectionHasTheOthersAsked(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	asked := map[string]int{}
	open := func(name, deviceSession string) *ClientLink {
		link := NewClientLink("us-alice", "Alice", deviceSession, name, func(any) bool { return true })
		link.OnProbe(func() { asked[name]++ })
		p.svc.HandleRegister(link, name, true, true)
		return link
	}
	open("laptop", "se-laptop")
	first := open("first tab", "se-browser")
	p.svc.HandleRegister(first, "first tab", true, true)
	if len(asked) != 0 {
		t.Fatalf("asked %v, want nobody yet", asked)
	}
	open("second tab", "se-browser")
	if len(asked) != 1 || asked["first tab"] != 1 {
		t.Errorf("asked %v, want the first tab once", asked)
	}
}

// A cleared queue is over where it stood, as if its connection had closed:
// there to come back to on that device too, and playing on none.
func TestAClearedQueueEndsItsSession(t *testing.T) {
	t.Parallel()
	var told atomic.Int32
	p := newPhone(t, func(c *Config) { c.InvalidatePlayer = func() { told.Add(1) } })
	playing, idle := openTab(p, browser), openTab(p, browser)
	playing.report(SessionReport{Playing: true, ItemPids: twoTracks, Source: albumBlue})
	id := p.live()
	cleared := SessionReport{PositionMS: 9000, Index: 1, ItemPids: []string{}}

	idle.report(cleared)
	if got := p.live(); got != id {
		t.Fatalf("session = %s, want %s still: the other tab's queue is not this one's to clear", got, id)
	}
	playing.heard()
	p.at.advance(5 * time.Second)
	before := told.Load()
	playing.report(cleared)
	if got := p.svc.Sessions("us-alice"); len(got) != 0 {
		t.Fatalf("sessions after the clear = %+v, want none", got)
	}
	if told.Load() == before {
		t.Error("nobody was told the player changed")
	}
	if got := p.wantHistoryOn(browser, "Blue")[0]; got.Index != 1 || got.PositionMS != 9000 {
		t.Errorf("stopped at %d in track %d, want where the clear left it", got.PositionMS, got.Index)
	}

	// Again, with no session to end; and what is played next is heard.
	playing.report(cleared)
	if frames, _ := playing.heard(); len(frames) != 0 {
		t.Errorf("the tab was told %+v, want nothing", frames)
	}
	playing.report(SessionReport{Playing: true, ItemPids: twoTracks, Source: albumRed})
	playing.wantTold("the tab", p.live(), false)
}
