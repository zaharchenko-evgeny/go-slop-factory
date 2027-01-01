package orchestratorkit

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// runFunc executes one agent run and must finish teardown before returning. A finished run
// returns its accepted run.finished delivery.
type runFunc func(ctx context.Context, id core.RunID, envName string, ref core.TaskRef, eff core.Effect, facts core.Facts) (*core.Delivery, error)

// supersedeGrace lets a superseded run end by itself: a parallel node whose outcome completed the
// join may still be applying its last effects or exiting.
const supersedeGrace = 3 * time.Second

var errRunCancelled = errors.New("run cancelled by task driver")

type runCompletion struct {
	node      string
	stage     string
	runID     core.RunID
	fin       *core.Delivery
	cancelled bool
	err       error
}

type activeRun struct {
	id         core.RunID
	stage      string
	cancel     context.CancelCauseFunc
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
	grace   time.Duration
	// discard receives every dropped completion that carries a run.finished delivery: superseded
	// is true when its stage was left, false when Close dropped it. May be nil.
	discard func(done runCompletion, superseded bool)
	// onDrop receives every dropped completion (with or without delivery) so wave tracking can finish.
	onDrop func(done runCompletion)
}

func newRunSet(parent context.Context, run runFunc) *runSet {
	return &runSet{
		parent:  parent,
		run:     run,
		running: map[string]*activeRun{},
		doneCh:  make(chan runCompletion),
		grace:   supersedeGrace,
	}
}

// Launch starts eff in a goroutine unless its node is already active in this runSet.
func (rs *runSet) Launch(envName string, ref core.TaskRef, eff core.Effect, facts core.Facts) bool {
	_, ok := rs.launchRun(envName, ref, eff, facts)
	return ok
}

func (rs *runSet) launchRun(envName string, ref core.TaskRef, eff core.Effect, facts core.Facts) (core.RunID, bool) {
	nodeName, _ := eff.Args["node"].(string)
	runID := core.RunID(newRunID())
	ok := rs.launch(runID, nodeName, facts.Task.Stage, func(ctx context.Context) (*core.Delivery, error) {
		return rs.run(ctx, runID, envName, ref, eff, facts)
	})
	if !ok {
		return "", false
	}
	return runID, true
}

func (rs *runSet) launch(runID core.RunID, nodeName, stage string, execute func(context.Context) (*core.Delivery, error)) bool {
	if _, busy := rs.running[nodeName]; busy {
		return false
	}
	runCtx, cancel := context.WithCancelCause(rs.parent)
	rs.running[nodeName] = &activeRun{id: runID, stage: stage, cancel: cancel}

	go func() {
		defer cancel(nil)
		fin, err := execute(runCtx)
		rs.doneCh <- runCompletion{
			node:      nodeName,
			stage:     stage,
			runID:     runID,
			fin:       fin,
			cancelled: fin == nil && runCtx.Err() != nil, // a durable outcome is never a cancelled run
			err:       err,
		}
	}()
	return true
}

func (rs *runSet) drop(done runCompletion, superseded bool) {
	if rs.onDrop != nil {
		rs.onDrop(done)
	}
	if done.fin != nil && rs.discard != nil {
		rs.discard(done, superseded)
	}
}

// Supersede drains every active run launched in a stage other than newStage and cancels those still
// running after the grace.
// Any non-superseded completion that finishes while draining is returned instead of dropped.
func (rs *runSet) Supersede(newStage string) []runCompletion {
	var toWait int
	for _, ar := range rs.running {
		if ar.stage != newStage && !ar.superseded {
			ar.superseded = true
			timer := time.AfterFunc(rs.grace, func() { ar.cancel(errRunCancelled) })
			defer timer.Stop()
			toWait++
		}
	}
	var preserved []runCompletion
	for toWait > 0 {
		done := <-rs.doneCh
		ar := rs.running[done.node]
		delete(rs.running, done.node)
		if ar != nil && ar.superseded {
			rs.drop(done, true)
			toWait--
			continue
		}
		if !done.cancelled {
			preserved = append(preserved, done)
		} else if rs.onDrop != nil {
			rs.onDrop(done)
		}
	}
	return preserved
}

// Next waits for the next non-cancelled completion. It returns (zero, false) when no runs remain or ctx ends.
func (rs *runSet) Next(ctx context.Context) (runCompletion, bool) { return rs.NextOr(ctx, nil) }

// NextOr is Next that also returns (zero, false) when wake is ready.
func (rs *runSet) NextOr(ctx context.Context, wake <-chan time.Time) (runCompletion, bool) {
	for len(rs.running) > 0 {
		select {
		case <-wake:
			return runCompletion{}, false
		case <-ctx.Done():
			return runCompletion{cancelled: true, err: ctx.Err()}, false
		case done := <-rs.doneCh:
			ar := rs.running[done.node]
			delete(rs.running, done.node)
			if done.cancelled || (ar != nil && ar.superseded) {
				rs.drop(done, true)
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
			ar.cancel(errRunCancelled)
			found = true
		}
	}
	return found
}

func (rs *runSet) cancelRun(id core.RunID) bool {
	for _, run := range rs.running {
		if run.id == id {
			run.cancel(errRunCancelled)
			return true
		}
	}
	return false
}

// Active reports the number of in-flight runs.
func (rs *runSet) Active() int { return len(rs.running) }

// Close cancels every remaining run and waits until all goroutines exit. When the parent context
// has ended, its cause is preserved so interrupted runs stay active for recoverStale instead of
// being recorded as cancelled.
func (rs *runSet) Close() {
	cause := cmp.Or(context.Cause(rs.parent), rs.parent.Err(), errRunCancelled)
	for _, ar := range rs.running {
		ar.superseded = true
		ar.cancel(cause)
	}
	for len(rs.running) > 0 {
		done := <-rs.doneCh
		delete(rs.running, done.node)
		rs.drop(done, false)
	}
}
