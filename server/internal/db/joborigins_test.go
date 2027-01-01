package db

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// An origin stays while its job is settled, so a fix still reads as
// running through its re-check, and one process settles it once. A
// settle cut short by a stop is taken over by the next process, even one
// whose clock reads earlier than the claim.
func TestJobOriginClaimHoldsUntilSettled(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	for _, o := range []JobOrigin{
		{PID: "fix", UserID: "u1", Rule: "missing-lyrics", CreatedAtNS: 1},
		{PID: "scan", UserID: "u1", CreatedAtNS: 2},
	} {
		if err := d.InsertJobOrigin(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if o, err := d.ClaimJobOrigin(ctx, "fix", 100); err != nil || o.Rule != "missing-lyrics" || o.UserID != "u1" {
		t.Fatalf("claim = %+v (%v), want the fix's origin", o, err)
	}
	if _, err := d.ClaimJobOrigin(ctx, "fix", 101); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a second claim in the same process = %v, want ErrNotFound", err)
	}
	if rules, err := d.JobOriginRules(ctx); err != nil || !slices.Equal(rules, []string{"missing-lyrics"}) {
		t.Fatalf("rules while settling = %v (%v), want the fix's", rules, err)
	}
	if err := d.ReleaseJobOriginClaims(ctx); err != nil {
		t.Fatal(err)
	}
	if o, err := d.ClaimJobOrigin(ctx, "fix", 50); err != nil || o.PID != "fix" {
		t.Fatalf("claim by the next process = %+v (%v), want it taken over", o, err)
	}
	if rule, err := d.DeleteJobOrigin(ctx, "fix"); err != nil || rule != "missing-lyrics" {
		t.Fatalf("delete = %q (%v), want the fix's rule", rule, err)
	}
	if _, err := d.DeleteJobOrigin(ctx, "fix"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a second delete = %v, want ErrNotFound", err)
	}
	if rules, err := d.JobOriginRules(ctx); err != nil || len(rules) != 0 {
		t.Fatalf("rules once settled = %v (%v), want none", rules, err)
	}
	if left, err := d.JobOrigins(ctx); err != nil || len(left) != 1 || left[0].PID != "scan" {
		t.Fatalf("origins = %+v (%v), want the scan's alone", left, err)
	}
}

// A health fix task goes in only while its rule is not being fixed, by a
// task or a pass, in one statement: two requests cannot both get in.
func TestInsertHealthFixTaskOnlyOncePerRule(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	task := func(id, rule string) ToolTask {
		return ToolTask{ID: id, Type: "health-fix", State: "queued", Params: `{"rule":"` + rule + `"}`, ResultPIDs: "[]", CreatedAtNS: 1}
	}
	if ok, err := d.InsertHealthFixTask(ctx, task("tk-1", "write-unsynced"), "write-unsynced"); err != nil || !ok {
		t.Fatalf("first = (%v, %v), want inserted", ok, err)
	}
	if ok, err := d.InsertHealthFixTask(ctx, task("tk-2", "write-unsynced"), "write-unsynced"); err != nil || ok {
		t.Fatalf("second = (%v, %v), want refused", ok, err)
	}
	if err := d.InsertJobOrigin(ctx, JobOrigin{PID: "jb-1", UserID: "u1", Rule: "missing-lyrics", CreatedAtNS: 1}); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.InsertHealthFixTask(ctx, task("tk-3", "missing-lyrics"), "missing-lyrics"); err != nil || ok {
		t.Fatalf("while a pass fixes it = (%v, %v), want refused", ok, err)
	}
	if ok, err := d.InsertHealthFixTask(ctx, task("tk-4", "path-mismatch"), "path-mismatch"); err != nil || !ok {
		t.Fatalf("another rule = (%v, %v), want inserted", ok, err)
	}
}

// Reading an origin leaves it for the job's end to claim.
func TestJobOriginGetDoesNotClaim(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	if _, err := d.JobOriginGet(ctx, "jb"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("absent origin = %v, want not found", err)
	}
	if err := d.InsertJobOrigin(ctx, JobOrigin{PID: "jb", UserID: "us-1", CreatedAtNS: 5}); err != nil {
		t.Fatal(err)
	}
	if o, err := d.JobOriginGet(ctx, "jb"); err != nil || o.UserID != "us-1" || o.CreatedAtNS != 5 {
		t.Fatalf("origin = %+v (%v), want us-1's", o, err)
	}
	if _, err := d.ClaimJobOrigin(ctx, "jb", 10); err != nil {
		t.Fatalf("claiming after a read: %v", err)
	}
}

// A cancel asked of a job is kept on its origin until the origin goes, and
// read by every claim of it, a later process's included.
func TestJobOriginCancelAskedRidesTheClaim(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	for _, pid := range []string{"asked", "plain"} {
		if err := d.InsertJobOrigin(ctx, JobOrigin{PID: pid, UserID: "u1", CreatedAtNS: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.AskJobOriginCancel(ctx, "asked"); err != nil {
		t.Fatal(err)
	}
	if err := d.AskJobOriginCancel(ctx, "none"); err != nil {
		t.Fatalf("asking the cancel of a job with no origin = %v, want nothing to record", err)
	}
	if o, err := d.JobOriginGet(ctx, "asked"); err != nil || !o.CancelAsked {
		t.Fatalf("read = %+v (%v), want the cancel recorded", o, err)
	}
	listed, err := d.JobOrigins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range listed {
		if want := o.PID == "asked"; o.CancelAsked != want {
			t.Fatalf("listed %s CancelAsked = %v, want %v", o.PID, o.CancelAsked, want)
		}
	}
	for range 2 {
		if o, err := d.ClaimJobOrigin(ctx, "asked", 100); err != nil || !o.CancelAsked {
			t.Fatalf("claim = %+v (%v), want the cancel recorded", o, err)
		}
		if o, err := d.ClaimJobOrigin(ctx, "plain", 100); err != nil || o.CancelAsked {
			t.Fatalf("claim = %+v (%v), want no cancel", o, err)
		}
		if err := d.ReleaseJobOriginClaims(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// A job can end, and its follow-up fail, before its starter is recorded: the
// origin of no one's that keeps the follow-up gives way to the starter's, who
// hears of the job, and never the other way round.
func TestAStarterTakesAnOriginOfNoOnes(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	nobody := JobOrigin{PID: "jb-1", CreatedAtNS: 1}
	for _, o := range []JobOrigin{nobody, {PID: "jb-1", UserID: "us-1", Detail: "{}", CreatedAtNS: 2}, nobody} {
		if err := d.InsertJobOrigin(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if o, err := d.JobOriginGet(ctx, "jb-1"); err != nil || o.UserID != "us-1" || o.Detail != "{}" {
		t.Errorf("origin = %+v (%v), want the starter's", o, err)
	}
}
