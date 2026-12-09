package local_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestCompletedWaveSettlesBeforeSiblingWaveFinishes(t *testing.T) {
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

	f.setAgent("fast", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": fastScript}})
	f.setAgent("slow", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": slowScript}})
	f.def.Workflow.Nodes = map[string]core.NodeSpec{
		"fast": {Agent: "fast", On: []string{core.EventStageChanged}, When: "task.stage == 'in-dev'", Config: map[string]any{"output": "read-only"},
			Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"comment.put": "fast completed"}}}}},
		"slow": {Agent: "slow", On: []string{core.EventStageChanged}, When: "task.stage == 'in-dev'", Config: map[string]any{"output": "read-only"},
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

	f.setAgent("coder_a", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": scriptA}})
	f.setAgent("coder_b", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": scriptB}})
	f.def.Workflow.Nodes = map[string]core.NodeSpec{
		"coder_a": {Agent: "coder_a", On: []string{core.EventStageChanged}, When: "task.stage == 'in-dev'",
			Config:   map[string]any{"output": "push-to-new-branch", "results_branch_prefix": "feat"},
			Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"comment.put": "a"}}}}},
		"coder_b": {Agent: "coder_b", On: []string{core.EventStageChanged}, When: "task.stage == 'in-dev'",
			Config:   map[string]any{"output": "push-to-new-branch", "results_branch_prefix": "feat"},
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
