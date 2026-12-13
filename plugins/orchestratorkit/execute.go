package orchestratorkit

import (
	"bytes"
	"context"
	"encoding/json"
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
	nodeName, _ := eff.Args["node"].(string)
	branchOverride := str(eff.Args["branch"])
	id := d.identify(nodeName)
	meta := runtimekit.RunMeta{
		RunID: runID, Factory: d.def.Factory.Name, Environment: envName, Task: ref,
		Stage: facts.Task.Stage, Node: nodeName, Agent: id.Agent, Model: id.Model, Harness: id.Harness,
		Executor: d.exName, StartKey: eff.Key,
	}
	_, fin, err := d.runAgent(runCtx, meta, facts, branchOverride, nil)
	return fin, err
}

func (d *driver) runAgent(runCtx context.Context, meta runtimekit.RunMeta, facts core.Facts, branchOverride string, recovery *runtimekit.RunRecovery) (core.RunID, *core.Delivery, error) {
	runID, ref, nodeName := meta.RunID, meta.Task, meta.Node
	select {
	case d.sem <- struct{}{}:
		defer func() { <-d.sem }()
	case <-runCtx.Done():
	}
	if err := runCtx.Err(); err != nil {
		if recovery != nil && errors.Is(context.Cause(runCtx), errRunCancelled) {
			return runID, nil, errors.Join(err, d.cancelRecoveredRun(context.WithoutCancel(runCtx), runID, "run cancelled"))
		}
		return "", nil, err
	}
	if err := d.checkHalt(runCtx, meta.StartKey); err != nil {
		if recovery != nil && errors.Is(context.Cause(runCtx), errRunCancelled) {
			return runID, nil, errors.Join(err, d.cancelRecoveredRun(context.WithoutCancel(runCtx), runID, "run cancelled"))
		}
		return "", nil, err
	}
	if d.sd.IsTaskLeased(ref.Tracker, ref.ID) {
		return "", nil, errTaskLeased
	}
	if ref.ID == "" {
		lock, err := d.lockRun(runCtx, meta.Record())
		if err != nil {
			return "", nil, err
		}
		defer lock.Release()
	}
	if recovery == nil {
		meta.StartedAt = time.Now()
		claimed, err := d.j.ClaimRun(runCtx, meta.Record())
		if err != nil {
			return "", nil, fmt.Errorf("claim run %s: %w", runID, err)
		}
		if !claimed {
			return "", nil, d.refused(runCtx, ref, nodeName)
		}
	}
	sess := runtimekit.ObserveRun(runCtx, nil, d.obs, meta)
	out, publication, runErr := d.execute(sess.Ctx, meta, facts, sess.Env, branchOverride, recovery)
	if errors.Is(runErr, errRecoveryDeferred) || errors.Is(runErr, common.ErrAgentProcessActive) {
		sess.Interrupt(runtimekit.RunResult{State: core.RunStateRunning, Note: "recovery deferred", Err: runErr})
		return runID, nil, runErr
	}
	if runCtx.Err() != nil && runErr != nil && !errors.Is(context.Cause(runCtx), errRunCancelled) {
		bg := context.WithoutCancel(runCtx)
		record, err := d.j.GetRun(bg, runID)
		if err != nil || record.Completion != nil || (record.Recovery != nil && recoverable(record.Recovery)) {
			stopErr := d.ex.Stop(bg, runID)
			sess.Interrupt(runtimekit.RunResult{State: core.RunStateRunning, Note: "execution interrupted", Err: runCtx.Err()})
			return runID, nil, errors.Join(runCtx.Err(), err, stopErr)
		}
	}
	return d.completeAgent(runCtx, sess, meta, facts, out, publication, runErr)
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
func (d *driver) execute(ctx context.Context, meta runtimekit.RunMeta, facts core.Facts, obsEnv map[string]string, branchOverride string, recovery *runtimekit.RunRecovery) (*runtimekit.RunOutput, *runPublication, error) {
	envName, nodeName, runID := meta.Environment, meta.Node, meta.RunID
	fc := d.def.Factory
	node, ok := d.def.Workflow.Nodes[nodeName]
	if !ok {
		return nil, nil, fmt.Errorf("unknown node %q", nodeName)
	}
	roleName, agent, err := d.checkAgent(meta, node)
	if err != nil {
		return nil, nil, err
	}
	caps := d.ex.Caps()
	if minIso := common.MinIsolation(node); minIso != "" && runtimekit.IsolationRank(minIso) > runtimekit.IsolationRank(caps.Isolation) {
		return nil, nil, fmt.Errorf("node %q needs isolation %q, executor %q provides %q", nodeName, minIso, d.exName, caps.Isolation)
	}

	envSpec := fc.Environments[envName]
	writeRepos := envSpec.WriteRepos()
	branch := ""
	if recovery != nil {
		branch = recovery.Branch
	} else if len(writeRepos) > 0 {
		branch = firstNonEmpty(branchOverride, vcs.RunBranchForRun(d.def, envName, nodeName, facts.Task, runID))
	}
	taskKey, taskRoot, outDir, skillsDir, configDir := d.runDirs(envName, meta.Task.ID, runID)
	for _, p := range []string{outDir, skillsDir, configDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return nil, nil, err
		}
	}
	defDir, engineBin, err := d.runPaths(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errInfraLaunch, err)
	}
	ws, err := d.ex.Prepare(ctx, runtimekit.WorkspaceSpec{
		FactoryName: fc.Name, RunID: runID, EnvironmentName: envName, Environment: envSpec, Branch: branch, Restore: recovery != nil, Detach: vcs.NodeOutput(node) == vcs.OutputReadOnly,
		StateDir: d.sd.Root(), WorkDirRoot: d.s.cfg.WorktreeRoot, TaskKey: taskKey, TaskRoot: taskRoot, SkillsDir: skillsDir, ConfigDir: configDir, OutDir: outDir,
		DefinitionDir: defDir, EngineBinary: engineBin,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("%w: prepare workspace: %w", errInfraLaunch, err)
	}
	if caps.Isolation == "host" {
		bins, err := d.installHostTools(ctx, ws, runtimekit.ResolveTools(d.def, envName, roleName, agent))
		if err != nil {
			return nil, nil, err
		}
		ws.Meta["tool_path"] = strings.Join(bins, string(os.PathListSeparator))
	}
	var savedCompletion *runtimekit.RunCompletion
	var savedPub savedAgentCompletion
	if recovery != nil {
		if rec, gerr := d.j.GetRun(ctx, runID); gerr == nil && rec.Completion != nil {
			if derr := json.Unmarshal(rec.Completion.PublishData, &savedPub); derr == nil {
				savedCompletion = rec.Completion
			}
		}
	}
	var out runtimekit.RunOutput
	var publish bool
	if savedCompletion != nil {
		out = runtimekit.RunOutput{RunID: runID, State: core.RunStateSucceeded, Outcome: &savedPub.Outcome, Usage: savedCompletion.Usage}
		publish = savedPub.Publish
	} else {
		var checkpoint *runtimekit.RunRecovery
		out, checkpoint, err = d.executeAgent(ctx, meta, facts, obsEnv, recovery, ws, branch)
		if err != nil {
			return &out, nil, err
		}
		bg := context.WithoutCancel(ctx)
		if publish, err = d.shouldPublish(bg, node, len(writeRepos) > 0, ws, facts); err != nil {
			return &out, nil, err
		}
		if checkpoint != nil {
			if err := d.checkpoint(bg, runID, checkpoint); err != nil {
				return &out, nil, fmt.Errorf("%w: %w", errRecoveryDeferred, err)
			}
			pubRaw, _ := json.Marshal(savedAgentCompletion{Publish: publish, Outcome: *out.Outcome})
			if _, err := d.j.ClaimRunCompletion(bg, runID, runtimekit.RunCompletion{
				State:       core.RunStateSucceeded,
				Outcome:     out.Outcome.Outcome,
				Note:        out.Outcome.Note,
				Usage:       out.Usage,
				PublishData: pubRaw,
			}); err != nil {
				return &out, nil, fmt.Errorf("%w: %w", errRecoveryDeferred, err)
			}
		}
	}
	if err := d.verifyWorkspaceHygiene(ctx, ws); err != nil {
		return &out, nil, err
	}
	if publish {
		publication, err := d.runPublication(ctx, envName, writeRepos, ws, branch, vcs.NodeOutput(node) == vcs.OutputCreatePR, facts, out.Outcome)
		return &out, publication, err
	}
	return &out, nil, nil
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

func (d *driver) executeAgent(ctx context.Context, meta runtimekit.RunMeta, facts core.Facts, obsEnv map[string]string, recovery *runtimekit.RunRecovery, ws runtimekit.Workspace, branch string) (runtimekit.RunOutput, *runtimekit.RunRecovery, error) {
	var out runtimekit.RunOutput
	var err error
	envName, nodeName, runID := meta.Environment, meta.Node, meta.RunID
	rk := runtimekit.Config(d.def)
	agentSpec, role := rk.AgentRole(meta.Agent)
	roleName := agentSpec.Role
	harness, _ := runtimekit.LookupAgent(d.s.reg, meta.Harness)
	nodeSettings := runtimekit.NodeSettings(d.def, envName, nodeName)
	askPol, _ := askkit.ResolveAskPolicy(d.def, envName, nodeName)
	outDir, skillsDir, configDir := ws.OutDir, ws.SkillsDir, ws.ConfigDir
	var (
		prompt string
		mcps   map[string]runtimekit.LocalMCPBinding
	)
	if recovery != nil {
		prompt = "Continue the interrupted Factory run in this workspace. Check the existing work and follow the original task and outcome instructions."
	} else {
		if prompt, err = d.preparePromptAndSkills(meta, roleName, facts, ws, branch); err != nil {
			return out, recovery, err
		}
	}
	if roleName != "" {
		if mcps, err = runtimekit.ResolveLocalMCPs(d.def, roleName, os.Getenv); err != nil {
			return out, recovery, fmt.Errorf("resolve mcps: %w", err)
		}
	}
	promptFile := filepath.Join(configDir, "prompt.md")
	var sessionID string
	if recovery != nil {
		promptFile = filepath.Join(configDir, "resume.md")
		sessionID = recovery.SessionID
		if rep, err := common.ReadOutcome(outDir); err == nil && rep != nil {
			// The orphan finished while the daemon was down: collect its outcome, do not run it again.
			out = runtimekit.RunOutput{RunID: runID, State: core.RunStateSucceeded, Outcome: rep}
			if rep.Usage != nil {
				out.Usage = *rep.Usage
			}
			return out, recovery, nil
		}
		if err := os.Remove(filepath.Join(outDir, "outcome.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return out, recovery, fmt.Errorf("clear interrupted outcome: %w", err)
		}
	}
	if err := os.WriteFile(promptFile, []byte(prompt), 0o644); err != nil {
		return out, recovery, err
	}
	env, err := agentEnv(ctx, d.def.Dir, rk.Defaults, role)
	if err != nil {
		return out, recovery, err
	}
	if d.def.Dir != "" {
		env["FACTORY_DIR"] = d.def.Dir
	}
	env["FACTORY_ENV"] = envName
	if meta.Task.ID != "" {
		env["FACTORY_TASK"] = meta.Task.ID
		env["FACTORY_TRACKER"] = meta.Task.Tracker
	}
	if askPol.Enabled && meta.Task.ID != "" {
		sockPath, stopAsk, err := askkit.StartAskServer(ctx, outDir, func(reqCtx context.Context, ev core.Event) (int, error) {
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
			return out, recovery, fmt.Errorf("start ask server: %w", err)
		}
		defer stopAsk()
		env["FACTORY_ASK_SOCKET"] = sockPath
	}
	maps.Copy(env, obsEnv)
	trackSession := meta.Task.ID != "" && d.ex.Caps().RestoreWorkspace
	cmd, err := harness.BuildCommand(runtimekit.AgentRunSpec{
		RunID: runID, Node: nodeName, Model: meta.Model, TrackSession: trackSession, ResumeSessionID: sessionID, Reasoning: agentSpec.Reasoning,
		PromptText: prompt, PromptFile: promptFile, WorkDir: ws.WorkDir, SkillsDir: skillsDir, ConfigDir: configDir, OutDir: outDir,
		MCPs: mcps, Env: env,
		Settings: nodeSettings,
	})
	if err != nil {
		return out, recovery, err
	}

	if recovery != nil && cmd.SessionID != sessionID {
		return out, recovery, fmt.Errorf("harness %q did not accept the saved session", meta.Harness)
	}
	if trackSession && recovery == nil && (cmd.SessionID != "" || cmd.SessionFromLine != nil) {
		hash, err := d.recoveryHash(meta)
		if err != nil {
			return out, recovery, err
		}
		recovery = &runtimekit.RunRecovery{SessionID: cmd.SessionID, Branch: branch, DefinitionHash: hash}
		if err := d.checkpoint(ctx, runID, recovery); err != nil {
			return out, recovery, err
		}
	}
	if cmd.SessionFromLine != nil && recovery != nil {
		cmd.Stdout = &sessionCapture{parse: cmd.SessionFromLine, save: func(id string) error {
			recovery.SessionID = id
			return d.checkpoint(context.WithoutCancel(ctx), runID, recovery)
		}}
	}
	if err := ctx.Err(); err != nil {
		return out, recovery, fmt.Errorf("start agent: %w", err)
	}
	if err := d.checkpointBeforeLaunch(ctx, runID); err != nil {
		return out, recovery, err
	}
	preHead := d.preRunHead(ctx, ws)
	handle, err := d.ex.Start(ctx, ws, cmd)
	if err != nil {
		return out, recovery, fmt.Errorf("%w: start agent: %w", errInfraLaunch, err)
	}
	d.s.logf("run %s: start node=%s env=%s task=%s agent=%s", runID, nodeName, envName, meta.Task.ID, meta.Agent)
	if err := d.checkpointBeforeLaunch(ctx, runID); err != nil {
		return out, recovery, err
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
		return out, recovery, errors.Join(err, stopErr)
	}
	collectCtx, stopCollect := context.WithCancel(runCtx)
	defer stopCollect()
	go d.watchRunCancellation(collectCtx, runID, stopCollect)
	out, err = d.ex.Collect(collectCtx, ws)
	if err != nil {
		if ctx.Err() == nil && runCtx.Err() != nil {
			_ = d.ex.Stop(context.WithoutCancel(ctx), runID)
			return out, recovery, errors.New("agent run timed out")
		}
		return out, recovery, fmt.Errorf("collect agent output: %w", err)
	}
	if out.Outcome != nil && out.Outcome.Usage != nil {
		out.Usage = *out.Outcome.Usage
	} else if parsed, ok := d.parseRunUsage(harness, runID, out); ok {
		out.Usage = parsed
	}
	return out, recovery, d.checkRunResult(ctx, meta, ws, preHead, &out)
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

// agentEnv resolves the env declared on defaults and the role (a value, else the host variable)
// on top of the resolved git identity (defaults.git, then host git env/config, else factory),
// so commits work under the filtered environment of the executors.
func agentEnv(ctx context.Context, defDir string, defaults runtimekit.DefaultsConfig, role runtimekit.RoleSpec) (map[string]string, error) {
	env := runtimekit.GitIdentityEnv(ctx, defDir, defaults.Git)
	env["GIT_TERMINAL_PROMPT"] = "0"
	if fs := os.Getenv("FACTORY_STATE"); fs != "" {
		env["FACTORY_STATE"] = fs
	}
	for _, layer := range []map[string]runtimekit.EnvVarSpec{defaults.Env, role.Env} {
		for name, spec := range layer {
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
	}
	return env, nil
}
