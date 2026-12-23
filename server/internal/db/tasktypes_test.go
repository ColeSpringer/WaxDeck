package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// A lease keeps to the types its worker takes: those it names, or every
// type but those, oldest first.
func TestALeaseKeepsToItsTypes(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()
	for i, typ := range []string{"health-fix", "book-merge", "catalog-repair", "acquire"} {
		tk := task(fmt.Sprintf("tk-%d", i), "")
		tk.Type, tk.CreatedAtNS = typ, now+int64(i)
		if err := d.InsertToolTask(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	long := []string{"health-fix", "catalog-repair"}
	leased := func(types TaskTypes) []string {
		t.Helper()
		var out []string
		for {
			row, err := d.LeaseToolTask(ctx, now+10, int64(time.Minute), 3, types)
			if errors.Is(err, ErrNotFound) {
				return out
			}
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, row.Type)
		}
	}
	if got := leased(TaskTypes{Except: long}); !slices.Equal(got, []string{"book-merge", "acquire"}) {
		t.Errorf("every type but the long ones leased %v, want the book merge, then the acquisition", got)
	}
	if got := leased(TaskTypes{Only: long}); !slices.Equal(got, []string{"health-fix", "catalog-repair"}) {
		t.Errorf("the long types leased %v, want the health fix, then the repair", got)
	}
}

// A worker that takes what was asked for first takes it before older tasks,
// the oldest first, one a stop or a wait cut short included, until it has had
// its turn, which its params say.
func TestALeaseTakesWhatWasAskedForFirst(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()
	types := TaskTypes{Only: []string{"acquire", "playlist-sync"}, AskedFirst: true}
	for i, tk := range []struct{ id, typ, state, params string }{
		{"swept", "playlist-sync", "queued", `{}`},
		{"had its turn", "acquire", "running", `{}`},
		{"cut short", "acquire", "running", `{"asked":true}`},
		{"asked", "playlist-sync", "queued", `{"asked":true}`},
		{"link", "acquire", "queued", `{"asked":true}`},
		{"tool", "book-merge", "queued", `{"asked":true}`},
	} {
		row := task(tk.id, "")
		row.Type, row.State, row.Params, row.CreatedAtNS = tk.typ, tk.state, tk.params, now+int64(i)
		if err := d.InsertToolTask(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	var got, held []string
	for {
		row, err := d.LeaseToolTask(ctx, now+10, int64(time.Minute), 3, types)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, row.ID)
		// What would go before it is what the next lease takes, if that is
		// asked for or older.
		before, err := d.ToolTaskGoesBefore(ctx, row, now+10, 3, types)
		if err != nil {
			t.Fatal(err)
		}
		if before {
			held = append(held, row.ID)
		}
	}
	if want := []string{"cut short", "asked", "link", "swept", "had its turn"}; !slices.Equal(got, want) {
		t.Errorf("leased %v, want %v", got, want)
	}
	if want := []string{"cut short", "asked", "link"}; !slices.Equal(held, want) {
		t.Errorf("another goes before %v, want before %v", held, want)
	}
}

// A task whose lease ran out as it ran, the machine asleep say, does not go
// before itself.
func TestATaskDoesNotGoBeforeItself(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	now := time.Now().UnixNano()
	row := task("link", "")
	row.State, row.Params = "running", `{"asked":true}`
	if err := d.InsertToolTask(ctx, row); err != nil {
		t.Fatal(err)
	}
	if before, err := d.ToolTaskGoesBefore(ctx, row, now, 3, TaskTypes{AskedFirst: true}); err != nil || before {
		t.Errorf("another goes before the only task: %v (%v)", before, err)
	}
}
