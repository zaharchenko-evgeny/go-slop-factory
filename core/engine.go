package core

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// OutboxStore is an optional journal seam used by orchestrated surfaces to persist pending effects across crashes.
type OutboxStore interface {
	RecordPending(ctx context.Context, effects []Effect) error
	MarkApplied(ctx context.Context, effectKey string) error
}

// RunStarter is called by Engine when applying a run.start effect.
type RunStarter func(ctx context.Context, eff Effect, facts Facts) error

// TickResult captures everything that happened in one Engine.Tick call (also powers --dry-run).
type TickResult struct {
	Event   Event       `json:"event"`
	Facts   Facts       `json:"facts"`
	Traces  []RuleTrace `json:"traces"`
	Effects []Effect    `json:"effects"`
	Applied int         `json:"applied"`
	DryRun  bool        `json:"dry_run"`
}

// Engine executes the core read -> decide -> apply loop using registered plugins.
type Engine struct {
	Workflow   *CompiledWorkflow
	Trackers   map[string]Tracker
	VCS        map[string]VCS
	Handlers   map[string][]EffectHandler // keyed by effect kind; every handler of a kind runs
	Observer   Observer
	Outbox     OutboxStore
	RunStats   RunStatsProvider
	RunStarter RunStarter
	CheckHalt  func(ctx context.Context) (HaltState, error)
	Now        func() time.Time
}

// NewEngine constructs an Engine from a CompiledWorkflow and Registry.
func NewEngine(cw *CompiledWorkflow, reg *Registry) (*Engine, error) {
	e := &Engine{
		Workflow: cw,
		Trackers: map[string]Tracker{},
		VCS:      map[string]VCS{},
		Handlers: map[string][]EffectHandler{},
		Observer: NopObserver{},
		Now:      time.Now,
	}
	for name, tc := range cw.Definition.Factory.Trackers {
		tr, err := reg.NewTracker(name, tc)
		if err != nil {
			return nil, fmt.Errorf("init tracker %q: %w", name, err)
		}
		e.Trackers[name] = tr
	}
	for name, vc := range cw.Definition.Factory.VCS {
		v, err := reg.NewVCS(name, vc)
		if err != nil {
			return nil, fmt.Errorf("init vcs %q: %w", name, err)
		}
		e.VCS[name] = v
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
	if nc := cw.Definition.Factory.Notifications; nc != nil {
		cfg := map[string]any{"default_channel": nc.DefaultChannel, "channels": nc.Channels}
		if err := bind("notifications", cfg); err != nil {
			return nil, err
		}
	}
	obs, err := OpenObserver(cw.Definition, reg)
	if err != nil {
		return nil, err
	}
	e.Observer = obs
	return e, nil
}

// Close flushes and closes configured observers.
func (e *Engine) Close(ctx context.Context) error {
	if e == nil || e.Observer == nil {
		return nil
	}
	return e.Observer.Close(ctx)
}

func (e *Engine) observer() Observer {
	if e == nil || e.Observer == nil {
		return NopObserver{}
	}
	return e.Observer
}

func (e *Engine) factoryName() string {
	if e == nil || e.Workflow == nil {
		return ""
	}
	return e.Workflow.Definition.Factory.Name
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

// ReadFacts gathers fresh TaskFacts, PRFacts, and EnvFacts for one (environment, task).
func (e *Engine) ReadFacts(ctx context.Context, envName string, ref TaskRef, runFacts *RunFacts) (Facts, error) {
	facts := Facts{
		Run:    runFacts,
		Extras: map[string]any{},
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

	if hasEnv && facts.Task.ID != "" {
		if wr, ok := envSpec.WriteRepo(); ok {
			if _, vcs, ok := e.ResolveVCS(envName); ok {
				branch := e.BranchFor(facts.Task)
				pr, err := vcs.ReadPR(ctx, wr, branch)
				if err != nil {
					return Facts{}, fmt.Errorf("read PR for %s (%s): %w", wr.Name, branch, err)
				}
				facts.PR = pr
			}
		}
	}

	if e.RunStats != nil && facts.Task.ID != "" {
		taskRef := TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
		if taskRef.Tracker == "" {
			taskRef.Tracker = ref.Tracker
		}
		usage, err := e.RunStats.TaskUsage(ctx, envName, taskRef)
		if err != nil {
			return Facts{}, fmt.Errorf("read run stats for %s: %w", taskRef, err)
		}
		var merged RunFacts
		if facts.Run != nil {
			merged = *facts.Run
		}
		if usage.AgentRuns > merged.AgentRuns {
			merged.AgentRuns = usage.AgentRuns
		}
		if usage.FixRounds > merged.FixRounds {
			merged.FixRounds = usage.FixRounds
		}
		if usage.CostUSD > merged.CostUSD {
			merged.CostUSD = usage.CostUSD
		}
		facts.Run = &merged
	}

	return facts, nil
}

// Tick executes one read -> decide -> apply cycle. When dryRun is true, no effects are applied.
func (e *Engine) Tick(ctx context.Context, ev Event, runFacts *RunFacts, dryRun bool) (*TickResult, error) {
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
		DryRun:      dryRun,
		At:          started,
	}
	facts, err := e.ReadFacts(ctx, ev.Environment, ev.Task, runFacts)
	if err != nil {
		obs.Duration = e.Now().Sub(started)
		obs.Err = err.Error()
		e.observer().ObserveTick(ctx, obs)
		return nil, err
	}
	obs.Stage = facts.Task.Stage
	if facts.Task.ID != "" {
		obs.Task = TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
	}

	var effects []Effect
	var traces []RuleTrace
	if ev.Kind == EventScheduleTick && ev.Task.ID != "" {
		effects, traces = ReconcileDecide(e.Workflow, facts, ev.Environment, ev.At)
	} else {
		effects, traces = Decide(e.Workflow, facts, ev)
	}
	for _, tr := range traces {
		if tr.Matched {
			obs.MatchedRules++
		}
	}
	obs.Effects = len(effects)

	res := &TickResult{
		Event:   ev,
		Facts:   facts,
		Traces:  traces,
		Effects: effects,
		DryRun:  dryRun,
	}
	obs.Result = res
	if dryRun || len(effects) == 0 {
		obs.Duration = e.Now().Sub(started)
		e.observer().ObserveTick(ctx, obs)
		return res, nil
	}

	applied, err := e.ApplyEffects(ctx, ev.Environment, facts, effects)
	res.Applied = applied
	obs.Applied = applied
	obs.Duration = e.Now().Sub(started)
	if err != nil {
		obs.Err = err.Error()
	}
	e.observer().ObserveTick(ctx, obs)
	return res, err
}

// ApplyEffects validates Expect preconditions and applies effects in order (stage.set last).
func (e *Engine) ApplyEffects(ctx context.Context, envName string, facts Facts, effects []Effect) (int, error) {
	if e.Outbox != nil {
		if err := e.Outbox.RecordPending(ctx, effects); err != nil {
			return 0, fmt.Errorf("record outbox: %w", err)
		}
	}
	taskRef := TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
	applied := 0
	for _, eff := range effects {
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
		if e.CheckHalt != nil && eff.Kind != EffectLogPut {
			hs, herr := e.CheckHalt(ctx)
			if herr != nil {
				haltErr := &HaltError{EffectKey: eff.Key, State: HaltState{Halted: true, Reason: "halt check failed: " + herr.Error()}}
				effObs.Status = "halted"
				effObs.Duration = e.Now().Sub(effStart)
				effObs.Err = haltErr.Error()
				e.observer().ObserveEffect(ctx, effObs)
				return applied, haltErr
			}
			if hs.Halted {
				haltErr := &HaltError{EffectKey: eff.Key, State: hs}
				effObs.Status = "halted"
				effObs.Duration = e.Now().Sub(effStart)
				effObs.Err = haltErr.Error()
				e.observer().ObserveEffect(ctx, effObs)
				return applied, haltErr
			}
		}
		if err := checkPreconditions(eff, facts); err != nil {
			effObs.Status = "precondition_failed"
			effObs.Duration = e.Now().Sub(effStart)
			effObs.Err = err.Error()
			e.observer().ObserveEffect(ctx, effObs)
			return applied, err
		}
		if err := e.applyOne(ctx, envName, facts, eff); err != nil {
			var preErr *PreconditionError
			if errors.As(err, &preErr) {
				effObs.Status = "precondition_failed"
			} else {
				effObs.Status = "error"
			}
			effObs.Duration = e.Now().Sub(effStart)
			effObs.Err = err.Error()
			e.observer().ObserveEffect(ctx, effObs)
			return applied, fmt.Errorf("apply effect %s (%s): %w", eff.Kind, eff.Key, err)
		}
		effEnd := e.Now()
		effObs.Status = "applied"
		effObs.Duration = effEnd.Sub(effStart)
		e.observer().ObserveEffect(ctx, effObs)
		if eff.Kind == EffectStageSet {
			if toStage, ok := eff.Args["value"].(string); ok && toStage != "" && toStage != facts.Task.Stage {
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
	// Custom/registered EffectHandler takes precedence for its declared kinds.
	if hs := e.Handlers[eff.Kind]; len(hs) > 0 {
		for _, h := range hs {
			if err := h.Apply(ctx, eff); err != nil {
				return fmt.Errorf("handler %s: %w", h.Name(), err)
			}
		}
		return nil
	}
	switch eff.Kind {
	case EffectStageSet, EffectLabelSet, EffectLabelUnset, EffectFieldSet,
		EffectCommentPut, EffectCommentUpsert, EffectAssign, EffectIssueCreate,
		EffectLessonRecord, EffectBlockerPark:
		if eff.Target.Kind == "pr" {
			return e.applyVCS(ctx, envName, eff)
		}
		tr, ok := e.Trackers[eff.Target.Tracker]
		if !ok {
			return fmt.Errorf("no tracker %q for effect %s", eff.Target.Tracker, eff.Kind)
		}
		return tr.Apply(ctx, eff)

	case EffectPROpen, EffectReviewPut, EffectPRRequestReviewers, EffectPRMirrorStage, EffectBranchUpdate, EffectMerge:
		return e.applyVCS(ctx, envName, eff)

	case EffectRunStart:
		if e.RunStarter == nil {
			return fmt.Errorf("no RunStarter configured for run.start")
		}
		return e.RunStarter(ctx, eff, facts)

	case EffectLogPut, EffectNotify:
		// Optional handlers: no-op if no sink/notifier configured.
		return nil

	default:
		return fmt.Errorf("unhandled effect kind %q", eff.Kind)
	}
}

func (e *Engine) applyVCS(ctx context.Context, envName string, eff Effect) error {
	vcsName, v, ok := e.ResolveVCS(envName)
	if !ok {
		return fmt.Errorf("no vcs %q for effect %s", vcsName, eff.Kind)
	}
	return v.Apply(ctx, eff)
}

func checkPreconditions(eff Effect, facts Facts) error {
	for field, want := range eff.Expect {
		switch field {
		case "head":
			got := ""
			if facts.PR != nil {
				got = facts.PR.Head
			}
			if fmt.Sprintf("%v", want) != got {
				return &PreconditionError{EffectKey: eff.Key, Field: field, Want: want, Got: got}
			}
		case "stage":
			if fmt.Sprintf("%v", want) != facts.Task.Stage {
				return &PreconditionError{EffectKey: eff.Key, Field: field, Want: want, Got: facts.Task.Stage}
			}
		}
	}
	return nil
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
