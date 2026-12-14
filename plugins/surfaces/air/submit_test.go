package air_test

import (
	"context"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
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
