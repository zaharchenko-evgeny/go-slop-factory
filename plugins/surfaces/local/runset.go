package local

import (
	"context"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// runFunc executes one agent run and must finish teardown before returning.
type runFunc func(ctx context.Context, envName string, ref core.TaskRef, eff core.Effect, facts core.Facts) (core.RunID, *core.OutcomeReport, error)

type runCompletion struct {
	node      string
	stage     string
	runID     core.RunID
	rep       *core.OutcomeReport
	cancelled bool
	err       error
}

type activeRun struct {
	node       string
	stage      string
	cancel     context.CancelFunc
	superseded bool
}

// runSet manages the concurrent active runs of one task behind a small interface:
// Launch, Supersede, Next, Active, Close.
// Invariant: every launched run either returns a completion via Next/Supersede,
// or is cancelled and torn down before Supersede/Close returns.
type runSet struct {
	parent  context.Context
	run     runFunc
	running map[string]*activeRun
	doneCh  chan runCompletion
}

func newRunSet(parent context.Context, run runFunc) *runSet {
	return &runSet{
		parent:  parent,
		run:     run,
		running: map[string]*activeRun{},
		doneCh:  make(chan runCompletion),
	}
}

// Launch starts eff in a goroutine unless its node is already active in this runSet.
func (rs *runSet) Launch(envName string, ref core.TaskRef, eff core.Effect, facts core.Facts) bool {
	nodeName, _ := eff.Args["node"].(string)
	if _, busy := rs.running[nodeName]; busy {
		return false
	}
	runCtx, cancel := context.WithCancel(rs.parent)
	stage := facts.Task.Stage
	rs.running[nodeName] = &activeRun{node: nodeName, stage: stage, cancel: cancel}

	go func() {
		defer cancel()
		runID, rep, err := rs.run(runCtx, envName, ref, eff, facts)
		rs.doneCh <- runCompletion{
			node:      nodeName,
			stage:     stage,
			runID:     runID,
			rep:       rep,
			cancelled: runCtx.Err() != nil,
			err:       err,
		}
	}()
	return true
}

// Supersede cancels and drains every active run launched in a stage other than newStage.
// Any non-superseded completion that finishes while draining is returned instead of dropped.
func (rs *runSet) Supersede(newStage string) []runCompletion {
	var toWait int
	for _, ar := range rs.running {
		if ar.stage != newStage && !ar.superseded {
			ar.superseded = true
			ar.cancel()
			toWait++
		}
	}
	var preserved []runCompletion
	for toWait > 0 {
		done := <-rs.doneCh
		ar := rs.running[done.node]
		delete(rs.running, done.node)
		if ar != nil && ar.superseded {
			toWait--
			continue
		}
		if !done.cancelled {
			preserved = append(preserved, done)
		}
	}
	return preserved
}

// Next waits for the next non-cancelled completion. It returns (zero, false) when no runs remain or ctx ends.
func (rs *runSet) Next(ctx context.Context) (runCompletion, bool) {
	for len(rs.running) > 0 {
		select {
		case <-ctx.Done():
			return runCompletion{cancelled: true, err: ctx.Err()}, false
		case done := <-rs.doneCh:
			ar := rs.running[done.node]
			delete(rs.running, done.node)
			if done.cancelled || (ar != nil && ar.superseded) {
				continue
			}
			return done, true
		}
	}
	return runCompletion{}, false
}

// Cancel cancels the in-flight run of node, or every in-flight run when node is empty. The cancelled
// completions are dropped by Next/Supersede/Close; it reports whether any run was cancelled.
func (rs *runSet) Cancel(node string) bool {
	found := false
	for name, ar := range rs.running {
		if node == "" || name == node {
			ar.cancel()
			found = true
		}
	}
	return found
}

// Active reports the number of in-flight runs.
func (rs *runSet) Active() int { return len(rs.running) }

// Close cancels every remaining run and waits until all goroutines exit.
func (rs *runSet) Close() {
	for _, ar := range rs.running {
		ar.superseded = true
		ar.cancel()
	}
	for len(rs.running) > 0 {
		done := <-rs.doneCh
		delete(rs.running, done.node)
	}
}
