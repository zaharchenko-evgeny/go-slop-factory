package local_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/none"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// openTestPR pushes a commit on the task's canonical branch and opens a PR in the local-git VCS,
// so rules like `pr != null` (including pr.mirror_stage) match on every probe.
func (f *fixture) openTestPR(branch string) {
	f.t.Helper()
	ctx := context.Background()
	work := filepath.Join(f.t.TempDir(), "pr-seed")
	git(f.t, f.root, "clone", filepath.Join(f.vcsDir, "app.git"), work)
	git(f.t, work, "config", "user.email", "test@example.com")
	git(f.t, work, "config", "user.name", "Test")
	git(f.t, work, "checkout", "-b", branch)
	if err := os.WriteFile(filepath.Join(work, "seed.txt"), []byte("seed\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
	git(f.t, work, "add", "seed.txt")
	git(f.t, work, "commit", "-q", "-m", "seed PR branch")
	v, err := vcs.NewAdapter(f.reg, "git", vcsProvider(f, "git"))
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := v.PushBranch(ctx, work, branch); err != nil {
		f.t.Fatalf("push seed branch: %v", err)
	}
	if err := v.Apply(ctx, core.Effect{
		Key:    "seed-pr:" + branch,
		Kind:   vcs.EffectPROpen,
		Target: vcs.PRTarget("main", "app", branch),
		Args:   map[string]any{"title": "Seed PR", "base": "main"},
	}); err != nil {
		f.t.Fatalf("open seed PR: %v", err)
	}
}

func (f *fixture) writeTaskFrontmatter(id, frontmatter string) {
	f.t.Helper()
	if err := os.MkdirAll(f.tasksDir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	body := "---\n" + strings.TrimSpace(frontmatter) + "\n---\n\nTask body.\n"
	if err := os.WriteFile(filepath.Join(f.tasksDir, id+".md"), []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// TestRepeatingEarlyProbeDoesNotStarveReconcile proves that an early repeating probe effect
// (pr.mirror_stage on stage.changed) cannot starve a quiescent task's schedule.tick /
// ReconcileDecide pass (evidence, working-stage timeout, waiting-stage exit) or probeStageStart.
func TestRepeatingEarlyProbeDoesNotStarveReconcile(t *testing.T) {
	mirrorRule := core.RawRule{
		ID: "mirror-stage", On: []string{core.EventStageChanged},
		When: `pr != null`,
		Do:   effects{{"pr.mirror_stage": "$task.stage"}},
	}

	t.Run("evidence", func(t *testing.T) {
		f := newFixture(t, `exit 1`)
		f.openTestPR("factory/t-1-add-main")
		f.writeTaskFrontmatter("T-1", `
id: T-1
title: Add main
stage: in-dev
labels: [evidence-ready]
`)
		f.def.Workflow = core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final:   []string{"done"},
				Waiting: map[string]core.WaitingStageSpec{"in-review": {Wait: "false"}},
				Working: map[string]core.WorkingStageSpec{
					"in-dev": {Node: "dev", Timeout: "1h", Evidence: `"evidence-ready" in task.labels`, NextOnEvidence: "in-review"},
				},
			},
			Rules: []core.RawRule{mirrorRule},
			Nodes: map[string]core.NodeSpec{
				"dev": {Agent: "dev", On: []string{trackerkit.EventLabelAdded}, Filters: map[string]string{"label": "go"},
					When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
					Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "in-review"}}}}},
			},
		}
		ctx := context.Background()
		// Also queue an initial delivery that hits pr.mirror_stage so prevProbeSig is populated
		// before probeTask runs schedule.tick.
		j := f.journal()
		if ok, err := j.AcceptEvent(ctx, core.Delivery{Event: core.Event{
			Key: "mirror-first", Kind: core.EventStageChanged, Environment: "main", Task: f.ref(),
		}}); !ok || err != nil {
			t.Fatalf("accept mirror-first: %v, %v", ok, err)
		}
		j.Close()

		if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err != nil {
			t.Fatalf("RunTask: %v", err)
		}
		if got := f.task().Stage; got != "in-review" {
			t.Fatalf("stage = %q, want in-review (evidence must run despite pr.mirror_stage)", got)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		f := newFixture(t, `exit 1`)
		f.openTestPR("factory/t-1-add-main")
		stale := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
		f.writeTaskFrontmatter("T-1", fmt.Sprintf(`
id: T-1
title: Add main
stage: in-dev
stage_since: %s
`, stale))
		f.def.Workflow = core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final:   []string{"done"},
				Waiting: map[string]core.WaitingStageSpec{"blocked": {Wait: "false"}},
				Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "dev", Timeout: "30m"}},
			},
			Rules: []core.RawRule{
				mirrorRule,
				{
					ID: "timeout-to-blocked", On: []string{core.EventRunLost},
					When: `task.stage == "in-dev"`,
					Do:   effects{{"stage.set": "blocked"}},
				},
			},
			Nodes: map[string]core.NodeSpec{
				"dev": {Agent: "dev", On: []string{trackerkit.EventLabelAdded}, Filters: map[string]string{"label": "go"},
					When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
					Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}},
			},
		}
		if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
			t.Fatalf("RunTask: %v", err)
		}
		if got := f.task().Stage; got != "blocked" {
			t.Fatalf("stage = %q, want blocked (working-stage timeout must run despite pr.mirror_stage)", got)
		}
	})

	t.Run("waiting_exit", func(t *testing.T) {
		f := newFixture(t, `exit 1`)
		f.openTestPR("factory/t-1-add-main")
		f.writeTaskFrontmatter("T-1", `
id: T-1
title: Add main
stage: waiting
labels: [unblocked]
`)
		f.def.Workflow = core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final:   []string{"done"},
				Waiting: map[string]core.WaitingStageSpec{"waiting": {Wait: `"unblocked" in task.labels`}},
			},
			Rules: []core.RawRule{
				mirrorRule,
				{
					ID: "wake-waiting", On: []string{trackerkit.EventHumanComment},
					When: `task.stage == "waiting" && "unblocked" in task.labels`,
					Do:   effects{{"stage.set": "done"}},
				},
			},
		}
		if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
			t.Fatalf("RunTask: %v", err)
		}
		if got := f.task().Stage; got != "done" {
			t.Fatalf("stage = %q, want done (waiting-stage exit must run despite pr.mirror_stage)", got)
		}
	})

	t.Run("self_heal_lost_start", func(t *testing.T) {
		f := newFixture(t, devScript)
		f.openTestPR("factory/t-1-add-main")
		f.writeTask("T-1", "Add main", "in-dev")
		f.setAgent("bot", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}})
		f.def.Workflow = core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final:   []string{"done"},
				Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "bot", Timeout: "1h"}},
			},
			Rules: []core.RawRule{mirrorRule},
			Nodes: map[string]core.NodeSpec{
				"bot": {Agent: "bot", On: []string{trackerkit.EventLabelAdded}, Filters: map[string]string{"label": "go"},
					When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
					Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}},
			},
		}
		if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
			t.Fatalf("RunTask: %v", err)
		}
		if got := f.task().Stage; got != "done" {
			t.Fatalf("stage = %q, want done (probeStageStart must self-heal despite pr.mirror_stage)", got)
		}
		if runs := f.runs(); len(runs) != 1 || runs[0].State != core.RunStateSucceeded {
			t.Fatalf("runs = %+v, want 1 succeeded run", runs)
		}
	})
}

type failFirstStartExecutor struct {
	runtimekit.Executor
	starts    *atomic.Int32
	teardowns *atomic.Int32
}

func (e failFirstStartExecutor) Start(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	if e.starts.Add(1) == 1 {
		return runtimekit.RunHandle{}, errors.New("container vanished: lost sandbox")
	}
	return e.Executor.Start(ctx, ws, cmd)
}

func (e failFirstStartExecutor) Teardown(ctx context.Context, id core.RunID) error {
	e.teardowns.Add(1)
	return e.Executor.Teardown(ctx, id)
}

// TestInterruptedRunRecoveryAndWorkspaceCleanup verifies that an interrupted run (daemon restart,
// host sleep transient error, or lost container launch) is marked lost, its workspace is cleaned up,
// and the next reconcile tick starts a fresh run from tracker state.
func TestInterruptedRunRecoveryAndWorkspaceCleanup(t *testing.T) {
	t.Run("daemon_restart_cleans_workspace_and_restarts_from_tracker", func(t *testing.T) {
		f := newFixture(t, devScript)
		delete(f.def.Workflow.Nodes, "review")
		ctx := context.Background()
		key := f.devStartKey()
		j := f.journal()
		staleID := core.RunID("run-orphaned-restart")
		if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{
			RunID: staleID, Factory: f.def.Factory.Name, Environment: "main",
			Tracker: "tasks", TaskID: "T-1", Stage: "in-dev", Node: "dev",
			StartKey: key, State: core.RunStateRunning,
		}); !ok || err != nil {
			t.Fatalf("claim stale run: %v, %v", ok, err)
		}
		j.Close()

		sd, err := statekit.NewStateDir(f.def.Factory.Name)
		if err != nil {
			t.Fatal(err)
		}
		wm := common.ManagerFor(sd.Root(), "")
		staleWS := wm.RunRoot(f.def.Factory.Name, staleID)
		if err := os.MkdirAll(filepath.Join(staleWS, "app"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staleWS, "app", "stale.tmp"), []byte("stale"), 0o644); err != nil {
			t.Fatal(err)
		}

		if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err != nil {
			t.Fatalf("RunTask after restart: %v", err)
		}
		if _, err := os.Stat(staleWS); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale workspace %s still exists after recovery: %v", staleWS, err)
		}
		if got := f.task().Stage; got != "in-review" {
			t.Fatalf("stage = %q, want in-review", got)
		}
		runs := f.runs()
		if len(runs) != 2 {
			t.Fatalf("runs = %+v, want 2 (1 lost + 1 fresh succeeded)", runs)
		}
		if runs[1].RunID != staleID || runs[1].State != core.RunStateLost {
			t.Fatalf("older run = %+v, want %s lost", runs[1], staleID)
		}
		if runs[0].State != core.RunStateSucceeded {
			t.Fatalf("fresh run = %+v, want succeeded", runs[0])
		}
		if left := f.worktreeLeftovers(); len(left) != 0 {
			t.Fatalf("worktree leftovers = %v, want none", left)
		}
	})

	t.Run("host_sleep_transient_error_marks_lost_and_retries_cleanly", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "attempt")
		script := fmt.Sprintf(`set -e
if [ ! -f %q ]; then
  touch %q
  echo "dirty-from-sleep" > sleep-leftover.txt
  echo "error: token refresh failed (host sleep)" >&2
  exit 1
fi
test ! -e sleep-leftover.txt
%s`, marker, marker, devScript)
		f := newFixture(t, script)
		delete(f.def.Workflow.Nodes, "review")
		ctx := context.Background()

		if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err == nil {
			t.Fatal("first drive should return transient infra error")
		}
		runs := f.runs()
		if len(runs) != 1 || runs[0].State != core.RunStateLost {
			t.Fatalf("runs after transient error = %+v, want 1 lost run", runs)
		}
		if left := f.worktreeLeftovers(); len(left) != 0 {
			t.Fatalf("worktree leftovers after lost run = %v, want none", left)
		}
		if got := f.task().Stage; got != "in-dev" {
			t.Fatalf("stage after transient error = %q, want in-dev", got)
		}

		// Next reconcile drive starts a fresh run from tracker state.
		if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err != nil {
			t.Fatalf("second drive: %v", err)
		}
		if got := f.task().Stage; got != "in-review" {
			t.Fatalf("stage after retry = %q, want in-review", got)
		}
		runs = f.runs()
		if len(runs) != 2 || runs[1].State != core.RunStateLost || runs[0].State != core.RunStateSucceeded {
			t.Fatalf("runs = %+v, want lost then succeeded", runs)
		}
		if left := f.worktreeLeftovers(); len(left) != 0 {
			t.Fatalf("worktree leftovers after retry = %v, want none", left)
		}
	})

	t.Run("lost_container_marks_lost_cleans_up_and_retries", func(t *testing.T) {
		f := newFixture(t, devScript)
		delete(f.def.Workflow.Nodes, "review")
		var starts, teardowns atomic.Int32
		runtimekit.RegisterExecutor(f.reg, "fail-first-start", func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
			cfg.Type = "worktree"
			e, err := runtimekit.NewExecutor(f.reg, name, cfg)
			return failFirstStartExecutor{Executor: e, starts: &starts, teardowns: &teardowns}, err
		})
		f.setExecutor("host", runtimekit.ExecutorConfig{Type: "fail-first-start"})
		ctx := context.Background()

		if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err == nil {
			t.Fatal("first drive should fail when container vanishes")
		}
		if teardowns.Load() < 1 {
			t.Fatalf("teardowns = %d, want >= 1 after lost container", teardowns.Load())
		}
		if runs := f.runs(); len(runs) != 1 || runs[0].State != core.RunStateLost {
			t.Fatalf("runs after lost container = %+v, want 1 lost run", runs)
		}
		if left := f.worktreeLeftovers(); len(left) != 0 {
			t.Fatalf("worktree leftovers after lost container = %v, want none", left)
		}

		if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err != nil {
			t.Fatalf("reconcile retry after lost container: %v", err)
		}
		if got := f.task().Stage; got != "in-review" {
			t.Fatalf("stage = %q, want in-review", got)
		}
		if runs := f.runs(); len(runs) != 2 || runs[1].State != core.RunStateLost || runs[0].State != core.RunStateSucceeded {
			t.Fatalf("runs = %+v, want lost then succeeded", runs)
		}
	})
}

// TestLocalJournalModesSynchronousOutcomeAndCleanCheckout exercises both journal: sqlite and
// journal: none on local across a full multi-round cycle with stage re-entry (in-dev -> in-review
// -> in-dev -> in-review -> done), verifying synchronous factory outcome, one handoff per run,
// zero stale workspace/env state on reuse, and zero artifacts left in project checkouts.
func TestLocalJournalModesSynchronousOutcomeAndCleanCheckout(t *testing.T) {
	for _, journalMode := range []string{"sqlite", none.Name} {
		t.Run("journal="+journalMode, func(t *testing.T) {
			logFile := filepath.Join(t.TempDir(), "runs.log")
			devMulti := fmt.Sprintf(`set -e
test -z "${FACTORY_OUT:-}"
test ! -e outcome.json
test ! -e run-context.json
test ! -e scratch-from-prev-run.tmp
echo "scratch" > scratch-from-prev-run.tmp
printf 'dev:%%s\n' "$FACTORY_RUN_ID" >> %q
echo "round-$FACTORY_RUN_ID" >> main.go
git add main.go
git commit -q -m "feat: $FACTORY_RUN_ID"
rm -f scratch-from-prev-run.tmp
factory outcome done --note "dev done"`, logFile)

			reviewFlag := filepath.Join(t.TempDir(), "reviewed-once")
			reviewMulti := fmt.Sprintf(`set -e
test -z "${FACTORY_OUT:-}"
test ! -e outcome.json
test ! -e run-context.json
printf 'review:%%s\n' "$FACTORY_RUN_ID" >> %q
if [ ! -f %q ]; then
  touch %q
  factory outcome reject --note "needs another round"
else
  factory outcome approve --note "lgtm"
fi`, logFile, reviewFlag, reviewFlag)

			f := newFixture(t, devMulti)
			f.setAgent("reviewer", runtimekit.AgentSpec{Role: "reviewer", Harness: "shell", Settings: map[string]any{"command": reviewMulti}})
			f.def.Workflow.Nodes["review"] = core.NodeSpec{
				Agent: "reviewer", On: []string{core.EventStageChanged}, Config: map[string]any{"output": "read-only"},
				When: "task.stage == 'in-review' && pr != null && !pr.approved_at_head && !pr.changes_requested_at_head",
				Outcomes: map[string]core.OutcomeSpec{
					"approve": {Do: effects{{"review.put": map[string]any{"verdict": "approve", "expect": map[string]any{"head": "$pr.head"}}}}},
					"reject":  {Do: effects{{"stage.set": "in-dev"}}},
				},
			}
			if journalMode == none.Name {
				if err := f.reg.Register(none.Plugin()); err != nil {
					t.Fatal(err)
				}
				cfg := f.def.Factory.Surfaces["local"]
				cfg.Journal = none.Name
				f.def.Factory.Surfaces["local"] = cfg
				surf, err := f.reg.NewSurface("local", cfg)
				if err != nil {
					t.Fatal(err)
				}
				f.surf = surf
			}

			ctx := context.Background()
			if err := f.surf.Apply(ctx, f.sync(), core.Plan{}); err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err != nil {
				t.Fatalf("RunTask: %v", err)
			}
			if got := f.task(); got.Stage != "done" || !got.Closed {
				t.Fatalf("task = stage %q closed %v, want done/closed", got.Stage, got.Closed)
			}
			if pr := f.pr(); pr == nil || !pr.Merged {
				t.Fatalf("pr = %+v, want merged", pr)
			}

			rawLog, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatalf("read run log: %v", err)
			}
			lines := strings.Fields(strings.TrimSpace(string(rawLog)))
			if len(lines) != 4 {
				t.Fatalf("runs = %v, want 4 runs (dev, review, dev, review)", lines)
			}
			seenIDs := map[string]bool{}
			for i, wantPrefix := range []string{"dev:", "review:", "dev:", "review:"} {
				if !strings.HasPrefix(lines[i], wantPrefix) {
					t.Fatalf("run %d = %q, want prefix %q (all: %v)", i, lines[i], wantPrefix, lines)
				}
				id := strings.TrimPrefix(lines[i], wantPrefix)
				if id == "" || seenIDs[id] {
					t.Fatalf("run %d reused or empty FACTORY_RUN_ID %q (all: %v)", i, id, lines)
				}
				seenIDs[id] = true
			}

			// Verify zero artifacts left in the merged repo tree or definition checkout.
			tree := f.appGit("ls-tree", "-r", "--name-only", "main")
			for _, forbidden := range []string{"outcome.json", "run-context.json", "scratch-from-prev-run.tmp"} {
				if strings.Contains(tree, forbidden) {
					t.Fatalf("merged repo tree contains forbidden artifact %q:\n%s", forbidden, tree)
				}
			}
			for _, forbidden := range []string{"outcome.json", "run-context.json"} {
				if _, err := os.Stat(filepath.Join(f.def.Dir, forbidden)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("definition dir contains forbidden artifact %q", forbidden)
				}
			}
			if left := f.worktreeLeftovers(); len(left) != 0 {
				t.Fatalf("worktree leftovers = %v, want none", left)
			}

			sd, err := statekit.NewStateDir(f.def.Factory.Name)
			if err != nil {
				t.Fatal(err)
			}
			journalFiles, _ := filepath.Glob(sd.File(statekit.DefaultJournalFile) + "*")
			if journalMode == none.Name && len(journalFiles) != 0 {
				t.Fatalf("journal=none wrote journal files: %v", journalFiles)
			}
			if journalMode == "sqlite" && len(journalFiles) == 0 {
				t.Fatal("journal=sqlite wrote no journal file")
			}
		})
	}
}

// TestLocalJournalNoneEnforcesUsageCaps proves that journal: none keeps per-ticket usage in its
// in-memory run store, so each usage cap trips on_exceeded instead of silently turning off, and
// that no journal file is written.
func TestLocalJournalNoneEnforcesUsageCaps(t *testing.T) {
	for _, tc := range []struct {
		name     string
		limits   func(*core.LimitsConfig)
		wantRuns []string
	}{
		{"max_cost_usd_per_ticket", func(l *core.LimitsConfig) { l.MaxCostUSDPerTicket = 2.00 }, []string{"dev"}},
		{"agent_runs_per_ticket", func(l *core.LimitsConfig) { l.AgentRunsPerTicket = 1 }, []string{"dev"}},
		{"fix_rounds", func(l *core.LimitsConfig) { l.FixRounds, l.FixNodes = 1, []string{"dev"} }, []string{"dev", "review"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logFile := filepath.Join(t.TempDir(), "runs.log")
			dev := fmt.Sprintf(`set -e
echo "round-$FACTORY_RUN_ID" >> main.go
git add main.go
git commit -q -m "feat: $FACTORY_RUN_ID"
echo dev >> %q
printf '{"type":"result","total_cost_usd":2.50,"usage":{"input_tokens":500,"output_tokens":100}}\n'
factory outcome done --note "dev done"`, logFile)
			// The second review approves, so a cap that never trips ends the task done, not blocked.
			reviewFlag := filepath.Join(t.TempDir(), "reviewed-once")
			review := fmt.Sprintf(`set -e
echo review >> %q
if [ ! -f %q ]; then
  touch %q
  factory outcome reject --note "needs another round"
else
  factory outcome approve --note "lgtm"
fi`, logFile, reviewFlag, reviewFlag)

			f := newFixture(t, dev)
			f.setAgent("reviewer", runtimekit.AgentSpec{Role: "reviewer", Harness: "shell", Settings: map[string]any{"command": review}})
			reviewNode := f.def.Workflow.Nodes["review"]
			reviewNode.Outcomes["reject"] = core.OutcomeSpec{Do: effects{{"stage.set": "in-dev"}}}
			f.def.Workflow.Nodes["review"] = reviewNode
			f.def.Workflow.Stages.Waiting["blocked"] = core.WaitingStageSpec{Wait: "task.last_human_comment_after_bot"}
			f.def.Workflow.Settings.Limits.OnExceeded = effects{{"stage.set": "blocked"}}
			tc.limits(&f.def.Workflow.Settings.Limits)
			if err := f.reg.Register(none.Plugin()); err != nil {
				t.Fatal(err)
			}
			cfg := f.def.Factory.Surfaces["local"]
			cfg.Journal = none.Name
			f.def.Factory.Surfaces["local"] = cfg
			surf, err := f.reg.NewSurface("local", cfg)
			if err != nil {
				t.Fatal(err)
			}
			f.surf = surf

			ctx := context.Background()
			if err := f.surf.Apply(ctx, f.sync(), core.Plan{}); err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err != nil {
				t.Fatalf("RunTask: %v", err)
			}
			if got := f.task().Stage; got != "blocked" {
				t.Fatalf("stage = %q, want blocked by %s", got, tc.name)
			}
			rawLog, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatalf("read run log: %v", err)
			}
			if runs := strings.Fields(string(rawLog)); !slices.Equal(runs, tc.wantRuns) {
				t.Fatalf("runs = %v, want %v", runs, tc.wantRuns)
			}

			sd, err := statekit.NewStateDir(f.def.Factory.Name)
			if err != nil {
				t.Fatal(err)
			}
			if files, _ := filepath.Glob(sd.File(statekit.DefaultJournalFile) + "*"); len(files) != 0 {
				t.Fatalf("journal=none wrote journal files: %v", files)
			}
		})
	}
}
