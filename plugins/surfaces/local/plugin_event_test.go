package local_test

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// A plugin that declares a new taskless kind and an event source for it runs on the local surface
// with no change to core or the surface: acme.ping starts the node without a task.
func TestPluginDeclaredTasklessKindRunsOnLocal(t *testing.T) {
	f := newFixture(t, devScript)
	f.reg.RegisterDomain(core.Domain{Name: "acme", Events: []core.EventSpec{{Kind: "acme.ping", Description: "an acme ping", Taskless: true}}})
	f.writeTask("T-1", "Add main", "done")
	f.setAgent("bot", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}},
		Nodes:  map[string]core.NodeSpec{"pinged": {Agent: "bot", On: []string{"acme.ping"}, Config: map[string]any{"output": "read-only"}}},
	}
	cw, err := core.Compile(f.def, f.reg)
	if err != nil {
		t.Fatal(err)
	}
	if !cw.NodeTaskless("pinged") || cw.EventOwner("acme.ping") != "acme" || cw.Pollable("acme.ping") {
		t.Fatalf("the plan must call the node taskless: taskless=%v owner=%q", cw.NodeTaskless("pinged"), cw.EventOwner("acme.ping"))
	}
	src := &fakeSource{ran: make(chan struct{}), evs: []core.Event{{Key: "ping-1", Kind: "acme.ping"}}}
	runs := runDaemon(t, f, src, "acme.ping did not start the node", func(r []runtimekit.RunRecord) bool { return succeeded(r, "pinged", "") == 1 })
	if n := succeeded(runs, "pinged", ""); n != 1 {
		t.Fatalf("pinged ran %d times, want 1: %+v", n, runs)
	}
}
