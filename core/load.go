package core

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// LoadDefinition reads factory.yaml and workflow.yaml from dir and records BaseDir
// on provider configs so plugins can resolve their own relative paths. It adds no tracker:
// the host supplies the default for a definition without one.
func LoadDefinition(dir string) (Definition, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Definition{}, fmt.Errorf("resolve definition dir: %w", err)
	}
	fBytes, err := os.ReadFile(filepath.Join(abs, "factory.yaml"))
	if err != nil {
		return Definition{}, fmt.Errorf("read factory.yaml: %w", err)
	}
	var fc FactoryConfig
	if err := yaml.Unmarshal(fBytes, &fc); err != nil {
		return Definition{}, fmt.Errorf("parse factory.yaml: %w", err)
	}
	if strings.TrimSpace(fc.Name) == "" {
		return Definition{}, fmt.Errorf("factory.yaml: name is required")
	}
	for name, tc := range fc.Trackers {
		tc.BaseDir = abs
		fc.Trackers[name] = tc
	}
	wBytes, err := os.ReadFile(filepath.Join(abs, "workflow.yaml"))
	if err != nil {
		return Definition{}, fmt.Errorf("read workflow.yaml: %w", err)
	}
	var wc WorkflowConfig
	if err := yaml.Unmarshal(wBytes, &wc); err != nil {
		return Definition{}, fmt.Errorf("parse workflow.yaml: %w", err)
	}
	return Definition{Dir: abs, Factory: fc, Workflow: wc}, nil
}
