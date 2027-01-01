package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/colespringer/waxbin/inbox"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/scan"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// landedItem names the item an applied import's staged file now backs,
// with the audio essence the import recorded, and whether the file
// joined an item the import did not make: a copy of one the library
// held, a further part of its book, an encoding taking it over, an item
// it brought back that the import may not take back (takesBack). owned
// holds the items this entry's files made or took back, in an earlier
// attempt or this one, which a book's later parts land on.
func (l *Ingest) landedItem(ctx context.Context, a *inbox.Action, f *inbox.FileOutcome, owned map[string]bool) (importedFile, error) {
	out := importedFile{pid: string(f.ItemPID), essence: a.Essence}
	if out.pid == "" {
		// A cue rip's file names no one item; the essence finds it.
		pid, err := l.resolveImportedItem(ctx, a.Essence)
		if err != nil {
			return importedFile{joined: true}, err
		}
		out.pid = pid
	}
	out.joined = f.Verdict != scan.VerdictCreated && !owned[out.pid]
	return out, nil
}

// importCurator is who an import decides for: the person deciding, else
// the account whose upload or download the entry is, for an import nobody
// decides (one declined at submission, an automatic apply), as the import
// grants that account what it makes. Nil when that account cannot be read.
func (l *Ingest) importCurator(ctx context.Context, uc *UserCtx, entry *wdb.ReviewEntry) *UserCtx {
	if uc != nil || entry.UploadedBy == "" {
		return uc
	}
	c, err := l.Grants.UserCtxByID(ctx, entry.UploadedBy)
	if err != nil {
		l.log.Warn("reading the account an import decides for", "entry", entry.ID, "err", err)
		return nil
	}
	return c
}

// takesBack reports whether an item an import brought back, one whose file
// was gone, is the entry's own item again: where the one the import
// decides for may edit it, as an administrator or the uploader whose
// upload brought it in. Its decision then writes it as an item the import
// made. Otherwise the file joins it, which keeps its details.
func (l *Ingest) takesBack(ctx context.Context, curator *UserCtx, kind model.Kind, pid model.PID) bool {
	return curator != nil && l.CanCurateItem(ctx, curator, apiPID(prefixForKind(kind), pid))
}

// wasOwn reports whether the item an entry's file was before an undo is the entry's
// still: not where another entry's file brought it back since and has it as its own.
func (l *Ingest) wasOwn(ctx context.Context, entryID, pid string) (bool, error) {
	other, err := l.db.OtherEntryHasItem(ctx, entryID, pid)
	if err != nil {
		return false, &Error{Kind: KindInternal, Err: err}
	}
	return !other, nil
}

// takenBack is the items payload's files took back from an earlier life
// that snap records a write over.
func takenBack(payload *reviewPayload, snap reviewSnapshot) []string {
	var out []string
	for _, doc := range payload.Tracks {
		if doc.PID != "" && doc.Revived && !doc.heldBefore() && snap.names(doc.PID) && !slices.Contains(out, doc.PID) {
			out = append(out, doc.PID)
		}
	}
	return out
}

// releaseTakenBack lets go of the items entryID's decision took back, as
// it stores the snapshot of what it writes over them, from every other
// entry a revert would undo: such an item is the later entry's alone, so
// an earlier decision's revert no longer touches it, and a rematch left with
// nothing to restore no longer reverts. An earlier import has no file of its
// own there by then. A decision that writes nothing over it, an as-is
// decision or a declined import, leaves an earlier rematch its revert.
// Settled here, once, so a listing and a revert read the snapshot as stored.
// The fronts those entries kept for the items go with it.
func (l *Ingest) releaseTakenBack(ctx context.Context, entryID string, pids []string) {
	if len(pids) == 0 {
		return
	}
	released, err := l.db.RewriteRevertSnapshots(ctx, entryID, pids, func(raw string) (string, bool) {
		var snap reviewSnapshot
		if json.Unmarshal([]byte(raw), &snap) != nil {
			return "", false
		}
		named := false
		for _, pid := range pids {
			named = snap.letGo(pid) || named
		}
		return marshalJSON(snap), named
	})
	if err != nil {
		l.log.Warn("letting earlier decisions go of items an import took back", "entry", entryID, "err", err)
		return
	}
	for id, uploader := range released {
		for _, pid := range pids {
			l.dropKeptCover(id, model.PID(pid))
		}
		for _, to := range distinctIDs(l.reviewRecipients(ctx, uploader)) {
			l.emitUserEvent(ctx, to, eventReview, id)
		}
	}
}

// revivedWords names a file that brought back an item its decision may
// not edit.
func revivedWords(name string) string {
	return name + ": brought back an item whose file was gone, which this decision leaves as it was"
}

// heldWords names a file the library already held where it would go.
func heldWords(name string) string {
	return name + ": already in the library; nothing was added"
}

// heldWhereItGoes names the item whose file already stands where an
// import plan refused to put a staged file, when that file is the staged
// file's own audio, in the library the plan targets, on disk: importing
// it would add nothing the library lacks. Anything else - another file
// in its place, an uncataloged one, a refusal of another kind - answers
// "", leaving the plan's refusal standing and the staged bytes waiting
// for another try.
func (l *Ingest) heldWhereItGoes(ctx context.Context, a *inbox.Action) model.PID {
	occ := takenPlace(a)
	if occ == nil || a.Library == nil || a.Essence == "" {
		return ""
	}
	f, err := l.lib.File(ctx, occ.FilePID)
	if err != nil || f.EssenceHash != a.Essence || f.LibraryID != a.Library.ID {
		return ""
	}
	if _, err := os.Stat(string(f.Path)); err != nil {
		return ""
	}
	return occ.ItemPID
}

// takenPlace is the cataloged file whose place a plan refused a staged
// file for, nil for any other refusal.
func takenPlace(a *inbox.Action) *inbox.Occupant {
	if a.Outcome != inbox.OutcomeQuarantine || (a.Code != inbox.HoldExists && a.Code != inbox.HoldOccupiedCase) ||
		a.Occupant == nil || a.Occupant.FilePID == "" || a.Occupant.ItemPID == "" {
		return nil
	}
	return a.Occupant
}

// claimedBySameAudio reports a staged file whose place another file of
// its unit takes with the same audio, as one file sent twice does: the
// other lands it, so this one adds nothing.
func claimedBySameAudio(a *inbox.Action, bySrc map[string]*inbox.Action) bool {
	if a.Code != inbox.HoldClaimed || a.Occupant == nil || a.Essence == "" {
		return false
	}
	o := bySrc[a.Occupant.StagedSrc]
	return o != nil && o.Outcome == inbox.OutcomeImport && o.Essence == a.Essence
}

// refusalWords is why the import would not take a staged file, for the
// person deciding, and for a place something else takes, what: another
// staged file of the entry by its name, an item only when they may see
// it.
func (l *Ingest) refusalWords(ctx context.Context, uc *UserCtx, name string, code inbox.HoldCode, reason string, occ *inbox.Occupant) string {
	msg := name + ": " + l.failureWords(reason)
	if occ == nil {
		return msg
	}
	switch code {
	case inbox.HoldClaimed:
		if occ.StagedSrc != "" {
			return msg + "; " + filepath.Base(occ.StagedSrc) + " of this entry would go there"
		}
	case inbox.HoldExists, inbox.HoldOccupiedCase, inbox.HoldCataloged, inbox.HoldPlaceTaken:
		if it := l.occupantItem(ctx, uc, occ); it != nil {
			holder := `"` + it.Title + `"`
			if it.Artist != "" {
				holder += " by " + it.Artist
			}
			return msg + "; " + holder + " holds that place"
		}
	}
	return msg
}

// occupantItem is the item whose file holds a refused file's place, when
// the person deciding may see it; nil for an import nobody decides.
func (l *Ingest) occupantItem(ctx context.Context, uc *UserCtx, occ *inbox.Occupant) *model.ItemView {
	if uc == nil || occ.ItemPID == "" {
		return nil
	}
	it, ok := l.itemInReach(ctx, uc, occ.ItemPID)
	if !ok {
		return nil
	}
	return it
}
