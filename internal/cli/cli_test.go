package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/factorycmd"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

// cliTestAsFactory makes this test binary run as the factory CLI, so a release server in a test can
// serve it as the pinned engine.
const cliTestAsFactory = "CLI_TEST_AS_FACTORY"

func TestMain(m *testing.M) {
	if os.Getenv(cliTestAsFactory) != "" {
		os.Exit(factorycmd.Run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	// Strip inherited FACTORY_* run variables so running `go test` inside an agent worktree never
	// applies outcomes as the parent run or leaks FACTORY_NODE/FACTORY_DIR into CLI tests.
	for _, kv := range os.Environ() {
		if name, _, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(name, "FACTORY_") {
			_ = os.Unsetenv(name)
		}
	}
	os.Exit(m.Run())
}

func runCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	if os.Getenv("FACTORY_STATE") == "" {
		t.Setenv("FACTORY_STATE", t.TempDir())
	}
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

	// 2. Build a minimal markdown-tracker definition to test deploy, begin (eligible + exit 10), outcome, tick, ui --export.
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
	_, _, err = runCLI(t, "-C", dir, "outcome", "not-real", "--env", "main", "--task", "T-1", "--node", "implement")
	if err == nil || !strings.Contains(err.Error(), "valid: done") {
		t.Fatalf("expected unknown outcome rejection listing valid outcomes, got %v", err)
	}

	_, _, err = runCLI(t, "-C", dir, "begin", "--env", "main", "--task", "T-1", "--node", "review")
	var exitErr *cli.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != cli.ExitIneligible {
		t.Fatalf("expected exit 10 for ineligible review node, got %v", err)
	}

	// Agent-driven outcome moves T-1 from in-dev -> in-review! It reads FACTORY_ENV,
	// FACTORY_TRACKER and FACTORY_NODE; the explicit --task wins over FACTORY_TASK.
	t.Setenv("FACTORY_ENV", "main")
	t.Setenv("FACTORY_TRACKER", "md")
	t.Setenv("FACTORY_NODE", "implement")
	t.Setenv("FACTORY_TASK", "T-from-env")
	out, _, err = runCLI(t, "-C", dir, "outcome", "done", "--task", "T-1", "--summary", "Implemented cleanly")
	if err != nil {
		t.Fatalf("outcome: %v\n%s", err, out)
	}
	updated, err := os.ReadFile(filepath.Join(tasksDir, "T-1.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), "stage: in-review") {
		t.Fatalf("expected T-1 stage moved to in-review, got:\n%s", string(updated))
	}

	// Inside a run the outcome applies at once from the run's FACTORY_* identity alone; one for a
	// stage the task already left is dropped by the launch_stage guard.
	t.Setenv("FACTORY_DIR", dir)
	t.Setenv("FACTORY_RUN_ID", "run-review")
	t.Setenv("FACTORY_TASK", "T-1")
	t.Setenv("FACTORY_NODE", "review")
	t.Setenv("FACTORY_STAGE", "in-dev")
	if _, _, err := runCLI(t, "outcome", "approve", "--note", "Looks great"); err != nil {
		t.Fatalf("stale outcome in run: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(tasksDir, "T-1.md")); !strings.Contains(string(b), "stage: in-review") {
		t.Fatalf("stale outcome moved the task:\n%s", b)
	}
	t.Setenv("FACTORY_STAGE", "in-review")
	if out, _, err := runCLI(t, "outcome", "approve", "--note", "Looks great"); err != nil {
		t.Fatalf("outcome in run: %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(tasksDir, "T-1.md")); !strings.Contains(string(b), "stage: done") {
		t.Fatalf("expected the in-run outcome to move T-1 to done:\n%s", b)
	}
	for _, k := range []string{"FACTORY_DIR", "FACTORY_RUN_ID", "FACTORY_STAGE"} {
		t.Setenv(k, "")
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

// airFake accepts real Air Blocks REST calls and remembers deployed automation prompts.
func airFake(t *testing.T) (url string, prompts func() []string) {
	t.Helper()
	var mu sync.Mutex
	var out []string
	var next int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			if strings.HasPrefix(r.URL.Path, "/air-backend/env-configs") {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`{"automations":[]}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		next++
		id := fmt.Sprintf("res-%d", next)
		if p, ok := body["prompt"].(string); ok && p != "" {
			out = append(out, p)
		}
		if strings.HasPrefix(r.URL.Path, "/air-backend/env-configs") {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": body["name"]})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"automationId": id, "automationSnapshotId": "snap-" + id, "name": body["name"], "paused": false,
		})
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), out...)
	}
}

// Deploying to Air through the CLI creates real Air env-configs and automations whose prompts
// reference valid factory CLI workflows, and `reconcile` works end-to-end.
func TestAirAutomationCommandsRunThroughCLI(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	t.Setenv("AIR_API_TOKEN", "tok")
	t.Setenv("AIR_EVENT_KIND", "")
	baseURL, prompts := airFake(t)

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
  dev: { role: dev, model: cheap, harness: claude }
environments:
  main:
    tracker: md
    repos:
      - { name: app, url: https://github.com/acme/app.git, branch: main }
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
    on: [schedule.tick]
    schedule: "0 * * * *"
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
	gotPrompts := prompts()
	if len(gotPrompts) < 2 {
		t.Fatalf("want a node automation and the reconcile automation, got %d prompts: %v", len(gotPrompts), gotPrompts)
	}
	hasBegin, hasReconcile := false, false
	for _, p := range gotPrompts {
		if strings.Contains(p, "`FACTORY_NODE=implement FACTORY_TASK=<id> factory begin`") &&
			strings.Contains(p, "FACTORY_STAGE=<launch_stage> factory outcome <outcome> [flags]`") {
			hasBegin = true
		}
		if strings.Contains(p, "`factory tick --all`") {
			hasReconcile = true
		}
	}
	if !hasBegin || !hasReconcile {
		t.Fatalf("expected node prompt (begin/outcome) and reconcile prompt, got: %v", gotPrompts)
	}
	// Verify the CLI commands embedded in the deployed prompts actually run.
	t.Run("bound begin", func(t *testing.T) {
		for k, v := range map[string]string{"FACTORY_SURFACE": "air", "FACTORY_NODE": "implement", "FACTORY_TASK": "T-1", "FACTORY_ENV": "main"} {
			t.Setenv(k, v)
		}
		if _, _, err := runCLI(t, "-C", dir, "begin"); err != nil {
			t.Fatalf("begin from prompt: %v", err)
		}
	})
	if _, _, err := runCLI(t, "-C", dir, "--surface", "air", "tick", "--all", "--dry-run"); err != nil {
		t.Fatalf("tick --all from prompt: %v", err)
	}
	// `reconcile` is an alias for `tick --all`.
	if _, _, err := runCLI(t, "-C", dir, "reconcile", "--dry-run"); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func TestInitWritesTrackerPath(t *testing.T) {
	stateRoot := t.TempDir()
	t.Setenv("FACTORY_STATE", stateRoot)
	for _, tmpl := range []string{"minimal", "multi-repo"} {
		mdDir := t.TempDir()
		if _, _, err := runCLI(t, "-C", mdDir, "init", "demo", "--tracker", "markdown", "--template", tmpl); err != nil {
			t.Fatalf("init markdown/%s: %v", tmpl, err)
		}
		if data, err := os.ReadFile(filepath.Join(mdDir, "factory.yaml")); err != nil || !strings.Contains(string(data), "path: tasks") {
			t.Fatalf("markdown/%s factory.yaml lacks path: tasks (err %v):\n%s", tmpl, err, data)
		}

		sqlDir := t.TempDir()
		if _, _, err := runCLI(t, "-C", sqlDir, "init", "demo", "--tracker", "sqlite", "--template", tmpl); err != nil {
			t.Fatalf("init sqlite/%s: %v", tmpl, err)
		}
		data, err := os.ReadFile(filepath.Join(sqlDir, "factory.yaml"))
		if err != nil || strings.Contains(string(data), "path:") {
			t.Fatalf("sqlite/%s factory.yaml should omit project-local path (err %v):\n%s", tmpl, err, data)
		}
		reg := core.NewRegistry()
		if err := plugins.RegisterAll(reg); err != nil {
			t.Fatal(err)
		}
		def, err := plugins.LoadDefinition(reg, sqlDir)
		if err != nil {
			t.Fatalf("load sqlite/%s: %v", tmpl, err)
		}
		if got, want := def.Factory.Trackers["main"].Config["path"], filepath.Join(stateRoot, "demo", "tasks.sqlite"); got != want {
			t.Fatalf("sqlite/%s resolved path = %v, want %q", tmpl, got, want)
		}
	}
}

func TestCLIHaltAndResumeBlocksTickMutations(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	dir := t.TempDir()
	tasksDir := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	factoryYAML := `
name: halt-cli-factory
surface: local
trackers:
  md:
    adapter: markdown
    path: ` + tasksDir + `
    label_prefix: "factory:"
environments:
  main:
    tracker: md
surfaces:
  local:
    type: local
`
	workflowYAML := `
stages:
  final: [done]
  waiting:
    ready:
      wait: "true"
rules:
  - id: finish-ready
    on: [schedule.tick]
    when: 'task.stage == "ready"'
    do:
      - stage.set: done
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	taskMD := "---\nid: \"1\"\ntitle: Test task\nstage: ready\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(tasksDir, "1.md"), []byte(taskMD), 0o644); err != nil {
		t.Fatal(err)
	}

	out, _, err := runCLI(t, "-C", dir, "halt", "--reason", "deploy freeze", "--by", "ez")
	if err != nil || !strings.Contains(out, "deploy freeze") {
		t.Fatalf("halt out=%q err=%v", out, err)
	}
	_, _, err = runCLI(t, "-C", dir, "tick", "--task", "1")
	if !errors.Is(err, core.ErrHalted) {
		t.Fatalf("expected ErrHalted from halted tick, got %v", err)
	}
	// Dry-run still works while halted.
	if _, _, err := runCLI(t, "-C", dir, "tick", "--task", "1", "--dry-run"); err != nil {
		t.Fatalf("dry-run should pass while halted: %v", err)
	}
	if _, _, err := runCLI(t, "-C", dir, "resume"); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if _, _, err := runCLI(t, "-C", dir, "tick", "--task", "1"); err != nil {
		t.Fatalf("tick after resume should succeed: %v", err)
	}
}

func TestCLIReplayDetectsWorkflowRuleChanges(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	dir := t.TempDir()
	tasksDir := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "decisions.sqlite")
	factoryYAML := `
name: replay-cli-factory
surface: local
observers:
  - name: decisions
    path: ` + dbPath + `
trackers:
  md:
    adapter: markdown
    path: ` + tasksDir + `
    label_prefix: "factory:"
environments:
  main:
    tracker: md
surfaces:
  local:
    type: local
`
	wfV1 := `
stages:
  final: [done, not-actionable]
  waiting:
    ready:
      wait: "true"
rules:
  - id: route
    on: [stage.changed]
    when: 'task.stage == "ready"'
    do:
      - stage.set: done
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(wfV1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, "1.md"), []byte("---\nid: \"1\"\ntitle: Demo\nstage: ready\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI(t, "-C", dir, "tick", "--task", "1", "--event", "stage.changed"); err != nil {
		t.Fatalf("tick v1: %v", err)
	}

	// Replay against v1: zero diffs.
	out, _, err := runCLI(t, "-C", dir, "--json", "replay")
	if err != nil {
		t.Fatalf("replay v1: %v", err)
	}
	var rep1 struct {
		Replayed int `json:"replayed"`
		Changed  int `json:"changed"`
	}
	if err := json.Unmarshal([]byte(out), &rep1); err != nil || rep1.Replayed < 1 || rep1.Changed != 0 {
		t.Fatalf("want replayed>=1 changed=0, got %s (err=%v)", out, err)
	}

	// Update workflow to route to not-actionable and replay: 1 diff.
	wfV2 := strings.ReplaceAll(wfV1, "stage.set: done", "stage.set: not-actionable")
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(wfV2), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, err = runCLI(t, "-C", dir, "--json", "replay")
	if err != nil {
		t.Fatalf("replay v2: %v", err)
	}
	var rep2 struct {
		Replayed int `json:"replayed"`
		Changed  int `json:"changed"`
	}
	if err := json.Unmarshal([]byte(out), &rep2); err != nil || rep2.Replayed != rep1.Replayed || rep2.Changed != 1 {
		t.Fatalf("want replayed=%d changed=1, got %s (err=%v)", rep1.Replayed, out, err)
	}
}

func TestCLIHaltRejectsAirSurfaceAndBeginEnforcesAirRunStats(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	t.Setenv("TEST_AIR_TOKEN", "tok")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(core.TaskUsage{AgentRuns: 2, CostUSD: 15.0})
	}))
	defer srv.Close()

	dir := t.TempDir()
	tasksDir := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "roles", "dev"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "dev", "role.md"), []byte("# Dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	factoryYAML := `
name: air-cli-factory
surface: air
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
  dev: { role: dev, model: cheap, harness: claude }
environments:
  main:
    tracker: md
surfaces:
  air:
    type: air
    project_id: proj-1
    extra:
      base_url: ` + srv.URL + `
      token_env: TEST_AIR_TOKEN
`
	workflowYAML := `
stages:
  final: [done]
  waiting:
    blocked: { wait: "task.last_human_comment_after_bot" }
  working:
    in-dev: { node: dev, timeout: 30m }
settings:
  limits:
    max_cost_usd_per_ticket: 10.0
nodes:
  dev:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    outcomes:
      done: { do: [{ stage.set: done }] }
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, "1.md"), []byte("---\nid: \"1\"\ntitle: Costly\nstage: in-dev\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// halt on an Air surface must fail and point to factory stop.
	_, _, err := runCLI(t, "-C", dir, "halt", "--reason", "test")
	if err == nil || !strings.Contains(err.Error(), "factory stop") {
		t.Fatalf("expected halt on air surface to suggest factory stop, got %v", err)
	}

	// begin on Air must query the Air REST RunStatsProvider and exit 10 when over cost cap.
	_, _, err = runCLI(t, "-C", dir, "begin", "--task", "1", "--node", "dev")
	var exitErr *cli.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != cli.ExitIneligible {
		t.Fatalf("expected ExitIneligible (10) from over-budget begin on Air, got %v", err)
	}
}

func TestParallelBeginAndOutcomeJoin(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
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
	write("roles/dev/role.md", "You implement tasks.\n")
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
	if out, _, err := runCLI(t, "-C", dir, "outcome", "done", "--env", "main", "--task", "T-1", "--node", "impl-a", "--launch-stage", "in-dev"); err != nil {
		t.Fatalf("outcome impl-a: %v\n%s", err, out)
	}
	// Candidate B finishes in in-dev: derived label.added triggers join-all -> stage moves to in-dev-select.
	if out, _, err := runCLI(t, "-C", dir, "outcome", "done", "--env", "main", "--task", "T-1", "--node", "impl-b", "--launch-stage", "in-dev"); err != nil {
		t.Fatalf("outcome impl-b: %v\n%s", err, out)
	}
	// Late stale outcome with launch-stage=in-dev is ignored now that task is in in-dev-select.
	if out, _, err := runCLI(t, "-C", dir, "outcome", "done", "--env", "main", "--task", "T-1", "--node", "impl-a", "--launch-stage", "in-dev"); err != nil {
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

func TestPluginsReportsEventSources(t *testing.T) {
	var out bytes.Buffer
	app, err := cli.NewApp(strings.NewReader(""), &out, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	core.RegisterEventSource(app.Reg, "probe", func(core.Definition, map[string]any) (core.EventSource, error) { return nil, nil })
	if err := app.Run(context.Background(), []string{"--json", "plugins"}); err != nil {
		t.Fatal(err)
	}
	var info struct {
		EventSources []string `json:"event_sources"`
	}
	if err := json.Unmarshal(out.Bytes(), &info); err != nil || !slices.Contains(info.EventSources, "cron") || !slices.Contains(info.EventSources, "probe") {
		t.Fatalf("event_sources = %v (err %v) in:\n%s", info.EventSources, err, out.String())
	}
	out.Reset()
	if err := app.Run(context.Background(), []string{"plugins"}); err != nil || !strings.Contains(out.String(), "event_sources:") {
		t.Fatalf("text plugins lacks event_sources (err %v):\n%s", err, out.String())
	}
}

// webhookFactory writes a factory whose `ship` node starts on the `ci` webhook.
func webhookFactory(t *testing.T, path string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"factory.yaml": `
name: hook-cli
defaults: { harness: shell }
trackers:
  tasks: { adapter: markdown, path: tasks }
roles:
  dev: { prompt: roles/dev.md }
agents:
  dev: { role: dev }
environments:
  main: { tracker: tasks }
webhooks:
  ci: { api_key_env: HOOK_KEY` + path + ` }
`,
		"workflow.yaml": `
stages:
  final: [done]
nodes:
  ship:
    agent: dev
    webhook: ci
    output: read-only
    outcomes:
      done: { do: [{ stage.set: done }] }
`,
		"roles/dev.md": "Ship it\n",
		"tasks/.keep":  "",
	}
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestTriggerPostsWebhookToURL(t *testing.T) {
	t.Setenv("HOOK_KEY", "sekret")
	var gotPath, gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotPath, gotAuth, gotBody = r.URL.Path, r.Header.Get("Authorization"), string(b)
		if r.URL.Path == "/fail" {
			http.Error(w, "nope", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"accepted":true}`))
	}))
	defer srv.Close()

	dir := webhookFactory(t, "")
	out, _, err := runCLI(t, "-C", dir, "--json", "trigger", "ci", "--url", srv.URL, "--payload", `{"k":"v"}`)
	if err != nil {
		t.Fatalf("trigger --url: %v", err)
	}
	var remote struct {
		Mode, Webhook string
		Status        int
		Response      map[string]any
	}
	if err := json.Unmarshal([]byte(out), &remote); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if gotPath != "/events/ci" || gotAuth != "ApiKey sekret" || gotBody != `{"k":"v"}` ||
		remote.Mode != "remote" || remote.Webhook != "ci" || remote.Status != 200 || remote.Response["accepted"] != true {
		t.Fatalf("path=%q auth=%q body=%q out=%q", gotPath, gotAuth, gotBody, out)
	}
	// Text mode prints the receiver's reply as is.
	if out, _, err := runCLI(t, "-C", dir, "trigger", "ci", "--url", srv.URL); err != nil || strings.TrimSpace(out) != `{"accepted":true}` {
		t.Fatalf("text trigger --url: err=%v out=%q", err, out)
	}

	// A custom path and a non-2xx reply surface as an error; FACTORY_WEBHOOK_URL stands in for --url.
	t.Setenv("FACTORY_WEBHOOK_URL", srv.URL)
	if _, _, err := runCLI(t, "-C", webhookFactory(t, ", path: /fail"), "trigger", "ci"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("want 403 error, got %v", err)
	}
	if _, _, err := runCLI(t, "-C", dir, "trigger", "nope"); err == nil || !strings.Contains(err.Error(), "configured: ci") {
		t.Fatalf("want unknown webhook error, got %v", err)
	}
}

func TestTriggerDryRunProcessesWebhookLocally(t *testing.T) {
	t.Setenv("FACTORY_WEBHOOK_URL", "")
	dir := webhookFactory(t, "")
	out, _, err := runCLI(t, "-C", dir, "--json", "trigger", "ci", "--dry-run", "--payload", `{"sha":"abc"}`)
	if err != nil {
		t.Fatalf("trigger --dry-run: %v\n%s", err, out)
	}
	var local struct {
		Mode, Webhook string
		Tick          core.TickResult
	}
	if err := json.Unmarshal([]byte(out), &local); err != nil || local.Mode != "local" || local.Webhook != "ci" {
		t.Fatalf("not a tagged local result (err %v):\n%s", err, out)
	}
	res := local.Tick
	if !res.DryRun || res.Event.Kind != triggerkit.EventWebhook || res.Event.Environment != "main" || len(res.Effects) != 1 ||
		res.Effects[0].Kind != core.EffectRunStart || res.Effects[0].Args["node"] != "ship" {
		t.Fatalf("unexpected tick result:\n%s", out)
	}
}

// docApp returns an app with the built-in registry and a buffer for its stdout.
func docApp(t *testing.T) (*cli.App, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	app, err := cli.NewApp(strings.NewReader(""), &out, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	return app, &out
}

func runApp(t *testing.T, app *cli.App, out *bytes.Buffer, args ...string) string {
	t.Helper()
	out.Reset()
	if err := app.Run(context.Background(), args); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

func TestPluginsIndex(t *testing.T) {
	app, out := docApp(t)
	text := runApp(t, app, out, "plugins")
	for _, want := range []string{"trackers:\n", "  markdown ", "surfaces:", "event_sources:", "factory plugins <kind> [name]", "factory plugins core <factory|workflow|effects|events>"} {
		if !strings.Contains(text, want) {
			t.Errorf("index lacks %q:\n%s", want, text)
		}
	}

	var info map[string]json.RawMessage
	if err := json.Unmarshal([]byte(runApp(t, app, out, "--json", "plugins")), &info); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"plugins", "trackers", "vcs", "surfaces", "journals", "executors", "agents", "effect_handlers", "notification_channels", "event_sources", "docs", "core_topics"} {
		if _, ok := info[k]; !ok {
			t.Errorf("--json plugins lacks %q", k)
		}
	}
	var docs []map[string]any
	var topics []string
	_ = json.Unmarshal(info["docs"], &docs)
	_ = json.Unmarshal(info["core_topics"], &topics)
	if len(docs) < 20 {
		t.Errorf("expected all built-in provider docs, got %d", len(docs))
	}
	mdIdx := slices.IndexFunc(docs, func(d map[string]any) bool {
		return d["kind"] == core.DocKindTracker && d["name"] == "markdown"
	})
	if mdIdx < 0 || docs[mdIdx]["config_path"] == "" || docs[mdIdx]["doc"] != nil {
		t.Errorf("markdown summary entry invalid: %v", docs)
	}
	if !slices.Equal(topics, []string{"factory", "workflow", "effects", "events"}) {
		t.Errorf("core_topics = %v", topics)
	}
}

func TestPluginsKindAndName(t *testing.T) {
	app, out := docApp(t)

	text := runApp(t, app, out, "plugins", "surfaces")
	if !strings.Contains(text, "local  ") || !strings.Contains(text, "trigger_mappers:") || strings.Contains(text, "effects:") {
		t.Errorf("plugins surfaces:\n%s", text)
	}
	var surfaces []core.ProviderDoc
	if err := json.Unmarshal([]byte(runApp(t, app, out, "--json", "plugins", "surface")), &surfaces); err != nil {
		t.Fatal(err)
	}
	if len(surfaces) < 2 || surfaces[0].Name != "air" || surfaces[0].Caps["trigger_mappers"] == nil || surfaces[0].Caps["effects"] != nil {
		t.Errorf("surfaces json = %+v", surfaces)
	}
	// Mappers are named by the adapter that registers them: no gitlab or jira plugin is built in.
	if got := fmt.Sprint(surfaces[0].Caps["trigger_mappers"]); got != "[github github-issues youtrack]" {
		t.Errorf("air trigger_mappers = %s, want [github github-issues youtrack]", got)
	}

	text = runApp(t, app, out, "plugins", "executor")
	if !strings.Contains(text, "worktree  ") || !strings.Contains(text, "isolation: host") || !strings.Contains(text, "isolation: microvm") {
		t.Errorf("plugins executor:\n%s", text)
	}
	var execs []core.ProviderDoc
	if err := json.Unmarshal([]byte(runApp(t, app, out, "plugins", "executors", "--json")), &execs); err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(execs, func(d core.ProviderDoc) bool { return d.Name == "worktree" }); i < 0 || execs[i].Caps["isolation"] != "host" {
		t.Errorf("executors json = %+v", execs)
	}
	// docker needs an image to run, but its caps come from the provider, not from a constructed instance.
	if i := slices.IndexFunc(execs, func(d core.ProviderDoc) bool { return d.Name == "docker" }); i < 0 || execs[i].Caps["isolation"] != "container" {
		t.Errorf("docker caps = %+v", execs)
	}

	text = runApp(t, app, out, "plugins", "trackers", "markdown")
	for _, want := range []string{"markdown  ", "config: factory.yaml: trackers.<name>", "```yaml factory"} {
		if !strings.Contains(text, want) {
			t.Errorf("tracker markdown lacks %q:\n%s", want, text)
		}
	}
	var doc core.ProviderDoc
	if err := json.Unmarshal([]byte(runApp(t, app, out, "--json", "plugins", "tracker", "markdown")), &doc); err != nil || doc.Doc == "" || doc.Kind != core.DocKindTracker {
		t.Errorf("tracker markdown json = %+v (%v)", doc, err)
	}

	// Registered without a doc: a clean fallback, not an error.
	runtimekit.RegisterExecutor(app.Reg, "undocumented-stub", func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		return nil, errors.New("stub")
	})
	text = runApp(t, app, out, "plugins", "executor", "undocumented-stub")
	if !strings.Contains(text, "undocumented-stub (executor)") || !strings.Contains(text, "no config guide registered") {
		t.Errorf("executor fallback:\n%s", text)
	}
}

func TestPluginsHideOrphanDocs(t *testing.T) {
	app, out := docApp(t)
	core.RegisterProviderDoc(app.Reg, core.ProviderDoc{Kind: core.DocKindTracker, Name: "ghost", Summary: "doc only"})

	if text := runApp(t, app, out, "plugins", "trackers"); strings.Contains(text, "ghost") {
		t.Errorf("plugins trackers lists an orphan doc:\n%s", text)
	}
	var docs []core.ProviderDoc
	if err := json.Unmarshal([]byte(runApp(t, app, out, "--json", "plugins", "trackers")), &docs); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(docs, func(d core.ProviderDoc) bool { return d.Name == "ghost" }) {
		t.Errorf("plugins trackers --json lists an orphan doc: %+v", docs)
	}
	var info struct {
		Docs []core.ProviderDoc `json:"docs"`
	}
	if err := json.Unmarshal([]byte(runApp(t, app, out, "--json", "plugins")), &info); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(info.Docs, func(d core.ProviderDoc) bool { return d.Name == "ghost" }) {
		t.Errorf("plugins --json lists an orphan doc")
	}

	out.Reset()
	err := app.Run(context.Background(), []string{"plugins", "tracker", "ghost"})
	var ee *cli.ExitError
	if !errors.As(err, &ee) || ee.Code != 2 || strings.Count(err.Error(), "ghost") != 1 {
		t.Errorf("plugins tracker ghost: err = %v, out = %s", err, out)
	}
}

func TestPluginsCoreTopics(t *testing.T) {
	app, out := docApp(t)
	text := runApp(t, app, out, "plugins", "core")
	for _, topic := range []string{"factory", "workflow", "effects", "events"} {
		if !strings.Contains(text, topic+" ") {
			t.Errorf("core topics lack %q:\n%s", topic, text)
		}
	}
	var list struct {
		Topics []map[string]string `json:"topics"`
	}
	if err := json.Unmarshal([]byte(runApp(t, app, out, "--json", "plugins", "core")), &list); err != nil || len(list.Topics) != 4 {
		t.Errorf("core topics json = %+v (%v)", list, err)
	}

	strict := func(src string, v any) error {
		dec := yaml.NewDecoder(strings.NewReader(src))
		dec.KnownFields(true)
		return dec.Decode(v)
	}
	factory := runApp(t, app, out, "plugins", "core", "factory")
	for _, key := range []string{"name", "surface", "owner", "trackers", "vcs", "models", "defaults", "skills", "mcps", "tools", "roles", "agents", "environments", "surfaces", "executors", "notifications", "logs", "effects", "webhooks"} {
		if !strings.Contains(factory, "- "+key+":") {
			t.Errorf("factory guide lacks %q", key)
		}
	}
	blocks := core.ExtractFencedYAML(factory, "factory")
	var fc core.FactoryConfig
	if len(blocks) != 1 || strict(blocks[0], &fc) != nil || fc.Name == "" {
		t.Errorf("factory example does not decode: %q", blocks)
	}

	workflow := runApp(t, app, out, "plugins", "core", "workflow")
	for _, want := range []string{"final:", "waiting:", "working:", "limits:", "outcomes:", "read-only | create-pr", "- task:", "- pr:", "- event:", "- run:"} {
		if !strings.Contains(workflow, want) {
			t.Errorf("workflow guide lacks %q", want)
		}
	}
	blocks = core.ExtractFencedYAML(workflow, "workflow")
	var wc core.WorkflowConfig
	if len(blocks) != 1 || strict(blocks[0], &wc) != nil || len(wc.Nodes) == 0 {
		t.Errorf("workflow example does not decode: %q", blocks)
	}

	effects := runApp(t, app, out, "plugins", "core", "effects")
	for _, want := range []string{"| " + core.EffectStageSet + " | task |", "| label.set | task |", "| review.put | pr |", "| " + core.EffectRunStart + " | env |", "| notify | task | optional |", "| log.put | task | optional |", "| merge | pr |", "- head: pr.head"} {
		if !strings.Contains(effects, want) {
			t.Errorf("effects guide lacks %q", want)
		}
	}

	core.RegisterEventSource(app.Reg, "probe", func(core.Definition, map[string]any) (core.EventSource, error) { return nil, nil })
	events := runApp(t, app, out, "plugins", "core", "events")
	for _, want := range []string{core.EventStageChanged, core.EventManual, "Registered event sources:", "probe"} {
		if !strings.Contains(events, want) {
			t.Errorf("events guide lacks %q:\n%s", want, events)
		}
	}
	if strings.Contains(events, "trigger mapper") {
		t.Errorf("core events guide names Air trigger mappers:\n%s", events)
	}
	var topic map[string]string
	if err := json.Unmarshal([]byte(runApp(t, app, out, "--json", "plugins", "core", "events")), &topic); err != nil || topic["topic"] != "events" || topic["summary"] == "" || !strings.Contains(topic["doc"], "probe") {
		t.Errorf("events json = %v (%v)", topic, err)
	}
}

func TestPluginsBadArgsExit2(t *testing.T) {
	for _, args := range [][]string{
		{"plugins", "widgets"},
		{"plugins", "tracker", "nope"},
		{"plugins", "core", "nope"},
		{"plugins", "tracker", "markdown", "extra"},
	} {
		_, _, err := runCLI(t, args...)
		var ee *cli.ExitError
		if !errors.As(err, &ee) || ee.Code != 2 {
			t.Errorf("%v: err = %v, want exit 2", args, err)
		}
	}
}

func TestPluginsHelp(t *testing.T) {
	for _, args := range [][]string{
		{"plugins", "--help"},
		{"plugins", "-h"},
		{"plugins", "help"},
		{"plugins", "core", "--help"},
		{"plugins", "core", "-h"},
	} {
		out, _, err := runCLI(t, args...)
		if err != nil {
			t.Errorf("%v: unexpected error %v", args, err)
		}
		if !strings.Contains(out, "usage: factory plugins") {
			t.Errorf("%v: missing usage:\n%s", args, out)
		}
	}
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// begin works without --task for nodes whose triggers carry no task (schedule, webhook, after:).
func TestBeginTasklessNodes(t *testing.T) {
	t.Setenv("FACTORY_RUN_ID", "")
	dir := writeTree(t, map[string]string{
		"factory.yaml": `
name: taskless
defaults: { harness: shell }
trackers:
  tasks: { adapter: markdown, path: tasks }
roles:
  dev: { prompt: roles/dev.md }
agents:
  dev: { role: dev }
environments:
  main:
    tracker: tasks
    repos:
      - { name: app, url: https://git/app.git, branch: main, write: true }
webhooks:
  ci: { api_key_env: HOOK_KEY }
`,
		"workflow.yaml": `
stages:
  final: [done]
nodes:
  nightly:
    agent: dev
    schedule: "0 3 * * *"
    output: push-to-new-branch
    results_branch_prefix: factory/nightly/
    outcomes:
      done: { do: [] }
  ship:
    agent: dev
    webhook: ci
    output: read-only
    outcomes:
      done: { do: [] }
  follow:
    agent: dev
    after: [nightly]
    output: read-only
    outcomes:
      done: { do: [] }
  implement:
    agent: dev
    on: [stage.changed]
    output: read-only
    outcomes:
      done: { do: [] }
`,
		"roles/dev.md": "Work\n",
		"tasks/.keep":  "",
	})
	for _, node := range []string{"nightly", "ship", "follow"} {
		out, _, err := runCLI(t, "-C", dir, "begin", "--node", node)
		if err != nil {
			t.Fatalf("begin %s without --task: %v\n%s", node, err, out)
		}
		var res struct {
			Eligible            bool
			Environment, Branch string
		}
		if err := json.Unmarshal([]byte(out), &res); err != nil || !res.Eligible || res.Environment != "main" {
			t.Fatalf("begin %s: err=%v out=%s", node, err, out)
		}
		if node == "nightly" && res.Branch != "factory/nightly/run" {
			t.Fatalf("nightly branch = %q, want the results_branch_prefix branch", res.Branch)
		}
	}
	var exitErr *cli.ExitError
	if _, _, err := runCLI(t, "-C", dir, "begin", "--node", "implement"); !errors.As(err, &exitErr) || exitErr.Code != 2 {
		t.Fatalf("begin on an on:-only node without --task: want exit 2, got %v", err)
	}
}

// --local wins over $FACTORY_WEBHOOK_URL and the payload names the task and environment.
func TestTriggerLocalLiftsTaskFromPayload(t *testing.T) {
	t.Setenv("FACTORY_WEBHOOK_URL", "http://127.0.0.1:1") // would fail if contacted
	dir := webhookFactory(t, "")
	if err := os.WriteFile(filepath.Join(dir, "tasks", "T-7.md"), []byte("---\nid: T-7\ntitle: Hook\nstage: todo\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, err := runCLI(t, "-C", dir, "--json", "trigger", "ci", "--local", "--dry-run",
		"--payload", `{"task_id":"T-7","environment":"main"}`)
	if err != nil {
		t.Fatalf("trigger --local: %v\n%s", err, out)
	}
	var local struct {
		Mode string
		Tick core.TickResult
	}
	if err := json.Unmarshal([]byte(out), &local); err != nil || local.Mode != "local" {
		t.Fatalf("not a tagged local result (err %v):\n%s", err, out)
	}
	if ev := local.Tick.Event; ev.Environment != "main" || ev.Task.ID != "T-7" || ev.Task.Tracker != "tasks" || local.Tick.Facts.Task.ID != "T-7" {
		t.Fatalf("payload task/env not lifted: %+v\n%s", ev, out)
	}
}

func TestTriggerAirSurfaceNeedsURLOrLocal(t *testing.T) {
	t.Setenv("FACTORY_WEBHOOK_URL", "")
	dir := webhookFactory(t, "")
	var exitErr *cli.ExitError
	_, _, err := runCLI(t, "-C", dir, "--surface", "air", "trigger", "ci", "--dry-run")
	if !errors.As(err, &exitErr) || exitErr.Code != 2 || !strings.Contains(err.Error(), "--local") {
		t.Fatalf("want exit 2 naming --local, got %v", err)
	}
	if out, _, err := runCLI(t, "-C", dir, "--surface", "air", "--json", "trigger", "ci", "--local", "--dry-run"); err != nil || !strings.Contains(out, `"mode": "local"`) {
		t.Fatalf("--local on air: err=%v out=%s", err, out)
	}
}

func TestOutcomeFlagsLandFlatInData(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"factory.yaml": `
name: fx
trackers:
  t: { adapter: markdown, path: tasks }
environments:
  main: { tracker: t, repos: [{ name: r, url: /tmp/r, write: true }] }
roles:
  dev: { prompt: roles/dev.md }
agents:
  bot: { role: dev, harness: shell }
`,
		"roles/dev.md": "work\n",
		"tasks/T-1.md": "---\nid: T-1\ntitle: One\nstage: ready\n---\n",
		"workflow.yaml": `
stages:
  work: [ready]
  final: [done]
nodes:
  n:
    agent: bot
    on: [stage.changed]
    outcomes:
      done:
        do:
          - comment.put: { body: "$run.summary" }
          - field.set: { name: Effort, from: "$run.size_estimate", sizes: { S: 50, M: 200 } }
          - pr.request_reviewers: { reviewers: "$run.reviewers" }
          - issue.create: { children: "$run.children" }
          - stage.set: done
`,
	})
	children := filepath.Join(t.TempDir(), "children.json")
	if err := os.WriteFile(children, []byte(`[{"title":"child","body":"b"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, err := runCLI(t, "--json", "-C", dir, "outcome", "done", "--dry-run", "--env", "main", "--task", "T-1", "--node", "n",
		"--summary", "s", "--size-estimate", "7", "--reviewers", "a, b",
		"--children-file", children, "--field", "extra_note=hello")
	if err != nil {
		t.Fatal(err)
	}
	m := previewRunData(t, out)
	if m["summary"] != "s" || m["size_estimate"] != float64(7) || len(m["reviewers"].([]any)) != 2 ||
		len(m["children"].([]any)) != 1 || m["extra_note"] != "hello" {
		t.Fatalf("payload = %v", m)
	}
	for _, unset := range []string{"reason", "verdict", "questions", "walkthrough", "message", "failing_check", "data"} {
		if _, has := m[unset]; has {
			t.Fatalf("%q must be omitted when empty: %v", unset, m)
		}
	}
}

// previewRunData is the outcome payload a `--json outcome --dry-run` tick was decided with.
func previewRunData(t *testing.T, out string) map[string]any {
	t.Helper()
	var tick core.TickResult
	if err := json.Unmarshal([]byte(out), &tick); err != nil || tick.Facts.Run == nil {
		t.Fatalf("not a dry-run tick (err %v):\n%s", err, out)
	}
	return tick.Facts.Run.Data
}

func TestOutcomeGeneratedFlagsForPluginEffect(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"factory.yaml": `
name: fx
trackers:
  t: { adapter: markdown, path: tasks }
environments:
  main: { tracker: t, repos: [{ name: r, url: /tmp/r, write: true }] }
roles:
  dev: { prompt: roles/dev.md }
agents:
  bot: { role: dev, harness: shell }
`,
		"roles/dev.md": "work\n",
		"tasks/T-1.md": "---\nid: T-1\ntitle: One\nstage: ready\n---\n",
		"workflow.yaml": `
stages:
  work: [ready]
  final: [done]
nodes:
  oncall:
    agent: bot
    on: [stage.changed]
    outcomes:
      acked:
        do:
          - pagerduty.ack: { incident_id: "$run.incident_id", retry_count: "$run.retry_count" }
          - stage.set: done
`,
	})
	var stdout, stderr bytes.Buffer
	app, err := cli.NewApp(strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	app.Reg.RegisterDomain(core.Domain{
		Name: "pagerduty",
		Effects: []core.EffectSpec{{
			Kind:          "pagerduty.ack",
			DefaultTarget: "task",
			Args: map[string]core.ArgSpec{
				"incident_id": {Type: core.ArgString, Description: "PagerDuty incident ID"},
				"retry_count": {Type: core.ArgInt, Description: "number of retries"},
			},
		}},
	})
	t.Setenv("FACTORY_STATE", t.TempDir())
	if err := app.Run(context.Background(), []string{"--json", "-C", dir, "outcome", "acked", "--dry-run", "--env", "main", "--task", "T-1", "--node", "oncall",
		"--incident-id", "INC-42", "--retry-count", "3"}); err != nil {
		t.Fatalf("err=%v stderr=%s", err, stderr.String())
	}
	if data := previewRunData(t, stdout.String()); data["incident_id"] != "INC-42" || data["retry_count"] != float64(3) {
		t.Fatalf("unexpected outcome data: %#v", data)
	}
}

func TestOutcomeValidatesRequiredInputsAndNoteFallback(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"factory.yaml": `
name: fx
trackers:
  t: { adapter: markdown, path: tasks }
environments:
  main: { tracker: t, repos: [{ name: r, url: /tmp/r, write: true }] }
roles:
  dev: { prompt: roles/dev.md }
agents:
  bot: { role: dev, harness: shell }
`,
		"roles/dev.md": "work\n",
		"tasks/T-1.md": "---\nid: T-1\ntitle: One\nstage: local-fix\n---\n",
		"workflow.yaml": `
stages:
  work: [local-fix, local-review]
  final: [done]
nodes:
  fix:
    agent: bot
    on: [stage.changed]
    when: 'task.stage == "local-fix"'
    outcomes:
      done:
        do:
          - comment.upsert: { slot: fix-summary, body: "$run.summary" }
          - stage.set: local-review
`,
	})
	// 1. Missing --summary must fail with exit 2 before anything is applied.
	_, _, err := runCLI(t, "-C", dir, "outcome", "done", "--env", "main", "--task", "T-1", "--node", "fix")
	var exitErr *cli.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 2 || !strings.Contains(err.Error(), "--summary") {
		t.Fatalf("missing --summary: got err=%v, want exit 2 naming --summary", err)
	}
	task := filepath.Join(dir, "tasks", "T-1.md")
	if b, _ := os.ReadFile(task); !strings.Contains(string(b), "stage: local-fix") {
		t.Fatalf("an invalid outcome moved the task:\n%s", b)
	}
	// 2. --note populates summary when summary is expected and unset.
	out, errOut, err := runCLI(t, "--json", "-C", dir, "outcome", "done", "--dry-run", "--env", "main", "--task", "T-1", "--node", "fix", "--note", "Fixed it")
	if err != nil {
		t.Fatalf("outcome --note fallback: %v (%s)", err, errOut)
	}
	if data := previewRunData(t, out); data["summary"] != "Fixed it" {
		t.Fatalf("data=%v, want summary='Fixed it'", data)
	}
	// 3. Outside a run, --task and --node apply it.
	if _, errOut, err := runCLI(t, "-C", dir, "outcome", "done", "--env", "main", "--task", "T-1", "--node", "fix", "--summary", "Applied summary"); err != nil {
		t.Fatalf("outcome: %v (%s)", err, errOut)
	}
	if b, _ := os.ReadFile(task); !strings.Contains(string(b), "stage: local-review") {
		t.Fatalf("outcome did not move the task:\n%s", b)
	}
}

func TestOutcomeAllowsTasklessScheduledNodeWithoutRunID(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"factory.yaml": `
name: fx
trackers:
  t: { adapter: markdown, path: tasks }
environments:
  main: { tracker: t, repos: [{ name: r, url: /tmp/r, write: true }] }
roles:
  ops: { prompt: roles/ops.md }
agents:
  bot: { role: ops, harness: shell }
`,
		"roles/ops.md": "check\n",
		"workflow.yaml": `
stages:
  final: [done]
nodes:
  retro:
    agent: bot
    schedule: "0 2 * * *"
    when: 'task.id == ""'
    outcomes:
      proposed: {}
      nothing: {}
      tagged: { do: [{ label.set: seen }] }
`,
	})
	t.Setenv("FACTORY_NODE", "retro")
	t.Setenv("FACTORY_TASK", "")
	t.Setenv("FACTORY_RUN_ID", "")
	out, errOut, err := runCLI(t, "-C", dir, "outcome", "proposed")
	if err != nil {
		t.Fatalf("scheduled taskless outcome failed: %v (%s)", err, errOut)
	}
	if !strings.Contains(out, "outcome=proposed") {
		t.Fatalf("unexpected output: %q", out)
	}
	if _, _, err := runCLI(t, "-C", dir, "outcome", "bogus"); err == nil {
		t.Fatal("expected unknown outcome on scheduled node to fail")
	}
	// An effect that needs a task cannot apply, in a run or outside one: the agent must learn it.
	for _, runID := range []string{"", "run-1"} {
		t.Setenv("FACTORY_RUN_ID", runID)
		if _, _, err := runCLI(t, "-C", dir, "outcome", "tagged"); err == nil || !strings.Contains(err.Error(), "label.set needs a task") {
			t.Fatalf("run %q: label.set without a task: %v", runID, err)
		}
	}
}
