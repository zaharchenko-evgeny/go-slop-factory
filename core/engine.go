package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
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

// Engine executes the core read -> decide -> apply loop using registered plugins.
// After NewEngine and any Register call, an Engine only reads its fields: concurrent ProcessEvent,
// Tick, ReadFacts and ResolveEnvironment calls are safe, and per-call dependencies go in ProcessOpts.
type Engine struct {
	Workflow       *CompiledWorkflow
	Trackers       map[string]Tracker
	Handlers       map[string][]EffectHandler       // keyed by effect kind; every handler of a kind runs
	TargetHandlers map[string][]TargetEffectHandler // keyed by target kind (e.g. "pr")
	FactProviders  []FactProvider
	extensions     map[string]any
	Now            func() time.Time
}

// NewEngine constructs an Engine from a CompiledWorkflow and Registry.
func NewEngine(cw *CompiledWorkflow, reg *Registry) (*Engine, error) {
	e := &Engine{
		Workflow:       cw,
		Trackers:       map[string]Tracker{},
		Handlers:       map[string][]EffectHandler{},
		TargetHandlers: map[string][]TargetEffectHandler{},
		extensions:     map[string]any{},
		Now:            time.Now,
	}
	for name, tc := range cw.Definition.Factory.Trackers {
		tr, err := reg.NewTracker(name, tc)
		if err != nil {
			return nil, fmt.Errorf("init tracker %q: %w", name, err)
		}
		e.Trackers[name] = tr
	}
	bind := func(name string, cfg map[string]any) error {
		if !reg.HasEffectHandler(name) {
			return nil
		}
		h, err := reg.NewEffectHandler(name, cfg)
		if err != nil {
			return fmt.Errorf("init effect handler %q: %w", name, err)
		}
		e.RegisterHandler(h)
		return nil
	}
	for _, l := range cw.Definition.Factory.Logs {
		if err := bind(l.Name, l.Config); err != nil {
			return nil, err
		}
	}
	for effName, ec := range cw.Definition.Factory.Effects {
		adapter := ec.Adapter
		if adapter == "" {
			adapter = effName
		}
		if !reg.HasEffectHandler(adapter) {
			return nil, fmt.Errorf("effect plugin %q: unknown adapter %q", effName, adapter)
		}
		h, err := reg.NewEffectHandler(adapter, ec.Config)
		if err != nil {
			return nil, fmt.Errorf("init effect plugin %q (%s): %w", effName, adapter, err)
		}
		e.RegisterHandler(h)
	}
	for _, d := range reg.sortedDomains() {
		if d.Extension == nil {
			continue
		}
		ext, err := d.Extension(cw, reg)
		if err != nil {
			return nil, fmt.Errorf("init extension %q: %w", d.Name, err)
		}
		e.RegisterExtension(d.Name, ext)
	}
	return e, nil
}

// RegisterExtension attaches a typed domain runtime Extension to e.
func (e *Engine) RegisterExtension(name string, ext Extension) {
	if ext.Value != nil {
		if e.extensions == nil {
			e.extensions = map[string]any{}
		}
		e.extensions[name] = ext.Value
	}
	if ext.Facts != nil {
		e.FactProviders = append(e.FactProviders, ext.Facts)
	}
	if ext.Effects != nil {
		e.RegisterHandler(ext.Effects)
	}
	if ext.Target != nil {
		e.RegisterTargetHandler(ext.Target)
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
	for _, tr := range e.Trackers {
		closeOne(tr)
	}
	for _, hs := range e.Handlers {
		for _, h := range hs {
			closeOne(h)
		}
	}
	for _, hs := range e.TargetHandlers {
		for _, h := range hs {
			closeOne(h)
		}
	}
	for _, fp := range e.FactProviders {
		closeOne(fp)
	}
	for _, v := range e.extensions {
		closeOne(v)
	}
	return errors.Join(errs...)
}

// RegisterHandler binds an EffectHandler for all of its declared Kinds; handlers of one kind accumulate.
func (e *Engine) RegisterHandler(h EffectHandler) {
	if h == nil {
		return
	}
	if e.Handlers == nil {
		e.Handlers = map[string][]EffectHandler{}
	}
	for _, kind := range h.Kinds() {
		e.Handlers[kind] = append(e.Handlers[kind], h)
	}
}

// RegisterTargetHandler binds a TargetEffectHandler for its TargetKind (e.g. "pr").
func (e *Engine) RegisterTargetHandler(h TargetEffectHandler) {
	if h == nil || h.TargetKind() == "" {
		return
	}
	if e.TargetHandlers == nil {
		e.TargetHandlers = map[string][]TargetEffectHandler{}
	}
	e.TargetHandlers[h.TargetKind()] = append(e.TargetHandlers[h.TargetKind()], h)
}

// ReadFacts gathers fresh TaskFacts, EnvFacts, and all plugin FactProvider namespaces for one (environment, task).
func (e *Engine) ReadFacts(ctx context.Context, envName string, ref TaskRef, runFacts *RunFacts) (Facts, error) {
	facts := Facts{
		Run:        runFacts,
		Namespaces: map[string]any{},
		Extras:     map[string]any{},
	}
	envSpec, hasEnv := e.Workflow.Definition.Factory.Environments[envName]
	if hasEnv {
		facts.Env.Name = envName
		facts.Env.CIMode = envSpec.CI.Mode
		if facts.Env.CIMode == "" {
			if len(envSpec.CI.Checks) > 0 {
				facts.Env.CIMode = "checks"
			} else if envSpec.CI.Workflow != "" {
				facts.Env.CIMode = "workflow"
			} else {
				facts.Env.CIMode = "none"
			}
		}
		if wr, ok := envSpec.WriteRepo(); ok {
			facts.Env.WriteRepo = wr.Name
		}
		if ref.Tracker == "" {
			ref.Tracker = envSpec.Tracker
		}
	}

	if ref.ID != "" {
		tr, ok := e.Trackers[ref.Tracker]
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
		for _, fp := range e.FactProviders {
			val, err := fp.Read(ctx, envName, envSpec, ref, facts)
			if err != nil {
				return Facts{}, fmt.Errorf("read facts %s: %w", fp.Namespace(), err)
			}
			if val != nil {
				facts.SetNamespace(fp.Namespace(), val)
			}
		}
	}

	return facts, nil
}

// Tick executes one read -> decide -> apply cycle. With opts.DryRun no effects are applied.
func (e *Engine) Tick(ctx context.Context, ev Event, runFacts *RunFacts, opts ProcessOpts) (*TickResult, error) {
	return e.tick(ctx, ev, runFacts, opts, ev.Key)
}

// tick is Tick with the ledger scoped by root, the key of the event that started the chain.
// With a ledger, the first decision of the tick is stored and a replay resumes it, so an effect
// that turned its own rule's guard false cannot drop the effects after it. A stored effect whose
// precondition no longer holds makes the decision stale: the tick is decided again, once.
func (e *Engine) tick(ctx context.Context, ev Event, runFacts *RunFacts, opts ProcessOpts, root string) (*TickResult, error) {
	if ev.At.IsZero() {
		ev.At = e.Now()
	}
	facts, err := e.ReadFacts(ctx, ev.Environment, ev.Task, runFacts)
	if err != nil {
		return nil, err
	}
	res := &TickResult{Event: ev, Facts: facts, DryRun: opts.DryRun}
	durable := opts.Ledger != nil && !opts.DryRun
	resumed := false
	if durable {
		if res.Effects, resumed, err = opts.Ledger.Decision(ctx, root, tickKey(ev)); err != nil {
			return nil, fmt.Errorf("read decision %s: %w", ev.Key, err)
		}
	}
	if !resumed {
		e.decide(res)
		if opts.DryRun || len(res.Effects) == 0 {
			return res, nil
		}
		if durable {
			if err := storeDecision(ctx, opts.Ledger, root, res); err != nil {
				return res, err
			}
		}
	}

	res.Applied, err = e.applyEffects(ctx, ev.Environment, res.Facts, res.Effects, opts, root)
	var pe *PreconditionError
	if !resumed || !errors.As(err, &pe) {
		return res, err
	}
	res.Applied = 0
	if res.Facts, err = e.ReadFacts(ctx, ev.Environment, ev.Task, runFacts); err != nil {
		return res, err
	}
	e.decide(res)
	if err := storeDecision(ctx, opts.Ledger, root, res); err != nil || len(res.Effects) == 0 {
		return res, err
	}
	res.Applied, err = e.applyEffects(ctx, ev.Environment, res.Facts, res.Effects, opts, root)
	return res, err
}

// decide sets the effects and traces of res from its event and facts.
func (e *Engine) decide(res *TickResult) {
	ev := res.Event
	if ev.Kind == EventScheduleTick && ev.Task.ID != "" {
		res.Effects, res.Traces = ReconcileDecide(e.Workflow, res.Facts, ev.Environment, ev.At)
	} else {
		res.Effects, res.Traces = Decide(e.Workflow, res.Facts, ev)
	}
}

// tickKey names a tick within its delivery. It carries the environment because a taskless delivery
// runs in every environment under one key.
func tickKey(ev Event) string { return ev.Environment + "|" + ev.Key }

// storeDecision stores the effects of res. A task's run.start gets the stage it was decided in as
// a precondition: it has none of its own, and a replay must not launch it once the task left that
// stage, also when an earlier stage.set of the same decision moved it.
func storeDecision(ctx context.Context, l EffectLedger, root string, res *TickResult) error {
	for i, eff := range res.Effects {
		if eff.Kind != EffectRunStart || res.Facts.Task.ID == "" || eff.Expect["stage"] != nil {
			continue
		}
		expect := map[string]any{"stage": res.Facts.Task.Stage}
		for k, v := range eff.Expect {
			expect[k] = v
		}
		res.Effects[i].Expect = expect
	}
	if err := l.StoreDecision(ctx, root, tickKey(res.Event), res.Effects); err != nil {
		return fmt.Errorf("store decision %s: %w", res.Event.Key, err)
	}
	return nil
}

// ApplyEffects validates Expect preconditions and applies effects in order (commit-last effects last).
func (e *Engine) ApplyEffects(ctx context.Context, envName string, facts Facts, effects []Effect, runs RunControl) (int, error) {
	return e.applyEffects(ctx, envName, facts, effects, ProcessOpts{Runs: runs}, "")
}

// applyEffects counts a ledger hit as applied, so follow-up events still derive from it on replay.
// The ledger is read before preconditions because an applied effect's Expect no longer holds.
// run.start bypasses the ledger: applying it only hands the start to the surface, which may not
// launch it before a crash, so a replay hands it over again. ClaimRun starts each run.start key
// once and keeps one active run per task and node.
func (e *Engine) applyEffects(ctx context.Context, envName string, facts Facts, effects []Effect, opts ProcessOpts, root string) (int, error) {
	applied := 0
	for _, eff := range effects {
		ledgered := opts.Ledger != nil && eff.Kind != EffectRunStart
		if ledgered {
			done, err := opts.Ledger.EffectApplied(ctx, root, eff.Key)
			if err != nil {
				return applied, fmt.Errorf("read effect ledger %s: %w", eff.Key, err)
			}
			if done {
				applied++
				continue
			}
		}
		if err := checkPreconditions(e.Workflow, eff, facts); err != nil {
			return applied, err
		}
		if err := e.applyOne(ctx, envName, facts, eff, opts.Runs); err != nil {
			return applied, fmt.Errorf("apply effect %s (%s): %w", eff.Kind, eff.Key, err)
		}
		if ledgered {
			if err := opts.Ledger.MarkEffectApplied(ctx, root, eff.Key); err != nil {
				return applied + 1, fmt.Errorf("mark effect applied %s: %w", eff.Key, err)
			}
		}
		applied++
	}
	return applied, nil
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
	if hs := e.Handlers[eff.Kind]; len(hs) > 0 {
		for _, h := range hs {
			if err := h.Apply(ctx, eff); err != nil {
				return fmt.Errorf("handler %s: %w", h.Name(), err)
			}
		}
		return nil
	}
	// Optional effects (e.g. log.put, notify) are no-ops when no handler is configured.
	if e.Workflow != nil && e.Workflow.EffectSpecs[eff.Kind].Optional {
		return nil
	}
	// Target-kind handlers (e.g. "pr" -> VCS runtime).
	if ths := e.TargetHandlers[eff.Target.Kind]; len(ths) > 0 {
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
		tr, ok := e.Trackers[eff.Target.Tracker]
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
func (e *Engine) ProcessEvent(ctx context.Context, ev Event, runFacts *RunFacts, opts ProcessOpts) (*ProcessResult, error) {
	var tickStarts []Effect
	opts.Runs = startCollector{inner: opts.Runs, starts: &tickStarts}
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

	res, err := e.tick(ctx, ev, runFacts, opts, root)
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

	recordApplied := func(envName string, r *TickResult, starts []Effect) {
		if r.Applied == 0 {
			return
		}
		applied := r.Effects[:r.Applied]
		stageMoved := false
		for _, ef := range applied {
			if ef.Kind == EffectStageSet {
				if newStage, ok := ef.Args["value"].(string); ok && newStage != r.Facts.Task.Stage {
					stageMoved = true
					out.StageChanged = true
					out.NewStage = newStage
				}
			}
		}
		if stageMoved {
			// Discard starts emitted in the stage the task just left; derived stage.changed decides the new stage.
			out.Starts = nil
		} else if len(starts) > 0 {
			out.Starts = append(out.Starts, starts...)
		}
		sig := effectSignature(applied)
		if seenSig[sig] {
			return
		}
		seenSig[sig] = true
		for _, dev := range DerivedEvents(e.Workflow, envName, task, applied, e.Now()) {
			if opts.StopOnStageChange && stageMoved && dev.Kind == EventStageChanged {
				continue
			}
			queue = append(queue, dev)
		}
	}

	recordApplied(ev.Environment, res, tickStarts)

	steps := 1
	for len(queue) > 0 {
		if steps >= maxEventChain {
			return out, fmt.Errorf("event chain for %s exceeded %d steps", task, maxEventChain)
		}
		next := queue[0]
		queue = queue[1:]
		tickStarts = nil
		r, err := e.tick(ctx, next, nil, opts, root)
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
		recordApplied(next.Environment, r, tickStarts)
	}
	return out, nil
}

// startCollector records every applied run.start for ProcessResult.Starts.
type startCollector struct {
	inner  RunControl
	starts *[]Effect
}

func (c startCollector) StartRun(ctx context.Context, eff Effect, facts Facts) error {
	*c.starts = append(*c.starts, eff)
	if c.inner != nil {
		return c.inner.StartRun(ctx, eff, facts)
	}
	return nil
}

func (c startCollector) CancelRun(ctx context.Context, eff Effect, facts Facts) error {
	if c.inner == nil {
		return errors.New("no run control configured for run.cancel")
	}
	return c.inner.CancelRun(ctx, eff, facts)
}

func effectSignature(effs []Effect) string {
	keys := make([]string, len(effs))
	for i, ef := range effs {
		keys[i] = ef.Key
	}
	sort.Strings(keys)
	return strings.Join(keys, "\n")
}

// ApplyOutcome validates an agent or human outcome for a node and drains its verified transition
// and derived follow-up rules through ProcessEvent.
func (e *Engine) ApplyOutcome(ctx context.Context, envName string, ref TaskRef, rep OutcomeReport, dryRun bool) (*TickResult, error) {
	if err := ValidateOutcome(e.Workflow, rep.Node, rep.Outcome); err != nil {
		return nil, err
	}
	data := map[string]any{"node": rep.Node, "outcome": rep.Outcome}
	if rep.LaunchStage != "" {
		data["launch_stage"] = rep.LaunchStage
	}
	ev := Event{
		Key:         EffectKey("outcome", envName, ref.Tracker, ref.ID, rep.Node, rep.Outcome),
		Kind:        EventRunFinished,
		Environment: envName,
		Task:        ref,
		Data:        data,
		At:          e.Now(),
	}
	pr, err := e.ProcessEvent(ctx, ev, rep.ToRunFacts(), ProcessOpts{DryRun: dryRun})
	if pr == nil {
		return nil, err
	}
	return pr.Tick, err
}

// ReconcileAll sweeps every active task across all configured environments.
func (e *Engine) ReconcileAll(ctx context.Context, dryRun bool, runs RunControl) ([]*TickResult, error) {
	var results []*TickResult
	now := e.Now()
	for envName, envSpec := range e.Workflow.Definition.Factory.Environments {
		if envSpec.Tracker == "" {
			continue
		}
		tr, ok := e.Trackers[envSpec.Tracker]
		if !ok {
			continue
		}
		tasks, err := tr.ListActive(ctx, envSpec.Scope)
		if err != nil {
			return results, fmt.Errorf("list active tasks for env %q: %w", envName, err)
		}
		for _, ref := range tasks {
			ev := Event{
				Key:         EffectKey("reconcile", envName, ref.Tracker, ref.ID),
				Kind:        EventScheduleTick,
				Environment: envName,
				Task:        ref,
				At:          now,
			}
			res, err := e.Tick(ctx, ev, nil, ProcessOpts{DryRun: dryRun, Runs: runs})
			if err != nil {
				return results, err
			}
			if len(res.Effects) > 0 {
				results = append(results, res)
			}
		}
	}
	return results, nil
}
