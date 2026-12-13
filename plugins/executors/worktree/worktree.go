// Package worktree is the host executor: it prepares git worktrees on the host and runs the
// agent as a child process of the factory, with a filtered environment.
package worktree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

const (
	// Type is the executor type name in factory.yaml.
	Type       = "worktree"
	stopGrace  = 3 * time.Second
	maxCapture = 1 << 20
)

// Executor implements runtimekit.Executor on the host.
type Executor struct {
	name   string
	cfg    Config
	book   common.Book
	getenv func(string) string
	env    func() []string

	mu    sync.Mutex
	procs map[core.RunID]*proc
}

var _ runtimekit.Executor = (*Executor)(nil)

type proc struct {
	cmd      *exec.Cmd
	done     chan struct{}
	started  time.Time
	stdout   *common.LimitedBuffer
	stderr   *common.LimitedBuffer
	logFile  *os.File
	mu       sync.Mutex
	stopped  bool
	timedOut bool
	exit     int
	waitErr  error
}

// Config is the worktree executor's executors.<name> block. network is accepted and not enforced.
type Config = common.Config

// New builds a host executor from its executors.<name> block.
func New(name string, cfg runtimekit.ExecutorConfig) (*Executor, error) {
	var c Config
	if err := cfg.Decode(&c); err != nil {
		return nil, fmt.Errorf("executor %q: %w", name, err)
	}
	return newExecutor(name, c), nil
}

func newExecutor(name string, cfg Config) *Executor {
	return &Executor{name: name, cfg: cfg, getenv: os.Getenv, env: os.Environ, procs: map[core.RunID]*proc{}}
}

func (e *Executor) Name() string { return e.name }

func (e *Executor) Caps() runtimekit.Caps {
	return runtimekit.Caps{Isolation: "host", RestoreWorkspace: true}
}

// Prepare builds the host worktree and links the running binary into the run's config dir, so the
// agent calls the same engine build the orchestrator runs.
func (e *Executor) Prepare(ctx context.Context, spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	ws, err := e.book.Prepare(ctx, spec)
	if err != nil {
		return ws, err
	}
	if err := e.runEnvSetup(ctx, spec, ws); err != nil {
		return ws, err
	}
	binDir := filepath.Join(ws.ConfigDir, "bin")
	if ws.ConfigDir == "" {
		return ws, nil
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return ws, fmt.Errorf("engine bin dir: %w", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return ws, fmt.Errorf("engine binary: %w", err)
	}
	link := filepath.Join(binDir, "factory")
	if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
		return ws, fmt.Errorf("engine link: %w", err)
	}
	if err := os.Symlink(exe, link); err != nil {
		return ws, fmt.Errorf("engine link: %w", err)
	}
	ws.Meta["engine_path"] = binDir
	return ws, nil
}

// runEnvSetup runs the environment's setup script in the prepared workspace, after the checkout and
// before the agent starts.
func (e *Executor) runEnvSetup(ctx context.Context, spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace) error {
	p := common.SetupScriptPath(spec.DefinitionDir, spec)
	if p == "" {
		return nil
	}
	cmd := exec.CommandContext(ctx, "sh", p)
	cmd.Dir = ws.RootDir
	cmd.Env = os.Environ()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("environment setup script %s: %w: %s", p, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// buildEnv is the child environment: allowlisted host variables, explicit config, then the
// agent's own env, with the engine dir first on PATH and the tool bin dirs right after it.
func (e *Executor) buildEnv(ws runtimekit.Workspace, cmd runtimekit.AgentCmd) map[string]string {
	env := common.HostEnv(e.env())
	for k, v := range common.ExplicitEnv(e.cfg, cmd, e.getenv) {
		env[k] = v
	}
	env["PATH"] = common.PrependPath(ws.Meta["tool_path"], env["PATH"])
	env["PATH"] = common.PrependPath(ws.Meta["engine_path"], env["PATH"])
	return env
}

// lookPath finds binary in the child's PATH (exec.LookPath would use the parent's).
func lookPath(binary, path string) (string, error) {
	if strings.Contains(binary, "/") {
		return binary, nil
	}
	for _, dir := range filepath.SplitList(path) {
		p := filepath.Join(dir, binary)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("executable %q not found in PATH", binary)
}

func (e *Executor) Start(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	entry, ok := e.book.Get(ws.RunID)
	if !ok {
		return runtimekit.RunHandle{}, fmt.Errorf("run %s was not prepared by executor %s", ws.RunID, e.name)
	}
	p := &proc{
		done:   make(chan struct{}),
		stdout: &common.LimitedBuffer{Max: maxCapture},
		stderr: &common.LimitedBuffer{Max: maxCapture},
	}
	e.mu.Lock()
	if existing := e.procs[ws.RunID]; existing != nil {
		select {
		case <-existing.done:
		default:
			e.mu.Unlock()
			return runtimekit.RunHandle{}, fmt.Errorf("run %s is already running", ws.RunID)
		}
	}
	e.procs[ws.RunID] = p
	e.mu.Unlock()
	releaseProc := func() {
		e.mu.Lock()
		if e.procs[ws.RunID] == p {
			delete(e.procs, ws.RunID)
		}
		e.mu.Unlock()
	}

	processLock, err := common.LockAgentProcess(ctx, entry.Spec.StateDir, ws.RunID)
	if err != nil {
		releaseProc()
		return runtimekit.RunHandle{}, err
	}
	defer processLock.Close()
	env := e.buildEnv(ws, cmd)
	bin, err := lookPath(cmd.Binary, env["PATH"])
	if err != nil {
		releaseProc()
		return runtimekit.RunHandle{}, err
	}
	logFile, err := common.OpenLog(entry.Spec.StateDir, ws.RunID)
	if err != nil {
		releaseProc()
		return runtimekit.RunHandle{}, err
	}
	p.logFile = logFile
	log := common.NewSafeWriter(logFile)
	c := exec.Command(bin, cmd.Args...)
	if cmd.WorkDir != "" {
		c.Dir = cmd.WorkDir
	} else {
		c.Dir = ws.WorkDir
	}
	c.Env = common.FormatEnv(env)
	c.Stdout = teeWriter{log, p.stdout}
	if cmd.Stdout != nil {
		c.Stdout = io.MultiWriter(c.Stdout, cmd.Stdout)
	}
	c.ExtraFiles = []*os.File{processLock}
	c.Stderr = teeWriter{log, p.stderr}
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if cmd.PromptFile != "" {
		in, err := os.Open(cmd.PromptFile)
		if err != nil {
			logFile.Close()
			releaseProc()
			return runtimekit.RunHandle{}, fmt.Errorf("open prompt file: %w", err)
		}
		defer in.Close() // the child has its own descriptor once started
		c.Stdin = in
	}
	if err := c.Start(); err != nil {
		logFile.Close()
		releaseProc()
		return runtimekit.RunHandle{}, fmt.Errorf("start %s: %w", cmd.Binary, err)
	}
	_ = common.WriteAgentPID(entry.Spec.StateDir, ws.RunID, c.Process.Pid)
	p.mu.Lock()
	p.cmd, p.started = c, time.Now()
	p.mu.Unlock()

	var timer *time.Timer
	if e.cfg.TimeoutSec > 0 {
		timer = time.AfterFunc(time.Duration(e.cfg.TimeoutSec)*time.Second, func() {
			p.mu.Lock()
			p.timedOut = true
			p.mu.Unlock()
			killGroup(c, syscall.SIGKILL)
		})
	}
	go func() {
		err := c.Wait()
		if timer != nil {
			timer.Stop()
		}
		p.mu.Lock()
		p.waitErr, p.exit = err, c.ProcessState.ExitCode()
		p.mu.Unlock()
		_ = os.Remove(common.AgentPIDPath(entry.Spec.StateDir, ws.RunID))
		logFile.Close()
		close(p.done)
	}()
	return runtimekit.RunHandle{RunID: ws.RunID, ExternalID: fmt.Sprint(c.Process.Pid), StartedAt: p.started}, nil
}

type teeWriter struct {
	a *common.SafeWriter
	b *common.LimitedBuffer
}

func (t teeWriter) Write(p []byte) (int, error) {
	t.b.Write(p)
	return t.a.Write(p)
}

func killGroup(c *exec.Cmd, sig syscall.Signal) {
	if c.Process != nil {
		_ = syscall.Kill(-c.Process.Pid, sig) // negative pid: the whole process group
	}
}

func (e *Executor) proc(id core.RunID) *proc {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.procs[id]
}

// state derives the run state; it must only be called after p.done is closed.
func (p *proc) state() core.RunState {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.stopped:
		return core.RunStateCancelled
	case p.timedOut, p.exit != 0:
		return core.RunStateFailed
	}
	return core.RunStateSucceeded
}

// Collect waits for the run to finish, then returns its exit status, captured output and outcome.json.
func (e *Executor) Collect(ctx context.Context, ws runtimekit.Workspace) (runtimekit.RunOutput, error) {
	out := runtimekit.RunOutput{RunID: ws.RunID}
	p := e.proc(ws.RunID)
	if p == nil {
		out.State = core.RunStateLost
		if dir := stateDirOf(e, ws.RunID); dir != "" {
			if b, err := os.ReadFile(common.LogPath(dir, ws.RunID)); err == nil {
				out.Stdout = string(b)
			}
		}
		var err error
		out.Outcome, err = common.ReadOutcome(ws.OutDir)
		return out, err
	}
	select {
	case <-p.done:
	case <-ctx.Done():
		return out, ctx.Err()
	}
	out.State, out.Stdout, out.Stderr = p.state(), p.stdout.String(), p.stderr.String()
	p.mu.Lock()
	out.ExitCode = p.exit
	if p.timedOut {
		out.Stderr += fmt.Sprintf("\nrun timed out after %ds", e.cfg.TimeoutSec)
	}
	p.mu.Unlock()
	var err error
	out.Outcome, err = common.ReadOutcome(ws.OutDir)
	return out, err
}

func stateDirOf(e *Executor, id core.RunID) string {
	if entry, ok := e.book.Get(id); ok {
		return entry.Spec.StateDir
	}
	return ""
}

// Stop terminates the run's process group: SIGTERM, then SIGKILL after a short grace period.
func (e *Executor) Stop(ctx context.Context, id core.RunID) error {
	p := e.proc(id)
	if p == nil {
		return common.StopAgentProcess(ctx, stateDirOf(e, id), id)
	}
	select {
	case <-p.done:
		return nil
	default:
	}
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
	killGroup(p.cmd, syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(stopGrace):
		killGroup(p.cmd, syscall.SIGKILL)
		select {
		case <-p.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// Teardown stops the run if needed and removes its worktrees. Logs are kept.
func (e *Executor) Teardown(ctx context.Context, id core.RunID) error {
	serr := e.Stop(ctx, id)
	e.mu.Lock()
	delete(e.procs, id)
	e.mu.Unlock()
	return errors.Join(serr, e.book.Teardown(ctx, id))
}

func (e *Executor) List(ctx context.Context) ([]core.RunID, error) {
	return e.book.IDs(), nil
}
