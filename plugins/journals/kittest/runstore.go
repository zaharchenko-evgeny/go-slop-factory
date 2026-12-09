package kittest

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// RunStoreCloser is a run store that can be closed, which the suites need to reopen it.
type RunStoreCloser interface {
	runtimekit.RunStore
	Close() error
}

// OpenRuns opens the run store at path; a second open of the same path sees what the first stored.
type OpenRuns func(t *testing.T, path string) RunStoreCloser

func runFixtures(open OpenRuns) (fresh func(*testing.T) (RunStoreCloser, string), reopen func(*testing.T, RunStoreCloser, string) RunStoreCloser) {
	fresh = func(t *testing.T) (RunStoreCloser, string) {
		t.Helper()
		p := filepath.Join(t.TempDir(), "journal")
		j := open(t, p)
		t.Cleanup(func() { j.Close() })
		return j, p
	}
	reopen = func(t *testing.T, j RunStoreCloser, p string) RunStoreCloser {
		t.Helper()
		if err := j.Close(); err != nil {
			t.Fatal(err)
		}
		j = open(t, p)
		t.Cleanup(func() { j.Close() })
		return j
	}
	return fresh, reopen
}

// RunStoreSuite executes the run store behaviour suite. Each subtest opens a fresh path.
func RunStoreSuite(t *testing.T, open OpenRuns) {
	t.Run("one active run per task and node", func(t *testing.T) { activeRunPerTaskAndNode(t, open) })
	t.Run("one run per start key, released when cancelled or lost", func(t *testing.T) { oneRunPerStartKey(t, open) })
	t.Run("run counts exclude cancelled runs", func(t *testing.T) { runCountsExcludeCancelled(t, open) })
}

func activeRunPerTaskAndNode(t *testing.T, open OpenRuns) {
	ctx := context.Background()
	fresh, reopen := runFixtures(open)
	j, p := fresh(t)
	a := runtimekit.RunRecord{RunID: "r1", Tracker: "t", TaskID: "1", Node: "implement-a"}
	aDup := runtimekit.RunRecord{RunID: "r1b", Tracker: "t", TaskID: "1", Node: "implement-a"}
	b := runtimekit.RunRecord{RunID: "r2", Tracker: "t", TaskID: "1", Node: "implement-b"}
	other := runtimekit.RunRecord{RunID: "r3", Tracker: "t", TaskID: "2", Node: "implement-a"}
	if ok, err := j.ClaimRun(ctx, a); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := j.ClaimRun(ctx, aDup); ok || err != nil {
		t.Fatal("second active run for same task and node must be refused", ok, err)
	}
	if ok, _ := j.ClaimRun(ctx, a); ok {
		t.Fatal("same run id twice")
	}
	if ok, err := j.ClaimRun(ctx, b); !ok || err != nil {
		t.Fatal("different node on same task must be allowed concurrently", ok, err)
	}
	if ok, _ := j.ClaimRun(ctx, other); !ok {
		t.Fatal("different task is independent")
	}
	if err := j.UpdateRun(ctx, "r1", runtimekit.RunUpdate{State: core.RunStateRunning, ExternalID: "ext-9"}); err != nil {
		t.Fatal(err)
	}
	if err := j.UpdateRun(ctx, "r1", runtimekit.RunUpdate{Recovery: &runtimekit.RunRecovery{SessionID: "saved-session"}}); err != nil {
		t.Fatal(err)
	}
	j = reopen(t, j, p)
	if act, _ := j.ListActiveRuns(ctx); len(act) != 3 {
		t.Fatalf("active=%d, want 3", len(act))
	}
	if err := j.FinishRun(ctx, "r1", core.RunStateSucceeded, "done", "ok"); err != nil {
		t.Fatal(err)
	}
	got, err := j.GetRun(ctx, "r1")
	if err != nil || got.State != core.RunStateSucceeded || got.ExternalID != "ext-9" || got.Recovery == nil || got.Recovery.SessionID != "saved-session" || got.Outcome != "done" || got.FinishedAt.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
	if ok, _ := j.ClaimRun(ctx, aDup); !ok {
		t.Fatal("claim for same node must work after the previous run finished")
	}
	if runs, _ := j.ListRuns(ctx, 2); len(runs) != 2 {
		t.Fatal("limit")
	}
	if _, err := j.GetRun(ctx, "nope"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	if err := j.FinishRun(ctx, "nope", core.RunStateFailed, "", ""); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
}

func oneRunPerStartKey(t *testing.T, open OpenRuns) {
	ctx := context.Background()
	fresh, reopen := runFixtures(open)
	j, p := fresh(t)
	claim := func(id, key string) bool {
		t.Helper()
		ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: core.RunID(id), Tracker: "t", TaskID: "1", Node: "dev", StartKey: key})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	finish := func(id string, st core.RunState) {
		t.Helper()
		if err := j.FinishRun(ctx, core.RunID(id), st, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	for i, st := range []core.RunState{core.RunStateSucceeded, core.RunStateFailed} {
		key := fmt.Sprint("run.start:held-", i)
		if !claim(key+"a", key) {
			t.Fatal("first claim of a key")
		}
		finish(key+"a", st)
		if claim(key+"b", key) {
			t.Fatalf("a %s run holds its start key", st)
		}
	}
	for i, st := range []core.RunState{core.RunStateCancelled, core.RunStateLost} {
		key := fmt.Sprint("run.start:free-", i)
		claim(key+"a", key)
		finish(key+"a", st)
		if !claim(key+"b", key) {
			t.Fatalf("a %s run releases its start key", st)
		}
		finish(key+"b", core.RunStateSucceeded)
	}
	taskless := func(id core.RunID) bool {
		ok, _ := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: id, Node: "hook", StartKey: "run.start:main:hook:ev-1"})
		return ok
	}
	if !taskless("h1") {
		t.Fatal("first taskless claim")
	}
	j = reopen(t, j, p)
	if taskless("h2") {
		t.Fatal("a taskless start key runs once too, also after reopen")
	}
	if got, _ := j.GetRun(ctx, "h1"); got.StartKey != "run.start:main:hook:ev-1" {
		t.Fatalf("start key round trip = %q", got.StartKey)
	}
}

func runCountsExcludeCancelled(t *testing.T, open OpenRuns) {
	ctx := context.Background()
	fresh, _ := runFixtures(open)
	j, _ := fresh(t)
	for i, r := range []struct {
		task, node string
		st         core.RunState
	}{{"1", "dev", core.RunStateSucceeded}, {"1", "dev", core.RunStateFailed}, {"1", "review", core.RunStateSucceeded},
		{"1", "dev", core.RunStateCancelled}, {"2", "dev", core.RunStateSucceeded}, {"1", "dev", core.RunStateRunning}} {
		id := core.RunID("r" + string(rune('a'+i)))
		if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: id, Tracker: "t", TaskID: r.task, Node: r.node}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if r.st != core.RunStateRunning {
			if err := j.FinishRun(ctx, id, r.st, "", ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	c, err := j.CountRuns(ctx, core.TaskRef{Tracker: "t", ID: "1"})
	if err != nil || c.Total != 4 || c.ByNode["dev"] != 3 || c.ByNode["review"] != 1 {
		t.Fatalf("counts = %+v, %v", c, err)
	}
}
