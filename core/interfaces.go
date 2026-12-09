package core

import (
	"context"
	"io"
	"time"
)

// Tracker reads and mutates work-item state in an external or local store.
// Implementations must be safe for concurrent use: a surface drives several tasks at once
// through one instance. Calls for one task come from one driver at a time.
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

// SubmitResult reports what Surface.Submit did with one event.
type SubmitResult struct {
	// Queued is set when another driver holds the task: the event stays pending for that driver.
	Queued bool        `json:"queued,omitempty"`
	Tick   *TickResult `json:"tick,omitempty"`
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
	// Submit applies one event of a task, or a taskless one, the way the surface applies its own
	// events. The surface binds an empty environment or tracker of d.Event.
	Submit(ctx context.Context, def Definition, d Delivery) (SubmitResult, error)
}

// RunStatsSurface opens the usage provider for a surface. A supplied journal is borrowed.
type RunStatsSurface interface {
	OpenRunStats(context.Context, *CompiledWorkflow, Journal) (RunStatsProvider, io.Closer, error)
}

// ExecutorSurface is a Surface that runs agents through an executor.
// ValidateAgainstRegistry checks every node's min_isolation against that executor's caps.
type ExecutorSurface interface {
	Surface
	// ExecutorName is the key in executors, or "" for the surface's built-in default.
	ExecutorName() string
	// DefaultExecutorType is the registered executor type used when ExecutorName is "".
	DefaultExecutorType() string
}

// JournalSurface is optionally implemented by a Surface that declares a default journal plugin.
type JournalSurface interface {
	DefaultJournal() string
}

// HaltSurface is optionally implemented by a Surface that supports a local kill switch.
type HaltSurface interface {
	Halt(ctx context.Context, def Definition, state HaltState) (HaltState, error)
	Resume(ctx context.Context, def Definition) error
	ReadHalt(ctx context.Context, def Definition) (HaltState, error)
}

// SkillDirProvider is optionally implemented by an Agent that defines a conventional project-relative
// directory for installed skills.
type SkillDirProvider interface {
	SkillDir() string
}

// Caps declares what isolation and policy guarantees an Executor enforces.
type Caps struct {
	Isolation        string `json:"isolation"` // "host", "container", "microvm"
	NetworkPolicy    bool   `json:"network_policy"`
	RestoreWorkspace bool   `json:"restore_workspace,omitempty"`
	ReadOnlyMount    bool   `json:"read_only_mount"`
}

// IsolationRank orders the isolation tiers host < container < microvm; empty is host. Any other
// value is 0.
func IsolationRank(level string) int {
	switch level {
	case "", "host":
		return 1
	case "container":
		return 2
	case "microvm":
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
	Restore     bool // require the existing workspace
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
	Binary          string
	Args            []string
	Env             map[string]string
	WorkDir         string
	PromptFile      string
	ConfigFile      string
	SessionID       string
	SessionFromLine func([]byte) string
	Stdout          io.Writer
}

// AgentRunSpec holds everything an Agent harness adapter needs to build an AgentCmd.
type AgentRunSpec struct {
	RunID           RunID
	Node            string
	Model           string
	Reasoning       string
	TaskID          string
	Environment     string
	Branch          string
	TrackSession    bool
	SessionID       string
	ResumeSessionID string
	PromptText      string
	PromptFile      string
	WorkDir         string
	SkillsDir       string
	ConfigDir       string
	OutDir          string
	MCPs            map[string]LocalMCPBinding
	Env             map[string]string
	Settings        map[string]any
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
// Implementations must be safe for concurrent use by several goroutines.
type EffectHandler interface {
	Name() string
	Kinds() []string
	Apply(ctx context.Context, eff Effect) error
}

// TargetEffectHandler handles any effect directed at a specific target kind (e.g. "pr").
// Implementations must be safe for concurrent use by several goroutines.
type TargetEffectHandler interface {
	Name() string
	TargetKind() string
	Apply(ctx context.Context, eff Effect) error
}

// FactProvider enriches Facts with a plugin-owned namespace during Engine.ReadFacts.
// Implementations must be safe for concurrent use by several goroutines.
type FactProvider interface {
	Name() string
	Namespace() string
	Read(ctx context.Context, envName string, env EnvironmentSpec, ref TaskRef, current Facts) (any, error)
}

// EffectSpec declares pure, zero-I/O metadata for one domain effect kind so Compile, Decide,
// and DerivedEvents stay domain-agnostic.
type EffectSpec struct {
	Kind            string
	DefaultTarget   string // e.g. "task", "pr", "env"
	AllowWhenHalted bool
	CommitLast      bool // ordered after non-commit effects (e.g. stage.set)
	Optional        bool // no-op when no handler is configured (e.g. log.put, notify)
	ResolveTarget   TargetResolver
	NaturalKey      func(eff Effect, facts Facts, ev Event) string
	Derived         func(eff Effect) []DerivedEventSpec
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

// EventSource produces wake events for a running surface loop. emit returns an error when the event
// was not stored; the source keeps it and offers it again (cron retries the tick, the VCS poll keeps its cursor).
type EventSource interface {
	Name() string
	Run(ctx context.Context, emit func(Event) error) error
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
	ObserverFactory      func(name string, cfg map[string]any) (Observer, error)
	RunStatsFactory      func(name string, cfg RunStatsConfig) (RunStatsProvider, error)
)
