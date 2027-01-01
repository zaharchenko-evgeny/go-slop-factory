package core

import (
	"context"
	"errors"
	"fmt"
	"time"
)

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

// Tick executes one read -> decide -> apply cycle. With opts.DryRun no effects are applied.
func (e *Engine) Tick(ctx context.Context, ev Event, runFacts *RunFacts, opts ProcessOpts) (*TickResult, error) {
	res, _, err := e.tick(ctx, ev, runFacts, opts, ev.Key, false)
	return res, err
}

// tick is Tick with the ledger scoped by root, the key of the event that started the chain.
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
	res, applied, err := e.runTick(tickCtx, ev, runFacts, opts, root, deferStarts)
	endTick(e.finishObservation(obs, started, res, err))
	return res, applied, err
}

// finishObservation completes the observation of a tick with what the tick produced.
func (e *Engine) finishObservation(obs TickObservation, started time.Time, res *TickResult, err error) TickObservation {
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
	return obs
}

// runTick reads facts, decides and applies. With a ledger, the first decision of the tick is stored
// and a replay resumes it, so an effect that turned its own rule's guard false cannot drop the
// effects after it. A stored effect whose precondition no longer holds makes the decision stale:
// the tick is decided again, once.
func (e *Engine) runTick(ctx context.Context, ev Event, runFacts *RunFacts, opts ProcessOpts, root string, deferStarts bool) (*TickResult, tickApplied, error) {
	facts, err := e.tickFacts(ctx, ev.Environment, ev.Task, runFacts)
	if err != nil {
		return nil, tickApplied{}, err
	}
	res := &TickResult{Event: ev, Facts: facts, DryRun: opts.DryRun}
	durable := opts.Ledger != nil && !opts.DryRun
	resumed := false
	if durable {
		if res.Effects, resumed, err = opts.Ledger.Decision(ctx, root, tickKey(ev)); err != nil {
			return nil, tickApplied{}, fmt.Errorf("read decision %s: %w", ev.Key, err)
		}
	}
	if !resumed {
		e.decide(res, opts.LeaveFollowUps)
		if opts.DryRun || len(res.Effects) == 0 {
			return res, tickApplied{}, nil
		}
		if durable {
			if err := storeDecision(ctx, opts.Ledger, root, res); err != nil {
				return res, tickApplied{}, err
			}
		}
	}
	var out tickApplied
	res.Applied, out, err = e.applyEffects(ctx, ev.Environment, res.Facts, res.Effects, opts, root, deferStarts)
	if resumed {
		res.Effects = withoutDecidedStage(res.Effects)
	}
	var pe *PreconditionError
	if !resumed || !errors.As(err, &pe) {
		return res, out, err
	}
	return e.redecide(ctx, res, runFacts, opts, root, deferStarts)
}

// redecide decides a resumed tick again from fresh facts, once, after a stored effect went stale.
func (e *Engine) redecide(ctx context.Context, res *TickResult, runFacts *RunFacts, opts ProcessOpts, root string, deferStarts bool) (*TickResult, tickApplied, error) {
	var err error
	res.Applied = 0
	if res.Facts, err = e.tickFacts(ctx, res.Event.Environment, res.Event.Task, runFacts); err != nil {
		return res, tickApplied{}, err
	}
	e.decide(res, opts.LeaveFollowUps)
	if err := storeDecision(ctx, opts.Ledger, root, res); err != nil || len(res.Effects) == 0 {
		return res, tickApplied{}, err
	}
	var out tickApplied
	res.Applied, out, err = e.applyEffects(ctx, res.Event.Environment, res.Facts, res.Effects, opts, root, deferStarts)
	return res, out, err
}

// decide sets the effects and traces of res from its event and facts. followUps leaves the rules to the
// surface that its next probe matches too.
func (e *Engine) decide(res *TickResult, followUps bool) {
	ev := res.Event
	if ev.Kind == EventScheduleTick && ev.Task.ID != "" {
		res.Effects, res.Traces = ReconcileDecide(e.workflow, res.Facts, ev.Environment, ev.At)
	} else if followUps {
		res.Effects, res.Traces = decideFollowUps(e.workflow, res.Facts, ev)
	} else {
		res.Effects, res.Traces = Decide(e.workflow, res.Facts, ev)
	}
}

// tickKey names a tick within its delivery. It carries the environment because a taskless delivery
// runs in every environment under one key.
func tickKey(ev Event) string { return ev.Environment + "|" + ev.Key }

// stageMove reports the stage a stage.set moves the task to. It is false for a no-op, which sets the
// stage the task was decided in: the stored one on a replay, otherwise the stage in facts.
func stageMove(eff Effect, facts Facts) (to string, moved bool) {
	if eff.Kind != EffectStageSet {
		return "", false
	}
	to, _ = eff.Args["value"].(string)
	from := facts.Task.Stage
	if eff.DecidedStage != nil {
		from = *eff.DecidedStage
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
			decided := res.Facts.Task.Stage
			eff.DecidedStage = &decided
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

// withoutDecidedStage copies effects without the replay-only DecidedStage, so a reported tick shows
// the effects as decided. The stored decision keeps its own slice.
func withoutDecidedStage(effs []Effect) []Effect {
	out := make([]Effect, len(effs))
	for i, eff := range effs {
		eff.DecidedStage = nil
		out[i] = eff
	}
	return out
}
