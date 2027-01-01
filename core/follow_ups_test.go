package core_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// LeaveFollowUps leaves the rules that the next probe of the task matches too. It still decides the
// ones that nobody else would: they read the data of the event, or the task is in a final stage.
func TestLeaveFollowUps(t *testing.T) {
	set := func(l string) []map[string]any { return []map[string]any{{effLabelSet: l}} }
	for _, tc := range []struct{ stage, leave, want string }{
		{"open", "no", "first,by-data,probed"}, {"open", "yes", "first,by-data"}, {"done", "yes", "first,by-data,probed"},
	} {
		cw := compile(t, core.Definition{
			Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}}},
			Workflow: core.WorkflowConfig{
				Stages: core.StagesConfig{Final: []string{"done"}},
				Rules: []core.RawRule{
					{ID: "own", On: []string{core.EventManual}, Do: append(set("first"), map[string]any{core.EffectStageSet: tc.stage})},
					{ID: "by-data", On: []string{evLabelAdded}, When: `event.label == "first"`, Do: set("by-data")},
					{ID: "probed", On: []string{evLabelAdded, core.EventStageChanged}, When: `!("probed" in labels)`, Do: set("probed")},
				},
			},
		})
		tr := &statefulTracker{stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "new"}}}
		eng, err := core.NewEngine(cw, nil, core.EngineOptions{Trackers: map[string]core.Tracker{"t": tr}, Now: testNow})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.ProcessEvent(context.Background(), manualDelivery("m").Event, nil, core.ProcessOpts{LeaveFollowUps: tc.leave == "yes"}); err != nil {
			t.Fatal(err)
		}
		got := taskLabels(tr.task)
		slices.Sort(got)
		want := strings.Split(tc.want, ",")
		slices.Sort(want)
		if !slices.Equal(got, want) || tr.task.Stage != tc.stage {
			t.Errorf("%+v: labels %v, stage %s", tc, got, tr.task.Stage)
		}
	}
}
