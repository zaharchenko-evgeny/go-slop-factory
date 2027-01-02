package processkit_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const twoProjects = `
name: f
surface: local
trackers: { a: { adapter: markdown, path: a }, w: { adapter: markdown, path: w } }
environments: { api: { tracker: a, description: The server. }, web: { tracker: w } }
agents: { dev: { harness: claude } }
`

// The process has a value named parts of its own.
const splitWorkflow = `
stages:
  final: [done]
  working: { triage: { node: intake, timeout: 20m } }
  waiting:
    ready: { wait: "task.blockers_closed && !holds(subtasks.earlier.open.size() > 0)" }
    split: { wait: holds(subtasks.parts.open.size() == 0) }
rules:
  - { id: start, on: [stage.changed], when: 'task.stage == "ready" && task.blockers_closed && !holds(subtasks.earlier.open.size() > 0)', do: [{ stage.set: done }] }
  - { id: finish, on: [stage.changed], when: 'task.stage == "split" && holds(subtasks.parts.open.size() == 0)', do: [{ stage.set: done }] }
nodes:
  intake:
    agent: dev
    on: [stage.changed]
    when: task.stage == "triage"
    outcomes: { split: { do: [{ subtask.start: { parts: $run.parts, stage: ready } }, { state.set: { key: parts, value: [x, y] } }, { stage.set: split }] } }
`

func TestPartsGoToOtherProjectsAndKeepTheirOrder(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"factory.yaml": twoProjects, "workflow.yaml": splitWorkflow, "a/1.md": "---\nid: \"1\"\ntitle: Big\nstage: triage\n---\n", "w/0.md": "---\nid: \"0\"\ntitle: Other\n---\n"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg := core.NewRegistry()
	if err := plugins.RegisterAll(reg); err != nil {
		t.Fatal(err)
	}
	def, err := plugins.LoadDefinition(reg, dir)
	if err != nil {
		t.Fatal(err)
	}
	if text := def.Workflow.Nodes["intake"].Outcomes["split"].Description; !strings.Contains(text, "`api`: The server.\n  - `web`") {
		t.Errorf("the agent does not learn the projects: %q", text)
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	big := core.TaskRef{Tracker: "a", ID: "1"}
	report := func(parts ...any) error {
		d := core.OutcomeDelivery("api", big, core.OutcomeReport{Node: "intake", Outcome: "split", LaunchStage: "triage", Data: map[string]any{"parts": parts}}, time.Now())
		_, err := eng.ProcessEvent(t.Context(), d.Event, d.Run, core.ProcessOpts{})
		return err
	}
	read := func(ref core.TaskRef) core.TaskFacts {
		t.Helper()
		tr, _ := eng.Tracker(ref.Tracker)
		tf, err := tr.ReadTask(t.Context(), ref)
		if err != nil {
			t.Fatal(err)
		}
		return tf
	}
	open := func() (refs []core.TaskRef) {
		for _, name := range []string{"a", "w"} {
			tr, _ := eng.Tracker(name)
			list, err := tr.ListActive(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, ref := range list {
				if ref != big && ref.ID != "0" {
					refs = append(refs, ref)
				}
			}
		}
		return refs
	}
	// pass gives every task the chance to move, as the daemon does, and returns the titles of those that did.
	pass := func() (moved []string) {
		for _, ref := range append(open(), big) {
			before := read(ref)
			ev := core.Event{Key: ref.String() + time.Now().String(), Kind: core.EventStageChanged, Task: ref, Environment: map[string]string{"a": "api", "w": "web"}[ref.Tracker], At: time.Now()}
			if _, err := eng.ProcessEvent(t.Context(), ev, nil, core.ProcessOpts{}); err != nil {
				t.Fatal(err)
			}
			if read(ref).Stage != before.Stage {
				moved = append(moved, before.Title)
			}
		}
		return moved
	}

	store := map[string]any{"title": "Store", "body": "s"}
	show := map[string]any{"title": "Show", "environment": "web", "after": []any{"Store"}}
	clean := map[string]any{"title": "Clean", "after": []any{"Store", "Show"}}
	for name, parts := range map[string][]any{"no parts": {}, "no title": {store, map[string]any{}}, "same title": {store, store}, "wrong order": {show, store}, "unknown project": {store, map[string]any{"title": "X", "environment": "ios"}}} {
		if err := report(parts...); err == nil || len(open()) != 0 || read(big).Stage != "triage" {
			t.Fatalf("%s: err %v, tasks %v", name, err, open())
		}
	}
	if err := report(store, show, clean); err != nil {
		t.Fatal(err)
	}
	refs := open()
	if len(refs) != 3 || refs[2].Tracker != "w" {
		t.Fatalf("parts: %v", refs)
	}
	if body := trackerkit.Body(read(refs[2])); !strings.Contains(body, "Starts after") || !strings.Contains(body, "Part of") || !strings.Contains(body, "a:1") {
		t.Errorf("the part in the other project does not name its tasks:\n%s", body)
	}
	var order []string
	for range 6 {
		order = append(order, strings.Join(pass(), "+"))
	}
	if got := strings.Trim(strings.Join(order, ","), ","); !strings.HasPrefix(got, "Store") || strings.Index(got, "Show") > strings.Index(got, "Clean") || !strings.HasSuffix(got, "Big") || len(open()) != 0 {
		t.Errorf("order %q, still open %v", got, open())
	}

	// Split again, a part that is over does not count as new work, and the task waits for the new part only.
	tr, _ := eng.Tracker("a")
	if err := tr.Apply(t.Context(), core.Effect{Kind: core.EffectStageSet, Target: core.Ref{Kind: "task", Tracker: "a", ID: "1"}, Args: map[string]any{"value": "triage"}}); err != nil {
		t.Fatal(err)
	}
	if err := report(store); err == nil || !strings.Contains(err.Error(), "is over") || read(big).Stage != "triage" {
		t.Errorf("a finished part was taken again: %v", err)
	}
	if err := report(map[string]any{"title": "Rest"}); err != nil || read(big).Stage != "split" || len(open()) != 1 {
		t.Errorf("second split: %v, open %v", err, open())
	}
}
