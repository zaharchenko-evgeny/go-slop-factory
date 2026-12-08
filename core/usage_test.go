package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

type stubRunStats struct {
	usage core.TaskUsage
	err   error
}

func (s *stubRunStats) Name() string { return "stub" }
func (s *stubRunStats) TaskUsage(context.Context, string, core.TaskRef) (core.TaskUsage, error) {
	return s.usage, s.err
}

func limitsTestWorkflow(t *testing.T, limits core.LimitsConfig) *core.CompiledWorkflow {
	t.Helper()
	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:         "limits-test",
			Roles:        map[string]core.RoleSpec{"dev": {Prompt: "dev.md"}},
			Agents:       map[string]core.AgentSpec{"dev": {Role: "dev", Model: "m", Harness: "shell"}},
			Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "lme"}},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final:   []string{"done"},
				Waiting: map[string]core.WaitingStageSpec{"blocked": {Wait: "task.last_human_comment_after_bot"}},
				Working: map[string]core.WorkingStageSpec{
					"in-dev":            {Node: "dev", Timeout: "30m"},
					"changes-requested": {Node: "fix", Timeout: "30m"},
				},
			},
			Settings: core.WorkflowSettings{Limits: limits},
			Nodes: map[string]core.NodeSpec{
				"dev": {
					Agent: "dev",
					On:    []string{core.EventStageChanged},
					When:  `task.stage == "in-dev"`,
					Outcomes: map[string]core.OutcomeSpec{
						"done": {Do: []map[string]any{{"stage.set": "done"}}},
					},
				},
				"fix": {
					Agent:    "dev",
					On:       []string{core.EventStageChanged},
					When:     `task.stage == "changes-requested"`,
					Settings: map[string]any{"mode": "fix"},
					Outcomes: map[string]core.OutcomeSpec{
						"done": {Do: []map[string]any{{"stage.set": "done"}}},
					},
				},
			},
		},
	}
	cw, err := core.Compile(def, testRegistry())
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return cw
}

func TestDecideEnforcesSpendRunAndFixRoundCaps(t *testing.T) {
	cw := limitsTestWorkflow(t, core.LimitsConfig{
		AgentRunsPerTicket:  5,
		FixRounds:           2,
		MaxCostUSDPerTicket: 10.0,
	})
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	t.Run("under all caps starts node", func(t *testing.T) {
		facts := core.Facts{
			Task: core.TaskFacts{ID: "1", Tracker: "lme", Stage: "in-dev"},
			Run:  &core.RunFacts{AgentRuns: 2, FixRounds: 1, CostUSD: 4.5},
		}
		ev := core.Event{Key: "e1", Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "lme", ID: "1"}, At: now}
		effs, _ := core.Decide(cw, facts, ev)
		if len(effs) != 1 || effs[0].Kind != core.EffectRunStart {
			t.Fatalf("want run.start under caps, got %+v", effs)
		}
	})

	t.Run("max_cost_usd_per_ticket blocks run.start", func(t *testing.T) {
		facts := core.Facts{
			Task: core.TaskFacts{ID: "1", Tracker: "lme", Stage: "in-dev"},
			Run:  &core.RunFacts{AgentRuns: 2, CostUSD: 10.25},
		}
		ev := core.Event{Key: "e2", Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "lme", ID: "1"}, At: now}
		effs, traces := core.Decide(cw, facts, ev)
		for _, ef := range effs {
			if ef.Kind == core.EffectRunStart {
				t.Fatalf("run.start must be blocked when over cost cap: %+v", effs)
			}
		}
		if len(effs) != 2 || effs[0].Kind != "comment.upsert" || effs[1].Kind != core.EffectStageSet || effs[1].Args["value"] != "blocked" {
			t.Fatalf("want comment.upsert + stage.set(blocked), got %+v", effs)
		}
		foundTrace := false
		for _, tr := range traces {
			if tr.RuleID == "limit:max_cost_usd_per_ticket" && tr.Matched {
				foundTrace = true
			}
		}
		if !foundTrace {
			t.Fatalf("expected limit trace, got %+v", traces)
		}
	})

	t.Run("agent_runs_per_ticket blocks run.start", func(t *testing.T) {
		facts := core.Facts{
			Task: core.TaskFacts{ID: "1", Tracker: "lme", Stage: "in-dev"},
			Run:  &core.RunFacts{AgentRuns: 5, CostUSD: 1.0},
		}
		ev := core.Event{Key: "e3", Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "lme", ID: "1"}, At: now}
		effs, _ := core.Decide(cw, facts, ev)
		if len(effs) != 2 || effs[1].Kind != core.EffectStageSet || effs[1].Args["value"] != "blocked" {
			t.Fatalf("want stage.set(blocked) on agent_runs cap, got %+v", effs)
		}
	})

	t.Run("fix_rounds blocks fix node only", func(t *testing.T) {
		facts := core.Facts{
			Task: core.TaskFacts{ID: "1", Tracker: "lme", Stage: "changes-requested"},
			Run:  &core.RunFacts{AgentRuns: 3, FixRounds: 2, CostUSD: 1.0},
		}
		ev := core.Event{Key: "e4", Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "lme", ID: "1"}, At: now}
		effs, _ := core.Decide(cw, facts, ev)
		if len(effs) != 2 || effs[1].Kind != core.EffectStageSet || effs[1].Args["value"] != "blocked" {
			t.Fatalf("want stage.set(blocked) on fix_rounds cap, got %+v", effs)
		}
		// Non-fix node is not blocked by fix_rounds alone.
		facts.Task.Stage = "in-dev"
		effs, _ = core.Decide(cw, facts, ev)
		if len(effs) != 1 || effs[0].Kind != core.EffectRunStart {
			t.Fatalf("non-fix node should not be blocked by fix_rounds, got %+v", effs)
		}
	})
}

func TestEngineReadFactsPopulatesRunStatsAndFailsClosed(t *testing.T) {
	cw := limitsTestWorkflow(t, core.LimitsConfig{MaxCostUSDPerTicket: 5.0})
	tr := &obsStubTracker{task: core.TaskFacts{ID: "7", Tracker: "lme", Stage: "in-dev"}}

	eng := &core.Engine{
		Workflow: cw,
		Trackers: map[string]core.Tracker{"lme": tr},
		RunStats: &stubRunStats{usage: core.TaskUsage{AgentRuns: 3, FixRounds: 1, CostUSD: 6.25}},
		Observer: core.NopObserver{},
		Now:      time.Now,
	}
	ev := core.Event{Key: "ev1", Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "lme", ID: "7"}}
	res, err := eng.Tick(context.Background(), ev, nil, core.ProcessOpts{DryRun: true})
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if res.Facts.Run == nil || res.Facts.Run.CostUSD != 6.25 || res.Facts.Run.AgentRuns != 3 {
		t.Fatalf("want RunStats merged into Facts.Run, got %+v", res.Facts.Run)
	}
	if len(res.Effects) != 2 || res.Effects[1].Args["value"] != "blocked" {
		t.Fatalf("want cost cap to block run.start, got %+v", res.Effects)
	}

	// Fail closed when RunStats returns an error.
	eng.RunStats = &stubRunStats{err: errors.New("rest api unavailable")}
	_, err = eng.Tick(context.Background(), ev, nil, core.ProcessOpts{})
	if err == nil || !strings.Contains(err.Error(), "rest api unavailable") {
		t.Fatalf("want fail-closed error from RunStats, got %v", err)
	}
}
