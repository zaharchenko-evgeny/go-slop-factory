package bpmn

import (
	"fmt"
	"maps"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

// entryStage is the first stage of the process that a new task goes through: the first one in the order of
// the files with a plain start event that no call activity runs, else the first that a message starts.
func (t *translator) entryStage(all []*process) (string, error) {
	called := map[string]bool{}
	for _, p := range all {
		p.calledIn(called)
	}
	for _, event := range []string{"", evMessage} {
		for _, p := range all {
			for _, e := range p.order {
				if e.kind != kindStart || e.event != event || called[p.id] {
					continue
				}
				if r, err := t.routeAfter(e); err != nil || !r.end {
					return r.stage, err
				}
			}
		}
	}
	return "", nil
}

// calledIn adds the IDs of the processes that p calls, at any depth.
func (p *process) calledIn(ids map[string]bool) {
	for _, e := range p.order {
		if e.calls != "" {
			ids[e.calls] = true
		}
		if e.body != nil && e.body.owner == e {
			e.body.calledIn(ids)
		}
	}
}

func (t *translator) messageStart(e *element) error {
	next, err := t.routeAfter(e)
	if err != nil {
		return err
	}
	if e.ref == "" {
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
	r.On = []string{e.ref}
	if _, ok := hooks[e.ref]; ok {
		r.On = []string{triggerkit.EventWebhook}
		when := fmt.Sprintf("event.webhook == %q", e.ref)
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

// markTimed finds the step that a timer starts.
func (t *translator) markTimed(e *element) error {
	step, err := e.next()
	if err != nil {
		return err
	}
	if step.kind != kindNode || len(step.in) != 1 || len(step.boundary) > 0 {
		return fmt.Errorf("%s: a timer must start an agent or a script that no other flow leads to, %s is not", e, step)
	}
	t.timed[step] = true
	return nil
}

// timerStart gives the schedule to the first step. It runs without a task: a tick that finds nothing
// leaves no trace in the tracker, and the outcome that goes on opens the task.
func (t *translator) timerStart(e *element) error {
	step, err := e.next()
	if err != nil {
		return err
	}
	schedule, err := startSchedule(e)
	if err != nil {
		return err
	}
	spec, err := t.nodeSpec(step)
	if err != nil {
		return err
	}
	if len(spec.On) > 0 {
		return fmt.Errorf("%s: remove on from nodes.%s, the timer starts the node", step, step.id)
	}
	if spec.Outcomes, err = t.outcomes(step, spec, func(_ string, r route, do effects) (effects, error) {
		return openTask(step, do, r)
	}); err != nil {
		return err
	}
	spec.Config = orEmpty(spec.Config)
	spec.Config["schedule"] = schedule
	t.wf.Nodes[step.id] = spec
	return nil
}
