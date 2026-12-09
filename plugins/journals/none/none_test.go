package none

import (
	"context"
	"errors"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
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
	for i := 0; i < 2; i++ { // never refuses, never remembers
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
	if err := errors.Join(j.CompleteEvent(ctx, "k"), ferr, j.Close()); err != nil || retired {
		t.Fatal(err, retired)
	}
	pend, _ := j.PendingEvents(ctx)
	if pend == nil || len(pend) != 0 {
		t.Fatal(pend)
	}
	if _, ok := j.(runtimekit.RunStore); ok {
		t.Fatal("the none journal keeps no runs")
	}
}
