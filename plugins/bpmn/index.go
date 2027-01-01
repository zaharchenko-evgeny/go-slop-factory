package bpmn

import (
	"errors"
	"fmt"
	"regexp"
)

// generatedID matches the IDs that modelers make up, such as Activity_0x1y2z3.
var generatedID = regexp.MustCompile(`_[01][0-9a-z]{6}$`)

// index checks p and learns what the translation of other elements has to know about it. Stages and
// nodes are named after elements, so their IDs must be unique and readable.
func (t *translator) index(p *process) error {
	var errs []error
	if p.owner == nil {
		t.procs[p.id] = p
	}
	for _, e := range p.order {
		if e.many != nil && e.tag != "callActivity" && e.body.owner == e || e.kind == kindSub && t.inside[e] {
			t.itemStages(e)
		}
		if e.kind == kindSub && !t.subtask(e) {
			continue // not a stage, so an agent inside may have its name
		}
		id := e.stageID()
		if t.taken[id] {
			errs = append(errs, fmt.Errorf("%s: another element uses this id", e))
		}
		t.taken[id] = true
		if generatedID.MatchString(e.id) && t.named(e) {
			errs = append(errs, fmt.Errorf("%s: give it a readable id, people see it as the stage of the task", e))
		}
	}
	errs = append(errs, checkReachable(p), t.checkStart(p))
	for _, e := range p.order {
		switch {
		case e.kind == kindStart && e.event == evTimer && p.owner == nil:
			errs = append(errs, t.markTimed(e))
		case (e.kind == kindParallel || e.kind == kindInclusive) && isSplit(e):
			errs = append(errs, t.findBranches(e))
		case e.kind == kindEventBased:
			for _, f := range e.out {
				t.inside[f.to] = true
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	for _, e := range p.order {
		if e.body != nil {
			errs = append(errs, t.index(e.body))
		}
	}
	return errors.Join(errs...)
}

// itemStages keeps the stage of an agent that has the ID of its sub-process apart from the stage in
// which the parent waits.
func (t *translator) itemStages(e *element) {
	if in := e.body.elements[e.id]; in != nil {
		in.stage = e.id + "-item"
		delete(t.wf.Stages.Waiting, e.id) // the condition belongs to the item
	}
}

func (t *translator) checkStart(p *process) error {
	if p.owner == nil {
		return nil
	}
	s := p.start()
	switch {
	case s == nil:
		return fmt.Errorf("%s needs exactly one start event", p.owner)
	case p.owner.kind == kindSub && s.event != "":
		return fmt.Errorf("%s: %s must not wait for an event, the flow into the sub-process starts it", p.owner, s)
	case p.owner.kind == kindEventSub && s.event == "":
		return fmt.Errorf("%s: %s needs the event that starts it", p.owner, s)
	}
	return nil
}

// start is the only start event of p, nil when there are none or several.
func (p *process) start() *element {
	var out *element
	for _, e := range p.order {
		if e.kind == kindStart {
			if out != nil {
				return nil
			}
			out = e
		}
	}
	return out
}

// named reports whether the ID of e reaches the tracker or workflow.yaml.
func (t *translator) named(e *element) bool {
	switch e.kind {
	case kindNode, kindUser, kindWait, kindCall, kindSub, kindEventBased:
		return true
	case kindEnd:
		next, _ := t.after(e)
		return next == nil
	case kindExclusive:
		return isSplit(e) && !isOutcomeGateway(e)
	case kindParallel, kindInclusive:
		return isSplit(e)
	case kindBoundary:
		return e.passing
	case kindStart:
		return e.event == evMessage || e.event == evSignal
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
	started := false
	for _, e := range p.order {
		if e.kind == kindStart || e.kind == kindEventSub {
			started = started || e.kind == kindStart
			visit(e)
		}
	}
	if !started {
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
