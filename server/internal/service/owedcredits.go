package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/meta"
	"github.com/colespringer/waxbin/model"
	waxlabel "github.com/colespringer/waxlabel"
	"github.com/colespringer/waxlabel/tag"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/genre"
	"github.com/colespringer/waxdeck/server/internal/providers"
)

const (
	// owedCreditsLookup bounds one lookup of a release's credits.
	owedCreditsLookup = time.Minute
	// lateChunk is how many tracks are written between two looks for an undo
	// that waits.
	lateChunk = 4
)

// lateCredits is what an item takes of its recording's: a genre, and names
// by role.
type lateCredits struct {
	genre string
	roles map[model.ContributorRole][]string
}

func (c lateCredits) empty() bool { return c.genre == "" && len(c.roles) == 0 }

// oweCredits is what an approval of cand owes its items' credits and genres:
// a lookup for each that reads one of the release's recordings and lacks any.
func (l *Ingest) oweCredits(ctx context.Context, entry *wdb.ReviewEntry, cand *reviewCandidateDoc, order []model.PID) []wdb.OwedLookup {
	if l.releaseCredits == nil || !isUUID(cand.MBID) {
		return nil
	}
	now := time.Now().UnixNano()
	var owed []wdb.OwedLookup
	for _, pid := range order {
		it, err := l.lib.Get(ctx, pid)
		if err != nil || !slices.ContainsFunc(cand.Pairings, func(p reviewPairingDoc) bool { return isUUID(p.RecordingMBID) && p.RecordingMBID == it.MBID }) {
			continue
		}
		if noGenre, roles, err := l.lacksCredits(ctx, it); err != nil || !noGenre && len(roles) == 0 {
			continue
		}
		owed = append(owed, wdb.OwedLookup{ItemPID: string(pid), What: wdb.OwedCredits, EntryID: entry.ID,
			ReleaseMBID: cand.MBID, AlbumMBID: it.AlbumMBID, CreatedAtNS: now})
	}
	return owed
}

// lacksCredits is whether an item has no genre and which roles it credits
// nobody in, but for those locked so.
func (l *Ingest) lacksCredits(ctx context.Context, it *model.ItemView) (noGenre bool, roles []model.ContributorRole, err error) {
	if it.Kind != model.KindTrack {
		return false, nil, nil
	}
	rows, err := l.itemRowsOf(ctx, it.PID)
	if err != nil {
		return false, nil, err
	}
	credits, err := l.lib.Credits(ctx, it.PID)
	if err != nil {
		return false, nil, classify(err)
	}
	locks := rows.locks()
	_, locked := locks["genre"]
	for _, role := range providers.CreditRoles {
		_, locked := locks[model.CreditField(role)]
		// A scan reads a file's composer into the field alone.
		if !locked && len(creditNames(credits, role)) == 0 && (role != model.RoleComposer || it.Composer == "") {
			roles = append(roles, role)
		}
	}
	return it.Genre == "" && !locked, roles, nil
}

// creditNames is the names an item credits in a role, in order.
func creditNames(credits []model.Contributor, role model.ContributorRole) []string {
	var names []string
	for _, c := range credits {
		if c.Role == role {
			names = append(names, c.Name)
		}
	}
	return names
}

// lateFor is what an item takes of rec: what it lacks. The catalog reads no
// role but the artist and composer from a file, so one the file names people
// in already is left to it.
func (l *Ingest) lateFor(ctx context.Context, it *model.ItemView, rec providers.RecordingCredits) (lateCredits, error) {
	var late lateCredits
	noGenre, roles, err := l.lacksCredits(ctx, it)
	if err != nil {
		return late, err
	}
	if noGenre {
		names := l.Reads.normalizeProviderGenres(ctx, rec.Genres)
		late.genre = genre.Join(names[:min(len(names), enrichGenreCap)])
	}
	roles = slices.DeleteFunc(roles, func(r model.ContributorRole) bool { return len(rec.Roles[r]) == 0 })
	if len(roles) == 0 {
		return late, nil
	}
	doc, err := waxlabel.ParseFile(ctx, string(it.Path), waxlabel.WithUnmeasuredAudio())
	if err != nil {
		return late, err
	}
	late.roles = map[model.ContributorRole][]string{}
	for _, role := range roles {
		if key, ok := meta.RoleTagKey(role); ok {
			if theirs, _ := doc.Get(tag.Key(key)); len(theirs) > 0 {
				continue
			}
		}
		late.roles[role] = rec.Roles[role]
	}
	return late, nil
}

// writeLate writes what items take of their recordings as an approval's
// fields are written, and answers the files that did not take it.
func (l *Ingest) writeLate(ctx context.Context, late map[model.PID]lateCredits, writeBack bool) ([]*waxbin.WriteBackError, error) {
	var genres []model.ItemFieldEdit
	var credits []model.ItemCreditEdit
	var pids []model.PID
	for pid, c := range late {
		if c.empty() {
			continue
		}
		pids = append(pids, pid)
		if c.genre != "" {
			genres = append(genres, model.ItemFieldEdit{ItemPID: pid, Fields: map[string]string{"genre": c.genre}})
		}
		for _, role := range providers.CreditRoles {
			if names := c.roles[role]; len(names) > 0 {
				credits = append(credits, model.ItemCreditEdit{ItemPID: pid, Role: role, Names: names})
			}
		}
	}
	if len(pids) == 0 {
		return nil, nil
	}
	if err := l.dropLooseHandLocks(ctx, pids); err != nil {
		return nil, err
	}
	var failures []*waxbin.WriteBackError
	failed := func(errs map[model.PID]*waxbin.WriteBackError) {
		for _, pid := range pids {
			if wbe := errs[pid]; wbe != nil {
				failures = append(failures, wbe)
			}
		}
	}
	// Unforced: a lock set since they were read stands.
	if len(genres) > 0 {
		res, err := l.lib.EditItemsFields(ctx, genres, waxbin.EditOptions{
			Lock: model.LockOn, SkipLocked: true, WriteBack: writeBack,
			Source: model.SourceEnrichment, Provider: reviewMatchProvider,
		})
		if err != nil {
			return nil, classify(err)
		}
		failed(res.WriteBackErrors)
	}
	if len(credits) > 0 {
		res, err := l.lib.SetCreditsBatch(ctx, credits, waxbin.CreditEditOptions{
			Lock: model.LockOn, SkipLocked: true, WriteBack: writeBack,
			Source: model.SourceEnrichment, Provider: reviewMatchProvider,
		})
		if err != nil {
			return failures, classify(err)
		}
		failed(res.WriteBackErrors)
	}
	return failures, nil
}

// payOwedCredits asks for the credits and genres of the release owed the
// longest, gives them to every item due them, and answers whether it did
// anything.
func (l *Ingest) payOwedCredits(ctx context.Context) bool {
	if l.releaseCredits == nil {
		return false
	}
	due, err := l.db.OwedLookups(ctx, wdb.OwedCredits)
	if err != nil {
		l.log.Warn("reading what approvals owe", "err", err)
		return false
	}
	now := time.Now().UnixNano()
	due = slices.DeleteFunc(due, func(o wdb.OwedLookup) bool { return o.NextAtNS > now })
	if len(due) == 0 {
		return false
	}
	release := due[0].ReleaseMBID
	due = slices.DeleteFunc(due, func(o wdb.OwedLookup) bool { return o.ReleaseMBID != release })
	lookup, cancel := context.WithTimeout(ctx, owedCreditsLookup)
	credits, err := l.releaseCredits(lookup, release)
	cancel()
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		l.log.Info("an approval's credits and genres are asked for later", "release", release, "err", err)
		return l.creditsUnanswered(ctx, due, err)
	}
	entries := map[string][]wdb.OwedLookup{}
	for _, o := range due {
		entries[o.EntryID] = append(entries[o.EntryID], o)
	}
	moved := true
	for id, rows := range entries {
		err := l.giveOwedCredits(ctx, id, rows, credits)
		if ctx.Err() != nil {
			return false
		}
		if err == nil {
			continue
		}
		busy := isEntryBusy(err) || KindOf(err) == KindCatalogBusy
		if !busy {
			l.log.Warn("giving an approval's tracks their credits and genres", "entry", id, "err", err)
		}
		for _, o := range rows {
			if busy {
				moved = l.creditsLater(ctx, o, time.Now().Add(owedBusyRetry)) && moved
			} else {
				moved = l.creditsFailed(ctx, o, "", err) && moved
			}
		}
	}
	return moved
}

// creditsUnanswered puts off lookups that got no answer.
func (l *Ingest) creditsUnanswered(ctx context.Context, rows []wdb.OwedLookup, err error) bool {
	moved := true
	for _, o := range rows {
		moved = l.creditsFailed(ctx, o, reviewMatchProvider, err) && moved
	}
	return moved
}

// creditsFailed puts an item off past a try that failed, as missedCover does:
// source did not answer, or the server itself failed. One the source's client
// did not send counts as no attempt.
func (l *Ingest) creditsFailed(ctx context.Context, o wdb.OwedLookup, source string, err error) bool {
	o.LastSource, o.LastError = source, err.Error()
	if resting, ok := errors.AsType[*providers.RestingError](err); ok {
		return l.creditsLater(ctx, o, resting.Until)
	}
	wait := queueRetryDelayCapped(o.Attempts, outageBackoffCap)
	o.Attempts++
	return l.creditsLater(ctx, o, time.Now().Add(wait))
}

// creditsLater asks for an item's credits again at a time to come, or no more
// once they have been owed too long. It reports whether that is recorded.
func (l *Ingest) creditsLater(ctx context.Context, o wdb.OwedLookup, at time.Time) bool {
	var err error
	if time.Since(time.Unix(0, o.CreatedAtNS)) > owedWindow {
		err = l.db.DropOwedLookup(ctx, o.What, o.ItemPID, o.EntryID)
	} else {
		o.NextAtNS = max(at.UnixNano(), time.Now().Add(owedBusyRetry).UnixNano())
		err = l.db.PutOffOwedLookup(ctx, o)
	}
	if err != nil {
		l.log.Warn("putting off an approval's credits and genres", "item", o.ItemPID, "err", err)
	}
	return err == nil
}

// giveOwedCredits gives the items an approval still owes them what they lack
// of credits, and ends what it owes. The entry's snapshot has it before the
// catalog does, for a revert.
func (l *Ingest) giveOwedCredits(ctx context.Context, entryID string, due []wdb.OwedLookup, credits providers.ReleaseCredits) error {
	pay, release, ok := l.claimToPay(entryID)
	if !ok {
		return errEntryBusy()
	}
	defer release()
	pids := make([]string, len(due))
	for i, o := range due {
		pids[i] = o.ItemPID
	}
	free, err := l.holdTracks(ctx, entryID, pids, nil)
	if err != nil {
		return err
	}
	defer free()
	rows, err := l.db.OwedLookupsOf(ctx, wdb.OwedCredits, entryID)
	if err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(o wdb.OwedLookup) bool {
		return o.ReleaseMBID != due[0].ReleaseMBID || !slices.Contains(pids, o.ItemPID)
	})
	entry, err := l.db.ReviewEntryByID(ctx, entryID)
	if err != nil && !errors.Is(err, wdb.ErrNotFound) {
		return err
	}
	stands := err == nil && (entry.Status == reviewApplied || entry.Status == reviewAutoApplied)
	var snap reviewSnapshot
	if stands {
		if err := json.Unmarshal([]byte(entry.Snapshot), &snap); err != nil {
			return fmt.Errorf("decoding a decided entry's before-state: %w", err)
		}
	}
	late := map[model.PID]lateCredits{}
	var done, again []model.PID
	for _, o := range rows {
		if pay.wanted.Load() {
			// An undo waits, and leaves nothing owed.
			return errEntryBusy()
		}
		if !stands || entry.AppliedMBID != o.ReleaseMBID {
			done = append(done, model.PID(o.ItemPID))
			continue
		}
		it, err := l.lib.Get(ctx, model.PID(o.ItemPID))
		if err != nil && KindOf(classify(err)) != KindNotFound {
			return classify(err)
		}
		if err != nil || len(it.Path) == 0 || it.AlbumMBID != o.AlbumMBID {
			done = append(done, model.PID(o.ItemPID))
			continue
		}
		c, err := l.lateFor(ctx, it, credits[it.MBID])
		if err != nil {
			// Its file is out of reach, say.
			l.log.Info("a track's credits and genres are given later", "item", it.PID, "err", err)
			if !l.creditsFailed(ctx, o, "", err) {
				return err
			}
			continue
		}
		done = append(done, it.PID)
		if snap.hasLate(string(it.PID)) {
			again = append(again, it.PID)
		}
		if !c.empty() {
			late[it.PID] = c
			snap.recordLate(string(it.PID), c)
		}
	}
	writeBack := l.unitWritable(ctx, done)
	if len(late) > 0 {
		if now := marshalJSON(snap); now != entry.Snapshot {
			ok, err := l.db.SwapDecidedSnapshot(ctx, entryID, entry.Snapshot, now)
			if err != nil {
				return err
			}
			if !ok {
				return errEntryBusy()
			}
		}
		var refused []*waxbin.WriteBackError
		pids := slices.DeleteFunc(slices.Clone(done), func(pid model.PID) bool { return late[pid].empty() })
		for part := range slices.Chunk(pids, lateChunk) {
			if pay.wanted.Load() {
				return errEntryBusy()
			}
			if err := l.stopHere("late credits"); err != nil {
				return err
			}
			some := map[model.PID]lateCredits{}
			for _, pid := range part {
				some[pid] = late[pid]
			}
			r, err := l.writeLate(ctx, some, writeBack)
			if err != nil {
				return err
			}
			refused = append(refused, r...)
		}
		more, err := l.keepLater(ctx, &entry, l.lateWarnings(ctx, &entry, refused))
		if err != nil {
			return err
		}
		if more {
			l.tellReview(ctx, &entry)
		}
		l.log.Info("gave an approval's tracks their credits and genres", "entry", entryID, "tracks", len(late))
	}
	if writeBack {
		for _, pid := range again {
			l.payLateDrift(ctx, snap, pid)
		}
	}
	for _, pid := range done {
		if err := l.db.DropOwedLookup(ctx, wdb.OwedCredits, string(pid), entryID); err != nil {
			return err
		}
	}
	return nil
}

// lateWarnings names the files that did not take what came late, as a
// decision's own are named.
func (l *Ingest) lateWarnings(ctx context.Context, e *wdb.ReviewEntry, refused []*waxbin.WriteBackError) []decisionWarning {
	if len(refused) == 0 {
		return nil
	}
	return l.decisionReadersOf(ctx, nil, e).words(func(reader *UserCtx) []string {
		var said []string
		for _, wbe := range refused {
			said = append(said, l.writeBackWarnings(ctx, reader, &waxbin.BatchEditResult{WriteBackErrors: map[model.PID]*waxbin.WriteBackError{"": wbe}}, nil)...)
		}
		return said
	})
}

// payLateDrift writes into an item's file what a run that stopped had given
// the catalog alone.
func (l *Ingest) payLateDrift(ctx context.Context, snap reviewSnapshot, pid model.PID) {
	it, err := l.lib.Get(ctx, pid)
	var drift writeDrift
	if err == nil {
		drift, err = l.itemWriteDrift(ctx, it)
	}
	owed := slices.DeleteFunc(drift.owed, func(key string) bool {
		role, credit := model.CutCreditPrefix(key)
		_, late := snap.Credits[string(pid)][model.ContributorRole(role)]
		_, genre := snap.Items[string(pid)][key]
		return !(credit && late || key == "genre" && genre)
	})
	if err == nil && len(owed) > 0 {
		err = l.payWriteDrift(ctx, it, writeDrift{owed: owed})
	}
	if err != nil {
		l.log.Warn("writing a track's late credits and genres into its file", "item", pid, "err", err)
	}
}

// staleCredits is what an earlier approval of another recording gave an item,
// which goes with that one's other values.
type staleCredits struct {
	genre string
	// from is who gave an unlocked genre.
	from  reviewAttribution
	roles reviewRolesDoc
}

func (l *Ingest) staleCreditsOf(ctx context.Context, it *model.ItemView, rows itemRows) (staleCredits, error) {
	var stale staleCredits
	switch row := rows.rows["genre"]; {
	case rows.genreGiven():
		stale.genre = it.Genre
		if !row.Locked {
			stale.from = reviewAttribution{Source: row.Source, Provider: row.Provider}
		}
	case row.Source == model.SourceNormalize && !row.Locked && l.fileLacks(ctx, it, tag.Genre):
		// The clean-up's own, of a genre no file says: a pass gave it before the
		// clean-up kept whose it was.
		stale.genre = it.Genre
		stale.from = reviewAttribution{Source: model.SourceEnrichment, Provider: providers.Respelled(reviewMatchProvider)}
	}
	for _, role := range providers.CreditRoles {
		if field := model.CreditField(role); !rows.approvals(field) || rows.held[field] {
			continue
		}
		doc, err := l.creditState(ctx, it.PID, role)
		if err != nil {
			return staleCredits{}, err
		}
		if len(doc.Names) == 0 {
			continue
		}
		if stale.roles == nil {
			stale.roles = reviewRolesDoc{}
		}
		stale.roles[role] = doc
	}
	return stale, nil
}

// clearStale takes off items what an earlier approval of another recording
// gave them late, and its locks.
func (l *Ingest) clearStale(ctx context.Context, stale map[model.PID]staleCredits, writeBack bool, readers decisionReaders) ([]decisionWarning, error) {
	var genres []model.ItemFieldEdit
	var credits []model.ItemCreditEdit
	for pid, s := range stale {
		if s.genre != "" {
			genres = append(genres, model.ItemFieldEdit{ItemPID: pid, Fields: map[string]string{"genre": ""}})
		}
		for role := range s.roles {
			credits = append(credits, model.ItemCreditEdit{ItemPID: pid, Role: role})
		}
	}
	var warnings []decisionWarning
	said := func(errs map[model.PID]*waxbin.WriteBackError) {
		warnings = append(warnings, readers.words(func(reader *UserCtx) []string {
			return l.writeBackWarnings(ctx, reader, &waxbin.BatchEditResult{WriteBackErrors: errs}, nil)
		})...)
	}
	if len(genres) > 0 {
		res, err := l.lib.EditItemsFields(ctx, genres, waxbin.EditOptions{Lock: model.LockOff, Force: true, WriteBack: writeBack, Source: model.SourceTag})
		if err != nil {
			return nil, classify(err)
		}
		said(res.WriteBackErrors)
	}
	if len(credits) > 0 {
		res, err := l.lib.SetCreditsBatch(ctx, credits, waxbin.CreditEditOptions{Lock: model.LockOff, Force: true, WriteBack: writeBack, Source: model.SourceTag})
		if err != nil {
			return warnings, classify(err)
		}
		said(res.WriteBackErrors)
	}
	return warnings, nil
}

// recordCredit notes that a decision leaves an item crediting wrote in a role
// other than its artist, as recordArtists does.
func (s *reviewSnapshot) recordCredit(pid string, role model.ContributorRole, before reviewArtistsDoc, wrote []string) {
	if s.Credits == nil {
		s.Credits = map[string]reviewRolesDoc{}
	}
	if s.Credits[pid] == nil {
		s.Credits[pid] = reviewRolesDoc{}
	}
	doc, held := s.Credits[pid][role]
	if !held {
		doc = before
	}
	doc.Wrote = wrote
	s.Credits[pid][role] = doc
}

// recordLate notes what an item that lacked it takes late.
func (s *reviewSnapshot) recordLate(pid string, late lateCredits) {
	if late.genre != "" {
		s.record(pid, "genre", "", late.genre)
	}
	for role, names := range late.roles {
		s.recordCredit(pid, role, reviewArtistsDoc{}, names)
	}
}

// hasLate reports whether the snapshot holds a genre or credits of an item.
func (s reviewSnapshot) hasLate(pid string) bool {
	_, genre := s.Items[pid]["genre"]
	return genre || len(s.Credits[pid]) > 0
}

// restoreCredits puts back the credits of a snapshot, each locked as it was,
// into the files too where writeBack says.
func (l *Ingest) restoreCredits(ctx context.Context, snap reviewSnapshot, writeBack bool, said *undoWords) error {
	type as struct {
		locked, file bool
		from         reviewAttribution
	}
	batches := map[as][]model.ItemCreditEdit{}
	for pid, roles := range snap.Credits {
		file := writeBack && l.hasFile(ctx, model.PID(pid))
		for role, doc := range roles {
			now, err := l.creditState(ctx, model.PID(pid), role)
			if err != nil {
				return classify(err)
			}
			if sameArtists(now.Names, doc.Names) && now.Locked == doc.Locked && now.Provided == doc.Provided {
				continue
			}
			key := as{doc.Locked, file, doc.Provided}
			batches[key] = append(batches[key], model.ItemCreditEdit{ItemPID: model.PID(pid), Role: role, Names: doc.Names})
		}
	}
	for key, batch := range batches {
		source := key.from.Source
		if source == "" {
			source = model.SourceTag
		}
		res, err := l.lib.SetCreditsBatch(ctx, batch, waxbin.CreditEditOptions{
			WriteBack: key.file, Lock: model.LockOf(key.locked), Force: true, Source: source, Provider: key.from.Provider,
		})
		if err != nil {
			return classify(err)
		}
		said.add(said.readers.words(func(reader *UserCtx) []string {
			return l.writeBackWarnings(ctx, reader, &waxbin.BatchEditResult{WriteBackErrors: res.WriteBackErrors}, nil)
		})...)
	}
	return nil
}
