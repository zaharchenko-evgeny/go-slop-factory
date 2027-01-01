package github

import (
	"context"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func TestStageTimeComesFromTheLabelEvents(t *testing.T) {
	f, tr := newFake(t)
	tr.SetStages([]string{"review", "fix"})
	n := f.add("Task", "").Number
	t0 := f.now
	enter := func(stage string, at time.Time) {
		f.mu.Lock()
		f.now = at
		f.mu.Unlock()
		if err := tr.Apply(context.Background(), core.Effect{Kind: core.EffectStageSet, Target: core.Ref{Kind: "task", ID: "1"}, Args: map[string]any{"value": stage}}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() core.TaskFacts {
		tf, err := tr.ReadTask(context.Background(), core.TaskRef{ID: "1"})
		if err != nil {
			t.Fatal(err)
		}
		return tf
	}
	enter("review", t0)
	enter("fix", t0.Add(time.Minute))
	enter("review", t0.Add(2*time.Minute))
	if tf := read(); !tf.StageSince.Equal(f.events[n][2].CreatedAt) || len(trackerkit.History(tf)) != 3 {
		t.Fatalf("since %v, history %v", tf.StageSince, trackerkit.History(tf))
	}
	// The event of the last move is not listed yet: an old time would fire a timer at once.
	f.mu.Lock()
	f.events[n] = f.events[n][:2]
	f.mu.Unlock()
	if tf := read(); !tf.StageSince.IsZero() {
		t.Fatalf("since %v, want unknown", tf.StageSince)
	}
}
