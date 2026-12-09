package observerkit_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
)

type named struct {
	core.NopObserver
	name string
}

func (n named) Name() string { return n.name }

func loadDef(t *testing.T, factoryYAML string) core.Definition {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"factory.yaml": factoryYAML, "workflow.yaml": "stages:\n  final: [done]\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	def, err := core.LoadDefinition(dir)
	if err != nil {
		t.Fatalf("LoadDefinition: %v", err)
	}
	return def
}

func registry(t *testing.T) *core.Registry {
	t.Helper()
	reg := core.NewRegistry()
	if err := reg.Register(observerkit.Plugin()); err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestObserversYAMLAndRegistryValidation(t *testing.T) {
	def := loadDef(t, `
name: obs-test
observers:
  - otel
  - name: local-jsonl
    adapter: jsonl
    enabled: false
    path: /tmp/t.jsonl
`)
	specs, err := observerkit.Observers(def.Factory)
	if err != nil || len(specs) != 2 {
		t.Fatalf("want 2 observers, got %+v, %v", specs, err)
	}
	if !specs[0].IsEnabled() || specs[0].EffectiveAdapter() != "otel" {
		t.Fatalf("bad first observer: %+v", specs[0])
	}
	if specs[1].IsEnabled() || specs[1].EffectiveAdapter() != "jsonl" || specs[1].Config["path"] != "/tmp/t.jsonl" {
		t.Fatalf("bad second observer: %+v", specs[1])
	}

	reg := registry(t)
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if errs := core.ValidateAgainstRegistry(cw, reg, ""); len(errs) != 2 {
		t.Fatalf("want 2 unknown-adapter errors (otel, jsonl), got %v", errs)
	}
	reg.RegisterObserver("otel", func(string, map[string]any) (core.Observer, error) { return core.NopObserver{}, nil })
	reg.RegisterObserver("jsonl", func(string, map[string]any) (core.Observer, error) { return core.NopObserver{}, nil })
	if errs := core.ValidateAgainstRegistry(cw, reg, ""); len(errs) != 0 {
		t.Fatalf("unexpected validation errors: %v", errs)
	}
}

func TestOpenCreatesOnlyEnabledObserversWithFactoryName(t *testing.T) {
	def := loadDef(t, "name: obs-open\nobservers:\n  - rec\n  - {name: off, adapter: rec, enabled: false}\n")
	reg := registry(t)
	var created []string
	var cfg map[string]any
	reg.RegisterObserver("rec", func(name string, c map[string]any) (core.Observer, error) {
		created, cfg = append(created, name), c
		return named{name: name}, nil
	})
	obs, err := observerkit.Open(context.Background(), def, reg)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 || created[0] != "rec" || obs.Name() != "rec" || cfg["factory"] != "obs-open" {
		t.Fatalf("created %v, observer %q, cfg %v", created, obs.Name(), cfg)
	}
	if none, err := observerkit.Open(context.Background(), def, nil); err != nil || none.Name() != "nop" {
		t.Fatalf("nil registry = %v, %v", none, err)
	}
}
