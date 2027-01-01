package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// reviewStatusDecided is a query-only pseudo-status: it is never stored, but a
// listing filtered by it returns every entry that is not pending.
const reviewStatusDecided = "decided"

// ReviewEntry is one review queue row. Payload and Snapshot are JSON
// documents owned by the service layer: the unit's tracks and scored
// candidates, and the pre-apply field values a revert restores.
type ReviewEntry struct {
	ID          string
	Kind        string
	Status      string
	MediaType   string
	Origin      string
	LibraryPID  string
	UploadedBy  string
	Title       string
	Artist      string
	TrackCount  int
	Identifying bool
	// IdentifyFailure is why the last identification ended with no
	// answer: empty for none, IdentifyExhausted when every attempt
	// failed. A write setting Identifying clears it.
	IdentifyFailure string
	BestMBID        string
	BestTitle       string
	BestArtist      string
	BestYear        int
	BestSimilarity  float64
	AppliedMBID     string
	Auto            bool
	// AcceptedBest marks an auto apply the submission asked for, which
	// the calibration counters leave out.
	AcceptedBest bool
	// Undone marks an entry a decision of which was taken back, and
	// AutoUndone one the matcher had applied at its own threshold,
	// whatever the entry reads now. A reopened skip is neither.
	Undone      bool
	AutoUndone  bool
	Payload     string
	Snapshot    string
	CreatedAtNS int64
	DecidedAtNS int64
	DecidedBy   string
	// ArtRef names the unit's picture, a reference the service layer
	// owns: empty for none. Only the insert, UpdateReviewEntryArt and
	// SwapReviewEntryArt write it.
	ArtRef string
}

const reviewCols = `id, kind, status, media_type, origin, library_pid, uploaded_by,
	title, artist, track_count, identifying, identify_failure, best_mbid, best_title, best_artist,
	best_year, best_similarity, applied_mbid, auto, accepted_best, undone, auto_undone, payload, snapshot,
	created_at_ns, decided_at_ns, decided_by, art_ref`

func scanReview(row interface{ Scan(...any) error }) (ReviewEntry, error) {
	var e ReviewEntry
	err := row.Scan(&e.ID, &e.Kind, &e.Status, &e.MediaType, &e.Origin, &e.LibraryPID,
		&e.UploadedBy, &e.Title, &e.Artist, &e.TrackCount, &e.Identifying, &e.IdentifyFailure, &e.BestMBID,
		&e.BestTitle, &e.BestArtist, &e.BestYear, &e.BestSimilarity, &e.AppliedMBID,
		&e.Auto, &e.AcceptedBest, &e.Undone, &e.AutoUndone, &e.Payload, &e.Snapshot, &e.CreatedAtNS, &e.DecidedAtNS, &e.DecidedBy, &e.ArtRef)
	return e, err
}

// InsertReviewEntry stores a new entry.
func (d *DB) InsertReviewEntry(ctx context.Context, e ReviewEntry) error {
	return insertReviewEntry(ctx, d.w, e)
}

// execer is what a statement runs on: the writer or a transaction of it.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// identifyFailureOf is the failure e's row is written with: none while it
// is identifying, which is a new search under way.
func identifyFailureOf(e ReviewEntry) string {
	if e.Identifying {
		return ""
	}
	return e.IdentifyFailure
}

func insertReviewEntry(ctx context.Context, x execer, e ReviewEntry) error {
	_, err := x.ExecContext(ctx, `
		INSERT INTO review_entries (`+reviewCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.Kind, e.Status, e.MediaType, e.Origin, e.LibraryPID, e.UploadedBy,
		e.Title, e.Artist, e.TrackCount, e.Identifying, identifyFailureOf(e), e.BestMBID, e.BestTitle,
		e.BestArtist, e.BestYear, e.BestSimilarity, e.AppliedMBID, e.Auto, e.AcceptedBest, e.Undone, e.AutoUndone, e.Payload,
		e.Snapshot, e.CreatedAtNS, e.DecidedAtNS, e.DecidedBy, e.ArtRef)
	if err != nil {
		return fmt.Errorf("db: inserting review entry: %w", err)
	}
	return nil
}

// UnlinkableUploadError is an upload a new entry could not take: already
// in an entry, or no longer staged (deleted, discarded, imported).
type UnlinkableUploadError struct{ UploadID string }

func (e *UnlinkableUploadError) Error() string {
	return "db: linking upload " + e.UploadID + " to review entry: not a staged, unlinked upload"
}

// InsertReviewEntryLinked stores a new entry, queues it to identify when
// it is identifying, and links the given staged, unlinked uploads to it,
// in one transaction: a link that claims no row (an upload already in an
// entry, or no longer staged) stores none of it.
func (d *DB) InsertReviewEntryLinked(ctx context.Context, e ReviewEntry, uploadIDs []string) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: inserting review entry: %w", err)
	}
	defer tx.Rollback()
	if err := insertReviewEntry(ctx, tx, e); err != nil {
		return err
	}
	if e.Identifying {
		if err := enqueueMatch(ctx, tx, e.ID, matchPriorityOf(e.Origin)); err != nil {
			return err
		}
	}
	for _, id := range uploadIDs {
		linked, err := linkUploadReviewEntry(ctx, tx, id, e.ID)
		if err != nil {
			return err
		}
		if !linked {
			return &UnlinkableUploadError{UploadID: id}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: inserting review entry: %w", err)
	}
	return nil
}

// ReviewEntryByID fetches one entry.
func (d *DB) ReviewEntryByID(ctx context.Context, id string) (ReviewEntry, error) {
	e, err := scanReview(d.r.QueryRowContext(ctx,
		`SELECT `+reviewCols+` FROM review_entries WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return ReviewEntry{}, ErrNotFound
	}
	if err != nil {
		return ReviewEntry{}, fmt.Errorf("db: reading review entry: %w", err)
	}
	return e, nil
}

// UpdateIdentifyResult writes one identify run's result, compare-and-set
// on the payload it was handed: the row is editable while the engine
// works, and a full-row write would revert a decision taken meanwhile.
// A result clears the failure of an earlier identification. ok is false
// when the row moved; nothing was written.
func (d *DB) UpdateIdentifyResult(ctx context.Context, e ReviewEntry, wasPayload string) (bool, error) {
	res, err := d.w.ExecContext(ctx, `
		UPDATE review_entries SET identifying = ?, identify_failure = '', best_mbid = ?, best_title = ?,
			best_artist = ?, best_year = ?, best_similarity = ?, payload = ?
		WHERE id = ? AND status = ? AND payload = ?`,
		e.Identifying, e.BestMBID, e.BestTitle, e.BestArtist, e.BestYear,
		e.BestSimilarity, e.Payload, e.ID, e.Status, wasPayload)
	if err != nil {
		return false, fmt.Errorf("db: writing identify result: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SwapReviewPayload sets a pending entry's payload to now where it still
// is was, touching nothing else. ok is false when it was not.
func (d *DB) SwapReviewPayload(ctx context.Context, id, was, now string) (bool, error) {
	res, err := d.w.ExecContext(ctx, `UPDATE review_entries SET payload = ?
		WHERE id = ? AND status = 'pending' AND payload = ?`, now, id, was)
	if err != nil {
		return false, fmt.Errorf("db: writing a review entry's payload: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// SetPendingSnapshot records on a pending entry the before-state an
// apply in progress is about to replace, touching nothing else; an entry
// decided meanwhile answers ErrNotFound.
func (d *DB) SetPendingSnapshot(ctx context.Context, id, snapshot string) error {
	res, err := d.w.ExecContext(ctx, `UPDATE review_entries SET snapshot = ? WHERE id = ? AND status = 'pending'`,
		snapshot, id)
	if err != nil {
		return fmt.Errorf("db: recording an apply's before-state: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SwapDecidedSnapshot sets the snapshot of an entry an approval decided to
// now where it still is was, touching nothing else. ok is false when it was
// not: another entry's import rewrote it, or the decision was taken back.
func (d *DB) SwapDecidedSnapshot(ctx context.Context, id, was, now string) (bool, error) {
	res, err := d.w.ExecContext(ctx, `UPDATE review_entries SET snapshot = ?
		WHERE id = ? AND status IN ('applied', 'auto-applied') AND snapshot = ?`, now, id, was)
	if err != nil {
		return false, fmt.Errorf("db: writing a decided entry's before-state: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// RewriteRevertSnapshots rewrites, in one transaction, the snapshots a
// revert would restore that hold any of needles as text: those of the
// applied, auto-applied, as-is and unofficial entries but except. rewrite
// answers an entry's snapshot as it is to stand, and false to leave it.
// It answers the uploader of each entry it rewrote, by entry.
func (d *DB) RewriteRevertSnapshots(ctx context.Context, except string, needles []string, rewrite func(snapshot string) (string, bool)) (map[string]string, error) {
	if len(needles) == 0 {
		return nil, nil
	}
	fail := func(err error) (map[string]string, error) {
		return nil, fmt.Errorf("db: rewriting review snapshots: %w", err)
	}
	holds := make([]string, len(needles))
	args := []any{except}
	for i, n := range needles {
		holds[i] = "instr(snapshot, ?) > 0"
		args = append(args, n)
	}
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id, uploaded_by, snapshot FROM review_entries
		WHERE status IN ('applied', 'auto-applied', 'as-is', 'unofficial') AND id != ?
			AND (`+strings.Join(holds, " OR ")+`)`, args...)
	if err != nil {
		return fail(err)
	}
	type rewritten struct{ id, snapshot string }
	var changed []rewritten
	uploaders := map[string]string{}
	for rows.Next() {
		var id, uploader, snapshot string
		if err := rows.Scan(&id, &uploader, &snapshot); err != nil {
			rows.Close()
			return fail(err)
		}
		if now, ok := rewrite(snapshot); ok {
			changed = append(changed, rewritten{id, now})
			uploaders[id] = uploader
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fail(err)
	}
	for _, c := range changed {
		if _, err := tx.ExecContext(ctx, `UPDATE review_entries SET snapshot = ? WHERE id = ?`, c.snapshot, c.id); err != nil {
			return fail(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return uploaders, nil
}

// ApprovalSnapshots answers the snapshots of the approvals that stand but
// except, newest decision first, that name pid: of those that applied the
// release, or of all where it is empty, which reads every one.
func (d *DB) ApprovalSnapshots(ctx context.Context, except, release, pid string) ([]string, error) {
	rows, err := d.r.QueryContext(ctx, `SELECT snapshot FROM review_entries
		WHERE status IN ('applied', 'auto-applied') AND id != ? AND (? = '' OR applied_mbid = ?)
			AND instr(snapshot, ?) > 0
		ORDER BY decided_at_ns DESC, id DESC`, except, release, release, pid)
	if err != nil {
		return nil, fmt.Errorf("db: listing approvals of an entity: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, fmt.Errorf("db: scanning approvals of an entity: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ApprovedTo reports whether an approval of release but except stands over pid
// with no later decision over it.
func (d *DB) ApprovedTo(ctx context.Context, except, release, pid string) (bool, error) {
	pids, err := json.Marshal([]string{pid})
	if err != nil {
		return false, fmt.Errorf("db: looking for an approval of an item: %w", err)
	}
	var ns int64
	err = d.r.QueryRowContext(ctx, approvedTo, except, release, string(pids)).Scan(&ns)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("db: looking for an approval of an item: %w", err)
	}
	later, err := d.LaterDecision(ctx, except, ns, []string{pid})
	return !later, err
}

const approvedTo = `SELECT e.decided_at_ns FROM review_entries AS e
	WHERE e.status IN ('applied', 'auto-applied') AND e.id != ? AND e.applied_mbid = ? AND ` + holdsAny + `
	ORDER BY e.decided_at_ns DESC LIMIT 1`

// StoredSnapshot is an entry's snapshot under its id.
type StoredSnapshot struct{ ID, Snapshot string }

// LaterDecision reports whether a decision made after ns, but except's, stands
// over any of items with a snapshot a revert restores. The plus keeps the
// planner on the time index: the older entries' snapshots are not read.
func (d *DB) LaterDecision(ctx context.Context, except string, ns int64, items []string) (bool, error) {
	pids, err := json.Marshal(items)
	if err != nil {
		return false, fmt.Errorf("db: looking for a later decision: %w", err)
	}
	var later bool
	err = d.r.QueryRowContext(ctx, laterDecision, ns, except, string(pids)).Scan(&later)
	if err != nil {
		return false, fmt.Errorf("db: looking for a later decision: %w", err)
	}
	return later, nil
}

const laterDecision = `SELECT EXISTS (SELECT 1 FROM review_entries AS e
	WHERE e.decided_at_ns > ? AND e.id != ? AND +e.status IN ('applied', 'auto-applied', 'as-is', 'unofficial')
		AND ` + holdsAny + `)`

// holdsAny is for a snapshot that restores something of one of the items listed.
const holdsAny = `EXISTS (
			SELECT 1 FROM json_each(coalesce(nullif(e.snapshot, ''), '{}')) AS part, json_each(part.value) AS held
			WHERE part.key IN ('items', 'tags', 'artists') AND held.key IN (SELECT value FROM json_each(?)))`

// StoppedDecisions lists the pending entries but except that a decision
// stopped on part way, with the before-state it had recorded, newest first.
// The length is read off a row's header, which passes over all the others
// without reading what they store.
func (d *DB) StoppedDecisions(ctx context.Context, except string) ([]StoredSnapshot, error) {
	rows, err := d.r.QueryContext(ctx, `SELECT id, snapshot FROM review_entries
		WHERE status = 'pending' AND octet_length(snapshot) > 0 AND id != ?
		ORDER BY created_at_ns DESC, id DESC`, except)
	if err != nil {
		return nil, fmt.Errorf("db: listing stopped decisions: %w", err)
	}
	defer rows.Close()
	var out []StoredSnapshot
	for rows.Next() {
		var s StoredSnapshot
		if err := rows.Scan(&s.ID, &s.Snapshot); err != nil {
			return nil, fmt.Errorf("db: scanning stopped decisions: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// UpdateReviewEntry rewrites a stored entry (same id), all but its
// picture reference: a writer holding an earlier read, as the identify
// worker does, would put back a reference written since.
func (d *DB) UpdateReviewEntry(ctx context.Context, e ReviewEntry) error {
	return updateReviewEntry(ctx, d.w, e, false)
}

// ApplyReviewEntry is UpdateReviewEntry for an approval as it is decided,
// with what it still owes its tracks, in one transaction.
func (d *DB) ApplyReviewEntry(ctx context.Context, e ReviewEntry, owed []OwedLookup) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: applying review entry: %w", err)
	}
	defer tx.Rollback()
	if err := updateReviewEntry(ctx, tx, e, false); err != nil {
		return err
	}
	if err := dropOwedOf(ctx, tx, e.ID); err != nil {
		return err
	}
	for _, o := range owed {
		if err := oweLookup(ctx, tx, o); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: applying review entry: %w", err)
	}
	return nil
}

// UpdateReviewEntryArt is UpdateReviewEntry writing the picture
// reference too, in the one statement, for the writes that own it: an
// import's files landing and a discard.
func (d *DB) UpdateReviewEntryArt(ctx context.Context, e ReviewEntry) error {
	return updateReviewEntry(ctx, d.w, e, true)
}

// SwapReviewEntryArt sets an entry's picture reference to now where it
// still is was, touching nothing else. ok is false when it was not.
func (d *DB) SwapReviewEntryArt(ctx context.Context, id, was, now string) (bool, error) {
	res, err := d.w.ExecContext(ctx, `UPDATE review_entries SET art_ref = ? WHERE id = ? AND art_ref = ?`,
		now, id, was)
	if err != nil {
		return false, fmt.Errorf("db: setting a review entry's picture: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReviewEntriesWithArt lists, oldest first, the pending and skipped
// import entries whose picture reference is ref.
func (d *DB) ReviewEntriesWithArt(ctx context.Context, ref string) ([]string, error) {
	return d.reviewEntryIDs(ctx, "entries by picture", `SELECT id FROM review_entries
		WHERE status IN ('pending', 'skipped') AND kind = 'import' AND art_ref = ?
		ORDER BY created_at_ns, id`, ref)
}

// ReidentifyReviewEntry rewrites a stored entry and queues it to
// identify, in one transaction: an entry marked identifying always has a
// job, and a run completing meanwhile finds the job held for the new
// search (CompleteMatch).
func (d *DB) ReidentifyReviewEntry(ctx context.Context, e ReviewEntry) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: queuing review entry to identify: %w", err)
	}
	defer tx.Rollback()
	if err := enqueueMatch(ctx, tx, e.ID, MatchInteractive); err != nil {
		return err
	}
	if err := updateReviewEntry(ctx, tx, e, false); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: queuing review entry to identify: %w", err)
	}
	return nil
}

// ReturnReviewEntry takes a decided entry back to waiting as e says, queued to
// identify where it is identifying, in one transaction with those of its uploads
// whose files are in staging again: staged is where, by upload, and the entry's
// picture is theirs then. Such an upload never expires, its file being the only
// copy, and goes on naming the item the file was. The playlists that download was
// for wait on it again.
func (d *DB) ReturnReviewEntry(ctx context.Context, e ReviewEntry, staged map[string]string) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: taking a review entry back: %w", err)
	}
	defer tx.Rollback()
	for id, path := range staged {
		if _, err := tx.ExecContext(ctx, `
			UPDATE uploads SET state = 'staged', staging_path = ?, expires_at_ns = 0 WHERE id = ?`, path, id); err != nil {
			return fmt.Errorf("db: staging an upload again: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE playlist_source_map SET item_pid = '' WHERE upload_id = ?`, id); err != nil {
			return fmt.Errorf("db: staging an upload again: %w", err)
		}
	}
	if e.Identifying {
		if err := enqueueMatch(ctx, tx, e.ID, MatchInteractive); err != nil {
			return err
		}
	}
	if err := updateReviewEntry(ctx, tx, e, len(staged) > 0); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: taking a review entry back: %w", err)
	}
	return nil
}

// updateReviewEntry rewrites an entry's row, its picture reference only
// withArt.
func updateReviewEntry(ctx context.Context, x execer, e ReviewEntry, withArt bool) error {
	set := `kind = ?, status = ?, media_type = ?, origin = ?,
			library_pid = ?, uploaded_by = ?, title = ?, artist = ?, track_count = ?,
			identifying = ?, identify_failure = ?, best_mbid = ?, best_title = ?, best_artist = ?,
			best_year = ?, best_similarity = ?, applied_mbid = ?, auto = ?,
			accepted_best = ?, undone = ?, auto_undone = ?, payload = ?, snapshot = ?, decided_at_ns = ?, decided_by = ?`
	args := []any{e.Kind, e.Status, e.MediaType, e.Origin, e.LibraryPID, e.UploadedBy, e.Title,
		e.Artist, e.TrackCount, e.Identifying, identifyFailureOf(e), e.BestMBID, e.BestTitle, e.BestArtist,
		e.BestYear, e.BestSimilarity, e.AppliedMBID, e.Auto, e.AcceptedBest, e.Undone, e.AutoUndone, e.Payload, e.Snapshot,
		e.DecidedAtNS, e.DecidedBy}
	if withArt {
		set += `, art_ref = ?`
		args = append(args, e.ArtRef)
	}
	res, err := x.ExecContext(ctx, `UPDATE review_entries SET `+set+` WHERE id = ?`, append(args, e.ID)...)
	if err != nil {
		return fmt.Errorf("db: updating review entry: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListReviewEntries pages entries newest first, optionally filtered by
// status and, for non-admin callers, by uploader. The cursor is the
// previous page's last (created_at_ns, id).
func (d *DB) ListReviewEntries(ctx context.Context, status, uploader string, beforeNS int64, beforeID string, limit int) ([]ReviewEntry, error) {
	q := `SELECT ` + reviewCols + ` FROM review_entries WHERE 1=1`
	args := []any{}
	switch {
	case status == reviewStatusDecided:
		// "decided" spans every terminal status; filtering server-side keeps
		// keyset pagination honest (a page of all-pending heads would
		// otherwise return empty after a client-side pending drop).
		q += ` AND status != 'pending'`
	case status != "":
		q += ` AND status = ?`
		args = append(args, status)
	}
	if uploader != "" {
		q += ` AND uploaded_by = ?`
		args = append(args, uploader)
	}
	if beforeID != "" {
		q += ` AND (created_at_ns < ? OR (created_at_ns = ? AND id < ?))`
		args = append(args, beforeNS, beforeNS, beforeID)
	}
	q += ` ORDER BY created_at_ns DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.r.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("db: listing review entries: %w", err)
	}
	defer rows.Close()
	var out []ReviewEntry
	for rows.Next() {
		e, err := scanReview(rows)
		if err != nil {
			return nil, fmt.Errorf("db: scanning review entry: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// PendingCandidates is a pending entry and the candidates its payload
// offers, as the candidate cover store reads them.
type PendingCandidates struct {
	ID          string
	UploadedBy  string
	Identifying bool
	CreatedAtNS int64
	Candidates  []CandidateRef
}

// CandidateRef is one candidate's release id, release group id, and the
// Cover Art Archive's word on a front, nil when it said none.
type CandidateRef struct {
	MBID             string
	ReleaseGroupMBID string
	Front            *bool
}

// ListPendingCandidates pages pending entries newest first with the ids
// each one's candidates name, read out of the payloads. The cursor is the
// previous page's last (created_at_ns, id), and an empty beforeID starts
// at the newest. A payload that does not parse names nothing.
func (d *DB) ListPendingCandidates(ctx context.Context, beforeNS int64, beforeID string, limit int) ([]PendingCandidates, error) {
	page := `SELECT id, uploaded_by, identifying, created_at_ns, payload FROM review_entries WHERE status = 'pending'`
	args := []any{}
	if beforeID != "" {
		page += ` AND (created_at_ns < ? OR (created_at_ns = ? AND id < ?))`
		args = append(args, beforeNS, beforeNS, beforeID)
	}
	page += ` ORDER BY created_at_ns DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.r.QueryContext(ctx, `WITH page AS (`+page+`)
		SELECT p.id, p.uploaded_by, p.identifying, p.created_at_ns,
			json_extract(c.value, '$.mbid'), json_extract(c.value, '$.releaseGroupMbid'), json_extract(c.value, '$.front')
		FROM page p
		LEFT JOIN json_each(CASE WHEN json_valid(p.payload) THEN p.payload ELSE '{}' END, '$.candidates') c
		ORDER BY p.created_at_ns DESC, p.id DESC, c.key`, args...)
	if err != nil {
		return nil, fmt.Errorf("db: listing pending candidates: %w", err)
	}
	defer rows.Close()
	var out []PendingCandidates
	for rows.Next() {
		var e PendingCandidates
		var mbid, group sql.NullString
		var front sql.NullInt64
		if err := rows.Scan(&e.ID, &e.UploadedBy, &e.Identifying, &e.CreatedAtNS, &mbid, &group, &front); err != nil {
			return nil, fmt.Errorf("db: scanning pending candidates: %w", err)
		}
		if n := len(out); n == 0 || out[n-1].ID != e.ID {
			out = append(out, e)
		}
		if mbid.Valid || group.Valid {
			ref := CandidateRef{MBID: mbid.String, ReleaseGroupMBID: group.String}
			if front.Valid {
				ref.Front = new(front.Int64 != 0)
			}
			last := &out[len(out)-1]
			last.Candidates = append(last.Candidates, ref)
		}
	}
	return out, rows.Err()
}

// ReviewEntriesWaitingForCatalog lists the pending entries whose declined
// import or auto-apply waits its turn.
func (d *DB) ReviewEntriesWaitingForCatalog(ctx context.Context) ([]string, error) {
	return d.reviewEntryIDs(ctx, "entries waiting for the catalog", `SELECT id FROM review_entries
		WHERE status = 'pending' AND json_extract(payload, '$.waitingForCatalog') = 1`)
}

// ReviewEntriesDeclinedInFlight lists the pending entries opened before
// beforeNS whose declined import neither stalled nor waits: what a stop
// left between opening the entry and its import. It leaves out an entry a
// tool task will take up: one linked to a download the task fetched and
// has not recorded the entry of, while the task will be leased again
// (leasableTask at maxAttempts).
func (d *DB) ReviewEntriesDeclinedInFlight(ctx context.Context, beforeNS int64, maxAttempts int) ([]string, error) {
	return d.reviewEntryIDs(ctx, "declined entries in flight", `SELECT r.id FROM review_entries r
		WHERE r.status = 'pending' AND r.identifying = 0 AND r.created_at_ns < ? AND json_valid(r.payload)
			AND COALESCE(json_extract(r.payload, '$.identifyDeclined'), 0) = 1
			AND COALESCE(json_extract(r.payload, '$.importStalled'), 0) = 0
			AND COALESCE(json_extract(r.payload, '$.waitingForCatalog'), 0) = 0
			AND COALESCE(json_extract(r.payload, '$.waitingApply'), '') = ''
			AND NOT EXISTS (
				SELECT 1 FROM uploads u
				JOIN tool_tasks t ON `+leasableTask("t")+` AND json_valid(t.params)
				JOIN json_each(t.params, '$.fetched') f
					ON json_extract(f.value, '$.upload') = u.id
					AND COALESCE(json_extract(f.value, '$.dropped'), 0) = 0
				WHERE u.review_entry_id = r.id
					AND NOT EXISTS (SELECT 1 FROM json_each(t.params, '$.entries') e WHERE e.value = r.id))`,
		beforeNS, maxAttempts)
}

// ReviewEntriesMidImport lists the pending import entries with a file an import
// was about to move and no word of what became of it.
func (d *DB) ReviewEntriesMidImport(ctx context.Context) ([]string, error) {
	return d.reviewEntryIDs(ctx, "entries an import stopped on", `SELECT id FROM review_entries
		WHERE status = 'pending' AND kind = 'import' AND json_valid(payload) AND EXISTS (
			SELECT 1 FROM json_each(payload, '$.tracks') t
			WHERE COALESCE(json_extract(t.value, '$.essence'), '') != '' AND COALESCE(json_extract(t.value, '$.imported'), 0) = 0)`)
}

// ReviewEntriesMidUndo lists, newest decision first, the decided entries an undo
// began to take back and a stop cut off, those it was refused left out.
func (d *DB) ReviewEntriesMidUndo(ctx context.Context) ([]string, error) {
	return d.reviewEntryIDs(ctx, "entries an undo stopped on", `SELECT id FROM review_entries
		WHERE status IN ('applied', 'auto-applied', 'as-is', 'unofficial')
			AND instr(snapshot, '"undoing":true') > 0 AND instr(snapshot, '"refused":true') = 0
		ORDER BY decided_at_ns DESC, id DESC`)
}

// OtherEntryNamesFile reports whether an entry but id names a file of the library
// as one it brought in.
func (d *DB) OtherEntryNamesFile(ctx context.Context, id, filePID string) (bool, error) {
	var named bool
	err := d.r.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM review_entries WHERE id != ? AND instr(payload, ?) > 0)`, id, filePID).Scan(&named)
	if err != nil {
		return false, fmt.Errorf("db: looking for the entry of a file: %w", err)
	}
	return named, nil
}

// OtherEntryHasItem reports whether a decision that stands, but of id, has an item as
// its own: one its files made or brought back, where those that joined one do not.
func (d *DB) OtherEntryHasItem(ctx context.Context, id, pid string) (bool, error) {
	var has bool
	err := d.r.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM review_entries r
		WHERE r.id != ? AND r.kind = 'import' AND r.status IN ('applied', 'auto-applied', 'as-is', 'unofficial')
			AND instr(r.payload, ?) > 0 AND json_valid(r.payload) AND EXISTS (
				SELECT 1 FROM json_each(r.payload, '$.tracks') t
				WHERE json_extract(t.value, '$.pid') = ? AND COALESCE(json_extract(t.value, '$.joined'), 0) = 0
					AND COALESCE(json_extract(t.value, '$.held'), 0) = 0))`, id, pid, pid).Scan(&has)
	if err != nil {
		return false, fmt.Errorf("db: looking for the entry of an item: %w", err)
	}
	return has, nil
}

func (d *DB) reviewEntryIDs(ctx context.Context, what, query string, args ...any) ([]string, error) {
	rows, err := d.r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("db: listing %s: %w", what, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("db: scanning %s: %w", what, err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ReviewStats aggregates entry counts by status plus the auto-apply
// calibration counters. Reverted and RevertedAutoApplied count the entries
// with a decision taken back, whatever they read now.
type ReviewStats struct {
	Pending             int
	Identifying         int
	Applied             int
	AutoApplied         int
	AsIs                int
	Unofficial          int
	Skipped             int
	Reverted            int
	RevertedAutoApplied int
	// Decided is every status but pending: the size of the "decided"
	// listing.
	Decided int
}

// ReviewStatsNow computes the current statistics over the entries
// uploader's uploads produced, or over every entry when uploader is
// empty: the scope ListReviewEntries takes.
func (d *DB) ReviewStatsNow(ctx context.Context, uploader string) (ReviewStats, error) {
	var s ReviewStats
	q := `
		SELECT
			COUNT(*) FILTER (WHERE status = 'pending'),
			COUNT(*) FILTER (WHERE status = 'pending' AND identifying = 1),
			COUNT(*) FILTER (WHERE status = 'applied'),
			COUNT(*) FILTER (WHERE status = 'auto-applied' AND accepted_best = 0),
			COUNT(*) FILTER (WHERE status = 'as-is'),
			COUNT(*) FILTER (WHERE status = 'unofficial'),
			COUNT(*) FILTER (WHERE status = 'skipped'),
			COUNT(*) FILTER (WHERE undone = 1),
			COUNT(*) FILTER (WHERE auto_undone = 1),
			COUNT(*) FILTER (WHERE status != 'pending')
		FROM review_entries`
	var args []any
	if uploader != "" {
		q += ` WHERE uploaded_by = ?`
		args = append(args, uploader)
	}
	err := d.r.QueryRowContext(ctx, q, args...).Scan(
		&s.Pending, &s.Identifying, &s.Applied, &s.AutoApplied, &s.AsIs,
		&s.Unofficial, &s.Skipped, &s.Reverted, &s.RevertedAutoApplied, &s.Decided)
	if err != nil {
		return ReviewStats{}, fmt.Errorf("db: review stats: %w", err)
	}
	return s, nil
}

// PendingReviewUnit names one entry still awaiting a decision, by the
// three columns that define the album unit it covers.
type PendingReviewUnit struct {
	LibraryPID string
	Title      string
	Artist     string
}

// PendingReviewUnits lists the units still awaiting a decision.
//
// The discovery sweeper's idempotence guard. An album unit is defined by
// its library, its album title, and its album artist, so an entry
// already waiting on those three is an entry for the same unit - which
// is what a re-read of the change log, or an album whose files straddle
// two passes, would otherwise open a second time.
//
// The values come back exactly as stored, and the caller folds case
// itself. SQLite's lower() is ASCII-only (it leaves "ÉTÉ" as "ÉtÉ")
// while Go's strings.ToLower is not, so folding here and comparing
// there would make every accented album miss its own entry and open a
// fresh one on every tick, forever. Columns only: the payload holds the
// exact file list, and parsing every pending entry's JSON on every tick
// to learn what three indexed columns answer is not worth the
// exactness.
func (d *DB) PendingReviewUnits(ctx context.Context) ([]PendingReviewUnit, error) {
	rows, err := d.r.QueryContext(ctx, `
		SELECT library_pid, title, artist FROM review_entries
		WHERE status = 'pending'`)
	if err != nil {
		return nil, fmt.Errorf("db: listing pending review units: %w", err)
	}
	defer rows.Close()
	var out []PendingReviewUnit
	for rows.Next() {
		var unit PendingReviewUnit
		if err := rows.Scan(&unit.LibraryPID, &unit.Title, &unit.Artist); err != nil {
			return nil, fmt.Errorf("db: listing pending review units: %w", err)
		}
		out = append(out, unit)
	}
	return out, rows.Err()
}

// An identify job's priority: the worker leases the smaller first.
const (
	// MatchInteractive is work a person is waiting on: an upload, a
	// download, a rematch, a typed search, a reopen.
	MatchInteractive = 0
	// MatchBackground is work no one waits on: a library scan.
	MatchBackground = 1
)

// matchPriorityOf is the priority a new entry's job takes from its
// origin: background for a scan, interactive for the rest.
func matchPriorityOf(origin string) int {
	switch origin {
	case "scan":
		return MatchBackground
	}
	return MatchInteractive
}

// enqueueMatch queues an entry for the identify worker at a priority.
// Re-queueing an already queued entry keeps its row and the smaller
// of its stored and new priority, so background work never demotes a
// job a person asked for.
func enqueueMatch(ctx context.Context, x execer, entryID string, priority int) error {
	// A queued entry has its backoff cleared: both callers are fresh
	// intent. The lease is left alone, so a running job is never stolen.
	_, err := x.ExecContext(ctx, `
		INSERT INTO match_queue (entry_id, priority) VALUES (?, ?)
		ON CONFLICT (entry_id) DO UPDATE SET
			priority = MIN(match_queue.priority, excluded.priority),
			attempts = 0, next_at_ns = 0, last_error = ''`, entryID, priority)
	if err != nil {
		return fmt.Errorf("db: queuing match: %w", err)
	}
	return nil
}

// MatchQueueRow is one queued identify job. Attempts counts the leases
// it was charged, the current one included.
type MatchQueueRow struct {
	ID       int64
	EntryID  string
	Attempts int
}

// LeaseMatch claims the lease-free identify job with the smallest
// priority, lowest at most, the oldest of those, and charges it the attempt, answering
// the charged count: an attempt that never reports back (a panic, a
// killed process) has been counted. ErrNotFound when the queue is idle.
func (d *DB) LeaseMatch(ctx context.Context, nowNS, leaseNS int64, maxAttempts, lowest int) (MatchQueueRow, error) {
	row := d.w.QueryRowContext(ctx, `
		UPDATE match_queue SET lease_until_ns = ? + ?, attempts = attempts + 1
		WHERE id = (
			SELECT id FROM match_queue
			WHERE lease_until_ns < ? AND next_at_ns <= ? AND attempts < ? AND priority <= ?
			ORDER BY priority, id LIMIT 1
		)
		RETURNING id, entry_id, attempts`,
		nowNS, leaseNS, nowNS, nowNS, maxAttempts, lowest)
	var r MatchQueueRow
	if err := row.Scan(&r.ID, &r.EntryID, &r.Attempts); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MatchQueueRow{}, ErrNotFound
		}
		return MatchQueueRow{}, fmt.Errorf("db: leasing match: %w", err)
	}
	return r, nil
}

// CompleteMatch removes a finished identify job, unless its entry is
// pending and identifying: a new search queued after the run wrote its
// result. That job is released to be leased again instead, as one
// change, so the entry never waits on a job that is gone.
func (d *DB) CompleteMatch(ctx context.Context, id int64) error {
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: completing match: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM match_queue WHERE id = ? AND NOT EXISTS (
			SELECT 1 FROM review_entries r
			WHERE r.id = match_queue.entry_id AND r.status = 'pending' AND r.identifying = 1)`, id); err != nil {
		return fmt.Errorf("db: completing match: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE match_queue SET lease_until_ns = 0 WHERE id = ?`, id); err != nil {
		return fmt.Errorf("db: completing match: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: completing match: %w", err)
	}
	return nil
}

// FailMatch releases a failed attempt's lease and, when the job still
// holds the charged attempts the lease answered, records the error and
// holds the row until retryAtNS. A job re-queued during the run (its
// attempts zeroed) is a new search the old run's failure does not hold
// back; held is false then. The lease is released rather than stamped
// with the retry deadline: lease_until_ns means "somebody holds this",
// next_at_ns means "not before", and conflating them made a re-queue
// unable to clear one without stealing the other.
func (d *DB) FailMatch(ctx context.Context, id int64, charged int, msg string, retryAtNS int64) (held bool, err error) {
	err = d.w.QueryRowContext(ctx, `
		UPDATE match_queue SET lease_until_ns = 0,
			next_at_ns = CASE WHEN attempts = ? THEN ? ELSE next_at_ns END,
			last_error = CASE WHEN attempts = ? THEN ? ELSE last_error END
		WHERE id = ?
		RETURNING attempts = ?`, charged, retryAtNS, charged, msg, id, charged).Scan(&held)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("db: failing match: %w", err)
	}
	return held, nil
}

// PutOffMatch is FailMatch for a run that is not to cost its attempt: the
// job goes back with one fewer than the charged count, held until
// retryAtNS.
func (d *DB) PutOffMatch(ctx context.Context, id int64, charged int, msg string, retryAtNS int64) error {
	_, err := d.w.ExecContext(ctx, `
		UPDATE match_queue SET lease_until_ns = 0,
			next_at_ns = CASE WHEN attempts = ? THEN ? ELSE next_at_ns END,
			last_error = CASE WHEN attempts = ? THEN ? ELSE last_error END,
			attempts = CASE WHEN attempts = ? THEN attempts - 1 ELSE attempts END
		WHERE id = ?`, charged, retryAtNS, charged, msg, charged, id)
	if err != nil {
		return fmt.Errorf("db: putting off match: %w", err)
	}
	return nil
}

// RenewMatchLease holds a leased job until untilNS.
func (d *DB) RenewMatchLease(ctx context.Context, id, untilNS int64) error {
	if _, err := d.w.ExecContext(ctx, `UPDATE match_queue SET lease_until_ns = ? WHERE id = ?`, untilNS, id); err != nil {
		return fmt.Errorf("db: renewing match lease: %w", err)
	}
	return nil
}

// ReleaseMatchLeases releases every identify job's lease. One process
// owns the queue, so a lease standing as its worker starts is a run a
// stop or a crash cut; its attempt stays charged.
func (d *DB) ReleaseMatchLeases(ctx context.Context) error {
	if _, err := d.w.ExecContext(ctx, `UPDATE match_queue SET lease_until_ns = 0 WHERE lease_until_ns != 0`); err != nil {
		return fmt.Errorf("db: releasing match leases: %w", err)
	}
	return nil
}

// RearmMatch puts a leased job straight back in the queue: same row,
// its attempts zeroed (the lease's charge with them), immediately
// re-leasable. One statement, because an absent job leaves the entry
// identifying with nothing to clear it.
func (d *DB) RearmMatch(ctx context.Context, id int64) error {
	_, err := d.w.ExecContext(ctx, `
		UPDATE match_queue SET attempts = 0, lease_until_ns = 0,
			next_at_ns = 0, last_error = ''
		WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("db: rearming match: %w", err)
	}
	return nil
}

// ExhaustedMatch is an entry whose identify job ran out of attempts.
type ExhaustedMatch struct {
	EntryID    string
	LastError  string
	UploadedBy string
	Origin     string
}

// IdentifyExhausted is the failure of an identification whose every
// attempt failed.
const IdentifyExhausted = "exhausted"

// ExhaustMatches removes the identify jobs out of attempts whose last
// lease has lapsed (one still running is left to end), and closes each
// of their entries still pending and identifying as IdentifyExhausted,
// in one transaction: an entry is never left identifying with no job. It
// answers the entries it closed.
func (d *DB) ExhaustMatches(ctx context.Context, nowNS int64, maxAttempts int) ([]ExhaustedMatch, error) {
	fail := func(err error) ([]ExhaustedMatch, error) {
		return nil, fmt.Errorf("db: dropping exhausted matches: %w", err)
	}
	tx, err := d.w.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `
		DELETE FROM match_queue WHERE attempts >= ? AND lease_until_ns < ?
		RETURNING entry_id, last_error`, maxAttempts, nowNS)
	if err != nil {
		return fail(err)
	}
	var dropped []ExhaustedMatch
	for rows.Next() {
		var m ExhaustedMatch
		if err := rows.Scan(&m.EntryID, &m.LastError); err != nil {
			rows.Close()
			return fail(err)
		}
		dropped = append(dropped, m)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fail(err)
	}
	var out []ExhaustedMatch
	for _, m := range dropped {
		err := tx.QueryRowContext(ctx, `
			UPDATE review_entries SET identifying = 0, identify_failure = ?
			WHERE id = ? AND status = 'pending' AND identifying = 1
			RETURNING uploaded_by, origin`, IdentifyExhausted, m.EntryID).Scan(&m.UploadedBy, &m.Origin)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fail(err)
		}
		out = append(out, m)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return out, nil
}

// MatchJob is where an entry's identify job stands: held by a run until
// LeaseUntilNS, held back by a failed attempt until NextAtNS.
type MatchJob struct {
	LeaseUntilNS int64
	NextAtNS     int64
}

// MatchJobs reads the identify jobs of the given entries, by entry; an
// entry with no job is absent.
func (d *DB) MatchJobs(ctx context.Context, entryIDs []string) (map[string]MatchJob, error) {
	out := map[string]MatchJob{}
	const chunkSize = 500
	for start := 0; start < len(entryIDs); start += chunkSize {
		chunk := entryIDs[start:min(start+chunkSize, len(entryIDs))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := d.r.QueryContext(ctx, `SELECT entry_id, lease_until_ns, next_at_ns FROM match_queue
			WHERE entry_id IN (?`+strings.Repeat(", ?", len(chunk)-1)+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("db: reading identify jobs: %w", err)
		}
		for rows.Next() {
			var id string
			var j MatchJob
			if err := rows.Scan(&id, &j.LeaseUntilNS, &j.NextAtNS); err != nil {
				rows.Close()
				return nil, fmt.Errorf("db: reading identify jobs: %w", err)
			}
			out[id] = j
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, fmt.Errorf("db: reading identify jobs: %w", err)
		}
	}
	return out, nil
}
