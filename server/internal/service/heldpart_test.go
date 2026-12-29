package service

import (
	"os"
	"strings"
	"testing"

	"github.com/colespringer/waxlabel/tag"
)

// A song tagged for a release of its own beside an untagged one of its album's
// name, approved to another release. The owner's rip of its own is found
// meanwhile, by the nightly pass. Taken back it cannot have its ids, which is said
// of the song and not of the title it had for a while.
func TestNoSentenceNamesATitleOfTheUndosOwn(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	tags := delivered("Band", "Album", "Two")
	tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"] = rematchRelease, rematchGroup
	r.put("Up", "Two", tags)
	r.put("Up", "Five", delivered("Band", "Album", "Five"))
	r.scan(true)
	d := r.approve(r.facted("Two"), "Two")
	r.owned("CDs/Other", tagSet{"ALBUM": "Other"}, "Bonus")
	r.scan(true)
	r.knownAs("Bonus", rematchRelease, rematchGroup)
	said := r.undo(d)
	if len(said) == 0 {
		t.Error("nothing is said of the ids the song lost")
	}
	for _, w := range said {
		if madeUpTitle.MatchString(strings.SplitN(w, ":", 2)[0]) || strings.Contains(w, " - Single ") {
			t.Errorf("the undo said %q", w)
		}
	}
}

// A song tagged for one pressing of an album is approved to another by mistake,
// taken back, and approved to the right one. The owner's rip of the first, known to
// the nightly pass alone, had it: once the undo had put it back there no file of it
// named its ids, and its names alone led it. The next approval has it off again.
func TestASongPutBackByItsNamesCanBeApprovedAgain(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.owned("CDs/Album", nil, "One")
	r.scan(true)
	r.known("One")
	tags := delivered("Band", "Album", "Two")
	tags["MUSICBRAINZ_ALBUMID"], tags["MUSICBRAINZ_RELEASEGROUPID"] = approvedRelease, approvedGroup
	r.put("Up", "Two", tags)
	r.scan(true)
	album := r.album("One")
	if r.album("Two") != album {
		t.Fatal("the tagged song is not on the album of its release")
	}
	other := r.edition(rematchRelease, rematchGroup, "Album", "Two")
	r.undo(r.approve(other, "Two"))
	r.on("undone", album, map[string]bool{"One": true, "Two": true})
	r.approve(other, "Two")
	r.on("approved again", album, map[string]bool{"One": true, "Two": false})
	if it := r.item("Two"); it.AlbumMBID != rematchRelease || r.file("Two", "MUSICBRAINZ_ALBUMID") != rematchRelease {
		t.Errorf("approved again, it is on %q recorded as %q, its file names %q", it.Album, it.AlbumMBID, r.file("Two", "MUSICBRAINZ_ALBUMID"))
	}
}

// An album a song left with a retag stays in the catalog, empty, and goes along
// where the group it is in is given another's name. A song approved under the same
// names later is on it again, and in the group of its own release, not that other.
func TestAnApprovedAlbumIsInTheGroupOfItsRelease(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	other := ripped("One")
	other["ALBUM"] = "Other"
	r.put("CDs/Other", "One", other)
	r.put("Up/Five", "Five", delivered("Band", "Album", "Five"))
	r.put("Up/Four", "Four", delivered("Band", "Album", "Four"))
	r.scan(true)
	r.knownAs("One", rematchRelease, rematchGroup)
	tagged := delivered("Channel", "Hits", "Five")
	tagged["MUSICBRAINZ_ALBUMID"], tagged["MUSICBRAINZ_RELEASEGROUPID"] = "d2000000-0000-4000-8000-000000000002", "ae5b8062-cf71-4293-be4f-000000000004"
	r.must(os.Remove(string(r.item("Five").Path)))
	r.put("Up/Five", "Five", tagged)
	r.scan(true)
	_, err := r.svc.Editor.EditItemMetadata(r.ctx, r.uc, itemAPIPID(r.item("Four")), tagSet{"album": "Other"}, MetadataEditParams{WriteBack: true, Lock: true})
	r.must(err)
	if r.item("Four").ReleaseGroupPID != r.item("One").ReleaseGroupPID {
		t.Fatal("the renamed album is not in the other's group")
	}
	r.approve(r.release("Five"), "Five")
	it := r.item("Five")
	if it.ReleaseGroupMBID != approvedGroup || it.ReleaseGroupPID == r.item("One").ReleaseGroupPID || r.file("Five", tag.MBReleaseGroupID) != approvedGroup {
		t.Errorf("approved, the song's group is recorded as %q, its file names %q, and the other's is %t its own", it.ReleaseGroupMBID, r.file("Five", tag.MBReleaseGroupID), it.ReleaseGroupPID == r.item("One").ReleaseGroupPID)
	}
	r.inSync("approved", "Five")
	if got := r.item("One").ReleaseGroupMBID; got != rematchGroup {
		t.Errorf("the other's group is recorded as %q", got)
	}
}
