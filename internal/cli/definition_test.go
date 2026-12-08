package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCommandsLoadThroughBundle keeps the bundle tracker default on every command: a command that
// calls core.LoadDefinition directly would see a definition without trackers as having none.
func TestCommandsLoadThroughBundle(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "core.LoadDefinition(") {
			t.Errorf("%s calls core.LoadDefinition; use plugins.LoadDefinition", f)
		}
	}
}
