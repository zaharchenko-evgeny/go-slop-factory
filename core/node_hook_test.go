package core_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

type domainPlugin struct{ d core.Domain }

func (p domainPlugin) Name() string                    { return "p-" + p.d.Name }
func (p domainPlugin) Register(r *core.Registry) error { r.RegisterDomain(p.d); return nil }

func seamDef(factoryCfg map[string]any, node core.NodeSpec) core.Definition {
	node.Agent = "bot"
	return core.Definition{
		Factory: core.FactoryConfig{
			Name:   "seam",
			Config: factoryCfg,
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Nodes:  map[string]core.NodeSpec{"n": node},
		},
	}
}

func seamReg(t *testing.T, domains ...core.Domain) *core.Registry {
	t.Helper()
	reg := core.NewRegistry()
	reg.RegisterDomain(core.Domain{Name: "seam-events", Events: []core.EventSpec{{Kind: "x"}}})
	for _, d := range domains {
		err := reg.Register(domainPlugin{d})
		if err != nil {
			t.Fatalf("register %s: %v", d.Name, err)
		}
	}
	return reg
}

func TestCompileRejectsUnclaimedKeys(t *testing.T) {
	reg := seamReg(t, core.Domain{Name: "a", Sections: []string{"alpha"}, NodeKeys: []string{"beta"}})

	if _, err := core.Compile(seamDef(map[string]any{"alpha": 1}, core.NodeSpec{On: []string{"x"}}), reg); err != nil {
		t.Fatalf("claimed section rejected: %v", err)
	}
	_, err := core.Compile(seamDef(map[string]any{"alpha": 1, "gamma": 2}, core.NodeSpec{}), reg)
	if err == nil || !strings.Contains(err.Error(), `"gamma"`) || !strings.Contains(err.Error(), "alpha") {
		t.Fatalf("want error naming gamma and listing alpha, got %v", err)
	}
	_, err = core.Compile(seamDef(nil, core.NodeSpec{Config: map[string]any{"beta": 1, "delta": 2}}), reg)
	if err == nil || !strings.Contains(err.Error(), `"delta"`) || !strings.Contains(err.Error(), "beta") {
		t.Fatalf("want error naming delta and listing beta, got %v", err)
	}
	if _, err := core.Compile(seamDef(map[string]any{"alpha": 1}, core.NodeSpec{}), nil); err == nil {
		t.Fatal("a nil registry claims no key")
	}
}

func TestDuplicateClaimFailsRegistration(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(domainPlugin{core.Domain{Name: "one", Sections: []string{"s"}, NodeKeys: []string{"k"}}}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []core.Domain{{Name: "two", Sections: []string{"s"}}, {Name: "three", NodeKeys: []string{"k"}}} {
		err := reg.Register(domainPlugin{d})
		if err == nil || !strings.Contains(err.Error(), "already registered by domain \"one\"") {
			t.Fatalf("%s: want duplicate claim error, got %v", d.Name, err)
		}
	}
}

func TestNodeHookContributesTriggersArgsAndProbe(t *testing.T) {
	hook := func(_ core.Definition, name string, node core.NodeSpec) (core.NodePlan, error) {
		var cfg struct {
			Tag string `yaml:"tag"`
		}
		if err := node.Decode(&cfg); err != nil {
			return core.NodePlan{}, err
		}
		return core.NodePlan{
			Triggers:  []core.NodeTrigger{{Suffix: "tag", On: []string{"tag.fired"}, When: `event.tag == "` + cfg.Tag + `"`, Probe: map[string]any{"tag": cfg.Tag}}},
			StartArgs: map[string]any{"tag": cfg.Tag},
		}, nil
	}
	reg := seamReg(t, core.Domain{Name: "tagger", NodeKeys: []string{"tag"}, Node: hook})
	def := seamDef(nil, core.NodeSpec{When: "true", Config: map[string]any{"tag": "hot"}})
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	var rule *core.CompiledRule
	for i := range cw.Rules {
		if cw.Rules[i].ID == "node:n:start:tag" {
			rule = &cw.Rules[i]
		}
	}
	if rule == nil {
		t.Fatalf("no start rule node:n:start:tag in %d rules", len(cw.Rules))
	}
	if rule.WhenSource != `(event.tag == "hot") && (true)` || rule.Do[0].Args["tag"] != "hot" || rule.Do[0].Args["node"] != "n" {
		t.Fatalf("rule = %+v", rule)
	}
	probes := core.NodeProbeEvents(cw, "main", core.TaskRef{}, "", "n")
	if len(probes) != 1 || probes[0].Kind != "tag.fired" || probes[0].Data["tag"] != "hot" {
		t.Fatalf("probes = %+v", probes)
	}
	effs, _ := core.Decide(cw, core.Facts{Env: core.EnvFacts{Name: "main"}}, probes[0])
	if len(effs) != 1 || effs[0].Kind != core.EffectRunStart {
		t.Fatalf("probe did not start the node: %+v", effs)
	}
}

func TestNodeHookManualAndConflicts(t *testing.T) {
	manual := core.Domain{Name: "manual", Node: func(core.Definition, string, core.NodeSpec) (core.NodePlan, error) {
		return core.NodePlan{Manual: true}, nil
	}}
	cw, err := core.Compile(seamDef(nil, core.NodeSpec{On: []string{"x"}}), seamReg(t, manual))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range cw.Rules {
		if strings.Contains(r.ID, ":start") {
			t.Fatalf("manual node got start rule %s", r.ID)
		}
	}

	arg := func(name string) core.Domain {
		return core.Domain{Name: name, Node: func(core.Definition, string, core.NodeSpec) (core.NodePlan, error) {
			return core.NodePlan{StartArgs: map[string]any{"k": 1}}, nil
		}}
	}
	_, err = core.Compile(seamDef(nil, core.NodeSpec{}), seamReg(t, arg("a"), arg("b")))
	if err == nil || !strings.Contains(err.Error(), `"k"`) {
		t.Fatalf("want start arg conflict, got %v", err)
	}
	core0 := core.Domain{Name: "core0", Node: func(core.Definition, string, core.NodeSpec) (core.NodePlan, error) {
		return core.NodePlan{StartArgs: map[string]any{"node": "x"}}, nil
	}}
	if _, err = core.Compile(seamDef(nil, core.NodeSpec{}), seamReg(t, core0)); err == nil {
		t.Fatal("a domain must not override the node start arg")
	}
	bad := core.Domain{Name: "bad", Node: func(core.Definition, string, core.NodeSpec) (core.NodePlan, error) {
		return core.NodePlan{}, errors.New("boom")
	}}
	if _, err = core.Compile(seamDef(nil, core.NodeSpec{}), seamReg(t, bad)); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("hook error lost: %v", err)
	}
}

func TestFactorySectionDecodes(t *testing.T) {
	fc := core.FactoryConfig{Config: map[string]any{"s": map[string]any{"a": 1}, "nil": nil}}
	var got struct{ A int }
	if ok, err := fc.Section("s", &got); !ok || err != nil || got.A != 1 {
		t.Fatalf("Section = %v %v %+v", ok, err, got)
	}
	for _, key := range []string{"missing", "nil"} {
		if ok, err := fc.Section(key, &got); ok || err != nil {
			t.Fatalf("Section(%s) = %v %v", key, ok, err)
		}
	}
}
