package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type vmBox struct {
	status        string
	env           []string
	denyNetwork   bool
	allowPolicy   []string
	mounts        []string
	workspaceRoot string
}

// fakeMicroVM simulates sbx by actually executing sh commands in an isolated environment per
// sandbox: create-time -e flags persist across reused runs, XDG_CACHE_HOME/HOME live inside the
// VM, and /workspace maps to a per-sandbox temp dir so real git and setup.sh run end-to-end.
type fakeMicroVM struct {
	t        *testing.T
	mu       sync.Mutex
	boxes    map[string]*vmBox
	calls    [][]string
	basePath string
	vmHome   string
	vmCache  string
}

func newFakeMicroVM(t *testing.T, excludeDirs ...string) *fakeMicroVM {
	t.Helper()
	excluded := map[string]bool{}
	for _, d := range excludeDirs {
		excluded[filepath.Clean(d)] = true
	}
	var kept []string
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if d != "" && !excluded[filepath.Clean(d)] {
			kept = append(kept, d)
		}
	}
	return &fakeMicroVM{
		t:        t,
		boxes:    map[string]*vmBox{},
		basePath: strings.Join(kept, string(os.PathListSeparator)),
		vmHome:   t.TempDir(),
		vmCache:  t.TempDir(),
	}
}

func (f *fakeMicroVM) run(ctx context.Context, args ...string) (Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	switch args[0] {
	case "ls":
		var names []string
		for n := range f.boxes {
			names = append(names, n)
		}
		f.mu.Unlock()
		return Result{Stdout: strings.Join(names, "\n")}, nil
	case "create":
		var name string
		box := &vmBox{status: "running", workspaceRoot: f.t.TempDir()}
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--name":
				i++
				name = args[i]
			case "-e":
				i++
				box.env = append(box.env, args[i])
			case "--deny-network":
				i++
				box.denyNetwork = true
			case "--template", "--pull", "--cpus", "--memory":
				i++
			default:
				if args[i] != agent {
					box.mounts = append(box.mounts, args[i])
				}
			}
		}
		f.boxes[name] = box
		f.mu.Unlock()
		return Result{}, nil
	case "policy":
		if len(args) >= 6 && args[1] == "allow" && args[4] != "" {
			if box := f.boxes[args[4]]; box != nil {
				box.allowPolicy = append(box.allowPolicy, args[5])
			}
		}
		f.mu.Unlock()
		return Result{}, nil
	case "stop":
		if box := f.boxes[args[len(args)-1]]; box != nil {
			box.status = "stopped"
		}
		f.mu.Unlock()
		return Result{}, nil
	case "rm":
		delete(f.boxes, args[len(args)-1])
		f.mu.Unlock()
		return Result{}, nil
	case "exec":
		return f.runExec(ctx, args[1:])
	default:
		f.mu.Unlock()
		return Result{}, nil
	}
}

func (f *fakeMicroVM) runExec(ctx context.Context, args []string) (Result, error) {
	var workDir string
	var execEnv []string
	i := 0
	for i < len(args) {
		switch args[i] {
		case "-w":
			workDir = args[i+1]
			i += 2
		case "-e":
			execEnv = append(execEnv, args[i+1])
			i += 2
		default:
			goto target
		}
	}
target:
	name := args[i]
	cmdArgs := append([]string(nil), args[i+1:]...)
	box := f.boxes[name]
	if box == nil {
		f.mu.Unlock()
		return Result{ExitCode: 1}, fmt.Errorf("sandbox %s not found", name)
	}
	box.status = "running"
	wsRoot := box.workspaceRoot
	boxEnv := append([]string(nil), box.env...)
	f.mu.Unlock()

	rewrite := func(s string) string {
		return strings.ReplaceAll(s, common.ContainerWorkspaceRoot, wsRoot)
	}
	if workDir != "" {
		workDir = rewrite(workDir)
	}
	for j := range cmdArgs {
		cmdArgs[j] = rewrite(cmdArgs[j])
	}
	c := exec.CommandContext(ctx, cmdArgs[0], cmdArgs[1:]...)
	if workDir != "" {
		c.Dir = workDir
	}
	env := []string{
		"HOME=" + f.vmHome,
		"XDG_CACHE_HOME=" + f.vmCache,
		"PATH=" + f.basePath,
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	}
	env = append(env, boxEnv...)
	env = append(env, execEnv...)
	c.Env = env
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	err := c.Run()
	res := Result{Stdout: strings.TrimSpace(out.String()), Stderr: strings.TrimSpace(errb.String())}
	if err != nil {
		res.ExitCode = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.ExitCode = ee.ExitCode()
		}
		return res, fmt.Errorf("sbx exec %s: %w: %s", name, err, res.Stderr)
	}
	return res, nil
}

func writeTestFile(t *testing.T, p, body string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), perm); err != nil {
		t.Fatal(err)
	}
}

func readRealSetupScript(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "internal", "embedded", "assets", runtimekit.TeamSetupScript))
	if err != nil {
		t.Fatalf("read team setup.sh: %v", err)
	}
	return string(raw)
}

// stageCachedEngineAndTool populates the simulated microVM cache with a pinned engine binary +
// valid .sha256 sidecar and a cached tool bin dir so real setup.sh succeeds completely offline.
func stageCachedEngineAndTool(t *testing.T, vmCache, version, toolName string) (engineDir, toolBinDir, setupLog string) {
	t.Helper()
	osName, archName := runtime.GOOS, runtime.GOARCH
	engineDir = filepath.Join(vmCache, "factory", "engine", version, osName+"-"+archName)
	toolBinDir = filepath.Join(vmCache, "factory", "tools", toolName, "deadbeef", "bin")
	setupLog = filepath.Join(t.TempDir(), "factory-setup.log")

	writeTestFile(t, filepath.Join(toolBinDir, toolName), "#!/bin/sh\necho "+toolName+"-from-vm-cache\n", 0o755)
	factoryScript := fmt.Sprintf(`#!/bin/sh
echo "$@" >> %s
for a in "$@"; do
	if [ "$a" = "setup" ]; then
		printf '%%s\n' %s
		exit 0
	fi
done
echo "factory-from-vm-cache-%s"
`, common.ShQuote(setupLog), common.ShQuote(toolBinDir), version)
	factoryPath := filepath.Join(engineDir, "factory")
	writeTestFile(t, factoryPath, factoryScript, 0o755)
	sum := sha256.Sum256([]byte(factoryScript))
	writeTestFile(t, factoryPath+".sha256", hex.EncodeToString(sum[:])+"\n", 0o644)
	return engineDir, toolBinDir, setupLog
}

func TestTeamSetupRunsInsideMicroVMAndAppliesPathWithoutHostBinaries(t *testing.T) {
	ctx := context.Background()
	hostDecoy := t.TempDir()
	hostDecoyLog := filepath.Join(hostDecoy, "called")
	writeTestFile(t, filepath.Join(hostDecoy, "factory"), "#!/bin/sh\necho host >> "+common.ShQuote(hostDecoyLog)+"\nexit 97\n", 0o755)
	t.Setenv("PATH", hostDecoy+string(os.PathListSeparator)+os.Getenv("PATH"))

	vm := newFakeMicroVM(t, hostDecoy)
	// Also place a stale image factory on the VM's base PATH to prove setup.sh's bin dir wins.
	vmDecoy := t.TempDir()
	writeTestFile(t, filepath.Join(vmDecoy, "factory"), "#!/bin/sh\necho stale-image-factory\nexit 98\n", 0o755)
	vm.basePath = vmDecoy + string(os.PathListSeparator) + vm.basePath

	engineDir, toolBinDir, setupLog := stageCachedEngineAndTool(t, vm.vmCache, "0.9.0", "teamtool")

	defDir := t.TempDir()
	writeTestFile(t, filepath.Join(defDir, "factory.yaml"), "engine: \"0.9.0\"\n", 0o644)
	writeTestFile(t, filepath.Join(defDir, runtimekit.TeamSetupScript), readRealSetupScript(t), 0o755)
	warmupOut := filepath.Join(t.TempDir(), "warmup.out")
	writeTestFile(t, filepath.Join(defDir, "scripts", "warmup.sh"),
		fmt.Sprintf("printf '%%s|%%s\\n' \"$(teamtool)\" \"$SECRET_TOK\" > %s\n", common.ShQuote(warmupOut)), 0o755)

	t.Setenv("HOST_SECRET", "top-secret")
	ex, err := NewWithRunner("sbx", Config{
		Config: common.Config{Secrets: map[string]string{"SECRET_TOK": "HOST_SECRET"}},
	}, vm.run)
	if err != nil {
		t.Fatal(err)
	}

	src := t.TempDir()
	rw := bareRepo(t, src, "app")
	sp := spec(t, "run-setup", core.NetworkPolicy{Mode: "open"},
		core.RepoSpec{Name: "app", URL: rw, Branch: "main", Write: true})
	sp.EnvironmentName = "main"
	sp.Environment.Setup = "scripts/warmup.sh"
	sp.DefinitionDir = defDir
	sp.EngineBinary = "" // zero host engine binary mounted

	ws, err := ex.Prepare(ctx, sp)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	// Agent CLI itself is provided by team setup's tool bin dir, proving check & exec use its PATH.
	agentBin := filepath.Join(toolBinDir, "my-agent")
	writeTestFile(t, agentBin, "#!/bin/sh\nprintf 'factory=%s\\ntool=%s\\nwhich_factory=%s\\nwhich_tool=%s\\n' \"$(factory)\" \"$(teamtool)\" \"$(command -v factory)\" \"$(command -v teamtool)\"\n", 0o755)

	cmd := runtimekit.AgentCmd{
		Binary: "my-agent",
		Env: map[string]string{
			"FACTORY_ENV":        "main",
			"FACTORY_RUN_ID":     "run-setup",
			"FACTORY_SKILLS_DIR": ws.SkillsDir,
		},
	}
	if _, err := ex.Start(ctx, ws, cmd); err != nil {
		t.Fatalf("Start: %v", err)
	}
	out, err := ex.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("Collect = %+v, err=%v", out, err)
	}
	if err := ex.Teardown(ctx, "run-setup"); err != nil {
		t.Fatalf("Teardown: %v", err)
	}

	// Verify create mounted neither host engine binary nor host container-tools.
	box := vm.boxes["factory-sbx-run-setup"]
	if box != nil {
		t.Fatal("single-run sandbox should be removed on Teardown")
	}
	for _, c := range vm.calls {
		if c[0] == "create" {
			j := strings.Join(c, " ")
			if strings.Contains(j, common.EngineBinPath) || strings.Contains(j, common.ContainerToolsRoot) {
				t.Fatalf("create should not mount host engine or container-tools when setup.sh is present: %s", j)
			}
		}
	}
	// Verify agent resolved pinned microVM engine and tool ahead of host & image decoys.
	for _, want := range []string{
		"factory=factory-from-vm-cache-0.9.0",
		"tool=teamtool-from-vm-cache",
		"which_factory=" + filepath.Join(engineDir, "factory"),
		"which_tool=" + filepath.Join(toolBinDir, "teamtool"),
	} {
		if !strings.Contains(out.Stdout, want) {
			t.Fatalf("agent stdout missing %q:\n%s", want, out.Stdout)
		}
	}
	// Verify warm-up script ran with setup.sh tools on PATH and run secrets in env.
	if b, err := os.ReadFile(warmupOut); err != nil || strings.TrimSpace(string(b)) != "teamtool-from-vm-cache|top-secret" {
		t.Fatalf("warmup output = %q, err=%v", string(b), err)
	}
	// Verify setup.sh ran with --env main and did NOT pass --skills-dir (skills read in place).
	if raw, err := os.ReadFile(setupLog); err != nil || !strings.Contains(string(raw), "--env main") || strings.Contains(string(raw), "--skills-dir") {
		t.Fatalf("factory setup args = %q, err=%v", string(raw), err)
	}
	// Host decoy factory was never called.
	if _, err := os.Stat(hostDecoyLog); !os.IsNotExist(err) {
		t.Fatalf("host decoy factory was called")
	}
}

func TestTeamSetupFailsBeforeAgentStarts(t *testing.T) {
	ctx := context.Background()
	vm := newFakeMicroVM(t)
	defDir := t.TempDir()
	writeTestFile(t, filepath.Join(defDir, runtimekit.TeamSetupScript), "#!/bin/sh\necho 'engine digest mismatch' >&2\nexit 3\n", 0o755)

	ex, err := NewWithRunner("sbx", Config{}, vm.run)
	if err != nil {
		t.Fatal(err)
	}
	sp := spec(t, "run-fail", core.NetworkPolicy{})
	sp.EnvironmentName = "main"
	sp.DefinitionDir = defDir
	ws, err := ex.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	_, err = ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", "echo agent-ran"}})
	if err == nil || !strings.Contains(err.Error(), "team setup") || !strings.Contains(err.Error(), "engine digest mismatch") {
		t.Fatalf("Start err = %v, want team setup error with stderr", err)
	}
	for _, c := range vm.calls {
		if isAgentExec(c) {
			t.Fatalf("agent exec must not run after team setup failure: %v", c)
		}
	}
}

func TestTeamSetupFallsBackToPreflightWhenAbsent(t *testing.T) {
	ctx := context.Background()
	f := &fakeSBX{}
	ex := newExec(t, Config{}, f)
	sp := spec(t, "run-legacy", core.NetworkPolicy{})
	sp.EnvironmentName = "main"
	// DefinitionDir has no setup.sh -> must fall back to common.Containers.Preflight.
	ws, err := ex.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "codex"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := ex.Collect(ctx, ws); err != nil {
		t.Fatal(err)
	}
	var sawLegacySetup, sawCheck bool
	for _, c := range f.find("exec") {
		j := strings.Join(c, " ")
		if strings.Contains(j, common.EngineBinPath) && strings.Contains(j, "setup") {
			sawLegacySetup = true
		}
		if strings.Contains(j, "command -v 'codex'") {
			sawCheck = true
		}
	}
	if !sawLegacySetup || !sawCheck {
		t.Fatalf("expected legacy Preflight fallback (setup=%v, check=%v), calls=%q", sawLegacySetup, sawCheck, f.calls)
	}
}

func TestTeamSetupRestrictedNetworkWithStagedArtifacts(t *testing.T) {
	ctx := context.Background()

	t.Run("network_none_uses_FACTORY_OFFLINE_with_staged_cache", func(t *testing.T) {
		vm := newFakeMicroVM(t)
		_, _, setupLog := stageCachedEngineAndTool(t, vm.vmCache, "0.9.0", "cachedtool")

		defDir := t.TempDir()
		writeTestFile(t, filepath.Join(defDir, "factory.yaml"), "engine: \"0.9.0\"\n", 0o644)
		writeTestFile(t, filepath.Join(defDir, runtimekit.TeamSetupScript), readRealSetupScript(t), 0o755)

		ex, err := NewWithRunner("sbx", Config{}, vm.run)
		if err != nil {
			t.Fatal(err)
		}
		sp := spec(t, "run-offline", core.NetworkPolicy{Mode: "none"})
		sp.EnvironmentName = "main"
		sp.DefinitionDir = defDir
		ws, err := ex.Prepare(ctx, sp)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", "cachedtool"}}); err != nil {
			t.Fatalf("Start offline with staged cache: %v", err)
		}
		out, err := ex.Collect(ctx, ws)
		if err != nil || out.State != core.RunStateSucceeded || out.Stdout != "cachedtool-from-vm-cache" {
			t.Fatalf("Collect = %+v, err=%v", out, err)
		}
		box := vm.boxes["factory-sbx-run-offline"]
		if box == nil || !box.denyNetwork || len(box.allowPolicy) != 0 {
			t.Fatalf("expected --deny-network with no allowlist, box=%+v", box)
		}
		// Real setup.sh must have forwarded --offline to `factory setup`.
		if raw, err := os.ReadFile(setupLog); err != nil || !strings.Contains(string(raw), "--offline") {
			t.Fatalf("expected --offline in factory setup call, got %q (err=%v)", string(raw), err)
		}
	})

	t.Run("network_none_fails_when_staged_artifact_missing", func(t *testing.T) {
		vm := newFakeMicroVM(t) // empty cache: no staged engine binary
		defDir := t.TempDir()
		writeTestFile(t, filepath.Join(defDir, "factory.yaml"), "engine: \"0.9.0\"\n", 0o644)
		writeTestFile(t, filepath.Join(defDir, runtimekit.TeamSetupScript), readRealSetupScript(t), 0o755)

		ex, err := NewWithRunner("sbx", Config{}, vm.run)
		if err != nil {
			t.Fatal(err)
		}
		sp := spec(t, "run-offline-miss", core.NetworkPolicy{Mode: "none"})
		sp.EnvironmentName = "main"
		sp.DefinitionDir = defDir
		ws, err := ex.Prepare(ctx, sp)
		if err != nil {
			t.Fatal(err)
		}
		_, err = ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "true"})
		if err == nil || !strings.Contains(err.Error(), "FACTORY_OFFLINE") {
			t.Fatalf("want FACTORY_OFFLINE failure when cache is missing, got %v", err)
		}
	})

	t.Run("network_allowlist_applies_policy_before_setup_with_staged_cache", func(t *testing.T) {
		vm := newFakeMicroVM(t)
		_, _, setupLog := stageCachedEngineAndTool(t, vm.vmCache, "0.9.0", "allowtool")

		defDir := t.TempDir()
		writeTestFile(t, filepath.Join(defDir, "factory.yaml"), "engine: \"0.9.0\"\n", 0o644)
		writeTestFile(t, filepath.Join(defDir, runtimekit.TeamSetupScript), readRealSetupScript(t), 0o755)

		ex, err := NewWithRunner("sbx", Config{}, vm.run)
		if err != nil {
			t.Fatal(err)
		}
		sp := spec(t, "run-allow", core.NetworkPolicy{Mode: "allowlist", Allow: []string{"github.com", "objects.githubusercontent.com"}})
		sp.EnvironmentName = "main"
		sp.DefinitionDir = defDir
		ws, err := ex.Prepare(ctx, sp)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", "allowtool"}}); err != nil {
			t.Fatalf("Start allowlist: %v", err)
		}
		out, err := ex.Collect(ctx, ws)
		if err != nil || out.State != core.RunStateSucceeded || out.Stdout != "allowtool-from-vm-cache" {
			t.Fatalf("Collect = %+v, err=%v", out, err)
		}
		box := vm.boxes["factory-sbx-run-allow"]
		if box == nil || box.denyNetwork || len(box.allowPolicy) != 1 || box.allowPolicy[0] != "github.com,objects.githubusercontent.com" {
			t.Fatalf("unexpected allowlist box state: %+v", box)
		}
		// Policy allow must precede setup.sh exec, and allowlist must not force --offline.
		policyIdx, setupIdx := -1, -1
		for i, c := range vm.calls {
			if c[0] == "policy" && policyIdx == -1 {
				policyIdx = i
			}
			if c[0] == "exec" && strings.Contains(strings.Join(c, " "), runtimekit.TeamSetupScript) && setupIdx == -1 {
				setupIdx = i
			}
		}
		if policyIdx == -1 || setupIdx == -1 || policyIdx > setupIdx {
			t.Fatalf("expected policy allow before setup.sh (policy=%d, setup=%d)", policyIdx, setupIdx)
		}
		if raw, err := os.ReadFile(setupLog); err != nil || strings.Contains(string(raw), "--offline") {
			t.Fatalf("allowlist should not force --offline, got %q (err=%v)", string(raw), err)
		}
	})
}

func TestSandboxReuseIsolatesConsecutiveNodesAndKeepsCheckoutClean(t *testing.T) {
	ctx := context.Background()
	vm := newFakeMicroVM(t)
	stageCachedEngineAndTool(t, vm.vmCache, "0.9.0", "teamtool")

	defDir := t.TempDir()
	writeTestFile(t, filepath.Join(defDir, "factory.yaml"), "engine: \"0.9.0\"\n", 0o644)
	writeTestFile(t, filepath.Join(defDir, runtimekit.TeamSetupScript), readRealSetupScript(t), 0o755)

	src := t.TempDir()
	rw := bareRepo(t, src, "app")

	ex, err := NewWithRunner("sbx", Config{
		Config: common.Config{Checkout: "container", Reuse: true, Network: core.NetworkPolicy{Mode: "none"}},
	}, vm.run)
	if err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	taskRoot := filepath.Join(stateDir, "tasks", "main-T-42")
	makeSpec := func(runID core.RunID, detach bool) (runtimekit.WorkspaceSpec, string) {
		base := filepath.Join(taskRoot, "runs", string(runID))
		cfgDir, skillsDir := filepath.Join(base, "cfg"), filepath.Join(base, "skills")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(skillsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		promptPath := filepath.Join(cfgDir, "prompt.md")
		return runtimekit.WorkspaceSpec{
			FactoryName:     "demo",
			RunID:           runID,
			EnvironmentName: "main",
			TaskKey:         "main-T-42",
			TaskRoot:        taskRoot,
			Branch:          "factory/T-42",
			Detach:          detach,
			StateDir:        stateDir,
			ConfigDir:       cfgDir,
			SkillsDir:       skillsDir,
			DefinitionDir:   defDir,
			Environment: core.EnvironmentSpec{
				Repos: []core.RepoSpec{{Name: "app", URL: rw, Branch: "main", Write: true}},
			},
		}, promptPath
	}

	// Node 1: dev (creates task sandbox, commits a code change, writes zero Factory artifacts).
	sp1, prompt1 := makeSpec("run-1", false)
	writeTestFile(t, filepath.Join(sp1.SkillsDir, "dev-node", "SKILL.md"), "# Dev node skill\n", 0o644)
	writeTestFile(t, prompt1, "implement task 42", 0o644)
	ws1, err := ex.Prepare(ctx, sp1)
	if err != nil {
		t.Fatalf("Prepare 1: %v", err)
	}
	devScript := `set -eu
prompt=$(cat)
test "$prompt" = "implement task 42"
test "$FACTORY_RUN_ID" = "run-1"
test "$FACTORY_NODE" = "dev"
test "$FACTORY_STAGE" = "implement"
test -z "${FACTORY_RUN:-}"
test "$DEV_ONLY" = "from-dev"
test -f "$FACTORY_SKILLS_DIR/dev-node/SKILL.md"
echo "dev-code" > change.txt
git add change.txt
git commit --quiet -m "dev change"
echo "dev-ok:$(teamtool)"
`
	if _, err := ex.Start(ctx, ws1, runtimekit.AgentCmd{
		Binary: "sh", Args: []string{"-c", devScript}, PromptFile: prompt1,
		Env: map[string]string{
			"FACTORY_DIR":        defDir,
			"FACTORY_ENV":        "main",
			"FACTORY_RUN_ID":     "run-1",
			"FACTORY_NODE":       "dev",
			"FACTORY_STAGE":      "implement",
			"FACTORY_SKILLS_DIR": ws1.SkillsDir,
			"DEV_ONLY":           "from-dev",
		},
	}); err != nil {
		t.Fatalf("Start 1: %v", err)
	}
	out1, err := ex.Collect(ctx, ws1)
	if err != nil || out1.State != core.RunStateSucceeded || out1.Stdout != "dev-ok:teamtool-from-vm-cache" {
		t.Fatalf("Collect 1 = %+v, err=%v", out1, err)
	}
	if err := ex.VerifyHygiene(ctx, ws1); err != nil {
		t.Fatalf("VerifyHygiene 1: %v", err)
	}
	if _, err := ex.PushBranch(ctx, ws1, "factory/T-42"); err != nil {
		t.Fatalf("PushBranch 1: %v", err)
	}
	if err := ex.Teardown(ctx, "run-1"); err != nil {
		t.Fatalf("Teardown 1: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws1.ConfigDir, "env.sh")); !os.IsNotExist(err) {
		t.Fatalf("run-1 env.sh should be removed on Teardown, err=%v", err)
	}
	if err := ex.StopTask(ctx, "main-T-42"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}

	// Node 2: review (reuses the same task sandbox, sees ONLY review env/skills/prompt and clean checkout).
	sp2, prompt2 := makeSpec("run-2", true)
	writeTestFile(t, filepath.Join(sp2.SkillsDir, "review-node", "SKILL.md"), "# Review node skill\n", 0o644)
	writeTestFile(t, prompt2, "review task 42", 0o644)
	ws2, err := ex.Prepare(ctx, sp2)
	if err != nil {
		t.Fatalf("Prepare 2: %v", err)
	}
	reviewScript := `set -eu
prompt=$(cat)
test "$prompt" = "review task 42"
test "$FACTORY_RUN_ID" = "run-2"
test "$FACTORY_NODE" = "review"
test "$FACTORY_STAGE" = "in-review"
test -z "${FACTORY_RUN:-}"
test -z "${DEV_ONLY:-}"
test -f "$FACTORY_SKILLS_DIR/review-node/SKILL.md"
test ! -e "$FACTORY_SKILLS_DIR/dev-node"
test ! -e .factory
test ! -e env.sh
test -z "$(git status --porcelain --ignored)"
test "$(cat change.txt)" = "dev-code"
echo "review-ok:$(factory)"
`
	if _, err := ex.Start(ctx, ws2, runtimekit.AgentCmd{
		Binary: "sh", Args: []string{"-c", reviewScript}, PromptFile: prompt2,
		Env: map[string]string{
			"FACTORY_DIR":        defDir,
			"FACTORY_ENV":        "main",
			"FACTORY_RUN_ID":     "run-2",
			"FACTORY_NODE":       "review",
			"FACTORY_STAGE":      "in-review",
			"FACTORY_SKILLS_DIR": ws2.SkillsDir,
		},
	}); err != nil {
		t.Fatalf("Start 2: %v", err)
	}
	out2, err := ex.Collect(ctx, ws2)
	if err != nil || out2.State != core.RunStateSucceeded || out2.Stdout != "review-ok:factory-from-vm-cache-0.9.0" {
		t.Fatalf("Collect 2 = %+v, err=%v", out2, err)
	}
	if err := ex.VerifyHygiene(ctx, ws2); err != nil {
		t.Fatalf("VerifyHygiene 2: %v", err)
	}
	if err := ex.Teardown(ctx, "run-2"); err != nil {
		t.Fatalf("Teardown 2: %v", err)
	}

	// Verify sandbox was genuinely reused once and created without stale FACTORY_RUN.
	creates := 0
	for _, c := range vm.calls {
		if c[0] == "create" {
			creates++
			if strings.Contains(strings.Join(c, " "), "FACTORY_RUN=") {
				t.Fatalf("reused task sandbox must not bake FACTORY_RUN at create time: %v", c)
			}
		}
	}
	if creates != 1 {
		t.Fatalf("creates = %d, want 1 (sandbox reused across both nodes)", creates)
	}
	// Verify project checkout on disk contains zero Factory artifacts.
	box := vm.boxes["factory-sbx-task-main-T-42"]
	entries, err := os.ReadDir(filepath.Join(box.workspaceRoot, "app"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		if strings.Contains(strings.ToLower(ent.Name()), "factory") || ent.Name() == "env.sh" {
			t.Fatalf("unexpected Factory artifact in project checkout: %s", ent.Name())
		}
	}
}

func TestTeamSetupSkipsHostToolImageBuild(t *testing.T) {
	ctx := context.Background()
	vm := newFakeMicroVM(t)
	stageCachedEngineAndTool(t, vm.vmCache, "0.9.0", "teamtool")

	defDir := t.TempDir()
	writeTestFile(t, filepath.Join(defDir, "factory.yaml"), "engine: \"0.9.0\"\n", 0o644)
	writeTestFile(t, filepath.Join(defDir, runtimekit.TeamSetupScript), readRealSetupScript(t), 0o755)

	dockerCalls := 0
	ex, err := NewWithRunner("sbx", Config{
		Config:   common.Config{Checkout: "container"},
		Template: "docker.io/sbx/shell:1",
	}, vm.run)
	if err != nil {
		t.Fatal(err)
	}
	ex.docker = func(_ context.Context, _ ...string) (Result, error) {
		dockerCalls++
		return Result{}, nil
	}

	sp := spec(t, "run-tmpl", core.NetworkPolicy{Mode: "none"})
	sp.EnvironmentName = "main"
	sp.DefinitionDir = defDir
	sp.Tools = []runtimekit.Tool{{Name: "teamtool", Spec: runtimekit.ToolSpec{Script: "teamtool.sh"}, Dir: defDir}}
	ws, err := ex.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ex.Start(ctx, ws, runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", "teamtool"}}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	out, err := ex.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateSucceeded || out.Stdout != "teamtool-from-vm-cache" {
		t.Fatalf("Collect = %+v, err=%v", out, err)
	}
	if dockerCalls != 0 {
		t.Fatalf("dockerCalls = %d, want 0 (setup.sh runs inside microVM, no host tool image build)", dockerCalls)
	}
}
