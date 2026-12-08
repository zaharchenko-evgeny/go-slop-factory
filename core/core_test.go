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
