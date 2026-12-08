package local_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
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

type completionFaultJournal struct {
	core.Journal
	fault *atomic.Bool
	mode  string
}

func (j completionFaultJournal) AcceptEvent(ctx context.Context, d core.Delivery) (bool, error) {
	if j.mode == "accept" && d.Event.Kind == core.EventRunFinished && j.fault.Load() {
		return false, errors.New("injected accept error")
	}
	return j.Journal.AcceptEvent(ctx, d)
}

func (j completionFaultJournal) FinishRun(ctx context.Context, id core.RunID, st core.RunState, outcome, note string) error {
	if j.mode == "finish" && st == core.RunStateSucceeded && j.fault.Load() {
		return errors.New("injected finish error")
	}
	return j.Journal.FinishRun(ctx, id, st, outcome, note)
}

func TestCompletionRecoveryAfterJournalFailure(t *testing.T) {
	for _, mode := range []string{"accept", "finish"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t, devScript)
			ctx := context.Background()
			var fail atomic.Bool
			fail.Store(true)
			f.reg.RegisterJournal("completion-fault", func(_ string, cfg core.JournalConfig) (core.Journal, error) {
				j, err := f.reg.NewJournal("sqlite", cfg)
				return completionFaultJournal{Journal: j, fault: &fail, mode: mode}, err
			})
			cfg := f.def.Factory.Surfaces["local"]
			cfg.Journal = "completion-fault"
			cfg.Config = map[string]any{"poll_interval": "20ms"}
			f.def.Factory.Surfaces["local"] = cfg
			surf, err := f.reg.NewSurface("local", cfg)
			if err != nil {
				t.Fatal(err)
			}
			f.surf = surf

			if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{Step: true}); err == nil || !strings.Contains(err.Error(), "injected "+mode+" error") {
				t.Fatalf("run error = %v, want the injected journal error", err)
			}
			runs := f.runs()
			if len(runs) != 1 || !runs[0].Active() {
				t.Fatalf("run records = %+v, want one active claim", runs)
			}
			runID := runs[0].RunID
			if stage := f.task().Stage; stage != "in-dev" {
				t.Fatalf("stage %q changed before completion committed", stage)
			}

			if mode == "finish" {
				f.def.Workflow.Rules = append(f.def.Workflow.Rules, core.RawRule{
					ID: "cancel-checkpointed-run", On: []string{core.EventWebhook}, When: "true",
					Do: effects{{"run.cancel": map[string]any{"run_id": string(runID)}}},
				})
				cancel := core.Delivery{Event: core.Event{Key: "cancel", Kind: core.EventWebhook, Task: f.ref()}}
				if _, err := f.surf.Submit(ctx, f.def, cancel); err != nil {
					t.Fatalf("submit cancellation for checkpointed run: %v", err)
				}
			}

			fail.Store(false)
			stop := startDaemon(t, f)
			waitFor(t, "checkpoint did not complete", func() bool { return f.task().Stage == "in-review" })
			stop()
			runs = f.runs()
			if len(runs) != 1 || runs[0].RunID != runID || runs[0].State != core.RunStateSucceeded || runs[0].Outcome != "done" {
				t.Fatalf("run records = %+v, want original run %s completed", runs, runID)
			}
		})
	}
}

type transientStopExecutor struct {
	core.Executor
	calls *atomic.Int32
}

func (e transientStopExecutor) Stop(ctx context.Context, id core.RunID) error {
	if e.calls.Add(1) == 1 {
		return errors.New("injected stop error")
	}
	return e.Executor.Stop(ctx, id)
}

func TestStartupRetriesStoppingAbandonedRun(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()
	f.writeTask("T-1", "Finished task", "done")
	j := f.journal()
	if ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: "abandoned", Environment: "main", Tracker: "tasks", TaskID: "T-1", Node: "dev", State: core.RunStateRunning}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	j.Close()

	var calls atomic.Int32
	f.reg.RegisterExecutor("transient-stop", func(name string, cfg core.ExecutorConfig) (core.Executor, error) {
		cfg.Type = "worktree"
		e, err := f.reg.NewExecutor(name, cfg)
		return transientStopExecutor{Executor: e, calls: &calls}, err
	})
	f.def.Factory.Executors["host"] = core.ExecutorConfig{Type: "transient-stop"}
	stop := startDaemon(t, f)
	waitFor(t, "startup did not retry the abandoned run", func() bool {
		runs := f.runs()
		return len(runs) == 1 && runs[0].State == core.RunStateLost
	})
	stop()
	if n := calls.Load(); n < 2 {
		t.Fatalf("stop called %d times, want a retry", n)
	}
}

type prepareBarrier struct {
	core.Executor
	prepared chan<- core.RunID
	resume   <-chan struct{}
	starts   *atomic.Int32
}

func (e prepareBarrier) Prepare(ctx context.Context, spec core.WorkspaceSpec) (core.Workspace, error) {
	e.prepared <- spec.RunID
	select {
	case <-ctx.Done():
		return core.Workspace{}, ctx.Err()
	case <-e.resume:
		return e.Executor.Prepare(ctx, spec)
	}
}

func (e prepareBarrier) Start(ctx context.Context, ws core.Workspace, cmd core.AgentCmd) (core.RunHandle, error) {
	e.starts.Add(1)
	return e.Executor.Start(ctx, ws, cmd)
}

func TestCancellationDuringPreparePreventsAgentLaunch(t *testing.T) {
	f := newFixture(t, devScript)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	prepared := make(chan core.RunID, 1)
	resume := make(chan struct{})
	var starts atomic.Int32
	f.reg.RegisterExecutor("prepare-barrier", func(name string, cfg core.ExecutorConfig) (core.Executor, error) {
		cfg.Type = "worktree"
		e, err := f.reg.NewExecutor(name, cfg)
		return prepareBarrier{Executor: e, prepared: prepared, resume: resume, starts: &starts}, err
	})
	f.def.Factory.Executors["host"] = core.ExecutorConfig{Type: "prepare-barrier"}
	f.writeTask("T-2", "A different task", "in-review")

	caller := make(chan error, 1)
	go func() {
		_, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{Step: true})
		caller <- err
	}()
	var runID core.RunID
	select {
	case runID = <-prepared:
	case err := <-caller:
		t.Fatalf("run did not reach Prepare: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancelDef := f.def
	cancelDef.Workflow.Rules = append(append([]core.RawRule{}, f.def.Workflow.Rules...), core.RawRule{
		ID: "cancel-other-task-run", On: []string{core.EventWebhook}, When: "true",
		Do: effects{{"run.cancel": map[string]any{"run_id": string(runID)}}},
	})
	delivery := core.Delivery{Event: core.Event{Key: "cancel-from-other-task", Kind: core.EventWebhook,
		Task: core.TaskRef{Tracker: "tasks", ID: "T-2"}}}
	_, err := f.surf.Submit(ctx, cancelDef, delivery)
	close(resume)
	if err != nil {
		t.Fatalf("submit cancellation: %v", err)
	}
	if err := <-caller; err != nil {
		t.Fatal(err)
	}
	if runs := f.runs(); starts.Load() != 0 || len(runs) != 1 || runs[0].State != core.RunStateCancelled {
		t.Fatalf("starts = %d, runs = %+v, want one cancelled claim and no launch", starts.Load(), runs)
	}
}

type transientPROpen struct {
	vcs.VCS
	fail *atomic.Bool
}

func (v transientPROpen) Apply(ctx context.Context, e core.Effect) error {
	if e.Kind == vcs.EffectPROpen && v.fail.Load() {
		return errors.New("injected PR open error")
	}
	return v.VCS.Apply(ctx, e)
}

func TestPublicationResumesAfterBranchPush(t *testing.T) {
	f := newFixture(t, devScript)
	delete(f.def.Workflow.Nodes, "review")
	ctx := context.Background()
	var fail atomic.Bool
	fail.Store(true)
	factory, ok := vcs.LookupAdapter(f.reg, "local-git")
	if !ok {
		t.Fatal("local-git is not registered")
	}
	vcs.RegisterAdapter(f.reg, "transient-pr-open", func(name string, cfg vcs.Config) (vcs.VCS, error) {
		adapter, err := factory(name, cfg)
		return transientPROpen{VCS: adapter, fail: &fail}, err
	})
	cfg := f.def.Factory.VCS["git"]
	cfg.Adapter = "transient-pr-open"
	f.def.Factory.VCS["git"] = cfg
	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{Step: true}); err == nil || !strings.Contains(err.Error(), "injected PR open error") {
		t.Fatalf("run error = %v, want failed publication", err)
	}
	runs := f.runs()
	if len(runs) != 1 || !runs[0].Active() {
		t.Fatalf("runs = %+v, want one active claim", runs)
	}
	id := runs[0].RunID
	fail.Store(false)
	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{Step: true}); err != nil {
		t.Fatal(err)
	}
	runs = f.runs()
	if len(runs) != 1 || runs[0].RunID != id || runs[0].State != core.RunStateSucceeded || f.task().Stage != "in-review" {
		t.Fatalf("stage %q and runs %+v, want original successful run %s and review", f.task().Stage, runs, id)
	}
}
