package kittest

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// RunCompletionSuite executes the run completion behaviour suite for a run store that also
// implements runtimekit.RunCompletionStore.
func RunCompletionSuite(t *testing.T, open OpenRuns) {
	t.Run("run completions persist and update cleanly", func(t *testing.T) { completionsPersistAndUpdate(t, open) })
	t.Run("finishing a run keeps its completion until it is cleared", func(t *testing.T) { finishKeepsCompletion(t, open) })
}

type completionStore interface {
	RunStoreCloser
	runtimekit.RunCompletionStore
}

func completions(t *testing.T, j RunStoreCloser) completionStore {
	t.Helper()
	cs, ok := j.(completionStore)
	if !ok {
		t.Fatal("run store does not implement runtimekit.RunCompletionStore")
	}
	return cs
}

func completionsPersistAndUpdate(t *testing.T, open OpenRuns) {
	ctx := context.Background()
	fresh, reopen := runFixtures(open)
	rj, p := fresh(t)
	j := completions(t, rj)
	rec := runtimekit.RunRecord{RunID: "rc-1", Tracker: "t", TaskID: "1", Node: "dev", State: core.RunStateRunning}
	if ok, err := j.ClaimRun(ctx, rec); !ok || err != nil {
		t.Fatal(ok, err)
	}
	comp := runtimekit.RunCompletion{
		State:       core.RunStateSucceeded,
		Outcome:     "done",
		Note:        "ok",
		PublishData: json.RawMessage(`{"branch":"b1"}`),
		Delivery:    core.Delivery{Event: core.Event{Key: "fin:rc-1", Kind: core.EventRunFinished, Task: core.TaskRef{Tracker: "t", ID: "1"}}},
	}
	if ok, err := j.ClaimRunCompletion(ctx, "rc-1", comp); !ok || err != nil {
		t.Fatalf("ClaimRunCompletion: ok=%v err=%v", ok, err)
	}
	if ok, err := j.ClaimRunCompletion(ctx, "rc-1", comp); ok || err != nil {
		t.Fatalf("duplicate ClaimRunCompletion must be refused: ok=%v err=%v", ok, err)
	}
	if ok, err := j.ClaimRunCompletion(ctx, "missing", comp); ok || !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("missing ClaimRunCompletion = %v, %v", ok, err)
	}
	comp.PublishAttempts = 2
	comp.LastPublishErr = "push rejected"
	if err := j.UpdateRunCompletion(ctx, "rc-1", comp); err != nil {
		t.Fatal(err)
	}
	j = completions(t, reopen(t, j, p))
	pending, err := j.ListPendingCompletions(ctx)
	if err != nil || len(pending) != 1 || pending[0].Completion == nil ||
		pending[0].Completion.PublishAttempts != 2 || pending[0].Completion.LastPublishErr != "push rejected" ||
		string(pending[0].Completion.PublishData) != `{"branch":"b1"}` {
		t.Fatalf("pending completions = %+v, %v", pending, err)
	}
	if err := j.ClearRunCompletion(ctx, "rc-1"); err != nil {
		t.Fatal(err)
	}
	if pending, err := j.ListPendingCompletions(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("after clear: pending=%+v err=%v", pending, err)
	}
	if err := j.UpdateRunCompletion(ctx, "rc-1", comp); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("update after clear = %v, want ErrNotFound", err)
	}
}

func finishKeepsCompletion(t *testing.T, open OpenRuns) {
	ctx := context.Background()
	fresh, _ := runFixtures(open)
	rj, _ := fresh(t)
	j := completions(t, rj)
	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "rc-2", Tracker: "t", TaskID: "1", Node: "dev", State: core.RunStateRunning}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	comp := runtimekit.RunCompletion{State: core.RunStateSucceeded, Outcome: "done"}
	if ok, err := j.ClaimRunCompletion(ctx, "rc-2", comp); !ok || err != nil {
		t.Fatalf("ClaimRunCompletion: ok=%v err=%v", ok, err)
	}
	if err := j.FinishRun(ctx, "rc-2", core.RunStateSucceeded, "done", ""); err != nil {
		t.Fatal(err)
	}
	// A crash between FinishRun and the teardown of the run's executor and workspace must leave
	// a record that recovery can still find.
	pending, err := j.ListPendingCompletions(ctx)
	if err != nil || len(pending) != 1 || pending[0].RunID != "rc-2" || pending[0].Active() {
		t.Fatalf("a finished run lost its completion before cleanup: %+v, %v", pending, err)
	}
	if err := j.ClearRunCompletion(ctx, "rc-2"); err != nil {
		t.Fatal(err)
	}
	if pending, err := j.ListPendingCompletions(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("after clear: pending=%+v err=%v", pending, err)
	}
}
