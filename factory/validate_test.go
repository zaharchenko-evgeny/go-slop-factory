package selfdeliver_test

import (
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/runtime"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
)

func load(t *testing.T) (core.Definition, *core.CompiledWorkflow) {
	t.Helper()
	def, err := core.LoadDefinition(".")
	if err != nil {
		t.Fatalf("LoadDefinition: %v", err)
	}
	cw, err := core.Compile(def)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return def, cw
}

func TestCompiles(t *testing.T) {
	def, cw := load(t)
	if def.Factory.Name != "go-slop-factory" {
		t.Errorf("name = %q", def.Factory.Name)
	}
	for _, s := range []string{"done", "not-actionable", "draft", "blocked", "needs-answers", "ready",
		"triage", "in-dev", "in-review", "changes-requested", "approved"} {
		if _, ok := cw.Stages[s]; !ok {
			t.Errorf("stage %q missing", s)
		}
	}
	for _, n := range []string{"intake", "implement-small", "implement-medium", "implement-large", "review-low",
		"review-high", "fix", "update", "automerge", "notify", "retro", "knowledge-review"} {
		if _, ok := def.Workflow.Nodes[n]; !ok {
			t.Errorf("node %q missing", n)
		}
	}
}

func TestValidateAgainstRegistry(t *testing.T) {
	_, cw := load(t)
	for _, surface := range []string{"local", "air"} {
		t.Run(surface, func(t *testing.T) {
			reg := core.NewRegistry()
			if err := plugins.RegisterAll(reg); err != nil {
				t.Fatalf("RegisterAll: %v", err)
			}
			for _, err := range core.ValidateAgainstRegistry(cw, reg, surface) {
				t.Errorf("%v", err)
			}
		})
	}
}

func TestRuntimeChecks(t *testing.T) {
	def, _ := load(t)
	for name := range def.Factory.Roles {
		if out, err := runtime.RenderRolePrompt(def, name, map[string]any{}); err != nil || out == "" {
			t.Errorf("render role %q: %q, %v", name, out, err)
		}
	}
	for _, err := range runtime.VerifySkillChecksums(def) {
		t.Errorf("skill checksum: %v", err)
	}
	for name, sk := range def.Factory.Skills {
		if sk.SHA256 == "" {
			t.Errorf("skill %q is not pinned", name)
		}
	}
	for _, err := range runtime.CheckPromptBudgets(def) {
		t.Errorf("prompt budget: %v", err)
	}
}

func decide(t *testing.T, kind, env string, facts core.Facts, data map[string]any) []core.Effect {
	t.Helper()
	_, cw := load(t)
	facts.Task.Tracker, facts.Task.ID = "issues", "1"
	ev := core.Event{
		Key: "e-" + kind, Kind: kind, Environment: env,
		Task: core.TaskRef{Tracker: "issues", ID: "1"}, Data: data,
		At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	effs, _ := core.Decide(cw, facts, ev)
	return effs
}

func kinds(effs []core.Effect) map[string]bool {
	m := map[string]bool{}
	for _, e := range effs {
		m[e.Kind+"="+asString(e.Args["value"])] = true
	}
	return m
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func TestDecideTriageStartsIntake(t *testing.T) {
	effs := decide(t, core.EventStageChanged, "intake", core.Facts{Task: core.TaskFacts{Stage: "triage"}}, nil)
	if len(effs) != 1 || effs[0].Kind != core.EffectRunStart || effs[0].Args["node"] != "intake" {
		t.Fatalf("want run.start intake, got %+v", effs)
	}
}

func TestDecideInDevPicksDeveloperBySize(t *testing.T) {
	for label, node := range map[string]string{"complexity:small": "implement-small", "complexity:large": "implement-large", "complexity:medium": "implement-medium"} {
		facts := core.Facts{Task: core.TaskFacts{Stage: "in-dev", Labels: []string{label}}}
		effs := decide(t, core.EventStageChanged, "engine", facts, nil)
		var got string
		for _, e := range effs {
			if e.Kind == core.EffectRunStart {
				got = asString(e.Args["node"])
			}
		}
		if got != node {
			t.Errorf("%s: started %q, want %q (%+v)", label, got, node, effs)
		}
	}
}

func TestDecideInReviewPicksReviewerByRisk(t *testing.T) {
	for label, node := range map[string]string{"risk:low": "review-low", "risk:high": "review-high"} {
		facts := core.Facts{
			Task: core.TaskFacts{Stage: "in-review", Labels: []string{label}},
			PR:   &core.PRFacts{Head: "abc", CI: "green"},
		}
		effs := decide(t, core.EventStageChanged, "engine", facts, nil)
		var got string
		for _, e := range effs {
			if e.Kind == core.EffectRunStart {
				got = asString(e.Args["node"])
			}
		}
		if got != node {
			t.Errorf("%s: started %q, want %q", label, got, node)
		}
	}
}

func TestDecideReviewApproveNeedsGreenCI(t *testing.T) {
	facts := core.Facts{
		Task: core.TaskFacts{Stage: "in-review", Labels: []string{"risk:low"}},
		PR:   &core.PRFacts{Head: "abc", CI: "green"},
	}
	data := map[string]any{"node": "review-low", "outcome": "approve"}
	effs := decide(t, core.EventRunFinished, "engine", facts, data)
	if !kinds(effs)["stage.set=approved"] {
		t.Fatalf("green CI: want stage approved, got %+v", effs)
	}
	facts.PR.CI = "red"
	effs = decide(t, core.EventRunFinished, "engine", facts, data)
	if !kinds(effs)["stage.set=changes-requested"] || kinds(effs)["stage.set=approved"] {
		t.Fatalf("red CI: want changes-requested, got %+v", effs)
	}
}

func TestDecideApprovedMergeReady(t *testing.T) {
	facts := core.Facts{
		Task: core.TaskFacts{Stage: "approved", Labels: []string{"risk:low", "factory:merge"}},
		PR:   &core.PRFacts{Head: "abc", CI: "green", ApprovedAtHead: true},
	}
	effs := decide(t, core.EventCIUpdated, "engine", facts, nil)
	var merged bool
	for _, e := range effs {
		if e.Kind == core.EffectMerge {
			merged = true
			if e.Expect["head"] != "abc" {
				t.Errorf("merge expect head = %v", e.Expect["head"])
			}
		}
	}
	if !merged {
		t.Fatalf("want merge effect, got %+v", effs)
	}
	facts.PR.ApprovedAtHead = false
	for _, e := range decide(t, core.EventCIUpdated, "engine", facts, nil) {
		if e.Kind == core.EffectMerge {
			t.Fatalf("merged without approval at head")
		}
	}
}

func TestDecideApprovedCIFailed(t *testing.T) {
	facts := core.Facts{
		Task: core.TaskFacts{Stage: "approved", Labels: []string{"risk:low", "factory:merge"}},
		PR:   &core.PRFacts{Head: "abc", CI: "red", ApprovedAtHead: true},
	}
	effs := decide(t, core.EventCIUpdated, "engine", facts, nil)
	if !kinds(effs)["stage.set=changes-requested"] {
		t.Fatalf("want changes-requested, got %+v", effs)
	}
	for _, e := range effs {
		if e.Kind == core.EffectMerge {
			t.Fatalf("merged on red CI")
		}
	}
}

func TestObservabilityAndEvalDefaults(t *testing.T) {
	def, _ := load(t)
	var otelFound, otelEnabled bool
	for _, obs := range def.Factory.Observers {
		if obs.EffectiveAdapter() == "otel" {
			otelFound = true
			otelEnabled = obs.IsEnabled()
		}
	}
	if !otelFound || !otelEnabled {
		t.Fatalf("expected otel observer configured and enabled by default, got %+v", def.Factory.Observers)
	}
	harborCfg, ok := def.Factory.Evaluators["harbor"]
	if !ok {
		t.Fatalf("expected harbor evaluator configured in factory.yaml")
	}
	if harborCfg.Enabled {
		t.Fatalf("expected harbor evaluator disabled by default")
	}
}
