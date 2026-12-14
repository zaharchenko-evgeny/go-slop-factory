package core

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// SafeJoin resolves rel under dir and rejects paths that escape it.
func SafeJoin(dir, rel string) (string, error) {
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("path %q must be relative", rel)
	}
	p := filepath.Join(dir, rel)
	r, err := filepath.Rel(dir, p)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes %s", rel, dir)
	}
	return p, nil
}

// checkEnvironmentSetup refuses an environment setup that is not a script file in dir. Inline
// shell is not supported: it belongs in a script that setup names by path.
func checkEnvironmentSetup(dir string, fc FactoryConfig) error {
	for name, env := range fc.Environments {
		rel := strings.TrimSpace(env.Setup)
		if rel == "" {
			continue
		}
		p, err := SafeJoin(dir, rel)
		if err != nil {
			return fmt.Errorf("factory.yaml environments.%s.setup: %w", name, err)
		}
		if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("factory.yaml environments.%s.setup %q is not a file in the definition dir; move inline shell into a script and name the script here", name, rel)
		}
	}
	return nil
}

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
	if err := checkEnvironmentSetup(abs, fc); err != nil {
		return Definition{}, err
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
