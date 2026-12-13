package runtimekit

import (
	"slices"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// envDef pins two environments whose nodes split by role, plus a standalone role.
func envDef() core.Definition {
	return core.Definition{
		Factory: Set(core.FactoryConfig{
			Environments: map[string]core.EnvironmentSpec{
				"main":  {Roles: []string{"mate"}, Tools: []string{"envtool"}},
				"other": {},
			},
		}, Declared{
			Defaults: DefaultsConfig{Tools: []string{"base"}},
			Tools: map[string]ToolSpec{
				"base":    {},
				"envtool": {},
				"roledev": {},
				"revtool": {},
				"mate":    {},
				"solo":    {},
				"unused":  {},
			},
			Roles: map[string]RoleSpec{
				"dev":      {Tools: []string{"roledev"}},
				"reviewer": {Tools: []string{"revtool"}},
				"mate":     {Tools: []string{"mate"}},
				"solo":     {Tools: []string{"solo"}},
			},
			Agents: map[string]AgentSpec{
				"dev":      {Role: "dev"},
				"reviewer": {Role: "reviewer"},
				"human":    {Harness: HarnessHuman},
			},
		}),
		Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{
			"implement": {Agent: "dev"},
			"review":    {Agent: "reviewer", Environments: []string{"main"}},
			"human":     {Agent: "human"},
		}},
	}
}

func TestEnvRolesFollowNodesAndStandaloneRoles(t *testing.T) {
	def := envDef()
	if got, want := EnvRoles(def, "main"), []string{"dev", "mate", "reviewer"}; !slices.Equal(got, want) {
		t.Fatalf("roles of main = %v, want %v", got, want)
	}
	// The review node runs only in main, and the human agent declares no role.
	if got, want := EnvRoles(def, "other"), []string{"dev"}; !slices.Equal(got, want) {
		t.Fatalf("roles of other = %v, want %v", got, want)
	}
	if got := EnvRoles(def, "missing"); len(got) != 0 {
		t.Fatalf("roles of an unknown environment = %v, want none", got)
	}
}

func TestEnvToolsUnionDefaultsEnvironmentAndRoles(t *testing.T) {
	def := envDef()
	names := func(env string) []string {
		var out []string
		for _, tl := range EnvTools(def, env) {
			out = append(out, tl.Name)
		}
		return out
	}
	if got, want := names("main"), []string{"base", "envtool", "roledev", "mate", "revtool"}; !slices.Equal(got, want) {
		t.Fatalf("tools of main = %v, want %v", got, want)
	}
	// "review" runs only in main, and "unused" belongs to no role, so neither comes in.
	if got, want := names("other"), []string{"base", "roledev"}; !slices.Equal(got, want) {
		t.Fatalf("tools of other = %v, want %v", got, want)
	}
}
