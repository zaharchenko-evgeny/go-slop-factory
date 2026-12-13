package sandbox

import (
	"context"
	"errors"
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
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type fakeSBX struct {
	mu    sync.Mutex
	calls [][]string
	fn    func(ctx context.Context, args []string) (Result, error)
}

func (f *fakeSBX) run(ctx context.Context, args ...string) (Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	fn := f.fn
	f.mu.Unlock()
	if fn == nil {
		return Result{}, nil
	}
	return fn(ctx, args)
}

func (f *fakeSBX) find(verb string) [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][]string
	for _, c := range f.calls {
		if c[0] == verb || (len(c) > 1 && c[0]+" "+c[1] == verb) {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeSBX) setFn(fn func(ctx context.Context, args []string) (Result, error)) {
	f.mu.Lock()
	f.fn = fn
	f.mu.Unlock()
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
		OutDir:      filepath.Join(run, "out"), SkillsDir: filepath.Join(run, "skills"), ConfigDir: filepath.Join(run, "config"),
		DefinitionDir: t.TempDir(),
	}
}

// isAgentExec reports whether sbx args run the agent, not a checkout or preflight script.
func isAgentExec(args []string) bool { return len(args) > 1 && args[0] == "exec" && args[1] == "-w" }
func newExec(t *testing.T, cfg Config, f *fakeSBX) *Executor {
	t.Helper()
	e, err := NewWithRunner("fx", cfg, f.run)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestCaps(t *testing.T) {
	e := newExec(t, Config{}, &fakeSBX{})
	if want := (runtimekit.Caps{Isolation: "microvm", NetworkPolicy: true, ReadOnlyMount: true}); e.Caps() != want {
		t.Fatalf("caps = %+v", e.Caps())
	}
}

func TestStartCreatesSandboxWithPolicyAndMounts(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	rw, ro := bareRepo(t, src, "rw"), bareRepo(t, src, "ro")
	f := &fakeSBX{}
	t.Setenv("HOST_TOKEN", "tok")
	e := newExec(t, Config{CPUs: 4, Memory: "8g", AuthFiles: "/home/u/.claude.json, /home/u/.codex/auth.json",
		Config: common.Config{Secrets: map[string]string{"API_KEY": "HOST_TOKEN"}}}, f)
	sp := spec(t, "run-1", core.NetworkPolicy{Mode: "allowlist", Allow: []string{"github.com", "*.golang.org"}},
		core.RepoSpec{Name: "docs", URL: ro, Branch: "main"},
		core.RepoSpec{Name: "app", URL: rw, Branch: "main", Write: true})
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	cmd := runtimekit.AgentCmd{Binary: "codex", Args: []string{"exec", "-"}, PromptFile: filepath.Join(ws.ConfigDir, "prompt.md"), Env: map[string]string{"FACTORY_OUT": ws.OutDir}}
	h, err := e.Start(ctx, ws, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if h.ExternalID != "factory-fx-run-1" {
		t.Fatalf("handle = %+v", h)
	}
	mirrors := filepath.Join(sp.StateDir, "mirrors")
	wantCreate := []string{"create", "--name", "factory-fx-run-1", "--cpus", "4", "--memory", "8g",
		"-e", "FACTORY_NAME=fx", "-e", "FACTORY_RUN=run-1",
		"shell",
		ws.RepoDirs["app"], ws.RepoDirs["docs"] + ":ro", ws.OutDir, ws.SkillsDir + ":ro", ws.ConfigDir + ":ro", sp.DefinitionDir + ":ro",
		common.ToolsDir(sp, e.cfg.Config) + ":" + common.ContainerToolsRoot, mirrors, "/home/u/.claude.json:ro", "/home/u/.codex/auth.json:ro"}
	if got := f.find("create"); len(got) != 1 || !reflect.DeepEqual(got[0], wantCreate) {
		t.Fatalf("create differs\n got: %q\nwant: %q", got, wantCreate)
	}
	wantPolicy := []string{"policy", "allow", "network", "--sandbox", "factory-fx-run-1", "github.com,*.golang.org"}
	if got := f.find("policy allow"); len(got) != 1 || !reflect.DeepEqual(got[0], wantPolicy) {
		t.Fatalf("policy = %q", got)
	}
	// The exec goroutine runs asynchronously; wait for it through Collect.
	if _, err := e.Collect(ctx, ws); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(ws.ConfigDir, "env.sh")
	envData, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("env.sh missing: %v", err)
	}
	if st, err := os.Stat(envFile); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("env.sh mode = %v, err=%v; want 0600", st.Mode(), err)
	}
	if wantEnv := "export API_KEY='tok'\nexport FACTORY_OUT='" + ws.OutDir + "'\n"; string(envData) != wantEnv {
		t.Fatalf("env.sh = %q, want %q", string(envData), wantEnv)
	}
	wantExec := []string{"exec", "-w", ws.RepoDirs["app"], "factory-fx-run-1",
		"sh", "-c", `e="$1"; p="$2"; shift 2; . "$e" && exec "$@" < "$p"`, "sh", envFile, cmd.PromptFile, "codex", "exec", "-"}
	agentExecs := [][]string{}
	for _, c := range f.find("exec") {
		if isAgentExec(c) {
			agentExecs = append(agentExecs, c)
		}
	}
	if len(agentExecs) != 1 || !reflect.DeepEqual(agentExecs[0], wantExec) {
		t.Fatalf("exec differs\n got: %q\nwant: %q", agentExecs, wantExec)
	}
}

func TestOpenNetworkAddsNoPolicy(t *testing.T) {
	ctx := context.Background()
	f := &fakeSBX{}
	e := newExec(t, Config{}, f)
	ws, _ := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{Mode: "open"}))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "true"}); err != nil {
		t.Fatal(err)
	}
	_, _ = e.Collect(ctx, ws)
	joined := strings.Join(f.find("create")[0], " ")
	if strings.Contains(joined, "--deny-network") || strings.Contains(joined, "--cpus") || len(f.find("policy allow")) != 0 {
		t.Fatalf("create = %s", joined)
	}
}

func TestNetworkNoneDeniesEverything(t *testing.T) {
	ctx := context.Background()
	f := &fakeSBX{}
	e := newExec(t, Config{Config: common.Config{Network: core.NetworkPolicy{Mode: "none"}}}, f)
	ws, _ := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{}))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "true"}); err != nil {
		t.Fatal(err)
	}
	_, _ = e.Collect(ctx, ws)
	if !strings.Contains(strings.Join(f.find("create")[0], " "), "--deny-network **") || len(f.find("policy allow")) != 0 {
		t.Fatalf("calls = %q", f.calls)
	}
}

func TestCreateAndPolicyFailures(t *testing.T) {
	ctx := context.Background()
	f := &fakeSBX{fn: func(_ context.Context, args []string) (Result, error) {
		if args[0] == "create" {
			return Result{}, errors.New("sandboxd not running")
		}
		return Result{}, nil
	}}
	e := newExec(t, Config{}, f)
	if _, err := e.Start(ctx, runtimekit.Workspace{RunID: "x"}, runtimekit.AgentCmd{}); err == nil {
		t.Fatal("want error for unprepared run")
	}
	ws, _ := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{}))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err == nil || !strings.Contains(err.Error(), "sandboxd") {
		t.Fatalf("err = %v", err)
	}
	if _, ok := e.book.Get("r"); !ok || e.run("r") != nil {
		t.Fatal("run is not pending after failed create")
	}

	f.setFn(func(_ context.Context, args []string) (Result, error) {
		if args[0] == "policy" {
			return Result{}, errors.New("policy rejected")
		}
		return Result{}, nil
	})
	ws2, _ := e.Prepare(ctx, spec(t, "r2", core.NetworkPolicy{Mode: "allowlist", Allow: []string{"a.com"}}))
	if _, err := e.Start(ctx, ws2, runtimekit.AgentCmd{Binary: "x"}); err == nil {
		t.Fatal("want policy error")
	}
	if got := f.find("rm"); len(got) != 1 || got[0][2] != "factory-fx-r2" {
		t.Fatalf("sandbox must be removed after a policy failure: %q", got)
	}
}

func TestCollectResults(t *testing.T) {
	ctx := context.Background()
	f := &fakeSBX{}
	e := newExec(t, Config{}, f)
	sp := spec(t, "r", core.NetworkPolicy{})
	ws, _ := e.Prepare(ctx, sp)
	if err := os.MkdirAll(ws.OutDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.OutDir, "outcome.json"), []byte(`{"outcome":"done"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	f.setFn(func(_ context.Context, args []string) (Result, error) {
		if isAgentExec(args) {
			return Result{Stdout: "out", Stderr: "err"}, nil
		}
		return Result{}, nil
	})
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateSucceeded || out.Stdout != "out" || out.Stderr != "err" || out.Outcome == nil || out.Outcome.Outcome != "done" {
		t.Fatalf("out = %+v, %v", out, err)
	}
	if b, _ := os.ReadFile(filepath.Join(sp.StateDir, "logs", "r", "output.log")); string(b) != "outerr" {
		t.Fatalf("log = %q", b)
	}
	// Non-zero exit of the agent command.
	f.setFn(func(_ context.Context, args []string) (Result, error) {
		if isAgentExec(args) {
			return Result{ExitCode: 7}, errors.New("exit status 7")
		}
		return Result{}, nil
	})
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	out, _ = e.Collect(ctx, ws)
	if out.State != core.RunStateFailed || out.ExitCode != 7 {
		t.Fatalf("out = %+v", out)
	}

	// sbx could not run the command at all.
	f.setFn(func(_ context.Context, args []string) (Result, error) {
		if isAgentExec(args) {
			return Result{}, errors.New("sandbox vanished")
		}
		return Result{}, nil
	})
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	out, _ = e.Collect(ctx, ws)
	if out.State != core.RunStateFailed || out.ExitCode != -1 || !strings.Contains(out.Stderr, "vanished") {
		t.Fatalf("out = %+v", out)
	}
}

func TestStopCancelsRunningExec(t *testing.T) {
	ctx := context.Background()
	f := &fakeSBX{}
	f.setFn(func(c context.Context, args []string) (Result, error) {
		if isAgentExec(args) {
			<-c.Done()
			return Result{ExitCode: -1}, c.Err()
		}
		return Result{}, nil
	})
	e := newExec(t, Config{}, f)
	ws, _ := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{}))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	if r := e.run("r"); r == nil {
		t.Fatal("run has no process after start")
	} else {
		select {
		case <-r.done:
			t.Fatal("run finished while agent command is still blocked")
		default:
		}
	}
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err == nil {
		t.Fatal("second start must fail while running")
	}
	if err := e.Stop(ctx, "r"); err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateCancelled {
		t.Fatalf("out = %+v, %v", out, err)
	}
	if got := f.find("stop"); len(got) != 1 || !reflect.DeepEqual(got[0], []string{"stop", "factory-fx-r"}) {
		t.Fatalf("stop calls = %q", got)
	}
}

func TestTimeoutStopsSandbox(t *testing.T) {
	ctx := context.Background()
	f := &fakeSBX{}
	f.setFn(func(c context.Context, args []string) (Result, error) {
		if isAgentExec(args) {
			<-c.Done()
			return Result{ExitCode: -1}, c.Err()
		}
		return Result{}, nil
	})
	e := newExec(t, Config{Config: common.Config{TimeoutSec: 1}}, f)
	ws, _ := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{}))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateFailed || !strings.Contains(out.Stderr, "timed out") {
		t.Fatalf("out = %+v, %v", out, err)
	}
	if len(f.find("stop")) != 1 {
		t.Fatalf("calls = %q", f.calls)
	}
}

func TestCollectHonoursContext(t *testing.T) {
	f := &fakeSBX{}
	f.setFn(func(c context.Context, args []string) (Result, error) {
		if isAgentExec(args) {
			<-c.Done()
		}
		return Result{}, nil
	})
	e := newExec(t, Config{}, f)
	ws, _ := e.Prepare(context.Background(), spec(t, "r", core.NetworkPolicy{}))
	_, _ = e.Start(context.Background(), ws, runtimekit.AgentCmd{Binary: "x"})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := e.Collect(ctx, ws); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if err := e.Teardown(context.Background(), "r"); err != nil {
		t.Fatal(err)
	}
}

func TestTeardownAndList(t *testing.T) {
	ctx := context.Background()
	f := &fakeSBX{}
	e := newExec(t, Config{}, f)
	ws, _ := e.Prepare(ctx, spec(t, "r", core.NetworkPolicy{}))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Teardown(ctx, "r"); err != nil {
		t.Fatal(err)
	}
	if got := f.find("rm"); len(got) != 1 || !reflect.DeepEqual(got[0], []string{"rm", "-f", "factory-fx-r"}) {
		t.Fatalf("rm calls = %q", got)
	}
	if _, err := os.Stat(ws.RootDir); !os.IsNotExist(err) {
		t.Fatalf("workspace remains: %v", err)
	}
	if out, _ := e.Collect(ctx, ws); out.State != core.RunStateLost {
		t.Fatalf("state after teardown = %s", out.State)
	}

	f.setFn(func(_ context.Context, args []string) (Result, error) {
		if args[0] == "ls" {
			return Result{Stdout: "factory-fx-a\nother-sandbox\nfactory-other-b\nfactory-fx-\nfactory-fx-c\n"}, nil
		}
		return Result{}, errors.New("Error: sandbox not found")
	})
	ids, err := e.List(ctx)
	if err != nil || !reflect.DeepEqual(ids, []core.RunID{"a", "c"}) {
		t.Fatalf("list = %v, %v", ids, err)
	}
	if err := e.Stop(ctx, "gone"); err != nil {
		t.Fatalf("stop of missing sandbox: %v", err)
	}
	if err := e.Teardown(ctx, "gone"); err != nil {
		t.Fatalf("teardown of missing sandbox: %v", err)
	}
	f.setFn(func(context.Context, []string) (Result, error) { return Result{}, errors.New("permission denied") })
	if err := e.Teardown(ctx, "x"); err == nil {
		t.Fatal("teardown must surface sbx errors")
	}
	if _, err := e.List(ctx); err == nil {
		t.Fatal("list must surface sbx errors")
	}
}

func TestNewDecodesEveryConfigKey(t *testing.T) {
	var ec runtimekit.ExecutorConfig
	if err := yaml.Unmarshal([]byte(`
type: docker-sandbox
cpus: 4
memory: 8g
auth_files: /home/u/.claude.json
sbx_version: "0.9"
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
	want := Config{CPUs: 4, Memory: "8g", AuthFiles: "/home/u/.claude.json",
		Config: common.Config{TimeoutSec: 600, Secrets: map[string]string{"API_KEY": "HOST_TOKEN"},
			Env: []string{"EXTRA=1", "PASSED"}, Network: core.NetworkPolicy{Mode: "allowlist", Allow: []string{"github.com"}}}}
	if !reflect.DeepEqual(e.cfg, want) {
		t.Fatalf("cfg = %+v, want %+v", e.cfg, want)
	}
}

func TestSandboxKittest(t *testing.T) {
	kittest.Run(t, func(t *testing.T) kittest.Harness {
		var mu sync.Mutex
		gates := map[string]chan struct{}{}
		gate := func(name string) chan struct{} {
			mu.Lock()
			defer mu.Unlock()
			ch := gates[name]
			if ch == nil {
				ch = make(chan struct{})
				gates[name] = ch
			}
			return ch
		}
		f := &fakeSBX{}
		e := newExec(t, Config{}, f)
		f.setFn(func(ctx context.Context, args []string) (Result, error) {
			switch args[0] {
			case "exec":
				if args[len(args)-1] == "sleep" {
					name := args[len(args)-2]
					select {
					case <-gate(name):
						return Result{}, nil
					case <-ctx.Done():
						return Result{}, ctx.Err()
					}
				}
			case "ls":
				var lines []string
				for _, id := range e.book.IDs() {
					lines = append(lines, e.sandboxName(id))
				}
				return Result{Stdout: strings.Join(lines, "\n")}, nil
			}
			return Result{}, nil
		})
		return kittest.Harness{
			Executor: e,
			Spec:     func(id core.RunID) runtimekit.WorkspaceSpec { return spec(t, string(id), core.NetworkPolicy{}) },
			RunCmd:   func(runtimekit.Workspace) runtimekit.AgentCmd { return runtimekit.AgentCmd{Binary: "true"} },
			LongCmd:  func(runtimekit.Workspace) runtimekit.AgentCmd { return runtimekit.AgentCmd{Binary: "sleep"} },
			ReleaseLong: func(id core.RunID) {
				name := e.sandboxName(id)
				mu.Lock()
				if ch := gates[name]; ch == nil {
					ch = make(chan struct{})
					close(ch)
					gates[name] = ch
				} else {
					select {
					case <-ch:
					default:
						close(ch)
					}
				}
				mu.Unlock()
			},
		}
	})
}

func TestStartMountsDefinitionAndEngine(t *testing.T) {
	ctx := context.Background()
	f := &fakeSBX{}
	e := newExec(t, Config{}, f)
	sp := spec(t, "run-e", core.NetworkPolicy{})
	defDir := t.TempDir()
	bin := filepath.Join(t.TempDir(), "factory")
	if err := os.WriteFile(bin, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	sp.DefinitionDir, sp.EngineBinary = defDir, bin
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(ws.ConfigDir, "prompt.md")
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "codex", PromptFile: prompt}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Collect(ctx, ws); err != nil {
		t.Fatal(err)
	}
	create := f.find("create")
	if len(create) != 1 {
		t.Fatalf("create calls = %q", create)
	}
	if got := strings.Join(create[0], " "); !strings.Contains(got, defDir+":ro") || !strings.Contains(got, bin+":/opt/factory/bin/factory:ro") {
		t.Errorf("sandbox create lacks the definition and engine mounts:\n%s", got)
	}
	execs := f.find("exec")
	if len(execs) == 0 {
		t.Fatal("no exec call")
	}
	if got := strings.Join(execs[len(execs)-1], " "); !strings.Contains(got, `PATH=/opt/factory/bin:"$PATH"; export PATH;`) {
		t.Errorf("agent exec does not put the engine first on PATH:\n%s", got)
	}
}
