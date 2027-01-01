package orchestratorkit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// publishTimeout bounds one push and PR open. It runs on the bookkeeping context, so a shutdown or
// a superseded run does not fail the publication.
const publishTimeout = 5 * time.Minute

// maxRunNote bounds the note a run record takes from the agent's report; `factory trace` shows it whole.
const maxRunNote = 2000

// agentMovedStage reports whether the task left the stage the run launched in. The agent's
// `factory outcome` engine keeps no stage entries, so the move is recorded here: the next run.start
// key of a stage the task re-enters must differ from the last one.
func (d *driver) agentMovedStage(ctx context.Context, meta runtimekit.RunMeta, fresh core.Facts) bool {
	if fresh.Task.Stage == "" || fresh.Task.Stage == meta.Stage {
		return false
	}
	if se, ok := d.j.(core.StageEntryJournal); ok {
		if err := se.EnterStage(ctx, meta.Environment, meta.Task); err != nil {
			d.s.logf("run %s: record stage entry: %v", meta.RunID, err)
		}
	}
	return true
}

// nodeAlwaysMovesStage reports whether every declared outcome of node sets the stage, so a run
// that exits 0 without moving the task reported nothing.
func nodeAlwaysMovesStage(cw *core.CompiledWorkflow, node string) bool {
	desc, err := core.DescribeNode(cw, node)
	if err != nil || len(desc.Outcomes) == 0 {
		return true
	}
	for _, o := range desc.Outcomes {
		if !slices.ContainsFunc(o.Effects, func(e core.EffectDescription) bool { return e.Kind == core.EffectStageSet }) {
			return false
		}
	}
	return true
}

func (d *driver) buildRunOutcome(runCtx context.Context, meta runtimekit.RunMeta, out *agentOutput, runErr error) (runtimekit.RunResult, *core.Delivery) {
	bg := context.WithoutCancel(runCtx)
	runID, envName, ref := meta.RunID, meta.Environment, meta.Task
	result := runtimekit.RunResult{State: core.RunStateSucceeded, Err: runErr, At: time.Now().UTC()}
	if out != nil {
		result.ExitCode, result.Usage = out.ExitCode, out.Usage
		if out.reported != nil {
			result.Outcome, result.Note = out.reported.Name, head(out.reported.Summary(), maxRunNote)
		}
	}
	if runCtx.Err() != nil && (runErr != nil || errors.Is(context.Cause(runCtx), errRunCancelled)) {
		result.State, result.Note, result.Err = core.RunStateCancelled, "run cancelled", runCtx.Err()
		return result, nil
	}
	if errors.Is(runErr, errInfraLaunch) {
		result.State, result.Outcome, result.Note = core.RunStateLost, "lost", runErr.Error()
		d.s.logf("run %s: infrastructure failure (will retry): %v", runID, runErr)
		return result, nil
	}
	var rep *core.OutcomeReport
	switch {
	case runErr != nil:
		result.State = core.RunStateFailed
		rep = &core.OutcomeReport{Node: meta.Node, Outcome: failedOutcome, Note: runErr.Error()}
	case ref.ID == "" && len(d.def.Workflow.Nodes[meta.Node].Outcomes) == 0:
		// Nothing to report: exiting 0 is done, and the after: chain starts.
		rep = &core.OutcomeReport{Node: meta.Node, Outcome: "done"}
	case out != nil && out.evidenceStage != "":
		return result, &core.Delivery{
			Event: core.Event{
				Key:         core.EffectKey("evidence.stage", string(runID), out.evidenceStage),
				Kind:        trackerkit.EventStageSetRequested,
				Environment: envName,
				Task:        ref,
				At:          result.At,
				Data:        map[string]any{"value": out.evidenceStage},
			},
		}
	default:
		// The agent applied its outcome itself with `factory outcome`, all but the run.start effects.
		// A moved stage starts its own nodes; else the run.finished below starts the next ones.
		result.Outcome = firstNonEmpty(result.Outcome, "done")
		if out != nil && out.stageMoved {
			return result, nil
		}
		return result, d.finishedDelivery(bg, meta, result, &core.OutcomeReport{Node: meta.Node}, true)
	}
	result.Outcome, result.Note = rep.Outcome, rep.Note
	return result, d.finishedDelivery(bg, meta, result, rep, false)
}

// finishedDelivery is the run.finished delivery of a run. applied marks one whose agent applied the
// outcome itself, so the event only starts nodes.
func (d *driver) finishedDelivery(ctx context.Context, meta runtimekit.RunMeta, result runtimekit.RunResult, rep *core.OutcomeReport, applied bool) *core.Delivery {
	data := runtimekit.FinishedData(meta, map[string]any{"node": meta.Node, "outcome": rep.Outcome, "run_id": string(meta.RunID),
		"launch_stage": meta.Stage, "run_state": string(result.State)})
	if applied {
		data[core.DataApplied] = true
	}
	return &core.Delivery{
		Event: core.Event{
			Key: runFinishedKey(meta.RunID), Kind: core.EventRunFinished, Environment: meta.Environment, Task: meta.Task, At: result.At, Data: data,
		},
		Run: d.runFacts(ctx, meta.Task, meta.RunID, rep),
	}
}

// completeAgent publishes a succeeded run, records its usage, accepts its delivery and finishes the
// run, in that order, before it removes the run's execution and workspace. A crash before FinishRun
// leaves the run active for recoverStale. A run that is no longer active was cancelled by another
// driver and is only cleaned up. It returns the delivery when this call claimed it.
func (d *driver) completeAgent(runCtx context.Context, sess *runtimekit.RunSession, meta runtimekit.RunMeta, out *agentOutput, publication *runPublication, runErr error) (_ *core.Delivery, err error) {
	bg := context.WithoutCancel(runCtx)
	result, delivery := d.buildRunOutcome(runCtx, meta, out, runErr)
	defer func() {
		if err != nil {
			sess.Interrupt(runtimekit.RunResult{State: core.RunStateRunning, Note: "completion deferred", Err: err})
		} else {
			sess.Interrupt(result)
		}
	}()
	run, err := d.j.GetRun(bg, meta.RunID)
	if err != nil {
		return nil, fmt.Errorf("read run %s: %w", meta.RunID, err)
	}
	var claimed bool
	if !run.Active() {
		result.State, result.Outcome, result.Note, result.Err = run.State, run.Outcome, run.Note, context.Canceled
		delivery = nil
	} else {
		if result.State == core.RunStateCancelled || result.State == core.RunStateLost {
			if err := d.stopRun(bg, run.RunID); err != nil {
				return nil, fmt.Errorf("stop run %s: %w", run.RunID, err)
			}
		}
		if result.State == core.RunStateSucceeded && publication != nil && publication.VCS != "" {
			publishCtx, cancel := context.WithTimeout(bg, publishTimeout)
			perr := d.publish(publishCtx, run, *publication)
			cancel()
			if perr != nil {
				result, delivery = d.failedPublication(bg, meta, result, perr)
			}
		}
		if usage, ok := d.j.(runtimekit.UsageRecorder); ok && !result.Usage.IsZero() {
			if err := usage.RecordRunUsage(bg, run.RunID, result.Usage); err != nil {
				return nil, fmt.Errorf("record usage for run %s: %w", run.RunID, err)
			}
		}
		if delivery != nil {
			if claimed, err = d.dl.Accept(bg, *delivery); err != nil {
				return nil, fmt.Errorf("accept %s for %s: %w", delivery.Event.Kind, run.RunID, err)
			}
		}
		if err := d.j.FinishRun(bg, run.RunID, result.State, result.Outcome, result.Note); err != nil {
			if claimed {
				d.dl.Release(delivery.Event.Key)
			}
			return nil, fmt.Errorf("finish run %s: %w", run.RunID, err)
		}
	}
	if err := d.cleanupCompletedRun(bg, run.RunID); err != nil {
		d.s.logf("cleanup run %s: %v", run.RunID, err)
	}
	if errors.Is(runErr, errInfraLaunch) {
		return nil, runErr
	}
	if !claimed {
		return nil, nil
	}
	return delivery, nil
}

// failedPublication turns a succeeded run whose publication failed into a failed one.
func (d *driver) failedPublication(ctx context.Context, meta runtimekit.RunMeta, result runtimekit.RunResult, cause error) (runtimekit.RunResult, *core.Delivery) {
	note := fmt.Sprintf("publication failed: %v", cause)
	result.State, result.Outcome, result.Note, result.At = core.RunStateFailed, failedOutcome, note, time.Now().UTC()
	return result, d.finishedDelivery(ctx, meta, result, &core.OutcomeReport{Node: meta.Node, Outcome: failedOutcome, Note: note}, false)
}

// refuseCancelledRun stops a launch whose run another driver cancelled meanwhile.
func (d *driver) refuseCancelledRun(ctx context.Context, id core.RunID) error {
	run, err := d.j.GetRun(ctx, id)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check cancellation of %s: %w", id, err)
	}
	if !run.Active() {
		return context.Canceled
	}
	return nil
}

// A cancellation from another process can be recorded in the journal while collecting.
func (d *driver) watchRunCancellation(ctx context.Context, id core.RunID, cancel context.CancelFunc) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if run, err := d.j.GetRun(ctx, id); err == nil && !run.Active() {
				cancel()
				return
			}
		}
	}
}

// cancelRun stops a run outside this drive and marks it cancelled. When another driver holds the
// run's task, that driver sees the cancellation through watchRunCancellation and cleans up.
func (d *driver) cancelRun(ctx context.Context, run runtimekit.RunRecord, current core.TaskRef) error {
	heldElsewhere := false
	if run.TaskID == "" || run.Tracker != current.Tracker || run.TaskID != current.ID {
		lock, err := d.lockRun(ctx, run)
		switch {
		case errors.Is(err, statekit.ErrTaskLocked):
			heldElsewhere = true
		case err != nil:
			return err
		default:
			defer lock.Release()
		}
	}
	cur, err := d.j.GetRun(ctx, run.RunID)
	if errors.Is(err, core.ErrNotFound) || (err == nil && !cur.Active()) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := d.j.FinishRun(ctx, run.RunID, core.RunStateCancelled, "", "cancelled by run.cancel"); err != nil {
		return err
	}
	if err := d.stopRun(ctx, run.RunID); err != nil {
		return err
	}
	if !heldElsewhere {
		if err := d.cleanupCompletedRun(ctx, run.RunID); err != nil {
			d.s.logf("cleanup run %s: %v", run.RunID, err)
		}
	}
	return nil
}

func (d *driver) cleanupCompletedRun(ctx context.Context, id core.RunID) error {
	if err := d.ex.Teardown(ctx, id); err != nil {
		return fmt.Errorf("tear down execution: %w", err)
	}
	if err := d.teardownHostWorktree(ctx, id); err != nil {
		return fmt.Errorf("tear down workspace: %w", err)
	}
	return nil
}
