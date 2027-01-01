package service

import (
	"path/filepath"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"
)

// A song put on a release's album is on it still after a detach where its own
// names keep it there: the answer says so and what takes it off. One of other
// names leaves.
func TestDetachingASongPutOnAnAlbumSaysWhereItStays(t *testing.T) {
	t.Parallel()
	for _, stays := range []bool{true, false} {
		t.Run(map[bool]string{true: "named as the album", false: "of a title of its own"}[stays], func(t *testing.T) {
			t.Parallel()
			r := newJoinRig(t)
			r.put("Channel", "One", ripped("One"))
			r.put("Channel", "Two", delivered("Channel", "Upload", "Two"))
			r.scan(false)
			album := r.album("One")
			r.identify(model.MergeAlbum, album, approvedRelease, false)
			names := tagSet{}
			if stays {
				names = tagSet{"artist": "Band", "album_artist": "Band", "album": "Album"}
			}
			r.must(r.svc.lib.EditFields(r.ctx, r.pid["Two"], names, waxbin.EditOptions{Album: model.AlbumTarget{On: album}}))
			if r.album("Two") != album {
				t.Fatal("the song is not on the album; the test's premise is gone")
			}
			out, err := r.svc.Editor.DetachItem(r.ctx, r.uc, itemAPIPID(r.item("Two")), false)
			if stays {
				if KindOf(err) != KindInvalid || RefusalParams(err)["reason"] != "detach-own-tags" {
					t.Errorf("the detach answered %+v, %v, want it refused for the song's own names", out, err)
				}
			} else if r.must(err); out.NewAlbumPID == out.OldAlbumPID {
				t.Errorf("the detach answered %+v, want another album", out)
			}
			if got := r.album("Two") == album; got != stays {
				t.Errorf("the song is on the album = %t, want %t", got, stays)
			}
			if one := r.item("One"); one.AlbumPID != album || one.AlbumMBID != approvedRelease {
				t.Errorf("the other song is on %s of %q, want its album of the release still", one.AlbumPID, one.AlbumMBID)
			}
		})
	}
}

// An only track that Picard moved to another release since its album's id was
// locked is let go to the release its file names, its album with it: that
// album's new id is no sign of a song that stayed.
func TestDetachingATrackRetaggedToAnotherReleaseLetsItGo(t *testing.T) {
	t.Parallel()
	const other = "99999999-9999-4999-8999-999999999999"
	r := newJoinRig(t)
	r.put("Band/Album", "One", ripped("One"))
	r.scan(false)
	r.identify(model.MergeAlbum, r.album("One"), approvedRelease, false)
	album := r.album("One")
	path := filepath.Join(r.root, "Band/Album", "One.flac")
	setFileTag(t, path, tag.MBReleaseID, other)
	r.scan(true)
	if it := r.item("One"); it.AlbumPID != album || it.AlbumMBID != approvedRelease {
		t.Fatalf("the retagged song is on %s of %q; the test's premise is gone", it.AlbumPID, it.AlbumMBID)
	}
	_, err := r.svc.Editor.DetachItem(r.ctx, r.uc, itemAPIPID(r.item("One")), false)
	r.must(err)
	if got := r.item("One").AlbumMBID; got != other {
		t.Errorf("the song's album is of %q, want the release its file names", got)
	}
}

// A song put on an album under a title somebody typed keeps it, in the
// catalog and in its file, when the album is renamed and when the album's
// names are written to its files.
func TestAnAlbumRenameLeavesASongPutThereItsTitle(t *testing.T) {
	t.Parallel()
	r := newJoinRig(t)
	r.put("Band/Album", "One", ripped("One"))
	r.put("Channel", "Two", delivered("Channel", "Upload", "Two"))
	r.scan(false)
	album := r.album("One")
	r.identify(model.MergeAlbum, album, approvedRelease, false)
	r.must(r.svc.lib.EditFields(r.ctx, r.pid["Two"], tagSet{"album": "My Title"},
		waxbin.EditOptions{Album: model.AlbumTarget{On: album}, WriteBack: true, Lock: model.LockOn}))
	for _, fields := range []tagSet{{"album": "Album (Deluxe)"}, {}} {
		_, err := r.svc.Editor.RenameEntity(r.ctx, "album", apiPID(PrefixAlbum, album), fields, MetadataEditParams{WriteBack: true, Lock: true})
		r.must(err)
		for n, want := range map[string]string{"One": "Album (Deluxe)", "Two": "My Title"} {
			if it := r.item(n); it.AlbumPID != album || it.Album != want || r.file(n, tag.Album) != want {
				t.Errorf("renamed by %v, %s is on %s as %q, its file as %q, want %q", fields, n, it.AlbumPID, it.Album, r.file(n, tag.Album), want)
			}
		}
	}
}
