package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

func writeLimitResetFactory(t *testing.T) string {
	t.Helper()
	bare := makeBareRepo(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "roles"), 0o755); err != nil {
		t.Fatal(err)
	}
	factoryYAML := `name: limit-reset
surface: local
models:
  default: claude-sonnet-5-5
defaults:
  model: default
  harness: pi
roles:
  dev:
    prompt: roles/dev.md
agents:
  dev:
    role: dev
environments:
  main:
    repos:
      - name: app
        url: ` + bare + `
        branch: main
        write: true
surfaces:
  local:
    type: local
`
	workflowYAML := `stages:
  final: [done, blocked]
  working:
    in-dev:
      node: implement
      timeout: 30m
settings:
  limits:
    agent_runs_per_ticket: 1
    on_exceeded:
      - stage.set: blocked
nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    outcomes:
      done:
        do: [{ stage.set: done }]
      blocked:
        do: [{ stage.set: blocked }]
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "dev.md"), []byte("Implement the task.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// addFinishedTaskRun records one succeeded run in the factory journal.
func addFinishedTaskRun(t *testing.T, factoryName, runID string) {
	t.Helper()
	app, err := cli.NewApp(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	sd, err := statekit.NewStateDir(factoryName)
	if err != nil {
		t.Fatal(err)
	}
	j, err := app.Reg.NewJournal("sqlite", core.JournalConfig{Path: sd.File(statekit.DefaultJournalFile)})
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	ctx := context.Background()
	store := j.(interface {
		runtimekit.RunStore
		runtimekit.UsageRecorder
	})
	rec := runtimekit.RunRecord{
		RunID:       core.RunID(runID),
		Factory:     factoryName,
		Version:     "abc123",
		Environment: "main",
		Tracker:     "local",
		TaskID:      "T-1",
		Stage:       "in-dev",
		Node:        "implement",
	}
	if ok, err := store.ClaimRun(ctx, rec); !ok || err != nil {
		t.Fatalf("ClaimRun %s: ok=%v err=%v", runID, ok, err)
	}
	if err := store.RecordRunUsage(ctx, rec.RunID, core.RunUsage{InputTokens: 10, OutputTokens: 2, CostUSD: 0.5}); err != nil {
		t.Fatalf("RecordRunUsage %s: %v", runID, err)
	}
	if err := store.FinishRun(ctx, rec.RunID, core.RunStateSucceeded, "done", ""); err != nil {
		t.Fatalf("FinishRun %s: %v", runID, err)
	}
}

func requireBeginIneligible(t *testing.T, dir string) {
	t.Helper()
	_, _, err := execCLI(t, "-C", dir, "begin", "--node", "implement", "--task", "T-1", "--env", "main")
	var exitErr *cli.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != cli.ExitIneligible {
		t.Fatalf("begin at the agent_runs_per_ticket cap: err = %v, want ExitIneligible (10)", err)
	}
}

func requireBeginEligible(t *testing.T, dir string) {
	t.Helper()
	if _, errOut, err := execCLI(t, "-C", dir, "begin", "--node", "implement", "--task", "T-1", "--env", "main"); err != nil {
		t.Fatalf("begin after limit reset: %v\n%s", err, errOut)
	}
}

func TestTaskResetLimitsLetsBlockedTaskRunAgain(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	dir := writeLimitResetFactory(t)
	if _, errOut, err := execCLI(t, "-C", dir, "task", "submit", "Reset the spent budget", "--stage", "in-dev"); err != nil {
		t.Fatalf("submit: %v\n%s", err, errOut)
	}
	addFinishedTaskRun(t, "limit-reset", "run-before-reset")
	requireBeginIneligible(t, dir)

	out, errOut, err := execCLI(t, "-C", dir, "--json", "task", "reset-limits", "T-1", "--env", "main", "--reason", "human grant")
	if err != nil {
		t.Fatalf("task reset-limits: %v\n%s", err, errOut)
	}
	var res cli.ResetLimitsResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decode reset-limits json: %v\n%s", err, out)
	}
	if res.Tracker != "local" || res.ID != "T-1" || res.Environment != "main" || res.Reason != "human grant" || res.ResetAt.IsZero() {
		t.Fatalf("unexpected reset-limits result: %+v", res)
	}
	requireBeginEligible(t, dir)

	app, err := cli.NewApp(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	sd, err := statekit.NewStateDir("limit-reset")
	if err != nil {
		t.Fatal(err)
	}
	j, err := app.Reg.NewJournal("sqlite", core.JournalConfig{Path: sd.File(statekit.DefaultJournalFile)})
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	runs, err := j.(runtimekit.RunStore).ListRuns(context.Background(), 0)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runs) != 1 || runs[0].RunID != "run-before-reset" {
		t.Fatalf("reset deleted run history: %+v", runs)
	}
}

func TestTaskReplyResetLimitsLetsBlockedTaskRunAgain(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	dir := writeLimitResetFactory(t)
	if _, errOut, err := execCLI(t, "-C", dir, "task", "submit", "Reply with a fresh budget", "--stage", "in-dev"); err != nil {
		t.Fatalf("submit: %v\n%s", err, errOut)
	}
	addFinishedTaskRun(t, "limit-reset", "run-before-reply-reset")
	requireBeginIneligible(t, dir)

	out, errOut, err := execCLI(t, "-C", dir, "--json", "task", "reply", "T-1", "Please continue with a fresh window", "--env", "main", "--reset-limits")
	if err != nil {
		t.Fatalf("task reply --reset-limits: %v\n%s", err, errOut)
	}
	var res cli.ReplyResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decode reply json: %v\n%s", err, out)
	}
	if res.ID != "T-1" || !res.LimitsReset || res.ResetAt == nil {
		t.Fatalf("reply did not report the limit reset: %+v", res)
	}
	requireBeginEligible(t, dir)
}
