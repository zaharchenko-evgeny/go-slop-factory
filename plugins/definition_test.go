package plugins_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
)

func writeDefinition(t *testing.T, factoryYAML string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte("stages: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoadDefinitionFallsBackToLocalSQLiteTracker(t *testing.T) {
	def, err := plugins.LoadDefinition(writeDefinition(t, `
name: f
environments:
  a: {}
  b: { tracker: other }
`))
	if err != nil {
		t.Fatal(err)
	}
	local, ok := def.Factory.Trackers["local"]
	if len(def.Factory.Trackers) != 1 || !ok || local.Adapter != "sqlite" || local.Config["path"] != filepath.Join(def.Dir, ".factory", "tasks.sqlite") {
		t.Fatalf("trackers = %+v", def.Factory.Trackers)
	}
	if got := def.Factory.Environments["a"].Tracker; got != "local" {
		t.Fatalf("env a tracker = %q, want local", got)
	}
	if got := def.Factory.Environments["b"].Tracker; got != "other" {
		t.Fatalf("env b tracker = %q, want other kept", got)
	}
}

func TestLoadDefinitionKeepsConfiguredTrackers(t *testing.T) {
	def, err := plugins.LoadDefinition(writeDefinition(t, `
name: f
trackers:
  md: { adapter: markdown, path: tasks }
environments:
  a: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := def.Factory.Trackers["local"]; ok || len(def.Factory.Trackers) != 1 || def.Factory.Environments["a"].Tracker != "" {
		t.Fatalf("trackers = %+v, env a = %+v", def.Factory.Trackers, def.Factory.Environments["a"])
	}
}
