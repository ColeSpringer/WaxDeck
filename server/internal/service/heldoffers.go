package service

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

const (
	// heldOffersMost is how many releases of the library's own an entry has
	// beside what its identification found, whichever of the two offered them.
	heldOffersMost = 2
	// heldOfferWait is how long a decision naming no candidate waits for
	// them. The client has them cached as a rule.
	heldOfferWait = 5 * time.Second
	// heldOfferQuiet is how long MusicBrainz is left alone after it did not
	// answer, and heldOfferPassed how long a release passed over is.
	heldOfferQuiet  = time.Minute
	heldOfferPassed = 24 * time.Hour
	// heldOpenedMost bounds the opened entries waiting for the worker, the
	// latest first.
	heldOpenedMost = coverOpenedMax
)

// heldOffers is what the identify worker owes the entries people opened, and
// what MusicBrainz had no answer for.
type heldOffers struct {
	mu     sync.Mutex
	opened []string
	// passed is when each release passed over may be asked for again: by its id
	// one MusicBrainz does not have, by an entry's id and its own one without
	// the entry's song. quiet is when any may be.
	passed map[string]time.Time
	quiet  time.Time
}

// pass leaves key alone for a while.
func (o *heldOffers) pass(key string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(o.passed, func(_ string, until time.Time) bool { return now.After(until) })
	if o.passed == nil {
		o.passed = map[string]time.Time{}
	}
	o.passed[key] = now.Add(heldOfferPassed)
}

// heldOpened has the identify worker offer an entry somebody opened the
// releases held of its song, or of its candidates' groups, that it lacks.
func (l *Ingest) heldOpened(ctx context.Context, e *wdb.ReviewEntry, payload *reviewPayload, missing []string) {
	if len(l.askable(ctx, e, payload, missing)) > 0 {
		l.offers.open(e.ID)
		l.matchWakeup()
	}
}

// open puts an entry ahead of the others opened.
func (o *heldOffers) open(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.opened = slices.Insert(slices.DeleteFunc(o.opened, func(other string) bool { return other == id }), 0, id)
	o.opened = o.opened[:min(len(o.opened), heldOpenedMost)]
}

// offerOpened does what one opened entry is owed and tells its screen where
// that added a candidate. False means none was.
func (l *Ingest) offerOpened(ctx context.Context) bool {
	o := &l.offers
	o.mu.Lock()
	if len(o.opened) == 0 {
		o.mu.Unlock()
		return false
	}
	id := o.opened[0]
	o.opened = o.opened[1:]
	o.mu.Unlock()
	e, err := l.db.ReviewEntryByID(ctx, id)
	if err != nil {
		return true
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &payload); err != nil {
		return true
	}
	switch added, err := l.offerHeld(ctx, &e, &payload, albumFillLookup); {
	case errors.Is(err, errIdentifyStale):
		// Looked at again as it stands now.
		l.offers.open(id)
	case err != nil:
		l.log.Warn("offering an entry a release the library holds", "entry", id, "err", err)
	case added:
		l.tellReview(ctx, &e)
	}
	return true
}

// askable is which of missing, the held releases a pending entry was not
// offered, are to be looked up for it now.
func (l *Ingest) askable(ctx context.Context, e *wdb.ReviewEntry, payload *reviewPayload, missing []string) []string {
	if l.releases == nil || len(missing) == 0 || e.Status != reviewPending || e.Identifying {
		return nil
	}
	found := len(payload.found())
	left := min(heldOffersMost-(len(payload.Candidates)-found), l.engine.Config().MaxCandidates+heldOffersMost-len(payload.Candidates))
	now := time.Now()
	o := &l.offers
	o.mu.Lock()
	quiet := now.Before(o.quiet)
	ids := slices.DeleteFunc(slices.Clone(missing), func(id string) bool {
		return now.Before(o.passed[id]) || now.Before(o.passed[e.ID+" "+id])
	})
	o.mu.Unlock()
	if ids = ids[:max(min(left, len(ids)), 0)]; quiet || len(ids) == 0 || l.matchingModeFor(ctx, e) == matchingOff {
		return nil
	}
	return ids
}

// offerHeld adds to a pending entry's candidates the releases the library holds
// of its song, or of their groups, that it was not offered, by the engine's own rules
// (match.OffersSong), scored as its last identification scored the others and
// after them, so no row moves. The lookups together take bound at most. They are
// those the entry's uploader may see, as they are stored for whoever reads the
// entry. A decision or a search landing meanwhile stands, and answers
// errIdentifyStale.
func (l *Ingest) offerHeld(ctx context.Context, e *wdb.ReviewEntry, payload *reviewPayload, bound time.Duration) (added bool, err error) {
	choice, err := l.heldChoice(ctx, l.entryReader(ctx, e), e, payload)
	if err != nil {
		return false, err
	}
	found := l.lookUpHeld(ctx, l.askable(ctx, e, payload, choice.missing), bound)
	if len(found) == 0 {
		return false, nil
	}
	unit, indexOf := scoredUnit(e, payload, storedTracks(payload.Tracks))
	now := *payload
	now.Candidates = slices.Clone(payload.Candidates)
	for _, f := range found {
		// One merged into another since the album was filed answers under the
		// other's id. The library's stands, as the engine has it.
		if f.release.MBID != f.id && slices.Contains(choice.missing, f.release.MBID) {
			continue
		}
		if i := slices.IndexFunc(now.Candidates, func(c reviewCandidateDoc) bool { return c.MBID == f.release.MBID }); i >= 0 {
			// Not under an apply waiting for the catalog, which names it.
			if now.WaitingApply == "" {
				now.Candidates[i].MBID, added = f.id, true
				if now.Tagged == f.release.MBID {
					now.Tagged = f.id
				}
			}
			continue
		}
		release := *f.release
		release.MBID = f.id
		m := l.engine.Score(unit, &release)
		doc := candidateDoc(&m, unit, indexOf)
		if !offersSong(payload, &doc) {
			l.offers.pass(e.ID + " " + f.id)
			continue
		}
		doc.Offered = true
		now.Candidates, added = append(now.Candidates, doc), true
	}
	if !added {
		return false, nil
	}
	raw := marshalJSON(now)
	switch ok, err := l.db.SwapReviewPayload(ctx, e.ID, e.Payload, raw); {
	case err != nil:
		return false, err
	case !ok:
		return false, errIdentifyStale
	}
	*payload, e.Payload = now, raw
	return true, nil
}

// offersSong is match.OffersSong over what an entry's identification found.
// Several files go by the whole album, and any release passes.
func offersSong(payload *reviewPayload, offer *reviewCandidateDoc) bool {
	if len(payload.Tracks) != 1 {
		return true
	}
	paired := func(c *reviewCandidateDoc) match.PairedTrack {
		if len(c.Pairings) != 1 {
			return match.PairedTrack{}
		}
		return match.PairedTrack{Recording: c.Pairings[0].RecordingMBID, Title: c.Pairings[0].Title}
	}
	var gathered []match.PairedTrack
	for _, c := range payload.found() {
		gathered = append(gathered, paired(&c))
	}
	return match.OffersSong(gathered, paired(offer))
}

// heldFound is a release as MusicBrainz answered for an album's id.
type heldFound struct {
	id      string
	release *match.Release
}

// lookUpHeld fetches releases by id within bound, leaving out what MusicBrainz
// has no answer for. Somebody waits: the entry is open, or being decided.
func (l *Ingest) lookUpHeld(ctx context.Context, ids []string, bound time.Duration) []heldFound {
	if len(ids) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(providers.WithUrgency(ctx), bound)
	defer cancel()
	var found []heldFound
	for _, id := range ids {
		r, err := l.releases.ReleaseByMBID(ctx, id)
		switch {
		case err != nil:
			l.log.Info("offering an entry a release the library holds: MusicBrainz did not answer", "release", id, "err", err)
			l.offers.mu.Lock()
			l.offers.quiet = time.Now().Add(heldOfferQuiet)
			l.offers.mu.Unlock()
			return found
		case r == nil || len(r.Tracks) == 0:
			l.offers.pass(id)
		default:
			found = append(found, heldFound{id, r})
		}
	}
	return found
}

// errTrackHeld leaves an entry of a bulk approval to a person, with the reason
// a client words itself.
func errTrackHeld() error {
	return &Error{Kind: KindConflict, Msg: "the album this would join has one of the entry's songs already; open the entry to decide",
		Params: map[string]string{"reason": "track-held"}}
}

// takeUnnamed is the candidate an approval by uc that names none applies: the
// choice as the library stands, once a release it holds that the entry was not
// offered is among them. One of many approved together is refused where the
// album has one of its songs.
func (l *Ingest) takeUnnamed(ctx context.Context, uc *UserCtx, e *wdb.ReviewEntry, payload *reviewPayload, many bool) (string, error) {
	if len(payload.Candidates) == 0 {
		return "", errInvalid("the entry has no candidates to approve")
	}
	choice, err := l.heldChoice(ctx, uc, e, payload)
	if err != nil {
		return "", err
	}
	if len(choice.missing) > 0 {
		added, err := l.offerHeld(ctx, e, payload, heldOfferWait)
		if err != nil {
			// The choice is among what is stored then.
			l.log.Info("offering an entry a release the library holds", "entry", e.ID, "err", err)
		}
		if added {
			if choice, err = l.heldChoice(ctx, uc, e, payload); err != nil {
				return "", err
			}
		}
	}
	if many && choice.again {
		return "", errTrackHeld()
	}
	return payload.Candidates[choice.best].MBID, nil
}
