package plugins

import (
	"path/filepath"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// DefaultTracker names the tracker a definition without a trackers block gets.
const DefaultTracker = "local"

// LoadDefinition is core.LoadDefinition with the bundle default: a definition without trackers gets
// a sqlite tracker named DefaultTracker at <dir>/.factory/tasks.sqlite, and every environment without
// a tracker uses it.
func LoadDefinition(dir string) (core.Definition, error) {
	def, err := core.LoadDefinition(dir)
	if err != nil || len(def.Factory.Trackers) > 0 {
		return def, err
	}
	def.Factory.Trackers = map[string]core.ProviderConfig{
		DefaultTracker: {Adapter: "sqlite", Config: map[string]any{"path": filepath.Join(def.Dir, ".factory", "tasks.sqlite")}},
	}
	for name, env := range def.Factory.Environments {
		if env.Tracker == "" {
			env.Tracker = DefaultTracker
			def.Factory.Environments[name] = env
		}
	}
	return def, nil
}
