package core

import (
	"fmt"
	"strings"
)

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
		attempt := fmt.Sprintf("%d", facts.Task.StageAttempts)
		if facts.Task.StageVisits > 1 {
			attempt = fmt.Sprintf("%d.%d", facts.Task.StageVisits, facts.Task.StageAttempts)
		}
		parts = append(parts, attempt)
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
