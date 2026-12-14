package docker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
	fn    func(args []string) (Result, error)
}

func (f *fakeRunner) run(ctx context.Context, args ...string) (Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	fn := f.fn
	f.mu.Unlock()
	if fn == nil {
		return Result{}, nil
	}
	return fn(args)
}

func (f *fakeRunner) last() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func (f *fakeRunner) count(verb string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if len(c) > 0 && c[0] == verb {
			n++
		}
	}
	return n
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func bareRepo(t *testing.T, root, name string) string {
	t.Helper()
	seed, bare := filepath.Join(root, name+"-seed"), filepath.Join(root, name+".git")
	if err := os.MkdirAll(seed, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, seed, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "f"), []byte(name), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, seed, "add", ".")
	gitRun(t, seed, "commit", "-m", "init")
	gitRun(t, root, "clone", "--bare", seed, bare)
	return bare
}

func spec(t *testing.T, id string, net core.NetworkPolicy, repos ...core.RepoSpec) runtimekit.WorkspaceSpec {
	t.Helper()
	state := t.TempDir()
	run := filepath.Join(state, "runs", id)
	return runtimekit.WorkspaceSpec{
		FactoryName: "fx", RunID: core.RunID(id), Branch: "factory/t-1", StateDir: state,
		Environment: core.EnvironmentSpec{Repos: repos, Network: net},
		SkillsDir:   filepath.Join(run, "skills"), ConfigDir: filepath.Join(run, "config"),
		DefinitionDir: t.TempDir(),
	}
}

func newExec(t *testing.T, cfg Config, fr *fakeRunner) *Executor {
	t.Helper()
	e, err := NewWithRunner("fx", cfg, fr.run)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestNewRequiresImageOrDockerfile(t *testing.T) {
	if _, err := New("x", runtimekit.ExecutorConfig{Type: Type}); err == nil {
		t.Fatal("want error without image")
	}
}

func TestCaps(t *testing.T) {
	e := newExec(t, Config{Image: "img"}, &fakeRunner{})
	want := runtimekit.Caps{Isolation: "container", NetworkPolicy: true, ReadOnlyMount: true}
	if e.Caps() != want {
		t.Fatalf("caps = %+v", e.Caps())
	}
}

func TestStartBuildsExactDockerRunArgs(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	rw, ro := bareRepo(t, src, "rw"), bareRepo(t, src, "ro")
	fr := &fakeRunner{fn: func(args []string) (Result, error) { return Result{Stdout: "cid123"}, nil }}
	t.Setenv("HOST_TOKEN", "tok")
	e := newExec(t, Config{Image: "factory/agent:1", CPUs: 2, Memory: "4g",
		Config: common.Config{Env: []string{"EXTRA=1"}, Secrets: map[string]string{"API_KEY": "HOST_TOKEN"}}}, fr)
	sp := spec(t, "run-1", core.NetworkPolicy{Mode: "none"},
		core.RepoSpec{Name: "app", URL: rw, Branch: "main", Write: true},
		core.RepoSpec{Name: "docs", URL: ro, Branch: "main"})
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	cmd := runtimekit.AgentCmd{Binary: "claude", Args: []string{"-p", "--model", "m"}, Env: map[string]string{"FACTORY_RUN_ID": "run-1"}, PromptFile: filepath.Join(ws.ConfigDir, "prompt.md")}
	h, err := e.Start(ctx, ws, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if h.ExternalID != "cid123" || h.RunID != "run-1" {
		t.Fatalf("handle = %+v", h)
	}
	secrets, err := os.ReadFile(filepath.Join(ws.ConfigDir, "secrets.env"))
	if want := "API_KEY=tok\nEXTRA=1\nFACTORY_RUN_ID=run-1\n"; err != nil || string(secrets) != want {
		t.Fatalf("secrets.env = %q, %v", secrets, err)
	}
	if st, _ := os.Stat(filepath.Join(ws.ConfigDir, "secrets.env")); st.Mode().Perm() != 0o600 {
		t.Fatalf("secrets.env mode = %v", st.Mode())
	}
	mirrors := filepath.Join(sp.StateDir, "mirrors")
	want := []string{"run", "-d",
		"--name", "factory-fx-run-1",
		"--label", "factory.name=fx",
		"--label", "factory.run=run-1",
		"--network=none",
		"--cpus", "2", "--memory", "4g",
		"--user", strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid()),
		"-v", ws.RepoDirs["app"] + ":" + ws.RepoDirs["app"] + ":rw",
		"-v", ws.RepoDirs["docs"] + ":" + ws.RepoDirs["docs"] + ":ro",
		"-v", ws.SkillsDir + ":" + ws.SkillsDir + ":ro",
		"-v", ws.ConfigDir + ":" + ws.ConfigDir + ":ro",
		"-v", sp.DefinitionDir + ":" + sp.DefinitionDir + ":ro",
		"-v", common.ToolsDir(sp, e.cfg.Config) + ":/opt/factory/tools:rw",
		"-v", mirrors + ":" + mirrors + ":rw",
		"-w", ws.RepoDirs["app"],
		"--env-file", filepath.Join(ws.ConfigDir, "secrets.env"),
		"factory/agent:1",
	}
	got := fr.last()
	if len(got) < len(want) || !reflect.DeepEqual(got[:len(want)], want) {
		t.Fatalf("docker args differ\n got: %q\nwant: %q", got, want)
	}
	// The host checkout has no exec channel before the agent, so the preflight is a prologue.
	tail := strings.Join(got[len(want):], " ")
	for _, part := range []string{
		"/opt/factory/bin/factory", "'setup'", "'--root' '/opt/factory/tools'", "'--offline'",
		"command -v 'claude'", `/opt/factory/tools/*/*/bin`, `exec "$@" < "$0" ` + cmd.PromptFile + " claude -p --model m",
	} {
		if !strings.Contains(tail, part) {
			t.Errorf("agent command lacks %q in:\n%s", part, tail)
		}
	}
	if !strings.HasPrefix(tail, "sh -c ") {
		t.Errorf("agent command is not a shell prologue: %s", tail)
	}
}

// Without a config dir there is no env-file: plain env falls back to -e, secrets are refused.
func TestStartWithoutConfigDir(t *testing.T) {
	ctx := context.Background()
	fr := &fakeRunner{}
	e := newExec(t, Config{Image: "img", Config: common.Config{Env: []string{"EXTRA=1"}}}, fr)
	ws, err := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{Mode: "open"}))
	if err != nil {
		t.Fatal(err)
	}
	ws.ConfigDir = ""
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "sh", Env: map[string]string{"ROLE_TOKEN": "x"}}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(fr.last(), " ")
	if strings.Contains(joined, "--env-file") || !strings.Contains(joined, "-e EXTRA=1 -e ROLE_TOKEN=x img") {
		t.Fatalf("docker args = %s", joined)
	}

	t.Setenv("HOST_TOKEN", "tok")
	e.cfg.Secrets = map[string]string{"API_KEY": "HOST_TOKEN"}
	ws2, err := e.Prepare(ctx, spec(t, "r2", core.NetworkPolicy{Mode: "open"}))
	if err != nil {
		t.Fatal(err)
	}
	ws2.ConfigDir = ""
	if _, err := e.Start(ctx, ws2, runtimekit.AgentCmd{Binary: "sh"}); err == nil || !strings.Contains(err.Error(), "secrets need a config dir") {
		t.Fatalf("Start with secrets and no config dir: %v", err)
	}
}

func TestStartRejectsMultilineEnvValue(t *testing.T) {
	ctx := context.Background()
	e := newExec(t, Config{Image: "img"}, &fakeRunner{})
	ws, err := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{Mode: "open"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "sh", Env: map[string]string{"BAD": "a\nb"}}); err == nil || !strings.Contains(err.Error(), "env BAD") {
		t.Fatalf("Start with multiline env: %v", err)
	}
}

func TestStartOmitsOptionalFlags(t *testing.T) {
	ctx := context.Background()
	fr := &fakeRunner{}
	e := newExec(t, Config{Image: "img"}, fr)
	ws, err := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{Mode: "open"}))
	if err != nil {
		t.Fatal(err)
	}
	h, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", "true"}})
	if err != nil {
		t.Fatal(err)
	}
	if h.ExternalID != "factory-fx-r" {
		t.Fatalf("fallback external id = %q", h.ExternalID)
	}
	joined := strings.Join(fr.last(), " ")
	for _, bad := range []string{"--network", "--cpus", "--memory", "--env-file", "mirrors"} {
		if strings.Contains(joined, bad) {
			t.Errorf("unexpected %q in %s", bad, joined)
		}
	}
	if !strings.HasSuffix(joined, `exec "$0" "$@" sh -c true`) {
		t.Errorf("command not appended without a prompt file: %s", joined)
	}
}

func TestExecutorNetworkPolicyApplies(t *testing.T) {
	ctx := context.Background()
	fr := &fakeRunner{}
	e := newExec(t, Config{Image: "img", Config: common.Config{Network: core.NetworkPolicy{Mode: "none"}}}, fr)
	ws, _ := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{}))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "true"}); err != nil {
		t.Fatal(err)
	}
	if !contains(fr.last(), "--network=none") {
		t.Fatalf("args = %q", fr.last())
	}
}

func contains(args []string, s string) bool {
	for _, a := range args {
		if a == s {
			return true
		}
	}
	return false
}

func TestAllowlistIsRefused(t *testing.T) {
	e := newExec(t, Config{Image: "img"}, &fakeRunner{})
	_, err := e.Prepare(context.Background(), spec(t, "r", core.NetworkPolicy{Mode: "allowlist", Allow: []string{"github.com"}}))
	if err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("err = %v", err)
	}
}

func TestStartRequiresPrepareAndPropagatesRunnerErrors(t *testing.T) {
	ctx := context.Background()
	fr := &fakeRunner{fn: func([]string) (Result, error) { return Result{}, errors.New("daemon down") }}
	e := newExec(t, Config{Image: "img"}, fr)
	if _, err := e.Start(ctx, runtimekit.Workspace{RunID: "x"}, runtimekit.AgentCmd{}); err == nil {
		t.Fatal("want error for unprepared run")
	}
	ws, _ := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{}))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err == nil || !strings.Contains(err.Error(), "daemon down") {
		t.Fatalf("err = %v", err)
	}
}

func TestDockerfileIsBuiltOnce(t *testing.T) {
	ctx := context.Background()
	fr := &fakeRunner{}
	df := filepath.Join(t.TempDir(), "Dockerfile")
	if err := os.WriteFile(df, []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hash, err := common.BuildContextHash(df)
	if err != nil {
		t.Fatal(err)
	}
	e := newExec(t, Config{Dockerfile: df}, fr)
	for _, id := range []string{"r1", "r2"} {
		ws, _ := e.Prepare(ctx, spec(t, id, core.NetworkPolicy{}))
		if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "true"}); err != nil {
			t.Fatal(err)
		}
	}
	if fr.count("build") != 1 {
		t.Fatalf("builds = %d", fr.count("build"))
	}
	if !contains(fr.last(), "factory-fx:"+hash) {
		t.Fatalf("run args = %q", fr.last())
	}
}

func TestCollectReadsExitAndLogs(t *testing.T) {
	ctx := context.Background()
	fr := &fakeRunner{}
	e := newExec(t, Config{Image: "img"}, fr)
	sp := spec(t, "r", core.NetworkPolicy{})
	ws, _ := e.Prepare(ctx, sp)
	fr.fn = func(args []string) (Result, error) {
		switch args[0] {
		case "wait":
			return Result{Stdout: "0"}, nil
		case "logs":
			return Result{Stdout: "hello", Stderr: "warn"}, nil
		}
		return Result{}, nil
	}
	out, err := e.Collect(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != core.RunStateSucceeded || out.Stdout != "hello" || out.Stderr != "warn" {
		t.Fatalf("out = %+v", out)
	}
	if b, _ := os.ReadFile(filepath.Join(sp.StateDir, "logs", "r", "output.log")); string(b) != "hellowarn" {
		t.Fatalf("output.log = %q", b)
	}
	if got := fr.calls[0]; !reflect.DeepEqual(got, []string{"wait", "factory-fx-r"}) {
		t.Fatalf("first call = %q", got)
	}

	fr.fn = func(args []string) (Result, error) {
		if args[0] == "wait" {
			return Result{Stdout: "137"}, nil
		}
		return Result{}, nil
	}
	out, err = e.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateFailed || out.ExitCode != 137 {
		t.Fatalf("failed run: %+v, %v", out, err)
	}
}

func TestCollectErrorPaths(t *testing.T) {
	ctx := context.Background()
	fr := &fakeRunner{}
	e := newExec(t, Config{Image: "img"}, fr)
	ws, _ := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{}))

	fr.fn = func(args []string) (Result, error) { return Result{Stdout: "not-a-number"}, nil }
	if _, err := e.Collect(ctx, ws); err == nil {
		t.Error("want error for garbage exit code")
	}
	fr.fn = func(args []string) (Result, error) {
		return Result{}, errors.New("Error: No such container: factory-fx-r")
	}
	out, err := e.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateLost {
		t.Errorf("missing container: %+v, %v", out, err)
	}
	fr.fn = func(args []string) (Result, error) { return Result{}, errors.New("boom") }
	if _, err := e.Collect(ctx, ws); err == nil {
		t.Error("want runner error")
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	fr.fn = func(args []string) (Result, error) { return Result{}, cctx.Err() }
	if _, err := e.Collect(cctx, ws); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestCollectTimeoutStopsContainer(t *testing.T) {
	ctx := context.Background()
	fr := &fakeRunner{}
	e := newExec(t, Config{Image: "img", Config: common.Config{TimeoutSec: 1}}, fr)
	ws, _ := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{}))
	// wait blocks like `docker wait` until the 1s timeout context fires.
	slow := func(ctx context.Context, args ...string) (Result, error) {
		fr.mu.Lock()
		fr.calls = append(fr.calls, append([]string(nil), args...))
		fr.mu.Unlock()
		if args[0] == "wait" {
			<-ctx.Done()
			return Result{}, ctx.Err()
		}
		return Result{}, nil
	}
	e.run = slow
	out, err := e.Collect(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != core.RunStateFailed || !strings.Contains(out.Stderr, "timed out") || fr.count("stop") != 1 {
		t.Fatalf("out = %+v, stops = %d", out, fr.count("stop"))
	}
}

func TestStopTeardownAndList(t *testing.T) {
	ctx := context.Background()
	fr := &fakeRunner{}
	e := newExec(t, Config{Image: "img"}, fr)
	sp := spec(t, "r", core.NetworkPolicy{})
	ws, _ := e.Prepare(ctx, sp)

	if err := e.Stop(ctx, "r"); err != nil {
		t.Fatal(err)
	}
	if got := fr.last(); !reflect.DeepEqual(got, []string{"stop", "-t", "10", "factory-fx-r"}) {
		t.Fatalf("stop args = %q", got)
	}
	fr.fn = func(args []string) (Result, error) {
		if args[0] == "wait" {
			return Result{Stdout: "143"}, nil
		}
		return Result{}, nil
	}
	if out, err := e.Collect(ctx, ws); err != nil || out.State != core.RunStateCancelled {
		t.Fatalf("state after stop = %+v, %v", out, err)
	}
	fr.fn = func([]string) (Result, error) {
		return Result{}, errors.New("Error response from daemon: No such container")
	}
	if err := e.Stop(ctx, "gone"); err != nil {
		t.Fatalf("stop of missing container: %v", err)
	}

	fr.fn = func(args []string) (Result, error) {
		if args[0] == "ps" {
			return Result{Stdout: "r1\n\nr2\n"}, nil
		}
		return Result{}, nil
	}
	ids, err := e.List(ctx)
	if err != nil || !reflect.DeepEqual(ids, []core.RunID{"r1", "r2"}) {
		t.Fatalf("list = %v, %v", ids, err)
	}
	if got := fr.last(); !reflect.DeepEqual(got, []string{"ps", "-a", "--filter", "label=factory.name=fx", "--format", `{{.Label "factory.run"}}`}) {
		t.Fatalf("ps args = %q", got)
	}

	if err := e.Teardown(ctx, "r"); err != nil {
		t.Fatal(err)
	}
	var sawRm bool
	for _, c := range fr.calls {
		if reflect.DeepEqual(c, []string{"rm", "-f", "factory-fx-r"}) {
			sawRm = true
		}
	}
	if !sawRm {
		t.Fatalf("no docker rm -f: %q", fr.calls)
	}
	if _, err := os.Stat(ws.RootDir); !os.IsNotExist(err) {
		t.Fatalf("workspace root remains: %v", err)
	}

	fr.fn = func([]string) (Result, error) { return Result{}, errors.New("permission denied") }
	if err := e.Teardown(ctx, "r"); err == nil {
		t.Fatal("teardown must surface docker errors")
	}
}

func TestNewDecodesEveryConfigKey(t *testing.T) {
	var ec runtimekit.ExecutorConfig
	if err := yaml.Unmarshal([]byte(`
type: docker
image: factory/agent:1
dockerfile: Dockerfile.agent
cpus: 2
memory: 4g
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
	want := Config{Image: "factory/agent:1", Dockerfile: "Dockerfile.agent", CPUs: 2, Memory: "4g",
		Config: common.Config{TimeoutSec: 600, Secrets: map[string]string{"API_KEY": "HOST_TOKEN"},
			Env: []string{"EXTRA=1", "PASSED"}, Network: core.NetworkPolicy{Mode: "allowlist", Allow: []string{"github.com"}}}}
	if !reflect.DeepEqual(e.cfg, want) {
		t.Fatalf("cfg = %+v, want %+v", e.cfg, want)
	}
}

func TestDockerKittest(t *testing.T) {
	kittest.Run(t, func(t *testing.T) kittest.Harness {
		var mu sync.Mutex
		gates := map[string]chan struct{}{}
		gate := func(container string) chan struct{} {
			mu.Lock()
			defer mu.Unlock()
			ch := gates[container]
			if ch == nil {
				ch = make(chan struct{})
				gates[container] = ch
			}
			return ch
		}
		released := map[string]bool{}
		removed := map[string]bool{}
		fr := &fakeRunner{}
		e := newExec(t, Config{Image: "img"}, fr)
		fr.fn = func(args []string) (Result, error) {
			switch args[0] {
			case "run":
				mu.Lock()
				delete(removed, args[2])
				mu.Unlock()
				return Result{Stdout: args[2]}, nil
			case "wait":
				container := args[1]
				mu.Lock()
				gone := removed[container]
				isLong := !released[container] && (strings.Contains(container, "kt-2") || strings.Contains(container, "kt-3"))
				mu.Unlock()
				if gone {
					return Result{}, errors.New("Error: No such container: " + container)
				}
				if isLong {
					<-gate(container)
				}
				return Result{Stdout: "0"}, nil
			case "stop", "rm":
				container := args[len(args)-1]
				mu.Lock()
				if args[0] == "rm" {
					removed[container] = true
				}
				if !released[container] {
					released[container] = true
					if ch := gates[container]; ch != nil {
						close(ch)
					} else {
						ch := make(chan struct{})
						close(ch)
						gates[container] = ch
					}
				}
				mu.Unlock()
				return Result{}, nil
			case "ps":
				var ids []string
				for _, id := range e.book.IDs() {
					ids = append(ids, string(id))
				}
				return Result{Stdout: strings.Join(ids, "\n")}, nil
			}
			return Result{}, nil
		}
		return kittest.Harness{
			Executor: e,
			Spec:     func(id core.RunID) runtimekit.WorkspaceSpec { return spec(t, string(id), core.NetworkPolicy{}) },
			RunCmd:   func(runtimekit.Workspace) runtimekit.AgentCmd { return runtimekit.AgentCmd{Binary: "true"} },
			LongCmd:  func(runtimekit.Workspace) runtimekit.AgentCmd { return runtimekit.AgentCmd{Binary: "sleep"} },
			ReleaseLong: func(id core.RunID) {
				container := e.containerName(id)
				mu.Lock()
				if !released[container] {
					released[container] = true
					if ch := gates[container]; ch != nil {
						close(ch)
					} else {
						ch := make(chan struct{})
						close(ch)
						gates[container] = ch
					}
				}
				mu.Unlock()
			},
		}
	})
}

func TestRunArgsMountTheDefinitionAndEngine(t *testing.T) {
	ctx := context.Background()
	rw := bareRepo(t, t.TempDir(), "rw")
	fr := &fakeRunner{fn: func(args []string) (Result, error) { return Result{Stdout: "cid1"}, nil }}
	e := newExec(t, Config{Image: "img"}, fr)
	sp := spec(t, "run-e", core.NetworkPolicy{}, core.RepoSpec{Name: "app", URL: rw, Branch: "main", Write: true})
	sp.DefinitionDir = t.TempDir()
	sp.EngineBinary = filepath.Join(t.TempDir(), "factory")
	if err := os.WriteFile(sp.EngineBinary, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	cmd := runtimekit.AgentCmd{Binary: "claude", PromptFile: filepath.Join(ws.ConfigDir, "prompt.md")}
	if _, err := e.Start(ctx, ws, cmd); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(fr.last(), " ")
	for _, want := range []string{
		"-v " + sp.DefinitionDir + ":" + sp.DefinitionDir + ":ro",
		"-v " + sp.EngineBinary + ":/opt/factory/bin/factory:ro",
		"-v " + common.ToolsDir(sp, e.cfg.Config) + ":/opt/factory/tools:rw",
		`/opt/factory/tools/*/*/bin`,
		`PATH='/opt/factory/bin':"$PATH"; export PATH; exec "$@" < "$0" ` + cmd.PromptFile + " claude",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("docker args lack %q in:\n%s", want, got)
		}
	}
}

// TestHostModePrologueStopsBeforeTheAgent runs the prologue docker builds for a host checkout through
// sh, so a failed install or a missing agent CLI never reaches the agent.
func TestHostModePrologueStopsBeforeTheAgent(t *testing.T) {
	e := newExec(t, Config{Image: "img"}, &fakeRunner{})
	sp := spec(t, "run-p", core.NetworkPolicy{})
	prompt := filepath.Join(t.TempDir(), "prompt.md")
	if err := os.WriteFile(prompt, []byte("go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// stub replaces the engine binary, so the install step succeeds or fails without /opt/factory/bin.
	ws := runtimekit.Workspace{RootDir: common.ContainerWorkspaceRoot}
	runPrologue := func(t *testing.T, stub string, binary string, args ...string) (string, error) {
		t.Helper()
		cmd := runtimekit.AgentCmd{Binary: binary, Args: args, PromptFile: prompt}
		script := strings.ReplaceAll(e.PreflightScript(sp, ws, cmd), common.EngineBinPath, stub)
		argv := common.WrapPromptPre(cmd, common.EnginePathDir(sp), script)
		out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
		return string(out), err
	}

	t.Run("a failed install never runs the agent", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "ran")
		out, err := runPrologue(t, "false", "touch", marker)
		if err == nil {
			t.Fatalf("a failed install exited 0: %s", out)
		}
		if _, serr := os.Stat(marker); serr == nil {
			t.Fatalf("the agent ran after a failed install: %s", out)
		}
	})

	t.Run("an agent CLI the run installs runs the agent", func(t *testing.T) {
		tools := t.TempDir()
		install := filepath.Join(t.TempDir(), "install.sh")
		// the stub engine installs one tool the way setup does: <root>/<tool>/<hash>/bin.
		stub := "#!/bin/sh\nroot=\nwhile [ $# -gt 0 ]; do case \"$1\" in --root) root=$2; shift;; esac; shift; done\n" +
			"mkdir -p \"$root/mytool/h/bin\"\n" +
			"printf '#!/bin/sh\\necho agent-ran\\n' > \"$root/mytool/h/bin/myagent\"\n" +
			"chmod +x \"$root/mytool/h/bin/myagent\"\n"
		if err := os.WriteFile(install, []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := runtimekit.AgentCmd{Binary: "myagent", PromptFile: prompt}
		script := strings.ReplaceAll(e.PreflightScript(sp, ws, cmd), common.EngineBinPath, install)
		script = strings.ReplaceAll(script, common.ContainerToolsRoot, tools)
		argv := common.WrapPromptPre(cmd, common.EnginePathDir(sp), script)
		out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("the agent CLI the run installed did not run: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "agent-ran") {
			t.Fatalf("the agent did not run: %s", out)
		}
	})

	t.Run("a missing agent CLI fails with the binary, the image and the executor", func(t *testing.T) {
		binary := "factory-test-no-such-agent-cli"
		out, err := runPrologue(t, "true", binary)
		if err == nil {
			t.Fatalf("a missing agent CLI exited 0: %s", out)
		}
		for _, want := range []string{binary, "img", "fx"} {
			if !strings.Contains(out, want) {
				t.Errorf("output %q lacks %q", out, want)
			}
		}
		if strings.Contains(out, "not found") {
			t.Errorf("the shell reached exec: %s", out)
		}
	})
}

// TestHostModeSetupScriptRunsInTheWorkspaceRoot runs the prologue of a host checkout through sh, so
// the environment's setup script proves it reaches the host worktree and not /workspace, and that a
// bare cd never moves the agent's cwd.
func TestHostModeSetupScriptRunsInTheWorkspaceRoot(t *testing.T) {
	ctx := context.Background()
	rw := bareRepo(t, t.TempDir(), "rw")
	e := newExec(t, Config{Image: "img"}, &fakeRunner{fn: func(args []string) (Result, error) { return Result{Stdout: "cid1"}, nil }})
	sp := spec(t, "run-s", core.NetworkPolicy{}, core.RepoSpec{Name: "app", URL: rw, Branch: "main", Write: true})
	sp.Environment.Setup = "scripts/setup.sh"
	marker := filepath.Join(t.TempDir(), "ran")
	scriptPath := filepath.Join(sp.DefinitionDir, "scripts", "setup.sh")
	if err := os.MkdirAll(filepath.Dir(scriptPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scriptPath, []byte("pwd > '"+marker+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	if ws.RootDir == common.ContainerWorkspaceRoot {
		t.Fatalf("a host checkout rooted at %q, want the host worktree", ws.RootDir)
	}
	cmd := runtimekit.AgentCmd{Binary: "true"}
	script := strings.ReplaceAll(e.PreflightScript(sp, ws, cmd), common.EngineBinPath, "true")
	if !strings.Contains(script, "(cd '"+ws.RootDir+"' && sh '"+scriptPath+"')") {
		t.Fatalf("the setup script does not run in a subshell at %q: %s", ws.RootDir, script)
	}
	argv := common.WrapPromptPre(cmd, common.EnginePathDir(sp), script)
	if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("the prologue failed: %v\n%s", err, out)
	}
	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("the setup script did not run: %v", err)
	}
	if dir := strings.TrimSpace(string(got)); dir != ws.RootDir {
		t.Fatalf("the setup script ran in %q, want %q", dir, ws.RootDir)
	}
}

// A preflight or a push runs inside the container with the run's env file, so a setup script that
// needs a token sees it. envFilePath used to look for env.list while writeEnv wrote secrets.env, so
// every exec ran without --env-file even though the agent itself got the secrets.
func TestContainerExecPassesTheRunEnvFile(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	rw := bareRepo(t, src, "rw")
	fr := &fakeRunner{fn: func(args []string) (Result, error) { return Result{Stdout: "cid123"}, nil }}
	t.Setenv("HOST_TOKEN", "tok")
	e := newExec(t, Config{Image: "factory/agent:1",
		Config: common.Config{Secrets: map[string]string{"API_KEY": "HOST_TOKEN"}}}, fr)
	sp := spec(t, "run-env", core.NetworkPolicy{Mode: "none"},
		core.RepoSpec{Name: "app", URL: rw, Branch: "main", Write: true})
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	cmd := runtimekit.AgentCmd{Binary: "claude", Env: map[string]string{"FACTORY_RUN_ID": string(ws.RunID)}}
	if _, err := e.Start(ctx, ws, cmd); err != nil {
		t.Fatal(err)
	}
	if _, err := e.containerExec(ctx, ws, "true", true); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(fr.last(), " ")
	want := "--env-file " + filepath.Join(ws.ConfigDir, "secrets.env")
	if !strings.Contains(args, want) {
		t.Fatalf("exec without the run's env file\n got: %s\nwant to contain: %s", args, want)
	}
	if _, err := e.containerExec(ctx, ws, "true", false); err != nil {
		t.Fatal(err)
	}
	if args := strings.Join(fr.last(), " "); strings.Contains(args, "--env-file") {
		t.Fatalf("withEnv=false still passed an env file: %s", args)
	}
}

// The run image is the one that carries the environment's tools, and the host tools dir is not
// mounted over them.
func TestRunUsesTheToolImageAndSkipsTheToolsMount(t *testing.T) {
	ctx := context.Background()
	var buildArgs []string
	fr := &fakeRunner{fn: func(args []string) (Result, error) {
		if len(args) > 1 && args[0] == "image" && args[1] == "inspect" {
			return Result{}, errors.New("no such image")
		}
		if args[0] == "build" {
			buildArgs = append([]string(nil), args...)
		}
		return Result{}, nil
	}}
	e := newExec(t, Config{Image: "base:1"}, fr)
	sp := spec(t, "r", core.NetworkPolicy{})
	sp.EnvironmentName = "app"
	engine := filepath.Join(t.TempDir(), "factory")
	if err := os.WriteFile(engine, []byte("ELF"), 0o755); err != nil {
		t.Fatal(err)
	}
	sp.EngineBinary = engine
	sp.Tools = []runtimekit.Tool{{Name: "uv", Spec: runtimekit.ToolSpec{Config: map[string]any{"uv": []any{"ruff==0.1"}}}, Dir: sp.DefinitionDir}}

	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "true"}); err != nil {
		t.Fatal(err)
	}

	tag := common.ToolImageTag(common.EnvToolImageSpec(sp, "base:1", e.cfg.Config, e.getenv))
	if tag == "" {
		t.Fatal("no tool image tag")
	}
	if !contains(buildArgs, tag) {
		t.Fatalf("build args = %v, want the tool tag %q", buildArgs, tag)
	}
	run := fr.last()
	if !contains(run, tag) {
		t.Fatalf("run args = %q do not use the tool image %q", run, tag)
	}
	if mount := common.ToolsDir(sp, e.cfg.Config) + ":" + common.ContainerToolsRoot; contains(run, mount) {
		t.Fatalf("run hides the image's tools with the host mount %q: %q", mount, run)
	}
}

// A Dockerfile base image is built once, also when runs start together, so two builds never race
// over one tag.
func TestBaseImageBuildsOnceUnderConcurrentCalls(t *testing.T) {
	ctx := context.Background()
	df := filepath.Join(t.TempDir(), "Dockerfile")
	if err := os.WriteFile(df, []byte("FROM base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{}
	e := newExec(t, Config{Dockerfile: df}, fr)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.baseImage(ctx)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := fr.count("build"); n != 1 {
		t.Fatalf("builds = %d, want 1", n)
	}
}
