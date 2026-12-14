package orchestratorkit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// errInfraLaunch wraps pre-launch infrastructure errors (Prepare/Start before the agent runs) so
// the run closes as RunStateLost and releases its start_key for automatic retry once fixed.
var errInfraLaunch = errors.New("infrastructure launch failed")

func (d *driver) containerExecutor() (runtimekit.ContainerExecutor, bool) {
	cex, ok := d.ex.(runtimekit.ContainerExecutor)
	if !ok || !cex.ContainerCheckout() {
		return nil, false
	}
	return cex, true
}

func taskWorkspaceKey(envName, taskID string) string {
	if taskID == "" {
		return ""
	}
	if envName == "" {
		return taskID
	}
	return envName + "-" + taskID
}

func (d *driver) taskMetaRoot(taskKey string) string {
	return filepath.Join(d.sd.Root(), "tasks", vcs.Slugify(taskKey, 64))
}

func (d *driver) runDirs(envName, taskID string, runID core.RunID) (taskKey, taskRoot, outDir, skillsDir, configDir string) {
	taskKey = taskWorkspaceKey(envName, taskID)
	if cex, ok := d.containerExecutor(); ok && cex.ReusesTask() && taskKey != "" {
		if _, hasWrite := d.def.Factory.Environments[envName].WriteRepo(); hasWrite {
			taskRoot = d.taskMetaRoot(taskKey)
			runBase := filepath.Join(taskRoot, "runs", string(runID))
			return taskKey, taskRoot, filepath.Join(runBase, "out"), filepath.Join(runBase, "skills"), filepath.Join(runBase, "cfg")
		}
	}
	return taskKey, "", d.sd.RunOutDir(string(runID)), d.sd.RunSkillsDir(string(runID)), d.sd.RunConfigDir(string(runID))
}

func (d *driver) shouldPublish(ctx context.Context, node core.NodeSpec, hasWrite bool, ws runtimekit.Workspace, facts core.Facts) (bool, error) {
	if !hasWrite || !vcs.NodeOutput(node).Pushes() {
		return false, nil
	}
	if vcs.NodeOutput(node) == vcs.OutputCreatePR && vcs.PRFromFacts(facts) == nil {
		return true, nil
	}
	if cex, ok := d.containerExecutor(); ok {
		return cex.HasUnpushedCommits(ctx, ws)
	}
	wrs := ws.WritableRepos()
	if len(wrs) == 0 {
		ahead, err := gitOut(ctx, ws.WorkDir, "rev-list", "--count", "HEAD", "--not", "--remotes")
		if err != nil {
			return false, err
		}
		return ahead != "0", nil
	}
	for _, name := range wrs {
		dir := ws.RepoDirs[name]
		if dir == "" {
			dir = ws.WorkDir
		}
		ahead, err := gitOut(ctx, dir, "rev-list", "--count", "HEAD", "--not", "--remotes")
		if err != nil {
			return false, err
		}
		if ahead != "0" {
			return true, nil
		}
	}
	return false, nil
}

func (d *driver) verifyWorkspaceHygiene(ctx context.Context, ws runtimekit.Workspace) error {
	if cex, ok := d.containerExecutor(); ok {
		return cex.VerifyHygiene(ctx, ws)
	}
	return d.wm.VerifyHygiene(ctx, ws)
}

func (d *driver) teardownHostWorktree(ctx context.Context, id core.RunID) error {
	if _, ok := d.containerExecutor(); ok {
		return nil
	}
	return d.wm.Teardown(ctx, runtimekit.Workspace{RootDir: d.wm.RunRoot(d.def.Factory.Name, id)})
}

func (d *driver) stopTaskWorkspaceIfIdle(ctx context.Context, envName, taskID string, launched, released *bool) {
	if *launched && !*released {
		d.stopTaskWorkspace(ctx, envName, taskID)
	}
}

func (d *driver) stopTaskWorkspace(ctx context.Context, envName, taskID string) {
	cex, ok := d.containerExecutor()
	if !ok || !cex.ReusesTask() || taskID == "" {
		return
	}
	taskKey := taskWorkspaceKey(envName, taskID)
	if taskKey == "" {
		return
	}
	if err := cex.StopTask(ctx, taskKey); err != nil {
		d.s.logf("stop task container %s: %v", taskKey, err)
	}
}

func (d *driver) releaseTaskWorkspace(ctx context.Context, envName, taskID string) {
	cex, ok := d.containerExecutor()
	if !ok || !cex.ReusesTask() || taskID == "" {
		return
	}
	seen := map[string]bool{}
	envs := append([]string{envName}, d.envNames()...)
	for _, env := range envs {
		taskKey := taskWorkspaceKey(env, taskID)
		if taskKey == "" || seen[taskKey] {
			continue
		}
		seen[taskKey] = true
		if err := cex.ReleaseTask(ctx, taskKey); err != nil {
			d.s.logf("release task container %s: %v", taskKey, err)
		} else {
			d.s.logf("released task container %s", taskKey)
		}
		_ = os.RemoveAll(d.taskMetaRoot(taskKey))
	}
}

func (d *driver) workspaceHead(ctx context.Context, ws runtimekit.Workspace) string {
	if cex, ok := d.containerExecutor(); ok {
		sha, err := cex.HeadSHA(ctx, ws)
		if err != nil {
			return ""
		}
		return sha
	}
	wrs := ws.WritableRepos()
	if len(wrs) <= 1 {
		dir := ws.WorkDir
		if len(wrs) == 1 && ws.RepoDirs[wrs[0]] != "" {
			dir = ws.RepoDirs[wrs[0]]
		}
		if dir == "" {
			return ""
		}
		sha, err := gitOut(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD")
		if err != nil {
			return ""
		}
		return strings.TrimSpace(sha)
	}
	names := slices.Clone(wrs)
	sort.Strings(names)
	lines := make([]string, 0, len(names))
	for _, n := range names {
		dir := ws.RepoDirs[n]
		if dir == "" {
			continue
		}
		sha, err := gitOut(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD")
		if err != nil {
			sha = ""
		}
		lines = append(lines, n+"="+strings.TrimSpace(sha))
	}
	return strings.Join(lines, "\n")
}

func (d *driver) preRunHead(ctx context.Context, ws runtimekit.Workspace) string {
	if _, ok := d.containerExecutor(); ok {
		return "" // container checkout writes .pre_write_head_<repo> inside ws.ConfigDir during Start
	}
	return d.workspaceHead(ctx, ws)
}

func (d *driver) readPreWriteHead(ws runtimekit.Workspace, hostPreHead string) string {
	if hostPreHead != "" {
		return hostPreHead
	}
	if ws.ConfigDir == "" {
		return ""
	}
	wrs := ws.WritableRepos()
	if len(wrs) <= 1 {
		if len(wrs) == 1 {
			if b, err := os.ReadFile(filepath.Join(ws.ConfigDir, ".pre_write_head_"+wrs[0])); err == nil {
				return strings.TrimSpace(string(b))
			}
		}
		return ""
	}
	names := slices.Clone(wrs)
	sort.Strings(names)
	lines := make([]string, 0, len(names))
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(ws.ConfigDir, ".pre_write_head_"+n))
		if err != nil {
			return ""
		}
		lines = append(lines, n+"="+strings.TrimSpace(string(b)))
	}
	return strings.Join(lines, "\n")
}

func (d *driver) checkRunResult(ctx context.Context, meta runtimekit.RunMeta, ws runtimekit.Workspace, preHead string, out *runtimekit.RunOutput) error {
	if out.State != core.RunStateSucceeded {
		msg := tail(out.Stderr+out.Stdout, 600)
		if isTransientRunOutput(out.Stderr, out.Stdout) {
			return fmt.Errorf("%w: agent run %s (exit %d): %s", errInfraLaunch, out.State, out.ExitCode, msg)
		}
		d.s.logf("run %s: failed node=%s state=%s exit=%d: %s", meta.RunID, meta.Node, out.State, out.ExitCode, msg)
		return fmt.Errorf("agent run %s (exit %d): %s", out.State, out.ExitCode, msg)
	}
	if out.Outcome != nil {
		d.s.logf("run %s: done node=%s outcome=%s", meta.RunID, meta.Node, out.Outcome.Outcome)
		return nil
	}
	// No outcome.json: accept clean exit if the agent moved the stage itself or stage evidence holds.
	if meta.Task.ID != "" {
		if fresh, err := d.eng.ReadFacts(context.WithoutCancel(ctx), meta.Environment, meta.Task, nil); err == nil {
			if fresh.Task.Stage != "" && fresh.Task.Stage != meta.Stage {
				out.Outcome = &core.OutcomeReport{Node: meta.Node}
				d.s.logf("run %s: done node=%s (stage moved %s -> %s)", meta.RunID, meta.Node, meta.Stage, fresh.Task.Stage)
				return nil
			}
			pre := d.readPreWriteHead(ws, preHead)
			post := d.workspaceHead(context.WithoutCancel(ctx), ws)
			if fresh.Extras == nil {
				fresh.Extras = map[string]any{}
			}
			fresh.Extras["head_changed"] = pre != "" && post != "" && post != pre
			if effs, traces := core.ReconcileDecide(d.cw, fresh, meta.Environment, time.Now().UTC()); len(effs) > 0 && len(traces) > 0 && strings.HasPrefix(traces[0].RuleID, "reconcile:evidence:") {
				if next := trackerkit.ArgValue(effs[0]); next != "" {
					out.Outcome = &core.OutcomeReport{Node: meta.Node, Data: map[string]any{"evidence_next_stage": next}}
					d.s.logf("run %s: done node=%s (evidence satisfied -> %s)", meta.RunID, meta.Node, next)
					return nil
				}
			}
		}
	}
	if isTransientRunOutput(out.Stderr, out.Stdout) {
		return fmt.Errorf("%w: agent interrupted by transient network/auth error: %s", errInfraLaunch, tail(out.Stderr+out.Stdout, 300))
	}
	d.s.logf("run %s: missing outcome node=%s", meta.RunID, meta.Node)
	return errors.New("agent finished without reporting an outcome or satisfying stage evidence (outcome.json is missing)")
}

func (d *driver) buildRunOutcome(runCtx context.Context, meta runtimekit.RunMeta, out *runtimekit.RunOutput, runErr error) (runtimekit.RunResult, *core.Delivery, core.OutcomeReport) {
	bg := context.WithoutCancel(runCtx)
	runID, envName, ref := meta.RunID, meta.Environment, meta.Task
	result := runtimekit.RunResult{State: core.RunStateSucceeded, Err: runErr, At: time.Now().UTC()}
	if out != nil {
		result.ExitCode, result.Usage = out.ExitCode, out.Usage
	}
	if runCtx.Err() != nil && (runErr != nil || errors.Is(context.Cause(runCtx), errRunCancelled)) {
		result.State, result.Note, result.Err = core.RunStateCancelled, "run cancelled", runCtx.Err()
		return result, nil, core.OutcomeReport{}
	}
	if errors.Is(runErr, errInfraLaunch) {
		result.State, result.Outcome, result.Note = core.RunStateLost, "lost", runErr.Error()
		d.s.logf("run %s: infrastructure failure (will retry): %v", runID, runErr)
		return result, nil, core.OutcomeReport{}
	}
	rep := &core.OutcomeReport{}
	if runErr != nil {
		result.State = core.RunStateFailed
		rep.Outcome, rep.Note = failedOutcome, runErr.Error()
	} else {
		rep = out.Outcome
	}
	rep.Node = meta.Node
	result.Outcome, result.Note = rep.Outcome, runNote(rep.Note, rep.Data)
	if runErr == nil && rep.Outcome == "" {
		if nextStage := rep.DataString("evidence_next_stage"); nextStage != "" {
			delivery := &core.Delivery{
				Event: core.Event{
					Key:         core.EffectKey("evidence.stage", string(runID), nextStage),
					Kind:        trackerkit.EventStageSetRequested,
					Environment: envName,
					Task:        ref,
					At:          result.At,
					Data:        map[string]any{"value": nextStage},
				},
			}
			return result, delivery, *rep
		}
		return result, nil, *rep
	}
	delivery := &core.Delivery{
		Event: core.Event{
			Key: runFinishedKey(runID), Kind: core.EventRunFinished, Environment: envName, Task: ref, At: result.At,
			Data: map[string]any{"node": meta.Node, "outcome": rep.Outcome, "run_id": string(runID),
				"launch_stage": meta.Stage, "run_state": string(result.State)},
		},
		Run: d.runFacts(bg, ref, runID, rep),
	}
	return result, delivery, *rep
}

func effectKindsSummary(tr *core.TickResult) string {
	if tr == nil || len(tr.Effects) == 0 {
		return "none"
	}
	kinds := make([]string, 0, len(tr.Effects))
	for _, ef := range tr.Effects {
		kinds = append(kinds, ef.Kind)
	}
	return strings.Join(kinds, ",")
}

func (l *loop) collectKeepTaskKeys(ctx context.Context) ([]string, error) {
	d := l.d
	envs := d.envNames()
	seen := map[string]bool{}
	add := func(k string) {
		if k != "" {
			seen[k] = true
		}
	}
	leases, err := d.sd.ListLeases()
	if err != nil {
		return nil, fmt.Errorf("list leases: %w", err)
	}
	for _, ls := range leases {
		if ls.Environment != "" {
			add(taskWorkspaceKey(ls.Environment, ls.TaskID))
		} else {
			for _, env := range envs {
				add(taskWorkspaceKey(env, ls.TaskID))
			}
		}
	}
	activeRuns, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active runs: %w", err)
	}
	for _, r := range activeRuns {
		add(taskWorkspaceKey(r.Environment, r.TaskID))
	}
	completions, err := d.j.ListPendingCompletions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list pending completions: %w", err)
	}
	for _, r := range completions {
		add(taskWorkspaceKey(r.Environment, r.TaskID))
	}
	lockedIDs, err := d.sd.ListLockedTaskIDs()
	if err != nil {
		return nil, fmt.Errorf("list locked tasks: %w", err)
	}
	for _, id := range lockedIDs {
		for _, env := range envs {
			add(taskWorkspaceKey(env, id))
		}
	}
	l.mu.Lock()
	for k := range l.inflight {
		if env, refStr, ok := strings.Cut(k, "|"); ok {
			_, id, hasColon := strings.Cut(refStr, ":")
			if !hasColon {
				id = refStr
			}
			add(taskWorkspaceKey(env, id))
		}
	}
	l.mu.Unlock()
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	return out, nil
}

func (l *loop) pruneIdle(ctx context.Context, now time.Time) {
	cex, ok := l.d.containerExecutor()
	if !ok {
		return
	}
	l.mu.Lock()
	if l.pruning || (!l.lastPrune.IsZero() && now.Sub(l.lastPrune) < idlePruneInterval) {
		l.mu.Unlock()
		return
	}
	l.pruning = true
	l.lastPrune = now
	l.mu.Unlock()
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		defer func() {
			l.mu.Lock()
			l.pruning = false
			l.mu.Unlock()
		}()
		keep, err := l.collectKeepTaskKeys(ctx)
		if err != nil {
			if ctx.Err() == nil {
				l.d.s.logf("prune idle containers: %v", err)
			}
			return
		}
		pruned, err := cex.PruneIdle(ctx, keep)
		if err != nil && ctx.Err() == nil {
			l.d.s.logf("prune idle containers: %v", err)
		}
		if pruned > 0 {
			l.d.s.logf("pruned %d idle task container(s)", pruned)
		}
	}()
}

// installHostTools installs the run's tools into the host tool cache. A script tool runs in the
// run's workspace, so a dirty definition checkout cannot fail the run.
func (d *driver) installHostTools(ctx context.Context, ws runtimekit.Workspace, tools []runtimekit.Tool) ([]string, error) {
	d.toolsMu.Lock()
	defer d.toolsMu.Unlock()
	bins, err := runtimekit.EnsureTools(ctx, d.sd.ToolsDir(), tools, ws.WorkDir)
	if err != nil {
		return nil, fmt.Errorf("%w: install tools: %w", errInfraLaunch, err)
	}
	return bins, nil
}
