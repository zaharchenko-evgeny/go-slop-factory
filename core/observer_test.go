package core_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

type recordingObserver struct {
	name   string
	mu     sync.Mutex
	ticks  []core.TickObservation
	effs   []core.EffectObservation
	stages []core.StageTransitionObservation
	runs   []core.RunEndObservation
	evals  []core.EvalObservation
	env    map[string]string
	closed bool
}

func (o *recordingObserver) Name() string { return o.name }
func (o *recordingObserver) StartTick(ctx context.Context, _ core.TickObservation) (context.Context, func(core.TickObservation)) {
	return ctx, func(obs core.TickObservation) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.ticks = append(o.ticks, obs)
	}
}
func (o *recordingObserver) ObserveEffect(_ context.Context, obs core.EffectObservation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.effs = append(o.effs, obs)
}
func (o *recordingObserver) ObserveStageTransition(_ context.Context, obs core.StageTransitionObservation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stages = append(o.stages, obs)
}
func (o *recordingObserver) StartRun(ctx context.Context, _ core.RunStartObservation) (context.Context, map[string]string, func(core.RunEndObservation)) {
	return ctx, o.env, func(end core.RunEndObservation) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.runs = append(o.runs, end)
	}
}
func (o *recordingObserver) ObserveEval(_ context.Context, obs core.EvalObservation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.evals = append(o.evals, obs)
}
func (o *recordingObserver) Close(context.Context) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed = true
	return nil
}

type obsStubTracker struct {
	task    core.TaskFacts
	applied []core.Effect
}

func (s *obsStubTracker) Name() string { return "lme" }
func (s *obsStubTracker) ReadTask(context.Context, core.TaskRef) (core.TaskFacts, error) {
	return s.task, nil
}
func (s *obsStubTracker) ListActive(context.Context, map[string]string) ([]core.TaskRef, error) {
	return nil, nil
}
func (s *obsStubTracker) EnsureStages(context.Context, []string) error { return nil }
func (s *obsStubTracker) Apply(_ context.Context, eff core.Effect) error {
	s.applied = append(s.applied, eff)
	return nil
}
func (s *obsStubTracker) Poll(context.Context, map[string]string, time.Time) ([]core.Event, error) {
	return nil, nil
}

type obsStubVCS struct{ pr *core.PRFacts }

func (s *obsStubVCS) Name() string { return "gh" }
func (s *obsStubVCS) ReadPR(context.Context, core.RepoSpec, string) (*core.PRFacts, error) {
	return s.pr, nil
}
func (s *obsStubVCS) PushBranch(context.Context, string, string) (string, error) { return "sha", nil }
func (s *obsStubVCS) Apply(context.Context, core.Effect) error                   { return nil }

func TestObserverReceivesTickEffectsAndStageTransition(t *testing.T) {
	def := sampleDefinition(t)
	enabledFalse := false
	def.Factory.Observers = []core.ObserverSpec{
		{Name: "rec", Adapter: "rec"},
		{Name: "off", Adapter: "rec", Enabled: &enabledFalse},
	}
	cw, err := core.Compile(def)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	var created []*recordingObserver
	reg := core.NewRegistry()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	tr := &obsStubTracker{task: core.TaskFacts{
		ID: "42", Tracker: "lme", Stage: "in-dev", StageSince: now.Add(-15 * time.Minute),
	}}
	reg.RegisterTracker("fake-tracker", func(string, core.TrackerConfig) (core.Tracker, error) { return tr, nil })
	reg.RegisterVCS("fake-vcs", func(string, core.VCSConfig) (core.VCS, error) { return &obsStubVCS{}, nil })
	reg.RegisterObserver("rec", func(name string, _ map[string]any) (core.Observer, error) {
		o := &recordingObserver{name: name}
		created = append(created, o)
		return o, nil
	})

	eng, err := core.NewEngine(cw, reg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	// NewEngine must not initialize observers automatically.
	if len(created) != 0 {
		t.Fatalf("NewEngine should default to NopObserver, initialized %d", len(created))
	}
	opened, err := core.OpenObserver(def, reg)
	if err != nil {
		t.Fatalf("OpenObserver: %v", err)
	}
	eng.Observer = opened
	eng.Now = func() time.Time { return now }

	if len(created) != 1 || created[0].name != "rec" {
		t.Fatalf("want only enabled observer initialized, got %d", len(created))
	}
	obs := created[0]

	ev := core.Event{
		Key: "fin-1", Kind: core.EventRunFinished, Environment: "jbeval",
		Task: core.TaskRef{Tracker: "lme", ID: "42"},
		Data: map[string]any{"node": "implement", "outcome": "done"},
		At:   now,
	}
	res, err := eng.Tick(context.Background(), ev, &core.RunFacts{Node: "implement", Outcome: "done"}, false)
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if res.Applied != 2 {
		t.Fatalf("Applied = %d, want 2", res.Applied)
	}
	if len(obs.ticks) != 1 || obs.ticks[0].Applied != 2 || obs.ticks[0].Stage != "in-dev" {
		t.Fatalf("unexpected tick obs: %+v", obs.ticks)
	}
	if len(obs.effs) != 2 || obs.effs[0].Status != "applied" || obs.effs[1].Status != "applied" {
		t.Fatalf("unexpected effect obs: %+v", obs.effs)
	}
	if len(obs.stages) != 1 || obs.stages[0].FromStage != "in-dev" || obs.stages[0].ToStage != "in-review" || obs.stages[0].StageAge != 15*time.Minute {
		t.Fatalf("unexpected stage transition obs: %+v", obs.stages)
	}
	if err := opened.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !obs.closed {
		t.Fatalf("expected observer Close to be called")
	}
}

func TestObserverConfigYAMLAndRegistryValidation(t *testing.T) {
	dir := t.TempDir()
	factoryYAML := `
name: obs-test
observers:
  - otel
  - name: local-jsonl
    adapter: jsonl
    enabled: false
    path: /tmp/t.jsonl
evaluators:
  harbor:
    adapter: harbor
    enabled: false
    suite: evals/smoke
`
	workflowYAML := `
stages:
  final: [done]
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	def, err := core.LoadDefinition(dir)
	if err != nil {
		t.Fatalf("LoadDefinition: %v", err)
	}
	if len(def.Factory.Observers) != 2 {
		t.Fatalf("want 2 observers, got %+v", def.Factory.Observers)
	}
	if !def.Factory.Observers[0].IsEnabled() || def.Factory.Observers[0].EffectiveAdapter() != "otel" {
		t.Fatalf("bad first observer: %+v", def.Factory.Observers[0])
	}
	if def.Factory.Observers[1].IsEnabled() || def.Factory.Observers[1].EffectiveAdapter() != "jsonl" {
		t.Fatalf("bad second observer: %+v", def.Factory.Observers[1])
	}
	if def.Factory.Evaluators["harbor"].Enabled {
		t.Fatalf("expected harbor disabled by default")
	}

	cw, err := core.Compile(def)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	reg := core.NewRegistry()
	reg.RegisterTracker("sqlite", func(string, core.TrackerConfig) (core.Tracker, error) { return &obsStubTracker{}, nil })
	errs := core.ValidateAgainstRegistry(cw, reg, "")
	if len(errs) != 3 {
		t.Fatalf("want 3 unknown-adapter errors (otel, jsonl, harbor), got %v", errs)
	}
	reg.RegisterObserver("otel", func(string, map[string]any) (core.Observer, error) { return core.NopObserver{}, nil })
	reg.RegisterObserver("jsonl", func(string, map[string]any) (core.Observer, error) { return core.NopObserver{}, nil })
	reg.RegisterEvaluator("harbor", func(string, core.EvalConfig) (core.Evaluator, error) { return nil, nil })
	if errs := core.ValidateAgainstRegistry(cw, reg, ""); len(errs) != 0 {
		t.Fatalf("unexpected validation errors: %v", errs)
	}
}

func TestMultiObserverMergesEnvAndClosesAll(t *testing.T) {
	a := &recordingObserver{name: "a", env: map[string]string{"TRACEPARENT": "00-1-2-01"}}
	b := &recordingObserver{name: "b", env: map[string]string{"EXTRA": "yes"}}
	m := core.NewMultiObserver(a, b)
	_, env, end := m.StartRun(context.Background(), core.RunStartObservation{RunID: "r1", Node: "dev"})
	if env["TRACEPARENT"] != "00-1-2-01" || env["EXTRA"] != "yes" {
		t.Fatalf("env = %v", env)
	}
	end(core.RunEndObservation{RunID: "r1", Node: "dev", State: core.RunStateSucceeded})
	if len(a.runs) != 1 || len(b.runs) != 1 {
		t.Fatalf("expected both observers to receive run end")
	}
	if err := m.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !a.closed || !b.closed {
		t.Fatalf("expected both observers closed")
	}
}

func TestBeginRunAndFinishIsIdempotent(t *testing.T) {
	obs := &recordingObserver{name: "rec", env: map[string]string{"TRACEPARENT": "00-1-2-01"}}
	t0 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	sess, err := core.BeginRun(context.Background(), nil, obs, core.RunMeta{
		RunID: "r-1", Factory: "f", Environment: "e", Task: core.TaskRef{Tracker: "gh", ID: "9"},
		Stage: "in-dev", Node: "implement", Agent: "dev", Model: "sonnet", Harness: "claude",
		Executor: "worktree", StartedAt: t0,
	})
	if err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	if sess.Env["TRACEPARENT"] != "00-1-2-01" {
		t.Fatalf("sess.Env = %v", sess.Env)
	}
	if err := sess.Finish(context.Background(), core.RunResult{
		State: core.RunStateSucceeded, Outcome: "done", ExitCode: 0, Note: "ok", At: t0.Add(30 * time.Second),
	}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	// Second Finish must be a no-op.
	if err := sess.Finish(context.Background(), core.RunResult{State: core.RunStateFailed}); err != nil {
		t.Fatalf("second Finish: %v", err)
	}
	if len(obs.runs) != 1 || obs.runs[0].Duration != 30*time.Second || obs.runs[0].Model != "sonnet" || obs.runs[0].State != core.RunStateSucceeded {
		t.Fatalf("unexpected run end: %+v", obs.runs)
	}
}
