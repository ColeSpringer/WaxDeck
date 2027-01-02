package api

import (
	"slices"
	"testing"
	"time"
)

// holderOf reads an entity field's lock: whose it is, "" for none.
func holderOf(t *testing.T, h *harness, path, field string) (by, name string) {
	t.Helper()
	cur := decodeStatus[EntityCuration](t, get(t, h.ts, path+"/curation", h.token), 200, "curation")
	for _, row := range cur.Curated {
		if row.Field == field && row.Locked {
			return deref(row.LockSource), deref(row.LockProviderName)
		} else if row.Field == field && row.LockSource != nil {
			t.Errorf("%s is unlocked and names %q as its holder", field, *row.LockSource)
		}
	}
	return "", ""
}

func setEntityLocks(t *testing.T, h *harness, path string, locked bool, fields ...string) []string {
	t.Helper()
	return decodeStatus[LocksResult](t, h.putJSON(t, path+"/locks", map[string]any{"fields": fields, "locked": locked}), 200, "locks").LockedFields
}

// A match's locks and a person's are told apart on an item, on its picture and
// on its album, and a field of any entity is locked and let go without an edit.
// What a person locked takes their own force.
func TestALockSaysWhoseItIs(t *testing.T) {
	t.Parallel()
	h, pids := approvedNightfall(t)
	detail := h.itemMeta(t, pids[0])
	album := "/api/v1/entities/album/" + deref(detail.AlbumPid)

	title := func() FieldProvenance {
		md := h.itemMeta(t, pids[0])
		i := slices.IndexFunc(md.Provenance, func(p FieldProvenance) bool { return p.Field == "title" })
		if i < 0 {
			t.Fatalf("provenance = %+v, want the title's row", md.Provenance)
		}
		return md.Provenance[i]
	}
	if p := title(); deref(p.LockSource) != "enrichment" || deref(p.LockProvider) != "musicbrainz" || deref(p.LockProviderName) != "MusicBrainz" {
		t.Errorf("the title's lock = %+v, want the match's", p)
	}
	setLocks(t, h, pids[0], true, "title")
	if p := title(); deref(p.LockSource) != "user" || p.LockProvider != nil || p.Source != "enrichment" {
		t.Errorf("the title's lock = %+v, want a person's on the match's value", p)
	}

	if by, name := holderOf(t, h, album, "mbid"); by != "enrichment" || name != "MusicBrainz" {
		t.Errorf("the release id is locked by %q (%q), want the match", by, name)
	}
	if got := setEntityLocks(t, h, album, true, "label", "mbid"); !slices.Contains(got, "label") || !slices.Contains(got, "mbid") {
		t.Errorf("locked = %v, want the label and the id", got)
	}
	for _, field := range []string{"label", "mbid"} {
		if by, _ := holderOf(t, h, album, field); by != "user" {
			t.Errorf("%s is locked by %q, want a person", field, by)
		}
	}
	edit := map[string]any{"edits": map[string]string{"label": "Typed"}}
	refusedAs(t, h.patchJSON(t, album, edit), 409, "field-locked", "an edit of the locked label")
	if got := setEntityLocks(t, h, album, false, "label"); slices.Contains(got, "label") {
		t.Errorf("locked = %v, want the label let go", got)
	}
	wantStatus(t, h.patchJSON(t, album, edit), 200, "an edit of the label let go")

	for path, field := range map[string]string{
		"/api/v1/entities/artist/" + deref(detail.ArtistPid):              "sort",
		"/api/v1/entities/release-group/" + deref(detail.ReleaseGroupPid): "type",
	} {
		if got := setEntityLocks(t, h, path, true, field); !slices.Contains(got, field) {
			t.Errorf("%s: locked = %v, want the %s", path, got, field)
		}
		if by, _ := holderOf(t, h, path, field); by != "user" {
			t.Errorf("%s: %s is locked by %q, want a person", path, field, by)
		}
		refusedAs(t, h.putJSON(t, path+"/locks", map[string]any{"fields": []string{"barcode"}, "locked": true}), 400, "invalid-request", "a field it has not")
	}
	refusedAs(t, h.putJSON(t, "/api/v1/entities/album/al-01JZX5N8QW3F4V9T2B7KD3M9R6/locks", map[string]any{"fields": []string{"label"}, "locked": true}),
		404, "not-found", "no such album")
}

// A pin says whose it is as a field's lock does.
func TestAPinSaysWhoseItIs(t *testing.T) {
	t.Parallel()
	h, pids := approvedNightfall(t)
	setLocks(t, h, pids[0], true, "art")
	roles := decodeStatus[ArtRoles](t, get(t, h.ts, "/api/v1/items/"+pids[0]+"/art-roles", h.token), 200, "art roles")
	if front := artRoleNamed(t, roles, "front"); deref(front.LockSource) != "user" {
		t.Errorf("the front = %+v, want a person's pin", front)
	}
}

// Whoever brought all of an album in locks the fields they may edit, and no
// others, and an account that may not edit it locks none.
func TestAnUploaderLocksWhatTheyMayEdit(t *testing.T) {
	t.Parallel()
	h, _ := joinHarness(t)
	account := func(name string) string {
		wantStatus(t, h.postJSON(t, "/api/v1/users", map[string]any{"username": name, "password": testPassword, "uploadEnabled": true}), 201, "create "+name)
		return loginAs(t, h.ts, name, testPassword).Token
	}
	dana, erin := account("dana"), account("erin")
	album := demoUpload(t, h, dana, "Demo One", "1", 2*time.Second)
	path := "/api/v1/entities/album/" + album + "/locks"
	body := func(field string) map[string]any { return map[string]any{"fields": []string{field}, "locked": true} }
	wantStatus(t, reqAs(t, h, "PUT", path, dana, body("label")), 200, "the uploader's label")
	refusedAs(t, reqAs(t, h, "PUT", path, dana, body("mbid")), 403, "forbidden", "the uploader's release id")
	refusedAs(t, reqAs(t, h, "PUT", path, erin, body("label")), 403, "forbidden", "another account's label")
	group := deref(albumAs(t, h, dana, album).ReleaseGroupPid)
	refusedAs(t, reqAs(t, h, "PUT", "/api/v1/entities/release-group/"+group+"/locks", dana, body("type")), 403, "forbidden", "the uploader's group")
}
