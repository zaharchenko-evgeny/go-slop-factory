package bpmn

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

const (
	outcomeDone   = "done"
	outcomeFailed = "failed"

	agentTimeout = "60m"
	// personTimeout keeps the kernel from treating a slow person as a lost run.
	personTimeout = "8760h"
)

// generatedID matches the IDs that modelers make up, such as Activity_0x1y2z3.
var generatedID = regexp.MustCompile(`_[01][0-9a-z]{6}$`)

type effects = []map[string]any

// translator adds processes to a workflow. Entries of workflow.yaml that carry the ID of an element
// complete it; all others stay as they are.
type translator struct {
	def      *core.Definition
	wf       core.WorkflowConfig
	details  map[string]core.RawRule // the rules of workflow.yaml by ID
	used     map[string]bool         // rule IDs that complete an element
	taken    map[string]bool         // element IDs of the processes added so far
	rules    []core.RawRule
	branched map[string]bool // nodes inside a parallel block
	timed    map[string]bool // nodes started by a timer
}

func newTranslator(def *core.Definition) *translator {
	wf := def.Workflow
	t := &translator{def: def, wf: wf, details: map[string]core.RawRule{}, used: map[string]bool{}, taken: map[string]bool{},
		branched: map[string]bool{}, timed: map[string]bool{}}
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

// add translates one process. Stage and node names are element IDs, so they must be unique and readable.
func (t *translator) add(p *process) error {
	var errs []error
	for _, e := range p.order {
		if t.taken[e.id] {
			errs = append(errs, fmt.Errorf("%s: another process uses this id", e))
		}
		t.taken[e.id] = true
		if generatedID.MatchString(e.id) && t.named(e) {
			errs = append(errs, fmt.Errorf("%s: give it a readable id, people see it as the stage of the task", e))
		}
	}
	errs = append(errs, checkReachable(p))
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for _, e := range p.order {
		switch {
		case e.kind == kindStart && e.event == "timerEventDefinition":
			errs = append(errs, t.timerStart(e))
		case e.kind == kindParallel && len(e.out) > 1:
			errs = append(errs, t.parallel(e))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for _, e := range p.order {
		errs = append(errs, t.element(e))
	}
	return errors.Join(errs...)
}

// named reports whether the ID of e reaches the tracker or workflow.yaml.
func (t *translator) named(e *element) bool {
	switch e.kind {
	case kindNode, kindUser, kindWait, kindEnd:
		return true
	case kindExclusive:
		return isSplit(e) && !isOutcomeGateway(e)
	case kindParallel:
		return len(e.out) > 1
	case kindStart:
		return e.event == "messageEventDefinition"
	}
	return false
}

func checkReachable(p *process) error {
	seen := map[*element]bool{}
	var visit func(e *element)
	visit = func(e *element) {
		if seen[e] {
			return
		}
		seen[e] = true
		for _, f := range e.out {
			visit(f.to)
		}
		for _, b := range e.boundary {
			visit(b)
		}
	}
	for _, e := range p.order {
		if e.kind == kindStart {
			visit(e)
		}
	}
	if len(seen) == 0 {
		return errors.New("the process has no start event")
	}
	var errs []error
	for _, e := range p.order {
		if !seen[e] {
			errs = append(errs, fmt.Errorf("%s cannot be reached from a start event", e))
		}
	}
	return errors.Join(errs...)
}

func (t *translator) element(e *element) error {
	if t.branched[e.id] || t.timed[e.id] {
		return nil
	}
	switch e.kind {
	case kindNode:
		return t.agentStep(e)
	case kindUser:
		return t.userStep(e)
	case kindWait:
		cond := e.condition
		if e.event == "timerEventDefinition" {
			minutes, err := duration(e)
			if err != nil {
				return err
			}
			cond = olderThan(minutes)
		}
		return t.wait(e, cond)
	case kindExclusive:
		if isSplit(e) && !isOutcomeGateway(e) {
			return t.choice(e)
		}
	case kindEnd:
		if len(e.out) > 0 {
			return fmt.Errorf("%s: nothing may follow an end event", e)
		}
		if _, clash := t.wf.Stages.Waiting[e.id]; clash {
			return fmt.Errorf("%s: workflow.yaml declares this stage as waiting", e)
		}
		if !slices.Contains(t.wf.Stages.Final, e.id) {
			t.wf.Stages.Final = append(t.wf.Stages.Final, e.id)
		}
	case kindStart:
		if e.event == "messageEventDefinition" {
			return t.messageStart(e)
		}
		_, err := t.routeAfter(e)
		return err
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
	do    effects
	stage string
	end   bool // the stage is an end event
}

// move returns the effects that bring a task to r.
func (r route) move() effects { return slices.Concat(r.do, effects{{core.EffectStageSet: r.stage}}) }

// route follows the flow from e, e included, to the first element a task stays in.
func (t *translator) route(e *element) (route, error) {
	var r route
	for range len(t.taken) + 1 {
		switch e.kind {
		case kindStep, kindEnd:
			do, err := t.stepEffects(e)
			if err != nil {
				return r, err
			}
			r.do = append(r.do, do...)
			if e.kind == kindEnd {
				r.stage, r.end = e.id, true
				return r, nil
			}
		case kindNode, kindUser, kindWait:
			r.stage = e.id
			return r, nil
		case kindExclusive:
			if isOutcomeGateway(e) {
				return r, fmt.Errorf("%s: conditions on `outcome` work only right after a step that reports one", e)
			}
			if isSplit(e) {
				r.stage = e.id
				return r, nil
			}
		case kindParallel:
			if !isSplit(e) {
				return r, fmt.Errorf("%s: a parallel gateway joins only the branches that one parallel gateway split", e)
			}
			r.stage = e.id
			return r, nil
		default:
			return r, fmt.Errorf("a flow must not lead to %s", e)
		}
		next, err := e.next()
		if err != nil {
			return r, err
		}
		e = next
	}
	return r, fmt.Errorf("%s: the flow is a loop without a step that waits", e)
}

// routeAfter is the route behind the only flow that leaves e.
func (t *translator) routeAfter(e *element) (route, error) {
	next, err := e.next()
	if err != nil {
		return route{}, err
	}
	return t.route(next)
}

// stepEffects are the effects that workflow.yaml gives to a step without a run, under rules.<id>.
func (t *translator) stepEffects(e *element) (effects, error) {
	r, ok := t.details[e.id]
	if !ok {
		if e.event != "" && e.event != "terminateEventDefinition" || e.tag == "sendTask" {
			return nil, fmt.Errorf("%s: say what it sends: add a rule with id %s and a `do` list to workflow.yaml", e, e.id)
		}
		return nil, nil
	}
	t.used[e.id] = true
	if len(r.On) > 0 || r.When != "" || len(r.Environments) > 0 {
		return nil, fmt.Errorf("%s: rule %q may have only `do`, the diagram decides when it applies", e, e.id)
	}
	return slices.Clone(r.Do), checkNoMove(e, r.Do)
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
func waitKinds() []string {
	return []string{core.EventStageChanged, core.EventScheduleTick, trackerkit.EventLabelAdded, trackerkit.EventHumanComment}
}

func (t *translator) rule(id, when string, do effects, on ...string) {
	t.rules = append(t.rules, core.RawRule{ID: "bpmn:" + id, On: on, When: when, Do: do})
}

// wait keeps the task in the stage of e until cond holds.
func (t *translator) wait(e *element, cond string) error {
	r, err := t.routeAfter(e)
	if err != nil {
		return err
	}
	limit, err := t.deadline(e)
	if err != nil {
		return err
	}
	if e.kind == kindWait {
		if err := t.newWaiting(e); err != nil {
			return err
		}
	}
	t.wf.Stages.Waiting[e.id] = core.WaitingStageSpec{Wait: cond}
	when := fmt.Sprintf("%s && (%s)", inStage(e.id), cond)
	if limit != "" {
		when = fmt.Sprintf("%s && !(%s) && (%s)", inStage(e.id), limit, cond)
	}
	t.rule(e.id, when, r.move(), waitKinds()...)
	return nil
}

// newWaiting refuses a stage of workflow.yaml whose condition the diagram sets.
func (t *translator) newWaiting(e *element) error {
	if _, ok := t.wf.Stages.Waiting[e.id]; ok {
		return fmt.Errorf("%s: remove stages.waiting.%s from workflow.yaml, the diagram has the condition", e, e.id)
	}
	return nil
}

// deadline adds the rule of the boundary timer of e and returns the condition under which it fires.
func (t *translator) deadline(e *element) (string, error) {
	var limit string
	for _, b := range e.boundary {
		if b.event != "timerEventDefinition" {
			continue
		}
		if limit != "" {
			return "", fmt.Errorf("%s has two boundary timers, one is supported", e)
		}
		minutes, err := duration(b)
		if err != nil {
			return "", err
		}
		r, err := t.routeAfter(b)
		if err != nil {
			return "", err
		}
		limit = olderThan(minutes)
		t.rule(b.id, fmt.Sprintf("%s && %s", inStage(e.id), limit), r.move(), waitKinds()...)
	}
	return limit, nil
}

func (t *translator) messageStart(e *element) error {
	next, err := t.routeAfter(e)
	if err != nil {
		return err
	}
	if e.message == "" {
		return fmt.Errorf("%s needs a message: its name is a webhook of factory.yaml or an event kind", e)
	}
	r, ok := t.details[e.id]
	if !ok {
		return fmt.Errorf("%s: say which task it opens: add a rule with id %s and task.create to workflow.yaml", e, e.id)
	}
	if len(r.On) > 0 {
		return fmt.Errorf("%s: remove `on` from rule %q, the message decides when it applies", e, e.id)
	}
	t.used[e.id] = true
	hooks, err := triggerkit.Webhooks(*t.def)
	if err != nil {
		return err
	}
	r.On = []string{e.message}
	if _, ok := hooks[e.message]; ok {
		r.On = []string{triggerkit.EventWebhook}
		when := fmt.Sprintf("event.webhook == %q", e.message)
		if r.When != "" {
			when += fmt.Sprintf(" && (%s)", r.When)
		}
		r.When = when
	}
	if r.Do, err = openTask(e, r.Do, next); err != nil {
		return err
	}
	t.rules = append(t.rules, r)
	return nil
}

// openTask completes do, the effects of a run or a rule without a task, with the route r: task.create
// gets the stage. When the process ends there, nothing needs a task.
func openTask(e *element, do effects, r route) (effects, error) {
	out := append(slices.Clone(do), r.do...)
	if r.end {
		return out, nil
	}
	opened := 0
	for i, eff := range out {
		args, ok := eff[trackerkit.EffectTaskCreate].(map[string]any)
		if !ok || args["stage"] != nil {
			continue
		}
		args = maps.Clone(args)
		args["stage"] = r.stage
		out[i] = map[string]any{trackerkit.EffectTaskCreate: args}
		opened++
	}
	if opened != 1 {
		return nil, fmt.Errorf("%s: the process goes on with %q, so the effects need one task.create without a stage, they have %d", e, r.stage, opened)
	}
	return out, nil
}
