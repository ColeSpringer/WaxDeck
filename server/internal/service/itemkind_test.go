package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxbin"
	"github.com/colespringer/waxbin/config"
	"github.com/colespringer/waxbin/model"

	"github.com/colespringer/waxdeck/fixtures"
	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// WaxBin's kind refusals are answered in WaxDeck's words, with no path or
// bare pid.
func TestKindRefusalsKeepTheirWording(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCueFixture(t)
	one, _, _ := carvedTracks(t, ctx, svc, uc)
	_, cue := svc.Reads.SetItemsKind(ctx, uc, []string{one}, "audiobook", false)
	if KindOf(cue) != KindInvalid || !strings.Contains(cue.Error(), "is a cue track") {
		t.Fatalf("a cue track = %v, want the cue-track refusal", cue)
	}

	var plain string
	for _, pid := range fixtureItemPIDs(t, ctx, svc, uc) {
		it, err := svc.Grants.getVisibleItem(ctx, uc, pid)
		if err != nil {
			t.Fatal(err)
		}
		if !it.Virtual {
			plain = pid
			if err := os.Remove(string(it.Path)); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	_, err := svc.Reads.SetItemsKind(ctx, uc, []string{plain}, "audiobook", false)
	if KindOf(err) != KindConflict || !strings.Contains(err.Error(), "is not on disk") {
		t.Fatalf("a part not on disk = %v, want the missing-file conflict", err)
	}
	for _, refusal := range []error{cue, err} {
		if msg := refusal.Error(); strings.Contains(msg, "/") || strings.Contains(msg, strings.TrimPrefix(plain, "tr-")) {
			t.Errorf("the refusal carries a path or a bare pid: %q", msg)
		}
	}
}

// refuseJobOriginWrites makes every record of who started a job fail, as
// a full disk or an I/O error would.
func refuseJobOriginWrites(t *testing.T, ctx context.Context, svc *Library) {
	t.Helper()
	if _, err := svc.db.Writer().ExecContext(ctx, `CREATE TRIGGER refuse_job_origins BEFORE INSERT ON job_origins
		BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
}

// A starter who is not an administrator is answered the kind change they
// started even when recording them as its starter failed: the job runs
// either way, and a refusal would send them to retry into its lease.
func TestAKindChangesStarterIsAnsweredWhenTheirOriginIsNotRecorded(t *testing.T) {
	t.Parallel()
	ctx, svc, admin := newCatalogFixture(t)
	acct, err := svc.Identity.CreateAccount(ctx, AccountCreate{Username: "uploader", Password: "correct-horse"})
	if err != nil {
		t.Fatal(err)
	}
	uc, err := svc.Grants.UserCtxFor(ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	pid := fixtureItemPIDs(t, ctx, svc, admin)[0]
	_, bare, _ := parseAPIPID(pid)
	if err := svc.db.InsertUpload(ctx, wdb.Upload{ID: "up-own", UserID: acct.User.ID, FileName: "own.flac",
		State: uploadImported, ItemPID: string(bare), CreatedAtNS: time.Now().UnixNano()}); err != nil {
		t.Fatal(err)
	}
	refuseJobOriginWrites(t, ctx, svc)

	job, err := svc.Reads.SetItemsKind(ctx, uc, []string{pid}, "audiobook", false)
	if err != nil {
		t.Fatalf("the starter's answer = %v, want the job they started", err)
	}
	if job.Kind != "set-kind" || job.PID == "" {
		t.Fatalf("answer = %+v, want the set-kind job", job)
	}
	waitFor(t, func() bool {
		j, err := svc.Jobs.Status(ctx, job.PID)
		return err == nil && j.State != string(model.JobRunning)
	}, "the kind change should end")
}

// kindWalkHolders reads every table and text column of waxdeck.db for
// values holding s, in any case, and counts the rows of each column that
// do: the schema is read, not listed, so a table added later is read too.
func kindWalkHolders(t *testing.T, ctx context.Context, svc *Library, s string) map[string]int {
	t.Helper()
	db := svc.db.Reader()
	strs := func(q string, args ...any) []string {
		t.Helper()
		rows, err := db.QueryContext(ctx, q, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	quote := func(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
	out := map[string]int{}
	for _, table := range strs(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`) {
		for _, col := range strs(`SELECT name FROM pragma_table_info(?) WHERE upper(type) LIKE '%TEXT%'`, table) {
			var n int
			if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+quote(table)+` WHERE instr(upper(`+quote(col)+`), upper(?)) > 0`, s).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				out[table+"."+col] = n
			}
		}
	}
	return out
}

// Once a kind change converts an item, no column of waxdeck.db still holds
// it under its old prefix, but for the few that must, each saying why. An
// administrator reading the audit log by the item's current pid finds the
// change and what came before it.
func TestAKindChangeLeavesNoColumnOnTheOldPrefix(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	pids := fixtureItemPIDs(t, ctx, svc, uc)
	track, other := pids[0], pids[1]
	_, bare, _ := parseAPIPID(track)
	// WaxDeck's rows naming the track by its prefixed pid: a link, a tool
	// task that ran on it and lists it among its results, a Subsonic
	// bookmark, earlier history, and the change's own audit entry.
	if _, err := svc.Reads.CreateShare(ctx, uc, track, 0, false, 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.db.InsertToolTask(ctx, wdb.ToolTask{ID: "tk-kindwalk", Type: "cue-split", State: "done", ItemPID: track,
		UserID: uc.ID, Params: "{}", ResultPIDs: `["` + other + `","` + track + `"]`, CreatedAtNS: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.Writer().ExecContext(ctx, `INSERT INTO subsonic_bookmarks (user_id, item_pid, position_ms, created_at_ns, updated_at_ns)
		VALUES (?, ?, 5000, 1, 1)`, uc.ID, track); err != nil {
		t.Fatal(err)
	}
	svc.Audit.Record(ctx, uc, "item.edit", AuditTarget{Kind: "item", PID: track}, nil)

	job, err := svc.Reads.SetItemsKind(ctx, uc, []string{track}, "audiobook", false)
	if err != nil {
		t.Fatal(err)
	}
	_, jobPID, _ := parseAPIPID(job.PID)
	waitFor(t, func() bool {
		has, err := svc.db.HasJobOrigin(ctx, string(jobPID))
		return err == nil && !has
	}, "the kind change's follow-up should land and its end be told")

	keeps := map[string]string{
		"audit_log.detail": "an audit entry's detail is the request as made, its pids as the caller named them",
	}
	held := kindWalkHolders(t, ctx, svc, track)
	for col, n := range held {
		if _, ok := keeps[col]; !ok {
			t.Errorf("%s: %d rows still hold %s after it became a book", col, n, track)
		}
	}
	for col := range keeps {
		if held[col] == 0 {
			t.Errorf("%s holds no %s, so it needs no exception", col, track)
		}
	}
	events, err := svc.db.ListAudit(ctx, wdb.AuditFilter{TargetPID: "bk-" + string(bare)}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range events {
		actions = append(actions, e.Action)
	}
	if !slices.Contains(actions, "item.kind") || !slices.Contains(actions, "item.edit") {
		t.Fatalf("audit by the book's pid = %v, want the kind change and the edit before it", actions)
	}
}

// A book's own fields, roles and tags on a track are refused with the way
// a track becomes a book: by its kind, not by editing.
func TestBookOnlyEditsOnATrackPointAtTheKind(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	track := fixtureItemPIDs(t, ctx, svc, uc)[0]
	for _, c := range []struct {
		name string
		err  error
	}{
		{"narrator field", func() error {
			_, err := svc.Editor.EditItemMetadata(ctx, uc, track, map[string]string{"narrator": "Ann Reader"}, MetadataEditParams{})
			return err
		}()},
		{"narrator role", func() error {
			_, err := svc.Editor.SetItemCredits(ctx, uc, track, "narrator", []string{"Ann Reader"}, MetadataEditParams{})
			return err
		}()},
		{"NARRATOR tag", func() error {
			_, err := svc.Editor.SetItemTag(ctx, uc, track, "narrator", []string{"Ann Reader"}, MetadataEditParams{})
			return err
		}()},
		{"MEDIATYPE tag", func() error {
			_, err := svc.Editor.SetItemTag(ctx, uc, track, "MEDIATYPE", []string{"2"}, MetadataEditParams{})
			return err
		}()},
	} {
		if KindOf(c.err) != KindInvalid || !strings.Contains(c.err.Error(), "changing its kind") {
			t.Errorf("%s = %v, want a refusal pointing at the kind", c.name, c.err)
		}
	}
}

// A kind change's follow-up that fails keeps the job's origin, untold,
// so the next start's settle repeats it; once it lands the end is told
// and the origin goes.
func TestAFailedKindFollowUpIsRepeatedAtTheNextStart(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	j := &model.Job{PID: "01JZX5N8QW3F4V9T2B7KDKINDJ", Kind: "set-kind", State: model.JobDone,
		Result: `{"absorbed":{"01JZX5N8QW3F4V9T2B7KDOLD000":"01JZX5N8QW3F4V9T2B7KDNEW000"}}`}
	if err := svc.db.InsertJobOrigin(ctx, wdb.JobOrigin{PID: string(j.PID), UserID: uc.ID, CreatedAtNS: 1}); err != nil {
		t.Fatal(err)
	}
	runs := 0
	svc.Reads.remapHook = func(context.Context, wdb.KindMoves) error {
		runs++
		if runs == 1 {
			return errors.New("injected")
		}
		return nil
	}
	svc.Jobs.settleJobOrigin(ctx, j)
	if has, err := svc.db.HasJobOrigin(ctx, string(j.PID)); err != nil || !has {
		t.Fatalf("origin after a failed follow-up = %v (%v), want it kept", has, err)
	}
	nextStart(t, ctx, svc)
	svc.Jobs.settleJobOrigin(ctx, j)
	if has, err := svc.db.HasJobOrigin(ctx, string(j.PID)); err != nil || has || runs != 2 {
		t.Fatalf("origin after the repeat = %v (%v), runs %d; want it settled after a second run", has, err, runs)
	}
}

// A follow-up that could not read the catalog failed like any other:
// the origin stays for the next start, rather than the rows staying
// where they were for good.
func TestAKindFollowUpThatCannotReadTheCatalogIsRepeated(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	const converted = "01JZX5N8QW3F4V9T2B7KDCONV00"
	j := &model.Job{PID: "01JZX5N8QW3F4V9T2B7KDKINDR", Kind: "set-kind", State: model.JobDone,
		Result: `{"converted":["` + converted + `"]}`}
	if err := svc.db.InsertJobOrigin(ctx, wdb.JobOrigin{PID: string(j.PID), UserID: uc.ID, CreatedAtNS: 1}); err != nil {
		t.Fatal(err)
	}
	reads := 0
	svc.Reads.kindReadHook = func(_ context.Context, pid model.PID) (*model.ItemView, error) {
		reads++
		if reads == 1 {
			return nil, errors.New("database is closed")
		}
		return &model.ItemView{PID: pid, Kind: model.KindBook}, nil
	}
	var remapped []wdb.KindMoves
	svc.Reads.remapHook = func(_ context.Context, m wdb.KindMoves) error {
		remapped = append(remapped, m)
		return nil
	}
	svc.Jobs.settleJobOrigin(ctx, j)
	if has, err := svc.db.HasJobOrigin(ctx, string(j.PID)); err != nil || !has || len(remapped) != 0 {
		t.Fatalf("after an unreadable catalog: origin %v (%v), remaps %v; want the origin kept and nothing moved", has, err, remapped)
	}
	nextStart(t, ctx, svc)
	svc.Jobs.settleJobOrigin(ctx, j)
	if has, err := svc.db.HasJobOrigin(ctx, string(j.PID)); err != nil || has ||
		len(remapped) != 1 || remapped[0].Kinds[converted] != "audiobook" {
		t.Fatalf("after the repeat: origin %v (%v), remaps %v; want the book's kind moved and the origin gone", has, err, remapped)
	}
}

// A kind change nobody here started has no origin to keep its follow-up
// for a repeat; one of no one's is left for the next start.
func TestAnUnownedKindFollowUpThatFailsIsKeptForTheNextStart(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newCatalogFixture(t)
	j := &model.Job{PID: "01JZX5N8QW3F4V9T2B7KDKINDU", Kind: "set-kind", State: model.JobDone,
		Result: `{"converted":["01JZX5N8QW3F4V9T2B7KDCONV01"]}`}
	failing := true
	svc.Reads.kindReadHook = func(_ context.Context, pid model.PID) (*model.ItemView, error) {
		if failing {
			return nil, errors.New("database is closed")
		}
		return &model.ItemView{PID: pid, Kind: model.KindBook}, nil
	}
	runs := 0
	svc.Reads.remapHook = func(context.Context, wdb.KindMoves) error {
		runs++
		return nil
	}
	svc.Jobs.onJobFinished(ctx, j)
	if has, err := svc.db.HasJobOrigin(ctx, string(j.PID)); err != nil || !has {
		t.Fatalf("origin after a failed unowned follow-up = %v (%v), want one kept", has, err)
	}
	failing = false
	nextStart(t, ctx, svc)
	svc.Jobs.settleJobOrigin(ctx, j)
	if has, err := svc.db.HasJobOrigin(ctx, string(j.PID)); err != nil || has || runs != 1 {
		t.Fatalf("after the repeat: origin %v (%v), runs %d; want it settled once", has, err, runs)
	}
}

// A kind change nobody here started whose follow-up fails is tried once a
// pass: the origin kept for it is the next start's to settle, not this
// pass's to repeat on the one write connection.
func TestAnUnownedKindFollowUpThatFailsIsTriedOncePerPass(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newCatalogFixture(t)
	j := &model.Job{PID: "01JZX5N8QW3F4V9T2B7KDKINDO", Kind: "set-kind", State: model.JobDone,
		Result: `{"converted":["01JZX5N8QW3F4V9T2B7KDCONV01"]}`}
	svc.Reads.kindReadHook = func(_ context.Context, pid model.PID) (*model.ItemView, error) {
		return &model.ItemView{PID: pid, Kind: model.KindBook}, nil
	}
	runs := 0
	svc.Reads.remapHook = func(context.Context, wdb.KindMoves) error {
		runs++
		return errors.New("disk I/O error")
	}
	svc.Jobs.onJobFinished(ctx, j)
	if has, err := svc.db.HasJobOrigin(ctx, string(j.PID)); err != nil || !has || runs != 1 {
		t.Fatalf("origin %v (%v), remaps %d; want one kept and one remap", has, err, runs)
	}
}

// A part a split minted is credited to the item its report names as its
// source: a change that split two books and folded a third credits each
// part to its own book.
func TestASplitPartIsCreditedToTheItemItCameFrom(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	const a, b, c, loose = "01JZX5N8QW3F4V9T2B7KDBOOKA0", "01JZX5N8QW3F4V9T2B7KDBOOKB0", "01JZX5N8QW3F4V9T2B7KDBOOKC0", "01JZX5N8QW3F4V9T2B7KDLOOSE0"
	const partA, partB = "01JZX5N8QW3F4V9T2B7KDPARTA0", "01JZX5N8QW3F4V9T2B7KDPARTB0"
	svc.Reads.kindReadHook = func(_ context.Context, pid model.PID) (*model.ItemView, error) {
		return &model.ItemView{PID: pid, Kind: model.KindTrack}, nil
	}
	var got wdb.KindMoves
	svc.Reads.remapHook = func(_ context.Context, m wdb.KindMoves) error {
		got = m
		return nil
	}
	j := &model.Job{PID: "01JZX5N8QW3F4V9T2B7KDSPLITJ", Kind: "set-kind", State: model.JobDone,
		Result: `{"converted":["` + a + `","` + b + `"],"absorbed":{"` + c + `":"` + loose + `"},"created":{"` + partA + `":"` + a + `","` + partB + `":"` + b + `"}}`}
	if err := svc.db.InsertJobOrigin(ctx, wdb.JobOrigin{PID: string(j.PID), UserID: uc.ID, CreatedAtNS: 1}); err != nil {
		t.Fatal(err)
	}
	svc.Jobs.settleJobOrigin(ctx, j)
	if want := map[string]string{partA: a, partB: b}; !maps.Equal(got.Created, want) {
		t.Fatalf("created = %v, want %v", got.Created, want)
	}
}

// A kind change a crash cut off, whose report the catalog could not
// complete when it opened, is kept for the next start rather than settled
// as a change that did nothing: the open then completes it first. One cut
// off before its first checkpoint has no result at all.
func TestACutOffKindChangeLeftIncompleteIsKeptForTheNextStart(t *testing.T) {
	t.Parallel()
	ctx, svc, uc := newCatalogFixture(t)
	const book = "01JZX5N8QW3F4V9T2B7KDBOOK00"
	svc.Reads.kindReadHook = func(_ context.Context, pid model.PID) (*model.ItemView, error) {
		return &model.ItemView{PID: pid, Kind: model.KindBook}, nil
	}
	for i, last := range []string{`{"reads":1}`, ""} {
		j := &model.Job{PID: model.PID(fmt.Sprintf("01JZX5N8QW3F4V9T2B7KDCUTJ%d", i)), Kind: "set-kind", State: model.JobCrashed,
			Params: `{"targets":["` + book + `"],"kind":"book"}`, Result: last}
		if err := svc.db.InsertJobOrigin(ctx, wdb.JobOrigin{PID: string(j.PID), UserID: uc.ID, CreatedAtNS: 1}); err != nil {
			t.Fatal(err)
		}
		var remapped []wdb.KindMoves
		svc.Reads.remapHook = func(_ context.Context, m wdb.KindMoves) error {
			remapped = append(remapped, m)
			return nil
		}
		svc.Jobs.settleJobOrigin(ctx, j)
		if has, err := svc.db.HasJobOrigin(ctx, string(j.PID)); err != nil || !has || len(remapped) != 0 {
			t.Fatalf("result %q: origin %v (%v), remaps %v; want the origin kept and nothing moved", last, has, err, remapped)
		}
		nextStart(t, ctx, svc)
		j.Result = `{"converted":["` + book + `"],"targets":["` + book + `"],"reads":1}`
		svc.Jobs.settleJobOrigin(ctx, j)
		if has, err := svc.db.HasJobOrigin(ctx, string(j.PID)); err != nil || has ||
			len(remapped) != 1 || remapped[0].Kinds[book] != "audiobook" {
			t.Fatalf("result %q, after the repeat: origin %v (%v), remaps %v; want the book's kind moved and the origin gone", last, has, err, remapped)
		}
	}
}

// A kind change the server's crash cut off is followed once the server is
// back: the catalog completes its report when it opens, and the start's
// settle moves WaxDeck's rows by it and tells its starter.
func TestAKindChangeACrashCutOffIsFollowedAtTheNextStart(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	if _, err := fixtures.Generate(filepath.Join(dataDir, "configured"), fixtures.Spec{
		Name: "amber", Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
		Tags: map[string]string{"TITLE": "Amber Waves", "ARTIST": "Test Ensemble", "ALBUM": "Signal Garden"},
	}); err != nil {
		t.Fatal(err)
	}
	ctx, svc, uc, stop := openServiceAt(t, dataDir, nil)
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	page, err := svc.Reads.Items(ctx, uc, ItemFilter{}, "", 10)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("items = %+v (%v), want the one track", page, err)
	}
	track := page.Items[0].PID
	_, bare, _ := parseAPIPID(track)
	if _, err := svc.db.Writer().ExecContext(ctx, `INSERT INTO subsonic_bookmarks (user_id, item_pid, position_ms, created_at_ns, updated_at_ns)
		VALUES (?, ?, 5000, 1, 1)`, uc.ID, track); err != nil {
		t.Fatal(err)
	}
	// The change lands in the catalog, and the server stops before
	// WaxDeck's rows follow it.
	svc.Reads.remapHook = func(context.Context, wdb.KindMoves) error { return errors.New("stopped") }
	job, err := svc.Reads.SetItemsKind(ctx, uc, []string{track}, "audiobook", false)
	if err != nil {
		t.Fatal(err)
	}
	_, jobPID, _ := parseAPIPID(job.PID)
	waitFor(t, func() bool {
		j, err := svc.lib.Job(ctx, jobPID)
		return err == nil && j.State != model.JobRunning
	}, "the kind change should end")
	stop()
	// What a crash leaves: the job running, its result its last checkpoint.
	execCatalog(t, filepath.Join(dataDir, "waxbin.db"),
		`UPDATE job SET state = 'running', result = '{"reads":0}' WHERE pid = '`+string(jobPID)+`'`)

	ctx, svc, uc, _ = openServiceAt(t, dataDir, nil)
	waitFor(t, func() bool {
		has, err := svc.db.HasJobOrigin(ctx, string(jobPID))
		return err == nil && !has
	}, "the start should settle the cut-off change")
	if j, err := svc.lib.Job(ctx, jobPID); err != nil || j.State != model.JobCrashed {
		t.Fatalf("job = %+v (%v), want it reclaimed as crashed", j, err)
	}
	var held string
	if err := svc.db.Reader().QueryRowContext(ctx, `SELECT item_pid FROM subsonic_bookmarks WHERE user_id = ?`, uc.ID).Scan(&held); err != nil ||
		held != "bk-"+string(bare) {
		t.Fatalf("bookmark on %q (%v), want it on the book bk-%s", held, err, bare)
	}
	if rows := inboxOf(t, ctx, svc, uc, "job-finished", "job-failed"); len(rows) != 1 || rows[0].TargetPID != job.PID {
		t.Errorf("inbox = %+v, want the change's end told", rows)
	}
}

// A jobs list reads each item its jobs name once, however many jobs and
// chapters name it: an album turned into one book names the same
// survivor for every chapter, and the list keeps every such change.
func TestAJobsListReadsEachItemOnce(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newCatalogFixture(t)
	const book = "01JZX5N8QW3F4V9T2B7KDBOOK00"
	reads := map[model.PID]int{}
	svc.Reads.kindReadHook = func(_ context.Context, pid model.PID) (*model.ItemView, error) {
		reads[pid]++
		return &model.ItemView{PID: pid, Kind: model.KindBook}, nil
	}
	var jobs []Job
	for j := range 3 {
		tally := &KindTallyDTO{Converted: []string{book}, Absorbed: map[string]string{}}
		for i := range 100 {
			tally.Absorbed[fmt.Sprintf("01JZX5N8QW3F4V9T2B7KD%d%04d", j, i)] = book
		}
		jobs = append(jobs, Job{Kind: "set-kind", SetKind: tally})
	}
	svc.Jobs.nameJobTargets(ctx, jobs)
	if reads[book] != 1 {
		t.Fatalf("the survivor was read %d times, want once", reads[book])
	}
	if k := jobs[2].SetKind; k.Converted[0] != "bk-"+book || k.Absorbed["tr-01JZX5N8QW3F4V9T2B7KD20042"] != "bk-"+book {
		t.Fatalf("tally = %+v, want every pid in its current form", k)
	}
}

// A kind change's tally is what it did once it ends: while it runs, its
// job holds only how far its reads got, and the tally stays absent.
func TestARunningKindChangeShowsNoTally(t *testing.T) {
	t.Parallel()
	j := jobDTO(&model.Job{PID: "01JZX5N8QW3F4V9T2B7KDKINDJ0", Kind: "set-kind", State: model.JobRunning, Result: `{"reads":3}`})
	if j.SetKind != nil {
		t.Fatalf("running kind change tally = %+v, want none", j.SetKind)
	}
	j = jobDTO(&model.Job{PID: "01JZX5N8QW3F4V9T2B7KDKINDJ0", Kind: "set-kind", State: model.JobDone,
		Result: `{"converted":["01JZX5N8QW3F4V9T2B7KDBOOKA0"],"reads":1}`})
	if j.SetKind == nil || len(j.SetKind.Converted) != 1 {
		t.Fatalf("finished kind change tally = %+v, want the converted book", j.SetKind)
	}
}

// scanReKindsTracks gives each fixture track a listen and a play-state
// stamp, moves the library onto Audiobooks through rescan, and waits for
// the rescan's folds to reach WaxDeck's rows: every listen and stamp then
// names an item the catalog still has, as a book.
func scanReKindsTracks(t *testing.T, rescan func(ctx context.Context, svc *Library, uc *UserCtx, lib LibraryInfo)) {
	t.Helper()
	ctx, svc, uc := newCatalogFixture(t)
	libs, err := svc.Roots.Libraries(ctx)
	if err != nil || len(libs) != 1 {
		t.Fatalf("libraries = %+v (%v), want the fixture root", libs, err)
	}
	tracks := seedTrackRows(t, ctx, svc, uc)
	rescan(ctx, svc, uc, libs[0])
	awaitRowsOnBooks(t, ctx, svc, uc, tracks)
}

// seedTrackRows gives each track a listen and a play-state stamp, and
// answers how many tracks there are.
func seedTrackRows(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx) int {
	t.Helper()
	var sessions []wdb.ListenSession
	for i, apiPID := range fixtureItemPIDs(t, ctx, svc, uc) {
		_, bare, _ := parseAPIPID(apiPID)
		sessions = append(sessions, wdb.ListenSession{UserID: uc.ID, SessionID: fmt.Sprintf("s-%d", i), ItemPID: string(bare),
			MediaType: "music", StartedAt: time.Now(), MsPlayed: 60000})
		if _, err := svc.db.Writer().ExecContext(ctx, `INSERT INTO play_state_stamps (user_id, item_pid, position_ns) VALUES (?, ?, ?)`,
			uc.ID, string(bare), int64(i+1)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.db.InsertListens(ctx, sessions); err != nil {
		t.Fatal(err)
	}
	return len(sessions)
}

// awaitRowsOnBooks waits for every listen and stamp to name a book the
// catalog has, after a scan folded the given number of tracks into books.
func awaitRowsOnBooks(t *testing.T, ctx context.Context, svc *Library, uc *UserCtx, tracks int) {
	t.Helper()
	page, err := svc.Reads.Items(ctx, uc, ItemFilter{}, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	books := map[string]bool{}
	for _, it := range page.Items {
		if _, bare, _ := parseAPIPID(it.PID); strings.HasPrefix(it.PID, PrefixBook+"-") {
			books[string(bare)] = true
		}
	}
	if len(books) == 0 || len(page.Items) >= tracks {
		t.Fatalf("items after the rescan = %+v, want the tracks folded into books", page.Items)
	}
	const (
		listens = `SELECT item_pid, media_type FROM listen_sessions WHERE user_id = ?`
		stamps  = `SELECT item_pid, 'audiobook' FROM play_state_stamps WHERE user_id = ?`
	)
	held := func(q string) [][2]string {
		rows, err := svc.db.Reader().QueryContext(ctx, q, uc.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out [][2]string
		for rows.Next() {
			var r [2]string
			if err := rows.Scan(&r[0], &r[1]); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	moved := func() bool {
		for _, r := range slices.Concat(held(listens), held(stamps)) {
			if !books[r[0]] || r[1] != "audiobook" {
				return false
			}
		}
		return true
	}
	deadline := time.Now().Add(10 * time.Second)
	for !moved() {
		if time.Now().After(deadline) {
			t.Fatalf("after the rescan listens are on %v and stamps on %v, want each on a book of %v",
				held(listens), held(stamps), books)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The rescan a library's move onto Audiobooks starts folds its tracks
// into books, and their listens and play-state stamps follow.
func TestAMediaChangeRescanMovesTheFoldedTracksRows(t *testing.T) {
	t.Parallel()
	scanReKindsTracks(t, func(ctx context.Context, svc *Library, uc *UserCtx, lib LibraryInfo) {
		info, err := svc.Roots.SetLibraryMedia(ctx, uc, lib.PID, "audiobook")
		if err != nil || !info.ScanStarted {
			t.Fatalf("the media change = %+v (%v), want its rescan started", info, err)
		}
		waitForJob(t, ctx, svc, newestJob(t, ctx, svc, "scan"))
	})
}

// A scan nobody here started, the watcher's or a command line's, that
// folds tracks into books moves their rows the same way.
func TestAnUnownedScanThatFoldsTracksMovesTheirRows(t *testing.T) {
	t.Parallel()
	scanReKindsTracks(t, func(ctx context.Context, svc *Library, uc *UserCtx, lib LibraryInfo) {
		_, bare, _ := parseAPIPID(lib.PID)
		root, err := svc.Roots.libraryByPID(ctx, bare)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.lib.AddRoot(ctx, config.Root{Path: root.DisplayRoot, Mode: root.Mode, Media: model.MediaAudiobook, Profile: root.Profile}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{LibraryPID: bare}); err != nil {
			t.Fatal(err)
		}
	})
}

// A scan the server started that ends after the job follower stopped,
// as one a shutdown cuts short does, is followed at the next start: the
// catalog records its folds after the follower is gone.
func TestAScanEndingAfterTheFollowerStoppedIsFollowedAtTheNextStart(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	for _, title := range []string{"One", "Two", "Three", "Four"} {
		if _, err := fixtures.Generate(filepath.Join(dataDir, "configured", "Signal Garden"), fixtures.Spec{
			Name: strings.ToLower(title), Codec: fixtures.CodecFLAC, Duration: 2 * time.Second,
			Tags: map[string]string{"TITLE": title, "ARTIST": "Test Ensemble", "ALBUM": "Signal Garden"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, svc, uc, stop := openServiceAt(t, dataDir, nil)
	if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
		t.Fatal(err)
	}
	tracks := seedTrackRows(t, ctx, svc, uc)
	libs, err := svc.lib.Libraries(ctx)
	if err != nil || len(libs) != 1 {
		t.Fatalf("libraries = %+v (%v), want the configured root", libs, err)
	}
	root := libs[0]
	if _, err := svc.lib.AddRoot(ctx, config.Root{Path: root.DisplayRoot, Mode: root.Mode, Media: model.MediaAudiobook, Profile: root.Profile}); err != nil {
		t.Fatal(err)
	}
	// The follower reads nothing from here, as once a stop has ended it.
	svc.maintenance.Store(true)
	job, err := svc.Rescan(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	_, pid, _ := parseAPIPID(job.PID)
	waitForJob(t, ctx, svc, pid)
	stop()

	ctx, svc, uc, _ = openServiceAt(t, dataDir, nil)
	awaitRowsOnBooks(t, ctx, svc, uc, tracks)
}
