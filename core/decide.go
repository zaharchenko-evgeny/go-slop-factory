package core

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"cel.dev/cel-go/cel"
)

// RuleTrace records why a rule matched or did not match (used by --dry-run and troubleshooting).
type RuleTrace struct {
	RuleID  string `json:"rule_id"`
	Matched bool   `json:"matched"`
	Reason  string `json:"reason,omitempty"`
}

// Decide is the pure core decision function: zero I/O, fail-closed CEL, natural keys, commit-last ordering.
// A run.finished event marked DataApplied decides only run.start effects (and the limit effects that
// replace a refused start): the run already applied the rest.
func Decide(wf *CompiledWorkflow, facts Facts, ev Event) ([]Effect, []RuleTrace) {
	return decideRules(wf, facts, ev, nil)
}

// decideFollowUps is Decide without the rules that a probe of the task matches too.
func decideFollowUps(wf *CompiledWorkflow, facts Facts, ev Event) ([]Effect, []RuleTrace) {
	if wf == nil || facts.Task.ID == "" || facts.Task.Closed || wf.IsFinalStage(facts.Task.Stage) {
		return Decide(wf, facts, ev) // no probe looks at this task
	}
	return decideRules(wf, facts, ev, probeMatcher(wf, facts, ev))
}

// probeMatcher reports whether a probe with the facts of ev would match a rule without the data of ev.
func probeMatcher(wf *CompiledWorkflow, facts Facts, ev Event) func(CompiledRule) bool {
	// A schedule.tick does not count: a wait or a timeout of the stage may take it from the rules.
	probes := slices.DeleteFunc(ProbeEvents(wf, ev.Environment, ev.Task, facts.Task.Stage, ""),
		func(p Event) bool { return p.Kind == EventScheduleTick })
	return func(rule CompiledRule) bool {
		return slices.ContainsFunc(probes, func(p Event) bool {
			p.At = ev.At
			if len(rule.On) > 0 && !rule.On[p.Kind] || !MatchFilters(wf, rule.Filters, p, facts) {
				return false
			}
			matched, _ := evalCELFailClosed(rule.WhenProg, buildCELVars(wf, facts, p, cmp.Or(p.At, time.Now())))
			return matched
		})
	}
}

// decideRules decides ev and passes over the matched rules that leave reports.
func decideRules(wf *CompiledWorkflow, facts Facts, ev Event, leave func(CompiledRule) bool) ([]Effect, []RuleTrace) {
	if wf == nil {
		return nil, nil
	}
	if ev.Environment != "" && facts.Task.ID != "" {
		if env, ok := wf.Definition.Factory.Environments[ev.Environment]; ok {
			for _, k := range slices.Sorted(maps.Keys(env.Scope)) {
				if got, want := facts.Task.Fields[k], env.Scope[k]; got != want {
					return nil, []RuleTrace{{RuleID: "env:scope", Matched: false,
						Reason: fmt.Sprintf("environment %q scope %s=%q does not match task %q", ev.Environment, k, want, got)}}
				}
			}
		}
	}
	now := ev.At
	if now.IsZero() {
		now = time.Now()
	}
	startsOnly := outcomeApplied(ev)
	vars := buildCELVars(wf, facts, ev, now)

	var effects []Effect
	var traces []RuleTrace
	seenKeys := map[string]bool{}

	for _, rule := range wf.Rules {
		if len(rule.On) > 0 && !rule.On[ev.Kind] {
			continue
		}
		if len(rule.Environments) > 0 && ev.Environment != "" && !rule.Environments[ev.Environment] {
			continue
		}
		if len(rule.Filters) > 0 && !MatchFilters(wf, rule.Filters, ev, facts) {
			traces = append(traces, RuleTrace{RuleID: rule.ID, Matched: false, Reason: "filters did not match"})
			continue
		}
		matched, reason := evalCELFailClosed(rule.WhenProg, vars)
		if matched && leave != nil && leave(rule) {
			matched, reason = false, "left to the surface"
		}
		traces = append(traces, RuleTrace{RuleID: rule.ID, Matched: matched, Reason: reason})
		if !matched {
			continue
		}
		for _, cef := range rule.Do {
			eff := instantiateEffect(wf, cef, facts, ev)
			if startsOnly && eff.Kind != EffectRunStart {
				continue
			}
			if eff.Kind == EffectRunStart {
				if kind, reason, exceeded := checkRunLimits(wf, facts, eff); exceeded {
					traces = append(traces, RuleTrace{RuleID: "limit:" + kind, Matched: true, Reason: reason})
					for _, limitEff := range limitEffects(wf, facts, ev, kind, reason) {
						if !seenKeys[limitEff.Key] {
							seenKeys[limitEff.Key] = true
							effects = append(effects, limitEff)
						}
					}
					continue
				}
			}
			if seenKeys[eff.Key] {
				continue
			}
			seenKeys[eff.Key] = true
			effects = append(effects, eff)
		}
	}

	return orderEffects(wf, effects), traces
}

// IsFinalStage reports whether stage is declared as a final stage in wf.
func (wf *CompiledWorkflow) IsFinalStage(stage string) bool {
	if wf == nil {
		return false
	}
	s, ok := wf.Stages[stage]
	return ok && s.Kind == StageFinal
}

func evalCELFailClosed(prg cel.Program, vars map[string]any) (bool, string) {
	if prg == nil {
		return true, ""
	}
	val, _, err := prg.Eval(vars)
	if err != nil {
		return false, "cel error (fail-closed): " + err.Error()
	}
	b, ok := val.Value().(bool)
	if !ok {
		return false, "cel non-bool result (fail-closed)"
	}
	return b, ""
}
