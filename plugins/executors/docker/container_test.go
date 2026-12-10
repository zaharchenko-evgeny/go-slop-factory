package docker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestDockerContainerCheckoutAndReuse(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var calls [][]string
	containers := map[string]string{} // name -> state ("running" | "exited")

	runner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, append([]string(nil), args...))
		switch args[0] {
		case "ps":
			for _, a := range args {
				if strings.HasPrefix(a, "name=^/") {
					name := strings.TrimSuffix(strings.TrimPrefix(a, "name=^/"), "$")
					if st, ok := containers[name]; ok {
						return Result{Stdout: st}, nil
					}
				}
			}
			return Result{}, nil
		case "start":
			containers[args[1]] = "running"
			return Result{}, nil
		case "run":
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--name" {
					containers[args[i+1]] = "running"
				}
			}
			return Result{Stdout: "cid-1"}, nil
		case "rm":
			delete(containers, args[len(args)-1])
			return Result{}, nil
		case "exec":
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "rev-list --count") {
				return Result{Stdout: "1\n"}, nil
			}
			if strings.Contains(joined, "push origin") {
				return Result{Stdout: "cafebabe\n"}, nil
			}
			return Result{}, nil
		default:
			return Result{}, nil
		}
	}

	ex, err := NewWithRunner("dk", Config{
		Config: common.Config{Checkout: "container", Reuse: true},
		Image:  "alpine:latest",
	}, runner)
	if err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	taskRoot := filepath.Join(stateDir, "tasks", "app-T-1")
	specFor := func(runID core.RunID) runtimekit.WorkspaceSpec {
		base := filepath.Join(taskRoot, "runs", string(runID))
		outDir, cfgDir := filepath.Join(base, "out"), filepath.Join(base, "cfg")
		for _, p := range []string{outDir, cfgDir} {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return runtimekit.WorkspaceSpec{
			FactoryName: "demo",
			RunID:       runID,
			TaskKey:     "app-T-1",
			TaskRoot:    taskRoot,
			Branch:      "ez/T-1",
			StateDir:    stateDir,
			OutDir:      outDir,
			ConfigDir:   cfgDir,
			Environment: core.EnvironmentSpec{
				Repos: []core.RepoSpec{{Name: "app", URL: "https://github.com/acme/app.git", Branch: "main", Write: true}},
			},
		}
	}

	ws1, err := ex.Prepare(ctx, specFor("r1"))
	if err != nil || ws1.WorkDir != "/workspace/app" {
		t.Fatalf("Prepare 1: ws=%+v err=%v", ws1, err)
	}
	if _, err := ex.Start(ctx, ws1, runtimekit.AgentCmd{Binary: "true"}); err != nil {
		t.Fatalf("Start 1: %v", err)
	}
	if out, err := ex.Collect(ctx, ws1); err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("Collect 1: %+v err=%v", out, err)
	}
	if sha, err := ex.PushBranch(ctx, ws1, "ez/T-1"); err != nil || sha != "cafebabe" {
		t.Fatalf("PushBranch: sha=%q err=%v", sha, err)
	}
	if err := ex.Teardown(ctx, "r1"); err != nil {
		t.Fatalf("Teardown 1: %v", err)
	}

	// Simulate the container being stopped between runs: Start must restart it instead of recreating.
	mu.Lock()
	for k := range containers {
		containers[k] = "exited"
	}
	mu.Unlock()

	ws2, err := ex.Prepare(ctx, specFor("r2"))
	if err != nil {
		t.Fatalf("Prepare 2: %v", err)
	}
	if _, err := ex.Start(ctx, ws2, runtimekit.AgentCmd{Binary: "true"}); err != nil {
		t.Fatalf("Start 2: %v", err)
	}
	if out, err := ex.Collect(ctx, ws2); err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("Collect 2: %+v err=%v", out, err)
	}
	if err := ex.Teardown(ctx, "r2"); err != nil {
		t.Fatalf("Teardown 2: %v", err)
	}

	runs, starts, rms := 0, 0, 0
	for _, c := range calls {
		if c[0] == "run" {
			runs++
		}
		if c[0] == "start" {
			starts++
		}
		if c[0] == "rm" {
			rms++
		}
	}
	if runs != 1 || starts != 1 || rms != 0 {
		t.Fatalf("before ReleaseTask: runs=%d starts=%d rms=%d, want 1, 1, 0", runs, starts, rms)
	}
	if err := ex.ReleaseTask(ctx, "app-T-1"); err != nil {
		t.Fatalf("ReleaseTask: %v", err)
	}
	if len(containers) != 0 {
		t.Fatalf("expected container removed after ReleaseTask, remaining=%v", containers)
	}
}

func TestDockerReadOnlyEnvSkipsReuseAndRemovesOnTeardown(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var calls [][]string
	containers := map[string]string{}

	runner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, append([]string(nil), args...))
		switch args[0] {
		case "run":
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--name" {
					containers[args[i+1]] = "running"
				}
			}
			return Result{Stdout: "cid-ro"}, nil
		case "rm":
			delete(containers, args[len(args)-1])
			return Result{}, nil
		default:
			return Result{}, nil
		}
	}

	ex, err := NewWithRunner("dk", Config{
		Config: common.Config{Checkout: "container", Reuse: true},
		Image:  "alpine:latest",
	}, runner)
	if err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	outDir, cfgDir := filepath.Join(stateDir, "out"), filepath.Join(stateDir, "cfg")
	for _, p := range []string{outDir, cfgDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := ex.Prepare(ctx, runtimekit.WorkspaceSpec{
		FactoryName:     "demo",
		RunID:           "run-ro-1",
		EnvironmentName: "intake",
		TaskKey:         "intake-T-1",
		StateDir:        stateDir,
		OutDir:          outDir,
		ConfigDir:       cfgDir,
		Environment: core.EnvironmentSpec{
			Repos: []core.RepoSpec{
				{Name: "docs", URL: "https://github.com/JetBrains/jbeval.git", Branch: "main"},
			},
		},
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, err := ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "pi", Args: []string{"-p"}}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if out, err := ex.Collect(ctx, ws); err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("Collect: %+v err=%v", out, err)
	}
	if err := ex.Teardown(ctx, "run-ro-1"); err != nil {
		t.Fatalf("Teardown: %v", err)
	}

	if len(containers) != 0 {
		t.Fatalf("expected read-only env container removed on Teardown, remaining=%v", containers)
	}
	var ranName, rmName string
	for _, c := range calls {
		if c[0] == "run" {
			for i := 0; i < len(c)-1; i++ {
				if c[i] == "--name" {
					ranName = c[i+1]
				}
			}
		}
		if c[0] == "rm" {
			rmName = c[len(c)-1]
		}
	}
	if ranName != "factory-dk-run-ro-1" || rmName != "factory-dk-run-ro-1" {
		t.Fatalf("ranName=%q rmName=%q, want factory-dk-run-ro-1", ranName, rmName)
	}
}

func TestDockerContainerRestorePreparesOnlyWhenCreated(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var prepareExecs int
	containers := map[string]string{}

	runner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		switch args[0] {
		case "ps":
			for name, state := range containers {
				if strings.Contains(strings.Join(args, " "), name) {
					return Result{Stdout: state}, nil
				}
			}
			return Result{}, nil
		case "run":
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--name" {
					containers[args[i+1]] = "running"
				}
			}
			return Result{Stdout: "cid-1"}, nil
		case "exec":
			if strings.Contains(strings.Join(args, " "), "git clone") {
				prepareExecs++
			}
			return Result{}, nil
		default:
			return Result{}, nil
		}
	}

	ex, err := NewWithRunner("dk", Config{
		Config: common.Config{Checkout: "container", Reuse: true},
		Image:  "alpine:latest",
	}, runner)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	specFor := func(id core.RunID) runtimekit.WorkspaceSpec {
		outDir := filepath.Join(stateDir, string(id), "out")
		cfgDir := filepath.Join(stateDir, string(id), "cfg")
		_ = os.MkdirAll(outDir, 0o755)
		_ = os.MkdirAll(cfgDir, 0o755)
		return runtimekit.WorkspaceSpec{
			FactoryName: "demo", RunID: id, EnvironmentName: "app", TaskKey: "app-T-9",
			TaskRoot: stateDir, Branch: "ez/T-9", Restore: true, StateDir: stateDir, OutDir: outDir, ConfigDir: cfgDir,
			Environment: core.EnvironmentSpec{Repos: []core.RepoSpec{{Name: "repo", URL: "https://example.com/r.git", Write: true}}},
		}
	}

	ws1, err := ex.Prepare(ctx, specFor("r1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Start(ctx, ws1, runtimekit.AgentCmd{Binary: "echo", Args: []string{"hi"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Collect(ctx, ws1); err != nil {
		t.Fatal(err)
	}
	_ = ex.Teardown(ctx, "r1")

	ws2, err := ex.Prepare(ctx, specFor("r2"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Start(ctx, ws2, runtimekit.AgentCmd{Binary: "echo", Args: []string{"hi"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Collect(ctx, ws2); err != nil {
		t.Fatal(err)
	}
	_ = ex.Teardown(ctx, "r2")

	if prepareExecs != 1 {
		t.Fatalf("prepareExecs = %d, want 1 (run when created, skipped when reused with Restore=true)", prepareExecs)
	}
}
