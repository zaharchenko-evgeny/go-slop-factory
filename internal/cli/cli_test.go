package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

	// Agent-driven begin: eligible for implement (includes branch and outcomes), exit 10 for review!
	out, _, err = runCLI(t, "-C", dir, "begin", "--env", "main", "--task", "T-1", "--node", "implement")
	if err != nil {
		t.Fatalf("begin implement failed: %v\n%s", err, out)
	}
	for _, want := range []string{`"eligible": true`, `"branch":`, `"outcomes":`, `--summary`} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in begin output, got:\n%s", want, out)
		}
	}

	// Describe prints valid outcomes, effects, and CLI flags without needing a task.
	descOut, _, err := runCLI(t, "-C", dir, "describe", "--node", "implement")
	if err != nil {
		t.Fatalf("describe implement: %v\n%s", err, descOut)
	}
	for _, want := range []string{"node=implement", "effect: comment.put", "effect: stage.set", "--summary"} {
		if !strings.Contains(descOut, want) {
			t.Fatalf("expected %q in describe output, got:\n%s", want, descOut)
		}
	}

	// Undeclared outcome is rejected with valid choices.
	_, _, err = runCLI(t, "-C", dir, "outcome", "not-real", "--apply", "--env", "main", "--task", "T-1", "--node", "implement")
	if err == nil || !strings.Contains(err.Error(), "valid: done") {
		t.Fatalf("expected unknown outcome rejection listing valid outcomes, got %v", err)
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

// airFake accepts every Air REST call and remembers the commands of the automations it was sent.
func airFake(t *testing.T) (url string, commands func() [][]string) {
	t.Helper()
	var mu sync.Mutex
	var cmds [][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"items":[]}`))
			return
		}
		var body struct {
			Name string         `json:"name"`
			Spec map[string]any `json:"spec"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if raw, ok := body.Spec["command"].([]any); ok {
			argv := make([]string, len(raw))
			for i, v := range raw {
				argv[i], _ = v.(string)
			}
			mu.Lock()
			cmds = append(cmds, argv)
			mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "x", "name": body.Name})
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return append([][]string(nil), cmds...)
	}
}

// Every command a deployed Air automation will run must be a valid `factory` invocation.
func TestAirAutomationCommandsRunThroughCLI(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	t.Setenv("AIR_API_TOKEN", "tok")
	t.Setenv("AIR_EVENT_KIND", "")
	baseURL, commands := airFake(t)

	dir := t.TempDir()
	tasksDir := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "roles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "dev.md"), []byte("# Dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	factoryYAML := `
name: air-cli-factory
surface: air
trackers:
  md: { adapter: markdown, path: ` + tasksDir + ` }
models: { cheap: gpt-6-luna }
roles:
  dev: { prompt: roles/dev.md }
agents:
  dev: { role: dev, model: cheap, harness: shell }
environments:
  main: { tracker: md }
surfaces:
  air: { type: air, project_id: p1, extra: { base_url: ` + baseURL + ` } }
`
	workflowYAML := `
stages:
  final: [done]
  working:
    in-dev: { node: implement, timeout: 30m }
nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    output: read-only
    outcomes:
      done:
        do:
          - stage.set: done
`
	for name, body := range map[string]string{"factory.yaml": factoryYAML, "workflow.yaml": workflowYAML} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tasksDir, "T-1.md"), []byte("---\nid: T-1\ntitle: Add feature\nstage: in-dev\n---\nBody\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if out, _, err := runCLI(t, "-C", dir, "deploy"); err != nil {
		t.Fatalf("deploy: %v\n%s", err, out)
	}
	cmds := commands()
	if len(cmds) < 2 {
		t.Fatalf("want a node automation and the reconcile automation, got %v", cmds)
	}
	for _, argv := range cmds {
		if argv[0] != "factory" {
			t.Fatalf("command %v does not start with factory", argv)
		}
		_, _, err := runCLI(t, append([]string{"-C", dir}, argv[1:]...)...)
		var exitErr *cli.ExitError
		if errors.As(err, &exitErr) && exitErr.Code == 2 {
			t.Errorf("command %v is rejected by the CLI: %v", argv, err)
		} else if err != nil {
			t.Errorf("command %v failed: %v", argv, err)
		}
	}
	// `reconcile` is an alias for `tick --all`.
	if _, _, err := runCLI(t, "-C", dir, "reconcile", "--dry-run"); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestInitWritesTrackerPath(t *testing.T) {
	for tracker, want := range map[string]string{"markdown": "path: tasks", "sqlite": "path: tracker.sqlite"} {
		for _, tmpl := range []string{"minimal", "multi-repo"} {
			dir := t.TempDir()
			if _, _, err := runCLI(t, "-C", dir, "init", "demo", "--tracker", tracker, "--template", tmpl); err != nil {
				t.Fatalf("init %s/%s: %v", tracker, tmpl, err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "factory.yaml"))
			if err != nil || !strings.Contains(string(data), want) {
				t.Fatalf("%s/%s factory.yaml lacks %q (err %v):\n%s", tracker, tmpl, want, err, data)
			}
		}
	}
}

func TestParallelBeginAndOutcomeJoin(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("factory.yaml", `
name: par-cli
defaults:
  harness: shell
  settings:
    branch_pattern: "factory/{ticket}-{slug}"
trackers:
  tasks: { adapter: markdown, path: tasks }
roles:
  dev: { prompt: roles/dev/role.md }
agents:
  dev-a: { role: dev, settings: { style: fast } }
  dev-b: { role: dev, settings: { style: safe } }
environments:
  main: { tracker: tasks }
`)
	write("roles/dev/role.md", "Do {{.task.title}}\n")
	write("workflow.yaml", `
stages:
  final: [done]
  working:
    in-dev: { node: impl-a, timeout: 1h }
    in-dev-select: { node: select, timeout: 1h }
rules:
  - id: join-all
    on: [label.added]
    when: 'task.stage == "in-dev" && hasLabel("done:a") && hasLabel("done:b")'
    do:
      - stage.set: in-dev-select
nodes:
  impl-a:
    agent: dev-a
    on: [stage.changed]
    when: 'task.stage == "in-dev" && !hasLabel("done:a")'
    output: push-to-source
    settings: { branch_pattern: "factory/{ticket}-{slug}--{node}" }
    outcomes:
      done: { do: [{ label.set: "done:a" }] }
  impl-b:
    agent: dev-b
    on: [stage.changed]
    when: 'task.stage == "in-dev" && !hasLabel("done:b")'
    output: push-to-source
    settings: { branch_pattern: "factory/{ticket}-{slug}--{node}" }
    outcomes:
      done: { do: [{ label.set: "done:b" }] }
  select:
    agent: dev-a
    on: [stage.changed]
    when: 'task.stage == "in-dev-select"'
    output: create-pr
    outcomes:
      done: { do: [{ stage.set: done }] }
`)
	write("tasks/T-1.md", "---\nid: T-1\ntitle: Race Test\nstage: in-dev\n---\n\nbody\n")

	outA, _, err := runCLI(t, "-C", dir, "begin", "--env", "main", "--task", "T-1", "--node", "impl-a")
	if err != nil {
		t.Fatalf("begin impl-a: %v\n%s", err, outA)
	}
	if !strings.Contains(outA, `"branch": "factory/t-1-race-test--impl-a"`) ||
		!strings.Contains(outA, `"style": "fast"`) ||
		!strings.Contains(outA, `"launch_stage": "in-dev"`) {
		t.Fatalf("begin impl-a output:\n%s", outA)
	}

	// Candidate A finishes in in-dev.
	if out, _, err := runCLI(t, "-C", dir, "outcome", "done", "--apply", "--env", "main", "--task", "T-1", "--node", "impl-a", "--launch-stage", "in-dev"); err != nil {
		t.Fatalf("outcome impl-a: %v\n%s", err, out)
	}
	// Candidate B finishes in in-dev: derived label.added triggers join-all -> stage moves to in-dev-select.
	if out, _, err := runCLI(t, "-C", dir, "outcome", "done", "--apply", "--env", "main", "--task", "T-1", "--node", "impl-b", "--launch-stage", "in-dev"); err != nil {
		t.Fatalf("outcome impl-b: %v\n%s", err, out)
	}
	// Late stale outcome with launch-stage=in-dev is ignored now that task is in in-dev-select.
	if out, _, err := runCLI(t, "-C", dir, "outcome", "done", "--apply", "--env", "main", "--task", "T-1", "--node", "impl-a", "--launch-stage", "in-dev"); err != nil {
		t.Fatalf("stale outcome: %v\n%s", err, out)
	} else if !strings.Contains(out, "applied: 0/0") {
		t.Fatalf("expected stale outcome to apply 0 effects, got:\n%s", out)
	}
	// Select node is now eligible with the canonical PR branch.
	outSel, _, err := runCLI(t, "-C", dir, "begin", "--env", "main", "--task", "T-1", "--node", "select")
	if err != nil {
		t.Fatalf("begin select: %v\n%s", err, outSel)
	}
	if !strings.Contains(outSel, `"eligible": true`) || !strings.Contains(outSel, `"branch": "factory/t-1-race-test"`) {
		t.Fatalf("begin select output:\n%s", outSel)
	}
}
