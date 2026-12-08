package core

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Tracker reads and mutates task state in an external or local issue tracker.
type Tracker interface {
	Name() string
	ReadTask(ctx context.Context, ref TaskRef) (TaskFacts, error)
	ListActive(ctx context.Context, scope map[string]string) ([]TaskRef, error)
	EnsureStages(ctx context.Context, stages []string) error
	Apply(ctx context.Context, eff Effect) error
	Poll(ctx context.Context, scope map[string]string, since time.Time) ([]Event, error)
}

// NewTaskSpec describes a standalone root task to create in a tracker.
type NewTaskSpec struct {
	Title  string            `json:"title"`
	Body   string            `json:"body,omitempty"`
	Stage  string            `json:"stage,omitempty"`
	Labels []string          `json:"labels,omitempty"`
	Fields map[string]string `json:"fields,omitempty"`
}

// TaskCreator is implemented by trackers that can create standalone root tasks.
type TaskCreator interface {
	CreateTask(ctx context.Context, spec NewTaskSpec) (TaskRef, error)
}

// VCS reads pull request / branch state and applies git/PR mutations.
type VCS interface {
	Name() string
	ReadPR(ctx context.Context, repo RepoSpec, branch string) (*PRFacts, error)
	PushBranch(ctx context.Context, worktree, branch string) (headSHA string, err error)
	Apply(ctx context.Context, eff Effect) error
}

// PlanItem describes a single planned infrastructure or tracker change during deploy.
type PlanItem struct {
	Action string `json:"action"` // "create", "update", "delete", "noop"
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
}

// Plan is the diff produced by Surface.Plan before Surface.Apply writes anything.
type Plan struct {
	Surface string     `json:"surface"`
	Items   []PlanItem `json:"items"`
}

// StartOpts configures Surface.Start.
type StartOpts struct {
	Foreground bool
}

// RunOpts configures Surface.RunTask.
type RunOpts struct {
	Step        bool
	DryRun      bool
	Environment string
}

// SurfaceStatus summarizes runtime health of a deployed surface.
type SurfaceStatus struct {
	Surface    string `json:"surface"`
	Deployed   bool   `json:"deployed"`
	Running    bool   `json:"running"`
	PID        int    `json:"pid,omitempty"`
	ActiveRuns int    `json:"active_runs"`
	Detail     string `json:"detail,omitempty"`
}

// Surface controls factory lifecycle (deploy, undeploy, start, stop, run) on one hosting platform.
type Surface interface {
	Name() string
	SupportedEffects() []string
	Plan(ctx context.Context, def Definition) (Plan, error)
	Apply(ctx context.Context, def Definition, plan Plan) error
	Remove(ctx context.Context, def Definition, purge bool) error
	Start(ctx context.Context, def Definition, opts StartOpts) error
	Stop(ctx context.Context, def Definition, now bool) error
	Status(ctx context.Context, def Definition) (SurfaceStatus, error)
	RunTask(ctx context.Context, def Definition, ref TaskRef, opts RunOpts) (*TickResult, error)
}

// Caps declares what isolation and policy guarantees an Executor enforces.
type Caps struct {
	Isolation     string `json:"isolation"` // "host", "container", "microvm"
	NetworkPolicy bool   `json:"network_policy"`
	ReadOnlyMount bool   `json:"read_only_mount"`
}

// IsolationRank compares isolation tiers for MinIsolation validation.
func IsolationRank(level string) int {
	switch level {
	case "", "none", "host":
		return 1
	case "container", "docker":
		return 2
	case "microvm", "sandbox", "docker-sandbox":
		return 3
	default:
		return 0
	}
}

// WorkspaceSpec describes the multi-repo workspace to prepare for one run.
type WorkspaceSpec struct {
	FactoryName string
	RunID       RunID
	Environment EnvironmentSpec
	Branch      string
	Detach      bool // detach even the writable repo so concurrent read-only nodes never lock the branch
	StateDir    string
	WorkDirRoot string
	SkillsDir   string
	ConfigDir   string
	OutDir      string
	ToolBinDirs []string
	ToolHash    string
}

// Workspace is a prepared multi-repo execution directory managed by an Executor.
type Workspace struct {
	RunID       RunID
	RootDir     string            // <worktree-root>/<factory>/<run-id>
	WorkDir     string            // agent cwd (<RootDir>/<write-repo>)
	WriteRepo   string            // name of the single writable repo (empty for read-only envs)
	RepoDirs    map[string]string // repo name -> path
	ReadOnlySet map[string]bool
	OutDir      string
	SkillsDir   string
	ConfigDir   string
	Meta        map[string]string // executor-specific metadata (e.g., container ID)
}

// AgentCmd is the resolved command, environment, and prompt input for running an Agent.
type AgentCmd struct {
	Binary     string
	Args       []string
	Env        map[string]string
	WorkDir    string
	PromptFile string
	ConfigFile string
}

// AgentRunSpec holds everything an Agent harness adapter needs to build an AgentCmd.
type AgentRunSpec struct {
	RunID      RunID
	Node       string
	Model      string
	Reasoning  string
	PromptText string
	PromptFile string
	WorkDir    string
	SkillsDir  string
	ConfigDir  string
	OutDir     string
	MCPs       map[string]LocalMCPBinding
	Env        map[string]string
	Settings   map[string]any
}

// RunHandle tracks a started run in an Executor.
type RunHandle struct {
	RunID      RunID
	ExternalID string // PID, container ID, or sandbox name
	StartedAt  time.Time
}

// RunOutput holds the collected exit status, logs, usage, and parsed OutcomeReport from a finished run.
type RunOutput struct {
	RunID    RunID
	State    RunState
	ExitCode int
	Stdout   string
	Stderr   string
	Outcome  *OutcomeReport
	Usage    RunUsage
}

// Executor prepares isolated workspaces and runs agent commands inside them.
type Executor interface {
	Name() string
	Caps() Caps
	Prepare(ctx context.Context, spec WorkspaceSpec) (Workspace, error)
	Start(ctx context.Context, ws Workspace, cmd AgentCmd) (RunHandle, error)
	Status(ctx context.Context, id RunID) (RunState, error)
	Collect(ctx context.Context, ws Workspace) (RunOutput, error)
	Stop(ctx context.Context, id RunID) error
	Teardown(ctx context.Context, id RunID) error
	List(ctx context.Context) ([]RunID, error)
}

// Agent translates a neutral AgentRunSpec into a harness-specific CLI command and config files.
type Agent interface {
	Name() string
	BuildCommand(spec AgentRunSpec) (AgentCmd, error)
}

// EffectHandler applies one or more custom or cross-cutting effect kinds (e.g. log.put, notify).
type EffectHandler interface {
	Name() string
	Kinds() []string
	Apply(ctx context.Context, eff Effect) error
}

// EventSourceSlot is the Registry slot name for pluggable event sources (cron, webhooks, VCS pollers).
const EventSourceSlot = "event.source"

// EventSource produces wake events for a running surface loop.
type EventSource interface {
	Name() string
	Run(ctx context.Context, emit func(Event)) error
}

// EventSourceFactory constructs an EventSource for a factory definition and optional surface config.
type EventSourceFactory func(def Definition, cfg map[string]any) (EventSource, error)

// RegisterEventSource registers an EventSourceFactory into the event.source slot on r.
func RegisterEventSource(r *Registry, name string, fn EventSourceFactory) {
	ProvideSlot(r, EventSourceSlot, name, fn)
}

// LookupEventSource retrieves a registered EventSourceFactory by name.
func LookupEventSource(r *Registry, name string) (EventSourceFactory, bool) {
	return LookupSlot[EventSourceFactory](r, EventSourceSlot, name)
}

// ListEventSources returns the sorted names of all registered event sources on r.
func ListEventSources(r *Registry) []string {
	return ListSlot(r, EventSourceSlot)
}

// Plugin registers one or more providers into a core Registry.
type Plugin interface {
	Name() string
	Register(r *Registry) error
}

// Factory constructors registered by plugins.
type (
	TrackerFactory       func(name string, cfg TrackerConfig) (Tracker, error)
	VCSFactory           func(name string, cfg VCSConfig) (VCS, error)
	SurfaceFactory       func(name string, cfg SurfaceConfig, reg *Registry) (Surface, error)
	ExecutorFactory      func(name string, cfg ExecutorConfig) (Executor, error)
	EffectHandlerFactory func(name string, cfg map[string]any) (EffectHandler, error)
	JournalFactory       func(name string, cfg JournalConfig) (Journal, error)
	ObserverFactory      func(name string, cfg map[string]any) (Observer, error)
	EvaluatorFactory     func(name string, cfg EvalConfig) (Evaluator, error)
	RunStatsFactory      func(name string, cfg RunStatsConfig) (RunStatsProvider, error)
)

// Registry holds all registered pluggable providers and plugin-declared typed slots.
type Registry struct {
	mu         sync.RWMutex
	plugins    map[string]Plugin
	trackers   map[string]TrackerFactory
	vcs        map[string]VCSFactory
	surfaces   map[string]SurfaceFactory
	execs      map[string]ExecutorFactory
	agents     map[string]Agent
	effects    map[string]EffectHandlerFactory
	journals   map[string]JournalFactory
	observers  map[string]ObserverFactory
	evaluators map[string]EvaluatorFactory
	runStats   map[string]RunStatsFactory
	slots      map[string]map[string]any
}

// NewRegistry creates an empty plugin registry.
func NewRegistry() *Registry {
	return &Registry{
		plugins:    map[string]Plugin{},
		trackers:   map[string]TrackerFactory{},
		vcs:        map[string]VCSFactory{},
		surfaces:   map[string]SurfaceFactory{},
		execs:      map[string]ExecutorFactory{},
		agents:     map[string]Agent{},
		effects:    map[string]EffectHandlerFactory{},
		journals:   map[string]JournalFactory{},
		observers:  map[string]ObserverFactory{},
		evaluators: map[string]EvaluatorFactory{},
		runStats:   map[string]RunStatsFactory{},
		slots:      map[string]map[string]any{},
	}
}

// ProvideSlot registers a typed provider for a plugin-declared slot (for example,
// plugins/notifications declares "notifications.channel" and plugins/slack provides "slack").
func ProvideSlot[T any](r *Registry, slot, name string, provider T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.slots[slot] == nil {
		r.slots[slot] = map[string]any{}
	}
	r.slots[slot][name] = provider
}

// LookupSlot retrieves a typed provider registered under slot and name.
func LookupSlot[T any](r *Registry, slot, name string) (T, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var zero T
	m := r.slots[slot]
	if m == nil {
		return zero, false
	}
	raw, ok := m[name]
	if !ok {
		return zero, false
	}
	typed, ok := raw.(T)
	if !ok {
		return zero, false
	}
	return typed, true
}

// ListSlot returns the sorted names of all providers registered for a slot.
func ListSlot(r *Registry, slot string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m := r.slots[slot]
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Register installs a Plugin by invoking its Register method.
func (r *Registry) Register(p Plugin) error {
	if p == nil {
		return fmt.Errorf("plugin is nil")
	}
	r.mu.Lock()
	if _, exists := r.plugins[p.Name()]; exists {
		r.mu.Unlock()
		return fmt.Errorf("plugin %q already registered", p.Name())
	}
	r.plugins[p.Name()] = p
	r.mu.Unlock()
	if err := p.Register(r); err != nil {
		r.mu.Lock()
		delete(r.plugins, p.Name())
		r.mu.Unlock()
		return fmt.Errorf("register plugin %q: %w", p.Name(), err)
	}
	return nil
}

func (r *Registry) RegisterTracker(adapter string, fn TrackerFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trackers[adapter] = fn
}

func (r *Registry) RegisterVCS(adapter string, fn VCSFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.vcs[adapter] = fn
}

func (r *Registry) RegisterSurface(kind string, fn SurfaceFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.surfaces[kind] = fn
}

func (r *Registry) RegisterExecutor(kind string, fn ExecutorFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.execs[kind] = fn
}

func (r *Registry) RegisterAgent(a Agent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.agents[a.Name()] = a
}

func (r *Registry) RegisterEffectHandler(name string, fn EffectHandlerFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.effects[name] = fn
}

// RegisterJournal registers a journal plugin under name.
func (r *Registry) RegisterJournal(name string, fn JournalFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.journals[name] = fn
}

// NewJournal opens the journal plugin registered under name.
func (r *Registry) NewJournal(name string, cfg JournalConfig) (Journal, error) {
	r.mu.RLock()
	fn, ok := r.journals[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown journal %q (registered: %v)", name, r.ListJournals())
	}
	return fn(name, cfg)
}

// HasJournal reports whether a journal plugin is registered under name.
func (r *Registry) HasJournal(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.journals[name]
	return ok
}

func (r *Registry) NewTracker(name string, cfg TrackerConfig) (Tracker, error) {
	r.mu.RLock()
	fn, ok := r.trackers[cfg.Adapter]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown tracker adapter %q (registered: %v)", cfg.Adapter, r.ListTrackers())
	}
	return fn(name, cfg)
}

func (r *Registry) NewVCS(name string, cfg VCSConfig) (VCS, error) {
	r.mu.RLock()
	fn, ok := r.vcs[cfg.Adapter]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown vcs adapter %q (registered: %v)", cfg.Adapter, r.ListVCS())
	}
	return fn(name, cfg)
}

func (r *Registry) NewSurface(name string, cfg SurfaceConfig) (Surface, error) {
	r.mu.RLock()
	fn, ok := r.surfaces[cfg.Type]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown surface type %q (registered: %v)", cfg.Type, r.ListSurfaces())
	}
	return fn(name, cfg, r)
}

func (r *Registry) NewExecutor(name string, cfg ExecutorConfig) (Executor, error) {
	r.mu.RLock()
	fn, ok := r.execs[cfg.Type]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown executor type %q (registered: %v)", cfg.Type, r.ListExecutors())
	}
	return fn(name, cfg)
}

func (r *Registry) Agent(name string) (Agent, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.agents[name]
	return a, ok
}

func (r *Registry) NewEffectHandler(name string, cfg map[string]any) (EffectHandler, error) {
	r.mu.RLock()
	fn, ok := r.effects[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown effect handler %q (registered: %v)", name, r.ListEffectHandlers())
	}
	return fn(name, cfg)
}

func (r *Registry) HasTracker(adapter string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.trackers[adapter]
	return ok
}

func (r *Registry) HasVCS(adapter string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.vcs[adapter]
	return ok
}

func (r *Registry) HasSurface(kind string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.surfaces[kind]
	return ok
}

func (r *Registry) HasExecutor(kind string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.execs[kind]
	return ok
}

func (r *Registry) HasEffectHandler(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.effects[name]
	return ok
}

func (r *Registry) RegisterObserver(adapter string, fn ObserverFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observers[adapter] = fn
}

func (r *Registry) NewObserver(name, adapter string, cfg map[string]any) (Observer, error) {
	if adapter == "" {
		adapter = name
	}
	r.mu.RLock()
	fn, ok := r.observers[adapter]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown observer adapter %q (registered: %v)", adapter, r.ListObservers())
	}
	return fn(name, cfg)
}

func (r *Registry) HasObserver(adapter string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.observers[adapter]
	return ok
}

func (r *Registry) RegisterEvaluator(adapter string, fn EvaluatorFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.evaluators[adapter] = fn
}

func (r *Registry) NewEvaluator(name string, cfg EvalConfig) (Evaluator, error) {
	adapter := cfg.Adapter
	if adapter == "" {
		adapter = name
	}
	r.mu.RLock()
	fn, ok := r.evaluators[adapter]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown evaluator adapter %q (registered: %v)", adapter, r.ListEvaluators())
	}
	return fn(name, cfg)
}

func (r *Registry) HasEvaluator(adapter string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.evaluators[adapter]
	return ok
}

func (r *Registry) RegisterRunStats(adapter string, fn RunStatsFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runStats[adapter] = fn
}

func (r *Registry) NewRunStats(name string, cfg RunStatsConfig) (RunStatsProvider, error) {
	r.mu.RLock()
	fn, ok := r.runStats[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown run_stats provider %q (registered: %v)", name, r.ListRunStats())
	}
	return fn(name, cfg)
}

func (r *Registry) HasRunStats(adapter string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.runStats[adapter]
	return ok
}

func (r *Registry) ListTrackers() []string       { return sortedKeys(&r.mu, r.trackers) }
func (r *Registry) ListVCS() []string            { return sortedKeys(&r.mu, r.vcs) }
func (r *Registry) ListSurfaces() []string       { return sortedKeys(&r.mu, r.surfaces) }
func (r *Registry) ListExecutors() []string      { return sortedKeys(&r.mu, r.execs) }
func (r *Registry) ListAgents() []string         { return sortedKeys(&r.mu, r.agents) }
func (r *Registry) ListEffectHandlers() []string { return sortedKeys(&r.mu, r.effects) }
func (r *Registry) ListJournals() []string       { return sortedKeys(&r.mu, r.journals) }
func (r *Registry) ListObservers() []string      { return sortedKeys(&r.mu, r.observers) }
func (r *Registry) ListEvaluators() []string     { return sortedKeys(&r.mu, r.evaluators) }
func (r *Registry) ListRunStats() []string       { return sortedKeys(&r.mu, r.runStats) }
func (r *Registry) ListPlugins() []string        { return sortedKeys(&r.mu, r.plugins) }

func sortedKeys[V any](mu *sync.RWMutex, m map[string]V) []string {
	mu.RLock()
	defer mu.RUnlock()
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
