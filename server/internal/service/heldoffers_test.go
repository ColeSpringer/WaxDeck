package service

import (
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/server/internal/match"
)

// offerRig is an entry identified as heldR1 while the library had nothing, which
// has pressing heldR2 of its group by now, from another song of it.
func offerRig(t *testing.T, s *shelf, held ...string) (heldRig, string) {
	t.Helper()
	s.found = []*match.Release{quietWireOn(heldR1, heldG1, 3)}
	r := openShelfRig(t, s)
	r.matching(t, matchingReview)
	id := r.sends(t, quietWire, false)
	r.drain()
	if len(held) == 0 {
		held = []string{heldR2}
	}
	for _, release := range held {
		r.put(t, filepath.Join(r.main, release), release, onAlbum("Of "+release, "Copper Album", 1, release, heldG1))
	}
	r.scan(t, false)
	return r, id
}

// matching sets the first library's matching mode, its singles applied unseen.
func (r heldRig) matching(t *testing.T, mode string) {
	t.Helper()
	if err := r.svc.Ingest.SetLibraryMatching(r.ctx, r.uc, apiPID(PrefixLibrary, r.libraries(t)["lib"]), LibraryMatching{Mode: mode, SinglesAutoApply: true}); err != nil {
		t.Fatal(err)
	}
}

// reads opens an entry and has the worker do what that asks of it, then answers
// the releases it is offered.
func (r heldRig) reads(t *testing.T, id string) []string {
	t.Helper()
	if _, err := r.svc.Ingest.GetReviewEntry(r.ctx, r.uc, id); err != nil {
		t.Fatal(err)
	}
	r.drain()
	_, p := r.row(t, id)
	var out []string
	for _, c := range p.Candidates {
		out = append(out, c.MBID)
	}
	return out
}

// Two songs of an album wait, the first is approved, and the second's search
// never listed that pressing: it is offered once somebody opens the entry,
// scored as the others were, with no search of its own.
func TestASiblingGainsTheHeldReleaseWithoutIdentifyingAgain(t *testing.T) {
	t.Parallel()
	s := &shelf{known: []*match.Release{quietWireOn(heldR2, heldG1, 3)}}
	r, id := offerRig(t, s)
	before, _ := r.row(t, id)
	marked, count := markers(t, r.ctx, r.svc, r.uc.ID, eventReview, id), r.inboxCount(t)

	// The read itself waits for nothing.
	r.wantShown(t, "as it is opened", r.uc, id, heldR1, "edition 1")
	if asked := s.lookups(); len(asked) > 0 {
		t.Errorf("the read asked MusicBrainz for %v", asked)
	}
	if !r.svc.Ingest.DrainMatchQueue(r.ctx) {
		t.Fatal("the worker has nothing to do for an entry somebody opened")
	}
	r.wantShown(t, "once the worker went by", r.uc, id, heldR2, "", "release 1")
	e, p := r.row(t, id)
	if e.Identifying || e.BestMBID != before.BestMBID || e.BestSimilarity != before.BestSimilarity {
		t.Errorf("the entry is identifying %t, best %s at %v; want what identification found, %s at %v", e.Identifying, e.BestMBID, e.BestSimilarity, before.BestMBID, before.BestSimilarity)
	}
	if one, two := p.Candidates[0], p.Candidates[1]; two.SimilarityPct != one.SimilarityPct || !slices.EqualFunc(one.Pairings, two.Pairings, func(a, b reviewPairingDoc) bool {
		return a.TrackIndex == b.TrackIndex && a.RecordingMBID == b.RecordingMBID && a.Distance == b.Distance
	}) {
		t.Errorf("an equal pressing is offered at %v pairing %+v, want %v pairing %+v", two.SimilarityPct, two.Pairings, one.SimilarityPct, one.Pairings)
	}
	if n := markers(t, r.ctx, r.svc, r.uc.ID, eventReview, id) - marked; n != 1 {
		t.Errorf("%d review markers, want one for the open screen", n)
	}
	if n := r.inboxCount(t); n != count {
		t.Errorf("the inbox reads %d waiting, want %d still", n, count)
	}
	r.reads(t, id)
	if asked := s.lookups(); !slices.Equal(asked, []string{heldR2}) {
		t.Errorf("MusicBrainz was asked for %v, want %s once", asked, heldR2)
	}
}

// A song on many releases is offered five, none of the album its sibling is on.
// MusicBrainz listed the song there, so once the sibling is approved to it the
// entry is offered it.
func TestASiblingIsOfferedTheAlbumItsSongWasListedOn(t *testing.T) {
	t.Parallel()
	s := &shelf{
		found:  []*match.Release{quietWireOn(heldR1, heldG1, 3)},
		known:  []*match.Release{quietWireOn(heldR3, heldG3, 3)},
		listed: []match.ListedRecording{{MBID: heldRec1, Title: "Quiet Wire", Artist: "Band", DurationSec: 2, Score: 100, Releases: []string{heldR1, heldR2, heldR3}}},
	}
	r := openShelfRig(t, s)
	r.matching(t, matchingReview)
	id := r.sends(t, quietWire, false)
	r.drain()
	if got := r.reads(t, id); !slices.Equal(got, []string{heldR1}) {
		t.Fatalf("with nothing in the library the entry is offered %v", got)
	}
	r.put(t, filepath.Join(r.main, "sibling"), "s1", onAlbum("Sibling", "Copper Album", 1, heldR3, heldG3))
	r.scan(t, false)
	if got := r.reads(t, id); !slices.Equal(got, []string{heldR1, heldR3}) {
		t.Fatalf("with its album in the library the entry is offered %v, want it too", got)
	}
	r.wantShown(t, "once offered", r.uc, id, heldR3, "", "release 1")
}

// An entry offered one pressing beside a full list is offered the next one the
// library comes to have, and no third.
func TestAFullListIsOfferedASecondHeldRelease(t *testing.T) {
	t.Parallel()
	s := &shelf{}
	for n := range 5 {
		s.found = append(s.found, quietWireOn(heldUUID(9, n), heldG1, 3))
	}
	for n := 5; n < 8; n++ {
		s.known = append(s.known, quietWireOn(heldUUID(9, n), heldG1, 3))
	}
	r := openShelfRig(t, s)
	r.matching(t, matchingReview)
	id := r.sends(t, quietWire, false)
	r.drain()
	for n, want := range []int{6, 7, 7} {
		release := heldUUID(9, 5+n)
		r.put(t, filepath.Join(r.main, release), release, onAlbum("Of "+release, "Copper Album", 1, release, heldG1))
		r.scan(t, false)
		if got := r.reads(t, id); len(got) != want {
			t.Fatalf("with %d of its pressings in the library the entry is offered %v, want %d", n+1, got, want)
		}
	}
}

// After a typed search an offer is measured by what was typed, as the
// candidates beside it are.
func TestAnOfferIsScoredByWhatWasTyped(t *testing.T) {
	t.Parallel()
	r, id := offerRig(t, &shelf{known: []*match.Release{quietWireOn(heldR2, heldG1, 3)}})
	if _, err := r.svc.Ingest.ReidentifyEntry(r.ctx, r.uc, id, ReviewOverrideDTO{Artist: "Nobody Known", Title: "Another Thing"}); err != nil {
		t.Fatal(err)
	}
	r.drain()
	r.reads(t, id)
	if _, p := r.row(t, id); len(p.Candidates) != 2 || p.Candidates[0].SimilarityPct != p.Candidates[1].SimilarityPct || p.Candidates[0].SimilarityPct > 60 {
		t.Errorf("after a typed search the candidates are %+v, want the two pressings alike by what was typed", p.Candidates)
	}
}

// inboxCount is how many entries the inbox's one row says wait.
func (r heldRig) inboxCount(t *testing.T) int {
	t.Helper()
	n, _, err := r.svc.db.ReviewInboxTally(r.ctx, "", reviewInboxOrigins)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// An approval that names no candidate takes a release the library has though
// the entry was never offered it, and the entry's own best where MusicBrainz
// has no answer.
func TestAnApprovalNamingNoneIsOfferedTheHeldRelease(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		what string
		s    *shelf
		down bool
		want string
	}{
		{"known", &shelf{known: []*match.Release{quietWireOn(heldR2, heldG1, 3)}}, false, heldR2},
		{"unknown to MusicBrainz", &shelf{}, false, heldR1},
		{"MusicBrainz down", &shelf{known: []*match.Release{quietWireOn(heldR2, heldG1, 3)}}, true, heldR1},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			r, id := offerRig(t, c.s)
			c.s.setDown(c.down)
			e, _, err := r.svc.Ingest.DecideReviewEntry(r.ctx, r.uc, id, "approve", "", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if e.AppliedMBID != c.want {
				t.Errorf("approved as %s, want %s", e.AppliedMBID, c.want)
			}
		})
	}
}

func (s *shelf) setDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

// What MusicBrainz has no answer for is not asked again at every read, nor more
// than two releases for an entry, nor any for a library that matches nothing.
func TestAHeldReleaseIsNotAskedForAgainAndAgain(t *testing.T) {
	t.Parallel()
	t.Run("unknown", func(t *testing.T) {
		t.Parallel()
		s := &shelf{}
		r, id := offerRig(t, s)
		r.reads(t, id)
		r.reads(t, id)
		if asked := s.lookups(); len(asked) != 1 {
			t.Errorf("a release MusicBrainz does not have was asked for %d times, want once", len(asked))
		}
	})
	t.Run("down", func(t *testing.T) {
		t.Parallel()
		s := &shelf{known: []*match.Release{quietWireOn(heldR2, heldG1, 3)}}
		r, id := offerRig(t, s)
		s.setDown(true)
		r.reads(t, id)
		s.setDown(false)
		if got := r.reads(t, id); len(s.lookups()) != 1 || len(got) != 1 {
			t.Errorf("asked %d times, offered %v; want MusicBrainz left alone after it did not answer", len(s.lookups()), got)
		}
		r.svc.Ingest.offers.quiet = time.Time{}
		if got := r.reads(t, id); !slices.Equal(got, []string{heldR1, heldR2}) {
			t.Errorf("a while later the entry is offered %v, want the held release too", got)
		}
	})
	t.Run("three held", func(t *testing.T) {
		t.Parallel()
		s := &shelf{known: []*match.Release{quietWireOn(heldR2, heldG1, 3), quietWireOn(heldR3, heldG1, 3), quietWireOn(heldR9, heldG1, 3)}}
		r, id := offerRig(t, s, heldR2, heldR3, heldR9)
		r.reads(t, id)
		if got := r.reads(t, id); len(got) != 3 || len(s.lookups()) != 2 {
			t.Errorf("offered %v in %d lookups, want two beside the one found", got, len(s.lookups()))
		}
	})
	t.Run("matching off", func(t *testing.T) {
		t.Parallel()
		s := &shelf{known: []*match.Release{quietWireOn(heldR2, heldG1, 3)}}
		r, id := offerRig(t, s)
		r.matching(t, matchingOff)
		if got := r.reads(t, id); len(got) != 1 || len(s.lookups()) != 0 {
			t.Errorf("offered %v in %d lookups, want nothing looked up", got, len(s.lookups()))
		}
	})
}

// A held edition without the song is not offered in the song's place, and one
// MusicBrainz merged into another since keeps the id the library has it under.
func TestAnOfferHasTheSongAndTheLibrarysID(t *testing.T) {
	t.Parallel()
	t.Run("without the song", func(t *testing.T) {
		t.Parallel()
		standard := quietWireOn(heldR2, heldG1, 3)
		standard.Tracks = standard.Tracks[:2]
		s := &shelf{known: []*match.Release{standard}}
		r, id := offerRig(t, s)
		r.reads(t, id)
		if got := r.reads(t, id); !slices.Equal(got, []string{heldR1}) || len(s.lookups()) != 1 {
			t.Errorf("offered %v in %d lookups, want the edition without the song left out, asked for once", got, len(s.lookups()))
		}
	})
	t.Run("merged", func(t *testing.T) {
		t.Parallel()
		r, id := offerRig(t, &shelf{merged: map[string]*match.Release{heldR2: quietWireOn(heldR9, heldG1, 3)}})
		r.reads(t, id)
		r.wantShown(t, "merged into one nobody listed", r.uc, id, heldR2, "", "release 1")
	})
	t.Run("merged into the one found", func(t *testing.T) {
		t.Parallel()
		r, id := offerRig(t, &shelf{merged: map[string]*match.Release{heldR2: quietWireOn(heldR1, heldG1, 3)}})
		r.reads(t, id)
		r.wantShown(t, "merged into the one found", r.uc, id, heldR2, "release 1")
	})
}

// A search typed while the held release is looked up stands.
func TestASearchBeatsAHeldReleaseBeingLookedUp(t *testing.T) {
	t.Parallel()
	s := &shelf{known: []*match.Release{quietWireOn(heldR2, heldG1, 3)}}
	r, id := offerRig(t, s)
	if _, err := r.svc.Ingest.GetReviewEntry(r.ctx, r.uc, id); err != nil {
		t.Fatal(err)
	}
	s.asking = func() {
		if _, err := r.svc.Ingest.ReidentifyEntry(r.ctx, r.uc, id, ReviewOverrideDTO{Title: "Quiet Wire"}); err != nil {
			t.Error(err)
		}
	}
	r.svc.Ingest.DrainMatchQueue(r.ctx)
	if e, p := r.row(t, id); !e.Identifying || p.Override == nil || len(p.Candidates) != 1 {
		t.Errorf("the entry is identifying %t over %+v with %d candidates, want the typed search under way", e.Identifying, p.Override, len(p.Candidates))
	}
}

// What an entry is offered is stored for whoever reads it, so it is what its
// uploader may see, whoever opens it.
func TestAnOfferTellsAnUploaderOfNothingHidden(t *testing.T) {
	t.Parallel()
	s := &shelf{known: []*match.Release{quietWireOn(heldR2, heldG1, 3)}}
	r, id := offerRig(t, s)
	mode := "granted"
	sender := r.uploader(t)
	other := apiPID(PrefixLibrary, r.libraries(t)["other"])
	if _, err := r.svc.Identity.UpdateAccount(r.ctx, sender.ID, AccountUpdate{AccessMode: &mode, LibraryPIDs: []string{other}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.db.Writer().ExecContext(r.ctx, `UPDATE review_entries SET uploaded_by = ? WHERE id = ?`, sender.ID, id); err != nil {
		t.Fatal(err)
	}
	r.wantShown(t, "to an administrator", r.uc, id, heldR1, "edition 1")
	if got := r.reads(t, id); !slices.Equal(got, []string{heldR1}) {
		t.Errorf("the entry is offered %v, which tells its uploader of an album they may not see", got)
	}
}

// An apply that waits for the catalog is not put off by the offer.
func TestAnOfferLeavesAWaitingApplyStanding(t *testing.T) {
	t.Parallel()
	s := &shelf{found: []*match.Release{quietWireOn(heldR1, heldG1, 3)}, known: []*match.Release{quietWireOn(heldR2, heldG1, 3)}}
	r, busy := openShelfRig(t, s), &atomic.Bool{}
	busy.Store(true)
	busyCatalog(r.svc, busy)
	id := r.sends(t, quietWire, true)
	r.drain()
	r.put(t, filepath.Join(r.main, "one"), "a1", onAlbum("First", "Copper Album", 1, heldR2, heldG1))
	r.scan(t, false)
	// The scan's end has the wait looked at again too, which writes the entry.
	var p reviewPayload
	waitFor(t, func() bool {
		r.reads(t, id)
		_, p = r.row(t, id)
		return len(p.Candidates) == 2 && p.WaitingApply != ""
	}, "the held release offered to an entry waiting for the catalog")
	if p.waitDigest() != p.WaitingDigest {
		t.Error("the offer reads as a change to the entry")
	}
	retryNow(t, r.ctx, r.svc, busy, id)
	if e, _ := r.row(t, id); e.Status != reviewAutoApplied {
		t.Errorf("the entry is %s once the catalog is free, want it applied", e.Status)
	}
}

// The engine is told of what an entry's songs can join, and of nothing else.
func TestTheEngineIsToldWhatAnEntryCanJoin(t *testing.T) {
	t.Parallel()
	r := openHeldRig(t, nil)
	r.put(t, filepath.Join(r.main, "one"), "a1", onAlbum("First", "One", 1, heldR1, heldG1))
	r.put(t, filepath.Join(r.main, "two"), "b1", onAlbum("Second", "One", 2, heldR2, heldG1))
	r.put(t, filepath.Join(r.main, "three"), "c1", onAlbum("Third", "Two", 1, "", heldG1))
	r.put(t, r.other, "d1", onAlbum("Fourth", "Loose", 1, "", ""))
	r.scan(t, false)
	libs := r.libraries(t)
	told := func(id string) string {
		t.Helper()
		e, p := r.row(t, id)
		h := r.svc.Ingest.heldFor(r.ctx, &e, &p)
		var out []string
		for i, release := range []string{heldR1, heldR2, heldR3} {
			if h.Holds(release) {
				out = append(out, []string{"R1", "R2", "R3"}[i])
			}
		}
		group := h.OfGroup(heldG1)
		if n := len(h.OfGroup("")) + len(h.OfGroup(heldG2)); n > 0 {
			t.Errorf("%d releases of no group and of one nothing holds", n)
		}
		if len(group) != len(out) {
			t.Errorf("of the group it is told %v, of each release %v", group, out)
		}
		return strings.Join(out, " ")
	}
	if got := told(r.waits(t, "", "")); got != "R1 R2" {
		t.Errorf("a new song's entry is told of %q, want both releases", got)
	}
	if got := told(r.rematches(t, []*model.ItemView{r.titled(t, "First")})); got != "R2" {
		t.Errorf("a rematch is told of %q, want the other release alone", got)
	}
	if got := told(r.waits(t, "", apiPID(PrefixLibrary, libs["other"]))); got != "R1 R2" {
		t.Errorf("a new song naming the library that is only scanned is told of %q, want both releases, as it lands here", got)
	}
	if got := told(r.rematches(t, []*model.ItemView{r.titled(t, "Fourth")})); got != "" {
		t.Errorf("a rematch in another library is told of %q", got)
	}
}
