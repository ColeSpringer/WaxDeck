package service

import (
	"context"
	"fmt"

	"github.com/colespringer/waxbin/model"
)

// maxItemLookup bounds one item lookup; a longer list, a queue for one, is
// read back in pieces of it.
const maxItemLookup = 100

// ResolveItems answers the summaries behind a list of item pids, each as
// GET /items/{pid} answers it, in request order and once per occurrence,
// and names the pids no item answers to.
//
// A pid the caller cannot be answered for is left out rather than erroring.
// Departed is the subset gone for everyone: the catalog holds no item under
// its ULID (a kind change folded it into another), the one it holds is of a
// kind the prefix never reaches, or it was purged from the trash, pruned or
// deleted permanently with nothing left to restore it. An item in the trash,
// one an undo sent back to review or one whose library was removed is
// answered as that read answers it: a restore, a decision or a re-added
// folder brings it back under the same pid. One out of
// the caller's sight, a grant or a content rule away, is left out unnamed,
// because each of those can end with the item back, and a client dropping
// it would turn that into a loss.
func (l *Reads) ResolveItems(ctx context.Context, uc *UserCtx, apiPIDs []string) ([]ItemSummary, []string, error) {
	if len(apiPIDs) > maxItemLookup {
		return nil, nil, errInvalid(fmt.Sprintf("at most %d pids", maxItemLookup))
	}
	type ask struct {
		api, prefix string
		pid         model.PID
	}
	asks := make([]ask, 0, len(apiPIDs))
	pids := make([]model.PID, 0, len(apiPIDs))
	for _, api := range apiPIDs {
		// parseAPIPID answers the ULID in its stored spelling, whatever
		// case was asked; departed names the pid as it was asked.
		prefix, pid, ok := parseAPIPID(api)
		if !ok || !itemPrefix(prefix) {
			return nil, nil, errInvalid("not an item pid: " + api)
		}
		asks = append(asks, ask{api: api, prefix: prefix, pid: pid})
		pids = append(pids, pid)
	}
	views, err := l.readItems(ctx, pids)
	if err != nil {
		return nil, nil, classify(err)
	}
	read := make([]*model.ItemView, 0, len(views))
	for _, v := range views {
		read = append(read, v)
	}
	verdicts, err := l.Grants.tagVerdicts(ctx, uc, read)
	if err != nil {
		return nil, nil, err
	}
	shown := make(map[model.PID]bool, len(views))
	var forGood []model.PID
	var gone []*model.ItemView
	for pid, v := range views {
		shown[pid] = l.Grants.viewVisible(ctx, uc, v) && l.Grants.contentAllows(ctx, uc, verdicts, v)
		if archivedForGood(v) {
			forGood, gone = append(forGood, pid), append(gone, v)
		}
	}
	var restorable map[model.PID][]model.TrashEntry
	var waiting map[string]bool
	if len(forGood) > 0 {
		if restorable, err = l.lib.RestorableTrash(ctx, forGood); err != nil {
			return nil, nil, classify(err)
		}
		if waiting, err = l.waitAgainFor(ctx, gone); err != nil {
			return nil, nil, &Error{Kind: KindInternal, Err: err}
		}
	}

	art, err := l.itemArtVersions(ctx, read)
	if err != nil {
		return nil, nil, err
	}
	out := make([]ItemSummary, 0, len(asks))
	var departed []string
	named := map[string]bool{}
	for _, a := range asks {
		v := views[a.pid]
		if v == nil || !prefixFitsKind(a.prefix, v.Kind) || (archivedForGood(v) && len(restorable[a.pid]) == 0 && !waiting[string(a.pid)]) {
			if !named[a.api] {
				named[a.api] = true
				departed = append(departed, a.api)
			}
			continue
		}
		if shown[a.pid] {
			out = append(out, summary(v, art))
		}
	}
	return out, departed, nil
}
