package service

import (
	"context"
	"slices"

	"github.com/colespringer/waxbin/model"
)

// QueueArt is what can picture a stopped queue: the API pid of what it
// was built from, and of the entry it stopped on. Either may be empty,
// and the source's may name no entity (a genre is its bucket's key).
type QueueArt struct{ Source, Entry string }

// QueueCover is a queue's picture: whose cover, and its version. Zero
// for none.
type QueueCover struct{ PID, Hash string }

// QueueCovers answers each queue's picture, in order: the cover of what
// it was built from where that has one the caller can open, else that of
// the entry it stopped on. One read per kind for the whole list.
func (l *Reads) QueueCovers(ctx context.Context, uc *UserCtx, queues []QueueArt) ([]QueueCover, error) {
	covers := map[string]QueueCover{} // by canonical API pid
	var entities []string
	var items []model.PID
	for _, q := range queues {
		if pid, ok := canonicalPID(q.Source); ok && !slices.Contains(entities, pid) {
			if prefix, _, _ := parseAPIPID(pid); entityCardKind[prefix] != "" {
				entities = append(entities, pid)
			}
		}
		if _, pid, ok := parseAPIPID(q.Entry); ok && !slices.Contains(items, pid) {
			items = append(items, pid)
		}
	}
	if len(entities) > 0 {
		cards, _, err := l.EntityCards(ctx, uc, entities)
		if err != nil {
			return nil, err
		}
		for _, c := range cards {
			if c.ArtHash != "" {
				covers[c.PID] = QueueCover{PID: c.PID, Hash: c.ArtHash}
			}
		}
	}
	entries := map[model.PID]QueueCover{}
	if len(items) > 0 {
		views, err := l.lib.GetMany(ctx, items)
		if err != nil {
			return nil, classify(err)
		}
		opens, err := l.openItems(ctx, uc, views)
		if err != nil {
			return nil, err
		}
		views = slices.DeleteFunc(views, func(v *model.ItemView) bool { return !opens[v.PID] })
		art, err := l.itemArtVersions(ctx, views)
		if err != nil {
			return nil, err
		}
		for _, v := range views {
			if hash := art[v.PID]; hash != "" {
				entries[v.PID] = QueueCover{PID: itemAPIPID(v), Hash: hash}
			}
		}
	}
	out := make([]QueueCover, len(queues))
	for i, q := range queues {
		if pid, ok := canonicalPID(q.Source); ok {
			out[i] = covers[pid]
		}
		if out[i] == (QueueCover{}) {
			if _, pid, ok := parseAPIPID(q.Entry); ok {
				out[i] = entries[pid]
			}
		}
	}
	return out, nil
}

// canonicalPID is an API pid as the catalog spells it, false for a string
// that is none.
func canonicalPID(s string) (string, bool) {
	prefix, pid, ok := parseAPIPID(s)
	if !ok {
		return "", false
	}
	return apiPID(prefix, pid), true
}
