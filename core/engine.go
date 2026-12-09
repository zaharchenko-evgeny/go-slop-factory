package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// RunControl applies run.start and run.cancel effects for the surface that owns the agent runs.
type RunControl interface {
	StartRun(ctx context.Context, eff Effect, facts Facts) error
	CancelRun(ctx context.Context, eff Effect, facts Facts) error
}

// TickResult captures everything that happened in one Engine.Tick call (also powers --dry-run).
type TickResult struct {
	Event   Event       `json:"event"`
	Facts   Facts       `json:"facts"`
	Traces  []RuleTrace `json:"traces"`
	Effects []Effect    `json:"effects"`
	Applied int         `json:"applied"`
	DryRun  bool        `json:"dry_run"`
}

// tickApplied is what applying the effects of one tick produced beyond the count in TickResult.
type tickApplied struct {
	effects    []Effect // every effect applied or found in the ledger, in order
	starts     []Effect // run.start effects collected for the surface
	stageMoved bool     // a stage.set moved the task out of the stage the tick was decided in
	newStage   string   // the stage of the last moving stage.set
}

// ProcessOpts configures one Engine.Tick or Engine.ProcessEvent call.
type ProcessOpts struct {
	DryRun            bool
	StopOnStageChange bool // drain pure follow-up rules, then stop before firing derived stage.changed
	// Runs applies run.start and run.cancel. Without it ProcessEvent only collects run.start into
	// ProcessResult.Starts, and run.cancel fails.
	Runs RunControl
	// Ledger stores the decision of each tick and skips effects already applied for the root event
	// key. Only durable deliveries set it: synthetic keys (probes, reconcile ticks) repeat across
	// drives and would skip real work.
	Ledger EffectLedger
}

// ProcessResult summarizes one ProcessEvent drain across the initial tick and derived domain events.
type ProcessResult struct {
	Tick         *TickResult `json:"tick"`
	Starts       []Effect    `json:"starts,omitempty"`
	StageChanged bool        `json:"stage_changed,omitempty"`
	NewStage     string      `json:"new_stage,omitempty"`
}

const maxSubEffectDepth = 4

// EffectDispatcher allows composite effect handlers to invoke registered sub-effects inside the
// active Engine tick context with halt, precondition, observer, and ledger enforcement.
type EffectDispatcher interface {
	DispatchEffect(ctx context.Context, eff Effect) error
	HasHandler(kind string) bool
	FactoryOwner() string
	Now() time.Time
}

type dispatcherContextKey struct{}

// WithEffectDispatcher returns a child context carrying d.
func WithEffectDispatcher(ctx context.Context, d EffectDispatcher) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, dispatcherContextKey{}, d)
}

// EffectDispatcherFrom returns the EffectDispatcher attached to ctx, or nil.
func EffectDispatcherFrom(ctx context.Context) EffectDispatcher {
	if ctx == nil {
		return nil
	}
	d, _ := ctx.Value(dispatcherContextKey{}).(EffectDispatcher)
	return d
}

type engineDispatcher struct {
	eng     *Engine
	envName string
	facts   Facts
	opts    ProcessOpts
	root    string
	depth   int
}

// DispatchEffect applies eff through the engine. run.start and run.cancel are refused: the tick
// applies them after its stage-move gate, and a composite handler must not bypass it.
func (d *engineDispatcher) DispatchEffect(ctx context.Context, eff Effect) error {
	if eff.Kind == EffectRunStart || eff.Kind == EffectRunCancel {
		return fmt.Errorf("cannot dispatch %s from an effect handler: run effects belong to the tick", eff.Kind)
	}
	if d.depth >= maxSubEffectDepth {
		return fmt.Errorf("sub-effect recursion depth %d exceeded dispatching %s", maxSubEffectDepth, eff.Kind)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_, _, err := d.eng.applyEffects(ctx, d.envName, d.facts, []Effect{eff}, d.opts, d.root, false)
	return err
}

func (d *engineDispatcher) HasHandler(kind string) bool {
	return len(d.eng.Handlers(kind)) > 0
}

func (d *engineDispatcher) FactoryOwner() string {
	return d.eng.factoryOwner()
}

func (d *engineDispatcher) Now() time.Time {
	return d.eng.Now()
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
		readHalt:       opts.CheckHalt,
		extensions:     map[string]any{},
		now:            opts.Now,
	}
	fail := func(err error) (*Engine, error) {
		_ = e.Close() // the adapters built so far may hold processes or connections
		return nil, err
	}
	maps.Copy(e.trackers, opts.Trackers)
	if cw != nil {
		for name, tc := range cw.Definition.Factory.Trackers {
			if _, provided := e.trackers[name]; provided {
				continue
			}
			if reg == nil {
				return fail(fmt.Errorf("init tracker %q: registry is nil", name))
			}
			tr, err := reg.NewTracker(name, tc)
			if err != nil {
				return fail(fmt.Errorf("init tracker %q: %w", name, err))
			}
			e.trackers[name] = tr
		}
		bind := func(name string, cfg map[string]any) error {
			if reg == nil || !reg.HasEffectHandler(name) {
				return nil
			}
			h, err := reg.NewEffectHandler(name, cfg)
			if err != nil {
				return fmt.Errorf("init effect handler %q: %w", name, err)
			}
			e.registerHandler(h)
			return nil
		}
		for _, l := range cw.Definition.Factory.Logs {
			if err := bind(l.Name, l.Config); err != nil {
				return fail(err)
			}
		}
		for effName, ec := range cw.Definition.Factory.Effects {
			adapter := ec.Adapter
			if adapter == "" {
				adapter = effName
			}
			if reg == nil || !reg.HasEffectHandler(adapter) {
				return fail(fmt.Errorf("effect plugin %q: unknown adapter %q", effName, adapter))
			}
			h, err := reg.NewEffectHandler(adapter, ec.Config)
			if err != nil {
				return fail(fmt.Errorf("init effect plugin %q (%s): %w", effName, adapter, err))
			}
			e.registerHandler(h)
		}
	}
	if reg != nil {
		for _, d := range reg.sortedDomains() {
			if d.Extension == nil {
				continue
			}
			ext, err := d.Extension(cw, reg)
			if err != nil {
				return fail(fmt.Errorf("init extension %q: %w", d.Name, err))
			}
			e.registerExtension(d.Name, ext)
		}
	}
	for _, h := range opts.Handlers {
		e.registerHandler(h)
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
	return e, nil
}

// Workflow returns the compiled workflow backing e.
func (e *Engine) Workflow() *CompiledWorkflow {
	if e == nil {
		return nil
	}
	return e.workflow
}

// Tracker returns the registered tracker adapter for name.
func (e *Engine) Tracker(name string) (Tracker, bool) {
	if e == nil {
		return nil, false
	}
	tr, ok := e.trackers[name]
	return tr, ok
}

// TrackerNames returns the sorted names of all trackers bound to e.
func (e *Engine) TrackerNames() []string {
	if e == nil {
		return nil
	}
	return keysOf(e.trackers)
}

// Handlers returns a copy of the effect handlers registered for kind.
func (e *Engine) Handlers(kind string) []EffectHandler {
	if e == nil {
		return nil
	}
	return slices.Clone(e.handlers[kind])
}

// Now returns the engine clock reading, falling back to time.Now.
func (e *Engine) Now() time.Time {
	if e == nil || e.now == nil {
		return time.Now()
	}
	return e.now()
}

// registerExtension attaches a typed domain runtime Extension to e.
func (e *Engine) registerExtension(name string, ext Extension) {
	if ext.Value != nil {
		if e.extensions == nil {
			e.extensions = map[string]any{}
		}
		e.extensions[name] = ext.Value
	}
	if ext.Facts != nil {
		e.factProviders = append(e.factProviders, ext.Facts)
	}
	if ext.Effects != nil {
		e.registerHandler(ext.Effects)
	}
	if ext.Target != nil {
		e.registerTargetHandler(ext.Target)
	}
}

// EngineExtension retrieves a typed domain runtime attached to e under name.
func EngineExtension[T any](e *Engine, name string) (T, bool) {
	var zero T
	if e == nil || e.extensions == nil {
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
	if e == nil || e.observerSink == nil {
		return NopObserver{}
	}
	return e.observerSink
}

func (e *Engine) factoryName() string {
	if e == nil || e.workflow == nil {
		return ""
	}
	return e.workflow.Definition.Factory.Name
}

func (e *Engine) factoryOwner() string {
	if e == nil || e.workflow == nil {
		return ""
	}
	return e.workflow.Definition.Factory.Owner
}

// registerHandler binds an EffectHandler for all of its declared Kinds; handlers of one kind accumulate.
func (e *Engine) registerHandler(h EffectHandler) {
	if h == nil {
		return
	}
	if e.handlers == nil {
		e.handlers = map[string][]EffectHandler{}
	}
	for _, kind := range h.Kinds() {
		e.handlers[kind] = append(e.handlers[kind], h)
	}
}

// registerTargetHandler binds a TargetEffectHandler for its TargetKind (e.g. "pr").
func (e *Engine) registerTargetHandler(h TargetEffectHandler) {
	if h == nil || h.TargetKind() == "" {
		return
	}
	if e.targetHandlers == nil {
		e.targetHandlers = map[string][]TargetEffectHandler{}
	}
	e.targetHandlers[h.TargetKind()] = append(e.targetHandlers[h.TargetKind()], h)
}

// ReadFacts gathers fresh TaskFacts, EnvFacts, and all plugin FactProvider namespaces for one (environment, task).
func (e *Engine) ReadFacts(ctx context.Context, envName string, ref TaskRef, runFacts *RunFacts) (Facts, error) {
	facts := Facts{
		Run:        runFacts,
		Namespaces: map[string]any{},
		Extras:     map[string]any{},
	}
	var envSpec EnvironmentSpec
	var hasEnv bool
	if e.workflow != nil {
		envSpec, hasEnv = e.workflow.Definition.Factory.Environments[envName]
	}
	if hasEnv {
		facts.Env.Name = envName
		if wr, ok := envSpec.WriteRepo(); ok {
			facts.Env.WriteRepo = wr.Name
		}
		if ref.Tracker == "" {
			ref.Tracker = envSpec.Tracker
		}
	}

	if ref.ID != "" {
		tr, ok := e.trackers[ref.Tracker]
		if !ok {
			return Facts{}, fmt.Errorf("tracker %q not configured", ref.Tracker)
		}
		tf, err := tr.ReadTask(ctx, ref)
		if err != nil {
			return Facts{}, fmt.Errorf("read task %s: %w", ref, err)
		}
		facts.Task = tf
	}

	if hasEnv {
		for _, fp := range e.factProviders {
			val, err := fp.Read(ctx, envName, envSpec, ref, facts)
			if err != nil {
				return Facts{}, fmt.Errorf("read facts %s: %w", fp.Namespace(), err)
			}
			if val != nil {
				facts.SetNamespace(fp.Namespace(), val)
			}
		}
	}

	if e.runStats != nil && facts.Task.ID != "" && e.workflow != nil {
		taskRef := TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
		if taskRef.Tracker == "" {
			taskRef.Tracker = ref.Tracker
		}
		usage, err := e.runStats.TaskUsage(ctx, envName, taskRef, e.workflow.Definition.Workflow.Settings.Limits.FixNodes)
		if err != nil {
			return Facts{}, fmt.Errorf("read run stats for %s: %w", taskRef, err)
		}
		var merged RunFacts
		if facts.Run != nil {
			merged = *facts.Run
		}
		merged.AgentRuns = usage.AgentRuns
		merged.FixRounds = usage.FixRounds
		merged.CostUSD = usage.CostUSD
		facts.Run = &merged
	}

	return facts, nil
}

// Tick executes one read -> decide -> apply cycle. With opts.DryRun no effects are applied.
func (e *Engine) Tick(ctx context.Context, ev Event, runFacts *RunFacts, opts ProcessOpts) (*TickResult, error) {
	res, _, err := e.tick(ctx, ev, runFacts, opts, ev.Key, false)
	return res, err
}

// tick is Tick with the ledger scoped by root, the key of the event that started the chain.
// With a ledger, the first decision of the tick is stored and a replay resumes it, so an effect
// that turned its own rule's guard false cannot drop the effects after it. A stored effect whose
// precondition no longer holds makes the decision stale: the tick is decided again, once.
func (e *Engine) tick(ctx context.Context, ev Event, runFacts *RunFacts, opts ProcessOpts, root string, deferStarts bool) (*TickResult, tickApplied, error) {
	started := e.Now()
	if ev.At.IsZero() {
		ev.At = started
	}
	obs := TickObservation{
		Factory:     e.factoryName(),
		Environment: ev.Environment,
		Task:        ev.Task,
		EventKind:   ev.Kind,
		EventKey:    ev.Key,
		DryRun:      opts.DryRun,
		At:          started,
	}
	tickCtx, endTick := e.observer().StartTick(ctx, obs)
	if tickCtx == nil {
		tickCtx = ctx
	}
	finish := func(res *TickResult, applied tickApplied, err error) (*TickResult, tickApplied, error) {
		if res != nil {
			obs.Stage = res.Facts.Task.Stage
			if res.Facts.Task.ID != "" {
				obs.Task = TaskRef{Tracker: res.Facts.Task.Tracker, ID: res.Facts.Task.ID}
			}
			obs.MatchedRules = 0
			for _, tr := range res.Traces {
				if tr.Matched {
					obs.MatchedRules++
				}
			}
			obs.Effects = len(res.Effects)
			obs.Applied = res.Applied
			obs.Result = res
		}
		obs.Duration = e.Now().Sub(started)
		if err != nil {
			obs.Err = err.Error()
		}
		endTick(obs)
		return res, applied, err
	}

	facts, err := e.ReadFacts(tickCtx, ev.Environment, ev.Task, runFacts)
	if err != nil {
		return finish(nil, tickApplied{}, err)
	}
	res := &TickResult{Event: ev, Facts: facts, DryRun: opts.DryRun}
	durable := opts.Ledger != nil && !opts.DryRun
	resumed := false
	if durable {
		if res.Effects, resumed, err = opts.Ledger.Decision(tickCtx, root, tickKey(ev)); err != nil {
			return finish(nil, tickApplied{}, fmt.Errorf("read decision %s: %w", ev.Key, err))
		}
	}
	if !resumed {
		e.decide(res)
		if opts.DryRun || len(res.Effects) == 0 {
			return finish(res, tickApplied{}, nil)
		}
		if durable {
			if err := storeDecision(tickCtx, opts.Ledger, root, res); err != nil {
				return finish(res, tickApplied{}, err)
			}
		}
	}

	var out tickApplied
	res.Applied, out, err = e.applyEffects(tickCtx, ev.Environment, res.Facts, res.Effects, opts, root, deferStarts)
	var pe *PreconditionError
	if !resumed || !errors.As(err, &pe) {
		return finish(res, out, err)
	}
	res.Applied = 0
	if res.Facts, err = e.ReadFacts(tickCtx, ev.Environment, ev.Task, runFacts); err != nil {
		return finish(res, tickApplied{}, err)
	}
	e.decide(res)
	if err := storeDecision(tickCtx, opts.Ledger, root, res); err != nil || len(res.Effects) == 0 {
		return finish(res, tickApplied{}, err)
	}
	res.Applied, out, err = e.applyEffects(tickCtx, ev.Environment, res.Facts, res.Effects, opts, root, deferStarts)
	return finish(res, out, err)
}

// decide sets the effects and traces of res from its event and facts.
func (e *Engine) decide(res *TickResult) {
	ev := res.Event
	if ev.Kind == EventScheduleTick && ev.Task.ID != "" {
		res.Effects, res.Traces = ReconcileDecide(e.workflow, res.Facts, ev.Environment, ev.At)
	} else {
		res.Effects, res.Traces = Decide(e.workflow, res.Facts, ev)
	}
}

// tickKey names a tick within its delivery. It carries the environment because a taskless delivery
// runs in every environment under one key.
func tickKey(ev Event) string { return ev.Environment + "|" + ev.Key }

// decidedStageArg is the stage.set argument that carries the stage the task was in when the
// decision was stored. A replay reads fresh facts, so it cannot tell a move from a no-op without it.
const decidedStageArg = "decided_stage"

// stageMove reports the stage a stage.set moves the task to. It is false for a no-op, which sets the
// stage the task was decided in: the stored one on a replay, otherwise the stage in facts.
func stageMove(eff Effect, facts Facts) (to string, moved bool) {
	if eff.Kind != EffectStageSet {
		return "", false
	}
	to, _ = eff.Args["value"].(string)
	from := facts.Task.Stage
	if decided, ok := eff.Args[decidedStageArg].(string); ok {
		from = decided
	}
	return to, to != "" && to != from
}

// storeDecision stores the effects of res. A tick with a moving stage.set omits run.start effects
// from the stored decision so replay never starts a run in a stage the task already exited.
// Otherwise a task's run.start gets the stage it was decided in as a precondition. Each stage.set
// stores the stage it was decided in.
func storeDecision(ctx context.Context, l EffectLedger, root string, res *TickResult) error {
	hasMovingStageSet := false
	for _, eff := range res.Effects {
		if _, moved := stageMove(eff, res.Facts); moved {
			hasMovingStageSet = true
			break
		}
	}
	stored := make([]Effect, 0, len(res.Effects))
	for _, eff := range res.Effects {
		if eff.Kind == EffectStageSet {
			args := maps.Clone(eff.Args)
			if args == nil {
				args = map[string]any{}
			}
			args[decidedStageArg] = res.Facts.Task.Stage
			eff.Args = args
		}
		if eff.Kind == EffectRunStart {
			if hasMovingStageSet {
				continue
			}
			if res.Facts.Task.ID != "" && eff.Expect["stage"] == nil {
				expect := map[string]any{"stage": res.Facts.Task.Stage}
				for k, v := range eff.Expect {
					expect[k] = v
				}
				eff.Expect = expect
			}
		}
		stored = append(stored, eff)
	}
	if err := l.StoreDecision(ctx, root, tickKey(res.Event), stored); err != nil {
		return fmt.Errorf("store decision %s: %w", res.Event.Key, err)
	}
	return nil
}

// ApplyEffects validates Expect preconditions and applies effects in order (commit-last effects last).
func (e *Engine) ApplyEffects(ctx context.Context, envName string, facts Facts, effects []Effect, runs RunControl) (int, error) {
	applied, _, err := e.applyEffects(ctx, envName, facts, effects, ProcessOpts{Runs: runs}, "", false)
	return applied, err
}

// applyEffects runs in two passes: Pass 1 applies every non-run.start effect (and reads/updates the
// ledger); Pass 2 applies run.start effects only if Pass 1 did not move the task's stage, ensuring
// a failing or stage-moving tick never launches a run.
func (e *Engine) applyEffects(ctx context.Context, envName string, facts Facts, effects []Effect, opts ProcessOpts, root string, deferStarts bool) (applied int, out tickApplied, err error) {
	taskRef := TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
	depth := 0 // an engine dispatcher on ctx belongs to the effect being applied, so this is one level deeper
	if d, ok := EffectDispatcherFrom(ctx).(*engineDispatcher); ok {
		depth = d.depth + 1
	}
	ctx = WithEffectDispatcher(ctx, &engineDispatcher{eng: e, envName: envName, facts: facts, opts: opts, root: root, depth: depth})

	applySingle := func(eff Effect, collectStart bool) (fromLedger bool, ferr error) {
		effStart := e.Now()
		effObs := EffectObservation{
			Factory:     e.factoryName(),
			Environment: envName,
			Task:        taskRef,
			Key:         eff.Key,
			Kind:        eff.Kind,
			TargetKind:  eff.Target.Kind,
			At:          effStart,
		}
		ledgered := opts.Ledger != nil && eff.Kind != EffectRunStart
		if ledgered {
			done, lerr := opts.Ledger.EffectApplied(ctx, root, eff.Key)
			if lerr != nil {
				return false, fmt.Errorf("read effect ledger %s: %w", eff.Key, lerr)
			}
			if done {
				return true, nil
			}
		}
		if e.workflow == nil || !e.workflow.EffectSpecs[eff.Kind].AllowWhenHalted {
			if haltErr := CheckHalt(ctx, e.readHalt, eff.Key); haltErr != nil {
				effObs.Status = "halted"
				effObs.Duration = e.Now().Sub(effStart)
				effObs.Err = haltErr.Error()
				e.observer().ObserveEffect(ctx, effObs)
				return false, haltErr
			}
		}
		if perr := checkPreconditions(e.workflow, eff, facts); perr != nil {
			effObs.Status = "precondition_failed"
			effObs.Duration = e.Now().Sub(effStart)
			effObs.Err = perr.Error()
			e.observer().ObserveEffect(ctx, effObs)
			return false, perr
		}
		var aerr error
		if eff.Kind == EffectRunStart && collectStart && opts.Runs == nil {
			// ProcessEvent collects run.start into ProcessResult.Starts when no RunControl is configured.
			aerr = nil
		} else {
			aerr = e.applyOne(ctx, envName, facts, eff, opts.Runs)
		}
		if aerr != nil {
			var preErr *PreconditionError
			if errors.As(aerr, &preErr) {
				effObs.Status = "precondition_failed"
			} else {
				effObs.Status = "error"
			}
			effObs.Duration = e.Now().Sub(effStart)
			effObs.Err = aerr.Error()
			e.observer().ObserveEffect(ctx, effObs)
			return false, fmt.Errorf("apply effect %s (%s): %w", eff.Kind, eff.Key, aerr)
		}
		effEnd := e.Now()
		effObs.Status = "applied"
		effObs.Duration = effEnd.Sub(effStart)
		e.observer().ObserveEffect(ctx, effObs)
		if eff.Kind == EffectStageSet {
			if toStage, moved := stageMove(eff, facts); moved {
				var stageAge time.Duration
				if !facts.Task.StageSince.IsZero() && effEnd.After(facts.Task.StageSince) {
					stageAge = effEnd.Sub(facts.Task.StageSince)
				}
				e.observer().ObserveStageTransition(ctx, StageTransitionObservation{
					Factory:     e.factoryName(),
					Environment: envName,
					Task:        taskRef,
					FromStage:   facts.Task.Stage,
					ToStage:     toStage,
					StageAge:    stageAge,
					At:          effEnd,
				})
			}
		}
		if ledgered {
			if merr := opts.Ledger.MarkEffectApplied(ctx, root, eff.Key); merr != nil {
				return false, fmt.Errorf("mark effect applied %s: %w", eff.Key, merr)
			}
		}
		return false, nil
	}

	// Pass 1: apply all non-run.start effects.
	for _, eff := range effects {
		if eff.Kind == EffectRunStart {
			continue
		}
		if _, aerr := applySingle(eff, deferStarts); aerr != nil {
			return applied, out, aerr
		}
		out.effects = append(out.effects, eff)
		applied++
		if toStage, moved := stageMove(eff, facts); moved {
			out.stageMoved = true
			out.newStage = toStage
		}
	}

	// Pass 2: apply run.start effects only if Pass 1 did not move the task's stage.
	if !out.stageMoved {
		for _, eff := range effects {
			if eff.Kind != EffectRunStart {
				continue
			}
			if _, aerr := applySingle(eff, deferStarts); aerr != nil {
				return applied, out, aerr
			}
			out.effects = append(out.effects, eff)
			out.starts = append(out.starts, eff)
			applied++
		}
	}
	return applied, out, nil
}

func (e *Engine) applyOne(ctx context.Context, envName string, facts Facts, eff Effect, runs RunControl) error {
	switch eff.Kind {
	case EffectRunStart:
		if runs == nil {
			return errors.New("no run control configured for run.start")
		}
		return runs.StartRun(ctx, eff, facts)
	case EffectRunCancel:
		if runs == nil {
			return errors.New("no run control configured for run.cancel")
		}
		return runs.CancelRun(ctx, eff, facts)
	}
	// Kind-specific EffectHandlers take precedence.
	if hs := e.handlers[eff.Kind]; len(hs) > 0 {
		for _, h := range hs {
			if err := h.Apply(ctx, eff); err != nil {
				return fmt.Errorf("handler %s: %w", h.Name(), err)
			}
		}
		return nil
	}
	// Optional effects (e.g. log.put, notify) are no-ops when no handler is configured.
	if e.workflow != nil && e.workflow.EffectSpecs[eff.Kind].Optional {
		return nil
	}
	// Target-kind handlers (e.g. "pr" -> VCS runtime).
	if ths := e.targetHandlers[eff.Target.Kind]; len(ths) > 0 {
		if eff.Target.Env == "" {
			eff.Target.Env = envName
		}
		for _, h := range ths {
			if err := h.Apply(ctx, eff); err != nil {
				return fmt.Errorf("target handler %s: %w", h.Name(), err)
			}
		}
		return nil
	}
	// Default task effects route to the task's Tracker.
	if eff.Target.Kind == "" || eff.Target.Kind == "task" {
		tr, ok := e.trackers[eff.Target.Tracker]
		if !ok {
			return fmt.Errorf("no tracker %q for effect %s", eff.Target.Tracker, eff.Kind)
		}
		return tr.Apply(ctx, eff)
	}
	return fmt.Errorf("unhandled effect kind %q (target %q)", eff.Kind, eff.Target.Kind)
}

func checkPreconditions(cw *CompiledWorkflow, eff Effect, facts Facts) error {
	var aliases map[string]string
	if cw != nil {
		aliases = cw.PreconditionAliases
	}
	for field, want := range eff.Expect {
		path := field
		if mapped, ok := aliases[field]; ok {
			path = mapped
		} else if field == "stage" {
			path = "task.stage"
		}
		got, known := lookupFactPath(cw, path, facts, Event{})
		if !known {
			return &PreconditionError{EffectKey: eff.Key, Field: field, Want: want, Got: nil}
		}
		if fmt.Sprintf("%v", want) != fmt.Sprintf("%v", got) {
			return &PreconditionError{EffectKey: eff.Key, Field: field, Want: want, Got: got}
		}
	}
	return nil
}

const maxEventChain = 20

// ProcessEvent runs ev and drains follow-up domain events derived from applied effects.
// It merges all ticks into one TickResult and collects run.start effects for the settled stage.
// A tick's run.start effects run only after all non-run.start effects in that tick succeeded and did
// not move the task's stage.
func (e *Engine) ProcessEvent(ctx context.Context, ev Event, runFacts *RunFacts, opts ProcessOpts) (*ProcessResult, error) {
	root := ev.Key

	out := &ProcessResult{}
	mergeTick := func(r *TickResult) {
		if r == nil {
			return
		}
		if out.Tick == nil {
			cp := *r
			cp.Traces = append([]RuleTrace(nil), r.Traces...)
			cp.Effects = append([]Effect(nil), r.Effects...)
			out.Tick = &cp
			return
		}
		out.Tick.Facts = r.Facts
		out.Tick.Traces = append(out.Tick.Traces, r.Traces...)
		out.Tick.Effects = append(out.Tick.Effects, r.Effects...)
		out.Tick.Applied += r.Applied
	}

	res, first, err := e.tick(ctx, ev, runFacts, opts, root, true)
	mergeTick(res)
	if err != nil {
		return out, err
	}
	if opts.DryRun {
		return out, nil
	}

	task := res.Event.Task
	if res.Facts.Task.ID != "" {
		task = TaskRef{Tracker: res.Facts.Task.Tracker, ID: res.Facts.Task.ID}
	}

	var queue []Event
	seenSig := map[string]bool{}

	recordApplied := func(envName string, r *TickResult, a tickApplied) {
		if r.Applied == 0 {
			return
		}
		applied := a.effects
		stageMoved := a.stageMoved
		if stageMoved {
			out.StageChanged = true
			out.NewStage = a.newStage
			out.Starts = nil
		} else if len(a.starts) > 0 {
			out.Starts = append(out.Starts, a.starts...)
		}
		sig := effectSignature(applied)
		if seenSig[sig] {
			return
		}
		seenSig[sig] = true
		for _, dev := range DerivedEvents(e.workflow, envName, task, applied, e.Now()) {
			if opts.StopOnStageChange && stageMoved && dev.Kind == EventStageChanged {
				continue
			}
			queue = append(queue, dev)
		}
	}

	recordApplied(ev.Environment, res, first)

	steps := 1
	for len(queue) > 0 {
		if steps >= maxEventChain {
			return out, fmt.Errorf("event chain for %s exceeded %d steps", task, maxEventChain)
		}
		next := queue[0]
		queue = queue[1:]
		r, a, err := e.tick(ctx, next, nil, opts, root, true)
		if r != nil && (len(r.Effects) > 0 || err != nil) {
			mergeTick(r)
		}
		if err != nil {
			return out, err
		}
		if r.Applied == 0 {
			continue
		}
		steps++
		if r.Facts.Task.ID != "" {
			task = TaskRef{Tracker: r.Facts.Task.Tracker, ID: r.Facts.Task.ID}
		}
		recordApplied(next.Environment, r, a)
	}
	return out, nil
}

func effectSignature(effs []Effect) string {
	keys := make([]string, len(effs))
	for i, ef := range effs {
		keys[i] = ef.Key
	}
	sort.Strings(keys)
	return strings.Join(keys, "\n")
}

// OutcomeDelivery is the run.finished delivery of an outcome reported for a node from outside a
// run the surface launched. Each call has its own key, so two reports are two events.
func OutcomeDelivery(envName string, ref TaskRef, rep OutcomeReport, at time.Time) Delivery {
	data := map[string]any{"node": rep.Node, "outcome": rep.Outcome}
	if rep.LaunchStage != "" {
		data["launch_stage"] = rep.LaunchStage
	}
	return Delivery{
		Event: Event{
			Key:         EffectKey("outcome", envName, ref.Tracker, ref.ID, rep.Node, rep.Outcome, strconv.FormatInt(at.UnixNano(), 36)),
			Kind:        EventRunFinished,
			Environment: envName,
			Task:        ref,
			Data:        data,
			At:          at,
		},
		Run: rep.ToRunFacts(),
	}
}
