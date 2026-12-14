package runtimekit

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// TestChangingOnlyRoleChangesGuidanceAndKeepsProcessAccessUnchanged proves that roles carry only
// identity and guidance: swapping an agent's role changes its prompt and skills while leaving its
// resolved tools, MCPs, and process env identical.
func TestChangingOnlyRoleChangesGuidanceAndKeepsProcessAccessUnchanged(t *testing.T) {
	declared := Declared{
		Defaults: DefaultsConfig{
			Skills: []string{"shared"},
			Tools:  []string{"basetool"},
			MCPs:   []string{"default-mcp"},
			Env:    map[string]EnvVarSpec{"BASE_VAR": {Value: "from-defaults"}, "SHARED_VAR": {Value: "from-defaults"}},
		},
		Skills: map[string]SkillSpec{
			"shared":      {Path: "skills/shared"},
			"tdd":         {Path: "skills/tdd"},
			"code-review": {Path: "skills/code-review"},
		},
		Tools: map[string]ToolSpec{
			"basetool":  {Script: "base.sh"},
			"envtool":   {Script: "env.sh"},
			"agenttool": {Script: "agent.sh"},
		},
		MCPs: map[string]MCPSpec{
			"default-mcp": {Local: &LocalMCPBinding{URL: "https://default.example/mcp"}},
			"env-mcp":     {Local: &LocalMCPBinding{URL: "https://env.example/mcp"}},
			"agent-mcp":   {Local: &LocalMCPBinding{Command: "npx", Args: []string{"agent-mcp"}}},
		},
		Roles: map[string]RoleSpec{
			"developer": {Description: "Builds features", Prompt: "roles/developer/role.md", Skills: []string{"tdd"}},
			"reviewer":  {Description: "Reviews changes", Prompt: "roles/reviewer/role.md", Skills: []string{"code-review"}},
		},
		Agents: map[string]AgentSpec{
			"worker": {
				Role:    "developer",
				Harness: "fake",
				Tools:   []string{"agenttool"},
				MCPs:    []string{"agent-mcp"},
				Env:     map[string]EnvVarSpec{"AGENT_VAR": {Value: "from-agent"}, "SHARED_VAR": {Value: "from-agent"}},
			},
		},
	}

	_, def := teamDefinition(t, false, declared)
	def.Factory.Environments = map[string]core.EnvironmentSpec{
		"main": {
			Tools: []string{"envtool"},
			Config: map[string]any{
				"mcps": []string{"env-mcp"},
				"env":  map[string]any{"ENV_VAR": map[string]any{"value": "from-env"}},
			},
		},
	}
	def.Workflow.Nodes = map[string]core.NodeSpec{"work": {Agent: "worker"}}
	write(t, def.Dir, "roles/developer/role.md", "You are the developer.\n")
	write(t, def.Dir, "roles/reviewer/role.md", "You are the reviewer.\n")
	reg := resolveRegistry(t, toolAgent{pkg: "@example/cli@1.0.0"})

	snapshot := func(d core.Definition) (Resolved, string, map[string]LocalMCPBinding, map[string]EnvVarSpec) {
		t.Helper()
		res, err := Resolve(t.Context(), d, reg, ResolveInput{Environment: "main", Node: "work", Executor: "host"})
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		prompt, err := RenderRolePrompt(d, res.Role, nil)
		if err != nil {
			t.Fatalf("RenderRolePrompt(%q): %v", res.Role, err)
		}
		mcps, err := ResolveLocalMCPs(d, "main", res.Agent, func(string) string { return "" })
		if err != nil {
			t.Fatalf("ResolveLocalMCPs: %v", err)
		}
		envSpecs, err := EnvSpecs(d, "main", res.Agent)
		if err != nil {
			t.Fatalf("EnvSpecs: %v", err)
		}
		return res, prompt, mcps, envSpecs
	}

	before, promptBefore, mcpsBefore, envBefore := snapshot(def)

	// Change ONLY the agent's role.
	rk := Config(def)
	ag := rk.Agents["worker"]
	ag.Role = "reviewer"
	rk.Agents["worker"] = ag
	def.Factory = Set(def.Factory, rk)

	after, promptAfter, mcpsAfter, envAfter := snapshot(def)

	// Guidance must change with the role.
	if before.Role != "developer" || after.Role != "reviewer" {
		t.Fatalf("roles = %q -> %q, want developer -> reviewer", before.Role, after.Role)
	}
	if !slices.Equal(before.Skills, []string{"shared", "tdd"}) || !slices.Equal(after.Skills, []string{"shared", "code-review"}) {
		t.Fatalf("skills = %v -> %v", before.Skills, after.Skills)
	}
	if promptBefore == promptAfter || !strings.Contains(promptBefore, "developer") || !strings.Contains(promptAfter, "reviewer") {
		t.Fatalf("prompts did not change with role: %q -> %q", promptBefore, promptAfter)
	}

	// Process access (tools, MCPs, env) must be completely unchanged.
	wantTools := []string{"basetool", "envtool", "agenttool", "fake"}
	if !slices.Equal(toolNames(before.Tools), wantTools) || !reflect.DeepEqual(before.Tools, after.Tools) {
		t.Fatalf("tools changed across role swap: %v -> %v", toolNames(before.Tools), toolNames(after.Tools))
	}
	if len(mcpsBefore) != 3 || !reflect.DeepEqual(mcpsBefore, mcpsAfter) {
		t.Fatalf("mcps changed across role swap: %+v -> %+v", mcpsBefore, mcpsAfter)
	}
	wantEnv := map[string]EnvVarSpec{
		"BASE_VAR":   {Value: "from-defaults"},
		"ENV_VAR":    {Value: "from-env"},
		"AGENT_VAR":  {Value: "from-agent"},
		"SHARED_VAR": {Value: "from-agent"},
	}
	if !reflect.DeepEqual(envBefore, wantEnv) || !reflect.DeepEqual(envBefore, envAfter) {
		t.Fatalf("env changed across role swap: %+v -> %+v", envBefore, envAfter)
	}
}

func TestRolesRejectRuntimeAccessWithMigrationError(t *testing.T) {
	reg := resolveRegistry(t, stubAgent{name: "fake"})

	cases := map[string]string{
		"tools": "tools: [lint]",
		"mcps":  "mcps: [gh]",
		"env":   "env: {API_KEY: {required: true}}",
	}
	for key, line := range cases {
		t.Run(key, func(t *testing.T) {
			raw := "name: demo\nroles:\n  dev:\n    description: Builds\n    " + line + "\nagents:\n  dev: {role: dev, harness: fake}\n"
			var fc core.FactoryConfig
			if err := yaml.Unmarshal([]byte(raw), &fc); err != nil {
				t.Fatalf("yaml.Unmarshal FactoryConfig: %v", err)
			}
			def := core.Definition{
				Factory:  fc,
				Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"implement": {Agent: "dev"}}},
			}

			err := Check(def)
			if err == nil {
				t.Fatalf("Check accepted roles.dev.%s", key)
			}
			for _, want := range []string{"roles.dev." + key, "agents.<name>", "environments.<name>", "defaults"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Check error %q lacks %q", err.Error(), want)
				}
			}

			if _, cerr := core.Compile(def, reg); cerr == nil || !strings.Contains(cerr.Error(), "roles.dev."+key) {
				t.Fatalf("Compile error = %v, want migration error for roles.dev.%s", cerr, key)
			}

			// Direct YAML unmarshaling into RoleSpec must also refuse the moved key.
			var rs RoleSpec
			if uerr := yaml.Unmarshal([]byte("description: Builds\n"+line+"\n"), &rs); uerr == nil || !strings.Contains(uerr.Error(), key) {
				t.Fatalf("RoleSpec yaml.Unmarshal error = %v, want error naming %q", uerr, key)
			}
		})
	}
}

func TestValidateChecksRuntimeAccessOnAgentsAndEnvironments(t *testing.T) {
	reg := resolveRegistry(t, stubAgent{name: "fake"})
	reg.RegisterSurface("s", func(string, core.SurfaceConfig, *core.Registry) (core.Surface, error) {
		return stubRuntimeSurface{iso: "host"}, nil
	})
	def := core.Definition{
		Factory: Set(core.FactoryConfig{
			Name:     "demo",
			Surfaces: map[string]core.SurfaceConfig{"s": {Type: "s"}},
			Environments: map[string]core.EnvironmentSpec{
				"main": {
					Tools: []string{"missing-env-tool"},
					Config: map[string]any{
						"mcps": []string{"missing-env-mcp"},
						"env":  map[string]any{"E": map[string]any{"provided_by": "bogus"}},
					},
				},
			},
		}, Declared{
			Roles: map[string]RoleSpec{"dev": {}},
			Agents: map[string]AgentSpec{
				"dev": {
					Role:    "dev",
					Harness: "fake",
					Tools:   []string{"missing-agent-tool"},
					MCPs:    []string{"missing-agent-mcp"},
					Env:     map[string]EnvVarSpec{"A": {ProvidedBy: "bogus"}},
				},
			},
		}),
		Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"implement": {Agent: "dev"}}},
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	errs := core.ValidateAgainstRegistry(cw, reg, "s")
	joined := make([]string, len(errs))
	for i, e := range errs {
		joined[i] = e.Error()
	}
	all := strings.Join(joined, "\n")
	for _, want := range []string{
		`environment "main": unknown tool "missing-env-tool"`,
		`environment "main": unknown mcp "missing-env-mcp"`,
		`environment "main" env var "E": unknown provided_by "bogus"`,
		`agent "dev": unknown tool "missing-agent-tool"`,
		`agent "dev": unknown mcp "missing-agent-mcp"`,
		`agent "dev" env var "A": unknown provided_by "bogus"`,
	} {
		if !strings.Contains(all, want) {
			t.Errorf("validation errors lack %q:\n%s", want, all)
		}
	}
}
