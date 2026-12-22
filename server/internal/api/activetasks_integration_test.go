package api

import (
	"context"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/db"
)

func TestTheActiveTaskCountIsTheCallersOwn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	created := h.postJSON(t, "/api/v1/users", map[string]any{"username": "sam", "password": "long-enough-pw"})
	wantStatus(t, created, 201, "create user")
	member := loginAs(t, h.ts, "sam", "long-enough-pw")
	for id, owner := range map[string]string{
		"tk-01JZX5N8QW3F4V9T2B7KDTASK1": adminUserID(t, h),
		"tk-01JZX5N8QW3F4V9T2B7KDTASK2": member.User.Id,
	} {
		if err := h.store.InsertToolTask(context.Background(), db.ToolTask{
			ID: id, Type: "acquire", State: "queued", UserID: owner,
			Params: "{}", ResultPIDs: "[]", CreatedAtNS: time.Now().UnixNano(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		who, token string
		want       int
	}{{"the administrator", h.token, 2}, {"a member", member.Token, 1}} {
		got := decodeStatus[ActiveTaskCount](t, get(t, h.ts, "/api/v1/tools/tasks/active", c.token), 200, c.who)
		if got.ToolTasks != c.want || got.Jobs != 0 {
			t.Errorf("%s counts %+v, want %d tool tasks and no job", c.who, got, c.want)
		}
	}
	wantStatus(t, get(t, h.ts, "/api/v1/tools/tasks/active", ""), 401, "no session")
}
