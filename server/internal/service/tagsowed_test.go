package service

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/enrich"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxlabel/tag"
)

// owed reads what the files behind one pid owe, nil for a pid with no answer.
func (f tracksFixture) owed(t *testing.T, pid string) *TagsOwedDTO {
	t.Helper()
	got, err := f.svc.Editor.TagsOwed(f.ctx, f.uc, []string{pid})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		return nil
	}
	return &got[0]
}

func (f tracksFixture) wantOwed(t *testing.T, when, pid string, keys ...string) {
	t.Helper()
	got := f.owed(t, pid)
	if got == nil || !slices.Equal(got.Keys, keys) || got.Unwritten {
		t.Fatalf("%s: %s owes %+v, want %v", when, pid, got, keys)
	}
}

// wrongReleaseFixture is an album whose three files hold the label and catalog
// number an enrichment pass wrote there by a release id somebody now corrects. The
// id alone holds the third there, whose own album title is another.
func wrongReleaseFixture(t *testing.T) tracksFixture {
	t.Helper()
	on := func(disc string) map[string]string {
		return map[string]string{"ALBUMARTIST": "Nomad", "DISCNUMBER": disc, "MUSICBRAINZ_ALBUMID": approvedRelease}
	}
	f := openApprovalTracksWith(t, nil, func(c *Config) { c.EnrichmentProviders = []enrich.Provider{narrator{}} },
		approvalTrack{title: "One", album: "Set", tags: on("1")}, approvalTrack{title: "Two", album: "Set", tags: on("2")}, approvalTrack{title: "Three", album: "Apart", tags: on("3")})
	if _, err := f.svc.lib.ApplyAlbumFacts(f.ctx, f.item(t, 0).AlbumPID, model.ReleaseFacts{MBID: approvedRelease,
		Labels: []string{"Wrong Label"}, CatalogNumbers: []string{"WRONG 1"}, Whole: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.lib.Enrich(f.ctx, waxbin.EnrichOptions{WriteTags: true}); err != nil {
		t.Fatal(err)
	}
	for _, path := range f.paths {
		if got := fileTag(t, path, tag.Label); got != "Wrong Label" {
			t.Fatalf("%s label = %q; the pass wrote none", filepath.Base(path), got)
		}
	}
	return f
}

// A release id corrected, or cleared, with write-back off leaves what the pass
// wrote by the wrong one in the files. The edit counts them and asks for the
// sweep that lists them, and the same edit with write-back takes it off.
func TestACorrectedReleaseIDCountsTheFilesThatHoldItsValues(t *testing.T) {
	t.Parallel()
	for _, id := range []string{rematchRelease, ""} {
		t.Run(fmt.Sprintf("to %q", id), func(t *testing.T) {
			t.Parallel()
			f := wrongReleaseFixture(t)
			album := apiPID(PrefixAlbum, f.item(t, 0).AlbumPID)
			out, err := f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"mbid": id}, MetadataEditParams{Lock: true})
			if err != nil {
				t.Fatal(err)
			}
			if out.ValuesOwed != 3 {
				t.Fatalf("values owed = %d, want the three files", out.ValuesOwed)
			}
			if !f.svc.Health.SweepRequested(f.ctx) {
				t.Error("the edit left files owing and asked for no sweep")
			}
			f.wantOwed(t, "corrected", album, "album.catalog_number", "album.label", "album.mbid")
			if err := f.svc.Health.RunHealthSweep(f.ctx); err != nil {
				t.Fatal(err)
			}

			out, err = f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"mbid": id}, MetadataEditParams{WriteBack: true, Lock: true, Force: true})
			if err != nil {
				t.Fatal(err)
			}
			if out.ValuesOwed != 0 {
				t.Errorf("values owed = %d once written, want none", out.ValuesOwed)
			}
			if !f.svc.Health.SweepRequested(f.ctx) {
				t.Error("the edit wrote files the last sweep lists and asked for no sweep")
			}
			for _, path := range f.paths {
				if label, mbid := fileTag(t, path, tag.Label), fileTag(t, path, tag.MBReleaseID); label != "" || mbid != id {
					t.Errorf("%s has label %q and release %q, want none and %q", filepath.Base(path), label, mbid, id)
				}
			}
			f.wantOwed(t, "written", album)
		})
	}
}

// A track detached without writing its file keeps what the pass wrote there by
// the release it left.
func TestADetachCountsWhatThePassWroteIntoTheFile(t *testing.T) {
	t.Parallel()
	f := wrongReleaseFixture(t)
	track := itemAPIPID(f.items[2])
	got, err := f.svc.Editor.DetachItem(f.ctx, f.uc, track, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.ValuesOwed != 1 || got.StripsOwed != 1 || got.ReadOnly {
		t.Fatalf("detach = %+v, want its file's id and values owed", got)
	}
	got, err = f.svc.Editor.DetachItem(f.ctx, f.uc, track, true)
	if err != nil {
		t.Fatal(err)
	}
	if got.ValuesOwed != 0 || got.StripsOwed != 0 {
		t.Errorf("detach = %+v once written, want nothing owed", got)
	}
	if label := fileTag(t, f.paths[2], tag.Label); label != "" {
		t.Errorf("label = %q, want the pass's off the file", label)
	}
}

// What a save left owed is asked about until something has written it: the
// fix, here, or a scan of a file somebody else put right.
func TestTagsOwedAnswersUntilTheFilesAreWritten(t *testing.T) {
	t.Parallel()
	nomad := map[string]string{"ARTIST": "Nomad", "ALBUMARTIST": "Nomad"}
	f := openApprovalTracks(t, nil, approvalTrack{title: "One", album: "Wander", tags: nomad}, approvalTrack{title: "Two", album: "Wander", tags: nomad})
	first, second := itemAPIPID(f.items[0]), itemAPIPID(f.items[1])
	album, artist := apiPID(PrefixAlbum, f.item(t, 0).AlbumPID), apiPID(PrefixArtist, f.artistOf(t, 0, "Nomad"))
	f.wantOwed(t, "before", first)

	edit := func(pid string, fields map[string]string) {
		t.Helper()
		if _, err := f.svc.Editor.EditItemMetadata(f.ctx, f.uc, pid, fields, MetadataEditParams{Lock: true}); err != nil {
			t.Fatal(err)
		}
	}
	edit(first, map[string]string{"title": "Uno", "genre": "Dub"})
	edit(second, map[string]string{"title": "Dos"})
	if _, err := f.svc.Editor.EditEntity(f.ctx, "album", album, map[string]string{"label": "Tidal Works"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Editor.EditEntity(f.ctx, "artist", artist, map[string]string{"sort": "Nomad, The"}, MetadataEditParams{Lock: true}); err != nil {
		t.Fatal(err)
	}
	f.wantOwed(t, "edited", first, "album.label", "artist.sort", "genre", "title")
	f.wantOwed(t, "edited", album, "album.label", "artist.sort", "genre", "title")
	f.wantOwed(t, "edited", artist, "album.label", "artist.sort", "genre", "title")

	// Another program writes what the catalog holds.
	setFileTag(t, f.paths[0], tag.Title, "Uno")
	if _, err := f.svc.lib.Scan(f.ctx, waxbin.ScanRequest{Force: true}); err != nil {
		t.Fatal(err)
	}
	f.wantOwed(t, "the title tagged elsewhere", first, "album.label", "artist.sort", "genre")

	if _, err := f.svc.Editor.EditEntity(f.ctx, "artist", artist, map[string]string{"sort": "Nomad, The"}, MetadataEditParams{WriteBack: true, Lock: true, Force: true}); err != nil {
		t.Fatal(err)
	}
	f.wantUnsynced(t, "before the fix", 0, 1)
	if sum := f.fixUnsynced(t); sum.Filled != 2 {
		t.Fatalf("write fix %+v, want both tracks filled", sum)
	}
	for _, pid := range []string{first, second, album, artist} {
		f.wantOwed(t, "after the fix", pid)
	}
}

// What a write the file refused was to put there is owed until the file has it,
// whoever wrote it, though the refusal stays on record. A pid nothing is behind
// any more has no answer, and one that is no pid is refused.
func TestTagsOwedAfterAWriteTheFileRefused(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a folder cannot be made unwritable here")
	}
	ctx, svc, uc, path, pid := managedTrackFixture(t)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := svc.Editor.EditItemMetadata(ctx, uc, pid, map[string]string{"title": "Refused"}, MetadataEditParams{WriteBack: true}); err != nil {
		t.Fatal(err)
	}
	gone := "tr-01JZX5N8QW3F4V9T2B7KD3M9R6"
	emptyAlbum := "al-01JZX5N8QW3F4V9T2B7KD3M9R6"
	got, err := svc.Editor.TagsOwed(ctx, uc, []string{gone, pid, emptyAlbum})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].PID != pid || got[0].Unwritten || !slices.Equal(got[0].Keys, []string{"title"}) {
		t.Fatalf("owed = %+v, want the track alone, and its title", got)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	setFileTag(t, path, tag.Title, "Refused")
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	if got, err = svc.Editor.TagsOwed(ctx, uc, []string{pid}); err != nil || len(got) != 1 || got[0].Unwritten || len(got[0].Keys) != 0 {
		t.Errorf("tagged by another program and scanned, owed = %+v (%v), want nothing", got, err)
	}
	if _, err := svc.Editor.TagsOwed(ctx, uc, []string{"nonsense"}); KindOf(err) != KindInvalid {
		t.Errorf("no pid = %v, want it refused", err)
	}
}

// What no key tells is said apart: a file that plays several tracks takes no write
// of one of them, and owes nothing for it.
func TestTagsOwedSaysAWriteNoKeyTells(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCueFixture(t)
	pid, _, _ := carvedTracks(t, ctx, svc, uc)
	out, err := svc.Editor.EditItemMetadata(ctx, uc, pid, map[string]string{"title": "Refused"}, MetadataEditParams{WriteBack: true})
	if err != nil || len(out.Failures) == 0 {
		t.Fatalf("edit = %+v (%v), want the shared file to refuse it", out, err)
	}
	got, err := svc.Editor.TagsOwed(ctx, uc, []string{pid})
	if err != nil || len(got) != 1 || !got[0].Unwritten {
		t.Errorf("owed = %+v (%v), want a write said to have failed", got, err)
	}
}

// A rename reaches the files of songs somebody only produced, or was made the composer
// of in the editor, and those are asked about too: who has no song of their own is no
// stranger.
func TestTagsOwedReachesWhoIsCreditedBehindASong(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("a folder cannot be made unwritable here")
	}
	for _, role := range []model.ContributorRole{model.RoleProducer, model.RoleComposer} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			f := openApprovalTracks(t, nil, approvalTrack{title: "One", album: "Wander", tags: map[string]string{"ARTIST": "Nomad"}})
			p := MetadataEditParams{WriteBack: true, Lock: true, Force: true}
			if _, err := f.svc.Editor.SetItemCredits(f.ctx, f.uc, itemAPIPID(f.items[0]), string(role), []string{"Pia"}, p); err != nil {
				t.Fatal(err)
			}
			credits, err := f.svc.lib.Credits(f.ctx, f.items[0].PID)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(credits, func(c model.Contributor) bool { return c.Role == role })
			if i < 0 || credits[i].ArtistPID == "" {
				t.Fatalf("credits = %+v, want an artist as %s", credits, role)
			}
			pia, dir := apiPID(PrefixArtist, credits[i].ArtistPID), filepath.Dir(f.paths[0])
			if got := f.owed(t, pia); got == nil || len(got.Keys) != 0 {
				t.Errorf("before, their files owe %+v, want an answer of nothing", got)
			}
			if err := os.Chmod(dir, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			out, err := f.svc.Editor.RenameEntity(f.ctx, "artist", pia, map[string]string{"name": "Pia Renamed"}, p)
			if err != nil || len(out.Failures) == 0 {
				t.Fatalf("rename = %+v (%v), want the file to refuse it", out, err)
			}
			if got := f.owed(t, pia); got == nil || !slices.Contains(got.Keys, "credit."+string(role)) {
				t.Errorf("renamed, their files owe %+v, want their credit", got)
			}
		})
	}
}
