package core

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"sync"
	"time"

	"cel.dev/cel-go/cel"
)

// Tracker reads and mutates work-item state in an external or local store.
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

// RunOutput holds the collected exit status, logs, and parsed OutcomeReport from a finished run.
type RunOutput struct {
	RunID    RunID
	State    RunState
	ExitCode int
	Stdout   string
	Stderr   string
	Outcome  *OutcomeReport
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

// EffectHandler applies one or more effect kinds (e.g. log.put, notify, custom plugins).
type EffectHandler interface {
	Name() string
	Kinds() []string
	Apply(ctx context.Context, eff Effect) error
}

// TargetEffectHandler handles any effect directed at a specific target kind (e.g. "pr").
type TargetEffectHandler interface {
	Name() string
	TargetKind() string
	Apply(ctx context.Context, eff Effect) error
}

// FactProvider enriches Facts with a plugin-owned namespace during Engine.ReadFacts.
type FactProvider interface {
	Name() string
	Namespace() string
	Read(ctx context.Context, envName string, env EnvironmentSpec, ref TaskRef, current Facts) (any, error)
}

// EffectSpec declares pure, zero-I/O metadata for one domain effect kind so Compile, Decide,
// and DerivedEvents stay domain-agnostic.
type EffectSpec struct {
	Kind          string
	DefaultTarget string // e.g. "task", "pr", "env"
	CommitLast    bool   // ordered after non-commit effects (e.g. stage.set)
	Optional      bool   // no-op when no handler is configured (e.g. log.put, notify)
	ResolveTarget TargetResolver
	NaturalKey    func(eff Effect, facts Facts, ev Event) string
	Derived       func(eff Effect) []DerivedEventSpec
}

// TargetResolver enriches an Effect's Target Ref for a specific target kind (e.g. "pr").
type TargetResolver func(ref Ref, facts Facts, ev Event) Ref

// CELVarProvider computes extra top-level CEL variables from Facts (e.g. trackerkit's "labels").
type CELVarProvider func(facts Facts) map[string]any

// ReconcileHook runs before stage-level reconcile in ReconcileDecide (e.g. tracker state_rules).
// Returning handled=true short-circuits further reconcile for that task.
type ReconcileHook func(wf *CompiledWorkflow, facts Facts, envName string, now time.Time) ([]Effect, []RuleTrace, bool)

// ValidateHook performs plugin-specific static validation during ValidateAgainstRegistry.
type ValidateHook func(cw *CompiledWorkflow, reg *Registry, surfaceName string) []error

// Extension describes the explicit engine seams provided by a per-Engine domain runtime.
type Extension struct {
	Facts   FactProvider
	Effects EffectHandler
	Target  TargetEffectHandler
	Value   any
}

// EngineExtensionFactory attaches a per-Engine domain runtime during NewEngine.
type EngineExtensionFactory func(cw *CompiledWorkflow, reg *Registry) (Extension, error)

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

// Plugin registers one or more providers and domain specs into a core Registry.
type Plugin interface {
	Name() string
	Register(r *Registry) error
}

// Factory constructors registered by plugins.
type (
	TrackerFactory       func(name string, cfg ProviderConfig) (Tracker, error)
	SurfaceFactory       func(name string, cfg SurfaceConfig, reg *Registry) (Surface, error)
	ExecutorFactory      func(name string, cfg ExecutorConfig) (Executor, error)
	EffectHandlerFactory func(name string, cfg map[string]any) (EffectHandler, error)
	JournalFactory       func(name string, cfg JournalConfig) (Journal, error)
)

// Registry holds all registered pluggable providers, domain specs, and typed slots.
type Registry struct {
	mu               sync.RWMutex
	plugins          map[string]Plugin
	trackers         map[string]TrackerFactory
	surfaces         map[string]SurfaceFactory
	execs            map[string]ExecutorFactory
	agents           map[string]Agent
	effects          map[string]EffectHandlerFactory
	journals         map[string]JournalFactory
	slots               map[string]map[string]any
	effectSpecs         map[string]EffectSpec
	targetResolvers     map[string]TargetResolver
	preconditionAliases map[string]string
	factNamespaces      map[string]bool
	celOptions          []cel.EnvOption
	celVarProviders     []CELVarProvider
	reconcileHooks      map[string]ReconcileHook
	validateHooks       map[string]ValidateHook
	probeKinds          []string
	waitWakeEvents      []string
	runKeyFuncs         []RunKeyFunc
	engineExtensions    map[string]EngineExtensionFactory
}

// NewRegistry creates an empty plugin registry.
func NewRegistry() *Registry {
	return &Registry{
		plugins:             map[string]Plugin{},
		trackers:            map[string]TrackerFactory{},
		surfaces:            map[string]SurfaceFactory{},
		execs:               map[string]ExecutorFactory{},
		agents:              map[string]Agent{},
		effects:             map[string]EffectHandlerFactory{},
		journals:            map[string]JournalFactory{},
		slots:               map[string]map[string]any{},
		effectSpecs:         map[string]EffectSpec{},
		targetResolvers:     map[string]TargetResolver{},
		preconditionAliases: map[string]string{},
		factNamespaces:      map[string]bool{},
		reconcileHooks:      map[string]ReconcileHook{},
		validateHooks:       map[string]ValidateHook{},
		engineExtensions:    map[string]EngineExtensionFactory{},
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

// RegisterEffectSpec registers pure metadata for a domain effect kind.
func (r *Registry) RegisterEffectSpec(spec EffectSpec) {
	if spec.Kind == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.effectSpecs[spec.Kind] = spec
}

// EffectSpecs returns a snapshot copy of all registered EffectSpecs.
func (r *Registry) EffectSpecs() map[string]EffectSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]EffectSpec, len(r.effectSpecs))
	maps.Copy(out, r.effectSpecs)
	return out
}

// ListEffectKinds returns sorted names of engine-built-in plus all plugin-registered effect kinds.
func (r *Registry) ListEffectKinds() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	seen := map[string]bool{
		EffectStageSet:  true,
		EffectRunStart:  true,
		EffectRunCancel: true,
	}
	for k := range r.effectSpecs {
		seen[k] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// RegisterTargetResolver registers a resolver invoked for any Effect targeting targetKind (e.g. "pr").
func (r *Registry) RegisterTargetResolver(targetKind string, fn TargetResolver) {
	if targetKind == "" || fn == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.targetResolvers[targetKind] = fn
}

// TargetResolvers returns a snapshot copy of all registered TargetResolvers.
func (r *Registry) TargetResolvers() map[string]TargetResolver {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]TargetResolver, len(r.targetResolvers))
	maps.Copy(out, r.targetResolvers)
	return out
}

// RegisterPreconditionAlias maps a short Expect key (e.g. "head") to a dotted fact path (e.g. "pr.head").
func (r *Registry) RegisterPreconditionAlias(alias, path string) {
	if alias == "" || path == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.preconditionAliases[alias] = path
}

// PreconditionAliases returns a snapshot copy of all registered precondition aliases.
func (r *Registry) PreconditionAliases() map[string]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]string, len(r.preconditionAliases))
	maps.Copy(out, r.preconditionAliases)
	return out
}

// RegisterFactNamespace declares a top-level CEL variable namespace provided by a FactProvider (e.g. "pr").
func (r *Registry) RegisterFactNamespace(namespace string) {
	if namespace == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.factNamespaces[namespace] = true
}

// FactNamespaces returns the sorted list of registered fact namespaces.
func (r *Registry) FactNamespaces() []string {
	return sortedKeys(&r.mu, r.factNamespaces)
}

// RegisterCELOption adds a plugin CEL environment option (functions, macros, variables).
func (r *Registry) RegisterCELOption(opts ...cel.EnvOption) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.celOptions = append(r.celOptions, opts...)
}

// CELOptions returns a snapshot of registered plugin CEL options.
func (r *Registry) CELOptions() []cel.EnvOption {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]cel.EnvOption(nil), r.celOptions...)
}

// RegisterCELVarProvider registers a pure function that injects extra top-level CEL variables from Facts.
func (r *Registry) RegisterCELVarProvider(fn CELVarProvider) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.celVarProviders = append(r.celVarProviders, fn)
}

// CELVarProviders returns a snapshot of registered CELVarProviders.
func (r *Registry) CELVarProviders() []CELVarProvider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]CELVarProvider(nil), r.celVarProviders...)
}

// RegisterReconcileHook registers a named pure pre-reconcile hook.
func (r *Registry) RegisterReconcileHook(name string, fn ReconcileHook) {
	if name == "" || fn == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reconcileHooks[name] = fn
}

// ReconcileHooks returns registered reconcile hooks in deterministic name order.
func (r *Registry) ReconcileHooks() []ReconcileHook {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.reconcileHooks))
	for k := range r.reconcileHooks {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]ReconcileHook, 0, len(names))
	for _, n := range names {
		out = append(out, r.reconcileHooks[n])
	}
	return out
}

// RegisterValidateHook registers a named plugin validator invoked during ValidateAgainstRegistry.
func (r *Registry) RegisterValidateHook(name string, fn ValidateHook) {
	if name == "" || fn == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.validateHooks[name] = fn
}

// ValidateHooks returns registered validate hooks in deterministic name order.
func (r *Registry) ValidateHooks() []ValidateHook {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.validateHooks))
	for k := range r.validateHooks {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]ValidateHook, 0, len(names))
	for _, n := range names {
		out = append(out, r.validateHooks[n])
	}
	return out
}

// RegisterProbeKinds appends domain event kinds probed by surfaces to discover next work.
func (r *Registry) RegisterProbeKinds(kinds ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range kinds {
		if k != "" {
			r.probeKinds = append(r.probeKinds, k)
		}
	}
}

// ProbeKinds returns deduplicated probe event kinds in registration order, starting with stage.changed
// and ending with schedule.tick.
func (r *Registry) ProbeKinds() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	seen := map[string]bool{EventStageChanged: true}
	out := []string{EventStageChanged}
	for _, k := range r.probeKinds {
		if k == EventScheduleTick || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	out = append(out, EventScheduleTick)
	return out
}

// RegisterWaitWakeEvents appends event kinds emitted when a waiting stage's wait condition becomes true.
func (r *Registry) RegisterWaitWakeEvents(kinds ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range kinds {
		if k != "" {
			r.waitWakeEvents = append(r.waitWakeEvents, k)
		}
	}
}

// WaitWakeEvents returns deduplicated wait-wake event kinds in registration order.
func (r *Registry) WaitWakeEvents() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	seen := map[string]bool{}
	var out []string
	for _, k := range r.waitWakeEvents {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// RegisterRunKeyFunc registers a pure function that appends a domain token (e.g. PR head SHA)
// to run.start natural idempotency keys.
func (r *Registry) RegisterRunKeyFunc(fn RunKeyFunc) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runKeyFuncs = append(r.runKeyFuncs, fn)
}

// RunKeyFuncs returns a snapshot of registered RunKeyFuncs.
func (r *Registry) RunKeyFuncs() []RunKeyFunc {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]RunKeyFunc(nil), r.runKeyFuncs...)
}

// RegisterEngineExtension registers a per-Engine extension factory instantiated by NewEngine.
func (r *Registry) RegisterEngineExtension(name string, fn EngineExtensionFactory) {
	if name == "" || fn == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.engineExtensions[name] = fn
}

func (r *Registry) engineExtensionNames() []string {
	return sortedKeys(&r.mu, r.engineExtensions)
}

func (r *Registry) engineExtension(name string) EngineExtensionFactory {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.engineExtensions[name]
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

func (r *Registry) NewTracker(name string, cfg ProviderConfig) (Tracker, error) {
	r.mu.RLock()
	fn, ok := r.trackers[cfg.Adapter]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown tracker adapter %q (registered: %v)", cfg.Adapter, r.ListTrackers())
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

func (r *Registry) ListTrackers() []string       { return sortedKeys(&r.mu, r.trackers) }
func (r *Registry) ListSurfaces() []string       { return sortedKeys(&r.mu, r.surfaces) }
func (r *Registry) ListExecutors() []string      { return sortedKeys(&r.mu, r.execs) }
func (r *Registry) ListAgents() []string         { return sortedKeys(&r.mu, r.agents) }
func (r *Registry) ListEffectHandlers() []string { return sortedKeys(&r.mu, r.effects) }
func (r *Registry) ListJournals() []string       { return sortedKeys(&r.mu, r.journals) }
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
