package pod

import (
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// toolImage is the image `factory deploy` pushed for the run's environment, read from the definition
// ConfigMap, or "" for the base image: no registry, no tools, or no ConfigMap, as on a local
// surface, whose runs rely on the preflight.
func (e *Executor) toolImage(spec runtimekit.WorkspaceSpec) (string, error) {
	if e.cfg.Registry == "" || len(spec.Tools) == 0 || !e.mountsDefinition() {
		return "", nil
	}
	images, err := kubekit.ReadImages(e.definitionDir)
	if err != nil {
		return "", fmt.Errorf("executor %q: %w", e.name, err)
	}
	if ref := images[spec.EnvironmentName]; ref != "" {
		return ref, nil
	}
	return "", fmt.Errorf("executor %q: no tool image for environment %q in the definition ConfigMap: run factory deploy", e.name, spec.EnvironmentName)
}
