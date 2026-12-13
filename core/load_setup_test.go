package core_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// writeDefinitionDir writes a definition with one environment whose setup is setupValue, plus the
// files named in files keyed by their path relative to the definition dir.
func writeDefinitionDir(t *testing.T, setupValue string, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	factory := "name: f\nenvironments:\n  main:\n    setup: " + setupValue + "\n"
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factory), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte("stages: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("go mod download\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadDefinitionAcceptsAnEnvironmentSetupScript(t *testing.T) {
	def, err := core.LoadDefinition(writeDefinitionDir(t, "scripts/setup.sh", "scripts/setup.sh"))
	if err != nil {
		t.Fatalf("LoadDefinition: %v", err)
	}
	if got := def.Factory.Environments["main"].Setup; got != "scripts/setup.sh" {
		t.Fatalf("setup = %q, want scripts/setup.sh", got)
	}
}

// Inline shell is not a file, so load refuses it and says where it belongs.
func TestLoadDefinitionRefusesInlineShellSetup(t *testing.T) {
	_, err := core.LoadDefinition(writeDefinitionDir(t, "cd /workspace/app && go mod download"))
	if err == nil {
		t.Fatal("load accepted inline shell in environments.main.setup")
	}
	for _, want := range []string{"environments.main.setup", "move inline shell into a script"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
}

func TestLoadDefinitionRefusesASetupScriptOutsideTheDefinition(t *testing.T) {
	dir := writeDefinitionDir(t, "../setup.sh")
	if err := os.WriteFile(filepath.Join(filepath.Dir(dir), "setup.sh"), []byte("go mod download\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := core.LoadDefinition(dir)
	if err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("load of an escaping setup = %v, want an escape error", err)
	}
}

func TestLoadDefinitionRefusesAMissingSetupScript(t *testing.T) {
	_, err := core.LoadDefinition(writeDefinitionDir(t, "scripts/setup.sh"))
	if err == nil || !strings.Contains(err.Error(), "is not a file") {
		t.Fatalf("load of a missing setup script = %v, want a missing file error", err)
	}
}
