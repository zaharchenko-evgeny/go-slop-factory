package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// failingRuns fails StartRun while fail > 0, like a surface that crashed after the stage.set.
type failingRuns struct {
	recordingRuns
	fail int
}

func (f *failingRuns) StartRun(ctx context.Context, eff core.Effect, facts core.Facts) error {
	if f.fail > 0 {
		f.fail--
		return errors.New("surface unavailable")
	}
	return f.recordingRuns.StartRun(ctx, eff, facts)
}

func replayEngine(t *testing.T, tr core.Tracker, rules []core.RawRule, nodes map[string]core.NodeSpec) *core.Engine {
	t.Helper()
	return replayEngineWith(t, tr, rules, nodes, nil)
}

// replayEngineWith is replayEngine with the journal whose stage entries every tick keys its run.start
// from.
func replayEngineWith(t *testing.T, tr core.Tracker, rules []core.RawRule, nodes map[string]core.NodeSpec, se core.StageEntryJournal) *core.Engine {
	t.Helper()
	cw := compile(t, core.Definition{
		Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}}},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Rules:  rules,
			Nodes:  nodes,
		},
	})
	eng, err := core.NewEngine(cw, nil, core.EngineOptions{Trackers: map[string]core.Tracker{"t": tr}, Now: testNow, StageEntries: se})
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

// A stage.set to the stage the task is already in moves nothing. When the run.start decided with it
// failed after the stage.set reached the ledger, the replay must still hand the run over.
func TestReplayOfNoopStageSetStillStartsTheRun(t *testing.T) {
	ctx := context.Background()
	tr := &statefulTracker{stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}}
	eng := replayEngine(t, tr,
		[]core.RawRule{{ID: "stay", On: []string{core.EventManual}, Do: []map[string]any{{core.EffectStageSet: "open"}}}},
		map[string]core.NodeSpec{"n": {Agent: "a", On: []string{core.EventManual}}})
	q := core.NewDeliveries(newMemJournal())
	dl := manualDelivery("ev")
	runs := &failingRuns{fail: 1}

	if _, err := q.Process(ctx, eng, dl, core.ProcessOpts{Runs: runs}); err == nil {
		t.Fatal("first attempt must fail in StartRun")
	}
	pr, err := q.Process(ctx, eng, dl, core.ProcessOpts{Runs: runs})
	if err != nil {
		t.Fatal(err)
	}
	if len(pr.Starts) != 1 || len(runs.started) != 1 {
		t.Fatalf("starts=%v started=%v, want the run handed over on replay", pr.Starts, runs.started)
	}
	if pr.StageChanged || pr.NewStage != "" {
		t.Fatalf("a ledgered no-op stage.set must not report a stage move: %+v", pr)
	}
}

// failOnceTracker fails comment.put once, so the tick derived from a stage move can crash.
type failOnceTracker struct {
	statefulTracker
	fail int
}

func (f *failOnceTracker) Apply(ctx context.Context, eff core.Effect) error {
	if eff.Kind == effCommentPut && f.fail > 0 {
		f.fail--
		return errors.New("tracker unavailable")
	}
	return f.statefulTracker.Apply(ctx, eff)
}

// A stage.set that moved the task and reached the ledger is replayed as a move, although the fresh
// facts already show the new stage.
func TestReplayOfMovingStageSetStillReportsTheMove(t *testing.T) {
	ctx := context.Background()
	tr := &failOnceTracker{statefulTracker: statefulTracker{stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}}, fail: 1}
	eng := replayEngine(t, tr, []core.RawRule{
		{ID: "move", On: []string{core.EventManual}, Do: []map[string]any{{core.EffectStageSet: "review"}}},
		{ID: "note", On: []string{core.EventStageChanged}, Do: []map[string]any{{effCommentPut: "moved"}}},
	}, nil)
	j := newMemJournal()
	q := core.NewDeliveries(j)
	dl := manualDelivery("ev")

	if _, err := q.Process(ctx, eng, dl, core.ProcessOpts{}); err == nil {
		t.Fatal("first attempt must fail in the derived tick")
	}
	stored, ok, _ := j.Decision(ctx, "ev", "main|ev")
	if !ok || len(stored) != 1 || stored[0].DecidedStage == nil || *stored[0].DecidedStage != "open" {
		t.Fatalf("stored decision = %+v, want the stage.set with DecidedStage open", stored)
	}
	pr, err := q.Process(ctx, eng, dl, core.ProcessOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if !pr.StageChanged || pr.NewStage != "review" {
		t.Fatalf("replay lost the stage move: %+v", pr)
	}
	for _, eff := range append(append([]core.Effect{}, stored...), append(tr.applied, pr.Tick.Effects...)...) {
		if _, leaked := eff.Args["decided_stage"]; leaked {
			t.Fatalf("decided_stage leaked into Args of %s: %v", eff.Key, eff.Args)
		}
	}
	for _, eff := range pr.Tick.Effects {
		if eff.DecidedStage != nil {
			t.Fatalf("reported effect %s carries the replay-only DecidedStage", eff.Key)
		}
	}
}

// The stored decision is JSON, so DecidedStage must survive it, also when the stage is empty.
func TestDecidedStageRoundTripsThroughJSON(t *testing.T) {
	for _, stage := range []string{"open", ""} {
		in := []core.Effect{{Key: "k", Kind: core.EffectStageSet, DecidedStage: &stage}, {Key: "n", Kind: "comment.put"}}
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		var out []core.Effect
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		if out[0].DecidedStage == nil || *out[0].DecidedStage != stage || out[1].DecidedStage != nil {
			t.Fatalf("round trip of %q gave %s", stage, raw)
		}
	}
}

func TestDispatchEffectRejectsRunEffects(t *testing.T) {
	for _, kind := range []string{core.EffectRunStart, core.EffectRunCancel} {
		t.Run(kind, func(t *testing.T) {
			reg := testRegistry()
			h := &kindDispatcher{kind: kind}
			reg.RegisterDomain(core.Domain{
				Name:    "ping",
				Effects: []core.EffectSpec{{Kind: "ping.send", DefaultTarget: "task"}},
				Rules:   []core.RawRule{{ID: "ping", On: []string{"ping.requested"}, Do: []map[string]any{{"ping.send": map[string]any{}}}}},
				Extension: func(*core.CompiledWorkflow, *core.Registry) (core.Extension, error) {
					return core.Extension{Effects: h}, nil
				},
			})
			cw, err := core.Compile(core.Definition{
				Factory: core.FactoryConfig{
					Name:         "f",
					Trackers:     map[string]core.ProviderConfig{"t": {Adapter: "stub"}},
					Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}},
				},
				Workflow: core.WorkflowConfig{Stages: core.StagesConfig{Final: []string{"done"}}},
			}, reg)
			if err != nil {
				t.Fatal(err)
			}
			runs := &recordingRuns{}
			eng, err := core.NewEngine(cw, reg, core.EngineOptions{
				Trackers: map[string]core.Tracker{"t": &stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}},
				Now:      testNow,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = eng.ProcessEvent(context.Background(), core.Event{
				Key: "p", Kind: "ping.requested", Environment: "main", Task: core.TaskRef{Tracker: "t", ID: "T-1"},
			}, nil, core.ProcessOpts{Runs: runs})
			if err == nil || !strings.Contains(err.Error(), "cannot dispatch") {
				t.Fatalf("err = %v, want a refusal to dispatch %s", err, kind)
			}
			if len(runs.started)+len(runs.cancelled) != 0 {
				t.Fatalf("run control reached: started=%v cancelled=%v", runs.started, runs.cancelled)
			}
		})
	}
}

// kindDispatcher dispatches one effect of kind from inside an effect handler.
type kindDispatcher struct{ kind string }

func (k *kindDispatcher) Name() string    { return "ping" }
func (k *kindDispatcher) Kinds() []string { return []string{"ping.send"} }
func (k *kindDispatcher) Apply(ctx context.Context, eff core.Effect) error {
	return core.EffectDispatcherFrom(ctx).DispatchEffect(ctx, core.Effect{
		Key: eff.Key + ":sub", Kind: k.kind, Target: eff.Target, Args: map[string]any{"node": "n"},
	})
}
