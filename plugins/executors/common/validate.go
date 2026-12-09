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
	rk := runtimekit.Config(cw.Definition)
	errs := checkExecutorTypes(rk, reg)
	surf, surfType, ok := runtimekit.ResolveSurface(cw.Definition.Factory, reg, surfaceName)
	if !ok {
		return errs
	}
	return append(errs, checkIsolation(cw, rk, surfaceName, surfType, surf)...)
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

// checkIsolation reports nodes whose min_isolation exceeds the tier reported by the surface's
// RuntimeSurface. Fails closed if isolation cannot be determined or a human-only workflow sets
// min_isolation on a surface that does not implement RuntimeSurface.
func checkIsolation(cw *core.CompiledWorkflow, rk runtimekit.Declared, surfaceName, surfType string, surf core.Surface) []error {
	nodes := cw.Definition.Workflow.Nodes
	var constrained []string
	for _, nodeName := range slices.Sorted(maps.Keys(nodes)) {
		if MinIsolation(nodes[nodeName]) != "" {
			constrained = append(constrained, nodeName)
		}
	}
	hasAgents := runtimekit.HasAgentNodes(cw, rk)
	rs, ok := surf.(runtimekit.RuntimeSurface)
	if !ok {
		if !hasAgents && len(constrained) > 0 {
			return []error{fmt.Errorf("surface %q (type %q) does not implement RuntimeSurface; cannot check min_isolation",
				surfaceName, surfType)}
		}
		return nil
	}
	if len(constrained) == 0 && !hasAgents {
		return nil
	}
	iso, err := rs.Isolation(cw.Definition)
	if err != nil {
		return []error{fmt.Errorf("surface %q isolation: %w", surfaceName, err)}
	}
	capRank := runtimekit.IsolationRank(iso)
	if iso == "" || capRank == 0 {
		return []error{fmt.Errorf("surface %q reported invalid isolation tier %q: want host, container or microvm",
			surfaceName, iso)}
	}
	var errs []error
	for _, nodeName := range constrained {
		if minIso := MinIsolation(nodes[nodeName]); runtimekit.IsolationRank(minIso) > capRank {
			errs = append(errs, fmt.Errorf("node %q requires isolation %q, but surface %q provides %q",
				nodeName, minIso, surfaceName, iso))
		}
	}
	return errs
}
