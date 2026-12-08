package core_test

import (
	"context"
	"os"
	"path/filepath"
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
vcs:
  gh:
    adapter: fake-vcs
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
    vcs: gh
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
    when: 'task.stage == "approved" && hasLabel("factory:merge") && !pr.conflicting && !pr.behind && pr.approved_at_head && pr.ci == "green"'
    do:
      - label.unset: "factory:merge"
      - merge: { expect: { head: "$pr.head" } }

nodes:
  implement:
    agent: dev-cheap
    on: [stage.changed]
    when: 'task.stage == "in-dev" && !hasLabel("risk:blocked")'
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
	cw, err := core.Compile(def)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	// 1. Positive approve on green CI -> review.put FIRST, stage.set LAST.
	facts := core.Facts{
		Task: core.TaskFacts{ID: "LME-1", Tracker: "lme", Stage: "in-review"},
		PR:   &core.PRFacts{Repo: "jbeval", Branch: "ez/factory/lme-1-x", Head: "abc123", CI: "green"},
		Env:  core.EnvFacts{Name: "jbeval", WriteRepo: "jbeval"},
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
	if effs[0].Kind != core.EffectReviewPut || effs[1].Kind != core.EffectStageSet {
		t.Fatalf("expected review.put first and stage.set last, got %s then %s", effs[0].Kind, effs[1].Kind)
	}
	if effs[0].Expect["head"] != "abc123" {
		t.Fatalf("expected interpolated head abc123, got %v", effs[0].Expect["head"])
	}

	// 2. Approve on RED CI triggers else: changes!
	facts.PR.CI = "red"
	effs, _ = core.Decide(cw, facts, ev)
	if len(effs) != 2 || effs[1].Args["value"] != "changes-requested" {
		t.Fatalf("expected else->changes-requested on red CI, got %+v", effs)
	}

	// 3. CEL label negation (!hasLabel).
	devFacts := core.Facts{
		Task: core.TaskFacts{ID: "LME-2", Tracker: "lme", Stage: "in-dev", Labels: []string{"risk:blocked"}},
		Env:  core.EnvFacts{Name: "jbeval", WriteRepo: "jbeval"},
	}
	effs, _ = core.Decide(cw, devFacts, core.Event{Key: "e2", Kind: core.EventStageChanged, Environment: "jbeval"})
	if len(effs) != 0 {
		t.Fatalf("expected !hasLabel to block run.start, got %+v", effs)
	}
	devFacts.Task.Labels = nil
	effs, _ = core.Decide(cw, devFacts, core.Event{Key: "e3", Kind: core.EventStageChanged, Environment: "jbeval"})
	if len(effs) != 1 || effs[0].Kind != core.EffectRunStart {
		t.Fatalf("expected run.start when label absent, got %+v", effs)
	}
}

func TestReconcileEvidenceTimeoutAndStateRules(t *testing.T) {
	def := sampleDefinition(t)
	cw, err := core.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	// 1. State rule "Won't fix" -> not-actionable.
	effs, _ := core.ReconcileDecide(cw, core.Facts{
		Task: core.TaskFacts{ID: "LME-10", Tracker: "lme", Stage: "in-dev", State: "Won't fix"},
	}, "jbeval", now)
	if len(effs) != 1 || effs[0].Kind != core.EffectStageSet || effs[0].Args["value"] != "not-actionable" {
		t.Fatalf("expected state rule stop -> not-actionable, got %+v", effs)
	}

	// 2. Working stage evidence present -> advances without re-running agent.
	effs, _ = core.ReconcileDecide(cw, core.Facts{
		Task: core.TaskFacts{ID: "LME-11", Tracker: "lme", Stage: "in-dev", StageSince: now.Add(-5 * time.Minute)},
		PR:   &core.PRFacts{Head: "deadbeef"},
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
	rw, err := core.NewReloadableWorkflow(def.Dir)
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

func TestFailClosedCELOnMissingPR(t *testing.T) {
	def := sampleDefinition(t)
	cw, err := core.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	// merge-ready checks pr.conflicting etc., but PR is nil -> must fail closed (no panic, no match).
	effs, _ := core.Decide(cw, core.Facts{
		Task: core.TaskFacts{ID: "LME-99", Tracker: "lme", Stage: "approved", Labels: []string{"factory:merge"}},
		PR:   nil,
	}, core.Event{Key: "e99", Kind: core.EventScheduleTick, Environment: "jbeval"})
	if len(effs) != 0 {
		t.Fatalf("expected fail-closed empty effects when PR is nil, got %+v", effs)
	}
}

type stubTracker struct {
	name    string
	task    core.TaskFacts
	applied []core.Effect
}

func (s *stubTracker) Name() string { return s.name }
func (s *stubTracker) ReadTask(_ context.Context, _ core.TaskRef) (core.TaskFacts, error) {
	return s.task, nil
}
func (s *stubTracker) ListActive(_ context.Context, _ map[string]string) ([]core.TaskRef, error) {
	return []core.TaskRef{{Tracker: s.name, ID: s.task.ID}}, nil
}
func (s *stubTracker) EnsureStages(_ context.Context, _ []string) error { return nil }
func (s *stubTracker) Apply(_ context.Context, eff core.Effect) error {
	s.applied = append(s.applied, eff)
	return nil
}
func (s *stubTracker) Poll(_ context.Context, _ map[string]string, _ time.Time) ([]core.Event, error) {
	return nil, nil
}

func TestEnginePreconditionStopsBeforeStageSet(t *testing.T) {
	def := sampleDefinition(t)
	cw, err := core.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	st := &stubTracker{name: "lme", task: core.TaskFacts{ID: "LME-1", Tracker: "lme", Stage: "in-review"}}
	eng := &core.Engine{
		Workflow: cw,
		Trackers: map[string]core.Tracker{"lme": st},
		VCS:      map[string]core.VCS{},
		Handlers: map[string][]core.EffectHandler{},
		Now:      time.Now,
	}
	facts := core.Facts{
		Task: st.task,
		PR:   &core.PRFacts{Head: "actual-head"},
	}
	effects := []core.Effect{
		{Key: "k1", Kind: core.EffectReviewPut, Target: core.Ref{Kind: "pr"}, Expect: map[string]any{"head": "stale-head"}},
		{Key: "k2", Kind: core.EffectStageSet, Target: core.Ref{Kind: "task", Tracker: "lme", ID: "LME-1"}, Args: map[string]any{"value": "approved"}},
	}
	applied, err := eng.ApplyEffects(context.Background(), "jbeval", facts, effects)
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

func TestLoadDefinitionFallsBackToLocalSQLiteTracker(t *testing.T) {
	def := loadFactory(t, `
name: f
environments:
  a: {}
  b: { tracker: other }
`)
	local, ok := def.Factory.Trackers["local"]
	if len(def.Factory.Trackers) != 1 || !ok || local.Adapter != "sqlite" || local.Path != filepath.Join(def.Dir, ".factory", "tasks.sqlite") {
		t.Fatalf("trackers = %+v", def.Factory.Trackers)
	}
	if got := def.Factory.Environments["a"].Tracker; got != "local" {
		t.Fatalf("env a tracker = %q, want local", got)
	}
	if got := def.Factory.Environments["b"].Tracker; got != "other" {
		t.Fatalf("env b tracker = %q, want other kept", got)
	}
}

func TestLoadDefinitionResolvesRelativeLocalTrackerPaths(t *testing.T) {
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
	if tr["db"].Path != filepath.Join(def.Dir, "data", "tasks.db") || tr["md"].Path != filepath.Join(def.Dir, "tasks") {
		t.Fatalf("relative paths not resolved: %+v", tr)
	}
	if tr["fixed"].Path != abs || tr["gh"].Path != "keep/relative" {
		t.Fatalf("paths changed unexpectedly: %+v", tr)
	}
}

func TestPRBranchRunBranchAndCompileValidation(t *testing.T) {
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
	cw, err := core.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	eng := &core.Engine{Workflow: cw}
	task := core.TaskFacts{ID: "T-42", Title: "Add Parallel Runs"}

	if got := eng.PRBranch("main", task); got != "env/t-42-add-parallel-runs" {
		t.Fatalf("PRBranch(main) = %q", got)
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
	if _, err := core.Compile(bad); err == nil {
		t.Fatal("expected Compile to reject create-pr node with {node} branch_pattern")
	}

	// defaults.settings.branch_pattern with {node} must fail at Compile time.
	badDef := def
	badDef.Factory.Defaults.Settings = map[string]any{"branch_pattern": "ez/{ticket}--{node}"}
	if _, err := core.Compile(badDef); err == nil {
		t.Fatal("expected Compile to reject defaults branch_pattern with {node}")
	}
}

type statefulTracker struct {
	name string
	task core.TaskFacts
}

func (s *statefulTracker) Name() string { return s.name }
func (s *statefulTracker) ReadTask(context.Context, core.TaskRef) (core.TaskFacts, error) {
	return s.task, nil
}
func (s *statefulTracker) ListActive(context.Context, map[string]string) ([]core.TaskRef, error) {
	return []core.TaskRef{{Tracker: s.name, ID: s.task.ID}}, nil
}
func (s *statefulTracker) EnsureStages(context.Context, []string) error { return nil }
func (s *statefulTracker) Poll(context.Context, map[string]string, time.Time) ([]core.Event, error) {
	return nil, nil
}
func (s *statefulTracker) Apply(_ context.Context, eff core.Effect) error {
	switch eff.Kind {
	case core.EffectLabelSet:
		lbl := eff.Args["value"].(string)
		if !s.task.HasLabel(lbl) {
			s.task.Labels = append(s.task.Labels, lbl)
		}
	case core.EffectStageSet:
		s.task.Stage = eff.Args["value"].(string)
	}
	return nil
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
				On:   []string{core.EventLabelAdded},
				When: `task.stage == "in-dev" && hasLabel("done:a") && hasLabel("done:b")`,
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
	cw, err := core.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	tr := &statefulTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "in-dev"}}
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
	if tr.task.Stage != "in-dev" || !tr.task.HasLabel("done:a") || len(prA.Starts) != 0 {
		t.Fatalf("after A: stage=%q labels=%v starts=%v", tr.task.Stage, tr.task.Labels, prA.Starts)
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
	staleRes, err := eng.ApplyOutcome(context.Background(), "main", ref, core.OutcomeReport{
		Node: "impl-a", Outcome: "done", LaunchStage: "in-dev",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if staleRes.Applied != 0 || len(staleRes.Effects) != 0 {
		t.Fatalf("stale outcome from old stage must be ignored, got %+v", staleRes)
	}
}

func TestDerivedEventsEmitsOneEventPerDistinctLabel(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	applied := []core.Effect{
		{Key: "k1", Kind: core.EffectLabelSet, Args: map[string]any{"value": "done:a"}},
		{Key: "k2", Kind: core.EffectLabelSet, Args: map[string]any{"value": "done:b"}},
		{Key: "k3", Kind: core.EffectLabelSet, Args: map[string]any{"value": "done:a"}},
	}
	evs := core.DerivedEvents("main", core.TaskRef{Tracker: "t", ID: "1"}, applied, now)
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

	cw, err := core.Compile(baseDef())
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
	if _, err := core.Compile(badWebhook); err == nil {
		t.Fatal("expected error for unknown webhook")
	}
	badAfter := baseDef()
	badAfter.Workflow.Nodes["step-b"] = core.NodeSpec{Agent: "bot", After: []string{"ghost"}}
	if _, err := core.Compile(badAfter); err == nil {
		t.Fatal("expected error for unknown after node")
	}
	badTZ := baseDef()
	badTZ.Workflow.Nodes["step-b"] = core.NodeSpec{Agent: "bot", Schedule: "0 9 * * *", Timezone: "Mars/Olympus"}
	if _, err := core.Compile(badTZ); err == nil {
		t.Fatal("expected error for invalid timezone")
	}
	badOut := baseDef()
	badOut.Workflow.Nodes["step-a"] = core.NodeSpec{Agent: "bot", Webhook: "ci", Output: "force-push"}
	if _, err := core.Compile(badOut); err == nil {
		t.Fatal("expected error for invalid output mode")
	}
}

func TestRunCancellerDispatch(t *testing.T) {
	def := core.Definition{
		Factory: core.FactoryConfig{Name: "cancel-test"},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Rules: []core.RawRule{{
				ID: "cancel-on-close", On: []string{core.EventTicketClosed},
				Do: []map[string]any{{"run.cancel": map[string]any{"run_id": "$run.active_run_id"}}},
			}},
		},
	}
	cw, err := core.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cw, core.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	// Without RunCanceller, ApplyEffects returns an error.
	if _, err := eng.ApplyEffects(context.Background(), "main", core.Facts{}, []core.Effect{{Key: "c1", Kind: core.EffectRunCancel}}); err == nil {
		t.Fatal("expected error when RunCanceller is nil")
	}
	var got []core.Effect
	eng.RunCanceller = func(_ context.Context, eff core.Effect, _ core.Facts) error {
		got = append(got, eff)
		return nil
	}
	n, err := eng.ApplyEffects(context.Background(), "main", core.Facts{}, []core.Effect{{Key: "c1", Kind: core.EffectRunCancel, Args: map[string]any{"run_id": "r-1"}}})
	if err != nil || n != 1 || len(got) != 1 || got[0].Args["run_id"] != "r-1" {
		t.Fatalf("cancel dispatch: n=%d err=%v got=%+v", n, err, got)
	}
}

type stubEventSource struct{ name string }

func (s stubEventSource) Name() string                                    { return s.name }
func (s stubEventSource) Run(context.Context, func(core.Event)) error     { return nil }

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
