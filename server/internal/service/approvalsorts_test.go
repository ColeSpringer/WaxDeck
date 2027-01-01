package service

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/read"
	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/fixtures"
)

// sorted is a song of David Bowie's as Picard tags it, with the sort names other
// taggers write beside those of its artists.
func sorted(title string, codec fixtures.Codec, more map[string]string) approvalTrack {
	tags := map[string]string{"ARTIST": "David Bowie", "ALBUMARTIST": "David Bowie", "ARTISTSORT": "Bowie, David", "ALBUMARTISTSORT": "Bowie, David",
		"TITLESORT": title + ", The", "ALBUMSORT": "Low, The"}
	for k, v := range more {
		tags[k] = v
	}
	return approvalTrack{title: title, album: "Low", tags: tags, codec: codec}
}

// openSorted is openApprovalTracks of files whose sort tags were read.
func openSorted(t *testing.T, tracks ...approvalTrack) tracksFixture {
	t.Helper()
	f := openApprovalTracks(t, &fakeReleaseCovers{}, tracks...)
	for i, tr := range tracks {
		for _, k := range sortTags {
			if v := tr.tags[string(k)]; v != "" {
				setFileTag(t, f.paths[i], k, v)
			}
		}
	}
	f.reread(t)
	return f
}

var sortTags = []tag.Key{tag.ArtistSort, tag.AlbumArtistSort, tag.TitleSort, tag.AlbumSort}

func (f tracksFixture) reread(t *testing.T) {
	t.Helper()
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
		t.Fatal(err)
	}
}

// but is carried without one key.
func (f tracksFixture) but(t *testing.T, i int, key tag.Key) string {
	t.Helper()
	return strings.Join(slices.DeleteFunc(strings.Split(f.carried(t, i), "\n"), func(l string) bool { return strings.HasPrefix(l, string(key)+"=") }), "\n")
}

// filedUnder is the key the artist index has the artist of a song under.
func (f tracksFixture) filedUnder(t *testing.T, i int) string {
	t.Helper()
	a, err := f.svc.lib.EntityByPID(f.ctx, read.EntityArtist, f.item(t, i).ArtistPID)
	if err != nil {
		t.Fatal(err)
	}
	return a.SortKey
}

// A wrong match taken back gives the files their sort names back and the artist their
// place in the index, also once the files are read again. WaxBin has no write for an
// album artist's sort name, which stays out of the file.
func TestAnUndoGivesTheSortNamesBack(t *testing.T) {
	t.Parallel()
	for _, codec := range []fixtures.Codec{fixtures.CodecFLAC, fixtures.CodecMP3} {
		for name, more := range map[string][]approvalTrack{
			"an artist nobody has":      nil,
			"an artist the library has": {{title: "Three", album: "Other", tags: map[string]string{"ARTIST": "The Release Artist", "ARTISTSORT": "Release Artist"}}},
		} {
			t.Run(string(codec)+", "+name, func(t *testing.T) {
				t.Parallel()
				f := openSorted(t, append([]approvalTrack{sorted("One", codec, nil), sorted("Two", codec, nil)}, more...)...)
				var before []string
				for i := range f.paths {
					before = append(before, f.but(t, i, tag.AlbumArtistSort))
				}
				if got := f.filedUnder(t, 0); got != "bowie, david" {
					t.Fatalf("the artist is filed under %q to begin with", got)
				}
				id, _ := f.approve(t, candidateOver(approvedRelease, approvedGroup, "Uno", "Dos"), 0, 1)
				for _, k := range sortTags {
					if got := fileTags(t, f.paths[0], k); len(got) > 0 {
						t.Errorf("approved, %s = %q, a spelling of a name the file has no more", k, got)
					}
				}
				f.revert(t, id)
				for _, when := range []string{"undone", "undone and read again"} {
					for i := range before {
						if got := f.but(t, i, tag.AlbumArtistSort); got != before[i] {
							t.Errorf("%s, file %d:\n%s\nwant:\n%s", when, i, got, before[i])
						}
					}
					if got := f.filedUnder(t, 0); got != "bowie, david" {
						t.Errorf("%s, the artist is filed under %q", when, got)
					}
					if it := f.item(t, 0); it.TitleSort != "One, The" || it.AlbumSort != "Low, The" || it.ArtistSort != "Bowie, David" {
						t.Errorf("%s, the song sorts as %q, %q, %q", when, it.TitleSort, it.AlbumSort, it.ArtistSort)
					}
					if row := curationOf(t, f.ctx, f.svc, model.MergeArtist, f.item(t, 0).ArtistPID, "sort"); row != nil {
						t.Errorf("%s, the artist's sort name is %+v, want the files' own", when, row)
					}
					for i := range before {
						if d, err := f.svc.Ingest.itemWriteDrift(f.ctx, f.item(t, i)); err != nil || len(d.owed) > 0 {
							t.Errorf("%s, file %d owes %v (%v)", when, i, d.owed, err)
						}
					}
					f.reread(t)
				}
			})
		}
	}
}

// An approval that leaves the names as they are leaves their sort names too, and so
// does its undo.
func TestAnApprovalOfTheSameNamesKeepsTheSortNames(t *testing.T) {
	t.Parallel()
	f := openSorted(t, sorted("One", "", nil))
	before := f.carried(t, 0)
	cand := candidateOver(approvedRelease, approvedGroup, "One")
	cand.Artist, cand.Title = "David Bowie", "Low"
	id, _ := f.approve(t, cand, 0)
	check := func(when string) {
		t.Helper()
		for _, k := range sortTags {
			if got := fileTags(t, f.paths[0], k); len(got) != 1 {
				t.Errorf("%s, %s = %q, want it as it was", when, k, got)
			}
		}
		if got := f.filedUnder(t, 0); got != "bowie, david" {
			t.Errorf("%s, the artist is filed under %q", when, got)
		}
	}
	check("approved")
	f.revert(t, id)
	check("undone")
	if got := f.carried(t, 0); got != before {
		t.Errorf("undone:\n%s\nwant:\n%s", got, before)
	}
}

// A song with a guest spells them both in its sort tag, and WaxBin writes one sort name
// for all of an artist's songs: the artist's own goes into it as well, and they keep
// their place in the index. A song with a guest alone has its own back.
func TestAnUndoGivesASongWithAGuestASortName(t *testing.T) {
	t.Parallel()
	guest := map[string]string{"ARTIST": "David Bowie feat. Queen", "ARTISTSORT": "Bowie, David feat. Queen"}
	for name, c := range map[string]struct {
		tracks []approvalTrack
		want   []string
		filed  string
	}{
		"beside others": {[]approvalTrack{sorted("One", "", nil), sorted("Two", "", guest)}, []string{"Bowie, David", "Bowie, David"}, "bowie, david"},
		"alone":         {[]approvalTrack{sorted("One", "", guest)}, []string{"Bowie, David feat. Queen"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := openSorted(t, c.tracks...)
			titles, items := []string{"Uno", "Dos"}[:len(c.tracks)], []int{0, 1}[:len(c.tracks)]
			id, _ := f.approve(t, candidateOver(approvedRelease, approvedGroup, titles...), items...)
			f.revert(t, id)
			for i, want := range c.want {
				if got := fileTag(t, f.paths[i], tag.ArtistSort); got != want || f.item(t, i).ArtistSort != want {
					t.Errorf("song %d has the sort name %q, and %q in its file, want %q", i, f.item(t, i).ArtistSort, got, want)
				}
			}
			if got := f.filedUnder(t, 0); c.filed != "" && got != c.filed {
				t.Errorf("the artist is filed under %q, want %q", got, c.filed)
			}
		})
	}
}

// Of an artist with other songs the undone one has every other tag back, and no file
// but its own is written: a sort name goes into all of an artist's files.
func TestAnUndoWritesNoSortNameIntoOtherFiles(t *testing.T) {
	t.Parallel()
	f := openSorted(t, sorted("One", "", nil), sorted("Two", "", map[string]string{"ARTISTSORT": "", "ALBUM": "Heroes"}))
	bytesOf := func() string {
		raw, err := os.ReadFile(f.paths[1])
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	other := bytesOf()
	id, _ := f.approve(t, candidateOver(approvedRelease, approvedGroup, "Uno"), 0)
	f.revert(t, id)
	if bytesOf() != other {
		t.Error("the other song's file was written")
	}
	if got := f.item(t, 0); got.TitleSort != "One, The" || fileTag(t, f.paths[0], tag.TitleSort) != "One, The" || fileTag(t, f.paths[0], tag.AlbumSort) != "Low, The" {
		t.Errorf("undone, the song sorts as %q, its file as %q", got.TitleSort, fileTag(t, f.paths[0], tag.TitleSort))
	}
}

// A sort name somebody typed for the artist stays theirs through an approval and its
// undo, and is in the file again. One typed after the approval is not taken away.
func TestAnUndoKeepsASortNameSomebodySet(t *testing.T) {
	t.Parallel()
	typed := func(f tracksFixture, et model.MergeEntity, pid model.PID, v string) {
		t.Helper()
		if _, err := f.svc.lib.EditEntity(f.ctx, et, pid, map[string]string{"sort": v}, waxbin.EntityEditOptions{Lock: model.LockOn, WriteBack: true}); err != nil {
			t.Fatal(err)
		}
	}
	theirs := func(t *testing.T, f tracksFixture, want string) {
		t.Helper()
		row := curationOf(t, f.ctx, f.svc, model.MergeArtist, f.item(t, 0).ArtistPID, "sort")
		if row == nil || row.Value != want || row.Source != model.SourceUser || !row.Locked {
			t.Errorf("undone, the artist's sort name is %+v, want the person's %q, locked", row, want)
		}
	}
	t.Run("before", func(t *testing.T) {
		t.Parallel()
		f := openSorted(t, sorted("One", "", nil))
		typed(f, model.MergeArtist, f.item(t, 0).ArtistPID, "Bowie (David)")
		id, _ := f.approve(t, candidateOver(approvedRelease, approvedGroup, "Uno"), 0)
		f.revert(t, id)
		theirs(t, f, "Bowie (David)")
		if got := fileTag(t, f.paths[0], tag.ArtistSort); got != "Bowie (David)" {
			t.Errorf("undone, the file sorts the artist as %q", got)
		}
	})
	t.Run("since", func(t *testing.T) {
		t.Parallel()
		f := openSorted(t, sorted("One", "", nil))
		id, _ := f.approve(t, candidateOver(approvedRelease, approvedGroup, "Uno"), 0)
		typed(f, model.MergeArtist, f.item(t, 0).ArtistPID, "Mine")
		if err := f.edit(0, map[string]string{"title_sort": "My Song"}); err != nil {
			t.Fatal(err)
		}
		f.revert(t, id)
		theirs(t, f, "Mine")
		if it := f.item(t, 0); it.TitleSort != "My Song" || fileTag(t, f.paths[0], tag.TitleSort) != "My Song" {
			t.Errorf("undone, the title sorts as %q, in the file %q, want what was typed", it.TitleSort, fileTag(t, f.paths[0], tag.TitleSort))
		}
		if got := fileTag(t, f.paths[0], tag.ArtistSort); got != "Mine" {
			t.Errorf("undone, the file sorts the artist as %q, want what was typed", got)
		}
		if it := f.item(t, 0); it.Title != "One" || it.AlbumSort != "Low, The" {
			t.Errorf("undone, the song is %q of an album sorted %q", it.Title, it.AlbumSort)
		}
	})
	t.Run("since, unlocked", func(t *testing.T) {
		t.Parallel()
		f := openSorted(t, sorted("One", "", nil))
		id, _ := f.approve(t, candidateOver(approvedRelease, approvedGroup, "Uno"), 0)
		if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, itemAPIPID(f.items[0]), map[string]string{"title_sort": "My Song"}, MetadataEditParams{WriteBack: true}); err != nil {
			t.Fatal(err)
		}
		f.revert(t, id)
		if it := f.item(t, 0); it.Title != "One" || it.TitleSort != "My Song" || fileTag(t, f.paths[0], tag.TitleSort) != "My Song" {
			t.Errorf("undone, %q sorts as %q, in the file %q, want what was typed", it.Title, it.TitleSort, fileTag(t, f.paths[0], tag.TitleSort))
		}
	})
	// What the release's album and artist are sorted as says nothing of the song's own.
	t.Run("of the release since", func(t *testing.T) {
		t.Parallel()
		f := openSorted(t, sorted("One", "", nil), approvalTrack{title: "Three", album: "Other", tags: map[string]string{"ARTIST": "The Release Artist"}})
		id, _ := f.approve(t, candidateOver(approvedRelease, approvedGroup, "Uno"), 0)
		typed(f, model.MergeArtist, f.item(t, 1).ArtistPID, "Artist (Release)")
		typed(f, model.MergeAlbum, f.item(t, 0).AlbumPID, "Release (The)")
		f.revert(t, id)
		if it := f.item(t, 0); it.ArtistSort != "Bowie, David" || it.AlbumSort != "Low, The" || fileTag(t, f.paths[0], tag.ArtistSort) != "Bowie, David" {
			t.Errorf("undone, the song sorts as %q of %q, want its own", it.ArtistSort, it.AlbumSort)
		}
	})
	t.Run("the album renamed since", func(t *testing.T) {
		t.Parallel()
		f := openSorted(t, sorted("One", "", nil))
		id, _ := f.approve(t, candidateOver(approvedRelease, approvedGroup, "Uno"), 0)
		if err := f.edit(0, map[string]string{"album": "My Album"}); err != nil {
			t.Fatal(err)
		}
		f.revert(t, id)
		if it := f.item(t, 0); it.Album != "My Album" || it.AlbumSort != "" {
			t.Errorf("undone, the album %q sorts as %q, want nothing of the name it lost", it.Album, it.AlbumSort)
		}
	})
}

// An undo that stops ahead of any of its writes and is asked for again gives the sort
// names back all the same.
func TestAStoppedUndoGivesTheSortNamesBack(t *testing.T) {
	t.Parallel()
	for stop := 0; ; stop++ {
		f := openSorted(t, sorted("One", "", nil), sorted("Two", "", nil))
		before := []string{f.but(t, 0, tag.AlbumArtistSort), f.but(t, 1, tag.AlbumArtistSort)}
		id, _ := f.approve(t, candidateOver(approvedRelease, approvedGroup, "Uno", "Dos"), 0, 1)
		n := 0
		f.svc.Ingest.joinStepHook = func(string) error {
			if n++; n > stop {
				return fmt.Errorf("the server stops")
			}
			return nil
		}
		_, _, err := f.svc.Ingest.RevertReviewEntry(f.ctx, f.uc, id)
		f.svc.Ingest.joinStepHook = nil
		if err == nil {
			if stop == 0 {
				t.Fatal("nothing to stop ahead of")
			}
			break
		}
		f.revert(t, id)
		for i := range before {
			if got := f.but(t, i, tag.AlbumArtistSort); got != before[i] {
				t.Errorf("stopped after %d and undone, file %d:\n%s\nwant:\n%s", stop, i, got, before[i])
			}
		}
		if got := f.filedUnder(t, 0); got != "bowie, david" {
			t.Errorf("stopped after %d and undone, the artist is filed under %q", stop, got)
		}
	}
}
