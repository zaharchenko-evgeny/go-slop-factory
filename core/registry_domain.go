package core

import (
	"maps"
	"slices"
	"sort"

	"cel.dev/cel-go/cel"
)

// RegisterDomain registers a domain kit. Its name, effect kinds, target kinds, precondition
// aliases and fact namespaces must be non-empty and unique across all domains; on a conflict
// nothing of d is registered. Domains are read in name order, so registration order never matters.
func (r *Registry) RegisterDomain(d Domain) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	n := len(r.conflicts)
	r.claimDomainNames(d)
	if len(r.conflicts) > n {
		return
	}
	r.domains[d.Name] = d
}

// claimDomainNames records a conflict for every name of d that is empty or owned by another domain; r.mu must be held.
func (r *Registry) claimDomainNames(d Domain) {
	if d.Name == "" {
		r.conflict("domain with empty name")
		return
	}
	if _, ok := r.domains[d.Name]; ok {
		r.conflict("domain %q already registered", d.Name)
		return
	}
	owners := map[string]map[string]string{}
	for _, o := range r.domains {
		for what, keys := range o.claims() {
			if owners[what] == nil {
				owners[what] = map[string]string{}
			}
			for _, k := range keys {
				owners[what][k] = o.Name
			}
		}
	}
	mine := d.claims()
	for _, what := range slices.Sorted(maps.Keys(mine)) {
		if owners[what] == nil {
			owners[what] = map[string]string{}
		}
		for _, key := range mine[what] {
			if key == "" {
				r.conflict("domain %q: %s with empty name", d.Name, what)
			} else if owner, ok := owners[what][key]; ok {
				r.conflict("domain %q: %s %q already registered by domain %q", d.Name, what, key, owner)
			} else {
				owners[what][key] = d.Name
			}
		}
	}
}

// claims lists the names d owns, by kind of name; each must be unique across domains.
func (d Domain) claims() map[string][]string {
	out := map[string][]string{
		"factory.yaml section": d.Sections,
		"node key":             d.NodeKeys,
		"target resolver":      slices.Sorted(maps.Keys(d.TargetResolvers)),
		"precondition alias":   slices.Sorted(maps.Keys(d.PreconditionAliases)),
		"fact namespace":       d.FactNamespaces,
	}
	for _, s := range d.Events {
		out["event kind"] = append(out["event kind"], s.Kind)
	}
	for _, s := range d.Effects {
		out["effect kind"] = append(out["effect kind"], s.Kind)
	}
	return out
}

// sortedDomains returns the registered domains in name order.
func (r *Registry) sortedDomains() []Domain {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Domain, 0, len(r.domains))
	for _, name := range keysOf(r.domains) {
		out = append(out, r.domains[name])
	}
	return out
}

func (r *Registry) effectSpecs() map[string]EffectSpec {
	out := map[string]EffectSpec{}
	for _, d := range r.sortedDomains() {
		for _, s := range d.Effects {
			out[s.Kind] = s
		}
	}
	return out
}

func (r *Registry) preconditionAliases() map[string]string {
	out := map[string]string{}
	for _, d := range r.sortedDomains() {
		maps.Copy(out, d.PreconditionAliases)
	}
	return out
}

func (r *Registry) factNamespaces() []string {
	out := []string{}
	for _, d := range r.sortedDomains() {
		out = append(out, d.FactNamespaces...)
	}
	sort.Strings(out)
	return out
}

func (r *Registry) celOptions() []cel.EnvOption {
	var out []cel.EnvOption
	for _, d := range r.sortedDomains() {
		out = append(out, d.CELOptions...)
	}
	return out
}

func (r *Registry) validateHooks() []ValidateHook {
	var out []ValidateHook
	for _, d := range r.sortedDomains() {
		if d.Validate != nil {
			out = append(out, d.Validate)
		}
	}
	return out
}

func (r *Registry) domainRules() []RawRule {
	var out []RawRule
	for _, d := range r.sortedDomains() {
		out = append(out, d.Rules...)
	}
	return out
}

// bindDomains copies the registered domains' Decide-time contributions into cw.
func (r *Registry) bindDomains(cw *CompiledWorkflow) {
	cw.EffectSpecs = r.effectSpecs()
	cw.EventSpecs = r.eventSpecs(cw.Definition)
	cw.PreconditionAliases = r.preconditionAliases()
	cw.FactNamespaces = r.factNamespaces()
	cw.ProbeKinds = []string{EventStageChanged}
	probeSeen := map[string]bool{EventStageChanged: true, EventScheduleTick: true}
	wakeSeen := map[string]bool{}
	for _, d := range r.sortedDomains() {
		maps.Copy(cw.TargetResolvers, d.TargetResolvers)
		if d.CELVars != nil {
			cw.CELVarProviders = append(cw.CELVarProviders, d.CELVars)
		}
		if d.Reconcile != nil {
			cw.ReconcileHooks = append(cw.ReconcileHooks, d.Reconcile)
		}
		if d.RunKey != nil {
			cw.RunKeyFuncs = append(cw.RunKeyFuncs, d.RunKey)
		}
		if d.Filter != nil {
			cw.FilterMatchers = append(cw.FilterMatchers, d.Filter)
		}
		for _, k := range d.ProbeKinds {
			if k != "" && !probeSeen[k] {
				probeSeen[k] = true
				cw.ProbeKinds = append(cw.ProbeKinds, k)
			}
		}
		for _, k := range d.WaitWakeEvents {
			if k != "" && !wakeSeen[k] {
				wakeSeen[k] = true
				cw.WaitWakeEvents = append(cw.WaitWakeEvents, k)
			}
		}
	}
	cw.ProbeKinds = append(cw.ProbeKinds, EventScheduleTick)
}

// ListEffectKinds returns sorted names of engine-built-in plus all domain-registered effect kinds.
func (r *Registry) ListEffectKinds() []string {
	seen := map[string]bool{
		EffectStageSet:  true,
		EffectRunStart:  true,
		EffectRunCancel: true,
	}
	for k := range r.effectSpecs() {
		seen[k] = true
	}
	return keysOf(seen)
}
