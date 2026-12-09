package common_test

import (
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type fakeExecutor struct{ runtimekit.Executor }

func (fakeExecutor) Caps() runtimekit.Caps { return runtimekit.Caps{Isolation: "host"} }

// fakeSurface runs agents on the "host" executor type by default.
type fakeSurface struct{ core.Surface }

func (fakeSurface) ExecutorName() string        { return "" }
func (fakeSurface) DefaultExecutorType() string { return "host" }
func (fakeSurface) SupportedEffects() []string  { return nil }

func build(minIsolation string, executors map[string]runtimekit.ExecutorConfig) (*core.CompiledWorkflow, *core.Registry, error) {
	reg := core.NewRegistry()
	if err := reg.Register(runtimekit.Plugin()); err != nil {
		return nil, nil, err
	}
	reg.RegisterDomain(common.Domain())
	runtimekit.RegisterExecutor(reg, "host", func(string, runtimekit.ExecutorConfig) (runtimekit.Executor, error) { return fakeExecutor{}, nil })
	reg.RegisterSurface("fake", func(string, core.SurfaceConfig, *core.Registry) (core.Surface, error) { return fakeSurface{}, nil })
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

func TestNodeNeedsMoreIsolationThanExecutorProvides(t *testing.T) {
	if errs := validate(t, "container", nil); !contains(errs, `node "select" requires isolation "container", but executor "host" provides "host"`) {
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
