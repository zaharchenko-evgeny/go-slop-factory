package core_test

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// A tracker that counts attempts anew at each visit must still get a new run on the second visit.
func TestSecondVisitOfAStageStartsANewRun(t *testing.T) {
	def := core.Definition{
		Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {}}},
		Workflow: core.WorkflowConfig{Stages: core.StagesConfig{Working: map[string]core.WorkingStageSpec{"build": {Node: "build", Timeout: "1h"}}},
			Nodes: map[string]core.NodeSpec{"build": {Agent: "a", On: []string{core.EventStageChanged}, When: `task.stage == "build"`}}},
	}
	cw, err := core.Compile(def, core.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	key := func(visits int) string {
		effs, _ := core.Decide(cw, core.Facts{Task: core.TaskFacts{Tracker: "t", ID: "1", Stage: "build", StageAttempts: 1, StageVisits: visits}},
			core.Event{Key: "e", Kind: core.EventStageChanged, Environment: "main"})
		if len(effs) != 1 {
			t.Fatalf("decided %v", effs)
		}
		return effs[0].Key
	}
	if key(0) != key(1) || key(1) == key(2) {
		t.Fatalf("keys: unknown %s, first %s, second %s", key(0), key(1), key(2))
	}
}
