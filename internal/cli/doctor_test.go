package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// doctorFactory writes a minimal factory definition whose defaults.env holds the credential specs
// under test, and returns its directory.
func doctorFactory(t *testing.T, envSpecs string) string {
	t.Helper()
	dir := t.TempDir()
	tasks := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(filepath.Join(dir, "roles", "dev"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tasks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "dev", "role.md"), []byte("# Dev role\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	factoryYAML := `
name: doctor-credentials
surface: local
trackers:
  md:
    adapter: markdown
    path: ` + tasks + `
    label_prefix: "factory:"
models:
  cheap: gpt-6-luna
roles:
  dev:
    prompt: roles/dev/role.md
agents:
  dev: { role: dev, model: cheap, harness: claude }
environments:
  main:
    tracker: md
surfaces:
  local:
    type: local
    executor: worktree
executors:
  worktree: { type: worktree }
defaults:
  env:
` + envSpecs
	workflowYAML := `
stages:
  final: [done]
  working:
    in-dev: { node: implement, timeout: 30m }

nodes:
  implement:
    agent: dev
    on: [stage.changed]
    output: read-only
    outcomes:
      done:
        do:
          - stage.set: done
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// fakeGH puts a stub `gh auth token` on PATH so the credential probe is deterministic.
func fakeGH(t *testing.T, token string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' '" + token + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestDoctorCredentialsSkipSurfaceProvidedAndGHAuth(t *testing.T) {
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "AIR_TOKEN", "NEEDED_TOKEN"} {
		t.Setenv(k, "")
	}
	fakeGH(t, "tok-from-gh")
	dir := doctorFactory(t, `    GH_TOKEN: { required: true, secret: true }
    AIR_TOKEN: { required: true, secret: true, provided_by: surface }
    NEEDED_TOKEN: { required: true, secret: true }
`)

	out, _, err := runCLI(t, "-C", dir, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	for _, quiet := range []string{"GH_TOKEN", "AIR_TOKEN"} {
		if strings.Contains(out, "required env var "+quiet+" is not set") {
			t.Errorf("doctor warned about %s although the value is available:\n%s", quiet, out)
		}
	}
	if !strings.Contains(out, "required env var NEEDED_TOKEN is not set") {
		t.Errorf("doctor missed a truly missing credential:\n%s", out)
	}

	// Without gh on PATH and without the variable, GH_TOKEN is genuinely missing.
	t.Setenv("PATH", t.TempDir())
	out, _, err = runCLI(t, "-C", dir, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "required env var GH_TOKEN is not set") {
		t.Errorf("doctor missed GH_TOKEN with no env var and no gh login:\n%s", out)
	}
	if strings.Contains(out, "required env var AIR_TOKEN is not set") {
		t.Errorf("doctor demanded a surface-provided variable:\n%s", out)
	}
}
