package local_test

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// A rule on run.active reacts while the agent still runs: the task moves on and the agent is stopped.
func TestRunActiveInterruptsAnAgent(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Add main", "todo")
	f.setAgent("slow", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": "sleep 120; factory outcome done"}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"late", "done"}, Waiting: map[string]core.WaitingStageSpec{"todo": {Wait: "true"}}, Working: map[string]core.WorkingStageSpec{"slow": {Node: "slow", Timeout: "60m"}}},
		Nodes: map[string]core.NodeSpec{"slow": {Agent: "slow", On: []string{core.EventStageChanged}, When: `task.stage == "slow"`,
			Config: map[string]any{"output": "read-only"}, Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}}},
		Rules: []core.RawRule{{ID: "go", On: []string{core.EventStageChanged}, When: `task.stage == "todo"`, Do: effects{{"stage.set": "slow"}}},
			{ID: "late", On: []string{core.EventRunActive}, When: `task.stage == "slow" && stage_age_minutes >= 0.02`, Do: effects{{"stage.set": "late"}}}},
	}
	f.sync()
	stop := startDaemon(t, f)
	defer stop()
	waitFor(t, "the agent still holds the task", func() bool { return f.stageOf("T-1") == "late" })
}
