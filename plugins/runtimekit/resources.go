package runtimekit

import (
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// SectionResources is the factory.yaml top-level key for named compute resource profiles.
const SectionResources = "resources"

// ResourceProfile declares a named compute resource tier (for example "small" or "heavy"). Every
// key is a binding for the surface or executor type of the same name (for example "air" or "pod"),
// which decodes it with DecodeBinding.
type ResourceProfile struct {
	Bindings map[string]any `yaml:",inline" json:"bindings,omitempty"`
}

// DecodeBinding unmarshals the binding under key into dst via YAML. It reports false when the
// profile has no such binding.
func (rp ResourceProfile) DecodeBinding(key string, dst any) (bool, error) {
	v, ok := rp.Bindings[key]
	if !ok || v == nil {
		return false, nil
	}
	if err := decodeValue(v, dst); err != nil {
		return true, fmt.Errorf("resource binding %q: %w", key, err)
	}
	return true, nil
}

// ResourceProfileOf resolves the resource profile for envName: environments.<env>.resources,
// falling back to defaults.resources. It returns ok=false when neither sets one, and an error
// when the named profile is not declared under resources.
func ResourceProfileOf(def core.Definition, envName string) (name string, profile ResourceProfile, ok bool, err error) {
	d := Config(def)
	if env, exists := def.Factory.Environments[envName]; exists {
		ec, err := EnvironmentRuntime(env)
		if err != nil {
			return "", ResourceProfile{}, false, fmt.Errorf("environment %q: %w", envName, err)
		}
		name = ec.Resources
	}
	if name == "" {
		name = d.Defaults.Resources
	}
	if name == "" {
		return "", ResourceProfile{}, false, nil
	}
	profile, exists := d.Resources[name]
	if !exists {
		return name, ResourceProfile{}, false, fmt.Errorf("unknown resource profile %q", name)
	}
	return name, profile, true, nil
}
