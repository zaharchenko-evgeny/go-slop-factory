package docker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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
		case "stop":
			containers[args[len(args)-1]] = "exited"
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
			FactoryName:   "demo",
			RunID:         runID,
			TaskKey:       "app-T-1",
			TaskRoot:      taskRoot,
			Branch:        "ez/T-1",
			StateDir:      stateDir,
			OutDir:        outDir,
			ConfigDir:     cfgDir,
			DefinitionDir: t.TempDir(),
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
	mu.Lock()
	stAfterTeardown := containers["factory-dk-task-app-T-1"]
	mu.Unlock()
	if stAfterTeardown != "running" {
		t.Fatalf("Teardown must leave reused container running for sibling/post-collect steps, got %q", stAfterTeardown)
	}
	if err := ex.StopTask(ctx, "app-T-1"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	mu.Lock()
	stAfterStop := containers["factory-dk-task-app-T-1"]
	mu.Unlock()
	if stAfterStop != "exited" {
		t.Fatalf("state after StopTask = %q, want exited", stAfterStop)
	}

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

	runs, starts, stops, rms := 0, 0, 0, 0
	for _, c := range calls {
		switch c[0] {
		case "run":
			runs++
		case "start":
			starts++
		case "stop":
			stops++
		case "rm":
			rms++
		}
	}
	if runs != 1 || starts != 1 || stops != 1 || rms != 0 {
		t.Fatalf("before ReleaseTask: runs=%d starts=%d stops=%d rms=%d, want 1, 1, 1, 0", runs, starts, stops, rms)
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
		DefinitionDir:   t.TempDir(),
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
			DefinitionDir: t.TempDir(),
			Environment:   core.EnvironmentSpec{Repos: []core.RepoSpec{{Name: "repo", URL: "https://example.com/r.git", Write: true}}},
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

func TestDockerPruneIdleRemovesExpiredExitedOnly(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 20, 0, 0, 0, time.UTC)
	var rmCalls [][]string

	runner := func(_ context.Context, args ...string) (Result, error) {
		switch args[0] {
		case "ps":
			return Result{Stdout: strings.Join([]string{
				"factory-dk-task-app-T-old",
				"factory-dk-task-app-T-leased",
				"factory-dk-task-app-T-fresh",
				"factory-dk-task-app-T-vanished",
				"factory-dk-run-123",
			}, "\n")}, nil
		case "inspect":
			// Simulate one candidate vanishing concurrently: docker prints the rest and exits non-zero with "No such object".
			return Result{Stdout: strings.Join([]string{
				"/factory-dk-task-app-T-old " + now.Add(-3*time.Hour).Format(time.RFC3339Nano),
				"/factory-dk-task-app-T-fresh " + now.Add(-20*time.Minute).Format(time.RFC3339Nano),
			}, "\n")}, errors.New("Error: No such object: factory-dk-task-app-T-vanished")
		case "rm":
			rmCalls = append(rmCalls, append([]string(nil), args...))
			return Result{}, nil
		default:
			return Result{}, nil
		}
	}

	ex, err := NewWithRunner("dk", Config{
		Config: common.Config{Checkout: "container", Reuse: true, ReuseTTL: "2h"},
		Image:  "alpine:latest",
	}, runner)
	if err != nil {
		t.Fatal(err)
	}
	ex.now = func() time.Time { return now }

	pruned, err := ex.PruneIdle(ctx, []string{"app-t-leased"})
	if err != nil {
		t.Fatalf("PruneIdle: %v", err)
	}
	if pruned != 1 || len(rmCalls) != 1 {
		t.Fatalf("pruned=%d rmCalls=%v, want 1 rm call", pruned, rmCalls)
	}
	// Must omit -f so Docker refuses to kill a concurrently restarted container.
	if len(rmCalls[0]) != 2 || rmCalls[0][0] != "rm" || rmCalls[0][1] != "factory-dk-task-app-T-old" {
		t.Fatalf("rm args = %v, want [rm factory-dk-task-app-T-old]", rmCalls[0])
	}
}

func TestContainerCheckoutMountsDefinitionAndEngine(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var calls [][]string
	runner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		calls = append(calls, append([]string(nil), args...))
		mu.Unlock()
		if args[0] == "run" {
			return Result{Stdout: "cid-1"}, nil
		}
		return Result{}, nil
	}
	ex, err := NewWithRunner("dk", Config{Config: common.Config{Checkout: "container"}, Image: "alpine:latest"}, runner)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	outDir, cfgDir := filepath.Join(base, "out"), filepath.Join(base, "cfg")
	for _, p := range []string{outDir, cfgDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	defDir := t.TempDir()
	bin := filepath.Join(t.TempDir(), "factory")
	if err := os.WriteFile(bin, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	sp := runtimekit.WorkspaceSpec{
		FactoryName: "demo", RunID: "run-m", Branch: "ez/T-1", StateDir: base,
		OutDir: outDir, ConfigDir: cfgDir, DefinitionDir: defDir, EngineBinary: bin,
		Environment: core.EnvironmentSpec{Repos: []core.RepoSpec{{Name: "app", URL: "https://github.com/acme/app.git", Branch: "main", Write: true}}},
	}
	ws, err := ex.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(cfgDir, "prompt.md")
	if _, err := ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "claude", PromptFile: prompt}); err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Collect(ctx, ws); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	all := make([]string, 0, len(calls))
	for _, c := range calls {
		all = append(all, strings.Join(c, " "))
	}
	mu.Unlock()
	got := strings.Join(all, "\n")
	for _, want := range []string{
		"-v " + defDir + ":" + defDir + ":ro",
		"-v " + bin + ":/opt/factory/bin/factory:ro",
		`/opt/factory/tools/*/*/bin`,
		`PATH=/opt/factory/bin:"$PATH"; export PATH; exec "$@" < "$0" ` + prompt + " claude",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("container checkout calls lack %q in:\n%s", want, got)
		}
	}
}
