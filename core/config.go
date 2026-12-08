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

// FactoryConfig represents factory.yaml: trackers, repos, environments, models, skills, MCPs, tools, roles, surfaces.
type FactoryConfig struct {
	Name          string                        `yaml:"name" json:"name"`
	Engine        string                        `yaml:"engine,omitempty" json:"engine,omitempty"`
	Owner         string                        `yaml:"owner,omitempty" json:"owner,omitempty"`
	Surface       string                        `yaml:"surface,omitempty" json:"surface,omitempty"`
	Trackers      map[string]TrackerConfig      `yaml:"trackers,omitempty" json:"trackers,omitempty"`
	VCS           map[string]VCSConfig          `yaml:"vcs,omitempty" json:"vcs,omitempty"`
	Logs          []LogSpec                     `yaml:"logs,omitempty" json:"logs,omitempty"`
	Observers     []ObserverSpec                `yaml:"observers,omitempty" json:"observers,omitempty"`
	Evaluators    map[string]EvalConfig         `yaml:"evaluators,omitempty" json:"evaluators,omitempty"`
	Effects       map[string]EffectPluginConfig `yaml:"effects,omitempty" json:"effects,omitempty"`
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
	Targets       map[string]map[string]any     `yaml:"targets,omitempty" json:"targets,omitempty"`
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

// EvalConfig configures an optional evaluation plugin (such as harbor).
// Enabled defaults to false so evaluators remain opt-in.
type EvalConfig struct {
	Adapter string         `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	Enabled bool           `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Suite   string         `yaml:"suite,omitempty" json:"suite,omitempty"`
	Config  map[string]any `yaml:",inline" json:"config,omitempty"`
}

// TrackerConfig configures one named tracker adapter.
type TrackerConfig struct {
	Adapter      string            `yaml:"adapter" json:"adapter"` // "github-issues", "youtrack", "sqlite", "markdown"
	URL          string            `yaml:"url,omitempty" json:"url,omitempty"`
	Project      string            `yaml:"project,omitempty" json:"project,omitempty"`
	Repo         string            `yaml:"repo,omitempty" json:"repo,omitempty"`
	Path         string            `yaml:"path,omitempty" json:"path,omitempty"`
	TokenEnv     string            `yaml:"token_env,omitempty" json:"token_env,omitempty"`
	LabelPrefix  string            `yaml:"label_prefix,omitempty" json:"label_prefix,omitempty"`
	DoneState    string            `yaml:"done_state,omitempty" json:"done_state,omitempty"`
	StateMirror  map[string]string `yaml:"state_mirror,omitempty" json:"state_mirror,omitempty"`
	StateRules   map[string]string `yaml:"state_rules,omitempty" json:"state_rules,omitempty"`
	ScopedPrefix []string          `yaml:"scoped_prefixes,omitempty" json:"scoped_prefixes,omitempty"` // e.g. ["risk:", "complexity:", "tier:"]
	Extra        map[string]any    `yaml:"extra,omitempty" json:"extra,omitempty"`
}

// VCSConfig configures one named VCS / PR host adapter.
type VCSConfig struct {
	Adapter  string         `yaml:"adapter" json:"adapter"` // "github", "local-git"
	URL      string         `yaml:"url,omitempty" json:"url,omitempty"`
	TokenEnv string         `yaml:"token_env,omitempty" json:"token_env,omitempty"`
	BaseDir  string         `yaml:"base_dir,omitempty" json:"base_dir,omitempty"`
	Extra    map[string]any `yaml:"extra,omitempty" json:"extra,omitempty"`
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

// AirMCPBinding maps an MCP name to an Air Cloud connector.
type AirMCPBinding struct {
	Connector string `yaml:"connector" json:"connector"`
}

// LocalMCPBinding configures a local stdio or HTTP MCP server.
type LocalMCPBinding struct {
	Command string            `yaml:"command,omitempty" json:"command,omitempty"`
	Args    []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env     []string          `yaml:"env,omitempty" json:"env,omitempty"`
	URL     string            `yaml:"url,omitempty" json:"url,omitempty"`
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
}

// MCPSpec declares a portable MCP server across Air and local surfaces.
type MCPSpec struct {
	Air      *AirMCPBinding   `yaml:"air,omitempty" json:"air,omitempty"`
	Local    *LocalMCPBinding `yaml:"local,omitempty" json:"local,omitempty"`
	ReadOnly bool             `yaml:"read_only,omitempty" json:"read_only,omitempty"`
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
type ToolSpec struct {
	UV          []string      `yaml:"uv,omitempty" json:"uv,omitempty"`
	NPM         []string      `yaml:"npm,omitempty" json:"npm,omitempty"`
	Bin         []BinToolSpec `yaml:"bin,omitempty" json:"bin,omitempty"`
	Script      string        `yaml:"script,omitempty" json:"script,omitempty"`
	DockerLayer string        `yaml:"docker_layer,omitempty" json:"docker_layer,omitempty"`
}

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

// AgentSpec binds a Role to a model alias, harness, and reasoning budget.
type AgentSpec struct {
	Role      string         `yaml:"role,omitempty" json:"role,omitempty"`
	Model     string         `yaml:"model,omitempty" json:"model,omitempty"`
	Harness   string         `yaml:"harness,omitempty" json:"harness,omitempty"` // "claude", "codex", "pi", "junie", "human"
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

// CISpec describes how CI status is read for an environment.
type CISpec struct {
	Mode     string   `yaml:"mode,omitempty" json:"mode,omitempty"` // "workflow", "checks", "none"
	Workflow string   `yaml:"workflow,omitempty" json:"workflow,omitempty"`
	Checks   []string `yaml:"checks,omitempty" json:"checks,omitempty"`
}

// NetworkPolicy declares egress allowlist rules enforced by container/sandbox executors.
type NetworkPolicy struct {
	Mode  string   `yaml:"mode,omitempty" json:"mode,omitempty"` // "allowlist", "none", "open"
	Allow []string `yaml:"allow,omitempty" json:"allow,omitempty"`
}

// EnvironmentSpec defines a multi-repository workspace, its tracker scope, CI, tools, and network policy.
type EnvironmentSpec struct {
	Tracker  string            `yaml:"tracker,omitempty" json:"tracker,omitempty"`
	VCS      string            `yaml:"vcs,omitempty" json:"vcs,omitempty"`
	Scope    map[string]string `yaml:"scope,omitempty" json:"scope,omitempty"`
	Repos    []RepoSpec        `yaml:"repos,omitempty" json:"repos,omitempty"`
	Roles    []string          `yaml:"roles,omitempty" json:"roles,omitempty"` // standalone roles (e.g. mate)
	CI       CISpec            `yaml:"ci,omitempty" json:"ci,omitempty"`
	Tools    []string          `yaml:"tools,omitempty" json:"tools,omitempty"`
	Network  NetworkPolicy     `yaml:"network,omitempty" json:"network,omitempty"`
	VM       string            `yaml:"vm,omitempty" json:"vm,omitempty"`
	Setup    string            `yaml:"setup,omitempty" json:"setup,omitempty"`
	Settings map[string]any    `yaml:"settings,omitempty" json:"settings,omitempty"`
}

// WriteRepo returns the single writable repository of an environment, if any.
func (e EnvironmentSpec) WriteRepo() (RepoSpec, bool) {
	for _, r := range e.Repos {
		if r.Write {
			return r, true
		}
	}
	return RepoSpec{}, false
}

// SurfaceConfig configures a named surface instance (e.g., local, local-sbx, air).
type SurfaceConfig struct {
	Type         string         `yaml:"type" json:"type"` // "local", "air"
	Executor     string         `yaml:"executor,omitempty" json:"executor,omitempty"`
	Harness      string         `yaml:"harness,omitempty" json:"harness,omitempty"`
	MaxParallel  int            `yaml:"max_parallel,omitempty" json:"max_parallel,omitempty"`
	PollInterval string         `yaml:"poll_interval,omitempty" json:"poll_interval,omitempty"`
	WorktreeRoot string         `yaml:"worktree_root,omitempty" json:"worktree_root,omitempty"`
	ProjectID    string         `yaml:"project_id,omitempty" json:"project_id,omitempty"`
	Journal      string         `yaml:"journal,omitempty" json:"journal,omitempty"` // journal plugin; surface default when empty
	RunStats     string         `yaml:"run_stats,omitempty" json:"run_stats,omitempty"` // run stats provider plugin; surface default when empty
	Extra        map[string]any `yaml:"extra,omitempty" json:"extra,omitempty"`
}

// ExecutorConfig configures a named executor (worktree, docker, docker-sandbox).
type ExecutorConfig struct {
	Type       string            `yaml:"type" json:"type"` // "worktree", "docker", "docker-sandbox"
	Image      string            `yaml:"image,omitempty" json:"image,omitempty"`
	Dockerfile string            `yaml:"dockerfile,omitempty" json:"dockerfile,omitempty"`
	SBXVersion string            `yaml:"sbx_version,omitempty" json:"sbx_version,omitempty"`
	CPUs       int               `yaml:"cpus,omitempty" json:"cpus,omitempty"`
	Memory     string            `yaml:"memory,omitempty" json:"memory,omitempty"`
	TimeoutSec int               `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	Secrets    map[string]string `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	Env        []string          `yaml:"env,omitempty" json:"env,omitempty"`
	AuthFiles  string            `yaml:"auth_files,omitempty" json:"auth_files,omitempty"`
	Network    NetworkPolicy     `yaml:"network,omitempty" json:"network,omitempty"`
}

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
	AgentRunsPerTicket  int            `yaml:"agent_runs_per_ticket,omitempty" json:"agent_runs_per_ticket,omitempty"`
	FixRounds           int            `yaml:"fix_rounds,omitempty" json:"fix_rounds,omitempty"`
	MaxCostUSDPerTicket float64        `yaml:"max_cost_usd_per_ticket,omitempty" json:"max_cost_usd_per_ticket,omitempty"`
	RunTimeoutMinutes   int            `yaml:"run_timeout_minutes,omitempty" json:"run_timeout_minutes,omitempty"`
	StaleHours          int            `yaml:"stale_hours,omitempty" json:"stale_hours,omitempty"`
	PromptLines         map[string]int `yaml:"prompt_lines,omitempty" json:"prompt_lines,omitempty"`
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
	Output              string                 `yaml:"output,omitempty" json:"output,omitempty"` // "read-only", "create-pr", "push-to-source", "push-to-new-branch", "as-instructed"
	OutputDescription   string                 `yaml:"output_description,omitempty" json:"output_description,omitempty"`
	ResultsBranchPrefix string                 `yaml:"results_branch_prefix,omitempty" json:"results_branch_prefix,omitempty"`
	MinIsolation        string                 `yaml:"min_isolation,omitempty" json:"min_isolation,omitempty"`
	Settings            map[string]any         `yaml:"settings,omitempty" json:"settings,omitempty"`
	Outcomes            map[string]OutcomeSpec `yaml:"outcomes,omitempty" json:"outcomes,omitempty"`
}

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

// CloneMap makes a shallow copy of a string map.
func CloneMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return nil
	}
	cp := make(map[K]V, len(m))
	maps.Copy(cp, m)
	return cp
}
