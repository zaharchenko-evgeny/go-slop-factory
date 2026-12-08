package local_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"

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
	f.def.Factory.Agents["dev"] = core.AgentSpec{Role: "dev", Harness: "command", Settings: map[string]any{
		"binary": script, "args": []any{"start", "{session_id}", "{run_id}"},
		"resume_args": []any{"resume", "{session_id}", "{run_id}"},
	}}
	if err := f.journal().Close(); err != nil {
		t.Fatal(err)
	}
	stop := startDaemon(t, f)
	var before core.RunRecord
	waitFor(t, "agent did not save its session and create an uncommitted file", func() bool {
		for _, run := range f.runs() {
			if run.Node == "dev" && run.Recovery != nil && run.Recovery.SessionID != "" {
				sd, _ := state.NewStateDir(f.def.Factory.Name)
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

type pausePublication struct {
	vcs.VCS
	pushed chan struct{}
	once   *atomic.Bool
}

func (p pausePublication) PushBranch(ctx context.Context, worktree, branch string) (string, error) {
	head, err := p.VCS.PushBranch(ctx, worktree, branch)
	if err != nil || !p.once.CompareAndSwap(false, true) {
		return head, err
	}
	// A later workspace preparation fetches every branch into the shared mirror.
	cmd := exec.CommandContext(ctx, "git", "fetch", "origin", "+refs/heads/*:refs/remotes/origin/*")
	cmd.Dir = worktree
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("refresh mirror after push: %s: %w", out, err)
	}
	close(p.pushed)
	<-ctx.Done()
	return "", ctx.Err()
}

func TestRestartCompletesPublicationAfterPush(t *testing.T) {
	f := newFixture(t, devScript)
	original := f.def.Factory.VCS["git"]
	var first atomic.Bool
	pushed := make(chan struct{})
	vcs.RegisterAdapter(f.reg, "pause-publication", func(name string, cfg vcs.Config) (vcs.VCS, error) {
		inner, err := vcs.NewAdapter(f.reg, name, original)
		return pausePublication{VCS: inner, pushed: pushed, once: &first}, err
	})
	f.def.Factory.VCS["git"] = core.ProviderConfig{Adapter: "pause-publication"}
	script := filepath.Join(t.TempDir(), "agent.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+devScript), 0o755); err != nil {
		t.Fatal(err)
	}
	f.def.Factory.Agents["dev"] = core.AgentSpec{Role: "dev", Harness: "command", Settings: map[string]any{
		"binary": script, "args": []any{"{session_id}"},
		// If recovery starts the agent again, the second git commit fails.
		"resume_args": []any{"{session_id}"},
	}}
	stop := startDaemon(t, f)
	select {
	case <-pushed:
	case <-time.After(25 * time.Second):
		t.Fatal("first agent did not publish its branch")
	}
	stop()
	runs := f.runs()
	if len(runs) != 1 || !runs[0].Active() || runs[0].Recovery == nil ||
		runs[0].Recovery.Completion == nil || !runs[0].Recovery.Completion.Publish {
		t.Fatalf("interrupted publication = %+v", runs)
	}
	originalRun := runs[0].RunID

	stop = startDaemon(t, f)
	waitFor(t, "saved completion did not advance the task", func() bool { return f.task().Stage != "in-dev" })
	stop()
	f.def.Factory.VCS["git"] = original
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
