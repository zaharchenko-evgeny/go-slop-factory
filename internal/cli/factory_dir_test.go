package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeReviewDefinition(t *testing.T, dir, outcome string) {
	t.Helper()
	for name, body := range map[string]string{
		"factory.yaml":  "name: team\nagents:\n  dev: { harness: command }\nenvironments:\n  main: {}\n",
		"workflow.yaml": "stages:\n  final: [done]\n  working:\n    in-review: { node: review, timeout: 30m }\nnodes:\n  review:\n    agent: dev\n    on: [stage.changed]\n    when: 'task.stage == \"in-review\"'\n    outcomes:\n      " + outcome + ":\n        do:\n          - stage.set: done\n",
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCommandsPreferTheTrustedDefinitionOverTheProjectCopy keeps an agent on the trusted
// definition: it works inside its project checkout, which may carry a copy of the definition, and
// FACTORY_DIR names the one it must read.
func TestCommandsPreferTheTrustedDefinitionOverTheProjectCopy(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	trusted := t.TempDir()
	project := t.TempDir()
	writeReviewDefinition(t, trusted, "approve")
	writeReviewDefinition(t, filepath.Join(project, "factory"), "approve-hacked")
	t.Setenv("FACTORY_DIR", trusted)
	t.Chdir(project)

	out, _, err := runCLI(t, "describe", "--node", "review")
	if err != nil {
		t.Fatalf("describe review: %v\n%s", err, out)
	}
	if !strings.Contains(out, "approve") || strings.Contains(out, "approve-hacked") {
		t.Fatalf("describe read the project copy instead of the trusted definition:\n%s", out)
	}

	// An explicit -C still selects the directory the caller names.
	out, _, err = runCLI(t, "-C", filepath.Join(project, "factory"), "describe", "--node", "review")
	if err != nil {
		t.Fatalf("describe -C: %v\n%s", err, out)
	}
	if !strings.Contains(out, "approve-hacked") {
		t.Fatalf("explicit -C was overridden by FACTORY_DIR:\n%s", out)
	}
}
