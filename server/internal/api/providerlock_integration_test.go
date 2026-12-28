package api

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/colespringer/waxdeck/fixtures"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/service"
)

const (
	nightfallReleaseID = "0a1b2c3d-0000-4000-8000-00000000000a"
	nightfallGroupID   = "0a1b2c3d-0000-4000-8000-00000000000b"
	otherReleaseID     = "0a1b2c3d-0000-4000-8000-00000000000c"
	thirdReleaseID     = "0a1b2c3d-0000-4000-8000-00000000000d"
)

// approvedNightfall is the messy album with its match applied, so every
// field of it holds MusicBrainz's value under the approval's lock, and its
// tracks in order.
func approvedNightfall(t *testing.T) (*harness, []string) {
	t.Helper()
	h := newHarnessWith(t, func(cfg *service.Config) {
		rel := nightfallRelease()
		rel.MBID, rel.ReleaseGroupMBID = nightfallReleaseID, nightfallGroupID
		cfg.MatchSource = &cannedSource{releases: []*match.Release{rel}}
	})
	if _, err := fixtures.Generate(filepath.Join(h.library, "nightfall"), messyNightfallSpecs()...); err != nil {
		t.Fatal(err)
	}
	h.rescanAndWait(t)
	pids := []string{}
	for _, title := range []string{"Harbor Lights", "Copper Sky", "Meridian Line"} {
		pids = append(pids, h.itemTitled(t, h.token, title).Pid)
	}
	if e := getReview(t, h, h.rematchAndWait(t, pids[0])); e.Status != "auto-applied" {
		t.Fatalf("entry = %s, want auto-applied", e.Status)
	}
	for _, field := range []string{"title", "artist", "album"} {
		wantLockedFrom(t, h, pids[0], field, "enrichment")
	}
	return h, pids
}

// wantLockedFrom checks a field is locked and says where its value came from.
func wantLockedFrom(t *testing.T, h *harness, pid, field, source string) {
	t.Helper()
	md := h.itemMeta(t, pid)
	i := slices.IndexFunc(md.Provenance, func(p FieldProvenance) bool { return p.Field == field })
	if i < 0 || string(md.Provenance[i].Source) != source || !slices.Contains(md.LockedFields, field) {
		t.Fatalf("%s = %+v, locked %v; want it locked, from %s", field, md.Provenance, md.LockedFields, source)
	}
}

func editFields(t *testing.T, h *harness, pid string, body map[string]any) *http.Response {
	t.Helper()
	return h.patchJSON(t, "/api/v1/items/"+pid+"/metadata", body)
}

func setLocks(t *testing.T, h *harness, pid string, locked bool, fields ...string) {
	t.Helper()
	wantStatus(t, h.putJSON(t, "/api/v1/items/"+pid+"/locks", map[string]any{"fields": fields, "locked": locked}), 200, "locks")
}

// What an approval wrote is locked against scans alone: a person's edit
// lands without force and is the person's from then on.
func TestAnApprovedFieldTakesAnEditWithoutForce(t *testing.T) {
	t.Parallel()
	h, pids := approvedNightfall(t)

	wantStatus(t, editFields(t, h, pids[0], map[string]any{
		"fields": map[string]string{"title": "Harbour Lights", "artist": "Cardinal Waves"}}), 200, "editing an approved title and artist")
	md := h.itemMeta(t, pids[0])
	if md.Fields["title"] != "Harbour Lights" || md.Fields["artist"] != "Cardinal Waves" {
		t.Fatalf("fields = %v, want the edit's", md.Fields)
	}
	wantLockedFrom(t, h, pids[0], "title", "user")
	wantLockedFrom(t, h, pids[0], "artist", "user")

	wantStatus(t, h.putJSON(t, "/api/v1/items/"+pids[1]+"/credits", map[string]any{"role": "artist", "names": []string{"Ada", "Bo"}}),
		200, "crediting an approved track's performers")
	wantLockedFrom(t, h, pids[1], "credit.artist", "user")

	res := metadataCommit(t, h, pids[2], map[string]any{
		"fields":  map[string]string{"title": "Meridian"},
		"credits": []map[string]any{{"role": "artist", "names": []string{"Cy"}}},
	})
	if got := commitStatuses(res); !slices.Equal(got, []string{"fields=committed", "credit[artist]=committed"}) {
		t.Fatalf("commit = %v, want both parts committed", got)
	}
}

// The lock button on a value that came with the file keeps an edit out.
func TestALockSetByHandOnATaggedTitleStillHolds(t *testing.T) {
	t.Parallel()
	h, pid, _ := nightfallLibrary(t, nil)
	setLocks(t, h, pid, true, "title")
	wantLockedFrom(t, h, pid, "title", "tag")
	refusedAs(t, editFields(t, h, pid, map[string]any{"fields": map[string]string{"title": "Else"}}), 409, "field-locked", "editing a title locked by hand")
}

// The lock button on an approved value, locked already, makes the lock a
// person's under each name it goes by, until the button takes it off.
func TestALockSetByHandOnAnApprovedTitleStillHolds(t *testing.T) {
	t.Parallel()
	h, pids := approvedNightfall(t)
	pid := pids[0]
	setLocks(t, h, pid, true, "title", "artist")

	wantFieldLocked(t, editFields(t, h, pid, map[string]any{"fields": map[string]string{"title": "Else"}}), "title")
	// A provider's lock beside it is not what is named.
	wantFieldLocked(t, editFields(t, h, pid, map[string]any{"fields": map[string]string{"album": "Else", "title": "Else"}}), "title")
	wantFieldLocked(t, h.putJSON(t, "/api/v1/items/"+pid+"/credits", map[string]any{"role": "artist", "names": []string{"Else"}}), "artist")
	wantStatus(t, editFields(t, h, pid, map[string]any{"fields": map[string]string{"title": "Forced"}, "force": true}), 200, "forcing")

	setLocks(t, h, pid, false, "credit.artist")
	if md := h.itemMeta(t, pid); slices.Contains(md.LockedFields, "artist") || slices.Contains(md.LockedFields, "credit.artist") {
		t.Fatalf("locked = %v, want the artist let go", md.LockedFields)
	}
	wantStatus(t, editFields(t, h, pid, map[string]any{"fields": map[string]string{"artist": "Else"}}), 200, "editing an unlocked artist")
}

// wantFieldLocked checks a refusal over a lock names the field.
func wantFieldLocked(t *testing.T, resp *http.Response, field string) {
	t.Helper()
	e := decodeStatus[Error](t, resp, 409, "an edit over a person's lock")
	if string(e.Code) != "field-locked" || !strings.HasSuffix(e.Message, ": "+field) {
		t.Fatalf("refusal = %+v, want field-locked naming %s", e, field)
	}
}

// A lock taken off by hand is no person's when the next approval locks the
// field again.
func TestAnApprovalAfterAnUnlockGivesWay(t *testing.T) {
	t.Parallel()
	h, pids := approvedNightfall(t)
	setLocks(t, h, pids[0], true, "title")
	setLocks(t, h, pids[0], false, "title")
	wantStatus(t, editFields(t, h, pids[0], map[string]any{"fields": map[string]string{"title": "Harbor Lites"}, "lock": false}), 200, "an edit that locks nothing")
	if e := getReview(t, h, h.rematchAndWait(t, pids[0])); e.Status != "auto-applied" {
		t.Fatalf("entry = %s, want auto-applied", e.Status)
	}
	wantLockedFrom(t, h, pids[0], "title", "enrichment")
	wantStatus(t, editFields(t, h, pids[0], map[string]any{"fields": map[string]string{"title": "Harbour Lights"}}), 200, "editing the title approved again")
}

// A bulk edit lands on what an approval locked, and only on that: a lock a
// person set refuses the whole batch, or is skipped and listed.
func TestABulkEditPassesAnApprovalsLocksOnly(t *testing.T) {
	t.Parallel()
	h, pids := approvedNightfall(t)
	bulk := func(body map[string]any) *http.Response {
		t.Helper()
		body["itemPids"] = pids
		return h.postJSON(t, "/api/v1/items/bulk-edit", body)
	}
	album := *h.itemMeta(t, pids[0]).AlbumPid

	out := decodeStatus[BulkEditResult](t, bulk(map[string]any{"fields": map[string]string{"album": "Nightfall"}}), 200, "bulk edit")
	if len(out.Edited) != 3 || len(out.Skipped) != 0 {
		t.Fatalf("edited %v, skipped %v; want all three edited", out.Edited, out.Skipped)
	}
	// One batch over every member renames the album in place.
	if out.ResultingAlbumPid == nil || *out.ResultingAlbumPid != album {
		t.Fatalf("resulting album = %v, want %s kept", out.ResultingAlbumPid, album)
	}

	setLocks(t, h, pids[1], true, "year")
	years := map[string]string{"year": "1999"}
	wantFieldLocked(t, bulk(map[string]any{"fields": years}), "year")
	if got := h.itemMeta(t, pids[0]).Fields["year"]; got != "2014" {
		t.Fatalf("year after a refused batch = %q, want nothing moved", got)
	}
	out = decodeStatus[BulkEditResult](t, bulk(map[string]any{"fields": years, "skipLocked": true}), 200, "bulk edit skipping locked")
	if !slices.Equal(out.Edited, []string{pids[0], pids[2]}) || !slices.Equal(out.Skipped, []string{pids[1]}) {
		t.Fatalf("edited %v, skipped %v; want the person's lock alone skipped", out.Edited, out.Skipped)
	}

	setLocks(t, h, pids[0], true, "year")
	setLocks(t, h, pids[2], true, "year")
	out = decodeStatus[BulkEditResult](t, bulk(map[string]any{"fields": years, "skipLocked": true}), 200, "bulk edit skipping every item")
	if len(out.Edited) != 0 || !slices.Equal(out.Skipped, pids) {
		t.Fatalf("edited %v, skipped %v; want all three skipped", out.Edited, out.Skipped)
	}
}

// An approved album and its artist take a corrected name without force.
func TestAnApprovedAlbumIsRenamedWithoutForce(t *testing.T) {
	t.Parallel()
	h, pids := approvedNightfall(t)
	md := h.itemMeta(t, pids[0])
	rename := func(entity string, fields map[string]string) *http.Response {
		t.Helper()
		return h.postJSON(t, "/api/v1/entities/"+entity+"/rename", map[string]any{"fields": fields})
	}
	album, artist := "album/"+*md.AlbumPid, "artist/"+*md.ArtistPid

	res := decodeStatus[EntityRenameResult](t, rename(album, map[string]string{"album": "Nightfall"}), 200, "renaming an approved album")
	if res.EntityPid != *md.AlbumPid || res.Members != 3 {
		t.Fatalf("rename = %+v, want the album kept with its three tracks", res)
	}
	wantStatus(t, rename(artist, map[string]string{"name": "Cardinal Waves"}), 200, "renaming an approved artist")
	if got := h.itemMeta(t, pids[2]).Fields; got["album"] != "Nightfall" || got["artist"] != "Cardinal Waves" {
		t.Fatalf("fields = %v, want both renames", got)
	}
}

// A rename moves every member, so one a person locked on any refuses it.
func TestARenameStillRefusesOverAMembersHandLock(t *testing.T) {
	t.Parallel()
	h, pids := approvedNightfall(t)
	md := h.itemMeta(t, pids[0])
	renameArtist := func() *http.Response {
		t.Helper()
		return h.postJSON(t, "/api/v1/entities/artist/"+*md.ArtistPid+"/rename", map[string]any{"fields": map[string]string{"name": "Else"}})
	}
	// A credit in a role of its own moves with the artist too.
	produced := "/api/v1/items/" + pids[2] + "/credits"
	wantStatus(t, h.putJSON(t, produced, map[string]any{"role": "producer", "names": []string{"The Cardinal Waves"}}), 200, "crediting a producer")
	refusedAs(t, renameArtist(), 409, "field-locked", "renaming over a producer credit a person locked")
	setLocks(t, h, pids[2], false, "credit.producer")

	setLocks(t, h, pids[1], true, "album", "credit.artist")
	for entity, fields := range map[string]map[string]string{
		"album/" + *md.AlbumPid:                {"album": "Else"},
		"release-group/" + *md.ReleaseGroupPid: {"album": "Else"},
	} {
		wantFieldLocked(t, h.postJSON(t, "/api/v1/entities/"+entity+"/rename", map[string]any{"fields": fields}), "album")
	}
	wantFieldLocked(t, renameArtist(), "artist")
}

// An album's id from an approval takes a person's, whose own lock then
// refuses the next.
func TestAnApprovedAlbumsReleaseIDTakesAnEditWithoutForce(t *testing.T) {
	t.Parallel()
	h, pids := approvedNightfall(t)
	album := "/api/v1/entities/album/" + *h.itemMeta(t, pids[0]).AlbumPid
	set := func(id string) *http.Response {
		t.Helper()
		return h.patchJSON(t, album, map[string]any{"edits": map[string]string{"mbid": id}})
	}
	wantStatus(t, set(otherReleaseID), 200, "editing an approved release id")
	if got := entityCuration(t, h, "album", *h.itemMeta(t, pids[0]).AlbumPid); got.Values["mbid"] != otherReleaseID {
		t.Fatalf("curation = %+v, want the person's id", got)
	}
	wantFieldLocked(t, set(thirdReleaseID), "mbid")
}

// A track's recording id kept out of the file because another track holds
// it still gives way under an approval's lock, and holds under a person's.
func TestAnApprovedRecordingIDAnotherTrackHoldsTakesAnEdit(t *testing.T) {
	t.Parallel()
	h, pids := approvedNightfall(t)
	uc, err := h.svc.Grants.UserCtxByID(context.Background(), adminUserID(t, h))
	if err != nil {
		t.Fatal(err)
	}
	edit := func() error {
		_, err := h.svc.Editor.EditItemMetadata(context.Background(), uc, pids[0],
			map[string]string{"mbid": "00000000-0000-4000-8000-000000000002"}, service.MetadataEditParams{WriteBack: true, Lock: true})
		return err
	}
	setLocks(t, h, pids[0], true, "mbid")
	if err := edit(); service.KindOf(err) != service.KindLocked {
		t.Fatalf("over a person's lock = %v, want refused", err)
	}
	setLocks(t, h, pids[0], false, "mbid")
	if e := getReview(t, h, h.rematchAndWait(t, pids[0])); e.Status != "auto-applied" {
		t.Fatalf("entry = %s, want auto-applied", e.Status)
	}
	wantLockedFrom(t, h, pids[0], "mbid", "enrichment")
	if err := edit(); err != nil {
		t.Fatalf("over an approval's lock = %v, want it to land", err)
	}
}
