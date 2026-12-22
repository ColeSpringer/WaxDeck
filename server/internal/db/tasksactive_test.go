package db

import (
	"context"
	"testing"
)

// Only work under way counts, one account's or, with no owner, everyone's.
func TestActiveToolTasksAreCountedByStateAndAccount(t *testing.T) {
	ctx := context.Background()
	d := openTest(t)
	for _, row := range []struct{ id, user, state string }{
		{"a-queued", "us-a", "queued"},
		{"a-running", "us-a", "running"},
		{"a-done", "us-a", "done"},
		{"a-failed", "us-a", "failed"},
		{"a-parked", "us-a", "parked"},
		{"a-canceled", "us-a", "canceled"},
		{"b-running", "us-b", "running"},
	} {
		if err := d.InsertToolTask(ctx, ToolTask{
			ID: row.id, Type: "acquire", State: row.state, UserID: row.user,
			Params: "{}", ResultPIDs: "[]", CreatedAtNS: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for owner, want := range map[string]int{"us-a": 2, "us-b": 1, "us-c": 0, "": 3} {
		if got, err := d.CountActiveToolTasks(ctx, owner); err != nil || got != want {
			t.Errorf("active tasks of %q = (%d, %v), want %d", owner, got, err, want)
		}
	}
}
