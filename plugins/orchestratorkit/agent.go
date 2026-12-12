package orchestratorkit

import (
	"context"
	"fmt"
	"os"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

var _ runtimekit.RuntimeSurface = (*Runtime)(nil)

// Isolation reports the isolation tier enforced by the surface's configured (or default) executor.
func (s *Runtime) Isolation(def core.Definition) (string, error) {
	ex, _, err := s.newExecutor(def)
	if err != nil {
		return "", err
	}
	return ex.Caps().Isolation, nil
}

// RunsHarness reports whether the hosting surface can run agent: every registered harness.
func (s *Runtime) RunsHarness(agent runtimekit.Agent) bool { return agent != nil }

// checkAgent returns the role and the harness of the node's agent after checking that a harness runs
// it here. An agent without a role is a scripted node: it gets no prompt, skills or MCP servers.
func (d *driver) checkAgent(meta runtimekit.RunMeta, node core.NodeSpec) (string, runtimekit.Agent, error) {
	rk := runtimekit.Config(d.def)
	agentSpec, ok := rk.Agents[node.Agent]
	if !ok {
		return "", nil, fmt.Errorf("node %q: unknown agent %q", meta.Node, node.Agent)
	}
	if meta.Harness == runtimekit.HarnessHuman {
		return "", nil, fmt.Errorf("node %q is run by a human", meta.Node)
	}
	harness, ok := runtimekit.LookupAgent(d.s.reg, meta.Harness)
	if !ok {
		return "", nil, fmt.Errorf("node %q: unknown harness %q", meta.Node, meta.Harness)
	}
	if _, ok = rk.Roles[agentSpec.Role]; !ok && agentSpec.Role != "" {
		return "", nil, fmt.Errorf("agent %q: unknown role %q", node.Agent, agentSpec.Role)
	}
	return agentSpec.Role, harness, nil
}

// shortcut: caps full-log usage scans at 64 MiB; upgrade to streaming line parsing if single runs exceed that.
const maxUsageLogBytes = 64 << 20

// parseRunUsage extracts usage from out, preferring output.log when the executor truncated
// its in-memory stdout/stderr capture (such as worktree's 1 MiB LimitedBuffer).
func (d *driver) parseRunUsage(harness runtimekit.Agent, runID core.RunID, out runtimekit.RunOutput) (core.RunUsage, bool) {
	parser, ok := harness.(runtimekit.UsageParser)
	if !ok {
		return core.RunUsage{}, false
	}
	if !out.Usage.IsZero() {
		return out.Usage, true
	}
	if d.sd != nil && runID != "" {
		logPath := common.LogPath(d.sd.Root(), runID)
		if info, err := os.Stat(logPath); err == nil && info.Size() > int64(len(out.Stdout)+len(out.Stderr)) && info.Size() <= maxUsageLogBytes {
			if data, err := os.ReadFile(logPath); err == nil {
				logOut := out
				logOut.Stdout = string(data)
				logOut.Stderr = ""
				if parsed, ok := parser.ParseUsage(logOut); ok {
					return parsed, true
				}
			}
		}
	}
	return parser.ParseUsage(out)
}

// installTools installs the host tools of a run and returns their bin dirs. A run with a higher
// isolation runs in an environment that keeps its own tools.
func (d *driver) installTools(ctx context.Context, caps runtimekit.Caps, envName, roleName string, agent runtimekit.Agent) ([]string, error) {
	if caps.Isolation != "host" {
		return nil, nil
	}
	d.toolsMu.Lock()
	defer d.toolsMu.Unlock()
	bins, err := runtimekit.EnsureTools(ctx, d.sd.ToolsDir(), runtimekit.ResolveTools(d.def, envName, roleName, agent))
	if err != nil {
		return nil, fmt.Errorf("install tools: %w", err)
	}
	return bins, nil
}
