package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// PlayerEndpointRow is one persisted device endpoint (cast, DLNA,
// jukebox). Client endpoints are never persisted: they exist while
// their WebSocket connection does.
type PlayerEndpointRow struct {
	ID          string
	Kind        string
	DeviceKey   string
	Name        string
	Address     string
	Details     string
	Shared      bool
	LastSeenNS  int64
	CreatedAtNS int64
}

// UpsertPlayerEndpoint records a discovered device endpoint, keyed by
// its stable device identity, and returns the row (the existing id
// wins on rediscovery, so a device keeps its endpoint pid across
// address changes and restarts).
func (d *DB) UpsertPlayerEndpoint(ctx context.Context, row PlayerEndpointRow) (PlayerEndpointRow, error) {
	_, err := d.w.ExecContext(ctx, `
		INSERT INTO player_endpoints (id, kind, device_key, name, address, details, shared, last_seen_ns, created_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (kind, device_key) DO UPDATE SET
			name = excluded.name,
			address = excluded.address,
			details = excluded.details,
			last_seen_ns = excluded.last_seen_ns`,
		row.ID, row.Kind, row.DeviceKey, row.Name, row.Address, row.Details,
		boolInt(row.Shared), row.LastSeenNS, row.CreatedAtNS)
	if err != nil {
		return PlayerEndpointRow{}, fmt.Errorf("db: upserting player endpoint: %w", err)
	}
	return d.playerEndpointByKey(ctx, row.Kind, row.DeviceKey)
}

func (d *DB) playerEndpointByKey(ctx context.Context, kind, deviceKey string) (PlayerEndpointRow, error) {
	var row PlayerEndpointRow
	var shared int
	err := d.r.QueryRowContext(ctx, `
		SELECT id, kind, device_key, name, address, details, shared, last_seen_ns, created_at_ns
		FROM player_endpoints WHERE kind = ? AND device_key = ?`, kind, deviceKey).
		Scan(&row.ID, &row.Kind, &row.DeviceKey, &row.Name, &row.Address, &row.Details,
			&shared, &row.LastSeenNS, &row.CreatedAtNS)
	if errors.Is(err, sql.ErrNoRows) {
		return PlayerEndpointRow{}, ErrNotFound
	}
	if err != nil {
		return PlayerEndpointRow{}, fmt.Errorf("db: reading player endpoint: %w", err)
	}
	row.Shared = shared != 0
	return row, nil
}

// ListPlayerEndpoints returns every persisted device endpoint.
func (d *DB) ListPlayerEndpoints(ctx context.Context) ([]PlayerEndpointRow, error) {
	rows, err := d.r.QueryContext(ctx, `
		SELECT id, kind, device_key, name, address, details, shared, last_seen_ns, created_at_ns
		FROM player_endpoints ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, fmt.Errorf("db: listing player endpoints: %w", err)
	}
	defer rows.Close()
	var out []PlayerEndpointRow
	for rows.Next() {
		var row PlayerEndpointRow
		var shared int
		if err := rows.Scan(&row.ID, &row.Kind, &row.DeviceKey, &row.Name, &row.Address,
			&row.Details, &shared, &row.LastSeenNS, &row.CreatedAtNS); err != nil {
			return nil, fmt.Errorf("db: scanning player endpoint: %w", err)
		}
		row.Shared = shared != 0
		out = append(out, row)
	}
	return out, rows.Err()
}

// PlaybackSessionRow is the checkpointed state of one playback
// session. State is the session manager's JSON snapshot; the schema is
// owned by the connect package.
type PlaybackSessionRow struct {
	ID          string
	UserID      string
	EndpointID  string
	Authority   string
	State       string
	Active      bool
	CreatedAtNS int64
	UpdatedAtNS int64
	// SourceKey names the queue the row holds: a user's ended rows hold
	// one row per key.
	SourceKey string
	// Music says the queue stands on a track rather than on an episode or
	// a book. Ended rows are kept so many of each.
	Music bool
}

// SavePlaybackSession upserts a session checkpoint. An ended one leaves
// its user a single ended row of that queue, the latest: usually this
// one, but a session closed late can hold the older place.
func (d *DB) SavePlaybackSession(ctx context.Context, row PlaybackSessionRow) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: saving playback session: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO playback_sessions (id, user_id, endpoint_id, authority, state, active, created_at_ns, updated_at_ns, source_key, music)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			endpoint_id = excluded.endpoint_id,
			authority = excluded.authority,
			state = excluded.state,
			active = excluded.active,
			updated_at_ns = excluded.updated_at_ns,
			source_key = excluded.source_key,
			music = excluded.music`,
		row.ID, row.UserID, row.EndpointID, row.Authority, row.State,
		boolInt(row.Active), row.CreatedAtNS, row.UpdatedAtNS, row.SourceKey, boolInt(row.Music))
	if err != nil {
		return fmt.Errorf("db: saving playback session: %w", err)
	}
	if !row.Active {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM playback_sessions
			WHERE user_id = ? AND active = 0 AND source_key = ? AND id <> (
				SELECT id FROM playback_sessions
				WHERE user_id = ? AND active = 0 AND source_key = ?
				ORDER BY updated_at_ns DESC, id DESC LIMIT 1
			)`, row.UserID, row.SourceKey, row.UserID, row.SourceKey); err != nil {
			return fmt.Errorf("db: dropping a queue's older sessions: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: saving playback session: %w", err)
	}
	return nil
}

// DeactivatePlaybackSessions marks every active session row inactive.
// Called at boot: a crash or restart never resumes remote playback by
// itself, but the final state stays readable as restore history.
func (d *DB) DeactivatePlaybackSessions(ctx context.Context) error {
	if _, err := d.w.ExecContext(ctx,
		`UPDATE playback_sessions SET active = 0 WHERE active = 1`); err != nil {
		return fmt.Errorf("db: deactivating playback sessions: %w", err)
	}
	return nil
}

// EndedPlaybackSessions returns one user's inactive session rows, most
// recently ended first: the newest perKind that stand on music, and the
// newest perKind others. The predicate is the caller's own user
// id alone: shared-endpoint visibility governs live sessions, and
// history is private to whoever played it. Each queue is answered once,
// by its latest row, and one named in held not at all: a restart ends
// rows without the delete SavePlaybackSession makes.
func (d *DB) EndedPlaybackSessions(ctx context.Context, userID string, held []string, perKind int) ([]PlaybackSessionRow, error) {
	keys, err := json.Marshal(append([]string{}, held...))
	if err != nil {
		return nil, fmt.Errorf("db: listing ended playback sessions: %w", err)
	}
	rows, err := d.r.QueryContext(ctx, `
		SELECT id, user_id, endpoint_id, authority, state, created_at_ns, updated_at_ns, source_key, music
		FROM (
			SELECT *, `+sessionRank+` AS rank
			FROM playback_sessions AS ps
			WHERE user_id = ? AND active = 0
				AND source_key NOT IN (SELECT value FROM json_each(?))
				AND NOT `+supersededSession+`
		)
		WHERE rank <= ?
		ORDER BY updated_at_ns DESC, id DESC`, userID, string(keys), perKind)
	if err != nil {
		return nil, fmt.Errorf("db: listing ended playback sessions: %w", err)
	}
	defer rows.Close()
	var out []PlaybackSessionRow
	for rows.Next() {
		var row PlaybackSessionRow
		var music int
		if err := rows.Scan(&row.ID, &row.UserID, &row.EndpointID, &row.Authority,
			&row.State, &row.CreatedAtNS, &row.UpdatedAtNS, &row.SourceKey, &music); err != nil {
			return nil, fmt.Errorf("db: scanning ended playback session: %w", err)
		}
		row.Music = music != 0
		out = append(out, row)
	}
	return out, rows.Err()
}

// DropPlaybackSessions deletes a user's rows of one queue that stood
// where they do by throughNS. An active row goes too, or a restart would
// end it into the history; its session writes it again as it plays.
func (d *DB) DropPlaybackSessions(ctx context.Context, userID, sourceKey string, throughNS int64) error {
	if _, err := d.w.ExecContext(ctx, `
		DELETE FROM playback_sessions WHERE user_id = ? AND source_key = ? AND updated_at_ns <= ?`,
		userID, sourceKey, throughNS); err != nil {
		return fmt.Errorf("db: dropping a queue's playback sessions: %w", err)
	}
	return nil
}

// supersededSession is whether the ended row ps has a later one of the
// same queue.
const supersededSession = `EXISTS (
	SELECT 1 FROM playback_sessions AS later
	WHERE later.user_id = ps.user_id AND later.active = 0 AND later.source_key = ps.source_key
		AND (later.updated_at_ns, later.id) > (ps.updated_at_ns, ps.id))`

// sessionRank numbers each user's ended rows from the newest, those that
// stand on music apart from the others.
const sessionRank = `ROW_NUMBER() OVER (PARTITION BY user_id, music ORDER BY updated_at_ns DESC, id DESC)`

// PrunePlaybackSessions keeps each user's stopped queues that
// EndedPlaybackSessions answers, one row each, and deletes the rest.
func (d *DB) PrunePlaybackSessions(ctx context.Context, perKind int) error {
	if _, err := d.w.ExecContext(ctx, `
		DELETE FROM playback_sessions WHERE id IN (
			SELECT id FROM playback_sessions AS ps WHERE active = 0 AND `+supersededSession+`
		)`); err != nil {
		return fmt.Errorf("db: pruning playback sessions: %w", err)
	}
	_, err := d.w.ExecContext(ctx, `
		DELETE FROM playback_sessions WHERE id IN (
			SELECT id FROM (
				SELECT id, `+sessionRank+` AS rank FROM playback_sessions WHERE active = 0
			) WHERE rank > ?
		)`, perKind)
	if err != nil {
		return fmt.Errorf("db: pruning playback sessions: %w", err)
	}
	return nil
}
