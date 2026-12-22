package air

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func decodeAirResourceBinding(rp runtimekit.ResourceProfile) (string, bool, error) {
	var key string
	ok, err := rp.DecodeBinding(Type, &key)
	if err != nil {
		return "", ok, err
	}
	if !ok {
		return "", false, nil
	}
	if key == "" || strings.ContainsAny(key, " \t\r\n") {
		return "", true, fmt.Errorf("resource binding %q: invalid instanceTypeKey %q", Type, key)
	}
	return key, true, nil
}

// resolveInstanceType returns the Air instanceTypeKey for envName: environments.<env>.vm (legacy
// alias) or the "air" binding of environments.<env>.resources / defaults.resources. Setting both
// environments.<env>.vm and environments.<env>.resources is rejected.
func resolveInstanceType(def core.Definition, envName string) (string, error) {
	env := def.Factory.Environments[envName]
	var ext struct {
		VM string `yaml:"vm"`
	}
	if err := env.Decode(&ext); err != nil {
		return "", fmt.Errorf("environment %q: %w", envName, err)
	}
	ec, err := runtimekit.EnvironmentRuntime(env)
	if err != nil {
		return "", fmt.Errorf("environment %q: %w", envName, err)
	}
	if ext.VM != "" && ec.Resources != "" {
		return "", fmt.Errorf("environment %q: cannot set both vm and resources", envName)
	}
	if ext.VM != "" {
		if strings.ContainsAny(ext.VM, " \t\r\n") {
			return "", fmt.Errorf("environment %q: invalid vm %q", envName, ext.VM)
		}
		return ext.VM, nil
	}
	_, rp, ok, err := runtimekit.ResourceProfileOf(def, envName)
	if err != nil {
		return "", fmt.Errorf("environment %q: %w", envName, err)
	}
	if !ok {
		return "", nil
	}
	key, _, err := decodeAirResourceBinding(rp)
	if err != nil {
		return "", fmt.Errorf("environment %q: %w", envName, err)
	}
	return key, nil
}

func validateAirResources(def core.Definition) []error {
	var errs []error
	d := runtimekit.Config(def)
	for _, name := range slices.Sorted(maps.Keys(d.Resources)) {
		if _, _, err := decodeAirResourceBinding(d.Resources[name]); err != nil {
			errs = append(errs, fmt.Errorf("resources.%s: %w", name, err))
		}
	}
	for _, envName := range slices.Sorted(maps.Keys(def.Factory.Environments)) {
		if _, err := resolveInstanceType(def, envName); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}
