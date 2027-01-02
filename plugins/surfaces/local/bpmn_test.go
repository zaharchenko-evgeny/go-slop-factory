package local_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/bpmn"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

// A mail opens a task that walks the whole diagram: a gateway on stored data, a person who approves with
// a label, a script whose failure sends the task back, parallel branches and a last effect.
func TestBPMNProcessRunsToItsEnd(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Add main", "done")
	for _, p := range []core.Plugin{state.Plugin(), processkit.Plugin(), bpmn.Plugin()} {
		if err := f.reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile("testdata/request.bpmn")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.def.Dir, "request.bpmn"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(f.root, "tests.log")
	f.setAgent("triage", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": `factory outcome done --estimate '{"hours": 20}'`}})
	f.setAgent("work", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": "factory outcome done"}})
	f.setAgent("script", runtimekit.AgentSpec{Harness: "shell", Env: map[string]runtimekit.EnvVarSpec{"FACTORY_TEST_LOG": {Value: log}}})
	node := func(agent string, do ...map[string]any) core.NodeSpec {
		n := core.NodeSpec{Agent: agent, Config: map[string]any{"output": "read-only"}}
		if do != nil {
			n.Outcomes = map[string]core.OutcomeSpec{"done": {Do: do}}
		}
		return n
	}
	f.def.Factory.Config["webhooks"] = map[string]any{"mail": map[string]any{}}
	f.def.Workflow = core.WorkflowConfig{
		Settings: core.WorkflowSettings{Limits: core.LimitsConfig{AgentRunsPerTicket: 20}},
		Stages:   core.StagesConfig{Waiting: map[string]core.WaitingStageSpec{"approval": {Wait: `hasLabel("approved")`}}},
		Nodes: map[string]core.NodeSpec{
			"triage": node("triage", map[string]any{"state.set": map[string]any{"key": "estimate", "value": "$run.estimate"}}),
			"build":  node("work"), "tests": node("script"), "lint": node("script"), "security": node("work"), "licenses": node("work"),
		},
		Rules: []core.RawRule{
			{ID: "mail", Do: effects{{"task.create": map[string]any{"key": "$event.payload.id", "title": "$event.payload.subject"}}}},
			{ID: "announce", Do: effects{{"comment.put": "The request is ready."}}},
		},
	}
	f.sync()
	// runDaemon writes the definition again, now with the process in workflow.yaml.
	if err := (bpmn.Format{}).Load(&f.def, []string{"request.bpmn"}); err != nil {
		t.Fatal(err)
	}

	tr, err := f.reg.NewTracker("tasks", f.def.Factory.Trackers["tasks"])
	if err != nil {
		t.Fatal(err)
	}
	ref := core.TaskRef{Tracker: "tasks", ID: "T-2"}
	approved := false
	src := &fakeSource{ran: make(chan struct{}), evs: []core.Event{
		triggerkit.ParseWebhookEvent("mail", map[string]any{"id": "m-1", "subject": "New report"}, "delivery-1", time.Now().UTC())}}
	runs := runDaemon(t, f, src, "the process did not end", func(runs []runtimekit.RunRecord) bool {
		task, err := tr.ReadTask(t.Context(), ref)
		if err != nil {
			return false
		}
		if task.Stage == "approval" && !approved {
			approved = true
			if err := tr.Apply(context.Background(), core.Effect{Kind: trackerkit.EffectLabelSet, Target: core.Ref{Kind: "task", Tracker: "tasks", ID: "T-2"},
				Args: map[string]any{"value": "approved"}}); err != nil {
				t.Error(err)
			}
		}
		return task.Stage == "done" && !slices.ContainsFunc(runs, runtimekit.RunRecord.Active)
	})
	var order []string
	for _, r := range runs {
		order = append(order, r.Node+":"+string(r.State))
	}
	slices.Sort(order)
	want := []string{"build:succeeded", "build:succeeded", "licenses:succeeded", "lint:succeeded", "security:succeeded", "tests:failed", "tests:succeeded", "triage:succeeded"}
	if !approved || !slices.Equal(order, want) {
		t.Fatalf("approved = %v, runs = %v, want %v", approved, order, want)
	}
	task, err := tr.ReadTask(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	cs := trackerkit.Comments(task)
	if labels := trackerkit.Labels(task); !slices.Equal(labels, []string{"approved"}) || cs[len(cs)-1].Body != "The request is ready." {
		t.Fatalf("labels %v, comments %+v", labels, cs)
	}
}
