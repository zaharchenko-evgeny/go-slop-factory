package none

import (
	"context"
	"errors"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestNoneJournal(t *testing.T) {
	r := core.NewRegistry()
	if err := r.Register(Plugin()); err != nil {
		t.Fatal(err)
	}
	j, err := r.NewJournal(Name, core.JournalConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if j.Durable() {
		t.Fatal("the none journal stores nothing, so it is not durable")
	}
	ctx := context.Background()
	rec := core.RunRecord{RunID: "r1", Tracker: "t", TaskID: "1"}
	for i := 0; i < 2; i++ { // never refuses, never remembers
		if ok, err := j.ClaimRun(ctx, rec); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if ok, err := j.AcceptEvent(ctx, core.Delivery{Event: core.Event{Key: "k"}}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if err := j.MarkEffectApplied(ctx, "k", "e"); err != nil {
			t.Fatal(err)
		}
		if done, err := j.EffectApplied(ctx, "k", "e"); done || err != nil {
			t.Fatal(done, err)
		}
		if err := j.StoreDecision(ctx, "k", "k", []core.Effect{{Key: "e"}}); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := j.Decision(ctx, "k", "k"); ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	retired, ferr := j.FailEvent(ctx, "k", "boom", 1)
	if err := errors.Join(j.UpdateRun(ctx, "r1", core.RunUpdate{State: core.RunStateRunning}), j.FinishRun(ctx, "r1", core.RunStateSucceeded, "", ""),
		j.CompleteEvent(ctx, "k"), ferr, j.Close()); err != nil || retired {
		t.Fatal(err, retired)
	}
	if _, err := j.GetRun(ctx, "r1"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	runs, _ := j.ListRuns(ctx, 0)
	act, _ := j.ListActiveRuns(ctx)
	pend, _ := j.PendingEvents(ctx)
	counts, _ := j.CountRuns(ctx, core.TaskRef{Tracker: "t", ID: "1"})
	if runs == nil || act == nil || pend == nil || len(runs)+len(act)+len(pend)+counts.Total != 0 {
		t.Fatal(runs, act, pend, counts)
	}
}
