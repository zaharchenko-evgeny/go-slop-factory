package cli_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
)

func writeFactoryWithAirSurface(t *testing.T, dir, repoURL, airBaseURL, description string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "roles"), 0o755); err != nil {
		t.Fatal(err)
	}
	factoryYAML := `name: dual-factory
description: "` + description + `"
surface: local
models:
  default: claude-sonnet-5-5
defaults:
  model: default
  harness: claude
roles:
  dev:
    description: dev role
    prompt: roles/dev.md
agents:
  dev:
    role: dev
    model: default
  reviewer:
    harness: human
environments:
  main:
    scope:
      team: platform
    repos:
      - { name: app, url: "` + repoURL + `", branch: main, write: true }
surfaces:
  local:
    type: local
    executor: worktree
  cloud:
    type: air
    project_id: proj-1
    heartbeat: "*/15 * * * *"
    extra:
      base_url: "` + airBaseURL + `"
      token_env: TEST_AIR_TOKEN
executors:
  worktree:
    type: worktree
`
	workflowYAML := `stages:
  final: [done]
  waiting:
    review:
      wait: 'task.last_human_comment_after_bot'
  working:
    in-dev:
      node: implement
      timeout: 30m
nodes:
  implement:
    agent: dev
    on: [schedule.tick]
    when: 'task.stage == "in-dev"'
    output: create-pr
    outcomes:
      ready:
        do: [{ stage.set: review }]
      done:
        do: [{ stage.set: done }]
  human-review:
    agent: reviewer
    when: 'task.stage == "review"'
    outcomes:
      approve:
        do: [{ stage.set: done }]
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "dev.md"), []byte("# Dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryDescriptionRefreshAndFactoryFlag(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	repoURL := makeBareRepo(t)
	defDir := t.TempDir()
	writeFactoryWithAirSurface(t, defDir, repoURL, "http://127.0.0.1:1", "Handles platform backend tasks")

	if _, errOut, err := execCLI(t, "--json", "registry", "add", defDir); err != nil {
		t.Fatalf("registry add: %v (%s)", err, errOut)
	}

	out, errOut, err := execCLI(t, "--json", "registry", "list")
	if err != nil {
		t.Fatalf("registry list: %v (%s)", err, errOut)
	}
	var reg state.RegistryFile
	if err := json.Unmarshal([]byte(out), &reg); err != nil {
		t.Fatalf("parse registry list: %v\n%s", err, out)
	}
	rec, ok := reg.Factories["dual-factory"]
	if !ok {
		t.Fatalf("dual-factory missing from registry: %+v", reg.Factories)
	}
	if rec.Description != "Handles platform backend tasks" {
		t.Fatalf("description = %q, want %q", rec.Description, "Handles platform backend tasks")
	}

	// Editing factory.yaml updates registry list output without needing another registry add.
	writeFactoryWithAirSurface(t, defDir, repoURL, "http://127.0.0.1:1", "Updated backend description")
	out, errOut, err = execCLI(t, "--json", "registry", "list")
	if err != nil {
		t.Fatalf("registry list after edit: %v (%s)", err, errOut)
	}
	if err := json.Unmarshal([]byte(out), &reg); err != nil {
		t.Fatalf("parse refreshed registry list: %v", err)
	}
	if got := reg.Factories["dual-factory"].Description; got != "Updated backend description" {
		t.Fatalf("refreshed description = %q, want %q", got, "Updated backend description")
	}

	// -F targets the registered factory by name.
	out, errOut, err = execCLI(t, "-F", "dual-factory", "--json", "describe")
	if err != nil {
		t.Fatalf("-F describe: %v (%s)", err, errOut)
	}
	var rawDesc map[string]any
	if err := json.Unmarshal([]byte(out), &rawDesc); err != nil {
		t.Fatalf("parse raw describe: %v\n%s", err, out)
	}
	if _, hasActiveRuns := rawDesc["active_runs"]; hasActiveRuns {
		t.Fatalf("describe --json should not include active_runs, got: %s", out)
	}
	var desc struct {
		Name              string   `json:"name"`
		Description       string   `json:"description"`
		Surface           string   `json:"surface"`
		SurfaceType       string   `json:"surface_type"`
		Surfaces          []string `json:"surfaces"`
		DefaultEntryStage string   `json:"default_entry_stage"`
		Capabilities      struct {
			Halt     bool `json:"halt"`
			Followup bool `json:"followup"`
			Exec     bool `json:"exec"`
			Executor bool `json:"executor"`
			Journal  bool `json:"journal"`
		} `json:"capabilities"`
		Trackers []struct {
			Name        string `json:"name"`
			Adapter     string `json:"adapter"`
			CanCreate   bool   `json:"can_create"`
			CanCLIReply bool   `json:"can_cli_reply"`
		} `json:"trackers"`
		Environments []ui.EnvInfo    `json:"environments"`
		Stages       []ui.StageInfo  `json:"stages"`
		Workflow     ui.WorkflowInfo `json:"workflow"`
	}
	if err := json.Unmarshal([]byte(out), &desc); err != nil {
		t.Fatalf("parse describe: %v\n%s", err, out)
	}
	if desc.Name != "dual-factory" || desc.Description != "Updated backend description" {
		t.Fatalf("unexpected header: name=%q desc=%q", desc.Name, desc.Description)
	}
	if desc.Surface != "local" || desc.SurfaceType != "local" || desc.DefaultEntryStage != "in-dev" {
		t.Fatalf("unexpected surface/entry: surface=%q type=%q entry=%q", desc.Surface, desc.SurfaceType, desc.DefaultEntryStage)
	}
	if !desc.Capabilities.Halt || !desc.Capabilities.Followup || !desc.Capabilities.Exec || !desc.Capabilities.Executor || !desc.Capabilities.Journal {
		t.Fatalf("local capabilities = %+v, want all true", desc.Capabilities)
	}
	if len(desc.Trackers) != 1 || !desc.Trackers[0].CanCreate || !desc.Trackers[0].CanCLIReply {
		t.Fatalf("local tracker capabilities = %+v", desc.Trackers)
	}
	if len(desc.Environments) != 1 || desc.Environments[0].WriteRepo != "app" || desc.Environments[0].Scope["team"] != "platform" {
		t.Fatalf("environments = %+v", desc.Environments)
	}
	foundHuman := false
	for _, n := range desc.Workflow.Nodes {
		if n.Name == "human-review" && n.Human {
			foundHuman = true
		}
	}
	if !foundHuman {
		t.Fatalf("expected human-review node marked human=true in %+v", desc.Workflow.Nodes)
	}

	// --surface cloud reports air capabilities without requiring tokens or network.
	out, errOut, err = execCLI(t, "-F", "dual-factory", "--surface", "cloud", "--json", "describe")
	if err != nil {
		t.Fatalf("-F --surface cloud describe: %v (%s)", err, errOut)
	}
	if err := json.Unmarshal([]byte(out), &desc); err != nil {
		t.Fatalf("parse cloud describe: %v", err)
	}
	if desc.Surface != "cloud" || desc.SurfaceType != "air" {
		t.Fatalf("cloud surface = %q (%q), want cloud (air)", desc.Surface, desc.SurfaceType)
	}
	if desc.Capabilities.Halt || desc.Capabilities.Followup || desc.Capabilities.Exec || desc.Capabilities.Executor || desc.Capabilities.Journal {
		t.Fatalf("air capabilities = %+v, want all false", desc.Capabilities)
	}

	// Reject unknown surface in describe, combining -C and -F, and unknown -F names.
	if _, _, err := execCLI(t, "-F", "dual-factory", "--surface", "bogus", "--json", "describe"); err == nil {
		t.Fatal("expected error for unknown --surface in describe")
	}
	if _, _, err := execCLI(t, "-C", defDir, "-F", "dual-factory", "describe"); err == nil {
		t.Fatal("expected error when both -C and -F are passed")
	}
	if _, _, err := execCLI(t, "-F", "does-not-exist", "describe"); err == nil {
		t.Fatal("expected error for unknown -F factory")
	}
}

func TestTaskStageCommandAndValidation(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	repoURL := makeBareRepo(t)
	defDir := t.TempDir()
	writeLocalDBFactory(t, defDir, repoURL)

	if _, errOut, err := execCLI(t, "-C", defDir, "--json", "task", "submit", "--title", "Stage test", "--stage", "in-dev"); err != nil {
		t.Fatalf("task submit: %v (%s)", err, errOut)
	}

	// Unknown stage fails fast on submit, attach, and stage.
	if _, _, err := execCLI(t, "-C", defDir, "task", "submit", "--title", "Bad", "--stage", "nope"); err == nil {
		t.Fatal("expected task submit to reject unknown stage")
	}
	if _, _, err := execCLI(t, "-C", defDir, "task", "attach", "T-1", "--stage", "nope"); err == nil {
		t.Fatal("expected task attach to reject unknown stage")
	}
	if _, _, err := execCLI(t, "-C", defDir, "task", "stage", "T-1", "nope"); err == nil {
		t.Fatal("expected task stage to reject unknown stage")
	}

	out, errOut, err := execCLI(t, "-C", defDir, "--json", "task", "stage", "T-1", "blocked")
	if err != nil {
		t.Fatalf("task stage: %v (%s)", err, errOut)
	}
	var res struct {
		Tracker       string `json:"tracker"`
		ID            string `json:"id"`
		PreviousStage string `json:"previous_stage"`
		Stage         string `json:"stage"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("parse task stage: %v\n%s", err, out)
	}
	if res.PreviousStage != "in-dev" || res.Stage != "blocked" {
		t.Fatalf("stage result = %+v, want in-dev -> blocked", res)
	}

	// Re-applying the same stage is a no-op and succeeds.
	out, errOut, err = execCLI(t, "-C", defDir, "--json", "task", "stage", "T-1", "blocked")
	if err != nil {
		t.Fatalf("idempotent task stage: %v (%s)", err, errOut)
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("parse idempotent stage: %v", err)
	}
	if res.PreviousStage != "blocked" || res.Stage != "blocked" {
		t.Fatalf("idempotent result = %+v, want blocked -> blocked", res)
	}
}

func TestAirLifecycleJSONAndNoLocalHaltLeak(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	t.Setenv("TEST_AIR_TOKEN", "fake-token")

	var mu sync.Mutex
	paused := true
	deleted := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/air-backend/env-configs"):
			if deleted {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[{"id":"env-1","name":"dual-factory/main"}]`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/air-automations-backend/api/v1/automations/project/"):
			if deleted {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"automationId": "auto-1",
				"name":         "dual-factory/implement@main",
				"paused":       paused,
			}})
		case r.Method == http.MethodPatch && r.URL.Path == "/air-automations-backend/api/v1/automations/auto-1":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if p, ok := body["paused"].(bool); ok {
				paused = p
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete:
			deleted = true
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	repoURL := makeBareRepo(t)
	defDir := t.TempDir()
	writeFactoryWithAirSurface(t, defDir, repoURL, srv.URL, "Cloud factory")

	// Halt the local surface, then verify --surface cloud status does NOT leak local halted=true.
	if _, errOut, err := execCLI(t, "-C", defDir, "--surface", "local", "halt", "--reason", "local-check"); err != nil {
		t.Fatalf("local halt: %v (%s)", err, errOut)
	}
	out, errOut, err := execCLI(t, "-C", defDir, "--surface", "cloud", "--json", "status")
	if err != nil {
		t.Fatalf("cloud status: %v (%s)", err, errOut)
	}
	if strings.Contains(out, "halted=true") {
		t.Fatalf("cloud status leaked local halt state: %s", out)
	}

	// Start on Air without --background must not block and must report action=started.
	out, errOut, err = execCLI(t, "-C", defDir, "--surface", "cloud", "--json", "start")
	if err != nil {
		t.Fatalf("cloud start: %v (%s)", err, errOut)
	}
	var lc struct {
		Factory string `json:"factory"`
		Surface string `json:"surface"`
		Action  string `json:"action"`
	}
	if err := json.Unmarshal([]byte(out), &lc); err != nil {
		t.Fatalf("parse cloud start: %v\n%s", err, out)
	}
	if lc.Action != "started" || lc.Surface != "cloud" {
		t.Fatalf("cloud start = %+v, want action=started surface=cloud", lc)
	}
	mu.Lock()
	if paused {
		mu.Unlock()
		t.Fatal("cloud start did not unpause remote automation")
	}
	mu.Unlock()

	// task stage works over --surface cloud through Air Surface.Submit.
	if _, errOut, err := execCLI(t, "-C", defDir, "--surface", "cloud", "--json", "task", "submit", "--title", "Air stage task", "--stage", "in-dev"); err != nil {
		t.Fatalf("cloud task submit: %v (%s)", err, errOut)
	}
	out, errOut, err = execCLI(t, "-C", defDir, "--surface", "cloud", "--json", "task", "stage", "T-1", "review")
	if err != nil {
		t.Fatalf("cloud task stage: %v (%s)", err, errOut)
	}
	var stRes struct {
		PreviousStage string `json:"previous_stage"`
		Stage         string `json:"stage"`
	}
	if err := json.Unmarshal([]byte(out), &stRes); err != nil {
		t.Fatalf("parse cloud task stage: %v\n%s", err, out)
	}
	if stRes.PreviousStage != "in-dev" || stRes.Stage != "review" {
		t.Fatalf("cloud task stage = %+v, want in-dev -> review", stRes)
	}

	// Stop on Air pauses remote automation and returns JSON action=stopped.
	out, errOut, err = execCLI(t, "-C", defDir, "--surface", "cloud", "--json", "stop")
	if err != nil {
		t.Fatalf("cloud stop: %v (%s)", err, errOut)
	}
	if err := json.Unmarshal([]byte(out), &lc); err != nil {
		t.Fatalf("parse cloud stop: %v\n%s", err, out)
	}
	if lc.Action != "stopped" || lc.Surface != "cloud" {
		t.Fatalf("cloud stop = %+v, want action=stopped surface=cloud", lc)
	}
	mu.Lock()
	if !paused {
		mu.Unlock()
		t.Fatal("cloud stop did not pause remote automation")
	}
	mu.Unlock()

	// Undeploy on Air deletes remote resources and returns JSON action=undeployed.
	out, errOut, err = execCLI(t, "-C", defDir, "--surface", "cloud", "--json", "undeploy")
	if err != nil {
		t.Fatalf("cloud undeploy: %v (%s)", err, errOut)
	}
	if err := json.Unmarshal([]byte(out), &lc); err != nil {
		t.Fatalf("parse cloud undeploy: %v\n%s", err, out)
	}
	if lc.Action != "undeployed" || lc.Surface != "cloud" {
		t.Fatalf("cloud undeploy = %+v, want action=undeployed surface=cloud", lc)
	}
	mu.Lock()
	if !deleted {
		mu.Unlock()
		t.Fatal("cloud undeploy did not delete remote resources")
	}
	mu.Unlock()
}
