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

func (s *Surface) newDriver(ctx context.Context, def core.Definition, cw *core.CompiledWorkflow, sd *state.StateDir) (_ *driver, err error) {
	d := &driver{s: s, def: def, cw: cw, sd: sd}
	defer func() {
		if err != nil {
			d.close(ctx)
		}
	}()
	d.obs, err = core.OpenObserver(ctx, def, s.reg)
	if err != nil {
		return nil, err
	}
	d.j, err = s.openJournal(sd)
	if err != nil {
		return nil, err
	}
	d.dl = core.NewDeliveries(d.j)
	var stats core.RunStatsProvider
	stats, d.rsCloser, err = s.OpenRunStats(ctx, cw, d.j)
	if err != nil {
		return nil, err
	}
	d.eng, err = core.NewEngine(cw, s.reg, core.EngineOptions{
		Observer:  d.obs,
		RunStats:  stats,
		CheckHalt: d.readHalt,
	})
	if err != nil {
		return nil, err
	}
	d.ex, d.exName, err = s.newExecutor(def)
	if err != nil {
		return nil, err
	}
	d.embedded, err = embedded.SkillFiles()
	if err != nil {
		return nil, err
	}
	d.wm = common.ManagerFor(sd.Root(), s.cfg.WorktreeRoot)
	d.sem = make(chan struct{}, max(1, s.cfg.MaxParallel))
	return d, nil
}

func (d *driver) close(ctx context.Context) {
	var errs []error
	if d.eng != nil {
		errs = append(errs, d.eng.Close())
	}
	if d.rsCloser != nil {
		errs = append(errs, d.rsCloser.Close())
	}
	if d.j != nil {
		errs = append(errs, d.j.Close())
	}
	if d.obs != nil {
		errs = append(errs, core.CloseObserver(ctx, d.obs))
	}
	if err := errors.Join(errs...); err != nil {
		d.s.logf("close driver: %v", err)
	}
}

func (d *driver) readHalt(ctx context.Context) (core.HaltState, error) {
	if err := ctx.Err(); err != nil {
		return core.HaltState{}, err
	}
	return d.sd.ReadHalt()
}

func (d *driver) checkHalt(ctx context.Context, effectKey string) error {
	return core.CheckHalt(ctx, d.readHalt, effectKey)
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

// recoverStale settles interrupted runs that already have a durable outcome or cannot resume.
func (d *driver) recoverStale(ctx context.Context, startup bool) {
	runs, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		d.s.logf("list stale runs: %v", err)
		return
	}
	for _, r := range runs {
		if ctx.Err() != nil {
			return
		}
		if r.TaskID == "" {
			if startup {
				d.settleStaleRun(ctx, r.RunID)
			}
			continue
		}
		lock, err := d.sd.AcquireTaskLock(r.Tracker, r.TaskID)
		if err != nil {
			if !errors.Is(err, state.ErrTaskLocked) {
				d.s.logf("lock %s/%s: %v", r.Tracker, r.TaskID, err)
			}
			continue
		}
		d.settleStaleRun(ctx, r.RunID)
		lock.Release()
	}
}

func (d *driver) settleStaleRun(ctx context.Context, id core.RunID) {
	r, err := d.j.GetRun(ctx, id)
	if err != nil || !r.Active() {
		return
	}
	finished, err := d.pendingRunFinishes(ctx)
	if err != nil {
		d.s.logf("recover %s: %v", id, err)
		return
	}
	_, hasEnvironment := d.def.Factory.Environments[r.Environment]
	if _, done := finished[runFinishedKey(r.RunID)]; !done && r.Recovery != nil && hasEnvironment {
		return
	}
	reason := "daemon restarted while the run was active"
	if !hasEnvironment && r.Recovery != nil {
		reason = "run environment was removed"
	}
	if err := d.recoverRun(context.WithoutCancel(ctx), r, finished, reason); err != nil && !errors.Is(err, common.ErrAgentProcessActive) {
		d.s.logf("recover %s: %v", r.RunID, err)
	}
}

// recoverRun cleans up one stale run; see recoverStale.
func (d *driver) recoverRun(bg context.Context, r core.RunRecord, finished map[string]core.Delivery, reason string) error {
	if r.Recovery != nil || d.ex.Caps().RestoreWorkspace {
		if err := d.previousAgentExited(bg, r.RunID); err != nil {
			return err
		}
	}
	if fin, ok := finished[runFinishedKey(r.RunID)]; ok {
		st, outcome, note := finishedRun(fin)
		if r.Recovery != nil && r.Recovery.Completion != nil {
			if recorder, ok := d.j.(core.UsageRecorder); ok {
				if err := recorder.RecordRunUsage(bg, r.RunID, r.Recovery.Completion.Usage); err != nil {
					return fmt.Errorf("restore usage for %s: %w", r.RunID, err)
				}
			}
		}
		if err := d.j.FinishRun(bg, r.RunID, st, outcome, note); err != nil {
			return err
		}
		d.removeStaleWorkspace(bg, r.RunID)
		return nil
	}
	lost := core.Delivery{Event: core.Event{Key: core.EffectKey("run.lost", string(r.RunID)), Kind: core.EventRunLost,
		Environment: r.Environment, Task: core.TaskRef{Tracker: r.Tracker, ID: r.TaskID},
		Data: map[string]any{"node": r.Node, "run_id": string(r.RunID)}, At: time.Now().UTC()}}
	if _, err := d.dl.Accept(bg, lost); err != nil {
		return fmt.Errorf("accept run.lost for %s: %w", r.RunID, err)
	}
	d.dl.Release(lost.Event.Key)
	if err := d.j.FinishRun(bg, r.RunID, core.RunStateLost, "lost", reason); err != nil {
		return err
	}
	d.removeStaleWorkspace(bg, r.RunID)
	return nil
}

func (d *driver) removeStaleWorkspace(ctx context.Context, id core.RunID) {
	d.cleanupRun(ctx, id)
	_ = d.wm.Teardown(ctx, core.Workspace{RootDir: d.wm.RunRoot(d.def.Factory.Name, id)})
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
		if err := d.ex.Stop(bg, r.RunID); err != nil {
			return fmt.Errorf("stop %s: %w", r.RunID, err)
		}
		if !ours {
			if r.Recovery != nil {
				if err := d.previousAgentExited(bg, r.RunID); err != nil {
					return err
				}
			}
			if err := d.j.FinishRun(bg, r.RunID, core.RunStateCancelled, "", "cancelled by run.cancel"); err != nil {
				return err
			}
			if r.Recovery != nil && r.Tracker == facts.Task.Tracker && r.TaskID == facts.Task.ID {
				d.removeStaleWorkspace(bg, r.RunID)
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
		terminal := facts.Task.Closed || d.cw.Stages[facts.Task.Stage].Kind == core.StageFinal
		ref = core.TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
		var pr *core.ProcessResult
		if first != nil && probeCount == 0 && !terminal {
			dl := *first
			dl.Event.Environment, dl.Event.Task = envName, ref
			if pr, err = d.processDelivery(ctx, dl, core.ProcessOpts{}, rs); err != nil {
				return last, err
			}
		}
		if probeCount == 0 {
			restored, restoreErr := d.restoreRuns(ctx, rs, envName, ref)
			if restoreErr != nil {
				return last, restoreErr
			}
			if restored {
				probeCount++
				handleProcess(pr)
				waveLaunched = true
				continue
			}
		}
		if terminal {
			return last, nil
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
	id := d.identify(nodeName)
	meta := core.RunMeta{
		RunID: core.RunID(newRunID()), Factory: d.def.Factory.Name, Environment: envName, Task: ref,
		Stage: facts.Task.Stage, Node: nodeName, Agent: id.Agent, Model: id.Model, Harness: id.Harness,
		Executor: d.exName, StartKey: eff.Key,
	}
	return d.runAgent(runCtx, meta, facts, nil)
}

func (d *driver) runAgent(runCtx context.Context, meta core.RunMeta, facts core.Facts, recovery *core.RunRecovery) (core.RunID, *core.Delivery, error) {
	runID, envName, ref, nodeName := meta.RunID, meta.Environment, meta.Task, meta.Node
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
	var sess *core.RunSession
	if recovery != nil {
		sess = core.ObserveRun(runCtx, d.j, d.obs, meta)
	} else {
		meta.StartedAt = time.Now()
		var err error
		sess, err = core.BeginRun(runCtx, d.j, d.obs, meta)
		if errors.Is(err, core.ErrRunAlreadyActive) {
			return "", nil, d.refused(runCtx, ref, nodeName)
		}
		if err != nil {
			return "", nil, err
		}
	}
	bg := context.WithoutCancel(runCtx)
	cleanup := false
	defer func() {
		if cleanup {
			d.cleanupRun(bg, runID)
		}
	}()

	out, runErr := d.execute(sess.Ctx, meta, facts, sess.Env, recovery)

	exitCode := 0
	var usage core.RunUsage
	if out != nil {
		exitCode = out.ExitCode
		usage = out.Usage
	}
	if runCtx.Err() != nil {
		stopErr := d.ex.Stop(bg, runID)
		if !errors.Is(context.Cause(runCtx), errRunCancelled) {
			record, readErr := d.j.GetRun(bg, runID)
			if readErr != nil || record.Recovery != nil && recoverable(record.Recovery) {
				sess.Interrupt(core.RunResult{State: core.RunStateRunning, Note: "execution interrupted", Err: runCtx.Err()})
				return runID, nil, errors.Join(runCtx.Err(), readErr, stopErr)
			}
		}
		cleanup = stopErr == nil
		finishErr := sess.Finish(bg, core.RunResult{
			State: core.RunStateCancelled, ExitCode: exitCode, Usage: usage, Note: "run cancelled", Err: runCtx.Err(), At: time.Now(),
		})
		return runID, nil, errors.Join(runCtx.Err(), stopErr, finishErr)
	}
	if errors.Is(runErr, errRecoveryDeferred) || errors.Is(runErr, common.ErrAgentProcessActive) {
		sess.Interrupt(core.RunResult{State: core.RunStateRunning, Note: "recovery deferred", Err: runErr})
		return runID, nil, runErr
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
		record, readErr := d.j.GetRun(bg, runID)
		if readErr != nil || record.Recovery != nil && recoverable(record.Recovery) {
			sess.Interrupt(core.RunResult{State: core.RunStateRunning, Note: "record run.finished", Err: err})
			return runID, nil, errors.Join(err, readErr)
		}
		cleanup = true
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
	cleanup = true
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
func (d *driver) execute(ctx context.Context, meta core.RunMeta, facts core.Facts, obsEnv map[string]string, recovery *core.RunRecovery) (*core.RunOutput, error) {
	envName, nodeName, runID := meta.Environment, meta.Node, meta.RunID
	fc := d.def.Factory
	node, ok := d.def.Workflow.Nodes[nodeName]
	if !ok {
		return nil, fmt.Errorf("unknown node %q", nodeName)
	}
	agentSpec, ok := fc.Agents[node.Agent]
	if !ok {
		return nil, fmt.Errorf("node %q: unknown agent %q", nodeName, node.Agent)
	}
	harnessName := meta.Harness
	if harnessName == core.HarnessHuman {
		return nil, fmt.Errorf("node %q is run by a human", nodeName)
	}
	_, ok = d.s.reg.Agent(harnessName)
	if !ok {
		return nil, fmt.Errorf("node %q: unknown harness %q", nodeName, harnessName)
	}
	// An agent without a role is a scripted node: it gets no prompt, skills or MCP servers.
	roleName := agentSpec.Role
	_, ok = fc.Roles[roleName]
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
	if recovery != nil {
		branch = recovery.Branch
	} else if hasWrite {
		branch = d.eng.RunBranchForRun(envName, nodeName, facts.Task, runID)
	}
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
		FactoryName: fc.Name, RunID: runID, Environment: envSpec, Branch: branch, Restore: recovery != nil, Detach: node.Output == core.OutputReadOnly,
		StateDir: d.sd.Root(), WorkDirRoot: d.s.cfg.WorktreeRoot, SkillsDir: skillsDir, ConfigDir: configDir, OutDir: outDir,
		ToolBinDirs: toolDirs, ToolHash: runtime.ToolsHash(d.def, envName, roleName),
	})
	if err != nil {
		return nil, fmt.Errorf("prepare workspace: %w", err)
	}
	var out core.RunOutput
	var publish bool
	if recovery != nil && recovery.Completion != nil {
		out = core.RunOutput{RunID: runID, State: core.RunStateSucceeded, Outcome: &recovery.Completion.Outcome, Usage: recovery.Completion.Usage}
		publish = recovery.Completion.Publish
	} else {
		var checkpoint *core.RunRecovery
		out, checkpoint, err = d.executeAgent(ctx, meta, facts, obsEnv, recovery, ws, branch)
		if err != nil {
			return &out, err
		}
		bg := context.WithoutCancel(ctx)
		if hasWrite && (node.Output == core.OutputCreatePR || node.Output == core.OutputPushToSource || node.Output == core.OutputPushToNewBranch) {
			ahead, err := gitOut(bg, ws.WorkDir, "rev-list", "--count", "HEAD", "--not", "--remotes")
			if err != nil {
				return &out, err
			}
			publish = ahead != "0"
		}
		if checkpoint != nil {
			checkpoint.Completion = &core.AgentCompletion{Outcome: *out.Outcome, Usage: out.Usage, Publish: publish}
			if err := d.checkpoint(bg, runID, checkpoint); err != nil {
				return &out, fmt.Errorf("%w: %w", errRecoveryDeferred, err)
			}
		}
	}
	if err := d.wm.VerifyHygiene(ctx, ws); err != nil {
		return &out, err
	}
	if publish {
		if err := d.publish(ctx, envName, writeRepo, ws, branch, node.Output == core.OutputCreatePR, facts, out.Outcome); err != nil {
			return &out, err
		}
	}
	return &out, nil
}

func (d *driver) executeAgent(ctx context.Context, meta core.RunMeta, facts core.Facts, obsEnv map[string]string, recovery *core.RunRecovery, ws core.Workspace, branch string) (core.RunOutput, *core.RunRecovery, error) {
	var out core.RunOutput
	var err error
	envName, nodeName, runID := meta.Environment, meta.Node, meta.RunID
	fc := d.def.Factory
	envSpec := fc.Environments[envName]
	agentSpec := fc.Agents[meta.Agent]
	roleName := agentSpec.Role
	role := fc.Roles[roleName]
	harness, _ := d.s.reg.Agent(meta.Harness)
	nodeSettings := core.NodeSettings(d.def, envName, nodeName)
	askPol, _ := runtime.ResolveAskPolicy(d.def, envName, nodeName)
	outDir, skillsDir, configDir := ws.OutDir, ws.SkillsDir, ws.ConfigDir
	var (
		prompt string
		mcps   map[string]core.LocalMCPBinding
	)
	if recovery != nil {
		prompt = "Continue the interrupted Factory run in this workspace. Check the existing work and follow the original task and outcome instructions."
	} else if roleName != "" {
		if _, err := runtime.MaterializeSkills(d.def, roleName, d.sd.SkillsCacheDir(), skillsDir, d.embedded); err != nil {
			return out, recovery, fmt.Errorf("materialize skills: %w", err)
		}
		repoNames := make([]string, 0, len(envSpec.Repos))
		for _, r := range envSpec.Repos {
			repoNames = append(repoNames, r.Name)
		}
		promptData := map[string]any{
			"task": map[string]any{"id": facts.Task.ID, "title": facts.Task.Title, "body": trackerkit.Body(facts.Task), "stage": facts.Task.Stage,
				"url": facts.Task.URL, "labels": trackerkit.Labels(facts.Task)},
			"pr": vcs.PRFromFacts(facts), "env": envName, "node": nodeName, "run_id": string(runID), "branch": branch,
			"repos": repoNames, "write_repo": ws.WriteRepo, "work_dir": ws.WorkDir, "out_dir": outDir,
			"settings": nodeSettings,
		}
		if askPol.Enabled {
			promptData["ask"] = runtime.AskPromptData(askPol, d.s.name)
		}
		prompt, err = runtime.RenderRolePrompt(d.def, roleName, promptData)
		if err != nil {
			return out, recovery, fmt.Errorf("render prompt: %w", err)
		}
	}
	if roleName != "" {
		if mcps, err = runtime.ResolveLocalMCPs(d.def, roleName, os.Getenv); err != nil {
			return out, recovery, fmt.Errorf("resolve mcps: %w", err)
		}
	}
	promptFile := filepath.Join(configDir, "prompt.md")
	var sessionID string
	if recovery != nil {
		promptFile = filepath.Join(configDir, "resume.md")
		sessionID = recovery.SessionID
		if err := os.Remove(filepath.Join(outDir, "outcome.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return out, recovery, fmt.Errorf("clear interrupted outcome: %w", err)
		}
	}
	if err := os.WriteFile(promptFile, []byte(prompt), 0o644); err != nil {
		return out, recovery, err
	}
	env, err := agentEnv(fc, role)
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
		sockPath, stopAsk, err := runtime.StartAskServer(ctx, outDir, func(reqCtx context.Context, ev core.Event) (int, error) {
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
	cmd, err := harness.BuildCommand(core.AgentRunSpec{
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
		recovery = &core.RunRecovery{SessionID: cmd.SessionID, Branch: branch, DefinitionHash: hash}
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
	runCtx := ctx
	if mins := d.def.Workflow.Settings.Limits.RunTimeoutMinutes; mins > 0 {
		limit := time.Duration(mins) * time.Minute
		if askPol.Enabled && askPol.WaitTimeout > 0 {
			limit += askPol.WaitTimeout
		}
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	if err := runCtx.Err(); err != nil {
		return out, recovery, fmt.Errorf("start agent: %w", err)
	}
	handle, err := d.ex.Start(runCtx, ws, cmd)
	if err != nil {
		return out, recovery, fmt.Errorf("start agent: %w", err)
	}
	if err := d.j.UpdateRun(context.WithoutCancel(ctx), runID, core.RunUpdate{State: core.RunStateRunning, ExternalID: handle.ExternalID}); err != nil {
		stopErr := d.ex.Stop(context.WithoutCancel(ctx), runID)
		return out, recovery, errors.Join(err, stopErr)
	}
	out, err = d.ex.Collect(runCtx, ws)
	if err != nil {
		if ctx.Err() == nil && runCtx.Err() != nil {
			_ = d.ex.Stop(context.WithoutCancel(ctx), runID)
			return out, recovery, errors.New("agent run timed out")
		}
		return out, recovery, fmt.Errorf("collect agent output: %w", err)
	}
	if out.Outcome != nil && out.Outcome.Usage != nil {
		out.Usage = *out.Outcome.Usage
	} else if parser, ok := harness.(core.UsageParser); ok && out.Usage.IsZero() {
		if parsed, ok := parser.ParseUsage(out); ok {
			out.Usage = parsed
		}
	}
	if out.State != core.RunStateSucceeded {
		return out, recovery, fmt.Errorf("agent run %s (exit %d): %s", out.State, out.ExitCode, tail(out.Stderr+out.Stdout, 600))
	}
	if out.Outcome == nil {
		return out, recovery, errors.New("agent finished without reporting an outcome (outcome.json is missing)")
	}
	return out, recovery, nil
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
