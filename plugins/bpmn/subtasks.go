package bpmn

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func cancelSubtasks(e *element) effects {
	return effects{{processkit.EffectSubtaskCancel: map[string]any{"step": processkit.StateKey(e.id)}}}
}

// subtaskStep is a stage in which the task waits for its subtasks.
func (t *translator) subtaskStep(e *element) error {
	if err := t.newWaiting(e); err != nil {
		return err
	}
	r, err := t.routeAfter(e)
	if err != nil {
		return err
	}
	leave := append(cancelSubtasks(e), e.cleanup()...)
	guard, err := t.watch(e, leave, false)
	if err != nil {
		return err
	}
	in := inStage(e.stageID()) + guard
	t.wf.Stages.Waiting[e.stageID()] = core.WaitingStageSpec{Wait: fmt.Sprintf("holds(%s)", allDone(e))}
	return t.subtasks(e, in, slices.Concat(e.cleanup(), e.done(), logStep(e, outcomeDone, ""), r.move()), leave)
}

func opened(e *element) string { return "subtasks." + processkit.StateKey(e.id) }

// allDone is true when no subtask of e is left to do.
func allDone(e *element) string {
	done := fmt.Sprintf("size(%[1]s.open) == 0 && size(%[1]s.tasks) >= %[1]s.of", opened(e))
	if e.many != nil && e.many.until != "" {
		return fmt.Sprintf("(%s) || holds(%s)", done, e.many.until)
	}
	return done
}

// subtasks opens the subtasks of e while the condition in holds, and applies finish when they are done.
// An error that ends one of them cancels the others and applies leave.
func (t *translator) subtasks(e *element, in string, finish, leave effects) error {
	body := e.body
	if e.kind == kindCall {
		if body = t.procs[e.calls]; body == nil {
			return fmt.Errorf("%s: no file of the factory has a process with the id %q", e, e.calls)
		}
	}
	args, err := t.subtaskArgs(e, body)
	if err != nil {
		return err
	}
	key := processkit.StateKey(e.id)
	isOpen := fmt.Sprintf("%q in subtasks", key)
	t.rule(e.id+":open", fmt.Sprintf(`%s && !(%s)`, in, isOpen), effects{{processkit.EffectSubtaskStart: args}}, waitKinds()...)
	in += " && " + isOpen
	failed, err := t.subtaskErrors(e, body, in, leave)
	if err != nil {
		return err
	}
	in += failed
	if e.many != nil && e.many.sequential {
		next := maps.Clone(args)
		next["tasks"] = "$" + opened(e) + ".tasks"
		t.rule(e.id+":next", fmt.Sprintf("%[1]s && size(%[2]s.open) == 0 && size(%[2]s.tasks) < %[2]s.of && !(%[3]s)", in, opened(e), allDone(e)),
			effects{{processkit.EffectSubtaskStart: next}}, waitKinds()...)
	}
	done := effects{}
	if e.many != nil && e.many.until != "" {
		done = append(done, cancelSubtasks(e)...)
	}
	done = append(done, map[string]any{processkit.EffectStateSet: map[string]any{"key": key, "value": "$" + opened(e) + ".results"}})
	t.rule(e.id, fmt.Sprintf("%s && holds(%s)", in, allDone(e)), append(done, finish...), waitKinds()...)
	t.cancelled()
	return nil
}

// subtaskArgs are the arguments of subtask.start: those of workflow.yaml and those of the diagram.
func (t *translator) subtaskArgs(e *element, body *process) (map[string]any, error) {
	start := body.start()
	if start == nil || start.event != "" {
		return nil, fmt.Errorf("%s: the process it runs needs exactly one start event, one without a trigger", e)
	}
	r, err := t.routeAfter(start)
	if err != nil {
		return nil, err
	}
	if len(r.do) > 0 || r.end {
		return nil, fmt.Errorf("%s: what it runs must begin with a step that has a stage", e)
	}
	args := map[string]any{}
	if rule, ok := t.details[e.id]; ok {
		given, isStart := map[string]any(nil), false
		if len(rule.Do) == 1 && len(rule.On) == 0 && rule.When == "" {
			given, isStart = rule.Do[0][processkit.EffectSubtaskStart].(map[string]any)
		}
		if !isStart {
			return nil, fmt.Errorf("%s: rule %q may have only a `do` with one %s", e, e.id, processkit.EffectSubtaskStart)
		}
		t.used[e.id] = true
		maps.Copy(args, given)
	}
	maps.Copy(args, map[string]any{"step": processkit.StateKey(e.id), "since": "$task.stage_since", "stage": r.stage, "state": "$state"})
	if args["title"] == nil {
		args["title"], args["parent"] = e.title(), "$task.title"
	}
	if e.many == nil {
		if args["each"] != nil {
			return nil, fmt.Errorf("%s: mark it as multi-instance in the diagram, or remove `each`", e)
		}
		return args, nil
	}
	if e.many.sequential {
		args["sequential"] = true
	}
	switch {
	case args["each"] == "$state."+processkit.StateKey(e.id):
		return nil, fmt.Errorf("%s: its results replace state.%s, so keep the list under another name", e, processkit.StateKey(e.id))
	case e.many.count > 0 && args["each"] != nil:
		return nil, fmt.Errorf("%s: both the diagram and workflow.yaml say how many there are", e)
	case e.many.count > 0:
		items := make([]any, e.many.count)
		for i := range items {
			items[i] = i + 1
		}
		args["each"] = items
	case args["each"] == nil:
		return nil, fmt.Errorf("%s: say for what: add a rule with id %s and `do: [{ %s: { each: $state.<list> } }]` to workflow.yaml", e, e.id, processkit.EffectSubtaskStart)
	}
	return args, nil
}

// subtaskErrors adds a rule for each event that catches an error or an escalation of the subtasks.
func (t *translator) subtaskErrors(e *element, body *process, in string, leave effects) (guard string, err error) {
	caught := map[string]bool{}
	hs := make([]handler, 0, len(e.boundary))
	for _, b := range e.boundary {
		hs = append(hs, handler{element: b})
	}
	for _, h := range append(hs, t.handlers(e.home, func(h *element) bool { return h.event == evError || h.event == evEscalation })...) {
		if h.event != evError && h.event != evEscalation {
			continue
		}
		var ends []string
		for _, end := range t.raised(body, h.event) {
			if !caught[end.id] && (h.ref == "" || h.ref == end.ref) {
				caught[end.id] = true
				ends = append(ends, fmt.Sprintf("%q", end.id))
			}
		}
		if len(ends) == 0 {
			if h.scope == nil {
				return "", fmt.Errorf("%s: no end event inside %s raises it", h, e)
			}
			continue
		}
		r, err := t.routeAfter(h.element)
		if err != nil {
			return "", err
		}
		cond := fmt.Sprintf("holds(%s.items.exists(i, i.stage in [%s]))", opened(e), strings.Join(ends, ", "))
		t.rule(h.id+":"+e.id, fmt.Sprintf("%s%s && %s", in, guard, cond), slices.Concat(leave, logStep(e, outcomeFailed, h.name), r.move()), waitKinds()...)
		guard += " && !" + cond
	}
	for _, end := range t.raised(body, evError) {
		if !caught[end.id] {
			return "", fmt.Errorf("%s: it can end with the error of %s: add a boundary error event", e, end)
		}
	}
	return guard, nil
}

// raised are the end events of p that nothing inside p catches.
func (t *translator) raised(p *process, event string) []*element {
	var out []*element
	for _, e := range p.order {
		switch {
		case e.kind == kindEnd && e.event == event && t.catcher(e.home, e.event, e.ref) == nil:
			out = append(out, e)
		case e.body != nil && !t.subtask(e):
			out = append(out, t.raised(e.body, event)...)
		}
	}
	return out
}

// cancelled declares the stage of a subtask that is not needed any more. Its run stops with it.
func (t *translator) cancelled() {
	if slices.Contains(t.wf.Stages.Final, processkit.StageCancelled) && t.taken[processkit.StageCancelled] {
		return
	}
	t.taken[processkit.StageCancelled] = true
	if !slices.Contains(t.wf.Stages.Final, processkit.StageCancelled) {
		t.wf.Stages.Final = append(t.wf.Stages.Final, processkit.StageCancelled)
	}
	t.rule(processkit.StageCancelled, inStage(processkit.StageCancelled), effects{{core.EffectRunCancel: map[string]any{}}}, core.EventRunActive)
}

// logRun tells on the task how a run ended, unless workflow.yaml writes a comment itself.
func logRun(e *element, outcome string, do effects) effects {
	for _, eff := range do {
		if eff[trackerkit.EffectCommentPut] != nil || eff[trackerkit.EffectCommentUpsert] != nil {
			return nil
		}
	}
	return logStep(e, outcome, "$run.summary")
}
