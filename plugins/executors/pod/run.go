package pod

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

const (
	maxCapture      = 16 << 20 // bytes of agent output kept in RunOutput
	maxFollowStalls = 30       // consecutive follow failures without new output
	cleanupTimeout  = 30 * time.Second
)

// runState is one started run. stopped is guarded by Executor.mu.
type runState struct {
	ctx       context.Context // cancelled by Stop and Teardown
	cancel    context.CancelFunc
	stopRelay context.CancelFunc
	pod       string
	ws        runtimekit.Workspace
	cmd       runtimekit.AgentCmd
	started   time.Time
	stopped   bool
}

func (e *Executor) Start(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	entry, ok := e.book.Get(ws.RunID)
	if !ok {
		return runtimekit.RunHandle{}, fmt.Errorf("run %s was not prepared by executor %s", ws.RunID, e.name)
	}
	if err := e.Begin(ws.RunID); err != nil {
		return runtimekit.RunHandle{}, err
	}
	h, err := e.start(ctx, entry, ws, cmd)
	if err != nil {
		e.End(ws.RunID)
		return runtimekit.RunHandle{}, err
	}
	return h, nil
}

func (e *Executor) start(ctx context.Context, entry common.Entry, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (runtimekit.RunHandle, error) {
	env, err := envScript(common.ExplicitEnv(e.cfg.Config, cmd, e.getenv))
	if err != nil {
		return runtimekit.RunHandle{}, err
	}
	pod := e.Target(ws.RunID)
	created := false
	fail := func(err error) (runtimekit.RunHandle, error) {
		if created {
			_ = e.deletePod(context.WithoutCancel(ctx), pod)
		}
		return runtimekit.RunHandle{}, err
	}
	if created, err = e.awaitPod(ctx, pod, entry, ws.RunID); err != nil {
		return fail(err)
	}
	teamSetup := e.hasTeamSetup()
	workDir := cmd.WorkDir
	if workDir == "" {
		workDir = ws.WorkDir
	}
	files := []memFile{
		{Path: envPath(ws), Data: env, Mode: 0o600},
		{Path: launcherPath(ws), Data: launcher(ws, workDir, common.WrapPrompt(cmd, ""), !teamSetup && e.cfg.FactoryImage != ""), Mode: 0o755},
	}
	if _, err := e.shell(ctx, pod, mkdirScript(ws)); err != nil {
		return fail(fmt.Errorf("create run dirs in pod: %w", err))
	}
	if err := e.copyIn(ctx, pod, []string{ws.ConfigDir, ws.SkillsDir}, files); err != nil {
		return fail(fmt.Errorf("copy run files into pod: %w", err))
	}
	if len(entry.Spec.Environment.Repos) > 0 && (created || !entry.Spec.Restore) {
		// a reused pod may still carry the previous run's policy, which would block the fetch
		if !created {
			if err := e.deletePolicy(ctx, pod); err != nil {
				return fail(err)
			}
		}
		if _, err := e.shell(ctx, pod, sourceEnv(ws)+common.ContainerPrepareScript(entry.Spec, ws)); err != nil {
			return fail(fmt.Errorf("checkout in pod: %w", err))
		}
	}
	// the checkout needs the git host, so the policy lands after it and before the agent runs
	if teamSetup {
		if err := e.runTeamSetup(ctx, pod, entry.Spec, ws, cmd); err != nil {
			return fail(err)
		}
	} else if err := e.Preflight(ctx, ws, cmd); err != nil {
		return fail(err)
	}
	if err := e.applyPolicy(ctx, pod, entry, ws.RunID); err != nil {
		return fail(err)
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	relayCtx, stopRelay := context.WithCancel(runCtx)
	go e.relay(relayCtx, pod, ws, cmd)
	if _, err := e.shell(ctx, pod, launchScript(ws)); err != nil {
		stopRelay()
		cancel()
		return fail(fmt.Errorf("launch agent: %w", err))
	}
	now := e.now()
	e.mu.Lock()
	e.runs[ws.RunID] = &runState{ctx: runCtx, cancel: cancel, stopRelay: stopRelay, pod: pod, ws: ws, cmd: cmd, started: now}
	e.mu.Unlock()
	return runtimekit.RunHandle{RunID: ws.RunID, ExternalID: pod, StartedAt: now}, nil
}

// runTeamSetup runs the mounted definition's setup.sh inside the existing agent container, then
// any declared environment warm-up script, then verifies that the agent CLI is on PATH.
func (e *Executor) runTeamSetup(ctx context.Context, pod string, spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) error {
	offline := common.NetworkMode(spec, e.cfg.Config).Mode == "none"
	if _, err := e.shell(ctx, pod, teamSetupScript(spec, ws, offline)); err != nil {
		return fmt.Errorf("run team setup in pod %q of executor %q: %w", e.Containers.Image, e.name, err)
	}
	if p := common.TeamEnvSetupPath(kubekit.DefinitionDir, spec); p != "" {
		script := sourceEnv(ws) + common.ToolsPathPrologue() + sourceSetupPath(ws) + common.ExportPath + "\n" + common.SetupScript(ws.RootDir, p)
		if _, err := e.shell(ctx, pod, script); err != nil {
			return fmt.Errorf("run the environment setup script in pod %q of executor %q: %w", e.Containers.Image, e.name, err)
		}
	}
	check := common.ToolsPathPrologue() + sourceSetupPath(ws) + common.ExportPath + "\n" + e.BinaryCheckScript(cmd.Binary)
	if _, err := e.shell(ctx, pod, check); err != nil {
		return fmt.Errorf("agent CLI %q is not in pod %q of executor %q: %w", cmd.Binary, e.Containers.Image, e.name, err)
	}
	return nil
}

// copyIn unpacks dirs and files into the pod at their absolute paths.
func (e *Executor) copyIn(ctx context.Context, pod string, dirs []string, files []memFile) error {
	pr, pw := io.Pipe()
	werr := make(chan error, 1)
	go func() {
		err := writeTar(pw, dirs, files)
		pw.CloseWithError(err)
		werr <- err
	}()
	_, err := e.run(ctx, e.execCall(pod, pr, nil, "tar", "-xf", "-", "-C", "/"))
	pr.CloseWithError(io.ErrClosedPipe)
	if w := <-werr; w != nil {
		return w
	}
	return err
}

// countWriter forwards agent output and counts delivered bytes, the offset of the next reconnect.
type countWriter struct {
	w   io.Writer
	n   *int64
	err error
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	*c.n += int64(n)
	if err != nil {
		c.err = err
	}
	return n, err
}

// follow streams agent.log into sink until the agent finishes, reconnecting from the byte
// offset after a dropped stream. It returns nil on completion.
func (e *Executor) follow(ctx context.Context, r *runState, sink io.Writer, offset *int64) error {
	stalls := 0
	for {
		before := *offset
		cw := &countWriter{w: sink, n: offset}
		_, err := e.run(ctx, e.execCall(r.pod, nil, cw, "sh", "-c", followScript(r.ws, *offset)))
		switch {
		case cw.err != nil:
			return cw.err
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case kubekit.IsNotFound(err):
			return err
		}
		if *offset > before {
			stalls = 0
		}
		if stalls++; stalls > maxFollowStalls {
			return fmt.Errorf("follow agent log of %s: %w", r.pod, err)
		}
		select {
		case <-time.After(e.retryDelay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (e *Executor) readExit(ctx context.Context, r *runState) (int, error) {
	res, err := e.run(ctx, e.execCall(r.pod, nil, nil, "cat", exitPath(r.ws)))
	if err != nil {
		return 0, fmt.Errorf("read exit code: %w", err)
	}
	code, err := strconv.Atoi(strings.TrimSpace(res.Stdout))
	if err != nil {
		return 0, fmt.Errorf("read exit code: unexpected %q", res.Stdout)
	}
	return code, nil
}

// Collect follows the agent's log until it exits, then settles the run state.
func (e *Executor) Collect(ctx context.Context, ws runtimekit.Workspace) (runtimekit.RunOutput, error) {
	out := runtimekit.RunOutput{RunID: ws.RunID}
	r := e.getRun(ws.RunID)
	if r == nil {
		out.State = core.RunStateLost
		return out, nil
	}
	defer r.stopRelay()
	fctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(r.ctx, cancel)()
	if e.cfg.TimeoutSec > 0 {
		var c context.CancelFunc
		fctx, c = context.WithDeadline(fctx, r.started.Add(time.Duration(e.cfg.TimeoutSec)*time.Second))
		defer c()
	}
	captured := &common.LimitedBuffer{Max: maxCapture}
	var sink io.Writer = captured
	if r.cmd.Stdout != nil {
		sink = io.MultiWriter(captured, r.cmd.Stdout)
	}
	var offset int64
	ferr := e.follow(fctx, r, sink, &offset)

	e.mu.Lock()
	stopped := r.stopped || r.ctx.Err() != nil
	e.mu.Unlock()
	timedOut := ferr != nil && !stopped && ctx.Err() == nil && errors.Is(ferr, context.DeadlineExceeded)
	switch {
	case ferr == nil:
	case ctx.Err() != nil:
		return out, ctx.Err() // the agent keeps running in its pod
	case kubekit.IsNotFound(ferr):
		return e.lost(out, ws)
	case !stopped && !timedOut:
		return out, ferr
	}
	cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer ccancel()
	if timedOut {
		if _, err := e.shell(cctx, r.pod, stopScript(r.ws)); err != nil && !kubekit.IsNotFound(err) {
			return out, fmt.Errorf("stop timed out run: %w", err)
		}
	}
	if ferr != nil {
		// the follow was cut short: pick up whatever the agent wrote before it died
		if err := e.follow(cctx, r, sink, &offset); err != nil && !kubekit.IsNotFound(err) {
			return out, err
		}
	}
	out.Stdout = captured.String()
	return e.settle(cctx, r, out, stopped, timedOut)
}

// settle reads the exit code and maps the result to a run state.
func (e *Executor) settle(ctx context.Context, r *runState, out runtimekit.RunOutput, stopped, timedOut bool) (runtimekit.RunOutput, error) {
	ws := r.ws
	code, err := e.readExit(ctx, r)
	if kubekit.IsNotFound(err) {
		return e.lost(out, ws)
	}
	if err != nil {
		return out, err
	}
	e.fetchReports(ctx, r)
	e.End(ws.RunID)
	out.ExitCode = code
	switch {
	case stopped:
		out.State = core.RunStateCancelled
	case timedOut:
		out.State, out.ExitCode = core.RunStateFailed, -1
		out.Stderr = fmt.Sprintf("run timed out after %ds", e.cfg.TimeoutSec)
	case code == 0:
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

// fetchReports copies what the agent reported from the pod to the run's config dir on this host. The
// reports explain the run and decide nothing, so a failure is only logged.
func (e *Executor) fetchReports(ctx context.Context, r *runState) {
	if r.ws.ConfigDir == "" {
		return
	}
	file := filepath.Join(r.ws.ConfigDir, runtimekit.RunReportsFile)
	res, err := e.shell(ctx, r.pod, "#op:reports\ncat "+common.ShQuote(file)+" 2>/dev/null || true\n")
	if err == nil && res.Stdout != "" {
		err = os.WriteFile(file, []byte(res.Stdout), 0o600)
	}
	if err != nil {
		log.Printf("pod executor %s: fetch reports of run %s: %v", e.name, r.ws.RunID, err)
	}
}

// lost reports a run whose pod vanished; whatever outcome reached the host is still read.
func (e *Executor) lost(out runtimekit.RunOutput, ws runtimekit.Workspace) (runtimekit.RunOutput, error) {
	e.End(ws.RunID)
	out.State = core.RunStateLost
	return out, nil
}
