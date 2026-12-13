package cli_test

import (
	"strings"
	"testing"
)

// TestTaskStageQueuedNamesTheRequestedStage covers a `task stage` issued while another driver holds
// the task lock: the line names the stage asked for, not the stage the task still has, and the
// command changes nothing now.
func TestTaskStageQueuedNamesTheRequestedStage(t *testing.T) {
	f := newSubmitFactory(t, 0)
	sd := f.stateDir()
	if err := sd.Init(f.dir); err != nil {
		t.Fatal(err)
	}
	lock, err := sd.AcquireTaskLock("md", "T-1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()

	out, err := f.run("task", "stage", "T-1", "done")
	if err != nil {
		t.Fatalf("task stage: %v\n%s", err, out)
	}
	if want := "md:T-1 in-dev -> done (queued"; !strings.Contains(out, want) || !strings.Contains(out, "another driver holds the lock") {
		t.Fatalf("queued line must name the requested stage: want %q in %q", want, out)
	}
	if stage := f.stage(); stage != "in-dev" {
		t.Fatalf("a queued stage must apply nothing, stage = %q", stage)
	}

	if json, err := f.run("--json", "task", "stage", "T-1", "done"); err != nil || !strings.Contains(json, `"queued": true`) || !strings.Contains(json, `"stage": "done"`) {
		t.Fatalf("queued JSON must report the requested stage: %v\n%s", err, json)
	}
	if stage := f.stage(); stage != "in-dev" {
		t.Fatalf("a queued stage must apply nothing, stage = %q", stage)
	}

	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	f.daemonPass()
	if stage := f.stage(); stage != "done" {
		t.Fatalf("the daemon must apply the last requested stage, stage = %q", stage)
	}
}
