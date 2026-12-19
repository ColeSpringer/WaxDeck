package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Embedding is one stored track embedding. Essence is the analysis key:
// the audio essence, or essence@window for a cue-carved track, so never a
// bare catalog essence to join on. Vector is packed little-endian float32.
type Embedding struct {
	Essence   string
	ItemPID   string
	Model     string
	Dims      int
	Vector    []byte
	CreatedAt time.Time
}

// GraphEdge is one nearest-neighbor edge of the similarity graph.
type GraphEdge struct {
	Essence  string
	Rank     int
	Neighbor string
	Distance float64
}

// SimilarityWork is one leased analysis work item.
type SimilarityWork struct {
	Essence string
	ItemPID string
}

// UpsertEmbedding stores or replaces one vector, reporting whether it
// replaced a prior one.
func (d *DB) UpsertEmbedding(ctx context.Context, e Embedding) (replaced bool, err error) {
	var existing int
	err = d.w.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM embeddings WHERE essence = ?`, e.Essence).Scan(&existing)
	if err != nil {
		return false, fmt.Errorf("db: checking embedding: %w", err)
	}
	_, err = d.w.ExecContext(ctx, `
		INSERT INTO embeddings (essence, item_pid, model, dims, vector, created_at_ns)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (essence) DO UPDATE SET
			item_pid = excluded.item_pid, model = excluded.model,
			dims = excluded.dims, vector = excluded.vector,
			created_at_ns = excluded.created_at_ns`,
		e.Essence, e.ItemPID, e.Model, e.Dims, e.Vector, time.Now().UnixNano())
	if err != nil {
		return false, fmt.Errorf("db: storing embedding: %w", err)
	}
	return existing > 0, nil
}

// Embeddings streams every stored vector to fn, used to warm the
// in-memory engine. Returns the stored model and dims of the first row
// (mixed models never persist; ingest drops other models on a switch).
func (d *DB) Embeddings(ctx context.Context, fn func(Embedding)) (model string, dims int, err error) {
	rows, err := d.r.QueryContext(ctx,
		`SELECT essence, item_pid, model, dims, vector FROM embeddings`)
	if err != nil {
		return "", 0, fmt.Errorf("db: reading embeddings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var e Embedding
		if err := rows.Scan(&e.Essence, &e.ItemPID, &e.Model, &e.Dims, &e.Vector); err != nil {
			return "", 0, fmt.Errorf("db: reading embeddings: %w", err)
		}
		if model == "" {
			model, dims = e.Model, e.Dims
		}
		fn(e)
	}
	return model, dims, rows.Err()
}

// EmbeddingStats reports coverage figures for the status surface.
func (d *DB) EmbeddingStats(ctx context.Context) (count int, model string, dims int, lastIngest time.Time, err error) {
	err = d.r.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(MAX(created_at_ns), 0) FROM embeddings`).Scan(&count, &lastIngestNS{&lastIngest})
	if err != nil {
		return 0, "", 0, time.Time{}, fmt.Errorf("db: embedding stats: %w", err)
	}
	if count > 0 {
		err = d.r.QueryRowContext(ctx,
			`SELECT model, dims FROM embeddings LIMIT 1`).Scan(&model, &dims)
		if err != nil {
			return 0, "", 0, time.Time{}, fmt.Errorf("db: embedding stats: %w", err)
		}
	}
	return count, model, dims, lastIngest, nil
}

// lastIngestNS scans a nanosecond timestamp into a time.Time, zero for 0.
type lastIngestNS struct{ t *time.Time }

func (s *lastIngestNS) Scan(v any) error {
	ns, ok := v.(int64)
	if !ok || ns == 0 {
		*s.t = time.Time{}
		return nil
	}
	*s.t = time.Unix(0, ns).UTC()
	return nil
}

// DeleteEmbeddingsNotModel removes every vector of a different model
// and, when any went, the whole neighbor graph with them (its edges
// mix models otherwise). One transaction: a crash between the two
// deletes must not leave a graph pointing at vanished vectors.
func (d *DB) DeleteEmbeddingsNotModel(ctx context.Context, model string) (int64, error) {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("db: dropping old-model embeddings: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`DELETE FROM embeddings WHERE model <> ?`, model)
	if err != nil {
		return 0, fmt.Errorf("db: dropping old-model embeddings: %w", err)
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM similarity_graph`); err != nil {
			return 0, fmt.Errorf("db: dropping old-model graph: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("db: dropping old-model embeddings: %w", err)
	}
	return n, nil
}

// ReplaceGraphNode replaces one node's full edge list in a single
// transaction on the write connection.
func (d *DB) ReplaceGraphNode(ctx context.Context, essence string, edges []GraphEdge) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: replacing graph node: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM similarity_graph WHERE essence = ?`, essence); err != nil {
		return fmt.Errorf("db: replacing graph node: %w", err)
	}
	for _, e := range edges {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO similarity_graph (essence, rank, neighbor, distance)
			VALUES (?, ?, ?, ?)`,
			essence, e.Rank, e.Neighbor, e.Distance); err != nil {
			return fmt.Errorf("db: replacing graph node: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: replacing graph node: %w", err)
	}
	return nil
}

// GraphEdges streams the whole graph to fn, used to warm the in-memory
// engine.
func (d *DB) GraphEdges(ctx context.Context, fn func(GraphEdge)) error {
	rows, err := d.r.QueryContext(ctx,
		`SELECT essence, rank, neighbor, distance FROM similarity_graph ORDER BY essence, rank`)
	if err != nil {
		return fmt.Errorf("db: reading graph: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var e GraphEdge
		if err := rows.Scan(&e.Essence, &e.Rank, &e.Neighbor, &e.Distance); err != nil {
			return fmt.Errorf("db: reading graph: %w", err)
		}
		fn(e)
	}
	return rows.Err()
}

// RemoveEmbedding drops one essence's vector, its edges, and every edge
// pointing at it, returning the nodes that lost an edge (they need a
// lazy backfill, recorded by the caller).
func (d *DB) RemoveEmbedding(ctx context.Context, essence string) (affected []string, err error) {
	rows, err := d.r.QueryContext(ctx,
		`SELECT DISTINCT essence FROM similarity_graph WHERE neighbor = ?`, essence)
	if err != nil {
		return nil, fmt.Errorf("db: removing embedding: %w", err)
	}
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			rows.Close()
			return nil, fmt.Errorf("db: removing embedding: %w", err)
		}
		affected = append(affected, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("db: removing embedding: %w", err)
	}
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("db: removing embedding: %w", err)
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM embeddings WHERE essence = ?`,
		`DELETE FROM similarity_graph WHERE essence = ?`,
		`DELETE FROM similarity_graph WHERE neighbor = ?`,
		`DELETE FROM similarity_queue WHERE essence = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, essence); err != nil {
			return nil, fmt.Errorf("db: removing embedding: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("db: removing embedding: %w", err)
	}
	return affected, nil
}

// EnqueueSimilarity queues one track for analysis; a queued or embedded
// essence is left alone.
func (d *DB) EnqueueSimilarity(ctx context.Context, essence, itemPID string) error {
	_, err := d.w.ExecContext(ctx, `
		INSERT INTO similarity_queue (essence, item_pid, enqueued_at_ns)
		SELECT ?, ?, ?
		WHERE NOT EXISTS (SELECT 1 FROM embeddings WHERE essence = ?)
		ON CONFLICT (essence) DO NOTHING`,
		essence, itemPID, time.Now().UnixNano(), essence)
	if err != nil {
		return fmt.Errorf("db: enqueueing analysis: %w", err)
	}
	return nil
}

// maxAnalysisAttempts caps how often one essence is offered. An item a
// worker leases but never reports would otherwise re-lease forever.
// Attempts grow only on a lease, a lease that could not read its track
// gives its attempt back, and a re-rip starts fresh. A row that spent them
// all without its audio judged is cleared for another round by
// PruneExhaustedSimilarity.
const maxAnalysisAttempts = 8

// CarvedKeyMark joins a carved track's frame window to its file's essence
// in an analysis key (essence@start-end); a whole file's key is bare.
const CarvedKeyMark = "@"

// LeaseSimilarityWork leases up to limit queue rows for a worker. The
// lease expires on its own, so a crashed worker's items return to the
// queue without cleanup. Without windows, carved keys wait.
func (d *DB) LeaseSimilarityWork(ctx context.Context, limit int, lease time.Duration, windows bool) ([]SimilarityWork, error) {
	// One clock read for both ends, and expired at now rather than
	// before it: a zero lease is over when taken, and Windows' clock
	// need not tick between two reads in one loop.
	now := time.Now()
	nowNS := now.UnixNano()
	until := now.Add(lease).UnixNano()
	rows, err := d.w.QueryContext(ctx, `
		UPDATE similarity_queue
		SET lease_until_ns = ?, attempts = attempts + 1
		WHERE essence IN (
			SELECT essence FROM similarity_queue
			WHERE lease_until_ns <= ? AND attempts < ? AND (? OR instr(essence, ?) = 0)
			ORDER BY enqueued_at_ns
			LIMIT ?
		)
		RETURNING essence, item_pid`, until, nowNS, maxAnalysisAttempts, windows, CarvedKeyMark, limit)
	if err != nil {
		return nil, fmt.Errorf("db: leasing analysis work: %w", err)
	}
	defer rows.Close()
	var out []SimilarityWork
	for rows.Next() {
		var w SimilarityWork
		if err := rows.Scan(&w.Essence, &w.ItemPID); err != nil {
			return nil, fmt.Errorf("db: leasing analysis work: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// CompleteSimilarityWork removes a queue row once its vector arrived.
func (d *DB) CompleteSimilarityWork(ctx context.Context, essence string) error {
	_, err := d.w.ExecContext(ctx,
		`DELETE FROM similarity_queue WHERE essence = ?`, essence)
	if err != nil {
		return fmt.Errorf("db: completing analysis work: %w", err)
	}
	return nil
}

// RetireSimilarityWork rests a key whose audio cannot be analyzed: never
// leased again, and never queued again while the row stands. Changed audio
// is a new key. The reason is what marks a row's audio judged, so an empty
// one is stored as "unreadable".
func (d *DB) RetireSimilarityWork(ctx context.Context, key, reason string) error {
	if reason == "" {
		reason = "unreadable"
	}
	_, err := d.w.ExecContext(ctx, `
		UPDATE similarity_queue SET attempts = ?, lease_until_ns = 0, last_error = ?
		WHERE essence = ?`, maxAnalysisAttempts, reason, key)
	if err != nil {
		return fmt.Errorf("db: retiring analysis work: %w", err)
	}
	return nil
}

// PruneExhaustedSimilarity removes queue rows out of attempts with their
// audio never judged whose last lease ended before gaveUpBeforeNS, reporting
// how many went. The enqueue leaves a key it holds alone, so this is what
// gives the audio another round once an outage that spent the attempts, or
// a worker that never reported, is over.
//
// The age is read off lease_until_ns like PruneExhaustedAnalysis, since
// enqueued_at_ns never moves; a freshly exhausted row keeps its place for
// the horizon. A retired row stays, however old: its last_error is the
// analyzer's verdict on the audio, which a retry cannot change.
func (d *DB) PruneExhaustedSimilarity(ctx context.Context, gaveUpBeforeNS int64) (int64, error) {
	res, err := d.w.ExecContext(ctx, `
		DELETE FROM similarity_queue
		WHERE attempts >= ? AND last_error = '' AND lease_until_ns < ?`,
		maxAnalysisAttempts, gaveUpBeforeNS)
	if err != nil {
		return 0, fmt.Errorf("db: pruning exhausted analysis work: %w", err)
	}
	return res.RowsAffected()
}

// RefundSimilarityAttempts gives back the attempt a lease charged each of
// keys, in one write, the leases running on: a lease whose read of the
// catalog failed attempted nothing, and charging it would spend every
// queued row's attempts in a lasting failure. A resting row keeps its
// count.
func (d *DB) RefundSimilarityAttempts(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	list, err := json.Marshal(keys)
	if err != nil {
		return fmt.Errorf("db: refunding analysis attempts: %w", err)
	}
	_, err = d.w.ExecContext(ctx, `
		UPDATE similarity_queue SET attempts = MAX(attempts - 1, 0)
		WHERE essence IN (SELECT value FROM json_each(?)) AND last_error = ''`, string(list))
	if err != nil {
		return fmt.Errorf("db: refunding analysis attempts: %w", err)
	}
	return nil
}

// DeferSimilarityWork gives back the attempt a lease charged each of keys
// and holds them leased until until, in one write: work the worker could
// not reach yet, which neither spends an attempt nor comes back before
// then. A resting row is left alone.
func (d *DB) DeferSimilarityWork(ctx context.Context, until time.Time, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	list, err := json.Marshal(keys)
	if err != nil {
		return fmt.Errorf("db: deferring analysis work: %w", err)
	}
	_, err = d.w.ExecContext(ctx, `
		UPDATE similarity_queue SET attempts = MAX(attempts - 1, 0), lease_until_ns = ?
		WHERE essence IN (SELECT value FROM json_each(?)) AND last_error = ''`, until.UnixNano(), string(list))
	if err != nil {
		return fmt.Errorf("db: deferring analysis work: %w", err)
	}
	return nil
}

// scanRows runs q and hands each row to scan; a failure reads as what
// was being read.
func (d *DB) scanRows(ctx context.Context, what, q string, args []any, scan func(*sql.Rows) error) error {
	rows, err := d.r.QueryContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("db: %s: %w", what, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return fmt.Errorf("db: %s: %w", what, err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("db: %s: %w", what, err)
	}
	return nil
}

// QueueState is where one analysis queue row stands.
type QueueState uint8

const (
	// QueueWaiting is a row a worker may lease, or one under a lease: a
	// row's last attempt waits until its lease lapses.
	QueueWaiting QueueState = iota
	// QueueExhausted is a row out of attempts whose audio was never judged;
	// PruneExhaustedSimilarity clears it for another round in time.
	QueueExhausted
	// QueueRetired is a row whose audio the analyzer judged it cannot read.
	QueueRetired
)

// SimilarityQueueStates maps every queued key to where it stands.
func (d *DB) SimilarityQueueStates(ctx context.Context) (map[string]QueueState, error) {
	out := map[string]QueueState{}
	err := d.scanRows(ctx, "reading the analysis queue", `
		SELECT essence, CASE
			WHEN attempts < ? OR lease_until_ns > ? THEN 0
			WHEN last_error <> '' THEN 2
			ELSE 1 END
		FROM similarity_queue`, []any{maxAnalysisAttempts, time.Now().UnixNano()},
		func(rows *sql.Rows) error {
			var key string
			var state QueueState
			if err := rows.Scan(&key, &state); err != nil {
				return err
			}
			out[key] = state
			return nil
		})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// StoredVectors is the embeddings table as the coverage status reads it:
// every key holding a vector, and the model and dims they share and when
// the newest arrived.
type StoredVectors struct {
	Keys       map[string]bool
	Model      string
	Dims       int
	LastIngest time.Time
}

// StoredVectors reads the stored keys in one pass.
func (d *DB) StoredVectors(ctx context.Context) (StoredVectors, error) {
	out := StoredVectors{Keys: map[string]bool{}}
	var newest int64
	err := d.scanRows(ctx, "reading stored vectors", `SELECT essence, created_at_ns FROM embeddings`, nil,
		func(rows *sql.Rows) error {
			var key string
			var at int64
			if err := rows.Scan(&key, &at); err != nil {
				return err
			}
			out.Keys[key] = true
			newest = max(newest, at)
			return nil
		})
	if err != nil {
		return StoredVectors{}, err
	}
	if newest > 0 {
		out.LastIngest = time.Unix(0, newest).UTC()
	}
	// One model at a time: ingest drops the others on a switch.
	err = d.r.QueryRowContext(ctx, `SELECT model, dims FROM embeddings LIMIT 1`).Scan(&out.Model, &out.Dims)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return StoredVectors{}, fmt.Errorf("db: reading stored vectors: %w", err)
	}
	return out, nil
}

// AddSimilarityBackfill records nodes that lost a neighbor edge.
func (d *DB) AddSimilarityBackfill(ctx context.Context, essences []string) error {
	for _, e := range essences {
		if _, err := d.w.ExecContext(ctx, `
			INSERT INTO similarity_backfill (essence) VALUES (?)
			ON CONFLICT (essence) DO NOTHING`, e); err != nil {
			return fmt.Errorf("db: recording backfill: %w", err)
		}
	}
	return nil
}

// TakeSimilarityBackfill pops up to limit backfill entries.
func (d *DB) TakeSimilarityBackfill(ctx context.Context, limit int) ([]string, error) {
	rows, err := d.w.QueryContext(ctx, `
		DELETE FROM similarity_backfill
		WHERE essence IN (SELECT essence FROM similarity_backfill LIMIT ?)
		RETURNING essence`, limit)
	if err != nil {
		return nil, fmt.Errorf("db: taking backfill: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			return nil, fmt.Errorf("db: taking backfill: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// EmbeddingItemPID answers the stored item pid for one essence.
func (d *DB) EmbeddingItemPID(ctx context.Context, essence string) (string, error) {
	var pid string
	err := d.r.QueryRowContext(ctx,
		`SELECT item_pid FROM embeddings WHERE essence = ?`, essence).Scan(&pid)
	if err == sql.ErrNoRows {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("db: embedding item: %w", err)
	}
	return pid, nil
}

// EmbeddingItemPIDs answers stored item pids for a batch of essences in
// a few chunked IN queries; absent essences are absent keys. Discovery
// resolves whole candidate pools here, so round trips are wrong.
func (d *DB) EmbeddingItemPIDs(ctx context.Context, essences []string) (map[string]string, error) {
	out := make(map[string]string, len(essences))
	const chunkSize = 500
	for start := 0; start < len(essences); start += chunkSize {
		chunk := essences[start:min(start+chunkSize, len(essences))]
		placeholders := strings.Repeat("?,", len(chunk)-1) + "?"
		args := make([]any, len(chunk))
		for i, e := range chunk {
			args[i] = e
		}
		rows, err := d.r.QueryContext(ctx,
			`SELECT essence, item_pid FROM embeddings WHERE essence IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("db: embedding items: %w", err)
		}
		for rows.Next() {
			var essence, pid string
			if err := rows.Scan(&essence, &pid); err != nil {
				rows.Close()
				return nil, fmt.Errorf("db: embedding items: %w", err)
			}
			out[essence] = pid
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("db: embedding items: %w", err)
		}
		rows.Close()
	}
	return out, nil
}
