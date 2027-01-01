package db

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestListReviewEntriesDecidedFilter(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()

	ins := func(id, status string, createdNS int64) {
		t.Helper()
		if err := d.InsertReviewEntry(ctx, ReviewEntry{
			ID: id, Kind: "import", Status: status, MediaType: "music",
			Origin: "upload", CreatedAtNS: createdNS,
		}); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}

	// Decided entries are older; a head of pending entries would strand them
	// under a client-side filter, which is what the "decided" pseudo-status
	// fixes server-side.
	ins("rv-applied", "applied", 100)
	ins("rv-asis", "as-is", 200)
	ins("rv-p1", "pending", 300)
	ins("rv-p2", "pending", 400)

	got, err := d.ListReviewEntries(ctx, "decided", "", 0, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("decided count = %d, want 2 (non-pending only)", len(got))
	}
	for _, e := range got {
		if e.Status == "pending" {
			t.Fatalf("decided filter returned a pending entry: %s", e.ID)
		}
	}

	if got, err := d.ListReviewEntries(ctx, "pending", "", 0, "", 50); err != nil || len(got) != 2 {
		t.Fatalf("pending count = %d (err %v), want 2", len(got), err)
	}
	if got, err := d.ListReviewEntries(ctx, "", "", 0, "", 50); err != nil || len(got) != 4 {
		t.Fatalf("unfiltered count = %d (err %v), want 4", len(got), err)
	}
}

// The stats count what the queue lists: an uploader's own entries, or
// every entry for the unscoped read, with decided covering every status
// but pending.
func TestReviewStatsScopedToUploader(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	for i, e := range []struct{ id, status, by string }{
		{"rv-a1", "applied", "us-a"},
		{"rv-a2", "skipped", "us-a"},
		{"rv-a3", "pending", "us-a"},
		{"rv-b1", "discarded", "us-b"},
		{"rv-b2", "pending", "us-b"},
		{"rv-scan", "pending", ""},
	} {
		if err := d.InsertReviewEntry(ctx, ReviewEntry{
			ID: e.id, Kind: "import", Status: e.status, MediaType: "music",
			Origin: "upload", UploadedBy: e.by, CreatedAtNS: int64(i + 1),
		}); err != nil {
			t.Fatalf("insert %s: %v", e.id, err)
		}
	}
	for _, c := range []struct {
		uploader                  string
		pending, decided, applied int
	}{{"", 3, 3, 1}, {"us-a", 1, 2, 1}, {"us-b", 1, 1, 0}, {"us-c", 0, 0, 0}} {
		s, err := d.ReviewStatsNow(ctx, c.uploader)
		if err != nil {
			t.Fatal(err)
		}
		if s.Pending != c.pending || s.Decided != c.decided || s.Applied != c.applied {
			t.Fatalf("stats for %q = %+v, want pending %d, decided %d, applied %d",
				c.uploader, s, c.pending, c.decided, c.applied)
		}
	}
}

// An entry goes back to waiting with its upload or not at all: the file staged
// for good, the item it was still named, the source's video waiting on it again,
// and the search the decision had cut short queued.
func TestAnEntryIsTakenBackWithItsUploads(t *testing.T) {
	t.Parallel()
	d, ctx := openTwoUsersTest(t), t.Context()
	e := ReviewEntry{ID: "rv-1", Kind: "import", Status: "as-is", MediaType: "music", Origin: "acquisition", ArtRef: "tr-1"}
	if err := d.InsertReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
	was := Upload{ID: "up-1", UserID: "us-1", FileName: "a.mp3", State: "imported", StagingPath: "/old/a.mp3", ReviewEntryID: "rv-1", ItemPID: "IT1", ExpiresAtNS: 5}
	if err := d.InsertUpload(ctx, was); err != nil {
		t.Fatal(err)
	}
	if err := d.PutPlaylistSourceMapPending(ctx, "youtube", "vid", "us-1", "up-1", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CompletePlaylistSourceMap(ctx, "up-1", "IT1", "audio", 2); err != nil {
		t.Fatal(err)
	}
	state := func() (ReviewEntry, Upload, PlaylistSourceMapRow) {
		t.Helper()
		entry, err := d.ReviewEntryByID(ctx, "rv-1")
		if err != nil {
			t.Fatal(err)
		}
		up, err := d.UploadByID(ctx, "up-1")
		if err != nil {
			t.Fatal(err)
		}
		rows, err := d.PlaylistSourceMapFor(ctx, "youtube", []string{"vid"})
		if err != nil || len(rows["vid"]) != 1 {
			t.Fatalf("source map = %v (%v)", rows, err)
		}
		return entry, up, rows["vid"][0]
	}
	e.Status, e.Identifying, e.ArtRef = "pending", true, "entry:abc"
	back := map[string]string{"up-1": "/new/a.mp3"}
	if _, err := d.Writer().ExecContext(ctx, `CREATE TRIGGER full BEFORE UPDATE ON review_entries BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if err := d.ReturnReviewEntry(ctx, e, back); err == nil {
		t.Fatal("the entry was taken back, want its write to fail")
	}
	if entry, up, row := state(); entry.Status != "as-is" || up.State != "imported" || up.ExpiresAtNS != 5 || row.ItemPID != "IT1" {
		t.Errorf("after the failed write: %s, %+v, %+v; want all as it was", entry.Status, up, row)
	}
	if _, err := d.Writer().ExecContext(ctx, `DROP TRIGGER full`); err != nil {
		t.Fatal(err)
	}
	if err := d.ReturnReviewEntry(ctx, e, back); err != nil {
		t.Fatal(err)
	}
	entry, up, row := state()
	if entry.Status != "pending" || !entry.Identifying || entry.ArtRef != "entry:abc" {
		t.Errorf("entry = %+v, want it waiting with its own picture", entry)
	}
	if up.State != "staged" || up.StagingPath != "/new/a.mp3" || up.ExpiresAtNS != 0 || up.ItemPID != "IT1" {
		t.Errorf("upload = %+v, want it staged for good, naming its item", up)
	}
	if row.ItemPID != "" || row.Essence != "audio" {
		t.Errorf("source row = %+v, want no item and its audio kept", row)
	}
	if jobs, err := d.MatchJobs(ctx, []string{"rv-1"}); err != nil || len(jobs) != 1 {
		t.Errorf("jobs = %v (%v), want the search queued", jobs, err)
	}
}

// What was taken back is counted off the marks a decision's undo leaves,
// whatever the entry reads now, and kept through its later writes.
func TestReviewStatsCountDecisionsTakenBack(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	for i, e := range []ReviewEntry{
		{ID: "rv-skipped", Status: "skipped", Undone: true},
		{ID: "rv-waits", Status: "pending", Undone: true, AutoUndone: true},
		{ID: "rv-again", Status: "pending", Undone: true, AutoUndone: true},
		{ID: "rv-reopened", Status: "pending"},
		{ID: "rv-auto", Status: "auto-applied", Auto: true},
	} {
		e.Kind, e.MediaType, e.Origin, e.CreatedAtNS = "match", "music", "scan", int64(i+1)
		if err := d.InsertReviewEntry(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	again, err := d.ReviewEntryByID(ctx, "rv-again")
	if err != nil || !again.Undone || !again.AutoUndone {
		t.Fatalf("stored = %+v (%v), want both marks", again, err)
	}
	again.Status = "applied"
	if err := d.UpdateReviewEntry(ctx, again); err != nil {
		t.Fatal(err)
	}
	s, err := d.ReviewStatsNow(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if s.Reverted != 3 || s.RevertedAutoApplied != 2 || s.AutoApplied != 1 || s.Applied != 1 || s.Pending != 2 || s.Decided != 3 {
		t.Errorf("stats = %+v, want three taken back, two of them the matcher's", s)
	}
}

// A finished identify job leaves the queue, unless a new search queued
// its entry again after the run wrote its result: then the job stays,
// lease released, so the new search runs.
func TestCompleteMatchKeepsTheJobOfANewSearch(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	e := ReviewEntry{ID: "rv-1", Kind: "import", Status: "pending", MediaType: "music",
		Identifying: true, Payload: "{}", CreatedAtNS: 1}
	if err := d.InsertReviewEntryLinked(ctx, e, nil); err != nil {
		t.Fatal(err)
	}
	lease := func() MatchQueueRow {
		t.Helper()
		row, err := d.LeaseMatch(ctx, 10, 1000, 5, MatchBackground)
		if err != nil {
			t.Fatalf("leasing: %v", err)
		}
		return row
	}
	row := lease()
	// The run writes its result, then a new search lands before the run
	// completes.
	e.Identifying = false
	if ok, err := d.UpdateIdentifyResult(ctx, e, "{}"); err != nil || !ok {
		t.Fatalf("the run's write = %v, %v", ok, err)
	}
	e.Identifying, e.Payload = true, `{"override":{"title":"x"}}`
	if err := d.ReidentifyReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := d.CompleteMatch(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	again := lease()
	if again.ID != row.ID {
		t.Fatalf("leased job %d, want the kept job %d", again.ID, row.ID)
	}
	e.Identifying = false
	if ok, err := d.UpdateIdentifyResult(ctx, e, e.Payload); err != nil || !ok {
		t.Fatalf("the new run's write = %v, %v", ok, err)
	}
	if err := d.CompleteMatch(ctx, again.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LeaseMatch(ctx, 10, 1000, 5, MatchBackground); err != ErrNotFound {
		t.Fatalf("lease after the new run completed = %v, want an empty queue", err)
	}
}

// A new search that cannot queue its job leaves the entry as it was:
// an entry marked identifying with no job never stops spinning.
func TestReidentifyReviewEntryIsAllOrNothing(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	e := ReviewEntry{ID: "rv-1", Kind: "import", Status: "pending", MediaType: "music", Payload: "{}", CreatedAtNS: 1}
	if err := d.InsertReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Writer().ExecContext(ctx, `CREATE TRIGGER refuse BEFORE INSERT ON match_queue BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	e.Identifying = true
	if err := d.ReidentifyReviewEntry(ctx, e); err == nil {
		t.Fatal("the new search stood with its job refused")
	}
	got, err := d.ReviewEntryByID(ctx, e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Identifying {
		t.Error("the entry is identifying with no job queued")
	}
}

// An entry's picture reference is written by its owners alone: a
// whole-row update from a read taken before a swap, or a new search's,
// leaves the swapped reference standing, the art-owning update and the
// swap write it, and a swap from a reference no longer held writes
// nothing.
func TestOnlyThePictureOwnersWriteItsReference(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	e := ReviewEntry{ID: "rv-1", Kind: "import", Status: "pending", MediaType: "music", Payload: "{}",
		CreatedAtNS: 1, ArtRef: "pending"}
	if err := d.InsertReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
	read, err := d.ReviewEntryByID(ctx, e.ID)
	if err != nil {
		t.Fatal(err)
	}
	ref := func() string {
		t.Helper()
		got, err := d.ReviewEntryByID(ctx, e.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.ArtRef
	}
	if ok, err := d.SwapReviewEntryArt(ctx, e.ID, "pending", "entry:abc"); err != nil || !ok {
		t.Fatalf("swap = %v %v, want it to stand", ok, err)
	}
	read.Identifying = false
	if err := d.UpdateReviewEntry(ctx, read); err != nil {
		t.Fatal(err)
	}
	if err := d.ReidentifyReviewEntry(ctx, read); err != nil {
		t.Fatal(err)
	}
	if got := ref(); got != "entry:abc" {
		t.Errorf("after whole-row updates from an earlier read, art_ref = %q, want the swap's", got)
	}
	if ok, err := d.SwapReviewEntryArt(ctx, e.ID, "pending", ""); err != nil || ok {
		t.Errorf("a swap from a reference gone = %v %v, want it refused", ok, err)
	}
	read.ArtRef = "tr-01ABC"
	if err := d.UpdateReviewEntryArt(ctx, read); err != nil {
		t.Fatal(err)
	}
	if got := ref(); got != "tr-01ABC" {
		t.Errorf("after the art-owning update, art_ref = %q, want its own", got)
	}
}

// The entries a restart reads pictures for are the pending and skipped
// imports still naming the reference, oldest first.
func TestReviewEntriesWithArtListsUndecidedImports(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	for i, e := range []ReviewEntry{
		{ID: "rv-skip", Kind: "import", Status: "skipped", ArtRef: "pending"},
		{ID: "rv-open", Kind: "import", Status: "pending", ArtRef: "pending"},
		{ID: "rv-done", Kind: "import", Status: "as-is", ArtRef: "pending"},
		{ID: "rv-scan", Kind: "match", Status: "pending", ArtRef: "pending"},
		{ID: "rv-held", Kind: "import", Status: "pending", ArtRef: "entry:abc"},
	} {
		e.MediaType, e.Payload, e.CreatedAtNS = "music", "{}", int64(i+1)
		if err := d.InsertReviewEntry(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := d.ReviewEntriesWithArt(ctx, "pending")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"rv-skip", "rv-open"}; !slices.Equal(got, want) {
		t.Errorf("entries = %v, want %v", got, want)
	}
}

// The cover store reads what pending entries name a page at a time,
// newest first: each candidate's release, group and front word as the
// payload holds them, an entry with no candidates or a payload that does
// not parse as one row with none, and decided entries not at all.
func TestListPendingCandidatesPagesNewestFirst(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	ins := func(id, status, by string, identifying bool, createdNS int64, payload string) {
		t.Helper()
		if err := d.InsertReviewEntry(ctx, ReviewEntry{
			ID: id, Kind: "import", Status: status, MediaType: "music", Origin: "upload",
			UploadedBy: by, Identifying: identifying, CreatedAtNS: createdNS, Payload: payload,
		}); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	ins("rv-old", "pending", "us-a", false, 100, `{"tracks":[],"candidates":[
		{"mbid":"r1","releaseGroupMbid":"g1","front":false,"pairings":[]},
		{"mbid":"r2","pairings":[]},
		{"mbid":"r3","releaseGroupMbid":"g3","front":true}]}`)
	ins("rv-none", "pending", "", true, 200, `{"tracks":[],"candidates":[]}`)
	ins("rv-broken", "pending", "", false, 300, `not json`)
	ins("rv-decided", "applied", "", false, 350, `{"candidates":[{"mbid":"r9"}]}`)
	ins("rv-new", "pending", "us-b", false, 400, `{"candidates":[{"mbid":"r4","releaseGroupMbid":"g4"}]}`)

	first, err := d.ListPendingCandidates(ctx, 0, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || first[0].ID != "rv-new" || first[1].ID != "rv-broken" {
		t.Fatalf("first page = %+v, want rv-new then rv-broken", first)
	}
	if c := first[0].Candidates; len(c) != 1 || c[0].MBID != "r4" || c[0].ReleaseGroupMBID != "g4" || c[0].Front != nil {
		t.Errorf("rv-new candidates = %+v", c)
	}
	if first[0].UploadedBy != "us-b" || first[0].CreatedAtNS != 400 || first[0].Identifying {
		t.Errorf("rv-new = %+v", first[0])
	}
	if len(first[1].Candidates) != 0 {
		t.Errorf("an unreadable payload named %+v", first[1].Candidates)
	}
	last := first[len(first)-1]
	second, err := d.ListPendingCandidates(ctx, last.CreatedAtNS, last.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 2 || second[0].ID != "rv-none" || second[1].ID != "rv-old" {
		t.Fatalf("second page = %+v, want rv-none then rv-old", second)
	}
	if !second[0].Identifying || len(second[0].Candidates) != 0 {
		t.Errorf("rv-none = %+v", second[0])
	}
	old := second[1].Candidates
	if len(old) != 3 || old[0].MBID != "r1" || old[1].MBID != "r2" || old[2].MBID != "r3" {
		t.Fatalf("rv-old candidates = %+v, want r1 r2 r3 in payload order", old)
	}
	if old[0].ReleaseGroupMBID != "g1" || old[0].Front == nil || *old[0].Front {
		t.Errorf("r1 = %+v, want group g1 and front false", old[0])
	}
	if old[1].ReleaseGroupMBID != "" || old[1].Front != nil {
		t.Errorf("r2 = %+v, want no group and no front word", old[1])
	}
	if old[2].Front == nil || !*old[2].Front {
		t.Errorf("r3 = %+v, want front true", old[2])
	}
	if rest, err := d.ListPendingCandidates(ctx, second[1].CreatedAtNS, second[1].ID, 2); err != nil || len(rest) != 0 {
		t.Fatalf("past the last page = %+v (err %v), want none", rest, err)
	}
}

// identifyingEntry stores a pending entry queued to identify.
func identifyingEntry(t *testing.T, d *DB, id string) ReviewEntry {
	t.Helper()
	e := ReviewEntry{ID: id, Kind: "import", Status: "pending", MediaType: "music", Origin: "acquire",
		UploadedBy: "us-1", Identifying: true, Payload: "{}", CreatedAtNS: 1}
	if err := d.InsertReviewEntryLinked(context.Background(), e, nil); err != nil {
		t.Fatal(err)
	}
	return e
}

// matchAttempts reads an identify job's charged attempts.
func matchAttempts(t *testing.T, d *DB, id int64) int {
	t.Helper()
	var n int
	if err := d.Reader().QueryRowContext(context.Background(),
		`SELECT attempts FROM match_queue WHERE id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// An attempt is charged as its job is leased, so one that never reports
// back (a panic, a killed process) still counts. A failure charges
// nothing more; a stale run's rearm owes nothing.
func TestLeaseMatchChargesTheAttempt(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	identifyingEntry(t, d, "rv-1")
	row, err := d.LeaseMatch(ctx, 10, 1000, 5, MatchBackground)
	if err != nil {
		t.Fatal(err)
	}
	if row.Attempts != 1 || matchAttempts(t, d, row.ID) != 1 {
		t.Fatalf("after the first lease attempts = %d returned, %d stored; want 1 and 1", row.Attempts, matchAttempts(t, d, row.ID))
	}
	if held, err := d.FailMatch(ctx, row.ID, row.Attempts, "refused", 20); err != nil || !held {
		t.Fatalf("the failure = %v, %v; want it recorded", held, err)
	}
	if n := matchAttempts(t, d, row.ID); n != 1 {
		t.Fatalf("after a failure attempts = %d, want the lease's 1 alone", n)
	}
	row, err = d.LeaseMatch(ctx, 30, 1000, 5, MatchBackground)
	if err != nil || row.Attempts != 2 {
		t.Fatalf("the second lease = %+v, %v; want attempt 2", row, err)
	}
	if err := d.RearmMatch(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if n := matchAttempts(t, d, row.ID); n != 0 {
		t.Fatalf("after a rearm attempts = %d, want 0", n)
	}
}

// A job out of attempts leaves the queue and closes its entry as
// exhausted in one write, unless its last attempt still holds the lease.
func TestExhaustMatchesClosesTheEntryWithItsJob(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	identifyingEntry(t, d, "rv-done")
	identifyingEntry(t, d, "rv-live")
	if _, err := d.Writer().ExecContext(ctx, `UPDATE match_queue SET attempts = 5, last_error = 'refused',
		lease_until_ns = CASE entry_id WHEN 'rv-live' THEN 500 ELSE 0 END`); err != nil {
		t.Fatal(err)
	}
	got, err := d.ExhaustMatches(ctx, 100, 5)
	if err != nil {
		t.Fatal(err)
	}
	want := []ExhaustedMatch{{EntryID: "rv-done", LastError: "refused", UploadedBy: "us-1", Origin: "acquire"}}
	if !slices.Equal(got, want) {
		t.Fatalf("exhausted = %+v, want %+v", got, want)
	}
	jobs := func(id string) int {
		t.Helper()
		var n int
		if err := d.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM match_queue WHERE entry_id = ?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	done, err := d.ReviewEntryByID(ctx, "rv-done")
	if err != nil {
		t.Fatal(err)
	}
	if jobs("rv-done") != 0 || done.Identifying || done.IdentifyFailure != IdentifyExhausted {
		t.Errorf("exhausted entry: %d jobs, identifying %v, failure %q; want none, false, exhausted",
			jobs("rv-done"), done.Identifying, done.IdentifyFailure)
	}
	live, err := d.ReviewEntryByID(ctx, "rv-live")
	if err != nil {
		t.Fatal(err)
	}
	if jobs("rv-live") != 1 || !live.Identifying || live.IdentifyFailure != "" {
		t.Errorf("entry whose last attempt runs: %d jobs, identifying %v, failure %q; want its job kept and identifying",
			jobs("rv-live"), live.Identifying, live.IdentifyFailure)
	}
}

// Exhaustion that cannot close the entry drops no job: an entry marked
// identifying with no job never stops spinning.
func TestExhaustMatchesIsAllOrNothing(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	identifyingEntry(t, d, "rv-1")
	for _, q := range []string{
		`UPDATE match_queue SET attempts = 5`,
		`CREATE TRIGGER refuse BEFORE UPDATE ON review_entries BEGIN SELECT RAISE(ABORT, 'refused'); END`,
	} {
		if _, err := d.Writer().ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.ExhaustMatches(ctx, 100, 5); err == nil {
		t.Fatal("exhaustion stood with its entry's write refused")
	}
	var n int
	if err := d.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM match_queue`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("jobs left = %d (%v), want the job kept", n, err)
	}
}

// The reason an identification gave up stays through a decision and goes
// when a new search starts.
func TestANewSearchClearsTheIdentifyFailure(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	identifyingEntry(t, d, "rv-1")
	if _, err := d.Writer().ExecContext(ctx, `UPDATE match_queue SET attempts = 5`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExhaustMatches(ctx, 100, 5); err != nil {
		t.Fatal(err)
	}
	read := func() ReviewEntry {
		t.Helper()
		e, err := d.ReviewEntryByID(ctx, "rv-1")
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := read()
	e.Status = "skipped"
	if err := d.UpdateReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
	if got := read().IdentifyFailure; got != IdentifyExhausted {
		t.Fatalf("after a decision the failure = %q, want it kept", got)
	}
	e = read()
	e.Status, e.Identifying = "pending", true
	if err := d.ReidentifyReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
	if got := read().IdentifyFailure; got != "" {
		t.Fatalf("after a new search the failure = %q, want it cleared", got)
	}
}

// Starting the match worker releases every lease: one process owns the
// queue, so a lease standing then was a run a stop or a crash cut, whose
// attempt stays charged.
func TestReleaseMatchLeasesFreesACutRun(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	identifyingEntry(t, d, "rv-1")
	row, err := d.LeaseMatch(ctx, 10, 1000, 5, MatchBackground)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.ReleaseMatchLeases(ctx); err != nil {
		t.Fatal(err)
	}
	again, err := d.LeaseMatch(ctx, 20, 1000, 5, MatchBackground)
	if err != nil || again.ID != row.ID || again.Attempts != 2 {
		t.Fatalf("lease after the release = %+v, %v; want the cut job again at attempt 2", again, err)
	}
}

// entryOfOrigin stores a pending entry of the given origin, queued to identify.
func entryOfOrigin(t *testing.T, d *DB, id, origin string) {
	t.Helper()
	e := ReviewEntry{ID: id, Kind: "import", Status: "pending", MediaType: "music", Origin: origin,
		Identifying: true, Payload: "{}", CreatedAtNS: 1}
	if err := d.InsertReviewEntryLinked(context.Background(), e, nil); err != nil {
		t.Fatal(err)
	}
}

// leaseOrder leases until the queue is idle and lists the entries in order.
func leaseOrder(t *testing.T, d *DB) []string {
	t.Helper()
	var got []string
	for {
		row, err := d.LeaseMatch(context.Background(), 10, 1000, 5, MatchBackground)
		if errors.Is(err, ErrNotFound) {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, row.EntryID)
	}
}

// A download, an upload or a rematch queued behind a scan's backlog is
// leased first; the scan's jobs follow in age order.
func TestLeaseMatchTakesInteractiveWorkFirst(t *testing.T) {
	d := openTest(t)
	entryOfOrigin(t, d, "scan-1", "scan")
	entryOfOrigin(t, d, "rematch-1", "rematch")
	entryOfOrigin(t, d, "scan-2", "scan")
	entryOfOrigin(t, d, "dl-1", "acquisition")
	entryOfOrigin(t, d, "up-1", "upload")
	want := []string{"rematch-1", "dl-1", "up-1", "scan-1", "scan-2"}
	if got := leaseOrder(t, d); !slices.Equal(got, want) {
		t.Fatalf("lease order = %v, want %v", got, want)
	}
}

// A re-queue never demotes a job a person asked for, and a typed search
// promotes a scan's queued job.
func TestEnqueueMatchKeepsTheSmallerPriority(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	entryOfOrigin(t, d, "scan-1", "scan")
	entryOfOrigin(t, d, "dl-1", "acquisition")
	entryOfOrigin(t, d, "scan-2", "scan")
	// The scan re-queues the download as background work.
	if err := enqueueMatch(ctx, d.w, "dl-1", MatchBackground); err != nil {
		t.Fatal(err)
	}
	// A person searches again on scan-2's entry.
	e, err := d.ReviewEntryByID(ctx, "scan-2")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.ReidentifyReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
	want := []string{"dl-1", "scan-2", "scan-1"}
	if got := leaseOrder(t, d); !slices.Equal(got, want) {
		t.Fatalf("lease order = %v, want %v", got, want)
	}
}

// Leased and backed-off rows are skipped whatever their priority.
func TestLeaseMatchSkipsLeasedAndBackedOffInteractiveRows(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	entryOfOrigin(t, d, "dl-leased", "acquisition")
	entryOfOrigin(t, d, "dl-backoff", "acquisition")
	entryOfOrigin(t, d, "scan-1", "scan")
	if _, err := d.Writer().ExecContext(ctx, `UPDATE match_queue SET
		lease_until_ns = CASE entry_id WHEN 'dl-leased' THEN 5000 ELSE 0 END,
		next_at_ns = CASE entry_id WHEN 'dl-backoff' THEN 5000 ELSE 0 END`); err != nil {
		t.Fatal(err)
	}
	if got := leaseOrder(t, d); !slices.Equal(got, []string{"scan-1"}) {
		t.Fatalf("lease order = %v, want only scan-1", got)
	}
}

// An identify run's fingerprints land only on the payload it read: a
// search typed meanwhile is not overwritten.
func TestSwapReviewPayloadWritesOnlyOverWhatWasRead(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	e := ReviewEntry{ID: "rv-1", Kind: "import", Status: "pending", MediaType: "music",
		Identifying: true, Payload: `{"tracks":[{}]}`, CreatedAtNS: 1}
	if err := d.InsertReviewEntryLinked(ctx, e, nil); err != nil {
		t.Fatal(err)
	}
	printed := `{"tracks":[{"fingerprint":"AQAA"}]}`
	if ok, err := d.SwapReviewPayload(ctx, e.ID, e.Payload, printed); err != nil || !ok {
		t.Fatalf("the swap over the payload read = %v, %v", ok, err)
	}
	typed := `{"tracks":[{}],"override":{"title":"x"}}`
	e.Payload = typed
	if err := d.ReidentifyReviewEntry(ctx, e); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.SwapReviewPayload(ctx, e.ID, printed, printed+" "); err != nil || ok {
		t.Fatalf("the swap over a moved payload = %v, %v; want it refused", ok, err)
	}
	if got, err := d.ReviewEntryByID(ctx, e.ID); err != nil || got.Payload != typed {
		t.Fatalf("payload %q, %v; want the typed search's", got.Payload, err)
	}
}

// Only the approvals that stand are asked what they replaced, the newest
// first, and of one release where it is named.
func TestApprovalSnapshotsAreThoseThatStand(t *testing.T) {
	t.Parallel()
	d := openTest(t)
	ctx := t.Context()
	for i, e := range []struct{ id, status, applied, snapshot string }{
		{"first", "applied", "r1", `{"pid":"AL1"}`},
		{"second", "auto-applied", "r2", `{"pid":"AL1","n":2}`},
		{"other", "applied", "r1", `{"pid":"AL2"}`},
		{"skipped", "skipped", "r1", `{"pid":"AL1"}`},
		{"stopped", "pending", "", `{"pid":"AL1"}`},
		{"own", "applied", "r1", `{"pid":"AL1"}`},
	} {
		if err := d.InsertReviewEntry(ctx, ReviewEntry{
			ID: e.id, Kind: "rematch", Status: e.status, MediaType: "music", Origin: "rematch",
			AppliedMBID: e.applied, Snapshot: e.snapshot, DecidedAtNS: int64(i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for release, want := range map[string][]string{
		"":   {`{"pid":"AL1","n":2}`, `{"pid":"AL1"}`},
		"r1": {`{"pid":"AL1"}`},
		"r3": nil,
	} {
		got, err := d.ApprovalSnapshots(ctx, "own", release, "AL1")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("of release %q: %q, want %q", release, got, want)
		}
	}
}

// An item is approved to a release by the newest decision over it that stands.
func TestApprovedTo(t *testing.T) {
	t.Parallel()
	d := openTest(t)
	ctx := t.Context()
	for i, e := range []struct{ id, status, applied, snapshot string }{
		{"one", "applied", "r1", `{"items":{"A":{},"B":{}}}`},
		{"elsewhere", "auto-applied", "r2", `{"items":{"B":{}},"stood":[{"items":["A"]}]}`},
		{"stopped", "pending", "", `{"items":{"A":{}}}`},
		{"skipped", "skipped", "r1", `{"tags":{"C":{}}}`},
		{"kept", "applied", "r1", `{"tags":{"D":{}}}`},
		{"named", "as-is", "", `{"artists":{"D":{}}}`},
		{"own", "applied", "r1", `{"items":{"E":{}}}`},
	} {
		if err := d.InsertReviewEntry(ctx, ReviewEntry{
			ID: e.id, Kind: "rematch", Status: e.status, MediaType: "music", Origin: "rematch",
			AppliedMBID: e.applied, Snapshot: e.snapshot, DecidedAtNS: int64(i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		pid, release string
		want         bool
	}{
		{"A", "r1", true}, {"A", "r2", false}, {"B", "r1", false}, {"B", "r2", true}, {"C", "r1", false}, {"D", "r1", false}, {"E", "r1", false},
	} {
		if got, err := d.ApprovedTo(ctx, "own", c.release, c.pid); err != nil || got != c.want {
			t.Errorf("%s approved to %s = %t (%v), want %t", c.pid, c.release, got, err, c.want)
		}
	}
}

// Of the pending entries, only those a decision stopped on answer, each with
// what it had recorded.
func TestStoppedDecisions(t *testing.T) {
	t.Parallel()
	d := openTest(t)
	ctx := t.Context()
	for i, e := range []struct{ id, status, snapshot string }{
		{"stopped", "pending", `{"n":1}`},
		{"later", "pending", `{"n":2}`},
		{"waiting", "pending", ""},
		{"own", "pending", `{"n":3}`},
		{"stands", "auto-applied", `{"n":4}`},
		{"skipped", "skipped", `{"n":5}`},
	} {
		if err := d.InsertReviewEntry(ctx, ReviewEntry{
			ID: e.id, Kind: "rematch", Status: e.status, MediaType: "music", Origin: "rematch",
			Snapshot: e.snapshot, CreatedAtNS: int64(i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	stopped, err := d.StoppedDecisions(ctx, "own")
	if want := []StoredSnapshot{{"later", `{"n":2}`}, {"stopped", `{"n":1}`}}; err != nil || !slices.Equal(stopped, want) {
		t.Errorf("stopped = %v (%v), want %v", stopped, err, want)
	}
}

// A later decision is in the way of an older one's undo where it stands, came
// after it, and holds a before-state of one of its tracks.
func TestALaterDecisionOverTheSameTracks(t *testing.T) {
	t.Parallel()
	const over = `{"items":{"a":{}},"asTyped":true}`
	for _, tc := range []struct {
		name, status, snapshot string
		at                     int64
		want                   bool
	}{
		{"an approval", "applied", over, 3, true},
		{"one applied by itself", "auto-applied", over, 3, true},
		{"a suggested name", "as-is", over, 3, true},
		{"an unofficial mark", "unofficial", `{"items":null,"tags":{"a":{"RELEASESTATUS":{}}}}`, 3, true},
		{"artists alone", "applied", `{"items":{},"artists":{"b":{}}}`, 3, true},
		{"one skipped", "skipped", over, 3, false},
		{"one that stopped", "pending", over, 0, false},
		{"one made before", "applied", over, 1, false},
		{"one that wrote nothing", "as-is", "", 3, false},
		{"other tracks", "applied", `{"items":{"c":{}}}`, 3, false},
		{"a track it only names", "applied", `{"items":{"c":{}},"credited":{"a":{}},"left":[{"items":["a"]}]}`, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := openTest(t)
			for _, e := range []ReviewEntry{
				{ID: "own", Status: "applied", Snapshot: `{"items":{"a":{},"b":{}}}`, DecidedAtNS: 2},
				{ID: "other", Status: tc.status, Snapshot: tc.snapshot, DecidedAtNS: tc.at},
			} {
				e.Kind, e.MediaType, e.Origin = "rematch", "music", "rematch"
				if err := d.InsertReviewEntry(t.Context(), e); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := d.LaterDecision(t.Context(), "own", 2, []string{"a", "b"}); err != nil || got != tc.want {
				t.Errorf("later = %v (%v), want %v", got, err, tc.want)
			}
		})
	}
}
