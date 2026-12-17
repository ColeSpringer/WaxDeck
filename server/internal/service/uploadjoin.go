package service

import (
	"context"
	"os"
	"path/filepath"

	"github.com/colespringer/waxbin/inbox"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/scan"
)

// landedItem names the item an applied import's staged file now backs,
// with the audio essence the import recorded, and whether the file
// joined an item the import did not make: a copy of one the library
// held, a further part of its book, an encoding taking it over. owned
// holds the items this entry's files made, in an earlier attempt or this
// one, which a book's later parts land on.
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
	if uc == nil {
		return nil
	}
	pid := l.occupantItemPID(ctx, occ)
	if pid == "" {
		return nil
	}
	it, ok := l.itemInReach(ctx, uc, pid)
	if !ok {
		return nil
	}
	return it
}

// occupantItemPID is the item whose file holds a refused file's place,
// "" when none resolves.
func (l *Ingest) occupantItemPID(ctx context.Context, occ *inbox.Occupant) model.PID {
	if occ.ItemPID != "" || occ.FilePID == "" {
		return occ.ItemPID
	}
	// A book's part names its file only; its audio finds the book.
	f, err := l.lib.File(ctx, occ.FilePID)
	if err != nil || f.EssenceHash == "" {
		return ""
	}
	it, _, err := l.lib.ResolveRef(ctx, model.PortableRef{Essence: f.EssenceHash})
	if err != nil || it == nil {
		return ""
	}
	return it.PID
}
