package vcs

import (
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// SectionVCS is the factory.yaml key that holds the named VCS providers.
const SectionVCS = "vcs"

// Providers decodes the vcs section of fc: provider name -> adapter config.
func Providers(fc core.FactoryConfig) (map[string]core.ProviderConfig, error) {
	var m map[string]core.ProviderConfig
	_, err := fc.Section(SectionVCS, &m)
	return m, err
}

func validateVCS(cw *core.CompiledWorkflow, reg *core.Registry, _ string) []error {
	var errs []error
	fc := cw.Definition.Factory
	providers, err := Providers(fc)
	if err != nil {
		errs = append(errs, err)
	}
	for name, vc := range providers {
		if !HasAdapter(reg, vc.Adapter) {
			errs = append(errs, fmt.Errorf("vcs %q: unknown adapter %q", name, vc.Adapter))
		}
		if _, err := ParseConfig(vc); err != nil {
			errs = append(errs, fmt.Errorf("vcs %q: invalid config: %w", name, err))
		}
	}
	errs = append(errs, validateBranchPatterns(cw.Definition)...)
	for envName, env := range fc.Environments {
		if _, err := CIMode(env); err != nil {
			errs = append(errs, fmt.Errorf("environment %q: invalid ci: %w", envName, err))
		}
		if env.VCS != "" {
			if _, ok := providers[env.VCS]; !ok {
				errs = append(errs, fmt.Errorf("environment %q: unknown vcs %q", envName, env.VCS))
			}
		}
	}
	return errs
}

// Provider returns the named provider of fc, or the zero value when it is unset or the section is invalid.
func Provider(fc core.FactoryConfig, name string) core.ProviderConfig {
	m, _ := Providers(fc)
	return m[name]
}
