package core_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestCompileRejectsUndeclaredEventKind(t *testing.T) {
	reg := seamReg(t, core.Domain{Name: "q", Events: []core.EventSpec{{Kind: "queue.message", Filters: []string{"queue"}}, {Kind: "pr.*"}}})
	if _, err := core.Compile(seamDef(nil, core.NodeSpec{On: []string{"queue.message", "pr.closed", core.EventScheduleTick}}), reg); err != nil {
		t.Fatalf("declared kinds rejected: %v", err)
	}
	_, err := core.Compile(seamDef(nil, core.NodeSpec{On: []string{"queue.mesage"}}), reg)
	if err == nil || !strings.Contains(err.Error(), `unknown event "queue.mesage"`) || !strings.Contains(err.Error(), `did you mean "queue.message"`) {
		t.Fatalf("want unknown event with a suggestion, got %v", err)
	}
	def := seamDef(nil, core.NodeSpec{On: []string{"x"}})
	def.Workflow.Rules = []core.RawRule{{ID: "r", On: []string{"totally.made.up"}, Do: []map[string]any{{"stage.set": "done"}}}}
	if _, err := core.Compile(def, reg); err == nil || !strings.Contains(err.Error(), `rule "r": unknown event "totally.made.up"`) {
		t.Fatalf("want a rule error, got %v", err)
	}
	_, err = core.Compile(seamDef(nil, core.NodeSpec{On: []string{"queue.message"}, Filters: map[string]string{"colour": "red"}}), reg)
	if err == nil || !strings.Contains(err.Error(), `unknown filter "colour"`) {
		t.Fatalf("want unknown filter, got %v", err)
	}
	if _, err := core.Compile(seamDef(nil, core.NodeSpec{On: []string{"queue.message"}, Filters: map[string]string{"queue": "a"}}), reg); err != nil {
		t.Fatalf("declared filter rejected: %v", err)
	}
}

// placedSurface says every trigger it is asked about is unsupported, except kinds it lists.
type placedSurface struct {
	core.Surface
	native  []string
	effects []string
}

func (placedSurface) Name() string                 { return "placed" }
func (p placedSurface) SupportedEffects() []string { return p.effects }
func (p placedSurface) Place(cw *core.CompiledWorkflow) []core.Placement {
	out := core.TriggerSites(cw)
	for i, s := range out {
		out[i].Verdict, out[i].Detail = core.VerdictUnsupported, "test surface"
		if slices.Contains(p.native, s.Kind) {
			out[i].Verdict = core.VerdictNative
		}
	}
	return out
}

func withSurface(def *core.Definition) {
	def.Factory.Surfaces = map[string]core.SurfaceConfig{"placed": {Type: "placed"}}
	def.Factory.Environments = map[string]core.EnvironmentSpec{"main": {Tracker: "t"}}
	def.Factory.Trackers = map[string]core.ProviderConfig{"t": {Adapter: "fake"}}
}

func placedRegistry(t *testing.T, surf placedSurface) *core.Registry {
	reg := seamReg(t, core.Domain{Name: "q", Events: []core.EventSpec{{Kind: "queue.message"}}})
	reg.RegisterTracker("fake", func(string, core.ProviderConfig) (core.Tracker, error) { return nil, nil })
	reg.RegisterSurface("placed", func(string, core.SurfaceConfig, *core.Registry) (core.Surface, error) { return surf, nil })
	return reg
}

func TestUnsupportedPlacementIsAValidationError(t *testing.T) {
	def := seamDef(nil, core.NodeSpec{On: []string{"queue.message", core.EventScheduleTick}})
	withSurface(&def)
	reg := placedRegistry(t, placedSurface{native: []string{core.EventScheduleTick}, effects: []string{core.EffectRunStart}})
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	placements, errs := core.ValidateWithPlacement(cw, reg, "placed")
	if len(errs) != 1 {
		t.Fatalf("errs = %v", errs)
	}
	for _, want := range []string{`node "n"`, `"queue.message"`, `surface "placed"`, "fix:", "pollable"} {
		if !strings.Contains(errs[0].Error(), want) {
			t.Errorf("error %q lacks %q", errs[0], want)
		}
	}
	verdicts := map[string]core.Verdict{}
	for _, p := range placements {
		verdicts[p.Part+" "+p.Kind] = p.Verdict
	}
	if verdicts["trigger schedule.tick"] != core.VerdictNative || verdicts["trigger queue.message"] != core.VerdictUnsupported || verdicts["effect run.start"] != core.VerdictNative {
		t.Fatalf("placements = %+v", placements)
	}
}

func TestUnsupportedEffectIsAPlacementError(t *testing.T) {
	def := seamDef(nil, core.NodeSpec{On: []string{"x"}, Outcomes: map[string]core.OutcomeSpec{"done": {Do: []map[string]any{{"stage.set": "done"}}}}})
	withSurface(&def)
	reg := placedRegistry(t, placedSurface{native: []string{"x"}, effects: []string{core.EffectRunStart}})
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	errs := core.ValidateAgainstRegistry(cw, reg, "placed")
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), `effect "stage.set" is not supported on surface "placed"`) {
		t.Fatalf("errs = %v", errs)
	}
}

func TestBridgedProbesReachOnlyOwnersWithoutScheduleTick(t *testing.T) {
	reg := seamReg(t, core.Domain{Name: "q", Events: []core.EventSpec{{Kind: "queue.message", Pollable: true, Filters: []string{"queue"}}}})
	def := seamDef(nil, core.NodeSpec{On: []string{"queue.message"}, Filters: map[string]string{"queue": "a"}})
	withSurface(&def)
	def.Workflow.Nodes["ticked"] = core.NodeSpec{Agent: "bot", On: []string{"queue.message", core.EventScheduleTick}}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	if !cw.Pollable("queue.message") || cw.Pollable("x") {
		t.Fatal("Pollable must follow the declaration")
	}
	ps := core.TriggerSites(cw)
	for i := range ps {
		ps[i].Verdict = core.VerdictBridged
	}
	got := core.BridgedProbes(cw, ps, "main", core.TaskRef{Tracker: "t", ID: "1"}, "")
	if len(got) != 1 || got[0].Kind != "queue.message" || got[0].Data["queue"] != "a" {
		t.Fatalf("probes = %+v", got)
	}
	if other := core.BridgedProbes(cw, ps, "elsewhere", core.TaskRef{}, ""); len(other) != 0 {
		t.Fatalf("another environment got probes: %+v", other)
	}
}
