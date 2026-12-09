package core

import (
	"fmt"
	"maps"
	"reflect"
	"strings"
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
func Decide(wf *CompiledWorkflow, facts Facts, ev Event) ([]Effect, []RuleTrace) {
	if wf == nil {
		return nil, nil
	}
	now := ev.At
	if now.IsZero() {
		now = time.Now()
	}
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
		traces = append(traces, RuleTrace{RuleID: rule.ID, Matched: matched, Reason: reason})
		if !matched {
			continue
		}
		for _, cef := range rule.Do {
			eff := instantiateEffect(wf, cef, facts, ev)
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

	// 2. Working stage: check completion evidence first, then timeout -> run.lost.
	if stage.Kind == StageWorking {
		if stage.EvidenceProg != nil {
			if ok, _ := evalCELFailClosed(stage.EvidenceProg, vars); ok && stage.NextOnEvidence != "" {
				return []Effect{{
					Key:    EffectKey(EffectStageSet, facts.Task.Tracker, facts.Task.ID, stage.NextOnEvidence),
					Kind:   EffectStageSet,
					Target: Ref{Kind: "task", Env: envName, Tracker: facts.Task.Tracker, ID: facts.Task.ID},
					Args:   map[string]any{"value": stage.NextOnEvidence},
				}}, []RuleTrace{{RuleID: "reconcile:evidence:" + stage.Name, Matched: true}}
			}
		}
		if !facts.Task.StageSince.IsZero() && now.Sub(facts.Task.StageSince) >= stage.Timeout {
			lostEv := Event{
				Key:         EffectKey("run.lost", envName, facts.Task.Tracker, facts.Task.ID, stage.Name, fmt.Sprintf("%d", facts.Task.StageAttempts)),
				Kind:        EventRunLost,
				Environment: envName,
				Task:        ev.Task,
				Data:        map[string]any{"stage": stage.Name, "node": stage.OwnerNode},
				At:          now,
			}
			effs, traces := Decide(wf, facts, lostEv)
			if len(effs) > 0 {
				return effs, traces
			}
			retryEv := Event{
				Key:         EffectKey("reconcile.retry", envName, facts.Task.Tracker, facts.Task.ID, stage.Name, fmt.Sprintf("%d", facts.Task.StageAttempts)),
				Kind:        EventStageChanged,
				Environment: envName,
				Task:        ev.Task,
				Data:        map[string]any{"stage": stage.Name, "retry": true},
				At:          now,
			}
			return Decide(wf, facts, retryEv)
		}
	}

	// 3. Waiting stage: evaluate exit condition, and if met, run Decide with wake event(s).
	if stage.Kind == StageWaiting && stage.WaitProg != nil {
		if ok, _ := evalCELFailClosed(stage.WaitProg, vars); ok {
			wakeKinds := wf.WaitWakeEvents
			if len(wakeKinds) == 0 {
				wakeKinds = []string{EventStageChanged}
			}
			for _, kind := range wakeKinds {
				wakeEv := Event{
					Key:         EffectKey("reconcile.wake", envName, facts.Task.Tracker, facts.Task.ID, stage.Name),
					Kind:        kind,
					Environment: envName,
					Task:        ev.Task,
					Data:        map[string]any{"stage": stage.Name},
					At:          now,
				}
				effs, traces := Decide(wf, facts, wakeEv)
				if len(effs) > 0 {
					return effs, traces
				}
			}
		}
	}

	// 4. General schedule tick rules.
	return Decide(wf, facts, ev)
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

func toFactValue(v any) any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	if (rv.Kind() == reflect.Ptr || rv.Kind() == reflect.Interface || rv.Kind() == reflect.Map) && rv.IsNil() {
		return nil
	}
	if fm, ok := v.(FactMap); ok {
		return fm.ToFactMap()
	}
	return v
}

func taskToMap(t TaskFacts) map[string]any {
	fields := t.Fields
	if fields == nil {
		fields = map[string]string{}
	}
	m := make(map[string]any, len(t.Data)+8)
	maps.Copy(m, t.Data)
	m["id"] = t.ID
	m["tracker"] = t.Tracker
	m["title"] = t.Title
	m["stage"] = t.Stage
	m["fields"] = fields
	m["stage_attempts"] = int64(t.StageAttempts)
	m["closed"] = t.Closed
	m["url"] = t.URL
	return m
}

func runToMap(r *RunFacts) map[string]any {
	m := map[string]any{
		"active_run_id": "",
		"node":          "",
		"outcome":       "",
		"note":          "",
		"fix_rounds":    int64(0),
		"agent_runs":    int64(0),
		"cost_usd":      float64(0),
	}
	if r == nil {
		return m
	}
	maps.Copy(m, r.Data)
	m["active_run_id"] = r.ActiveRunID
	m["node"] = r.Node
	m["outcome"] = r.Outcome
	m["note"] = r.Note
	m["fix_rounds"] = int64(r.FixRounds)
	m["agent_runs"] = int64(r.AgentRuns)
	m["cost_usd"] = r.CostUSD
	return m
}

func envToMap(e EnvFacts) map[string]any {
	m := make(map[string]any, len(e.Data)+2)
	maps.Copy(m, e.Data)
	m["name"] = e.Name
	m["write_repo"] = e.WriteRepo
	return m
}

func eventToMap(ev Event) map[string]any {
	m := map[string]any{
		"node":         "",
		"outcome":      "",
		"launch_stage": "",
	}
	maps.Copy(m, ev.Data)
	m["key"] = ev.Key
	m["kind"] = ev.Kind
	m["environment"] = ev.Environment
	return m
}

func buildCELVars(wf *CompiledWorkflow, facts Facts, ev Event, now time.Time) map[string]any {
	extras := facts.Extras
	if extras == nil {
		extras = map[string]any{}
	}

	var ageMin float64
	if !facts.Task.StageSince.IsZero() {
		ageMin = now.Sub(facts.Task.StageSince).Minutes()
	}

	vars := map[string]any{
		"task":              taskToMap(facts.Task),
		"run":               runToMap(facts.Run),
		"env":               envToMap(facts.Env),
		"event":             eventToMap(ev),
		"extras":            extras,
		"stage_age_minutes": ageMin,
	}
	for _, ns := range wf.FactNamespaces {
		vars[ns] = toFactValue(facts.Namespaces[ns])
	}
	for _, fn := range wf.CELVarProviders {
		maps.Copy(vars, fn(facts))
	}
	return vars
}

func instantiateEffect(wf *CompiledWorkflow, cef CompiledEffect, facts Facts, ev Event) Effect {
	args := resolveMap(wf, cef.Args, facts, ev)
	expect := resolveMap(wf, cef.Expect, facts, ev)

	target := resolveTarget(wf, cef, facts, ev)
	eff := Effect{
		Kind:   cef.Kind,
		Target: target,
		Args:   args,
		Expect: expect,
	}
	eff.Key = naturalKey(wf, eff, facts, ev)
	return eff
}

func resolveTarget(wf *CompiledWorkflow, cef CompiledEffect, facts Facts, ev Event) Ref {
	spec, hasSpec := wf.EffectSpecs[cef.Kind]
	tKind := cef.Target
	if tKind == "" {
		if hasSpec && spec.DefaultTarget != "" {
			tKind = spec.DefaultTarget
		} else if cef.Kind == EffectRunStart || cef.Kind == EffectRunCancel {
			tKind = "env"
		} else {
			tKind = "task"
		}
	}
	ref := Ref{
		Kind:    tKind,
		Env:     ev.Environment,
		Tracker: facts.Task.Tracker,
		ID:      facts.Task.ID,
	}
	if tKind == "env" && ev.Environment != "" {
		ref.ID = ev.Environment
	}
	if tr := wf.TargetResolvers[ref.Kind]; tr != nil {
		ref = tr(ref, facts, ev)
	}
	if hasSpec && spec.ResolveTarget != nil {
		ref = spec.ResolveTarget(ref, facts, ev)
	}
	return ref
}

func naturalKey(wf *CompiledWorkflow, eff Effect, facts Facts, ev Event) string {
	valStr := ""
	if eff.Args["value"] != nil {
		valStr = fmt.Sprintf("%v", eff.Args["value"])
	}
	switch eff.Kind {
	case EffectStageSet:
		return EffectKey(eff.Kind, eff.Target.Tracker, eff.Target.ID, valStr)
	case EffectRunStart:
		node := fmt.Sprintf("%v", eff.Args["node"])
		if facts.Task.ID == "" {
			return EffectKey(eff.Kind, ev.Environment, node, ev.Key)
		}
		parts := []string{eff.Kind, ev.Environment, facts.Task.Tracker, facts.Task.ID, node}
		for _, fn := range wf.RunKeyFuncs {
			if tok := fn(facts); tok != "" {
				parts = append(parts, tok)
			}
		}
		parts = append(parts, fmt.Sprintf("%d", facts.Task.StageAttempts))
		return EffectKey(parts...)
	}
	if spec, ok := wf.EffectSpecs[eff.Kind]; ok && spec.NaturalKey != nil {
		return spec.NaturalKey(eff, facts, ev)
	}
	return EffectKey(eff.Kind, eff.Target.Kind, eff.Target.Tracker, eff.Target.ID, valStr, ev.Key)
}

func resolveMap(wf *CompiledWorkflow, in map[string]any, facts Facts, ev Event) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = resolveValue(wf, v, facts, ev)
	}
	return out
}

func resolveValue(wf *CompiledWorkflow, v any, facts Facts, ev Event) any {
	switch tv := v.(type) {
	case string:
		if !strings.HasPrefix(tv, "$") {
			return tv
		}
		return lookupVar(wf, tv[1:], facts, ev)
	case map[string]any:
		return resolveMap(wf, tv, facts, ev)
	case []any:
		cp := make([]any, len(tv))
		for i, item := range tv {
			cp[i] = resolveValue(wf, item, facts, ev)
		}
		return cp
	default:
		return v
	}
}

func lookupVar(wf *CompiledWorkflow, path string, facts Facts, ev Event) any {
	val, known := lookupFactPath(wf, path, facts, ev)
	if !known {
		return "$" + path
	}
	return val
}

func hasFactNamespace(wf *CompiledWorkflow, root string) bool {
	if wf == nil {
		return false
	}
	for _, ns := range wf.FactNamespaces {
		if ns == root {
			return true
		}
	}
	return false
}

// lookupFactPath resolves a dotted variable path against task, run, env, event, extras, or registered
// plugin Namespaces. It returns (value, true) when the root namespace is known (returning "" for nil
// or missing leaf fields) and (nil, false) when the root namespace is unknown.
func lookupFactPath(wf *CompiledWorkflow, path string, facts Facts, ev Event) (any, bool) {
	root, rest, hasRest := strings.Cut(path, ".")
	var cur any
	switch root {
	case "task":
		cur = taskToMap(facts.Task)
	case "run":
		cur = runToMap(facts.Run)
	case "env":
		cur = envToMap(facts.Env)
	case "event":
		cur = eventToMap(ev)
	case "extras":
		cur = facts.Extras
	default:
		if facts.Namespaces != nil {
			if ns, ok := facts.Namespaces[root]; ok {
				cur = toFactValue(ns)
				break
			}
		}
		if hasFactNamespace(wf, root) {
			return "", true
		}
		return nil, false
	}
	if !hasRest {
		if cur == nil {
			return "", true
		}
		return cur, true
	}
	for _, seg := range strings.Split(rest, ".") {
		if cur == nil {
			return "", true
		}
		switch m := cur.(type) {
		case map[string]any:
			v, ok := m[seg]
			if !ok || v == nil {
				return "", true
			}
			cur = toFactValue(v)
		case map[string]string:
			return m[seg], true
		default:
			return "", true
		}
	}
	if cur == nil {
		return "", true
	}
	return cur, true
}

// orderEffects places non-commit effects first and CommitLast effects (including stage.set) strictly last.
func orderEffects(wf *CompiledWorkflow, in []Effect) []Effect {
	if len(in) <= 1 {
		return in
	}
	var head, tail []Effect
	for _, ef := range in {
		if ef.Kind == EffectStageSet || (wf != nil && wf.EffectSpecs[ef.Kind].CommitLast) {
			tail = append(tail, ef)
		} else {
			head = append(head, ef)
		}
	}
	return append(head, tail...)
}
