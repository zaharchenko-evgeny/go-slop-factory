package orchestratorkit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

var errRecoveryDeferred = errors.New("run recovery deferred")

type savedAgentCompletion struct {
	Publish     bool               `json:"publish,omitempty"`
	Outcome     core.OutcomeReport `json:"outcome"`
	Publication *runPublication    `json:"publication,omitempty"`
}

func recoverable(checkpoint *runtimekit.RunRecovery) bool {
	return checkpoint != nil && checkpoint.SessionID != ""
}

func (d *driver) checkpoint(ctx context.Context, id core.RunID, checkpoint *runtimekit.RunRecovery) error {
	if err := d.j.UpdateRun(ctx, id, runtimekit.RunUpdate{Recovery: checkpoint}); err != nil {
		return fmt.Errorf("save recovery checkpoint for %s: %w", id, err)
	}
	return nil
}

func (d *driver) recoveryHash(meta runtimekit.RunMeta) (string, error) {
	factory := d.def.Factory
	rk := runtimekit.Config(d.def)
	agent := rk.Agents[meta.Agent]
	data, err := json.Marshal([]any{
		d.wm.RunRoot(factory.Name, meta.RunID),
		factory.Environments[meta.Environment], d.def.Workflow.Nodes[meta.Node],
		agent, rk.Roles[agent.Role], rk.Defaults, rk.Executors[meta.Executor],
		runtimekit.NodeSettings(d.def, meta.Environment, meta.Node),
	})
	if err != nil {
		return "", fmt.Errorf("encode recovery configuration: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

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

// recoverStale settles interrupted runs that already have a durable outcome or cannot resume.
func (d *driver) recoverStale(ctx context.Context) {
	runs, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		d.s.logf("list stale runs: %v", err)
		return
	}
	for _, r := range runs {
		if ctx.Err() != nil {
			return
		}
		lock, err := d.lockRun(ctx, r)
		if err != nil {
			if !errors.Is(err, statekit.ErrTaskLocked) {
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
	if hasFinalCompletion(r.Completion) {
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
func (d *driver) recoverRun(bg context.Context, r runtimekit.RunRecord, finished map[string]core.Delivery, reason string) error {
	fin, done := finished[runFinishedKey(r.RunID)]
	if !done {
		// Nobody will collect this run's outcome: end a surviving orphan now, do not wait for it.
		if err := d.stopRun(bg, r.RunID); err != nil {
			return fmt.Errorf("stop stale run %s: %w", r.RunID, err)
		}
	}
	if r.Recovery != nil || d.ex.Caps().RestoreWorkspace {
		if err := d.previousAgentExited(bg, r.RunID); err != nil {
			return err
		}
	}
	if done {
		st, outcome, note := finishedRun(fin)
		if r.Completion != nil {
			if recorder, ok := d.j.(runtimekit.UsageRecorder); ok {
				if err := recorder.RecordRunUsage(bg, r.RunID, r.Completion.Usage); err != nil {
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
	_ = d.wm.Teardown(ctx, runtimekit.Workspace{RootDir: d.wm.RunRoot(d.def.Factory.Name, id)})
	if err := d.j.ClearRunCompletion(ctx, id); err != nil && !errors.Is(err, core.ErrNotFound) {
		d.s.logf("clear completion of %s: %v", id, err)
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

// restoreRuns runs under the task lock, after the first delivery has had a chance to cancel runs.
func (d *driver) restoreRuns(ctx context.Context, rs *runSet, envName string, ref core.TaskRef) (bool, error) {
	runs, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		return false, fmt.Errorf("list runs to recover: %w", err)
	}
	var candidates []runtimekit.RunRecord
	for _, r := range runs {
		if r.Tracker == ref.Tracker && r.TaskID == ref.ID && r.Environment == envName && r.Recovery != nil {
			candidates = append(candidates, r)
		}
	}
	if len(candidates) == 0 || d.sd.IsTaskLeased(ref.Tracker, ref.ID) {
		return false, nil
	}
	if err := d.checkHalt(ctx, ""); err != nil {
		return false, err
	}
	facts, err := d.eng.ReadFacts(ctx, envName, ref, nil)
	if err != nil {
		return false, err
	}
	finished, err := d.pendingRunFinishes(ctx)
	if err != nil {
		return false, err
	}
	type resume struct {
		meta       runtimekit.RunMeta
		checkpoint *runtimekit.RunRecovery
	}
	var ready []resume
	for _, r := range candidates {
		if hasFinalCompletion(r.Completion) {
			continue
		}
		meta := runtimekit.RunMeta{
			RunID: r.RunID, Factory: r.Factory, Environment: r.Environment, Task: ref,
			Stage: r.Stage, Node: r.Node, Agent: r.Agent, Harness: r.Harness, Model: r.Model,
			Executor: r.Executor, StartKey: r.StartKey, StartedAt: r.StartedAt,
		}
		resumeRun, err := d.classifyRecoveredRun(ctx, r, meta, facts, finished)
		if err != nil {
			return false, err
		}
		if resumeRun {
			ready = append(ready, resume{meta, r.Recovery})
		}
	}
	launched := false
	for _, r := range ready {
		if rs.launch(r.meta.RunID, r.meta.Node, r.meta.Stage, func(runCtx context.Context) (*core.Delivery, error) {
			_, fin, err := d.runAgent(runCtx, r.meta, facts, "", r.checkpoint)
			return fin, err
		}) {
			launched = true
		}
	}
	return launched, nil
}

func (d *driver) classifyRecoveredRun(ctx context.Context, r runtimekit.RunRecord, meta runtimekit.RunMeta, facts core.Facts, finished map[string]core.Delivery) (bool, error) {
	if finished[runFinishedKey(r.RunID)].Event.Key != "" {
		return false, d.recoverRun(ctx, r, finished, "")
	}
	if facts.Task.Closed || facts.Task.Stage != r.Stage || d.cw.Stages[facts.Task.Stage].Kind == core.StageFinal {
		return false, d.cancelRecoveredRun(ctx, r.RunID, "task left the run's launch stage")
	}
	// Never mark or resume a run whose agent process still holds its lock (e.g. a live CLI followup).
	if perr := d.previousAgentExited(ctx, r.RunID); perr != nil {
		if errors.Is(perr, common.ErrAgentProcessActive) {
			return false, nil
		}
		return false, perr
	}
	if !recoverable(r.Recovery) {
		return false, d.recoverRun(ctx, r, finished, "agent session was not saved before interruption")
	}
	hash, err := d.recoveryHash(meta)
	if err != nil {
		return false, err
	}
	id := d.identify(r.Node)
	if r.Executor != d.exName || !d.ex.Caps().RestoreWorkspace ||
		r.Agent != id.Agent || r.Model != id.Model || r.Harness != id.Harness || hash != r.Recovery.DefinitionHash {
		return false, d.recoverRun(ctx, r, finished, "run configuration changed before recovery")
	}
	return true, nil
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

func (d *driver) cancelRecoveredRun(ctx context.Context, id core.RunID, note string) error {
	if err := d.j.FinishRun(ctx, id, core.RunStateCancelled, "", note); err != nil {
		return err
	}
	d.removeStaleWorkspace(ctx, id)
	return nil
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
