package local_test

import (
	"context"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
)

// devStartKey is the run.start key the dev node of the fixture's task is decided with.
func (f *fixture) devStartKey() string {
	f.t.Helper()
	res, err := f.surf.RunTask(context.Background(), f.def, f.ref(), core.RunOpts{DryRun: true})
	if err != nil || len(res.Effects) != 1 || res.Effects[0].Kind != core.EffectRunStart {
		f.t.Fatalf("dry run = %+v, %v", res, err)
	}
	return res.Effects[0].Key
}

func (f *fixture) journal() core.Journal {
	f.t.Helper()
	if err := f.surf.Apply(context.Background(), f.def, core.Plan{}); err != nil {
		f.t.Fatal(err)
	}
	sd, _ := state.NewStateDir(f.def.Factory.Name)
	j, err := f.reg.NewJournal("sqlite", core.JournalConfig{Path: sd.JournalPath()})
	if err != nil {
		f.t.Fatal(err)
	}
	return j
}

// The daemon died after the dev run finished and before the drive that started it ended, so the
// delivery that woke the task is still pending. Its replay decides the same run.start again: the
// journal refuses the key, the agent does not run twice, and the run's outcome still moves the task.
func TestRestartAfterRunFinishedDoesNotRunTheAgentAgain(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()
	key := f.devStartKey()
	j := f.journal()
	wake := core.Delivery{Event: core.Event{Key: "wake-1", Kind: core.EventManual, Environment: "main", Task: f.ref()}}
	fin := core.Delivery{
		Event: core.Event{Key: core.EffectKey(core.EventRunFinished, "run-done"), Kind: core.EventRunFinished, Environment: "main", Task: f.ref(),
			Data: map[string]any{"node": "dev", "outcome": "done", "run_id": "run-done", "launch_stage": "in-dev", "run_state": "succeeded"}},
		Run: &core.RunFacts{ActiveRunID: "run-done", Node: "dev", Outcome: "done", AgentRuns: 1},
	}
	if ok, err := j.AcceptEvent(ctx, wake); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: "run-done", Factory: "testfactory", Environment: "main", Tracker: "tasks",
		TaskID: "T-1", Node: "dev", StartKey: key, State: core.RunStateRunning}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := j.AcceptEvent(ctx, fin); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := j.FinishRun(ctx, "run-done", core.RunStateSucceeded, "done", ""); err != nil {
		t.Fatal(err)
	}
	j.Close()

	stop := startDaemon(t, f)
	waitFor(t, "the outcome of the finished run was not applied", func() bool { return f.task().Stage == "in-review" })
	stop()
	runs := f.runs()
	if len(runs) != 1 || runs[0].RunID != "run-done" {
		t.Fatalf("runs = %+v: the dev agent ran again for key %s", runs, key)
	}
}

func TestCancelledRunReleasesItsStartKey(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()
	key := f.devStartKey()
	j := f.journal()
	if ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: "run-old", Environment: "main", Tracker: "tasks", TaskID: "T-1", Node: "dev",
		StartKey: key, State: core.RunStateRunning}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := j.FinishRun(ctx, "run-old", core.RunStateCancelled, "", "run cancelled"); err != nil {
		t.Fatal(err)
	}
	j.Close()

	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{Step: true}); err != nil {
		t.Fatal(err)
	}
	if st := f.task().Stage; st != "in-review" {
		t.Fatalf("stage = %q", st)
	}
	runs := f.runs()
	if len(runs) != 2 || runs[0].State != core.RunStateSucceeded || runs[0].StartKey != key {
		t.Fatalf("runs = %+v, want the cancelled key started again", runs)
	}
}

// A run that failed without a stage change holds its key: a new drive does not run it again.
func TestFailedRunIsNotRunAgainByALaterDrive(t *testing.T) {
	f := newFixture(t, `exit 1`)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	if runs := f.runs(); len(runs) != 1 || runs[0].State != core.RunStateFailed || f.task().Stage != "in-dev" {
		t.Fatalf("runs = %+v stage %q", runs, f.task().Stage)
	}
}
