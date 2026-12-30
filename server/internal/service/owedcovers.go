package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/art"
	"github.com/colespringer/waxbin/model"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

const (
	// owedWindow is how long what an approval owes is asked for.
	owedWindow = 7 * 24 * time.Hour
	// owedBusyRetry is when a track somebody else is changing is taken up
	// again.
	owedBusyRetry = 5 * time.Second
)

// oweCovers is what an approval of r owes its tracks' fronts, of those a
// cover of it may still replace: a row for each that some source could better.
func (l *Ingest) oweCovers(ctx context.Context, entry *wdb.ReviewEntry, r releaseAsk, wants []approvalWant, snap reviewSnapshot) []wdb.OwedLookup {
	if len(wants) == 0 {
		return nil
	}
	var owed []wdb.OwedLookup
	sources, now := l.coverSources(r), l.candidateCovers.now().UnixNano()
	for _, w := range wants {
		pid := string(w.it.PID)
		// One that cannot be read is looked at again before anybody is asked, and
		// one on an album covered by hand gets that cover (coverIntoFile).
		if s, err := l.coverStands(ctx, r, w.it, snap.Covers[pid], true); err == nil && !(s.kept && s.approvals) && !slices.ContainsFunc(sources, s.wants) {
			continue
		}
		owed = append(owed, wdb.OwedLookup{
			ItemPID: pid, What: wdb.OwedCover, EntryID: entry.ID, ReleaseMBID: r.mbid, AlbumMBID: w.it.AlbumMBID,
			NextAtNS: now, CreatedAtNS: now,
		})
	}
	return owed
}

// owedTrack is a track its approval owes a cover, as it stands. over says the
// approval owes it no more: it was taken back, another release is on the track's
// album, somebody chose its cover, or it is gone, it nil.
type owedTrack struct {
	approvalWant
	row  wdb.OwedLookup
	over bool
}

// owedEntry is an approval with what it owes some of its tracks.
type owedEntry struct {
	entry   wdb.ReviewEntry
	payload reviewPayload
	snap    reviewSnapshot
	release releaseAsk
	tracks  []owedTrack
}

// readOwed reads an entry and those of rows it still owes.
func (l *Ingest) readOwed(ctx context.Context, id string, rows []wdb.OwedLookup) (*owedEntry, error) {
	o := &owedEntry{}
	now, err := l.db.OwedLookupsOf(ctx, wdb.OwedCover, id)
	if err != nil {
		return nil, err
	}
	for _, row := range now {
		if slices.ContainsFunc(rows, func(r wdb.OwedLookup) bool { return r.ItemPID == row.ItemPID && r.ReleaseMBID == row.ReleaseMBID }) {
			o.tracks = append(o.tracks, owedTrack{row: row})
		}
	}
	if o.entry, err = l.db.ReviewEntryByID(ctx, id); err != nil && !errors.Is(err, wdb.ErrNotFound) {
		return nil, err
	}
	if e := o.entry; e.Status == reviewApplied || e.Status == reviewAutoApplied {
		// One that does not read owes nothing.
		err := errors.Join(json.Unmarshal([]byte(e.Payload), &o.payload), json.Unmarshal([]byte(e.Snapshot), &o.snap))
		if i := slices.IndexFunc(o.payload.Candidates, func(c reviewCandidateDoc) bool { return c.MBID == e.AppliedMBID }); err == nil && i >= 0 {
			o.release = askOf(&o.payload.Candidates[i])
		}
	}
	for i := range o.tracks {
		t := &o.tracks[i]
		it, err := l.lib.Get(ctx, model.PID(t.row.ItemPID))
		if KindOf(classify(err)) == KindNotFound || err == nil && len(it.Path) == 0 {
			t.over = true
			continue
		}
		if err != nil {
			return nil, err
		}
		t.it = it
		if t.coverStanding, err = l.coverStands(ctx, o.release, it, o.snap.Covers[t.row.ItemPID], true); err != nil {
			return nil, err
		}
		t.over = t.kept || t.row.ReleaseMBID != o.release.mbid || it.AlbumMBID != t.row.AlbumMBID && it.AlbumMBID != t.row.ReleaseMBID
	}
	return o, nil
}

// lateCover is what a release's sources came to: the best cover, and of whom,
// or none, and the source whose answer is missing that would be better.
type lateCover struct {
	front  *fetchedFront
	of     coverAsker
	missed *coverAsker
	err    error
}

// payOwedCovers asks for the cover of the release approvals have owed the
// longest, once for every track due it, and answers whether one was due and
// what came of it is recorded.
func (l *Ingest) payOwedCovers(ctx context.Context, now time.Time) bool {
	w := &l.coverWork
	w.owedAt = time.Time{}
	rows, err := l.db.OwedLookups(ctx, wdb.OwedCover)
	if err == nil && len(rows) == 0 {
		return false
	}
	var ids []string
	due := map[string][]wdb.OwedLookup{}
	if err == nil {
		if at := time.Unix(0, rows[0].NextAtNS); at.After(now) {
			w.owedAt = at
			return false
		}
		for _, row := range rows {
			if row.ReleaseMBID != rows[0].ReleaseMBID || row.NextAtNS > now.UnixNano() {
				continue
			}
			if due[row.EntryID] == nil {
				ids = append(ids, row.EntryID)
			}
			due[row.EntryID] = append(due[row.EntryID], row)
		}
	}
	var release releaseAsk
	var waiting []coverStanding
	moved := true
	if err == nil {
		// Nobody is asked for what could not be given.
		ids = slices.DeleteFunc(ids, func(id string) bool {
			if l.untilFree(id) && !slices.ContainsFunc(due[id], func(row wdb.OwedLookup) bool { return !l.untilFree(row.ItemPID) }) {
				return false
			}
			for _, row := range due[id] {
				row.NextAtNS = now.Add(owedBusyRetry).UnixNano()
				moved = l.putOffCover(ctx, row) && moved
			}
			return true
		})
	}
	for _, id := range ids {
		var o *owedEntry
		if o, err = l.readOwed(ctx, id, due[id]); err != nil {
			break
		}
		for _, t := range o.tracks {
			if !t.over {
				release, waiting = o.release, append(waiting, t.coverStanding)
			}
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			l.log.Warn("reading the covers approvals owe", "err", err)
		}
		return false
	}
	got := l.askForCover(ctx, release, waiting)
	// Which can have taken minutes.
	now = l.candidateCovers.now()
	for _, id := range ids {
		if ctx.Err() != nil {
			return false
		}
		moved = l.payCovers(ctx, now, id, due[id], got) && moved
	}
	return moved
}

// askForCover asks who may have a cover of r better than some of waiting
// have, best first, until one has it. Past a source that did not answer, the
// rest are asked for a stand-in, unless each has a cover of the release or its
// group. One release's picture can fail where the archive answers for the next,
// as they lie on many hosts, so the archive is asked for the group's past a rest
// that this failure began.
func (l *Ingest) askForCover(ctx context.Context, r releaseAsk, waiting []coverStanding) lateCover {
	var got lateCover
	for _, src := range l.coverSources(r) {
		if !slices.ContainsFunc(waiting, func(s coverStanding) bool { return s.wants(src) && (got.missed == nil || s.rank > artRankGroup) }) {
			continue
		}
		askCtx := ctx
		if _, resting := errors.AsType[*providers.RestingError](got.err); got.missed != nil && got.missed.provider == src.provider && !resting {
			askCtx = providers.WithUrgency(ctx)
		}
		front, err := src.ask(askCtx)
		if ctx.Err() != nil {
			return got
		}
		if front != nil {
			// As the catalog keeps it, so the snapshot names what it stores.
			if raw, _, err := art.Bound(front.raw); err == nil {
				front.raw = raw
			}
			got.front, got.of = front, src
			return got
		}
		if err == nil {
			continue
		}
		if _, resting := errors.AsType[*providers.RestingError](err); !resting {
			l.log.Warn("asking for an approved release's cover", "release", r.mbid, "source", src.provider, "err", err)
		}
		if got.missed == nil {
			got.missed, got.err = &src, err
		}
	}
	return got
}

// payCovers gives an entry's tracks due it what the sources came to, under its
// claim. A track that still waits for a better cover holds what it has in the
// catalog alone. One that waits no more has it written into its file. moved is
// false where the rows could not be put off or ended.
func (l *Ingest) payCovers(ctx context.Context, now time.Time, id string, rows []wdb.OwedLookup, got lateCover) (moved bool) {
	moved = true
	later := func(rows []wdb.OwedLookup) {
		for _, row := range rows {
			row.NextAtNS = now.Add(owedBusyRetry).UnixNano()
			moved = l.putOffCover(ctx, row) && moved
		}
	}
	claim, release, ok := l.claimToPay(id)
	if !ok {
		later(rows)
		return moved
	}
	defer release()
	var pids []string
	for _, row := range rows {
		pids = append(pids, row.ItemPID)
	}
	var o *owedEntry
	letGo, err := l.holdTracks(ctx, id, pids, nil)
	if err == nil {
		defer letGo()
		o, err = l.readOwed(ctx, id, rows)
	}
	if isEntryBusy(err) {
		later(rows)
		return moved
	}
	if err != nil {
		l.log.Warn("reading what an approval owes", "entry", id, "err", err)
		for _, row := range rows {
			moved = l.missedCover(ctx, now, row, "", err) && moved
		}
		return moved
	}
	readers := l.decisionReadersOf(ctx, nil, &o.entry)
	var ended []wdb.OwedLookup
	var said []decisionWarning
	tell, none := false, false
	for i := range o.tracks {
		t := &o.tracks[i]
		if claim.wanted.Load() {
			// An undo waits, and leaves nothing owed.
			later(rows)
			break
		}
		if i > 0 {
			// Files were written meanwhile, which can take a while.
			if still, err := l.lookAgain(ctx, o, t); err != nil {
				moved = l.missedCover(ctx, now, t.row, "", err) && moved
				continue
			} else if !still {
				continue
			}
		}
		source, err := l.payCover(ctx, o, t, got)
		expired := now.UnixNano()-t.row.CreatedAtNS >= int64(owedWindow)
		if err == nil || expired {
			var w []decisionWarning
			w, err = l.coverIntoFile(ctx, o, t, readers)
			said = append(said, w...)
		}
		if err != nil && !expired {
			tell = tell || t.row.LastSource == "" && source != ""
			moved = l.missedCover(ctx, now, t.row, source, err) && moved
			continue
		}
		ended = append(ended, t.row)
		// An earlier approval's of another release is no cover of this one.
		if (t.bare || t.approvals && t.rank == artRankNone) && !t.over {
			said, none = append(said, everyones(t.name()+": no cover found for the release; it keeps the cover it had")), true
		}
	}
	if _, err := l.keepLater(ctx, &o.entry, said); err != nil {
		l.log.Warn("keeping what became of an approval's cover", "entry", id, "err", err)
		later(ended)
		return moved
	}
	if none {
		l.notifyNoCover(ctx, &o.entry, got.missed != nil)
	}
	for _, row := range ended {
		if err := l.db.DropOwedLookup(ctx, row.What, row.ItemPID, row.EntryID); err != nil {
			l.log.Warn("ending what an approval owes", "entry", id, "item", row.ItemPID, "err", err)
			moved = false
		}
	}
	if o.entry.ID != "" && (tell || len(ended) > 0) {
		l.tellReview(ctx, &o.entry)
	}
	return moved
}

// lookAgain reads how a track stands once more. still is false where somebody
// set, cleared or pinned its cover since, which ended the wait.
func (l *Ingest) lookAgain(ctx context.Context, o *owedEntry, t *owedTrack) (still bool, err error) {
	if still, err = l.db.OwesLookup(ctx, t.row); err != nil || !still || t.it == nil {
		return still, err
	}
	if t.coverStanding, err = l.coverStands(ctx, o.release, t.it, o.snap.Covers[t.row.ItemPID], true); err != nil {
		return false, err
	}
	t.over = t.over || t.kept
	return true, nil
}

// keepLater adds to a decided entry's warnings what came of a payment, and
// reports whether any was new.
func (l *Ingest) keepLater(ctx context.Context, e *wdb.ReviewEntry, said []decisionWarning) (more bool, err error) {
	if len(said) == 0 {
		return false, nil
	}
	var p reviewPayload
	if err := json.Unmarshal([]byte(e.Payload), &p); err != nil {
		return false, err
	}
	kept := addKept(slices.Clone(p.Warnings), said)
	if len(kept) == len(p.Warnings) {
		return false, nil
	}
	p.Warnings = kept
	raw := marshalJSON(p)
	ok, err := l.db.SwapDecidedPayload(ctx, e.ID, e.Payload, raw)
	if err == nil && !ok {
		err = errors.New("the entry was written anew meanwhile")
	}
	if err != nil {
		return false, err
	}
	e.Payload = raw
	return true, nil
}

// payCover puts what was found on a track that wants it, in the catalog alone,
// the snapshot first. It answers the source a better one is still awaited of,
// with why, nil for none.
func (l *Ingest) payCover(ctx context.Context, o *owedEntry, t *owedTrack, got lateCover) (source string, err error) {
	if t.over {
		return "", nil
	}
	if got.front != nil && t.wants(got.of) {
		if err := l.noteCover(ctx, o, t, got.front); err != nil {
			return "", err
		}
		if err := l.stopHere("late cover"); err != nil {
			return "", err
		}
		if err := l.putApprovalFront(ctx, t.approvalWant, got.front); err != nil {
			return "", err
		}
		if t.coverStanding, err = l.coverStands(ctx, o.release, t.it, o.snap.Covers[t.row.ItemPID], true); err != nil {
			return "", err
		}
	}
	if got.missed != nil && t.wants(*got.missed) {
		return got.missed.provider, got.err
	}
	return "", nil
}

// noteCover keeps what a track's front was and records what it is about to be,
// for a revert, ahead of the write.
func (l *Ingest) noteCover(ctx context.Context, o *owedEntry, t *owedTrack, front *fetchedFront) error {
	if _, ok := l.keepApprovalFront(ctx, o.entry.ID, t.approvalWant, front, &o.snap); !ok {
		return errors.New("the cover it had could not be kept for a revert")
	}
	raw := marshalJSON(o.snap)
	ok, err := l.db.SwapDecidedSnapshot(ctx, o.entry.ID, o.entry.Snapshot, raw)
	if err == nil && !ok {
		err = errors.New("what the approval replaced was written anew meanwhile")
	}
	if err == nil {
		o.entry.Snapshot = raw
	}
	return err
}

// coverIntoFile writes the cover an approval gave a track into its file, which
// the catalog alone had until now, or the one a person set for its album since,
// which is the track's then. It answers what a file refused.
func (l *Ingest) coverIntoFile(ctx context.Context, o *owedEntry, t *owedTrack, readers decisionReaders) ([]decisionWarning, error) {
	if !t.approvals {
		return nil, nil
	}
	if t.kept || t.rank == artRankNone {
		cover, err := l.albumCoverByHand(ctx, t.it)
		if err == nil && cover != nil {
			t.over = true
			if err = l.noteCover(ctx, o, t, cover); err == nil {
				err = l.giveAlbumCover(ctx, t.it, cover, l.unitWritable(ctx, itemPIDs(o.snap.tracks())))
			}
		}
		if wbe, ok := errors.AsType[*waxbin.WriteBackError](err); ok {
			return l.coverWarnings(ctx, readers, t.name(), wbe), nil
		}
		if cover != nil || err != nil {
			return nil, err
		}
	}
	// A stop can have come between the picture and its record.
	if err := l.db.RecordApprovalArt(ctx, t.row.ItemPID, t.SourceHash); err != nil {
		return nil, err
	}
	if err := l.stopHere("late cover's file"); err != nil {
		return nil, err
	}
	err := l.frontIntoFile(ctx, t.approvalWant, itemPIDs(o.snap.tracks()))
	if wbe, ok := errors.AsType[*waxbin.WriteBackError](err); ok {
		return l.coverWarnings(ctx, readers, t.name(), wbe), nil
	}
	return nil, err
}

// frontIntoFile writes a track's front into its file where that is owed it and
// a library of unit takes writes.
func (l *Ingest) frontIntoFile(ctx context.Context, w approvalWant, unit []model.PID) error {
	drift, err := l.itemWriteDrift(ctx, w.it)
	if err != nil || !slices.Contains(drift.owed, model.OwedArt) || !l.unitWritable(ctx, unit) {
		return err
	}
	return l.payOwedArt(ctx, w.it, w.Attribution)
}

// missedCover puts a row off past a try that failed: source did not answer, or
// the server itself failed. A source left alone was not asked, and is due as
// its rest ends. It reports whether that is recorded.
func (l *Ingest) missedCover(ctx context.Context, now time.Time, row wdb.OwedLookup, source string, err error) bool {
	row.LastSource, row.LastError = source, err.Error()
	if resting, ok := errors.AsType[*providers.RestingError](err); ok {
		row.NextAtNS = resting.Until.UnixNano()
	} else {
		row.NextAtNS = now.Add(queueRetryDelayCapped(row.Attempts, outageBackoffCap)).UnixNano()
		row.Attempts++
	}
	return l.putOffCover(ctx, row)
}

func (l *Ingest) putOffCover(ctx context.Context, row wdb.OwedLookup) bool {
	err := l.db.PutOffOwedLookup(ctx, row)
	if err != nil && ctx.Err() == nil {
		l.log.Warn("putting off a cover an approval owes", "entry", row.EntryID, "item", row.ItemPID, "err", err)
	}
	return err == nil
}

// notifyNoCover tells whoever approved an entry that no cover came of it, or
// its uploader where it applied itself, else the administrators, in one row
// for all such entries. silent says some source never answered.
func (l *Ingest) notifyNoCover(ctx context.Context, e *wdb.ReviewEntry, silent bool) {
	to := []string{e.DecidedBy}
	if e.DecidedBy == "" {
		to = []string{e.UploadedBy}
	}
	if to[0] == "" {
		to = l.reviewRecipients(ctx, "")
	}
	why := ": no source has a cover for the release."
	if silent {
		why = ": no cover came for the release in seven days."
	}
	l.Integrations.EmitNotificationFor(ctx, "cover-not-found", "No cover found",
		entryWhat(e.BestArtist, e.BestTitle, e.TrackCount)+why, e.ID, to, NotifyKey("cover-not-found"))
}

// forgetApprovalFront makes a track's front no approval's: a person set,
// cleared or pinned it, so no later approval may replace it, and none owes it
// a cover any more. One pinned as the approval left it, in the catalog alone,
// goes into the file.
func (c *core) forgetApprovalFront(ctx context.Context, pid model.PID) {
	l := c.Ingest
	entry, err := l.db.ForgetOwedLookup(ctx, wdb.OwedCover, string(pid))
	if err == nil && entry != "" {
		var it *model.ItemView
		if it, err = l.lib.Get(ctx, pid); err == nil {
			var s coverStanding
			s, err = l.coverStands(ctx, releaseAsk{}, it, reviewCoverDoc{}, true)
			if err == nil && s.approvals && !s.kept {
				err = l.frontIntoFile(ctx, approvalWant{it, s}, []model.PID{pid})
			}
		}
		if e, err := l.db.ReviewEntryByID(ctx, entry); err == nil {
			l.tellReview(ctx, &e)
		}
	}
	if err = errors.Join(err, l.db.ForgetApprovalArt(ctx, string(pid))); err != nil {
		l.log.Warn("forgetting an approval's cover", "item", pid, "err", err)
	}
}
