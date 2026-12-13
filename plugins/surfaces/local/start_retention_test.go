package local_test

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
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
	runs := runDaemon(t, f, &fakeSource{ran: make(chan struct{})}, "reconcile did not re-derive the lost start", func([]runtimekit.RunRecord) bool {
		return f.task().Stage == "done"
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
	if res, err := f.surf.Submit(ctx, f.def, lost); err != nil || !res.Queued {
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
	runs := runDaemon(t, f, &fakeSource{ran: make(chan struct{})}, "the lost start was not re-derived", func([]runtimekit.RunRecord) bool {
		return f.task().Stage == "done"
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

// TestStartRefusedByARestoredRunLeavesItsDeliveryPending covers a due run.start that cannot launch
// because a restored run of the same node holds it. The delivery must stay pending instead of being
// completed with nothing applied; with the poll interval at an hour, only the next daemon start can
// pick it up again.
func TestStartRefusedByARestoredRunLeavesItsDeliveryPending(t *testing.T) {
	f := newFixture(t, devScript)
	started := filepath.Join(t.TempDir(), "started")
	script := filepath.Join(t.TempDir(), "agent.sh")
	body := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "start" ]; then
  echo "sess-held-1"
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
	log := f.logSettles()
	f.slowPoll()

	stop := startDaemon(t, f)
	waitFor(t, "agent did not start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	stop()
	if runs := f.runs(); len(runs) != 1 || !runs[0].Active() || runs[0].Recovery == nil {
		t.Fatalf("runs after shutdown = %+v, want one active recoverable run", runs)
	}

	// A start that is due for the node the restored run holds.
	j := f.journal()
	wake := core.Delivery{Event: core.Event{Key: "wake-held", Kind: core.EventStageChanged, Environment: "main", Task: f.ref(),
		Data: map[string]any{"stage": "in-dev"}}}
	if ok, err := j.AcceptEvent(context.Background(), wake); !ok || err != nil {
		t.Fatalf("accept: %v %v", ok, err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	stop = startDaemon(t, f)
	waitFor(t, "restored run did not finish the task", func() bool { return f.task().Stage == "in-review" })
	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the drive did not end", func() bool { // the drive holds the task lock until it settles its delivery
		lock, err := sd.AcquireTaskLock(f.ref().Tracker, f.ref().ID)
		if err != nil {
			return false
		}
		lock.Release()
		return true
	})
	log.mu.Lock()
	completed := log.completed[wake.Event.Key]
	log.mu.Unlock()
	if completed || !pendingKey(f, wake.Event.Key) {
		t.Fatalf("delivery %s completed = %v, pending = %v; a start that did not launch must leave it pending", wake.Event.Key, completed, pendingKey(f, wake.Event.Key))
	}
	stop()

	stop = startDaemon(t, f)
	waitFor(t, "the next daemon start did not settle the delivery", func() bool { return !pendingKey(f, wake.Event.Key) })
	stop()
	if n := succeeded(f.runs(), "dev", "T-1"); n != 1 {
		t.Fatalf("dev succeeded %d times, runs = %+v; want only the restored run", n, f.runs())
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
