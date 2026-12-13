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
	// BlockedBy lists refs on the same tracker that must close before this task proceeds.
	BlockedBy []string `json:"blocked_by,omitempty"`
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
	OpenRunStats(context.Context, *CompiledWorkflow, DeliveryJournal) (RunStatsProvider, io.Closer, error)
}

// JournalSurface is optionally implemented by a Surface that declares a default journal plugin.
type JournalSurface interface {
	DefaultJournal() string
}

// EnvSupplyingSurface is optionally implemented by a Surface that reaches agents without a local
// export: it injects the value of a provided_by env spec itself, and it deploys through the local gh
// login rather than a GH_TOKEN the deployer exported. A surface without it needs the export.
type EnvSupplyingSurface interface {
	SuppliesEnv() bool
}

// HaltSurface is optionally implemented by a Surface that supports a local kill switch.
type HaltSurface interface {
	Halt(ctx context.Context, def Definition, state HaltState) (HaltState, error)
	Resume(ctx context.Context, def Definition) error
	ReadHalt(ctx context.Context, def Definition) (HaltState, error)
}

// RemoteSurface is optionally implemented by a Surface whose journal, task locks, and executor live
// elsewhere. Forward runs the factory CLI next to them. It reports forwarded false when this process is
// already there, and the CLI then runs the command itself.
type RemoteSurface interface {
	Forward(ctx context.Context, def Definition, req ForwardRequest) (exit int, forwarded bool, err error)
}

// ForwardRequest is one CLI invocation to run where the surface's state lives.
type ForwardRequest struct {
	// Args are --json when set, then the subcommand and its arguments; the surface adds -C and --surface
	// itself. Laptop file arguments are already expanded: the remote side cannot read them.
	Args           []string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	TTY            bool
}

// RemoteUISurface is optionally implemented by a RemoteSurface that runs the progress UI next to its
// state. ServeUI makes that UI reachable at addr (host:port) on this machine and blocks until ctx ends,
// writing the tool's own progress lines to out. It reports served false inside the surface's own pod,
// where the CLI serves the UI itself.
type RemoteUISurface interface {
	ServeUI(ctx context.Context, def Definition, addr string, out io.Writer) (served bool, err error)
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

// ArgType classifies the value shape of an effect argument or outcome input field.
type ArgType string

const (
	ArgString     ArgType = "string"
	ArgInt        ArgType = "integer"
	ArgBool       ArgType = "boolean"
	ArgStringList ArgType = "string_list"
	ArgJSON       ArgType = "json"
)

// ArgSpec describes one named argument of an EffectSpec (for flag, schema, and skill generation).
type ArgSpec struct {
	Type        ArgType `json:"type,omitempty"`
	Description string  `json:"description,omitempty"`
}

// EffectSpec declares pure, zero-I/O metadata for one domain effect kind so Compile, Decide,
// and DerivedEvents stay domain-agnostic.
type EffectSpec struct {
	Kind            string
	DefaultTarget   string // e.g. "task", "pr", "env"
	Description     string
	Args            map[string]ArgSpec
	Needs           []string // static needs: "secret:<ENV_VAR>" or "egress:<host>"
	NeedsFrom       func(def Definition, envName string) []string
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

// EventProducerSlot is the Registry slot name for declaring which event kinds an EventSource or
// tracker adapter emits in an environment on a polling/daemon surface (zero I/O).
const EventProducerSlot = "event.producer"

// EventProducer reports the event kinds a source or tracker produces in envName for def and
// optional surface extra config. It must not perform I/O.
type EventProducer func(def Definition, envName string, surfaceExtra map[string]any) []string

// RegisterEventProducer registers an EventProducer into the event.producer slot on r.
func RegisterEventProducer(r *Registry, name string, fn EventProducer) {
	ProvideSlot(r, EventProducerSlot, name, fn)
}

// ProducedEvents returns the set of event kinds declared by all registered EventProducers for
// envName under def and surfaceExtra.
func ProducedEvents(r *Registry, def Definition, envName string, surfaceExtra map[string]any) map[string]bool {
	out := map[string]bool{}
	if r == nil {
		return out
	}
	for _, name := range ListSlot(r, EventProducerSlot) {
		fn, ok := LookupSlot[EventProducer](r, EventProducerSlot, name)
		if !ok || fn == nil {
			continue
		}
		for _, k := range fn(def, envName, surfaceExtra) {
			if k != "" {
				out[k] = true
			}
		}
	}
	return out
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
	EffectHandlerFactory func(name string, cfg map[string]any) (EffectHandler, error)
	JournalFactory       func(name string, cfg JournalConfig) (DeliveryJournal, error)
	ObserverFactory      func(name string, cfg map[string]any) (Observer, error)
	RunStatsFactory      func(name string, cfg RunStatsConfig) (RunStatsProvider, error)
)
