package ui

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func watched(running bool, cards ...TaskCard) FactorySummary {
	f := FactorySummary{Name: "f", Dir: "/f", Status: core.SurfaceStatus{Running: running}}
	for _, c := range cards {
		c.Tracker = "t"
		kind := string(core.StageWorking)
		if c.Stage == "shipped" {
			kind = string(core.StageFinal)
		}
		f.Tasks.Stages = append(f.Tasks.Stages, StageGroup{Stage: c.Stage, Kind: kind, Tasks: []TaskCard{c}})
		f.Tasks.Total++
	}
	return f
}

func asking(id, stage string, at time.Time) TaskCard {
	return TaskCard{ID: id, Stage: stage, WaitingOn: []Wait{{Who: WaitPerson, How: HowComment, Since: &at}}}
}

func TestDiffOverview(t *testing.T) {
	broken := func(f FactorySummary) FactorySummary { f.Error = "no token"; return f }
	partial := func(f FactorySummary) FactorySummary { f.Tasks.Errors = []string{"t/2: 502"}; return f }
	dev := TaskCard{ID: "1", Stage: "dev"}
	late := TaskCard{ID: "1", Stage: "dev", Overdue: true}
	shipped := TaskCard{ID: "1", Stage: "shipped"}
	later := now.Add(time.Minute)
	for _, tc := range []struct {
		name string
		look []FactorySummary
		want []string // the events of each look
	}{
		{"the first look reports what needs attention", []FactorySummary{watched(true, dev, asking("2", "ask", now), TaskCard{ID: "3", Stage: "dev", Overdue: true})},
			[]string{"needs_person:2 task_overdue:3"}},
		{"nothing twice", []FactorySummary{watched(true, late, asking("2", "ask", now)), watched(true, late, asking("2", "ask", now))},
			[]string{"task_overdue:1 needs_person:2", ""}},
		{"a new question of the same task", []FactorySummary{watched(true, asking("1", "ask", now)), watched(true, asking("1", "ask", later))},
			[]string{"needs_person:1", "needs_person:1"}},
		{"a task appears, moves and leaves", []FactorySummary{watched(true), watched(true, dev), watched(true, TaskCard{ID: "1", Stage: "review"}), watched(true)},
			[]string{"", "task_added:1", "task_stage_changed:1<dev", "task_left:1<review"}},
		{"one event for a move that ends in a question", []FactorySummary{watched(true, dev), watched(true, asking("1", "ask", now))},
			[]string{"", "needs_person:1<dev"}},
		{"a final stage that leaves the task open", []FactorySummary{watched(true, dev), watched(true, shipped), watched(true, shipped)},
			[]string{"", "task_finished:1<dev", ""}},
		{"a task that appears and finishes between two looks", []FactorySummary{watched(true), watched(true, shipped)},
			[]string{"", "task_finished:1"}},
		{"the first look leaves out what finished before", []FactorySummary{watched(true, shipped), watched(true, shipped)},
			[]string{"", ""}},
		{"a finished task that is taken up again", []FactorySummary{watched(true, shipped), watched(true, dev)},
			[]string{"", "task_stage_changed:1<shipped"}},
		{"a failing factory loses no task", []FactorySummary{watched(true, dev), broken(watched(false)), broken(watched(false)), watched(true, dev)},
			[]string{"", "factory_error", "", "factory_recovered"}},
		{"a partial list loses no task", []FactorySummary{watched(true, dev, TaskCard{ID: "2", Stage: "dev"}), partial(watched(true, dev)), watched(true, dev)},
			[]string{"", "factory_error", "factory_recovered task_left:2<dev"}},
		{"a factory that fails from the start", []FactorySummary{broken(watched(false)), watched(true, dev, asking("2", "ask", now))},
			[]string{"factory_error", "factory_recovered needs_person:2"}},
		{"a stopped remote factory lists nothing", []FactorySummary{watched(true, dev), watched(false), watched(true, dev)},
			[]string{"", "factory_stopped", "factory_started"}},
		{"a remote factory that was stopped from the start", []FactorySummary{watched(false), watched(true, dev)},
			[]string{"", "factory_started"}},
		{"stopped with tasks", []FactorySummary{watched(false, dev), watched(false, dev)},
			[]string{"factory_stopped", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pos WatchCursor
			for i, f := range tc.look {
				events, next := DiffOverview(pos, Overview{GeneratedAt: now, Factories: []FactorySummary{f}})
				var got []string
				for _, e := range events {
					s := e.Kind
					if e.Task != nil {
						s += ":" + e.Task.ID
					}
					if e.From != "" {
						s += "<" + e.From
					}
					if e.Factory != "f" || e.Dir != "/f" || e.At.IsZero() {
						t.Errorf("event %+v", e)
					}
					got = append(got, s)
				}
				if g := strings.Join(got, " "); g != tc.want[i] {
					t.Errorf("look %d: got %q, want %q", i+1, g, tc.want[i])
				}
				// The cursor survives the file.
				b, err := json.Marshal(next)
				if err != nil {
					t.Fatal(err)
				}
				pos = WatchCursor{}
				if err := json.Unmarshal(b, &pos); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestDiffOverviewKeepsFactoriesOutsideTheSelection(t *testing.T) {
	pos := WatchCursor{Factories: map[string]WatchedFactory{"other": {Seen: true, Tasks: map[string]TaskCard{"t/9": {ID: "9"}}}}}
	events, next := DiffOverview(pos, Overview{Factories: []FactorySummary{watched(true)}})
	if len(events) != 0 || len(next.Factories["other"].Tasks) != 1 || len(pos.Factories) != 1 {
		t.Fatalf("events %+v, next %+v, pos %+v", events, next, pos)
	}
}

func TestResolveLeft(t *testing.T) {
	left := WatchEvent{Kind: EventTaskLeft, From: "merge", Task: &TaskCard{ID: "1", Stage: "merge", NeedsReply: true}}
	done, news := ResolveLeft(left, TaskDetail{Task: core.TaskFacts{Stage: "done"}}, []string{"done"}, nil)
	if !news || done.Kind != EventTaskFinished || done.Task.Stage != "done" || done.Task.NeedsReply || left.Task.Stage != "merge" {
		t.Errorf("finished: %+v %+v", done, done.Task)
	}
	if e, news := ResolveLeft(left, TaskDetail{}, []string{"done"}, errors.New("gone")); !news || e.Kind != EventTaskLeft || e.Error != "gone" || e.Task.Stage != "merge" {
		t.Errorf("unreadable: %+v", e)
	}
	closed := WatchEvent{Kind: EventTaskLeft, From: "done", Task: &TaskCard{ID: "1", Stage: "done"}}
	for _, err := range []error{nil, errors.New("gone")} {
		if e, news := ResolveLeft(closed, TaskDetail{Task: core.TaskFacts{Stage: "done"}}, []string{"done"}, err); news {
			t.Errorf("a task that had finished is reported again: %+v", e)
		}
	}
}
