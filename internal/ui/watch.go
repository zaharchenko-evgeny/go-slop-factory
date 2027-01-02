package ui

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Kinds of WatchEvent.
const (
	EventNeedsPerson      = "needs_person"  // the task waits for a person in a way it did not before
	EventTaskOverdue      = "task_overdue"  // its stage ran past the timeout
	EventTaskFinished     = "task_finished" // it reached a final stage
	EventTaskLeft         = "task_left"     // it is no longer a task of the factory, or its end cannot be read
	EventTaskAdded        = "task_added"    // it appeared
	EventStageChanged     = "task_stage_changed"
	EventFactoryError     = "factory_error" // the factory or some of its tasks cannot be read
	EventFactoryRecovered = "factory_recovered"
	EventFactoryStopped   = "factory_stopped" // nothing moves until it starts
	EventFactoryStarted   = "factory_started"
)

// WatchEvent is one change between two overviews.
type WatchEvent struct {
	Kind    string    `json:"kind"`
	At      time.Time `json:"at"`
	Factory string    `json:"factory"`
	Dir     string    `json:"dir"`
	From    string    `json:"from,omitempty"` // the stage before, when it changed
	Error   string    `json:"error,omitempty"`
	Task    *TaskCard `json:"task,omitempty"`
}

// NeedsAttention reports whether a person should hear about the event at once.
func (e WatchEvent) NeedsAttention() bool {
	switch e.Kind {
	case EventTaskAdded, EventStageChanged, EventFactoryRecovered, EventFactoryStarted:
		return false
	}
	return true
}

// WatchCursor is what a watcher has reported, by factory.
type WatchCursor struct {
	Factories map[string]WatchedFactory `json:"factories"`
}

// WatchedFactory is the last known state of one factory.
type WatchedFactory struct {
	Listed  bool                `json:"listed"` // its tasks were read without an error at least once
	Running bool                `json:"running"`
	Seen    bool                `json:"seen"` // its status was read at least once
	Failing bool                `json:"failing"`
	Tasks   map[string]TaskCard `json:"tasks"` // by tracker/id
}

// DiffOverview returns what changed since the cursor and the cursor after it. A factory that is new to the
// cursor reports what needs attention now, so nothing is lost before the first look. Factories
// outside ov stay as they are.
func DiffOverview(prev WatchCursor, ov Overview) ([]WatchEvent, WatchCursor) {
	next := WatchCursor{Factories: maps.Clone(prev.Factories)}
	if next.Factories == nil {
		next.Factories = map[string]WatchedFactory{}
	}
	var events []WatchEvent
	for _, f := range ov.Factories {
		evs, now := diffFactory(prev.Factories[f.Name], f)
		for _, e := range evs {
			e.At, e.Factory, e.Dir = ov.GeneratedAt, f.Name, f.Dir
			events = append(events, e)
		}
		next.Factories[f.Name] = now
	}
	return events, next
}

func diffFactory(old WatchedFactory, f FactorySummary) ([]WatchEvent, WatchedFactory) {
	failure := strings.Join(f.Tasks.Errors, "; ")
	if f.Error != "" {
		failure = f.Error
	}
	// A stopped factory with remote state lists no tasks, which does not mean that it has none.
	whole := failure == "" && (f.Status.Running || f.Tasks.Total > 0)
	now := WatchedFactory{Seen: true, Listed: old.Listed || whole, Running: f.Status.Running, Failing: failure != "", Tasks: map[string]TaskCard{}}
	var events []WatchEvent
	switch {
	case now.Failing && !old.Failing:
		events = append(events, WatchEvent{Kind: EventFactoryError, Error: failure})
	case !now.Failing && old.Failing:
		events = append(events, WatchEvent{Kind: EventFactoryRecovered})
	}
	if f.Error != "" { // neither its status nor its tasks are known
		now.Seen, now.Running, now.Tasks = old.Seen, old.Running, old.Tasks
		return events, now
	}
	switch {
	case !now.Running && (old.Running || !old.Seen && f.Tasks.Total > 0):
		events = append(events, WatchEvent{Kind: EventFactoryStopped})
	case now.Running && old.Seen && !old.Running:
		events = append(events, WatchEvent{Kind: EventFactoryStarted})
	}
	for _, g := range f.Tasks.Stages {
		for _, t := range g.Tasks {
			key := t.Tracker + "/" + t.ID
			before, seen := old.Tasks[key]
			events = append(events, diffTask(before, seen, old.Listed, g.Kind == string(core.StageFinal), t)...)
			now.Tasks[key] = t
		}
	}
	for _, key := range slices.Sorted(maps.Keys(old.Tasks)) {
		if _, ok := now.Tasks[key]; ok {
			continue
		}
		t := old.Tasks[key]
		if !whole {
			now.Tasks[key] = t
			continue
		}
		events = append(events, WatchEvent{Kind: EventTaskLeft, From: t.Stage, Task: &t})
	}
	return events, now
}

// diffTask compares a task with its last known state. final says that its stage is a final one: not every
// tracker closes a task there, so a finished task can stay in the list.
func diffTask(before TaskCard, seen, listed, final bool, t TaskCard) []WatchEvent {
	from := ""
	if seen && before.Stage != t.Stage {
		from = before.Stage
	}
	var events []WatchEvent
	add := func(kind string) { events = append(events, WatchEvent{Kind: kind, From: from, Task: &t}) }
	asked := map[string]bool{}
	for _, w := range before.WaitingOn {
		asked[w.key()] = true
	}
	if slices.ContainsFunc(t.WaitingOn, func(w Wait) bool { return w.Who == WaitPerson && !asked[w.key()] }) {
		add(EventNeedsPerson)
	}
	if t.Overdue && (!before.Overdue || from != "") {
		add(EventTaskOverdue)
	}
	switch {
	case len(events) > 0:
	case final && (from != "" || !seen && listed):
		add(EventTaskFinished)
	case from != "":
		add(EventStageChanged)
	case !seen && listed:
		add(EventTaskAdded)
	}
	return events
}

// key tells one wait for a person from another one of the same task.
func (w Wait) key() string {
	since := ""
	if w.Since != nil {
		since = w.Since.UTC().Format(time.RFC3339Nano)
	}
	return strings.Join([]string{w.Who, w.How, w.Node, w.Group, since}, "\x00")
}

// ResolveLeft turns a task that left the list into a finished one when it is on a final stage now. It
// reports false for a task that left from a final stage: that it finished is known already.
func ResolveLeft(e WatchEvent, d TaskDetail, final []string, err error) (WatchEvent, bool) {
	if slices.Contains(final, e.From) {
		return e, false
	}
	if err != nil {
		e.Error = err.Error()
		return e, true
	}
	t := *e.Task
	t.Stage = cmp.Or(d.Task.Stage, t.Stage)
	t.Title = cmp.Or(d.Task.Title, t.Title)
	t.NeedsReply, t.WaitingOn, t.Overdue = false, nil, false
	t.StageSince = sinceOf(d.Task)
	t.StageAgeMinutes = 0
	e.Task = &t
	if slices.Contains(final, d.Task.Stage) {
		e.Kind = EventTaskFinished
	}
	return e, true
}
