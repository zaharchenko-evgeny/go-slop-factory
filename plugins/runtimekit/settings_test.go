package runtimekit

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestNodeSettingsInheritanceOrder(t *testing.T) {
	def := core.Definition{
		Factory: Set(core.FactoryConfig{Environments: map[string]core.EnvironmentSpec{"main": {Settings: map[string]any{"a": "env", "c": "env"}}}}, Declared{Defaults: DefaultsConfig{Settings: map[string]any{"a": "def", "b": "def"}}, Roles: map[string]RoleSpec{"dev": {Settings: map[string]any{"a": "role"}}}, Agents: map[string]AgentSpec{"opus": {Role: "dev", Settings: map[string]any{"a": "agent"}}}}),
		Workflow: core.WorkflowConfig{
			Settings: core.WorkflowSettings{Extra: map[string]any{"a": "wf"}},
			Nodes:    map[string]core.NodeSpec{"impl": {Agent: "opus", Settings: map[string]any{"a": "node"}}},
		},
	}
	settings := NodeSettings(def, "main", "impl")
	if settings["a"] != "node" || settings["b"] != "def" || settings["c"] != "env" {
		t.Fatalf("NodeSettings = %+v", settings)
	}
	if got := MergeSettings(map[string]any{"a": 1, "b": 2}, map[string]any{"a": nil}); len(got) != 1 || got["b"] != 2 {
		t.Fatalf("MergeSettings with nil clear = %+v", got)
	}
}
