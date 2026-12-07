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
	ctx := context.Background()
	rec := core.RunRecord{RunID: "r1", Tracker: "t", TaskID: "1"}
	for i := 0; i < 2; i++ { // never refuses, never remembers
		if ok, err := j.ClaimRun(ctx, rec); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if ok, err := j.AcceptEvent(ctx, core.Event{Key: "k"}); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if err := errors.Join(j.UpdateRunState(ctx, "r1", core.RunStateRunning, ""), j.FinishRun(ctx, "r1", core.RunStateSucceeded, "", ""),
		j.RecordPending(ctx, []core.Effect{{Key: "e"}}), j.MarkApplied(ctx, "e"), j.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := j.GetRun(ctx, "r1"); !errors.Is(err, core.ErrNotFound) {
		t.Fatal(err)
	}
	runs, _ := j.ListRuns(ctx, 0)
	act, _ := j.ListActiveRuns(ctx)
	pend, _ := j.PendingEffects(ctx)
	if runs == nil || act == nil || pend == nil || len(runs)+len(act)+len(pend) != 0 {
		t.Fatal(runs, act, pend)
	}
}
