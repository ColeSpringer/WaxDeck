package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/colespringer/waxdeck/server/internal/bridge/flow"
)

// A merge, a book split or a CUE split over damaged or cut-short audio
// says how many seconds of it, rounded up; one over whole audio says
// nothing.
func TestAToolOverDamagedAudioSaysHowMuch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		damaged float64
		start   func(t *testing.T, damaged float64) (context.Context, *Library, string)
		want    any
	}{
		{"merge", 2.2, startDamagedMerge, float64(3)},
		{"book split", 0.4, startDamagedBookSplit, float64(1)},
		{"cue split", 1.2, startDamagedCueSplit, float64(2)},
		{"whole merge", 0, startDamagedMerge, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, id := c.start(t, c.damaged)
			if err := attempt(t, ctx, svc, 1); err != nil {
				t.Fatalf("run = %v, want it finished", err)
			}
			task := toolTask(t, ctx, svc, id)
			if task.State != taskStateDone {
				t.Fatalf("task = %s (error %q), want done", task.State, task.Error)
			}
			if got := task.Summary["damagedSeconds"]; got != c.want {
				t.Errorf("summary = %v, want damagedSeconds %v", task.Summary, c.want)
			}
		})
	}
}

func startDamagedMerge(t *testing.T, damaged float64) (context.Context, *Library, string) {
	ctx, svc, uc, book, _, engine := bookToolFixture(t, false)
	engine.damaged = damaged
	task, err := svc.Tools.StartBookMerge(ctx, uc, apiPID(PrefixBook, book), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, svc, task.ID
}

func startDamagedBookSplit(t *testing.T, damaged float64) (context.Context, *Library, string) {
	ctx, svc, uc, book, _, engine := chapteredBookFixture(t)
	engine.damaged = damaged
	task, err := svc.Tools.StartBookSplit(ctx, uc, apiPID(PrefixBook, book), false)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, svc, task.ID
}

func startDamagedCueSplit(t *testing.T, damaged float64) (context.Context, *Library, string) {
	ctx, svc, uc, one, _, engine := cueSplitFixture(t)
	engine.damaged = damaged
	task, err := svc.Tools.StartCueSplit(ctx, uc, one, false)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, svc, task.ID
}

// A merge whose engine job waits says what it waits on, and until when,
// while it waits, and no longer once the job runs: an unmounted library
// folder as such, a busy engine as the engine.
func TestAToolWhoseEngineJobWaitsSaysWhatItWaitsOn(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]string{
		"root-unavailable": "library-unavailable",
		"overloaded":       "engine-unavailable",
	} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc, book, _, engine := bookToolFixture(t, false)
			until := time.Now().Add(30 * time.Second).Truncate(time.Second)
			engine.waiting, engine.running = 1, 1
			engine.waitCode, engine.waitUntil = code, until
			task, err := svc.Tools.StartBookMerge(ctx, uc, apiPID(PrefixBook, book), nil, false)
			if err != nil {
				t.Fatal(err)
			}
			seen := map[int]ToolTaskDTO{}
			engine.onPoll = func(n int) {
				dto, err := svc.Tools.GetToolTaskFor(ctx, uc, task.ID)
				if err != nil {
					t.Error(err)
				}
				seen[n] = dto
			}
			if err := attempt(t, ctx, svc, 1); err != nil {
				t.Fatalf("run = %v, want it finished", err)
			}
			if w := seen[2]; w.State != taskStateRunning || w.WaitReason != want || w.RetryAtNS != until.UnixNano() {
				t.Errorf("while the job waits: %s waiting on %q until %v, want running waiting on %q until %v",
					w.State, w.WaitReason, time.Unix(0, w.RetryAtNS), want, until)
			}
			if r := seen[3]; r.State != taskStateRunning || r.WaitReason != "" || r.RetryAtNS != 0 {
				t.Errorf("once the job runs: waiting on %q until %d, want no wait", r.WaitReason, r.RetryAtNS)
			}
			if done := toolTask(t, ctx, svc, task.ID); done.State != taskStateDone || done.WaitReason != "" {
				t.Errorf("task = %s waiting on %q (error %q), want done", done.State, done.WaitReason, done.Error)
			}
		})
	}
}

// A merge whose engine job still waits on an unmounted library folder as
// the server stops waits as a task, its attempt not spent, and the engine
// drops the job the next run makes again.
func TestAToolWhoseEngineJobWaitsAsTheServerStopsWaitsForTheLibrary(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, book, _, engine := bookToolFixture(t, false)
	engine.waiting, engine.waitCode = 1000, "root-unavailable"
	engine.waitUntil = time.Now().Add(time.Minute)
	task, err := svc.Tools.StartBookMerge(ctx, uc, apiPID(PrefixBook, book), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	stopping, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	drainOnce(t, stopping, svc)
	row := storedTask(t, ctx, svc, task.ID)
	if row.State != taskStateRunning || row.WaitReason != "library-unavailable" || row.Attempts != 0 {
		t.Fatalf("task = %s waiting on %q, %d attempts spent (error %q); want it waiting for the library, none spent",
			row.State, row.WaitReason, row.Attempts, row.Error)
	}
	if engine.dropped() != 1 {
		t.Errorf("engine jobs dropped = %d, want the waiting one", engine.dropped())
	}
}

// The time the engine holds a merge's job back does not use up the run's
// bound: a library folder back late in the run leaves the job its time.
func TestTheTimeAnEngineHoldsAToolBackLeavesTheRunItsBound(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, book, _, engine := bookToolFixture(t, false)
	engine.waiting, engine.waitCode = 6, "root-unavailable"
	engine.waitUntil = time.Now().Add(time.Minute)
	task, err := svc.Tools.StartBookMerge(ctx, uc, apiPID(PrefixBook, book), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	// About twelve seconds held, longer than the bound, which leaves the
	// rest of the merge its ten.
	svc.Tools.toolRunBound = 10 * time.Second
	drainOnce(t, ctx, svc)
	if row := storedTask(t, ctx, svc, task.ID); row.State != taskStateDone {
		t.Fatalf("task = %s waiting on %q (error %q), want the merge done once its job ran", row.State, row.WaitReason, row.Error)
	}
}

// A merge whose job the engine holds back as long as a run of waits may
// last ends safely, counting from when its waits began.
func TestAToolHeldBackPastTheWaitCapEnds(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, book, _, engine := bookToolFixture(t, false)
	engine.waiting, engine.waitCode = 1000, "root-unavailable"
	engine.waitUntil = time.Now().Add(time.Minute)
	task, err := svc.Tools.StartBookMerge(ctx, uc, apiPID(PrefixBook, book), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	row := storedTask(t, ctx, svc, task.ID)
	if err := svc.Tools.editTaskParams(ctx, &row, func(p *toolTaskParams) {
		p.WaitFromNS = time.Now().Add(-toolWaitCap).UnixNano()
	}); err != nil {
		t.Fatal(err)
	}
	svc.Tools.toolRunBound = 3 * time.Second
	drainOnce(t, ctx, svc)
	if row := storedTask(t, ctx, svc, task.ID); row.State != taskStateFailed || !strings.Contains(row.Error, "gave up waiting") {
		t.Fatalf("task = %s waiting on %q (error %q), want it ended for waiting too long", row.State, row.WaitReason, row.Error)
	}
}

// A merge whose job the engine keeps holding back hands the tool worker
// back after a short hold and waits as a task, so a task queued after it
// runs meanwhile.
func TestAToolHeldBackFreesTheWorkerForTheNextTask(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, book, _, engine := bookToolFixture(t, false)
	engine.waiting, engine.waitCode = 1000, "root-unavailable"
	engine.waitUntil = time.Now().Add(time.Minute)
	merge, err := svc.Tools.StartBookMerge(ctx, uc, apiPID(PrefixBook, book), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	svc.Tools.toolHoldHandover = 3 * time.Second
	freed := make(chan bool, 1)
	go func() { freed <- drainShortAt(ctx, svc, time.Now().UnixNano()) }()
	select {
	case ran := <-freed:
		if !ran {
			t.Fatal("the worker found no merge to run")
		}
	case <-time.After(time.Minute):
		t.Fatal("the held merge still holds the worker a minute on")
	}
	if row := storedTask(t, ctx, svc, merge.ID); row.State != taskStateRunning || row.WaitReason != "library-unavailable" || row.Attempts != 0 {
		t.Fatalf("merge = %s waiting on %q, %d attempts spent (error %q); want it waiting for the library, none spent",
			row.State, row.WaitReason, row.Attempts, row.Error)
	}
	next, err := svc.Reads.StartGenreNormalize(ctx, uc, false)
	if err != nil {
		t.Fatal(err)
	}
	drainOnce(t, ctx, svc)
	if row := storedTask(t, ctx, svc, next.ID); row.State != taskStateDone {
		t.Fatalf("the task queued after the held merge = %s (error %q), want it run", row.State, row.Error)
	}
}

// A run its bound ends while the engine renders its job has the engine
// drop the job, which would otherwise render on for nobody beside the
// one the next run makes.
func TestARunItsBoundEndsDropsItsEngineJob(t *testing.T) {
	t.Parallel()
	ctx, svc, uc, book, _, engine := bookToolFixture(t, false)
	engine.running = 1000
	if _, err := svc.Tools.StartBookMerge(ctx, uc, apiPID(PrefixBook, book), nil, false); err != nil {
		t.Fatal(err)
	}
	svc.Tools.toolRunBound = 3 * time.Second
	drainOnce(t, ctx, svc)
	if engine.dropped() != 1 {
		t.Errorf("engine jobs dropped = %d, want the one the bound cut short", engine.dropped())
	}
}

// scriptedEngine answers a job's polls from script in turn, the last
// one from then on, and records when each poll came.
type scriptedEngine struct {
	*fakeBookEngine
	script []flow.JobState
	at     []time.Time
}

func (e *scriptedEngine) JobStatus(context.Context, string) (flow.JobState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.at = append(e.at, time.Now())
	return e.script[min(len(e.at), len(e.script))-1], nil
}

// A job held, then running on, then held again later in the run gets the
// whole handover again, its wait counted from the second hold; a retry's
// claim, which clears the hold for a poll and moves nothing, does not
// start the hold over.
func TestAToolHeldAgainLaterInTheRunGetsTheWholeHandover(t *testing.T) {
	t.Parallel()
	held := flow.JobState{State: "queued", Progress: 10, Wait: &flow.JobWait{Code: "root-unavailable", Until: time.Now().Add(time.Minute)}}
	claimed := flow.JobState{State: "running", Progress: 10}
	for name, tc := range map[string]struct {
		script []flow.JobState
		// polls is how many polls the run makes before it hands over, and
		// since the poll its wait counts from.
		polls, since int
	}{
		"running on between holds": {
			script: []flow.JobState{held, claimed, {State: "running", Progress: 20}, {State: "running", Progress: 30}, held},
			polls:  7, since: 5,
		},
		"a retry's claim": {
			script: []flow.JobState{held, claimed, held},
			polls:  3, since: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, svc, uc, book, _, base := bookToolFixture(t, false)
			task, err := svc.Tools.StartBookMerge(ctx, uc, apiPID(PrefixBook, book), nil, false)
			if err != nil {
				t.Fatal(err)
			}
			engine := &scriptedEngine{fakeBookEngine: base, script: tc.script}
			svc.Tools.flowJobs = engine
			// Three polls' worth: a whole handover spans two gaps between polls.
			svc.Tools.toolHoldHandover = 3 * time.Second
			row := storedTask(t, ctx, svc, task.ID)
			_, err = svc.Tools.pollToolJob(ctx, &row, "job", 0, 0)
			var away *engineHeldErr
			if !errors.As(err, &away) {
				t.Fatalf("run = %v, want it handed over as held", err)
			}
			engine.mu.Lock()
			defer engine.mu.Unlock()
			if len(engine.at) != tc.polls {
				t.Errorf("handed over at poll %d, want poll %d", len(engine.at), tc.polls)
			}
			if want := engine.at[tc.since-1]; away.since.Sub(want).Abs() > time.Second/2 {
				t.Errorf("the wait counts from %v after the first poll, want %v (poll %d)",
					away.since.Sub(engine.at[0]), want.Sub(engine.at[0]), tc.since)
			}
		})
	}
}
