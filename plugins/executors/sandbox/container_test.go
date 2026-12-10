package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestContainerCheckoutAndPerTaskReuse(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var calls [][]string
	sandboxes := map[string]string{} // name -> "running" | "stopped"

	runner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, append([]string(nil), args...))
		switch args[0] {
		case "ls":
			var names []string
			for n := range sandboxes {
				names = append(names, n)
			}
			return Result{Stdout: strings.Join(names, "\n")}, nil
		case "create":
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--name" {
					sandboxes[args[i+1]] = "running"
				}
			}
			return Result{}, nil
		case "rm":
			delete(sandboxes, args[len(args)-1])
			return Result{}, nil
		case "exec":
			if len(args) >= 3 && args[2] == "true" && sandboxes[args[1]] == "stopped" {
				return Result{ExitCode: 1}, errors.New("sandbox is stopped")
			}
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "rev-list --count") {
				return Result{Stdout: "1\n"}, nil
			}
			if strings.Contains(joined, "git -C") && strings.Contains(joined, "push origin") {
				return Result{Stdout: "deadbeef\n"}, nil
			}
			return Result{}, nil
		default:
			return Result{}, nil
		}
	}

	ex, err := NewWithRunner("sbx", Config{
		Config: common.Config{Checkout: "container", Reuse: true, Network: core.NetworkPolicy{Mode: "allowlist", Allow: []string{"github.com"}}},
		CPUs:   2,
		Memory: "4g",
	}, runner)
	if err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	taskRoot := filepath.Join(stateDir, "tasks", "jbeval-T-1")
	specFor := func(runID core.RunID, detach bool) runtimekit.WorkspaceSpec {
		base := filepath.Join(taskRoot, "runs", string(runID))
		outDir, cfgDir, skillsDir := filepath.Join(base, "out"), filepath.Join(base, "cfg"), filepath.Join(base, "skills")
		for _, p := range []string{outDir, cfgDir, skillsDir} {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return runtimekit.WorkspaceSpec{
			FactoryName: "demo",
			RunID:       runID,
			TaskKey:     "jbeval-T-1",
			TaskRoot:    taskRoot,
			Branch:      "ez/T-1-fix",
			Detach:      detach,
			StateDir:    stateDir,
			OutDir:      outDir,
			ConfigDir:   cfgDir,
			SkillsDir:   skillsDir,
			Environment: core.EnvironmentSpec{
				Repos: []core.RepoSpec{
					{Name: "jbeval", URL: "https://github.com/JetBrains/jbeval.git", Branch: "main", Write: true},
				},
			},
		}
	}

	// Run 1: implement (creates sandbox once, clones inside /workspace/jbeval, zero host mirrors/worktrees).
	ws1, err := ex.Prepare(ctx, specFor("run-1", false))
	if err != nil {
		t.Fatalf("Prepare 1: %v", err)
	}
	if ws1.WorkDir != "/workspace/jbeval" {
		t.Fatalf("WorkDir = %q, want /workspace/jbeval", ws1.WorkDir)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "mirrors")); !os.IsNotExist(err) {
		t.Fatalf("container checkout must not create host mirrors dir")
	}
	if _, err := ex.Start(ctx, ws1, runtimekit.AgentCmd{Binary: "pi", Args: []string{"-p"}}); err != nil {
		t.Fatalf("Start 1: %v", err)
	}
	if out, err := ex.Collect(ctx, ws1); err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("Collect 1: %+v err=%v", out, err)
	}
	if ok, err := ex.HasUnpushedCommits(ctx, ws1); err != nil || !ok {
		t.Fatalf("HasUnpushedCommits: ok=%v err=%v", ok, err)
	}
	if err := ex.VerifyHygiene(ctx, ws1); err != nil {
		t.Fatalf("VerifyHygiene 1: %v", err)
	}
	if sha, err := ex.PushBranch(ctx, ws1, "ez/T-1-fix"); err != nil || sha != "deadbeef" {
		t.Fatalf("PushBranch: sha=%q err=%v", sha, err)
	}
	if err := ex.Teardown(ctx, "run-1"); err != nil {
		t.Fatalf("Teardown 1: %v", err)
	}

	// Run 2: review on the same task reuses the existing task sandbox (no second `sbx create`).
	ws2, err := ex.Prepare(ctx, specFor("run-2", true))
	if err != nil {
		t.Fatalf("Prepare 2: %v", err)
	}
	if _, err := ex.Start(ctx, ws2, runtimekit.AgentCmd{Binary: "pi", Args: []string{"-p"}}); err != nil {
		t.Fatalf("Start 2: %v", err)
	}
	if out, err := ex.Collect(ctx, ws2); err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("Collect 2: %+v err=%v", out, err)
	}
	if err := ex.Teardown(ctx, "run-2"); err != nil {
		t.Fatalf("Teardown 2: %v", err)
	}

	// Count `create` and `rm` calls before ReleaseTask.
	creates, rms := 0, 0
	for _, c := range calls {
		if c[0] == "create" {
			creates++
			if strings.Contains(strings.Join(c, " "), "mirrors") {
				t.Fatalf("create must not mount host mirrors: %v", c)
			}
		}
		if c[0] == "rm" {
			rms++
		}
	}
	if creates != 1 || rms != 0 {
		t.Fatalf("before ReleaseTask: creates=%d rms=%d, want 1 and 0", creates, rms)
	}

	// Simulate sandbox being stopped (non-executable) before Run 3: must rm + recreate cleanly.
	mu.Lock()
	for k := range sandboxes {
		sandboxes[k] = "stopped"
	}
	mu.Unlock()
	ws3, err := ex.Prepare(ctx, specFor("run-3", false))
	if err != nil {
		t.Fatalf("Prepare 3: %v", err)
	}
	if _, err := ex.Start(ctx, ws3, runtimekit.AgentCmd{Binary: "pi", Args: []string{"-p"}}); err != nil {
		t.Fatalf("Start 3 after stop: %v", err)
	}
	if out, err := ex.Collect(ctx, ws3); err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("Collect 3: %+v err=%v", out, err)
	}
	if err := ex.Teardown(ctx, "run-3"); err != nil {
		t.Fatalf("Teardown 3: %v", err)
	}
	creates, rms = 0, 0
	for _, c := range calls {
		if c[0] == "create" {
			creates++
		}
		if c[0] == "rm" {
			rms++
		}
	}
	if creates != 2 || rms != 1 {
		t.Fatalf("after stopped sandbox recovery: creates=%d rms=%d, want 2 and 1", creates, rms)
	}

	// ReleaseTask tears down the reused task sandbox once the task reaches a final stage.
	if err := ex.ReleaseTask(ctx, "jbeval-T-1"); err != nil {
		t.Fatalf("ReleaseTask: %v", err)
	}
	if len(sandboxes) != 0 {
		t.Fatalf("expected sandbox removed after ReleaseTask, remaining=%v", sandboxes)
	}
}

func TestSandboxDockerfileBuildsAndLoadsTemplate(t *testing.T) {
	ctx := context.Background()
	dfDir := t.TempDir()
	dfPath := filepath.Join(dfDir, "Dockerfile")
	if err := os.WriteFile(dfPath, []byte("FROM docker.io/sbx/shell-image:latest\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var dockerCalls [][]string
	var sbxCalls [][]string
	dockerRunner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		dockerCalls = append(dockerCalls, append([]string(nil), args...))
		return Result{}, nil
	}
	sbxRunner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		sbxCalls = append(sbxCalls, append([]string(nil), args...))
		return Result{}, nil
	}

	ex, err := NewWithRunner("sbx", Config{
		Config:     common.Config{Checkout: "container"},
		Dockerfile: dfPath,
	}, sbxRunner)
	if err != nil {
		t.Fatal(err)
	}
	ex.docker = dockerRunner

	stateDir := t.TempDir()
	runOnce := func(id core.RunID) {
		outDir, cfgDir := filepath.Join(stateDir, string(id), "out"), filepath.Join(stateDir, string(id), "cfg")
		for _, p := range []string{outDir, cfgDir} {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		ws, err := ex.Prepare(ctx, runtimekit.WorkspaceSpec{
			FactoryName: "demo", RunID: id, StateDir: stateDir, OutDir: outDir, ConfigDir: cfgDir,
		})
		if err != nil {
			t.Fatalf("Prepare %s: %v", id, err)
		}
		if _, err := ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "pi"}); err != nil {
			t.Fatalf("Start %s: %v", id, err)
		}
		if out, err := ex.Collect(ctx, ws); err != nil || out.State != core.RunStateSucceeded {
			t.Fatalf("Collect %s: %+v err=%v", id, out, err)
		}
		_ = ex.Teardown(ctx, id)
	}

	runOnce("r1")
	runOnce("r2")

	// Dockerfile builds + saves + loads exactly once across two runs.
	if len(dockerCalls) != 2 || dockerCalls[0][0] != "build" || dockerCalls[1][0] != "image" {
		t.Fatalf("unexpected docker calls: %v", dockerCalls)
	}
	loads, createsWithTemplate := 0, 0
	for _, c := range sbxCalls {
		joined := strings.Join(c, " ")
		if strings.HasPrefix(joined, "template load ") {
			loads++
		}
		if c[0] == "create" && strings.Contains(joined, "--template factory-sbx:latest --pull never") {
			createsWithTemplate++
		}
	}
	if loads != 1 || createsWithTemplate != 2 {
		t.Fatalf("loads=%d createsWithTemplate=%d, want 1 and 2 (calls=%v)", loads, createsWithTemplate, sbxCalls)
	}
}
