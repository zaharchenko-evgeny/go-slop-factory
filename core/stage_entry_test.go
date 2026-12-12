package core_test

import (
	"context"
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

// startKey drives one manual delivery through eng and returns the run.start key it handed over.
func startKey(t *testing.T, eng *core.Engine, l core.EffectLedger, root string) string {
	t.Helper()
	runs := &recordingRuns{}
	if _, err := eng.ProcessEvent(context.Background(), manualDelivery(root).Event, nil, core.ProcessOpts{Ledger: l, Runs: runs}); err != nil {
		t.Fatal(err)
	}
	if len(runs.started) != 1 {
		t.Fatalf("started = %v, want one run", runs.started)
	}
	return runs.started[0].Key
}

// nodeEngine decides the one node n's start for every manual event.
func nodeEngine(t *testing.T, tr core.Tracker) *core.Engine {
	t.Helper()
	return replayEngine(t, tr, nil, map[string]core.NodeSpec{"n": {Agent: "a", On: []string{core.EventManual}}})
}

// A tracker without history reports no attempt count, so the key takes it from the journal: a task
// that re-enters the stage gets a new key instead of the one its earlier run holds.
func TestRunStartKeyTakesStageEntriesFromTheJournal(t *testing.T) {
	tr := &stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}
	eng := nodeEngine(t, tr)
	l := &stageLedger{EffectLedger: newMemJournal(), entries: 1}
	if got := startKey(t, eng, l, "ev-1"); !strings.HasSuffix(got, ":n:1") {
		t.Fatalf("key = %s, want the first stage entry", got)
	}
	l.entries = 2
	if got := startKey(t, eng, l, "ev-2"); !strings.HasSuffix(got, ":n:2") {
		t.Fatalf("key = %s, want the second stage entry", got)
	}
}

// A tracker that reports attempts keeps them: the journal's count must not override history.
func TestRunStartKeyKeepsTheTrackersAttemptCount(t *testing.T) {
	tr := &stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open", StageAttempts: 4}}
	eng := nodeEngine(t, tr)
	l := &stageLedger{EffectLedger: newMemJournal(), entries: 1}
	if got := startKey(t, eng, l, "ev"); !strings.HasSuffix(got, ":n:4") {
		t.Fatalf("key = %s, want the tracker's attempt count", got)
	}
}

// A stage.set that moves the task records a stage entry; a no-op one records nothing.
func TestMovingStageSetRecordsAStageEntry(t *testing.T) {
	ctx := context.Background()
	tr := &statefulTracker{stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}}
	eng := replayEngine(t, tr,
		[]core.RawRule{{ID: "move", On: []string{core.EventManual}, Do: []map[string]any{{core.EffectStageSet: "review"}}}}, nil)
	l := &stageLedger{EffectLedger: newMemJournal(), entries: 1}
	for i, want := range []int{2, 2} { // the second stage.set sets the stage the task is already in
		dl := manualDelivery("ev-" + string(rune('a'+i)))
		if _, err := eng.ProcessEvent(ctx, dl.Event, nil, core.ProcessOpts{Ledger: l}); err != nil {
			t.Fatal(err)
		}
		if l.entries != want {
			t.Fatalf("after attempt %d entries = %d, want %d", i+1, l.entries, want)
		}
	}
}
