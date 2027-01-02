package local_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// loadBPMN adds the processes of a file in testdata and returns a reader of the tasks.
func (f *fixture) loadBPMN(file string) func(id string) core.TaskFacts {
	f.t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", file))
	err = errors.Join(err, f.reg.Register(state.Plugin()), f.reg.Register(processkit.Plugin()),
		os.WriteFile(filepath.Join(f.def.Dir, file), raw, 0o644))
	if err != nil {
		f.t.Fatal(err)
	}
	f.sync()
	if err := (bpmn.Format{}).Load(&f.def, []string{file}); err != nil {
		f.t.Fatal(err)
	}
	tr, err := f.reg.NewTracker("tasks", f.def.Factory.Trackers["tasks"])
	if err != nil {
		f.t.Fatal(err)
	}
	return func(id string) core.TaskFacts {
		tf, _ := tr.ReadTask(f.t.Context(), core.TaskRef{Tracker: "tasks", ID: id})
		return tf
	}
}

// One order opens a subtask for each part and one for the called process, waits for a message that came
// too early, and wakes another task with a signal. What happened can be read on the task.
func TestBPMNProcessWithSubtasksMessagesAndSignals(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Waits for a release", "hold")
	f.setAgent("plan", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": `factory outcome done --parts '["api","ui"]' --summary 'Two parts: api and ui.'`}})
	f.setAgent("work", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": "factory outcome done --summary Fine."}})
	node := func(agent string) core.NodeSpec {
		return core.NodeSpec{Agent: agent, Config: map[string]any{"output": "read-only"}}
	}
	plan := node("plan")
	plan.Outcomes = map[string]core.OutcomeSpec{"done": {Do: effects{{"state.set": map[string]any{"key": "components", "value": "$run.parts"}}}}}
	f.def.Factory.Config["webhooks"] = map[string]any{"order": map[string]any{}, "mail": map[string]any{}}
	f.def.Workflow = core.WorkflowConfig{
		Nodes: map[string]core.NodeSpec{"plan": plan, "code": node("work"), "notes": node("work"), "read": node("work")},
		Rules: []core.RawRule{
			{ID: "order", Do: effects{{"task.create": map[string]any{"key": "$event.payload.id", "title": "$event.payload.subject"}}}},
			{ID: "parts", Do: effects{{"subtask.start": map[string]any{"each": "$state.components", "title": "Part $item"}}}},
			{ID: "mail", On: []string{"webhook"}, When: `event.webhook == "mail"`, Do: effects{{"message.send": map[string]any{"name": "reply", "key": "$event.payload.order", "payload": "$event.payload.text"}}}},
		},
	}
	task := f.loadBPMN("order.bpmn")
	now := time.Now().UTC()
	src := &fakeSource{ran: make(chan struct{}), evs: []core.Event{
		triggerkit.ParseWebhookEvent("order", map[string]any{"id": "o-1", "subject": "New report"}, "delivery-1", now),
		triggerkit.ParseWebhookEvent("mail", map[string]any{"order": "o-1", "text": "Go on"}, "delivery-2", now)}}
	runs := runDaemon(t, f, src, "the process did not end", func(runs []runtimekit.RunRecord) bool {
		return task("T-1").Stage == "told" && task("T-2").Stage == "done" && !slices.ContainsFunc(runs, runtimekit.RunRecord.Active)
	})
	var order []string
	for _, r := range runs {
		order = append(order, r.Node+":"+string(r.State))
	}
	slices.Sort(order)
	if want := []string{"code:succeeded", "code:succeeded", "notes:succeeded", "plan:succeeded", "read:succeeded"}; !slices.Equal(order, want) {
		t.Errorf("runs %v, want %v", order, want)
	}
	for id, want := range map[string]string{"T-3": "Part api, part-ready", "T-4": "Part ui, part-ready", "T-5": "Legal check: New report, legal-ready", "T-6": ", "} {
		if got := task(id).Title + ", " + task(id).Stage; got != want {
			t.Errorf("%s is %q, want %q", id, got, want)
		}
	}
	if labels := slices.Concat(trackerkit.Labels(task("T-1")), trackerkit.Labels(task("T-2"))); len(labels) > 0 {
		t.Errorf("labels are left: %v", labels)
	}
	var log []string
	for _, c := range trackerkit.Comments(task("T-2")) {
		if c.Slot == "" {
			log = append(log, strings.ReplaceAll(c.Body, "\n\n", " "))
		}
	}
	slices.Sort(log) // the branches of the gateway end in any order
	want := []string{"**Build the parts:** done", "**Legal check:** done", "**Plan the work:** done Two parts: api and ui.", "**The customer answered:** done", "**Write the notes:** done Fine."}
	if !slices.Equal(log, want) {
		t.Errorf("the log of the task is\n%s", strings.Join(log, "\n"))
	}
}

// A subtask that ends with an error takes the boundary event of its parent, and the other subtask stops
// with the agent that works on it. A person wrote the stage of the parent, so nothing tells when it began.
func TestBPMNErrorOfOneSubtaskStopsTheOthers(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Two pieces", "all")
	f.setAgent("work", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{
		"command": `case "$FACTORY_TASK" in *T-2) sleep 1; exit 1;; esac; sleep 300`}})
	f.def.Workflow = core.WorkflowConfig{
		Nodes: map[string]core.NodeSpec{"make": {Agent: "work", Config: map[string]any{"output": "read-only"}}},
		Rules: []core.RawRule{{ID: "all", Do: effects{{"subtask.start": map[string]any{"each": []any{"a", "b"}, "title": "Piece $item"}}}}},
	}
	task := f.loadBPMN("pieces.bpmn")
	runs := runDaemon(t, f, &fakeSource{ran: make(chan struct{})}, "the process did not end", func(runs []runtimekit.RunRecord) bool {
		return task("T-1").Stage == "sorry" && !slices.ContainsFunc(runs, runtimekit.RunRecord.Active)
	})
	for id, want := range map[string]string{"T-2": "not-made", "T-3": "cancelled"} {
		if got := task(id).Stage; got != want {
			t.Errorf("%s is in %q, want %q", id, got, want)
		}
	}
	if len(runs) != 2 {
		t.Errorf("runs %+v, want one for each piece", runs)
	}
}

// A called process may run in another environment, where another agent sees other repositories.
func TestBPMNCallActivityInAnotherEnvironment(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTaskFrontmatter("T-1", "id: T-1\ntitle: New flag\nstage: implement\nfields: { area: app }")
	for _, agent := range []string{"coder", "writer"} {
		f.setAgent(agent, runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{
			"command": `factory outcome done --summary "` + agent + ` in $(basename "$(git remote get-url origin)")"`}})
	}
	main := f.def.Factory.Environments["main"]
	docs := main
	main.Repos, main.Scope = main.Repos[:1], map[string]string{"area": "app"}
	docs.Repos, docs.Scope = docs.Repos[1:], map[string]string{"area": "docs"}
	f.def.Factory.Environments = map[string]core.EnvironmentSpec{"main": main, "docs": docs}
	f.def.Workflow = core.WorkflowConfig{
		Nodes: map[string]core.NodeSpec{
			"implement":  {Agent: "coder", Config: map[string]any{"output": "read-only"}},
			"write-docs": {Agent: "writer", Config: map[string]any{"output": "read-only"}},
		},
		Rules: []core.RawRule{{ID: "update-docs", Do: effects{{"subtask.start": map[string]any{"environment": "docs"}}}}},
	}
	task := f.loadBPMN("docs.bpmn")
	runs := runDaemon(t, f, &fakeSource{ran: make(chan struct{})}, "the process did not end", func(runs []runtimekit.RunRecord) bool {
		return task("T-1").Stage == "shipped" && !slices.ContainsFunc(runs, runtimekit.RunRecord.Active)
	})
	var got []string
	for _, r := range runs {
		did := ""
		for _, c := range trackerkit.Comments(task(r.TaskID)) {
			if strings.Contains(c.Body, " in ") {
				did = c.Body[strings.LastIndex(c.Body, "\n")+1:]
			}
		}
		got = append(got, strings.Join([]string{r.TaskID, r.Environment, r.Node, did}, " "))
	}
	slices.Sort(got)
	if want := []string{"T-1 main implement coder in app.git", "T-2 docs write-docs writer in ro-repo.git"}; !slices.Equal(got, want) {
		t.Errorf("runs %q, want %q", got, want)
	}
}
