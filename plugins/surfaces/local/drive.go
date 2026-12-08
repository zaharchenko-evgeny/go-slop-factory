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

var errTaskLeased = errors.New("task is leased locally")

// driver holds everything one RunTask call or one daemon needs to move tasks along.
type driver struct {
	s        *Surface
	def      core.Definition
	cw       *core.CompiledWorkflow
	eng      *core.Engine
	obs      core.Observer
	sd       *state.StateDir
	j        core.Journal
	rsCloser io.Closer
	ex       core.Executor
	exName   string
	wm       *workspace.Manager
	embedded map[string][]byte
	sem      chan struct{} // bounds concurrent agent executions across tasks and parallel nodes

	engMu   sync.Mutex      // serializes engine access: trackers and VCS adapters are not assumed concurrent
	toolsMu sync.Mutex      // serializes cold host tool installation
	mu      sync.Mutex      // guards started
	started map[string]bool // run.start effect keys already executed by this driver
}

func (s *Surface) newDriver(def core.Definition, cw *core.CompiledWorkflow, sd *state.StateDir) (*driver, error) {
	eng, err := core.NewEngine(cw, s.reg)
	if err != nil {
		return nil, err
	}
	eng.CheckHalt = func(context.Context) (core.HaltState, error) { return sd.ReadHalt() }
	obs, err := core.OpenObserver(def, s.reg)
	if err != nil {
		return nil, err
	}
	eng.Observer = obs
	j, err := s.openJournal(sd)
	if err != nil {
		_ = obs.Close(context.Background())
		return nil, err
	}
	var rsCloser io.Closer
	if s.cfg.RunStats != "" {
		rs, rerr := s.reg.NewRunStats(s.cfg.RunStats, core.RunStatsConfig{Path: sd.JournalPath(), Extra: s.cfg.Extra})
		if rerr != nil {
			j.Close()
			_ = obs.Close(context.Background())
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
		_ = obs.Close(context.Background())
		return nil, err
	}
	skills, err := embedded.SkillFiles()
	if err != nil {
		if rsCloser != nil {
			rsCloser.Close()
		}
		j.Close()
		_ = obs.Close(context.Background())
		return nil, err
	}
	return &driver{s: s, def: def, cw: cw, eng: eng, obs: obs, sd: sd, j: j, rsCloser: rsCloser, ex: ex, exName: exName,
		wm: common.ManagerFor(sd.Root(), s.cfg.WorktreeRoot), embedded: skills,
		sem: make(chan struct{}, max(1, s.cfg.MaxParallel)), started: map[string]bool{}}, nil
}

// close releases the journal, run stats provider, and flushes the observers.
func (d *driver) close() {
	if d.rsCloser != nil {
		_ = d.rsCloser.Close()
	}
	_ = d.j.Close()
	if d.obs != nil {
		if err := d.obs.Close(context.Background()); err != nil {
			d.s.logf("close observers: %v", err)
		}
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

func (d *driver) unmarkStarted(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.started, key)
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

// processEvent drains ev and its derived domain events through Engine.ProcessEvent under engMu.
// run.cancel effects cancel the matching runs of rs (the caller's in-flight runs, may be nil).
func (d *driver) processEvent(ctx context.Context, ev core.Event, runFacts *core.RunFacts, opts core.ProcessOpts, rs *runSet) (*core.ProcessResult, error) {
	e := *d.eng
	e.Outbox = d.j
	e.RunCanceller = func(ctx context.Context, eff core.Effect, facts core.Facts) error {
		return d.cancelRuns(ctx, rs, eff, facts)
	}
	d.engMu.Lock()
	defer d.engMu.Unlock()
	return e.ProcessEvent(ctx, ev, runFacts, opts)
}

// cancelRuns applies run.cancel: args run_id, else node (or the shorthand value), else every run of
// the task. Runs of rs are cancelled through their context (execRun records them cancelled); active
// journal runs outside rs are stopped on the executor and marked cancelled here.
func (d *driver) cancelRuns(ctx context.Context, rs *runSet, eff core.Effect, facts core.Facts) error {
	runID := str(eff.Args["run_id"])
	node := firstNonEmpty(str(eff.Args["node"]), str(eff.Args["value"]))
	if runID == "" && facts.Task.ID == "" {
		return nil // no run and no task to scope the cancel to
	}
	active, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		return err
	}
	bg := context.WithoutCancel(ctx)
	for _, r := range active {
		if runID != "" && string(r.RunID) != runID ||
			runID == "" && (r.Tracker != facts.Task.Tracker || r.TaskID != facts.Task.ID) ||
			node != "" && r.Node != node {
			continue
		}
		ours := rs != nil && rs.Cancel(r.Node)
		_ = d.ex.Stop(bg, r.RunID)
		if !ours {
			if err := d.j.FinishRun(bg, r.RunID, core.RunStateCancelled, "", "cancelled by run.cancel"); err != nil {
				return err
			}
		}
	}
	if runID == "" && rs != nil {
		rs.Cancel(node) // runs still queued on the semaphore have no journal record yet
	}
	return nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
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

// drive moves a task along using Engine.ProcessEvent and runSet: decide, apply, launch all matching
// run.start effects concurrently, feed each completion back as run.finished (draining derived domain
// events immediately), and repeat until quiescent. With step it stops after the first productive wave.
func (d *driver) drive(ctx context.Context, envName string, ref core.TaskRef, step bool, first *core.Event) (*core.TickResult, error) {
	rs := newRunSet(ctx, d.execRun)
	defer rs.Close()

	var (
		last          *core.TickResult
		pending       []runCompletion
		prevProbeSig  string
		probeCount    int
		noAgentProbes int
		waveLaunched  bool
	)

	handleProcess := func(pr *core.ProcessResult) {
		if pr == nil {
			return
		}
		if pr.Tick != nil && len(pr.Tick.Effects) > 0 {
			last = pr.Tick
		}
		if pr.StageChanged {
			pending = append(pending, rs.Supersede(pr.NewStage)...)
			prevProbeSig = ""
		}
		if len(pr.Starts) > 0 && !(step && waveLaunched) {
			for _, eff := range pr.Starts {
				if !d.markStarted(eff.Key) {
					continue
				}
				if !rs.Launch(envName, ref, eff, pr.Tick.Facts) {
					d.unmarkStarted(eff.Key)
					continue
				}
				waveLaunched = true
			}
		}
	}

	for {
		if err := ctx.Err(); err != nil {
			return last, err
		}

		// 1. Drain completed runs (from Next or preserved across Supersede).
		for len(pending) > 0 {
			done := pending[0]
			pending = pending[1:]
			if done.err != nil {
				if errors.Is(done.err, errTaskLeased) {
					return last, nil
				}
				return last, done.err
			}
			noAgentProbes = 0
			rf := d.runFacts(done.runID, done.rep)
			ev := core.Event{
				Key:         core.EffectKey(core.EventRunFinished, string(done.runID)),
				Kind:        core.EventRunFinished,
				Environment: envName,
				Task:        ref,
				Data:        map[string]any{"node": done.node, "outcome": done.rep.Outcome, "run_id": string(done.runID), "launch_stage": done.stage},
			}
			pr, err := d.processEvent(ctx, ev, rf, core.ProcessOpts{StopOnStageChange: step && waveLaunched}, rs)
			if err != nil {
				return last, err
			}
			if pr.Tick != nil && pr.Tick.Applied > 0 {
				prevProbeSig = ""
			}
			handleProcess(pr)
		}

		// 2. If agents are running, wait for the next completion.
		if rs.Active() > 0 {
			done, ok := rs.Next(ctx)
			if !ok {
				if err := ctx.Err(); err != nil {
					return last, err
				}
				continue
			}
			pending = append(pending, done)
			continue
		}

		// 3. Quiescent: stop on --step after wave 1, else probe for schedule/poll rules.
		if step && waveLaunched {
			return last, nil
		}
		noAgentProbes++
		if noAgentProbes > maxIterations {
			return last, fmt.Errorf("task %s still produced effects after %d iterations", ref, maxIterations)
		}
		facts, err := d.readFacts(ctx, envName, ref)
		if err != nil {
			return last, err
		}
		if facts.Task.Closed || d.cw.Stages[facts.Task.Stage].Kind == "final" {
			return last, nil
		}
		ref = core.TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
		events := core.ProbeEvents(envName, ref, facts.Task.Stage, fmt.Sprint(probeCount))
		if first != nil && probeCount == 0 {
			ev := *first
			ev.Environment, ev.Task = envName, ref
			events = append([]core.Event{ev}, events...)
		}
		probeCount++

		var pr *core.ProcessResult
		for _, ev := range events {
			if pr, err = d.processEvent(ctx, ev, nil, core.ProcessOpts{}, rs); err != nil {
				return last, err
			}
			if pr.Tick != nil && len(pr.Tick.Effects) > 0 {
				break
			}
		}
		if pr == nil || pr.Tick == nil || len(pr.Tick.Effects) == 0 {
			if last == nil && pr != nil {
				last = pr.Tick
			}
			return last, nil
		}
		sig := effectSig(pr.Tick.Effects)
		if sig == prevProbeSig {
			last = pr.Tick
			return last, nil // the same effects again: nothing is progressing
		}
		prevProbeSig = sig
		handleProcess(pr)
		if step && rs.Active() == 0 {
			return last, nil
		}
	}
}

// driveTaskless runs ev without a task (a schedule tick or webhook): decide, launch the run.start
// effects, and feed each completion back as a taskless run.finished until no run is left.
func (d *driver) driveTaskless(ctx context.Context, envName string, ev core.Event) error {
	rs := newRunSet(ctx, d.execRun)
	defer rs.Close()
	ev.Environment = envName
	pr, err := d.processEvent(ctx, ev, nil, core.ProcessOpts{}, rs)
	for {
		if err != nil {
			return err
		}
		if pr != nil && pr.Tick != nil {
			for _, eff := range pr.Starts {
				if d.markStarted(eff.Key) && !rs.Launch(envName, core.TaskRef{}, eff, pr.Tick.Facts) {
					d.unmarkStarted(eff.Key)
				}
			}
		}
		done, ok := rs.Next(ctx)
		if !ok {
			return ctx.Err()
		}
		if done.err != nil {
			return done.err
		}
		fin := core.Event{
			Key: core.EffectKey(core.EventRunFinished, string(done.runID)), Kind: core.EventRunFinished, Environment: envName,
			Data: map[string]any{"node": done.node, "outcome": done.rep.Outcome, "run_id": string(done.runID), "launch_stage": done.stage},
		}
		rf := done.rep.ToRunFacts()
		rf.ActiveRunID = string(done.runID)
		pr, err = d.processEvent(ctx, fin, rf, core.ProcessOpts{}, rs)
	}
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// execRun is the production runFunc adapter for runSet: acquires a semaphore slot, claims the run
// in the journal, executes the agent, finishes teardown before returning, and records the outcome.
func (d *driver) execRun(runCtx context.Context, envName string, ref core.TaskRef, eff core.Effect, facts core.Facts) (core.RunID, *core.OutcomeReport, error) {
	nodeName, _ := eff.Args["node"].(string)
	select {
	case d.sem <- struct{}{}:
		defer func() { <-d.sem }()
	case <-runCtx.Done():
		d.unmarkStarted(eff.Key)
		return "", nil, runCtx.Err()
	}
	// Re-check local human leases after acquiring a slot so a lease taken while queued is respected.
	if d.sd.IsTaskLeased(ref.Tracker, ref.ID) {
		d.unmarkStarted(eff.Key)
		return "", nil, errTaskLeased
	}

	runID := core.RunID(newRunID())
	id := d.identify(nodeName)
	meta := core.RunMeta{
		RunID: runID, Factory: d.def.Factory.Name, Environment: envName, Task: ref,
		Stage: facts.Task.Stage, Node: nodeName, Agent: id.Agent, Model: id.Model, Harness: id.Harness,
		Executor: d.exName, StartedAt: time.Now(),
	}
	sess, err := core.BeginRun(runCtx, d.j, d.eng.Observer, meta)
	if err != nil {
		d.unmarkStarted(eff.Key)
		if errors.Is(err, core.ErrRunAlreadyActive) {
			return "", nil, fmt.Errorf("task %s node %s already has an active run", ref, nodeName)
		}
		return "", nil, err
	}

	bg := context.WithoutCancel(runCtx)
	defer func() { _ = d.ex.Teardown(bg, runID) }()

	out, runErr := d.execute(sess.Ctx, envName, ref, nodeName, runID, id, facts, sess.Env)
	exitCode := 0
	var usage core.RunUsage
	if out != nil {
		exitCode = out.ExitCode
		usage = out.Usage
	}
	if runCtx.Err() != nil {
		_ = d.ex.Stop(bg, runID)
		_ = sess.Finish(bg, core.RunResult{
			State: core.RunStateCancelled, ExitCode: exitCode, Usage: usage, Note: "run cancelled", Err: runCtx.Err(), At: time.Now(),
		})
		d.unmarkStarted(eff.Key)
		return runID, nil, runCtx.Err()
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
	if err := sess.Finish(bg, core.RunResult{
		State: final, Outcome: rep.Outcome, ExitCode: exitCode, Usage: usage, Note: note, Err: runErr, At: time.Now(),
	}); err != nil {
		return runID, nil, err
	}
	return runID, rep, nil
}

func (d *driver) runFacts(runID core.RunID, rep *core.OutcomeReport) *core.RunFacts {
	rf := rep.ToRunFacts()
	rf.ActiveRunID = string(runID)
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
		branch = d.eng.RunBranch(envName, nodeName, facts.Task)
		if node.Output == "push-to-new-branch" && node.ResultsBranchPrefix != "" {
			branch = resultsBranch(node.ResultsBranchPrefix, facts.Task, runID)
		}
	}
	nodeSettings := core.NodeSettings(d.def, envName, nodeName)
	outDir, skillsDir, configDir := d.sd.RunOutDir(string(runID)), d.sd.RunSkillsDir(string(runID)), d.sd.RunConfigDir(string(runID))
	for _, p := range []string{outDir, skillsDir, configDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return nil, err
		}
	}
	var toolDirs []string
	if caps.Isolation == "host" {
		d.toolsMu.Lock()
		bin, err := runtime.EnsureHostTools(ctx, d.def, envName, roleName, d.sd.ToolsDir())
		d.toolsMu.Unlock()
		if err != nil {
			return nil, fmt.Errorf("install tools: %w", err)
		}
		toolDirs = []string{bin}
	}
	ws, err := d.ex.Prepare(ctx, core.WorkspaceSpec{
		FactoryName: fc.Name, RunID: runID, Environment: envSpec, Branch: branch, Detach: node.Output == "read-only",
		StateDir: d.sd.Root(), WorkDirRoot: d.s.cfg.WorktreeRoot, SkillsDir: skillsDir, ConfigDir: configDir, OutDir: outDir,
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
		"settings": nodeSettings,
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
		Settings: nodeSettings,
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
	if publish := node.Output == "create-pr" || node.Output == "push-to-source" || node.Output == "push-to-new-branch"; publish && hasWrite {
		if err := d.publish(ctx, envName, writeRepo, ws, branch, node.Output == "create-pr", facts, out.Outcome); err != nil {
			return &out, err
		}
	}
	return &out, nil
}

// resultsBranch names the fresh branch a push-to-new-branch node pushes to: <prefix>/<task slug>,
// or <prefix>/<run id> for a taskless run.
func resultsBranch(prefix string, task core.TaskFacts, runID core.RunID) string {
	prefix = strings.TrimRight(prefix, "/")
	if task.ID == "" {
		return prefix + "/" + string(runID)
	}
	return prefix + "/" + core.Slugify(task.ID+"-"+task.Title, 48)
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
	d.engMu.Lock()
	defer d.engMu.Unlock()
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
