package vcs_test

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func TestCanonicalBranchUsesPatternOrDefault(t *testing.T) {
	task := core.TaskFacts{ID: "LME-7", Title: "Fix it"}
	withPattern := core.Definition{Factory: runtimekit.Set(core.FactoryConfig{}, runtimekit.Declared{Defaults: runtimekit.DefaultsConfig{Settings: map[string]any{"branch_pattern": "ez/factory/{ticket}-{slug}"}}})}
	if got := vcs.CanonicalBranch(withPattern, "", task); got != "ez/factory/lme-7-fix-it" {
		t.Fatalf("CanonicalBranch = %q", got)
	}
	if got := vcs.CanonicalBranch(core.Definition{}, "", task); got != "factory/lme-7-fix-it" {
		t.Fatalf("CanonicalBranch without pattern = %q", got)
	}
}

func TestRunBranchResolvesLayersAndNodeSuffix(t *testing.T) {
	def := core.Definition{
		Factory: runtimekit.Set(core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{
			"main": {Settings: map[string]any{"branch_pattern": "env/{ticket}-{slug}", "a": "env", "c": "env"}},
		}}, runtimekit.Declared{Defaults: runtimekit.DefaultsConfig{
			Settings: map[string]any{"branch_pattern": "ez/{ticket}-{slug}", "a": "def", "b": "def"},
		}, Roles: map[string]runtimekit.RoleSpec{"dev": {Settings: map[string]any{"a": "role"}}}, Agents: map[string]runtimekit.AgentSpec{"opus": {Role: "dev", Settings: map[string]any{"a": "agent"}}}}),
		Workflow: core.WorkflowConfig{
			Settings: core.WorkflowSettings{Extra: map[string]any{"a": "wf"}},
			Nodes: map[string]core.NodeSpec{
				"impl-opus": {
					Agent:    "opus",
					Config:   map[string]any{"output": "push-to-source"},
					Settings: map[string]any{"a": "node", "branch_pattern": "env/{ticket}-{slug}--{node}"},
				},
				"select": {Agent: "opus", Config: map[string]any{"output": "create-pr"}},
			},
		},
	}
	task := core.TaskFacts{ID: "T-42", Title: "Add Parallel Runs"}

	if got := vcs.CanonicalBranch(def, "main", task); got != "env/t-42-add-parallel-runs" {
		t.Fatalf("CanonicalBranch(main) = %q", got)
	}
	if got := vcs.RunBranchForRun(def, "main", "impl-opus", task, ""); got != "env/t-42-add-parallel-runs--impl-opus" {
		t.Fatalf("RunBranchForRun(impl-opus) = %q", got)
	}
	if got := vcs.RunBranchForRun(def, "main", "select", task, ""); got != "env/t-42-add-parallel-runs" {
		t.Fatalf("RunBranchForRun(select) = %q", got)
	}
}

func TestRunBranchHonorsResultsBranchPrefix(t *testing.T) {
	def := core.Definition{Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{
		"hook": {Agent: "bot", Config: map[string]any{"output": "push-to-new-branch", "results_branch_prefix": "air/hook/"}},
	}}}
	if got := vcs.RunBranchForRun(def, "main", "hook", core.TaskFacts{ID: "T-1", Title: "Add API"}, ""); got != "air/hook/t-1-add-api" {
		t.Fatalf("RunBranchForRun with task = %q, want air/hook/t-1-add-api", got)
	}
	if got := vcs.RunBranchForRun(def, "main", "hook", core.TaskFacts{}, "run-42"); got != "air/hook/run-42" {
		t.Fatalf("taskless RunBranchForRun = %q, want air/hook/run-42", got)
	}
}

func TestExplicitBranchFieldOverridesPattern(t *testing.T) {
	def := core.Definition{
		Factory: runtimekit.Set(core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{
			"main": {Settings: map[string]any{"branch_pattern": "ez/factory/{ticket}-{slug}"}},
		}}, runtimekit.Declared{}),
		Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{
			"review":  {Agent: "rev"},
			"fan-out": {Agent: "dev", Settings: map[string]any{"branch_pattern": "ez/factory/{ticket}-{slug}--{node}"}},
		}},
	}
	task := core.TaskFacts{ID: "T-7", Title: "Existing PR", Fields: map[string]string{"branch": "ez/proxy-usage-cost-breakdown"}}
	if got := vcs.CanonicalBranch(def, "main", task); got != "ez/proxy-usage-cost-breakdown" {
		t.Fatalf("CanonicalBranch = %q", got)
	}
	if got := vcs.RunBranchForRun(def, "main", "review", task, ""); got != "ez/proxy-usage-cost-breakdown" {
		t.Fatalf("RunBranchForRun(review) = %q", got)
	}
	if got := vcs.RunBranchForRun(def, "main", "fan-out", task, ""); got != "ez/proxy-usage-cost-breakdown--fan-out" {
		t.Fatalf("RunBranchForRun(fan-out) = %q", got)
	}
	unsafe := core.TaskFacts{ID: "T-8", Title: "Unsafe", Fields: map[string]string{"branch": "--upload-pack=evil"}}
	if got := vcs.CanonicalBranch(def, "main", unsafe); got != "ez/factory/t-8-unsafe" {
		t.Fatalf("unsafe branch override was not rejected: %q", got)
	}
}
