package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// PinMove is one entity whose home pins follow it to another pid, as API
// pids ("al-...", "pl-..."), those of the accounts in Of, or with none of all.
type PinMove struct {
	From, To string
	Of       []string
}

// RepointPins rewrites the home pins named in moves to name the pid they moved
// to, for entities that were replaced, merged into another or left empty, and
// answers the accounts whose pins changed. A moved pin keeps its place; an
// account that held both ends keeps one, at the place of whichever came first.
// Only the document's pinned list is rewritten, in one transaction with the
// read, so nothing an account saved meanwhile is overwritten.
func (d *DB) RepointPins(ctx context.Context, moves []PinMove) ([]string, error) {
	fail := func(err error) ([]string, error) {
		return nil, fmt.Errorf("db: repointing pins: %w", err)
	}
	if len(moves) == 0 {
		return nil, nil
	}
	to := make(map[string]PinMove, len(moves))
	where := make([]string, 0, len(moves))
	args := make([]any, 0, len(moves))
	for _, m := range moves {
		if m.From == m.To {
			continue
		}
		to[m.From] = m
		where = append(where, "instr(json, ?) > 0")
		args = append(args, quoted(m.From))
	}
	if len(to) == 0 {
		return nil, nil
	}
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT user_id, json FROM prefs WHERE `+strings.Join(where, " OR "), args...)
	if err != nil {
		return fail(err)
	}
	docs := map[string]string{}
	for rows.Next() {
		var id, doc string
		if err := rows.Scan(&id, &doc); err != nil {
			rows.Close()
			return fail(err)
		}
		docs[id] = doc
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fail(err)
	}
	rows.Close()
	var out []string
	now := time.Now().UnixNano()
	for _, id := range slices.Sorted(maps.Keys(docs)) {
		theirs := map[string]string{}
		for from, m := range to {
			if len(m.Of) == 0 || slices.Contains(m.Of, id) {
				theirs[from] = m.To
			}
		}
		doc, moved, err := repointPinnedList(docs[id], theirs)
		if err != nil {
			return fail(fmt.Errorf("account %s: %w", id, err))
		}
		if !moved {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE prefs SET json = ?, updated_at_ns = ? WHERE user_id = ?`, doc, now, id); err != nil {
			return fail(err)
		}
		out = append(out, id)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return out, nil
}

// repointPinnedList rewrites the document's pinned list through to,
// leaving every other member of the document as it was, and reports
// whether the list changed.
func repointPinnedList(doc string, to map[string]string) (string, bool, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(doc), &members); err != nil {
		return "", false, err
	}
	raw, ok := members["pinned"]
	if !ok {
		return doc, false, nil
	}
	var pins []string
	if err := json.Unmarshal(raw, &pins); err != nil {
		return "", false, err
	}
	seen := make(map[string]bool, len(pins))
	out := make([]string, 0, len(pins))
	for _, pin := range pins {
		if next, ok := to[pin]; ok {
			pin = next
		}
		if !seen[pin] {
			seen[pin] = true
			out = append(out, pin)
		}
	}
	if slices.Equal(out, pins) {
		return doc, false, nil
	}
	list, err := json.Marshal(out)
	if err != nil {
		return "", false, err
	}
	members["pinned"] = list
	res, err := json.Marshal(members)
	return string(res), err == nil, err
}

// quoted is a pid as it reads inside a JSON document.
func quoted(pid string) string { return `"` + pid + `"` }

// playlistHandoverPrefix keys the records below among the settings rows,
// by the bare pid of the playlist being handed over.
const playlistHandoverPrefix = "playlist-handover:"

// PlaylistHandover is the record of a smart playlist being handed over as
// a fixed copy, kept from before the copy is made until the playlist is
// gone, so that a handover that stops anywhere can be run again and finish
// with the copy it made rather than make another.
type PlaylistHandover struct {
	// SourcePID is the bare pid of the playlist being handed over.
	SourcePID string `json:"-"`
	// CopyPID is the bare pid of its fixed copy; empty from when the copy
	// is about to be made until it is named.
	CopyPID string `json:"copy,omitempty"`
	// UserID is the account the playlist belongs to, which is being
	// deleted, and TakerID the account the copy is for.
	UserID  string `json:"user"`
	TakerID string `json:"taker"`
}

// PutPlaylistHandover stores a record whole, replacing any for the same
// playlist.
func (d *DB) PutPlaylistHandover(ctx context.Context, h PlaylistHandover) error {
	raw, err := json.Marshal(h)
	if err != nil {
		return fmt.Errorf("db: encoding a playlist handover: %w", err)
	}
	return d.SettingSet(ctx, playlistHandoverPrefix+h.SourcePID, string(raw), time.Now().UnixNano())
}

// PlaylistHandoverFor reads the record of one playlist's handover;
// ErrNotFound when there is none.
func (d *DB) PlaylistHandoverFor(ctx context.Context, sourcePID string) (PlaylistHandover, error) {
	raw, err := d.SettingGet(ctx, playlistHandoverPrefix+sourcePID)
	if err != nil {
		return PlaylistHandover{}, err
	}
	return decodePlaylistHandover(sourcePID, raw)
}

func decodePlaylistHandover(sourcePID, raw string) (PlaylistHandover, error) {
	h := PlaylistHandover{SourcePID: sourcePID}
	if err := json.Unmarshal([]byte(raw), &h); err != nil {
		return PlaylistHandover{}, fmt.Errorf("db: reading the handover of playlist %s: %w", sourcePID, err)
	}
	return h, nil
}

// DeletePlaylistHandover removes one record; a missing one is a no-op.
func (d *DB) DeletePlaylistHandover(ctx context.Context, sourcePID string) error {
	return d.SettingDelete(ctx, playlistHandoverPrefix+sourcePID)
}

// PlaylistHandoversOf reads every record of an account's playlists, by
// source pid, for the account's deletion to deal with what a handover that
// stopped left. A record this build cannot read is nobody's here.
func (d *DB) PlaylistHandoversOf(ctx context.Context, userID string) ([]PlaylistHandover, error) {
	rows, err := d.SettingsWithPrefix(ctx, playlistHandoverPrefix)
	if err != nil {
		return nil, err
	}
	var out []PlaylistHandover
	for key, raw := range rows {
		h, err := decodePlaylistHandover(key[len(playlistHandoverPrefix):], raw)
		if err == nil && h.UserID == userID {
			out = append(out, h)
		}
	}
	slices.SortFunc(out, func(a, b PlaylistHandover) int { return strings.Compare(a.SourcePID, b.SourcePID) })
	return out, nil
}

// DeletePlaylistHandoversOf removes every record of an account's
// playlists, for the account's deletion to clear what a handover that
// stopped left.
func (d *DB) DeletePlaylistHandoversOf(ctx context.Context, userID string) error {
	records, err := d.PlaylistHandoversOf(ctx, userID)
	if err != nil {
		return err
	}
	var failed error
	for _, h := range records {
		failed = errors.Join(failed, d.DeletePlaylistHandover(ctx, h.SourcePID))
	}
	return failed
}
