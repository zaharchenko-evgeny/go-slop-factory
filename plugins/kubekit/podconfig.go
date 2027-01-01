package kubekit

import (
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// PodConfig is the pod executor's executors.<name> block. The kubernetes surface reads it too, to
// check the pod contract and to name the tool images `factory deploy` pushes.
type PodConfig struct {
	common.Config   `yaml:",inline"`
	Namespace       string              `yaml:"namespace,omitempty"`
	Context         string              `yaml:"context,omitempty"`
	Image           string              `yaml:"image,omitempty"`
	Registry        string              `yaml:"registry,omitempty"`
	PodTemplate     string              `yaml:"pod_template,omitempty"`
	Container       string              `yaml:"container,omitempty"`
	Isolation       string              `yaml:"isolation,omitempty"`
	FactoryImage    string              `yaml:"factory_image,omitempty"`
	QueueTimeoutSec int                 `yaml:"queue_timeout,omitempty"`
	EvictAfterSec   int                 `yaml:"evict_after,omitempty"`
	NetworkEnforced bool                `yaml:"network_enforced,omitempty"`
	Resources       *ContainerResources `yaml:"resources,omitempty"`
}

// NormalizeRegistry trims registry's trailing slash and refuses a registry deploy cannot push to.
func (c *PodConfig) NormalizeRegistry() error {
	c.Registry = strings.TrimSuffix(c.Registry, "/")
	if strings.ContainsAny(c.Registry, " \t\r\n") {
		return fmt.Errorf("invalid registry %q", c.Registry)
	}
	if c.Registry != "" && c.Image == "" {
		return fmt.Errorf("registry needs image: factory deploy builds the tool images from it")
	}
	return nil
}

// ToolImage returns env's tool image, built from image, and the registry reference it is pushed
// to; ok is false without a registry or when env has no tools. The spec carries no engine binary:
// the deployer adds it.
func (c PodConfig) ToolImage(def core.Definition, env string, getenv func(string) string) (spec common.ToolImageSpec, ref string, ok bool) {
	ws := runtimekit.WorkspaceSpec{
		FactoryName: def.Factory.Name, EnvironmentName: env,
		Tools: runtimekit.EnvTools(def, env), DefinitionDir: def.Dir,
	}
	spec = common.EnvToolImageSpec(ws, c.Image, c.Config, getenv)
	tag := common.ToolImageTag(spec)
	if c.Registry == "" || tag == "" {
		return spec, "", false
	}
	return spec, c.Registry + "/" + tag, true
}
