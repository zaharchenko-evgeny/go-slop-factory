package common

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// EvictIdle reads the active set again right before each delete, so a target a run claimed while
// another target's workspace was being inspected survives the pass.
func TestEvictIdleSkipsATargetClaimedDuringInspection(t *testing.T) {
	ctx := context.Background()
	var deleted []string
	c := &Containers{}
	*c = Containers{
		Noun: "pod", Book: &Book{},
		Now:      func() time.Time { return time.Unix(1, 0) },
		OwnName:  func(id core.RunID) string { return string(id) },
		TaskName: func(taskKey string) string { return taskKey },
		ListIdle: func(context.Context, func(string) bool) ([]IdleTarget, error) {
			return []IdleTarget{{Name: "r1", Since: time.Unix(0, 0)}, {Name: "r2", Since: time.Unix(0, 1)}}, nil
		},
		CleanIdle: func(_ context.Context, name string) (bool, error) {
			if name == "r2" {
				// a new run of r2 starts while its workspace is inspected
				if err := c.Begin("r2"); err != nil {
					return false, err
				}
			}
			return true, nil
		},
		DeleteIfIdle: func(_ context.Context, name string) (bool, error) {
			deleted = append(deleted, name)
			return true, nil
		},
		DeleteTarget: func(context.Context, string) error { return nil },
	}
	evicted, err := c.EvictIdle(ctx)
	if err != nil {
		t.Fatalf("EvictIdle: %v", err)
	}
	if !slices.Equal(deleted, []string{"r1"}) || !slices.Equal(evicted, []string{"r1"}) {
		t.Fatalf("deleted = %v, evicted = %v; want r1 only, r2 was claimed during the inspection", deleted, evicted)
	}
}

// The preflight installs tools as the user the target runs, so the mount it writes through must be
// writable by that user: /opt/factory belongs to root inside an image.
func TestToolsDirIsWritableAndMountedAtTheToolsRoot(t *testing.T) {
	spec := runtimekit.WorkspaceSpec{StateDir: t.TempDir(), TaskKey: "t1", RunID: "r1"}
	cfg := Config{}
	if err := EnsureToolsDir(spec, cfg); err != nil {
		t.Fatalf("EnsureToolsDir: %v", err)
	}
	probe := filepath.Join(ToolsDir(spec, cfg), "probe")
	if err := os.WriteFile(probe, []byte("x"), 0o755); err != nil {
		t.Fatalf("the run user cannot write the tools root: %v", err)
	}
	if strings.HasPrefix(ToolsDir(spec, cfg), filepath.Join(spec.StateDir, "tools")+string(os.PathSeparator)) {
		t.Errorf("tools dir %s sits in the host tools root, where a task key can hit a tool name", ToolsDir(spec, cfg))
	}
	for name, mounts := range map[string][]RepoMount{
		"host checkout":      Mounts(spec, runtimekit.Workspace{ConfigDir: t.TempDir()}, cfg, true),
		"container checkout": ContainerMounts(spec, runtimekit.Workspace{}, cfg, true),
	} {
		var found bool
		for _, m := range mounts {
			if m.Path == ToolsDir(spec, cfg) && m.Target == ContainerToolsRoot && !m.ReadOnly {
				found = true
			}
		}
		if !found {
			t.Errorf("%s does not mount %s writable at %s: %+v", name, ToolsDir(spec, cfg), ContainerToolsRoot, mounts)
		}
	}
	if err := RemoveToolsDir(spec, cfg); err != nil {
		t.Fatalf("RemoveToolsDir: %v", err)
	}
	if _, err := os.Stat(ToolsDir(spec, cfg)); !os.IsNotExist(err) {
		t.Errorf("tools dir %s survived RemoveToolsDir", ToolsDir(spec, cfg))
	}
}

// A task's reused target and another target of the same task (a read-only env node, or a parallel
// run) get their own tools dirs: tearing one down must leave the other's installed markers alone.
func TestRemoveToolsDirLeavesAnotherTargetOfTheSameTask(t *testing.T) {
	cfg := Config{Reuse: true, Checkout: "container"}
	write := core.EnvironmentSpec{Repos: []core.RepoSpec{{Name: "app", Write: true}}}
	read := core.EnvironmentSpec{Repos: []core.RepoSpec{{Name: "docs"}}}
	reused := runtimekit.WorkspaceSpec{StateDir: t.TempDir(), TaskKey: "app-T-1", RunID: "run-1", Environment: write}
	other := reused
	other.Environment = read
	other.RunID = "run-2"
	if ToolsDir(reused, cfg) == ToolsDir(other, cfg) {
		t.Fatalf("both targets share tools dir %s", ToolsDir(reused, cfg))
	}
	for _, spec := range []runtimekit.WorkspaceSpec{reused, other} {
		if err := EnsureToolsDir(spec, cfg); err != nil {
			t.Fatalf("EnsureToolsDir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(ToolsDir(spec, cfg), "marker"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveToolsDir(other, cfg); err != nil {
		t.Fatalf("RemoveToolsDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ToolsDir(reused, cfg), "marker")); err != nil {
		t.Fatalf("tearing down a non-reused target removed the reused target's tools: %v", err)
	}
	if _, err := os.Stat(ToolsDir(other, cfg)); !os.IsNotExist(err) {
		t.Errorf("tools dir %s survived its own teardown", ToolsDir(other, cfg))
	}
}

// preflightContainers returns a target whose shell records what it is asked to run and with which
// environment, plus the recorded calls.
func preflightContainers(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace) (*Containers, *[]shellCall) {
	var calls []shellCall
	c := &Containers{
		Noun: "pod", Name: "pod", Image: "img", Book: &Book{},
		Shell: func(_ context.Context, _ runtimekit.Workspace, script string, withEnv bool) (string, error) {
			calls = append(calls, shellCall{script: script, withEnv: withEnv})
			return "", nil
		},
	}
	c.Book.Record(spec, ws)
	return c, &calls
}

type shellCall struct {
	script  string
	withEnv bool
}

// A target without the engine binary still runs the environment setup script, which needs only the
// definition, and it runs it with the run's secrets: a setup that pulls a private module or index
// must not work in the sandbox bake and fail at run time.
func TestPreflightRunsTheEnvSetupScriptWithTheRunSecrets(t *testing.T) {
	spec := runtimekit.WorkspaceSpec{
		RunID: "r1", DefinitionDir: t.TempDir(),
		Environment: core.EnvironmentSpec{Setup: "scripts/setup.sh"},
	}
	ws := runtimekit.Workspace{RunID: "r1", RootDir: "/workspace"}
	c, calls := preflightContainers(spec, ws)
	c.SetupAvailable = func(runtimekit.WorkspaceSpec) bool { return false }
	c.DefinitionAvailable = func(runtimekit.WorkspaceSpec) bool { return true }
	if err := c.Preflight(context.Background(), ws, runtimekit.AgentCmd{Binary: "claude"}); err != nil {
		t.Fatalf("Preflight: %v", err)
	}
	var setup []shellCall
	for _, call := range *calls {
		if strings.Contains(call.script, "scripts/setup.sh") {
			setup = append(setup, call)
		}
	}
	if len(setup) != 1 {
		t.Fatalf("the environment setup script ran %d times, want once: %v", len(setup), *calls)
	}
	if !setup[0].withEnv {
		t.Error("the environment setup script ran without the run's secrets")
	}
}

// A target that does not mount the definition cannot run the environment setup script, so the run
// fails instead of quietly starting without it.
func TestPreflightFailsWhenTheDefinitionIsNotMounted(t *testing.T) {
	spec := runtimekit.WorkspaceSpec{
		RunID: "r1", DefinitionDir: t.TempDir(),
		Environment: core.EnvironmentSpec{Setup: "scripts/setup.sh"},
	}
	ws := runtimekit.Workspace{RunID: "r1", RootDir: "/workspace"}
	c, calls := preflightContainers(spec, ws)
	c.SetupAvailable = func(runtimekit.WorkspaceSpec) bool { return true }
	c.DefinitionAvailable = func(runtimekit.WorkspaceSpec) bool { return false }
	err := c.Preflight(context.Background(), ws, runtimekit.AgentCmd{Binary: "claude"})
	if err == nil || !strings.Contains(err.Error(), "scripts/setup.sh") {
		t.Fatalf("Preflight = %v, want a failure naming the setup script", err)
	}
	for _, call := range *calls {
		if strings.Contains(call.script, "scripts/setup.sh") {
			t.Fatalf("the environment setup script ran without its definition: %s", call.script)
		}
	}
}
