package service

import (
	"testing"

	"github.com/colespringer/waxbin"

	wdb "github.com/colespringer/waxdeck/server/internal/db"
)

// An administrator counts everyone's tool tasks and the running catalog
// jobs, each once; a member counts their own tasks and no job.
func TestTheActiveTaskCount(t *testing.T) {
	t.Parallel()
	a := gatedLyricist("a")
	defer a.open()
	ctx, svc, admin, _ := openLyricsFixture(t, a)
	acct, err := svc.Identity.CreateAccount(ctx, AccountCreate{
		Username: "sam", Password: "correct-horse", Roles: []string{"user"},
	})
	if err != nil {
		t.Fatal(err)
	}
	member, err := svc.Grants.UserCtxFor(ctx, acct.User)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, user, state string }{
		{"tk-admin-queued", admin.ID, "queued"},
		{"tk-sam-running", member.ID, "running"},
		{"tk-sam-done", member.ID, "done"},
	} {
		if err := svc.db.InsertToolTask(ctx, wdb.ToolTask{
			ID: row.id, Type: "acquire", State: row.state, UserID: row.user,
			Params: "{}", ResultPIDs: "[]", CreatedAtNS: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	counts := func(when string, uc *UserCtx, want ActiveTaskCount) {
		t.Helper()
		if got, err := svc.Tools.ActiveTaskCountFor(ctx, uc); err != nil || got != want {
			t.Errorf("%s: count for %s = (%+v, %v), want %+v", when, uc.ID, got, err, want)
		}
	}
	counts("before the pass", admin, ActiveTaskCount{ToolTasks: 2})
	counts("before the pass", member, ActiveTaskCount{ToolTasks: 1})

	pid, err := svc.lib.StartEnrich(ctx, waxbin.EnrichOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer waitForJob(t, ctx, svc, pid)
	defer a.open()
	<-a.asked
	// Among the newest, and not followed.
	svc.Jobs.jobs.forget()
	counts("unfollowed", admin, ActiveTaskCount{ToolTasks: 2, Jobs: 1})

	// Both followed and among the newest.
	svc.Jobs.followJob(pid)
	counts("during the pass", admin, ActiveTaskCount{ToolTasks: 2, Jobs: 1})
	counts("during the pass", member, ActiveTaskCount{ToolTasks: 1})

	// Followed, and pushed out of the newest.
	for range newJobsWindow + 1 {
		if _, err := svc.lib.Scan(ctx, waxbin.ScanRequest{}); err != nil {
			t.Fatal(err)
		}
	}
	counts("behind newer jobs", admin, ActiveTaskCount{ToolTasks: 2, Jobs: 1})

	a.open()
	waitForJob(t, ctx, svc, pid)
	counts("after the pass", admin, ActiveTaskCount{ToolTasks: 2})
}

// The catalog is closed: only a count that asks it nothing still answers.
func TestAMembersActiveTaskCountReadsNoCatalog(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := openEnrichFixture(t, func(*Config) {})
	if err := svc.lib.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Tools.ActiveTaskCountFor(ctx, &UserCtx{ID: "us-sam"})
	if err != nil || got != (ActiveTaskCount{}) {
		t.Fatalf("a member's count = (%+v, %v), want an empty one", got, err)
	}
}
