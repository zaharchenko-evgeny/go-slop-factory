package bpmn

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// agentStep makes e a stage that a run of its node moves on.
func (t *translator) agentStep(e *element) error {
	for _, b := range e.boundary {
		if b.event == "timerEventDefinition" && !t.isPerson(e) {
			return fmt.Errorf("%s: a boundary timer works on a user task: limit a run with limits.run_timeout_minutes and an error event", b)
		}
	}
	spec, err := t.nodeSpec(e)
	if err != nil {
		return err
	}
	if spec.Outcomes, err = t.outcomes(e, spec, func(r route, do effects) (effects, error) {
		return append(slices.Clone(do), r.move()...), nil
	}); err != nil {
		return err
	}
	if _, err := t.deadline(e); err != nil {
		return err
	}
	spec.When = inStage(e.id)
	wakeOn(&spec, core.EventStageChanged)
	t.wf.Nodes[e.id] = spec
	return t.working(e.id, e)
}

// userStep is a node of a human agent, or a stage that waits for the condition in workflow.yaml.
func (t *translator) userStep(e *element) error {
	_, isNode := t.wf.Nodes[e.id]
	w, waits := t.wf.Stages.Waiting[e.id]
	switch {
	case isNode && waits:
		return fmt.Errorf("%s: workflow.yaml has both a node and a waiting stage for it", e)
	case waits:
		for _, b := range e.boundary {
			if b.event == "errorEventDefinition" {
				return fmt.Errorf("%s: a waiting stage reports no outcome, so no error", b)
			}
		}
		return t.wait(e, w.Wait)
	case isNode || t.isPerson(e):
		return t.agentStep(e)
	}
	return fmt.Errorf("%s: say how a person finishes it: add stages.waiting.%s.wait or a node with a human agent to workflow.yaml", e, e.id)
}

// agentOf is the agent of workflow.yaml, else the name of the lane.
func (t *translator) agentOf(e *element) string {
	if a := t.wf.Nodes[e.id].Agent; a != "" {
		return a
	}
	return e.lane
}

func (t *translator) isPerson(e *element) bool {
	return runtimekit.Config(*t.def).IsHuman(t.agentOf(e))
}

// nodeSpec is the node of workflow.yaml for e with the agent and the script of the diagram.
func (t *translator) nodeSpec(e *element) (core.NodeSpec, error) {
	spec := t.wf.Nodes[e.id]
	if spec.Agent = t.agentOf(e); spec.Agent == "" {
		return spec, fmt.Errorf("%s has no agent: set nodes.%s.agent in workflow.yaml or put it in a lane named after the agent", e, e.id)
	}
	if len(spec.After) > 0 || len(spec.Filters) > 0 || spec.When != "" || spec.Config["schedule"] != nil || spec.Config["webhook"] != nil {
		return spec, fmt.Errorf("%s: remove after, when, filters, schedule and webhook from nodes.%s, the diagram starts the node", e, e.id)
	}
	if e.script == "" {
		return spec, nil
	}
	if h := runtimekit.Config(*t.def).HarnessOf(spec.Agent); h != "shell" {
		return spec, fmt.Errorf("%s: a script runs on an agent with harness shell, %q has %q", e, spec.Agent, h)
	}
	if spec.Settings["command"] != nil {
		return spec, fmt.Errorf("%s: both the diagram and nodes.%s.settings.command have a script", e, e.id)
	}
	spec.Settings = orEmpty(spec.Settings)
	spec.Settings["command"] = command(e.script)
	return spec, nil
}

// wakeOn sets the events that make the kernel look at the node, unless workflow.yaml lists others: a
// surface such as air starts a node only on events it can subscribe to.
func wakeOn(spec *core.NodeSpec, kinds ...string) {
	if len(spec.On) == 0 {
		spec.On = kinds
	}
}

// command reports `done` when the script succeeds, unless the script reports its outcome itself.
func command(script string) string {
	if strings.Contains(script, "factory outcome") {
		return script
	}
	return "set -e\n(\n" + script + "\n)\nfactory outcome " + outcomeDone + "\n"
}

func (t *translator) working(stage string, owner *element) error {
	if _, ok := t.wf.Stages.Waiting[stage]; ok || slices.Contains(t.wf.Stages.Final, stage) {
		return fmt.Errorf("%s: workflow.yaml declares the stage %q with another kind", owner, stage)
	}
	w := t.wf.Stages.Working[stage]
	w.Node = owner.id
	if w.Timeout == "" {
		w.Timeout = agentTimeout
		if t.isPerson(owner) {
			w.Timeout = personTimeout
		}
	}
	t.wf.Stages.Working[stage] = w
	return nil
}

// exits are the ways out of a step: one for each outcome the diagram names and one for the others.
type exits struct {
	named map[string]route
	other *route
}

func (t *translator) exits(e *element) (exits, error) {
	out := exits{named: map[string]route{}}
	next, err := e.next()
	if err != nil {
		return out, err
	}
	for next.kind == kindExclusive && len(next.out) == 1 {
		if next, err = next.next(); err != nil {
			return out, err
		}
	}
	name := func(outcome string, to *element) error {
		if _, dup := out.named[outcome]; dup {
			return fmt.Errorf("%s: two flows take the outcome %q", e, outcome)
		}
		r, err := t.route(to)
		out.named[outcome] = r
		return err
	}
	for _, b := range e.boundary {
		if b.event != "errorEventDefinition" {
			continue
		}
		to, err := b.next()
		if err != nil {
			return out, err
		}
		outcome := b.errorCode
		if outcome == "" {
			outcome = outcomeFailed
		}
		if err := name(outcome, to); err != nil {
			return out, err
		}
	}
	if !isOutcomeGateway(next) {
		r, err := t.route(next)
		out.other = &r
		return out, err
	}
	flows, err := next.orderedFlows()
	if err != nil {
		return out, err
	}
	for _, f := range flows {
		m := outcomeCond.FindStringSubmatch(f.cond)
		switch {
		case m != nil:
			err = name(m[1], f.to)
		case f.cond == "":
			var r route
			r, err = t.route(f.to)
			out.other = &r
		default:
			err = fmt.Errorf("%s: %q does not test an outcome: put a second gateway behind this one for other conditions", next, f.cond)
		}
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// outcomes completes the outcomes of a node with the exits of its element; finish joins the effects of
// one outcome with its route. An outcome that only the diagram names needs no entry in workflow.yaml.
func (t *translator) outcomes(e *element, spec core.NodeSpec, finish func(route, effects) (effects, error)) (map[string]core.OutcomeSpec, error) {
	ex, err := t.exits(e)
	if err != nil {
		return nil, err
	}
	routes := maps.Clone(ex.named)
	others := 0
	for name := range spec.Outcomes {
		if _, ok := ex.named[name]; ok {
			continue
		}
		if ex.other == nil {
			return nil, fmt.Errorf("%s: no flow takes the outcome %q", e, name)
		}
		routes[name] = *ex.other
		others++
	}
	if ex.other != nil && others == 0 {
		name := outcomeDone
		if _, ok := routes[name]; ok {
			name = outcomeFailed
		}
		if _, ok := routes[name]; ok {
			return nil, fmt.Errorf("%s: no outcome is left for the default flow: declare it in nodes.%s.outcomes", e, e.id)
		}
		routes[name] = *ex.other
	}
	out := make(map[string]core.OutcomeSpec, len(routes))
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(routes)) {
		o := spec.Outcomes[name]
		if err := checkNoMove(e, o.Do); err != nil {
			errs = append(errs, err)
			continue
		}
		if o.Do, err = finish(routes[name], o.Do); err != nil {
			errs = append(errs, err)
		}
		out[name] = o
	}
	return out, errors.Join(errs...)
}

// timerStart gives the schedule to the first step. It runs without a task: a tick that finds nothing
// leaves no trace in the tracker, and the outcome that goes on opens the task.
func (t *translator) timerStart(e *element) error {
	step, err := e.next()
	if err != nil {
		return err
	}
	cycle, ok := e.timer.child("timeCycle")
	if !ok {
		return fmt.Errorf("%s needs a cycle: five cron fields or `interval: ...`, as in `schedule`", e)
	}
	if step.kind != kindNode || len(step.in) != 1 || len(step.boundary) > 0 {
		return fmt.Errorf("%s: a timer must start an agent or a script that no other flow leads to, %s is not", e, step)
	}
	t.timed[step.id] = true
	spec, err := t.nodeSpec(step)
	if err != nil {
		return err
	}
	if len(spec.On) > 0 {
		return fmt.Errorf("%s: remove on from nodes.%s, the timer starts the node", step, step.id)
	}
	if spec.Outcomes, err = t.outcomes(step, spec, func(r route, do effects) (effects, error) {
		return openTask(step, do, r)
	}); err != nil {
		return err
	}
	spec.Config = orEmpty(spec.Config)
	spec.Config["schedule"] = strings.TrimSpace(cycle.Text)
	t.wf.Nodes[step.id] = spec
	return nil
}

var isoDuration = regexp.MustCompile(`^P(?:(\d+)W)?(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?)?$`)

// duration reads the ISO 8601 timeDuration of a timer in minutes.
func duration(e *element) (int, error) {
	d, _ := e.timer.child("timeDuration")
	text := strings.TrimSpace(d.Text)
	minutes := 0
	if m := isoDuration.FindStringSubmatch(text); m != nil {
		for i, unit := range []int{7 * 24 * 60, 24 * 60, 60, 1} {
			n, _ := strconv.Atoi(m[i+1])
			minutes += n * unit
		}
	}
	if minutes <= 0 {
		return 0, fmt.Errorf("%s needs a duration in weeks, days, hours and minutes, such as PT30M or P2D, not %q", e, text)
	}
	return minutes, nil
}

func olderThan(minutes int) string { return fmt.Sprintf("stage_age_minutes >= %d.0", minutes) }
