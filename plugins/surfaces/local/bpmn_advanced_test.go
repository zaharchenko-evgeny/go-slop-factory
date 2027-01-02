package local_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/bpmn"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/dmn"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// A decision table picks the way, two of three branches are enough and stop the third, a timer waits for a
// date of the task, the person whom the data names approves, and a cancelled transaction is undone.
func TestBPMNAdvancedElements(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Add main", "new")
	if err := errors.Join(f.reg.Register(state.Plugin()), f.reg.Register(processkit.Plugin()), f.reg.Register(groupkit.Plugin()),
		f.reg.Register(bpmn.Plugin()), f.reg.Register(dmn.Plugin())); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"advanced.bpmn", "rules.dmn"} {
		raw, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.def.Dir, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	shell := func(name, command string) {
		f.setAgent(name, runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": command}})
	}
	shell("estimator", `factory outcome done --estimate '{"hours": 20}' --owner '"alice"' --until "\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\""`)
	shell("sleeper", `sleep 60; factory outcome done`)
	shell("payer", `factory outcome rejected`)
	shell("script", "")
	outcomes := func(names ...string) map[string]core.OutcomeSpec {
		out := map[string]core.OutcomeSpec{}
		for _, n := range names {
			out[n] = core.OutcomeSpec{}
		}
		return out
	}
	readOnly := map[string]any{"output": "read-only"}
	set := func(key string) map[string]any {
		return map[string]any{"state.set": map[string]any{"key": key, "value": "$run." + key}}
	}
	nodes := map[string]core.NodeSpec{
		"estimate": {Agent: "estimator", Config: readOnly, Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{set("estimate"), set("owner"), set("until")}}}},
		"slow":     {Agent: "sleeper", Config: readOnly},
		"pay":      {Agent: "payer", Config: readOnly, Outcomes: outcomes("done", "rejected")},
		"approve":  {Outcomes: outcomes("merge", "reject")},
	}
	for _, script := range []string{"quick1", "quick2", "choose", "after", "side", "book", "unbook"} {
		nodes[script] = core.NodeSpec{Agent: "script", Config: readOnly}
	}
	f.def.Workflow = core.WorkflowConfig{Nodes: nodes}
	f.def.Factory.Surfaces["local"].Config["max_parallel"] = 4
	f.def.Factory.Workflow = []string{"workflow.yaml", "advanced.bpmn", "rules.dmn"}
	f.sync()
	var err error
	if f.def, err = plugins.LoadDefinition(f.reg, f.def.Dir); err != nil {
		t.Fatal(err)
	}
	f.loaded = true
	tr, err := f.reg.NewTracker("tasks", f.def.Factory.Trackers["tasks"])
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Apply(t.Context(), core.Effect{Kind: core.EffectStageSet, Target: core.Ref{Kind: "task", Tracker: "tasks", ID: "T-1"}, Args: map[string]any{"value": "estimate"}}); err != nil {
		t.Fatal(err)
	}
	read := func(id string) core.TaskFacts {
		tf, _ := tr.ReadTask(t.Context(), core.TaskRef{Tracker: "tasks", ID: id})
		return tf
	}
	answered := false
	runs := runDaemon(t, f, &fakeSource{ran: make(chan struct{})}, "the process did not end", func(runs []runtimekit.RunRecord) bool {
		if read("T-1").Stage == "approve" && !answered {
			answered = true
			for _, who := range []string{"mallory", "alice"} {
				answer := map[string]string{"mallory": "reject", "alice": "merge"}[who]
				if _, err := tr.(trackerkit.HumanCommenter).AddHumanComment(t.Context(), core.TaskRef{Tracker: "tasks", ID: "T-1"}, who, answer); err != nil {
					t.Error(err)
				}
			}
		}
		for _, r := range runs {
			if r.Active() {
				return false
			}
		}
		return read("T-1").Stage == "refunded" && read("T-3").Stage == "sided"
	})
	states := map[string]core.RunState{}
	for _, r := range runs {
		states[r.Node] += r.State
	}
	for node := range nodes {
		want := core.RunStateSucceeded
		switch node {
		case "slow":
			want = core.RunStateCancelled
		case "approve":
			want = ""
		}
		if states[node] != want {
			t.Errorf("%s is %q, want %q", node, states[node], want)
		}
	}
	values, err := trackerkit.StateValues(read("T-1"))
	if level, _ := values["level"].(map[string]any); err != nil || level["who"] != "person" || level["days"] != 2.5 {
		t.Errorf("the decision is %v, %v", level, err)
	}
}
