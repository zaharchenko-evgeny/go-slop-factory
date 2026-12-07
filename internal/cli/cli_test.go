package cli_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
)

func runCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errBuf bytes.Buffer
	app, err := cli.NewApp(strings.NewReader(""), &out, &errBuf)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	runErr := app.Run(context.Background(), args)
	return out.String(), errBuf.String(), runErr
}

func TestCLIPluginsDoctorInitAndAgentDrivenFlow(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())

	// 1. List registered plugins including notifications + slack channel.
	out, _, err := runCLI(t, "plugins")
	if err != nil {
		t.Fatalf("plugins: %v", err)
	}
	for _, want := range []string{"github", "youtrack", "notifications", "slack", "worktree", "docker-sandbox"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in plugins output:\n%s", want, out)
		}
	}

	// 2. Build a minimal markdown-tracker definition to test deploy, begin (eligible + exit 10), outcome --apply, tick, ui --export.
	dir := t.TempDir()
	tasksDir := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "roles", "dev"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "dev", "role.md"), []byte("# Dev role\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	factoryYAML := `
name: cli-test-factory
surface: local
trackers:
  md:
    adapter: markdown
    path: ` + tasksDir + `
    label_prefix: "factory:"
models:
  cheap: gpt-6-luna
roles:
  dev:
    prompt: roles/dev/role.md
agents:
  dev: { role: dev, model: cheap, harness: shell }
environments:
  main:
    tracker: md
surfaces:
  local:
    type: local
    executor: worktree
`
	workflowYAML := `
stages:
  final: [done]
  waiting:
    blocked: { wait: 'task.stage != "blocked"' }
  working:
    in-dev: { node: implement, timeout: 30m }
    in-review: { node: review, timeout: 30m }

nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    output: read-only
    outcomes:
      done:
        do:
          - comment.put: { body: "$run.summary" }
          - stage.set: in-review
  review:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-review"'
    output: read-only
    outcomes:
      approve:
        do:
          - stage.set: done
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	taskMD := "---\nid: T-1\ntitle: Add feature\nstage: in-dev\n---\nTask body\n"
	if err := os.WriteFile(filepath.Join(tasksDir, "T-1.md"), []byte(taskMD), 0o644); err != nil {
		t.Fatal(err)
	}

	// Doctor passes.
	out, _, err = runCLI(t, "-C", dir, "doctor")
	if err != nil {
		t.Fatalf("doctor failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "doctor: OK") {
		t.Fatalf("expected doctor OK, got:\n%s", out)
	}

	// Deploy works.
	if out, _, err := runCLI(t, "-C", dir, "deploy"); err != nil {
		t.Fatalf("deploy: %v\n%s", err, out)
	}

	// Agent-driven begin: eligible for implement, exit 10 for review!
	out, _, err = runCLI(t, "-C", dir, "begin", "--env", "main", "--task", "T-1", "--node", "implement")
	if err != nil {
		t.Fatalf("begin implement failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"eligible": true`) {
		t.Fatalf("expected eligible true, got:\n%s", out)
	}

	_, _, err = runCLI(t, "-C", dir, "begin", "--env", "main", "--task", "T-1", "--node", "review")
	var exitErr *cli.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != cli.ExitIneligible {
		t.Fatalf("expected exit 10 for ineligible review node, got %v", err)
	}

	// Agent-driven outcome --apply moves T-1 from in-dev -> in-review!
	out, _, err = runCLI(t, "-C", dir, "outcome", "done", "--apply", "--env", "main", "--task", "T-1", "--node", "implement", "--summary", "Implemented cleanly")
	if err != nil {
		t.Fatalf("outcome --apply: %v\n%s", err, out)
	}
	updated, err := os.ReadFile(filepath.Join(tasksDir, "T-1.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), "stage: in-review") {
		t.Fatalf("expected T-1 stage moved to in-review, got:\n%s", string(updated))
	}

	// Orchestrated FACTORY_OUT outcome write works too.
	outDir := t.TempDir()
	t.Setenv("FACTORY_OUT", outDir)
	t.Setenv("FACTORY_NODE", "review")
	if _, _, err := runCLI(t, "outcome", "approve", "--note", "Looks great"); err != nil {
		t.Fatalf("outcome to FACTORY_OUT: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "outcome.json")); err != nil {
		t.Fatalf("expected outcome.json in FACTORY_OUT: %v", err)
	}

	// Export static UI snapshot.
	snapDir := t.TempDir()
	if out, _, err := runCLI(t, "-C", dir, "ui", "--export", snapDir); err != nil {
		t.Fatalf("ui --export: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(snapDir, "index.html")); err != nil {
		t.Fatalf("expected exported index.html: %v", err)
	}
}
