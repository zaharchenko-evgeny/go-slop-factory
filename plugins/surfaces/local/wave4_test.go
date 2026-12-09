package local_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

func TestUnifiedSQLiteCompletionAndNoFileDir(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()
	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if f.task().Stage != "done" {
		t.Fatalf("stage = %q, want done", f.task().Stage)
	}
	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sd.Root(), "run-completions")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no run-completions dir, stat err = %v", err)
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

func TestWaveTrackerSettlesCompletedWaveBeforeNextFinishes(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()

	fastScript := `printf '{"outcome":"done","summary":"fast done"}' > "$FACTORY_OUT/outcome.json"`
	slowWaitFile := filepath.Join(t.TempDir(), "fast-settled")
	slowScript := fmt.Sprintf(`set -e
i=0
while [ ! -f %q ] && [ $i -lt 300 ]; do
  sleep 0.02
  i=$((i+1))
done
test -f %q
printf '{"outcome":"done","summary":"slow done"}' > "$FACTORY_OUT/outcome.json"`, slowWaitFile, slowWaitFile)

	f.def.Factory.Agents["fast"] = core.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": fastScript}}
	f.def.Factory.Agents["slow"] = core.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": slowScript}}
	f.def.Workflow.Nodes = map[string]core.NodeSpec{
		"fast": {Agent: "fast", On: []string{core.EventStageChanged}, When: "task.stage == 'in-dev'", Output: core.OutputReadOnly,
			Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"comment.put": "fast completed"}}}}},
		"slow": {Agent: "slow", On: []string{core.EventStageChanged}, When: "task.stage == 'in-dev'", Output: core.OutputReadOnly,
			Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}},
	}

	var completedFast atomic.Bool
	go func() {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			j := f.journal()
			runs, _ := j.ListRuns(ctx, 10)
			pending, _ := j.PendingEvents(ctx)
			_ = j.Close()
			var fastRun core.RunID
			for _, r := range runs {
				if r.Node == "fast" && r.State == core.RunStateSucceeded {
					fastRun = r.RunID
				}
			}
			if fastRun != "" {
				stillPending := false
				for _, d := range pending {
					if strings.Contains(d.Event.Key, string(fastRun)) {
						stillPending = true
					}
				}
				if !stillPending {
					completedFast.Store(true)
					_ = os.WriteFile(slowWaitFile, []byte("ok"), 0o644)
					return
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
	}()

	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if !completedFast.Load() {
		t.Fatal("fast run.finished was not settled before slow finished")
	}
	if f.task().Stage != "done" {
		t.Fatalf("stage = %q, want done", f.task().Stage)
	}
}

func TestParallelWritableNodesDisambiguateBranches(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()

	// Both writable nodes target the exact same ResultsBranchPrefix without {node} in branch_pattern.
	scriptA := `set -e
echo "from a" > a.txt
git add a.txt
git commit -q -m "feat: a"
printf '{"outcome":"done","summary":"a done"}' > "$FACTORY_OUT/outcome.json"`
	scriptB := `set -e
echo "from b" > b.txt
git add b.txt
git commit -q -m "feat: b"
printf '{"outcome":"done","summary":"b done"}' > "$FACTORY_OUT/outcome.json"`

	f.def.Factory.Agents["coder_a"] = core.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": scriptA}}
	f.def.Factory.Agents["coder_b"] = core.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": scriptB}}
	f.def.Workflow.Nodes = map[string]core.NodeSpec{
		"coder_a": {Agent: "coder_a", On: []string{core.EventStageChanged}, When: "task.stage == 'in-dev'",
			Output: core.OutputPushToNewBranch, ResultsBranchPrefix: "feat",
			Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"comment.put": "a"}}}}},
		"coder_b": {Agent: "coder_b", On: []string{core.EventStageChanged}, When: "task.stage == 'in-dev'",
			Output: core.OutputPushToNewBranch, ResultsBranchPrefix: "feat",
			Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"comment.put": "b"}}}}},
	}

	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{Step: true}); err != nil {
		t.Fatal(err)
	}
	runs := f.runs()
	if len(runs) != 2 {
		t.Fatalf("runs = %d, want 2: %+v", len(runs), runs)
	}
	for _, r := range runs {
		if r.State != core.RunStateSucceeded {
			t.Fatalf("run %s (%s) state = %s note = %q full=%+v", r.RunID, r.Node, r.State, r.Note, r)
		}
	}
	out := git(t, filepath.Join(f.vcsDir, "app.git"), "branch", "--list", "feat/*")
	if !strings.Contains(out, "--coder-a") || !strings.Contains(out, "--coder-b") {
		t.Fatalf("branches = %q, want both --coder-a and --coder-b disambiguated", out)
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
	f.def.Factory.Agents["dev"] = core.AgentSpec{Role: "dev", Harness: "command", Settings: map[string]any{
		"binary":        script,
		"session_regex": `^(sess-\S+)$`,
		"args":          []any{"start"},
		"resume_args":   []any{"{session_id}"},
	}}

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
