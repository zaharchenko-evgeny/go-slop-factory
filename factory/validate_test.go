package selfdeliver_test

import (
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/evalkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func newRegistry(t *testing.T) *core.Registry {
	t.Helper()
	reg := core.NewRegistry()
	if err := plugins.RegisterAll(reg); err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	return reg
}

// taskFacts builds tracker facts the way a tracker plugin would: labels live in Data.
func taskFacts(stage string, labels ...string) core.TaskFacts {
	tf := core.TaskFacts{Stage: stage}
	trackerkit.SetTaskData(&tf, trackerkit.TaskInfo{Labels: labels})
	return tf
}

func withPR(tf core.TaskFacts, pr vcs.PRFacts) core.Facts {
	f := core.Facts{Task: tf}
	vcs.SetPRFacts(&f, &pr)
	return f
}

func load(t *testing.T) (core.Definition, *core.CompiledWorkflow) {
	t.Helper()
	reg := newRegistry(t)
	def, err := core.LoadDefinition(".")
	if err != nil {
		t.Fatalf("LoadDefinition: %v", err)
	}
	cw, err := core.Compile(def, reg)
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
			reg := newRegistry(t)
			for _, err := range core.ValidateAgainstRegistry(cw, reg, surface) {
				t.Errorf("%v", err)
			}
		})
	}
}

func TestRuntimeChecks(t *testing.T) {
	def, _ := load(t)
	for name := range runtimekit.Config(def).Roles {
		if out, err := runtimekit.RenderRolePrompt(def, name, map[string]any{}); err != nil || out == "" {
			t.Errorf("render role %q: %q, %v", name, out, err)
		}
	}
	for _, err := range runtimekit.VerifySkillChecksums(def) {
		t.Errorf("skill checksum: %v", err)
	}
	for name, sk := range runtimekit.Config(def).Skills {
		if sk.SHA256 == "" {
			t.Errorf("skill %q is not pinned", name)
		}
	}
	for _, err := range runtimekit.CheckPromptBudgets(def) {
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
	effs := decide(t, core.EventStageChanged, "intake", core.Facts{Task: taskFacts("triage")}, nil)
	if len(effs) != 1 || effs[0].Kind != core.EffectRunStart || effs[0].Args["node"] != "intake" {
		t.Fatalf("want run.start intake, got %+v", effs)
	}
}

func TestDecideInDevPicksDeveloperBySize(t *testing.T) {
	for label, node := range map[string]string{"complexity:small": "implement-small", "complexity:large": "implement-large", "complexity:medium": "implement-medium"} {
		facts := core.Facts{Task: taskFacts("in-dev", label)}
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
		facts := withPR(taskFacts("in-review", label), vcs.PRFacts{Head: "abc", CI: "green"})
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
	facts := withPR(taskFacts("in-review", "risk:low"), vcs.PRFacts{Head: "abc", CI: "green"})
	data := map[string]any{"node": "review-low", "outcome": "approve"}
	effs := decide(t, core.EventRunFinished, "engine", facts, data)
	if !kinds(effs)["stage.set=approved"] {
		t.Fatalf("green CI: want stage approved, got %+v", effs)
	}
	vcs.SetPRFacts(&facts, &vcs.PRFacts{Head: "abc", CI: "red"})
	effs = decide(t, core.EventRunFinished, "engine", facts, data)
	if !kinds(effs)["stage.set=changes-requested"] || kinds(effs)["stage.set=approved"] {
		t.Fatalf("red CI: want changes-requested, got %+v", effs)
	}
}

func TestDecideApprovedMergeReady(t *testing.T) {
	facts := withPR(taskFacts("approved", "risk:low", "factory:merge"), vcs.PRFacts{Head: "abc", CI: "green", ApprovedAtHead: true})
	effs := decide(t, vcs.EventCIUpdated, "engine", facts, nil)
	var merged bool
	for _, e := range effs {
		if e.Kind == vcs.EffectMerge {
			merged = true
			if e.Expect["head"] != "abc" {
				t.Errorf("merge expect head = %v", e.Expect["head"])
			}
		}
	}
	if !merged {
		t.Fatalf("want merge effect, got %+v", effs)
	}
	vcs.SetPRFacts(&facts, &vcs.PRFacts{Head: "abc", CI: "green"})
	for _, e := range decide(t, vcs.EventCIUpdated, "engine", facts, nil) {
		if e.Kind == vcs.EffectMerge {
			t.Fatalf("merged without approval at head")
		}
	}
}

func TestDecideApprovedCIFailed(t *testing.T) {
	facts := withPR(taskFacts("approved", "risk:low", "factory:merge"), vcs.PRFacts{Head: "abc", CI: "red", ApprovedAtHead: true})
	effs := decide(t, vcs.EventCIUpdated, "engine", facts, nil)
	if !kinds(effs)["stage.set=changes-requested"] {
		t.Fatalf("want changes-requested, got %+v", effs)
	}
	for _, e := range effs {
		if e.Kind == vcs.EffectMerge {
			t.Fatalf("merged on red CI")
		}
	}
}

func TestObservabilityAndEvalDefaults(t *testing.T) {
	def, _ := load(t)
	var otelFound, otelEnabled bool
	observers, err := observerkit.Observers(def.Factory)
	if err != nil {
		t.Fatal(err)
	}
	for _, obs := range observers {
		if obs.EffectiveAdapter() == "otel" {
			otelFound = true
			otelEnabled = obs.IsEnabled()
		}
	}
	if !otelFound || !otelEnabled {
		t.Fatalf("expected otel observer configured and enabled by default, got %+v", observers)
	}
	evaluators, err := evalkit.Evaluators(def)
	if err != nil {
		t.Fatal(err)
	}
	harborCfg, ok := evaluators["harbor"]
	if !ok {
		t.Fatalf("expected harbor evaluator configured in factory.yaml")
	}
	if harborCfg.Enabled {
		t.Fatalf("expected harbor evaluator disabled by default")
	}
}
