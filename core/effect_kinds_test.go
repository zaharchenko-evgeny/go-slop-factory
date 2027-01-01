package core_test

import (
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestCompileRejectsUndeclaredEffectKind(t *testing.T) {
	reg := seamReg(t, core.Domain{Name: "q", Effects: []core.EffectSpec{{Kind: "queue.ack"}}})
	outcome := func(kind string) core.NodeSpec {
		return core.NodeSpec{On: []string{"x"}, Outcomes: map[string]core.OutcomeSpec{"done": {Do: []map[string]any{{kind: "done"}}}}}
	}
	if _, err := core.Compile(seamDef(nil, outcome("queue.ack")), reg); err != nil {
		t.Fatalf("declared effect rejected: %v", err)
	}
	_, err := core.Compile(seamDef(nil, outcome("queue.acc")), reg)
	if err == nil || !strings.Contains(err.Error(), `unknown effect "queue.acc"`) || !strings.Contains(err.Error(), `did you mean "queue.ack"`) {
		t.Fatalf("want unknown effect with a suggestion, got %v", err)
	}
	def := seamDef(nil, core.NodeSpec{On: []string{"x"}})
	def.Workflow.Rules = []core.RawRule{{ID: "r", On: []string{"x"}, Do: []map[string]any{{"stage.sett": "done"}}}}
	if _, err := core.Compile(def, reg); err == nil || !strings.Contains(err.Error(), `rule "r": unknown effect "stage.sett"`) || !strings.Contains(err.Error(), `did you mean "stage.set"`) {
		t.Fatalf("want a rule error with a suggestion, got %v", err)
	}
	def = seamDef(nil, core.NodeSpec{On: []string{"x"}})
	def.Workflow.Settings.Limits.OnExceeded = []map[string]any{{"queue.nope": nil}}
	if _, err := core.Compile(def, reg); err == nil || !strings.Contains(err.Error(), `limits.on_exceeded: unknown effect "queue.nope"`) {
		t.Fatalf("want a limits error, got %v", err)
	}
	if _, err := core.Compile(seamDef(nil, outcome("queue.acc")), nil); err != nil {
		t.Fatalf("without a registry no kind is checked: %v", err)
	}
}
