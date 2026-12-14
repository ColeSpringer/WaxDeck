package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/jobs"
	"github.com/colespringer/waxbin/model"
	"github.com/colespringer/waxbin/scan"
	"github.com/colespringer/waxbin/waxerr"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// maxKindItems is the most items one kind change names.
const maxKindItems = 500

// KindTallyDTO is what a kind change did, its pids in their current form
// once nameJobTargets shapes them: Converted changed kind in place,
// Absorbed maps each pid folded away to the item that took it in,
// Created are the parts a book split minted, and WriteBackFailures name
// the files whose tags could not be written.
type KindTallyDTO struct {
	Converted         []string
	Absorbed          map[string]string
	Created           []string
	WriteBackFailures []WriteBackFailureDTO
}

// SetItemsKind starts the job that turns the named items into tracks or
// a book. Every item must be one the caller can see and may curate, or
// nothing starts; a kind someone pinned before is replaced, since the
// caller may edit the item. With writeBack the kind is also written into
// the files, which every item's library must then allow.
func (l *Reads) SetItemsKind(ctx context.Context, uc *UserCtx, apiPIDs []string, mediaType string, writeBack bool) (Job, error) {
	if len(apiPIDs) == 0 || len(apiPIDs) > maxKindItems {
		return Job{}, errInvalid(fmt.Sprintf("name between 1 and %d items", maxKindItems))
	}
	var kind model.Kind
	switch mediaType {
	case "music":
		kind = model.KindTrack
	case "audiobook":
		kind = model.KindBook
	default:
		return Job{}, errInvalid("items become music or an audiobook")
	}
	pids := make([]model.PID, 0, len(apiPIDs))
	var target string
	for _, apiPID := range apiPIDs {
		it, err := l.Grants.getVisibleItem(ctx, uc, apiPID)
		if err != nil {
			return Job{}, err
		}
		if it.Kind == model.KindEpisode {
			return Job{}, errInvalid("a podcast episode is what its feed says it is")
		}
		may, err := l.Ingest.MayCurateItem(ctx, uc, apiPID)
		if err != nil {
			return Job{}, &Error{Kind: KindInternal, Err: err}
		}
		if !may {
			return Job{}, &Error{Kind: KindForbidden,
				Msg: "administrators, or the user whose upload brought every one of these items in"}
		}
		if writeBack {
			if err := l.Settings.checkPathWritable(ctx, string(it.Path)); err != nil {
				return Job{}, err
			}
		}
		pids = append(pids, it.PID)
		if target == "" {
			target = itemAPIPID(it)
		}
	}
	release := l.Roots.holdWatcher()
	jobPID, err := l.lib.StartSetItemKind(l.procCtx, pids, kind, waxbin.KindOptions{WriteBack: writeBack, Force: true})
	release()
	if err != nil {
		return Job{}, l.kindRefusal(err)
	}
	// Audited before its starter is recorded: the follow-up that record
	// settles then finds the entry to give the item's new prefix.
	l.Audit.Record(ctx, uc, "item.kind", AuditTarget{Kind: "item", PID: target}, map[string]any{
		"pids": apiPIDs, "mediaType": mediaType, "writeBack": writeBack, "job": apiPID(PrefixJob, jobPID),
	})
	l.Jobs.followStarted(ctx, jobPID, uc.ID)
	// The job is the caller's whether or not the record of who started it
	// landed, so its answer reads it directly, narrowed as Jobs.StatusFor
	// narrows it for a starter who is not an administrator.
	job, err := l.Jobs.Status(ctx, apiPID(PrefixJob, jobPID))
	if err != nil || uc.Admin {
		return job, err
	}
	l.Jobs.narrowJob(ctx, uc, &job)
	return job, nil
}

// kindRefusal words a refused kind change. WaxBin's refusals name display
// paths and bare pids, which are not every caller's to read, so each is
// logged and answered in WaxDeck's words, told apart by its reason.
func (l *Reads) kindRefusal(err error) error {
	if jobs.IsLeaseHeld(err) {
		return classifyMutation(err)
	}
	var why string
	kind := KindInvalid
	switch waxerr.ReasonOf(err) {
	case waxbin.ReasonKindNotOnDisk, waxbin.ReasonKindNoFile:
		kind = KindConflict
		why = "a file of one of these items is not on disk, so it cannot be read as the new kind"
	case waxbin.ReasonKindCueTrack:
		why = "one of these items is a cue track, whose kind follows the file it is cut from"
	case waxbin.ReasonKindSharedFile:
		why = "one of these items shares its file with another item"
	case waxbin.ReasonKindCueSheet:
		why = "one of these items has a cue sheet beside its file, which would cut it into cue tracks; move the sheet aside first"
	default:
		if waxerr.CodeOf(err) != waxerr.CodeInvalid {
			return classify(err)
		}
		why = "these items cannot change kind"
	}
	l.log.Info("a kind change was refused", "err", err)
	return &Error{Kind: kind, Msg: why, Err: err}
}

// kindTally reads a finished kind change's report, its pids still bare
// for nameJobTargets to shape.
func kindTally(raw string) *KindTallyDTO {
	var r waxbin.KindReport
	if json.Unmarshal([]byte(raw), &r) != nil {
		return nil
	}
	out := &KindTallyDTO{}
	for _, p := range r.Converted {
		out.Converted = append(out.Converted, string(p))
	}
	for _, p := range slices.Sorted(maps.Keys(r.Created)) {
		out.Created = append(out.Created, string(p))
	}
	if len(r.Absorbed) > 0 {
		out.Absorbed = make(map[string]string, len(r.Absorbed))
		for from, to := range r.Absorbed {
			out.Absorbed[string(from)] = string(to)
		}
	}
	for _, f := range r.WriteBackFailures {
		out.WriteBackFailures = append(out.WriteBackFailures,
			WriteBackFailureDTO{FilePID: string(f.FilePID), Path: f.Path, Reason: f.Reason})
	}
	return out
}

// kindTallyPIDs lists the items a kind change's report names that may
// still be there: the converted, the created, and those others folded
// into.
func kindTallyPIDs(t *KindTallyDTO) []model.PID {
	out := make([]model.PID, 0, len(t.Converted)+len(t.Created)+len(t.Absorbed))
	for _, p := range t.Converted {
		out = append(out, model.PID(p))
	}
	for _, p := range t.Created {
		out = append(out, model.PID(p))
	}
	for _, to := range t.Absorbed {
		out = append(out, model.PID(to))
	}
	return out
}

// shapeKindTally gives a kind change's pids their current prefix from
// items, the items read for them: an item still there takes its kind's,
// and an absorbed one, which is gone, the kind it had, the other of the
// item that took it in.
func shapeKindTally(t *KindTallyDTO, items map[model.PID]*model.ItemView) {
	current := func(bare string) string {
		if it := items[model.PID(bare)]; it != nil {
			return itemAPIPID(it)
		}
		return bare
	}
	for i, p := range t.Converted {
		t.Converted[i] = current(p)
	}
	for i, p := range t.Created {
		t.Created[i] = current(p)
	}
	if len(t.Absorbed) > 0 {
		shaped := make(map[string]string, len(t.Absorbed))
		for from, to := range t.Absorbed {
			survivor := current(to)
			was := PrefixTrack
			if strings.HasPrefix(survivor, PrefixTrack+"-") {
				was = PrefixBook
			}
			shaped[apiPID(was, model.PID(from))] = survivor
		}
		t.Absorbed = shaped
	}
}

// readItems reads the items pids name, each once, keyed by pid: from the
// catalog in one batch, which a long list spreads over a few statements.
// One the catalog no longer has is absent.
func (l *Reads) readItems(ctx context.Context, pids []model.PID) (map[model.PID]*model.ItemView, error) {
	out := make(map[model.PID]*model.ItemView, len(pids))
	uniq := make([]model.PID, 0, len(pids))
	seen := make(map[model.PID]bool, len(pids))
	for _, p := range pids {
		if p != "" && !seen[p] {
			seen[p] = true
			uniq = append(uniq, p)
		}
	}
	if len(uniq) == 0 {
		return out, nil
	}
	if l.kindReadHook != nil {
		for _, p := range uniq {
			it, err := l.kindReadHook(ctx, p)
			switch {
			case err == nil:
				out[p] = it
			case KindOf(classify(err)) != KindNotFound:
				return out, err
			}
		}
		return out, nil
	}
	views, err := l.lib.GetMany(ctx, uniq)
	if err != nil {
		return out, err
	}
	for _, v := range views {
		out[v.PID] = v
	}
	return out, nil
}

// followIdentities brings WaxDeck's own rows to the items an ended job
// re-kinded, folded or minted: a kind change's, or a scan's. Run again it
// finds nothing left to move, so a restart repeating it is harmless; a
// failure is answered, for the caller to keep the job's origin and try
// again at the next start.
func (l *Reads) followIdentities(ctx context.Context, j *model.Job) error {
	switch j.Kind {
	case "set-kind":
		return l.followKindChange(ctx, j)
	case "scan":
		return l.followScanIdentities(ctx, j)
	}
	return nil
}

// followKindChange follows a kind change's report.
func (l *Reads) followKindChange(ctx context.Context, j *model.Job) error {
	var r waxbin.KindReport
	if j.Result != "" {
		if err := json.Unmarshal([]byte(j.Result), &r); err != nil {
			l.log.Warn("reading a kind change's report", "job", string(j.PID), "err", err)
			return nil
		}
	}
	// The catalog completes a crashed change's report from what it
	// recorded when it opens; one it could not is completed by a later
	// open. A change cut off before it named its targets did nothing.
	if j.State == model.JobCrashed && j.Params != "" && len(r.Targets) == 0 {
		return errors.New("the report of a kind change a crash cut off is not complete yet")
	}
	return l.remapIdentities(ctx, j.PID, r.Converted, r.Absorbed, r.Created)
}

// followScanIdentities follows what a scan did to items' pids, which its
// job records whenever it changed anything.
func (l *Reads) followScanIdentities(ctx context.Context, j *model.Job) error {
	if j.Result == "" {
		return nil
	}
	var r struct{ scan.Result }
	if err := json.Unmarshal([]byte(j.Result), &r); err != nil {
		l.log.Warn("reading a scan's result", "job", string(j.PID), "err", err)
		return nil
	}
	return l.remapIdentities(ctx, j.PID, r.Converted, r.Absorbed, r.Created)
}

// remapIdentities moves WaxDeck's rows after job changed items' kind:
// rows keyed by a pid folded away move to the item that took it in, rows
// holding a pid's prefixed form take the prefix its kind has now, and
// each part a split minted is granted to whoever could edit the item it
// came from.
func (l *Reads) remapIdentities(ctx context.Context, job model.PID, converted []model.PID, absorbed, created map[model.PID]model.PID) error {
	if len(converted) == 0 && len(absorbed) == 0 && len(created) == 0 {
		return nil
	}
	// A bounded transaction: a stop asked for mid-way must not cut it.
	ctx = context.WithoutCancel(ctx)
	moves := wdb.KindMoves{Absorbed: map[string]string{}, Kinds: map[string]string{}, Created: map[string]string{}}
	// An item gone since has nothing to move; a catalog that could not
	// answer fails the follow-up, which keeps it for a repeat.
	pids := slices.Clone(converted)
	for _, to := range absorbed {
		pids = append(pids, to)
	}
	items, err := l.readItems(ctx, pids)
	if err != nil {
		l.log.Warn("reading the items a job changed the kind of", "job", string(job), "err", err)
		return err
	}
	kindOf := func(p model.PID) {
		if it := items[p]; it != nil {
			moves.Kinds[string(p)] = mediaTypeForKind(it.Kind)
		}
	}
	for _, p := range converted {
		kindOf(p)
	}
	for from, to := range absorbed {
		moves.Absorbed[string(from)] = string(to)
		kindOf(to)
	}
	for part, from := range created {
		moves.Created[string(part)] = string(from)
	}
	if len(moves.Absorbed) == 0 && len(moves.Kinds) == 0 && len(moves.Created) == 0 {
		return nil
	}
	remap := l.db.RemapItems
	if l.remapHook != nil {
		remap = l.remapHook
	}
	if err := remap(ctx, moves); err != nil {
		l.log.Warn("moving WaxDeck's rows after items changed kind", "job", string(job), "err", err)
		return err
	}
	return nil
}
