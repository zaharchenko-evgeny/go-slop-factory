package cli_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
)

func TestOverviewOnlyFiltersRegistry(t *testing.T) {
	stateRoot := t.TempDir()
	t.Setenv("FACTORY_STATE", stateRoot)
	healthy := filepath.Join(t.TempDir(), "healthy")
	writeLocalDBFactory(t, healthy, t.TempDir())
	if _, errOut, err := execCLI(t, "registry", "add", healthy); err != nil {
		t.Fatalf("registry add: %v\n%s", err, errOut)
	}
	addBrokenRecord(t, stateRoot, "broken-air")

	overview := func(args ...string) ui.Overview {
		t.Helper()
		out, errOut, err := execCLI(t, append([]string{"--json"}, args...)...)
		if err != nil {
			t.Fatalf("%v failed: %v\nstderr: %s", args, err, errOut)
		}
		var ov ui.Overview
		if err := json.Unmarshal([]byte(out), &ov); err != nil {
			t.Fatalf("unmarshal %v: %v\n%s", args, err, out)
		}
		return ov
	}
	names := func(ov ui.Overview) []string {
		out := make([]string, 0, len(ov.Factories))
		for _, f := range ov.Factories {
			if f.Error != "" {
				t.Fatalf("unexpected load error: %s: %s", f.Name, f.Error)
			}
			out = append(out, f.Name)
		}
		return out
	}

	if got := names(overview("overview", "--only", "demo-local")); len(got) != 1 || got[0] != "demo-local" {
		t.Fatalf("--only demo-local: %v", got)
	}
	if got := names(overview("-F", "demo-local", "overview")); len(got) != 1 || got[0] != "demo-local" {
		t.Fatalf("-F demo-local overview: %v", got)
	}
	for _, args := range [][]string{
		{"overview", "--only", "demo-local", "--only", "broken-air"},
		{"overview", "--only", "demo-local,broken-air"},
	} {
		ov := overview(args...)
		if len(ov.Factories) != 2 {
			t.Fatalf("%v: got %d factories", args, len(ov.Factories))
		}
	}

	// Unfiltered, the record that cannot initialize shows up as an error; a filtered watch never loads it.
	if ov := overview("overview"); len(ov.Factories) != 2 {
		t.Fatalf("unfiltered overview: got %d factories", len(ov.Factories))
	}
	for _, f := range overview("overview").Factories {
		if f.Name == "broken-air" && f.Error == "" {
			t.Fatalf("broken-air should report a load error when not filtered")
		}
	}

	out, errOut, err := execCLI(t, "--json", "overview", "--only", "nope")
	var exitErr *cli.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 2 {
		t.Fatalf("unknown --only should exit 2, got %v", err)
	}
	msg := err.Error() + errOut + out
	for _, want := range []string{"nope", "demo-local", "broken-air"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("unknown --only message %q misses %q", msg, want)
		}
	}
	if _, _, err := execCLI(t, "--json", "overview", "--only", "nope"); err == nil {
		t.Fatal("unknown --only should fail")
	}
}

func addBrokenRecord(t *testing.T, stateRoot, name string) {
	t.Helper()
	path := filepath.Join(stateRoot, "registry.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var reg state.RegistryFile
	if err := json.Unmarshal(b, &reg); err != nil {
		t.Fatal(err)
	}
	reg.Factories[name] = state.FactoryRecord{
		Name:           name,
		Dir:            filepath.Join(stateRoot, "missing-"+name),
		DefaultSurface: "air",
		Surfaces:       []string{"air"},
	}
	if err := state.SaveRegistry(path, reg); err != nil {
		t.Fatal(err)
	}
}
