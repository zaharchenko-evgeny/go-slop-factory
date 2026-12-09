package vcs_test

import (
	"context"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// The values match what core's env.ci_mode reported before the ci key moved to this kit.
func TestCIModeReachesRulesAsPRCIMode(t *testing.T) {
	cases := []struct{ name, ci, want string }{
		{"checks listed", "ci: { checks: [build, test], workflow: ci.yml }", "checks"},
		{"workflow set", "ci: { workflow: ci.yml }", "workflow"},
		{"neither", "", "none"},
		{"explicit mode", "ci: { mode: workflow, checks: [build] }", "workflow"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var env core.EnvironmentSpec
			if err := yaml.Unmarshal([]byte("tracker: tr\nvcs: gh\nrepos: [{ name: app, url: u, write: true }]\n"+c.ci), &env); err != nil {
				t.Fatal(err)
			}
			if got, err := vcs.CIMode(env); err != nil || got != c.want {
				t.Fatalf("CIMode = %q, %v; want %q", got, err, c.want)
			}

			reg := core.NewRegistry()
			if err := reg.Register(vcs.Plugin()); err != nil {
				t.Fatal(err)
			}
			ft := &fakeTracker{name: "tr", task: core.TaskFacts{ID: "T-1", Tracker: "tr", Stage: "in-review"}}
			pr := &vcs.PRFacts{Number: 1, Repo: "app", Head: "h"}
			reg.RegisterTracker("fake-tr", func(string, core.ProviderConfig) (core.Tracker, error) { return ft, nil })
			vcs.RegisterAdapter(reg, "fake-vcs", func(string, vcs.Config) (vcs.VCS, error) { return &fakeVCS{name: "gh", pr: pr}, nil })
			def := core.Definition{
				Factory: core.FactoryConfig{
					Name:         "test",
					Trackers:     map[string]core.ProviderConfig{"tr": {Adapter: "fake-tr"}},
					Config:       map[string]any{"vcs": map[string]core.ProviderConfig{"gh": {Adapter: "fake-vcs"}}},
					Environments: map[string]core.EnvironmentSpec{"main": env},
				},
				Workflow: core.WorkflowConfig{
					Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-review": {Node: "rev", Timeout: "10m"}}},
					Rules: []core.RawRule{{
						ID: "mode", On: []string{core.EventStageChanged},
						When: `pr.ci_mode == "` + c.want + `"`,
						Do:   []map[string]any{{"stage.set": "done"}},
					}},
				},
			}
			cw, err := core.Compile(def, reg)
			if err != nil {
				t.Fatal(err)
			}
			eng, err := core.NewEngine(cw, reg, core.EngineOptions{})
			if err != nil {
				t.Fatal(err)
			}
			ev := core.Event{Key: "e", Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "tr", ID: "T-1"}}
			facts, err := eng.ReadFacts(context.Background(), "main", ev.Task, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := vcs.PRFromFacts(facts); got == nil || got.CIMode != c.want {
				t.Fatalf("pr facts = %+v, want ci_mode %q", got, c.want)
			}
			if pr.CIMode != "" {
				t.Fatal("the adapter's PRFacts was changed")
			}
			if effs, _ := core.Decide(cw, facts, ev); len(effs) != 1 {
				t.Fatalf("rule on pr.ci_mode did not fire: %+v", effs)
			}
		})
	}
}

func TestInvalidCIFailsValidation(t *testing.T) {
	for _, raw := range []string{"ci: fast\n", "ci:\n  mode: invalid\n"} {
		var env core.EnvironmentSpec
		if err := yaml.Unmarshal([]byte(raw), &env); err != nil {
			t.Fatal(err)
		}
		reg := core.NewRegistry()
		if err := reg.Register(vcs.Plugin()); err != nil {
			t.Fatal(err)
		}
		cw, err := core.Compile(core.Definition{Factory: core.FactoryConfig{Name: "t", Environments: map[string]core.EnvironmentSpec{"main": env}}}, reg)
		if err != nil {
			t.Fatal(err)
		}
		if errs := core.ValidateAgainstRegistry(cw, reg, ""); len(errs) == 0 {
			t.Fatalf("%q: want an invalid ci error", raw)
		}
	}
}
