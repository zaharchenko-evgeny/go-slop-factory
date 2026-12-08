package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
)

type runCompletionRecord struct {
	State       core.RunState
	Outcome     string
	Note        string
	Usage       core.RunUsage
	Delivery    *core.Delivery
	Publication *runPublication
}

func runFinishedKey(id core.RunID) string { return core.EffectKey(core.EventRunFinished, string(id)) }

// execRun owns one local attempt while its drive holds the task lock. Completion is
// checkpointed before touching the delivery journal so a failed write cannot lose the result.
func (d *driver) execRun(ctx context.Context, runID core.RunID, envName string, ref core.TaskRef, eff core.Effect, facts core.Facts) (*core.Delivery, error) {
	select {
	case d.sem <- struct{}{}:
		defer func() { <-d.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := d.checkHalt(ctx, eff.Key); err != nil {
		return nil, err
	}
	if d.sd.IsTaskLeased(ref.Tracker, ref.ID) {
		return nil, errTaskLeased
	}

	node := str(eff.Args["node"])
	id := d.identify(node)
	meta := core.RunMeta{
		RunID: runID, Factory: d.def.Factory.Name, Environment: envName, Task: ref,
		Stage: facts.Task.Stage, Node: node, Agent: id.Agent, Model: id.Model, Harness: id.Harness,
		Executor: d.exName, StartKey: eff.Key, StartedAt: time.Now(),
	}
	// Taskless executions use their own lock during finalization and recovery.
	if ref.ID == "" {
		lock, err := d.sd.AcquireTaskLock("", string(runID))
		if err != nil {
			return nil, fmt.Errorf("lock taskless run %s: %w", runID, err)
		}
		defer lock.Release()
	}
	claimed, err := d.j.ClaimRun(ctx, meta.Record())
	if err != nil {
		return nil, fmt.Errorf("claim run %s: %w", runID, err)
	}
	if !claimed {
		return nil, d.refused(ctx, ref, node)
	}
	sess, err := core.BeginRun(ctx, nil, d.obs, meta)
	if err != nil {
		return nil, err
	}

	bg := context.WithoutCancel(ctx)
	out, publication, runErr := d.execute(sess.Ctx, envName, node, runID, id, facts, sess.Env)
	result := core.RunResult{State: core.RunStateSucceeded, Err: runErr, At: time.Now().UTC()}
	if out != nil {
		result.ExitCode, result.Usage = out.ExitCode, out.Usage
	}
	var delivery *core.Delivery
	if ctx.Err() != nil {
		result.State, result.Note, result.Err = core.RunStateCancelled, "run cancelled", ctx.Err()
	} else {
		rep := &core.OutcomeReport{}
		if runErr != nil {
			result.State = core.RunStateFailed
			rep.Outcome, rep.Note = failedOutcome, runErr.Error()
		} else {
			rep = out.Outcome
		}
		rep.Node = node
		result.Outcome, result.Note = rep.Outcome, runNote(rep.Note, rep.Data)
		delivery = &core.Delivery{
			Event: core.Event{
				Key: runFinishedKey(runID), Kind: core.EventRunFinished, Environment: envName, Task: ref, At: result.At,
				Data: map[string]any{"node": node, "outcome": rep.Outcome, "run_id": string(runID),
					"launch_stage": meta.Stage, "run_state": string(result.State)},
			},
			Run: d.runFacts(bg, ref, runID, rep),
		}
	}
	defer func() { _ = sess.Finish(bg, result) }()

	record := runCompletionRecord{State: result.State, Outcome: result.Outcome, Note: result.Note, Usage: result.Usage, Delivery: delivery, Publication: publication}
	created, err := d.checkpointCompletion(bg, runID, record)
	if err != nil {
		return nil, err
	}
	if !created {
		// A cancellation from outside this drive may have claimed completion.
		record, err = d.readCompletion(bg, runID)
		if err != nil {
			return nil, err
		}
		result.State, result.Outcome, result.Note = record.State, record.Outcome, record.Note
		if record.State == core.RunStateCancelled {
			result.Err = context.Canceled
		}
	}
	fin, err := d.finalizeRun(ctx, meta.Record(), record)
	if err != nil {
		return nil, err
	}
	return fin, nil
}

func (d *driver) completionPath(id core.RunID) string {
	return filepath.Join(d.sd.Root(), "run-completions", string(id)+".json")
}

func (d *driver) checkpointCompletion(ctx context.Context, id core.RunID, record runCompletionRecord) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	path := d.completionPath(id)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("create run completion directory: %w", err)
	}
	f, err := os.CreateTemp(dir, ".completion-*")
	if err != nil {
		return false, fmt.Errorf("create checkpoint for %s: %w", id, err)
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(record)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return false, fmt.Errorf("write completion checkpoint for %s: %w", id, err)
	}
	// Only the first terminal intent wins, even when cancellation is requested
	// by a different driver that cannot take the target's task lock.
	if err := os.Link(f.Name(), path); errors.Is(err, os.ErrExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("install completion checkpoint for %s: %w", id, err)
	}
	folder, err := os.Open(dir)
	if err != nil {
		return false, fmt.Errorf("open completion directory: %w", err)
	}
	if err := errors.Join(folder.Sync(), folder.Close()); err != nil {
		return false, fmt.Errorf("sync completion directory: %w", err)
	}
	return true, nil
}

func (d *driver) readCompletion(ctx context.Context, id core.RunID) (runCompletionRecord, error) {
	var record runCompletionRecord
	if err := ctx.Err(); err != nil {
		return record, err
	}
	data, err := os.ReadFile(d.completionPath(id))
	if err != nil {
		return record, fmt.Errorf("read completion for %s: %w", id, err)
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return record, fmt.Errorf("decode completion for %s: %w", id, err)
	}
	return record, nil
}

func (d *driver) checkpointBeforeLaunch(ctx context.Context, id core.RunID) error {
	_, err := d.readCompletion(ctx, id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return context.Canceled
}

// A cancellation from another process can be recorded by an executor that
// does not own the running process. The owner observes it while collecting.
func (d *driver) watchRunCancellation(ctx context.Context, id core.RunID, cancel context.CancelFunc) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := os.Stat(d.completionPath(id)); err == nil {
				cancel()
				return
			}
		}
	}
}

// finalizeRun leaves the checkpoint in place until the journal and cleanup both succeed.
// It returns a delivery only if this invocation owns the claim on it.
func (d *driver) finalizeRun(ctx context.Context, run core.RunRecord, record runCompletionRecord) (*core.Delivery, error) {
	bookkeeping := context.WithoutCancel(ctx)
	var claimed bool
	if run.Active() {
		if record.State == core.RunStateCancelled || record.State == core.RunStateLost {
			if err := d.ex.Stop(bookkeeping, run.RunID); err != nil {
				return nil, fmt.Errorf("stop run %s: %w", run.RunID, err)
			}
		}
		if record.State == core.RunStateSucceeded && record.Publication != nil {
			publishCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			err := d.publish(publishCtx, run, *record.Publication)
			cancel()
			if err != nil {
				return nil, fmt.Errorf("publish run %s: %w", run.RunID, err)
			}
		}
		if usage, ok := d.j.(core.UsageRecorder); ok && !record.Usage.IsZero() {
			if err := usage.RecordRunUsage(bookkeeping, run.RunID, record.Usage); err != nil {
				return nil, fmt.Errorf("record usage for run %s: %w", run.RunID, err)
			}
		}
		if fin := record.Delivery; fin != nil {
			var err error
			claimed, err = d.dl.Accept(bookkeeping, *fin)
			if err != nil {
				return nil, fmt.Errorf("accept %s for %s: %w", fin.Event.Kind, run.RunID, err)
			}
		}
		if err := d.j.FinishRun(bookkeeping, run.RunID, record.State, record.Outcome, record.Note); err != nil {
			if claimed {
				d.dl.Release(record.Delivery.Event.Key)
			}
			return nil, fmt.Errorf("finish run %s: %w", run.RunID, err)
		}
	}
	if err := d.cleanupRun(bookkeeping, run.RunID); err != nil {
		d.s.logf("cleanup run %s: %v", run.RunID, err)
	}
	if claimed {
		return record.Delivery, nil
	}
	return nil, nil
}

func (d *driver) cancelRun(ctx context.Context, run core.RunRecord, current core.TaskRef) error {
	if run.TaskID == "" || run.Tracker != current.Tracker || run.TaskID != current.ID {
		lock, err := d.lockRun(ctx, run)
		if errors.Is(err, state.ErrTaskLocked) {
			record := runCompletionRecord{State: core.RunStateCancelled, Note: "cancelled by run.cancel"}
			created, err := d.checkpointCompletion(ctx, run.RunID, record)
			if err != nil {
				return err
			}
			if !created {
				record, err = d.readCompletion(ctx, run.RunID)
				if errors.Is(err, os.ErrNotExist) {
					return nil // the owning driver finished and cleaned up
				}
				if err != nil || record.State != core.RunStateCancelled {
					return err
				}
			}
			// The driver holding the lock finalizes this run. A local executor
			// may be able to interrupt it immediately.
			return d.ex.Stop(ctx, run.RunID)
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
	record := runCompletionRecord{State: core.RunStateCancelled, Note: "cancelled by run.cancel"}
	created, err := d.checkpointCompletion(ctx, run.RunID, record)
	if err != nil || !created {
		return err
	}
	_, err = d.finalizeRun(ctx, run, record)
	return err
}

func (d *driver) cleanupRun(ctx context.Context, id core.RunID) error {
	if err := d.ex.Teardown(ctx, id); err != nil {
		return fmt.Errorf("tear down execution: %w", err)
	}
	if err := d.wm.Teardown(ctx, core.Workspace{RootDir: d.wm.RunRoot(d.def.Factory.Name, id)}); err != nil {
		return fmt.Errorf("tear down workspace: %w", err)
	}
	if err := os.Remove(d.completionPath(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove completion checkpoint: %w", err)
	}
	return nil
}

// recoverRun is called under the task or taskless run lock, so the journal is
// checked again after locking. Terminal runs may still need cleanup.
func (d *driver) recoverRun(ctx context.Context, id core.RunID, recoverLost bool, legacy map[string]core.Delivery) error {
	run, err := d.j.GetRun(ctx, id)
	if err != nil {
		return fmt.Errorf("read run %s: %w", id, err)
	}
	record, err := d.readCompletion(ctx, id)
	if errors.Is(err, os.ErrNotExist) {
		if !recoverLost || !run.Active() {
			return nil
		}
		if fin, ok := legacy[runFinishedKey(id)]; ok {
			st, outcome, note := finishedRun(fin)
			record = runCompletionRecord{State: st, Outcome: outcome, Note: note, Delivery: &fin}
		} else {
			lost := core.Delivery{Event: core.Event{Key: core.EffectKey(core.EventRunLost, string(id)), Kind: core.EventRunLost,
				Environment: run.Environment, Task: core.TaskRef{Tracker: run.Tracker, ID: run.TaskID},
				Data: map[string]any{"node": run.Node, "run_id": string(id)}, At: time.Now().UTC()}}
			record = runCompletionRecord{State: core.RunStateLost, Outcome: "lost", Note: "daemon restarted while the run was active", Delivery: &lost}
		}
		created, err := d.checkpointCompletion(ctx, id, record)
		if err != nil {
			return err
		}
		if !created {
			record, err = d.readCompletion(ctx, id)
			if err != nil {
				return err
			}
		}
	} else if err != nil {
		return err
	}
	fin, err := d.finalizeRun(ctx, run, record)
	if fin != nil {
		d.dl.Release(fin.Event.Key)
	}
	return err
}

func (d *driver) recoverStale(ctx context.Context) {
	runs, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		d.s.logf("list stale runs: %v", err)
		return
	}
	pending, err := d.j.PendingEvents(ctx)
	if err != nil {
		d.s.logf("list pending events: %v", err)
		return
	}
	legacy := make(map[string]core.Delivery)
	for _, fin := range pending {
		if fin.Event.Kind == core.EventRunFinished {
			legacy[fin.Event.Key] = fin
		}
	}
	for _, run := range runs {
		d.recoverLockedRun(ctx, run, true, legacy)
	}
}

func (d *driver) recoverCompletions(ctx context.Context, task *core.TaskRef) error {
	dir := filepath.Dir(d.completionPath(""))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list run completions: %w", err)
	}
	var result error
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".json" {
			continue
		}
		id := core.RunID(name[:len(name)-len(".json")])
		run, err := d.j.GetRun(ctx, id)
		if err != nil {
			d.s.logf("read run for checkpoint %s: %v", id, err)
			continue
		}
		if task == nil {
			d.recoverLockedRun(ctx, run, false, nil)
		} else if run.Tracker == task.Tracker && run.TaskID == task.ID {
			if err := d.recoverRun(ctx, id, false, nil); err != nil {
				result = errors.Join(result, err)
			}
		}
	}
	return result
}

func (d *driver) lockRun(ctx context.Context, run core.RunRecord) (*state.Lock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if run.TaskID == "" {
		return d.sd.AcquireTaskLock("", string(run.RunID))
	}
	return d.sd.AcquireTaskLock(run.Tracker, run.TaskID)
}

func (d *driver) recoverLockedRun(ctx context.Context, run core.RunRecord, recoverLost bool, legacy map[string]core.Delivery) {
	lock, err := d.lockRun(ctx, run)
	if errors.Is(err, state.ErrTaskLocked) {
		return
	}
	if err != nil {
		d.s.logf("lock run %s for recovery: %v", run.RunID, err)
		return
	}
	defer lock.Release()
	if err := d.recoverRun(ctx, run.RunID, recoverLost, legacy); err != nil {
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

// finishedRun decodes terminal state from deliveries accepted before checkpoints were added.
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
