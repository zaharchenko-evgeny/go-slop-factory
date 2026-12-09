package local_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

func TestNodeInstallsFactoryStepSkillByDefault(t *testing.T) {
	checkSkills := `set -e
test -f "$FACTORY_SKILLS_DIR/factory-step/SKILL.md"
for op in factory-setup factory-deploy factory-troubleshoot; do
	test ! -e "$FACTORY_SKILLS_DIR/$op"
done
printf '{"outcome":"done","summary":"checked skills"}' > "$FACTORY_OUT/outcome.json"`

	f := newFixture(t, checkSkills)
	f.setAgent("worker", runtimekit.AgentSpec{
		Role:     "dev",
		Harness:  "shell",
		Settings: map[string]any{"command": checkSkills},
	})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{
			Final:   []string{"done"},
			Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "worker", Timeout: "1h"}},
		},
		Nodes: map[string]core.NodeSpec{
			"worker": {
				Agent:    "worker",
				On:       []string{core.EventStageChanged},
				When:     `task.stage == "in-dev"`,
				Config:   map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}},
			},
		},
	}
	if _, err := f.surf.RunTask(context.Background(), f.def, f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if f.task().Stage != "done" {
		t.Fatalf("stage = %q, want done (runs: %+v)", f.task().Stage, f.runs())
	}
	runs := f.runs()
	if len(runs) != 1 {
		t.Fatalf("want 1 run, got %d", len(runs))
	}
	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sd.RunSkillsDir(string(runs[0].RunID)), "factory-step", "SKILL.md")); err != nil {
		t.Fatalf("expected factory-step/SKILL.md in run skills dir: %v", err)
	}
}
