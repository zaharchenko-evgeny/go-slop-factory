package orchestratorkit

import (
	"context"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// checkable drops refs whose drive is backed off, so the graph check never hammers a failing tracker.
func (l *loop) checkable(envName string, refs []core.TaskRef) []core.TaskRef {
	out := make([]core.TaskRef, 0, len(refs))
	for _, ref := range refs {
		if !l.backedOff(envName, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// warnGraph logs a cycle, a dangling blocker ref, or a stalled waiting task once per reconcile. It
// runs in the background so a slow tracker read never delays the pass, with one check per
// environment at a time.
// shortcut: one extra read per active task per reconcile; fold it into the drive if tracker reads
// become the bottleneck.
func (l *loop) warnGraph(ctx context.Context, envName, trackerName string, tr core.Tracker, refs []core.TaskRef) {
	l.mu.Lock()
	busy := l.graphBusy[envName]
	if !busy {
		l.graphBusy[envName] = true
	}
	l.mu.Unlock()
	if busy {
		return
	}
	waiting := blockerWaitingStages(l.d.def.Workflow.Stages.Waiting)
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		defer func() {
			l.mu.Lock()
			delete(l.graphBusy, envName)
			l.mu.Unlock()
		}()
		problems, err := trackerkit.CheckGraph(ctx, tr, refs, waiting)
		if err != nil {
			l.d.s.logf("graph %s/%s: %v", envName, trackerName, err)
			return
		}
		for _, p := range problems {
			l.d.s.logf("graph %s/%s: %s task %s: %s", envName, trackerName, p.Kind, p.Task, p.Detail)
		}
	}()
}

// blockerWaitingStages selects only waiting stages gated on task.blockers_closed so stages waiting
// on human review or CI checks are not flagged as blocker-stalled.
func blockerWaitingStages(stages map[string]core.WaitingStageSpec) map[string]bool {
	waiting := map[string]bool{}
	for stage, spec := range stages {
		if strings.Contains(spec.Wait, "blockers_closed") {
			waiting[stage] = true
		}
	}
	return waiting
}
