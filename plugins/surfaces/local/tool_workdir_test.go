package local_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// checksScript fails when its cwd holds failing.txt, so its exit status names the tree it measured.
const checksScript = "if [ -e failing.txt ]; then echo \"checks failed in $(pwd -P)\"; exit 1; fi\n"

// addChecksTool gives the dev agent a script tool of the shape `tools/go-checks.sh`.
func addChecksTool(t *testing.T, f *fixture) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.def.Dir, "checks.sh"), []byte(checksScript), 0o644); err != nil {
		t.Fatal(err)
	}
	f.setRuntime(func(d *runtimekit.Declared) {
		d.Tools = map[string]runtimekit.ToolSpec{"checks": {Script: "checks.sh"}}
		dev := d.Agents["dev"]
		dev.Tools = []string{"checks"}
		d.Agents["dev"] = dev
	})
}

// A dirty definition checkout is the operator's tree, not the tree the agent works on, so it must
// not fail the run's tool preflight.
func TestToolCheckIgnoresADirtyDefinitionCheckout(t *testing.T) {
	f := newFixture(t, devScript)
	addChecksTool(t, f)
	if err := os.WriteFile(filepath.Join(f.def.Dir, "failing.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatalf("a dirty definition checkout must not fail the run: %v", err)
	}
	if task := f.task(); task.Stage != "done" || !task.Closed {
		t.Fatalf("task = stage %q closed %v, want done", task.Stage, task.Closed)
	}
}

// The same failing check committed into the repo the run checks out fails the install, loudly.
func TestFailedToolCheckInTheWorkspaceClosesTheRunLost(t *testing.T) {
	f := newFixture(t, devScript)
	addChecksTool(t, f)
	seed := filepath.Join(f.vcsDir, "app-seed")
	if err := os.WriteFile(filepath.Join(seed, "failing.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, seed, "add", ".")
	git(t, seed, "commit", "-m", "break the checks")
	git(t, seed, "push", filepath.Join(f.vcsDir, "app.git"), "main")

	_, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{})
	if err == nil || !strings.Contains(err.Error(), "install tools") || !strings.Contains(err.Error(), "checks failed in") {
		t.Fatalf("want an install tools failure carrying the check output, got %v", err)
	}
	runs := f.runs()
	if len(runs) != 1 || runs[0].State != core.RunStateLost {
		t.Fatalf("runs = %+v, want one lost run", runs)
	}
	if stage := f.task().Stage; stage != "in-dev" {
		t.Fatalf("stage = %q, want in-dev", stage)
	}
}
