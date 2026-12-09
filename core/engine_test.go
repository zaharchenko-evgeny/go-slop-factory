package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestNewEngineClosesBuiltAdaptersWhenInitFails(t *testing.T) {
	reg := testRegistry()
	tr := &closerTracker{stubTracker: stubTracker{name: "t"}}
	reg.RegisterTracker("closer-tracker", func(string, core.ProviderConfig) (core.Tracker, error) { return tr, nil })
	reg.RegisterDomain(core.Domain{
		Name: "broken",
		Extension: func(*core.CompiledWorkflow, *core.Registry) (core.Extension, error) {
			return core.Extension{}, errors.New("no connection")
		},
	})
	cw, err := core.Compile(core.Definition{
		Factory: core.FactoryConfig{
			Name:         "f",
			Trackers:     map[string]core.ProviderConfig{"t": {Adapter: "closer-tracker"}},
			Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}},
		},
		Workflow: core.WorkflowConfig{Stages: core.StagesConfig{Final: []string{"done"}}},
	}, reg)
	if err != nil {
		t.Fatal(err)
	}
	if eng, err := core.NewEngine(cw, reg, core.EngineOptions{}); err == nil || eng != nil {
		t.Fatalf("NewEngine = %v, %v; want the extension error", eng, err)
	}
	if tr.closed != 1 {
		t.Fatalf("tracker closed %d times, want 1", tr.closed)
	}
}

// A run.start decided together with a stage.set that moves the task must not reach RunControl:
// the task left the stage the run was decided for.
func TestProcessEventStartsNoRunWhenTheTickMovesTheStage(t *testing.T) {
	cw := compile(t, core.Definition{
		Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}}},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Rules:  []core.RawRule{{ID: "move", On: []string{core.EventManual}, When: `true`, Do: []map[string]any{{"stage.set": "done"}}}},
			Nodes:  map[string]core.NodeSpec{"n": {Agent: "a", On: []string{core.EventManual}}},
		},
	})
	eng, err := core.NewEngine(cw, nil, core.EngineOptions{
		Trackers: map[string]core.Tracker{"t": &stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}},
		Now:      testNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	runs := &recordingRuns{}
	pr, err := eng.ProcessEvent(context.Background(), manualDelivery("ev").Event, nil, core.ProcessOpts{Runs: runs})
	if err != nil {
		t.Fatal(err)
	}
	decided := 0
	for _, eff := range pr.Tick.Effects {
		if eff.Kind == core.EffectRunStart {
			decided++
		}
	}
	if decided != 1 || !pr.StageChanged {
		t.Fatalf("effects=%+v stageChanged=%v, want a run.start and a stage move in one tick", pr.Tick.Effects, pr.StageChanged)
	}
	if len(runs.started) != 0 || len(pr.Starts) != 0 {
		t.Fatalf("started=%v starts=%v, want none for the stage the task left", runs.started, pr.Starts)
	}
}

type dispatchingHandler struct {
	owner  string
	events []core.Effect
	subErr error
}

func (h *dispatchingHandler) Name() string    { return "ping" }
func (h *dispatchingHandler) Kinds() []string { return []string{"ping.send"} }
func (h *dispatchingHandler) Apply(ctx context.Context, eff core.Effect) error {
	h.events = append(h.events, eff)
	d := core.EffectDispatcherFrom(ctx)
	if d == nil {
		return errors.New("missing EffectDispatcher in context")
	}
	h.owner = d.FactoryOwner()
	if !d.HasHandler("pong.send") {
		return errors.New("expected pong.send handler")
	}
	h.subErr = d.DispatchEffect(ctx, core.Effect{
		Key:    eff.Key + ":pong",
		Kind:   "pong.send",
		Target: eff.Target,
		Args:   map[string]any{"reply": eff.Args["msg"]},
	})
	return h.subErr
}

type pongHandler struct {
	events []core.Effect
}

func (p *pongHandler) Name() string    { return "pong" }
func (p *pongHandler) Kinds() []string { return []string{"pong.send"} }
func (p *pongHandler) Apply(ctx context.Context, eff core.Effect) error {
	p.events = append(p.events, eff)
	if recurse, _ := eff.Args["reply"].(string); recurse == "loop" {
		return core.EffectDispatcherFrom(ctx).DispatchEffect(ctx, eff)
	}
	return nil
}

func TestDomainRulesAndEffectDispatcher(t *testing.T) {
	reg := testRegistry()
	h := &dispatchingHandler{}
	pong := &pongHandler{}
	reg.RegisterTracker("stub", func(string, core.ProviderConfig) (core.Tracker, error) {
		return &stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}, nil
	})
	reg.RegisterDomain(core.Domain{
		Name: "ping",
		Effects: []core.EffectSpec{
			{Kind: "ping.send", DefaultTarget: "task"},
			{Kind: "pong.send", DefaultTarget: "task"},
		},
		Rules: []core.RawRule{{
			ID:   "ping:send",
			On:   []string{"ping.requested"},
			When: `event.msg != ""`,
			Do:   []map[string]any{{"ping.send": map[string]any{"msg": "$event.msg"}}},
		}},
		Extension: func(*core.CompiledWorkflow, *core.Registry) (core.Extension, error) {
			return core.Extension{Effects: h, Value: h}, nil
		},
	})
	cw, err := core.Compile(core.Definition{
		Factory: core.FactoryConfig{
			Name:         "f",
			Owner:        "alice",
			Trackers:     map[string]core.ProviderConfig{"t": {Adapter: "stub"}},
			Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}},
		},
		Workflow: core.WorkflowConfig{Stages: core.StagesConfig{Final: []string{"done"}}},
	}, reg)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{
		Handlers: []core.EffectHandler{pong},
		Now:      testNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	ev := core.Event{
		Key:         "ping-1",
		Kind:        "ping.requested",
		Environment: "main",
		Task:        core.TaskRef{Tracker: "t", ID: "T-1"},
		Data:        map[string]any{"msg": "hello"},
	}
	pr, err := eng.ProcessEvent(context.Background(), ev, nil, core.ProcessOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if pr.Tick == nil || len(h.events) != 1 || len(pong.events) != 1 || pong.events[0].Args["reply"] != "hello" || h.owner != "alice" {
		t.Fatalf("ping=%+v pong=%+v owner=%q", h.events, pong.events, h.owner)
	}

	// Sub-effect recursion is bounded.
	_, err = eng.ProcessEvent(context.Background(), core.Event{
		Key:         "ping-loop",
		Kind:        "ping.requested",
		Environment: "main",
		Task:        core.TaskRef{Tracker: "t", ID: "T-1"},
		Data:        map[string]any{"msg": "loop"},
	}, nil, core.ProcessOpts{})
	if err == nil || !strings.Contains(err.Error(), "recursion depth") {
		t.Fatalf("expected recursion depth error, got %v", err)
	}
}
