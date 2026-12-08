package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
)

var errRecoveryDeferred = errors.New("run recovery deferred")

func recoverable(checkpoint *core.RunRecovery) bool {
	return checkpoint.SessionID != "" || checkpoint.Completion != nil
}

func (d *driver) checkpoint(ctx context.Context, id core.RunID, checkpoint *core.RunRecovery) error {
	if err := d.j.UpdateRun(ctx, id, core.RunUpdate{Recovery: checkpoint}); err != nil {
		return fmt.Errorf("save recovery checkpoint for %s: %w", id, err)
	}
	return nil
}

func (d *driver) recoveryHash(meta core.RunMeta) (string, error) {
	factory := d.def.Factory
	agent := factory.Agents[meta.Agent]
	data, err := json.Marshal([]any{
		d.wm.RunRoot(factory.Name, meta.RunID),
		factory.Environments[meta.Environment], d.def.Workflow.Nodes[meta.Node],
		agent, factory.Roles[agent.Role], factory.Defaults, factory.Executors[meta.Executor],
		core.NodeSettings(d.def, meta.Environment, meta.Node),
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

// restoreRuns runs under the task lock, after the first delivery has had a chance to cancel runs.
func (d *driver) restoreRuns(ctx context.Context, rs *runSet, envName string, ref core.TaskRef) (bool, error) {
	runs, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		return false, fmt.Errorf("list runs to recover: %w", err)
	}
	var candidates []core.RunRecord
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
		meta       core.RunMeta
		checkpoint *core.RunRecovery
	}
	var ready []resume
	for _, r := range candidates {
		if _, err := d.readCompletion(ctx, r.RunID); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := d.previousAgentExited(ctx, r.RunID); err != nil {
			if errors.Is(err, common.ErrAgentProcessActive) {
				continue
			}
			return false, err
		}
		meta := core.RunMeta{
			RunID: r.RunID, Factory: r.Factory, Environment: r.Environment, Task: ref,
			Stage: r.Stage, Node: r.Node, Agent: r.Agent, Harness: r.Harness, Model: r.Model,
			Executor: r.Executor, StartKey: r.StartKey, StartedAt: r.StartedAt,
		}
		hash, err := d.recoveryHash(meta)
		if err != nil {
			return false, err
		}
		id := d.identify(r.Node)
		switch {
		case finished[runFinishedKey(r.RunID)].Event.Key != "":
			err = d.recoverRun(ctx, r, finished, "")
		case facts.Task.Closed || facts.Task.Stage != r.Stage || d.cw.Stages[facts.Task.Stage].Kind == core.StageFinal:
			err = d.cancelRecoveredRun(ctx, r.RunID, "task left the run's launch stage")
		case !recoverable(r.Recovery):
			err = d.recoverRun(ctx, r, finished, "agent session was not saved before interruption")
		case r.Executor != d.exName || !d.ex.Caps().RestoreWorkspace ||
			r.Agent != id.Agent || r.Model != id.Model || r.Harness != id.Harness || hash != r.Recovery.DefinitionHash:
			err = d.recoverRun(ctx, r, finished, "run configuration changed before recovery")
		default:
			ready = append(ready, resume{meta, r.Recovery})
		}
		if err != nil {
			return false, err
		}
	}
	launched := false
	for _, r := range ready {
		if rs.launch(r.meta.RunID, r.meta.Node, r.meta.Stage, func(runCtx context.Context) (*core.Delivery, error) {
			_, fin, err := d.runAgent(runCtx, r.meta, facts, r.checkpoint)
			return fin, err
		}) {
			launched = true
		}
	}
	return launched, nil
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
