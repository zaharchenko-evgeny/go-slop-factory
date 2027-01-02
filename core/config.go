package core

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Definition is a loaded factory definition directory (factory.yaml + workflow.yaml).
type Definition struct {
	Dir string `json:"dir"`
	// Home and Version are set when Dir is a copy of one version (VersionFile). Home is the directory
	// the copy was made from: relative paths to data, and whoever owns the state, are resolved there.
	Home     string         `json:"home,omitempty"`
	Version  string         `json:"version,omitempty"`
	Factory  FactoryConfig  `json:"factory"`
	Workflow WorkflowConfig `json:"workflow"`
}

// HomeDir is the directory that the definition is kept in, also when Dir is a copy of one version.
func (d Definition) HomeDir() string { return cmp.Or(d.Home, d.Dir) }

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

// FactoryConfig represents factory.yaml: providers, environments and surfaces. Every other top-level key belongs to a domain (see Section).
type FactoryConfig struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Owner       string `yaml:"owner,omitempty" json:"owner,omitempty"`
	Surface     string `yaml:"surface,omitempty" json:"surface,omitempty"`
	// Workflow lists the files that describe the process, each in the format its name says.
	Workflow []string                  `yaml:"workflow,omitempty" json:"workflow,omitempty"`
	Trackers map[string]ProviderConfig `yaml:"trackers,omitempty" json:"trackers,omitempty"`

	Effects      map[string]EffectPluginConfig `yaml:"effects,omitempty" json:"effects,omitempty"`
	Environments map[string]EnvironmentSpec    `yaml:"environments,omitempty" json:"environments,omitempty"`
	Surfaces     map[string]SurfaceConfig      `yaml:"surfaces,omitempty" json:"surfaces,omitempty"`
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

// RepoSpec declares one repository checkout inside a multi-repo environment.
type RepoSpec struct {
	Name   string   `yaml:"name" json:"name"`
	URL    string   `yaml:"url" json:"url"`
	Branch string   `yaml:"branch,omitempty" json:"branch,omitempty"`
	Write  bool     `yaml:"write,omitempty" json:"write,omitempty"`
	Sparse []string `yaml:"sparse,omitempty" json:"sparse,omitempty"`
}

// NetworkPolicy declares egress allowlist rules enforced by container/sandbox executors.
type NetworkPolicy struct {
	Mode  string   `yaml:"mode,omitempty" json:"mode,omitempty"` // "allowlist", "none", "open"
	Allow []string `yaml:"allow,omitempty" json:"allow,omitempty"`
}

// EnvironmentSpec defines a multi-repository workspace, its tracker scope, tools, and network policy.
// Every other key of the block (Config) belongs to the plugin that reads it, which decodes it with Decode.
type EnvironmentSpec struct {
	Tracker string            `yaml:"tracker,omitempty" json:"tracker,omitempty"`
	VCS     string            `yaml:"vcs,omitempty" json:"vcs,omitempty"`
	Scope   map[string]string `yaml:"scope,omitempty" json:"scope,omitempty"`
	Repos   []RepoSpec        `yaml:"repos,omitempty" json:"repos,omitempty"`
	Roles   []string          `yaml:"roles,omitempty" json:"roles,omitempty"` // standalone roles (e.g. mate)
	Tools   []string          `yaml:"tools,omitempty" json:"tools,omitempty"`
	Network NetworkPolicy     `yaml:"network,omitempty" json:"network,omitempty"`
	// Setup is a script path relative to the definition dir, run after the checkout. Inline shell is
	// refused at load.
	Setup    string         `yaml:"setup,omitempty" json:"setup,omitempty"`
	Settings map[string]any `yaml:"settings,omitempty" json:"settings,omitempty"`
	Config   map[string]any `yaml:",inline" json:"config,omitempty"`
}

// Decode unmarshals e.Config into dst via YAML.
func (e EnvironmentSpec) Decode(dst any) error { return decodeInline(e.Config, dst) }

// WriteRepos returns every writable repository of an environment, in declaration order.
func (e EnvironmentSpec) WriteRepos() []RepoSpec {
	var out []RepoSpec
	for _, r := range e.Repos {
		if r.Write {
			out = append(out, r)
		}
	}
	return out
}

// WriteRepo returns the first writable repository of an environment, if any.
func (e EnvironmentSpec) WriteRepo() (RepoSpec, bool) {
	for _, r := range e.Repos {
		if r.Write {
			return r, true
		}
	}
	return RepoSpec{}, false
}

// OrderedEnvironments lists environment names with more-specific scopes before less-specific or
// unscoped catch-all environments (such as intake), breaking ties by name.
func OrderedEnvironments(envs map[string]EnvironmentSpec) []string {
	names := make([]string, 0, len(envs))
	for n := range envs {
		names = append(names, n)
	}
	slices.SortFunc(names, func(a, b string) int {
		if d := len(envs[b].Scope) - len(envs[a].Scope); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	return names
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

// EffectPluginConfig configures a custom or external EffectHandler plugin in factory.yaml.
type EffectPluginConfig struct {
	Adapter string `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	// Kinds are the effect kinds the plugin serves: Compile accepts them and the engine routes them here.
	Kinds  []string       `yaml:"kinds,omitempty" json:"kinds,omitempty"`
	Config map[string]any `yaml:",inline" json:"config,omitempty"`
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
	// PausedWhen is a CEL condition under which the timeout does not count, for a step that waits for a person.
	PausedWhen string `yaml:"paused_when,omitempty" json:"paused_when,omitempty"`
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
	Agent        string                 `yaml:"agent" json:"agent"`
	Environment  string                 `yaml:"environment,omitempty" json:"environment,omitempty"`
	Environments []string               `yaml:"environments,omitempty" json:"environments,omitempty"`
	On           []string               `yaml:"on,omitempty" json:"on,omitempty"`
	After        []string               `yaml:"after,omitempty" json:"after,omitempty"`
	Filters      map[string]string      `yaml:"filters,omitempty" json:"filters,omitempty"`
	When         string                 `yaml:"when,omitempty" json:"when,omitempty"`
	Settings     map[string]any         `yaml:"settings,omitempty" json:"settings,omitempty"`
	Outcomes     map[string]OutcomeSpec `yaml:"outcomes,omitempty" json:"outcomes,omitempty"`
	// Actions are the effects the agent may apply while it works, by name. See ActionSpec.
	Actions map[string]ActionSpec `yaml:"actions,omitempty" json:"actions,omitempty"`
	// Config holds the node keys that a domain claims in Domain.NodeKeys; read them with Decode.
	Config map[string]any `yaml:",inline" json:"config,omitempty"`
}

// Decode unmarshals n.Config into dst via YAML.
func (n NodeSpec) Decode(dst any) error { return decodeInline(n.Config, dst) }

// OutcomeSpec describes what effects apply when an agent reports a named outcome.
type OutcomeSpec struct {
	// Description tells the agent when to report this outcome.
	Description string           `yaml:"description,omitempty" json:"description,omitempty"`
	If          string           `yaml:"if,omitempty" json:"if,omitempty"`
	Else        string           `yaml:"else,omitempty" json:"else,omitempty"`
	Do          []map[string]any `yaml:"do,omitempty" json:"do,omitempty"`
}

// ActionSpec describes what effects apply each time a running agent calls a named action. Unlike an
// outcome it leaves the agent working, so it may neither move the task nor start or cancel a run.
type ActionSpec struct {
	// Description tells the agent when to use the action.
	Description string           `yaml:"description,omitempty" json:"description,omitempty"`
	If          string           `yaml:"if,omitempty" json:"if,omitempty"`
	Do          []map[string]any `yaml:"do" json:"do"`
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
