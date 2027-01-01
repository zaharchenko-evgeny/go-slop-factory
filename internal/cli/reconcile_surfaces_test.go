package cli_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
)

// reconcileDef writes a factory definition usable by both the local scheduler and Air's
// `tick --all`, with a working stage (evidence + timeout), a waiting stage, and an Air test server.
func reconcileDef(t *testing.T, airURL, workflowYAML string) (dir, stateDir, tasksDir string) {
	t.Helper()
	stateDir = t.TempDir()
	t.Setenv("FACTORY_STATE", stateDir)
	t.Setenv("AIR_API_TOKEN", "tok")
	t.Setenv("AIR_EVENT_KIND", "")
	t.Setenv("AIR_GATEWAY_INVOKE", "")
	t.Setenv("AIR_SESSION", "")

	dir = t.TempDir()
	tasksDir = filepath.Join(dir, "tasks")
	for _, d := range []string{tasksDir, filepath.Join(dir, "roles")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"roles/dev.md": "# Dev\n",
		"factory.yaml": `
name: reconcile-surfaces
surface: local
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
  local:
    type: local
    executor: worktree
    poll_interval: 20ms
    reconcile_interval: 20ms
  air:
    type: air
    project_id: p1
    extra: { base_url: ` + airURL + ` }
executors:
  worktree: { type: worktree }
`,
		"workflow.yaml": workflowYAML,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, stateDir, tasksDir
}

func writeTaskFile(t *testing.T, tasksDir, id, frontmatter string) {
	t.Helper()
	body := "---\n" + strings.TrimSpace(frontmatter) + "\n---\n\nBody.\n"
	if err := os.WriteFile(filepath.Join(tasksDir, id+".md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTaskStage(t *testing.T, tasksDir, id string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(tasksDir, id+".md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if stage, ok := strings.CutPrefix(strings.TrimSpace(line), "stage:"); ok {
			return strings.TrimSpace(stage)
		}
	}
	return ""
}

// TestReconcileDecideAcrossLocalAndAir exercises core.ReconcileDecide (evidence advancement,
// working-stage timeouts, waiting-stage exits) through BOTH the local scheduler daemon and Air's
// `factory --surface air tick --all`, and proves Air reconciliation starts no duplicate agent and
// claims no journal guarantee.
func TestReconcileDecideAcrossLocalAndAir(t *testing.T) {
	staleSince := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	sharedWorkflow := `
stages:
  final: [done]
  working:
    in-dev:
      node: dev
      timeout: 30m
      evidence: '"evidence-ready" in task.labels'
      next_on_evidence: in-review
  waiting:
    in-review: { wait: 'false' }
    waiting: { wait: '"unblocked" in task.labels' }
    blocked: { wait: 'false' }
rules:
  - id: timeout-to-blocked
    on: [run.lost]
    when: 'task.stage == "in-dev"'
    do: [{ stage.set: blocked }]
  - id: wake-waiting
    on: [comment.by_person]
    when: 'task.stage == "waiting" && "unblocked" in task.labels'
    do: [{ stage.set: done }]
nodes:
  dev:
    agent: dev
    on: [schedule.tick]
    schedule: "0 0 1 1 *"
    when: 'task.stage == "in-dev"'
    output: read-only
    outcomes:
      done: { do: [{ stage.set: in-review }] }
`

	seedTasks := func(t *testing.T, tasksDir string) {
		t.Helper()
		writeTaskFile(t, tasksDir, "T-EVIDENCE", `
id: T-EVIDENCE
title: Evidence task
stage: in-dev
labels: [evidence-ready]
`)
		writeTaskFile(t, tasksDir, "T-TIMEOUT", fmt.Sprintf(`
id: T-TIMEOUT
title: Timeout task
stage: in-dev
stage_since: %s
`, staleSince))
		writeTaskFile(t, tasksDir, "T-WAITING", `
id: T-WAITING
title: Waiting task
stage: waiting
labels: [unblocked]
`)
	}

	assertStages := func(t *testing.T, tasksDir string) {
		t.Helper()
		want := map[string]string{
			"T-EVIDENCE": "in-review",
			"T-TIMEOUT":  "blocked",
			"T-WAITING":  "done",
		}
		for id, wantStage := range want {
			if got := readTaskStage(t, tasksDir, id); got != wantStage {
				t.Fatalf("task %s stage = %q, want %q", id, got, wantStage)
			}
		}
	}

	t.Run("local_scheduler", func(t *testing.T) {
		dir, _, tasksDir := reconcileDef(t, "http://127.0.0.1:1", sharedWorkflow)
		seedTasks(t, tasksDir)

		reg := core.NewRegistry()
		if err := plugins.RegisterAll(reg); err != nil {
			t.Fatal(err)
		}
		def, err := plugins.LoadDefinition(reg, dir)
		if err != nil {
			t.Fatal(err)
		}
		surf, err := reg.NewSurface("local", def.Factory.Surfaces["local"])
		if err != nil {
			t.Fatal(err)
		}
		if err := surf.Apply(context.Background(), def, core.Plan{}); err != nil {
			t.Fatalf("local Apply: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- surf.Start(ctx, def, core.StartOpts{Foreground: true})
		}()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if readTaskStage(t, tasksDir, "T-EVIDENCE") == "in-review" &&
				readTaskStage(t, tasksDir, "T-TIMEOUT") == "blocked" &&
				readTaskStage(t, tasksDir, "T-WAITING") == "done" {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("local scheduler Start: %v", err)
		}
		assertStages(t, tasksDir)
	})

	t.Run("air_tick_all", func(t *testing.T) {
		var airRequests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			airRequests.Add(1)
			http.Error(w, "unexpected Air request: "+r.Method+" "+r.URL.Path, http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)

		dir, stateDir, tasksDir := reconcileDef(t, srv.URL, sharedWorkflow)
		seedTasks(t, tasksDir)

		out, _, err := runCLI(t, "-C", dir, "--surface", "air", "tick", "--all")
		if err != nil {
			t.Fatalf("air tick --all: %v\n%s", err, out)
		}
		assertStages(t, tasksDir)

		// A second pass is a clean no-op and makes zero Air API calls.
		out2, _, err := runCLI(t, "-C", dir, "--surface", "air", "tick", "--all")
		if err != nil {
			t.Fatalf("second air tick --all: %v\n%s", err, out2)
		}
		if !strings.Contains(out2, "tick: no actions") {
			t.Fatalf("second air tick --all output = %q, want no actions", out2)
		}
		if n := airRequests.Load(); n != 0 {
			t.Fatalf("Air server received %d requests during tick --all, want 0", n)
		}
		assertNoJournalFiles(t, stateDir)
	})

	t.Run("air_no_duplicate_agent_and_no_journal", func(t *testing.T) {
		var airRequests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			airRequests.Add(1)
			http.Error(w, "unexpected Air gateway invocation: "+r.Method+" "+r.URL.Path, http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)

		// Workflow where advancing into in-review reaches a node whose schedule.tick rule decides
		// run.start on the next reconcile pass, while Air's reconcile only acknowledges run.start
		// without invoking the gateway or starting a duplicate agent.
		workflow := `
stages:
  final: [done]
  working:
    in-dev:
      node: dev
      timeout: 30m
      evidence: '"evidence-ready" in task.labels'
      next_on_evidence: in-review
    in-review:
      node: review
      timeout: 30m
nodes:
  dev:
    agent: dev
    on: [schedule.tick]
    schedule: "0 0 1 1 *"
    when: 'task.stage == "in-dev"'
    output: read-only
    outcomes:
      done: { do: [{ stage.set: in-review }] }
  review:
    agent: dev
    on: [schedule.tick]
    schedule: "*/10 * * * *"
    when: 'task.stage == "in-review"'
    output: read-only
    outcomes:
      done: { do: [{ stage.set: done }] }
`
		dir, stateDir, tasksDir := reconcileDef(t, srv.URL, workflow)
		writeTaskFile(t, tasksDir, "T-EVIDENCE", `
id: T-EVIDENCE
title: Evidence task
stage: in-dev
labels: [evidence-ready]
`)

		reg := core.NewRegistry()
		if err := plugins.RegisterAll(reg); err != nil {
			t.Fatal(err)
		}
		def, err := plugins.LoadDefinition(reg, dir)
		if err != nil {
			t.Fatal(err)
		}
		surf, err := reg.NewSurface("air", def.Factory.Surfaces["air"])
		if err != nil {
			t.Fatal(err)
		}
		js, ok := surf.(core.JournalSurface)
		if !ok || js.DefaultJournal() != "none" {
			t.Fatalf("Air DefaultJournal = (%v, %q), want none (no journal guarantee)", ok, js.DefaultJournal())
		}

		// Pass 1 advances T-EVIDENCE from in-dev -> in-review via ReconcileDecide.
		out1, _, err := runCLI(t, "-C", dir, "--surface", "air", "tick", "--all")
		if err != nil {
			t.Fatalf("pass 1 air tick --all: %v\n%s", err, out1)
		}
		if got := readTaskStage(t, tasksDir, "T-EVIDENCE"); got != "in-review" {
			t.Fatalf("T-EVIDENCE stage after pass 1 = %q, want in-review", got)
		}
		// Pass 2 decides run.start for review in in-review; Air acknowledges it without calling
		// the gateway (no duplicate agent started).
		out2, _, err := runCLI(t, "-C", dir, "--surface", "air", "tick", "--all")
		if err != nil {
			t.Fatalf("pass 2 air tick --all: %v\n%s", err, out2)
		}
		if !strings.Contains(out2, "run.start") {
			t.Fatalf("pass 2 air tick --all output = %q, want acknowledged run.start", out2)
		}
		if got := readTaskStage(t, tasksDir, "T-EVIDENCE"); got != "in-review" {
			t.Fatalf("T-EVIDENCE stage after pass 2 = %q, want in-review", got)
		}
		if n := airRequests.Load(); n != 0 {
			t.Fatalf("Air reconciliation made %d gateway/API calls, want 0 (must start no duplicate agent)", n)
		}
		assertNoJournalFiles(t, stateDir)
	})
}

func assertNoJournalFiles(t *testing.T, stateDir string) {
	t.Helper()
	var found []string
	_ = filepath.WalkDir(stateDir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(d.Name(), "journal") {
			found = append(found, path)
		}
		return nil
	})
	if len(found) != 0 {
		t.Fatalf("Air reconciliation wrote journal files %v, want none", found)
	}
}
