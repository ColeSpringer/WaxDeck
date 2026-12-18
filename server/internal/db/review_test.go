package db

import (
	"context"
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
		{"rv-a2", "reverted", "us-a"},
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
		row, err := d.LeaseMatch(ctx, 10, 1000, 5)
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
	if _, err := d.LeaseMatch(ctx, 10, 1000, 5); err != ErrNotFound {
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
