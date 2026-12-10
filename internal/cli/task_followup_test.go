package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestCLITaskFollowupAndExec(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	bare := makeBareRepo(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "roles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "dev.md"), []byte("dev"), 0o644); err != nil {
		t.Fatal(err)
	}
	agentBin := filepath.Join(dir, "agent.sh")
	if err := os.WriteFile(agentBin, []byte("#!/bin/sh\nset -eu\ncat > extra.txt\ngit add extra.txt\ngit commit -q -m 'add extra'\necho 'agent-done'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	factoryYAML := `name: cli-followup
surface: local
models:
  default: test
defaults:
  model: default
  harness: command
roles:
  dev:
    prompt: roles/dev.md
agents:
  dev:
    role: dev
    model: default
    harness: command
    settings:
      binary: "` + agentBin + `"
      stdin: true
environments:
  main:
    repos:
      - { name: app, url: "` + bare + `", branch: main, write: true }
surfaces:
  local:
    type: local
    executor: wt
executors:
  wt:
    type: worktree
`
	workflowYAML := `stages:
  final: [done]
  working:
    todo:
      node: implement
      timeout: 30m
nodes:
  implement:
    agent: dev
    output: create-pr
    on: [stage.changed]
    when: 'task.stage == "todo"'
    outcomes:
      done:
        do: [{ stage.set: done }]
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, stderr, err := execCLI(t, "-C", dir, "deploy"); err != nil {
		t.Fatalf("deploy: %v\n%s", err, stderr)
	}
	if _, stderr, err := execCLI(t, "-C", dir, "--json", "task", "submit", "--title", "Add extra", "--stage", "todo"); err != nil {
		t.Fatalf("submit: %v\n%s", err, stderr)
	}

	out, stderr, err := execCLI(t, "-C", dir, "--json", "task", "followup", "T-1", "--prompt", "Create extra.txt", "--push", "--outcome", "done")
	if err != nil {
		t.Fatalf("task followup: %v\nstderr=%s", err, stderr)
	}
	var fres runtimekit.FollowupResult
	if err := json.Unmarshal([]byte(out), &fres); err != nil {
		t.Fatalf("unmarshal followup json: %v\nout=%s", err, out)
	}
	if fres.State != "succeeded" || !fres.Pushed || !strings.Contains(fres.Stdout, "agent-done") {
		t.Fatalf("unexpected FollowupResult: %+v", fres)
	}

	execOut, stderr, err := execCLI(t, "-C", dir, "--json", "task", "exec", "T-1", "--", "sh", "-c", "grep -q 'Create extra.txt' extra.txt && echo verified")
	if err != nil {
		t.Fatalf("task exec: %v\nstderr=%s", err, stderr)
	}
	var eres runtimekit.ExecResult
	if err := json.Unmarshal([]byte(execOut), &eres); err != nil {
		t.Fatalf("unmarshal exec json: %v\nout=%s", err, execOut)
	}
	if eres.ExitCode != 0 || strings.TrimSpace(eres.Stdout) != "verified" {
		t.Fatalf("unexpected ExecResult: %+v", eres)
	}
}
