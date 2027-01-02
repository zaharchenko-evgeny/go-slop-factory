package local_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// watchedState drives a tracker whose Poll reports the changes the test announces.
type watchedState struct {
	mu     sync.Mutex
	reads  map[string]int
	events []core.Event
	silent bool // Watched says that Poll may miss a change
}

func (s *watchedState) readsOf(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads[id]
}

func (s *watchedState) announce(id, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, core.Event{Key: key, Kind: core.EventStageChanged, Task: core.TaskRef{Tracker: "tasks", ID: id}})
}

type watchedTracker struct {
	core.Tracker
	st *watchedState
}

func (w watchedTracker) ReadTask(ctx context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	w.st.mu.Lock()
	w.st.reads[ref.ID]++
	w.st.mu.Unlock()
	return w.Tracker.ReadTask(ctx, ref)
}

func (w watchedTracker) Poll(context.Context, map[string]string, time.Time) ([]core.Event, error) {
	w.st.mu.Lock()
	defer w.st.mu.Unlock()
	out := w.st.events
	w.st.events = nil
	return out, nil
}

func (w watchedTracker) Watched(_ string, facts core.Facts) (on []core.TaskRef, ok bool) {
	info := trackerkit.ReadTaskData(facts.Task)
	if !info.BlockersClosed {
		for _, id := range info.Blockers {
			on = append(on, core.TaskRef{Tracker: "tasks", ID: id})
		}
	}
	return on, !w.st.silent
}

// restFixture is a factory without pull requests where tasks wait in `parked` for when.
func restFixture(t *testing.T, when string) (*fixture, *watchedState) {
	t.Helper()
	f := newFixture(t, devScript)
	st := &watchedState{reads: map[string]int{}}
	f.reg.RegisterTracker("watched", func(name string, pc core.ProviderConfig) (core.Tracker, error) {
		inner, err := f.reg.NewTracker(name, core.ProviderConfig{Adapter: "markdown", BaseDir: pc.BaseDir, Config: pc.Config})
		return watchedTracker{Tracker: inner, st: st}, err
	})
	f.def.Factory.Trackers["tasks"] = core.ProviderConfig{Adapter: "watched", Config: map[string]any{"path": f.tasksDir}}
	env := f.def.Factory.Environments["main"]
	env.Repos = env.Repos[1:] // the read-only one
	f.def.Factory.Environments["main"] = env
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Waiting: map[string]core.WaitingStageSpec{"parked": {Wait: "false"}, "busy": {Wait: "false"}}},
		Rules: []core.RawRule{{ID: "advance", On: []string{core.EventStageChanged, core.EventScheduleTick},
			When: "task.stage == 'parked' && (" + when + ")", Do: effects{{"stage.set": "done"}}}},
	}
	f.writeTask("T-1", "Waits", "parked")
	return f, st
}

// settled waits until the task is not read for a while and returns how often it was.
func settled(t *testing.T, st *watchedState, id string) int {
	t.Helper()
	last, since := -1, time.Now()
	waitFor(t, "the task is still read on every pass", func() bool {
		if n := st.readsOf(id); n != last {
			last, since = n, time.Now()
		}
		return last > 0 && time.Since(since) > 400*time.Millisecond // eight passes
	})
	return last
}

func (f *fixture) replaceInTask(id, old, text string) {
	f.t.Helper()
	p := filepath.Join(f.tasksDir, id+".md")
	b, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(b), old) {
		f.t.Fatalf("%s does not hold %q (%v):\n%s", p, old, err, b)
	}
	tmp := filepath.Join(f.root, id+".tmp") // a daemon that reads meanwhile sees the old file or the new one
	if err := errors.Join(os.WriteFile(tmp, []byte(strings.Replace(string(b), old, text, 1)), 0o644), os.Rename(tmp, p)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) inStage(id, stage string) func() bool {
	return func() bool {
		b, _ := os.ReadFile(filepath.Join(f.tasksDir, id+".md"))
		return strings.Contains(string(b), "stage: "+stage)
	}
}

func TestWaitingTaskRestsUntilItChanges(t *testing.T) {
	f, st := restFixture(t, "task.title == 'Go'")
	startDaemon(t, f)
	settled(t, st, "T-1")
	f.replaceInTask("T-1", "Waits", "Go")
	st.announce("T-1", "changed-1")
	waitFor(t, "the event did not wake the task", f.inStage("T-1", "done"))
}

// A step that asked people waits in a working stage, often for days.
func TestTaskRestsWhilePeopleAreAsked(t *testing.T) {
	f, st := restFixture(t, "false")
	f.def.Factory.Config["groups"] = map[string]any{"owners": map[string]any{"people": map[string]any{"logins": []any{"alice"}}}}
	f.def.Workflow.Stages.Working = map[string]core.WorkingStageSpec{"approval": {Node: "approval", Timeout: "1h"}}
	f.def.Workflow.Nodes = map[string]core.NodeSpec{"approval": {Agent: "owners", On: []string{core.EventStageChanged}, When: "task.stage == 'approval'",
		Outcomes: map[string]core.OutcomeSpec{"merge": {Do: effects{{"stage.set": "done"}}}}}}
	if err := errors.Join(f.reg.Register(processkit.Plugin()), f.reg.Register(groupkit.Plugin()), groupkit.Expand(&f.def)); err != nil {
		t.Fatal(err)
	}
	f.writeTask("T-2", "Asks", "approval")
	startDaemon(t, f)
	settled(t, st, "T-2")
	tr, err := f.reg.NewTracker("tasks", core.ProviderConfig{Adapter: "markdown", Config: map[string]any{"path": f.tasksDir}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.(trackerkit.HumanCommenter).AddHumanComment(t.Context(), core.TaskRef{Tracker: "tasks", ID: "T-2"}, "alice", "merge"); err != nil {
		t.Fatal(err)
	}
	st.announce("T-2", "changed-1")
	waitFor(t, "the answer did not wake the task", f.inStage("T-2", "done"))
}

// The clock changes the decision without any event or request.
func TestRestingTaskWakesForItsTimer(t *testing.T) {
	f, st := restFixture(t, "stage_age_minutes > 0.05") // three seconds
	f.replaceInTask("T-1", "stage: parked", "stage: parked\nstage_since: "+time.Now().UTC().Format(time.RFC3339Nano))
	startDaemon(t, f)
	settled(t, st, "T-1")
	waitFor(t, "the timer did not wake the task", f.inStage("T-1", "done"))
}

func TestRestingTaskWakesWithTheTaskItDependsOn(t *testing.T) {
	f, st := restFixture(t, "task.blockers_closed")
	f.writeTask("T-2", "Blocks", "busy")
	f.replaceInTask("T-1", "stage: parked", "stage: parked\nblockers: [T-2]")
	startDaemon(t, f)
	settled(t, st, "T-1")
	f.replaceInTask("T-2", "stage: busy", "stage: busy\nclosed: true")
	st.announce("T-2", "closed-2")
	waitFor(t, "the closed blocker did not wake the task", f.inStage("T-1", "done"))
}

// Without the promise that Poll reports every change, each pass reads the task as before.
func TestTaskOfASilentTrackerDoesNotRest(t *testing.T) {
	f, st := restFixture(t, "task.title == 'Go'")
	st.silent = true
	startDaemon(t, f)
	waitFor(t, "the task is no longer read", func() bool { return st.readsOf("T-1") > 20 })
	f.replaceInTask("T-1", "Waits", "Go")
	waitFor(t, "the pass missed the change", f.inStage("T-1", "done"))
}
