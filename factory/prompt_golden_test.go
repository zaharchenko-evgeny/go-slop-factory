package selfdeliver_test

import (
	"path/filepath"
	"sort"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// TestRolePromptGolden pins the identity every repo role loads with, the same on every surface, and
// checks that each role but the operator runs in some node of the workflow.
func TestRolePromptGolden(t *testing.T) {
	def, _ := load(t)
	rk := runtimekit.Config(def)
	seenRoles := map[string]bool{}
	for _, node := range sortedKeys(def.Workflow.Nodes) {
		if agent, _ := rk.AgentRole(def.Workflow.Nodes[node].Agent); agent.Role != "" {
			seenRoles[agent.Role] = true
		}
	}
	for _, role := range sortedKeys(rk.Roles) {
		if !seenRoles[role] && role != runtimekit.RoleOperator {
			t.Errorf("role %q runs in no node of the workflow", role)
		}
		prompt, err := runtimekit.LoadRolePrompt(def, role)
		if err != nil {
			t.Fatalf("load role %s: %v", role, err)
		}
		checkGolden(t, filepath.Join("testdata", "prompt", role+".md"), []byte(prompt))
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
