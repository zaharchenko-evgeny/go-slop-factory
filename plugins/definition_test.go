package plugins_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/pod"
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

func load(t *testing.T, dir string) (core.Definition, error) {
	t.Helper()
	reg := core.NewRegistry()
	if err := plugins.RegisterAll(reg); err != nil {
		t.Fatal(err)
	}
	return plugins.LoadDefinition(reg, dir)
}

func TestLoadDefinitionFallsBackToLocalSQLiteTracker(t *testing.T) {
	stateRoot := t.TempDir()
	t.Setenv("FACTORY_STATE", stateRoot)
	def, err := load(t, writeDefinition(t, `
name: f
environments:
  a: {}
  b: { tracker: other }
`))
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(stateRoot, "f", "tasks.sqlite")
	local, ok := def.Factory.Trackers["local"]
	if len(def.Factory.Trackers) != 1 || !ok || local.Adapter != "sqlite" || local.Config["path"] != wantPath {
		t.Fatalf("trackers = %+v, want path %q", def.Factory.Trackers, wantPath)
	}
	if got := def.Factory.Environments["a"].Tracker; got != "local" {
		t.Fatalf("env a tracker = %q, want local", got)
	}
	if got := def.Factory.Environments["b"].Tracker; got != "other" {
		t.Fatalf("env b tracker = %q, want other kept", got)
	}
}

func TestLoadDefinitionDefaultsPathlessSQLiteTrackersToStateDir(t *testing.T) {
	stateRoot := t.TempDir()
	t.Setenv("FACTORY_STATE", stateRoot)

	// Single pathless sqlite tracker gets tasks.sqlite in StateDir; explicit path is untouched.
	def, err := load(t, writeDefinition(t, `
name: demo
trackers:
  main: { adapter: sqlite }
  explicit: { adapter: sqlite, path: custom.sqlite }
`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := def.Factory.Trackers["main"].Config["path"], filepath.Join(stateRoot, "demo", "tasks.sqlite"); got != want {
		t.Fatalf("main path = %v, want %q", got, want)
	}
	if got := def.Factory.Trackers["explicit"].Config["path"]; got != "custom.sqlite" {
		t.Fatalf("explicit path = %v, want custom.sqlite", got)
	}

	// Multiple pathless sqlite trackers get distinct files under StateDir.
	multi, err := load(t, writeDefinition(t, `
name: demo
trackers:
  a: { adapter: sqlite }
  b: { adapter: sqlite }
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		want := filepath.Join(stateRoot, "demo", "tasks-"+name+".sqlite")
		if got := multi.Factory.Trackers[name].Config["path"]; got != want {
			t.Fatalf("%s path = %v, want %q", name, got, want)
		}
	}
}

func TestLoadDefinitionKeepsConfiguredTrackers(t *testing.T) {
	def, err := load(t, writeDefinition(t, `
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

func TestLoadDefinitionKeepsPodEnvironmentKey(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	def, err := load(t, writeDefinition(t, `
name: f
environments:
  a: { pod: { template: pods/a.yaml } }
`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := pod.EnvironmentTemplate(def.Factory.Environments["a"])
	if err != nil || got != "pods/a.yaml" {
		t.Fatalf("template = %q, %v", got, err)
	}
}

func TestLoadDefinitionFindsANestedFactoryDirectory(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	team := t.TempDir()
	nested := writeDefinition(t, "name: f\n")
	if err := os.Rename(nested, filepath.Join(team, "factory")); err != nil {
		t.Fatal(err)
	}
	def, err := load(t, team)
	if err != nil {
		t.Fatalf("team root with a nested definition: %v", err)
	}
	if want := filepath.Join(team, "factory"); def.Dir != want {
		t.Fatalf("definition dir = %q, want %q", def.Dir, want)
	}
}

func TestBPMNExampleIsValid(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	def, err := load(t, "../docs/bpmn")
	if err != nil {
		t.Fatal(err)
	}
	reg := core.NewRegistry()
	if err := plugins.RegisterAll(reg); err != nil {
		t.Fatal(err)
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(core.ValidateAgainstRegistry(cw, reg, "local")...); err != nil {
		t.Fatal(err)
	}
	if _, ok := cw.Stages["approval"]; !ok || !cw.NodeTaskless("look-around") {
		t.Errorf("stages %v, look-around taskless %v", cw.Stages, cw.NodeTaskless("look-around"))
	}
}
