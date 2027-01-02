package runtimekit

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// The factory.yaml keys this kit owns.
const (
	SectionModels    = "models"
	SectionDefaults  = "defaults"
	SectionSkills    = "skills"
	SectionMCPs      = "mcps"
	SectionTools     = "tools"
	SectionRoles     = "roles"
	SectionAgents    = "agents"
	SectionExecutors = "executors"
	SectionEngine    = "engine"
)

// SectionNames lists the factory.yaml keys this kit claims.
func SectionNames() []string {
	return []string{SectionModels, SectionDefaults, SectionSkills, SectionMCPs, SectionTools, SectionRoles, SectionAgents, SectionExecutors, SectionEngine, SectionResources}
}

// HarnessHuman is the harness of agents that are people: their nodes never start automatically.
const HarnessHuman = "human"

// Declared is the agent runtime part of a factory.yaml: models, defaults, skills, MCP servers,
// tools, roles, agents, executors, resource profiles and the pinned engine.
type Declared struct {
	Models    map[string]string          `yaml:"models,omitempty"`
	Defaults  DefaultsConfig             `yaml:"defaults,omitempty"`
	Skills    map[string]SkillSpec       `yaml:"skills,omitempty"`
	MCPs      map[string]MCPSpec         `yaml:"mcps,omitempty"`
	Tools     map[string]ToolSpec        `yaml:"tools,omitempty"`
	Roles     map[string]RoleSpec        `yaml:"roles,omitempty"`
	Agents    map[string]AgentSpec       `yaml:"agents,omitempty"`
	Executors map[string]ExecutorConfig  `yaml:"executors,omitempty"`
	Resources map[string]ResourceProfile `yaml:"resources,omitempty"`
	Engine    EngineSpec                 `yaml:"engine,omitempty"`
}

// Config parses the agent runtime sections of def. It reads the definition on every call, so a
// caller that needs the sections often keeps the result. A section that does not parse stays empty;
// Check reports it, and Compile and validation fail on it before any run reads it.
func Config(def core.Definition) Declared {
	d, _ := parse(def)
	return d
}

// Check reports the first agent runtime section of def that does not parse.
func Check(def core.Definition) error {
	_, err := parse(def)
	return err
}

func parse(def core.Definition) (Declared, error) {
	var d Declared
	var errs []error
	movedRoleErrs := checkMovedRoleKeys(def)
	errs = append(errs, movedRoleErrs...)
	for _, s := range []struct {
		key string
		dst any
	}{
		{SectionModels, &d.Models}, {SectionDefaults, &d.Defaults}, {SectionSkills, &d.Skills}, {SectionMCPs, &d.MCPs},
		{SectionTools, &d.Tools}, {SectionRoles, &d.Roles}, {SectionAgents, &d.Agents}, {SectionExecutors, &d.Executors},
		{SectionResources, &d.Resources}, {SectionEngine, &d.Engine},
	} {
		if s.key == SectionRoles && len(movedRoleErrs) > 0 {
			continue
		}
		if _, err := def.Factory.Section(s.key, s.dst); err != nil {
			errs = append(errs, err)
		}
	}
	for _, envName := range slices.Sorted(maps.Keys(def.Factory.Environments)) {
		if _, err := EnvironmentRuntime(def.Factory.Environments[envName]); err != nil {
			errs = append(errs, fmt.Errorf("factory.yaml environments.%s: %w", envName, err))
		}
	}
	for k, ec := range d.Executors {
		ec.BaseDir = def.Dir
		d.Executors[k] = ec
	}
	return d, errors.Join(errs...)
}

func checkMovedRoleKeys(def core.Definition) []error {
	var raw map[string]map[string]any
	if ok, err := def.Factory.Section(SectionRoles, &raw); !ok || err != nil {
		return nil
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		for _, k := range []string{"tools", "mcps", "env"} {
			if _, ok := raw[name][k]; ok {
				errs = append(errs, fmt.Errorf("factory.yaml roles.%s.%s: runtime access moved out of roles; move %s to agents.<name>, environments.<name>, or defaults", name, k, k))
			}
		}
	}
	return errs
}

// Set returns fc with the agent runtime sections replaced by d, for a definition built in code.
// Every other key of fc stays. It panics when d holds a value that YAML cannot encode.
func Set(fc core.FactoryConfig, d Declared) core.FactoryConfig {
	raw, err := yaml.Marshal(d)
	if err != nil {
		panic(fmt.Sprintf("runtimekit.Set: encode sections: %v", err))
	}
	var m map[string]any
	if err := yaml.Unmarshal(raw, &m); err != nil {
		panic(fmt.Sprintf("runtimekit.Set: decode sections: %v", err))
	}
	cfg := maps.Clone(fc.Config)
	if cfg == nil {
		cfg = map[string]any{}
	}
	for _, k := range SectionNames() {
		delete(cfg, k)
	}
	maps.Copy(cfg, m)
	fc.Config = cfg
	return fc
}

// ResolveModel maps a model alias through the models section, falling back to the alias itself.
// An empty alias means the default model.
func (d Declared) ResolveModel(alias string) string {
	if alias == "" {
		alias = d.Defaults.Model
	}
	if m, ok := d.Models[alias]; ok {
		return m
	}
	return alias
}

// HarnessOf returns the harness of the named agent: its own, else defaults.harness.
func (d Declared) HarnessOf(agent string) string {
	return cmp.Or(d.Agents[agent].Harness, d.Defaults.Harness)
}

// IsHuman reports whether the named agent is a person.
func (d Declared) IsHuman(agent string) bool { return d.HarnessOf(agent) == HarnessHuman }

// AgentRole returns the named agent and the role it plays; both are zero when undeclared.
func (d Declared) AgentRole(agent string) (AgentSpec, RoleSpec) {
	ag := d.Agents[agent]
	return ag, d.Roles[ag.Role]
}

// ProvidedBySurface is the provided_by value of a variable the hosting surface supplies itself.
const ProvidedBySurface = "surface"

// EnvVarSpec declares a required or optional environment variable/secret.
type EnvVarSpec struct {
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Secret      bool   `yaml:"secret,omitempty" json:"secret,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Value       string `yaml:"value,omitempty" json:"value,omitempty"`
	// ProvidedBy names the party that supplies the value; the only accepted value is "surface". A
	// surface that supplies it never uploads such a variable unless Value is set, and doctor asks for
	// the value only on a surface that does not.
	ProvidedBy string `yaml:"provided_by,omitempty" json:"provided_by,omitempty"`
}

// DefaultsConfig holds factory-wide defaults inherited down the config merge chain.
type DefaultsConfig struct {
	Model     string                `yaml:"model,omitempty" json:"model,omitempty"`
	Harness   string                `yaml:"harness,omitempty" json:"harness,omitempty"`
	Resources string                `yaml:"resources,omitempty" json:"resources,omitempty"`
	Git       GitIdentity           `yaml:"git,omitempty" json:"git,omitempty"`
	Env       map[string]EnvVarSpec `yaml:"env,omitempty" json:"env,omitempty"`
	MCPs      []string              `yaml:"mcps,omitempty" json:"mcps,omitempty"`
	Skills    []string              `yaml:"skills,omitempty" json:"skills,omitempty"`
	Tools     []string              `yaml:"tools,omitempty" json:"tools,omitempty"`
	Settings  map[string]any        `yaml:"settings,omitempty" json:"settings,omitempty"`
}

// SkillSpec declares a local or pinned external skill.
type SkillSpec struct {
	Source string `yaml:"source,omitempty" json:"source,omitempty"`
	Path   string `yaml:"path,omitempty" json:"path,omitempty"`
	SHA256 string `yaml:"sha256,omitempty" json:"sha256,omitempty"`
}

// LocalMCPBinding configures a local stdio or HTTP MCP server.
type LocalMCPBinding struct {
	Command string            `yaml:"command,omitempty" json:"command,omitempty"`
	Args    []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env     []string          `yaml:"env,omitempty" json:"env,omitempty"`
	URL     string            `yaml:"url,omitempty" json:"url,omitempty"`
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
}

// MCPSpec declares a portable MCP server. Local is the server agent harnesses start. Every other
// key is a binding for the surface type of the same name, which decodes it with DecodeBinding.
type MCPSpec struct {
	Local    *LocalMCPBinding `yaml:"local,omitempty" json:"local,omitempty"`
	ReadOnly bool             `yaml:"read_only,omitempty" json:"read_only,omitempty"`
	Bindings map[string]any   `yaml:",inline" json:"bindings,omitempty"`
}

// DecodeBinding unmarshals the binding under key into dst via YAML. It reports false when the
// spec has no such binding.
func (m MCPSpec) DecodeBinding(key string, dst any) (bool, error) {
	v, ok := m.Bindings[key]
	if !ok || v == nil {
		return false, nil
	}
	if err := decodeValue(v, dst); err != nil {
		return true, fmt.Errorf("mcp binding %q: %w", key, err)
	}
	return true, nil
}

// BinToolSpec declares a checksum-pinned downloadable binary tool. URLs is keyed by "os/arch" and
// URL is the fallback for a platform it does not list. There is no URL templating.
type BinToolSpec struct {
	Name    string            `yaml:"name" json:"name"`
	Version string            `yaml:"version" json:"version"`
	URL     string            `yaml:"url,omitempty" json:"url,omitempty"`
	URLs    map[string]string `yaml:"urls,omitempty" json:"urls,omitempty"` // key: "os/arch"
	Member  string            `yaml:"member,omitempty" json:"member,omitempty"`
	SHA256  map[string]string `yaml:"sha256,omitempty" json:"sha256,omitempty"` // key: "os/arch"
}

// ToolSpec declares a reusable custom tool bundle.
// Package-manager keys live in Config and are decoded by the host runtime kit.
type ToolSpec struct {
	Bin    []BinToolSpec  `yaml:"bin,omitempty" json:"bin,omitempty"`
	Script string         `yaml:"script,omitempty" json:"script,omitempty"`
	Config map[string]any `yaml:",inline" json:"config,omitempty"`
}

// Decode unmarshals t.Config into dst via YAML.
func (t ToolSpec) Decode(dst any) error { return decodeMap(t.Config, dst) }

// RoleSpec defines a role's identity and guidance: description, prompt file, skills, and settings.
// Runtime access (tools, mcps, env) belongs on agents, environments, or defaults.
type RoleSpec struct {
	Description string         `yaml:"description,omitempty" json:"description,omitempty"`
	Prompt      string         `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	Skills      []string       `yaml:"skills,omitempty" json:"skills,omitempty"`
	Settings    map[string]any `yaml:"settings,omitempty" json:"settings,omitempty"`
}

// UnmarshalYAML refuses runtime-access keys that moved off roles onto agents, environments, and defaults.
func (r *RoleSpec) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(value.Content); i += 2 {
			k := value.Content[i].Value
			if k == "tools" || k == "mcps" || k == "env" {
				return fmt.Errorf("role field %q moved out of roles; move %s to agents.<name>, environments.<name>, or defaults", k, k)
			}
		}
	}
	type plain RoleSpec
	var p plain
	if err := value.Decode(&p); err != nil {
		return err
	}
	*r = RoleSpec(p)
	return nil
}

// AgentSpec binds an optional Role to a model alias, harness, reasoning budget, and runtime access.
type AgentSpec struct {
	Role      string                `yaml:"role,omitempty" json:"role,omitempty"`
	Model     string                `yaml:"model,omitempty" json:"model,omitempty"`
	Harness   string                `yaml:"harness,omitempty" json:"harness,omitempty"` // a registered agent, or HarnessHuman
	Reasoning string                `yaml:"reasoning,omitempty" json:"reasoning,omitempty"`
	MCPs      []string              `yaml:"mcps,omitempty" json:"mcps,omitempty"`
	Tools     []string              `yaml:"tools,omitempty" json:"tools,omitempty"`
	Env       map[string]EnvVarSpec `yaml:"env,omitempty" json:"env,omitempty"`
	Settings  map[string]any        `yaml:"settings,omitempty" json:"settings,omitempty"`
}

// EnvRuntimeConfig holds the runtimekit-owned keys of an EnvironmentSpec (`description`, `mcps`, `env`, `resources`).
type EnvRuntimeConfig struct {
	// Description says what the project is, for whoever chooses where a task goes.
	Description string `yaml:"description,omitempty" json:"description,omitempty"`

	MCPs      []string              `yaml:"mcps,omitempty" json:"mcps,omitempty"`
	Env       map[string]EnvVarSpec `yaml:"env,omitempty" json:"env,omitempty"`
	Resources string                `yaml:"resources,omitempty" json:"resources,omitempty"`
}

// EnvironmentRuntime decodes the runtimekit keys of an EnvironmentSpec.
func EnvironmentRuntime(env core.EnvironmentSpec) (EnvRuntimeConfig, error) {
	var cfg EnvRuntimeConfig
	if err := env.Decode(&cfg); err != nil {
		return EnvRuntimeConfig{}, err
	}
	return cfg, nil
}

// EnvSpecs returns the merged env var specs for a run: defaults, then environment, then agent.
func EnvSpecs(def core.Definition, envName, agentName string) (map[string]EnvVarSpec, error) {
	d := Config(def)
	out := maps.Clone(d.Defaults.Env)
	if out == nil {
		out = map[string]EnvVarSpec{}
	}
	if env, ok := def.Factory.Environments[envName]; ok {
		ec, err := EnvironmentRuntime(env)
		if err != nil {
			return nil, fmt.Errorf("environment %q: %w", envName, err)
		}
		maps.Copy(out, ec.Env)
	}
	if ag, ok := d.Agents[agentName]; ok {
		maps.Copy(out, ag.Env)
	}
	return out, nil
}

// ExecutorConfig configures a named executor. Type picks the executor plugin, which decodes every
// other key of the block (Config) into its own struct.
type ExecutorConfig struct {
	Type    string         `yaml:"type" json:"type"`
	Config  map[string]any `yaml:",inline" json:"config,omitempty"`
	BaseDir string         `yaml:"-" json:"-"`
}

// Decode unmarshals ec.Config into dst via YAML.
func (ec ExecutorConfig) Decode(dst any) error { return decodeMap(ec.Config, dst) }

func decodeMap(m map[string]any, dst any) error {
	if len(m) == 0 {
		return nil
	}
	return decodeValue(m, dst)
}

// decodeValue round-trips v through YAML into dst, so typed values and raw YAML maps decode alike.
func decodeValue(v, dst any) error {
	raw, err := yaml.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	if err := yaml.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("decode config: %w", err)
	}
	return nil
}
