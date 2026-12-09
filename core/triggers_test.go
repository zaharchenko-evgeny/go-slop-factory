package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestTriggerModuleTable(t *testing.T) {
	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:     "trig-deep",
			Webhooks: map[string]core.WebhookConfig{"ci": {APIKeyEnv: "K"}},
			Agents:   map[string]core.AgentSpec{"bot": {Harness: "shell"}},
			Environments: map[string]core.EnvironmentSpec{
				"main": {Repos: []core.RepoSpec{{Name: "app", URL: "https://git/app.git", Write: true}}},
			},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Nodes: map[string]core.NodeSpec{
				"hourly":   {Agent: "bot", Schedule: "0 * * * *", Output: "read-only"},
				"daily":    {Agent: "bot", Schedule: "30 */6 * * *", Timezone: "Europe/Berlin", Output: "read-only"},
				"hook":     {Agent: "bot", Webhook: "ci", Output: "push-to-new-branch", ResultsBranchPrefix: "air/hook"},
				"filtered": {Agent: "bot", On: []string{"pr.reviewed"}, Filters: map[string]string{"review_state": "changes_requested", "is_pr_draft": "false"}, Output: "read-only"},
				"chained":  {Agent: "bot", After: []string{"hourly"}, Output: "read-only"},
			},
		},
	}

	cw, err := core.Compile(def, nil)
	if err != nil {
		t.Fatalf("compile failed: %v", err)
	}

	facts := core.Facts{Env: core.EnvFacts{Name: "main"}}

	// B1: cron tick for hourly must ONLY start hourly, never daily; generic reconcile tick starts neither.
	effs, _ := core.Decide(cw, facts, core.Event{
		Key: "cron:main:hourly:1", Kind: core.EventScheduleTick, Environment: "main",
		Data: map[string]any{"node": "hourly"},
	})
	if len(effs) != 1 || effs[0].Args["node"] != "hourly" {
		t.Fatalf("B1: hourly tick started %+v, want only hourly", effs)
	}
	if generic, _ := core.Decide(cw, facts, core.Event{Key: "reconcile:1", Kind: core.EventScheduleTick, Environment: "main"}); len(generic) != 0 {
		t.Fatalf("B1: generic schedule.tick must not start cron-scheduled nodes off-schedule, got %+v", generic)
	}

	// B2: two distinct taskless webhook deliveries must produce distinct run.start keys.
	e1, _ := core.Decide(cw, facts, core.ParseWebhookEvent("ci", map[string]any{"n": 1}, "wh-1", time.Now()))
	e2, _ := core.Decide(cw, facts, core.ParseWebhookEvent("ci", map[string]any{"n": 2}, "wh-2", time.Now()))
	if len(e1) != 1 || len(e2) != 1 || e1[0].Key == e2[0].Key {
		t.Fatalf("B2: taskless keys collided or missing: e1=%+v e2=%+v", e1, e2)
	}

	// B5: filters must match locally (mismatch blocked, match accepted).
	miss, _ := core.Decide(cw, facts, core.Event{
		Key: "r1", Kind: "pr.reviewed", Environment: "main",
		Data: map[string]any{"review_state": "approved", "is_pr_draft": "false"},
	})
	if len(miss) != 0 {
		t.Fatalf("B5: mismatched filter still fired: %+v", miss)
	}
	hit, _ := core.Decide(cw, facts, core.Event{
		Key: "r2", Kind: "pr.reviewed", Environment: "main",
		Data: map[string]any{"review_state": "changes_requested", "is_pr_draft": "false"},
	})
	if len(hit) != 1 || hit[0].Args["node"] != "filtered" {
		t.Fatalf("B5: matching filter did not fire: %+v", hit)
	}

	// B9: after must NOT fire when upstream failed or was lost, MUST fire on normal outcomes.
	failEffs, _ := core.Decide(cw, facts, core.Event{
		Key: "f-fail", Kind: core.EventRunFinished, Environment: "main",
		Data: map[string]any{"node": "hourly", "outcome": "failed"},
	})
	if len(failEffs) != 0 {
		t.Fatalf("B9: after fired on failed outcome: %+v", failEffs)
	}
	okEffs, _ := core.Decide(cw, facts, core.Event{
		Key: "f-ok", Kind: core.EventRunFinished, Environment: "main",
		Data: map[string]any{"node": "hourly", "outcome": "done"},
	})
	if len(okEffs) != 1 || okEffs[0].Args["node"] != "chained" {
		t.Fatalf("B9: after did not fire on done outcome: %+v", okEffs)
	}

	// B3: NodeProbeEvents makes schedule, webhook, filtered, and after nodes eligible.
	for _, name := range []string{"hourly", "daily", "hook", "filtered", "chained"} {
		probes := core.NodeProbeEvents(def, "main", core.TaskRef{}, "", name)
		matched := false
		for _, p := range probes {
			for _, ef := range first(core.Decide(cw, facts, p)) {
				if ef.Kind == core.EffectRunStart && ef.Args["node"] == name {
					matched = true
				}
			}
		}
		if !matched {
			t.Errorf("B3: NodeProbeEvents did not satisfy node %q", name)
		}
	}

	// B4: invalid schedule rejected at Compile time.
	badSched := def
	badSched.Workflow.Nodes = map[string]core.NodeSpec{
		"broken": {Agent: "bot", Schedule: "interval:30m"},
	}
	if _, err := core.Compile(badSched, nil); err == nil {
		t.Fatal("B4: expected Compile error for invalid interval:30m schedule")
	}

	// B8: custom ScheduleParserSlot is consulted when registered.
	reg := core.NewRegistry()
	core.ProvideSlot(reg, core.ScheduleParserSlot, "custom", core.ScheduleParser(func(expr string, loc *time.Location) (*core.Schedule, error) {
		if !strings.HasPrefix(expr, "every:") {
			return nil, nil
		}
		return core.NewSchedule(expr, loc, func(after time.Time) time.Time { return after.Add(time.Minute) }), nil
	}))
	s, err := core.ParseSchedule(reg, "every:1m", "UTC")
	if err != nil {
		t.Fatalf("ParseSchedule slot: %v", err)
	}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if !s.Next(t0).Equal(t0.Add(time.Minute)) {
		t.Fatalf("slot Next = %v", s.Next(t0))
	}

	// B7: RunBranch and RunBranchForRun honor push-to-new-branch results_branch_prefix.
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := eng.RunBranch("main", "hook", core.TaskFacts{ID: "T-1", Title: "Add API"}); got != "air/hook/t-1-add-api" {
		t.Fatalf("B7: RunBranch = %q, want air/hook/t-1-add-api", got)
	}
	if got := eng.RunBranchForRun("main", "hook", core.TaskFacts{}, "run-42"); got != "air/hook/run-42" {
		t.Fatalf("B7: taskless RunBranchForRun = %q, want air/hook/run-42", got)
	}
}

func first(effs []core.Effect, _ []core.RuleTrace) []core.Effect { return effs }

func TestMatchFiltersDispatchesToDomainFilter(t *testing.T) {
	reg := core.NewRegistry()
	reg.RegisterDomain(core.Domain{Name: "d", Filter: func(key, want string, _ core.Event, facts core.Facts) (bool, bool) {
		if key != "owned" {
			return false, false
		}
		return facts.Task.Stage == want, true
	}})
	cw, err := core.Compile(core.Definition{Factory: core.FactoryConfig{Name: "f"}}, reg)
	if err != nil {
		t.Fatal(err)
	}
	facts := core.Facts{Task: core.TaskFacts{Stage: "s1"}}
	ev := core.Event{Data: map[string]any{"owned": "s2", "other": 7}}
	for _, tc := range []struct {
		filters map[string]string
		want    bool
	}{
		{map[string]string{"owned": "s1"}, true},  // the domain reads facts and ignores ev.Data
		{map[string]string{"owned": "s2"}, false}, // the domain's answer is final
		{map[string]string{"other": "7"}, true},   // unowned key: exact ev.Data match
		{map[string]string{"other": "8"}, false},
		{map[string]string{"missing": "x"}, false},
		{map[string]string{"missing": ""}, true}, // empty wants are skipped
	} {
		if got := core.MatchFilters(cw, tc.filters, ev, facts); got != tc.want {
			t.Errorf("MatchFilters(%v) = %v, want %v", tc.filters, got, tc.want)
		}
	}
}
