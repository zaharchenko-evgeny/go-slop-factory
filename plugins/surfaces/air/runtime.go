package air

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

const unsetPlaceholder = "unset"

func (s *Surface) variables(cw *core.CompiledWorkflow, envName, defDir string) []object {
	def := cw.Definition
	rk := runtimekit.Config(def)
	specs, _ := runtimekit.EnvSpecs(def, envName, "")
	if specs == nil {
		specs = map[string]runtimekit.EnvVarSpec{}
	}
	for _, a := range runtimekit.EnvAgents(def, envName) {
		for k, v := range rk.Agents[a].Env {
			specs[k] = v
		}
	}
	specs[runtimekit.EnvEnv] = runtimekit.EnvVarSpec{Value: envName}    // startup.sh and factory CLI read it
	specs[runtimekit.EnvSurface] = runtimekit.EnvVarSpec{Value: s.name} // binds factory commands to this surface
	if defDir != "" {
		specs["FACTORY_DIR"] = runtimekit.EnvVarSpec{Value: defDir} // sibling definition checkout on project envs
	}
	secrets, _ := core.EnvironmentNeeds(cw, envName)
	for _, k := range secrets {
		if _, ok := specs[k]; !ok {
			specs[k] = runtimekit.EnvVarSpec{Secret: true, Description: "required by workflow effects"}
		}
	}
	var out []object
	for _, k := range slices.Sorted(maps.Keys(specs)) {
		spec := specs[k]
		if spec.ProvidedBy != "" && spec.Value == "" {
			continue // the surface injects its own value; never replace it with the deployer's
		}
		value := cmp.Or(spec.Value, s.getenv(k))
		if value == "" {
			value = unsetPlaceholder // create missing vars/secrets as placeholders to fill in Air; PATCH preserves existing secrets
		}
		v := object{"key": k, "value": value, "isSecret": spec.Secret}
		if spec.Description != "" {
			v["description"] = spec.Description
		}
		out = append(out, v)
	}
	return out
}

func allowedDomains(cw *core.CompiledWorkflow, envName string) []string {
	env := cw.Definition.Factory.Environments[envName]
	if env.Network.Mode != "allowlist" && len(env.Network.Allow) == 0 {
		return nil
	}
	_, egress := core.EnvironmentNeeds(cw, envName)
	allow := dedupe(env.Network.Allow, egress)
	if env.Network.Mode == "allowlist" {
		// Air starts outside the orchestrator: it downloads the pinned engine and the environment's tools.
		allow = dedupe(allow, runtimekit.EngineDownloadHosts(cw.Definition), runtimekit.ListDownloadHosts(runtimekit.EnvTools(cw.Definition, envName)))
	}
	sort.Strings(allow)
	return allow
}

// mcpBinding is the air binding of an MCP: mcps.<name>.air.
type mcpBinding struct {
	Connector string `yaml:"connector"`
}

// mcpConnectors lists the Air connector slugs of the default, environment, and agent MCPs.
func mcpConnectors(def core.Definition, envName, agentName string) ([]string, error) {
	rk := runtimekit.Config(def)
	var envMCPs []string
	if env, ok := def.Factory.Environments[envName]; ok {
		ec, err := runtimekit.EnvironmentRuntime(env)
		if err != nil {
			return nil, fmt.Errorf("environment %q: %w", envName, err)
		}
		envMCPs = ec.MCPs
	}
	out := []string{}
	for _, m := range dedupe(rk.Defaults.MCPs, envMCPs, rk.Agents[agentName].MCPs) {
		spec, ok := rk.MCPs[m]
		if !ok {
			continue
		}
		var b mcpBinding
		if _, err := spec.DecodeBinding(Type, &b); err != nil {
			return nil, fmt.Errorf("mcps.%s.%s: %w", m, Type, err)
		}
		if b.Connector != "" {
			out = append(out, b.Connector)
		}
	}
	out = dedupe(out)
	sort.Strings(out)
	return out, nil
}

var _ runtimekit.RuntimeSurface = (*Surface)(nil)

// Isolation reports the isolation tier Air enforces for agent runs: cloud containers.
func (s *Surface) Isolation(core.Definition) (string, error) { return "container", nil }

// RunsHarness reports whether Air can run agent: any harness that is not local-only, and a script, which
// a session of the default agent runs.
func (s *Surface) RunsHarness(agent runtimekit.Agent) bool {
	return agent != nil && (!runtimekit.IsLocalOnlyAgent(agent) || runtimekit.IsScriptAgent(agent))
}

// SuppliesEnv reports that Air supplies env values the deployer does not export: it injects
// provided_by variables itself, and its deploy reads the local gh login.
func (s *Surface) SuppliesEnv() bool { return true }

// nodeAgent is the Air view of the agent that runs one workflow node.
type nodeAgent struct {
	executor   string // AGENT or HUMAN
	harness    string
	spec       runtimekit.AgentSpec
	connectors []string
	script     bool   // the node runs a command, which a session of the default agent starts
	role       string // the identity of the agent's role, "" for a roleless agent
}

// agentOf resolves the agent of a node in envName. It reports false for a node run by a human when
// human automations are off.
func (s *Surface) agentOf(def core.Definition, rk runtimekit.Declared, envName string, node core.NodeSpec) (nodeAgent, bool, error) {
	na := nodeAgent{executor: "AGENT", harness: rk.HarnessOf(node.Agent), spec: rk.Agents[node.Agent]}
	if rk.IsHuman(node.Agent) {
		na.executor = "HUMAN"
	}
	if na.executor == "HUMAN" && !s.cfg.HumanAutomations {
		return na, false, nil
	}
	if ag, ok := runtimekit.LookupAgent(s.reg, na.harness); ok && runtimekit.IsScriptAgent(ag) {
		na.script, na.harness = true, rk.Defaults.Harness
		if ag, ok := runtimekit.LookupAgent(s.reg, na.harness); ok && runtimekit.IsLocalOnlyAgent(ag) {
			return na, false, fmt.Errorf("agent %q runs a script, and an Air session needs an agent to start it: set defaults.harness to one that Air has, not %q", node.Agent, na.harness)
		}
	}
	var err error
	if na.spec.Role != "" {
		if na.role, err = runtimekit.LoadRolePrompt(def, na.spec.Role); err != nil {
			return na, false, fmt.Errorf("agent %q: %w", node.Agent, err)
		}
	}
	na.connectors, err = mcpConnectors(def, envName, node.Agent)
	return na, err == nil, err
}
