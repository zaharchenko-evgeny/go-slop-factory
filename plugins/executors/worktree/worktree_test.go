package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// bareRepo creates a bare repo on branch main with one committed file.
func bareRepo(t *testing.T, root, name string) string {
	t.Helper()
	seed := filepath.Join(root, name+"-seed")
	bare := filepath.Join(root, name+".git")
	if err := os.MkdirAll(seed, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, seed, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, seed, "add", ".")
	gitRun(t, seed, "commit", "-m", "init")
	gitRun(t, root, "clone", "--bare", seed, bare)
	return bare
}

func newSpec(t *testing.T, id string, repos ...core.RepoSpec) runtimekit.WorkspaceSpec {
	t.Helper()
	state := t.TempDir()
	run := filepath.Join(state, "runs", id)
	return runtimekit.WorkspaceSpec{
		FactoryName: "fx", RunID: core.RunID(id), Branch: "factory/t-1", StateDir: state,
		Environment: core.EnvironmentSpec{Repos: repos},
		SkillsDir:   filepath.Join(run, "skills"), ConfigDir: filepath.Join(run, "config"),
	}
}

func shell(script string, env map[string]string) runtimekit.AgentCmd {
	return runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", script}, Env: env}
}

func mustNew(t *testing.T, cfg Config) *Executor {
	t.Helper()
	return newExecutor("fx", cfg)
}

func TestCapsAndName(t *testing.T) {
	e := mustNew(t, Config{})
	if e.Name() != "fx" {
		t.Fatalf("name = %q", e.Name())
	}
	if c := e.Caps(); c.Isolation != "host" || c.NetworkPolicy || c.ReadOnlyMount {
		t.Fatalf("caps = %+v", c)
	}
}

func TestRunCollectsOutputAndLog(t *testing.T) {
	ctx := context.Background()
	e := mustNew(t, Config{})
	spec := newSpec(t, "r1")
	ws, err := e.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e.book.Get("r1"); !ok || e.proc("r1") != nil {
		t.Fatal("run is not pending before start")
	}
	script := `echo out-line; echo err-line >&2; pwd -P`
	h, err := e.Start(ctx, ws, shell(script, nil))
	if err != nil {
		t.Fatal(err)
	}
	if h.RunID != "r1" || h.ExternalID == "" {
		t.Fatalf("handle = %+v", h)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != core.RunStateSucceeded || out.ExitCode != 0 {
		t.Fatalf("state=%s exit=%d", out.State, out.ExitCode)
	}
	wd, _ := filepath.EvalSymlinks(ws.WorkDir)
	if !strings.Contains(out.Stdout, "out-line") || !strings.Contains(out.Stdout, wd) {
		t.Fatalf("stdout = %q (want cwd %s)", out.Stdout, wd)
	}
	if strings.Contains(out.Stdout, "err-line") || !strings.Contains(out.Stderr, "err-line") {
		t.Fatalf("streams mixed: stdout=%q stderr=%q", out.Stdout, out.Stderr)
	}
	log, err := os.ReadFile(filepath.Join(spec.StateDir, "logs", "r1", "output.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "out-line") || !strings.Contains(string(log), "err-line") {
		t.Fatalf("log = %q", log)
	}
}

func TestFailureExitCode(t *testing.T) {
	ctx := context.Background()
	e := mustNew(t, Config{})
	ws, err := e.Prepare(ctx, newSpec(t, "r2"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(ctx, ws, shell("exit 3", nil)); err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != core.RunStateFailed || out.ExitCode != 3 {
		t.Fatalf("out = %+v", out)
	}
}

func TestEnvIsFilteredAndToolPathPrepended(t *testing.T) {
	ctx := context.Background()
	t.Setenv("LEAKED_TOKEN", "hunter2")
	t.Setenv("PASSED_VAR", "yes")
	t.Setenv("HOST_SECRET_SRC", "s3cret")
	e := mustNew(t, Config{Env: []string{"PASSED_VAR", "LITERAL=1"}, Secrets: map[string]string{"API_KEY": "HOST_SECRET_SRC"}})
	spec := newSpec(t, "r4")
	toolDir := t.TempDir()
	spec.DefinitionDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(spec.DefinitionDir, runtimekit.TeamSetupScript), []byte("echo '"+toolDir+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws, err := e.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(toolDir, "mytool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho tool-ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(ctx, ws, shell("env; mytool", map[string]string{"AGENT_VAR": "a"})); err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.Stdout, "LEAKED_TOKEN") || strings.Contains(out.Stdout, "hunter2") {
		t.Fatalf("host env leaked:\n%s", out.Stdout)
	}
	engineDir := filepath.Join(ws.ConfigDir, "bin")
	for _, want := range []string{"PASSED_VAR=yes", "LITERAL=1", "API_KEY=s3cret", "AGENT_VAR=a", "tool-ran", "PATH=" + engineDir + ":" + toolDir + ":"} {
		if !strings.Contains(out.Stdout, want) {
			t.Errorf("missing %q in:\n%s", want, out.Stdout)
		}
	}
}

func TestPromptFileIsStdin(t *testing.T) {
	ctx := context.Background()
	e := mustNew(t, Config{})
	ws, _ := e.Prepare(ctx, newSpec(t, "r5"))
	pf := filepath.Join(t.TempDir(), "prompt.md")
	if err := os.WriteFile(pf, []byte("hello prompt"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := runtimekit.AgentCmd{Binary: "cat", PromptFile: pf}
	if _, err := e.Start(ctx, ws, cmd); err != nil {
		t.Fatal(err)
	}
	out, _ := e.Collect(ctx, ws)
	if out.Stdout != "hello prompt" {
		t.Fatalf("stdout = %q", out.Stdout)
	}
}

func TestStartErrors(t *testing.T) {
	ctx := context.Background()
	e := mustNew(t, Config{})
	if _, err := e.Start(ctx, runtimekit.Workspace{RunID: "nope"}, shell("true", nil)); err == nil {
		t.Fatal("want error for unprepared run")
	}
	ws, _ := e.Prepare(ctx, newSpec(t, "r6"))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "definitely-not-a-binary-xyz"}); err == nil {
		t.Fatal("want error for missing binary")
	}
	if _, err := e.Start(ctx, ws, shell("sleep 5", nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(ctx, ws, shell("true", nil)); err == nil {
		t.Fatal("want error for second concurrent start")
	}
	_ = e.Teardown(ctx, "r6")
}

func TestStopKillsProcessGroup(t *testing.T) {
	ctx := context.Background()
	e := mustNew(t, Config{})
	ws, _ := e.Prepare(ctx, newSpec(t, "r7"))
	if _, err := e.Start(ctx, ws, shell("sleep 30 & sleep 30; wait", nil)); err != nil {
		t.Fatal(err)
	}
	if p := e.proc("r7"); p == nil {
		t.Fatal("run has no process after start")
	} else {
		select {
		case <-p.done:
			t.Fatal("run finished before stop")
		default:
		}
	}
	began := time.Now()
	if err := e.Stop(ctx, "r7"); err != nil {
		t.Fatal(err)
	}
	if time.Since(began) > 10*time.Second {
		t.Fatal("Stop took too long")
	}
	out, err := e.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateCancelled {
		t.Fatalf("collect = %+v, %v", out, err)
	}
	if err := e.Stop(ctx, "r7"); err != nil {
		t.Fatalf("second stop: %v", err)
	}
}

func TestTimeoutFailsTheRun(t *testing.T) {
	ctx := context.Background()
	e := mustNew(t, Config{TimeoutSec: 1})
	ws, _ := e.Prepare(ctx, newSpec(t, "r8"))
	if _, err := e.Start(ctx, ws, shell("sleep 30", nil)); err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != core.RunStateFailed || !strings.Contains(out.Stderr, "timed out") {
		t.Fatalf("out = %+v", out)
	}
}

func TestCollectHonoursContext(t *testing.T) {
	e := mustNew(t, Config{})
	ws, _ := e.Prepare(context.Background(), newSpec(t, "r9"))
	if _, err := e.Start(context.Background(), ws, shell("sleep 30", nil)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := e.Collect(ctx, ws); err == nil {
		t.Fatal("want context error")
	}
	_ = e.Teardown(context.Background(), "r9")
}

func TestMultiRepoWorkspaceTeardownAndList(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	rw, ro := bareRepo(t, src, "rw"), bareRepo(t, src, "ro")
	e := mustNew(t, Config{})
	spec := newSpec(t, "r10",
		core.RepoSpec{Name: "rw-repo", URL: rw, Branch: "main", Write: true},
		core.RepoSpec{Name: "ro-repo", URL: ro, Branch: "main"})
	ws, err := e.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if ws.WriteRepo != "rw-repo" || !ws.ReadOnlySet["ro-repo"] || filepath.Base(ws.WorkDir) != "rw-repo" {
		t.Fatalf("ws = %+v", ws)
	}
	if _, err := e.Start(ctx, ws, shell("cat ../ro-repo/README.md; git rev-parse --abbrev-ref HEAD", nil)); err != nil {
		t.Fatal(err)
	}
	out, _ := e.Collect(ctx, ws)
	if !strings.Contains(out.Stdout, "ro\n") || !strings.Contains(out.Stdout, "factory/t-1") {
		t.Fatalf("stdout = %q (exit %d, stderr %q)", out.Stdout, out.ExitCode, out.Stderr)
	}
	ids, _ := e.List(ctx)
	if len(ids) != 1 || ids[0] != "r10" {
		t.Fatalf("list = %v", ids)
	}
	if err := e.Teardown(ctx, "r10"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ws.RootDir); !os.IsNotExist(err) {
		t.Fatalf("workspace root still exists: %v", err)
	}
	if ids, _ := e.List(ctx); len(ids) != 0 {
		t.Fatalf("list after teardown = %v", ids)
	}
	if out, _ := e.Collect(ctx, ws); out.State != core.RunStateLost {
		t.Fatalf("state of torn-down run = %s", out.State)
	}
	if err := e.Teardown(ctx, "r10"); err != nil {
		t.Fatalf("teardown is not idempotent: %v", err)
	}
}

func TestNewDecodesEveryConfigKey(t *testing.T) {
	var ec runtimekit.ExecutorConfig
	if err := yaml.Unmarshal([]byte(`
type: worktree
timeout: 600
secrets: {API_KEY: HOST_TOKEN}
env: [EXTRA=1, PASSED]
network: {mode: allowlist, allow: [github.com]}
`), &ec); err != nil {
		t.Fatal(err)
	}
	e, err := New("fx", ec)
	if err != nil {
		t.Fatal(err)
	}
	want := Config{TimeoutSec: 600, Secrets: map[string]string{"API_KEY": "HOST_TOKEN"},
		Env: []string{"EXTRA=1", "PASSED"}, Network: core.NetworkPolicy{Mode: "allowlist", Allow: []string{"github.com"}}}
	if !reflect.DeepEqual(e.cfg, want) {
		t.Fatalf("cfg = %+v, want %+v", e.cfg, want)
	}
}

func TestWorktreeKittest(t *testing.T) {
	kittest.Run(t, func(t *testing.T) kittest.Harness {
		e := mustNew(t, Config{})
		var mu sync.Mutex
		gateDirs := map[core.RunID]string{}
		return kittest.Harness{
			Executor: e,
			Spec: func(id core.RunID) runtimekit.WorkspaceSpec {
				sp := newSpec(t, string(id))
				mu.Lock()
				gateDirs[id] = sp.ConfigDir
				mu.Unlock()
				return sp
			},
			RunCmd: func(runtimekit.Workspace) runtimekit.AgentCmd { return shell("true", nil) },
			LongCmd: func(ws runtimekit.Workspace) runtimekit.AgentCmd {
				return shell(`while [ ! -f "$GATE_DIR/go" ]; do sleep 0.02; done`, map[string]string{"GATE_DIR": ws.ConfigDir})
			},
			ReleaseLong: func(id core.RunID) {
				mu.Lock()
				dir := gateDirs[id]
				mu.Unlock()
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, "go"), []byte("1"), 0o644)
			},
		}
	})
}

func TestWorktreeCmdWorkDirOverrideAndStopByPIDFile(t *testing.T) {
	ctx := context.Background()
	e := mustNew(t, Config{})
	sp := newSpec(t, "wd-1")
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(ws.RootDir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := shell("pwd -P", nil)
	cmd.WorkDir = sub
	if _, err := e.Start(ctx, ws, cmd); err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	realSub, _ := filepath.EvalSymlinks(sub)
	if strings.TrimSpace(out.Stdout) != realSub {
		t.Fatalf("pwd = %q, want %q", strings.TrimSpace(out.Stdout), realSub)
	}
	if err := e.Teardown(ctx, ws.RunID); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareRunsTheEnvironmentSetupScript(t *testing.T) {
	defDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(defDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(defDir, "scripts", "setup.sh")
	if err := os.WriteFile(script, []byte("pwd > setup-cwd.txt\ntouch setup-ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := newSpec(t, "r-setup")
	spec.DefinitionDir = defDir
	spec.Environment.Setup = "scripts/setup.sh"
	e := mustNew(t, Config{})
	ws, err := e.Prepare(context.Background(), spec)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws.RootDir, "setup-ran")); err != nil {
		t.Fatalf("the setup script did not run in the workspace: %v", err)
	}
	wantRoot, err := filepath.EvalSymlinks(ws.RootDir)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(ws.RootDir, "setup-cwd.txt")); err != nil || strings.TrimSpace(string(b)) != wantRoot {
		t.Fatalf("setup script cwd = %q, %v; want %q", strings.TrimSpace(string(b)), err, wantRoot)
	}
}

func TestPrepareFailsWhenTheEnvironmentSetupScriptFails(t *testing.T) {
	defDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(defDir, "setup.sh"), []byte("echo broken-deps >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	spec := newSpec(t, "r-setup-fail")
	spec.DefinitionDir = defDir
	spec.Environment.Setup = "setup.sh"
	if _, err := mustNew(t, Config{}).Prepare(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "broken-deps") {
		t.Fatalf("Prepare with a failing setup script = %v, want an error carrying its output", err)
	}
}

// The environment setup script runs after team setup with its bin dirs on PATH, and an environment
// that names setup.sh itself does not run it twice.
func TestPrepareRunsTheEnvironmentSetupScriptAfterTeamSetup(t *testing.T) {
	defDir, teamBin := t.TempDir(), t.TempDir()
	count := filepath.Join(t.TempDir(), "team-runs")
	if err := os.WriteFile(filepath.Join(teamBin, "teamtool"), []byte("#!/bin/sh\necho team\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	team := "echo run >> '" + count + "'\necho '" + teamBin + "'\n"
	if err := os.WriteFile(filepath.Join(defDir, runtimekit.TeamSetupScript), []byte(team), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defDir, "warm.sh"), []byte("teamtool > warm-out\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, setup := range []string{"warm.sh", runtimekit.TeamSetupScript} {
		spec := newSpec(t, "r-team-"+strings.TrimSuffix(setup, ".sh"))
		spec.DefinitionDir, spec.Environment.Setup = defDir, setup
		ws, err := mustNew(t, Config{}).Prepare(context.Background(), spec)
		if err != nil {
			t.Fatalf("Prepare with setup %s: %v", setup, err)
		}
		if setup == "warm.sh" {
			if b, err := os.ReadFile(filepath.Join(ws.RootDir, "warm-out")); err != nil || strings.TrimSpace(string(b)) != "team" {
				t.Fatalf("warm.sh did not see the team tool: %q, %v", b, err)
			}
		}
	}
	if b, _ := os.ReadFile(count); strings.Count(string(b), "run") != 2 {
		t.Fatalf("setup.sh ran %d times over two runs, want 2", strings.Count(string(b), "run"))
	}
}

func TestPrepareLinksTheRunningEngine(t *testing.T) {
	e := mustNew(t, Config{})
	ws, err := e.Prepare(context.Background(), newSpec(t, "r-engine"))
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(ws.ConfigDir, "bin", "factory")
	if got, err := os.Readlink(link); err != nil {
		t.Fatalf("engine link: %v", err)
	} else if exe, _ := os.Executable(); got != exe {
		t.Fatalf("engine link = %q, want %q", got, exe)
	}
}
