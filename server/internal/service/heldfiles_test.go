package service

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"
)

var releaseIDs = tagSet{"MUSICBRAINZ_ALBUMID": approvedRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}

// owned puts a rip of the release's songs in a folder, each file with more, an
// empty value taking a tag off.
func (r *joinRig) owned(dir string, more tagSet, songs ...string) {
	r.t.Helper()
	for _, n := range songs {
		tags := ripped(strings.TrimLeft(n, "Mm "))
		for k, v := range more {
			if tags[k] = v; v == "" {
				delete(tags, k)
			}
		}
		r.put(dir, n, tags)
	}
}

// known records the release on a song's album in the catalog alone, as the
// nightly pass does on a server that writes no tags.
func (r *joinRig) known(song string) model.PID {
	r.t.Helper()
	return r.knownAs(song, approvedRelease, approvedGroup)
}

// knownAs is known of another release.
func (r *joinRig) knownAs(song, release, group string) model.PID {
	r.t.Helper()
	it := r.item(song)
	for et, id := range map[model.MergeEntity]string{model.MergeAlbum: release, model.MergeReleaseGroup: group} {
		// With nothing owed for it, as that pass owes none.
		for _, e := range unowedEdits(map[string]entityFact{"mbid": {Value: id, Source: model.SourceEnrichment, Provider: reviewMatchProvider}}) {
			_, err := r.svc.lib.EditEntity(r.ctx, et, entityOf(it, et), e.fields, e.opts)
			r.must(err)
		}
	}
	return it.AlbumPID
}

// bytes is what each of songs' files holds, to the byte.
func (r *joinRig) bytes(songs ...string) map[string]string {
	r.t.Helper()
	out := map[string]string{}
	for _, n := range songs {
		raw, err := os.ReadFile(string(r.item(n).Path))
		r.must(err)
		out[n] = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	return out
}

// untouched fails unless files are to the byte what they were.
func (r *joinRig) untouched(what string, was map[string]string) {
	r.t.Helper()
	for n, sum := range was {
		if r.bytes(n)[n] != sum {
			r.t.Errorf("%s: %s's file was written, it says\n%s", what, n, r.tags(n))
		}
	}
}

// inSync fails where Health would list a song's file as lagging the catalog.
func (r *joinRig) inSync(what string, songs ...string) {
	r.t.Helper()
	for _, n := range songs {
		if owed := r.owes(n); len(owed) > 0 {
			r.t.Errorf("%s: %s's file owes %v", what, n, owed)
		}
	}
}

// owes is what Health would list of a song's file.
func (r *joinRig) owes(song string) []string {
	r.t.Helper()
	d, err := r.svc.Ingest.itemWriteDrift(r.ctx, r.item(song))
	r.must(err)
	if d.unsynced {
		return append(d.owed, "unsynced")
	}
	return d.owed
}

// writesTags has the server let enrichment write into files.
func (r *joinRig) writesTags() {
	r.t.Helper()
	on := true
	_, err := r.svc.Settings.AdminSettingsPut(r.ctx, r.uc, AdminSettingsChange{EnrichmentWriteTags: &on})
	r.must(err)
}

// The owner copies a better rip of an album the library has, tagged by Picard,
// into another folder, and one entry holds the files of both. Nothing merges
// the two: unseen it waits, and a person's own approval keeps them apart and
// says so.
func TestASecondCopyInAnotherFolderStaysApart(t *testing.T) {
	t.Parallel()
	first, second := []string{"MOne", "MTwo", "MThree"}, []string{"One", "Two", "Three"}
	for _, numbered := range []bool{true, false} {
		t.Run(fmt.Sprintf("with track numbers %t", numbered), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			none := tagSet{}
			if !numbered {
				none = tagSet{"TRACKNUMBER": "", "DISCNUMBER": ""}
			}
			tagged := tagSet{}
			for _, more := range []tagSet{releaseIDs, none} {
				for k, v := range more {
					tagged[k] = v
				}
			}
			r.owned("MP3/Band/Album", tagged, first...)
			r.owned("FLAC/Band/Album", none, second...)
			r.scan(true)
			album, all := r.album("MOne"), slices.Concat(second, first)
			before, files, tags := r.whole(album), r.bytes(first...), r.allTags(second...)
			apart := map[string]bool{"MOne": true, "MTwo": true, "MThree": true, "One": false, "Two": false, "Three": false}
			r.on("before", album, apart)
			id := r.entry(r.release(second...), all...)
			e, p := r.row(id)
			r.svc.Ingest.applyClaimed(r.ctx, &e, &p, approvedRelease, false)
			if e, _ = r.row(id); e.Status != reviewPending {
				t.Fatalf("the entry is %s, want it waiting", e.Status)
			}
			r.on("applied unseen", album, apart)
			r.same("applied unseen", tags, album, before)
			d, err := r.tryApprove(id)
			r.must(err)
			if want := `already has "One", "Two" and "Three"`; !hasWarning(d.warnings, want) {
				t.Errorf("the approval said %q, want %q", d.warnings, want)
			}
			r.on("approved", album, apart)
			r.same("approved", nil, album, before)
			r.untouched("approved", files)
			r.undo(d)
			r.on("undone", album, apart)
			r.same("undone", tags, album, before)
			r.untouched("undone", files)
		})
	}
}

// The tagged copy lacks a song the other one has, and the match takes that one
// from there: it alone joins, and the rest of the other copy stays where it is.
func TestASongFromASecondCopyJoinsAlone(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	first, second := []string{"MOne", "MTwo"}, []string{"One", "Two", "Three"}
	r.owned("MP3/Band/Album", releaseIDs, first...)
	r.owned("FLAC/Band/Album", nil, second...)
	r.scan(true)
	album, other := r.album("MOne"), r.album("One")
	tags, others := r.allTags(slices.Concat(first, second)...), r.whole(other)
	cand := r.release("One", "Two", "Three")
	d := r.approve(cand, "MOne", "MTwo", "Three", "One", "Two")
	r.quiet("the approval", d.warnings)
	r.on("approved", album, map[string]bool{"MOne": true, "MTwo": true, "Three": true, "One": false, "Two": false})
	if got := r.whole(other); r.album("One") != other || got != others {
		t.Errorf("approved, the other copy reads\n%swant\n%s", got, others)
	}
	r.quiet("the undo", r.undo(d))
	r.on("undone", other, map[string]bool{"One": true, "Two": true, "Three": true, "MOne": false, "MTwo": false})
	r.same("undone", tags, other, others)
}

// One song of a channel approved onto the library's own rip, whoever tagged
// that: no file of the rip is written, by the approval or the undo, whatever the
// release has that the rip lacks. The album shows it, and no file owes it.
func TestAnApprovalWritesNoFileButItsEntrys(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		tags      tagSet
		known, on bool // the ids in the catalog alone; tags are written by enrichment
		ids       bool // the ids go into the song's file
	}{
		"tagged by Picard":                      {tags: releaseIDs, ids: true},
		"known to the pass alone":               {known: true},
		"known to the pass, which writes tags":  {known: true, on: true},
		"tagged with the release and no group":  {tags: tagSet{"MUSICBRAINZ_ALBUMID": approvedRelease}, ids: true},
		"tagged with its label by another name": {tags: tagSet{"MUSICBRAINZ_ALBUMID": approvedRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup, "LABEL": "Own Label"}, ids: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			rip := []string{"One", "Three"}
			r.owned("CDs/Band/Album", c.tags, rip...)
			r.put("Channel/Uploads", "Two", delivered("Channel", "Hits", "Two"))
			r.scan(true)
			album := r.album("One")
			if c.known {
				r.known("One")
			}
			if c.on {
				r.writesTags()
			}
			files, tags := r.bytes(rip...), r.allTags("Two")
			cand := r.facted("Two")
			cand.Format = "CD"
			d := r.approve(cand, "Two")
			want := map[string]bool{"One": true, "Three": true, "Two": true}
			r.on("approved", album, want)
			r.untouched("approved", files)
			r.quiet("the approval", d.warnings)
			if got := r.file("Two", tag.MBReleaseID); (got == approvedRelease) != c.ids {
				t.Errorf("the song's file names the release %q, want it = %t", got, c.ids)
			}
			facts, err := r.svc.Ingest.entityFacts(r.ctx, model.MergeAlbum, album)
			r.must(err)
			if f := facts["barcode"]; f.Value != "602537347377" || !f.approvals() || f.Locked {
				t.Errorf("the album's barcode is %+v, want the release's, as found by its id", f)
			}
			if f := facts["label"]; f.Value != cmp.Or(c.tags["LABEL"], "The Label") || f.Locked {
				t.Errorf("the album's label is %+v, want its files' own or the release's", f)
			}
			if f := facts["media"]; f.Value != "CD" {
				t.Errorf("the album's medium is %+v, want the release's", f)
			}
			r.inSync("approved", "One", "Two", "Three")
			filled := r.whole(album)
			r.quiet("the undo", r.undo(d))
			want["Two"] = false
			r.on("undone", album, want)
			r.same("undone", tags, album, filled)
			r.inSync("undone", "One", "Two", "Three")
			r.untouched("undone", files)
			// What it was filled in with goes once it is that release no more.
			_, err = r.svc.Editor.EditEntity(r.ctx, "album", apiPID(PrefixAlbum, album), tagSet{"mbid": ""}, MetadataEditParams{})
			r.must(err)
			if facts, err = r.svc.Ingest.entityFacts(r.ctx, model.MergeAlbum, album); err != nil || facts["barcode"].Value != "" || facts["label"].Value != c.tags["LABEL"] {
				t.Errorf("without the release, the album has barcode %q and label %q (%v)", facts["barcode"].Value, facts["label"].Value, err)
			}
			r.untouched("without the release", files)
		})
	}
}

// A Topic channel's songs of one album, delivered under the release's own names,
// and a rip of it whose files name nothing: each joins it as it is approved, the
// other of its folder staying where it waits, and the rip is what it was.
func TestSongsOfOneFolderJoinARipThatNamesNothingOneByOne(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.owned("CDs/Band/Album", nil, "One")
	for _, n := range []string{"Two", "Three"} {
		r.put("Band Topic/Album", n, delivered("Band", "Album", n))
	}
	r.scan(true)
	album := r.known("One")
	files, before := r.bytes("One"), r.whole(album)
	r.quiet("the first approval", r.approve(r.release("Two"), "Two").warnings)
	r.on("the first approved", album, map[string]bool{"One": true, "Two": true, "Three": false})
	r.move("Two")
	r.on("moved into place", album, map[string]bool{"One": true, "Two": true, "Three": false})
	r.quiet("the second approval", r.approve(r.release("Three"), "Three").warnings)
	r.on("both approved", album, map[string]bool{"One": true, "Two": true, "Three": true})
	r.untouched("approved", files)
	if got := r.whole(album); got != before {
		t.Errorf("the album reads\n%swant\n%s", got, before)
	}
}

// An upload tagged by Picard as another edition, approved to the one it is, with
// a copy of that in the library or none. The other edition is ripped later: it is
// an album of its own.
func TestAnotherEditionsRipIsNotDrawnOntoTheAlbum(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]func(r *joinRig) model.PID{
		"tagged by Picard": func(r *joinRig) model.PID {
			r.owned("CDs/Band/Album", releaseIDs, "One")
			r.scan(true)
			return r.album("One")
		},
		"known to the pass alone": func(r *joinRig) model.PID {
			r.owned("CDs/Band/Album", nil, "One")
			r.scan(true)
			return r.known("One")
		},
		"no copy": func(r *joinRig) model.PID { return "" },
	} {
		for _, group := range []string{approvedGroup, rematchGroup} {
			t.Run(fmt.Sprintf("%s, one group %t", name, group == approvedGroup), func(t *testing.T) {
				t.Parallel()
				r := newJoinRig(t)
				album := held(r)
				tags := delivered("Band", "Album (Deluxe)", "Two")
				tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"] = rematchRelease, group
				r.put("Upload/Album", "Two", tags)
				r.scan(true)
				was := r.allTags("Two")
				d := r.approve(r.release("Two"), "Two")
				if album == "" {
					album = r.album("Two")
				}
				r.on("approved", album, map[string]bool{"Two": true})
				r.owned("CDs/Band/Deluxe", tagSet{"ALBUM": "Album (Deluxe)", "MUSICBRAINZ_ALBUMID": rematchRelease, "MUSICBRAINZ_RELEASEGROUPID": group}, "Three", "Four")
				r.scan(false)
				r.on("the other edition ripped", album, map[string]bool{"Two": true, "Three": false, "Four": false})
				r.quiet("the undo", r.undo(d))
				r.on("undone", r.album("Three"), map[string]bool{"Two": true, "Four": true})
				r.same("undone", was, "", "")
			})
		}
	}
}

// One folder of songs tagged one by one, which name two editions, or some of them
// none. Approved as one release they are one album; undone, each file names what
// it did, and each edition is an album of its own.
func TestAnAlbumOfSeveralReleasesGetsEachItsOwnBack(t *testing.T) {
	t.Parallel()
	const third = "d1000000-0000-4000-8000-000000000001"
	for _, held := range []bool{false, true} {
		for name, ids := range map[string][]string{
			"two editions":            {rematchRelease, rematchRelease, third, third},
			"one edition and nothing": {rematchRelease, rematchRelease, "", ""},
			"nothing, then two":       {"", rematchRelease, third, ""},
		} {
			t.Run(fmt.Sprintf("%s, a copy in the library %t", name, held), func(t *testing.T) {
				t.Parallel()
				r := newJoinRig(t)
				songs := []string{"Two", "Three", "Four", "Bonus"}
				if held {
					r.owned("Shelf/Album", releaseIDs, "One")
				}
				for i, n := range songs {
					more := tagSet{"MUSICBRAINZ_ALBUMID": ids[i], "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}
					if ids[i] == "" {
						more["MUSICBRAINZ_RELEASEGROUPID"] = ""
					}
					r.owned("CDs/Band/Album", more, n)
				}
				r.scan(true)
				tags := r.allTags(songs...)
				together := func() (out []string) {
					for _, n := range songs {
						out = append(out, fmt.Sprintf("%s with %d, %q", n, slices.IndexFunc(songs, func(o string) bool { return r.album(o) == r.album(n) }), r.item(n).AlbumMBID))
					}
					return out
				}
				before := together()
				d := r.approve(r.release(songs...), songs...)
				r.quiet("the approval", d.warnings)
				r.on("approved", r.album("Two"), map[string]bool{"Three": true, "Four": true, "Bonus": true})
				r.quiet("the undo", r.undo(d))
				for _, when := range []string{"undone", "read again"} {
					r.same(when, tags, "", "")
					if got := together(); !slices.Equal(got, before) {
						t.Errorf("%s, the songs are\n%s\nwant\n%s", when, strings.Join(got, "\n"), strings.Join(before, "\n"))
					}
					r.scan(true)
				}
			})
		}
	}
}

// A download's album with a sort name set by hand joins the library's, which has
// none: it sorts as it did, and the undo gives the download's its own again.
func TestAJoinLeavesEachAlbumItsSortName(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	album := r.held(heldHow{place: "elsewhere"})
	r.put("Channel/Two", "Two", delivered("Channel", "The Hits", "Two"))
	r.scan(true)
	sort := func(album model.PID) string {
		e, err := r.svc.lib.EntityByPID(r.ctx, entityKindOf(model.MergeAlbum), album)
		r.must(err)
		row := curationOf(t, r.ctx, r.svc, model.MergeAlbum, album, "sort")
		if row == nil || row.Value == "" && row.Source == model.SourceTag && !row.Locked {
			return e.SortKey
		}
		return fmt.Sprintf("%s, %q by %s locked %t", e.SortKey, row.Value, row.Source, row.Locked)
	}
	_, err := r.svc.lib.EditEntity(r.ctx, model.MergeAlbum, r.album("Two"), map[string]string{"sort": "Hits, The"}, waxbin.EntityEditOptions{Lock: model.LockOn, WriteBack: true})
	r.must(err)
	theirs, own, tags := sort(album), sort(r.album("Two")), r.allTags("Two")
	d := r.approve(r.release("Two"), "Two")
	r.on("approved", album, map[string]bool{"One": true, "Two": true})
	if got := sort(album); got != theirs {
		t.Errorf("joined, the album sorts as %s, want %s", got, theirs)
	}
	r.inSync("joined", "One")
	r.quiet("the undo", r.undo(d))
	r.on("undone", album, map[string]bool{"One": true, "Two": false})
	if got := sort(album); got != theirs {
		t.Errorf("undone, the album sorts as %s, want %s", got, theirs)
	}
	r.inSync("undone", "One")
	if got := sort(r.album("Two")); got != own {
		t.Errorf("undone, the song's own album sorts as %s, want %s", got, own)
	}
	r.same("undone", tags, "", "")
}

// The library's rip of a song is in a library that is only scanned, and a
// download of it lands in the managed one: nothing there has it, so an apply
// nobody looks at goes through.
func TestASongOfALibraryThatIsOnlyScannedHoldsNoApplyBack(t *testing.T) {
	t.Parallel()
	r := &joinRig{t: t, pid: map[string]model.PID{}, covers: &fakeReleaseCovers{}}
	cds := t.TempDir()
	r.ctx, r.svc, r.uc = openEnrichFixture(t, func(c *Config) {
		c.ReleaseCovers = r.covers
		c.Roots[0].Managed = true
		r.root = c.Roots[0].Path
		c.Roots = append(c.Roots, Root{Name: "cds", Path: cds})
	})
	main := r.root
	r.root = cds
	r.owned("Band/Album", releaseIDs, "One", "Three")
	r.root = main
	r.scan(true)
	_, id := r.uploaded(r.release("One"), "Again", delivered("Channel", "Hits", "One"))
	e, p := r.row(id)
	r.svc.Ingest.applyClaimed(r.ctx, &e, &p, approvedRelease, true)
	e, p = r.row(id)
	if e.Status != reviewAutoApplied {
		t.Fatalf("the entry is %s, want it applied", e.Status)
	}
	if !hasWarning(p.Warnings, "an album of another library already holds this release") {
		t.Errorf("the entry says %q, want why it has no release id", p.Warnings)
	}
}

// The album a child's upload joins has songs hidden from them by a tag rule, and
// the file of one is gone from the disk: the upload has the ids all the same, and
// the entry says nothing of the album's files.
func TestAJoinNamesNoFileItsUploaderMayNotSee(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	hidden := tagSet{"MOOD": "Dark", "MUSICBRAINZ_ALBUMID": approvedRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}
	r.owned("CDs/Band/Secret Album", hidden, "One", "Three")
	r.put("Channel/Two", "Two", delivered("Channel", "Hits", "Two"))
	r.scan(false)
	r.must(os.Remove(string(r.item("Three").Path)))
	perms := DefaultPermissions()
	perms.TagDeny = []TagRule{{Key: "MOOD", Value: "dark"}}
	acct, err := r.svc.Identity.CreateAccount(r.ctx, AccountCreate{Username: "sam", Password: "correct-horse", UploadEnabled: true, Permissions: &perms})
	r.must(err)
	sam, err := r.svc.Grants.UserCtxFor(r.ctx, acct.User)
	r.must(err)
	e, _ := r.row(r.entry(r.facted("Two"), "Two"))
	sentInBy(t, r.ctx, r.svc, &e, sam)
	d, err := r.tryApprove(e.ID)
	r.must(err)
	r.quiet("the approval", d.warnings)
	if got := r.file("Two", tag.MBReleaseID); got != approvedRelease {
		t.Errorf("the song's file names the release %q", got)
	}
	if kept := strings.Join(detailOf(t, r.ctx, r.svc, sam, e.ID).Warnings, "\n"); strings.Contains(kept, "Three") || strings.Contains(kept, "Secret") {
		t.Errorf("the entry says to its uploader\n%s\nwant no file of the album named", kept)
	}
}

// One song uploaded twice under one artist name, so into one folder, and both
// approved by a person: the names and the folder of the second are the album's
// own, so it is on it whatever anybody wants, and the decision says that the
// album has the song twice. It is there as any joined song is, its file with the
// ids, wherever it is moved, and off it again once it is undone. Nothing does
// that unseen.
func TestASecondCopyInTheAlbumsFolderIsOnItAndSaysSo(t *testing.T) {
	t.Parallel()
	for i := range 8 {
		again, songs, topic := i%2 == 1, [][]string{{"M One"}, {"M One", "Two"}}[i/2%2], i > 3
		t.Run(fmt.Sprintf("read again %t, %d songs, with the release's names %t", again, len(songs), topic), func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			put := func(songs ...string) {
				for _, n := range songs {
					tags := delivered("Band", "", strings.TrimPrefix(n, "M "))
					if tags["LABEL"] = "Own Label"; topic {
						tags["ALBUM"] = "Album"
					}
					r.put("Band", n, tags)
				}
				r.scan(false)
			}
			put("One")
			r.quiet("the first", r.approve(r.facted("One"), "One").warnings)
			put(songs...)
			if again {
				r.scan(true)
			}
			album := r.album("One")
			before, tags, files := r.whole(album), r.allTags(songs...), r.bytes("One")
			cand := r.facted(songs...)
			cand.Pairings[0].Title, cand.Pairings[0].Position = "One", 1

			id := r.entry(cand, songs...)
			e, payload := r.row(id)
			r.svc.Ingest.applyClaimed(r.ctx, &e, &payload, approvedRelease, false)
			if e, _ = r.row(id); e.Status != reviewPending {
				t.Fatalf("unseen, the entry is %s, want it waiting", e.Status)
			}
			r.same("unseen", tags, album, before)

			d, err := r.tryApprove(id)
			r.must(err)
			want := `Album: the library's album of this release already has "One", and what was approved is on it too, as its names and folder are the album's. ` +
				"So the album has the song twice until you delete one of the copies"
			if said := slices.DeleteFunc(slices.Clone(d.warnings), func(w string) bool { return strings.Contains(w, "cover") }); !slices.Equal(said, []string{want}) {
				t.Errorf("the approval said %q, want %q", said, want)
			}
			on := map[string]bool{"One": true}
			for _, n := range songs {
				on[n] = true
				if got := r.file(n, tag.MBReleaseID); got != approvedRelease {
					t.Errorf("%s's file names the release %q", n, got)
				}
			}
			r.on("approved", album, on)
			r.inSync("approved", append([]string{"One"}, songs...)...)
			r.untouched("approved", files)
			r.move(songs...)
			r.on("moved", album, on)
			said := r.undo(d)
			if !topic {
				r.quiet("the undo", said)
			} else if len(said) != 1 || !strings.Contains(said[0], "where its own names and folder put it") && !strings.Contains(said[0], "where their own names and folder put them") {
				t.Errorf("the undo said %q, want that they stay by their own names", said)
			}
			for _, n := range songs {
				on[n] = topic
			}
			r.on("undone", album, on)
			r.same("undone", tags, album, before)
			r.untouched("undone", files)
		})
	}
}

// A song delivered under the release's names into the album's folder, so on the
// album before anybody approved it, approved and that undone: it is on it still,
// which is said, and its file says what it did as it came, and owes what it did.
func TestAnUndoneSongOfTheAlbumsOwnNamesSaysWhatItDid(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	album := r.held(heldHow{place: "in place"})
	tags := delivered("Band", "Album", "Two")
	tags["LABEL"] = "Own Label"
	r.put("Band/Album (2001)", "Two", tags)
	r.scan(true)
	on := map[string]bool{"One": true, "Two": true}
	r.on("delivered", album, on)
	was, owed, files := r.allTags("Two"), r.owes("Two"), r.bytes("One")
	title := func() model.Attribution {
		rows, err := r.svc.Ingest.itemRowsOf(r.ctx, r.pid["Two"])
		r.must(err)
		return rows.rows["album"].Attribution
	}
	own := title()
	d := r.approve(r.facted("Two"), "Two")
	r.quiet("the approval", d.warnings)
	if got := r.file("Two", tag.MBReleaseID) + " " + r.file("Two", tag.Title); got != approvedRelease+" Two" {
		t.Errorf("approved, its file names %q", got)
	}
	want := []string{"Two.flac: it stays on the album, where its own names and folder put it"}
	if said := r.undo(d); !slices.Equal(said, want) {
		t.Errorf("the undo said %q, want %q", said, want)
	}
	r.on("undone", album, on)
	r.same("undone", was, "", "")
	if got := title(); got != own && got.Source != model.SourceTag {
		t.Errorf("undone, its album title is from %+v, want %+v", got, own)
	}
	if got := r.owes("Two"); !slices.Equal(got, owed) {
		t.Errorf("undone, its file owes %v, want %v", got, owed)
	}
	r.untouched("undone", files)
}

// Somebody deleted the album's copy of a song in a file manager and approves
// another: it joins the album, and nobody is told to delete what is gone.
func TestASongWhoseFileIsGoneHoldsNoOtherOff(t *testing.T) {
	t.Parallel()
	for _, folder := range []string{"Channel/Uploads", "Shelf/Album"} {
		t.Run(folder, func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			r.owned("Shelf/Album", releaseIDs, "One", "Two")
			r.scan(true)
			album := r.album("One")
			r.must(os.Remove(string(r.item("Two").Path)))
			r.put(folder, "M Two", delivered("Channel", "", "Two"))
			r.scan(true)
			if it := r.item("Two"); it.State != model.StateMissing || it.AlbumPID != album {
				t.Fatalf("the deleted song is %s on %s", it.State, it.AlbumPID)
			}
			id := r.entry(r.release("Two"), "M Two")
			e, payload := r.row(id)
			r.svc.Ingest.applyClaimed(r.ctx, &e, &payload, approvedRelease, false)
			if e, _ = r.row(id); e.Status != reviewAutoApplied {
				t.Errorf("the entry is %s, want it applied", e.Status)
			}
			_, payload = r.row(id)
			for _, w := range payload.Warnings {
				if strings.Contains(fmt.Sprint(w), "already has") {
					t.Errorf("the approval said %q", w)
				}
			}
			r.on("approved", album, map[string]bool{"One": true, "M Two": true})
		})
	}
}

// An album filed as the wrong pressing, one of its songs deleted since, in a
// file manager or to the trash, or not in the entry: the others matched to the
// right one take the album to it, or the decision says that it did not go.
func TestAnAbsentSongKeepsNoReleaseForTheOthers(t *testing.T) {
	t.Parallel()
	for _, absent := range []string{"gone from disk", "in the trash", "there"} {
		for _, title := range []string{"Album", "Album (Deluxe)"} {
			for _, held := range []bool{false, true} { // the library has the right one
				t.Run(fmt.Sprintf("%s, as %s, held %t", absent, title, held), func(t *testing.T) {
					t.Parallel()
					r := newJoinRig(t)
					r.owned("Band/Album", tagSet{"MUSICBRAINZ_ALBUMID": rematchRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}, "One", "Two", "Three")
					if held {
						r.owned("CDs/Band/Right", tagSet{"ALBUM": title, "MUSICBRAINZ_ALBUMID": approvedRelease, "MUSICBRAINZ_RELEASEGROUPID": approvedGroup}, "Four")
					}
					r.scan(true)
					wrong := r.album("Three")
					switch absent {
					case "gone from disk":
						r.must(os.Remove(string(r.item("Three").Path)))
					case "in the trash":
						_, err := r.svc.Tools.DeleteItems(r.ctx, r.uc, []string{itemAPIPID(r.item("Three"))}, "trash", false)
						r.must(err)
					}
					r.scan(true)
					songs := []string{"One", "Two"}
					tags, album := r.allTags(songs...), r.album("One")
					cand := r.facted(songs...)
					cand.Title = title
					d := r.approve(cand, songs...)
					for _, when := range []string{"approved", "read again"} {
						r.recorded(when, approvedRelease, songs...)
						for _, n := range songs {
							// An id goes into all files of an album or none.
							kept := absent == "gone from disk" && hasWarning(d.warnings, title+idsOut)
							if got := r.file(n, tag.MBReleaseID); got != approvedRelease && !(kept && got == "") {
								t.Errorf("%s, %s's file names the release %q, said %q", when, n, got, d.warnings)
							}
						}
						if got := r.item("Three").AlbumMBID; absent == "there" && got != rematchRelease {
							t.Errorf("%s, the song left out is recorded as %q", when, got)
						}
						if absent != "there" && !held && r.album("One") != album && (title == "Album" || absent == "in the trash") {
							t.Errorf("%s, the songs left their album to one that is gone", when)
						}
						r.scan(true)
					}
					said := r.undo(d)
					for _, when := range []string{"undone", "read again"} {
						if absent != "gone from disk" {
							r.recorded(when, rematchRelease, songs...)
							r.same(when, tags, "", "")
						} else if when == "undone" {
							// Named by no file, a scan of each anew takes it for gone.
							r.recorded(when, rematchRelease, songs...)
						}
						for _, n := range songs {
							if got := r.said(n, joinedNames) + r.said(n, joinedFacts[2:]); !strings.HasPrefix(tags[n], got) && got != "" {
								t.Errorf("%s, %s's file says\n%swant\n%s", when, n, got, tags[n])
							}
							if got := r.file(n, tag.MBReleaseID); got == approvedRelease || got == "" && len(said) == 0 {
								t.Errorf("%s, %s's file names the release %q, said %q", when, n, got, said)
							}
						}
						if absent == "there" && r.album("One") != wrong {
							t.Errorf("%s, they are not back with the song left out", when)
						}
						holds, err := r.svc.Reads.albumHolding(r.ctx, r.item("One").LibraryPID, approvedRelease)
						r.must(err)
						if (holds != "") != held {
							t.Errorf("%s, an album of the library holds the release: %q", when, holds)
						}
						r.scan(true)
					}
					if absent == "in the trash" {
						entries, err := r.svc.Tools.TrashEntries(r.ctx, r.uc, false, 50)
						r.must(err)
						for _, e := range entries {
							r.must(r.svc.Tools.RestoreTrashEntry(r.ctx, r.uc, e.ID))
						}
						r.scan(true)
						r.recorded("restored", rematchRelease, "One", "Two", "Three")
					}
				})
			}
		}
	}
}

// One song of a delivered album approved, the other waiting still: the album is
// both songs', so it takes no release, and the decision says so.
func TestAnAlbumWithSongsNobodyApprovedTakesNoReleaseAndSaysSo(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	songs := []string{"One", "Two"}
	for _, n := range songs {
		r.put("Band/Album", n, delivered("Band", "Album", n))
	}
	r.scan(true)
	want := "Album: the album has songs that were not approved here, so the release is not recorded on it. Rematch the album to match them all"
	if d := r.approve(r.release("One"), "One"); !slices.Contains(d.warnings, want) {
		t.Errorf("the approval said %q, want %q", d.warnings, want)
	}
	r.recorded("one approved", "", "One")
	r.quiet("both", r.approve(r.release(songs...), songs...).warnings)
	r.recorded("both approved", approvedRelease, songs...)
}

// Two songs of a folder that has the names of an album whose files name no
// release, one of them gone from disk since: the other joins it at once, with
// nothing to wait for.
func TestASongWaitsForNoneThatIsGone(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.owned("CDs/Band/Album", nil, "One")
	r.scan(true)
	album := r.known("One")
	for _, n := range []string{"Two", "Late"} {
		r.put("Channel/Album", n, delivered("Band", "Album", n))
	}
	r.scan(true)
	r.must(os.Remove(string(r.item("Late").Path)))
	r.scan(true)
	d := r.approve(r.release("Two"), "Two")
	r.on("approved", album, map[string]bool{"One": true, "Two": true})
	if slices.ContainsFunc(d.warnings, func(w string) bool { return strings.Contains(w, "stays beside") }) {
		t.Errorf("the approval said %q", d.warnings)
	}
}
