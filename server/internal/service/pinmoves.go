package service

import (
	"context"

	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// repointHomePins moves the home pins of accounts along moves and tells
// those whose pins changed, which it answers.
func (l *core) repointHomePins(ctx context.Context, moves []wdb.PinMove) ([]string, error) {
	pinners, err := l.db.RepointPins(ctx, moves)
	if err != nil {
		return nil, &Error{Kind: KindInternal, Err: err}
	}
	for _, id := range pinners {
		l.emitUserEvent(ctx, id, eventPrefs, "")
	}
	return pinners, nil
}

// repointMerged moves the home pins of every entity a write merged away
// to the one it ended in, the named entity's own merge included. The edit
// already committed, so a failure is logged and the edit stands.
func (l *core) repointMerged(ctx context.Context, merges []model.EntityMerge) {
	var moves []wdb.PinMove
	for _, m := range merges {
		prefix := entityPrefixForMerge(m.EntityType)
		if prefix == "" {
			continue
		}
		moves = append(moves, wdb.PinMove{From: apiPID(prefix, m.Loser), To: apiPID(prefix, m.Survivor)})
	}
	if _, err := l.repointHomePins(ctx, moves); err != nil {
		l.log.Warn("moving the home pins of merged entities", "err", err)
	}
}

// foldedOf lists the releases a write merged away and the ones they
// became, as the write's own report names them. The entity the write
// named is left out: the report's merged-into answers for it.
func foldedOf(merges []model.EntityMerge, named model.PID) []FoldedDTO {
	var out []FoldedDTO
	for _, m := range merges {
		if m.Loser == named {
			continue
		}
		if prefix := entityPrefixForMerge(m.EntityType); prefix != "" {
			out = append(out, FoldedDTO{PID: apiPID(prefix, m.Loser), Into: apiPID(prefix, m.Survivor)})
		}
	}
	return out
}

// entityPrefixForMerge is the API pid prefix of an entity a write can
// merge and a person can pin or follow; empty for the rest.
func entityPrefixForMerge(et model.MergeEntity) string {
	switch et {
	case model.MergeAlbum:
		return PrefixAlbum
	case model.MergeReleaseGroup:
		return PrefixReleaseGroup
	case model.MergeArtist:
		return PrefixArtist
	}
	return ""
}
