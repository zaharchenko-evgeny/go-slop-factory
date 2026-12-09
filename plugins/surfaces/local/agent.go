package local

import (
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

var _ runtimekit.RuntimeSurface = (*Surface)(nil)

// Isolation reports the isolation tier enforced by the surface's configured (or default) executor.
func (s *Surface) Isolation(def core.Definition) (string, error) {
	ex, _, err := s.newExecutor(def)
	if err != nil {
		return "", err
	}
	return ex.Caps().Isolation, nil
}

// RunsHarness reports whether the local surface can run agent: every registered harness.
func (s *Surface) RunsHarness(agent runtimekit.Agent) bool { return agent != nil }

// checkAgent returns the role of the node's agent after checking that a harness runs it here.
// An agent without a role is a scripted node: it gets no prompt, skills or MCP servers.
func (d *driver) checkAgent(meta runtimekit.RunMeta, node core.NodeSpec) (string, error) {
	rk := runtimekit.Config(d.def)
	agentSpec, ok := rk.Agents[node.Agent]
	if !ok {
		return "", fmt.Errorf("node %q: unknown agent %q", meta.Node, node.Agent)
	}
	if meta.Harness == runtimekit.HarnessHuman {
		return "", fmt.Errorf("node %q is run by a human", meta.Node)
	}
	if _, ok = runtimekit.LookupAgent(d.s.reg, meta.Harness); !ok {
		return "", fmt.Errorf("node %q: unknown harness %q", meta.Node, meta.Harness)
	}
	if _, ok = rk.Roles[agentSpec.Role]; !ok && agentSpec.Role != "" {
		return "", fmt.Errorf("agent %q: unknown role %q", node.Agent, agentSpec.Role)
	}
	return agentSpec.Role, nil
}
