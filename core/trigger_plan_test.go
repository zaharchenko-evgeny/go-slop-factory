package core_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func planReg(t *testing.T, hook core.NodeHook) *core.Registry {
	t.Helper()
	return seamReg(t, core.Domain{Name: "acme", NodeKeys: []string{"every"}, Node: hook, Events: []core.EventSpec{
		{Kind: "acme.ping", Taskless: true}, {Kind: "acme.poll", Pollable: true}, {Kind: "acme.fire", Taskless: true}}})
}

func TestCompiledTriggersPublishEveryWayANodeStarts(t *testing.T) {
	hook := func(_ core.Definition, name string, node core.NodeSpec) (core.NodePlan, error) {
		if node.Config["every"] == nil {
			return core.NodePlan{}, nil
		}
		return core.NodePlan{Triggers: []core.NodeTrigger{{Suffix: "every", On: []string{"acme.fire"}, Taskless: true,
			Probe: map[string]any{"every": node.Config["every"]}}}}, nil
	}
	def := seamDef(nil, core.NodeSpec{On: []string{"acme.poll", "acme.poll", "x"}, Filters: map[string]string{}, Config: map[string]any{"every": "5m"}})
	def.Workflow.Nodes["up"] = core.NodeSpec{Agent: "bot"}
	def.Workflow.Nodes["down"] = core.NodeSpec{Agent: "bot", After: []string{"up", "n"}}
	def.Workflow.Rules = []core.RawRule{{ID: "r", On: []string{"x"}, Environments: []string{"main"}}}
	def.Factory.Environments = map[string]core.EnvironmentSpec{"main": {}, "dev": {}}
	cw, err := core.Compile(def, planReg(t, hook))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tr := range cw.Triggers {
		got = append(got, strings.Join([]string{tr.Node, tr.Suffix, tr.Domain, strings.Join(tr.Kinds, ","), tr.RuleID}, "|"))
	}
	want := []string{
		"rule:r|||x|r",
		"down|after||run.finished|node:down:start:after",
		"n|||acme.poll,acme.poll,x|node:n:start",
		"n|every|acme|acme.fire|node:n:start:every",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("triggers = %q\nwant       %q", got, want)
	}
	n := cw.TriggersOf("n")
	if n[0].Taskless || !n[1].Taskless || n[1].Data["every"] != "5m" || !reflect.DeepEqual(n[0].Environments, []string{"dev", "main"}) {
		t.Fatalf("n triggers = %+v", n)
	}
	if r := cw.TriggersOf("rule:r")[0]; !reflect.DeepEqual(r.Environments, []string{"main"}) || !r.IsRule() {
		t.Fatalf("rule site = %+v", r)
	}
	if up := cw.TriggersOf("down")[0]; !reflect.DeepEqual(up.Upstream, []string{"up", "n"}) || !up.Taskless {
		t.Fatalf("after trigger = %+v", up)
	}
	if !cw.NodeTaskless("n") || !cw.NodeTaskless("down") || cw.NodeTaskless("up") {
		t.Fatal("NodeTaskless must read the plan")
	}
	// a probe needs a task: the taskless kind and the run report of an after: are not probed
	if got, want := cw.NodeProbeKinds("n"), []string{"acme.poll", "x"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("NodeProbeKinds(n) = %v, want %v", got, want)
	}
	if got := cw.NodeProbeKinds("down"); len(got) != 0 {
		t.Fatalf("NodeProbeKinds(down) = %v", got)
	}
}

func TestNodeOfOnlyTasklessKindsIsTaskless(t *testing.T) {
	cw, err := core.Compile(seamDef(nil, core.NodeSpec{On: []string{"acme.ping"}}), planReg(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if !cw.NodeTaskless("n") {
		t.Fatal("a node that only listens to a taskless kind starts without a task")
	}
	if cw.Pollable("acme.ping") || !cw.Pollable("acme.poll") {
		t.Fatal("a taskless kind is never pollable")
	}
}

func TestCompileRejectsTasklessPollableKind(t *testing.T) {
	reg := seamReg(t, core.Domain{Name: "bad", Events: []core.EventSpec{{Kind: "bad.kind", Taskless: true, Pollable: true}}})
	_, err := core.Compile(seamDef(nil, core.NodeSpec{On: []string{"x"}}), reg)
	if err == nil || !strings.Contains(err.Error(), `"bad.kind" is taskless and pollable`) {
		t.Fatalf("err = %v", err)
	}
}

func TestManualNodeKeepsItsTriggersWithoutStartRules(t *testing.T) {
	manual := core.Domain{Name: "manual", Node: func(core.Definition, string, core.NodeSpec) (core.NodePlan, error) {
		return core.NodePlan{Manual: true}, nil
	}}
	cw, err := core.Compile(seamDef(nil, core.NodeSpec{On: []string{"x"}}), seamReg(t, manual))
	if err != nil {
		t.Fatal(err)
	}
	tr := cw.TriggersOf("n")
	if len(tr) != 1 || !tr[0].Manual || tr[0].RuleID != "" || !reflect.DeepEqual(tr[0].Kinds, []string{"x"}) {
		t.Fatalf("triggers = %+v", tr)
	}
	for _, p := range core.TriggerSites(cw) {
		if p.Node == "n" {
			t.Fatalf("a manual node has no trigger site: %+v", p)
		}
	}
}

// A waiting stage whose exit condition holds is woken with the kinds that declare WakesWaiting.
func TestWaitingStageIsWokenByKindsThatWakeIt(t *testing.T) {
	for _, wakes := range []bool{true, false} {
		reg := seamReg(t, core.Domain{Name: "wk", Events: []core.EventSpec{{Kind: "wk.wake", WakesWaiting: wakes}}})
		def := seamDef(nil, core.NodeSpec{})
		def.Workflow.Stages.Waiting = map[string]core.WaitingStageSpec{"w": {Wait: "true"}}
		def.Workflow.Rules = []core.RawRule{{ID: "go", On: []string{"wk.wake"}, When: `task.stage == "w"`, Do: []map[string]any{{"stage.set": "done"}}}}
		cw, err := core.Compile(def, reg)
		if err != nil {
			t.Fatal(err)
		}
		effs, _ := core.ReconcileDecide(cw, core.Facts{Task: core.TaskFacts{ID: "1", Tracker: "t", Stage: "w"}}, "main", time.Now())
		if woken := len(effs) == 1 && effs[0].Kind == core.EffectStageSet; woken != wakes {
			t.Fatalf("WakesWaiting=%v: effects %+v", wakes, effs)
		}
	}
}
