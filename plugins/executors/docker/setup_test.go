package docker

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// execEnvFromArgs parses --env-file and -e flags from docker run/exec args into a fresh env slice,
// preserving only a minimal base PATH and XDG_CACHE_HOME/HOME so each exec has isolated state.
func execEnvFromArgs(t *testing.T, args []string, baseHome string) []string {
	t.Helper()
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + baseHome,
	}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--env-file":
			i++
			b, err := os.ReadFile(args[i])
			if err != nil {
				t.Fatalf("read env-file %s: %v", args[i], err)
			}
			for _, line := range strings.Split(string(b), "\n") {
				if line = strings.TrimSpace(line); line != "" {
					env = append(env, line)
				}
			}
		case "-e":
			i++
			env = append(env, args[i])
		}
	}
	return env
}

// runShellCommand runs argv with env and workDir, returning stdout, stderr, and any error.
func runShellCommand(ctx context.Context, argv, env []string, workDir string) (Result, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	if workDir != "" {
		cmd.Dir = workDir
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	return Result{Stdout: strings.TrimSpace(out.String()), Stderr: strings.TrimSpace(errb.String())}, err
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func assertCleanCheckout(t *testing.T, repoDir, wantGitConfig string) {
	t.Helper()
	if st := gitOutput(t, repoDir, "status", "--porcelain", "--ignored"); st != "" {
		t.Fatalf("checkout %s is dirty:\n%s", repoDir, st)
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".factory")); !os.IsNotExist(err) {
		t.Fatalf("checkout %s contains .factory", repoDir)
	}
	if got := gitOutput(t, repoDir, "config", "--local", "--list"); got != wantGitConfig {
		t.Fatalf("git local config changed in %s:\ngot:\n%s\nwant:\n%s", repoDir, got, wantGitConfig)
	}
}

func TestHostCheckoutRunsTeamSetupAndAppliesBinDirs(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	rw := bareRepo(t, src, "rw")
	defDir := t.TempDir()

	engineBin := filepath.Join(t.TempDir(), "engine-bin")
	toolBin := filepath.Join(t.TempDir(), "tool-bin")
	writeExecutable(t, filepath.Join(engineBin, "factory"), "#!/bin/sh\necho pinned-factory\n")
	writeExecutable(t, filepath.Join(toolBin, "myagent"), `#!/bin/sh
prompt=$(cat)
echo "factory=$(factory)"
echo "prompt=$prompt"
echo "stderr-line" >&2
`)
	setupLog := filepath.Join(t.TempDir(), "setup.env")
	writeExecutable(t, filepath.Join(defDir, runtimekit.TeamSetupScript), `#!/bin/sh
set -eu
printf 'env=%s skills=%s offline=%s cache=%s\n' "${FACTORY_ENV:-}" "${FACTORY_SKILLS_DIR:-unset}" "${FACTORY_OFFLINE:-}" "${XDG_CACHE_HOME:-}" > `+shQuote(setupLog)+`
printf '%s\n%s\n' `+shQuote(engineBin)+` `+shQuote(toolBin)+`
`)

	var (
		mu       sync.Mutex
		runCalls [][]string
		rmCalls  [][]string
		runRes   Result
		runErr   error
	)
	// Nonexistent HOME mimics docker --user <host-uid>:<host-gid> where $HOME is unwritable.
	fakeHome := filepath.Join(t.TempDir(), "missing-home")
	fr := &fakeRunner{fn: func(args []string) (Result, error) {
		mu.Lock()
		defer mu.Unlock()
		switch args[0] {
		case "run":
			runCalls = append(runCalls, append([]string(nil), args...))
			idx := -1
			workDir := ""
			for i, a := range args {
				if a == "-w" && i+1 < len(args) {
					workDir = args[i+1]
				}
				if a == "sh" && i+1 < len(args) && args[i+1] == "-c" {
					idx = i
					break
				}
			}
			if idx < 0 {
				return Result{}, errors.New("missing sh -c in docker run")
			}
			runRes, runErr = runShellCommand(ctx, args[idx:], execEnvFromArgs(t, args[:idx], fakeHome), workDir)
			return Result{Stdout: "cid-host"}, nil
		case "wait":
			if runErr != nil {
				var ee *exec.ExitError
				if errors.As(runErr, &ee) {
					return Result{Stdout: strconv.Itoa(ee.ExitCode())}, nil
				}
				return Result{Stdout: "1"}, nil
			}
			return Result{Stdout: "0"}, nil
		case "logs":
			return runRes, nil
		case "rm":
			rmCalls = append(rmCalls, append([]string(nil), args...))
			return Result{}, nil
		default:
			return Result{}, nil
		}
	}}

	e := newExec(t, Config{Image: "img:1"}, fr)
	sp := spec(t, "run-host-setup", core.NetworkPolicy{Mode: "none"},
		core.RepoSpec{Name: "app", URL: rw, Branch: "main", Write: true})
	sp.EnvironmentName = "main"
	// Supply team checkout via Resolved to verify Prepare attaches it read-only.
	sp.DefinitionDir = ""
	sp.Resolved = &runtimekit.Resolved{DefinitionDir: defDir}

	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	wantGitCfg := gitOutput(t, ws.RepoDirs["app"], "config", "--local", "--list")

	if err := os.MkdirAll(ws.ConfigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	promptFile := filepath.Join(ws.ConfigDir, "prompt.md")
	if err := os.WriteFile(promptFile, []byte("hello-host"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := runtimekit.AgentCmd{
		Binary:     "myagent",
		PromptFile: promptFile,
		Env:        map[string]string{"FACTORY_SKILLS_DIR": ws.SkillsDir, "FACTORY_NODE": "dev"},
	}
	if _, err := e.Start(ctx, ws, cmd); err != nil {
		t.Fatalf("Start: %v", err)
	}

	gotRun := strings.Join(runCalls[0], " ")
	if want := "-v " + defDir + ":" + defDir + ":ro"; !strings.Contains(gotRun, want) {
		t.Fatalf("docker run missing read-only team checkout mount %q:\n%s", want, gotRun)
	}
	for _, forbidden := range []string{"FACTORY_OUT", "outcome.json"} {
		if strings.Contains(gotRun, forbidden) {
			t.Fatalf("unexpected %q in docker run args: %s", forbidden, gotRun)
		}
	}

	out, err := e.Collect(ctx, ws)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if out.State != core.RunStateSucceeded || out.ExitCode != 0 {
		t.Fatalf("Collect = %+v, want succeeded exit 0", out)
	}
	if !strings.Contains(out.Stdout, "factory=pinned-factory") || !strings.Contains(out.Stdout, "prompt=hello-host") {
		t.Fatalf("Collect stdout = %q, want pinned-factory and prompt", out.Stdout)
	}
	if !strings.Contains(out.Stderr, "stderr-line") {
		t.Fatalf("Collect stderr = %q, want stderr-line", out.Stderr)
	}
	if len(rmCalls) != 0 {
		t.Fatalf("container removed before Teardown: %v", rmCalls)
	}

	logged, err := os.ReadFile(setupLog)
	if err != nil {
		t.Fatalf("setup.sh did not run: %v", err)
	}
	if got := strings.TrimSpace(string(logged)); got != "env=main skills=unset offline=1 cache=/tmp/factory-cache" {
		t.Fatalf("setup.sh env = %q, want env=main skills=unset offline=1 cache=/tmp/factory-cache", got)
	}
	assertCleanCheckout(t, ws.RepoDirs["app"], wantGitCfg)

	if err := e.Teardown(ctx, ws.RunID); err != nil {
		t.Fatalf("Teardown: %v", err)
	}
	if len(rmCalls) != 1 || rmCalls[0][len(rmCalls[0])-1] != "factory-fx-run-host-setup" {
		t.Fatalf("rm calls after Teardown = %v", rmCalls)
	}
	if _, err := os.Stat(filepath.Join(ws.ConfigDir, envFileName)); !os.IsNotExist(err) {
		t.Fatalf("secrets.env survived Teardown")
	}
	if _, err := os.Stat(common.ToolsDir(sp, e.cfg.Config)); !os.IsNotExist(err) {
		t.Fatalf("tools dir survived Teardown")
	}
}

func TestHostCheckoutTeamSetupFailureStopsBeforeAgent(t *testing.T) {
	defDir := t.TempDir()
	writeExecutable(t, filepath.Join(defDir, runtimekit.TeamSetupScript), "#!/bin/sh\necho 'bad digest' >&2\nexit 7\n")

	e := newExec(t, Config{Image: "img:1"}, &fakeRunner{})
	sp := spec(t, "run-fail", core.NetworkPolicy{})
	sp.EnvironmentName = "main"
	sp.DefinitionDir = defDir
	ws := runtimekit.Workspace{RunID: sp.RunID, RootDir: t.TempDir()}

	marker := filepath.Join(t.TempDir(), "agent-ran")
	cmd := runtimekit.AgentCmd{Binary: "touch", Args: []string{marker}}
	argv := common.WrapPromptPre(cmd, "", e.hostTeamSetupScript(sp, ws, cmd, filepath.Join(defDir, runtimekit.TeamSetupScript)))
	out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
	if err == nil {
		t.Fatalf("failing setup.sh exited 0: %s", out)
	}
	if !strings.Contains(string(out), "bad digest") {
		t.Fatalf("output %q lacks setup error", out)
	}
	if _, serr := os.Stat(marker); serr == nil {
		t.Fatalf("agent ran after setup.sh failed")
	}
}

func TestContainerCheckoutRunsTeamSetupAndAppliesBinDirs(t *testing.T) {
	ctx := context.Background()
	defDir := t.TempDir()
	bin1 := filepath.Join(t.TempDir(), "bin1")
	bin2 := filepath.Join(t.TempDir(), "bin2")
	writeExecutable(t, filepath.Join(bin1, "teamtool"), "#!/bin/sh\necho from-bin1\n")
	writeExecutable(t, filepath.Join(bin2, "myagent"), `#!/bin/sh
prompt=$(cat)
echo "tool=$(teamtool)"
echo "prompt=$prompt"
echo "agent-err" >&2
exit "${AGENT_EXIT:-0}"
`)
	writeExecutable(t, filepath.Join(defDir, runtimekit.TeamSetupScript), `#!/bin/sh
set -eu
[ "$FACTORY_ENV" = "app" ] || { echo "wrong env: $FACTORY_ENV" >&2; exit 2; }
[ -z "${FACTORY_SKILLS_DIR:-}" ] || { echo "skills dir must be empty: $FACTORY_SKILLS_DIR" >&2; exit 3; }
printf '%s\n%s\n' `+shQuote(bin1)+` `+shQuote(bin2)+`
`)
	warmMarker := filepath.Join(t.TempDir(), "warm")
	writeExecutable(t, filepath.Join(defDir, "scripts", "warm.sh"), `#!/bin/sh
set -eu
printf '%s:%s\n' "$(teamtool)" "${API_TOKEN:-}" > `+shQuote(warmMarker)+`
`)

	var (
		mu        sync.Mutex
		runCalls  [][]string
		execCalls [][]string
		rmCalls   [][]string
	)
	workRoot := t.TempDir()
	fakeHome := t.TempDir()
	runner := func(rctx context.Context, args ...string) (Result, error) {
		mu.Lock()
		switch args[0] {
		case "run":
			runCalls = append(runCalls, append([]string(nil), args...))
			mu.Unlock()
			return Result{Stdout: "cid-fresh"}, nil
		case "rm":
			rmCalls = append(rmCalls, append([]string(nil), args...))
			mu.Unlock()
			return Result{}, nil
		case "exec":
			execCalls = append(execCalls, append([]string(nil), args...))
			mu.Unlock()
			targetIdx := -1
			for i, a := range args {
				if strings.HasPrefix(a, "factory-") {
					targetIdx = i
					break
				}
			}
			argv := append([]string(nil), args[targetIdx+1:]...)
			// ContainerPrepareScript is skipped in this unit test (no remote repo).
			if len(argv) >= 3 && argv[0] == "sh" && argv[1] == "-c" {
				if strings.Contains(argv[2], "git clone") {
					return Result{}, nil
				}
				argv[2] = strings.ReplaceAll(argv[2], common.ContainerWorkspaceRoot, workRoot)
			}
			return runShellCommand(rctx, argv, execEnvFromArgs(t, args[:targetIdx], fakeHome), workRoot)
		default:
			mu.Unlock()
			return Result{}, nil
		}
	}

	t.Setenv("HOST_API_TOKEN", "secret-tok")
	ex, err := NewWithRunner("dk", Config{
		Config: common.Config{Checkout: "container", Secrets: map[string]string{"API_TOKEN": "HOST_API_TOKEN"}},
		Image:  "alpine:latest",
	}, runner)
	if err != nil {
		t.Fatal(err)
	}

	base := t.TempDir()
	cfgDir := filepath.Join(base, "cfg")
	skillsDir := filepath.Join(base, "skills")
	for _, p := range []string{cfgDir, skillsDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	promptFile := filepath.Join(cfgDir, "prompt.md")
	if err := os.WriteFile(promptFile, []byte("hello-container"), 0o600); err != nil {
		t.Fatal(err)
	}

	sp := runtimekit.WorkspaceSpec{
		FactoryName:     "demo",
		RunID:           "run-c1",
		EnvironmentName: "app",
		Branch:          "ez/T-1",
		StateDir:        base,
		ConfigDir:       cfgDir,
		SkillsDir:       skillsDir,
		DefinitionDir:   defDir,
		Environment: core.EnvironmentSpec{
			Setup: "scripts/warm.sh",
			Repos: []core.RepoSpec{{Name: "app", URL: "https://example.com/app.git", Branch: "main", Write: true}},
		},
	}
	ws, err := ex.Prepare(ctx, sp)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	cmd := runtimekit.AgentCmd{
		Binary:     "myagent",
		PromptFile: promptFile,
		Env:        map[string]string{"FACTORY_SKILLS_DIR": skillsDir, "AGENT_EXIT": "3"},
	}
	if _, err := ex.Start(ctx, ws, cmd); err != nil {
		t.Fatalf("Start: %v", err)
	}

	gotRun := strings.Join(runCalls[0], " ")
	if want := "-v " + defDir + ":" + defDir + ":ro"; !strings.Contains(gotRun, want) {
		t.Fatalf("container run lacks read-only team checkout mount %q:\n%s", want, gotRun)
	}

	out, err := ex.Collect(ctx, ws)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if out.State != core.RunStateFailed || out.ExitCode != 3 {
		t.Fatalf("Collect = %+v, want failed exit 3", out)
	}
	if !strings.Contains(out.Stdout, "tool=from-bin1") || !strings.Contains(out.Stdout, "prompt=hello-container") {
		t.Fatalf("Collect stdout = %q", out.Stdout)
	}
	if !strings.Contains(out.Stderr, "agent-err") {
		t.Fatalf("Collect stderr = %q", out.Stderr)
	}
	mu.Lock()
	rmsBeforeTeardown := len(rmCalls)
	mu.Unlock()
	if rmsBeforeTeardown != 0 {
		t.Fatalf("container removed before Teardown")
	}

	warmGot, err := os.ReadFile(warmMarker)
	if err != nil || strings.TrimSpace(string(warmGot)) != "from-bin1:secret-tok" {
		t.Fatalf("warm.sh got %q, err=%v; want from-bin1:secret-tok", warmGot, err)
	}

	if err := ex.Teardown(ctx, ws.RunID); err != nil {
		t.Fatalf("Teardown: %v", err)
	}
	mu.Lock()
	rmsAfterTeardown := len(rmCalls)
	mu.Unlock()
	if rmsAfterTeardown != 1 {
		t.Fatalf("rm calls after Teardown = %d, want 1", rmsAfterTeardown)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, envFileName)); !os.IsNotExist(err) {
		t.Fatalf("secrets.env survived Teardown")
	}
	if _, err := os.Stat(common.ToolsDir(sp, ex.cfg.Config)); !os.IsNotExist(err) {
		t.Fatalf("tools dir survived Teardown")
	}
}

func TestContainerCheckoutTeamSetupFailureRemovesFreshContainer(t *testing.T) {
	ctx := context.Background()
	defDir := t.TempDir()
	writeExecutable(t, filepath.Join(defDir, runtimekit.TeamSetupScript), "#!/bin/sh\necho 'setup boom' >&2\nexit 4\n")

	var rmCalls int
	runner := func(rctx context.Context, args ...string) (Result, error) {
		switch args[0] {
		case "run":
			return Result{Stdout: "cid-fail"}, nil
		case "rm":
			rmCalls++
			return Result{}, nil
		case "exec":
			for i, a := range args {
				if strings.HasPrefix(a, "factory-") {
					return runShellCommand(rctx, args[i+1:], execEnvFromArgs(t, args[:i], t.TempDir()), "")
				}
			}
			return Result{}, nil
		default:
			return Result{}, nil
		}
	}
	ex, err := NewWithRunner("dk", Config{Config: common.Config{Checkout: "container"}, Image: "alpine:latest"}, runner)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	cfgDir := filepath.Join(base, "cfg")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ws, err := ex.Prepare(ctx, runtimekit.WorkspaceSpec{
		FactoryName: "demo", RunID: "run-bad", EnvironmentName: "app", StateDir: base,
		ConfigDir: cfgDir, DefinitionDir: defDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "true"})
	if err == nil || !strings.Contains(err.Error(), "team setup") {
		t.Fatalf("Start err = %v, want team setup error", err)
	}
	if rmCalls != 1 {
		t.Fatalf("rmCalls = %d, want 1 (fresh container cleaned up on setup failure)", rmCalls)
	}
}

func TestReusedContainerIsolatesNodesAndLeavesNoStaleState(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	bare := bareRepo(t, src, "app")
	defDir := t.TempDir()

	binDev := filepath.Join(t.TempDir(), "bin-dev")
	binRev := filepath.Join(t.TempDir(), "bin-rev")
	writeExecutable(t, filepath.Join(binDev, "devtool"), "#!/bin/sh\necho dev-tool-ok\n")
	writeExecutable(t, filepath.Join(binRev, "revtool"), "#!/bin/sh\necho rev-tool-ok\n")
	writeExecutable(t, filepath.Join(binDev, "nodeagent"), `#!/bin/sh
prompt=$(cat)
echo "node=$FACTORY_NODE"
echo "dev_secret=${DEV_SECRET:-none}"
echo "rev_secret=${REV_SECRET:-none}"
echo "skills=$FACTORY_SKILLS_DIR"
echo "prompt=$prompt"
echo "devtool=$(command -v devtool || echo missing)"
echo "revtool=$(command -v revtool || echo missing)"
`)
	writeExecutable(t, filepath.Join(binRev, "nodeagent"), `#!/bin/sh
prompt=$(cat)
echo "node=$FACTORY_NODE"
echo "dev_secret=${DEV_SECRET:-none}"
echo "rev_secret=${REV_SECRET:-none}"
echo "skills=$FACTORY_SKILLS_DIR"
echo "prompt=$prompt"
echo "devtool=$(command -v devtool || echo missing)"
echo "revtool=$(command -v revtool || echo missing)"
`)
	// setup.sh prints a node-specific bin dir so we prove r2 never inherits r1's PATH.
	writeExecutable(t, filepath.Join(defDir, runtimekit.TeamSetupScript), `#!/bin/sh
set -eu
[ "$FACTORY_ENV" = "app" ]
[ -z "${FACTORY_SKILLS_DIR:-}" ]
if [ "${FACTORY_NODE:-}" = "dev" ]; then
  printf '%s\n' `+shQuote(binDev)+`
else
  printf '%s\n' `+shQuote(binRev)+`
fi
`)

	workspaceRoot := filepath.Join(t.TempDir(), "workspace")
	fakeHome := t.TempDir()
	var (
		mu           sync.Mutex
		containers   = map[string]string{}
		runCount     int
		startCount   int
		rmCount      int
		setupExecs   int
		firstRunArgs []string
	)
	runner := func(rctx context.Context, args ...string) (Result, error) {
		mu.Lock()
		switch args[0] {
		case "ps":
			defer mu.Unlock()
			for _, a := range args {
				if strings.HasPrefix(a, "name=^/") {
					name := strings.TrimSuffix(strings.TrimPrefix(a, "name=^/"), "$")
					if st, ok := containers[name]; ok {
						return Result{Stdout: st}, nil
					}
				}
			}
			return Result{}, nil
		case "run":
			runCount++
			firstRunArgs = append([]string(nil), args...)
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "--name" {
					containers[args[i+1]] = "running"
				}
			}
			mu.Unlock()
			return Result{Stdout: "cid-reused"}, nil
		case "start":
			startCount++
			containers[args[1]] = "running"
			mu.Unlock()
			return Result{}, nil
		case "stop":
			containers[args[len(args)-1]] = "exited"
			mu.Unlock()
			return Result{}, nil
		case "rm":
			rmCount++
			delete(containers, args[len(args)-1])
			mu.Unlock()
			return Result{}, nil
		case "exec":
			joined := strings.Join(args, " ")
			if strings.Contains(joined, runtimekit.TeamSetupScript) {
				setupExecs++
			}
			mu.Unlock()
			targetIdx := -1
			workDir := ""
			for i, a := range args {
				if a == "-w" && i+1 < len(args) {
					workDir = strings.ReplaceAll(args[i+1], common.ContainerWorkspaceRoot, workspaceRoot)
				}
				if strings.HasPrefix(a, "factory-") {
					targetIdx = i
					break
				}
			}
			argv := append([]string(nil), args[targetIdx+1:]...)
			if len(argv) >= 3 && argv[0] == "sh" && argv[1] == "-c" {
				argv[2] = strings.ReplaceAll(argv[2], common.ContainerWorkspaceRoot, workspaceRoot)
			}
			return runShellCommand(rctx, argv, execEnvFromArgs(t, args[:targetIdx], fakeHome), workDir)
		default:
			mu.Unlock()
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
	taskRoot := filepath.Join(stateDir, "tasks", "app-T-42")
	makeRun := func(runID core.RunID, detach bool, prompt string) (runtimekit.Workspace, string) {
		base := filepath.Join(taskRoot, "runs", string(runID))
		cfgDir := filepath.Join(base, "cfg")
		skillsDir := filepath.Join(base, "skills")
		for _, p := range []string{cfgDir, skillsDir} {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		pf := filepath.Join(cfgDir, "prompt.md")
		if err := os.WriteFile(pf, []byte(prompt), 0o600); err != nil {
			t.Fatal(err)
		}
		sp := runtimekit.WorkspaceSpec{
			FactoryName:     "demo",
			RunID:           runID,
			EnvironmentName: "app",
			TaskKey:         "app-T-42",
			TaskRoot:        taskRoot,
			Branch:          "ez/T-42",
			Detach:          detach,
			StateDir:        stateDir,
			ConfigDir:       cfgDir,
			SkillsDir:       skillsDir,
			DefinitionDir:   defDir,
			Environment: core.EnvironmentSpec{
				Repos: []core.RepoSpec{{Name: "app", URL: bare, Branch: "main", Write: true}},
			},
		}
		ws, err := ex.Prepare(ctx, sp)
		if err != nil {
			t.Fatalf("Prepare %s: %v", runID, err)
		}
		return ws, pf
	}

	// Node 1: dev (creates reused container).
	ws1, prompt1 := makeRun("r1", false, "prompt-dev")
	if _, err := ex.Start(ctx, ws1, runtimekit.AgentCmd{
		Binary:     "nodeagent",
		PromptFile: prompt1,
		Env: map[string]string{
			"FACTORY_NODE":       "dev",
			"FACTORY_SKILLS_DIR": ws1.SkillsDir,
			"DEV_SECRET":         "dev-only",
		},
	}); err != nil {
		t.Fatalf("Start r1: %v", err)
	}
	out1, err := ex.Collect(ctx, ws1)
	if err != nil || out1.State != core.RunStateSucceeded || out1.ExitCode != 0 {
		t.Fatalf("Collect r1 = %+v, err=%v", out1, err)
	}
	for _, want := range []string{
		"node=dev", "dev_secret=dev-only", "rev_secret=none",
		"skills=" + ws1.SkillsDir, "prompt=prompt-dev",
		"devtool=" + filepath.Join(binDev, "devtool"), "revtool=missing",
	} {
		if !strings.Contains(out1.Stdout, want) {
			t.Errorf("r1 stdout lacks %q:\n%s", want, out1.Stdout)
		}
	}
	repoDir := filepath.Join(workspaceRoot, "app")
	wantGitCfg := gitOutput(t, repoDir, "config", "--local", "--list")
	assertCleanCheckout(t, repoDir, wantGitCfg)

	if err := ex.Teardown(ctx, "r1"); err != nil {
		t.Fatalf("Teardown r1: %v", err)
	}
	// Previous run's secrets.env is removed so the next node in the reused container cannot read it.
	if _, err := os.Stat(filepath.Join(ws1.ConfigDir, envFileName)); !os.IsNotExist(err) {
		t.Fatalf("r1 secrets.env survived Teardown in reused container")
	}
	if err := ex.StopTask(ctx, "app-T-42"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}

	// Node 2: review (reuses same task container with fresh setup, PATH, env, skills, and prompt).
	ws2, prompt2 := makeRun("r2", true, "prompt-review")
	if _, err := ex.Start(ctx, ws2, runtimekit.AgentCmd{
		Binary:     "nodeagent",
		PromptFile: prompt2,
		Env: map[string]string{
			"FACTORY_NODE":       "review",
			"FACTORY_SKILLS_DIR": ws2.SkillsDir,
			"REV_SECRET":         "rev-only",
		},
	}); err != nil {
		t.Fatalf("Start r2: %v", err)
	}
	out2, err := ex.Collect(ctx, ws2)
	if err != nil || out2.State != core.RunStateSucceeded || out2.ExitCode != 0 {
		t.Fatalf("Collect r2 = %+v, err=%v", out2, err)
	}
	for _, want := range []string{
		"node=review", "dev_secret=none", "rev_secret=rev-only",
		"skills=" + ws2.SkillsDir, "prompt=prompt-review",
		"devtool=missing", "revtool=" + filepath.Join(binRev, "revtool"),
	} {
		if !strings.Contains(out2.Stdout, want) {
			t.Errorf("r2 stdout lacks %q (stale state from r1?):\n%s", want, out2.Stdout)
		}
	}
	assertCleanCheckout(t, repoDir, wantGitCfg)

	if err := ex.Teardown(ctx, "r2"); err != nil {
		t.Fatalf("Teardown r2: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws2.ConfigDir, envFileName)); !os.IsNotExist(err) {
		t.Fatalf("r2 secrets.env survived Teardown")
	}

	gotRun := strings.Join(firstRunArgs, " ")
	if want := "-v " + defDir + ":" + defDir + ":ro"; !strings.Contains(gotRun, want) {
		t.Fatalf("reused container run lacks read-only team checkout mount %q:\n%s", want, gotRun)
	}
	if runCount != 1 || startCount != 1 || setupExecs != 2 || rmCount != 0 {
		t.Fatalf("lifecycle counts: run=%d start=%d setupExecs=%d rm=%d; want 1, 1, 2, 0", runCount, startCount, setupExecs, rmCount)
	}

	if err := ex.ReleaseTask(ctx, "app-T-42"); err != nil {
		t.Fatalf("ReleaseTask: %v", err)
	}
	if rmCount != 1 {
		t.Fatalf("rmCount after ReleaseTask = %d, want 1", rmCount)
	}
}
