package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Verdict says how a surface serves a trigger or an effect.
type Verdict string

const (
	// VerdictNative: the surface itself fires the trigger or applies the effect.
	VerdictNative Verdict = "native"
	// VerdictBridged: the surface cannot fire the trigger itself, but a periodic pass finds it by probing facts.
	VerdictBridged Verdict = "bridged"
	// VerdictUnsupported: nothing on the surface serves it. ValidateAgainstRegistry turns it into an error.
	VerdictUnsupported Verdict = "unsupported"
)

// Placement parts.
const (
	PartTrigger = "trigger"
	PartEffect  = "effect"
)

// Placement is the verdict of one surface for one trigger kind or effect kind of one node (or rule) in one environment.
type Placement struct {
	Node        string  `json:"node"` // a node name, "rule:<id>" for a workflow rule
	Environment string  `json:"environment"`
	Part        string  `json:"part"`
	Kind        string  `json:"kind"`
	Verdict     Verdict `json:"verdict"`
	Detail      string  `json:"detail,omitempty"`
}

// PlacementSurface is the optional interface of a surface that can say which triggers it serves.
// Place returns one Placement per element of TriggerSites with the verdict set. A surface without
// it serves every trigger natively. Effects are placed by core from SupportedEffects.
type PlacementSurface interface {
	Place(cw *CompiledWorkflow) []Placement
}

// TriggerSites lists every kind a node's start rules or a workflow rule listens to, once per
// environment, without a verdict. A node lists a kind through `on:`, `after:` (run.finished),
// `schedule:` (schedule.tick) or `webhook:` (webhook).
func TriggerSites(cw *CompiledWorkflow) []Placement {
	var out []Placement
	seen := map[Placement]bool{}
	for _, r := range cw.Rules {
		owner := r.Node
		switch {
		case owner != "" && strings.HasPrefix(r.ID, "node:"+owner+":start"):
		case r.Authored:
			owner = "rule:" + r.ID
		default:
			continue
		}
		for _, env := range ruleEnvironments(cw, r) {
			for _, kind := range slices.Sorted(maps.Keys(r.On)) {
				p := Placement{Node: owner, Environment: env, Part: PartTrigger, Kind: kind}
				if !seen[p] {
					seen[p] = true
					out = append(out, p)
				}
			}
		}
	}
	return out
}

func ruleEnvironments(cw *CompiledWorkflow, r CompiledRule) []string {
	if len(r.Environments) > 0 {
		return slices.Sorted(maps.Keys(r.Environments))
	}
	return slices.Sorted(maps.Keys(cw.Definition.Factory.Environments))
}

// NativePlacements returns TriggerSites with every verdict native.
func NativePlacements(cw *CompiledWorkflow, detail string) []Placement {
	out := TriggerSites(cw)
	for i := range out {
		out[i].Verdict, out[i].Detail = VerdictNative, detail
	}
	return out
}

// TriggerPlacements asks surf where each trigger of cw runs; a surface without PlacementSurface serves all natively.
func TriggerPlacements(cw *CompiledWorkflow, surf Surface) []Placement {
	if ps, ok := surf.(PlacementSurface); ok {
		return ps.Place(cw)
	}
	return NativePlacements(cw, "")
}

// placeSurface places the triggers (by the surface) and the effects (by SupportedEffects) of cw.
func placeSurface(cw *CompiledWorkflow, surf Surface, pluginKinds map[string]bool) []Placement {
	out := TriggerPlacements(cw, surf)
	return append(out, effectPlacements(cw, toSet(surf.SupportedEffects()), pluginKinds)...)
}

// BridgedProbes builds the wake events a periodic pass sends for one task so that the triggers a
// surface bridges still fire: for each node whose placement in env is bridged, the node's own probe
// events of the bridged kinds, and for each workflow rule one plain probe per kind. The pass sends
// schedule.tick to every task, so an owner that lists it needs no probe. An event is a wake hint:
// guards read fresh facts.
func BridgedProbes(cw *CompiledWorkflow, ps []Placement, env string, ref TaskRef, stage string) []Event {
	kinds := map[string]map[string]bool{} // owner -> bridged kinds
	ticked := map[string]bool{}           // owners the schedule.tick of the pass already reaches
	for _, p := range ps {
		if p.Part != PartTrigger || p.Verdict != VerdictBridged || p.Environment != env {
			continue
		}
		if p.Kind == EventScheduleTick {
			ticked[p.Node] = true
			continue
		}
		if kinds[p.Node] == nil {
			kinds[p.Node] = map[string]bool{}
		}
		kinds[p.Node][p.Kind] = true
	}
	var out []Event
	seen := map[string]bool{}
	add := func(ev Event) {
		if !seen[ev.Key] {
			seen[ev.Key] = true
			out = append(out, ev)
		}
	}
	for _, owner := range slices.Sorted(maps.Keys(kinds)) {
		if ticked[owner] {
			continue
		}
		if rule, ok := strings.CutPrefix(owner, "rule:"); ok {
			for _, ev := range ProbeEvents(cw, env, ref, stage, "rule:"+rule, slices.Sorted(maps.Keys(kinds[owner]))...) {
				add(ev)
			}
			continue
		}
		for _, ev := range NodeProbeEvents(cw, env, ref, stage, owner) {
			if kinds[owner][ev.Kind] {
				add(ev)
			}
		}
	}
	return out
}

// effectPlacements places the effect kinds of every node outcome and workflow rule. A surface that
// lists no supported effects accepts all; an effect plugin that declares a kind in its config serves it.
func effectPlacements(cw *CompiledWorkflow, supported, pluginKinds map[string]bool) []Placement {
	var out []Placement
	seen := map[Placement]bool{}
	place := func(owner, env, kind string) {
		p := Placement{Node: owner, Environment: env, Part: PartEffect, Kind: kind, Verdict: VerdictNative}
		if len(supported) > 0 && !supported[kind] && !pluginKinds[kind] {
			p.Verdict = VerdictUnsupported
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	covered := map[string]bool{}
	for _, r := range cw.Rules {
		owner := r.Node
		if owner == "" {
			if !r.Authored {
				continue
			}
			owner = "rule:" + r.ID
		}
		for _, env := range ruleEnvironments(cw, r) {
			for _, e := range r.Do {
				covered[e.Kind] = true
				place(owner, env, e.Kind)
			}
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(cw.EffectKinds)) {
		if !covered[kind] {
			place("(workflow)", "", kind)
		}
	}
	return out
}

// placementErrors turns every unsupported placement into an error, one per node, part and kind.
func placementErrors(ps []Placement, surfaceName string) []error {
	type key struct{ node, part, kind, detail string }
	envs := map[key][]string{}
	var order []key
	for _, p := range ps {
		if p.Verdict != VerdictUnsupported {
			continue
		}
		k := key{p.Node, p.Part, p.Kind, p.Detail}
		if _, ok := envs[k]; !ok {
			order, envs[k] = append(order, k), nil
		}
		if p.Environment != "" {
			envs[k] = append(envs[k], p.Environment)
		}
	}
	var errs []error
	for _, k := range order {
		where := fmt.Sprintf("node %q", k.node)
		if strings.HasPrefix(k.node, "rule:") {
			where = fmt.Sprintf("rule %q", strings.TrimPrefix(k.node, "rule:"))
		}
		if e := envs[k]; len(e) > 0 {
			where += fmt.Sprintf(" (environment %s)", strings.Join(e, ", "))
		}
		if k.part == PartEffect {
			errs = append(errs, fmt.Errorf("%s: effect %q is not supported on surface %q; fix: use a surface that supports it, or declare the kind in the `kinds` of an effect plugin", where, k.kind, surfaceName))
			continue
		}
		errs = append(errs, fmt.Errorf("%s: event %q is not supported on surface %q (%s); fix: add a native trigger mapper for it, make the kind pollable so the reconcile pass can probe it, or add schedule.tick to the node's on:", where, k.kind, surfaceName, k.detail))
	}
	return errs
}
