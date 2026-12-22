package connect

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

var tappedOne = &QueueSource{Kind: "single", Label: "One", PID: "tr-one"}

// historyOn is the stopped queues as the device signed in under
// deviceSession reads them.
func (p *phone) historyOn(deviceSession string) []EndedSession {
	p.t.Helper()
	got, err := p.svc.SessionHistory(context.Background(), "us-alice", deviceSession)
	if err != nil {
		p.t.Fatal(err)
	}
	return got
}

func (p *phone) wantHistoryOn(deviceSession string, want ...string) []EndedSession {
	p.t.Helper()
	got := p.historyOn(deviceSession)
	if !slices.Equal(names(got), want) {
		p.t.Fatalf("stopped queues on %s = %v, want %v", deviceSession, names(got), want)
	}
	return got
}

// carryOn reports a queue starting at a place and playing on from it.
func (p *phone) carryOn(src *QueueSource, pids []string, index int, from, heard time.Duration) {
	p.t.Helper()
	p.report(SessionReport{Playing: true, Index: index, PositionMS: from.Milliseconds(), ItemPids: pids, Source: src})
	for at := time.Duration(0); at < heard; {
		step := min(5*time.Second, heard-at)
		at += step
		p.at.advance(step)
		p.report(SessionReport{Playing: true, PositionMS: (from + at).Milliseconds(), Index: index})
	}
}

func (p *phone) disconnect() {
	p.t.Helper()
	p.svc.OnDisconnect(context.Background(), p.link)
	waitDrained(p.t, p.svc.cfg.Group)
	p.at.advance(reportGrace + time.Second)
}

// A queue carried on from where it stopped and heard out, or a tapped
// item really listened to, is done with: what replaces it does not bring
// the place it was carried on from back.
func TestAQueueHeardOutLeavesNoOlderPlace(t *testing.T) {
	t.Parallel()
	next := &QueueSource{Kind: "single", PID: "bk-one"}
	for _, c := range []struct {
		name string
		do   func(p *phone)
		want []string
	}{
		{"an album that ran out", func(p *phone) {
			p.play(albumBlue, twoTracks, 0, 40*time.Second)
			p.end()
			p.carryOn(albumBlue, twoTracks, 1, 0, 85*time.Second)
			p.at.advance(5 * time.Second)
			p.report(SessionReport{PositionMS: 90000, Index: 1})
		}, []string{}},
		{"one that ran out within seconds", func(p *phone) {
			p.play(albumBlue, twoTracks, 1, 80*time.Second)
			p.end()
			p.carryOn(albumBlue, twoTracks, 1, 80*time.Second, 5*time.Second)
			p.at.advance(5 * time.Second)
			p.report(SessionReport{PositionMS: 90000, Index: 1})
		}, []string{}},
		{"a tapped song heard on", func(p *phone) {
			p.play(tappedOne, []string{"tr-one", "tr-two"}, 0, 20*time.Second)
			p.end()
			p.carryOn(tappedOne, []string{"tr-one", "tr-two"}, 0, 20*time.Second, 30*time.Second)
		}, []string{}},
		{"an album of one song heard on", func(p *phone) {
			p.play(albumBlue, []string{"tr-one"}, 0, 20*time.Second)
			p.end()
			p.carryOn(albumBlue, []string{"tr-one"}, 0, 20*time.Second, 30*time.Second)
		}, []string{}},
		{"a tapped song put on for a moment", func(p *phone) {
			p.play(tappedOne, []string{"tr-one", "tr-two"}, 0, 20*time.Second)
			p.end()
			p.carryOn(tappedOne, []string{"tr-one", "tr-two"}, 0, 20*time.Second, 10*time.Second)
		}, []string{"One"}},
		{"an album put on for a moment", func(p *phone) {
			p.play(albumBlue, twoTracks, 0, 40*time.Second)
			p.end()
			p.carryOn(albumBlue, twoTracks, 0, 40*time.Second, 10*time.Second)
		}, []string{"Blue"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := newPhone(t)
			c.do(p)
			p.report(SessionReport{Playing: true, ItemPids: []string{"bk-one"}, Source: next})
			p.wantHistory(c.want...)
		})
	}
}

// A page left open on an album it finished does not take away the place
// reached on another device since.
func TestAnAlbumFinishedEarlierKeepsALaterPlace(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	p.play(albumBlue, twoTracks, 1, 85*time.Second)
	p.at.advance(5 * time.Second)
	p.report(SessionReport{PositionMS: 90000, Index: 1})
	laptop := p.link
	p.at.advance(time.Hour)
	p.connect("se-other")
	p.play(albumBlue, twoTracks, 0, 40*time.Second)
	p.disconnect()
	p.at.advance(time.Hour)
	p.link = laptop
	p.report(SessionReport{Playing: true, ItemPids: []string{"bk-one"}, Source: &QueueSource{Kind: "single", PID: "bk-one"}})
	if got := p.wantHistory("Blue"); got[0].Index != 0 || got[0].PositionMS != 40000 {
		t.Errorf("kept %d/%d, want the later place 0/40000", got[0].Index, got[0].PositionMS)
	}
}

// One track deleted from the library, or withheld, leaves the rest of the
// queue its titles and lengths.
func TestAMissingItemIsBareAlone(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	p.play(nil, []string{"tr-one", "tr-deleted", "tr-two", "tr-three"}, 2, 10*time.Second)
	p.end()
	got := p.wantHistory("by hand")[0].Entries
	want := []QueueEntry{
		{PID: "tr-one", Title: "One", DurationMS: 60000},
		{PID: "tr-deleted"},
		{PID: "tr-two", Title: "Two", DurationMS: 90000},
		{PID: "tr-three", Title: "Three", DurationMS: 30000},
	}
	if !slices.Equal(got, want) {
		t.Errorf("entries = %+v, want %+v", got, want)
	}
}

// A phone app paused in the background keeps its connection for hours, and
// what it is paused on is there to carry on everywhere but on the phone.
func TestAQueuePausedOnAnotherDeviceIsListed(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	p.play(albumRed, twoTracks, 0, 10*time.Second)
	p.end()
	p.play(albumBlue, twoTracks, 1, 40*time.Second)
	p.wantHistoryOn("se-laptop", "Red")
	p.at.advance(2 * time.Second)
	p.report(SessionReport{PositionMS: 42000, Index: 1})
	paused := p.at.read()
	p.at.advance(time.Hour)

	got := p.wantHistoryOn("se-laptop", "Blue", "Red")[0]
	if got.Index != 1 || got.PositionMS != 42000 || !got.PositionAt.Equal(paused) || len(got.Entries) != 2 {
		t.Errorf("listed %d entries at %d/%d, %v, want 2 at 1/42000, %v", len(got.Entries), got.Index, got.PositionMS, got.PositionAt, paused)
	}
	if got.ID != p.live() || got.EndpointID != clientEndpointID("se-phone") || got.EndpointName != "Phone" {
		t.Errorf("listed as %s on %s %q, want the phone's session", got.ID, got.EndpointID, got.EndpointName)
	}
	p.wantHistoryOn("se-phone", "Red")
	// A caller with no device of its own has nothing to leave out.
	p.wantHistoryOn("", "Blue", "Red")
	if bob, err := p.svc.SessionHistory(context.Background(), "us-bob", "se-bob"); err != nil || len(bob) != 0 {
		t.Errorf("another account reads %v, %v", names(bob), err)
	}

	p.report(SessionReport{Playing: true, PositionMS: 42000, Index: 1})
	p.wantHistoryOn("se-laptop", "Red")
}

// Each queue is one card at the latest place it was left, whichever device
// that was on, and none while a device plays it.
func TestAQueueOnTwoDevicesIsListedAtTheLatestPlace(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	p.play(albumBlue, twoTracks, 0, 10*time.Second)
	p.report(SessionReport{PositionMS: 10000})
	p.at.advance(time.Minute)
	phone := p.link

	p.connect("se-laptop")
	p.carryOn(albumBlue, twoTracks, 0, 10*time.Second, 30*time.Second)
	p.wantHistoryOn("se-tablet")
	p.report(SessionReport{PositionMS: 40000})
	if got := p.wantHistoryOn("se-tablet", "Blue"); got[0].PositionMS != 40000 {
		t.Errorf("position = %d, want the laptop's", got[0].PositionMS)
	}
	p.wantHistoryOn("se-laptop")
	p.disconnect()
	if got := p.wantHistoryOn("se-laptop", "Blue"); got[0].PositionMS != 40000 {
		t.Errorf("position = %d, want the one the laptop closed on", got[0].PositionMS)
	}
	p.wantHistoryOn("se-phone")

	p.at.advance(time.Minute)
	p.link = phone
	p.report(SessionReport{Playing: true, PositionMS: 50000})
	p.report(SessionReport{PositionMS: 55000})
	if got := p.wantHistoryOn("se-laptop", "Blue"); got[0].PositionMS != 55000 {
		t.Errorf("position = %d, want the phone's", got[0].PositionMS)
	}
}

// The phone still paused on an album heard out on the laptop is behind it,
// for as long as it stays there, its connection dropped and picked up
// included.
func TestAnAlbumHeardOutElsewhereIsOver(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		hear func(p *phone)
		want []string
	}{
		{"to its end", func(p *phone) {
			p.carryOn(albumBlue, twoTracks, 1, 0, 85*time.Second)
			p.at.advance(5 * time.Second)
			p.report(SessionReport{PositionMS: 90000, Index: 1})
			p.report(SessionReport{Playing: true, ItemPids: []string{"bk-one"}, Source: &QueueSource{Kind: "single", PID: "bk-one"}})
		}, []string{}},
		{"into the mix behind it", func(p *phone) {
			p.carryOn(albumBlue, twoTracks, 1, 0, 40*time.Second)
			p.report(SessionReport{Playing: true, Index: 2, ItemPids: []string{"tr-one", "tr-two", "tr-three"}, Source: &QueueSource{Kind: "mix"}})
		}, []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := newPhone(t)
			p.play(albumBlue, twoTracks, 0, 10*time.Second)
			p.report(SessionReport{PositionMS: 10000})
			phone := p.link
			p.at.advance(time.Minute)
			p.connect("se-laptop")
			laptop := p.link
			p.wantHistoryOn("se-laptop", "Blue")
			c.hear(p)
			p.wantHistoryOn("se-laptop", c.want...)

			p.link = phone
			p.disconnect()
			p.wantHistoryOn("se-laptop", c.want...)
			p.connect("se-phone")
			p.report(SessionReport{PositionMS: 10000, ItemPids: twoTracks, Source: albumBlue})
			p.wantHistoryOn("se-laptop", c.want...)
			// Carried on from there after all, it is somewhere to come back to.
			p.report(SessionReport{Playing: true, PositionMS: 10000})
			p.at.advance(5 * time.Second)
			p.report(SessionReport{PositionMS: 15000})
			p.wantHistoryOn("se-laptop", append([]string{"Blue"}, c.want...)...)
			p.link = laptop
		})
	}
}

// A phone that drops off and comes back still paused has not been heard
// since, so it does not pass for the newer place.
func TestAPauseKeepsItsTimeAcrossAReconnect(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	p.play(albumBlue, twoTracks, 0, 10*time.Second)
	p.report(SessionReport{PositionMS: 10000})
	paused := p.at.read()
	p.at.advance(time.Hour)
	p.disconnect()
	if got := p.wantHistoryOn("se-laptop", "Blue"); !got[0].PositionAt.Equal(paused) {
		t.Errorf("dropped, left at %v, want %v", got[0].PositionAt, paused)
	}
	p.connect("se-laptop")
	p.carryOn(albumBlue, twoTracks, 0, 10*time.Second, 30*time.Second)
	p.disconnect()

	for range 2 {
		p.connect("se-phone")
		p.report(SessionReport{PositionMS: 10000, ItemPids: twoTracks, Source: albumBlue})
		if got := p.wantHistoryOn("se-laptop", "Blue"); got[0].PositionMS != 40000 {
			t.Errorf("position = %d, want the laptop's", got[0].PositionMS)
		}
		p.at.advance(time.Hour)
		p.disconnect()
		if got := p.wantHistoryOn("se-laptop", "Blue"); got[0].PositionMS != 40000 {
			t.Errorf("position = %d once the phone went, want the laptop's", got[0].PositionMS)
		}
	}
}

// A speaker reports its place while it is paused too, which is no news of
// when it was left.
func TestAPausedSpeakerIsAsOldAsItsPause(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	ctx := context.Background()
	ep := deviceEndpointID(t, p.svc, "us-alice")
	snap, err := p.svc.CreateSession(ctx, "us-alice", "Alice", SessionRequest{EndpointID: ep, PIDs: twoTracks, Index: 1, PositionMS: 20000, Play: true, Source: albumBlue})
	if err != nil {
		t.Fatal(err)
	}
	p.wantHistoryOn("se-phone")
	if _, err := p.svc.HandleCommand(ctx, p.link, snap.ID, "pause", CommandArgs{}); err != nil {
		t.Fatal(err)
	}
	paused := p.at.read()
	p.svc.checkpointPlaying(ctx)
	p.svc.mu.Lock()
	gen := p.svc.driverGen[snap.ID]
	p.svc.mu.Unlock()
	for range 3 {
		p.at.advance(time.Minute)
		p.svc.onDriverEvent(snap.ID, gen, DriverEvent{Index: 1, PositionMS: 20000})
		p.svc.checkpointPlaying(ctx)
	}
	got := p.wantHistoryOn("se-phone", "Blue")[0]
	if got.Index != 1 || got.PositionMS != 20000 || !got.PositionAt.Equal(paused) || got.EndpointName != "Kitchen speaker" {
		t.Errorf("listed %d/%d at %v on %q, want 1/20000 at %v on the speaker", got.Index, got.PositionMS, got.PositionAt, got.EndpointName, paused)
	}
}

// An open Home follows a pause and a start on another device, and is left
// alone by the reports in between.
func TestAPauseAndAStartAreAnnounced(t *testing.T) {
	t.Parallel()
	var said atomic.Int64
	p := newPhone(t, func(c *Config) { c.InvalidatePlayer = func() { said.Add(1) } })
	p.play(albumBlue, twoTracks, 0, 0)
	for _, c := range []struct {
		name    string
		playing bool
		want    int64
	}{{"still playing", true, 0}, {"paused", false, 1}, {"still paused", false, 0}, {"started", true, 1}} {
		before := said.Load()
		p.at.advance(5 * time.Second)
		p.report(SessionReport{Playing: c.playing, PositionMS: 5000})
		if got := said.Load() - before; got != c.want {
			t.Errorf("%s: announced %d times, want %d", c.name, got, c.want)
		}
	}
}

// A week of shows and books does not push the album before them out, nor a
// week of albums a show.
func TestSpokenQueuesDoNotPushMusicOut(t *testing.T) {
	t.Parallel()
	p := newPhone(t)
	show := func(i int) *QueueSource {
		return &QueueSource{Kind: "show", Label: fmt.Sprint("Show ", i), PID: fmt.Sprint("sh-", i)}
	}
	album := func(i int) *QueueSource {
		return &QueueSource{Kind: "album", Label: fmt.Sprint("Album ", i), PID: fmt.Sprint("al-", i)}
	}
	stop := func(src *QueueSource, pids []string) {
		p.report(SessionReport{PositionMS: 5000, ItemPids: pids, Source: src})
		p.end()
	}
	stop(albumBlue, twoTracks)
	for i := range 6 {
		stop(show(i), []string{"bk-one", "tr-one"})
	}
	want := []string{"Show 5", "Show 4", "Show 3", "Show 2", "Show 1", "Blue"}
	p.wantHistory(want...)
	prune := func() {
		t.Helper()
		if err := p.svc.cfg.Store.PrunePlaybackSessions(context.Background(), sessionKeepPerKind); err != nil {
			t.Fatal(err)
		}
	}
	prune()
	p.wantHistory(want...)
	for i := range 6 {
		stop(album(i), twoTracks)
	}
	want = []string{"Album 5", "Album 4", "Album 3", "Album 2", "Album 1", "Show 5", "Show 4", "Show 3", "Show 2", "Show 1"}
	p.wantHistory(want...)
	prune()
	p.wantHistory(want...)

	// One paused on another device counts among them.
	p.report(SessionReport{PositionMS: 5000, ItemPids: twoTracks, Source: albumRed})
	p.wantHistoryOn("se-laptop", append([]string{"Red"}, slices.Delete(slices.Clone(want), 4, 5)...)...)
}
