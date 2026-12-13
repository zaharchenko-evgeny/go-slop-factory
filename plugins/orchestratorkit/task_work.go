package orchestratorkit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

type taskWorkContext struct {
	d        *driver
	sd       *statekit.StateDir
	lock     *statekit.Lock
	envName  string
	envSpec  core.EnvironmentSpec
	hasWrite bool
	ref      core.TaskRef
	facts    core.Facts
	latest   *runtimekit.RunRecord
	branch   string
}

func (tw *taskWorkContext) close(ctx context.Context) {
	if tw.lock != nil {
		tw.lock.Release()
		tw.lock = nil
	}
	if tw.d != nil {
		tw.d.close(ctx)
		tw.d = nil
	}
}

func (s *Runtime) openTaskWork(ctx context.Context, def core.Definition, ref core.TaskRef, envOverride, branchOverride string) (_ *taskWorkContext, err error) {
	cw, err := s.Validate(def)
	if err != nil {
		return nil, err
	}
	sd, err := s.StateDir(def)
	if err != nil {
		return nil, err
	}
	if err := sd.Init(ownerID(def)); err != nil {
		return nil, err
	}
	d, err := s.newDriver(ctx, def, cw, sd)
	if err != nil {
		return nil, err
	}
	tw := &taskWorkContext{d: d, sd: sd}
	defer func() {
		if err != nil {
			tw.close(ctx)
		}
	}()
	envName, ref, err := resolveEnv(ctx, d.eng, ref, core.RunOpts{Environment: envOverride})
	if err != nil {
		return nil, err
	}
	lock, err := sd.AcquireTaskLock(ref.Tracker, ref.ID)
	if err != nil {
		return nil, err
	}
	tw.lock = lock
	if err := refuseActiveTaskRun(ctx, d, ref); err != nil {
		return nil, err
	}
	facts, err := d.eng.ReadFacts(ctx, envName, ref, nil)
	if err != nil {
		return nil, err
	}
	latest := latestTaskRun(ctx, d.j, ref)
	envSpec := d.def.Factory.Environments[envName]
	_, hasWrite := envSpec.WriteRepo()
	branch := branchOverride
	if branch == "" && latest != nil && latest.Recovery != nil && latest.Recovery.Branch != "" {
		branch = latest.Recovery.Branch
	}
	if branch == "" && hasWrite {
		branch = vcs.CanonicalBranch(d.def, envName, facts.Task)
	}
	tw.envName, tw.envSpec, tw.hasWrite = envName, envSpec, hasWrite
	tw.ref, tw.facts, tw.latest, tw.branch = ref, facts, latest, branch
	return tw, nil
}

func refuseActiveTaskRun(ctx context.Context, d *driver, ref core.TaskRef) error {
	active, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		return fmt.Errorf("list active runs: %w", err)
	}
	for _, r := range active {
		if r.Tracker == ref.Tracker && r.TaskID == ref.ID {
			return fmt.Errorf("task %s already has an active run (%s)", ref, r.RunID)
		}
	}
	return nil
}

func latestTaskRun(ctx context.Context, rs runtimekit.RunStore, ref core.TaskRef) *runtimekit.RunRecord {
	runs, err := rs.ListRuns(ctx, 200)
	if err != nil {
		return nil
	}
	for i := range runs {
		if runs[i].Tracker == ref.Tracker && runs[i].TaskID == ref.ID {
			rec := runs[i]
			return &rec
		}
	}
	return nil
}

func (tw *taskWorkContext) prepareWorkspace(ctx context.Context, runID core.RunID, roleName string, agent runtimekit.Agent) (runtimekit.Workspace, error) {
	d := tw.d
	taskKey, taskRoot, outDir, skillsDir, configDir := d.runDirs(tw.envName, tw.ref.ID, runID)
	for _, p := range []string{outDir, skillsDir, configDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return runtimekit.Workspace{}, err
		}
	}
	cex, isContainer := d.containerExecutor()
	restore := isContainer && cex.ReusesTask() && tw.hasWrite
	defDir, engineBin, err := d.runPaths(ctx)
	if err != nil {
		return runtimekit.Workspace{}, fmt.Errorf("%w: %w", errInfraLaunch, err)
	}
	ws, err := d.ex.Prepare(ctx, runtimekit.WorkspaceSpec{
		FactoryName: d.def.Factory.Name, RunID: runID, EnvironmentName: tw.envName,
		Environment: tw.envSpec, Branch: tw.branch, Restore: restore,
		StateDir: d.sd.Root(), WorkDirRoot: d.s.cfg.WorktreeRoot,
		TaskKey: taskKey, TaskRoot: taskRoot, SkillsDir: skillsDir, ConfigDir: configDir, OutDir: outDir,
		DefinitionDir: defDir, EngineBinary: engineBin,
	})
	if err != nil {
		return runtimekit.Workspace{}, err
	}
	if d.ex.Caps().Isolation == "host" {
		bins, err := d.installHostTools(ctx, ws, runtimekit.ResolveTools(d.def, tw.envName, roleName, agent))
		if err != nil {
			return runtimekit.Workspace{}, err
		}
		ws.Meta["tool_path"] = strings.Join(bins, string(os.PathListSeparator))
	}
	return ws, nil
}

func (tw *taskWorkContext) pushIfRequested(ctx context.Context, ws runtimekit.Workspace, push bool) (bool, string, error) {
	if !push {
		return false, "", nil
	}
	if !tw.hasWrite {
		return false, "", errors.New("--push requested on read-only environment")
	}
	if err := tw.d.verifyWorkspaceHygiene(ctx, ws); err != nil {
		return false, "", err
	}
	if cex, ok := tw.d.containerExecutor(); ok {
		sha, err := cex.PushBranch(ctx, ws, tw.branch)
		return err == nil, sha, err
	}
	sha, err := tw.d.wm.PushLocal(ctx, ws, tw.branch)
	return err == nil, sha, err
}

// ExecTask runs an arbitrary command inside the task's executor workspace (reusing the task's
// container/sandbox when checkout: container and reuse: true are configured).
func (s *Runtime) ExecTask(ctx context.Context, def core.Definition, ref core.TaskRef, opts runtimekit.ExecOpts) (runtimekit.ExecResult, error) {
	if len(opts.Command) == 0 || strings.TrimSpace(opts.Command[0]) == "" {
		return runtimekit.ExecResult{}, errors.New("exec requires a command")
	}
	tw, err := s.openTaskWork(ctx, def, ref, opts.Environment, opts.Branch)
	if err != nil {
		return runtimekit.ExecResult{}, err
	}
	defer tw.close(ctx)

	runID := core.RunID("exec-" + strings.TrimPrefix(newRunID(), "run-"))
	ws, err := tw.prepareWorkspace(ctx, runID, "", nil)
	if err != nil {
		return runtimekit.ExecResult{}, fmt.Errorf("prepare workspace: %w", err)
	}
	defer tw.d.stopTaskWorkspace(context.WithoutCancel(ctx), tw.envName, tw.ref.ID)
	defer tw.d.cleanupRun(context.WithoutCancel(ctx), runID)

	env, err := agentEnv(ctx, tw.d.def.Dir, runtimekit.Config(tw.d.def).Defaults, runtimekit.RoleSpec{})
	if err != nil {
		return runtimekit.ExecResult{}, err
	}
	if tw.d.def.Dir != "" {
		env["FACTORY_DIR"] = tw.d.def.Dir
	}
	maps.Copy(env, map[string]string{
		"FACTORY_ENV": tw.envName, "FACTORY_TASK": tw.ref.ID, "FACTORY_TRACKER": tw.ref.Tracker,
	})
	handle, err := tw.d.ex.Start(ctx, ws, runtimekit.AgentCmd{
		Binary: opts.Command[0], Args: opts.Command[1:], WorkDir: ws.WorkDir, Env: env,
	})
	if err != nil {
		return runtimekit.ExecResult{}, fmt.Errorf("start command: %w", err)
	}
	out, err := tw.d.ex.Collect(ctx, ws)
	if err != nil {
		_ = tw.d.ex.Stop(context.WithoutCancel(ctx), runID)
		return runtimekit.ExecResult{}, fmt.Errorf("collect command output: %w", err)
	}
	res := runtimekit.ExecResult{
		RunID: runID, Tracker: tw.ref.Tracker, TaskID: tw.ref.ID, Environment: tw.envName,
		Executor: tw.d.exName, Branch: tw.branch, WorkDir: ws.WorkDir, Container: handle.ExternalID,
		ExitCode: out.ExitCode, Stdout: out.Stdout, Stderr: out.Stderr,
		LogPath: common.LogPath(tw.d.sd.Root(), runID),
	}
	if out.State == core.RunStateSucceeded && out.ExitCode == 0 {
		pushed, sha, perr := tw.pushIfRequested(ctx, ws, opts.Push)
		if perr != nil {
			return res, perr
		}
		res.Pushed, res.HeadSHA = pushed, sha
	}
	return res, nil
}
