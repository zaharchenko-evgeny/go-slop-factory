// Package vcs is the code-host / pull-request domain kit. It declares the VCS interface,
// PRFacts and Review types, PR/CI event and effect kinds, and registers the "pr" fact
// namespace, target effect handler, precondition mapping, derived events, and "vcs.adapter" slot.
package vcs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// AdapterSlot is the Registry slot name for concrete VCS adapters (github, local-git, exec).
const AdapterSlot = "vcs.adapter"

// ExtensionName is the Engine extension key under which Runtime is attached.
const ExtensionName = "vcs"

// FactNamespace is the Facts.Namespaces and CEL variable name populated by this plugin.
const FactNamespace = "pr"

// PR and CI event kinds emitted by VCS event sources and derived from VCS effects.
const (
	EventPROpened   = "pr.opened"
	EventPRPush     = "pr.pushed"
	EventPRReviewed = "pr.reviewed"
	EventPRMerged   = "pr.merged"
	EventCIUpdated  = "ci.updated"
)

// PR and branch effect kinds applied by VCS adapters.
const (
	EffectPROpen             = "pr.open"
	EffectReviewPut          = "review.put"
	EffectPRRequestReviewers = "pr.request_reviewers"
	EffectPRMirrorStage      = "pr.mirror_stage"
	EffectBranchUpdate       = "branch.update"
	EffectMerge              = "merge"
)

// Config is the decoded VCS configuration block from factory.yaml's `vcs:` section.
type Config struct {
	Adapter  string         `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	URL      string         `yaml:"url,omitempty" json:"url,omitempty"`
	TokenEnv string         `yaml:"token_env,omitempty" json:"token_env,omitempty"`
	BaseDir  string         `yaml:"base_dir,omitempty" json:"base_dir,omitempty"`
	Extra    map[string]any `yaml:"extra,omitempty" json:"extra,omitempty"`
	Raw      map[string]any `yaml:"-" json:"-"`
}

// ParseConfig decodes a core.ProviderConfig into a typed vcs.Config.
func ParseConfig(pc core.ProviderConfig) (Config, error) {
	cfg := Config{Adapter: pc.Adapter, Raw: maps.Clone(pc.Config)}
	if err := pc.Decode(&cfg); err != nil {
		return Config{}, err
	}
	cfg.Adapter = pc.Adapter
	return cfg, nil
}

// Review records a code review pinned to a commit head and focus.
type Review struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	IsBot     bool      `json:"is_bot"`
	Verdict   string    `json:"verdict"` // "approve", "request_changes", "comment"
	Focus     string    `json:"focus,omitempty"`
	Head      string    `json:"head"`
	Body      string    `json:"body,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// PRFacts holds fresh pull request state read from a VCS host.
type PRFacts struct {
	Number                    int      `json:"number"`
	Repo                      string   `json:"repo"`
	Branch                    string   `json:"branch"`
	Head                      string   `json:"head"`
	Base                      string   `json:"base"`
	Author                    string   `json:"author"`
	CI                        string   `json:"ci"`                // "green", "red", "pending", "none"
	CIMode                    string   `json:"ci_mode,omitempty"` // the environment's CIMode; set by the kit, not the adapter
	Reviews                   []Review `json:"reviews"`
	ApprovedAtHead            bool     `json:"approved_at_head"`
	ChangesRequestedAtHead    bool     `json:"changes_requested_at_head"`
	ProductChanged            bool     `json:"product_changed"`
	Conflicting               bool     `json:"conflicting"`
	Behind                    bool     `json:"behind"`
	Merged                    bool     `json:"merged"`
	ExternalReviewWaitExpired bool     `json:"external_review_wait_expired"`
	URL                       string   `json:"url"`
}

// ToFactMap projects PRFacts into a CEL/interpolation map (implements core.FactMap).
func (p *PRFacts) ToFactMap() map[string]any {
	if p == nil {
		return nil
	}
	return map[string]any{
		"number":                       int64(p.Number),
		"repo":                         p.Repo,
		"branch":                       p.Branch,
		"head":                         p.Head,
		"base":                         p.Base,
		"author":                       p.Author,
		"ci":                           p.CI,
		"ci_mode":                      p.CIMode,
		"approved_at_head":             p.ApprovedAtHead,
		"changes_requested_at_head":    p.ChangesRequestedAtHead,
		"product_changed":              p.ProductChanged,
		"conflicting":                  p.Conflicting,
		"behind":                       p.Behind,
		"merged":                       p.Merged,
		"external_review_wait_expired": p.ExternalReviewWaitExpired,
		"url":                          p.URL,
	}
}

// VCS reads pull request / branch state and applies git/PR mutations.
// Implementations must be safe for concurrent use by several goroutines.
type VCS interface {
	Name() string
	ReadPR(ctx context.Context, repo core.RepoSpec, branch string) (*PRFacts, error)
	PushBranch(ctx context.Context, worktree, branch string) (headSHA string, err error)
	Apply(ctx context.Context, eff core.Effect) error
}

// AdapterFactory constructs a VCS adapter from its decoded config.
type AdapterFactory func(name string, cfg Config) (VCS, error)

// RegisterAdapter registers a concrete VCS adapter into the vcs.adapter slot on r.
func RegisterAdapter(r *core.Registry, adapter string, fn AdapterFactory) {
	core.ProvideSlot(r, AdapterSlot, adapter, fn)
}

// LookupAdapter retrieves a registered VCS AdapterFactory by adapter name.
func LookupAdapter(r *core.Registry, adapter string) (AdapterFactory, bool) {
	return core.LookupSlot[AdapterFactory](r, AdapterSlot, adapter)
}

// HasAdapter reports whether a VCS adapter is registered on r.
func HasAdapter(r *core.Registry, adapter string) bool {
	_, ok := LookupAdapter(r, adapter)
	return ok
}

// ListAdapters returns sorted names of all registered VCS adapters on r.
func ListAdapters(r *core.Registry) []string {
	return core.ListSlot(r, AdapterSlot)
}

// NewAdapter instantiates a VCS adapter registered on r from a core.ProviderConfig.
func NewAdapter(r *core.Registry, name string, pc core.ProviderConfig) (VCS, error) {
	fn, ok := LookupAdapter(r, pc.Adapter)
	if !ok {
		return nil, fmt.Errorf("unknown vcs adapter %q (registered: %v)", pc.Adapter, ListAdapters(r))
	}
	cfg, err := ParseConfig(pc)
	if err != nil {
		return nil, fmt.Errorf("vcs %q config: %w", name, err)
	}
	return fn(name, cfg)
}

// PRFromFacts extracts *PRFacts from f.Namespaces["pr"], returning nil when absent.
func PRFromFacts(f core.Facts) *PRFacts {
	raw, ok := f.Namespace(FactNamespace)
	if !ok || raw == nil {
		return nil
	}
	pr, _ := raw.(*PRFacts)
	return pr
}

// SetPRFacts attaches pr to f.Namespaces["pr"].
func SetPRFacts(f *core.Facts, pr *PRFacts) {
	f.SetNamespace(FactNamespace, pr)
}

// PRTarget constructs a core.Ref targeting a pull request in repo on branch.
func PRTarget(env, repo, branch string) core.Ref {
	attrs := map[string]string{}
	if repo != "" {
		attrs["repo"] = repo
	}
	if branch != "" {
		attrs["branch"] = branch
	}
	return core.Ref{Kind: "pr", Env: env, Attrs: attrs}
}

// TargetRepo returns the repository name attached to eff.Target.
func TargetRepo(eff core.Effect) string { return eff.Target.Attr("repo") }

// TargetBranch returns the branch name attached to eff.Target.
func TargetBranch(eff core.Effect) string { return eff.Target.Attr("branch") }

// Plugin registers the VCS domain kit: "pr" fact namespace, PR effect specs, probe kinds,
// run.start head token, config validation, and the per-Engine VCS Runtime extension.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "vcs" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{
		Name:                ExtensionName,
		FactNamespaces:      []string{FactNamespace},
		ProbeKinds:          []string{EventPRPush, EventPRReviewed, EventCIUpdated},
		RunKey:              runKey,
		Validate:            validateVCS,
		Filter:              matchPRFilter,
		Extension:           newRuntime,
		PreconditionAliases: map[string]string{"head": "pr.head"},
		TargetResolvers:     map[string]core.TargetResolver{"pr": resolvePR},
		Effects:             effectSpecs,
	})
	return nil
}

func runKey(f core.Facts) string {
	if pr := PRFromFacts(f); pr != nil {
		return pr.Head
	}
	return ""
}

// matchPRFilter handles the PR and CI node filter keys. A value in the event wins over PR facts.
func matchPRFilter(key, want string, ev core.Event, facts core.Facts) (bool, bool) {
	raw, hasRaw := ev.Data[key]
	rawStr := ""
	if hasRaw && raw != nil {
		rawStr = fmt.Sprint(raw)
	}
	switch key {
	case "reviewer", "requested_reviewer", "review_state", "is_pr_draft":
		return hasRaw && strings.EqualFold(rawStr, want), true
	case "pr_author":
		if hasRaw {
			return strings.EqualFold(rawStr, want), true
		}
		pr := PRFromFacts(facts)
		return pr != nil && strings.EqualFold(pr.Author, want), true
	case "workflow_name", "job_name":
		return hasRaw && strings.Contains(strings.ToLower(rawStr), strings.ToLower(want)), true
	}
	return false, false
}

func resolvePR(ref core.Ref, facts core.Facts, _ core.Event) core.Ref {
	if ref.Attrs == nil {
		ref.Attrs = map[string]string{}
	}
	repo := facts.Env.WriteRepo
	branch := ""
	if pr := PRFromFacts(facts); pr != nil {
		if pr.Repo != "" {
			repo = pr.Repo
		}
		branch = pr.Branch
	}
	if repo != "" && ref.Attrs["repo"] == "" {
		ref.Attrs["repo"] = repo
	}
	if branch != "" && ref.Attrs["branch"] == "" {
		ref.Attrs["branch"] = branch
	}
	return ref
}

var effectSpecs = []core.EffectSpec{
	{
		Kind:          EffectPROpen,
		DefaultTarget: "pr",
		Derived: func(eff core.Effect) []core.DerivedEventSpec {
			return []core.DerivedEventSpec{{Kind: EventPRPush}}
		},
	},
	{
		Kind:          EffectReviewPut,
		DefaultTarget: "pr",
		NaturalKey: func(eff core.Effect, _ core.Facts, _ core.Event) string {
			head := fmt.Sprintf("%v", eff.Expect["head"])
			focus := fmt.Sprintf("%v", eff.Args["focus"])
			return core.EffectKey(eff.Kind, TargetRepo(eff), TargetBranch(eff), head, focus)
		},
		Derived: func(eff core.Effect) []core.DerivedEventSpec {
			data := map[string]any{}
			if v, ok := eff.Args["verdict"]; ok {
				data["verdict"] = v
			}
			if v, ok := eff.Args["focus"]; ok {
				data["focus"] = v
			}
			return []core.DerivedEventSpec{{Kind: EventPRReviewed, Data: data}}
		},
	},
	{
		Kind:          EffectPRRequestReviewers,
		DefaultTarget: "pr",
	},
	{
		Kind:          EffectPRMirrorStage,
		DefaultTarget: "pr",
	},
	{
		Kind:          EffectBranchUpdate,
		DefaultTarget: "pr",
		NaturalKey: func(eff core.Effect, _ core.Facts, _ core.Event) string {
			head := fmt.Sprintf("%v", eff.Expect["head"])
			return core.EffectKey(eff.Kind, TargetRepo(eff), TargetBranch(eff), head)
		},
		Derived: func(eff core.Effect) []core.DerivedEventSpec {
			return []core.DerivedEventSpec{{Kind: EventPRPush}}
		},
	},
	{
		Kind:          EffectMerge,
		DefaultTarget: "pr",
		NaturalKey: func(eff core.Effect, _ core.Facts, _ core.Event) string {
			head := fmt.Sprintf("%v", eff.Expect["head"])
			return core.EffectKey(eff.Kind, TargetRepo(eff), TargetBranch(eff), head)
		},
		Derived: func(eff core.Effect) []core.DerivedEventSpec {
			return []core.DerivedEventSpec{{Kind: EventPRMerged}}
		},
	},
}

func validateVCS(cw *core.CompiledWorkflow, reg *core.Registry, _ string) []error {
	var errs []error
	fc := cw.Definition.Factory
	for name, vc := range fc.VCS {
		if !HasAdapter(reg, vc.Adapter) {
			errs = append(errs, fmt.Errorf("vcs %q: unknown adapter %q", name, vc.Adapter))
		}
		if _, err := ParseConfig(vc); err != nil {
			errs = append(errs, fmt.Errorf("vcs %q: invalid config: %w", name, err))
		}
	}
	errs = append(errs, validateBranchPatterns(cw.Definition)...)
	for envName, env := range fc.Environments {
		if _, err := CIMode(env); err != nil {
			errs = append(errs, fmt.Errorf("environment %q: invalid ci: %w", envName, err))
		}
		if env.VCS != "" {
			if _, ok := fc.VCS[env.VCS]; !ok {
				errs = append(errs, fmt.Errorf("environment %q: unknown vcs %q", envName, env.VCS))
			}
		}
	}
	return errs
}

// validateBranchPatterns keeps the canonical branch free of {node} and makes create-pr nodes
// publish to it, so the PR fact provider observes their branch.
func validateBranchPatterns(def core.Definition) []error {
	var errs []error
	if pat, _ := def.Factory.Defaults.Settings["branch_pattern"].(string); strings.Contains(pat, "{node}") {
		errs = append(errs, fmt.Errorf("defaults.settings.branch_pattern %q cannot contain {node}", pat))
	}
	if pat, _ := def.Workflow.Settings.Extra["branch_pattern"].(string); strings.Contains(pat, "{node}") {
		errs = append(errs, fmt.Errorf("workflow settings branch_pattern %q cannot contain {node}", pat))
	}
	for envName, env := range def.Factory.Environments {
		if pat, _ := env.Settings["branch_pattern"].(string); strings.Contains(pat, "{node}") {
			errs = append(errs, fmt.Errorf("environment %q: branch_pattern %q cannot contain {node}", envName, pat))
		}
	}
	for nodeName, node := range def.Workflow.Nodes {
		if node.Output != core.OutputCreatePR {
			continue
		}
		envs := def.Workflow.EffectiveEnvironments(node, def.Factory.Environments)
		if len(envs) == 0 {
			envs = []string{""}
		}
		for _, envName := range envs {
			prPat, _ := core.EnvSettings(def, envName)["branch_pattern"].(string)
			runPat, _ := core.NodeSettings(def, envName, nodeName)["branch_pattern"].(string)
			if strings.Contains(runPat, "{node}") || runPat != prPat {
				errs = append(errs, fmt.Errorf("node %q (create-pr): branch_pattern %q must match environment PR branch_pattern %q", nodeName, runPat, prPat))
			}
		}
	}
	return errs
}

// Runtime is the per-Engine VCS extension: it holds configured VCS adapters, reads PRFacts
// during Engine.ReadFacts, and handles all effects targeting "pr".
type Runtime struct {
	cw       *core.CompiledWorkflow
	adapters map[string]VCS
}

var (
	_ core.FactProvider        = (*Runtime)(nil)
	_ core.TargetEffectHandler = (*Runtime)(nil)
)

func newRuntime(cw *core.CompiledWorkflow, reg *core.Registry) (core.Extension, error) {
	rt := &Runtime{
		cw:       cw,
		adapters: map[string]VCS{},
	}
	names := make([]string, 0, len(cw.Definition.Factory.VCS))
	for name := range cw.Definition.Factory.VCS {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		pc := cw.Definition.Factory.VCS[name]
		v, err := NewAdapter(reg, name, pc)
		if err != nil {
			_ = rt.Close()
			return core.Extension{}, fmt.Errorf("init vcs %q: %w", name, err)
		}
		rt.adapters[name] = v
	}
	return core.Extension{Facts: rt, Target: rt, Value: rt}, nil
}

// NewRuntime builds a VCS Runtime from pre-built adapters (useful in unit tests).
func NewRuntime(cw *core.CompiledWorkflow, adapters map[string]VCS) *Runtime {
	cp := map[string]VCS{}
	for k, v := range adapters {
		cp[k] = v
	}
	return &Runtime{cw: cw, adapters: cp}
}

// RuntimeFromEngine retrieves the VCS Runtime attached to eng, if any.
func RuntimeFromEngine(eng *core.Engine) (*Runtime, bool) {
	return core.EngineExtension[*Runtime](eng, ExtensionName)
}

// Resolve returns the VCS adapter configured for envName on eng, falling back to the first sorted adapter.
func Resolve(eng *core.Engine, envName string) (string, VCS, bool) {
	rt, ok := RuntimeFromEngine(eng)
	if !ok {
		return "", nil, false
	}
	return rt.Resolve(envName)
}

func (rt *Runtime) Name() string       { return ExtensionName }
func (rt *Runtime) Namespace() string  { return FactNamespace }
func (rt *Runtime) TargetKind() string { return "pr" }

// Adapters returns the configured VCS map.
func (rt *Runtime) Adapters() map[string]VCS { return rt.adapters }

// Close closes every adapter that implements io.Closer; Engine.Close calls it.
func (rt *Runtime) Close() error {
	var errs []error
	for _, v := range rt.adapters {
		if c, ok := v.(io.Closer); ok {
			errs = append(errs, c.Close())
		}
	}
	return errors.Join(errs...)
}

// Resolve returns the VCS of envName, else the first configured one in sorted order.
func (rt *Runtime) Resolve(envName string) (string, VCS, bool) {
	if rt == nil || len(rt.adapters) == 0 {
		return "", nil, false
	}
	name := ""
	if rt.cw != nil {
		name = rt.cw.Definition.Factory.Environments[envName].VCS
	}
	if name == "" {
		names := make([]string, 0, len(rt.adapters))
		for k := range rt.adapters {
			names = append(names, k)
		}
		sort.Strings(names)
		name = names[0]
	}
	v, ok := rt.adapters[name]
	return name, v, ok
}

// Read implements core.FactProvider for namespace "pr".
func (rt *Runtime) Read(ctx context.Context, envName string, env core.EnvironmentSpec, _ core.TaskRef, current core.Facts) (any, error) {
	if current.Task.ID == "" {
		return nil, nil
	}
	wr, ok := env.WriteRepo()
	if !ok {
		return nil, nil
	}
	_, v, ok := rt.Resolve(envName)
	if !ok {
		return nil, nil
	}
	branch := core.CanonicalBranch(rt.cw.Definition, envName, current.Task)
	pr, err := v.ReadPR(ctx, wr, branch)
	if err != nil {
		return nil, fmt.Errorf("read PR for %s (%s): %w", wr.Name, branch, err)
	}
	if pr == nil {
		return nil, nil
	}
	mode, err := CIMode(env)
	if err != nil {
		return nil, fmt.Errorf("environment %q: invalid ci: %w", envName, err)
	}
	out := *pr
	out.CIMode = mode
	return &out, nil
}

// Apply implements core.TargetEffectHandler for eff.Target.Kind == "pr".
func (rt *Runtime) Apply(ctx context.Context, eff core.Effect) error {
	vcsName, v, ok := rt.Resolve(eff.Target.Env)
	if !ok {
		return fmt.Errorf("no vcs %q for effect %s", vcsName, eff.Kind)
	}
	return v.Apply(ctx, eff)
}
