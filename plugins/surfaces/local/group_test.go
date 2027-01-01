package local_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// T-1 goes to a person because its agent hands it over. A person answers T-2 while its agent still works,
// which ends the agent.
func TestPeopleFinishTheStepOfAGroup(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Small", "new")
	f.writeTask("T-2", "Big", "new")
	if err := errors.Join(f.reg.Register(processkit.Plugin()), f.reg.Register(groupkit.Plugin())); err != nil {
		t.Fatal(err)
	}
	f.setAgent("checker", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{
		"command": `if [ "$FACTORY_TASK" = T-2 ]; then sleep 60; fi; factory outcome hand-over --summary "It touches billing."`}})
	f.def.Factory.Config[groupkit.Section] = map[string]any{"approvers": map[string]any{"agents": []string{"checker"}, "people": map[string]any{"logins": []string{"alice"}}}}
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"merged", "rejected"}, Working: map[string]core.WorkingStageSpec{"approval": {Node: "approval", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{"approval": {Agent: "approvers", On: []string{core.EventStageChanged}, Config: map[string]any{"output": "read-only"},
			Outcomes: map[string]core.OutcomeSpec{"merge": {Do: effects{{"comment.put": "$run.summary"}, {"stage.set": "merged"}}}, "reject": {Do: effects{{"stage.set": "rejected"}}}}}},
	}
	f.sync()
	if err := groupkit.Expand(&f.def); err != nil {
		t.Fatal(err)
	}
	tr, err := f.reg.NewTracker("tasks", f.def.Factory.Trackers["tasks"])
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"T-1", "T-2"} { // the tracker then knows since when they are in the stage
		if err := tr.Apply(t.Context(), core.Effect{Kind: core.EffectStageSet, Target: core.Ref{Kind: "task", Tracker: "tasks", ID: id}, Args: map[string]any{"value": "approval"}}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(id string) core.TaskFacts {
		tf, _ := tr.ReadTask(t.Context(), core.TaskRef{Tracker: "tasks", ID: id})
		return tf
	}
	said := map[string]bool{}
	say := func(id, text string) {
		if said[id] {
			return
		}
		said[id] = true
		if _, err := tr.(trackerkit.HumanCommenter).AddHumanComment(t.Context(), core.TaskRef{Tracker: "tasks", ID: id}, "alice", text); err != nil {
			t.Error(err)
		}
	}
	runs := runDaemon(t, f, &fakeSource{ran: make(chan struct{})}, "the people did not finish the steps", func(runs []runtimekit.RunRecord) bool {
		active := map[string]bool{}
		for _, r := range runs {
			active[r.TaskID] = active[r.TaskID] || r.State == core.RunStateRunning
		}
		if cs := trackerkit.Comments(read("T-1")); len(cs) > 0 && strings.Contains(cs[0].Body, "It touches billing.") && !active["T-1"] {
			say("T-1", "merge\nChecked.")
		}
		if active["T-2"] {
			say("T-2", "reject")
		}
		return read("T-1").Stage == "merged" && read("T-2").Stage == "rejected" && !active["T-1"] && !active["T-2"]
	})
	states := map[string]core.RunState{}
	for _, r := range runs {
		states[r.TaskID] += r.State
	}
	if states["T-1"] != core.RunStateSucceeded || states["T-2"] != core.RunStateCancelled {
		t.Fatalf("runs %v", states)
	}
}
