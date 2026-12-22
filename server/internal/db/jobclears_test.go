package db

import (
	"context"
	"maps"
	"slices"
	"testing"
)

func TestJobsClearedAtIsZeroUntilSet(t *testing.T) {
	d := openTwoUsersTest(t)
	ns, err := d.JobsClearedAt(context.Background(), "us-1")
	if err != nil || ns != 0 {
		t.Fatalf("JobsClearedAt before any clear = (%d, %v), want (0, nil)", ns, err)
	}
}

func TestSetJobsClearedAtKeepsOnePerAccount(t *testing.T) {
	d := openTwoUsersTest(t)
	ctx := context.Background()
	for _, set := range []struct {
		user string
		ns   int64
	}{{"us-1", 100}, {"us-1", 250}, {"us-2", 7}} {
		if err := d.SetJobsClearedAt(ctx, set.user, set.ns); err != nil {
			t.Fatal(err)
		}
	}
	for user, want := range map[string]int64{"us-1": 250, "us-2": 7} {
		if got, err := d.JobsClearedAt(ctx, user); err != nil || got != want {
			t.Errorf("%s watermark = (%d, %v), want %d", user, got, err, want)
		}
	}
}

func TestSetJobsClearedAtNeverMovesBack(t *testing.T) {
	d := openTwoUsersTest(t)
	ctx := context.Background()
	for _, ns := range []int64{250, 100} {
		if err := d.SetJobsClearedAt(ctx, "us-1", ns); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := d.JobsClearedAt(ctx, "us-1"); err != nil || got != 250 {
		t.Fatalf("watermark after an older clear landed last = (%d, %v), want 250", got, err)
	}
}

func TestJobsClearedAtGoesWithTheAccount(t *testing.T) {
	d := openTwoUsersTest(t)
	ctx := context.Background()
	if err := d.SetJobsClearedAt(ctx, "us-1", 100); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteUser(ctx, "us-1", false); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := d.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM job_clears`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("job_clears rows after the account left = (%d, %v), want 0", rows, err)
	}
}

func hidden(t *testing.T, d *DB, user string) []string {
	t.Helper()
	set, err := d.HiddenJobs(context.Background(), user)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(set))
}

func hide(t *testing.T, d *DB, user, pid string, endedNS int64) {
	t.Helper()
	if err := d.HideJob(context.Background(), user, pid, endedNS); err != nil {
		t.Fatal(err)
	}
}

func TestAHiddenJobIsTheAccountsOwn(t *testing.T) {
	d := openTwoUsersTest(t)
	hide(t, d, "us-1", "job1", 100)
	hide(t, d, "us-1", "job1", 100)
	hide(t, d, "us-2", "job2", 100)
	for user, want := range map[string][]string{"us-1": {"job1"}, "us-2": {"job2"}} {
		if got := hidden(t, d, user); !slices.Equal(got, want) {
			t.Errorf("%s hidden = %v, want %v", user, got, want)
		}
	}
}

func TestHiddenJobsGoWithTheAccount(t *testing.T) {
	d := openTwoUsersTest(t)
	ctx := context.Background()
	hide(t, d, "us-1", "job1", 100)
	if err := d.DeleteUser(ctx, "us-1", false); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := d.r.QueryRowContext(ctx, `SELECT COUNT(*) FROM job_hides`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("job_hides rows after the account left = (%d, %v), want 0", rows, err)
	}
}

// The mark hides what ended at or before it, so those hides have nothing
// left to do; a newer one still does.
func TestMovingTheMarkDropsTheHidesItCovers(t *testing.T) {
	d := openTwoUsersTest(t)
	hide(t, d, "us-1", "older", 90)
	hide(t, d, "us-1", "at", 100)
	hide(t, d, "us-1", "newer", 101)
	hide(t, d, "us-2", "other", 90)
	if err := d.SetJobsClearedAt(context.Background(), "us-1", 100); err != nil {
		t.Fatal(err)
	}
	if got, want := hidden(t, d, "us-1"), []string{"newer"}; !slices.Equal(got, want) {
		t.Errorf("hidden after the mark moved = %v, want %v", got, want)
	}
	if got, want := hidden(t, d, "us-2"), []string{"other"}; !slices.Equal(got, want) {
		t.Errorf("another account's hidden = %v, want %v", got, want)
	}
}

func TestAnOlderClearDropsHidesUpToWhereTheMarkStands(t *testing.T) {
	d := openTwoUsersTest(t)
	ctx := context.Background()
	if err := d.SetJobsClearedAt(ctx, "us-1", 250); err != nil {
		t.Fatal(err)
	}
	hide(t, d, "us-1", "covered", 200)
	hide(t, d, "us-1", "newer", 300)
	if err := d.SetJobsClearedAt(ctx, "us-1", 100); err != nil {
		t.Fatal(err)
	}
	if got, want := hidden(t, d, "us-1"), []string{"newer"}; !slices.Equal(got, want) {
		t.Errorf("hidden after an older clear landed last = %v, want %v", got, want)
	}
}
