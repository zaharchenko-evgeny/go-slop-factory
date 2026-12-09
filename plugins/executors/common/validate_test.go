package common_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type fakeExecutor struct{ runtimekit.Executor }

func (fakeExecutor) Caps() runtimekit.Caps { return runtimekit.Caps{Isolation: "host"} }

// fakeSurface implements RuntimeSurface with host isolation.
type fakeSurface struct {
	core.Surface
	iso    string
	isoErr error
}

func (fakeSurface) SupportedEffects() []string                  { return nil }
func (s fakeSurface) Isolation(core.Definition) (string, error) { return s.iso, s.isoErr }
func (fakeSurface) RunsHarness(runtimekit.Agent) bool           { return true }

// bareSurface does not implement RuntimeSurface.
type bareSurface struct{ core.Surface }

func (bareSurface) SupportedEffects() []string { return nil }

func build(minIsolation string, executors map[string]runtimekit.ExecutorConfig) (*core.CompiledWorkflow, *core.Registry, error) {
	reg := core.NewRegistry()
	if err := reg.Register(runtimekit.Plugin()); err != nil {
		return nil, nil, err
	}
	reg.RegisterDomain(common.Domain())
	runtimekit.RegisterExecutor(reg, "host", func(string, runtimekit.ExecutorConfig) (runtimekit.Executor, error) { return fakeExecutor{}, nil })
	reg.RegisterSurface("fake", func(string, core.SurfaceConfig, *core.Registry) (core.Surface, error) {
		return fakeSurface{iso: "host"}, nil
	})
	def := core.Definition{
		Factory:  runtimekit.Set(core.FactoryConfig{Name: "f", Surface: "fake", Environments: map[string]core.EnvironmentSpec{"main": {}}}, runtimekit.Declared{Agents: map[string]runtimekit.AgentSpec{"opus": {}}, Executors: executors}),
		Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"select": {Agent: "opus", Config: map[string]any{"min_isolation": minIsolation}}}},
	}
	cw, err := core.Compile(def, reg)
	return cw, reg, err
}

func validate(t *testing.T, minIsolation string, executors map[string]runtimekit.ExecutorConfig) []error {
	t.Helper()
	cw, reg, err := build(minIsolation, executors)
	if err != nil {
		t.Fatal(err)
	}
	return core.ValidateAgainstRegistry(cw, reg, "fake")
}

func contains(errs []error, sub string) bool {
	for _, err := range errs {
		if strings.Contains(err.Error(), sub) {
			return true
		}
	}
	return false
}

// min_isolation takes only the isolation tiers, never an executor name.
func TestMinIsolationTiers(t *testing.T) {
	for level, ok := range map[string]bool{"": true, "host": true, "container": true, "microvm": true, "docker": false, "sandbox": false} {
		if _, _, err := build(level, nil); (err == nil) != ok || err != nil && !strings.Contains(err.Error(), "invalid min_isolation") {
			t.Errorf("min_isolation %q: compile error = %v", level, err)
		}
	}
}

func TestNodeNeedsMoreIsolationThanSurfaceProvides(t *testing.T) {
	if errs := validate(t, "container", nil); !contains(errs, `node "select" requires isolation "container", but surface "fake" provides "host"`) {
		t.Fatalf("errs = %v", errs)
	}
	if errs := validate(t, "host", nil); len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
}

func TestUnknownExecutorType(t *testing.T) {
	errs := validate(t, "", map[string]runtimekit.ExecutorConfig{"x": {Type: "nope"}})
	if !contains(errs, `executor "x": unknown type "nope"`) {
		t.Fatalf("errs = %v", errs)
	}
}

func TestSurfaceWithoutRuntimeSurfaceFailsClosed(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(runtimekit.Plugin()); err != nil {
		t.Fatal(err)
	}
	reg.RegisterDomain(common.Domain())
	reg.RegisterSurface("bare", func(string, core.SurfaceConfig, *core.Registry) (core.Surface, error) { return bareSurface{}, nil })

	run := func(agents map[string]runtimekit.AgentSpec, nodes map[string]core.NodeSpec) []error {
		t.Helper()
		def := core.Definition{
			Factory:  runtimekit.Set(core.FactoryConfig{Name: "f", Surfaces: map[string]core.SurfaceConfig{"s": {Type: "bare"}}}, runtimekit.Declared{Agents: agents}),
			Workflow: core.WorkflowConfig{Nodes: nodes},
		}
		cw, err := core.Compile(def, reg)
		if err != nil {
			t.Fatal(err)
		}
		return core.ValidateAgainstRegistry(cw, reg, "s")
	}

	// Agent node on surface lacking RuntimeSurface fails closed and names the surface type.
	errs := run(map[string]runtimekit.AgentSpec{"opus": {}}, map[string]core.NodeSpec{"select": {Agent: "opus", Config: map[string]any{"min_isolation": "container"}}})
	if len(errs) != 1 || !contains(errs, `surface "s" (type "bare") does not implement RuntimeSurface`) {
		t.Fatalf("agent node errs = %v", errs)
	}
	// Human-only node with min_isolation still fails closed.
	errs = run(map[string]runtimekit.AgentSpec{"h": {Harness: runtimekit.HarnessHuman}}, map[string]core.NodeSpec{"review": {Agent: "h", Config: map[string]any{"min_isolation": "container"}}})
	if !contains(errs, `surface "s" (type "bare") does not implement RuntimeSurface`) {
		t.Fatalf("human node with min_isolation errs = %v", errs)
	}
	// Human-only node without min_isolation passes.
	if errs := run(map[string]runtimekit.AgentSpec{"h": {Harness: runtimekit.HarnessHuman}}, map[string]core.NodeSpec{"review": {Agent: "h"}}); len(errs) != 0 {
		t.Fatalf("human node without min_isolation errs = %v", errs)
	}
}

func TestInvalidOrErroredSurfaceIsolationFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		surf fakeSurface
		want string
	}{
		{name: "error", surf: fakeSurface{isoErr: errors.New("no executor")}, want: "no executor"},
		{name: "empty", surf: fakeSurface{iso: ""}, want: "invalid isolation tier"},
		{name: "bogus", surf: fakeSurface{iso: "bogus"}, want: "invalid isolation tier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := core.NewRegistry()
			if err := reg.Register(runtimekit.Plugin()); err != nil {
				t.Fatal(err)
			}
			reg.RegisterDomain(common.Domain())
			reg.RegisterSurface("broken", func(string, core.SurfaceConfig, *core.Registry) (core.Surface, error) { return tc.surf, nil })
			def := core.Definition{
				Factory:  runtimekit.Set(core.FactoryConfig{Name: "f", Surface: "broken"}, runtimekit.Declared{Agents: map[string]runtimekit.AgentSpec{"opus": {}}}),
				Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"n": {Agent: "opus"}}},
			}
			cw, err := core.Compile(def, reg)
			if err != nil {
				t.Fatal(err)
			}
			if errs := core.ValidateAgainstRegistry(cw, reg, "broken"); !contains(errs, tc.want) {
				t.Fatalf("errs = %v, want %q", errs, tc.want)
			}
		})
	}
}
