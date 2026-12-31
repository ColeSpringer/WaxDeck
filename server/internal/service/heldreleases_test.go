package service

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/query"
	"github.com/colespringer/waxbin/waxerr"
)

// heldUUID is the n-th made-up MusicBrainz id of a kind.
func heldUUID(kind, n int) string { return fmt.Sprintf("%08d-0000-4000-8000-%012d", kind, n) }

// sameHeld fails unless two maps say the same, in whatever order they came by it.
func sameHeld(t *testing.T, when string, got, want *heldMap) {
	t.Helper()
	pids := func(a, b []model.PID) bool {
		return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
	}
	switch {
	case !maps.Equal(got.albums, want.albums):
		for pid, a := range want.albums {
			if got.albums[pid] != a {
				t.Logf("album %s is %+v, the map says %+v", pid, a, got.albums[pid])
			}
		}
		t.Fatalf("%s: the map has %d albums, the catalog %d, and they differ", when, len(got.albums), len(want.albums))
	case !maps.Equal(got.groups, want.groups):
		t.Fatalf("%s: the map's groups are %v, the catalog's %v", when, got.groups, want.groups)
	case !maps.Equal(got.artists, want.artists):
		t.Fatalf("%s: the map's artists are %v, the catalog's %v", when, got.artists, want.artists)
	case !maps.EqualFunc(got.byRelease, want.byRelease, pids), !maps.EqualFunc(got.byGroupID, want.byGroupID, pids),
		!maps.EqualFunc(got.members, want.members, pids), !maps.EqualFunc(got.byArtist, want.byArtist, pids):
		t.Fatalf("%s: what holds each id differs:\n%v\n%v\n%v\n%v", when, got.byRelease, want.byRelease, got.members, want.members)
	}
}

// heldRig is a server over a library that takes imports and one that is only
// scanned, which a test puts files in.
type heldRig struct {
	ctx         context.Context
	svc         *Library
	uc          *UserCtx
	main, other string
}

func openHeldRig(t *testing.T, with func(*Config)) heldRig {
	t.Helper()
	var r heldRig
	r.main, r.other = t.TempDir(), t.TempDir()
	r.ctx, r.svc, r.uc = openEnrichFixture(t, func(c *Config) {
		c.Roots = []Root{{Name: "lib", Path: r.main, Managed: true}, {Name: "other", Path: r.other}}
		if with != nil {
			with(c)
		}
	})
	return r
}

// put places a file of its own audio under dir.
func (r heldRig) put(t *testing.T, dir, name string, tags map[string]string) {
	t.Helper()
	src := flacTagged(t, name, tags)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(src, filepath.Join(dir, name+".flac")); err != nil {
		t.Fatal(err)
	}
}

// cover gives a folder's albums a cover.
func (r heldRig) cover(t *testing.T, dir string, seed uint8) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "cover.png"), thumbnailPNG(t, seed), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (r heldRig) scan(t *testing.T, force bool) {
	t.Helper()
	if _, err := r.svc.lib.Scan(r.ctx, waxbin.ScanRequest{Force: force, ReResolve: force}); err != nil {
		t.Fatal(err)
	}
}

// follows checks the followed map against one read whole.
func (r heldRig) follows(t *testing.T, when string) {
	t.Helper()
	var whole heldReleases
	if err := r.svc.Reads.buildHeld(r.ctx, &whole, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Reads.withHeld(r.ctx, func(m *heldMap) { sameHeld(t, when, m, whole.m) }); err != nil {
		t.Fatal(err)
	}
}

// The map follows what people do to a library, looked at after each thing or
// only now and then.
func TestTheMapOfHeldReleasesStaysTrue(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, func(c *Config) { c.Roots[1].Managed = true })
	rng := rand.New(rand.NewPCG(4, 3))
	n := 0
	add := func() {
		n++
		tags := map[string]string{
			"TITLE": fmt.Sprintf("Song %d", n), "ARTIST": fmt.Sprintf("Artist %d", rng.IntN(4)), "ALBUM": fmt.Sprintf("Album %d", rng.IntN(6)),
			"DATE": fmt.Sprint(1960 + rng.IntN(60)),
		}
		tags["ALBUMARTIST"] = tags["ARTIST"]
		if rng.IntN(3) > 0 {
			tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"] = heldUUID(4, rng.IntN(8)), heldUUID(3, rng.IntN(5))
		}
		folder := rng.IntN(10)
		dir := filepath.Join([]string{r.main, r.other}[folder%2], fmt.Sprint(folder))
		r.put(t, dir, fmt.Sprintf("s%03d", n), tags)
		r.cover(t, dir, uint8(folder))
	}
	for range 14 {
		add()
	}
	r.scan(t, false)
	pick := func() *model.ItemView {
		items, err := r.svc.lib.Query(r.ctx, visibleTracks().OrderBy("title", false).Build(), "")
		if err != nil {
			t.Fatal(err)
		}
		return items[rng.IntN(len(items))]
	}
	setID := func(et model.MergeEntity, of func(*model.ItemView) model.PID, kind, most int) func() error {
		return func() error {
			_, err := r.svc.lib.EditEntity(r.ctx, et, of(pick()), map[string]string{"mbid": []string{"", heldUUID(kind, rng.IntN(most))}[rng.IntN(2)]},
				waxbin.EntityEditOptions{Force: true, WriteBack: rng.IntN(2) == 0})
			return err
		}
	}
	album := func(it *model.ItemView) model.PID { return it.AlbumPID }
	group := func(it *model.ItemView) model.PID { return it.ReleaseGroupPID }
	merge := func(et model.MergeEntity, of func(*model.ItemView) model.PID) func() error {
		return func() error {
			_, err := r.svc.lib.Merge(r.ctx, et, of(pick()), of(pick()))
			return err
		}
	}
	steps := []func() error{
		func() error { add(); add(); r.scan(t, false); return nil },
		func() error { r.scan(t, true); return nil },
		func() error { // an approval's fields
			_, err := r.svc.lib.EditItemsFields(r.ctx, []model.ItemFieldEdit{{ItemPID: pick().PID, Fields: map[string]string{
				"album": fmt.Sprintf("Album %d", rng.IntN(6)), "album_artist": fmt.Sprintf("Artist %d", rng.IntN(4)), "year": fmt.Sprint(1960 + rng.IntN(60)),
			}}}, waxbin.EditOptions{Lock: model.LockOn, Force: true, WriteBack: rng.IntN(2) == 0})
			return err
		},
		setID(model.MergeAlbum, album, 4, 8),
		setID(model.MergeReleaseGroup, group, 3, 5),
		merge(model.MergeAlbum, album),
		merge(model.MergeReleaseGroup, group),
		merge(model.MergeArtist, func(it *model.ItemView) model.PID { return it.ArtistPID }),
		func() error {
			_, err := r.svc.lib.RenameEntity(r.ctx, model.MergeAlbum, pick().AlbumPID, map[string]string{"album": fmt.Sprintf("Album %d", rng.IntN(6))}, waxbin.RenameOptions{Force: true})
			return err
		},
		func() error {
			_, err := r.svc.lib.Detach(r.ctx, pick().PID, waxbin.DetachOptions{WriteBack: true})
			return err
		},
		func() error {
			_, err := r.svc.lib.Organize(r.ctx, query.New(query.EntityItems).WhereNode(query.Cond{Field: "pid", Op: query.OpIs, Value: string(pick().PID)}).Build(), waxbin.OrganizeOptions{})
			return err
		},
		func() error {
			plan, err := r.svc.lib.PlanDeletePIDs(r.ctx, []model.PID{pick().PID}, []model.DeleteMode{model.DeleteTrash, model.DeletePermanent}[rng.IntN(2)])
			if err != nil {
				return err
			}
			_, err = r.svc.lib.ApplyDelete(r.ctx, plan)
			return err
		},
	}
	did := 0
	for look := range 40 {
		for range 1 + rng.IntN(1+look%8) {
			if steps[rng.IntN(len(steps))]() == nil {
				did++
			}
		}
		r.follows(t, fmt.Sprintf("look %d", look))
	}
	if did < 50 {
		t.Errorf("only %d of the steps did anything", did)
	}
	t.Logf("%d steps", did)
}

// Two release groups merged move the albums of the one, and the log says nothing
// of those with a cover of their own.
func TestTheMapOfHeldReleasesFollowsMergedGroups(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	r.put(t, filepath.Join(r.main, "one"), "one", onAlbum("One", "First", 1, heldR1, heldG1))
	r.put(t, filepath.Join(r.main, "two"), "two", onAlbum("Two", "Second", 1, heldR2, heldG2))
	r.cover(t, filepath.Join(r.main, "one"), 1)
	r.cover(t, filepath.Join(r.main, "two"), 2)
	r.scan(t, false)
	r.follows(t, "the first look")
	if _, err := r.svc.lib.Merge(r.ctx, model.MergeReleaseGroup, r.titled(t, "One").ReleaseGroupPID, r.titled(t, "Two").ReleaseGroupPID); err != nil {
		t.Fatal(err)
	}
	r.follows(t, "the groups merged")
}

// A log the map cannot follow has it read whole, and a look that fails says so
// and leaves the map as it was.
func TestTheMapOfHeldReleasesReadsAnewWhatItCannotFollow(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	r.put(t, r.main, "one", map[string]string{"TITLE": "One", "ARTIST": "Band", "ALBUM": "First", "MUSICBRAINZ_ALBUMID": heldUUID(4, 1)})
	r.scan(t, false)
	r.follows(t, "the first look")
	add := func(name string, id int) {
		t.Helper()
		r.put(t, filepath.Join(r.main, name), name, map[string]string{"TITLE": name, "ARTIST": "Band", "ALBUM": name, "MUSICBRAINZ_ALBUMID": heldUUID(4, id)})
		r.scan(t, false)
	}
	hook := &r.svc.Reads.trackFacts.changesHook
	add("two", 2)
	*hook = func(context.Context, int64) ([]model.Change, error) {
		return nil, waxerr.New(waxerr.CodeNotFound, "test", "pruned")
	}
	r.follows(t, "a pruned log")

	add("three", 3)
	*hook = func(context.Context, int64) ([]model.Change, error) { return nil, context.DeadlineExceeded }
	if err := r.svc.Reads.withHeld(r.ctx, func(*heldMap) { t.Error("a look that failed answered") }); err == nil {
		t.Error("a look that failed says nothing of it")
	}
	*hook = nil
	r.follows(t, "the look after one that failed")
}

// albumHolding tells an album of the library asked for from one of another, and
// takes one whose every song is in the trash for any.
func TestTheAlbumOfALibraryThatHoldsARelease(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	r.put(t, r.main, "one", map[string]string{"TITLE": "One", "ARTIST": "Band", "ALBUM": "First", "MUSICBRAINZ_ALBUMID": heldUUID(4, 1)})
	r.scan(t, false)
	libs := r.libraries(t)
	one := r.titled(t, "One")
	holding := func(lib, id string) model.PID {
		t.Helper()
		pid, err := r.svc.Reads.albumHolding(r.ctx, libs[lib], id)
		if err != nil {
			t.Fatal(err)
		}
		return pid
	}
	if got := holding("lib", heldUUID(4, 1)); got != one.AlbumPID {
		t.Errorf("the album holding the release = %q, want %q", got, one.AlbumPID)
	}
	if got := holding("other", heldUUID(4, 1)); got != "" {
		t.Errorf("another library is told of album %q", got)
	}
	if got := holding("lib", heldUUID(4, 9)); got != "" {
		t.Errorf("album %q holds a release nothing holds", got)
	}

	// A song of the release in the other library puts the album there too.
	r.put(t, r.other, "two", map[string]string{"TITLE": "Two", "ARTIST": "Band", "ALBUM": "First", "MUSICBRAINZ_ALBUMID": heldUUID(4, 1)})
	r.scan(t, false)
	if got := holding("other", heldUUID(4, 1)); got == "" || got != r.titled(t, "Two").AlbumPID {
		t.Errorf("the album in the other library = %q, want %q", got, r.titled(t, "Two").AlbumPID)
	}

	r.trash(t, "One")
	r.trash(t, "Two")
	if got := holding("lib", heldUUID(4, 1)); got != one.AlbumPID {
		t.Errorf("with its songs in the trash the album is %q, want %q", got, one.AlbumPID)
	}
}

// libraries is the rig's libraries by name.
func (r heldRig) libraries(t *testing.T) map[string]model.PID {
	t.Helper()
	libs, err := r.svc.lib.Libraries(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]model.PID{}
	for _, l := range libs {
		switch l.DisplayRoot {
		case r.main:
			out["lib"] = l.PID
		case r.other:
			out["other"] = l.PID
		}
	}
	return out
}

// titled is the one track of a title.
func (r heldRig) titled(t *testing.T, title string) *model.ItemView {
	t.Helper()
	items, err := r.svc.lib.Query(r.ctx, visibleTracks().Where("title", query.OpIs, title).Build(), "")
	if err != nil || len(items) != 1 {
		t.Fatalf("%d tracks titled %q (%v), want one", len(items), title, err)
	}
	return items[0]
}

func (r heldRig) trash(t *testing.T, title string) {
	t.Helper()
	plan, err := r.svc.lib.PlanDeletePIDs(r.ctx, []model.PID{r.titled(t, title).PID}, model.DeleteTrash)
	if err == nil {
		_, err = r.svc.lib.ApplyDelete(r.ctx, plan)
	}
	if err != nil {
		t.Fatal(err)
	}
}
