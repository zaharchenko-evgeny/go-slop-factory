package bpmn

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const (
	outcomeDone   = "done"
	outcomeFailed = "failed"

	agentTimeout = "60m"
	// personTimeout keeps the kernel from treating a slow person as a lost run.
	personTimeout = "8760h"
)

type effects = []map[string]any

// translator adds processes to a workflow. Entries of workflow.yaml that carry the ID of an element
// complete it; all others stay as they are.
type translator struct {
	def     *core.Definition
	wf      core.WorkflowConfig
	given   map[string]core.WaitingStageSpec // the waiting stages of workflow.yaml
	details map[string]core.RawRule          // the rules of workflow.yaml by ID
	used    map[string]bool                  // rule IDs that complete an element
	taken   map[string]bool                  // stages and names of the processes
	rules   []core.RawRule
	procs   map[string]*process
	forks   map[*element]*fork
	inside  map[*element]bool // part of the stage of a gateway
	timed   map[*element]bool // started by a timer
	signals map[string]*signal
	opening map[string]bool // signals whose start events are being translated

	besideRun bool // the branch being translated may go on while an agent works in another one
}

func newTranslator(def *core.Definition) *translator {
	wf := def.Workflow
	t := &translator{def: def, wf: wf, given: wf.Stages.Waiting, details: map[string]core.RawRule{}, used: map[string]bool{}, taken: map[string]bool{},
		procs: map[string]*process{}, forks: map[*element]*fork{}, inside: map[*element]bool{}, timed: map[*element]bool{},
		signals: map[string]*signal{}, opening: map[string]bool{}}
	t.wf.Nodes = orEmpty(wf.Nodes)
	t.wf.Stages = core.StagesConfig{Final: slices.Clone(wf.Stages.Final), Waiting: orEmpty(wf.Stages.Waiting), Working: orEmpty(wf.Stages.Working)}
	for _, r := range wf.Rules {
		if r.ID != "" {
			t.details[r.ID] = r
		}
	}
	return t
}

func orEmpty[V any](m map[string]V) map[string]V {
	if m == nil {
		return map[string]V{}
	}
	return maps.Clone(m)
}

// workflow returns the workflow with every added process.
func (t *translator) workflow() core.WorkflowConfig {
	out := t.wf
	out.Rules = nil
	for _, r := range t.wf.Rules {
		if !t.used[r.ID] {
			out.Rules = append(out.Rules, r)
		}
	}
	out.Rules = append(out.Rules, t.rules...)
	return out
}

// people gives every performer that the diagram names by login, or by a process value, a group of its own.
func (t *translator) people(p *process) error {
	for _, e := range p.order {
		if e.body != nil {
			if err := t.people(e.body); err != nil {
				return err
			}
		}
		if e.performer == nil || e.performer.group != "" {
			continue
		}
		if err := groupkit.Declare(&t.def.Factory, e.performer.groupName(), groupkit.People{State: e.performer.state, Logins: groupkit.Logins{All: e.performer.logins}}); err != nil {
			return fmt.Errorf("%s: %w", e, err)
		}
	}
	return nil
}

// translate adds the rules of p. Every process must be indexed before.
func (t *translator) translate(p *process) error {
	var errs []error
	for _, e := range p.order {
		if e.kind == kindStart && e.event == evTimer && p.owner == nil {
			errs = append(errs, t.timerStart(e))
		}
	}
	for _, e := range p.order {
		errs = append(errs, t.element(e))
		if e.body != nil {
			errs = append(errs, t.translate(e.body))
		}
	}
	return errors.Join(errs...)
}

func (t *translator) element(e *element) error {
	if t.inside[e] || t.timed[e] {
		return nil
	}
	switch e.kind {
	case kindNode:
		return t.agentStep(e)
	case kindUser:
		return t.userStep(e)
	case kindWait:
		cond, clear, err := t.condition(e, e.stageID(), nil)
		if err != nil {
			return err
		}
		return t.wait(e, cond, clear)
	case kindCall:
		return t.subtaskStep(e)
	case kindSub:
		if t.subtask(e) {
			return t.subtaskStep(e)
		}
	case kindEventBased:
		return t.firstEvent(e)
	case kindParallel, kindInclusive:
		if isSplit(e) {
			return t.fork(e)
		}
	case kindExclusive:
		if isSplit(e) && !isOutcomeGateway(e) {
			return t.choice(e)
		}
	case kindEnd:
		return t.end(e)
	case kindStart:
		switch {
		case e.home.owner != nil: // the sub-process or the event leads here
			return nil
		case e.event == evMessage:
			return t.messageStart(e)
		case e.event == evCondition, e.event == evError, e.event == evEscalation, e.event == evMultiple:
			return fmt.Errorf("%s: only an event sub-process can start with this event", e)
		}
		_, err := t.routeAfter(e)
		return err
	}
	return nil
}

func (t *translator) end(e *element) error {
	if len(e.out) > 0 {
		return fmt.Errorf("%s: nothing may follow an end event", e)
	}
	if next, err := t.after(e); err != nil || next != nil {
		return err
	}
	return t.final(e, e.id)
}

func (t *translator) final(e *element, stage string) error {
	if _, clash := t.wf.Stages.Waiting[stage]; clash {
		return fmt.Errorf("%s: workflow.yaml declares this stage as waiting", e)
	}
	if !slices.Contains(t.wf.Stages.Final, stage) {
		t.wf.Stages.Final = append(t.wf.Stages.Final, stage)
	}
	return nil
}

func inStage(id string) string { return fmt.Sprintf("task.stage == %q", id) }

// next is the element behind the only flow that leaves e.
func (e *element) next() (*element, error) {
	if len(e.out) != 1 {
		return nil, fmt.Errorf("%s needs one outgoing flow, it has %d: use a gateway to split", e, len(e.out))
	}
	if e.out[0].cond != "" {
		return nil, fmt.Errorf("%s: only a flow out of an exclusive gateway may have a condition", e)
	}
	return e.out[0].to, nil
}

// route is the way to the next place a task stays in: the effects of the steps passed on the way and the stage.
type route struct {
	do     effects
	stage  string
	end    bool // the stage is an end event
	failed bool // an error or an escalation leads here, so the step is not done
}

// move returns the effects that bring a task to r.
func (r route) move() effects { return slices.Concat(r.do, effects{{core.EffectStageSet: r.stage}}) }

// route follows the flow from e, e included, to the first element a task stays in.
func (t *translator) route(e *element) (route, error) {
	var r route
	for range 4*len(t.taken) + 4 {
		next, err := t.pass(e, &r)
		if err != nil || next == nil {
			return r, err
		}
		e = next
	}
	return r, fmt.Errorf("%s: the flow is a loop without a step that waits", e)
}

// pass adds the effects of e to r and returns the element behind it, or nil when the task stays in e.
func (t *translator) pass(e *element, r *route) (*element, error) {
	switch e.kind {
	case kindStep, kindEnd:
		do, err := t.stepEffects(e)
		if err != nil {
			return nil, err
		}
		r.do = append(r.do, do...)
		if e.kind == kindStep && e.event != evEscalation {
			return e.next()
		}
		return t.leave(e, r)
	case kindSub:
		if t.subtask(e) {
			break
		}
		return e.body.start().next()
	case kindExclusive:
		if isOutcomeGateway(e) {
			return nil, fmt.Errorf("%s: conditions on `outcome` work only right after a step that reports one", e)
		}
		if !isSplit(e) {
			return e.next()
		}
	case kindParallel, kindInclusive, kindComplex:
		if len(e.in) == 1 && len(e.out) == 1 { // it neither splits nor joins
			return e.next()
		}
		if !isSplit(e) {
			return nil, fmt.Errorf("%s: this gateway joins only the branches that one gateway of its kind split", e)
		}
	case kindNode, kindUser, kindWait, kindCall, kindEventBased:
	default:
		return nil, fmt.Errorf("a flow must not lead to %s", e)
	}
	r.stage = e.stageID()
	if e.kind == kindInclusive {
		r.stage = choiceStage(e)
	}
	return nil, nil
}

// leave is pass for an end event and for an escalation, which a surrounding scope may catch.
func (t *translator) leave(e *element, r *route) (*element, error) {
	if h := t.catcher(e.home, e.event, e.ref); h != nil && h.passing {
		do, _, err := t.sideEffects(h, "$task.stage_since")
		if err != nil {
			return nil, err
		}
		r.do = append(r.do, do...)
	}
	if e.kind == kindStep {
		if h := t.catcher(e.home, e.event, e.ref); h != nil && !h.passing {
			return h.next()
		}
		return e.next()
	}
	next, err := t.after(e)
	if err == nil && next == nil {
		r.stage, r.end = e.id, true
	}
	return next, err
}

// after is where the process goes on behind the end event e: an element, or nil when the task ends.
func (t *translator) after(e *element) (*element, error) {
	if h := t.catcher(e.home, e.event, e.ref); h != nil && !h.passing {
		return h.next()
	}
	if e.event == evError {
		return nil, nil
	}
	for p := e.home; ; p = p.owner.home {
		switch {
		case p.owner == nil || t.subtask(p.owner):
			return nil, nil
		case p.owner.kind == kindSub:
			return p.owner.next()
		}
	}
}

// routeAfter is the route behind the only flow that leaves e.
func (t *translator) routeAfter(e *element) (route, error) {
	next, err := e.next()
	if err != nil {
		return route{}, err
	}
	return t.route(next)
}

// stepEffects are the effects that workflow.yaml gives to a step without a run, under rules.<id>, and
// those of the signal it throws.
func (t *translator) stepEffects(e *element) (effects, error) {
	r, ok := t.details[e.id]
	hasMessage := slices.ContainsFunc(e.events(), func(p *element) bool { return p.event == evMessage })
	if !ok && (hasMessage || e.tag == "sendTask") {
		return nil, fmt.Errorf("%s: say what it sends: add a rule with id %s and a `do` list to workflow.yaml", e, e.id)
	}
	t.used[e.id] = true
	if len(r.On) > 0 || r.When != "" || len(r.Environments) > 0 {
		return nil, fmt.Errorf("%s: rule %q may have only `do`, the diagram decides when it applies", e, e.id)
	}
	do := slices.Clone(r.Do)
	for i, eff := range do {
		if args, ok := eff[processkit.EffectMessageSend].(map[string]any); ok && args["name"] == nil && e.message() != "" {
			args = maps.Clone(args)
			args["name"] = e.message()
			do[i] = map[string]any{processkit.EffectMessageSend: args}
		}
	}
	for _, p := range e.events() {
		if p.event != evSignal {
			continue
		}
		signal, err := t.throw(p)
		if err != nil {
			return nil, err
		}
		do = append(do, signal...)
	}
	if e.clear != "" {
		do = append(do, map[string]any{trackerkit.EffectLabelUnset: e.clear})
	}
	if e.decision != "" {
		do = append(do, e.decide())
	}
	return do, checkNoMove(e, r.Do)
}

func checkNoMove(e *element, do effects) error {
	for _, eff := range do {
		if _, ok := eff[core.EffectStageSet]; ok {
			return fmt.Errorf("%s: remove stage.set from workflow.yaml, the diagram moves the task", e)
		}
	}
	return nil
}

// waitKinds are the events that may make a condition on a task true.
func (t *translator) waitKinds() []string {
	kinds := []string{core.EventStageChanged, core.EventScheduleTick, trackerkit.EventLabelAdded, trackerkit.EventHumanComment}
	if t.besideRun {
		kinds = append(kinds, core.EventRunActive) // while a run holds the task nothing else wakes it
	}
	return kinds
}

func (t *translator) rule(id, when string, do effects, on ...string) {
	t.rules = append(t.rules, core.RawRule{ID: "bpmn:" + id, On: on, When: when, Do: do})
}

// wait keeps the task in the stage of e until cond holds.
func (t *translator) wait(e *element, cond string, clear effects) error {
	r, err := t.routeAfter(e)
	if err != nil {
		return err
	}
	guard, err := t.watch(e, e.cleanup(), false)
	if err != nil {
		return err
	}
	if e.kind == kindWait {
		if err := t.newWaiting(e); err != nil {
			return err
		}
	}
	t.wf.Stages.Waiting[e.stageID()] = core.WaitingStageSpec{Wait: cond}
	t.rule(e.id, fmt.Sprintf("%s%s && (%s)", inStage(e.stageID()), guard, cond),
		slices.Concat(clear, e.cleanup(), e.done(), logStep(e, "done", ""), r.move()), t.waitKinds()...)
	return nil
}

// newWaiting refuses a stage of workflow.yaml whose condition the diagram sets.
func (t *translator) newWaiting(e *element) error {
	if _, ok := t.wf.Stages.Waiting[e.stageID()]; ok {
		return fmt.Errorf("%s: remove stages.waiting.%s from workflow.yaml, the diagram has the condition", e, e.id)
	}
	return nil
}
