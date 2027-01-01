package local_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/webhook"
)

// inbox configures a notification channel on f and returns the texts it received so far.
func (f *fixture) inbox() func() []string {
	f.t.Helper()
	for _, p := range []core.Plugin{notifications.Plugin(), webhook.Plugin()} {
		if err := f.reg.Register(p); err != nil {
			f.t.Fatal(err)
		}
	}
	var mu sync.Mutex
	var texts []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var msg notifications.Message
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			f.t.Errorf("decode message: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		texts = append(texts, msg.Text)
	}))
	f.t.Cleanup(srv.Close)
	f.def.Factory.Config["notifications"] = map[string]any{"channels": map[string]any{"me": map[string]any{"type": "webhook", "url": srv.URL}}}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(texts)
	}
}

func notify(text string) effects {
	return effects{{"notify": map[string]any{"title": "t", "text": text}}}
}

// The agent's outcome applies its effects although the run has no task. The driver then only starts
// the after: node: it applies neither the reported outcome again nor an outcome nobody reported.
func TestTasklessOutcomeAppliesOnceAndStartsTheChain(t *testing.T) {
	f := newFixture(t, devScript)
	sent := f.inbox()
	f.writeTask("T-1", "Add main", "done")
	f.def.Factory.Config["webhooks"] = map[string]any{"mail": map[string]any{}}
	f.setAgent("triage", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": `factory outcome tell --summary "pay the invoice"`}})
	f.setAgent("next", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{
		"command": `case "$FACTORY_EVENT" in *'Invoice overdue'*'"kind":"webhook"'*) ;; *) echo "event: $FACTORY_EVENT"; exit 1 ;; esac`}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}},
		Nodes: map[string]core.NodeSpec{
			"triage": {Agent: "triage", Config: map[string]any{"webhook": "mail", "output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"tell": {Do: notify("$run.summary")}, "done": {Do: notify("nobody reported done")}}},
			"next": {Agent: "next", After: []string{"triage"}, Config: map[string]any{"output": "read-only"}},
		},
	}
	src := &fakeSource{ran: make(chan struct{}), evs: []core.Event{
		triggerkit.ParseWebhookEvent("mail", map[string]any{"subject": "Invoice overdue"}, "mail-1", time.Now().UTC())}}
	runs := runDaemon(t, f, src, "next did not run", func(r []runtimekit.RunRecord) bool {
		return slices.ContainsFunc(r, func(r runtimekit.RunRecord) bool { return r.Node == "next" && !r.Active() })
	})
	if succeeded(runs, "triage", "") != 1 || succeeded(runs, "next", "") != 1 {
		t.Fatalf("runs = %+v", runs)
	}
	if got := sent(); !slices.Equal(got, []string{"pay the invoice"}) {
		t.Fatalf("messages = %q, want the reported outcome once", got)
	}
}

// An outcome that leaves the stage alone applies at once and its run still starts the after: node.
func TestTaskOutcomeWithoutStageMoveStartsTheAfterNode(t *testing.T) {
	f := newFixture(t, devScript)
	f.setAgent("first", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": `factory outcome ok`}})
	f.setAgent("second", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": `factory outcome ok`}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "first", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{
			"first": {Agent: "first", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev" && !hasLabel("checked")`,
				Config: map[string]any{"output": "read-only"}, Outcomes: map[string]core.OutcomeSpec{"ok": {Do: effects{{"label.set": "checked"}}}}},
			"second": {Agent: "second", After: []string{"first"}, When: `hasLabel("checked")`,
				Config: map[string]any{"output": "read-only"}, Outcomes: map[string]core.OutcomeSpec{"ok": {Do: effects{{"stage.set": "done"}}}}},
		},
	}
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if task := f.task(); task.Stage != "done" || !trackerkit.HasLabel(task, "checked") {
		t.Fatalf("task = stage %q labels %v, runs %+v", task.Stage, trackerkit.Labels(task), f.runs())
	}
	if runs := f.runs(); len(runs) != 2 || succeeded(runs, "first", "T-1") != 1 || succeeded(runs, "second", "T-1") != 1 {
		t.Fatalf("each node must run once: %+v", runs)
	}
}
