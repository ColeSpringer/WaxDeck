package service

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"
	waxtap "github.com/colespringer/waxtap/v3"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/syncsource"
)

// startWith queues the mix's download with a playlist made from it.
func startWith(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, as PlaylistCopyRequest, identify *bool) (task, playlist string) {
	t.Helper()
	dto, err := svc.Playlists.StartPlaylistAcquisition(ctx, uc, mixLink, false, "music", "", "", identify, nil, as)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := dto.Summary["playlistPid"].(string)
	if pid == "" {
		t.Fatalf("the queued task's summary = %v, want it naming the playlist", dto.Summary)
	}
	return dto.ID, pid
}

func membersOf(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, playlist string) []string {
	t.Helper()
	page, err := svc.Playlists.Items(ctx, uc, playlist, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	titles := []string{}
	for _, e := range page.Entries {
		titles = append(titles, e.Item.Title)
	}
	return titles
}

func wantMembers(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, playlist, when string, want ...string) {
	t.Helper()
	if got := membersOf(t, ctx, svc, uc, playlist); !slices.Equal(got, want) {
		t.Errorf("%s the playlist holds %v, want %v", when, got, want)
	}
}

// bindingOf is a playlist's binding as stored, false when it has none.
func bindingOf(t *testing.T, ctx context.Context, svc *Library, playlist string) (wdb.PlaylistSourceRow, bool) {
	t.Helper()
	_, bare, _ := parseAPIPID(playlist)
	row, err := svc.db.PlaylistSourceFor(ctx, string(bare))
	if errors.Is(err, wdb.ErrNotFound) {
		return row, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return row, true
}

func statesOf(t *testing.T, ctx context.Context, svc *Library, playlist string) map[string]string {
	t.Helper()
	_, bare, _ := parseAPIPID(playlist)
	states, err := svc.db.PlaylistSourceEntryStates(ctx, string(bare))
	if err != nil {
		t.Fatal(err)
	}
	return states
}

func woken(svc *Library) bool {
	select {
	case <-svc.Playlists.CopyWakeups():
		return true
	default:
		return false
	}
}

func syncWoken(svc *Library) bool {
	select {
	case <-svc.Playlists.SyncWakeups():
		return true
	default:
		return false
	}
}

// fillWoken fills the copies as the worker does once woken, which what
// happened just before must have done.
func fillWoken(t *testing.T, ctx context.Context, svc *Library) {
	t.Helper()
	if !woken(svc) {
		t.Fatal("nothing woke the worker to fill the copy")
	}
	svc.Playlists.FillDuePlaylistCopies(ctx)
}

// madeNothing checks that a refused or failed request left no playlist, no
// binding, no task and no word of one. The playlists an account starts
// with are its own.
func madeNothing(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) {
	t.Helper()
	for _, name := range ownedBy(t, ctx, svc, uc.CatalogPID) {
		if name != "Most played" {
			t.Errorf("%q was left behind", name)
		}
	}
	var bindings int
	if err := svc.db.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM playlist_source`).Scan(&bindings); err != nil || bindings != 0 {
		t.Errorf("%d bindings left behind (%v)", bindings, err)
	}
	if tasks := queuedTasks(t, ctx, svc, uc); len(tasks) != 0 {
		t.Errorf("%d tasks queued", len(tasks))
	}
	for _, e := range eventsAfter(t, ctx, svc, uc, 0) {
		if e.Kind == eventPlaylist && svc.Playlists.gone(ctx, model.PID(e.ItemPID)) {
			t.Errorf("clients were told of a playlist that is gone: %+v", e)
		}
	}
}

// What cannot make a playlist is refused before anything is made.
func TestAPlaylistFromADownloadIsRefusedBeforeItIsMade(t *testing.T) {
	t.Parallel()
	const (
		channel = "https://tube.example/@channel"
		video   = "https://tube.example/watch?v=one"
	)
	for _, tc := range []struct {
		name   string
		src    func(*mixSource)
		link   string
		media  string
		as     PlaylistCopyRequest
		kind   ErrorKind
		reason string
		says   string
	}{
		{"an audiobook", nil, mixLink, "audiobook", PlaylistCopyRequest{Name: "Mine"}, KindInvalid, "", "music"},
		{"a channel", nil, channel, "music", PlaylistCopyRequest{Name: "Mine"}, KindInvalid, "", "playlist"},
		{"a video", nil, video, "music", PlaylistCopyRequest{Name: "Mine"}, KindInvalid, "", "playlist"},
		{"no name anywhere", func(s *mixSource) { s.title = " " }, mixLink, "music", PlaylistCopyRequest{Name: " "}, KindInvalid, "", "name"},
		{"a name too long", nil, mixLink, "music", PlaylistCopyRequest{Name: strings.Repeat("a", 201)}, KindInvalid, "", "200"},
		{"a sync of too long a list", func(s *mixSource) { s.count = 1001 }, mixLink, "music", PlaylistCopyRequest{Sync: true}, KindInvalid, reasonListTooLong, "1000"},
		{"a sync of a list the bind finds private", func(s *mixSource) {
			s.snapErr = verdict(&waxtap.PlaylistUnavailableError{Kind: waxtap.PlaylistUnavailablePrivate})
		}, mixLink, "music", PlaylistCopyRequest{Sync: true}, KindRefused, reasonPlaylistPrivate, ""},
		{"a link no source reads", nil, "https://tube.example/", "music", PlaylistCopyRequest{Name: "Mine"}, KindRefused, "unsupported-url", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t)
			if tc.src != nil {
				tc.src(src)
			}
			ctx, svc, uc := mixFixture(t, src)
			_, err := svc.Playlists.StartPlaylistAcquisition(ctx, uc, tc.link, false, tc.media, "", "", nil, nil, tc.as)
			if KindOf(err) != tc.kind || RefusalParams(err)["reason"] != tc.reason || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("answered %v (%s, %v), want %s for %q saying %q", err, KindOf(err), RefusalParams(err), tc.kind, tc.reason, tc.says)
			}
			madeNothing(t, ctx, svc, uc)
		})
	}
	t.Run("a sync of a source that cannot be synced", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc := mixFixture(t, &stagingSource{})
		_, err := svc.Playlists.StartPlaylistAcquisition(ctx, uc, mixLink, false, "music", "", "", nil, nil, PlaylistCopyRequest{Name: "Mine", Sync: true})
		if KindOf(err) != KindUnsupported {
			t.Errorf("answered %v (%s), want it unsupported", err, KindOf(err))
		}
		madeNothing(t, ctx, svc, uc)
	})
	t.Run("no upload right", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc := mixFixture(t, newMix(t))
		uc.UploadEnabled = false
		if _, err := svc.Playlists.StartPlaylistAcquisition(ctx, uc, mixLink, false, "music", "", "", nil, nil, PlaylistCopyRequest{}); KindOf(err) != KindForbidden {
			t.Errorf("answered %v (%s), want it forbidden", err, KindOf(err))
		}
		madeNothing(t, ctx, svc, uc)
	})
}

// A failure once the playlist exists takes it back, its binding with it,
// also when it is the client that left.
func TestAPlaylistWhoseDownloadDoesNotStartIsTakenBack(t *testing.T) {
	t.Parallel()
	refuse := func(table string) func(*testing.T, context.Context, *Library, context.CancelFunc) {
		return func(t *testing.T, ctx context.Context, svc *Library, _ context.CancelFunc) {
			if _, err := svc.db.Writer().ExecContext(ctx, `CREATE TRIGGER refuse BEFORE INSERT ON `+table+` BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, fail := range map[string]func(*testing.T, context.Context, *Library, context.CancelFunc){
		"the bind fails":  refuse("playlist_source"),
		"the queue fails": refuse("tool_tasks"),
		"the client leaves": func(_ *testing.T, _ context.Context, svc *Library, leave context.CancelFunc) {
			svc.Playlists.sourceHook = func(point string) {
				if point == "bound" {
					leave()
				}
			}
		},
	} {
		for _, sync := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/copy", true: "/sync"}[sync], func(t *testing.T) {
				t.Parallel()
				ctx, svc, uc := mixFixture(t, newMix(t))
				req, leave := context.WithCancel(ctx)
				defer leave()
				fail(t, ctx, svc, leave)
				if _, err := svc.Playlists.StartPlaylistAcquisition(req, uc, mixLink, false, "music", "", "", nil, nil, PlaylistCopyRequest{Sync: sync}); err == nil {
					t.Error("a download that never started was answered as started")
				}
				madeNothing(t, ctx, svc, uc)
			})
		}
	}
}

// silentLister checks a link at once and never answers a look at its list.
type silentLister struct{ *mixSource }

func (silentLister) PlaylistSnapshot(ctx context.Context, _ string, _ syncsource.SnapshotOptions) (*syncsource.PlaylistSnapshot, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// A source that goes silent once the link is checked is given up on well
// inside the client's wait, with nothing made: a client that stopped waiting
// first would ask again and have the playlist twice.
func TestAPlaylistKeptInSyncIsAnsweredThoughItsSourceGoesSilent(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := mixFixture(t, silentLister{newMix(t, "one")})
	svc.Ingest.acquireProbeBudget = 50 * time.Millisecond
	req, leave := context.WithTimeout(ctx, 5*time.Second)
	defer leave()
	_, err := svc.Playlists.StartPlaylistAcquisition(req, uc, mixLink, false, "music", "", "", nil, nil, PlaylistCopyRequest{Sync: true})
	if req.Err() != nil {
		t.Fatal("the request outlasted the client")
	}
	if KindOf(err) != KindRefused || RefusalParams(err)["reason"] != reasonTimedOut {
		t.Errorf("answered %v (%s, %v), want the source refused for its silence", err, KindOf(err), RefusalParams(err))
	}
	madeNothing(t, ctx, svc, uc)
}

// The playlist takes the name given, else the source's title, cut to what
// a name holds, and is the caller's own, private and empty at first.
func TestAPlaylistFromADownloadIsNamed(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 230)
	for given, tc := range map[string]struct{ title, want string }{
		" My Copy ": {"The Mix", "My Copy"},
		"":          {" The Mix ", "The Mix"},
		"  ":        {long, strings.Repeat("é", 200)},
	} {
		if got, err := copiedPlaylistName(given, tc.title); err != nil || got != tc.want {
			t.Errorf("%q from %q = %q, %v; want %q", given, tc.title, got, err, tc.want)
		}
	}
	ctx, svc, uc := mixFixture(t, newMix(t))
	_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	pl, err := svc.Playlists.ByPID(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Name != "The Mix" || pl.Kind != "static" || pl.Visibility != "private" || !pl.IsOwner || pl.ItemCount == nil || *pl.ItemCount != 0 {
		t.Errorf("the playlist = %+v, want a private, empty one of the caller's named for the source", pl)
	}
}

// A copy's tracks take the source's order whatever order their reviews
// resolve in, each at once as it lands, and the copy ends with the last.
func TestACopyFillsInTheSourcesOrder(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three", "four")
	src.fails["two"] = verdict(waxtap.ErrVideoUnavailable)
	ctx, svc, uc := mixFixture(t, src)
	id, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Name: "Mine"}, nil)
	drainOnce(t, ctx, svc)
	wantLeftOut(t, ctx, svc, id, 0, "two")
	if _, sum := summaryOf(t, ctx, svc, id); sum.PlaylistPID != pid {
		t.Errorf("the finished task names %q, want %s", sum.PlaylistPID, pid)
	}
	fillWoken(t, ctx, svc)
	wantMembers(t, ctx, svc, uc, pid, "before any review")
	for _, step := range []struct {
		land string
		want []string
	}{{"four", []string{"four"}}, {"one", []string{"one", "four"}}} {
		decide(t, ctx, svc, uc, "as-is", step.land)
		fillWoken(t, ctx, svc)
		wantMembers(t, ctx, svc, uc, pid, "with "+step.land+" landed", step.want...)
		if _, bound := bindingOf(t, ctx, svc, pid); !bound {
			t.Fatalf("the copy ended with a review still open")
		}
	}
	decide(t, ctx, svc, uc, "as-is", "three")
	fillWoken(t, ctx, svc)
	wantMembers(t, ctx, svc, uc, pid, "with all landed", "one", "three", "four")
	if _, bound := bindingOf(t, ctx, svc, pid); bound {
		t.Error("the filled copy keeps its binding")
	}
	if states := statesOf(t, ctx, svc, pid); len(states) != 0 {
		t.Errorf("the filled copy keeps %v", states)
	}
}

// Each new track goes in beside its nearest neighbour in the source that
// is a member, whatever order the owner put them in.
func TestPlaceCopied(t *testing.T) {
	t.Parallel()
	entries := []syncedSourceEntry{}
	for _, p := range []string{"a", "b", "", "c", "d"} {
		entries = append(entries, syncedSourceEntry{entryHolding: entryHolding{pid: model.PID(p)}})
	}
	pids := func(s string) []model.PID {
		out := []model.PID{}
		for _, r := range s {
			out = append(out, model.PID(string(r)))
		}
		return out
	}
	for _, tc := range []struct{ members, add, want string }{
		{"", "abcd", "abcd"},
		{"d", "b", "bd"},
		{"b", "acd", "abcd"},
		{"dxa", "c", "dxac"},
		{"cxb", "d", "cdxb"},
		{"xy", "bc", "xybc"},
		{"yd", "ab", "yabd"},
	} {
		if got := placeCopied(pids(tc.members), entries, pids(tc.add)); !slices.Equal(got, pids(tc.want)) {
			t.Errorf("%s into %s = %v, want %s", tc.add, tc.members, got, tc.want)
		}
	}
}

// What the owner adds, moves or removes while a copy fills stays so.
func TestACopyLeavesItsOwnersEditsAlone(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three", "own")
	src.list = []string{"own"}
	ctx, svc, uc := mixFixture(t, src)
	acquireMix(t, ctx, svc, uc, "music", "", nil)
	decide(t, ctx, svc, uc, "as-is", "own")
	own := apiPID(PrefixTrack, itemOf(t, ctx, svc, "own"))

	src.set(func() { src.list = []string{"one", "two", "three"} })
	_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	drainOnce(t, ctx, svc)
	decide(t, ctx, svc, uc, "as-is", "one", "three")
	fillWoken(t, ctx, svc)
	wantMembers(t, ctx, svc, uc, pid, "half filled", "one", "three")
	api := func(id string) string { return apiPID(PrefixTrack, itemOf(t, ctx, svc, id)) }
	if err := svc.Playlists.ReplacePlaylistItems(ctx, uc, pid, []string{api("three"), own}, nil); err != nil {
		t.Fatal(err)
	}
	decide(t, ctx, svc, uc, "as-is", "two")
	fillWoken(t, ctx, svc)
	wantMembers(t, ctx, svc, uc, pid, "with one removed, three moved up and another added", "two", "three", "own")
	if _, bound := bindingOf(t, ctx, svc, pid); bound {
		t.Error("a copy whose every download is decided keeps its binding")
	}
}

// A track the owner removes stays removed for as long as the copy fills.
func TestACopyNeverPutsBackWhatItsOwnerRemoved(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := mixFixture(t, newMix(t, "one", "two", "three"))
	_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	drainOnce(t, ctx, svc)
	decide(t, ctx, svc, uc, "as-is", "one")
	fillWoken(t, ctx, svc)
	if err := svc.Playlists.RemovePlaylistItemAt(ctx, uc, pid, 0, ""); err != nil {
		t.Fatal(err)
	}
	for _, next := range []struct {
		id   string
		want []string
	}{{"two", []string{"two"}}, {"three", []string{"two", "three"}}} {
		decide(t, ctx, svc, uc, "as-is", next.id)
		fillWoken(t, ctx, svc)
		wantMembers(t, ctx, svc, uc, pid, "with "+next.id+" landed", next.want...)
	}
}

// A member put in the trash keeps its place, as in any playlist: restored,
// it is back where it was, while the copy still fills and once it has. A
// sync that only appends keeps it too.
func TestARestoredTrackIsBackInItsPlaylist(t *testing.T) {
	t.Parallel()
	for name, appends := range map[string]bool{"a copy": false, "a sync that appends": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := mixFixture(t, newMix(t, "one", "two", "three"))
			_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: appends}, nil)
			drainOnce(t, ctx, svc)
			if appends {
				if _, err := svc.Playlists.SetPlaylistSource(ctx, uc, pid, PlaylistSourceUpdateDTO{Mode: "append", IntervalHours: 6}); err != nil {
					t.Fatal(err)
				}
			}
			decide(t, ctx, svc, uc, "as-is", "one", "two")
			tick(t, ctx, svc)
			trashed := apiPID(PrefixTrack, itemOf(t, ctx, svc, "one"))
			trash := func() string {
				t.Helper()
				if _, err := svc.Tools.DeleteItems(ctx, uc, []string{trashed}, "trash", false); err != nil {
					t.Fatal(err)
				}
				entries, err := svc.Tools.TrashEntries(ctx, uc, false, 10)
				if err != nil || len(entries) != 1 {
					t.Fatalf("the trash holds %+v (%v)", entries, err)
				}
				return entries[0].ID
			}
			restore := func(id string) {
				t.Helper()
				if err := svc.Tools.RestoreTrashEntry(ctx, uc, id); err != nil {
					t.Fatal(err)
				}
			}
			looked := func() {
				t.Helper()
				_, bare, _ := parseAPIPID(pid)
				if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE playlist_source SET last_attempt_ns = 0 WHERE playlist_pid = ?`, string(bare)); err != nil {
					t.Fatal(err)
				}
				tick(t, ctx, svc)
			}
			id := trash()
			looked()
			wantMembers(t, ctx, svc, uc, pid, "with one in the trash", "two")
			restore(id)
			looked()
			wantMembers(t, ctx, svc, uc, pid, "with it restored", "one", "two")

			id = trash()
			decide(t, ctx, svc, uc, "as-is", "three")
			tick(t, ctx, svc)
			wantMembers(t, ctx, svc, uc, pid, "with one in the trash and the last landed", "two", "three")
			restore(id)
			looked()
			wantMembers(t, ctx, svc, uc, pid, "with it restored again", "one", "two", "three")
		})
	}
}

// A discard leaves its track out, and the last one ends the copy at once.
func TestADiscardEndsACopyShort(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := mixFixture(t, newMix(t, "one", "two"))
	_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	drainOnce(t, ctx, svc)
	decide(t, ctx, svc, uc, "as-is", "two")
	decide(t, ctx, svc, uc, "discard", "one")
	fillWoken(t, ctx, svc)
	wantMembers(t, ctx, svc, uc, pid, "with one discarded", "two")
	if _, bound := bindingOf(t, ctx, svc, pid); bound {
		t.Error("a copy with nothing left to wait for keeps its binding")
	}
}

// A copy reads a discard without spending it: a synced playlist waiting on
// the same video reads it too, and downloads it no more.
func TestACopyLeavesADiscardForASyncToRead(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	ctx, svc, uc := mixFixture(t, src)
	_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	drainOnce(t, ctx, svc)
	synced := bindMix(t, ctx, svc, uc)
	syncMix(t, ctx, svc, uc, synced)
	decide(t, ctx, svc, uc, "discard", "one")
	fillWoken(t, ctx, svc)
	if got := statesOf(t, ctx, svc, pid)["one"]; got != wdb.PlaylistEntryTombstoned {
		t.Errorf("the copy holds the discarded video as %q", got)
	}
	syncMix(t, ctx, svc, uc, synced)
	if got := src.fetched(); got["one"] != 1 {
		t.Errorf("fetched %v, want the discarded video not downloaded again", got)
	}
}

// A copy outlives a quiet spell while its download still runs or waits:
// it ends once that is over and nothing pends.
func TestACopyEndsOnlyOnceItsDownloadIsOver(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	src.fails["two"] = verdict(waxtap.ErrRateLimited)
	ctx, svc, uc := mixFixture(t, src)
	id, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	drainOnce(t, ctx, svc)
	decide(t, ctx, svc, uc, "as-is", "one")
	fillWoken(t, ctx, svc)
	wantMembers(t, ctx, svc, uc, pid, "with the download waiting", "one")
	if _, bound := bindingOf(t, ctx, svc, pid); !bound {
		t.Fatal("the copy ended while its download waits to go on")
	}
	src.set(func() { delete(src.fails, "two") })
	drainTaskAt(t, ctx, svc, time.Now().Add(time.Hour))
	if row := storedTask(t, ctx, svc, id); row.State != taskStateDone {
		t.Fatalf("task = %s (error %q), want it done", row.State, row.Error)
	}
	decide(t, ctx, svc, uc, "as-is", "two")
	fillWoken(t, ctx, svc)
	wantMembers(t, ctx, svc, uc, pid, "at the end", "one", "two")
	if _, bound := bindingOf(t, ctx, svc, pid); bound {
		t.Error("the copy keeps its binding past its end")
	}
}

// A download canceled, or canceled and cleared from the list, still brings
// its copy what it staged, and ends it.
func TestACanceledOrClearedDownloadStillFillsItsCopy(t *testing.T) {
	t.Parallel()
	for name, clear := range map[string]bool{"canceled": false, "canceled and cleared": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two")
			src.fails["two"] = verdict(waxtap.ErrRateLimited)
			ctx, svc, uc := mixFixture(t, src)
			id, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
			drainOnce(t, ctx, svc)
			woken(svc)
			if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, id); err != nil {
				t.Fatal(err)
			}
			if clear {
				if err := svc.Tools.DeleteToolTaskFor(ctx, uc, id); err != nil {
					t.Fatal(err)
				}
			}
			fillWoken(t, ctx, svc)
			if _, bound := bindingOf(t, ctx, svc, pid); !bound {
				t.Fatal("the copy ended with a review still open")
			}
			decide(t, ctx, svc, uc, "as-is", "one")
			fillWoken(t, ctx, svc)
			wantMembers(t, ctx, svc, uc, pid, "after the cancel", "one")
			if _, bound := bindingOf(t, ctx, svc, pid); bound {
				t.Error("the copy keeps its binding")
			}
		})
	}
	t.Run("nothing staged", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc := mixFixture(t, newMix(t))
		id, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
		if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, id); err != nil {
			t.Fatal(err)
		}
		fillWoken(t, ctx, svc)
		if _, bound := bindingOf(t, ctx, svc, pid); bound {
			t.Error("the copy of a download canceled before it ran keeps its binding")
		}
		if _, err := svc.Playlists.ByPID(ctx, uc, pid); err != nil {
			t.Errorf("the playlist went with the cancel: %v", err)
		}
	})
}

// A list held whole makes its copy at the end of the run, and the same
// list twice makes two playlists and downloads nothing twice.
func TestTheSameListTwiceMakesTwoPlaylists(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three")
	ctx, svc, uc := mixFixture(t, src)
	_, first := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	drainOnce(t, ctx, svc)
	decide(t, ctx, svc, uc, "as-is", "one", "three")
	id, second := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	drainOnce(t, ctx, svc)
	wantLeftOut(t, ctx, svc, id, 3)
	fillWoken(t, ctx, svc)
	for _, pid := range []string{first, second} {
		wantMembers(t, ctx, svc, uc, pid, "with one review open", "one", "three")
	}
	decide(t, ctx, svc, uc, "as-is", "two")
	fillWoken(t, ctx, svc)
	for _, pid := range []string{first, second} {
		wantMembers(t, ctx, svc, uc, pid, "with all landed", "one", "two", "three")
		if _, bound := bindingOf(t, ctx, svc, pid); bound {
			t.Errorf("%s keeps its binding", pid)
		}
	}
	if got, want := src.fetched(), map[string]int{"one": 1, "two": 1, "three": 1}; first == second || !maps.Equal(got, want) {
		t.Errorf("playlists %s and %s from fetches %v, want two playlists of one download each", first, second, got)
	}
}

// What is held joins a copy at once, not when the rest has downloaded.
func TestACopyHasWhatIsHeldWhileTheRestDownloads(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	src.list = []string{"one"}
	ctx, svc, uc := mixFixture(t, src)
	acquireMix(t, ctx, svc, uc, "music", "", nil)
	decide(t, ctx, svc, uc, "as-is", "one")
	src.set(func() { src.list = []string{"one", "two"} })
	_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	src.before = func(_ context.Context, id string) {
		fillWoken(t, ctx, svc)
		wantMembers(t, ctx, svc, uc, pid, "while "+id+" downloads", "one")
	}
	drainOnce(t, ctx, svc)
	if got := src.fetched()["two"]; got != 1 {
		t.Fatalf("two was fetched %d times", got)
	}
}

// A video the person trashed or discarded before, and asks for again, joins
// its copy once it lands anew.
func TestACopyTakesWhatIsDownloadedAgain(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]func(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx){
		"trashed": func(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) {
			decide(t, ctx, svc, uc, "as-is", "one")
			if _, err := svc.Tools.DeleteItems(ctx, uc, []string{apiPID(PrefixTrack, itemOf(t, ctx, svc, "one"))}, "", false); err != nil {
				t.Fatal(err)
			}
		},
		"discarded": func(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) {
			decide(t, ctx, svc, uc, "discard", "one")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := mixFixture(t, newMix(t, "one"))
			acquireMix(t, ctx, svc, uc, "music", "", nil)
			before(t, ctx, svc, uc)
			id, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
			svc.Ingest.sourceProviders[0].(*mixSource).before = func(context.Context, string) {
				fillWoken(t, ctx, svc)
			}
			drainOnce(t, ctx, svc)
			wantLeftOut(t, ctx, svc, id, 0)
			fillWoken(t, ctx, svc)
			if _, bound := bindingOf(t, ctx, svc, pid); !bound {
				t.Fatal("the copy ended with the new download in review")
			}
			decide(t, ctx, svc, uc, "as-is", "one")
			fillWoken(t, ctx, svc)
			wantMembers(t, ctx, svc, uc, pid, "with it landed again", "one")
		})
	}
}

// A copy waits for its owner's own download of a video somebody else holds
// where the owner cannot see it.
func TestACopyWaitsForItsOwnDownloadOfAHiddenItem(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := mixFixture(t, newMix(t, "one"))
	_, member := memberAs(t, ctx, svc, AccountCreate{Username: "digger", UploadEnabled: true,
		AccessMode: "granted", LibraryPIDs: []string{libraryNamed(t, ctx, svc, "side")}})
	acquireMix(t, ctx, svc, admin, "music", libraryNamed(t, ctx, svc, "lib"), nil)
	decide(t, ctx, svc, admin, "as-is", "one")
	_, pid := startWith(t, ctx, svc, member, PlaylistCopyRequest{}, nil)
	drainOnce(t, ctx, svc)
	fillWoken(t, ctx, svc)
	if _, bound := bindingOf(t, ctx, svc, pid); !bound {
		t.Error("the copy ended with its owner's download in review")
	}
}

// Nobody asked for a sync, so a copy is never told as one: what asks about
// a playlist's source is answered as for an unbound playlist, no task or
// notice of a sync comes of it, and it shows its members, not the source's
// picture.
func TestACopyIsNoSync(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one")
	src.cover = "https://img.example/mix.jpg"
	ctx, svc, uc := mixFixture(t, src)
	_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	drainOnce(t, ctx, svc)
	unbound := func(when string) {
		t.Helper()
		_, getErr := svc.Playlists.GetPlaylistSource(ctx, uc, pid)
		_, previewErr := svc.Playlists.PreviewPlaylistSync(ctx, uc, pid, nil)
		_, syncErr := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
		for what, err := range map[string]error{"get": getErr, "preview": previewErr, "sync now": syncErr, "unbind": svc.Playlists.UnbindPlaylistSource(ctx, uc, pid)} {
			if KindOf(err) != KindNotFound {
				t.Errorf("%s %s = %v (%s), want not-found", what, when, err, KindOf(err))
			}
		}
		if _, err := svc.Playlists.SetPlaylistSource(ctx, uc, pid, PlaylistSourceUpdateDTO{Mode: "append", IntervalHours: 1}); KindOf(err) != KindInvalid {
			t.Errorf("a settings save %s = %v (%s), want it refused for want of a binding", when, err, KindOf(err))
		}
	}
	if _, bound := bindingOf(t, ctx, svc, pid); !bound {
		t.Fatal("the copy holds no binding to fill by")
	}
	unbound("while it fills")
	svc.Playlists.SyncDuePlaylistSources(ctx)
	decide(t, ctx, svc, uc, "as-is", "one")
	fillWoken(t, ctx, svc)
	unbound("once filled")
	wantMembers(t, ctx, svc, uc, pid, "once filled", "one")
	for _, task := range queuedTasks(t, ctx, svc, uc) {
		if task.Type != taskTypeAcquire {
			t.Errorf("a %s task came of a copy", task.Type)
		}
	}
	page, err := svc.Integrations.Notifications(ctx, uc, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range page.Notifications {
		if strings.HasPrefix(n.Event, "playlist") {
			t.Errorf("a copy told of a sync: %+v", n)
		}
	}
	_, bare, _ := parseAPIPID(pid)
	if rec, err := svc.db.PlaylistCoverFor(ctx, string(bare)); err == nil && rec.Origin == wdb.CoverSource {
		t.Errorf("a copy wears the source's picture: %+v", rec)
	}
	if src.snaps.Load() != 0 {
		t.Errorf("a copy listed its source %d times to sync it", src.snaps.Load())
	}
}

// bindMix binds a new playlist to the mix from its sheet.
func bindMix(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) string {
	t.Helper()
	pid := playlistAs(t, ctx, svc, uc, "Synced", "private", nil)
	sheetBind(t, ctx, svc, uc, pid)
	return pid
}

func sheetBind(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, pid string) {
	t.Helper()
	if _, err := svc.Playlists.SetPlaylistSource(ctx, uc, pid, PlaylistSourceUpdateDTO{URL: mixLink, Mode: "append", IntervalHours: 1, NamesSource: true}); err != nil {
		t.Fatal(err)
	}
}

// syncMix runs a sync of the playlist now and answers its counts.
func syncMix(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, pid string) map[string]int {
	t.Helper()
	task, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	return syncSummary(t, ctx, svc, task.ID)
}

// Binding the playlist from its sheet replaces the copy, a fill under way
// at that moment included: it ends nothing and leaves no row behind.
func TestBindingACopyFromItsSheetReplacesIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ during, edits bool }{
		"between fills":                       {false, false},
		"while it fills":                      {true, false},
		"while it fills and an edit meets it": {true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := mixFixture(t, newMix(t, "one"))
			id, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
			drainOnce(t, ctx, svc)
			decide(t, ctx, svc, uc, "as-is", "one")
			if tc.during {
				svc.Playlists.sourceHook = func(point string) {
					if point != "placed" {
						return
					}
					sheetBind(t, ctx, svc, uc, pid)
					if tc.edits {
						name := "Renamed"
						if _, err := svc.Playlists.UpdatePlaylist(ctx, uc, pid, PlaylistUpdate{Name: &name}); err != nil {
							t.Error(err)
						}
					}
				}
			} else {
				sheetBind(t, ctx, svc, uc, pid)
			}
			fillWoken(t, ctx, svc)
			svc.Playlists.sourceHook = nil
			row, bound := bindingOf(t, ctx, svc, pid)
			if !bound || !row.Live || row.CopyTaskID != "" || row.Mode != "append" {
				t.Fatalf("the sheet's binding = %+v (there %v), want it standing", row, bound)
			}
			if states := statesOf(t, ctx, svc, pid); len(states) != 0 {
				t.Errorf("the copy left %v on the sheet's binding", states)
			}
			svc.Playlists.downloadEnded(ctx, new(storedTask(t, ctx, svc, id)))
			if row, _ := bindingOf(t, ctx, svc, pid); row.LastAttemptNS == 0 {
				t.Error("the copy made the sheet's binding due")
			}
		})
	}
}

// A playlist deleted while its copy fills takes the copy along, and the
// download goes on without it.
func TestAPlaylistDeletedWhileItsCopyFills(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	src.fails["two"] = verdict(waxtap.ErrRateLimited)
	ctx, svc, uc := mixFixture(t, src)
	id, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	drainOnce(t, ctx, svc)
	if err := svc.Playlists.DeletePlaylist(ctx, uc, pid); err != nil {
		t.Fatal(err)
	}
	src.set(func() { delete(src.fails, "two") })
	drainTaskAt(t, ctx, svc, time.Now().Add(time.Hour))
	if row := storedTask(t, ctx, svc, id); row.State != taskStateDone {
		t.Errorf("task = %s (error %q), want it done without its playlist", row.State, row.Error)
	}
	decide(t, ctx, svc, uc, "as-is", "one", "two")
	svc.Playlists.FillDuePlaylistCopies(ctx)
	if _, bound := bindingOf(t, ctx, svc, pid); bound {
		t.Error("the deleted playlist has a binding")
	}
	if states := statesOf(t, ctx, svc, pid); len(states) != 0 {
		t.Errorf("the deleted playlist has entries %v", states)
	}
}

// An edit made while a copy works out its members stands, and a failed
// read changes nothing: either leaves the copy due at the next tick.
func TestACopyThatCouldNotFillStaysDue(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (context.Context, *Library, *UserCtx, string) {
		ctx, svc, uc := mixFixture(t, newMix(t, "one", "two"))
		_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
		drainOnce(t, ctx, svc)
		decide(t, ctx, svc, uc, "as-is", "one")
		fillWoken(t, ctx, svc)
		decide(t, ctx, svc, uc, "as-is", "two")
		return ctx, svc, uc, pid
	}
	stillDue := func(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, pid string, want ...string) {
		t.Helper()
		if row, bound := bindingOf(t, ctx, svc, pid); !bound || row.LastAttemptNS != 0 {
			t.Fatalf("the copy = %+v (there %v), want it due", row, bound)
		}
		if woken(svc) {
			t.Error("a copy that could not fill woke the worker again")
		}
		svc.Playlists.sourceHook = nil
		svc.Playlists.FillDuePlaylistCopies(ctx)
		wantMembers(t, ctx, svc, uc, pid, "at the next tick", want...)
		if _, bound := bindingOf(t, ctx, svc, pid); bound {
			t.Error("the filled copy keeps its binding")
		}
	}
	t.Run("an edit meanwhile", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc, pid := setup(t)
		svc.Playlists.sourceHook = func(point string) {
			if point == "placed" {
				if err := svc.Playlists.RemovePlaylistItemAt(ctx, uc, pid, 0, ""); err != nil {
					t.Error(err)
				}
			}
		}
		fillWoken(t, ctx, svc)
		wantMembers(t, ctx, svc, uc, pid, "after the clash")
		stillDue(t, ctx, svc, uc, pid, "two")
	})
	t.Run("a failed read", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc, pid := setup(t)
		if _, err := svc.db.Writer().ExecContext(ctx, `ALTER TABLE playlist_source_map RENAME TO away`); err != nil {
			t.Fatal(err)
		}
		fillWoken(t, ctx, svc)
		wantMembers(t, ctx, svc, uc, pid, "after the failed read", "one")
		if _, err := svc.db.Writer().ExecContext(ctx, `ALTER TABLE away RENAME TO playlist_source_map`); err != nil {
			t.Fatal(err)
		}
		stillDue(t, ctx, svc, uc, pid, "one", "two")
	})
}

// A download that lands while a copy is filling marks it due again: what
// the fill had read by then is not taken for the end.
func TestALandingWhileACopyFillsIsNotLost(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := mixFixture(t, newMix(t, "one", "two"))
	_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	drainOnce(t, ctx, svc)
	decide(t, ctx, svc, uc, "as-is", "one")
	svc.Playlists.sourceHook = func(point string) {
		if point == "placed" {
			svc.Playlists.sourceHook = nil
			decide(t, ctx, svc, uc, "as-is", "two")
		}
	}
	fillWoken(t, ctx, svc)
	fillWoken(t, ctx, svc)
	wantMembers(t, ctx, svc, uc, pid, "with both landed", "one", "two")
}

// Nothing said, a copy is looked at once an hour.
func TestACopyIsLookedAtByTheHour(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := mixFixture(t, newMix(t, "one"))
	_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{}, nil)
	drainOnce(t, ctx, svc)
	fillWoken(t, ctx, svc)
	upload, _ := uploadOf(t, ctx, svc, "one")
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE uploads SET state = 'discarded' WHERE id = ?`, upload); err != nil {
		t.Fatal(err)
	}
	svc.Playlists.FillDuePlaylistCopies(ctx)
	if _, bound := bindingOf(t, ctx, svc, pid); !bound {
		t.Fatal("the copy was looked at with nothing said within the hour")
	}
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE playlist_source SET last_attempt_ns = ?`, time.Now().Add(-61*time.Minute).UnixNano()); err != nil {
		t.Fatal(err)
	}
	svc.Playlists.FillDuePlaylistCopies(ctx)
	if _, bound := bindingOf(t, ctx, svc, pid); bound {
		t.Error("the copy was not looked at after an hour")
	}
}

// Kept in sync, the playlist is bound as its sheet binds one, a mirror
// every six hours, and carries the download's choices; its first run
// attaches what the download brought as its own.
func TestAPlaylistKeptInSyncWithItsDownload(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three")
	src.list = []string{"one"}
	ctx, svc, uc := mixFixture(t, src)
	acquireMix(t, ctx, svc, uc, "music", "", nil)
	decide(t, ctx, svc, uc, "as-is", "one")
	src.set(func() { src.list = []string{"one", "two", "three"} })
	side := libraryNamed(t, ctx, svc, "side")
	no, yes := false, true
	dto, err := svc.Playlists.StartPlaylistAcquisition(ctx, uc, mixLink, false, "music", side, "flac", &no, &yes, PlaylistCopyRequest{Sync: true})
	if err != nil {
		t.Fatal(err)
	}
	pid := dto.Summary["playlistPid"].(string)
	got, err := svc.Playlists.GetPlaylistSource(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	if got.URL != mixLink || !got.Live || got.Mode != "mirror" || got.IntervalHours != 6 || got.Title != "The Mix" || got.HasRun {
		t.Errorf("binding = %+v, want a mirror of the link every 6 hours", got)
	}
	if row, _ := bindingOf(t, ctx, svc, pid); row.DownloadOpts != `{"library":"`+side+`","format":"flac","identify":false,"acceptBest":true}` || row.LastAttemptNS == 0 {
		t.Errorf("binding = %+v, want the download's choices and no run due yet", row)
	}

	// Declined, the downloads land as the run goes, each marking the
	// binding due: no sync is queued until the download is over.
	src.before = func(_ context.Context, id string) {
		svc.Playlists.SyncDuePlaylistSources(ctx)
		if tasks := queuedTasks(t, ctx, svc, uc); slices.ContainsFunc(tasks, func(d ToolTaskDTO) bool { return d.Type == taskTypePlaylistSync }) {
			t.Errorf("a sync was queued while %s downloads", id)
		}
	}
	drainOnce(t, ctx, svc)
	src.before = nil
	if states := statesOf(t, ctx, svc, pid); !maps.Equal(states, map[string]string{"two": wdb.PlaylistEntryFetching, "three": wdb.PlaylistEntryFetching}) {
		t.Errorf("the download claimed %v, want what it fetched", states)
	}
	if !syncWoken(svc) {
		t.Error("the download's end left the first sync to the next tick")
	}
	svc.Playlists.SyncDuePlaylistSources(ctx)
	drainOnce(t, ctx, svc)
	wantMembers(t, ctx, svc, uc, pid, "after its first run", "one", "two", "three")
	want := map[string]string{"one": wdb.PlaylistEntryLinked, "two": wdb.PlaylistEntryAttached, "three": wdb.PlaylistEntryAttached}
	if states := statesOf(t, ctx, svc, pid); !maps.Equal(states, want) {
		t.Errorf("states = %v, want %v", states, want)
	}
	if got := src.fetched(); got["two"] != 1 || got["three"] != 1 {
		t.Errorf("fetched %v, want each once", got)
	}
}

// A synced playlist's own downloads follow the choices it was made with,
// until its library takes them no more. Its settings saved keep them, and so
// does its own list's link bound again; another list's drops them.
func TestASyncsDownloadsFollowTheChoicesItWasMadeWith(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three")
	src.list = []string{}
	ctx, svc, uc := mixFixture(t, src)
	side := libraryNamed(t, ctx, svc, "side")
	yes := true
	dto, err := svc.Playlists.StartPlaylistAcquisition(ctx, uc, mixLink, false, "music", side, "", &yes, &yes, PlaylistCopyRequest{Sync: true})
	if err != nil {
		t.Fatal(err)
	}
	pid := dto.Summary["playlistPid"].(string)
	drainOnce(t, ctx, svc)
	filed := func(id string) (library string, identify, acceptBest bool) {
		t.Helper()
		upload, _ := uploadOf(t, ctx, svc, id)
		row, err := svc.db.UploadByID(ctx, upload)
		if err != nil {
			t.Fatal(err)
		}
		return row.LibraryPID, row.Identify, row.AcceptBest
	}
	src.set(func() { src.list = []string{"one"} })
	if sum := syncMix(t, ctx, svc, uc, pid); sum["queued"] != 1 {
		t.Fatalf("the sync reads %v, want one download", sum)
	}
	if lib, identify, best := filed("one"); lib != side || !identify || !best {
		t.Errorf("a later download went to %q (identify %v, accept best %v), want the choices the playlist was made with", lib, identify, best)
	}
	if _, err := svc.Playlists.SetPlaylistSource(ctx, uc, pid, PlaylistSourceUpdateDTO{Mode: "append", IntervalHours: 24}); err != nil {
		t.Fatal(err)
	}
	if row, _ := bindingOf(t, ctx, svc, pid); row.DownloadOpts == "" {
		t.Error("saving the settings dropped the download's choices")
	}

	_, bareLib, _ := parseAPIPID(side)
	if _, err := svc.lib.SetLibraryReadOnly(ctx, bareLib, true); err != nil {
		t.Fatal(err)
	}
	svc.Roots.refreshLibraryState(ctx)
	src.set(func() { src.list = []string{"one", "two"} })
	if sum := syncMix(t, ctx, svc, uc, pid); sum["queued"] != 1 {
		t.Fatalf("the sync reads %v, want one download", sum)
	}
	if lib, _, best := filed("two"); lib != "" || !best {
		t.Errorf("with the library read-only a download went to %q (accept best %v), want the default routing and the other choices kept", lib, best)
	}

	sheetBind(t, ctx, svc, uc, pid)
	if row, _ := bindingOf(t, ctx, svc, pid); row.DownloadOpts == "" {
		t.Error("the list's own link bound again dropped the download's choices")
	}
	src.set(func() { src.identity = "youtube:PLother" })
	sheetBind(t, ctx, svc, uc, pid)
	if row, _ := bindingOf(t, ctx, svc, pid); row.DownloadOpts != "" {
		t.Errorf("another list's link keeps %s", row.DownloadOpts)
	}
	src.set(func() { src.list = []string{"one", "two", "three"} })
	syncMix(t, ctx, svc, uc, pid)
	if lib, _, best := filed("three"); lib != "" || best {
		t.Errorf("bound anew, a download went to %q (accept best %v), want the owner's defaults", lib, best)
	}
}

// syncAfter lets the time pass for the bindings, runs a sync that is due
// by then, and says whether one was.
func syncAfter(t *testing.T, ctx context.Context, svc *Library, pass time.Duration) bool {
	t.Helper()
	if _, err := svc.db.Writer().ExecContext(ctx, `UPDATE playlist_source SET
		last_attempt_ns = CASE last_attempt_ns WHEN 0 THEN 0 ELSE last_attempt_ns - ?1 END,
		downloads_after_ns = CASE downloads_after_ns WHEN 0 THEN 0 ELSE downloads_after_ns - ?1 END`,
		pass.Nanoseconds()); err != nil {
		t.Fatal(err)
	}
	svc.Playlists.SyncDuePlaylistSources(ctx)
	return drainShortAt(ctx, svc, time.Now().UnixNano())
}

// A synced playlist whose download the person canceled downloads nothing
// until its next scheduled run or a sync they ask for: what the download
// staged joins as it lands, by a decision or by itself, and brings none of
// the rest with it.
func TestACanceledDownloadHoldsUntilTheNextScheduledRun(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		alone bool // the staged track lands as the download goes
		asked bool // the person asks for a sync afterwards
	}{
		"approved after":        {},
		"landed by itself":      {alone: true},
		"then asked for a sync": {asked: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two", "three")
			src.fails["two"] = verdict(waxtap.ErrRateLimited)
			ctx, svc, uc := mixFixture(t, src)
			identify := !tc.alone
			id, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: true}, &identify)
			drainOnce(t, ctx, svc)
			if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, id); err != nil {
				t.Fatal(err)
			}
			src.set(func() { src.fails, src.fetches = map[string]error{}, nil })
			syncAfter(t, ctx, svc, 0)
			if !tc.alone {
				wantMembers(t, ctx, svc, uc, pid, "after the cancel")
				decide(t, ctx, svc, uc, "as-is", "one")
				if !syncAfter(t, ctx, svc, 0) {
					t.Error("what landed after the cancel joins only an interval later")
				}
			}
			wantMembers(t, ctx, svc, uc, pid, "with what it staged landed", "one")
			if got := src.fetched(); len(got) > 0 {
				t.Fatalf("the canceled download went on: %v", got)
			}
			if tc.asked {
				if sum := syncMix(t, ctx, svc, uc, pid); sum["queued"] != 2 {
					t.Errorf("the sync asked for reads %v, want the rest downloaded", sum)
				}
			} else {
				if syncAfter(t, ctx, svc, 5*time.Hour) {
					t.Error("a sync ran with nothing landed and no run due")
				}
				if !syncAfter(t, ctx, svc, 2*time.Hour) {
					t.Fatal("the next scheduled run did not come")
				}
			}
			if got, want := src.fetched(), map[string]int{"two": 1, "three": 1}; !maps.Equal(got, want) {
				t.Errorf("fetched %v, want the rest", got)
			}
			if row, _ := bindingOf(t, ctx, svc, pid); row.DownloadsAfterNS != 0 {
				t.Error("the hold outlives the run that downloads")
			}
		})
	}
}

// A sync the person cancels holds its downloads in the same way, counting
// none of them as unavailable, and a preview still says what one asked for
// would download.
func TestACanceledSyncHoldsUntilTheNextScheduledRun(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three")
	src.fails["two"] = verdict(waxtap.ErrRateLimited)
	ctx, svc, uc := mixFixture(t, src)
	pid := bindMix(t, ctx, svc, uc)
	task, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, task.ID); err != nil {
		t.Fatal(err)
	}
	src.set(func() { src.fails, src.fetches = map[string]error{}, nil })
	decide(t, ctx, svc, uc, "as-is", "one")
	if !syncAfter(t, ctx, svc, 0) {
		t.Error("what landed after the cancel joins only an interval later")
	}
	wantMembers(t, ctx, svc, uc, pid, "with what it staged landed", "one")
	if got := src.fetched(); len(got) > 0 {
		t.Errorf("the canceled sync went on: %v", got)
	}
	if row, _ := bindingOf(t, ctx, svc, pid); row.LastCounts.Queued != 0 || row.LastCounts.Unavailable != 0 || row.LastCounts.Added != 1 {
		t.Errorf("the run counted %+v, want one added and nothing else", row.LastCounts)
	}
	if got, err := svc.Playlists.PreviewPlaylistSync(ctx, uc, pid, nil); err != nil || got.WouldDownload != 2 {
		t.Errorf("the preview says %+v (%v), want two downloads", got, err)
	}
	syncAfter(t, ctx, svc, 61*time.Minute)
	if got, want := src.fetched(), map[string]int{"two": 1, "three": 1}; !maps.Equal(got, want) {
		t.Errorf("the next scheduled run fetched %v, want the rest", got)
	}
}

// A sync asked for while the run after a cancel is under way is not lost
// to it: another follows, which downloads.
func TestASyncAskedForWhileAHeldRunGoesDownloads(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	src.fails["one"] = verdict(waxtap.ErrRateLimited)
	ctx, svc, uc := mixFixture(t, src)
	id, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: true}, nil)
	drainOnce(t, ctx, svc)
	if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, id); err != nil {
		t.Fatal(err)
	}
	src.set(func() { src.fails, src.fetches = map[string]error{}, nil })
	svc.Playlists.sourceHook = func(at string) {
		if at == "closing" {
			svc.Playlists.sourceHook = nil
			if _, err := svc.Playlists.SyncPlaylistSourceNow(ctx, uc, pid); err != nil {
				t.Error(err)
			}
		}
	}
	syncAfter(t, ctx, svc, 0)
	if got := src.fetched(); len(got) > 0 {
		t.Fatalf("the run after the cancel fetched %v", got)
	}
	syncAfter(t, ctx, svc, 0)
	if got, want := src.fetched(), map[string]int{"one": 1, "two": 1}; !maps.Equal(got, want) {
		t.Errorf("fetched %v, want what was asked for", got)
	}
}

// An interval changed after a cancel moves the next scheduled run, and
// with it the end of the hold.
func TestAChangedIntervalMovesWhatACancelHolds(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := mixFixture(t, newMix(t, "one"))
	id, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: true}, nil)
	if _, err := svc.Tools.CancelToolTaskFor(ctx, uc, id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Playlists.SetPlaylistSource(ctx, uc, pid, PlaylistSourceUpdateDTO{Mode: "mirror", IntervalHours: 1}); err != nil {
		t.Fatal(err)
	}
	syncAfter(t, ctx, svc, 0)
	syncAfter(t, ctx, svc, 61*time.Minute)
	if got := svc.Ingest.sourceProviders[0].(*mixSource).fetched()["one"]; got != 1 {
		t.Errorf("an hour on, the video was fetched %d times, want once", got)
	}
}

// A video downloaded by its own link is known to the list that holds it,
// while the link itself, asked for again, downloads again.
func TestAVideoDownloadedByItsLinkIsHeldForItsList(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	ctx, svc, uc := mixFixture(t, src)
	lone := func() {
		t.Helper()
		if _, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil); err != nil {
			t.Fatal(err)
		}
		drainOnce(t, ctx, svc)
	}
	lone()
	wantLeftOut(t, ctx, svc, acquireMix(t, ctx, svc, uc, "music", "", nil), 1)
	lone()
	if got, want := src.fetched(), map[string]int{"one": 2, "two": 1}; !maps.Equal(got, want) {
		t.Errorf("fetched %v, want %v", got, want)
	}
}

// newestEntry is the review entry of the newest download, whatever its name.
func newestEntry(t *testing.T, ctx context.Context, svc *Library) string {
	t.Helper()
	var entry string
	if err := svc.db.Reader().QueryRowContext(ctx, `SELECT review_entry_id FROM uploads ORDER BY created_at_ns DESC LIMIT 1`).Scan(&entry); err != nil {
		t.Fatal(err)
	}
	return entry
}

// A video of the list downloaded again by its own link while the first
// download still waits: whichever of the two is approved is the list's
// track, and throwing the spare away, before or after, takes nothing.
func TestTheSpareDownloadOfAVideoTakesNothingFromItsPlaylist(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ newer, discardFirst bool }{
		"the list's approved, then the spare thrown away": {false, false},
		"the spare thrown away, then the list's approved": {false, true},
		"the spare approved, then the list's thrown away": {true, false},
		"the list's thrown away, then the spare approved": {true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachKind(t, func(t *testing.T, sync bool) {
				ctx, svc, uc := mixFixture(t, newMix(t, "one", "two"))
				_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: sync}, nil)
				tick(t, ctx, svc)
				_, listed := uploadOf(t, ctx, svc, "one")
				if _, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil); err != nil {
					t.Fatal(err)
				}
				drainOnce(t, ctx, svc)
				spare := newestEntry(t, ctx, svc)
				approved, thrown := listed, spare
				if tc.newer {
					approved, thrown = spare, listed
				}
				steps := []struct{ entry, action string }{{approved, "as-is"}, {thrown, "discard"}}
				if tc.discardFirst {
					slices.Reverse(steps)
				}
				for _, step := range steps {
					if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, step.entry, step.action, "", "", nil); err != nil {
						t.Fatal(err)
					}
					tick(t, ctx, svc)
				}
				decide(t, ctx, svc, uc, "as-is", "two")
				tick(t, ctx, svc)
				wantMembers(t, ctx, svc, uc, pid, "with everything decided", "one", "two")
				if got := svc.Ingest.sourceProviders[0].(*mixSource).fetched(); got["one"] != 2 || got["two"] != 1 {
					t.Errorf("fetched %v, want the video once for the list and once for its link", got)
				}
			})
		})
	}
}

// Both of a video's downloads thrown away, it is out as one is.
func TestAVideoWhoseEveryDownloadIsThrownAwayIsLeftOut(t *testing.T) {
	t.Parallel()
	eachKind(t, func(t *testing.T, sync bool) {
		ctx, svc, uc := mixFixture(t, newMix(t, "one", "two"))
		_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: sync}, nil)
		tick(t, ctx, svc)
		_, listed := uploadOf(t, ctx, svc, "one")
		if _, err := svc.Ingest.StartAcquisition(ctx, uc, "https://tube.example/watch?v=one", false, "music", "", "", nil, nil); err != nil {
			t.Fatal(err)
		}
		drainOnce(t, ctx, svc)
		spare := newestEntry(t, ctx, svc)
		for _, entry := range []string{listed, spare} {
			if _, _, err := svc.Ingest.DecideReviewEntry(ctx, uc, entry, "discard", "", "", nil); err != nil {
				t.Fatal(err)
			}
		}
		decide(t, ctx, svc, uc, "as-is", "two")
		tick(t, ctx, svc)
		tick(t, ctx, svc)
		wantMembers(t, ctx, svc, uc, pid, "with one thrown away twice", "two")
		if got := svc.Ingest.sourceProviders[0].(*mixSource).fetched()["one"]; got != 2 {
			t.Errorf("the video was fetched %d times, want no more once thrown away", got)
		}
	})
}

// A mirror waits for a video discarded or trashed before and asked for
// again: its landing brings the mirror to its source at once.
func TestAVideoAskedForAgainWakesItsMirror(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"discarded", "trashed"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc := mixFixture(t, newMix(t, "one", "two"))
			_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: true}, nil)
			drainOnce(t, ctx, svc)
			decide(t, ctx, svc, uc, "as-is", "two")
			if how == "discarded" {
				decide(t, ctx, svc, uc, "discard", "one")
				syncMix(t, ctx, svc, uc, pid)
			} else {
				decide(t, ctx, svc, uc, "as-is", "one")
				syncMix(t, ctx, svc, uc, pid)
				if _, err := svc.Tools.DeleteItems(ctx, uc, []string{apiPID(PrefixTrack, itemOf(t, ctx, svc, "one"))}, "", false); err != nil {
					t.Fatal(err)
				}
			}
			acquireMix(t, ctx, svc, uc, "music", "", nil)
			syncMix(t, ctx, svc, uc, pid)
			decide(t, ctx, svc, uc, "as-is", "one")
			tick(t, ctx, svc)
			wantMembers(t, ctx, svc, uc, pid, "a tick after it landed again", "one", "two")
		})
	}
}

// A download that settles makes due the playlists that wait for it, and no
// other: one that never saw the video lists nothing for it.
func TestASettledDownloadWakesOnlyThePlaylistsThatWaitForIt(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two", "three")
	src.list = []string{"one", "two"}
	ctx, svc, uc := mixFixture(t, src)
	acquireMix(t, ctx, svc, uc, "music", "", nil)
	waiting := bindMix(t, ctx, svc, uc)
	syncMix(t, ctx, svc, uc, waiting)
	want := map[string]string{"one": wdb.PlaylistEntryWaiting, "two": wdb.PlaylistEntryWaiting}
	if states := statesOf(t, ctx, svc, waiting); !maps.Equal(states, want) {
		t.Fatalf("the playlist waits for %v, want %v", states, want)
	}
	src.set(func() { src.list = []string{"three"} })
	fetching := bindMix(t, ctx, svc, uc)
	syncMix(t, ctx, svc, uc, fetching)
	isDue := func(pid string) bool {
		row, _ := bindingOf(t, ctx, svc, pid)
		return row.LastAttemptNS == 0
	}
	if isDue(waiting) || isDue(fetching) {
		t.Fatal("a playlist is due with nothing settled")
	}
	decide(t, ctx, svc, uc, "as-is", "one")
	if !isDue(waiting) || isDue(fetching) {
		t.Errorf("one landed: waiting due %v, the other %v; want the first alone", isDue(waiting), isDue(fetching))
	}
	if woken(svc) || syncWoken(svc) {
		t.Error("a settle no copy waits for woke the worker")
	}
	decide(t, ctx, svc, uc, "as-is", "three")
	if !isDue(fetching) {
		t.Error("the playlist that downloaded it is not due")
	}

	// Once the entry has left the source, nothing is waited for.
	syncMix(t, ctx, svc, uc, waiting)
	if states := statesOf(t, ctx, svc, waiting); states["two"] != "" {
		t.Errorf("the playlist still waits for %v, which left the source", states)
	}
}

// An edit the owner makes while a sync runs stands, and the sync comes again
// at the next tick rather than an interval later: a first sync that met a
// rename would leave its playlist empty for hours.
func TestASyncThatMetAnEditComesAgain(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := mixFixture(t, newMix(t, "one", "two"))
	no := false
	_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: true}, &no)
	drainOnce(t, ctx, svc)
	name := "Renamed"
	svc.Playlists.sourceHook = func(at string) {
		if at != "mapped" {
			return
		}
		svc.Playlists.sourceHook = nil
		if _, err := svc.Playlists.UpdatePlaylist(ctx, uc, pid, PlaylistUpdate{Name: &name}); err != nil {
			t.Error(err)
		}
	}
	svc.Playlists.SyncDuePlaylistSources(ctx)
	drainOnce(t, ctx, svc)
	wantMembers(t, ctx, svc, uc, pid, "after the run the rename met")
	if !syncAfter(t, ctx, svc, time.Minute) {
		t.Error("no sync ran at the next tick")
	}
	wantMembers(t, ctx, svc, uc, pid, "a minute later", "one", "two")
	if syncAfter(t, ctx, svc, time.Minute) {
		t.Error("the sync goes on coming with nothing in its way")
	}
}

// A sync says how many of its downloads were in the library as it ended, as
// all are whose identification was declined.
func TestASyncSaysWhatOfItsDownloadsIsImported(t *testing.T) {
	t.Parallel()
	for name, identify := range map[string]bool{"declined": false, "left to review": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one", "two")
			src.list = []string{}
			ctx, svc, uc := mixFixture(t, src)
			_, pid := startWith(t, ctx, svc, uc, PlaylistCopyRequest{Sync: true}, &identify)
			drainOnce(t, ctx, svc)
			src.set(func() { src.list = []string{"one", "two"} })
			sum := syncMix(t, ctx, svc, uc, pid)
			if got, said := sum["imported"]; sum["queued"] != 2 || said == identify || got != map[bool]int{false: 2}[identify] {
				t.Errorf("the sync reads %v, want its two downloads and how many are imported", sum)
			}
		})
	}
}

// A video the source lists twice is downloaded once.
func TestASyncDownloadsAVideoListedTwiceOnce(t *testing.T) {
	t.Parallel()
	src := newMix(t, "one", "two")
	src.list = []string{"one", "two", "one"}
	ctx, svc, uc := mixFixture(t, src)
	pid := bindMix(t, ctx, svc, uc)
	if sum := syncMix(t, ctx, svc, uc, pid); sum["queued"] != 2 {
		t.Errorf("the sync reads %v, want two downloads", sum)
	}
	if got, want := src.fetched(), map[string]int{"one": 1, "two": 1}; !maps.Equal(got, want) {
		t.Errorf("fetched %v, want %v", got, want)
	}
}

// Nothing falls between a sync reading what became of its entries and
// recording which it waits for, nor between that and its closing record:
// the binding is due again after either, and the next run attaches.
func TestALandingWhileASyncRunsIsNotLost(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"mapped", "closing"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			src := newMix(t, "one")
			ctx, svc, uc := mixFixture(t, src)
			acquireMix(t, ctx, svc, uc, "music", "", nil)
			pid := bindMix(t, ctx, svc, uc)
			svc.Playlists.sourceHook = func(at string) {
				if at == point {
					decide(t, ctx, svc, uc, "as-is", "one")
				}
			}
			syncMix(t, ctx, svc, uc, pid)
			svc.Playlists.sourceHook = nil
			wantMembers(t, ctx, svc, uc, pid, "after the run it landed in")
			svc.Playlists.SyncDuePlaylistSources(ctx)
			drainOnce(t, ctx, svc)
			wantMembers(t, ctx, svc, uc, pid, "after the next tick", "one")
			if row, _ := bindingOf(t, ctx, svc, pid); row.LastAttemptNS == 0 {
				t.Error("the binding stays due with nothing to wait for")
			}
		})
	}
	t.Run("the run's own downloads", func(t *testing.T) {
		t.Parallel()
		ctx, svc, uc := mixFixture(t, newMix(t, "one"))
		prefs := svc.Identity.PrefsForUser(ctx, uc.ID)
		prefs.IdentifyOptOut = true
		if _, err := svc.Identity.PutPrefs(ctx, uc, prefs); err != nil {
			t.Fatal(err)
		}
		pid := bindMix(t, ctx, svc, uc)
		syncMix(t, ctx, svc, uc, pid)
		svc.Playlists.SyncDuePlaylistSources(ctx)
		drainOnce(t, ctx, svc)
		wantMembers(t, ctx, svc, uc, pid, "a tick after a run whose download landed at once", "one")
	})
}

var _ source.Provider = (*mixSource)(nil)
