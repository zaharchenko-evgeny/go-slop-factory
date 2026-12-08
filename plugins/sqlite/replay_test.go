package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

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

// The merge-ready shape across a crash: the first effect turns the rule's guard false, the merge
// fails, and the process dies before it settles. The reopened journal resumes the stored decision.
func TestStoredDecisionSurvivesReopen(t *testing.T) {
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
	eng := &core.Engine{Workflow: cw, Trackers: map[string]core.Tracker{"t": tr}, Now: time.Now}
	dl := delivery("ev")
	dl.Event.Environment = "main"

	p := jpath(t)
	j := openJ(t, p)
	q := core.NewDeliveries(j)
	if _, err := q.Accept(ctx, dl); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Process(ctx, eng, dl, core.ProcessOpts{}); err == nil || tr.count[core.EffectStageSet] != 1 || tr.count["merge"] != 0 {
		t.Fatalf("first attempt: err=%v counts=%v", err, tr.count)
	}
	j.Close() // the process dies before Settle

	j = openJ(t, p)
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
	if n := decisionRows(t, j); n != 0 {
		t.Fatalf("%d decisions left after completion", n)
	}
}

func decisionRows(t *testing.T, j *Journal) int {
	t.Helper()
	var n int
	if err := j.db.QueryRow(`SELECT COUNT(*) FROM decisions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDecisionsAreReplacedAndDeletedWithTheirEvent(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()
	eff := func(key string) core.Effect {
		return core.Effect{Key: key, Kind: "merge", Target: core.Ref{Kind: "pr", Attrs: map[string]string{"branch": "b"}},
			Args: map[string]any{"value": "x"}, Expect: map[string]any{"head": "h1"}}
	}
	if _, ok, err := j.Decision(ctx, "ev", "ev"); ok || err != nil {
		t.Fatal(ok, err)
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
	got, ok, err := j.Decision(ctx, "done", "done")
	if err != nil || !ok || len(got) != 2 || got[1].Key != "b" || got[1].Target.Attr("branch") != "b" || got[1].Expect["head"] != "h1" {
		t.Fatalf("decision = %+v, %v, %v", got, ok, err)
	}
	if err := j.StoreDecision(ctx, "done", "derived|done", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := j.Decision(ctx, "done", "derived|done"); ok {
		t.Fatal("storing no effects must delete the decision")
	}
	if err := j.CompleteEvent(ctx, "done"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := j.Decision(ctx, "done", "done"); ok {
		t.Fatal("completion must delete the decisions")
	}
	if retired, err := j.FailEvent(ctx, "poison", "boom", 2); retired || err != nil {
		t.Fatal(retired, err)
	}
	if n := decisionRows(t, j); n != 2 {
		t.Fatalf("a failed attempt keeps its decisions, rows = %d", n)
	}
	if retired, err := j.FailEvent(ctx, "poison", "boom", 2); !retired || err != nil {
		t.Fatal(retired, err)
	}
	if n := decisionRows(t, j); n != 0 {
		t.Fatalf("retirement must delete the decisions, rows = %d", n)
	}
}

// A journal from before stored decisions gains the table on open.
func TestJournalWithoutDecisionsTableIsMigrated(t *testing.T) {
	p := jpath(t)
	j := openJ(t, p)
	if _, err := j.db.Exec(`DROP TABLE decisions`); err != nil {
		t.Fatal(err)
	}
	j.Close()
	j = openJ(t, p)
	defer j.Close()
	if err := j.StoreDecision(context.Background(), "ev", "ev", []core.Effect{{Key: "k", Kind: "merge"}}); err != nil {
		t.Fatal(err)
	}
}
