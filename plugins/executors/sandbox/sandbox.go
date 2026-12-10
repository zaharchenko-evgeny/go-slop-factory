// Package sandbox runs the agent in a Docker Sandbox (microVM) through the `sbx` CLI.
// Host worktrees are bind-mounted at their own paths (extra repos read-only, `PATH:ro`).
// sbx has no label flag, so the factory.name / factory.run labels are encoded in the
// sandbox name "factory-<name>-<run>" and exported as FACTORY_NAME / FACTORY_RUN.
package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Type is the executor type name in factory.yaml.
const Type = "docker-sandbox"

// agent is the sbx built-in agent that just gives a shell; the factory runs its own command via `sbx exec`.
const agent = "shell"

// Result is what one sbx invocation printed. ExitCode is the exit status of the process
// (sbx exec returns the command's own status).
type Result struct {
	Stdout, Stderr string
	ExitCode       int
}

// Runner runs `sbx <args...>`. A non-zero exit returns a non-nil error together with ExitCode.
type Runner func(ctx context.Context, args ...string) (Result, error)

// DefaultRunner shells out to the sbx CLI.
func DefaultRunner(ctx context.Context, args ...string) (Result, error) {
	cmd := exec.CommandContext(ctx, "sbx", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	res := Result{Stdout: strings.TrimSpace(out.String()), Stderr: strings.TrimSpace(errb.String())}
	if err != nil {
		res.ExitCode = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.ExitCode = ee.ExitCode()
		}
		label := strings.Join(args, " ")
		if len(args) >= 2 && args[0] == "exec" {
			label = "exec " + args[1]
		}
		return res, fmt.Errorf("sbx %s: %w: %s", label, err, res.Stderr)
	}
	return res, nil
}

type execRun struct {
	cancel   context.CancelFunc
	done     chan struct{}
	res      Result
	err      error
	stopped  bool
	timedOut bool
	mu       sync.Mutex
}

// Executor implements runtimekit.Executor with Docker Sandboxes.
type Executor struct {
	name   string
	cfg    Config
	sbx    Runner
	docker Runner
	book   common.Book
	getenv func(string) string

	mu       sync.Mutex
	runs     map[core.RunID]*execRun
	builtTag string
}

var _ runtimekit.Executor = (*Executor)(nil)

// Config is the docker-sandbox executor's executors.<name> block.
type Config struct {
	common.Config `yaml:",inline"`
	Template      string `yaml:"template,omitempty"`
	Dockerfile    string `yaml:"dockerfile,omitempty"`
	Pull          string `yaml:"pull,omitempty"`
	CPUs          int    `yaml:"cpus,omitempty"`
	Memory        string `yaml:"memory,omitempty"`
	AuthFiles     string `yaml:"auth_files,omitempty"`
}

// New builds a sandbox executor that shells out to sbx from its executors.<name> block.
func New(name string, cfg runtimekit.ExecutorConfig) (*Executor, error) {
	var c Config
	if err := cfg.Decode(&c); err != nil {
		return nil, fmt.Errorf("executor %q: %w", name, err)
	}
	if err := c.ValidateCheckout(); err != nil {
		return nil, fmt.Errorf("executor %q: %w", name, err)
	}
	if err := validatePull(c.Pull); err != nil {
		return nil, fmt.Errorf("executor %q: %w", name, err)
	}
	if c.Dockerfile != "" && !filepath.IsAbs(c.Dockerfile) && cfg.BaseDir != "" {
		c.Dockerfile = filepath.Join(cfg.BaseDir, c.Dockerfile)
	}
	return NewWithRunner(name, c, DefaultRunner)
}

// NewWithRunner builds a sandbox executor with a custom sbx runner.
func NewWithRunner(name string, cfg Config, sbx Runner) (*Executor, error) {
	return &Executor{name: name, cfg: cfg, sbx: sbx, docker: defaultDockerRunner, getenv: os.Getenv, runs: map[core.RunID]*execRun{}}, nil
}

func (e *Executor) Name() string { return e.name }

func (e *Executor) Caps() runtimekit.Caps {
	return runtimekit.Caps{Isolation: "microvm", NetworkPolicy: true, ReadOnlyMount: true, RestoreWorkspace: e.cfg.Reuse}
}

func (e *Executor) prefix() string { return "factory-" + common.Sanitize(e.name) + "-" }

func (e *Executor) sandboxName(id core.RunID) string { return e.prefix() + common.Sanitize(string(id)) }

func (e *Executor) Prepare(ctx context.Context, spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	if e.cfg.ContainerCheckout() {
		ws, err := common.ContainerWorkspace(spec)
		if err != nil {
			return ws, err
		}
		e.book.Record(spec, ws)
		return ws, nil
	}
	return e.book.Prepare(ctx, spec)
}

// authFiles lists cfg.AuthFiles (comma separated host paths), each mounted read-only.
func (e *Executor) authFiles() []string {
	var out []string
	for _, p := range strings.Split(e.cfg.AuthFiles, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// createArgs builds `sbx create`: the writable repo is the primary workspace, everything else
// is an extra path, read-only unless it must be written (out dir).
func (e *Executor) createArgs(entry common.Entry, ws runtimekit.Workspace) []string {
	args := []string{"create", "--name", e.sandboxName(ws.RunID)}
	args = append(args, e.templateFlags()...)
	if e.cfg.CPUs > 0 {
		args = append(args, "--cpus", strconv.Itoa(e.cfg.CPUs))
	}
	if e.cfg.Memory != "" {
		args = append(args, "--memory", e.cfg.Memory)
	}
	args = append(args, "-e", "FACTORY_NAME="+e.name, "-e", "FACTORY_RUN="+string(ws.RunID))
	if m := common.NetworkMode(entry.Spec, e.cfg.Config).Mode; m == "none" {
		args = append(args, "--deny-network", "**")
	}
	args = append(args, agent)
	mounts := common.Mounts(ws)
	// Primary workspace first: the writable repo, or the first mount.
	sortPrimary(mounts, ws.WorkDir)
	for _, m := range mounts {
		suffix := ""
		if m.ReadOnly {
			suffix = ":ro"
		}
		args = append(args, m.Path+suffix)
	}
	if len(ws.RepoDirs) > 0 {
		args = append(args, common.MirrorsDir(entry.Spec))
	}
	for _, f := range e.authFiles() {
		args = append(args, f+":ro")
	}
	return args
}

func sortPrimary(m []common.RepoMount, primary string) {
	for i := range m {
		if m[i].Path == primary {
			m[0], m[i] = m[i], m[0]
			return
		}
	}
}

// writeEnvFile writes explicit env vars and secrets into a 0600 shell file inside ws.ConfigDir so
// secret values do not appear in sbx exec CLI flags. Without ConfigDir, plain env uses -e and secrets error.
func (e *Executor) writeEnvFile(ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (envFile string, envFlags []string, err error) {
	vars := common.ExplicitEnv(e.cfg.Config, cmd, e.getenv)
	if ws.ConfigDir == "" {
		if len(common.ExplicitEnv(common.Config{Secrets: e.cfg.Secrets}, runtimekit.AgentCmd{}, e.getenv)) > 0 {
			return "", nil, errors.New("secrets need a config dir")
		}
		return "", common.FormatEnv(vars), nil
	}
	if len(vars) == 0 {
		return "", nil, nil
	}
	var b strings.Builder
	for _, kv := range common.FormatEnv(vars) {
		k, v, _ := strings.Cut(kv, "=")
		quoted := "'" + strings.ReplaceAll(v, "'", `'"'"'`) + "'"
		fmt.Fprintf(&b, "export %s=%s\n", k, quoted)
	}
	p := filepath.Join(ws.ConfigDir, "env.sh")
	if err := os.MkdirAll(ws.ConfigDir, 0o755); err != nil {
		return "", nil, fmt.Errorf("write sandbox env.sh: %w", err)
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		return "", nil, fmt.Errorf("write sandbox env.sh: %w", err)
	}
	return p, nil, nil
}

// execArgs builds `sbx exec` for the agent command.
func (e *Executor) execArgs(ws runtimekit.Workspace, cmd runtimekit.AgentCmd, envFile string, envFlags []string) []string {
	workDir := cmd.WorkDir
	if workDir == "" {
		workDir = ws.WorkDir
	}
	args := []string{"exec", "-w", workDir}
	for _, kv := range envFlags {
		args = append(args, "-e", kv)
	}
	args = append(args, e.targetSandboxName(ws.RunID))
	if envFile != "" {
		if cmd.PromptFile != "" {
			out := append(args, "sh", "-c", `e="$1"; p="$2"; shift 2; . "$e" && exec "$@" < "$p"`, "sh", envFile, cmd.PromptFile, cmd.Binary)
			return append(out, cmd.Args...)
		}
		out := append(args, "sh", "-c", `e="$1"; shift; . "$e" && exec "$@"`, "sh", envFile, cmd.Binary)
		return append(out, cmd.Args...)
	}
	return append(args, common.WrapPrompt(cmd)...)
}

func (e *Executor) Start(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	entry, ok := e.book.Get(ws.RunID)
	if !ok {
		return runtimekit.RunHandle{}, fmt.Errorf("run %s was not prepared by executor %s", ws.RunID, e.name)
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	r := &execRun{cancel: cancel, done: make(chan struct{})}
	e.mu.Lock()
	if prev := e.runs[ws.RunID]; prev != nil {
		select {
		case <-prev.done:
		default:
			e.mu.Unlock()
			cancel()
			return runtimekit.RunHandle{}, fmt.Errorf("run %s is already running", ws.RunID)
		}
	}
	e.runs[ws.RunID] = r
	e.mu.Unlock()
	releaseRun := func() {
		cancel()
		e.mu.Lock()
		if e.runs[ws.RunID] == r {
			delete(e.runs, ws.RunID)
		}
		e.mu.Unlock()
	}

	envFile, envFlags, err := e.writeEnvFile(ws, cmd)
	if err != nil {
		releaseRun()
		return runtimekit.RunHandle{}, err
	}
	name := e.targetSandboxName(ws.RunID)
	created, err := e.ensureSandbox(ctx, name, entry, ws)
	if err != nil {
		releaseRun()
		return runtimekit.RunHandle{}, err
	}
	if err := e.prepareContainerCheckout(ctx, entry, ws, envFile); err != nil {
		if created {
			_, _ = e.sbx(context.WithoutCancel(ctx), "rm", "-f", name)
		}
		releaseRun()
		return runtimekit.RunHandle{}, err
	}

	// sbx exec cannot detach, so it runs in a goroutine that outlives the Start call.
	args := e.execArgs(ws, cmd, envFile, envFlags)
	go func() {
		defer close(r.done)
		defer cancel()
		execCtx := runCtx
		if e.cfg.TimeoutSec > 0 {
			var c context.CancelFunc
			execCtx, c = context.WithTimeout(runCtx, time.Duration(e.cfg.TimeoutSec)*time.Second)
			defer c()
		}
		res, err := e.sbx(execCtx, args...)
		r.mu.Lock()
		r.res, r.err = res, err
		r.timedOut = errors.Is(execCtx.Err(), context.DeadlineExceeded)
		r.mu.Unlock()
		if r.timedOut {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 15*time.Second)
			_, _ = e.sbx(stopCtx, "stop", name)
			stopCancel()
		}
	}()
	return runtimekit.RunHandle{RunID: ws.RunID, ExternalID: name, StartedAt: time.Now()}, nil
}

func (e *Executor) run(id core.RunID) *execRun {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.runs[id]
}

// state must only be called once r.done is closed.
func (r *execRun) state() core.RunState {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.stopped:
		return core.RunStateCancelled
	case r.timedOut || r.err != nil || r.res.ExitCode != 0:
		return core.RunStateFailed
	}
	return core.RunStateSucceeded
}

func (e *Executor) Collect(ctx context.Context, ws runtimekit.Workspace) (runtimekit.RunOutput, error) {
	out := runtimekit.RunOutput{RunID: ws.RunID}
	r := e.run(ws.RunID)
	if r == nil {
		out.State = core.RunStateLost
		var err error
		out.Outcome, err = common.ReadOutcome(ws.OutDir)
		return out, err
	}
	select {
	case <-r.done:
	case <-ctx.Done():
		return out, ctx.Err()
	}
	out.State = r.state()
	r.mu.Lock()
	out.Stdout, out.Stderr, out.ExitCode = r.res.Stdout, r.res.Stderr, r.res.ExitCode
	if r.err != nil && r.res.ExitCode == 0 { // sbx itself failed to run the command
		out.ExitCode = -1
		out.Stderr += "\n" + r.err.Error()
	}
	if r.timedOut {
		out.Stderr += fmt.Sprintf("\nrun timed out after %ds", e.cfg.TimeoutSec)
	}
	r.mu.Unlock()
	if entry, ok := e.book.Get(ws.RunID); ok {
		if f, err := common.OpenLog(entry.Spec.StateDir, ws.RunID); err == nil {
			_, _ = f.WriteString(out.Stdout + out.Stderr)
			f.Close()
		}
	}
	var err error
	out.Outcome, err = common.ReadOutcome(ws.OutDir)
	return out, err
}

func (e *Executor) Stop(ctx context.Context, id core.RunID) error {
	if r := e.run(id); r != nil {
		r.mu.Lock()
		r.stopped = true
		r.mu.Unlock()
		r.cancel()
	}
	if _, err := e.sbx(ctx, "stop", e.targetSandboxName(id)); err != nil && !isNoSuch(err) {
		return err
	}
	return nil
}

func isNoSuch(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "no such") || strings.Contains(m, "not found")
}

// Teardown removes the sandbox and any host worktrees (keeping reused per-task sandboxes until ReleaseTask).
func (e *Executor) Teardown(ctx context.Context, id core.RunID) error {
	var rerr error
	if r := e.run(id); r != nil {
		r.mu.Lock()
		r.stopped = true
		r.mu.Unlock()
		r.cancel()
		select {
		case <-r.done:
		case <-ctx.Done():
			rerr = ctx.Err()
		}
	}
	reusedTask := false
	if e.cfg.Reuse {
		if entry, ok := e.book.Get(id); ok && entry.Spec.TaskKey != "" {
			reusedTask = true
		}
	}
	if !reusedTask {
		if _, err := e.sbx(ctx, "rm", "-f", e.targetSandboxName(id)); err != nil && !isNoSuch(err) {
			rerr = errors.Join(rerr, err)
		}
	}
	e.mu.Lock()
	delete(e.runs, id)
	e.mu.Unlock()
	if e.cfg.ContainerCheckout() {
		e.book.Forget(id)
		return rerr
	}
	return errors.Join(rerr, e.book.Teardown(ctx, id))
}

// List returns the run ids of this executor's sandboxes.
func (e *Executor) List(ctx context.Context) ([]core.RunID, error) {
	res, err := e.sbx(ctx, "ls", "-q")
	if err != nil {
		return nil, err
	}
	var ids []core.RunID
	for _, line := range strings.Split(res.Stdout, "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, e.prefix()) && len(line) > len(e.prefix()) {
			ids = append(ids, core.RunID(strings.TrimPrefix(line, e.prefix())))
		}
	}
	return ids, nil
}
