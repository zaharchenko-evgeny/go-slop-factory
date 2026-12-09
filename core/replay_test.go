package core_test

import (
	"context"
	"errors"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// labelTracker keeps the labels of its task: label.set adds one, label.unset removes it.
type labelTracker struct {
	stubTracker
	count map[string]int
}

func (l *labelTracker) Apply(_ context.Context, eff core.Effect) error {
	l.count[eff.Kind]++
	v, _ := eff.Args["value"].(string)
	switch eff.Kind {
	case effLabelSet:
		l.task = withLabel(l.task, v)
	case effLabelUnset:
		kept := []string{}
		for _, x := range taskLabels(l.task) {
			if x != v {
				kept = append(kept, x)
			}
		}
		l.task.Data = map[string]any{"labels": kept}
	}
	return nil
}

// headFacts serves the "pr" namespace with a head the test can move.
type headFacts struct{ head *string }

func (headFacts) Name() string      { return "pr" }
func (headFacts) Namespace() string { return "pr" }
func (h headFacts) Read(context.Context, string, core.EnvironmentSpec, core.TaskRef, core.Facts) (any, error) {
	return prFacts{Head: *h.head}, nil
}

// mergeHandler fails the first fail merges and records the expected head of every merge it applies.
type mergeHandler struct {
	fail  int
	heads []any
}

func (m *mergeHandler) Name() string    { return "merge" }
func (m *mergeHandler) Kinds() []string { return []string{effMerge} }
func (m *mergeHandler) Apply(_ context.Context, eff core.Effect) error {
	if m.fail > 0 {
		m.fail--
		return errors.New("code host unavailable")
	}
	m.heads = append(m.heads, eff.Expect["head"])
	return nil
}

// mergeEngine decides do for every manual event while when holds, like factory/workflow.yaml merge-ready.
func mergeEngine(t *testing.T, when string, do []map[string]any, labels ...string) (*core.Engine, *labelTracker, *mergeHandler, *string) {
	t.Helper()
	cw := compile(t, core.Definition{
		Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}}},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Rules:  []core.RawRule{{ID: "merge-ready", On: []string{core.EventManual}, When: when, Do: do}},
		},
	})
	task := core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "approved", Data: map[string]any{"labels": labels}}
	tr := &labelTracker{stubTracker: stubTracker{name: "t", task: task}, count: map[string]int{}}
	head := "h1"
	mh := &mergeHandler{fail: 1}
	eng, err := core.NewEngine(cw, nil, core.EngineOptions{
		Trackers:      map[string]core.Tracker{"t": tr},
		FactProviders: []core.FactProvider{headFacts{&head}},
		Handlers:      []core.EffectHandler{mh},
		Now:           testNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	return eng, tr, mh, &head
}

var mergeReady = []map[string]any{{effLabelUnset: "factory:merge"}, {effMerge: map[string]any{"expect": map[string]any{"head": "$pr.head"}}}}

// only returns the one decision m stores.
func (m *memJournal) only(t *testing.T) []core.Effect {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.decisions) != 1 {
		t.Fatalf("decisions = %v, want one", m.decisions)
	}
	for _, effs := range m.decisions {
		return effs
	}
	return nil
}

// The first effect makes the rule's own guard false and the second fails once. The replay resumes
// the stored decision: the merge is applied once and the label is not removed twice.
func TestReplayResumesDecisionWhoseGuardTheFirstEffectTurnedFalse(t *testing.T) {
	ctx := context.Background()
	eng, tr, mh, _ := mergeEngine(t, `"factory:merge" in labels`, mergeReady, "factory:merge")
	j := newMemJournal()
	q := core.NewDeliveries(j)
	dl := manualDelivery("ev-merge")
	if fresh, err := q.Accept(ctx, dl); !fresh || err != nil {
		t.Fatal(fresh, err)
	}
	_, err := q.Process(ctx, eng, dl, core.ProcessOpts{})
	if err == nil || tr.count[effLabelUnset] != 1 || len(mh.heads) != 0 {
		t.Fatalf("first attempt: err=%v unset=%d merges=%v", err, tr.count[effLabelUnset], mh.heads)
	}
	if _, err := q.Settle(ctx, dl.Event.Key, err); err != nil {
		t.Fatal(err)
	}

	pending, _ := q.Recover(ctx)
	if len(pending) != 1 {
		t.Fatalf("pending = %+v", pending)
	}
	if _, err := q.Process(ctx, eng, pending[0], core.ProcessOpts{}); err != nil {
		t.Fatal(err)
	}
	if tr.count[effLabelUnset] != 1 || len(mh.heads) != 1 || mh.heads[0] != "h1" {
		t.Fatalf("after replay: unset=%d merges=%v, want each once", tr.count[effLabelUnset], mh.heads)
	}
	if len(j.decisions) == 0 {
		t.Fatal("the decision must stay stored until the delivery completes")
	}
	if _, err := q.Settle(ctx, dl.Event.Key, nil); err != nil {
		t.Fatal(err)
	}
	if len(j.decisions) != 0 {
		t.Fatalf("decisions left after completion: %v", j.decisions)
	}
}

// A resumed effect whose precondition fails is stale: the tick is decided again from fresh facts.
func TestStaleStoredDecisionIsDecidedAgain(t *testing.T) {
	ctx := context.Background()
	do := []map[string]any{{effLabelSet: "seen"}, {effMerge: map[string]any{"expect": map[string]any{"head": "$pr.head"}}}}
	eng, tr, mh, head := mergeEngine(t, `true`, do)
	j := newMemJournal()
	q := core.NewDeliveries(j)
	dl := manualDelivery("ev-stale")
	if _, err := q.Accept(ctx, dl); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Process(ctx, eng, dl, core.ProcessOpts{}); err == nil {
		t.Fatal("the first merge must fail")
	}
	if stored := j.only(t); len(stored) != 2 || stored[1].Expect["head"] != "h1" {
		t.Fatalf("stored decision = %+v", stored)
	}

	*head = "h2" // the pull request moved on: the stored merge is stale
	if _, err := q.Process(ctx, eng, dl, core.ProcessOpts{}); err != nil {
		t.Fatal(err)
	}
	if len(mh.heads) != 1 || mh.heads[0] != "h2" || tr.count[effLabelSet] != 1 {
		t.Fatalf("merges=%v label.set=%d, want one merge at the fresh head", mh.heads, tr.count[effLabelSet])
	}
	if stored := j.only(t); len(stored) != 2 || stored[1].Expect["head"] != "h2" {
		t.Fatalf("the fresh decision must replace the stale one, got %+v", stored)
	}
}

// A taskless delivery runs in every environment under one key: each environment keeps its own decision.
func TestOneDeliveryInTwoEnvironmentsKeepsTwoDecisions(t *testing.T) {
	ctx := context.Background()
	cw := compile(t, core.Definition{
		Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"a": {Tracker: "t"}, "b": {Tracker: "t"}}},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Rules: []core.RawRule{{ID: "in", On: []string{core.EventManual}, When: `true`,
				Do: []map[string]any{{effLabelSet: "$env.name"}}}},
		},
	})
	tr := &labelTracker{stubTracker: stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}, count: map[string]int{}}
	eng, err := core.NewEngine(cw, nil, core.EngineOptions{
		Trackers: map[string]core.Tracker{"t": tr},
		Now:      testNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	q := core.NewDeliveries(newMemJournal())
	for _, env := range []string{"a", "b"} {
		dl := manualDelivery("hook")
		dl.Event.Environment = env
		if _, err := q.Process(ctx, eng, dl, core.ProcessOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	if got := taskLabels(tr.task); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("labels = %v, want one per environment", got)
	}
}

// A stored run.start is stale once the task left the stage it was decided in.
func TestResumedRunStartExpectsItsStage(t *testing.T) {
	ctx := context.Background()
	cw := compile(t, core.Definition{
		Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}}},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Rules:  []core.RawRule{{ID: "merge", On: []string{core.EventManual}, When: `true`, Do: []map[string]any{{effMerge: map[string]any{}}}}},
			Nodes:  map[string]core.NodeSpec{"n": {Agent: "a", On: []string{core.EventManual}, When: `task.stage == "open"`}},
		},
	})
	tr := &labelTracker{stubTracker: stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}, count: map[string]int{}}
	mh := &mergeHandler{fail: 1}
	eng, err := core.NewEngine(cw, nil, core.EngineOptions{
		Trackers: map[string]core.Tracker{"t": tr},
		Handlers: []core.EffectHandler{mh},
		Now:      testNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	j := newMemJournal()
	q := core.NewDeliveries(j)
	dl := manualDelivery("ev")
	runs := &recordingRuns{}
	if _, err := q.Process(ctx, eng, dl, core.ProcessOpts{Runs: runs}); err == nil || len(runs.started) != 0 {
		t.Fatalf("first attempt: starts=%v err=%v, want no start from a failed tick", runs.started, err)
	}
	for _, eff := range j.only(t) {
		if eff.Kind == core.EffectRunStart && eff.Expect["stage"] != "open" {
			t.Fatalf("stored run.start expects %v, want stage open", eff.Expect)
		}
	}
	tr.task.Stage = "elsewhere"
	if _, err := q.Process(ctx, eng, dl, core.ProcessOpts{Runs: runs}); err != nil || len(runs.started) != 0 || len(mh.heads) != 1 {
		t.Fatalf("replay: starts=%v merges=%d err=%v, want no start for the stage the task left", runs.started, len(mh.heads), err)
	}
}

// A retired delivery leaves no stored decision behind.
func TestRetiredDeliveryDropsItsDecisions(t *testing.T) {
	ctx := context.Background()
	eng, _, mh, _ := mergeEngine(t, `true`, mergeReady, "factory:merge")
	mh.fail = 1 << 20
	j := newMemJournal()
	q := core.NewDeliveries(j)
	dl := manualDelivery("ev-poison")
	if _, err := q.Accept(ctx, dl); err != nil {
		t.Fatal(err)
	}
	for retired := false; !retired; {
		_, err := q.Process(ctx, eng, dl, core.ProcessOpts{})
		if len(j.decisions) == 0 {
			t.Fatal("a failing attempt keeps its decision")
		}
		if retired, err = q.Settle(ctx, dl.Event.Key, err); err != nil {
			t.Fatal(err)
		}
	}
	if len(j.decisions) != 0 {
		t.Fatalf("decisions left after retirement: %v", j.decisions)
	}
}

func TestReplayAfterMovingStageSetOmitsOldRunStartAndReplaysFollowUps(t *testing.T) {
	ctx := context.Background()
	cw := compile(t, core.Definition{
		Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}}},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final:   []string{"done"},
				Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "dev", Timeout: "1h"}},
			},
			Rules: []core.RawRule{
				{ID: "move", On: []string{core.EventManual}, When: `task.stage == "open"`, Do: []map[string]any{{"stage.set": "in-dev"}}},
			},
			Nodes: map[string]core.NodeSpec{
				"old": {Agent: "a", On: []string{core.EventManual}, When: `task.stage == "open"`},
				"dev": {Agent: "a", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`},
			},
		},
	})
	tr := &statefulTracker{stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}}
	mh := &mergeHandler{}
	eng, err := core.NewEngine(cw, nil, core.EngineOptions{
		Trackers: map[string]core.Tracker{"t": tr},
		Handlers: []core.EffectHandler{mh},
		Now:      testNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	j := newMemJournal()
	q := core.NewDeliveries(j)
	dl := manualDelivery("ev-move")
	if fresh, err := q.Accept(ctx, dl); !fresh || err != nil {
		t.Fatal(fresh, err)
	}

	// Simulate attempt 1 applying stage.set ("open" -> "in-dev") and crashing before completing,
	// with StopOnStageChange so derived stage.changed was not drained yet.
	pr1, err := q.Process(ctx, eng, dl, core.ProcessOpts{StopOnStageChange: true, Runs: &recordingRuns{}})
	if err != nil || !pr1.StageChanged || pr1.NewStage != "in-dev" || len(pr1.Starts) != 0 {
		t.Fatalf("attempt 1: pr=%+v err=%v", pr1, err)
	}
	for _, eff := range j.only(t) {
		if eff.Kind == core.EffectRunStart {
			t.Fatalf("stored decision must omit run.start from moving tick, got %+v", j.only(t))
		}
	}

	// Replay: stage.set hits ledger, stageMoved is still detected, derived stage.changed starts "dev" (never "old").
	runs := &recordingRuns{}
	pr2, err := q.Process(ctx, eng, dl, core.ProcessOpts{Runs: runs})
	if err != nil {
		t.Fatalf("replay err = %v", err)
	}
	if !pr2.StageChanged || pr2.NewStage != "in-dev" || len(runs.started) != 1 || runs.started[0].Args["node"] != "dev" {
		t.Fatalf("replay: pr=%+v started=%+v, want 1 start of node dev", pr2, runs.started)
	}
}
