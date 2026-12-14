package local_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// devStartKey is the run.start key the dev node of the fixture's task is decided with. A dry run
// carries no journal, so it reports the count 0; the daemon reads the task's first stage entry from
// the journal, so the key it claims ends :1.
func (f *fixture) devStartKey() string {
	f.t.Helper()
	res, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{DryRun: true})
	if err != nil || len(res.Effects) != 1 || res.Effects[0].Kind != core.EffectRunStart {
		f.t.Fatalf("dry run = %+v, %v", res, err)
	}
	key := res.Effects[0].Key
	if !strings.HasSuffix(key, ":0") {
		f.t.Fatalf("dry run key = %s, want the count 0 a dry run reports", key)
	}
	return strings.TrimSuffix(key, ":0") + ":1"
}

func (f *fixture) journal() Journal {
	f.t.Helper()
	if err := f.surf.Apply(context.Background(), f.def, core.Plan{}); err != nil {
		f.t.Fatal(err)
	}
	sd, _ := statekit.NewStateDir(f.def.Factory.Name)
	j := openSqlite(f.t, f.reg, sd.File(statekit.DefaultJournalFile))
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
	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "run-done", Factory: "testfactory", Environment: "main", Tracker: "tasks",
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
	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "run-old", Environment: "main", Tracker: "tasks", TaskID: "T-1", Node: "dev",
		StartKey: key, State: core.RunStateRunning}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := j.FinishRun(ctx, "run-old", core.RunStateCancelled, "", "run cancelled"); err != nil {
		t.Fatal(err)
	}
	j.Close()

	if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{Step: true}); err != nil {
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
		if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	if runs := f.runs(); len(runs) != 1 || runs[0].State != core.RunStateFailed || f.task().Stage != "in-dev" {
		t.Fatalf("runs = %+v stage %q", runs, f.task().Stage)
	}
}

// pausePublication holds the first push until release closes, then pushes with the context it was given.
type pausePublication struct {
	vcs.VCS
	pushing chan struct{}
	release chan struct{}
	once    *atomic.Bool
}

func (p pausePublication) PushBranch(ctx context.Context, worktree, branch string) (string, error) {
	if !p.once.CompareAndSwap(false, true) {
		return p.VCS.PushBranch(ctx, worktree, branch)
	}
	close(p.pushing)
	<-p.release
	return p.VCS.PushBranch(ctx, worktree, branch)
}

// startPausedDaemon starts the daemon with its first push held. The returned stop cancels the
// daemon first and releases the push afterwards, so the push finishes under a stopping daemon.
func startPausedDaemon(t *testing.T, f *fixture) (pushing <-chan struct{}, stop func()) {
	t.Helper()
	original := vcsProvider(f, "git")
	p := pausePublication{pushing: make(chan struct{}), release: make(chan struct{}), once: &atomic.Bool{}}
	vcs.RegisterAdapter(f.reg, "pause-publication", func(name string, cfg vcs.Config) (vcs.VCS, error) {
		inner, err := vcs.NewAdapter(f.reg, name, original)
		p.VCS = inner
		return p, err
	})
	setVCSProvider(f, "git", core.ProviderConfig{Adapter: "pause-publication"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.surf.Start(ctx, f.sync(), core.StartOpts{Foreground: true}) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			close(p.release)
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(stop)
	return p.pushing, stop
}

type completionFaultJournal struct {
	Journal
	fault *atomic.Bool
	mode  string
}

func (j completionFaultJournal) AcceptEvent(ctx context.Context, d core.Delivery) (bool, error) {
	if j.mode == "accept" && (d.Event.Kind == core.EventRunFinished || d.Event.Kind == trackerkit.EventStageSetRequested) && j.fault.Load() {
		return false, errors.New("injected accept error")
	}
	return j.Journal.AcceptEvent(ctx, d)
}

func (j completionFaultJournal) FinishRun(ctx context.Context, id core.RunID, st core.RunState, outcome, note string) error {
	if j.mode == "finish" && (st == core.RunStateSucceeded || st == core.RunStateFailed) && j.fault.Load() {
		return errors.New("injected finish error")
	}
	return j.Journal.FinishRun(ctx, id, st, outcome, note)
}

// A journal error while a finished run is recorded leaves the run active. The next start finishes it
// from its accepted run.finished or, when that was never accepted, marks it lost and runs the node again.
func TestRestartSettlesRunLeftActiveByJournalFailure(t *testing.T) {
	for _, mode := range []string{"accept", "finish"} {
		t.Run(mode, func(t *testing.T) {
			// accept: commit via stage evidence so completeAgent emits evidence.stage through j.AcceptEvent.
			// finish: exit 1 so completeAgent accepts run.finished before FinishRun fails, then restart finishes it.
			script := `set -e
echo "tick" >> main.go
git add main.go
git commit -q -m "feat: add main"
`
			wantStage := "in-review"
			if mode == "finish" {
				script = `exit 1`
				wantStage = "blocked"
			}
			f := newFixture(t, script)
			f.def.Workflow.Stages.Working["in-dev"] = core.WorkingStageSpec{Node: "dev", Timeout: "1h", Evidence: `"head_changed" in extras && extras.head_changed`, NextOnEvidence: "in-review"}
			f.def.Workflow.Stages.Waiting["blocked"] = core.WaitingStageSpec{Wait: "false"}
			f.def.Workflow.Rules = append(f.def.Workflow.Rules, core.RawRule{
				ID: "failed-to-blocked", On: []string{core.EventRunFinished}, When: `event.outcome == "failed" && task.stage != "blocked"`,
				Do: effects{{"stage.set": "blocked"}},
			})
			// The review start would race the stop below; this test only asserts the recovered dev run.
			delete(f.def.Workflow.Nodes, "review")
			ctx := context.Background()
			var fail atomic.Bool
			fail.Store(true)
			f.reg.RegisterJournal("completion-fault", func(_ string, cfg core.JournalConfig) (core.DeliveryJournal, error) {
				j, err := f.reg.NewJournal("sqlite", cfg)
				return completionFaultJournal{Journal: fullJournal(j), fault: &fail, mode: mode}, err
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

			if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{Step: true}); err == nil || !strings.Contains(err.Error(), "injected "+mode+" error") {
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

			fail.Store(false)
			stop := startDaemon(t, f)
			waitFor(t, "the run left active did not complete", func() bool { return f.task().Stage == wantStage })
			stop()
			runs = f.runs()
			switch mode {
			case "finish":
				if len(runs) != 1 || runs[0].RunID != runID || runs[0].State != core.RunStateFailed || runs[0].Outcome != "failed" {
					t.Fatalf("run records = %+v, want original run %s finished from its accepted run.finished", runs, runID)
				}
			case "accept":
				if len(runs) != 2 || runs[1].RunID != runID || runs[1].State != core.RunStateLost || runs[0].State != core.RunStateSucceeded {
					t.Fatalf("run records = %+v, want original run %s lost and a fresh run succeeded", runs, runID)
				}
			}
		})
	}
}

type transientStopExecutor struct {
	runtimekit.Executor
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
	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "abandoned", Environment: "main", Tracker: "tasks", TaskID: "T-1", Node: "dev", State: core.RunStateRunning}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	j.Close()

	var calls atomic.Int32
	runtimekit.RegisterExecutor(f.reg, "transient-stop", func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		cfg.Type = "worktree"
		e, err := runtimekit.NewExecutor(f.reg, name, cfg)
		return transientStopExecutor{Executor: e, calls: &calls}, err
	})
	f.setExecutor("host", runtimekit.ExecutorConfig{Type: "transient-stop"})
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
	runtimekit.Executor
	prepared chan<- core.RunID
	resume   <-chan struct{}
	starts   *atomic.Int32
}

func (e prepareBarrier) Prepare(ctx context.Context, spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	e.prepared <- spec.RunID
	select {
	case <-ctx.Done():
		return runtimekit.Workspace{}, ctx.Err()
	case <-e.resume:
		return e.Executor.Prepare(ctx, spec)
	}
}

func (e prepareBarrier) Start(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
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
	runtimekit.RegisterExecutor(f.reg, "prepare-barrier", func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		cfg.Type = "worktree"
		e, err := runtimekit.NewExecutor(f.reg, name, cfg)
		return prepareBarrier{Executor: e, prepared: prepared, resume: resume, starts: &starts}, err
	})
	f.setExecutor("host", runtimekit.ExecutorConfig{Type: "prepare-barrier"})
	f.writeTask("T-2", "A different task", "in-review")

	caller := make(chan error, 1)
	go func() {
		_, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{Step: true})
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
	cancelDef.Factory.Config = core.CloneMap(f.def.Factory.Config)
	cancelDef.Factory.Config[triggerkit.SectionWebhooks] = map[string]any{"cancel": map[string]any{}}
	cancelDef.Workflow.Rules = append(append([]core.RawRule{}, f.def.Workflow.Rules...), core.RawRule{
		ID: "cancel-other-task-run", On: []string{triggerkit.EventWebhook}, When: "true",
		Do: effects{{"run.cancel": map[string]any{"run_id": string(runID)}}},
	})
	delivery := core.Delivery{Event: core.Event{Key: "cancel-from-other-task", Kind: triggerkit.EventWebhook,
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

// A crash between accepting run.finished and finishing the run leaves both behind: a manual drive
// finishes the run from the delivery and applies it.
func TestManualDriveFinishesRunOfAcceptedRunFinished(t *testing.T) {
	f := newFixture(t, devScript)
	delete(f.def.Workflow.Nodes, "review")
	ctx := context.Background()
	j := f.journal()
	id := core.RunID("accepted-finish")
	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: id, Environment: "main", Tracker: "tasks", TaskID: "T-1", Node: "dev",
		StartKey: f.devStartKey(), State: core.RunStateRunning}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	delivery := core.Delivery{
		Event: core.Event{Key: core.EffectKey(core.EventRunFinished, string(id)), Kind: core.EventRunFinished, Environment: "main",
			Task: f.ref(), Data: map[string]any{"run_id": string(id), "node": "dev", "launch_stage": "in-dev", "outcome": "done"}},
		Run: &core.RunFacts{ActiveRunID: string(id), Node: "dev", Outcome: "done"},
	}
	if ok, err := j.AcceptEvent(ctx, delivery); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{Step: true}); err != nil {
		t.Fatal(err)
	}
	if runs := f.runs(); len(runs) != 1 || runs[0].RunID != id || runs[0].State != core.RunStateSucceeded || f.task().Stage != "in-review" {
		t.Fatalf("stage %q and runs %+v, want the accepted completion applied", f.task().Stage, runs)
	}
}

// A failed publication fails the run: its run.finished is delivered with run_state=failed.
func TestFailedPublicationFailsTheRun(t *testing.T) {
	// Commit without calling the external factory binary because broken-pr-open is a test-only VCS adapter.
	const commitOnly = `set -e
echo 'package main' > main.go
git add main.go
git commit -q -m "add main"`
	f := newFixture(t, commitOnly)
	f.def.Workflow.Stages.Working["in-dev"] = core.WorkingStageSpec{Node: "dev", Timeout: "1h", Evidence: `"head_changed" in extras && extras.head_changed`, NextOnEvidence: "in-review"}
	delete(f.def.Workflow.Nodes, "review")
	ctx := context.Background()
	var fail atomic.Bool
	fail.Store(true)
	factory, ok := vcs.LookupAdapter(f.reg, "local-git")
	if !ok {
		t.Fatal("local-git is not registered")
	}
	vcs.RegisterAdapter(f.reg, "broken-pr-open", func(name string, cfg vcs.Config) (vcs.VCS, error) {
		adapter, err := factory(name, cfg)
		return transientPROpen{VCS: adapter, fail: &fail}, err
	})
	cfg := vcsProvider(f, "git")
	cfg.Adapter = "broken-pr-open"
	setVCSProvider(f, "git", cfg)
	log := f.logSettles()

	if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{Step: true}); err != nil {
		t.Fatal(err)
	}
	runs := f.runs()
	if len(runs) != 1 || runs[0].State != core.RunStateFailed || runs[0].Outcome != "failed" || !strings.Contains(runs[0].Note, "injected PR open error") {
		t.Fatalf("runs = %+v, want the run failed by its publication", runs)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if !log.completed[core.EffectKey(core.EventRunFinished, string(runs[0].RunID))] {
		t.Fatalf("run.finished of the failed run was not settled: %+v", log.completed)
	}
}

// A shutdown during a push is not a failed attempt: the push finishes under the bookkeeping
// context, and the run completes without a second daemon.
func TestShutdownDuringPushDoesNotFailPublication(t *testing.T) {
	// Commit without calling the external factory binary because pause-publication is a test-only VCS adapter.
	const commitOnly = `set -e
echo 'package main' > main.go
git add main.go
git commit -q -m "add main"`
	f := newFixture(t, commitOnly)
	f.def.Workflow.Stages.Working["in-dev"] = core.WorkingStageSpec{Node: "dev", Timeout: "1h", Evidence: `"head_changed" in extras && extras.head_changed`, NextOnEvidence: "in-review"}
	pushing, stop := startPausedDaemon(t, f)
	select {
	case <-pushing:
	case <-time.After(25 * time.Second):
		t.Fatal("agent did not publish its branch")
	}
	stop()
	runs := f.runs()
	if len(runs) != 1 || runs[0].State != core.RunStateSucceeded {
		t.Fatalf("runs = %+v, want the run finished by the push that began before shutdown", runs)
	}
	if f.pr() == nil {
		t.Fatal("the PR was not opened")
	}
}

// noStopExecutor ignores Stop while down is set, so a stopped daemon leaves its agent running as a
// crash would.
type noStopExecutor struct {
	runtimekit.Executor
	down *atomic.Bool
}

func (e noStopExecutor) Stop(ctx context.Context, id core.RunID) error {
	if e.down.Load() {
		return nil
	}
	return e.Executor.Stop(ctx, id)
}

// A restart never stops or marks lost a run whose agent process is still alive. Once the orphan
// exits, the run is marked lost.
func TestRestartLeavesLiveOrphanAloneUntilItExits(t *testing.T) {
	f := newFixture(t, devScript)
	f.setAgent("dev", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": `sleep 600`}})
	var down atomic.Bool
	down.Store(true)
	runtimekit.RegisterExecutor(f.reg, "no-stop", func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		cfg.Type = "worktree"
		e, err := runtimekit.NewExecutor(f.reg, name, cfg)
		return noStopExecutor{Executor: e, down: &down}, err
	})
	f.setExecutor("host", runtimekit.ExecutorConfig{Type: "no-stop"})
	if err := f.journal().Close(); err != nil {
		t.Fatal(err)
	}
	stop := startDaemon(t, f)
	waitFor(t, "agent did not start", func() bool {
		runs := f.runs()
		return len(runs) == 1 && runs[0].State == core.RunStateRunning
	})
	stop()
	runs := f.runs()
	if len(runs) != 1 || !runs[0].Active() {
		t.Fatalf("runs = %+v, want one active run", runs)
	}
	orphan := runs[0].RunID
	pid, err := strconv.Atoi(runs[0].ExternalID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	down.Store(false)

	getRun := func() (runtimekit.RunRecord, error) {
		j := f.journal()
		defer j.Close()
		return j.GetRun(context.Background(), orphan)
	}
	stop = startDaemon(t, f)
	defer stop()
	time.Sleep(500 * time.Millisecond) // about ten passes at the fixture's poll interval
	if r, err := getRun(); err != nil || !r.Active() {
		t.Fatalf("run of a live orphan = %+v, %v; want it left active", r, err)
	}
	if err := syscall.Kill(-pid, 0); err != nil {
		t.Fatalf("the live orphan was stopped: %v", err)
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the run of the exited orphan was not marked lost", func() bool {
		r, err := getRun()
		return err == nil && r.State == core.RunStateLost
	})
}

// A shutdown leaves the active run to the next start, which marks it lost, removes its workspace and
// starts the node again from the tracker state. The run's agent session stays saved for a followup.
func TestRestartMarksInterruptedRunLostAndStartsAFreshRun(t *testing.T) {
	f := newFixture(t, devScript)
	dir := t.TempDir()
	started, workdir := filepath.Join(dir, "started"), filepath.Join(dir, "workdir")
	script := filepath.Join(dir, "agent.sh")
	body := fmt.Sprintf(`#!/bin/sh
if [ ! -e %[1]q ]; then
  echo "sess-shutdown-1"
  printf '%%s' "$PWD" > %[2]q
  touch %[1]q
  trap 'exit 0' TERM INT
  while :; do sleep 0.05; done
fi
factory outcome done --note 'fresh run'
`, started, workdir)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	delete(f.def.Workflow.Nodes, "review")
	f.setAgent("dev", runtimekit.AgentSpec{Role: "dev", Harness: "command", Settings: map[string]any{
		"binary":        script,
		"session_regex": `^(sess-\S+)$`,
		"args":          []any{"start"},
	}})

	stop := startDaemon(t, f)
	waitFor(t, "agent did not start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	stop()
	runs := f.runs()
	if len(runs) != 1 || !runs[0].Active() || runs[0].SessionID != "sess-shutdown-1" {
		t.Fatalf("runs after shutdown = %+v, want one active run with session sess-shutdown-1", runs)
	}
	interrupted := runs[0].RunID
	wd, err := os.ReadFile(workdir)
	if err != nil {
		t.Fatal(err)
	}

	stop = startDaemon(t, f)
	waitFor(t, "a fresh run did not finish the task", func() bool {
		return f.task().Stage == "in-review" && succeeded(f.runs(), "dev", "T-1") == 1
	})
	stop()
	runs = f.runs()
	if len(runs) != 2 || runs[1].RunID != interrupted || runs[1].State != core.RunStateLost ||
		runs[0].State != core.RunStateSucceeded {
		t.Fatalf("runs after restart = %+v, want %s lost and a fresh run succeeded", runs, interrupted)
	}
	if _, err := os.Stat(string(wd)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workspace %s of the lost run still exists: %v", wd, err)
	}
}

type failOnceStartExecutor struct {
	runtimekit.Executor
	fail *atomic.Bool
}

func (e failOnceStartExecutor) Start(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	if e.fail.Load() {
		return runtimekit.RunHandle{}, errors.New("sandbox blocked by network rule")
	}
	return e.Executor.Start(ctx, ws, cmd)
}

// A pre-launch infrastructure failure (Prepare/Start before the agent runs) records RunStateLost,
// releases start_key, and automatically retries once infrastructure is fixed.
func TestInfraLaunchFailureReleasesStartKeyForRetry(t *testing.T) {
	f := newFixture(t, devScript)
	delete(f.def.Workflow.Nodes, "review")

	var fail atomic.Bool
	fail.Store(true)
	runtimekit.RegisterExecutor(f.reg, "flaky-infra", func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		base, err := runtimekit.NewExecutor(f.reg, name, runtimekit.ExecutorConfig{Type: "worktree"})
		if err != nil {
			return nil, err
		}
		return failOnceStartExecutor{Executor: base, fail: &fail}, nil
	})
	f.setExecutor("host", runtimekit.ExecutorConfig{Type: "flaky-infra"})

	ctx := context.Background()
	if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err == nil {
		t.Fatal("expected infrastructure launch error on first attempt")
	}
	runs := f.runs()
	if len(runs) != 1 || runs[0].State != core.RunStateLost || f.task().Stage != "in-dev" {
		t.Fatalf("after infra failure: runs=%+v stage=%q, want 1 lost run in in-dev", runs, f.task().Stage)
	}

	// Fix infrastructure and re-drive: the same start_key must be reclaimed and move the task forward.
	fail.Store(false)
	if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatalf("retry after infra fix: %v", err)
	}
	if f.task().Stage != "in-review" {
		t.Fatalf("stage after retry = %q, want in-review", f.task().Stage)
	}
	runs = f.runs()
	if len(runs) != 2 || runs[0].State != core.RunStateSucceeded || runs[1].State != core.RunStateLost || runs[0].StartKey != runs[1].StartKey {
		t.Fatalf("runs after retry = %+v, want newest run succeeded on same start_key as lost run", runs)
	}
}
