package pod

import (
	"fmt"
	"maps"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Domain contributes pod-specific load-time checks (resource profile "pod" bindings and pod
// executor default resources) to core.ValidateAgainstRegistry.
func Domain() core.Domain {
	return core.Domain{Name: "executor-pod", Validate: validatePod}
}

func validatePod(cw *core.CompiledWorkflow, _ *core.Registry, _ string) []error {
	if cw == nil {
		return nil
	}
	d := runtimekit.Config(cw.Definition)
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(d.Resources)) {
		if _, _, err := kubekit.DecodePodResources(d.Resources[name]); err != nil {
			errs = append(errs, fmt.Errorf("resources.%s: %w", name, err))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(d.Executors)) {
		ec := d.Executors[name]
		if ec.Type != Type {
			continue
		}
		var c kubekit.PodConfig
		if err := ec.Decode(&c); err != nil {
			errs = append(errs, fmt.Errorf("executor %q: %w", name, err))
			continue
		}
		if err := c.Resources.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("executor %q resources: %w", name, err))
		}
	}
	return errs
}

// resourcesFor resolves the agent container resources for a run: the environment's resolved resource
// profile "pod" binding when set, else the executor's default resources.
func (e *Executor) resourcesFor(spec runtimekit.WorkspaceSpec) (*kubekit.ContainerResources, error) {
	if spec.Resolved != nil && spec.Resolved.Resources != nil {
		cr, ok, err := kubekit.DecodePodResources(*spec.Resolved.Resources)
		if err != nil {
			return nil, fmt.Errorf("environment %q: %w", spec.EnvironmentName, err)
		}
		if ok && !cr.IsEmpty() {
			return cr, nil
		}
	}
	if !e.cfg.Resources.IsEmpty() {
		return e.cfg.Resources, nil
	}
	return nil, nil
}
