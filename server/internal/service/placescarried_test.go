package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/fixtures"
)

// heldStates is what uc's server delta since a cursor says of its play
// state, by api pid: what a second device of the account follows.
func heldStates(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, since string) map[string]PlayState {
	t.Helper()
	out := map[string]PlayState{}
	for {
		delta, err := svc.SyncServerDelta(ctx, uc, since, 500)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range delta.Events {
			if e.Kind == eventPlayState && e.PlayState != nil {
				out[e.PID] = *e.PlayState
			}
		}
		since = delta.NextSince
		if !delta.More {
			return out
		}
	}
}

// heldPlaces is heldStates reduced to the place each says.
func heldPlaces(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, since string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for pid, st := range heldStates(t, ctx, svc, uc, since) {
		out[pid] = st.PositionMS
	}
	return out
}

// A book merge carries each holder's place onto the book it makes, and
// the holder's other devices are told it is there.
func TestABookMergeTellsEachHolderWhereItCarriedTheirPlace(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, book, _, _ := bookToolFixture(t, false)
	if _, err := svc.Playback.Checkpoint(ctx, uc, apiPID(PrefixBook, book), 4200, nil); err != nil {
		t.Fatal(err)
	}
	since, err := svc.MintServerCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	task, err := svc.Tools.StartBookMerge(ctx, uc, apiPID(PrefixBook, book), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := attempt(t, ctx, svc, 1); err != nil {
		t.Fatal(err)
	}
	done := toolTask(t, ctx, svc, task.ID)
	if done.State != taskStateDone || len(done.ResultPIDs) != 1 {
		t.Fatalf("task = %s (error %q), results %v; want it done with the merged book", done.State, done.Error, done.ResultPIDs)
	}
	if got, ok := heldPlaces(t, ctx, svc, uc, since)[done.ResultPIDs[0]]; !ok || got != 4200 {
		t.Fatalf("the holder's delta says %d of the merged book (sent %v), want 4200", got, ok)
	}
}

// A CUE split carries each holder's place in a carved track onto the
// piece it becomes, and the holder's other devices are told it is there.
func TestACueSplitTellsEachHolderWhereItCarriedTheirPlace(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, one, _, _ := cueSplitFixture(t)
	if _, err := svc.Playback.Checkpoint(ctx, uc, one, 1500, nil); err != nil {
		t.Fatal(err)
	}
	since, err := svc.MintServerCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	task, err := svc.Tools.StartCueSplit(ctx, uc, one, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := attempt(t, ctx, svc, 1); err != nil {
		t.Fatal(err)
	}
	done := toolTask(t, ctx, svc, task.ID)
	if done.State != taskStateDone || len(done.ResultPIDs) != 2 {
		t.Fatalf("task = %s (error %q), results %v; want it done with two tracks", done.State, done.Error, done.ResultPIDs)
	}
	if got, ok := heldPlaces(t, ctx, svc, uc, since)[done.ResultPIDs[0]]; !ok || got != 1500 {
		t.Fatalf("the holder's delta says %d of the first piece (sent %v), want 1500", got, ok)
	}
}

// A part that lands in a book's folder after listening started, before
// the listener's place, moves that place on by its length in the catalog,
// and the listener's other devices are told where it went.
func TestAPartLandingMidBookTellsEachHolderWhereTheirPlaceMoved(t *testing.T) {
	t.Parallel()
	var root string
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) { root = c.Roots[0].Path })
	dir := filepath.Join(root, "Tess Tool", "Tool Book")
	toolBook(t, dir, 1)
	toolBook(t, dir, 3)
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	book, parts := theToolBook(t, svc)
	if parts != 2 {
		t.Fatalf("parts = %d, want the two as one book", parts)
	}
	api := apiPID(PrefixBook, book)
	// A second into the third part, which follows the 3s first.
	if _, err := svc.Playback.Checkpoint(ctx, uc, api, 4000, nil); err != nil {
		t.Fatal(err)
	}
	since, err := svc.MintServerCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	toolBook(t, dir, 2)
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, parts := theToolBook(t, svc); parts != 3 {
		t.Fatalf("parts = %d, want the late part in the book", parts)
	}
	st, err := svc.lib.Playback().State(ctx, model.PID(uc.CatalogPID), book)
	if err != nil {
		t.Fatal(err)
	}
	if st.PositionMS != 8000 {
		t.Fatalf("the catalog holds the place at %d, want 8000: the 4s part landed before it", st.PositionMS)
	}
	waitFor(t, func() bool {
		return heldPlaces(t, ctx, svc, uc, since)[api] == 8000
	}, "the holder's delta telling the moved place")
}

// A book's last part arriving after a listener finished it clears the
// finish in the catalog, and the listener's other devices are told the
// book is no longer finished.
func TestAPartLandingAfterTheFinishTellsTheListenerItIsUnfinished(t *testing.T) {
	t.Parallel()
	var root string
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) { root = c.Roots[0].Path })
	dir := filepath.Join(root, "Tess Tool", "Tool Book")
	toolBook(t, dir, 1)
	toolBook(t, dir, 2)
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	book, parts := theToolBook(t, svc)
	if parts != 2 {
		t.Fatalf("parts = %d, want the two as one book", parts)
	}
	api := apiPID(PrefixBook, book)
	done, err := svc.Playback.SetPlayed(ctx, uc, api, true, true, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !done.Finished {
		t.Fatalf("the listener's state after finishing = %+v, want it finished", done)
	}
	since, err := svc.MintServerCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	toolBook(t, dir, 3)
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, parts := theToolBook(t, svc); parts != 3 {
		t.Fatalf("parts = %d, want the late part in the book", parts)
	}
	st, err := svc.lib.Playback().State(ctx, model.PID(uc.CatalogPID), book)
	if err != nil {
		t.Fatal(err)
	}
	if st.Finished {
		t.Fatal("the catalog still holds the book finished after a part landed at its end")
	}
	waitFor(t, func() bool {
		got, ok := heldStates(t, ctx, svc, uc, since)[api]
		return ok && !got.Finished
	}, "the holder's delta telling the book is no longer finished")
}

// A whole file given a cue sheet and rescanned moves each listener's place
// onto the rip track that holds it, the opener (which keeps the whole's
// pid) and a later track alike, and each listener's other devices are told
// the place each track holds. A listener who finished the whole is told
// every rip track finished, the opener included.
func TestACueSheetAddedLaterTellsEachHolderTheirPlaceOnEveryTrack(t *testing.T) {
	t.Parallel()
	var root string
	ctx, svc, uc := openEnrichFixture(t, func(c *Config) { root = c.Roots[0].Path })
	ripDir := filepath.Join(root, "Rip Artist", "Rip Album")
	if _, err := fixtures.Generate(ripDir, fixtures.Spec{
		Name: "Rip Album", Codec: fixtures.CodecFLAC, Duration: 6 * time.Second, SampleRate: 44100,
		Tags: map[string]string{"ALBUM": "Rip Album", "ARTIST": "Rip Artist", "ALBUMARTIST": "Rip Artist"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	wholes := tracksTitled(t, ctx, svc, "Rip Album", false)
	if len(wholes) != 1 {
		t.Fatalf("whole tracks titled Rip Album = %v, want one", wholes)
	}
	acct, err := svc.Identity.CreateAccount(ctx, AccountCreate{
		Username: "bea", Password: "correct-horse", Roles: []string{"admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	bea, err := svc.Grants.UserCtxFor(ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	acct, err = svc.Identity.CreateAccount(ctx, AccountCreate{
		Username: "cal", Password: "correct-horse", Roles: []string{"admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cal, err := svc.Grants.UserCtxFor(ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	// One listener is in the first half of the file and the other in the
	// second, so each of the two tracks the sheet cuts holds a place.
	whole := apiPID(PrefixTrack, wholes[0])
	for _, l := range []struct {
		uc *UserCtx
		at int64
	}{{uc, 1500}, {bea, 4000}} {
		if _, err := svc.Playback.Checkpoint(ctx, l.uc, whole, l.at, nil); err != nil {
			t.Fatal(err)
		}
	}
	// A third finished the whole before the sheet came.
	if _, err := svc.Playback.SetPlayed(ctx, cal, whole, true, true, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	since, err := svc.MintServerCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sheet := "PERFORMER \"Rip Artist\"\nTITLE \"Rip Album\"\nFILE \"Rip Album.flac\" WAVE\n" +
		"  TRACK 01 AUDIO\n    TITLE \"Rip One\"\n    INDEX 01 00:00:00\n" +
		"  TRACK 02 AUDIO\n    TITLE \"Rip Two\"\n    INDEX 01 00:03:00\n"
	if err := os.WriteFile(filepath.Join(ripDir, "Rip Album.cue"), []byte(sheet), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	one := tracksTitled(t, ctx, svc, "Rip One", true)
	two := tracksTitled(t, ctx, svc, "Rip Two", true)
	if len(one) != 1 || len(two) != 1 {
		t.Fatalf("rip tracks = %v and %v, want one each", one, two)
	}
	if left := tracksTitled(t, ctx, svc, "Rip Album", false); len(left) != 0 {
		t.Fatalf("whole tracks left after the conversion = %v, want none", left)
	}
	for _, c := range []struct {
		who   string
		uc    *UserCtx
		track model.PID
		want  int64
	}{
		{"the first listener", uc, one[0], 1500},
		{"the second listener", bea, two[0], 1000},
	} {
		// The catalog holds the place first, so the delta is held to the
		// server's own word and not to a number the test chose.
		st, err := svc.lib.Playback().State(ctx, model.PID(c.uc.CatalogPID), c.track)
		if err != nil {
			t.Fatal(err)
		}
		if st.PositionMS != c.want {
			t.Fatalf("the catalog holds %s at %d on %s, want %d", c.who, st.PositionMS, c.track, c.want)
		}
		api := apiPID(PrefixTrack, c.track)
		waitFor(t, func() bool {
			got, ok := heldStates(t, ctx, svc, c.uc, since)[api]
			return ok && got.PositionMS == c.want
		}, c.who+"'s delta telling the place on their rip track")
	}
	for _, track := range []model.PID{one[0], two[0]} {
		st, err := svc.lib.Playback().State(ctx, model.PID(cal.CatalogPID), track)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Finished {
			t.Fatalf("the catalog holds the finisher's %s unfinished", track)
		}
		api := apiPID(PrefixTrack, track)
		waitFor(t, func() bool {
			got, ok := heldStates(t, ctx, svc, cal, since)[api]
			return ok && got.Finished
		}, "the finisher's delta telling "+api+" finished")
	}
}

// A listener's own checkpoint is told once, by the call that made it:
// the feed passes over the row it logs, and another holder of the same
// book hears nothing of it.
func TestAListenersOwnCheckpointIsToldOnce(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, book, _, _ := bookToolFixture(t, false)
	acct, err := svc.Identity.CreateAccount(ctx, AccountCreate{
		Username: "bea", Password: "correct-horse", Roles: []string{"admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	bea, err := svc.Grants.UserCtxFor(ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Playback.Checkpoint(ctx, bea, apiPID(PrefixBook, book), 1000, nil); err != nil {
		t.Fatal(err)
	}
	feedCaughtUp(t, ctx, svc)
	svc.followPlayState(ctx)
	since, _, err := svc.db.LatestEvent(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Playback.Checkpoint(ctx, uc, apiPID(PrefixBook, book), 500, nil); err != nil {
		t.Fatal(err)
	}
	feedCaughtUp(t, ctx, svc)
	svc.followPlayState(ctx)
	for _, who := range []struct {
		name string
		uc   *UserCtx
		want int
	}{{"the listener", uc, 1}, {"the other holder", bea, 0}} {
		events, _, err := svc.db.EventsSince(ctx, who.uc.ID, since, 100)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range events {
			if e.Kind == eventPlayState && e.ItemPID == string(book) {
				n++
			}
		}
		if n != who.want {
			t.Errorf("%s was told of the checkpoint %d times, want %d", who.name, n, who.want)
		}
	}
}
