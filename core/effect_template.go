package core

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

// checkEffects rejects an effect kind that neither the engine, a domain's EffectSpec nor an effects: plugin's kinds declares.
func (c *compiler) checkEffects() error {
	if c.reg == nil {
		return nil
	}
	declared := map[string]bool{}
	for _, k := range c.reg.ListEffectKinds() {
		declared[k] = true
	}
	for _, ep := range c.def.Factory.Effects {
		for _, k := range ep.Kinds {
			declared[k] = true
		}
	}
	names := slices.Sorted(maps.Keys(declared))
	var errs []error
	check := func(what string, effects []CompiledEffect) {
		for _, ef := range effects {
			if !declared[ef.Kind] {
				errs = append(errs, fmt.Errorf("%s: unknown effect %q%s", what, ef.Kind, suggestName(ef.Kind, names)))
			}
		}
	}
	for _, r := range c.cw.Rules {
		check(fmt.Sprintf("rule %q", r.ID), r.Do)
	}
	check("limits.on_exceeded", c.cw.limitEffects)
	return errors.Join(errs...)
}

// compileEffects parses the concise YAML map form, e.g. `- stage.set: approved` or `- review.put: { verdict: approve, expect: { head: $pr.head } }`.
func compileEffects(raw []map[string]any) ([]CompiledEffect, error) {
	out := make([]CompiledEffect, 0, len(raw))
	for _, entry := range raw {
		if len(entry) == 0 {
			continue
		}
		ef, err := compileEffect(entry)
		if err != nil {
			return nil, err
		}
		out = append(out, ef)
	}
	return out, nil
}

func compileEffect(entry map[string]any) (CompiledEffect, error) {
	if _, ok := entry["on"]; ok {
		if _, ok := entry["target"]; ok {
			return CompiledEffect{}, fmt.Errorf("effect entry sets both %q and %q; use one", "on", "target")
		}
	}
	var kind string
	for _, k := range slices.Sorted(maps.Keys(entry)) {
		if k == "on" || k == "target" {
			continue
		}
		if kind != "" {
			return CompiledEffect{}, fmt.Errorf("effect entry has multiple kinds (%q and %q)", kind, k)
		}
		kind = k
	}
	if kind == "" {
		return CompiledEffect{}, fmt.Errorf("effect entry missing effect kind")
	}
	ef := CompiledEffect{Kind: kind, Args: map[string]any{}, Expect: map[string]any{}}
	for _, k := range []string{"on", "target"} {
		if s, ok := entry[k].(string); ok {
			ef.Target = s
		}
	}
	fillEffectArgs(&ef, entry[kind])
	return ef, nil
}

// fillEffectArgs distributes the value of an effect entry into Args, Expect and Target.
func fillEffectArgs(ef *CompiledEffect, val any) {
	switch typed := val.(type) {
	case nil:
	case map[string]any:
		for _, ak := range slices.Sorted(maps.Keys(typed)) {
			av := typed[ak]
			switch ak {
			case "expect":
				if em, ok := av.(map[string]any); ok {
					ef.Expect = em
				}
			case "on", "target":
				if s, ok := av.(string); ok {
					ef.Target = s
				}
			default:
				ef.Args[ak] = av
			}
		}
	default:
		ef.Args["value"] = typed
	}
}
