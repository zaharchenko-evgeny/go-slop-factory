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
	if len(def.Factory.Environments) != 1 {
		t.Errorf("want 1 single-repo environment, got %d", len(def.Factory.Environments))
	}
	for _, s := range []string{
		"done", "not-actionable", "draft", "ready", "needs-answers", "blocked",
		"pr-checks", "needs-review", "triage", "investigating", "in-dev",
		"local-review", "local-fix", "pr-publish", "automerge",
	} {
		if _, ok := cw.Stages[s]; !ok {
			t.Errorf("stage %q missing", s)
		}
	}
	for _, n := range []string{
		"intake", "investigate", "implement", "review", "fix", "update", "publish", "automerge",
	} {
		if _, ok := def.Workflow.Nodes[n]; !ok {
			t.Errorf("node %q missing", n)
		}
	}
}

func TestValidateAgainstRegistry(t *testing.T) {
	_, cw := load(t)
	for _, surface := range []string{"local", "local-sbx", "air"} {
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
		if out, err := runtimekit.LoadRolePrompt(def, name); err != nil || out == "" {
			t.Errorf("load role %q: %q, %v", name, out, err)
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

func startedNode(effs []core.Effect) string {
	for _, e := range effs {
		if e.Kind == core.EffectRunStart {
			return asString(e.Args["node"])
		}
	}
	return ""
}

func TestDecideTriageStartsIntake(t *testing.T) {
	effs := decide(t, core.EventStageChanged, "engine", core.Facts{Task: taskFacts("triage")}, nil)
	if got := startedNode(effs); got != "intake" {
		t.Fatalf("want run.start intake, got %q (%+v)", got, effs)
	}
}

func TestDecideDevReviewPublishPipeline(t *testing.T) {
	cases := []struct {
		stage string
		node  string
	}{
		{"investigating", "investigate"},
		{"in-dev", "implement"},
		{"local-review", "review"},
		{"pr-publish", "publish"},
		{"automerge", "automerge"},
	}
	for _, tc := range cases {
		effs := decide(t, core.EventStageChanged, "engine", core.Facts{Task: taskFacts(tc.stage)}, nil)
		if got := startedNode(effs); got != tc.node {
			t.Errorf("stage %s: started %q, want %q", tc.stage, got, tc.node)
		}
	}
}

func TestDecidePRChecksRoutesToAutomergeOrFix(t *testing.T) {
	green := withPR(taskFacts("pr-checks", "risk:low"), vcs.PRFacts{Head: "abc", CI: "green"})
	effs := decide(t, vcs.EventCIUpdated, "engine", green, nil)
	if !kinds(effs)["stage.set=automerge"] {
		t.Fatalf("green CI: want stage.set=automerge, got %+v", effs)
	}

	red := withPR(taskFacts("pr-checks", "risk:low"), vcs.PRFacts{Head: "abc", CI: "red"})
	effs = decide(t, vcs.EventCIUpdated, "engine", red, nil)
	if !kinds(effs)["stage.set=local-fix"] || kinds(effs)["stage.set=automerge"] {
		t.Fatalf("red CI: want stage.set=local-fix, got %+v", effs)
	}

	threads := withPR(taskFacts("pr-checks", "risk:low"), vcs.PRFacts{Head: "abc", CI: "green", UnresolvedThreads: 1})
	effs = decide(t, vcs.EventPRReviewed, "engine", threads, nil)
	if !kinds(effs)["stage.set=local-fix"] || kinds(effs)["stage.set=automerge"] {
		t.Fatalf("unresolved threads: want stage.set=local-fix, got %+v", effs)
	}
}

func TestDecideAutomergeGuardrails(t *testing.T) {
	data := map[string]any{"node": "automerge", "outcome": "merge", "summary": "low risk, merging"}

	// Low risk + green CI + clean PR -> merges at head and moves to done.
	low := withPR(taskFacts("automerge", "risk:low"), vcs.PRFacts{Head: "abc", CI: "green"})
	effs := decide(t, core.EventRunFinished, "engine", low, data)
	var merged bool
	for _, e := range effs {
		if e.Kind == vcs.EffectMerge {
			merged = true
			if e.Expect["head"] != "abc" {
				t.Errorf("merge expect head = %v", e.Expect["head"])
			}
		}
	}
	if !merged || !kinds(effs)["stage.set=done"] {
		t.Fatalf("risk:low green CI: want merge + done, got %+v", effs)
	}

	// High risk -> engine guardrail redirects merge to needs-review.
	high := withPR(taskFacts("automerge", "risk:high"), vcs.PRFacts{Head: "abc", CI: "green"})
	effs = decide(t, core.EventRunFinished, "engine", high, data)
	for _, e := range effs {
		if e.Kind == vcs.EffectMerge {
			t.Fatalf("merged risk:high PR")
		}
	}
	if !kinds(effs)["stage.set=needs-review"] {
		t.Fatalf("risk:high: want stage.set=needs-review, got %+v", effs)
	}

	// Red CI -> engine guardrail redirects merge to needs-review.
	red := withPR(taskFacts("automerge", "risk:low"), vcs.PRFacts{Head: "abc", CI: "red"})
	effs = decide(t, core.EventRunFinished, "engine", red, data)
	for _, e := range effs {
		if e.Kind == vcs.EffectMerge {
			t.Fatalf("merged on red CI")
		}
	}
	if !kinds(effs)["stage.set=needs-review"] {
		t.Fatalf("red CI: want stage.set=needs-review, got %+v", effs)
	}
}

func TestDecideNeedsReviewFlow(t *testing.T) {
	// Entering needs-review notifies the owner once.
	entered := withPR(taskFacts("needs-review", "risk:high"), vcs.PRFacts{Head: "abc", CI: "green"})
	effs := decide(t, core.EventStageChanged, "engine", entered, nil)
	var notified bool
	for _, e := range effs {
		if e.Kind == "notify" {
			notified = true
		}
	}
	if !notified || !kinds(effs)["label.set=factory:notified"] {
		t.Fatalf("needs-review: want desktop notify + factory:notified, got %+v", effs)
	}

	// Owner approval at head + green CI merges the PR; the approval of anyone else does not.
	approvedBy := func(login string) core.Facts {
		return withPR(taskFacts("needs-review", "risk:high", "factory:notified"), vcs.PRFacts{
			Head: "abc", CI: "green", HumanApprovedAtHead: true, Reviews: []vcs.Review{{Author: login, Verdict: "approve", Head: "abc"}},
		})
	}
	if effs = decide(t, vcs.EventPRReviewed, "engine", approvedBy("someone"), nil); kinds(effs)["stage.set=done"] {
		t.Fatalf("approved outside the group: got %+v", effs)
	}
	effs = decide(t, vcs.EventPRReviewed, "engine", approvedBy("zaharchenko-evgeny"), nil)
	var merged bool
	for _, e := range effs {
		if e.Kind == vcs.EffectMerge && e.Expect["head"] == "abc" {
			merged = true
		}
	}
	if !merged || !kinds(effs)["stage.set=done"] {
		t.Fatalf("human approved: want merge + done, got %+v", effs)
	}

	// Owner requesting changes routes back to local-fix and clears factory:notified.
	changes := withPR(taskFacts("needs-review", "risk:high", "factory:notified"), vcs.PRFacts{
		Head: "abc", CI: "green", HumanChangesRequestedAtHead: true,
	})
	effs = decide(t, vcs.EventPRReviewed, "engine", changes, nil)
	if !kinds(effs)["stage.set=local-fix"] || !kinds(effs)["label.unset=factory:notified"] {
		t.Fatalf("human changes requested: want local-fix + unset notified, got %+v", effs)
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
