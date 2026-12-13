package service

import (
	"context"
	"os"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/inbox"
	"github.com/colespringer/waxbin/model"
)

// createdFeed follows the catalog's change feed from a point for the
// items created past it. An imported file backing an item created after
// the point is one the import made; one backing any other item joined
// it: a copy of an item the library held, or a further part of its
// book. The feed is read rather than the import's own report because
// the report says only when a file was attached as a copy, not when a
// part folded into a book or a better encoding took an item over.
type createdFeed struct {
	read    func(ctx context.Context, since int64) ([]model.Change, error)
	tail    func(ctx context.Context) (int64, error)
	seq     int64
	created map[model.PID]bool
	// broken is set once the feed cannot be followed (unreadable, or a
	// catalog replaced under it); every file then counts as joined,
	// since a grant wrongly withheld is an administrator's fix and one
	// wrongly given is the defect.
	broken bool
}

// followCreated starts following the feed from its present tail.
func (l *Ingest) followCreated(ctx context.Context) *createdFeed {
	f := &createdFeed{read: l.lib.Changes, tail: l.lib.LatestChangeSeq, created: map[model.PID]bool{}}
	f.restart(ctx)
	if f.broken {
		l.log.Warn("the change feed's tail could not be read before an import")
	}
	return f
}

// restart moves the feed's start to the catalog's present tail, just
// before a file is applied: what it then reports made is what that apply
// made, and not something another import or a scan created while an
// earlier file of the entry was applied. A feed that broke stays broken.
func (f *createdFeed) restart(ctx context.Context) {
	if f.broken {
		return
	}
	seq, err := f.tail(ctx)
	if err != nil {
		f.broken = true
		return
	}
	f.seq = seq
	clear(f.created)
}

// made reports whether the item was created since the feed's start,
// reading what the feed gained since it last looked.
func (f *createdFeed) made(ctx context.Context, pid model.PID) bool {
	for !f.broken {
		rows, err := f.read(ctx, f.seq)
		if err != nil {
			f.broken = true
			break
		}
		// Pages come back strictly after the seq asked for; one that
		// does not advance would spin, so it ends the read.
		if len(rows) == 0 || rows[len(rows)-1].Seq <= f.seq {
			break
		}
		for _, c := range rows {
			f.seq = c.Seq
			switch {
			case c.EntityType == model.ChangeCatalog:
				f.broken = true
			case c.EntityType == "item" && c.Op == model.OpCreate:
				f.created[c.EntityPID] = true
			}
		}
	}
	return !f.broken && f.created[pid]
}

// landedItem names the item an applied import's staged file now backs,
// with the audio essence the import recorded, and whether the file
// joined an item the import did not create. owned holds the items this
// entry's files created in an earlier attempt, which a retried decide
// lands the rest of a book onto.
func (l *Ingest) landedItem(ctx context.Context, res *waxbin.AcquiredResult, report *inbox.Report,
	doc *reviewTrackDoc, feed *createdFeed, owned map[string]bool) (importedFile, error) {
	var action *inbox.Action
	for i := range res.Plan.Actions {
		if res.Plan.Actions[i].Src == doc.Path {
			action = &res.Plan.Actions[i]
			break
		}
	}
	// What the import did decides, and the plan only when the report is
	// silent: a file the plan would attach can start an item of its own
	// once its tags give it another recording.
	var out importedFile
	reported := false
	if action != nil {
		out.essence = action.Essence
		for _, f := range report.Files {
			if f.Path == action.Dst && f.ItemPID != "" {
				out.pid, out.joined, reported = string(f.ItemPID), f.AttachedAsCopy, true
			}
		}
	}
	if !reported {
		out.joined = res.AttachedTo != ""
	}
	if out.pid == "" {
		// A cue rip's file names no one item; the essence finds it.
		pid, essence, err := l.resolveImportedItem(ctx, res.Plan, doc)
		if err != nil {
			return importedFile{joined: true}, err
		}
		out.pid, out.essence = pid, essence
	}
	if !out.joined {
		out.joined = !owned[out.pid] && !feed.made(ctx, model.PID(out.pid))
	}
	return out, nil
}

// heldWhereItGoes names the item whose file already stands where an
// import plan refused to put a staged file, when that file is the staged
// file's own audio, in the library the plan targets, on disk: importing
// it would add nothing the library lacks. Anything else - another file
// in its place, an uncataloged one, a refusal of another kind - answers
// "", leaving the plan's refusal standing and the staged bytes waiting
// for another try.
func (l *Ingest) heldWhereItGoes(ctx context.Context, res *waxbin.AcquiredResult) model.PID {
	if res.Plan == nil || len(res.Plan.Actions) == 0 {
		return ""
	}
	a := &res.Plan.Actions[0]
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
