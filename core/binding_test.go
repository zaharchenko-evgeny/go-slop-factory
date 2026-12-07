package core_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

type stubVCS struct{ name string }

func (v stubVCS) Name() string { return v.name }
func (stubVCS) ReadPR(context.Context, core.RepoSpec, string) (*core.PRFacts, error) {
	return nil, nil
}
func (stubVCS) PushBranch(context.Context, string, string) (string, error) { return "", nil }
func (stubVCS) Apply(context.Context, core.Effect) error                   { return nil }

func scopedEngine(t *testing.T, task core.TaskFacts) *core.Engine {
	t.Helper()
	def := sampleDefinition(t)
	def.Factory.Environments = map[string]core.EnvironmentSpec{
		"a-intake":     {Tracker: "lme"}, // unscoped fallback that sorts first
		"harbor-infra": {Tracker: "lme", Scope: map[string]string{"Subsystem": "Harbor"}},
	}
	cw, err := core.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	return &core.Engine{
		Workflow: cw,
		Trackers: map[string]core.Tracker{"lme": &stubTracker{name: "lme", task: task}},
		VCS:      map[string]core.VCS{"zz": stubVCS{"zz"}, "aa": stubVCS{"aa"}, "mm": stubVCS{"mm"}},
		Now:      time.Now,
	}
}

func TestResolveEnvironmentPrefersScopedMatch(t *testing.T) {
	ctx := context.Background()
	harbor := scopedEngine(t, core.TaskFacts{ID: "LME-1", Fields: map[string]string{"Subsystem": "Harbor"}})
	env, spec, tracker, err := harbor.ResolveEnvironment(ctx, "", "", "LME-1")
	if err != nil || env != "harbor-infra" || tracker != "lme" || spec.Scope["Subsystem"] != "Harbor" {
		t.Fatalf("scoped task: env=%q tracker=%q err=%v", env, tracker, err)
	}

	other := scopedEngine(t, core.TaskFacts{ID: "LME-2", Fields: map[string]string{"Subsystem": "Other"}})
	if env, _, _, err = other.ResolveEnvironment(ctx, "", "lme", "LME-2"); err != nil || env != "a-intake" {
		t.Fatalf("unmatched task: env=%q err=%v, want the unscoped fallback", env, err)
	}

	// An explicit environment always wins and fills the tracker.
	if env, _, tracker, err = other.ResolveEnvironment(ctx, "harbor-infra", "", "LME-2"); err != nil || env != "harbor-infra" || tracker != "lme" {
		t.Fatalf("explicit env: env=%q tracker=%q err=%v", env, tracker, err)
	}
	if _, _, _, err = other.ResolveEnvironment(ctx, "nope", "", ""); err == nil {
		t.Fatal("unknown environment must fail")
	}

	// No task: first sorted environment on the tracker.
	if env, _, _, err = harbor.ResolveEnvironment(ctx, "", "lme", ""); err != nil || env != "a-intake" {
		t.Fatalf("no task: env=%q err=%v", env, err)
	}
	if _, _, _, err = harbor.ResolveEnvironment(ctx, "", "other-tracker", "LME-1"); err == nil {
		t.Fatal("a tracker without environments must fail")
	}
}

func TestResolveVCSIsDeterministic(t *testing.T) {
	eng := scopedEngine(t, core.TaskFacts{})
	for i := 0; i < 50; i++ {
		if name, _, ok := eng.ResolveVCS("a-intake"); !ok || name != "aa" {
			t.Fatalf("ResolveVCS = %q, %v; want the first sorted vcs", name, ok)
		}
	}
	spec := eng.Workflow.Definition.Factory.Environments["harbor-infra"]
	spec.VCS = "mm"
	eng.Workflow.Definition.Factory.Environments["harbor-infra"] = spec
	if name, _, ok := eng.ResolveVCS("harbor-infra"); !ok || name != "mm" {
		t.Fatalf("ResolveVCS = %q, %v; want the environment's vcs", name, ok)
	}
}

func TestBranchForUsesDefaultsPattern(t *testing.T) {
	eng := scopedEngine(t, core.TaskFacts{})
	if got := eng.BranchFor(core.TaskFacts{ID: "LME-7", Title: "Fix it"}); got != "ez/factory/lme-7-fix-it" {
		t.Fatalf("BranchFor = %q", got)
	}
}

type countingHandler struct {
	name string
	mu   sync.Mutex
	n    int
}

func (h *countingHandler) Name() string    { return h.name }
func (h *countingHandler) Kinds() []string { return []string{core.EffectLogPut} }
func (h *countingHandler) Apply(context.Context, core.Effect) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.n++
	return nil
}

func TestLogsJSONLAndAirBothReceiveLogPut(t *testing.T) {
	def := sampleDefinition(t)
	if err := yaml.Unmarshal([]byte("logs: [jsonl, {name: air, path: /tmp/x.log}]"), &def.Factory); err != nil {
		t.Fatal(err)
	}
	reg := core.NewRegistry()
	reg.RegisterTracker("fake-tracker", func(name string, _ core.TrackerConfig) (core.Tracker, error) {
		return &stubTracker{name: name}, nil
	})
	reg.RegisterVCS("fake-vcs", func(name string, _ core.VCSConfig) (core.VCS, error) { return stubVCS{name}, nil })
	handlers := map[string]*countingHandler{"jsonl": {name: "jsonl"}, "air": {name: "air"}}
	var gotCfg map[string]any
	for name, h := range handlers {
		reg.RegisterEffectHandler(name, func(_ string, cfg map[string]any) (core.EffectHandler, error) {
			if name == "air" {
				gotCfg = cfg
			}
			return h, nil
		})
	}
	cw, err := core.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cw, reg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	if gotCfg["path"] != "/tmp/x.log" {
		t.Fatalf("mapping-form config not passed: %v", gotCfg)
	}
	eff := core.Effect{Key: "k", Kind: core.EffectLogPut}
	if _, err := eng.ApplyEffects(context.Background(), "jbeval", core.Facts{}, []core.Effect{eff}); err != nil {
		t.Fatal(err)
	}
	for name, h := range handlers {
		if h.n != 1 {
			t.Errorf("handler %s applied %d times, want 1", name, h.n)
		}
	}
}

func TestLogSpecYAMLForms(t *testing.T) {
	var fc core.FactoryConfig
	if err := yaml.Unmarshal([]byte("logs: [air, {name: jsonl, path: /tmp/run.jsonl}]"), &fc); err != nil {
		t.Fatal(err)
	}
	if len(fc.Logs) != 2 || fc.Logs[0].Name != "air" || fc.Logs[1].Name != "jsonl" || fc.Logs[1].Config["path"] != "/tmp/run.jsonl" {
		t.Fatalf("Logs = %+v", fc.Logs)
	}
	if err := yaml.Unmarshal([]byte("logs: [{path: x}]"), &fc); err == nil {
		t.Fatal("a mapping without a name must fail")
	}
}

func TestOutcomeReportToRunFacts(t *testing.T) {
	rf := core.OutcomeReport{Node: "n", Outcome: "done", FailingCheck: "lint", SizeEstimate: 3, Reviewers: []string{"a"}}.ToRunFacts()
	if rf.Node != "n" || rf.Outcome != "done" || rf.FailingCheck != "lint" || rf.SizeEstimate != 3 || len(rf.Reviewers) != 1 {
		t.Fatalf("RunFacts = %+v", rf)
	}
}
