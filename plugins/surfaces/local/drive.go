package local

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/embedded"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/runtime"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/workspace"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
)

// maxIterations caps one drive: a task that keeps producing new effects is a workflow bug.
const maxIterations = 20

const failedOutcome = "failed"

// driver holds everything one RunTask call or one daemon needs to move tasks along.
type driver struct {
	s        *Surface
	def      core.Definition
	cw       *core.CompiledWorkflow
	eng      *core.Engine
	sd       *state.StateDir
	j        core.Journal
	rsCloser io.Closer
	ex       core.Executor
	exName   string
	wm       *workspace.Manager
	embedded map[string][]byte

	engMu   sync.Mutex      // serializes engine access: trackers and VCS adapters are not assumed concurrent
	mu      sync.Mutex      // guards started
	started map[string]bool // run.start effect keys already executed by this driver
}

func (s *Surface) newDriver(def core.Definition, cw *core.CompiledWorkflow, sd *state.StateDir) (*driver, error) {
	eng, err := core.NewEngine(cw, s.reg)
	if err != nil {
		return nil, err
	}
	eng.CheckHalt = func(context.Context) (core.HaltState, error) { return sd.ReadHalt() }
	j, err := s.openJournal(sd)
	if err != nil {
		_ = eng.Close(context.Background())
		return nil, err
	}
	var rsCloser io.Closer
	if s.cfg.RunStats != "" {
		rs, rerr := s.reg.NewRunStats(s.cfg.RunStats, core.RunStatsConfig{Path: sd.JournalPath(), Extra: s.cfg.Extra})
		if rerr != nil {
			j.Close()
			_ = eng.Close(context.Background())
			return nil, rerr
		}
		eng.RunStats = rs
		if c, ok := rs.(io.Closer); ok {
			rsCloser = c
		}
	} else if rs, ok := j.(core.RunStatsProvider); ok {
		eng.RunStats = rs
	}
	ex, exName, err := s.newExecutor(def)
	if err != nil {
		if rsCloser != nil {
			rsCloser.Close()
		}
		j.Close()
		_ = eng.Close(context.Background())
		return nil, err
	}
	skills, err := embedded.SkillFiles()
	if err != nil {
		if rsCloser != nil {
			rsCloser.Close()
		}
		j.Close()
		_ = eng.Close(context.Background())
		return nil, err
	}
	return &driver{s: s, def: def, cw: cw, eng: eng, sd: sd, j: j, rsCloser: rsCloser, ex: ex, exName: exName,
		wm: common.ManagerFor(sd.Root(), s.cfg.WorktreeRoot), embedded: skills, started: map[string]bool{}}, nil
}

// close releases the journal, run stats provider, and flushes the observers.
func (d *driver) close() {
	if d.rsCloser != nil {
		_ = d.rsCloser.Close()
	}
	_ = d.j.Close()
	if err := d.eng.Close(context.Background()); err != nil {
		d.s.logf("close observers: %v", err)
	}
}

func (d *driver) identify(nodeName string) core.RunIdentity {
	return core.ResolveRunIdentity(d.def, d.s.cfg.Harness, nodeName)
}

// markStarted records a run.start key; it reports false when the key was already executed.
func (d *driver) markStarted(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.started[key] {
		return false
	}
	d.started[key] = true
	return true
}

func newRunID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "run-" + time.Now().UTC().Format("20060102T150405") + "-" + hex.EncodeToString(b[:])
}

// recoverStale runs at daemon start: every run still active in the journal lost its process
// with the previous daemon, so it is cleaned up, marked lost and announced as run.lost.
func (d *driver) recoverStale(ctx context.Context) {
	runs, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		d.s.logf("list stale runs: %v", err)
		return
	}
	for _, r := range runs {
		bg := context.WithoutCancel(ctx)
		_ = d.ex.Stop(bg, r.RunID)
		_ = d.ex.Teardown(bg, r.RunID)
		_ = d.wm.Teardown(bg, core.Workspace{RootDir: d.wm.RunRoot(d.def.Factory.Name, r.RunID)})
		if err := d.j.FinishRun(bg, r.RunID, core.RunStateLost, "lost", "daemon restarted while the run was active"); err != nil {
			d.s.logf("mark %s lost: %v", r.RunID, err)
			continue
		}
		ref := core.TaskRef{Tracker: r.Tracker, ID: r.TaskID}
		ev := core.Event{Key: core.EffectKey("run.lost", string(r.RunID)), Kind: core.EventRunLost, Environment: r.Environment, Task: ref,
			Data: map[string]any{"node": r.Node, "run_id": string(r.RunID)}}
		d.engMu.Lock()
		_, err := d.eng.Tick(bg, ev, nil, false)
		d.engMu.Unlock()
		if err != nil {
			d.s.logf("run.lost for %s: %v", ref, err)
		}
	}
}

// tick runs one engine tick with a private copy of the engine so concurrent drives each capture
// their own run.start requests. It returns the result and the run.start effects to execute.
func (d *driver) tick(ctx context.Context, ev core.Event) (*core.TickResult, []core.Effect, error) {
	var starts []core.Effect
	e := *d.eng
	e.Outbox = d.j
	e.RunStarter = func(_ context.Context, eff core.Effect, _ core.Facts) error {
		if d.markStarted(eff.Key) {
			starts = append(starts, eff)
		}
		return nil
	}
	d.engMu.Lock()
	defer d.engMu.Unlock()
	res, err := e.Tick(ctx, ev, nil, false)
	return res, starts, err
}

func (d *driver) readFacts(ctx context.Context, envName string, ref core.TaskRef) (core.Facts, error) {
	d.engMu.Lock()
	defer d.engMu.Unlock()
	return d.eng.ReadFacts(ctx, envName, ref, nil)
}

func effectSig(effs []core.Effect) string {
	keys := make([]string, len(effs))
	for i, e := range effs {
		keys[i] = e.Key
	}
	sort.Strings(keys)
	return strings.Join(keys, "\n")
}

// drive moves a task along: decide, apply, run the agent a run.start asks for, feed the result back as
// run.finished, and repeat until the task waits, is final, or nothing matches. With step it stops after
// the first productive iteration.
func (d *driver) drive(ctx context.Context, envName string, ref core.TaskRef, step bool, first *core.Event) (*core.TickResult, error) {
	var last *core.TickResult
	prev := ""
	for i := 0; i < maxIterations; i++ {
		if err := ctx.Err(); err != nil {
			return last, err
		}
		facts, err := d.readFacts(ctx, envName, ref)
		if err != nil {
			return last, err
		}
		if facts.Task.Closed || d.cw.Stages[facts.Task.Stage].Kind == "final" {
			return last, nil
		}
		ref = core.TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
		events := core.ProbeEvents(envName, ref, facts.Task.Stage, fmt.Sprint(i))
		if first != nil && i == 0 {
			ev := *first
			ev.Environment, ev.Task = envName, ref
			events = append([]core.Event{ev}, events...)
		}
		var res *core.TickResult
		var starts []core.Effect
		for _, ev := range events {
			if res, starts, err = d.tick(ctx, ev); err != nil {
				return last, err
			}
			if len(res.Effects) > 0 {
				break
			}
		}
		if len(res.Effects) == 0 {
			if last == nil {
				last = res
			}
			return last, nil
		}
		last = res
		sig := effectSig(res.Effects)
		if sig == prev {
			return last, nil // the same effects again: nothing is progressing
		}
		prev = sig
		for len(starts) > 0 { // run.finished rules may start further nodes
			eff := starts[0]
			fin, more, err := d.runNode(ctx, envName, ref, eff, facts)
			if err != nil {
				return last, err
			}
			last, starts = fin, append(starts[1:], more...)
		}
		if step {
			return last, nil
		}
	}
	return last, fmt.Errorf("task %s still produced effects after %d iterations", ref, maxIterations)
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// runNode executes the agent node a run.start effect names and feeds its outcome back as run.finished.
func (d *driver) runNode(ctx context.Context, envName string, ref core.TaskRef, eff core.Effect, facts core.Facts) (*core.TickResult, []core.Effect, error) {
	nodeName, _ := eff.Args["node"].(string)
	runID := core.RunID(newRunID())
	id := d.identify(nodeName)
	stage := facts.Task.Stage
	claimed, err := d.j.ClaimRun(ctx, core.RunRecord{
		RunID: runID, Factory: d.def.Factory.Name, Environment: envName, Tracker: ref.Tracker, TaskID: ref.ID,
		Stage: stage, Node: nodeName, Agent: id.Agent, Model: id.Model, Harness: id.Harness,
		Executor: d.exName, State: core.RunStatePending,
	})
	if err != nil {
		return nil, nil, err
	}
	if !claimed {
		return nil, nil, fmt.Errorf("task %s already has an active run", ref)
	}
	bg := context.WithoutCancel(ctx)
	defer func() { _ = d.ex.Teardown(bg, runID) }()

	startedAt := time.Now()
	startObs := core.RunStartObservation{RunID: runID, Factory: d.def.Factory.Name, Environment: envName, Task: ref,
		Stage: stage, Node: nodeName, Agent: id.Agent, Model: id.Model, Harness: id.Harness, Executor: d.exName, At: startedAt}
	runCtx, obsEnv, endRun := d.eng.Observer.StartRun(ctx, startObs)
	if runCtx == nil {
		runCtx = ctx
	}
	end := func(state core.RunState, outcome, note string, out *core.RunOutput, err error) {
		if endRun == nil {
			return
		}
		obs := core.RunEndObservation{RunID: runID, Factory: startObs.Factory, Environment: envName, Task: ref,
			Stage: stage, Node: nodeName, Agent: id.Agent, Model: id.Model, Harness: id.Harness, Executor: d.exName,
			State: state, Outcome: outcome, Note: note, Duration: time.Since(startedAt), At: time.Now()}
		if out != nil {
			obs.ExitCode, obs.Usage = out.ExitCode, out.Usage
		}
		if err != nil {
			obs.Err = err.Error()
		}
		endRun(obs)
	}

	out, runErr := d.execute(runCtx, envName, ref, nodeName, runID, id, facts, obsEnv)
	if out != nil && (out.Usage.InputTokens > 0 || out.Usage.OutputTokens > 0 || out.Usage.CacheTokens > 0 || out.Usage.CostUSD > 0) {
		if rec, ok := d.j.(core.UsageRecorder); ok {
			_ = rec.RecordRunUsage(bg, runID, out.Usage)
		}
	}
	if ctx.Err() != nil {
		_ = d.ex.Stop(bg, runID)
		end(core.RunStateCancelled, "", "factory shut down", out, ctx.Err())
		_ = d.j.FinishRun(bg, runID, core.RunStateCancelled, "", "factory shut down")
		return nil, nil, ctx.Err()
	}
	final := core.RunStateSucceeded
	var rep *core.OutcomeReport
	if runErr != nil {
		final = core.RunStateFailed
		rep = &core.OutcomeReport{Outcome: failedOutcome, Note: runErr.Error()}
	} else {
		rep = out.Outcome
	}
	rep.Node = nodeName
	note := rep.Note
	if note == "" {
		note = rep.Summary
	}
	end(final, rep.Outcome, note, out, runErr)
	if err := d.j.FinishRun(bg, runID, final, rep.Outcome, note); err != nil {
		return nil, nil, err
	}
	rf := d.runFacts(ctx, ref, runID, rep)
	ev := core.Event{
		Key: core.EffectKey(core.EventRunFinished, string(runID)), Kind: core.EventRunFinished, Environment: envName, Task: ref,
		Data: map[string]any{"node": nodeName, "outcome": rep.Outcome, "run_id": string(runID)},
	}
	var starts []core.Effect
	e := *d.eng
	e.Outbox = d.j
	e.RunStarter = func(_ context.Context, eff core.Effect, _ core.Facts) error {
		if d.markStarted(eff.Key) {
			starts = append(starts, eff)
		}
		return nil
	}
	d.engMu.Lock()
	defer d.engMu.Unlock()
	res, err := e.Tick(ctx, ev, rf, false)
	return res, starts, err
}

func (d *driver) runFacts(ctx context.Context, ref core.TaskRef, runID core.RunID, rep *core.OutcomeReport) *core.RunFacts {
	rf := rep.ToRunFacts()
	rf.ActiveRunID = string(runID)
	if runs, err := d.j.ListRuns(ctx, 1000); err == nil {
		for _, r := range runs {
			if r.Tracker == ref.Tracker && r.TaskID == ref.ID {
				rf.AgentRuns++
			}
		}
		rf.FixRounds = core.NodeFixRounds(runs, ref.Tracker, ref.ID, rep.Node)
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

// execute prepares the workspace, runs the agent, checks hygiene and publishes the branch.
// A non-nil error means the run failed (the caller turns it into the "failed" outcome). The output is
// returned once the agent was collected, also on a later failure, so the exit code and usage are known.
// obsEnv carries the observer's trace context (TRACEPARENT, OTEL_*) into the agent process.
func (d *driver) execute(ctx context.Context, envName string, ref core.TaskRef, nodeName string, runID core.RunID, id core.RunIdentity, facts core.Facts, obsEnv map[string]string) (*core.RunOutput, error) {
	fc := d.def.Factory
	node, ok := d.def.Workflow.Nodes[nodeName]
	if !ok {
		return nil, fmt.Errorf("unknown node %q", nodeName)
	}
	agentSpec, ok := fc.Agents[node.Agent]
	if !ok {
		return nil, fmt.Errorf("node %q: unknown agent %q", nodeName, node.Agent)
	}
	harnessName := id.Harness
	if harnessName == "human" {
		return nil, fmt.Errorf("node %q is run by a human", nodeName)
	}
	harness, ok := d.s.reg.Agent(harnessName)
	if !ok {
		return nil, fmt.Errorf("node %q: unknown harness %q", nodeName, harnessName)
	}
	roleName := agentSpec.Role
	role, ok := fc.Roles[roleName]
	if !ok {
		return nil, fmt.Errorf("agent %q: unknown role %q", node.Agent, roleName)
	}
	caps := d.ex.Caps()
	if node.MinIsolation != "" && core.IsolationRank(node.MinIsolation) > core.IsolationRank(caps.Isolation) {
		return nil, fmt.Errorf("node %q needs isolation %q, executor %q provides %q", nodeName, node.MinIsolation, d.exName, caps.Isolation)
	}

	envSpec := fc.Environments[envName]
	writeRepo, hasWrite := envSpec.WriteRepo()
	branch := ""
	if hasWrite {
		branch = d.eng.BranchFor(facts.Task)
	}
	outDir, skillsDir, configDir := d.sd.RunOutDir(string(runID)), d.sd.RunSkillsDir(string(runID)), d.sd.RunConfigDir(string(runID))
	for _, p := range []string{outDir, skillsDir, configDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return nil, err
		}
	}
	var toolDirs []string
	if caps.Isolation == "host" {
		bin, err := runtime.EnsureHostTools(ctx, d.def, envName, roleName, d.sd.ToolsDir())
		if err != nil {
			return nil, fmt.Errorf("install tools: %w", err)
		}
		toolDirs = []string{bin}
	}
	ws, err := d.ex.Prepare(ctx, core.WorkspaceSpec{
		FactoryName: fc.Name, RunID: runID, Environment: envSpec, Branch: branch, StateDir: d.sd.Root(),
		WorkDirRoot: d.s.cfg.WorktreeRoot, SkillsDir: skillsDir, ConfigDir: configDir, OutDir: outDir,
		ToolBinDirs: toolDirs, ToolHash: runtime.ToolsHash(d.def, envName, roleName),
	})
	if err != nil {
		return nil, fmt.Errorf("prepare workspace: %w", err)
	}
	if _, err := runtime.MaterializeSkills(d.def, roleName, d.sd.SkillsCacheDir(), skillsDir, d.embedded); err != nil {
		return nil, fmt.Errorf("materialize skills: %w", err)
	}
	repoNames := make([]string, 0, len(envSpec.Repos))
	for _, r := range envSpec.Repos {
		repoNames = append(repoNames, r.Name)
	}
	prompt, err := runtime.RenderRolePrompt(d.def, roleName, map[string]any{
		"task": map[string]any{"id": facts.Task.ID, "title": facts.Task.Title, "body": facts.Task.Body, "stage": facts.Task.Stage,
			"url": facts.Task.URL, "labels": facts.Task.Labels},
		"pr": facts.PR, "env": envName, "node": nodeName, "run_id": string(runID), "branch": branch,
		"repos": repoNames, "write_repo": ws.WriteRepo, "work_dir": ws.WorkDir, "out_dir": outDir,
	})
	if err != nil {
		return nil, fmt.Errorf("render prompt: %w", err)
	}
	promptFile := filepath.Join(configDir, "prompt.md")
	if err := os.WriteFile(promptFile, []byte(prompt), 0o644); err != nil {
		return nil, err
	}
	mcps, err := runtime.ResolveLocalMCPs(d.def, roleName, os.Getenv)
	if err != nil {
		return nil, fmt.Errorf("resolve mcps: %w", err)
	}
	env, err := agentEnv(fc, role)
	if err != nil {
		return nil, err
	}
	maps.Copy(env, obsEnv)
	cmd, err := harness.BuildCommand(core.AgentRunSpec{
		RunID: runID, Node: nodeName, Model: id.Model, Reasoning: agentSpec.Reasoning,
		PromptText: prompt, PromptFile: promptFile, WorkDir: ws.WorkDir, SkillsDir: skillsDir, ConfigDir: configDir, OutDir: outDir,
		MCPs: mcps, Env: env,
		Settings: core.MergeSettings(fc.Defaults.Settings, role.Settings, agentSpec.Settings, node.Settings),
	})
	if err != nil {
		return nil, err
	}

	runCtx := ctx
	if mins := d.def.Workflow.Settings.Limits.RunTimeoutMinutes; mins > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(mins)*time.Minute)
		defer cancel()
	}
	handle, err := d.ex.Start(runCtx, ws, cmd)
	if err != nil {
		return nil, fmt.Errorf("start agent: %w", err)
	}
	if err := d.j.UpdateRunState(ctx, runID, core.RunStateRunning, handle.ExternalID); err != nil {
		return nil, err
	}
	out, err := d.ex.Collect(runCtx, ws)
	if err != nil {
		if ctx.Err() == nil && runCtx.Err() != nil {
			_ = d.ex.Stop(context.WithoutCancel(ctx), runID)
			return nil, errors.New("agent run timed out")
		}
		return nil, fmt.Errorf("collect agent output: %w", err)
	}
	if parser, ok := harness.(core.UsageParser); ok {
		if parsed, ok := parser.ParseUsage(out); ok {
			out.Usage = parsed
		}
	}
	if out.State != core.RunStateSucceeded {
		return &out, fmt.Errorf("agent run %s (exit %d): %s", out.State, out.ExitCode, tail(out.Stderr+out.Stdout, 600))
	}
	if out.Outcome == nil {
		return &out, errors.New("agent finished without reporting an outcome (outcome.json is missing)")
	}
	if err := d.wm.VerifyHygiene(ctx, ws); err != nil {
		return &out, err
	}
	if publish := node.Output == "create-pr" || node.Output == "push-to-source"; publish && hasWrite {
		if err := d.publish(ctx, envName, writeRepo, ws, branch, node.Output == "create-pr", facts, out.Outcome); err != nil {
			return &out, err
		}
	}
	return &out, nil
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

// agentEnv resolves the env declared on defaults and the role (a value, else the host variable)
// on top of a git identity, so commits work under the filtered environment of the executors.
func agentEnv(fc core.FactoryConfig, role core.RoleSpec) (map[string]string, error) {
	env := map[string]string{
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_AUTHOR_NAME":     "factory", "GIT_AUTHOR_EMAIL": "factory@localhost",
		"GIT_COMMITTER_NAME": "factory", "GIT_COMMITTER_EMAIL": "factory@localhost",
	}
	if fs := os.Getenv("FACTORY_STATE"); fs != "" {
		env["FACTORY_STATE"] = fs
	}
	for _, layer := range []map[string]core.EnvVarSpec{fc.Defaults.Env, role.Env} {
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

// publish pushes the run branch when the agent committed something, and opens the PR for create-pr.
func (d *driver) publish(ctx context.Context, envName string, repo core.RepoSpec, ws core.Workspace, branch string, openPR bool, facts core.Facts, rep *core.OutcomeReport) error {
	ahead, err := gitOut(ctx, ws.WorkDir, "rev-list", "--count", "HEAD", "--not", "--remotes")
	if err != nil {
		return err
	}
	if ahead == "0" {
		return nil // nothing to publish
	}
	vcsName, vcs, ok := d.eng.ResolveVCS(envName)
	if !ok {
		return fmt.Errorf("no vcs %q configured to push %s", vcsName, branch)
	}
	if _, err := vcs.PushBranch(ctx, ws.WorkDir, branch); err != nil {
		return fmt.Errorf("push %s: %w", branch, err)
	}
	if !openPR {
		return nil
	}
	pr, err := vcs.ReadPR(ctx, repo, branch)
	if err != nil {
		return err
	}
	if pr != nil && !pr.Merged {
		return nil
	}
	body := rep.Summary
	if facts.Task.URL != "" {
		body += "\n\nTask: " + facts.Task.URL
	}
	args := map[string]any{"title": facts.Task.Title, "body": strings.TrimSpace(body)}
	if repo.Branch != "" {
		args["base"] = repo.Branch
	}
	return vcs.Apply(ctx, core.Effect{
		Key: core.EffectKey(core.EffectPROpen, repo.Name, branch), Kind: core.EffectPROpen,
		Target: core.Ref{Kind: "pr", Repo: repo.Name, Branch: branch}, Args: args,
	})
}
