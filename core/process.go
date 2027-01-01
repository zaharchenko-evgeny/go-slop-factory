package core

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ProcessResult summarizes one ProcessEvent drain across the initial tick and derived domain events.
type ProcessResult struct {
	Tick         *TickResult `json:"tick"`
	Starts       []Effect    `json:"starts,omitempty"`
	StageChanged bool        `json:"stage_changed,omitempty"`
	NewStage     string      `json:"new_stage,omitempty"`
}

const maxEventChain = 20

// eventChain is the state of draining one ProcessEvent: the merged result, the derived events
// still to run and the effect sets whose events were queued already.
type eventChain struct {
	e       *Engine
	opts    ProcessOpts
	root    string
	out     *ProcessResult
	task    TaskRef
	queue   []Delivery
	seenSig map[string]bool
}

// ProcessEvent runs ev and drains follow-up domain events derived from applied effects.
// It merges all ticks into one TickResult and collects run.start effects for the settled stage.
// A tick's run.start effects run only after all non-run.start effects in that tick succeeded and did
// not move the task's stage.
func (e *Engine) ProcessEvent(ctx context.Context, ev Event, runFacts *RunFacts, opts ProcessOpts) (*ProcessResult, error) {
	c := &eventChain{e: e, opts: opts, root: ev.Key, out: &ProcessResult{}, seenSig: map[string]bool{}}
	own := opts
	own.LeaveFollowUps = false
	res, first, err := e.tick(ctx, ev, runFacts, own, c.root, true)
	c.merge(res)
	if err != nil || opts.DryRun {
		return c.out, err
	}
	c.task = taskRefOf(res.Facts, res.Event.Task)
	c.enqueue(ev.Environment, res, first)
	return c.out, c.drain(ctx)
}

// taskRefOf names the task of facts, or fallback when the tick read no task.
func taskRefOf(facts Facts, fallback TaskRef) TaskRef {
	if facts.Task.ID == "" {
		return fallback
	}
	return TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
}

// merge folds the result of one tick into the result of the chain.
func (c *eventChain) merge(r *TickResult) {
	if r == nil {
		return
	}
	if c.out.Tick == nil {
		cp := *r
		cp.Traces = append([]RuleTrace(nil), r.Traces...)
		cp.Effects = append([]Effect(nil), r.Effects...)
		c.out.Tick = &cp
		return
	}
	c.out.Tick.Facts = r.Facts
	c.out.Tick.Traces = append(c.out.Tick.Traces, r.Traces...)
	c.out.Tick.Effects = append(c.out.Tick.Effects, r.Effects...)
	c.out.Tick.Applied += r.Applied
}

// drain runs the queued derived events, each of which may queue more, up to maxEventChain ticks.
func (c *eventChain) drain(ctx context.Context) error {
	steps := 1
	for len(c.queue) > 0 {
		if steps >= maxEventChain {
			return fmt.Errorf("event chain for %s exceeded %d steps", c.task, maxEventChain)
		}
		next := c.queue[0]
		c.queue = c.queue[1:]
		r, a, err := c.e.tick(ctx, next.Event, next.Run, c.opts, c.root, true)
		if r != nil && (len(r.Effects) > 0 || err != nil) {
			c.merge(r)
		}
		if err != nil {
			return err
		}
		if r.Applied == 0 {
			continue
		}
		steps++
		c.task = taskRefOf(r.Facts, c.task)
		c.enqueue(next.Event.Environment, r, a)
	}
	return nil
}

// enqueue records what one tick applied and queues the domain events derived from it, once per
// distinct set of effects.
func (c *eventChain) enqueue(envName string, r *TickResult, a tickApplied) {
	if r.Applied == 0 {
		return
	}
	if a.stageMoved {
		c.out.StageChanged = true
		c.out.NewStage = a.newStage
		c.out.Starts = nil
	} else if len(a.starts) > 0 {
		c.out.Starts = append(c.out.Starts, a.starts...)
	}
	sig := effectSignature(a.effects)
	if c.seenSig[sig] {
		return
	}
	c.seenSig[sig] = true
	for _, dev := range DerivedEvents(c.e.workflow, envName, c.task, a.effects, c.e.Now()) {
		if c.opts.StopOnStageChange && a.stageMoved && dev.Event.Kind == EventStageChanged {
			continue
		}
		c.queue = append(c.queue, dev)
	}
}

func effectSignature(effs []Effect) string {
	keys := make([]string, len(effs))
	for i, ef := range effs {
		keys[i] = ef.Key
	}
	sort.Strings(keys)
	return strings.Join(keys, "\n")
}

// OutcomeDelivery is the run.finished delivery of an outcome reported for a node from outside a
// run the surface launched. Each call has its own key, so two reports are two events.
func OutcomeDelivery(envName string, ref TaskRef, rep OutcomeReport, at time.Time) Delivery {
	return reportDelivery(EventRunFinished, "outcome", rep.Outcome, envName, ref, rep, at)
}

// ActionDelivery is the run.action delivery of an action that the agent of rep.Node asked for; rep
// carries its inputs. Each call has its own key, so an action applies every time it is called.
func ActionDelivery(envName string, ref TaskRef, action string, rep OutcomeReport, at time.Time) Delivery {
	rep.Outcome = ""
	return reportDelivery(EventRunAction, "action", action, envName, ref, rep, at)
}

func reportDelivery(kind, field, name, envName string, ref TaskRef, rep OutcomeReport, at time.Time) Delivery {
	data := map[string]any{"node": rep.Node, field: name}
	if rep.LaunchStage != "" {
		data["launch_stage"] = rep.LaunchStage
	}
	return Delivery{
		Event: Event{
			Key:         EffectKey(field, envName, ref.Tracker, ref.ID, rep.Node, name, strconv.FormatInt(at.UnixNano(), 36)),
			Kind:        kind,
			Environment: envName,
			Task:        ref,
			Data:        data,
			At:          at,
		},
		Run: rep.ToRunFacts(),
	}
}
