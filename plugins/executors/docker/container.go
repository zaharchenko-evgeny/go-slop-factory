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

func (e *Executor) ContainerCheckout() bool { return e.cfg.ContainerCheckout() }
func (e *Executor) ReusesTask() bool        { return e.cfg.Reuse }

func (e *Executor) taskContainerName(taskKey string) string {
	return "factory-" + common.Sanitize(e.name) + "-task-" + common.Sanitize(taskKey)
}

func (e *Executor) targetContainerName(id core.RunID) string {
	if entry, ok := e.book.Get(id); ok && e.cfg.ReusesSpec(entry.Spec) {
		return e.taskContainerName(entry.Spec.TaskKey)
	}
	return e.containerName(id)
}

func (e *Executor) startContainerArgs(name, image string, entry common.Entry, ws runtimekit.Workspace) []string {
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
	for _, m := range common.ContainerMounts(entry.Spec, ws) {
		mode := "rw"
		if m.ReadOnly {
			mode = "ro"
		}
		args = append(args, mount(m.Path, mode)...)
	}
	args = append(args, image, "sh", "-c", "trap 'exit 0' TERM INT; while :; do sleep 3600 & wait $!; done")
	return args
}

func (e *Executor) ensureContainer(ctx context.Context, name, image string, entry common.Entry, ws runtimekit.Workspace) (bool, error) {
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
	if _, err := e.run(ctx, e.startContainerArgs(name, image, entry, ws)...); err != nil {
		return false, err
	}
	return true, nil
}

func (e *Executor) envFilePath(ws runtimekit.Workspace) string {
	if ws.ConfigDir == "" {
		return ""
	}
	p := filepath.Join(ws.ConfigDir, "env.list")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

func (e *Executor) dockerExecShell(ctx context.Context, ws runtimekit.Workspace, envFile, script string) (Result, error) {
	name := e.targetContainerName(ws.RunID)
	args := []string{"exec"}
	if envFile != "" {
		args = append(args, "--env-file", envFile)
	}
	args = append(args, name, "sh", "-c", script)
	return e.run(ctx, args...)
}

func (e *Executor) startContainerMode(ctx context.Context, entry common.Entry, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	image, err := e.image(ctx)
	if err != nil {
		return runtimekit.RunHandle{}, err
	}
	envFile, envFlags, err := e.writeEnv(ws, cmd)
	if err != nil {
		return runtimekit.RunHandle{}, err
	}
	name := e.targetContainerName(ws.RunID)
	created, err := e.ensureContainer(ctx, name, image, entry, ws)
	if err != nil {
		return runtimekit.RunHandle{}, err
	}
	if len(entry.Spec.Environment.Repos) > 0 && (created || !entry.Spec.Restore) {
		if _, err := e.dockerExecShell(ctx, ws, envFile, common.ContainerPrepareScript(entry.Spec, ws)); err != nil {
			if created {
				_, _ = e.run(context.WithoutCancel(ctx), "rm", "-f", name)
			}
			return runtimekit.RunHandle{}, fmt.Errorf("checkout in container: %w", err)
		}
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
	args = append(args, common.WrapPrompt(cmd)...)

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
		var err error
		out.Outcome, err = common.ReadOutcome(ws.OutDir)
		return out, err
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
	e.mu.Lock()
	delete(e.running, ws.RunID)
	e.mu.Unlock()
	if entry, ok := e.book.Get(ws.RunID); ok {
		if f, lerr := common.OpenLog(entry.Spec.StateDir, ws.RunID); lerr == nil {
			_, _ = f.WriteString(out.Stdout + out.Stderr)
			f.Close()
		}
	}
	var err error
	out.Outcome, err = common.ReadOutcome(ws.OutDir)
	return out, err
}

func (e *Executor) HeadSHA(ctx context.Context, ws runtimekit.Workspace) (string, error) {
	if ws.WorkDir == "" {
		return "", nil
	}
	res, err := e.dockerExecShell(ctx, ws, "", fmt.Sprintf("git -C %q rev-parse --verify --quiet HEAD || true", ws.WorkDir))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Stdout), nil
}

func (e *Executor) HasUnpushedCommits(ctx context.Context, ws runtimekit.Workspace) (bool, error) {
	res, err := e.dockerExecShell(ctx, ws, "", common.ContainerHasUnpushedScript(ws))
	if err != nil {
		return false, fmt.Errorf("check unpushed commits in container: %w", err)
	}
	return strings.TrimSpace(res.Stdout) != "0", nil
}

func (e *Executor) VerifyHygiene(ctx context.Context, ws runtimekit.Workspace) error {
	detach := false
	if entry, ok := e.book.Get(ws.RunID); ok {
		detach = entry.Spec.Detach
	}
	if _, err := e.dockerExecShell(ctx, ws, "", common.ContainerHygieneScript(ws, detach)); err != nil {
		return fmt.Errorf("hygiene in container: %w", err)
	}
	return nil
}

func (e *Executor) PushBranch(ctx context.Context, ws runtimekit.Workspace, branch string) (string, error) {
	if branch == "" {
		return "", fmt.Errorf("push branch: empty branch")
	}
	res, err := e.dockerExecShell(ctx, ws, e.envFilePath(ws), common.ContainerPushScript(ws, branch))
	if err != nil {
		return "", fmt.Errorf("push %s from container: %w", branch, err)
	}
	lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
	return strings.TrimSpace(lines[len(lines)-1]), nil
}

// StopTask stops a reused per-task container without removing its disk state.
func (e *Executor) StopTask(ctx context.Context, taskKey string) error {
	if taskKey == "" {
		return nil
	}
	if _, err := e.run(ctx, "stop", "-t", "10", e.taskContainerName(taskKey)); err != nil && !isNoSuch(err) {
		return fmt.Errorf("stop task container %s: %w", taskKey, err)
	}
	return nil
}

func (e *Executor) ReleaseTask(ctx context.Context, taskKey string) error {
	if taskKey == "" {
		return nil
	}
	if _, err := e.run(ctx, "rm", "-f", e.taskContainerName(taskKey)); err != nil && !isNoSuch(err) {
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

func (e *Executor) nowTime() time.Time {
	if e.now != nil {
		return e.now()
	}
	return time.Now()
}

func (e *Executor) activeContainerNames(exclude core.RunID) map[string]bool {
	e.mu.Lock()
	ids := make([]core.RunID, 0, len(e.execRuns)+len(e.running))
	for id, r := range e.execRuns {
		if id == exclude {
			continue
		}
		select {
		case <-r.done:
		default:
			ids = append(ids, id)
		}
	}
	for id := range e.running {
		if id != exclude {
			ids = append(ids, id)
		}
	}
	e.mu.Unlock()
	active := make(map[string]bool, len(ids))
	for _, id := range ids {
		active[e.targetContainerName(id)] = true
	}
	return active
}

// PruneIdle removes exited per-task containers of this executor that have been stopped longer than
// reuse_ttl, excluding any taskKey in keepTaskKeys or active in this process.
func (e *Executor) PruneIdle(ctx context.Context, keepTaskKeys []string) (int, error) {
	ttl := e.cfg.ReuseTTLDuration()
	if ttl <= 0 {
		return 0, nil
	}
	res, err := e.run(ctx, "ps", "-a", "--filter", "label=factory.name="+e.name, "--filter", "status=exited", "--format", "{{.Names}}")
	if err != nil {
		return 0, fmt.Errorf("prune idle containers: list: %w", err)
	}
	keep := make(map[string]bool, len(keepTaskKeys))
	for _, k := range keepTaskKeys {
		if k != "" {
			keep[strings.ToLower(e.taskContainerName(k))] = true
		}
	}
	taskPrefix := "factory-" + common.Sanitize(e.name) + "-task-"
	active := e.activeContainerNames("")
	var candidates []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		name := strings.TrimSpace(line)
		if name != "" && strings.HasPrefix(name, taskPrefix) && !active[name] && !keep[strings.ToLower(name)] {
			candidates = append(candidates, name)
		}
	}
	if len(candidates) == 0 {
		return 0, nil
	}
	inspectArgs := append([]string{"inspect", "--format", "{{.Name}} {{.State.FinishedAt}}"}, candidates...)
	ins, err := e.run(ctx, inspectArgs...)
	if err != nil && (!isNoSuch(err) || strings.TrimSpace(ins.Stdout) == "") {
		return 0, fmt.Errorf("prune idle containers: inspect: %w", err)
	}
	now := e.nowTime()
	pruned := 0
	var errs []error
	for _, line := range strings.Split(ins.Stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[0], "/")
		finishedAt, err := time.Parse(time.RFC3339Nano, fields[1])
		if err != nil || finishedAt.IsZero() || now.Sub(finishedAt) < ttl || e.activeContainerNames("")[name] {
			continue
		}
		// Omit -f so Docker atomically refuses to delete a container restarted concurrently.
		if _, err := e.run(ctx, "rm", name); err != nil {
			if !isNoSuch(err) && !isRunningContainerErr(err) {
				errs = append(errs, fmt.Errorf("prune idle container %s: %w", name, err))
			}
			continue
		}
		pruned++
	}
	return pruned, errors.Join(errs...)
}
