package pod

import (
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

var _ kubekit.ImagePublisher = (*Executor)(nil)

// ToolImage is env's tool image, built from image, and its reference under registry. ok is false
// without a registry or when env has no tools.
func (e *Executor) ToolImage(def core.Definition, env string) (common.ToolImageSpec, string, bool) {
	ws := runtimekit.WorkspaceSpec{
		FactoryName: def.Factory.Name, EnvironmentName: env,
		Tools: runtimekit.EnvTools(def, env), DefinitionDir: def.Dir,
	}
	spec := common.EnvToolImageSpec(ws, e.cfg.Image, e.cfg.Config, e.getenv)
	tag := common.ToolImageTag(spec)
	if e.cfg.Registry == "" || tag == "" {
		return spec, "", false
	}
	return spec, e.cfg.Registry + "/" + tag, true
}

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
