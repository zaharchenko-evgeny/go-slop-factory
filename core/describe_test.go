package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestDescribeNodeExtractsOutcomesEffectsAndInputs(t *testing.T) {
	def := sampleDefinition(t)
	// Add a comment.put using $run.reason and $run.summary to test input extraction.
	rev := def.Workflow.Nodes["review"]
	rev.Outcomes["changes"] = core.OutcomeSpec{
		Do: []map[string]any{
			{"review.put": map[string]any{"verdict": "request_changes", "body": "$run.summary", "expect": map[string]any{"head": "$pr.head"}}},
			{"comment.put": map[string]any{"body": "$run.reason"}},
			{"stage.set": "changes-requested"},
		},
	}
	def.Workflow.Nodes["review"] = rev

	cw, err := core.Compile(def, testRegistry())
	if err != nil {
		t.Fatal(err)
	}

	desc, err := core.DescribeNode(cw, "review")
	if err != nil {
		t.Fatal(err)
	}
	if desc.Node != "review" {
		t.Fatalf("unexpected header: %+v", desc)
	}
	if len(desc.Outcomes) != 2 {
		t.Fatalf("want 2 outcomes, got %d", len(desc.Outcomes))
	}

	// Outcomes are sorted alphabetically: approve, changes.
	if desc.Outcomes[0].Name != "approve" || desc.Outcomes[0].Else != "changes" {
		t.Fatalf("unexpected approve outcome: %+v", desc.Outcomes[0])
	}
	ch := desc.Outcomes[1]
	if ch.Name != "changes" || len(ch.Effects) != 3 {
		t.Fatalf("unexpected changes outcome: %+v", ch)
	}
	if len(ch.Inputs) != 2 || ch.Inputs[0].Field != "reason" || ch.Inputs[1].Field != "summary" {
		t.Fatalf("expected reason and summary inputs, got %+v", ch.Inputs)
	}
	if ch.Inputs[0].Flag != "--reason" || ch.Stage != "changes-requested" || ch.Command != `factory outcome changes --reason "..." --summary "..."` {
		t.Fatalf("unexpected flag, stage or command: %+v", ch)
	}

	if err := core.ValidateOutcome(cw, "review", "approve"); err != nil {
		t.Fatalf("expected valid outcome approve, got %v", err)
	}
	if err := core.ValidateOutcome(cw, "review", "bogus"); err == nil || !strings.Contains(err.Error(), "approve, changes") {
		t.Fatalf("expected unknown outcome error listing valid outcomes, got %v", err)
	}
}

func TestDescribeNodeArgsAndEnvironmentNeeds(t *testing.T) {
	reg := core.NewRegistry()
	reg.RegisterDomain(core.Domain{
		Name: "pagerduty",
		Effects: []core.EffectSpec{{
			Kind:          "pagerduty.ack",
			DefaultTarget: "task",
			Args: map[string]core.ArgSpec{
				"incident_id": {Type: core.ArgString, Description: "incident identifier"},
				"attempts":    {Type: core.ArgInt, Description: "retry count"},
				"notify":      {Type: core.ArgStringList, Description: "responders"},
			},
			Needs: []string{"secret:PD_TOKEN", "egress:events.pagerduty.com"},
			NeedsFrom: func(def core.Definition, envName string) []string {
				return []string{"secret:ENV_" + strings.ToUpper(envName), "egress:api.pagerduty.com"}
			},
		}},
	})
	def := core.Definition{
		Factory: core.FactoryConfig{
			Name: "fx",
			Environments: map[string]core.EnvironmentSpec{
				"prod":    {Repos: []core.RepoSpec{{Name: "r", URL: "https://example.com/o/r", Write: true}}},
				"staging": {Repos: []core.RepoSpec{{Name: "r", URL: "https://example.com/o/r", Write: true}}},
			},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Nodes: map[string]core.NodeSpec{
				"oncall": {
					Agent:        "bot",
					Environments: []string{"prod"},
					On:           []string{core.EventStageChanged},
					Outcomes: map[string]core.OutcomeSpec{
						"acked": {Do: []map[string]any{{
							"pagerduty.ack": map[string]any{
								"incident_id": "$run.incident",
								"attempts":    "$run.tries",
								"notify":      "$run.responders",
							},
						}}},
					},
				},
			},
		},
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	inputs := core.DescribeInputs(cw, "oncall")
	if len(inputs) != 3 {
		t.Fatalf("want 3 inputs, got %+v", inputs)
	}
	byField := map[string]core.InputSpec{}
	for _, in := range inputs {
		byField[in.Field] = in
	}
	if byField["incident"].Type != core.ArgString || byField["incident"].Description != "incident identifier" {
		t.Fatalf("incident = %+v", byField["incident"])
	}
	if byField["tries"].Type != core.ArgInt || byField["responders"].Type != core.ArgStringList {
		t.Fatalf("types = %+v", byField)
	}
	secs, eg := core.EnvironmentNeeds(cw, "prod")
	if strings.Join(secs, ",") != "ENV_PROD,PD_TOKEN" || strings.Join(eg, ",") != "api.pagerduty.com,events.pagerduty.com" {
		t.Fatalf("prod needs: secrets=%v egress=%v", secs, eg)
	}
	secs, eg = core.EnvironmentNeeds(cw, "staging")
	if len(secs) != 0 || len(eg) != 0 {
		t.Fatalf("staging should have no needs, got secrets=%v egress=%v", secs, eg)
	}
}

func TestActionsApplyWhileTheAgentWorks(t *testing.T) {
	def := sampleDefinition(t)
	rev := def.Workflow.Nodes["review"]
	rev.Actions = map[string]core.ActionSpec{"note": {Description: "You found something.", If: `task.title != ""`, Do: []map[string]any{{"comment.put": map[string]any{"body": "$run.text"}}}}}
	def.Workflow.Nodes["review"] = rev
	cw, err := core.Compile(def, testRegistry())
	if err != nil {
		t.Fatal(err)
	}
	desc, err := core.DescribeNode(cw, "review")
	if err != nil || len(desc.Actions) != 1 || desc.Actions[0].Command != `factory do note --text "..."` || desc.Actions[0].Description != "You found something." {
		t.Fatalf("actions = %+v, %v", desc.Actions, err)
	}
	for _, tc := range []struct{ name, stage, title, want string }{
		{"in the stage", "in-review", "T", "comment.put"},
		{"after the task moved on", "approved", "T", ""},
		{"with a false condition", "in-review", "", ""},
	} {
		d := core.ActionDelivery("jbeval", core.TaskRef{Tracker: "lme", ID: "LME-1"}, "note",
			core.OutcomeReport{Node: "review", LaunchStage: "in-review", Data: map[string]any{"text": "hi"}}, time.Now())
		effs, _ := core.Decide(cw, core.Facts{Task: core.TaskFacts{ID: "LME-1", Tracker: "lme", Stage: tc.stage, Title: tc.title}, Run: d.Run,
			Namespaces: map[string]any{"pr": prFacts{}}}, d.Event)
		got := ""
		if len(effs) == 1 {
			got = effs[0].Kind
		}
		if got != tc.want || got != "" && effs[0].Args["body"] != "hi" {
			t.Errorf("%s: effects = %+v, want %q", tc.name, effs, tc.want)
		}
	}
	for call, want := range map[string]error{
		"factory do note":    core.ValidateOutcome(cw, "review", "note"),
		"factory outcome ap": core.ValidateActionInputs(cw, "review", "approve", "", nil),
		"requires --text":    core.ValidateActionInputs(cw, "review", "note", "", nil),
	} {
		if want == nil || !strings.Contains(want.Error(), call) {
			t.Errorf("error %v, want one that says %q", want, call)
		}
	}
}

func TestCompileRejectsActionsThatEndTheStep(t *testing.T) {
	note := []map[string]any{{"comment.put": "hi"}}
	for name, tc := range map[string]struct {
		action string
		do     []map[string]any
		want   string
	}{
		"moves the task": {"go", []map[string]any{{"stage.set": "done"}}, "declare an outcome"},
		"starts a run":   {"go", []map[string]any{{"run.start": map[string]any{"node": "review"}}}, "still working"},
		"does nothing":   {"go", nil, "declare its effects"},
		"is an outcome":  {"approve", note, "both an outcome and an action"},
		"is no name":     {"a b", note, "becomes a tool"},
	} {
		def := sampleDefinition(t)
		rev := def.Workflow.Nodes["review"]
		rev.Actions = map[string]core.ActionSpec{tc.action: {Do: tc.do}}
		def.Workflow.Nodes["review"] = rev
		if _, err := core.Compile(def, testRegistry()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("an action that %s: %v, want %q", name, err, tc.want)
		}
	}
}
