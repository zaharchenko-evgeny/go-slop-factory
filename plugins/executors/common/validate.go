package common

import (
	"fmt"
	"maps"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// NodeKeyMinIsolation is the workflow node key that names the weakest isolation tier a node may run in.
const NodeKeyMinIsolation = "min_isolation"

// Domain claims the node key min_isolation and contributes the executor and isolation checks to
// core.ValidateAgainstRegistry.
func Domain() core.Domain {
	return core.Domain{Name: "executors", NodeKeys: []string{NodeKeyMinIsolation}, Node: nodeHook, Validate: validate}
}

// MinIsolation returns the min_isolation of node: host, container, microvm or "" when it sets none.
func MinIsolation(node core.NodeSpec) string {
	var k struct {
		MinIsolation string `yaml:"min_isolation"`
	}
	_ = node.Decode(&k)
	return k.MinIsolation
}

// nodeHook rejects a min_isolation that is not an isolation tier.
func nodeHook(_ core.Definition, _ string, node core.NodeSpec) (core.NodePlan, error) {
	if level := MinIsolation(node); runtimekit.IsolationRank(level) == 0 {
		return core.NodePlan{}, fmt.Errorf("invalid min_isolation %q: want host, container or microvm", level)
	}
	return core.NodePlan{}, nil
}

func validate(cw *core.CompiledWorkflow, reg *core.Registry, surfaceName string) []error {
	errs := checkExecutorTypes(runtimekit.Config(cw.Definition), reg)
	if es := executorSurface(cw.Definition.Factory, reg, surfaceName); es != nil {
		errs = append(errs, checkIsolation(cw, reg, es.ExecutorName(), es.DefaultExecutorType())...)
	}
	return errs
}

// checkExecutorTypes reports executors whose type is not registered.
func checkExecutorTypes(rk runtimekit.Declared, reg *core.Registry) []error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(rk.Executors)) {
		if ec := rk.Executors[name]; !runtimekit.HasExecutor(reg, ec.Type) {
			errs = append(errs, fmt.Errorf("executor %q: unknown type %q", name, ec.Type))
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
	var ec runtimekit.ExecutorConfig
	switch {
	case exName != "":
		var ok bool
		if ec, ok = runtimekit.Config(cw.Definition).Executors[exName]; !ok {
			return nil
		}
	case defaultType != "" && runtimekit.HasExecutor(reg, defaultType):
		exName = defaultType
		ec = runtimekit.ExecutorConfig{Type: defaultType}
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
		if minIso := MinIsolation(nodes[nodeName]); minIso != "" && runtimekit.IsolationRank(minIso) > capRank {
			errs = append(errs, fmt.Errorf("node %q requires isolation %q, but executor %q provides %q",
				nodeName, minIso, exName, ex.Caps().Isolation))
		}
	}
	return errs
}
