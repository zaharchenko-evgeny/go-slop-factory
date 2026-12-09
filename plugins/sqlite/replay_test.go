package sqlite

import (
	"context"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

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

// The decide-time stage of a stored stage.set survives the decisions table.
func TestStoredDecisionKeepsDecidedStage(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()
	for _, stage := range []string{"open", ""} {
		in := core.Effect{Key: "k", Kind: core.EffectStageSet, Args: map[string]any{"value": "done"}, DecidedStage: &stage}
		if err := j.StoreDecision(ctx, "ev", "ev", []core.Effect{in}); err != nil {
			t.Fatal(err)
		}
		out, ok, err := j.Decision(ctx, "ev", "ev")
		if err != nil || !ok || len(out) != 1 || out[0].DecidedStage == nil || *out[0].DecidedStage != stage {
			t.Fatalf("stage %q: got %+v ok=%v err=%v", stage, out, ok, err)
		}
		if _, leaked := out[0].Args["decided_stage"]; leaked {
			t.Fatalf("decided_stage in Args: %v", out[0].Args)
		}
	}
}
