package state

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRegistryPathUsesBaseDir(t *testing.T) {
	base := t.TempDir()
	t.Setenv("FACTORY_STATE", base)
	p, err := RegistryPath()
	if err != nil || p != filepath.Join(base, "registry.json") {
		t.Fatalf("path = %q, %v", p, err)
	}
}

func TestLoadRegistryMissingIsEmpty(t *testing.T) {
	reg, err := LoadRegistry(filepath.Join(t.TempDir(), "nope", "registry.json"))
	if err != nil || reg.Factories == nil || len(reg.Factories) != 0 {
		t.Fatalf("reg = %+v, %v", reg, err)
	}
}

func TestUpsertAndRemoveFactory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "registry.json")
	wd, _ := os.Getwd()
	if err := UpsertFactory(path, FactoryRecord{Name: "f1", Dir: "def", DefaultSurface: "local", Surfaces: []string{"local", "air", "local", ""}}); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	got := reg.Factories["f1"]
	if got.Dir != filepath.Join(wd, "def") || !reflect.DeepEqual(got.Surfaces, []string{"air", "local"}) || got.DefaultSurface != "local" || got.UpdatedAt == "" {
		t.Fatalf("record = %+v", got)
	}

	if err := UpsertFactory(path, FactoryRecord{Name: "f2", Dir: "/abs", UpdatedAt: "2026-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := UpsertFactory(path, FactoryRecord{Name: "f1", Dir: "/other", Surfaces: []string{"air"}}); err != nil {
		t.Fatal(err)
	}
	reg, _ = LoadRegistry(path)
	if len(reg.Factories) != 2 || reg.Factories["f1"].Dir != "/other" || reg.Factories["f2"].UpdatedAt != "2026-01-01T00:00:00Z" {
		t.Fatalf("reg = %+v", reg)
	}

	if err := RemoveFactory(path, "f1"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveFactory(path, "f1"); err != nil {
		t.Fatalf("remove must be idempotent: %v", err)
	}
	reg, _ = LoadRegistry(path)
	if _, ok := reg.Factories["f1"]; ok || len(reg.Factories) != 1 {
		t.Fatalf("reg after remove = %+v", reg)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.tmp")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	if err := UpsertFactory(path, FactoryRecord{}); err == nil {
		t.Fatal("a nameless record must be rejected")
	}
}
