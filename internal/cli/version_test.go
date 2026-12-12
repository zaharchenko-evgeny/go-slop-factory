package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func runVersionCLI(t *testing.T, dir string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errBuf bytes.Buffer
	app, err := NewApp(strings.NewReader(""), &out, &errBuf)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	runErr := app.Run(context.Background(), append([]string{"-C", dir}, args...))
	return out.String(), errBuf.String(), runErr
}

func TestVersionCommand(t *testing.T) {
	old := Version
	Version = "1.2.3"
	t.Cleanup(func() { Version = old })
	dir := t.TempDir()

	out, _, err := runVersionCLI(t, dir, "version")
	if err != nil || strings.TrimSpace(out) != "1.2.3" {
		t.Fatalf("version = %q, %v", out, err)
	}
	out, _, err = runVersionCLI(t, dir, "version", "--json")
	if err != nil || !strings.Contains(out, `"version": "1.2.3"`) {
		t.Fatalf("version --json = %q, %v", out, err)
	}
}

func TestVersionVerdict(t *testing.T) {
	cases := map[string]struct {
		binary  string
		pinned  string
		allow   bool
		warning bool
		failing bool
	}{
		"no pin":                 {binary: "1.0.0"},
		"same version":           {binary: "1.0.0", pinned: "1.0.0"},
		"dev build warns":        {binary: "dev", pinned: "1.0.0", warning: true},
		"mismatch fails":         {binary: "1.0.0", pinned: "2.0.0", failing: true},
		"allowed mismatch warns": {binary: "1.0.0", pinned: "2.0.0", allow: true, warning: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			warning, err := versionVerdict(tc.binary, runtimekit.EngineSpec{Version: tc.pinned}, tc.allow)
			if (warning != "") != tc.warning || (err != nil) != tc.failing {
				t.Fatalf("warning = %q, err = %v", warning, err)
			}
		})
	}
}

// versionDef writes a minimal valid factory that pins engine to engineLine.
func versionDef(t *testing.T, engineLine string) string {
	t.Helper()
	t.Setenv("FACTORY_STATE", t.TempDir())
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "roles"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"roles/dev.md": "# Dev\n",
		"factory.yaml": `name: version-test
surface: local
` + engineLine + `
roles:
  dev: { prompt: roles/dev.md }
agents:
  dev: { role: dev, harness: command, settings: { binary: /bin/sh, args: [-c, "true"] } }
executors:
  worktree: { type: worktree }
surfaces:
  local:
    type: local
    executor: worktree
`,
		"workflow.yaml": `stages:
  final: [done]
  working:
    in-dev: { node: closer, timeout: 30m }
nodes:
  closer:
    agent: dev
    on: [ticket.closed]
    when: 'task.stage == "in-dev"'
    output: read-only
    outcomes:
      done: { do: [{ stage.set: done }] }
`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestValidateFailsOnBadEngineVersion(t *testing.T) {
	dir := versionDef(t, `engine: "latest"`)
	out, _, err := runVersionCLI(t, dir, "validate", "--surface", "local")
	if err == nil || !strings.Contains(out, "not a release version") {
		t.Fatalf("validate must reject the version: %v\n%s", err, out)
	}
}

func TestValidateFailsOnEngineMismatchUnlessAllowed(t *testing.T) {
	old := Version
	Version = "1.0.0"
	t.Cleanup(func() { Version = old })
	dir := versionDef(t, `engine: "2.0.0"`)

	if _, _, err := runVersionCLI(t, dir, "validate", "--surface", "local"); err == nil {
		t.Fatal("a release build must fail on a version mismatch")
	}
	t.Setenv("FACTORY_ALLOW_VERSION_MISMATCH", "1")
	out, stderr, err := runVersionCLI(t, dir, "validate", "--surface", "local")
	if err != nil || !strings.Contains(stderr, "FACTORY_ALLOW_VERSION_MISMATCH") {
		t.Fatalf("the override must warn and pass: %v\n%s%s", err, out, stderr)
	}
}
