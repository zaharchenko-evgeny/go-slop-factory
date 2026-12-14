package orchestratorkit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// recordingExecutor reports how often a run reached Prepare, so a test can prove a run fails
// before an executor is asked to prepare a workspace.
type recordingExecutor struct {
	prepares int
	spec     runtimekit.WorkspaceSpec
}

func (e *recordingExecutor) Name() string                               { return "recording" }
func (e *recordingExecutor) Caps() runtimekit.Caps                      { return runtimekit.Caps{Isolation: "host"} }
func (e *recordingExecutor) Stop(context.Context, core.RunID) error     { return nil }
func (e *recordingExecutor) Teardown(context.Context, core.RunID) error { return nil }
func (e *recordingExecutor) List(context.Context) ([]core.RunID, error) { return nil, nil }
func (e *recordingExecutor) Collect(context.Context, runtimekit.Workspace) (runtimekit.RunOutput, error) {
	return runtimekit.RunOutput{}, nil
}
func (e *recordingExecutor) Start(context.Context, runtimekit.Workspace, runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	return runtimekit.RunHandle{}, nil
}
func (e *recordingExecutor) Prepare(_ context.Context, spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	e.prepares++
	e.spec = spec
	return runtimekit.Workspace{}, nil
}

type recordingAgent struct{}

func (recordingAgent) Name() string { return "recording" }
func (recordingAgent) BuildCommand(runtimekit.AgentRunSpec) (runtimekit.AgentCmd, error) {
	return runtimekit.AgentCmd{}, nil
}

func TestExecuteResolvesBeforeItPrepares(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(runtimekit.Plugin()); err != nil {
		t.Fatal(err)
	}
	runtimekit.RegisterAgent(reg, recordingAgent{})

	for _, tc := range []struct {
		name    string
		harness string
		write   bool
		want    string
	}{
		{name: "missing definition", want: "trusted revision"},
		{name: "unknown harness", harness: "unregistered", write: true, want: "unknown harness"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.write {
				for _, name := range []string{"factory.yaml", "workflow.yaml"} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte("name: team\n"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			def := core.Definition{Dir: dir, Factory: runtimekit.Set(core.FactoryConfig{Name: "team", Environments: map[string]core.EnvironmentSpec{
				"main": {},
			}}, runtimekit.Declared{
				Roles:  map[string]runtimekit.RoleSpec{"dev": {}},
				Agents: map[string]runtimekit.AgentSpec{"dev": {Role: "dev"}},
			}), Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"dev": {Agent: "dev"}}}}
			ex := &recordingExecutor{}
			d := &driver{
				def: def, ex: ex, exName: ex.Name(),
				s:  &Runtime{reg: reg, cfg: Config{Harness: tc.harness}},
				wm: common.ManagerFor(t.TempDir(), ""),
			}
			_, _, err := d.execute(t.Context(), runtimekit.RunMeta{RunID: "run-1", Environment: "main", Node: "dev"}, core.Facts{}, nil, "", nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one naming %q", err, tc.want)
			}
			if ex.prepares != 0 {
				t.Fatalf("the executor prepared %d workspaces before the run was resolved", ex.prepares)
			}
		})
	}
}

func TestPrepareCarriesTheResolvedRun(t *testing.T) {
	ex := &recordingExecutor{}
	d := &driver{def: core.Definition{Dir: "/team"}, ex: ex, exName: ex.Name()}
	resolved := runtimekit.Resolved{DefinitionDir: filepath.Join("/team", runtimekit.DefinitionSubdir), Agent: "dev", Hash: "h"}
	if _, err := d.prepare(t.Context(), runtimekit.WorkspaceSpec{RunID: "run-1", Resolved: &resolved}); err != nil {
		t.Fatal(err)
	}
	if ex.spec.Resolved == nil || ex.spec.Resolved.Hash != "h" || ex.spec.Resolved.Agent != "dev" {
		t.Fatalf("the executor got resolved = %+v", ex.spec.Resolved)
	}
	if ex.spec.DefinitionDir != resolved.DefinitionDir {
		t.Fatalf("definition dir = %q, want the resolved %q", ex.spec.DefinitionDir, resolved.DefinitionDir)
	}
}

func TestResumeReusesTheInputsTheRunStartedWith(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"factory.yaml", "workflow.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("name: team\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg := core.NewRegistry()
	if err := reg.Register(runtimekit.Plugin()); err != nil {
		t.Fatal(err)
	}
	runtimekit.RegisterAgent(reg, recordingAgent{})
	def := core.Definition{Dir: dir, Factory: runtimekit.Set(core.FactoryConfig{Name: "team", Environments: map[string]core.EnvironmentSpec{
		"main": {},
	}}, runtimekit.Declared{
		Roles:  map[string]runtimekit.RoleSpec{"dev": {}},
		Agents: map[string]runtimekit.AgentSpec{"dev": {Role: "dev", Harness: "recording"}},
	}), Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"dev": {Agent: "dev"}}}}
	d := &driver{def: def, s: &Runtime{reg: reg}, wm: common.ManagerFor(t.TempDir(), "")}
	meta := runtimekit.RunMeta{RunID: "run-1", Environment: "main", Node: "dev"}
	started, err := d.resolveRun(t.Context(), meta, nil)
	if err != nil {
		t.Fatal(err)
	}

	// The working tree changes after the run started, including its agent and harness.
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte("name: other\nnodes: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.def.Workflow = core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"dev": {Agent: "reviewer"}}}

	resumed, err := d.resolveRun(t.Context(), meta, &runtimekit.RunRecovery{Resolved: &started})
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Hash != started.Hash || resumed.Agent != "dev" || resumed.Harness != "recording" {
		t.Fatalf("resume reread the working tree: %+v, started with %+v", resumed, started)
	}
	if resumed.Tools == nil && started.Tools != nil {
		t.Fatal("resume lost the resolved tools")
	}
}
