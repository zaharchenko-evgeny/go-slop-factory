package bpmn

import (
	"fmt"
	"maps"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// beside adds the rule for an event that does not interrupt the stage it watches. An event that stays true
// counts once, which a label remembers; one that can come again counts its rounds.
func (t *translator) beside(h handler, id, when, cond string, clear effects, on []string) error {
	since := "$task.stage_since"
	if h.scope != nil {
		if owner := h.home.owner; h.kind != kindStart || owner == nil || owner.kind != kindEventSub || owner.home.owner != nil && !t.subtask(owner.home.owner) {
			return fmt.Errorf("%s: an event that does not interrupt works on one step or on the whole process: make the sub-process a call activity", h)
		}
		since = processkit.SinceProcess // the event watches every stage
	}
	do, opens, err := t.sideEffects(h.element, since)
	if err != nil {
		return err
	}
	again := comesAgain(h.element)
	if !again {
		when += " && !" + hasDone(h.element)
	}
	do = slices.Concat(do, clear, logStep(h.element, outcomeDone, ""))
	switch {
	case !again:
		do = append(do, map[string]any{trackerkit.EffectLabelSet: doneLabel(h.element)})
	case opens || h.event == evTimer:
		do = append(do, map[string]any{processkit.EffectEventFired: map[string]any{
			"event": processkit.StateKey(h.id), "since": since, "round": round(h.element), "every": every(h.element)}})
	}
	t.rule(id, fmt.Sprintf("%s && holds(%s)", when, cond), do, on...)
	return nil
}

// round is how often the event came before.
func round(e *element) string { return "$state." + processkit.FiredKey(e.id) + ".round" }

// sideEffects are the effects behind an event that does not interrupt: those of the steps that only send
// something, up to an end event or to the first step that has a stage. The task has one stage already, so
// from there on a subtask goes its own way through the same process, and nothing waits for it.
func (t *translator) sideEffects(h *element, since string) (out effects, opens bool, err error) {
	next, err := h.next()
	if err != nil {
		return nil, false, err
	}
	r, err := t.route(next)
	if err != nil {
		return nil, false, err
	}
	for x := range region(next, nil) {
		if x.event == evTerminate || x.kind == kindEnd && (x.event == evError || x.event == evEscalation || x.event == evCancel) {
			return nil, false, fmt.Errorf("%s does not interrupt, so %s cannot end the process from there: it ends only the task behind the event", h, x)
		}
	}
	if r.end {
		return r.do, false, nil
	}
	if p := next.home; p.owner != nil && p.owner.kind != kindEventSub && !t.subtask(p.owner) {
		return nil, false, fmt.Errorf("%s: what follows it would go on behind the sub-process %s: make the sub-process a call activity", h, p.owner)
	}
	args := map[string]any{}
	if given, err := t.givenStart(h); err != nil {
		return nil, false, err
	} else if given["each"] != nil {
		return nil, false, fmt.Errorf("%s opens one task, so remove `each`", h)
	} else {
		maps.Copy(args, given)
	}
	maps.Copy(args, map[string]any{"step": processkit.StateKey(h.id), "since": since, "stage": r.stage, "state": "$state"})
	if comesAgain(h) {
		args["round"] = round(h)
	}
	if args["title"] == nil {
		args["title"], args["parent"] = h.title(), "$task.title"
	}
	t.cancelled()
	return append(r.do, map[string]any{processkit.EffectSubtaskStart: args}), true, nil
}

// givenStart are the arguments that workflow.yaml gives to subtask.start under the ID of e.
func (t *translator) givenStart(e *element) (map[string]any, error) {
	rule, ok := t.details[e.id]
	if !ok {
		return nil, nil
	}
	if len(rule.Do) == 1 && len(rule.On) == 0 && rule.When == "" {
		if given, isStart := rule.Do[0][processkit.EffectSubtaskStart].(map[string]any); isStart {
			t.used[e.id] = true
			return given, nil
		}
	}
	return nil, fmt.Errorf("%s: rule %q may have only a `do` with one %s", e, e.id, processkit.EffectSubtaskStart)
}

// decide is the effect of a business rule task with a DMN decision: it stores the result on the task.
func (e *element) decide() map[string]any {
	key := e.result
	if key == "" {
		key = processkit.StateKey(e.id)
	}
	return map[string]any{processkit.EffectDecisionMake: map[string]any{"decision": e.decision, "key": key, "input": map[string]any{
		"task": map[string]any{"id": "$task.id", "title": "$task.title", "labels": "$task.labels", "fields": "$task.fields"}}}}
}
