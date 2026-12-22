package runtimekit

import (
	"fmt"
	"maps"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Plugin registers the agent runtime domain: it owns the models, defaults, skills, mcps, tools,
// roles, agents, executors and engine sections, starts no node run by a human, and checks that
// nodes and environments name declared agents, roles, skills, MCP servers and tools.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "runtimekit" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{Name: "runtime", Sections: SectionNames(), Node: nodeHook, Validate: validate})
	return nil
}

// nodeHook rejects a node whose agent is not declared and drops the start rules of a node run by a human.
func nodeHook(def core.Definition, _ string, node core.NodeSpec) (core.NodePlan, error) {
	if err := Check(def); err != nil {
		return core.NodePlan{}, err
	}
	d := Config(def)
	if _, ok := d.Agents[node.Agent]; !ok {
		return core.NodePlan{}, fmt.Errorf("unknown agent %q", node.Agent)
	}
	return core.NodePlan{Manual: d.IsHuman(node.Agent)}, nil
}

// validate reports references from environments, roles and agents to names that are not declared,
// checks agent-node harness compatibility against the selected surface, and checks prompt budgets
// and skill sha256 pins. Both read local files only, never a fetch.
// shortcut: a pin with a Source and no Path is reported, not checked against the cache; upgrade when validate must accept cached sources.
func validate(cw *core.CompiledWorkflow, reg *core.Registry, surfaceName string) []error {
	if err := Check(cw.Definition); err != nil {
		return []error{err}
	}
	d := Config(cw.Definition)
	var errs []error
	if r := d.Defaults.Resources; r != "" {
		if _, ok := d.Resources[r]; !ok {
			errs = append(errs, fmt.Errorf("defaults: unknown resource profile %q", r))
		}
	}
	errs = append(errs, checkEnvironments(cw.Definition.Factory.Environments, d)...)
	errs = append(errs, checkEnvVars(cw.Definition.Factory.Environments, d)...)
	errs = append(errs, checkRoles(d)...)
	errs = append(errs, checkAgents(d)...)
	errs = append(errs, checkSurfaceRuntime(cw, reg, surfaceName, d)...)
	errs = append(errs, CheckPromptBudgets(cw.Definition)...)
	return append(errs, VerifySkillChecksums(cw.Definition)...)
}

func checkEnvironments(envs map[string]core.EnvironmentSpec, d Declared) []error {
	var errs []error
	for _, envName := range slices.Sorted(maps.Keys(envs)) {
		for _, t := range envs[envName].Tools {
			if _, ok := d.Tools[t]; !ok {
				errs = append(errs, fmt.Errorf("environment %q: unknown tool %q", envName, t))
			}
		}
		for _, r := range envs[envName].Roles {
			if _, ok := d.Roles[r]; !ok {
				errs = append(errs, fmt.Errorf("environment %q: unknown standalone role %q", envName, r))
			}
		}
		if ec, err := EnvironmentRuntime(envs[envName]); err == nil {
			for _, m := range ec.MCPs {
				if _, ok := d.MCPs[m]; !ok {
					errs = append(errs, fmt.Errorf("environment %q: unknown mcp %q", envName, m))
				}
			}
			if ec.Resources != "" {
				if _, ok := d.Resources[ec.Resources]; !ok {
					errs = append(errs, fmt.Errorf("environment %q: unknown resource profile %q", envName, ec.Resources))
				}
			}
		}
	}
	return errs
}

func checkRoles(d Declared) []error {
	var errs []error
	for _, roleName := range slices.Sorted(maps.Keys(d.Roles)) {
		role := d.Roles[roleName]
		for _, sk := range role.Skills {
			if _, ok := d.Skills[sk]; !ok {
				errs = append(errs, fmt.Errorf("role %q: unknown skill %q", roleName, sk))
			}
		}
	}
	return errs
}

func checkEnvVars(envs map[string]core.EnvironmentSpec, d Declared) []error {
	var errs []error
	check := func(where string, env map[string]EnvVarSpec) {
		for _, k := range slices.Sorted(maps.Keys(env)) {
			if p := env[k].ProvidedBy; p != "" && p != ProvidedBySurface {
				errs = append(errs, fmt.Errorf("%s env var %q: unknown provided_by %q (want %q)", where, k, p, ProvidedBySurface))
			}
		}
	}
	check("defaults", d.Defaults.Env)
	for _, envName := range slices.Sorted(maps.Keys(envs)) {
		if ec, err := EnvironmentRuntime(envs[envName]); err == nil {
			check(fmt.Sprintf("environment %q", envName), ec.Env)
		}
	}
	for _, a := range slices.Sorted(maps.Keys(d.Agents)) {
		check(fmt.Sprintf("agent %q", a), d.Agents[a].Env)
	}
	return errs
}

func checkAgents(d Declared) []error {
	var errs []error
	for _, agentName := range slices.Sorted(maps.Keys(d.Agents)) {
		ag := d.Agents[agentName]
		for _, m := range ag.MCPs {
			if _, ok := d.MCPs[m]; !ok {
				errs = append(errs, fmt.Errorf("agent %q: unknown mcp %q", agentName, m))
			}
		}
		for _, t := range ag.Tools {
			if _, ok := d.Tools[t]; !ok {
				errs = append(errs, fmt.Errorf("agent %q: unknown tool %q", agentName, t))
			}
		}
		if ag.Harness == HarnessHuman {
			continue
		}
		if _, ok := d.Roles[ag.Role]; ag.Role != "" && !ok {
			errs = append(errs, fmt.Errorf("agent %q: unknown role %q", agentName, ag.Role))
		}
	}
	return errs
}
