package orchestratorkit

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type fakeExec struct{ mountsEngine bool }

func (f fakeExec) Name() string { return "fake" }
func (f fakeExec) Caps() runtimekit.Caps {
	return runtimekit.Caps{Isolation: "container"}
}
func (f fakeExec) MountsEngineBinary() bool { return f.mountsEngine }
func (f fakeExec) Prepare(context.Context, runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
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

func TestRunPathsCarriesTheDefinitionAndTheEngine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "definition")
	bin := filepath.Join(t.TempDir(), "factory")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimekit.FactoryLinuxBinEnv, bin)

	d := &driver{def: core.Definition{Dir: dir}, ex: fakeExec{mountsEngine: true}}
	defDir, engineBin, err := d.runPaths(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if defDir != dir || engineBin != bin {
		t.Fatalf("runPaths = %q, %q; want %q, %q", defDir, engineBin, dir, bin)
	}
}

func TestRunPathsSkipsTheEngineForAnExecutorThatBringsItsOwn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "definition")
	t.Setenv(runtimekit.FactoryLinuxBinEnv, "")

	d := &driver{def: core.Definition{Dir: dir}, ex: fakeExec{}}
	defDir, engineBin, err := d.runPaths(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if defDir != dir || engineBin != "" {
		t.Fatalf("runPaths = %q, %q; want %q and no engine", defDir, engineBin, dir)
	}
}
