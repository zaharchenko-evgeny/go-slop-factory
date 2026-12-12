package kittest

import (
	"context"
	"errors"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// startStore starts one run per run.start key and refuses a key a run already holds, like
// runtimekit.RunStore.ClaimRun.
type startStore struct {
	keys   map[string]bool
	starts []string
}

func (s *startStore) StartRun(_ context.Context, eff core.Effect, _ core.Facts) error {
	if s.keys[eff.Key] {
		return errors.New("start key held by a run")
	}
	s.keys[eff.Key] = true
	s.starts = append(s.starts, eff.Key)
	return nil
}

func (s *startStore) CancelRun(context.Context, core.Effect, core.Facts) error { return nil }

// devEngine builds an engine whose node dev starts on a manual event while the task is in in-dev,
// where a done run of dev moves the task on and a manual event in in-review moves it back. The engine
// reads the task's stage entries from j, so every tick keys its starts like the running daemon.
func devEngine(t *testing.T, j core.DeliveryJournal) (*core.Engine, *stageTracker) {
	t.Helper()
	reg := core.NewRegistry()
	reg.RegisterDomain(core.Domain{Name: "test", Effects: []core.EffectSpec{{Kind: "merge", DefaultTarget: "task"}}})
	cw, err := core.Compile(core.Definition{
		Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}}},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"merged"}},
			Nodes: map[string]core.NodeSpec{
				"dev": {Agent: "bot", On: []string{core.EventManual}, When: `task.stage == "in-dev"`},
			},
			Rules: []core.RawRule{
				{ID: "dev-done", On: []string{core.EventRunFinished}, When: `event.node == "dev" && event.outcome == "done"`,
					Do: []map[string]any{{core.EffectStageSet: "in-review"}}},
				{ID: "round-two", On: []string{core.EventManual}, When: `task.stage == "in-review"`,
					Do: []map[string]any{{core.EffectStageSet: "in-dev"}}},
				// The probes a reconcile drive sends: they move the task without a delivery ledger.
				{ID: "probe-out", On: []string{core.EventStageChanged}, When: `event.key == "probe-out"`,
					Do: []map[string]any{{core.EffectStageSet: "in-review"}}},
				{ID: "probe-back", On: []string{core.EventStageChanged}, When: `event.key == "probe-back"`,
					Do: []map[string]any{{core.EffectStageSet: "in-dev"}}},
			},
		},
	}, reg)
	if err != nil {
		t.Fatal(err)
	}
	tr := &stageTracker{task: core.TaskFacts{ID: "1", Tracker: "t", Stage: "in-dev"}, count: map[string]int{}}
	var se core.StageEntryJournal
	if s, ok := j.(core.StageEntryJournal); ok {
		se = s
	}
	eng, err := core.NewEngine(cw, nil, core.EngineOptions{Trackers: map[string]core.Tracker{"t": tr}, StageEntries: se})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { eng.Close() })
	return eng, tr
}

// manualEvent is a manual event for the engine's one task.
func manualEvent(key string) core.Delivery {
	d := delivery(key)
	d.Event.Environment = "main"
	return d
}

// finishedEvent is the run.finished delivery of a done outcome of node.
func finishedEvent(node string) core.Delivery {
	return core.Delivery{
		Event: core.Event{Key: "run.finished|" + node, Kind: core.EventRunFinished, Environment: "main",
			Task: core.TaskRef{Tracker: "t", ID: "1"}, Data: map[string]any{"node": node, "outcome": "done"}},
		Run: &core.RunFacts{Node: node, Outcome: "done"},
	}
}

// drive accepts, processes, and settles one delivery, like a surface drive does.
func drive(t *testing.T, q *core.Deliveries, eng *core.Engine, runs *startStore, d core.Delivery) {
	t.Helper()
	ctx := context.Background()
	if _, err := q.Accept(ctx, d); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Process(ctx, eng, d, core.ProcessOpts{Runs: runs}); err != nil {
		t.Fatalf("process %s: %v", d.Event.Key, err)
	}
	if _, err := q.Settle(ctx, d.Event.Key, nil); err != nil {
		t.Fatal(err)
	}
}

// startsAgainAfterReentry is the stranded-task case: a node that ran, moved the task on, and got
// the task back starts again instead of reusing the start key of its earlier run.
func startsAgainAfterReentry(t *testing.T, open Open) {
	j, _ := freshJournal(t, open)
	eng, tr := devEngine(t, j)
	q := core.NewDeliveries(j)
	runs := &startStore{keys: map[string]bool{}}

	drive(t, q, eng, runs, manualEvent("e1"))
	if len(runs.starts) != 1 {
		t.Fatalf("starts = %v, want the node to start once", runs.starts)
	}
	drive(t, q, eng, runs, finishedEvent("dev"))
	if tr.task.Stage != "in-review" {
		t.Fatalf("stage = %q, want in-review", tr.task.Stage)
	}
	drive(t, q, eng, runs, manualEvent("e2"))
	if tr.task.Stage != "in-dev" {
		t.Fatalf("stage = %q, want in-dev", tr.task.Stage)
	}
	drive(t, q, eng, runs, manualEvent("e3"))
	if len(runs.starts) != 2 || runs.starts[0] == runs.starts[1] {
		t.Fatalf("starts = %v, want a second start with a new key", runs.starts)
	}
}

// replayStartsOnce keeps the guarantee of starting each run.start key once: the same delivery
// processed again after the run finished resumes its stored start key and starts nothing.
func replayStartsOnce(t *testing.T, open Open) {
	ctx := context.Background()
	j, p := freshJournal(t, open)
	eng, _ := devEngine(t, j)
	q := core.NewDeliveries(j)
	runs := &startStore{keys: map[string]bool{}}
	d := manualEvent("e1")
	if _, err := q.Accept(ctx, d); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Process(ctx, eng, d, core.ProcessOpts{Runs: runs}); err != nil {
		t.Fatal(err)
	}
	if len(runs.starts) != 1 {
		t.Fatalf("starts = %v, want one", runs.starts)
	}
	j = reopenJournal(t, open, j, p) // the process dies before it settles the delivery
	q = core.NewDeliveries(j)
	pending, err := q.Recover(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if _, err := q.Process(ctx, eng, pending[0], core.ProcessOpts{Runs: runs}); err == nil {
		t.Fatal("the replay must reuse the stored start key and hit the run that holds it")
	}
	if len(runs.starts) != 1 {
		t.Fatalf("starts = %v, want the replay to start nothing", runs.starts)
	}
}

// startsAgainAfterProbeReentry is the row a reconcile drive hits: probes, not deliveries, move the
// task out of the node's stage and back, so no ledger records the entries. The node's next start
// must still get a token of its own instead of the one the earlier run holds.
func startsAgainAfterProbeReentry(t *testing.T, open Open) {
	ctx := context.Background()
	j, _ := freshJournal(t, open)
	eng, tr := devEngine(t, j)
	q := core.NewDeliveries(j)
	runs := &startStore{keys: map[string]bool{}}

	drive(t, q, eng, runs, manualEvent("e1"))
	for _, key := range []string{"probe-out", "probe-back"} {
		ev := core.Event{Key: key, Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "t", ID: "1"}}
		if _, err := eng.ProcessEvent(ctx, ev, nil, core.ProcessOpts{}); err != nil {
			t.Fatalf("probe %s: %v", key, err)
		}
	}
	if tr.task.Stage != "in-dev" {
		t.Fatalf("stage = %q, want the probes to move the task back to in-dev", tr.task.Stage)
	}
	drive(t, q, eng, runs, manualEvent("e2"))
	if len(runs.starts) != 2 || runs.starts[0] == runs.starts[1] {
		t.Fatalf("starts = %v, want a second start with a new key", runs.starts)
	}
}

// stageEntriesAdvance pins the stage-entry contract: the first entry counts 1, every entry advances
// it, it survives a reopen, and each task has its own count.
func stageEntriesAdvance(t *testing.T, open Open) {
	ctx := context.Background()
	j, p := freshJournal(t, open)
	ref := core.TaskRef{Tracker: "t", ID: "1"}
	se, ok := j.(core.StageEntryJournal)
	if !ok {
		t.Fatal("the journal must record stage entries: implement core.StageEntryJournal")
	}
	if n, err := se.StageEntries(ctx, "main", ref); err != nil || n != 1 {
		t.Fatalf("first entry = %d, %v, want 1", n, err)
	}
	for i := 0; i < 2; i++ {
		if err := se.EnterStage(ctx, "main", ref); err != nil {
			t.Fatal(err)
		}
	}
	se = reopenJournal(t, open, j, p).(core.StageEntryJournal)
	if n, err := se.StageEntries(ctx, "main", ref); err != nil || n != 3 {
		t.Fatalf("after two entries = %d, %v, want 3", n, err)
	}
	if n, _ := se.StageEntries(ctx, "main", core.TaskRef{Tracker: "t", ID: "2"}); n != 1 {
		t.Fatalf("another task = %d, want its own first entry", n)
	}
}
