package bpmn

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// signal knows the stages that wait for it and the effects that throw it.
type signal struct {
	stages []any
	sends  []map[string]any
	from   *element
}

func (t *translator) signal(name string) *signal {
	if t.signals[name] == nil {
		t.signals[name] = &signal{}
	}
	return t.signals[name]
}

// throw returns the effects of a signal: a label for the tasks that wait for it and a new task for each
// process that it starts.
func (t *translator) throw(e *element) (effects, error) {
	if e.ref == "" {
		return nil, fmt.Errorf("%s needs a signal with a name", e)
	}
	if t.opening[e.ref] {
		return nil, fmt.Errorf("%s: the signal %q starts the process that throws it", e, e.ref)
	}
	t.opening[e.ref] = true
	defer delete(t.opening, e.ref)
	sig := t.signal(e.ref)
	args := map[string]any{"name": e.ref}
	sig.sends, sig.from = append(sig.sends, args), e
	out := effects{{processkit.EffectSignalSend: args}}
	for _, id := range slices.Sorted(maps.Keys(t.procs)) {
		for _, s := range t.procs[id].order {
			if s.kind != kindStart || s.event != evSignal || s.ref != e.ref {
				continue
			}
			r, err := t.routeAfter(s)
			if err != nil {
				return nil, err
			}
			t.used[s.id] = true
			do, err := openTask(s, t.details[s.id].Do, r)
			if err != nil {
				return nil, err
			}
			out = append(out, do...)
			sig.stages = append(sig.stages, "") // it has a listener
		}
	}
	return out, nil
}

// finishSignals tells every throw which stages wait for its signal, now that all are known.
func (t *translator) finishSignals() error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(t.signals)) {
		sig := t.signals[name]
		if len(sig.sends) > 0 && len(sig.stages) == 0 {
			errs = append(errs, fmt.Errorf("%s: nothing waits for the signal %q", sig.from, name))
		}
		stages := slices.DeleteFunc(slices.Clone(sig.stages), func(s any) bool { return s == "" })
		for _, args := range sig.sends {
			args["stages"] = stages
		}
	}
	return errors.Join(errs...)
}

// eventKind matches the kinds of kernel events, which a catching message event does not wait for.
var eventKind = regexp.MustCompile(`^[a-z_]+\.[a-z_]+$`)

// waits reports whether a task can wait for the event, unlike for an error, which a step reports.
func waits(event string) bool {
	return event == evTimer || event == evCondition || event == evMessage || event == evSignal
}

// condition is true on a task in stage when the event of e has happened; clear removes its trace. scope
// lists the stages of a surrounding sub-process or process when a timer runs since the task entered it.
func (t *translator) condition(e *element, stage string, scope []string) (cond string, clear effects, err error) {
	switch e.event {
	case evTimer:
		minutes, err := duration(e)
		if err != nil || scope == nil {
			return olderThan(minutes), nil, err
		}
		quoted := make([]string, len(scope))
		for i, s := range scope {
			quoted[i] = fmt.Sprintf("%q", s)
		}
		return fmt.Sprintf("minutesIn([%s]) >= %d.0", strings.Join(quoted, ", "), minutes), nil, nil
	case evCondition:
		return e.condition, nil, nil
	case evMessage, evSignal:
		if e.ref == "" {
			return "", nil, fmt.Errorf("%s needs a message or a signal with a name", e)
		}
		label := processkit.MessageLabel(e.ref)
		if e.event == evSignal {
			label = processkit.SignalLabel(e.ref)
			t.signal(e.ref).stages = append(t.signal(e.ref).stages, stage)
		} else if eventKind.MatchString(e.ref) {
			return "", nil, fmt.Errorf("%s: %q looks like an event kind: wait for its effect on the task with a conditional event", e, e.ref)
		}
		return fmt.Sprintf("hasLabel(%q)", label), unset(label), nil
	}
	return "", nil, fmt.Errorf("%s: a task cannot wait for this event", e)
}

func unset(label string) effects { return effects{{trackerkit.EffectLabelUnset: label}} }

// cleanup removes what the events around e may leave on a task that moves on without them.
func (e *element) cleanup() effects {
	var out effects
	for _, b := range e.boundary {
		if b.passing && waits(b.event) {
			out = append(out, unset(doneLabel(b))...)
		}
		if b.event == evSignal {
			out = append(out, unset(processkit.SignalLabel(b.ref))...)
		}
	}
	return out
}

// done returns the effects of a finished step that compensation needs.
func (e *element) done() effects {
	var out effects
	if e.label != "" {
		out = append(out, map[string]any{trackerkit.EffectLabelSet: e.label})
	}
	if e.clear != "" {
		out = append(out, unset(e.clear)...)
	}
	return out
}

// logStep tells on the task how a step ended, for a step that has a name in the diagram.
func logStep(e *element, result, details string) effects {
	if e.name == "" {
		return nil
	}
	args := map[string]any{"step": e.name, "result": result}
	if details != "" {
		args["text"] = details
	}
	return effects{{processkit.EffectProcessLog: args}}
}

// subtask reports whether e runs as tasks of its own. A task has one stage, so whatever goes on beside
// another step with stages of its own needs its own task.
func (t *translator) subtask(e *element) bool {
	return e.kind == kindCall || e.kind == kindSub && (e.many != nil || t.inside[e])
}

// handler is an event that may take a task out of a stage.
type handler struct {
	*element
	scope []string // the stages it watches, nil when it watches one step
}

// handlers returns the events around e that match, the innermost first. A subtask is the border.
func (t *translator) handlers(p *process, match func(*element) bool) []handler {
	var out []handler
	for starts := true; ; p = p.owner.home {
		for _, s := range p.order {
			if starts && s.kind == kindEventSub && match(s.body.start()) {
				out = append(out, handler{s.body.start(), t.stages(p)})
			}
		}
		if p.owner == nil || t.subtask(p.owner) {
			return out
		}
		starts = p.owner.kind != kindEventSub // it has stopped its siblings
		for _, b := range p.owner.boundary {
			if match(b) {
				out = append(out, handler{b, t.stages(p)})
			}
		}
	}
}

// catcher is the event around p that catches an error or an escalation, nil without one.
func (t *translator) catcher(p *process, event, code string) *element {
	if event != evError && event != evEscalation {
		return nil
	}
	hs := t.handlers(p, func(h *element) bool { return h.event == event && (h.ref == "" || h.ref == code) })
	if len(hs) == 0 {
		return nil
	}
	return hs[0].element
}

// stages are all stages a task can have while it is in p.
func (t *translator) stages(p *process) []string {
	var out []string
	for _, e := range p.order {
		if t.inside[e] || t.timed[e] {
			continue
		}
		switch e.kind {
		case kindNode, kindUser, kindWait, kindCall, kindEventBased:
			out = append(out, e.stageID())
		case kindExclusive:
			if isSplit(e) && !isOutcomeGateway(e) {
				out = append(out, e.id)
			}
		case kindParallel:
			if isSplit(e) {
				out = append(out, e.id)
			}
		case kindInclusive:
			if isSplit(e) {
				out = append(out, choiceStage(e), e.id)
			}
		case kindSub, kindEventSub:
			if t.subtask(e) {
				out = append(out, e.stageID())
			} else {
				out = append(out, t.stages(e.body)...)
			}
		}
	}
	return out
}

// watch adds the rules for the events that may come while a task is in the stage of e. leave are the
// effects of any way out of it, and agent says that a run is going on that has to stop. The guard it
// returns is for the other ways out, so that only one is taken.
func (t *translator) watch(e *element, leave effects, agent bool) (guard string, err error) {
	return t.watchStage(e, e.stageID(), leave, agent)
}

func (t *translator) watchStage(e *element, stage string, leave effects, agent bool) (guard string, err error) {
	on := waitKinds()
	if agent {
		on = append(on, core.EventRunActive)
		leave = append(effects{{core.EffectRunCancel: map[string]any{}}}, leave...)
	}
	var hs []handler
	for _, b := range e.boundary {
		if waits(b.event) {
			hs = append(hs, handler{b, nil})
		}
	}
	hs = append(hs, t.handlers(e.home, func(h *element) bool { return waits(h.event) })...)
	for _, h := range hs {
		cond, clear, err := t.condition(h.element, stage, h.scope)
		if err != nil {
			return "", err
		}
		id, when := h.id, inStage(stage)+guard
		if h.scope != nil {
			id += ":" + stage
		}
		if h.passing {
			if h.scope != nil {
				return "", fmt.Errorf("%s: an event that does not interrupt works on one step: make the sub-process a call activity", h)
			}
			do, err := t.sideEffects(h.element)
			if err != nil {
				return "", err
			}
			t.rule(id, fmt.Sprintf("%s && !%s && holds(%s)", when, hasDone(h.element), cond),
				slices.Concat(do, clear, logStep(h.element, "done", ""), effects{{trackerkit.EffectLabelSet: doneLabel(h.element)}}), on...)
			continue
		}
		r, err := t.routeAfter(h.element)
		if err != nil {
			return "", err
		}
		t.rule(id, fmt.Sprintf("%s && holds(%s)", when, cond), slices.Concat(clear, leave, logStep(e, "stopped", h.name), r.move()), on...)
		guard += fmt.Sprintf(" && !holds(%s)", cond)
	}
	return guard, nil
}

// sideEffects are the effects behind an event that does not interrupt. The task has one stage, so there
// is nothing to wait in: another process for the same case is a task of its own.
func (t *translator) sideEffects(h *element) (effects, error) {
	var out effects
	e, err := h.next()
	for range len(t.taken) + 1 {
		if err != nil {
			return nil, err
		}
		if e.kind != kindStep && e.kind != kindEnd || e.event == evError || e.event == evEscalation || e.event == evTerminate {
			return nil, fmt.Errorf("%s does not interrupt, so only steps that send something may follow, not %s: open a task there with task.create", h, e)
		}
		do, err2 := t.stepEffects(e)
		if err2 != nil {
			return nil, err2
		}
		out = append(out, do...)
		if e.kind == kindEnd {
			return out, nil
		}
		e, err = e.next()
	}
	return nil, fmt.Errorf("%s: the flow behind it is a loop", h)
}
