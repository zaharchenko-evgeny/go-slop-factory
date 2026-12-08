package local_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/none"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func TestJournalThatStoresNothingIsRefused(t *testing.T) {
	f := newFixture(t, devScript)
	if err := f.reg.Register(none.Plugin()); err != nil {
		t.Fatal(err)
	}
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Journal = none.Name
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	want := `journal "none" stores nothing across restarts`
	errs := []error{surf.Apply(ctx, f.def, core.Plan{})}
	_, err = surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{})
	errs = append(errs, err)
	_, err = surf.Submit(ctx, f.def, core.Delivery{Event: core.Event{Key: "k", Kind: core.EventManual, Task: f.ref()}})
	errs = append(errs, err)
	for i, err := range errs {
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), `use journal "sqlite"`) {
			t.Fatalf("call %d: err = %v", i, err)
		}
	}
}

// settleLog wraps the journal of every driver and records how each delivery was settled.
type settleLog struct {
	mu        sync.Mutex
	failed    map[string]int
	completed map[string]bool
}

type loggedJournal struct {
	core.Journal
	log *settleLog
}

func (j loggedJournal) FailEvent(ctx context.Context, key, reason string, max int) (bool, error) {
	j.log.mu.Lock()
	j.log.failed[key]++
	j.log.mu.Unlock()
	return j.Journal.FailEvent(ctx, key, reason, max)
}

func (j loggedJournal) CompleteEvent(ctx context.Context, key string) error {
	j.log.mu.Lock()
	j.log.completed[key] = true
	j.log.mu.Unlock()
	return j.Journal.CompleteEvent(ctx, key)
}

func TestFailedCompletionDoesNotCancelItsSibling(t *testing.T) {
	f := newFixture(t, devScript)
	f.reg.RegisterDomain(core.Domain{Name: "test-boom", Effects: []core.EffectSpec{{Kind: "boom", DefaultTarget: "task"}}})
	log := &settleLog{failed: map[string]int{}, completed: map[string]bool{}}
	f.reg.RegisterJournal("logged", func(_ string, cfg core.JournalConfig) (core.Journal, error) {
		j, err := f.reg.NewJournal("sqlite", cfg)
		return loggedJournal{Journal: j, log: log}, err
	})
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Journal = "logged"
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.def.Factory.Agents["fast"] = core.AgentSpec{Role: "dev", Harness: "shell",
		Settings: map[string]any{"command": `printf '{"outcome":"done"}' > "$FACTORY_OUT/outcome.json"`}}
	f.def.Factory.Agents["slow"] = core.AgentSpec{Role: "dev", Harness: "shell",
		Settings: map[string]any{"command": `sleep 1; printf '{"outcome":"done"}' > "$FACTORY_OUT/outcome.json"`}}
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "fast", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{
			"fast": {Agent: "fast", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`, Output: "read-only",
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"boom": map[string]any{}}}}}},
			"slow": {Agent: "slow", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`, Output: "read-only",
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:slow"}, {"stage.set": "done"}}}}},
		},
	}

	_, err = surf.RunTask(context.Background(), f.def, f.ref(), core.RunOpts{})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("the drive must return the failed completion's error, got %v", err)
	}
	if task := f.task(); task.Stage != "done" || !trackerkit.HasLabel(task, "done:slow") {
		t.Fatalf("the sibling's outcome must apply: stage %q labels %v", task.Stage, trackerkit.Labels(task))
	}
	key := map[string]string{}
	for _, r := range f.runs() {
		if r.State != core.RunStateSucceeded {
			t.Fatalf("run %s of %s = %s (%s)", r.RunID, r.Node, r.State, r.Note)
		}
		key[r.Node] = core.EffectKey(core.EventRunFinished, string(r.RunID))
	}
	if len(key) != 2 {
		t.Fatalf("runs = %+v", f.runs())
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if !log.completed[key["slow"]] || log.failed[key["slow"]] != 0 {
		t.Fatalf("slow's delivery: completed %v, failed attempts %d", log.completed[key["slow"]], log.failed[key["slow"]])
	}
	if log.completed[key["fast"]] || log.failed[key["fast"]] != 1 {
		t.Fatalf("fast's delivery: completed %v, failed attempts %d", log.completed[key["fast"]], log.failed[key["fast"]])
	}
}
