package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// maxPublishAttempts bounds how often a push or PR open is retried before the run fails, so a
// permanent rejection cannot keep the task's node blocked forever.
const maxPublishAttempts = 5

// publishTimeout bounds one push and PR open. It runs on the bookkeeping context, so a shutdown or
// a superseded run does not count as a failed attempt.
const publishTimeout = 5 * time.Minute

func hasFinalCompletion(c *runtimekit.RunCompletion) bool {
	return c != nil && (c.State == core.RunStateCancelled || c.Delivery.Event.Key != "")
}

func (d *driver) completeAgent(runCtx context.Context, sess *runtimekit.RunSession, meta runtimekit.RunMeta, facts core.Facts, out *runtimekit.RunOutput, publication *runPublication, runErr error) (_ core.RunID, _ *core.Delivery, err error) {
	bg := context.WithoutCancel(runCtx)
	runID, envName, ref := meta.RunID, meta.Environment, meta.Task
	result := runtimekit.RunResult{State: core.RunStateSucceeded, Err: runErr, At: time.Now().UTC()}
	if out != nil {
		result.ExitCode, result.Usage = out.ExitCode, out.Usage
	}
	var (
		delivery *core.Delivery
		repCopy  core.OutcomeReport
	)
	if runCtx.Err() != nil && (runErr != nil || errors.Is(context.Cause(runCtx), errRunCancelled)) {
		result.State, result.Note, result.Err = core.RunStateCancelled, "run cancelled", runCtx.Err()
	} else {
		rep := &core.OutcomeReport{}
		if runErr != nil {
			result.State = core.RunStateFailed
			rep.Outcome, rep.Note = failedOutcome, runErr.Error()
		} else {
			rep = out.Outcome
		}
		rep.Node = meta.Node
		repCopy = *rep
		result.Outcome, result.Note = rep.Outcome, runNote(rep.Note, rep.Data)
		delivery = &core.Delivery{
			Event: core.Event{
				Key: runFinishedKey(runID), Kind: core.EventRunFinished, Environment: envName, Task: ref, At: result.At,
				Data: map[string]any{"node": meta.Node, "outcome": rep.Outcome, "run_id": string(runID),
					"launch_stage": meta.Stage, "run_state": string(result.State)},
			},
			Run: d.runFacts(bg, ref, runID, rep),
		}
	}
	defer func() {
		if err != nil {
			sess.Interrupt(runtimekit.RunResult{State: core.RunStateRunning, Note: "completion deferred", Err: err})
		} else {
			sess.Interrupt(result)
		}
	}()

	var pubData json.RawMessage
	if publication != nil {
		raw, merr := json.Marshal(savedAgentCompletion{
			Publish:     true,
			Outcome:     repCopy,
			Publication: publication,
		})
		if merr != nil {
			return runID, nil, fmt.Errorf("encode publication for %s: %w", runID, merr)
		}
		pubData = raw
	}
	record := runtimekit.RunCompletion{
		State:       result.State,
		Outcome:     result.Outcome,
		Note:        result.Note,
		Usage:       result.Usage,
		PublishData: pubData,
	}
	if delivery != nil {
		record.Delivery = *delivery
	}

	claimed, err := d.j.ClaimRunCompletion(bg, runID, record)
	if err != nil {
		return runID, nil, fmt.Errorf("claim run completion %s: %w", runID, err)
	}
	run := meta.Record()
	if !claimed {
		cur, gerr := d.j.GetRun(bg, runID)
		if gerr != nil {
			return runID, nil, fmt.Errorf("read claimed completion %s: %w", runID, gerr)
		}
		run = cur
		if cur.Active() && cur.Completion != nil && !hasFinalCompletion(cur.Completion) {
			// Replace execute()'s pre-publish checkpoint with the complete record.
			if uerr := d.j.UpdateRunCompletion(bg, runID, record); uerr != nil {
				return runID, nil, fmt.Errorf("update run completion %s: %w", runID, uerr)
			}
		} else if cur.Completion != nil {
			record = *cur.Completion
			result.State, result.Outcome, result.Note = record.State, record.Outcome, record.Note
			if record.State == core.RunStateCancelled {
				result.Err = context.Canceled
			}
		}
	}
	fin, err := d.finalizeRun(runCtx, run, record)
	if err != nil {
		return runID, nil, err
	}
	return runID, fin, nil
}

func (d *driver) checkpointBeforeLaunch(ctx context.Context, id core.RunID) error {
	run, err := d.j.GetRun(ctx, id)
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check completion for %s: %w", id, err)
	}
	if hasFinalCompletion(run.Completion) {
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
			run, err := d.j.GetRun(ctx, id)
			if err == nil && (!run.Active() || (run.Completion != nil && run.Completion.State == core.RunStateCancelled)) {
				cancel()
				return
			}
		}
	}
}

// finalizeRun persists usage, publication, delivery acceptance, and terminal run status before
// removing executor/workspace artifacts. Returns the claimed delivery when this call owns it.
func (d *driver) finalizeRun(ctx context.Context, run runtimekit.RunRecord, record runtimekit.RunCompletion) (*core.Delivery, error) {
	bookkeeping := context.WithoutCancel(ctx)
	var claimed bool
	if run.Active() {
		if record.State == core.RunStateCancelled || record.State == core.RunStateLost {
			if err := d.stopRun(bookkeeping, run.RunID); err != nil {
				return nil, fmt.Errorf("stop run %s: %w", run.RunID, err)
			}
		}
		if record.State == core.RunStateSucceeded && len(record.PublishData) > 0 {
			var payload savedAgentCompletion
			if err := json.Unmarshal(record.PublishData, &payload); err != nil {
				return nil, fmt.Errorf("decode publication for %s: %w", run.RunID, err)
			}
			if payload.Publication != nil && payload.Publication.VCS != "" {
				publishCtx, cancel := context.WithTimeout(bookkeeping, publishTimeout)
				err := d.publish(publishCtx, run, *payload.Publication)
				cancel()
				if err != nil {
					record.PublishAttempts++
					record.LastPublishErr = err.Error()
					if record.PublishAttempts < maxPublishAttempts {
						_ = d.j.UpdateRunCompletion(bookkeeping, run.RunID, record)
						return nil, fmt.Errorf("publish run %s: %w", run.RunID, err)
					}
					record = d.failedPublication(bookkeeping, run, record, err)
					if uerr := d.j.UpdateRunCompletion(bookkeeping, run.RunID, record); uerr != nil {
						return nil, fmt.Errorf("record failed publication of %s: %w", run.RunID, errors.Join(err, uerr))
					}
				}
			}
		}
		if usage, ok := d.j.(runtimekit.UsageRecorder); ok && !record.Usage.IsZero() {
			if err := usage.RecordRunUsage(bookkeeping, run.RunID, record.Usage); err != nil {
				return nil, fmt.Errorf("record usage for run %s: %w", run.RunID, err)
			}
		}
		if record.Delivery.Event.Key != "" {
			var err error
			claimed, err = d.dl.Accept(bookkeeping, record.Delivery)
			if err != nil {
				return nil, fmt.Errorf("accept %s for %s: %w", record.Delivery.Event.Kind, run.RunID, err)
			}
		}
		if err := d.j.FinishRun(bookkeeping, run.RunID, record.State, record.Outcome, record.Note); err != nil {
			if claimed {
				d.dl.Release(record.Delivery.Event.Key)
			}
			return nil, fmt.Errorf("finish run %s: %w", run.RunID, err)
		}
	}
	if err := d.cleanupCompletedRun(bookkeeping, run); err != nil {
		d.s.logf("cleanup run %s: %v", run.RunID, err)
	}
	if claimed {
		dl := record.Delivery
		return &dl, nil
	}
	return nil, nil
}

// failedPublication turns a succeeded completion whose publication keeps failing into a failed one.
func (d *driver) failedPublication(ctx context.Context, run runtimekit.RunRecord, record runtimekit.RunCompletion, cause error) runtimekit.RunCompletion {
	note := fmt.Sprintf("publication failed after %d attempts: %v", record.PublishAttempts, cause)
	record.State, record.Outcome, record.Note, record.PublishData = core.RunStateFailed, failedOutcome, note, nil
	if dl := record.Delivery; dl.Event.Key != "" {
		dl.Event.Data = maps.Clone(dl.Event.Data)
		if dl.Event.Data == nil {
			dl.Event.Data = map[string]any{}
		}
		dl.Event.Data["outcome"], dl.Event.Data["run_state"] = failedOutcome, string(core.RunStateFailed)
		rep := &core.OutcomeReport{Node: run.Node, Outcome: failedOutcome, Note: note}
		dl.Run = d.runFacts(ctx, core.TaskRef{Tracker: run.Tracker, ID: run.TaskID}, run.RunID, rep)
		record.Delivery = dl
	}
	return record
}

func (d *driver) cancelRun(ctx context.Context, run runtimekit.RunRecord, current core.TaskRef) error {
	if run.TaskID == "" || run.Tracker != current.Tracker || run.TaskID != current.ID {
		lock, err := d.lockRun(ctx, run)
		if errors.Is(err, statekit.ErrTaskLocked) {
			record := runtimekit.RunCompletion{State: core.RunStateCancelled, Note: "cancelled by run.cancel"}
			claimed, err := d.j.ClaimRunCompletion(ctx, run.RunID, record)
			if err != nil {
				return err
			}
			if !claimed {
				cur, gerr := d.j.GetRun(ctx, run.RunID)
				if errors.Is(gerr, core.ErrNotFound) || (gerr == nil && !cur.Active()) {
					return nil
				}
				if gerr != nil {
					return gerr
				}
				if cur.Completion != nil && !hasFinalCompletion(cur.Completion) {
					if uerr := d.j.UpdateRunCompletion(ctx, run.RunID, record); uerr != nil {
						return uerr
					}
				} else if cur.Completion != nil && cur.Completion.State != core.RunStateCancelled {
					return nil
				}
			}
			return d.stopRun(ctx, run.RunID)
		}
		if err != nil {
			return err
		}
		defer lock.Release()
		run, err = d.j.GetRun(ctx, run.RunID)
		if err != nil || !run.Active() {
			return err
		}
	}
	record := runtimekit.RunCompletion{State: core.RunStateCancelled, Note: "cancelled by run.cancel"}
	claimed, err := d.j.ClaimRunCompletion(ctx, run.RunID, record)
	if err != nil {
		return err
	}
	if !claimed {
		cur, gerr := d.j.GetRun(ctx, run.RunID)
		if gerr != nil || !cur.Active() {
			return gerr
		}
		if cur.Completion == nil || hasFinalCompletion(cur.Completion) {
			return nil
		}
		if uerr := d.j.UpdateRunCompletion(ctx, run.RunID, record); uerr != nil {
			return uerr
		}
	}
	return d.recoverCompletion(ctx, run.RunID)
}

func (d *driver) cleanupCompletedRun(ctx context.Context, run runtimekit.RunRecord) error {
	if err := d.ex.Teardown(ctx, run.RunID); err != nil {
		return fmt.Errorf("tear down execution: %w", err)
	}
	if err := d.wm.Teardown(ctx, runtimekit.Workspace{RootDir: d.wm.RunRoot(d.def.Factory.Name, run.RunID)}); err != nil {
		return fmt.Errorf("tear down workspace: %w", err)
	}
	if err := d.j.ClearRunCompletion(ctx, run.RunID); err != nil && !errors.Is(err, core.ErrNotFound) {
		return fmt.Errorf("clear run completion: %w", err)
	}
	return nil
}

// recoverCompletion runs under the run's lock. A terminal row may still need workspace cleanup.
func (d *driver) recoverCompletion(ctx context.Context, id core.RunID) error {
	run, err := d.j.GetRun(ctx, id)
	if err != nil {
		return fmt.Errorf("read run %s: %w", id, err)
	}
	if !hasFinalCompletion(run.Completion) {
		return nil
	}
	record := *run.Completion
	if run.Active() && len(record.PublishData) > 0 && d.sd.IsTaskLeased(run.Tracker, run.TaskID) {
		var payload savedAgentCompletion
		if json.Unmarshal(record.PublishData, &payload) == nil && payload.Publication != nil && payload.Publication.VCS != "" {
			return nil
		}
	}
	// A cancelled or lost run is stopped by finalizeRun; waiting for its agent to exit would only delay that.
	if run.Active() && d.ex.Caps().RestoreWorkspace && record.State != core.RunStateCancelled && record.State != core.RunStateLost {
		if err := d.previousAgentExited(ctx, id); err != nil {
			return err
		}
	}
	fin, err := d.finalizeRun(ctx, run, record)
	if fin != nil {
		d.dl.Release(fin.Event.Key)
	}
	return err
}

func (d *driver) recoverCompletions(ctx context.Context, task *core.TaskRef) error {
	runs, err := d.j.ListPendingCompletions(ctx)
	if err != nil {
		return fmt.Errorf("list pending completions: %w", err)
	}
	var result error
	for _, run := range runs {
		if !hasFinalCompletion(run.Completion) {
			continue
		}
		if task == nil {
			d.recoverLockedRun(ctx, run)
		} else if run.Tracker == task.Tracker && run.TaskID == task.ID {
			if err := d.recoverCompletion(ctx, run.RunID); err != nil {
				result = errors.Join(result, err)
			}
		}
	}
	return result
}

func (d *driver) lockRun(ctx context.Context, run runtimekit.RunRecord) (*statekit.Lock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if run.TaskID == "" {
		return d.sd.AcquireTaskLock("", string(run.RunID))
	}
	return d.sd.AcquireTaskLock(run.Tracker, run.TaskID)
}

func (d *driver) recoverLockedRun(ctx context.Context, run runtimekit.RunRecord) {
	lock, err := d.lockRun(ctx, run)
	if errors.Is(err, statekit.ErrTaskLocked) {
		return
	}
	if err != nil {
		d.s.logf("lock run %s for recovery: %v", run.RunID, err)
		return
	}
	defer lock.Release()
	if err := d.recoverCompletion(ctx, run.RunID); err != nil {
		d.s.logf("recover run %s: %v", run.RunID, err)
	}
}

// A completion can be accepted before its run becomes terminal. Recovery leaves it
// pending until finalization closes the active claim.
func (d *driver) completionReady(ctx context.Context, dl core.Delivery) (bool, error) {
	if dl.Event.Kind != core.EventRunFinished && dl.Event.Kind != core.EventRunLost {
		return true, nil
	}
	id := core.RunID(str(dl.Event.Data["run_id"]))
	if id == "" {
		return true, nil
	}
	run, err := d.j.GetRun(ctx, id)
	if errors.Is(err, core.ErrNotFound) {
		return true, nil // an outcome submitted by an external caller can have no local run
	}
	if err != nil {
		return false, fmt.Errorf("read run %s: %w", id, err)
	}
	return !run.Active(), nil
}

// Manual drives can encounter an accepted completion whose active claim has not finalized yet.
// The task lock is held, so finish the matching claim before applying the delivery.
func (d *driver) recoverAcceptedCompletion(ctx context.Context, ref core.TaskRef, dl core.Delivery) (bool, error) {
	ready, err := d.completionReady(ctx, dl)
	if err != nil || ready {
		return ready, err
	}
	id := core.RunID(str(dl.Event.Data["run_id"]))
	run, err := d.j.GetRun(ctx, id)
	if err != nil || run.Tracker != ref.Tracker || run.TaskID != ref.ID {
		return false, err
	}
	if hasFinalCompletion(run.Completion) {
		return false, nil
	}
	if dl.Event.Kind == core.EventRunFinished {
		err := d.recoverRun(ctx, run, map[string]core.Delivery{dl.Event.Key: dl}, "")
		return err == nil, err
	}
	if run.Recovery != nil || d.ex.Caps().RestoreWorkspace {
		if err := d.previousAgentExited(ctx, id); err != nil {
			return false, err
		}
	}
	if err := d.j.FinishRun(ctx, id, core.RunStateLost, "lost", "recovered accepted run.lost"); err != nil {
		return false, err
	}
	d.removeStaleWorkspace(ctx, id)
	return true, nil
}
