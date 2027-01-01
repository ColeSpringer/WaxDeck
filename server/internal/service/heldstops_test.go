package service

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxlabel"
	"modernc.org/sqlite"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// plug is the power of a server a test cuts: from then on neither of its
// databases commits, and no file is written.
type plug struct {
	mu sync.Mutex
	// dir is the server's data folder, which names its connections.
	dir string
	// at is the commit the power goes at, 0 for none, and n those so far. refused
	// says it goes ahead of it, else between it and the files it is for.
	at, n   int
	refused bool
	off     bool
	seal    func(mode fs.FileMode)
}

var plugs sync.Map

// Each connection asks its server's plug, where it has one, ahead of each commit.
// Before any test runs: the driver reads its hooks unlocked as it opens a
// connection, which the tests do in parallel.
func init() {
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, dsn string) error {
		plugs.Range(func(_, v any) bool {
			p := v.(*plug)
			if !strings.Contains(dsn, p.dir) {
				return true
			}
			conn.(sqlite.HookRegisterer).RegisterCommitHook(p.commit)
			return false
		})
		return nil
	})
}

// commit is SQLite's question whether to commit, which anything but 0 refuses.
func (p *plug) commit() int32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.off {
		return 1
	}
	if p.n++; p.at == 0 || p.n < p.at {
		return 0
	}
	p.off = true
	p.seal(0o555)
	if p.refused {
		return 1
	}
	return 0
}

// cut has the power go at the at-th commit from now, 0 for never.
func (p *plug) cut(at int, refused bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.at, p.n, p.refused, p.off = at, 0, refused, false
}

// went reports whether the power is gone.
func (p *plug) went() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.off
}

// stopRig is a joinRig whose server is stopped as by a power cut, and started
// again over what is on disk.
type stopRig struct {
	*joinRig
	plug *plug
	data string
	stop func()
}

func newStopRig(t *testing.T) *stopRig {
	t.Helper()
	r := &stopRig{joinRig: &joinRig{t: t, ctx: t.Context(), pid: map[string]model.PID{}, covers: &fakeReleaseCovers{}, root: t.TempDir()}, data: t.TempDir()}
	r.plug = &plug{dir: r.data, seal: func(mode fs.FileMode) {
		_ = filepath.WalkDir(r.root, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				err = os.Chmod(path, mode)
			}
			return err
		})
	}}
	plugs.Store(r.data, r.plug)
	r.start()
	acct, err := r.svc.Identity.CreateAccount(r.ctx, AccountCreate{Username: "admin", Password: "correct-horse", Roles: []string{"admin"}})
	r.must(err)
	r.uc, err = r.svc.Grants.UserCtxFor(r.ctx, acct.User)
	r.must(err)
	t.Cleanup(func() {
		r.stop()
		plugs.Delete(r.data)
	})
	return r
}

func (r *stopRig) start() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	store, err := wdb.Open(ctx, filepath.Join(r.data, "waxdeck.db"))
	r.must(err)
	group := supervise.NewGroup(discardLog())
	r.svc, err = Open(ctx, Config{DataDir: r.data, Roots: []Root{{Name: "lib", Path: r.root, Managed: true}}, Logger: discardLog(), ReleaseCovers: r.covers}, store, group)
	r.must(err)
	r.stop = func() {
		cancel()
		group.Wait()
		r.svc.Close()
		store.Close()
	}
}

// back has the power back, for a server that dies of its loss, or for one that
// lives on, as where a disk was full. One that starts again first finishes what
// shows of a stopped decision, that of the entry id names, and its stopped undo.
func (r *stopRig) back(dies bool, id string) {
	r.t.Helper()
	if !dies {
		r.plug.cut(0, false)
		r.plug.seal(0o755)
		// A scan whose end was not written holds the library until a start.
		nothing := filepath.Join(r.root, "Empty")
		r.must(os.MkdirAll(nothing, 0o755))
		if _, err := r.svc.lib.Scan(r.ctx, waxbin.ScanRequest{SubPath: nothing}); err == nil {
			return
		}
	}
	r.stop()
	r.plug.cut(0, false)
	r.plug.seal(0o755)
	r.start()
	for range 1000 {
		if !r.aside() {
			if free, ok := r.svc.Ingest.claimEntry(id); ok {
				free()
				if e, _ := r.row(id); e.Status == reviewPending || !strings.Contains(e.Snapshot, `"undoing":true`) {
					return
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.t.Error("the start left a song under a title of the server's own, or an undo half done")
}

// aside reports whether a song is under a title an undo gives one for a moment.
func (r *stopRig) aside() bool {
	r.t.Helper()
	items, err := r.svc.lib.Query(r.ctx, query.New(query.EntityItems).Build(), "")
	r.must(err)
	return slices.ContainsFunc(items, func(it *model.ItemView) bool { return strings.HasSuffix(it.Album, asideTitle(it.PID)) })
}

// state is all there is to see of the library, by song: what the catalog and the
// file say of it, who holds each field, and its album and group, told by the
// songs on them.
func (r *stopRig) state() map[string]string {
	r.t.Helper()
	out := map[string]string{}
	items, err := r.svc.lib.Query(r.ctx, query.New(query.EntityItems).Build(), "")
	r.must(err)
	name, on := map[model.PID]string{}, map[model.PID][]string{}
	for n, pid := range r.pid {
		name[pid] = n
	}
	for _, it := range items {
		on[it.AlbumPID] = append(on[it.AlbumPID], name[it.PID])
		on[it.ReleaseGroupPID] = append(on[it.ReleaseGroupPID], name[it.PID])
	}
	for _, it := range items {
		n := name[it.PID]
		for f, v := range applyFields(it) {
			out[n+" "+f] = v
		}
		rows, err := r.svc.Ingest.itemRowsOf(r.ctx, it.PID)
		r.must(err)
		for f, p := range rows.rows {
			out[n+" held "+f] = fmt.Sprintf("%t %t", p.Locked, rows.held[f])
		}
		for _, e := range []struct {
			et   model.MergeEntity
			kind read.EntityKind
			pid  model.PID
		}{{model.MergeAlbum, read.EntityAlbum, it.AlbumPID}, {model.MergeReleaseGroup, read.EntityReleaseGroup, it.ReleaseGroupPID}} {
			if e.pid == "" {
				continue
			}
			of := fmt.Sprintf("%s %s ", n, e.et)
			slices.Sort(on[e.pid])
			out[of+"songs"] = strings.Join(on[e.pid], " ")
			row, err := r.svc.lib.EntityByPID(r.ctx, e.kind, e.pid)
			r.must(err)
			out[of+"name"] = row.Name
			facts, err := r.svc.Ingest.entityFacts(r.ctx, e.et, e.pid)
			r.must(err)
			for f, v := range facts {
				if v.Value != "" || v.Locked || v.Source != model.SourceTag {
					out[of+f] = fmt.Sprintf("%q by %s %s, locked %t", v.Value, v.Source, v.Provider, v.Locked)
				}
			}
		}
		drift, err := r.svc.Ingest.itemWriteDrift(r.ctx, it)
		r.must(err)
		if drift.any() {
			out[n+" owes"] = fmt.Sprint(drift.owed, drift.unsynced)
		}
		doc, err := waxlabel.ParseFile(r.ctx, string(it.Path))
		r.must(err)
		for k, v := range doc.Tags().All() {
			out[n+" file "+string(k)] = strings.Join(v, "|")
		}
	}
	return out
}

// stateDiff is what differs of two states, but for what any of skip ends or is.
func stateDiff(want, got map[string]string, skip ...string) string {
	all := maps.Clone(want)
	maps.Copy(all, got)
	var out strings.Builder
	for _, k := range slices.Sorted(maps.Keys(all)) {
		if want[k] != got[k] && !slices.ContainsFunc(skip, func(s string) bool { return strings.Contains(k, s) }) {
			fmt.Fprintf(&out, "    %-32s %q, want %q\n", k, got[k], want[k])
		}
	}
	return out.String()
}

// approvalsGift is what the library's album keeps of a song that joined it and
// left again: what it lacked of the release.
var approvalsGift = []string{"One album barcode", "One album catalog_number", "One album country", "One album label"}

// stopStory is a library and the decision the server is stopped in.
type stopStory struct {
	name  string
	setup func(r *stopRig)
	songs []string
	cand  func(r *joinRig) reviewCandidateDoc
	// loses says that the songs were on an album whose own files name no ids by
	// those in theirs, which are written into all of its files or none, so theirs
	// can be without them after.
	loses bool
}

// skips is what a comparison of the library before and after passes over.
func (c stopStory) skips() []string {
	skip := append([]string{" held ", "sort"}, approvalsGift...)
	if c.loses {
		skip = append(skip, "file MUSICBRAINZ_")
	}
	return skip
}

func stopStories() []stopStory {
	first := func(songs ...string) func(*joinRig) reviewCandidateDoc {
		return func(r *joinRig) reviewCandidateDoc { return r.facted(songs...) }
	}
	other := func(r *joinRig, songs ...string) reviewCandidateDoc {
		return r.edition(rematchRelease, rematchGroup, "Other", songs...)
	}
	library := func(r *stopRig, own string) {
		switch own {
		case "tagged":
			r.owned("Lib/Album", releaseIDs, "One")
			r.scan(true)
		case "known":
			r.owned("Lib/Album", nil, "One")
			r.scan(true)
			r.known("One")
		}
	}
	put := func(r *stopRig, album string, folders bool, songs ...string) {
		for _, s := range songs {
			dir := "Up"
			if folders {
				dir += "/" + s
			}
			tags := delivered("Channel", album, s)
			tags["LABEL"] = "Label of " + s
			r.put(dir, s, tags)
		}
		r.scan(true)
	}
	var out []stopStory
	for _, own := range []string{"tagged", "known", "none"} {
		for _, album := range []string{"Hits", ""} {
			for _, folders := range []bool{false, true} {
				of := func(s string) string { return fmt.Sprintf("%s, library %s, on %q, folders %t", s, own, album, folders) }
				out = append(out,
					stopStory{of("two songs"), func(r *stopRig) { library(r, own); put(r, album, folders, "Two", "Three") }, []string{"Two", "Three"}, first("Two", "Three"), false},
					stopStory{of("one of a pair and another"), func(r *stopRig) {
						library(r, own)
						put(r, album, folders, "Two", "Four", "Five")
						r.approve(other(r.joinRig, "Two", "Four"), "Two", "Four")
						r.scan(true)
					}, []string{"Four", "Five"}, first("Four", "Five"), false},
					stopStory{of("a pair matched again"), func(r *stopRig) {
						library(r, own)
						put(r, album, folders, "Two", "Four")
						r.approve(other(r.joinRig, "Two"), "Two")
						r.approve(other(r.joinRig, "Four"), "Four")
						r.scan(true)
					}, []string{"Two", "Four"}, first("Two", "Four"), false},
					stopStory{of("a pair, one there already"), func(r *stopRig) {
						library(r, own)
						put(r, album, folders, "Two", "Four")
						r.approve(r.facted("Two"), "Two")
						r.scan(true)
					}, []string{"Two", "Four"}, first("Two", "Four"), false},
				)
			}
		}
	}
	return out
}

// taggedStories are of songs that came with MusicBrainz ids of their own.
func taggedStories() []stopStory {
	own := func(artist, album, song, id, group string) tagSet {
		tags := delivered(artist, album, song)
		tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"], tags["BARCODE"] = id, group, "4006381333931"
		return tags
	}
	// has is an album of a release as the library has it, by its files or by the
	// nightly pass alone.
	has := func(r *stopRig, how, dir, song, title, id, group string) {
		if how == "none" {
			return
		}
		tags := ripped(song)
		tags["ALBUM"] = title
		if id == rematchRelease {
			// The release's, whichever of its songs has it.
			tags["BARCODE"] = "4006381333931"
		}
		if how == "tagged" {
			tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"] = id, group
		}
		r.put(dir, song, tags)
		r.scan(true)
		if how == "known" {
			r.knownAs(song, id, group)
		}
	}
	first := func(songs ...string) func(*joinRig) reviewCandidateDoc {
		return func(r *joinRig) reviewCandidateDoc { return r.facted(songs...) }
	}
	const another, anotherGroup = "d2000000-0000-4000-8000-000000000002", "ae5b8062-cf71-4293-be4f-000000000004"
	var out []stopStory
	for _, release := range []string{"none", "tagged", "known"} {
		for _, theirs := range []string{"none", "tagged", "known"} {
			for _, with := range []string{"alone", "with one of its release", "with a plain one", "one of two"} {
				for _, album := range []string{"Hits", "Album"} {
					if theirs == "known" && with == "with a plain one" && album == "Hits" {
						// Without its ids nothing tells it from the plain one.
						continue
					}
					by := "Channel"
					if album == "Album" {
						by = "Band"
					}
					songs := []string{"Two"}
					if with != "alone" && with != "one of two" {
						songs = append(songs, "Three")
					}
					out = append(out, stopStory{fmt.Sprintf("tagged, %s, on %q, the release %s, theirs %s", with, album, release, theirs), func(r *stopRig) {
						has(r, release, "Lib/Album", "One", "Album", approvedRelease, approvedGroup)
						has(r, theirs, "Lib/Other", "Bonus", "Other", rematchRelease, rematchGroup)
						r.put("Up", "Two", own(by, album, "Two", rematchRelease, rematchGroup))
						switch with {
						case "with one of its release", "one of two":
							r.put("Up", "Three", own(by, album, "Three", rematchRelease, rematchGroup))
						case "with a plain one":
							r.put("Up", "Three", delivered("Channel", "Hits", "Three"))
						}
						r.scan(true)
					}, songs, first(songs...), theirs == "known"})
				}
			}
		}
		for _, beside := range []string{"Up", "Up/b"} {
			for _, with := range []string{"alone", "with a plain one", "with one of its names"} {
				songs := []string{"Two"}
				if with != "alone" {
					songs = append(songs, "Three")
				}
				out = append(out, stopStory{fmt.Sprintf("a tagged twin, %s, beside one in %q, the release %s", with, beside, release), func(r *stopRig) {
					has(r, release, "Lib/Album", "One", "Album", approvedRelease, approvedGroup)
					r.put("Up", "Two", own("Band", "Album", "Two", another, anotherGroup))
					r.put(beside, "Five", delivered("Band", "Album", "Five"))
					switch with {
					case "with a plain one":
						r.put("Up", "Three", delivered("Channel", "Hits", "Three"))
					case "with one of its names":
						r.put("Up", "Three", delivered("Band", "Album", "Three"))
					}
					r.scan(true)
				}, songs, first(songs...), false})
			}
		}
		for _, other := range []string{"nothing", "another group", "another release of it"} {
			for _, folders := range []bool{false, true} {
				for _, both := range []bool{true, false} {
					songs := []string{"Two", "Three"}
					if !both {
						songs = songs[:1]
					}
					out = append(out, stopStory{fmt.Sprintf("two of one name, the other of %s, folders %t, both %t, the release %s", other, folders, both, release), func(r *stopRig) {
						has(r, release, "Lib/Album", "One", "Album", approvedRelease, approvedGroup)
						dir := func(s string) string {
							if folders {
								return "Band/" + s
							}
							return "Band"
						}
						r.put(dir("Two"), "Two", own("Band", "Band", "Two", rematchRelease, rematchGroup))
						tags := delivered("Band", "Band", "Three")
						switch other {
						case "another group":
							tags = own("Band", "Band", "Three", another, anotherGroup)
						case "another release of it":
							tags = own("Band", "Band", "Three", another, rematchGroup)
						}
						r.put(dir("Three"), "Three", tags)
						r.scan(true)
					}, songs, first(songs...), false})
				}
			}
		}
	}
	return out
}

// Songs whose files name a release of their own, approved to another and taken
// back, are of their own again, in their files and in the library, and stay so.
func TestTaggedSongsGoBackToTheirRelease(t *testing.T) {
	t.Parallel()
	for _, c := range taggedStories() {
		// The nightly pass knows the rip of the release approved, or all of them.
		if !strings.Contains(c.name, cmp.Or(os.Getenv("WAXDECK_STOPS"), "the release known")) {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newStopRig(t)
			c.setup(r)
			before := r.state()
			approved := r.approve(c.cand(r.joinRig), c.songs...)
			as := r.state()
			// Somebody approves it once more, and thinks better of it again.
			said := r.undo(approved)
			approved = r.approve(c.cand(r.joinRig), c.songs...)
			if x := stateDiff(as, r.state(), " held ", "sort"); x != "" && !c.loses {
				t.Errorf("approved again, said %q:\n%s", approved.warnings, x)
			}
			r.scan(true)
			said = append(said, r.undo(approved)...)
			now := r.state()
			if x := stateDiff(before, now, c.skips()...); x != "" {
				t.Errorf("undone, said %q:\n%s", said, x)
			}
			key := "Two file MUSICBRAINZ_ALBUMID"
			if told := strings.Contains(strings.Join(said, "\n"), "release id it had is not back in it"); told != (now[key] != before[key]) {
				t.Errorf("undone, the file names %q of %q, said %q", now[key], before[key], said)
			}
			r.scan(true)
			if x := stateDiff(now, r.state(), " held ", "sort"); x != "" {
				t.Errorf("read again:\n%s", x)
			}
		})
	}
}

// dailyStops are the stories a run without WAXDECK_STOPS takes.
var dailyStops = []string{
	`two songs, library none, on "Hits", folders false`,
	`a pair, one there already, library known, on "", folders true`,
	`tagged, with a plain one, on "Hits", the release known, theirs none`,
}

// The power goes at any write of an approval and of its undo, ahead of the write
// or between the catalog's half of it and the files', and the server is asked again,
// started anew or not: the approval ends as one nothing stopped, and so does the
// undo. WAXDECK_STOPS takes all the stories whose names have what it says, "," for
// all, WAXDECK_STOP=a-b/n those stops, every n-th from one at random, _IN those of an
// approval or an undo alone, and _TWICE has the second try stopped as well.
func TestAStopAtAnyWriteIsMadeGood(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only folder")
	}
	want, only, twice := os.Getenv("WAXDECK_STOPS"), os.Getenv("WAXDECK_STOP_IN"), os.Getenv("WAXDECK_STOP_TWICE") != ""
	from, to, step := 1, 200, 1
	if n, _ := fmt.Sscanf(os.Getenv("WAXDECK_STOP"), "%d-%d/%d", &from, &to, &step); n == 1 {
		to = from
	}
	for _, c := range slices.Concat(stopStories(), taggedStories()) {
		// Half of the stops each way, or all of them both ways.
		ways := []string{"either way"}
		if want == "" && !slices.Contains(dailyStops, c.name) {
			continue
		} else if want != "" {
			ways = []string{"ahead", "between"}
		}
		for _, way := range ways {
			name := c.name + ", " + way
			if !strings.Contains(name, want) {
				continue
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var r *stopRig
				var before, approved map[string]string
				fresh := func() {
					r = newStopRig(t)
					c.setup(r)
					start := r.state()
					d := r.approve(c.cand(r.joinRig), c.songs...)
					approved = r.state()
					r.undo(d)
					before = r.state()
					if x := stateDiff(start, before, c.skips()...); x != "" {
						t.Fatalf("undone:\n%s", x)
					}
				}
				fresh()
				for n := from + rand.IntN(step); n <= to; n += step {
					ahead, dies := way == "ahead" || way == "either way" && n%2 == 0, rand.IntN(2) == 0
					bad, said := false, []string(nil)
					check := func(what string, want map[string]string, skip ...string) map[string]string {
						now := r.state()
						if x := stateDiff(want, now, append(skip, " held ", "sort")...); x != "" {
							bad = true
							t.Errorf("a stop at write %d, ahead %t, started anew %t, %s, said %q:\n%s", n, ahead, dies, what, said, x)
						}
						return now
					}
					// stopped is a decision the power goes in, and in the next try
					// as well, and whether one is to come.
					stopped := func(id, in string, try func() error) (again, whole bool) {
						if only == "" || only == in {
							r.plug.cut(n, ahead)
						}
						err := try()
						whole = !r.plug.went()
						r.back(dies, id)
						if err != nil && n%3 == 0 {
							r.scan(true)
						}
						if e, _ := r.row(id); err != nil && twice && !e.Undone {
							r.plug.cut(1+n*7%40, ahead)
							err = try()
							r.back(!dies, id)
						}
						e, _ := r.row(id)
						return err != nil && !e.Undone, whole
					}
					id := r.entry(c.cand(r.joinRig), c.songs...)
					approve := func() error {
						_, err := r.tryApprove(id)
						return err
					}
					again, whole := stopped(id, "approve", approve)
					if again {
						r.must(approve())
					}
					// Beside songs of its new names a song's file fills in what the
					// album has none of, whenever it is read.
					check("approved", approved, "album barcode")
					if n%2 == 0 {
						r.scan(true)
					}
					undo := func() (err error) {
						said, err = r.tryUndo(decided{id: id})
						return err
					}
					again, whole2 := stopped(id, "undo", undo)
					if again {
						r.must(undo())
					}
					now := check("undone", before)
					r.scan(true)
					check("undone and read again", now)
					if whole && whole2 {
						t.Logf("%d writes", n)
						return
					}
					if bad && n < to {
						fresh()
					}
				}
			})
		}
	}
}
