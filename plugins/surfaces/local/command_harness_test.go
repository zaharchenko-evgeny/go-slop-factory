package local_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// A script declared through the config-only `command` harness drives the dev node end to end, and its
// {task_id} and {branch} placeholders expand to the run's task and branch.
func TestCommandHarnessScriptDrivesTask(t *testing.T) {
	f := newFixture(t, devScript)
	script := filepath.Join(t.TempDir(), "agent.sh")
	body := `#!/bin/sh
set -e
grep -q 'You are the developer.' # the prompt arrives on stdin
echo "$1 $2 $3 $#" > args.txt # run id, task, branch and argument count; the unset model group was dropped
echo 'package main' > main.go
git add main.go args.txt
git commit -q -m 'feat: add main'
factory outcome done --note 'scripted'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	f.setAgent("dev", runtimekit.AgentSpec{Role: "dev", Harness: "command", Settings: map[string]any{
		"binary": script, "stdin": true,
		"args": []any{"{run_id}", "{task_id}", "{branch}", []any{"--model", "{model}"}},
	}})

	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	task := f.task()
	if task.Stage != "done" || !task.Closed {
		t.Fatalf("task = stage %q closed %v", task.Stage, task.Closed)
	}
	var stages []string
	for _, h := range trackerkit.History(task) {
		stages = append(stages, h.Stage)
	}
	if strings.Join(stages, ",") != "in-review,done" {
		t.Fatalf("stage history = %v", stages)
	}
	var dev runtimekit.RunRecord
	for _, r := range f.runs() {
		if r.Node == "dev" {
			dev = r
		}
	}
	if dev.State != core.RunStateSucceeded || dev.Outcome != "done" {
		t.Fatalf("dev run = %+v", dev)
	}
	if got, want := f.appGit("show", "main:args.txt"), string(dev.RunID)+" T-1 factory/t-1-add-main 3"; got != want {
		t.Fatalf("args.txt = %q, want %q", got, want)
	}
}
