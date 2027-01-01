package orchestratorkit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

func (d *driver) cleanupRun(ctx context.Context, id core.RunID) {
	if err := d.ex.Teardown(ctx, id); err != nil {
		d.s.logf("tear down executor for %s: %v", id, err)
	}
}

// stopRun stops the run's execution, including an agent that outlived the daemon that started it.
// An executor that was restarted has forgotten such an agent, so its process group is stopped
// through the pid file the agent left in the state directory.
func (d *driver) stopRun(ctx context.Context, id core.RunID) error {
	return errors.Join(d.ex.Stop(ctx, id), common.StopAgentProcess(ctx, d.sd.Root(), id))
}

func (d *driver) previousAgentExited(ctx context.Context, id core.RunID) error {
	lock, err := common.LockAgentProcess(ctx, d.sd.Root(), id)
	if err != nil {
		return err
	}
	return lock.Close()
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

// recoverStale settles the active runs that a crash, a restart or a host sleep left behind: with
// task set, the runs of that task, whose lock the caller holds; else every run whose lock is free.
// A run that a live driver holds keeps its task lock, so it is never touched here.
func (d *driver) recoverStale(ctx context.Context, task *core.TaskRef) {
	runs, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		d.s.logf("list stale runs: %v", err)
		return
	}
	for _, r := range runs {
		if ctx.Err() != nil {
			return
		}
		if task != nil {
			if r.Tracker == task.Tracker && r.TaskID == task.ID {
				d.logStaleRun(r.RunID, d.settleStaleRun(ctx, r.RunID))
			}
			continue
		}
		lock, err := d.lockRun(ctx, r)
		if err != nil {
			if !errors.Is(err, statekit.ErrTaskLocked) {
				d.s.logf("lock %s/%s: %v", r.Tracker, r.TaskID, err)
			}
			continue
		}
		d.logStaleRun(r.RunID, d.settleStaleRun(ctx, r.RunID))
		lock.Release()
	}
}

func (d *driver) logStaleRun(id core.RunID, err error) {
	if err != nil && !errors.Is(err, common.ErrAgentProcessActive) {
		d.s.logf("recover %s: %v", id, err)
	}
}

// settleStaleRun finishes an active run that nobody drives; the run's lock must be held. A run whose
// agent process still holds its lock, such as a live CLI followup, is left alone. A run whose
// run.finished delivery is pending finishes with that outcome. Any other run is stopped and marked
// lost, so the reconcile pass starts its node again from the tracker state.
func (d *driver) settleStaleRun(ctx context.Context, id core.RunID) error {
	bg := context.WithoutCancel(ctx)
	r, err := d.j.GetRun(bg, id)
	if errors.Is(err, core.ErrNotFound) || (err == nil && !r.Active()) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := d.previousAgentExited(bg, id); err != nil {
		return err
	}
	finished, err := d.pendingRunFinishes(bg)
	if err != nil {
		return err
	}
	if fin, done := finished[runFinishedKey(id)]; done {
		st, outcome, note := finishedRun(fin)
		if err := d.j.FinishRun(bg, id, st, outcome, note); err != nil {
			return err
		}
		d.removeStaleWorkspace(bg, id)
		return nil
	}
	// The executor has forgotten which container the run used: an agent in a reused one is stopped through its task.
	if err := errors.Join(d.stopRun(bg, id), d.stopReusedTarget(bg, r.Environment, r.TaskID)); err != nil {
		return fmt.Errorf("stop stale run %s: %w", id, err)
	}
	lost := core.Delivery{Event: core.Event{Key: core.EffectKey("run.lost", string(id)), Kind: core.EventRunLost,
		Environment: r.Environment, Task: core.TaskRef{Tracker: r.Tracker, ID: r.TaskID},
		Data: map[string]any{"node": r.Node, "run_id": string(id)}, At: time.Now().UTC()}}
	fresh, err := d.dl.Accept(bg, lost)
	if err != nil {
		return fmt.Errorf("accept run.lost for %s: %w", id, err)
	}
	if fresh {
		d.dl.Release(lost.Event.Key)
	}
	if err := d.j.FinishRun(bg, id, core.RunStateLost, "lost", "daemon restarted while the run was active"); err != nil {
		return err
	}
	d.removeStaleWorkspace(bg, id)
	return nil
}

// doneBefore reports whether the work of a replayed start is done: its run was lost with the daemon, and
// the task no longer asks for the node. An agent applies its outcome before its run ends, so a crash in
// between leaves a run that looks lost.
func (d *driver) doneBefore(ctx context.Context, ref core.TaskRef, start core.Effect, tick *core.TickResult) bool {
	if ref.ID == "" {
		return false
	}
	runs, err := d.j.ListRuns(ctx, 0)
	if err != nil || !slices.ContainsFunc(runs, func(r runtimekit.RunRecord) bool {
		return r.StartKey == start.Key && r.State == core.RunStateLost
	}) {
		return false
	}
	due, _ := core.Decide(d.cw, tick.Facts, tick.Event)
	return !slices.ContainsFunc(due, func(eff core.Effect) bool {
		return eff.Kind == core.EffectRunStart && str(eff.Args["node"]) == str(start.Args["node"])
	})
}

func (d *driver) pendingRunFinishes(ctx context.Context) (map[string]core.Delivery, error) {
	pending, err := d.j.PendingEvents(ctx)
	if err != nil {
		return nil, fmt.Errorf("find finished runs awaiting delivery: %w", err)
	}
	finished := map[string]core.Delivery{}
	for _, delivery := range pending {
		if delivery.Event.Kind == core.EventRunFinished {
			finished[delivery.Event.Key] = delivery
		}
	}
	return finished, nil
}

func (d *driver) removeStaleWorkspace(ctx context.Context, id core.RunID) {
	d.cleanupRun(ctx, id)
	_ = d.wm.Teardown(ctx, runtimekit.Workspace{RootDir: d.wm.RunRoot(d.def.Factory.Name, id)})
}

// completionReady reports whether a run.finished or run.lost delivery may be applied: its run is no
// longer active. A crash between accepting the delivery and finishing the run leaves it active.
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

// recoverAcceptedCompletion settles the still active run of a pending run.finished or run.lost
// delivery of ref before a manual drive applies it. The lock of ref is held.
func (d *driver) recoverAcceptedCompletion(ctx context.Context, ref core.TaskRef, dl core.Delivery) (bool, error) {
	ready, err := d.completionReady(ctx, dl)
	if err != nil || ready {
		return ready, err
	}
	run, err := d.j.GetRun(ctx, core.RunID(str(dl.Event.Data["run_id"])))
	if err != nil || run.Tracker != ref.Tracker || run.TaskID != ref.ID {
		return false, err
	}
	if err := d.settleStaleRun(ctx, run.RunID); err != nil {
		return false, err
	}
	return d.completionReady(ctx, dl)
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

// isTransientRunOutput detects network or token-refresh failures (such as host sleep mid-run) in
// the tail of an agent's output so the run is marked lost and retried instead of blocking the task.
func isTransientRunOutput(stderr, stdout string) bool {
	sample := strings.ToLower(tail(stderr, 2048) + "\n" + tail(stdout, 4096))
	for _, needle := range []string{
		"token refresh failed",
		"no such host",
		"network is unreachable",
		"connection reset by peer",
		"eai_again",
		"etimedout",
		"econnrefused",
	} {
		if strings.Contains(sample, needle) {
			return true
		}
	}
	return false
}

// sessionCapture receives stdout only, with the same chunking as exec's pipe.
type sessionCapture struct {
	parse func([]byte) string
	save  func(string) error
	line  []byte
	skip  bool
	done  bool
}

func (s *sessionCapture) Write(p []byte) (int, error) {
	const maxLine = 64 << 10
	for unread := p; len(unread) > 0 && !s.done; {
		part, rest, complete := bytes.Cut(unread, []byte{'\n'})
		if !s.skip && len(s.line)+len(part) <= maxLine {
			s.line = append(s.line, part...)
		} else {
			s.skip = true
		}
		if complete {
			if !s.skip {
				if id := s.parse(s.line); id != "" {
					if err := s.save(id); err != nil {
						return 0, err
					}
					s.done = true
				}
			}
			s.line = s.line[:0]
			s.skip = false
		}
		unread = rest
	}
	return len(p), nil
}
