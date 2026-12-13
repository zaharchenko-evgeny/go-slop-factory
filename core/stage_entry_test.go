package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// stageLedger is the effect ledger of a delivery that also records the task's stage entries.
type stageLedger struct {
	core.EffectLedger
	entries int
}

func (s *stageLedger) StageEntries(context.Context, string, core.TaskRef) (int, error) {
	return s.entries, nil
}

func (s *stageLedger) EnterStage(context.Context, string, core.TaskRef) error {
	s.entries++
	return nil
}

// startKey drives one manual delivery through eng with opts and returns the run.start key it handed over.
func startKey(t *testing.T, eng *core.Engine, opts core.ProcessOpts, root string) string {
	t.Helper()
	runs := &recordingRuns{}
	opts.Runs = runs
	if _, err := eng.ProcessEvent(context.Background(), manualDelivery(root).Event, nil, opts); err != nil {
		t.Fatal(err)
	}
	if len(runs.started) != 1 {
		t.Fatalf("started = %v, want one run", runs.started)
	}
	return runs.started[0].Key
}

// claimingRuns refuses a run.start key a run already holds, like runtimekit.RunStore.ClaimRun.
type claimingRuns struct {
	recordingRuns
	keys map[string]bool
}

func (c *claimingRuns) StartRun(ctx context.Context, eff core.Effect, facts core.Facts) error {
	if c.keys[eff.Key] {
		return errors.New("start key held by a run")
	}
	c.keys[eff.Key] = true
	return c.recordingRuns.StartRun(ctx, eff, facts)
}

// nodeEngine decides the one node n's start for every manual event, reading the task's stage entries
// from se like a surface whose journal records them.
func nodeEngine(t *testing.T, tr core.Tracker, se core.StageEntryJournal) *core.Engine {
	t.Helper()
	return replayEngineWith(t, tr, nil, map[string]core.NodeSpec{"n": {Agent: "a", On: []string{core.EventManual}}}, se)
}

// A tracker without history reports no attempt count, so the key takes it from the journal: a task
// that re-enters the stage gets a new key instead of the one its earlier run holds.
func TestRunStartKeyTakesStageEntriesFromTheJournal(t *testing.T) {
	tr := &stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}
	l := &stageLedger{EffectLedger: newMemJournal(), entries: 1}
	eng := nodeEngine(t, tr, l)
	if got := startKey(t, eng, core.ProcessOpts{Ledger: l}, "ev-1"); !strings.HasSuffix(got, ":n:1") {
		t.Fatalf("key = %s, want the first stage entry", got)
	}
	l.entries = 2
	if got := startKey(t, eng, core.ProcessOpts{Ledger: l}, "ev-2"); !strings.HasSuffix(got, ":n:2") {
		t.Fatalf("key = %s, want the second stage entry", got)
	}
}

// A probe tick and the durable tick of the same stage entry must build the same key, and the probe
// must not need any per-call option to find the count: otherwise a node started by a durable tick is
// started again by the next probe.
func TestProbeTickKeysAStartLikeTheDurableTick(t *testing.T) {
	tr := &stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}
	l := &stageLedger{EffectLedger: newMemJournal(), entries: 3}
	eng := nodeEngine(t, tr, l)
	durable := startKey(t, eng, core.ProcessOpts{Ledger: l}, "ev-1")
	probe := startKey(t, eng, core.ProcessOpts{}, "probe-1")
	if durable != probe {
		t.Fatalf("durable = %s, probe = %s, want one key", durable, probe)
	}
}

// A stranded task keeps the run that holds the pre-journal key :0; a probe tick reads the journal's
// count and starts the node again under a key no run holds, with no help from the caller.
func TestProbeTickStartsAStrandedTaskAgain(t *testing.T) {
	tr := &stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}
	l := &stageLedger{EffectLedger: newMemJournal(), entries: 2}
	eng := nodeEngine(t, tr, l)
	runs := &claimingRuns{keys: map[string]bool{"run.start:main:t:T-1:n:0": true}}
	if _, err := eng.ProcessEvent(context.Background(), manualDelivery("probe-1").Event, nil,
		core.ProcessOpts{Runs: runs}); err != nil {
		t.Fatal(err)
	}
	if len(runs.started) != 1 || !strings.HasSuffix(runs.started[0].Key, ":n:2") {
		t.Fatalf("started = %v, want the second stage entry of the node", runs.started)
	}
}

// A tracker that reports attempts keeps them: the journal's count must not override history.
func TestRunStartKeyKeepsTheTrackersAttemptCount(t *testing.T) {
	tr := &stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open", StageAttempts: 4}}
	l := &stageLedger{EffectLedger: newMemJournal(), entries: 1}
	eng := nodeEngine(t, tr, l)
	if got := startKey(t, eng, core.ProcessOpts{Ledger: l}, "ev"); !strings.HasSuffix(got, ":n:4") {
		t.Fatalf("key = %s, want the tracker's attempt count", got)
	}
}

// A stage.set that moves the task records a stage entry, from a synthetic tick too: the entry must
// not depend on which path applied the move, or a probe's entry would reuse the key of the entry
// before it. A stage.set to the stage the task is already in records nothing.
func TestMovingStageSetRecordsAStageEntry(t *testing.T) {
	ctx := context.Background()
	tr := &statefulTracker{stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}}
	l := &stageLedger{EffectLedger: newMemJournal(), entries: 1}
	eng := replayEngineWith(t, tr,
		[]core.RawRule{{ID: "move", On: []string{core.EventManual}, Do: []map[string]any{{core.EffectStageSet: "review"}}}}, nil, l)
	opts := []core.ProcessOpts{{}, {Ledger: l}} // a probe first, then a durable tick
	for i, want := range []int{2, 2} {          // the second stage.set sets the stage the task is already in
		dl := manualDelivery("ev-" + string(rune('a'+i)))
		if _, err := eng.ProcessEvent(ctx, dl.Event, nil, opts[i]); err != nil {
			t.Fatal(err)
		}
		if l.entries != want {
			t.Fatalf("after attempt %d entries = %d, want %d", i+1, l.entries, want)
		}
	}
}

// A stage a probe moved the task into is an entry like any other: the node's next start gets a token
// of its own, so it does not collide with the run of the entry the task came from.
func TestProbeStageMoveGivesTheNodeANewStartKey(t *testing.T) {
	ctx := context.Background()
	tr := &statefulTracker{stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}}
	l := &stageLedger{EffectLedger: newMemJournal(), entries: 1}
	eng := replayEngineWith(t, tr, []core.RawRule{
		{ID: "probe-out", On: []string{core.EventStageChanged}, When: `event.key == "probe-out"`,
			Do: []map[string]any{{core.EffectStageSet: "review"}}},
		{ID: "probe-back", On: []string{core.EventStageChanged}, When: `event.key == "probe-back"`,
			Do: []map[string]any{{core.EffectStageSet: "open"}}},
	}, map[string]core.NodeSpec{"n": {Agent: "a", On: []string{core.EventManual}}}, l)
	first := startKey(t, eng, core.ProcessOpts{Ledger: l}, "ev-1")
	for _, key := range []string{"probe-out", "probe-back"} { // the probes carry no ledger
		ev := core.Event{Key: key, Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "t", ID: "T-1"}}
		if _, err := eng.ProcessEvent(ctx, ev, nil, core.ProcessOpts{}); err != nil {
			t.Fatalf("probe %s: %v", key, err)
		}
	}
	if tr.task.Stage != "open" {
		t.Fatalf("stage = %q, want the probes to move the task back to open", tr.task.Stage)
	}
	if second := startKey(t, eng, core.ProcessOpts{Ledger: l}, "ev-2"); first == second {
		t.Fatalf("key = %s both times, want a new token for the entry the probes made", second)
	}
}
