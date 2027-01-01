package service

import (
	"cmp"
	"context"
	"sync"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/inbox"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/source"
	"github.com/colespringer/waxdeck/server/internal/match"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

// Ingest is getting media in: uploads, matching, review, acquisition,
// fingerprinting and write-back drift.
type Ingest struct {
	*core
	// planUnitHook stands in for the catalog's import planner in a test;
	// nothing in the server sets it.
	planUnitHook func(context.Context, []waxbin.AcquiredFile, model.Kind, waxbin.AcquiredMeta) (*waxbin.AcquiredUnitResult, error)
	// acquiredFrontHook stands in for the catalog's read of the front
	// staged files would give their unit, in a test. Nothing in the
	// server sets it.
	acquiredFrontHook func(context.Context, []waxbin.AcquiredFile, model.Kind, waxbin.AcquiredMeta) (*waxbin.AcquiredFront, error)
	// discardReadHook runs between a discard's first read of its session
	// and its guards, in a test; nothing in the server sets it.
	discardReadHook func()
	// bodyReadHook runs once an append has read a chunk's body and before
	// the session counts its bytes, in a test; nothing in the server sets
	// it.
	bodyReadHook func()
	// applyImportHook stands in for the catalog's import apply in a test;
	// nothing in the server sets it.
	applyImportHook func(context.Context, *inbox.Plan) (*inbox.Report, error)
	// editFieldsHook stands in for the catalog's field edit an approval
	// applies, and undoFieldsHook for the one an undo does, in a test;
	// nothing in the server sets them.
	editFieldsHook, undoFieldsHook func(context.Context, []model.ItemFieldEdit, waxbin.EditOptions) (*waxbin.BatchEditResult, error)
	// resolveArtHook stands in for the catalog's read of the front an
	// approval replaces, in a test; nothing in the server sets it.
	resolveArtHook func(context.Context, model.EntityRef, model.ArtRole, int) (*model.ArtBlob, error)
	// appliedWriteHook runs before an apply records its entry decided, in
	// a test; an error stands in for that write's. Nothing in the server
	// sets it.
	appliedWriteHook func() error
	// decidedWriteHook runs before an as-is or unofficial decision records
	// its entry decided, in a test. An error stands in for that write's.
	// Nothing in the server sets it.
	decidedWriteHook func() error
	// identifiedHook runs after an identify run wrote its result and
	// before its job completes, in a test. Nothing in the server sets it.
	identifiedHook func(entryID string)
	// reviewTallyHook runs as the inbox recounts its review queue, in a
	// test; nothing in the server sets it.
	reviewTallyHook func()
	// joinStepHook runs ahead of each write that puts songs on an album the
	// library holds or takes them off one, in a test. An error stops it there.
	// Nothing in the server sets it.
	joinStepHook func(what string) error
	// heldSongsHook runs as the songs on the albums held of some candidates
	// are read, in a test; nothing in the server sets it.
	heldSongsHook func()
	// pictureFillHook runs as a fill has stored an entry's picture and
	// before it records it, in a test. Nothing in the server sets it.
	pictureFillHook func(entryID string)
	// batchFinalizeMu serializes upload-batch finalization (the flip,
	// entry opening, and member linking as one unit): two concurrent
	// finalizes of one batch would otherwise both gather the same
	// still-unlinked members and open duplicate review entries.
	// Process-wide is fine - finalizes are rare and database-only.
	batchFinalizeMu sync.Mutex
	// reviewInboxMu serializes syncReviewInbox's read of the queue and
	// write of the rows, so an older count never lands over a newer one.
	reviewInboxMu sync.Mutex
	// pictureFillMu runs one picture fill at a time (fillEntryPictures).
	pictureFillMu sync.Mutex
	// engine is the release matching engine; nil when no candidate
	// source is configured (review entries then hold no candidates).
	engine *match.Engine
	// releases looks releases up by id for an album's fill; nil with the
	// engine. fillLookupBound bounds one lookup; zero is albumFillLookup. A
	// test shortens it.
	releases        match.CandidateSource
	fillLookupBound time.Duration
	// releaseCredits is Config.ReleaseCredits.
	releaseCredits func(context.Context, string) (providers.ReleaseCredits, error)
	// stagingDir holds upload staging; uploadFormats is the accepted
	// extension set (uploadFormatsList the sorted health-payload form,
	// deny-list subtracted); uploadRetention bounds staged-byte
	// lifetime.
	stagingDir        string
	uploadFormats     map[string]bool
	uploadFormatsList []string
	uploadRetention   time.Duration
	// stagingFree answers how much room the staging volume has left,
	// for the check a new session runs. A field rather than a direct
	// call so a test can hand it a full disk; nothing configures it.
	stagingFree func(string) (int64, bool)
	// admitUpload serializes the allowance checks a new session runs
	// against the insert that spends them.
	admitUpload sync.Mutex
	// completing holds the ids of the upload sessions a complete or a
	// discard is working on, so a second waits its turn.
	completing sync.Map
	// appendLocks serialize the chunk appends of one upload session.
	appendLocks sessionLocks
	// deciding holds the ids of the review entries a decision, revert,
	// search or discard is changing, one at a time, a *payment for those
	// that get what their approval owed.
	deciding sync.Map
	// releaseLocks let one approval or undo at a time look for the album that
	// holds a release and change it, by the release's id (holdReleases).
	releaseLocks sessionLocks
	// unseenMu runs one apply without review at a time, from its reading of
	// what the library holds: two entries over one song would each find it
	// missing.
	unseenMu sync.Mutex
	// offers is what the identify worker owes the entries people opened of
	// the releases the library holds.
	offers heldOffers
	// waitingForCatalog holds the declined submissions whose import met
	// another job holding the catalog, the auto-applies that met that or
	// another entry being decided over their tracks, and the undos an
	// earlier process left that met either, tried again when a job ends or
	// the follower finds none running; heldOff those whose entry another
	// change held, tried again when it lets go.
	waitingForCatalog sync.Map
	heldOff           sync.Map
	// openedNS is when this process opened the service: a declined entry
	// opened before it and still in flight was left by an earlier one.
	openedNS int64
	// fpcalcTimeout bounds one fpcalc run when set, defaultFpcalcTimeout
	// otherwise.
	fpcalcTimeout time.Duration
	// fpcalcPath is the fingerprint binary, empty when absent (matching
	// then runs on tag and search evidence only).
	fpcalcPath string
	// matchWake nudges the identify worker; lossy, ticker-backstopped.
	matchWake chan struct{}
	// sourceProviders are the injected acquisition providers, kept for
	// the acquire-from-URL surface (the catalog holds its own copy for
	// show dispatch).
	sourceProviders []source.Provider
	// acquireProbeBudget bounds the check of a link before it is queued;
	// zero is acquireProbeTimeout. A test shortens it.
	acquireProbeBudget time.Duration
	// acquireItemBound bounds one item's fetch in an acquisition or a
	// sync; zero is acquireItemTimeout. A test shortens it.
	acquireItemBound time.Duration
	// identifyJobBound bounds one identify job; zero is
	// identifyJobTimeout. A test shortens it.
	identifyJobBound time.Duration
	// acquireItemCap is how many items one acquisition takes at most; zero
	// is syncsource.MaxListed. A test lowers it.
	acquireItemCap int
	// releaseCovers is the archive's client, for candidates' covers and
	// approved releases' alike; nil when matching is off. reviewCoverDir keeps the front an approval replaced, per
	// entry, for its revert.
	releaseCovers  ReleaseCovers
	reviewCoverDir string
	// candidateCovers keeps candidates' covers and review entries' own
	// pictures under the data dir, nil only on a core never opened.
	candidateCovers *candidateCoverStore
	// coverWork is the cover worker's state.
	coverWork coverWork
	// sidecar is the attestation sidecar's probe and its last answer.
	sidecar sidecarWatch
}

func newIngest(c *core, cfg Config) *Ingest {
	return &Ingest{
		core:            c,
		matchWake:       make(chan struct{}, 1),
		coverWork:       coverWork{wake: make(chan struct{}, 1), fails: map[coverKey]int{}},
		uploadRetention: cmp.Or(cfg.UploadRetention, 7*24*time.Hour),
		openedNS:        time.Now().UnixNano(),
	}
}
