package offlineeval_test

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/runtime"
)

// TestExampleCompiles checks that factory.yaml and workflow.yaml in this directory
// load and compile with no errors. It does not check registry references (plugins, surfaces).
func TestExampleCompiles(t *testing.T) {
	def, err := core.LoadDefinition(".")
	if err != nil {
		t.Fatalf("LoadDefinition: %v", err)
	}
	cw, err := core.Compile(def)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if got, want := len(def.Factory.Environments), 7; got != want {
		t.Errorf("environments = %d, want %d", got, want)
	}
	if got, want := len(def.Factory.Trackers), 2; got != want {
		t.Errorf("trackers = %d, want %d", got, want)
	}
	if len(cw.Rules) == 0 {
		t.Error("compiled workflow has no rules")
	}
	for _, stage := range []string{"done", "failed", "not-actionable", "needs-answers", "approved", "triage", "in-dev", "in-review", "changes-requested"} {
		if _, ok := cw.Stages[stage]; !ok {
			t.Errorf("stage %q not compiled", stage)
		}
	}
}

// TestExampleRuntimeChecks renders every role prompt and runs the skill and prompt-budget checks.
func TestExampleRuntimeChecks(t *testing.T) {
	def, err := core.LoadDefinition(".")
	if err != nil {
		t.Fatalf("LoadDefinition: %v", err)
	}
	for name := range def.Factory.Roles {
		if _, err := runtime.RenderRolePrompt(def, name, map[string]any{}); err != nil {
			t.Errorf("render role %q: %v", name, err)
		}
	}
	for _, err := range runtime.VerifySkillChecksums(def) {
		t.Errorf("skill checksum: %v", err)
	}
	for _, err := range runtime.CheckPromptBudgets(def) {
		t.Errorf("prompt budget: %v", err)
	}
}
