package sqlite

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func finishRun(t *testing.T, j *Journal, rec runtimekit.RunRecord, state core.RunState, outcome, note string, usage core.RunUsage) {
	t.Helper()
	ctx := context.Background()
	if ok, err := j.ClaimRun(ctx, rec); !ok || err != nil {
		t.Fatalf("ClaimRun %s: ok=%v err=%v", rec.RunID, ok, err)
	}
	if usage != (core.RunUsage{}) {
		if err := j.RecordRunUsage(ctx, rec.RunID, usage); err != nil {
			t.Fatalf("RecordRunUsage %s: %v", rec.RunID, err)
		}
	}
	if err := j.FinishRun(ctx, rec.RunID, state, outcome, note); err != nil {
		t.Fatalf("FinishRun %s: %v", rec.RunID, err)
	}
}

func lostLaunchRun(id int, node string) runtimekit.RunRecord {
	return runtimekit.RunRecord{
		RunID:       core.RunID(fmt.Sprintf("lost-%s-%d", node, id)),
		Environment: "main",
		Tracker:     "gh",
		TaskID:      "42",
		Stage:       "in-dev",
		Node:        node,
	}
}

// A launch that fails before an agent starts must not consume the task's agent-run or fix-round budget.
func TestTaskUsageSkipsLostRuns(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()

	for i := range 6 {
		finishRun(t, j, lostLaunchRun(i, "implement"), core.RunStateLost, "lost", "infrastructure launch failed: docker build", core.RunUsage{})
		finishRun(t, j, lostLaunchRun(i, "fix"), core.RunStateLost, "lost", "infrastructure launch failed: docker build", core.RunUsage{})
	}
	finishRun(t, j, runtimekit.RunRecord{
		RunID: "ok-implement", Environment: "main", Tracker: "gh", TaskID: "42", Stage: "in-dev", Node: "implement",
	}, core.RunStateSucceeded, "done", "", core.RunUsage{InputTokens: 100, OutputTokens: 10, CostUSD: 0.5})
	for i := range 2 {
		finishRun(t, j, runtimekit.RunRecord{
			RunID: core.RunID(fmt.Sprintf("ok-fix-%d", i)), Environment: "main", Tracker: "gh", TaskID: "42", Stage: "changes-requested", Node: "fix",
		}, core.RunStateSucceeded, "done", "", core.RunUsage{InputTokens: 20, OutputTokens: 2, CostUSD: 0.25})
	}

	tu, err := j.TaskUsage(ctx, "main", core.TaskRef{Tracker: "gh", ID: "42"}, []string{"fix"})
	if err != nil {
		t.Fatalf("TaskUsage: %v", err)
	}
	if tu.AgentRuns != 3 || tu.FixRounds != 2 {
		t.Fatalf("lost runs counted: %+v, want agent_runs=3 fix_rounds=2", tu)
	}
	if tu.TokensIn != 140 || tu.TokensOut != 14 || tu.CostUSD != 1.0 {
		t.Fatalf("real usage lost: %+v", tu)
	}
}

// A run that reached an agent and was later lost keeps its spend even though it no longer counts as an agent run.
func TestTaskUsageKeepsLostRunUsage(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()

	finishRun(t, j, lostLaunchRun(1, "implement"), core.RunStateLost, "lost", "agent process vanished", core.RunUsage{InputTokens: 500, OutputTokens: 100, CostUSD: 0.75})
	finishRun(t, j, runtimekit.RunRecord{
		RunID: "ok-implement", Environment: "main", Tracker: "gh", TaskID: "42", Stage: "in-dev", Node: "implement",
	}, core.RunStateSucceeded, "done", "", core.RunUsage{InputTokens: 100, OutputTokens: 10, CostUSD: 0.25})

	tu, err := j.TaskUsage(ctx, "main", core.TaskRef{Tracker: "gh", ID: "42"}, []string{"fix"})
	if err != nil {
		t.Fatalf("TaskUsage: %v", err)
	}
	if tu.AgentRuns != 1 || tu.FixRounds != 0 {
		t.Fatalf("lost run counted: %+v, want agent_runs=1 fix_rounds=0", tu)
	}
	if tu.TokensIn != 600 || tu.TokensOut != 110 || tu.CostUSD != 1.0 {
		t.Fatalf("lost run usage dropped: %+v", tu)
	}
}

// A limit reset moves the usage window without deleting the runs that came before it.
func TestTaskUsageRespectsResetWatermark(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()
	ref := core.TaskRef{Tracker: "gh", ID: "42"}
	resetAt := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)

	run := func(id, node string, at time.Time, usage core.RunUsage) {
		finishRun(t, j, runtimekit.RunRecord{
			RunID: core.RunID(id), Environment: "main", Tracker: ref.Tracker, TaskID: ref.ID, Stage: "in-dev", Node: node, StartedAt: at,
		}, core.RunStateSucceeded, "done", "", usage)
	}
	run("before-implement", "implement", resetAt.Add(-time.Hour), core.RunUsage{InputTokens: 100, OutputTokens: 10, CostUSD: 0.5})
	run("before-fix", "fix", resetAt.Add(-30*time.Minute), core.RunUsage{InputTokens: 50, OutputTokens: 5, CostUSD: 0.25})
	run("at-boundary", "implement", resetAt, core.RunUsage{InputTokens: 999, OutputTokens: 99, CostUSD: 9.99})
	run("after-implement", "implement", resetAt.Add(time.Minute), core.RunUsage{InputTokens: 200, OutputTokens: 20, CostUSD: 1.0})
	run("after-fix", "fix", resetAt.Add(2*time.Minute), core.RunUsage{InputTokens: 20, OutputTokens: 2, CostUSD: 0.1})

	if err := j.ResetTaskLimits(ctx, "main", ref, resetAt, "human grant"); err != nil {
		t.Fatalf("ResetTaskLimits: %v", err)
	}
	tu, err := j.TaskUsage(ctx, "main", ref, []string{"fix"})
	if err != nil {
		t.Fatalf("TaskUsage: %v", err)
	}
	if tu.AgentRuns != 2 || tu.FixRounds != 1 {
		t.Fatalf("reset window counted before-boundary runs: %+v, want agent_runs=2 fix_rounds=1", tu)
	}
	if tu.TokensIn != 220 || tu.TokensOut != 22 || tu.CostUSD != 1.1 {
		t.Fatalf("reset window tokens/spend = %+v, want tokens_in=220 tokens_out=22 cost_usd=1.1", tu)
	}

	runs, err := j.ListRuns(ctx, 0)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 5 {
		t.Fatalf("reset deleted run history: got %d runs, want 5", len(runs))
	}
	if _, err := j.GetRun(ctx, "before-implement"); err != nil {
		t.Fatalf("run before the reset is gone: %v", err)
	}
}

// A reset for one environment leaves another environment's usage window alone.
func TestTaskUsageResetScopesByEnvironment(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()
	ref := core.TaskRef{Tracker: "gh", ID: "42"}
	resetAt := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	finishRun(t, j, runtimekit.RunRecord{
		RunID: "main-run", Environment: "main", Tracker: ref.Tracker, TaskID: ref.ID, Stage: "in-dev", Node: "implement", StartedAt: resetAt.Add(-time.Hour),
	}, core.RunStateSucceeded, "done", "", core.RunUsage{CostUSD: 0.4})

	if err := j.ResetTaskLimits(ctx, "other", ref, resetAt, "other env"); err != nil {
		t.Fatalf("ResetTaskLimits: %v", err)
	}
	tu, err := j.TaskUsage(ctx, "main", ref, nil)
	if err != nil {
		t.Fatalf("TaskUsage: %v", err)
	}
	if tu.AgentRuns != 1 || tu.CostUSD != 0.4 {
		t.Fatalf("reset for another environment changed main usage: %+v", tu)
	}
}

// limitsWorkflow compiles a workflow whose repair node is capped by limits.
func limitsWorkflow(t *testing.T, limits core.LimitsConfig) *core.CompiledWorkflow {
	t.Helper()
	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:         "task-usage",
			Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "gh"}},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final: []string{"done", "blocked"},
				Working: map[string]core.WorkingStageSpec{
					"changes-requested": {Node: "repair", Timeout: "30m"},
				},
			},
			Settings: core.WorkflowSettings{Limits: limits},
			Nodes: map[string]core.NodeSpec{
				"repair": {
					Agent: "dev",
					On:    []string{core.EventStageChanged},
					When:  `task.stage == "changes-requested"`,
					Outcomes: map[string]core.OutcomeSpec{
						"done": {Do: []map[string]any{{"stage.set": "done"}}},
					},
				},
			},
		},
	}
	cw, err := core.Compile(def, core.NewRegistry())
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return cw
}

func assertStartsUnderLostRuns(t *testing.T, limits core.LimitsConfig, usage core.TaskUsage) {
	t.Helper()
	cw := limitsWorkflow(t, limits)
	facts := core.Facts{
		Task: core.TaskFacts{ID: "42", Tracker: "gh", Stage: "changes-requested"},
		Run:  &core.RunFacts{AgentRuns: usage.AgentRuns, FixRounds: usage.FixRounds, CostUSD: usage.CostUSD},
	}
	ev := core.Event{Key: "stage-1", Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "gh", ID: "42"}}
	effects, traces := core.Decide(cw, facts, ev)
	started := false
	for _, eff := range effects {
		if eff.Kind == core.EffectRunStart {
			started = true
		}
		if eff.Kind == core.EffectStageSet && eff.Args["value"] == "blocked" {
			t.Fatalf("lost runs moved the task to blocked: %+v", effects)
		}
	}
	if !started {
		t.Fatalf("lost runs blocked run.start: effects=%+v traces=%+v", effects, traces)
	}
	for _, tr := range traces {
		if strings.HasPrefix(tr.RuleID, "limit:") || strings.Contains(tr.Reason, "limit exceeded") {
			t.Fatalf("limit fired from lost runs: %+v", tr)
		}
	}
}

// Failed infrastructure launches must not reach the agent_runs or fix_rounds caps.
func TestTaskUsageLostRunsDoNotTriggerLimits(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()

	for i := range 6 {
		finishRun(t, j, lostLaunchRun(i, "repair"), core.RunStateLost, "lost", "infrastructure launch failed: docker build", core.RunUsage{})
	}
	usage, err := j.TaskUsage(ctx, "main", core.TaskRef{Tracker: "gh", ID: "42"}, []string{"repair"})
	if err != nil {
		t.Fatalf("TaskUsage: %v", err)
	}
	if usage.AgentRuns != 0 || usage.FixRounds != 0 {
		t.Fatalf("lost runs counted: %+v", usage)
	}

	t.Run("agent_runs", func(t *testing.T) {
		assertStartsUnderLostRuns(t, core.LimitsConfig{
			AgentRunsPerTicket: 5,
			OnExceeded:         []map[string]any{{"stage.set": "blocked"}},
		}, usage)
	})
	t.Run("fix_rounds", func(t *testing.T) {
		assertStartsUnderLostRuns(t, core.LimitsConfig{
			AgentRunsPerTicket: 100,
			FixRounds:          2,
			FixNodes:           []string{"repair"},
			OnExceeded:         []map[string]any{{"stage.set": "blocked"}},
		}, usage)
	})
}
