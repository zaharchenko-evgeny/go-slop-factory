package local_test

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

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
	runs := runDaemon(t, f, &fakeSource{ran: make(chan struct{})}, "reconcile did not re-derive the lost start", func(runs []runtimekit.RunRecord) bool {
		return f.task().Stage == "done" && succeeded(runs, "bot", "T-1") == 1
	})
	if n := succeeded(runs, "bot", "T-1"); n != 1 {
		t.Fatalf("bot ran %d times, runs = %+v; the re-derived start must run the node once", n, runs)
	}
}

// TestStartLostBetweenAcceptAndExecuteIsRederivedAfterARestart covers the crash that retired a
// delivery whose run.start had not launched: the delivery is complete, no run exists, and the
// event that carried the start's filter data is gone, so only the reconcile self-heal can start
// the node.
func TestStartLostBetweenAcceptAndExecuteIsRederivedAfterARestart(t *testing.T) {
	f := newFixture(t, devScript)
	f.slowPoll()
	f.writeTask("T-1", "Add main", "in-dev")
	f.setAgent("bot", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "bot", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{
			"bot": {Agent: "bot", On: []string{trackerkit.EventLabelAdded}, Filters: map[string]string{"label": "go"},
				When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}},
		},
	}
	ctx := context.Background()
	lost := core.Delivery{Event: core.Event{Key: "label-go", Kind: trackerkit.EventLabelAdded, Task: f.ref(), Data: map[string]any{"label": "go"}}}
	if res, err := f.surf.Submit(ctx, f.sync(), lost); err != nil || !res.Queued {
		t.Fatalf("Submit = %+v, %v; want it queued with its run.start pending", res, err)
	}
	j := f.journal()
	if err := j.CompleteEvent(ctx, lost.Event.Key); err != nil { // the crash that retired it without a run
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if runs := f.runs(); len(runs) != 0 {
		t.Fatalf("runs before the restart = %+v, want none", runs)
	}
	runs := runDaemon(t, f, &fakeSource{ran: make(chan struct{})}, "the lost start was not re-derived", func(runs []runtimekit.RunRecord) bool {
		return f.task().Stage == "done" && succeeded(runs, "bot", "T-1") == 1
	})
	if n := succeeded(runs, "bot", "T-1"); n != 1 {
		t.Fatalf("bot ran %d times, runs = %+v; the re-derived start must run the node once", n, runs)
	}
}

// TestReconcileDoesNotRestartANodeThatAlreadyRanInTheStage covers a node whose run a run.cancel rule
// cancelled with the stage unchanged: the self-heal must not start it again, although the cancelled
// run no longer holds the node.
func TestReconcileDoesNotRestartANodeThatAlreadyRanInTheStage(t *testing.T) {
	f := newFixture(t, devScript)
	f.slowPoll()
	f.writeTask("T-1", "Add main", "in-dev")
	f.setAgent("bot", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "bot", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{
			"bot": {Agent: "bot", On: []string{trackerkit.EventLabelAdded}, Filters: map[string]string{"label": "go"},
				When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}},
		},
	}
	ctx := context.Background()
	j := f.journal()
	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "run-cancelled", Factory: "testfactory", Environment: "main", Tracker: "tasks",
		TaskID: "T-1", Stage: "in-dev", Node: "bot", State: core.RunStateRunning}); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := j.FinishRun(ctx, "run-cancelled", core.RunStateCancelled, "", "cancelled by a run.cancel rule"); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	stop := startDaemon(t, f)
	time.Sleep(1500 * time.Millisecond) // the startup pass reconciles the task
	stop()
	if runs := f.runs(); len(runs) != 1 || runs[0].RunID != "run-cancelled" || f.task().Stage != "in-dev" {
		t.Fatalf("runs = %+v, stage %q; want only the cancelled run", runs, f.task().Stage)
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

// The daemon died after the agent applied its outcome and before it recorded the end of the run. The
// journal replays the start, and the label on the task says that the work is done.
func TestReplayedStartIsSkippedWhenTheAgentWasDone(t *testing.T) {
	for _, done := range []bool{true, false} {
		f := newFixture(t, devScript)
		f.writeTask("T-1", "Add main", "checks")
		f.setAgent("bot", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}})
		f.def.Workflow = core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"over"}, Working: map[string]core.WorkingStageSpec{"checks": {Node: "bot", Timeout: "1h"}}},
			Nodes: map[string]core.NodeSpec{"bot": {Agent: "bot", On: []string{core.EventStageChanged}, When: `task.stage == "checks" && !hasLabel("done:bot")`,
				Config: map[string]any{"output": "read-only"}, Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:bot"}}}}}},
		}
		ctx := context.Background()
		tr, err := f.reg.NewTracker("tasks", f.def.Factory.Trackers["tasks"])
		if err != nil {
			t.Fatal(err)
		}
		if done {
			if err := tr.Apply(ctx, core.Effect{Kind: trackerkit.EffectLabelSet, Target: core.Ref{Kind: "task", Tracker: "tasks", ID: "T-1"}, Args: map[string]any{"value": "done:bot"}}); err != nil {
				t.Fatal(err)
			}
		}
		j := f.journal()
		wake := core.Delivery{Event: core.Event{Key: "wake", Kind: core.EventStageChanged, Environment: "main", Task: f.ref(), Data: map[string]any{"stage": "checks"}}}
		if _, err := j.AcceptEvent(ctx, wake); err != nil {
			t.Fatal(err)
		}
		start := core.Effect{Key: "start-1", Kind: core.EffectRunStart, Args: map[string]any{"node": "bot"}, Expect: map[string]any{"stage": "checks"}}
		if err := j.StoreDecision(ctx, "wake", "main|wake", []core.Effect{start}); err != nil {
			t.Fatal(err)
		}
		if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "run-1", Factory: "testfactory", Environment: "main", Tracker: "tasks", TaskID: "T-1",
			Stage: "checks", Node: "bot", StartKey: "start-1", State: core.RunStateRunning}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		j.Close()
		want := 2
		if done {
			want = 1
		}
		runs := runDaemon(t, f, &fakeSource{ran: make(chan struct{})}, "the replay did not end", func(runs []runtimekit.RunRecord) bool {
			return len(runs) == want && !runs[0].Active() && !runs[want-1].Active() && !f.pending("wake")
		})
		if len(runs) != want {
			t.Errorf("done = %v: runs %+v, want %d", done, runs, want)
		}
	}
}

func (f *fixture) pending(key string) bool {
	sd, _ := statekit.NewStateDir(f.def.Factory.Name)
	j := openSqlite(f.t, f.reg, sd.File(statekit.DefaultJournalFile))
	defer j.Close()
	all, err := j.PendingEvents(context.Background())
	return err != nil || slices.ContainsFunc(all, func(d core.Delivery) bool { return d.Event.Key == key })
}
