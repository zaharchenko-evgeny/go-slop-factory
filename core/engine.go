package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"time"
)

// RunControl applies run.start and run.cancel effects for the surface that owns the agent runs.
type RunControl interface {
	StartRun(ctx context.Context, eff Effect, facts Facts) error
	CancelRun(ctx context.Context, eff Effect, facts Facts) error
}

// ProcessOpts configures one Engine.Tick or Engine.ProcessEvent call.
type ProcessOpts struct {
	DryRun            bool
	StopOnStageChange bool // drain pure follow-up rules, then stop before firing derived stage.changed
	// LeaveFollowUps applies the effects of the event itself and leaves the rules that react to them to
	// the surface, as far as its next probe of the task matches them too. A caller without a journal
	// sets it: when it dies between two effects of such a rule, nobody could finish them.
	LeaveFollowUps bool
	// Runs applies run.start and run.cancel. Without it ProcessEvent only collects run.start into
	// ProcessResult.Starts, and run.cancel fails.
	Runs RunControl
	// Ledger stores the decision of each tick and skips effects already applied for the root event
	// key. Only Deliveries sets it, which also gives a probe a key of its own: the keys of probes
	// repeat across drives and would skip real work.
	Ledger EffectLedger
}

// Engine executes the core read -> decide -> apply loop using registered plugins.
// An Engine is immutable after NewEngine constructs it: concurrent ProcessEvent, Tick, ReadFacts,
// and ResolveEnvironment calls are safe, and per-call dependencies go in ProcessOpts.
type Engine struct {
	workflow       *CompiledWorkflow
	trackers       map[string]Tracker
	handlers       map[string][]EffectHandler       // keyed by effect kind; every handler of a kind runs
	targetHandlers map[string][]TargetEffectHandler // keyed by target kind (e.g. "pr")
	factProviders  []FactProvider
	observerSink   Observer
	runStats       RunStatsProvider
	stageEntries   StageEntryJournal // entries drive the run.start key on trackers without history
	readHalt       func(context.Context) (HaltState, error)
	extensions     map[string]any
	now            func() time.Time
}

type EngineOptions struct {
	Observer       Observer
	RunStats       RunStatsProvider
	CheckHalt      func(context.Context) (HaltState, error)
	Now            func() time.Time
	Trackers       map[string]Tracker
	Handlers       []EffectHandler
	TargetHandlers []TargetEffectHandler
	FactProviders  []FactProvider
	Extensions     map[string]Extension
	// StageEntries reads and records how many stage entries a task has and so which run.start key
	// every tick builds, a probe included: a probe that keyed a start differently from the durable tick
	// that ran the node would start that node twice, and an entry a probe never recorded would leave
	// the next start on the key of the entry before it.
	StageEntries StageEntryJournal
}

// NewEngine constructs an immutable Engine from cw, reg, and opts.
func NewEngine(cw *CompiledWorkflow, reg *Registry, opts EngineOptions) (*Engine, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	e := &Engine{
		workflow:       cw,
		trackers:       map[string]Tracker{},
		handlers:       map[string][]EffectHandler{},
		targetHandlers: map[string][]TargetEffectHandler{},
		observerSink:   opts.Observer,
		runStats:       opts.RunStats,
		stageEntries:   opts.StageEntries,
		readHalt:       opts.CheckHalt,
		extensions:     map[string]any{},
		now:            opts.Now,
	}
	maps.Copy(e.trackers, opts.Trackers)
	err := e.bindDefinition(cw, reg)
	if err == nil {
		err = e.bindDomainExtensions(cw, reg)
	}
	if err != nil {
		_ = e.Close() // the adapters built so far may hold processes or connections
		return nil, err
	}
	e.bindOptions(opts)
	return e, nil
}

// bindDefinition builds the trackers and effect plugins the definition declares.
func (e *Engine) bindDefinition(cw *CompiledWorkflow, reg *Registry) error {
	if cw == nil {
		return nil
	}
	fc := cw.Definition.Factory
	stages := slices.Sorted(maps.Keys(cw.Stages))
	for name, tc := range fc.Trackers {
		if _, provided := e.trackers[name]; provided {
			continue
		}
		if reg == nil {
			return fmt.Errorf("init tracker %q: registry is nil", name)
		}
		tr, err := reg.NewTracker(name, tc)
		if err != nil {
			return fmt.Errorf("init tracker %q: %w", name, err)
		}
		e.trackers[name] = tr
	}
	for _, tr := range e.trackers {
		if sa, ok := tr.(StageAwareTracker); ok {
			sa.SetStages(stages)
		}
	}
	for effName, ec := range fc.Effects {
		adapter := ec.Adapter
		if adapter == "" {
			adapter = effName
		}
		if reg == nil || !reg.HasEffectHandler(adapter) {
			return fmt.Errorf("effect plugin %q: unknown adapter %q", effName, adapter)
		}
		h, err := reg.NewEffectHandler(adapter, ec.Config)
		if err != nil {
			return fmt.Errorf("init effect plugin %q (%s): %w", effName, adapter, err)
		}
		e.registerHandler(h, ec.Kinds)
	}
	return nil
}

// bindDomainExtensions attaches the runtime of every registered domain that has one.
func (e *Engine) bindDomainExtensions(cw *CompiledWorkflow, reg *Registry) error {
	if reg == nil {
		return nil
	}
	for _, d := range reg.sortedDomains() {
		if d.Extension == nil {
			continue
		}
		ext, err := d.Extension(cw, reg)
		if err != nil {
			return fmt.Errorf("init extension %q: %w", d.Name, err)
		}
		e.registerExtension(d.Name, ext)
	}
	return nil
}

// bindOptions adds the handlers, fact providers and extensions the host passed in directly.
func (e *Engine) bindOptions(opts EngineOptions) {
	for _, h := range opts.Handlers {
		e.registerHandler(h, nil)
	}
	for _, th := range opts.TargetHandlers {
		e.registerTargetHandler(th)
	}
	for _, fp := range opts.FactProviders {
		if fp != nil {
			e.factProviders = append(e.factProviders, fp)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(opts.Extensions)) {
		e.registerExtension(name, opts.Extensions[name])
	}
}

// Workflow returns the compiled workflow backing e.
func (e *Engine) Workflow() *CompiledWorkflow { return e.workflow }

// Tracker returns the registered tracker adapter for name.
func (e *Engine) Tracker(name string) (Tracker, bool) {
	tr, ok := e.trackers[name]
	return tr, ok
}

// TrackerNames returns the sorted names of all trackers bound to e.
func (e *Engine) TrackerNames() []string { return keysOf(e.trackers) }

// Handlers returns a copy of the effect handlers registered for kind.
func (e *Engine) Handlers(kind string) []EffectHandler { return slices.Clone(e.handlers[kind]) }

// Now returns the engine clock reading.
func (e *Engine) Now() time.Time { return e.now() }

// registerExtension attaches a typed domain runtime Extension to e.
func (e *Engine) registerExtension(name string, ext Extension) {
	if ext.Value != nil {
		e.extensions[name] = ext.Value
	}
	if ext.Facts != nil {
		e.factProviders = append(e.factProviders, ext.Facts)
	}
	if ext.Effects != nil {
		e.registerHandler(ext.Effects, nil)
	}
	if ext.Target != nil {
		e.registerTargetHandler(ext.Target)
	}
}

// EngineExtension retrieves a typed domain runtime attached to e under name.
func EngineExtension[T any](e *Engine, name string) (T, bool) {
	var zero T
	if e == nil {
		return zero, false
	}
	raw, ok := e.extensions[name]
	if !ok {
		return zero, false
	}
	typed, ok := raw.(T)
	return typed, ok
}

// Close closes every tracker, handler, fact provider and extension value that implements io.Closer.
func (e *Engine) Close() error {
	if e == nil {
		return nil
	}
	var errs []error
	seen := map[any]bool{}
	closeOne := func(v any) {
		c, ok := v.(io.Closer)
		if !ok {
			return
		}
		if reflect.TypeOf(v).Comparable() {
			if seen[v] {
				return
			}
			seen[v] = true
		}
		errs = append(errs, c.Close())
	}
	for _, tr := range e.trackers {
		closeOne(tr)
	}
	for _, hs := range e.handlers {
		for _, h := range hs {
			closeOne(h)
		}
	}
	for _, hs := range e.targetHandlers {
		for _, h := range hs {
			closeOne(h)
		}
	}
	for _, fp := range e.factProviders {
		closeOne(fp)
	}
	for _, v := range e.extensions {
		closeOne(v)
	}
	return errors.Join(errs...)
}

func (e *Engine) observer() Observer {
	if e.observerSink == nil {
		return NopObserver{}
	}
	return e.observerSink
}

func (e *Engine) factoryName() string {
	if e.workflow == nil {
		return ""
	}
	return e.workflow.Definition.Factory.Name
}

func (e *Engine) factoryOwner() string {
	if e.workflow == nil {
		return ""
	}
	return e.workflow.Definition.Factory.Owner
}

// registerHandler binds an EffectHandler for the kinds an effects: entry declares, or for its own Kinds when it declares none; handlers of one kind accumulate.
func (e *Engine) registerHandler(h EffectHandler, kinds []string) {
	if h == nil {
		return
	}
	if len(kinds) == 0 {
		kinds = h.Kinds()
	}
	for _, kind := range kinds {
		e.handlers[kind] = append(e.handlers[kind], h)
	}
}

// registerTargetHandler binds a TargetEffectHandler for its TargetKind (e.g. "pr").
func (e *Engine) registerTargetHandler(h TargetEffectHandler) {
	if h == nil || h.TargetKind() == "" {
		return
	}
	e.targetHandlers[h.TargetKind()] = append(e.targetHandlers[h.TargetKind()], h)
}
