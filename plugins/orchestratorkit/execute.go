package orchestratorkit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// execRun is the production runFunc adapter for runSet: acquires a semaphore slot, claims the run
// in the journal, executes the agent, finishes teardown before returning, and records the outcome.
// The journal owns which run.start keys ran: a key held by a run that was neither cancelled nor
// lost returns errStarted, also after a restart, so no key runs its agent twice.
// The run.finished delivery is accepted before FinishRun, so a run that leaves the active state
// always has its outcome durable; it is returned claimed.
func (d *driver) execRun(runCtx context.Context, runID core.RunID, envName string, ref core.TaskRef, eff core.Effect, facts core.Facts) (*core.Delivery, error) {
	return d.startRun(runCtx, runID, envName, ref, eff, facts, nil)
}

// startRun is execRun for a run that startedBy describes, nil for a run of a task.
func (d *driver) startRun(runCtx context.Context, runID core.RunID, envName string, ref core.TaskRef, eff core.Effect, facts core.Facts, startedBy map[string]any) (*core.Delivery, error) {
	nodeName, _ := eff.Args["node"].(string)
	branchOverride := str(eff.Args["branch"])
	id := d.identify(nodeName)
	meta := runtimekit.RunMeta{
		RunID: runID, Factory: d.def.Factory.Name, Environment: envName, Task: ref,
		Stage: facts.Task.Stage, Node: nodeName, Agent: id.Agent, Model: id.Model, Harness: id.Harness,
		Executor: d.exName, StartKey: eff.Key, StartedBy: startedBy,
	}
	return d.runAgent(runCtx, meta, facts, branchOverride)
}

func (d *driver) runAgent(runCtx context.Context, meta runtimekit.RunMeta, facts core.Facts, branchOverride string) (*core.Delivery, error) {
	runID, ref, nodeName := meta.RunID, meta.Task, meta.Node
	select {
	case d.sem <- struct{}{}:
		defer func() { <-d.sem }()
	case <-runCtx.Done():
	}
	if err := runCtx.Err(); err != nil {
		return nil, err
	}
	if err := d.checkHalt(runCtx, meta.StartKey); err != nil {
		return nil, err
	}
	if d.sd.IsTaskLeased(ref.Tracker, ref.ID) {
		return nil, errTaskLeased
	}
	if ref.ID == "" {
		lock, err := d.lockRun(runCtx, meta.Record())
		if err != nil {
			return nil, err
		}
		defer lock.Release()
	}
	meta.StartedAt = time.Now()
	claimed, err := d.j.ClaimRun(runCtx, meta.Record())
	if err != nil {
		return nil, fmt.Errorf("claim run %s: %w", runID, err)
	}
	if !claimed {
		return nil, d.refused(runCtx, ref, nodeName)
	}
	sess := runtimekit.ObserveRun(runCtx, nil, d.obs, meta)
	out, publication, runErr := d.execute(sess.Ctx, meta, facts, sess.Env, branchOverride)
	if runCtx.Err() != nil && runErr != nil && !errors.Is(context.Cause(runCtx), errRunCancelled) {
		// A shutdown leaves the run active: the next start settles it as lost (recoverStale).
		stopErr := d.ex.Stop(context.WithoutCancel(runCtx), runID)
		sess.Interrupt(runtimekit.RunResult{State: core.RunStateRunning, Note: "execution interrupted", Err: runCtx.Err()})
		return nil, errors.Join(runCtx.Err(), stopErr)
	}
	return d.completeAgent(runCtx, sess, meta, out, publication, runErr)
}

// refused explains a refused ClaimRun: an active run of the task and node, else errStarted.
func (d *driver) refused(ctx context.Context, ref core.TaskRef, node string) error {
	active, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		return err
	}
	for _, r := range active {
		if ref.ID != "" && r.Tracker == ref.Tracker && r.TaskID == ref.ID && r.Node == node {
			return fmt.Errorf("task %s node %s already has an active run", ref, node)
		}
	}
	return errStarted
}

// runFacts are the facts run.finished is decided with: the outcome and the task's run counts.
func (d *driver) runFacts(ctx context.Context, ref core.TaskRef, runID core.RunID, rep *core.OutcomeReport) *core.RunFacts {
	rf := rep.ToRunFacts()
	rf.ActiveRunID = string(runID)
	if ref.ID == "" {
		return rf
	}
	if c, err := d.j.CountRuns(ctx, ref); err == nil {
		rf.AgentRuns = c.Total
		rf.FixRounds = max(0, c.ByNode[rep.Node]-1)
	} else {
		d.s.logf("count runs of %s: %v", ref, err)
	}
	return rf
}

func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// execute prepares the workspace, runs the agent, checks hygiene and prepares its result for publication.
// A non-nil error means the run failed (the caller turns it into the "failed" outcome). The output is
// returned once the agent was collected, also on a later failure, so the exit code and usage are known.
// obsEnv carries the observer's trace context (TRACEPARENT, OTEL_*) into the agent process.
func (d *driver) execute(ctx context.Context, meta runtimekit.RunMeta, facts core.Facts, obsEnv map[string]string, branchOverride string) (*agentOutput, *runPublication, error) {
	envName, nodeName, runID := meta.Environment, meta.Node, meta.RunID
	fc := d.def.Factory
	node, ok := d.def.Workflow.Nodes[nodeName]
	if !ok {
		return nil, nil, fmt.Errorf("unknown node %q", nodeName)
	}
	caps := d.ex.Caps()
	if minIso := common.MinIsolation(node); minIso != "" && runtimekit.IsolationRank(minIso) > runtimekit.IsolationRank(caps.Isolation) {
		return nil, nil, fmt.Errorf("node %q needs isolation %q, executor %q provides %q", nodeName, minIso, d.exName, caps.Isolation)
	}
	resolved, err := d.resolveRun(ctx, meta)
	if err != nil {
		return nil, nil, err
	}

	envSpec := fc.Environments[envName]
	writeRepos := envSpec.WriteRepos()
	branch := ""
	if len(writeRepos) > 0 {
		branch = firstNonEmpty(branchOverride, vcs.RunBranchForRun(d.def, envName, nodeName, facts.Task, runID))
	}
	taskKey, taskRoot, skillsDir, configDir := d.runDirs(envName, meta.Task.ID, runID)
	for _, p := range []string{skillsDir, configDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return nil, nil, err
		}
	}
	ws, err := d.prepare(ctx, runtimekit.WorkspaceSpec{
		FactoryName: fc.Name, RunID: runID, EnvironmentName: envName, Environment: envSpec, Branch: branch, Detach: vcs.NodeOutput(node) == vcs.OutputReadOnly,
		StateDir: d.sd.Root(), WorkDirRoot: d.s.cfg.WorktreeRoot, TaskKey: taskKey, TaskRoot: taskRoot, SkillsDir: skillsDir, ConfigDir: configDir, AgentName: resolved.Agent, Resolved: &resolved,
	})
	if err != nil {
		return nil, nil, err
	}
	out, err := d.executeAgent(ctx, meta, facts, obsEnv, resolved, ws, branch)
	if err != nil {
		return &out, nil, err
	}
	publish, err := d.shouldPublish(context.WithoutCancel(ctx), node, len(writeRepos) > 0, ws, facts)
	if err != nil {
		return &out, nil, err
	}
	if err := d.verifyWorkspaceHygiene(ctx, ws); err != nil {
		return &out, nil, err
	}
	if publish {
		publication, err := d.runPublication(ctx, envName, writeRepos, ws, branch, vcs.NodeOutput(node) == vcs.OutputCreatePR, facts, &out)
		return &out, publication, err
	}
	return &out, nil, nil
}

// runIdentityEnv exports the run binding `factory` commands and command-harness placeholders read inside the run.
func (d *driver) runIdentityEnv(env map[string]string, envName string, ref core.TaskRef, stage, node string, ws runtimekit.Workspace, branch string) {
	run := runtimekit.RunEnv{Dir: d.def.Dir, Surface: d.s.name, Env: envName, Node: node, RunID: string(ws.RunID), Branch: branch,
		WorkDir: ws.WorkDir, Checkout: ws.Meta["checkout"], Reports: filepath.Join(ws.ConfigDir, runtimekit.RunReportsFile)}
	if ref.ID != "" {
		run.Task, run.Tracker, run.Stage = ref.ID, ref.Tracker, stage
	}
	run.Apply(env)
}

// runEnv is the declared environment of agent plus the run binding and, without a task, the start event.
func (d *driver) runEnv(ctx context.Context, meta runtimekit.RunMeta, agent string, ws runtimekit.Workspace, branch string) (map[string]string, error) {
	env, err := agentEnv(ctx, d.def, meta.Environment, agent)
	if err != nil {
		return nil, err
	}
	startEvent, err := runtimekit.RenderStartEvent(meta.StartedBy)
	if err != nil {
		return nil, err
	}
	d.runIdentityEnv(env, meta.Environment, meta.Task, meta.Stage, meta.Node, ws, branch)
	runtimekit.RunEnv{Event: startEvent}.Apply(env)
	return env, nil
}

// agentRunLimit is the agent run's time budget: the workflow limit plus a waiting ask.
func agentRunLimit(limits core.LimitsConfig, askPol askkit.AskPolicy) time.Duration {
	if limits.RunTimeoutMinutes <= 0 {
		return 0
	}
	limit := time.Duration(limits.RunTimeoutMinutes) * time.Minute
	if askPol.Enabled && askPol.WaitTimeout > 0 {
		limit += askPol.WaitTimeout
	}
	return limit
}

func (d *driver) executeAgent(ctx context.Context, meta runtimekit.RunMeta, facts core.Facts, obsEnv map[string]string, resolved runtimekit.Resolved, ws runtimekit.Workspace, branch string) (agentOutput, error) {
	var out agentOutput
	var err error
	envName, nodeName, runID := meta.Environment, meta.Node, meta.RunID
	rk := runtimekit.Config(d.def)
	agentSpec := rk.Agents[resolved.Agent]
	roleName := resolved.Role
	harness, _ := runtimekit.LookupAgent(d.s.reg, resolved.Harness)
	nodeSettings := runtimekit.NodeSettings(d.def, envName, nodeName)
	askPol, _ := askkit.ResolveAskPolicy(d.def, envName, nodeName)
	skillsDir, configDir := ws.SkillsDir, ws.ConfigDir
	var (
		prompt string
		mcps   map[string]runtimekit.LocalMCPBinding
	)
	if prompt, err = d.preparePromptAndSkills(meta, roleName, facts, ws, branch); err != nil {
		return out, err
	}
	if mcps, err = runtimekit.ResolveLocalMCPs(d.def, envName, resolved.Agent, os.Getenv); err != nil {
		return out, fmt.Errorf("resolve mcps: %w", err)
	}
	promptFile, err := d.writePrompt(ws, prompt)
	if err != nil {
		return out, err
	}
	env, err := d.runEnv(ctx, meta, resolved.Agent, ws, branch)
	if err != nil {
		return out, err
	}
	if askPol.Enabled && meta.Task.ID != "" {
		sockPath, stopAsk, err := askkit.StartAskServer(ctx, configDir, func(reqCtx context.Context, ev core.Event) (int, error) {
			if ev.Environment == "" {
				ev.Environment = envName
			}
			if ev.Task.ID == "" {
				ev.Task = meta.Task
			}
			pr, err := d.eng.ProcessEvent(reqCtx, ev, nil, core.ProcessOpts{})
			if err != nil {
				return 0, err
			}
			if pr.Tick == nil {
				return 0, nil
			}
			return pr.Tick.Applied, nil
		})
		if err != nil {
			return out, fmt.Errorf("start ask server: %w", err)
		}
		defer stopAsk()
		env[runtimekit.EnvAskSocket] = sockPath
	}
	maps.Copy(env, obsEnv)
	trackSession := meta.Task.ID != "" && d.ex.Caps().RestoreWorkspace
	cmd, err := harness.BuildCommand(runtimekit.AgentRunSpec{
		RunID: runID, Node: nodeName, Model: meta.Model, TrackSession: trackSession, Reasoning: agentSpec.Reasoning,
		PromptText: prompt, PromptFile: promptFile, WorkDir: ws.WorkDir, SkillsDir: skillsDir, ConfigDir: configDir,
		MCPs: mcps, Env: env,
		Settings: nodeSettings,
	})
	if err != nil {
		return out, err
	}

	if trackSession && (cmd.SessionID != "" || cmd.SessionFromLine != nil) {
		if err := d.j.UpdateRun(ctx, runID, runtimekit.RunUpdate{SessionID: cmd.SessionID, Branch: branch}); err != nil {
			return out, fmt.Errorf("save session of %s: %w", runID, err)
		}
		if cmd.SessionFromLine != nil {
			cmd.Stdout = &sessionCapture{parse: cmd.SessionFromLine, save: func(id string) error {
				return d.j.UpdateRun(context.WithoutCancel(ctx), runID, runtimekit.RunUpdate{SessionID: id})
			}}
		}
	}
	if err := ctx.Err(); err != nil {
		return out, fmt.Errorf("start agent: %w", err)
	}
	if err := d.refuseCancelledRun(ctx, runID); err != nil {
		return out, err
	}
	out.preHead = d.preRunHead(ctx, ws)
	handle, err := d.ex.Start(ctx, ws, cmd)
	if err != nil {
		return out, fmt.Errorf("%w: start agent: %w", errInfraLaunch, err)
	}
	d.s.logf("run %s: start node=%s env=%s task=%s agent=%s", runID, nodeName, envName, meta.Task.ID, meta.Agent)
	if err := d.refuseCancelledRun(ctx, runID); err != nil {
		return out, err
	}
	// The run limit starts after Start, so a pod that waits for capacity does not consume it.
	runCtx := ctx
	if limit := agentRunLimit(d.def.Workflow.Settings.Limits, askPol); limit > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	if err := d.j.UpdateRun(context.WithoutCancel(ctx), runID, runtimekit.RunUpdate{State: core.RunStateRunning, ExternalID: handle.ExternalID}); err != nil {
		stopErr := d.ex.Stop(context.WithoutCancel(ctx), runID)
		return out, errors.Join(err, stopErr)
	}
	collectCtx, stopCollect := context.WithCancel(runCtx)
	defer stopCollect()
	go d.watchRunCancellation(collectCtx, runID, stopCollect)
	out.RunOutput, out.reported, err = d.collect(collectCtx, ws)
	if err != nil {
		if ctx.Err() == nil && runCtx.Err() != nil {
			_ = d.ex.Stop(context.WithoutCancel(ctx), runID)
			return out, errors.New("agent run timed out")
		}
		return out, fmt.Errorf("collect agent output: %w", err)
	}
	if parsed, ok := d.parseRunUsage(harness, runID, out.RunOutput); ok {
		out.Usage = parsed
	}
	out.runVerdict, err = d.checkRunResult(ctx, meta, ws, out.preHead, &out.RunOutput)
	return out, err
}

func head(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "") + "..."
	}
	return s
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

// agentEnv resolves the env declared on defaults, the environment, and the agent (a value, else
// the host variable) on top of the resolved git identity (defaults.git, then host git env/config,
// else factory), so commits work under the filtered environment of the executors.
func agentEnv(ctx context.Context, def core.Definition, envName, agentName string) (map[string]string, error) {
	rk := runtimekit.Config(def)
	env := runtimekit.GitIdentityEnv(ctx, def.Dir, rk.Defaults.Git)
	env["GIT_TERMINAL_PROMPT"] = "0"
	if fs := os.Getenv("FACTORY_STATE"); fs != "" {
		env["FACTORY_STATE"] = fs
	}
	specs, err := runtimekit.EnvSpecs(def, envName, agentName)
	if err != nil {
		return nil, err
	}
	for name, spec := range specs {
		v := spec.Value
		if v == "" {
			v = os.Getenv(name)
		}
		if v == "" {
			if spec.Required {
				return nil, fmt.Errorf("required env var %s is not set", name)
			}
			continue
		}
		env[name] = v
	}
	return env, nil
}
