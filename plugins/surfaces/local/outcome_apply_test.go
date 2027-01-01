package local_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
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

// The agent applies its own outcome only. What follows is the driver's, which can finish it after a
// crash: the run keeps no journal, and a rule that it left half-applied would be lost.
func TestRulesAfterAnOutcomeAreLeftToTheDriver(t *testing.T) {
	f := newFixture(t, devScript)
	seen := filepath.Join(t.TempDir(), "seen")
	f.setAgent("first", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{
		"command": `factory outcome ok && cp "` + f.tasksDir + `/T-1.md" "` + seen + `"`}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Waiting: map[string]core.WaitingStageSpec{"answer": {Wait: `hasLabel("reply")`}},
			Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "first", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{"first": {Agent: "first", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`,
			Config: map[string]any{"output": "read-only"}, Outcomes: map[string]core.OutcomeSpec{"ok": {Do: effects{{"label.set": "reply"}, {"stage.set": "answer"}}}}}},
		Rules: []core.RawRule{{ID: "catch", On: []string{core.EventStageChanged, trackerkit.EventLabelAdded},
			When: `task.stage == "answer" && hasLabel("reply")`, Do: effects{{"label.unset": "reply"}, {"stage.set": "done"}}}},
	}
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(seen)
	if err != nil || !strings.Contains(string(b), "stage: answer") || !strings.Contains(string(b), "reply") {
		t.Fatalf("after the outcome the task was\n%s\n%v", b, err)
	}
	if task := f.task(); task.Stage != "done" || trackerkit.HasLabel(task, "reply") {
		t.Fatalf("task = stage %q labels %v, runs %+v", task.Stage, trackerkit.Labels(task), f.runs())
	}
}

// A rule that follows from one agent's outcome does not wait for the other agents of the task.
func TestRulesAfterAnOutcomeDoNotWaitForOtherAgents(t *testing.T) {
	f := newFixture(t, devScript)
	on := []string{core.EventStageChanged, trackerkit.EventLabelAdded}
	f.setAgent("quick", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": `factory outcome ok`}})
	f.setAgent("slow", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{
		"command": `for i in $(seq 200); do grep -q routed "` + f.tasksDir + `/T-1.md" && exec factory outcome ok; sleep 0.05; done; exit 1`}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "slow", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{
			"quick": {Agent: "quick", On: on, When: `task.stage == "in-dev" && !hasLabel("checked")`,
				Config: map[string]any{"output": "read-only"}, Outcomes: map[string]core.OutcomeSpec{"ok": {Do: effects{{"label.set": "checked"}}}}},
			"slow": {Agent: "slow", On: on, When: `task.stage == "in-dev"`,
				Config: map[string]any{"output": "read-only"}, Outcomes: map[string]core.OutcomeSpec{"ok": {Do: effects{{"stage.set": "done"}}}}},
		},
		Rules: []core.RawRule{{ID: "route", On: on, When: `hasLabel("checked") && !hasLabel("routed")`, Do: effects{{"label.set": "routed"}}}},
	}
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if task := f.task(); task.Stage != "done" {
		t.Fatalf("task = stage %q labels %v, runs %+v", task.Stage, trackerkit.Labels(task), f.runs())
	}
}

// An action applies at once and every time the agent calls it, and the run goes on to its outcome. A
// call after the outcome moved the task fails, so the agent learns that it changed nothing.
func TestActionsApplyBeforeTheRunEnds(t *testing.T) {
	f := newFixture(t, devScript)
	sent := f.inbox()
	late := filepath.Join(t.TempDir(), "late")
	f.setAgent("first", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{
		"command": `set -e
factory do tell --text one
factory do tell --text two
factory do mark
grep -q checked "` + f.tasksDir + `/T-1.md"
factory outcome ok
factory do tell --text three 2>"` + late + `" || echo "exit $?" >>"` + late + `"`}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "first", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{"first": {Agent: "first", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`,
			Config:   map[string]any{"output": "read-only"},
			Outcomes: map[string]core.OutcomeSpec{"ok": {Do: effects{{"stage.set": "done"}}}},
			Actions:  map[string]core.ActionSpec{"tell": {Do: notify("$run.text")}, "mark": {Do: effects{{"label.set": "checked"}}}}}},
	}
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if task := f.task(); task.Stage != "done" || !trackerkit.HasLabel(task, "checked") || succeeded(f.runs(), "first", "T-1") != 1 {
		t.Fatalf("task = stage %q labels %v, runs %+v", task.Stage, trackerkit.Labels(task), f.runs())
	}
	if got := sent(); !slices.Equal(got, []string{"one", "two"}) {
		t.Fatalf("messages = %q", got)
	}
	if b, _ := os.ReadFile(late); !strings.Contains(string(b), "applied nothing") || !strings.Contains(string(b), "exit 10") {
		t.Fatalf("a late action answered %q", b)
	}
}

// TestRunKeepsWhatItsAgentReported covers the record of a run: the journal names the outcome the agent
// chose, and the log dir keeps the prompt and every report, also one that came too late.
func TestRunKeepsWhatItsAgentReported(t *testing.T) {
	f := newFixture(t, devScript)
	f.setAgent("first", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{
		"command": "factory do mark && factory outcome changes --note 'two findings' && factory do mark || true"}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "first", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{"first": {Agent: "first", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`,
			Config:   map[string]any{"output": "read-only"},
			Outcomes: map[string]core.OutcomeSpec{"changes": {Do: effects{{"stage.set": "done"}}}},
			Actions:  map[string]core.ActionSpec{"mark": {Do: effects{{"label.set": "checked"}}}}}},
	}
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	runs := f.runs()
	if len(runs) != 1 || runs[0].State != core.RunStateSucceeded || runs[0].Outcome != "changes" || runs[0].Note != "two findings" {
		t.Fatalf("runs = %+v, want the outcome and the note of the agent", runs)
	}
	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(sd.LogsDir(), string(runs[0].RunID))
	reports, err := runtimekit.ReadRunReports(filepath.Join(dir, runtimekit.RunReportsFile))
	if err != nil || len(reports) != 3 {
		t.Fatalf("reports = %+v, %v", reports, err)
	}
	if r := reports[0]; r.Kind != runtimekit.ReportAction || r.Name != "mark" || !slices.Equal(r.Effects, []string{"label.set checked"}) {
		t.Errorf("action report = %+v", r)
	}
	if r := reports[1]; r.Kind != runtimekit.ReportOutcome || !slices.Equal(r.Effects, []string{"stage.set done"}) || r.Error != "" {
		t.Errorf("outcome report = %+v", r)
	}
	if r := reports[2]; !strings.Contains(r.Error, "applied nothing") {
		t.Errorf("late report = %+v, want why it was refused", r)
	}
	if b, err := os.ReadFile(filepath.Join(dir, runtimekit.RunPromptFile)); err != nil || !strings.Contains(string(b), "T-1") {
		t.Errorf("prompt = %q, %v", b, err)
	}
}
