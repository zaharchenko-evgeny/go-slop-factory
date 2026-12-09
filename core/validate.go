package core

import (
	"fmt"
)

// ValidateAgainstRegistry performs load-time checks (R3, R18, R19): providers, roles, skills, MCPs, tools, isolation, effects, and plugin hooks.
func ValidateAgainstRegistry(cw *CompiledWorkflow, reg *Registry, surfaceName string) []error {
	fc := cw.Definition.Factory
	errs := checkProviders(fc, reg)
	pluginKinds, effErrs := checkEffectPlugins(fc, reg)
	errs = append(errs, effErrs...)
	errs = append(errs, checkEnvironments(fc)...)
	errs = append(errs, checkRoles(fc)...)
	errs = append(errs, checkAgents(fc, reg)...)
	if surfaceName == "" {
		surfaceName = fc.Surface
	}
	if surfaceName != "" {
		errs = append(errs, checkSurface(cw, reg, surfaceName, pluginKinds)...)
	}
	for _, hook := range reg.validateHooks() {
		errs = append(errs, hook(cw, reg, surfaceName)...)
	}
	return errs
}

// checkProviders reports trackers, executors and observers whose adapter is not registered.
func checkProviders(fc FactoryConfig, reg *Registry) []error {
	var errs []error
	for name, tc := range fc.Trackers {
		if !reg.HasTracker(tc.Adapter) {
			errs = append(errs, fmt.Errorf("tracker %q: unknown adapter %q", name, tc.Adapter))
		}
	}
	for name, ec := range fc.Executors {
		if !reg.HasExecutor(ec.Type) {
			errs = append(errs, fmt.Errorf("executor %q: unknown type %q", name, ec.Type))
		}
	}
	for _, obs := range fc.Observers {
		adapter := obs.EffectiveAdapter()
		if !reg.HasObserver(adapter) {
			errs = append(errs, fmt.Errorf("observer %q: unknown adapter %q", obs.Name, adapter))
		}
	}
	return errs
}

// checkEffectPlugins reports unknown effect adapters and returns the effect kinds the plugins declare in their config.
func checkEffectPlugins(fc FactoryConfig, reg *Registry) (map[string]bool, []error) {
	var errs []error
	kinds := map[string]bool{}
	for name, ep := range fc.Effects {
		adapter := ep.Adapter
		if adapter == "" {
			adapter = name
		}
		if !reg.HasEffectHandler(adapter) {
			errs = append(errs, fmt.Errorf("effect plugin %q: unknown adapter %q", name, adapter))
		}
		switch ks := ep.Config["kinds"].(type) {
		case []string:
			for _, k := range ks {
				kinds[k] = true
			}
		case []any:
			for _, k := range ks {
				if s, ok := k.(string); ok && s != "" {
					kinds[s] = true
				}
			}
		}
	}
	return kinds, errs
}

func checkEnvironments(fc FactoryConfig) []error {
	var errs []error
	for envName, env := range fc.Environments {
		if _, ok := fc.Trackers[env.Tracker]; env.Tracker != "" && !ok {
			errs = append(errs, fmt.Errorf("environment %q: unknown tracker %q", envName, env.Tracker))
		}
		for _, t := range env.Tools {
			if _, ok := fc.Tools[t]; !ok {
				errs = append(errs, fmt.Errorf("environment %q: unknown tool %q", envName, t))
			}
		}
		for _, r := range env.Roles {
			if _, ok := fc.Roles[r]; !ok {
				errs = append(errs, fmt.Errorf("environment %q: unknown standalone role %q", envName, r))
			}
		}
	}
	return errs
}

func checkRoles(fc FactoryConfig) []error {
	var errs []error
	for roleName, role := range fc.Roles {
		for _, sk := range role.Skills {
			if _, ok := fc.Skills[sk]; !ok {
				errs = append(errs, fmt.Errorf("role %q: unknown skill %q", roleName, sk))
			}
		}
		for _, m := range role.MCPs {
			if _, ok := fc.MCPs[m]; !ok {
				errs = append(errs, fmt.Errorf("role %q: unknown mcp %q", roleName, m))
			}
		}
		for _, t := range role.Tools {
			if _, ok := fc.Tools[t]; !ok {
				errs = append(errs, fmt.Errorf("role %q: unknown tool %q", roleName, t))
			}
		}
	}
	return errs
}

func checkAgents(fc FactoryConfig, reg *Registry) []error {
	var errs []error
	for agentName, ag := range fc.Agents {
		if ag.Harness == HarnessHuman {
			continue
		}
		if _, ok := fc.Roles[ag.Role]; ag.Role != "" && !ok {
			errs = append(errs, fmt.Errorf("agent %q: unknown role %q", agentName, ag.Role))
		}
		h := ag.Harness
		if h == "" {
			h = fc.Defaults.Harness
		}
		if h != "" {
			if _, ok := reg.Agent(h); !ok {
				errs = append(errs, fmt.Errorf("agent %q: unknown harness %q", agentName, h))
			}
		}
	}
	return errs
}

// checkSurface validates the surface config, its journal and run_stats names, the effects it supports and its executor isolation.
func checkSurface(cw *CompiledWorkflow, reg *Registry, surfaceName string, pluginKinds map[string]bool) []error {
	var errs []error
	sc, ok := cw.Definition.Factory.Surfaces[surfaceName]
	if !ok {
		if reg.HasSurface(surfaceName) {
			sc = SurfaceConfig{Type: surfaceName}
		} else {
			errs = append(errs, fmt.Errorf("unknown surface %q", surfaceName))
		}
	}
	if sc.Journal != "" && !reg.HasJournal(sc.Journal) {
		errs = append(errs, fmt.Errorf("surface %q: unknown journal %q", surfaceName, sc.Journal))
	}
	if sc.RunStats != "" && !reg.HasRunStats(sc.RunStats) {
		errs = append(errs, fmt.Errorf("surface %q: unknown run_stats provider %q", surfaceName, sc.RunStats))
	}
	if sc.Type == "" {
		return errs
	}
	surf, err := reg.NewSurface(surfaceName, sc)
	if err != nil {
		return append(errs, err)
	}
	errs = append(errs, checkSupportedEffects(cw, surf, surfaceName, pluginKinds)...)
	if es, ok := surf.(ExecutorSurface); ok {
		errs = append(errs, checkIsolation(cw, reg, es.ExecutorName(), es.DefaultExecutorType())...)
	}
	return errs
}

// checkSupportedEffects reports effect kinds the surface neither supports nor receives from an effect plugin.
func checkSupportedEffects(cw *CompiledWorkflow, surf Surface, surfaceName string, pluginKinds map[string]bool) []error {
	supported := toSet(surf.SupportedEffects())
	if len(supported) == 0 {
		return nil
	}
	var errs []error
	for kind := range cw.EffectKinds {
		if !supported[kind] && !pluginKinds[kind] {
			errs = append(errs, fmt.Errorf("effect %q is not supported on surface %q", kind, surfaceName))
		}
	}
	return errs
}

// checkIsolation reports nodes whose min_isolation is above the caps of the surface's executor.
func checkIsolation(cw *CompiledWorkflow, reg *Registry, exName, defaultType string) []error {
	var ec ExecutorConfig
	switch {
	case exName != "":
		var ok bool
		if ec, ok = cw.Definition.Factory.Executors[exName]; !ok {
			return nil
		}
	case defaultType != "" && reg.HasExecutor(defaultType):
		exName = defaultType
		ec = ExecutorConfig{Type: defaultType}
	default:
		return nil
	}
	ex, err := reg.NewExecutor(exName, ec)
	if err != nil {
		return nil
	}
	var errs []error
	capRank := IsolationRank(ex.Caps().Isolation)
	for nodeName, node := range cw.Definition.Workflow.Nodes {
		if node.MinIsolation != "" && IsolationRank(node.MinIsolation) > capRank {
			errs = append(errs, fmt.Errorf("node %q requires isolation %q, but executor %q provides %q",
				nodeName, node.MinIsolation, exName, ex.Caps().Isolation))
		}
	}
	return errs
}
