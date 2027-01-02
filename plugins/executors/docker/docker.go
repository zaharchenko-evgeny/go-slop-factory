// Package docker runs the agent in a Docker container on top of host git worktrees.
// Every path is mounted at the same location inside the container, so the worktrees' gitdir
// pointers keep working and run paths need no translation.
package docker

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
const Type = "docker"

// Result is what one docker invocation printed.
type Result struct{ Stdout, Stderr string }

// Runner runs `docker <args...>`. Tests inject a fake.
type Runner func(ctx context.Context, args ...string) (Result, error)

// DefaultRunner shells out to the docker CLI.
func DefaultRunner(ctx context.Context, args ...string) (Result, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	res := Result{Stdout: strings.TrimSpace(out.String()), Stderr: strings.TrimSpace(errb.String())}
	if err != nil {
		return res, fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, res.Stderr)
	}
	return res, nil
}

// Executor implements runtimekit.Executor with Docker containers.
type Executor struct {
	*common.Containers
	name   string
	cfg    Config
	run    Runner
	book   common.Book
	getenv func(string) string
	now    func() time.Time
	uid    string // "uid:gid" the container runs as

	mu       sync.Mutex
	stopped  map[core.RunID]bool
	execRuns map[core.RunID]*execRun
	baseMu   sync.Mutex // serialises the Dockerfile build of the base image
	baseTag  string
	tools    *common.ToolImageBuilder
}

var (
	_ runtimekit.Executor          = (*Executor)(nil)
	_ runtimekit.ContainerExecutor = (*Executor)(nil)
)

// Config is the docker executor's executors.<name> block.
type Config struct {
	common.Config `yaml:",inline"`
	Image         string `yaml:"image,omitempty"`
	Dockerfile    string `yaml:"dockerfile,omitempty"`
	CPUs          int    `yaml:"cpus,omitempty"`
	Memory        string `yaml:"memory,omitempty"`
}

// New builds a Docker executor that shells out to docker from its executors.<name> block.
func New(name string, cfg runtimekit.ExecutorConfig) (*Executor, error) {
	var c Config
	if err := cfg.Decode(&c); err != nil {
		return nil, fmt.Errorf("executor %q: %w", name, err)
	}
	if err := c.ValidateCheckout(); err != nil {
		return nil, fmt.Errorf("executor %q: %w", name, err)
	}
	if c.Dockerfile != "" && !filepath.IsAbs(c.Dockerfile) && cfg.BaseDir != "" {
		c.Dockerfile = filepath.Join(cfg.BaseDir, c.Dockerfile)
	}
	return NewWithRunner(name, c, DefaultRunner)
}

// NewWithRunner builds a Docker executor with a custom command runner.
func NewWithRunner(name string, cfg Config, run Runner) (*Executor, error) {
	if cfg.Image == "" && cfg.Dockerfile == "" {
		return nil, fmt.Errorf("executor %q: docker needs image or dockerfile", name)
	}
	e := &Executor{
		name: name, cfg: cfg, run: run, getenv: os.Getenv, now: time.Now,
		uid:     strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid()),
		stopped: map[core.RunID]bool{},
	}
	e.tools = common.NewToolImageBuilder(e.dockerRunner)
	e.Containers = e.newContainers()
	return e, nil
}

func (e *Executor) Name() string { return e.name }

// MountsEngineBinary reports that docker mounts the host engine binary read-only at EngineBinDir.
func (e *Executor) MountsEngineBinary() bool { return true }

func (e *Executor) Caps() runtimekit.Caps {
	return runtimekit.Caps{Isolation: "container", NetworkPolicy: true, ReadOnlyMount: true, RestoreWorkspace: e.cfg.Reuse}
}

func (e *Executor) containerName(id core.RunID) string {
	return "factory-" + common.Sanitize(e.name) + "-" + common.Sanitize(string(id))
}

// Prepare builds the workspace (host worktrees or container-local paths). An allowlist cannot be enforced by plain docker, so it is refused.
func (e *Executor) Prepare(ctx context.Context, spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	if spec.DefinitionDir == "" && spec.Resolved != nil {
		spec.DefinitionDir = spec.Resolved.DefinitionDir
	}
	if p := common.NetworkMode(spec, e.cfg.Config); p.Mode == "allowlist" {
		return runtimekit.Workspace{}, fmt.Errorf("executor %q: docker cannot enforce a network allowlist; use network mode none/open or the docker-sandbox executor", e.name)
	}
	if err := common.EnsureToolsDir(spec, e.cfg.Config); err != nil {
		return runtimekit.Workspace{}, fmt.Errorf("executor %q: %w", e.name, err)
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

func mount(m common.RepoMount) []string {
	target := m.Target
	if target == "" {
		target = m.Path
	}
	mode := "rw"
	if m.ReadOnly {
		mode = "ro"
	}
	return []string{"-v", m.Path + ":" + target + ":" + mode}
}

// runArgs builds the exact `docker run` argument list for a run.
func (e *Executor) runArgs(image string, tools bool, entry common.Entry, ws runtimekit.Workspace, cmd runtimekit.AgentCmd, envFile string, envFlags []string) []string {
	args := []string{"run", "-d",
		"--name", e.containerName(ws.RunID),
		"--label", "factory.name=" + e.name,
		"--label", "factory.run=" + string(ws.RunID),
	}
	if common.NetworkMode(entry.Spec, e.cfg.Config).Mode == "none" {
		args = append(args, "--network=none")
	}
	if e.cfg.CPUs > 0 {
		args = append(args, "--cpus", strconv.Itoa(e.cfg.CPUs))
	}
	if e.cfg.Memory != "" {
		args = append(args, "--memory", e.cfg.Memory)
	}
	args = append(args, "--user", e.uid)
	for _, m := range common.Mounts(entry.Spec, ws, e.cfg.Config, !tools) {
		args = append(args, mount(m)...)
	}
	if ws.ConfigDir != "" {
		args = append(args, mount(common.RepoMount{Path: reportsFile(ws)})...) // the only file of the config dir that the agent may write
	}
	if len(ws.RepoDirs) > 0 {
		args = append(args, mount(common.RepoMount{Path: common.MirrorsDir(entry.Spec)})...) // git object stores behind the worktrees
	}
	workDir := cmd.WorkDir
	if workDir == "" {
		workDir = ws.WorkDir
	}
	args = append(args, "-w", workDir)
	if envFile != "" {
		args = append(args, "--env-file", envFile)
	}
	for _, kv := range envFlags {
		args = append(args, "-e", kv)
	}
	args = append(args, image)
	return append(args, e.PrepareTargetArgv(entry.Spec, ws, cmd)...)
}

// writeEnv stores cfg.Secrets, cfg.Env and cmd.Env in a 0600 env-file so they never show up in `ps`.
// Without a config dir it returns them as -e flags instead, which is refused when secrets are set.
func (e *Executor) writeEnv(ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (envFile string, envFlags []string, err error) {
	lines := common.FormatEnv(common.ExplicitEnv(e.cfg.Config, cmd, e.getenv))
	if ws.ConfigDir == "" {
		if len(common.ExplicitEnv(common.Config{Secrets: e.cfg.Secrets}, runtimekit.AgentCmd{}, e.getenv)) > 0 {
			return "", nil, errors.New("secrets need a config dir")
		}
		return "", lines, nil
	}
	if len(lines) == 0 {
		return "", nil, nil
	}
	for _, kv := range lines {
		if strings.ContainsAny(kv, "\r\n") {
			k, _, _ := strings.Cut(kv, "=")
			return "", nil, fmt.Errorf("env %s: a docker env-file value cannot span lines", k)
		}
	}
	p := filepath.Join(ws.ConfigDir, envFileName)
	if err := os.MkdirAll(ws.ConfigDir, 0o755); err != nil {
		return "", nil, fmt.Errorf("write docker env-file: %w", err)
	}
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return "", nil, fmt.Errorf("write docker env-file: %w", err)
	}
	return p, nil, nil
}

func reportsFile(ws runtimekit.Workspace) string {
	return filepath.Join(ws.ConfigDir, runtimekit.RunReportsFile)
}

// createReportsFile makes the file to mount: docker would make a directory in its place.
func createReportsFile(ws runtimekit.Workspace) error {
	if ws.ConfigDir == "" {
		return nil
	}
	if err := os.MkdirAll(ws.ConfigDir, 0o755); err != nil {
		return fmt.Errorf("create the reports file: %w", err)
	}
	f, err := os.OpenFile(reportsFile(ws), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create the reports file: %w", err)
	}
	return f.Close()
}

func (e *Executor) Start(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	entry, ok := e.book.Get(ws.RunID)
	if !ok {
		return runtimekit.RunHandle{}, fmt.Errorf("run %s was not prepared by executor %s", ws.RunID, e.name)
	}
	if err := e.Begin(ws.RunID); err != nil {
		return runtimekit.RunHandle{}, err
	}
	releaseRunning := func() { e.End(ws.RunID) }

	if e.cfg.ContainerCheckout() {
		h, err := e.startContainerMode(ctx, entry, ws, cmd)
		if err != nil {
			releaseRunning()
			return runtimekit.RunHandle{}, err
		}
		return h, nil
	}
	image, tools, err := e.image(ctx, entry.Spec)
	if err != nil {
		releaseRunning()
		return runtimekit.RunHandle{}, err
	}
	envFile, envFlags, err := e.writeEnv(ws, cmd)
	if err != nil {
		releaseRunning()
		return runtimekit.RunHandle{}, err
	}
	if err := createReportsFile(ws); err != nil {
		releaseRunning()
		return runtimekit.RunHandle{}, err
	}
	res, err := e.run(ctx, e.runArgs(image, tools, entry, ws, cmd, envFile, envFlags)...)
	if err != nil {
		releaseRunning()
		return runtimekit.RunHandle{}, err
	}
	now := time.Now()
	e.mu.Lock()
	delete(e.stopped, ws.RunID)
	e.mu.Unlock()
	id := res.Stdout
	if id == "" {
		id = e.containerName(ws.RunID)
	}
	return runtimekit.RunHandle{RunID: ws.RunID, ExternalID: id, StartedAt: now}, nil
}

func isNoSuch(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such")
}

// Collect waits for the container, then fetches its logs.
func (e *Executor) Collect(ctx context.Context, ws runtimekit.Workspace) (runtimekit.RunOutput, error) {
	if e.cfg.ContainerCheckout() {
		return e.collectContainerMode(ctx, ws)
	}
	out := runtimekit.RunOutput{RunID: ws.RunID}
	name := e.containerName(ws.RunID)
	waitCtx := ctx
	if e.cfg.TimeoutSec > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, time.Duration(e.cfg.TimeoutSec)*time.Second)
		defer cancel()
	}
	res, err := e.run(waitCtx, "wait", name)
	timedOut := false
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return out, ctx.Err()
	case waitCtx.Err() != nil:
		timedOut = true
		stopCtx, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		_, serr := e.run(stopCtx, "stop", "-t", "5", name)
		stopCancel()
		if serr != nil && !isNoSuch(serr) {
			return out, serr
		}
	case isNoSuch(err):
		e.End(ws.RunID)
		out.State = core.RunStateLost
		return out, nil
	default:
		return out, err
	}
	if !timedOut {
		out.ExitCode, err = strconv.Atoi(strings.TrimSpace(res.Stdout))
		if err != nil {
			return out, fmt.Errorf("docker wait %s: unexpected output %q", name, res.Stdout)
		}
	} else {
		out.ExitCode = -1
	}
	logsCtx, logsCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	logs, err := e.run(logsCtx, "logs", name)
	logsCancel()
	if err != nil && !isNoSuch(err) {
		return out, err
	}
	out.Stdout, out.Stderr = logs.Stdout, logs.Stderr
	if timedOut {
		out.Stderr += fmt.Sprintf("\nrun timed out after %ds", e.cfg.TimeoutSec)
	}
	e.End(ws.RunID)
	e.mu.Lock()
	stopped := e.stopped[ws.RunID]
	e.mu.Unlock()
	switch {
	case stopped:
		out.State = core.RunStateCancelled
	case out.ExitCode == 0:
		out.State = core.RunStateSucceeded
	default:
		out.State = core.RunStateFailed
	}
	if entry, ok := e.book.Get(ws.RunID); ok {
		if f, lerr := common.OpenLog(entry.Spec.StateDir, ws.RunID); lerr == nil {
			_, _ = f.WriteString(out.Stdout + out.Stderr)
			f.Close()
		}
	}
	return out, nil
}

func (e *Executor) Stop(ctx context.Context, id core.RunID) error {
	e.mu.Lock()
	e.stopped[id] = true
	r := e.execRuns[id]
	e.mu.Unlock()
	if r != nil {
		r.mu.Lock()
		r.stopped = true
		r.mu.Unlock()
		r.cancel()
		return nil
	}
	return e.stopContainer(ctx, e.Target(id))
}

// Teardown removes single-run containers and host worktrees (keeping reused per-task containers
// until StopTask, ReleaseTask, or PruneIdle).
func (e *Executor) Teardown(ctx context.Context, id core.RunID) error {
	var rerr error
	e.mu.Lock()
	r := e.execRuns[id]
	e.mu.Unlock()
	if r != nil {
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
	reusedTask := e.Reused(id)
	targetName := e.Target(id)
	entry, hasEntry := e.book.Get(id)
	e.End(id)
	e.mu.Lock()
	delete(e.stopped, id)
	delete(e.execRuns, id)
	e.mu.Unlock()
	if hasEntry && entry.WS.ConfigDir != "" {
		if err := os.Remove(filepath.Join(entry.WS.ConfigDir, envFileName)); err != nil && !errors.Is(err, os.ErrNotExist) {
			rerr = errors.Join(rerr, fmt.Errorf("remove env file for run %s: %w", id, err))
		}
	}
	if !reusedTask {
		rerr = errors.Join(rerr, e.removeContainer(ctx, targetName))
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

// List returns the run ids of this executor's containers (running or exited).
func (e *Executor) List(ctx context.Context) ([]core.RunID, error) {
	res, err := e.run(ctx, "ps", "-a", "--filter", "label=factory.name="+e.name, "--format", `{{.Label "factory.run"}}`)
	if err != nil {
		return nil, err
	}
	var ids []core.RunID
	for _, line := range strings.Split(res.Stdout, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			ids = append(ids, core.RunID(line))
		}
	}
	return ids, nil
}
