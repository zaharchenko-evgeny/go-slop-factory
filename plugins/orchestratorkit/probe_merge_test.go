package orchestratorkit

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// decided builds a probe result that applied effects and, optionally, decided run starts.
func decided(keys []string, starts ...string) *core.ProcessResult {
	effs := make([]core.Effect, 0, len(keys))
	for _, k := range keys {
		effs = append(effs, core.Effect{Key: k, Kind: "stage.set"})
	}
	ss := make([]core.Effect, 0, len(starts))
	for _, s := range starts {
		ss = append(ss, core.Effect{Key: s, Kind: core.EffectRunStart})
	}
	return &core.ProcessResult{Tick: &core.TickResult{Effects: effs}, Starts: ss}
}

// A start decided by one probe kind must survive a later kind that decides an unrelated effect: the
// drive launches only what the returned result carries, so dropping it would strand the node.
func TestMergeProbesKeepsEveryKindsStarts(t *testing.T) {
	results := map[string]*core.ProcessResult{
		core.EventStageChanged: decided([]string{"pr.mirror_stage:1"}, "run.start:engine:issues:1:review:0"),
		core.EventScheduleTick: decided([]string{"stage.set:issues:1:local-fix"}),
	}
	var order []string
	got, err := mergeProbes([]string{core.EventStageChanged, core.EventScheduleTick}, func(kind string) (*core.ProcessResult, error) {
		order = append(order, kind)
		return results[kind], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(order) != 2 {
		t.Fatalf("kinds run = %v, want both", order)
	}
	if len(got.Starts) != 1 || got.Starts[0].Key != "run.start:engine:issues:1:review:0" {
		t.Fatalf("starts = %+v, want the start the first kind decided", got.Starts)
	}
	if len(got.Tick.Effects) != 1 || got.Tick.Effects[0].Key != "stage.set:issues:1:local-fix" {
		t.Fatalf("effects = %+v, want the last kind's effects", got.Tick.Effects)
	}
}

// A kind that moved the stage ends the pass, and a start an earlier kind decided for the stage the
// task just left is dropped: launching it would run a node on a stage the task already exited.
func TestMergeProbesDropsStartsOfTheStageItLeft(t *testing.T) {
	first := decided([]string{"stage.set:issues:1:done"})
	first.StageChanged = true
	var order []string
	got, err := mergeProbes([]string{core.EventStageChanged, core.EventScheduleTick}, func(kind string) (*core.ProcessResult, error) {
		order = append(order, kind)
		if kind == core.EventStageChanged {
			return first, nil
		}
		return decided([]string{"should.not.run"}), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(order) != 1 {
		t.Fatalf("kinds run = %v, want only the first", order)
	}
	if len(got.Starts) != 0 {
		t.Fatalf("starts = %+v, want none: they belong to the stage the task left", got.Starts)
	}
	if len(got.Tick.Effects) != 1 {
		t.Fatalf("effects = %+v, want the moving kind's", got.Tick.Effects)
	}
}

// A moving kind keeps its own starts: they belong to the stage the task enters.
func TestMergeProbesKeepsTheMovingKindsOwnStarts(t *testing.T) {
	moving := decided([]string{"stage.set:issues:1:publish"}, "run.start:engine:issues:1:publish:1")
	moving.StageChanged = true
	got, err := mergeProbes([]string{core.EventStageChanged, core.EventScheduleTick}, func(kind string) (*core.ProcessResult, error) {
		if kind == core.EventStageChanged {
			return decided([]string{"pr.mirror_stage:1"}, "run.start:engine:issues:1:review:0"), nil
		}
		return moving, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Starts) != 1 || got.Starts[0].Key != "run.start:engine:issues:1:publish:1" {
		t.Fatalf("starts = %+v, want only the moving kind's", got.Starts)
	}
}

// The same start reached through two kinds is one start, not two launches of the same node.
func TestMergeProbesDeduplicatesStarts(t *testing.T) {
	same := "run.start:engine:issues:1:review:0"
	got, err := mergeProbes([]string{core.EventStageChanged, core.EventScheduleTick}, func(string) (*core.ProcessResult, error) {
		return decided([]string{"e"}, same), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Starts) != 1 {
		t.Fatalf("starts = %+v, want one", got.Starts)
	}
}

// Every kind deciding nothing is no result, which is what lets the drive probe again rather than
// treat an empty pass as progress.
func TestMergeProbesReturnsNilWhenNothingDecides(t *testing.T) {
	got, err := mergeProbes([]string{core.EventStageChanged}, func(string) (*core.ProcessResult, error) {
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("got %+v, want nil", got)
	}
}
