package sandbox

import (
	"context"
	"encoding/json"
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
		case "stop":
			if _, ok := sandboxes[args[len(args)-1]]; ok {
				sandboxes[args[len(args)-1]] = "stopped"
			}
			return Result{}, nil
		case "rm":
			delete(sandboxes, args[len(args)-1])
			return Result{}, nil
		case "exec":
			if len(args) >= 3 && args[2] == "true" {
				switch sandboxes[args[1]] {
				case "broken":
					return Result{ExitCode: 1}, errors.New("sandbox is broken")
				case "stopped":
					sandboxes[args[1]] = "running" // real sbx exec auto-starts stopped sandboxes
				}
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
		cfgDir, skillsDir := filepath.Join(base, "cfg"), filepath.Join(base, "skills")
		for _, p := range []string{cfgDir, skillsDir} {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		return runtimekit.WorkspaceSpec{
			FactoryName:   "demo",
			RunID:         runID,
			TaskKey:       "jbeval-T-1",
			TaskRoot:      taskRoot,
			Branch:        "ez/T-1-fix",
			Detach:        detach,
			StateDir:      stateDir,
			ConfigDir:     cfgDir,
			SkillsDir:     skillsDir,
			DefinitionDir: t.TempDir(),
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

	// StopTask stops the idle microVM without deleting disk state; Run 2 reuses it (sbx exec auto-starts).
	if err := ex.StopTask(ctx, "jbeval-T-1"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	mu.Lock()
	stAfterStop := sandboxes["factory-sbx-task-jbeval-T-1"]
	mu.Unlock()
	if stAfterStop != "stopped" {
		t.Fatalf("state after StopTask = %q, want stopped", stAfterStop)
	}

	// Run 2: review on the same task reuses the stopped task sandbox (no second `sbx create`).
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

	// Teardown must NOT stop or remove reused task sandboxes (only StopTask / ReleaseTask do).
	creates, stops, rms := 0, 0, 0
	for _, c := range calls {
		switch c[0] {
		case "create":
			creates++
			if strings.Contains(strings.Join(c, " "), "mirrors") {
				t.Fatalf("create must not mount host mirrors: %v", c)
			}
		case "stop":
			stops++
		case "rm":
			rms++
		}
	}
	if creates != 1 || stops != 1 || rms != 0 {
		t.Fatalf("before ReleaseTask: creates=%d stops=%d rms=%d, want 1, 1, 0", creates, stops, rms)
	}

	// Simulate sandbox being broken (non-executable) before Run 3: must rm + recreate cleanly.
	mu.Lock()
	for k := range sandboxes {
		sandboxes[k] = "broken"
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
	wantHash, err := common.BuildContextHash(dfPath)
	if err != nil {
		t.Fatal(err)
	}
	wantTag := "factory-sbx:" + wantHash

	var mu sync.Mutex
	var dockerCalls [][]string
	var sbxCalls [][]string
	templates := []sbxTemplate{
		{Repository: "docker.io/library/factory-sbx", Tag: "stale1234567", CreatedAt: time.Now().Add(-48 * time.Hour)},
	}
	images := map[string]bool{}
	dockerRunner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		dockerCalls = append(dockerCalls, append([]string(nil), args...))
		if len(args) >= 4 && args[0] == "build" && args[1] == "-t" {
			images[args[2]] = true
		}
		if len(args) >= 4 && args[0] == "image" && args[1] == "inspect" && !images[args[len(args)-1]] {
			return Result{}, errors.New("no such image")
		}
		return Result{}, nil
	}
	sbxRunner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		sbxCalls = append(sbxCalls, append([]string(nil), args...))
		if len(args) >= 2 && args[0] == "template" && args[1] == "ls" {
			b, _ := json.Marshal(templates)
			return Result{Stdout: string(b)}, nil
		}
		if len(args) >= 2 && args[0] == "template" && args[1] == "load" {
			templates = append(templates, sbxTemplate{Repository: "docker.io/library/factory-sbx", Tag: wantHash, CreatedAt: time.Now()})
		}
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
	runOnce := func(target *Executor, id core.RunID) {
		cfgDir := filepath.Join(stateDir, string(id), "cfg")
		for _, p := range []string{cfgDir} {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		ws, err := target.Prepare(ctx, runtimekit.WorkspaceSpec{
			FactoryName: "demo", RunID: id, StateDir: stateDir, ConfigDir: cfgDir, DefinitionDir: t.TempDir(),
		})
		if err != nil {
			t.Fatalf("Prepare %s: %v", id, err)
		}
		if _, err := target.Start(ctx, ws, runtimekit.AgentCmd{Binary: "pi"}); err != nil {
			t.Fatalf("Start %s: %v", id, err)
		}
		if out, err := target.Collect(ctx, ws); err != nil || out.State != core.RunStateSucceeded {
			t.Fatalf("Collect %s: %+v err=%v", id, out, err)
		}
		_ = target.Teardown(ctx, id)
	}

	runOnce(ex, "r1")
	runOnce(ex, "r2")

	// Dockerfile builds + saves + loads once, prunes old tag, and creates with content-addressed tag.
	var builds, saves int
	for _, c := range dockerCalls {
		switch c[0] {
		case "build":
			builds++
		case "image":
			if len(c) > 1 && c[1] == "save" {
				saves++
			}
		}
	}
	if builds != 1 || saves != 1 {
		t.Fatalf("unexpected docker calls: %v", dockerCalls)
	}
	loads, createsWithTemplate, rms, prunes := 0, 0, 0, 0
	for _, c := range sbxCalls {
		joined := strings.Join(c, " ")
		if strings.HasPrefix(joined, "template load ") {
			loads++
		}
		if strings.HasPrefix(joined, "template rm -f docker.io/library/factory-sbx:stale1234567") {
			rms++
		}
		if joined == "template prune --force" {
			prunes++
		}
		if c[0] == "create" && strings.Contains(joined, "--template "+wantTag+" --pull never") {
			createsWithTemplate++
		}
	}
	if loads != 1 || createsWithTemplate != 2 || rms != 1 || prunes != 1 {
		t.Fatalf("loads=%d createsWithTemplate=%d rms=%d prunes=%d (calls=%v)", loads, createsWithTemplate, rms, prunes, sbxCalls)
	}

	// Simulated daemon restart (new Executor instance) sees existing hash in `sbx template ls` and skips docker build.
	ex2, err := NewWithRunner("sbx", Config{
		Config:     common.Config{Checkout: "container"},
		Dockerfile: dfPath,
	}, sbxRunner)
	if err != nil {
		t.Fatal(err)
	}
	ex2.docker = dockerRunner
	before := 0
	for _, c := range dockerCalls {
		if c[0] == "build" {
			before++
		}
	}
	runOnce(ex2, "r3")
	for _, c := range dockerCalls {
		if c[0] == "build" {
			before--
		}
	}
	if before != 0 {
		t.Fatalf("expected restart with matching template hash to skip docker build, dockerCalls=%v", dockerCalls)
	}
}

func TestSandboxReadOnlyEnvNotReusedAndRemoved(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var calls [][]string
	sandboxes := map[string]bool{}
	runner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, append([]string(nil), args...))
		switch args[0] {
		case "create":
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--name" {
					sandboxes[args[i+1]] = true
				}
			}
		case "rm":
			delete(sandboxes, args[len(args)-1])
		}
		return Result{}, nil
	}
	ex, err := NewWithRunner("sbx", Config{
		Config: common.Config{Checkout: "container", Reuse: true},
	}, runner)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	cfgDir := filepath.Join(stateDir, "cfg")
	for _, p := range []string{cfgDir} {
		_ = os.MkdirAll(p, 0o755)
	}
	ws, err := ex.Prepare(ctx, runtimekit.WorkspaceSpec{
		FactoryName:     "demo",
		RunID:           "ro-1",
		EnvironmentName: "intake",
		TaskKey:         "intake-T-1",
		StateDir:        stateDir,
		ConfigDir:       cfgDir,
		DefinitionDir:   t.TempDir(),
		Environment: core.EnvironmentSpec{
			Repos: []core.RepoSpec{{Name: "docs", URL: "https://github.com/JetBrains/jbeval.git", Branch: "main"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "pi"}); err != nil {
		t.Fatal(err)
	}
	if out, err := ex.Collect(ctx, ws); err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("Collect: %+v err=%v", out, err)
	}
	if err := ex.Teardown(ctx, "ro-1"); err != nil {
		t.Fatal(err)
	}
	if len(sandboxes) != 0 {
		t.Fatalf("read-only sandbox must be removed on Teardown, remaining=%v", sandboxes)
	}
	var rmTarget string
	for _, c := range calls {
		if c[0] == "rm" {
			rmTarget = c[len(c)-1]
		}
	}
	if rmTarget != "factory-sbx-ro-1" {
		t.Fatalf("rmTarget = %q, want factory-sbx-ro-1", rmTarget)
	}
}

func TestSandboxEnvTemplatesLayeredCachingTTLAndConcurrency(t *testing.T) {
	ctx := context.Background()
	dfDir := t.TempDir()
	dfPath := filepath.Join(dfDir, "Dockerfile")
	if err := os.WriteFile(dfPath, []byte("FROM docker.io/sbx/shell-image:latest\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	baseHash, err := common.BuildContextHash(dfPath)
	if err != nil {
		t.Fatal(err)
	}
	baseTag := "factory-sbx:" + baseHash

	var mu sync.Mutex
	var sbxCalls [][]string
	var templates []sbxTemplate
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	dockerRunner := func(_ context.Context, args ...string) (Result, error) { return Result{}, nil }
	sbxRunner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		sbxCalls = append(sbxCalls, append([]string(nil), args...))
		switch {
		case len(args) >= 2 && args[0] == "template" && args[1] == "ls":
			b, _ := json.Marshal(templates)
			mu.Unlock()
			return Result{Stdout: string(b)}, nil
		case len(args) >= 2 && args[0] == "template" && args[1] == "load":
			templates = append(templates, sbxTemplate{Repository: "docker.io/library/factory-sbx", Tag: baseHash, CreatedAt: now})
		case len(args) >= 4 && args[0] == "template" && args[1] == "save":
			repo, tag, _ := strings.Cut(args[3], ":")
			templates = append(templates, sbxTemplate{Repository: "docker.io/library/" + repo, Tag: tag, CreatedAt: now})
		case len(args) >= 4 && args[0] == "template" && args[1] == "rm":
			ref := args[3]
			var kept []sbxTemplate
			for _, tm := range templates {
				if tm.Repository+":"+tm.Tag != ref {
					kept = append(kept, tm)
				}
			}
			templates = kept
		}
		mu.Unlock()
		return Result{}, nil
	}

	ex, err := NewWithRunner("sbx", Config{
		Config:         common.Config{Checkout: "container", Reuse: true, Secrets: map[string]string{"GH_TOKEN": "GH_TOKEN"}},
		Dockerfile:     dfPath,
		EnvTemplates:   true,
		EnvTemplateTTL: "1h",
	}, sbxRunner)
	if err != nil {
		t.Fatal(err)
	}
	ex.docker = dockerRunner
	ex.now = func() time.Time { return now }
	t.Setenv("GH_TOKEN", "secret-tok")

	defDir := t.TempDir()
	writeSetup := func(body string) {
		t.Helper()
		p := filepath.Join(defDir, "scripts", "setup.sh")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeSetup("uv sync\n")

	envSpec := core.EnvironmentSpec{
		Setup: "scripts/setup.sh",
		Repos: []core.RepoSpec{
			{Name: "harbor-infra", URL: "https://github.com/JetBrains/harbor-infra.git", Branch: "master", Write: true},
		},
		Network: core.NetworkPolicy{Mode: "allowlist", Allow: []string{"github.com"}},
	}
	envHash := hashEnvSpec(baseTag, "harbor-infra", envSpec, "uv sync")
	envRepo := "factory-sbx-env-harbor-infra"
	envTag := envRepo + ":" + envHash

	stateDir := t.TempDir()
	runTask := func(id core.RunID, task string, env core.EnvironmentSpec) {
		taskRoot := filepath.Join(stateDir, "tasks", task)
		base := filepath.Join(taskRoot, "runs", string(id))
		cfgDir := filepath.Join(base, "cfg")
		for _, p := range []string{cfgDir} {
			_ = os.MkdirAll(p, 0o755)
		}
		ws, err := ex.Prepare(ctx, runtimekit.WorkspaceSpec{
			FactoryName:     "demo",
			RunID:           id,
			EnvironmentName: "harbor-infra",
			TaskKey:         task,
			TaskRoot:        taskRoot,
			Branch:          "ez/" + task,
			StateDir:        stateDir,
			ConfigDir:       cfgDir,
			DefinitionDir:   defDir,
			Environment:     env,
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

	// Two concurrent runs in the same environment must only trigger ONE env-template build.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); runTask("r1", "harbor-infra-T-1", envSpec) }()
	go func() { defer wg.Done(); runTask("r2", "harbor-infra-T-2", envSpec) }()
	wg.Wait()

	countSaves := func(tagPrefix string) int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, c := range sbxCalls {
			if len(c) >= 4 && c[0] == "template" && c[1] == "save" && strings.HasPrefix(c[3], tagPrefix) {
				n++
			}
		}
		return n
	}
	if saves := countSaves(envTag); saves != 1 {
		t.Fatalf("concurrent initial runs saved env template %d times, want 1 (calls=%v)", saves, sbxCalls)
	}

	// Verify builder used baseTag, ran bake script + stop + save + rm, and task used envTag --pull never.
	var sawBuilderCreate, sawBakeSetup, sawStop, sawTaskCreate bool
	mu.Lock()
	for _, c := range sbxCalls {
		j := strings.Join(c, " ")
		if c[0] == "create" && strings.Contains(j, "-envbuild-harbor-infra-") && strings.Contains(j, "--template "+baseTag) {
			sawBuilderCreate = true
			// the bake runs the setup script by its host path, so the builder must mount the
			// definition; sbx rejects a read-only primary, so the writable temp workspace comes first
			pmount := ""
			for i, a := range c {
				if a == agent && i+1 < len(c) {
					pmount = c[i+1]
				}
			}
			if strings.HasSuffix(pmount, ":ro") || pmount == "" {
				t.Fatalf("builder create mounted primary workspace read-only (rejected by sbx): %v", c)
			}
			if !strings.Contains(j, defDir+":ro") {
				t.Fatalf("builder create does not mount the definition %s: %v", defDir, c)
			}
		}
		if c[0] == "exec" && strings.Contains(c[1], "-envbuild-harbor-infra-") && strings.Contains(j, "scripts/setup.sh") {
			sawBakeSetup = true
		}
		if c[0] == "stop" && strings.Contains(c[1], "-envbuild-harbor-infra-") {
			sawStop = true
		}
		if c[0] == "create" && strings.Contains(c[2], "-task-harbor-infra-") && strings.Contains(j, "--template "+envTag+" --pull never") {
			sawTaskCreate = true
		}
	}
	mu.Unlock()
	if !sawBuilderCreate || !sawBakeSetup || !sawStop || !sawTaskCreate {
		t.Fatalf("missing expected lifecycle calls: builderCreate=%v bakeSetup=%v stop=%v taskCreate=%v",
			sawBuilderCreate, sawBakeSetup, sawStop, sawTaskCreate)
	}

	// Advance clock past TTL (1h) -> triggers rebuild.
	now = now.Add(2 * time.Hour)
	runTask("r3", "harbor-infra-T-3", envSpec)
	if saves := countSaves(envTag); saves != 2 {
		t.Fatalf("after TTL expiry expected 2 saves, got %d", saves)
	}

	// Editing the setup script's content produces a new hash and builds a new env template tag.
	writeSetup("uv sync --all-extras\n")
	envTag2 := envRepo + ":" + hashEnvSpec(baseTag, "harbor-infra", envSpec, "uv sync --all-extras")
	if envTag2 == envTag {
		t.Fatal("expected different env hash when the setup script changed")
	}
	runTask("r4", "harbor-infra-T-4", envSpec)
	if saves := countSaves(envTag2); saves != 1 {
		t.Fatalf("changed setup script expected 1 save of %s, got %d", envTag2, saves)
	}
}

func TestSandboxEnvTemplateConfigValidation(t *testing.T) {
	_, err := New("sbx", runtimekit.ExecutorConfig{
		Type:   Type,
		Config: map[string]any{"env_templates": true, "checkout": "host"},
	})
	if err == nil || !strings.Contains(err.Error(), "checkout: container") {
		t.Fatalf("expected env_templates checkout error, got %v", err)
	}

	for _, bad := range []string{"notaduration", "-5m"} {
		_, err := New("sbx", runtimekit.ExecutorConfig{
			Type:   Type,
			Config: map[string]any{"checkout": "container", "env_templates": true, "env_template_ttl": bad},
		})
		if err == nil {
			t.Fatalf("expected error for invalid env_template_ttl %q, got nil", bad)
		}
	}
}

func TestSandboxRestorePreparesOnlyWhenCreated(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var prepareExecs int
	sandboxes := map[string]bool{}

	runner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		switch args[0] {
		case "ls":
			names := make([]string, 0, len(sandboxes))
			for n := range sandboxes {
				names = append(names, n)
			}
			return Result{Stdout: strings.Join(names, "\n")}, nil
		case "create":
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--name" {
					sandboxes[args[i+1]] = true
				}
			}
			return Result{}, nil
		case "exec":
			if strings.Contains(strings.Join(args, " "), "git clone") {
				prepareExecs++
			}
			return Result{}, nil
		default:
			return Result{}, nil
		}
	}

	ex, err := NewWithRunner("sbx", Config{Config: common.Config{Checkout: "container", Reuse: true}}, runner)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	specFor := func(id core.RunID) runtimekit.WorkspaceSpec {
		cfgDir := filepath.Join(stateDir, string(id), "cfg")
		_ = os.MkdirAll(cfgDir, 0o755)
		return runtimekit.WorkspaceSpec{
			FactoryName: "demo", RunID: id, EnvironmentName: "app", TaskKey: "app-T-9",
			TaskRoot: stateDir, Branch: "ez/T-9", Restore: true, StateDir: stateDir, ConfigDir: cfgDir,
			DefinitionDir: t.TempDir(),
			Environment:   core.EnvironmentSpec{Repos: []core.RepoSpec{{Name: "repo", URL: "https://example.com/r.git", Write: true}}},
		}
	}

	for _, id := range []core.RunID{"r1", "r2"} {
		ws, err := ex.Prepare(ctx, specFor(id))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "echo", Args: []string{"hi"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := ex.Collect(ctx, ws); err != nil {
			t.Fatal(err)
		}
		_ = ex.Teardown(ctx, id)
	}
	if prepareExecs != 1 {
		t.Fatalf("prepareExecs = %d, want 1 (run when created, skipped when reused with Restore=true)", prepareExecs)
	}
}

func TestSandboxEnsurePreservesOnCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	rms := 0
	runner := func(_ context.Context, args ...string) (Result, error) {
		switch args[0] {
		case "ls":
			return Result{Stdout: "factory-sbx-task-app-T-1"}, nil
		case "exec":
			cancel()
			return Result{ExitCode: -1}, context.Canceled
		case "rm":
			rms++
			return Result{}, nil
		default:
			return Result{}, nil
		}
	}

	ex, err := NewWithRunner("sbx", Config{Config: common.Config{Checkout: "container", Reuse: true}}, runner)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	cfgDir := filepath.Join(stateDir, "cfg")
	_ = os.MkdirAll(cfgDir, 0o755)
	ws, err := ex.Prepare(context.Background(), runtimekit.WorkspaceSpec{
		FactoryName: "demo", RunID: "r1", EnvironmentName: "app", TaskKey: "app-T-1",
		TaskRoot: stateDir, Branch: "ez/T-1", StateDir: stateDir, ConfigDir: cfgDir, DefinitionDir: t.TempDir(),
		Environment: core.EnvironmentSpec{Repos: []core.RepoSpec{{Name: "repo", URL: "https://example.com/r.git", Write: true}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "echo"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start err = %v, want context.Canceled", err)
	}
	if rms != 0 {
		t.Fatalf("context cancellation must not rm existing sandbox, rms=%d", rms)
	}
}

func TestSandboxPruneIdleRemovesExpiredStoppedOnly(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 20, 0, 0, 0, time.UTC)
	var removed []string
	templatePruned := 0

	payload, err := json.Marshal([]map[string]any{
		{"name": "factory-sbx-task-app-T-old", "status": "stopped", "last_used_at": now.Add(-3 * time.Hour)},
		{"name": "factory-sbx-task-app-T-restarted", "status": "stopped", "last_used_at": now.Add(-3 * time.Hour)},
		{"name": "factory-sbx-task-app-T-leased", "status": "stopped", "last_used_at": now.Add(-4 * time.Hour)},
		{"name": "factory-sbx-task-app-T-fresh", "status": "stopped", "last_used_at": now.Add(-30 * time.Minute)},
		{"name": "factory-sbx-task-app-T-running", "status": "running", "last_used_at": now.Add(-5 * time.Hour)},
		{"name": "factory-other-task-app-T-1", "status": "stopped", "last_used_at": now.Add(-5 * time.Hour)},
		{"name": "personal-sandbox", "status": "stopped", "last_used_at": now.Add(-5 * time.Hour)},
	})
	if err != nil {
		t.Fatal(err)
	}

	runner := func(_ context.Context, args ...string) (Result, error) {
		switch args[0] {
		case "ls":
			return Result{Stdout: string(payload)}, nil
		case "inspect":
			name := args[len(args)-1]
			if name == "factory-sbx-task-app-T-restarted" {
				return Result{Stdout: `{"state":"running"}`}, nil
			}
			return Result{Stdout: `{"state":"stopped"}`}, nil
		case "rm":
			removed = append(removed, args[len(args)-1])
			return Result{}, nil
		case "template":
			if len(args) >= 2 && args[1] == "prune" {
				templatePruned++
			}
			return Result{}, nil
		default:
			return Result{}, nil
		}
	}

	ex, err := NewWithRunner("sbx", Config{
		Config:       common.Config{Checkout: "container", Reuse: true, ReuseTTL: "2h"},
		EnvTemplates: true,
	}, runner)
	if err != nil {
		t.Fatal(err)
	}
	ex.now = func() time.Time { return now }

	// Keep key uses different case to verify case-insensitive matching against lock/lease IDs.
	pruned, err := ex.PruneIdle(ctx, []string{"app-t-leased"})
	if err != nil {
		t.Fatalf("PruneIdle: %v", err)
	}
	if pruned != 1 || len(removed) != 1 || removed[0] != "factory-sbx-task-app-T-old" {
		t.Fatalf("pruned=%d removed=%v, want 1 [factory-sbx-task-app-T-old]", pruned, removed)
	}
	if templatePruned != 1 {
		t.Fatalf("templatePruned=%d, want 1", templatePruned)
	}

	// Without reuse_ttl, PruneIdle must be a complete no-op (must not run store-wide template prune).
	templatePruned = 0
	exNoTTL, err := NewWithRunner("sbx", Config{
		Config:       common.Config{Checkout: "container", Reuse: true},
		EnvTemplates: true,
	}, runner)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := exNoTTL.PruneIdle(ctx, nil); err != nil || p != 0 || templatePruned != 0 {
		t.Fatalf("PruneIdle without reuse_ttl: pruned=%d err=%v templatePruned=%d, want 0/nil/0", p, err, templatePruned)
	}
}

// The sandbox starts from the tool image, loaded with `docker image save` + `sbx template load`,
// and its own tools mount stays off so the image's tools are visible.
func TestSandboxTemplateCarriesTheToolImage(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var dockerCalls, sbxCalls [][]string
	dockerRunner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		dockerCalls = append(dockerCalls, append([]string(nil), args...))
		mu.Unlock()
		if len(args) > 1 && args[0] == "image" && args[1] == "inspect" {
			return Result{}, errors.New("no such image")
		}
		return Result{}, nil
	}
	sbxRunner := func(_ context.Context, args ...string) (Result, error) {
		mu.Lock()
		sbxCalls = append(sbxCalls, append([]string(nil), args...))
		mu.Unlock()
		if len(args) > 1 && args[0] == "template" && args[1] == "ls" {
			return Result{Stdout: "[]"}, nil
		}
		return Result{}, nil
	}
	ex, err := NewWithRunner("sbx", Config{Config: common.Config{Checkout: "container"}, Template: "docker.io/sbx/shell:1"}, sbxRunner)
	if err != nil {
		t.Fatal(err)
	}
	ex.docker = dockerRunner

	engine := filepath.Join(t.TempDir(), "factory")
	if err := os.WriteFile(engine, []byte("ELF"), 0o755); err != nil {
		t.Fatal(err)
	}
	sp := spec(t, "r1", core.NetworkPolicy{})
	sp.EnvironmentName = "app"
	sp.EngineBinary = engine
	sp.Tools = []runtimekit.Tool{{Name: "uv", Spec: runtimekit.ToolSpec{Config: map[string]any{"uv": []any{"ruff==0.1"}}}, Dir: sp.DefinitionDir}}
	ws, err := ex.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "true"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Collect(ctx, ws); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	tag := common.ToolImageTag(common.EnvToolImageSpec(sp, "docker.io/sbx/shell:1", ex.cfg.Config, ex.getenv))
	if tag == "" {
		t.Fatal("no tool image tag")
	}
	var built, saved bool
	for _, c := range dockerCalls {
		if c[0] == "build" && c[2] == tag {
			built = true
		}
		if c[0] == "image" && c[1] == "save" && c[len(c)-1] == tag {
			saved = true
		}
	}
	if !built || !saved {
		t.Fatalf("docker calls = %v, want a build and a save of %q", dockerCalls, tag)
	}
	created := ""
	for _, c := range sbxCalls {
		if c[0] != "create" {
			continue
		}
		for i, a := range c {
			if a == "--template" {
				created = c[i+1]
			}
		}
		if c[len(c)-1] == common.ToolsDir(sp, ex.cfg.Config)+":"+common.ContainerToolsRoot {
			t.Fatalf("create hides the image's tools with the host mount: %q", c)
		}
	}
	if created != tag {
		t.Fatalf("create template = %q, want %q", created, tag)
	}
}
