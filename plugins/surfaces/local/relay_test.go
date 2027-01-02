package local_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/worktree"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// relaying is a worktree executor that says its agents cannot reach the tracker, as in a pod.
type relaying struct{ runtimekit.Executor }

func (r relaying) Caps() runtimekit.Caps {
	c := r.Executor.Caps()
	c.Relay = true
	return c
}

// hideTracker runs the agents of f on an executor that relays. The script it returns points the agent
// at a definition whose tracker holds no task, as on the disk of a pod; the agent removes def at its end.
func (f *fixture) hideTracker() string {
	runtimekit.RegisterExecutor(f.reg, "relaying", func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		ex, err := worktree.New(name, cfg)
		return relaying{ex}, err
	})
	f.setExecutor("host", runtimekit.ExecutorConfig{Type: "relaying"})
	return `set -e
cp -r "$FACTORY_DIR" def && sed -i.bak 's#` + f.tasksDir + `#/nonexistent/tasks#' def/factory.yaml
export FACTORY_DIR=$PWD/def`
}

// An agent without the tracker and its token reports through the driver. The effects, the answers and
// the refusals are those of an agent that applies its report itself.
func TestAgentWithoutTheTrackerReportsThroughTheDriver(t *testing.T) {
	f := newFixture(t, devScript)
	hide := f.hideTracker()
	log := filepath.Join(t.TempDir(), "log")
	f.setAgent("first", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": hide + `
factory do mark
factory outcome nope 2>>"` + log + `" || echo "exit $?" >>"` + log + `"
factory outcome ok
factory do mark 2>>"` + log + `" || echo "exit $?" >>"` + log + `"
rm -rf def`}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "first", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{"first": {Agent: "first", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`,
			Config:   map[string]any{"output": "read-only"},
			Outcomes: map[string]core.OutcomeSpec{"ok": {Do: effects{{"stage.set": "done"}}}},
			Actions:  map[string]core.ActionSpec{"mark": {Do: effects{{"label.set": "checked"}}}}}},
	}
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if task := f.task(); task.Stage != "done" || !trackerkit.HasLabel(task, "checked") || succeeded(f.runs(), "first", "T-1") != 1 {
		t.Fatalf("task = stage %q labels %v, runs %+v", task.Stage, trackerkit.Labels(task), f.runs())
	}
	b, _ := os.ReadFile(log)
	if s := string(b); !strings.Contains(s, "nope") || !strings.Contains(s, "exit 2") || !strings.Contains(s, "applied nothing") || !strings.Contains(s, "exit 10") {
		t.Fatalf("the agent was told %q", s)
	}
}

func TestFollowupWithoutTheTrackerReportsThroughTheDriver(t *testing.T) {
	f := newFixture(t, devScript)
	f.setAgent("dev", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": f.hideTracker() + `
factory outcome done --note ok
rm -rf def`}})
	tws, ok := f.surf.(runtimekit.TaskWorkSurface)
	if !ok {
		t.Fatal("the surface runs no follow-ups")
	}
	res, err := tws.FollowupTask(context.Background(), f.sync(), f.ref(), runtimekit.FollowupOpts{Node: "dev", Prompt: "finish it"})
	if err != nil || res.State != core.RunStateSucceeded {
		t.Fatalf("follow-up = %+v, %v", res, err)
	}
	if task := f.task(); task.Stage != "in-review" {
		t.Fatalf("stage = %q, want in-review", task.Stage)
	}
}

// The worktree of an agent in a container is on the host, so the driver pushes it: the agent needs no
// access to the git host. What the agent was told reaches the record of its run the same way.
func TestTheDriverPushesAndRecordsForAnAgentWithoutAccess(t *testing.T) {
	f := newFixture(t, devScript)
	hook := filepath.Join(f.vcsDir, "app.git", "hooks", "pre-receive")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho 'protected by test' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.labelDev(commitMain + f.hideTracker() + `
export GIT_ALLOW_PROTOCOL=none FACTORY_REPORTS=/nonexistent/reports.jsonl
if factory outcome done 2> ../err; then echo "a rejected push must fail the outcome" >&2; exit 1; fi
grep -q 'outcome done was not applied' ../err && grep -q 'protected by test' ../err || { cat ../err >&2; exit 1; }
rm '` + hook + `'
factory outcome done 2> ../err
[ ! -s ../err ] || { cat ../err >&2; exit 1; }
[ "$(git --git-dir='` + filepath.Join(f.vcsDir, "app.git") + `' rev-parse "$FACTORY_BRANCH")" = "$(git rev-parse HEAD)" ] || { echo "not pushed when the outcome returned" >&2; exit 1; }
rm -rf def`)
	f.runOnce()
	if !trackerkit.HasLabel(f.task(), "built") {
		t.Fatal("the outcome did not apply")
	}
	run := f.runs()[0]
	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		t.Fatal(err)
	}
	reports, err := runtimekit.ReadRunReports(filepath.Join(sd.LogsDir(), string(run.RunID), runtimekit.RunReportsFile))
	if err != nil || len(reports) != 2 || !strings.Contains(reports[0].Error, "protected by test") || reports[1].Error != "" {
		t.Fatalf("reports = %+v, %v", reports, err)
	}
	if run.Outcome != "done" {
		t.Errorf("outcome of the run = %q", run.Outcome)
	}
}
