package air

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// envRoles lists the roles of the agents whose nodes run in envName, plus its standalone roles.
func envRoles(def core.Definition, envName string) []string {
	rk := runtimekit.Config(def)
	roles := append([]string(nil), def.Factory.Environments[envName].Roles...)
	for _, n := range slices.Sorted(maps.Keys(def.Workflow.Nodes)) {
		node := def.Workflow.Nodes[n]
		for _, e := range nodeEnvs(def, node) {
			if e == envName {
				roles = append(roles, rk.Agents[node.Agent].Role)
			}
		}
	}
	var out []string
	for _, r := range dedupe(roles) {
		if _, ok := rk.Roles[r]; ok {
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out
}

func (s *Surface) variables(cw *core.CompiledWorkflow, envName string) []object {
	def := cw.Definition
	rk := runtimekit.Config(def)
	specs := core.CloneMap(rk.Defaults.Env)
	if specs == nil {
		specs = map[string]runtimekit.EnvVarSpec{}
	}
	for _, r := range envRoles(def, envName) {
		for k, v := range rk.Roles[r].Env {
			specs[k] = v
		}
	}
	if name := strings.TrimSpace(rk.Defaults.Git.Name); name != "" {
		for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
			if spec, ok := specs[k]; !ok || (!spec.Secret && spec.Value == "" && s.getenv(k) == "") {
				specs[k] = runtimekit.EnvVarSpec{Value: name}
			}
		}
	}
	if email := strings.TrimSpace(rk.Defaults.Git.Email); email != "" {
		for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
			if spec, ok := specs[k]; !ok || (!spec.Secret && spec.Value == "" && s.getenv(k) == "") {
				specs[k] = runtimekit.EnvVarSpec{Value: email}
			}
		}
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
		if value == "" && spec.Secret {
			continue // never blank a secret Air already holds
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
	sort.Strings(allow)
	return allow
}

// mcpBinding is the air binding of an MCP: mcps.<name>.air.
type mcpBinding struct {
	Connector string `yaml:"connector"`
}

// mcpConnectors lists the Air connector slugs of the default and role MCPs.
func mcpConnectors(def core.Definition, role string) ([]string, error) {
	rk := runtimekit.Config(def)
	out := []string{}
	for _, m := range dedupe(rk.Defaults.MCPs, rk.Roles[role].MCPs) {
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

// RunsHarness reports whether Air can run agent: any harness that is not local-only.
func (s *Surface) RunsHarness(agent runtimekit.Agent) bool {
	return agent != nil && !runtimekit.IsLocalOnlyAgent(agent)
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
}

// agentOf resolves the agent of a node. It reports false for a node run by a human when human
// automations are off.
func (s *Surface) agentOf(def core.Definition, rk runtimekit.Declared, _ string, node core.NodeSpec) (nodeAgent, bool, error) {
	na := nodeAgent{executor: "AGENT", harness: rk.HarnessOf(node.Agent), spec: rk.Agents[node.Agent]}
	if rk.IsHuman(node.Agent) {
		na.executor = "HUMAN"
	}
	if na.executor == "HUMAN" && !s.cfg.HumanAutomations {
		return na, false, nil
	}
	var err error
	na.connectors, err = mcpConnectors(def, na.spec.Role)
	return na, err == nil, err
}
