package local_test

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// TestReconcileRedrivesAStartLostWithItsDelivery covers a task in a working stage whose node start
// was lost with its delivery: nothing is pending and no run exists. The probe pass cannot reproduce
// the event data the node's start filters on, so the stage's own node is probed again.
func TestReconcileRedrivesAStartLostWithItsDelivery(t *testing.T) {
	f := newFixture(t, devScript)
	f.slowPoll()
	f.writeTask("T-1", "Add main", "in-dev")
	f.setAgent("bot", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "bot", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{
			// The start belongs to a label.added event whose label the task's facts no longer carry.
			"bot": {Agent: "bot", On: []string{trackerkit.EventLabelAdded}, Filters: map[string]string{"label": "go"},
				When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}},
		},
	}
	runs := runDaemon(t, f, &fakeSource{ran: make(chan struct{})}, "reconcile did not re-derive the lost start", func([]runtimekit.RunRecord) bool {
		return f.task().Stage == "done"
	})
	if n := succeeded(runs, "bot", "T-1"); n != 1 {
		t.Fatalf("bot ran %d times, runs = %+v; the re-derived start must run the node once", n, runs)
	}
}

// TestSecondStartSurvivesAFullMaxParallel covers a start that becomes due while the only
// max_parallel slot is taken: its delivery stays pending until the slot frees, and both tasks run.
func TestSecondStartSurvivesAFullMaxParallel(t *testing.T) {
	f := newFixture(t, devScript)
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Config = maps.Clone(cfg.Config)
	cfg.Config["max_parallel"] = 1
	f.def.Factory.Surfaces["local"] = cfg
	var err error
	if f.surf, err = f.reg.NewSurface("local", cfg); err != nil {
		t.Fatal(err)
	}
	gate := filepath.Join(t.TempDir(), "gate")
	f.writeTask("T-1", "Add main", "in-dev")
	f.writeTask("T-2", "Add more", "in-dev")
	// The first run holds the only slot until the gate opens; the second start queues behind it.
	f.setAgent("bot", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{
		"command": fmt.Sprintf(`for i in $(seq 400); do [ -e %q ] && break; sleep 0.05; done; %s`, gate, doneScript),
	}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "bot", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{
			"bot": {Agent: "bot", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}},
		},
	}
	src := &fakeSource{ran: make(chan struct{}), next: make(chan struct{}, 1), evs: []core.Event{
		{Key: "start-t1", Kind: core.EventStageChanged, Task: core.TaskRef{Tracker: "tasks", ID: "T-1"}, Data: map[string]any{"stage": "in-dev"}},
		{Key: "start-t2", Kind: core.EventStageChanged, Task: core.TaskRef{Tracker: "tasks", ID: "T-2"}, Data: map[string]any{"stage": "in-dev"}},
	}}
	queued := false
	runs := runDaemon(t, f, src, "the second start did not survive a full max_parallel", func(runs []runtimekit.RunRecord) bool {
		if len(runs) == 1 && !queued {
			queued = true
			src.next <- struct{}{} // the second start becomes due while the only slot is taken
			waitFor(t, "the second task's start did not stay pending", func() bool {
				return pendingKey(f, "start-t2") && len(f.runs()) == 1
			})
			if err := os.WriteFile(gate, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return succeeded(runs, "bot", "T-1") == 1 && succeeded(runs, "bot", "T-2") == 1
	})
	if !queued {
		t.Fatalf("the first run never started: %+v", runs)
	}
}

// pendingKey reports whether the journal still holds the delivery of key.
func pendingKey(f *fixture, key string) bool {
	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		f.t.Fatal(err)
	}
	pending, err := openSqlite(f.t, f.reg, sd.File(statekit.DefaultJournalFile)).PendingEvents(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	for _, dl := range pending {
		if dl.Event.Key == key {
			return true
		}
	}
	return false
}
