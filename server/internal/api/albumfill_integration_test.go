package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/service"
)

// demoPressing is the release the demo album's files name.
func demoPressing() *match.Release {
	return &match.Release{
		MBID: demoRelease, Title: "Bob's Demos", Artist: "Bob Demo", Media: 1,
		Barcode: "0724384260958", Label: "Basement", Country: "GB",
		Tracks: []match.ReleaseTrack{
			{Title: "Demo One", Disc: 1, Position: 1, TrackTotal: 2, Medium: "CD", DurationSec: 2},
			{Title: "Demo Two", Disc: 1, Position: 2, TrackTotal: 2, Medium: "CD", DurationSec: 3},
		},
	}
}

func fillAs(t *testing.T, h *harness, token, album string, body map[string]any, what string) AlbumFill {
	t.Helper()
	return decodeStatus[AlbumFill](t, postJSONAs(t, h, token, "/api/v1/albums/"+album+"/fill", body), 200, what)
}

// Whoever may curate an album fills it in from its release, and nobody
// else: an album they cannot see is not there, one they can is refused.
func TestAnUploaderFillsTheirAlbumIn(t *testing.T) {
	t.Parallel()
	h, bob := joinHarness(t, demoPressing())
	home := decode[Libraries](t, get(t, h.ts, "/api/v1/libraries", h.token)).Libraries[0].Pid
	elsewhere := decodeStatus[LibraryCreated](t, h.postJSON(t, "/api/v1/libraries", map[string]any{
		"name": "elsewhere", "path": t.TempDir(),
	}), 201, "a second library")
	account := func(name, lib string) string {
		wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{
			"username": name, "password": testPassword, "uploadEnabled": true,
			"libraryAccess": map[string]any{"mode": "granted", "libraryPids": []string{lib}},
		}), 201, "create "+name)
		return loginAs(t, h.ts, name, testPassword).Token
	}
	erin, away := account("erin", home), account("away", elsewhere.Pid)
	album := demoUpload(t, h, bob, "Demo One", "1", 2*time.Second)
	path := "/api/v1/albums/" + album + "/fill"
	refusedAs(t, postJSONAs(t, h, erin, path, nil), 403, "forbidden", "somebody else's fill")
	refusedAs(t, postJSONAs(t, h, away, path, nil), 404, "not-found", "a fill of an album out of sight")
	refusedAs(t, h.postJSON(t, "/api/v1/albums/al-nope/fill", nil), 404, "not-found", "an administrator's fill of no album")

	got := fillAs(t, h, bob, album, map[string]any{"writeBack": true}, "the uploader's fill")
	if want := []string{"barcode", "label", "country", "track_total", "disc_total", "media"}; !slices.Equal(got.Filled, want) ||
		got.Unanswered || got.UnknownRelease != nil || got.WriteBackFailures != nil {
		t.Fatalf("fill = %+v, want %q", got, want)
	}
	a := albumAs(t, h, bob, album)
	if deref(a.Barcode) != "0724384260958" || deref(a.Label) != "Basement" || deref(a.Media) != "CD" || deref(a.Country) != "GB" {
		t.Errorf("album = %+v, want the release's", a)
	}
	if again := fillAs(t, h, h.token, album, nil, "an administrator's fill"); again.Filled == nil || len(again.Filled) != 0 {
		t.Errorf("a second fill = %+v, want an empty list", again)
	}
}

// A fill says what it could not do: no release id to go by, a release
// MusicBrainz does not have, and each file that took no tag, by its name to
// the uploader and by its path to an administrator.
func TestAFillSaysWhatItCouldNotDo(t *testing.T) {
	t.Parallel()
	release := demoPressing()
	h, bob := joinHarness(t, release)
	album := demoUpload(t, h, bob, "Demo One", "1", 2*time.Second)
	name := func(mbid string) {
		t.Helper()
		wantStatus(t, h.patchJSON(t, "/api/v1/entities/album/"+album, map[string]any{"edits": map[string]string{"mbid": mbid}, "force": true}), 200, "naming the release")
	}
	name("")
	refusedAs(t, h.postJSON(t, "/api/v1/albums/"+album+"/fill", nil), 409, "conflict", "a fill with no release id")
	name(thirdReleaseID)
	if got := fillAs(t, h, bob, album, nil, "a fill from an unknown release"); got.UnknownRelease == nil || !*got.UnknownRelease || got.Unanswered || len(got.Filled) != 0 {
		t.Errorf("fill = %+v, want the release unknown", got)
	}
	name(demoRelease)

	lib := decode[Libraries](t, get(t, h.ts, "/api/v1/libraries", h.token)).Libraries[0].Pid
	wantStatus(t, h.putJSON(t, "/api/v1/libraries/"+lib+"/read-only", map[string]any{"readOnly": true}), 200, "read-only")
	got := fillAs(t, h, bob, album, map[string]any{"writeBack": true}, "a fill in a read-only library")
	if len(got.Filled) == 0 || got.WriteBackFailures == nil {
		t.Fatalf("fill = %+v, want it filled in the catalog and the file named", got)
	}
	for _, f := range *got.WriteBackFailures {
		if f.Path == nil || strings.Contains(*f.Path, "/") {
			t.Errorf("the uploader reads the file as %v, want its name alone", f.Path)
		}
	}
	release.Barcode = "075992749428"
	got = fillAs(t, h, h.token, album, map[string]any{"writeBack": true}, "an administrator's")
	if !slices.Equal(got.Filled, []string{"barcode"}) || got.WriteBackFailures == nil || !strings.Contains(deref((*got.WriteBackFailures)[0].Path), h.library) {
		t.Errorf("fill = %+v, want the barcode corrected, and the file by its path", got)
	}

	settings := decode[AdminSettings](t, get(t, h.ts, "/api/v1/admin/settings", h.token))
	settings.ReadOnly = true
	wantStatus(t, h.putJSON(t, "/api/v1/admin/settings", settings), 200, "turn read-only on")
	refusedAs(t, h.postJSON(t, "/api/v1/albums/"+album+"/fill", map[string]any{"writeBack": true}), 409, "read-only", "a fill into the files of a read-only server")
}

// An album says whether there is a release to fill it in from for the one
// reading it. A server with matching off has none, and says so when asked,
// after it has said who may ask.
func TestAnAlbumSaysWhetherItCanBeFilledIn(t *testing.T) {
	t.Parallel()
	for _, matching := range []bool{true, false} {
		t.Run(fmt.Sprintf("matching %v", matching), func(t *testing.T) {
			t.Parallel()
			h, bob := uploaderHarness(t, func(cfg *service.Config) {
				if matching {
					cfg.MatchSource = &cannedSource{releases: []*match.Release{demoPressing()}}
				}
			})
			wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{"username": "erin", "password": testPassword}), 201, "another account")
			erin := loginAs(t, h.ts, "erin", testPassword).Token
			album := demoUpload(t, h, bob, "Demo One", "1", 2*time.Second)
			name := func(mbid string) {
				t.Helper()
				wantStatus(t, h.patchJSON(t, "/api/v1/entities/album/"+album, map[string]any{"edits": map[string]string{"mbid": mbid}, "force": true}), 200, "naming the release")
			}
			wantFill := func(token, who string, want bool) {
				t.Helper()
				if may := albumAs(t, h, token, album).MayFill; (may != nil) != want || want && !*may {
					t.Errorf("%s: mayFill = %v, want %v", who, may, want)
				}
			}
			wantFill(bob, "the uploader", matching)
			wantFill(h.token, "an administrator", matching)
			wantFill(erin, "somebody else", false)
			path := "/api/v1/albums/" + album + "/fill"
			if !matching {
				if e := refusedAs(t, postJSONAs(t, h, bob, path, nil), 501, "feature-unavailable", "a fill with matching off"); (*e.Params)["feature"] != "matching" {
					t.Errorf("params = %v, want the feature matching", e.Params)
				}
			}
			refusedAs(t, postJSONAs(t, h, erin, path, nil), 403, "forbidden", "somebody else's fill")
			name("")
			wantFill(bob, "the uploader of an album with no release id", false)
		})
	}
}
