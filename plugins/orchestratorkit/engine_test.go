package orchestratorkit

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type fakeExec struct {
	mountsEngine bool
	got          *runtimekit.WorkspaceSpec
}

func (f fakeExec) Name() string { return "fake" }
func (f fakeExec) Caps() runtimekit.Caps {
	return runtimekit.Caps{Isolation: "container"}
}
func (f fakeExec) MountsEngineBinary() bool { return f.mountsEngine }
func (f fakeExec) Prepare(_ context.Context, spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	*f.got = spec
	return runtimekit.Workspace{}, nil
}
func (f fakeExec) Start(context.Context, runtimekit.Workspace, runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	return runtimekit.RunHandle{}, nil
}
func (f fakeExec) Collect(context.Context, runtimekit.Workspace) (runtimekit.RunOutput, error) {
	return runtimekit.RunOutput{}, nil
}
func (f fakeExec) Stop(context.Context, core.RunID) error     { return nil }
func (f fakeExec) Teardown(context.Context, core.RunID) error { return nil }
func (f fakeExec) List(context.Context) ([]core.RunID, error) { return nil, nil }

func TestPrepareCarriesTheDefinitionAndTheEngine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "definition")
	bin := filepath.Join(t.TempDir(), "factory")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimekit.FactoryLinuxBinEnv, bin)

	var got runtimekit.WorkspaceSpec
	d := &driver{def: core.Definition{Dir: dir}, ex: fakeExec{mountsEngine: true, got: &got}}
	if _, err := d.prepare(context.Background(), runtimekit.WorkspaceSpec{}); err != nil {
		t.Fatal(err)
	}
	if got.DefinitionDir != dir || got.EngineBinary != bin {
		t.Fatalf("Prepare got %q, %q; want %q, %q", got.DefinitionDir, got.EngineBinary, dir, bin)
	}
}

func TestPrepareSkipsTheEngineForAnExecutorThatBringsItsOwn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "definition")
	t.Setenv(runtimekit.FactoryLinuxBinEnv, "")

	var got runtimekit.WorkspaceSpec
	d := &driver{def: core.Definition{Dir: dir}, ex: fakeExec{got: &got}}
	if _, err := d.prepare(context.Background(), runtimekit.WorkspaceSpec{}); err != nil {
		t.Fatal(err)
	}
	if got.DefinitionDir != dir || got.EngineBinary != "" {
		t.Fatalf("Prepare got %q, %q; want %q and no engine", got.DefinitionDir, got.EngineBinary, dir)
	}
}
