package local_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
	res, err := f.surf.RunTask(context.Background(), f.def, f.ref(), core.RunOpts{DryRun: true})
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

func TestRestartResumesSameSessionAndWorkspace(t *testing.T) {
	f := newFixture(t, devScript)
	script := filepath.Join(t.TempDir(), "agent.sh")
	body := `#!/bin/sh
set -eu
case "$1" in
start)
  echo 'package main' > main.go
  printf '%s\n' "$2" > session.txt
  printf '%s\n' "$3" > run.txt
  printf '%s\n' "$PWD" > "$FACTORY_OUT/ready"
  while :; do sleep 1; done
  ;;
resume)
  test "$(cat session.txt)" = "$2"
  test "$(cat run.txt)" = "$3"
  test "$(cat "$FACTORY_OUT/ready")" = "$PWD"
  test "$(cat main.go)" = 'package main'
  git add main.go
  git commit -q -m 'feat: add main'
  printf '{"outcome":"done"}' > "$FACTORY_OUT/outcome.json"
  ;;
esac
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	f.setAgent("dev", runtimekit.AgentSpec{Role: "dev", Harness: "command", Settings: map[string]any{
		"binary": script, "args": []any{"start", "{session_id}", "{run_id}"},
		"resume_args": []any{"resume", "{session_id}", "{run_id}"},
	}})
	if err := f.journal().Close(); err != nil {
		t.Fatal(err)
	}
	stop := startDaemon(t, f)
	var before runtimekit.RunRecord
	waitFor(t, "agent did not save its session and create an uncommitted file", func() bool {
		for _, run := range f.runs() {
			if run.Node == "dev" && run.Recovery != nil && run.Recovery.SessionID != "" {
				sd, _ := statekit.NewStateDir(f.def.Factory.Name)
				if _, err := os.Stat(filepath.Join(sd.RunOutDir(string(run.RunID)), "ready")); err == nil {
					before = run
					return true
				}
			}
		}
		return false
	})
	stop()
	suspended := f.runs()
	if len(suspended) != 1 || !suspended[0].Active() {
		t.Fatalf("interrupted runs = %+v", suspended)
	}

	stop = startDaemon(t, f)
	deadline := time.Now().Add(20 * time.Second)
	for f.task().Stage == "in-dev" {
		if time.Now().After(deadline) {
			stop()
			t.Fatalf("resume did not complete, stage = %q, runs = %+v", f.task().Stage, f.runs())
		}
		time.Sleep(25 * time.Millisecond)
	}
	stop()
	devCount := 0
	for _, run := range f.runs() {
		if run.Node != "dev" {
			continue
		}
		devCount++
		if run.RunID != before.RunID || run.State != core.RunStateSucceeded || run.Recovery.SessionID != before.Recovery.SessionID {
			t.Fatalf("resumed run = %+v, original = %+v", run, before)
		}
	}
	if devCount != 1 {
		t.Fatalf("got %d development runs, want one", devCount)
	}
	if got := f.appGit("show", "factory/t-1-add-main:main.go"); got != "package main" {
		t.Fatalf("published file = %q", got)
	}
	if f.pr() == nil {
		t.Fatal("resumed agent did not open a PR")
	}
	transitions := 0
	for _, transition := range trackerkit.History(f.task()) {
		if transition.Stage == "in-review" {
			transitions++
		}
	}
	if transitions != 1 {
		t.Fatalf("review stage entered %d times, want one", transitions)
	}
}

// pausePublication holds the first push until release closes. With fail set it then reports the
// process as dying after the push; otherwise it pushes with the context it was given.
type pausePublication struct {
	vcs.VCS
	pushing chan struct{}
	release chan struct{}
	fail    bool
	once    *atomic.Bool
}

func (p pausePublication) PushBranch(ctx context.Context, worktree, branch string) (string, error) {
	if !p.once.CompareAndSwap(false, true) {
		return p.VCS.PushBranch(ctx, worktree, branch)
	}
	close(p.pushing)
	<-p.release
	head, err := p.VCS.PushBranch(ctx, worktree, branch)
	if err != nil || !p.fail {
		return head, err
	}
	// A later workspace preparation fetches every branch into the shared mirror.
	cmd := exec.CommandContext(ctx, "git", "fetch", "origin", "+refs/heads/*:refs/remotes/origin/*")
	cmd.Dir = worktree
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("refresh mirror after push: %s: %w", out, err)
	}
	return "", errors.New("process died after the push")
}

// startPausedDaemon starts the daemon with its first push held. The returned stop cancels the
// daemon first and releases the push afterwards, so the push finishes under a stopping daemon.
func startPausedDaemon(t *testing.T, f *fixture, fail bool) (pushing <-chan struct{}, stop func()) {
	t.Helper()
	original := vcsProvider(f, "git")
	p := pausePublication{pushing: make(chan struct{}), release: make(chan struct{}), fail: fail, once: &atomic.Bool{}}
	vcs.RegisterAdapter(f.reg, "pause-publication", func(name string, cfg vcs.Config) (vcs.VCS, error) {
		inner, err := vcs.NewAdapter(f.reg, name, original)
		p.VCS = inner
		return p, err
	})
	setVCSProvider(f, "git", core.ProviderConfig{Adapter: "pause-publication"})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.surf.Start(ctx, f.def, core.StartOpts{Foreground: true}) }()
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

func TestRestartCompletesPublicationAfterPush(t *testing.T) {
	f := newFixture(t, devScript)
	original := vcsProvider(f, "git")
	script := filepath.Join(t.TempDir(), "agent.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+devScript), 0o755); err != nil {
		t.Fatal(err)
	}
	f.setAgent("dev", runtimekit.AgentSpec{Role: "dev", Harness: "command", Settings: map[string]any{
		"binary": script, "args": []any{"{session_id}"},
		// If recovery starts the agent again, the second git commit fails.
		"resume_args": []any{"{session_id}"},
	}})
	pushing, stop := startPausedDaemon(t, f, true)
	select {
	case <-pushing:
	case <-time.After(25 * time.Second):
		t.Fatal("first agent did not publish its branch")
	}
	stop()
	runs := f.runs()
	if len(runs) != 1 || !runs[0].Active() || runs[0].Completion == nil ||
		!strings.Contains(string(runs[0].Completion.PublishData), `"publish":true`) {
		t.Fatalf("interrupted publication = %+v", runs)
	}
	originalRun := runs[0].RunID

	setVCSProvider(f, "git", original)
	stop = startDaemon(t, f)
	waitFor(t, "saved completion did not advance the task", func() bool { return f.task().Stage != "in-dev" })
	stop()
	if f.pr() == nil {
		t.Fatal("recovery skipped opening the PR for the existing branch")
	}
	for _, run := range f.runs() {
		if run.RunID == originalRun && run.State == core.RunStateSucceeded {
			return
		}
	}
	t.Fatal("the original run did not finish")
}

type completionFaultJournal struct {
	Journal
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
				f.def.Factory.Config[triggerkit.SectionWebhooks] = map[string]any{"cancel": map[string]any{}}
				f.def.Workflow.Rules = append(f.def.Workflow.Rules, core.RawRule{
					ID: "cancel-checkpointed-run", On: []string{triggerkit.EventWebhook}, When: "true",
					Do: effects{{"run.cancel": map[string]any{"run_id": string(runID)}}},
				})
				cancel := core.Delivery{Event: core.Event{Key: "cancel", Kind: triggerkit.EventWebhook, Task: f.ref()}}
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
	cfg := vcsProvider(f, "git")
	cfg.Adapter = "transient-pr-open"
	setVCSProvider(f, "git", cfg)
	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{Step: true}); err == nil || !strings.Contains(err.Error(), "injected PR open error") {
		t.Fatalf("run error = %v, want failed publication", err)
	}
	runs := f.runs()
	if len(runs) != 1 || !runs[0].Active() {
		t.Fatalf("runs = %+v, want one active claim", runs)
	}
	id := runs[0].RunID
	fail.Store(false)
	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		t.Fatal(err)
	}
	ref := f.ref()
	if _, err := sd.AcquireLease(statekit.Lease{Tracker: ref.Tracker, TaskID: ref.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.surf.RunTask(ctx, f.def, ref, core.RunOpts{Step: true}); err != nil {
		t.Fatal(err)
	}
	if f.pr() != nil || f.task().Stage != "in-dev" {
		t.Fatal("publication resumed while a human held the task lease")
	}
	if released, err := sd.ReleaseLease(ref.Tracker, ref.ID); !released || err != nil {
		t.Fatalf("release lease: %v, %v", released, err)
	}
	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{Step: true}); err != nil {
		t.Fatal(err)
	}
	runs = f.runs()
	if len(runs) != 1 || runs[0].RunID != id || runs[0].State != core.RunStateSucceeded || f.task().Stage != "in-review" {
		t.Fatalf("stage %q and runs %+v, want original successful run %s and review", f.task().Stage, runs, id)
	}
}

func TestManualDriveRecoversAcceptedLegacyCompletion(t *testing.T) {
	f := newFixture(t, devScript)
	delete(f.def.Workflow.Nodes, "review")
	ctx := context.Background()
	j := f.journal()
	id := core.RunID("legacy-completion")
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
	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{Step: true}); err != nil {
		t.Fatal(err)
	}
	if runs := f.runs(); len(runs) != 1 || runs[0].RunID != id || runs[0].State != core.RunStateSucceeded || f.task().Stage != "in-review" {
		t.Fatalf("stage %q and runs %+v, want the accepted completion applied", f.task().Stage, runs)
	}
}

type teardownRecorder struct {
	runtimekit.Executor
	torn chan<- core.RunID
}

func (e teardownRecorder) Teardown(ctx context.Context, id core.RunID) error {
	err := e.Executor.Teardown(ctx, id)
	select {
	case e.torn <- id:
	default:
	}
	return err
}

// A crash after FinishRun and before the teardown leaves a terminal run with its completion.
// Startup recovery must still tear the run's execution down and then drop the completion.
func TestStartupTearsDownTerminalRunLeftByCrash(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()
	f.writeTask("T-1", "Finished task", "done")
	j := f.journal()
	run := runtimekit.RunRecord{RunID: "crashed", Environment: "main", Tracker: "tasks", TaskID: "T-1", Node: "dev", State: core.RunStateRunning}
	if ok, err := j.ClaimRun(ctx, run); !ok || err != nil {
		t.Fatal(ok, err)
	}
	comp := runtimekit.RunCompletion{State: core.RunStateSucceeded, Outcome: "done", Delivery: core.Delivery{Event: core.Event{
		Key: core.EffectKey(core.EventRunFinished, "crashed"), Kind: core.EventRunFinished, Environment: "main", Task: f.ref()}}}
	if ok, err := j.ClaimRunCompletion(ctx, "crashed", comp); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := j.FinishRun(ctx, "crashed", core.RunStateSucceeded, "done", ""); err != nil {
		t.Fatal(err)
	}
	j.Close()

	torn := make(chan core.RunID, 8)
	runtimekit.RegisterExecutor(f.reg, "teardown-recorder", func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		cfg.Type = "worktree"
		e, err := runtimekit.NewExecutor(f.reg, name, cfg)
		return teardownRecorder{Executor: e, torn: torn}, err
	})
	f.setExecutor("host", runtimekit.ExecutorConfig{Type: "teardown-recorder"})
	stop := startDaemon(t, f)
	defer stop()
	waitFor(t, "recovery did not tear the terminal run down", func() bool {
		select {
		case id := <-torn:
			return id == "crashed"
		default:
			return false
		}
	})
	waitFor(t, "recovery did not clear the completion", func() bool {
		j := f.journal()
		defer j.Close()
		pending, err := j.ListPendingCompletions(ctx)
		return err == nil && len(pending) == 0
	})
}

// A publication that can never succeed must not hold the task's node active forever: after a
// bounded number of attempts the run fails and its run.finished is delivered with run_state=failed.
func TestPermanentPublicationFailureFailsTheRun(t *testing.T) {
	f := newFixture(t, devScript)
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

	for attempt := 0; attempt < 20; attempt++ {
		if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{Step: true}); err == nil {
			break
		} else if !strings.Contains(err.Error(), "injected PR open error") {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
	}
	runs := f.runs()
	if len(runs) != 1 || runs[0].State != core.RunStateFailed || runs[0].Outcome != "failed" {
		t.Fatalf("runs = %+v, want the run failed after bounded publish attempts", runs)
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
	f := newFixture(t, devScript)
	pushing, stop := startPausedDaemon(t, f, false)
	select {
	case <-pushing:
	case <-time.After(25 * time.Second):
		t.Fatal("agent did not publish its branch")
	}
	stop()
	runs := f.runs()
	if len(runs) != 1 || runs[0].State != core.RunStateSucceeded || runs[0].Completion != nil {
		t.Fatalf("runs = %+v, want the run finished by the push that began before shutdown", runs)
	}
	if f.pr() == nil {
		t.Fatal("the PR was not opened")
	}
}

// An agent that finishes while the daemon is down has reported its outcome. The restarted daemon
// collects it; it must not delete it and run the agent again.
func TestRestartCollectsOutcomeOfAgentThatFinishedWhileDown(t *testing.T) {
	f := newFixture(t, devScript)
	// The review start would race the stop below; this test only asserts the recovered dev run.
	delete(f.def.Workflow.Nodes, "review")
	script := filepath.Join(t.TempDir(), "agent.sh")
	body := `#!/bin/sh
set -eu
case "$1" in
start)
  printf '%s\n' "$PWD" > "$FACTORY_OUT/ready"
  while :; do sleep 1; done
  ;;
resume)
  echo "the finished agent must not run again" >&2
  exit 1
  ;;
esac
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	f.setAgent("dev", runtimekit.AgentSpec{Role: "dev", Harness: "command", Settings: map[string]any{
		"binary": script, "args": []any{"start", "{session_id}", "{run_id}"},
		"resume_args": []any{"resume", "{session_id}", "{run_id}"},
	}})
	if err := f.journal().Close(); err != nil {
		t.Fatal(err)
	}
	stop := startDaemon(t, f)
	var run runtimekit.RunRecord
	var outDir string
	waitFor(t, "agent did not save its session", func() bool {
		for _, r := range f.runs() {
			if r.Node == "dev" && r.Recovery != nil && r.Recovery.SessionID != "" {
				sd, _ := statekit.NewStateDir(f.def.Factory.Name)
				outDir = sd.RunOutDir(string(r.RunID))
				if _, err := os.Stat(filepath.Join(outDir, "ready")); err == nil {
					run = r
					return true
				}
			}
		}
		return false
	})
	stop()
	// What the agent leaves behind when it finishes after its daemon is gone.
	work, err := os.ReadFile(filepath.Join(outDir, "ready"))
	if err != nil {
		t.Fatal(err)
	}
	dir := strings.TrimSpace(string(work))
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "main.go"}, {"commit", "-q", "-m", "feat: add main"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@b", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@b")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	if err := os.WriteFile(filepath.Join(outDir, "outcome.json"), []byte(`{"outcome":"done"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	stop = startDaemon(t, f)
	waitFor(t, "restart did not complete the run", func() bool { return f.task().Stage != "in-dev" })
	stop()
	runs := f.runs()
	if len(runs) != 1 || runs[0].RunID != run.RunID || runs[0].State != core.RunStateSucceeded || runs[0].Outcome != "done" {
		t.Fatalf("runs = %+v, want the original run succeeded with its own outcome", runs)
	}
}

// crashJournal refuses to record how a run ended while down is set, so a stopped daemon leaves
// its runs active as a crash would.
type crashJournal struct {
	Journal
	down *atomic.Bool
}

var errCrashed = errors.New("injected crash")

func (j crashJournal) ClaimRunCompletion(ctx context.Context, id core.RunID, c runtimekit.RunCompletion) (bool, error) {
	if j.down.Load() {
		return false, errCrashed
	}
	return j.Journal.ClaimRunCompletion(ctx, id, c)
}

func (j crashJournal) FinishRun(ctx context.Context, id core.RunID, st core.RunState, outcome, note string) error {
	if j.down.Load() {
		return errCrashed
	}
	return j.Journal.FinishRun(ctx, id, st, outcome, note)
}

// A stale run that cannot be resumed, or one that was cancelled, has no use for its orphan:
// restart stops it and frees the task's node at once, instead of waiting until the orphan exits.
func TestRestartStopsOrphanOfRunThatCannotResume(t *testing.T) {
	for _, mode := range []string{"stale", "cancelled"} {
		t.Run(mode, func(t *testing.T) { restartStopsOrphan(t, mode == "cancelled") })
	}
}

func restartStopsOrphan(t *testing.T, cancelled bool) {
	f := newFixture(t, devScript)
	f.setAgent("dev", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": `sleep 600`}})
	var down atomic.Bool
	down.Store(true)
	f.reg.RegisterJournal("crash", func(_ string, cfg core.JournalConfig) (core.DeliveryJournal, error) {
		j, err := f.reg.NewJournal("sqlite", cfg)
		return crashJournal{Journal: fullJournal(j), down: &down}, err
	})
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Journal = "crash"
	f.def.Factory.Surfaces["local"] = cfg
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.surf = surf
	if err := f.journal().Close(); err != nil {
		t.Fatal(err)
	}
	stop := startDaemon(t, f)
	waitFor(t, "agent did not start", func() bool {
		for _, r := range f.runs() {
			if r.Node == "dev" && r.State == core.RunStateRunning {
				return true
			}
		}
		return false
	})
	stop()
	runs := f.runs()
	if len(runs) != 1 || !runs[0].Active() || runs[0].Recovery != nil {
		t.Fatalf("runs = %+v, want one active run without a saved session", runs)
	}
	// The agent was not stopped, because recording its end failed: it is an orphan now.
	pid, err := strconv.Atoi(runs[0].ExternalID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	down.Store(false)
	if cancelled {
		j := f.journal()
		note := runtimekit.RunCompletion{State: core.RunStateCancelled, Note: "cancelled by run.cancel"}
		if ok, err := j.ClaimRunCompletion(context.Background(), runs[0].RunID, note); !ok || err != nil {
			t.Fatal(ok, err)
		}
		j.Close()
	}

	stop = startDaemon(t, f)
	defer stop()
	waitFor(t, "restart waited for the orphan instead of stopping it", func() bool {
		for _, r := range f.runs() {
			if r.RunID == runs[0].RunID {
				return !r.Active()
			}
		}
		return false
	})
	waitFor(t, "the orphan is still running", func() bool { return errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH) })
}

func TestFinishedRunLeavesNoPendingCompletion(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()
	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if f.task().Stage != "done" {
		t.Fatalf("stage = %q, want done", f.task().Stage)
	}
	j := f.journal()
	defer j.Close()
	pending, err := j.ListPendingCompletions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("pending completions = %+v, want empty", pending)
	}
}

func TestShutdownPreservesRecoverableRun(t *testing.T) {
	f := newFixture(t, devScript)
	started := filepath.Join(t.TempDir(), "started")
	script := filepath.Join(t.TempDir(), "agent.sh")
	body := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "start" ]; then
  echo "sess-shutdown-1"
  touch %q
  trap 'exit 0' TERM INT
  while :; do sleep 0.05; done
fi
printf '{"outcome":"done","summary":"resumed ok"}' > "$FACTORY_OUT/outcome.json"
`, started)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	delete(f.def.Workflow.Nodes, "review")
	f.setAgent("dev", runtimekit.AgentSpec{Role: "dev", Harness: "command", Settings: map[string]any{
		"binary":        script,
		"session_regex": `^(sess-\S+)$`,
		"args":          []any{"start"},
		"resume_args":   []any{"{session_id}"},
	}})

	stop := startDaemon(t, f)
	waitFor(t, "agent did not start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	stop()

	runs := f.runs()
	if len(runs) != 1 || !runs[0].Active() || runs[0].Recovery == nil || runs[0].Recovery.SessionID != "sess-shutdown-1" {
		t.Fatalf("runs after shutdown = %+v, want one active recoverable run with sess-shutdown-1", runs)
	}
	originalID := runs[0].RunID

	stop = startDaemon(t, f)
	waitFor(t, "recovered session did not finish task", func() bool { return f.task().Stage == "in-review" })
	stop()
	runs = f.runs()
	if len(runs) != 1 || runs[0].RunID != originalID || runs[0].State != core.RunStateSucceeded {
		t.Fatalf("runs after recovery = %+v, want original run %s succeeded", runs, originalID)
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
	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{}); err == nil {
		t.Fatal("expected infrastructure launch error on first attempt")
	}
	runs := f.runs()
	if len(runs) != 1 || runs[0].State != core.RunStateLost || f.task().Stage != "in-dev" {
		t.Fatalf("after infra failure: runs=%+v stage=%q, want 1 lost run in in-dev", runs, f.task().Stage)
	}

	// Fix infrastructure and re-drive: the same start_key must be reclaimed and move the task forward.
	fail.Store(false)
	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{}); err != nil {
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
