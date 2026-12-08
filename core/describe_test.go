package core_test

import (
	"strings"
	"testing"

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
	if desc.Node != "review" || desc.Output != "read-only" {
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
	if len(ch.Inputs) != 2 || ch.Inputs[0].Flag != "--reason" || ch.Inputs[1].Flag != "--summary" {
		t.Fatalf("expected --reason and --summary inputs, got %+v", ch.Inputs)
	}
	if !strings.Contains(ch.ExampleCmd, "factory outcome changes --reason <reason> --summary <summary>") {
		t.Fatalf("unexpected example cmd: %q", ch.ExampleCmd)
	}

	if err := core.ValidateOutcome(cw, "review", "approve"); err != nil {
		t.Fatalf("expected valid outcome approve, got %v", err)
	}
	if err := core.ValidateOutcome(cw, "review", "bogus"); err == nil || !strings.Contains(err.Error(), "approve, changes") {
		t.Fatalf("expected unknown outcome error listing valid outcomes, got %v", err)
	}
}
