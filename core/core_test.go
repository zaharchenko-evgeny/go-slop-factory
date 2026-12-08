package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func sampleDefinition(t *testing.T) core.Definition {
	t.Helper()
	dir := t.TempDir()
	factoryYAML := `
name: test-factory
surface: local
trackers:
  lme:
    adapter: fake-tracker
    label_prefix: "factory:"
    state_rules:
      "Won't fix": stop
      "To be discussed": blocked
models:
  cheap: gpt-6-luna
  mid: claude-sonnet-5-5
defaults:
  model: cheap
  settings:
    branch_pattern: "ez/factory/{ticket}-{slug}"
skills:
  tdd: { path: skills/tdd }
mcps:
  youtrack:
    local: { command: npx, args: ["-y", "yt-mcp"] }
tools:
  lint: { uv: ["ruff==0.11.0"] }
roles:
  dev:
    skills: [tdd]
    mcps: [youtrack]
    tools: [lint]
agents:
  dev-cheap: { role: dev, model: cheap }
environments:
  jbeval:
    tracker: lme
    repos:
      - { name: jbeval, url: https://example.com/jbeval.git, write: true }
      - { name: docs, url: https://example.com/docs.git }
    tools: [lint]
`
	workflowYAML := `
stages:
  final: [done, not-actionable]
  waiting:
    blocked: { wait: 'task.stage != "blocked"' }
    needs-answers: { wait: 'task.last_human_comment_after_bot' }
  working:
    in-dev: { node: implement, timeout: 30m, evidence: 'pr != null && pr.head != ""', next_on_evidence: in-review }
    in-review: { node: review, timeout: 30m }

rules:
  - id: merge-ready
    on: [stage.changed, schedule.tick]
    when: 'task.stage == "approved" && "factory:merge" in labels && !pr.conflicting && !pr.behind && pr.approved_at_head && pr.ci == "green"'
    do:
      - label.unset: "factory:merge"
      - merge: { expect: { head: "$pr.head" } }

nodes:
  implement:
    agent: dev-cheap
    on: [stage.changed]
    when: 'task.stage == "in-dev" && !("risk:blocked" in labels)'
    output: create-pr
    outcomes:
      done:
        do:
          - stage.set: in-review
          - label.set: "tier:cheap"
  review:
    agent: dev-cheap
    on: [stage.changed]
    when: 'task.stage == "in-review"'
    output: read-only
    outcomes:
      approve:
        if: 'pr.ci in ["green", "pending", "none"]'
        else: changes
        do:
          - stage.set: approved
          - review.put: { verdict: approve, focus: behaviour, expect: { head: "$pr.head" } }
      changes:
        do:
          - review.put: { verdict: request_changes, focus: behaviour, expect: { head: "$pr.head" } }
          - stage.set: changes-requested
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
	return def
}

func TestCompileAndDecideOrderingAndElseFallback(t *testing.T) {
	def := sampleDefinition(t)
	cw, err := core.Compile(def, testRegistry())
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	// 1. Positive approve on green CI -> review.put FIRST, stage.set LAST.
	facts := core.Facts{
		Task:       core.TaskFacts{ID: "LME-1", Tracker: "lme", Stage: "in-review"},
		Namespaces: map[string]any{"pr": prFacts{Head: "abc123", CI: "green"}},
		Env:        core.EnvFacts{Name: "jbeval", WriteRepo: "jbeval"},
	}
	ev := core.Event{
		Key: "e1", Kind: core.EventRunFinished, Environment: "jbeval",
		Task: core.TaskRef{Tracker: "lme", ID: "LME-1"},
		Data: map[string]any{"node": "review", "outcome": "approve"},
	}
	effs, _ := core.Decide(cw, facts, ev)
	if len(effs) != 2 {
		t.Fatalf("want 2 effects, got %d: %+v", len(effs), effs)
	}
	if effs[0].Kind != effReviewPut || effs[1].Kind != core.EffectStageSet {
		t.Fatalf("expected review.put first and stage.set last, got %s then %s", effs[0].Kind, effs[1].Kind)
	}
	if effs[0].Expect["head"] != "abc123" {
		t.Fatalf("expected interpolated head abc123, got %v", effs[0].Expect["head"])
	}

	// 2. Approve on RED CI triggers else: changes!
	facts.Namespaces["pr"] = prFacts{Head: "abc123", CI: "red"}
	effs, _ = core.Decide(cw, facts, ev)
	if len(effs) != 2 || effs[1].Args["value"] != "changes-requested" {
		t.Fatalf("expected else->changes-requested on red CI, got %+v", effs)
	}

	// 3. CEL label negation (!hasLabel).
	devFacts := core.Facts{
		Task: core.TaskFacts{ID: "LME-2", Tracker: "lme", Stage: "in-dev", Data: map[string]any{"labels": []string{"risk:blocked"}}},
		Env:  core.EnvFacts{Name: "jbeval", WriteRepo: "jbeval"},
	}
	effs, _ = core.Decide(cw, devFacts, core.Event{Key: "e2", Kind: core.EventStageChanged, Environment: "jbeval"})
	if len(effs) != 0 {
		t.Fatalf("expected !hasLabel to block run.start, got %+v", effs)
	}
	devFacts.Task.Data = nil
	effs, _ = core.Decide(cw, devFacts, core.Event{Key: "e3", Kind: core.EventStageChanged, Environment: "jbeval"})
	if len(effs) != 1 || effs[0].Kind != core.EffectRunStart {
		t.Fatalf("expected run.start when label absent, got %+v", effs)
	}
}

func TestReconcileEvidenceTimeoutAndStateRules(t *testing.T) {
	def := sampleDefinition(t)
	cw, err := core.Compile(def, testRegistry())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	// 1. State rule "Won't fix" -> not-actionable.
	effs, _ := core.ReconcileDecide(cw, core.Facts{
		Task: core.TaskFacts{ID: "LME-10", Tracker: "lme", Stage: "in-dev", Data: map[string]any{"state": "Won't fix"}},
	}, "jbeval", now)
	if len(effs) != 1 || effs[0].Kind != core.EffectStageSet || effs[0].Args["value"] != "not-actionable" {
		t.Fatalf("expected state rule stop -> not-actionable, got %+v", effs)
	}

	// 2. Working stage evidence present -> advances without re-running agent.
	effs, _ = core.ReconcileDecide(cw, core.Facts{
		Task:       core.TaskFacts{ID: "LME-11", Tracker: "lme", Stage: "in-dev", StageSince: now.Add(-5 * time.Minute)},
		Namespaces: map[string]any{"pr": prFacts{Head: "deadbeef"}},
	}, "jbeval", now)
	if len(effs) != 1 || effs[0].Kind != core.EffectStageSet || effs[0].Args["value"] != "in-review" {
		t.Fatalf("expected evidence advance to in-review, got %+v", effs)
	}

	// 3. Working stage timed out with no evidence -> retries implement run.start.
	effs, _ = core.ReconcileDecide(cw, core.Facts{
		Task: core.TaskFacts{ID: "LME-12", Tracker: "lme", Stage: "in-dev", StageSince: now.Add(-45 * time.Minute)},
	}, "jbeval", now)
	if len(effs) != 1 || effs[0].Kind != core.EffectRunStart {
		t.Fatalf("expected timeout retry run.start, got %+v", effs)
	}
}

func TestReloadableWorkflowKeepsLastValid(t *testing.T) {
	def := sampleDefinition(t)
	rw, err := core.NewReloadableWorkflow(def.Dir, testRegistry())
	if err != nil {
		t.Fatal(err)
	}
	first := rw.Current()
	if first == nil {
		t.Fatal("expected valid initial workflow")
	}
	// Corrupt workflow.yaml.
	if err := os.WriteFile(filepath.Join(def.Dir, "workflow.yaml"), []byte("stages: [broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := rw.Reload(); err == nil {
		t.Fatal("expected reload error on broken yaml")
	}
	if rw.Current() != first {
		t.Fatal("expected last valid workflow to remain active after bad edit")
	}
}

func TestFailClosedCELOnMissingNamespace(t *testing.T) {
	def := sampleDefinition(t)
	cw, err := core.Compile(def, testRegistry())
	if err != nil {
		t.Fatal(err)
	}
	// merge-ready checks pr.conflicting etc., but PR is nil -> must fail closed (no panic, no match).
	effs, _ := core.Decide(cw, core.Facts{
		Task: core.TaskFacts{ID: "LME-99", Tracker: "lme", Stage: "approved", Data: map[string]any{"labels": []string{"factory:merge"}}},
	}, core.Event{Key: "e99", Kind: core.EventScheduleTick, Environment: "jbeval"})
	if len(effs) != 0 {
		t.Fatalf("expected fail-closed empty effects when PR is nil, got %+v", effs)
	}
}

func TestEnginePreconditionStopsBeforeStageSet(t *testing.T) {
	def := sampleDefinition(t)
	cw, err := core.Compile(def, testRegistry())
	if err != nil {
		t.Fatal(err)
	}
	st := &stubTracker{name: "lme", task: core.TaskFacts{ID: "LME-1", Tracker: "lme", Stage: "in-review"}}
	eng := &core.Engine{
		Workflow: cw,
		Trackers: map[string]core.Tracker{"lme": st},
		Handlers: map[string][]core.EffectHandler{},
		Now:      time.Now,
	}
	facts := core.Facts{
		Task:       st.task,
		Namespaces: map[string]any{"pr": prFacts{Head: "actual-head"}},
	}
	effects := []core.Effect{
		{Key: "k1", Kind: effReviewPut, Target: core.Ref{Kind: "pr"}, Expect: map[string]any{"head": "stale-head"}},
		{Key: "k2", Kind: core.EffectStageSet, Target: core.Ref{Kind: "task", Tracker: "lme", ID: "LME-1"}, Args: map[string]any{"value": "approved"}},
	}
	applied, err := eng.ApplyEffects(context.Background(), "jbeval", facts, effects, nil)
	if err == nil {
		t.Fatal("expected precondition error")
	}
	if applied != 0 || len(st.applied) != 0 {
		t.Fatalf("expected 0 effects applied on stale head, got %d / %d", applied, len(st.applied))
	}
}

func loadFactory(t *testing.T, factoryYAML string) core.Definition {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte("stages: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	def, err := core.LoadDefinition(dir)
	if err != nil {
		t.Fatalf("LoadDefinition: %v", err)
	}
	return def
}

func TestEnvironmentPluginKeysStayOpaque(t *testing.T) {
	def := loadFactory(t, "name: f\nenvironments:\n  a: { vm: large, ci: { workflow: ci.yml }, network: { mode: none } }\n")
	env := def.Factory.Environments["a"]
	var ext struct {
		VM string `yaml:"vm"`
	}
	if err := env.Decode(&ext); err != nil || ext.VM != "large" || env.Network.Mode != "none" || env.Config["ci"] == nil {
		t.Fatalf("env = %+v, vm = %q, %v", env, ext.VM, err)
	}
}

func TestLoadDefinitionAddsNoTracker(t *testing.T) {
	def := loadFactory(t, "name: f\nenvironments:\n  a: {}\n")
	if len(def.Factory.Trackers) != 0 || def.Factory.Environments["a"].Tracker != "" {
		t.Fatalf("core added a tracker: %+v, env a = %+v", def.Factory.Trackers, def.Factory.Environments["a"])
	}
}

func TestLoadDefinitionResolvesRelativeTrackerPaths(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "abs.db")
	def := loadFactory(t, `
name: f
trackers:
  db: { adapter: sqlite, path: data/tasks.db }
  md: { adapter: markdown, path: tasks }
  fixed: { adapter: sqlite, path: `+abs+` }
  gh: { adapter: github-issues, path: keep/relative }
`)
	tr := def.Factory.Trackers
	if _, ok := tr["local"]; ok {
		t.Fatal("local fallback must not be added when trackers are configured")
	}
	if tr["db"].Config["path"] != filepath.Join(def.Dir, "data", "tasks.db") || tr["md"].Config["path"] != filepath.Join(def.Dir, "tasks") {
		t.Fatalf("relative paths not resolved: %+v", tr)
	}
	if tr["fixed"].Config["path"] != abs || tr["gh"].Config["path"] != filepath.Join(def.Dir, "keep", "relative") {
		t.Fatalf("absolute path changed or relative path of any adapter left unresolved: %+v", tr)
	}
}

func TestCanonicalBranchRunBranchAndCompileValidation(t *testing.T) {
	def := core.Definition{
		Factory: core.FactoryConfig{
			Name: "f",
			Defaults: core.DefaultsConfig{
				Settings: map[string]any{"branch_pattern": "ez/{ticket}-{slug}", "a": "def", "b": "def"},
			},
			Environments: map[string]core.EnvironmentSpec{
				"main": {Settings: map[string]any{"branch_pattern": "env/{ticket}-{slug}", "a": "env", "c": "env"}},
			},
			Roles: map[string]core.RoleSpec{
				"dev": {Settings: map[string]any{"a": "role"}},
			},
			Agents: map[string]core.AgentSpec{
				"opus": {Role: "dev", Settings: map[string]any{"a": "agent"}},
			},
		},
		Workflow: core.WorkflowConfig{
			Settings: core.WorkflowSettings{Extra: map[string]any{"a": "wf"}},
			Nodes: map[string]core.NodeSpec{
				"impl-opus": {
					Agent:    "opus",
					Output:   "push-to-source",
					Settings: map[string]any{"a": "node", "branch_pattern": "env/{ticket}-{slug}--{node}"},
				},
				"select": {Agent: "opus", Output: "create-pr"},
			},
		},
	}
	cw, err := core.Compile(def, testRegistry())
	if err != nil {
		t.Fatal(err)
	}
	eng := &core.Engine{Workflow: cw}
	task := core.TaskFacts{ID: "T-42", Title: "Add Parallel Runs"}

	if got := core.CanonicalBranch(def, "main", task); got != "env/t-42-add-parallel-runs" {
		t.Fatalf("CanonicalBranch(main) = %q", got)
	}
	if got := eng.RunBranch("main", "impl-opus", task); got != "env/t-42-add-parallel-runs--impl-opus" {
		t.Fatalf("RunBranch(impl-opus) = %q", got)
	}
	if got := eng.RunBranch("main", "select", task); got != "env/t-42-add-parallel-runs" {
		t.Fatalf("RunBranch(select) = %q", got)
	}
	settings := core.NodeSettings(def, "main", "impl-opus")
	if settings["a"] != "node" || settings["b"] != "def" || settings["c"] != "env" {
		t.Fatalf("NodeSettings = %+v", settings)
	}

	// create-pr node with {node} branch_pattern must fail at Compile time.
	bad := def
	bad.Workflow.Nodes = map[string]core.NodeSpec{
		"bad-pr": {Agent: "opus", Output: "create-pr", Settings: map[string]any{"branch_pattern": "env/{ticket}--{node}"}},
	}
	if _, err := core.Compile(bad, testRegistry()); err == nil {
		t.Fatal("expected Compile to reject create-pr node with {node} branch_pattern")
	}

	// defaults.settings.branch_pattern with {node} must fail at Compile time.
	badDef := def
	badDef.Factory.Defaults.Settings = map[string]any{"branch_pattern": "ez/{ticket}--{node}"}
	if _, err := core.Compile(badDef, testRegistry()); err == nil {
		t.Fatal("expected Compile to reject defaults branch_pattern with {node}")
	}

	// min_isolation takes only the isolation tiers, never an executor name.
	for level, ok := range map[string]bool{"": true, "host": true, "container": true, "microvm": true, "docker": false, "sandbox": false} {
		iso := def
		iso.Workflow.Nodes = map[string]core.NodeSpec{"select": {Agent: "opus", MinIsolation: level}}
		if _, err := core.Compile(iso, testRegistry()); (err == nil) != ok {
			t.Errorf("Compile with min_isolation %q: err = %v", level, err)
		}
	}
}

func TestProcessEventDrainsJoinAndGuardsStaleOutcomeStage(t *testing.T) {
	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:         "f",
			Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final: []string{"done"},
				Working: map[string]core.WorkingStageSpec{
					"in-dev":        {Node: "impl-a", Timeout: "1h"},
					"in-dev-select": {Node: "select", Timeout: "1h"},
				},
			},
			Rules: []core.RawRule{{
				ID:   "join-all",
				On:   []string{evLabelAdded},
				When: `task.stage == "in-dev" && "done:a" in labels && "done:b" in labels`,
				Do:   []map[string]any{{"stage.set": "in-dev-select"}},
			}},
			Nodes: map[string]core.NodeSpec{
				"impl-a": {
					Agent: "a", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`,
					Outcomes: map[string]core.OutcomeSpec{"done": {Do: []map[string]any{{"label.set": "done:a"}}}},
				},
				"impl-b": {
					Agent: "b", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`,
					Outcomes: map[string]core.OutcomeSpec{"done": {Do: []map[string]any{{"label.set": "done:b"}}}},
				},
				"select": {
					Agent: "judge", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev-select"`,
					Outcomes: map[string]core.OutcomeSpec{"done": {Do: []map[string]any{{"stage.set": "done"}}}},
				},
			},
		},
	}
	cw, err := core.Compile(def, testRegistry())
	if err != nil {
		t.Fatal(err)
	}
	tr := &statefulTracker{stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "in-dev"}}}
	eng := &core.Engine{
		Workflow: cw,
		Trackers: map[string]core.Tracker{"t": tr},
		Now:      func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
	}
	ref := core.TaskRef{Tracker: "t", ID: "T-1"}

	// Candidate A finishes in in-dev: label.set derived -> label.added, still waiting for B.
	prA, err := eng.ProcessEvent(context.Background(), core.Event{
		Key: "fin-a", Kind: core.EventRunFinished, Environment: "main", Task: ref,
		Data: map[string]any{"node": "impl-a", "outcome": "done", "launch_stage": "in-dev"},
	}, &core.RunFacts{Node: "impl-a", Outcome: "done"}, core.ProcessOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if tr.task.Stage != "in-dev" || !hasLabel(tr.task, "done:a") || len(prA.Starts) != 0 {
		t.Fatalf("after A: stage=%q labels=%v starts=%v", tr.task.Stage, taskLabels(tr.task), prA.Starts)
	}

	// Candidate B finishes: label.set -> label.added -> stage.set(in-dev-select) -> stage.changed -> start(select).
	prB, err := eng.ProcessEvent(context.Background(), core.Event{
		Key: "fin-b", Kind: core.EventRunFinished, Environment: "main", Task: ref,
		Data: map[string]any{"node": "impl-b", "outcome": "done", "launch_stage": "in-dev"},
	}, &core.RunFacts{Node: "impl-b", Outcome: "done"}, core.ProcessOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if !prB.StageChanged || prB.NewStage != "in-dev-select" || tr.task.Stage != "in-dev-select" {
		t.Fatalf("after B: prB=%+v stage=%q", prB, tr.task.Stage)
	}
	if len(prB.Starts) != 1 || prB.Starts[0].Args["node"] != "select" {
		t.Fatalf("starts = %+v, want [select]", prB.Starts)
	}

	// Late stale outcome launched in in-dev is ignored now that task is in in-dev-select.
	stale := core.OutcomeDelivery("main", ref, core.OutcomeReport{Node: "impl-a", Outcome: "done", LaunchStage: "in-dev"}, time.Now())
	stalePR, err := eng.ProcessEvent(context.Background(), stale.Event, stale.Run, core.ProcessOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if staleRes := stalePR.Tick; staleRes.Applied != 0 || len(staleRes.Effects) != 0 {
		t.Fatalf("stale outcome from old stage must be ignored, got %+v", staleRes)
	}
}

func TestDerivedEventsEmitsOneEventPerDistinctLabel(t *testing.T) {
	cw := compile(t, core.Definition{Factory: core.FactoryConfig{Name: "d"}})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	applied := []core.Effect{
		{Key: "k1", Kind: effLabelSet, Args: map[string]any{"value": "done:a"}},
		{Key: "k2", Kind: effLabelSet, Args: map[string]any{"value": "done:b"}},
		{Key: "k3", Kind: effLabelSet, Args: map[string]any{"value": "done:a"}},
	}
	evs := core.DerivedEvents(cw, "main", core.TaskRef{Tracker: "t", ID: "1"}, applied, now)
	if len(evs) != 2 {
		t.Fatalf("got %d events (%+v), want 2", len(evs), evs)
	}
	if evs[0].Data["label"] != "done:a" || evs[1].Data["label"] != "done:b" {
		t.Fatalf("labels = %v, %v", evs[0].Data["label"], evs[1].Data["label"])
	}
}

func TestNodeTriggersWebhookAfterTimezoneOutput(t *testing.T) {
	baseDef := func() core.Definition {
		return core.Definition{
			Factory: core.FactoryConfig{
				Name:     "trig",
				Webhooks: map[string]core.WebhookConfig{"ci": {APIKeyEnv: "CI_HOOK_KEY"}},
				Agents:   map[string]core.AgentSpec{"bot": {Harness: "shell"}},
				Environments: map[string]core.EnvironmentSpec{
					"main": {Repos: []core.RepoSpec{{Name: "app", URL: "https://git/app.git", Write: true}}},
				},
			},
			Workflow: core.WorkflowConfig{
				Stages: core.StagesConfig{Final: []string{"done"}},
				Nodes: map[string]core.NodeSpec{
					"step-a": {Agent: "bot", Webhook: "ci", Output: "push-to-new-branch", ResultsBranchPrefix: "air/nightly"},
					"step-b": {Agent: "bot", After: []string{"step-a"}, Schedule: "0 9 * * *", Timezone: "Europe/Berlin", Output: "read-only"},
				},
			},
		}
	}

	cw, err := core.Compile(baseDef(), testRegistry())
	if err != nil {
		t.Fatalf("valid webhook/after/timezone/push-to-new-branch should compile: %v", err)
	}

	// Webhook event matching "ci" triggers step-a; non-matching webhook does not.
	facts := core.Facts{Env: core.EnvFacts{Name: "main"}}
	effs, _ := core.Decide(cw, facts, core.Event{Key: "w1", Kind: core.EventWebhook, Environment: "main", Data: map[string]any{"webhook": "ci"}})
	if len(effs) != 1 || effs[0].Kind != core.EffectRunStart || effs[0].Args["node"] != "step-a" {
		t.Fatalf("webhook ci: got %+v, want run.start step-a", effs)
	}
	effs, _ = core.Decide(cw, facts, core.Event{Key: "w2", Kind: core.EventWebhook, Environment: "main", Data: map[string]any{"webhook": "other"}})
	if len(effs) != 0 {
		t.Fatalf("webhook other: got %+v, want none", effs)
	}

	// run.finished for step-a triggers step-b via After.
	effs, _ = core.Decide(cw, facts, core.Event{Key: "f1", Kind: core.EventRunFinished, Environment: "main", Data: map[string]any{"node": "step-a", "outcome": "done"}})
	if len(effs) != 1 || effs[0].Kind != core.EffectRunStart || effs[0].Args["node"] != "step-b" {
		t.Fatalf("after step-a: got %+v, want run.start step-b", effs)
	}

	// Reject unknown webhook, unknown after node, invalid timezone, and invalid output mode.
	badWebhook := baseDef()
	badWebhook.Workflow.Nodes["step-a"] = core.NodeSpec{Agent: "bot", Webhook: "missing"}
	if _, err := core.Compile(badWebhook, testRegistry()); err == nil {
		t.Fatal("expected error for unknown webhook")
	}
	badAfter := baseDef()
	badAfter.Workflow.Nodes["step-b"] = core.NodeSpec{Agent: "bot", After: []string{"ghost"}}
	if _, err := core.Compile(badAfter, testRegistry()); err == nil {
		t.Fatal("expected error for unknown after node")
	}
	badTZ := baseDef()
	badTZ.Workflow.Nodes["step-b"] = core.NodeSpec{Agent: "bot", Schedule: "0 9 * * *", Timezone: "Mars/Olympus"}
	if _, err := core.Compile(badTZ, testRegistry()); err == nil {
		t.Fatal("expected error for invalid timezone")
	}
	badOut := baseDef()
	badOut.Workflow.Nodes["step-a"] = core.NodeSpec{Agent: "bot", Webhook: "ci", Output: "force-push"}
	if _, err := core.Compile(badOut, testRegistry()); err == nil {
		t.Fatal("expected error for invalid output mode")
	}
}

func TestRunControlCancelDispatch(t *testing.T) {
	def := core.Definition{
		Factory: core.FactoryConfig{Name: "cancel-test"},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Rules: []core.RawRule{{
				ID: "cancel-on-close", On: []string{evTicketDone},
				Do: []map[string]any{{"run.cancel": map[string]any{"run_id": "$run.active_run_id"}}},
			}},
		},
	}
	cw, err := core.Compile(def, testRegistry())
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cw, core.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	// Without run control, ApplyEffects returns an error.
	if _, err := eng.ApplyEffects(context.Background(), "main", core.Facts{}, []core.Effect{{Key: "c1", Kind: core.EffectRunCancel}}, nil); err == nil {
		t.Fatal("expected error without run control")
	}
	runs := &recordingRuns{}
	n, err := eng.ApplyEffects(context.Background(), "main", core.Facts{}, []core.Effect{{Key: "c1", Kind: core.EffectRunCancel, Args: map[string]any{"run_id": "r-1"}}}, runs)
	got := runs.cancelled
	if err != nil || n != 1 || len(got) != 1 || got[0].Args["run_id"] != "r-1" {
		t.Fatalf("cancel dispatch: n=%d err=%v got=%+v", n, err, got)
	}
}

type stubEventSource struct{ name string }

func (s stubEventSource) Name() string                                { return s.name }
func (s stubEventSource) Run(context.Context, func(core.Event)) error { return nil }

func TestEventSourceSlot(t *testing.T) {
	reg := core.NewRegistry()
	core.RegisterEventSource(reg, "cron", func(core.Definition, map[string]any) (core.EventSource, error) {
		return stubEventSource{name: "cron"}, nil
	})
	core.RegisterEventSource(reg, "webhook", func(core.Definition, map[string]any) (core.EventSource, error) {
		return stubEventSource{name: "webhook"}, nil
	})
	got := core.ListEventSources(reg)
	if len(got) != 2 || got[0] != "cron" || got[1] != "webhook" {
		t.Fatalf("ListEventSources = %v, want [cron webhook]", got)
	}
	fn, ok := core.LookupEventSource(reg, "cron")
	if !ok {
		t.Fatal("LookupEventSource(cron) returned false")
	}
	src, err := fn(core.Definition{}, nil)
	if err != nil || src.Name() != "cron" {
		t.Fatalf("got %v, %v", src, err)
	}
}

func TestOutcomeReportDataFlatJSONRoundTrip(t *testing.T) {
	in := core.OutcomeReport{
		Node: "review", Outcome: "changes", LaunchStage: "in-review", Note: "n",
		Data: map[string]any{"summary": "s", "questions": []any{"q1", "q2"}, "nil": nil},
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var flat map[string]any
	if err := json.Unmarshal(raw, &flat); err != nil {
		t.Fatal(err)
	}
	if flat["summary"] != "s" || flat["node"] != "review" || flat["launch_stage"] != "in-review" {
		t.Fatalf("payload must be flat: %s", raw)
	}
	if _, has := flat["data"]; has {
		t.Fatalf("Data must not nest: %s", raw)
	}
	var out core.OutcomeReport
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Node != "review" || out.Outcome != "changes" || out.Note != "n" || out.DataString("summary") != "s" || len(out.Data["questions"].([]any)) != 2 {
		t.Fatalf("round trip = %+v", out)
	}
	if _, has := out.Data["nil"]; has {
		t.Fatalf("nil values are dropped: %+v", out.Data)
	}
	// An explicit nested "data" object folds into Data; top-level keys win.
	var nested core.OutcomeReport
	if err := json.Unmarshal([]byte(`{"node":"n","outcome":"o","data":{"a":"1","b":"2"},"b":"top"}`), &nested); err != nil {
		t.Fatal(err)
	}
	if nested.DataString("a") != "1" || nested.DataString("b") != "top" {
		t.Fatalf("nested data = %+v", nested.Data)
	}
}

func TestOutcomeDataFlowsIntoRunVariablesAndEffects(t *testing.T) {
	def := core.Definition{
		Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}}},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Nodes: map[string]core.NodeSpec{"n": {
				Agent: "a",
				Outcomes: map[string]core.OutcomeSpec{"done": {
					If: `upper(run.verdict) == "APPROVE"`,
					Do: []map[string]any{{effCommentPut: map[string]any{"body": "$run.summary"}}},
				}},
			}},
		},
	}
	cw := compile(t, def)
	tr := &stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "x"}}
	eng := &core.Engine{Workflow: cw, Trackers: map[string]core.Tracker{"t": tr}, Now: time.Now}
	ref := core.TaskRef{Tracker: "t", ID: "T-1"}

	apply := func(rep core.OutcomeReport) (*core.TickResult, error) {
		d := core.OutcomeDelivery("main", ref, rep, time.Now())
		pr, err := eng.ProcessEvent(context.Background(), d.Event, d.Run, core.ProcessOpts{})
		return pr.Tick, err
	}
	rep := core.OutcomeReport{Node: "n", Outcome: "done", Data: map[string]any{"summary": "all good", "verdict": "approve"}}
	res, err := apply(rep)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || len(tr.applied) != 1 || tr.applied[0].Args["body"] != "all good" {
		t.Fatalf("applied=%d effects=%+v", res.Applied, tr.applied)
	}

	// The custom CEL function guards the outcome: a different verdict matches nothing.
	rep.Data["verdict"] = "reject"
	res, err = apply(rep)
	if err != nil || res.Applied != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if err := core.ValidateOutcome(cw, "n", "bogus"); err == nil {
		t.Fatal("unknown outcome must fail")
	}
}

// deployExt is one engine extension that is both a FactProvider and a TargetEffectHandler.
type deployExt struct{ got []core.Effect }

func (*deployExt) Name() string       { return "deploy" }
func (*deployExt) Namespace() string  { return "deploy" }
func (*deployExt) TargetKind() string { return "deploy" }
func (*deployExt) Read(context.Context, string, core.EnvironmentSpec, core.TaskRef, core.Facts) (any, error) {
	return map[string]any{"version": "v1"}, nil
}
func (x *deployExt) Apply(_ context.Context, eff core.Effect) error {
	x.got = append(x.got, eff)
	return nil
}

func TestEngineExtensionAutoWiresFactProviderAndTargetHandler(t *testing.T) {
	reg := testRegistry()
	reg.RegisterTracker("fake-tracker", func(name string, _ core.ProviderConfig) (core.Tracker, error) {
		return &stubTracker{name: name, task: core.TaskFacts{ID: "T-1", Tracker: name, Stage: "s"}}, nil
	})
	ext := &deployExt{}
	reg.RegisterDomain(core.Domain{
		Name:                "deploy",
		FactNamespaces:      []string{"deploy"},
		PreconditionAliases: map[string]string{"version": "deploy.version"},
		Effects:             []core.EffectSpec{{Kind: "deploy.start", DefaultTarget: "deploy"}},
		Extension: func(*core.CompiledWorkflow, *core.Registry) (core.Extension, error) {
			return core.Extension{Facts: ext, Target: ext, Value: ext}, nil
		},
	})

	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:         "f",
			Trackers:     map[string]core.ProviderConfig{"t": {Adapter: "fake-tracker"}},
			Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Rules: []core.RawRule{{
				ID: "ship", On: []string{core.EventManual}, When: `deploy.version == "v1"`,
				Do: []map[string]any{{"deploy.start": map[string]any{"version": "$deploy.version", "expect": map[string]any{"version": "v1"}}}},
			}},
		},
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cw, reg)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := core.EngineExtension[*deployExt](eng, "deploy"); !ok || got != ext {
		t.Fatalf("EngineExtension = %v, %v", got, ok)
	}
	res, err := eng.Tick(context.Background(), core.Event{Key: "m", Kind: core.EventManual, Environment: "main", Task: core.TaskRef{Tracker: "t", ID: "T-1"}}, nil, core.ProcessOpts{})
	if err != nil || res.Applied != 1 || len(ext.got) != 1 {
		t.Fatalf("res=%+v err=%v got=%+v", res, err, ext.got)
	}
	if e := ext.got[0]; e.Target.Kind != "deploy" || e.Target.Env != "main" || e.Args["version"] != "v1" {
		t.Fatalf("effect = %+v", e)
	}

	// A stale precondition resolved through a precondition alias blocks the effect.
	_, err = eng.ApplyEffects(context.Background(), "main", res.Facts, []core.Effect{{Key: "k", Kind: "deploy.start", Target: core.Ref{Kind: "deploy"}, Expect: map[string]any{"version": "v0"}}}, nil)
	var pe *core.PreconditionError
	if !errors.As(err, &pe) || len(ext.got) != 1 {
		t.Fatalf("want PreconditionError, got %v (applied %d)", err, len(ext.got))
	}
}

func TestCustomEffectSpecNaturalKeyTargetAndDerived(t *testing.T) {
	reg := core.NewRegistry()
	reg.RegisterDomain(core.Domain{Name: "svc", Effects: []core.EffectSpec{{
		Kind: "ping", DefaultTarget: "svc", CommitLast: false,
		ResolveTarget: func(r core.Ref, _ core.Facts, _ core.Event) core.Ref {
			r.Attrs = map[string]string{"region": "eu"}
			return r
		},
		NaturalKey: func(eff core.Effect, f core.Facts, _ core.Event) string {
			return core.EffectKey("ping", eff.Target.Attr("region"), f.Task.ID)
		},
		Derived: func(eff core.Effect) []core.DerivedEventSpec {
			return []core.DerivedEventSpec{{Kind: "pinged", Data: map[string]any{"v": eff.Args["value"]}}}
		},
	}, {Kind: "seal", CommitLast: true}}})
	cw, err := core.Compile(core.Definition{
		Factory: core.FactoryConfig{Name: "f"},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Rules: []core.RawRule{{ID: "r", On: []string{core.EventManual}, Do: []map[string]any{
				{"seal": nil}, {"ping": "x"}, {"ping": "x"},
			}}},
		},
	}, reg)
	if err != nil {
		t.Fatal(err)
	}
	effs, _ := core.Decide(cw, core.Facts{Task: core.TaskFacts{ID: "T-9", Tracker: "t"}}, core.Event{Key: "e", Kind: core.EventManual})
	if len(effs) != 2 || effs[0].Kind != "ping" || effs[1].Kind != "seal" {
		t.Fatalf("duplicate natural keys collapse and CommitLast goes last: %+v", effs)
	}
	if effs[0].Key != "ping:eu:T-9" || effs[0].Target.Kind != "svc" || effs[0].Target.Attrs["region"] != "eu" {
		t.Fatalf("ping = %+v", effs[0])
	}
	evs := core.DerivedEvents(cw, "main", core.TaskRef{Tracker: "t", ID: "T-9"}, effs[:1], time.Now())
	if len(evs) != 1 || evs[0].Kind != "pinged" || evs[0].Data["v"] != "x" {
		t.Fatalf("derived = %+v", evs)
	}
}

func TestRegistryProbeAndWaitWakeKinds(t *testing.T) {
	reg := core.NewRegistry()
	reg.RegisterDomain(core.Domain{Name: "b", ProbeKinds: []string{"pr.opened", core.EventScheduleTick, "pr.opened", "ci.updated"}})
	reg.RegisterDomain(core.Domain{Name: "a", ProbeKinds: []string{"label.added", "ci.updated"}})
	pcw, err := core.Compile(core.Definition{Factory: core.FactoryConfig{Name: "f"}}, reg)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{core.EventStageChanged, "label.added", "ci.updated", "pr.opened", core.EventScheduleTick}
	if !reflect.DeepEqual(pcw.ProbeKinds, want) {
		t.Fatalf("ProbeKinds = %v, want %v (domains in name order)", pcw.ProbeKinds, want)
	}
	cw := compile(t, core.Definition{Factory: core.FactoryConfig{Name: "f"}})
	evs := core.ProbeEvents(cw, "main", core.TaskRef{Tracker: "t", ID: "1"}, "s", "n1")
	if len(evs) != 2 || evs[0].Kind != core.EventStageChanged || evs[1].Kind != core.EventScheduleTick {
		t.Fatalf("ProbeEvents = %+v", evs)
	}
	if evs := core.ProbeEvents(cw, "main", core.TaskRef{ID: "1"}, "s", "n", "x.y"); len(evs) != 1 || evs[0].Kind != "x.y" {
		t.Fatalf("explicit kinds = %+v", evs)
	}
}
