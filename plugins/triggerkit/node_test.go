package triggerkit

import (
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func registry(t *testing.T) *core.Registry {
	t.Helper()
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{Plugin(), vcs.Plugin()} { // vcs owns the output key the fixtures set
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

func first(effs []core.Effect, _ []core.RuleTrace) []core.Effect { return effs }

func TestTriggerModuleTable(t *testing.T) {
	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:   "trig-deep",
			Config: map[string]any{"webhooks": map[string]any{"ci": map[string]any{"api_key_env": "K"}}},
			Agents: map[string]core.AgentSpec{"bot": {Harness: "shell"}},
			Environments: map[string]core.EnvironmentSpec{
				"main": {Repos: []core.RepoSpec{{Name: "app", URL: "https://git/app.git", Write: true}}},
			},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Nodes: map[string]core.NodeSpec{
				"hourly":   {Agent: "bot", Config: map[string]any{"schedule": "0 * * * *", "output": "read-only"}},
				"daily":    {Agent: "bot", Config: map[string]any{"schedule": "30 */6 * * *", "timezone": "Europe/Berlin", "output": "read-only"}},
				"hook":     {Agent: "bot", Config: map[string]any{"webhook": "ci", "output": "push-to-new-branch", "results_branch_prefix": "air/hook"}},
				"filtered": {Agent: "bot", On: []string{"pr.reviewed"}, Filters: map[string]string{"review_state": "changes_requested", "is_pr_draft": "false"}, Config: map[string]any{"output": "read-only"}},
				"chained":  {Agent: "bot", After: []string{"hourly"}, Config: map[string]any{"output": "read-only"}},
			},
		},
	}

	cw, err := core.Compile(def, registry(t))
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
	e1, _ := core.Decide(cw, facts, ParseWebhookEvent("ci", map[string]any{"n": 1}, "wh-1", time.Now()))
	e2, _ := core.Decide(cw, facts, ParseWebhookEvent("ci", map[string]any{"n": 2}, "wh-2", time.Now()))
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
		probes := core.NodeProbeEvents(cw, "main", core.TaskRef{}, "", name)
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
		"broken": {Agent: "bot", Config: map[string]any{"schedule": "interval:30m"}},
	}
	if _, err := core.Compile(badSched, registry(t)); err == nil {
		t.Fatal("B4: expected Compile error for invalid interval:30m schedule")
	}
}

func TestNodeKeysAreValidatedAtCompile(t *testing.T) {
	def := func(node core.NodeSpec) core.Definition {
		node.Agent = "bot"
		return core.Definition{
			Factory: core.FactoryConfig{
				Name:   "keys",
				Config: map[string]any{"webhooks": map[string]any{"ci": map[string]any{}}},
				Agents: map[string]core.AgentSpec{"bot": {Harness: "shell"}},
				Environments: map[string]core.EnvironmentSpec{
					"main": {Repos: []core.RepoSpec{{Name: "app", URL: "https://git/app.git", Write: true}}},
				},
			},
			Workflow: core.WorkflowConfig{
				Stages: core.StagesConfig{Final: []string{"done"}},
				Nodes:  map[string]core.NodeSpec{"n": node},
			},
		}
	}
	for _, tc := range []struct {
		name string
		cfg  map[string]any
		want string // empty: compiles
	}{
		{"webhook", map[string]any{"webhook": "ci"}, ""},
		{"timezone with schedule", map[string]any{"schedule": "0 9 * * *", "timezone": "Europe/Berlin"}, ""},
		{"unknown webhook", map[string]any{"webhook": "missing"}, `node "n": unknown webhook "missing"`},
		{"bad timezone", map[string]any{"schedule": "0 9 * * *", "timezone": "Mars/Olympus"}, `node "n": schedule "0 9 * * *": invalid timezone "Mars/Olympus"`},
		{"timezone alone", map[string]any{"timezone": "Mars/Olympus"}, `node "n": invalid timezone "Mars/Olympus"`},
		{"bad schedule", map[string]any{"schedule": "nope"}, `node "n": schedule "nope": cron needs 5 fields, got 1`},
	} {
		_, err := core.Compile(def(core.NodeSpec{Config: tc.cfg}), registry(t))
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
	// Without the kit the keys are not claimed.
	if _, err := core.Compile(def(core.NodeSpec{Config: map[string]any{"schedule": "0 * * * *"}}), core.NewRegistry()); err == nil {
		t.Error("schedule compiled without the triggers domain")
	}
}
