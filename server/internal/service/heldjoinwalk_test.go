package service

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"
)

// walkSeeds is how many random runs each walk makes.
// WAXDECK_JOIN_SEEDS asks for more, WAXDECK_JOIN_SEED for one of them alone.
const walkSeeds = 16

// A library over some weeks, at random: the owner's copy of an album in one
// place or another, recorded by an approval, by the nightly pass or by its files'
// tags, or no copy at all, and songs of it that arrive from channels and uploads under all sorts of
// names. They are approved in any order, alone or together, moved into place or
// not, some with a file that takes no ids, the server stops here and there, and
// everything is read anew after each step. Then they are taken back in any order.
// After each, the song is off the album with nothing of the release in its file,
// and the album is what it was.
func TestSongsJoinAndLeaveAnAlbum(t *testing.T) {
	t.Parallel()
	eachWalk(t, walkJoins)
}

// eachWalk makes the random runs of walk, and those of told, which each found
// something the first ones do not come by.
func eachWalk(t *testing.T, walk func(*testing.T, *rand.Rand), told ...uint64) {
	first, n := uint64(1), uint64(walkSeeds)
	if s, err := strconv.ParseUint(os.Getenv("WAXDECK_JOIN_SEEDS"), 10, 64); err == nil {
		n = s
	}
	if s, err := strconv.ParseUint(os.Getenv("WAXDECK_JOIN_SEED"), 10, 64); err == nil {
		first, n, told = s, 1, nil
	}
	seeds := told
	for seed := first; seed < first+n; seed++ {
		if !slices.Contains(seeds, seed) {
			seeds = append(seeds, seed)
		}
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			walk(t, rand.New(rand.NewPCG(seed, 0)))
		})
	}
}

func walkJoins(t *testing.T, rnd *rand.Rand) {
	r := newJoinRig(t)
	pick := func(of ...string) string { return of[rnd.IntN(len(of))] }
	half := func() bool { return rnd.IntN(2) == 0 }
	logf := func(format string, args ...any) { t.Logf(format, args...) }

	// The library's own copy, if it has one.
	how := heldHow{place: pick(append([]string{"nowhere"}, joinPlaces...)...)}
	how.byPass = how.place != "by id" && half()
	none, gone := how.place == "nowhere", rnd.IntN(4) == 0
	if gone && how.place != "by id" && !none {
		// A song of it whose file somebody deletes, which keeps the ids out of no
		// other file.
		how.byPass = true
		r.put(map[string]string{"in place": "Band/Album (2001)", "elsewhere": "First Channel/Album"}[how.place], "Gone", ripped("Gone"))
	} else {
		gone = false
	}
	more := tagSet{}
	if half() {
		more["LABEL"] = "Own Label"
	}
	if half() {
		more["ALBUM"] = "Album (Remastered)"
		if gone {
			delete(more, "ALBUM")
		}
	}
	// The nightly pass knows it on a server that writes no tags: its files name
	// nothing, and nothing may write them.
	silent := !none && !gone && how.place != "by id" && rnd.IntN(3) == 0
	out := silent
	var album model.PID
	switch {
	case silent:
		dir := map[string]string{"in place": "Band/Album (2001)", "elsewhere": "First Channel/Album"}[how.place]
		r.owned(dir, more, "One")
		r.scan(false)
		album = r.known("One")
	case !none:
		album = r.held(how, more)
	}
	if half() && !out && !none {
		r.setFacts(model.MergeAlbum, album, tagSet{"barcode": "602537347377", "country": "GB"}, half(), model.SourceEnrichment)
	}
	if gone {
		r.must(os.Remove(string(r.item("Gone").Path)))
	}
	logf("held %+v, tags %v, gone %t, silent %t", how, more, gone, silent)

	// What arrives.
	songs := []string{"Two", "Three", "Four"}
	title, label := map[string]string{}, map[string]string{}
	for _, s := range songs {
		var tags tagSet
		switch pick("channel", "topic", "none") {
		case "channel":
			tags = delivered(pick("Channel", "Other Channel"), "Channel Hits", s)
		case "topic":
			if tags = delivered("Band", "Album", s); out || none {
				// With no id in its file a song of those names is where its folder
				// has it, whatever was approved, and several delivered on one album
				// keep the ids off it.
				tags = delivered("Channel", "", s)
			}
		default:
			tags = delivered("Channel", "", s)
		}
		if rnd.IntN(3) == 0 {
			tags["LABEL"] = pick("Own Label", "Channel Records")
		}
		title[s], label[s] = tags["ALBUM"], tags["LABEL"]
		dir := pick("Channel/Uploads", "Channel/Uploads", "Upload/"+s)
		logf("%s by %s on %q in %s, label %q", s, tags["ARTIST"], tags["ALBUM"], dir, tags["LABEL"])
		r.put(dir, s, tags)
	}
	r.scan(true)
	for _, s := range songs {
		if !none && r.album(s) == album {
			t.Skipf("%s is the album's by its own names and folder", s)
		}
	}

	// step runs do, stopping it now and then ahead of a write and asking again.
	step := func(what string, do func() error) {
		if stop := rnd.IntN(12); stop < 6 {
			steps := r.stopAfter(stop)
			err := do()
			r.goOn()
			r.scan(true)
			if err == nil {
				return
			}
			logf("%s stopped ahead of write %d", what, *steps)
		}
		if err := do(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		r.scan(true)
	}

	want, before, bare, theirs, owed := map[string]bool{}, "", map[string]string{}, map[string]string{}, map[string][]string{}
	if !none {
		want["One"], before, theirs = true, r.whole(album), r.bytes("One")
	}
	for _, s := range songs {
		want[s] = false
	}
	if !none {
		r.on("before", album, want)
	}
	type entry struct {
		d     decided
		songs []string
	}
	var open []entry
	order := slices.Clone(songs)
	rnd.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	for len(order) > 0 {
		n := 1 + rnd.IntN(2)
		on := order[:min(n, len(order))]
		order = order[len(on):]
		for _, s := range on {
			bare[s], owed[s] = r.said(s, joinedNames)+r.said(s, joinedFacts[2:]), r.owes(s)
		}
		e := entry{d: decided{id: r.entry(r.release(on...), on...)}, songs: on}
		logf("approve %v", on)
		step(fmt.Sprintf("approving %v", on), func() error { _, err := r.tryApprove(e.d.id); return err })
		if album == "" {
			album = r.album(on[0])
			before = r.whole(album)
		}
		for _, s := range on {
			want[s] = true
		}
		r.on(fmt.Sprintf("%v approved", on), album, want)
		if got := r.whole(album); got != before {
			t.Fatalf("%v approved, the album reads\n%swant\n%s", on, got, before)
		}
		for _, s := range on {
			if got := r.file(s, tag.MBReleaseID); (got == approvedRelease) == out {
				t.Errorf("%s's file names the release %q", s, got)
			}
		}
		r.untouched(fmt.Sprintf("%v approved", on), theirs)
		r.inSync(fmt.Sprintf("%v approved", on), on...)
		open = append(open, e)
		if half() && !out && title["Two"] != "Album" && title["Three"] != "Album" && title["Four"] != "Album" {
			// Beside the album a song delivered under its names is its own.
			logf("move %v", on)
			r.move(on...)
			r.on(fmt.Sprintf("%v moved", on), album, want)
		}
	}
	rnd.Shuffle(len(open), func(i, j int) { open[i], open[j] = open[j], open[i] })
	for i, e := range open {
		logf("undo %v", e.songs)
		step(fmt.Sprintf("undoing %v", e.songs), func() error { _, err := r.tryUndo(e.d); return err })
		for _, s := range e.songs {
			want[s] = false
		}
		if last := none && i == len(open)-1; last {
			// They are the album it was before the first of them.
			for _, s := range e.songs {
				if it := r.item(s); it.AlbumMBID != "" || it.ReleaseGroupMBID != "" {
					t.Errorf("%s undone, its album is recorded as %q of group %q", s, it.AlbumMBID, it.ReleaseGroupMBID)
				}
			}
		} else if r.on(fmt.Sprintf("%v undone", e.songs), album, want); r.whole(album) != before {
			// An album made of a download has the label of its first song, which
			// may go with the last that names it.
			less := before
			for _, s := range e.songs {
				if said := label[s]; none && said != "" && !slices.ContainsFunc(songs, func(o string) bool { return want[o] && label[o] == said }) {
					less = strings.Replace(less, fmt.Sprintf("album.label %q", said), `album.label ""`, 1)
				}
			}
			if got := r.whole(album); got != less {
				t.Fatalf("%v undone, the album reads\n%swant\n%s", e.songs, got, before)
			}
		}
		r.untouched(fmt.Sprintf("%v undone", e.songs), theirs)
		for _, s := range e.songs {
			// One of the names of the album's group is owed the id of that as it comes.
			if got := r.owes(s); !slices.Equal(got, owed[s]) {
				t.Errorf("%s undone, its file owes %v, want %v", s, got, owed[s])
			}
			if got := r.said(s, joinedNames) + r.said(s, joinedFacts[2:]); got != bare[s] {
				t.Errorf("%s undone, its file says\n%swant\n%s", s, got, bare[s])
			}
			if got := r.file(s, tag.MBReleaseID); got != "" {
				t.Errorf("%s undone, its file names the release %q", s, got)
			}
		}
	}
	for _, s := range slices.Sorted(maps.Keys(bare)) {
		// The album's own release group, where the song's names put it there.
		if got := r.file(s, tag.MBReleaseGroupID); got != "" && title[s] != "Album" {
			t.Errorf("all undone, %s's file names the group %q", s, got)
		}
	}
}

// The same weeks at random with a second thing happening to a song: the library
// has the album, another pressing of it, both or neither, songs are approved to
// one release and then to another, alone or in entries that overlap, some with a
// song on the release already, and between it all a person types over a song,
// moves it, moves it and back, or throws it away and restores it. The approvals
// are taken back in whatever order the server allows. After each step the
// library's own files are what they were, byte for byte. After each undo a song
// is on the release its last standing approval gave it or, with none, says what
// it did as it came, but for what somebody typed.
func TestSongsGoFromReleaseToRelease(t *testing.T) {
	t.Parallel()
	eachWalk(t, walkReleases, 39, 69, 182, 245, 268)
}

func walkReleases(t *testing.T, rnd *rand.Rand) {
	r := newJoinRig(t)
	pick := func(of ...string) string { return of[rnd.IntN(len(of))] }
	half := func() bool { return rnd.IntN(2) == 0 }
	logf := func(format string, args ...any) { t.Helper(); t.Logf(format, args...) }

	// Two pressings of one title lie in one folder once they are moved into
	// place, and share their album there.
	pressing := pick("Album", "Album (Deluxe)", "Album (Deluxe)")
	another := func(id, group, title, label string) func(songs ...string) reviewCandidateDoc {
		return func(songs ...string) reviewCandidateDoc {
			c := r.facted(songs...)
			c.MBID, c.ReleaseGroupMBID, c.Title, c.Label, c.Barcode, c.CatalogNumber, c.Country = id, group, title, label, "075678164125", "CAT 2", "US"
			return c
		}
	}
	releases := []func(songs ...string) reviewCandidateDoc{
		r.facted, another(rematchRelease, approvedGroup, pressing, "Another Label"), another(thirdRelease, rematchGroup, "Other", "A Third Label"),
	}
	title := []string{"Album", pressing, "Other"}

	// What the library has, with all its release says of it: an approval fills in
	// nothing.
	var own []string
	has := func(n string, album model.PID) {
		c := releases[map[string]int{"One": 0, "Bonus": 1}[n]](n)
		r.setFacts(model.MergeAlbum, album, tagSet{"barcode": c.Barcode, "label": c.Label, "catalog_number": c.CatalogNumber, "country": c.Country, "media": "CD"}, half(), model.SourceEnrichment)
		own = append(own, n)
		logf("the library has %s of %q", n, c.Title)
	}
	if half() {
		has("One", r.held(heldHow{place: pick(joinPlaces...), byPass: half()}))
	}
	if half() {
		r.owned("CDs/"+pressing, tagSet{"ALBUM": pressing, "MUSICBRAINZ_ALBUMID": rematchRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}, "Bonus")
		r.scan(true)
		has("Bonus", r.album("Bonus"))
	}

	songs := []string{"Two", "Three", "Four", "Five"}
	together := half()
	for _, s := range songs {
		tags := delivered(pick("Channel", "Channel", "Other Channel"), pick("", "Hits", "Hits", "Mix"), s)
		if rnd.IntN(3) == 0 {
			tags["LABEL"] = pick("Own Label", "Channel Records")
		}
		dir := "Channel/Uploads"
		if !together {
			dir = "Upload/" + pick("a", "b", s)
		}
		logf("%s by %s on %q in %s, label %q", s, tags["ARTIST"], tags["ALBUM"], dir, tags["LABEL"])
		r.put(dir, s, tags)
	}
	r.scan(true)

	// typed is the tags of each song somebody typed, and given those they gave
	// another album.
	typed, given := map[string][]tag.Key{}, map[string]bool{}
	says := func(s string) string {
		keys := slices.DeleteFunc(slices.Concat(joinedNames, joinedFacts), func(k tag.Key) bool { return slices.Contains(typed[s], k) })
		return r.said(s, keys)
	}
	came := map[string]string{}
	for _, s := range songs {
		came[s] = r.tags(s)
	}
	asItCame := func(s string) string {
		var out strings.Builder
		for line := range strings.Lines(came[s]) {
			if k, _, _ := strings.Cut(line, "="); !slices.Contains(typed[s], tag.Key(k)) {
				out.WriteString(line)
			}
		}
		return out.String()
	}
	theirs, albums := r.bytes(own...), map[string]string{}
	// Whom an album is by goes with what somebody typed over a song on it.
	by := regexp.MustCompile(` by \w*`)
	reads := func(n string) string { return by.ReplaceAllString(r.whole(r.album(n)), "") }
	for _, n := range own {
		albums[n] = reads(n)
	}
	ownAsItWas := func(when string) {
		t.Helper()
		r.untouched(when, theirs)
		for _, n := range own {
			if got := reads(n); got != albums[n] {
				t.Errorf("%s, %s's album reads\n%swant\n%s", when, n, got, albums[n])
			}
		}
	}

	type entry struct {
		d       decided
		songs   []string
		release int
	}
	var open []entry
	// last is the standing approval a song had last.
	last := func(s string) int {
		for i := len(open) - 1; i >= 0; i-- {
			if slices.Contains(open[i].songs, s) {
				return i
			}
		}
		return -1
	}
	// step runs do, stopping it now and then ahead of a write and asking again.
	step := func(what string, do func() error) error {
		if rnd.IntN(4) == 0 {
			stop := rnd.IntN(8)
			r.stopAfter(stop)
			err := do()
			r.goOn()
			if err == nil || KindOf(err) == KindConflict {
				return err
			}
			logf("%s stopped ahead of write %d", what, stop)
			if half() {
				r.scan(true)
			}
		}
		return do()
	}
	// stands checks where a song is by its last standing approval, just made or
	// not: somebody can have given it another album since.
	stands := func(when, s string, just bool) {
		t.Helper()
		i := last(s)
		if i < 0 {
			if got, want := says(s), asItCame(s); got != want {
				t.Errorf("%s, %s's file says\n%swant\n%s", when, s, got, want)
			}
			if it := r.item(s); it.AlbumMBID != "" {
				t.Errorf("%s, %s is on %q recorded as %s", when, s, it.Album, it.AlbumMBID)
			}
			return
		}
		e := open[i]
		if given[s] && !just || pressing == "Album" && title[e.release] == pressing {
			return
		}
		id := releases[e.release](s).MBID
		if it := r.item(s); it.AlbumMBID != id || r.file(s, tag.MBReleaseID) != id {
			t.Errorf("%s, %s is on %q recorded as %q, and its file says\n%swant the release %s", when, s, it.Album, it.AlbumMBID, r.tags(s), id)
		}
		for _, n := range own {
			if o := r.item(n); o.AlbumMBID == id && o.AlbumPID != r.album(s) {
				t.Errorf("%s, %s is not on the library's album of its release", when, s)
			}
		}
	}
	undo := func(i int) {
		t.Helper()
		e := open[i]
		what := fmt.Sprintf("undoing %v of %q", e.songs, title[e.release])
		logf("%s", what)
		others, later := map[string]string{}, false
		for _, s := range songs {
			if !slices.Contains(e.songs, s) {
				others[s] = r.tags(s)
			} else {
				later = later || last(s) > i
			}
		}
		err := step(what, func() error {
			said, err := r.tryUndo(e.d)
			if err == nil {
				// A group's id goes into all of its files or none, the library's too.
				r.quiet(what, slices.DeleteFunc(said, func(w string) bool { return strings.HasSuffix(w, "as other files of the release group name none") }))
			}
			return err
		})
		if KindOf(err) == KindConflict && later {
			logf("refused, as a later approval has a song of it")
			return
		}
		if err != nil || later {
			t.Fatalf("%s, under a later one %t: %v", what, later, err)
		}
		open = slices.Delete(open, i, i+1)
		for _, when := range []string{what, what + ", read again"} {
			for s, was := range others {
				if got := r.tags(s); got != was {
					t.Errorf("%s, %s's file says\n%swant\n%s", when, s, got, was)
				}
			}
			for _, s := range songs {
				stands(when, s, false)
			}
			ownAsItWas(when)
			r.inSync(when, songs...)
			if t.Failed() {
				t.FailNow()
			}
			r.scan(true)
		}
	}

	for range 5 + rnd.IntN(8) {
		s := pick(songs...)
		switch k := rnd.IntN(14); {
		case k < 6:
			on := slices.DeleteFunc(slices.Clone(songs), func(string) bool { return rnd.IntN(3) > 0 })
			if len(on) == 0 {
				continue
			}
			e := entry{songs: on, release: rnd.IntN(3)}
			what := fmt.Sprintf("approving %v to %q", on, title[e.release])
			logf("%s", what)
			e.d.id = r.entry(releases[e.release](on...), on...)
			if err := step(what, func() error { _, err := r.tryApprove(e.d.id); return err }); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			open = append(open, e)
			for _, s := range songs {
				stands(what, s, slices.Contains(on, s))
			}
			ownAsItWas(what)
			r.inSync(what, songs...)
		case k < 9 && len(open) > 0:
			undo(rnd.IntN(len(open)))
		case k == 9:
			on := []string{s, pick(songs...)}
			logf("move %v", on)
			r.move(on...)
		case k == 10:
			logf("move %s and back", s)
			r.moveAndBack(s)
		case k == 11:
			logf("throw %s away and restore it", s)
			r.trashAndRestore(s, half())
		case k == 12:
			field := pick("title", "track_no", "artist")
			value := map[string]string{"title": "Typed " + s, "track_no": "77", "artist": "Band feat. Guest"}[field]
			logf("type the %s of %s", field, s)
			typed[s] = append(typed[s], map[string]tag.Key{"title": tag.Title, "track_no": "TRACKNUMBER", "artist": tag.Artist}[field])
			_, err := r.svc.Editor.EditItemMetadata(r.ctx, r.uc, itemAPIPID(r.item(s)), tagSet{field: value}, MetadataEditParams{WriteBack: true, Lock: half(), Force: true})
			r.must(err)
		case k == 13:
			logf("give %s an album", s)
			typed[s], given[s] = append(typed[s], tag.Album, tag.AlbumArtist), true
			_, err := r.svc.Editor.EditItemMetadata(r.ctx, r.uc, itemAPIPID(r.item(s)), tagSet{"album": "Singles", "album_artist": pick("Band", "Somebody")}, MetadataEditParams{WriteBack: true, Lock: half(), Force: true})
			r.must(err)
		}
		if half() {
			r.scan(true)
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	for len(open) > 0 {
		undo(len(open) - 1)
	}
	folds, err := r.svc.Reads.allEntityFolds(r.ctx, model.MergeAlbum)
	r.must(err)
	for _, f := range folds {
		for _, n := range own {
			if f.EntityPID == r.album(n) {
				t.Errorf("all undone, %q in %q leads to %s's album still", f.Name, f.Folder, n)
			}
		}
	}
}

// moveAndBack is "Move into place" of a song and its undo.
func (r *joinRig) moveAndBack(song string) {
	r.t.Helper()
	rep, err := r.svc.Health.ApplyOrganize(r.ctx, r.uc, "", []string{itemAPIPID(r.item(song))})
	r.must(err)
	if rep.JobPID == "" {
		return
	}
	_, err = r.svc.Health.UndoOrganize(r.ctx, r.uc, rep.JobPID)
	r.must(err)
}

// trashAndRestore moves a song's file to the trash and restores it, with a scan
// between or none.
func (r *joinRig) trashAndRestore(song string, scanned bool) {
	r.t.Helper()
	_, err := r.svc.Tools.DeleteItems(r.ctx, r.uc, []string{itemAPIPID(r.item(song))}, "trash", false)
	r.must(err)
	if scanned {
		r.scan(true)
	}
	entries, err := r.svc.Tools.TrashEntries(r.ctx, r.uc, false, 50)
	r.must(err)
	for _, e := range entries {
		r.must(r.svc.Tools.RestoreTrashEntry(r.ctx, r.uc, e.ID))
	}
}

// A folder of a Topic channel's songs under the release's own names, and one
// song of another channel, over some days at random: they arrive in turn and are
// approved one by one, in bulks and again, while files go away and come back,
// songs are moved into place, everything is read anew, the server stops, and
// approvals are taken back. The library has a rip that names the release, one
// that names nothing, or none. The rip's files stay what they are to the byte,
// and a waiting song's says what it did as it came. With every file there and
// every song approved, one that had left the album matched again, they are all on
// one album with the ids in each file, wherever they are moved. All taken back,
// each file is as it came and the album is what it was.
func TestAFoldersSongsShareTheirRelease(t *testing.T) {
	t.Parallel()
	eachWalk(t, walkFolder)
}

func walkFolder(t *testing.T, rnd *rand.Rand) {
	r := newJoinRig(t)
	pick := func(of ...string) string { return of[rnd.IntN(len(of))] }
	half := func() bool { return rnd.IntN(2) == 0 }
	some := func(of []string) []string {
		return slices.DeleteFunc(slices.Clone(of), func(string) bool { return half() })
	}
	logf := func(format string, args ...any) { t.Helper(); t.Logf(format, args...) }

	// MusicBrainz has the edition's label and barcode, or not.
	release := r.facted
	if rnd.IntN(3) == 0 {
		release = r.release
	}
	library := pick("none", "none", "named", "silent")
	var own []string
	var album model.PID
	before, dir := "", ""
	if library != "none" {
		own = []string{"One", "Bonus"}
		dir = pick("CDs/Band/Album", "Band/Album (2001)")
		r.owned(dir, map[string]tagSet{"named": releaseIDs}[library], own...)
		r.scan(true)
		if album = r.album("One"); library == "silent" {
			r.known("One")
		}
		r.scan(true)
		// With all the release says of it, an approval fills in nothing.
		c := r.facted("One")
		for _, e := range unowedEdits(map[string]entityFact{
			"barcode": {Value: c.Barcode, Source: model.SourceEnrichment, Provider: reviewMatchProvider}, "label": {Value: c.Label, Source: model.SourceEnrichment, Provider: reviewMatchProvider},
			"catalog_number": {Value: c.CatalogNumber, Source: model.SourceEnrichment, Provider: reviewMatchProvider}, "country": {Value: c.Country, Source: model.SourceEnrichment, Provider: reviewMatchProvider},
			"media": {Value: "CD", Source: model.SourceEnrichment, Provider: reviewMatchProvider},
		}) {
			_, err := r.svc.lib.EditEntity(r.ctx, model.MergeAlbum, album, e.fields, e.opts)
			r.must(err)
		}
		before = r.whole(album)
	}
	logf("the library's rip: %s, the release has a label %t", library, release("One").Label != "")
	theirs := r.bytes(own...)

	coming, here := []string{"Two", "Three", "Four", "Late", "Five"}, []string{}
	rnd.Shuffle(len(coming), func(i, j int) { coming[i], coming[j] = coming[j], coming[i] })
	came := map[string]string{}
	arrive := func() {
		n := coming[0]
		coming = coming[1:]
		dir, tags := "Band Topic/Album", delivered("Band", "Album", n)
		if n == "Five" {
			dir, tags = "Other Channel", delivered("Other Channel", "", n)
		}
		if half() {
			tags["LABEL"] = pick("Own Label", "Topic Records")
		}
		logf("%s comes to %s, label %q", n, dir, tags["LABEL"])
		r.put(dir, n, tags)
		r.scan(half())
		here = append(here, n)
		came[n] = r.tags(n)
	}
	arrive()

	// open is the approvals that stand, oldest first, away the files that are, by
	// where they were.
	type entry struct {
		id   string
		song string
	}
	var open []entry
	away := map[string]string{}
	approved := func(n string) bool { return slices.ContainsFunc(open, func(e entry) bool { return e.song == n }) }
	living := func(want bool) []string {
		return slices.DeleteFunc(slices.Clone(here), func(n string) bool { return away[n] != "" || approved(n) != want })
	}
	back := func(n string) {
		logf("%s's file is back", n)
		r.must(os.Rename(away[n]+".away", away[n]))
		delete(away, n)
		r.scan(true)
	}
	// A step may stop ahead of a write, and is asked for again.
	step := func(what string, do func() error) {
		if rnd.IntN(4) == 0 {
			stop := rnd.IntN(8)
			r.stopAfter(stop)
			err := do()
			r.goOn()
			if err == nil {
				return
			}
			logf("%s stopped ahead of write %d", what, stop)
			if half() {
				r.scan(true)
			}
		}
		if err := do(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	approve := func(n string) {
		logf("approve %s", n)
		id := r.entry(release(n), n)
		step("approving "+n, func() error { _, err := r.tryApprove(id); return err })
		open = append(open, entry{id, n})
	}
	undo := func(i int) {
		e := open[i]
		logf("undo %s", e.song)
		step("undoing "+e.song, func() error { _, err := r.tryUndo(decided{id: e.id}); return err })
		open = slices.Delete(open, i, i+1)
	}
	check := func(when string) {
		t.Helper()
		for n, sum := range theirs {
			if away[n] == "" && r.bytes(n)[n] != sum {
				t.Errorf("%s: %s's file was written, it says\n%s", when, n, r.tags(n))
			}
		}
		for _, n := range living(false) {
			if got := r.tags(n); got != came[n] {
				t.Errorf("%s: %s waits and its file says\n%swant\n%s", when, n, got, came[n])
			}
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	filed := func(n string) bool {
		it := r.item(n)
		return it.AlbumMBID == approvedRelease && (library == "none" || it.AlbumPID == album) &&
			(library == "silent" || r.file(n, tag.MBReleaseID) == approvedRelease && r.file(n, tag.MBReleaseGroupID) == approvedGroup)
	}

	for range 8 + rnd.IntN(8) {
		what := ""
		switch k := rnd.IntN(12); {
		case k < 3 && len(coming) > 0:
			arrive()
		case k < 5 && len(living(false)) > 0:
			approve(pick(living(false)...))
		case k == 5 && len(living(false)) > 1:
			songs := some(living(false))
			if len(songs) == 0 {
				continue
			}
			logf("approve %v in a bulk", songs)
			for i, d := range r.bulk(release, songs...) {
				open = append(open, entry{d.id, songs[i]})
			}
		case k == 6 && len(living(true)) > 0:
			// Matched again to the same.
			approve(pick(living(true)...))
		case k == 7 && len(open) > 0:
			i := rnd.IntN(len(open))
			if n := open[i].song; away[n] != "" || slices.ContainsFunc(open[i+1:], func(e entry) bool { return e.song == n }) {
				continue
			}
			undo(i)
		case k == 8 && len(living(true)) > 0:
			songs := some(living(true))
			logf("move %v into place", songs)
			if len(songs) > 0 {
				r.move(songs...)
			}
		case k < 11:
			if len(away) > 0 {
				back(slices.Sorted(maps.Keys(away))[0])
				break
			}
			n := pick(append(slices.Clone(own), here...)...)
			away[n] = string(r.item(n).Path)
			logf("%s's file goes away", n)
			r.must(os.Rename(away[n], away[n]+".away"))
			r.scan(false)
		default:
			what = "read again"
			logf("read again")
			r.scan(true)
		}
		check(what)
	}

	for _, n := range slices.Sorted(maps.Keys(away)) {
		back(n)
	}
	for len(coming) > 0 {
		arrive()
	}
	if waiting := living(false); half() && len(waiting) > 0 {
		logf("approve the rest %v in a bulk", waiting)
		for i, d := range r.bulk(release, waiting...) {
			open = append(open, entry{d.id, waiting[i]})
		}
	} else {
		for _, n := range waiting {
			approve(n)
		}
	}
	check("all approved")
	r.scan(true)
	for _, n := range here {
		// Moved without the ids it can have left the album, as it was told.
		if !filed(n) {
			approve(n)
		}
	}
	r.scan(true)
	all := func(when string) {
		t.Helper()
		for _, n := range here {
			if !filed(n) || r.album(n) != r.album(here[0]) {
				it := r.item(n)
				t.Errorf("%s: %s is on %q %s recorded as %q, its file says\n%s", when, n, it.Album, it.AlbumPID, it.AlbumMBID, r.tags(n))
			}
		}
		r.inSync(when, append(slices.Clone(own), here...)...)
		check(when)
	}
	all("all approved, read again")
	if library != "silent" {
		r.move(here...)
		r.scan(true)
		all("all moved into place")
	}

	for len(open) > 0 {
		i := rnd.IntN(len(open))
		if n := open[i].song; slices.ContainsFunc(open[i+1:], func(e entry) bool { return e.song == n }) {
			continue
		}
		files := r.bytes(slices.DeleteFunc(slices.Clone(here), func(n string) bool { return n == open[i].song })...)
		undo(i)
		r.untouched("an undo", files)
		if half() {
			r.scan(true)
		}
		check("an undo")
	}
	r.scan(true)
	check("all undone")
	r.inSync("all undone", append(slices.Clone(own), here...)...)
	if library != "none" {
		if got := r.whole(album); got != before {
			t.Errorf("all undone, the library's album reads\n%swant\n%s", got, before)
		}
		for _, n := range here {
			// Moved into the rip's folder a song is on it by its own names.
			if at, _ := filepath.Rel(r.root, filepath.Dir(string(r.item(n).Path))); at != dir && r.album(n) == album {
				t.Errorf("all undone, %s in %q is on the library's album still", n, at)
			}
		}
		return
	}
	for _, n := range here {
		if it := r.item(n); it.AlbumMBID != "" || it.ReleaseGroupMBID != "" {
			t.Errorf("all undone, %s is on %q recorded as %q of %q", n, it.Album, it.AlbumMBID, it.ReleaseGroupMBID)
		}
	}
}
