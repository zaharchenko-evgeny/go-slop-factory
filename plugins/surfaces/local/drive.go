package local

import (
	"bytes"
	"cmp"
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
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// maxIterations caps one drive: a task that keeps producing new effects is a workflow bug.
const maxIterations = 20

const failedOutcome = "failed"

var errTaskLeased = errors.New("task is leased locally")

// errStarted reports a run.start whose key a run already holds in the journal: it is not run again.
var errStarted = errors.New("run.start key already ran")

// driver holds everything one RunTask call or one daemon needs to move tasks along.
type driver struct {
	s        *Surface
	def      core.Definition
	cw       *core.CompiledWorkflow
	eng      *core.Engine
	obs      core.Observer
	sd       *state.StateDir
	j        core.Journal
	dl       *core.Deliveries
	rsCloser io.Closer
	ex       core.Executor
	exName   string
	wm       *workspace.Manager
	embedded map[string][]byte
	sem      chan struct{} // bounds concurrent agent executions across tasks and parallel nodes

	toolsMu sync.Mutex // serializes cold host tool installation
}

func (s *Surface) newDriver(def core.Definition, cw *core.CompiledWorkflow, sd *state.StateDir) (*driver, error) {
	eng, err := core.NewEngine(cw, s.reg)
	if err != nil {
		return nil, err
	}
	eng.CheckHalt = func(context.Context) (core.HaltState, error) { return sd.ReadHalt() }
	obs, err := core.OpenObserver(def, s.reg)
	if err != nil {
		_ = eng.Close()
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
			_ = rsCloser.Close()
		}
		_ = errors.Join(eng.Close(), j.Close(), obs.Close(context.Background()))
		return nil, err
	}
	skills, err := embedded.SkillFiles()
	if err != nil {
		if rsCloser != nil {
			_ = rsCloser.Close()
		}
		_ = errors.Join(eng.Close(), j.Close(), obs.Close(context.Background()))
		return nil, err
	}
	return &driver{s: s, def: def, cw: cw, eng: eng, obs: obs, sd: sd, j: j, dl: core.NewDeliveries(j), rsCloser: rsCloser, ex: ex, exName: exName,
		wm: common.ManagerFor(sd.Root(), s.cfg.WorktreeRoot), embedded: skills,
		sem: make(chan struct{}, max(1, s.cfg.MaxParallel))}, nil
}

// close releases the engine, journal, run stats provider, and flushes the observers.
func (d *driver) close() {
	var errs []error
	if d.rsCloser != nil {
		errs = append(errs, d.rsCloser.Close())
	}
	errs = append(errs, d.eng.Close(), d.j.Close())
	if d.obs != nil {
		errs = append(errs, d.obs.Close(context.Background()))
	}
	if err := errors.Join(errs...); err != nil {
		d.s.logf("close driver: %v", err)
	}
}

func (d *driver) identify(nodeName string) core.RunIdentity {
	return core.ResolveRunIdentity(d.def, d.s.cfg.Harness, nodeName)
}

// settle ends one attempt of a delivery this driver claimed; see core.Deliveries.Settle.
func (d *driver) settle(ctx context.Context, key string, err error) {
	retired, serr := d.dl.Settle(ctx, key, err)
	if serr != nil {
		d.s.logf("settle event %s: %v", key, serr)
	}
	if retired {
		d.s.logf("event %s retired after %d failed attempts: %v", key, core.MaxDeliveryAttempts, err)
	}
}

func newRunID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "run-" + time.Now().UTC().Format("20060102T150405") + "-" + hex.EncodeToString(b[:])
}

func runFinishedKey(id core.RunID) string { return core.EffectKey(core.EventRunFinished, string(id)) }

// recoverStale runs at daemon start, before the first pass. A run still active in the journal lost
// its process with the previous daemon and is cleaned up. When its run.finished delivery is
// durable the agent had finished: the run is finished with that outcome and the first pass
// replays the delivery. Otherwise it is marked lost and a run.lost delivery is accepted for the
// first pass. A run whose task lock another process holds is live there and is left alone.
func (d *driver) recoverStale(ctx context.Context) {
	runs, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		d.s.logf("list stale runs: %v", err)
		return
	}
	if len(runs) == 0 {
		return
	}
	pending, err := d.j.PendingEvents(ctx)
	if err != nil {
		d.s.logf("list pending events: %v", err)
		return
	}
	finished := map[string]core.Delivery{}
	for _, p := range pending {
		if p.Event.Kind == core.EventRunFinished {
			finished[p.Event.Key] = p
		}
	}
	bg := context.WithoutCancel(ctx)
	for _, r := range runs {
		var lock *state.Lock
		if r.TaskID != "" {
			if lock, err = d.sd.AcquireTaskLock(r.Tracker, r.TaskID); err != nil {
				if !errors.Is(err, state.ErrTaskLocked) {
					d.s.logf("lock %s/%s: %v", r.Tracker, r.TaskID, err)
				}
				continue
			}
		}
		d.recoverRun(bg, r, finished)
		lock.Release()
	}
}

// recoverRun cleans up one stale run; see recoverStale.
func (d *driver) recoverRun(bg context.Context, r core.RunRecord, finished map[string]core.Delivery) {
	_ = d.ex.Stop(bg, r.RunID)
	_ = d.ex.Teardown(bg, r.RunID)
	_ = d.wm.Teardown(bg, core.Workspace{RootDir: d.wm.RunRoot(d.def.Factory.Name, r.RunID)})
	if fin, ok := finished[runFinishedKey(r.RunID)]; ok {
		st, outcome, note := finishedRun(fin)
		if err := d.j.FinishRun(bg, r.RunID, st, outcome, note); err != nil {
			d.s.logf("finish %s: %v", r.RunID, err)
		}
		return
	}
	lost := core.Delivery{Event: core.Event{Key: core.EffectKey("run.lost", string(r.RunID)), Kind: core.EventRunLost,
		Environment: r.Environment, Task: core.TaskRef{Tracker: r.Tracker, ID: r.TaskID},
		Data: map[string]any{"node": r.Node, "run_id": string(r.RunID)}, At: time.Now().UTC()}}
	if _, err := d.dl.Accept(bg, lost); err != nil {
		d.s.logf("accept run.lost for %s: %v", r.RunID, err)
		return
	}
	d.dl.Release(lost.Event.Key)
	if err := d.j.FinishRun(bg, r.RunID, core.RunStateLost, "lost", "daemon restarted while the run was active"); err != nil {
		d.s.logf("mark %s lost: %v", r.RunID, err)
	}
}

// finishedRun reads the journal state of a run back from its run.finished delivery.
func finishedRun(fin core.Delivery) (core.RunState, string, string) {
	st := core.RunState(str(fin.Event.Data["run_state"]))
	if st == "" {
		st = core.RunStateSucceeded
	}
	if fin.Run == nil {
		return st, str(fin.Event.Data["outcome"]), ""
	}
	return st, fin.Run.Outcome, runNote(fin.Run.Note, fin.Run.Data)
}

func runNote(note string, data map[string]any) string {
	if note != "" {
		return note
	}
	return str(data["summary"])
}

// runControl applies run.start and run.cancel for one drive: starts are only collected into
// ProcessResult.Starts and launched by the drive; cancels reach the runs of rs (may be nil).
type runControl struct {
	d  *driver
	rs *runSet
}

func (runControl) StartRun(context.Context, core.Effect, core.Facts) error { return nil }

func (c runControl) CancelRun(ctx context.Context, eff core.Effect, facts core.Facts) error {
	return c.d.cancelRuns(ctx, c.rs, eff, facts)
}

// processEvent drains a synthetic event (a probe) and its derived domain events.
func (d *driver) processEvent(ctx context.Context, ev core.Event, opts core.ProcessOpts, rs *runSet) (*core.ProcessResult, error) {
	opts.Runs = runControl{d: d, rs: rs}
	return d.eng.ProcessEvent(ctx, ev, nil, opts)
}

// processDelivery drains a durable delivery through the delivery module.
func (d *driver) processDelivery(ctx context.Context, dl core.Delivery, opts core.ProcessOpts, rs *runSet) (*core.ProcessResult, error) {
	opts.Runs = runControl{d: d, rs: rs}
	return d.dl.Process(ctx, d.eng, dl, opts)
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
// first is a claimed delivery the caller settles. The run.finished deliveries the drive consumes
// are settled when it returns, each with its own result; when ctx ended they stay pending. A
// run.finished that fails to process does not stop the other runs: the drive returns its error
// once no run is left.
func (d *driver) drive(ctx context.Context, envName string, ref core.TaskRef, step bool, first *core.Delivery) (last *core.TickResult, err error) {
	type result struct {
		key string
		err error
	}
	var consumed []result
	defer func() {
		for _, c := range consumed {
			if c.err == nil {
				c.err = ctx.Err()
			}
			d.settle(ctx, c.key, c.err)
		}
	}()
	rs := d.newRunSet(ctx)
	defer rs.Close()

	var (
		pending       []runCompletion
		failed        error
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
				if rs.Launch(envName, ref, eff, pr.Tick.Facts) {
					waveLaunched = true
				}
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
			switch {
			case errors.Is(done.err, errStarted):
				continue
			case errors.Is(done.err, errTaskLeased):
				return last, nil
			case done.err != nil:
				return last, done.err
			}
			noAgentProbes = 0
			pr, err := d.processDelivery(ctx, *done.fin, core.ProcessOpts{StopOnStageChange: step && waveLaunched}, rs)
			consumed = append(consumed, result{done.fin.Event.Key, err})
			if err != nil {
				failed = cmp.Or(failed, err)
				if pr != nil && pr.StageChanged {
					pending = append(pending, rs.Supersede(pr.NewStage)...)
				}
				continue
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
		if failed != nil {
			return last, failed
		}
		if step && waveLaunched {
			return last, nil
		}
		noAgentProbes++
		if noAgentProbes > maxIterations {
			return last, fmt.Errorf("task %s still produced effects after %d iterations", ref, maxIterations)
		}
		facts, err := d.eng.ReadFacts(ctx, envName, ref, nil)
		if err != nil {
			return last, err
		}
		if facts.Task.Closed || d.cw.Stages[facts.Task.Stage].Kind == core.StageFinal {
			return last, nil
		}
		ref = core.TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
		var pr *core.ProcessResult
		if first != nil && probeCount == 0 {
			dl := *first
			dl.Event.Environment, dl.Event.Task = envName, ref
			if pr, err = d.processDelivery(ctx, dl, core.ProcessOpts{}, rs); err != nil {
				return last, err
			}
		}
		if pr == nil || pr.Tick == nil || len(pr.Tick.Effects) == 0 {
			for _, ev := range core.ProbeEvents(d.cw, envName, ref, facts.Task.Stage, fmt.Sprint(probeCount)) {
				if pr, err = d.processEvent(ctx, ev, core.ProcessOpts{}, rs); err != nil {
					return last, err
				}
				if pr.Tick != nil && len(pr.Tick.Effects) > 0 {
					break
				}
			}
		}
		probeCount++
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

// newRunSet builds the runSet of one drive. A run.finished delivery dropped with a stage the task
// left is complete; one dropped because the drive ends stays pending for the next pass.
func (d *driver) newRunSet(ctx context.Context) *runSet {
	rs := newRunSet(ctx, d.execRun)
	rs.discard = func(done runCompletion, superseded bool) {
		if superseded {
			d.settle(ctx, done.fin.Event.Key, nil)
		} else {
			d.dl.Release(done.fin.Event.Key)
		}
	}
	return rs
}

// driveTaskless runs root without a task (a schedule tick or webhook): decide, launch the run.start
// effects, and feed each completion back as a taskless run.finished until no run is left. root is
// a claimed delivery the caller settles. Each run.finished is settled when the drive returns with
// its own result, and one that fails to process does not stop the other runs, as in drive.
func (d *driver) driveTaskless(ctx context.Context, envName string, root core.Delivery) error {
	type result struct {
		key string
		err error
	}
	var consumed []result
	defer func() {
		for _, c := range consumed {
			if c.err == nil {
				c.err = ctx.Err()
			}
			d.settle(ctx, c.key, c.err)
		}
	}()
	rs := d.newRunSet(ctx)
	defer rs.Close()
	root.Event.Environment = envName
	pr, err := d.processDelivery(ctx, root, core.ProcessOpts{}, rs)
	if err != nil {
		return err
	}
	var failed error
	for {
		if pr != nil && pr.Tick != nil {
			for _, eff := range pr.Starts {
				rs.Launch(envName, core.TaskRef{}, eff, pr.Tick.Facts)
			}
		}
		done, ok := rs.Next(ctx)
		if !ok {
			return cmp.Or(ctx.Err(), failed)
		}
		pr = nil
		switch {
		case errors.Is(done.err, errStarted):
			continue
		case done.err != nil:
			return done.err
		}
		pr, err = d.processDelivery(ctx, *done.fin, core.ProcessOpts{}, rs)
		consumed = append(consumed, result{done.fin.Event.Key, err})
		if err != nil {
			failed = cmp.Or(failed, err)
			pr = nil
		}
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
// The journal owns which run.start keys ran: a key held by a run that was neither cancelled nor
// lost returns errStarted, also after a restart, so no key runs its agent twice.
// The run.finished delivery is accepted before FinishRun, so a run that leaves the active state
// always has its outcome durable; it is returned claimed.
func (d *driver) execRun(runCtx context.Context, envName string, ref core.TaskRef, eff core.Effect, facts core.Facts) (core.RunID, *core.Delivery, error) {
	nodeName, _ := eff.Args["node"].(string)
	select {
	case d.sem <- struct{}{}:
		defer func() { <-d.sem }()
	case <-runCtx.Done():
		return "", nil, runCtx.Err()
	}
	// Re-check local human leases after acquiring a slot so a lease taken while queued is respected.
	if d.sd.IsTaskLeased(ref.Tracker, ref.ID) {
		return "", nil, errTaskLeased
	}

	runID := core.RunID(newRunID())
	id := d.identify(nodeName)
	meta := core.RunMeta{
		RunID: runID, Factory: d.def.Factory.Name, Environment: envName, Task: ref,
		Stage: facts.Task.Stage, Node: nodeName, Agent: id.Agent, Model: id.Model, Harness: id.Harness,
		Executor: d.exName, StartKey: eff.Key, StartedAt: time.Now(),
	}
	sess, err := core.BeginRun(runCtx, d.j, d.eng.Observer, meta)
	if err != nil {
		if errors.Is(err, core.ErrRunAlreadyActive) {
			return "", nil, d.refused(runCtx, ref, nodeName)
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
	fin := &core.Delivery{
		Event: core.Event{
			Key: runFinishedKey(runID), Kind: core.EventRunFinished, Environment: envName, Task: ref, At: time.Now().UTC(),
			Data: map[string]any{"node": nodeName, "outcome": rep.Outcome, "run_id": string(runID),
				"launch_stage": facts.Task.Stage, "run_state": string(final)},
		},
		Run: d.runFacts(bg, ref, runID, rep),
	}
	if _, err := d.dl.Accept(bg, *fin); err != nil {
		_ = sess.Finish(bg, core.RunResult{
			State: core.RunStateFailed, Outcome: failedOutcome, ExitCode: exitCode, Usage: usage, Note: "record run.finished: " + err.Error(), Err: err, At: time.Now(),
		})
		return runID, nil, err
	}
	if err := sess.Finish(bg, core.RunResult{
		State: final, Outcome: rep.Outcome, ExitCode: exitCode, Usage: usage, Note: runNote(rep.Note, rep.Data), Err: runErr, At: time.Now(),
	}); err != nil {
		d.dl.Release(fin.Event.Key)
		return runID, nil, err
	}
	return runID, fin, nil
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
	if harnessName == core.HarnessHuman {
		return nil, fmt.Errorf("node %q is run by a human", nodeName)
	}
	harness, ok := d.s.reg.Agent(harnessName)
	if !ok {
		return nil, fmt.Errorf("node %q: unknown harness %q", nodeName, harnessName)
	}
	// An agent without a role is a scripted node: it gets no prompt, skills or MCP servers.
	roleName := agentSpec.Role
	role, ok := fc.Roles[roleName]
	if !ok && roleName != "" {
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
		branch = d.eng.RunBranchForRun(envName, nodeName, facts.Task, runID)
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
		FactoryName: fc.Name, RunID: runID, Environment: envSpec, Branch: branch, Detach: node.Output == core.OutputReadOnly,
		StateDir: d.sd.Root(), WorkDirRoot: d.s.cfg.WorktreeRoot, SkillsDir: skillsDir, ConfigDir: configDir, OutDir: outDir,
		ToolBinDirs: toolDirs, ToolHash: runtime.ToolsHash(d.def, envName, roleName),
	})
	if err != nil {
		return nil, fmt.Errorf("prepare workspace: %w", err)
	}
	var (
		prompt string
		mcps   map[string]core.LocalMCPBinding
	)
	if roleName != "" {
		if _, err := runtime.MaterializeSkills(d.def, roleName, d.sd.SkillsCacheDir(), skillsDir, d.embedded); err != nil {
			return nil, fmt.Errorf("materialize skills: %w", err)
		}
		repoNames := make([]string, 0, len(envSpec.Repos))
		for _, r := range envSpec.Repos {
			repoNames = append(repoNames, r.Name)
		}
		prompt, err = runtime.RenderRolePrompt(d.def, roleName, map[string]any{
			"task": map[string]any{"id": facts.Task.ID, "title": facts.Task.Title, "body": trackerkit.Body(facts.Task), "stage": facts.Task.Stage,
				"url": facts.Task.URL, "labels": trackerkit.Labels(facts.Task)},
			"pr": vcs.PRFromFacts(facts), "env": envName, "node": nodeName, "run_id": string(runID), "branch": branch,
			"repos": repoNames, "write_repo": ws.WriteRepo, "work_dir": ws.WorkDir, "out_dir": outDir,
			"settings": nodeSettings,
		})
		if err != nil {
			return nil, fmt.Errorf("render prompt: %w", err)
		}
		if mcps, err = runtime.ResolveLocalMCPs(d.def, roleName, os.Getenv); err != nil {
			return nil, fmt.Errorf("resolve mcps: %w", err)
		}
	}
	promptFile := filepath.Join(configDir, "prompt.md")
	if err := os.WriteFile(promptFile, []byte(prompt), 0o644); err != nil {
		return nil, err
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
	if publish := node.Output == core.OutputCreatePR || node.Output == core.OutputPushToSource || node.Output == core.OutputPushToNewBranch; publish && hasWrite {
		if err := d.publish(ctx, envName, writeRepo, ws, branch, node.Output == core.OutputCreatePR, facts, out.Outcome); err != nil {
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
	vcsName, adapter, ok := vcs.Resolve(d.eng, envName)
	if !ok {
		return fmt.Errorf("no vcs %q configured to push %s", vcsName, branch)
	}
	if _, err := adapter.PushBranch(ctx, ws.WorkDir, branch); err != nil {
		return fmt.Errorf("push %s: %w", branch, err)
	}
	if !openPR {
		return nil
	}
	pr, err := adapter.ReadPR(ctx, repo, branch)
	if err != nil {
		return err
	}
	if pr != nil && !pr.Merged {
		return nil
	}
	body := rep.DataString("summary")
	if facts.Task.URL != "" {
		body += "\n\nTask: " + facts.Task.URL
	}
	args := map[string]any{"title": facts.Task.Title, "body": strings.TrimSpace(body)}
	if repo.Branch != "" {
		args["base"] = repo.Branch
	}
	return adapter.Apply(ctx, core.Effect{
		Key: core.EffectKey(vcs.EffectPROpen, repo.Name, branch), Kind: vcs.EffectPROpen,
		Target: vcs.PRTarget(envName, repo.Name, branch), Args: args,
	})
}
