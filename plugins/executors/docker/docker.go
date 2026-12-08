// Package docker runs the agent in a Docker container on top of host git worktrees.
// Every path is mounted at the same location inside the container, so the worktrees' gitdir
// pointers keep working and FACTORY_OUT & co. need no translation.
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

// Executor implements core.Executor with Docker containers.
type Executor struct {
	name   string
	cfg    Config
	run    Runner
	book   common.Book
	getenv func(string) string
	uid    string // "uid:gid" the container runs as

	mu      sync.Mutex
	stopped map[core.RunID]bool
	built   bool
}

var _ core.Executor = (*Executor)(nil)

// Config is the docker executor's executors.<name> block.
type Config struct {
	common.Config `yaml:",inline"`
	Image         string `yaml:"image,omitempty"`
	Dockerfile    string `yaml:"dockerfile,omitempty"`
	CPUs          int    `yaml:"cpus,omitempty"`
	Memory        string `yaml:"memory,omitempty"`
}

// New builds a Docker executor that shells out to docker from its executors.<name> block.
func New(name string, cfg core.ExecutorConfig) (*Executor, error) {
	var c Config
	if err := cfg.Decode(&c); err != nil {
		return nil, fmt.Errorf("executor %q: %w", name, err)
	}
	return NewWithRunner(name, c, DefaultRunner)
}

// NewWithRunner builds a Docker executor with a custom command runner.
func NewWithRunner(name string, cfg Config, run Runner) (*Executor, error) {
	if cfg.Image == "" && cfg.Dockerfile == "" {
		return nil, fmt.Errorf("executor %q: docker needs image or dockerfile", name)
	}
	return &Executor{
		name: name, cfg: cfg, run: run, getenv: os.Getenv,
		uid:     strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid()),
		stopped: map[core.RunID]bool{},
	}, nil
}

func (e *Executor) Name() string { return e.name }

func (e *Executor) Caps() core.Caps {
	return core.Caps{Isolation: "container", NetworkPolicy: true, ReadOnlyMount: true}
}

func (e *Executor) containerName(id core.RunID) string {
	return "factory-" + common.Sanitize(e.name) + "-" + common.Sanitize(string(id))
}

// image returns the image to run, building cfg.Dockerfile once when no image is configured.
func (e *Executor) image(ctx context.Context) (string, error) {
	if e.cfg.Image != "" {
		return e.cfg.Image, nil
	}
	tag := "factory-" + common.Sanitize(strings.ToLower(e.name)) + ":latest"
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.built {
		df, err := filepath.Abs(e.cfg.Dockerfile)
		if err != nil {
			return "", err
		}
		if _, err := e.run(ctx, "build", "-t", tag, "-f", df, filepath.Dir(df)); err != nil {
			return "", err
		}
		e.built = true
	}
	return tag, nil
}

// Prepare builds the host worktrees. An allowlist cannot be enforced by plain docker, so it is refused.
func (e *Executor) Prepare(ctx context.Context, spec core.WorkspaceSpec) (core.Workspace, error) {
	if p := common.NetworkMode(spec, e.cfg.Config); p.Mode == "allowlist" {
		return core.Workspace{}, fmt.Errorf("executor %q: docker cannot enforce a network allowlist; use network mode none/open or the docker-sandbox executor", e.name)
	}
	return e.book.Prepare(ctx, spec)
}

func mount(path, mode string) []string { return []string{"-v", path + ":" + path + ":" + mode} }

// runArgs builds the exact `docker run` argument list for a run.
func (e *Executor) runArgs(image string, entry common.Entry, ws core.Workspace, cmd core.AgentCmd, envFile string) []string {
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
	for _, m := range common.Mounts(ws) {
		mode := "rw"
		if m.ReadOnly {
			mode = "ro"
		}
		args = append(args, mount(m.Path, mode)...)
	}
	if len(ws.RepoDirs) > 0 {
		args = append(args, mount(common.MirrorsDir(entry.Spec), "rw")...) // git object stores behind the worktrees
	}
	args = append(args, "-w", ws.WorkDir)
	if envFile != "" {
		args = append(args, "--env-file", envFile)
	}
	for _, kv := range common.FormatEnv(common.ExplicitEnv(common.Config{Env: e.cfg.Env}, cmd, e.getenv)) {
		args = append(args, "-e", kv)
	}
	args = append(args, image)
	return append(args, common.WrapPrompt(cmd)...)
}

// writeSecrets stores cfg.Secrets in a 0600 env-file so they never show up in `ps`.
func (e *Executor) writeSecrets(ws core.Workspace) (string, error) {
	var lines []string
	for name, hostVar := range e.cfg.Secrets {
		if hostVar == "" {
			hostVar = name
		}
		if v := e.getenv(hostVar); v != "" {
			lines = append(lines, name+"="+v)
		}
	}
	if len(lines) == 0 {
		return "", nil
	}
	if ws.ConfigDir == "" {
		return "", errors.New("secrets need a config dir")
	}
	p := filepath.Join(ws.ConfigDir, "secrets.env")
	if err := os.MkdirAll(ws.ConfigDir, 0o755); err != nil {
		return "", err
	}
	return p, os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

func (e *Executor) Start(ctx context.Context, ws core.Workspace, cmd core.AgentCmd) (core.RunHandle, error) {
	entry, ok := e.book.Get(ws.RunID)
	if !ok {
		return core.RunHandle{}, fmt.Errorf("run %s was not prepared by executor %s", ws.RunID, e.name)
	}
	image, err := e.image(ctx)
	if err != nil {
		return core.RunHandle{}, err
	}
	envFile, err := e.writeSecrets(ws)
	if err != nil {
		return core.RunHandle{}, err
	}
	res, err := e.run(ctx, e.runArgs(image, entry, ws, cmd, envFile)...)
	if err != nil {
		return core.RunHandle{}, err
	}
	now := time.Now()
	e.mu.Lock()
	delete(e.stopped, ws.RunID)
	e.mu.Unlock()
	id := res.Stdout
	if id == "" {
		id = e.containerName(ws.RunID)
	}
	return core.RunHandle{RunID: ws.RunID, ExternalID: id, StartedAt: now}, nil
}

func isNoSuch(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such")
}

func (e *Executor) Status(ctx context.Context, id core.RunID) (core.RunState, error) {
	res, err := e.run(ctx, "inspect", "--format", "{{.State.Status}} {{.State.ExitCode}}", e.containerName(id))
	if err != nil {
		if isNoSuch(err) {
			if _, ok := e.book.Get(id); ok {
				return core.RunStatePending, nil
			}
			return core.RunStateLost, nil
		}
		return "", err
	}
	status, code, _ := strings.Cut(strings.TrimSpace(res.Stdout), " ")
	switch status {
	case "created", "running", "restarting", "paused":
		return core.RunStateRunning, nil
	case "exited", "dead":
		e.mu.Lock()
		stopped := e.stopped[id]
		e.mu.Unlock()
		switch {
		case stopped:
			return core.RunStateCancelled, nil
		case code == "0":
			return core.RunStateSucceeded, nil
		}
		return core.RunStateFailed, nil
	}
	return core.RunStateLost, nil
}

// Collect waits for the container, then fetches its logs and outcome.json.
func (e *Executor) Collect(ctx context.Context, ws core.Workspace) (core.RunOutput, error) {
	out := core.RunOutput{RunID: ws.RunID}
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
		if _, serr := e.run(context.WithoutCancel(ctx), "stop", "-t", "5", name); serr != nil && !isNoSuch(serr) {
			return out, serr
		}
	case isNoSuch(err):
		out.State = core.RunStateLost
		out.Outcome, err = common.ReadOutcome(ws.OutDir)
		return out, err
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
	logs, err := e.run(context.WithoutCancel(ctx), "logs", name)
	if err != nil && !isNoSuch(err) {
		return out, err
	}
	out.Stdout, out.Stderr = logs.Stdout, logs.Stderr
	if timedOut {
		out.Stderr += fmt.Sprintf("\nrun timed out after %ds", e.cfg.TimeoutSec)
	}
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
	out.Outcome, err = common.ReadOutcome(ws.OutDir)
	return out, err
}

func (e *Executor) Stop(ctx context.Context, id core.RunID) error {
	e.mu.Lock()
	e.stopped[id] = true
	e.mu.Unlock()
	if _, err := e.run(ctx, "stop", "-t", "10", e.containerName(id)); err != nil && !isNoSuch(err) {
		return err
	}
	return nil
}

// Teardown removes the container and the host worktrees.
func (e *Executor) Teardown(ctx context.Context, id core.RunID) error {
	var rerr error
	if _, err := e.run(ctx, "rm", "-f", e.containerName(id)); err != nil && !isNoSuch(err) {
		rerr = err
	}
	e.mu.Lock()
	delete(e.stopped, id)
	e.mu.Unlock()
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
