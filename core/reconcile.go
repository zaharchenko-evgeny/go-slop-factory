package core

import (
	"fmt"
	"time"
)

// ReconcileDecide derives recovery effects from current Facts without relying on prior events (R7, R8).
func ReconcileDecide(wf *CompiledWorkflow, facts Facts, envName string, now time.Time) ([]Effect, []RuleTrace) {
	if wf == nil {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	ev := Event{
		Key:         EffectKey("reconcile", envName, facts.Task.Tracker, facts.Task.ID, facts.Task.Stage),
		Kind:        EventScheduleTick,
		Environment: envName,
		Task:        TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID},
		At:          now,
	}

	// 1. Plugin-registered pre-reconcile hooks (e.g., tracker state_rules).
	for _, hook := range wf.ReconcileHooks {
		if effs, traces, handled := hook(wf, facts, envName, now); handled {
			return effs, traces
		}
	}

	stage, hasStage := wf.Stages[facts.Task.Stage]
	if !hasStage || stage.Kind == StageFinal {
		return nil, nil
	}

	vars := buildCELVars(wf, facts, ev, now)
	switch stage.Kind {
	case StageWorking:
		if effs, traces, handled := reconcileWorking(wf, stage, facts, vars, ev); handled {
			return effs, traces
		}
	case StageWaiting:
		if effs, traces, handled := reconcileWaiting(wf, stage, facts, vars, ev); handled {
			return effs, traces
		}
	}

	// 4. General schedule tick rules.
	return Decide(wf, facts, ev)
}

// reconcileWorking checks completion evidence first, then the timeout, which decides run.lost.
func reconcileWorking(wf *CompiledWorkflow, stage CompiledStage, facts Facts, vars map[string]any, ev Event) ([]Effect, []RuleTrace, bool) {
	if stage.EvidenceProg != nil {
		if ok, _ := evalCELFailClosed(stage.EvidenceProg, vars); ok && stage.NextOnEvidence != "" {
			return []Effect{{
				Key:    EffectKey(EffectStageSet, facts.Task.Tracker, facts.Task.ID, stage.NextOnEvidence),
				Kind:   EffectStageSet,
				Target: Ref{Kind: "task", Env: ev.Environment, Tracker: facts.Task.Tracker, ID: facts.Task.ID},
				Args:   map[string]any{"value": stage.NextOnEvidence},
			}}, []RuleTrace{{RuleID: "reconcile:evidence:" + stage.Name, Matched: true}}, true
		}
	}
	if facts.Task.StageSince.IsZero() || ev.At.Sub(facts.Task.StageSince) < stage.Timeout {
		return nil, nil, false
	}
	if stage.PausedProg != nil {
		if paused, _ := evalCELFailClosed(stage.PausedProg, vars); paused {
			return nil, nil, false
		}
	}
	attempts := fmt.Sprintf("%d", facts.Task.StageAttempts)
	lostEv := Event{
		Key:         EffectKey("run.lost", ev.Environment, facts.Task.Tracker, facts.Task.ID, stage.Name, attempts),
		Kind:        EventRunLost,
		Environment: ev.Environment,
		Task:        ev.Task,
		Data:        map[string]any{"stage": stage.Name, "node": stage.OwnerNode},
		At:          ev.At,
	}
	if effs, traces := Decide(wf, facts, lostEv); len(effs) > 0 {
		return effs, traces, true
	}
	retryEv := Event{
		Key:         EffectKey("reconcile.retry", ev.Environment, facts.Task.Tracker, facts.Task.ID, stage.Name, attempts),
		Kind:        EventStageChanged,
		Environment: ev.Environment,
		Task:        ev.Task,
		Data:        map[string]any{"stage": stage.Name, "retry": true},
		At:          ev.At,
	}
	effs, traces := Decide(wf, facts, retryEv)
	return effs, traces, true
}

// reconcileWaiting decides with the wake events once the exit condition of a waiting stage holds.
func reconcileWaiting(wf *CompiledWorkflow, stage CompiledStage, facts Facts, vars map[string]any, ev Event) ([]Effect, []RuleTrace, bool) {
	if stage.WaitProg == nil {
		return nil, nil, false
	}
	if ok, _ := evalCELFailClosed(stage.WaitProg, vars); !ok {
		return nil, nil, false
	}
	wakeKinds := wf.WaitWakeEvents
	if len(wakeKinds) == 0 {
		wakeKinds = []string{EventStageChanged}
	}
	for _, kind := range wakeKinds {
		wakeEv := Event{
			Key:         EffectKey("reconcile.wake", ev.Environment, facts.Task.Tracker, facts.Task.ID, stage.Name),
			Kind:        kind,
			Environment: ev.Environment,
			Task:        ev.Task,
			Data:        map[string]any{"stage": stage.Name},
			At:          ev.At,
		}
		if effs, traces := Decide(wf, facts, wakeEv); len(effs) > 0 {
			return effs, traces, true
		}
	}
	return nil, nil, false
}
