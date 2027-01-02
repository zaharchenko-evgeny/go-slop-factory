package runtimekit

import (
	"fmt"
	"maps"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// RuntimeSurface is the optional surface interface that reports the runtime guarantees a surface
// enforces for agent-running nodes: its isolation tier and whether it can run a given harness.
// Validation fails closed when a workflow has agent-running nodes and the selected surface does
// not implement RuntimeSurface.
type RuntimeSurface interface {
	// Isolation returns the isolation tier the surface enforces for def: host, container, or microvm.
	Isolation(def core.Definition) (string, error)
	// RunsHarness reports whether the surface can run the given agent harness.
	RunsHarness(agent Agent) bool
}

// LocalOnlyAgent is optionally implemented by an Agent harness that can only run locally
// (for example shell or command) and cannot run on a remote surface.
type LocalOnlyAgent interface {
	LocalOnly() bool
}

// ScriptAgent is optionally implemented by a harness that runs one command and no model. A session of a
// remote surface can do its work with `factory script`, so it is not bound to the host.
type ScriptAgent interface {
	RunsScript() bool
}

// IsScriptAgent reports whether a runs a command instead of a model.
func IsScriptAgent(a Agent) bool {
	s, ok := a.(ScriptAgent)
	return ok && s.RunsScript()
}

// EngineMountExecutor is optionally implemented by an Executor that mounts the host engine binary
// into its container at EngineBinDir/factory. The orchestrator resolves WorkspaceSpec.EngineBinary
// only for such an executor; one that brings its own binary (the pod executor's init container)
// does not implement it.
type EngineMountExecutor interface {
	MountsEngineBinary() bool
}

// IsLocalOnlyAgent reports whether a declares itself local-only.
func IsLocalOnlyAgent(a Agent) bool {
	if l, ok := a.(LocalOnlyAgent); ok {
		return l.LocalOnly()
	}
	return false
}

// ResolveSurface instantiates the configured surface (or registered surface type) named by
// surfaceName and returns it along with its surface type. Returns ok=false when surfaceName is
// empty, unknown, or fails to construct (core.ValidateAgainstRegistry reports those errors).
func ResolveSurface(fc core.FactoryConfig, reg *core.Registry, surfaceName string) (core.Surface, string, bool) {
	if surfaceName == "" || reg == nil {
		return nil, "", false
	}
	sc, ok := fc.Surfaces[surfaceName]
	if !ok {
		if !reg.HasSurface(surfaceName) {
			return nil, "", false
		}
		sc = core.SurfaceConfig{Type: surfaceName}
	}
	if sc.Type == "" {
		return nil, "", false
	}
	surf, err := reg.NewSurface(surfaceName, sc)
	if err != nil {
		return nil, "", false
	}
	return surf, sc.Type, true
}

// HasAgentNodes reports whether cw declares at least one non-human workflow node.
func HasAgentNodes(cw *core.CompiledWorkflow, d Declared) bool {
	for _, node := range cw.Definition.Workflow.Nodes {
		if !d.IsHuman(node.Agent) {
			return true
		}
	}
	return false
}

// checkSurfaceRuntime verifies that the selected surface implements RuntimeSurface (failing closed
// when the workflow has agent-running nodes) and can run every agent node's harness.
func checkSurfaceRuntime(cw *core.CompiledWorkflow, reg *core.Registry, surfaceName string, d Declared) []error {
	if !HasAgentNodes(cw, d) {
		return nil
	}
	surf, surfType, ok := ResolveSurface(cw.Definition.Factory, reg, surfaceName)
	if !ok {
		return nil
	}
	rs, ok := surf.(RuntimeSurface)
	if !ok {
		return []error{fmt.Errorf("surface %q (type %q) does not implement RuntimeSurface; cannot verify runtime requirements for agent nodes",
			surfaceName, surfType)}
	}
	var errs []error
	nodes := cw.Definition.Workflow.Nodes
	for _, nodeName := range slices.Sorted(maps.Keys(nodes)) {
		node := nodes[nodeName]
		if d.IsHuman(node.Agent) {
			continue
		}
		h := d.HarnessOf(node.Agent)
		if h == "" {
			continue
		}
		if ag, ok := LookupAgent(reg, h); ok && !rs.RunsHarness(ag) {
			errs = append(errs, fmt.Errorf("node %q uses harness %q which is not supported on surface %q",
				nodeName, h, surfaceName))
		}
	}
	return errs
}
