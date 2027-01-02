package plugins

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// DefaultTracker names the tracker a definition without a trackers block gets.
const DefaultTracker = "local"

// LoadDefinition is core.LoadDefinition with the bundle default: a definition without trackers gets
// a sqlite tracker named DefaultTracker at <state>/<factory>/tasks.sqlite, and every environment
// without a tracker uses it. Any configured sqlite tracker with no path also defaults there.
// It also expands the nodes that a group performs.
func LoadDefinition(reg *core.Registry, dir string) (core.Definition, error) {
	dir = definitionDir(dir)
	def, err := core.LoadDefinition(dir, reg.WorkflowFormats()...)
	if err != nil {
		return def, err
	}
	if err := groupkit.Expand(&def); err != nil {
		return def, err
	}
	processkit.Expand(&def)
	normalizeFixNodes(&def.Workflow)
	if len(def.Factory.Trackers) == 0 {
		p, err := defaultSQLiteTrackerPath(def.Factory.Name, "")
		if err != nil {
			return def, err
		}
		def.Factory.Trackers = map[string]core.ProviderConfig{
			DefaultTracker: {Adapter: "sqlite", Config: map[string]any{"path": p}},
		}
		for name, env := range def.Factory.Environments {
			if env.Tracker == "" {
				env.Tracker = DefaultTracker
				def.Factory.Environments[name] = env
			}
		}
		return def, nil
	}
	var pathless []string
	for name, tc := range def.Factory.Trackers {
		if tc.Adapter != "sqlite" {
			continue
		}
		if p, _ := tc.Config["path"].(string); p == "" {
			pathless = append(pathless, name)
		}
	}
	for _, name := range pathless {
		suffix := ""
		if len(pathless) > 1 {
			suffix = name
		}
		p, err := defaultSQLiteTrackerPath(def.Factory.Name, suffix)
		if err != nil {
			return def, err
		}
		tc := def.Factory.Trackers[name]
		if tc.Config == nil {
			tc.Config = map[string]any{}
		}
		tc.Config["path"] = p
		def.Factory.Trackers[name] = tc
	}
	return def, nil
}

// definitionDir returns the directory that holds factory.yaml: dir itself, or its nested factory/
// directory, so a team repository root works as -C whether the definition is at the root or not.
func definitionDir(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, "factory.yaml")); err == nil {
		return dir
	}
	nested := filepath.Join(dir, runtimekit.DefinitionSubdir)
	if _, err := os.Stat(filepath.Join(nested, "factory.yaml")); err == nil {
		return nested
	}
	return dir
}

func defaultSQLiteTrackerPath(factoryName, suffix string) (string, error) {
	sd, err := statekit.NewStateDir(factoryName)
	if err != nil {
		return "", fmt.Errorf("default sqlite tracker path: %w", err)
	}
	if suffix == "" {
		return sd.File("tasks.sqlite"), nil
	}
	if strings.ContainsAny(suffix, `/\`) || suffix == "." || suffix == ".." {
		return "", fmt.Errorf("default sqlite tracker path: invalid tracker name %q", suffix)
	}
	return sd.File("tasks-" + suffix + ".sqlite"), nil
}

// Workflow files written before fix_nodes used the fix node name or mode to identify fix rounds.
func normalizeFixNodes(workflow *core.WorkflowConfig) {
	limits := &workflow.Settings.Limits
	if limits.FixNodes != nil {
		return
	}
	for name, node := range workflow.Nodes {
		mode, _ := node.Settings["mode"].(string)
		if name == "fix" || mode == "fix" {
			limits.FixNodes = append(limits.FixNodes, name)
		}
	}
	slices.Sort(limits.FixNodes)
}
