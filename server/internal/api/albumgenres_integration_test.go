package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/colespringer/waxlabel/tag"

	"github.com/colespringer/waxdeck/fixtures"
)

// genreAlbum scans an album of tracks "Track 1" on into the library, each
// with the genres given it, and answers its pid.
func genreAlbum(t *testing.T, h *harness, genres ...string) string {
	t.Helper()
	dir := filepath.Join(h.library, "Split Album")
	for i, g := range genres {
		n := fmt.Sprint(i + 1)
		tags := map[string]string{
			"TITLE": "Track " + n, "ARTIST": "Many Tags", "ALBUMARTIST": "Many Tags", "ALBUM": "Split Album", "TRACKNUMBER": n,
		}
		if g != "" {
			tags["GENRE"] = g
		}
		if _, err := fixtures.Generate(dir, fixtures.Spec{
			Name: "split" + n, Codec: fixtures.CodecFLAC, Duration: time.Duration(i+2) * 700 * time.Millisecond, Tags: tags,
		}); err != nil {
			t.Fatal(err)
		}
	}
	h.rescanAndWait(t)
	return deref(h.itemTitled(t, h.token, "Track 1").AlbumPid)
}

// genresHeld are the genres of the tracks genreAlbum scanned.
func genresHeld(t *testing.T, h *harness, n int) []string {
	t.Helper()
	out := make([]string, n)
	for i := range out {
		out[i] = h.itemMeta(t, h.itemTitled(t, h.token, fmt.Sprint("Track ", i+1)).Pid).Fields["genre"]
	}
	return out
}

func wantGenres(t *testing.T, h *harness, what string, want ...string) {
	t.Helper()
	if got := genresHeld(t, h, len(want)); !slices.Equal(got, want) {
		t.Errorf("%s: the tracks' genres = %q, want %q", what, got, want)
	}
}

func wantAlbumGenres(t *testing.T, d AlbumDetail, tracks int, want ...AlbumGenre) {
	t.Helper()
	var got []AlbumGenre
	if d.Genres != nil {
		got = *d.Genres
	}
	if !slices.Equal(got, want) || d.TrackCount == nil || *d.TrackCount != tracks {
		t.Errorf("the album's genres = %+v of %v tracks, want %+v of %d", got, d.TrackCount, want, tracks)
	}
}

func editGenres(t *testing.T, h *harness, album string, body map[string]any) *http.Response {
	t.Helper()
	return h.patchJSON(t, "/api/v1/albums/"+album+"/genres", body)
}

func TestEditAlbumGenresKeepsATracksOwn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	album := genreAlbum(t, h, "Rock", "Rock", "Rock; Dub")
	wantAlbumGenres(t, albumAs(t, h, h.token, album), 3, AlbumGenre{Name: "Rock", TrackCount: 3}, AlbumGenre{Name: "Dub", TrackCount: 1})

	res := decodeStatus[BulkEditResult](t, editGenres(t, h, album, map[string]any{"add": []string{"Ska"}, "writeBack": true}), 200, "adding a genre")
	if len(res.Edited) != 3 || len(res.Skipped) != 0 || res.WriteBackFailures != nil || res.ResultingAlbumPid != nil {
		t.Errorf("the answer = %+v, want three tracks edited", res)
	}
	wantGenres(t, h, "after adding", "Rock; Ska", "Rock; Ska", "Rock; Dub; Ska")
	third := h.itemTitled(t, h.token, "Track 3")
	if deref(third.AlbumPid) != album {
		t.Errorf("the album is %s now, want %s kept", deref(third.AlbumPid), album)
	}
	if got := fileTagsOf(t, h, third.Pid)[tag.Genre]; got != "Rock; Dub; Ska" {
		t.Errorf("the file's genre = %q, want all three", got)
	}

	// Taken off the one track that has it, which alone is edited.
	res = decodeStatus[BulkEditResult](t, editGenres(t, h, album, map[string]any{"remove": []string{"dub"}, "force": true}), 200, "removing a genre")
	if !slices.Equal(res.Edited, []string{third.Pid}) {
		t.Errorf("edited %v, want the one track that had it", res.Edited)
	}
	wantGenres(t, h, "after removing", "Rock; Ska", "Rock; Ska", "Rock; Ska")
	wantAlbumGenres(t, albumAs(t, h, h.token, album), 3, AlbumGenre{Name: "Rock", TrackCount: 3}, AlbumGenre{Name: "Ska", TrackCount: 3})

	// Nothing to do is no edit, whoever holds the locks.
	res = decodeStatus[BulkEditResult](t, editGenres(t, h, album, map[string]any{"add": []string{"rock"}, "remove": []string{"Dub"}}), 200, "nothing to change")
	if len(res.Edited) != 0 || len(res.Skipped) != 0 {
		t.Errorf("a change nobody needed = %+v, want nothing edited", res)
	}
}

func TestEditAlbumGenresGivesTracksWithNoneTheirFirst(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	album := genreAlbum(t, h, "", "")
	wantAlbumGenres(t, albumAs(t, h, h.token, album), 2)
	// The vocabulary spells it.
	wantStatus(t, editGenres(t, h, album, map[string]any{"add": []string{"rap"}}), 200, "a first genre")
	wantGenres(t, h, "after adding", "Hip Hop", "Hip Hop")
}

// An edit locks what it writes, so the clean-up that spells a genre as the
// vocabulary does never reaches it again: the edit does it, whatever else the
// tracks keep, on an album just scanned.
func TestAGenreEditSpellsWhatItKeeps(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	album := genreAlbum(t, h, "Rap; rock", "Rap; Rock")
	wantStatus(t, editGenres(t, h, album, map[string]any{"add": []string{"Ska"}}), 200, "the album's genres")
	wantGenres(t, h, "after the album's edit", "Hip Hop; Rock; Ska", "Hip Hop; Rock; Ska")

	first := h.itemTitled(t, h.token, "Track 1").Pid
	wantStatus(t, h.patchJSON(t, "/api/v1/items/"+first+"/metadata", map[string]any{
		"fields": map[string]string{"genre": "rap; Klunk; Hip-Hop"}, "force": true,
	}), 200, "a track's own genre")
	wantStatus(t, h.postJSON(t, "/api/v1/items/bulk-edit", map[string]any{
		"itemPids": []string{h.itemTitled(t, h.token, "Track 2").Pid}, "fields": map[string]string{"genre": "dnb"}, "force": true,
	}), 200, "a bulk edit's genre")
	wantGenres(t, h, "after the tracks' edits", "Hip Hop; Klunk", "Drum & Bass")
}

func TestEditAlbumGenresTwiceIsNotRefusedByItsOwnLock(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	album := genreAlbum(t, h, "Rock", "Rock; Dub")
	wantStatus(t, editGenres(t, h, album, map[string]any{"add": []string{"Ska"}}), 200, "the first edit")
	refusedAs(t, editGenres(t, h, album, map[string]any{"add": []string{"Jazz"}}), 409, "field-locked", "a second one over its locks")
	wantGenres(t, h, "after the refusal", "Rock; Ska", "Rock; Dub; Ska")
	wantStatus(t, editGenres(t, h, album, map[string]any{"add": []string{"Jazz"}, "force": true}), 200, "a second one with force")
	wantGenres(t, h, "after the second", "Rock; Ska; Jazz", "Rock; Dub; Ska; Jazz")

	// With lock off a track is left unlocked.
	wantStatus(t, editGenres(t, h, album, map[string]any{"remove": []string{"Jazz"}, "force": true, "lock": false}), 200, "an edit that locks nothing")
	wantStatus(t, editGenres(t, h, album, map[string]any{"add": []string{"Funk"}}), 200, "one after it, without force")
}

func TestEditAlbumGenresReportsAnUnwritableFile(t *testing.T) {
	t.Parallel()
	skipWithoutUnwritablePaths(t)
	h := newHarness(t)
	album := genreAlbum(t, h, "Rock", "Rock")
	dir := filepath.Join(h.library, "Split Album")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	res := decodeStatus[BulkEditResult](t, editGenres(t, h, album, map[string]any{"add": []string{"Ska"}, "writeBack": true}), 200, "an edit no file takes")
	if len(res.Edited) != 2 || res.WriteBackFailures == nil || len(*res.WriteBackFailures) != 2 {
		t.Errorf("the answer = %+v, want both edited and both files named", res)
	}
	wantGenres(t, h, "after it", "Rock; Ska", "Rock; Ska")
}

func TestEditAlbumGenresRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	album := genreAlbum(t, h, "Rock")
	for what, body := range map[string]map[string]any{
		"no genre named":         {"writeBack": true},
		"an empty name":          {"add": []string{" "}},
		"one added and removed":  {"add": []string{"Rap"}, "remove": []string{"Hip Hop"}},
		"two names in one entry": {"add": []string{"Ska; Rock"}, "remove": []string{"rock"}},
	} {
		refusedAs(t, editGenres(t, h, album, body), 400, "invalid-request", what)
	}
	refusedAs(t, editGenres(t, h, "al-01JZX5N8QW3F4V9T2B7KD3M9R6", map[string]any{"add": []string{"Ska"}}), 404, "not-found", "an album that is not there")
	wantGenres(t, h, "after the refusals", "Rock")
}

// The same change over tracks picked by hand, which a genre field replaces
// whole.
func TestBulkGenreAddOverMixedTracks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	genreAlbum(t, h, "Rock", "Jazz; Dub", "")
	var pids []string
	for i := range 3 {
		pids = append(pids, h.itemTitled(t, h.token, fmt.Sprint("Track ", i+1)).Pid)
	}
	bulk := func(body map[string]any) *http.Response {
		body["itemPids"] = pids
		return h.postJSON(t, "/api/v1/items/bulk-edit", body)
	}
	res := decodeStatus[BulkEditResult](t, bulk(map[string]any{
		"genres": map[string]any{"add": []string{"Rock"}, "remove": []string{"Dub"}},
	}), 200, "a genre change alone")
	if !slices.Equal(res.Edited, pids[1:]) {
		t.Errorf("edited %v, want the two it changes", res.Edited)
	}
	wantGenres(t, h, "after it", "Rock", "Jazz; Rock", "Rock")

	// Beside a field, which goes to every track, in one batch.
	res = decodeStatus[BulkEditResult](t, bulk(map[string]any{
		"fields": map[string]string{"year": "1999"}, "genres": map[string]any{"add": []string{"Jazz"}}, "force": true,
	}), 200, "a genre change beside a year")
	if !slices.Equal(res.Edited, pids) {
		t.Errorf("edited %v, want all three", res.Edited)
	}
	wantGenres(t, h, "after both", "Rock; Jazz", "Jazz; Rock", "Rock; Jazz")
	for _, pid := range pids {
		if got := h.itemMeta(t, pid).Fields["year"]; got != "1999" {
			t.Errorf("%s: year = %q, want 1999", pid, got)
		}
	}

	// A track whose genre a person locked is passed over where asked, and
	// only where the change would touch it.
	res = decodeStatus[BulkEditResult](t, bulk(map[string]any{
		"genres": map[string]any{"remove": []string{"Rock"}}, "skipLocked": true,
	}), 200, "over locked genres")
	if len(res.Edited) != 0 || len(res.Skipped) != 3 {
		t.Errorf("the answer = %+v, want all three passed over", res)
	}

	refusedAs(t, bulk(map[string]any{}), 400, "invalid-request", "nothing to change")
	refusedAs(t, bulk(map[string]any{
		"fields": map[string]string{"genre": "Pop"}, "genres": map[string]any{"add": []string{"Ska"}},
	}), 400, "invalid-request", "both ways at once")
}
