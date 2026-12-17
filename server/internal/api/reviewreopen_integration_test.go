package api

import (
	"testing"
)

// The queue and the entry say, for each caller, whether a revert would
// stand: nobody on a pending entry, the uploader on their own skip but
// not on an administrator's, an administrator on both. Reopening a skip
// puts the upload back in the queue, and the uploader is refused one an
// administrator made.
func TestRevertibleFollowsTheCallerThroughTheAPI(t *testing.T) {
	t.Parallel()
	h, bob := joinHarness(t)
	own := *uploadFile(t, h, bob, quietTrack(t, "Own Skip"), "music", "").ReviewEntryId
	admins := *uploadFile(t, h, bob, quietTrack(t, "Admin Skip"), "music", "").ReviewEntryId
	drainMatches(t, h)
	revertible := func(who, token, id string, want bool) {
		t.Helper()
		page := decodeStatus[ReviewEntryPage](t, reqAs(t, h, "GET", "/api/v1/review/queue?limit=200", token, nil), 200, "queue")
		found := false
		for _, e := range page.Entries {
			if e.Id == id {
				found = true
				if got := derefBool(e.Revertible); got != want {
					t.Errorf("%s: listed revertible = %v, want %v", who, got, want)
				}
			}
		}
		if !found {
			t.Errorf("%s: entry %s not listed", who, id)
		}
		d := decodeStatus[ReviewEntryDetail](t, reqAs(t, h, "GET", "/api/v1/review/queue/"+id, token, nil), 200, "entry")
		if got := derefBool(d.Revertible); got != want {
			t.Errorf("%s: detail revertible = %v, want %v", who, got, want)
		}
	}
	revertible("the uploader, pending", bob, own, false)
	revertible("an administrator, pending", h.token, own, false)

	if res := decideAs(t, h, bob, own, map[string]any{"action": "skip"}); !derefBool(res.Entry.Revertible) {
		t.Error("the uploader's own skip reads not revertible in the decide answer")
	}
	decideAs(t, h, h.token, admins, map[string]any{"action": "skip"})
	revertible("the uploader who skipped", bob, own, true)
	revertible("an administrator, of the uploader's skip", h.token, own, true)
	revertible("the uploader, of an administrator's skip", bob, admins, false)
	revertible("the administrator who skipped", h.token, admins, true)

	wantStatus(t, postJSONAs(t, h, bob, "/api/v1/review/queue/"+admins+"/revert", nil), 403, "the uploader reopening an administrator's skip")
	reopened := decodeStatus[ReviewEntry](t, postJSONAs(t, h, bob, "/api/v1/review/queue/"+own+"/revert", nil), 200, "reopen")
	if reopened.Status != "pending" || reopened.DecidedBy != nil || reopened.DecidedAt != nil || derefBool(reopened.Revertible) {
		t.Errorf("reopened = %+v, want it pending and undecided", reopened)
	}
	revertible("the uploader, reopened", bob, own, false)
	decideAs(t, h, bob, own, map[string]any{"action": "as-is"})
}
