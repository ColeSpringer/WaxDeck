package service

import (
	"testing"

	"github.com/colespringer/waxdeck/server/internal/match"
)

// A release the entry is offered later is no part of what its last search says
// it found, and the next one does not read as changed for it.
func TestAnOfferIsNoPartOfWhatASearchFound(t *testing.T) {
	t.Parallel()
	r, id := offerRig(t, &shelf{known: []*match.Release{quietWireOn(heldR2, heldG1, 3)}})
	if got := r.reads(t, id); len(got) != 2 {
		t.Fatalf("the entry is offered %v, want the held release too", got)
	}
	if _, p := r.row(t, id); p.LastSearch == nil || p.LastSearch.Count != 1 {
		t.Errorf("the last search reads %+v, want one found", p.LastSearch)
	}
	// Pressed again the search is offered the same release itself, so the list is
	// the one the entry had.
	if _, err := r.svc.Ingest.ReidentifyEntry(r.ctx, r.uc, id, ReviewOverrideDTO{}); err != nil {
		t.Fatal(err)
	}
	r.drain()
	if _, p := r.row(t, id); p.LastSearch == nil || !p.LastSearch.Unchanged || p.LastSearch.Count != len(p.Candidates) {
		t.Errorf("the same search again reads %+v over %d candidates, want nothing changed", p.LastSearch, len(p.Candidates))
	}
}
