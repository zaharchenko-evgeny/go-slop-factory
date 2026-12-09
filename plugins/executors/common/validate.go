package common

import (
	"fmt"
	"maps"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Domain contributes the executor and isolation checks to core.ValidateAgainstRegistry.
func Domain() core.Domain {
	return core.Domain{Name: "executors", Validate: validate}
}

func validate(cw *core.CompiledWorkflow, reg *core.Registry, surfaceName string) []error {
	errs := checkExecutorTypes(cw.Definition.Factory, reg)
	errs = append(errs, checkMinIsolation(cw.Definition.Workflow)...)
	if es := executorSurface(cw.Definition.Factory, reg, surfaceName); es != nil {
		errs = append(errs, checkIsolation(cw, reg, es.ExecutorName(), es.DefaultExecutorType())...)
	}
	return errs
}

// checkExecutorTypes reports executors whose type is not registered.
func checkExecutorTypes(fc core.FactoryConfig, reg *core.Registry) []error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(fc.Executors)) {
		if ec := fc.Executors[name]; !runtimekit.HasExecutor(reg, ec.Type) {
			errs = append(errs, fmt.Errorf("executor %q: unknown type %q", name, ec.Type))
		}
	}
	return errs
}

// checkMinIsolation reports nodes whose min_isolation is not an isolation tier.
func checkMinIsolation(wf core.WorkflowConfig) []error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(wf.Nodes)) {
		if level := wf.Nodes[name].MinIsolation; runtimekit.IsolationRank(level) == 0 {
			errs = append(errs, fmt.Errorf("node %q: invalid min_isolation %q: want host, container or microvm", name, level))
		}
	}
	return errs
}

// executorSurface returns the surface when it runs agents through an executor, or nil.
func executorSurface(fc core.FactoryConfig, reg *core.Registry, surfaceName string) runtimekit.ExecutorSurface {
	sc, ok := fc.Surfaces[surfaceName]
	if !ok {
		if !reg.HasSurface(surfaceName) {
			return nil
		}
		sc = core.SurfaceConfig{Type: surfaceName}
	}
	if sc.Type == "" {
		return nil
	}
	surf, err := reg.NewSurface(surfaceName, sc)
	if err != nil {
		return nil
	}
	es, _ := surf.(runtimekit.ExecutorSurface)
	return es
}

// checkIsolation reports nodes whose min_isolation is above the caps of the surface's executor.
func checkIsolation(cw *core.CompiledWorkflow, reg *core.Registry, exName, defaultType string) []error {
	var ec core.ExecutorConfig
	switch {
	case exName != "":
		var ok bool
		if ec, ok = cw.Definition.Factory.Executors[exName]; !ok {
			return nil
		}
	case defaultType != "" && runtimekit.HasExecutor(reg, defaultType):
		exName = defaultType
		ec = core.ExecutorConfig{Type: defaultType}
	default:
		return nil
	}
	ex, err := runtimekit.NewExecutor(reg, exName, ec)
	if err != nil {
		return nil
	}
	var errs []error
	capRank := runtimekit.IsolationRank(ex.Caps().Isolation)
	nodes := cw.Definition.Workflow.Nodes
	for _, nodeName := range slices.Sorted(maps.Keys(nodes)) {
		if node := nodes[nodeName]; node.MinIsolation != "" && runtimekit.IsolationRank(node.MinIsolation) > capRank {
			errs = append(errs, fmt.Errorf("node %q requires isolation %q, but executor %q provides %q",
				nodeName, node.MinIsolation, exName, ex.Caps().Isolation))
		}
	}
	return errs
}
