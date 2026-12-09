package core_test

import (
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"gopkg.in/yaml.v3"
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

func TestCompileAcceptsEffectKindDeclaredByEffectPlugin(t *testing.T) {
	reg := seamReg(t)
	def := seamDef(nil, core.NodeSpec{On: []string{"x"}, Outcomes: map[string]core.OutcomeSpec{"done": {Do: []map[string]any{{"custom.ping": "done"}}}}})
	def.Factory.Effects = map[string]core.EffectPluginConfig{"ping": {Adapter: "exec", Kinds: []string{"custom.ping"}}}
	if _, err := core.Compile(def, reg); err != nil {
		t.Fatalf("plugin-declared kind rejected: %v", err)
	}
}

func TestEffectPluginKindsAreTyped(t *testing.T) {
	var fc core.FactoryConfig
	src := "effects:\n  ping:\n    adapter: exec\n    kinds: [custom.ping, audit.record]\n    command: ./ping\n"
	if err := yaml.Unmarshal([]byte(src), &fc); err != nil {
		t.Fatal(err)
	}
	ep := fc.Effects["ping"]
	if ep.Adapter != "exec" || strings.Join(ep.Kinds, ",") != "custom.ping,audit.record" {
		t.Fatalf("typed kinds = %+v", ep)
	}
	if _, ok := ep.Config["kinds"]; ok || ep.Config["command"] != "./ping" {
		t.Fatalf("plugin config = %v; kinds must not stay untyped", ep.Config)
	}
	out, err := yaml.Marshal(ep)
	if err != nil {
		t.Fatal(err)
	}
	var back core.EffectPluginConfig
	if err := yaml.Unmarshal(out, &back); err != nil || strings.Join(back.Kinds, ",") != "custom.ping,audit.record" || back.Config["command"] != "./ping" {
		t.Fatalf("round trip = %+v, %v (%s)", back, err, out)
	}
}
