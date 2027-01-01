package bpmn

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// outcomeCond is the condition of a flow that is taken when the step before the gateway reports an outcome.
var outcomeCond = regexp.MustCompile(`^outcome\s*==\s*["']([^"']+)["']$`)

// choice makes a gateway with conditions a stage of its own, so that they see what the step before it
// wrote to the tracker.
func (t *translator) choice(e *element) error {
	flows, err := e.orderedFlows()
	if err != nil {
		return err
	}
	if err := t.newWaiting(e); err != nil {
		return err
	}
	t.wf.Stages.Waiting[e.id] = core.WaitingStageSpec{Wait: inStage(e.id)}
	before := ""
	for _, f := range flows {
		r, err := t.route(f.to)
		if err != nil {
			return err
		}
		when := inStage(e.id) + before
		if f.cond != "" {
			when += fmt.Sprintf(" && (%s)", f.cond)
			before += fmt.Sprintf(" && !(%s)", f.cond)
		}
		t.rule(e.id+":"+cmp.Or(f.id, f.to.id), when, r.move(), core.EventStageChanged)
	}
	return nil
}

func isSplit(e *element) bool { return len(e.out) > 1 }

// isOutcomeGateway reports whether a flow of e waits for an outcome of the step before it.
func isOutcomeGateway(e *element) bool {
	return e.kind == kindExclusive && slices.ContainsFunc(e.out, func(f *flow) bool { return outcomeCond.MatchString(f.cond) })
}

// orderedFlows returns the flows of an exclusive gateway with its default flow last.
func (e *element) orderedFlows() ([]*flow, error) {
	var out []*flow
	var last *flow
	for _, f := range e.out {
		switch {
		case f.id == e.defaultFlow && f.id != "":
			if f.cond != "" {
				return nil, fmt.Errorf("%s: the default flow must not have a condition", e)
			}
			last = f
		case f.cond == "":
			return nil, fmt.Errorf("%s: the flow to %s needs a condition, or make it the default flow", e, f.to)
		default:
			out = append(out, f)
		}
	}
	if last == nil {
		if !isOutcomeGateway(e) {
			return nil, fmt.Errorf("%s needs a default flow: without one a task could stay in it forever", e)
		}
		return out, nil
	}
	return append(out, last), nil
}

func doneLabel(e *element) string { return "done:" + e.id }

func hasDone(e *element) string { return fmt.Sprintf("hasLabel(%q)", doneLabel(e)) }

// parallel makes the gateway one stage in which the nodes of all branches run. A label marks each
// finished node, and the last one lets the task leave the stage.
func (t *translator) parallel(fork *element) error {
	var join *element
	var steps []*element
	var last []string
	for _, f := range fork.out {
		if f.cond != "" {
			return fmt.Errorf("%s: a flow out of a parallel gateway has no condition", fork)
		}
		var prev *element
		e := f.to
		for e.kind != kindParallel {
			if err := t.branchStep(fork, prev, e); err != nil {
				return err
			}
			steps, prev = append(steps, e), e
			next, err := e.next()
			if err != nil {
				return err
			}
			e = next
		}
		if prev == nil || join != nil && join != e || len(e.out) != 1 || len(e.in) != len(fork.out) {
			return fmt.Errorf("%s: every branch must have a step and lead to one parallel gateway that only joins them", fork)
		}
		join, last = e, append(last, hasDone(prev))
	}
	r, err := t.routeAfter(join)
	if err != nil {
		return err
	}
	var do effects
	for _, e := range steps {
		do = append(do, map[string]any{trackerkit.EffectLabelUnset: doneLabel(e)})
	}
	t.rule(join.id, inStage(fork.id)+" && "+strings.Join(last, " && "), append(do, r.move()...), trackerkit.EventLabelAdded, core.EventStageChanged)
	return t.working(fork.id, steps[0])
}

// branchStep adds the node of e, which starts with the stage of fork or when prev is done.
func (t *translator) branchStep(fork, prev, e *element) error {
	if e.kind != kindNode && e.kind != kindUser || len(e.in) != 1 || len(e.boundary) > 0 || t.branched[e.id] {
		return fmt.Errorf("%s: a branch may hold only a chain of tasks, not %s", fork, e)
	}
	t.branched[e.id] = true
	spec, err := t.nodeSpec(e)
	if err != nil {
		return err
	}
	spec.Outcomes = orEmpty(spec.Outcomes)
	if len(spec.Outcomes) == 0 {
		spec.Outcomes[outcomeDone] = core.OutcomeSpec{}
	}
	for name, o := range spec.Outcomes {
		if err := checkNoMove(e, o.Do); err != nil {
			return err
		}
		o.Do = append(slices.Clone(o.Do), map[string]any{trackerkit.EffectLabelSet: doneLabel(e)})
		spec.Outcomes[name] = o
	}
	wakeOn(&spec, core.EventStageChanged, trackerkit.EventLabelAdded)
	spec.When = fmt.Sprintf("%s && !%s", inStage(fork.id), hasDone(e))
	if prev != nil {
		spec.When += " && " + hasDone(prev)
	}
	t.wf.Nodes[e.id] = spec
	return nil
}
