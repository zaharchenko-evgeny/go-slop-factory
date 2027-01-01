package local_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

// A webhook opens one task per message, a run stores data on it, and the after: nodes branch on that data.
func TestProcessKeepsItsStateInTheTracker(t *testing.T) {
	f := newFixture(t, devScript)
	if err := f.reg.Register(state.Plugin()); err != nil {
		t.Fatal(err)
	}
	f.writeTask("T-1", "Add main", "done")
	f.def.Factory.Config["webhooks"] = map[string]any{"mail": map[string]any{}}
	f.setAgent("parse", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": `factory outcome parsed --invoice '{"total": 1500}'`}})
	f.setAgent("ok", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": `factory outcome ok`}})
	node := func(agent string, spec core.NodeSpec, outcome string, do ...map[string]any) core.NodeSpec {
		spec.Agent, spec.Config = agent, map[string]any{"output": "read-only"}
		spec.Outcomes = map[string]core.OutcomeSpec{outcome: {Do: do}}
		return spec
	}
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"triage": {Node: "parse", Timeout: "1h"}}},
		Rules: []core.RawRule{{ID: "mail", On: []string{"webhook"}, When: `event.webhook == "mail"`, Do: effects{{"task.create": map[string]any{
			"key": "$event.payload.id", "title": "$event.payload.subject", "body": "$event.payload", "stage": "triage"}}}}},
		Nodes: map[string]core.NodeSpec{
			"parse": node("parse", core.NodeSpec{On: []string{core.EventStageChanged}, When: `task.stage == "triage" && !has(state.invoice)`}, "parsed",
				map[string]any{"state.set": map[string]any{"key": "invoice", "value": "$run.invoice"}}),
			"big": node("ok", core.NodeSpec{After: []string{"parse"}, When: `state.invoice.total > 1000`}, "ok",
				map[string]any{"state.set": map[string]any{"key": "paid", "value": "$state.invoice.total"}}, map[string]any{"stage.set": "done"}),
			"small": node("ok", core.NodeSpec{After: []string{"parse"}, When: `state.invoice.total <= 1000`}, "ok", map[string]any{"stage.set": "done"}),
		},
	}
	mail := func(key string) core.Event {
		return triggerkit.ParseWebhookEvent("mail", map[string]any{"id": "m-1", "subject": "Invoice 7"}, key, time.Now().UTC())
	}
	src := &fakeSource{ran: make(chan struct{}), evs: []core.Event{mail("delivery-1"), mail("delivery-2")}}
	runs := runDaemon(t, f, src, "the big node did not run", func(r []runtimekit.RunRecord) bool {
		return slices.ContainsFunc(r, func(r runtimekit.RunRecord) bool { return r.Node == "big" && !r.Active() })
	})
	if len(runs) != 2 || succeeded(runs, "parse", "T-2") != 1 || succeeded(runs, "big", "T-2") != 1 {
		t.Fatalf("runs = %+v, want parse and big once, both on T-2", runs)
	}
	tr, err := f.reg.NewTracker("tasks", f.def.Factory.Trackers["tasks"])
	if err != nil {
		t.Fatal(err)
	}
	task, err := tr.ReadTask(t.Context(), core.TaskRef{Tracker: "tasks", ID: "T-2"})
	if err != nil {
		t.Fatal(err)
	}
	cs := trackerkit.Comments(task)
	if task.Stage != "done" || task.Title != "Invoice 7" || !strings.Contains(trackerkit.Body(task), `"id": "m-1"`) ||
		len(cs) != 2 || cs[1].Slot != "state.paid" || !strings.Contains(cs[1].Body, "1500") {
		t.Fatalf("task = %+v, comments %+v", task, cs)
	}
}
