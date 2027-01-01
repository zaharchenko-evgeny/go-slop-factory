package core

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ApplyEffects validates Expect preconditions and applies effects in order (commit-last effects last).
func (e *Engine) ApplyEffects(ctx context.Context, envName string, facts Facts, effects []Effect, runs RunControl) (int, error) {
	applied, _, err := e.applyEffects(ctx, envName, facts, effects, ProcessOpts{Runs: runs}, "", false)
	return applied, err
}

// applyPass is the state of applying one decision: what was applied so far and what it moved.
type applyPass struct {
	e           *Engine
	envName     string
	facts       Facts
	opts        ProcessOpts
	root        string
	deferStarts bool // ProcessEvent collects run.start into ProcessResult.Starts when no RunControl is set
	taskRef     TaskRef
	applied     int
	out         tickApplied
}

// applyEffects applies every non-run.start effect first, then the run.start effects only if no
// stage.set moved the task out of its stage, so a failing or stage-moving tick never launches a run.
func (e *Engine) applyEffects(ctx context.Context, envName string, facts Facts, effects []Effect, opts ProcessOpts, root string, deferStarts bool) (int, tickApplied, error) {
	p := &applyPass{
		e: e, envName: envName, facts: facts, opts: opts, root: root, deferStarts: deferStarts,
		taskRef: TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID},
	}
	ctx = e.withDispatcher(ctx, p)
	rest, starts := splitStarts(effects)
	if err := p.applyAll(ctx, rest); err != nil {
		return p.applied, p.out, err
	}
	if p.out.stageMoved {
		return p.applied, p.out, nil
	}
	err := p.applyAll(ctx, starts)
	return p.applied, p.out, err
}

// splitStarts separates the run.start effects from the others, keeping the order of each.
func splitStarts(effects []Effect) (rest, starts []Effect) {
	for _, eff := range effects {
		if eff.Kind == EffectRunStart {
			starts = append(starts, eff)
		} else {
			rest = append(rest, eff)
		}
	}
	return rest, starts
}

func (p *applyPass) applyAll(ctx context.Context, effects []Effect) error {
	for _, eff := range effects {
		if err := p.applyEffect(ctx, eff); err != nil {
			return err
		}
		p.record(eff)
	}
	return nil
}

// record counts eff as applied and notes the run.start it collects or the stage it moved the task to.
func (p *applyPass) record(eff Effect) {
	p.out.effects = append(p.out.effects, eff)
	p.applied++
	if eff.Kind == EffectRunStart {
		p.out.starts = append(p.out.starts, eff)
		return
	}
	if to, moved := stageMove(eff, p.facts); moved {
		p.out.stageMoved = true
		p.out.newStage = to
	}
}

// applyEffect applies one effect unless the ledger has it: halt check, preconditions, apply, observe, mark.
func (p *applyPass) applyEffect(ctx context.Context, eff Effect) error {
	e := p.e
	start := e.Now()
	obs := EffectObservation{
		Factory:     e.factoryName(),
		Environment: p.envName,
		Task:        p.taskRef,
		Key:         eff.Key,
		Kind:        eff.Kind,
		TargetKind:  eff.Target.Kind,
		At:          start,
	}
	ledgered := p.opts.Ledger != nil && eff.Kind != EffectRunStart
	if ledgered {
		done, err := p.opts.Ledger.EffectApplied(ctx, p.root, eff.Key)
		if err != nil {
			return fmt.Errorf("read effect ledger %s: %w", eff.Key, err)
		}
		if done {
			return nil
		}
	}
	if status, err := p.admit(ctx, eff); err != nil {
		e.observeEffect(ctx, obs, start, status, err)
		return err
	}
	// Record the stage entry before the apply, so a crash cannot lose it: the ledger skips a repeat,
	// and a repeat that does happen only makes the next run.start key more distinct. The engine
	// records it, not the ledger, because a synthetic tick moves the task too: an entry a probe
	// dropped would leave the next start of the stage's node on the key of the entry before it.
	if _, moved := stageMove(eff, p.facts); moved && p.taskRef.ID != "" && p.e.stageEntries != nil {
		if err := p.e.stageEntries.EnterStage(ctx, p.envName, p.taskRef); err != nil {
			return fmt.Errorf("record stage entry of %s: %w", p.taskRef, err)
		}
	}
	if err := p.dispatch(ctx, eff); err != nil {
		status := "error"
		var pre *PreconditionError
		if errors.As(err, &pre) {
			status = "precondition_failed"
		}
		e.observeEffect(ctx, obs, start, status, err)
		return fmt.Errorf("apply effect %s (%s): %w", eff.Kind, eff.Key, err)
	}
	end := e.observeEffect(ctx, obs, start, "applied", nil)
	p.observeTransition(ctx, eff, end)
	if ledgered {
		if err := p.opts.Ledger.MarkEffectApplied(ctx, p.root, eff.Key); err != nil {
			return fmt.Errorf("mark effect applied %s: %w", eff.Key, err)
		}
	}
	return nil
}

// admit refuses an effect while the factory is halted or when its Expect preconditions fail against
// the facts of the tick. The status names the refusal for the observer.
func (p *applyPass) admit(ctx context.Context, eff Effect) (string, error) {
	if p.e.workflow == nil || !p.e.workflow.EffectSpecs[eff.Kind].AllowWhenHalted {
		if err := CheckHalt(ctx, p.e.readHalt, eff.Key); err != nil {
			return "halted", err
		}
	}
	if err := checkPreconditions(p.e.workflow, eff, p.facts); err != nil {
		return "precondition_failed", err
	}
	return "", nil
}

func (p *applyPass) dispatch(ctx context.Context, eff Effect) error {
	if eff.Kind == EffectRunStart && p.deferStarts && p.opts.Runs == nil {
		return nil
	}
	return p.e.applyOne(ctx, p.envName, p.facts, eff, p.opts.Runs)
}

// observeEffect reports the outcome of one effect and returns the time it ended.
func (e *Engine) observeEffect(ctx context.Context, obs EffectObservation, start time.Time, status string, err error) time.Time {
	end := e.Now()
	obs.Status = status
	obs.Duration = end.Sub(start)
	if err != nil {
		obs.Err = err.Error()
	}
	e.observer().ObserveEffect(ctx, obs)
	return end
}

// observeTransition reports a stage.set that moved the task.
func (p *applyPass) observeTransition(ctx context.Context, eff Effect, at time.Time) {
	to, moved := stageMove(eff, p.facts)
	if !moved {
		return
	}
	var age time.Duration
	if !p.facts.Task.StageSince.IsZero() && at.After(p.facts.Task.StageSince) {
		age = at.Sub(p.facts.Task.StageSince)
	}
	p.e.observer().ObserveStageTransition(ctx, StageTransitionObservation{
		Factory:     p.e.factoryName(),
		Environment: p.envName,
		Task:        p.taskRef,
		FromStage:   p.facts.Task.Stage,
		ToStage:     to,
		StageAge:    age,
		At:          at,
	})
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
		if eff.Target.ID == "" && facts.Task.ID == "" {
			return fmt.Errorf("effect %s needs a task, and this event has none", eff.Kind)
		}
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
