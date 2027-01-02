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
	before, err := t.watch(e, nil, false)
	if err != nil {
		return err
	}
	t.wf.Stages.Waiting[e.id] = core.WaitingStageSpec{Wait: inStage(e.id)}
	for _, f := range flows {
		r, err := t.route(f.to)
		if err != nil {
			return err
		}
		when := inStage(e.id) + before
		if f.cond != "" {
			cond := f.cond
			if e.rounds > 0 {
				cond = fmt.Sprintf("(%s) && visitsIn(%q, [%s]) < %d", cond, e.id, quoted(append(t.stagesOf(e.loops), e.id)), e.rounds)
			}
			when += fmt.Sprintf(" && (%s)", cond)
			before += fmt.Sprintf(" && !(%s)", cond)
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

// choiceStage is where an inclusive gateway picks its branches, before the stage in which they run.
func choiceStage(e *element) string { return e.id + "-choice" }

// fork is a gateway whose branches run side by side, in one stage of the task.
type fork struct {
	join     *element // the gateway or the end event that all branches lead to
	branches []branch
}

type branch struct {
	flow  *flow
	steps []*element
}

// label marks a branch that an inclusive gateway picked.
func (b branch) label() string {
	if len(b.steps) > 0 {
		return "branch:" + b.steps[0].id
	}
	return "branch:" + cmp.Or(b.flow.id, b.flow.to.id)
}

// findBranches follows the branches of a gateway to the place where they join. Whatever they hold
// belongs to the stage of the gateway.
func (t *translator) findBranches(e *element) error {
	out := &fork{}
	for _, f := range e.out {
		if f.cond != "" && e.kind == kindParallel {
			return fmt.Errorf("%s: a flow out of a parallel gateway has no condition", e)
		}
		b := branch{flow: f}
		to := f.to
		for to.kind != e.kind && to.kind != kindComplex && to.kind != kindEnd {
			if err := t.checkBranchStep(e, to); err != nil {
				return err
			}
			b.steps = append(b.steps, to)
			t.inside[to] = true
			next, err := to.next()
			if err != nil {
				return err
			}
			to = next
		}
		joined := to.kind == kindEnd || len(to.out) == 1 && len(to.in) == len(e.out)
		if len(b.steps) == 0 && e.kind == kindParallel || out.join != nil && out.join != to || !joined {
			return fmt.Errorf("%s: every branch must have a step and lead to one gateway of the same kind that only joins them, or to one end event", e)
		}
		out.join, out.branches = to, append(out.branches, b)
	}
	t.forks[e] = out
	return nil
}

// activationCount is what the condition of a complex gateway calls the number of branches that arrived.
var activationCount = regexp.MustCompile(`\bactivationCount\b`)

// cancelSubtasks ends the subtasks of the branches, which would go on without the task.
func (f *fork) cancelSubtasks(t *translator) effects {
	var out effects
	for _, b := range f.branches {
		for _, s := range b.steps {
			if t.subtask(s) {
				out = append(out, cancelSubtasks(s)...)
			}
		}
	}
	return out
}

func (t *translator) checkBranchStep(fork, e *element) error {
	switch e.kind {
	case kindNode, kindUser, kindWait, kindSub, kindCall, kindStep:
		if len(e.in) == 1 && len(e.boundary) == 0 && !t.inside[e] && e.event != evEscalation {
			return nil
		}
	}
	return fmt.Errorf("%s: a branch may hold only a chain of steps, not %s: put this part into a sub-process", fork, e)
}

// fork runs the branches in one stage. A label marks each finished step, and the last one lets the task
// leave the stage.
func (t *translator) fork(e *element) error {
	f := t.forks[e]
	var leave effects
	agents := false
	for _, b := range f.branches {
		for i, s := range b.steps {
			if i == 0 || s.kind != kindStep {
				leave = append(leave, unset(doneLabel(s))...)
			}
			agents = agents || t.hasAgent(s)
		}
		if e.kind == kindInclusive {
			leave = append(leave, unset(b.label())...)
		}
	}
	stop := slices.Concat(f.cancelSubtasks(t), leave)
	guard, err := t.watch(e, stop, agents)
	if err != nil {
		return err
	}
	ready, each := "", []string{}
	t.besideRun = agents
	for _, b := range f.branches {
		in, skipped := inStage(e.id)+guard, ""
		if e.kind == kindInclusive {
			in += fmt.Sprintf(" && hasLabel(%q)", b.label())
			skipped = fmt.Sprintf("!hasLabel(%q) || ", b.label())
		}
		last, err := t.branch(e, b, in, stop)
		if err != nil {
			return err
		}
		if last != nil {
			ready += fmt.Sprintf(" && (%s%s)", skipped, hasDone(last))
			each = append(each, hasDone(last))
		} else {
			each = append(each, fmt.Sprintf("hasLabel(%q)", b.label()))
		}
	}
	t.besideRun = false
	r, err := t.route(f.join)
	if f.join.kind != kindEnd {
		r, err = t.routeAfter(f.join)
	}
	if err != nil {
		return err
	}
	on := t.waitKinds()
	if f.join.condition != "" { // some branches are enough, so the others have to stop
		count := fmt.Sprintf("[%s].filter(d, d).size()", strings.Join(each, ", "))
		ready = fmt.Sprintf(" && (%s)", activationCount.ReplaceAllString(f.join.condition, count))
		leave = stop
		if agents {
			leave, on = append(effects{{core.EffectRunCancel: map[string]any{}}}, leave...), append(on, core.EventRunActive)
		}
	}
	t.rule(e.id, inStage(e.id)+guard+ready, append(leave, r.move()...), on...)
	if e.kind == kindInclusive {
		if err := t.chooseBranches(e, f); err != nil {
			return err
		}
	}
	return t.forkStage(e, f, ready)
}

// forkStage declares the stage: a working one when a run goes on in it, else a waiting one.
func (t *translator) forkStage(e *element, f *fork, ready string) error {
	var nodes []*element
	waits := false
	for _, b := range f.branches {
		for _, s := range b.steps {
			if _, isNode := t.wf.Nodes[s.id]; isNode && s.kind != kindSub {
				nodes = append(nodes, s)
			} else {
				waits = true
			}
		}
	}
	if len(nodes) == 0 {
		if err := t.newWaiting(e); err != nil {
			return err
		}
		t.wf.Stages.Waiting[e.id] = core.WaitingStageSpec{Wait: inStage(e.id) + ready}
		return nil
	}
	timeout := agentTimeout
	if waits || slices.ContainsFunc(nodes, t.isPerson) {
		timeout = personTimeout
	}
	return t.working(e.id, nodes[0], timeout)
}

// branch adds the steps of one branch and returns the last one that has a label, nil when there is none.
// in is the condition under which the branch runs.
func (t *translator) branch(fork *element, b branch, in string, leave effects) (*element, error) {
	var prev *element
	for i := 0; i < len(b.steps); {
		e := b.steps[i]
		i++
		var behind effects
		for ; i < len(b.steps) && b.steps[i].kind == kindStep; i++ {
			do, err := t.stepEffects(b.steps[i])
			if err != nil {
				return nil, err
			}
			behind = append(behind, do...)
		}
		when := fmt.Sprintf("%s && !%s", in, hasDone(e))
		if prev != nil {
			when += " && " + hasDone(prev)
		}
		finish := slices.Concat(e.done(), behind, effects{{trackerkit.EffectLabelSet: doneLabel(e)}})
		if err := t.branchStep(fork, e, when, prev == nil, finish, leave); err != nil {
			return nil, err
		}
		prev = e
	}
	return prev, nil
}

func (t *translator) branchStep(fork, e *element, when string, first bool, finish, leave effects) error {
	switch e.kind {
	case kindStep:
		do, err := t.stepEffects(e)
		t.rule(e.id, when, append(do, finish...), t.waitKinds()...)
		return err
	case kindWait:
		if !first && slices.ContainsFunc(e.events(), func(p *element) bool { return p.event == evTimer && !dated(p) }) {
			return fmt.Errorf("%s: %s must be the first step of its branch, or go into a sub-process", fork, e)
		}
		cond, clear, err := t.condition(e, fork.id, nil)
		if err != nil {
			return err
		}
		t.rule(e.id, fmt.Sprintf("%s && holds(%s)", when, cond), slices.Concat(clear, logStep(e, outcomeDone, ""), finish), t.waitKinds()...)
		return nil
	case kindSub, kindCall:
		return t.subtasks(e, when, append(logStep(e, outcomeDone, ""), finish...), append(unset(doneLabel(e)), leave...))
	case kindUser:
		w, waits, err := t.userWait(e)
		if err != nil {
			return err
		}
		if waits {
			delete(t.wf.Stages.Waiting, e.id)
			t.rule(e.id, fmt.Sprintf("%s && holds(%s)", when, w), append(logStep(e, outcomeDone, ""), finish...), t.waitKinds()...)
			return nil
		}
	}
	return t.branchNode(e, when, finish, leave)
}

// branchNode adds the node of e, which starts when its condition holds.
func (t *translator) branchNode(e *element, when string, finish, leave effects) error {
	spec, err := t.nodeSpec(e)
	if err != nil {
		return err
	}
	restore := t.handOver(&spec)
	spec.Outcomes = orEmpty(spec.Outcomes)
	if len(spec.Outcomes) == 0 {
		spec.Outcomes[outcomeDone] = core.OutcomeSpec{}
	}
	for name, o := range spec.Outcomes {
		if err := checkNoMove(e, o.Do); err != nil {
			return err
		}
		o.Do = slices.Concat(o.Do, logRun(e, name, o.Do), finish)
		spec.Outcomes[name] = o
	}
	for _, h := range t.failures(e) {
		if _, named := spec.Outcomes[h.outcome]; named {
			continue
		}
		r, err := t.route(h.to)
		if err != nil {
			return err
		}
		spec.Outcomes[h.outcome] = core.OutcomeSpec{Do: slices.Concat(effects{{core.EffectRunCancel: map[string]any{}}}, leave, logRun(e, h.outcome, nil), r.move())}
	}
	restore()
	wakeOn(&spec, core.EventStageChanged, trackerkit.EventLabelAdded)
	spec.When = when
	t.wf.Nodes[e.id] = spec
	return nil
}

// hasAgent reports whether a run that can be stopped goes on in e.
func (t *translator) hasAgent(e *element) bool {
	if e.kind != kindNode && e.kind != kindUser {
		return false
	}
	_, isNode := t.wf.Nodes[e.id]
	return (isNode || t.agentOf(e) != "") && !t.isPerson(e)
}

// chooseBranches labels every branch whose condition is true, or the default one, and starts them.
func (t *translator) chooseBranches(e *element, f *fork) error {
	flows, err := e.orderedFlows()
	if err != nil {
		return err
	}
	stage := choiceStage(e)
	if _, clash := t.wf.Stages.Waiting[stage]; clash {
		return fmt.Errorf("%s: remove stages.waiting.%s from workflow.yaml", e, stage)
	}
	guard, err := t.watchStage(e, stage, nil, false)
	if err != nil {
		return err
	}
	t.wf.Stages.Waiting[stage] = core.WaitingStageSpec{Wait: inStage(stage)}
	label := func(fl *flow) effects {
		i := slices.IndexFunc(f.branches, func(b branch) bool { return b.flow == fl })
		return effects{{trackerkit.EffectLabelSet: f.branches[i].label()}}
	}
	// A condition that fails must not look like a false one: then nothing moves, as in an exclusive gateway.
	valid, none := "", ""
	for _, fl := range flows[:len(flows)-1] {
		valid += fmt.Sprintf(" && ((%s) ? true : true)", fl.cond)
		none += fmt.Sprintf(" && !(%s)", fl.cond)
	}
	in := inStage(stage) + guard + valid
	for _, fl := range flows[:len(flows)-1] {
		t.rule(e.id+":"+cmp.Or(fl.id, fl.to.id), fmt.Sprintf("%s && (%s)", in, fl.cond), label(fl), core.EventStageChanged)
	}
	t.rule(e.id+":default", in+none, label(flows[len(flows)-1]), core.EventStageChanged)
	t.rule(stage, in, effects{{core.EffectStageSet: e.id}}, core.EventStageChanged)
	return nil
}

// firstEvent is an event-based gateway: one stage that waits for several events and follows the first.
func (t *translator) firstEvent(e *element) error {
	if err := t.newWaiting(e); err != nil {
		return err
	}
	var clean effects
	for _, f := range e.out {
		clean = append(clean, f.to.signals()...)
	}
	guard, err := t.watch(e, clean, false)
	if err != nil {
		return err
	}
	var any []string
	for _, f := range e.out {
		c := f.to
		if c.kind != kindWait || len(c.in) != 1 || len(c.boundary) > 0 || f.cond != "" {
			return fmt.Errorf("%s: each flow must lead to a catching event or a receive task of its own, %s is not", e, c)
		}
		cond, clear, err := t.condition(c, e.id, nil)
		if err != nil {
			return err
		}
		r, err := t.routeAfter(c)
		if err != nil {
			return err
		}
		t.rule(c.id, fmt.Sprintf("%s%s && holds(%s)", inStage(e.id), guard, cond), slices.Concat(clear, clean, logStep(c, outcomeDone, ""), r.move()), t.waitKinds()...)
		guard += fmt.Sprintf(" && !holds(%s)", cond)
		any = append(any, fmt.Sprintf("holds(%s)", cond))
	}
	if len(any) < 2 {
		return fmt.Errorf("%s needs at least two events", e)
	}
	t.wf.Stages.Waiting[e.id] = core.WaitingStageSpec{Wait: strings.Join(any, " || ")}
	return nil
}
