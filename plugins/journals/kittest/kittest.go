// Package kittest is the behaviour suite every durable core.Journal must pass.
package kittest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Open opens the journal stored at path; a second Open of the same path sees what the first stored.
type Open func(t *testing.T, path string) core.Journal

func delivery(key string) core.Delivery {
	return core.Delivery{Event: core.Event{Key: key, Kind: core.EventManual, Task: core.TaskRef{Tracker: "t", ID: "1"}}}
}

// Run executes the suite. Each subtest opens a fresh path; the suite closes what it opens.
func Run(t *testing.T, open Open) {
	ctx := context.Background()
	fresh := func(t *testing.T) (core.Journal, string) {
		t.Helper()
		p := filepath.Join(t.TempDir(), "journal")
		j := open(t, p)
		t.Cleanup(func() { j.Close() })
		return j, p
	}
	reopen := func(t *testing.T, j core.Journal, p string) core.Journal {
		t.Helper()
		if err := j.Close(); err != nil {
			t.Fatal(err)
		}
		j = open(t, p)
		t.Cleanup(func() { j.Close() })
		return j
	}

	t.Run("durable", func(t *testing.T) {
		if j, _ := fresh(t); !j.Durable() {
			t.Fatal("Durable must report true")
		}
	})

	t.Run("accept is fresh once", func(t *testing.T) {
		j, p := fresh(t)
		if ok, err := j.AcceptEvent(ctx, delivery("k1")); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if ok, err := j.AcceptEvent(ctx, delivery("k1")); ok || err != nil {
			t.Fatal("duplicate must be rejected", ok, err)
		}
		if _, err := j.AcceptEvent(ctx, core.Delivery{}); err == nil {
			t.Fatal("empty key")
		}
		j = reopen(t, j, p)
		if ok, err := j.AcceptEvent(ctx, delivery("k1")); ok || err != nil {
			t.Fatal("a reopened journal must still reject the duplicate", ok, err)
		}
	})

	t.Run("pending, complete and fail then retire", func(t *testing.T) {
		j, p := fresh(t)
		fin := core.Delivery{
			Event: core.Event{Key: "run.finished|r1", Kind: core.EventRunFinished, Environment: "main",
				Task: core.TaskRef{Tracker: "t", ID: "1"}, Data: map[string]any{"node": "dev", "outcome": "done"}},
			Run: &core.RunFacts{ActiveRunID: "r1", Node: "dev", Outcome: "done", AgentRuns: 2, Data: map[string]any{"summary": "ok"}},
		}
		for _, d := range []core.Delivery{fin, delivery("done"), delivery("poison")} {
			if ok, err := j.AcceptEvent(ctx, d); !ok || err != nil {
				t.Fatal(d.Event.Key, ok, err)
			}
		}
		if err := j.CompleteEvent(ctx, "done"); err != nil {
			t.Fatal(err)
		}
		if err := j.CompleteEvent(ctx, "missing"); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("complete missing = %v", err)
		}
		for i := 1; i <= 3; i++ {
			retired, err := j.FailEvent(ctx, "poison", "boom", 3)
			if err != nil || retired != (i == 3) {
				t.Fatalf("attempt %d: retired=%v err=%v", i, retired, err)
			}
		}
		if _, err := j.FailEvent(ctx, "poison", "again", 3); !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("a retired event takes no more attempts, got %v", err)
		}
		j = reopen(t, j, p)
		pending, err := j.PendingEvents(ctx)
		if err != nil || len(pending) != 1 {
			t.Fatalf("pending = %+v, %v", pending, err)
		}
		got := pending[0]
		if got.Event.Key != fin.Event.Key || got.Event.Environment != "main" || got.Event.Data["outcome"] != "done" ||
			got.Run == nil || got.Run.ActiveRunID != "r1" || got.Run.AgentRuns != 2 || got.Run.Data["summary"] != "ok" {
			t.Fatalf("round trip = %+v run %+v", got, got.Run)
		}
	})

	t.Run("pending events are oldest first", func(t *testing.T) {
		j, _ := fresh(t)
		for _, k := range []string{"b", "a", "c"} {
			if _, err := j.AcceptEvent(ctx, delivery(k)); err != nil {
				t.Fatal(err)
			}
		}
		pending, err := j.PendingEvents(ctx)
		if err != nil || len(pending) != 3 || pending[0].Event.Key != "b" || pending[1].Event.Key != "a" || pending[2].Event.Key != "c" {
			t.Fatalf("pending = %+v, %v", pending, err)
		}
	})

	t.Run("effect ledger", func(t *testing.T) {
		j, p := fresh(t)
		if done, err := j.EffectApplied(ctx, "ev", "e1"); done || err != nil {
			t.Fatal(done, err)
		}
		for i := 0; i < 2; i++ { // idempotent
			if err := j.MarkEffectApplied(ctx, "ev", "e1"); err != nil {
				t.Fatal(err)
			}
		}
		j = reopen(t, j, p)
		if done, _ := j.EffectApplied(ctx, "ev", "e1"); !done {
			t.Fatal("e1 must be applied for ev")
		}
		if done, _ := j.EffectApplied(ctx, "other", "e1"); done {
			t.Fatal("the ledger is scoped by event key")
		}
	})

	t.Run("stored decisions are replaced and deleted with their event", func(t *testing.T) {
		j, p := fresh(t)
		eff := func(key string) core.Effect {
			return core.Effect{Key: key, Kind: "merge", Target: core.Ref{Kind: "pr", Attrs: map[string]string{"branch": "b"}},
				Args: map[string]any{"value": "x"}, Expect: map[string]any{"head": "h1"}}
		}
		decided := func(root, tick string) bool {
			t.Helper()
			_, ok, err := j.Decision(ctx, root, tick)
			if err != nil {
				t.Fatal(err)
			}
			return ok
		}
		if decided("ev", "ev") {
			t.Fatal("no decision is stored yet")
		}
		for _, k := range []string{"done", "poison"} {
			if _, err := j.AcceptEvent(ctx, delivery(k)); err != nil {
				t.Fatal(err)
			}
			for _, tick := range []string{k, "derived|" + k} {
				if err := j.StoreDecision(ctx, k, tick, []core.Effect{eff("old")}); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := j.StoreDecision(ctx, "done", "done", []core.Effect{eff("a"), eff("b")}); err != nil {
			t.Fatal(err)
		}
		j = reopen(t, j, p)
		got, ok, err := j.Decision(ctx, "done", "done")
		if err != nil || !ok || len(got) != 2 || got[1].Key != "b" || got[1].Target.Attr("branch") != "b" || got[1].Expect["head"] != "h1" {
			t.Fatalf("decision = %+v, %v, %v", got, ok, err)
		}
		if err := j.StoreDecision(ctx, "done", "derived|done", nil); err != nil {
			t.Fatal(err)
		}
		if decided("done", "derived|done") {
			t.Fatal("storing no effects must delete the decision")
		}
		if err := j.CompleteEvent(ctx, "done"); err != nil {
			t.Fatal(err)
		}
		if decided("done", "done") {
			t.Fatal("completion must delete the decisions")
		}
		if retired, err := j.FailEvent(ctx, "poison", "boom", 2); retired || err != nil {
			t.Fatal(retired, err)
		}
		if !decided("poison", "poison") || !decided("poison", "derived|poison") {
			t.Fatal("a failed attempt keeps its decisions")
		}
		if retired, err := j.FailEvent(ctx, "poison", "boom", 2); !retired || err != nil {
			t.Fatal(retired, err)
		}
		if decided("poison", "poison") || decided("poison", "derived|poison") {
			t.Fatal("retirement must delete the decisions")
		}
	})

	t.Run("a stored decision is resumed after reopen", func(t *testing.T) {
		replayAfterReopen(t, open)
	})

	t.Run("one active run per task and node", func(t *testing.T) {
		j, p := fresh(t)
		a := core.RunRecord{RunID: "r1", Tracker: "t", TaskID: "1", Node: "implement-a"}
		aDup := core.RunRecord{RunID: "r1b", Tracker: "t", TaskID: "1", Node: "implement-a"}
		b := core.RunRecord{RunID: "r2", Tracker: "t", TaskID: "1", Node: "implement-b"}
		other := core.RunRecord{RunID: "r3", Tracker: "t", TaskID: "2", Node: "implement-a"}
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
		if err := j.UpdateRun(ctx, "r1", core.RunUpdate{State: core.RunStateRunning, ExternalID: "ext-9"}); err != nil {
			t.Fatal(err)
		}
		if err := j.UpdateRun(ctx, "r1", core.RunUpdate{Recovery: &core.RunRecovery{SessionID: "saved-session"}}); err != nil {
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
	})

	t.Run("one run per start key, released when cancelled or lost", func(t *testing.T) {
		j, p := fresh(t)
		claim := func(id, key string) bool {
			t.Helper()
			ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: core.RunID(id), Tracker: "t", TaskID: "1", Node: "dev", StartKey: key})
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
			ok, _ := j.ClaimRun(ctx, core.RunRecord{RunID: id, Node: "hook", StartKey: "run.start:main:hook:ev-1"})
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
	})

	t.Run("run counts exclude cancelled runs", func(t *testing.T) {
		j, _ := fresh(t)
		for i, r := range []struct {
			task, node string
			st         core.RunState
		}{{"1", "dev", core.RunStateSucceeded}, {"1", "dev", core.RunStateFailed}, {"1", "review", core.RunStateSucceeded},
			{"1", "dev", core.RunStateCancelled}, {"2", "dev", core.RunStateSucceeded}, {"1", "dev", core.RunStateRunning}} {
			id := core.RunID("r" + string(rune('a'+i)))
			if ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: id, Tracker: "t", TaskID: r.task, Node: r.node}); !ok || err != nil {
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
	})

	t.Run("run completions persist and update cleanly", func(t *testing.T) {
		j, p := fresh(t)
		rec := core.RunRecord{RunID: "rc-1", Tracker: "t", TaskID: "1", Node: "dev", State: core.RunStateRunning}
		if ok, err := j.ClaimRun(ctx, rec); !ok || err != nil {
			t.Fatal(ok, err)
		}
		comp := core.RunCompletion{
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
		j = reopen(t, j, p)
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
	})

	t.Run("finishing a run keeps its completion until it is cleared", func(t *testing.T) {
		j, _ := fresh(t)
		if ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: "rc-2", Tracker: "t", TaskID: "1", Node: "dev", State: core.RunStateRunning}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		comp := core.RunCompletion{State: core.RunStateSucceeded, Outcome: "done"}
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
	})
}

// stageTracker applies stage.set to its one task and fails the first merge.
type stageTracker struct {
	task       core.TaskFacts
	failMerges int
	count      map[string]int
}

func (s *stageTracker) Name() string { return "t" }
func (s *stageTracker) ReadTask(context.Context, core.TaskRef) (core.TaskFacts, error) {
	return s.task, nil
}
func (s *stageTracker) ListActive(context.Context, map[string]string) ([]core.TaskRef, error) {
	return nil, nil
}
func (s *stageTracker) EnsureStages(context.Context, []string) error { return nil }
func (s *stageTracker) Poll(context.Context, map[string]string, time.Time) ([]core.Event, error) {
	return nil, nil
}
func (s *stageTracker) Apply(_ context.Context, eff core.Effect) error {
	if eff.Kind == "merge" && s.failMerges > 0 {
		s.failMerges--
		return errors.New("code host unavailable")
	}
	s.count[eff.Kind]++
	if eff.Kind == core.EffectStageSet {
		s.task.Stage = eff.Args["value"].(string)
	}
	return nil
}

// replayAfterReopen is the merge-ready shape across a crash: the first effect turns the rule's
// guard false, the merge fails, and the process dies before it settles. The reopened journal
// resumes the stored decision.
func replayAfterReopen(t *testing.T, open Open) {
	ctx := context.Background()
	reg := core.NewRegistry()
	reg.RegisterDomain(core.Domain{Name: "test", Effects: []core.EffectSpec{{Kind: "merge", DefaultTarget: "task", CommitLast: true}}})
	cw, err := core.Compile(core.Definition{
		Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}}},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"merged"}, Waiting: map[string]core.WaitingStageSpec{"approved": {Wait: "false"}}},
			Rules: []core.RawRule{{ID: "merge-ready", On: []string{core.EventManual}, When: `task.stage == "approved"`,
				Do: []map[string]any{{core.EffectStageSet: "merged"}, {"merge": map[string]any{}}}}},
		},
	}, reg)
	if err != nil {
		t.Fatal(err)
	}
	tr := &stageTracker{task: core.TaskFacts{ID: "1", Tracker: "t", Stage: "approved"}, failMerges: 1, count: map[string]int{}}
	eng, err := core.NewEngine(cw, nil, core.EngineOptions{
		Trackers: map[string]core.Tracker{"t": tr},
		Now:      time.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	dl := delivery("ev")
	dl.Event.Environment = "main"

	p := filepath.Join(t.TempDir(), "journal")
	j := open(t, p)
	q := core.NewDeliveries(j)
	if _, err := q.Accept(ctx, dl); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Process(ctx, eng, dl, core.ProcessOpts{}); err == nil || tr.count[core.EffectStageSet] != 1 || tr.count["merge"] != 0 {
		t.Fatalf("first attempt: err=%v counts=%v", err, tr.count)
	}
	j.Close() // the process dies before Settle

	j = open(t, p)
	defer j.Close()
	q = core.NewDeliveries(j)
	pending, err := q.Recover(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if _, err := q.Process(ctx, eng, pending[0], core.ProcessOpts{}); err != nil {
		t.Fatal(err)
	}
	if tr.count[core.EffectStageSet] != 1 || tr.count["merge"] != 1 {
		t.Fatalf("after replay counts = %v, want each effect once", tr.count)
	}
	if _, err := q.Settle(ctx, "ev", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := j.Decision(ctx, "ev", "main|ev"); ok || err != nil {
		t.Fatalf("decision left after completion: ok=%v err=%v", ok, err)
	}
}
