package api

import (
	"maps"
	"net/url"
	"testing"

	"github.com/colespringer/waxdeck/fixtures"
)

// An album starred before its song joined the library's album of the release is among
// a Subsonic client's favourites after that as the library's, and as itself again once
// the approval is taken back.
func TestAStarredDownloadStaysAmongTheFavourites(t *testing.T) {
	t.Parallel()
	const releaseID, groupID = "6a1f4c2e-8b3d-4e5f-9a0b-1c2d3e4f5a6b", "7b2e5d3f-9c4e-4f60-8b1c-2d3e4f5a6b7c"
	release := nightfallRelease()
	release.MBID, release.ReleaseGroupMBID = releaseID, groupID
	h, _, _ := nightfallLibraryOf(t, release, func(specs []fixtures.Spec) {
		for i := range specs[:2] {
			maps.Copy(specs[i].Tags, map[string]string{"ARTIST": release.Artist, "ALBUMARTIST": release.Artist, "DATE": "2014",
				"TRACKNUMBER": string(rune('1' + i)), "MUSICBRAINZ_ALBUMID": releaseID, "MUSICBRAINZ_RELEASEGROUPID": groupID})
		}
		specs[2].Tags["ALBUM"] = "Uploads"
	})
	secret := newSubsonicSecret(t, h)
	song := h.itemTitled(t, h.token, "Meridian Line").Pid
	albumOf := func(pid string) string {
		return deref(decode[Item](t, get(t, h.ts, "/api/v1/items/"+pid, h.token)).AlbumPid)
	}
	own, theirs := albumOf(song), albumOf(h.itemTitled(t, h.token, "Harbor Lights").Pid)
	favourites := func(when, want string) {
		t.Helper()
		starred := jlist(jmap(mustOK(t, h, secret, "test", "getStarred2", "")["starred2"])["album"])
		list := jlist(jmap(mustOK(t, h, secret, "test", "getAlbumList2", "&type=starred")["albumList2"])["album"])
		if len(starred) != 1 || jmap(starred[0])["id"] != want || len(list) != 1 || jmap(list[0])["id"] != want {
			t.Errorf("%s, the favourites are %v and %v, want just %s", when, starred, list, want)
		}
	}
	mustOK(t, h, secret, "test", "star", "&albumId="+url.QueryEscape(own))
	favourites("starred", own)
	id := h.approveRematch(t, song)
	if got := albumOf(song); got != theirs {
		t.Fatalf("approved, the song is on %s, want the library's album %s", got, theirs)
	}
	favourites("approved", theirs)
	wantStatus(t, h.postJSON(t, "/api/v1/review/queue/"+id+"/revert", nil), 200, "revert")
	favourites("undone", own)
}
