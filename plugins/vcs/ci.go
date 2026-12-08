package vcs

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

// CI modes of an environment, exposed to rules as pr.ci_mode.
const (
	CIModeChecks   = "checks"
	CIModeWorkflow = "workflow"
	CIModeNone     = "none"
)

// CISpec is the `ci` key of an environment: how its CI status is read.
type CISpec struct {
	Mode     string   `yaml:"mode,omitempty" json:"mode,omitempty"`
	Workflow string   `yaml:"workflow,omitempty" json:"workflow,omitempty"`
	Checks   []string `yaml:"checks,omitempty" json:"checks,omitempty"`
}

// CIMode returns ci.mode when set, else CIModeChecks when checks are listed, CIModeWorkflow when a
// workflow is set, and CIModeNone otherwise.
func CIMode(env core.EnvironmentSpec) (string, error) {
	var cfg struct {
		CI CISpec `yaml:"ci"`
	}
	if err := env.Decode(&cfg); err != nil {
		return "", err
	}
	switch {
	case cfg.CI.Mode != "":
		return cfg.CI.Mode, nil
	case len(cfg.CI.Checks) > 0:
		return CIModeChecks, nil
	case cfg.CI.Workflow != "":
		return CIModeWorkflow, nil
	}
	return CIModeNone, nil
}
