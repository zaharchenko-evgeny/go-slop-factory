// Package kittest is the behaviour suite every durable core.DeliveryJournal must pass.
package kittest

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Open opens the journal stored at path; a second Open of the same path sees what the first stored.
type Open func(t *testing.T, path string) core.DeliveryJournal

func delivery(key string) core.Delivery {
	return core.Delivery{Event: core.Event{Key: key, Kind: core.EventManual, Task: core.TaskRef{Tracker: "t", ID: "1"}}}
}

// Run executes the suite. Each subtest opens a fresh path; the suite closes what it opens.
func Run(t *testing.T, open Open) {
	ctx := context.Background()

	t.Run("durable", func(t *testing.T) {
		if j, _ := freshJournal(t, open); !j.Durable() {
			t.Fatal("Durable must report true")
		}
	})

	t.Run("accept is fresh once", func(t *testing.T) {
		j, p := freshJournal(t, open)
		if ok, err := j.AcceptEvent(ctx, delivery("k1")); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if ok, err := j.AcceptEvent(ctx, delivery("k1")); ok || err != nil {
			t.Fatal("duplicate must be rejected", ok, err)
		}
		if _, err := j.AcceptEvent(ctx, core.Delivery{}); err == nil {
			t.Fatal("empty key")
		}
		j = reopenJournal(t, open, j, p)
		if ok, err := j.AcceptEvent(ctx, delivery("k1")); ok || err != nil {
			t.Fatal("a reopened journal must still reject the duplicate", ok, err)
		}
	})

	t.Run("pending, complete and fail then retire", func(t *testing.T) {
		j, p := freshJournal(t, open)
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
		j = reopenJournal(t, open, j, p)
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
		j, _ := freshJournal(t, open)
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
		j, p := freshJournal(t, open)
		if done, err := j.EffectApplied(ctx, "ev", "e1"); done || err != nil {
			t.Fatal(done, err)
		}
		for i := 0; i < 2; i++ { // idempotent
			if err := j.MarkEffectApplied(ctx, "ev", "e1"); err != nil {
				t.Fatal(err)
			}
		}
		j = reopenJournal(t, open, j, p)
		if done, _ := j.EffectApplied(ctx, "ev", "e1"); !done {
			t.Fatal("e1 must be applied for ev")
		}
		if done, _ := j.EffectApplied(ctx, "other", "e1"); done {
			t.Fatal("the ledger is scoped by event key")
		}
	})

	t.Run("stored decisions are replaced and deleted with their event", func(t *testing.T) {
		j, p := freshJournal(t, open)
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
		j = reopenJournal(t, open, j, p)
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

	t.Run("a stored decision is resumed after reopen", func(t *testing.T) { replayAfterReopen(t, open) })

	t.Run("a node starts again when the task re-enters its stage", func(t *testing.T) { startsAgainAfterReentry(t, open) })

	t.Run("a replayed root delivery does not start the node twice", func(t *testing.T) { replayStartsOnce(t, open) })

	t.Run("a node starts again after probes moved its stage", func(t *testing.T) { startsAgainAfterProbeReentry(t, open) })

	t.Run("stage entries advance and survive a reopen", func(t *testing.T) { stageEntriesAdvance(t, open) })
}

// freshJournal opens the journal at a new path and closes it when the test ends.
func freshJournal(t *testing.T, open Open) (core.DeliveryJournal, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "journal")
	j := open(t, p)
	t.Cleanup(func() { j.Close() })
	return j, p
}

// reopenJournal closes j and opens the journal at p again, so the test sees only what j stored.
func reopenJournal(t *testing.T, open Open, j core.DeliveryJournal, p string) core.DeliveryJournal {
	t.Helper()
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = open(t, p)
	t.Cleanup(func() { j.Close() })
	return j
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
