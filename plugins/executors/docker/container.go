package docker

import (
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

var _ runtimekit.ContainerExecutor = (*Executor)(nil)

type execRun struct {
	cancel   context.CancelFunc
	done     chan struct{}
	res      Result
	err      error
	stopped  bool
	timedOut bool
	mu       sync.Mutex
}

func (e *Executor) taskContainerName(taskKey string) string {
	return "factory-" + common.Sanitize(e.name) + "-task-" + common.Sanitize(taskKey)
}

func (e *Executor) startContainerArgs(name, image string, tools bool, entry common.Entry, ws runtimekit.Workspace) []string {
	args := []string{"run", "-d",
		"--name", name,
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
	if e.uid != "" {
		args = append(args, "--user", e.uid)
	}
	for _, m := range common.ContainerMounts(entry.Spec, ws, e.cfg.Config, !tools) {
		args = append(args, mount(m)...)
	}
	args = append(args, image, "sh", "-c", "trap 'exit 0' TERM INT; while :; do sleep 3600 & wait $!; done")
	return args
}

func (e *Executor) ensureContainer(ctx context.Context, name, image string, tools bool, entry common.Entry, ws runtimekit.Workspace) (bool, error) {
	if e.cfg.ReusesSpec(entry.Spec) {
		if res, err := e.run(ctx, "ps", "-a", "--filter", "name=^/"+name+"$", "--format", "{{.State}}"); err == nil {
			state := strings.ToLower(strings.TrimSpace(res.Stdout))
			switch {
			case state == "running":
				return false, nil
			case state != "":
				if _, serr := e.run(ctx, "start", name); serr == nil {
					return false, nil
				}
				if ctx.Err() != nil {
					return false, ctx.Err()
				}
				_, _ = e.run(context.WithoutCancel(ctx), "rm", "-f", name)
			}
		}
	}
	if _, err := e.run(ctx, e.startContainerArgs(name, image, tools, entry, ws)...); err != nil {
		return false, err
	}
	return true, nil
}

// envFileName is the run's env file in the workspace config dir. writeEnv creates it and the exec
// paths pass it as --env-file, so a preflight or a push sees the same secrets the agent does.
const envFileName = "secrets.env"

func (e *Executor) envFilePath(ws runtimekit.Workspace) string {
	if ws.ConfigDir == "" {
		return ""
	}
	p := filepath.Join(ws.ConfigDir, envFileName)
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

func (e *Executor) dockerExecShell(ctx context.Context, ws runtimekit.Workspace, envFile, script string) (Result, error) {
	return e.dockerExecShellEnv(ctx, ws, envFile, nil, script)
}

func (e *Executor) dockerExecShellEnv(ctx context.Context, ws runtimekit.Workspace, envFile string, envFlags []string, script string) (Result, error) {
	name := e.Target(ws.RunID)
	args := []string{"exec"}
	if envFile != "" {
		args = append(args, "--env-file", envFile)
	}
	for _, kv := range envFlags {
		args = append(args, "-e", kv)
	}
	args = append(args, name, "sh", "-c", script)
	return e.run(ctx, args...)
}

func (e *Executor) preflightContainerRun(ctx context.Context, entry common.Entry, ws runtimekit.Workspace, cmd runtimekit.AgentCmd, envFile string, envFlags []string) ([]string, error) {
	if script := teamSetupPath(entry.Spec.DefinitionDir); script != "" {
		prologue, err := e.runTeamPreflight(ctx, entry, ws, cmd, envFile, envFlags, script)
		if err != nil {
			return nil, err
		}
		return common.WrapPromptPre(cmd, "", prologue), nil
	}
	if err := e.Preflight(ctx, ws, cmd); err != nil {
		return nil, err
	}
	return common.WrapPrompt(cmd, common.EnginePathDir(entry.Spec)), nil
}

func (e *Executor) startContainerMode(ctx context.Context, entry common.Entry, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	image, tools, err := e.image(ctx, entry.Spec)
	if err != nil {
		return runtimekit.RunHandle{}, err
	}
	envFile, envFlags, err := e.writeEnv(ws, cmd)
	if err != nil {
		return runtimekit.RunHandle{}, err
	}
	name := e.Target(ws.RunID)
	created, err := e.ensureContainer(ctx, name, image, tools, entry, ws)
	if err != nil {
		return runtimekit.RunHandle{}, err
	}
	if len(entry.Spec.Environment.Repos) > 0 && (created || !entry.Spec.Restore) {
		if _, err := e.dockerExecShellEnv(ctx, ws, envFile, envFlags, common.ContainerPrepareScript(entry.Spec, ws)); err != nil {
			if created {
				_, _ = e.run(context.WithoutCancel(ctx), "rm", "-f", name)
			}
			return runtimekit.RunHandle{}, fmt.Errorf("checkout in container: %w", err)
		}
	}
	agentCmd, err := e.preflightContainerRun(ctx, entry, ws, cmd, envFile, envFlags)
	if err != nil {
		if created {
			_, _ = e.run(context.WithoutCancel(ctx), "rm", "-f", name)
		}
		return runtimekit.RunHandle{}, err
	}
	workDir := cmd.WorkDir
	if workDir == "" {
		workDir = ws.WorkDir
	}
	args := []string{"exec", "-w", workDir}
	if envFile != "" {
		args = append(args, "--env-file", envFile)
	}
	for _, kv := range envFlags {
		args = append(args, "-e", kv)
	}
	args = append(args, name)
	args = append(args, agentCmd...)

	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	r := &execRun{cancel: cancel, done: make(chan struct{})}
	e.mu.Lock()
	if e.execRuns == nil {
		e.execRuns = map[core.RunID]*execRun{}
	}
	e.execRuns[ws.RunID] = r
	e.mu.Unlock()

	go func() {
		defer close(r.done)
		defer cancel()
		execCtx := runCtx
		if e.cfg.TimeoutSec > 0 {
			var c context.CancelFunc
			execCtx, c = context.WithTimeout(runCtx, time.Duration(e.cfg.TimeoutSec)*time.Second)
			defer c()
		}
		res, err := e.run(execCtx, args...)
		r.mu.Lock()
		r.res, r.err = res, err
		r.timedOut = errors.Is(execCtx.Err(), context.DeadlineExceeded)
		r.mu.Unlock()
	}()
	return runtimekit.RunHandle{RunID: ws.RunID, ExternalID: name, StartedAt: time.Now()}, nil
}

func (e *Executor) collectContainerMode(ctx context.Context, ws runtimekit.Workspace) (runtimekit.RunOutput, error) {
	out := runtimekit.RunOutput{RunID: ws.RunID}
	e.mu.Lock()
	r := e.execRuns[ws.RunID]
	e.mu.Unlock()
	if r == nil {
		out.State = core.RunStateLost
		return out, nil
	}
	select {
	case <-r.done:
	case <-ctx.Done():
		return out, ctx.Err()
	}
	r.mu.Lock()
	out.Stdout, out.Stderr = r.res.Stdout, r.res.Stderr
	switch {
	case r.stopped:
		out.State = core.RunStateCancelled
	case r.timedOut || r.err != nil:
		out.State = core.RunStateFailed
		out.ExitCode = -1
		var ee *exec.ExitError
		if errors.As(r.err, &ee) {
			out.ExitCode = ee.ExitCode()
		} else if r.err != nil {
			out.Stderr += "\n" + r.err.Error()
		}
		if r.timedOut {
			out.Stderr += fmt.Sprintf("\nrun timed out after %ds", e.cfg.TimeoutSec)
		}
	default:
		out.State = core.RunStateSucceeded
	}
	r.mu.Unlock()
	e.End(ws.RunID)
	if entry, ok := e.book.Get(ws.RunID); ok {
		if f, lerr := common.OpenLog(entry.Spec.StateDir, ws.RunID); lerr == nil {
			_, _ = f.WriteString(out.Stdout + out.Stderr)
			f.Close()
		}
	}
	return out, nil
}

// containerExec runs a script in the run's container; withEnv passes the run's env-file.
func (e *Executor) containerExec(ctx context.Context, ws runtimekit.Workspace, script string, withEnv bool) (string, error) {
	envFile := ""
	if withEnv {
		envFile = e.envFilePath(ws)
	}
	res, err := e.dockerExecShell(ctx, ws, envFile, script)
	return res.Stdout, err
}

func (e *Executor) stopContainer(ctx context.Context, name string) error {
	if _, err := e.run(ctx, "stop", "-t", "10", name); err != nil && !isNoSuch(err) {
		return err
	}
	return nil
}

func (e *Executor) removeContainer(ctx context.Context, name string) error {
	if _, err := e.run(ctx, "rm", "-f", name); err != nil && !isNoSuch(err) {
		return err
	}
	return nil
}

func isRunningContainerErr(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "is running") || strings.Contains(m, "running container")
}

// idleContainers lists this executor's exited task containers with the time they exited.
func (e *Executor) idleContainers(ctx context.Context, skip func(string) bool) ([]common.IdleTarget, error) {
	res, err := e.run(ctx, "ps", "-a", "--filter", "label=factory.name="+e.name, "--filter", "status=exited", "--format", "{{.Names}}")
	if err != nil {
		return nil, fmt.Errorf("prune idle containers: list: %w", err)
	}
	taskPrefix := "factory-" + common.Sanitize(e.name) + "-task-"
	var candidates []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		name := strings.TrimSpace(line)
		if name != "" && strings.HasPrefix(name, taskPrefix) && !skip(name) {
			candidates = append(candidates, name)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	inspectArgs := append([]string{"inspect", "--format", "{{.Name}} {{.State.FinishedAt}}"}, candidates...)
	ins, err := e.run(ctx, inspectArgs...)
	if err != nil && (!isNoSuch(err) || strings.TrimSpace(ins.Stdout) == "") {
		return nil, fmt.Errorf("prune idle containers: inspect: %w", err)
	}
	var idle []common.IdleTarget
	for _, line := range strings.Split(ins.Stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if finishedAt, err := time.Parse(time.RFC3339Nano, fields[1]); err == nil {
			idle = append(idle, common.IdleTarget{Name: strings.TrimPrefix(fields[0], "/"), Since: finishedAt})
		}
	}
	return idle, nil
}

// removeIdleContainer omits -f so Docker atomically refuses to delete a container restarted concurrently.
func (e *Executor) removeIdleContainer(ctx context.Context, name string) (bool, error) {
	if _, err := e.run(ctx, "rm", name); err != nil {
		if isNoSuch(err) || isRunningContainerErr(err) {
			return false, nil
		}
		return false, fmt.Errorf("prune idle container %s: %w", name, err)
	}
	return true, nil
}

// newContainers wires the shared container-mode logic to docker.
func (e *Executor) newContainers() *common.Containers {
	image := e.cfg.Image
	if image == "" {
		image = e.cfg.Dockerfile
	}
	return &common.Containers{
		Noun: "container", Name: e.name, Image: image, Config: e.cfg.Config, Book: &e.book, Checkout: e.cfg.ContainerCheckout(),
		Now:     func() time.Time { return e.now() },
		OwnName: e.containerName, TaskName: e.taskContainerName,
		Shell: e.containerExec, StopTarget: e.stopContainer, DeleteTarget: e.removeContainer,
		ListIdle: e.idleContainers, DeleteIfIdle: e.removeIdleContainer,
	}
}
