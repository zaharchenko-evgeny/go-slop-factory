package orchestratorkit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

func TestPrepareBakesTheToolsOfEveryAgentThatRunsInTheEnvironment(t *testing.T) {
	def := core.Definition{
		Dir: t.TempDir(),
		Factory: runtimekit.Set(core.FactoryConfig{
			Environments: map[string]core.EnvironmentSpec{"app": {Tools: []string{"envtool"}}},
		}, runtimekit.Declared{
			Tools:  map[string]runtimekit.ToolSpec{"envtool": {}, "agenttool": {}},
			Roles:  map[string]runtimekit.RoleSpec{"dev": {}},
			Agents: map[string]runtimekit.AgentSpec{"dev": {Role: "dev", Tools: []string{"agenttool"}}},
		}),
		Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"implement": {Agent: "dev"}}},
	}
	var got runtimekit.WorkspaceSpec
	d := &driver{def: def, ex: fakeExec{got: &got}}
	if _, err := d.prepare(context.Background(), runtimekit.WorkspaceSpec{EnvironmentName: "app"}); err != nil {
		t.Fatal(err)
	}
	names := func(tools []runtimekit.Tool) []string {
		var out []string
		for _, tl := range tools {
			out = append(out, tl.Name)
		}
		return out
	}
	// the Dockerfile runs `setup` without --agent, so it installs EnvTools; the spec must hold that
	// same set, or the tag and the build secrets miss the agent's tools
	want := runtimekit.EnvTools(def, "app")
	if fmt.Sprint(names(got.Tools)) != fmt.Sprint(names(want)) {
		t.Fatalf("spec.Tools = %v, want the environment union %v", names(got.Tools), names(want))
	}
	if !slices.Contains(names(got.Tools), "agenttool") {
		t.Fatalf("spec.Tools = %v, want the agent's tool", names(got.Tools))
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
