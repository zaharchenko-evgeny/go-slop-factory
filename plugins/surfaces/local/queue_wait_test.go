package local_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/worktree"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// delayedStart holds Start before handing it to the host executor: the shape of a task pod that
// waits for capacity. The delay comes from executors.<name>.config.start_delay.
type delayedStart struct {
	runtimekit.Executor
	delay time.Duration
}

func (d delayedStart) Start(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	select {
	case <-time.After(d.delay):
	case <-ctx.Done():
		return runtimekit.RunHandle{}, ctx.Err()
	}
	return d.Executor.Start(ctx, ws, cmd)
}

func delayedStartFactory(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
	inner, err := worktree.New(name, cfg)
	if err != nil {
		return nil, err
	}
	raw, _ := cfg.Config["start_delay"].(string)
	delay, err := time.ParseDuration(raw)
	if err != nil {
		return nil, err
	}
	return delayedStart{Executor: inner, delay: delay}, nil
}

// A Start that waits past a working stage's timeout must not lose the run: the drive probes only
// when no run is in flight, so queue time never reaches the stage-timeout rule that fires
// run.lost, and the run's outcome still moves the task on.
func TestWaitingStartDoesNotTripTheStageTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for capacity in real time")
	}
	f := newFixture(t, devScript)
	f.setExecutor("host", runtimekit.ExecutorConfig{Type: "delayed-start", Config: map[string]any{"start_delay": "3s"}})
	working := f.def.Workflow.Stages.Working["in-dev"]
	working.Timeout = "1s"
	f.def.Workflow.Stages.Working["in-dev"] = working
	// the fixture declares no run.lost rule, so the stage timeout would go unnoticed: this one
	// closes the task at once, which the normal dev-then-review history rules out
	f.def.Workflow.Rules = append(f.def.Workflow.Rules, core.RawRule{
		ID: "run-lost", On: []string{core.EventRunLost}, Do: effects{{"stage.set": "done"}},
	})
	stampStageSince(t, filepath.Join(f.tasksDir, "T-1.md"), time.Now())

	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	task := f.task()
	if task.Stage != "done" || !task.Closed {
		t.Fatalf("task = stage %q closed %v, want done", task.Stage, task.Closed)
	}
	var stages []string
	for _, h := range trackerkit.History(task) {
		stages = append(stages, h.Stage)
	}
	if got := strings.Join(stages, ","); got != "in-review,done" {
		t.Fatalf("stage history = %s, want in-review,done: run.lost fired while the run waited for capacity", got)
	}
	for _, r := range f.runs() {
		if r.State == core.RunStateLost {
			t.Fatalf("run %s was lost while it waited for capacity", r.RunID)
		}
	}
}

// The same fixture does fire the stage timeout when nothing can start: the rule the capacity wait
// has to stay out of reach of is live, so the test above is not vacuous.
func TestStageTimeoutFiresRunLostWithoutAStartableNode(t *testing.T) {
	f := newFixture(t, devScript)
	working := f.def.Workflow.Stages.Working["in-dev"]
	working.Timeout = "1s"
	f.def.Workflow.Stages.Working["in-dev"] = working
	f.def.Workflow.Rules = append(f.def.Workflow.Rules, core.RawRule{
		ID: "run-lost", On: []string{core.EventRunLost}, Do: effects{{"stage.set": "done"}},
	})
	node := f.def.Workflow.Nodes["dev"]
	node.When = "false"
	f.def.Workflow.Nodes["dev"] = node
	stampStageSince(t, filepath.Join(f.tasksDir, "T-1.md"), time.Now().Add(-5*time.Second))

	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	task := f.task()
	if task.Stage != "done" {
		t.Fatalf("task = stage %q, want done through the run.lost rule", task.Stage)
	}
	for _, r := range f.runs() {
		if r.Node == "dev" {
			t.Fatal("no agent may run for a stage that timed out")
		}
	}
}

// stampStageSince gives the task a stage age, so the working stage's timeout is a rule that can
// actually fire rather than one skipped for a zero stage_since.
func stampStageSince(t *testing.T, path string, at time.Time) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stamped := strings.Replace(string(raw), "stage: in-dev\n", "stage: in-dev\nstage_since: "+at.UTC().Format(time.RFC3339Nano)+"\n", 1)
	if stamped == string(raw) {
		t.Fatal("task file has no stage line to stamp")
	}
	if err := os.WriteFile(path, []byte(stamped), 0o644); err != nil {
		t.Fatal(err)
	}
}
