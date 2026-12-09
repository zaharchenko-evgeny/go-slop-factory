package selfdeliver_test

import (
	"path/filepath"
	"sort"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// promptFixture is the facts both surfaces render role prompts from. The ask fact namespace is set on
// purpose: a prompt must show the ask policy, never the ask fact.
func promptFixture(env string) core.Facts {
	tf := core.TaskFacts{ID: "42", Tracker: "issues", Title: "Fix login redirect", Stage: "ready",
		URL: "https://github.com/example/repo/issues/42"}
	trackerkit.SetTaskData(&tf, trackerkit.TaskInfo{Body: "Users land on /login after the redirect.", Labels: []string{"bug", "ready"}})
	f := core.Facts{Task: tf, Env: core.EnvFacts{Name: env}}
	vcs.SetPRFacts(&f, &vcs.PRFacts{Number: 7, Repo: "go-slop-factory", Branch: "factory/42-fix-login", Head: "abc123", Base: "main", CI: "green"})
	f.SetNamespace("ask", map[string]any{"notified": true, "question_id": "q-1", "asked_at": "2026-12-09T10:00:00Z",
		"channels": []string{"issues"}, "node": "developer"})
	return f
}

// localPromptData is the prompt data the local surface passes to RenderRolePrompt, with fixed workspace values.
func localPromptData(def core.Definition, cw *core.CompiledWorkflow, env, node string, facts core.Facts) map[string]any {
	envSpec := def.Factory.Environments[env]
	repoNames := make([]string, 0, len(envSpec.Repos))
	for _, r := range envSpec.Repos {
		repoNames = append(repoNames, r.Name)
	}
	return runtimekit.PromptData(def, cw, env, node, facts, map[string]any{
		"ask": askkit.PromptEntry(def, env, node, "local"), "branch": "arch/fixture-" + node, "run_id": "run-fixture",
		"repos": repoNames, "write_repo": "go-slop-factory", "work_dir": "/work/fixture", "out_dir": "/out/fixture",
	})
}

// TestRolePromptGolden pins the prompt every repo role renders for each environment and node that runs it.
func TestRolePromptGolden(t *testing.T) {
	def, cw := load(t)
	rk := runtimekit.Config(def)
	seenRoles := map[string]bool{}
	for _, env := range sortedKeys(def.Factory.Environments) {
		for _, node := range sortedKeys(def.Workflow.Nodes) {
			agent, _ := rk.AgentRole(def.Workflow.Nodes[node].Agent)
			if agent.Role == "" {
				continue
			}
			seenRoles[agent.Role] = true
			facts := promptFixture(env)
			prompt, err := runtimekit.RenderRolePrompt(def, agent.Role, localPromptData(def, cw, env, node, facts))
			if err != nil {
				t.Fatalf("render %s for %s/%s: %v", agent.Role, env, node, err)
			}
			checkGolden(t, filepath.Join("testdata", "prompt", env+"--"+node+".md"), []byte(prompt))
		}
	}
	for _, role := range sortedKeys(rk.Roles) {
		if !seenRoles[role] {
			t.Errorf("role %q renders in no node of the fixture workflow", role)
		}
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
