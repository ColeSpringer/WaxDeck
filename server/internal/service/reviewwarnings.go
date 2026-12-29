package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// DecisionWords are the sentences a decision is answered with: what it
// could not do, and what became of the files that landed as they should but
// not as items of their own.
type DecisionWords struct {
	Warnings []string
	Notes    []string
}

// decisionWarning is a sentence on what a decision could not do: as
// whoever decided is answered it and as the entry keeps it, each "" where
// that reader may not read it. A note is of what went well, which the
// entry does not keep.
type decisionWarning struct {
	said, kept string
	note       bool
}

// everyones is a sentence that reads the same to everybody.
func everyones(s string) decisionWarning { return decisionWarning{said: s, kept: s} }

// noted is a note for whoever decided.
func noted(s string) decisionWarning { return decisionWarning{said: s, note: true} }

// leftAlone adds that a decision did not do its part, as what says, to a
// file the library held before it, or to one that brought back an item it
// may not edit. One held where it would go says that instead, once with
// what its landing said.
func leftAlone(warnings []decisionWarning, doc reviewTrackDoc, what string) []decisionWarning {
	name := filepath.Base(doc.Path)
	w := everyones(name + ": already in the library; " + what)
	switch {
	case doc.Revived:
		w = everyones(name + ": brought back an item whose file was gone; " + what)
	case doc.Held:
		w = everyones(heldWords(name))
	}
	if slices.Contains(warnings, w) {
		return warnings
	}
	return append(warnings, w)
}

// decisionReaders are who a decision's sentences are worded for: whoever
// decides, nil for one nobody asked for, and the entry's uploader, by what
// they may read. They are one reader where the uploader decides, and where
// the entry has no uploader left, as administrators alone read it then.
type decisionReaders struct {
	decider, uploader *UserCtx
	one               bool
}

// decisionReadersOf reads who a decision of entry by decider is worded
// for. An uploader whose grants cannot be read counts as granted nothing.
func (l *Ingest) decisionReadersOf(ctx context.Context, decider *UserCtx, entry *wdb.ReviewEntry) decisionReaders {
	alone := decisionReaders{decider: decider, uploader: decider, one: true}
	if entry.UploadedBy == "" || decider != nil && decider.ID == entry.UploadedBy {
		return alone
	}
	// A disabled account reads its entries again once it is enabled.
	u, err := l.db.UserByID(ctx, entry.UploadedBy)
	if errors.Is(err, wdb.ErrNotFound) {
		return alone
	}
	var uploader *UserCtx
	if err == nil {
		uploader, err = l.Grants.UserCtx(ctx, u)
	}
	if err != nil {
		l.log.Warn("reading what a review entry's uploader may read", "entry", entry.ID, "err", err)
		uploader = &UserCtx{ID: entry.UploadedBy}
	}
	return decisionReaders{decider: decider, uploader: uploader}
}

// word is one sentence as words puts it to each reader, "" for one who may
// not read it.
func (r decisionReaders) word(words func(reader *UserCtx) string) decisionWarning {
	said := words(r.decider)
	if r.one {
		return everyones(said)
	}
	return decisionWarning{said: said, kept: words(r.uploader)}
}

// words is word for a list, whose length may differ by reader.
func (r decisionReaders) words(words func(reader *UserCtx) []string) []decisionWarning {
	var out []decisionWarning
	for _, s := range words(r.decider) {
		w := decisionWarning{said: s}
		if r.one {
			w.kept = s
		}
		out = append(out, w)
	}
	if !r.one {
		for _, s := range words(r.uploader) {
			out = append(out, decisionWarning{kept: s})
		}
	}
	return out
}

// errorWarning is a failure's own text after opening: whole to an
// administrator, and to anyone else without what they may not read.
func (l *Ingest) errorWarning(r decisionReaders, opening string, err error) decisionWarning {
	return r.word(func(reader *UserCtx) string {
		if reader == nil || reader.Admin {
			return opening + err.Error()
		}
		return opening + withoutDirectories(l.failureWordsTo(reader, err.Error()))
	})
}

// failureWordsTo is failureWords for reader, nil where administrators
// alone read it: a failure over a file of a library they are not granted,
// as the one that keeps an id off a whole album, does not name it.
func (l *Ingest) failureWordsTo(reader *UserCtx, s string) string {
	return l.Jobs.failureWordsFor(cmp.Or(reader, &UserCtx{AllLibraries: true}), s)
}

// undoWords collects what taking a decision's writes back could not do, each
// sentence once, for readers. An undo hands it down, and whatever finds
// something it cannot put back adds to it and goes on.
type undoWords struct {
	readers  decisionReaders
	warnings []decisionWarning
	entities []entityWarning
	// songs is the undone ones, under a title of whose own an album can be for a
	// while (undoTitle).
	songs []model.PID
}

// called is a name as a sentence says it: a song's title for one made of it.
func (u *undoWords) called(name string) string {
	for _, pid := range u.songs {
		if underUndoTitle(pid, name) {
			return strings.TrimSuffix(strings.TrimSuffix(name, " 2"), undoTitleEnd(pid))
		}
	}
	return name
}

// entityWarning is a sentence on an album, a release group or an artist, which
// opens with the name the undo leaves it, or name where it is gone by then.
type entityWarning struct {
	et   model.MergeEntity
	pid  model.PID
	name string
	w    decisionWarning
}

func (u *undoWords) add(said ...decisionWarning) {
	for _, w := range said {
		if !slices.Contains(u.warnings, w) {
			u.warnings = append(u.warnings, w)
		}
	}
}

// addOf adds a sentence that opens with an entity's name.
func (l *Ingest) addOf(ctx context.Context, u *undoWords, et model.MergeEntity, pid model.PID, w decisionWarning) {
	e := entityWarning{et: et, pid: pid, name: l.entityName(ctx, et, pid), w: w}
	if !slices.Contains(u.entities, e) {
		u.entities = append(u.entities, e)
	}
}

// undone is all an undo that ended has to say.
func (l *Ingest) undone(ctx context.Context, u *undoWords) []decisionWarning {
	for _, e := range u.entities {
		name := cmp.Or(u.called(cmp.Or(l.entityName(ctx, e.et, e.pid), e.name)), "an entry of the library")
		if e.w.said != "" {
			e.w.said = name + ": " + e.w.said
		}
		if e.w.kept != "" {
			e.w.kept = name + ": " + e.w.kept
		}
		u.add(e.w)
	}
	u.entities = nil
	return u.warnings
}

// catalogRefuses reports an error no later try would get past, which an undo
// says and goes on from. Any other stops it, for the next try to finish.
func catalogRefuses(err error) bool {
	switch KindOf(err) {
	case KindInvalid, KindNotFound, KindConflict, KindLocked, KindUnsupported:
		return true
	}
	return false
}

// saidWords is what whoever decided is answered.
func saidWords(warnings []decisionWarning) DecisionWords {
	var out DecisionWords
	for _, w := range warnings {
		switch {
		case w.said == "":
		case w.note:
			out.Notes = append(out.Notes, w.said)
		default:
			out.Warnings = append(out.Warnings, w.said)
		}
	}
	return out
}

// addKept adds to kept what the entry keeps of warnings, each sentence
// once.
func addKept(kept []string, warnings []decisionWarning) []string {
	for _, w := range warnings {
		if w.kept != "" && !slices.Contains(kept, w.kept) {
			kept = append(kept, w.kept)
		}
	}
	return kept
}

// keepWarnings settles on the payload of an entry about to be decided what
// its decision could not do, after what an earlier try's landing said, and
// logs what the uploader may not read.
func (l *Ingest) keepWarnings(entryID string, payload *reviewPayload, warnings []decisionWarning) {
	payload.Warnings = addKept(payload.LandedWarnings, warnings)
	payload.LandedWarnings, payload.ApplyFailed = nil, ""
	for _, w := range warnings {
		if w.said != "" && !w.note && !slices.Contains(payload.Warnings, w.said) {
			l.log.Info("a review decision's warning its uploader may not read", "entry", entryID, "warning", w.said)
		}
	}
}

// applyFailedWords is cause as the uploader of the entry it left waiting
// may read it. An internal failure's is for the log, which has it.
func (l *Ingest) applyFailedWords(uploader *UserCtx, cause error) string {
	if KindOf(cause) == KindInternal {
		return "an internal error stopped it"
	}
	return withoutDirectories(l.failureWordsTo(uploader, cause.Error()))
}

// noteApplyFailed records on a claimed entry an apply without review left
// waiting why it was not applied. The entry is read again: an apply that
// failed part way recorded what landed.
func (l *Ingest) noteApplyFailed(ctx context.Context, held *wdb.ReviewEntry, uploader *UserCtx, cause error) {
	words := "the server stopped before the match was applied"
	if ctx.Err() == nil {
		words = l.applyFailedWords(uploader, cause)
	}
	ctx = context.WithoutCancel(ctx)
	entry, err := l.db.ReviewEntryByID(ctx, held.ID)
	if err != nil {
		l.log.Warn("reading an entry whose apply failed", "entry", held.ID, "err", err)
		return
	}
	var payload reviewPayload
	if err := json.Unmarshal([]byte(entry.Payload), &payload); err != nil {
		l.log.Warn("decoding an entry whose apply failed", "entry", held.ID, "err", err)
		return
	}
	payload.ApplyFailed = words
	if _, err := l.db.SwapReviewPayload(ctx, entry.ID, entry.Payload, marshalJSON(payload)); err != nil {
		l.log.Warn("recording why an apply failed", "entry", entry.ID, "err", err)
	}
}
