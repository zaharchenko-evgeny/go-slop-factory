package core

import (
	"fmt"
)

// ValidateAgainstRegistry performs load-time checks (R3, R18, R19): providers, effects, environments, the surface, and plugin hooks.
func ValidateAgainstRegistry(cw *CompiledWorkflow, reg *Registry, surfaceName string) []error {
	_, errs := ValidateWithPlacement(cw, reg, surfaceName)
	return errs
}

// ValidateWithPlacement is ValidateAgainstRegistry that also returns the placement of every trigger
// and effect on the surface (nil when no surface is selected). An unsupported placement is an error.
func ValidateWithPlacement(cw *CompiledWorkflow, reg *Registry, surfaceName string) ([]Placement, []error) {
	fc := cw.Definition.Factory
	errs := checkProviders(fc, reg)
	pluginKinds, effErrs := checkEffectPlugins(fc, reg)
	errs = append(errs, effErrs...)
	errs = append(errs, checkEnvironments(fc)...)
	if surfaceName == "" {
		surfaceName = fc.Surface
	}
	var placements []Placement
	if surfaceName != "" {
		var surfErrs []error
		placements, surfErrs = checkSurface(cw, reg, surfaceName, pluginKinds)
		errs = append(errs, surfErrs...)
	}
	for _, hook := range reg.validateHooks() {
		errs = append(errs, hook(cw, reg, surfaceName)...)
	}
	return placements, errs
}

// checkProviders reports trackers whose adapter is not registered.
func checkProviders(fc FactoryConfig, reg *Registry) []error {
	var errs []error
	for name, tc := range fc.Trackers {
		if !reg.HasTracker(tc.Adapter) {
			errs = append(errs, fmt.Errorf("tracker %q: unknown adapter %q", name, tc.Adapter))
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
	}
	return errs
}

// checkSurface validates the surface config, its journal and run_stats names, and places the triggers and effects on it.
func checkSurface(cw *CompiledWorkflow, reg *Registry, surfaceName string, pluginKinds map[string]bool) ([]Placement, []error) {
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
		return nil, errs
	}
	surf, err := reg.NewSurface(surfaceName, sc)
	if err != nil {
		return nil, append(errs, err)
	}
	placements := placeSurface(cw, surf, pluginKinds)
	return placements, append(errs, placementErrors(placements, surfaceName)...)
}
