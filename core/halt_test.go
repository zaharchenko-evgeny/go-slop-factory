package core_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

type spyHandler struct {
	name    string
	kinds   []string
	applied []core.Effect
}

func (s *spyHandler) Name() string    { return s.name }
func (s *spyHandler) Kinds() []string { return s.kinds }
func (s *spyHandler) Apply(_ context.Context, eff core.Effect) error {
	s.applied = append(s.applied, eff)
	return nil
}

func TestEngineKillSwitchBlocksOutboundEffectsAndAllowsLogPut(t *testing.T) {
	def := core.Definition{
		Factory: core.FactoryConfig{
			Name: "halt-test",
			Trackers: map[string]core.ProviderConfig{
				"lme": {Adapter: "mem"},
			},
			Environments: map[string]core.EnvironmentSpec{
				"main": {Tracker: "lme"},
			},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final:   []string{"done"},
				Waiting: map[string]core.WaitingStageSpec{"ready": {Wait: "true"}},
			},
			Rules: []core.RawRule{{
				ID:   "emit-log-and-stage",
				On:   []string{core.EventScheduleTick},
				When: `task.stage == "ready"`,
				Do: []map[string]any{
					{"log.put": map[string]any{"msg": "audit"}},
					{"stage.set": "done"},
				},
			}},
		},
	}
	reg := testRegistry()
	tr := &obsStubTracker{
		task: core.TaskFacts{ID: "1", Tracker: "lme", Stage: "ready"},
	}
	logSpy := &spyHandler{name: "log-spy", kinds: []string{effLogPut}}
	obs := &recordingObserver{name: "rec"}
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

	reg.RegisterTracker("mem", func(string, core.ProviderConfig) (core.Tracker, error) { return tr, nil })
	def.Factory.Logs = []core.LogSpec{{Name: "log-spy"}}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	reg.RegisterEffectHandler("log-spy", func(string, map[string]any) (core.EffectHandler, error) { return logSpy, nil })
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{
		Observer: obs,
		Now:      func() time.Time { return now },
		CheckHalt: func(context.Context) (core.HaltState, error) {
			return core.HaltState{Halted: true, Reason: "incident #99", By: "ops"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	ev := core.Event{Key: "k1", Kind: core.EventScheduleTick, Environment: "main", Task: core.TaskRef{Tracker: "lme", ID: "1"}}

	// Dry run still decides and reports both effects while halted.
	dry, err := eng.Tick(context.Background(), ev, nil, core.ProcessOpts{DryRun: true})
	if err != nil {
		t.Fatalf("dry-run Tick should succeed when halted: %v", err)
	}
	if len(dry.Effects) != 2 {
		t.Fatalf("want 2 planned effects on dry run, got %d", len(dry.Effects))
	}

	// Live tick allows log.put (audit) and stops before stage.set with ErrHalted.
	res, err := eng.Tick(context.Background(), ev, nil, core.ProcessOpts{})
	if !errors.Is(err, core.ErrHalted) {
		t.Fatalf("want ErrHalted, got %v", err)
	}
	if len(logSpy.applied) != 1 {
		t.Fatalf("want log.put applied before halt, got %d", len(logSpy.applied))
	}
	if len(tr.applied) != 0 {
		t.Fatalf("want zero tracker mutations while halted, got %d", len(tr.applied))
	}
	if res.Applied != 1 {
		t.Fatalf("want Applied=1 (only log.put), got %d", res.Applied)
	}
	if len(obs.effs) != 2 || obs.effs[1].Status != "halted" {
		t.Fatalf("want second effect observed as halted, got %+v", obs.effs)
	}
}

func TestEngineKillSwitchFailsClosedOnCheckError(t *testing.T) {
	reg := testRegistry()
	tr := &obsStubTracker{}
	reg.RegisterTracker("mem", func(string, core.ProviderConfig) (core.Tracker, error) { return tr, nil })
	cw, err := core.Compile(core.Definition{
		Factory:  core.FactoryConfig{Name: "halt-err", Trackers: map[string]core.ProviderConfig{"lme": {Adapter: "mem"}}},
		Workflow: core.WorkflowConfig{Stages: core.StagesConfig{Final: []string{"done"}}},
	}, reg)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{
		Now: func() time.Time { return now },
		CheckHalt: func(context.Context) (core.HaltState, error) {
			return core.HaltState{}, errors.New("corrupt halt file")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	_, err = eng.ApplyEffects(context.Background(), "main", core.Facts{Task: core.TaskFacts{ID: "1", Tracker: "lme"}}, []core.Effect{
		{Key: "e1", Kind: core.EffectStageSet, Target: core.Ref{Kind: "task", Tracker: "lme", ID: "1"}, Args: map[string]any{"value": "done"}},
	}, nil)
	if !errors.Is(err, core.ErrHalted) {
		t.Fatalf("want fail-closed ErrHalted, got %v", err)
	}
	if len(tr.applied) != 0 {
		t.Fatalf("want zero mutations when CheckHalt errors, got %d", len(tr.applied))
	}
}
