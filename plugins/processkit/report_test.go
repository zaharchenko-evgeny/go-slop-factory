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

const factoryYAML = `
name: f
surface: local
trackers: { t: { adapter: markdown, path: tasks } }
environments: { main: { tracker: t } }
agents: { dev: { harness: claude }, writer: { harness: claude } }
`

const workflowYAML = `
stages:
  final: [done]
  working: { dev: { node: dev, timeout: 20m }, docs: { node: docs, timeout: 20m } }
nodes:
  dev:
    agent: dev
    on: [stage.changed]
    when: task.stage == "dev"
    outcomes: { done: { do: [{ stage.set: done }] } }
    actions:
      update-docs: { do: [{ subtask.start: { stage: docs, title: Update the docs, body: $run.summary } }] }
  docs:
    agent: writer
    on: [stage.changed]
    when: task.stage == "docs"
    outcomes: { done: { do: [{ subtask.report: $run.summary }, { stage.set: done }] } }
`

func engine(t *testing.T, workflow string) (*core.Engine, error) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"factory.yaml": factoryYAML, "workflow.yaml": workflow, "tasks/1.md": "---\nid: \"1\"\ntitle: T\nstage: dev\n---\n"} {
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
		return nil, err
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		return nil, err
	}
	for _, err := range core.ValidateAgainstRegistry(cw, reg, "local") {
		return nil, err
	}
	return core.NewEngine(cw, reg, core.EngineOptions{})
}

func TestAgentAsksAnotherProcessAndHearsBack(t *testing.T) {
	eng, err := engine(t, workflowYAML)
	if err != nil {
		t.Fatal(err)
	}
	tr, _ := eng.Tracker("t")
	send := func(d core.Delivery) {
		t.Helper()
		if _, err := eng.ProcessEvent(t.Context(), d.Event, d.Run, core.ProcessOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(id string) (core.TaskFacts, string) {
		t.Helper()
		tf, err := tr.ReadTask(t.Context(), core.TaskRef{Tracker: "t", ID: id})
		if err != nil {
			t.Fatal(err)
		}
		var all []string
		for _, c := range trackerkit.Comments(tf) {
			all = append(all, c.Body)
		}
		return tf, strings.Join(all, "\n")
	}
	report := func(node, stage, text string) core.OutcomeReport {
		return core.OutcomeReport{Node: node, LaunchStage: stage, Data: map[string]any{"summary": text}}
	}
	parent := core.TaskRef{Tracker: "t", ID: "1"}
	ask := core.ActionDelivery("main", parent, "update-docs", report("dev", "dev", "Describe the new flag."), time.Now())
	send(ask)
	send(ask) // a repeat after a crash opens no second task
	refs, err := tr.ListActive(t.Context(), nil)
	if err != nil || len(refs) != 2 {
		t.Fatalf("tasks %v, %v", refs, err)
	}
	child := refs[0]
	if child.ID == "1" {
		child = refs[1]
	}
	if tf, _ := read(child.ID); tf.Stage != "docs" || !strings.Contains(trackerkit.Body(tf), "Describe the new flag.\n\nPart of #1.") {
		t.Fatalf("%+v", tf)
	}
	if tf, _ := read("1"); tf.Stage != "dev" {
		t.Fatalf("the agent goes on with its own work, but the task is in %s", tf.Stage)
	}
	for _, task := range []core.TaskRef{child, parent} { // a task that nobody opened this way reports to nobody
		rep := report("docs", "docs", "The docs are up to date: https://example.com/pull/7")
		rep.Outcome = "done"
		if task == parent {
			rep.LaunchStage = ""
		}
		send(core.OutcomeDelivery("main", task, rep, time.Now()))
	}
	if _, got := read("1"); got != "The docs are up to date: https://example.com/pull/7" {
		t.Fatalf("got\n%s", got)
	}
}

func TestSubtaskStartNeedsAStageAndATitle(t *testing.T) {
	for old, want := range map[string]string{
		"stage: docs, title":            "needs the stage its tasks start in",
		"title: Update the docs, ":      "needs a title",
		"title: Update the docs, body:": "with each needs the step",
	} {
		edited := map[string]string{"stage: docs, title": "title", "title: Update the docs, ": "", "title: Update the docs, body:": "title: x, each: [a], body:"}[old]
		if _, err := engine(t, strings.Replace(workflowYAML, old, edited, 1)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v, want %q", err, want)
		}
	}
}
