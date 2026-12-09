package agents

import (
	"fmt"
	"maps"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// domain contributes the harness check to core.ValidateAgainstRegistry.
func domain() core.Domain {
	return core.Domain{Name: "agents", Validate: checkHarnesses}
}

// checkHarnesses reports agents whose harness, or the default harness, is not registered.
func checkHarnesses(cw *core.CompiledWorkflow, reg *core.Registry, _ string) []error {
	rk := runtimekit.Config(cw.Definition)
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(rk.Agents)) {
		ag := rk.Agents[name]
		if ag.Harness == runtimekit.HarnessHuman {
			continue
		}
		h := ag.Harness
		if h == "" {
			h = rk.Defaults.Harness
		}
		if h == "" {
			continue
		}
		if _, ok := runtimekit.LookupAgent(reg, h); !ok {
			errs = append(errs, fmt.Errorf("agent %q: unknown harness %q", name, h))
		}
	}
	return errs
}
