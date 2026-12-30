package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/service"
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
	reopened := decodeStatus[ReviewDecideResult](t, postJSONAs(t, h, bob, "/api/v1/review/queue/"+own+"/revert", nil), 200, "reopen").Entry
	if reopened.Status != "pending" || reopened.DecidedBy != nil || reopened.DecidedAt != nil || derefBool(reopened.Revertible) {
		t.Errorf("reopened = %+v, want it pending and undecided", reopened)
	}
	revertible("the uploader, reopened", bob, own, false)
	decideAs(t, h, bob, own, map[string]any{"action": "as-is"})
}

// A second decision on an entry someone else already decided is refused
// with a reason the client words itself, since the sentence names nothing
// of the entry: the single decide, a bulk decision and a new search alike.
func TestADecisionOnADecidedEntryCarriesItsReason(t *testing.T) {
	t.Parallel()
	h, bob := joinHarness(t)
	id := *uploadFile(t, h, bob, quietTrack(t, "Decided Twice"), "music", "").ReviewEntryId
	drainMatches(t, h)
	decideAs(t, h, h.token, id, map[string]any{"action": "skip"})

	wantDecided := func(what, code string, params *map[string]string) {
		t.Helper()
		if code != "conflict" || params == nil || (*params)["reason"] != "decided" {
			t.Errorf("%s: code %q params %v, want conflict with reason decided", what, code, params)
		}
	}
	resp := postJSONAs(t, h, bob, "/api/v1/review/queue/"+id+"/decide", map[string]any{"action": "as-is"})
	if resp.StatusCode != 409 {
		resp.Body.Close()
		t.Fatalf("a second decide = %d, want 409", resp.StatusCode)
	}
	e := decode[Error](t, resp)
	wantDecided("decide", e.Code, e.Params)

	resp = postJSONAs(t, h, bob, "/api/v1/review/queue/"+id+"/identify", map[string]any{"title": "Other"})
	if resp.StatusCode != 409 {
		resp.Body.Close()
		t.Fatalf("a new search = %d, want 409", resp.StatusCode)
	}
	e = decode[Error](t, resp)
	wantDecided("new search", e.Code, e.Params)

	bulk := decodeStatus[ReviewBulkResult](t, postJSONAs(t, h, bob, "/api/v1/review/decide",
		map[string]any{"entryIds": []string{id}, "action": "as-is"}), 200, "bulk decide")
	if len(bulk.Results) != 1 || bulk.Results[0].Ok || bulk.Results[0].Code == nil {
		t.Fatalf("bulk = %+v, want one refused outcome", bulk.Results)
	}
	wantDecided("bulk", *bulk.Results[0].Code, bulk.Results[0].Params)
}

// stalledReleases holds the lookup of one release until the test lets go, as
// a slow MusicBrainz holds a decision looking up the edition the library has:
// the decision runs, holding its entry, meanwhile. entered closes as it asks.
type stalledReleases struct {
	cannedSource
	held    string
	entered chan struct{}
	release chan struct{}
}

func (s *stalledReleases) ReleaseByMBID(ctx context.Context, mbid string) (*match.Release, error) {
	if s.held == "" || mbid != s.held {
		return s.cannedSource.ReleaseByMBID(ctx, mbid)
	}
	close(s.entered)
	<-s.release
	return nil, errors.New("no answer")
}

// A change to an entry another decision still holds, from a second
// device or while an automatic apply imports it, is refused with a reason
// the client words itself: a decision, a new search, a revert, a bulk
// decision's outcome, and deleting the entry's upload.
func TestAChangeToAnEntryBeingDecidedCarriesItsReason(t *testing.T) {
	t.Parallel()
	release := &match.Release{
		MBID: "00000000-0000-4000-8000-0000000000e1", ReleaseGroupMBID: "00000000-0000-4000-8000-0000000000e2",
		Title: "Quiet Wire", Artist: "Hold Steady State", Year: 2021, Media: 1,
		Tracks: []match.ReleaseTrack{{
			RecordingMBID: "00000000-0000-4000-8000-0000000000e3",
			Title:         "Quiet Wire", Position: 1, DurationSec: 3,
		}},
	}
	// Another edition of it, which the library has a song of.
	held := *release
	held.MBID = "00000000-0000-4000-8000-0000000000e4"
	held.Tracks = []match.ReleaseTrack{{
		RecordingMBID: "00000000-0000-4000-8000-0000000000e5",
		Title:         "Other Side", Position: 2, DurationSec: 3,
	}}
	source := &stalledReleases{entered: make(chan struct{}), release: make(chan struct{})}
	source.releases = []*match.Release{&held}
	h := newHarnessWith(t, func(cfg *service.Config) {
		cfg.MatchSource = source
		for i := range cfg.Roots {
			cfg.Roots[i].Managed = true
		}
	})
	other := *uploadFile(t, h, h.token, quietTrack(t, "Other Side"), "music", "").ReviewEntryId
	drainMatches(t, h)
	decideAs(t, h, h.token, other, map[string]any{"action": "approve", "candidateMbid": held.MBID})
	source.releases = []*match.Release{release}
	up := uploadFile(t, h, h.token, quietTrack(t, "Quiet Wire"), "music", "")
	id := *up.ReviewEntryId
	drainMatches(t, h)
	source.held = held.MBID

	// The approval runs on a goroutine of its own and parks looking the
	// library's edition up. No t.Fatal in there: that is the test goroutine's
	// alone.
	approved := make(chan int, 1)
	go func() {
		body, _ := json.Marshal(map[string]any{"action": "approve"})
		req, err := http.NewRequest("POST", h.ts.URL+"/api/v1/review/queue/"+id+"/decide", bytes.NewReader(body))
		if err != nil {
			approved <- 0
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+h.token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			approved <- 0
			return
		}
		resp.Body.Close()
		approved <- resp.StatusCode
	}()
	letGo := sync.OnceFunc(func() { close(source.release) })
	defer letGo()
	select {
	case <-source.entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the approval never looked the library's edition up")
	}

	wantBusy := func(what string, resp *http.Response) {
		t.Helper()
		if resp.StatusCode != 409 {
			resp.Body.Close()
			t.Errorf("%s = %d, want 409", what, resp.StatusCode)
			return
		}
		e := decode[Error](t, resp)
		if e.Code != "conflict" || e.Params == nil || (*e.Params)["reason"] != "busy" {
			t.Errorf("%s: code %q params %v, want conflict with reason busy", what, e.Code, e.Params)
		}
	}
	wantBusy("a decision", h.postJSON(t, "/api/v1/review/queue/"+id+"/decide", map[string]any{"action": "skip"}))
	wantBusy("a new search", h.postJSON(t, "/api/v1/review/queue/"+id+"/identify", map[string]any{"title": "Other"}))
	wantBusy("a revert", h.postJSON(t, "/api/v1/review/queue/"+id+"/revert", nil))
	wantBusy("deleting its upload", reqAs(t, h, "DELETE", "/api/v1/uploads/"+up.Id, h.token, nil))
	bulk := decodeStatus[ReviewBulkResult](t, h.postJSON(t, "/api/v1/review/decide",
		map[string]any{"entryIds": []string{id}, "action": "skip"}), 200, "bulk decide")
	if len(bulk.Results) != 1 || bulk.Results[0].Ok || bulk.Results[0].Code == nil {
		t.Fatalf("bulk = %+v, want one refused outcome", bulk.Results)
	}
	if p := bulk.Results[0].Params; *bulk.Results[0].Code != "conflict" || p == nil || (*p)["reason"] != "busy" {
		t.Errorf("bulk: code %q params %v, want conflict with reason busy", *bulk.Results[0].Code, p)
	}

	letGo()
	if code := <-approved; code != 200 {
		t.Fatalf("the approval = %d, want 200", code)
	}
	if e := getReview(t, h, id); e.Status != "applied" {
		t.Errorf("entry after the approval = %s, want applied: nothing else changed it meanwhile", e.Status)
	}
}

// Many decisions are taken back in one call, each outcome in the place it was
// asked in, saying what its entry reads now or why it was refused.
func TestABulkRevertAnswersEachEntry(t *testing.T) {
	t.Parallel()
	h, bob := joinHarness(t)
	id := *uploadFile(t, h, bob, quietTrack(t, "Skipped In Bulk"), "music", "").ReviewEntryId
	drainMatches(t, h)
	done := decodeStatus[ReviewBulkResult](t, h.postJSON(t, "/api/v1/review/decide", map[string]any{"entryIds": []string{id}, "action": "skip"}), 200, "bulk skip")
	if o := done.Results[0]; !o.Ok || o.Status == nil || *o.Status != "skipped" || !derefBool(o.Revertible) {
		t.Errorf("skipped = %+v, want it skipped and revertible", o)
	}
	res := decodeStatus[ReviewBulkResult](t, h.postJSON(t, "/api/v1/review/revert", map[string]any{"entryIds": []string{"rv-none", id}}), 200, "bulk revert").Results
	if len(res) != 2 || res[0].EntryId != "rv-none" || res[0].Ok || res[0].Code == nil || *res[0].Code != "not-found" || res[0].Status != nil {
		t.Errorf("outcomes = %+v, want the missing entry first, not found", res)
	}
	if o := res[len(res)-1]; o.EntryId != id || !o.Ok || o.Status == nil || *o.Status != "pending" || o.Revertible != nil || o.Code != nil {
		t.Errorf("reopened = %+v, want it pending", o)
	}
	if e := getReview(t, h, id); e.Status != "pending" {
		t.Errorf("entry = %s, want pending", e.Status)
	}
	refusedAs(t, h.postJSON(t, "/api/v1/review/revert", map[string]any{"entryIds": []string{}}), 400, "invalid-request", "a revert of nothing")
}
