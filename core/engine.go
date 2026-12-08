package core

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// OutboxStore is an optional journal seam used by orchestrated surfaces to persist pending effects across crashes.
type OutboxStore interface {
	RecordPending(ctx context.Context, effects []Effect) error
	MarkApplied(ctx context.Context, effectKey string) error
}

// RunStarter is called by Engine when applying a run.start effect.
type RunStarter func(ctx context.Context, eff Effect, facts Facts) error

// RunCanceller is called by Engine when applying a run.cancel effect.
type RunCanceller func(ctx context.Context, eff Effect, facts Facts) error

// TickResult captures everything that happened in one Engine.Tick call (also powers --dry-run).
type TickResult struct {
	Event   Event       `json:"event"`
	Facts   Facts       `json:"facts"`
	Traces  []RuleTrace `json:"traces"`
	Effects []Effect    `json:"effects"`
	Applied int         `json:"applied"`
	DryRun  bool        `json:"dry_run"`
}

// ProcessOpts configures Engine.ProcessEvent.
type ProcessOpts struct {
	DryRun            bool
	StopOnStageChange bool // drain pure follow-up rules, then stop before firing derived stage.changed
}

// ProcessResult summarizes one ProcessEvent drain across the initial tick and derived domain events.
type ProcessResult struct {
	Tick         *TickResult `json:"tick"`
	Starts       []Effect    `json:"starts,omitempty"`
	StageChanged bool        `json:"stage_changed,omitempty"`
	NewStage     string      `json:"new_stage,omitempty"`
}

// Engine executes the core read -> decide -> apply loop using registered plugins.
type Engine struct {
	Workflow       *CompiledWorkflow
	Trackers       map[string]Tracker
	Handlers       map[string][]EffectHandler       // keyed by effect kind; every handler of a kind runs
	TargetHandlers map[string][]TargetEffectHandler // keyed by target kind (e.g. "pr")
	FactProviders  []FactProvider
	extensions     map[string]any
	Outbox         OutboxStore
	RunStarter     RunStarter
	RunCanceller   RunCanceller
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

// Tick executes one read -> decide -> apply cycle. When dryRun is true, no effects are applied.
func (e *Engine) Tick(ctx context.Context, ev Event, runFacts *RunFacts, dryRun bool) (*TickResult, error) {
	if ev.At.IsZero() {
		ev.At = e.Now()
	}
	facts, err := e.ReadFacts(ctx, ev.Environment, ev.Task, runFacts)
	if err != nil {
		return nil, err
	}

	var effects []Effect
	var traces []RuleTrace
	if ev.Kind == EventScheduleTick && ev.Task.ID != "" {
		effects, traces = ReconcileDecide(e.Workflow, facts, ev.Environment, ev.At)
	} else {
		effects, traces = Decide(e.Workflow, facts, ev)
	}

	res := &TickResult{
		Event:   ev,
		Facts:   facts,
		Traces:  traces,
		Effects: effects,
		DryRun:  dryRun,
	}
	if dryRun || len(effects) == 0 {
		return res, nil
	}

	applied, err := e.ApplyEffects(ctx, ev.Environment, facts, effects)
	res.Applied = applied
	return res, err
}

// ApplyEffects validates Expect preconditions and applies effects in order (commit-last effects last).
func (e *Engine) ApplyEffects(ctx context.Context, envName string, facts Facts, effects []Effect) (int, error) {
	if e.Outbox != nil {
		if err := e.Outbox.RecordPending(ctx, effects); err != nil {
			return 0, fmt.Errorf("record outbox: %w", err)
		}
	}
	applied := 0
	for _, eff := range effects {
		if err := checkPreconditions(e.Workflow, eff, facts); err != nil {
			return applied, err
		}
		if err := e.applyOne(ctx, envName, facts, eff); err != nil {
			return applied, fmt.Errorf("apply effect %s (%s): %w", eff.Kind, eff.Key, err)
		}
		if e.Outbox != nil {
			if err := e.Outbox.MarkApplied(ctx, eff.Key); err != nil {
				return applied + 1, fmt.Errorf("mark outbox applied %s: %w", eff.Key, err)
			}
		}
		applied++
	}
	return applied, nil
}

func (e *Engine) applyOne(ctx context.Context, envName string, facts Facts, eff Effect) error {
	switch eff.Kind {
	case EffectRunStart:
		if e.RunStarter == nil {
			return fmt.Errorf("no RunStarter configured for run.start")
		}
		return e.RunStarter(ctx, eff, facts)
	case EffectRunCancel:
		if e.RunCanceller == nil {
			return fmt.Errorf("no RunCanceller configured for run.cancel")
		}
		return e.RunCanceller(ctx, eff, facts)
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
	eng := *e
	origStarter := e.RunStarter
	eng.RunStarter = func(ctx context.Context, eff Effect, facts Facts) error {
		tickStarts = append(tickStarts, eff)
		if origStarter != nil {
			return origStarter(ctx, eff, facts)
		}
		return nil
	}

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

	res, err := eng.Tick(ctx, ev, runFacts, opts.DryRun)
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
		for _, dev := range DerivedEvents(e.Workflow, envName, task, applied, eng.Now()) {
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
		r, err := eng.Tick(ctx, next, nil, false)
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
func (e *Engine) ReconcileAll(ctx context.Context, dryRun bool) ([]*TickResult, error) {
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
			res, err := e.Tick(ctx, ev, nil, dryRun)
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
