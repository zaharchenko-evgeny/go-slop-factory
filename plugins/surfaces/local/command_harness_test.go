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

// A script declared through the config-only `command` harness drives the dev node end to end.
func TestCommandHarnessScriptDrivesTask(t *testing.T) {
	f := newFixture(t, devScript)
	script := filepath.Join(t.TempDir(), "agent.sh")
	body := `#!/bin/sh
set -e
grep -q 'Implement Add main' # the rendered prompt arrives on stdin
echo "$1 $#" > args.txt      # run id and argument count; the unset model group was dropped
echo 'package main' > main.go
git add main.go args.txt
git commit -q -m 'feat: add main'
printf '{"outcome":"done","summary":"scripted"}' > "$FACTORY_OUT/outcome.json"
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	f.def.Factory.Agents["dev"] = core.AgentSpec{Role: "dev", Harness: "command", Settings: map[string]any{
		"binary": script, "stdin": true,
		"args": []any{"{run_id}", []any{"--model", "{model}"}},
	}}

	if _, err := f.surf.RunTask(context.Background(), f.def, f.ref(), core.RunOpts{}); err != nil {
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
	if got, want := f.appGit("show", "main:args.txt"), string(dev.RunID)+" 1"; got != want {
		t.Fatalf("args.txt = %q, want %q", got, want)
	}
}
