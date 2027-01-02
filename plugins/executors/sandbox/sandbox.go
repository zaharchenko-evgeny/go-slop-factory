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
	unrelay  func() // ends the relay of the run
	done     chan struct{}
	res      Result
	err      error
	stopped  bool
	timedOut bool
	mu       sync.Mutex
}

// Executor implements runtimekit.Executor with Docker Sandboxes.
type Executor struct {
	*common.Containers
	name   string
	cfg    Config
	sbx    Runner
	stream common.StreamRunner
	docker Runner
	book   common.Book
	getenv func(string) string
	now    func() time.Time

	baseMu    sync.Mutex
	mu        sync.Mutex
	runs      map[core.RunID]*execRun
	baseTag   string
	builtTag  string
	tools     *common.ToolImageBuilder
	envLocks  map[string]*sync.Mutex
	builtEnvs map[string]builtEnvTemplate
}

var (
	_ runtimekit.Executor          = (*Executor)(nil)
	_ runtimekit.ContainerExecutor = (*Executor)(nil)
)

// Config is the docker-sandbox executor's executors.<name> block.
type Config struct {
	common.Config  `yaml:",inline"`
	Template       string `yaml:"template,omitempty"`
	Dockerfile     string `yaml:"dockerfile,omitempty"`
	Pull           string `yaml:"pull,omitempty"`
	EnvTemplates   bool   `yaml:"env_templates,omitempty"`
	EnvTemplateTTL string `yaml:"env_template_ttl,omitempty"`
	CPUs           int    `yaml:"cpus,omitempty"`
	Memory         string `yaml:"memory,omitempty"`
	AuthFiles      string `yaml:"auth_files,omitempty"`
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
	if c.EnvTemplates && !c.ContainerCheckout() {
		return nil, fmt.Errorf("executor %q: env_templates requires checkout: container", name)
	}
	if c.EnvTemplateTTL != "" {
		ttl, err := time.ParseDuration(c.EnvTemplateTTL)
		if err != nil {
			return nil, fmt.Errorf("executor %q: invalid env_template_ttl %q: %w", name, c.EnvTemplateTTL, err)
		}
		if ttl < 0 {
			return nil, fmt.Errorf("executor %q: env_template_ttl %q must not be negative", name, c.EnvTemplateTTL)
		}
	}
	if c.Dockerfile != "" && !filepath.IsAbs(c.Dockerfile) && cfg.BaseDir != "" {
		c.Dockerfile = filepath.Join(cfg.BaseDir, c.Dockerfile)
	}
	return NewWithRunner(name, c, DefaultRunner)
}

// NewWithRunner builds a sandbox executor with a custom sbx runner.
func NewWithRunner(name string, cfg Config, sbx Runner) (*Executor, error) {
	e := &Executor{
		name:      name,
		cfg:       cfg,
		sbx:       sbx,
		stream:    common.StreamCLI("sbx"),
		docker:    defaultDockerRunner,
		getenv:    os.Getenv,
		now:       time.Now,
		runs:      map[core.RunID]*execRun{},
		envLocks:  map[string]*sync.Mutex{},
		builtEnvs: map[string]builtEnvTemplate{},
	}
	e.Containers = e.newContainers()
	e.tools = common.NewToolImageBuilder(e.dockerRunner)
	return e, nil
}

// dockerRunner adapts the executor's docker runner for the tool image builder, which reads stdout
// only.
func (e *Executor) dockerRunner(ctx context.Context, args ...string) (string, error) {
	res, err := e.docker(ctx, args...)
	return res.Stdout, err
}

func (e *Executor) Name() string { return e.name }

// MountsEngineBinary reports that a sandbox mounts the host engine binary read-only at EngineBinDir.
func (e *Executor) MountsEngineBinary() bool { return true }

func (e *Executor) Caps() runtimekit.Caps {
	return runtimekit.Caps{Isolation: "microvm", NetworkPolicy: true, ReadOnlyMount: true, RestoreWorkspace: e.cfg.Reuse, Relay: true}
}

func (e *Executor) prefix() string { return "factory-" + common.Sanitize(e.name) + "-" }

func (e *Executor) sandboxName(id core.RunID) string { return e.prefix() + common.Sanitize(string(id)) }

func (e *Executor) Prepare(ctx context.Context, spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	if common.TeamSetupPath(spec.DefinitionDir) == "" {
		if err := common.EnsureToolsDir(spec, e.cfg.Config); err != nil {
			return runtimekit.Workspace{}, fmt.Errorf("executor %q: %w", e.name, err)
		}
	}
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
		fmt.Fprintf(&b, "export %s=%s\n", k, common.ShQuote(v))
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

// execArgs builds `sbx exec` for the agent command, with setupDirs and pathDir first on PATH.
func (e *Executor) execArgs(ws runtimekit.Workspace, cmd runtimekit.AgentCmd, envFile string, envFlags, setupDirs []string, pathDir string) []string {
	workDir := cmd.WorkDir
	if workDir == "" {
		workDir = ws.WorkDir
	}
	args := []string{"exec", "-w", workDir}
	for _, kv := range envFlags {
		args = append(args, "-e", kv)
	}
	args = append(args, e.Target(ws.RunID))
	return append(args, execCommandArgs(cmd, envFile, setupDirs, pathDir)...)
}

func (e *Executor) Start(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	entry, ok := e.book.Get(ws.RunID)
	if !ok {
		return runtimekit.RunHandle{}, fmt.Errorf("run %s was not prepared by executor %s", ws.RunID, e.name)
	}
	if err := e.Begin(ws.RunID); err != nil {
		return runtimekit.RunHandle{}, err
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	r := &execRun{cancel: cancel, done: make(chan struct{})}
	e.mu.Lock()
	e.runs[ws.RunID] = r
	e.mu.Unlock()
	releaseRun := func() {
		cancel()
		e.mu.Lock()
		if e.runs[ws.RunID] == r {
			delete(e.runs, ws.RunID)
		}
		e.mu.Unlock()
		e.End(ws.RunID)
	}

	hostSock := common.RunSocket(cmd)
	cmd, sock := common.RelocateRunSocket(cmd, ws.RunID)
	envFile, envFlags, err := e.writeEnvFile(ws, cmd)
	if err != nil {
		releaseRun()
		return runtimekit.RunHandle{}, err
	}
	name := e.Target(ws.RunID)
	created, err := e.ensureSandbox(ctx, name, entry, ws, envFile)
	if err != nil {
		releaseRun()
		return runtimekit.RunHandle{}, err
	}
	if err := e.prepareContainerCheckout(ctx, created, entry, ws, envFile); err != nil {
		if created {
			_, _ = e.sbx(context.WithoutCancel(ctx), "rm", "-f", name)
		}
		releaseRun()
		return runtimekit.RunHandle{}, err
	}
	setupDirs, err := e.PrepareTarget(ctx, ws, cmd)
	if err != nil {
		releaseRun()
		return runtimekit.RunHandle{}, err
	}

	// sbx exec cannot detach, so it runs in a goroutine that outlives the Start call.
	args := e.execArgs(ws, cmd, envFile, envFlags, setupDirs, common.EnginePathDir(entry.Spec))
	stopRelay := e.relay(ws.RunID, name, hostSock, sock).Start(runCtx)
	r.mu.Lock()
	r.unrelay = stopRelay
	r.mu.Unlock()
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
		stopRelay() // before sbx stop: an exec would start the sandbox again
		r.mu.Lock()
		r.res, r.err = res, err
		r.timedOut = errors.Is(execCtx.Err(), context.DeadlineExceeded)
		r.mu.Unlock()
		if r.timedOut && (!e.Reused(ws.RunID) || !e.Active(ws.RunID)[name]) {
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
		return out, nil
	}
	select {
	case <-r.done:
	case <-ctx.Done():
		return out, ctx.Err()
	}
	e.End(ws.RunID)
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
	return out, nil
}

func (e *Executor) Stop(ctx context.Context, id core.RunID) error {
	if r := e.run(id); r != nil {
		r.stop()
	}
	return e.stopSandbox(ctx, e.Target(id))
}

func isNoSuch(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "no such") || strings.Contains(m, "not found")
}

// Teardown removes single-run sandboxes and host worktrees (keeping reused per-task sandboxes
// until StopTask, ReleaseTask, or PruneIdle).
func (e *Executor) Teardown(ctx context.Context, id core.RunID) error {
	var rerr error
	if r := e.run(id); r != nil {
		r.stop()
		select {
		case <-r.done:
		case <-ctx.Done():
			rerr = ctx.Err()
		}
	}
	reusedTask := e.Reused(id)
	targetName := e.Target(id)
	e.mu.Lock()
	delete(e.runs, id)
	e.mu.Unlock()
	e.End(id)
	entry, hasEntry := e.book.Get(id)
	if hasEntry && entry.WS.ConfigDir != "" {
		if err := os.Remove(filepath.Join(entry.WS.ConfigDir, "env.sh")); err != nil && !errors.Is(err, os.ErrNotExist) {
			rerr = errors.Join(rerr, fmt.Errorf("remove sandbox env.sh: %w", err))
		}
	}
	if !reusedTask {
		rerr = errors.Join(rerr, e.removeSandbox(ctx, targetName))
		if hasEntry {
			rerr = errors.Join(rerr, common.RemoveToolsDir(entry.Spec, e.cfg.Config))
		}
	}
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
