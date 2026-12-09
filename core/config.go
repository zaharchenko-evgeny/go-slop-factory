package core

import (
	"fmt"
	"maps"
	"time"

	"gopkg.in/yaml.v3"
)

// Definition is a loaded factory definition directory (factory.yaml + workflow.yaml).
type Definition struct {
	Dir      string         `json:"dir"`
	Factory  FactoryConfig  `json:"factory"`
	Workflow WorkflowConfig `json:"workflow"`
}

// ProviderConfig is a generic adapter + opaque plugin-decoded config block in factory.yaml.
// Tracker and VCS plugins decode Config into their own typed structs.
type ProviderConfig struct {
	Adapter string         `yaml:"adapter" json:"adapter"`
	Config  map[string]any `yaml:",inline" json:"config,omitempty"`
	BaseDir string         `yaml:"-" json:"-"`
}

// Decode unmarshals pc.Config into dst via YAML so plugin config structs use standard yaml tags.
func (pc ProviderConfig) Decode(dst any) error { return decodeInline(pc.Config, dst) }

func decodeInline(m map[string]any, dst any) error {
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

// EvaluatorConfig configures an optional evaluation plugin in factory.yaml.
type EvaluatorConfig struct {
	Adapter string         `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	Config  map[string]any `yaml:",inline" json:"config,omitempty"`
}

// Decode unmarshals ec.Config into dst via YAML.
func (ec EvaluatorConfig) Decode(dst any) error { return decodeInline(ec.Config, dst) }

// FactoryConfig represents factory.yaml: providers, environments, models, skills, MCPs, tools, roles, surfaces.
type FactoryConfig struct {
	Name      string                    `yaml:"name" json:"name"`
	Owner     string                    `yaml:"owner,omitempty" json:"owner,omitempty"`
	Surface   string                    `yaml:"surface,omitempty" json:"surface,omitempty"`
	Trackers  map[string]ProviderConfig `yaml:"trackers,omitempty" json:"trackers,omitempty"`
	VCS       map[string]ProviderConfig `yaml:"vcs,omitempty" json:"vcs,omitempty"`
	Logs      []LogSpec                 `yaml:"logs,omitempty" json:"logs,omitempty"`
	Observers []ObserverSpec            `yaml:"observers,omitempty" json:"observers,omitempty"`

	Effects       map[string]EffectPluginConfig `yaml:"effects,omitempty" json:"effects,omitempty"`
	Evaluators    map[string]EvaluatorConfig    `yaml:"evaluators,omitempty" json:"evaluators,omitempty"`
	Notifications *NotificationsConfig          `yaml:"notifications,omitempty" json:"notifications,omitempty"`
	Models        map[string]string             `yaml:"models,omitempty" json:"models,omitempty"`
	Defaults      DefaultsConfig                `yaml:"defaults,omitempty" json:"defaults,omitempty"`
	Skills        map[string]SkillSpec          `yaml:"skills,omitempty" json:"skills,omitempty"`
	MCPs          map[string]MCPSpec            `yaml:"mcps,omitempty" json:"mcps,omitempty"`
	Tools         map[string]ToolSpec           `yaml:"tools,omitempty" json:"tools,omitempty"`
	Roles         map[string]RoleSpec           `yaml:"roles,omitempty" json:"roles,omitempty"`
	Agents        map[string]AgentSpec          `yaml:"agents,omitempty" json:"agents,omitempty"`
	Environments  map[string]EnvironmentSpec    `yaml:"environments,omitempty" json:"environments,omitempty"`
	Surfaces      map[string]SurfaceConfig      `yaml:"surfaces,omitempty" json:"surfaces,omitempty"`
	Executors     map[string]ExecutorConfig     `yaml:"executors,omitempty" json:"executors,omitempty"`
	Webhooks      map[string]WebhookConfig      `yaml:"webhooks,omitempty" json:"webhooks,omitempty"`
	// Config holds the top-level keys that a domain claims in Domain.Sections; read them with Section.
	Config map[string]any `yaml:",inline" json:"config,omitempty"`
}

// Section decodes the top-level factory.yaml key into dst. It reports false when the key is absent.
func (fc FactoryConfig) Section(key string, dst any) (ok bool, err error) {
	v, ok := fc.Config[key]
	if !ok || v == nil {
		return false, nil
	}
	if err := decodeValue(v, dst); err != nil {
		return true, fmt.Errorf("factory.yaml %s: %w", key, err)
	}
	return true, nil
}

// LogSpec binds one log sink: `logs: [air, jsonl]` or `logs: [{name: jsonl, path: /tmp/run.jsonl}]`.
// Name picks the registered effect handler; every other key of the mapping form is its Config.
type LogSpec struct {
	Name   string         `yaml:"name" json:"name"`
	Config map[string]any `yaml:"config,omitempty" json:"config,omitempty"`
}

// UnmarshalYAML accepts the shorthand string and the mapping form.
func (l *LogSpec) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*l = LogSpec{Name: n.Value}
		return nil
	}
	var m map[string]any
	if err := n.Decode(&m); err != nil {
		return fmt.Errorf("log sink: want a name or a mapping with a name: %w", err)
	}
	name, _ := m["name"].(string)
	if name == "" {
		return fmt.Errorf("line %d: log sink needs a name", n.Line)
	}
	delete(m, "name")
	*l = LogSpec{Name: name, Config: m}
	return nil
}

// ObserverSpec configures one optional telemetry observer:
// `observers: [otel, jsonl]` or `observers: [{name: otel, adapter: otel, enabled: true, endpoint: ...}]`.
// Enabled defaults to true when omitted.
type ObserverSpec struct {
	Name    string         `yaml:"name" json:"name"`
	Adapter string         `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	Enabled *bool          `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Config  map[string]any `yaml:"config,omitempty" json:"config,omitempty"`
}

// EffectiveAdapter returns Adapter when set, else Name.
func (o ObserverSpec) EffectiveAdapter() string {
	if o.Adapter != "" {
		return o.Adapter
	}
	return o.Name
}

// IsEnabled reports whether the observer is enabled (true when omitted).
func (o ObserverSpec) IsEnabled() bool {
	return o.Enabled == nil || *o.Enabled
}

// UnmarshalYAML accepts the shorthand string and the mapping form.
func (o *ObserverSpec) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*o = ObserverSpec{Name: n.Value}
		return nil
	}
	var m map[string]any
	if err := n.Decode(&m); err != nil {
		return fmt.Errorf("observer: want a name or a mapping with a name: %w", err)
	}
	name, _ := m["name"].(string)
	if name == "" {
		return fmt.Errorf("line %d: observer needs a name", n.Line)
	}
	adapter, _ := m["adapter"].(string)
	var enabled *bool
	if raw, ok := m["enabled"]; ok {
		b, ok := raw.(bool)
		if !ok {
			return fmt.Errorf("line %d: observer %q enabled must be a boolean", n.Line, name)
		}
		enabled = &b
	}
	delete(m, "name")
	delete(m, "adapter")
	delete(m, "enabled")
	*o = ObserverSpec{Name: name, Adapter: adapter, Enabled: enabled, Config: m}
	return nil
}

// EnvVarSpec declares a required or optional environment variable/secret.
type EnvVarSpec struct {
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Secret      bool   `yaml:"secret,omitempty" json:"secret,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Value       string `yaml:"value,omitempty" json:"value,omitempty"`
}

// DefaultsConfig holds factory-wide defaults inherited down the config merge chain.
type DefaultsConfig struct {
	Model    string                `yaml:"model,omitempty" json:"model,omitempty"`
	Harness  string                `yaml:"harness,omitempty" json:"harness,omitempty"`
	Env      map[string]EnvVarSpec `yaml:"env,omitempty" json:"env,omitempty"`
	MCPs     []string              `yaml:"mcps,omitempty" json:"mcps,omitempty"`
	Skills   []string              `yaml:"skills,omitempty" json:"skills,omitempty"`
	Tools    []string              `yaml:"tools,omitempty" json:"tools,omitempty"`
	Settings map[string]any        `yaml:"settings,omitempty" json:"settings,omitempty"`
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
	raw, err := yaml.Marshal(v)
	if err != nil {
		return true, fmt.Errorf("encode mcp binding %q: %w", key, err)
	}
	if err := yaml.Unmarshal(raw, dst); err != nil {
		return true, fmt.Errorf("decode mcp binding %q: %w", key, err)
	}
	return true, nil
}

// BinToolSpec declares a checksum-pinned downloadable binary tool.
type BinToolSpec struct {
	Name    string            `yaml:"name" json:"name"`
	Version string            `yaml:"version" json:"version"`
	URL     string            `yaml:"url" json:"url"`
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
func (t ToolSpec) Decode(dst any) error { return decodeInline(t.Config, dst) }

// RoleSpec defines a role's prompt template, skills, MCPs, tools, and role-scoped env/secrets.
type RoleSpec struct {
	Description string                `yaml:"description,omitempty" json:"description,omitempty"`
	Prompt      string                `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	Skills      []string              `yaml:"skills,omitempty" json:"skills,omitempty"`
	MCPs        []string              `yaml:"mcps,omitempty" json:"mcps,omitempty"`
	Tools       []string              `yaml:"tools,omitempty" json:"tools,omitempty"`
	Env         map[string]EnvVarSpec `yaml:"env,omitempty" json:"env,omitempty"`
	Settings    map[string]any        `yaml:"settings,omitempty" json:"settings,omitempty"`
}

// HarnessHuman is the harness of agents that are people: their nodes never start automatically.
const HarnessHuman = "human"

// AgentSpec binds a Role to a model alias, harness, and reasoning budget.
type AgentSpec struct {
	Role      string         `yaml:"role,omitempty" json:"role,omitempty"`
	Model     string         `yaml:"model,omitempty" json:"model,omitempty"`
	Harness   string         `yaml:"harness,omitempty" json:"harness,omitempty"` // a registered agent, or HarnessHuman
	Reasoning string         `yaml:"reasoning,omitempty" json:"reasoning,omitempty"`
	Settings  map[string]any `yaml:"settings,omitempty" json:"settings,omitempty"`
}

// RepoSpec declares one repository checkout inside a multi-repo environment.
type RepoSpec struct {
	Name   string `yaml:"name" json:"name"`
	URL    string `yaml:"url" json:"url"`
	Branch string `yaml:"branch,omitempty" json:"branch,omitempty"`
	Write  bool   `yaml:"write,omitempty" json:"write,omitempty"`
}

// NetworkPolicy declares egress allowlist rules enforced by container/sandbox executors.
type NetworkPolicy struct {
	Mode  string   `yaml:"mode,omitempty" json:"mode,omitempty"` // "allowlist", "none", "open"
	Allow []string `yaml:"allow,omitempty" json:"allow,omitempty"`
}

// EnvironmentSpec defines a multi-repository workspace, its tracker scope, tools, and network policy.
// Every other key of the block (Config) belongs to the plugin that reads it, which decodes it with Decode.
type EnvironmentSpec struct {
	Tracker  string            `yaml:"tracker,omitempty" json:"tracker,omitempty"`
	VCS      string            `yaml:"vcs,omitempty" json:"vcs,omitempty"`
	Scope    map[string]string `yaml:"scope,omitempty" json:"scope,omitempty"`
	Repos    []RepoSpec        `yaml:"repos,omitempty" json:"repos,omitempty"`
	Roles    []string          `yaml:"roles,omitempty" json:"roles,omitempty"` // standalone roles (e.g. mate)
	Tools    []string          `yaml:"tools,omitempty" json:"tools,omitempty"`
	Network  NetworkPolicy     `yaml:"network,omitempty" json:"network,omitempty"`
	Setup    string            `yaml:"setup,omitempty" json:"setup,omitempty"`
	Settings map[string]any    `yaml:"settings,omitempty" json:"settings,omitempty"`
	Config   map[string]any    `yaml:",inline" json:"config,omitempty"`
}

// Decode unmarshals e.Config into dst via YAML.
func (e EnvironmentSpec) Decode(dst any) error { return decodeInline(e.Config, dst) }

// WriteRepo returns the single writable repository of an environment, if any.
func (e EnvironmentSpec) WriteRepo() (RepoSpec, bool) {
	for _, r := range e.Repos {
		if r.Write {
			return r, true
		}
	}
	return RepoSpec{}, false
}

// SurfaceConfig configures a named surface instance. Type picks the surface plugin, which decodes
// every other key of the block (Config) into its own struct.
type SurfaceConfig struct {
	Type     string         `yaml:"type" json:"type"`
	Journal  string         `yaml:"journal,omitempty" json:"journal,omitempty"`     // journal plugin; surface default when empty
	RunStats string         `yaml:"run_stats,omitempty" json:"run_stats,omitempty"` // run stats provider plugin; surface default when empty
	Config   map[string]any `yaml:",inline" json:"config,omitempty"`
}

// Decode unmarshals sc.Config into dst via YAML.
func (sc SurfaceConfig) Decode(dst any) error { return decodeInline(sc.Config, dst) }

// ExecutorConfig configures a named executor. Type picks the executor plugin, which decodes every
// other key of the block (Config) into its own struct.
type ExecutorConfig struct {
	Type   string         `yaml:"type" json:"type"`
	Config map[string]any `yaml:",inline" json:"config,omitempty"`
}

// Decode unmarshals ec.Config into dst via YAML.
func (ec ExecutorConfig) Decode(dst any) error { return decodeInline(ec.Config, dst) }

// EffectPluginConfig configures a custom or external EffectHandler plugin in factory.yaml.
type EffectPluginConfig struct {
	Adapter string         `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	Config  map[string]any `yaml:",inline" json:"config,omitempty"`
}

// NotificationsConfig configures the notification plugin and its channel bindings (e.g. slack, email).
type NotificationsConfig struct {
	DefaultChannel string                    `yaml:"default_channel,omitempty" json:"default_channel,omitempty"`
	Channels       map[string]map[string]any `yaml:"channels,omitempty" json:"channels,omitempty"`
}

// WebhookConfig declares an inbound webhook endpoint.
type WebhookConfig struct {
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	APIKeyEnv   string `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	Path        string `yaml:"path,omitempty" json:"path,omitempty"`
}

// WorkflowConfig represents workflow.yaml.
type WorkflowConfig struct {
	Stages   StagesConfig        `yaml:"stages" json:"stages"`
	Settings WorkflowSettings    `yaml:"settings,omitempty" json:"settings,omitempty"`
	Rules    []RawRule           `yaml:"rules,omitempty" json:"rules,omitempty"`
	Nodes    map[string]NodeSpec `yaml:"nodes,omitempty" json:"nodes,omitempty"`
}

// StagesConfig partitions stages into final, waiting, and working (R7).
type StagesConfig struct {
	Final   []string                    `yaml:"final,omitempty" json:"final,omitempty"`
	Waiting map[string]WaitingStageSpec `yaml:"waiting,omitempty" json:"waiting,omitempty"`
	Working map[string]WorkingStageSpec `yaml:"working,omitempty" json:"working,omitempty"`
}

// WaitingStageSpec defines the CEL condition that exits a waiting stage.
type WaitingStageSpec struct {
	Wait string `yaml:"wait" json:"wait"`
}

// WorkingStageSpec defines the owning node, timeout, and optional completion evidence CEL.
type WorkingStageSpec struct {
	Node           string `yaml:"node" json:"node"`
	Timeout        string `yaml:"timeout" json:"timeout"`
	Evidence       string `yaml:"evidence,omitempty" json:"evidence,omitempty"`
	NextOnEvidence string `yaml:"next_on_evidence,omitempty" json:"next_on_evidence,omitempty"`
}

// ParsedTimeout parses the stage timeout duration.
func (w WorkingStageSpec) ParsedTimeout() (time.Duration, error) {
	if w.Timeout == "" {
		return 0, fmt.Errorf("working stage for node %q requires a timeout", w.Node)
	}
	d, err := time.ParseDuration(w.Timeout)
	if err != nil {
		return 0, fmt.Errorf("invalid timeout %q: %w", w.Timeout, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("timeout %q must be positive", w.Timeout)
	}
	return d, nil
}

// WorkflowSettings holds shared workflow defaults and operational limits.
type WorkflowSettings struct {
	Environments []string       `yaml:"environments,omitempty" json:"environments,omitempty"`
	Limits       LimitsConfig   `yaml:"limits,omitempty" json:"limits,omitempty"`
	Extra        map[string]any `yaml:"extra,omitempty" json:"extra,omitempty"`
}

// LimitsConfig holds operational caps and prompt budgets.
type LimitsConfig struct {
	FixNodes            []string         `yaml:"fix_nodes,omitempty" json:"fix_nodes,omitempty"`
	OnExceeded          []map[string]any `yaml:"on_exceeded,omitempty" json:"on_exceeded,omitempty"`
	AgentRunsPerTicket  int              `yaml:"agent_runs_per_ticket,omitempty" json:"agent_runs_per_ticket,omitempty"`
	FixRounds           int              `yaml:"fix_rounds,omitempty" json:"fix_rounds,omitempty"`
	MaxCostUSDPerTicket float64          `yaml:"max_cost_usd_per_ticket,omitempty" json:"max_cost_usd_per_ticket,omitempty"`
	RunTimeoutMinutes   int              `yaml:"run_timeout_minutes,omitempty" json:"run_timeout_minutes,omitempty"`
	PromptLines         map[string]int   `yaml:"prompt_lines,omitempty" json:"prompt_lines,omitempty"`
}

// HasUsageCaps reports whether any run-count or dollar spend cap is configured.
func (l LimitsConfig) HasUsageCaps() bool {
	return l.AgentRunsPerTicket > 0 || l.FixRounds > 0 || l.MaxCostUSDPerTicket > 0
}

// RawRule is a flat authoring rule in workflow.yaml.
type RawRule struct {
	ID           string           `yaml:"id" json:"id"`
	Environments []string         `yaml:"environments,omitempty" json:"environments,omitempty"`
	On           []string         `yaml:"on" json:"on"`
	When         string           `yaml:"when,omitempty" json:"when,omitempty"`
	Do           []map[string]any `yaml:"do" json:"do"`
}

// NodeSpec is a high-level agent node in workflow.yaml that compiles into flat core rules.
type NodeSpec struct {
	Agent               string                 `yaml:"agent" json:"agent"`
	Environment         string                 `yaml:"environment,omitempty" json:"environment,omitempty"`
	Environments        []string               `yaml:"environments,omitempty" json:"environments,omitempty"`
	On                  []string               `yaml:"on,omitempty" json:"on,omitempty"`
	Schedule            string                 `yaml:"schedule,omitempty" json:"schedule,omitempty"`
	Timezone            string                 `yaml:"timezone,omitempty" json:"timezone,omitempty"`
	Webhook             string                 `yaml:"webhook,omitempty" json:"webhook,omitempty"`
	After               []string               `yaml:"after,omitempty" json:"after,omitempty"`
	Filters             map[string]string      `yaml:"filters,omitempty" json:"filters,omitempty"`
	When                string                 `yaml:"when,omitempty" json:"when,omitempty"`
	Output              OutputMode             `yaml:"output,omitempty" json:"output,omitempty"`
	ResultsBranchPrefix string                 `yaml:"results_branch_prefix,omitempty" json:"results_branch_prefix,omitempty"`
	MinIsolation        string                 `yaml:"min_isolation,omitempty" json:"min_isolation,omitempty"`
	Settings            map[string]any         `yaml:"settings,omitempty" json:"settings,omitempty"`
	Outcomes            map[string]OutcomeSpec `yaml:"outcomes,omitempty" json:"outcomes,omitempty"`
	// Config holds the node keys that a domain claims in Domain.NodeKeys; read them with Decode.
	Config map[string]any `yaml:",inline" json:"config,omitempty"`
}

// Decode unmarshals n.Config into dst via YAML.
func (n NodeSpec) Decode(dst any) error { return decodeInline(n.Config, dst) }

// OutputMode is what a node does with its changes.
type OutputMode string

const (
	OutputReadOnly        OutputMode = "read-only"
	OutputCreatePR        OutputMode = "create-pr"
	OutputPushToSource    OutputMode = "push-to-source"
	OutputPushToNewBranch OutputMode = "push-to-new-branch"
	OutputAsInstructed    OutputMode = "as-instructed"
)

// OutcomeSpec describes what effects apply when an agent reports a named outcome.
type OutcomeSpec struct {
	If   string           `yaml:"if,omitempty" json:"if,omitempty"`
	Else string           `yaml:"else,omitempty" json:"else,omitempty"`
	Do   []map[string]any `yaml:"do,omitempty" json:"do,omitempty"`
}

// MergeSettings merges settings maps in inheritance order; a nil value clears a key.
func MergeSettings(layers ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, layer := range layers {
		for k, v := range layer {
			if v == nil {
				delete(out, k)
				continue
			}
			out[k] = v
		}
	}
	return out
}

// ResolveModel maps a model alias through FactoryConfig.Models, falling back to raw.
func (f FactoryConfig) ResolveModel(alias string) string {
	if alias == "" {
		alias = f.Defaults.Model
	}
	if m, ok := f.Models[alias]; ok {
		return m
	}
	return alias
}

// EffectiveEnvironments resolves which environments a node applies to.
func (w WorkflowConfig) EffectiveEnvironments(node NodeSpec, allEnvs map[string]EnvironmentSpec) []string {
	if node.Environment != "" {
		return []string{node.Environment}
	}
	if len(node.Environments) > 0 {
		return append([]string(nil), node.Environments...)
	}
	if len(w.Settings.Environments) > 0 {
		return append([]string(nil), w.Settings.Environments...)
	}
	out := make([]string, 0, len(allEnvs))
	for name := range allEnvs {
		out = append(out, name)
	}
	return out
}

// CloneMap makes a shallow copy of a map.
func CloneMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return nil
	}
	cp := make(map[K]V, len(m))
	maps.Copy(cp, m)
	return cp
}
