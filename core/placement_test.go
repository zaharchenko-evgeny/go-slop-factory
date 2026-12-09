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
	native []string
}

func (placedSurface) Name() string { return "placed" }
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
	reg := placedRegistry(t, placedSurface{native: []string{core.EventScheduleTick}})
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
	if verdicts["trigger schedule.tick"] != core.VerdictNative || verdicts["trigger queue.message"] != core.VerdictUnsupported {
		t.Fatalf("placements = %+v", placements)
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
	if len(got) != 1 || got[0].Kind != "queue.message" || got[0].Data["queue"] != nil {
		t.Fatalf("probes = %+v", got)
	}
	if other := core.BridgedProbes(cw, ps, "elsewhere", core.TaskRef{}, ""); len(other) != 0 {
		t.Fatalf("another environment got probes: %+v", other)
	}
}

// A bridged probe must not carry the node's filter values: a matcher prefers a value in the event
// over a fact, so a filter would always match and the node would start on any task.
func TestBridgedProbeFiltersReadFacts(t *testing.T) {
	fromFacts := func(key, want string, ev core.Event, facts core.Facts) (bool, bool) {
		if key != "queue" {
			return false, false
		}
		if v, ok := ev.Data[key]; ok {
			return v == want, true
		}
		return facts.Task.Fields[key] == want, true
	}
	reg := seamReg(t, core.Domain{Name: "q", Filter: fromFacts, Events: []core.EventSpec{{Kind: "queue.message", Pollable: true, Filters: []string{"queue"}}}})
	def := seamDef(nil, core.NodeSpec{On: []string{"queue.message"}, Filters: map[string]string{"queue": "a"}})
	withSurface(&def)
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	ps := core.TriggerSites(cw)
	for i := range ps {
		ps[i].Verdict = core.VerdictBridged
	}
	probes := core.BridgedProbes(cw, ps, "main", core.TaskRef{Tracker: "t", ID: "1"}, "")
	if len(probes) != 1 {
		t.Fatalf("probes = %+v", probes)
	}
	starts := func(queue string) bool {
		effs, _ := core.Decide(cw, core.Facts{Task: core.TaskFacts{ID: "1", Tracker: "t", Fields: map[string]string{"queue": queue}}}, probes[0])
		return slices.ContainsFunc(effs, func(e core.Effect) bool { return e.Kind == core.EffectRunStart })
	}
	if starts("b") {
		t.Fatal("a task whose queue is not a must not start the node")
	}
	if !starts("a") {
		t.Fatal("a task whose queue is a must start the node")
	}
	// `factory begin` keeps the filter values: it asks whether the node would start for the task.
	if begin := core.NodeProbeEvents(cw, "main", core.TaskRef{Tracker: "t", ID: "1"}, "", "n"); len(begin) != 1 || begin[0].Data["queue"] != "a" {
		t.Fatalf("begin probes = %+v", begin)
	}
}

// A kind has one owner: the owner decides how a surface hosts it, so a second declaration, by a
// domain or by the kernel's own kinds, is an error and registers nothing.
func TestDuplicateEventKindIsARegistrationError(t *testing.T) {
	reg := seamReg(t, core.Domain{Name: "a", Events: []core.EventSpec{{Kind: "a.event"}}})
	for name, d := range map[string]core.Domain{
		"another domain's kind": {Name: "b", Sections: []string{"keep"}, Events: []core.EventSpec{{Kind: "b.event"}, {Kind: "a.event"}}},
		"a kernel kind":         {Name: "c", Sections: []string{"keep"}, Events: []core.EventSpec{{Kind: core.EventStageChanged}}},
	} {
		err := reg.Register(domainPlugin{d})
		if err == nil || !strings.Contains(err.Error(), "event kind") || !strings.Contains(err.Error(), "already registered") {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	// atomic: nothing of the failed domains remains, so their names and sections are free again
	if err := reg.Register(domainPlugin{core.Domain{Name: "b", Sections: []string{"keep"}, Events: []core.EventSpec{{Kind: "b.event"}}}}); err != nil {
		t.Fatalf("a failed registration left state behind: %v", err)
	}
}

// EventsFrom reads the definition, so its duplicates can only be found at Compile.
func TestCompileRejectsEventsFromRedeclaringAKind(t *testing.T) {
	reg := seamReg(t, core.Domain{Name: "src", EventsFrom: func(core.Definition) []core.EventSpec {
		return []core.EventSpec{{Kind: core.EventStageChanged}}
	}})
	_, err := core.Compile(seamDef(nil, core.NodeSpec{On: []string{"x"}}), reg)
	if err == nil || !strings.Contains(err.Error(), `event kind "stage.changed" is declared by both "core" and "src"`) {
		t.Fatalf("err = %v", err)
	}
}
