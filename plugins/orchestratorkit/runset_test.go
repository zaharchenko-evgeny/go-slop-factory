package orchestratorkit

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func startEff(node string) core.Effect {
	return core.Effect{Key: "start:" + node, Kind: core.EffectRunStart, Args: map[string]any{"node": node}}
}

func TestRunSetSupersedePreservesNonSupersededCompletion(t *testing.T) {
	oldCancelled := make(chan struct{})
	releaseOld := make(chan struct{})
	releaseKeeper := make(chan struct{})
	keepSent := make(chan struct{})

	rs := newRunSet(context.Background(), func(ctx context.Context, _ core.RunID, _ string, _ core.TaskRef, eff core.Effect, _ core.Facts) (*core.Delivery, error) {
		node := eff.Args["node"].(string)
		if node == "old" {
			<-ctx.Done()
			close(oldCancelled)
			<-releaseOld
			return nil, ctx.Err()
		}
		<-releaseKeeper
		close(keepSent)
		return &core.Delivery{Run: &core.RunFacts{Node: node, Outcome: "done"}}, nil
	})
	rs.grace = 0
	defer rs.Close()

	if !rs.Launch("main", core.TaskRef{ID: "T-1"}, startEff("old"), core.Facts{Task: core.TaskFacts{Stage: "in-dev"}}) {
		t.Fatal("launch old failed")
	}
	if !rs.Launch("main", core.TaskRef{ID: "T-1"}, startEff("keep"), core.Facts{Task: core.TaskFacts{Stage: "in-dev-select"}}) {
		t.Fatal("launch keep failed")
	}

	// While Supersede waits on "old" to finish teardown, "keep" completes first.
	preservedCh := make(chan []runCompletion, 1)
	go func() { preservedCh <- rs.Supersede("in-dev-select") }()

	<-oldCancelled
	close(releaseKeeper)
	<-keepSent
	// Give the keep goroutine a chance to deliver into Supersede before releasing old;
	// whether keep lands in preserved or remains deliverable via Next, it must never be lost.
	close(releaseOld)

	preserved := <-preservedCh
	if len(preserved) == 0 {
		done, ok := rs.Next(context.Background())
		if !ok {
			t.Fatal("non-superseded completion was dropped")
		}
		preserved = append(preserved, done)
	}
	if len(preserved) != 1 || preserved[0].node != "keep" || preserved[0].fin == nil || preserved[0].fin.Run.Outcome != "done" {
		t.Fatalf("preserved = %+v, want [keep]", preserved)
	}
	if rs.Active() != 0 {
		t.Fatalf("active = %d, want 0", rs.Active())
	}
}

func TestRunSetSupersedeLetsARunEndWithinTheGrace(t *testing.T) {
	var cause atomic.Value
	release := make(chan struct{})
	rs := newRunSet(context.Background(), func(ctx context.Context, _ core.RunID, _ string, _ core.TaskRef, _ core.Effect, _ core.Facts) (*core.Delivery, error) {
		<-release
		if err := context.Cause(ctx); err != nil {
			cause.Store(err)
		}
		return nil, nil
	})
	rs.grace = time.Hour
	defer rs.Close()
	rs.Launch("main", core.TaskRef{ID: "T-1"}, startEff("a"), core.Facts{Task: core.TaskFacts{Stage: "in-dev"}})
	time.AfterFunc(20*time.Millisecond, func() { close(release) })
	if kept := rs.Supersede("next"); len(kept) != 0 || rs.Active() != 0 || cause.Load() != nil {
		t.Fatalf("kept %+v, active %d, cause %v: want the run drained without a cancel", kept, rs.Active(), cause.Load())
	}
}

func TestRunSetRejectsBusyNodeAndCloseDrainsAll(t *testing.T) {
	var tornDown atomic.Int32
	started := make(chan struct{}, 2)

	rs := newRunSet(context.Background(), func(ctx context.Context, _ core.RunID, _ string, _ core.TaskRef, eff core.Effect, _ core.Facts) (*core.Delivery, error) {
		started <- struct{}{}
		<-ctx.Done()
		tornDown.Add(1)
		return nil, ctx.Err()
	})

	if !rs.Launch("main", core.TaskRef{ID: "T-1"}, startEff("a"), core.Facts{Task: core.TaskFacts{Stage: "in-dev"}}) {
		t.Fatal("first launch of a must succeed")
	}
	if rs.Launch("main", core.TaskRef{ID: "T-1"}, startEff("a"), core.Facts{Task: core.TaskFacts{Stage: "in-dev"}}) {
		t.Fatal("duplicate launch of busy node a must return false")
	}
	if !rs.Launch("main", core.TaskRef{ID: "T-1"}, startEff("b"), core.Facts{Task: core.TaskFacts{Stage: "in-dev"}}) {
		t.Fatal("sibling node b must launch concurrently")
	}
	<-started
	<-started
	rs.Close()
	if tornDown.Load() != 2 || rs.Active() != 0 {
		t.Fatalf("tornDown=%d active=%d, want 2 and 0", tornDown.Load(), rs.Active())
	}
}

func TestRunSetCloseWithCancelledParentPreservesNonCancellationCause(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	started := make(chan struct{})
	var sawCause atomic.Value

	rs := newRunSet(parent, func(ctx context.Context, _ core.RunID, _ string, _ core.TaskRef, _ core.Effect, _ core.Facts) (*core.Delivery, error) {
		close(started)
		<-ctx.Done()
		sawCause.Store(context.Cause(ctx))
		return nil, ctx.Err()
	})
	if !rs.Launch("main", core.TaskRef{ID: "T-1"}, startEff("a"), core.Facts{Task: core.TaskFacts{Stage: "in-dev"}}) {
		t.Fatal("launch failed")
	}
	<-started
	cancelParent()
	rs.Close()

	cause, _ := sawCause.Load().(error)
	if cause == nil || errors.Is(cause, errRunCancelled) {
		t.Fatalf("cause = %v, want non-errRunCancelled shutdown cause", cause)
	}
}
