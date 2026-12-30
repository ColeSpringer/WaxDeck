package db

import (
	"context"
	"testing"
	"time"
)

func TestAnApprovalOwesItsTracksUntilPaidOrTakenBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openTest(t)
	for _, id := range []string{"rv-1", "rv-2"} {
		if err := d.InsertReviewEntry(ctx, ReviewEntry{ID: id, Kind: "match", Status: "pending", Payload: "{}", CreatedAtNS: 1}); err != nil {
			t.Fatal(err)
		}
	}
	owe := func(entry, item, what string, at int64) OwedLookup {
		return OwedLookup{ItemPID: item, What: what, EntryID: entry, ReleaseMBID: "rel", NextAtNS: at, CreatedAtNS: at}
	}
	apply := func(id string, owed ...OwedLookup) {
		t.Helper()
		if err := d.ApplyReviewEntry(ctx, ReviewEntry{ID: id, Kind: "match", Status: "applied", Payload: "{}", Snapshot: "was"}, owed); err != nil {
			t.Fatal(err)
		}
	}
	items := func(what string) (out []string) {
		t.Helper()
		rows, err := d.OwedLookups(ctx, what)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			out = append(out, r.EntryID+"/"+r.ItemPID)
		}
		return out
	}
	want := func(what string, want ...string) {
		t.Helper()
		got := items(what)
		if len(got) != len(want) {
			t.Fatalf("%s owed = %v, want %v", what, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s owed = %v, want %v", what, got, want)
			}
		}
	}

	apply("rv-1", owe("rv-1", "a", OwedCover, 5), owe("rv-1", "b", OwedCover, 3), owe("rv-1", "a", OwedCredits, 1))
	want(OwedCover, "rv-1/b", "rv-1/a")
	want(OwedCredits, "rv-1/a")

	// A later approval of the same track takes the wait over.
	apply("rv-2", owe("rv-2", "a", OwedCover, 9))
	want(OwedCover, "rv-1/b", "rv-2/a")
	if err := d.DropOwedLookup(ctx, OwedCover, "a", "rv-1"); err != nil {
		t.Fatal(err)
	}
	want(OwedCover, "rv-1/b", "rv-2/a")

	put := owe("rv-1", "b", OwedCover, 20)
	put.Attempts, put.LastSource = 1, "coverartarchive"
	if err := d.PutOffOwedLookup(ctx, put); err != nil {
		t.Fatal(err)
	}
	want(OwedCover, "rv-2/a", "rv-1/b")
	if rows, err := d.OwedLookupsOf(ctx, OwedCover, "rv-1", "rv-2"); err != nil || len(rows) != 2 || rows[0].Attempts != 1 || rows[0].LastSource != "coverartarchive" {
		t.Fatalf("of the entries: %+v, %v", rows, err)
	}

	if err := d.DropOwedOf(ctx, "rv-1"); err != nil {
		t.Fatal(err)
	}
	want(OwedCover, "rv-2/a")
	want(OwedCredits)
	for _, want := range []string{"rv-2", ""} {
		if entry, err := d.ForgetOwedLookup(ctx, OwedCover, "a"); err != nil || entry != want {
			t.Fatalf("forgetting = %q, %v, want %q", entry, err, want)
		}
	}
	want(OwedCover)
}

func TestAnOwedLookupHastenedIsDueNow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openTest(t)
	if err := d.InsertReviewEntry(ctx, ReviewEntry{ID: "rv-1", Kind: "match", Status: "pending", Payload: "{}", CreatedAtNS: 1}); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour).UnixNano()
	owe := func(item, what string) OwedLookup {
		return OwedLookup{ItemPID: item, What: what, EntryID: "rv-1", ReleaseMBID: "rel", Attempts: 2, NextAtNS: later, CreatedAtNS: 1}
	}
	if err := d.ApplyReviewEntry(ctx, ReviewEntry{ID: "rv-1", Kind: "match", Status: "applied", Payload: "{}"},
		[]OwedLookup{owe("a", OwedCover), owe("a", OwedCredits), owe("b", OwedCover)}); err != nil {
		t.Fatal(err)
	}
	if err := d.HastenOwedLookups(ctx, OwedCover, []string{"a", "unowed"}); err != nil {
		t.Fatal(err)
	}
	if err := d.HastenOwedLookups(ctx, OwedCover, nil); err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{OwedCover, OwedCredits} {
		rows, err := d.OwedLookups(ctx, what)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if due := r.NextAtNS <= time.Now().UnixNano(); due != (what == OwedCover && r.ItemPID == "a") || r.Attempts != 2 {
				t.Errorf("%s of %s: due %v after %d tries", what, r.ItemPID, due, r.Attempts)
			}
		}
	}
}

func TestADecidedSnapshotIsWrittenOnlyWhereItStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openTest(t)
	if err := d.InsertReviewEntry(ctx, ReviewEntry{ID: "rv-1", Kind: "match", Status: "applied", Payload: "{}", Snapshot: "one", CreatedAtNS: 1}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		was, now string
		ok       bool
	}{{"other", "two", false}, {"one", "two", true}, {"one", "three", false}} {
		if ok, err := d.SwapDecidedSnapshot(ctx, "rv-1", c.was, c.now); err != nil || ok != c.ok {
			t.Fatalf("swap %q for %q = %v, %v, want %v", c.was, c.now, ok, err, c.ok)
		}
	}
	if err := d.UpdateReviewEntry(ctx, ReviewEntry{ID: "rv-1", Kind: "match", Status: "reverted", Payload: "{}", Snapshot: "two"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.SwapDecidedSnapshot(ctx, "rv-1", "two", "four"); err != nil || ok {
		t.Fatalf("swap on a reverted entry = %v, %v, want refused", ok, err)
	}
}
