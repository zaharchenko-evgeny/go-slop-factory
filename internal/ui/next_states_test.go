package ui

import (
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func compileTestWorkflow(t *testing.T, wf core.WorkflowConfig) *core.CompiledWorkflow {
	t.Helper()
	reg := core.NewRegistry()
	if err := plugins.RegisterAll(reg); err != nil {
		t.Fatal(err)
	}
	def := core.Definition{
		Factory: core.FactoryConfig{
			Name: "test-factory",
			Environments: map[string]core.EnvironmentSpec{
				"main": {Tracker: "local"},
			},
			Config: map[string]any{
				"agents": map[string]any{
					"dev":      map[string]any{"harness": "human"},
					"notifier": map[string]any{"harness": "human"},
				},
			},
		},
		Workflow: wf,
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return cw
}

func TestStageNextStates(t *testing.T) {
	cw := compileTestWorkflow(t, core.WorkflowConfig{
		Stages: core.StagesConfig{
			Final: []string{"done", "blocked"},
			Waiting: map[string]core.WaitingStageSpec{
				"needs-answers": {Wait: "task.last_human_comment_after_bot"},
			},
			Working: map[string]core.WorkingStageSpec{
				"in-dev": {
					Node:           "implement",
					Timeout:        "60m",
					Evidence:       `task.stage == "in-dev"`,
					NextOnEvidence: "done",
				},
			},
		},
		Rules: []core.RawRule{
			{
				ID:   "resume-answered",
				On:   []string{trackerkit.EventHumanComment},
				When: `task.stage == "needs-answers" && task.last_human_comment_after_bot`,
				Do:   []map[string]any{{"stage.set": "in-dev"}},
			},
		},
		Nodes: map[string]core.NodeSpec{
			"implement": {
				Agent:       "dev",
				Environment: "main",
				On:          []string{"stage.changed"},
				When:        `task.stage == "in-dev"`,
				Outcomes: map[string]core.OutcomeSpec{
					"done": {Do: []map[string]any{{"stage.set": "done"}}},
					"ask":  {Do: []map[string]any{{"stage.set": "needs-answers"}}},
				},
			},
			"notify": {
				Agent:       "notifier",
				Environment: "main",
				After:       []string{"implement"},
				Outcomes:    map[string]core.OutcomeSpec{"sent": {}},
			},
		},
	})

	devNext := StageNextStates(cw, "in-dev", "main")
	if len(devNext) < 4 {
		t.Fatalf("in-dev next states = %+v, expected outcomes + evidence + after", devNext)
	}
	hasKindTarget := func(list []NextTransition, kind, target string) bool {
		for _, tr := range list {
			if tr.Kind == kind && tr.Target == target {
				return true
			}
		}
		return false
	}
	if !hasKindTarget(devNext, "outcome", "done") {
		t.Errorf("missing outcome -> done in %+v", devNext)
	}
	if !hasKindTarget(devNext, "outcome", "needs-answers") {
		t.Errorf("missing outcome -> needs-answers in %+v", devNext)
	}
	if !hasKindTarget(devNext, "evidence", "done") {
		t.Errorf("missing evidence -> done in %+v", devNext)
	}
	if !hasKindTarget(devNext, "after", "node:notify") {
		t.Errorf("missing after -> node:notify in %+v", devNext)
	}

	waitNext := StageNextStates(cw, "needs-answers", "main")
	if !hasKindTarget(waitNext, "wait", "") {
		t.Errorf("missing wait condition in %+v", waitNext)
	}
	if !hasKindTarget(waitNext, "rule", "in-dev") {
		t.Errorf("missing rule -> in-dev in %+v", waitNext)
	}
}

func TestOpenQuestionAndNeedsReply(t *testing.T) {
	now := time.Now().UTC()
	asked := askkit.FormatAskComment(askkit.AskMarker{ID: "ask-1", At: now.Format(time.RFC3339), Node: "intake"}, "Which DB engine?")
	comments := []trackerkit.Comment{
		{ID: "c1", Author: "bot", IsBot: true, Body: asked, CreatedAt: now},
	}
	m, text, open := OpenQuestion(comments)
	if !open || m == nil || m.ID != "ask-1" || text != "Which DB engine?" {
		t.Fatalf("OpenQuestion = (%+v, %q, %v), want open ask-1", m, text, open)
	}
	tf := core.TaskFacts{Stage: "in-dev", Data: map[string]any{"comments": comments}}
	if !TaskNeedsReply(tf, nil) {
		t.Errorf("expected TaskNeedsReply=true with unanswered question")
	}

	comments = append(comments, trackerkit.Comment{
		ID: "c2", Author: "alice", IsBot: false, Body: "Use SQLite.", CreatedAt: now.Add(time.Minute),
	})
	if _, _, open := OpenQuestion(comments); open {
		t.Errorf("expected OpenQuestion=false after human reply")
	}
	tf.Data["comments"] = comments
	if TaskNeedsReply(tf, nil) {
		t.Errorf("expected TaskNeedsReply=false after human reply")
	}
}
