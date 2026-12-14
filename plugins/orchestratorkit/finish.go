package orchestratorkit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// publishTimeout bounds one push and PR open. It runs on the bookkeeping context, so a shutdown or
// a superseded run does not fail the publication.
const publishTimeout = 5 * time.Minute

// completeAgent publishes a succeeded run, records its usage, accepts its delivery and finishes the
// run, in that order, before it removes the run's execution and workspace. A crash before FinishRun
// leaves the run active for recoverStale. A run that is no longer active was cancelled by another
// driver and is only cleaned up. It returns the delivery when this call claimed it.
func (d *driver) completeAgent(runCtx context.Context, sess *runtimekit.RunSession, meta runtimekit.RunMeta, out *runtimekit.RunOutput, publication *runPublication, runErr error) (_ *core.Delivery, err error) {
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
				result, delivery = d.failedPublication(bg, run, result, delivery, perr)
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
func (d *driver) failedPublication(ctx context.Context, run runtimekit.RunRecord, result runtimekit.RunResult, delivery *core.Delivery, cause error) (runtimekit.RunResult, *core.Delivery) {
	note := fmt.Sprintf("publication failed: %v", cause)
	result.State, result.Outcome, result.Note = core.RunStateFailed, failedOutcome, note
	if delivery == nil {
		return result, nil
	}
	dl := *delivery
	dl.Event.Data = maps.Clone(dl.Event.Data)
	if dl.Event.Data == nil {
		dl.Event.Data = map[string]any{}
	}
	dl.Event.Data["outcome"], dl.Event.Data["run_state"] = failedOutcome, string(core.RunStateFailed)
	rep := &core.OutcomeReport{Node: run.Node, Outcome: failedOutcome, Note: note}
	dl.Run = d.runFacts(ctx, core.TaskRef{Tracker: run.Tracker, ID: run.TaskID}, run.RunID, rep)
	return result, &dl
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
