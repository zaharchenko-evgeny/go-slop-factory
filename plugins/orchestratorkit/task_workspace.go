package orchestratorkit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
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

func (d *driver) runDirs(envName, taskID string, runID core.RunID) (taskKey, taskRoot, skillsDir, configDir string) {
	taskKey = taskWorkspaceKey(envName, taskID)
	if cex, ok := d.containerExecutor(); ok && cex.ReusesTask() && taskKey != "" {
		if _, hasWrite := d.def.Factory.Environments[envName].WriteRepo(); hasWrite {
			taskRoot = d.taskMetaRoot(taskKey)
			runBase := filepath.Join(taskRoot, "runs", string(runID))
			return taskKey, taskRoot, filepath.Join(runBase, "skills"), filepath.Join(runBase, "cfg")
		}
	}
	return taskKey, "", d.sd.RunSkillsDir(string(runID)), d.sd.RunConfigDir(string(runID))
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

// agentOutput is a collected run with the stage its evidence moves the task to, when it does.
type agentOutput struct {
	runtimekit.RunOutput
	evidenceStage string
}

// checkRunResult accepts a run that exited 0 when it is taskless, when its agent moved the task with
// `factory outcome`, when stage evidence holds (returned as the stage to move to), or when its node
// has an outcome that does not move the stage. A run that did none of these failed.
func (d *driver) checkRunResult(ctx context.Context, meta runtimekit.RunMeta, ws runtimekit.Workspace, preHead string, out *runtimekit.RunOutput) (string, error) {
	bg := context.WithoutCancel(ctx)
	var fresh *core.Facts
	if meta.Task.ID != "" {
		if f, err := d.eng.ReadFacts(bg, meta.Environment, meta.Task, nil); err == nil {
			fresh = &f
			if d.agentMovedStage(bg, meta, f) && out.State == core.RunStateSucceeded {
				d.s.logf("run %s: done node=%s (stage moved %s -> %s)", meta.RunID, meta.Node, meta.Stage, f.Task.Stage)
				return "", nil
			}
		}
	}
	if out.State != core.RunStateSucceeded {
		msg := tail(out.Stderr+out.Stdout, 600)
		if isTransientRunOutput(out.Stderr, out.Stdout) {
			return "", fmt.Errorf("%w: agent run %s (exit %d): %s", errInfraLaunch, out.State, out.ExitCode, msg)
		}
		d.s.logf("run %s: failed node=%s state=%s exit=%d: %s", meta.RunID, meta.Node, out.State, out.ExitCode, msg)
		return "", fmt.Errorf("agent run %s (exit %d): %s", out.State, out.ExitCode, msg)
	}
	if meta.Task.ID == "" {
		return "", nil
	}
	if fresh != nil {
		pre := d.readPreWriteHead(ws, preHead)
		post := d.workspaceHead(bg, ws)
		if fresh.Extras == nil {
			fresh.Extras = map[string]any{}
		}
		fresh.Extras["head_changed"] = pre != "" && post != "" && post != pre
		if effs, traces := core.ReconcileDecide(d.cw, *fresh, meta.Environment, time.Now().UTC()); len(effs) > 0 && len(traces) > 0 && strings.HasPrefix(traces[0].RuleID, "reconcile:evidence:") {
			if next := trackerkit.ArgValue(effs[0]); next != "" {
				d.s.logf("run %s: done node=%s (evidence satisfied -> %s)", meta.RunID, meta.Node, next)
				return next, nil
			}
		}
	}
	if !nodeAlwaysMovesStage(d.cw, meta.Node) {
		d.s.logf("run %s: done node=%s", meta.RunID, meta.Node)
		return "", nil
	}
	if isTransientRunOutput(out.Stderr, out.Stdout) {
		return "", fmt.Errorf("%w: agent interrupted by transient network/auth error: %s", errInfraLaunch, tail(out.Stderr+out.Stdout, 300))
	}
	d.s.logf("run %s: no transition node=%s", meta.RunID, meta.Node)
	return "", errors.New("agent finished without reporting an outcome or satisfying stage evidence")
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

// installHostTools puts a host run's tool bin dirs on its tool path: first the team setup's, then
// the run's own tools from the host tool cache. A script tool runs in the run's workspace, so a
// dirty definition checkout cannot fail the run.
func (d *driver) installHostTools(ctx context.Context, ws runtimekit.Workspace, envName, defDir string, tools []runtimekit.Tool) error {
	if d.ex.Caps().Isolation != "host" {
		return nil
	}
	d.toolsMu.Lock()
	defer d.toolsMu.Unlock()
	setupBins, err := runTeamSetup(ctx, ws, envName, defDir)
	if err != nil {
		return fmt.Errorf("%w: team setup: %w", errInfraLaunch, err)
	}
	bins, err := runtimekit.EnsureTools(ctx, d.sd.ToolsDir(), tools, ws.WorkDir)
	if err != nil {
		return fmt.Errorf("%w: install tools: %w", errInfraLaunch, err)
	}
	ws.Meta["tool_path"] = strings.Join(append(setupBins, bins...), string(os.PathListSeparator))
	return nil
}

// runTeamSetup runs the team checkout's setup.sh, when it ships one, and returns the bin dirs it
// prints. It runs in the team checkout with the run's engine dir ahead of the host PATH, so a
// definition that pins no engine sets up with this engine and never with a host `factory`.
func runTeamSetup(ctx context.Context, ws runtimekit.Workspace, envName, defDir string) ([]string, error) {
	defDir, err := filepath.Abs(defDir)
	if err != nil {
		return nil, fmt.Errorf("resolve team checkout %q: %w", defDir, err)
	}
	script := filepath.Join(defDir, runtimekit.TeamSetupScript)
	if _, err := os.Stat(script); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	cmd := exec.CommandContext(ctx, "sh", script)
	cmd.Dir = defDir
	// Skills are read in place, so the setup materializes none.
	cmd.Env = append(os.Environ(), "FACTORY_ENV="+envName, "FACTORY_SKILLS_DIR=",
		"PATH="+common.PrependPath(ws.Meta["engine_path"], os.Getenv("PATH")))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s: %w: %s", script, err, strings.TrimSpace(stderr.String()))
	}
	return strings.FieldsFunc(stdout.String(), func(r rune) bool { return r == '\n' }), nil
}
