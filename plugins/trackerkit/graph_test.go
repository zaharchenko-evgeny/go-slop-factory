package trackerkit_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// readFailTracker returns facts for known ids and fails the read of anything else, like a tracker
// whose edge check hits an unknown ref.
type readFailTracker struct{ facts map[string]core.TaskFacts }

func (t readFailTracker) Name() string { return "fake" }
func (t readFailTracker) ReadTask(_ context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	f, ok := t.facts[ref.ID]
	if !ok {
		return core.TaskFacts{}, errors.New("not found")
	}
	return f, nil
}
func (t readFailTracker) ListActive(context.Context, map[string]string) ([]core.TaskRef, error) {
	return nil, nil
}
func (t readFailTracker) EnsureStages(context.Context, []string) error { return nil }
func (t readFailTracker) Apply(context.Context, core.Effect) error     { return nil }
func (t readFailTracker) Poll(context.Context, map[string]string, time.Time) ([]core.Event, error) {
	return nil, nil
}

// A tracker read that fails on a dangling blocker still names the edge, so the graph check must
// report it instead of skipping the task.
func TestCheckGraphReportsDanglingBlockerOfUnreadableTask(t *testing.T) {
	facts := core.TaskFacts{ID: "T-1", Tracker: "fake", Stage: "ready", Title: "A"}
	trackerkit.SetTaskData(&facts, trackerkit.TaskInfo{Blockers: []string{"T-404"}})
	tr := readFailTracker{facts: map[string]core.TaskFacts{"T-1": facts}}
	refs := []core.TaskRef{{Tracker: "fake", ID: "T-1"}}

	problems, err := trackerkit.CheckGraph(context.Background(), tr, refs, map[string]bool{"ready": true})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if len(problems) != 1 || problems[0].Kind != trackerkit.GraphDangling || problems[0].Task != "T-1" ||
		!strings.Contains(problems[0].Detail, "T-404") {
		t.Fatalf("problems = %+v, want one dangling T-404 on T-1", problems)
	}
}
