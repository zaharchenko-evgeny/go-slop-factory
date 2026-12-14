package air_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// Air keeps no journal and runs the automations itself: a reconcile tick applies at once, queues
// nothing, and two ticks of one task call no agent through Air (in a session the session is the run).
func TestSubmitReconcilesWithoutAnAgentOrAJournal(t *testing.T) {
	e := newEnv(t)
	t.Setenv("AIR_SESSION", "1")
	ref := e.writeTask("T-1", "todo")
	applied := 0
	for _, key := range []string{"tick-1", "tick-2"} {
		sub, err := e.surf.Submit(context.Background(), e.def, core.Delivery{Event: core.Event{
			Key: key, Kind: core.EventStageChanged, Environment: "main", Task: ref}})
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if sub.Queued {
			t.Fatalf("%s: Air queues nothing, got %+v", key, sub)
		}
		if sub.Tick != nil {
			applied += len(sub.Tick.Effects)
		}
	}
	if applied == 0 {
		t.Fatal("the reconcile ticks applied nothing")
	}
	if len(e.fake.requests) != 0 || len(e.fake.runs) != 0 {
		t.Fatalf("a session tick must not call Air: requests %v, runs %v", e.fake.requests, e.fake.runs)
	}
}

// A timed-out stage retries on every reconcile tick. Air lists no active runs, so the pass can never
// tell a running agent from a lost one: run.start is acknowledged, and no Air run starts. A node
// starts on Air from its own trigger, never from the reconcile pass (place.go noNodeStart).
func TestSubmitReconcileStartsNoAirRun(t *testing.T) {
	e := newEnv(t)
	e.apply()
	t.Setenv("AIR_GATEWAY_INVOKE", "1") // outside a session, a node start would fire Run Now
	ref := e.writeStaleTask("T-1", "todo")
	for _, key := range []string{"tick-1", "tick-2"} {
		sub, err := e.surf.Submit(context.Background(), e.def, core.Delivery{Event: core.Event{
			Key: key, Kind: core.EventScheduleTick, Environment: "main", Task: ref}})
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if sub.Tick == nil || len(sub.Tick.Effects) == 0 {
			t.Fatalf("%s: the timed-out stage decided no retry: %+v", key, sub.Tick)
		}
	}
	if len(e.fake.runs) != 0 {
		t.Fatalf("reconcile ticks started Air runs: %v", e.fake.runs)
	}
}

// Satisfied evidence moves the same task once on the reconcile path, without an agent run.
func TestSubmitReconcileAdvancesOnEvidence(t *testing.T) {
	e := newEnv(t)
	stage := e.def.Workflow.Stages.Working["todo"]
	stage.Evidence = "task.title != ''"
	stage.NextOnEvidence = "in-review"
	e.def.Workflow.Stages.Working["todo"] = stage
	t.Setenv("AIR_GATEWAY_INVOKE", "1") // an evidence move starts nothing either
	ref := e.writeStaleTask("T-1", "todo")
	for _, key := range []string{"tick-1", "tick-2"} {
		sub, err := e.surf.Submit(context.Background(), e.def, core.Delivery{Event: core.Event{
			Key: key, Kind: core.EventScheduleTick, Environment: "main", Task: ref}})
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if got := sub.Tick.Applied; got != map[string]int{"tick-1": 1, "tick-2": 0}[key] {
			t.Fatalf("%s: applied = %d, want one stage move then nothing: %+v", key, got, sub.Tick)
		}
	}
	tf := e.readTask(ref)
	if tf.Stage != "in-review" || len(trackerkit.History(tf)) != 1 {
		t.Fatalf("task = stage %q, history %v; want one move to in-review", tf.Stage, trackerkit.History(tf))
	}
	if len(e.fake.runs) != 0 {
		t.Fatalf("a reconcile move started an Air run: %v", e.fake.runs)
	}
}

// writeStaleTask writes a task whose stage timeout has passed, so its reconcile retry decides.
func (e *env) writeStaleTask(id, stage string) core.TaskRef {
	e.t.Helper()
	ref := e.writeTask(id, stage)
	stale := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339Nano)
	body := fmt.Sprintf("---\nid: %s\ntitle: Do it\nstage: %s\nstage_since: %q\n---\n\nbody\n", id, stage, stale)
	if err := os.WriteFile(filepath.Join(e.tasks, id+".md"), []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return ref
}

func (e *env) readTask(ref core.TaskRef) core.TaskFacts {
	e.t.Helper()
	tr, err := e.reg.NewTracker(ref.Tracker, e.def.Factory.Trackers[ref.Tracker])
	if err != nil {
		e.t.Fatal(err)
	}
	tf, err := tr.ReadTask(context.Background(), ref)
	if err != nil {
		e.t.Fatal(err)
	}
	return tf
}
